package monitor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/account-health-pushover/internal/config"
	"github.com/NoorChasib/cpa-plugins/plugins/account-health-pushover/internal/protocol"
)

// quotaFakeHost extends fakeHost with the callbacks quota polling needs and
// serves a canned usage response per auth index.
type quotaFakeHost struct {
	*fakeHost
	mu        sync.Mutex
	percent   map[string]float64
	resetAt   map[string]time.Time
	httpErr   map[string]error
	status    map[string]int
	authErr   map[string]error
	requests  []protocol.HostHTTPRequest
	authCalls int
}

func newQuotaHost() *quotaFakeHost {
	return &quotaFakeHost{
		fakeHost: &fakeHost{runtime: make(map[string]protocol.HostAuthFileEntry), runtimeErr: make(map[string]error)},
		percent:  make(map[string]float64),
		resetAt:  make(map[string]time.Time),
		httpErr:  make(map[string]error),
		status:   make(map[string]int),
		authErr:  make(map[string]error),
	}
}

func (h *quotaFakeHost) GetAuth(_ context.Context, authIndex string) ([]byte, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.authCalls++
	if err := h.authErr[authIndex]; err != nil {
		return nil, err
	}
	// The access token encodes the auth index so HTTPDo can route the canned
	// response without a second lookup table.
	return []byte(fmt.Sprintf(`{"access_token":"tok-%s","account_id":"acct-%s","sub":"sub-%s","refresh_token":"RAW-REFRESH-SECRET"}`, authIndex, authIndex, authIndex)), nil
}

func (h *quotaFakeHost) HTTPDo(_ context.Context, request protocol.HostHTTPRequest) (protocol.HostHTTPResponse, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.requests = append(h.requests, request)
	authIndex := strings.TrimPrefix(strings.Join(request.Headers["Authorization"], ""), "Bearer tok-")
	if err := h.httpErr[authIndex]; err != nil {
		return protocol.HostHTTPResponse{}, err
	}
	if status := h.status[authIndex]; status != 0 {
		return protocol.HostHTTPResponse{StatusCode: status, Body: []byte(`{"error":"UPSTREAM-BODY-SECRET"}`)}, nil
	}
	percent := h.percent[authIndex]
	reset := h.resetAt[authIndex]
	var body string
	switch {
	case strings.Contains(request.URL, "anthropic.com"):
		body = fmt.Sprintf(`{"five_hour":{"utilization":99},"seven_day":{"utilization":%g,"resets_at":%q}}`, percent, reset.Format(time.RFC3339Nano))
	case strings.Contains(request.URL, "chatgpt.com"):
		body = fmt.Sprintf(`{"rate_limit":{"primary_window":{"used_percent":%g,"limit_window_seconds":604800,"reset_at":%d}}}`, percent, reset.Unix())
	case strings.Contains(request.URL, "grok.com"):
		body = fmt.Sprintf(`{"config":{"creditUsagePercent":%g,"currentPeriod":{"type":"USAGE_PERIOD_TYPE_WEEKLY","end":%q}}}`, percent, reset.Format(time.RFC3339Nano))
	default:
		return protocol.HostHTTPResponse{StatusCode: 404}, nil
	}
	return protocol.HostHTTPResponse{StatusCode: 200, Body: []byte(body)}, nil
}

func (h *quotaFakeHost) setQuota(authIndex string, percent float64, reset time.Time) {
	h.mu.Lock()
	h.percent[authIndex] = percent
	h.resetAt[authIndex] = reset
	h.mu.Unlock()
}

func (h *quotaFakeHost) requestCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.requests)
}

func newQuotaMonitor(t *testing.T, host Host, mock *mockPushover, configure func(*config.Config)) *Monitor {
	t.Helper()
	return newConfiguredTestMonitor(t, host, mock, func(cfg *config.Config) {
		cfg.NotificationCoalesceWindow = 0
		cfg.QuotaAlerts = true
		cfg.QuotaPollInterval = 24 * time.Hour
		cfg.StateFile = filepath.Join(t.TempDir(), "state.ahp")
		if configure != nil {
			configure(cfg)
		}
	})
}

func pollQuota(t *testing.T, ctx context.Context, m *Monitor) {
	t.Helper()
	if err := m.PollQuota(ctx, "test"); err != nil {
		t.Fatal(err)
	}
}

func reconcileAndPoll(t *testing.T, ctx context.Context, m *Monitor) {
	t.Helper()
	if err := m.Reconcile(ctx, "test"); err != nil {
		t.Fatal(err)
	}
	pollQuota(t, ctx, m)
}

var weekReset = time.Date(2026, time.September, 9, 10, 0, 0, 0, time.UTC)

func TestQuotaWarningAndExhaustionAlertOncePerWindowAcrossRestart(t *testing.T) {
	host := newQuotaHost()
	host.set(oauthEntry("one", "claude", "a@example.com", "active", "", false))
	host.setQuota("one", 40, weekReset)
	mock := newMockPushover(t)
	statePath := filepath.Join(t.TempDir(), "state.ahp")
	monitor := newQuotaMonitor(t, host, mock, func(cfg *config.Config) { cfg.StateFile = statePath })

	now := weekReset.Add(-time.Hour)
	monitor.now = func() time.Time { return now }
	ctx := context.Background()
	reconcileAndPoll(t, ctx, monitor)
	waitForDeliveries(t, monitor)
	if mock.count() != 0 {
		t.Fatalf("40%% must not alert: %s", mock.all())
	}
	row := monitor.Snapshot().Accounts[0]
	if row.Quota == nil || row.Quota.Percent == nil || *row.Quota.Percent != 40 || !row.Quota.ResetAt.Equal(weekReset) {
		t.Fatalf("quota status=%+v", row.Quota)
	}

	// Crossing 95% warns exactly once, even across repeated polls.
	host.setQuota("one", 96.5, weekReset)
	for i := 0; i < 3; i++ {
		pollQuota(t, ctx, monitor)
	}
	waitForDeliveries(t, monitor)
	if mock.count() != 1 {
		t.Fatalf("got %d sends, want 1", mock.count())
	}
	if all := mock.all(); !strings.Contains(all, "Claude weekly limit almost used") || !strings.Contains(all, "96.5%") || !strings.Contains(all, "3.5% remaining") || !strings.Contains(all, "Wed Sep 9 2026") {
		t.Fatalf("warning message=%q", all)
	}
	pollQuota(t, ctx, monitor)
	waitForDeliveries(t, monitor)
	if mock.count() != 1 {
		t.Fatalf("warning repeated: %s", mock.all())
	}

	// Exhaustion sends its own single message.
	host.setQuota("one", 100, weekReset)
	pollQuota(t, ctx, monitor)
	waitForDeliveries(t, monitor)
	if mock.count() != 2 {
		t.Fatalf("got %d sends, want 2", mock.count())
	}
	if all := mock.all(); !strings.Contains(all, "Claude weekly limit reached") || !strings.Contains(all, "used 100%") {
		t.Fatalf("exhausted message=%q", all)
	}
	pollQuota(t, ctx, monitor)
	waitForDeliveries(t, monitor)
	if mock.count() != 2 {
		t.Fatalf("exhausted repeated: %s", mock.all())
	}

	// Restart with the same window: the persisted latches hold.
	before := monitor.Snapshot().Accounts[0].Quota
	if before.WarningSentAt.IsZero() || before.ExhaustedSentAt.IsZero() {
		t.Fatal("delivery callbacks did not latch both alerts")
	}
	monitor.Stop()
	now = now.Add(notificationRetryAfter + time.Minute)
	restarted := newQuotaMonitor(t, host, mock, func(cfg *config.Config) { cfg.StateFile = statePath })
	restarted.now = func() time.Time { return now }
	if err := restarted.Reconcile(ctx, "test"); err != nil {
		t.Fatal(err)
	}
	restored := restarted.Snapshot().Accounts[0].Quota
	if restored == nil || !restored.WarningSentAt.Equal(before.WarningSentAt) || !restored.ExhaustedSentAt.Equal(before.ExhaustedSentAt) {
		t.Fatal("restart lost an accepted quota alert")
	}
	pollQuota(t, ctx, restarted)
	waitForDeliveries(t, restarted)
	if mock.count() != 2 {
		t.Fatalf("restart re-alerted: %s", mock.all())
	}

	// A new weekly window clears the latches and alerts again.
	host.setQuota("one", 100, weekReset.Add(7*24*time.Hour))
	pollQuota(t, ctx, restarted)
	waitForDeliveries(t, restarted)
	if mock.count() != 3 {
		t.Fatalf("got %d sends, want 3", mock.count())
	}
}

func TestQuotaExhaustionWithoutPriorWarningSendsOnlyExhausted(t *testing.T) {
	host := newQuotaHost()
	host.set(oauthEntry("one", "codex", "c@example.com", "active", "", false))
	host.setQuota("one", 100, weekReset)
	mock := newMockPushover(t)
	monitor := newQuotaMonitor(t, host, mock, nil)
	monitor.now = func() time.Time { return weekReset.Add(-time.Hour) }
	ctx := context.Background()
	reconcileAndPoll(t, ctx, monitor)
	waitForDeliveries(t, monitor)
	if mock.count() != 1 || !monitor.Snapshot().Accounts[0].Quota.ResetAt.Equal(weekReset) {
		t.Fatal("expected exhaustion with nonzero reset")
	}
	if all := mock.all(); !strings.Contains(all, "Codex weekly limit reached") || strings.Contains(all, "almost used") {
		t.Fatalf("messages=%q", all)
	}
	// Dropping below the warning threshold later (provider reports a reset
	// without changing the reset field) re-arms the latches.
	host.setQuota("one", 2, weekReset)
	pollQuota(t, ctx, monitor)
	host.setQuota("one", 99, weekReset)
	pollQuota(t, ctx, monitor)
	waitForDeliveries(t, monitor)
	if mock.count() != 2 || !monitor.Snapshot().Accounts[0].Quota.ResetAt.Equal(weekReset) {
		t.Fatal("expected one new warning with the same reset")
	}
	if !strings.Contains(mock.all(), "almost used") {
		t.Fatalf("re-armed warning missing: %s", mock.all())
	}
}

func TestQuotaPollCoversAllProvidersAndIsolatesFailures(t *testing.T) {
	host := newQuotaHost()
	claude := oauthEntry("c1", "claude", "a@example.com", "active", "", false)
	codex := oauthEntry("o1", "codex", "b@example.com", "active", "", false)
	grok := oauthEntry("x1", "xai", "g@example.com", "active", "", false)
	host.roster = []protocol.HostAuthFileEntry{claude, codex, grok}
	for _, entry := range host.roster {
		host.runtime[entry.AuthIndex] = entry
	}
	host.setQuota("c1", 10, weekReset)
	host.setQuota("o1", 99, weekReset)
	host.setQuota("x1", 28, weekReset)
	host.status["c1"] = 401
	mock := newMockPushover(t)
	monitor := newQuotaMonitor(t, host, mock, nil)
	ctx := context.Background()
	reconcileAndPoll(t, ctx, monitor)
	waitFor(t, 5*time.Second, func() bool { return mock.count() == 1 })
	if !strings.Contains(mock.all(), "Codex weekly limit almost used") {
		t.Fatalf("messages=%q", mock.all())
	}
	// The mock records the message before the delivery callback latches it;
	// wait for the latch rather than racing it.
	waitFor(t, 5*time.Second, func() bool {
		for _, row := range monitor.Snapshot().Accounts {
			if row.AuthIndex == "o1" && row.Quota != nil && !row.Quota.WarningSentAt.IsZero() {
				return true
			}
		}
		return false
	})
	status := monitor.Snapshot()
	if !status.QuotaAlerts || status.LastQuotaPoll.IsZero() || !strings.Contains(status.LastQuotaPollError, "1 of 3") {
		t.Fatalf("status=%+v", status)
	}
	encoded, _ := json.Marshal(status)
	for _, forbidden := range []string{"tok-", "RAW-REFRESH-SECRET", "UPSTREAM-BODY-SECRET", "Bearer"} {
		if strings.Contains(string(encoded), forbidden) {
			t.Fatalf("status leaked %q: %s", forbidden, encoded)
		}
	}
	byIndex := make(map[string]AccountStatus)
	for _, row := range status.Accounts {
		byIndex[row.AuthIndex] = row
	}
	if q := byIndex["c1"].Quota; q == nil || q.Percent != nil || !strings.Contains(q.LastError, "HTTP 401") {
		t.Fatalf("claude quota row=%+v", q)
	}
	if q := byIndex["x1"].Quota; q == nil || q.Percent == nil || *q.Percent != 28 || q.LastError != "" {
		t.Fatalf("grok quota row=%+v", q)
	}
	if q := byIndex["o1"].Quota; q == nil || q.WarningSentAt.IsZero() {
		t.Fatalf("codex quota row=%+v", q)
	}
	// Each provider hit its own endpoint exactly once.
	want := map[string]string{
		"https://api.anthropic.com/api/oauth/usage":                 "Bearer tok-c1",
		"https://chatgpt.com/backend-api/wham/usage":                "Bearer tok-o1",
		"https://cli-chat-proxy.grok.com/v1/billing?format=credits": "Bearer tok-x1",
	}
	host.mu.Lock()
	defer host.mu.Unlock()
	for _, request := range host.requests {
		token, ok := want[request.URL]
		if !ok || strings.Join(request.Headers["Authorization"], "") != token {
			t.Fatalf("duplicate, unexpected or misrouted endpoint %s", request.URL)
		}
		delete(want, request.URL)
	}
	if len(want) != 0 {
		t.Fatalf("missed %d provider requests", len(want))
	}
}

func TestQuotaPollIsSkippedWhenDisabledOrUnsupportedHost(t *testing.T) {
	host := newQuotaHost()
	host.set(oauthEntry("one", "claude", "a@example.com", "active", "", false))
	host.setQuota("one", 100, weekReset)
	mock := newMockPushover(t)
	disabled := newQuotaMonitor(t, host, mock, func(cfg *config.Config) { cfg.QuotaAlerts = false })
	ctx := context.Background()
	reconcileAndPoll(t, ctx, disabled)
	waitForDeliveries(t, disabled)
	if host.requestCount() != 0 || mock.count() != 0 || disabled.Snapshot().QuotaAlerts {
		t.Fatalf("disabled quota alerts still polled: requests=%d messages=%d", host.requestCount(), mock.count())
	}

	// A host without host.auth.get/host.http.do degrades with a warning.
	plain := &fakeHost{runtime: make(map[string]protocol.HostAuthFileEntry), runtimeErr: make(map[string]error)}
	plain.set(oauthEntry("one", "claude", "a@example.com", "active", "", false))
	unsupported := newQuotaMonitor(t, plain, mock, nil)
	pollQuota(t, ctx, unsupported)
	if status := unsupported.Snapshot(); status.QuotaAlerts || len(status.Warnings) == 0 || !strings.Contains(status.Warnings[0], "host.auth.get") {
		t.Fatalf("unsupported host status=%+v", status)
	}
}

func TestQuotaFailedDeliveryRetriesLaterAndLatchesOnlyOnAccept(t *testing.T) {
	host := newQuotaHost()
	host.set(oauthEntry("one", "xai", "g@example.com", "active", "", false))
	host.setQuota("one", 100, weekReset)
	mock := newMockPushover(t)
	// A 4xx is not retried by the notifier, so the failure surfaces promptly.
	mock.respond(400, `{"status":0}`)
	monitor := newQuotaMonitor(t, host, mock, nil)
	base := time.Date(2026, time.September, 4, 12, 0, 0, 0, time.UTC)
	monitor.now = func() time.Time { return base }
	ctx := context.Background()
	reconcileAndPoll(t, ctx, monitor)
	waitFor(t, 5*time.Second, func() bool { return mock.count() == 1 })
	waitForDeliveries(t, monitor)
	if monitor.Snapshot().Notifier.LastError == "" {
		t.Fatal("failed delivery not recorded")
	}
	row := monitor.Snapshot().Accounts[0]
	if row.Quota == nil || !row.Quota.ExhaustedSentAt.IsZero() {
		t.Fatalf("failed delivery latched: %+v", row.Quota)
	}
	// Within the retry window nothing is re-queued.
	before := mock.count()
	pollQuota(t, ctx, monitor)
	waitForDeliveries(t, monitor)
	if mock.count() != before {
		t.Fatalf("re-queued inside retry window")
	}
	mock.respond(200, `{"status":1}`)
	monitor.now = func() time.Time { return base.Add(notificationRetryAfter + time.Second) }
	pollQuota(t, ctx, monitor)
	waitFor(t, 5*time.Second, func() bool {
		row := monitor.Snapshot().Accounts[0]
		return row.Quota != nil && !row.Quota.ExhaustedSentAt.IsZero()
	})
	if !strings.Contains(mock.all(), "Grok weekly limit reached") {
		t.Fatalf("messages=%q", mock.all())
	}
}

func TestQuotaPollErrorsAreStaticAndHostFailuresDoNotAbort(t *testing.T) {
	host := newQuotaHost()
	host.set(oauthEntry("one", "claude", "a@example.com", "active", "", false))
	host.authErr["one"] = errors.New("host callback host.auth.get failed: /secret/path/claude-a@example.com.json")
	mock := newMockPushover(t)
	monitor := newQuotaMonitor(t, host, mock, nil)
	ctx := context.Background()
	reconcileAndPoll(t, ctx, monitor)
	row := monitor.Snapshot().Accounts[0]
	if row.Quota == nil || row.Quota.LastError != "host.auth.get failed" {
		t.Fatalf("quota row=%+v", row.Quota)
	}
	delete(host.authErr, "one")
	host.httpErr["one"] = errors.New("host callback host.http.do failed: dial tcp 1.2.3.4")
	pollQuota(t, ctx, monitor)
	if row := monitor.Snapshot().Accounts[0]; row.Quota.LastError != "host.http.do failed" {
		t.Fatalf("quota row=%+v", row.Quota)
	}
}

func TestQuotaPollTimesOutOnStuckHostCallback(t *testing.T) {
	host := &stuckQuotaHost{quotaFakeHost: newQuotaHost(), release: make(chan struct{})}
	host.set(oauthEntry("one", "claude", "a@example.com", "active", "", false))
	mock := newMockPushover(t)
	monitor := newQuotaMonitor(t, host, mock, func(cfg *config.Config) { cfg.QuotaHTTPTimeout = time.Second })
	ctx := context.Background()
	if err := monitor.Reconcile(ctx, "test"); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	pollQuota(t, ctx, monitor)
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("poll ignored quota-http-timeout: %s", elapsed)
	}
	if row := monitor.Snapshot().Accounts[0]; row.Quota == nil || row.Quota.LastError != "usage request timed out" {
		t.Fatalf("quota row=%+v", row.Quota)
	}
	close(host.release)
}

type stuckQuotaHost struct {
	*quotaFakeHost
	release chan struct{}
}

func (h *stuckQuotaHost) HTTPDo(_ context.Context, _ protocol.HostHTTPRequest) (protocol.HostHTTPResponse, error) {
	<-h.release
	return protocol.HostHTTPResponse{StatusCode: 200, Body: []byte(`{}`)}, nil
}

func TestQuotaLoopRunsAfterBaselineAndCheckNowTriggersPoll(t *testing.T) {
	host := newQuotaHost()
	host.set(oauthEntry("one", "claude", "a@example.com", "active", "", false))
	host.setQuota("one", 5, weekReset)
	mock := newMockPushover(t)
	monitor := newQuotaMonitor(t, host, mock, func(cfg *config.Config) { cfg.StartupGrace = 10 * time.Millisecond })
	// The fake records the request before the monitor receives the response
	// and publishes the completed poll. Wait for both in the same deadline.
	waitFor(t, 5*time.Second, func() bool {
		return host.requestCount() == 1 && !monitor.Snapshot().LastQuotaPoll.IsZero()
	})
	if status := monitor.Snapshot(); status.LastQuotaPoll.IsZero() || status.NextQuotaPoll.IsZero() {
		t.Fatalf("status after startup poll=%+v", status)
	}
	host.setQuota("one", 21, weekReset)
	if _, err := monitor.CheckNow(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, func() bool {
		row := monitor.Snapshot().Accounts[0]
		return host.requestCount() == 2 && row.Quota != nil && row.Quota.Percent != nil && *row.Quota.Percent == 21
	})
}

// Hold a provider reply after the credential has been read, while health
// reconciliation can still replace (or retire) the row at the same index.
type heldQuotaHost struct {
	*quotaFakeHost
	entered chan struct{}
	release chan struct{}
}

func (h *heldQuotaHost) HTTPDo(ctx context.Context, req protocol.HostHTTPRequest) (protocol.HostHTTPResponse, error) {
	reply, err := h.quotaFakeHost.HTTPDo(ctx, req)
	if h.requestCount() == 1 {
		close(h.entered)
	}
	<-h.release
	return reply, err
}

func TestQuotaResultIsBoundToSelectedAccount(t *testing.T) {
	for _, change := range []string{"replacement", "replacement after error", "removed", "moved back", "unchanged"} {
		t.Run(change, func(t *testing.T) {
			host := &heldQuotaHost{newQuotaHost(), make(chan struct{}), make(chan struct{})}
			host.set(oauthEntry("one", "claude", "a@example.com", "active", "", false))
			host.setQuota("one", 100, weekReset)
			if change == "replacement after error" {
				host.status["one"] = 503
			}
			mock := newMockPushover(t)
			m := newQuotaMonitor(t, host, mock, nil)
			release := sync.OnceFunc(func() { close(host.release) })
			defer release()
			if err := m.Reconcile(t.Context(), "first"); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- m.PollQuota(t.Context(), "held") }()
			select {
			case <-host.entered:
			case <-time.After(5 * time.Second):
				t.Fatal("provider request did not start")
			}
			switch change {
			case "removed":
				host.fakeHost.mu.Lock()
				host.roster = nil
				host.fakeHost.mu.Unlock()
			case "moved back":
				host.set(oauthEntry("two", "claude", "a@example.com", "active", "", false))
				if err := m.Reconcile(t.Context(), "moved"); err != nil {
					t.Fatal(err)
				}
				host.set(oauthEntry("one", "claude", "a@example.com", "active", "", false))
			case "unchanged":
				// A health scan alone must not invalidate a slow quota poll.
			default:
				host.set(oauthEntry("one", "claude", "b@example.com", "active", "", false))
			}
			if err := m.Reconcile(t.Context(), "changed"); err != nil {
				t.Fatal(err)
			}
			release()
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("poll did not finish")
			}
			waitForDeliveries(t, m)
			status := m.Snapshot()
			if change == "unchanged" {
				if q := status.Accounts[0].Quota; q == nil || q.Percent == nil || *q.Percent != 100 || mock.count() != 1 {
					t.Fatalf("lost an in-flight result for an unchanged account: %+v, sends=%d", q, mock.count())
				}
				return
			}
			if len(status.Accounts) != 1 || status.Accounts[0].Quota != nil || status.LastQuotaPollError != "" || mock.count() != 0 {
				t.Fatalf("stale provider result reached changed row: %+v, error=%q sends=%d", status.Accounts, status.LastQuotaPollError, mock.count())
			}
		})
	}
}

func TestQuotaSkipsRosterIdentityConflictBeforeCredentialRead(t *testing.T) {
	host := newQuotaHost()
	host.set(oauthEntry("one", "claude", "a@example.com", "active", "", false))
	mock := newMockPushover(t)
	m := newQuotaMonitor(t, host, mock, nil)
	if err := m.Reconcile(t.Context(), "first"); err != nil {
		t.Fatal(err)
	}
	host.set(oauthEntry("one", "claude", "b@example.com", "active", "", false))
	if err := m.PollQuota(t.Context(), "conflict"); err != nil {
		t.Fatal(err)
	}
	if host.authCalls != 0 || host.requestCount() != 0 || m.Snapshot().Accounts[0].Quota != nil {
		t.Fatal("quota fetched before the replacement was reconciled")
	}
}

func TestQuotaAcceptsReconciledRuntimeEnrichmentOnly(t *testing.T) {
	host := newQuotaHost()
	roster := oauthEntry("one", "claude", "", "active", "", false)
	roster.Label = "roster label"
	host.set(roster)
	runtime := roster
	runtime.Email = "enriched@example.com"
	host.runtime["one"] = runtime
	host.setQuota("one", 100, weekReset)
	mock := newMockPushover(t)
	m := newQuotaMonitor(t, host, mock, nil)
	reconcileAndPoll(t, t.Context(), m)
	waitForDeliveries(t, m)
	row := m.Snapshot().Accounts[0]
	if q := row.Quota; q == nil || q.Percent == nil || *q.Percent != 100 || mock.count() != 1 || !strings.Contains(mock.all(), runtime.Email) {
		t.Fatalf("missing enriched account alert: row=%+v messages=%q", row, mock.all())
	}

	// A different label has not been reconciled. Even after reconciliation
	// two conflicting emails or two conflicting labels are not enrichment.
	roster.Label = "changed"
	host.set(roster)
	pollQuota(t, t.Context(), m)
	roster.Email = "unrelated@example.com"
	host.set(roster)
	host.runtime["one"] = runtime
	reconcileAndPoll(t, t.Context(), m)
	roster.Email = ""
	runtime.Email = ""
	host.set(roster)
	host.runtime["one"] = runtime
	reconcileAndPoll(t, t.Context(), m)
	if host.authCalls != 1 || host.requestCount() != 1 {
		t.Fatalf("read a conflicting credential: auth=%d provider=%d", host.authCalls, host.requestCount())
	}
}

func TestCheckNowBeforeStartupIssuesOneAsynchronousQuotaPoll(t *testing.T) {
	host := &heldQuotaHost{newQuotaHost(), make(chan struct{}), make(chan struct{})}
	host.set(oauthEntry("one", "claude", "a@example.com", "active", "", false))
	host.setQuota("one", 35, weekReset)
	m := newQuotaMonitor(t, host, newMockPushover(t), nil)
	release := sync.OnceFunc(func() { close(host.release) })
	defer release()
	done := make(chan error, 1)
	go func() { _, err := m.CheckNow(t.Context()); done <- err }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("check blocked on provider reply")
	}
	select {
	case <-host.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("quota poll did not start")
	}
	if len(m.quotaSignals) != 0 {
		t.Fatal("manual baseline queued a second quota poll")
	}
	release()
	waitFor(t, 5*time.Second, func() bool { return !m.Snapshot().LastQuotaPoll.IsZero() })
	m.Stop()
	if host.requestCount() != 1 {
		t.Fatalf("got %d provider requests, want one", host.requestCount())
	}
}

func TestQuotaGateSurvivesFailedStartup(t *testing.T) {
	host := newQuotaHost()
	host.listErr = errors.New("unavailable")
	m := newQuotaMonitor(t, host, newMockPushover(t), func(cfg *config.Config) { cfg.StartupGrace = 0 })
	waitFor(t, 5*time.Second, func() bool { return m.Snapshot().LastQuotaPollError != "" })
	host.fakeHost.mu.Lock()
	host.listErr = nil
	host.fakeHost.mu.Unlock()
	host.set(oauthEntry("one", "claude", "a@example.com", "active", "", false))
	host.setQuota("one", 21, weekReset)
	if _, err := m.CheckNow(t.Context()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, func() bool {
		status := m.Snapshot()
		return len(status.Accounts) == 1 && status.Accounts[0].Quota != nil && status.LastQuotaPollError == "" && host.requestCount() == 1
	})
}

func TestCoalescedWeeklyAlertsKeepEachAccountsUsageAndReset(t *testing.T) {
	host := newQuotaHost()
	for i, percent := range []float64{96.5, 99, 100, 100} {
		id := fmt.Sprint(i)
		entry := oauthEntry(id, "claude", id+"@example.com", "active", "", false)
		host.roster = append(host.roster, entry)
		host.runtime[id] = entry
		host.setQuota(id, percent, weekReset.Add(time.Duration(i)*24*time.Hour))
	}
	mock := newMockPushover(t)
	m := newQuotaMonitor(t, host, mock, func(cfg *config.Config) { cfg.NotificationCoalesceWindow = config.Default().NotificationCoalesceWindow })
	if err := m.Reconcile(t.Context(), "baseline"); err != nil {
		t.Fatal(err)
	}
	if err := m.PollQuota(t.Context(), "weekly"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), m.cfg.NotificationCoalesceWindow+5*time.Second)
	defer cancel()
	if !m.dispatcher.WaitIdle(ctx) {
		t.Fatal("weekly alerts did not drain")
	}
	all := mock.all()
	if mock.count() != 2 {
		t.Fatalf("want two grouped deliveries, got %q", all)
	}
	for _, want := range []string{
		"0@example.com has used 96.5% of its weekly limit (3.5% remaining).\nResets: Wed Sep 9 2026",
		"1@example.com has used 99% of its weekly limit (1% remaining).\nResets: Thu Sep 10 2026",
		"2@example.com has used 100% of its weekly limit.\nResets: Fri Sep 11 2026",
		"3@example.com has used 100% of its weekly limit.\nResets: Sat Sep 12 2026",
	} {
		if strings.Count(all, want) != 1 {
			t.Errorf("missing per-account detail %q in %q", want, all)
		}
	}
	for _, row := range m.Snapshot().Accounts {
		if row.Quota == nil || row.Quota.Percent == nil || (*row.Quota.Percent < 100) == row.Quota.WarningSentAt.IsZero() || (*row.Quota.Percent >= 100) == row.Quota.ExhaustedSentAt.IsZero() {
			t.Errorf("wrong accepted alert for %s: %+v", row.AuthIndex, row.Quota)
		}
	}
}

type structuredClaudeHost struct{ *quotaFakeHost }

func (h structuredClaudeHost) HTTPDo(context.Context, protocol.HostHTTPRequest) (protocol.HostHTTPResponse, error) {
	return protocol.HostHTTPResponse{StatusCode: 200, Body: []byte(`{"seven_day":null,"limits":[{"kind":"session","percent":99},{"kind":"weekly_scoped","percent":100},{"kind":"weekly_all","percent":95,"resets_at":"2026-09-17T03:00:00Z"}]}`)}, nil
}

func TestStandaloneClaudeWeeklyThresholdUsesStructuredLimits(t *testing.T) {
	host := structuredClaudeHost{newQuotaHost()}
	host.set(oauthEntry("one", "claude", "a@example.com", "active", "", false))
	mock := newMockPushover(t)
	m := newQuotaMonitor(t, host, mock, nil)
	if err := m.Reconcile(t.Context(), "baseline"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := m.PollQuota(t.Context(), "usage"); err != nil {
			t.Fatal(err)
		}
		waitForDeliveries(t, m)
	}
	q := m.Snapshot().Accounts[0].Quota
	if q == nil || q.Percent == nil || *q.Percent != 95 || q.ResetAt.Format(time.RFC3339) != "2026-09-17T03:00:00Z" || q.WarningSentAt.IsZero() || !q.ExhaustedSentAt.IsZero() || mock.count() != 1 || !strings.Contains(mock.all(), "95%") {
		t.Fatalf("structured weekly usage=%+v sends=%d", q, mock.count())
	}
}

func TestQuotaSmallDropRearmsBothKnownAndUnknownReset(t *testing.T) {
	for _, reset := range []time.Time{weekReset, {}} {
		t.Run(reset.Format(time.DateOnly), func(t *testing.T) {
			host := newQuotaHost()
			host.set(oauthEntry("one", "claude", "a@example.com", "active", "", false))
			mock := newMockPushover(t)
			m := newQuotaMonitor(t, host, mock, nil)
			if err := m.Reconcile(t.Context(), "baseline"); err != nil {
				t.Fatal(err)
			}
			for i, percent := range []float64{95.1, 94.9, 95.1} {
				host.setQuota("one", percent, reset)
				if err := m.PollQuota(t.Context(), "crossing"); err != nil {
					t.Fatal(err)
				}
				waitForDeliveries(t, m)
				q := m.Snapshot().Accounts[0].Quota
				if q == nil || !q.ResetAt.Equal(reset) || q.WarningSentAt.IsZero() != (i == 1) || mock.count() != []int{1, 1, 2}[i] {
					t.Fatalf("usage=%g sends=%d quota=%+v", percent, mock.count(), q)
				}
			}
		})
	}
}
