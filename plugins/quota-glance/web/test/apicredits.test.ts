// What the Monthly API Credit card says about each Console organization, in
// words: the chips beside a label, the shut fold's flags, the bar or what
// stands in its place, the figures with their ≤ and ≥, the lines under a row
// and under the pool, and when a credit refills.
//
// Driven by the two golden documents, whose accounts between them carry the
// states the contract defines — ok, low, out, stale, needsSettings, pending,
// misconfigured, cacheTooOld — and by small patches of them for the row
// states neither reaches, and for the card Quota Glance builds itself when
// Quota Cache publishes no credit state. Every amount asserted is the server's
// own text: nothing here does money. Nothing is edited here since 0.8.0, so
// the copy says where it is: Quota Cache's page.
//
// Run: make -C plugins/quota-glance web-test

import assert from "node:assert/strict"
import { readFileSync } from "node:fs"
import { describe, test } from "node:test"

import {
  anySetHere,
  basisText,
  BRIEF_GAP_SECONDS,
  CLAUDE_COPY,
  costReportPart,
  costReportThrough,
  creditAnchor,
  creditBar,
  creditBasis,
  creditCondition,
  conditionKey,
  conditionsSaidOnce,
  creditFigures,
  creditFigureTitle,
  creditFlags,
  creditLevel,
  creditName,
  creditNotes,
  dateEpoch,
  editingOffText,
  editingTrouble,
  editsInQuotaCache,
  ENTERED_HERE,
  GOOGLE_COPY,
  grantWords,
  markText,
  meterLine,
  meterStopped,
  moneyText,
  notCountedText,
  OPENAI_COPY,
  pastCredit,
  poolNotes,
  poolOf,
  REFILL_WORDS,
  refillWhen,
  setHere,
  setHereTitles,
  sharedIssues,
  sharedWho,
  shortOrganization,
  spendFoot,
  spendSource,
  STACKING_WORDS,
  wantsReading,
} from "../src/lib/apicredits.ts"
import type { APICreditAccount, APICredits, Summary } from "../src/lib/types.ts"

function document(name: string): Summary {
  return JSON.parse(readFileSync(new URL(`../../testdata/golden/${name}.json`, import.meta.url), "utf8")) as Summary
}

const summary = document("summary")
const { apiCredits: golden, generatedAtEpoch: NOW } = summary
const { apiCredits: degraded, openaiApiCredits: openAI, googleCloudCredits: google } = document("summary-degraded")
assert.ok(golden, "summary.apiCredits")
assert.ok(degraded, "summary-degraded.apiCredits")
assert.ok(openAI, "summary-degraded.openaiApiCredits")
assert.ok(google, "summary-degraded.googleCloudCredits")

function account(set: APICredits, label: string): APICreditAccount {
  const found = set.accounts.find((item) => item.label === label)
  assert.ok(found, label)
  return found
}

/** A golden account with some fields replaced, for a row neither document holds. */
const patched = (set: APICredits, label: string, patch: Partial<APICreditAccount>): APICreditAccount => ({
  ...account(set, label),
  ...patch,
})

/** The sentence the server writes for meterGap. */
const GAP =
  "Quota Cache was not counting for part of this period, for example while it was off or reloading, so some spend may be missing. Enter a Console reading to correct it."

/** The pool's own line for a gap, shorter than the rows' sentence. */
const GAP_LINE = "Quota Cache was not counting for part of this period, so some spend may be missing."

/**
 * The golden pool with Quota Cache stopped two hours ago, as the dev
 * scenario meter-stopped builds it: every account a lower bound for the gap,
 * each with the server's one sentence for it.
 */
const stoppedCard: APICredits = {
  ...golden,
  meter: { ...golden.meter!, stoppedAtEpoch: NOW - 7200 },
  pool: { ...golden.pool, lowerBound: true },
  accounts: golden.accounts.map((item) => ({ ...item, lowerBound: true, dataIssues: ["meterGap"], issue: GAP })),
}

/** The fallback's sentence when Quota Cache has published nothing, which Quota Glance writes itself. */
const MISSING =
  "Quota Cache has not published this organization's credit. Update Quota Cache to 0.2.0 or newer and check that it is enabled."

/**
 * The card as Quota Glance builds it without Quota Cache's credit state, for
 * the golden organizations: listed from the snapshot, none counted.
 */
const fallback: APICredits = {
  ...golden,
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
    accountCount: 5,
    countedCount: 0,
    missingCount: 5,
  },
  accounts: golden.accounts.map(({ id, label, order, organizationId, settings }) => ({
    id, label, order, organizationId,
    state: "cacheTooOld",
    counted: false,
    hasEstimate: false,
    lowerBound: false,
    basis: "",
    monthlyCredit: 0,
    monthlyCreditText: "",
    monthlyCreditSource: "none",
    renewsSource: "none",
    left: 0,
    leftText: "",
    estimateLeftText: "",
    used: 0,
    usedText: "",
    spent: 0,
    spentText: "",
    spentSinceEpoch: null,
    overage: 0,
    overageText: "",
    remainingFraction: 0,
    remainingPercent: 0,
    level: "",
    cycleStartEpoch: null,
    renewsAtEpoch: null,
    renewsInSeconds: null,
    reading: null,
    cacheWriteExtra: 0,
    cacheWriteExtraText: "",
    unpriced: [],
    refusals: { total: 0, lastAtEpoch: null, claudeCodeTotal: 0, claudeCodeLastAtEpoch: null },
    meterSinceEpoch: null,
    lastSeenEpoch: null,
    dataIssues: ["cacheTooOld"],
    issue: MISSING,
    settings: {
      editable: false, notEditableReason: "quotaCache", revision: "", monthlyUsd: "", renews: "",
      configMonthlyUsd: settings.configMonthlyUsd, configMonthlyUsdInvalid: settings.configMonthlyUsdInvalid,
      configRenews: settings.configRenews, configRenewsInvalid: settings.configRenewsInvalid,
      reading: null, readingUnusedReason: "", updatedAtEpoch: null,
    },
  })),
  unlinked: [],
  orphans: [],
}

/** Golden accounts with an issue sentence each, by label; the rest unchanged. */
const withIssues = (issues: Record<string, string>, first = "meterGap"): APICreditAccount[] =>
  golden.accounts.map((item) =>
    item.label in issues ? { ...item, lowerBound: true, dataIssues: [first], issue: issues[item.label]! } : item,
  )

describe("creditLevel", () => {
  test("a healthy account says nothing", () => {
    for (const label of ["alpha", "bravo", "delta", "echo"]) assert.equal(creditLevel(account(golden, label)), null, label)
  })

  test("low carries what is left, as the server printed it", () => {
    assert.deepEqual(creditLevel(account(golden, "charlie")), { figure: "$32.00", word: "low", tone: "low" })
  })

  test("out is said with what is left, in red", () => {
    assert.deepEqual(creditLevel(account(degraded, "alpha")), { figure: "$0.00", word: "out", tone: "critical" })
  })

  test("critical with money left says critical, not out", () => {
    const nearly = patched(golden, "charlie", { level: "critical", leftText: "$7.00" })
    assert.deepEqual(creditLevel(nearly), { figure: "$7.00", word: "critical", tone: "critical" })
  })

  test("spend past the credit, not out, is a word in amber", () => {
    const over = patched(golden, "alpha", { overage: 40.1, overageText: "$40.10", level: "critical", dataIssues: ["overCredit"] })
    assert.deepEqual(creditLevel(over), { figure: "", word: "past credit", tone: "low" })
  })

  test("zero credit has no chip, even when there is spend past it", () => {
    const zero = patched(golden, "alpha", { level: "", overage: 12, dataIssues: ["zeroCredit", "overCredit"] })
    assert.equal(creditLevel(zero), null)
  })

  test("no estimate has no level to speak of", () => {
    for (const label of ["charlie", "delta", "echo", "foxtrot", "golf", "india", "hotel"]) {
      assert.equal(creditLevel(account(degraded, label)), null, label)
    }
  })
})

describe("creditCondition", () => {
  test("a counted, complete estimate says nothing", () => {
    for (const item of golden.accounts) assert.equal(creditCondition(item, golden.meter), null, item.label)
  })

  test("a stale meter carries the age of its last save", () => {
    assert.deepEqual(creditCondition(account(degraded, "bravo"), degraded.meter), {
      figure: "",
      word: "",
      tone: "warn",
      since: degraded.meter!.updatedAtEpoch,
    })
  })

  test("an out account adds nothing to its level", () => {
    assert.equal(creditCondition(account(degraded, "alpha"), degraded.meter), null)
  })

  test("a bound says incomplete", () => {
    assert.deepEqual(creditCondition(patched(golden, "echo", { lowerBound: true }), golden.meter), {
      figure: "",
      word: "incomplete",
      tone: "warn",
    })
  })

  test("an account left out says why in a word or two", () => {
    const words = Object.fromEntries(
      degraded.accounts.map((item) => [item.label, creditCondition(item, degraded.meter)]),
    )
    assert.deepEqual(words.charlie, { figure: "", word: "not set", tone: "warn" })
    assert.deepEqual(words.delta, { figure: "", word: "not set", tone: "warn" })
    assert.deepEqual(words.echo, { figure: "", word: "not counted yet", tone: "quiet" })
    for (const label of ["foxtrot", "golf", "hotel"]) assert.deepEqual(words[label], { figure: "", word: "not set up", tone: "warn" })
    // Neutral: the row's own sentence says why, which differs by cause.
    assert.deepEqual(words.india, { figure: "", word: "no figures", tone: "warn" })
  })

  test("an unknown state that is not counted is not passed off as fine", () => {
    const odd = patched(degraded, "echo", { state: "somethingNew", counted: false })
    assert.deepEqual(creditCondition(odd, degraded.meter), { figure: "", word: "not counted", tone: "quiet" })
  })
})

describe("markText", () => {
  test("an aged mark says its age", () => {
    assert.equal(markText({ figure: "", word: "", tone: "warn", since: 1 }, "2h"), "2h old")
    assert.equal(markText({ figure: "", word: "stale", tone: "warn" }, "2h"), "stale")
  })
})

describe("creditFlags", () => {
  const age = (since: number) => `${Math.round((NOW - since) / 3600)}h`
  const said = (flags: ReturnType<typeof creditFlags>) =>
    flags.map((flag) => [flag.name, flag.figure, flag.word, flag.tone].filter(Boolean).join(" "))

  test("names the low account, with the server's figure", () => {
    assert.deepEqual(said(creditFlags(golden.accounts, golden.meter, age)), ["charlie $32.00 low low"])
  })

  test("names every account worth opening the card for; one not counted yet is not named", () => {
    // charlie and delta lack different settings, and foxtrot, golf and hotel
    // have different problems, but each pair or trio is one chip.
    assert.deepEqual(said(creditFlags(degraded.accounts, degraded.meter, age)), [
      "alpha $0.00 out critical",
      "bravo 2h old low",
      "india no figures low",
      "2 not set low",
      "3 not set up low",
    ])
  })

  test("a condition every account shares is one chip with a count; levels stay their own", () => {
    const flags = creditFlags(stoppedCard.accounts, stoppedCard.meter, age)
    assert.deepEqual(said(flags), ["charlie $32.00 low low", "5 incomplete low"])
    // The count is the chip's figure, with no name before it.
    assert.deepEqual(flags[1], { id: "condition:incomplete", name: "", figure: "5", word: "incomplete", tone: "low" })
  })

  test("a condition one account carries stays on its own chip, beside its level", () => {
    const accounts = golden.accounts.map((item) => (item.label === "charlie" ? { ...item, lowerBound: true } : item))
    assert.deepEqual(said(creditFlags(accounts, golden.meter, age)), ["charlie $32.00 low · incomplete low"])
    const two = golden.accounts.map((item) =>
      item.label === "charlie" || item.label === "echo" ? { ...item, lowerBound: true } : item,
    )
    assert.deepEqual(said(creditFlags(two, golden.meter, age)), ["charlie $32.00 low low", "2 incomplete low"])
  })

  test("aged figures several accounts share say stale, once", () => {
    const accounts = golden.accounts.map((item) => ({ ...item, state: "stale", lowerBound: true }))
    assert.deepEqual(said(creditFlags(accounts, golden.meter, age)), ["charlie $32.00 low low", "5 stale low"])
    assert.equal(conditionKey({ figure: "", word: "", tone: "warn", since: 1 }), "stale")
  })
})

describe("creditBar", () => {
  test("a counted estimate draws its fraction in its level's ink", () => {
    assert.deepEqual(creditBar(account(golden, "alpha")), { kind: "bar", fraction: 0.8, level: "ok", empty: "" })
    assert.deepEqual(creditBar(account(golden, "charlie")), { kind: "bar", fraction: 0.32, level: "low", empty: "" })
  })

  test("out and past the credit are empty, on a red track", () => {
    assert.deepEqual(creditBar(account(degraded, "alpha")), { kind: "bar", fraction: 0, level: "critical", empty: "out" })
    const over = patched(golden, "alpha", { overage: 40.1, remainingFraction: 0, level: "critical", dataIssues: ["overCredit"] })
    assert.deepEqual(creditBar(over), { kind: "bar", fraction: 0, level: "critical", empty: "over" })
  })

  test("a reading above the credit is full, never past it", () => {
    const above = patched(golden, "bravo", { remainingFraction: 1.2 })
    assert.equal((creditBar(above) as { fraction: number }).fraction, 1)
  })

  test("says what to set, or why there is nothing to draw", () => {
    const text = (item: APICreditAccount) => {
      const bar = creditBar(item)
      return bar.kind === "none" ? bar.text : "bar"
    }
    assert.equal(text(account(degraded, "charlie")), "set the refill date")
    assert.equal(text(account(degraded, "delta")), "set the monthly credit")
    assert.equal(
      text(patched(degraded, "charlie", { dataIssues: ["needsCredit", "needsRefillDate"] })),
      "set credit and refill date",
    )
    assert.equal(text(account(degraded, "echo")), "waiting for the meter")
    assert.equal(text(account(degraded, "foxtrot")), "configuration needs fixing")
    assert.equal(text(account(degraded, "india")), "no figures from Quota Cache")
    assert.equal(text(patched(golden, "delta", { dataIssues: ["zeroCredit", "overCredit"] })), "no credit this month")
  })
})

describe("creditFigures", () => {
  test("a complete estimate: what is left of the credit, and what is used", () => {
    assert.deepEqual(creditFigures(account(golden, "alpha")), {
      left: "$160.00",
      leftMark: "",
      of: "$200.00",
      leftAlone: false,
      used: "$40.00",
      usedMark: "",
      usedWord: "used",
      past: "",
    })
  })

  test("a bound carries ≤ on what is left and ≥ on what is used", () => {
    const figures = creditFigures(account(degraded, "bravo"))
    assert.deepEqual([figures.leftMark, figures.left, figures.of, figures.usedMark, figures.used], ["≤", "$90.00", "$100.00", "≥", "$10.00"])
  })

  test("an account Anthropic refused prints what it is out of, with no bound marks", () => {
    const figures = creditFigures(account(degraded, "alpha"))
    assert.deepEqual([figures.leftMark, figures.left, figures.of, figures.usedMark, figures.used], ["", "$0.00", "$200.00", "", "$200.00"])
  })

  test("past the credit says by how much", () => {
    const over = patched(golden, "alpha", { left: 0, leftText: "$0.00", used: 200, usedText: "$200.00", overage: 40.1, overageText: "$40.10" })
    assert.equal(creditFigures(over).past, "$40.10")
  })

  test("needsSettings: a dash, and what was spent when it counts from somewhere", () => {
    const delta = creditFigures(account(degraded, "delta"))
    assert.deepEqual([delta.left, delta.used, delta.usedWord, delta.usedMark], [null, "$50.45", "spent", "≥"])
    const charlie = creditFigures(account(degraded, "charlie"))
    assert.deepEqual([charlie.left, charlie.used], [null, null])
  })

  test("needsSettings with a reading prints what is left, alone", () => {
    const reading = creditFigures(
      patched(degraded, "delta", { hasEstimate: true, leftText: "$106.00", monthlyCreditText: "", lowerBound: false }),
    )
    assert.deepEqual([reading.left, reading.leftAlone, reading.of], ["$106.00", true, ""])
  })

  test("a credit of $0.00 prints it, and what was spent", () => {
    const zero = creditFigures(
      patched(golden, "delta", {
        monthlyCreditText: "$0.00",
        leftText: "$0.00",
        spentText: "$12.00",
        dataIssues: ["zeroCredit", "overCredit"],
      }),
    )
    assert.deepEqual([zero.left, zero.of, zero.used, zero.usedWord], ["$0.00", "$0.00", "$12.00", "spent"])
  })

  test("nothing counted is dashes, never $0.00", () => {
    for (const label of ["echo", "foxtrot", "india", "hotel"]) {
      const figures = creditFigures(account(degraded, label))
      assert.deepEqual([figures.left, figures.used], [null, null], label)
    }
  })
})

describe("creditNotes", () => {
  test("a healthy account earns no line", () => {
    for (const label of ["alpha", "bravo", "charlie", "echo"]) assert.deepEqual(creditNotes(account(golden, label)), [], label)
  })

  test("the cache-write note, in the page's words around the server's figure", () => {
    assert.deepEqual(creditNotes(account(golden, "delta")), [
      {
        text: "Cache writes are priced at the 5-minute rate; at the 1-hour rate this would be $12.00 more.",
        tone: "quiet",
      },
    ])
  })

  test("an out account is red, dated by its refusal, and asks for a Console reading in Quota Cache", () => {
    const alpha = account(degraded, "alpha")
    assert.deepEqual(creditNotes(alpha), [
      { text: alpha.issue, tone: "bad", at: alpha.refusals.lastAtEpoch!, link: "reading" },
    ])
  })

  test("a Claude Code-based refusal that made it out is dated by that refusal", () => {
    const nearly = patched(degraded, "alpha", {
      dataIssues: ["refusedNearlySpent"],
      refusals: { total: 0, lastAtEpoch: null, claudeCodeTotal: 2, claudeCodeLastAtEpoch: 1789000000 },
    })
    assert.equal(creditNotes(nearly)[0]!.at, 1789000000)
  })

  test("the server's sentence, toned by the issue it is about", () => {
    const tone = (item: APICreditAccount) => creditNotes(item)[0]?.tone
    assert.equal(tone(account(degraded, "bravo")), "warn")
    assert.equal(tone(account(degraded, "charlie")), "warn")
    assert.equal(tone(account(degraded, "echo")), "quiet")
    assert.equal(tone(account(degraded, "foxtrot")), "warn")
    assert.equal(tone(account(degraded, "india")), "warn")
    assert.equal(tone(patched(golden, "alpha", { issue: "x", dataIssues: ["zeroCredit"] })), "quiet")
    assert.equal(tone(patched(golden, "alpha", { issue: "x", dataIssues: ["readingOnRefillDay"] })), "quiet")
    assert.equal(tone(patched(golden, "alpha", { issue: "x", dataIssues: ["claudeCodeRefused"] })), "warn")
    assert.equal(tone(patched(golden, "alpha", { issue: "x", dataIssues: ["noTraffic"] })), "quiet")
    for (const label of ["foxtrot", "golf", "india", "hotel"]) {
      assert.equal(creditNotes(account(degraded, label))[0]?.text, account(degraded, label).issue, label)
    }
  })

  test("a sentence the pool says once for several rows is not under them; the rest of the row's lines are", () => {
    const shared = sharedIssues(stoppedCard.accounts)
    assert.deepEqual(creditNotes(account(stoppedCard, "alpha"), shared), [])
    assert.deepEqual(creditNotes(account(stoppedCard, "delta"), shared), [
      {
        text: "Cache writes are priced at the 5-minute rate; at the 1-hour rate this would be $12.00 more.",
        tone: "quiet",
      },
    ])
    // A sentence one row carries stays on it.
    const one = withIssues({ alpha: GAP })
    assert.equal(creditNotes(one[0]!, sharedIssues(one))[0]!.text, GAP)
  })

  test("rows a Console reading would settle ask for one", () => {
    assert.equal(wantsReading(account(degraded, "alpha")), true)
    assert.equal(wantsReading(account(degraded, "bravo")), true)
    assert.equal(creditNotes(account(degraded, "bravo"))[0]!.link, "reading")
    for (const issue of ["meterStartedLate", "meterGap", "readingOnRefillDay", "claudeCodeRefused"]) {
      assert.equal(wantsReading(patched(golden, "alpha", { dataIssues: [issue] })), true, issue)
    }
    // A reading stands in for a missing refill date; it does not for a missing credit.
    assert.equal(wantsReading(account(degraded, "charlie")), true)
    for (const label of ["delta", "echo", "india"]) assert.equal(wantsReading(account(degraded, label)), false, label)
  })

  test("a row that lacks a setting asks for it to be set in Quota Cache", () => {
    // charlie lacks only its refill date, which a reading would stand in for;
    // delta lacks its credit. Both are set on Quota Cache's page.
    assert.equal(creditNotes(account(degraded, "charlie"))[0]!.link, "settings")
    assert.equal(creditNotes(account(degraded, "delta"))[0]!.link, "settings")
    // Nothing to set or enter: no link.
    for (const label of ["echo", "foxtrot", "india"]) assert.equal(creditNotes(account(degraded, label))[0]!.link, undefined, label)
  })

  test("no link where Quota Cache's page cannot edit the row either", () => {
    // A reason no page could lift, or Quota Cache unable to read its saved
    // settings: the line keeps its sentence and loses its link.
    for (const reason of ["noOrganization", "duplicateOrganization", "overLimit", "cacheTooOld", "settingsUnreadable"]) {
      const alpha = account(degraded, "alpha")
      const locked = { ...alpha, settings: { ...alpha.settings, notEditableReason: reason } }
      assert.equal(editsInQuotaCache(locked), false, reason)
      assert.deepEqual(creditNotes(locked), [{ text: alpha.issue, tone: "bad", at: alpha.refusals.lastAtEpoch! }], reason)
    }
    assert.equal(editsInQuotaCache(account(degraded, "alpha")), true)
  })
})

describe("sharedIssues", () => {
  test("groups the rows' sentences by exact string, in the order of the first row to carry each", () => {
    const groups = sharedIssues(stoppedCard.accounts)
    assert.equal(groups.length, 1)
    assert.deepEqual(groups[0]!.ids, stoppedCard.accounts.map((item) => item.id))
    assert.deepEqual(groups[0]!.note, { text: GAP, tone: "warn" })
    assert.equal(groups[0]!.issue, "meterGap")
    assert.equal(groups[0]!.link, "reading")
  })

  test("a sentence one row carries is not shared", () => {
    assert.deepEqual(sharedIssues(withIssues({ alpha: GAP })), [])
    assert.deepEqual(sharedIssues(golden.accounts), [])
    // The degraded document's sentences are each its own.
    assert.deepEqual(sharedIssues(degraded.accounts), [])
  })

  test("only the exact string: a different letter, space or stop is another sentence", () => {
    const groups = sharedIssues(
      withIssues({ alpha: GAP, bravo: GAP, charlie: `${GAP} `, delta: GAP.replace("Quota", "quota"), echo: GAP.slice(0, -1) }),
    )
    assert.deepEqual(groups.map((group) => group.ids.map((id) => golden.accounts.find((item) => item.id === id)!.label)), [
      ["alpha", "bravo"],
    ])
  })

  test("two refusals group only at the same instant", () => {
    const out = account(degraded, "alpha")
    const twin = (at: number): APICreditAccount => ({
      ...out,
      id: `org-${at}`,
      issue: "Anthropic refused a request for low credit, so this credit is spent.",
      refusals: { ...out.refusals, lastAtEpoch: at },
    })
    assert.deepEqual(sharedIssues([twin(1), twin(2)]), [])
    const same = sharedIssues([twin(1), { ...twin(1), id: "org-other" }])
    assert.equal(same.length, 1)
    assert.equal(same[0]!.note.at, 1)
  })

  test("its link is one a row's line would have ended with: a row Quota Cache's page can edit", () => {
    const accounts = stoppedCard.accounts.map((item) =>
      item.label === "alpha" ? { ...item, settings: { ...item.settings, notEditableReason: "overLimit" } } : item,
    )
    assert.equal(sharedIssues(accounts)[0]!.link, "reading")
    const none = stoppedCard.accounts.map((item) => ({ ...item, settings: { ...item.settings, notEditableReason: "settingsUnreadable" } }))
    assert.equal(sharedIssues(none)[0]!.link, null)
    // A sentence no reading settles has no link at all.
    const stale = withIssues({ alpha: "x", bravo: "x" }, "stale")
    assert.deepEqual(sharedIssues(stale)[0]!.note, { text: "x", tone: "warn" })
    assert.equal(sharedIssues(stale)[0]!.link, null)
  })

  test("a sentence about an organization Quota Cache has no figures for stays on its row", () => {
    assert.deepEqual(sharedIssues(fallback.accounts), [])
  })
})

describe("sharedWho", () => {
  const ids = (...labels: string[]) => labels.map((label) => account(golden, label).id)

  test("two or three accounts by name, as a sentence lists them", () => {
    assert.equal(sharedWho(ids("alpha", "bravo"), golden.accounts), "alpha and bravo")
    assert.equal(sharedWho(ids("alpha", "bravo", "charlie"), golden.accounts), "alpha, bravo and charlie")
    // In the card's order, whatever order they were given in.
    assert.equal(sharedWho(ids("charlie", "alpha"), golden.accounts), "alpha and charlie")
  })

  test("every account, by count", () => {
    assert.equal(sharedWho(ids("alpha", "bravo", "charlie", "delta", "echo"), golden.accounts), "All 5 accounts")
    assert.equal(sharedWho(ids("alpha", "bravo"), golden.accounts.slice(0, 2)), "Both accounts")
  })

  test("every counted account, when the card has others the pool leaves out", () => {
    const accounts = golden.accounts.map((item) => (item.label === "echo" ? { ...item, counted: false } : item))
    assert.equal(sharedWho(ids("alpha", "bravo", "charlie", "delta"), accounts), "All 4 counted accounts")
    assert.equal(sharedWho(ids("alpha", "bravo", "charlie"), accounts), "alpha, bravo and charlie")
  })
})

describe("conditionsSaidOnce", () => {
  test("a condition every counted row carries, and the pool explains, leaves the rows", () => {
    const shared = sharedIssues(stoppedCard.accounts)
    assert.deepEqual([...conditionsSaidOnce(stoppedCard.accounts, stoppedCard.meter, shared)], ["incomplete"])
  })

  test("a condition only some rows carry keeps their chips", () => {
    const accounts = withIssues({ alpha: GAP, bravo: GAP, charlie: GAP })
    assert.deepEqual([...conditionsSaidOnce(accounts, golden.meter, sharedIssues(accounts))], [])
  })

  test("every row incomplete, but one says why on its own row: the chips stay", () => {
    const accounts = withIssues({ alpha: GAP, bravo: GAP, charlie: GAP, delta: GAP, echo: "Some requests used a model with no listed price." })
    assert.deepEqual([...conditionsSaidOnce(accounts, golden.meter, sharedIssues(accounts))], [])
  })

  test("with nothing counted, a condition every row carries", () => {
    const pending = golden.accounts.map((item) => ({
      ...item,
      state: "pending",
      counted: false,
      dataIssues: ["meterMissing"],
      issue: "Quota Cache has not saved an API meter yet.",
    }))
    assert.deepEqual([...conditionsSaidOnce(pending, golden.meter, sharedIssues(pending))], ["not counted yet"])
  })
})

describe("the basis and the marks for values entered in Quota Cache", () => {
  test("what the estimate starts from, for the bar's hover", () => {
    assert.deepEqual(creditBasis(account(golden, "bravo")), {
      kind: "reading",
      remainingText: "$180.00",
      atEpoch: 1788968400,
      spentSinceText: "$8.00",
    })
    assert.deepEqual(creditBasis(account(golden, "alpha")), { kind: "credit", monthlyCreditText: "$200.00", spentText: "$40.00" })
    assert.equal(creditBasis(account(degraded, "charlie")), null)
  })

  /** Alpha with configured values beside the entered ones, which Quota Cache 0.2.0 never publishes. */
  const configured = (patch: Partial<APICreditAccount["settings"]>) =>
    patched(golden, "alpha", { settings: { ...account(golden, "alpha").settings, ...patch } })

  test("a value entered on Quota Cache's page, with any configured value beside it", () => {
    // Quota Cache 0.2.0 publishes no configured value.
    assert.deepEqual(setHere(account(golden, "alpha")), { credit: "", refill: "" })
    assert.deepEqual(setHere(account(degraded, "charlie")), { credit: "", refill: null })
    assert.deepEqual(setHere(account(degraded, "india")), { credit: null, refill: null })
    assert.deepEqual(setHere(configured({ configMonthlyUsd: "200", configRenews: "2026-09-29" })), { credit: "200", refill: "2026-09-29" })
    assert.deepEqual(setHere(configured({ configMonthlyUsd: "x", configMonthlyUsdInvalid: true })), { credit: "", refill: "" })
    assert.equal(anySetHere(golden.accounts), true)
  })

  test("its hover says the value was entered in Quota Cache, and names a configured value beside it", () => {
    const day = (epoch: number) => `day ${epoch}`
    assert.deepEqual(setHereTitles(account(golden, "alpha"), day), {
      credit: "Entered in Quota Cache.",
      refill: "Entered in Quota Cache.",
    })
    assert.deepEqual(setHereTitles(account(degraded, "charlie"), day), { credit: "Entered in Quota Cache.", refill: null })
    assert.deepEqual(setHereTitles(configured({ configMonthlyUsd: "200", configRenews: "2026-09-29" }), day), {
      credit: "Entered in Quota Cache. Its config says $200.00.",
      refill: `Entered in Quota Cache. Its config says day ${Date.UTC(2026, 8, 29) / 1000}.`,
    })
    // Nothing usable configured.
    assert.deepEqual(setHereTitles(configured({ configMonthlyUsd: "200", configRenewsInvalid: true }), day), {
      credit: "Entered in Quota Cache. Its config says $200.00.",
      refill: "Entered in Quota Cache.",
    })
    assert.equal(ENTERED_HERE, "entered in Quota Cache")
  })

  test("money and dates as the hover prints them, by string, with no float", () => {
    assert.equal(moneyText("1200.5"), "$1,200.50")
    assert.equal(moneyText("0"), "$0.00")
    assert.equal(moneyText("007"), "$7.00")
    assert.equal(dateEpoch("2026-10-09"), 1791504000)
  })
})

describe("poolNotes", () => {
  test("every account counted, no gap: only the unlinked organization", () => {
    assert.deepEqual(poolNotes(golden, NOW), [
      {
        text: "CPA sent traffic from Console organization 0000…000f (37 requests, last {age} ago), which no organization in Quota Cache names. If it is yours, add it on Quota Cache's page.",
        tone: "warn",
        since: golden.unlinked[0]!.lastSeenEpoch,
      },
    ])
  })

  test("the degraded pool: coverage, both unlinked reasons, and the gap — in that order", () => {
    assert.deepEqual(
      poolNotes(degraded, NOW).map((note) => note.text),
      [
        "counts 2 of 9 accounts · 7 are left out",
        "CPA sent traffic from Console organization 0000…000f (37 requests, last {age} ago), which is in an item past the first 16 in claude-api-credits, so it is not counted.",
        "CPA sent traffic from Console organization 0000…000e (3 requests, last {age} ago), which no organization in Quota Cache names. If it is yours, add it on Quota Cache's page.",
        GAP_LINE,
      ],
    )
  })

  test("one account left out is named, with what to set", () => {
    const accounts = golden.accounts.map((item) =>
      item.label === "delta" ? { ...item, state: "needsSettings", counted: false, dataIssues: ["needsCredit"] } : item,
    )
    const pool = { ...golden.pool, countedCount: 4, missingCount: 1 }
    assert.equal(
      poolNotes({ ...golden, accounts, pool }, NOW)[0]!.text,
      "counts 4 of 5 accounts · delta is left out: set its monthly credit",
    )
  })

  test("past three unlinked organizations, the rest are counted", () => {
    const one = golden.unlinked[0]!
    const unlinked = [1, 2, 3, 4, 5].map((n) => ({ ...one, organizationId: `00000000-0000-4000-8000-00000000000${n}`, requests: 1 }))
    const texts = poolNotes({ ...golden, unlinked }, NOW).map((note) => note.text)
    assert.equal(texts.length, 4)
    assert.match(texts[0]!, /\(1 request, last/)
    assert.equal(texts[3], "and 2 more organizations")
  })

  test("a long gap must end strictly after the earliest counted anchor", () => {
    const anchor = 1_786_752_000
    const lines = (toEpoch: number) => {
      const meter = { ...golden.meter!, gaps: [{ fromEpoch: anchor - 3600, toEpoch, reason: "shutdown" }] }
      return poolNotes({ ...golden, meter }, NOW).map((note) => note.text)
    }
    const unlinked = poolNotes(golden, NOW)[0]!.text
    assert.deepEqual(lines(anchor), [unlinked])
    assert.deepEqual(lines(anchor + 1), [unlinked, GAP_LINE])
  })

  test("a meter stopped for 5 minutes or more is a gap; a briefer stop is not (decision 1)", () => {
    const stopped = (ago: number) => ({ ...golden.meter!, stoppedAtEpoch: NOW - ago })
    assert.ok(poolNotes({ ...golden, meter: stopped(BRIEF_GAP_SECONDS) }, NOW).some((note) => note.text === GAP_LINE))
    assert.ok(!poolNotes({ ...golden, meter: stopped(BRIEF_GAP_SECONDS - 1) }, NOW).some((note) => note.text === GAP_LINE))
  })

  test("records lost after the anchor say so, the first that applies", () => {
    const after = NOW - 60
    const line = (meter: Partial<NonNullable<APICredits["meter"]>>) =>
      poolNotes({ ...golden, meter: { ...golden.meter!, ...meter } }, NOW).at(-1)!.text
    assert.equal(
      line({ lastDroppedEpoch: after, lastRejectedEpoch: after, lastUnattributedEpoch: after }),
      "Quota Cache dropped usage records it could not keep up with, so some spend is missing.",
    )
    assert.equal(
      line({ lastRejectedEpoch: after, lastUnattributedEpoch: after }),
      "Some failed requests could not be matched to an organization, so some spend may be missing.",
    )
    assert.equal(line({ lastRejectedEpoch: after }), "Quota Cache could not read some usage records from CPA, so some spend may be missing.")
    // The degraded meter rejected records before either counted anchor.
    assert.ok(!poolNotes(degraded, NOW).some((note) => note.text.includes("could not read")))
  })

  test("a shared sentence is said once, after whom it is about, with one link", () => {
    const notes = poolNotes(stoppedCard, NOW)
    assert.deepEqual(notes[0], {
      text: `All 5 accounts: ${GAP}`,
      tone: "warn",
      link: "reading",
    })
    assert.match(notes[1]!.text, /^CPA sent traffic from Console organization/)
    assert.equal(notes.length, 2)
  })

  test("never the same thing twice: a shared gap sentence stands for the pool's gap line", () => {
    assert.ok(!poolNotes(stoppedCard, NOW).some((note) => note.text === GAP_LINE))
    // Shared by some rows only, it still stands for it.
    const some = { ...stoppedCard, accounts: withIssues({ alpha: GAP, bravo: GAP }) }
    const texts = poolNotes(some, NOW).map((note) => note.text)
    assert.ok(texts.includes(`alpha and bravo: ${GAP}`))
    assert.ok(!texts.includes(GAP_LINE))
    // One row's sentence is under that row, so the pool keeps its own line.
    const one = { ...stoppedCard, accounts: withIssues({ alpha: GAP }) }
    assert.ok(poolNotes(one, NOW).some((note) => note.text === GAP_LINE))
  })

  test("a shared record-loss sentence stands for the pool's line about the same loss", () => {
    const dropped = "Quota Cache dropped usage records it could not keep up with, so some spend is missing."
    const meter = { ...golden.meter!, lastDroppedEpoch: NOW - 60 }
    const shared = { ...golden, meter, accounts: withIssues({ alpha: dropped, bravo: dropped }, "meterDropped") }
    assert.deepEqual(
      poolNotes(shared, NOW).filter((note) => note.text.endsWith(dropped)).map((note) => note.text),
      [`alpha and bravo: ${dropped}`],
    )
    // A different loss is not the same thing, and is still said.
    const unread = { ...shared, meter: { ...meter, lastDroppedEpoch: null, lastRejectedEpoch: NOW - 60 } }
    assert.ok(poolNotes(unread, NOW).some((note) => note.text.startsWith("Quota Cache could not read")))
  })

  test("an account's anchor: its reading, its cycle, else what its spend counts from", () => {
    assert.equal(creditAnchor(account(golden, "bravo")), 1788968400)
    assert.equal(creditAnchor(account(golden, "alpha")), account(golden, "alpha").cycleStartEpoch)
    assert.equal(creditAnchor(account(degraded, "delta")), account(degraded, "delta").spentSinceEpoch)
    assert.equal(creditAnchor(account(degraded, "charlie")), null)
  })
})

describe("the source line", () => {
  test("updated, not updated, or stopped", () => {
    assert.deepEqual(meterLine(golden.meter, NOW), { kind: "updated", since: golden.meter!.updatedAtEpoch })
    assert.deepEqual(meterLine(degraded.meter, NOW), { kind: "stale", since: degraded.meter!.updatedAtEpoch })
    assert.deepEqual(meterLine({ ...degraded.meter!, stoppedAtEpoch: NOW - 7200 }, NOW), { kind: "stopped", since: NOW - 7200 })
    assert.deepEqual(meterLine(null, NOW), { kind: "none" })
  })

  test("a stop under 5 minutes is a restart, and says nothing yet", () => {
    const meter = { ...golden.meter!, stoppedAtEpoch: NOW - 30 }
    assert.equal(meterStopped(meter, NOW), false)
    assert.equal(meterLine(meter, NOW).kind, "updated")
  })
})

describe("names", () => {
  test("an item with no usable label goes by its id", () => {
    assert.equal(creditName({ id: "item-3", label: "" }), "item-3")
    assert.equal(creditName(account(golden, "alpha")), "alpha")
  })

  test("an organization id is named by its first and last four hex digits", () => {
    assert.equal(shortOrganization("12345678-1234-5678-1234-567812345678"), "1234…5678")
    assert.equal(shortOrganization("00000000-0000-4000-8000-00000000000a"), "0000…000a")
  })
})

describe("editing copy: why nothing is edited here, and where it is", () => {
  test("each noneditable configuration issue appears on its row as a warning without an edit link", () => {
    const shared = sharedIssues(degraded.accounts)
    const messages = {
      noOrganization: "organization-id must be the Organization ID from Console, like 12345678-1234-5678-1234-567812345678.",
      duplicateOrganization: "Another item already uses this organization-id.",
      overLimit: "Only the first 16 items in claude-api-credits are read.",
      cacheTooOld: "Quota Cache 0.1.13 reads Anthropic's cost report, which Quota Glance no longer uses. Update Quota Cache to 0.1.14 and add this organization's organization-id.",
    }
    for (const [reason, text] of Object.entries(messages)) {
      const row: APICreditAccount | undefined = degraded.accounts.find((item) => item.settings.notEditableReason === reason)
      assert.ok(row, reason)
      assert.deepEqual(creditNotes(row, shared), [{ text, tone: "warn" }], reason)
    }
    // The degraded document carries one of each, and quotaCache everywhere else.
    const reasons = degraded.accounts.map((item) => item.settings.notEditableReason)
    for (const reason of ["noOrganization", "duplicateOrganization", "overLimit", "cacheTooOld", "quotaCache"]) assert.ok(reasons.includes(reason), reason)
  })

  test("an item's reason is told as its row's own sentence tells it, by claude-api-credits' items", () => {
    // Quota Cache's page holds at most 16 organizations, each with its own
    // valid Organization ID, so none of these is about the page.
    const items = degraded.accounts.filter((item) =>
      ["noOrganization", "duplicateOrganization", "overLimit"].includes(item.settings.notEditableReason),
    )
    assert.equal(items.length, 3)
    for (const item of items) {
      assert.match(item.issue, /organization-id|claude-api-credits/, item.issue)
      assert.doesNotMatch(item.issue, /Quota Cache's page/, item.issue)
    }
    // The pool's line for the organization that item past the first 16 names
    // says the same.
    const over = degraded.unlinked.find((org) => org.reason === "overLimit")!
    assert.ok(items.some((item) => item.organizationId === over.organizationId && item.settings.notEditableReason === "overLimit"))
    const line = poolNotes(degraded, NOW).find((note) => note.text.includes(shortOrganization(over.organizationId)))!
    assert.match(line.text, /in an item past the first 16 in claude-api-credits/)
    assert.doesNotMatch(line.text, /Quota Cache's page/)
  })

  test("nothing on either card is editable here", () => {
    for (const set of [golden, degraded]) {
      assert.equal(set.editing.available, false)
      assert.equal(set.editing.reason, "quotaCache")
      for (const item of set.accounts) assert.equal(item.settings.editable, false, item.label)
    }
  })

  test("why nothing is edited here, by reason", () => {
    assert.equal(editingOffText(golden.editing), "Change these on Quota Cache's page in CPA's management console.")
    assert.equal(
      editingOffText({ available: false, reason: "settingsUnreadable" }),
      "Quota Cache cannot read its saved settings, so the values entered there do not apply. See Quota Cache's page.",
    )
    // Only a plugin older than 0.8.0 offered editing here.
    assert.equal(editingOffText({ available: true, reason: "" }), null)
  })

  test("the foot says more only while Quota Cache cannot read its saved settings", () => {
    assert.equal(editingTrouble(golden.editing), null)
    assert.equal(editingTrouble({ available: false, reason: "settingsUnreadable" }), editingOffText({ available: false, reason: "settingsUnreadable" }))
  })
})

describe("without Quota Cache's credit state: the card Quota Glance builds itself", () => {
  test("every organization listed, none counted, each with its own sentence", () => {
    assert.equal(fallback.accounts.length, 5)
    for (const item of fallback.accounts) {
      assert.deepEqual([item.meterSinceEpoch, item.lastSeenEpoch, item.spentSinceEpoch], [null, null, null])
      assert.deepEqual(
        [item.monthlyCredit, item.spent, item.used, item.left, item.overage, item.remainingFraction, item.remainingPercent],
        [0, 0, 0, 0, 0, 0, 0],
      )
      assert.equal(item.overageText, "")
      assert.deepEqual(creditCondition(item, fallback.meter), { figure: "", word: "no figures", tone: "warn" })
      assert.deepEqual(creditBar(item), { kind: "none", text: "no figures from Quota Cache" })
      assert.deepEqual([creditFigures(item).left, creditFigures(item).used], [null, null])
      assert.deepEqual(creditNotes(item), [{ text: MISSING, tone: "warn" }])
    }
    // The chips stay on every row: no line says it for them.
    assert.deepEqual([...conditionsSaidOnce(fallback.accounts, fallback.meter, sharedIssues(fallback.accounts))], [])
  })

  test("the shut fold names them as one chip", () => {
    assert.deepEqual(
      creditFlags(fallback.accounts, fallback.meter, () => "").map((flag) => [flag.name, flag.figure, flag.word, flag.tone]),
      [["", "5", "no figures", "low"]],
    )
  })

  test("the pool counts none of them", () => {
    assert.deepEqual(poolNotes(fallback, NOW), [{ text: "counts 0 of 5 accounts · 5 are left out", tone: "warn" }])
    // One organization: named, and why in the neutral words.
    const one = { ...fallback, accounts: fallback.accounts.slice(0, 1), pool: { ...fallback.pool, accountCount: 1, missingCount: 1 } }
    assert.equal(poolNotes(one, NOW)[0]!.text, "counts 0 of 1 accounts · alpha is left out: Quota Cache has no figures for it")
  })

  test("nothing entered there is known, so nothing carries the mark", () => {
    assert.equal(anySetHere(fallback.accounts), false)
  })
})

describe("refillWhen", () => {
  const DAY = 86400
  const ref = 1791547200 // 2026-10-09T12:00Z

  test("calendar days while a day or more is left, agreeing with the UTC date beside them", () => {
    const oct28 = 1793145600 // 2026-10-28T00:00Z
    assert.deepEqual(refillWhen(oct28, null, ref), { kind: "days", days: 19 })
    assert.deepEqual(refillWhen(oct28, null, ref - 11 * 3600), { kind: "days", days: 19 })
    assert.deepEqual(refillWhen(oct28, null, ref + 11 * 3600), { kind: "days", days: 19 })
  })

  test("the span itself inside the last day", () => {
    assert.deepEqual(refillWhen(ref + 3600, null, ref), { kind: "within", seconds: 3600 })
  })

  test("the first day of a cycle says it refilled today", () => {
    const start = ref - 12 * 3600
    assert.deepEqual(refillWhen(start + 30 * DAY, start, ref), { kind: "refilledToday" })
    assert.deepEqual(refillWhen(start + 30 * DAY, start, start + DAY), { kind: "days", days: 29 })
  })

  test("no usable date, and a date passed before the next document", () => {
    assert.deepEqual(refillWhen(null, null, ref), { kind: "none" })
    assert.deepEqual(refillWhen(ref - 1, null, ref), { kind: "due" })
  })
})


test("a brief gap sent by an older document is still ignored by pool notes", () => {
  const credits = structuredClone(golden)
  credits.unlinked = []
  credits.meter!.gaps = [{ fromEpoch: NOW - 300, toEpoch: NOW - 1, reason: "shutdown" }]
  assert.equal(poolNotes(credits, NOW).some((note) => note.text.includes("not counting")), false)
  credits.meter!.gaps[0]!.fromEpoch--
  assert.equal(poolNotes(credits, NOW).some((note) => note.text.includes("not counting")), true)
})

describe("the OpenAI API credit: the same card in OpenAI's words", () => {
  test("the degraded document carries it beside the Claude credit, naming its provider", () => {
    assert.equal(openAI.provider, "openai-api")
    assert.equal(openAI.title, "Monthly OpenAI API Credit")
    assert.equal(degraded.provider, undefined)
    // The happy-path document lists no OpenAI organization, so it has no key at all.
    assert.equal("openaiApiCredits" in summary, false)
  })

  test("its words", () => {
    const { shortOrganization: _short, ...words } = OPENAI_COPY
    assert.deepEqual(words, {
      heading: "Monthly OpenAI API Credit",
      readingNoun: "API Platform reading",
      readingLink: "Enter API Platform reading in Quota Cache",
      organizationNoun: "OpenAI organization",
      foot: "Credits, refill dates and API Platform readings are set in Quota Cache",
      prices: "OpenAI's list prices",
      notCounted:
        "Built-in tool calls, storage and the 10% regional-processing uplift are not counted; complimentary data-sharing tokens are counted as if billed.",
    })
    for (const [field, text] of Object.entries(words)) assert.doesNotMatch(text, /Console|Anthropic|Claude/, field)
  })

  test("the Claude credit keeps the words it always had", () => {
    const { shortOrganization: short, ...words } = CLAUDE_COPY
    assert.equal(short, shortOrganization)
    assert.deepEqual(words, {
      heading: "Monthly API Credit",
      readingNoun: "Console reading",
      readingLink: "Enter Console reading in Quota Cache",
      organizationNoun: "Console organization",
      foot: "Credits, refill dates and Console readings are set in Quota Cache",
      prices: "Anthropic's list prices",
      notCounted: "",
    })
    assert.deepEqual(poolNotes(degraded, NOW, sharedIssues(degraded.accounts), CLAUDE_COPY), poolNotes(degraded, NOW))
  })

  test("an organization is named by its slug: a long one by its first nine and last four characters", () => {
    assert.equal(OPENAI_COPY.shortOrganization("user-AbCdEfGhIjKlMnOpQrStUvWx"), "user-AbCd…UvWx")
    assert.equal(OPENAI_COPY.shortOrganization("user-ZyXwVuTsRqPoNmLkJiHgFeDc"), "user-ZyXw…FeDc")
    // Sixteen characters or fewer are shown whole, case and all.
    assert.equal(OPENAI_COPY.shortOrganization("acme-x1wegt"), "acme-x1wegt")
    assert.equal(OPENAI_COPY.shortOrganization("Acme-Corp-x1wegt"), "Acme-Corp-x1wegt")
    assert.equal(OPENAI_COPY.shortOrganization("Acme-Corp-x1wegt7"), "Acme-Corp…egt7")
  })

  test("the pool names the organization OpenAI's responses named that nothing in Quota Cache does", () => {
    assert.deepEqual(poolNotes(openAI, NOW, sharedIssues(openAI.accounts), OPENAI_COPY), [
      { text: "counts 2 of 3 accounts · Side project is left out: it is not counted yet", tone: "warn" },
      {
        text: "CPA sent traffic from OpenAI organization user-ZyXw…FeDc (7 requests, last {age} ago), which no organization in Quota Cache names. If it is yours, add it on Quota Cache's page.",
        tone: "warn",
        since: openAI.unlinked[0]!.lastSeenEpoch,
      },
    ])
  })

  test("its rows earn no cache-write line: every write is priced at the one rate Quota Cache uses for OpenAI", () => {
    assert.equal(openAI.pricing.cacheWrites, "30m")
    for (const item of openAI.accounts) {
      assert.equal(item.cacheWriteExtraText, "", item.label)
      assert.ok(creditNotes(item).every((note) => !note.text.includes("Cache writes")), item.label)
    }
  })

  test("an organization OpenAI refused is out, dated by its refusal, and asks for a reading", () => {
    const business = account(openAI, "Business")
    assert.equal(business.state, "out")
    assert.deepEqual(creditNotes(business), [
      { text: business.issue, tone: "bad", at: business.refusals.lastAtEpoch!, link: "reading" },
    ])
    assert.doesNotMatch(business.issue, /Console|Anthropic/)
  })

  test("nothing on it is editable here either", () => {
    assert.deepEqual(openAI.editing, { available: false, reason: "quotaCache" })
    for (const item of openAI.accounts) {
      assert.equal(item.settings.editable, false, item.label)
      assert.equal(editsInQuotaCache(item), true, item.label)
    }
  })
})

describe("the Google Cloud credit: the same card in Google's words, granted each month on top of what is left", () => {
  const words = grantWords(google)
  /** A UTC day, as the card prints one, kept plain for the assertions. */
  const day = (epoch: number) => new Date(epoch * 1000).toISOString().slice(0, 10)

  test("the degraded document carries it beside the other two, naming its provider and its grant model", () => {
    assert.equal(google.provider, "google-cloud")
    assert.equal(google.title, "Google Cloud Credit")
    assert.equal(google.grantModel, "stacking")
    assert.equal(degraded.grantModel, undefined)
    assert.equal(openAI.grantModel, undefined)
    // The happy-path document lists no billing account, so it has no key at all.
    assert.equal("googleCloudCredits" in summary, false)
  })

  test("its words", () => {
    const { shortOrganization: short, ...copy } = GOOGLE_COPY
    assert.equal(short, shortOrganization)
    assert.deepEqual(copy, {
      heading: "Google Cloud Credit",
      readingNoun: "AI Studio reading",
      readingLink: "Enter AI Studio reading in Quota Cache",
      organizationNoun: "Google key",
      foot: "Credits, grant dates and AI Studio readings are set in Quota Cache",
      prices: "the Gemini API's list prices",
      notCounted:
        "Grounding, context-cache storage and anything else the billing account pays for outside CPA are not counted; Vertex AI is counted but not priced.",
      unlinked: "which no billing account in Quota Cache lists. If it is yours, assign it on Quota Cache's page.",
      unlinkedNoun: "key",
    })
    for (const [field, text] of Object.entries(copy)) assert.doesNotMatch(text, /Console|Anthropic|Claude|OpenAI|refill|organization/, field)
    // A key is CPA's auth index, 16 hex digits, named by its first and last
    // four, and called a key as Quota Cache's page calls it.
    assert.equal(GOOGLE_COPY.shortOrganization("c0ffee00000000ff"), "c0ff…00ff")
  })

  test("its grants stack: no refill, no cycle, no monthly credit to be used of", () => {
    assert.equal(words, STACKING_WORDS)
    assert.equal(grantWords(degraded), REFILL_WORDS)
    assert.equal(grantWords(openAI), REFILL_WORDS)
    assert.deepEqual(STACKING_WORDS, {
      stacking: true,
      date: "grant date",
      gainTitle: "added at the next grant",
      heads: { left: "Left of available (est.)", used: "Used (est.)", next: "Next grant" },
      next: "next grant",
      nextTitle: "Next grant",
      today: "granted today",
      usedOf: "available",
      overOf: "available",
    })
    const said = JSON.stringify(STACKING_WORDS)
    assert.doesNotMatch(said, /refill|cycle|monthly/i)
    // The refilled credits keep the words the card has always used.
    assert.deepEqual(REFILL_WORDS, {
      stacking: false,
      date: "refill date",
      gainTitle: "back at the next refill",
      heads: { left: "Left of monthly credit (est.)", used: "Used this cycle (est.)", next: "Credit refills" },
      next: "refills",
      nextTitle: "Next refill",
      today: "refilled today",
      usedOf: "this cycle",
      overOf: "credit",
    })
  })

  test("what is left is of what was available after the latest grant, never of the monthly grant", () => {
    assert.equal(poolOf(google.pool, words), "$1,415.75")
    assert.equal(google.pool.monthlyCreditText, "$250.00")
    assert.equal(poolOf(degraded.pool, grantWords(degraded)), degraded.pool.monthlyCreditText)
    assert.deepEqual(creditFigures(account(google, "Ultra 20x")), {
      left: "$714.55",
      leftMark: "",
      of: "$732.75",
      leftAlone: false,
      used: "$18.20",
      usedMark: "",
      usedWord: "used",
      past: "",
    })
    // A bound on what is left, never on what was used, and spend past what was
    // available.
    assert.deepEqual(
      [creditFigures(account(google, "Ultra 5x")).leftMark, creditFigures(account(google, "Ultra 5x")).of, creditFigures(account(google, "Ultra 5x")).usedMark],
      ["≤", "$480.00", ""],
    )
    assert.deepEqual(creditFigures(account(google, "Pro")), {
      left: "$0.00",
      leftMark: "",
      of: "$3.00",
      leftAlone: false,
      used: "$3.00",
      usedMark: "",
      usedWord: "used",
      past: "$4.50",
    })
  })

  test("the mark for a value entered in Quota Cache is on the grant date, not on what was available", () => {
    const day = (epoch: number) => `day ${epoch}`
    const ultra = account(google, "Ultra 20x")
    assert.equal(ultra.monthlyCreditSource, "dashboard")
    // What was available is Quota Cache's sum of the reading and the grants:
    // nobody entered it, and the monthly grant it is not is not on the row.
    assert.equal(creditFigureTitle(ultra, day), null)
    assert.equal(setHereTitles(ultra, day).refill, "Entered in Quota Cache.")
    // A refilled credit's figure is its monthly credit, and keeps its mark.
    assert.equal(creditFigureTitle(account(golden, "alpha"), day), "Entered in Quota Cache.")
    assert.equal(creditFigureTitle(account(degraded, "india"), day), null)
  })

  test("the next grant adds to what is left, and with it never draws past the whole bar", () => {
    const refill = google.pool.nextRefill!
    assert.equal(refill.gainText, "$100.00")
    assert.ok(refill.gainFraction >= 0)
    // The bar's two stretches, what is left and what the grant adds, shrink
    // in proportion when they pass its width, which would draw less left than
    // there is. The grant adds $100.00 and $25.30 was used: it fills the bar.
    assert.ok(google.pool.remainingFraction + refill.gainFraction <= 1)
    assert.equal(refill.gainPercent, 2)
    assert.equal(google.pool.fullAtEpoch, null)
  })

  test("in the bar's place: the date it lacks is a grant date, a reading it lacks, or a key", () => {
    assert.deepEqual(creditBar(account(google, "Old reading"), words), { kind: "none", text: "enter a reading" })
    assert.deepEqual(creditBar(account(google, "No keys"), words), { kind: "none", text: "no key assigned" })
    assert.deepEqual(creditBar(account(google, "Pending"), words), { kind: "none", text: "waiting for the meter" })
    const unset = patched(google, "Old reading", { dataIssues: ["needsCredit", "needsRefillDate", "needsReading"] })
    assert.deepEqual(creditBar(unset, words), { kind: "none", text: "set credit and grant date" })
    assert.deepEqual(creditBar(patched(google, "Old reading", { dataIssues: ["needsRefillDate"] }), words), {
      kind: "none",
      text: "set the grant date",
    })
    // The refilled credits' words are unchanged.
    assert.deepEqual(creditBar(unset), { kind: "none", text: "set credit and refill date" })
  })

  test("spend past the credit before a later grant is past: the bar, the chip and the pool line keep what Quota Cache worked out", () => {
    // A reading of $50.00, $82.50 spent before the next $100.00 grant, so
    // $32.50 past the credit and billed to the Prepay balance, then $15.00
    // since: $85.00 left of the $100.00 available, ok.
    const healthy = patched(google, "Ultra 20x", {
      available: 100,
      availableText: "$100.00",
      left: 85,
      leftText: "$85.00",
      used: 15,
      usedText: "$15.00",
      overage: 32.5,
      overageText: "$32.50",
      remainingFraction: 0.85,
      remainingPercent: 85,
      level: "ok",
      lowerBound: false,
      dataIssues: ["overCredit"],
    })
    assert.equal(pastCredit(healthy), false)
    assert.deepEqual(creditBar(healthy, words), { kind: "bar", fraction: 0.85, level: "ok", empty: "" })
    assert.equal(creditLevel(healthy), null)
    assert.deepEqual(creditFlags([healthy], google.meter, () => ""), [])
    // What went past the credit is still said, beside what was used.
    assert.equal(creditFigures(healthy).past, "$32.50")
    // With nothing left, it is past the credit now: Pro, in the golden.
    const pro = account(google, "Pro")
    assert.equal(pastCredit(pro), true)
    assert.deepEqual(creditBar(pro, words), { kind: "bar", fraction: 0, level: "critical", empty: "over" })
    assert.deepEqual(creditLevel(pro), { figure: "", word: "past credit", tone: "low" })
    // A refilled credit has nothing left while it has an overage, and is past it.
    const over = patched(golden, "alpha", { overage: 40.1, overageText: "$40.10", left: 0, dataIssues: ["overCredit"] })
    assert.equal(pastCredit(over), true)
  })

  test("a $0 monthly grant still leaves what the reading held, drawn as any other", () => {
    const zero = patched(google, "Ultra 20x", { monthlyCredit: 0, monthlyCreditText: "$0.00", dataIssues: ["zeroCredit"], issue: "" })
    assert.deepEqual(creditBar(zero, words), { kind: "bar", fraction: zero.remainingFraction, level: "ok", empty: "" })
    assert.equal(creditFigures(zero).of, "$732.75")
    // Without what was available, as on the refilled credits, it is no credit this month.
    const { available: _available, availableText: _availableText, ...refilled } = zero
    assert.deepEqual(creditBar(refilled), { kind: "none", text: "no credit this month" })
  })

  test("the pool names what it leaves out, and a key nothing in Quota Cache lists, in Google's words", () => {
    assert.deepEqual(poolNotes(google, NOW, sharedIssues(google.accounts), GOOGLE_COPY), [
      { text: "counts 4 of 7 accounts · Old reading, No keys and Pending are left out", tone: "warn" },
      {
        text: "CPA sent traffic from Google key c0ff…00ff (4 requests, last {age} ago), which no billing account in Quota Cache lists. If it is yours, assign it on Quota Cache's page.",
        tone: "warn",
        since: google.unlinked[0]!.lastSeenEpoch,
      },
    ])
    // One left out says why, in the grant's words and the reading's.
    const only = (label: string) => {
      const accounts = google.accounts.filter((item) => item.counted || item.label === label)
      assert.equal(accounts.length, 5)
      return { ...google, accounts, pool: { ...google.pool, accountCount: 5, missingCount: 1 } }
    }
    const oldReading = only("Old reading")
    assert.equal(poolNotes(only("Old reading"), NOW, [], GOOGLE_COPY)[0]!.text, "counts 4 of 5 accounts · Old reading is left out: enter its AI Studio reading")
    assert.equal(poolNotes(only("No keys"), NOW, [], GOOGLE_COPY)[0]!.text, "counts 4 of 5 accounts · No keys is left out: no key is assigned to it")
    const rekeyed = oldReading.accounts.map((item) =>
      item.label === "Old reading" ? { ...item, settings: { ...item.settings, readingUnusedReason: "credentialsChanged" } } : item,
    )
    assert.equal(
      poolNotes({ ...oldReading, accounts: rekeyed }, NOW, [], GOOGLE_COPY)[0]!.text,
      "counts 4 of 5 accounts · Old reading is left out: its keys changed after its AI Studio reading, so enter a new one",
    )
    const undated = { ...oldReading, accounts: oldReading.accounts.map((item) => (item.label === "Old reading" ? { ...item, dataIssues: ["needsRefillDate"] } : item)) }
    assert.equal(poolNotes(undated, NOW, [], GOOGLE_COPY)[0]!.text, "counts 4 of 5 accounts · Old reading is left out: set its grant date")
  })

  test("past three unlinked keys, the rest are counted as keys", () => {
    const one = google.unlinked[0]!
    const many = (count: number) => ({
      ...google,
      unlinked: Array.from({ length: count }, (_, n) => ({ ...one, organizationId: `c0ffee000000000${n}` })),
    })
    const texts = (count: number) => poolNotes(many(count), NOW, [], GOOGLE_COPY).map((note) => note.text)
    assert.equal(texts(5).length, 5)
    assert.match(texts(5)[1]!, /^CPA sent traffic from Google key c0ff…0000 /)
    assert.equal(texts(5)[4], "and 2 more keys")
    assert.equal(texts(4)[4], "and 1 more key")
  })

  test("the bar's hover rolls the AI Studio reading forward through each grant", () => {
    assert.equal(
      basisText(account(google, "Ultra 20x"), GOOGLE_COPY, day, day),
      "From your AI Studio reading of $640.25 on 2026-08-18, rolled forward: ≈ $25.70 spent since, and each grant added when it arrives, at most 12 held",
    )
    assert.deepEqual(creditBasis(account(google, "Ultra 20x")), {
      kind: "reading",
      remainingText: "$640.25",
      atEpoch: 1787066400,
      spentSinceText: "$25.70",
      grants: true,
    })
  })

  test("the hover adds grants only where Quota Cache added one: a monthly credit above $0, a grant date, and a grant since the reading", () => {
    const ultra = account(google, "Ultra 20x")
    const plain = "From your AI Studio reading of $640.25 on 2026-08-18, less ≈ $25.70 since"
    // A monthly credit of $0 adds nothing, whatever the grant date.
    const zero = patched(google, "Ultra 20x", { monthlyCredit: 0, monthlyCreditText: "$0.00", dataIssues: ["zeroCredit"] })
    assert.equal(basisText(zero, GOOGLE_COPY, day, day), plain)
    // Without a grant date there is no cycle, and Quota Cache adds no grant;
    // the row's sentence asks for the date.
    const undated = patched(google, "Ultra 20x", { cycleStartEpoch: null, renewsAtEpoch: null, renewsInSeconds: null, dataIssues: ["needsRefillDate"] })
    assert.equal(basisText(undated, GOOGLE_COPY, day, day), plain)
    // A reading taken since the latest grant has none after it yet.
    const recent = patched(google, "Ultra 20x", { reading: { ...ultra.reading!, atEpoch: ultra.cycleStartEpoch! + 3600 } })
    assert.equal("grants" in creditBasis(recent)!, false)
    // A reading at the grant instant itself: that grant is the reading's.
    const atGrant = patched(google, "Ultra 20x", { reading: { ...ultra.reading!, atEpoch: ultra.cycleStartEpoch! } })
    assert.equal("grants" in creditBasis(atGrant)!, false)
  })

  test("its lines: a billing account whose Prepay balance is empty, dated; one with no reading or no key links to Quota Cache, the keyless one to where keys are assigned", () => {
    const prepay = account(google, "Prepay")
    assert.equal(prepay.state, "ok")
    assert.deepEqual(creditNotes(prepay), [{ text: prepay.issue, tone: "bad", at: prepay.refusals.lastAtEpoch! }])
    // Its requests fail: a red chip beside its name, without a figure, since
    // what is left still stands.
    assert.deepEqual(creditLevel(prepay), { figure: "", word: "Prepay empty", tone: "bad" })
    const old = account(google, "Old reading")
    assert.equal(wantsReading(old), true)
    assert.deepEqual(creditNotes(old), [{ text: old.issue, tone: "warn", link: "reading" }])
    const keyless = account(google, "No keys")
    assert.deepEqual(creditNotes(keyless), [{ text: keyless.issue, tone: "warn", link: "keys" }])
    for (const item of google.accounts) assert.doesNotMatch(item.issue, /Console|Anthropic|OpenAI|API Platform/, item.label)
  })

  test("the shut card names a billing account whose Prepay balance is empty, in red, as it names one that is out", () => {
    const flags = creditFlags(google.accounts, google.meter, () => "")
    assert.deepEqual(
      flags.map((flag) => [flag.name, flag.figure, flag.word, flag.tone]),
      [
        ["Ultra 5x", "", "incomplete", "low"],
        ["Pro", "", "past credit", "low"],
        ["Prepay", "", "Prepay empty", "critical"],
        ["Old reading", "", "not set", "low"],
      ],
    )
    // Two of them are two chips, each named: a level is never counted.
    const two = google.accounts.map((item) => (item.label === "Ultra 20x" ? { ...item, dataIssues: ["prepayEmpty"] } : item))
    assert.deepEqual(
      creditFlags(two, google.meter, () => "")
        .filter((flag) => flag.word === "Prepay empty")
        .map((flag) => flag.name),
      ["Ultra 20x", "Prepay"],
    )
  })

  test("its rows earn no cache-write line, and nothing on it is editable here", () => {
    assert.equal(google.pricing.cacheWrites, "5m")
    assert.deepEqual(google.editing, { available: false, reason: "quotaCache" })
    for (const item of google.accounts) {
      assert.equal(item.cacheWriteExtraText, "", item.label)
      assert.ok(creditNotes(item).every((note) => !note.text.includes("Cache writes")), item.label)
      assert.equal(item.settings.editable, false, item.label)
      assert.equal(editsInQuotaCache(item), true, item.label)
    }
  })

  test("its spend is CPA traffic's: no cost report covers it", () => {
    assert.equal(costReportThrough(google.accounts), null)
    assert.equal(spendSource(google.accounts, day), "Estimated from CPA traffic")
    assert.equal(
      spendFoot(google.accounts, GOOGLE_COPY, "Dec 24, 2026", day),
      "spend is estimated from CPA traffic at the Gemini API's list prices of Dec 24, 2026",
    )
  })
})

describe("OpenAI's cost report: where the card's spend through its last settled day comes from", () => {
  const day = (epoch: number) => new Date(epoch * 1000).toISOString().slice(0, 10)
  const SEP_9 = Date.UTC(2026, 8, 9) / 1000
  const report = {
    fromEpoch: account(openAI, "Pro").cycleStartEpoch!,
    throughEpoch: SEP_9,
    spent: 40.1,
    spentText: "$40.10",
    metered: 38.75,
    meteredText: "$38.75",
    matchedBy: "header",
  }
  const pro = patched(openAI, "Pro", { costReport: report })
  const covered = [pro, ...openAI.accounts.filter((item) => item.label !== "Pro")]

  test("without one, the card's words are the ones it always had", () => {
    assert.equal(openAI.costReport, undefined)
    assert.equal(costReportThrough(openAI.accounts), null)
    assert.equal(spendSource(openAI.accounts, day), "Estimated from CPA traffic")
    assert.equal(
      spendFoot(openAI.accounts, OPENAI_COPY, "Dec 24, 2026", day),
      "spend is estimated from CPA traffic at OpenAI's list prices of Dec 24, 2026",
    )
    assert.equal(basisText(account(openAI, "Pro"), OPENAI_COPY, day, day), "Monthly credit $200.00 less ≈ $44.26 metered this cycle")
  })

  test("the part it covers ends at its last whole day, the day before its throughEpoch", () => {
    assert.deepEqual(costReportPart(pro), {
      fromEpoch: report.fromEpoch,
      lastDayEpoch: SEP_9 - 86400,
      spentText: "$40.10",
      meteredText: "$38.75",
    })
    assert.equal(costReportThrough(covered), SEP_9 - 86400)
    // An empty part, and an account it does not cover, give none.
    assert.equal(costReportPart(patched(openAI, "Pro", { costReport: { ...report, throughEpoch: report.fromEpoch } })), null)
    assert.equal(costReportPart(account(openAI, "Business")), null)
  })

  test("the head, the big figure's hover and the foot say the report's days are OpenAI's figure, and the rest is metered", () => {
    assert.equal(spendSource([pro], day), "From OpenAI's cost report through 2026-09-08, the rest metered")
    assert.equal(
      spendFoot([pro], OPENAI_COPY, "Dec 24, 2026", day),
      "spend on the days OpenAI's cost report covers, through 2026-09-08, is its figure, and all other spend is estimated from CPA traffic at OpenAI's list prices of Dec 24, 2026",
    )
  })

  test("with other organizations on the card, they say whose spend the report gives", () => {
    assert.equal(spendSource(covered, day), "From OpenAI's cost report for Pro through 2026-09-08, the rest metered")
    assert.equal(
      spendFoot(covered, OPENAI_COPY, "Dec 24, 2026", day),
      "spend for Pro on the days OpenAI's cost report covers, through 2026-09-08, is its figure, and all other spend is estimated from CPA traffic at OpenAI's list prices of Dec 24, 2026",
    )
  })

  test("what the meter leaves out is said of the metered part once the report covers some of the spend", () => {
    assert.equal(notCountedText(openAI.accounts, OPENAI_COPY), OPENAI_COPY.notCounted)
    assert.match(notCountedText(covered, OPENAI_COPY), /^In the metered part, built-in tool calls, storage and the 10% regional-processing uplift are not counted; /)
    assert.equal(notCountedText([pro], CLAUDE_COPY), "")
  })

  test("the bar's hover says how much of the spend is the report's, and what the meter made of the same days", () => {
    assert.equal(
      basisText(pro, OPENAI_COPY, day, day),
      "Monthly credit $200.00 less ≈ $44.26 this cycle: $40.10 of it from OpenAI's cost report through 2026-09-08, which the meter priced at $38.75, and metered since",
    )
    const read = patched(openAI, "Pro", {
      basis: "reading",
      reading: { remaining: 180, remainingText: "$180.00", atEpoch: report.fromEpoch, enteredAtEpoch: report.fromEpoch, spentSince: 44.26, spentSinceText: "$44.26" },
      costReport: report,
    })
    assert.equal(
      basisText(read, OPENAI_COPY, day, day),
      "From your API Platform reading of $180.00 on 2026-08-28, less ≈ $44.26 since: $40.10 of it from OpenAI's cost report through 2026-09-08, which the meter priced at $38.75, and metered since",
    )
  })

  test("the pool's lines about the meter count only what it covers: nothing inside the report's days, as Quota Cache judges each account", () => {
    const AUG_30 = Date.UTC(2026, 7, 30) / 1000
    const droppedLine = "Quota Cache dropped usage records it could not keep up with, so some spend is missing."
    const card = (item: APICreditAccount, meter: Partial<NonNullable<APICredits["meter"]>>) => ({
      ...openAI,
      accounts: [item],
      unlinked: [],
      meter: { ...openAI.meter!, gaps: [], ...meter },
    })
    const texts = (item: APICreditAccount, meter: Partial<NonNullable<APICredits["meter"]>>) =>
      poolNotes(card(item, meter), NOW, [], OPENAI_COPY).map((note) => note.text)
    const inside = { gaps: [{ fromEpoch: AUG_30 + 3600, toEpoch: AUG_30 + 3 * 3600, reason: "shutdown" }] }
    const past = { gaps: [{ fromEpoch: SEP_9 + 3600, toEpoch: SEP_9 + 3 * 3600, reason: "shutdown" }] }
    // The report gives the days the gap is in: the server raised nothing, and
    // the pool says nothing either.
    assert.deepEqual(texts(pro, inside), [])
    assert.deepEqual(texts(pro, { lastDroppedEpoch: AUG_30 + 3600, dropped: 3 }), [])
    // After the report's last settled day the meter counts, and they touch it.
    assert.deepEqual(texts(pro, past), [GAP_LINE])
    assert.deepEqual(texts(pro, { lastDroppedEpoch: SEP_9 + 3600, dropped: 3 }), [droppedLine])
    // Without the report, the same days are the meter's.
    assert.deepEqual(texts(account(openAI, "Pro"), inside), [GAP_LINE])
    // A reading before the report's first day leaves the meter part of the
    // window ahead of the report's days: a gap that starts there touches it,
    // and so does any dropped record, which may hide an earlier one.
    const reading = { remaining: 180, remainingText: "$180.00", atEpoch: report.fromEpoch - 12 * 3600, enteredAtEpoch: report.fromEpoch, spentSince: 44.26, spentSinceText: "$44.26" }
    const early = patched(openAI, "Pro", { basis: "reading", reading, costReport: report })
    assert.deepEqual(texts(early, inside), [])
    assert.deepEqual(texts(early, { gaps: [{ fromEpoch: report.fromEpoch - 3600, toEpoch: report.fromEpoch + 3600, reason: "shutdown" }] }), [GAP_LINE])
    assert.deepEqual(texts(early, { lastDroppedEpoch: AUG_30 + 3600, dropped: 3 }), [droppedLine])
    // A meter stopped now is a gap whatever the report covers.
    assert.deepEqual(texts(pro, { stoppedAtEpoch: NOW - 3600 }), [GAP_LINE])
  })
})
