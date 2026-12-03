package capture

// Metadata admission after the hooks (plugin 0.1.7, Sol review round 1): what an envelope keeps beyond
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
	if q := queued(rt); q+refused != 40 || q >= admitted {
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
	if q, lost := queued(rt), int(e.Stats.Dropped()["usage_queue"]); q >= admitted || q+lost != 40 {
		t.Fatalf("queued %d of %d admitted, usage_queue %d", q, admitted, lost)
	}
	finishQueued(rt)
	if b := e.UsageBytes(); b != 0 {
		t.Fatalf("usage budget %d after the writer finished", b)
	}
}
