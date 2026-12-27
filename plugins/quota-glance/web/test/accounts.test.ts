// The collapsed Accounts card names failing and parked accounts. Older
// failures use completed bucket boundaries even when the newest bucket is live.
//
// Run: make -C plugins/quota-glance web-test

import assert from "node:assert/strict"
import { readFileSync } from "node:fs"
import { describe, test } from "node:test"

import {
  accountFlags,
  accountsCardNeeded,
  lastFailure,
  RENEWAL_ENTERED_TITLE,
  renewalFoot,
  renewalMark,
  renewalTrouble,
} from "../src/lib/accounts.ts"
import { formatAgo } from "../src/lib/time.ts"
import { editingTrouble } from "../src/lib/apicredits.ts"
import type { Activity, ActivityBucket, Credential, Summary } from "../src/lib/types.ts"

const quiet: ActivityBucket = { success: 0, failed: 0, intensity: 0 }
const ok: ActivityBucket = { success: 3, failed: 0, intensity: 1 }
const bad: ActivityBucket = { success: 0, failed: 2, intensity: 1 }

function ring(buckets: ActivityBucket[], lastRequestAtEpoch: number | null): Activity {
  return {
    bucketSeconds: 600,
    windowSeconds: 600 * buckets.length,
    buckets,
    success: buckets.reduce((sum, bucket) => sum + bucket.success, 0),
    failed: buckets.reduce((sum, bucket) => sum + bucket.failed, 0),
    lastRequestAtEpoch,
    live: false,
  }
}

describe("lastFailure", () => {
  test("no failure in the window is nothing to flag", () => {
    assert.equal(lastFailure(ring([quiet, ok, quiet], 1_000)), null)
  })

  test("a failure in the newest busy bucket is dated by the server's own instant", () => {
    assert.deepEqual(lastFailure(ring([ok, bad, quiet, quiet], 1_000)), { live: false, atEpoch: 1_000 })
  })

  test("an older failure is moved back by whole buckets", () => {
    // The golden sierra: a failure, then a success a bucket later.
    assert.deepEqual(lastFailure(ring([quiet, bad, quiet, ok, quiet], 10_000)), {
      live: false,
      atEpoch: 10_000 - 2 * 600,
    })
  })

  test("a live success leaves the preceding failure at the last completed boundary", () => {
    const noon = Date.UTC(2026, 11, 1, 12) / 1000
    for (const [offset, label] of [[0, "<1m"], [120, "2m"], [599, "9m"]] as const) {
      const now = noon + offset
      const activity = { ...ring([quiet, bad, ok], now), live: true }
      assert.deepEqual(lastFailure(activity), { live: false, atEpoch: noon })
      assert.deepEqual(lastFailure({ ...activity, buckets: [bad, quiet, ok] }), { live: false, atEpoch: noon - 600 })
      const flags = accountFlags([{ id: "account", status: "ok", activity }], ["account"], (epoch) => formatAgo(epoch, now))
      assert.equal(flags[0]?.word, `· ${label} ago`)
    }
  })

  test("a failure in the bucket in progress is now", () => {
    assert.deepEqual(lastFailure(ring([ok, quiet, bad], 2_000)), { live: true, atEpoch: 2_000 })
  })

  test("totals the ring cannot place are left undated", () => {
    const odd = { ...ring([ok, quiet], 1_000), failed: 1 }
    assert.deepEqual(lastFailure(odd), { live: false, atEpoch: null })
  })
})

const readSummary = (name: string) =>
  JSON.parse(readFileSync(new URL(`../../testdata/golden/${name}.json`, import.meta.url), "utf8")) as Summary

describe("accountFlags", () => {
  function held(name: string, provider: string): { now: number; credentials: Credential[] } {
    const doc = readSummary(name)
    return {
      now: doc.generatedAtEpoch,
      credentials: doc.credentials.filter((credential) => credential.provider === provider),
    }
  }
  const local = (credentials: Credential[]) => credentials.map((credential) => credential.email.split("@")[0]!)
  const ago = (now: number) => (epoch: number) => `${Math.round((now - epoch) / 60)}m ago`
  const said = (flags: ReturnType<typeof accountFlags>) =>
    flags.map((flag) => [flag.name, flag.figure, flag.word, flag.tone].filter(Boolean).join(" "))

  test("names the account whose requests failed, how many and when", () => {
    const { now, credentials } = held("summary", "claude")
    assert.deepEqual(said(accountFlags(credentials, local(credentials), ago(now))), [
      "sierra 2 failed · 10m ago critical",
    ])
  })

  test("names an account CPA has parked, failing or not", () => {
    const { now, credentials } = held("summary-degraded", "claude")
    assert.deepEqual(said(accountFlags(credentials, local(credentials), ago(now))), [
      "disabled off",
      "unavailable 6 failed · 10m ago · cooldown critical",
    ])
  })

  test("a calm provider has a calm fold line", () => {
    const { now, credentials } = held("summary", "codex")
    assert.deepEqual(accountFlags(credentials, local(credentials), ago(now)), [])
  })
})

describe("renewal marks", () => {
  const golden = readSummary("summary")
  const degraded = readSummary("summary-degraded")
  const credential = (id: string) => golden.credentials.find((one) => one.id === id)!

  test("a date entered on Quota Cache's page carries the dot and is read on the UTC calendar", () => {
    const mark = renewalMark(credential("5f2b8c41d09e7a36"))
    assert.deepEqual(mark, { atEpoch: 1791590400, source: "dashboard", estimated: false, setHere: true, utc: true })
    assert.equal(RENEWAL_ENTERED_TITLE, "Entered in Quota Cache. Replaces the estimate.")
  })

  test("an estimate carries ~, in the reader's own zone", () => {
    const mark = renewalMark(credential("claude-sierra@example.com.json"))
    assert.deepEqual([mark?.source, mark?.estimated, mark?.setHere, mark?.utc], ["estimated", true, false, false])
  })

  test("the provider's own date is neither", () => {
    const mark = renewalMark(credential("codex-noor@example.com.json"))
    assert.deepEqual([mark?.source, mark?.estimated, mark?.setHere], ["reported", false, false])
  })

  test("no renewal, or a plugin too old to say, is no mark", () => {
    assert.equal(renewalMark(credential("claude-noor@example.com.json")), null)
    assert.equal(renewalMark({ renewalAtEpoch: undefined as unknown as null }), null)
    // A plugin before renewalSource: renewalEstimated alone still says estimate.
    assert.equal(renewalMark({ renewalAtEpoch: 1, renewalEstimated: true })?.estimated, true)
  })

  test("the foot explains what the rows show", () => {
    const claude = (set: Summary) => set.credentials.filter((one) => one.provider === "claude")
    assert.deepEqual(renewalFoot(claude(golden)), { estimated: true, setHere: true })
    assert.deepEqual(renewalFoot(claude(degraded)), { estimated: true, setHere: false })
  })

  test("nothing is editable here: every credential says so", () => {
    for (const set of [golden, degraded]) {
      for (const one of set.credentials) assert.equal(one.renewalEditable, false, one.id)
    }
  })
})

describe("the Accounts card", () => {
  test("one Claude account still has a card, for its renewal date's link", () => {
    assert.equal(accountsCardNeeded("claude", 1), true)
    assert.equal(accountsCardNeeded("codex", 1), false)
    assert.equal(accountsCardNeeded("codex", 2), true)
    assert.equal(accountsCardNeeded("claude", 0), false)
  })

  test("while Quota Cache cannot read its saved settings, the foot says the rows show estimates", () => {
    const unreadable = { available: false, reason: "settingsUnreadable" }
    const sentence = renewalTrouble(unreadable)
    assert.equal(
      sentence,
      "Quota Cache cannot read its saved settings, so renewal dates entered there do not apply and estimates are shown. See Quota Cache's page.",
    )
    // The API credit card's sentence is about its own values, not this card's.
    assert.notEqual(sentence, editingTrouble(unreadable))
    // Neither offers a configured value in their place: Quota Cache keeps none
    // for a renewal date or an API credit.
    for (const said of [sentence, editingTrouble(unreadable)]) assert.doesNotMatch(said ?? "", /config/i)
    // Otherwise the entered dates apply, and the foot has nothing more to say.
    for (const reason of ["quotaCache", "", "disabled"]) assert.equal(renewalTrouble({ available: false, reason }), null, reason)
    assert.equal(renewalTrouble({ available: true, reason: "" }), null)
  })

  test("the foot takes its sentence from renewalTrouble, not the API credit card's", () => {
    const source = readFileSync(new URL("../src/components/Accounts.tsx", import.meta.url), "utf8")
    assert.match(source, /renewalTrouble\(editing\)/)
    assert.doesNotMatch(source, /editingTrouble|editingOffText/)
  })
})
