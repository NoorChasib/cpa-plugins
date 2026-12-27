package warmup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/client"
)

func noLogins(context.Context) ([]Identity, error) { return nil, nil }

func TestUnresolvedGuardSurvivesUnknownOrExcludedLogin(t *testing.T) {
	for _, mode := range []string{"email temporarily missing", "first email while excluded"} {
		t.Run(mode, func(t *testing.T) {
			calls := 0
			m, now, path := fixture(t, RunnerFunc(func(context.Context, Options, Identity) error { calls++; return nil }))
			named := m.roster
			anonymous := func(context.Context) ([]Identity, error) { return []Identity{{AuthIndex: accountA}}, nil }
			opts := m.opts
			if mode == "first email while excluded" {
				m.roster = anonymous
				if err := opts.SetAllowlist("other@example.com"); err != nil {
					t.Fatal(err)
				}
			}
			m.Step(t.Context(), now)
			if mode == "first email while excluded" {
				excluded := New(path, opts, m.runner, named, nil)
				excluded.Step(t.Context(), now.Add(6*time.Hour))
			} else {
				m.roster = anonymous
				duplicateSnapshot(t, path, now.Add(time.Minute), accountA)
				m.Step(t.Context(), now.Add(time.Minute))
			}
			for i := 1; i <= 2; i++ {
				at := now.Add(6*time.Hour + time.Duration(i)*time.Minute)
				writeSnapshot(t, path, at, idle(at))
				m = New(path, m.opts, m.runner, named, nil)
				m.Step(t.Context(), at)
			}
			if a := m.Status(now).Accounts; calls != 1 || len(a) != 1 || a[0].Error != "unconfirmed" || !a[0].LastSuccess.IsZero() {
				t.Fatalf("identity transition cleared the wrong attempt: calls=%d %+v", calls, a)
			}
		})
	}
}

// Each of three slots can vanish, switch to one of the original logins
// or a new login, or lose its identity. Exercise both sides of each
// five-hour deadline, including chained moves and multiple replacements.
func TestRosterMovesConserveUnresolvedAttempts(t *testing.T) {
	now := time.Unix(1800000000, 0).UTC()
	const slots = 3
	ids := [slots]string{accountA, accountB, "0000000000000003"}
	emails := [...]string{"", "one@example.com", "two@example.com", "three@example.com", "other@example.com", ""}
	for pattern := range len(emails) * len(emails) * len(emails) {
		for elapsed := range 1 << slots {
			m := &Manager{opts: Defaults(), accounts: map[string]client.WarmupAccount{}, quotaAfter: map[string]time.Time{}}
			before := attemptsByIdentity{}
			var roster []Identity
			assignment := pattern
			for i, id := range ids {
				hash := guardHash(Identity{Email: emails[i+1]}, "", true)
				deadline := now.Add(time.Hour)
				if elapsed&(1<<i) != 0 {
					deadline = now.Add(-time.Hour)
				}
				a := client.WarmupAccount{AuthIndex: id, IdentityHash: hash, LastAttempt: deadline.Add(-5 * time.Hour), NextAttempt: deadline}
				m.accounts[id], before[hash] = a, a
				if index := assignment % len(emails); index != 0 {
					roster = append(roster, Identity{AuthIndex: id, Email: emails[index]})
				}
				assignment /= len(emails)
			}
			m.reconcileRosterLocked(roster, maps.Clone(before), now)
			for _, a := range m.accounts {
				if prev, ok := before[a.IdentityHash]; ok && a.LastAttempt.Equal(prev.LastAttempt) && needsConfirmation(a) && !a.NextAttempt.Before(prev.NextAttempt) {
					delete(before, a.IdentityHash)
				}
			}
			if len(before) != 0 {
				t.Fatalf("assignment=%d elapsed=%d lost %d guards", pattern, elapsed, len(before))
			}
		}
	}
}

func TestExcludedLoginWithNoNewIdentityCannotUseOldQuota(t *testing.T) {
	calls := 0
	m, now, path := fixture(t, RunnerFunc(func(context.Context, Options, Identity) error { calls++; return nil }))
	original := m.opts
	if err := m.opts.SetAllowlist("other@example.com"); err != nil {
		t.Fatal(err)
	}
	m.Step(t.Context(), now)
	blank := func(context.Context) ([]Identity, error) { return []Identity{{AuthIndex: accountA}}, nil }
	m = New(path, original, m.runner, blank, nil)
	m.Step(t.Context(), now.Add(time.Minute))
	if calls != 0 {
		t.Fatal("reused an excluded account's quota")
	}
	fresh := now.Add(2 * time.Minute)
	writeSnapshot(t, path, fresh, idle(fresh))
	m.Step(t.Context(), fresh)
	if calls != 1 {
		t.Fatal("fresh poll did not restore eligibility")
	}
}

func TestNewlyIdentifiedLoginKeepsItsOwnUnansweredAttempt(t *testing.T) {
	for _, previous := range []string{"none", "setup", "confirmed"} {
		t.Run(previous, func(t *testing.T) {
			calls := 0
			m, now, path := fixture(t, RunnerFunc(func(context.Context, Options, Identity) error { calls++; return nil }))
			known := m.roster
			m.roster = func(context.Context) ([]Identity, error) { return []Identity{{AuthIndex: accountA}}, nil }
			m.Step(t.Context(), now)
			if previous != "none" {
				sibling := client.WarmupAccount{AuthIndex: accountB, IdentityHash: guardHash(Identity{Email: "one@example.com"}, "", true)}
				if previous == "setup" {
					sibling.LastAttempt, sibling.NextAttempt, sibling.Error = now.Add(time.Minute), now.Add(16*time.Minute), "account_unavailable"
				} else {
					sibling.LastAttempt, sibling.NextAttempt, sibling.LastSuccess = now.Add(-3*time.Hour), now.Add(-time.Hour), now.Add(-2*time.Hour)
				}
				m.accounts[accountB] = sibling
				if !m.saveLocked(now.Add(time.Minute)) {
					t.Fatal("save sibling")
				}
			}
			for i := range 2 {
				at := now.Add(6*time.Hour + time.Duration(i)*time.Minute)
				writeSnapshot(t, path, at, idle(at))
				m = New(path, m.opts, m.runner, known, nil)
				m.Step(t.Context(), at)
			}
			if a := m.Status(now).Accounts; calls != 1 || len(a) != 1 || a[0].Error != "unconfirmed" || !a[0].LastAttempt.Equal(now) {
				t.Fatalf("learning the identity permitted an automatic retry: %+v, calls=%d", a, calls)
			}
		})
	}
}

func TestDisappearedLoginRetainsOnlyUnresolvedOutcomes(t *testing.T) {
	for _, code := range []string{"account_unavailable", "request_failed", "outcome_unknown"} {
		t.Run(code, func(t *testing.T) {
			calls := 0
			m, now, path := fixture(t, RunnerFunc(func(context.Context, Options, Identity) error { calls++; return errors.New(code) }))
			m.Step(t.Context(), now)
			later := now.Add(6 * time.Hour)
			absent := New(path, m.opts, m.runner, noLogins, nil)
			absent.Step(t.Context(), later)
			state, err := client.LoadWarmup(path)
			if err != nil {
				t.Fatal(err)
			}
			if code != "outcome_unknown" {
				if len(state.Accounts) != 0 {
					t.Fatalf("expired %s guard persisted: %+v", code, state.Accounts)
				}
				return
			}
			if len(state.Accounts) != 1 || state.Accounts[0].Error != code {
				t.Fatalf("lost ambiguous outcome: %+v", state.Accounts)
			}
			m = New(path, m.opts, m.runner, m.roster, nil)
			for i := 1; i <= 2; i++ {
				at := later.Add(time.Duration(i) * time.Minute)
				writeSnapshot(t, path, at, idle(at))
				m.Step(t.Context(), at)
			}
			if a := m.Status(later).Accounts; calls != 1 || len(a) != 1 || a[0].Error != code {
				t.Fatalf("unknown response retried: %+v, calls=%d", a, calls)
			}
			m.WarmAll()
			m.Step(t.Context(), later.Add(3*time.Minute))
			if calls != 2 {
				t.Fatal("manual retry never ran")
			}
		})
	}
}

func TestUnidentifiedAttemptCannotDisplaceASubscriptionGuard(t *testing.T) {
	for _, mode := range []string{"short setup retry", "late setup retry", "confirmed other session"} {
		t.Run(mode, func(t *testing.T) {
			charges := 0
			m, now, path := fixture(t, RunnerFunc(func(_ context.Context, _ Options, id Identity) error {
				if id.AuthIndex == accountB && mode != "confirmed other session" {
					return errors.New("account_unavailable")
				}
				if id.AuthIndex == accountA {
					charges++
				}
				return nil
			}))
			m.roster = func(context.Context) ([]Identity, error) {
				return []Identity{{AuthIndex: accountA, Email: "one@example.com"}, {AuthIndex: accountB}}, nil
			}
			duplicateSnapshot(t, path, now, "")
			m.Step(t.Context(), now)
			m.Step(t.Context(), now.Add(m.opts.Spacing))
			at := now.Add(16 * time.Minute)
			if mode == "late setup retry" {
				at = now.Add(5*time.Hour + time.Minute)
			} else if mode == "confirmed other session" {
				duplicateSnapshot(t, path, now.Add(time.Minute), accountB)
				m.Step(t.Context(), now.Add(time.Minute))
				at = now.Add(62 * time.Minute)
			}
			for i := range 2 {
				tick := at.Add(time.Duration(i) * time.Minute)
				duplicateSnapshot(t, path, tick, "")
				m = New(path, m.opts, m.runner, duplicateRoster, nil)
				m.Step(t.Context(), tick)
				a := m.Status(tick).Accounts
				if charges != 1 || len(a) != 2 || !a[0].LastAttempt.Equal(now) || !a[0].NextAttempt.Equal(now.Add(5*time.Hour)) || !a[0].LastSuccess.IsZero() {
					t.Fatalf("another login displaced the original attempt: calls=%d %+v", charges, a)
				}
			}
		})
	}
}

func TestMissingSubscriptionKeepsOneManualOnlyGuard(t *testing.T) {
	for _, resolution := range []string{"manual", "confirmation"} {
		t.Run(resolution, func(t *testing.T) {
			calls := 0
			m, now, path := fixture(t, RunnerFunc(func(context.Context, Options, Identity) error { calls++; return nil }))
			m.roster = duplicateRoster
			duplicateSnapshot(t, path, now, "")
			m.Step(t.Context(), now)
			m.Step(t.Context(), now.Add(time.Minute))
			// One removal occurs before timeout, the other after. There
			// must be no need for a poll at the moment the guard expires.
			m.roster = noLogins
			m.Step(t.Context(), now.Add(2*time.Minute))
			later := now.Add(6 * time.Hour)
			m = New(path, m.opts, m.runner, noLogins, nil)
			m.Step(t.Context(), later)
			state, err := client.LoadWarmup(path)
			if err != nil || len(state.Accounts) != 1 {
				t.Fatalf("missing subscription must keep one guard: %+v %v", state, err)
			}
			guard := state.Accounts[0]
			if guard.State != "not_listed" || guard.IdentityHash == "" || guard.Error != "unconfirmed" || !guard.LastAttempt.Equal(now) {
				t.Fatalf("retained guard: %+v", guard)
			}
			if b, err := os.ReadFile(client.WarmupPath(path)); err != nil || bytes.Contains(b, []byte("@")) {
				t.Fatal("journal must use the existing hashed identity")
			}
			// A previously unseen physical login returns for the same subscription.
			login := func(context.Context) ([]Identity, error) {
				return []Identity{{AuthIndex: "0000000000000003", Email: " One@Example.com "}}, nil
			}
			visit := func(at time.Time, active bool) {
				e := idle(at)
				e.AuthIndex = "0000000000000003"
				if active {
					e.Windows[0].ResetAt = at.Add(time.Hour)
				}
				writeSnapshot(t, path, at, e)
				m = New(path, m.opts, m.runner, login, nil)
				m.Step(t.Context(), at)
			}
			visit(later.Add(time.Minute), false)
			at := later.Add(2 * time.Minute)
			visit(at, false)
			if a := m.Status(at).Accounts; calls != 1 || len(a) != 1 || a[0].Error != "unconfirmed" || !a[0].LastAttempt.Equal(now) {
				t.Fatalf("guard did not follow subscription: calls=%d %+v", calls, a)
			}
			if resolution == "manual" {
				if !m.WarmAll() {
					t.Fatal("explicit retry was refused")
				}
				m.Step(t.Context(), at.Add(time.Second))
				m.Step(t.Context(), at.Add(time.Minute))
			} else {
				visit(at.Add(time.Minute), true)
				if calls != 1 || !m.Status(at).Accounts[0].LastSuccess.Equal(at.Add(time.Minute)) {
					t.Fatal("live session did not resolve the old attempt")
				}
				visit(at.Add(62*time.Minute), false)
			}
			if calls != 2 {
				t.Fatalf("expected exactly one new attempt after %s, got %d calls", resolution, calls)
			}
		})
	}
}

func TestOldSessionCannotConfirmReturningSubscription(t *testing.T) {
	for _, sameIndex := range []bool{true, false} {
		calls := 0
		m, now, path := fixture(t, RunnerFunc(func(context.Context, Options, Identity) error { calls++; return nil }))
		m.Step(t.Context(), now)
		at := now.Add(6 * time.Hour)
		original := m.roster
		if sameIndex {
			m.roster = func(context.Context) ([]Identity, error) {
				return []Identity{{AuthIndex: accountA, Email: "other@example.com"}}, nil
			}
		} else {
			m.roster = noLogins
		}
		m.Step(t.Context(), at)
		// Another subscription is observed active during the absence.
		id := accountA
		if !sameIndex {
			id = accountB
			original = func(context.Context) ([]Identity, error) {
				return []Identity{{AuthIndex: id, Email: "one@example.com"}}, nil
			}
		}
		observed := at.Add(15 * time.Minute)
		duplicateSnapshot(t, path, observed, id)
		m = New(path, m.opts, m.runner, original, nil)
		m.Step(t.Context(), at.Add(35*time.Minute))
		next := observed.Add(61 * time.Minute)
		duplicateSnapshot(t, path, next, "")
		m = New(path, m.opts, m.runner, original, nil)
		m.Step(t.Context(), next)
		if a := m.Status(next).Accounts; calls != 1 || len(a) != 1 || !a[0].LastSuccess.IsZero() || a[0].Error != "unconfirmed" {
			t.Errorf("return on same index=%t adopted an intervening session: %+v, calls=%d", sameIndex, a, calls)
		}
	}
}

func TestGuardCannotBeOverwrittenByUnrelatedOccupant(t *testing.T) {
	var charged []string
	m, now, path := fixture(t, RunnerFunc(func(_ context.Context, _ Options, id Identity) error {
		charged = append(charged, id.Email)
		return nil
	}))
	m.Step(t.Context(), now)
	later := now.Add(6 * time.Hour)
	const third = "0000000000000003"
	m.accounts[third] = client.WarmupAccount{
		AuthIndex: third, IdentityHash: guardHash(Identity{Email: "resolved@example.com"}, "", true),
		LastAttempt: now, LastSuccess: now.Add(time.Minute), NextAttempt: now.Add(time.Hour),
	}
	if !m.saveLocked(now.Add(time.Minute)) {
		t.Fatal("save unrelated expired row")
	}
	m.roster = func(context.Context) ([]Identity, error) {
		return []Identity{{AuthIndex: accountA, Email: "two@example.com"}}, nil
	}
	for i := range 2 {
		at := later.Add(time.Duration(i) * time.Minute)
		writeSnapshot(t, path, at, idle(at))
		m = New(path, m.opts, m.runner, m.roster, nil)
		m.Step(t.Context(), at)
		if a := m.Status(at).Accounts; len(a) != 1 || a[0].AuthIndex != accountA || !a[0].LastAttempt.Equal(now) {
			t.Fatalf("deferred slot changed an unrelated retirement: %+v", a)
		}
	}
	// The same journal slot cannot stand for two subscriptions. Once a
	// sibling can carry the old guard, the replacement can run independently.
	m.roster = func(context.Context) ([]Identity, error) {
		return []Identity{{AuthIndex: accountA, Email: "two@example.com"}, {AuthIndex: accountB, Email: "one@example.com"}}, nil
	}
	for i := 2; i < 5; i++ {
		at := later.Add(time.Duration(i) * time.Minute)
		duplicateSnapshot(t, path, at, "")
		m = New(path, m.opts, m.runner, m.roster, nil)
		m.Step(t.Context(), at)
	}
	if strings.Join(charged, ",") != "one@example.com,two@example.com" {
		t.Fatalf("charged subscriptions %v", charged)
	}
	if a := m.Status(later).Accounts; len(a) != 2 || !a[1].LastAttempt.Equal(now) || a[1].Error != "unconfirmed" {
		t.Fatalf("sibling lost the old guard: %+v", a)
	}
}

func TestFullJournalCannotEvictAnUnresolvedGuard(t *testing.T) {
	calls := 0
	m, now, path := fixture(t, RunnerFunc(func(context.Context, Options, Identity) error { calls++; return nil }))
	for i := range 256 {
		id := fmt.Sprintf("%016x", i+100)
		m.accounts[id] = client.WarmupAccount{
			AuthIndex: id, IdentityHash: guardHash(Identity{Email: fmt.Sprintf("held-%d@example.com", i)}, "", true),
			State: "not_listed", LastAttempt: now.Add(-6 * time.Hour), NextAttempt: now.Add(-time.Hour), Error: "unconfirmed",
		}
	}
	// The returning subscription still has four minutes left. Its guard
	// must transfer without occupying a 257th slot, even before expiry.
	first := fmt.Sprintf("%016x", 100)
	a := m.accounts[first]
	a.LastAttempt = now.Add(-5*time.Hour + 4*time.Minute)
	a.NextAttempt = now.Add(4 * time.Minute)
	a.Error = ""
	m.accounts[first] = a
	if !m.saveLocked(now) {
		t.Fatal("256 valid guards must fit")
	}
	before, err := os.ReadFile(client.WarmupPath(path))
	if err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		m = New(path, m.opts, m.runner, m.roster, nil)
		at := now.Add(time.Duration(i+1) * time.Minute)
		writeSnapshot(t, path, at, idle(at))
		m.Step(t.Context(), at)
		after, err := os.ReadFile(client.WarmupPath(path))
		if err != nil || !bytes.Equal(before, after) || calls != 0 || m.Status(at).LastError == "" || m.WarmAll() {
			t.Fatalf("capacity bypassed, calls=%d, err=%v", calls, err)
		}
	}
	// A returning subscription replaces its dormant row and can resolve it.
	m.roster = func(context.Context) ([]Identity, error) {
		return []Identity{{AuthIndex: accountA, Email: "held-0@example.com"}}, nil
	}
	for i := 3; i <= 4; i++ {
		at := now.Add(time.Duration(i) * time.Minute)
		writeSnapshot(t, path, at, idle(at))
		m.Step(t.Context(), at)
		if s := m.Status(at); s.LastError != "" || len(s.Accounts) != 256 || s.Accounts[0].AuthIndex != accountA || !s.Accounts[0].NextAttempt.Equal(a.NextAttempt) {
			t.Fatalf("guard transfer at %v: rows=%d error=%s", at, len(s.Accounts), s.LastError)
		}
	}
	if s := m.Status(now); s.LastError != "" || len(s.Accounts) != 256 || calls != 0 || !m.WarmAll() {
		t.Fatalf("capacity did not recover: rows=%d error=%q calls=%d", len(s.Accounts), s.LastError, calls)
	}
	m.Step(t.Context(), now.Add(5*time.Minute))
	if s, err := client.LoadWarmup(path); err != nil || len(s.Accounts) != 256 || calls != 1 {
		t.Fatalf("manual retry failed to preserve other guards, calls=%d err=%v", calls, err)
	}
}

// A manual retry that fails before the model request resolves nothing. The
// earlier unanswered attempt stays manual-only and survives disappearance.
func TestManualSetupFailureKeepsUnresolvedGuard(t *testing.T) {
	setup := []string{"identity_unknown", "subscription_login_required", "account_unavailable", "host_unsupported", "runner_unavailable", "runner_busy"}
	for _, first := range []string{"unconfirmed", "outcome_unknown"} {
		for _, code := range setup {
			t.Run(first+"/"+code, func(t *testing.T) {
				calls := 0
				m, now, path := fixture(t, RunnerFunc(func(context.Context, Options, Identity) error {
					calls++
					switch {
					case calls == 1 && first == "outcome_unknown":
						return errors.New(first)
					case calls == 2:
						return errors.New(code)
					}
					return nil
				}))
				m.Step(t.Context(), now)
				retry := now.Add(5*time.Hour + time.Minute)
				writeSnapshot(t, path, retry, idle(retry))
				m.Step(t.Context(), retry)
				if !m.WarmAll() {
					t.Fatal("WarmAll refused")
				}
				m.Step(t.Context(), retry)
				if calls != 2 {
					t.Fatalf("manual retry did not run: calls=%d", calls)
				}
				a := m.Status(retry).Accounts[0]
				if !needsConfirmation(a) || a.Error != first || a.LastSuccess.After(a.LastAttempt) {
					t.Fatalf("setup failure replaced the unresolved outcome: %+v", a)
				}
				// The cleared manual request cannot turn into an automatic
				// retry after the setup backoff, including across restart.
				for _, at := range []time.Time{retry.Add(time.Minute), retry.Add(16 * time.Minute), retry.Add(time.Hour)} {
					writeSnapshot(t, path, at, idle(at))
					m = New(path, m.opts, m.runner, m.roster, nil)
					m.Step(t.Context(), at)
				}
				if calls != 2 {
					t.Fatalf("unresolved guard became automatic after %s: calls=%d %+v", code, calls, m.Status(retry).Accounts)
				}
				gone := retry.Add(2 * time.Hour)
				m = New(path, m.opts, m.runner, noLogins, nil)
				m.Step(t.Context(), gone)
				if a := m.Status(gone).Accounts; len(a) != 1 || !needsConfirmation(a[0]) {
					t.Fatalf("disappearance retired the unresolved guard: %+v", a)
				}
			})
		}
	}
}

// A request failure keeps its five-hour deadline because inference may have
// run. Neither an earlier poll of a reused index nor a login without an email
// can stand in for that subscription before the deadline.
func TestRequestFailureGuardIgnoresForeignQuota(t *testing.T) {
	failFirst := func(calls *int) Runner {
		return RunnerFunc(func(context.Context, Options, Identity) error {
			*calls++
			if *calls == 1 {
				return errors.New("request_failed")
			}
			return nil
		})
	}
	t.Run("returning after a long gap", func(t *testing.T) {
		calls := 0
		m, now, path := fixture(t, failFirst(&calls))
		m.Step(t.Context(), now)
		m = New(path, m.opts, m.runner, noLogins, nil)
		m.Step(t.Context(), now.Add(time.Minute))
		// Another subscription occupies index B while warm-up is offline.
		poll := now.Add(20 * time.Minute)
		other := idle(poll)
		other.AuthIndex = accountB
		other.Windows[0].ResetAt = now.Add(40 * time.Minute)
		writeSnapshot(t, path, poll, other)
		moved := func(context.Context) ([]Identity, error) {
			return []Identity{{AuthIndex: accountB, Email: "one@example.com"}}, nil
		}
		m = New(path, m.opts, m.runner, moved, nil)
		m.Step(t.Context(), now.Add(36*time.Minute))
		later := now.Add(41 * time.Minute)
		duplicateSnapshot(t, path, later, "")
		m = New(path, m.opts, m.runner, moved, nil)
		m.Step(t.Context(), later)
		a := m.Status(later).Accounts
		if calls != 1 || len(a) != 1 || a[0].Error != "request_failed" || !a[0].LastSuccess.IsZero() || !a[0].NextAttempt.Equal(now.Add(5*time.Hour)) {
			t.Fatalf("foreign session shortened the request-failure guard: calls=%d %+v", calls, a)
		}
	})
	t.Run("same index without an email", func(t *testing.T) {
		calls := 0
		m, now, path := fixture(t, failFirst(&calls))
		named := m.roster
		m.Step(t.Context(), now)
		poll := now.Add(6 * time.Minute)
		e := idle(poll)
		e.Windows[0].ResetAt = now.Add(10 * time.Minute)
		writeSnapshot(t, path, poll, e)
		m.roster = func(context.Context) ([]Identity, error) { return []Identity{{AuthIndex: accountA}}, nil }
		m.Step(t.Context(), poll)
		if a := m.Status(poll).Accounts[0]; a.State != "not_listed" || !a.LastSuccess.IsZero() {
			t.Fatalf("unknown occupant confirmed the guarded subscription: %+v", a)
		}
		later := now.Add(11 * time.Minute)
		writeSnapshot(t, path, later, idle(later))
		m = New(path, m.opts, m.runner, named, nil)
		m.Step(t.Context(), later)
		if a := m.Status(later).Accounts[0]; calls != 1 || a.Error != "request_failed" || !a.NextAttempt.Equal(now.Add(5*time.Hour)) {
			t.Fatalf("unknown occupant cleared the request-failure guard: calls=%d %+v", calls, a)
		}
	})
}

// An anonymous attempt is attributed only when its slot takes the identity.
// A deferred slot cannot copy it to unrelated subscriptions, and a later
// attribution cannot erase a session the subscription confirmed afterwards.
func TestAnonymousAttemptAttributionWaitsForTheSlot(t *testing.T) {
	now := time.Unix(1800000000, 0).UTC()
	opts, _ := Defaults().Validate()
	opts.Enabled = true
	const accountC = "0000000000000003"
	h1 := guardHash(Identity{Email: "one@example.com"}, "", true)
	h2 := guardHash(Identity{Email: "two@example.com"}, "", true)
	anonymous := client.WarmupAccount{AuthIndex: accountA, LastAttempt: now, NextAttempt: now.Add(5 * time.Hour)}

	m := &Manager{opts: opts, accounts: map[string]client.WarmupAccount{accountA: anonymous}, quotaAfter: map[string]time.Time{}}
	for i, roster := range [][]Identity{
		{{AuthIndex: accountA, Email: "one@example.com"}, {AuthIndex: accountB, Email: "one@example.com"}},
		{{AuthIndex: accountA, Email: "two@example.com"}, {AuthIndex: accountC, Email: "two@example.com"}},
	} {
		at := now.Add(time.Duration(i+1) * time.Minute)
		m.assignLoginsLocked(roster, at)
		if a := m.accounts[accountA]; a.IdentityHash != "" || !a.LastAttempt.Equal(now) || a.State != "not_listed" {
			t.Fatalf("deferred anonymous slot changed: %+v", a)
		}
		for id, a := range m.accounts {
			if id != accountA && !a.LastAttempt.IsZero() {
				t.Fatalf("deferred anonymous attempt copied to %s: %+v", id, m.accounts)
			}
		}
	}
	if m.accounts[accountC].IdentityHash != h2 {
		t.Fatalf("unrelated login lost its identity: %+v", m.accounts)
	}

	confirmed := client.WarmupAccount{AuthIndex: accountB, IdentityHash: h1, LastAttempt: now.Add(time.Minute), LastSuccess: now.Add(2 * time.Minute), NextAttempt: now.Add(5*time.Hour + 2*time.Minute)}
	m = &Manager{opts: opts, accounts: map[string]client.WarmupAccount{accountA: anonymous, accountB: confirmed}, quotaAfter: map[string]time.Time{}}
	expired := now.Add(5*time.Hour + time.Minute)
	m.assignLoginsLocked([]Identity{{AuthIndex: accountA, Email: "one@example.com"}, {AuthIndex: accountB, Email: "one@example.com"}}, expired)
	for _, id := range []string{accountA, accountB} {
		if a := m.accounts[id]; a.IdentityHash != h1 || !a.LastSuccess.Equal(confirmed.LastSuccess) || needsConfirmation(a) {
			t.Fatalf("attribution erased the confirmed session on %s: %+v", id, m.accounts)
		}
	}

	// Without a later confirmation the anonymous attempt still follows the
	// subscription once the slot is assigned.
	m = &Manager{opts: opts, accounts: map[string]client.WarmupAccount{accountA: anonymous}, quotaAfter: map[string]time.Time{}}
	m.assignLoginsLocked([]Identity{{AuthIndex: accountA, Email: "one@example.com"}, {AuthIndex: accountB, Email: "one@example.com"}}, expired)
	for _, id := range []string{accountA, accountB} {
		if a := m.accounts[id]; a.IdentityHash != h1 || !a.LastAttempt.Equal(now) || !needsConfirmation(a) {
			t.Fatalf("assigned anonymous attempt was not attributed to %s: %+v", id, m.accounts)
		}
	}
}
