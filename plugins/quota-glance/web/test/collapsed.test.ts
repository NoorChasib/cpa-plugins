// Which cards are open: shut by default for everyone, the opened ones kept in
// this browser, and the old list of folded cards dropped on first read so a
// reader who had every card open meets the calmer default too.
//
// src/lib/collapsed.ts reads `globalThis.localStorage` and nothing else, so a
// Map-backed stand-in there is the whole browser it needs. Defined rather than
// assigned: node has a localStorage of its own that wants a file to back it.
//
// Run: make -C plugins/quota-glance web-test

import assert from "node:assert/strict"
import { beforeEach, describe, test } from "node:test"

import { CARD, cardKey, openedKeys, resetListName, setOpened } from "../src/lib/collapsed.ts"

const store = new Map<string, string>()
const storage = {
  getItem: (key: string) => store.get(key) ?? null,
  setItem: (key: string, value: string) => void store.set(key, value),
  removeItem: (key: string) => void store.delete(key),
}
Object.defineProperty(globalThis, "localStorage", { value: storage, configurable: true })

beforeEach(() => store.clear())

describe("opened cards", () => {
  test("every card starts shut", () => {
    assert.deepEqual([...openedKeys()], [])
  })

  test("the old list of folded cards is removed and not read", () => {
    store.set("quota-glance.collapsed", JSON.stringify(["claude:session", "codex:weekly"]))
    assert.deepEqual([...openedKeys()], [])
    assert.equal(store.has("quota-glance.collapsed"), false)
  })

  test("an opened card stays open, and shutting it forgets it", () => {
    const key = cardKey("claude", "weekly")
    assert.deepEqual([...setOpened(key, true)], [key])
    assert.deepEqual([...openedKeys()], [key])
    assert.equal(store.get("quota-glance.opened"), JSON.stringify([key]))
    assert.deepEqual([...setOpened(key, false)], [])
    assert.deepEqual([...openedKeys()], [])
  })

  test("the same row id in two providers is two cards", () => {
    setOpened(cardKey("claude", "session"), true)
    const opened = openedKeys()
    assert.equal(opened.has(cardKey("claude", "session")), true)
    assert.equal(opened.has(cardKey("codex", "session")), false)
  })

  test("the cards that are not windows have keys no row id can take", () => {
    for (const name of Object.values(CARD)) assert.ok(name.startsWith("@"), name)
    setOpened(cardKey("claude", CARD.apiCredits), true)
    assert.equal(openedKeys().has(cardKey("claude", "api-credits")), false)
  })

  test("the OpenAI API credit's card is its own section's, apart from the Claude one", () => {
    const key = cardKey("openai-api", CARD.apiCredits)
    assert.equal(key, "openai-api:@api-credits")
    setOpened(key, true)
    assert.equal(openedKeys().has(cardKey("claude", CARD.apiCredits)), false)
    setOpened(cardKey("claude", CARD.apiCredits), true)
    setOpened(key, false)
    assert.deepEqual([...openedKeys()], ["claude:@api-credits"])
  })

  test("the Google Cloud credit's card is its own section's, apart from the Claude and OpenAI ones and from every Google provider's", () => {
    const key = cardKey("google-cloud", CARD.apiCredits)
    assert.equal(key, "google-cloud:@api-credits")
    // CPA's Google provider ids, each a section of its own when a credential has it.
    for (const provider of ["gemini", "gemini-cli", "gemini-interactions", "vertex", "aistudio", "antigravity"]) {
      assert.notEqual(cardKey(provider, CARD.apiCredits), key, provider)
    }
    setOpened(key, true)
    assert.equal(openedKeys().has(cardKey("claude", CARD.apiCredits)), false)
    assert.equal(openedKeys().has(cardKey("openai-api", CARD.apiCredits)), false)
    setOpened(cardKey("openai-api", CARD.apiCredits), true)
    setOpened(key, false)
    assert.deepEqual([...openedKeys()], ["openai-api:@api-credits"])
  })

  test("a Codex account's list of banked resets is its own, apart from every card and every other account's", () => {
    const names = ["codex-noor@example.com.json", "accounts", "api-credits", "5f2b8c41d09e7a36"].map(resetListName)
    for (const name of names) {
      assert.ok(name.startsWith("@"), name)
      assert.ok(!(Object.values(CARD) as string[]).includes(name), name)
    }
    assert.equal(new Set(names).size, names.length)
    const key = cardKey("codex", resetListName("codex-noor@example.com.json"))
    assert.equal(key, "codex:@resets:codex-noor@example.com.json")
    setOpened(key, true)
    const opened = openedKeys()
    assert.equal(opened.has(key), true)
    assert.equal(opened.has(cardKey("codex", resetListName("codex-other@example.com.json"))), false)
    assert.equal(opened.has(cardKey("codex", CARD.accounts)), false)
    assert.deepEqual([...setOpened(key, false)], [])
  })

  test("an unreadable value reads as nothing opened", () => {
    store.set("quota-glance.opened", "{not json")
    assert.deepEqual([...openedKeys()], [])
    store.set("quota-glance.opened", JSON.stringify({ claude: true }))
    assert.deepEqual([...openedKeys()], [])
    store.set("quota-glance.opened", JSON.stringify(["claude:weekly", 3, null]))
    assert.deepEqual([...openedKeys()], ["claude:weekly"])
  })

  test("failed saves preserve opens and closes until storage works again", (t) => {
    store.set("quota-glance.opened", JSON.stringify(["p:old"]))
    const blocked = t.mock.method(storage, "setItem", () => { throw new Error("quota exceeded") })
    assert.deepEqual([...setOpened("p:old", false)], [])
    assert.deepEqual([...setOpened("p:session", true)], ["p:session"])
    assert.deepEqual([...setOpened("p:weekly", true)], ["p:session", "p:weekly"])
    assert.deepEqual([...openedKeys()], ["p:session", "p:weekly"])
    blocked.mock.restore()
    assert.deepEqual([...setOpened("p:extra", true)], ["p:session", "p:weekly", "p:extra"])
    assert.equal(store.get("quota-glance.opened"), JSON.stringify(["p:session", "p:weekly", "p:extra"]))
    store.set("quota-glance.opened", JSON.stringify(["other:tab"]))
    assert.deepEqual([...setOpened("p:next", true)], ["other:tab", "p:next"])
  })

  test("even document-only state retains just the latest 64 cards", (t) => {
    const blocked = t.mock.method(storage, "setItem", () => { throw new Error("blocked") })
    for (let i = 0; i < 70; i++) setOpened(`p:${i}`, true)
    blocked.mock.restore()
    assert.equal(openedKeys().size, 64)
    assert.equal(openedKeys().has("p:0"), false)
    assert.equal(openedKeys().has("p:6"), true)
    setOpened("p:69", false)
  })

  test("the list is capped, keeping the most recent", () => {
    for (let index = 0; index < 70; index++) setOpened(cardKey("p", `row${index}`), true)
    const opened = openedKeys()
    assert.equal(opened.size, 64)
    assert.equal(opened.has("p:row69"), true)
    assert.equal(opened.has("p:row0"), false)
  })
})
