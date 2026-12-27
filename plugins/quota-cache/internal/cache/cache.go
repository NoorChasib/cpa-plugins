// Package cache owns the single writer and the provider request schedule.
package cache

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/client"
)

type Account struct {
	Provider, AuthIndex string
	// Credit is the Claude Console organization of an anthropic-api account,
	// as listed on quota-cache's page, and nil for every other provider. It
	// is copied onto the entry at every scan, and an account with one is never
	// fetched.
	Credit *client.APICredit
}
type Observation struct {
	Quota               *client.Quota
	Windows             []client.EntryWindow
	Percent             float64
	ResetAt, ObservedAt time.Time
	Plan, TierName      string
	RenewalAt           time.Time
	// AccountDetails replaces the entry's on success. Nil keeps the entry's,
	// so a fetcher that did not read them cannot erase what an earlier read
	// learned.
	AccountDetails *client.AccountDetails
	// OpenAICosts replaces the entry's on success, as Quota does, and is nil
	// for every provider but openai-costs.
	OpenAICosts *client.OpenAICostReport
	RequestSent bool
	HTTPStatus  int
}

// Fetcher performs one poll. known is the account details the snapshot already
// holds for the account, nil when it holds none: they are read on a slower
// schedule than the poll, and the fetcher needs them to tell whether a read is
// due. Because they come from the snapshot, a restart does not make every
// credential due at once.
type Fetcher interface {
	List(context.Context) ([]Account, error)
	Fetch(ctx context.Context, account Account, known *client.AccountDetails) (Observation, error)
}

// ErrRosterNotReady is returned by a Fetcher's List when the host's auth
// roster is not yet authoritative: the host is still starting and cannot yet
// say which credentials exist. Step must not change any entry or schedule on
// it. An account missing from such a roster has not been removed, so pruning
// on it would discard every saved observation, backoff and account detail.
var ErrRosterNotReady = errors.New("waiting for CPA to load credentials")

type RateLimited struct{ RetryAfter time.Time }

func (RateLimited) Error() string { return "provider rate limited" }

// Failure is one failed poll and the schedule it earned. It carries only the
// poll's status and times, never a response body, provider error text, or
// anything naming the account beyond its index.
type Failure struct {
	Provider, AuthIndex string
	// HTTPStatus is the poll's own status, zero when no response arrived.
	HTTPStatus  int
	RateLimited bool
	// RetryAfter is zero unless a 429 carried one.
	RetryAfter  time.Time
	NextAttempt time.Time
	// ProviderPause is when the provider's other credentials may be polled
	// again, zero unless this poll's 429 paused them.
	ProviderPause time.Time
}

// FailureReporter is implemented by a Fetcher that wants to hear of every
// failed poll, to put it in the operator's log. The snapshot keeps only the
// last hundred polls, so without the log a rate limit older than that cannot
// be dated. Step reports each failed poll once, after the schedule it earned
// has been set.
type FailureReporter interface {
	ReportFailure(context.Context, Failure)
}

// PollError is a failed poll whose reason is worth more than "quota fetch
// failed". Message becomes the entry's last_error and the poll's history
// error, so it must be a fixed string: never anything the provider sent, and
// never a credential. RateLimited still wins over it.
type PollError struct{ Message string }

func (e PollError) Error() string { return e.Message }

type Options struct {
	Path              string
	Interval, Spacing time.Duration
}

type Cache struct {
	mu         sync.Mutex
	scheduleMu sync.Mutex
	schedule   Options
	opts       Options
	fetcher    Fetcher
	data       client.Snapshot
	lock       *os.File
	closed     bool
	activityMu sync.RWMutex
	activity   Activity
	// round is the entries the latest refresh round made due, or found due,
	// that have not been polled since; roundLeft is how many there are, for
	// a status read that must not wait on mu. Each entry maps to its place at
	// the front: a target holds the number of the request that named it, from
	// the requests count, and every other entry holds zero. All three are kept
	// in memory only.
	round     map[string]uint64
	roundLeft atomic.Int64
	requests  uint64
	// Targeted warm-up polls survive schedule changes independently of rounds.
	targeted map[string]bool
	// A requested schedule change or failed save needs publication even if
	// the next scan neither changes the roster nor polls an account.
	unsaved bool
	// A renamed schedule may be visible even if directory sync failed.
	// Retry it before admission, including when the edit was canceled.
	scheduleUnsynced bool
}

type Activity struct {
	LastScan time.Time `json:"last_scan"`
	Accounts int       `json:"accounts"`
	Error    string    `json:"error,omitempty"`
	// Waiting marks Error as ErrRosterNotReady: an expected wait while the
	// host starts, not a failed check.
	Waiting bool `json:"waiting,omitempty"`
}

// Activity stays responsive while Step is inside a provider callback. The
// persisted snapshot separately exposes the in-flight attempt and schedule.
func (c *Cache) Activity() Activity {
	c.activityMu.RLock()
	defer c.activityMu.RUnlock()
	return c.activity
}

func Open(opts Options, fetcher Fetcher) (*Cache, error) {
	if opts.Path == "" || opts.Interval < time.Minute || opts.Spacing < time.Second || fetcher == nil {
		return nil, errors.New("invalid cache options")
	}
	path, err := filepath.Abs(opts.Path)
	if err != nil {
		return nil, err
	}
	opts.Path = path
	dir := filepath.Dir(path)
	if err = os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("cache directory must be private (0700)")
	}
	lock, err := lockWriter(path + ".lock")
	if err != nil {
		return nil, err
	}
	c := &Cache{opts: opts, schedule: opts, fetcher: fetcher, lock: lock, round: map[string]uint64{}, targeted: map[string]bool{}, data: client.Snapshot{
		Schema: 1, Entries: map[string]client.Entry{}, ProviderCooldown: map[string]time.Time{},
	}}
	if _, err = os.Lstat(path); err == nil {
		c.data, err = client.Load(path)
	} else if os.IsNotExist(err) {
		err = nil
	}
	if err != nil {
		c.Close()
		return nil, errors.New("existing cache cannot be read; refusing to reset cooldowns")
	}
	return c, nil
}

func (c *Cache) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.closed {
		c.closed = true
		unlockWriter(c.lock)
	}
}

// SetSchedule queues a validated schedule without waiting for provider I/O.
// Step applies it between requests while retaining ownership of the writer.
func (c *Cache) SetSchedule(interval, spacing time.Duration) {
	c.scheduleMu.Lock()
	c.schedule.Interval, c.schedule.Spacing = interval, spacing
	c.scheduleMu.Unlock()
}

// applySchedule runs under the writer lock. Successful credentials adopt the
// new interval; failed/pending attempts retain their existing backoff floor.
// Provider cooldowns and already-admitted global spacing are never shortened.
// An anthropic-api entry is never polled, so it has no last attempt and is
// left alone, and an entry a refresh round made due stays due.
func (c *Cache) applySchedule(now time.Time) error {
	c.scheduleMu.Lock()
	opts := c.schedule
	c.scheduleMu.Unlock()
	if opts == c.opts && !c.scheduleUnsynced {
		return nil
	}
	// Only NextAttempt and NextRequest change here. Keep the prior entries,
	// including any work queued since the last snapshot, until rename.
	before := c.data
	c.data.Entries = maps.Clone(before.Entries)
	var lastAttempt time.Time
	for key, entry := range c.data.Entries {
		if entry.LastAttempt.After(lastAttempt) {
			lastAttempt = entry.LastAttempt
		}
		if _, waiting := c.round[key]; waiting || c.targeted[key] || entry.LastAttempt.IsZero() {
			continue
		}
		next := entry.LastAttempt.Add(opts.Interval)
		if entry.LastError == "" || next.After(entry.NextAttempt) {
			entry.NextAttempt = next
			c.data.Entries[key] = entry
		}
	}
	if next := lastAttempt.Add(opts.Spacing); !lastAttempt.IsZero() && next.After(c.data.NextRequest) {
		c.data.NextRequest = next
	}
	if err := c.save(now); err != nil {
		if errors.Is(err, errDirectorySync) {
			c.scheduleUnsynced = true
		} else {
			c.data = before
		}
		return err
	}
	c.opts, c.scheduleUnsynced = opts, false
	return nil
}

// spacingTolerance is how far ahead of NextRequest a request may still be
// admitted. The poller ticks once per spacing, and each tick wakes a few
// milliseconds either side of the last. Without it, a tick that woke a moment
// earlier than the one before found the spacing not quite over and lost its
// slot, which in practice cost about half of all ticks and doubled the time a
// round of polls took. A tenth of the spacing, up to a second, is far more
// than a tick's jitter and far less than the spacing.
func spacingTolerance(spacing time.Duration) time.Duration {
	return min(time.Second, spacing/10)
}

// Step performs at most one provider request. Concurrent callers serialize at
// this interface. Schedule and cooldowns are persisted before provider calls so
// restarts cannot repeatedly bypass admission. Dashboard/consumer reads never
// call Step.
func (c *Cache) Step(ctx context.Context, now time.Time) (result error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	defer func() {
		c.activityMu.Lock()
		defer c.activityMu.Unlock()
		c.activity.Error, c.activity.Waiting = "", false
		if result != nil && ctx.Err() == nil {
			c.activity.Error = result.Error()
			c.activity.Waiting = errors.Is(result, ErrRosterNotReady)
		}
	}()
	if c.closed {
		return errors.New("cache stopped")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := c.applySchedule(now); err != nil {
		return err
	}
	if now.Add(spacingTolerance(c.opts.Spacing)).Before(c.data.NextRequest) {
		return nil
	}
	accounts, err := c.fetcher.List(ctx)
	if errors.Is(err, ErrRosterNotReady) {
		// Nothing is created, pruned or scheduled. The next Step asks again,
		// and activity reports the wait until it ends. A cache that has never
		// been written still writes its snapshot, as a first scan would, so a
		// consumer that checks the path while CPA starts finds it. That write
		// changes no entry.
		if c.data.WrittenAt.IsZero() {
			if err := c.save(now); err != nil {
				return err
			}
		}
		return ErrRosterNotReady
	}
	if err != nil {
		return errors.New("credential discovery failed")
	}
	active := map[string]Account{}
	for _, a := range accounts {
		if a.AuthIndex != "" && (a.Provider == "claude" || a.Provider == "codex" || a.Provider == "xai" || a.Provider == "openrouter" ||
			a.Provider == client.ProviderOpenAICosts || a.Provider == client.ProviderAnthropicAPI) {
			active[client.Key(a.Provider, a.AuthIndex)] = a
		}
	}
	dirty := c.data.WrittenAt.IsZero() || c.unsaved
	c.activityMu.Lock()
	c.activity.LastScan, c.activity.Accounts = now, len(active)
	c.activityMu.Unlock()
	for key, a := range active {
		entry, exists := c.data.Entries[key]
		changed := !exists
		if !exists {
			entry = client.Entry{Provider: a.Provider, AuthIndex: a.AuthIndex}
		}
		// The page's list reaches the snapshot at the scan that sees it, so an
		// organization, which is never polled, still shows as listed.
		if a.Credit != nil && adoptCredit(&entry, *a.Credit) {
			changed = true
		}
		if changed {
			c.data.Entries[key] = entry
			dirty = true
		}
	}
	for key := range c.data.Entries {
		if _, ok := active[key]; !ok {
			delete(c.data.Entries, key)
			c.finishRequest(key)
			dirty = true
		}
	}
	keys := make([]string, 0, len(active))
	for key := range active {
		keys = append(keys, key)
	}
	// A refresh round's targets go first, the latest request's first, however
	// overdue the rest are; then every entry by its next attempt.
	sort.Slice(keys, func(i, j int) bool {
		if a, b := c.round[keys[i]], c.round[keys[j]]; a != b {
			return a > b
		}
		a, b := c.data.Entries[keys[i]].NextAttempt, c.data.Entries[keys[j]].NextAttempt
		if a.Equal(b) {
			return keys[i] < keys[j]
		}
		return a.Before(b)
	})
	for _, key := range keys {
		a := active[key]
		entry := c.data.Entries[key]
		// A credit item is never fetched: what its organization spent comes
		// from the meter, and Anthropic is asked nothing. Its entry carries
		// the organization as the page lists it.
		if a.Credit != nil {
			continue
		}
		if now.Before(entry.NextAttempt) || now.Before(c.data.ProviderCooldown[a.Provider]) {
			continue
		}
		before, previousSlot := entry, c.data.NextRequest
		entry.Provider, entry.AuthIndex = a.Provider, a.AuthIndex
		entry.LastAttempt, entry.NextAttempt = now, now.Add(c.opts.Interval)
		entry.LastError = "refresh pending"
		c.data.Entries[key] = entry
		// The next slot follows this one's, not the moment it was taken, so
		// a request admitted a little early does not bring the next one
		// forward too and requests never come faster than the spacing.
		slot := now
		if c.data.NextRequest.After(slot) {
			slot = c.data.NextRequest
		}
		c.data.NextRequest = slot.Add(c.opts.Spacing)
		err := c.save(now)
		if err != nil && !errors.Is(err, errDirectorySync) {
			// Nothing was published. Keep the target due and the slot free.
			c.data.Entries[key], c.data.NextRequest = before, previousSlot
			return err
		}
		// Rename published the admission even if its durability is uncertain.
		c.finishRequest(key)
		if err != nil {
			return err
		}
		started := time.Now()
		observation, fetchErr := c.fetcher.Fetch(ctx, a, entry.AccountDetails)
		elapsed := time.Since(started)
		poll := client.Poll{Provider: a.Provider, AuthIndex: a.AuthIndex, StartedAt: now,
			FinishedAt: now.Add(elapsed), DurationMS: elapsed.Milliseconds(), RequestSent: observation.RequestSent,
			HTTPStatus: observation.HTTPStatus, Outcome: "success"}
		c.data.Totals.Attempts++
		if observation.RequestSent {
			c.data.Totals.Requests++
		}
		failure := Failure{Provider: a.Provider, AuthIndex: a.AuthIndex, HTTPStatus: observation.HTTPStatus}
		if fetchErr != nil {
			c.data.Totals.Failures++
			poll.Outcome = "failed"
			entry.Failures++
			entry.LastError = "quota fetch failed"
			var pollErr PollError
			if errors.As(fetchErr, &pollErr) && pollErr.Message != "" {
				entry.LastError = pollErr.Message
			}
			// Start at the normal interval and exponentially back off to six hours.
			delay := c.opts.Interval
			for i := 1; i < entry.Failures && delay < 6*time.Hour; i++ {
				delay *= 2
			}
			if delay > 6*time.Hour {
				delay = 6 * time.Hour
			}
			entry.NextAttempt = now.Add(delay)
			var limited RateLimited
			if errors.As(fetchErr, &limited) {
				c.data.Totals.RateLimits++
				poll.Outcome = "rate_limited"
				entry.LastError = "provider rate limited"
				// A 429 is the provider's answer, not a verdict on this
				// credential, so its backoff stops at an hour, or at the
				// interval when that is longer. An hourly probe is what finds
				// the limit lifted; six hours of silence would not.
				ceiling := max(time.Hour, min(c.opts.Interval, 6*time.Hour))
				if entry.NextAttempt.After(now.Add(ceiling)) {
					entry.NextAttempt = now.Add(ceiling)
				}
				if limited.RetryAfter.After(entry.NextAttempt) {
					entry.NextAttempt = limited.RetryAfter
				}
				failure.RateLimited, failure.RetryAfter = true, limited.RetryAfter
				// Its siblings pause for one interval, never for this
				// credential's own backoff: that also counts its earlier
				// failures, such as a revoked token's 401s, and lending it to
				// the provider would let one dead credential stop every other
				// one being read for hours.
				pause := now.Add(min(c.opts.Interval, 6*time.Hour))
				if limited.RetryAfter.After(pause) {
					pause = limited.RetryAfter
				}
				c.data.ProviderCooldown[a.Provider] = pause
				failure.ProviderPause = pause
			}
			failure.NextAttempt = entry.NextAttempt
		} else {
			c.data.Totals.Successes++
			entry.Percent, entry.ResetAt, entry.ObservedAt = observation.Percent, observation.ResetAt, observation.ObservedAt
			entry.Quota = observation.Quota
			entry.OpenAICosts = observation.OpenAICosts
			// One observation replaces the previous one wholesale, so a window
			// the latest response stopped reporting disappears rather than
			// lingering as stale data under a fresh timestamp.
			entry.Windows = observation.Windows
			entry.Plan, entry.TierName = observation.Plan, observation.TierName
			entry.RenewalAt = nil
			if !observation.RenewalAt.IsZero() {
				renewal := observation.RenewalAt
				entry.RenewalAt = &renewal
			}
			// Unlike the observation, these are carried forward: they are read
			// every few hours, not every poll, and their absence from one poll
			// means only that they were not asked for.
			if observation.AccountDetails != nil {
				entry.AccountDetails = observation.AccountDetails
			}
			entry.Failures, entry.LastError = 0, ""
		}
		poll.Error = entry.LastError
		c.data.History = append(c.data.History, poll)
		if len(c.data.History) > 100 {
			c.data.History = c.data.History[len(c.data.History)-100:]
		}
		c.data.Entries[key] = entry
		err = c.save(now)
		if reporter, ok := c.fetcher.(FailureReporter); ok && fetchErr != nil {
			reporter.ReportFailure(ctx, failure)
		}
		return err
	}
	if dirty {
		return c.save(now)
	}
	return nil
}

// adoptCredit stores the organization the page lists on an anthropic-api
// entry and reports whether it changed. The scan retires 0.1.13 label and
// item keys as unlisted. Defensively clear any old poll data under a
// matching organization key too, since credit entries are never polled.
func adoptCredit(entry *client.Entry, credit client.APICredit) bool {
	changed := entry.APICredit == nil || *entry.APICredit != credit
	if entry.Quota != nil || entry.Failures != 0 || entry.LastError != "" || !entry.LastAttempt.IsZero() || !entry.NextAttempt.IsZero() {
		entry.Quota, entry.Failures, entry.LastError = nil, 0, ""
		entry.LastAttempt, entry.NextAttempt = time.Time{}, time.Time{}
		changed = true
	}
	entry.APICredit = &credit
	return changed
}

var errDirectorySync = errors.New("cache directory sync failed")

func (c *Cache) save(now time.Time) error {
	c.unsaved = true
	snapshot := c.data
	snapshot.WrittenAt = now
	raw, err := json.Marshal(snapshot)
	if err != nil || len(raw) > client.MaxBytes {
		return errors.New("cache snapshot cannot be encoded")
	}
	file, err := os.CreateTemp(filepath.Dir(c.opts.Path), ".snapshot-*")
	if err != nil {
		return errors.New("cache snapshot cannot be written")
	}
	name := file.Name()
	defer os.Remove(name)
	if _, err = file.Write(raw); err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(name, c.opts.Path)
	}
	if err != nil {
		return errors.New("cache snapshot cannot be committed")
	}
	dir, err := os.Open(filepath.Dir(c.opts.Path))
	if err == nil {
		err = dir.Sync()
		dir.Close()
	}
	if err != nil {
		return errDirectorySync
	}
	c.data.WrittenAt = now
	c.unsaved = false
	return nil
}

// RequestPoll brings only one successful account forward after a warm-up.
// Poll failures retain their backoff, and Step still enforces provider pauses
// and global request spacing.
func (c *Cache) RequestPoll(key string, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.data.Entries[key]
	if c.closed || !ok || !polled(entry) || entry.LastError != "" {
		return false
	}
	c.targeted[key] = true
	entry.NextAttempt = now.Add(-c.opts.Interval)
	c.data.Entries[key] = entry
	c.unsaved = true
	return true
}

// RequestRound starts a round of polls after a banked reset was spent on the
// credential key names, and reports whether it did. That credential is polled
// first, at the next free slot, then every other one that is not backing off
// after a failure, in the usual order. It runs under mu, so between polls, and
// what it changes is saved with the next save.
//
// The target's NextAttempt becomes one interval ago, if it was later, so it is
// due whatever its failure backoff: the reset was just spent on it, so it
// answered moments ago. Step polls it ahead of every other due entry, however
// overdue, as after CPA was down, and ahead of the target of any earlier
// request still waiting. Every other polled entry due later than now with no
// LastError becomes due now; one backing off after a failure keeps its
// backoff, and is in the round only if it is due already. Neither the spacing
// nor a provider's 429 pause is touched, so the round goes no faster than one
// request per spacing and a paused provider waits out its pause. An
// anthropic-api entry is never polled and is left alone.
//
// While a round still has an entry Step could poll now, another request only
// brings its own target forward: everything else is due already, and what
// the round polled earlier is not polled again. A round whose entries are
// all waiting out a provider's pause is not under way: the rest were polled
// before the pause held it open, so a request then starts a new round, which
// the waiting entries stay in. A target that is not a polled entry of the
// latest scan changes nothing.
func (c *Cache) RequestRound(key string, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	target, ok := c.data.Entries[key]
	if c.closed || !ok || !polled(target) {
		return false
	}
	if first := now.Add(-c.opts.Interval); target.NextAttempt.After(first) {
		target.NextAttempt = first
		c.data.Entries[key] = target
	}
	if !c.roundUnderWay(now) {
		for other, entry := range c.data.Entries {
			if other == key || !polled(entry) {
				continue
			}
			if entry.NextAttempt.After(now) {
				if entry.LastError != "" {
					continue
				}
				entry.NextAttempt = now
				c.data.Entries[other] = entry
			}
			// The target of an earlier request, still waiting out a pause,
			// keeps its place.
			if _, in := c.round[other]; !in {
				c.round[other] = 0
			}
		}
	}
	c.requests++
	c.round[key] = c.requests
	c.roundLeft.Store(int64(len(c.round)))
	c.unsaved = true
	return true
}

// roundUnderWay reports whether the round has an entry Step could poll at
// now. Every entry in it is due, so the only thing that can hold one back is
// its provider's 429 pause. The caller holds mu.
func (c *Cache) roundUnderWay(now time.Time) bool {
	for key := range c.round {
		if !now.Before(c.data.ProviderCooldown[c.data.Entries[key].Provider]) {
			return true
		}
	}
	return false
}

// RoundRemaining is how many entries the latest refresh round has still to
// poll: those it made due, or found due, that Step has not admitted since. It
// does not wait on a poll in progress.
func (c *Cache) RoundRemaining() int { return int(c.roundLeft.Load()) }

// NextRequest is the slot the spacing gives the next poll: one spacing after
// the last poll's slot, and in the past while a poll could be admitted now.
// It waits on a poll in progress.
func (c *Cache) NextRequest() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.data.NextRequest
}

// finishRequest clears targeted and round requests for key, once Step has admitted its poll or
// the roster no longer lists it. The caller holds mu.
func (c *Cache) finishRequest(key string) {
	delete(c.targeted, key)
	if _, ok := c.round[key]; ok {
		delete(c.round, key)
		c.roundLeft.Store(int64(len(c.round)))
	}
}

// polled reports whether Step ever polls entry: every provider but
// anthropic-api, whose usage is metered rather than asked for.
func polled(entry client.Entry) bool {
	return entry.Provider != client.ProviderAnthropicAPI && entry.APICredit == nil
}
