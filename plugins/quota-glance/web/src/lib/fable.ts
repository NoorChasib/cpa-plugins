import type { Credential, FablePreview, FableRecovery } from "./types.ts"

function percent(value: unknown): value is number {
  return typeof value === "number" && value >= 0 && value <= 100
}

/** The account's own reading. Never substitute the weekly-capped pool bar. */
export function currentPreview(
  credential: Credential,
  preview: FablePreview | undefined,
  stale: boolean,
  now: number,
): FablePreview | null {
  if (stale || credential.provider !== "claude" || !preview) return null
  const { usedPercent, weeklyRemainingPercent, estimatedWeeklyGainPoints, sessionRemainingPercent } = preview
  if (
    preview.observedAtEpoch !== credential.lastObservedEpoch ||
    !(preview.weeklyResetAtEpoch > now) ||
    !percent(usedPercent) ||
    !percent(weeklyRemainingPercent) ||
    !percent(estimatedWeeklyGainPoints) ||
    weeklyRemainingPercent + estimatedWeeklyGainPoints > 100 ||
    (sessionRemainingPercent !== undefined && !percent(sessionRemainingPercent))
  ) return null
  if (credential.lastFableReset && credential.lastFableReset.weeklyAfterPercent === undefined) return null
  return preview
}

// One decimal keeps the half-point estimates you get from whole provider
// percentages. Round before signing so binary subtraction never prints −0.
const tenth = (n: number) => Math.round(n * 10) / 10

export function pct(n: number): string {
  return `${tenth(n)}%`
}

export function points(n: number): string {
  const value = tenth(n)
  return `${value > 0 ? "+" : ""}${value} ${Math.abs(value) === 1 ? "pt" : "pts"}`
}

export function previewLabel(preview: FablePreview): string {
  return `${pct(preview.usedPercent)} of Fable used · est. ${points(preview.estimatedWeeklyGainPoints)} weekly`
}

export function recoveryLabel(reset: FableRecovery): string {
  const before = reset.weeklyBeforePercent
  const after = reset.weeklyAfterPercent
  if (after === undefined) return "Waiting for a new weekly reading…"
  if (!percent(before) || !percent(after)) return "Weekly change unavailable."
  const weekly = `Weekly left ${pct(before)} → ${pct(after)} (${points(after - before)} net)`
  return percent(reset.sessionAfterPercent) ? `${weekly} · 5-hour left ${pct(reset.sessionAfterPercent)}` : weekly
}
