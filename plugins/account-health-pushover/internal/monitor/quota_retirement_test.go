package monitor

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/account-health-pushover/internal/config"
	"github.com/NoorChasib/cpa-plugins/plugins/account-health-pushover/internal/notifier"
	"github.com/NoorChasib/cpa-plugins/plugins/account-health-pushover/internal/protocol"
	"github.com/NoorChasib/cpa-plugins/plugins/account-health-pushover/internal/state"
)

func heldQuotaDelivery(t *testing.T, host *quotaFakeHost) (*Monitor, *cancellationIgnoringTransport, func()) {
	t.Helper()
	t.Setenv(config.DefaultAppTokenEnv, strings.Repeat("A", 30))
	t.Setenv(config.DefaultUserKeyEnv, strings.Repeat("B", 30))
	cfg := config.Default()
	cfg.QuotaAlerts = true
	cfg.StartupGrace = 24 * time.Hour
	cfg.StateFile = filepath.Join(t.TempDir(), state.FileName)
	cfg.NotificationCoalesceWindow = 0
	transport := &cancellationIgnoringTransport{started: make(chan struct{}), release: make(chan struct{}), body: make(chan string, 4)}
	client := notifier.NewClient(cfg, notifier.ProductionEndpoint, &http.Client{Transport: transport})
	m := New(cfg, host, client, notifier.NewDispatcher(client, 4, 0))
	release := sync.OnceFunc(func() { close(transport.release) })
	t.Cleanup(m.Stop)
	t.Cleanup(release)
	return m, transport, release
}

func TestQuotaRearmInvalidatesPendingAndInFlightDelivery(t *testing.T) {
	for _, scenario := range []struct {
		name      string
		reset     time.Time
		attempted bool
	}{
		{"same reset queued", weekReset, false}, {"same reset in flight", weekReset, true},
		{"no reset queued", time.Time{}, false}, {"no reset in flight", time.Time{}, true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			host := newQuotaHost()
			host.set(oauthEntry("one", "claude", "a@example.com", "active", "", false))
			m, transport, release := heldQuotaDelivery(t, host)
			now := weekReset.Add(-time.Hour)
			m.now = func() time.Time { return now }
			if scenario.attempted {
				m.Start()
			}
			if err := m.Reconcile(t.Context(), "baseline"); err != nil {
				t.Fatal(err)
			}
			poll := func(percent float64) {
				t.Helper()
				host.setQuota("one", percent, scenario.reset)
				if err := m.PollQuota(t.Context(), "usage"); err != nil {
					t.Fatal(err)
				}
				q := m.Snapshot().Accounts[0].Quota
				if q == nil || q.Percent == nil || *q.Percent != percent || !q.ResetAt.Equal(scenario.reset) {
					t.Fatalf("usage=%+v", q)
				}
			}
			poll(100)
			if scenario.attempted {
				select {
				case <-transport.started:
				case <-time.After(5 * time.Second):
					t.Fatal("first delivery did not start")
				}
			}
			now = now.Add(time.Minute)
			poll(2)
			release()
			if !scenario.attempted {
				m.Start()
			}
			waitForDeliveries(t, m)
			if !m.Snapshot().Accounts[0].Quota.ExhaustedSentAt.IsZero() {
				t.Error("stale exhaustion latched after rearm")
			}
			if scenario.attempted {
				if !strings.Contains(<-transport.body, "100%") {
					t.Fatal("unexpected first delivery")
				}
			}
			if len(transport.body) != 0 {
				t.Fatal("queued exhaustion delivered after rearm")
			}
			poll(99)
			waitForDeliveries(t, m)
			if len(transport.body) != 1 || !strings.Contains(<-transport.body, "99%") || m.Snapshot().Accounts[0].Quota.WarningSentAt.IsZero() {
				t.Fatal("new warning suppressed after rearm")
			}
		})
	}
}

func TestQuotaRetirementRollsBackOnlyUnattemptedJobs(t *testing.T) {
	for _, handoff := range []string{"after retirement", "state lock held"} {
		t.Run(handoff, func(t *testing.T) {
			host := newQuotaHost()
			host.roster = []protocol.HostAuthFileEntry{
				oauthEntry("one", "claude", "a@example.com", "active", "", false),
				oauthEntry("two", "claude", "b@example.com", "active", "", false),
			}
			for _, entry := range host.roster {
				host.runtime[entry.AuthIndex] = entry
			}
			host.setQuota("one", 96, weekReset)
			host.setQuota("two", 100, weekReset)
			m, transport, release := heldQuotaDelivery(t, host)
			now := time.Now().UTC()
			m.now = func() time.Time { return now }
			m.Start()
			if err := m.Reconcile(t.Context(), "baseline"); err != nil {
				t.Fatal(err)
			}
			if err := m.PollQuota(t.Context(), "usage"); err != nil {
				t.Fatal(err)
			}
			select {
			case <-transport.started:
			case <-time.After(5 * time.Second):
				t.Fatal("warning never reached transport")
			}
			if !strings.Contains(<-transport.body, "a@example.com") {
				t.Fatal("unexpected first delivery")
			}
			assertDisk := func(pending bool) {
				t.Helper()
				raw, err := os.ReadFile(m.cfg.StateFile)
				if err != nil {
					t.Fatal(err)
				}
				var data state.Data
				if err := json.Unmarshal(raw, &data); err != nil {
					t.Fatal(err)
				}
				first, second := data.Accounts["claude:one"], data.Accounts["claude:two"]
				if first == nil || second == nil || first.IncidentGeneration != 0 || second.IncidentGeneration != 0 || !first.Quota.WarningAttemptAt.Equal(now) || second.Quota.ExhaustedAttemptAt.IsZero() == pending {
					t.Fatalf("wrong durable quota suppression, want second pending=%v", pending)
				}
			}
			assertDisk(true)
			if handoff == "state lock held" {
				m.stateMu.Lock()
				defer m.stateMu.Unlock()
			}
			stopped := make(chan struct{})
			go func() { m.StopWithin(40 * time.Millisecond); close(stopped) }()
			select {
			case <-stopped:
			case <-time.After(2 * time.Second):
				t.Fatal("bounded handoff blocked")
			}
			if handoff == "after retirement" {
				release()
				m.Stop()
				assertDisk(false)
			}
			mock := newMockPushover(t)
			replacement := newQuotaMonitor(t, host, mock, func(cfg *config.Config) { cfg.StateFile = m.cfg.StateFile })
			// A stalled clock makes the new attempt's timestamp identical
			// to the abandoned one. It must still be admitted and delivered.
			replacement.now = func() time.Time { return now }
			if err := replacement.Reconcile(t.Context(), "reload"); err != nil {
				t.Fatal(err)
			}
			if err := replacement.PollQuota(t.Context(), "retry"); err != nil {
				t.Fatal(err)
			}
			waitForDeliveries(t, replacement)
			if mock.count() != 1 || !strings.Contains(mock.all(), "b@example.com") || strings.Contains(mock.all(), "a@example.com") {
				t.Fatalf("only the unattempted exhaustion should retry, got %q", mock.all())
			}
		})
	}
}

func TestQuotaRearmDistinguishesAttemptsAtSameInstant(t *testing.T) {
	for _, inFlight := range []bool{false, true} {
		name := "queued"
		if inFlight {
			name = "in flight"
		}
		t.Run(name, func(t *testing.T) {
			host := newQuotaHost()
			host.set(oauthEntry("one", "claude", "a@example.com", "active", "", false))
			m, transport, release := heldQuotaDelivery(t, host)
			m.now = func() time.Time { return weekReset.Add(-time.Hour) }
			if inFlight {
				m.Start()
			}
			if err := m.Reconcile(t.Context(), "first"); err != nil {
				t.Fatal(err)
			}
			for i, pct := range []float64{96, 2, 99} {
				host.setQuota("one", pct, weekReset)
				pollQuota(t, t.Context(), m)
				if i == 0 && inFlight {
					select {
					case <-transport.started:
					case <-time.After(5 * time.Second):
						t.Fatal("warning never started")
					}
				}
			}
			release()
			if !inFlight {
				m.Start()
			}
			waitForDeliveries(t, m)
			if inFlight {
				if len(transport.body) == 0 || !strings.Contains(<-transport.body, "96%") {
					t.Fatal("missing original attempt")
				}
			}
			if len(transport.body) != 1 || !strings.Contains(<-transport.body, "99%") || m.Snapshot().Accounts[0].Quota.WarningSentAt.IsZero() {
				t.Fatal("earlier attempt replaced the new warning")
			}
		})
	}
}
