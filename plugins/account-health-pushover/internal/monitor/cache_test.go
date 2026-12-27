package monitor

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/account-health-pushover/internal/config"
	"github.com/NoorChasib/cpa-plugins/plugins/account-health-pushover/internal/protocol"
	quotaclient "github.com/NoorChasib/cpa-plugins/plugins/quota-cache/client"
)

func TestCacheOnlyQuotaReadsNeverFallBackToProvider(t *testing.T) {
	now := time.Date(2026, 9, 13, 0, 0, 0, 0, time.UTC)
	readAt := now
	path := filepath.Join(t.TempDir(), "snapshot.json")
	host := newQuotaHost()
	m := &Monitor{cfg: config.Config{QuotaCachePath: path}, quotaHost: host, now: func() time.Time { return readAt }}
	entry := protocol.HostAuthFileEntry{Provider: "claude", AuthIndex: "one"}
	if _, err := m.quotaReader()(context.Background(), entry, now); err == nil {
		t.Fatal("missing cache accepted")
	}
	writeQuotaSnapshot(t, path, now, map[string]quotaclient.Entry{
		"claude:one": {Provider: "claude", AuthIndex: "one", Percent: 95, ResetAt: now.Add(time.Hour), ObservedAt: now.Add(-time.Minute)},
	})
	read := m.quotaReader()
	for i := 0; i < 10; i++ {
		observation, err := read(context.Background(), entry, now)
		if err != nil || observation.Percent != 95 || !observation.ObservedAt.Equal(now.Add(-time.Minute)) {
			t.Fatalf("%+v %v", observation, err)
		}
	}
	readAt = now.Add(29 * time.Minute)
	if _, err := m.quotaReader()(t.Context(), entry, now); err != nil {
		t.Fatalf("entry exactly 30 minutes old rejected: %v", err)
	}
	readAt = now.Add(30 * time.Minute)
	if _, err := m.quotaReader()(t.Context(), entry, now); err == nil {
		t.Fatal("31-minute-old cache accepted before reset")
	}
	readAt = now.Add(time.Hour)
	writeQuotaSnapshot(t, path, readAt, map[string]quotaclient.Entry{
		"claude:one": {Provider: "claude", AuthIndex: "one", Percent: 95, ResetAt: readAt, ObservedAt: readAt.Add(-time.Minute)},
	})
	if _, err := m.quotaReader()(context.Background(), entry, now); err == nil {
		t.Fatal("expired cache accepted at reset")
	}
	if host.authCalls != 0 || host.requestCount() != 0 {
		t.Fatal("cache-only consumer accessed provider credentials or HTTP")
	}
}

func TestQuotaReaderReopensBetweenPolls(t *testing.T) {
	path := filepath.Join(t.TempDir(), "snapshot.json")
	host := newQuotaHost()
	now := time.Date(2026, 9, 13, 0, 0, 0, 0, time.UTC)
	samples := 0
	m := &Monitor{cfg: config.Config{QuotaCachePath: path}, quotaHost: host, now: func() time.Time {
		samples++
		return now
	}}
	entry := func(id string) protocol.HostAuthFileEntry {
		return protocol.HostAuthFileEntry{Provider: "claude", AuthIndex: id}
	}
	write := func(pct float64) {
		t.Helper()
		writeQuotaSnapshot(t, path, now, map[string]quotaclient.Entry{
			"claude:one":    {Provider: "claude", AuthIndex: "one", Percent: pct, ObservedAt: now},
			"claude:two":    {Provider: "claude", AuthIndex: "two", Percent: pct, ObservedAt: now},
			"claude:stale":  {Provider: "claude", AuthIndex: "stale", ObservedAt: now.Add(-time.Hour)},
			"claude:failed": {Provider: "claude", AuthIndex: "failed", ObservedAt: now, LastError: "unavailable"},
		})
	}
	first := m.quotaReader()
	if samples != 0 {
		t.Fatal("read the snapshot before selecting any account")
	}
	write(15) // a reader with no eligible targets hasn't loaded the missing file
	if got, err := first(t.Context(), entry("one"), now); err != nil || got.Percent != 15 {
		t.Fatalf("initial %+v %v", got, err)
	}
	write(40)
	if got, err := first(t.Context(), entry("two"), now); err != nil || got.Percent != 15 {
		t.Fatalf("mixed snapshots %+v %v", got, err)
	}
	for _, id := range []string{"stale", "failed", "missing"} {
		if _, err := first(t.Context(), entry(id), now); err == nil {
			t.Fatalf("accepted %s entry", id)
		}
	}
	if got, err := m.quotaReader()(t.Context(), entry("one"), now); err != nil || got.Percent != 40 {
		t.Fatalf("next poll %+v %v", got, err)
	}
	if samples != 2 {
		t.Errorf("sampled the clock %d times for two snapshots", samples)
	}
	if host.authCalls != 0 || host.requestCount() != 0 {
		t.Fatal("cache-only poll called the provider")
	}
}

func writeQuotaSnapshot(t *testing.T, path string, at time.Time, entries map[string]quotaclient.Entry) {
	t.Helper()
	raw, err := json.Marshal(quotaclient.Snapshot{Schema: 1, WrittenAt: at, ProviderCooldown: map[string]time.Time{}, Entries: entries})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
}

type publishingQuotaHost struct {
	*quotaFakeHost
	afterList func()
}

func (h *publishingQuotaHost) ListAuth(ctx context.Context) ([]protocol.HostAuthFileEntry, error) {
	roster, err := h.quotaFakeHost.ListAuth(ctx)
	if h.afterList != nil {
		h.afterList()
	}
	return roster, err
}

func TestCachePollChecksFreshnessOnceAfterLoading(t *testing.T) {
	host := &publishingQuotaHost{quotaFakeHost: newQuotaHost()}
	for _, id := range []string{"new", "old", "boundary"} {
		row := oauthEntry(id, "claude", id+"@example.com", "active", "", false)
		host.roster = append(host.roster, row)
		host.runtime[id] = row
	}
	path := filepath.Join(t.TempDir(), "snapshot.json")
	m := newQuotaMonitor(t, host, newMockPushover(t), func(cfg *config.Config) { cfg.QuotaCachePath = path })
	start := weekReset.Add(-time.Hour)
	readAt := start.Add(2 * time.Second)
	m.now = func() time.Time { return start }
	if err := m.Reconcile(t.Context(), "scan"); err != nil {
		t.Fatal(err)
	}
	var samples atomic.Int32
	host.afterList = func() {
		writeQuotaSnapshot(t, path, readAt, map[string]quotaclient.Entry{
			"claude:new":      {Provider: "claude", AuthIndex: "new", Percent: 42, ObservedAt: start.Add(time.Second)},
			"claude:old":      {Provider: "claude", AuthIndex: "old", Percent: 42, ObservedAt: start.Add(-30 * time.Minute)},
			"claude:boundary": {Provider: "claude", AuthIndex: "boundary", Percent: 42, ObservedAt: readAt.Add(-30 * time.Minute)},
		})
		m.now = func() time.Time {
			// Sampling before Load would lose the file. A second sample
			// would move the boundary account out of the freshness window.
			if samples.Add(1) == 1 {
				if err := os.Remove(path); err != nil {
					t.Error(err)
				}
				return readAt
			}
			return readAt.Add(time.Second)
		}
	}
	pollQuota(t, t.Context(), m)
	rows := m.Snapshot().Accounts
	for _, row := range rows {
		q := row.Quota
		if row.AuthIndex == "old" {
			if q == nil || q.Percent != nil || q.LastError == "" {
				t.Errorf("expired reading accepted: %+v", q)
			}
		} else if q == nil || q.Percent == nil || *q.Percent != 42 || q.LastError != "" {
			t.Errorf("eligible %s reading rejected: %+v", row.AuthIndex, q)
		}
	}
	if len(rows) != 3 || samples.Load() != 1 || host.authCalls != 0 || host.requestCount() != 0 {
		t.Fatalf("rows=%d clock samples=%d auth=%d provider=%d", len(rows), samples.Load(), host.authCalls, host.requestCount())
	}
}

func TestCacheRestorePreservesEligibleFirstReadings(t *testing.T) {
	host := newQuotaHost()
	host.set(oauthEntry("one", "claude", "a@example.com", "active", "", false))
	mock := newMockPushover(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "snapshot.json")
	configure := func(cfg *config.Config) {
		cfg.QuotaCachePath = path
		cfg.StateFile = filepath.Join(dir, "state.ahp")
	}
	beforeSave := time.Now().UTC().Add(-time.Minute)
	m := newQuotaMonitor(t, host, mock, configure)
	if err := m.Reconcile(t.Context(), "first"); err != nil {
		t.Fatal(err)
	}
	m.Stop()
	afterSave := time.Now().UTC().Add(time.Second)
	now := afterSave.Add(time.Minute)
	m = newQuotaMonitor(t, host, mock, configure)
	m.now = func() time.Time { return now }
	if err := m.Reconcile(t.Context(), "restored"); err != nil {
		t.Fatal(err)
	}
	// The known account can still use a reading from before the save.
	// The new one has evidence after that save, before this process's scans.
	second := oauthEntry("two", "claude", "b@example.com", "active", "", false)
	host.roster = append(host.roster, second)
	host.runtime[second.AuthIndex] = second
	entries := map[string]quotaclient.Entry{
		"claude:one": {Provider: "claude", AuthIndex: "one", ObservedAt: beforeSave, Percent: 20},
		"claude:two": {Provider: "claude", AuthIndex: "two", ObservedAt: afterSave, Percent: 30},
	}
	writeQuotaSnapshot(t, path, now, entries)
	reconcileAndPoll(t, t.Context(), m)
	rows := m.Snapshot().Accounts
	if len(rows) != 2 || host.authCalls != 0 || host.requestCount() != 0 || mock.count() != 0 {
		t.Fatalf("rows=%d auth=%d provider=%d messages=%d", len(rows), host.authCalls, host.requestCount(), mock.count())
	}
	for _, row := range rows {
		want := entries[quotaclient.Key(row.Provider, row.AuthIndex)]
		if q := row.Quota; q == nil || q.Percent == nil || *q.Percent != want.Percent || !q.ObservedAt.Equal(want.ObservedAt) || q.LastError != "" {
			t.Errorf("eligible reading for %s rejected: %+v", row.AuthIndex, q)
		}
	}
}

func TestCacheWaitsForNewObservationWhenAccountsMove(t *testing.T) {
	for _, change := range []struct {
		name                   string
		before, between, after []string // identity at each auth index
		restartBeforePoll      bool
		restartWhileVacant     bool
		removedFor             time.Duration
		failRuntime            bool
	}{
		{name: "replace", before: []string{"a"}, after: []string{"b"}},
		{name: "replace then restart", before: []string{"a"}, after: []string{"b"}, restartBeforePoll: true},
		{name: "swap", before: []string{"a", "b"}, after: []string{"b", "a"}},
		{name: "move", before: []string{"a"}, after: []string{"", "a"}},
		{name: "move during runtime error", before: []string{"a"}, after: []string{"", "a"}, restartBeforePoll: true, failRuntime: true},
		{name: "reuse vacated index", before: []string{"a"}, between: []string{"", "a"}, after: []string{"b", "a"}},
		{name: "restart while vacant", before: []string{"a"}, between: []string{"", "a"}, after: []string{"b", "a"}, restartWhileVacant: true},
		{name: "move to expired removed index", before: []string{"a", "c"}, between: []string{"a"}, after: []string{"", "a"}, removedFor: 35 * time.Minute},
		{name: "replace retained removed account", before: []string{"c"}, between: []string{}, after: []string{"d"}, removedFor: 35 * time.Minute},
	} {
		t.Run(change.name, func(t *testing.T) {
			host := newQuotaHost()
			mock := newMockPushover(t)
			now := weekReset.Add(-time.Hour)
			dir := t.TempDir()
			path := filepath.Join(dir, "snapshot.json")
			start := func() *Monitor {
				m := newQuotaMonitor(t, host, mock, func(cfg *config.Config) {
					cfg.QuotaCachePath = path
					cfg.StateFile = filepath.Join(dir, "state.ahp")
				})
				m.now = func() time.Time { return now }
				return m
			}
			m := start()
			scan := func(ids []string) {
				t.Helper()
				host.roster = nil
				for i, id := range ids {
					if id != "" {
						entry := oauthEntry(strconv.Itoa(i), "claude", id+"@example.com", "active", "", false)
						host.roster = append(host.roster, entry)
						host.runtime[entry.AuthIndex] = entry
					}
				}
				if err := m.Reconcile(t.Context(), "scan"); (err != nil) != (len(host.runtimeErr) != 0) {
					t.Fatalf("runtime errors=%v, reconcile=%v", host.runtimeErr, err)
				}
			}
			cache := func(at time.Time, percent float64) {
				t.Helper()
				entries := map[string]quotaclient.Entry{}
				for i := range change.after {
					index := strconv.Itoa(i)
					entries["claude:"+index] = quotaclient.Entry{Provider: "claude", AuthIndex: index, ObservedAt: at, Percent: percent, ResetAt: weekReset}
				}
				writeQuotaSnapshot(t, path, now, entries)
			}
			assertWaiting := func() {
				t.Helper()
				pollQuota(t, t.Context(), m)
				waitForDeliveries(t, m)
				status := m.Snapshot()
				if len(status.Accounts) != len(host.roster) || mock.count() != 0 || status.LastQuotaPollError == "" {
					t.Fatalf("stale cache after reassignment: accounts=%+v error=%q sends=%d", status.Accounts, status.LastQuotaPollError, mock.count())
				}
				for _, row := range status.Accounts {
					if q := row.Quota; q == nil || q.Percent != nil || q.LastError == "" || !q.LastPollAt.Equal(now) {
						t.Fatalf("expected a pending read for %s, got %+v", row.Label, q)
					}
				}
			}
			scan(change.before)
			now = now.Add(time.Minute)
			old := now
			cache(old, 100)
			now = now.Add(time.Minute)
			if change.between != nil {
				scan(change.between)
				if change.restartWhileVacant {
					m.Stop()
					m = start()
					scan(change.between)
					now = now.Add(time.Minute)
				}
				if change.removedFor != 0 {
					now = now.Add(change.removedFor)
					old = now.Add(-5 * time.Minute)
					cache(old, 100)
				}
			}
			if change.failRuntime {
				host.runtimeErr["1"] = context.DeadlineExceeded
			}
			scan(change.after)
			delete(host.runtimeErr, "1")
			// A restart can happen before the first quota poll or while
			// waiting for the cache to refresh.
			if change.restartBeforePoll {
				m.Stop()
				m = start()
				scan(change.after)
			}
			assertWaiting()
			m.Stop()
			m = start()
			scan(change.after)
			assertWaiting()

			// A later scan of the same roster must not move the boundary.
			now = now.Add(time.Minute)
			cache(now, 96)
			now = now.Add(time.Minute)
			scan(change.after)
			pollQuota(t, t.Context(), m)
			waitForDeliveries(t, m)
			for _, row := range m.Snapshot().Accounts {
				if q := row.Quota; q == nil || q.Percent == nil || *q.Percent != 96 || q.LastError != "" || q.WarningSentAt.IsZero() {
					t.Fatalf("fresh cache not applied to %s: %+v", row.Label, q)
				}
			}
			m.Stop()
			m = start()
			cache(old, 100)
			scan(change.after)
			pollQuota(t, t.Context(), m)
			waitForDeliveries(t, m)
			for _, row := range m.Snapshot().Accounts {
				if q := row.Quota; q == nil || q.Percent == nil || *q.Percent != 96 || q.LastError == "" || !q.ExhaustedSentAt.IsZero() {
					t.Fatalf("older cache replay overwrote %s: %+v", row.Label, q)
				}
			}
			if mock.count() != len(host.roster) || host.authCalls != 0 || host.requestCount() != 0 {
				t.Fatalf("sends=%d auth=%d provider=%d", mock.count(), host.authCalls, host.requestCount())
			}
		})
	}
}

func BenchmarkCacheOnlyPoll(b *testing.B) {
	path := filepath.Join(b.TempDir(), "snapshot.json")
	now := time.Now().UTC()
	snapshot := quotaclient.Snapshot{Schema: 1, ProviderCooldown: map[string]time.Time{}, Entries: map[string]quotaclient.Entry{}}
	var targets []protocol.HostAuthFileEntry
	for i := range 100 {
		id := strconv.Itoa(i)
		snapshot.Entries["claude:"+id] = quotaclient.Entry{Provider: "claude", AuthIndex: id, Percent: 25, ObservedAt: now}
		targets = append(targets, protocol.HostAuthFileEntry{Provider: "claude", AuthIndex: id})
	}
	raw, err := json.Marshal(snapshot)
	if err != nil {
		b.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		b.Fatal(err)
	}
	m := &Monitor{cfg: config.Config{QuotaCachePath: path}, now: func() time.Time { return now }}
	b.Run("per-account", func(b *testing.B) {
		for b.Loop() {
			for _, entry := range targets {
				if _, err := quotaclient.ReadFresh(path, entry.Provider, entry.AuthIndex, now, 30*time.Minute); err != nil {
					b.Fatal(err)
				}
			}
		}
	})
	b.Run("per-poll", func(b *testing.B) {
		for b.Loop() {
			read := m.quotaReader()
			for _, entry := range targets {
				if _, err := read(b.Context(), entry, now); err != nil {
					b.Fatal(err)
				}
			}
		}
	})
}
