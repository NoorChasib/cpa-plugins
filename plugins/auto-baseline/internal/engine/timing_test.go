package engine

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/auto-baseline/internal/config"
	"github.com/NoorChasib/cpa-plugins/plugins/auto-baseline/internal/configfile"
	"github.com/NoorChasib/cpa-plugins/plugins/auto-baseline/internal/fingerprint"
)

func TestCooldownKeepsEarliestProviderDeadline(t *testing.T) {
	for _, first := range providers {
		t.Run(string(first), func(t *testing.T) {
			h := newHarness(t, withConfig(func(c *config.Config) {
				c.PromotionCooldown = time.Minute
				c.ObservationWindow = 50 * time.Second
			}))
			h.eng.Start()
			other := fingerprint.ProviderCodex
			if first == other {
				other = fingerprint.ProviderClaude
			}
			observe := func(p fingerprint.Provider, newer bool) {
				for _, s := range []string{"a", "b", "c"} {
					if p == fingerprint.ProviderClaude {
						if newer {
							h.eng.Observe(claudeHeadersVersion(s, "2.1.330", "0.120.0"))
						} else {
							h.eng.Observe(claudeHeaders(s))
						}
					} else {
						ua := codexUA
						if newer {
							ua = strings.ReplaceAll(ua, "0.160.1", "0.161.0")
						}
						h.eng.Observe(codexHeaders(ua, s))
					}
				}
			}
			observe(first, false)
			h.clk.Advance(20 * time.Second)
			observe(other, false)
			h.clk.Advance(5 * time.Second)
			observe(first, true)
			observe(other, true)
			deadline := t0.Add(time.Minute)
			if !slices.Contains(h.clk.PendingAt(), deadline) {
				t.Errorf("earliest deadline lost: %v", h.clk.PendingAt())
			}
			h.clk.AdvanceTo(deadline)
			if lp := h.provider(first).LastPromotion; lp == nil || !lp.At.Equal(deadline) {
				t.Errorf("ready first provider missed deadline: %+v", lp)
			}
			later := deadline.Add(20 * time.Second)
			if !slices.Contains(h.clk.PendingAt(), later) {
				t.Errorf("later retry not scheduled: %v", h.clk.PendingAt())
			}
			h.eng.Stop()
			if timers := h.clk.PendingAt(); len(timers) != 0 {
				t.Errorf("timer leak during cooldown: %v", timers)
			}
			h.eng.Reconfigure(h.cfg)
			if !slices.Contains(h.clk.PendingAt(), later) {
				t.Errorf("resume lost retry: %v", h.clk.PendingAt())
			}
			// Keep the second quorum live through its own deadline.
			observe(other, true)
			h.clk.AdvanceTo(later)
			if lp := h.provider(other).LastPromotion; lp == nil || !lp.At.Equal(later) {
				t.Errorf("later provider missed deadline: %+v", lp)
			}
			h.eng.Stop()
			if timers := h.clk.PendingAt(); len(timers) != 0 {
				t.Errorf("timer leak: %v", timers)
			}
		})
	}
}

func TestCooldownAndReloadAgeStartAtCompletion(t *testing.T) {
	h := newHarness(t, withConfig(func(c *config.Config) { c.PromotionCooldown = time.Minute }))
	calls := 0
	h.eng.apply = func(path, backup string, c fingerprint.Candidate, check func(configfile.Snapshot) error) (configfile.Snapshot, error) {
		calls++
		if calls == 1 {
			h.clk.Advance(reloadGracePeriod + time.Second)
		}
		return configfile.Apply(path, backup, c, check)
	}
	h.eng.Start()
	defer h.eng.Stop()
	h.observeClaude("a", "b", "c")
	done := h.clk.Now()
	if c := h.claude(); c.LastPromotion == nil || !c.LastPromotion.At.Equal(done) || !c.NextWriteAfter.Equal(done.Add(time.Minute)) || len(c.Warnings) != 0 {
		t.Errorf("wrong completion clock: promotion=%+v next=%v warnings=%v", c.LastPromotion, c.NextWriteAfter, c.Warnings)
	}
	for _, s := range []string{"d", "e", "f"} {
		h.eng.Observe(claudeHeadersVersion(s, "2.1.330", "0.120.0"))
	}
	if calls != 1 {
		t.Errorf("second write admitted immediately: %d calls", calls)
	}
	h.clk.Advance(time.Minute)
	if calls != 2 || !strings.Contains(h.readConfig(), "2.1.330") {
		t.Error("second write missing at deadline")
	}
}

func TestConsecutivePromotionsSettlePreviousWrite(t *testing.T) {
	for _, lost := range []bool{false, true} {
		name := "confirmed"
		if lost {
			name = "lost"
		}
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.eng.Start()
			defer h.eng.Stop()
			h.observeClaude("a", "b", "c")
			h.clk.Advance(time.Second)
			if lost {
				h.writeConfig(baseConfig)
			}
			for _, s := range []string{"a", "b", "c"} {
				h.eng.Observe(claudeHeadersVersion(s, "2.1.330", "0.120.0"))
			}
			if lost {
				if c := h.claude(); c.Paused == nil || c.LastPromotion.NotEffectiveAt.IsZero() || len(c.Pending) != 1 || h.readConfig() != baseConfig {
					t.Fatalf("second promotion overwrote lost first write: %+v", c)
				}
				return
			}
			h.eng.Reconfigure(h.cfg)
			history := h.status().History
			if len(history) != 2 {
				t.Fatalf("history = %+v", history)
			}
			for _, p := range history {
				if p.AwaitingReload || p.ConfirmedAt.IsZero() {
					t.Errorf("unsettled promotion: %+v", p)
				}
			}
		})
	}
}
