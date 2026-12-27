/// <reference lib="dom" />
import assert from "node:assert/strict"
import { test } from "node:test"

import { captureTokenFromURL, clear, read, refuse, refused, temporary, write } from "../src/lib/token.ts"

test("the current page keeps a password that storage would not accept", async () => {
  let saved: string | null = null
  let denied = true
  let address = "https://example.invalid/app?token=from-link&mode=compact#section"
  const target = new EventTarget()
  let changes = 0
  target.addEventListener("quota-glance:access", () => changes++)
  Object.defineProperty(globalThis, "window", { configurable: true, value: Object.assign(target, {
    location: { href: address },
    history: { replaceState: (_state: unknown, _title: string, url: string) => { address = url } },
    localStorage: {
      getItem: () => saved,
      setItem: (key: string, value: string) => {
        assert.equal(key, "quota-glance.token")
        if (denied) throw new Error("quota exceeded")
        saved = value
      },
      removeItem: () => {
        if (denied) throw new Error("storage disabled")
        saved = null
      },
    },
  }) })
  try {
    captureTokenFromURL()
    assert.equal(address, "/app?mode=compact#section")
    assert.equal(read(), "from-link")
    assert.equal(temporary(), true)
    saved = "previous"
    refuse("from-link")
    write("  new  ")
    assert.equal(read(), "new")
    assert.equal(refused(), null)
    clear()
    assert.equal(read(), null)
    denied = false
    write("  persisted  ")
    assert.equal(saved, "persisted")
    assert.equal(temporary(), false)
    saved = "changed-in-another-tab"
    assert.equal(read(), saved)
    clear()
    assert.equal(saved, null)
    await Promise.resolve()
    assert.equal(changes, 6)
  } finally {
    await Promise.resolve()
    Reflect.deleteProperty(globalThis, "window")
  }
})
