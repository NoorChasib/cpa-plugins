package plugin_test

// K10 scenarios S1 to S11 (design section 10), each ending with the checks C1 to C5
// (k10_harness_test.go). CI runs the short forms: budgets and stall lengths scaled down together, so a
// run fills the budgets as far as the long one would at the profile's own rates. CA_STALL_LONG=1 runs
// the long forms at the design's default bounds; CA_STALL_SCALE=k compresses them by k. Under -race
// only S6, S7 and S8 run (the throughput-shaped scenarios are covered without it, and the 0.1.6
// scenarios run under -race unchanged).
//
// S1's CI form is TestStallR1 (P-2xPeak through a 12 s stall: steady 90 envelopes/s, 640-envelope
// bursts with the capture commit held, production-shaped bodies at 2 x the peak minute); K10 runs it
// with C1 to C5 in the long form (60 s). S11 is TestStallHarnessFailedSyncRetried and
// TestStallR1/failure_run, unchanged. Every value is synthetic.

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/capture"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/diskstall"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/outbox"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/plugin"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/plugin/plugintest"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/protocol"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/uploader"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/wire"
)

// k10Race skips a scenario under -race unless it is one of the race set.
func k10Race(t *testing.T, inRaceSet bool) {
	if raceEnabled && !inRaceSet {
		t.Skip("runs without -race only")
	}
}

func TestStallK10(t *testing.T) {
	t.Run("S1_commit_held_2xpeak", k10S1)
	t.Run("S2_commit_held_no_loss", k10S2)
	t.Run("S3_long_stall_metadata_kept", k10S3)
	t.Run("S4_slow_writer", k10S4)
	t.Run("S5_other_connection_user", k10S5)
	t.Run("S6_metadata_tiers", k10S6)
	t.Run("S7_sequencer_paused", k10S7)
	t.Run("S8_stop_during_stall", k10S8)
	t.Run("S9_drop_save_cadence", k10S9)
	t.Run("S10_recovery", k10S10)
}

// ---- S1 ----

// k10S1: the capture commit held 60 s (long form only; CI runs TestStallR1) on P-2xPeak: every
// dropped counter stays 0, bodies included.
func k10S1(t *testing.T) {
	k10Race(t, false)
	if !k10Long() {
		t.Skip("CI form: TestStallR1 (12 s on P-2xPeak)")
	}
	hold := scaled(60*time.Second, k10Scale(t, 1))
	r := newK10(t, k10Opts{scale: 1})
	h, release := r.holdCapture()
	r.startWindow()
	start := time.Now()
	r.steady(90, hold+4*time.Second)
	r.burst(200 * time.Millisecond)
	r.burst(hold - 3*time.Second)
	r.prod = r.bodies(7, 2*prodPeakMinMiB, hold, nil)
	time.Sleep(time.Until(start.Add(hold)))
	at, env, body := time.Now(), r.steadyN.Load(), r.prod.bytes.Load()
	release()
	stored, offered := r.settleK10(5 * time.Minute)
	r.inStall.Store(false)
	checkOfferedRate(t, "envelopes", env, 90, start, at)
	checkOfferedRate(t, "request-body bytes", body, 2*prodPeakMinMiB*(1<<20)/60, start, at)
	r.finish(fmt.Sprintf("S1 hold=%v", hold), stored, offered)
	t.Logf("S1 production-shaped load: %s", r.prod.summary())
	if d := nonZero(r.h.Plugin.Engine().Stats.Dropped()); len(d) != 0 || stored != offered {
		t.Fatalf("S1: stored %d of %d, dropped %v", stored, offered, d)
	}
	if h.Stats().MaxWait < hold-100*time.Millisecond {
		t.Fatalf("S1: the stall lasted %v", h.Stats().MaxWait)
	}
}

// ---- S2 and S3: a held commit under session load ----

// k10Stall is one held-commit run of a session profile.
type k10Stall struct {
	p     k10Profile
	scale float64
	hold  time.Duration // at this scale

}

// runStall warms the profile, holds the commit for s.hold while the profile runs, releases, settles
// and runs C1 to C5. It returns the stored and offered counts and the archive.
func runStall(t *testing.T, name string, s k10Stall) (*k10Run, int, int, map[string]archivedBody) {
	r := newK10(t, k10Opts{scale: s.scale})
	d := r.warm(s.p, 1000)
	warmN := r.exOffered.Load()
	h, release := r.holdCapture()
	r.startWindow()
	start := time.Now()
	r.drive(d, s.hold+2*time.Second)
	time.Sleep(time.Until(start.Add(s.hold)))
	at, n := time.Now(), r.exOffered.Load()-warmN
	release()
	stored, offered := r.settleK10(10 * time.Minute)
	r.inStall.Store(false)
	checkOfferedRate(t, s.p.name+" exchanges", n, s.p.rate, start, at)
	if h.Stats().MaxWait < s.hold-100*time.Millisecond {
		t.Fatalf("%s: the stall lasted %v, want %v", name, h.Stats().MaxWait, s.hold)
	}
	arch := r.finish(fmt.Sprintf("%s profile=%s scale=%g hold=%v", name, s.p.name, s.scale, s.hold), stored, offered)
	return r, stored, offered, arch
}

// k10S2: the commit held 180 s on P-W1 and 240 s on P-W2 (long); CI holds 120 s scaled 20 times (6 s
// against budgets a twentieth of production's) on P-W2 (S3's CI form holds a commit under P-W1). Every
// dropped counter stays 0.
func k10S2(t *testing.T) {
	k10Race(t, false)
	type form struct {
		p    k10Profile
		long time.Duration
	}
	forms := []form{{pW2, 240 * time.Second}}
	if k10Long() {
		forms = []form{{pW1, 180 * time.Second}, {pW2, 240 * time.Second}}
	}
	for _, c := range forms {
		t.Run(c.p.name, func(t *testing.T) {
			k := k10Scale(t, 20)
			hold := scaled(120*time.Second, k)
			if k10Long() {
				hold = scaled(c.long, k)
			}
			r, stored, offered, _ := runStall(t, "S2", k10Stall{p: c.p, scale: k, hold: hold})
			if d := nonZero(r.h.Plugin.Engine().Stats.Dropped()); len(d) != 0 || stored != offered {
				t.Fatalf("S2: stored %d of %d, dropped %v", stored, offered, d)
			}
		})
	}
}

// bodyCounters are the dropped counters S3 and S4 allow: bodies shed with their envelope kept as
// metadata (marked body_budget on the wire) and streams cut (the response kept, truncated).
var bodyCounters = map[string]bool{"body_budget": true, "handoff_full": true, "write_shed": true, "stream_overflow": true}

// checkMetadataKept is S3's criterion (and S4's): every offered key is stored, no whole-envelope or
// metadata counter moved, only body counters are non-zero, and each body counter equals its marker
// count on the archive.
func checkMetadataKept(t *testing.T, r *k10Run, name string, stored, offered int, arch map[string]archivedBody) {
	t.Helper()
	d := nonZero(r.h.Plugin.Engine().Stats.Dropped())
	for k := range d {
		if !bodyCounters[k] {
			t.Fatalf("%s: dropped %v: %s is not a body counter", name, d, k)
		}
	}
	if stored != offered {
		t.Fatalf("%s: stored %d of %d offered keys (missing %v)", name, stored, offered, r.missing())
	}
	budget, truncated := r.markers(arch)
	if want := int(d["body_budget"] + d["handoff_full"] + d["write_shed"]); budget != want {
		t.Fatalf("%s: %d archived envelopes marked body_budget, body counters %d (%v)", name, budget, want, d)
	}
	if truncated != int(d["stream_overflow"]) {
		t.Fatalf("%s: %d archived responses truncated, stream_overflow %d", name, truncated, d["stream_overflow"])
	}
	t.Logf("%s: body_budget markers=%d truncated=%d", name, budget, truncated)
}

// k10S3: the commit held 10 and 30 minutes on P-W1 and P-W2 (long); CI holds 10 minutes scaled 60
// times on P-W1 (at 100 a 600-message request's reservation would not fit the request share of the
// pool; S2's CI form covers P-W2 under a held commit). Every offered
// metadata and usage key is stored; only body counters move, each matching its markers.
func k10S3(t *testing.T) {
	k10Race(t, false)
	holds, profiles := []time.Duration{10 * time.Minute}, []k10Profile{pW1}
	if k10Long() {
		holds, profiles = append(holds, 30*time.Minute), append(profiles, pW2)
	}
	for _, p := range profiles {
		for _, full := range holds {
			t.Run(fmt.Sprintf("%s_%v", p.name, full), func(t *testing.T) {
				k := k10Scale(t, 60)
				r, stored, offered, arch := runStall(t, "S3", k10Stall{p: p, scale: k, hold: scaled(full, k)})
				checkMetadataKept(t, r, "S3", stored, offered, arch)
			})
		}
	}
}

// ---- S4: a slow writer ----

type writerSample struct {
	at, age time.Duration
	written int64
}

// Compare equal late windows. Allow a burst or group to straddle the
// boundary, but never an entire window of growth at wall-clock speed.
func stableHeadAge(samples []writerSample) (middle, last time.Duration, stable bool) {
	third := len(samples) / 3
	if third == 0 {
		return 0, 0, false
	}
	for _, s := range samples[third : 2*third] {
		middle = max(middle, s.age)
	}
	for _, s := range samples[2*third:] {
		last = max(last, s.age)
	}
	span := samples[len(samples)-1].at - samples[2*third-1].at
	tolerance := min(30*time.Second, 2*time.Second+span/3)
	return middle, last, last <= middle*3/2+2*time.Second && last-middle <= tolerance
}

func TestStableHeadAge(t *testing.T) {
	for _, step := range []time.Duration{250 * time.Millisecond, 37500 * time.Millisecond} {
		var stalled, draining []writerSample
		for i := 1; i <= 96; i++ {
			at := time.Duration(i) * step
			stalled = append(stalled, writerSample{at: at, age: at})
			draining = append(draining, writerSample{at: at, age: time.Duration(i%7) * step})
		}
		if _, _, ok := stableHeadAge(stalled); ok {
			t.Fatal("accepted a queue aging throughout the run")
		}
		if _, _, ok := stableHeadAge(draining); !ok {
			t.Fatal("rejected a stable sawtooth")
		}
	}
}

// k10S4: the writer throttled to 250 ms a commit and 0.3 MiB/s for 60 minutes (long; CI 24 s against
// budgets scaled 60 times) under P-W2's metadata (session streams) and its request bodies
// (production-shaped, 20 MiB a minute with bursts to 47). Metadata is kept as in S3 and the metadata
// budget stays under half; the queue head's age stops growing (the pool bounds the queued bodies);
// the bytes written are within 20% of the throttle's capacity.
func k10S4(t *testing.T) {
	k10Race(t, false)
	k := k10Scale(t, 60)
	run := 24 * time.Second
	if k10Long() {
		run = scaled(60*time.Minute, k)
	}
	th := &k10Throttle{commit: 250 * time.Millisecond, bps: 0.3 * (1 << 20)}
	r := newK10(t, k10Opts{scale: k, throttle: th})
	e := r.h.Plugin.Engine()
	d := r.warm(pW2Meta, 4000)
	th.on.Store(true)
	r.startWindow()
	start := time.Now()
	r.drive(d, run)
	stopBodies := make(chan struct{})
	r.prod = r.bodies(41, 20, run, stopBodies)
	burst := r.bodiesBursts(42, 27, pW2.burstEvery, pW2.burstLen, run)
	_, _, rt := r.h.Plugin.Runtime()
	var samples []writerSample
	for time.Since(start) < run {
		time.Sleep(250 * time.Millisecond)
		samples = append(samples, writerSample{time.Since(start), rt.HeadAge(time.Now()), th.written.Load()})
	}
	close(stopBodies)
	r.loads.Wait()
	th.on.Store(false)
	stored, offered := r.settleK10(10 * time.Minute)
	r.inStall.Store(false)
	arch := r.finish(fmt.Sprintf("S4 scale=%g run=%v", k, run), stored, offered)
	checkMetadataKept(t, r, "S4", stored, offered, arch)
	_, metaPeak := rt.MetadataBytes()
	third := len(samples) / 3
	midMax, lastMax, stable := stableHeadAge(samples)
	if third == 0 {
		t.Fatalf("S4: only %d queue samples", len(samples))
	}
	w0, w1 := samples[third], samples[len(samples)-1]
	capacity := th.bps * (w1.at - w0.at).Seconds()
	ratio := float64(w1.written-w0.written) / capacity
	t.Logf("S4: head_age max middle third=%v last third=%v written=%.2f MiB of capacity %.2f MiB (%.0f%%) writes=%d metadata_peak=%.0f%% bodies{%s} bursts{%s}",
		midMax.Round(time.Millisecond), lastMax.Round(time.Millisecond), mib(w1.written-w0.written), capacity/(1<<20), 100*ratio, th.writes.Load(),
		100*float64(metaPeak)/float64(e.Metadata.Cap()), r.prod.summary(), burst.summary())
	if metaPeak*2 >= e.Metadata.Cap() {
		t.Fatalf("S4: the metadata budget reached %d of %d", metaPeak, e.Metadata.Cap())
	}
	if !stable {
		t.Fatalf("S4: the queue head's age kept growing: %v in the middle third, %v in the last", midMax, lastMax)
	}
	if ratio < 0.8 || ratio > 1.2 {
		t.Fatalf("S4: the writer wrote %.0f%% of the throttle's capacity", 100*ratio)
	}
}

// bodiesBursts adds production-shaped bodies at mibPerMin during the first burstLen of every
// burstEvery for d (a burst on top of the steady rate), in the background.
func (r *k10Run) bodiesBursts(seed int64, mibPerMin float64, every, burstLen, d time.Duration) *prodLoad {
	all := &prodLoad{start: time.Now()}
	r.loads.Add(1)
	go func() {
		defer r.loads.Done()
		defer func() { all.mu.Lock(); all.end = time.Now(); all.mu.Unlock() }()
		end := time.Now().Add(d)
		for i := int64(0); time.Now().Before(end); i++ {
			stop := make(chan struct{})
			l := r.bodies(seed+i, mibPerMin, min(burstLen, time.Until(end)), stop)
			select {
			case <-time.After(min(every, max(time.Until(end), 0))):
			case <-r.stop:
			}
			close(stop)
			l.mu.Lock()
			for _, n := range l.sizes {
				all.add(n)
			}
			l.mu.Unlock()
		}
	}()
	return all
}

// ---- S5: another user of the write connection ----

// k10S5: another user of the write connection held 60 s (long; CI 12 s): a counter save (an
// open-requests save stands for it), the uploader's ack (Apply) and maintenance's checkpoint, under
// P-W2. Every dropped counter stays 0, and no routine maintenance pass starts while the queue head is
// older than MaintainDeferAge.
func k10S5(t *testing.T) {
	k10Race(t, false)
	holders := []string{"save"}
	if k10Long() {
		holders = append(holders, "apply", "maintenance")
	}
	for _, holder := range holders {
		t.Run(holder, func(t *testing.T) {
			// A routine pass that starts just before the hold waits up to 10 s for the connection, so the
			// hold must outlast it for a later pass to meet the deferral.
			hold := 12 * time.Second
			if k10Long() {
				hold = scaled(60*time.Second, k10Scale(t, 1))
			}
			setVar(t, &plugin.SnapshotEvery, 100*time.Millisecond)
			r := newK10(t, k10Opts{scale: 1, gcEvery: 200 * time.Millisecond})
			d := r.warm(pW2, 5000)
			var h *diskstall.Handle
			var release func()
			switch holder {
			case "save":
				h, release = r.holdOther()
			case "apply":
				h, release = r.holdApply()
			default:
				h, release = r.holdMaintenance()
			}
			_, _, rt := r.h.Plugin.Runtime()
			r.startWindow()
			start := time.Now()
			r.drive(d, hold+2*time.Second)
			var starts atomic.Int64
			watch := make(chan struct{})
			watched := make(chan struct{})
			go func() {
				defer close(watched)
				var buf []byte
				was := false
				for {
					select {
					case <-watch:
						return
					case <-time.After(50 * time.Millisecond):
					}
					var in bool
					buf, in = stacksWith(buf, "(*Outbox).Maintain")
					if in && !was && rt.HeadAge(time.Now()) > plugin.MaintainDeferAge+250*time.Millisecond {
						starts.Add(1)
					}
					was = in
				}
			}()
			stopWatch := sync.OnceFunc(func() { close(watch); <-watched })
			t.Cleanup(stopWatch)
			time.Sleep(time.Until(start.Add(hold)))
			deferred := r.h.Plugin.Engine().Stats.Other()["maintain_deferred"]
			release()
			stored, offered := r.settleK10(5 * time.Minute)
			stopWatch()
			r.inStall.Store(false)
			r.finish(fmt.Sprintf("S5 holder=%s hold=%v", holder, hold), stored, offered)
			t.Logf("S5: maintain_deferred during the hold=%d starts behind the queue=%d rule{max_wait=%v}", deferred, starts.Load(), h.Stats().MaxWait.Round(time.Millisecond))
			if d := nonZero(r.h.Plugin.Engine().Stats.Dropped()); len(d) != 0 || stored != offered {
				t.Fatalf("S5: stored %d of %d, dropped %v", stored, offered, d)
			}
			if holder != "maintenance" {
				if starts.Load() != 0 {
					t.Fatalf("S5: %d routine maintenance passes started while the queue head was older than %v", starts.Load(), plugin.MaintainDeferAge)
				}
				if deferred == 0 {
					t.Fatal("S5: no routine pass was deferred behind the queue")
				}
			}
			if h.Stats().MaxWait < hold-100*time.Millisecond {
				t.Fatalf("S5: the stall lasted %v", h.Stats().MaxWait)
			}
		})
	}
}

// stacksWith reports whether some goroutine's stack contains sub, reusing buf.
func stacksWith(buf []byte, sub string) ([]byte, bool) {
	if len(buf) == 0 {
		buf = make([]byte, 4<<20)
	}
	n := runtime.Stack(buf, true)
	for n == len(buf) {
		buf = make([]byte, 2*len(buf))
		n = runtime.Stack(buf, true)
	}
	return buf, strings.Contains(string(buf[:n]), sub)
}

// holdApply makes the uploader's ack commit (Outbox.Apply) the one whose WAL sync is held: the
// archive's commit answer is held while one exchange is stored, the sync rule armed, and then the
// answer released, so the ack's commit takes the held sync. Another commit that takes it first is
// released and the step retried.
func (r *k10Run) holdApply() (*diskstall.Handle, func()) {
	r.t.Helper()
	for range 20 {
		r.quiet()
		unhold := r.h.Srv.Hold("POST " + wire.PathCommit)
		rid := fmt.Sprintf("%s-%d", r.prefix, r.n.Add(1))
		r.stallRun.exchange(rid)
		plugintest.WaitFor(r.t, "the holder exchange stored", func() bool { return r.has(wire.ExchangeCompletionKey(rid)) })
		hold := make(chan struct{})
		h := r.arm(diskstall.Rule{Ops: diskstall.Sync, Files: diskstall.WAL, Hold: hold})
		release := releaseOnCleanup(r.t, hold)
		unhold()
		if h.WaitFor(5*time.Second, func(s diskstall.Stats) bool { return s.Waiting == 1 }) && heldIn("(*Outbox).Apply") {
			return h, release
		}
		release()
		h.Disarm()
	}
	r.t.Fatal("the held sync was never the uploader's ack commit")
	return nil, nil
}

// holdMaintenance makes maintenance's wal_checkpoint(TRUNCATE) (the only main-database sync of a
// routine pass) hold the write connection: main-database syncs are held, and an attempt that a capture
// commit's autocheckpoint takes instead is released and retried.
func (r *k10Run) holdMaintenance() (*diskstall.Handle, func()) {
	r.t.Helper()
	for range 20 {
		r.quiet()
		hold := make(chan struct{})
		h := r.arm(diskstall.Rule{Ops: diskstall.Sync, Files: diskstall.MainDB, Hold: hold})
		release := releaseOnCleanup(r.t, hold)
		r.stallRun.exchange(fmt.Sprintf("%s-%d", r.prefix, r.n.Add(1))) // WAL frames for the checkpoint to copy
		if h.WaitFor(10*time.Second, func(s diskstall.Stats) bool { return s.Waiting == 1 }) && heldIn("(*Outbox).Maintain") {
			return h, release
		}
		release()
		h.Disarm()
	}
	r.t.Fatal("the held main-database sync was never maintenance's checkpoint")
	return nil, nil
}

// ---- S6: the metadata reserve fills ----

// k10S6: the commit held until the metadata reserve fills under P-Flood (the pool and the metadata
// budget scaled 256 times in CI, so 256 KiB of metadata; the usage budget stays production's). No kind
// is refused below its tier; the tiers refuse in order (attempts and metadata-only responses, then
// begins, then completions), so completions lose nothing while the lower tiers lose; usage loses
// nothing (its own budget is not full); the refusal counters by kind equal the missing keys by kind.
func k10S6(t *testing.T) {
	k10Race(t, true)
	k := k10Scale(t, 256)
	limit := 90 * time.Second
	if k10Long() {
		limit = 45 * time.Minute
	}
	r := newK10(t, k10Opts{scale: k, fullUsage: true})
	e := r.h.Plugin.Engine()
	d := r.newDriver(pFlood, 6000) // no warm-up: S6 needs no bases, and its scaled pool sheds most bodies
	_, release := r.holdCapture()
	r.startWindow()
	start := time.Now()
	r.drive(d, limit)
	kinds := []string{"attempt", "response", "begin", "completion"}
	first := map[string]time.Duration{}
	peakAt := map[string]int64{} // the budget's peak when each kind was first refused
	for time.Since(start) < limit {
		other := e.Stats.Other()
		for _, kind := range kinds {
			if _, ok := first[kind]; !ok && other["metadata_budget."+kind] > 0 {
				first[kind], peakAt[kind] = time.Since(start), e.Metadata.Peak()
			}
		}
		if c, ok := first["completion"]; ok && time.Since(start) > c+time.Second {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	d.end()
	r.loads.Wait()
	release()
	stored, offered := r.settleK10(10 * time.Minute)
	r.inStall.Store(false)
	r.finish(fmt.Sprintf("S6 scale=%g", k), stored, offered)
	dropped, other := e.Stats.Dropped(), e.Stats.Other()
	miss := r.missing()
	t.Logf("S6: first refusal by kind %v at metadata peaks %v of %d; refused %v; missing %v", first, peakAt, e.Metadata.Cap(), refusedByKind(e), miss)
	c, ok := first["completion"]
	if !ok {
		t.Fatalf("S6: the reserve never filled to the completions' tier in %v (refusals %v)", limit, first)
	}
	// A refusal means the charge did not fit under the kind's tier, so the peak then was within one
	// record's charge of it (32 KiB covers the largest metadata record the drivers offer).
	for kind, peak := range peakAt {
		tier := map[string]int64{"attempt": 750, "response": 750, "begin": 875, "completion": 1000}[kind]
		if peak < e.Metadata.Cap()*tier/1000-32<<10 {
			t.Fatalf("S6: %s first refused at a peak of %d, below its tier (%d per mille of %d)", kind, peak, tier, e.Metadata.Cap())
		}
	}
	// Tiers refuse in order: the 75% tier (attempts and metadata-only responses, whichever is offered
	// first) before begins (87.5%), begins before completions (100%), so completions lose nothing while
	// the lower tiers lose.
	low := time.Duration(-1)
	for _, kind := range []string{"attempt", "response"} {
		if f, ok := first[kind]; ok && (low < 0 || f < low) {
			low = f
		}
	}
	b, hasBegin := first["begin"]
	if low < 0 || !hasBegin || low > b || b >= c {
		t.Fatalf("S6: tiers refused out of order: %v", first)
	}
	if dropped["usage_queue"] != 0 || miss["usage"] != 0 {
		t.Fatalf("S6: usage lost %d records (usage_queue %d) with its budget at %d of %d", miss["usage"], dropped["usage_queue"], r.usagePeak.Load(), e.UsageCap())
	}
	if n := r.wholeLoss() - int(dropped["metadata_budget"]); n != 0 {
		t.Fatalf("S6: %d whole envelopes lost other than by the metadata budget: %v", n, nonZero(dropped))
	}
	for _, kind := range kinds {
		if uint64(miss[kind]) != other["metadata_budget."+kind] {
			t.Fatalf("S6: %d %s keys missing, metadata_budget.%s %d", miss[kind], kind, kind, other["metadata_budget."+kind])
		}
	}
}

// ---- S7: the sequencer paused ----

// k10S7: the sequencer paused 30 s with a 2,048-slot stream queue, then the pool forced full for 10 s
// (CI: 4 s with 256 slots, then 2 s), under P-W2's streams. stream_overflow equals the responses
// affected (archived truncated), stream_overflow_chunks equals the chunk calls refused (offered minus
// the chunks and header-inits each archived response records; a synthesized response records no
// header-init even when it was processed, so each one leaves one event uncertain), and each affected
// exchange has exactly one truncated response and its completion.
func k10S7(t *testing.T) {
	k10Race(t, true)
	pause, full, slots := 4*time.Second, 2*time.Second, 256
	if k10Long() {
		pause, full, slots = 30*time.Second, 10*time.Second, 2048
	}
	pz := &k10Pause{}
	r := newK10(t, k10Opts{scale: 1, pause: pz, streamEntries: slots})
	e := r.h.Plugin.Engine()
	p := pW2
	p.streamShare = 1
	d := r.warm(p, 7000)
	r.startWindow()
	before := e.Stats.Other()["stream_overflow_chunks"]
	pz.held.Store(true)
	r.drive(d, pause+full+3*time.Second)
	time.Sleep(pause)
	entries, depth, refusedWhilePaused := pz.in.Load(), len(e.Stream), e.Stats.Other()["stream_overflow_chunks"]-before
	pz.held.Store(false)
	if entries == 0 || depth != slots || refusedWhilePaused == 0 {
		d.end()
		r.loads.Wait()
		t.Fatalf("S7: before pool fill: pauses %d, queue %d of %d, refused chunks %d", entries, depth, slots, refusedWhilePaused)
	}
	freePool := fillPool(e)
	time.Sleep(full)
	freePool()
	stored, offered := r.settleK10(5 * time.Minute)
	r.inStall.Store(false)
	arch := r.finish(fmt.Sprintf("S7 slots=%d pause=%v pool_full=%v", slots, pause, full), stored, offered)
	if stored != offered {
		t.Fatalf("S7: stored %d of %d (missing %v)", stored, offered, r.missing())
	}
	dropped, other := e.Stats.Dropped(), e.Stats.Other()
	var affected, refused, streams, synth int
	var bad []string
	r.chunks.Range(func(k, v any) bool {
		rid := k.(string)
		streams++
		resp, ok := arch[wire.ExchangeResponseKey(rid, 0)]
		if !ok {
			bad = append(bad, rid+": no response")
			return true
		}
		if _, ok := arch[wire.ExchangeResponseKey(rid, 1)]; ok {
			bad = append(bad, rid+": two responses")
		}
		processed := int(resp.Chunks)
		if resp.HeaderInitAt != nil {
			processed++
		}
		if resp.Truncated && resp.Chunks == 0 && resp.HeaderInitAt == nil {
			synth++ // synthesized: it records no header-init even when one was processed
		}
		lost := v.(int) - processed
		if resp.Truncated {
			affected++
			if !r.has(wire.ExchangeCompletionKey(rid)) {
				bad = append(bad, rid+": no completion")
			}
		} else if lost != 0 {
			bad = append(bad, fmt.Sprintf("%s: %d chunk calls lost but not truncated", rid, lost))
		}
		refused += lost
		return true
	})
	t.Logf("S7: streams=%d affected=%d synthesized=%d stream_overflow=%d chunk calls refused=%d stream_overflow_chunks=%d pauses=%d", streams, affected,
		synth, dropped["stream_overflow"], refused, other["stream_overflow_chunks"], pz.in.Load())
	if len(bad) > 0 {
		t.Fatalf("S7: %d exchanges wrong, first: %v", len(bad), bad[:min(len(bad), 5)])
	}
	if affected == 0 {
		t.Fatal("S7: no response lost stream content (the pause did not fill the queue)")
	}
	// A synthesized response's exchange may have had its header-init processed (then it refused one
	// event fewer than the archive shows), so each one widens the bound by one; otherwise exact.
	if c := other["stream_overflow_chunks"]; uint64(affected) != dropped["stream_overflow"] || c > uint64(refused) || c < uint64(refused-synth) {
		t.Fatalf("S7: stream_overflow %d for %d truncated responses; stream_overflow_chunks %d for %d chunk calls refused (%d synthesized responses)",
			dropped["stream_overflow"], affected, c, refused, synth)
	}
}

// ---- S8: a stop during a stall ----

// A held writer cannot publish Shedding until it gets to its next pop.
// Wait for the schedule set by the retiring runtime, including any delay
// from draining open requests, and always unblock the disk by the cut.
func releaseDuringShed(rt *capture.Runtime, cut time.Time, release func()) <-chan bool {
	done := make(chan bool, 1)
	go func() {
		var at time.Time
		for at = rt.StopShedAt(); at.IsZero() && time.Now().Before(cut); at = rt.StopShedAt() {
			time.Sleep(5 * time.Millisecond)
		}
		if !at.IsZero() && at.Before(cut) {
			time.Sleep(time.Until(at))
		}
		now := time.Now()
		release()
		done <- !at.IsZero() && !now.Before(at) && now.Before(cut)
	}()
	return done
}

// The two probe bodies were offered after the held commit entered SQLite,
// before the load could exhaust the pool. Neither can belong to the popped
// group or already be a metadata fallback at admission.
func (r *k10Run) checkStopFallbacks(probe string, before uint64, dropped map[string]uint64) {
	r.t.Helper()
	swaps := dropped["write_shed"]
	if swaps <= before {
		r.t.Fatal("S8: stop did not swap a queued body")
	}
	probes := map[string]bool{wire.ExchangeBeginKey(probe, 0): true, wire.ExchangeResponseKey(probe, 0): true}
	var marked uint64
	r.visitStored(func(_ uint64, key string, _ int, raw []byte) {
		if kind := keyKind(key); kind != "begin" && kind != "response" {
			return
		}
		env, err := wire.DecodeEnvelope(raw)
		if err != nil {
			r.t.Fatal(err)
		}
		b := decode[archivedBody](r.t, env.Body)
		if b.Body.Dropped != wire.DroppedBodyBudget {
			return
		}
		if len(env.Refs) > 0 || b.Body.Base != nil || b.Body.N != 0 {
			r.t.Fatalf("S8: %s kept content after fallback", key)
		}
		marked++
		delete(probes, key)
	})
	if len(probes) > 0 || marked != swaps+dropped["body_budget"]+dropped["handoff_full"] {
		r.t.Fatalf("S8: %d markers, %d swaps, admission drops %d, missing probe fallbacks %v", marked, swaps, dropped["body_budget"]+dropped["handoff_full"], probes)
	}
	r.t.Logf("S8: %d stop swaps, %d committed body_budget markers", swaps-before, marked)
}

// k10S8: a stop and a reconfigure 30 s (CI 4 s) into S3 (the capture commit held, released after the
// stop's shed point, so the disk allows the rest) and S4 (the throttle, whose waits the stop's cut
// ends). The stop returns within its budget plus the close margin and a second (S3's held commit is the
// one in-flight uncancellable call, and it ends before the deadline). Stored plus counted equals
// offered. S3 loses nothing: bodies queued past the shed point are written as metadata. S4 counts its
// losses stopped: the throttled group in flight at the cut, and what is queued behind it (a group
// popped with bodies before the shed point is not swapped, so its write holds the metadata behind it
// until the cut). A reconfigure saves the numbering carry of a WebSocket left open. After the final
// stop no capture, uploader or maintenance goroutine is left.
func k10S8(t *testing.T) {
	k10Race(t, true)
	cases := []struct{ base, op string }{{"S3", "shutdown"}, {"S4", "reconfigure"}}
	if k10Long() {
		cases = []struct{ base, op string }{{"S3", "shutdown"}, {"S3", "reconfigure"}, {"S4", "shutdown"}, {"S4", "reconfigure"}}
	}
	for _, c := range cases {
		t.Run(c.base+"_"+c.op, func(t *testing.T) {
			if raceEnabled && c.base == "S4" {
				t.Skip("runs without -race only")
			}
			budget, into, k := 6*time.Second, 4*time.Second, 60.0
			if k10Long() {
				budget, into, k = plugin.StopTimeout, 30*time.Second, k10Scale(t, 1)
			}
			setStopTimeout(t, budget)
			var th *k10Throttle
			if c.base == "S4" {
				th = &k10Throttle{commit: 250 * time.Millisecond, bps: 0.3 * (1 << 20)}
			}
			r := newK10(t, k10Opts{scale: k, throttle: th})
			e := r.h.Plugin.Engine()
			p := pW1
			if c.base == "S4" {
				p = pW2Meta
			}
			d := r.warm(p, 8000)
			// A WebSocket left open across the stop: its numbering is what the carry saves. The next runtime
			// takes the carry as it opens, so the rows are counted at the stop's outbox close.
			openWS(t, r)
			var carried atomic.Int64
			plugin.SetCloseOutbox(t, func(o *outbox.Outbox, ctx context.Context) error {
				var n int64
				if err := r.db.QueryRow(`SELECT count(*) FROM completion_numbering WHERE request_id = ?`, k10WS).Scan(&n); err != nil {
					t.Errorf("read numbering carry: %v", err)
				}
				carried.Store(max(carried.Load(), n))
				return o.CloseContext(ctx)
			})
			var release func()
			_, _, rt := r.h.Plugin.Runtime()
			var probe string
			if c.base == "S3" {
				_, release = r.holdCapture()
				q, _ := rt.WriteQueue()
				r.nonStream("stop probe request", "stop probe reply")
				probe = fmt.Sprintf("r1-%d", r.seq.Load())
				plugintest.WaitFor(t, "probe behind held commit", func() bool { n, _ := rt.WriteQueue(); return n >= q+5 })
				if drops := nonZero(e.Stats.Dropped()); len(drops) != 0 {
					t.Fatalf("S8: probe already shed at admission: %v", drops)
				}
			} else {
				th.on.Store(true)
				// CI offers 3 times P-W2's body rate, so 4 s leave a backlog behind the throttle.
				rate := 20.0
				if !k10Long() {
					rate = 60
				}
				r.prod = r.bodies(43, rate, into, nil)
			}
			r.startWindow()
			r.drive(d, into)
			r.loads.Wait()
			r.inStall.Store(false)
			_, queuedPeak := rt.WriteQueue()
			before := e.Stats.Dropped()["write_shed"]
			backlog := rt.HeadAge(time.Now())
			if backlog < time.Second {
				t.Fatalf("S8: no backlog at the stop (head age %v)", backlog)
			}
			start := time.Now()
			var released <-chan bool
			if release != nil {
				released = releaseDuringShed(rt, start.Add(budget-plugin.FinalSaveTimeout), release)
			}
			if c.op == "shutdown" {
				r.h.Plugin.Shutdown()
			} else {
				if _, err := r.h.Plugin.Handle(protocol.MethodPluginReconfigure, plugintest.Lifecycle(r.h.YAML+"workers: 1\n")); err != nil {
					t.Fatal(err)
				}
			}
			took := time.Since(start)
			if released != nil && !<-released {
				t.Fatal("S8: missed the stop shedding window")
			}
			if q, peak := rt.WriteQueue(); q != 0 || peak == 0 || peak < queuedPeak {
				t.Fatalf("C5: retiring queue length %d peak %d, peak before stop %d", q, peak, queuedPeak)
			}
			stored, offered := r.stored()
			counted := r.wholeLoss()
			dropped := nonZero(e.Stats.Dropped())
			ord := r.checkOrder()
			t.Logf("S8 %s %s: stop=%v budget=%v head_age_at_stop=%v offered=%d stored=%d counted=%d missing=%v rows=%d response_before_begin=%d/%d attempt_before_begin=%d dropped=%v carry_rows=%d %s %s",
				c.base, c.op, took.Round(time.Millisecond), budget, backlog.Round(time.Millisecond), offered, stored, counted, r.missing(), ord.rows, ord.respFirst, ord.exchanges, ord.attemptFirst,
				dropped, carried.Load(), r.checkHooks(), r.checkMemory(rt))
			if limit := budget + plugin.StopCloseMargin + time.Second; took > limit {
				t.Fatalf("S8: the %s took %v, over %v", c.op, took, limit)
			}
			if stored+counted != offered {
				t.Fatalf("S8: stored %d + counted %d != offered %d (%v)", stored, counted, offered, dropped)
			}
			if c.base == "S3" && counted != 0 {
				t.Fatalf("S8: %d envelopes counted lost though the disk allowed the writer before the deadline (%v)", counted, dropped)
			}
			if c.base == "S3" {
				r.checkStopFallbacks(probe, before, dropped)
			}
			if c.base == "S4" && uint64(counted) != dropped["stopped"] {
				t.Fatalf("S8: %d envelopes counted lost, not all of them stopped (%v)", counted, dropped)
			}
			if c.op == "reconfigure" && carried.Load() == 0 {
				t.Fatal("S8: the reconfigure did not save the open WebSocket's numbering carry")
			}
			if e.Pool.Used() != 0 || e.Pool.StreamUsed() != 0 || e.Metadata.Used() != 0 || e.UsageBytes() != 0 {
				t.Fatalf("C5: after the stop: pool %d, stream %d, metadata %d, usage %d", e.Pool.Used(), e.Pool.StreamUsed(), e.Metadata.Used(), e.UsageBytes())
			}
			r.h.Plugin.Shutdown()
			deadline := time.Now().Add(10 * time.Second)
			var buf []byte
			for {
				var left []string
				for _, f := range []string{"capture.(*Runtime)", "uploader.(*Uploader)", "plugin.(*Plugin).maintenance"} {
					var in bool
					if buf, in = stacksWith(buf, f); in {
						left = append(left, f)
					}
				}
				if len(left) == 0 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("S8: goroutines left after the final stop: %v", left)
				}
				time.Sleep(50 * time.Millisecond)
			}
		})
	}
}

// k10WS is the WebSocket S8 leaves open across its stop (outside the manifest).
const k10WS = "k10-ws"

// openWS opens a Responses WebSocket and sends one turn, leaving it open, and waits until that turn's
// response is stored.
func openWS(t *testing.T, r *k10Run) {
	t.Helper()
	p := r.h.Plugin
	ws := map[string]any{"request_path": "/v1/responses", "execution_session_id": "k10-session"}
	p.Hook(protocol.MethodRequestInterceptBefore, plugintest.BeforeAuth(k10WS, "openai-response", []byte(`{"type":"response.create","input":"turn0"}`), nil, ws))
	p.Hook(protocol.MethodRequestInterceptAfter, plugintest.AfterAuth(k10WS))
	p.Hook(protocol.MethodResponseInterceptStreamChunk, plugintest.Chunk(k10WS, "openai-response", -1, nil, ws))
	for i, c := range wsTurn("resp_k10", "", "synthetic") {
		p.Hook(protocol.MethodResponseInterceptStreamChunk, plugintest.Chunk(k10WS, "openai-response", i, c, ws))
	}
	plugintest.WaitFor(t, "the WebSocket's first response", func() bool { return r.has(wire.ExchangeResponseKey(k10WS, 0)) })
}

// ---- S9: the drop-save cadence ----

// k10S9: continuous drops for 60 s (CI 6 s): P-Flood with the content pool forced full, so every
// request body is shed. The dropped counters are saved at most once per DropSaveEvery plus once per
// heartbeat.
func k10S9(t *testing.T) {
	k10Race(t, false)
	window := 6 * time.Second
	if k10Long() {
		window = scaled(60*time.Second, k10Scale(t, 1))
	}
	r := newK10(t, k10Opts{scale: 1})
	e := r.h.Plugin.Engine()
	d := r.newDriver(pFlood, 9000) // no warm-up: every body is shed anyway
	plugintest.WaitFor(t, "initial heartbeat", func() bool { return len(r.h.Srv.Heartbeats(r.h.SourceID)) > 0 })
	r.startWindow()
	freePool := fillPool(e)
	defer freePool()
	initial := e.Stats.Other()["drop_saves"]
	r.drive(d, window+time.Second)
	plugintest.WaitFor(t, "the first drop", func() bool { return e.Stats.Dropped()["body_budget"] > 0 })
	plugintest.WaitFor(t, "first persisted drop save", func() bool { return e.Stats.Other()["drop_saves"] > initial && r.savedDrops()["body_budget"] > 0 })
	saves0, hb0, shed0, start := e.Stats.Other()["drop_saves"], len(r.h.Srv.Heartbeats(r.h.SourceID)), e.Stats.Dropped()["body_budget"], time.Now()
	time.Sleep(window)
	saves1, hb1, shed1, took := e.Stats.Other()["drop_saves"], len(r.h.Srv.Heartbeats(r.h.SourceID)), e.Stats.Dropped()["body_budget"], time.Since(start)
	freePool()
	stored, offered := r.settleK10(5 * time.Minute)
	r.inStall.Store(false)
	r.finish(fmt.Sprintf("S9 window=%v", window), stored, offered)
	allowed := 1 + uint64(took/uploader.DropSaveEvery) + uint64(hb1-hb0)
	t.Logf("S9: drops in the window=%d saves=%d heartbeats=%d allowed=%d", shed1-shed0, saves1-saves0, hb1-hb0, allowed)
	if shed1-shed0 < uint64(window/time.Second) {
		t.Fatalf("S9: only %d drops in %v: the drops were not continuous", shed1-shed0, window)
	}
	if took >= uploader.DropSaveEvery+uploader.DropSaveGap && saves1-saves0 <= uint64(hb1-hb0) {
		t.Fatalf("S9: no periodic save beyond %d heartbeats in %v", hb1-hb0, took)
	}
	if saves1-saves0 > allowed {
		t.Fatalf("S9: %d counter saves in %v, at most %d allowed", saves1-saves0, took, allowed)
	}
	if stored != offered || r.wholeLoss() != 0 {
		t.Fatalf("S9: stored %d of %d, counted %d", stored, offered, r.wholeLoss())
	}
}

// ---- S10: recovery ----

// k10S10: session-shaped P-W1 (CI: 4 conversations), one forced shed and a 30 s (CI 8 s) commit hold,
// then the release. Within 120 s of the release the queue head's age is under 5 s and the share of
// keyframe begins over a trailing window is back to its pre-stall level: no self-sustaining overload.
func k10S10(t *testing.T) {
	k10Race(t, false)
	p := pW1
	pre, hold, window := 4*time.Second, 8*time.Second, 6*time.Second
	if k10Long() {
		pre, hold, window = 30*time.Second, scaled(30*time.Second, k10Scale(t, 1)), 20*time.Second
	} else {
		p.conc = 4
	}
	r := newK10(t, k10Opts{scale: 1})
	e := r.h.Plugin.Engine()
	_, _, rt := r.h.Plugin.Runtime()
	d := r.warm(p, 10000)
	encoding := func() (kf, delta uint64) {
		o := e.Stats.Other()
		return o["begin_keyframe.no_base"] + o["begin_keyframe.interval"] + o["begin_keyframe.short_prefix"] + o["begin_keyframe.dropped"], o["begin_delta"]
	}
	r.startWindow()
	kf0, dl0 := encoding()
	r.drive(d, pre)
	r.settleK10(time.Minute)
	r.quiet()
	kf1, dl1 := encoding()
	if dl1 == dl0 {
		t.Fatal("S10: warmed conversations produced no deltas")
	}
	preShare := share(kf1-kf0, dl1-dl0)
	// One forced shed: the pool is full for one exchange's request.
	freePool := fillPool(e)
	r.nonStream("synthetic forced shed", "synthetic answer")
	freePool()
	if e.Stats.Dropped()["body_budget"] == 0 {
		t.Fatal("S10: the forced shed did not shed")
	}
	release := r.holdCaptureRetry()
	r.drive(d, hold+120*time.Second)
	time.Sleep(hold)
	released := time.Now()
	release()
	type point struct {
		at        time.Time
		kf, delta uint64
	}
	var pts []point
	var recovered time.Duration
	var postShare float64
	for time.Since(released) < 120*time.Second {
		time.Sleep(500 * time.Millisecond)
		kf, dl := encoding()
		now := time.Now()
		pts = append(pts, point{now, kf, dl})
		i := 0
		for i < len(pts) && now.Sub(pts[i].at) > window {
			i++
		}
		if now.Sub(released) < window || i == 0 {
			continue
		}
		w := pts[i-1]
		begins := (kf - w.kf) + (dl - w.delta)
		s := share(kf-w.kf, dl-w.delta)
		if rt.HeadAge(now) < 5*time.Second && begins >= 4 && dl > w.delta && s <= preShare+0.1 {
			recovered, postShare = now.Sub(released), s
			break
		}
	}
	d.end()
	stored, offered := r.settleK10(5 * time.Minute)
	r.inStall.Store(false)
	r.finish(fmt.Sprintf("S10 conversations=%d hold=%v", p.conc, hold), stored, offered)
	t.Logf("S10: keyframe share before=%.2f after=%.2f recovered %v after the release", preShare, postShare, recovered.Round(100*time.Millisecond))
	if recovered == 0 {
		t.Fatalf("S10: no recovery within 120 s of the release (keyframe share before %.2f)", preShare)
	}
	if stored != offered {
		t.Fatalf("S10: stored %d of %d (%v)", stored, offered, nonZero(e.Stats.Dropped()))
	}
}

func share(kf, delta uint64) float64 {
	if kf+delta == 0 {
		return 0
	}
	return float64(kf) / float64(kf+delta)
}
