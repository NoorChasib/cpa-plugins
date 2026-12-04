// Each banked Codex reset's own deadline, as the card lists them.
//
// A Codex account's resets lapse one by one, each thirty days after it was
// granted, so a row that dates only the soonest says nothing about the rest:
// two resets read the same whether the second lapses tomorrow or in a month.
// From Quota Glance 0.14.0 the document dates each one (`expiries`), and the
// row opens onto a line per reset, as Claude's card already gives each kind a
// row with its own deadline.
//
// The plugin has already sorted the list and trimmed it to the count. It
// keeps a date that has passed since Quota Cache's poll, because the count
// from that poll still includes the reset, and the line for it reads
// "expired" rather than counting it as undated. It is read again here all the
// same, as kindsOf reads `kinds`: an older plugin sends no list at all, and a
// page that took a malformed one on trust could print a deadline nobody
// reported.
//
// Only type imports, so node loads it directly in test/.

import type { ResetCredits } from "./types"

/** An account's banked resets as its list shows them. */
export interface ExpiryList {
  /** Each dated reset's deadline in Unix seconds, soonest first, never more than the count. */
  dated: number[]
  /**
   * How many of the count no date was reported for: the count less `dated`,
   * never negative. Said on a line of its own, never left out, because an
   * undated reset is one nobody can say is safe.
   */
  undated: number
}

/**
 * An account's resets, each dated one by its own deadline.
 *
 * Defensive on every count. A missing `expiries` — a plugin older than 0.14.0
 * — is no dates, and so is anything that is not a list. An entry that is not
 * an object with a finite, positive `expiresAtEpoch` is dropped: zero is "no
 * such instant" throughout the document. The rest are sorted soonest first
 * and trimmed to `availableCount`, keeping the soonest, so the list can never
 * show more resets than the row counts. A count that is not a positive number
 * is none.
 */
export function expiryList(credits: ResetCredits | null | undefined): ExpiryList {
  const count = countOf(credits?.availableCount)
  const raw: unknown = credits?.expiries
  const dated: number[] = []
  if (Array.isArray(raw)) {
    for (const item of raw as unknown[]) {
      if (item === null || typeof item !== "object") continue
      const at = (item as { expiresAtEpoch?: unknown }).expiresAtEpoch
      if (typeof at === "number" && Number.isFinite(at) && at > 0) dated.push(at)
    }
  }
  const kept = dated.sort((a, b) => a - b).slice(0, count)
  return { dated: kept, undated: count - kept.length }
}

function countOf(value: unknown): number {
  return typeof value === "number" && Number.isFinite(value) && value > 0 ? Math.floor(value) : 0
}

/**
 * Whether the row opens onto its list: only where the list says more than the
 * row does — two resets or more, at least one of them dated. One reset's
 * deadline is the row's own, and a list of nothing but "no expiry reported"
 * would repeat the row.
 */
export function listsEach(list: ExpiryList): boolean {
  return list.dated.length >= 1 && list.dated.length + list.undated >= 2
}

/**
 * The deadline a plain Codex row heads with, in Unix seconds, or null.
 *
 * With no dates in the list — a plugin older than 0.14.0, a Quota Cache older
 * than 0.9.0, an inventory not read — it is the plugin's own soonest
 * (`expiresAtEpoch`), as it always was. With dates, it is read off the list
 * by the page's own clock, as the list's lines and its "used next" mark are:
 * the first still ahead of `now`. The plugin's soonest is that same line as of
 * the build, but the page ticks on for up to a minute before the next
 * document, and a row heading "expired" above a list still offering a later
 * reset would contradict it.
 *
 * Once every dated one has passed, the row is headed by the last of them and
 * says "expired" as they do — when they are the whole count. With an undated
 * remainder it is null, "no expiry reported": those are the resets still to
 * spend, and nobody dated them.
 */
export function headlineOf(list: ExpiryList, soonest: number | null, now: number): number | null {
  if (list.dated.length === 0) return soonest
  const next = spentNext(list.dated, now)
  if (next >= 0) return list.dated[next]!
  return list.undated > 0 ? null : list.dated[list.dated.length - 1]!
}

/**
 * The line a press spends, by its index in `dated`: the first whose deadline
 * is still ahead of `now`, or -1 when none is. The plugin consumes the credit
 * closest to lapsing among those Codex lists as available at the press, read
 * afresh rather than from the document, and a dated credit before an undated
 * one. A credit stops being available once it lapses, so the line marked is
 * the first not yet lapsed — on the provider's word, which the plugin does not
 * check against the clock itself.
 */
export function spentNext(dated: readonly number[], now: number): number {
  return dated.findIndex((at) => at > now)
}
