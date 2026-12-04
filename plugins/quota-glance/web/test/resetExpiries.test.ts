// How a Codex row lists each of its banked resets with its own deadline.
//
// The list is a promise about which reset lapses when, beside a button that
// spends one, so it must never show a date nobody reported, more resets than
// the row counts, or an undated reset as if it were not there. These pin how
// the document is read for it, and which line a press spends.
//
// src/lib/resetExpiries.ts has only type imports, so node loads it directly.

import assert from "node:assert/strict"
import { describe, test } from "node:test"

import { expiryList, headlineOf, listsEach, spentNext } from "../src/lib/resetExpiries.ts"
import type { ResetCredits, ResetExpiry } from "../src/lib/types.ts"

const BUILT = 1_789_012_800

function at(inSeconds: number): ResetExpiry {
  return { expiresAtEpoch: BUILT + inSeconds, expiresInSeconds: inSeconds }
}

function credits(count: number, expiries: ResetExpiry[] | undefined): ResetCredits {
  const base: ResetCredits = {
    availableCount: count,
    expiresAtEpoch: expiries?.[0]?.expiresAtEpoch ?? null,
    expiresInSeconds: expiries?.[0]?.expiresInSeconds ?? null,
    redeemable: true,
    hold: "",
    holdUntilEpoch: null,
    kinds: [],
  }
  return expiries === undefined ? base : { ...base, expiries }
}

describe("expiryList: each reset's deadline, read defensively", () => {
  test("every date as sent, soonest first, with nothing undated", () => {
    assert.deepEqual(expiryList(credits(2, [at(100), at(200)])), { dated: [BUILT + 100, BUILT + 200], undated: 0 })
  })

  test("sorted soonest first whatever order they came in", () => {
    assert.deepEqual(expiryList(credits(3, [at(300), at(100), at(200)])).dated, [
      BUILT + 100,
      BUILT + 200,
      BUILT + 300,
    ])
  })

  test("two resets that lapse at one instant are two lines", () => {
    assert.deepEqual(expiryList(credits(3, [at(200), at(100), at(200)])).dated, [
      BUILT + 100,
      BUILT + 200,
      BUILT + 200,
    ])
  })

  test("never more lines than the row counts: the soonest are kept", () => {
    assert.deepEqual(expiryList(credits(2, [at(300), at(100), at(200)])), {
      dated: [BUILT + 100, BUILT + 200],
      undated: 0,
    })
  })

  test("the resets nobody dated are counted, not dropped", () => {
    assert.deepEqual(expiryList(credits(5, [at(100), at(200)])), { dated: [BUILT + 100, BUILT + 200], undated: 3 })
  })

  test("a missing list — a plugin older than 0.14.0 — dates none, and an empty one none either", () => {
    assert.deepEqual(expiryList(credits(3, undefined)), { dated: [], undated: 3 })
    assert.deepEqual(expiryList(credits(3, [])), { dated: [], undated: 3 })
  })

  test("no inventory at all is no resets", () => {
    assert.deepEqual(expiryList(null), { dated: [], undated: 0 })
    assert.deepEqual(expiryList(undefined), { dated: [], undated: 0 })
  })

  test("a list that is not a list dates none", () => {
    for (const raw of [null, "soon", 3, { expiresAtEpoch: BUILT }]) {
      const got = expiryList({ ...credits(2, undefined), expiries: raw } as unknown as ResetCredits)
      assert.deepEqual(got, { dated: [], undated: 2 }, JSON.stringify(raw))
    }
  })

  test("an entry without a finite, positive instant is dropped, and its reset counted as undated", () => {
    const raw = [
      null,
      7,
      "2026-09-24T12:00:00Z",
      {},
      { expiresAtEpoch: null, expiresInSeconds: 100 },
      { expiresAtEpoch: "1789013000" },
      { expiresAtEpoch: Number.NaN },
      { expiresAtEpoch: Number.POSITIVE_INFINITY },
      { expiresAtEpoch: 0 },
      { expiresAtEpoch: -5 },
      at(300),
      // The instant is what the page counts down from; a missing duration
      // beside it is no reason to drop it.
      { expiresAtEpoch: BUILT + 100 },
    ] as unknown as ResetExpiry[]
    assert.deepEqual(expiryList(credits(4, raw)), { dated: [BUILT + 100, BUILT + 300], undated: 2 })
  })

  test("a count that is not a positive number is none, and lists nothing", () => {
    for (const count of [0, -1, Number.NaN, Number.POSITIVE_INFINITY, "3", null]) {
      const got = expiryList({ ...credits(1, [at(100), at(200)]), availableCount: count } as unknown as ResetCredits)
      assert.deepEqual(got, { dated: [], undated: 0 }, String(count))
    }
  })

  test("a fractional count is read down, never up", () => {
    assert.deepEqual(expiryList(credits(2.9, [at(100), at(200), at(300)])), {
      dated: [BUILT + 100, BUILT + 200],
      undated: 0,
    })
  })

  test("the document is not reordered", () => {
    const expiries = [at(300), at(100)]
    expiryList(credits(2, expiries))
    assert.deepEqual(expiries, [at(300), at(100)])
  })
})

describe("listsEach: where a row opens onto its list", () => {
  test("two resets or more, at least one dated", () => {
    assert.equal(listsEach({ dated: [1, 2], undated: 0 }), true)
    assert.equal(listsEach({ dated: [1], undated: 1 }), true)
    assert.equal(listsEach({ dated: [1], undated: 4 }), true)
  })

  test("not one reset, whose deadline is the row's own", () => {
    assert.equal(listsEach({ dated: [1], undated: 0 }), false)
    assert.equal(listsEach({ dated: [], undated: 1 }), false)
  })

  test("not several with no date among them, which the row already says", () => {
    assert.equal(listsEach({ dated: [], undated: 3 }), false)
  })

  test("not an older plugin's inventory, which dates only the soonest", () => {
    assert.equal(listsEach(expiryList(credits(3, undefined))), false)
  })
})

describe("spentNext: the line a press spends", () => {
  const dated = [BUILT + 100, BUILT + 200, BUILT + 200]

  test("the soonest, which the plugin consumes first", () => {
    assert.equal(spentNext(dated, BUILT), 0)
  })

  test("past one that has lapsed since the document was built", () => {
    assert.equal(spentNext(dated, BUILT + 100), 1)
    assert.equal(spentNext(dated, BUILT + 150), 1)
  })

  test("none once every one has lapsed, or with none dated", () => {
    assert.equal(spentNext(dated, BUILT + 200), -1)
    assert.equal(spentNext([], BUILT), -1)
  })
})

describe("headlineOf: the deadline the row heads with", () => {
  const dated = [BUILT - 60, BUILT + 100, BUILT + 9 * 86400]

  test("with no dates, the plugin's soonest as it always was", () => {
    assert.equal(headlineOf({ dated: [], undated: 2 }, BUILT + 100, BUILT), BUILT + 100)
    assert.equal(headlineOf({ dated: [], undated: 3 }, null, BUILT), null)
  })

  test("with dates, the first still ahead of the page's clock, skipping one lapsed since the poll", () => {
    assert.equal(headlineOf({ dated, undated: 0 }, BUILT + 100, BUILT), BUILT + 100)
  })

  test("as the page ticks past the plugin's soonest, the next one, as the used-next line moves", () => {
    const list = { dated, undated: 0 }
    assert.equal(headlineOf(list, BUILT + 100, BUILT + 150), dated[spentNext(dated, BUILT + 150)])
    assert.equal(headlineOf(list, BUILT + 100, BUILT + 150), BUILT + 9 * 86400)
  })

  test("every counted reset dated and lapsed: the last of them, so the row reads expired", () => {
    assert.equal(headlineOf({ dated: [BUILT - 600, BUILT - 60], undated: 0 }, null, BUILT), BUILT - 60)
  })

  test("still none with an undated remainder, which is what is left to spend", () => {
    assert.equal(headlineOf({ dated: [BUILT - 60], undated: 1 }, null, BUILT), null)
  })
})
