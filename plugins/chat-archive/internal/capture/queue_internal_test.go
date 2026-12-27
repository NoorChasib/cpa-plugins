package capture

// The write queue (plugin 0.1.7; it replaced 0.1.6's write channel and hold budget): the 32 MiB
// per-envelope ceiling with its counted fallback, the pool top-up of a split that outgrew its
// reservation, a stop with a stalled writer, and the retained-byte estimate against the heap each
// envelope kind keeps alive. Order, grouping and budget-return tests are in queue_order_internal_test.go.
// Every value is synthetic.

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/hooks"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/outbox"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/protocol"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/safego"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/canon"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/headers"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/mask"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/wire"
)

// queueRuntime is a runtime whose writer is not running (nothing leaves the write queue).
func queueRuntime(t *testing.T, workers int) (*Runtime, *hooks.Engine) {
	t.Helper()
	e := hooks.NewEngine()
	ob, err := outbox.Open(outbox.Options{Dir: filepath.Join(t.TempDir(), "data"), CapBytes: 1 << 40, Retention: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ob.Close() })
	m, _ := mask.New(mask.Config{})
	rt := &Runtime{opts: Options{Engine: e, Outbox: ob, Workers: workers, Masker: NewMaskerHolder(m, 0, 1<<20)}, prefix: NewPrefixMap()}
	rt.initContexts()
	t.Cleanup(rt.drainStop)
	return rt, e
}

// queued returns the write queue's length.
func queued(rt *Runtime) int { return int(rt.q.n.Load()) }

// takeWrite pops the write queue's head, waiting up to 5 s for one (the test is the writer).
func takeWrite(t testing.TB, rt *Runtime) writeReq {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); {
		if r, ok := popOne(rt); ok {
			return r
		}
		select {
		case <-rt.q.ready:
		case <-time.After(10 * time.Millisecond):
		}
	}
	t.Fatal("timed out waiting for a queued envelope")
	return writeReq{}
}

// popOne pops the write queue's head, if any.
func popOne(rt *Runtime) (writeReq, bool) {
	q := rt.q
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.head == len(q.nodes) {
		return writeReq{}, false
	}
	r := q.nodes[q.head]
	q.nodes[q.head] = writeReq{}
	q.head++
	q.compactLocked()
	q.n.Store(int64(len(q.nodes) - q.head))
	return r, true
}

// finishQueued finishes every queued envelope as a writer that dropped them would.
func finishQueued(rt *Runtime) {
	for r, ok := popOne(rt); ok; r, ok = popOne(rt) {
		rt.finished(r)
	}
}

// pumpWrites is a writer stand-in: until stop closes it pops every queued envelope and passes it to
// fn. It returns a channel closed once it stopped.
func pumpWrites(rt *Runtime, stop <-chan struct{}, fn func(writeReq)) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			for r, ok := popOne(rt); ok; r, ok = popOne(rt) {
				fn(r)
			}
			select {
			case <-rt.q.ready:
			case <-stop:
				return
			}
		}
	}()
	return done
}

// TestWriteOverCeilingCounted: an envelope that would keep more than EnvelopeMax beyond its carried
// budget is never queued. It is counted hold_oversize, its carried budget and its metadata charge are
// released, and the metadata budget stays empty. Just under the ceiling it is queued and its metadata
// charge is what it keeps, until the writer finishes it.
func TestWriteOverCeilingCounted(t *testing.T) {
	rt, e := queueRuntime(t, 1)
	env := outbox.NewEnvelope{Kind: wire.KindExchangeBegin, Key: "ex/oversize-1/begin/0", CreatedAt: time.Now(),
		Body: json.RawMessage(`{"headers":"` + strings.Repeat("h", 40<<20) + `"}`)}
	var released atomic.Bool
	if !e.Metadata.TryCharge(hooks.MetaBegin, 4096) {
		t.Fatal("charge")
	}
	if rt.enqueue("", env, nil, func() { released.Store(true) }, 1<<20, 0, 4096) {
		t.Fatal("an envelope over the ceiling was queued")
	}
	if e.Stats.Dropped()["hold_oversize"] != 1 || !released.Load() || queued(rt) != 0 {
		t.Fatalf("hold_oversize %d, released %v, queued %d", e.Stats.Dropped()["hold_oversize"], released.Load(), queued(rt))
	}
	if now := e.Metadata.Used(); now != 0 {
		t.Fatalf("metadata budget %d after a refused envelope", now)
	}
	env.Body = json.RawMessage(`{"headers":"` + strings.Repeat("h", 30<<20) + `"}`)
	if !rt.write(env, nil, nil, 0, 0) {
		t.Fatal("an envelope under the ceiling was refused")
	}
	if now, _ := rt.MetadataBytes(); now < 30<<20 || now > EnvelopeMax {
		t.Fatalf("metadata budget %d for a 30 MiB envelope", now)
	}
	rt.finished(takeWrite(t, rt))
	if now := e.Metadata.Used(); now != 0 {
		t.Fatalf("metadata budget %d after the writer finished", now)
	}
}

// TestSplitOverCeilingShedsBody: a begin whose gzip body decodes to far more than its
// reservation (4 × the compressed size), past the ceiling, keeps its envelope as metadata only:
// the body is counted body_budget, nothing is counted hold_oversize, and the metadata envelope
// keeps only its own bytes of the reservation for the writer (the rest is returned at once).
func TestSplitOverCeilingShedsBody(t *testing.T) {
	rt, e := queueRuntime(t, 1)
	text := strings.Repeat("synthetic highly compressible text ", (40<<20)/35)
	plain, _ := json.Marshal(map[string]any{"model": "m", "max_tokens": 1, "messages": []any{map[string]any{"role": "user", "content": text}}})
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	zw.Write(plain)
	zw.Close()
	body := gz.Bytes()
	need := int64(len(body)) * hooks.BodyReserveFactor
	if !e.Pool.TryReserve(need) {
		t.Fatal("reserve")
	}
	b := &hooks.Begin{Req: protocol.BeforeAuth{RequestID: "gz-1", SourceFormat: "claude", Body: body, BodyLen: len(body),
		Headers: http.Header{"Content-Type": {"application/json"}, "Content-Encoding": {"gzip"}}}, ObservedAt: time.Now(), Reserved: need}
	rt.doBegin(b)
	if d := e.Stats.Dropped(); d["body_budget"] != 1 || d["hold_oversize"] != 0 {
		t.Fatalf("dropped %v, want body_budget 1", d)
	}
	r := takeWrite(t, rt)
	var eb wire.ExchangeBegin
	if err := json.Unmarshal(r.env.Body, &eb); err != nil || eb.Body.Dropped != wire.DroppedBodyBudget || len(r.env.Pieces) != 0 {
		t.Fatalf("begin body dropped %q with %d pieces (%v), want metadata only", eb.Body.Dropped, len(r.env.Pieces), err)
	}
	if kept := e.Pool.Used(); kept < retainedBytes(r.env, 0) || kept > retainedBytes(r.env, 0)+4096 || kept >= need {
		t.Fatalf("pool %d, want the metadata envelope's retained %d of the reservation %d", kept, retainedBytes(r.env, 0), need)
	}
	rt.finished(r)
	if e.Pool.Used() != 0 {
		t.Fatalf("pool %d after the writer finished", e.Pool.Used())
	}
}

// TestStopWithStalledWriter: with the writer's outbox write stalled, producers never wait: every
// envelope is queued at once, whatever the queue holds. At the stop the writer's group and every
// envelope behind it are counted stopped at its cut, the metadata budget returns to 0 and stored plus
// counted equals offered. The stop stays within its deadline, and an envelope offered after it is
// counted stopped too (the queue is closed).
func TestStopWithStalledWriter(t *testing.T) {
	rt, e := queueRuntime(t, 1)
	var attempts atomic.Int32
	rt.obWrite = func(ctx context.Context, _ []outbox.NewEnvelope) (outbox.WriteResult, error) {
		attempts.Add(1)
		<-ctx.Done() // a stalled connection
		return outbox.WriteResult{}, ctx.Err()
	}
	safego.Loop(rt.writerCtx, &rt.writerWG, "writer", e.Stats.Panic, rt.writer)
	const producers, each = 8, 200
	var wg sync.WaitGroup
	var queuedN atomic.Int32
	start := time.Now()
	for p := 0; p < producers; p++ {
		wg.Add(1)
		go func(p int) {
			defer wg.Done()
			for i := 0; i < each; i++ {
				env := outbox.NewEnvelope{Kind: wire.KindExchangeDone, Key: fmt.Sprintf("ex/full-%d-%d/completion", p, i), CreatedAt: time.Now(),
					Body: json.RawMessage(`{"pad":"` + strings.Repeat("p", 20<<10) + `"}`)}
				if rt.write(env, nil, nil, 0, 0) {
					queuedN.Add(1)
				}
			}
		}(p)
	}
	wg.Wait()
	if d := time.Since(start); queuedN.Load() != producers*each || d > 5*time.Second {
		t.Fatalf("%d of %d envelopes queued in %v with the writer stalled; want every one, without waiting", queuedN.Load(), producers*each, d)
	}
	waitUntil(t, "the writer's stalled attempt", 2*time.Second, func() bool { return attempts.Load() == 1 })
	if used := e.Metadata.Used(); used < int64(producers*each)*20<<10 {
		t.Fatalf("metadata budget %d for %d queued 20 KiB envelopes", used, producers*each)
	}
	stop := time.Now()
	rt.StopBy(time.Now().Add(400 * time.Millisecond))
	if d := time.Since(stop); d > 1500*time.Millisecond {
		t.Fatalf("the stop took %v", d)
	}
	if got := e.Stats.Dropped()["stopped"]; got != producers*each {
		t.Fatalf("stopped %d, want every one of %d envelopes (none was stored)", got, producers*each)
	}
	if now := e.Metadata.Used(); now != 0 || queued(rt) != 0 {
		t.Fatalf("metadata budget %d, %d queued after the stop", now, queued(rt))
	}
	late := outbox.NewEnvelope{Kind: wire.KindExchangeDone, Key: "ex/late/completion", CreatedAt: time.Now(), Body: json.RawMessage(`{}`)}
	var released atomic.Bool
	if rt.write(late, nil, func() { released.Store(true) }, 0, 0) || !released.Load() || e.Stats.Dropped()["stopped"] != producers*each+1 {
		t.Fatalf("an envelope offered after the stop: released %v, stopped %d", released.Load(), e.Stats.Dropped()["stopped"])
	}
	if now := e.Metadata.Used(); now != 0 {
		t.Fatalf("metadata budget %d after the late envelope", now)
	}
}

// TestHeldBytesCoversAllocation: for each envelope kind the heap an envelope keeps alive, measured
// after a GC with the envelopes referenced, is at most its retained-byte estimate (its budgets'
// charge before the carried budget is subtracted).
func TestHeldBytesCoversAllocation(t *testing.T) {
	rt, _ := queueRuntime(t, 1)
	ms := rt.opts.Masker.Get()
	h := http.Header{}
	for i := range 40 {
		h.Set(fmt.Sprintf("X-Stainless-Synthetic-%d", i), strings.Repeat("v", 200))
	}
	kept, hints, _ := headers.FilterRequest(h, ms.Masker, rt.opts.HMACKeyID, rt.opts.HMACKey)
	if len(kept) != 40 {
		t.Fatalf("kept %d of 40 allocation-test headers", len(kept))
	}
	type built struct {
		env   outbox.NewEnvelope
		extra int64
	}
	kinds := map[string]func(i int) built{
		"begin_body": func(i int) built {
			parts := make([]any, 60)
			for j := range parts {
				parts[j] = map[string]any{"role": "user", "content": fmt.Sprintf("synthetic part %d of %d %s", j, i, strings.Repeat("x", 300))}
			}
			body, _ := json.Marshal(map[string]any{"model": "m", "max_tokens": 1, "messages": parts})
			b := &hooks.Begin{Req: protocol.BeforeAuth{RequestID: fmt.Sprintf("alloc-b-%d", i), SourceFormat: "claude", Body: body, BodyLen: len(body)}, ObservedAt: time.Now()}
			in := canon.Input{Format: CanonFormat(b.Req.SourceFormat), Body: b.Req.Body, ContentType: "application/json"}
			sr, err := rt.split(context.Background(), in, int64(len(body))*4, false)
			if err != nil || sr.sp == nil {
				t.Fatalf("split: %v %q", err, sr.dropped)
			}
			env, c, err := rt.buildBegin(b, sr, kept, hints)
			if err != nil {
				t.Fatal(err)
			}
			return built{env, c.bytes()}
		},
		"begin_metadata": func(i int) built {
			b := &hooks.Begin{Req: protocol.BeforeAuth{RequestID: fmt.Sprintf("alloc-m-%d", i), SourceFormat: "claude", BodyLen: 100}, ObservedAt: time.Now()}
			env, _, err := rt.buildBegin(b, splitResult{dropped: "metadata"}, kept, hints)
			if err != nil {
				t.Fatal(err)
			}
			return built{env, 0}
		},
		"attempt": func(i int) built {
			env, err := rt.buildAttempt(&hooks.Attempt{Req: protocol.AfterAuth{RequestID: fmt.Sprintf("alloc-a-%d", i), Model: "model-x"}, Ordinal: 1, ObservedAt: time.Now()})
			if err != nil {
				t.Fatal(err)
			}
			return built{env, 0}
		},
		"completion": func(i int) built {
			d := &hooks.Done{Req: protocol.Completion{RequestID: fmt.Sprintf("alloc-c-%d", i), Outcome: "failed", Error: strings.Repeat("e", 3000)}, ObservedAt: time.Now()}
			env, err := rt.buildCompletion(d, hooks.CompletionState{})
			if err != nil {
				t.Fatal(err)
			}
			return built{env, 0}
		},
		"usage": func(i int) built {
			u := &hooks.UsageItem{Rec: protocol.Usage{RequestID: fmt.Sprintf("alloc-u-%d", i), Model: "model-x", FailureBody: strings.Repeat("f", 4000),
				ResponseHeaders: map[string][]string{"Retry-After": {"1"}}}, ObservedAt: time.Now()}
			env, err := rt.buildUsage(context.Background(), u)
			if err != nil {
				t.Fatal(err)
			}
			return built{env, 0}
		},
	}
	const n = 400
	for name, build := range kinds {
		t.Run(name, func(t *testing.T) {
			build(0) // warm up lazily built tables
			out := make([]built, n)
			var before, after runtime.MemStats
			runtime.GC()
			runtime.ReadMemStats(&before)
			for i := range out {
				out[i] = build(i)
			}
			runtime.GC()
			runtime.ReadMemStats(&after)
			var est int64
			for _, b := range out {
				est += retainedBytes(b.env, b.extra)
			}
			live := int64(after.HeapAlloc) - int64(before.HeapAlloc)
			runtime.KeepAlive(out)
			t.Logf("%s: live %d B per envelope, estimate %d B", name, live/n, est/n)
			if live > est {
				t.Fatalf("%s keeps %d B per envelope alive, over the estimate %d B", name, live/n, est/n)
			}
		})
	}
}

// speechResponse returns a non-stream speech response whose zlib (Content-Encoding deflate) body
// decodes to size bytes of synthetic binary audio, with its pool reservation taken as the hook
// takes it. Deflate declares no decoded size, so the decoder's buffer grows by doubling and ends
// with far more capacity than the decoded length.
func speechResponse(t *testing.T, e *hooks.Engine, id string, size int) *hooks.Response {
	t.Helper()
	unit := make([]byte, 4096)
	for i := range unit {
		unit[i] = byte(0x80 | (i*7+len(id))&0x7f) // never valid UTF-8, so the attachment is the decoded bytes
	}
	var z bytes.Buffer
	zw := zlib.NewWriter(&z)
	for n := 0; n < size; n += len(unit) {
		zw.Write(unit[:min(len(unit), size-n)])
	}
	zw.Close()
	body := z.Bytes()
	need := int64(len(body)) * hooks.BodyReserveFactor
	if !e.Pool.TryReserve(need) {
		t.Fatal("reserve")
	}
	return &hooks.Response{RequestID: id, SourceFormat: "openai-speech", StatusCode: 200, Body: body,
		ContentType: "audio/mpeg", ContentEncoding: "deflate", ObservedAt: time.Now(), Reserved: need}
}

// liveAfter returns the heap f leaves reachable, measured across two GCs before and after it. One
// collection can leave a large unreachable object standing (one of f's, still referenced from a
// frame the collector scanned conservatively); the second frees it.
func liveAfter(f func()) int64 {
	var before, after runtime.MemStats
	runtime.GC()
	runtime.GC()
	runtime.ReadMemStats(&before)
	f()
	runtime.GC()
	runtime.GC()
	runtime.ReadMemStats(&after)
	return int64(after.HeapAlloc) - int64(before.HeapAlloc)
}

func nonZero(d map[string]uint64) map[string]uint64 {
	out := map[string]uint64{}
	for k, v := range d {
		if v != 0 {
			out[k] = v
		}
	}
	return out
}

func queuedPieceBytes(rt *Runtime) (pieces, n int) {
	rt.q.mu.Lock()
	defer rt.q.mu.Unlock()
	for _, r := range rt.q.nodes[rt.q.head:] {
		for _, p := range r.env.Pieces {
			n += len(p.Bytes)
			pieces++
		}
	}
	return pieces, n
}

// TestQueueChargesDecodedBuffers: with the writer held, three deflate speech responses that each
// decode to 17 MiB are queued through the response builder. Each split outgrew its reservation, so
// the reservation was topped up from the pool: what the responses keep alive is at most what the pool
// and the metadata budget charged them, even when the decoder's buffer is far larger than the body it
// decoded.
func TestQueueChargesDecodedBuffers(t *testing.T) {
	rt, e := queueRuntime(t, 1)
	const n, size = 3, 17 << 20
	live := liveAfter(func() {
		for i := 0; i < n; i++ {
			rt.doResponse(speechResponse(t, e, fmt.Sprintf("speech-%d", i), size))
		}
	})
	if d := nonZero(e.Stats.Dropped()); len(d) != 0 {
		t.Fatalf("dropped %v, want none", d)
	}
	if pieces, b := queuedPieceBytes(rt); queued(rt) != n || pieces != n || b != n*size {
		t.Fatalf("%d queued with %d pieces of %d bytes, want %d of %d bytes", queued(rt), pieces, b, n, size)
	}
	meta, _ := rt.MetadataBytes()
	pool := e.Pool.Used()
	t.Logf("live %.2f MiB, metadata %.2f MiB, pool %.2f MiB", float64(live)/(1<<20), float64(meta)/(1<<20), float64(pool)/(1<<20))
	if pool < n*size || live > pool+meta {
		t.Fatalf("queued responses keep %d bytes, the pool charged %d and the metadata budget %d", live, pool, meta)
	}
	finishQueued(rt)
	if e.Pool.Used() != 0 || e.Metadata.Used() != 0 {
		t.Fatalf("pool %d, metadata %d after the writer finished", e.Pool.Used(), e.Metadata.Used())
	}
}

// imageBegin returns a gzip-encoded chat begin whose one user message carries an image as a
// base64 data URL that decodes to size bytes of synthetic binary, with its pool reservation taken
// as the hook takes it. The MIME type is lowercase, so the splitter's normalized type is a slice of
// the decoded URL string unless the queue copies it.
func imageBegin(t *testing.T, e *hooks.Engine, id string, size int) *hooks.Begin {
	t.Helper()
	img := make([]byte, size)
	for i := range img {
		img[i] = byte(0x80 | (i*7+len(id))&0x7f) // never valid UTF-8
	}
	url := "data:image/png;base64," + base64.StdEncoding.EncodeToString(img)
	body, _ := json.Marshal(map[string]any{"model": "m", "messages": []any{map[string]any{"role": "user", "content": []any{
		map[string]any{"type": "text", "text": "synthetic " + id},
		map[string]any{"type": "image_url", "image_url": map[string]any{"url": url}},
	}}}})
	var z bytes.Buffer
	zw := gzip.NewWriter(&z)
	zw.Write(body)
	zw.Close()
	gz := z.Bytes()
	h := map[string][]string{"Content-Type": {"application/json"}, "Content-Encoding": {"gzip"}}
	need := int64(len(gz))*hooks.BodyReserveFactor + hooks.HandoffHeaderBytes(h)
	if !e.Pool.TryReserve(need) {
		t.Fatal("reserve")
	}
	return &hooks.Begin{Req: protocol.BeforeAuth{RequestID: id, SourceFormat: "openai", Body: gz, BodyLen: len(gz), Headers: h},
		ObservedAt: time.Now(), Reserved: need}
}

// TestQueueChargesDataURLPieces: with the writer held, seven chat begins whose images come from
// 6 MiB data URLs are queued through the begin builder. A data URL's MIME type is parsed out of the
// whole decoded URL string, so a queued piece that kept that type uncopied would keep the URL alive
// too. What the begins keep alive is at most what the pool (topped up) and the metadata budget charged.
func TestQueueChargesDataURLPieces(t *testing.T) {
	rt, e := queueRuntime(t, 1)
	const n, size = 7, 6 << 20
	live := liveAfter(func() {
		for i := 0; i < n; i++ {
			rt.doBegin(imageBegin(t, e, fmt.Sprintf("image-%d", i), size))
		}
	})
	if d := nonZero(e.Stats.Dropped()); len(d) != 0 {
		t.Fatalf("dropped %v, want none", d)
	}
	if _, b := queuedPieceBytes(rt); queued(rt) != n || b < n*size {
		t.Fatalf("%d queued with %d piece bytes, want %d with at least %d", queued(rt), b, n, n*size)
	}
	meta, _ := rt.MetadataBytes()
	pool := e.Pool.Used()
	t.Logf("live %.2f MiB, metadata %.2f MiB, pool %.2f MiB", float64(live)/(1<<20), float64(meta)/(1<<20), float64(pool)/(1<<20))
	if live > pool+meta {
		t.Fatalf("queued begins keep %d bytes, the pool charged %d and the metadata budget %d", live, pool, meta)
	}
	finishQueued(rt)
	if e.Pool.Used() != 0 || e.Metadata.Used() != 0 {
		t.Fatalf("pool %d, metadata %d after the writer finished", e.Pool.Used(), e.Metadata.Used())
	}
}

// TestSpeechCeiling: at the per-envelope ceiling, a deflate speech response whose decoded
// body would keep more than EnvelopeMax beyond its reservation is written as metadata only
// (body_budget, never hold_oversize) with what it retains of its reservation handed to the writer;
// one just under it is queued with its body, its reservation topped up from the pool, and what it
// keeps alive stays within its charge.
func TestSpeechCeiling(t *testing.T) {
	rt, e := queueRuntime(t, 1)
	over := speechResponse(t, e, "speech-over", 30<<20)
	rt.doResponse(over)
	if d := e.Stats.Dropped(); d["body_budget"] != 1 || d["hold_oversize"] != 0 {
		t.Fatalf("dropped %v, want body_budget 1", d)
	}
	r := takeWrite(t, rt)
	var er wire.ExchangeResponse
	if err := json.Unmarshal(r.env.Body, &er); err != nil || er.Body.Dropped != wire.DroppedBodyBudget || len(r.env.Pieces) != 0 {
		t.Fatalf("response body dropped %q with %d pieces (%v), want metadata only", er.Body.Dropped, len(r.env.Pieces), err)
	}
	if kept := e.Pool.Used(); kept < retainedBytes(r.env, 0) || kept > retainedBytes(r.env, 0)+4096 {
		t.Fatalf("pool %d, want the metadata envelope's retained %d handed to the writer", kept, retainedBytes(r.env, 0))
	}
	rt.finished(r)
	if now := e.Metadata.Used(); now != 0 || e.Pool.Used() != 0 {
		t.Fatalf("metadata %d, pool %d after the writer finished", now, e.Pool.Used())
	}

	const size = 27 << 20
	live := liveAfter(func() { rt.doResponse(speechResponse(t, e, "speech-under", size)) })
	if d := nonZero(e.Stats.Dropped()); d["body_budget"] != 1 || len(d) != 1 {
		t.Fatalf("dropped %v, want only the earlier body_budget", d)
	}
	if pieces, b := queuedPieceBytes(rt); pieces != 1 || b != size {
		t.Fatalf("%d pieces of %d bytes queued, want the %d-byte body", pieces, b, size)
	}
	meta, _ := rt.MetadataBytes()
	pool := e.Pool.Used()
	t.Logf("under the ceiling: live %.2f MiB, metadata %.2f MiB, pool %.2f MiB", float64(live)/(1<<20), float64(meta)/(1<<20), float64(pool)/(1<<20))
	if pool < size || live > pool+meta {
		t.Fatalf("a queued response keeps %d bytes, the pool charged %d and the metadata budget %d", live, pool, meta)
	}
	finishQueued(rt)
	if e.Pool.Used() != 0 || e.Metadata.Used() != 0 {
		t.Fatalf("pool %d, metadata %d after the writer finished", e.Pool.Used(), e.Metadata.Used())
	}
}

// TestTopUpRefusedShedsBody: a split that outgrew its reservation and cannot be topped up (the pool
// is at its limit; for a request body, at RequestPoolPermille of it) is shed with its counter and the
// envelope written as metadata only.
func TestTopUpRefusedShedsBody(t *testing.T) {
	plain, _ := json.Marshal(map[string]any{"model": "m", "max_tokens": 1, "messages": []any{map[string]any{"role": "user",
		"content": strings.Repeat("synthetic compressible text ", (2<<20)/28)}}})
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	zw.Write(plain)
	zw.Close()
	h := http.Header{"Content-Type": {"application/json"}, "Content-Encoding": {"gzip"}}
	need := int64(gz.Len())*hooks.BodyReserveFactor + hooks.HandoffHeaderBytes(h)
	for _, c := range []struct {
		name string
		used int64 // pool bytes taken before the begin's own reservation
		shed bool
	}{{"room", 0, false}, {"request_limit", hooks.PoolBytes*hooks.RequestPoolPermille/1000 - need - 1<<20, true}} {
		t.Run(c.name, func(t *testing.T) {
			rt, e := queueRuntime(t, 1)
			if !e.Pool.TryReserve(c.used + need) {
				t.Fatal("reserve")
			}
			rt.doBegin(&hooks.Begin{Req: protocol.BeforeAuth{RequestID: "topup-" + c.name, SourceFormat: "claude", Body: gz.Bytes(), BodyLen: gz.Len(), Headers: h.Clone()},
				ObservedAt: time.Now(), Reserved: need})
			r := takeWrite(t, rt)
			var eb wire.ExchangeBegin
			if err := json.Unmarshal(r.env.Body, &eb); err != nil {
				t.Fatal(err)
			}
			if shed := eb.Body.Dropped == wire.DroppedBodyBudget; shed != c.shed || e.Stats.Dropped()["body_budget"] != map[bool]uint64{true: 1}[c.shed] {
				t.Fatalf("body dropped %q, body_budget %d; want shed %v", eb.Body.Dropped, e.Stats.Dropped()["body_budget"], c.shed)
			}
			if c.shed {
				if len(r.env.Pieces) != 0 || len(r.env.Refs) != 0 {
					t.Fatal("shed request retained pieces or refs")
				}
			} else if growth := e.Pool.Used() - c.used; eb.Body.Dropped != "" || len(r.env.Pieces) == 0 || growth <= need || growth < retainedBytes(r.env, 0) {
				t.Fatalf("expected a topped-up body, got %d pieces, dropped %q, pool %d from %d reserved", len(r.env.Pieces), eb.Body.Dropped, growth, need)
			}
			rt.finished(r)
			if e.Pool.Used() != c.used || e.Metadata.Used() != 0 {
				t.Fatalf("pool %d (want %d), metadata %d after the writer finished", e.Pool.Used(), c.used, e.Metadata.Used())
			}
		})
	}
}

// TestTopUpRefusedKeepsFallbackFields: a body whose split succeeds but whose top-up is refused is
// written as its pre-built fallback, which keeps what the split read from the body:
//   - begin: a WebSocket begin's input type, with the pool at its request limit;
//   - response: a non-stream response's id, previous id and incomplete status, from a compressed body
//     whose envelope would pass EnvelopeMax.
//
// (Before, the record was rebuilt from an empty split: the fields were lost, and a compressed body's
// status read as completed.)
func TestTopUpRefusedKeepsFallbackFields(t *testing.T) {
	gzipped := func(v any) []byte {
		plain, _ := json.Marshal(v)
		var gz bytes.Buffer
		zw := gzip.NewWriter(&gz)
		zw.Write(plain)
		zw.Close()
		return gz.Bytes()
	}
	t.Run("begin", func(t *testing.T) {
		rt, e := queueRuntime(t, 1)
		body := gzipped(map[string]any{"type": "response.create", "model": "m", "input": strings.Repeat("synthetic compressible text ", (2<<20)/28)})
		h := http.Header{"Content-Type": {"application/json"}, "Content-Encoding": {"gzip"}}
		b := &hooks.Begin{Req: protocol.BeforeAuth{RequestID: "topup-ws", SourceFormat: "openai-response", Body: body, BodyLen: len(body), Headers: h,
			Meta: protocol.Meta{RequestPath: "/v1/responses", ExecutionSessionID: "ws-synthetic"}}, ObservedAt: time.Now()}
		need := int64(len(body))*hooks.BodyReserveFactor + hooks.BeginCharge(b)
		used := hooks.PoolBytes*hooks.RequestPoolPermille/1000 - need - 1<<20
		if !e.Pool.TryReserve(used + need) {
			t.Fatal("reserve")
		}
		b.Reserved = need
		rt.doBegin(b)
		r := takeWrite(t, rt)
		var eb wire.ExchangeBegin
		if err := json.Unmarshal(r.env.Body, &eb); err != nil {
			t.Fatal(err)
		}
		if eb.Body.Dropped != wire.DroppedBodyBudget || e.Stats.Dropped()["body_budget"] != 1 || eb.InputType != "response.create" {
			t.Fatalf("body dropped %q, body_budget %d, input_type %q", eb.Body.Dropped, e.Stats.Dropped()["body_budget"], eb.InputType)
		}
		rt.finished(r)
		if e.Pool.Used() != used || e.Metadata.Used() != 0 {
			t.Fatalf("pool %d (want %d), metadata %d after the writer finished", e.Pool.Used(), used, e.Metadata.Used())
		}
	})
	t.Run("response", func(t *testing.T) {
		rt, e := queueRuntime(t, 1)
		body := gzipped(map[string]any{"id": "resp_topup", "object": "response", "previous_response_id": "resp_prev", "status": "incomplete",
			"output": []any{map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text",
				"text": strings.Repeat("synthetic compressible text ", (31<<20)/28)}}}}})
		r := &hooks.Response{RequestID: "topup-resp", SourceFormat: "openai-response", Model: "model-x", StatusCode: 200, Body: body,
			ContentType: "application/json", ContentEncoding: "gzip", ObservedAt: time.Now()}
		need := int64(len(body))*hooks.BodyReserveFactor + hooks.ResponseCharge(r)
		if !e.Pool.TryReserve(need) {
			t.Fatal("reserve")
		}
		r.Reserved = need
		rt.doResponse(r)
		w := takeWrite(t, rt)
		var er wire.ExchangeResponse
		if err := json.Unmarshal(w.env.Body, &er); err != nil {
			t.Fatal(err)
		}
		if er.Body.Dropped != wire.DroppedBodyBudget || e.Stats.Dropped()["body_budget"] != 1 {
			t.Fatalf("body dropped %q, body_budget %d: the top-up was not refused", er.Body.Dropped, e.Stats.Dropped()["body_budget"])
		}
		if er.ResponseID != "resp_topup" || er.PrevResponseID != "resp_prev" || er.TerminalStatus != "incomplete" {
			t.Fatalf("response id %q, previous %q, status %q", er.ResponseID, er.PrevResponseID, er.TerminalStatus)
		}
		rt.finished(w)
		balanced(t, rt, e)
	})
}
