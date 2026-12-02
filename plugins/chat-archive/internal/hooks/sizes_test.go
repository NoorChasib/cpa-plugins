package hooks

import "testing"

// TestEngineSizes: an engine gets production's budgets and queue depths by default, and the stall
// harness's override (EngineSizes) when one is set, the usage budget's admission included.
func TestEngineSizes(t *testing.T) {
	e := NewEngine()
	if e.Pool.Cap() != PoolBytes || e.UsageCap() != UsageQueueBytes || cap(e.Stream) != StreamEntries || cap(e.Control) != ControlEntries ||
		cap(e.Handoff) != HandoffEntries || cap(e.Usage) != UsageQueueEntries {
		t.Fatalf("default engine: pool %d, usage %d, queues %d %d %d %d", e.Pool.Cap(), e.UsageCap(), cap(e.Stream), cap(e.Control), cap(e.Handoff), cap(e.Usage))
	}
	old := EngineSizes
	t.Cleanup(func() { EngineSizes = old })
	EngineSizes = Sizes{PoolBytes: 1 << 20, StreamTotalBytes: 1 << 19, UsageBytes: 4096, StreamEntries: 8, ControlEntries: 4, HandoffEntries: 2, UsageEntries: 3}
	e = NewEngine()
	if e.Pool.Cap() != 1<<20 || e.UsageCap() != 4096 || cap(e.Stream) != 8 || cap(e.Control) != 4 || cap(e.Handoff) != 2 || cap(e.Usage) != 3 {
		t.Fatalf("scaled engine: pool %d, usage %d, queues %d %d %d %d", e.Pool.Cap(), e.UsageCap(), cap(e.Stream), cap(e.Control), cap(e.Handoff), cap(e.Usage))
	}
	if !e.reserveUsage(4096, e.usageCap) || e.reserveUsage(1, e.usageCap) {
		t.Fatal("the usage budget is not the scaled one")
	}
}
