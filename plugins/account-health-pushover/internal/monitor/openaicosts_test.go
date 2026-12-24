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
	run := func(withCosts bool) (string, []AccountStatus) {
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
		ctx := context.Background()
		if err := monitor.Reconcile(ctx, "test"); err != nil {
			t.Fatal(err)
		}
		if err := monitor.PollQuota(ctx, "test"); err != nil {
			t.Fatal(err)
		}
		waitFor(t, 5*time.Second, func() bool { return mock.count() == 1 })
		time.Sleep(50 * time.Millisecond)
		if host.authCalls != 0 || host.requestCount() != 0 {
			t.Fatal("cache mode read a credential or a provider")
		}
		return mock.all(), monitor.Snapshot().Accounts
	}
	plainAlerts, plainRows := run(false)
	alerts, rows := run(true)
	if alerts != plainAlerts || !strings.Contains(alerts, "Claude weekly limit almost used") || strings.Contains(strings.ToLower(alerts), "openai") {
		t.Fatalf("alerts with the entry %q, without %q", alerts, plainAlerts)
	}
	if len(rows) != 1 || len(plainRows) != 1 || rows[0].AuthIndex != "one" || rows[0].Provider != plainRows[0].Provider ||
		rows[0].Health != plainRows[0].Health || rows[0].Quota == nil || rows[0].Quota.Percent == nil || *rows[0].Quota.Percent != 96.5 {
		t.Fatalf("rows with the entry %+v, without %+v", rows, plainRows)
	}
}
