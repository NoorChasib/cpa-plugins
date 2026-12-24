import { createHash } from "node:crypto"
import { readFileSync } from "node:fs"
import type { IncomingMessage, ServerResponse } from "node:http"
import { fileURLToPath } from "node:url"
import type { Plugin } from "vite"

// A stand-in for the plugin's routes, backed by the committed golden fixtures.
// It exists so the app can be developed and reviewed without a running CPA,
// and it lives in the dev server rather than in the bundle: the shell is served
// unauthenticated, so a fixture full of addresses must never reach it.
//
// What it copies from the real routes, because the page depends on it: the
// paths, ETag revalidation with 304, no-store caching, and the exact answers a
// refusal comes back with. What it adds, because a fixture cannot: scenarios
// for the states the design has to survive, and endings for every way a press
// can turn out. Nothing is saved here: since 0.8.0 the API credits and
// renewal dates are edited on Quota Cache's page, and the plugin's two former
// settings paths only say so.
//
// Two doors, as in production. The resource tree is the plugin's own: CPA
// authenticates nothing there and dispatches only GET, and the plugin checks
// the dashboard password itself — here, DEV_TOKEN. The management tree is
// CPA's: its middleware checks the management key before the plugin sees
// anything, answers a refusal with JSON in CPA's own words, and counts every
// missing or wrong key toward a thirty-minute ban of the address. This copies
// that too, ban included, so a page that presents a refused key again shows up
// here as a ban rather than in production. There being no real key, any
// non-empty one is accepted unless a scenario or ending says otherwise.

const MANAGEMENT_PATH = "/v0/management/plugins/quota-glance/summary"
const RESOURCE_PATH = "/v0/resource/plugins/quota-glance/summary"
/** The token door's press: GET only, on the resource tree only. */
const SPEND_PATH = "/v0/resource/plugins/quota-glance/spend"
/** The console door's press: POST, behind CPA's management sign-in. */
const MANAGEMENT_REDEEM_PATH = "/v0/management/plugins/quota-glance/redeem"
/**
 * Registered by the plugin, never dispatched by CPA, which sends nothing but
 * GET to a resource route. The page no longer uses it; it is answered here as
 * CPA answers it, so that it is not proxied either.
 */
const RESOURCE_REDEEM_PATH = "/v0/resource/plugins/quota-glance/redeem"
/**
 * Every path that spends, or could. Each is answered here whatever the method
 * and whatever QUOTA_GLANCE_PROXY says, so no press made against the dev server
 * ever reaches a real CPA.
 */
export const PRESS_PATHS: ReadonlySet<string> = new Set([SPEND_PATH, MANAGEMENT_REDEEM_PATH, RESOURCE_REDEEM_PATH])
/** The token door's former save: GET only, as CPA dispatches a resource route. */
const SAVE_SETTINGS_PATH = "/v0/resource/plugins/quota-glance/save-settings"
/** The console door's former save: POST, behind CPA's management sign-in. */
const MANAGEMENT_SETTINGS_PATH = "/v0/management/plugins/quota-glance/settings"
/**
 * Both retired settings paths. The plugin keeps them registered and answers
 * 410 settings_moved, reading nothing. Each is answered here the same way,
 * whatever QUOTA_GLANCE_PROXY says, so nothing sent to either reaches a real
 * CPA.
 */
export const SETTINGS_PATHS: ReadonlySet<string> = new Set([SAVE_SETTINGS_PATH, MANAGEMENT_SETTINGS_PATH])
export const DEV_TOKEN = "dev-token"

const fixture = (name: string): string =>
  fileURLToPath(new URL(`../../testdata/golden/${name}.json`, import.meta.url))

/**
 * Every epoch field in the document, so rebasing touches those and nothing else.
 * A test walks both golden documents and fails on any `*Epoch` key missing here.
 */
export const EPOCH_FIELDS: ReadonlySet<string> = new Set([
  "generatedAtEpoch",
  "observedAtEpoch",
  "nextAttemptEpoch",
  "lastObservedEpoch",
  "soonestResetAtEpoch",
  "resetAtEpoch",
  // Activity is dated against the build clock, so a fixture that rebased
  // everything else would show a request from twenty minutes ago as days old —
  // the one number on the page that would look broken rather than stale.
  "lastRequestAtEpoch",
  // The banked-reset deadline, so the countdown beside a credit reads the same
  // distance from now as it would against a live snapshot. The same key dates
  // each of a Codex account's resets in its `expiries`, and rebase() walks
  // into lists, so every line of the card's list moves with the row above it.
  "expiresAtEpoch",
  // When a Claude reset cooldown lifts, and when a subscription renews: both
  // tick on the page, and both would read as long past without this. A Claude
  // renewal is an estimate the golden build already placed ahead of its own
  // clock, so moving it with the rest keeps it ahead here too.
  "holdUntilEpoch",
  "renewalAtEpoch",
  // The estimate a Claude credential carries beside a date set here.
  "renewalEstimateAtEpoch",
  // When a card's pool is full again, which the card counts down to beside
  // its legend.
  "fullAtEpoch",
  // Claude API credits: each organization's cycle, its next refill and the
  // pool's. These are 00:00 UTC in the document, and the rebase offset is an
  // arbitrary number of seconds, so here they are not: a date printed from
  // one can read a day off, and the YYYY-MM-DD strings beside them in each
  // account's settings are not moved at all. Use ?rebase=0 to review dates
  // exactly. Rounding the offset to whole days instead would move every
  // countdown on the page by up to 23 hours.
  "cycleStartEpoch",
  "renewsAtEpoch",
  "refillAtEpoch",
  // The usage meter: when it began, last saved and stopped, when it last
  // dropped, could not match or could not read a record, and each gap.
  "sinceEpoch",
  "updatedAtEpoch",
  "stoppedAtEpoch",
  "lastDroppedEpoch",
  "lastUnattributedEpoch",
  "lastRejectedEpoch",
  "fromEpoch",
  "toEpoch",
  // Each organization: what its spend counts from, its Console reading, when
  // it was entered, when counting began and traffic was last seen, and its
  // refusals; and each unlinked organization's first and last traffic.
  "spentSinceEpoch",
  "atEpoch",
  "enteredAtEpoch",
  "meterSinceEpoch",
  "lastSeenEpoch",
  "lastAtEpoch",
  "claudeCodeLastAtEpoch",
  "firstSeenEpoch",
  // OpenAI's cost report: when Quota Cache last read it and last asked for
  // it, and the end of the days it covers, the card's and each account's,
  // which starts at its fromEpoch, above. Like the cycle's, these are 00:00
  // UTC in the document and not once rebased.
  "fetchedAtEpoch",
  "lastAttemptEpoch",
  "throughEpoch",
])

type Doc = Record<string, unknown>

const nowSeconds = () => Math.floor(Date.now() / 1000)

/**
 * Shifts every instant so the document reads as if it had been built when this
 * dev server started.
 *
 * The fixtures are frozen at a fixed epoch, so without this every countdown is
 * long expired and the page under review looks nothing like the page in
 * service. The offset is fixed at startup rather than recomputed per request,
 * which is what lets countdowns actually run down between polls and lets the
 * ETag stay stable long enough to exercise the 304 path.
 *
 * Durations (`*InSeconds`) are already relative and are left alone; a zero or
 * null epoch means "no such instant" and is left alone too.
 */
function rebase(value: unknown, delta: number): unknown {
  if (Array.isArray(value)) return value.map((item) => rebase(item, delta))
  if (value && typeof value === "object") {
    return Object.fromEntries(
      Object.entries(value as Doc).map(([key, item]) => [
        key,
        EPOCH_FIELDS.has(key) && typeof item === "number" && item > 0 ? item + delta : rebase(item, delta),
      ]),
    )
  }
  return value
}

function stale(doc: Doc, reason: string): Doc {
  return { ...doc, stale: true, staleReason: reason }
}

/** Overrides every balance in a document, for the card states no fixture holds. */
function withBalance(doc: Doc, patch: Doc): Doc {
  return { ...doc, balances: ((doc.balances as Doc[] | undefined) ?? []).map((balance) => ({ ...balance, ...patch })) }
}

const MINUTE = 60
const HOUR = 3600
const DAY = 86400

/** A banked-reset inventory, with its instants relative to the document's build. */
type Resets = {
  count: number
  expiresIn: number | null
  redeemable: boolean
  hold: string
  holdIn: number | null
  /**
   * A Claude account's resets by kind, each as the plugin would publish it.
   * With these the top level is their sum and never redeemable, as on any
   * Claude credential: a Claude press must name a kind.
   */
  kinds?: KindResets[]
  /**
   * A Codex account's resets dated one by one, as the plugin lists them:
   * soonest first, no more than `count`, the first equal to `expiresIn`.
   * Fewer than `count` leaves the rest undated. None when absent.
   */
  expiries?: number[]
}

/** One kind of a Claude account's resets. */
type KindResets = { kind: string } & Omit<Resets, "kinds" | "expiries">

/** What one fixture credential is given when the golden documents do not say. */
type Extras = { renewalIn?: number; credits?: Doc; resets?: Resets }

/**
 * The account facts the page renders that the golden documents may not carry:
 * Claude banked resets with the provider's hold beside them, and a Codex or
 * Grok account's renewal date and credit balance.
 *
 * Chosen to put every shape on screen at once. In the ordinary fixture: a Codex
 * account with both a renewal and a balance, a Grok account with prepaid
 * credit, and three Claude accounts holding resets — one at a limit and
 * spendable, one not at a limit, one cooling down — of which one holds both a
 * full and a Fable reset, so the two groups and the dialog's "stays banked"
 * line can be reviewed together, and another holds a kind this bundle does
 * not recognise. In the degraded fixture: a Claude account CPA has parked in
 * cooldown that still gets its button (the case this dashboard used to hide),
 * a disabled one that shows its count and no button, an unlimited Codex
 * balance and a renewal date already passed.
 *
 * Keyed by fixture id, and each matters only where the fixture itself has
 * nothing to say: an absent field, or a null on a credential picked here. Once
 * the golden documents carry real values those win and this steps aside.
 */
const EXTRAS: Record<string, Extras> = {
  // summary.json
  "codex-noor@example.com.json": {
    renewalIn: 24 * DAY + 3 * HOUR,
    credits: { display: "57,706.15", unlimited: false, amount: "57706.1465605", unit: "credits" },
  },
  "xai-noor@example.com.json": {
    credits: { display: "$12.40", unlimited: false, amount: "12.40", unit: "usd" },
  },
  "claude-charlie@example.com.json": {
    resets: {
      count: 2,
      expiresIn: 5 * DAY + 2 * HOUR,
      redeemable: true,
      hold: "",
      holdIn: null,
      kinds: [
        { kind: "full", count: 1, expiresIn: 18 * DAY, redeemable: true, hold: "", holdIn: null },
        { kind: "fable", count: 1, expiresIn: 5 * DAY + 2 * HOUR, redeemable: true, hold: "", holdIn: null },
      ],
    },
  },
  "claude-noor@example.com.json": {
    resets: {
      count: 2,
      expiresIn: 9 * DAY,
      redeemable: true,
      hold: "",
      holdIn: null,
      kinds: [
        { kind: "fable", count: 1, expiresIn: 21 * DAY, redeemable: true, hold: "notLimited", holdIn: null },
        // A kind Quota Cache could not classify: counted, never offered.
        { kind: "unknown", count: 1, expiresIn: 9 * DAY, redeemable: false, hold: "", holdIn: null },
      ],
    },
  },
  "claude-sierra@example.com.json": {
    resets: { count: 1, expiresIn: 12 * DAY + 5 * HOUR, redeemable: true, hold: "notLimited", holdIn: null },
  },
  "claude-agency@example.com.json": {
    resets: { count: 2, expiresIn: 26 * DAY, redeemable: true, hold: "cooldown", holdIn: 2 * HOUR + 14 * 60 },
  },
  // summary-degraded.json
  "claude-unavailable@example.com.json": {
    resets: { count: 1, expiresIn: 9 * DAY, redeemable: true, hold: "cooldown", holdIn: 47 * 60 },
  },
  "claude-disabled@example.com.json": {
    resets: { count: 1, expiresIn: null, redeemable: false, hold: "", holdIn: null },
  },
  "codex-model@example.com.json": {
    renewalIn: -2 * HOUR,
    credits: { display: "Unlimited", unlimited: true, amount: "", unit: "credits" },
  },
  "xai-raw@example.com.json": {
    credits: { display: "$0.85", unlimited: false, amount: "0.85", unit: "usd" },
  },
}

function resetsAt(built: number, resets: Resets): Doc {
  const one = (part: Omit<Resets, "kinds" | "expiries">): Doc => ({
    availableCount: part.count,
    expiresAtEpoch: part.expiresIn === null ? null : built + part.expiresIn,
    expiresInSeconds: part.expiresIn,
    redeemable: part.redeemable,
    hold: part.hold,
    holdUntilEpoch: part.holdIn === null ? null : built + part.holdIn,
  })
  const { kinds, expiries = [], ...top } = resets
  const listed = {
    ...one(top),
    expiries: expiries.map((inSeconds) => ({ expiresAtEpoch: built + inSeconds, expiresInSeconds: inSeconds })),
  }
  if (kinds === undefined) return listed
  return {
    ...listed,
    redeemable: false,
    kinds: kinds.map(({ kind, ...part }) => ({ kind, ...one(part) })),
  }
}

/**
 * A credential's resets as the plugin publishes them now, for a golden
 * document or an extra built before there were kinds or dated lists. Every
 * inventory carries `expiries`, empty unless it was given one, as the plugin
 * always sends it. Codex gets the empty `kinds` it always carries. Claude
 * gets one full entry carrying the whole inventory — what Quota Cache makes
 * of grants that predate kinds — and a top level never redeemable. Its kinds
 * are left alone when the document already says something about them, even
 * an empty list, which on Claude is a Quota Cache older than them and a state
 * worth seeing.
 */
function withFullKind(credential: Doc, credits: Doc): Doc {
  const listed = { ...credits, expiries: credits.expiries ?? [] }
  if (credits.kinds !== undefined) return listed
  if (credential.provider !== "claude") return { ...listed, kinds: [] }
  const { availableCount, expiresAtEpoch, expiresInSeconds, redeemable, hold, holdUntilEpoch } = credits
  return {
    ...listed,
    redeemable: false,
    kinds: [{ kind: "full", availableCount, expiresAtEpoch, expiresInSeconds, redeemable, hold, holdUntilEpoch }],
  }
}

/** Fills in EXTRAS. Runs before rebasing, so its instants move with the rest. */
function withAccountExtras(doc: Doc): Doc {
  const built = doc.generatedAtEpoch as number
  const credentials = ((doc.credentials as Doc[] | undefined) ?? []).map((credential) => {
    const extra = EXTRAS[credential.id as string] ?? {}
    const next: Doc = { ...credential }
    if (next.renewalAtEpoch == null) next.renewalAtEpoch = extra.renewalIn === undefined ? null : built + extra.renewalIn
    if (next.credits == null) next.credits = extra.credits ?? null
    if (next.resetCredits == null) next.resetCredits = extra.resets ? withFullKind(next, resetsAt(built, extra.resets)) : null
    else next.resetCredits = withFullKind(next, { hold: "", holdUntilEpoch: null, ...(next.resetCredits as Doc) })
    return next
  })
  return { ...doc, credentials }
}

/**
 * Every Claude account's resets with no kinds at all: the plugin reading a
 * Quota Cache older than the kinds. Each shows its count and no button.
 */
function withKindsUnreported(doc: Doc): Doc {
  const credentials = (doc.credentials as Doc[]).map((credential) =>
    credential.provider === "claude" && credential.resetCredits
      ? { ...credential, resetCredits: { ...(credential.resetCredits as Doc), redeemable: false, kinds: [] } }
      : credential,
  )
  return { ...doc, credentials }
}

/**
 * One Claude account holding every kind there is, so every group's mark,
 * heading, effect and button can be read side by side; and a second holding a
 * full reset and two Fable resets, for the dialog's plural lines.
 */
function withEveryKind(doc: Doc): Doc {
  const built = doc.generatedAtEpoch as number
  const kind = (name: string, count: number, expiresIn: number, hold = ""): KindResets => ({
    kind: name,
    count,
    expiresIn,
    redeemable: name !== "unknown",
    hold,
    holdIn: null,
  })
  const inventories: KindResets[][] = [
    [kind("full", 1, 20 * DAY), kind("fable", 1, 6 * DAY), kind("weekly", 1, 11 * DAY), kind("session", 2, 3 * DAY), kind("unknown", 1, 14 * DAY)],
    [kind("full", 1, 25 * DAY, "notLimited"), kind("fable", 2, 4 * DAY)],
  ]
  let next = 0
  const credentials = (doc.credentials as Doc[]).map((credential) => {
    if (credential.provider !== "claude") return credential
    const kinds = inventories[next++]
    if (!kinds) return credential
    const count = kinds.reduce((sum, one) => sum + one.count, 0)
    return {
      ...credential,
      resetCredits: resetsAt(built, { count, expiresIn: 3 * DAY, redeemable: false, hold: "", holdIn: null, kinds }),
    }
  })
  return { ...doc, credentials }
}

/**
 * Every Claude account holding a reset, each under a different hold, so all
 * four hints can be read side by side. Accounts beyond the fourth are left
 * spendable. The kinds alternate, full and Fable, so each group shows holds.
 */
function withEveryHold(doc: Doc): Doc {
  const built = doc.generatedAtEpoch as number
  const holds: [string, number | null][] = [
    ["notLimited", null],
    ["cooldown", 3 * HOUR + 20 * 60],
    ["paused", null],
    ["ineligible", null],
  ]
  let next = 0
  const credentials = (doc.credentials as Doc[]).map((credential) => {
    if (credential.provider !== "claude") return credential
    const at = next++
    const [hold, holdIn] = holds[at] ?? ["", null]
    const part = { count: 1, expiresIn: 14 * DAY, redeemable: true, hold, holdIn }
    return {
      ...credential,
      resetCredits: resetsAt(built, { ...part, kinds: [{ kind: at % 2 === 0 ? "full" : "fable", ...part }] }),
    }
  })
  return { ...doc, credentials }
}

/**
 * Every Codex account holding six banked resets, five dated one by one: one
 * that lapsed after Quota Cache's poll and is still in its count, so its line
 * reads "expired" in red; the soonest still ahead inside a week, so its line
 * is amber and is the one used next; two granted together, which lapse at the
 * same instant and are two lines; one a month out; and one Codex left
 * undated, which closes the list. Neither golden document has a Codex reset
 * inside a week or one lapsed since the poll, and only the degraded one an
 * undated remainder.
 */
function withEveryExpiry(doc: Doc): Doc {
  const built = doc.generatedAtEpoch as number
  const expiries = [-40 * MINUTE, 2 * DAY + 5 * HOUR, 9 * DAY + HOUR, 9 * DAY + HOUR, 23 * DAY + 7 * HOUR]
  const resets: Resets = {
    count: expiries.length + 1,
    // The headline is the soonest still ahead of the build, as the plugin
    // makes it, never the lapsed one before it.
    expiresIn: expiries.find((inSeconds) => inSeconds > 0)!,
    redeemable: true,
    hold: "",
    holdIn: null,
    expiries,
  }
  const credentials = (doc.credentials as Doc[]).map((credential) =>
    credential.provider === "codex"
      ? { ...credential, resetCredits: withFullKind(credential, resetsAt(built, resets)) }
      : credential,
  )
  return { ...doc, credentials }
}

/**
 * Every Claude account with its weekly limit spent, which is the session
 * card's face when the pool holds every reporting account out. Neither golden
 * document reaches it, so it is patched from the ordinary one as the server
 * would build it: the counts and shares still add up, as checkPoolAddsUp in
 * pool_test.go demands of a real document.
 */
function withEveryWeeklySpent(doc: Doc): Doc {
  const spent = { remainingFraction: 0, remainingPercent: 0, level: "critical" }
  const providers = (doc.providers as Doc[]).map((provider) => {
    if (provider.id !== "claude") return provider
    const rows = (provider.rows as Doc[]).map((row) => {
      const aggregate = row.aggregate as Doc
      const entries = row.entries as Doc[]
      const patch = (fields: (entry: Doc) => Doc) =>
        entries.map((entry) => (entry.hasReading ? { ...entry, ...fields(entry) } : entry))

      if (row.rowId === "weekly") {
        // Each account that resets next now goes from nothing to full, so
        // the recovery is its whole share of the pool.
        const share = 1 / (aggregate.memberCount as number)
        const next = patch((entry) => ({
          ...spent,
          pooledFraction: 0,
          pooledPercent: 0,
          poolShare: 0,
          recoveryShare: entry.resetsNext ? share : 0,
        }))
        const gain = next.reduce((sum, entry) => sum + ((entry.recoveryShare as number | undefined) ?? 0), 0)
        const gainPercent = Math.round(gain * 100)
        return {
          ...row,
          entries: next,
          aggregate: {
            ...aggregate,
            ...spent,
            projectedGainFraction: gain,
            projectedGainPercent: gainPercent,
            subtext: (aggregate.subtext as string).replace(/^\+\d+%/, `+${gainPercent}%`),
          },
        }
      }

      if (row.rowId === "session") {
        // Every reporting account is held out at its own reading, and a mean
        // over nobody has nothing ahead to announce.
        const next = patch(() => ({ heldOut: true, poolShare: 0, recoveryShare: 0, resetsNext: false }))
        return {
          ...row,
          entries: next,
          aggregate: {
            ...aggregate,
            ...spent,
            memberCount: 0,
            excludedCount: provider.credentialCount,
            heldOutCount: next.filter((entry) => entry.heldOut === true).length,
            trend: "unknown",
            soonestResetAtEpoch: null,
            soonestResetInSeconds: null,
            fullAtEpoch: null,
            fullInSeconds: null,
            projectedGainFraction: 0,
            projectedGainPercent: 0,
            subtext: "",
          },
        }
      }

      if (row.rowId === "weekly_fable") {
        // Each account keeps its own Fable figure but counts as the nothing
        // its weekly leaves. The golden's gain, subtext, soonest reset and
        // full-at all stand: sierra's Fable and weekly reset within
        // the minute, so its recovery is still from nothing to full.
        const next = patch(() => ({ pooledFraction: 0, pooledPercent: 0, poolShare: 0 }))
        return { ...row, entries: next, aggregate: { ...aggregate, ...spent } }
      }

      return row
    })
    return { ...provider, rows }
  })
  return { ...doc, providers }
}

// ---------------------------------------------------------------------------
// Monthly API Credit states the golden documents do not reach

/** Money as the server prints it: "$1,250.00". */
const usd = (amount: number) =>
  `$${amount.toLocaleString("en-US", { minimumFractionDigits: 2, maximumFractionDigits: 2 })}`

const levelOf = (fraction: number) => (fraction <= 0.1 ? "critical" : fraction <= 0.4 ? "low" : "ok")

/**
 * The pool, summed again from its counted accounts as the server sums it,
 * for a scenario or a save that changed an account's figures. Floats are fine
 * here: this is a stand-in for review, never a contract.
 */
function recountPool(credits: Doc, now: number): Doc {
  const accounts = credits.accounts as Doc[]
  const counted = accounts.filter((account) => account.counted === true)
  const sum = (key: string) => counted.reduce((total, account) => total + ((account[key] as number) ?? 0), 0)
  const credit = sum("monthlyCredit")
  const left = sum("left")
  const used = sum("used")
  const overage = sum("overage")
  const hasEstimate = counted.some((account) => account.hasEstimate === true)
  const fraction = credit > 0 ? Math.max(0, Math.min(1, left / credit)) : 0
  const refilling = counted.filter((account) => typeof account.renewsAtEpoch === "number" && (account.used as number) > 0)
  const soonest = refilling.length > 0 ? Math.min(...refilling.map((account) => account.renewsAtEpoch as number)) : null
  const latest = refilling.length > 0 ? Math.max(...refilling.map((account) => account.renewsAtEpoch as number)) : null
  const gainers = refilling.filter((account) => account.renewsAtEpoch === soonest)
  const gain = gainers.reduce((total, account) => total + (account.used as number), 0)
  const text = (amount: number) => (hasEstimate ? usd(amount) : "")
  return {
    ...credits,
    pool: {
      hasEstimate,
      lowerBound: counted.some((account) => account.lowerBound === true),
      monthlyCredit: hasEstimate ? credit : 0,
      monthlyCreditText: text(credit),
      used: hasEstimate ? used : 0,
      usedText: text(used),
      left: hasEstimate ? left : 0,
      leftText: text(left),
      overage: hasEstimate ? overage : 0,
      overageText: text(overage),
      remainingFraction: hasEstimate ? fraction : 0,
      remainingPercent: hasEstimate ? Math.round(fraction * 100) : 0,
      level: hasEstimate && credit > 0 ? levelOf(fraction) : "",
      nextRefill:
        soonest === null || credit <= 0
          ? null
          : {
              accountIds: gainers.map((account) => account.id),
              refillAtEpoch: soonest,
              refillInSeconds: soonest - now,
              gain,
              gainText: usd(gain),
              gainFraction: gain / credit,
              gainPercent: Math.round((gain / credit) * 100),
            },
      fullAtEpoch: latest,
      fullInSeconds: latest === null ? null : latest - now,
      accountCount: accounts.length,
      countedCount: counted.length,
      missingCount: accounts.length - counted.length,
    },
  }
}

/** Replaces one account of a document's API credits, by label. */
function patchAccounts(doc: Doc, patches: Record<string, (account: Doc) => Doc>): Doc {
  const credits = doc.apiCredits as Doc
  const accounts = (credits.accounts as Doc[]).map((account) => {
    const patch = patches[account.label as string]
    return patch ? patch(account) : account
  })
  return { ...doc, apiCredits: { ...credits, accounts } }
}

/** A fake Console organization's id, as the golden documents write them. */
const fakeOrg = (n: number) => `00000000-0000-4000-8000-${n.toString(16).padStart(12, "0")}`

/**
 * Every row state the golden document does not hold, side by side:
 * spend past the credit, a reading above the credit, a Claude Code-based
 * refusal that is not out, a credit of $0.00, counting that began mid-cycle
 * on an organization with no traffic, a reading taken on the refill day, a
 * reading from before the last refill, and more unlinked organizations than
 * the pool names. The sentences are the server's.
 */
function withAPIStates(doc: Doc): Doc {
  const built = doc.generatedAtEpoch as number
  let next = patchAccounts(doc, {
    alpha: (account) => ({
      ...account,
      spent: 240.1,
      spentText: "$240.10",
      used: 200,
      usedText: "$200.00",
      left: 0,
      leftText: "$0.00",
      overage: 40.1,
      overageText: "$40.10",
      remainingFraction: 0,
      remainingPercent: 0,
      level: "critical",
      dataIssues: ["overCredit"],
      issue:
        "Spend is $40.10 past the monthly credit. Anthropic bills purchased credit after the monthly credit; if there is none, enter a Console reading.",
    }),
    bravo: (account) => ({
      ...account,
      left: 252,
      leftText: "$252.00",
      used: 0,
      usedText: "$0.00",
      remainingFraction: 1,
      remainingPercent: 100,
      level: "ok",
      reading: { ...(account.reading as Doc), remaining: 260, remainingText: "$260.00" },
      settings: { ...(account.settings as Doc), reading: { ...((account.settings as Doc).reading as Doc), remainingUsd: "260.00" } },
      dataIssues: ["readingAboveCredit"],
      issue: "Your Console reading is more than the monthly credit; check the monthly credit.",
    }),
    charlie: (account) => ({
      ...account,
      refusals: { total: 0, lastAtEpoch: null, claudeCodeTotal: 4, claudeCodeLastAtEpoch: built - 40 * 60 },
      dataIssues: ["claudeCodeRefused"],
      issue:
        "Anthropic refused requests from a Claude Code-based client (Claude Code or the Agent SDK) for low credit. If they were Agent SDK requests, this credit may be spent; enter a Console reading.",
    }),
    delta: (account) => ({
      ...account,
      monthlyCredit: 0,
      monthlyCreditText: "$0.00",
      monthlyCreditSource: "dashboard",
      used: 0,
      usedText: "$0.00",
      left: 0,
      leftText: "$0.00",
      overage: 30,
      overageText: "$30.00",
      remainingFraction: 0,
      remainingPercent: 0,
      level: "",
      cacheWriteExtra: 0,
      cacheWriteExtraText: "",
      settings: { ...(account.settings as Doc), monthlyUsd: "0", revision: "4", updatedAtEpoch: built - 3 * HOUR },
      dataIssues: ["zeroCredit", "overCredit"],
      issue: "This organization's monthly credit is set to $0.00.",
    }),
    echo: (account) => ({
      ...account,
      lowerBound: true,
      spent: 0,
      spentText: "$0.00",
      used: 0,
      usedText: "$0.00",
      left: 500,
      leftText: "$500.00",
      remainingFraction: 1,
      remainingPercent: 100,
      meterSinceEpoch: built - 2 * HOUR,
      lastSeenEpoch: null,
      dataIssues: ["meterStartedLate", "noTraffic"],
      issue: "Counting began after this cycle started, so earlier spend is missing. Enter a Console reading to correct it.",
    }),
  })
  const credits = next.apiCredits as Doc
  const echo = (credits.accounts as Doc[]).find((account) => account.label === "echo")!
  const extra = (n: number, label: string, patch: Doc): Doc => ({
    ...echo,
    id: `org-${String(n).repeat(12).slice(0, 12)}`,
    label,
    order: 4 + n,
    organizationId: fakeOrg(10 + n),
    lowerBound: false,
    meterSinceEpoch: echo.meterSinceEpoch,
    lastSeenEpoch: built - 20 * 60,
    settings: { ...(echo.settings as Doc), monthlyUsd: "100", renews: "2026-09-10" },
    ...patch,
  })
  const cycleStart = echo.cycleStartEpoch as number
  const accounts = [
    ...(credits.accounts as Doc[]),
    extra(1, "foxtrot", {
      basis: "reading",
      monthlyCredit: 100,
      monthlyCreditText: "$100.00",
      spent: 0.5,
      spentText: "$0.50",
      used: 0.5,
      usedText: "$0.50",
      left: 99.5,
      leftText: "$99.50",
      remainingFraction: 0.995,
      remainingPercent: 100,
      level: "ok",
      reading: {
        remaining: 100,
        remainingText: "$100.00",
        atEpoch: cycleStart + HOUR,
        enteredAtEpoch: cycleStart + HOUR + 300,
        spentSince: 0.5,
        spentSinceText: "$0.50",
      },
      settings: {
        ...(echo.settings as Doc),
        monthlyUsd: "100",
        renews: "2026-09-10",
        revision: "3",
        reading: { remainingUsd: "100.00", atEpoch: cycleStart + HOUR, enteredAtEpoch: cycleStart + HOUR + 300 },
        updatedAtEpoch: cycleStart + HOUR + 300,
      },
      dataIssues: ["readingOnRefillDay"],
      issue:
        "This Console reading was taken on the refill day. If Console did not show the new credit yet, enter a new reading once it does.",
    }),
    extra(2, "golf", {
      monthlyCredit: 200,
      monthlyCreditText: "$200.00",
      spent: 12,
      spentText: "$12.00",
      used: 12,
      usedText: "$12.00",
      left: 188,
      leftText: "$188.00",
      remainingFraction: 0.94,
      remainingPercent: 94,
      level: "ok",
      settings: {
        ...(echo.settings as Doc),
        monthlyUsd: "200",
        renews: "2026-09-10",
        revision: "2",
        reading: { remainingUsd: "143.20", atEpoch: cycleStart - 10 * DAY, enteredAtEpoch: cycleStart - 10 * DAY + 600 },
        readingUnusedReason: "beforeRefill",
        updatedAtEpoch: cycleStart - 10 * DAY + 600,
      },
      dataIssues: ["readingUnused"],
      issue: `Your Console reading of $143.20 on ${new Date((cycleStart - 10 * DAY) * 1000).toLocaleDateString("en-US", {
        month: "short",
        day: "numeric",
        timeZone: "UTC",
      })} was before the last refill, so it is not used.`,
    }),
    extra(3, "hotel", {
      monthlyCredit: 100, monthlyCreditText: "$100.00", spent: 93, spentText: "$93.00",
      used: 93, usedText: "$93.00", left: 7, leftText: "$7.00", overage: 0, overageText: "$0.00",
      remainingFraction: 0.07, remainingPercent: 7, level: "critical", dataIssues: [], issue: "",
    }),
    extra(4, "india", {
      monthlyCredit: 100, monthlyCreditText: "$100.00", spent: 0, spentText: "$0.00",
      used: 0, usedText: "$0.00", left: 100, leftText: "$100.00", overage: 0, overageText: "$0.00",
      remainingFraction: 1, remainingPercent: 100, level: "ok", lastSeenEpoch: null,
      dataIssues: ["noTraffic"], issue: "No API traffic for this organization has reached CPA since counting began.",
    }),
  ]
  const unlinked = [
    ...(credits.unlinked as Doc[]),
    { organizationId: fakeOrg(0x20), firstSeenEpoch: built - 3 * DAY, lastSeenEpoch: built - 50 * 60, requests: 1, reason: "notConfigured" },
    { organizationId: fakeOrg(0x21), firstSeenEpoch: built - 6 * DAY, lastSeenEpoch: built - 5 * HOUR, requests: 12, reason: "overLimit" },
    { organizationId: fakeOrg(0x22), firstSeenEpoch: built - 9 * DAY, lastSeenEpoch: built - 2 * DAY, requests: 4, reason: "notConfigured" },
  ]
  next = { ...next, apiCredits: recountPool({ ...credits, accounts, unlinked }, built) }
  return next
}

/**
 * Quota Cache switched off two hours ago: the meter's open gap makes every
 * counted organization a lower bound, and the card says counting stopped.
 */
function withMeterStopped(doc: Doc): Doc {
  const built = doc.generatedAtEpoch as number
  const credits = doc.apiCredits as Doc
  const gap =
    "Quota Cache was not counting for part of this period, for example while it was off or reloading, so some spend may be missing. Enter a Console reading to correct it."
  const accounts = (credits.accounts as Doc[]).map((account) =>
    account.counted
      ? {
          ...account,
          lowerBound: true,
          dataIssues: ["meterGap", ...(account.dataIssues as string[])],
          issue: (account.dataIssues as string[]).length === 0 ? gap : account.issue,
        }
      : account,
  )
  const meter = { ...(credits.meter as Doc), stoppedAtEpoch: built - 2 * HOUR, stopReason: "disabled", updatedAtEpoch: built - 2 * HOUR }
  return { ...doc, apiCredits: recountPool({ ...credits, meter, accounts }, built) }
}

/**
 * OpenAI's cost report read ten minutes ago, settled through the day before
 * yesterday, UTC: the OpenAI card's Pro organization counts OpenAI's own
 * figure for its cycle's days up to then, and the meter's since. Its spend is
 * unchanged, $40.10 of it now the report's, beside the $38.75 the meter
 * priced the same days at. Only the degraded document has an OpenAI card.
 */
function withCostReport(doc: Doc): Doc {
  const built = doc.generatedAtEpoch as number
  const credits = doc.openaiApiCredits as Doc
  const through = Math.floor(built / DAY) * DAY - DAY
  const accounts = (credits.accounts as Doc[]).map((account) =>
    account.label === "Pro"
      ? {
          ...account,
          costReport: {
            fromEpoch: account.cycleStartEpoch,
            throughEpoch: through,
            spent: 40.1,
            spentText: "$40.10",
            metered: 38.75,
            meteredText: "$38.75",
            matchedBy: "header",
          },
        }
      : account,
  )
  const costReport = {
    fetchedAtEpoch: built - 10 * MINUTE,
    organization: (accounts.find((account) => account.label === "Pro") as Doc).organizationId,
    projects: [],
    throughEpoch: through,
    lastError: "",
    lastAttemptEpoch: built - 10 * MINUTE,
  }
  return { ...doc, openaiApiCredits: { ...credits, costReport, accounts } }
}

/**
 * The owner's first day: Quota Cache began counting three hours ago, after
 * every organization's cycle had started, and no Console reading has been
 * entered. Each organization counts only what it spent since then, so each
 * is a lower bound for the same reason, in the server's one sentence for it:
 * `meterStartedLate`, on the credit basis.
 */
function withFirstDay(doc: Doc): Doc {
  const built = doc.generatedAtEpoch as number
  const credits = doc.apiCredits as Doc
  const since = built - 3 * HOUR
  const spentSince: Record<string, number> = { alpha: 3.1, bravo: 1.25, charlie: 0.4, delta: 5.8, echo: 2.15 }
  const accounts = (credits.accounts as Doc[]).map((account) => {
    const credit = account.monthlyCredit as number
    const spent = spentSince[account.label as string] ?? 0
    const left = Math.max(0, credit - spent)
    const fraction = credit > 0 ? left / credit : 0
    return {
      ...account,
      basis: "credit",
      lowerBound: true,
      spent,
      spentText: usd(spent),
      spentSinceEpoch: account.cycleStartEpoch,
      used: spent,
      usedText: usd(spent),
      left,
      leftText: usd(left),
      overage: 0,
      overageText: "$0.00",
      remainingFraction: fraction,
      remainingPercent: Math.round(fraction * 100),
      level: levelOf(fraction),
      reading: null,
      cacheWriteExtra: 0,
      cacheWriteExtraText: "",
      meterSinceEpoch: since,
      lastSeenEpoch: Math.max(account.lastSeenEpoch as number, since + 20 * 60),
      dataIssues: ["meterStartedLate"],
      issue: "Counting began after this cycle started, so earlier spend is missing. Enter a Console reading to correct it.",
      settings: { ...(account.settings as Doc), reading: null, readingUnusedReason: "" },
    }
  })
  const meter = { ...(credits.meter as Doc), sinceEpoch: since, foreign: 0, gaps: [] }
  const unlinked = (credits.unlinked as Doc[]).map((org) => ({ ...org, firstSeenEpoch: since + 40 * 60, requests: 6 }))
  return { ...doc, apiCredits: recountPool({ ...credits, meter, accounts, unlinked }, built) }
}

/**
 * No meter file at all: Quota Cache older than 0.1.14, or not loaded since.
 * Every organization waits for one, and nothing is counted.
 */
function withoutMeter(doc: Doc): Doc {
  const built = doc.generatedAtEpoch as number
  const credits = doc.apiCredits as Doc
  const blank = {
    state: "pending",
    counted: false,
    hasEstimate: false,
    basis: "",
    lowerBound: false,
    spent: 0,
    spentText: "",
    spentSinceEpoch: null,
    used: 0,
    usedText: "",
    left: 0,
    leftText: "",
    overage: 0,
    overageText: "",
    remainingFraction: 0,
    remainingPercent: 0,
    level: "",
    reading: null,
    cacheWriteExtra: 0,
    cacheWriteExtraText: "",
    meterSinceEpoch: null,
    lastSeenEpoch: null,
    dataIssues: ["meterMissing"],
    issue: "Quota Cache has not saved an API meter yet. Update it to 0.1.14 or newer; counting starts when it next loads.",
  }
  const accounts = (credits.accounts as Doc[]).map((account) => ({ ...account, ...blank }))
  return { ...doc, apiCredits: recountPool({ ...credits, meter: null, accounts, unlinked: [] }, built) }
}

/**
 * Quota Cache cannot read its saved settings (settingsUnreadable). Nothing
 * entered on its page applies and nothing else gives a credit or a refill
 * date, so no organization is counted, each asks for both, and the card says
 * why. A stand-in for review, never a contract.
 */
function withSavedSettingsUnreadable(doc: Doc): Doc {
  const reason = "settingsUnreadable"
  const built = doc.generatedAtEpoch as number
  let next: Doc = {
    ...doc,
    apiCredits: {
      ...(doc.apiCredits as Doc),
      accounts: ((doc.apiCredits as Doc).accounts as Doc[]).map((account) => ({
        ...account,
        state: "needsSettings",
        counted: false,
        hasEstimate: false,
        basis: "",
        lowerBound: false,
        monthlyCredit: 0,
        monthlyCreditText: "",
        monthlyCreditSource: "none",
        spent: 0,
        spentText: "",
        spentSinceEpoch: null,
        used: 0,
        usedText: "",
        left: 0,
        leftText: "",
        estimateLeftText: "",
        overage: 0,
        overageText: "",
        remainingFraction: 0,
        remainingPercent: 0,
        level: "",
        cycleStartEpoch: null,
        renewsAtEpoch: null,
        renewsInSeconds: null,
        renewsSource: "none",
        reading: null,
        cacheWriteExtra: 0,
        cacheWriteExtraText: "",
        unpriced: [],
        dataIssues: ["needsCredit", "needsRefillDate"],
        issue: "Set this organization's monthly credit and refill date.",
      })),
    },
  }
  const credits = next.apiCredits as Doc
  const structural = ["noOrganization", "duplicateOrganization", "overLimit", "cacheTooOld"]
  const accounts = (credits.accounts as Doc[]).map((account) => {
    const settings = account.settings as Doc
    return {
      ...account,
      settings: {
        ...settings,
        notEditableReason: structural.includes(settings.notEditableReason as string) ? settings.notEditableReason : reason,
        revision: "",
        monthlyUsd: "",
        renews: "",
        reading: null,
        readingUnusedReason: "",
        updatedAtEpoch: null,
      },
    }
  })
  // A renewal date entered there does not apply either: the estimate does.
  const credentials = (next.credentials as Doc[]).map((credential) => {
    if (credential.renewalSource !== "dashboard") return credential
    const estimate = typeof credential.renewalEstimateAtEpoch === "number" ? credential.renewalEstimateAtEpoch : null
    return {
      ...credential,
      renewalSetting: null,
      renewalSource: estimate === null ? null : "estimated",
      renewalEstimated: estimate !== null,
      renewalAtEpoch: estimate,
    }
  })
  next = {
    ...next,
    credentials,
    apiCredits: recountPool({ ...credits, accounts, orphans: [], editing: { available: false, reason } }, built),
  }
  return next
}

/** The fallback's sentence for each reason there is no usable credit state: the plugin's own. */
const FALLBACK_ISSUES = {
  missing:
    "Quota Cache has not published this organization's credit. Update Quota Cache to 0.2.0 or newer and check that it is enabled.",
  unreadable: "Quota Glance cannot read Quota Cache's published credit state; check Quota Cache's page.",
  abandoned:
    "Quota Cache is running but no longer publishes API credit figures. Update it to 0.2.0 or newer, or check its page.",
}

/**
 * The card when Quota Cache publishes no credit state: older than 0.2.0, an
 * unreadable file, or one it no longer writes. Built as the plugin builds it,
 * from the snapshot alone: every organization listed with what its config
 * says, none counted, each with the sentence for the cause, and no figure
 * only Quota Cache could work out. No renewal date entered there is known.
 */
function withoutCreditState(doc: Doc, cause: keyof typeof FALLBACK_ISSUES): Doc {
  const credits = doc.apiCredits as Doc
  const accounts = (credits.accounts as Doc[]).map((account) => {
    const settings = account.settings as Doc
    return {
      id: account.id,
      label: account.label,
      order: account.order,
      organizationId: account.organizationId,
      state: "cacheTooOld",
      counted: false,
      hasEstimate: false,
      basis: "",
      lowerBound: false,
      monthlyCredit: 0,
      monthlyCreditText: "",
      monthlyCreditSource: "none",
      spent: 0,
      spentText: "",
      spentSinceEpoch: null,
      used: 0,
      usedText: "",
      left: 0,
      leftText: "",
      estimateLeftText: "",
      overage: 0,
      overageText: "",
      remainingFraction: 0,
      remainingPercent: 0,
      level: "",
      cycleStartEpoch: null,
      renewsAtEpoch: null,
      renewsInSeconds: null,
      renewsSource: "none",
      reading: null,
      cacheWriteExtra: 0,
      cacheWriteExtraText: "",
      unpriced: [],
      refusals: { total: 0, lastAtEpoch: null, claudeCodeTotal: 0, claudeCodeLastAtEpoch: null },
      meterSinceEpoch: null,
      lastSeenEpoch: null,
      dataIssues: ["cacheTooOld"],
      issue: FALLBACK_ISSUES[cause],
      settings: {
        editable: false,
        notEditableReason: "quotaCache",
        revision: "",
        monthlyUsd: "",
        configMonthlyUsd: settings.configMonthlyUsd,
        configMonthlyUsdInvalid: settings.configMonthlyUsdInvalid,
        renews: "",
        configRenews: settings.configRenews,
        configRenewsInvalid: settings.configRenewsInvalid,
        reading: null,
        readingUnusedReason: "",
        updatedAtEpoch: null,
      },
    }
  })
  const credentials = (doc.credentials as Doc[]).map((credential) => {
    if (credential.renewalSource !== "dashboard") return { ...credential, renewalSetting: null }
    const estimate = typeof credential.renewalEstimateAtEpoch === "number" ? credential.renewalEstimateAtEpoch : null
    return {
      ...credential,
      renewalSetting: null,
      renewalSource: estimate === null ? null : "estimated",
      renewalEstimated: estimate !== null,
      renewalAtEpoch: estimate,
    }
  })
  return {
    ...doc,
    credentials,
    renewalOrphans: [],
    apiCredits: {
      title: credits.title,
      currency: credits.currency,
      pricing: { asOf: "", source: "", cacheWrites: "" },
      meter: null,
      editing: { available: false, reason: "quotaCache" },
      pool: {
        hasEstimate: false,
        lowerBound: false,
        monthlyCredit: 0,
        monthlyCreditText: "",
        used: 0,
        usedText: "",
        left: 0,
        leftText: "",
        overage: 0,
        overageText: "",
        remainingFraction: 0,
        remainingPercent: 0,
        level: "",
        nextRefill: null,
        fullAtEpoch: null,
        fullInSeconds: null,
        accountCount: accounts.length,
        countedCount: 0,
        missingCount: accounts.length,
      },
      accounts,
      unlinked: [],
      orphans: [],
    },
  }
}

type Outcome = Doc | "unauthorized" | "down"

/** The states the app must render legibly, each served by its ?scenario= name. */
function scenarios(): Record<string, () => Outcome> {
  const golden = () => withAccountExtras(JSON.parse(readFileSync(fixture("summary"), "utf8")) as Doc)
  const degraded = () => withAccountExtras(JSON.parse(readFileSync(fixture("summary-degraded"), "utf8")) as Doc)

  return {
    golden,
    degraded,

    // Every hint a Claude reset can carry beside its button, at once.
    holds: () => withEveryHold(golden()),

    // Every kind of Claude reset, each in its group, at once.
    kinds: () => withEveryKind(golden()),
    // A Quota Cache older than the kinds: counts, a note, and no Claude button.
    "kinds-unreported": () => withKindsUnreported(golden()),

    // Each of a Codex account's banked resets on its own line: one inside a
    // week, two at the same instant, and one undated.
    expiries: () => withEveryExpiry(golden()),

    // Every Claude account has burned its weekly: the session card's face
    // when every reporting account is held out of its mean.
    "weekly-spent": () => withEveryWeeklySpent(golden()),

    // Data still renders; a banner names the reason above it.
    "stale-cache": () => stale(golden(), "cacheStale"),
    "stale-missing": () => stale(golden(), "cacheMissing"),
    "stale-roster": () => stale(golden(), "rosterUnavailable"),
    "stale-schema": () => stale(golden(), "snapshotSchemaUnsupported"),

    // Nothing has ever been polled: stale, and genuinely empty underneath.
    "never-observed": () => ({
      ...stale(golden(), "neverObserved"),
      observedAtEpoch: null,
      nextAttemptEpoch: null,
      counters: { credentials: 3, observedOK: 0, observeError: 0 },
      credentials: (golden().credentials as Doc[]).slice(0, 3).map((c) => ({
        ...c,
        status: "pending",
        lastObservedEpoch: 0,
      })),
      providers: [],
    }),

    // Not an error: a fresh install with no quota provider among its credentials.
    empty: () => ({
      ...golden(),
      counters: { credentials: 0, observedOK: 0, observeError: 0 },
      credentials: [],
      providers: [],
    }),

    // The OpenRouter card's other two faces. The degraded fixture already
    // carries a low balance whose last poll failed and has gone stale; these
    // are the two states no fixture holds. The wording is the server's.
    "balance-out": () =>
      withBalance(golden(), {
        remaining: -1.2,
        remainingText: "-$1.20",
        used: 101.7,
        level: "critical",
        subtext: "Out of credit · $101.70 spent of $100.50 purchased",
      }),
    "balance-unread": () =>
      withBalance(golden(), {
        hasReading: false,
        remaining: 0,
        remainingText: "",
        purchased: 0,
        used: 0,
        level: "",
        observedAtEpoch: 0,
        state: "pending",
        dataIssues: ["refreshPending"],
        subtext: "Waiting for Quota Cache to read the balance.",
      }),

    // A small install keeps its Accounts card, for the renewal date's link
    // to Quota Cache's page: one Claude account, its date entered there.
    "single-claude": () => {
      const doc = golden()
      const credential = (doc.credentials as Doc[]).find((one) => one.provider === "claude" && one.renewalSetting)!
      return { ...doc, credentials: [credential], providers: [], apiCredits: null }
    },

    // The Monthly API Credit card's states the golden documents do not hold.
    "api-states": () => withAPIStates(golden()),
    "meter-stopped": () => withMeterStopped(golden()),
    "first-day": () => withFirstDay(golden()),
    "no-meter": () => withoutMeter(golden()),
    // The OpenAI card with OpenAI's cost report covering part of its spend.
    "cost-report": () => withCostReport(degraded()),

    // Quota Cache cannot read its saved settings.
    "quota-cache-unreadable": () => withSavedSettingsUnreadable(golden()),
    // No usable credit state: Quota Cache rolled back below 0.2.0 over a
    // newer file, which the plugin finds abandoned.
    fallback: () => withoutCreditState(golden(), "abandoned"),

    // The plugin has been updated past what this bundle knows how to read.
    "future-schema": () => ({ ...golden(), schemaVersion: 2 }),

    unauthorized: () => "unauthorized",
    // Serve the document, but only through the dashboard password: CPA
    // refuses the console session first, each in its own words (see
    // CPA_REFUSALS). Exercise the console latch, the fall from a refused
    // console session to the password, and the sign-in screen's copy for each.
    "cpa-expired": golden,
    "cpa-banned": golden,
    "cpa-remote-off": golden,
    // The other way round: the plugin refuses the dashboard password, and only
    // a console session gets in.
    "token-refused": golden,
    down: () => "down",
  }
}

/**
 * Pushes the first countdown on the page a few seconds out, anchored to real
 * time rather than the rebase offset, so it runs out while the page is open and
 * has to say "resetting…" instead of counting past zero.
 */
function expiring(doc: Doc, inSeconds: number): Doc {
  const row = ((doc.providers as Doc[])[0]?.rows as Doc[] | undefined)?.[0]
  const entry = (row?.entries as Doc[] | undefined)?.[0]
  if (!row || !entry) return doc
  const at = nowSeconds() + inSeconds
  entry.resetAtEpoch = at
  entry.resetInSeconds = inSeconds
  entry.resetDisplayHint = "countdown"
  row.aggregate = { ...(row.aggregate as Doc), soonestResetAtEpoch: at, soonestResetInSeconds: inSeconds }
  return doc
}

/** A reply, kept whole so the press ledger can hand back the same bytes. */
type Reply = { status: number; headers: Record<string, string>; body: string }

/** The plugin's own JSON, as jsonResponse in internal/api/api.go writes it. */
function pluginJSON(status: number, body: unknown): Reply {
  return {
    status,
    headers: { "Content-Type": "application/json; charset=utf-8", "Cache-Control": "no-store" },
    body: JSON.stringify(body),
  }
}

function send(res: ServerResponse, reply: Reply, extra: Record<string, string> = {}): void {
  res.statusCode = reply.status
  for (const [name, value] of Object.entries({ ...reply.headers, ...extra })) res.setHeader(name, value)
  res.end(reply.body)
}

function json(res: ServerResponse, status: number, body: unknown): void {
  send(res, pluginJSON(status, body))
}

/**
 * A reply with no body. CPA's own 404, for a route it does not dispatch, is
 * exactly this; the plugin's refusal of a wrong password adds no-store.
 */
function bare(res: ServerResponse, status: number, noStore: boolean): void {
  res.statusCode = status
  if (noStore) res.setHeader("Cache-Control", "no-store")
  res.end()
}

/** The dashboard password, as the plugin reads it off a resource request. */
function presentedToken(req: IncomingMessage): string {
  return (req.headers.authorization ?? "").replace(/^Bearer /i, "").trim()
}

/** The management key, as CPA's middleware reads it: bearer, else the whole header, else X-Management-Key. */
function presentedKey(req: IncomingMessage): string {
  const header = req.headers.authorization ?? ""
  const space = header.indexOf(" ")
  const provided = space >= 0 && header.slice(0, space).toLowerCase() === "bearer" ? header.slice(space + 1) : header
  if (provided !== "") return provided
  const fallback = req.headers["x-management-key"]
  return typeof fallback === "string" ? fallback : ""
}

/**
 * CPA's refusals, in its own words — AuthenticateManagementKey in CPA's
 * internal/api/handlers/management/handler.go — which the page's classifier
 * matches exactly. `counted` is whether CPA adds it to the address's failures.
 */
const CPA_REFUSALS = {
  banned: { status: 403, error: "IP banned due to too many failed attempts. Try again in 29m40s", counted: false },
  remote: { status: 403, error: "remote management disabled", counted: false },
  missing: { status: 401, error: "missing management key", counted: true },
  invalid: { status: 401, error: "invalid management key", counted: true },
} as const

type CPARefusal = keyof typeof CPA_REFUSALS

/** The summary scenarios in which CPA refuses the console session. */
const CPA_SCENARIOS: Record<string, CPARefusal> = {
  unauthorized: "invalid",
  "cpa-expired": "invalid",
  "cpa-banned": "banned",
  "cpa-remote-off": "remote",
}

/** The press endings in which CPA refuses the console session before the plugin runs. */
const CPA_ENDINGS: Record<string, CPARefusal> = {
  "key-refused": "invalid",
  "ip-banned": "banned",
  "remote-off": "remote",
}

/** The press endings the plugin's gate answers on the token door, before its ledger. */
const GATE_ENDINGS = new Set(["cross-site", "too-early"])

/** A Go duration as CPA prints a ban's remainder: rounded to the second. */
function goDuration(ms: number): string {
  const total = Math.max(0, Math.round(ms / 1000))
  const h = Math.floor(total / 3600)
  const m = Math.floor((total % 3600) / 60)
  const s = total % 60
  if (h > 0) return `${h}h${m}m${s}s`
  if (m > 0) return `${m}m${s}s`
  return `${s}s`
}

/**
 * Whether the browser says this request did not come from a script on this
 * page, as crossSite in internal/api/api.go reads it: each header may be
 * absent, but a present one must say same-origin, a script fetch, and no
 * destination, and nothing may say it is a prefetch.
 */
function crossSite(headers: IncomingMessage["headers"]): boolean {
  const only = (name: string, ...allowed: string[]) => {
    const value = headers[name]
    if (value === undefined) return true
    return (Array.isArray(value) ? value : value.split(",")).every((one) => allowed.includes(one.trim().toLowerCase()))
  }
  if (!only("sec-fetch-site", "same-origin") || !only("sec-fetch-mode", "cors", "same-origin") || !only("sec-fetch-dest", "empty")) {
    return true
  }
  return headers["sec-purpose"] !== undefined || headers.purpose !== undefined
}

const PRESS_ID = /^[A-Za-z0-9_-]{16,64}$/
const MAX_PRESS_BYTES = 4096

/** The kinds of Claude reset a press may name. */
export const PRESS_KINDS: ReadonlySet<string> = new Set(["full", "fable", "weekly", "session"])

/** A press. `kind` is "" when it named none. */
type Press = { credentialId: string; pressId: string | null; kind: string }

/**
 * A press, from the POST body or the decoded spend header — the same object
 * either way — or the error code the plugin answers with when it is not one.
 *
 * A kind is optional; when present it must be one of the four a press may
 * name, or the press is malformed. Whether the credential needs one, or may
 * have one, is the document's question, asked once the press is past the
 * ledger.
 */
function parsePress(raw: string, pressRequired: boolean): Press | string {
  let body: unknown
  try {
    body = JSON.parse(raw)
  } catch {
    return "invalid_request"
  }
  if (body === null || typeof body !== "object" || Array.isArray(body)) return "invalid_request"
  const { credentialId, confirmed, pressId, kind } = body as Record<string, unknown>
  if (credentialId !== undefined && typeof credentialId !== "string") return "invalid_request"
  if (confirmed !== undefined && typeof confirmed !== "boolean") return "invalid_request"
  if (kind !== undefined && kind !== null && (typeof kind !== "string" || !PRESS_KINDS.has(kind))) return "invalid_request"
  if (confirmed !== true) return "confirmation_required"
  const named = typeof kind === "string" ? kind : ""
  if (pressId === undefined || pressId === null) {
    return pressRequired ? "invalid_request" : { credentialId: credentialId ?? "", pressId: null, kind: named }
  }
  if (typeof pressId !== "string" || !PRESS_ID.test(pressId)) return "invalid_request"
  return { credentialId: credentialId ?? "", pressId, kind: named }
}

/**
 * A header carrying JSON as unpadded base64url, decoded as the plugin decodes
 * it, or null when it is not one: absent, repeated, too long, or anything but
 * base64url. Node's decoder skips what it does not understand, and the
 * plugin's refuses it.
 */
function headerJSON(value: string | string[] | undefined, maxBytes: number): string | null {
  if (typeof value !== "string" || value.length > Math.ceil((maxBytes * 4) / 3)) return null
  if (!/^[A-Za-z0-9_-]*$/.test(value) || value.length % 4 === 1) return null
  let raw: string
  try {
    raw = new TextDecoder("utf-8", { fatal: true }).decode(Buffer.from(value, "base64url"))
  } catch {
    return null
  }
  return raw.trimStart().startsWith("{") ? raw : null
}

/** The spend header, decoded as the plugin decodes it, or the error code to answer with. */
function pressFromHeader(value: string | string[] | undefined): Press | string {
  if (typeof value === "string" && value.length > MAX_PRESS_BYTES) return "invalid_request"
  const raw = headerJSON(value, MAX_PRESS_BYTES)
  return raw === null ? "invalid_request" : parsePress(raw, true)
}

/**
 * What the plugin answers a fresh press with, per ?redeem=. `gateway` and
 * `dropped` are the plugin spending the reset and the answer being lost on the
 * way back, which is why their reply is a reset: a second press with the same
 * press id is answered with it, from the ledger.
 *
 * Every answer says whether Quota Cache was asked to refresh, as the plugin's
 * do: yes after each that spent or may have, with the instant it was asked,
 * no after the rest, and no after `refresh-failed`, a reset whose request
 * could not be written or that no running Quota Cache would read.
 *
 * Every outcome names the kind it spent, as the plugin's do: the press's own
 * on Claude, null on Codex. `other-kind-unresolved` names an earlier press of
 * the other kind of the two a Claude account most often holds.
 */
function pressReply(ending: string, provider: string, kind: string): Reply {
  const refresh = (refreshRequested: boolean) =>
    refreshRequested ? { refreshRequested, refreshRequestedAtEpoch: nowSeconds() } : { refreshRequested }
  const outcome = (name: string, windowsReset: number, remainingCount: number, cooldown = "", refreshRequested = false) =>
    pluginJSON(200, {
      provider,
      kind: kind === "" ? null : kind,
      outcome: name,
      windowsReset,
      remainingCount,
      snapshotPending: true,
      ...refresh(refreshRequested),
      ...(cooldown === "" ? {} : { cooldown }),
    })
  const failure = (status: number, error: string, fields: Record<string, unknown> = {}) =>
    pluginJSON(status, { error, ...fields, refreshRequested: false })
  switch (ending) {
    case "nothing-to-reset":
      return outcome("nothingToReset", 0, 0, "", true)
    case "no-credit":
      return outcome("noCredit", 0, 0)
    case "failed":
      return outcome("failed", 0, 1)
    // Claude's refusals: nothing spent, the count unchanged.
    case "not-limited":
      return outcome("notLimited", 0, 1)
    case "cooldown":
      return outcome("cooldown", 0, 1)
    case "paused":
      return outcome("paused", 0, 1)
    case "ineligible":
      return outcome("ineligible", 0, 1)
    // The answer to a second press after an unknown outcome, when the first
    // had gone through.
    case "already-used":
      return outcome("alreadyUsed", 0, 1, "cleared", true)
    // A reset spent, and CPA's cooldown on the credential not cleared after it.
    case "cooldown-failed":
      return outcome("reset", 2, 1, "failed", true)
    case "cooldown-unsupported":
      return outcome("reset", 2, 1, "unsupported", true)
    case "cooldown-unconfirmed":
      return outcome("reset", 0, 1, "unconfirmed", true)
    // A reset spent, and Quota Cache's directory not there to ask in, or no
    // Quota Cache 0.2.0 or newer running to read the request.
    case "refresh-failed":
      return outcome("reset", 2, 1, "cleared")
    case "refused":
      return failure(502, "provider_refused")
    case "unavailable":
      return failure(502, "provider_unavailable")
    case "rate-limited":
      return failure(502, "provider_rate_limited")
    // A first unknown answer: the claim's window closes ten minutes on, and
    // the reset may be gone, so Quota Cache was asked to look.
    case "outcome-unknown":
      return pluginJSON(502, { error: "outcome_unknown", retryUntilEpoch: nowSeconds() + 600, ...refresh(true) })
    // An unknown claim whose window closed before it could be settled.
    case "window-closed":
      return failure(502, "retry_window_closed")
    case "unusable":
      return failure(409, "credential_unusable")
    case "in-flight":
      return failure(409, "already_in_flight")
    case "not-redeemable":
      return failure(409, "not_redeemable")
    // The plugin's answers about kinds, each before anything was sent. The
    // first two also come of a press that names no kind on Claude, or one on
    // Codex (see kindCheck); these endings put them on any press.
    case "kind-required":
      return failure(400, "kind_required")
    case "invalid-kind":
      return failure(400, "invalid_kind")
    // An earlier press of the other kind on this account has an unknown
    // outcome, and its window closes ten minutes on.
    case "other-kind-unresolved":
      return failure(409, "other_kind_unresolved", {
        pendingKind: kind === "fable" ? "full" : "fable",
        retryUntilEpoch: nowSeconds() + 600,
      })
    default:
      return outcome("reset", 2, 1, "cleared", true)
  }
}

/** Every ending, for the warning that names them when ?redeem= is misspelled. */
const ENDINGS = [
  "reset",
  "nothing-to-reset",
  "no-credit",
  "failed",
  "not-limited",
  "cooldown",
  "paused",
  "ineligible",
  "already-used",
  "cooldown-failed",
  "cooldown-unsupported",
  "cooldown-unconfirmed",
  "refresh-failed",
  "refused",
  "unavailable",
  "rate-limited",
  "outcome-unknown",
  "window-closed",
  "unusable",
  "in-flight",
  "not-redeemable",
  "kind-required",
  "invalid-kind",
  "other-kind-unresolved",
  "switched-off",
  // The transport, after the plugin answered.
  "gateway",
  "dropped",
  // Console door only: CPA, before the plugin.
  ...Object.keys(CPA_ENDINGS),
  // Token door only: the plugin's gate, before its ledger.
  ...GATE_ENDINGS,
]

/** How long the press ledger remembers a finished press, as the plugin's does. */
const LEDGER_TTL_MS = 10 * 60 * 1000

/**
 * The plugin's document check on the kind, or null when the press passes it:
 * a Claude press must name a kind, and a Codex press must not. The fixture
 * knows a credential's provider by its id, as press() does; the plugin reads
 * it from the document.
 */
function kindCheck(provider: string, kind: string): Reply | null {
  if (provider === "claude" && kind === "") return pluginJSON(400, { error: "kind_required", refreshRequested: false })
  if (provider !== "claude" && kind !== "") return pluginJSON(409, { error: "not_redeemable", refreshRequested: false })
  return null
}

export interface FixtureOptions {
  /**
   * How long a press takes to answer. Slow enough by default to see the button
   * settle into its pending state, which is the half of this interaction a
   * static review cannot check; the tests set it to zero.
   */
  pressDelayMs?: number
}

export function goldenFixtureRoute(options: FixtureOptions = {}): Plugin {
  const pressDelayMs = options.pressDelayMs ?? 700
  // Fixed for the life of the dev server. See rebase().
  let offset: number | null = null

  /** A scenario's document as the summary route serves it: rebased unless ?rebase=0. */
  const serve = (result: Doc, rebased: boolean): Doc => {
    offset ??= nowSeconds() - (result.generatedAtEpoch as number)
    return rebased ? (rebase(result, offset) as Doc) : result
  }

  return {
    name: "quota-glance:golden-fixture-route",
    apply: "serve",
    configureServer(server) {
      const warn = (message: string) => server.config.logger.warn(`[quota-glance fixture] ${message}`, { timestamp: true })

      // CPA's management sign-in, for this one address: the dev server's
      // whole audience. Five counted failures ban it for thirty minutes, a
      // success clears the count, and a ban outlasts every scenario. Restarting
      // the dev server lifts it, which is the one thing CPA's own ban does not
      // allow.
      let failures = 0
      let bannedUntil = 0

      /** CPA's middleware: true when the request may go on to the plugin. */
      const admit = (req: IncomingMessage, res: ServerResponse, forced: CPARefusal | null): boolean => {
        res.setHeader("X-CPA-VERSION", "dev")
        const refuse = (status: number, error: string) => {
          res.statusCode = status
          res.setHeader("Content-Type", "application/json; charset=utf-8")
          res.end(JSON.stringify({ error }))
          return false
        }
        const now = Date.now()
        if (bannedUntil > now) {
          return refuse(403, `IP banned due to too many failed attempts. Try again in ${goDuration(bannedUntil - now)}`)
        }
        if (bannedUntil !== 0) {
          bannedUntil = 0
          failures = 0
        }
        const key = presentedKey(req)
        const refusal: CPARefusal | null =
          forced === "banned" || forced === "remote" ? forced : key === "" ? "missing" : forced
        if (refusal === null) {
          failures = 0
          return true
        }
        const { status, error, counted } = CPA_REFUSALS[refusal]
        if (counted) {
          failures++
          warn(`CPA would count this as a failed management sign-in (${error}): ${failures} of 5`)
          if (failures >= 5) {
            bannedUntil = now + 30 * 60 * 1000
            failures = 0
            warn("CPA would now ban this address from management for 30 minutes; restart the dev server to lift it")
          }
        }
        return refuse(status, error)
      }

      // The press ledger: each press id's answer, so a second copy of a press
      // is answered with the first copy's bytes and X-Quota-Glance-Replayed,
      // and spends nothing — as internal/api/ledger.go does.
      const ledger = new Map<
        string,
        { credentialId: string; kind: string; reply: Promise<Reply>; finishedAt: number | null }
      >()

      /**
       * Answers a press that got past every gate. Spends nothing: replies with
       * whichever ending ?redeem= names, after a delay, so the dialog, the
       * outcome line and every failure message can be reviewed without a
       * Codex or Claude account.
       */
      const press = (res: ServerResponse, { credentialId, pressId, kind }: Press, ending: string): void => {
        // The plugin names the provider it spoke to, and the outcome line is
        // worded from it, so the answer has to match the credential pressed.
        const provider = credentialId.startsWith("claude-") ? "claude" : "codex"
        const now = Date.now()
        for (const [id, entry] of ledger) {
          if (entry.finishedAt !== null && now - entry.finishedAt >= LEDGER_TTL_MS) ledger.delete(id)
        }
        let settle: (reply: Reply) => void = () => undefined
        if (pressId !== null) {
          const held = ledger.get(pressId)
          if (held) {
            // The same press id naming another credential, or another kind,
            // is a broken client or a forgery, and either way not a spend.
            if (held.credentialId !== credentialId || held.kind !== kind) {
              return json(res, 400, { error: "invalid_request" })
            }
            void held.reply.then((reply) => send(res, reply, { "X-Quota-Glance-Replayed": "1" }))
            return
          }
          const entry = {
            credentialId,
            kind,
            reply: new Promise<Reply>((resolve) => (settle = resolve)),
            finishedAt: null as number | null,
          }
          ledger.set(pressId, entry)
          const resolve = settle
          settle = (reply) => {
            entry.finishedAt = Date.now()
            resolve(reply)
          }
        }
        if (!ENDINGS.includes(ending)) warn(`unknown ending ${ending}, answering reset; try one of: ${ENDINGS.join(", ")}`)
        // Refused by the document check before the redeemer runs, and
        // recorded against the press id like any other answer.
        const refused = kindCheck(provider, kind)
        if (refused !== null) {
          settle(refused)
          return send(res, refused)
        }
        setTimeout(() => {
          const reply = pressReply(ending, provider, kind)
          settle(reply)
          if (ending === "dropped") {
            // The connection drops with no answer at all, which the page has
            // to report as unknown rather than as nothing spent.
            res.destroy()
          } else if (ending === "gateway") {
            // A reverse proxy giving up on a slow press: its own page, no code.
            res.statusCode = 504
            res.setHeader("Content-Type", "text/html")
            res.end("<html><body>504 Gateway Time-out</body></html>")
          } else {
            send(res, reply)
          }
        }, pressDelayMs)
      }

      // Every press path, every method. Registered before Vite's own
      // middleware, the proxy among them, so nothing here is ever forwarded.
      server.middlewares.use((req, res, next) => {
        const url = new URL(req.url ?? "/", "http://localhost")
        if (!PRESS_PATHS.has(url.pathname)) return next()
        const method = (req.method ?? "GET").toUpperCase()
        const ending = url.searchParams.get("redeem") ?? "reset"

        if (url.pathname === RESOURCE_REDEEM_PATH) {
          // CPA dispatches only GET to a resource route, and the plugin has no
          // GET /redeem: the page's old resource POST ends at CPA's bare 404.
          return method === "GET" ? json(res, 404, { error: "not_found" }) : bare(res, 404, false)
        }

        if (url.pathname === SPEND_PATH) {
          if (method !== "GET") return bare(res, 404, false)
          const doorEnding = ending in CPA_ENDINGS ? "reset" : ending
          if (doorEnding !== ending) warn(`ending ${ending} is CPA refusing a console session; the token door never meets it`)
          // In the plugin's order: the fetch-metadata gate, early data, the
          // password, the switch, the header. None of them costs anything.
          if (crossSite(req.headers) || ending === "cross-site") return json(res, 403, { error: "cross_site" })
          if (req.headers["early-data"] !== undefined || ending === "too-early") return json(res, 425, { error: "too_early" })
          // The plugin's refusal of a wrong password is a bare 401.
          if (presentedToken(req) !== DEV_TOKEN) return bare(res, 401, true)
          if (ending === "switched-off") return json(res, 404, { error: "not_found" })
          const parsed = pressFromHeader(req.headers["x-quota-glance-spend"])
          if (typeof parsed === "string") return json(res, 400, { error: parsed })
          return press(res, parsed, doorEnding)
        }

        // The console door: CPA's sign-in first, then the plugin.
        if (!admit(req, res, CPA_ENDINGS[ending] ?? null)) return
        if (method !== "POST") return bare(res, 404, false)
        const doorEnding = GATE_ENDINGS.has(ending) ? "reset" : ending
        if (doorEnding !== ending) warn(`ending ${ending} is the token door's gate; the console door never meets it`)
        if (ending === "switched-off") return json(res, 404, { error: "not_found" })
        const media = (req.headers["content-type"] ?? "").split(";")[0]?.trim().toLowerCase() ?? ""
        if (media !== "" && media !== "application/json") return json(res, 415, { error: "unsupported_media_type" })

        let raw = ""
        req.setEncoding("utf8")
        req.on("data", (chunk: string) => (raw += chunk))
        req.on("end", () => {
          if (raw.length > MAX_PRESS_BYTES) return json(res, 400, { error: "invalid_request" })
          const parsed = parsePress(raw, false)
          if (typeof parsed === "string") return json(res, 400, { error: parsed })
          press(res, parsed, doorEnding)
        })
      })

      // Both retired settings paths, every method. Registered before Vite's
      // own middleware, the proxy among them, so nothing sent to either is
      // ever forwarded. The plugin answers each with 410 settings_moved before
      // reading a body or a header, and checks no password: it reads and
      // writes nothing. CPA still dispatches only the registered method,
      // and signs the console door in first.
      server.middlewares.use((req, res, next) => {
        const url = new URL(req.url ?? "/", "http://localhost")
        if (!SETTINGS_PATHS.has(url.pathname)) return next()
        const method = (req.method ?? "GET").toUpperCase()
        const moved = () => json(res, 410, { error: "settings_moved", movedTo: "quota-cache" })
        if (url.pathname === SAVE_SETTINGS_PATH) return method === "GET" ? moved() : bare(res, 404, false)
        if (!admit(req, res, null)) return
        return method === "POST" ? moved() : bare(res, 404, false)
      })

      server.middlewares.use((req, res, next) => {
        const url = new URL(req.url ?? "/", "http://localhost")
        const viaCPA = url.pathname === MANAGEMENT_PATH
        if (!viaCPA && url.pathname !== RESOURCE_PATH) return next()

        const all = scenarios()
        const name = url.searchParams.get("scenario") ?? "golden"
        const pick = all[name]
        if (!pick) {
          res.statusCode = 404
          res.end(`unknown scenario ${name}; try one of: ${Object.keys(all).join(", ")}, expiring`)
          return
        }

        if (viaCPA) {
          // CPA's middleware answers a missing, wrong or banned key in JSON,
          // in its own words, before the plugin runs.
          if (!admit(req, res, CPA_SCENARIOS[name] ?? null)) return
        } else if (name === "unauthorized" || name === "token-refused" || presentedToken(req) !== DEV_TOKEN) {
          // The plugin's own refusal of the dashboard password: a bare 401,
          // as tokenRefusal in internal/api/api.go answers it.
          return bare(res, 401, true)
        }

        const result = pick()
        if (result === "unauthorized") return bare(res, 401, true)
        if (result === "down") return bare(res, 503, true)

        let doc = serve(result, url.searchParams.get("rebase") !== "0")
        const runsOutIn = Number(url.searchParams.get("expiring"))
        if (Number.isFinite(runsOutIn) && runsOutIn > 0) doc = expiring(doc, runsOutIn)

        const body = `${JSON.stringify(doc, null, 2)}\n`
        const etag = `"${createHash("sha256").update(body).digest("hex")}"`

        res.setHeader("Content-Type", "application/json; charset=utf-8")
        res.setHeader("Cache-Control", "no-store")
        res.setHeader("ETag", etag)
        if (req.headers["if-none-match"] === etag) {
          res.statusCode = 304
          res.end()
          return
        }
        res.statusCode = 200
        res.end(body)
      })
    },
  }
}
