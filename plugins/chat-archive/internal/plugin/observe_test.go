package plugin_test

// Write-path observability and the connection's other users (plugin 0.1.7): routine maintenance
// waits while the write queue is behind, with a capped deferral, and the heartbeat's
// runtime.write_path carries the write path's gauges with per-heartbeat peaks. The whole plugin runs
// under the stall harness. Every value is synthetic.

import (
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/capture"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/diskstall"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/plugin"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/plugin/plugintest"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/uploader"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/wire"
)

// writePathStatus returns the status route's write_path block.
func writePathStatus(t *testing.T, p *plugin.Plugin) map[string]any {
	t.Helper()
	wp, ok := statusJSON(t, p)["write_path"].(map[string]any)
	if !ok {
		t.Fatal("no write_path on the status route")
	}
	return wp
}

// holdCaptureRetry is holdCapture for a run whose maintenance passes come often: a routine pass on the
// idle outbox may reach the armed sync first (nothing is behind yet, so it is not deferred). Such an
// attempt is released and armed again until the held sync is the capture writer's commit.
func (r *stallRun) holdCaptureRetry() func() {
	r.t.Helper()
	for range 20 {
		r.quiet()
		hold := make(chan struct{})
		h := r.arm(diskstall.Rule{Ops: diskstall.Sync, Files: diskstall.WAL, Hold: hold})
		r.exchange(fmt.Sprintf("%s-%d", r.prefix, r.n.Add(1)))
		if !h.WaitFor(5*time.Second, func(s diskstall.Stats) bool { return s.Waiting == 1 }) {
			r.t.Fatal("no commit reached the held sync")
		}
		var once sync.Once
		release := func() { once.Do(func() { close(hold) }) }
		r.t.Cleanup(release)
		if heldIn("(*Runtime).flush", "(*Outbox).Write") {
			return release
		}
		h.Disarm()
	}
	r.t.Fatal("the held sync was never the capture writer's commit")
	return nil
}

// TestStallHarnessMaintenanceDeferredBehindQueue: while the capture writer's commit is held and its
// envelopes and those queued behind it wait longer than MaintainDeferAge, the routine maintenance pass is skipped
// (maintain_deferred) and never enters Maintain; once the deferral lasted MaintainDeferCap one pass
// runs (maintain_forced) and no second one before MaintainDeferEvery. After the release the queue
// drains and the deferral ends.
func TestStallHarnessMaintenanceDeferredBehindQueue(t *testing.T) {
	setVar(t, &plugin.SnapshotEvery, 20*time.Millisecond)
	setVar(t, &plugin.GCEvery, 100*time.Millisecond)
	// Any envelope behind the held commit defers maintenance: a pass started while the commit holds the
	// write connection would wait for it.
	setVar(t, &plugin.MaintainDeferAge, time.Millisecond)
	setVar(t, &plugin.MaintainDeferCap, 2*time.Second)
	setVar(t, &plugin.MaintainDeferEvery, time.Hour)
	r := newStallRun(t)
	release := r.holdCaptureRetry()
	r.exchange(fmt.Sprintf("%s-%d", r.prefix, r.n.Add(1))) // queued behind the held commit
	other := func(name string) uint64 { return r.h.Plugin.Engine().Stats.Other()[name] }
	plugintest.WaitFor(t, "routine passes deferred", func() bool { return other("maintain_deferred") >= 3 })
	if other("maintain_forced") != 0 || stackHas("(*Outbox).Maintain") {
		t.Fatalf("maintenance ran while the queue was behind: forced %d", other("maintain_forced"))
	}
	wp := writePathStatus(t, r.h.Plugin)
	if age, _ := wp["head_age_ms"].(float64); age < 50 {
		t.Fatalf("head_age_ms %v behind the held commit", wp["head_age_ms"])
	}
	plugintest.WaitFor(t, "maintain_deferred_s on the status route", func() bool {
		s, _ := writePathStatus(t, r.h.Plugin)["maintain_deferred_s"].(float64)
		return s >= 1
	})
	// The capped pass enters Maintain, which then waits for the write connection the held commit has.
	plugintest.WaitFor(t, "the capped pass", func() bool { return other("maintain_forced") == 1 })
	plugintest.WaitFor(t, "the capped pass in Maintain", func() bool { return stackHas("(*Outbox).Maintain") })
	release()
	plugintest.WaitFor(t, "the queue drained and the deferral ended", func() bool {
		wp := writePathStatus(t, r.h.Plugin)
		return wp["queue"] == float64(0) && wp["maintain_deferred_s"] == float64(0)
	})
	if f := other("maintain_forced"); f != 1 {
		t.Fatalf("maintain_forced %d, want one pass before MaintainDeferEvery", f)
	}
	if d := r.h.Plugin.Engine().Stats.Dropped(); d["disk_hard"] != 0 || d["stopped"] != 0 {
		t.Fatalf("dropped %v", d)
	}
}

// TestStallHarnessHeartbeatWritePath: heartbeats carry runtime.write_path. Behind a held commit a
// heartbeat reports the queue, the head's age, write_unavailable and peaks; after the release the
// writer's commits and rate show, and a heartbeat whose minute saw no backlog reports peaks of 0 (each
// heartbeat's peaks are its own) while the status route keeps the peak since the start. The outbox's
// free bytes and pressure, the uploader's last error class and the faults are in the same heartbeat.
func TestStallHarnessHeartbeatWritePath(t *testing.T) {
	setVar(t, &uploader.HeartbeatEvery, 100*time.Millisecond)
	setVar(t, &capture.WriteAlertAfter, 100*time.Millisecond)
	r := newStallRun(t)
	src := r.h.SourceID
	last := func() wire.Heartbeat {
		hbs := r.h.Srv.Heartbeats(src)
		return hbs[len(hbs)-1]
	}
	plugintest.WaitFor(t, "a heartbeat with write_path", func() bool {
		hbs := r.h.Srv.Heartbeats(src)
		return len(hbs) > 0 && hbs[len(hbs)-1].Runtime.WritePath != nil
	})
	b, err := json.Marshal(last())
	if err != nil {
		t.Fatal(err)
	}
	var raw struct {
		Runtime struct {
			WritePath map[string]json.RawMessage `json:"write_path"`
		}
		Outbox, Uploader map[string]json.RawMessage
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatal(err)
	}
	wpKeys := raw.Runtime.WritePath
	for _, k := range []string{"queue", "queue_peak", "head_age_ms", "head_age_peak_ms", "metadata_bytes", "metadata_peak_bytes",
		"pool_bytes", "pool_peak_bytes", "shedding", "write_unavailable", "commits", "envelopes_per_s", "commit_p50_ms",
		"commit_p99_ms", "maintain_deferred_s"} {
		if _, ok := wpKeys[k]; !ok {
			t.Fatalf("runtime.write_path.%s missing: %s", k, b)
		}
	}
	blocks := map[string]map[string]json.RawMessage{"outbox": raw.Outbox, "uploader": raw.Uploader}
	for _, k := range [][2]string{{"outbox", "free_bytes"}, {"outbox", "pressure"}, {"uploader", "last_error_class"}} {
		if _, ok := blocks[k[0]][k[1]]; !ok {
			t.Fatalf("%s.%s missing: %s", k[0], k[1], b)
		}
	}

	_, release := r.holdCapture()
	r.exchange(fmt.Sprintf("%s-%d", r.prefix, r.n.Add(1)))
	plugintest.WaitFor(t, "a heartbeat behind the held commit", func() bool {
		wp := last().Runtime.WritePath
		return wp != nil && wp.Queue > 0 && wp.QueuePeak >= wp.Queue && wp.HeadAgeMS >= 100 && wp.HeadAgePeakMS >= wp.HeadAgeMS &&
			wp.WriteUnavailable && wp.MetadataPeakBytes >= wp.MetadataBytes && wp.MetadataBytes > 0
	})
	if hb := last(); !slices.Contains(hb.Faults, "write_unavailable") {
		t.Fatalf("faults %v", hb.Faults)
	}
	release()
	plugintest.WaitFor(t, "the writer's commits in a heartbeat", func() bool {
		wp := last().Runtime.WritePath
		return wp != nil && wp.Queue == 0 && wp.Commits > 0 && wp.EnvelopesPerS > 0 && wp.CommitP99MS >= 100 && !wp.WriteUnavailable
	})
	r.quiet()
	plugintest.WaitFor(t, "a heartbeat whose window saw no backlog", func() bool {
		wp := last().Runtime.WritePath
		return wp != nil && wp.QueuePeak == 0 && wp.HeadAgePeakMS == 0
	})
	wp := writePathStatus(t, r.h.Plugin)
	if p, _ := wp["queue_peak"].(float64); p < 1 {
		t.Fatalf("status queue_peak %v, want the peak since the start", wp["queue_peak"])
	}
	if p, _ := wp["head_age_peak_ms"].(float64); p < 100 {
		t.Fatalf("status head_age_peak_ms %v", wp["head_age_peak_ms"])
	}
	if c, _ := wp["commits"].(float64); c < 1 {
		t.Fatalf("status commits %v", wp["commits"])
	}
}
