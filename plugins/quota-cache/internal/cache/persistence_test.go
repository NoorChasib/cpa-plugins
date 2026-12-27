package cache

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/client"
)

// Move the directory containing the writer's lock out of reach until the
// test restores it. This fails CreateTemp even if the tests run as root.
func interruptStorage(t *testing.T, path string) func() {
	t.Helper()
	dir := filepath.Dir(path)
	move := func(from, to string) {
		t.Helper()
		if err := os.Rename(from, to); err != nil {
			t.Fatal(err)
		}
	}
	move(dir, dir+".offline")
	return func() { move(dir+".offline", dir) }
}

func TestRetryFailedSnapshot(t *testing.T) {
	t.Run("prune", func(t *testing.T) {
		c, f, opts := fixture(t)
		step(t, c, f.now)
		f.accounts = nil
		restore := interruptStorage(t, opts.Path)
		now := f.now.Add(opts.Spacing)
		if err := c.Step(t.Context(), now); err == nil {
			t.Fatal("prune succeeded without storage")
		}
		restore()
		if _, err := client.ReadFresh(opts.Path, "claude", "one", now, opts.Interval); err != nil {
			t.Fatal("expected old snapshot before retry", err)
		}
		step(t, c, now.Add(time.Second))
		if got := load(t, opts.Path); len(got.Entries) != 0 || c.unsaved {
			t.Fatalf("unchanged scan failed to publish prune: %+v", got)
		}
		if _, err := client.ReadFresh(opts.Path, "claude", "one", now, opts.Interval); !errors.Is(err, client.ErrUnavailable) {
			t.Fatal("removed account still readable", err)
		}
	})
	t.Run("waiting for roster", func(t *testing.T) {
		c, f, opts := fixture(t)
		f.listErr = ErrRosterNotReady
		restore := interruptStorage(t, opts.Path)
		if err := c.Step(t.Context(), f.now); err == nil || errors.Is(err, ErrRosterNotReady) {
			t.Fatalf("missing write error: %v", err)
		}
		restore()
		next := f.now.Add(opts.Spacing)
		if err := c.Step(t.Context(), next); !errors.Is(err, ErrRosterNotReady) {
			t.Fatal(err)
		}
		if got := load(t, opts.Path); !got.WrittenAt.Equal(next) || len(got.Entries) != 0 {
			t.Fatalf("first write was lost: %+v", got)
		}
	})
	t.Run("poll result", func(t *testing.T) {
		c, f, opts := fixture(t)
		var restore func()
		c.fetcher = &creditFetcher{accounts: f.accounts, result: func(Account) (Observation, error) {
			restore = interruptStorage(t, opts.Path)
			return Observation{ObservedAt: f.now, Percent: 73}, nil
		}}
		if err := c.Step(t.Context(), f.now); err == nil || restore == nil {
			t.Fatal("expected failure after fetching")
		}
		restore()
		if got := load(t, opts.Path).Entries[client.Key("claude", "one")]; got.LastError != "refresh pending" {
			t.Fatal("missing admitted poll", got)
		}
		step(t, c, f.now.Add(opts.Spacing))
		if got, err := client.ReadFresh(opts.Path, "claude", "one", f.now.Add(opts.Spacing), opts.Interval); err != nil || got.Percent != 73 {
			t.Fatal("result not republished", got, err)
		}
	})
}

func TestFailedAdmissionPreservesRoundAndSlot(t *testing.T) {
	c, f, opts := fixture(t)
	step(t, c, f.now)
	key := client.Key("claude", "one")
	now := f.now.Add(opts.Spacing)
	if !c.RequestRound(key, now) {
		t.Fatal("round rejected")
	}
	target, slot := c.data.Entries[key], c.NextRequest()
	restore := interruptStorage(t, opts.Path)
	if err := c.Step(t.Context(), now); err == nil {
		t.Fatal("admission succeeded without storage")
	}
	restore()
	if f.calls != 1 || c.RoundRemaining() != 1 || c.NextRequest() != slot || c.data.Entries[key].NextAttempt != target.NextAttempt || c.data.Entries[key].LastError != "" {
		t.Fatalf("admission consumed: calls=%d remaining=%d next=%s entry=%+v", f.calls, c.RoundRemaining(), c.NextRequest(), c.data.Entries[key])
	}
	step(t, c, now)
	step(t, c, now.Add(opts.Spacing))
	if f.calls != 2 || c.RoundRemaining() != 0 || load(t, opts.Path).Totals.Attempts != 2 {
		t.Fatal("expected one poll at recovered slot")
	}
}

func TestFailedScheduleCanBeCanceled(t *testing.T) {
	c, f, opts := fixture(t)
	step(t, c, f.now)
	key := client.Key("claude", "one")
	want := load(t, opts.Path).Entries[key].NextAttempt
	restore := interruptStorage(t, opts.Path)
	c.SetSchedule(time.Minute, opts.Spacing)
	err := c.Step(t.Context(), f.now.Add(opts.Spacing))
	restore()
	if err == nil {
		t.Fatal("schedule succeeded without storage")
	}
	c.SetSchedule(opts.Interval, opts.Spacing)
	step(t, c, f.now.Add(2*opts.Spacing))
	got := load(t, opts.Path).Entries[key].NextAttempt
	step(t, c, f.now.Add(time.Minute))
	if !got.Equal(want) || f.calls != 1 {
		t.Fatalf("canceled shorter interval: next=%s, want %s, calls=%d, want 1", got, want, f.calls)
	}
	step(t, c, want)
	if f.calls != 2 {
		t.Fatalf("original interval expired: calls=%d, want 2", f.calls)
	}
}

func TestFailedScheduleKeepsPendingPollAndBackoff(t *testing.T) {
	c, f, opts := fixture(t)
	f.accounts = append(f.accounts, Account{Provider: "codex", AuthIndex: "two"})
	f.failures = map[string]error{"two": RateLimited{}}
	step(t, c, f.now)
	step(t, c, f.now.Add(opts.Spacing))
	before := load(t, opts.Path)
	now := before.NextRequest
	if !c.RequestPoll(client.Key("claude", "one"), now) {
		t.Fatal("targeted poll rejected")
	}
	restore := interruptStorage(t, opts.Path)
	c.SetSchedule(30*time.Minute, time.Minute)
	err := c.Step(t.Context(), now)
	restore()
	if err == nil {
		t.Fatal("schedule succeeded without storage")
	}
	c.SetSchedule(opts.Interval, opts.Spacing)
	step(t, c, now)
	after := load(t, opts.Path)
	key := client.Key("codex", "two")
	if f.calls != 3 || !after.Entries[client.Key("claude", "one")].LastAttempt.Equal(now) ||
		!after.NextRequest.Equal(now.Add(opts.Spacing)) || !after.Entries[key].NextAttempt.Equal(before.Entries[key].NextAttempt) ||
		!after.ProviderCooldown["codex"].Equal(before.ProviderCooldown["codex"]) || after.Totals.RateLimits != 1 {
		t.Fatalf("canceled schedule lost a poll or changed backoff: calls=%d, snapshot=%+v", f.calls, after)
	}
}
