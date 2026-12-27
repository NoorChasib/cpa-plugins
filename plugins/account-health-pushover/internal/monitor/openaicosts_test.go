package monitor

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/account-health-pushover/internal/config"
	quotaclient "github.com/NoorChasib/cpa-plugins/plugins/quota-cache/client"
)

// Quota Cache 0.10.0 keeps OpenAI's cost report in an openai-costs snapshot
// entry. It is no CPA credential, and Account Health reads the snapshot only
// by credential, so beside a Claude account at 96.5% the alerts and the rows
// are the same with the entry as without it: one warning, for the Claude
// account, and nothing read from a provider.
func TestOpenAICostsEntryChangesNoAlert(t *testing.T) {
	now := time.Now().UTC()
	reset := now.Truncate(time.Hour).Add(72 * time.Hour)
	run := func(withCosts bool) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "snapshot.json")
		entries := map[string]quotaclient.Entry{
			"claude:one": {Provider: "claude", AuthIndex: "one", Percent: 96.5, ResetAt: reset, ObservedAt: now.Add(-time.Minute)},
		}
		if withCosts {
			day := now.Truncate(24 * time.Hour).Add(-48 * time.Hour)
			entries[quotaclient.Key(quotaclient.ProviderOpenAICosts, "key-000000000001")] = quotaclient.Entry{
				Provider: quotaclient.ProviderOpenAICosts, AuthIndex: "key-000000000001", LastAttempt: now.Add(-time.Minute), LastError: "quota fetch failed", Failures: 2,
				Quota: &quotaclient.Quota{Schema: 1, ObservedAt: now.Add(-time.Minute)},
				OpenAICosts: &quotaclient.OpenAICostReport{Organization: "user-AbCdEfGhIjKlMnOpQrStUvWx", Projects: []string{}, StartingAt: day, FetchedAt: now,
					Days: []quotaclient.OpenAICostDay{{StartingAt: day, USD: "100"}}},
			}
		}
		raw, _ := json.Marshal(quotaclient.Snapshot{Schema: 1, ProviderCooldown: map[string]time.Time{}, Entries: entries})
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		host := newQuotaHost()
		host.set(oauthEntry("one", "claude", "a@example.com", "active", "", false))
		mock := newMockPushover(t)
		monitor := newQuotaMonitor(t, host, mock, func(cfg *config.Config) { cfg.QuotaCachePath = path })
		monitor.now = func() time.Time { return now }
		ctx := context.Background()
		reconcileAndPoll(t, ctx, monitor)
		waitForDeliveries(t, monitor)
		if mock.count() != 1 {
			t.Fatalf("with costs %t: got %d alerts", withCosts, mock.count())
		}
		if host.authCalls != 0 || host.requestCount() != 0 {
			t.Fatal("cache mode read a credential or a provider")
		}
		rows := monitor.Snapshot().Accounts
		if len(rows) != 1 || rows[0].Provider != "claude" || rows[0].AuthIndex != "one" || rows[0].Health != "healthy" || rows[0].Label != "a@example.com" {
			t.Fatalf("with costs %t: unexpected account rows %+v", withCosts, rows)
		}
		q := rows[0].Quota
		if q == nil || q.Percent == nil || *q.Percent != 96.5 || !q.ResetAt.Equal(reset) || !q.ObservedAt.Equal(now.Add(-time.Minute)) || !q.LastPollAt.Equal(now) || q.WarningSentAt.IsZero() || !q.ExhaustedSentAt.IsZero() || q.LastError != "" {
			t.Fatalf("with costs %t: unexpected quota %+v", withCosts, q)
		}
		return mock.all()
	}
	plainAlerts := run(false)
	alerts := run(true)
	if alerts != plainAlerts || !strings.Contains(alerts, "Claude weekly limit almost used") || strings.Contains(strings.ToLower(alerts), "openai") {
		t.Fatalf("alerts with the entry %q, without %q", alerts, plainAlerts)
	}
}
