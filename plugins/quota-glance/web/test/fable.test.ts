import assert from "node:assert/strict"
import { test } from "node:test"

import { currentPreview, points, previewLabel, recoveryLabel } from "../src/lib/fable.ts"
import { kindEntry, layoutResets } from "../src/lib/resetKinds.ts"
import type { Credential, FablePreview, FableRecovery } from "../src/lib/types.ts"

const preview: FablePreview = {
  usedPercent: 5,
  weeklyRemainingPercent: 0,
  estimatedWeeklyGainPoints: 2.5,
  observedAtEpoch: 1000,
  weeklyResetAtEpoch: 4000,
}

const account = {
  id: "a",
  provider: "claude",
  lastObservedEpoch: 1000,
  resetCredits: {
    availableCount: 2,
    kinds: ["full", "fable"].map((kind) => ({ kind, availableCount: 1, redeemable: true, fablePreview: preview })),
  },
} as Credential

const recovery: FableRecovery = { weeklyBeforePercent: 0, weeklyResetAtEpoch: 4000, confirmedAtEpoch: 1200 }

test("only Fable carries the estimate through the card and confirmation", () => {
  const { groups } = layoutResets([account])
  assert.deepEqual(groups.map((group) => group.rows[0]!.credits.fablePreview), [undefined, preview])
  const selected = kindEntry(account, "fable")?.fablePreview
  assert.equal(currentPreview(account, selected, false, 1200), preview)
  assert.equal(previewLabel(preview), "5% of Fable used · est. +2.5 pts weekly")
  assert.equal(previewLabel({ ...preview, usedPercent: 0, estimatedWeeklyGainPoints: 0 }), "0% of Fable used · est. 0 pts weekly")
})

test("old documents, stale or different polls and ambiguous estimates show no number", () => {
  assert.equal(currentPreview(account, undefined, false, 1200), null)
  assert.equal(currentPreview(account, preview, true, 1200), null)
  assert.equal(currentPreview(account, preview, false, 4000), null)
  assert.equal(currentPreview({ ...account, lastFableReset: recovery }, preview, false, 1200), null)
  assert.equal(currentPreview({ ...account, provider: "codex" }, preview, false, 1200), null)
  for (const changed of [
    { observedAtEpoch: 999 }, { usedPercent: NaN }, { sessionRemainingPercent: 101 },
    { weeklyRemainingPercent: 99 }, { estimatedWeeklyGainPoints: -1 },
  ]) {
    assert.equal(currentPreview(account, { ...preview, ...changed }, false, 1200), null)
  }
})

test("first observed change can differ from the estimate, including no change or a decrease", () => {
  assert.equal(recoveryLabel(recovery), "Waiting for a new weekly reading…")
  assert.equal(
    recoveryLabel({ ...recovery, weeklyAfterPercent: 2, sessionAfterPercent: 98 }),
    "Weekly left 0% → 2% (+2 pts net) · 5-hour left 98%",
  )
  assert.equal(recoveryLabel({ ...recovery, weeklyAfterPercent: 0 }), "Weekly left 0% → 0% (0 pts net)")
  assert.equal(recoveryLabel({ ...recovery, weeklyBeforePercent: 44, weeklyAfterPercent: 43 }), "Weekly left 44% → 43% (-1 pt net)")
  assert.equal(points(0.3 - 0.1 - 0.2), "0 pts")
})
