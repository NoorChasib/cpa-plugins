/** The big number's ink, from the level the server computed. */
export const LEVEL_CLASS: Record<string, string> = {
  ok: "is-ok",
  low: "is-low",
  critical: "is-crit",
}

/**
 * The level in words, beside the number its colour already marks.
 *
 * Colour alone cannot be the signal: a reader who cannot tell amber from green
 * would otherwise see "32% left" and "62% left" judged identically. Nothing is
 * printed at `ok`, which is the ordinary state and would only add a word to
 * every card.
 */
export const LEVEL_WORD: Record<string, string> = {
  low: "low",
  critical: "critical",
}

/** The row's figure ink, from the level the server computed for this entry. */
export const LEVEL_INK: Record<string, string> = {
  low: "text-warn",
  critical: "text-crit",
}
