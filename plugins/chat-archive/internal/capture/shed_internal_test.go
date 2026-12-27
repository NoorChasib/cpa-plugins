package capture

// The pop-time shed (plugin 0.1.7): pre-built metadata-only fallbacks with no commit callback, the
// swap at pop under metadata pressure or in a stop's last seconds, and write_shedding. The outbox
// write is replaced by a recording one where the test needs no disk. Every value is synthetic.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/hooks"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/outbox"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/protocol"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/safego"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/canon"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/headers"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/wire"
)

// fallbackOf is a body envelope's synthetic fallback: the same key and kind, metadata only.
func fallbackOf(env outbox.NewEnvelope) *outbox.NewEnvelope {
	return &outbox.NewEnvelope{Kind: env.Kind, Key: env.Key, CreatedAt: env.CreatedAt,
		Body: json.RawMessage(`{"body":{"dropped":"body_budget"},"key":"` + env.Key + `"}`)}
}

// queuedFallbackBytes is the metadata charge of the fallbacks of every queued envelope.
func queuedFallbackBytes(rt *Runtime) int64 {
	rt.q.mu.Lock()
	defer rt.q.mu.Unlock()
	var n int64
	for _, r := range rt.q.nodes[rt.q.head:] {
		n += r.fbMeta
	}
	return n
}

// commits records the commit callbacks a test's envelopes receive.
type commits struct {
	mu   sync.Mutex
	seen map[string]bool // key -> inserted
}

func (c *commits) fn(key string) func(bool) {
	return func(inserted bool) {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.seen == nil {
			c.seen = map[string]bool{}
		}
		c.seen[key] = inserted
	}
}

func (c *commits) get(key string) (inserted, called bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	inserted, called = c.seen[key]
	return inserted, called
}

// queueBody queues a body envelope as a worker does: its retained bytes reserved in the pool and
// carried, with fb as its fallback (charged at kind's tier).
func queueBody(t *testing.T, rt *Runtime, env outbox.NewEnvelope, fb *outbox.NewEnvelope, kind hooks.MetaKind, commit func(bool)) {
	t.Helper()
	n := retainedBytes(env, 0)
	if !rt.opts.Engine.Pool.TryReserve(n) {
		t.Fatal("pool refused a test body")
	}
	if !rt.writeBody("", env, fb, kind, commit, rt.poolRelease(n), n, 0) {
		t.Fatalf("%s not queued", env.Key)
	}
}

// TestShedSwapKeepsOrder: behind a held write, metadata envelopes and body envelopes are queued; the
// metadata budget is then put at 80%, so the shed holds. Every envelope is written once, in enqueue
// order. Each body with a fallback is written as that fallback (no pieces, the fallback's bytes), its
// pool bytes returned, its commit callback never called, dropped.write_shed counting it, and
// write_shedding raised. A response body whose fallback the 75% tier refuses is refused whole at
// admission (fallback_refused, metadata_budget), never queued with a body the shed cannot swap. Every
// budget returns to what the test holds.
func TestShedSwapKeepsOrder(t *testing.T) {
	rec := newGroupRecorder()
	rt, e := recordingRuntime(t, rec)
	cs := &commits{}
	want := []string{"ex/q-00000/completion"}
	if !queueEnv(rt, metaEnv(0)) {
		t.Fatal("first envelope not queued")
	}
	waitUntil(t, "the writer holding the first group", 5*time.Second, func() bool { return rec.calls.Load() == 1 })
	hold := e.Metadata.Cap() * 8 / 10
	e.Metadata.Adjust(hold)
	var bodies []outbox.NewEnvelope
	for i := 1; i <= 6; i++ {
		if i%2 == 1 {
			env := pieceEnv(i, 4096)
			if i == 5 { // a response: its fallback's tier (75%) refuses it at 80%
				n := retainedBytes(env, 0)
				if !e.Pool.TryReserve(n) {
					t.Fatal("pool")
				}
				if rt.writeBody("", env, fallbackOf(env), hooks.MetaResponse, cs.fn(env.Key), rt.poolRelease(n), n, 0) {
					t.Fatalf("%s queued with a fallback its tier refused", env.Key)
				}
				continue
			}
			queueBody(t, rt, env, fallbackOf(env), hooks.MetaBegin, cs.fn(env.Key))
			bodies = append(bodies, env)
			want = append(want, env.Key)
		} else {
			queueEnv(rt, metaEnv(i))
			want = append(want, metaEnv(i).Key)
		}
	}
	if n, m := e.Stats.Other()["fallback_refused"], e.Stats.Other()["metadata_budget.response"]; n != 1 || m != 1 {
		t.Fatalf("fallback_refused = %d, metadata_budget.response = %d, want 1 and 1", n, m)
	}
	if e.Pool.Used() != 2*retainedBytes(pieceEnv(1, 4096), 0) {
		t.Fatalf("pool %d: the refused body's bytes were not returned", e.Pool.Used())
	}
	close(rec.gate)
	waitUntil(t, "every envelope written", 5*time.Second, func() bool { k, _ := rec.written(); return len(k) == len(want) })
	waitWriterPublished(t, rt)
	keys, groups := rec.written()
	if !slices.Equal(keys, want) {
		t.Fatalf("written %v, want %v", keys, want)
	}
	byKey := map[string]outbox.NewEnvelope{}
	for _, g := range groups {
		for _, env := range g {
			byKey[env.Key] = env
		}
	}
	for _, b := range bodies {
		got := byKey[b.Key]
		ins, called := cs.get(b.Key)
		if len(got.Pieces) != 0 || len(got.Refs) != 0 || string(got.Body) != string(fallbackOf(b).Body) {
			t.Fatalf("%s not written as its fallback: pieces %d body %s", b.Key, len(got.Pieces), got.Body)
		}
		if called {
			t.Fatalf("%s: a shed body's commit callback ran (inserted %v)", b.Key, ins)
		}
	}
	if n := e.Stats.Dropped()["write_shed"]; n != 2 {
		t.Fatalf("write_shed = %d, want 2", n)
	}
	if !e.Stats.HasFault("write_shedding") || !rt.Shedding() {
		t.Fatalf("write_shedding %v, shedding %v", e.Stats.HasFault("write_shedding"), rt.Shedding())
	}
	waitUntil(t, "budgets returned", 5*time.Second, func() bool { return e.Pool.Used() == 0 && e.Metadata.Used() == hold })
	e.Metadata.Release(hold)
}

// TestShedHysteresisAndFault: the metadata condition starts at 50% and holds until the budget falls
// below 37.5%; a stop's shed starts StopMargin before its deadline, or half-way for a short stop.
// write_shedding clears ShedFaultHold after the last swap, also while the writer is idle.
func TestShedHysteresisAndFault(t *testing.T) {
	rt, e := queueRuntime(t, 1)
	e.Metadata = hooks.NewMetaBudget(1000)
	now := time.Now()
	for _, c := range []struct {
		used int64
		on   bool
	}{{499, false}, {500, true}, {400, true}, {375, true}, {374, false}, {499, false}, {600, true}} {
		e.Metadata.Adjust(c.used - e.Metadata.Used())
		if on := rt.shedder(now) != nil; on != c.on {
			t.Fatalf("metadata %d/1000: shed %v, want %v", c.used, on, c.on)
		}
	}
	e.Metadata.Release(e.Metadata.Used())
	if rt.shedder(now) != nil {
		t.Fatal("shed with an empty budget")
	}
	for _, c := range []struct{ left, at time.Duration }{{25 * time.Second, 15 * time.Second}, {20 * time.Second, 10 * time.Second},
		{6 * time.Second, 3 * time.Second}, {0, 0}} {
		if got := stopShedAt(now, now.Add(c.left)).Sub(now); got != c.at {
			t.Fatalf("stop with %v left sheds from %v, want %v", c.left, got, c.at)
		}
	}
	rt.shedFrom.Store(now.UnixNano())
	if rt.shedder(now) == nil || rt.shedder(now.Add(-time.Nanosecond)) != nil {
		t.Fatal("the stop's shed does not start at its time")
	}
	rt.shedFrom.Store(0)

	old := ShedFaultHold
	ShedFaultHold = 100 * time.Millisecond
	t.Cleanup(func() { ShedFaultHold = old })
	rec := newGroupRecorder()
	close(rec.gate)
	wr, we := recordingRuntime(t, rec)
	wr.shedFrom.Store(time.Now().UnixNano()) // as in a stop's last seconds
	env := pieceEnv(1, 1024)
	queueBody(t, wr, env, fallbackOf(env), hooks.MetaBegin, nil)
	waitUntil(t, "the body written", 5*time.Second, func() bool { k, _ := rec.written(); return len(k) == 1 })
	if !we.Stats.HasFault("write_shedding") || we.Stats.Dropped()["write_shed"] != 1 {
		t.Fatalf("after a swap: write_shedding %v, write_shed %d", we.Stats.HasFault("write_shedding"), we.Stats.Dropped()["write_shed"])
	}
	wr.shedFrom.Store(0)
	waitUntil(t, "write_shedding cleared by the idle writer", 5*time.Second, func() bool { return !we.Stats.HasFault("write_shedding") })
}

// TestShedBeginNeverPrefixBase: a begin whose body was shed at pop is stored metadata only and never
// recorded in the prefix map, so even once the archive acked it, the conversation's next begin is a
// keyframe with no base. A begin written with its body becomes the base of the one after it.
func TestShedBeginNeverPrefixBase(t *testing.T) {
	r := newRig(t, rigOpts{})
	e := r.e
	hold := e.Metadata.Cap() * 6 / 10
	e.Metadata.Adjust(hold) // the shed holds
	k1 := wire.ExchangeBeginKey("rid-shed-1", 0)
	r.ba("rid-shed-1", "turn")
	g := r.waitKeys(k1)
	waitWriterPublished(t, r.rt)
	if b := g.begin[k1]; b.Body.Dropped != wire.DroppedBodyBudget || b.Body.Base != nil || len(g.env[k1].Refs) != 0 {
		t.Fatalf("shed begin: dropped %q base %v refs %d", b.Body.Dropped, b.Body.Base, len(g.env[k1].Refs))
	}
	if e.Stats.Dropped()["write_shed"] != 1 {
		t.Fatalf("write_shed = %d", e.Stats.Dropped()["write_shed"])
	}
	e.Metadata.Release(hold) // below 37.5%: the shed ends at the next pop
	r.rt.prefix.Acked(k1)
	r.rt.prefix.mu.Lock()
	_, recorded := r.rt.prefix.byBegin[k1]
	r.rt.prefix.mu.Unlock()
	if recorded {
		t.Fatal("the shed begin is in the prefix map")
	}
	k2 := wire.ExchangeBeginKey("rid-shed-2", 0)
	r.ba("rid-shed-2", "turn")
	g = r.waitKeys(k2)
	if b := g.begin[k2]; b.Body.Dropped != "" || b.Body.Base != nil || len(g.env[k2].Refs) == 0 {
		t.Fatalf("begin after the shed one: dropped %q base %v refs %d", b.Body.Dropped, b.Body.Base, len(g.env[k2].Refs))
	}
	waitUntil(t, "the second begin recorded", 5*time.Second, func() bool {
		r.rt.prefix.mu.Lock()
		defer r.rt.prefix.mu.Unlock()
		return r.rt.prefix.byBegin[k2] != nil
	})
	r.rt.prefix.Acked(k2)
	k3 := wire.ExchangeBeginKey("rid-shed-3", 0)
	r.ba("rid-shed-3", "turn")
	g = r.waitKeys(k3)
	if b := g.begin[k3].Body.Base; b == nil || b.Key != k2 {
		t.Fatalf("third begin's base %+v, want the second begin", b)
	}
	for _, k := range []string{k2, k3} {
		if b := g.begin[k].Body.Base; b != nil && b.Key == k1 {
			t.Fatalf("%s names the shed begin as its base", k)
		}
	}
}

// TestStopWritesMetadataFirst: with the writer held in a write and bodies and metadata queued behind
// it, a stop whose shed point passes before the write returns writes every queued envelope, in order,
// each body as its fallback, before the deadline; a stop that frees the writer before its shed point
// writes the bodies whole.
func TestStopWritesMetadataFirst(t *testing.T) {
	for _, late := range []bool{true, false} {
		t.Run(fmt.Sprintf("released_after_shed_point_%v", late), func(t *testing.T) {
			rec := newGroupRecorder()
			rt, e := recordingRuntime(t, rec)
			want := []string{metaEnv(0).Key}
			queueEnv(rt, metaEnv(0))
			waitUntil(t, "the writer holding the first group", 5*time.Second, func() bool { return rec.calls.Load() == 1 })
			for i := 1; i <= 40; i++ {
				if i%2 == 1 {
					env := pieceEnv(i, 2048)
					queueBody(t, rt, env, fallbackOf(env), hooks.MetaBegin, nil)
					want = append(want, env.Key)
				} else {
					queueEnv(rt, metaEnv(i))
					want = append(want, metaEnv(i).Key)
				}
			}
			start := time.Now()
			deadline := start.Add(4 * time.Second) // the shed starts 2 s in
			release := 200 * time.Millisecond
			if late {
				release = 2500 * time.Millisecond
			}
			time.AfterFunc(release, func() { close(rec.gate) })
			rt.StopBy(deadline)
			if d := time.Since(start); d > 4*time.Second+500*time.Millisecond {
				t.Fatalf("StopBy took %v", d)
			}
			keys, groups := rec.written()
			if !slices.Equal(keys, want) {
				t.Fatalf("written %d envelopes %v, want %d in order", len(keys), keys, len(want))
			}
			pieces := 0
			for _, g := range groups {
				for _, env := range g {
					pieces += len(env.Pieces)
				}
			}
			shed := e.Stats.Dropped()["write_shed"]
			if late && (shed != 20 || pieces != 0) || !late && (shed != 0 || pieces != 20) {
				t.Fatalf("write_shed %d, pieces written %d", shed, pieces)
			}
			if d := e.Stats.Dropped()["stopped"]; d != 0 {
				t.Fatalf("stopped = %d", d)
			}
			if e.Pool.Used() != 0 || e.Metadata.Used() != 0 {
				t.Fatalf("budgets left: pool %d metadata %d", e.Pool.Used(), e.Metadata.Used())
			}
		})
	}
}

// TestFallbackRefusedNeverUnsheddable: with the metadata budget at 80%, so the
// shed is already on, a response body whose fallback its 75% tier refuses is refused whole at
// admission (fallback_refused, metadata_budget) instead of being queued with a body the shed cannot
// swap; a begin body, whose tier still admits its fallback, is queued with it. A stop whose writer is
// released only after the stop's shed point then writes no piece: every body queued is written as its
// fallback, in its place. (Before, the response was queued without a fallback and written whole in the
// stop's last seconds, ahead of the metadata behind it.)
func TestFallbackRefusedNeverUnsheddable(t *testing.T) {
	rec := newGroupRecorder()
	rt, e := recordingRuntime(t, rec)
	queueEnv(rt, metaEnv(0))
	waitUntil(t, "the writer holding the first group", 5*time.Second, func() bool { return rec.calls.Load() == 1 })
	fill := e.Metadata.Cap() * 8 / 10
	e.Metadata.Adjust(fill)
	resp := pieceEnv(1, 4096)
	n := retainedBytes(resp, 0)
	if !e.Pool.TryReserve(n) {
		t.Fatal("pool")
	}
	if rt.writeBody("", resp, fallbackOf(resp), hooks.MetaResponse, nil, rt.poolRelease(n), n, 0) {
		t.Fatal("a response body was queued although its fallback's tier refused it")
	}
	begin := pieceEnv(2, 4096)
	queueBody(t, rt, begin, fallbackOf(begin), hooks.MetaBegin, nil)
	queueEnv(rt, metaEnv(3))
	rt.q.mu.Lock()
	for _, r := range rt.q.nodes[rt.q.head:] {
		if len(r.env.Pieces) > 0 && r.fb == nil {
			rt.q.mu.Unlock()
			t.Fatalf("%s queued with pieces and no fallback", r.env.Key)
		}
	}
	rt.q.mu.Unlock()
	if o := e.Stats.Other(); o["fallback_refused"] != 1 || o["metadata_budget.response"] != 1 {
		t.Fatalf("counters %v", o)
	}
	e.Metadata.Release(fill)
	time.AfterFunc(1500*time.Millisecond, func() { close(rec.gate) }) // the shed starts 1 s in
	rt.StopBy(time.Now().Add(2 * time.Second))
	keys, groups := rec.written()
	if want := []string{metaEnv(0).Key, begin.Key, metaEnv(3).Key}; !slices.Equal(keys, want) {
		t.Fatalf("written %v, want %v", keys, want)
	}
	for _, g := range groups {
		for _, env := range g {
			if len(env.Pieces) != 0 {
				t.Fatalf("%s written with %d pieces after the stop's shed point", env.Key, len(env.Pieces))
			}
		}
	}
	if e.Stats.Dropped()["write_shed"] != 1 || e.Stats.Dropped()["stopped"] != 0 || e.Pool.Used() != 0 || e.Metadata.Used() != 0 {
		t.Fatalf("dropped %v, pool %d, metadata %d", e.Stats.Dropped(), e.Pool.Used(), e.Metadata.Used())
	}
}

// TestFallbackIsTheEnvelopeMetadataOnly: a body begin's and a non-stream response's fallbacks are the
// same envelopes (key, kind, every metadata field, the response id read from the body included) with
// the metadata-only body marked body_budget, no refs and no pieces. An envelope without pieces gets no
// fallback.
func TestFallbackIsTheEnvelopeMetadataOnly(t *testing.T) {
	rt, _ := queueRuntime(t, 1)
	ms := rt.opts.Masker.Get()
	h := http.Header{"X-Request-Id": {"value"}}
	kept, hints, _ := headers.FilterRequest(h, ms.Masker, rt.opts.HMACKeyID, rt.opts.HMACKey)
	body := []byte(`{"model":"m","max_tokens":1,"messages":[{"role":"user","content":"synthetic question"}]}`)
	b := &hooks.Begin{Req: protocol.BeforeAuth{RequestID: "fb-1", SourceFormat: "claude", Body: body, BodyLen: len(body), Headers: h}, InputSeq: 1, ObservedAt: time.Now()}
	sr, err := rt.split(context.Background(), canon.Input{Format: CanonFormat("claude"), Body: body, ContentType: "application/json"}, int64(len(body))*4, false)
	if err != nil || sr.sp == nil {
		t.Fatal(err, sr.dropped)
	}
	env, fb, _, err := rt.buildBeginFB(b, sr, kept, hints, true)
	if err != nil || fb == nil || len(env.Pieces) == 0 {
		t.Fatalf("begin: err %v fallback %v pieces %d", err, fb != nil, len(env.Pieces))
	}
	var full, meta wire.ExchangeBegin
	if err := json.Unmarshal(env.Body, &full); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(fb.Body, &meta); err != nil {
		t.Fatal(err)
	}
	wantHeaders := []wire.Header{{Name: "x-request-id", Values: []string{"value"}}}
	if full.InputSeq != 1 || !reflect.DeepEqual(full.Headers, wantHeaders) || fb.Key != env.Key || fb.Kind != env.Kind ||
		len(fb.Refs)+len(fb.Pieces) != 0 || meta.Body.Dropped != wire.DroppedBodyBudget || meta.Body.RawLen != int64(len(body)) {
		t.Fatalf("begin fallback %+v of %+v", meta, full)
	}
	full.Body = meta.Body
	if !reflect.DeepEqual(meta, full) {
		t.Fatal("begin fallback changed metadata")
	}
	if _, fb2, _, _ := rt.buildBeginFB(b, splitResult{dropped: "metadata"}, kept, hints, true); fb2 != nil {
		t.Fatal("a metadata-only begin got a fallback")
	}
	rbody := []byte(`{"id":"resp_fb","object":"response","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"synthetic answer"}]}]}`)
	r := &hooks.Response{RequestID: "fb-1", SourceFormat: "openai-response", StatusCode: 200, Body: rbody, ContentType: "application/json", ObservedAt: time.Now()}
	rsr, err := rt.split(context.Background(), canon.Input{Format: CanonFormat("openai-response"), Body: rbody, ContentType: "application/json"}, int64(len(rbody))*4, true)
	if err != nil || rsr.sp == nil {
		t.Fatal(err, rsr.dropped)
	}
	renv, rfb, _, _, err := rt.buildResponseFB(r, rsr, true)
	if err != nil || rfb == nil || len(renv.Pieces) == 0 {
		t.Fatalf("response: err %v fallback %v pieces %d", err, rfb != nil, len(renv.Pieces))
	}
	var rfull, rmeta wire.ExchangeResponse
	if err := json.Unmarshal(renv.Body, &rfull); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(rfb.Body, &rmeta); err != nil {
		t.Fatal(err)
	}
	if rfb.Kind != renv.Kind || rfb.Key != renv.Key || len(rfb.Refs)+len(rfb.Pieces) != 0 ||
		rmeta.Body.Dropped != wire.DroppedBodyBudget || rmeta.Body.RawLen != int64(len(rbody)) || rmeta.ResponseID != "resp_fb" || rmeta.StatusCode != 200 {
		t.Fatalf("response fallback %+v of %+v", rmeta, rfull)
	}
	rfull.Body = rmeta.Body
	if !reflect.DeepEqual(rmeta, rfull) {
		t.Fatal("response fallback changed metadata")
	}
}

// TestShedFaultClearedAtRestart: a stop's shed raises write_shedding in the retiring writer. The
// replacement runtime (a reconfigure's, on the same engine and so the same faults) starts with the
// fault down in its own writer state and never sheds; the fault must not stay raised. (Before, only a
// later swap in the replacement could clear it, so it stayed raised indefinitely.)
func TestShedFaultClearedAtRestart(t *testing.T) {
	old := ShedFaultHold
	ShedFaultHold = 100 * time.Millisecond
	t.Cleanup(func() { ShedFaultHold = old })
	rec := newGroupRecorder()
	close(rec.gate)
	wr, e := recordingRuntime(t, rec)
	wr.shedFrom.Store(time.Now().UnixNano()) // as in a stop's last seconds
	env := pieceEnv(1, 1024)
	queueBody(t, wr, env, fallbackOf(env), hooks.MetaBegin, nil)
	waitUntil(t, "the body written", 5*time.Second, func() bool { k, _ := rec.written(); return len(k) == 1 })
	if !e.Stats.HasFault("write_shedding") {
		t.Fatal("write_shedding not raised by the swap")
	}
	wr.StopBy(time.Now().Add(2 * time.Second))

	nr := &Runtime{opts: wr.opts, prefix: NewPrefixMap()}
	nr.initContexts()
	nr.obWrite = rec.write
	safego.Loop(nr.writerCtx, &nr.writerWG, "writer", e.Stats.Panic, nr.writer)
	t.Cleanup(func() { nr.StopBy(time.Now().Add(2 * time.Second)) })
	queueEnv(nr, metaEnv(2))
	waitUntil(t, "the replacement's envelope written", 5*time.Second, func() bool { k, _ := rec.written(); return len(k) == 2 })
	time.Sleep(3 * ShedFaultHold)
	if e.Stats.HasFault("write_shedding") || e.Stats.Dropped()["write_shed"] != 1 {
		t.Fatalf("after the restart: write_shedding %v, write_shed %d", e.Stats.HasFault("write_shedding"), e.Stats.Dropped()["write_shed"])
	}
}

// TestStopPastDeadlineCountsBodiesStoppedOnly: the writer is held in a write past a stop's deadline,
// with bodies (with fallbacks) and metadata queued behind it. Nothing is written: every envelope is
// counted dropped.stopped once, and no body is also counted write_shed, since nothing is swapped after
// the stop's cut. Every budget returns to 0. (Before, the writer still swapped each queued body after
// the cut, so each counted both write_shed and stopped.)
func TestStopPastDeadlineCountsBodiesStoppedOnly(t *testing.T) {
	rec := newGroupRecorder()
	rt, e := recordingRuntime(t, rec)
	queueEnv(rt, metaEnv(0))
	waitUntil(t, "the writer holding the first group", 5*time.Second, func() bool { return rec.calls.Load() == 1 })
	const bodies, metas = 10, 10
	for i := 1; i <= bodies+metas; i++ {
		if i%2 == 1 {
			env := pieceEnv(i, 2048)
			queueBody(t, rt, env, fallbackOf(env), hooks.MetaBegin, nil)
		} else {
			queueEnv(rt, metaEnv(i))
		}
	}
	rt.StopBy(time.Now().Add(time.Second)) // the held write never returns before the deadline
	if keys, _ := rec.written(); len(keys) != 0 {
		t.Fatalf("written %v after the deadline", keys)
	}
	d := e.Stats.Dropped()
	if d["write_shed"] != 0 || d["stopped"] != 1+bodies+metas {
		t.Fatalf("write_shed %d (want 0), stopped %d (want %d)", d["write_shed"], d["stopped"], 1+bodies+metas)
	}
	if e.Pool.Used() != 0 || e.Metadata.Used() != 0 {
		t.Fatalf("budgets left: pool %d metadata %d", e.Pool.Used(), e.Metadata.Used())
	}
}

// TestPopShedLeavesBodyAfterFullGroup: under the shed, the writer pops a group of metadata envelopes
// that fills it; the body queued next is not swapped, since the group cannot take it. That group's
// commit takes the metadata budget below the shed's off point, so the next pop takes the body whole,
// with its pieces and its commit. (Before, the body was swapped for its fallback while still queued,
// counted write_shed, and written metadata only although the shed had ended.)
func TestPopShedLeavesBodyAfterFullGroup(t *testing.T) {
	old := groupMetaEnvelopes
	groupMetaEnvelopes = 2
	t.Cleanup(func() { groupMetaEnvelopes = old })
	rt, e := queueRuntime(t, 1)
	queueEnv(rt, metaEnv(0))
	queueEnv(rt, metaEnv(1))
	env := pieceEnv(2, 4096)
	cs := &commits{}
	queueBody(t, rt, env, fallbackOf(env), hooks.MetaBegin, cs.fn(env.Key))
	hold := e.Metadata.Cap() * 8 / 10
	e.Metadata.Adjust(hold) // the shed holds
	var g writeGroup
	rt.q.popShed(&g, rt.shedder(time.Now()))
	if len(g.reqs) != 2 || e.Stats.Dropped()["write_shed"] != 0 {
		t.Fatalf("first group %d envelopes, write_shed %d: the body after the full group was swapped", len(g.reqs), e.Stats.Dropped()["write_shed"])
	}
	for _, r := range g.reqs {
		rt.finished(r)
	}
	e.Metadata.Adjust(-hold) // the group's commit, and the pressure behind it, cleared
	var g2 writeGroup
	rt.q.popShed(&g2, rt.shedder(time.Now()))
	if len(g2.reqs) != 1 || len(g2.reqs[0].env.Pieces) != 1 || g2.reqs[0].commit == nil || e.Stats.Dropped()["write_shed"] != 0 {
		t.Fatalf("second group %d envelopes, write_shed %d: the body was not taken whole", len(g2.reqs), e.Stats.Dropped()["write_shed"])
	}
	g2.reqs[0].commit(true)
	rt.finished(g2.reqs[0])
	if inserted, called := cs.get(env.Key); !inserted || !called {
		t.Fatal("the body's commit callback did not run")
	}
	if e.Pool.Used() != 0 || e.Metadata.Used() != 0 {
		t.Fatalf("budgets left: pool %d metadata %d", e.Pool.Used(), e.Metadata.Used())
	}
}
