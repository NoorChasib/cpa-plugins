package engine

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/auto-baseline/internal/clock"
	"github.com/NoorChasib/cpa-plugins/plugins/auto-baseline/internal/config"
	"github.com/NoorChasib/cpa-plugins/plugins/auto-baseline/internal/configfile"
	"github.com/NoorChasib/cpa-plugins/plugins/auto-baseline/internal/fingerprint"
	"github.com/NoorChasib/cpa-plugins/plugins/auto-baseline/internal/statefile"
)

func TestFailedForceYieldsUntilNextKick(t *testing.T) {
	for _, tc := range []struct {
		name    string
		failure error
		limit   int
		preview bool
	}{
		{"conflict", configfile.ErrChanged, maxWriteAttempts, false},
		{"write", errors.New("write failed"), 1, false},
		{"preview", errors.New("read failed"), 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			apply := func(path, backup string, c fingerprint.Candidate, check func(configfile.Snapshot) error) (configfile.Snapshot, error) {
				calls++
				// Bound the injected failure even if the worker retries in a loop.
				if calls <= tc.limit {
					return configfile.Snapshot{}, tc.failure
				}
				if tc.preview {
					return configfile.Preview(path, c, check)
				}
				return configfile.Apply(path, backup, c, check)
			}
			h := newHarness(t, withConfig(func(cfg *config.Config) {
				cfg.DryRun = tc.preview
				if errors.Is(tc.failure, configfile.ErrChanged) {
					// Even a force that reaches ordinary quorum only gets one burst.
					cfg.MinObservations, cfg.MinDistinctSessions = 1, 1
				}
			}), withApply(apply))
			h.eng.preview = func(path string, c fingerprint.Candidate, check func(configfile.Snapshot) error) (configfile.Snapshot, error) {
				return apply(path, "", c, check)
			}
			h.eng.Start()
			defer h.eng.Stop()
			out := h.eng.ReportObservation(Report{Provider: "codex", UserAgent: codexUA, Force: true})
			if !out.Queued || calls != tc.limit || h.eng.promotionInFlight || h.codex().LastPromotion != nil || h.status().LastError == "" {
				t.Fatalf("failed force did not yield: outcome=%+v calls=%d busy=%t", out, calls, h.eng.promotionInFlight)
			}
			h.eng.Reconfigure(h.cfg)
			if lp := h.codex().LastPromotion; lp == nil || !lp.Forced || lp.DryRun != tc.preview || calls != tc.limit+1 {
				t.Fatalf("force not replayed on reconfigure: %+v calls=%d", lp, calls)
			}
		})
	}
}

func TestWorkerReleasesSlotWithFinalDecision(t *testing.T) {
	h := newHarness(t)
	h.eng.Start()
	defer h.eng.Stop()
	// Simulate the final decision of a running worker. A single force after
	// this point must be able to launch a successor without another kick.
	h.eng.promotionInFlight = true
	if h.eng.workerShouldContinue() {
		t.Fatal("unexpected rescan")
	}
	out := h.eng.ReportObservation(Report{Provider: "codex", UserAgent: codexUA, Force: true})
	if !out.Queued || !strings.Contains(h.readConfig(), codexUA) {
		t.Fatalf("force stranded on exit: %+v", out)
	}
}

func TestBlockedQueueAloneDoesNotRequestAnotherPass(t *testing.T) {
	h := newHarness(t)
	h.eng.Start()
	defer h.eng.Stop()
	h.eng.configExists = false
	h.eng.configError = "config missing"
	h.eng.promotionInFlight = true
	c := fingerprint.Classify(codexHeaders(codexUA, "s"), h.cfg.Rules()).Candidate
	h.eng.enqueueForcedLocked(c)
	h.eng.promotionPass()
	if h.eng.workerShouldContinue() || h.eng.promotionInFlight || h.eng.forcedQueue[c.Provider] != c || !strings.Contains(h.status().LastError, "config missing") {
		t.Fatal("blocked force was retried, forgotten or left the worker busy")
	}
	h.eng.Reconfigure(h.cfg)
	if !strings.Contains(h.readConfig(), codexUA) {
		t.Fatal("blocked force was not replayed")
	}
}

func TestQueuedForceCannotBypassNewPause(t *testing.T) {
	gate := newGatedApply(configfile.Apply)
	h := newHarness(t, withGoroutines(), withApply(func(path, backup string, c fingerprint.Candidate, check func(configfile.Snapshot) error) (configfile.Snapshot, error) {
		if c.Provider == fingerprint.ProviderClaude {
			return gate.apply(path, backup, c, check)
		}
		return configfile.Apply(path, backup, c, check)
	}))
	h.eng.Start()
	h.eng.ReportObservation(Report{Provider: "codex", UserAgent: codexUA, Force: true})
	h.waitWorkerIdle()
	if !h.codex().AwaitingReload {
		t.Fatal("missing first write")
	}
	h.observeClaude("a", "b", "c")
	gate.awaitEntry(t)
	ua := strings.ReplaceAll(codexUA, "0.160.1", "0.161.0")
	out := h.eng.ReportObservation(Report{Provider: "codex", UserAgent: ua, Force: true})
	h.writeConfig(baseConfig)
	h.eng.Reconfigure(h.cfg)
	paused := h.codex().Paused != nil
	close(gate.release)
	h.waitWorkerIdle()
	if !out.Queued || !paused {
		t.Fatalf("test setup: force=%+v paused=%v", out, paused)
	}
	if h.codex().Paused == nil || strings.Contains(h.readConfig(), ua) || len(h.codex().Pending) != 1 {
		t.Fatalf("force bypassed pause or lost evidence: %+v", h.codex())
	}
	h.eng.Reset()
	h.eng.Reconfigure(h.cfg)
	h.waitWorkerIdle()
	if strings.Contains(h.readConfig(), ua) {
		t.Fatal("reset replayed a cancelled force")
	}
	h.eng.Stop()
}

type panicClock struct {
	clock.Clock
	failNow, failTimer bool
}

func (c *panicClock) Now() time.Time {
	if c.failNow {
		c.failNow = false
		panic("clock interrupted")
	}
	return c.Clock.Now()
}

func (c *panicClock) AfterFunc(d time.Duration, f func()) clock.Timer {
	if c.failTimer {
		c.failTimer = false
		panic("timer interrupted")
	}
	return c.Clock.AfterFunc(d, f)
}

func TestWorkerRecoversPanicInsideCriticalSection(t *testing.T) {
	for _, stage := range []string{"plan", "preview", "refusal", "failure", "save", "rearm", "cooldown"} {
		t.Run(stage, func(t *testing.T) {
			h := newHarness(t)
			clk := &panicClock{Clock: h.clk}
			h.eng.clk = clk
			h.eng.Start()
			done := make(chan Snapshot, 1)
			go func() {
				switch stage {
				case "plan":
					// Force a panic after accepting the report but before planning
					// its write, inside the worker's critical section.
					h.eng.runAsync = func(f func()) { clk.failNow = true; f() }
					h.eng.ReportObservation(Report{Provider: "codex", UserAgent: codexUA, Force: true})
				case "preview":
					h.eng.cfg.DryRun = true
					h.eng.preview = func(path string, c fingerprint.Candidate, check func(configfile.Snapshot) error) (configfile.Snapshot, error) {
						snap, err := configfile.Preview(path, c, check)
						clk.failNow = true
						return snap, err
					}
					h.observeClaude("a", "b", "c")
				case "refusal", "failure":
					h.eng.apply = func(path, backup string, c fingerprint.Candidate, check func(configfile.Snapshot) error) (configfile.Snapshot, error) {
						clk.failNow = true
						if stage == "refusal" {
							return configfile.Snapshot{}, &checkError{reason: "refused"}
						}
						return configfile.Snapshot{}, errors.New("I/O failed")
					}
					h.observeClaude("a", "b", "c")
				case "save", "rearm":
					clk.failNow = stage == "save"
					clk.failTimer = stage == "rearm"
					h.clk.Advance(stateSaveInterval)
				case "cooldown":
					h.eng.cfg.PromotionCooldown = time.Hour
					h.eng.state.LastWriteAt[fingerprint.ProviderClaude] = t0
					clk.failTimer = true
					h.observeClaude("a", "b", "c")
				}
				s := h.status()
				h.eng.Stop()
				done <- s
			}()
			select {
			case s := <-done:
				if !s.Faulted || !strings.Contains(s.LastError, "interrupted") || h.eng.promotionInFlight {
					t.Errorf("incomplete recovery: fault=%v last=%q busy=%v", s.Faulted, s.LastError, h.eng.promotionInFlight)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("worker, Status or Stop deadlocked during recovery")
			}
		})
	}
}

func TestWorkerPanicSupersedesPriorErrorBeforeStatus(t *testing.T) {
	calls := 0
	h := newHarness(t, withApply(func(path, backup string, c fingerprint.Candidate, check func(configfile.Snapshot) error) (configfile.Snapshot, error) {
		calls++
		if calls == 1 {
			return configfile.Snapshot{}, errors.New("previous error")
		}
		panic("latest fault Bearer synthetic.value")
	}))
	h.eng.Start()
	h.observeClaude("a", "b", "c")
	h.clk.Advance(time.Second)
	at := h.clk.Now()
	h.observeClaude("d")
	h.clk.Advance(stateSaveInterval)
	st, err := statefile.Load(h.cfg.StateDir)
	if err != nil || !strings.Contains(st.LastError, "latest fault") || strings.Contains(st.LastError, "synthetic") || !st.LastErrorAt.Equal(at) {
		t.Errorf("fault before Status: %q at %v err=%v", st.LastError, st.LastErrorAt, err)
	}
	s := h.status()
	if !s.Faulted || s.FaultReason != s.LastError || !s.LastErrorAt.Equal(at) {
		t.Errorf("fault=%q last=%q at %v", s.FaultReason, s.LastError, s.LastErrorAt)
	}
	h.eng.Stop()
}

func TestTogglePanicReturnsFailureAndReleasesSlot(t *testing.T) {
	h := newHarness(t, withDryRunApply(func(string, string, bool, func(configfile.Snapshot) error) (configfile.Snapshot, bool, error) {
		panic("toggle fault Bearer synthetic.value")
	}))
	h.eng.Start()
	result := h.eng.SetDryRun(true)
	if result.Status != 500 || result.Result != "error" || !strings.Contains(result.Detail, "toggle fault") || strings.Contains(result.Detail, "synthetic") || result.AwaitingReload || !h.status().Faulted || h.eng.promotionInFlight {
		t.Errorf("panic result=%+v faulted=%v busy=%v", result, h.status().Faulted, h.eng.promotionInFlight)
	}
	h.eng.Stop()
}

func TestPauseCancelsPlannedForceEvenAfterReset(t *testing.T) {
	gate := newGatedApply(configfile.Apply)
	h := newHarness(t, withGoroutines())
	h.eng.Start()
	h.eng.ReportObservation(Report{Provider: "codex", UserAgent: codexUA, Force: true})
	h.waitWorkerIdle()
	if !h.codex().AwaitingReload {
		t.Fatal("first write did not land")
	}
	h.eng.apply = gate.apply
	next := strings.ReplaceAll(codexUA, "0.160.1", "0.171.0")
	h.eng.ReportObservation(Report{Provider: "codex", UserAgent: next, Force: true})
	gate.awaitEntry(t)
	// Reconfigure discovers that the first write was lost and cancels the
	// pending force. Reset resumes normal learning before the fresh check.
	h.writeConfig(baseConfig)
	h.eng.Reconfigure(h.cfg)
	paused := h.codex().Paused != nil
	h.eng.Reset()
	close(gate.release)
	h.waitWorkerIdle()
	h.eng.Stop()
	if !paused || h.codex().Paused != nil || len(h.codex().Pending) != 0 || h.readConfig() != baseConfig {
		t.Fatal("a cancelled force was replayed after reset")
	}
}
