package capture

// Metadata admission after the hooks (plugin 0.1.7): what an envelope keeps beyond
// the bytes already charged for it (its hook's estimate, or a body's pool reservation) is admitted at
// its kind's tier, never added without a limit. The writer is not running, as behind a stalled disk.
// Every value is synthetic.

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/hooks"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/outbox"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/protocol"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/wire"
)

// TestWorkerMetadataReachesTiers: under disk_guard a worker builds an empty-body begin or response
// metadata only, with no pool reservation to carry it. Its bytes are admitted at its tier: a response
// is refused from 75%, a begin from 87.5%, while a completion still has room. The budget never passes
// its capacity. (Before, the worker's envelope was added to the budget without a limit.)
func TestWorkerMetadataReachesTiers(t *testing.T) {
	rt, e := queueRuntime(t, 1)
	e.Metadata = hooks.NewMetaBudget(1 << 20)
	rt.pressure.Store(int32(outbox.PressureGuard))
	n := 0
	queuedAfter := func(f func()) bool {
		before := queued(rt)
		f()
		return queued(rt) > before
	}
	response := func() bool {
		n++
		r := &hooks.Response{RequestID: fmt.Sprintf("wm-r%d", n), SourceFormat: "openai-response", Model: "model-x", StatusCode: 200, ObservedAt: time.Now()}
		return queuedAfter(func() { rt.doResponse(r) })
	}
	begin := func() bool {
		n++
		b := &hooks.Begin{Req: protocol.BeforeAuth{RequestID: fmt.Sprintf("wm-b%d", n), SourceFormat: "openai-response", Model: "model-x"}, ObservedAt: time.Now()}
		return queuedAfter(func() { rt.doBegin(b) })
	}
	completion := func() bool {
		n++
		d := &hooks.Done{Req: protocol.Completion{RequestID: fmt.Sprintf("wm-c%d", n), Outcome: "succeeded"}, ObservedAt: time.Now()}
		return queuedAfter(func() { rt.writeCompletion(d, hooks.CompletionState{}) })
	}
	capb := e.Metadata.Cap()
	fill := capb * 8 / 10 // the test's own bytes
	e.Metadata.Adjust(fill)
	if response() || !begin() || !completion() {
		t.Fatalf("at 80%%: want the response refused, the begin and the completion queued; refused %v", e.Stats.Other())
	}
	more := capb*9/10 - e.Metadata.Used()
	e.Metadata.Adjust(more)
	fill += more
	if begin() || !completion() {
		t.Fatalf("at 90%%: want the begin refused and the completion queued; refused %v", e.Stats.Other())
	}
	o := e.Stats.Other()
	if o["metadata_budget.response"] != 1 || o["metadata_budget.begin"] != 1 || o["metadata_budget.completion"] != 0 ||
		e.Stats.Dropped()["metadata_budget"] != 2 || e.Stats.Dropped()["disk_guard"] != 3 {
		t.Fatalf("refusals %v, dropped %v", o, e.Stats.Dropped())
	}
	if e.Metadata.Peak() > capb {
		t.Fatalf("metadata peak %d past the %d budget", e.Metadata.Peak(), capb)
	}
	finishQueued(rt)
	if used := e.Metadata.Used(); used != fill {
		t.Fatalf("metadata %d after the writer finished, want the test's %d", used, fill)
	}
}

// TestEscapedMetadataStaysInBudget: attempts whose model is control characters are charged at the hook
// by their decoded length, but JSON stores each such byte as six. With the sequencer paused the hooks
// admit a backlog up to the attempts' 75% tier; built together behind a stalled writer, their envelopes'
// extra bytes are admitted at the same tier or the attempt is refused, so the budget never passes its
// capacity. (Before, each envelope's growth was added without a limit: about four times the budget.)
func TestEscapedMetadataStaysInBudget(t *testing.T) {
	rt, e := queueRuntime(t, 1)
	e.Metadata = hooks.NewMetaBudget(64 << 10)
	e.SetConfig(&hooks.Config{Configured: true, Capture: "full", MaxRPC: 1 << 20})
	e.Start()
	model := strings.Repeat("\x01", 2000)
	for i := 0; i < 40; i++ {
		e.AfterAuth(rawJSON(map[string]any{"RequestID": fmt.Sprintf("esc-%d", i), "ToFormat": "codex", "Model": model, "Metadata": orderMeta}))
	}
	admitted := len(e.Control)
	if admitted == 0 || admitted == 40 {
		t.Fatalf("%d of 40 attempts admitted at the hook, want the 75%% tier to stop some", admitted)
	}
	sq := newSeqState()
	for len(e.Control) > 0 {
		rt.onControl(sq, <-e.Control)
		if used, capb := e.Metadata.Used(), e.Metadata.Cap(); used > capb {
			t.Fatalf("metadata %d past the %d budget after building %d attempts", used, capb, queued(rt))
		}
	}
	refused := int(e.Stats.Other()["metadata_budget.attempt"])
	if peak := e.Metadata.Peak(); peak > (64<<10)*3/4 {
		t.Fatalf("attempt peak %d exceeded 75%% tier", peak)
	}
	if q := queued(rt); q == 0 || q+refused != 40 || q >= admitted {
		t.Fatalf("queued %d, refused %d (at the hook and when built), admitted at the hook %d", q, refused, admitted)
	}
	finishQueued(rt)
	if used := e.Metadata.Used(); used != 0 {
		t.Fatalf("metadata %d after the writer finished", used)
	}
}

// TestUsageExcessStaysInBudget: a usage record's envelope can keep more than its hook charged (escaped
// strings, the failure body's piece). That excess is taken from the usage budget only within its
// capacity; a record whose envelope does not fit is not queued (usage_queue). (Before, the excess was
// added without a limit.)
func TestUsageExcessStaysInBudget(t *testing.T) {
	old := hooks.EngineSizes
	hooks.EngineSizes.UsageBytes = 128 << 10
	t.Cleanup(func() { hooks.EngineSizes = old })
	rt, e := queueRuntime(t, 1)
	e.SetConfig(&hooks.Config{Configured: true, Capture: "full", MaxRPC: 1 << 20})
	e.Start()
	esc := strings.Repeat("\x01", 2000)
	for i := 0; i < 40; i++ {
		raw, _ := json.Marshal(map[string]any{"RequestID": fmt.Sprintf("ue-%d", i), "Provider": "claude", "Model": esc, "SessionID": esc,
			"RequestedAt": time.Now().UTC(), "Failure": map[string]any{}})
		e.UsageHook(raw)
	}
	admitted := len(e.Usage)
	if admitted == 0 {
		t.Fatal("no usage record admitted")
	}
	for len(e.Usage) > 0 {
		u := <-e.Usage
		rt.doUsage(&u)
		if b, c := e.UsageBytes(), e.UsageCap(); b > c {
			t.Fatalf("usage budget %d past its %d capacity after %d records", b, c, queued(rt))
		}
	}
	if q, lost := queued(rt), int(e.Stats.Dropped()["usage_queue"]); q == 0 || q >= admitted || q+lost != 40 {
		t.Fatalf("queued %d of %d admitted, usage_queue %d", q, admitted, lost)
	}
	finishQueued(rt)
	if b := e.UsageBytes(); b != 0 {
		t.Fatalf("usage budget %d after the writer finished", b)
	}
}

// TestUsageShedsExtrasBeforeDroppingRow: a usage record admitted at its hook with a 60 KiB failure body
// (within the extras share) is built later. Its envelope keeps more than the hook charged.
//   - only_bare_fits: bare records have filled the budget to 2 KiB under its capacity, so the growth
//     fits neither the extras share nor the budget. The worker rebuilds the record without its failure
//     body and queues the token row bare, counted usage_queue once, and returns the failure body's
//     bytes. (Before, the growth was charged to the whole budget and, refused, the row was dropped.)
//   - extras_tier: the budget is just under the extras share, so the growth fits the budget but not
//     the share: the record is queued bare, and the bytes held never pass the share. (Before, the
//     worker charged the growth to the whole budget, so records with extras passed their share.)
func TestUsageShedsExtrasBeforeDroppingRow(t *testing.T) {
	old := hooks.EngineSizes
	hooks.EngineSizes.UsageBytes = 128 << 10
	t.Cleanup(func() { hooks.EngineSizes = old })
	run := func(t *testing.T, fillTo func(capb, used int64) int64) {
		rt, e := queueRuntime(t, 1)
		e.SetConfig(&hooks.Config{Configured: true, Capture: "full", MaxRPC: 1 << 20})
		e.Start()
		raw, _ := json.Marshal(map[string]any{"RequestID": "ux-1", "Provider": "claude", "Model": "model-x", "RequestedAt": time.Now().UTC(),
			"Failed": true, "Failure": map[string]any{"StatusCode": 500, "Body": strings.Repeat("f", 60<<10)}, "Detail": map[string]any{"InputTokens": 5, "OutputTokens": 7}})
		e.UsageHook(raw)
		if len(e.Usage) != 1 {
			t.Fatal("the record was not admitted at its hook")
		}
		u := <-e.Usage
		if u.Rec.FailureBody == "" {
			t.Fatal("the hook shed the failure body")
		}
		fill := fillTo(e.UsageCap(), e.UsageBytes()) // bare records admitted since, as the test's own bytes
		if !e.TryUsageCharge(fill) {
			t.Fatal("fill")
		}
		rt.doUsage(&u)
		if queued(rt) != 1 {
			t.Fatalf("token row not queued: usage_queue %d", e.Stats.Dropped()["usage_queue"])
		}
		r, _ := popOne(rt)
		var ua wire.UsageAttempt
		if err := json.Unmarshal(r.env.Body, &ua); err != nil {
			t.Fatal(err)
		}
		if ua.Tokens.Input != 5 || ua.Tokens.Output != 7 || ua.FailureBody != nil || len(r.env.Pieces) != 0 {
			t.Fatalf("stored tokens %+v, failure body %v, %d pieces: want the bare row", ua.Tokens, ua.FailureBody, len(r.env.Pieces))
		}
		if n := e.Stats.Dropped()["usage_queue"]; n != 1 {
			t.Fatalf("usage_queue %d, want 1", n)
		}
		if got, want := e.UsageBytes(), fill+retainedBytes(r.env, 0); got != want {
			t.Fatalf("usage budget %d with the bare row queued, want the fill %d plus the row's %d", got, fill, want-fill)
		}
		rt.finished(r)
		if got := e.UsageBytes(); got != fill {
			t.Fatalf("usage budget %d after the row was written, want the fill %d", got, fill)
		}
	}
	t.Run("only_bare_fits", func(t *testing.T) {
		run(t, func(capb, used int64) int64 { return capb - 2<<10 - used })
	})
	t.Run("extras_tier", func(t *testing.T) {
		run(t, func(capb, used int64) int64 { return capb*hooks.UsageExtrasPermille/1000 - 1<<10 - used })
	})
}
