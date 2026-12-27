import type { Counters } from "../lib/types"

const plural = (n: number, one: string) => `${n} ${n === 1 ? one : `${one}s`}`

/**
 * The pool in one line, and what the hatched stretch of a bar means.
 *
 * The counters report all credentials, successful observations and failed
 * polls. The gap counts credentials with no observation. Routing status alone
 * cannot tell us which credentials are in that gap.
 */
export function Footer({ counters }: { counters: Counters }) {
  const parts = [plural(counters.credentials, "credential"), `${counters.observedOK} observed`]
  if (counters.observeError > 0) parts.push(`${counters.observeError} failing`)

  return (
    <footer className="qg-foot">
      <span>{parts.join(" · ")}</span>
      {/* What the hatching on every bar means, said once for the page rather
        * than on each card. */}
      <span className="qg-legend">
        <i className="qg-swatch" aria-hidden="true" />
        hatched: back at the next reset or refill
      </span>
    </footer>
  )
}
