package monitor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/account-health-pushover/internal/config"
	"github.com/NoorChasib/cpa-plugins/plugins/account-health-pushover/internal/health"
	"github.com/NoorChasib/cpa-plugins/plugins/account-health-pushover/internal/state"
)

func writeFixture(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}

func requireContents(t *testing.T, path, contents string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil || string(got) != contents {
		t.Errorf("%s was removed or changed, read error %v", filepath.Base(path), err)
	}
}

func TestCustomStateNeverMigratesNeighbors(t *testing.T) {
	for _, name := range []string{"health.ahp", state.FileName, state.DefaultPath("other")} {
		t.Run(name, func(t *testing.T) {
			host := newQuotaHost()
			root := t.TempDir()
			entry := oauthEntry("one", "claude", "a@example.com", "active", "", false)
			entry.Path = filepath.Join(root, "auth", "one.json")
			host.set(entry)
			target := filepath.Join(root, name)
			dir := filepath.Dir(target)
			legacy := filepath.Join(dir, state.LegacyFileName)
			marker := filepath.Join(dir, ".plugin-state", "other", "marker")
			const unrelated = `{"owner":"other"}`
			writeFixture(t, legacy, unrelated)
			writeFixture(t, marker, "preserve")
			// A valid Account Health document in a different tree is also off limits.
			nested := filepath.Join(filepath.Dir(state.DefaultPath(dir)), state.LegacyFileName)
			const other = `{"version":1,"accounts":{"claude:unrelated":{"health":"healthy"}}}`
			writeFixture(t, nested, other)
			m := newTestMonitor(t, host.fakeHost, newMockPushover(t), target)
			if err := m.Reconcile(t.Context(), "custom"); err != nil {
				t.Fatal(err)
			}
			m.Stop()
			requireContents(t, legacy, unrelated)
			requireContents(t, marker, "preserve")
			requireContents(t, nested, other)
			disk, err := (state.Store{Path: target}).Load()
			if err != nil || len(disk.Accounts) != 1 || disk.Accounts["claude:one"] == nil {
				t.Fatalf("fresh custom state contains unexpected accounts, count=%d err=%v", len(disk.Accounts), err)
			}
		})
	}
}

func TestDeepMigrationKeepsNewestIncidentAcrossRestart(t *testing.T) {
	host := newQuotaHost()
	dir := t.TempDir()
	entry := oauthEntry("one", "claude", "a@example.com", "error", "unauthorized", true)
	entry.Path = filepath.Join(dir, "one.json")
	host.set(entry)
	mock := newMockPushover(t)
	target := state.DefaultPath(dir)
	base := filepath.Dir(target)
	marker := filepath.Join(base, ".plugin-state", "other", "marker")
	writeFixture(t, marker, "preserve")
	now := time.Now().UTC()
	for depth := range 33 {
		dir = filepath.Dir(state.DefaultPath(dir))
		path := filepath.Join(dir, state.LegacyFileName)
		data := state.NewData()
		data.Accounts["claude:one"] = &state.Account{
			Provider: "claude", AuthIndex: "one", Health: health.ReauthRequired,
			IncidentGeneration: uint64(depth + 1), AlertSent: depth == 32, LastAlertAt: now,
		}
		if err := (state.Store{Path: path}).Save(data); err != nil {
			t.Fatal(err)
		}
		mt := now.Add(time.Duration(depth-32) * time.Minute)
		if err := os.Chtimes(path, mt, mt); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		m := newTestMonitor(t, host.fakeHost, mock, "")
		if err := m.Reconcile(t.Context(), "startup"); err != nil {
			t.Fatal(err)
		}
		m.Stop()
		disk, err := (state.Store{Path: target}).Load()
		account := disk.Accounts["claude:one"]
		if err != nil || account == nil || account.IncidentGeneration != 33 || !account.AlertSent || mock.count() != 0 {
			t.Fatalf("newest incident lost: account=%+v err=%v sends=%d", account, err, mock.count())
		}
	}
	requireContents(t, marker, "preserve")
	if _, err := os.Lstat(filepath.Join(base, ".plugin-state", "account-health-pushover")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("migrated descendants remain, stat error %v", err)
	}
}

func TestIncompleteLegacyMigrationLeavesRetryPossible(t *testing.T) {
	for _, problem := range []string{"unknown", "future", "not-a-directory", "symlink"} {
		t.Run(problem, func(t *testing.T) {
			host := newQuotaHost()
			dir := t.TempDir()
			entry := oauthEntry("one", "claude", "a@example.com", "active", "", false)
			entry.Path = filepath.Join(dir, "one.json")
			host.set(entry)
			target := state.DefaultPath(dir)
			base := filepath.Dir(target)
			old := filepath.Join(base, state.LegacyFileName)
			const valid = `{"version":1,"accounts":{"claude:one":{"incident_generation":9,"health":"healthy"}}}`
			writeFixture(t, old, valid)
			path := filepath.Join(filepath.Dir(state.DefaultPath(base)), state.LegacyFileName)
			switch problem {
			case "unknown":
				writeFixture(t, path, `{"owner":"other"}`)
			case "future":
				writeFixture(t, path, `{"version":2,"accounts":{}}`)
			case "not-a-directory":
				path = filepath.Join(base, ".plugin-state")
				writeFixture(t, path, "other")
			case "symlink":
				path = filepath.Join(base, ".plugin-state")
				if err := os.Symlink(".plugin-state", path); err != nil {
					t.Skipf("symlinks unavailable: %v", err)
				}
			}
			mock := newMockPushover(t)
			m := newTestMonitor(t, host.fakeHost, mock, "")
			if err := m.Reconcile(t.Context(), "incomplete"); err != nil {
				t.Fatal(err)
			}
			m.Stop()
			if got := m.Snapshot().StateFileHealth; got != "load_error_in_memory_only" {
				t.Errorf("state health=%s", got)
			}
			if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("partial migration blocked retry, stat error %v", err)
			}
			requireContents(t, old, valid)
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			restarted := newTestMonitor(t, host.fakeHost, mock, "")
			if err := restarted.Reconcile(t.Context(), "retry"); err != nil {
				t.Fatal(err)
			}
			restarted.Stop()
			data, err := (state.Store{Path: target}).Load()
			if account := data.Accounts["claude:one"]; err != nil || account == nil || account.IncidentGeneration != 9 {
				t.Fatalf("retry did not recover legacy incident: account=%+v err=%v", account, err)
			}
		})
	}
}

func TestFailedLoadStaysInMemoryThroughCallbacksQuotaAndRetirement(t *testing.T) {
	for name, contents := range map[string]string{
		"malformed": `{"version":1,"accounts":`, "future": `{"version":2,"accounts":{}}`, "unrecognized": `{"owner":"other"}`,
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), state.FileName)
			writeFixture(t, path, contents)
			host := newQuotaHost()
			host.set(oauthEntry("one", "claude", "a@example.com", "error", "unauthorized", true))
			host.setQuota("one", 100, weekReset)
			mock := newMockPushover(t)
			m := newQuotaMonitor(t, host, mock, func(cfg *config.Config) { cfg.StateFile = path })
			for range 2 {
				if err := m.Reconcile(t.Context(), "health"); err != nil {
					t.Fatal(err)
				}
				waitForDeliveries(t, m)
				requireContents(t, path, contents)
				if err := m.PollQuota(t.Context(), "usage"); err != nil {
					t.Fatal(err)
				}
				waitForDeliveries(t, m)
				status := m.Snapshot()
				if status.StateFileHealth != "load_error_in_memory_only" || len(status.Accounts) != 1 || status.Accounts[0].LastAlertAt.IsZero() || status.Accounts[0].Quota == nil || status.Accounts[0].Quota.ExhaustedSentAt.IsZero() || mock.count() != 2 {
					t.Errorf("state health=%s rows=%d sends=%d", status.StateFileHealth, len(status.Accounts), mock.count())
				}
				requireContents(t, path, contents)
			}
			m.rollbackPending.Store(true)
			m.Stop()
			requireContents(t, path, contents)
		})
	}
}

func TestStateReadPermissionErrorDoesNotAuthorizeReplacement(t *testing.T) {
	dir := t.TempDir()
	target := state.DefaultPath(dir)
	const original = `{"version":1,"accounts":{"claude:hidden":{"incident_generation":7}}}`
	writeFixture(t, target, original)
	if err := os.Chmod(target, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadFile(target); !errors.Is(err, os.ErrPermission) {
		t.Skip("filesystem permits reading a mode-000 file")
	}
	host := newQuotaHost()
	entry := oauthEntry("one", "claude", "a@example.com", "active", "", false)
	entry.Path = filepath.Join(dir, "one.json")
	host.set(entry)
	m := newTestMonitor(t, host.fakeHost, newMockPushover(t), "")
	if err := m.Reconcile(t.Context(), "unreadable"); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(target, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := m.Reconcile(t.Context(), "later"); err != nil {
		t.Fatal(err)
	}
	m.Stop()
	requireContents(t, target, original)
	if got := m.Snapshot().StateFileHealth; got != "load_error_in_memory_only" {
		t.Fatalf("state health=%s", got)
	}
}

func TestCanceledStateClaimCanRetryWithoutWriting(t *testing.T) {
	path := filepath.Join(t.TempDir(), state.FileName)
	m := newTestMonitor(t, &fakeHost{}, newMockPushover(t), path)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := m.ensureStateLoaded(ctx, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("claim error=%v", err)
	}
	if m.stateLoaded || m.stateWritable || m.Snapshot().StateFileHealth != "writer_claim_wait_timeout" {
		t.Fatal("canceled claim was treated as a successful load")
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("state written during canceled claim: %v", err)
	}
	if err := m.Reconcile(t.Context(), "retry"); err != nil {
		t.Fatal(err)
	}
	if !m.stateWritable || m.Snapshot().StateFileHealth != "healthy" {
		t.Fatal("state claim did not recover")
	}
}
