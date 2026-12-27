import assert from 'node:assert/strict'
import {readFileSync} from 'node:fs'
import {test} from 'node:test'
import vm from 'node:vm'

const script = readFileSync(new URL('../../internal/plugin/pageassets/warmup.js', import.meta.url), 'utf8')
function fixture({session = {key: 'fixture-key'}, refused = null, status = 202} = {}) {
  const elements = new Map()
  const element = () => ({append() {}, replaceChildren() {}, addEventListener(event, handler) { this[event] = handler }})
  const get = id => elements.get(id) || elements.set(id, element()).get(id)
  const calls = []
  let remembered = refused
  let rejected = 0
  const page = {
    root: 'http://fixture', readSession: () => session, refusal: () => remembered,
    node: element, remember: () => (remembered = {reason: 'refused'}), refusedSave: () => rejected++,
    unansweredSave() {}, reload() {}
  }
  const context = vm.createContext({window: {QuotaCachePage: page}, document: {getElementById: get, createTextNode: value => value},
    fetch: async (...args) => { calls.push(args); return {status} }, AbortSignal, Map, Date, Boolean, Object})
  vm.runInContext(script, context)
  const render = (enabled = true, last_error = '') => context.window.QuotaCacheWarmup.render({warmup: {enabled, last_error, model: 'claude-future-model', effort: 'low', hours: '09:00-17:00', timezone: 'UTC', accounts: []}})
  return {get, calls, render, rejected: () => rejected}
}

test('warm-up sends nothing without a session, after a refusal, or while disabled', async () => {
  for (const options of [{session: null}, {refused: {reason: 'refused'}}]) {
    const f = fixture(options); f.render(); await f.get('warm-all').click()
    assert.equal(f.calls.length, 0)
  }
  const f = fixture(); f.render(false); await f.get('warm-all').click()
  assert.equal(f.calls.length, 0)
})

test('Warm all now sends one authenticated management POST from a press', async () => {
  const f = fixture(); f.render()
  assert.equal(f.calls.length, 0)
  assert.match(f.get('warmup-config').textContent, /claude-future-model/)
  await f.get('warm-all').click()
  assert.equal(f.calls.length, 1)
  const [url, options] = f.calls[0]
  assert.equal(url, 'http://fixture/v0/management/plugins/quota-cache/warmup')
  assert.equal(options.method, 'POST')
  assert.equal(options.headers.Authorization, 'Bearer fixture-key')
})

test('a refused warm-up is remembered before any later press', async () => {
  for (const status of [401, 403]) {
    const f = fixture({status}); f.render(); await f.get('warm-all').click(); await f.get('warm-all').click()
    assert.equal(f.calls.length, 1)
    assert.equal(f.rejected(), 1)
  }
})

test('every warm-up code the plugin stores has its own explanation', () => {
  const expected = {
    identity_unknown: 'different credential',
    subscription_login_required: 'no paid Claude subscription',
    account_unavailable: 'disabled, unavailable or no longer listed',
    host_unsupported: 'cannot pin a request',
    runner_unavailable: 'could not start',
    runner_busy: 'still running in CPA',
    outcome_unknown: 'may have succeeded',
    request_failed: 'selected model and effort',
    unconfirmed: 'no session started',
  }
  const codes = Object.keys(expected)
  const rows = []
  const node = (tag, text) => {
    const made = {tag, text, children: [], append(...items) { this.children.push(...items) }}
    if (tag === 'li') rows.push(made)
    return made
  }
  const element = () => ({append() {}, replaceChildren() {}, addEventListener() {}})
  const elements = new Map()
  const page = {root: 'http://fixture', readSession: () => null, refusal: () => null, node, remember() {}, refusedSave() {}, unansweredSave() {}, reload() {}}
  const context = vm.createContext({window: {QuotaCachePage: page}, document: {getElementById: id => elements.get(id) || elements.set(id, element()).get(id), createTextNode: value => value},
    fetch: async () => ({status: 202}), AbortSignal, Map, Date, Boolean, Object})
  vm.runInContext(script, context)
  context.window.QuotaCacheWarmup.render({warmup: {enabled: true, model: 'm', effort: 'low', hours: '00:00-24:00', timezone: 'UTC',
    accounts: codes.map((code, i) => ({auth_index: String(i).padStart(16, '0'), state: 'failed', error: code}))}})
  const shown = new Map()
  for (const row of rows) {
    const spans = row.children.filter(child => child.tag === 'span').map(child => child.text)
    const id = spans.find(value => value.startsWith('Auth index: ')).slice('Auth index: '.length)
    shown.set(id, spans.find(value => !value.startsWith('Auth index: ')))
  }
  assert.equal(shown.size, codes.length)
  for (const [i, code] of codes.entries()) {
    const text = shown.get(String(i).padStart(16, '0'))
    assert.ok(text && text !== 'Warm-up unavailable' && text.includes(expected[code]), code)
  }
})

test('a healthy journal clears only its stale warning and keeps the queue confirmation', async () => {
  const f = fixture()
  f.render(true, 'warmup_journal_full')
  assert.equal(f.get('warm-all').disabled, true)
  assert.match(f.get('warmup-result').textContent, /256.*No prompts/)
  f.render()
  assert.equal(f.get('warmup-result').textContent, '')
  f.render(true, 'warmup_journal_unavailable')
  assert.equal(f.get('warm-all').disabled, true)
  assert.match(f.get('warmup-result').textContent, /No prompts/)
  f.render()
  assert.equal(f.get('warm-all').disabled, false)
  assert.equal(f.get('warmup-result').textContent, '')
  await f.get('warm-all').click()
  f.render()
  assert.match(f.get('warmup-result').textContent, /Queued idle accounts/)
})
