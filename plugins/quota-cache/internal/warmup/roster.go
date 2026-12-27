package warmup

import (
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"strings"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/client"
)

// assignLoginsLocked prepares the complete roster before Step evaluates
// any quota window. A journal that would overflow admits no candidates.
func (m *Manager) assignLoginsLocked(identities []Identity, now time.Time) ([]Identity, attemptsByIdentity, bool) {
	attempts := attemptsByIdentity{}
	for _, account := range m.accounts {
		attempts.remember(account)
	}
	// Do not evict an unresolved attempt or record a fictitious new one
	// when the roster and its retained guards cannot fit. The next smaller
	// roster can recover without reopening the journal.
	prior, cutoffs, at := m.accounts, m.quotaAfter, m.rosterAt
	if len(prior)+len(identities) > maxJournalRows {
		m.accounts, m.quotaAfter = maps.Clone(prior), maps.Clone(cutoffs)
	}
	allowed, incomplete := m.reconcileRosterLocked(identities, attempts, now)
	m.journalFull = len(m.accounts) > maxJournalRows
	if m.journalFull {
		m.accounts, m.quotaAfter, m.rosterAt = prior, cutoffs, at
		m.manual = false
		return nil, nil, false
	}
	return allowed, attempts, incomplete
}

// An attempt belongs to the subscription. An older journal may have
// copied just the deadline to another index, so recover the whole outcome
// before retiring missing credentials or deciding which index can run.
type attemptsByIdentity map[string]client.WarmupAccount

// This is the manual-only rule, independent of whether a login is listed
// when the five-hour deadline arrives. Known setup and request errors keep
// their normal retry schedules.
func needsConfirmation(a client.WarmupAccount) bool {
	return !a.LastAttempt.IsZero() && a.LastSuccess.Before(a.LastAttempt) &&
		(a.Error == "" || a.Error == "unconfirmed" || a.Error == "outcome_unknown")
}

// holdsGuard covers every attempt that still blocks automatic requests:
// an unresolved one, or any record whose deadline has not passed. This
// includes request failures, which keep five hours because inference may
// have run, and confirmed sessions that have not reset yet.
func holdsGuard(a client.WarmupAccount, now time.Time) bool {
	return needsConfirmation(a) || a.NextAttempt.After(now)
}

func markUnconfirmed(a *client.WarmupAccount, now time.Time) {
	if a.Error == "" && !a.NextAttempt.After(now) && needsConfirmation(*a) {
		a.Error = "unconfirmed"
	}
}

func (attempts attemptsByIdentity) remember(a client.WarmupAccount) {
	if a.IdentityHash == "" || a.LastAttempt.IsZero() {
		return
	}
	prev := attempts[a.IdentityHash]
	if a.LastAttempt.After(prev.LastAttempt) || (a.LastAttempt.Equal(prev.LastAttempt) && a.LastSuccess.After(prev.LastSuccess)) {
		attempts[a.IdentityHash] = a
	}
}

func (attempts attemptsByIdentity) inherit(a *client.WarmupAccount) {
	if latest, ok := attempts[a.IdentityHash]; ok {
		a.LastAttempt, a.LastSuccess = latest.LastAttempt, latest.LastSuccess
		a.NextAttempt, a.Error = latest.NextAttempt, latest.Error
	}
}

// Only a roster email can replace a known subscription. A display label
// remains a fallback for the duplicate guard on an unidentified login.
func guardHash(id Identity, previous string, allowed bool) string {
	email := strings.TrimSpace(id.Email)
	if email == "" && previous == "" && allowed {
		email = strings.TrimSpace(id.Label)
	}
	if !strings.Contains(email, "@") {
		return previous
	}
	hash := sha256.Sum256([]byte(strings.ToLower(email)))
	return hex.EncodeToString(hash[:16])
}

// A login has one physical journal slot. Decide which slots can move before
// assigning any of them, so both halves of a swap see the original state.
type login struct {
	identity                     Identity
	hash                         string
	permitted, changed, deferred bool
}

// An anonymous attempt may be attributed for the first time. An old success
// or an unrelated setup error is not evidence that this new charge cleared.
// Choose the unresolved attempt, keeping the later of the two deadlines.
// A session the subscription confirmed after the anonymous attempt already
// resolves it, so that confirmation stays in place.
func (attempts attemptsByIdentity) identify(a client.WarmupAccount, hash string) {
	if hash == "" || a.IdentityHash != "" || !needsConfirmation(a) {
		return
	}
	prior := attempts[hash]
	if prior.LastSuccess.After(a.LastAttempt) {
		return
	}
	deadline := prior.NextAttempt
	if needsConfirmation(prior) && !prior.LastAttempt.Before(a.LastAttempt) {
		deadline, a = a.NextAttempt, prior
	}
	if deadline.After(a.NextAttempt) {
		a.NextAttempt = deadline
	}
	a.IdentityHash = hash
	attempts[hash] = a
}

// reserveGuards finds a single dormant slot per absent subscription. When
// every old slot is being reused, defer one move to preserve the last
// unresolved attempt. A deferral may in turn take another subscription's
// only destination. Each pass settles at least one more slot or finishes.
func (m *Manager) reserveGuards(logins []login, seen map[string]bool, attempts attemptsByIdentity, now time.Time, incomplete bool) map[string]string {
	carriers := map[string]int{}
	spare := map[string]string{}
	for i, l := range logins {
		old := m.accounts[l.identity.AuthIndex]
		// An absent email may preserve the old hash for guarding, but
		// cannot prove that an intervening session belonged to it. An
		// excluded login cannot take over an anonymous guard either.
		unverified := !l.changed && holdsGuard(attempts[old.IdentityHash], now) &&
			guardHash(l.identity, "", l.permitted) != old.IdentityHash
		unassigned := !l.permitted && old.IdentityHash == "" && needsConfirmation(old)
		if unverified || unassigned || (l.changed && (incomplete || old.NextAttempt.After(now))) {
			logins[i].deferred = true
			carriers[old.IdentityHash]++
		} else {
			carriers[l.hash]++
		}
	}
	for id, a := range m.accounts {
		if !seen[id] && a.IdentityHash != "" {
			if slot := spare[a.IdentityHash]; slot == "" || id < slot {
				spare[a.IdentityHash] = id
			}
		}
	}
	for {
		changed := false
		for i, l := range logins {
			if !l.changed || l.deferred {
				continue
			}
			h := m.accounts[l.identity.AuthIndex].IdentityHash
			if h != "" && carriers[h] == 0 && spare[h] == "" && needsConfirmation(attempts[h]) {
				logins[i].deferred = true
				carriers[h]++
				carriers[l.hash]--
				changed = true
			}
		}
		if !changed {
			break
		}
	}
	for hash := range spare {
		a := attempts[hash]
		if carriers[hash] > 0 || (!needsConfirmation(a) && !a.NextAttempt.After(now)) {
			delete(spare, hash)
		}
	}
	return spare
}

// reconcileRosterLocked transfers attempts before retiring missing slots.
// A partial roster cannot confirm removal.
func (m *Manager) reconcileRosterLocked(identities []Identity, attempts attemptsByIdentity, now time.Time) ([]Identity, bool) {
	seen := map[string]bool{}
	incomplete := false
	var logins []login
	for _, id := range identities {
		if !authIndex.MatchString(id.AuthIndex) {
			incomplete = true
			continue
		}
		if seen[id.AuthIndex] {
			continue
		}
		seen[id.AuthIndex] = true
		old := m.accounts[id.AuthIndex]
		permitted := m.opts.allows(id.Email)
		hash := guardHash(id, old.IdentityHash, permitted)
		changed := (old.IdentityHash != "" || !old.LastAttempt.IsZero()) && hash != old.IdentityHash
		logins = append(logins, login{identity: id, hash: hash, permitted: permitted, changed: changed})
	}
	spare := m.reserveGuards(logins, seen, attempts, now, incomplete)
	// Attribute an anonymous attempt only once its slot actually takes the
	// new identity. A deferred slot keeps its own record, so a transient
	// email cannot stamp the attempt onto unrelated subscriptions, and
	// every sibling below inherits the settled attribution.
	for _, l := range logins {
		if l.permitted && !l.deferred {
			attempts.identify(m.accounts[l.identity.AuthIndex], l.hash)
		}
	}
	var allowed []Identity
	for _, l := range logins {
		id := l.identity.AuthIndex
		a, known := m.accounts[id]
		if l.deferred {
			// The slot still belongs to the old login. Even if it comes
			// back immediately, do not trust quota from the intervening one.
			attempts.inherit(&a)
			markUnconfirmed(&a, now)
			a.State, a.ResetAt = "not_listed", time.Time{}
			m.accounts[id] = a
			continue
		}
		guard, guarded := attempts[l.hash]
		switch {
		case l.changed, a.State == "not_listed", l.permitted && a.State == "excluded":
			m.quotaAfter[id] = now
		case a.IdentityHash == "" && l.hash != "" && (known || holdsGuard(guard, now)):
			// Never confirm a shared attempt using a pre-assignment poll,
			// even after a long absence or a temporary allowlist exclusion.
			m.quotaAfter[id] = now
		case !known && l.permitted && !m.rosterAt.IsZero() && now.Sub(m.rosterAt) <= 30*time.Minute:
			m.quotaAfter[id] = m.rosterAt
		}
		if l.changed {
			a = client.WarmupAccount{}
		}
		a.AuthIndex = id
		// Carry guards through exclusions without storing new excluded emails.
		if l.permitted || guarded {
			a.IdentityHash = l.hash
			attempts.inherit(&a)
		}
		if !l.permitted {
			a.State, a.ResetAt = "excluded", time.Time{}
		} else {
			allowed = append(allowed, l.identity)
		}
		m.accounts[id] = a
	}
	for id, a := range m.accounts {
		if seen[id] || incomplete {
			continue
		}
		keep := spare[a.IdentityHash] == id
		if a.IdentityHash == "" {
			keep = needsConfirmation(a) || a.NextAttempt.After(now)
		}
		if !keep {
			delete(m.accounts, id)
			delete(m.quotaAfter, id)
			continue
		}
		attempts.inherit(&a)
		markUnconfirmed(&a, now)
		a.State, a.ResetAt = "not_listed", time.Time{}
		m.accounts[id] = a
	}
	m.rosterAt = now
	return allowed, incomplete
}

// Observations identify a file index, not the subscription that occupied it
// at the time of the poll. Require both windows from the new assignment.
func (m *Manager) currentLoginQuota(id string, entry client.Entry, now time.Time) bool {
	after, waiting := m.quotaAfter[id]
	if !waiting {
		return true
	}
	if after.IsZero() || after.After(now) {
		m.quotaAfter[id] = now
		return false
	}
	for _, key := range []string{client.WindowSession, client.WindowWeekly} {
		w, ok := window(entry, key)
		if !ok || !w.ObservedAt.After(after) || !usableObservation(w, now) {
			return false
		}
	}
	delete(m.quotaAfter, id)
	return true
}
