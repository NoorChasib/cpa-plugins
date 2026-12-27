package hooks

import "testing"

// TestEngineSizes: an engine gets production's budgets and queue depths by default, and the stall
// harness's override (EngineSizes) when one is set, the usage budget's admission included.
func TestEngineSizes(t *testing.T) {
	checkStream := func(e *Engine, limit int64) {
		t.Helper()
		if !e.Pool.TryReserveStream(limit) || e.Pool.TryReserveStream(1) || e.Pool.StreamUsed() != limit || e.Pool.Used() != limit {
			t.Fatalf("stream sub-budget does not stop at %d bytes", limit)
		}
		e.Pool.ReleaseStream(limit)
		if e.Pool.StreamUsed() != 0 || e.Pool.Used() != 0 {
			t.Fatal("stream charge leaked")
		}
	}
	e := NewEngine()
	checkStream(e, 128<<20)
	if e.Pool.Cap() != PoolBytes || e.UsageCap() != UsageQueueBytes || cap(e.Stream) != StreamEntries || cap(e.Control) != ControlEntries ||
		cap(e.Handoff) != HandoffEntries || cap(e.Usage) != UsageQueueEntries {
		t.Fatalf("default engine: pool %d, usage %d, queues %d %d %d %d", e.Pool.Cap(), e.UsageCap(), cap(e.Stream), cap(e.Control), cap(e.Handoff), cap(e.Usage))
	}
	old := EngineSizes
	t.Cleanup(func() { EngineSizes = old })
	EngineSizes = Sizes{PoolBytes: 1 << 20, StreamTotalBytes: 1 << 19, UsageBytes: 4096, StreamEntries: 8, ControlEntries: 4, HandoffEntries: 2, UsageEntries: 3}
	e = NewEngine()
	checkStream(e, 512<<10)
	if e.Pool.Cap() != 1<<20 || e.UsageCap() != 4096 || cap(e.Stream) != 8 || cap(e.Control) != 4 || cap(e.Handoff) != 2 || cap(e.Usage) != 3 {
		t.Fatalf("scaled engine: pool %d, usage %d, queues %d %d %d %d", e.Pool.Cap(), e.UsageCap(), cap(e.Stream), cap(e.Control), cap(e.Handoff), cap(e.Usage))
	}
	if !e.reserveUsage(4096, e.usageCap) || e.reserveUsage(1, e.usageCap) {
		t.Fatal("the usage budget is not the scaled one")
	}
}
