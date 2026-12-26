// The summary document, mirroring plugins/quota-glance/internal/aggregate.
// docs/summary-contract.md is the reference; the short version is that
// everything here is already computed and this app only renders it.
//
// Enums are widened with `(string & {})` on purpose. The contract evolves
// additively and promises new enum values without a schemaVersion bump, so an
// unknown level or state has to fall through to a neutral rendering rather than
// fail to type-check or throw.

type Open<T extends string> = T | (string & {})

export const SUPPORTED_SCHEMA = 1

export type Level = Open<"ok" | "low" | "critical">
export type Trend = Open<"up" | "down" | "flat" | "unknown">
export type EntryState = Open<"ok" | "error" | "stale" | "noData" | "pending" | "unsupported">
export type ResetDisplayHint = Open<"countdown" | "none">
export type StaleReason = Open<
  "neverObserved" | "cacheMissing" | "cacheStale" | "snapshotSchemaUnsupported" | "rosterUnavailable"
>
export type CredentialStatus = Open<"ok" | "error" | "pending" | "unsupported" | "disabled" | "unavailable">

export interface Counters {
  credentials: number
  observedOK: number
  observeError: number
}

export interface Credential {
  id: string
  email: string
  provider: string
  plan: string
  status: CredentialStatus
  lastObservedEpoch: number
  /**
   * What CPA has routed here recently, or null when the host reports no such
   * counter at all — an older CPA. Null is not "nothing arrived": a credential
   * nothing arrived at has a full ring of empty buckets, and the difference is
   * the difference between "idle" and "unknown".
   */
  activity: Activity | null
  /**
   * Banked rate-limit resets this account holds, or null when it holds none —
   * which is every credential on a provider that has no such thing, and every
   * Codex or Claude account that has not been granted one. Null is the signal
   * to render nothing at all, rather than a badge reading zero.
   */
  resetCredits: ResetCredits | null
  /** This week's last confirmed Fable reset, even after the final grant is spent. */
  lastFableReset?: FableRecovery
  /**
   * When the account's subscription renews or ends, or null when there is
   * nothing to say. Codex reports its own date; Claude reports none, and gets
   * an estimate instead (`renewalEstimated`). An instant, so the page ticks
   * the distance to it like every other countdown.
   */
  renewalAtEpoch: number | null
  /**
   * True when `renewalAtEpoch` is not the provider's date but the next
   * billing anniversary of when the subscription began, which is all
   * Anthropic reports. It must be shown as an estimate: a billing date that
   * has moved since the subscription started is invisible to the server.
   * Optional because a plugin built before it sends no such field, and every
   * renewal it sent was the provider's own.
   */
  renewalEstimated?: boolean
  /**
   * Where `renewalAtEpoch` comes from: the provider's own date, one entered
   * on Quota Cache's page ("dashboard"), or the estimate; null with no
   * renewal. Optional because an older plugin sends none.
   */
  renewalSource?: "reported" | "dashboard" | "estimated" | (string & {}) | null
  /**
   * A Claude credential's estimate, the next billing anniversary of when the
   * subscription began, whatever `renewalSource` says. Null for any other
   * provider and when no start is known; absent from an older plugin.
   */
  renewalEstimateAtEpoch?: number | null
  /** Always false from 0.8.0: renewal dates are entered on Quota Cache's page, never here. */
  renewalEditable?: boolean
  /** The renewal date entered on Quota Cache's page, used or not; null when none. */
  renewalSetting?: RenewalSetting | null
  /**
   * The credit balance the provider reports for this account, or null when it
   * reports none. Codex accounts carry ChatGPT credits and Grok accounts a
   * prepaid dollar balance. A figure to print, never a bar: there is no
   * allowance for it to be a fraction of.
   */
  credits: Credits | null
}

/** A renewal date entered on Quota Cache's page, as Quota Cache keeps it. */
export interface RenewalSetting {
  /** YYYY-MM-DD. */
  date: string
  revision: string
  updatedAtEpoch: number
}

/** A renewal date stored for a credential CPA no longer lists. */
export interface RenewalOrphan extends RenewalSetting {
  id: string
}

/**
 * A credential's own credit balance. Not to be confused with `ResetCredits`,
 * which are banked resets, or with `Balance`, which is a prepaid account that
 * belongs to no credential at all.
 */
export interface Credits {
  /**
   * Already formatted by the server — "57,706.15", "$12.40", "Unlimited" — so
   * every client prints the same figure the same way.
   */
  display: string
  unlimited: boolean
  /** The provider's decimal, in `unit`. Empty when unlimited. */
  amount: string
  unit: Open<"credits" | "usd">
}

/**
 * Why a banked reset cannot be spent right now, by the provider's word at the
 * last poll: not at a limit, cooling down, paused, ineligible. Empty when one
 * can be or the provider does not say.
 */
export type ResetHold = "" | "notLimited" | "cooldown" | "paused" | "ineligible" | (string & {})

/**
 * What spending a Claude banked reset does, as Claude Code names it: a full
 * reset clears the 5-hour and weekly limits; a Fable reset gives back to the
 * weekly limit what Fable used; a weekly or a 5-hour reset clears that one.
 * "unknown" is a grant Quota Cache could not classify with confidence, which
 * is counted and never offered. Open like every enum here, because Claude may
 * name a kind this bundle has never seen.
 */
export type ResetKind = "full" | "fable" | "weekly" | "session" | "unknown" | (string & {})

/**
 * The part of an account's banked resets that are of one kind. Each field
 * means what ResetCredits' does, restricted to that kind.
 */
export interface ResetKindCredits {
  kind: ResetKind
  /** Only on a Fable grant with comparable weekly and Fable readings. */
  fablePreview?: FablePreview
  /** At least 1: a kind the account holds none of is not listed. */
  availableCount: number
  expiresAtEpoch: number | null
  expiresInSeconds: number | null
  /**
   * Whether this dashboard may spend one of this kind. Never true for
   * "unknown", nor for a kind the plugin cannot name in a press.
   */
  redeemable: boolean
  hold: ResetHold
  holdUntilEpoch: number | null
}

/**
 * Entitlements that clear this account's windows when one is spent. Not
 * capacity, and never drawn as a bar. On Codex, spending one resets the
 * session and weekly windows outright and moves the weekly reset date. On
 * Claude what it clears and when it can be spent depend on the grant.
 */
export interface ResetCredits {
  /** At least 1 whenever this object exists. */
  availableCount: number
  /**
   * The soonest credit that can still be spent. Null when the provider did not
   * date it — a Codex banked reset lapses thirty days after it is granted and
   * a Claude grant has an end date of its own, so the absence of a deadline is
   * worth rendering differently from a distant one.
   */
  expiresAtEpoch: number | null
  expiresInSeconds: number | null
  /**
   * Each Codex reset's own deadline, one entry per reset, soonest first: a
   * Codex account's credits lapse one by one, thirty days after each was
   * granted, so the soonest alone says nothing about the rest. Its first entry
   * still ahead of the build is `expiresAtEpoch`, and it is the one a Codex
   * press is expected to spend: the plugin consumes the credit closest to
   * lapsing among those Codex still lists as available. Any
   * before it lapsed after Quota Cache's poll and are still in the count until
   * the next one: show them as expired.
   *
   * Never longer than `availableCount`, and shorter when some were not dated —
   * a remainder to show as undated, never as safe. Empty on Claude, whose
   * dates are on `kinds`, and against a Quota Cache older than 0.9.0, which
   * dates only the soonest. Optional because a plugin older than 0.14.0 sends
   * no such field; read it with resetExpiries.ts's expiryList.
   */
  expiries?: ResetExpiry[]
  /**
   * Whether this dashboard may spend it. False when redeeming is switched off,
   * when the credential is parked, or when it is not one this plugin can
   * authenticate. The count still shows; only the button goes. Never offer
   * redemption without this.
   *
   * Always false on Claude, whose press has to name a kind: there it is each
   * entry of `kinds` that says.
   */
  redeemable: boolean
  /**
   * The provider's reason, at the last poll, that none can be spent right
   * now. Empty when one can be or the provider does not say. A hint printed
   * beside the button, never a reason to hide it: the plugin checks the
   * provider afresh before spending anything.
   */
  hold: ResetHold
  /** When a "cooldown" hold lifts, or null. */
  holdUntilEpoch: number | null
  /**
   * The same resets by kind, one entry per kind held, in the order they are
   * shown: full, Fable, weekly, 5-hour, then anything unrecognised. Always
   * empty on Codex, whose resets are all one sort. Empty on Claude too when
   * Quota Cache is older than the kinds, which means "not known" and never
   * "all full": nothing is offered until it is known. Optional because an
   * older plugin sends no such field; read it with resetKinds.ts's kindsOf.
   */
  kinds?: ResetKindCredits[]
}

/**
 * One banked reset's deadline, read as ResetCredits' own pair is: the
 * instant, and the whole seconds from the build to it, zero or below for one
 * that lapsed after Quota Cache's poll. The page ticks its countdown from the
 * instant.
 */
export interface ResetExpiry {
  expiresAtEpoch: number
  expiresInSeconds: number
}

export interface FablePreview {
  usedPercent: number
  weeklyRemainingPercent: number
  estimatedWeeklyGainPoints: number
  sessionRemainingPercent?: number
  observedAtEpoch: number
  weeklyResetAtEpoch: number
}

export interface FableRecovery {
  confirmedAtEpoch: number
  weeklyResetAtEpoch: number
  weeklyBeforePercent: number
  estimatedWeeklyGainPoints?: number
  cachedBefore?: boolean
  weeklyAfterPercent?: number
  sessionAfterPercent?: number
  observedAtEpoch?: number
}

/** One bucket of the ring. Empty buckets are present, and are half the shape. */
export interface ActivityBucket {
  success: number
  failed: number
  /** 0 for no traffic up to 3 for the busiest bucket in the provider. */
  intensity: number
}

export interface Activity {
  /** Both served, so nothing here has to assume CPA's current ring shape. */
  bucketSeconds: number
  windowSeconds: number
  /** Oldest first. The last bucket is the one in progress. */
  buckets: ActivityBucket[]
  success: number
  failed: number
  /** Upper bound on the last request; null when the window is empty. */
  lastRequestAtEpoch: number | null
  /** Traffic in the bucket in progress — as close to "now" as this data goes. */
  live: boolean
}

export interface Aggregate {
  remainingFraction: number
  remainingPercent: number
  /** Credentials the mean covers, and the rest. They sum to `entries.length`. */
  memberCount: number
  excludedCount: number
  level: Level
  trend: Trend
  soonestResetAtEpoch: number | null
  soonestResetInSeconds: number | null
  projectedGainPercent: number
  returningAccountCount?: number
  /**
   * The same gain unrounded, on the 0-1 scale of `remainingFraction`. The
   * width of what the next reset returns comes from this; the label beside it
   * prints `projectedGainPercent`. Absent from a plugin older than the pooled
   * bar, which then draws no such mark rather than inventing one.
   */
  projectedGainFraction?: number
  /**
   * When the row would read 100% if nothing more were used — the latest reset
   * among the members below full, and on Claude's Fable row a member's weekly
   * reset as well when its weekly is below full — or null when that cannot be
   * said: every member already full, or a reset one below full waits for has
   * no instant at all.
   */
  fullAtEpoch?: number | null
  fullInSeconds?: number | null
  /**
   * The part of `excludedCount` that does have a reading but was held out of
   * the mean — on Claude's session row, the accounts whose weekly limit is
   * spent — so the rest of `excludedCount` is the credentials with no reading.
   * Zero on every other row. Absent from an older plugin, whose every
   * exclusion was a missing reading.
   */
  heldOutCount?: number
  /** The recovery as one sentence, for printing whole. Never parsed. */
  subtext: string
}

export interface RowEntry {
  credentialId: string
  /**
   * False when this credential reported nothing for this window. Every numeric
   * field below is then zero and means nothing — print a dash, not 0% — and
   * `level` is "", which falls through to the neutral rendering every unknown
   * enum value gets.
   */
  hasReading: boolean
  remainingFraction: number
  remainingPercent: number
  level: Level
  /**
   * This credential's slice of the row's pool, on the row's 0-1 scale. Laid
   * end to end, the entries' shares are `aggregate.remainingFraction` — the
   * server's slices of the server's mean — for a client that draws the pool
   * account by account. This dashboard sizes its bar from the aggregate
   * itself. Zero with no reading or when held out. Absent from an older
   * plugin.
   */
  poolShare?: number
  /**
   * What the row regains from this credential at its next recovery, on the
   * same scale; zero unless `resetsNext`. Summed, `projectedGainFraction`.
   */
  recoveryShare?: number
  /**
   * Part of the row's next recovery: its window resets at the row's soonest
   * reset or within the minute after — on Claude's Fable row, its Fable window
   * or its weekly does. True too for a credential whose reset returns nothing,
   * one already full or a Fable reset under a weekly that still caps it, which
   * the recovery names anyway. Always false when held out.
   */
  resetsNext?: boolean
  recoveryKind?: "session" | "weekly" | (string & {})
  /**
   * Left out of the row's mean although it has a reading. On Claude's session
   * row, an account whose weekly limit is spent: its session can sit at 100%
   * with nothing able to use it, and counting it would make the pool look
   * fuller than it is. The figures above are still its real reading; its
   * shares are zero and `resetsNext` is false. Absent from an older plugin,
   * which held nothing out.
   */
  heldOut?: boolean
  /**
   * What this credential counts as in the row's mean, as a fraction and as
   * the percent printed for it. The same as `remainingFraction` and
   * `remainingPercent` on every row but Claude's Fable, where an account
   * cannot use more Fable than its weekly has left and so counts as the
   * lesser of the two. A held-out credential's is its own reading, though the
   * mean leaves it out. Zero with no reading. Absent from an older plugin.
   */
  pooledFraction?: number
  pooledPercent?: number
  resetAtEpoch: number | null
  resetInSeconds: number | null
  resetDisplayHint: ResetDisplayHint
  observedAtEpoch: number
  nextAttemptEpoch: number
  sourceWindowKey: string
  sourceModel: string | null
  dataIssues: string[]
  state: EntryState
}

export interface Row {
  rowId: string
  title: string
  order: number
  matched: boolean
  aggregate: Aggregate
  entries: RowEntry[]
}

export interface Provider {
  id: string
  title: string
  order: number
  credentialCount: number
  rows: Row[]
}

/**
 * Money left on a prepaid account that belongs to no CPA credential — the
 * OpenRouter account quota-cache reads with a management key of its own.
 *
 * Never a bar: the provider reports all-time totals, so a fraction would be a
 * share of everything ever bought. The amount is the headline and `level` is
 * already judged against the operator's warn-below threshold.
 */
export interface Balance {
  id: string
  provider: string
  title: string
  order: number
  currency: string
  /**
   * False until a poll has succeeded. The amounts are then zero and mean
   * nothing, and `level` is "": print a dash, never $0.00.
   */
  hasReading: boolean
  /** Negative on an overdrawn account. */
  remaining: number
  /** `remaining` as the dashboard prints it: "$74.75", "-$1.20". */
  remainingText: string
  purchased: number
  used: number
  warnBelow: number
  level: Level
  subtext: string
  observedAtEpoch: number
  nextAttemptEpoch: number
  dataIssues: string[]
  state: EntryState
}

export interface Summary {
  warmup?: {
    enabled: boolean
    model: string
    effort: string
    hours: string
    timezone: string
    updatedAtEpoch: number | null
    lastError?: string
    accounts: {
      authIndex: string
      state: string
      error?: string
      lastAttemptEpoch: number | null
      lastSuccessEpoch: number | null
      nextAttemptEpoch: number | null
      resetAtEpoch: number | null
    }[]
  }
  schemaVersion: number
  generatedAtEpoch: number
  observedAtEpoch: number | null
  nextAttemptEpoch: number | null
  stale: boolean
  staleReason: StaleReason | null
  counters: Counters
  credentials: Credential[]
  providers: Provider[]
  /** Always an array from this plugin; optional for a proxied older one. */
  balances?: Balance[]
  /**
   * The pooled monthly Claude API credit. `null` when Quota Cache has no
   * Console organization to show; absent from a proxied older plugin.
   */
  apiCredits?: APICredits | null
  /**
   * The pooled monthly OpenAI API credit of the OpenAI organizations Quota
   * Cache lists, in the same shape, with `provider: "openai-api"`. Absent,
   * never null, when it lists none or there is no usable OpenAI state, and
   * from a plugin older than 0.11.0.
   */
  openaiApiCredits?: APICredits | null
  /**
   * The Google Cloud credit of the Cloud Billing accounts Quota Cache lists,
   * in the same shape, with `provider: "google-cloud"` and `grantModel:
   * "stacking"`. Absent, never null, when it lists none or there is no usable
   * Google state, and from a plugin older than 0.15.0.
   */
  googleCloudCredits?: APICredits | null
  /**
   * Renewal dates stored for credentials no longer listed, oldest first.
   * Quota Cache's page clears them; this page does not list them. Absent from
   * an older plugin.
   */
  renewalOrphans?: RenewalOrphan[]
  /**
   * True when CPA HTML-escaped every string in this response, which it does
   * on the console path while it holds the plugin to a schema below 6.
   * fetchSummary decodes them (escaped.ts). Absent from an older plugin.
   */
  stringsEscaped?: boolean
}

export type APICreditState = Open<
  "ok" | "stale" | "out" | "pending" | "needsSettings" | "misconfigured" | "cacheTooOld"
>

/**
 * Where an account's monthly credit or refill date comes from: "dashboard" is
 * a value entered on Quota Cache's page. "config" was Quota Cache's
 * configuration; Quota Cache 0.2.0 never publishes it.
 */
export type APICreditSource = Open<"dashboard" | "config" | "none">

/** The price table every amount was computed at. */
export interface APICreditPricing {
  /** The day the table was read, "2026-10-09". */
  asOf: string
  source: string
  /**
   * "5m": every cache write is priced at the 5-minute rate; "30m" on the
   * OpenAI credit, at the 30-minute one. "5m" on the Google credit too, whose
   * Gemini 4 writes have a five-minute default and every other write is
   * billed at the input rate.
   */
  cacheWrites: string
}

/** A stretch the meter was not counting, under 5 minutes never listed. */
export interface APICreditGap {
  fromEpoch: number
  toEpoch: number
  reason: string
}

/** Quota Cache's usage meter, as the last read found it. */
export interface APICreditMeter {
  sinceEpoch: number
  /** When the meter last saved its figures. */
  updatedAtEpoch: number
  stale: boolean
  stoppedAtEpoch: number | null
  /** "" while counting, else why it stopped. */
  stopReason: string
  dropped: number
  lastDroppedEpoch: number | null
  unattributed: number
  lastUnattributedEpoch: number | null
  rejected: number
  lastRejectedEpoch: number | null
  foreign: number
  /** Oldest first. Only gaps of 5 minutes or more. */
  gaps: APICreditGap[]
}

/**
 * Why nothing on the card is edited here. From 0.8.0 `available` is always
 * false: the values are entered on Quota Cache's page.
 */
export interface APICreditEditing {
  available: boolean
  /**
   * `quotaCache`: edited on Quota Cache's page. While Quota Cache cannot read
   * its saved settings, its own reason instead, `settingsUnreadable`: nothing
   * entered there applies. `""` and `disabled` come only from a plugin older
   * than 0.8.0.
   */
  reason: Open<"quotaCache" | "settingsUnreadable" | "" | "disabled">
}

/**
 * The soonest refill that restores anything to the pool; on a stacking credit,
 * the soonest next grant that adds anything.
 */
export interface APICreditRefill {
  /** Every counted account refilling at this instant, in account order. */
  accountIds: string[]
  refillAtEpoch: number
  refillInSeconds: number
  gain: number
  gainText: string
  /**
   * `gain` on the pool's 0-1 scale, drawn after `remainingFraction`. On a
   * stacking credit it is of `available` and at most `used` over it, since a
   * grant can add more than was used: the two never pass the whole bar.
   * `gainPercent` is the same, printed.
   */
  gainFraction: number
  gainPercent: number
}

/**
 * The counted accounts summed: those in state ok, stale or out. `left` is the
 * sum of each account's own left, so one account's overage never eats
 * another's credit.
 */
export interface APICreditPool {
  /** False when nothing is counted: amounts are 0 with "" text and `level` is "". */
  hasEstimate: boolean
  /** Some counted account may have spent more than it shows: `used` is at least, `left` at most. */
  lowerBound: boolean
  monthlyCredit: number
  monthlyCreditText: string
  /**
   * On a stacking credit, the counted accounts' `available` summed: what
   * `used` and `remainingFraction` are taken against. Absent on every other
   * credit and while nothing is counted.
   */
  available?: number
  availableText?: string
  used: number
  usedText: string
  left: number
  leftText: string
  overage: number
  overageText: string
  remainingFraction: number
  remainingPercent: number
  level: Level
  nextRefill: APICreditRefill | null
  fullAtEpoch: number | null
  fullInSeconds: number | null
  /** `accountCount == countedCount + missingCount`. */
  accountCount: number
  countedCount: number
  missingCount: number
}

/** The Console reading an account's estimate starts from. */
export interface APICreditReading {
  remaining: number
  remainingText: string
  /** When Console showed it. */
  atEpoch: number
  enteredAtEpoch: number
  /** Metered since the reading. */
  spentSince: number
  spentSinceText: string
}

export interface APICreditRefusals {
  total: number
  lastAtEpoch: number | null
  claudeCodeTotal: number
  claudeCodeLastAtEpoch: number | null
}

/** A model with no listed price, and its tokens in the priced window. */
export interface APICreditUnpriced {
  model: string
  tokens: number
}

/** A Console reading as Quota Cache keeps it, used or not. */
export interface StoredReading {
  /** As saved, "143.20". */
  remainingUsd: string
  atEpoch: number
  enteredAtEpoch: number
}

/**
 * The values entered on Quota Cache's page, and the configured ones beside
 * them, which Quota Cache 0.2.0 leaves empty.
 */
export interface APICreditSettings {
  /** Always false from 0.8.0: nothing is edited here. */
  editable: boolean
  /**
   * A reason no page could lift (`noOrganization`, `duplicateOrganization`,
   * `overLimit`, `cacheTooOld`), else the card's `editing.reason`.
   */
  notEditableReason: Open<
    | "quotaCache"
    | "settingsUnreadable"
    | "noOrganization"
    | "duplicateOrganization"
    | "overLimit"
    | "cacheTooOld"
    | ""
    | "disabled"
  >
  /** "" with nothing stored. */
  revision: string
  /** The value entered on Quota Cache's page, "" when none. */
  monthlyUsd: string
  configMonthlyUsd: string
  configMonthlyUsdInvalid: boolean
  /** The date entered on Quota Cache's page, YYYY-MM-DD, "" when none. */
  renews: string
  configRenews: string
  configRenewsInvalid: boolean
  reading: StoredReading | null
  /**
   * Why the stored reading is not used, "" when it is or there is none.
   * `credentialsChanged`, on a Google billing account only: its keys changed
   * after the reading was entered.
   */
  readingUnusedReason: Open<"" | "beforeRefill" | "otherOrganization" | "tooOld" | "future" | "credentialsChanged">
  updatedAtEpoch: number | null
}

/** One Claude Console organization's credit this cycle, estimated from CPA traffic. */
export interface APICreditAccount {
  /** "org-<12 hex>" for a linked organization, "item-<n>" otherwise. */
  id: string
  /** "" when the item has no usable label. */
  label: string
  order: number
  /** "" when missing or invalid. */
  organizationId: string
  state: APICreditState
  /** In the pool's sums: ok, stale or out. */
  counted: boolean
  /** `left` and `used` mean something. */
  hasEstimate: boolean
  basis: Open<"reading" | "credit" | "">
  /** `used` is at least what is printed, `left` at most. */
  lowerBound: boolean
  monthlyCredit: number
  /** "" when the credit is not known. */
  monthlyCreditText: string
  monthlyCreditSource: APICreditSource
  /**
   * On a stacking credit with an estimate, what the credit held right after
   * the latest grant since the reading, or the reading itself when none came
   * since: what `used` and `remainingFraction` are taken against. Absent on
   * every other credit, and without an estimate.
   */
  available?: number
  availableText?: string
  spent: number
  spentText: string
  /** What `spent` counts from, or null when it counts from nothing. */
  spentSinceEpoch: number | null
  used: number
  usedText: string
  left: number
  leftText: string
  /** What the estimate had left before a refusal made the account out; "" otherwise. */
  estimateLeftText: string
  overage: number
  overageText: string
  remainingFraction: number
  remainingPercent: number
  level: Level
  cycleStartEpoch: number | null
  renewsAtEpoch: number | null
  renewsInSeconds: number | null
  renewsSource: APICreditSource
  /** The reading in use, else null. */
  reading: APICreditReading | null
  /**
   * The part of the estimated window OpenAI's cost report covers, on an
   * OpenAI account whose window it covers; absent otherwise, and from a Quota
   * Cache older than 0.10.0.
   */
  costReport?: APICreditAccountCostReport
  cacheWriteExtra: number
  /** Money text, "" below $0.01; the page writes the sentence. */
  cacheWriteExtraText: string
  unpriced: APICreditUnpriced[]
  refusals: APICreditRefusals
  meterSinceEpoch: number | null
  lastSeenEpoch: number | null
  dataIssues: string[]
  /** One sentence, already written, for the first issue; "" when there is nothing to say. */
  issue: string
  settings: APICreditSettings
}

/** A Console organization CPA sent traffic from that no counted item names. */
export interface APICreditUnlinked {
  organizationId: string
  firstSeenEpoch: number
  lastSeenEpoch: number
  requests: number
  reason: Open<"notConfigured" | "overLimit">
}

/** API credit values stored for an account Quota Cache no longer lists. Quota Cache's page clears them. */
export interface APICreditOrphan {
  id: string
  /** "" when none. */
  monthlyUsd: string
  /** "" when none. */
  renews: string
  hasReading: boolean
  revision: string
  updatedAtEpoch: number
}

/**
 * The days of an account's estimated window OpenAI's cost report covers,
 * [fromEpoch, throughEpoch), whole UTC days: its spend counts OpenAI's figure
 * for them in place of the meter's.
 */
export interface APICreditAccountCostReport {
  fromEpoch: number
  /** 00:00 UTC after the last day the report covers. */
  throughEpoch: number
  /** What OpenAI's cost report says was spent on those days. */
  spent: number
  spentText: string
  /** What the meter priced the same days at, for comparison. */
  metered: number
  meteredText: string
  /** How the report was matched to the account: its organization header, or the only one listed. */
  matchedBy: Open<"header" | "only">
}

/** OpenAI's cost report as Quota Cache last read it, while its `openai-admin-key` is set. */
export interface APICreditCostReport {
  /** When the report in use was read, null before the first good read. */
  fetchedAtEpoch: number | null
  /** The organization the report names, "" when it names none. */
  organization: string
  /** The project filter it was read with, empty for the whole organization, and before the first good read. */
  projects: string[]
  /** 00:00 UTC after the report's last settled day, null when no day is settled. */
  throughEpoch: number | null
  /** The last poll's error, "" when it succeeded. */
  lastError: string
  lastAttemptEpoch: number | null
}

/**
 * The monthly Claude API credit across every Console organization Quota Cache
 * lists, the OpenAI one across its OpenAI organizations, or the Google Cloud
 * one across its Cloud Billing accounts.
 */
export interface APICredits {
  /**
   * "openai-api" on the OpenAI credit, "google-cloud" on the Google one;
   * absent on the Claude one, which never carried it.
   */
  provider?: string
  title: string
  currency: string
  pricing: APICreditPricing
  /**
   * "stacking" on the Google Cloud credit: a grant each month, each valid for
   * 12 months, unspent credit carried over. Absent on the others, refilled
   * each cycle.
   */
  grantModel?: Open<"stacking">
  /** Null without a readable meter file. */
  meter: APICreditMeter | null
  /** OpenAI's cost report, on the OpenAI credit while Quota Cache reads one; absent otherwise. */
  costReport?: APICreditCostReport
  editing: APICreditEditing
  pool: APICreditPool
  /** Pre-sorted in Quota Cache's order (order, then label, then id); do not re-sort. */
  accounts: APICreditAccount[]
  unlinked: APICreditUnlinked[]
  orphans: APICreditOrphan[]
}
