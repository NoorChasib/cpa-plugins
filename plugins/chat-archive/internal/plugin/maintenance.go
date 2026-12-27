package plugin

import (
	"context"
	"errors"
	"fmt"
	"math"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/capture"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/fixture"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/hooks"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/outbox"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/protocol"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/pushalert"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/safego"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/mask"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/wire"
)

// Maintenance cadence: GC, the cap ladder, the idle sweep, requeue jobs and the status snapshot.
var (
	SnapshotEvery = 5 * time.Second
	GCEvery       = 60 * time.Second
	PushEvery     = 60 * time.Second
	RequeueChunk  = 64
)

// Routine maintenance waits while the write queue is behind (plugin 0.1.7). Maintain (GC, the
// incremental vacuum and wal_checkpoint(TRUNCATE)) takes the single write connection the writer needs,
// so it is skipped while the oldest envelope not yet written (queued, or in the write in progress) has
// waited more than MaintainDeferAge. Once the deferral has lasted MaintainDeferCap, one pass runs every
// MaintainDeferEvery, so a long backlog cannot stop GC for good. Eviction under disk pressure is not
// deferred: it prevents disk_guard sheds.
var (
	MaintainDeferAge   = 5 * time.Second
	MaintainDeferCap   = time.Hour
	MaintainDeferEvery = 10 * time.Minute
)

// maintDefer is the maintenance loop's deferral state: since is when the current deferral began (zero
// while the queue is current), forced when the last pass ran despite it.
type maintDefer struct {
	since, forced time.Time
}

// due reports whether a routine pass runs at now, with the write queue's head headAge old, and
// whether it runs only because the deferral reached its cap (forced).
func (d *maintDefer) due(now time.Time, headAge time.Duration) (run, forced bool) {
	if headAge <= MaintainDeferAge {
		d.since, d.forced = time.Time{}, time.Time{}
		return true, false
	}
	if d.since.IsZero() {
		d.since = now
	}
	if now.Sub(d.since) < MaintainDeferCap || !d.forced.IsZero() && now.Sub(d.forced) < MaintainDeferEvery {
		return false, false
	}
	d.forced = now
	return true, true
}

// snapshot is the in-memory status the maintenance goroutine refreshes; the status route and
// heartbeats read it and never touch SQLite.
type snapshot struct {
	at     time.Time
	outbox outbox.Stats
	ok     bool
	ob     *outbox.Outbox // the outbox the stats came from
}

// refreshSnapshot stores fresh outbox stats. When Stats fails it keeps the last good stats of the
// same outbox (marked not ok) instead of zeroes, so heartbeats never report an empty backlog
// because one query timed out. The stats query is bounded by ctx and by 5 s.
func (p *Plugin) refreshSnapshot(ctx context.Context, rs *runtimeState) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	s, err := rs.ob.Stats(ctx)
	if err != nil {
		if prev := p.snap.Load(); prev != nil && prev.ob == rs.ob {
			p.snap.Store(&snapshot{at: prev.at, outbox: prev.outbox, ok: false, ob: rs.ob})
		} else {
			p.snap.Store(nil)
		}
		return
	}
	p.snap.Store(&snapshot{at: p.now().UTC(), outbox: s, ok: true, ob: rs.ob})
}

// A stopped instance can still show its last snapshot. Active readers
// must never combine one outbox's counts with another runtime's identity.
func (p *Plugin) snapshotFor(rs *runtimeState) *snapshot {
	sn := p.snap.Load()
	if sn != nil && rs != nil && sn.ob != rs.ob {
		return nil
	}
	return sn
}

// maintenance: status snapshot every 5 s; GC, pressure ladder and idle sweep every 60 s;
// requeue jobs in bounded chunks.
func (p *Plugin) maintenance(ctx context.Context, rs *runtimeState) {
	t := time.NewTicker(SnapshotEvery)
	defer t.Stop()
	lastGC := time.Time{}
	var d maintDefer
	for {
		safego.Checkpoint("maintenance")
		p.runJob(ctx, rs)
		p.refreshSnapshot(context.Background(), rs)
		if time.Since(lastGC) >= GCEvery {
			lastGC = time.Now()
			p.gc(ctx, rs, &d)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// gc runs the routine maintenance pass unless the write queue is behind (maintDefer), then the
// pressure ladder's eviction and the idle sweep, which are never deferred.
func (p *Plugin) gc(ctx context.Context, rs *runtimeState, d *maintDefer) {
	now := time.Now()
	run, forced := d.due(now, rs.capture.HeadAge(now))
	if d.since.IsZero() {
		rs.maintDeferSince.Store(0)
	} else {
		rs.maintDeferSince.Store(d.since.UnixNano())
	}
	switch {
	case !run:
		p.engine.Stats.Count("maintain_deferred", 1)
	case forced:
		p.engine.Stats.Count("maintain_forced", 1)
	}
	if run {
		behind := func() bool { return rs.capture.HeadAge(time.Now()) > MaintainDeferAge }
		maintainPasses(ctx, forced, behind, rs.ob.Maintain)
	}
	ps := rs.capture.RefreshPressure()
	if ps.Level >= outbox.PressureEvict {
		ectx, cancel := context.WithTimeout(ctx, 30*time.Second)
		_ = rs.ob.Evict(ectx)
		cancel()
		rs.capture.RefreshPressure()
	}
	p.engine.Sweep(p.engine.Now().Add(-hooks.IdleAfter))
}

// maintainPasses runs Maintain while it reports more work, at most 16 passes, and returns how many
// it ran. A forced run (the deferral's cap) is one pass; a routine run stops before a further pass
// once the write queue is behind again.
func maintainPasses(ctx context.Context, forced bool, behind func() bool, maintain func(context.Context) (bool, error)) int {
	n := 0
	for n < 16 && (n == 0 || !forced && !behind()) {
		gctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		more, err := maintain(gctx)
		cancel()
		n++
		if err != nil || !more {
			break
		}
	}
	return n
}

// runJob advances the current requeue job by one bounded chunk.
func (p *Plugin) runJob(ctx context.Context, rs *runtimeState) {
	q := &p.jobs
	q.mu.Lock()
	j := q.cur
	if j != nil {
		j.State = "running"
	}
	q.mu.Unlock()
	if j == nil {
		return
	}
	finish := func(state string) {
		q.mu.Lock()
		j.State, j.FinishedAt = state, p.now().UTC()
		q.done = append(q.done, *j)
		if len(q.done) > 8 {
			q.done = q.done[len(q.done)-8:]
		}
		q.cur = nil
		q.mu.Unlock()
		rs.up.Notify()
	}
	if rs.ob.Meta().OutboxID != j.outboxID {
		finish("failed")
		return
	}
	rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	dead, err := rs.ob.DeadLetters(rctx, j.Reason, j.cursor, j.before, RequeueChunk)
	if ctx.Err() != nil {
		return // resume on the same outbox after reconfiguration
	}
	if err != nil {
		finish("failed")
		return
	}
	for _, d := range dead {
		if ctx.Err() != nil {
			return // stopping: the job resumes from its cursor if the runtime starts again
		}
		var requeued, skipped, failed uint64
		// One dead letter gets its own bound: masking a large piece may take up to MaskTimeout.
		ictx, icancel := context.WithTimeout(ctx, capture.MaskTimeout+30*time.Second)
		load := func(h wire.Hash) (wire.PieceKind, string, []byte, error) { return rs.ob.Piece(ictx, h) }
		env, held, err := capture.Requeued(ictx, d.Envelope, j.Remask, load, rs.masker, p.engine.Pool)
		switch {
		case errors.Is(err, capture.ErrRemaskBase):
			skipped = 1
		case err != nil:
			failed = 1 // ErrRemaskBudget included: a later requeue, with the pool free, may pass
		default:
			if _, err := rs.ob.Requeue(ictx, d.Seq, env); err != nil {
				failed = 1
			} else {
				requeued = 1
			}
		}
		p.engine.Pool.Release(held)
		icancel()
		q.mu.Lock()
		j.Processed++
		j.Requeued += requeued
		j.Skipped += skipped
		j.Failed += failed
		j.cursor = d.Seq
		q.mu.Unlock()
	}
	if len(dead) < RequeueChunk || j.cursor+1 >= j.before {
		finish("done")
	}
}

func (p *Plugin) pushLoop(ctx context.Context, rs *runtimeState) {
	safego.Checkpoint("push_alert")
	if rs.alerter == nil {
		<-ctx.Done()
		return
	}
	t := time.NewTicker(PushEvery)
	defer t.Stop()
	for {
		safego.Checkpoint("push_alert")
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		var s pushalert.Snapshot
		if sn := p.snapshotFor(rs); sn != nil {
			s.OldestPendingAgeS, s.Pressure = sn.outbox.OldestPendingAgeS, sn.outbox.Pressure
		}
		s.Dropped, s.Faults = p.engine.Stats.Dropped(), p.engine.Stats.Faults()
		if due := rs.alerter.Evaluate(s, p.now()); len(due) > 0 {
			sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			rs.alerter.Send(sctx, due)
			cancel()
		}
	}
}

// ---- status and heartbeat ----

func readRuntime(rt *capture.Runtime, pool *hooks.Pool) wire.RuntimeStats {
	samples := []metrics.Sample{
		{Name: "/memory/classes/total:bytes"},
		{Name: "/memory/classes/heap/objects:bytes"},
		{Name: "/memory/classes/heap/unused:bytes"},
		{Name: "/gc/cycles/total:gc-cycles"},
	}
	metrics.Read(samples)
	val := func(i int) uint64 {
		if samples[i].Value.Kind() == metrics.KindUint64 {
			return samples[i].Value.Uint64()
		}
		return 0
	}
	s := wire.RuntimeStats{Sys: val(0), HeapInuse: val(1) + val(2), GCCycles: val(3), Goroutines: uint64(runtime.NumGoroutine())}
	if lim := debug.SetMemoryLimit(-1); lim > 0 { // a negative argument reads the applied limit
		s.MemLimit = uint64(lim)
	}
	s.InflightBodyBytes = uint64(max(pool.Used()-pool.StreamUsed(), 0))
	s.StreamAccumBytes = uint64(max(rt.StreamAccumBytes(), 0))
	s.ActiveStreams = uint64(max(rt.ActiveStreams(), 0))
	return s
}

func reportedState(state string, faults []string) string {
	if state == StateRunning && len(faults) > 0 {
		return StateDegraded
	}
	return state
}

// heartbeat builds one heartbeat (counts, names and times only).
func (p *Plugin) heartbeat(rs *runtimeState, state string) wire.Heartbeat {
	st := p.engine.Stats
	hs := st.Hooks()
	if state == "" {
		state = StateRunning
	}
	faults := st.Faults()
	hb := wire.Heartbeat{
		V: wire.ProtocolV1, OutboxID: rs.ob.Meta().OutboxID, BootID: p.bootID, N: p.hbN.Add(1), SentAt: p.now().UTC(),
		StartedAt: p.startedAt, Component: "cpa-plugin", Version: Version, State: reportedState(state, faults), MaskVersion: mask.Version,
		RulesetSHA: mask.RulesetSHA256(), ExactRev: rs.masker.Get().Rev, LastHookAt: hs.LastHookAt, LastUsageAt: hs.LastUsageAt,
		Calls: hs.Calls, HookErrors: hs.Errors, Panics: st.Panics(), Dropped: st.Dropped(), HookP50us: hs.P50us, HookP99us: hs.P99us,
		Uploader: rs.up.Stats(), Runtime: readRuntime(rs.capture, p.engine.Pool), Masker: rs.capture.MaskerStats(),
		Faults: faults,
	}
	hb.Runtime.WritePath = p.heartbeatWritePath(rs)
	if s := p.hostSchema.Load(); s > 0 {
		hb.HostVersion = fmt.Sprintf("schema:%d", s)
	}
	if sn := p.snapshotFor(rs); sn != nil {
		hb.Outbox = sn.outbox.OutboxStats
	}
	return hb
}

// maintDeferred returns how long routine maintenance has been deferred for the write queue (0: not).
func maintDeferred(rs *runtimeState) time.Duration {
	if at := rs.maintDeferSince.Load(); at != 0 {
		return max(time.Since(time.Unix(0, at)), 0)
	}
	return 0
}

// heartbeatWritePath is the heartbeat's runtime.write_path. Its peaks are the ones since the previous
// heartbeat, so each heartbeat reports its own minute; the status route keeps the peaks since the start.
func (p *Plugin) heartbeatWritePath(rs *runtimeState) *wire.WritePathStats {
	now := time.Now()
	wp := rs.capture.WritePath(now, true)
	e := p.engine
	return &wire.WritePathStats{
		Queue: uint64(wp.Queue), QueuePeak: uint64(wp.QueuePeak),
		HeadAgeMS: uint64(wp.HeadAge.Milliseconds()), HeadAgePeakMS: uint64(wp.HeadAgePeak.Milliseconds()),
		MetadataBytes: uint64(max(e.Metadata.Used(), 0)), MetadataPeakBytes: uint64(max(e.Metadata.WindowPeak(), 0)),
		PoolBytes: uint64(max(e.Pool.Used(), 0)), PoolPeakBytes: uint64(max(e.Pool.WindowPeak(), 0)),
		Shedding: wp.Shedding, WriteUnavailable: e.Stats.HasFault("write_unavailable"),
		Commits: wp.Writer.Commits, EnvelopesPerS: round2(wp.Writer.EnvelopesPerS),
		CommitP50MS: durMS(wp.Writer.CommitP50), CommitP99MS: durMS(wp.Writer.CommitP99),
		MaintainDeferredS: uint64(maintDeferred(rs).Seconds()),
	}
}

// durMS is d in milliseconds to two decimals.
func durMS(d time.Duration) float64 { return round2(float64(d) / float64(time.Millisecond)) }

func round2(v float64) float64 { return math.Round(v*100) / 100 }

// status is the management status body: counts, names and times only, never content.
func (p *Plugin) status() map[string]any {
	p.mu.RLock()
	rs, cfg, state, reason := p.rt, p.cfg, p.state, p.reason
	p.mu.RUnlock()
	st := p.engine.Stats
	hs, dropped := st.Hooks(), st.Dropped()
	faults := st.Faults()
	tokenRef := func(env, file string) string {
		switch {
		case env != "":
			return "env"
		case file != "":
			return "file"
		}
		return "missing"
	}
	out := map[string]any{
		"api_schema": 1, "plugin": ID, "version": Version, "schema": protocol.SchemaVersion, "state": reportedState(state, faults), "boot_id": p.bootID,
		"started_at": p.startedAt,
		"config": map[string]any{
			"archive_url_configured": cfg.ArchiveURL != "", "source_token": tokenRef(cfg.SourceTokenEnv, cfg.SourceTokenFile),
			"hmac_key": tokenRef(cfg.HMACKeyEnv, cfg.HMACKeyFile), "hmac_key_id": cfg.HMACKeyID, "capture": cfg.Capture,
			"workers": cfg.Workers, "outbox_cap_bytes": cfg.OutboxCapBytes, "replay_retention_hours": cfg.ReplayRetentionHours,
			"memory_limit_mib": cfg.MemoryLimitMiB, "max_rpc_mib": cfg.MaxRPCMiB, "data_dir_default": cfg.DataDir == "",
			"account_labels": len(cfg.Labels()), "exact_fingerprints": len(cfg.ExactFPs()),
			"pushover": tokenRef(cfg.PushoverAppTokenEnv, cfg.PushoverAppTokenFile) != "missing" &&
				tokenRef(cfg.PushoverUserKeyEnv, cfg.PushoverUserKeyFile) != "missing",
		},
		"last_hook_at": hs.LastHookAt, "last_usage_at": hs.LastUsageAt, "calls": hs.Calls, "hook_errors": hs.Errors,
		"hook_p50_us": hs.P50us, "hook_p99_us": hs.P99us, "dropped": dropped, "counters": st.Other(),
		"recovered_panics": st.Panics(), "recovered_panic_types": st.PanicTypes(), "faults": faults, "requeue_jobs": p.jobs.snapshot(),
		"pool": map[string]int64{"used": p.engine.Pool.Used(), "stream": p.engine.Pool.StreamUsed(), "peak": p.engine.Pool.Peak(),
			"cap": p.engine.Pool.Cap()},
	}
	if reason != "" {
		out["reason"] = reason
	}
	if s := p.hostSchema.Load(); s > 0 {
		out["host_schema"] = s
	}
	if sn := p.snapshotFor(rs); sn != nil {
		out["outbox"] = sn.outbox.OutboxStats
		out["dead_letters"] = sn.outbox.DeadByReason
		out["unclean_runs"] = sn.outbox.UncleanRuns
		out["snapshot_at"] = sn.at
	}
	if rs != nil {
		out["uploader"] = rs.up.Stats()
		out["masker"] = rs.capture.MaskerStats()
		out["runtime"] = readRuntime(rs.capture, p.engine.Pool)
		out["media_fetch_queue"] = rs.up.Media().Len()
		// 0.1.7's write queue has no slot limit and no hold budget: queue_entries and the hold_* keys are
		// kept for readers of 0.1.6's status and report 0. Peaks are since the start; the writer's rate
		// and commit percentiles cover the last minute.
		wp := rs.capture.WritePath(time.Now(), false)
		meta, metaPeak := rs.capture.MetadataBytes()
		shedding := 0
		if wp.Shedding {
			shedding = 1
		}
		out["write_path"] = map[string]any{"queue": wp.Queue, "queue_peak": wp.QueuePeak, "queue_entries": 0,
			"hold_bytes": 0, "hold_peak_bytes": 0, "hold_budget_bytes": 0,
			"metadata_bytes": meta, "metadata_peak_bytes": metaPeak, "metadata_budget_bytes": p.engine.Metadata.Cap(),
			"head_age_ms": wp.HeadAge.Milliseconds(), "head_age_peak_ms": wp.HeadAgePeak.Milliseconds(),
			"shedding": shedding, "shed_bodies": dropped["write_shed"],
			"commits": wp.Writer.Commits, "envelopes_per_s": round2(wp.Writer.EnvelopesPerS),
			"commit_p50_ms": durMS(wp.Writer.CommitP50), "commit_p99_ms": durMS(wp.Writer.CommitP99),
			"maintain_deferred_s": int64(maintDeferred(rs).Seconds())}
	}
	if fixture.Enabled {
		out["fixture_records"] = p.engine.Fixture.Snapshot()
	}
	return out
}
