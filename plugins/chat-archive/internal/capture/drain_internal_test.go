package capture

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/hooks"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/outbox"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/protocol"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/safego"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/mask"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/wire"
)

// stoppingRuntime is a runtime whose workers and stream goroutine are already gone (the drain
// bound passed), so StopBy drains the queues. withWriter starts the writer.
func stoppingRuntime(t *testing.T, withWriter bool) (*Runtime, *hooks.Engine, *outbox.Outbox) {
	t.Helper()
	e := hooks.NewEngine()
	ob, err := outbox.Open(outbox.Options{Dir: filepath.Join(t.TempDir(), "data"), CapBytes: 1 << 40, Retention: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ob.Close() })
	m, _ := mask.New(mask.Config{})
	rt := &Runtime{opts: Options{Engine: e, Outbox: ob, Workers: 1, Masker: NewMaskerHolder(m, 0, 1<<20)}, prefix: NewPrefixMap()}
	rt.initContexts()
	if withWriter {
		safego.Loop(rt.writerCtx, &rt.writerWG, "writer", e.Stats.Panic, rt.writer)
	} // else nobody takes a write
	return rt, e, ob
}

// queueDeferred queues a begin body for rid on Handoff and the exchange's completion, which
// waits for that body.
func queueDeferred(t *testing.T, e *hooks.Engine, rid string) {
	t.Helper()
	e.With(rid, true, func(en *hooks.Entry) { en.Pending = 1 })
	body := []byte(`{"model":"m","max_tokens":1,"messages":[{"role":"user","content":"synthetic drain text"}]}`)
	e.Handoff <- hooks.Work{Begin: &hooks.Begin{Req: protocol.BeforeAuth{RequestID: rid, SourceFormat: "claude", Body: body, BodyLen: len(body)}, ObservedAt: time.Now()}}
	d := &hooks.Done{Req: protocol.Completion{RequestID: rid, Outcome: "succeeded"}, ObservedAt: time.Now()}
	if _, ready := e.TakeCompletion(d); ready {
		t.Fatal("the completion did not wait for the queued body")
	}
}

// TestDrainedBodyStillWritesCompletion: a begin body still queued when the drain bound passed is
// counted stopped, and the completion that waited for it is written (begin not written) while the
// writer runs, instead of being lost without a count.
func TestDrainedBodyStillWritesCompletion(t *testing.T) {
	rt, e, ob := stoppingRuntime(t, true)
	queueDeferred(t, e, "drain-c1")
	rt.StopBy(time.Now().Add(2 * time.Second))
	if n := e.Stats.Dropped()["stopped"]; n != 1 {
		t.Fatalf("dropped.stopped = %d, want 1 (the drained body)", n)
	}
	items, err := ob.Pending(context.Background(), time.Now(), 10, 1<<30)
	if err != nil || len(items) != 1 || items[0].Kind != wire.KindExchangeDone {
		t.Fatalf("pending = %d items, err %v", len(items), err)
	}
	var env wire.Envelope
	var c wire.ExchangeCompletion
	if err := json.Unmarshal(items[0].Envelope, &env); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(env.Body, &c); err != nil {
		t.Fatal(err)
	}
	if c.RequestID != "drain-c1" || c.BeginWritten || c.Responses != 0 || c.Outcome != "succeeded" {
		t.Fatalf("completion = request %q begin_written %v responses %d outcome %q", c.RequestID, c.BeginWritten, c.Responses, c.Outcome)
	}
	if e.With("drain-c1", false, func(*hooks.Entry) {}) {
		t.Fatal("the exchange's entry is still held")
	}
}

// TestDrainedBodyCompletionCountedWhenWriterBusy: when the writer does not write the completion by
// the stop's end, the completion is counted dropped.stopped too, so the loss is never silent.
func TestDrainedBodyCompletionCountedWhenWriterBusy(t *testing.T) {
	rt, e, ob := stoppingRuntime(t, false)
	queueDeferred(t, e, "drain-c2")
	start := time.Now()
	rt.StopBy(start.Add(200 * time.Millisecond))
	if d := time.Since(start); d > time.Second {
		t.Fatalf("StopBy took %v past a 200ms deadline", d)
	}
	if n := e.Stats.Dropped()["stopped"]; n != 2 {
		t.Fatalf("dropped.stopped = %d, want 2 (the drained body and its completion)", n)
	}
	if items, _ := ob.Pending(context.Background(), time.Now(), 10, 1<<30); len(items) != 0 {
		t.Fatalf("pending = %d", len(items))
	}
}

// TestStopCountsHeldCompletions: a completion the stream goroutine still holds
// when the drain bound passes (its stream items never processed) is counted stopped and its metadata
// charge returned. (Before, the charge was returned but the lost completion was not counted.)
func TestStopCountsHeldCompletions(t *testing.T) {
	rt, e := queueRuntime(t, 1)
	const rid = "held-c1"
	e.With(rid, true, func(en *hooks.Entry) { en.ChunksQueued = 1 }) // a stream item queued, never processed
	d := &hooks.Done{Req: protocol.Completion{RequestID: rid, Outcome: "succeeded"}, ChunksQueued: 1, ObservedAt: time.Now()}
	n := hooks.DoneCharge(d)
	if !e.Metadata.TryCharge(hooks.MetaCompletion, n) {
		t.Fatal("metadata")
	}
	e.Control <- hooks.Control{Done: d, Charge: n}
	safego.Loop(rt.seqCtx, &rt.seqWG, "stream", e.Stats.Panic, rt.sequencer)
	waitUntil(t, "the completion taken", 5*time.Second, func() bool { return len(e.Control) == 0 })
	rt.drainStop() // the drain bound passed
	rt.seqCancel()
	rt.seqWG.Wait()
	if s := e.Stats.Dropped()["stopped"]; s != 1 {
		t.Fatalf("dropped.stopped = %d, want 1 (the held completion)", s)
	}
	if e.Metadata.Used() != 0 {
		t.Fatalf("metadata %d after the stop", e.Metadata.Used())
	}
}

// TestIdleSweepCountsDroppedCompletions: the idle sweep drops the completions held for a RequestID
// whose accumulator went idle, and those held with no accumulator, once every one of them is idle.
// Each is never written, so each is counted stopped, as at a stop, and its metadata charge returned.
// A RequestID with a completion observed after the cutoff keeps its completions, uncounted, and its
// accumulator too.
func TestIdleSweepCountsDroppedCompletions(t *testing.T) {
	rt, e := queueRuntime(t, 1)
	now := time.Now()
	cutoff := now.Add(-hooks.IdleAfter)
	old := cutoff.Add(-time.Minute)
	sq := newSeqState()
	hold := func(rid string, at time.Time) {
		d := &hooks.Done{Req: protocol.Completion{RequestID: rid, Outcome: "succeeded"}, ObservedAt: at}
		d.Charge = hooks.DoneCharge(d)
		if !e.Metadata.TryCharge(hooks.MetaCompletion, d.Charge) {
			t.Fatal("metadata")
		}
		sq.pend[rid] = append(sq.pend[rid], &pendDone{d: d})
	}
	sq.accs["idle-acc"] = &acc{touched: old} // an idle accumulator with one idle held completion
	hold("idle-acc", old)
	sq.accs["live-acc"] = &acc{touched: old} // an idle accumulator whose held completion is recent
	hold("live-acc", now)
	hold("idle-pend", old) // no accumulator, both completions idle
	hold("idle-pend", old)
	hold("live-pend", old) // no accumulator, one completion still recent
	hold("live-pend", now)
	rt.sweepAccs(sq, cutoff)
	if s := e.Stats.Dropped()["stopped"]; s != 3 {
		t.Fatalf("dropped.stopped = %d, want 3 (the idle-swept completions)", s)
	}
	if len(sq.pend) != 2 || len(sq.pend["live-pend"]) != 2 || len(sq.pend["live-acc"]) != 1 || len(sq.accs) != 1 || sq.accs["live-acc"] == nil {
		t.Fatalf("after the sweep: pend %v, accs %v", sq.pend, sq.accs)
	}
	var kept int64
	for _, rid := range []string{"live-pend", "live-acc"} {
		for _, p := range sq.pend[rid] {
			kept += p.d.Charge
		}
	}
	if e.Metadata.Used() != kept {
		t.Fatalf("metadata %d after the sweep, want %d (the kept completions)", e.Metadata.Used(), kept)
	}
}

// TestWorkerStopsBeforeQueuedUsage: once the runtime stopped and its drain bound passed, a worker
// builds none of the usage records still queued: it leaves them to the stop's drain, which counts each
// stopped and returns its bytes. (Before, the worker's usage-first receive built every queued record
// before it saw the stop.)
func TestWorkerStopsBeforeQueuedUsage(t *testing.T) {
	rt, e, _ := stoppingRuntime(t, false)
	e.SetConfig(&hooks.Config{Configured: true, Capture: "full", MaxRPC: 1 << 20})
	e.Start()
	const n = 50
	for i := 0; i < n; i++ {
		raw, _ := json.Marshal(map[string]any{"RequestID": fmt.Sprintf("ws-u-%d", i), "Provider": "claude",
			"Model": "model-x", "RequestedAt": time.Now().UTC(), "Failure": map[string]any{}})
		e.UsageHook(raw)
	}
	if len(e.Usage) != n {
		t.Fatalf("%d usage records queued, want %d", len(e.Usage), n)
	}
	rt.runCancel()
	rt.drainStop()
	rt.worker(rt.runCtx)
	if len(e.Usage) != n || queued(rt) != 0 {
		t.Fatalf("after the stopped worker: %d records left on the queue, %d envelopes built", len(e.Usage), queued(rt))
	}
	rt.drainChannels()
	if s := e.Stats.Dropped()["stopped"]; s != n || e.UsageBytes() != 0 {
		t.Fatalf("stopped %d (want %d), usage budget %d", s, n, e.UsageBytes())
	}
}
