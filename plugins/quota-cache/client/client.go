// Package client reads the quota-cache snapshot without making network requests.
// It is safe to import into independent native plugins: no cache or poller is
// created in the consuming library.
package client

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"time"
)

const DefaultPath = "plugins/data/quota-cache/snapshot.json"
const MaxBytes = 4 << 20

var ErrUnavailable = errors.New("quota cache unavailable, stale, or waiting for refresh")

// Canonical window keys. quota-cache normalizes every provider's free-form
// window identifiers into this vocabulary at collection time so that no
// consumer ever pattern-matches an upstream string. A window with no canonical
// meaning is emitted as WindowRawPrefix+provider+":"+original rather than
// dropped, so an unrecognized upstream window is visible before it is understood.
const (
	WindowSession      = "session"       // short rolling window; Claude's 5-hour limit
	WindowWeekly       = "weekly"        // the regular multi-day window; mirrors Entry.Percent
	WindowWeeklyFable  = "weekly_fable"  // Claude's separate 7-day Fable/Opus allowance
	WindowModelSession = "model_session" // per-model short window; Model is set
	WindowModelWeekly  = "model_weekly"  // per-model multi-day window; Model is set
	WindowCredits      = "credits"       // consumable balance rather than a rate window
	WindowMonthly      = "monthly"       // calendar-month window, where a provider exposes one
	WindowRawPrefix    = "raw:"
)

// EntryWindow is one canonical quota window. It is a separate type from Window,
// which remains the verbatim per-provider projection under Entry.Quota.
//
// UsedPercent is USED capacity on 0-100, the same convention as Entry.Percent
// and clamped the same way. Consumers that display remaining capacity must
// invert it exactly once.
//
// ObservedAt is per window because windows for one credential can be observed
// at different times; an entry-level timestamp alone would overstate freshness.
type EntryWindow struct {
	Key         string  `json:"key"`
	Title       string  `json:"title,omitempty"`
	Model       string  `json:"model,omitempty"`
	UsedPercent float64 `json:"used_percent"`
	// No omitempty: it has no effect on time.Time, and promising otherwise in
	// the tag hides the real contract. A window with no reset instant
	// serializes as the zero time, exactly as Entry.ResetAt above always has.
	// Readers must treat the zero time as "unknown", never as a date — a
	// client converting it to epoch seconds gets a date in 1 BC.
	ResetAt    time.Time `json:"reset_at"`
	ObservedAt time.Time `json:"observed_at"`
	// LastError is reserved for a per-window failure. No provider currently
	// reports one; entry-level LastError covers a failed poll.
	LastError string `json:"last_error,omitempty"`
}

type Entry struct {
	Quota       *Quota    `json:"quota,omitempty"`
	Provider    string    `json:"provider"`
	AuthIndex   string    `json:"auth_index"`
	Percent     float64   `json:"used_percent"`
	ResetAt     time.Time `json:"reset_at"`
	ObservedAt  time.Time `json:"observed_at"`
	LastAttempt time.Time `json:"last_attempt"`
	NextAttempt time.Time `json:"next_attempt"`
	LastError   string    `json:"last_error,omitempty"`
	Failures    int       `json:"failures"`

	// Additive schema-1 fields. Readers built before these existed ignore them;
	// snapshots written before they existed decode them as zero values.
	// Percent and ResetAt keep their exact prior meaning: the regular weekly
	// window. They are never repurposed.
	Windows  []EntryWindow `json:"windows,omitempty"`
	Plan     string        `json:"plan,omitempty"`
	TierName string        `json:"tier_name,omitempty"`
	// Pointer because omitempty does not apply to time.Time: a value field
	// would write "0001-01-01T00:00:00Z" into every entry of every provider
	// that has no renewal concept. Nil means unknown.
	//
	// For Codex this is when the subscription is paid up to: the account
	// endpoint's figure when one has been read, else the id_token claim the
	// credential carries, else the spend-control limit's reset. The first two
	// are used only while they are still ahead of the poll.
	RenewalAt *time.Time `json:"renewal_at,omitempty"`
	// AccountDetails is what the slow account endpoints last said. Plan and
	// RenewalAt above already include it; it is kept separately so the next
	// poll, or the next process, knows when it was read and does not ask again.
	AccountDetails *AccountDetails `json:"account_details,omitempty"`
	// APICredit is the Claude Console organization of an anthropic-api entry
	// as listed on quota-cache's page: its label, position and Organization
	// ID. It is nil on every other provider. It is rewritten at every scan
	// from that list, so unlike Quota it is current although the organization
	// is never polled. quota-cache 0.1.x also wrote the monthly credit and
	// refill date of its claude-api-credits configuration here; the figures in
	// force are in the credit state (CreditsPath). See APICredit.
	APICredit *APICredit `json:"api_credit,omitempty"`
	// OpenAICosts is the openai-costs entry's last good read of OpenAI's cost
	// report, and nil on every other provider. Like Quota it is replaced by
	// each successful poll and kept, under last_error, by a failed one. See
	// ProviderOpenAICosts.
	OpenAICosts *OpenAICostReport `json:"openai_costs,omitempty"`
}

// AccountDetails are the facts about an account that rarely change and cost a
// request of their own to learn: Claude's plan and when its subscription
// began, Codex's subscription renewal, Grok's plan name. The usage response
// either lacks them or carries a weaker spelling, and asking on every poll
// would multiply the requests made against each credential for an answer that
// changes once a month at most.
//
// They are read at most once per credential every six hours. A read that fails
// leaves the last good value in place, so a value here may be older than
// CheckedAt; a read that answers without the value clears it.
type AccountDetails struct {
	// CheckedAt is when the account endpoints were last asked, whether or not
	// they answered. It is what spaces the reads.
	CheckedAt time.Time `json:"checked_at"`
	// Plan is the plan as the account endpoint names it: a Claude token
	// ("team", "enterprise", "max_20x", "max_5x", "max", "pro", "free") or
	// Grok's display name ("SuperGrok Heavy"). Empty until a read supplies one,
	// and empty again once a read answers without one.
	Plan string `json:"plan,omitempty"`
	// RenewalAt is when a Codex subscription is paid up to, as its
	// subscription endpoint reports. Nil until a read supplies one still ahead,
	// and nil again once a read answers without one.
	RenewalAt *time.Time `json:"renewal_at,omitempty"`
	// SubscriptionStartedAt is when a Claude subscription began, as the
	// profile endpoint's organization.subscription_created_at reports it.
	//
	// Anthropic reports no renewal date for a Claude subscription — neither
	// Claude Code nor the CPA management centre shows one — and this is the
	// nearest fact it does report. A consumer may estimate the next renewal
	// from it, as the next anniversary of the start at Quota.BillingPeriod's
	// cadence, and must say it is an estimate: a billing date that has moved
	// since the subscription began is invisible here.
	//
	// It is the start, not a renewal, so it is kept whether it is past or not
	// and is never written to Entry.RenewalAt. Nil until a read supplies a
	// plausible date, and nil again once a read answers without one.
	SubscriptionStartedAt *time.Time `json:"subscription_started_at,omitempty"`
}

type Snapshot struct {
	Schema           int                  `json:"schema"`
	WrittenAt        time.Time            `json:"written_at"`
	NextRequest      time.Time            `json:"next_request"`
	ProviderCooldown map[string]time.Time `json:"provider_cooldown"`
	Entries          map[string]Entry     `json:"entries"`
	Totals           Totals               `json:"totals"`
	History          []Poll               `json:"history,omitempty"`
}

// Additive v1 fields: old readers ignore these, and old snapshots start with
// zero counters. Never store credentials, request headers, or response bodies.
type Totals struct {
	Attempts   uint64 `json:"attempts"`
	Requests   uint64 `json:"requests"`
	Successes  uint64 `json:"successes"`
	Failures   uint64 `json:"failures"`
	RateLimits uint64 `json:"rate_limits"`
}

type Poll struct {
	Provider    string    `json:"provider"`
	AuthIndex   string    `json:"auth_index"`
	StartedAt   time.Time `json:"started_at"`
	FinishedAt  time.Time `json:"finished_at"`
	DurationMS  int64     `json:"duration_ms"`
	RequestSent bool      `json:"request_sent"`
	HTTPStatus  int       `json:"http_status,omitempty"`
	Outcome     string    `json:"outcome"`
	Error       string    `json:"error,omitempty"`
}

func Key(provider, authIndex string) string { return provider + ":" + authIndex }

// readRegular only reports the caller's missing-file error when Lstat
// finds no file. A failure after that, even a disappearance, is an outage.
func readRegular(path string, limit int, missing error) ([]byte, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, missing
	}
	if err != nil || !info.Mode().IsRegular() {
		return nil, ErrUnavailable
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, ErrUnavailable
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, int64(limit)+1))
	if err != nil || len(raw) > limit {
		return nil, ErrUnavailable
	}
	return raw, nil
}

func Load(path string) (Snapshot, error) {
	raw, err := readRegular(path, MaxBytes, ErrUnavailable)
	if err != nil {
		return Snapshot{}, err
	}
	var snapshot Snapshot
	if json.Unmarshal(raw, &snapshot) != nil || snapshot.Schema != 1 || snapshot.Entries == nil || snapshot.ProviderCooldown == nil {
		return Snapshot{}, ErrUnavailable
	}
	return snapshot, nil
}

// ReadFresh returns the original provider observation time. Reading an old
// snapshot never makes it fresh; consumers must not fall back to provider HTTP.
func ReadFresh(path, provider, authIndex string, now time.Time, maxAge time.Duration) (Entry, error) {
	snapshot, err := Load(path)
	if err != nil {
		return Entry{}, err
	}
	return snapshot.Fresh(provider, authIndex, now, maxAge)
}

// Fresh checks one weekly observation in an already loaded snapshot. A poll
// may use the same snapshot for multiple accounts at the same observation time.
func (snapshot Snapshot) Fresh(provider, authIndex string, now time.Time, maxAge time.Duration) (Entry, error) {
	entry, ok := snapshot.Entries[Key(provider, authIndex)]
	if !ok || entry.Provider != provider || entry.AuthIndex != authIndex || maxAge <= 0 ||
		entry.ObservedAt.IsZero() || entry.ObservedAt.After(now) || now.Sub(entry.ObservedAt) > maxAge ||
		entry.LastError != "" || !(entry.Percent >= 0 && entry.Percent <= 100) ||
		(!entry.ResetAt.IsZero() && !entry.ResetAt.After(now)) {
		return Entry{}, ErrUnavailable
	}
	return entry, nil
}
