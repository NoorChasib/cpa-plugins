// The dev fixture route, driven over real HTTP.
//
// It is the only server the page meets in development, so it has to refuse
// the way CPA and the plugin refuse — the page's classifier is keyed on those
// exact answers — and it has to answer every press itself. I13: no spend or
// redeem path is ever passed on, whatever the method, so nothing pressed
// against the dev server can reach the CPA QUOTA_GLANCE_PROXY points at; and
// the same for both retired settings paths, which it answers as the plugin
// now does, 410 settings_moved.
//
// node:http rather than fetch, so no client adds headers of its own: the
// fetch-metadata gate reads exactly the ones a test sends.

import assert from "node:assert/strict"
import { readFileSync } from "node:fs"
import { createServer, type IncomingMessage, request, type Server, type ServerResponse } from "node:http"
import type { AddressInfo } from "node:net"
import { after, before, describe, test } from "node:test"

import { EPOCH_FIELDS, goldenFixtureRoute, PRESS_KINDS, PRESS_PATHS, SETTINGS_PATHS } from "../dev/fixture-route.ts"
import { classifyRefusal, encodeSpendHeader, PLUGIN_ERRORS } from "../src/lib/access.ts"
import { SPENDABLE_KINDS } from "../src/lib/resetKinds.ts"
import type { APICredits, Credential, RowEntry, Summary } from "../src/lib/types.ts"

type Middleware = (req: IncomingMessage, res: ServerResponse, next: () => void) => void

/** A middleware chain like Vite's, ending where Vite's proxy would take over. */
const PASSED_THROUGH = 599

/**
 * One dev server's fixture, over HTTP. Each group of tests gets its own,
 * because the fixture keeps CPA's failure count as CPA does — per address,
 * for the life of the server — and one group's deliberate refusals must not
 * ban the next group's requests.
 */
function serve() {
  const stack: Middleware[] = []
  const warnings: string[] = []
  let server: Server | null = null
  let base = ""
  before(async () => {
    const fakeServer = {
      middlewares: { use: (fn: Middleware) => stack.push(fn) },
      config: { logger: { warn: (message: string) => warnings.push(message) } },
    }
    const hook = goldenFixtureRoute({ pressDelayMs: 0 }).configureServer
    const configure = typeof hook === "function" ? hook : hook?.handler
    assert.ok(configure)
    await configure.call({} as never, fakeServer as never)
    const running = createServer((req, res) => {
      let at = 0
      const next = () => {
        const middleware = stack[at++]
        if (middleware) middleware(req, res, next)
        else {
          res.statusCode = PASSED_THROUGH
          res.end("passed through")
        }
      }
      next()
    })
    await new Promise<void>((resolve) => running.listen(0, "127.0.0.1", resolve))
    server = running
    base = `http://127.0.0.1:${(running.address() as AddressInfo).port}`
  })
  after(() => server?.close())
  const call = (method: string, path: string, headers: Record<string, string> = {}, body?: string) =>
    callServer(base, method, path, headers, body)
  const summary = async (scenario: string, rebase = true) => {
    const path = `${RESOURCE_SUMMARY}?scenario=${scenario}${rebase ? "" : "&rebase=0"}`
    const reply = await call("GET", path, TOKEN)
    assert.equal(reply.status, 200, scenario)
    return JSON.parse(reply.body) as Summary
  }
  return { call, summary, warnings }
}

type Reply = { status: number; headers: IncomingMessage["headers"]; body: string; error?: string }

function callServer(base: string, method: string, path: string, headers: Record<string, string>, body?: string): Promise<Reply> {
  return new Promise((resolve) => {
    const req = request(`${base}${path}`, { method, headers }, (res) => {
      let text = ""
      res.setEncoding("utf8")
      res.on("data", (chunk: string) => (text += chunk))
      res.on("end", () => resolve({ status: res.statusCode ?? 0, headers: res.headers, body: text }))
    })
    req.on("error", (error) => resolve({ status: 0, headers: {}, body: "", error: error.message }))
    if (body !== undefined) req.write(body)
    req.end()
  })
}

const SPEND = "/v0/resource/plugins/quota-glance/spend"
const REDEEM = "/v0/management/plugins/quota-glance/redeem"
const SUMMARY = "/v0/management/plugins/quota-glance/summary"
const RESOURCE_SUMMARY = "/v0/resource/plugins/quota-glance/summary"
const TOKEN = { Authorization: "Bearer dev-token" }

let pressCount = 0
/** A fresh, valid press id. */
const freshId = () => `press-id-${String(++pressCount).padStart(8, "0")}`
const spendHeaders = (body: Record<string, unknown>): Record<string, string> => ({
  ...TOKEN,
  "X-Quota-Glance-Spend": encodeSpendHeader(body as never),
})
/** A press: a Codex one by default; a Claude one names its kind, as the plugin requires. */
const press = (credentialId = "codex-a.json", pressId = freshId(), kind?: string) =>
  kind === undefined
    ? { credentialId, confirmed: true as const, pressId }
    : { credentialId, confirmed: true as const, pressId, kind }
const errorOf = (reply: Reply) => (JSON.parse(reply.body) as { error: string }).error

function assertLocalReply(reply: Reply) {
  assert.notEqual(reply.status, PASSED_THROUGH)
  assert.ok(reply.status > 0, reply.error ?? "no HTTP response")
}

describe("summary dispatch", () => {
  const { call } = serve()
  const key = { Authorization: "Bearer dev" }

  test("only GET serves a summary, after management admission and before the resource token check", async () => {
    for (const [path, headers] of [[SUMMARY, key], [RESOURCE_SUMMARY, TOKEN], [RESOURCE_SUMMARY, {}]] as const) {
      const reply = await call("POST", path, headers)
      assert.deepEqual([reply.status, reply.body], [404, ""])
    }
    const refused = await call("POST", `${SUMMARY}?scenario=cpa-expired`, key)
    assert.equal(refused.status, 401)
    assert.equal(errorOf(refused), "invalid management key")
  })

  test("each GET serves and revalidates locally", async () => {
    for (const [path, headers] of [[SUMMARY, key], [RESOURCE_SUMMARY, TOKEN]] as const) {
      const first = await call("GET", path, headers)
      assert.equal(first.status, 200)
      assert.ok(first.headers.etag)
      const copy = await call("GET", path, { ...headers, "If-None-Match": first.headers.etag })
      assert.deepEqual([copy.status, copy.body], [304, ""])
    }
  })

  test("expiring is a separate numeric parameter", async () => {
    const bad = await call("GET", `${RESOURCE_SUMMARY}?scenario=expiring`, TOKEN)
    assert.equal(bad.status, 404)
    assert.match(bad.body, /\bexpiries\b/)
    assert.doesNotMatch(bad.body.split("try one of")[1]!, /\bexpiring\b/)
    const good = await call("GET", `${RESOURCE_SUMMARY}?expiring=27`, TOKEN)
    assert.equal(good.status, 200)
    assert.equal((JSON.parse(good.body) as Summary).providers[0]!.rows[0]!.aggregate.soonestResetInSeconds, 27)
  })
})

describe("I13: every press path is answered here", () => {
  const { call } = serve()

  for (const path of PRESS_PATHS) {
    for (const method of ["GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS", "HEAD"]) {
      test(`${method} ${path}`, async () => {
        const reply = await call(method, path, { ...TOKEN })
        assertLocalReply(reply)
      })
    }
  }

  test("a query string does not change that", async () => {
    for (const path of PRESS_PATHS) {
      assertLocalReply(await call("POST", `${path}?redeem=reset&scenario=golden`, TOKEN))
    }
  })

  test("everything else is passed on", async () => {
    assert.equal((await call("GET", "/v0/management/config", TOKEN)).status, PASSED_THROUGH)
  })
})

describe("every retired settings path is answered here, 410 settings_moved", () => {
  const { call } = serve()

  for (const path of SETTINGS_PATHS) {
    for (const method of ["GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS", "HEAD"]) {
      test(`${method} ${path}`, async () => {
        const reply = await call(method, path, { ...TOKEN })
        assertLocalReply(reply)
      })
    }
  }

  test("a query string does not change that", async () => {
    for (const path of SETTINGS_PATHS) {
      assertLocalReply(await call("POST", `${path}?save=saved&scenario=degraded`, TOKEN))
    }
  })
})

describe("the retired settings routes", () => {
  const { call } = serve()
  const SAVE = "/v0/resource/plugins/quota-glance/save-settings"
  const CONSOLE = "/v0/management/plugins/quota-glance/settings"
  const KEY = { Authorization: "Bearer dev", "Content-Type": "application/json" }
  const moved = (reply: Reply) => {
    assert.equal(reply.status, 410, reply.body)
    assert.deepEqual(JSON.parse(reply.body), { error: "settings_moved", movedTo: "quota-cache" })
    assert.equal(reply.headers["cache-control"], "no-store")
    // The plugin's own answer, not a gateway's: the page reads it so.
    assert.equal(PLUGIN_ERRORS.has(errorOf(reply)), true)
  }

  test("the token door's GET says where saving moved, whatever it carries and with no password", async () => {
    moved(await call("GET", SAVE))
    moved(await call("GET", SAVE, { ...TOKEN, "X-Quota-Glance-Settings": "not base64url!" }))
    moved(await call("GET", `${SAVE}?scenario=degraded&save=saved`, { Authorization: "Bearer wrong" }))
  })

  test("the console door's POST says so too, after CPA's sign-in", async () => {
    moved(await call("POST", CONSOLE, KEY, JSON.stringify({ kind: "apiCredits", items: [] })))
    moved(await call("POST", CONSOLE, { ...KEY, "Content-Type": "text/plain" }, "anything"))
    const unsigned = await call("POST", CONSOLE, { "Content-Type": "application/json" }, "{}")
    assert.deepEqual([unsigned.status, errorOf(unsigned)], [401, "missing management key"])
  })

  test("CPA dispatches only the registered method on each", async () => {
    for (const method of ["POST", "PUT", "DELETE"]) {
      const reply = await call(method, SAVE, { ...TOKEN })
      assert.deepEqual([reply.status, reply.body], [404, ""], method)
    }
    for (const method of ["GET", "PUT", "DELETE"]) {
      const reply = await call(method, CONSOLE, KEY)
      assert.deepEqual([reply.status, reply.body], [404, ""], method)
    }
  })

  test("nothing a save sent ever reaches the summary", async () => {
    const before = await call("GET", RESOURCE_SUMMARY, TOKEN)
    assert.equal(before.status, 200)
    const id = "org-e79acd97ac88"
    const target = (JSON.parse(before.body) as Summary).apiCredits?.accounts.find((a) => a.id === id)
    assert.equal(target?.settings.monthlyUsd, "250")
    moved(await call("POST", CONSOLE, KEY, JSON.stringify({ kind: "apiCredits", items: [{ id, monthlyUsd: "1" }] })))
    const after = await call("GET", RESOURCE_SUMMARY, TOKEN)
    assert.equal(after.status, 200)
    assert.equal(after.body, before.body)
  })
})

describe("the read-only scenarios", () => {
  const { summary } = serve()

  const assertRowsKept = async (doc: Summary) => {
    const golden = await summary("golden", false)
    const ids = golden.apiCredits!.accounts.map((account) => account.id)
    assert.equal(new Set(ids).size, 5)
    assert.deepEqual(doc.apiCredits!.accounts.map((account) => account.id), ids)
    const renewal = golden.credentials.find((credential) => credential.renewalSetting)
    assert.ok(renewal)
    assert.ok(doc.credentials.some((credential) => credential.id === renewal.id && !credential.renewalSetting))
  }

  test("single-claude counts only the selected healthy credential", async () => {
    const doc = await summary("single-claude", false)
    assert.equal(doc.credentials.length, 1)
    assert.equal(doc.credentials[0]!.status, "ok")
    assert.ok(doc.credentials[0]!.renewalSetting)
    assert.deepEqual(doc.providers, [])
    assert.deepEqual(doc.counters, { credentials: 1, observedOK: 1, observeError: 0 })
  })

  test("every one is read-only, as the plugin serves it from 0.8.0", async () => {
    for (const scenario of ["golden", "degraded", "quota-cache-unreadable", "fallback"]) {
      const doc = await summary(scenario, false)
      assert.equal(doc.apiCredits!.editing.available, false, scenario)
      for (const account of doc.apiCredits!.accounts) assert.equal(account.settings.editable, false, `${scenario}: ${account.id}`)
      for (const credential of doc.credentials) assert.equal(credential.renewalEditable, false, `${scenario}: ${credential.id}`)
    }
  })

  test("a missing meter clears estimates but preserves configured credit and renewal dates", async () => {
    const golden = (await summary("golden", false)).apiCredits!
    const pending = (await summary("no-meter", false)).apiCredits!
    assert.equal(pending.meter, null)
    assert.equal(pending.pool.countedCount, 0)
    assert.equal(pending.accounts.length, 5)
    const configured = (credits: APICredits) => credits.accounts.map((account) => [
      account.id, account.monthlyCredit, account.monthlyCreditSource, account.renewsAtEpoch, account.renewsSource,
    ])
    assert.deepEqual(configured(pending), configured(golden))
    for (const account of pending.accounts) {
      assert.equal(account.state, "pending", account.id)
      assert.equal(account.hasEstimate, false, account.id)
      assert.deepEqual(account.dataIssues, ["meterMissing"], account.id)
    }
  })

  test("Quota Cache unable to read its saved settings: its reason, and nothing entered there applies", async () => {
    const reason = "settingsUnreadable"
    const doc = await summary("quota-cache-unreadable", false)
    await assertRowsKept(doc)
    assert.deepEqual(doc.apiCredits!.editing, { available: false, reason })
    for (const account of doc.apiCredits!.accounts) {
      assert.notEqual(account.monthlyCreditSource, "dashboard", account.label)
      assert.notEqual(account.renewsSource, "dashboard", account.label)
      assert.equal(account.settings.reading, null, account.label)
    }
    assert.ok(doc.apiCredits!.accounts.every((account) => account.settings.notEditableReason === reason))
    assert.ok(doc.credentials.every((credential) => credential.renewalSource !== "dashboard" && !credential.renewalSetting))
  })

  test("without a credit state: every organization listed with the plugin's sentence for the cause", async () => {
    const doc = await summary("fallback", false)
    await assertRowsKept(doc)
    const credits = doc.apiCredits!
    assert.deepEqual(credits.editing, { available: false, reason: "quotaCache" })
    assert.equal(credits.meter, null)
    assert.deepEqual([credits.pool.hasEstimate, credits.pool.countedCount, credits.pool.missingCount], [false, 0, 5])
    for (const account of credits.accounts) {
      assert.deepEqual([account.state, account.counted, account.dataIssues], ["cacheTooOld", false, ["cacheTooOld"]], account.id)
      assert.ok(account.issue.startsWith("Quota Cache is running but no longer publishes API credit figures."), account.issue)
      assert.equal(account.settings.notEditableReason, "quotaCache", account.id)
    }
  })
})

describe("the token door's spend route", () => {
  const { call } = serve()

  test("spends with the password and a well-formed press", async () => {
    const before = Math.floor(Date.now() / 1000)
    const reply = await call("GET", SPEND, spendHeaders(press("claude-a.json", freshId(), "fable")))
    assert.equal(reply.status, 200)
    assert.equal(reply.headers["cache-control"], "no-store")
    const { refreshRequestedAtEpoch, ...rest } = JSON.parse(reply.body) as { refreshRequestedAtEpoch?: unknown }
    assert.deepEqual(rest, {
      provider: "claude",
      kind: "fable",
      outcome: "reset",
      windowsReset: 2,
      remainingCount: 1,
      snapshotPending: true,
      refreshRequested: true,
      cooldown: "cleared",
    })
    assert.ok(typeof refreshRequestedAtEpoch === "number" && refreshRequestedAtEpoch >= before, String(refreshRequestedAtEpoch))
  })

  test("says Quota Cache was asked to refresh after an ending that may have spent, and only then, and when", async () => {
    const refreshOf = async (ending: string) => {
      const answer = JSON.parse((await call("GET", `${SPEND}?redeem=${ending}`, spendHeaders(press()))).body) as {
        refreshRequested?: unknown
        refreshRequestedAtEpoch?: unknown
      }
      return [answer.refreshRequested, typeof answer.refreshRequestedAtEpoch]
    }
    for (const ending of ["reset", "nothing-to-reset", "already-used", "cooldown-unconfirmed", "outcome-unknown"]) {
      assert.deepEqual(await refreshOf(ending), [true, "number"], ending)
    }
    for (const ending of ["refresh-failed", "no-credit", "not-limited", "refused", "rate-limited", "unusable", "window-closed"]) {
      assert.deepEqual(await refreshOf(ending), [false, "undefined"], ending)
    }
  })

  test("answers a second copy of a press from the ledger, byte for byte", async () => {
    const body = press()
    const first = await call("GET", `${SPEND}?redeem=nothing-to-reset`, spendHeaders(body))
    const second = await call("GET", `${SPEND}?redeem=reset`, spendHeaders(body))
    assert.equal(first.headers["x-quota-glance-replayed"], undefined)
    assert.equal(second.headers["x-quota-glance-replayed"], "1")
    assert.equal(second.body, first.body)
  })

  test("a reset reports CPA's cooldown beside it, and only a reset does", async () => {
    const cooldownOf = async (ending: string) =>
      (JSON.parse((await call("GET", `${SPEND}?redeem=${ending}`, spendHeaders(press()))).body) as { cooldown?: string })
        .cooldown
    assert.equal(await cooldownOf("cooldown-failed"), "failed")
    assert.equal(await cooldownOf("cooldown-unsupported"), "unsupported")
    assert.equal(await cooldownOf("cooldown-unconfirmed"), "unconfirmed")
    assert.equal(await cooldownOf("nothing-to-reset"), undefined)
    assert.equal(await cooldownOf("cooldown"), undefined)
  })

  test("a dropped answer is the plugin's reset lost on the way back, and the same press hears it", async () => {
    const body = press()
    const dropped = await call("GET", `${SPEND}?redeem=dropped`, spendHeaders(body))
    assert.equal(dropped.status, 0)
    const again = await call("GET", `${SPEND}?redeem=dropped`, spendHeaders(body))
    assert.equal(again.status, 200)
    assert.equal(again.headers["x-quota-glance-replayed"], "1")
    assert.equal((JSON.parse(again.body) as { outcome: string }).outcome, "reset")
  })

  test("refuses a press id reused for another credential", async () => {
    const id = freshId()
    await call("GET", SPEND, spendHeaders(press("codex-a.json", id)))
    const other = await call("GET", SPEND, spendHeaders(press("codex-b.json", id)))
    assert.equal(other.status, 400)
    assert.equal(errorOf(other), "invalid_request")
  })

  test("refuses a press id reused for another kind, and answers its own kind from the ledger", async () => {
    const id = freshId()
    const fable = await call("GET", SPEND, spendHeaders(press("claude-a.json", id, "fable")))
    assert.equal(fable.status, 200)
    const full = await call("GET", SPEND, spendHeaders(press("claude-a.json", id, "full")))
    assert.equal(full.status, 400)
    assert.equal(errorOf(full), "invalid_request")
    const again = await call("GET", SPEND, spendHeaders(press("claude-a.json", id, "fable")))
    assert.equal(again.headers["x-quota-glance-replayed"], "1")
    assert.equal(again.body, fable.body)
  })

  test("a kind, when present, must be one a press can name", async () => {
    assert.deepEqual([...PRESS_KINDS].sort(), [...SPENDABLE_KINDS].sort())
    for (const kind of ["unknown", "monthly", "", "Full", 3, true, [], {}]) {
      const reply = await call("GET", SPEND, spendHeaders({ ...press("claude-a.json"), kind }))
      assert.equal(reply.status, 400, JSON.stringify(kind))
      assert.equal(errorOf(reply), "invalid_request", JSON.stringify(kind))
    }
    for (const kind of SPENDABLE_KINDS) {
      const reply = await call("GET", SPEND, spendHeaders(press("claude-a.json", freshId(), kind)))
      assert.equal(reply.status, 200, kind)
      assert.equal((JSON.parse(reply.body) as { kind: string }).kind, kind)
    }
  })

  test("a Claude press must name a kind, and a Codex press must not", async () => {
    const claude = await call("GET", SPEND, spendHeaders(press("claude-a.json")))
    assert.equal(claude.status, 400)
    assert.deepEqual(JSON.parse(claude.body), { error: "kind_required", refreshRequested: false })
    const codex = await call("GET", SPEND, spendHeaders(press("codex-a.json", freshId(), "full")))
    assert.equal(codex.status, 409)
    assert.deepEqual(JSON.parse(codex.body), { error: "not_redeemable", refreshRequested: false })
    // A Codex press with no kind spends as it always did, and says so.
    const plain = await call("GET", SPEND, spendHeaders(press("codex-a.json")))
    assert.equal(plain.status, 200)
    assert.equal((JSON.parse(plain.body) as { kind: unknown }).kind, null)
  })

  test("an earlier press of the other kind, unresolved, names its kind and its deadline", async () => {
    const before = Math.floor(Date.now() / 1000)
    for (const [kind, pending] of [["full", "fable"], ["fable", "full"]] as const) {
      const reply = await call("GET", `${SPEND}?redeem=other-kind-unresolved`, spendHeaders(press("claude-a.json", freshId(), kind)))
      assert.equal(reply.status, 409)
      const body = JSON.parse(reply.body) as { error: string; pendingKind: string; retryUntilEpoch: number; refreshRequested: boolean }
      assert.equal(body.error, "other_kind_unresolved")
      assert.equal(body.pendingKind, pending)
      assert.ok(body.retryUntilEpoch >= before + 600)
      assert.equal(body.refreshRequested, false)
    }
  })

  test("refuses a wrong or missing password with a bare 401", async () => {
    for (const headers of [{}, { Authorization: "Bearer wrong" }] as Record<string, string>[]) {
      const reply = await call("GET", SPEND, { ...headers, "X-Quota-Glance-Spend": encodeSpendHeader(press()) })
      assert.equal(reply.status, 401)
      assert.equal(reply.body, "")
      assert.equal(classifyRefusal("token", reply.status, null)?.code, "token_refused")
    }
  })

  test("limits the encoded header even for valid confirmed JSON", async () => {
    for (const [bytes, length, status] of [[3071, 4095, 200], [3072, 4096, 200], [3073, 4098, 400]] as const) {
      const encoded = Buffer.from(JSON.stringify(press()).padEnd(bytes)).toString("base64url")
      assert.equal(encoded.length, length)
      const reply = await call("GET", SPEND, { ...TOKEN, "X-Quota-Glance-Spend": encoded })
      assert.equal(reply.status, status, String(length))
      if (status === 400) assert.equal(errorOf(reply), "invalid_request")
    }
  })

  test("refuses a malformed press, before anything is spent", async () => {
    const cases: [Record<string, string>, string][] = [
      [{ ...TOKEN }, "invalid_request"],
      [{ ...TOKEN, "X-Quota-Glance-Spend": "not base64url!" }, "invalid_request"],
      [{ ...TOKEN, "X-Quota-Glance-Spend": Buffer.from("[1]").toString("base64url") }, "invalid_request"],
      [spendHeaders({ credentialId: "a", confirmed: false, pressId: freshId() }), "confirmation_required"],
      [spendHeaders({ credentialId: "a", confirmed: true }), "invalid_request"],
      [spendHeaders({ credentialId: "a", confirmed: true, pressId: "short" }), "invalid_request"],
      [spendHeaders({ credentialId: "a", confirmed: true, pressId: "has spaces in it ok" }), "invalid_request"],
    ]
    for (const [headers, code] of cases) {
      const reply = await call("GET", SPEND, headers)
      assert.equal(reply.status, 400)
      assert.equal(errorOf(reply), code)
    }
  })

  test("refuses what the browser says did not come from this page, before the password is looked at", async () => {
    const refused: Record<string, string>[] = [
      { "Sec-Fetch-Site": "cross-site" },
      { "Sec-Fetch-Site": "same-site" },
      { "Sec-Fetch-Site": "none" },
      { "Sec-Fetch-Mode": "navigate" },
      { "Sec-Fetch-Dest": "document" },
      { "Sec-Purpose": "prefetch" },
      { Purpose: "prefetch" },
    ]
    for (const headers of refused) {
      const reply = await call("GET", SPEND, { ...headers, "X-Quota-Glance-Spend": encodeSpendHeader(press()) })
      assert.equal(reply.status, 403, JSON.stringify(headers))
      assert.equal(errorOf(reply), "cross_site")
    }
    const page = await call("GET", SPEND, {
      ...spendHeaders(press()),
      "Sec-Fetch-Site": "same-origin",
      "Sec-Fetch-Mode": "same-origin",
      "Sec-Fetch-Dest": "empty",
    })
    assert.equal(page.status, 200)
  })

  test("refuses early data", async () => {
    const reply = await call("GET", SPEND, { ...spendHeaders(press()), "Early-Data": "1" })
    assert.equal(reply.status, 425)
    assert.equal(classifyRefusal("token", 425, errorOf(reply))?.code, "too_early")
  })

  test("is GET only, as CPA dispatches it", async () => {
    for (const method of ["POST", "PUT", "DELETE"]) {
      const reply = await call(method, SPEND, spendHeaders(press()))
      assert.equal(reply.status, 404)
      assert.equal(classifyRefusal("token", 404, null)?.code, "route_missing")
    }
  })

  test("serves every ending the page has copy for", async () => {
    const endings: [string, number, string][] = [
      ["switched-off", 404, "not_found"],
      ["cross-site", 403, "cross_site"],
      ["too-early", 425, "too_early"],
      ["outcome-unknown", 502, "outcome_unknown"],
      ["rate-limited", 502, "provider_rate_limited"],
      ["in-flight", 409, "already_in_flight"],
      ["not-redeemable", 409, "not_redeemable"],
      ["kind-required", 400, "kind_required"],
      ["invalid-kind", 400, "invalid_kind"],
      ["other-kind-unresolved", 409, "other_kind_unresolved"],
    ]
    for (const [ending, status, code] of endings) {
      const reply = await call("GET", `${SPEND}?redeem=${ending}`, spendHeaders(press("claude-a.json", freshId(), "full")))
      assert.equal(reply.status, status, ending)
      assert.equal(errorOf(reply), code, ending)
      assert.equal(PLUGIN_ERRORS.has(code), true, code)
    }
    const gateway = await call("GET", `${SPEND}?redeem=gateway`, spendHeaders(press()))
    assert.equal(gateway.status, 504)
    assert.match(gateway.body, /Gateway/)
  })

  test("the old resource POST is answered as CPA answers it", async () => {
    const post = await call("POST", "/v0/resource/plugins/quota-glance/redeem", { ...TOKEN }, "{}")
    assert.equal(post.status, 404)
    assert.equal(post.body, "")
  })
})

describe("the console door, behind CPA's sign-in", () => {
  const { call } = serve()

  test("CPA refuses a missing key in JSON, in its own words, with its version header", async () => {
    for (const [method, path] of [["GET", SUMMARY], ["POST", REDEEM]]) {
      const reply = await call(method!, path!, { "Content-Type": "application/json" }, method === "POST" ? JSON.stringify(press()) : undefined)
      assert.equal(reply.status, 401)
      assert.equal(reply.headers["x-cpa-version"], "dev")
      assert.equal(errorOf(reply), "missing management key")
      assert.equal(classifyRefusal("console", 401, errorOf(reply))?.code, "console_refused")
    }
  })

  test("CPA's refusals by scenario and ending are the ones the classifier knows", async () => {
    const key = { Authorization: "Bearer dev" }
    const cases: [string, number, string][] = [
      [`${SUMMARY}?scenario=cpa-expired`, 401, "console_refused"],
      [`${SUMMARY}?scenario=cpa-banned`, 403, "ip_banned"],
      [`${SUMMARY}?scenario=cpa-remote-off`, 403, "remote_disabled"],
    ]
    for (const [path, status, code] of cases) {
      const reply = await call("GET", path, key)
      assert.equal(reply.status, status, path)
      assert.equal(classifyRefusal("console", status, errorOf(reply))?.code, code, path)
    }
    for (const [ending, status, code] of [["key-refused", 401, "console_refused"], ["ip-banned", 403, "ip_banned"], ["remote-off", 403, "remote_disabled"]] as const) {
      const reply = await call("POST", `${REDEEM}?redeem=${ending}`, { ...key, "Content-Type": "application/json" }, JSON.stringify(press()))
      assert.equal(reply.status, status, ending)
      assert.equal(classifyRefusal("console", status, errorOf(reply))?.code, code, ending)
    }
    // A clean sign-in clears the count the two refusals above added.
    assert.equal((await call("GET", SUMMARY, key)).status, 200)
  })

  test("the console press boundary counts UTF-8 bytes", async () => {
    const headers = { Authorization: "Bearer dev", "Content-Type": "application/json" }
    for (const character of ["a", "é"]) {
      for (const size of [4096, 4097]) {
        const body = JSON.stringify({ ...press(), note: character.repeat(1800) })
        const padded = body + " ".repeat(size - Buffer.byteLength(body))
        const reply = await call("POST", REDEEM, headers, padded)
        assert.equal(reply.status, size === 4096 ? 200 : 400, `${size} bytes with ${character}`)
        if (size === 4097) assert.equal(errorOf(reply), "invalid_request")
      }
    }
  })

  test("a press with a key spends, and a press id is optional on this door", async () => {
    const headers = { Authorization: "Bearer dev", "Content-Type": "application/json" }
    const withId = await call("POST", REDEEM, headers, JSON.stringify(press("claude-x.json", freshId(), "full")))
    assert.equal(withId.status, 200)
    assert.deepEqual(
      (({ provider, kind }) => ({ provider, kind }))(JSON.parse(withId.body) as { provider: string; kind: string }),
      { provider: "claude", kind: "full" },
    )
    // The console door reads the same press, kind and all.
    const unnamed = await call("POST", REDEEM, headers, JSON.stringify({ credentialId: "claude-x.json", confirmed: true }))
    assert.equal(errorOf(unnamed), "kind_required")
    const odd = await call("POST", REDEEM, headers, JSON.stringify({ credentialId: "claude-x.json", confirmed: true, kind: "unknown" }))
    assert.equal(odd.status, 400)
    assert.equal(errorOf(odd), "invalid_request")
    const without = await call("POST", REDEEM, headers, JSON.stringify({ credentialId: "codex-a.json", confirmed: true }))
    assert.equal(without.status, 200)
    const form = await call("POST", REDEEM, { ...headers, "Content-Type": "application/x-www-form-urlencoded" }, "a=b")
    assert.equal(form.status, 415)
  })

  test("the password and the console key each open only their own tree", async () => {
    assert.equal((await call("GET", RESOURCE_SUMMARY, TOKEN)).status, 200)
    assert.equal((await call("GET", RESOURCE_SUMMARY, { Authorization: "Bearer dev" })).status, 401)
    assert.equal((await call("GET", `${RESOURCE_SUMMARY}?scenario=token-refused`, TOKEN)).status, 401)
    assert.equal((await call("GET", `${SUMMARY}?scenario=token-refused`, { Authorization: "Bearer dev" })).status, 200)
  })

})

describe("CPA's ban, as the fixture keeps it", () => {
  const { call, warnings } = serve()

  test("five counted failures ban the address, as CPA does", async () => {
    for (let i = 0; i < 5; i++) assert.equal((await call("GET", SUMMARY)).status, 401)
    const banned = await call("GET", SUMMARY, { Authorization: "Bearer dev" })
    assert.equal(banned.status, 403)
    assert.match(errorOf(banned), /^IP banned due to too many failed attempts\. Try again in (29m59s|30m0s)$/)
    assert.equal(classifyRefusal("console", 403, errorOf(banned))?.code, "ip_banned")
    assert.ok(warnings.some((line) => line.includes("ban this address")))
    // The token door is the plugin's own, and CPA's ban never reaches it.
    assert.equal((await call("GET", SPEND, spendHeaders(press()))).status, 200)
  })
})

describe("the weekly-spent scenario", () => {
  const { summary } = serve()

  test("holds every Claude account out of the session, and adds up as a real document does", async () => {
    const { providers, generatedAtEpoch: built } = await summary("weekly-spent")
    const claude = providers.find((provider) => provider.id === "claude")
    assert.ok(claude)
    const row = (rowId: string) => {
      const found = claude.rows.find((candidate) => candidate.rowId === rowId)
      assert.ok(found, rowId)
      return found
    }

    // The sums checkPoolAddsUp in pool_test.go holds the server to, so the
    // hand-patched document cannot drift from what the server would send.
    for (const { rowId, aggregate, entries } of claude.rows) {
      const sum = (share: (entry: RowEntry) => number | undefined) =>
        entries.reduce((total, entry) => total + (share(entry) ?? 0), 0)
      assert.equal(aggregate.memberCount + aggregate.excludedCount, claude.credentialCount, rowId)
      assert.ok(Math.abs(sum((entry) => entry.poolShare) - aggregate.remainingFraction) < 1e-9, rowId)
      assert.ok(Math.abs(sum((entry) => entry.recoveryShare) - (aggregate.projectedGainFraction ?? 0)) < 1e-9, rowId)
      assert.equal(entries.filter((entry) => entry.heldOut === true).length, aggregate.heldOutCount ?? 0, rowId)
    }

    const session = row("session")
    assert.equal(session.aggregate.soonestResetAtEpoch, built + 93600)
    assert.equal(session.aggregate.soonestResetInSeconds, 93600)
    assert.equal(session.aggregate.fullAtEpoch, built + 442800)
    assert.equal(session.aggregate.fullInSeconds, 442800)
    assert.equal(session.aggregate.projectedGainFraction, 1)
    assert.equal(session.aggregate.projectedGainPercent, 100)
    assert.equal(session.aggregate.returningAccountCount, 1)
    assert.equal(session.aggregate.subtext, "+100% when sierra becomes available in 1d 2h")
    assert.deepEqual(session.entries.filter((entry) => entry.resetsNext).map((entry) => entry.credentialId), ["claude-sierra@example.com.json"])
    for (const entry of session.entries) {
      assert.equal(entry.recoveryKind, entry.resetsNext ? "weekly" : undefined)
      assert.equal(entry.recoveryShare, entry.resetsNext ? 1 : 0)
    }
    assert.equal(session.aggregate.memberCount, 0)
    assert.equal(session.aggregate.heldOutCount, 5)
    assert.equal(session.aggregate.remainingPercent, 0)
    assert.ok(session.entries.filter((entry) => entry.hasReading).every((entry) => entry.heldOut === true))
    assert.equal(row("weekly").aggregate.remainingPercent, 0)
    assert.equal(row("weekly_fable").aggregate.remainingPercent, 0)
  })
})

describe("rebasing", () => {
  const { summary } = serve()
  const golden = (name: string): unknown =>
    JSON.parse(readFileSync(new URL(`../../testdata/golden/${name}.json`, import.meta.url), "utf8"))

  /** Every key ending in Epoch, anywhere in the document. */
  const epochKeys = (value: unknown, into = new Set<string>()): Set<string> => {
    if (Array.isArray(value)) for (const item of value) epochKeys(item, into)
    else if (value && typeof value === "object") {
      for (const [key, item] of Object.entries(value)) {
        if (key.endsWith("Epoch")) into.add(key)
        epochKeys(item, into)
      }
    }
    return into
  }

  // A name missing from EPOCH_FIELDS fails nothing else: the field is simply
  // left at the fixture's frozen instant, and its countdown reads long past.
  test("moves every epoch field either golden document carries", () => {
    for (const name of ["summary", "summary-degraded"]) {
      for (const key of epochKeys(golden(name))) assert.ok(EPOCH_FIELDS.has(key), `${name}: ${key} is not rebased`)
    }
  })

  test("moves each positive epoch by the document offset and preserves everything else", async () => {
    function shifted(value: unknown, delta: number): unknown {
      if (Array.isArray(value)) return value.map((v) => shifted(v, delta))
      if (!value || typeof value !== "object") return value
      return Object.fromEntries(Object.entries(value).map(([key, v]) => [
        key,
        key.endsWith("Epoch") && typeof v === "number" && v > 0 ? v + delta : shifted(v, delta),
      ]))
    }
    for (const scenario of [
      "golden",
      "degraded",
      "weekly-spent",
      "api-states",
      "meter-stopped",
      "first-day",
      "no-meter",
      "quota-cache-unreadable",
      "fallback",
      "single-claude",
      "holds",
      "kinds",
      "kinds-unreported",
      "expiries",
      "cost-report",
    ]) {
      const moved = await summary(scenario)
      for (const key of epochKeys(moved)) assert.ok(EPOCH_FIELDS.has(key), `${scenario}: ${key} is not rebased`)
      const frozen = await summary(scenario, false)
      const offset = moved.generatedAtEpoch - frozen.generatedAtEpoch
      assert.notEqual(offset, 0)
      assert.deepEqual(moved, shifted(frozen, offset), scenario)
    }
  })

  test("keeps every API credit countdown in step with its instant", async () => {
    for (const scenario of ["golden", "degraded"]) {
      const doc = await summary(scenario)
      const credits = doc.apiCredits as APICredits
      assert.ok(credits, scenario)
      const now = doc.generatedAtEpoch
      for (const account of credits.accounts) {
        if (account.renewsAtEpoch === null) continue
        assert.equal(now + (account.renewsInSeconds ?? 0), account.renewsAtEpoch, account.id)
      }
      const { nextRefill, fullAtEpoch, fullInSeconds } = credits.pool
      assert.ok(nextRefill && fullAtEpoch !== null, scenario)
      assert.equal(now + nextRefill.refillInSeconds, nextRefill.refillAtEpoch)
      assert.equal(now + (fullInSeconds ?? 0), fullAtEpoch)
    }
  })

  // The key is the one the row's own deadline has, so the walk above cannot
  // tell an entry left behind from one moved: this compares them.
  test("moves each Codex reset's own deadline with the row's", async () => {
    for (const scenario of ["golden", "degraded", "expiries"]) {
      const frozen = await summary(scenario, false)
      const moved = await summary(scenario)
      const offset = moved.generatedAtEpoch - frozen.generatedAtEpoch
      assert.ok(offset > 0, scenario)
      let listed = 0
      for (const [index, credential] of frozen.credentials.entries()) {
        const before = credential.resetCredits?.expiries ?? []
        const after = moved.credentials[index]!.resetCredits?.expiries ?? []
        assert.deepEqual(
          after,
          before.map((entry) => ({ ...entry, expiresAtEpoch: entry.expiresAtEpoch + offset })),
          `${scenario}: ${credential.id}`,
        )
        listed += before.length
      }
      assert.ok(listed > 0, `${scenario} dates no reset on its own`)
    }
  })
})

describe("banked resets by kind, in the scenarios", () => {
  const { call, summary } = serve()
  const claudeHolding = (doc: Summary): Credential[] =>
    doc.credentials.filter((one) => one.provider === "claude" && one.resetCredits !== null)

  test("the golden scenario has an account holding a full and a Fable reset, and one holding a kind the page cannot name", async () => {
    const doc = await summary("golden")
    const kindsOf = (one: Credential) => (one.resetCredits?.kinds ?? []).map((entry) => entry.kind)
    assert.ok(claudeHolding(doc).some((one) => kindsOf(one).includes("full") && kindsOf(one).includes("fable")))
    assert.ok(claudeHolding(doc).some((one) => kindsOf(one).includes("unknown")))
  })

  // The golden documents are the plugin's, and may hold a Claude account
  // whose kinds Quota Cache did not report — an empty list — which is a state
  // the page has to show too. Anything else must add up.
  test("every Claude inventory is as the plugin publishes it: kinds summing to the total, a top level never redeemable", async () => {
    for (const scenario of ["golden", "degraded", "holds", "kinds"]) {
      const doc = await summary(scenario)
      for (const one of claudeHolding(doc)) {
        const credits = one.resetCredits!
        assert.equal(credits.redeemable, false, `${scenario}: ${one.id}`)
        assert.ok(Array.isArray(credits.kinds), `${scenario}: ${one.id}`)
        const kinds = credits.kinds
        if (kinds.length === 0) continue
        assert.equal(
          kinds.reduce((sum, entry) => sum + entry.availableCount, 0),
          credits.availableCount,
          `${scenario}: ${one.id}`,
        )
        assert.deepEqual(
          kinds.map((entry) => entry.kind),
          [...new Set(kinds.map((entry) => entry.kind))],
          `${scenario}: ${one.id}`,
        )
        for (const entry of kinds) {
          if (entry.kind === "unknown") assert.equal(entry.redeemable, false, `${scenario}: ${one.id}`)
        }
      }
    }
  })

  test("holds shows all four reasons and accepts the unheld opaque Claude ID on both paths", async () => {
    const doc = await summary("holds")
    const all = claudeHolding(doc)
    assert.deepEqual(all.map((one) => one.id), [
      "claude-sierra@example.com.json", "claude-agency@example.com.json", "claude-charlie@example.com.json",
      "claude-noor@example.com.json", "5f2b8c41d09e7a36",
    ])
    const expected = ["notLimited", "cooldown", "paused", "ineligible", ""]
    for (const [i, one] of all.entries()) {
      const resets = one.resetCredits!
      assert.equal(resets.kinds?.length, 1)
      const kind = resets.kinds![0]!
      assert.equal(kind.kind, i % 2 === 0 ? "full" : "fable")
      assert.equal(kind.redeemable, true)
      for (const part of [resets, kind]) {
        assert.equal(part.hold, expected[i])
        assert.equal(part.holdUntilEpoch, i === 1 ? doc.generatedAtEpoch + 12000 : null)
      }
    }
    const action = () => press(all[4]!.id, freshId(), "full")
    for (const reply of [
      await call("GET", SPEND, spendHeaders(action())),
      await call("POST", REDEEM, { Authorization: "Bearer dev", "Content-Type": "application/json" }, JSON.stringify(action())),
    ]) {
      assert.equal(reply.status, 200)
      const { provider, kind, outcome } = JSON.parse(reply.body)
      assert.deepEqual([provider, kind, outcome], ["claude", "full", "reset"])
    }
  })

  test("the scenarios built here always say which kind each reset is", async () => {
    for (const scenario of ["holds", "kinds"]) {
      for (const one of claudeHolding(await summary(scenario))) {
        assert.ok((one.resetCredits!.kinds ?? []).length > 0, `${scenario}: ${one.id}`)
      }
    }
  })

  test("Codex carries no kinds", async () => {
    for (const scenario of ["golden", "degraded"]) {
      const doc = await summary(scenario)
      for (const one of doc.credentials.filter((c) => c.provider === "codex" && c.resetCredits)) {
        assert.deepEqual(one.resetCredits!.kinds, [], `${scenario}: ${one.id}`)
      }
    }
  })

  test("the kinds scenario holds every kind, and a dialog's plural", async () => {
    const doc = await summary("kinds")
    const accounts = claudeHolding(doc)
    const complete = accounts.find((one) => [...SPENDABLE_KINDS, "unknown"].every(
      (kind) => one.resetCredits!.kinds?.some((entry) => entry.kind === kind),
    ))
    assert.ok(complete)
    const plural = accounts.find((one) => one.id !== complete.id &&
      one.resetCredits!.kinds?.some((entry) => entry.kind === "full") &&
      one.resetCredits!.kinds.some((entry) => entry.kind === "fable" && entry.availableCount > 1))
    assert.ok(plural)
    for (const one of [complete, plural]) {
      const resets = one.resetCredits!
      const first = Math.min(...resets.kinds!.map((kind) => kind.expiresInSeconds ?? Infinity))
      assert.equal(resets.expiresInSeconds, first)
      assert.equal(resets.expiresAtEpoch, doc.generatedAtEpoch + first)
    }
  })

  test("the kinds-unreported scenario is a Quota Cache older than the kinds: counts and nothing to spend", async () => {
    const doc = await summary("kinds-unreported")
    assert.ok(claudeHolding(doc).length > 0)
    for (const one of claudeHolding(doc)) {
      assert.deepEqual(one.resetCredits!.kinds, [], one.id)
      assert.equal(one.resetCredits!.redeemable, false, one.id)
      assert.ok(one.resetCredits!.availableCount >= 1, one.id)
    }
  })
})

describe("each Codex reset's own deadline, in the scenarios", () => {
  const { summary } = serve()
  const codexHolding = (doc: Summary): Credential[] =>
    doc.credentials.filter((one) => one.provider === "codex" && one.resetCredits !== null)

  // What the plugin promises of `expiries` (docs/summary-contract.md), held
  // to every inventory the dev server hands the page, so a scenario patched
  // here cannot show the page a list the plugin would never send.
  test("every inventory lists them as the plugin does", async () => {
    for (const scenario of ["golden", "degraded", "holds", "kinds", "kinds-unreported", "expiries"]) {
      const doc = await summary(scenario)
      for (const one of doc.credentials) {
        const credits = one.resetCredits
        if (!credits) continue
        const where = `${scenario}: ${one.id}`
        const expiries = credits.expiries
        assert.ok(Array.isArray(expiries), where)
        if (one.provider === "claude") assert.deepEqual(expiries, [], where)
        assert.ok(expiries.length <= credits.availableCount, where)
        for (const [index, entry] of expiries.entries()) {
          assert.equal(entry.expiresAtEpoch - doc.generatedAtEpoch, entry.expiresInSeconds, where)
          if (index > 0) assert.ok(expiries[index - 1]!.expiresAtEpoch <= entry.expiresAtEpoch, where)
        }
        // The headline is the first entry still ahead of the build; any before
        // it lapsed after Quota Cache's poll. Null when every one has passed.
        if (expiries.length > 0) {
          const live = expiries.find((entry) => entry.expiresAtEpoch > doc.generatedAtEpoch)
          assert.equal(credits.expiresAtEpoch, live?.expiresAtEpoch ?? null, where)
        }
      }
    }
  })

  test("the golden scenarios date several Codex resets: every one in golden, and some in degraded", async () => {
    const dated = async (scenario: string) =>
      codexHolding(await summary(scenario)).map((one) => [
        one.resetCredits!.availableCount,
        one.resetCredits!.expiries!.length,
      ])
    assert.ok((await dated("golden")).some(([count, listed]) => count! >= 2 && listed === count))
    assert.ok((await dated("degraded")).some(([count, listed]) => listed! >= 1 && listed! < count!))
  })

  test("the expiries scenario puts every line on screen: lapsed, inside a week, at one instant, and undated", async () => {
    const holding = codexHolding(await summary("expiries"))
    assert.ok(holding.length > 0)
    for (const one of holding) {
      const credits = one.resetCredits!
      const expiries = credits.expiries!
      const at = expiries.map((entry) => entry.expiresAtEpoch)
      assert.ok(expiries.length >= 2, one.id)
      assert.ok(expiries.length < credits.availableCount, `${one.id} leaves none undated`)
      assert.ok(expiries[0]!.expiresInSeconds < 0, `${one.id} has none lapsed since the poll`)
      const live = expiries.filter((entry) => entry.expiresInSeconds > 0)
      assert.ok(live[0]!.expiresInSeconds <= 7 * 86400, `${one.id} has none inside a week`)
      assert.equal(credits.expiresAtEpoch, live[0]!.expiresAtEpoch, `${one.id} heads with the lapsed one`)
      assert.ok(expiries.slice(1).some((entry) => entry.expiresInSeconds > 7 * 86400), one.id)
      assert.ok(new Set(at).size < at.length, `${one.id} has no two at one instant`)
      assert.equal(credits.redeemable, true, one.id)
      assert.deepEqual(credits.kinds, [], one.id)
    }
  })
})
