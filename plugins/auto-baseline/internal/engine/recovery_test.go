package engine

import (
	"errors"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/auto-baseline/internal/config"
	"github.com/NoorChasib/cpa-plugins/plugins/auto-baseline/internal/configfile"
	"github.com/NoorChasib/cpa-plugins/plugins/auto-baseline/internal/fingerprint"
	"github.com/NoorChasib/cpa-plugins/plugins/auto-baseline/internal/learner"
	"github.com/NoorChasib/cpa-plugins/plugins/auto-baseline/internal/statefile"
)

func TestLargeClientVersionsDoNotInvalidateSavedState(t *testing.T) {
	h := newHarness(t)
	h.eng.Start()
	h.observeClaude("a", "b", "c")
	h.eng.Observe(claudeHeadersVersion("a", "2.1.1000000", "0.112.1"))
	h.eng.Observe(codexHeaders("codex-tui/0.1000000.0", "b"))
	h.eng.Stop()
	st, err := statefile.Load(h.cfg.StateDir)
	if err != nil || len(st.Pending) != 2 || len(st.History) != 1 || st.Counters.Accepted != 5 {
		t.Fatalf("load after large versions: %+v, %v", st, err)
	}
	h.eng = h.newEngine(h.cfg)
	h.eng.Start()
	defer h.eng.Stop()
	if c, x := h.claude().Pending, h.codex().Pending; len(c) != 1 || c[0].Candidate.Version.Patch != 1000000 || len(x) != 1 || x[0].Candidate.Version.Minor != 1000000 {
		t.Fatalf("evidence after restart: Claude=%+v Codex=%+v", c, x)
	}
}

func TestStartupPausePersistsPendingBeforeFirstSave(t *testing.T) {
	h := newHarness(t)
	h.eng.Start()
	h.observeClaude("a", "b", "c")
	for _, s := range []string{"u", "v"} {
		h.eng.Observe(codexHeaders(codexUA, s))
	}
	h.eng.Stop()
	h.writeConfig(baseConfig) // the previous Claude write was lost
	check := func(stage string) {
		t.Helper()
		if pending := h.codex().Pending; h.claude().Paused == nil || len(pending) != 1 || pending[0].Observations != 2 {
			t.Errorf("%s in memory: paused=%v pending=%+v", stage, h.claude().Paused, pending)
		}
		st, err := statefile.Load(h.cfg.StateDir)
		if err != nil || st.Paused[fingerprint.ProviderClaude] == nil || len(st.Pending) != 1 || len(st.Pending[0].Records) != 2 {
			t.Errorf("%s on disk: pending=%+v paused=%+v err=%v", stage, st.Pending, st.Paused, err)
		}
	}
	h.eng = h.newEngine(h.cfg)
	h.eng.Start()
	check("first save")
	h.clk.Advance(stateSaveInterval)
	check("periodic")
	h.eng.drain() // simulate process loss before Stop's final flush
	h.eng = h.newEngine(h.cfg)
	h.eng.Start()
	defer h.eng.Stop()
	check("restart")
}

func TestStateDirChangeUsesDestinationBaselineBeforeSavingPause(t *testing.T) {
	source := newHarness(t)
	source.writeConfig(baseConfig + "claude-header-defaults:\n  user-agent: \"claude-cli/2.1.360 (external, cli)\"\n")
	source.eng.Start()
	source.eng.Observe(claudeHeadersVersion("live", "2.1.370", "0.113.0"))
	dest := newHarness(t)
	original := baseConfig + "claude-header-defaults:\n  user-agent: \"claude-cli/2.1.290 (external, cli)\"\n"
	dest.writeConfig(original)
	dest.eng.Start()
	dest.observeClaude("x", "y")
	dest.eng.ReportObservation(Report{Provider: "codex", UserAgent: codexUA, Force: true})
	dest.eng.Stop()
	dest.writeConfig(original)
	source.eng.Reconfigure(dest.cfg)
	defer source.eng.Stop()
	if pending := source.claude().Pending; len(pending) != 2 || pending[0].Observations != 1 || pending[1].Observations != 2 {
		t.Errorf("lost live or destination records: %+v", pending)
	}
	st, err := statefile.Load(dest.cfg.StateDir)
	if err != nil || st.Paused[fingerprint.ProviderCodex] == nil || len(st.Pending) != 2 {
		t.Errorf("destination save: pending=%+v paused=%+v err=%v", st.Pending, st.Paused, err)
	}
	old, err := statefile.Load(source.cfg.StateDir)
	if err != nil || len(old.Pending) != 1 || old.Pending[0].Candidate.Version.Patch != 370 {
		t.Errorf("old directory: %+v %v", old.Pending, err)
	}
}

func TestSaveSerializesAdvancingGenerations(t *testing.T) {
	h := newHarness(t)
	h.eng.Start()
	h.observeClaude("old")
	entered, release := make(chan struct{}), make(chan struct{})
	h.eng.save = func(dir string, st *statefile.State, at time.Time) error {
		if st.Counters.Requests == 1 {
			close(entered)
			<-release
		}
		return statefile.Save(dir, st, at)
	}
	startSave := func() <-chan struct{} {
		started, done := make(chan struct{}), make(chan struct{})
		go func() { close(started); h.eng.saveState(false); close(done) }()
		<-started
		return done
	}
	first := startSave()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("older snapshot not captured")
	}
	h.observeClaude("new")
	second := startSave()
	// The older save must still own admission during its disk write.
	if h.eng.saveMu.TryLock() {
		h.eng.saveMu.Unlock()
		t.Error("save admission released before older write completed")
	}
	select {
	case <-second:
		t.Error("newer save returned before older write completed")
	default:
	}
	close(release)
	for _, done := range []<-chan struct{}{first, second} {
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("save did not finish")
		}
	}
	st, err := statefile.Load(h.cfg.StateDir)
	if err != nil || st.Counters.Requests != 2 || st.Counters.Accepted != 2 || len(st.Pending) != 1 || len(st.Pending[0].Records) != 2 {
		t.Fatalf("newer generation not persisted: %+v, %v", st, err)
	}
	r := st.Pending[0].Records
	if r[0].SessionID != "old" || r[1].SessionID != "new" || h.eng.savedGen != h.eng.mutations {
		t.Errorf("committed records=%+v gen=%d want=%d", r, h.eng.savedGen, h.eng.mutations)
	}
	h.eng.Stop()
}

func TestStatusCountersAreDetached(t *testing.T) {
	h := newHarness(t)
	h.eng.Start()
	defer h.eng.Stop()
	h.observeClaude("one")
	headers := claudeHeaders("two")
	delete(headers, fingerprint.HeaderXApp)
	h.eng.Observe(headers)
	s := h.status()
	clear(s.Counters.RejectReasons)
	clear(s.Counters.Decisions)
	next := h.status()
	if next.Counters.RejectReasons[fingerprint.ReasonMissingXApp] != 1 || next.Counters.Decisions[learner.DecisionTracked] != 1 {
		t.Fatalf("status changed engine counters: %+v", next.Counters)
	}
	if effectiveSources(configfile.Effective{}) != nil || len(h.codex().Effective.Sources) != 1 || len(h.claude().Effective.Sources) != 3 {
		t.Fatal("incorrect effective sources")
	}
}

func TestDirectStartDiscoversConfigBeforeGuardChecks(t *testing.T) {
	// Runtime never starts a disabled instance. A direct Start still
	// discovers the file and leaves promotion enablement to the write gate.
	h := newHarness(t, withConfig(func(c *config.Config) { c.Enabled = false }))
	h.eng.Start()
	defer h.eng.Stop()
	if got := h.status().Config; got.Path != h.config || !got.Exists {
		t.Fatalf("config discovery on direct Start: %+v", got)
	}
	if blocked := h.eng.writeBlocked(); blocked != "plugin is disabled" {
		t.Errorf("promotion gate = %q", blocked)
	}
}

func TestMigrationPauseCancelsParkedForce(t *testing.T) {
	h := newHarness(t, withApply(func(string, string, fingerprint.Candidate, func(configfile.Snapshot) error) (configfile.Snapshot, error) {
		return configfile.Snapshot{}, errors.New("temporary failure")
	}))
	h.eng.Start()
	defer h.eng.Stop()
	force := h.eng.ReportObservation(Report{Provider: "codex", UserAgent: codexUA, Force: true})
	if !force.Queued || len(h.eng.forcedQueue) != 1 {
		t.Fatal("expected parked force")
	}
	next := h.cfg
	next.StateDir = t.TempDir()
	st := statefile.New()
	st.Paused[fingerprint.ProviderCodex] = &statefile.Pause{Candidate: force.Candidate, Reason: DecisionPromotionNotEffective, At: t0}
	if err := statefile.Save(next.StateDir, st, t0); err != nil {
		t.Fatal(err)
	}
	h.eng.apply = configfile.Apply
	h.eng.Reconfigure(next)
	if c := h.codex(); c.Paused == nil || len(c.Pending) != 1 || len(h.eng.forcedQueue) != 0 {
		t.Errorf("restored pause retained force or lost evidence: %+v", c)
	}
	h.eng.Reset()
	h.eng.Reconfigure(next)
	if h.readConfig() != baseConfig {
		t.Error("parked force replayed after clearing paused evidence")
	}
}

func TestSharedToggleIsAnOperatorRefusal(t *testing.T) {
	h := newHarness(t, withConfig(func(c *config.Config) { c.DryRun = true }))
	input := baseConfig + "      dry-run: &choice true\n      manage-codex: *choice\n"
	h.writeConfig(input)
	h.eng.Start()
	defer h.eng.Stop()
	out := h.eng.SetDryRun(false)
	if out.Status != 422 || out.AwaitingReload || !out.DryRun || h.readConfig() != input {
		t.Fatalf("unexpected shared-toggle outcome: %+v", out)
	}
}

func TestSaveSnapshotAndCompletionBelongToOneDirectory(t *testing.T) {
	h := newHarness(t)
	h.eng.Start()
	defer h.eng.Stop()
	h.observeClaude("old")
	dir, st, gen, at := h.eng.snapshotForSave(true)
	if dir != h.cfg.StateDir || len(st.Pending) != 1 || st.Pending[0].Records[0].SessionID != "old" {
		t.Fatalf("snapshot for %q: %+v", dir, st)
	}
	moved := h.cfg
	moved.StateDir = t.TempDir()
	h.eng.Reconfigure(moved)
	h.eng.finishSave(dir, gen, at, errors.New("old directory failed"))
	if state := h.status().State; state.Dir != moved.StateDir || state.Error != "" {
		t.Fatalf("stale save completion reached new state: %+v", state)
	}
}
