// Package engine wires the pure pieces together: it classifies intercepted
// requests, feeds the learner, promotes quorum candidates into config.yaml
// from a background worker, persists state, and publishes a status snapshot.
//
// Hot-path contract: Observe is called synchronously from the host's
// request.intercept_before RPC for every model request. It performs bounded
// header parsing and bounded bookkeeping under one mutex, never touches
// disk, never calls back into the host, and never blocks on the promotion
// worker.
//
// Concurrency contract: every plugin-owned goroutine and timer callback is
// registered in the workers WaitGroup and recovers panics into a faulted
// state, so Stop is a write barrier (no config write can start or finish
// after it returns) and a bug in the plugin can never take CPA down.
package engine

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/auto-baseline/internal/clock"
	"github.com/NoorChasib/cpa-plugins/plugins/auto-baseline/internal/config"
	"github.com/NoorChasib/cpa-plugins/plugins/auto-baseline/internal/configfile"
	"github.com/NoorChasib/cpa-plugins/plugins/auto-baseline/internal/fingerprint"
	"github.com/NoorChasib/cpa-plugins/plugins/auto-baseline/internal/learner"
	"github.com/NoorChasib/cpa-plugins/plugins/auto-baseline/internal/sanitize"
	"github.com/NoorChasib/cpa-plugins/plugins/auto-baseline/internal/statefile"
)

// Operational constants.
const (
	// stateSaveInterval bounds how long accepted observations stay unsaved.
	stateSaveInterval = 5 * time.Minute
	// maxWriteAttempts bounds read-modify-write retries when another writer
	// changes config.yaml between the plugin's read and write.
	maxWriteAttempts = 3
	// reloadGracePeriod is how long a written promotion may stay unconfirmed
	// before status warns that CPA did not reload the file.
	reloadGracePeriod = 2 * time.Minute

	sourceObserved   = "observed"
	sourceManagement = "management"
)

// providers lists the managed providers in status order.
var providers = [...]fingerprint.Provider{fingerprint.ProviderClaude, fingerprint.ProviderCodex}

// ApplyFunc is the config.yaml read-modify-write seam (tests inject fakes).
type ApplyFunc func(path, backupDir string, candidate fingerprint.Candidate, check func(configfile.Snapshot) error) (configfile.Snapshot, error)

// ReadFunc is the config.yaml read seam.
type ReadFunc func(path string) (configfile.Snapshot, error)

// DryRunApplyFunc is the config.yaml dry-run edit seam. changed reports
// whether the file was rewritten.
type DryRunApplyFunc func(path, backupDir string, enabled bool, check func(configfile.Snapshot) error) (configfile.Snapshot, bool, error)

// PreviewFunc is the dry-run promotion seam: everything Apply does except
// the write.
type PreviewFunc func(path string, candidate fingerprint.Candidate, check func(configfile.Snapshot) error) (configfile.Snapshot, error)

// Deps are the engine's injected collaborators.
type Deps struct {
	Clock    clock.Clock
	Log      func(level, message string)
	RunAsync func(func())
	// Apply / ApplyDryRun / Preview / Read / DetectMode default to the
	// configfile package.
	Apply       ApplyFunc
	ApplyDryRun DryRunApplyFunc
	Preview     PreviewFunc
	Read        ReadFunc
	DetectMode  func() configfile.DeploymentMode
	LoadState   func(string) (*statefile.State, error)
}

// Engine is the plugin's stateful core.
type Engine struct {
	mu       sync.Mutex
	cfg      config.Config
	clk      clock.Clock
	log      func(level, message string)
	runAsync func(func())
	apply    ApplyFunc
	read     ReadFunc
	detect   func() configfile.DeploymentMode
	load     func(string) (*statefile.State, error)
	save     func(string, *statefile.State, time.Time) error

	learner *learner.Learner
	state   *statefile.State

	started   bool
	stopped   bool
	restoring bool // no save may replace state before its pending records are merged
	// configGen increments on every Reconfigure; a promotion attempt stamps
	// the generation it planned under and aborts if it changed before apply.
	configGen uint64

	// faultMu guards the fault fields. It is separate from mu so that
	// recoverWorker can record a panic that happened while mu was held
	// without deadlocking; every mu critical section uses defer Unlock so the
	// panic releases mu on its way out.
	faultMu     sync.Mutex
	faulted     bool
	faultReason string
	faultAt     time.Time

	// mutations counts state changes; savedGen is the generation last
	// committed to disk. saveMu serializes saves (single flight).
	mutations uint64
	savedGen  uint64
	saveMu    sync.Mutex

	configPath      string
	configSource    string
	configExists    bool
	configWritable  bool
	configError     string
	configReadAt    time.Time
	configHash      string
	backupDir       string
	backupWritable  bool
	backupError     string
	mode            configfile.DeploymentMode
	modeUnsupported bool
	modeLogged      bool
	configLayout    configfile.Layout
	// configUpstream mirrors Snapshot.Upstream: the file has CPA v8.0.11+'s
	// upstream section, so upstream.* names are canonical.
	configUpstream bool
	effective      map[fingerprint.Provider]configfile.Effective
	disableCodex   bool
	// disableCodexSource is where disableCodex came from (upstream, v8,
	// legacy, default).
	disableCodexSource configfile.Source
	// awaitingReload records, per provider, when a written promotion is
	// still waiting for CPA's hot reload to be observed.
	awaitingReload map[fingerprint.Provider]time.Time
	// Every read records writeEpoch before opening the file. A read begun
	// before a successful promotion cannot replace its effective baseline.
	writeEpoch uint64
	// deferredLogs collects messages produced under mu; flushLogs emits
	// them after the lock is released so the host is never called with mu
	// held.
	deferredLogs []string
	// dryRunPending is set after the dry-run toggle wrote config.yaml and
	// until a reconfigure delivers the new value (or reverts it).
	dryRunPending   bool
	dryRunTarget    bool
	dryRunWrittenAt time.Time
	// applyDryRun is the config.yaml dry-run edit seam (tests inject fakes).
	applyDryRun DryRunApplyFunc
	// preview is the dry-run promotion seam.
	preview PreviewFunc

	stateLoaded     bool
	stateError      string
	stateSaveAt     time.Time
	restoredDropped int

	saveTimer  clock.Timer
	retryTimer clock.Timer
	retryAt    time.Time // earliest outstanding provider cooldown

	promotionInFlight bool
	rescan            bool
	// forcedQueue holds at most one forced candidate per provider (the
	// highest version wins; ties keep the first). An entry stays queued
	// until its attempt reaches a terminal outcome; an attempt aborted by the
	// write barrier re-queues it so an enabling reconfigure replays it.
	forcedQueue map[fingerprint.Provider]fingerprint.Candidate
	workers     sync.WaitGroup

	// postWriteHook runs inside the post-write critical section; tests use
	// it to inject a panic while mu is held.
	postWriteHook func()
}

// New builds an Engine. Call Start to load state and begin learning.
func New(cfg config.Config, deps Deps) *Engine {
	if deps.Clock == nil {
		deps.Clock = clock.Real{}
	}
	if deps.Log == nil {
		deps.Log = func(string, string) {}
	}
	if deps.RunAsync == nil {
		deps.RunAsync = func(f func()) { go f() }
	}
	if deps.Apply == nil {
		deps.Apply = configfile.Apply
	}
	if deps.Read == nil {
		deps.Read = configfile.Read
	}
	if deps.ApplyDryRun == nil {
		deps.ApplyDryRun = configfile.ApplyDryRun
	}
	if deps.Preview == nil {
		deps.Preview = configfile.Preview
	}
	if deps.DetectMode == nil {
		deps.DetectMode = configfile.DetectDeploymentMode
	}
	if deps.LoadState == nil {
		deps.LoadState = statefile.Load
	}
	e := &Engine{
		cfg:            cfg,
		clk:            deps.Clock,
		log:            deps.Log,
		runAsync:       deps.RunAsync,
		apply:          deps.Apply,
		applyDryRun:    deps.ApplyDryRun,
		preview:        deps.Preview,
		read:           deps.Read,
		detect:         deps.DetectMode,
		load:           deps.LoadState,
		save:           statefile.Save,
		state:          statefile.New(),
		effective:      make(map[fingerprint.Provider]configfile.Effective),
		awaitingReload: make(map[fingerprint.Provider]time.Time),
		forcedQueue:    make(map[fingerprint.Provider]fingerprint.Candidate),
	}
	e.learner = learner.New(settingsFor(cfg), managedFor(cfg), e.clk.Now)
	return e
}

func settingsFor(cfg config.Config) learner.Settings {
	return learner.Settings{
		MinObservations:     cfg.MinObservations,
		MinDistinctSessions: cfg.MinDistinctSessions,
		ObservationWindow:   cfg.ObservationWindow,
		MinVersion: map[fingerprint.Provider]fingerprint.Version{
			fingerprint.ProviderClaude: cfg.ClaudeMinVersion,
			fingerprint.ProviderCodex:  cfg.CodexMinVersion,
		},
		Rules: cfg.Rules(),
	}
}

func managedFor(cfg config.Config) []fingerprint.Provider {
	var out []fingerprint.Provider
	for _, p := range providers {
		if cfg.Manages(p) {
			out = append(out, p)
		}
	}
	return out
}

// Start loads persisted state, discovers config.yaml, reads the effective
// baselines, and arms the periodic save. It is idempotent.
func (e *Engine) Start() {
	e.mu.Lock()
	if e.started || e.restoring {
		e.mu.Unlock()
		return
	}
	e.restoring = true
	e.stopped = false
	stateDir := e.cfg.StateDir
	e.mu.Unlock()

	dropped := e.restoreState(stateDir)

	e.mu.Lock()
	if !e.stopped {
		e.armSaveTimerLocked()
	}
	dryRun, path, source := e.cfg.DryRun, e.configPath, e.configSource
	e.mu.Unlock()
	if dropped > 0 {
		e.log("warn", fmt.Sprintf("auto-baseline: dropped %d restored candidate(s) that failed validation", dropped))
	}
	e.log("info", fmt.Sprintf("auto-baseline started: learning enabled (dry-run=%t, config=%s via %s)", dryRun, path, source))
	e.kickPromotion()
}

// restoreState runs before first admission or behind the migration barrier.
// Read the destination config after installing its reload markers, but before
// validating pending records. A newly discovered pause must only be flushed
// after the learner holds both the restored and the live evidence.
func (e *Engine) restoreState(dir string) int {
	st, err := e.load(dir)
	e.mu.Lock()
	cfg, migrating := e.cfg, e.started
	var live []learner.Pending
	if migrating {
		live = e.learner.Export()
		// A migration may also switch config paths. Never validate against
		// the old baseline, even if reading the destination fails.
		e.learner = learner.New(settingsFor(cfg), managedFor(cfg), e.clk.Now)
	}
	e.state = st
	e.stateLoaded = err == nil
	e.stateError = sanitize.Error(err)
	e.savedGen = e.mutations
	e.awaitingReload = make(map[fingerprint.Provider]time.Time)
	for p, lp := range e.state.LastPromotion {
		if lp != nil && lp.AwaitingReload {
			e.awaitingReload[p] = lp.At
		}
	}
	e.mu.Unlock()
	if err != nil {
		e.log("warn", "auto-baseline: state file unusable, starting fresh: "+sanitize.Error(err))
	}
	if !migrating || cfg.Enabled {
		e.refreshConfig()
	}
	e.mu.Lock()
	now := e.clk.Now()
	dropped := e.learner.Import(e.state.Pending, now)
	e.state.Pending = nil
	if migrating {
		dropped += e.learner.Import(live, now)
		// A pause restored from the destination cancels parked forces just
		// like one detected by a fresh reload.
		for p := range e.state.Paused {
			delete(e.forcedQueue, p)
		}
		e.mutations++
	}
	e.restoredDropped = dropped
	e.started = true
	e.restoring = false
	e.mu.Unlock()
	e.flushLogs()
	return dropped
}

// Reconfigure applies a new config. When any write-affecting field changed
// (config-path, backup-dir, state-dir, dry-run, floors, manage-*, enabled) it
// first drains in-flight workers and timers exactly like Stop, so no attempt
// planned under the old config can write under the new one; every attempt
// additionally carries a config generation that is re-checked before apply.
// A state-dir change flushes to the old dir, then loads and merges from the
// new one. Reconfigure re-resolves config.yaml, refreshes baselines (which
// confirms awaiting promotions whose value is now on disk), and clears the
// faulted flag. Disabling stops promotions while retaining status. When any
// classifier-affecting rule changed, pending evidence gathered under the old
// rules is discarded.
func (e *Engine) Reconfigure(cfg config.Config) {
	e.mu.Lock()
	old := e.cfg
	writeChanged := old.WriteFingerprint() != cfg.WriteFingerprint()
	rulesChanged := old.ClassifierFingerprint() != cfg.ClassifierFingerprint()
	e.configGen++
	started, wasStopped := e.started, e.stopped
	migrating := started && old.StateDir != cfg.StateDir
	e.mu.Unlock()

	if writeChanged {
		e.drain() // write barrier: nothing planned under the old config may proceed
	}

	if migrating {
		// Flush the original observations under the original rules.
		e.saveState(true)
	}

	e.mu.Lock()
	e.restoring = migrating
	e.cfg = cfg
	e.learner.Reconfigure(settingsFor(cfg), managedFor(cfg))
	if rulesChanged {
		e.learner.Reset()
		e.mutations++
	}
	if e.dryRunPending && cfg.DryRun == e.dryRunTarget {
		// CPA reloaded the file the toggle wrote: the runtime flag now
		// matches the requested value.
		e.dryRunPending = false
	}
	// An operator change to a write-affecting setting (config-path,
	// dry-run, floors, ...) is the explicit action that resumes providers
	// paused after an ineffective promotion. CPA reconfigures the plugin on
	// every config reload, but only a real settings change gets here.
	resumed := writeChanged && e.clearPausesLocked()
	wasFaulted, _ := e.syncFaultLocked(true)
	e.mu.Unlock()

	if rulesChanged {
		e.log("info", "auto-baseline: classifier rules changed; pending evidence cleared")
	}
	if resumed {
		e.log("info", "auto-baseline: plugin settings changed; paused promotions resumed")
	}
	if wasFaulted {
		e.log("info", "auto-baseline: fault cleared by reconfigure")
	}
	if migrating {
		dropped := e.restoreState(cfg.StateDir)
		e.log("info", fmt.Sprintf("auto-baseline: state dir changed %s -> %s (merged; %d restored candidate(s) dropped)", old.StateDir, cfg.StateDir, dropped))
	}
	if !cfg.Enabled {
		e.Stop()
		return
	}
	if !started {
		// Registered disabled, enabled later: the new config is already in
		// place, so a plain Start does the right thing.
		e.Start()
		return
	}
	if !migrating {
		e.refreshConfig()
		e.flushLogs()
	}
	e.mu.Lock()
	if wasStopped || writeChanged {
		e.stopped = false
		e.armSaveTimerLocked()
	}
	e.mu.Unlock()
	e.kickPromotion()
}

// drain stops timers and waits for every worker and timer callback to
// leave. It leaves the engine marked stopped; callers that intend to resume
// clear the flag afterwards.
func (e *Engine) drain() {
	e.mu.Lock()
	e.stopped = true
	e.stopTimersLocked()
	e.mu.Unlock()
	e.workers.Wait()
}

// stopTimersLocked cancels the save and cooldown timers. Each timer was
// counted into workers when armed (see armTimerLocked); when Stop() reports
// the callback had not yet fired we own its Done, otherwise the callback
// does.
func (e *Engine) stopTimersLocked() {
	for _, t := range []*clock.Timer{&e.saveTimer, &e.retryTimer} {
		if *t == nil {
			continue
		}
		if (*t).Stop() {
			e.workers.Done()
		}
		*t = nil
	}
}

// armTimerLocked registers the timer with the WaitGroup BEFORE arming it so
// no Add can ever race a Wait. The callback runs f and owns Done unless it
// was cancelled first (then stopTimersLocked owns it). f runs outside mu.
func (e *Engine) armTimerLocked(slot *clock.Timer, after time.Duration, name string, f func()) {
	if *slot != nil {
		if (*slot).Stop() {
			e.workers.Done()
		}
		*slot = nil
	}
	e.workers.Add(1)
	var self clock.Timer
	defer func() {
		// A panic while scheduling leaves no callback to own the admission.
		if self == nil {
			e.workers.Done()
		}
	}()
	self = e.clk.AfterFunc(after, func() {
		defer e.workers.Done()
		defer e.recoverWorker(name)
		if e.takeTimer(slot, &self) {
			f()
		}
	})
	*slot = self
}

// takeTimer ignores a callback superseded by cancellation or rearming.
// Read self only under mu because a very short timer can fire before
// AfterFunc returns its handle.
func (e *Engine) takeTimer(slot, self *clock.Timer) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if *slot != *self {
		return false
	}
	*slot = nil
	return !e.stopped
}

// Stop halts timers and promotions, waits for every in-flight worker and
// timer callback, and flushes state. After Stop returns no config write can
// start or complete. A later Reconfigure with Enabled=true resumes.
func (e *Engine) Stop() {
	e.drain()
	e.saveState(true)
}

// Shutdown is Stop plus a final flush; kept as a distinct entry point for the
// runtime's terminal path.
func (e *Engine) Shutdown() {
	e.Stop()
}

// isFaulted reads the fault flag without touching mu.
func (e *Engine) isFaulted() (bool, string) {
	e.faultMu.Lock()
	defer e.faultMu.Unlock()
	return e.faulted, e.faultReason
}

// syncFaultLocked publishes a pending fault to durable state before status,
// save or reconfiguration. Recovery itself must never need the engine lock.
func (e *Engine) syncFaultLocked(clearFault bool) (bool, string) {
	e.faultMu.Lock()
	defer e.faultMu.Unlock()
	faulted, reason := e.faulted, e.faultReason
	if faulted && (e.state.LastError != reason || !e.state.LastErrorAt.Equal(e.faultAt)) {
		e.state.LastError = reason
		e.state.LastErrorAt = e.faultAt
		e.mutations++
	}
	if clearFault {
		e.faulted, e.faultReason = false, ""
	}
	return faulted, reason
}

func (e *Engine) recoverWorker(name string) {
	if cause := recover(); cause != nil {
		e.recordPanic(name, cause)
	}
}

// The injected clock or logger may itself be what panicked. Recovery still
// has to publish the fault and let the worker release its admission.
func (e *Engine) recordPanic(name string, cause any) (reason string) {
	reason = sanitize.Error(fmt.Errorf("panic in %s: %v", name, cause))
	at := time.Now()
	func() {
		defer func() { _ = recover() }()
		at = e.clk.Now()
	}()
	e.faultMu.Lock()
	e.faulted, e.faultReason, e.faultAt = true, reason, at
	e.faultMu.Unlock()
	defer func() { _ = recover() }()
	e.log("error", "auto-baseline: "+reason+"; writes suspended until reconfigure")
	return reason
}

// refreshConfig resolves the config path, probes it and the backup dir,
// detects unsupported deployment modes, and reads effective baselines.
// Callers flush deferred pause logs once restored evidence is safe to save.
func (e *Engine) refreshConfig() {
	e.mu.Lock()
	override := e.cfg.ConfigPath
	backupDir := e.cfg.EffectiveBackupDir()
	epoch := e.writeEpoch
	e.mu.Unlock()

	path, source := configfile.ResolvePath(override)
	mode := e.detect()
	exists, writable, probeErr := configfile.Probe(path)
	backupWritable, backupErr := configfile.ProbeDir(backupDir)
	var snap configfile.Snapshot
	var readErr error
	if exists && probeErr == nil {
		snap, readErr = e.read(path)
	}

	e.mu.Lock()
	e.configPath = path
	e.configSource = source
	e.configExists = exists
	e.configWritable = writable
	e.configReadAt = e.clk.Now()
	e.backupDir = backupDir
	e.backupWritable = backupWritable
	e.backupError = ""
	if backupErr != nil {
		e.backupError = sanitize.Error(backupErr)
	} else if !backupWritable {
		e.backupError = "backup dir is not writable; nothing can be promoted"
	}
	e.mode = mode
	e.modeUnsupported = mode.Name != "" && override == ""
	logMode := e.modeUnsupported && !e.modeLogged
	if logMode {
		e.modeLogged = true
	}
	switch {
	case probeErr != nil:
		e.configError = sanitize.Error(probeErr)
	case !exists:
		e.configError = "config file does not exist; learning continues but nothing can be promoted"
	case readErr != nil:
		e.configError = sanitize.Error(readErr)
	case !writable:
		e.configError = "config file is not writable by the CPA process; learning continues but nothing can be promoted"
	default:
		e.configError = ""
	}
	if exists && probeErr == nil && readErr == nil {
		e.applySnapshotLocked(snap, epoch)
	}
	e.mu.Unlock()
	if logMode {
		e.log("warn", fmt.Sprintf("auto-baseline: CPA appears to run in %s mode (%s); the local config file is not the effective configuration, so automatic writes are disabled. Set config-path explicitly to override, or run a host-side updater (see docs/troubleshooting.md).", mode.Name, mode.Reason))
	}
}

// applySnapshotLocked records a freshly read config snapshot as the effective
// baseline, settles awaiting promotions against it, and informs the learner.
// readEpoch is the writeEpoch taken before the file was read.
func (e *Engine) applySnapshotLocked(snap configfile.Snapshot, readEpoch uint64) {
	if readEpoch < e.writeEpoch {
		return
	}
	e.configHash = snap.SHA256
	e.configLayout = snap.Layout
	e.configUpstream = snap.Upstream
	e.disableCodex = snap.DisableCodexCloaking
	e.disableCodexSource = snap.DisableCodexCloakingSource
	now := e.clk.Now()
	for _, eff := range []configfile.Effective{snap.Claude, snap.Codex} {
		p := eff.Provider
		e.effective[p] = eff
		if pause := e.state.Paused[p]; pause != nil {
			switch {
			case pause.ConfigSHA256 != "" && pause.ConfigSHA256 != snap.SHA256:
				// A loop-guard refusal is re-evaluated once the file changes.
				delete(e.state.Paused, p)
			case configfile.CarriesCandidate(eff, pause.Candidate):
				// The paused tuple is in effect after all (restored by hand,
				// say); there is nothing left to hold back.
				delete(e.state.Paused, p)
			}
		}
		e.state.Baselines[p] = baselineAt(eff, now)
		if _, waiting := e.awaitingReload[p]; waiting {
			e.settleAwaitingLocked(p, eff, now)
		}
		e.learner.SetBaseline(p, eff.Version, e.blockedLocked(p, eff))
	}
	e.mutations++
}

func baselineAt(eff configfile.Effective, now time.Time) statefile.Baseline {
	return statefile.Baseline{
		Version:        eff.Version,
		UserAgent:      eff.UserAgent,
		PackageVersion: eff.PackageVersion,
		RuntimeVersion: eff.RuntimeVersion,
		Explicit:       eff.Explicit,
		ObservedAt:     now,
	}
}

// blockedLocked is the reason the learner withholds readiness for a
// provider: an unreadable block, or a pause.
func (e *Engine) blockedLocked(p fingerprint.Provider, eff configfile.Effective) string {
	if b := eff.Blocked(); b != "" {
		return b
	}
	if pause := e.state.Paused[p]; pause != nil {
		return pause.Reason
	}
	return ""
}

// settleAwaitingLocked resolves a written promotion that is waiting for CPA's
// reload against a fresh read. Confirmation is value-correlated: the
// on-disk tuple must equal the promoted tuple exactly. A read that started
// after the write was recorded and shows anything else means config.yaml was
// rewritten without the promotion (CPA discarding a key on reload, a panel
// save restoring an older value): the write did not take effect, so the
// provider is paused rather than rewritten every cooldown. A newer value or
// an unreadable block on disk ends the wait without a pause, since those
// have their own handling.
func (e *Engine) settleAwaitingLocked(p fingerprint.Provider, eff configfile.Effective, now time.Time) {
	lp := e.state.LastPromotion[p]
	switch {
	case lp == nil || lp.DryRun || !lp.AwaitingReload:
		delete(e.awaitingReload, p)
	case configfile.CarriesCandidate(eff, lp.Candidate):
		e.settlePromotionLocked(p, lp, func(pr *statefile.Promotion) { pr.ConfirmedAt = now })
	case eff.Blocked() != "" || eff.Version.Newer(lp.Candidate.Version):
		e.settlePromotionLocked(p, lp, func(*statefile.Promotion) {})
	default:
		cand := lp.Candidate
		e.settlePromotionLocked(p, lp, func(pr *statefile.Promotion) { pr.NotEffectiveAt = now })
		detail := fmt.Sprintf("config.yaml was rewritten after the %s %s write to %s and no longer carries it (CPA resolves the baseline to %s from %s); automatic promotion for %s is paused so the file is not rewritten every cooldown", p, cand.Version, lp.Target, eff.Version, eff.UserAgentSource, p)
		// A pause cancels the earlier force, but keeps its observation.
		delete(e.forcedQueue, p)
		e.state.Paused[p] = &statefile.Pause{At: now, Candidate: cand, Reason: DecisionPromotionNotEffective, Detail: detail}
		e.state.Counters.Decisions[DecisionPromotionNotEffective]++
		e.setErrorLocked(fmt.Errorf("%s: %s", DecisionPromotionNotEffective, detail))
		e.deferredLogs = append(e.deferredLogs, "auto-baseline: "+DecisionPromotionNotEffective+": "+detail+". Check the sources in status, then clear pending (POST /reset) to resume.")
	}
}

// settlePromotionLocked ends the wait for p's last promotion and applies
// outcome to it and to its history entry.
func (e *Engine) settlePromotionLocked(p fingerprint.Provider, lp *statefile.Promotion, outcome func(*statefile.Promotion)) {
	delete(e.awaitingReload, p)
	lp.AwaitingReload = false
	outcome(lp)
	for i := range e.state.History {
		h := &e.state.History[i]
		if h.Provider == p && h.At.Equal(lp.At) && h.AwaitingReload {
			h.AwaitingReload = false
			outcome(h)
		}
	}
	e.mutations++
}

// clearPausesLocked lifts every pause and re-derives the learner's block
// reasons. It reports whether anything was paused.
func (e *Engine) clearPausesLocked() bool {
	if len(e.state.Paused) == 0 {
		return false
	}
	for p := range e.state.Paused {
		delete(e.state.Paused, p)
		if eff, ok := e.effective[p]; ok {
			e.learner.SetBaseline(p, eff.Version, eff.Blocked())
		}
	}
	e.mutations++
	return true
}

// flushLogs emits messages deferred while mu was held. Every deferred message
// reports a new pause, so state is saved right away: a restart must not
// forget the pause and start rewriting again. Callers must not hold mu.
func (e *Engine) flushLogs() {
	e.mu.Lock()
	lines := e.deferredLogs
	e.deferredLogs = nil
	e.mu.Unlock()
	for _, line := range lines {
		e.log("warn", line)
	}
	if len(lines) > 0 {
		e.saveState(false)
	}
}

// Observe is the interceptor hot path.
func (e *Engine) Observe(headers map[string][]string) {
	e.mu.Lock()
	if !e.started || e.stopped {
		e.mu.Unlock()
		return
	}
	e.state.Counters.Requests++
	e.mutations++
	res := fingerprint.Classify(headers, e.cfg.Rules())
	if !res.OK {
		if res.Provider == "" {
			e.state.Counters.Ignored++
		} else {
			e.state.Counters.Rejected++
			e.state.Counters.RejectReasons[res.Reason]++
		}
		e.mu.Unlock()
		return
	}
	e.state.Counters.Accepted++
	d := e.recordObservationLocked(res.Candidate, res.SessionID)
	e.mu.Unlock()
	if d.Ready != nil {
		e.startPromotionWorker()
	}
}

// recordObservationLocked feeds the learner and counts the decision.
func (e *Engine) recordObservationLocked(c fingerprint.Candidate, sessionID string) learner.Decision {
	d := e.learner.Observe(c, sessionID, e.clk.Now())
	e.state.Counters.Decisions[d.Reason]++
	return d
}

// startPromotionWorker launches the background promotion worker unless one
// is already running, in which case it asks the running worker to rescan
// when it finishes so no ready candidate or queued forced promotion is lost.
// It reports whether a worker is now guaranteed to process pending work.
func (e *Engine) startPromotionWorker() bool {
	if faulted, _ := e.isFaulted(); faulted {
		return false
	}
	e.mu.Lock()
	if !e.started || e.stopped {
		e.mu.Unlock()
		return false
	}
	if e.promotionInFlight {
		e.rescan = true
		e.mu.Unlock()
		return true
	}
	e.promotionInFlight = true
	e.rescan = false
	e.workers.Add(1)
	e.mu.Unlock()
	e.runAsync(func() {
		defer e.workers.Done()
		ownsSlot := true
		defer func() {
			// Only an abnormal exit still owns the slot. On a normal exit a
			// successor may already be running.
			if ownsSlot {
				e.mu.Lock()
				defer e.mu.Unlock()
				e.promotionInFlight = false
			}
		}()
		defer e.recoverWorker("promotion worker")
		for ownsSlot {
			e.promotionPass()
			ownsSlot = e.workerShouldContinue()
		}
	})
	return true
}

func (e *Engine) workerShouldContinue() bool {
	faulted, _ := e.isFaulted()
	e.mu.Lock()
	defer e.mu.Unlock()
	// Only a new request warrants another pass. A blocked or failed force
	// stays queued until the next kick. Release the slot in the same critical
	// section so arrivals always either set rescan or launch a successor.
	again := e.rescan && !e.stopped && !faulted
	e.rescan = false
	e.promotionInFlight = again
	return again
}

// promotionPass replays queued forced promotions, then evaluates every
// provider's observed evidence. A forced entry stays queued until its
// attempt reaches a terminal outcome (promoteProvider dequeues it); an
// attempt aborted by the write barrier leaves it queued for the next pass.
func (e *Engine) promotionPass() {
	for _, p := range providers {
		e.promoteProvider(p, sourceManagement)
	}
	for _, p := range providers {
		e.promoteProvider(p, sourceObserved)
	}
}

// dequeueForcedLocked removes a forced entry once its attempt is terminal,
// but only if it is still the same candidate (a newer force may have
// replaced it meanwhile).
func (e *Engine) dequeueForcedLocked(c fingerprint.Candidate) {
	if q, ok := e.forcedQueue[c.Provider]; ok && q.Key() == c.Key() {
		delete(e.forcedQueue, c.Provider)
	}
}

// enqueueForcedLocked reports whether this candidate is queued. The highest
// version wins, with the first candidate retained on ties. A repeat of that
// same candidate is idempotent.
func (e *Engine) enqueueForcedLocked(c fingerprint.Candidate) bool {
	if q, ok := e.forcedQueue[c.Provider]; ok && !c.Version.Newer(q.Version) {
		return q.Key() == c.Key()
	}
	e.forcedQueue[c.Provider] = c
	return true
}

// kickPromotion re-evaluates quorum for every provider (after start,
// reconfigure, or a cooldown timer).
func (e *Engine) kickPromotion() {
	if e.promotionReady() {
		e.startPromotionWorker()
	}
}

func (e *Engine) promotionReady() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.forcedQueue) != 0 {
		return true
	}
	for _, p := range providers {
		if _, ok := e.learner.Ready(p); ok {
			return true
		}
	}
	return false
}

// Decision buckets for refusals decided against the fresh on-disk read.
const (
	DecisionPluginDisabledOnDisk = "plugin_disabled_on_disk"
	DecisionBaselineImplicit     = "baseline_implicit"
	// DecisionPromotionNotEffective is the loop guard: before a write, the
	// rendered file would not make CPA load the candidate (the provider
	// pauses until config.yaml changes); after a write, CPA's reload or
	// another writer dropped the promoted value (the provider pauses until
	// the operator resumes it).
	DecisionPromotionNotEffective = "promotion_not_effective"
)

// checkError carries a decision bucket for a refused pre-write check.
type checkError struct {
	reason string
	detail string
}

func (c *checkError) Error() string { return c.reason + ": " + c.detail }

var (
	errCancelled  = errors.New("provider paused or force superseded before the write")
	errNotNewer   = errors.New("candidate is not newer than the baseline currently on disk")
	errBelowFloor = errors.New("candidate is below the configured floor")
	errStopped    = errors.New("plugin stopped before the write")
	errGeneration = errors.New("configuration changed before the write; attempt abandoned")
)

// writeBlockedLocked reports why a write cannot happen right now, or "".
func (e *Engine) writeBlockedLocked() string {
	faulted, reason := e.isFaulted()
	switch {
	case e.stopped:
		return "plugin is stopped"
	case faulted:
		return "plugin is faulted: " + reason
	case !e.cfg.Enabled:
		return "plugin is disabled"
	}
	return e.locationBlockedLocked()
}

// locationBlockedLocked checks the deployment, config and backup locations
// shared by promotions and operator toggles.
func (e *Engine) locationBlockedLocked() string {
	switch {
	case e.modeUnsupported:
		return fmt.Sprintf("CPA runs in %s mode (%s) and config-path is not set; automatic writes are disabled", e.mode.Name, e.mode.Reason)
	case !e.configExists || !e.configWritable:
		return e.configError
	case !e.backupWritable:
		return e.backupError
	default:
		return ""
	}
}

// promotionPlan captures everything needed for I/O outside the engine lock.
type promotionPlan struct {
	generation, epoch uint64
	path, backupDir   string
	floor             fingerprint.Version
	requireExplicit   bool
	record            statefile.Promotion
}

func (e *Engine) planPromotion(provider fingerprint.Provider, source string) *promotionPlan {
	faulted, _ := e.isFaulted()
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.stopped || faulted || !e.cfg.Manages(provider) || e.state.Paused[provider] != nil {
		return nil
	}
	// Select the force under the same lock that checks pauses. A pending
	// entry may have been cancelled or replaced while the worker was busy.
	forced := source == sourceManagement
	var cand fingerprint.Candidate
	if forced {
		var queued bool
		cand, queued = e.forcedQueue[provider]
		if !queued {
			return nil
		}
	} else {
		ready, ok := e.learner.Ready(provider)
		if !ok {
			return nil
		}
		// A failed force must not get a second retry burst as an observed
		// candidate in the same pass.
		if queued, ok := e.forcedQueue[provider]; ok && queued.Key() == ready.Key() {
			return nil
		}
		cand = ready
	}
	now := e.clk.Now()
	if !forced {
		if last, ok := e.state.LastWriteAt[provider]; ok {
			until := last.Add(e.cfg.PromotionCooldown)
			if now.Before(until) {
				e.armRetryTimerLocked(now, until)
				return nil
			}
		}
	}
	dryRun := e.effectiveDryRunLocked()
	obs, sessions := e.evidenceLocked(provider, cand.Key())
	if !dryRun {
		if blocked := e.writeBlockedLocked(); blocked != "" {
			e.setErrorLocked(fmt.Errorf("cannot promote %s %s: %s", provider, cand.Version, blocked))
			return nil
		}
	}

	return &promotionPlan{
		generation:      e.configGen,
		epoch:           e.writeEpoch,
		path:            e.configPath,
		backupDir:       e.backupDir,
		floor:           e.cfg.MinVersion(provider),
		requireExplicit: e.cfg.RequireExplicitBaseline,
		record: statefile.Promotion{
			At:               now,
			Provider:         provider,
			Candidate:        cand,
			DryRun:           dryRun,
			Forced:           forced,
			Source:           source,
			Observations:     obs,
			DistinctSessions: sessions,
		},
	}
}

// promoteProvider writes one provider's ready candidate (or the forced
// candidate) into config.yaml, subject to cooldown, dry-run, and the
// on-disk re-check. It runs on the background worker only.
func (e *Engine) promoteProvider(provider fingerprint.Provider, source string) {
	plan := e.planPromotion(provider, source)
	if plan == nil {
		return
	}
	// The fresh pre-edit read may also discover a lost write for the other provider.
	defer e.flushLogs()
	record := plan.record
	cand := record.Candidate

	// check runs against the FRESH on-disk read inside the read-modify-write.
	check := func(snap configfile.Snapshot) error {
		if !e.promotionStillAllowed(plan, snap) {
			return errCancelled
		}
		eff := effectiveFor(snap, provider)
		if b := eff.Blocked(); b != "" {
			return &checkError{reason: b, detail: "the provider block in config.yaml cannot be compared against or edited; fix it before the plugin can promote"}
		}
		if !record.DryRun && (!snap.PluginsEnabled || !snap.InstanceEnabled) {
			return &checkError{reason: DecisionPluginDisabledOnDisk, detail: "plugins.enabled or plugins.configs.auto-baseline.enabled is not true in config.yaml; the host may have disabled the plugin without quiesce"}
		}
		if plan.requireExplicit && !eff.Explicit {
			return &checkError{reason: DecisionBaselineImplicit, detail: "require-explicit-baseline is set and config.yaml carries no explicit " + string(provider) + " baseline"}
		}
		if plan.floor.Newer(cand.Version) {
			return errBelowFloor
		}
		if !cand.Version.Newer(eff.Version) {
			return errNotNewer
		}
		return nil
	}

	if record.DryRun {
		// Preview runs the same read, check, render, and loop guard as a
		// live write, without touching the file.
		snap, err := e.preview(plan.path, cand, check)
		if err != nil {
			if isCheckFailure(err) {
				e.handleCheckFailure(provider, cand, snap, plan.epoch, err)
				return
			}
			e.recordFailure(fmt.Errorf("dry-run %s %s: %w", provider, cand.Version, err))
			return
		}
		record.From = effectiveFor(snap, provider).Version
		record.Target = effectiveFor(snap, provider).TargetPath
		if !e.recordPreview(record, snap, plan.epoch) {
			return
		}
		e.log("info", fmt.Sprintf("auto-baseline: dry-run would promote %s baseline %s -> %s (%s) at %s", provider, record.From, cand.Version, describe(cand), record.Target))
		e.saveState(false)
		return
	}

	var snap configfile.Snapshot
	var err error
	for attempt := 0; attempt < maxWriteAttempts; attempt++ {
		// Re-check the write barrier and the config generation immediately
		// before each destructive attempt: Stop or Reconfigure may have run
		// while an earlier attempt was in progress.
		if abort := e.preWriteAbort(plan.generation, provider, cand); abort != nil {
			if errors.Is(abort, errStopped) || errors.Is(abort, errGeneration) {
				// Not terminal: a forced entry stays queued for replay.
				e.mu.Lock()
				e.rescan = true
				e.mu.Unlock()
				e.log("info", fmt.Sprintf("auto-baseline: %s %s: %s", provider, cand.Version, sanitize.Error(abort)))
				return
			}
			e.recordFailure(abort)
			return
		}
		snap, err = e.apply(plan.path, plan.backupDir, cand, check)
		if !errors.Is(err, configfile.ErrChanged) {
			break
		}
	}
	if err != nil {
		if isCheckFailure(err) {
			e.handleCheckFailure(provider, cand, snap, plan.epoch, err)
			return
		}
		e.recordFailure(fmt.Errorf("promote %s %s: %w", provider, cand.Version, err))
		return
	}
	before := effectiveFor(snap, provider)
	record.From = before.Version
	record.Target = before.TargetPath
	record.AwaitingReload = true
	// Slow backups and retries do not consume the post-write cooldown.
	record.At = e.clk.Now()

	e.recordSuccessfulWrite(record, before.Target)
	e.log("info", fmt.Sprintf("auto-baseline: promoted %s baseline %s -> %s (%s) at %s; CPA will hot-reload config.yaml", provider, record.From, cand.Version, describe(cand), record.Target))
	e.saveState(false)
}

func (e *Engine) recordPreview(record statefile.Promotion, snap configfile.Snapshot, epoch uint64) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.applySnapshotLocked(snap, epoch)
	e.dequeueForcedLocked(record.Candidate)
	already := e.state.LastPromotion[record.Provider]
	if already != nil && already.DryRun && already.Candidate.Key() == record.Candidate.Key() && already.Target == record.Target {
		return false
	}
	e.state.RecordPromotion(record)
	e.mutations++
	return true
}

// A second promotion may beat CPA's reload. Its fresh pre-edit read must
// settle the first one before replacing LastPromotion, including a pause if
// the first write disappeared.
func (e *Engine) promotionStillAllowed(plan *promotionPlan, snap configfile.Snapshot) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	provider := plan.record.Provider
	if _, waiting := e.awaitingReload[provider]; waiting {
		e.applySnapshotLocked(snap, plan.epoch)
	}
	if e.state.Paused[provider] != nil {
		return false
	}
	// A pause may have cancelled this force and been cleared by Reset
	// between planning and the fresh read. Only the current queue can authorize it.
	if plan.record.Forced {
		queued, ok := e.forcedQueue[provider]
		return ok && queued.Key() == plan.record.Candidate.Key()
	}
	return true
}

// isCheckFailure reports whether a promotion attempt was refused by the state
// of config.yaml (as opposed to an I/O or shape error), including the
// pre-write loop guard.
func isCheckFailure(err error) bool {
	var ce *checkError
	return errors.Is(err, errCancelled) || errors.Is(err, errNotNewer) || errors.Is(err, errBelowFloor) || errors.As(err, &ce) || errors.Is(err, configfile.ErrNotEffective)
}

// preWriteAbort is the last check before a destructive apply. It runs under
// the lock so nothing can slip in between the check and the decision.
func (e *Engine) preWriteAbort(gen uint64, provider fingerprint.Provider, cand fingerprint.Candidate) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.stopped {
		return errStopped
	}
	if gen != e.configGen {
		return errGeneration
	}
	if pause := e.state.Paused[provider]; pause != nil {
		return fmt.Errorf("cannot promote %s %s: %s", provider, cand.Version, pause.Reason)
	}
	if blocked := e.writeBlockedLocked(); blocked != "" {
		return fmt.Errorf("cannot promote %s %s: %s", provider, cand.Version, blocked)
	}
	return nil
}

// recordSuccessfulWrite installs the promotion, the awaiting-reload marker,
// and the new effective baseline in ONE critical section, so a reload that
// lands during marker installation cannot observe a half-installed state.
// The section uses defer Unlock so a panic (see postWriteHook) releases mu.
func (e *Engine) recordSuccessfulWrite(record statefile.Promotion, target configfile.Layout) {
	e.mu.Lock()
	defer e.mu.Unlock()
	provider, cand, now := record.Provider, record.Candidate, record.At
	e.state.RecordPromotion(record)
	e.state.LastError = ""
	e.state.LastErrorAt = time.Time{}
	e.writeEpoch++
	e.awaitingReload[provider] = now
	e.dequeueForcedLocked(cand)
	// The loop guard verified that the written block supplies every value.
	written := configfile.Source(target)
	eff := configfile.Effective{
		Provider:        provider,
		Version:         cand.Version,
		UserAgent:       cand.UserAgent,
		PackageVersion:  cand.PackageVersion,
		RuntimeVersion:  cand.RuntimeVersion,
		Explicit:        true,
		UserAgentSource: written,
		Target:          target,
		TargetPath:      record.Target,
	}
	if provider == fingerprint.ProviderClaude {
		eff.PackageVersionSource, eff.RuntimeVersionSource = written, written
	}
	e.effective[provider] = eff
	e.learner.SetBaseline(provider, cand.Version, e.blockedLocked(provider, eff))
	e.state.Baselines[provider] = baselineAt(eff, now)
	e.mutations++
	if e.postWriteHook != nil {
		e.postWriteHook()
	}
}

// handleCheckFailure keeps evidence for temporary file-state refusals and
// pauses. A stale or below-floor candidate is forgotten.
func (e *Engine) handleCheckFailure(provider fingerprint.Provider, cand fingerprint.Candidate, snap configfile.Snapshot, readEpoch uint64, err error) {
	if !errors.Is(err, errCancelled) {
		e.recordCheckFailure(provider, cand, snap, readEpoch, err)
	}
	e.log("info", fmt.Sprintf("auto-baseline: skipped %s candidate %s: %s", provider, cand.Version, sanitize.Error(err)))
}

func (e *Engine) recordCheckFailure(provider fingerprint.Provider, cand fingerprint.Candidate, snap configfile.Snapshot, readEpoch uint64, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if snap.Path != "" {
		e.applySnapshotLocked(snap, readEpoch)
	}
	e.dequeueForcedLocked(cand)
	var ce *checkError
	switch {
	case errors.As(err, &ce):
		// A refusal decided by file state (blocked block, plugin disabled on
		// disk, implicit baseline): keep the evidence so the candidate is
		// re-evaluated once the file changes; surface the reason.
		e.state.Counters.Decisions[ce.reason]++
		e.setErrorLocked(fmt.Errorf("cannot promote %s %s: %w", provider, cand.Version, err))
	case errors.Is(err, configfile.ErrNotEffective):
		// Nothing was written. Keep the evidence but pause the provider
		// until config.yaml changes, so every further observation does not
		// re-render and re-refuse the same file.
		e.state.Counters.Decisions[DecisionPromotionNotEffective]++
		e.setErrorLocked(fmt.Errorf("cannot promote %s %s: %w", provider, cand.Version, err))
		if snap.SHA256 != "" {
			delete(e.forcedQueue, provider)
			e.state.Paused[provider] = &statefile.Pause{
				At:           e.clk.Now(),
				Candidate:    cand,
				Reason:       DecisionPromotionNotEffective,
				Detail:       "the rendered config.yaml would not make CPA load the promoted baseline; nothing was written and promotion resumes when the file changes",
				ConfigSHA256: snap.SHA256,
			}
			if eff, ok := e.effective[provider]; ok {
				e.learner.SetBaseline(provider, eff.Version, e.blockedLocked(provider, eff))
			}
		}
	default:
		e.learner.Forget(provider, cand.Key())
	}
}

func (e *Engine) recordFailure(err error) {
	func() {
		e.mu.Lock()
		defer e.mu.Unlock()
		e.setErrorLocked(err)
	}()
	e.log("warn", "auto-baseline: "+sanitize.Error(err))
	e.saveState(false)
}

func (e *Engine) setErrorLocked(err error) {
	e.state.LastError = sanitize.Error(err)
	e.state.LastErrorAt = e.clk.Now()
	e.mutations++
}

func effectiveFor(snap configfile.Snapshot, provider fingerprint.Provider) configfile.Effective {
	if provider == fingerprint.ProviderCodex {
		return snap.Codex
	}
	return snap.Claude
}

func describe(c fingerprint.Candidate) string {
	if c.Provider == fingerprint.ProviderClaude {
		return fmt.Sprintf("user-agent %q package-version %s runtime-version %s", c.UserAgent, c.PackageVersion, c.RuntimeVersion)
	}
	return fmt.Sprintf("user-agent %q", c.UserAgent)
}

func (e *Engine) evidenceLocked(provider fingerprint.Provider, key string) (int, int) {
	for _, ev := range e.learner.Summarize(provider) {
		if ev.Candidate.Key() == key {
			return ev.Observations, ev.DistinctSessions
		}
	}
	return 0, 0
}

// The callback scans both providers, so one timer at the earlier deadline
// is enough. That scan will rearm it for any remaining cooldown.
func (e *Engine) armRetryTimerLocked(now, until time.Time) {
	if e.retryTimer != nil && !until.Before(e.retryAt) {
		return
	}
	e.armTimerLocked(&e.retryTimer, until.Sub(now), "cooldown timer", e.kickPromotion)
	e.retryAt = until
}

func (e *Engine) armSaveTimerLocked() {
	e.armTimerLocked(&e.saveTimer, stateSaveInterval, "save timer", func() {
		e.saveState(false)
		e.mu.Lock()
		defer e.mu.Unlock()
		if !e.stopped {
			e.armSaveTimerLocked()
		}
	})
}

// saveState persists state when dirty (or always when force is set). Saves
// are single-flight: the state is deep-copied under the lock and serialized
// outside it, one save at a time, and a generation is only committed when it
// is at least as new as the last committed one.
func (e *Engine) saveState(force bool) {
	e.saveMu.Lock()
	defer e.saveMu.Unlock()

	dir, st, gen, now := e.snapshotForSave(force)
	if st == nil {
		return
	}
	err := e.save(dir, st, now)
	e.finishSave(dir, gen, now, err)
	if err != nil {
		e.log("warn", "auto-baseline: failed to save state: "+sanitize.Error(err))
	}
}

// A save waiting for admission can span a state-dir migration. Capture its
// destination together with the state, never before acquiring saveMu.
func (e *Engine) snapshotForSave(force bool) (string, *statefile.State, uint64, time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.syncFaultLocked(false)
	if !e.started || e.restoring || (e.mutations == e.savedGen && !force) {
		return "", nil, 0, time.Time{}
	}
	st := e.state.Clone()
	st.Pending = e.learner.Export()
	return e.cfg.StateDir, st, e.mutations, e.clk.Now()
}

func (e *Engine) finishSave(dir string, gen uint64, now time.Time, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.cfg.StateDir != dir || e.restoring {
		return
	}
	e.stateError = sanitize.Error(err)
	if err == nil && gen >= e.savedGen {
		e.savedGen = gen
		e.stateSaveAt = now
	}
}

// effectiveDryRunLocked is the dry-run flag the promotion path obeys. A
// pending switch TO dry-run takes effect immediately (the operator asked for
// writes to stop; CPA's reload only catches the runtime config up), while a
// pending switch to live writes waits for plugin.reconfigure, so nothing can
// be written under a config CPA has not yet applied.
func (e *Engine) effectiveDryRunLocked() bool {
	return e.cfg.DryRun || (e.dryRunPending && e.dryRunTarget)
}

// DryRunOutcome is the result of SetDryRun.
type DryRunOutcome struct {
	// Status is the HTTP status the management route should answer with.
	Status int    `json:"-"`
	Result string `json:"status"`
	Detail string `json:"detail"`
	// DryRun is the value now on disk (after a successful write) or the
	// current runtime value otherwise.
	DryRun bool `json:"dry_run"`
	// AwaitingReload is true after a successful write until CPA's reload
	// delivers the new value through plugin.reconfigure.
	AwaitingReload bool `json:"awaiting_reload"`
}

// SetDryRun edits plugins.configs.auto-baseline.dry-run in CPA's config.yaml
// through the same read-modify-write discipline as a promotion (shape
// refusals, backup, re-hash, in-place write + verify, deployment-mode and
// writability guards). It refuses with 409 while a promotion write is in
// flight and with 503 when writes are disabled. The runtime flag itself only
// flips when CPA hot-reloads and reconfigures the plugin; until then status
// reports the toggle as awaiting reload.
func (e *Engine) SetDryRun(enabled bool) (out DryRunOutcome) {
	path, backupDir, current, early := e.beginDryRunToggle(enabled)
	if early != nil {
		return *early
	}
	// Registered first so it runs last, after every unlock below.
	defer e.flushLogs()
	defer e.workers.Done()
	defer func() {
		// Release the slot and honour any work that arrived while it was
		// held: observations that reached quorum set rescan, and forces were
		// queued. A real worker must process them.
		e.mu.Lock()
		e.promotionInFlight = false
		pending := e.rescan
		e.rescan = false
		e.mu.Unlock()
		if pending {
			e.startPromotionWorker()
		}
	}()
	defer func() {
		if cause := recover(); cause != nil {
			out = DryRunOutcome{Status: 500, Result: "error", Detail: e.recordPanic("dry-run toggle", cause), DryRun: current}
		}
	}()

	snap, changed, err := e.applyDryRun(path, backupDir, enabled, func(snap configfile.Snapshot) error {
		if !snap.InstancePresent {
			// Reported as the more actionable problem: nothing to toggle.
			return configfile.ErrPluginSubtreeMissing
		}
		if !snap.PluginsEnabled || !snap.InstanceEnabled {
			return &checkError{reason: DecisionPluginDisabledOnDisk, detail: "plugins.enabled or plugins.configs.auto-baseline.enabled is not true in config.yaml"}
		}
		return nil
	})
	if err != nil {
		e.recordDryRunFailure(snap, enabled, err)
		e.log("warn", fmt.Sprintf("auto-baseline: dry-run toggle failed: %s", sanitize.Error(err)))
		status := 500
		if errors.Is(err, configfile.ErrPluginSubtreeMissing) || errors.Is(err, configfile.ErrUnsupportedShape) || errors.Is(err, configfile.ErrDuplicateKey) || errors.Is(err, configfile.ErrMultiDocument) || errors.Is(err, configfile.ErrCycle) || errors.Is(err, configfile.ErrNotEffective) {
			status = 422
		}
		var ce *checkError
		if errors.As(err, &ce) {
			status = 409
		}
		return DryRunOutcome{Status: status, Result: "error", Detail: sanitize.Error(err), DryRun: current}
	}
	if !changed {
		// The file already carried the target: CPA will not reload, so do
		// not arm a marker that could never be confirmed (and do not reset
		// the warning clock of one that is already pending).
		e.mu.Lock()
		defer e.mu.Unlock()
		// The toggle holds the promotion slot, so no write can be recorded
		// while it runs and the current epoch predates its read.
		e.applySnapshotLocked(snap, e.writeEpoch)
		return DryRunOutcome{Status: 200, Result: "unchanged", Detail: fmt.Sprintf("config.yaml already carries dry-run: %t", enabled), DryRun: e.effectiveDryRunLocked(), AwaitingReload: e.dryRunPending}
	}
	now := e.clk.Now()
	e.mu.Lock()
	e.dryRunPending = true
	e.dryRunTarget = enabled
	e.dryRunWrittenAt = now
	e.state.LastError = ""
	e.state.LastErrorAt = time.Time{}
	e.mutations++
	e.mu.Unlock()
	e.log("info", fmt.Sprintf("auto-baseline: dry-run set to %t in config.yaml by operator; CPA will hot-reload", enabled))
	e.saveState(false)
	detail := fmt.Sprintf("config.yaml updated; dry-run becomes %t when CPA reloads", enabled)
	if enabled {
		detail = "config.yaml updated; writes are suspended now and CPA will reload the flag"
	}
	return DryRunOutcome{Status: 200, Result: "ok", Detail: detail, DryRun: enabled, AwaitingReload: true}
}

// beginDryRunToggle validates the request and, when it may proceed, takes
// the promotion-worker slot and a WaitGroup admission. Every exit path runs
// under a deferred unlock.
func (e *Engine) beginDryRunToggle(enabled bool) (path, backupDir string, current bool, early *DryRunOutcome) {
	faulted, reason := e.isFaulted()
	e.mu.Lock()
	defer e.mu.Unlock()
	current = e.cfg.DryRun
	if !e.started || e.stopped {
		return "", "", current, &DryRunOutcome{Status: 503, Result: "unavailable", Detail: "plugin is disabled or stopped", DryRun: current}
	}
	if e.promotionInFlight {
		return "", "", current, &DryRunOutcome{Status: 409, Result: "busy", Detail: "a promotion write is in flight; retry in a moment", DryRun: current}
	}
	if e.cfg.DryRun == enabled && !e.dryRunPending {
		return "", "", current, &DryRunOutcome{Status: 200, Result: "unchanged", Detail: fmt.Sprintf("dry-run is already %t", enabled), DryRun: enabled}
	}
	blocked := e.locationBlockedLocked()
	if faulted {
		blocked = "plugin is faulted: " + reason
	}
	if blocked != "" {
		return "", "", current, &DryRunOutcome{Status: 503, Result: "unavailable", Detail: blocked, DryRun: current}
	}
	// Hold the worker slot so no promotion can start mid-edit.
	e.promotionInFlight = true
	e.workers.Add(1)
	return e.configPath, e.backupDir, current, nil
}

// recordDryRunFailure records a failed toggle under the lock with a deferred
// unlock so a panic inside cannot leave mu held.
func (e *Engine) recordDryRunFailure(snap configfile.Snapshot, enabled bool, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if snap.Path != "" {
		// See SetDryRun: the promotion slot is held for the whole toggle.
		e.applySnapshotLocked(snap, e.writeEpoch)
	}
	e.setErrorLocked(fmt.Errorf("set dry-run=%t: %w", enabled, err))
}

// Reset discards pending candidates and resumes paused providers (baselines
// and history are kept).
func (e *Engine) Reset() {
	e.mu.Lock()
	e.learner.Reset()
	resumed := e.clearPausesLocked()
	e.mutations++
	e.mu.Unlock()
	e.saveState(false)
	if resumed {
		e.log("info", "auto-baseline: pending candidates cleared and paused promotions resumed by operator")
		return
	}
	e.log("info", "auto-baseline: pending candidates cleared by operator")
}

// Report is a management-supplied fingerprint (host reporting).
type Report struct {
	Provider       string `json:"provider"`
	UserAgent      string `json:"user_agent"`
	PackageVersion string `json:"package_version"`
	RuntimeVersion string `json:"runtime_version"`
	OS             string `json:"os"`
	Arch           string `json:"arch"`
	SessionID      string `json:"session_id"`
	Force          bool   `json:"force"`
}

// ReportOutcome is the result of ReportObservation.
type ReportOutcome struct {
	Accepted  bool                  `json:"accepted"`
	Reason    string                `json:"reason"`
	Decision  string                `json:"decision,omitempty"`
	Candidate fingerprint.Candidate `json:"candidate,omitempty"`
	// Queued is set when a forced promotion was accepted into the bounded
	// per-provider queue (one entry each; a newer force replaces an older
	// queued one). It is executed by the promotion worker.
	Queued bool `json:"queued,omitempty"`
}

// ReportObservation treats a management-supplied fingerprint exactly like an
// observed request: it is rebuilt into headers, run through the same
// classifier, and counted toward quorum. With Force it is queued for
// immediate promotion after validation (still never below the on-disk
// baseline or the floor, never when the plugin is disabled, and never
// written in dry-run).
func (e *Engine) ReportObservation(r Report) ReportOutcome {
	headers := map[string][]string{
		fingerprint.HeaderUserAgent: {strings.TrimSpace(r.UserAgent)},
	}
	switch fingerprint.Provider(strings.ToLower(strings.TrimSpace(r.Provider))) {
	case fingerprint.ProviderClaude:
		headers[fingerprint.HeaderXApp] = []string{"cli"}
		headers[fingerprint.HeaderAnthropicVersion] = []string{fingerprint.RequiredAnthropicVersion}
		headers[fingerprint.HeaderAnthropicBeta] = []string{fingerprint.ClaudeCodeBeta}
		headers[fingerprint.HeaderStainlessLang] = []string{"js"}
		headers[fingerprint.HeaderStainlessRuntime] = []string{"node"}
		headers[fingerprint.HeaderStainlessPackageVersion] = []string{strings.TrimSpace(r.PackageVersion)}
		headers[fingerprint.HeaderStainlessRuntimeVersion] = []string{strings.TrimSpace(r.RuntimeVersion)}
		headers[fingerprint.HeaderStainlessOS] = []string{strings.TrimSpace(r.OS)}
		headers[fingerprint.HeaderStainlessArch] = []string{strings.TrimSpace(r.Arch)}
		if s := strings.TrimSpace(r.SessionID); s != "" {
			headers[fingerprint.HeaderClaudeSessionID] = []string{s}
		}
	case fingerprint.ProviderCodex:
		headers[fingerprint.HeaderOriginator] = []string{"management"}
		if s := strings.TrimSpace(r.SessionID); s != "" {
			headers[fingerprint.HeaderCodexSessionID] = []string{s}
		}
	default:
		return ReportOutcome{Reason: "provider must be \"claude\" or \"codex\""}
	}

	e.mu.Lock()
	if !e.started || e.stopped {
		e.mu.Unlock()
		return ReportOutcome{Reason: "plugin is disabled or stopped"}
	}
	res := fingerprint.Classify(headers, e.cfg.Rules())
	if !res.OK {
		e.state.Counters.Rejected++
		e.state.Counters.RejectReasons[res.Reason]++
		e.mutations++
		e.mu.Unlock()
		return ReportOutcome{Reason: res.Reason}
	}
	if !e.cfg.Manages(res.Candidate.Provider) {
		e.mu.Unlock()
		return ReportOutcome{Reason: learner.DecisionProviderUnmanaged, Candidate: res.Candidate}
	}
	e.state.Counters.Accepted++
	e.mutations++
	d := e.recordObservationLocked(res.Candidate, res.SessionID)
	out := ReportOutcome{Accepted: true, Reason: "observation recorded", Decision: d.Reason, Candidate: res.Candidate}
	if r.Force {
		switch d.Reason {
		case learner.DecisionTracked, learner.DecisionQuorum:
			out.Queued = e.enqueueForcedLocked(res.Candidate)
			if out.Queued {
				out.Reason = "forced promotion queued"
			} else {
				out.Reason = "force ignored: another candidate with the same or a higher version is queued"
			}
		default:
			e.mu.Unlock()
			out.Reason = "force ignored: " + d.Reason
			return out
		}
	}
	e.mu.Unlock()
	if r.Force || d.Ready != nil {
		e.startPromotionWorker()
	}
	return out
}
