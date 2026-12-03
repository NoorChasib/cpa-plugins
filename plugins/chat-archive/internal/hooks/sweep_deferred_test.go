package hooks

import (
	"testing"
	"time"
)

// TestSweepCountsDeferredCompletions: a completion deferred behind its exchange's Handoff work
// (Entry.Deferred) that the idle sweep drops with its entry is never written: it is counted
// dropped.stopped and its metadata charge returned. (Before, only the charge was returned.) Every
// value is synthetic.
func TestSweepCountsDeferredCompletions(t *testing.T) {
	e := running(t, "full")
	e.BeforeAuth(rpc(map[string]any{"RequestID": "sweep-def", "SourceFormat": "claude", "Body": []byte(`{"synthetic":1}`)}))
	e.Complete(rpc(map[string]any{"RequestID": "sweep-def", "Outcome": "succeeded", "Model": "model-x", "RequestedModel": "model-x",
		"CompletedAt": time.Now().UTC(), "Metadata": map[string]any{"requested_model": "model-x"}}))
	if len(e.Handoff) != 1 || len(e.Control) != 1 {
		t.Fatalf("handoff %d, control %d; want the begin and the completion", len(e.Handoff), len(e.Control))
	}
	c := <-e.Control
	if c.Done == nil || c.Charge == 0 || e.Metadata.Used() != c.Charge {
		t.Fatalf("completion %+v, metadata %d", c.Done, e.Metadata.Used())
	}
	c.Done.Charge = c.Charge
	if _, ok := e.TakeCompletion(c.Done); ok {
		t.Fatal("the completion was taken while its begin was pending")
	}
	if n := e.Sweep(time.Now().Add(IdleAfter + time.Minute)); n != 1 {
		t.Fatalf("swept %d entries, want 1", n)
	}
	if s, used := e.Stats.Dropped()["stopped"], e.Metadata.Used(); s != 1 || used != 0 {
		t.Fatalf("after the sweep: stopped %d (want 1), metadata %d (want 0)", s, used)
	}
}
