// What the Monthly API Credit card says about each Console organization, in
// words. The OpenAI API credit and the Google Cloud credit are drawn by the
// same card, from the same shape, and say the few things that differ in their
// own words: CreditCopy. The Google credit is granted differently, a grant
// each month that stacks on what is left rather than a refill, and the card
// words that from the document's grant model (grantWords).
//
// Every figure on the card is an estimate: Quota Cache prices the tokens CPA
// metered for each organization at Anthropic's list prices, from a Console
// reading entered on its page or from the monthly credit since the last
// refill, and publishes the result. The card says so once ("est." in the
// column heads, ≈ on the pool's figure) and marks a figure that is only a
// bound — some spend may be missing — with ≤ on what is left and ≥ on what is
// used, which on a stacking credit is no bound and stays ≈.
//
// Every amount printed is the server's text. Nothing here adds, subtracts or
// rounds money: Quota Cache does that on exact rationals and hands over
// `leftText`, `usedText` and the rest, and a figure re-derived in floating
// point here could read a cent off the one beside it. The only numbers this
// compares are the server's own, against zero or an instant, to pick a word.
//
// Nothing on the card is edited here. Quota Cache's page is where its values
// are entered, and a line that asks for one ends with a link there when this
// browser may follow one (quotaCacheLink.ts); the card draws the link.
//
// Imports nothing but types, so node loads it directly in test/. Durations
// are therefore returned as instants (`since`, `at`) and printed by the card.

import type { FoldFlag } from "./pool"
import type { APICreditAccount, APICreditAccountCostReport, APICreditGap, APICreditMeter, APICredits } from "./types"

/**
 * The colour of a mark: a level's ("low", "critical"), a reading that needs a
 * look ("warn"), one that cannot be used until someone acts ("bad"), or a fact
 * with nothing wrong in it ("quiet").
 */
export type CreditTone = "low" | "critical" | "warn" | "bad" | "quiet"

/**
 * One thing worth saying about an account: an optional figure, the word for
 * it, and, for figures that have aged, the instant they were last saved —
 * printed as "2h old" by the card, which owns the clock. An aged mark's word
 * is "" when its age is all there is to say.
 */
export interface CreditMark {
  figure: string
  word: string
  tone: CreditTone
  since?: number
}

/**
 * What a line's link to Quota Cache's page asks for: a Console reading, the
 * setting the row lacks, or, for a Google billing account with no key
 * assigned, its keys, which are assigned on another card of that page. "Enter
 * Console reading in Quota Cache", "Set in Quota Cache" and "Assign keys in
 * Quota Cache".
 */
export type CreditLink = "reading" | "settings" | "keys"

/**
 * A sentence about an account or the pool. `{age}` stands for how long ago
 * `since` was; `at` is an instant the card prints after the sentence, as a
 * date and time; `link` asks for a link to Quota Cache's page after it.
 */
export interface CreditNote {
  text: string
  tone: "bad" | "warn" | "quiet"
  since?: number
  at?: number
  link?: CreditLink
}

/** A stop shorter than this is a restart or an update, not a gap: client.MeterBriefGap. */
export const BRIEF_GAP_SECONDS = 5 * 60

/** What a row calls its account: its label, else quota-cache's id for the item. */
export function creditName(account: Pick<APICreditAccount, "id" | "label">): string {
  return account.label || account.id
}

const has = (account: Pick<APICreditAccount, "dataIssues">, issue: string) => account.dataIssues.includes(issue)

/**
 * A monthly credit of $0 that leaves nothing to estimate. On a stacking
 * credit a $0 grant adds nothing, but what the reading held is still there,
 * with its own available, left and level, so it is drawn as any other.
 */
const zeroCredit = (account: Pick<APICreditAccount, "dataIssues" | "available">) =>
  has(account, "zeroCredit") && account.available === undefined

/**
 * Whether spend is past the credit now. On a refilled credit, any overage is:
 * nothing is left while there is one. A stacking credit's overage is all the
 * spend past it since the reading, which Google billed to the Prepay balance,
 * and it stays after a later grant adds to what is left; so while anything
 * is left it is past, not now, and the server's fraction and level stand.
 */
export function pastCredit(account: Pick<APICreditAccount, "overage" | "available" | "left">): boolean {
  return account.overage > 0 && (account.available === undefined || account.left <= 0)
}

/**
 * How much of its credit an account has left, as a word, or null when that is
 * unremarkable or unknown: "out" once Anthropic refused it for low credit,
 * "Prepay empty" once Google refused a billing account's requests because
 * its Prepay balance is $0, which pauses the credit whatever is left of it,
 * "past credit" while spend is past the credit (pastCredit), else the
 * server's level. The figure is the amount left.
 */
export function creditLevel(
  account: Pick<APICreditAccount, "state" | "hasEstimate" | "level" | "leftText" | "left" | "overage" | "dataIssues" | "available">,
): CreditMark | null {
  if (account.state === "out") return { figure: account.leftText, word: "out", tone: "critical" }
  // Said as a word: what is left stands, and cannot be spent until funds are
  // added. The line under the row says so, and when.
  if (has(account, "prepayEmpty")) return { figure: "", word: "Prepay empty", tone: "bad" }
  if (!account.hasEstimate || zeroCredit(account)) return null
  // Said as a word: the figure would be $0.00, and the overage is in the
  // note under the row.
  if (pastCredit(account) && has(account, "overCredit")) return { figure: "", word: "past credit", tone: "low" }
  if (account.level === "critical") return { figure: account.leftText, word: "critical", tone: "critical" }
  if (account.level === "low") return { figure: account.leftText, word: "low", tone: "low" }
  return null
}

/**
 * What the account's state says beside its name, or null when it is counted
 * and complete. Figures that have gone stale carry their age (`since`, the
 * meter's last save); a bound says "incomplete"; one not counted says why in
 * a word or two.
 */
export function creditCondition(
  account: Pick<APICreditAccount, "state" | "lowerBound" | "counted">,
  meter: Pick<APICreditMeter, "updatedAtEpoch"> | null,
): CreditMark | null {
  switch (account.state) {
    case "stale":
      return meter
        ? { figure: "", word: "", tone: "warn", since: meter.updatedAtEpoch }
        : { figure: "", word: "stale", tone: "warn" }
    case "ok":
      return account.lowerBound ? { figure: "", word: "incomplete", tone: "warn" } : null
    case "out":
      // The level already says out, which no missing spend can change.
      return null
    case "needsSettings":
      return { figure: "", word: "not set", tone: "warn" }
    case "pending":
      return { figure: "", word: "not counted yet", tone: "quiet" }
    case "misconfigured":
      return { figure: "", word: "not set up", tone: "warn" }
    case "cacheTooOld":
      // Neutral: the row's own sentence says why, which differs by cause.
      return { figure: "", word: "no figures", tone: "warn" }
    default:
      // A state this bundle does not know. It is not passed off as fine.
      return account.counted ? null : { figure: "", word: "not counted", tone: "quiet" }
  }
}

/**
 * A mark's words, with aged figures' age as the card printed it: "2h old", or
 * the word alone.
 */
export function markText(mark: CreditMark, age: string): string {
  if (mark.since === undefined) return mark.word
  return mark.word ? `${mark.word} · ${age} old` : `${age} old`
}

/**
 * A condition as one word, whoever carries it: its word, or "stale" for a
 * figure that has aged, whose own chip says only how long ago.
 */
export function conditionKey(mark: CreditMark): string {
  return mark.word || (mark.since !== undefined ? "stale" : "")
}

/** A mark's tone, as a shut fold's chip can colour it. */
const FLAG_TONE: Record<CreditTone, FoldFlag["tone"]> = {
  low: "low",
  warn: "low",
  critical: "critical",
  bad: "critical",
  quiet: "",
}

/**
 * The shut card's flags: each organization worth opening the card for, by
 * label, with what is left and its state in words — "charlie $0.00 out",
 * "bravo 2h old", "echo incomplete". One not counted yet is not named:
 * nothing is wrong with it, and the pool's line already says it is not
 * counted. `age` prints how long ago an instant was.
 *
 * A level is always its account's own chip. A condition two or more
 * accounts share is one chip with a count — "5 incomplete" — after the
 * accounts' own chips, and a level chip whose account is among them no
 * longer repeats it.
 */
export function creditFlags(
  accounts: APICreditAccount[],
  meter: Pick<APICreditMeter, "updatedAtEpoch"> | null,
  age: (since: number) => string,
): FoldFlag[] {
  const loud = (mark: CreditMark | null): mark is CreditMark => mark !== null && mark.tone !== "quiet"
  const rows = accounts.map((account) => ({ account, level: creditLevel(account), condition: creditCondition(account, meter) }))
  const shared = new Map<string, { mark: CreditMark; count: number }>()
  for (const { condition } of rows) {
    if (!loud(condition)) continue
    const key = conditionKey(condition)
    const held = shared.get(key)
    if (held) held.count++
    else shared.set(key, { mark: condition, count: 1 })
  }
  const merged = (mark: CreditMark) => (shared.get(conditionKey(mark))?.count ?? 0) >= 2

  const own = rows.flatMap(({ account, level, condition }): FoldFlag[] => {
    const marks = [level, condition].filter(loud).filter((mark) => mark === level || !merged(mark))
    if (marks.length === 0) return []
    const worst = marks.find((mark) => mark.tone === "critical" || mark.tone === "bad") ?? marks[0]!
    return [
      {
        id: account.id,
        name: creditName(account),
        figure: marks[0]!.figure,
        word: marks
          .map((mark) => markText(mark, mark.since !== undefined ? age(mark.since) : ""))
          .filter(Boolean)
          .join(" · "),
        tone: FLAG_TONE[worst.tone],
      },
    ]
  })
  const counted = [...shared.entries()]
    .filter(([, { count }]) => count >= 2)
    .map(([key, { mark, count }]): FoldFlag => ({
      id: `condition:${key}`,
      name: "",
      figure: String(count),
      word: key,
      tone: FLAG_TONE[mark.tone],
    }))
  return [...own, ...counted]
}

/** What stands in a row's bar column: the bar itself, or the reason there is none. */
export type CreditBar =
  | {
      kind: "bar"
      fraction: number
      level: string
      /** Empty, on a red track: Anthropic refused it, or spend is past the credit (pastCredit). */
      empty: "" | "out" | "over"
    }
  | { kind: "none"; text: string }

/**
 * The bar, or the words in its place on a dashed rule, so an absent figure is
 * never drawn as an empty bar. A settings gap says which value to set, on a
 * stacking credit (`words`) its grant date rather than a refill date, or that
 * it needs a reading; a billing account with no key assigned says so.
 */
export function creditBar(
  account: Pick<APICreditAccount, "state" | "hasEstimate" | "remainingFraction" | "level" | "left" | "overage" | "dataIssues" | "available">,
  words: Pick<GrantWords, "date"> = REFILL_WORDS,
): CreditBar {
  switch (account.state) {
    case "misconfigured":
      return { kind: "none", text: "configuration needs fixing" }
    case "cacheTooOld":
      return { kind: "none", text: "no figures from Quota Cache" }
    case "pending":
      return { kind: "none", text: has(account, "needsCredentials") ? "no key assigned" : "waiting for the meter" }
    case "needsSettings": {
      const credit = has(account, "needsCredit")
      const refill = has(account, "needsRefillDate")
      if (credit && refill) return { kind: "none", text: `set credit and ${words.date}` }
      if (refill) return { kind: "none", text: `set the ${words.date}` }
      if (!credit && has(account, "needsReading")) return { kind: "none", text: "enter a reading" }
      return { kind: "none", text: credit ? "set the monthly credit" : `set credit and ${words.date}` }
    }
  }
  if (zeroCredit(account)) return { kind: "none", text: "no credit this month" }
  if (!account.hasEstimate) return { kind: "none", text: "no estimate" }
  const fraction = Math.max(0, Math.min(1, account.remainingFraction))
  if (account.state === "out") return { kind: "bar", fraction: 0, level: "critical", empty: "out" }
  if (pastCredit(account)) return { kind: "bar", fraction: 0, level: "critical", empty: "over" }
  return { kind: "bar", fraction, level: account.level, empty: "" }
}

/** What a row prints in its two figure columns. A null figure is a dash, never $0.00. */
export interface CreditFigures {
  left: string | null
  /** "≤" on a bound: there may be less left. */
  leftMark: "" | "≤"
  /** "of $200.00", "" when the credit is not known; on a stacking credit, what was available. */
  of: string
  /** The figure stands alone, with no credit to be a share of: "$106.00 left". */
  leftAlone: boolean
  used: string | null
  /** "≥" on a bound: there may be more used. Never on what a stacking credit used. */
  usedMark: "" | "≥"
  /** "used" of the credit, or "spent" when there is no credit for it to be a share of. */
  usedWord: "used" | "spent"
  /** How far spend passed the credit, "" when it has not. */
  past: string
}

/**
 * The row's figures. Without the card's ≈ — the column heads say "est." once
 * — and with ≤ and ≥ on a bound. An account Anthropic refused prints what it
 * is out of, without either: a refusal is not an estimate. A stacking
 * credit's left is of what was available after its latest grant, which only
 * it carries, not of the monthly grant.
 */
export function creditFigures(account: APICreditAccount): CreditFigures {
  const of = account.availableText ?? account.monthlyCreditText
  const none: CreditFigures = {
    left: null,
    leftMark: "",
    of: "",
    leftAlone: false,
    used: null,
    usedMark: "",
    usedWord: "used",
    past: "",
  }
  const bound = account.lowerBound && account.state !== "out"
  const marks = { leftMark: bound ? ("≤" as const) : ("" as const), usedMark: bound ? ("≥" as const) : ("" as const) }
  switch (account.state) {
    case "misconfigured":
    case "cacheTooOld":
    case "pending":
      return none
    case "needsSettings":
      return {
        ...none,
        ...marks,
        left: account.hasEstimate ? account.leftText : null,
        leftAlone: account.hasEstimate && of === "",
        of: account.hasEstimate ? of : "",
        used: account.spentSinceEpoch !== null && account.spentText !== "" ? account.spentText : null,
        usedWord: "spent",
      }
  }
  if (!account.hasEstimate) return none
  if (zeroCredit(account)) {
    return { ...none, ...marks, left: account.leftText, of: account.monthlyCreditText, used: account.spentText, usedWord: "spent" }
  }
  return {
    ...none,
    ...marks,
    left: account.leftText,
    of,
    used: account.usedText,
    // Spend missing from before a stacking credit's grant lowers what was
    // available after it, so what was used of that is no bound.
    usedMark: account.availableText === undefined ? marks.usedMark : "",
    past: account.overage > 0 ? account.overageText : "",
  }
}

/** Each issue's tone when it is the one the server's sentence is about. */
const ISSUE_TONE: Record<string, CreditNote["tone"]> = {
  misconfigured: "warn",
  cacheTooOld: "warn",
  meterMissing: "quiet",
  orgNotCounted: "quiet",
  needsCredit: "warn",
  needsRefillDate: "warn",
  refused: "bad",
  refusedNearlySpent: "bad",
  stale: "warn",
  meterStartedLate: "warn",
  meterGap: "warn",
  meterDropped: "warn",
  meterFull: "warn",
  meterUnattributed: "warn",
  meterRejected: "warn",
  unpricedModel: "warn",
  zeroCredit: "quiet",
  overCredit: "warn",
  readingAboveCredit: "warn",
  readingOnRefillDay: "quiet",
  readingUnused: "quiet",
  claudeCodeRefused: "warn",
  noTraffic: "quiet",
  configMonthlyUsdInvalid: "warn",
  configRenewsInvalid: "warn",
  adminKeyIgnored: "quiet",
  // OpenAI's cost report: its last poll failed, or it is for another
  // organization. Neither makes a figure a bound.
  costsFailing: "warn",
  costsOtherOrganization: "warn",
  // A Google billing account: no key assigned, no reading to start from, or
  // requests refused because its Prepay balance is $0.
  needsCredentials: "warn",
  needsReading: "warn",
  prepayEmpty: "bad",
}

/** The issues a Console reading would settle, which earn the row an "Enter Console reading" link. */
const READING_SETTLES = ["meterStartedLate", "meterGap", "readingOnRefillDay", "claudeCodeRefused"]

/**
 * Whether a Console reading would settle what the row says: it is out, it is
 * counted but incomplete for want of one, or it lacks only a refill date,
 * which a reading stands in for, or only the reading a stacking credit
 * starts from. A row that lacks its monthly credit needs that first,
 * whatever else it says.
 */
export function wantsReading(account: Pick<APICreditAccount, "state" | "counted" | "dataIssues">): boolean {
  if (account.state === "out") return true
  if (account.state === "needsSettings") {
    return (has(account, "needsRefillDate") || has(account, "needsReading")) && !has(account, "needsCredit")
  }
  return account.counted && READING_SETTLES.some((issue) => has(account, issue))
}

/** A row that lacks nothing but the reading a stacking credit starts from. */
const needsOnlyReading = (account: Pick<APICreditAccount, "dataIssues">) =>
  has(account, "needsReading") && !has(account, "needsCredit") && !has(account, "needsRefillDate")

/**
 * Whether Quota Cache's page can edit this row: nothing but the card's own
 * reason keeps it from it. A row no page could edit — no organization, a
 * duplicate, past the sixteenth, a 0.1.13 entry — keeps its reason, and so
 * does every row while Quota Cache cannot use its saved settings.
 */
export function editsInQuotaCache(account: Pick<APICreditAccount, "settings">): boolean {
  return account.settings.notEditableReason === "quotaCache"
}

/**
 * The link a row's line ends with, or none: what the row lacks, for one that
 * needs a setting, or the keys of a Google billing account with none
 * assigned, else a Console reading, for one a reading would settle. Only for
 * a row Quota Cache's page can edit.
 */
function linkOf(account: APICreditAccount): CreditLink | undefined {
  if (!editsInQuotaCache(account)) return undefined
  if (account.state === "pending" && has(account, "needsCredentials")) return "keys"
  if (account.state === "needsSettings") return needsOnlyReading(account) ? "reading" : "settings"
  return wantsReading(account) ? "reading" : undefined
}

/**
 * The server's own sentence about the account, toned by the issue it is
 * about; null when it has none. An account Anthropic refused has the
 * refusal's time after its sentence, and so does a Google billing account
 * whose requests are refused for an empty Prepay balance.
 */
function issueNote(account: APICreditAccount): CreditNote | null {
  if (!account.issue) return null
  const first = account.dataIssues[0] ?? ""
  const note: CreditNote = { text: account.issue, tone: ISSUE_TONE[first] ?? "quiet" }
  if (account.state === "out") {
    const at = has(account, "refusedNearlySpent") ? account.refusals.claudeCodeLastAtEpoch : account.refusals.lastAtEpoch
    if (at !== null) note.at = at
  } else if (first === "prepayEmpty" && account.refusals.lastAtEpoch !== null) {
    note.at = account.refusals.lastAtEpoch
  }
  const link = linkOf(account)
  if (link) note.link = link
  return note
}

/**
 * A sentence two or more rows carry word for word, said once among the
 * pool's lines instead of under each of them.
 */
export interface SharedIssue {
  /** The line as each of its rows would have shown it, without its link. */
  note: CreditNote
  /** The issue the server wrote it for: the first of its rows' issues. */
  issue: string
  /** The accounts that carry it, in the card's order. */
  ids: string[]
  /** The link its line ends with: the first of them a row's line would have ended with, else null. */
  link: CreditLink | null
}

/**
 * The rows' sentences that more than one row carries, grouped by exact
 * string, in the order of the first row to carry each. A refusal's time is
 * part of what its row says, so two refusals group only at the same instant.
 * A sentence one row carries stays on that row, and so does one about an
 * organization Quota Cache has no figures for: it speaks of that
 * organization, and the card without Quota Cache's figures lists each one
 * with its own sentence.
 */
export function sharedIssues(accounts: APICreditAccount[]): SharedIssue[] {
  const groups = new Map<string, SharedIssue>()
  for (const account of accounts) {
    if (account.state === "cacheTooOld") continue
    const note = issueNote(account)
    if (note === null) continue
    const key = `${note.at ?? ""}|${note.text}`
    let group = groups.get(key)
    if (!group) {
      // The sentence alone: its link is the group's, from whichever row offers one.
      const said: CreditNote = { text: note.text, tone: note.tone }
      if (note.at !== undefined) said.at = note.at
      group = { note: said, issue: account.dataIssues[0] ?? "", ids: [], link: null }
      groups.set(key, group)
    }
    group.ids.push(account.id)
    group.link ??= note.link ?? null
  }
  return [...groups.values()].filter((group) => group.ids.length >= 2)
}

/**
 * Who a shared sentence is about, ahead of it: every account on the card,
 * every one the pool counts when some are left out, else their names —
 * "alpha and bravo", "alpha, bravo and charlie".
 */
export function sharedWho(ids: string[], accounts: Pick<APICreditAccount, "id" | "label" | "counted">[]): string {
  const every = (count: number, what: string) => (count === 2 ? `Both ${what}` : `All ${count} ${what}`)
  const carries = new Set(ids)
  if (accounts.length === carries.size && accounts.every((account) => carries.has(account.id))) return every(carries.size, "accounts")
  const counted = accounts.filter((account) => account.counted)
  if (counted.length === carries.size && counted.every((account) => carries.has(account.id))) {
    return every(carries.size, "counted accounts")
  }
  return listNames(accounts.filter((account) => carries.has(account.id)).map(creditName))
}

/**
 * The conditions a row's chip need not repeat: those every counted account
 * carries — or every account, when none is counted — and whose every
 * carrier's sentence the pool says once. The ≤ and ≥ beside each figure,
 * the aged ink, or the words in the bar's place already mark the row; the
 * pool's line says why. A condition only some rows carry keeps its chips, so
 * the reader can see which.
 */
export function conditionsSaidOnce(
  accounts: APICreditAccount[],
  meter: Pick<APICreditMeter, "updatedAtEpoch"> | null,
  shared: SharedIssue[],
): Set<string> {
  const said = new Set(shared.flatMap((group) => group.ids))
  const carriers = new Map<string, string[]>()
  for (const account of accounts) {
    const mark = creditCondition(account, meter)
    if (mark === null) continue
    const key = conditionKey(mark)
    carriers.set(key, [...(carriers.get(key) ?? []), account.id])
  }
  const counted = accounts.filter((account) => account.counted).map((account) => account.id)
  const scope = counted.length > 0 ? counted : accounts.map((account) => account.id)
  const keys = new Set<string>()
  for (const [key, ids] of carriers) {
    const sameRows = ids.length === scope.length && scope.every((id) => ids.includes(id))
    if (ids.length >= 2 && sameRows && ids.every((id) => said.has(id))) keys.add(key)
  }
  return keys
}

/**
 * The lines a row earns under itself: the server's own sentence about the
 * account, toned by the issue it is about, unless the pool says it once for
 * several rows (`shared`); then the cache-write note when the 1-hour rate
 * would add a cent or more.
 */
export function creditNotes(account: APICreditAccount, shared: SharedIssue[] = []): CreditNote[] {
  const notes: CreditNote[] = []
  const note = issueNote(account)
  if (note !== null && !shared.some((group) => group.ids.includes(account.id))) notes.push(note)
  if (account.cacheWriteExtraText) {
    notes.push({
      text: `Cache writes are priced at the 5-minute rate; at the 1-hour rate this would be ${account.cacheWriteExtraText} more.`,
      tone: "quiet",
    })
  }
  return notes
}

/**
 * The part of an account's spend that is OpenAI's own figure rather than the
 * meter's: the days its cost report covers, from `fromEpoch` to the last of
 * them, `lastDayEpoch` (00:00 UTC), what the report says was spent on them,
 * and what the meter priced the same days at.
 */
export interface CostReportPart {
  fromEpoch: number
  lastDayEpoch: number
  spentText: string
  meteredText: string
}

/** The account's cost-report part, or null when the report covers none of its window. */
export function costReportPart(account: Pick<APICreditAccount, "costReport">): CostReportPart | null {
  const report = account.costReport
  if (!report || report.throughEpoch <= report.fromEpoch) return null
  return {
    fromEpoch: report.fromEpoch,
    lastDayEpoch: report.throughEpoch - DAY,
    spentText: report.spentText,
    meteredText: report.meteredText,
  }
}

/**
 * The last day OpenAI's cost report gives the card's spend for, at 00:00 UTC:
 * the latest among the accounts it covers, which all share one report. Null
 * when it covers none, as on every card but the OpenAI one.
 */
export function costReportThrough(accounts: Pick<APICreditAccount, "costReport">[]): number | null {
  const days = accounts.map(costReportPart).flatMap((part) => (part ? [part.lastDayEpoch] : []))
  return days.length > 0 ? Math.max(...days) : null
}

/**
 * The accounts OpenAI's cost report covers, by name, when the card has others
 * too, whose spend is all metered; "" when it covers every one, or none.
 */
function reportedOnly(accounts: Pick<APICreditAccount, "id" | "label" | "costReport">[]): string {
  const covered = accounts.filter((account) => costReportPart(account) !== null)
  return covered.length < accounts.length ? listNames(covered.map(creditName)) : ""
}

/**
 * Where the card's spend comes from, as its head and its big figure's hover
 * say it: estimated from CPA traffic, or, where OpenAI's cost report covers
 * it, OpenAI's figure through its last settled day and the rest metered: the
 * days since, any before a day the report lacks, and the accounts it does not
 * cover, so it names those it does when the card has others. `day` prints a
 * UTC calendar day.
 */
export function spendSource(
  accounts: Pick<APICreditAccount, "id" | "label" | "costReport">[],
  day: (epoch: number) => string,
): string {
  const through = costReportThrough(accounts)
  if (through === null) return "Estimated from CPA traffic"
  const only = reportedOnly(accounts)
  return `From OpenAI's cost report${only && ` for ${only}`} through ${day(through)}, the rest metered`
}

/**
 * The foot's clause on the spend: what it is estimated at, `pricedOn` being
 * the day the price table was read, and where OpenAI's cost report covers
 * it, that the days it covers, through its last settled one, are OpenAI's
 * figure, for the accounts it covers when the card has others.
 */
export function spendFoot(
  accounts: Pick<APICreditAccount, "id" | "label" | "costReport">[],
  copy: Pick<CreditCopy, "prices">,
  pricedOn: string,
  day: (epoch: number) => string,
): string {
  const through = costReportThrough(accounts)
  const estimated = `estimated from CPA traffic at ${copy.prices} of ${pricedOn}`
  if (through === null) return `spend is ${estimated}`
  const only = reportedOnly(accounts)
  return `spend${only && ` for ${only}`} on the days OpenAI's cost report covers, through ${day(through)}, is its figure, and all other spend is ${estimated}`
}

/**
 * The foot's sentence on what the estimate leaves out or counts as billed.
 * OpenAI's cost report has what the meter leaves out, so where it covers some
 * of the spend the sentence is said of the metered part.
 */
export function notCountedText(accounts: Pick<APICreditAccount, "costReport">[], copy: Pick<CreditCopy, "notCounted">): string {
  const text = copy.notCounted
  return text && costReportThrough(accounts) !== null ? `In the metered part, ${text.charAt(0).toLowerCase()}${text.slice(1)}` : text
}

/**
 * Where the estimate starts from, for the bar's hover: a Console reading, or
 * the monthly credit. A stacking credit's reading is rolled forward through
 * each grant since (`grants`), and the spend since either may count OpenAI's
 * cost report for the days it covers (`costReport`). Each is there only when
 * it applies:
 * `grants` once a grant has been added since the reading, which takes a
 * monthly credit above $0 and a grant date, and a latest grant after it.
 */
export type CreditBasis =
  | { kind: "reading"; remainingText: string; atEpoch: number; spentSinceText: string; grants?: true; costReport?: CostReportPart }
  | { kind: "credit"; monthlyCreditText: string; spentText: string; costReport?: CostReportPart }

/**
 * Whether a stacking credit's estimate has a grant added since its reading:
 * Quota Cache adds one at each grant instant after the reading, given a
 * monthly credit above $0 and a grant date, and the latest of them is the
 * start of the account's cycle. Only a stacking credit carries what was
 * available.
 */
function grantedSince(account: Pick<APICreditAccount, "available" | "monthlyCredit" | "cycleStartEpoch" | "reading">): boolean {
  return (
    account.available !== undefined &&
    account.monthlyCredit > 0 &&
    account.cycleStartEpoch !== null &&
    account.reading !== null &&
    account.cycleStartEpoch > account.reading.atEpoch
  )
}

export function creditBasis(account: APICreditAccount): CreditBasis | null {
  const costReport = costReportPart(account)
  const reported = costReport ? { costReport } : {}
  if (account.basis === "reading" && account.reading) {
    return {
      kind: "reading",
      remainingText: account.reading.remainingText,
      atEpoch: account.reading.atEpoch,
      spentSinceText: account.reading.spentSinceText,
      ...(grantedSince(account) ? { grants: true as const } : {}),
      ...reported,
    }
  }
  if (account.basis === "credit" && account.monthlyCreditText) {
    return { kind: "credit", monthlyCreditText: account.monthlyCreditText, spentText: account.spentText, ...reported }
  }
  return null
}

/**
 * The bar's hover, in `copy`'s words: what the estimate starts from, less
 * what was spent since, and, where OpenAI's cost report covers part of it,
 * how much of that is OpenAI's figure and what the meter made of the same
 * days. A stacking credit's grants are not put as a sum: spend past what was
 * held when a grant came was billed, not taken from it, and at most 12 grants
 * are held, so what is left is not the reading and the grants less the spend.
 * `at` prints the reading's instant; `day` a UTC calendar day.
 */
export function basisText(
  account: APICreditAccount,
  copy: Pick<CreditCopy, "readingNoun">,
  at: (epoch: number) => string,
  day: (epoch: number) => string,
): string | undefined {
  const basis = creditBasis(account)
  if (!basis) return undefined
  const report = basis.costReport
  const reported = report
    ? `: ${report.spentText} of it from OpenAI's cost report through ${day(report.lastDayEpoch)}, which the meter priced at ${report.meteredText}, and metered since`
    : ""
  if (basis.kind === "reading") {
    const from = `From your ${copy.readingNoun} of ${basis.remainingText} on ${at(basis.atEpoch)}`
    return basis.grants
      ? `${from}, rolled forward: ≈ ${basis.spentSinceText} spent since, and each grant added when it arrives, at most 12 held`
      : `${from}, less ≈ ${basis.spentSinceText} since${reported}`
  }
  return report
    ? `Monthly credit ${basis.monthlyCreditText} less ≈ ${basis.spentText} this cycle${reported}`
    : `Monthly credit ${basis.monthlyCreditText} less ≈ ${basis.spentText} metered this cycle`
}

/**
 * Which of a row's values were entered on Quota Cache's page: for each, the
 * configured value the summary carries beside it — "" when there is none
 * usable, which is always so from Quota Cache 0.2.0 — or null for a value that
 * was not entered there.
 */
export function setHere(
  account: Pick<APICreditAccount, "monthlyCreditSource" | "renewsSource" | "settings">,
): { credit: string | null; refill: string | null } {
  const { settings } = account
  return {
    credit:
      account.monthlyCreditSource === "dashboard" ? (settings.configMonthlyUsdInvalid ? "" : settings.configMonthlyUsd) : null,
    refill: account.renewsSource === "dashboard" ? (settings.configRenewsInvalid ? "" : settings.configRenews) : null,
  }
}

/**
 * The hover on each value entered on Quota Cache's page, naming a configured
 * value beside it when the summary carries one; null for a value that was not
 * entered there. `day` prints a UTC calendar day, as the refill dates beside
 * it are printed.
 */
export function setHereTitles(
  account: Pick<APICreditAccount, "monthlyCreditSource" | "renewsSource" | "settings">,
  day: (epoch: number) => string,
): { credit: string | null; refill: string | null } {
  const config = setHere(account)
  const title = (value: string | null, shown: (value: string) => string) =>
    value === null ? null : value ? `Entered in Quota Cache. Its config says ${shown(value)}.` : "Entered in Quota Cache."
  return {
    credit: title(config.credit, moneyText),
    refill: title(config.refill, (value) => day(dateEpoch(value))),
  }
}

/**
 * The hover on the mark after a row's credit figure, or null for no mark:
 * the monthly credit's, when that figure is the monthly credit. On a stacking
 * credit the figure is what was available after the latest grant, which
 * Quota Cache works out from the reading and the grants rather than anyone
 * entering it, so it carries no mark; the grant date beside it still does.
 */
export function creditFigureTitle(
  account: Pick<APICreditAccount, "monthlyCreditSource" | "renewsSource" | "settings" | "availableText">,
  day: (epoch: number) => string,
): string | null {
  return account.availableText === undefined ? setHereTitles(account, day).credit : null
}

/** What a mark beside a value entered on Quota Cache's page is called, and what the foot's legend says. */
export const ENTERED_HERE = "entered in Quota Cache"

/** A valid amount as the page prints money: `1200.5` is `$1,200.50`. String work only; no float touches it. */
export function moneyText(value: string): string {
  const [whole = "0", cents = ""] = value.split(".")
  return `$${whole.replace(/^0+(?=\d)/, "").replace(/\B(?=(\d{3})+(?!\d))/g, ",")}.${cents.padEnd(2, "0")}`
}

/** 00:00 UTC of a YYYY-MM-DD date, in epoch seconds. */
export function dateEpoch(value: string): number {
  const [year, month, day] = value.split("-").map(Number)
  return Date.UTC(year!, month! - 1, day!) / 1000
}

/**
 * Why an uncounted account is left out of the pool, as the pool's line says
 * it, naming the date it lacks in `words` and the reading in `copy`'s.
 */
function leftOutReason(
  account: Pick<APICreditAccount, "state" | "dataIssues" | "settings">,
  words: Pick<GrantWords, "date">,
  copy: Pick<CreditCopy, "readingNoun">,
): string {
  switch (account.state) {
    case "needsSettings": {
      const credit = has(account, "needsCredit")
      const refill = has(account, "needsRefillDate")
      if (credit && refill) return `set its monthly credit and ${words.date}`
      if (refill) return `set its ${words.date}`
      if (!credit && has(account, "needsReading")) {
        return account.settings.readingUnusedReason === "credentialsChanged"
          ? `its keys changed after its ${copy.readingNoun}, so enter a new one`
          : `enter its ${copy.readingNoun}`
      }
      return "set its monthly credit"
    }
    case "pending":
      return has(account, "needsCredentials") ? "no key is assigned to it" : "it is not counted yet"
    case "misconfigured":
      return "its configuration needs fixing"
    case "cacheTooOld":
      return "Quota Cache has no figures for it"
    default:
      return "it is not counted"
  }
}

/** Names as a sentence lists them: "a", "a and b", "a, b and c". */
function listNames(names: string[]): string {
  return names.length <= 1 ? (names[0] ?? "") : `${names.slice(0, -1).join(", ")} and ${names.at(-1)}`
}

/** A Console organization id as a line names it: its first 4 and last 4 hex digits, "0000…000f". */
export function shortOrganization(id: string): string {
  const hex = id.replace(/-/g, "")
  return hex.length > 8 ? `${hex.slice(0, 4)}…${hex.slice(-4)}` : hex
}

/**
 * The words a credit card uses that depend on whose credit it is. Everything
 * else on the card is the server's own text, or says nothing of the provider.
 */
export interface CreditCopy {
  /** The card's heading, which is also its accessible name. */
  heading: string
  /** What the reading entered on Quota Cache's page is called, in the bar's hover: "From your Console reading of …". */
  readingNoun: string
  /** What a line's link asking for one says. */
  readingLink: string
  /** What an organization the meter saw is called on the pool's lines. */
  organizationNoun: string
  /** That organization's id as a line names it. */
  shortOrganization(id: string): string
  /** The foot's first clause: where the card's values are set. */
  foot: string
  /** Whose list prices the foot says the spend is estimated at. */
  prices: string
  /** A sentence after the foot's first line on what the estimate leaves out or counts as billed, or "" for none. */
  notCounted: string
  /**
   * What the pool's line says after naming something CPA sent traffic from
   * that nothing in Quota Cache counts: which list does not name it, and what
   * to do. The organizations' sentence when absent.
   */
  unlinked?: string
  /**
   * What the pool's line after the first few of those calls the rest, in the
   * singular: "and 2 more keys". "organization" when absent.
   */
  unlinkedNoun?: string
}

/** The pool's line about an organization nothing in Quota Cache names, after it is named. */
const UNLINKED_ORGANIZATION = "which no organization in Quota Cache names. If it is yours, add it on Quota Cache's page."

/** The Claude API credit's words, which the card has always used. */
export const CLAUDE_COPY: CreditCopy = {
  heading: "Monthly API Credit",
  readingNoun: "Console reading",
  readingLink: "Enter Console reading in Quota Cache",
  organizationNoun: "Console organization",
  shortOrganization,
  foot: "Credits, refill dates and Console readings are set in Quota Cache",
  prices: "Anthropic's list prices",
  notCounted: "",
}

/**
 * The OpenAI API credit's words. Its organization is the slug OpenAI's
 * responses name it by, mixed-case letters and digits rather than hex, so a
 * long one keeps its first 9 characters, which hold a personal
 * organization's "user-" and four more, and its last 4: "user-AbCd…UvWx".
 */
export const OPENAI_COPY: CreditCopy = {
  heading: "Monthly OpenAI API Credit",
  readingNoun: "API Platform reading",
  readingLink: "Enter API Platform reading in Quota Cache",
  organizationNoun: "OpenAI organization",
  shortOrganization: (id) => (id.length > 16 ? `${id.slice(0, 9)}…${id.slice(-4)}` : id),
  foot: "Credits, refill dates and API Platform readings are set in Quota Cache",
  prices: "OpenAI's list prices",
  notCounted:
    "Built-in tool calls, storage and the 10% regional-processing uplift are not counted; complimentary data-sharing tokens are counted as if billed.",
}

/**
 * The Google Cloud credit's words. What Quota Cache counts is a Cloud Billing
 * account's keys, as its page calls the credentials it assigns, named by
 * CPA's auth index, 16 hex digits, so one the meter saw that no billing
 * account lists is named as an organization id is, by its first and last
 * four: "Google key c0ff…00ff". The reading is what AI Studio's Billing page
 * says is left of the credit.
 */
export const GOOGLE_COPY: CreditCopy = {
  heading: "Google Cloud Credit",
  readingNoun: "AI Studio reading",
  readingLink: "Enter AI Studio reading in Quota Cache",
  organizationNoun: "Google key",
  shortOrganization,
  foot: "Credits, grant dates and AI Studio readings are set in Quota Cache",
  prices: "the Gemini API's list prices",
  notCounted:
    "Grounding, context-cache storage and anything else the billing account pays for outside CPA are not counted; Vertex AI is counted but not priced.",
  unlinked: "which no billing account in Quota Cache lists. If it is yours, assign it on Quota Cache's page.",
  unlinkedNoun: "key",
}

/**
 * The words that depend on how the credit is granted: a refill each cycle
 * that restores what was used, or, on a stacking credit, a grant each month
 * added to what is left, so that there is no monthly credit to be used of,
 * nor a cycle, only what was available after the latest grant.
 */
export interface GrantWords {
  stacking: boolean
  /** What a credit's next date is called where a value is asked for: "set the refill date". */
  date: string
  /** The bar's hover on the share the next refill or grant adds. */
  gainTitle: string
  /** The rows' column heads: left, used and the next date. */
  heads: { left: string; used: string; next: string }
  /** A row's next date, before it in the narrow layout ("refills Oct 28") and in its hover on the first day. */
  next: string
  nextTitle: string
  /** A row on the first day of its cycle. */
  today: string
  /** What the pool's used is of, after the amount: "this cycle", "available". */
  usedOf: string
  /** What the pool's overage is past: "credit", "available". */
  overOf: string
}

/** A refilled credit's words, which the card has always used: Claude's and OpenAI's. */
export const REFILL_WORDS: GrantWords = {
  stacking: false,
  date: "refill date",
  gainTitle: "back at the next refill",
  heads: { left: "Left of monthly credit (est.)", used: "Used this cycle (est.)", next: "Credit refills" },
  next: "refills",
  nextTitle: "Next refill",
  today: "refilled today",
  usedOf: "this cycle",
  overOf: "credit",
}

/** A stacking credit's words: the Google Cloud credit's. */
export const STACKING_WORDS: GrantWords = {
  stacking: true,
  date: "grant date",
  gainTitle: "added at the next grant",
  heads: { left: "Left of available (est.)", used: "Used (est.)", next: "Next grant" },
  next: "next grant",
  nextTitle: "Next grant",
  today: "granted today",
  usedOf: "available",
  overOf: "available",
}

/** The card's words for how its credit is granted, from the document's grant model. */
export function grantWords(credits: Pick<APICredits, "grantModel">): GrantWords {
  return credits.grantModel === "stacking" ? STACKING_WORDS : REFILL_WORDS
}

/**
 * What the pool's left is of: the monthly credits summed, or on a stacking
 * credit what was available after each account's latest grant.
 */
export function poolOf(pool: Pick<APICredits["pool"], "monthlyCreditText" | "availableText">, words: Pick<GrantWords, "stacking">): string {
  return words.stacking ? (pool.availableText ?? "") : pool.monthlyCreditText
}

/**
 * Where an account's estimate counts from: its Console reading, the start of
 * its cycle, else whatever its spend counts from; null when nothing.
 */
export function creditAnchor(
  account: Pick<APICreditAccount, "basis" | "reading" | "cycleStartEpoch" | "spentSinceEpoch">,
): number | null {
  if (account.basis === "reading" && account.reading) return account.reading.atEpoch
  if (account.basis === "credit" && account.cycleStartEpoch !== null) return account.cycleStartEpoch
  return account.spentSinceEpoch
}

/** Whether the meter has been stopped long enough to count as a gap: 5 minutes or more. */
export function meterStopped(meter: Pick<APICreditMeter, "stoppedAtEpoch"> | null, now: number): boolean {
  return meter !== null && meter.stoppedAtEpoch !== null && now - meter.stoppedAtEpoch >= BRIEF_GAP_SECONDS
}

/** The card's source line, after "Estimated from CPA traffic". */
export type MeterLine =
  | { kind: "none" }
  | { kind: "updated"; since: number }
  | { kind: "stale"; since: number }
  | { kind: "stopped"; since: number }

/**
 * How current the meter is: stopped for 5 minutes or more, else not saved for
 * longer than the server allows, else when it last saved. A stop shorter than
 * that is a restart or an update, and says nothing yet.
 */
export function meterLine(meter: APICreditMeter | null, now: number): MeterLine {
  if (meter === null) return { kind: "none" }
  if (meterStopped(meter, now)) return { kind: "stopped", since: meter.stoppedAtEpoch! }
  if (meter.stale) return { kind: "stale", since: meter.updatedAtEpoch }
  return { kind: "updated", since: meter.updatedAtEpoch }
}

/** The most organizations the pool names on lines of their own; the rest are counted. */
const UNLINKED_LINES = 3

/**
 * The lines under the pool's figure when it is not the whole story, in this
 * order: which accounts it leaves out and why; each sentence several rows
 * share (`shared`), once, after whom it is about; each organization CPA sent
 * traffic from that no counted item names, in `copy`'s words; a stretch the
 * meter was not counting; and records it dropped, could not match, or could
 * not read. The last two only where they can have touched a counted
 * account's figures, as Quota Cache judges each account: after its anchor,
 * and not inside the days OpenAI's cost report gives its spend for
 * (meteredGap, meteredAt); and not when a shared sentence already says so.
 * Empty when there is nothing to add.
 */
export function poolNotes(
  credits: Pick<APICredits, "pool" | "accounts" | "unlinked" | "meter" | "grantModel">,
  now: number,
  shared: SharedIssue[] = sharedIssues(credits.accounts),
  copy: CreditCopy = CLAUDE_COPY,
): CreditNote[] {
  const notes: CreditNote[] = []
  const { pool, accounts, unlinked, meter } = credits

  const out = accounts.filter((account) => !account.counted)
  if (out.length > 0) {
    const clauses = [`counts ${pool.countedCount} of ${pool.accountCount} accounts`]
    if (out.length === 1) clauses.push(`${creditName(out[0]!)} is left out: ${leftOutReason(out[0]!, grantWords(credits), copy)}`)
    else if (out.length <= 3) clauses.push(`${listNames(out.map(creditName))} are left out`)
    else clauses.push(`${out.length} are left out`)
    notes.push({ text: clauses.join(" · "), tone: "warn" })
  }

  for (const group of shared) {
    const note: CreditNote = { text: `${sharedWho(group.ids, accounts)}: ${group.note.text}`, tone: group.note.tone }
    if (group.note.at !== undefined) note.at = group.note.at
    // One link for them all, as each row's was.
    if (group.link !== null) note.link = group.link
    notes.push(note)
  }
  const sharedSays = (issue: string) => shared.some((group) => group.issue === issue)

  for (const org of unlinked.slice(0, UNLINKED_LINES)) {
    const sent = `CPA sent traffic from ${copy.organizationNoun} ${copy.shortOrganization(org.organizationId)} (${org.requests} ${
      org.requests === 1 ? "request" : "requests"
    }, last {age} ago)`
    notes.push({
      // Over the limit only on the Claude credit: an OpenAI organization or a
      // Google billing account is always one added on Quota Cache's page, so
      // it is never in an item.
      text:
        org.reason === "overLimit"
          ? `${sent}, which is in an item past the first 16 in claude-api-credits, so it is not counted.`
          : `${sent}, ${copy.unlinked ?? UNLINKED_ORGANIZATION}`,
      tone: "warn",
      since: org.lastSeenEpoch,
    })
  }
  if (unlinked.length > UNLINKED_LINES) {
    const more = unlinked.length - UNLINKED_LINES
    const noun = copy.unlinkedNoun ?? "organization"
    notes.push({ text: `and ${more} more ${more === 1 ? noun : `${noun}s`}`, tone: "warn" })
  }

  const windows = accounts
    .filter((account) => account.counted)
    .flatMap((account): MeteredWindow[] => {
      const anchor = creditAnchor(account)
      return anchor === null ? [] : [{ anchor, report: account.costReport ?? null }]
    })
  if (meter !== null && windows.length > 0) {
    const after = (epoch: number | null) => epoch !== null && windows.some((counted) => meteredAt(counted, epoch))
    const gap = meter.gaps.some(
      (gap) => gap.toEpoch - gap.fromEpoch >= BRIEF_GAP_SECONDS && windows.some((counted) => meteredGap(counted, gap)),
    )
    if ((gap || meterStopped(meter, now)) && !sharedSays("meterGap")) {
      notes.push({ text: "Quota Cache was not counting for part of this period, so some spend may be missing.", tone: "warn" })
    }
    const lost: [string, string] | null = after(meter.lastDroppedEpoch)
      ? ["meterDropped", "Quota Cache dropped usage records it could not keep up with, so some spend is missing."]
      : after(meter.lastUnattributedEpoch)
        ? ["meterUnattributed", "Some failed requests could not be matched to an organization, so some spend may be missing."]
        : after(meter.lastRejectedEpoch)
          ? ["meterRejected", "Quota Cache could not read some usage records from CPA, so some spend may be missing."]
          : null
    if (lost && !sharedSays(lost[0])) notes.push({ text: lost[1], tone: "warn" })
  }
  return notes
}

/**
 * A counted account's window, as the pool's lines judge what touched it: from
 * its anchor, less the days OpenAI's cost report gives its spend for,
 * [fromEpoch, throughEpoch), where the meter's own count is not used.
 */
interface MeteredWindow {
  anchor: number
  report: Pick<APICreditAccountCostReport, "fromEpoch" | "throughEpoch"> | null
}

/**
 * Whether a stretch the meter was not counting touched the window's metered
 * part, as Quota Cache's meterGapAfter judges it: it ends after the anchor,
 * and the report covers none of the window, or the stretch starts before the
 * report's days with the meter counting some of the window before them, or
 * it runs past their end.
 */
function meteredGap(counted: MeteredWindow, gap: Pick<APICreditGap, "fromEpoch" | "toEpoch">): boolean {
  const { anchor, report } = counted
  if (gap.toEpoch <= anchor) return false
  return report === null || (anchor < report.fromEpoch && gap.fromEpoch < report.fromEpoch) || gap.toEpoch > report.throughEpoch
}

/**
 * Whether an event the meter keeps only the latest instant of may have cost
 * the window spend the meter missed, as Quota Cache's meteredAt judges it:
 * it is after the anchor, and the report covers none of the window, or the
 * meter counts some of the window before the report's days, where an earlier
 * one could hide behind it, or the event is on or after their end.
 */
function meteredAt(counted: MeteredWindow, epoch: number): boolean {
  const { anchor, report } = counted
  return epoch > anchor && (report === null || anchor < report.fromEpoch || epoch >= report.throughEpoch)
}

/** Whether any figure on the card was entered on Quota Cache's page: the foot then explains the dot. */
export function anySetHere(accounts: APICreditAccount[]): boolean {
  return accounts.some((account) => account.monthlyCreditSource === "dashboard" || account.renewsSource === "dashboard")
}

/**
 * When an account's credit next refills, in the vocabulary the card prints:
 * "refilled today" while the cycle that began at 00:00 UTC today is still its
 * first day, else the calendar days to go, else — inside the last day — the
 * span itself, which the card ticks. Days because the refill is a date the
 * reader set; a refill inside the day is an hour that matters.
 *
 * Calendar days, counted between UTC dates, so the count agrees with the
 * date printed beside it: on Oct 9 a refill on Oct 28 is "in 19d", however
 * far into the 9th it is. Elapsed time rounded down would say 18 for most of
 * the day.
 */
export type RefillWhen =
  | { kind: "none" }
  | { kind: "refilledToday" }
  | { kind: "due" }
  | { kind: "within"; seconds: number }
  | { kind: "days"; days: number }

const DAY = 86400

export function refillWhen(renewsAtEpoch: number | null, cycleStartEpoch: number | null, now: number): RefillWhen {
  if (cycleStartEpoch !== null && now >= cycleStartEpoch && now - cycleStartEpoch < DAY) return { kind: "refilledToday" }
  if (renewsAtEpoch === null) return { kind: "none" }
  const remaining = renewsAtEpoch - now
  if (remaining <= 0) return { kind: "due" }
  if (remaining < DAY) return { kind: "within", seconds: remaining }
  return { kind: "days", days: Math.floor(renewsAtEpoch / DAY) - Math.floor(now / DAY) }
}

/**
 * Why Quota Cache's page cannot edit a row, for a reason no page could lift;
 * null for any other, which is the card's (editingOffText).
 */
export function notEditableText(reason: string): string | null {
  switch (reason) {
    case "noOrganization":
      return "Add this organization's organization-id in Quota Cache's config to edit it."
    case "duplicateOrganization":
      return "Another item in Quota Cache's config has the same organization-id; edit that one."
    case "overLimit":
      return "Only the first 16 items in claude-api-credits can be edited."
    case "cacheTooOld":
      return "Update Quota Cache to edit this organization."
    default:
      return null
  }
}

/**
 * Why nothing on the card is edited here, in words; null while it is, which
 * only a plugin older than 0.8.0 says. `quotaCache` is the ordinary case;
 * `settingsUnreadable` says Quota Cache cannot read its saved settings.
 */
export function editingOffText(editing: Pick<APICredits["editing"], "available" | "reason">): string | null {
  if (editing.available) return null
  switch (editing.reason) {
    case "settingsUnreadable":
      return "Quota Cache cannot read its saved settings, so the values entered there do not apply. See Quota Cache's page."
    default:
      return "Change these on Quota Cache's page in CPA's management console."
  }
}

/**
 * Whether the card has more to say about editing than where it happens: Quota
 * Cache cannot read its saved settings, so the values entered there do not
 * apply. The foot then says why under its own line.
 */
export function editingTrouble(editing: Pick<APICredits["editing"], "available" | "reason">): string | null {
  return editing.available || editing.reason === "quotaCache" ? null : editingOffText(editing)
}
