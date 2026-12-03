package capture

// The order gate (order.go): an exchange's begin is queued for the writer before its attempts,
// responses and completion, whatever order capture finishes them in. These tests run the hooks for
// real and then play the workers' and the sequencer's part by hand, in the order that lost the race
// on 0.1.6 (the response's worker and the attempt's sequencer step done before the begin's split).
// The test is the writer. Every value is synthetic.

import (
	"encoding/json"
	"testing"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/hooks"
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
