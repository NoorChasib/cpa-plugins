package capture

// The order gate (order.go): an exchange's begin is queued for the writer before its attempts,
// responses and completion, whatever order capture finishes them in. These tests run the hooks for
// real and then play the workers' and the sequencer's part by hand, in the order that lost the race
// on 0.1.6 (the response's worker and the attempt's sequencer step done before the begin's split).
// The test is the writer. Every value is synthetic.

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/hooks"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/outbox"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/protocol"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/safego"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/wire"
)

// orderRig is a runtime with no goroutines (the test is the workers, the sequencer and the writer) on
// an engine whose hooks run for real.
type orderRig struct {
	t  *testing.T
	rt *Runtime
	e  *hooks.Engine
	sq *seqState
}

func newOrderRig(t *testing.T) *orderRig {
	t.Helper()
	rt, e := queueRuntime(t, 1)
	e.SetConfig(&hooks.Config{Configured: true, Capture: "full", MaxRPC: 1 << 20})
	e.Start()
	return &orderRig{t: t, rt: rt, e: e, sq: newSeqState()}
}

var orderMeta = map[string]any{"request_path": "/v1/responses"}

func (o *orderRig) beforeAuth(rid string) {
	o.e.BeforeAuth(rawJSON(map[string]any{"RequestID": rid, "SourceFormat": "openai-response", "Model": "model-x", "RequestedModel": "model-x",
		"Body": []byte(`{"model":"model-x","input":"synthetic order request"}`), "Metadata": orderMeta}))
}

func (o *orderRig) afterAuth(rid string) {
	o.e.AfterAuth(rawJSON(map[string]any{"RequestID": rid, "ToFormat": "codex", "Model": "model-x", "Metadata": orderMeta}))
}

func (o *orderRig) response(rid string) {
	o.e.Response(rawJSON(map[string]any{"RequestID": rid, "SourceFormat": "openai-response", "Model": "model-x", "RequestedModel": "model-x",
		"ResponseHeaders": map[string][]string{"Content-Type": {"application/json"}}, "OriginalRequest": []byte("{}"),
		"Body": []byte(`{"id":"resp-1","object":"response","status":"completed","output":[]}`), "StatusCode": 200, "Metadata": orderMeta}))
}

func (o *orderRig) complete(rid string) {
	o.e.Complete(rawJSON(map[string]any{"RequestID": rid, "SourceFormat": "openai-response", "Model": "model-x", "RequestedModel": "model-x",
		"Outcome": "succeeded", "StatusCode": 200, "Metadata": orderMeta}))
}

// handoff takes the next Handoff item; control the next Control item.
func (o *orderRig) handoff() hooks.Work {
	o.t.Helper()
	select {
	case w := <-o.e.Handoff:
		return w
	default:
		o.t.Fatal("no Handoff item")
		return hooks.Work{}
	}
}

func (o *orderRig) control() hooks.Control {
	o.t.Helper()
	select {
	case c := <-o.e.Control:
		return c
	default:
		o.t.Fatal("no Control item")
		return hooks.Control{}
	}
}

// kinds pops everything queued for the writer and returns its kinds, in queue order, returning
// each envelope's budgets as the writer would.
func (o *orderRig) kinds() []string {
	var out []string
	for {
		r, ok := popOne(o.rt)
		if !ok {
			return out
		}
		out = append(out, keyKindOf(r.env.Key))
		o.rt.finished(r)
	}
}

// keyKindOf names an exchange key's part (begin, attempt, response, completion).
func keyKindOf(k string) string {
	var parts [4]string
	n := 0
	for i, j := 0, 0; i <= len(k) && n < 4; i++ {
		if i == len(k) || k[i] == '/' {
			parts[n] = k[j:i]
			n++
			j = i + 1
		}
	}
	return parts[2]
}

func sameKinds(got []string, want ...string) bool {
	b1, _ := json.Marshal(got)
	b2, _ := json.Marshal(want)
	return string(b1) == string(b2)
}

// TestOrderGateBeginFirst: the response's worker and the attempt's sequencer step finish before the
// begin's worker (the 0.1.6 interleaving with two or more workers). The attempt and the response are
// held, then queued right behind the begin; the completion, deferred for the begin's work, comes last.
// Without the gate the response and the attempt are queued first.
func TestOrderGateBeginFirst(t *testing.T) {
	o := newOrderRig(t)
	const rid = "og-1"
	o.beforeAuth(rid)
	o.afterAuth(rid)
	o.response(rid)
	o.complete(rid)
	begin, resp := o.handoff(), o.handoff()
	att, done := o.control(), o.control()
	if begin.Begin == nil || resp.Response == nil || att.Attempt == nil || done.Done == nil {
		t.Fatalf("hook queues: %+v %+v %+v %+v", begin, resp, att, done)
	}
	if n := o.e.BeginsOpen(rid); n != 1 {
		t.Fatalf("open begins after the hook: %d", n)
	}
	o.rt.doWork(resp)
	o.rt.onControl(o.sq, att)
	o.rt.onControl(o.sq, done) // deferred: the begin's work is pending
	if q, held := queued(o.rt), o.rt.heldRecords(); q != 0 || held != 2 {
		t.Fatalf("before the begin: %d queued, %d held; want 0 and 2", q, held)
	}
	o.rt.doWork(begin)
	if got := o.kinds(); !sameKinds(got, "begin", "response", "attempt", "completion") {
		t.Fatalf("queue order %v", got)
	}
	if n := o.e.Stats.Other()["order_held"]; n != 2 {
		t.Fatalf("order_held = %d, want 2", n)
	}
	if o.rt.heldRecords() != 0 || o.e.BeginsOpen(rid) != 0 || o.e.Metadata.Used() != 0 {
		t.Fatalf("left: held %d, open %d, metadata %d", o.rt.heldRecords(), o.e.BeginsOpen(rid), o.e.Metadata.Used())
	}
}

// TestOrderGateMetadataBegin: a begin written metadata only (no room for its body in the pool's
// request share) goes through Control while its response's body goes to a worker; the worker finishing
// first holds the response until the sequencer queues the begin.
func TestOrderGateMetadataBegin(t *testing.T) {
	o := newOrderRig(t)
	const rid = "og-2"
	if !o.e.Pool.TryReserve(o.e.Pool.Cap() * hooks.RequestPoolPermille / 1000) {
		t.Fatal("pool")
	}
	o.beforeAuth(rid)
	o.response(rid)
	beginC, resp := o.control(), o.handoff()
	if beginC.Begin == nil || resp.Response == nil {
		t.Fatalf("hook queues: %+v %+v", beginC, resp)
	}
	o.rt.doWork(resp)
	if queued(o.rt) != 0 || o.rt.heldRecords() != 1 {
		t.Fatalf("before the begin: %d queued, %d held", queued(o.rt), o.rt.heldRecords())
	}
	o.rt.onControl(o.sq, beginC)
	if got := o.kinds(); !sameKinds(got, "begin", "response") {
		t.Fatalf("queue order %v", got)
	}
}

// TestOrderGateRefusedBegin: a begin its metadata tier refuses (no body room, metadata at 87.5%) never
// opens, so its response, admitted with its body, is queued at once and nothing is held.
func TestOrderGateRefusedBegin(t *testing.T) {
	o := newOrderRig(t)
	const rid = "og-3"
	if !o.e.Pool.TryReserve(o.e.Pool.Cap() * hooks.RequestPoolPermille / 1000) {
		t.Fatal("pool")
	}
	fill := o.e.Metadata.Cap()*7/8 + 1
	o.e.Metadata.Adjust(fill)
	o.beforeAuth(rid)
	if o.e.Stats.Other()["metadata_budget.begin"] != 1 || o.e.BeginsOpen(rid) != 0 {
		t.Fatalf("the begin was not refused by its tier: %v, open %d", o.e.Stats.Other(), o.e.BeginsOpen(rid))
	}
	o.e.Metadata.Release(fill) // room again for the response's fallback
	o.response(rid)
	o.rt.doWork(o.handoff())
	if got := o.kinds(); !sameKinds(got, "response") || o.rt.heldRecords() != 0 {
		t.Fatalf("queue %v, held %d", got, o.rt.heldRecords())
	}
}

// TestOrderGateBeginDropped: a begin dropped after its hook admitted it (here a stop's drain) ends like
// a queued one: what it held is queued without it. A begin opened but never queued (its Control send
// failed after the open) leaves its held records to the RequestID's next record or the sweep.
func TestOrderGateBeginDropped(t *testing.T) {
	o := newOrderRig(t)
	const rid = "og-4"
	o.beforeAuth(rid)
	o.response(rid)
	begin, resp := o.handoff(), o.handoff()
	o.rt.doWork(resp)
	if o.rt.heldRecords() != 1 {
		t.Fatalf("held %d", o.rt.heldRecords())
	}
	o.e.Handoff <- begin // back on the queue for the drain
	o.rt.drainChannels()
	if got := o.kinds(); !sameKinds(got, "response") || o.e.Stats.Dropped()["stopped"] != 1 || o.e.BeginsOpen(rid) != 0 {
		t.Fatalf("after the drain: queue %v, stopped %d, open %d", got, o.e.Stats.Dropped()["stopped"], o.e.BeginsOpen(rid))
	}

	// Opened, then closed without endBegin: the sweep queues what it held.
	const rid2 = "og-5"
	o.afterAuth(rid2) // creates the entry
	o.e.With(rid2, false, func(en *hooks.Entry) { en.BeginsOpen++ })
	o.rt.onControl(o.sq, o.control())
	if o.rt.heldRecords() != 1 {
		t.Fatalf("held %d", o.rt.heldRecords())
	}
	o.rt.releaseClosed() // still open: kept
	if o.rt.heldRecords() != 1 {
		t.Fatalf("released while open")
	}
	o.e.With(rid2, false, func(en *hooks.Entry) { en.BeginsOpen-- })
	o.rt.releaseClosed()
	if got := o.kinds(); !sameKinds(got, "attempt") || o.rt.heldRecords() != 0 {
		t.Fatalf("after the sweep: queue %v, held %d", got, o.rt.heldRecords())
	}
}

// TestOrderGateUsageNotGated: usage records have their own keys and are never held.
func TestOrderGateUsageNotGated(t *testing.T) {
	if gated(wire.KindUsage) || gated(wire.KindExchangeBegin) || !gated(wire.KindExchangeResponse) || !gated(wire.KindExchangeAttempt) || !gated(wire.KindExchangeDone) {
		t.Fatal("gated kinds")
	}
}

// fillRequestShare reserves the pool's request share, so a begin is queued metadata only (Control).
func (o *orderRig) fillRequestShare() {
	o.t.Helper()
	if !o.e.Pool.TryReserve(o.e.Pool.Cap() * hooks.RequestPoolPermille / 1000) {
		o.t.Fatal("pool")
	}
}

// openBegin marks one begin of rid open without queueing it (a begin its hook opened whose item the
// test never hands over), creating the entry with an after-auth first.
func (o *orderRig) openBegin(rid string) {
	o.afterAuth(rid)
	o.e.With(rid, false, func(en *hooks.Entry) { en.BeginsOpen++ })
}

// TestOrderGateEntryClosedWhileBeginOpen (Fable, round 0): a reused RequestID's next lifecycle opens
// its begin (metadata only, on Control) before the sequencer takes the earlier lifecycle's completion,
// which closes the entry. The open count goes to the RequestID's tombstone and back to the entry its
// next hook creates, so the next lifecycle's response is still held behind its begin. (Before, the
// count closed with the entry and the response was queued ahead of its begin.)
func TestOrderGateEntryClosedWhileBeginOpen(t *testing.T) {
	o := newOrderRig(t)
	const rid = "og-6"
	o.beforeAuth(rid)
	o.rt.doWork(o.handoff())
	o.complete(rid)
	o.fillRequestShare()
	o.beforeAuth(rid) // the next lifecycle's begin, metadata only
	done1, begin2 := o.control(), o.control()
	if done1.Done == nil || begin2.Begin == nil {
		t.Fatalf("control: %+v %+v", done1, begin2)
	}
	o.rt.onControl(o.sq, done1)
	if o.e.With(rid, false, func(*hooks.Entry) {}) {
		t.Fatal("the earlier completion did not close the entry")
	}
	if n := o.e.BeginsOpen(rid); n != 1 {
		t.Fatalf("open begins after the entry closed: %d, want 1", n)
	}
	o.response(rid)
	o.rt.doWork(o.handoff())
	o.rt.onControl(o.sq, begin2)
	if got := o.kinds(); !sameKinds(got, "begin", "begin", "completion", "response") {
		t.Fatalf("queue order %v", got)
	}
	if o.rt.heldRecords() != 0 || o.e.BeginsOpen(rid) != 0 {
		t.Fatalf("left: held %d, open %d", o.rt.heldRecords(), o.e.BeginsOpen(rid))
	}
}

// TestOrderGateReleasePaths (Fable, round 0): every path that ends an open begin without queueing it
// queues what the begin held, and a stop queues what is left.
//   - split_failure: the begin's split fails (the runtime is stopping); doBegin's deferred endBegin
//     releases the held response.
//   - control_begin_drained: a metadata-only begin still on Control at a stop's drain ends there.
//   - sweep_tick: a begin closed without endBegin; the stream goroutine's tick releases what it held.
//   - stop: a begin that never ends; StopBy queues the held records before the writer's last flush,
//     so they are counted (stopped here: no writer) and their budgets returned.
func TestOrderGateReleasePaths(t *testing.T) {
	t.Run("split_failure", func(t *testing.T) {
		o := newOrderRig(t)
		const rid = "og-7"
		o.beforeAuth(rid)
		o.response(rid)
		begin, resp := o.handoff(), o.handoff()
		o.rt.doWork(resp)
		if o.rt.heldRecords() != 1 {
			t.Fatalf("held %d", o.rt.heldRecords())
		}
		o.rt.drainStop() // the begin's split now fails: errStopped
		o.rt.doWork(begin)
		if got := o.kinds(); !sameKinds(got, "response") || o.e.Stats.Dropped()["stopped"] != 1 || o.e.BeginsOpen(rid) != 0 {
			t.Fatalf("queue %v, stopped %d, open %d", got, o.e.Stats.Dropped()["stopped"], o.e.BeginsOpen(rid))
		}
	})
	t.Run("control_begin_drained", func(t *testing.T) {
		o := newOrderRig(t)
		const rid = "og-10"
		o.fillRequestShare()
		o.beforeAuth(rid)
		o.response(rid)
		beginC, resp := o.control(), o.handoff()
		o.rt.doWork(resp)
		if o.rt.heldRecords() != 1 {
			t.Fatalf("held %d", o.rt.heldRecords())
		}
		o.e.Control <- beginC // still queued at the stop
		o.rt.drainChannels()
		if got := o.kinds(); !sameKinds(got, "response") || o.e.Stats.Dropped()["stopped"] != 1 || o.e.BeginsOpen(rid) != 0 {
			t.Fatalf("queue %v, stopped %d, open %d", got, o.e.Stats.Dropped()["stopped"], o.e.BeginsOpen(rid))
		}
		if o.e.Metadata.Used() != 0 {
			t.Fatalf("metadata %d: the drained begin's charge was not returned", o.e.Metadata.Used())
		}
	})
	t.Run("sweep_tick", func(t *testing.T) {
		old := SweepInterval
		SweepInterval = 20 * time.Millisecond
		t.Cleanup(func() { SweepInterval = old })
		o := newOrderRig(t)
		const rid = "og-9"
		o.openBegin(rid)
		o.rt.onControl(o.sq, o.control())
		o.e.With(rid, false, func(en *hooks.Entry) { en.BeginsOpen-- }) // closed without endBegin
		if o.rt.heldRecords() != 1 {
			t.Fatalf("held %d", o.rt.heldRecords())
		}
		safego.Loop(o.rt.seqCtx, &o.rt.seqWG, "stream", o.e.Stats.Panic, o.rt.sequencer)
		t.Cleanup(func() { o.rt.seqCancel(); o.rt.seqWG.Wait() })
		waitUntil(t, "the tick releasing the held attempt", 5*time.Second, func() bool { return o.rt.heldRecords() == 0 && queued(o.rt) == 1 })
	})
	t.Run("stop", func(t *testing.T) {
		o := newOrderRig(t)
		const rid = "og-8"
		o.openBegin(rid)
		o.rt.onControl(o.sq, o.control())
		if o.rt.heldRecords() != 1 || o.e.Metadata.Used() == 0 {
			t.Fatalf("held %d, metadata %d", o.rt.heldRecords(), o.e.Metadata.Used())
		}
		o.rt.StopBy(time.Now().Add(time.Second))
		if o.rt.heldRecords() != 0 || o.e.Stats.Dropped()["stopped"] != 1 || o.e.Metadata.Used() != 0 {
			t.Fatalf("after the stop: held %d, stopped %d, metadata %d", o.rt.heldRecords(), o.e.Stats.Dropped()["stopped"], o.e.Metadata.Used())
		}
	})
}

// TestOrderGateHoldsCompletion (Fable, round 0): a completion queued while its RequestID has an open
// begin waits in the gate and is queued right behind that begin.
func TestOrderGateHoldsCompletion(t *testing.T) {
	o := newOrderRig(t)
	const rid = "og-11"
	o.openBegin(rid)
	o.rt.onControl(o.sq, o.control()) // the after-auth's attempt, held
	d := &hooks.Done{Req: protocol.Completion{RequestID: rid, Outcome: "succeeded"}, ObservedAt: time.Now()}
	o.rt.writeCompletion(d, hooks.CompletionState{})
	if q, held := queued(o.rt), o.rt.heldRecords(); q != 0 || held != 2 {
		t.Fatalf("with the begin open: %d queued, %d held; want 0 and 2", q, held)
	}
	begin := outbox.NewEnvelope{Kind: wire.KindExchangeBegin, Key: wire.ExchangeBeginKey(rid, 0), CreatedAt: time.Now(),
		Body: json.RawMessage(`{"request_id":"og-11"}`)}
	if !o.rt.endBegin(rid, func() bool { return o.rt.enqueue(rid, begin, nil, nil, 0, 0, 0) }) {
		t.Fatal("begin not queued")
	}
	if got := o.kinds(); !sameKinds(got, "begin", "attempt", "completion") {
		t.Fatalf("queue order %v", got)
	}
	if o.e.Metadata.Used() != 0 {
		t.Fatalf("metadata %d", o.e.Metadata.Used())
	}
}
