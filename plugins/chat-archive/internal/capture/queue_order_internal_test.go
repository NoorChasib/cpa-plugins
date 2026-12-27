package capture

// A real temporary outbox supplies pressure data. A recording writer
// substitutes for the SQLite writes to observe group order and budget return.

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	sqlite "github.com/mattn/go-sqlite3"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/hooks"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/outbox"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/safego"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/canon"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/wire"
)

// groupRecorder is an outbox write that records each group's keys and piece counts, and can be held.
type groupRecorder struct {
	mu     sync.Mutex
	groups [][]outbox.NewEnvelope
	calls  atomic.Int32
	gate   chan struct{} // closed: writes proceed
	fail   atomic.Int32  // writes left to fail with a retryable error
}

func newGroupRecorder() *groupRecorder { return &groupRecorder{gate: make(chan struct{})} }

func (g *groupRecorder) write(ctx context.Context, envs []outbox.NewEnvelope) (outbox.WriteResult, error) {
	g.calls.Add(1)
	select {
	case <-g.gate:
	case <-ctx.Done():
		return outbox.WriteResult{}, ctx.Err()
	}
	if g.fail.Load() > 0 {
		g.fail.Add(-1)
		return outbox.WriteResult{}, sqlite.Error{Code: sqlite.ErrIoErr}
	}
	g.mu.Lock()
	g.groups = append(g.groups, slices.Clone(envs))
	g.mu.Unlock()
	res := outbox.WriteResult{}
	for _, e := range envs {
		res.Inserted = append(res.Inserted, outbox.Inserted{Key: e.Key})
	}
	return res, nil
}

func (g *groupRecorder) written() (keys []string, groups [][]outbox.NewEnvelope) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, gr := range g.groups {
		for _, e := range gr {
			keys = append(keys, e.Key)
		}
	}
	return keys, slices.Clone(g.groups)
}

// recordingRuntime is a runtime with only its writer running; its outbox writes go to rec.
func recordingRuntime(t *testing.T, rec *groupRecorder) (*Runtime, *hooks.Engine) {
	t.Helper()
	rt, e := queueRuntime(t, 1)
	rt.obWrite = rec.write
	safego.Loop(rt.writerCtx, &rt.writerWG, "writer", e.Stats.Panic, rt.writer)
	t.Cleanup(func() {
		select {
		case <-rec.gate:
		default:
			close(rec.gate)
		}
		rt.StopBy(time.Now().Add(2 * time.Second))
	})
	return rt, e
}

// metaEnv is a metadata-only envelope; pieceEnv one carrying a piece of n bytes.
func metaEnv(i int) outbox.NewEnvelope {
	return outbox.NewEnvelope{Kind: wire.KindExchangeDone, Key: fmt.Sprintf("ex/q-%05d/completion", i), CreatedAt: time.Now(),
		Body: json.RawMessage(fmt.Sprintf(`{"request_id":"q-%05d"}`, i))}
}

func pieceEnv(i, n int) outbox.NewEnvelope {
	p := canon.NewPiece(wire.PieceText, "", []byte(fmt.Sprintf("%05d", i)+strings.Repeat("x", n)))
	return outbox.NewEnvelope{Kind: wire.KindExchangeBegin, Key: fmt.Sprintf("ex/q-%05d/begin/0", i), CreatedAt: time.Now(),
		Refs: []wire.Hash{p.Hash}, Body: json.RawMessage(fmt.Sprintf(`{"request_id":"q-%05d"}`, i)), Pieces: []canon.Piece{p}}
}

// TestWriteQueueOrderAndGroups: behind a held write, a backlog of metadata envelopes and envelopes
// with pieces is written in enqueue order, each group a contiguous prefix of the queue: up to 500
// envelopes while a group holds no pieces, up to 50 once it holds one, and a group stops before 32 MiB
// of bodies and pieces is passed by more than its last envelope.
func TestWriteQueueOrderAndGroups(t *testing.T) {
	rec := newGroupRecorder()
	rt, e := recordingRuntime(t, rec)
	var want []string
	add := func(env outbox.NewEnvelope) {
		t.Helper()
		if !queueEnv(rt, env) {
			t.Fatalf("%s refused", env.Key)
		}
		want = append(want, env.Key)
	}
	add(metaEnv(0))
	waitUntil(t, "the first write held", 2*time.Second, func() bool { return rec.calls.Load() == 1 })
	i := 1
	for ; i < 1300; i++ { // metadata only: groups of 500
		add(metaEnv(i))
	}
	for ; i < 1500; i++ { // every third carries a piece: groups of 50
		if i%3 == 0 {
			add(pieceEnv(i, 64))
		} else {
			add(metaEnv(i))
		}
	}
	for ; i < 1520; i++ { // 4 MiB pieces: a group stops once it reached 32 MiB
		// Carried in the content pool, as a worker's body is: the metadata budget's tiers would
		// refuse 80 MiB of pieces charged to it.
		env := pieceEnv(i, 4<<20)
		n := retainedBytes(env, 0)
		if !e.Pool.TryReserve(n) || !rt.write(env, nil, rt.poolRelease(n), n, 0) {
			t.Fatalf("%s refused", env.Key)
		}
		want = append(want, env.Key)
	}
	for ; i < 2100; i++ {
		add(metaEnv(i))
	}
	if q, peak := rt.WriteQueue(); q < len(want)-2 || peak < q {
		t.Fatalf("queue %d (peak %d) behind the held write, want about %d", q, peak, len(want))
	}
	close(rec.gate)
	waitUntil(t, "every envelope written", 10*time.Second, func() bool { k, _ := rec.written(); return len(k) == len(want) })
	keys, groups := rec.written()
	if !slices.Equal(keys, want) {
		t.Fatal("the envelopes were not written in enqueue order")
	}
	sizes := make([]int, len(groups))
	const maxMeta, maxMixed, maxBytes = 500, 50, 32 << 20
	full500, full50, byBytes := 0, 0, 0
	for gi, g := range groups {
		sizes[gi] = len(g)
		var bytes int64
		pieces := false
		for k, env := range g {
			if k == len(g)-1 && bytes >= maxBytes {
				t.Fatalf("group %d took an envelope after reaching %d bytes", gi, bytes)
			}
			bytes += int64(len(env.Body))
			for _, p := range env.Pieces {
				bytes += int64(len(p.Bytes))
			}
			pieces = pieces || len(env.Pieces) > 0
		}
		if limit := map[bool]int{true: maxMixed, false: maxMeta}[pieces]; len(g) > limit {
			t.Fatalf("group %d of %d envelopes (pieces %v), over its limit %d", gi, len(g), pieces, limit)
		}
		if bytes > maxBytes+4<<20+64 {
			t.Fatalf("group %d holds %d bytes", gi, bytes)
		}
		if len(g) == maxMeta {
			full500++
		}
		if pieces && len(g) == maxMixed {
			full50++
		}
		if bytes >= maxBytes {
			byBytes++
		}
	}
	if full500 < 2 || full50 == 0 || byBytes < 2 {
		t.Fatalf("group sizes %v: want metadata groups of %d, mixed groups of %d and groups closed at %d bytes", sizes, maxMeta, maxMixed, maxBytes)
	}
	t.Logf("%d envelopes in %d groups: %v", len(keys), len(groups), sizes)
	if d := nonZero(e.Stats.Dropped()); len(d) != 0 {
		t.Fatalf("dropped %v", d)
	}
	waitUntil(t, "the metadata budget returned", 2*time.Second, func() bool { return e.Metadata.Used() == 0 })
	if q, _ := rt.WriteQueue(); q != 0 {
		t.Fatalf("queue %d after every write", q)
	}
}

// Eight equal envelopes reach exactly 32 MiB only when their JSON is
// counted. At one byte below it the next envelope may cross the limit.
func TestWriteGroupCountsJSON(t *testing.T) {
	const size = 4 << 20
	pad := make([]byte, size)
	for _, short := range []int{0, 1} {
		q := newWriteQueue()
		for i := range 8 {
			env := metaEnv(i)
			n := size - len(env.Body)
			if i == 7 {
				n -= short
			}
			env.Pieces = []canon.Piece{{Bytes: pad[:n]}}
			q.push(writeReq{env: env})
		}
		q.push(writeReq{env: metaEnv(8)})
		q.push(writeReq{env: metaEnv(9)})
		var g writeGroup
		if !q.popShed(&g, nil) || len(g.reqs) != 8+short {
			t.Fatalf("%d bytes below limit: took %d envelopes, want %d", short, len(g.reqs), 8+short)
		}
	}
}

// TestEnqueueNeverWaits: with the writer's outbox write held, 8 producers each queue 5,000 envelopes
// without waiting (0.1.6's producers waited at 16,384 queued); once the write proceeds every
// producer's envelopes are written in its own order, the queue's array is given back, and the
// metadata budget returns to 0. Run under -race it checks the queue's locking against the writer.
func TestEnqueueNeverWaits(t *testing.T) {
	rec := newGroupRecorder()
	rt, e := recordingRuntime(t, rec)
	if !queueEnv(rt, metaEnv(99999)) {
		t.Fatal("refused")
	}
	waitUntil(t, "the first write held", 2*time.Second, func() bool { return rec.calls.Load() == 1 })
	const producers, each = 8, 5000
	var wg sync.WaitGroup
	var slowest atomic.Int64
	start := time.Now()
	for p := 0; p < producers; p++ {
		wg.Add(1)
		go func(p int) {
			defer wg.Done()
			for i := 0; i < each; i++ {
				env := outbox.NewEnvelope{Kind: wire.KindExchangeDone, Key: fmt.Sprintf("ex/p%d-%05d/completion", p, i), CreatedAt: time.Now(),
					Body: json.RawMessage(`{}`)}
				t0 := time.Now()
				if !rt.write(env, nil, nil, 0, 0) {
					t.Errorf("producer %d: %d refused", p, i)
					return
				}
				for d := int64(time.Since(t0)); ; {
					s := slowest.Load()
					if d <= s || slowest.CompareAndSwap(s, d) {
						break
					}
				}
			}
		}(p)
	}
	wg.Wait()
	t.Logf("%d envelopes queued behind a held write in %v; slowest enqueue %v", producers*each, time.Since(start), time.Duration(slowest.Load()))
	if q, _ := rt.WriteQueue(); q < producers*each {
		t.Fatalf("queue %d, want %d", q, producers*each)
	}
	if time.Duration(slowest.Load()) > 2*time.Second {
		t.Fatalf("an enqueue took %v with the writer held", time.Duration(slowest.Load()))
	}
	close(rec.gate)
	waitUntil(t, "every envelope written", 30*time.Second, func() bool { k, _ := rec.written(); return len(k) == producers*each+1 })
	keys, _ := rec.written()
	next := make([]int, producers)
	for _, k := range keys[1:] {
		var p, i int
		if _, err := fmt.Sscanf(k, "ex/p%d-%05d/completion", &p, &i); err != nil {
			t.Fatalf("key %q: %v", k, err)
		}
		if i != next[p] {
			t.Fatalf("producer %d: envelope %d written where %d was due", p, i, next[p])
		}
		next[p]++
	}
	waitUntil(t, "the metadata budget returned", 2*time.Second, func() bool { return e.Metadata.Used() == 0 })
	rt.q.mu.Lock()
	n, c := len(rt.q.nodes), cap(rt.q.nodes)
	rt.q.mu.Unlock()
	if n != 0 || c > 4096 {
		t.Fatalf("the drained queue keeps %d nodes in an array of %d", n, c)
	}
}

// TestWriteQueueBudgetsReturned: every way out of the queue returns an envelope's budgets exactly
// once: written, written after retries, dropped by a permanent error (disk_hard), cut by the stop
// (stopped), and refused before it is queued (encode_error, hold_oversize, a closed queue). Each
// envelope carries a pool reservation, a usage-budget reservation or a metadata charge; afterwards
// the pool, the usage budget and the metadata budget are back at 0.
func TestWriteQueueBudgetsReturned(t *testing.T) {
	var usage atomic.Int64 // stands in for the usage budget
	offer := func(t *testing.T, rt *Runtime, e *hooks.Engine, n int) {
		t.Helper()
		for i := 0; i < n; i++ {
			env := metaEnv(i)
			switch i % 3 {
			case 0: // a body's trimmed reservation
				r := retainedBytes(env, 0)
				if !e.Pool.TryReserve(r) {
					t.Fatal("reserve")
				}
				rt.write(env, nil, rt.poolRelease(r), r, 0)
			case 1: // a usage record's reservation, short of what it retains (the rest is metadata)
				const u = 64
				usage.Add(u)
				rt.write(env, nil, func() { usage.Add(-u) }, u, 0)
			default: // a Control item's charge from its hook
				if !e.Metadata.TryCharge(hooks.MetaAttempt, 4096) {
					t.Fatal("charge")
				}
				rt.enqueue("", env, nil, nil, 0, 0, 4096)
			}
		}
	}
	zero := func(t *testing.T, e *hooks.Engine) {
		t.Helper()
		waitUntil(t, "the budgets returned", 5*time.Second, func() bool {
			return e.Pool.Used() == 0 && usage.Load() == 0 && e.Metadata.Used() == 0
		})
	}
	const n = 60
	t.Run("written_after_retries", func(t *testing.T) {
		fastRetry(t, 5*time.Second)
		rec := newGroupRecorder()
		rec.fail.Store(3)
		close(rec.gate)
		rt, e := recordingRuntime(t, rec)
		offer(t, rt, e, n)
		waitUntil(t, "every envelope written", 5*time.Second, func() bool { k, _ := rec.written(); return len(k) == n })
		zero(t, e)
	})
	t.Run("disk_hard", func(t *testing.T) {
		rt, e := queueRuntime(t, 1)
		rt.obWrite = func(context.Context, []outbox.NewEnvelope) (outbox.WriteResult, error) {
			return outbox.WriteResult{}, sqlite.Error{Code: sqlite.ErrConstraint}
		}
		safego.Loop(rt.writerCtx, &rt.writerWG, "writer", e.Stats.Panic, rt.writer)
		offer(t, rt, e, n)
		waitUntil(t, "every envelope dropped", 5*time.Second, func() bool { return e.Stats.Dropped()["disk_hard"] == n })
		zero(t, e)
		rt.StopBy(time.Now().Add(time.Second))
	})
	t.Run("stopped", func(t *testing.T) {
		rec := newGroupRecorder() // held until the stop's cut
		rt, e := recordingRuntime(t, rec)
		offer(t, rt, e, n)
		rt.StopBy(time.Now().Add(200 * time.Millisecond))
		if got := e.Stats.Dropped()["stopped"]; got != n {
			t.Fatalf("stopped %d, want %d", got, n)
		}
		zero(t, e)
		offer(t, rt, e, 3) // the queue is closed: refused at once, counted, returned
		if got := e.Stats.Dropped()["stopped"]; got != n+3 {
			t.Fatalf("stopped %d after the stop, want %d", got, n+3)
		}
		zero(t, e)
	})
	t.Run("refused", func(t *testing.T) {
		rt, e := queueRuntime(t, 1)
		if !e.Metadata.TryCharge(hooks.MetaBegin, 100) || !e.Pool.TryReserve(100) {
			t.Fatal("charge")
		}
		bad := metaEnv(1)
		bad.Key = "not a key"
		if rt.enqueue("", bad, nil, rt.poolRelease(100), 100, 0, 100) || e.Stats.Dropped()["encode_error"] != 1 {
			t.Fatalf("an invalid key was queued (encode_error %d)", e.Stats.Dropped()["encode_error"])
		}
		zero(t, e)
		big := metaEnv(2)
		big.Body = json.RawMessage(`"` + string(make([]byte, EnvelopeMax+1)) + `"`)
		if rt.write(big, nil, nil, 0, 0) || e.Stats.Dropped()["hold_oversize"] != 1 {
			t.Fatalf("an envelope over the ceiling was queued (hold_oversize %d)", e.Stats.Dropped()["hold_oversize"])
		}
		zero(t, e)
	})
}

// TestMetadataChargeFollowsItem: a Control item's hook charge becomes its envelope's charge, adjusted
// to the envelope's retained size while queued. The writer returns it.
func TestMetadataChargeFollowsItem(t *testing.T) {
	rt, e := queueRuntime(t, 1)
	e.SetConfig(&hooks.Config{Configured: true, Capture: "metadata", MaxRPC: 8 << 20})
	e.Start()
	sq := newSeqState()
	e.BeforeAuth(rpcJSON(map[string]any{"RequestID": "charge-1", "SourceFormat": "claude", "Model": "model-x"}))
	e.AfterAuth(rpcJSON(map[string]any{"RequestID": "charge-1", "Model": "model-x"}))
	e.Complete(rpcJSON(map[string]any{"RequestID": "charge-1", "Model": "model-x", "Outcome": "failed", "StatusCode": 500, "Error": "synthetic failure"}))
	if len(e.Control) != 3 {
		t.Fatalf("%d control items, want 3", len(e.Control))
	}
	items := []hooks.Control{<-e.Control, <-e.Control, <-e.Control}
	var charged int64
	for _, c := range items {
		if c.Charge <= 0 {
			t.Fatalf("an item queued without a charge: %+v", c)
		}
		charged += c.Charge
	}
	if e.Metadata.Used() != charged {
		t.Fatalf("metadata budget %d, the items' charges %d", e.Metadata.Used(), charged)
	}
	for _, c := range items {
		rt.onControl(sq, c)
	}
	if queued(rt) != 3 {
		t.Fatalf("%d envelopes queued, want the begin, the attempt and the completion", queued(rt))
	}
	var held int64
	rt.q.mu.Lock()
	for _, r := range rt.q.nodes[rt.q.head:] {
		if r.meta != retainedBytes(r.env, 0) {
			t.Errorf("%s charged %d, retains %d", r.env.Key, r.meta, retainedBytes(r.env, 0))
		}
		held += r.meta
	}
	rt.q.mu.Unlock()
	if e.Metadata.Used() != held {
		t.Fatalf("metadata budget %d, the queued envelopes' charges %d", e.Metadata.Used(), held)
	}
	t.Logf("hook charges %d B, queued envelopes %d B", charged, held)
	finishQueued(rt)
	if e.Metadata.Used() != 0 {
		t.Fatalf("metadata budget %d after the writer finished", e.Metadata.Used())
	}
}
