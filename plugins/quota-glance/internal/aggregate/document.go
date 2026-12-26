// Package aggregate turns one quota-cache snapshot, its published credit state
// and the host's credential roster into the document the dashboard renders.
//
// Everything here is pure: Build takes the current instant as an argument and
// nothing in this package calls time.Now(). That is what makes the golden tests
// meaningful, and it is enforced by a test.
//
// The one conversion that matters: quota-cache reports USED capacity on 0-100,
// and this document reports REMAINING capacity as a fraction on 0-1 plus a
// rounded percent. The inversion happens exactly once, in remainingOf.
package aggregate

import (
	"time"

	qc "github.com/NoorChasib/cpa-plugins/plugins/quota-cache/client"
)

// SchemaVersion is the version of the document below. Evolution is additive;
// a breaking change bumps this.
const SchemaVersion = 1

// Stale reasons. staleReason is null when stale is false.
const (
	ReasonNeverObserved     = "neverObserved"
	ReasonCacheMissing      = "cacheMissing"
	ReasonCacheStale        = "cacheStale"
	ReasonSchemaUnsupported = "snapshotSchemaUnsupported"
	// ReasonRosterUnavailable means the host could not list credentials. The
	// snapshot may be perfectly readable; without the roster there is nothing
	// to attribute it to.
	ReasonRosterUnavailable = "rosterUnavailable"
)

// Levels. The threshold lives here, not in CSS, so every client agrees.
const (
	LevelOK       = "ok"
	LevelLow      = "low"
	LevelCritical = "critical"
)

// Activity intensity tiers, the ink ramp for one bucket of the request strip.
// The thresholds that place a bucket on this ramp are in build.go, beside the
// capacity thresholds they follow.
const (
	IntensityNone   = 0
	IntensityLow    = 1
	IntensityMedium = 2
	IntensityHigh   = 3
)

// Trends.
const (
	TrendUp      = "up"
	TrendDown    = "down"
	TrendFlat    = "flat"
	TrendUnknown = "unknown"
)

// Credential statuses and per-entry states.
const (
	StatusOK          = "ok"
	StatusError       = "error"
	StatusUnsupported = "unsupported"
	StatusDisabled    = "disabled"
	StatusUnavailable = "unavailable"
	// StatusPending is a credential quota-cache knows about but has not yet
	// polled successfully. It is not an error and has no data.
	StatusPending = "pending"
	StateStale    = "stale"
	// StateNoData is a row entry with nothing behind it: the credential is in
	// the roster and reported other windows, but not this one. It exists so
	// every card lists every credential — a credential silently missing from a
	// card is indistinguishable from one the operator forgot to add.
	StateNoData = "noData"
)

// Reset display hints. A reset instant slightly in the past is normal between a
// window resetting and the next poll, so the client is told not to run a
// countdown rather than left to render a negative one.
const (
	HintCountdown = "countdown"
	HintNone      = "none"
)

// Identity is one credential as the host reports it. quota-glance takes display
// concerns from here and quota from the snapshot.
type Identity struct {
	AuthIndex   string
	Provider    string
	Label       string
	Email       string
	Disabled    bool
	Unavailable bool
	// Recent is CPA's rolling request counter for this credential, oldest
	// bucket first. It is the one part of the roster that answers a question
	// the snapshot cannot: which credential CPA is actually routing to. Empty
	// when the host does not report it.
	Recent []RecentRequest
}

// RecentRequest is one bucket of that counter.
//
// Label is the host's own range in the CPA process's local time, "14:50-15:00".
// It carries no date and no zone, so it is never parsed into an instant — only
// the width between its halves is read, which is the same in any zone.
type RecentRequest struct {
	Label   string
	Success int64
	Failed  int64
}

// Sample is one observation of what one credential counted as in one row's
// mean, used for trend. Remaining keeps its name because the history is
// persisted under it.
type Sample struct {
	AuthIndex string    `json:"authIndex"`
	WindowKey string    `json:"windowKey"`
	At        time.Time `json:"at"`
	Remaining float64   `json:"remaining"`
}

// Document is the response body of GET .../summary.
type Document struct {
	Warmup           *WarmupStatus `json:"warmup,omitempty"`
	SchemaVersion    int           `json:"schemaVersion"`
	GeneratedAtEpoch int64         `json:"generatedAtEpoch"`
	// ObservedAtEpoch is the newest successful observation across every
	// credential; NextAttemptEpoch is the soonest poll quota-cache has
	// scheduled. The dashboard header reads "observed 4m ago · next attempt in
	// 11m" from exactly these two. They are here rather than derived in the
	// client because deriving them means a max and a min across every entry,
	// and two clients doing that arithmetic separately is how they come to
	// disagree. Both are null when there is nothing to report.
	ObservedAtEpoch  *int64       `json:"observedAtEpoch"`
	NextAttemptEpoch *int64       `json:"nextAttemptEpoch"`
	Stale            bool         `json:"stale"`
	StaleReason      *string      `json:"staleReason"`
	Counters         Counters     `json:"counters"`
	Credentials      []Credential `json:"credentials"`
	Providers        []Provider   `json:"providers"`
	// Balances are prepaid accounts that belong to no CPA credential — today,
	// the OpenRouter account quota-cache reads with a management key of its
	// own. Always an array; empty when none is configured. They take no part in
	// the header instants, the counters, or staleReason above, which all
	// describe credentials: each balance carries its own.
	Balances []Balance `json:"balances"`
	// APICredits is the monthly Claude API credit of the Console
	// organizations quota-cache lists, as Quota Cache publishes it, read-only.
	// Null when Quota Cache lists none, and, without a state from it, when the
	// snapshot has no anthropic-api entry. Like Balances it takes no part in
	// the header instants, the counters, or staleReason; each account carries
	// its own.
	APICredits *APICredits `json:"apiCredits"`
	// OpenAIAPICredits is the monthly OpenAI API credit of the OpenAI
	// organizations Quota Cache lists, as it publishes it in
	// snapshot.openai-credits.json, read-only: the same shape as APICredits,
	// with provider "openai-api". Absent rather than null when Quota Cache
	// lists none or there is no usable OpenAI state, because there is no
	// fallback card to stand in for it and a client older than the key reads
	// the document as it always has. Like APICredits it takes part in no
	// counter or header instant, and adding it did not bump SchemaVersion.
	OpenAIAPICredits *APICredits `json:"openaiApiCredits,omitempty"`
	// GoogleCloudCredits is the Google Cloud credit of the Cloud Billing
	// accounts Quota Cache lists, as it publishes it in
	// snapshot.google-credits.json, read-only: the same shape as APICredits,
	// with provider "google-cloud" and grantModel "stacking". Absent rather
	// than null when Quota Cache lists none or there is no usable Google
	// state, for the same reasons as OpenAIAPICredits, and adding it did not
	// bump SchemaVersion either.
	GoogleCloudCredits *APICredits `json:"googleCloudCredits,omitempty"`
	// RenewalOrphans are renewal dates Quota Cache stores for credentials the
	// roster no longer lists, oldest updatedAt first. Always an array.
	RenewalOrphans []RenewalOrphan `json:"renewalOrphans"`
	// StringsEscaped says CPA HTML-escaped every string in this response, so
	// a client decodes them before showing one. CPA does that to a management
	// answer while it holds the plugin to an RPC schema below 6, and never to
	// a resource answer, so only the copy the console path serves can say
	// true. It is the serving layer's to set; Build leaves it false.
	StringsEscaped bool `json:"stringsEscaped"`
}

// The API credit card is Quota Cache's published credit state, passed through:
// its client's types, under the names this document has always used, so the
// card's JSON is the summary contract's. Quota Cache works out every figure in
// it; quota-glance only judges it at the build instant (qc.CreditsAt) and marks
// it read-only. See apicredits.go.
type (
	APICredits        = qc.CreditDocument
	APICreditPricing  = qc.CreditPricing
	APICreditMeter    = qc.CreditMeter
	APICreditGap      = qc.CreditGap
	APICreditEditing  = qc.CreditEditing
	APICreditPool     = qc.CreditPool
	APICreditRefill   = qc.CreditRefill
	APICreditAccount  = qc.CreditAccount
	APICreditReading  = qc.CreditReading
	APICreditRefusals = qc.CreditRefusals
	APICreditSettings = qc.CreditSettings
	StoredReading     = qc.StoredReading
	APICreditUnlinked = qc.CreditUnlinked
	APICreditOrphan   = qc.CreditOrphan
	APICreditUnpriced = qc.CreditUnpriced
	// RenewalSetting is a Claude renewal date the operator entered, as Quota
	// Cache publishes it.
	RenewalSetting = qc.RenewalSetting
)

// RenewalOrphan is a renewal date stored for a credential the roster no
// longer lists.
type RenewalOrphan struct {
	ID             string `json:"id"`
	Date           string `json:"date"`
	Revision       string `json:"revision"`
	UpdatedAtEpoch int64  `json:"updatedAtEpoch"`
}

// Balance is the money left on one prepaid account.
//
// It is never a bar. The provider reports all-time totals, so a fraction would
// be a share of everything ever bought, which says nothing about whether the
// next request will be paid for. The amount is the headline, and the level is
// judged against the operator's own warn-below threshold.
type Balance struct {
	// ID is quota-cache's name for the account: a fingerprint of the key it is
	// read with, so it changes when the key is rotated.
	ID       string `json:"id"`
	Provider string `json:"provider"`
	Title    string `json:"title"`
	Order    int    `json:"order"`
	// Currency is ISO 4217. Every amount below is in it.
	Currency string `json:"currency"`
	// HasReading is false until a poll has succeeded. Every amount is then zero
	// and means nothing, and Level is "": render a dash, never $0.00, because an
	// unread balance and an empty one are opposite facts.
	HasReading bool `json:"hasReading"`
	// Remaining is Purchased minus Used, and is negative on an overdrawn
	// account. RemainingText is the same amount as the dashboard prints it.
	Remaining     float64 `json:"remaining"`
	RemainingText string  `json:"remainingText"`
	Purchased     float64 `json:"purchased"`
	Used          float64 `json:"used"`
	// WarnBelow is the configured threshold. Level is low below it and critical
	// once nothing is left.
	WarnBelow float64 `json:"warnBelow"`
	Level     string  `json:"level"`
	// Subtext is the line under the amount, already written out.
	Subtext          string   `json:"subtext"`
	ObservedAtEpoch  int64    `json:"observedAtEpoch"`
	NextAttemptEpoch int64    `json:"nextAttemptEpoch"`
	DataIssues       []string `json:"dataIssues"`
	State            string   `json:"state"`
}

type Counters struct {
	Credentials  int `json:"credentials"`
	ObservedOK   int `json:"observedOK"`
	ObserveError int `json:"observeError"`
}

// Credential is the flat catalog, sorted by weekly reset, soonest first. Every
// row's entries appear in this same order; the client does not re-sort.
type Credential struct {
	ID                string `json:"id"`
	Email             string `json:"email"`
	Provider          string `json:"provider"`
	Plan              string `json:"plan"`
	Status            string `json:"status"`
	LastObservedEpoch int64  `json:"lastObservedEpoch"`
	// Activity is what CPA has routed to this credential recently. It hangs off
	// the credential rather than off a row because a request is made against a
	// credential, not against a window: the same strip is correct on every card
	// the credential appears in. Null when the host reports no counter at all.
	Activity *Activity `json:"activity"`
	// ResetCredits is the account's banked rate-limit resets, and is null for
	// every credential that has none — which is every credential on a provider
	// with no such concept, and a Codex or Claude account that has not been
	// granted one. Null rather than a zero count, so a client renders nothing at
	// all rather than having to decide that "0 banked" is not worth a badge.
	ResetCredits *ResetCredits `json:"resetCredits"`
	// A confirmed Fable redemption can use the last banked reset. Keep its
	// result on the credential so it outlives the button.
	LastFableReset *FableRecovery `json:"lastFableReset,omitempty"`
	// RenewalAtEpoch is when the subscription renews or ends, for a provider
	// that reports it — Codex does — and an estimate of it for one that
	// reports only when the subscription began — Claude. Null when there is
	// neither, and null once a reported instant has passed: a renewal behind
	// us is a poll that has not yet seen the new one, and counting down past
	// zero to it would be wrong. An estimate is always the next one ahead.
	RenewalAtEpoch *int64 `json:"renewalAtEpoch"`
	// RenewalEstimated is true when RenewalAtEpoch is not the provider's date
	// but the next billing anniversary of the subscription's start, and false
	// otherwise, including when there is no renewal at all. A client must say
	// so beside the date: an anniversary is wrong for an account whose billing
	// date has moved since it subscribed, and nothing here can see that.
	RenewalEstimated bool `json:"renewalEstimated"`
	// RenewalSource says where RenewalAtEpoch comes from: "reported" by the
	// provider, "dashboard" for a date the operator entered on Quota Cache's
	// page, or "estimated" from the subscription's start; null when there is
	// no renewal. A reported date wins over the entered one, and the entered
	// one over the estimate (qc.SubscriptionRenewal).
	RenewalSource *string `json:"renewalSource"`
	// RenewalEstimateAtEpoch is the estimate for a Claude credential, the next
	// billing anniversary of the subscription's start, whatever RenewalSource
	// says, so the page can show it beside a date entered on Quota Cache's
	// page. Null for any other provider, and when quota-cache has not read a
	// start.
	RenewalEstimateAtEpoch *int64 `json:"renewalEstimateAtEpoch"`
	// RenewalEditable is always false: renewal dates are entered on Quota
	// Cache's page, never here. The field stays for the contract's shape.
	RenewalEditable bool `json:"renewalEditable"`
	// RenewalSetting is the renewal date Quota Cache stores for the
	// credential, used or not, and null when there is none.
	RenewalSetting *RenewalSetting `json:"renewalSetting"`
	// Credits is the prepaid or granted balance the account can spend beyond
	// its windows, and null for a provider that reports none. Codex reports
	// credits; Grok reports a prepaid dollar balance.
	Credits *Credits `json:"credits"`
}

// Credits is a credential's spendable balance, already written out.
//
// It is a figure rather than a bar for the same reason an OpenRouter balance
// is: there is no ceiling to take a fraction of. Display is the headline and
// is all a client needs; Amount and Unit are the same figure as data, for a
// client that wants to compare or sort rather than print.
type Credits struct {
	// Display is formatted for direct rendering: "57,706.15" for Codex
	// credits, "$12.40" for a dollar balance, "Unlimited" when the provider
	// says there is no limit.
	Display   string `json:"display"`
	Unlimited bool   `json:"unlimited"`
	// Amount is the exact decimal in Unit, unrounded and ungrouped, and "" when
	// Unlimited is true.
	Amount string `json:"amount"`
	// Unit is "credits" or "usd".
	Unit string `json:"unit"`
}

// ResetCredits is what a credential holds in banked rate-limit resets — Codex's
// rate-limit reset credits, or Claude's reset grants.
//
// It is not remaining capacity and never becomes a bar: it is a count of
// entitlements that, when one is spent, clear the account's windows outright.
// That is why it hangs off the credential beside the plan badge rather than
// appearing on any of the window cards it would reset.
type ResetCredits struct {
	// AvailableCount is at least 1 whenever this object exists.
	AvailableCount int `json:"availableCount"`
	// ExpiresAtEpoch and ExpiresInSeconds date the soonest credit that can
	// still be spent, and are null when the provider did not say — or, on
	// Codex, when every entry of Expiries has lapsed since Quota Cache's poll,
	// which a client shows as expired rather than undated. A banked
	// reset lapses — a Codex credit thirty days after it is granted, a Claude
	// grant at its own end date — so a count with no deadline beside it is the
	// shape in which they are quietly lost.
	ExpiresAtEpoch   *int64 `json:"expiresAtEpoch"`
	ExpiresInSeconds *int64 `json:"expiresInSeconds"`
	// Expiries dates each banked reset on its own, one entry per reset,
	// soonest first, so a client can list every deadline rather than only the
	// soonest. Its first entry still ahead of the build is ExpiresAtEpoch, and
	// when every entry has passed ExpiresAtEpoch is null.
	//
	// Always an array, never null, and never longer than AvailableCount: the
	// soonest AvailableCount of the dates Quota Cache read. Every one was ahead
	// of Quota Cache's poll; one that has passed since is still listed, with
	// ExpiresInSeconds zero or below, because the count read at that poll still
	// includes it — a client shows it as expired, never as undated. Shorter
	// than the count when some resets were not dated, which a client says
	// rather than implying they are safe. Empty for Claude, for a Codex account
	// whose inventory could not be read or dated nothing, and against a Quota
	// Cache older than 0.9.0, which does not publish them.
	Expiries []ResetExpiry `json:"expiries"`
	// Redeemable is false when this plugin cannot spend the credit on the
	// operator's behalf — the provider is not one it knows how to redeem on,
	// the credential is disabled in CPA, or redemption is switched off in
	// configuration. The count still shows; only the button goes. Clients must
	// not offer redemption without it.
	//
	// Always false on Claude, whose press must name a kind: there it is each
	// entry of Kinds that says whether that kind may be spent, and a client
	// offering one button for the whole count would be offering to spend a
	// reset of whichever kind the provider picked.
	Redeemable bool `json:"redeemable"`
	// Hold is the provider's reason, at the last poll, that none can be spent
	// right now: "notLimited", "cooldown", "paused" or "ineligible". Empty when
	// one can be, or when the provider does not say. It is a hint to print
	// beside the button, never a reason to hide it: the reading can be a poll
	// old, and the plugin checks the provider afresh before spending anything.
	Hold string `json:"hold"`
	// HoldUntilEpoch is when a "cooldown" hold lifts, and null otherwise.
	HoldUntilEpoch *int64 `json:"holdUntilEpoch"`
	// Kinds breaks the count down by what spending one does, one entry per
	// kind the account holds, full first, then Fable, weekly, 5-hour and any
	// the build cannot name (qc.ResetKindRank). Claude's resets are not all
	// alike — a full reset clears the 5-hour and weekly limits, a Fable reset
	// gives back to the weekly limit only what Fable used — and a press names
	// the kind it spends, so the kinds are what a client puts its buttons on.
	//
	// Always an array, never null: empty for Codex, whose credits are all one
	// sort, and empty for a Claude account whose Quota Cache is too old to say
	// which kind each reset is. A client must read that as "the kinds are not
	// known", never as "every reset is a full one", and offer no button for it.
	Kinds []ResetKind `json:"kinds"`
}

// ResetExpiry is one banked reset's deadline, read as ResetCredits'
// ExpiresAtEpoch and ExpiresInSeconds are: the instant, and the whole seconds
// from the build to it, rounded down. Zero or below for a reset that has
// lapsed since Quota Cache's poll — the build's clock and Codex's dates are
// both whole seconds, so one lapsing in the build's own second reads zero —
// which stays listed until the next poll takes it out of the count.
type ResetExpiry struct {
	ExpiresAtEpoch   int64 `json:"expiresAtEpoch"`
	ExpiresInSeconds int64 `json:"expiresInSeconds"`
}

// ResetKind is the part of a credential's banked resets that are of one kind.
// Each field means what the ResetCredits field of the same name means,
// restricted to that kind: the count and soonest expiry of this kind's, the
// reason none of this kind can be spent right now, and whether this dashboard
// may spend one of this kind.
type ResetKind struct {
	// Kind is "full", "fable", "weekly" or "session", or "unknown" for a
	// reset this build cannot classify. Read any other value as unknown.
	Kind string `json:"kind"`
	// AvailableCount is at least 1 whenever this entry exists.
	AvailableCount   int    `json:"availableCount"`
	ExpiresAtEpoch   *int64 `json:"expiresAtEpoch"`
	ExpiresInSeconds *int64 `json:"expiresInSeconds"`
	// Redeemable is the credential's own condition — redemption on, the
	// credential not disabled — and a kind a press may name. An "unknown"
	// entry is never redeemable: spending it would be a guess at what it
	// refills. It is counted so the account's total stays true, and the reader
	// is pointed at Claude Code, which can say what it is.
	Redeemable     bool          `json:"redeemable"`
	Hold           string        `json:"hold"`
	HoldUntilEpoch *int64        `json:"holdUntilEpoch"`
	FablePreview   *FablePreview `json:"fablePreview,omitempty"`
}

// Activity is one credential's recent request traffic, as a fixed ring of
// equal-width buckets, oldest first and newest last.
//
// It answers a question the quota figures cannot: a credential at 100% is
// either being routed to and keeping up, or not being routed to at all, and
// those are opposite facts about a pool that look identical on a capacity bar.
type Activity struct {
	// BucketSeconds is the width of each bucket and WindowSeconds the span of
	// all of them. Both are reported rather than assumed: the host owns the
	// ring, and a client that hardcoded "the last 3h20m" would mislabel the
	// strip the day CPA changed it.
	BucketSeconds int              `json:"bucketSeconds"`
	WindowSeconds int              `json:"windowSeconds"`
	Buckets       []ActivityBucket `json:"buckets"`
	// Success and Failed total the buckets, so a client never sums them to
	// print the count beside the strip.
	Success int64 `json:"success"`
	Failed  int64 `json:"failed"`
	// LastRequestAtEpoch is the end of the newest bucket with any traffic in
	// it, clamped to the build instant, and null when the whole window is
	// empty. It is an upper bound rather than an exact instant: the ring counts
	// per bucket and does not record when inside one a request landed.
	LastRequestAtEpoch *int64 `json:"lastRequestAtEpoch"`
	// Live is traffic in the bucket now in progress — the closest this data can
	// come to "right now". It is served rather than derived because deriving it
	// means knowing which bucket is current, which is the one thing the labels
	// do not say.
	Live bool `json:"live"`
}

// ActivityBucket is one interval of the ring. A bucket that saw nothing is
// present with zeroes rather than omitted: the gaps are half of what the strip
// says, and a ring with its empty buckets removed is a different shape.
type ActivityBucket struct {
	Success int64 `json:"success"`
	Failed  int64 `json:"failed"`
	// Intensity places the bucket on the strip's ink ramp, 0 for no traffic up
	// to 3 for the busiest. Like every other threshold in this document it is
	// decided here, so two clients cannot ink the same bucket differently.
	// Clamp an unknown value to the top of the ramp you implement.
	Intensity int `json:"intensity"`
}

type Provider struct {
	ID              string `json:"id"`
	Title           string `json:"title"`
	Order           int    `json:"order"`
	CredentialCount int    `json:"credentialCount"`
	Rows            []Row  `json:"rows"`
}

// Row is one window across the provider's credentials. Matched is false for a
// raw: window, which the client renders generically.
type Row struct {
	RowID     string     `json:"rowId"`
	Title     string     `json:"title"`
	Order     int        `json:"order"`
	Matched   bool       `json:"matched"`
	Aggregate Aggregate  `json:"aggregate"`
	Entries   []RowEntry `json:"entries"`
}

// Aggregate carries both a fraction and a rounded percent so the bar width and
// the printed label cannot disagree. MemberCount counts the credentials the
// mean was taken over — those with a reading for this window that are not held
// out — and ExcludedCount the rest. The two always sum to the provider's
// credential count, which is also the length of Entries.
type Aggregate struct {
	RemainingFraction float64 `json:"remainingFraction"`
	RemainingPercent  int     `json:"remainingPercent"`
	MemberCount       int     `json:"memberCount"`
	ExcludedCount     int     `json:"excludedCount"`
	// HeldOutCount is the part of ExcludedCount that has a reading but is left
	// out of the mean regardless: on Claude's session row, the accounts whose
	// weekly is spent. The rest of ExcludedCount is the credentials with no
	// reading. Zero on every other row.
	HeldOutCount          int    `json:"heldOutCount"`
	Level                 string `json:"level"`
	Trend                 string `json:"trend"`
	SoonestResetAtEpoch   *int64 `json:"soonestResetAtEpoch"`
	SoonestResetInSeconds *int64 `json:"soonestResetInSeconds"`
	ProjectedGainPercent  int    `json:"projectedGainPercent"`
	// ProjectedGainFraction is the same gain unrounded, on the same 0-1 scale
	// as RemainingFraction, so a client drawing what the next reset returns
	// sizes it from this and prints ProjectedGainPercent beside it — the pair
	// that keeps every other bar and label in this document in agreement.
	ProjectedGainFraction float64 `json:"projectedGainFraction"`
	// ReturningAccountCount counts weekly-blocked accounts becoming usable at
	// the next recovery. Their return can lower the mean while adding capacity.
	ReturningAccountCount int `json:"returningAccountCount,omitempty"`
	// FullAtEpoch is when the row would read 100% if nothing more were used:
	// the latest reset among the members below full. On Claude's Fable row a
	// member waits for its weekly's reset as well, when that is below full.
	// Null when every member is already full, when a reset a member below full
	// waits for has no instant (that window does not refill on a schedule), or
	// when there is nothing ahead to count down to. It is the far end of the
	// recovery SoonestResetAtEpoch begins.
	FullAtEpoch   *int64 `json:"fullAtEpoch"`
	FullInSeconds *int64 `json:"fullInSeconds"`
	Subtext       string `json:"subtext"`
}

type RowEntry struct {
	CredentialID string `json:"credentialId"`
	// HasReading is false when this credential reported no observation for this
	// window. Everything numeric below is then zero and means nothing: render a
	// dash, not 0%. Level is "" in that case rather than the level zero would
	// compute to, so a client that ignores this flag shows a neutral row rather
	// than a confident red one.
	HasReading        bool    `json:"hasReading"`
	RemainingFraction float64 `json:"remainingFraction"`
	RemainingPercent  int     `json:"remainingPercent"`
	Level             string  `json:"level"`
	// HeldOut is true for an entry with a reading that the row's mean leaves
	// out: on Claude's session row, an account whose weekly is spent, whose
	// session can read 100% with nothing able to use it. The figures above are
	// still its real reading; its current PoolShare is zero. Its weekly reset
	// may restore usable capacity in the forecast while it remains held out now.
	// False on every other row.
	HeldOut bool `json:"heldOut"`
	// PooledFraction is what this credential counts as in the row's mean, and
	// PooledPercent the same figure as printed. Both equal RemainingFraction
	// and RemainingPercent on every row but Claude's Fable, where an account
	// counts as the lesser of its Fable and its weekly remaining, since it
	// cannot spend more Fable than its weekly allows. A held-out entry's is its
	// own reading, though the mean leaves it out. Zero with no reading.
	PooledFraction float64 `json:"pooledFraction"`
	PooledPercent  int     `json:"pooledPercent"`
	// PoolShare is this credential's slice of the row's aggregate, on the
	// row's 0-1 scale: across a row's entries the shares sum to the
	// aggregate's RemainingFraction, so a pooled bar is these laid end to end.
	// Zero for an entry with no reading or held out, neither of which is in
	// the mean.
	PoolShare float64 `json:"poolShare"`
	// RecoveryShare is what the row regains from this credential at its next
	// recovery, on the same scale, and zero unless ResetsNext. Across a row the
	// shares sum to the aggregate's ProjectedGainFraction: the next reset's
	// return, credential by credential.
	RecoveryShare float64 `json:"recoveryShare"`
	// ResetsNext is true for every credential whose window resets at the
	// row's soonest reset or within the minute after it — on Claude's Fable
	// row, whose Fable window or weekly does — the ones that recovery is made
	// of. True even for a credential whose reset returns nothing, full already
	// or still held down by its weekly: it is still the next thing to happen to
	// the row.
	ResetsNext       bool     `json:"resetsNext"`
	RecoveryKind     string   `json:"recoveryKind,omitempty"`
	ResetAtEpoch     *int64   `json:"resetAtEpoch"`
	ResetInSeconds   *int64   `json:"resetInSeconds"`
	ResetDisplayHint string   `json:"resetDisplayHint"`
	ObservedAtEpoch  int64    `json:"observedAtEpoch"`
	NextAttemptEpoch int64    `json:"nextAttemptEpoch"`
	SourceWindowKey  string   `json:"sourceWindowKey"`
	SourceModel      *string  `json:"sourceModel"`
	DataIssues       []string `json:"dataIssues"`
	State            string   `json:"state"`
}
