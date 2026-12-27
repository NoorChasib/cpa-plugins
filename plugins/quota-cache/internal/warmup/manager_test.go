package warmup

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/client"
	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/internal/protocol"
)

const accountA = "0000000000000001"
const accountB = "0000000000000002"

func fixture(t *testing.T, runner Runner) (*Manager, time.Time, string) {
	t.Helper()
	now := time.Date(2026, 10, 14, 10, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "snapshot.json")
	options := Defaults()
	options.Enabled = true
	options, err := options.Validate()
	if err != nil {
		t.Fatal(err)
	}
	roster := func(context.Context) ([]Identity, error) {
		return []Identity{{AuthIndex: accountA, Email: "one@example.com"}}, nil
	}
	manager := New(path, options, runner, roster, nil)
	writeSnapshot(t, path, now, idle(now))
	return manager, now, path
}

func idle(now time.Time) client.Entry {
	return client.Entry{Provider: "claude", AuthIndex: accountA, ObservedAt: now, Windows: []client.EntryWindow{
		{Key: client.WindowSession, ObservedAt: now},
		{Key: client.WindowWeekly, UsedPercent: 10, ObservedAt: now, ResetAt: now.Add(24 * time.Hour)},
	}}
}

func writeSnapshot(t *testing.T, path string, now time.Time, entries ...client.Entry) {
	t.Helper()
	snapshot := client.Snapshot{Schema: 1, WrittenAt: now, Entries: map[string]client.Entry{}, ProviderCooldown: map[string]time.Time{}}
	for _, entry := range entries {
		snapshot.Entries[client.Key("claude", entry.AuthIndex)] = entry
	}
	raw, _ := json.Marshal(snapshot)
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestEligibilityDoesNotSpendAgainstUnknownOrExhaustedQuota(t *testing.T) {
	for _, kind := range []string{"active", "weekly_spent", "stale", "error", "missing_session", "turning_over", "ambiguous"} {
		t.Run(kind, func(t *testing.T) {
			calls := 0
			m, now, path := fixture(t, RunnerFunc(func(context.Context, Options, Identity) error { calls++; return nil }))
			entry := idle(now)
			switch kind {
			case "active":
				entry.Windows[0].ResetAt = now.Add(time.Hour)
			case "weekly_spent":
				entry.Windows[1].UsedPercent = 100
			case "stale":
				entry.Windows[0].ObservedAt = now.Add(-time.Hour)
			case "error":
				entry.LastError = "HTTP 429"
			case "missing_session":
				entry.Windows = entry.Windows[1:]
			case "turning_over":
				entry.Windows[0].ResetAt = now.Add(-time.Minute)
				entry.Windows[0].ObservedAt = now.Add(-2 * time.Minute)
			case "ambiguous":
				entry.Windows[0].UsedPercent = 20
			}
			writeSnapshot(t, path, now, entry)
			m.WarmAll()
			m.Step(context.Background(), now)
			if calls != 0 {
				t.Fatal("warm-up ignored quota guard")
			}
		})
	}
}

func TestAttemptIsDurableBeforeRunnerAndSurvivesRestart(t *testing.T) {
	calls := 0
	var path string
	runner := RunnerFunc(func(_ context.Context, options Options, identity Identity) error {
		calls++
		state, err := client.LoadWarmup(path)
		if err != nil || state.Accounts[0].State != "warming" || state.Accounts[0].NextAttempt.IsZero() {
			t.Fatal("attempt was not durable before inference")
		}
		if options.Model != DefaultModel || options.Effort != "low" || identity.AuthIndex != accountA {
			t.Fatal("wrong configured model or account")
		}
		return errors.New("outcome_unknown")
	})
	m, now, snapshotPath := fixture(t, runner)
	path = snapshotPath
	m.Step(context.Background(), now)
	m = New(path, m.opts, runner, m.roster, nil)
	for range 3 {
		m.WarmAll()
		m.Step(context.Background(), now.Add(time.Minute))
	}
	if calls != 1 {
		t.Fatalf("runner called %d times after an ambiguous result", calls)
	}
	if state := m.Status(now); state.Accounts[0].Error != "outcome_unknown" {
		t.Fatalf("state: %+v", state)
	}
}

func TestFreshConfirmationUsesProviderResetAndRewarmsAfterIt(t *testing.T) {
	calls := 0
	m, now, path := fixture(t, RunnerFunc(func(context.Context, Options, Identity) error { calls++; return nil }))
	m.Step(context.Background(), now)
	if m.Status(now).Accounts[0].State != "awaiting_confirmation" {
		t.Fatal("claimed a warm window before observing one")
	}
	confirmed := idle(now.Add(time.Minute))
	confirmed.Windows[0].ResetAt = now.Add(2 * time.Hour)
	writeSnapshot(t, path, now.Add(time.Minute), confirmed)
	m.Step(context.Background(), now.Add(time.Minute))
	account := m.Status(now).Accounts[0]
	if account.State != "active" || !account.NextAttempt.Equal(confirmed.Windows[0].ResetAt) || account.LastSuccess.IsZero() {
		t.Fatalf("confirmation = %+v", account)
	}
	later := now.Add(2*time.Hour + time.Minute)
	writeSnapshot(t, path, later, idle(later))
	m.Step(context.Background(), later)
	if calls != 2 {
		t.Fatalf("did not rewarm after the provider reset: %d", calls)
	}
}

func TestWarmAllQueuesEveryAccountOutsideHoursWithSpacing(t *testing.T) {
	calls := 0
	m, now, path := fixture(t, RunnerFunc(func(context.Context, Options, Identity) error { calls++; return nil }))
	o := m.opts
	o.Hours = "18:00-20:00"
	o, _ = o.Validate()
	m.Configure(o)
	m.roster = func(context.Context) ([]Identity, error) {
		return []Identity{{AuthIndex: accountA, Email: "one@example.com"}, {AuthIndex: accountB, Email: "two@example.com"}}, nil
	}
	b := idle(now)
	b.AuthIndex = accountB
	writeSnapshot(t, path, now, idle(now), b)
	m.Step(context.Background(), now)
	if calls != 0 {
		t.Fatal("ignored automatic working hours")
	}
	m.WarmAll()
	m.Step(context.Background(), now)
	m.Step(context.Background(), now.Add(2*time.Second))
	if calls != 1 {
		t.Fatal("ignored request spacing")
	}
	m.Step(context.Background(), now.Add(o.Spacing))
	if calls != 2 {
		t.Fatal("manual queue lost its second account outside working hours")
	}
}

func TestDisabledAndCorruptJournalNeverInvokeRunner(t *testing.T) {
	for _, corrupt := range []bool{false, true} {
		calls := 0
		m, now, path := fixture(t, RunnerFunc(func(context.Context, Options, Identity) error { calls++; return nil }))
		if corrupt {
			if err := os.WriteFile(client.WarmupPath(path), []byte("bad journal"), 0600); err != nil {
				t.Fatal(err)
			}
			m = New(path, m.opts, m.runner, m.roster, nil)
		} else {
			o := m.opts
			o.Enabled = false
			m.Configure(o)
		}
		if m.WarmAll() {
			t.Fatal("queued disabled or unsafe warm-up")
		}
		m.Step(context.Background(), now)
		if calls != 0 {
			t.Fatal("invoked runner")
		}
	}
}

func TestConfigureAppliesTheNewModelToTheNextRequest(t *testing.T) {
	var got Options
	m, now, _ := fixture(t, RunnerFunc(func(_ context.Context, o Options, _ Identity) error { got = o; return nil }))
	o := m.opts
	o.Model, o.Effort = "claude-next-model", "medium"
	o, _ = o.Validate()
	m.Configure(o)
	m.Step(context.Background(), now)
	if got.Model != o.Model || got.Effort != "medium" {
		t.Fatalf("stale runner config: %+v", got)
	}
}

func TestDuplicateCredentialsShareTheAccountAttemptGuard(t *testing.T) {
	calls := 0
	m, now, path := fixture(t, RunnerFunc(func(context.Context, Options, Identity) error { calls++; return nil }))
	m.roster = func(context.Context) ([]Identity, error) {
		return []Identity{{AuthIndex: accountA, Email: "one@example.com"}, {AuthIndex: accountB, Email: "ONE@example.com"}}, nil
	}
	b := idle(now)
	b.AuthIndex = accountB
	writeSnapshot(t, path, now, idle(now), b)
	m.Step(context.Background(), now)
	m.Step(context.Background(), now.Add(m.opts.Spacing))
	if calls != 1 {
		t.Fatalf("duplicate account was warmed %d times", calls)
	}
}

func TestProviderCooldownAndDisabledCredentialSkipWarmup(t *testing.T) {
	calls := 0
	m, now, path := fixture(t, RunnerFunc(func(context.Context, Options, Identity) error { calls++; return nil }))
	snapshot, err := client.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	snapshot.ProviderCooldown["claude"] = now.Add(time.Hour)
	raw, _ := json.Marshal(snapshot)
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	m.WarmAll()
	m.Step(context.Background(), now)
	if calls != 0 || m.Status(now).Accounts[0].State != "provider_cooldown" {
		t.Fatal("provider cooldown ignored")
	}
	writeSnapshot(t, path, now, idle(now))
	m.roster = func(context.Context) ([]Identity, error) {
		return []Identity{{AuthIndex: accountA, Email: "one@example.com", Disabled: true}}, nil
	}
	m.WarmAll()
	m.Step(context.Background(), now)
	if calls != 0 || m.Status(now).Accounts[0].State != "disabled" {
		t.Fatal("disabled credential warmed")
	}
}

func TestTurnoverBringsForwardOnlyTheNeededQuotaPoll(t *testing.T) {
	calls, refreshes := 0, 0
	m, now, path := fixture(t, RunnerFunc(func(context.Context, Options, Identity) error { calls++; return nil }))
	o := m.opts
	o.Hours = "18:00-20:00"
	o, _ = o.Validate()
	m.Configure(o)
	m.WarmAll()
	entry := idle(now.Add(-time.Minute))
	entry.Windows[0].ResetAt = now.Add(-time.Second)
	writeSnapshot(t, path, now, entry)
	m.refresh = func(id string, at time.Time) {
		if id != accountA || !at.Equal(now) {
			t.Error("wrong turnover refresh")
		}
		refreshes++
	}
	m.Step(context.Background(), now)
	if calls != 0 || refreshes != 1 {
		t.Fatal("turnover did not wait for a targeted fresh observation")
	}
	writeSnapshot(t, path, now, idle(now))
	m.refresh = nil
	m.Step(context.Background(), now)
	if calls != 1 {
		t.Fatal("fresh idle window did not warm")
	}
}

func TestDisableCancelsTheInFlightRunner(t *testing.T) {
	started, done := make(chan struct{}), make(chan struct{})
	m, now, _ := fixture(t, RunnerFunc(func(ctx context.Context, _ Options, _ Identity) error {
		close(started)
		<-ctx.Done()
		return errors.New("outcome_unknown")
	}))
	go func() { defer close(done); m.Step(context.Background(), now) }()
	<-started
	o := m.opts
	o.Enabled = false
	m.Configure(o)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("disable did not cancel runner")
	}
}

// CPA cannot stop a model request once it is sent. Disabling warm-up still
// returns at once and keeps the five-hour guard; the plan the cache recorded
// is what lets the request go out at all.
func TestDisableDoesNotWaitForAModelRequestCPACannotStop(t *testing.T) {
	host, entered, release := newFakeHost(), make(chan struct{}), make(chan struct{})
	host.execute = func() (protocol.HostModelExecutionResponse, error) {
		close(entered)
		<-release
		return protocol.HostModelExecutionResponse{StatusCode: 200, Body: []byte(`{"type":"message"}`)}, nil
	}
	defer close(release)
	m, now, path := fixture(t, NewCPA(host))
	entry := idle(now)
	entry.Plan = "max"
	writeSnapshot(t, path, now, entry)
	done := make(chan struct{})
	go func() { defer close(done); m.Step(context.Background(), now) }()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatalf("no model request was sent: %+v", m.Status(now).Accounts)
	}
	m.Disable()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("disable waited for the model request")
	}
	account := m.Status(now).Accounts[0]
	if account.Error != "outcome_unknown" || !account.NextAttempt.Equal(now.Add(5*time.Hour)) {
		t.Fatalf("an uncertain request lost its guard: %+v", account)
	}
}

// Only a request that may have been sent keeps the five-hour guard. A code
// that proves nothing was sent retries after 15 minutes; anything unknown is
// treated as possibly sent.
func TestEveryRunnerCodeKeepsTheRightGuard(t *testing.T) {
	for code, wait := range map[string]time.Duration{
		"identity_unknown": 15 * time.Minute, "subscription_login_required": 15 * time.Minute,
		"account_unavailable": 15 * time.Minute, "host_unsupported": 15 * time.Minute,
		"runner_unavailable": 15 * time.Minute, "runner_busy": 15 * time.Minute,
		"outcome_unknown": 5 * time.Hour, "request_failed": 5 * time.Hour,
		"context deadline exceeded": 5 * time.Hour, "provider said no": 5 * time.Hour,
	} {
		t.Run(code, func(t *testing.T) {
			m, now, _ := fixture(t, RunnerFunc(func(context.Context, Options, Identity) error { return errors.New(code) }))
			m.Step(context.Background(), now)
			account := m.Status(now).Accounts[0]
			stored := code
			if wait == 5*time.Hour && code != "outcome_unknown" {
				stored = "request_failed"
			}
			if account.State != "failed" || account.Error != stored || !account.NextAttempt.Equal(now.Add(wait)) {
				t.Fatalf("%s: %+v", code, account)
			}
		})
	}
}

// A warm-up CPA answered that never showed up as an active session is not
// repeated automatically; only Warm all now tries that account again.
func TestAnsweredWarmupWithoutASessionPausesAutomaticRetries(t *testing.T) {
	calls := 0
	m, now, path := fixture(t, RunnerFunc(func(context.Context, Options, Identity) error { calls++; return nil }))
	m.Step(context.Background(), now)
	later := now.Add(5*time.Hour + time.Minute)
	writeSnapshot(t, path, later, idle(later))
	for range 2 {
		m.Step(context.Background(), later)
	}
	if account := m.Status(later).Accounts[0]; calls != 1 || account.Error != "unconfirmed" || account.State != "failed" {
		t.Fatalf("calls = %d, account = %+v", calls, account)
	}
	m.WarmAll()
	m.Step(context.Background(), later)
	if account := m.Status(later).Accounts[0]; calls != 2 || account.Error != "" || account.State != "awaiting_confirmation" {
		t.Fatalf("Warm all now did not retry: calls = %d, account = %+v", calls, account)
	}
}

func TestSetupFailuresBeforeTheRequestRetrySooner(t *testing.T) {
	host := newFakeHost()
	m, now, _ := fixture(t, NewCPA(host))
	m.Step(context.Background(), now)
	account := m.Status(now).Accounts[0]
	if host.sent() != 0 || account.Error != "subscription_login_required" || !account.NextAttempt.Equal(now.Add(15*time.Minute)) {
		t.Fatalf("an account with no recorded plan: %+v", account)
	}
}

func TestHoursTimezoneAndOvernightRanges(t *testing.T) {
	o := Defaults()
	o.Hours, o.Timezone = "22:00-06:00", "Australia/Sydney"
	o, err := o.Validate()
	if err != nil {
		t.Fatal(err)
	}
	for hour, want := range map[int]bool{2: true, 5: true, 12: false, 22: true} {
		now := time.Date(2026, 10, 14, hour, 0, 0, 0, o.location)
		if o.withinHours(now) != want {
			t.Fatalf("hour %d", hour)
		}
	}
	// On this date Sydney is eleven hours ahead of the UTC runner.
	for _, tc := range []struct {
		hour, minute int
		want         bool
	}{{10, 59, false}, {11, 0, true}, {18, 59, true}, {19, 0, false}} {
		at := time.Date(2026, 10, 14, tc.hour, tc.minute, 0, 0, time.UTC)
		if o.withinHours(at) != tc.want {
			t.Fatalf("Sydney window at %s: want %v", at, tc.want)
		}
	}
	for _, hours := range []string{"25:00-26:00", "9:00-17:00", "12:00-12:00", "oops", "+9:00-17:00", "09:+5-17:00", "09:00-17:+5", "24:00-06:00"} {
		o.Hours = hours
		if _, err := o.Validate(); err == nil {
			t.Fatalf("accepted %q", hours)
		}
	}
}

func TestAllowlistAppliesToAutomaticAndManualWarmupsAcrossRestart(t *testing.T) {
	for _, manual := range []bool{false, true} {
		var sent []string
		runner := RunnerFunc(func(_ context.Context, _ Options, id Identity) error {
			sent = append(sent, id.AuthIndex)
			return nil
		})
		m, now, path := fixture(t, runner)
		o := m.opts
		if err := o.SetAllowlist(" One@Example.com , two@example.com "); err != nil {
			t.Fatal(err)
		}
		if manual {
			o.Hours = "18:00-19:00"
			var err error
			o, err = o.Validate()
			if err != nil {
				t.Fatal(err)
			}
		}
		m.Configure(o)
		people := []Identity{
			{AuthIndex: accountA, Email: "one@example.org"},
			{AuthIndex: accountB, Email: "ONE@example.com"},
			{AuthIndex: "0000000000000003", Email: "oneplus@example.com"},
			{AuthIndex: "0000000000000004", Label: "one@example.com"},
			{AuthIndex: "0000000000000005", Email: "two@example.com"},
		}
		m.roster = func(context.Context) ([]Identity, error) { return people, nil }
		var entries []client.Entry
		for _, person := range people {
			entry := idle(now)
			entry.AuthIndex = person.AuthIndex
			entries = append(entries, entry)
		}
		writeSnapshot(t, path, now, entries...)
		for step := range 5 {
			if step == 2 {
				m = New(path, o, runner, m.roster, nil)
			}
			if manual {
				m.WarmAll()
			}
			m.Step(context.Background(), now.Add(time.Duration(step)*o.Spacing))
		}
		if len(sent) != 2 || sent[0] != accountB || sent[1] != people[4].AuthIndex {
			t.Fatalf("manual=%v warmed %v", manual, sent)
		}
		for _, a := range m.Status(now).Accounts {
			if a.AuthIndex != accountB && a.AuthIndex != people[4].AuthIndex && (a.State != "excluded" || !a.LastAttempt.IsZero()) {
				t.Fatalf("excluded account %+v", a)
			}
		}
	}
}

func TestAllowlistReloadPreservesGuardAndStopsPendingRequest(t *testing.T) {
	started, done := make(chan struct{}), make(chan struct{})
	m, now, path := fixture(t, RunnerFunc(func(ctx context.Context, _ Options, _ Identity) error {
		close(started)
		<-ctx.Done()
		return errors.New("outcome_unknown")
	}))
	o := m.opts
	go func() { defer close(done); m.Step(context.Background(), now) }()
	<-started
	if err := o.SetAllowlist(""); err != nil {
		t.Fatal(err)
	}
	m.Configure(o)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("removing account did not cancel runner")
	}
	m.WarmAll()
	m.Step(context.Background(), now.Add(time.Minute))
	if a := m.Status(now).Accounts[0]; a.State != "excluded" || !a.NextAttempt.Equal(now.Add(5*time.Hour)) {
		t.Fatalf("excluded: %+v", a)
	}
	if err := o.SetAllowlist("one@example.com"); err != nil {
		t.Fatal(err)
	}
	m.Configure(o)
	m.WarmAll()
	m.Step(context.Background(), now.Add(2*time.Minute))
	if a := m.Status(now).Accounts[0]; a.State != "waiting_for_quota" || !a.NextAttempt.Equal(now.Add(5*time.Hour)) {
		t.Fatalf("allowlist restore trusted pre-restore data: %+v", a)
	}
	at := now.Add(3 * time.Minute)
	writeSnapshot(t, path, at, idle(at))
	m.Step(t.Context(), at)
	if a := m.Status(now).Accounts[0]; a.State != "waiting" || a.Error != "outcome_unknown" {
		t.Fatalf("guard lost: %+v", a)
	}
}

func duplicateRoster(context.Context) ([]Identity, error) {
	return []Identity{{AuthIndex: accountA, Email: "one@example.com"}, {AuthIndex: accountB, Email: " ONE@EXAMPLE.COM "}}, nil
}

func duplicateSnapshot(t *testing.T, path string, at time.Time, active string) {
	t.Helper()
	a, b := idle(at), idle(at)
	a.Plan, b.Plan, b.AuthIndex = "max", "max", accountB
	if active == accountA {
		a.Windows[0].ResetAt = at.Add(time.Hour)
	}
	if active == accountB {
		b.Windows[0].ResetAt = at.Add(time.Hour)
	}
	writeSnapshot(t, path, at, a, b)
}

func TestActiveSiblingBlocksFirstWarmup(t *testing.T) {
	for _, tc := range []struct {
		active   string
		disabled bool
	}{{accountA, false}, {accountB, false}, {accountB, true}} {
		calls := 0
		m, now, path := fixture(t, RunnerFunc(func(context.Context, Options, Identity) error { calls++; return nil }))
		m.roster = func(ctx context.Context) ([]Identity, error) {
			ids, _ := duplicateRoster(ctx)
			ids[1].Disabled = tc.disabled
			return ids, nil
		}
		duplicateSnapshot(t, path, now, tc.active)
		m.Step(t.Context(), now)
		m = New(path, m.opts, m.runner, m.roster, nil)
		m.WarmAll()
		m.Step(t.Context(), now.Add(time.Minute))
		if calls != 0 {
			t.Errorf("sent %d times despite an active subscription at %s", calls, tc.active)
		}
		reset := now.Add(time.Hour)
		duplicateSnapshot(t, path, reset, "")
		m.Step(t.Context(), reset)
		if calls != 1 {
			t.Errorf("expected a single warm-up after reset, got %d", calls)
		}
	}
}

func TestReassignedQuotaCannotConfirmAnotherSubscription(t *testing.T) {
	for _, mode := range []string{"direct", "excluded", "switch while excluded", "unidentified", "absent", "restart while absent", "poll during gap"} {
		t.Run(mode, func(t *testing.T) {
			calls := 0
			m, now, path := fixture(t, RunnerFunc(func(context.Context, Options, Identity) error { calls++; return nil }))
			if mode == "excluded" || mode == "switch while excluded" {
				if err := m.opts.SetAllowlist("one@example.com"); err != nil {
					t.Fatal(err)
				}
			}
			m.roster = func(context.Context) ([]Identity, error) {
				other := Identity{AuthIndex: accountB, Email: "two@example.com"}
				if mode == "unidentified" {
					other.Email = ""
				}
				return []Identity{{AuthIndex: accountA, Email: "one@example.com"}, other}, nil
			}
			duplicateSnapshot(t, path, now, accountB)
			m.Step(t.Context(), now)
			// B's active session is newer than the attempt on A but belongs to
			// the previous login. The cache has not polled B since the change.
			duplicateSnapshot(t, path, now.Add(time.Minute), accountB)
			if mode == "absent" || mode == "restart while absent" || mode == "poll during gap" {
				m.roster = func(context.Context) ([]Identity, error) {
					return []Identity{{AuthIndex: accountA, Email: "one@example.com"}}, nil
				}
				m.Step(t.Context(), now.Add(2*time.Minute))
				if mode == "poll during gap" {
					duplicateSnapshot(t, path, now.Add(150*time.Second), accountB)
				}
			}
			m.roster = duplicateRoster
			if mode == "switch while excluded" {
				opts := m.opts
				if err := opts.SetAllowlist("other@example.com"); err != nil {
					t.Fatal(err)
				}
				blocked := New(path, opts, m.runner, duplicateRoster, nil)
				blocked.Step(t.Context(), now.Add(2*time.Minute))
			}
			for _, d := range []time.Duration{3 * time.Minute, 4 * time.Minute} {
				if mode != "absent" || d == 4*time.Minute {
					m = New(path, m.opts, m.runner, duplicateRoster, nil)
				}
				m.Step(t.Context(), now.Add(d))
				accounts := m.Status(now).Accounts
				if len(accounts) != 2 {
					t.Fatalf("want both credentials: %+v", accounts)
				}
				for _, a := range accounts {
					if !a.LastSuccess.IsZero() || !a.NextAttempt.Equal(now.Add(5*time.Hour)) {
						t.Errorf("old login confirmed the new one at %s: %+v", d, a)
					}
				}
			}
			after := now.Add(62 * time.Minute)
			duplicateSnapshot(t, path, after, "")
			m = New(path, m.opts, m.runner, duplicateRoster, nil)
			m.Step(t.Context(), after)
			if calls != 1 {
				t.Errorf("early automatic repeat after the old session reset: %d", calls)
			}
		})
	}
}

func TestReassignedIndexNeedsFreshSessionAndWeeklyReadings(t *testing.T) {
	calls := 0
	m, now, path := fixture(t, RunnerFunc(func(context.Context, Options, Identity) error { calls++; return nil }))
	entry := idle(now)
	entry.Windows[0].ResetAt = now.Add(time.Hour)
	writeSnapshot(t, path, now, entry)
	m.Step(t.Context(), now)
	roster := func(context.Context) ([]Identity, error) {
		return []Identity{{AuthIndex: accountA, Email: "two@example.com"}}, nil
	}
	for i, stale := range []int{0, 1, 0, -1} {
		at := now.Add(time.Duration(i+2) * time.Minute)
		e := idle(at)
		if stale >= 0 {
			e.Windows[stale].ObservedAt = now.Add(time.Minute)
		}
		writeSnapshot(t, path, at, e)
		m = New(path, m.opts, m.runner, roster, nil)
		m.WarmAll()
		m.Step(t.Context(), at)
		if stale >= 0 && calls != 0 {
			t.Fatalf("reused index spent with stale window %d", stale)
		}
	}
	if calls != 1 {
		t.Fatalf("fresh replacement warm-ups: %d", calls)
	}
}

func TestNewWeeklyReadingCannotConfirmAnOlderSession(t *testing.T) {
	calls := 0
	m, now, path := fixture(t, RunnerFunc(func(context.Context, Options, Identity) error { calls++; return nil }))
	m.Step(t.Context(), now)
	next := now.Add(time.Minute)
	entry := idle(next)
	entry.Windows[0].ObservedAt = now.Add(-time.Minute)
	entry.Windows[0].ResetAt = next.Add(time.Hour)
	writeSnapshot(t, path, next, entry)
	m.Step(t.Context(), next)
	if a := m.Status(next).Accounts[0]; calls != 1 || !a.LastSuccess.IsZero() || !a.NextAttempt.Equal(now.Add(5*time.Hour)) {
		t.Fatalf("newer weekly observation confirmed a pre-attempt session: %+v, calls=%d", a, calls)
	}
}

func TestReboundLoginStillNeedsFreshQuotaAfterAGap(t *testing.T) {
	calls := 0
	m, now, path := fixture(t, RunnerFunc(func(context.Context, Options, Identity) error { calls++; return nil }))
	m.roster = func(context.Context) ([]Identity, error) {
		return []Identity{{AuthIndex: accountA, Email: "one@example.com"}, {AuthIndex: accountB, Email: "two@example.com"}}, nil
	}
	duplicateSnapshot(t, path, now, accountB)
	m.Step(t.Context(), now)
	duplicateSnapshot(t, path, now.Add(time.Minute), accountB)
	m.roster = duplicateRoster
	m.Step(t.Context(), now.Add(2*time.Minute))
	m.roster = func(context.Context) ([]Identity, error) {
		return []Identity{{AuthIndex: accountA, Email: "one@example.com"}}, nil
	}
	m.Step(t.Context(), now.Add(3*time.Minute))
	m = New(path, m.opts, m.runner, duplicateRoster, nil)
	m.Step(t.Context(), now.Add(4*time.Minute))
	for _, a := range m.Status(now).Accounts {
		if !a.LastSuccess.IsZero() || !a.NextAttempt.Equal(now.Add(5*time.Hour)) || calls != 1 {
			t.Fatalf("absence erased the login change: %+v, calls=%d", a, calls)
		}
	}
}

func TestUnconfirmedAttemptFollowsSubscription(t *testing.T) {
	for _, mode := range []string{"same process", "reopen", "only sibling remains", "only sibling joins later"} {
		t.Run(mode, func(t *testing.T) {
			calls := 0
			m, now, path := fixture(t, RunnerFunc(func(context.Context, Options, Identity) error { calls++; return nil }))
			if mode != "only sibling joins later" {
				m.roster = duplicateRoster
			}
			duplicateSnapshot(t, path, now, "")
			m.Step(t.Context(), now)
			m.Step(t.Context(), now.Add(m.opts.Spacing))
			if mode != "same process" {
				m = New(path, m.opts, m.runner, m.roster, nil)
			}
			if mode == "only sibling remains" || mode == "only sibling joins later" {
				m.roster = func(ctx context.Context) ([]Identity, error) {
					people, _ := duplicateRoster(ctx)
					return people[1:], nil
				}
			}
			later := now.Add(5*time.Hour + time.Minute)
			duplicateSnapshot(t, path, later, "")
			m.Step(t.Context(), later)
			m = New(path, m.opts, m.runner, m.roster, nil)
			m.Step(t.Context(), later.Add(m.opts.Spacing))
			if calls != 1 {
				t.Fatalf("automatic duplicate charged %d times", calls)
			}
			for _, a := range m.Status(later).Accounts {
				if a.Error != "unconfirmed" || !a.LastAttempt.Equal(now) {
					t.Fatalf("lost shared attempt %+v", a)
				}
			}
			if !m.WarmAll() {
				t.Fatal("manual retry unavailable")
			}
			duplicateSnapshot(t, path, later.Add(time.Minute), "")
			m.Step(t.Context(), later.Add(time.Minute))
			m.Step(t.Context(), later.Add(2*time.Minute))
			if calls != 2 {
				t.Fatalf("expected a single manual retry: %d calls", calls)
			}
		})
	}
}

func TestDuplicateGuardUsesConfirmedResetAndSetupDeadline(t *testing.T) {
	for _, mode := range []string{"confirmed by one", "confirmed by two", "setup"} {
		t.Run(mode, func(t *testing.T) {
			calls := 0
			m, now, path := fixture(t, RunnerFunc(func(context.Context, Options, Identity) error {
				calls++
				if mode == "setup" {
					return errors.New("account_unavailable")
				}
				return nil
			}))
			m.roster = duplicateRoster
			duplicateSnapshot(t, path, now, "")
			m.Step(t.Context(), now)
			later := now.Add(time.Minute)
			reset := later.Add(time.Hour)
			switch mode {
			case "confirmed by one":
				duplicateSnapshot(t, path, later, accountA)
			case "confirmed by two":
				duplicateSnapshot(t, path, later, accountB)
			case "setup":
				reset = now.Add(15 * time.Minute)
			}
			m.Step(t.Context(), later)
			if calls != 1 {
				t.Fatal("guard bypassed")
			}
			for _, a := range m.Status(later).Accounts {
				if !a.NextAttempt.Equal(reset) {
					t.Fatalf("shared deadline = %v, want %v", a.NextAttempt, reset)
				}
			}
			m = New(path, m.opts, m.runner, m.roster, nil)
			duplicateSnapshot(t, path, reset, "")
			m.Step(t.Context(), reset)
			if calls != 2 {
				t.Fatalf("expected retry at %v, calls=%d", reset, calls)
			}
		})
	}
}

func TestIncompleteRosterPreservesUnconfirmedAttempt(t *testing.T) {
	calls := 0
	m, now, path := fixture(t, RunnerFunc(func(context.Context, Options, Identity) error { calls++; return nil }))
	m.Step(t.Context(), now)
	roster := m.roster
	later := now.Add(5*time.Hour + time.Minute)
	writeSnapshot(t, path, later, idle(later))
	m = New(path, m.opts, m.runner, func(context.Context) ([]Identity, error) { return []Identity{{Email: "one@example.com"}}, nil }, nil)
	m.Step(t.Context(), later)
	saved, err := client.LoadWarmup(path)
	if err != nil || len(saved.Accounts) != 1 || !saved.Accounts[0].LastAttempt.Equal(now) {
		t.Fatalf("startup erased guard: %+v %v", saved, err)
	}
	m = New(path, m.opts, m.runner, roster, nil)
	m.Step(t.Context(), later.Add(time.Minute))
	if calls != 1 {
		t.Fatal("automatic retry after startup")
	}
	m.WarmAll()
	m.Step(t.Context(), later.Add(2*time.Minute))
	if calls != 2 {
		t.Fatal("manual retry lost")
	}
	// Confirm the new attempt before removing its last login. Only
	// resolved attempts can now be retired when their deadline passes.
	seen := later.Add(3 * time.Minute)
	active := idle(seen)
	active.Windows[0].ResetAt = seen.Add(time.Hour)
	writeSnapshot(t, path, seen, active)
	m.Step(t.Context(), seen)
	if got := m.Status(seen).Accounts[0].LastSuccess; !got.Equal(seen) {
		t.Fatalf("manual retry never confirmed: %s", got)
	}
	m.roster = func(context.Context) ([]Identity, error) { return nil, nil }
	m.Step(t.Context(), later.Add(6*time.Hour))
	if saved, err := client.LoadWarmup(path); err != nil || len(saved.Accounts) != 0 {
		t.Fatalf("authoritative removal did not retire expired records: %+v %v", saved, err)
	}
}

func TestDisableEmptyWarmupJournal(t *testing.T) {
	for _, mode := range []string{"new", "empty", "reopened"} {
		t.Run(mode, func(t *testing.T) {
			m, now, path := fixture(t, nil)
			m.roster = func(context.Context) ([]Identity, error) { return nil, nil }
			if mode != "new" {
				m.Step(t.Context(), now)
				if s, err := client.LoadWarmup(path); err != nil || !s.Enabled || len(s.Accounts) != 0 {
					t.Fatal("missing empty enabled journal")
				}
			}
			opts := m.opts
			opts.Enabled = false
			if mode != "empty" {
				m = New(path, opts, nil, m.roster, nil)
			}
			m.Configure(opts)
			if mode == "new" {
				if _, err := os.Stat(client.WarmupPath(path)); !os.IsNotExist(err) {
					t.Fatal("created journal while disabled")
				}
			} else if s, err := client.LoadWarmup(path); err != nil || s.Enabled {
				t.Fatal("empty journal still enabled", s, err)
			}
		})
	}
}

func TestWarmAllDoesNotAuthorizeFutureUnconfirmedAttempts(t *testing.T) {
	calls := 0
	m, now, path := fixture(t, RunnerFunc(func(context.Context, Options, Identity) error { calls++; return nil }))
	m.roster = duplicateRoster
	duplicateSnapshot(t, path, now, "")
	m.WarmAll()
	m.Step(t.Context(), now)
	// No intervening successful roster scan to clear the manual queue.
	later := now.Add(5*time.Hour + time.Minute)
	duplicateSnapshot(t, path, later, "")
	m.Step(t.Context(), later)
	if calls != 1 {
		t.Fatalf("one manual action caused %d attempts", calls)
	}
}

func TestJournalRecoveryRequiresReopening(t *testing.T) {
	calls := 0
	m, now, path := fixture(t, RunnerFunc(func(context.Context, Options, Identity) error { calls++; return nil }))
	m.Step(t.Context(), now)
	file := client.WarmupPath(path)
	saved, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("damaged"), 0600); err != nil {
		t.Fatal(err)
	}
	m = New(path, m.opts, m.runner, m.roster, nil)
	if err := os.WriteFile(file, saved, 0600); err != nil {
		t.Fatal(err)
	}
	m.Configure(m.opts)
	if m.WarmAll() || m.Status(now).LastError != "warmup_journal_unavailable" {
		t.Fatal("reconfigure cleared a latched journal error")
	}
	m = New(path, m.opts, m.runner, m.roster, nil)
	if !m.WarmAll() || m.Status(now).LastError != "" {
		t.Fatal("restored journal was not reopened")
	}
	m.Step(t.Context(), now.Add(time.Minute))
	if calls != 1 {
		t.Fatal("reopening discarded the restored attempt guard")
	}
}

func TestReusedIndexCannotReplaceAnotherSubscriptionsAttempt(t *testing.T) {
	for _, elapsed := range []time.Duration{16 * time.Minute, 5*time.Hour + time.Minute} {
		t.Run(elapsed.String(), func(t *testing.T) {
			calls := 0
			m, now, path := fixture(t, RunnerFunc(func(_ context.Context, _ Options, id Identity) error {
				calls++
				if id.Email == "other@example.com" {
					return errors.New("account_unavailable")
				}
				return nil
			}))
			m.roster = func(context.Context) ([]Identity, error) {
				return []Identity{{AuthIndex: accountA, Email: "one@example.com"}, {AuthIndex: accountB, Email: "other@example.com"}}, nil
			}
			duplicateSnapshot(t, path, now, "")
			m.Step(t.Context(), now)
			m.Step(t.Context(), now.Add(m.opts.Spacing))
			if calls != 2 {
				t.Fatalf("did not exercise both subscriptions: %d calls", calls)
			}

			// The file at B is now another login for A. The setup failure
			// for its former subscription must not authorize a retry on A.
			later := now.Add(elapsed)
			duplicateSnapshot(t, path, later, "")
			m = New(path, m.opts, m.runner, duplicateRoster, nil)
			m.Step(t.Context(), later)
			m = New(path, m.opts, m.runner, duplicateRoster, nil)
			m.Step(t.Context(), later.Add(m.opts.Spacing))
			if calls != 2 {
				t.Fatalf("a different subscription's setup retry caused %d calls", calls)
			}
			for _, a := range m.Status(later).Accounts {
				if !a.LastAttempt.Equal(now) || !a.NextAttempt.Equal(now.Add(5*time.Hour)) {
					t.Fatalf("inherited the former subscription's attempt: %+v", a)
				}
			}
		})
	}
}

func TestExcludedSiblingRetainsUnconfirmedAttempt(t *testing.T) {
	calls := 0
	m, now, path := fixture(t, RunnerFunc(func(context.Context, Options, Identity) error { calls++; return nil }))
	m.Step(t.Context(), now)
	later := now.Add(5*time.Hour + time.Minute)
	duplicateSnapshot(t, path, later, "")
	onlySibling := func(ctx context.Context) ([]Identity, error) {
		people, _ := duplicateRoster(ctx)
		return people[1:], nil
	}
	exclude := m.opts
	if err := exclude.SetAllowlist(""); err != nil {
		t.Fatal(err)
	}
	excluded := New(path, exclude, m.runner, onlySibling, nil)
	excluded.Step(t.Context(), later)
	if a := excluded.Status(later).Accounts; len(a) != 1 || a[0].State != "excluded" {
		t.Fatalf("unexpected excluded roster: %+v", a)
	}

	m = New(path, m.opts, m.runner, onlySibling, nil)
	m.Step(t.Context(), later.Add(time.Minute))
	if a := m.Status(later).Accounts[0]; calls != 1 || a.Error != "unconfirmed" || !a.LastAttempt.Equal(now) {
		t.Fatalf("lost attempt through allowlist change: %d calls, %+v", calls, a)
	}
	duplicateSnapshot(t, path, later.Add(2*time.Minute), "")
	m.WarmAll()
	m.Step(t.Context(), later.Add(2*time.Minute))
	if calls != 2 {
		t.Fatal("explicit retry was lost")
	}
}

func TestChangingLoginsPreserveEachSubscriptionsGuard(t *testing.T) {
	for _, swap := range []bool{false, true} {
		name := "replacement"
		if swap {
			name = "swap"
		}
		t.Run(name, func(t *testing.T) {
			var charged []string
			m, now, path := fixture(t, RunnerFunc(func(_ context.Context, _ Options, id Identity) error {
				if id.Email == "other@example.com" {
					return errors.New("account_unavailable")
				}
				charged = append(charged, id.AuthIndex)
				return nil
			}))
			m.Step(t.Context(), now)
			later := now.Add(5*time.Hour + time.Minute)
			duplicateSnapshot(t, path, later, "")
			m.roster = func(context.Context) ([]Identity, error) {
				return []Identity{{AuthIndex: accountA, Email: "one@example.com"}, {AuthIndex: accountB, Email: "other@example.com"}}, nil
			}
			m.Step(t.Context(), later)
			if a := m.Status(later).Accounts; len(a) != 2 || a[0].Error != "unconfirmed" || a[1].Error != "account_unavailable" {
				t.Fatalf("expected two distinct outcomes, got %+v", a)
			}
			// B is now logged into A's subscription, while the earlier setup
			// failure for B's previous login still has a pending retry.
			roster := func(context.Context) ([]Identity, error) {
				people := []Identity{{AuthIndex: accountB, Email: "one@example.com"}}
				if swap {
					people = append(people, Identity{AuthIndex: accountA, Email: "other@example.com"})
				}
				return people, nil
			}
			m = New(path, m.opts, m.runner, roster, nil)
			m.Step(t.Context(), later.Add(time.Minute))
			m = New(path, m.opts, m.runner, roster, nil)
			m.Step(t.Context(), later.Add(15*time.Minute))
			if a := m.Status(later).Accounts; len(charged) != 1 || a[0].State != "waiting_for_quota" {
				t.Fatalf("reassigned login used the previous subscription's windows: %+v", a)
			}
			// A fresh publication for the changed assignments allows the
			// shorter setup retry, never a retry of the unconfirmed charge.
			duplicateSnapshot(t, path, later.Add(16*time.Minute), "")
			m.Step(t.Context(), later.Add(16*time.Minute))
			m.Step(t.Context(), later.Add(17*time.Minute))
			a := m.Status(later).Accounts
			if swap && (len(a) != 2 || a[0].Error != "account_unavailable" || !a[0].LastAttempt.Equal(later.Add(16*time.Minute))) {
				t.Fatalf("setup retry did not follow its login: %+v", a)
			}
			if len(charged) != 1 || len(a) == 0 || a[len(a)-1].AuthIndex != accountB || a[len(a)-1].Error != "unconfirmed" || !a[len(a)-1].LastAttempt.Equal(now) {
				t.Fatalf("a pending setup retry displaced an unconfirmed charge: %v, %+v", charged, a)
			}
		})
	}
}
