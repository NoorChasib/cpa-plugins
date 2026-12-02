package plugin_test

// The write-path gauges the R1 scenarios assert (kept apart so the scenarios also build against 0.1.5's
// runtime, with a stub of this file, to show they fail there). 0.1.6 asserted its hold budget and its
// write channel's depth; 0.1.7 has neither, so the scenarios assert the metadata budget instead and
// record the write queue's peak.

import (
	"testing"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/capture"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/hooks"
)

// r1Gauges returns the metadata budget's and the write queue's peaks.
func r1Gauges(rt *capture.Runtime) (metaPeak int64, queuePeak int) {
	if rt == nil {
		return 0, 0
	}
	_, metaPeak = rt.MetadataBytes()
	_, queuePeak = rt.WriteQueue()
	return metaPeak, queuePeak
}

// r1Slack is what the live heap may grow during a stall beyond the charged budgets' peaks: the Go
// runtime, maps, the test driver's own garbage between collections (recorded per scenario).
const r1Slack = 64 << 20

// r1CheckMemory asserts R2 in a scenario: the metadata budget stays within its capacity, and the live
// heap grows during the stall by at most the charged budgets' peaks (content pool, usage budget,
// metadata budget) plus r1Slack. The write queue has no slot limit (0.1.7); its peak is logged.
func r1CheckMemory(t *testing.T, rt *capture.Runtime, metaPeak int64, queuePeak int, live, poolPeak int64) {
	t.Helper()
	if metaPeak > hooks.MetadataBytes {
		t.Fatalf("metadata peak %d over its budget %d (write queue peak %d)", metaPeak, hooks.MetadataBytes, queuePeak)
	}
	if bound := poolPeak + hooks.UsageQueueBytes + metaPeak + r1Slack; live > bound {
		t.Fatalf("live heap grew %d MiB during the stall, over pool %d + usage %d + metadata %d + slack %d MiB",
			live>>20, poolPeak>>20, hooks.UsageQueueBytes>>20, metaPeak>>20, r1Slack>>20)
	}
}
