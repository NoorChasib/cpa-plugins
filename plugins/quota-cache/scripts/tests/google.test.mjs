// The Google Cloud credit's lane on the page: the Cloud Billing account ID
// and the keys (CPA auth indexes), checked as Quota Cache checks them; the
// batches its two cards send, the credentials op among them; its words,
// which never name Console or API Platform; which of its cards a status
// shows; the keys seen in traffic it offers to assign; the stacking credit's
// wording; and OpenAI's cost report on the OpenAI API credits card.
//
// editor.js is loaded alone, as in openai.test.mjs, into a small stand-in for
// the document. By default the stub page has no session, so nothing it does
// can send a request. A test that needs the batch a press would send gives
// it a session: the editor's one request site then calls the stub fetch,
// which records the request and answers only what the test queued, or never.
//
// Run: node --test plugins/quota-cache/scripts/tests/

import assert from 'node:assert/strict'
import {readFileSync} from 'node:fs'
import {describe, test} from 'node:test'
import vm from 'node:vm'
import {FakeElement, FakeForm, FakeText, editorKey} from './editor-dom.mjs'

const assets = new URL('../../internal/plugin/pageassets/', import.meta.url)
const editorSource = readFileSync(new URL('editor.js', assets), 'utf8')
// The published Google credit state Quota Cache's own tests compute, and the
// OpenAI one, which carries no cost report there.
const golden = JSON.parse(readFileSync(new URL('../../internal/credits/testdata/golden/degraded-states.google-credits.json', import.meta.url), 'utf8'))
const openaiGolden = JSON.parse(readFileSync(new URL('../../internal/credits/testdata/golden/degraded-states.openai-credits.json', import.meta.url), 'utf8'))

// ---------------------------------------------------------------------------
// A document for the editor

const SECTIONS = ['organizations', 'api-credits', 'renewals', 'openai-organizations', 'openai-api-credits', 'google-billing-accounts', 'google-cloud-credits']
const ROOT = 'http://127.0.0.1:8317'

// The page's sections as index.html has them, and the editor loaded against
// a stub page: with no session unless signedIn, when every request is
// recorded and answered from answers, in order, or never.
function loadEditor({signedIn = false, answers = [], clock = Date} = {}) {
  const body = new FakeElement('body')
  const document = {
    body, activeElement: null, hidden: false, documentElement: {style: {setProperty() {}}},
    getElementById: id => body.descendants.find(element => element.id === id) || null, querySelectorAll: selector => body.querySelectorAll(selector),
    createElement: tag => Object.assign(tag === 'form' ? new FakeForm(tag) : new FakeElement(tag), {ownerDocument: document}), createElementNS: (namespace, tag) => Object.assign(new FakeElement(tag), {ownerDocument: document}),
    createTextNode: text => new FakeText(text), addEventListener() {},
  }
  body.ownerDocument = document
  for (const id of SECTIONS) {
    const section = document.createElement('section')
    section.setAttribute('id', id)
    section.hidden = true
    body.append(section)
  }
  const byId = id => document.getElementById(id)
  let hooks = null
  const fetches = []
  const session = {key: 'synthetic-key', base: ROOT}
  const page = {
    root: signedIn ? ROOT : null, readSession: () => (signedIn ? session : null), refusal: () => null, banned: () => false, forget() {}, stores: () => [],
    editingChanged() {}, reload() {}, refusedSave() {}, unansweredSave() {}, remember() {}, unescapeAll: value => value,
    attach(attached) { hooks = attached },
  }
  const fetch = (url, options) => {
    fetches.push({url, body: JSON.parse(options.body), headers: options.headers})
    const answer = answers.shift()
    if (!answer) return new Promise(() => {})
    return Promise.resolve({status: answer.status, json: async () => answer.body, headers: {get: () => null}})
  }
  const context = vm.createContext({
    window: {QuotaCachePage: page, addEventListener() {}}, document, location: {hash: ''}, CSS: {escape: text => text}, HTMLFormElement: FakeForm,
    fetch, setTimeout: () => 0, clearTimeout() {}, AbortSignal: {timeout: () => undefined},
    TextEncoder, Intl, Date: clock, BigInt, Math, JSON, Object, Array, Number, String, RegExp, Set, Map, Promise, console,
  })
  vm.runInContext(editorSource, context)
  assert.ok(hooks && hooks.logic, 'editor.js attaches itself')
  return {hooks, byId, fetches, document}
}
// Lets a save's answer arrive and be drawn.
const settled = () => new Promise(resolve => setImmediate(resolve))

// ---------------------------------------------------------------------------
// The statuses

// A status of a Quota Cache before the Google Cloud credit: no google_* key.
const withoutGoogle = () => ({cache_path: '/data/snapshot.json', credit_state: null, editor: editorKey({max_renewal_items: 32}), openai_credits: null, openai_editor: editorKey()})
// Placeholder keys, as CPA's auth index names them.
const SEEN = 'c0ffee00000000ff'
const KEY_A = '3a2459eb8a461103'
const KEY_B = 'a1d7632fe310da41'
// The Google meter file while no billing account lists a key: watching, with
// one key seen.
const watchingMeter = () => ({schema: 1, since: '2026-12-17T09:00:00Z', started_at: '2026-12-17T09:00:00Z', flushed_at: '2026-12-17T10:00:00Z', received: 6, counted: 0,
  gaps: [], organizations: {}, unlinked: [{organization_id: SEEN, first_seen_at: '2026-12-17T09:30:00Z', last_seen_at: '2026-12-17T09:40:00Z', requests: 4}], auths: {}, auth_ids: {}})
const watching = meter => ({...withoutGoogle(), google_credits: null, google_editor: editorKey(), ...(meter ? {google_meter: meter} : {})})
// The published Google state with its seven billing accounts listed, the
// first with two keys, the second with one, and the golden's one key seen.
function published() {
  const keys = [[KEY_A, KEY_B], ['0123456789abcdef']]
  const items = golden.api_credits.accounts.map((account, i) => ({id: account.id, label: account.label, organization_id: account.organizationId, credentials: keys[i] || []}))
  return {...withoutGoogle(), google_credits: structuredClone(golden), google_editor: editorKey({revision: '12', organizations: {available: true, reason: '', revision: '7', max_items: 16, max_ops: 16, items}})}
}

const L = loadEditor().hooks.logic
const GOOGLE = L.PROVIDERS.google
const orgLimits = {maxItems: 16, maxOps: 16, maxBytes: 4096}

// ---------------------------------------------------------------------------
// The logic

describe('normalizeGoogleBillingAccount, the port of client.NormalizeGoogleBillingAccount', () => {
  // The cases of client/google_test.go's TestNormalizeGoogleBillingAccount,
  // and those where strings.TrimSpace and strings.ToUpper differ from
  // String.prototype.trim and toUpperCase, checked against Go 1.27.
  test('trimmed, upper-cased, and stable', () => {
    for (const [input, want] of [
      ['010101-F0FFF0-10XX01', '010101-F0FFF0-10XX01'], ['010101-f0fff0-10xx01', '010101-F0FFF0-10XX01'], ['  012345-567890-ABCDEF\n', '012345-567890-ABCDEF'],
      ['\t000000-000000-000000 ', '000000-000000-000000'],
      ['\u0085010101-F0FFF0-10XX01\u3000', '010101-F0FFF0-10XX01'], ['\u00a0012345-567890-abcdef\u2029', '012345-567890-ABCDEF'],
      ['01010\u0131-f0fff0-10xx01', '01010I-F0FFF0-10XX01'], ['\u017f12345-567890-ABCDEF', 'S12345-567890-ABCDEF'],
    ]) {
      assert.equal(L.normalizeGoogleBillingAccount(input), want, JSON.stringify(input))
      assert.equal(L.normalizeGoogleBillingAccount(want), want, 'what it returns passes unchanged')
    }
  })

  test('refused', () => {
    for (const bad of ['', '   ', 'billingAccounts/012345-567890-ABCDEF', '012345567890ABCDEF', '012345-567890-ABCDE', '012345-567890-ABCDEFG', '0123456-67890-ABCDEF',
      '012345_567890_ABCDEF', '012345 567890 ABCDEF', '012345-567890-ABCDÉF', '012345-567890-ABC\x00EF', '０12345-567890-ABCDEF', '012345-567890-ABCDEF,012345-567890-ABCDEF',
      // Go trims no byte-order mark, and upper-cases ß and ﬀ to themselves.
      '\ufeff010101-F0FFF0-10XX01', '0123\u00df-567890-ABCDEF', '\ufb00\ufb0012-567890-ABCDEF']) {
      assert.equal(L.normalizeGoogleBillingAccount(bad), null, JSON.stringify(bad))
    }
  })

  test('a key is CPA’s auth index, as client.ValidGoogleCredential reads one', () => {
    for (const [id, want] of [[KEY_A, true], [KEY_B, true], ['0000000000000000', true], ['3A2459EB8A461103', false], ['3a2459eb8a46110', false], ['3a2459eb8a4611030', false],
      [' 3a2459eb8a461103', false], ['3a2459eb8a46110g', false], ['gemini:apikey:5f7c5ed3e021', false], ['', false], [null, false]]) {
      assert.equal(L.validGoogleCredential(id), want, JSON.stringify(id))
    }
    assert.equal(L.MAX_GOOGLE_CREDENTIALS, 16)
  })
})

describe('the billing accounts card’s batches', () => {
  const items = [
    {id: 'gcb-be8f20d6e234', label: 'Ultra 20x', organization_id: '010101-F0FFF0-10XX01', credentials: [KEY_A, KEY_B]},
    {id: 'gcb-a43bbd3a25b9', label: 'Ultra 5x', organization_id: '012345-567890-ABCDEF', credentials: []},
  ]
  const draftWith = extra => ({...L.emptyOrganizationsDraft(), assign: {}, unassign: {}, ...extra})
  const plan = (draft, list = items) => L.organizationsPlan(list, draftWith(draft), '7', orgLimits, L.GOOGLE_RULES)
  const json = value => JSON.parse(JSON.stringify(value))

  test('an add has its own kind, upper-cases the ID, and carries the keys assigned to it', () => {
    const added = plan({add: {label: 'Pro', organizationId: ' 0a1b2c-3d4e5f-6a7b8c '}, assign: {[SEEN]: 'add'}})
    assert.deepEqual(json(added.batch), {kind: 'googleOrganizations', baseRevision: '7', ops: [{op: 'add', label: 'Pro', organizationId: '0A1B2C-3D4E5F-6A7B8C', credentials: [SEEN]}]})
    assert.equal(added.normalized, '0A1B2C-3D4E5F-6A7B8C')
    assert.equal(added.changes, 2, 'the billing account and its key')
    // With no key it is OpenAI's and Claude's shape.
    assert.deepEqual(json(plan({add: {label: 'Pro', organizationId: '0A1B2C-3D4E5F-6A7B8C'}}).batch.ops), [{op: 'add', label: 'Pro', organizationId: '0A1B2C-3D4E5F-6A7B8C'}])
  })

  test('a key assigned to a listed account is a credentials op with its whole sorted list', () => {
    const assigned = plan({assign: {'0000000000000001': 'gcb-be8f20d6e234'}})
    assert.deepEqual(json(assigned.batch.ops), [{op: 'credentials', id: 'gcb-be8f20d6e234', credentials: ['0000000000000001', KEY_A, KEY_B]}])
    assert.deepEqual(json(assigned.refs), [{row: 'gcb-be8f20d6e234', field: 'credentials'}])
    assert.equal(assigned.changes, 1)
    const off = plan({unassign: {'gcb-be8f20d6e234': {[KEY_A]: true}}})
    assert.deepEqual(json(off.batch.ops), [{op: 'credentials', id: 'gcb-be8f20d6e234', credentials: [KEY_B]}])
    const cleared = plan({unassign: {'gcb-be8f20d6e234': {[KEY_A]: true, [KEY_B]: true}}})
    assert.deepEqual(json(cleared.batch.ops), [{op: 'credentials', id: 'gcb-be8f20d6e234', credentials: []}], '[] clears them')
    // Taken off and back is no change.
    assert.equal(plan({unassign: {'gcb-be8f20d6e234': {[KEY_A]: false}}}).batch, null)
  })

  test('the ops come after removes and renames, those that take keys off first', () => {
    const both = plan({rename: {'gcb-a43bbd3a25b9': 'Five'}, assign: {[SEEN]: 'gcb-a43bbd3a25b9'}, unassign: {'gcb-be8f20d6e234': {[KEY_A]: true}}})
    assert.deepEqual(json(both.batch.ops.map(op => op.op + ':' + (op.id || ''))), ['rename:gcb-a43bbd3a25b9', 'credentials:gcb-be8f20d6e234', 'credentials:gcb-a43bbd3a25b9'])
    // A key assigned to an account the draft removes is no change.
    const removed = plan({remove: {'gcb-a43bbd3a25b9': true}, assign: {[SEEN]: 'gcb-a43bbd3a25b9'}})
    assert.deepEqual(json(removed.batch.ops), [{op: 'remove', id: 'gcb-a43bbd3a25b9'}])
    assert.equal(removed.changes, 1)
  })

  test('16 keys at most across every billing account, judged after the draft', () => {
    const many = Array.from({length: 15}, (_, i) => i.toString(16).padStart(16, '0'))
    const full = [{...items[0], credentials: many}, items[1]]
    assert.equal(plan({assign: {[SEEN]: 'gcb-a43bbd3a25b9'}}, full).count, 0, 'the sixteenth fits')
    const over = plan({assign: {[SEEN]: 'gcb-a43bbd3a25b9', 'ffffffffffffffff': 'add'}, add: {label: 'Pro', organizationId: '0A1B2C-3D4E5F-6A7B8C'}}, full)
    assert.equal(over.errors.credentials, '16 keys at most across every billing account. Take one off before assigning another.')
    assert.equal(over.batch, null)
    // Taking one off makes room, and goes first.
    const room = plan({assign: {[SEEN]: 'gcb-a43bbd3a25b9', 'ffffffffffffffff': 'add'}, add: {label: 'Pro', organizationId: '0A1B2C-3D4E5F-6A7B8C'}, unassign: {'gcb-be8f20d6e234': {[many[0]]: true}}}, full)
    assert.equal(room.count, 0)
    assert.deepEqual(json(room.batch.ops.map(op => op.op + ':' + (op.id || op.label))), ['credentials:gcb-be8f20d6e234', 'credentials:gcb-a43bbd3a25b9', 'add:Pro'])
  })

  test('a key another billing account lists, or one that is not an auth index, is refused under the account it is assigned to', () => {
    assert.equal(plan({assign: {[KEY_A]: 'gcb-a43bbd3a25b9'}}).errors['gcb-a43bbd3a25b9:credentials'], 'This key is already assigned to another billing account. Remove it from that one too, and Save moves it here.')
    assert.match(plan({assign: {'not-a-key': 'add'}, add: {label: 'Pro', organizationId: '0A1B2C-3D4E5F-6A7B8C'}}).errors['add:credentials'], /16 lower-case hex digits/)
  })

  // The plugin judges each op against the list the ops before it left, so
  // a key taken off one billing account can join another in the same save,
  // as settings.TestGoogleOrganizationsBatch moves one.
  test('a key taken off one billing account moves to another in one save, taken off first', () => {
    const moved = plan({assign: {[KEY_A]: 'gcb-a43bbd3a25b9'}, unassign: {'gcb-be8f20d6e234': {[KEY_A]: true}}})
    assert.equal(moved.count, 0)
    assert.deepEqual(json(moved.batch.ops), [{op: 'credentials', id: 'gcb-be8f20d6e234', credentials: [KEY_B]}, {op: 'credentials', id: 'gcb-a43bbd3a25b9', credentials: [KEY_A]}])
    assert.equal(moved.changes, 2, 'taken off one and assigned to the other')
    // To the add row: the add, with the key, comes after the op that frees it.
    const added = plan({assign: {[KEY_A]: 'add'}, unassign: {'gcb-be8f20d6e234': {[KEY_A]: true}}, add: {label: 'Pro', organizationId: '0A1B2C-3D4E5F-6A7B8C'}})
    assert.deepEqual(json(added.batch.ops), [{op: 'credentials', id: 'gcb-be8f20d6e234', credentials: [KEY_B]}, {op: 'add', label: 'Pro', organizationId: '0A1B2C-3D4E5F-6A7B8C', credentials: [KEY_A]}])
    // Two billing accounts swapping keys: each takes its key off before
    // either takes the other's, so no op finds a key on two accounts. An
    // account that does both has an op in each run.
    const swapped = plan({assign: {[KEY_A]: 'gcb-a43bbd3a25b9', '0123456789abcdef': 'gcb-be8f20d6e234'}, unassign: {'gcb-be8f20d6e234': {[KEY_A]: true}, 'gcb-a43bbd3a25b9': {'0123456789abcdef': true}}},
      [items[0], {...items[1], credentials: ['0123456789abcdef']}])
    assert.equal(swapped.count, 0)
    assert.deepEqual(json(swapped.batch.ops), [
      {op: 'credentials', id: 'gcb-be8f20d6e234', credentials: [KEY_B]}, {op: 'credentials', id: 'gcb-a43bbd3a25b9', credentials: []},
      {op: 'credentials', id: 'gcb-be8f20d6e234', credentials: ['0123456789abcdef', KEY_B]}, {op: 'credentials', id: 'gcb-a43bbd3a25b9', credentials: [KEY_A]},
    ])
    // At 16 keys in all, a move never passes 16 on the way.
    const many = Array.from({length: 14}, (_, i) => i.toString(16).padStart(16, '0'))
    const full = plan({assign: {[KEY_A]: 'gcb-a43bbd3a25b9'}, unassign: {'gcb-be8f20d6e234': {[KEY_A]: true}}}, [{...items[0], credentials: [KEY_A, KEY_B, ...many]}, items[1]])
    assert.equal(full.count, 0)
    assert.deepEqual(json(full.batch.ops.map(op => op.credentials.length)), [15, 1])
  })

  test('the keys of a billing account the draft removes can be assigned in the same save, after the remove', () => {
    // A mistyped billing account ID: remove it, add the right one, and give
    // the new one its keys.
    const fixed = plan({remove: {'gcb-be8f20d6e234': true}, assign: {[KEY_A]: 'add', [KEY_B]: 'gcb-a43bbd3a25b9'}, add: {label: 'Ultra 20x', organizationId: '010101-F0FFF0-10XX02'}})
    assert.equal(fixed.count, 0, JSON.stringify(fixed.errors))
    assert.deepEqual(json(fixed.batch.ops), [{op: 'remove', id: 'gcb-be8f20d6e234'}, {op: 'credentials', id: 'gcb-a43bbd3a25b9', credentials: [KEY_B]},
      {op: 'add', label: 'Ultra 20x', organizationId: '010101-F0FFF0-10XX02', credentials: [KEY_A]}])
    assert.equal(fixed.changes, 4, 'the remove, the add and two keys')
    // What the draft frees, in list order.
    const draft = draftWith({remove: {'gcb-be8f20d6e234': true}, unassign: {'gcb-a43bbd3a25b9': {'0123456789abcdef': true}}})
    const freed = L.freedKeys([items[0], {...items[1], credentials: ['0123456789abcdef']}], draft)
    assert.deepEqual(freed.map(one => [one.key, one.from.id, one.removing]), [[KEY_A, 'gcb-be8f20d6e234', true], [KEY_B, 'gcb-be8f20d6e234', true], ['0123456789abcdef', 'gcb-a43bbd3a25b9', false]])
    assert.deepEqual(L.freedKeys(items, draftWith({})), [])
  })

  test('a key assigned to the add row needs the add row filled in', () => {
    const empty = plan({assign: {[SEEN]: 'add'}})
    assert.equal(empty.errors['add:label'], 'Enter a label of 1 to 64 letters, numbers, spaces or punctuation.')
    assert.equal(empty.errors['add:organizationId'], L.GOOGLE_RULES.idMessage)
    assert.equal(empty.batch, null)
  })

  test('refusals in billing accounts’ words', () => {
    assert.match(L.GOOGLE_RULES.idMessage, /^Enter the billing account ID as the Google Cloud console shows it: 18 letters and digits in three groups of six, like 010101-F0FFF0-10XX01\.$/)
    assert.equal(plan({add: {label: 'x', organizationId: '010101-f0fff0-10xx01'}}).errors['add:organizationId'], 'This billing account is already listed.')
    assert.equal(plan({add: {label: 'ultra 20X', organizationId: '0A1B2C-3D4E5F-6A7B8C'}}).errors['add:label'], 'Another billing account already has this label.')
    const sixteen = Array.from({length: 16}, (_, i) => ({id: 'gcb-' + i, label: 'b' + i, organization_id: String(i).padStart(6, '0') + '-000000-000000', credentials: []}))
    assert.match(plan({add: {label: 'x', organizationId: '0A1B2C-3D4E5F-6A7B8C'}}, sixteen).errors['add:'], /^16 billing accounts at most\./)
    // Claude's words are unchanged.
    assert.equal(L.organizationsPlan([], {...L.emptyOrganizationsDraft(), add: {label: 'x', organizationId: 'nope'}}, '', orgLimits).errors['add:organizationId'], L.CLAUDE_RULES.idMessage)
  })

  test('after a conflict the add row keeps its keys, and the rest goes', () => {
    const draft = draftWith({rename: {a: 'x'}, assign: {[SEEN]: 'add', [KEY_A]: 'gcb-a43bbd3a25b9'}, unassign: {'gcb-be8f20d6e234': {[KEY_B]: true}}, add: {label: 'Pro', organizationId: 'x'}})
    assert.deepEqual(json(L.organizationsAfterConflict(draft)), {rename: {}, remove: {}, add: {label: 'Pro', organizationId: 'x'}, assign: {[SEEN]: 'add'}, unassign: {}})
    // A key the draft freed from the old list goes too, since what freed it
    // went.
    const moving = draftWith({remove: {'gcb-be8f20d6e234': true}, assign: {[SEEN]: 'add', [KEY_A]: 'add'}, add: {label: 'Pro', organizationId: 'x'}})
    assert.deepEqual(json(L.organizationsAfterConflict(moving, items)), {rename: {}, remove: {}, add: {label: 'Pro', organizationId: 'x'}, assign: {[SEEN]: 'add'}, unassign: {}})
    // A draft that changes an account's keys keeps the list it was made against.
    const before = {revision: '7', items}
    const held = L.organizationsHeld(before, {revision: '8', items}, draftWith({unassign: {'gcb-be8f20d6e234': {[KEY_B]: true}}}))
    assert.deepEqual(json(held), json(before))
    assert.equal(L.organizationsHeld(before, {revision: '8', items}, draftWith({assign: {[SEEN]: 'add'}})), null, 'a key for the add row is judged against the newer list')
    assert.equal(L.organizationsConflictText([], 'billing accounts'), 'Not saved. Another device changed the billing accounts first. The list now shows theirs; check it, then save again.')
    assert.equal(L.organizationsConflictText([]), 'Not saved. Another device changed the organizations first. The list now shows theirs; check it, then save again.')
  })

  test('the plugin’s refusals of keys are said, and land under the keys', () => {
    for (const code of ['invalid_credentials', 'duplicate_credential']) {
      assert.ok(L.OPERATION_CODES.has(code) && L.PLUGIN_CODES.has(code), code)
      const outcome = L.outcomeOf({kind: 'answer', status: 400, body: {error: code, op: 0, field: 'credentials'}})
      assert.deepEqual([outcome.kind, outcome.op, outcome.field], ['operation', 0, 'credentials'])
      assert.equal(outcome.text, L.fieldMessage(code))
    }
    assert.match(L.fieldMessage('invalid_credentials'), /16 lower-case hex digits, and the billing accounts list 16 keys at most in all/)
    assert.match(L.fieldMessage('duplicate_credential'), /^A key belongs to one billing account at most/)
  })

  test('what moving a key and removing a billing account say', () => {
    // A key saved on no billing account is gone from every list, and the
    // Google meter notes it under Seen in traffic again only at its next
    // request (meter.setLinkedLocked marks it dormant).
    assert.equal(L.KEY_LEFT_UNASSIGNED, 'A key saved on no billing account is not counted, and is listed under Seen in traffic again only after its next request through CPA.')
    assert.equal(GOOGLE.orgsEditHelp, 'Save applies every change together, or none of them. A billing account ID cannot be changed: a different ID is a different billing account, so remove this one, add the other, and assign it the keys in the same save. ' +
      'To move a key, remove it from one billing account and assign it to the other before saving, then enter a new AI Studio reading for both: a reading entered before a billing account’s keys changed is not used.')
    assert.equal(L.removeQuestion('Ultra 20x', GOOGLE.sameOrganization) + GOOGLE.removeNote, 'Remove Ultra 20x? Its amounts and readings entered here stay as an orphan you can clear below, and adding the same billing account ID again brings them back. ' +
      'Assign its keys to another billing account before saving to keep counting them. ' + L.KEY_LEFT_UNASSIGNED)
    for (const text of [GOOGLE.orgsEditHelp, GOOGLE.removeNote, L.fieldMessage('duplicate_credential')]) assert.doesNotMatch(text, /and save, then assign|until you assign them again/, text)
  })
})

describe('the Google Cloud credit card’s batches and readings', () => {
  // A grant date of the 18th: the latest grant came at 00:00 UTC today.
  const settings = {editable: true, notEditableReason: '', revision: '6', monthlyUsd: '100', renews: '2026-12-18', reading: null, readingUnusedReason: ''}
  const now = Date.parse('2026-12-18T12:00:00Z') / 1000
  const before = L.localInputValue(now - 16 * 3600)
  const at = L.localInputValue(now - 3600)

  test('the same balance entered again within its minute is a new reading', () => {
    const stored = {remainingUsd: '70.00', atEpoch: now}
    const unused = {...settings, reading: stored, readingUnusedReason: 'credentialsChanged'}
    const account = {id: 'gcb-be8f20d6e234', label: 'Ultra 20x', settings: unused}
    const plan = when => L.creditPlan([account], L.editCredit(L.emptyDraft(), account, account.label, 'reading', {...L.readingEdit(stored, when), amount: '70.00'}),
      when, a => a.settings, {maxItems: 16, maxBytes: 4096}, GOOGLE.creditsKind, GOOGLE.words)
    assert.deepEqual(JSON.parse(JSON.stringify(plan(now + 25).batch.items[0].reading)), {remainingUsd: '70.00', at: '2026-12-18T12:00:25Z'})
    assert.equal(plan(now + 65).batch.items[0].reading.at, '2026-12-18T12:01:00Z')
    assert.equal(L.readingEdit(null, now + 25).at, L.localInputValue(now))
    const saved = {remainingUsd: '70.00', atEpoch: now + 25}
    const change = L.readingEdit(saved, now + 90, true)
    const reopened = L.readingField({...settings, reading: saved}, change, {now: now + 90, words: GOOGLE.words})
    assert.equal(reopened.changed, false)
    assert.equal(reopened.desired.at, '2026-12-18T12:00:25Z')
  })

  test('its own kind, and a reading from before the latest grant is not refused: grants stack', () => {
    const account = {id: 'gcb-be8f20d6e234', label: 'Ultra 20x', settings}
    const draft = L.editCredit(L.emptyDraft(), account, account.label, 'reading', {kind: 'set', amount: '640.25', at: before})
    const google = L.creditPlan([account], draft, now, a => a.settings, {maxItems: 16, maxBytes: 4096}, GOOGLE.creditsKind, GOOGLE.words)
    assert.equal(google.errors, 0)
    assert.equal(google.batch.kind, 'googleCloudCredits')
    assert.deepEqual(JSON.parse(JSON.stringify(google.batch.items[0].reading)), {remainingUsd: '640.25', at: L.rfc3339(now - 16 * 3600)})
    // The same reading against a Claude refill on the 18th is before the
    // refill, and refused.
    const claude = L.creditPlan([account], draft, now, a => a.settings, {maxItems: 16, maxBytes: 4096})
    assert.equal(claude.errors, 1)
    assert.match(L.readingField(settings, {kind: 'set', amount: '1', at: before}, {now, renews: '2026-12-18'}).atError, /^The credit refilled on/)
    assert.equal(L.readingField(settings, {kind: 'set', amount: '1', at: before}, {now, renews: '2026-12-18', words: GOOGLE.words}).atError, null)
  })

  test('a reading on a grant day is still flagged, in AI Studio’s words', () => {
    const onDay = L.readingField(settings, {kind: 'set', amount: '1', at}, {now, renews: '2026-12-18', words: GOOGLE.words})
    assert.equal(onDay.onRefillDay, true)
    assert.equal(onDay.atError, null)
    assert.match(GOOGLE.refillDay, /^Today is a grant day\./)
    assert.equal(L.readingField(settings, {kind: 'set', amount: '', at}, {now, words: GOOGLE.words}).amount.error, 'Enter the amount AI Studio shows.')
    assert.equal(L.readingField(settings, {kind: 'set', amount: 'lots', at}, {now, words: GOOGLE.words}).amount.error, 'Enter the amount AI Studio shows, like 143.20.')
  })

  test('a grant date says when grants arrive, and the last and next grant', () => {
    assert.equal(L.refillRule('2026-08-20', GOOGLE.refillVerb), 'Grants arrive on the 20th of every month at 00:00 UTC')
    assert.equal(L.refillRule('2026-08-31', GOOGLE.refillVerb), 'Grants arrive on the 31st, or on the last day of shorter months.')
    assert.equal(L.cycleText(L.cycleOn('2026-08-20', now), GOOGLE.stacking), 'last grant Nov 20 · next Dec 20')
    // Claude's are unchanged.
    assert.equal(L.refillRule('2026-09-20'), 'Refills on the 20th of every month at 00:00 UTC')
    assert.equal(L.cycleText(L.cycleOn('2026-08-20', now)), 'this cycle Nov 20 – Dec 20')
  })
})

describe('the Google Cloud credit’s words', () => {
  test('no Google word names Console, API Platform, Anthropic, Claude or OpenAI', () => {
    const words = []
    const collect = value => {
      if (typeof value === 'string') words.push(value)
      else if (typeof value === 'function') { words.push(value(true), value(false), value('Dec 24'), value('snapshot.google-organizations.json')) }
      else if (value && typeof value === 'object') Object.values(value).forEach(collect)
    }
    collect(GOOGLE)
    for (const key of ['idMessage', 'duplicateMessage', 'duplicateLabelMessage']) words.push(L.GOOGLE_RULES[key])
    words.push(L.GOOGLE_RULES.tooMany(16))
    for (const text of words.filter(word => typeof word === 'string')) assert.doesNotMatch(text, /Console|API Platform|Anthropic|Claude|OpenAI/, text)
  })

  test('where each value is found', () => {
    assert.equal(GOOGLE.idHelp(true), 'From the Google Cloud console → Billing → My Billing Accounts: 18 characters, like 010101-F0FFF0-10XX01, in any case. It is not a secret.')
    assert.match(GOOGLE.monthlyHelp, /Ultra 20x \$100, Ultra 5x \$40, Pro \$10\.$/)
    assert.match(GOOGLE.refillHelp, /^The monthly anniversary of your first claim, shown in AI Studio Billing/)
    assert.match(GOOGLE.readingHelp, /^From AI Studio → Billing: the promotional credit it says is left\./)
    // The credit is counted in US dollars, whatever the billing account's currency.
    assert.ok(GOOGLE.readingHelp.endsWith(' Enter US dollars: on a billing account in another currency, add up each grant’s Percentage remaining in Cloud console → Billing → Credits times its US dollar amount (one untouched $100 grant is $100.00).'), GOOGLE.readingHelp)
    assert.equal(GOOGLE.readingNoun, 'AI Studio reading')
    assert.equal(GOOGLE.shortId('010101-F0FFF0-10XX01'), '010101-F0FFF0-10XX01', 'an ID is shown whole')
  })

  test('the stacking credit: left of available, and what the next grant adds', () => {
    const doc = golden.api_credits
    const label = id => doc.accounts.find(account => account.id === id).label
    assert.equal(L.poolHint(doc, GOOGLE, label), '≤ $1,390.45 left of $1,415.75 available across 4 billing accounts · next grant Prepay Sep 12 adds $100.00')
    // A bound on what is left; what was used of a stacking credit is none.
    assert.deepEqual([...L.poolTotal(doc.pool, GOOGLE)], ['4 of 7 billing accounts counted:', ' ≈ $25.30 used of $1,415.75 available · ≤ $1,390.45 left · the next grant, Sep 12, adds $100.00'])
    assert.equal(L.creditOf(doc.accounts[0], GOOGLE), '$732.75 available')
    assert.match(GOOGLE.creditsFoot('Dec 24'), /^Each month’s grant is added to what is left, up to 12 grants’ worth: left is out of what was available after the latest grant, and the next grant adds to it\. After a plan change, set the new monthly credit and enter an AI Studio reading after each grant for the next 12 months\./)
    assert.match(GOOGLE.creditsFoot('Dec 24'), /Gemini API’s list prices of Dec 24 \(Standard, Flex and Priority\)\. Vertex AI usage is counted but not priced/)
    // Claude's are unchanged.
    const claude = {pool: {hasEstimate: true, lowerBound: false, leftText: '$10.00', monthlyCreditText: '$20.00', countedCount: 1, usedText: '$10.00', accountCount: 1,
      nextRefill: {accountIds: ['org-a'], refillAtEpoch: Date.parse('2026-12-20T00:00:00Z') / 1000, gainText: '$10.00'}, fullAtEpoch: Date.parse('2026-12-20T00:00:00Z') / 1000}, accounts: []}
    assert.equal(L.poolHint(claude, L.PROVIDERS.claude, () => 'alpha'), '≈ $10.00 left of $20.00 across 1 organization · next refill alpha Dec 20, +$10.00')
    assert.deepEqual([...L.poolTotal(claude.pool, L.PROVIDERS.claude)], ['All 1 organization:', ' ≈ $10.00 used of $20.00 this cycle · ≈ $10.00 left · all refilled by Dec 20'])
    assert.deepEqual([...L.poolTotal({...claude.pool, lowerBound: true}, L.PROVIDERS.claude)], ['All 1 organization:', ' ≥ $10.00 used of $20.00 this cycle · ≤ $10.00 left · all refilled by Dec 20'])
    assert.equal(L.creditOf({monthlyCreditText: '$20.00', availableText: '$99.00'}, L.PROVIDERS.claude), '$20.00')
  })

  test('a row’s pill, and the head while none is counted', () => {
    const [oldReading, noKeys, pending] = golden.api_credits.accounts.slice(4)
    assert.deepEqual([...L.statePill(oldReading, GOOGLE)], ['Needs reading', 'warn'])
    assert.deepEqual([...L.statePill({state: 'needsSettings', dataIssues: ['needsRefillDate', 'needsReading']}, GOOGLE)], ['Needs grant date', 'warn'])
    assert.deepEqual([...L.statePill({state: 'needsSettings', dataIssues: ['needsRefillDate']})], ['Needs refill date', 'warn'], 'Claude’s')
    assert.deepEqual([...L.statePill(noKeys, GOOGLE)], ['Pending', ''])
    // Google refused its requests with 402: counted, ok, and its credit
    // paused, said in red as Quota Glance's chip says it, stale or not.
    const prepay = golden.api_credits.accounts[3]
    assert.equal(prepay.label, 'Prepay')
    assert.deepEqual([prepay.state, prepay.level], ['ok', 'ok'])
    assert.deepEqual([...L.statePill(prepay, GOOGLE)], ['Prepay empty', 'error'])
    assert.deepEqual([...L.statePill({...prepay, state: 'stale'}, GOOGLE)], ['Prepay empty', 'error'])
    assert.deepEqual([...L.statePill({...prepay, dataIssues: []}, GOOGLE)], ['OK', 'ok'])
    assert.equal(L.noneCountedText([oldReading, pending], GOOGLE), '2 billing accounts · none counted yet: set each one’s monthly credit and grant date, and enter an AI Studio reading')
    assert.equal(L.noneCountedText([noKeys], GOOGLE), '1 billing account · none counted yet: set each one’s monthly credit and grant date, and enter an AI Studio reading')
  })

  test('OpenAI’s cost report on an account: the days it covers, its figure and the meter’s', () => {
    const report = {fromEpoch: Date.parse('2026-12-01T00:00:00Z') / 1000, throughEpoch: Date.parse('2026-12-17T00:00:00Z') / 1000, spent: 12.34, spentText: '$12.34', metered: 11.9, meteredText: '$11.90', matchedBy: 'header'}
    assert.equal(L.costReportText(report), 'Dec 1 – Dec 16 (UTC) from OpenAI’s cost report: $12.34, where the meter had $11.90; metered since')
    assert.equal(L.costReportText({...report, throughEpoch: report.fromEpoch + 86400}), 'Dec 1 (UTC) from OpenAI’s cost report: $12.34, where the meter had $11.90; metered since')
    for (const none of [undefined, null, {}, {...report, throughEpoch: report.fromEpoch}]) assert.equal(L.costReportText(none), null)
    // The card's foot: the last day the report gives, the latest of those it
    // covers, then metered.
    assert.equal(L.costReportThrough([{costReport: report}, {costReport: {...report, throughEpoch: report.fromEpoch + 86400}}, {}]), 'Dec 16')
    assert.equal(L.costReportThrough([{}, {costReport: {...report, throughEpoch: report.fromEpoch}}]), '')
    const OPENAI = L.PROVIDERS.openai
    assert.match(OPENAI.creditsFoot('Dec 24', 'Dec 16'), /^Spend on the days OpenAI’s cost report covers, through Dec 16 \(UTC\), is its figure; all other spend is metered from openai-compatibility traffic and priced at OpenAI’s list prices of Dec 24 \(/)
    assert.match(OPENAI.creditsFoot('Dec 24', ''), /^Spend is metered from openai-compatibility traffic and priced at OpenAI’s list prices of Dec 24 \(/)
    assert.equal(OPENAI.creditsFoot('Dec 24'), OPENAI.creditsFoot('Dec 24', ''))
    // With others on the card, it names the ones the report covers.
    assert.match(OPENAI.creditsFoot('Dec 24', 'Dec 16', 'Pro'), /^For Pro, spend on the days OpenAI’s cost report covers, through Dec 16 \(UTC\), is its figure; all other spend is metered from openai-compatibility traffic and priced at /)
    // What the meter leaves out, the report has.
    assert.match(OPENAI.creditsFoot('Dec 24', 'Dec 16'), /\)\. In the metered part, built-in tool calls, storage and the 10% regional-processing uplift are not counted; /)
    assert.match(OPENAI.creditsFoot('Dec 24', ''), /\)\. Built-in tool calls, storage and the 10% regional-processing uplift are not counted; /)
  })
})

describe('seen in traffic', () => {
  test('the keys no billing account lists', () => {
    const state = {api_credits: {unlinked: [{organizationId: SEEN, lastSeenEpoch: 1788991200, requests: 4, reason: 'notConfigured'}, {organizationId: KEY_A, lastSeenEpoch: 1, requests: 1, reason: 'notConfigured'}]}}
    const items = [{organization_id: '010101-F0FFF0-10XX01', credentials: [KEY_A]}]
    assert.deepEqual(JSON.parse(JSON.stringify(L.seenInTraffic(state, null, items, L.keysOf))), [{organizationId: SEEN, requests: 4, lastSeenEpoch: 1788991200}])
    assert.equal(L.seenInTraffic(null, watchingMeter(), [], L.keysOf).length, 1, 'the meter file’s while nothing is published')
    assert.equal(L.seenInTraffic(null, watchingMeter(), [{organization_id: SEEN}]).length, 0, 'OpenAI’s still match an organization')
  })
})

// ---------------------------------------------------------------------------
// The cards

describe('which Google cards a status shows', () => {
  test('a status without the google_* keys shows no Google card', () => {
    const {hooks, byId} = loadEditor()
    hooks.render(withoutGoogle())
    assert.equal(byId('google-billing-accounts').hidden, true)
    assert.equal(byId('google-cloud-credits').hidden, true)
    assert.equal(byId('google-billing-accounts').childNodes.length, 0)
    assert.equal(byId('organizations').hidden, false, 'Claude’s cards are drawn')
  })

  test('watching, with nothing listed: the key seen, offered for a new billing account', () => {
    const {hooks, byId, fetches} = loadEditor()
    hooks.render(watching(watchingMeter()))
    const card = byId('google-billing-accounts')
    assert.equal(card.hidden, false)
    assert.equal(byId('google-cloud-credits').hidden, true, 'nothing published, no orphan, nothing held')
    const text = card.shownText
    for (const want of ['Google billing accounts', GOOGLE.orgsEmpty[0], GOOGLE.orgsEmpty[1], 'Seen in traffic', 'c0ff…00ff', '4 requests', 'last seen', 'Add billing account']) assert.ok(text.includes(want), want)
    assert.ok(!text.includes('Nothing seen yet.'))
    assert.equal(card.querySelector('.seen span.num').getAttribute('title'), SEEN, 'the whole auth index in its title')
    // Add billing account opens the card with the key on its add row, and
    // nothing the page filled in marked to fix.
    card.querySelector('[aria-label="Add billing account for key c0ff…00ff"]').click()
    assert.equal(hooks.editing(), true)
    assert.equal(byId('qc-gcb-org-add-label').value, '')
    assert.equal(byId('qc-gcb-org-add-id').value, '')
    assert.notEqual(byId('qc-gcb-org-add-label').getAttribute('aria-invalid'), 'true')
    assert.notEqual(byId('qc-gcb-org-add-id').getAttribute('aria-invalid'), 'true')
    const add = card.querySelector('.org-add')
    assert.ok(add.textContent.includes('Add a billing account') && add.textContent.includes('c0ff…00ff') && add.textContent.includes('assigning'), add.textContent)
    assert.ok(card.querySelector('.edit-foot').textContent.includes('2 to fix'), 'Save stays held off')
    assert.equal(card.querySelector('select').getAttribute('aria-labelledby'), 'qc-gcb-org-seen-0-key qc-gcb-org-seen-0-to-label')
    assert.equal(card.querySelectorAll('option').find(option => option.value === 'add').getAttribute('selected'), '', 'assigned to the new billing account')
    assert.equal(fetches.length, 0, 'opening a card sends nothing')
  })

  test('watching, with nothing seen yet', () => {
    const {hooks, byId} = loadEditor()
    for (const status of [watching(null), watching({...watchingMeter(), unlinked: []})]) {
      hooks.render(status)
      const text = byId('google-billing-accounts').shownText
      assert.ok(text.includes('Seen in traffic') && text.includes('Nothing seen yet.'), text)
    }
    byId('qc-gcb-orgs-add').click()
    assert.ok(byId('qc-gcb-org-add-id-caps').textContent.includes('My Billing Accounts'))
    assert.ok(byId('google-billing-accounts').textContent.includes('Nothing seen yet.'), 'the part stays while editing')
  })

  test('published: the billing accounts with their keys, the key seen, and the credits in AI Studio’s words', () => {
    const {hooks, byId} = loadEditor()
    hooks.render(published())
    const orgs = byId('google-billing-accounts')
    const text = orgs.shownText
    for (const want of ['7 Cloud Billing accounts · their Google Cloud credit is counted below', 'Billing account ID', 'Keys', 'Ultra 20x', '010101-F0FFF0-10XX01', '3a24…1103', 'a1d7…da41',
      'None assigned', 'Seen in traffic', 'c0ff…00ff', '4 requests', 'Assign', 'Edit billing accounts']) assert.ok(text.includes(want), want)
    assert.ok(orgs.querySelector('[aria-label="Assign key c0ff…00ff"]'))
    const credits = byId('google-cloud-credits')
    assert.equal(credits.hidden, false)
    const shown = credits.shownText
    for (const want of ['Google Cloud credits', '≤ $1,390.45 left of $1,415.75 available across 4 billing accounts · next grant Prepay Sep 12 adds $100.00',
      'Billing account', 'Next grant (UTC)', 'AI Studio reading', '$18.20 of $732.75 available', '≈ $714.55 left', 'Needs reading', 'over 40 days old; not used', 'None yet',
      golden.api_credits.accounts[3].issue, golden.api_credits.accounts[5].issue, 'Saved values for a billing account no longer listed under Google billing accounts: gcb-97f814783f30',
      '4 of 7 billing accounts counted:', 'the next grant, Sep 12, adds $100.00', 'Gemini API’s list prices of Dec 24', 'Quota Glance 0.15.0 or newer shows these figures; Reset Priority does not route on them.']) {
      assert.ok(shown.includes(want), want)
    }
    assert.doesNotMatch(text + shown, /Console|API Platform|this cycle/)
    // The row whose Prepay balance is empty says so in its pill, and the
    // billing account with no key yet shows the monthly credit saved for it.
    const row = label => credits.querySelectorAll('tr').find(tr => tr.textContent.startsWith(label))
    assert.equal(row('Prepay').querySelector('.pill').textContent, 'Prepay empty')
    assert.ok(row('Prepay').querySelector('.pill').getAttribute('class').includes('error'))
    assert.equal(golden.api_credits.accounts[5].monthlyCreditText, '', 'a pending account’s state carries none')
    assert.ok(row('No keys').textContent.includes('$40.00entered here'), row('No keys').textContent)
    assert.ok(credits.querySelector('[aria-label="Enter AI Studio reading for Old reading"]'))
    assert.equal(credits.querySelector('.table-wrap').getAttribute('aria-label'), 'Google Cloud credits by billing account')
  })

  test('a reading entered before the billing account’s keys changed is not used, and a new one is asked for', () => {
    const {hooks, byId} = loadEditor()
    const status = published()
    status.google_credits.api_credits.accounts[4].settings.readingUnusedReason = 'credentialsChanged'
    hooks.render(status)
    const row = byId('google-cloud-credits').querySelectorAll('tr').find(tr => tr.textContent.startsWith('Old reading'))
    assert.ok(row.textContent.includes('$500.00on Jul 20, entered before its keys changed; not used'), row.textContent)
    assert.equal(row.querySelector('.pill').textContent, 'Needs reading')
    assert.ok(row.querySelector('[aria-label="Enter AI Studio reading for Old reading"]'))
  })

  test('an incomplete baseline keeps the saved reading visible and offers a fresh one', () => {
    const {hooks, byId} = loadEditor()
    const status = published()
    status.google_credits.api_credits.accounts[4].settings.readingUnusedReason = 'baselineIncomplete'
    hooks.render(status)
    const row = byId('google-cloud-credits').querySelectorAll('tr').find(tr => tr.textContent.startsWith('Old reading'))
    assert.match(row.textContent, /incomplete usage baseline; not used/)
    assert.ok(row.querySelector('[aria-label="Enter AI Studio reading for Old reading"]'))
  })

  test('the reading shortcut opens one form and focuses only the requested row', () => {
    const {hooks, byId, document, fetches} = loadEditor({signedIn: true})
    const status = published()
    hooks.render(status)
    const card = byId('google-cloud-credits')
    const shortcut = card.querySelector('[aria-label="Enter AI Studio reading for Old reading"]')
    const create = document.createElement
    const focus = []
    let forms = 0
    document.createElement = tag => {
      const element = create(tag)
      if (tag === 'form') forms++
      const original = element.focus.bind(element)
      element.focus = () => { focus.push(element.id); original() }
      return element
    }
    shortcut.click()
    assert.deepEqual(focus, ['qc-gcb-credit-4-amount'])
    assert.equal(forms, 1)
    assert.equal(document.activeElement, byId('qc-gcb-credit-4-amount'))
    assert.ok(byId('qc-gcb-credit-4-at').value)
    shortcut.click()
    assert.equal(forms, 1, 'a second press must not replace an open draft')
    byId('qc-gcb-credits-cancel').click()
    const next = structuredClone(status)
    next.google_credits.api_credits.accounts.splice(4, 1)
    hooks.render(next)
    shortcut.click()
    assert.equal(hooks.editing(), false, 'a removed account must not open the editor')
    byId('qc-gcb-credits-edit').click()
    assert.equal(document.activeElement, byId('qc-gcb-credit-0-monthly'))
    assert.equal(fetches.length, 0)
  })

  test('editing the Google Cloud credits: what to enter under an empty field, and the grant date', () => {
    const {hooks, byId, fetches} = loadEditor()
    hooks.render(published())
    const card = byId('google-cloud-credits')
    card.querySelectorAll('button').find(button => button.textContent === 'Edit credits and dates').click()
    assert.ok(card.querySelector('form'), 'the card opened')
    assert.equal(card.querySelector('form').getAttribute('aria-label'), 'Monthly credits, grant dates and AI Studio readings')
    assert.equal(byId('qc-gcb-credit-6-name').textContent, 'Pending')
    assert.ok(byId('qc-gcb-credit-6-monthly-caps').textContent.includes(GOOGLE.monthlyHelp) && byId('qc-gcb-credit-6-refill-caps').textContent.includes(GOOGLE.refillHelp))
    assert.ok(!byId('qc-gcb-credit-0-monthly-caps').textContent.includes(GOOGLE.monthlyHelp))
    assert.equal(byId('qc-gcb-credit-0-refill-label').textContent, 'Grant date, UTC')
    // Old reading's is too old to use, so it offers a new one, not a change.
    assert.ok(!byId('qc-gcb-credit-4-reading-change') && byId('qc-gcb-credit-4-reading-add') && byId('qc-gcb-credit-4-reading-clear'))
    byId('qc-gcb-credit-5-reading-add').click()
    const amount = byId('qc-gcb-credit-5-amount')
    amount.value = 'lots'
    amount.listeners.input[0]({target: amount})
    assert.ok(byId('qc-gcb-credit-5-reading-caps').textContent.includes('Enter the amount AI Studio shows, like 143.20.'))
    assert.ok(card.textContent.includes('Left in AI Studio') && card.textContent.includes(GOOGLE.readingHelp))
    assert.doesNotMatch(card.textContent, /Console|API Platform/)
    assert.equal(fetches.length, 0)
  })
})

describe('assigning keys', () => {
  test('Assign with several billing accounts opens the card on where to pick one; picking one is a credentials op', async () => {
    const {hooks, byId, fetches, document} = loadEditor({signedIn: true})
    hooks.render(published())
    const card = byId('google-billing-accounts')
    card.querySelector('[aria-label="Assign key c0ff…00ff"]').click()
    const select = byId('qc-gcb-org-seen-0-to')
    assert.equal(document.activeElement, select, 'focus is where one is picked')
    assert.ok(card.querySelector('.edit-foot').textContent.includes('no changes'))
    const options = select.querySelectorAll('option').map(option => option.textContent)
    assert.deepEqual(options, ['Not assigned', ...golden.api_credits.accounts.map(account => account.label), 'A new billing account, below'])
    select.value = 'gcb-a43bbd3a25b9'
    select.listeners.change[0]({target: select})
    assert.equal(document.activeElement, byId('qc-gcb-org-seen-0-to'), 'focus stays on the pick')
    assert.ok(card.querySelector('.edit-foot').textContent.includes('1 change'))
    const row = byId('qc-gcb-org-1-label').parentElement.parentElement.parentElement.parentElement
    assert.ok(row.textContent.includes('0123…cdef') && row.textContent.includes('c0ff…00ff') && row.textContent.includes('assigning'), row.textContent)
    card.querySelector('form').listeners.submit[0]({preventDefault() {}})
    assert.equal(fetches.length, 1)
    assert.equal(fetches[0].url, ROOT + '/v0/management/plugins/quota-cache/settings')
    assert.deepEqual(fetches[0].body, {kind: 'googleOrganizations', baseRevision: '7', ops: [{op: 'credentials', id: 'gcb-a43bbd3a25b9', credentials: ['0123456789abcdef', SEEN]}]})
  })

  test('a key taken off a billing account, and the plugin’s refusal under its keys', async () => {
    const {hooks, byId, fetches} = loadEditor({signedIn: true, answers: [{status: 400, body: {error: 'duplicate_credential', op: 0, field: 'credentials'}}]})
    hooks.render(published())
    const card = byId('google-billing-accounts')
    byId('qc-gcb-orgs-edit').click()
    card.querySelector('[aria-label="Remove key 3a24…1103 from Ultra 20x"]').click()
    assert.ok(card.querySelector('[aria-label="Undo taking key 3a24…1103 off Ultra 20x"]'))
    assert.ok(card.textContent.includes('taking off'))
    card.querySelector('form').listeners.submit[0]({preventDefault() {}})
    assert.deepEqual(fetches[0].body, {kind: 'googleOrganizations', baseRevision: '7', ops: [{op: 'credentials', id: 'gcb-be8f20d6e234', credentials: [KEY_B]}]})
    await settled()
    const keys = card.querySelectorAll('.keys')[0]
    assert.ok(keys.textContent.includes(L.fieldMessage('duplicate_credential')), keys.textContent)
    assert.ok(card.querySelector('.edit-foot').textContent.includes('Not saved. Fix the marked field.'))
  })

  test('a key taken off one billing account is assigned to another where it was taken off, and moves in one save', () => {
    const {hooks, byId, fetches, document} = loadEditor({signedIn: true})
    hooks.render(published())
    const card = byId('google-billing-accounts')
    byId('qc-gcb-orgs-edit').click()
    assert.equal(byId('qc-gcb-org-0-key-0-to'), null, 'a key still listed has Remove, not where it moves')
    card.querySelector('[aria-label="Remove key 3a24…1103 from Ultra 20x"]').click()
    const ultra = () => byId('qc-gcb-org-0-label').parentElement.parentElement.parentElement.parentElement
    // Taken off and not moved, the line says what becomes of it.
    assert.ok(ultra().textContent.includes(L.KEY_LEFT_UNASSIGNED), ultra().textContent)
    const select = byId('qc-gcb-org-0-key-0-to')
    assert.equal(select.getAttribute('aria-labelledby'), 'qc-gcb-org-0-key-0-key qc-gcb-org-0-key-0-to-label')
    const options = select.querySelectorAll('option').map(option => option.textContent)
    assert.deepEqual(options, ['Not assigned', ...golden.api_credits.accounts.slice(1).map(account => account.label), 'A new billing account, below'], 'not the billing account it is taken off')
    select.focus()
    select.value = 'gcb-a43bbd3a25b9'
    select.listeners.change[0]({target: select})
    assert.ok(document.activeElement === byId('qc-gcb-org-0-key-0-to'), 'focus stays on the pick')
    assert.ok(!ultra().textContent.includes(L.KEY_LEFT_UNASSIGNED))
    const five = byId('qc-gcb-org-1-label').parentElement.parentElement.parentElement.parentElement
    assert.ok(five.textContent.includes('3a24…1103') && five.textContent.includes('assigning'), five.textContent)
    assert.ok(card.querySelector('.edit-foot').textContent.includes('2 changes'))
    card.querySelector('form').listeners.submit[0]({preventDefault() {}})
    assert.equal(fetches.length, 1)
    assert.deepEqual(fetches[0].body, {kind: 'googleOrganizations', baseRevision: '7', ops: [
      {op: 'credentials', id: 'gcb-be8f20d6e234', credentials: [KEY_B]}, {op: 'credentials', id: 'gcb-a43bbd3a25b9', credentials: ['0123456789abcdef', KEY_A]}]})
  })

  test('keeping a key again, or its billing account, no longer moves it', () => {
    const {hooks, byId} = loadEditor()
    hooks.render(published())
    const card = byId('google-billing-accounts')
    byId('qc-gcb-orgs-edit').click()
    card.querySelector('[aria-label="Remove key 3a24…1103 from Ultra 20x"]').click()
    const pick = (id, to) => { const select = byId(id); select.value = to; select.listeners.change[0]({target: select}) }
    pick('qc-gcb-org-0-key-0-to', 'gcb-a43bbd3a25b9')
    card.querySelector('[aria-label="Undo taking key 3a24…1103 off Ultra 20x"]').click()
    assert.ok(card.querySelector('.edit-foot').textContent.includes('no changes'), 'the key stays where it was')
    assert.ok(!card.querySelector('[aria-label="Undo assigning key 3a24…1103 to Ultra 5x"]'))
    // A billing account being removed offers each of its keys where it
    // moves, and kept again, keeps them.
    byId('qc-gcb-org-0-remove').click()
    assert.ok(byId('qc-gcb-org-remove-question').textContent.endsWith('Assign its keys to another billing account before saving to keep counting them. ' + L.KEY_LEFT_UNASSIGNED))
    byId('qc-gcb-org-remove').click()
    assert.ok(!card.querySelector('[aria-label="Remove key 3a24…1103 from Ultra 20x"]'))
    pick('qc-gcb-org-0-key-1-to', 'add')
    const add = card.querySelector('.org-add')
    assert.ok(add.textContent.includes('a1d7…da41') && add.textContent.includes('assigning'), add.textContent)
    byId('qc-gcb-org-0-undo').click()
    assert.ok(!card.querySelector('.org-add').textContent.includes('a1d7…da41'), 'kept again, the account keeps its key')
    assert.ok(card.querySelector('.edit-foot').textContent.includes('no changes'))
  })

  test('a new billing account with the key seen: the ID upper-cased, and the key on the add', () => {
    const {hooks, byId, fetches} = loadEditor({signedIn: true})
    hooks.render(watching(watchingMeter()))
    const card = byId('google-billing-accounts')
    card.querySelector('[aria-label="Add billing account for key c0ff…00ff"]').click()
    // A save tried says what is to fix.
    card.querySelector('form').listeners.submit[0]({preventDefault() {}})
    assert.equal(fetches.length, 0)
    assert.match(byId('qc-gcb-org-add-id-caps').textContent, /^Enter the billing account ID as the Google Cloud console shows it/)
    const label = byId('qc-gcb-org-add-label')
    label.value = 'Ultra 20x'
    label.listeners.input[0]({target: label})
    const id = byId('qc-gcb-org-add-id')
    id.value = '010101-f0fff0-10xx01'
    id.listeners.input[0]({target: id})
    assert.ok(byId('qc-gcb-org-add-id-caps').textContent.includes('Will be saved as 010101-F0FFF0-10XX01'))
    assert.ok(card.querySelector('.edit-foot').textContent.includes('2 changes'))
    card.querySelector('form').listeners.submit[0]({preventDefault() {}})
    assert.deepEqual(fetches[0].body, {kind: 'googleOrganizations', baseRevision: '', ops: [{op: 'add', label: 'Ultra 20x', organizationId: '010101-F0FFF0-10XX01', credentials: [SEEN]}]})
  })

  test('the total is said where keys are assigned', () => {
    const {hooks, byId} = loadEditor()
    const status = published()
    status.google_editor.organizations.items[0].credentials = Array.from({length: 16}, (_, i) => i.toString(16).padStart(16, '0'))
    status.google_editor.organizations.items[1].credentials = []
    hooks.render(status)
    const card = byId('google-billing-accounts')
    card.querySelector('[aria-label="Assign key c0ff…00ff"]').click()
    const select = byId('qc-gcb-org-seen-0-to')
    select.value = 'gcb-a43bbd3a25b9'
    select.listeners.change[0]({target: select})
    assert.ok(card.querySelector('.seen').textContent.includes('16 keys at most across every billing account.'))
    assert.ok(card.querySelector('.edit-foot').textContent.includes('1 to fix'))
    // A key being assigned is undone under the billing account it was
    // assigned to, as well as where it was picked.
    card.querySelector('[aria-label="Undo assigning key c0ff…00ff to Ultra 5x"]').click()
    assert.equal(byId('qc-gcb-org-seen-0-to').querySelectorAll('option').find(option => option.value === '').getAttribute('selected'), '')
    assert.ok(card.querySelector('.edit-foot').textContent.includes('no changes'))
    assert.ok(!card.querySelector('.seen').textContent.includes('16 keys at most'))
  })
})

describe('OpenAI’s cost report on the OpenAI API credits card', () => {
  test('an account the report covers says so beside its figures', () => {
    const {hooks, byId} = loadEditor()
    const state = structuredClone(openaiGolden)
    const covered = state.api_credits.accounts.find(account => account.hasEstimate)
    covered.costReport = {fromEpoch: Date.parse('2026-12-01T00:00:00Z') / 1000, throughEpoch: Date.parse('2026-12-17T00:00:00Z') / 1000, spent: 12.34, spentText: '$12.34', metered: 11.9, meteredText: '$11.90', matchedBy: 'header'}
    const items = state.api_credits.accounts.map(account => ({id: account.id, label: account.label, organization_id: account.organizationId}))
    hooks.render({...withoutGoogle(), openai_credits: state, openai_editor: editorKey({organizations: {available: true, reason: '', revision: '3', max_items: 16, max_ops: 16, items}})})
    const text = byId('openai-api-credits').shownText
    assert.ok(text.includes('Dec 1 – Dec 16 (UTC) from OpenAI’s cost report: $12.34, where the meter had $11.90; metered since'), text)
    assert.equal(text.split('from OpenAI’s cost report').length, 2, 'only the account it covers')
    // The foot says the same days are OpenAI's figure for that account, and
    // all other spend, the other accounts' included, is metered.
    const foot = byId('openai-api-credits').querySelector('.card-foot').textContent
    assert.ok(foot.includes('For ' + covered.label + ', spend on the days OpenAI’s cost report covers, through Dec 16 (UTC), is its figure; all other spend is metered from openai-compatibility traffic'), foot)
    // On its own, the card's spend is that account's.
    const alone = {...state, api_credits: {...state.api_credits, accounts: [covered]}}
    hooks.render({...withoutGoogle(), openai_credits: alone, openai_editor: editorKey({organizations: {available: true, reason: '', revision: '3', max_items: 16, max_ops: 16, items: items.filter(item => item.id === covered.id)}})})
    const one = byId('openai-api-credits').querySelector('.card-foot').textContent
    assert.ok(one.includes('Spend on the days OpenAI’s cost report covers, through Dec 16 (UTC), is its figure; all other spend is metered from openai-compatibility traffic'), one)
    // Without it, the foot says what it always said.
    hooks.render({...withoutGoogle(), openai_credits: openaiGolden, openai_editor: editorKey({organizations: {available: true, reason: '', revision: '3', max_items: 16, max_ops: 16, items}})})
    const plain = byId('openai-api-credits').querySelector('.card-foot').textContent
    assert.ok(plain.includes(' Spend is metered from openai-compatibility traffic') && !plain.includes('cost report'), plain)
  })
})

function typeInto(input, value) {
  input.value = value
  input.listeners.input[0]({target: input})
}

test('Change preserves the original instant and requires a choice for a typed repeated hour', () => {
  const previous = process.env.TZ
  try {
    process.env.TZ = 'America/New_York'
    const clock = class extends Date { static now() { return Date.parse('2026-11-01T06:33:00Z') } }
    const {hooks, byId, fetches} = loadEditor({signedIn: true, clock})
    const status = published()
    const stored = status.google_credits.api_credits.accounts[0].settings.reading
    stored.atEpoch = Date.parse('2026-10-28T08:00:25Z') / 1000
    hooks.render(status)
    const card = byId('google-cloud-credits')
    byId('qc-gcb-credits-edit').click()
    byId('qc-gcb-credit-0-reading-change').click()
    const input = byId('qc-gcb-credit-0-at')
    assert.equal(input.value, '2026-10-28T04:00:25')
    assert.equal(input.getAttribute('aria-invalid'), 'false')
    assert.equal(card.querySelector('button.save').disabled, true)
    assert.match(card.textContent, /no changes/)
    typeInto(input, '2026-11-01T01:30')
    const choices = byId('qc-gcb-credit-0-reading-caps').querySelectorAll('button')
    assert.deepEqual(choices.map(b => b.textContent), ['05:30 UTC', '06:30 UTC'])
    assert.equal(card.querySelector('button.save').disabled, true)
    choices[1].click()
    assert.equal(card.querySelector('button.save').disabled, false)
    card.querySelector('form').listeners.submit[0]({preventDefault() {}})
    assert.equal(fetches[0].body.items[0].reading.at, '2026-11-01T06:30:00Z')
  } finally {
    if (previous === undefined) delete process.env.TZ
    else process.env.TZ = previous
  }
})

for (const [boundary, at, renews, message] of [
  ['2026-12-20T12:00:00Z', '2026-12-18T12:00:00Z', '2026-12-15', /last 48 hours/],
  ['2026-12-20T00:00:00Z', '2026-12-19T12:00:00Z', '2026-12-20', /refilled on/],
]) {
  test('submit repaints an invalid reading after ' + boundary, () => {
    let now = Date.parse(boundary) - 2000
    const clock = class extends Date { static now() { return now } }
    const {hooks, byId, fetches} = loadEditor({signedIn: true, clock})
    const state = structuredClone(openaiGolden)
    Object.assign(state.api_credits.accounts[0].settings, {reading: null, renews})
    hooks.render({...withoutGoogle(), openai_credits: state})
    const card = byId('openai-api-credits')
    byId('qc-oai-credits-edit').click()
    byId('qc-oai-credit-0-reading-add').click()
    typeInto(byId('qc-oai-credit-0-amount'), '12.75')
    const time = byId('qc-oai-credit-0-at')
    typeInto(time, L.localInputValue(Date.parse(at) / 1000))
    assert.equal(card.querySelector('button.save').disabled, false)
    assert.equal(time.getAttribute('aria-invalid'), 'false')
    now += 4000
    card.querySelector('form').listeners.submit[0]({preventDefault() {}})
    assert.equal(fetches.length, 0)
    assert.equal(card.querySelector('button.save').disabled, true)
    assert.equal(time.getAttribute('aria-invalid'), 'true')
    assert.match(byId('qc-oai-credit-0-reading-caps').textContent, message)
    assert.match(card.querySelector('.count').textContent, /1 to fix/)
  })
}

test('an open removal prompt cannot change a pending organization save', async () => {
  const {hooks, byId, fetches} = loadEditor({signedIn: true, answers: [{status: 400, body: {error: 'invalid_label', op: 0, field: 'label'}}]})
  hooks.render(published())
  const card = byId('google-billing-accounts')
  byId('qc-gcb-orgs-edit').click()
  typeInto(byId('qc-gcb-org-0-label'), 'changed')
  byId('qc-gcb-org-0-remove').click()
  card.querySelector('form').listeners.submit[0]({preventDefault() {}})
  assert.deepEqual(fetches[0].body.ops, [{op: 'rename', id: 'gcb-be8f20d6e234', label: 'changed'}])
  assert.equal(byId('qc-gcb-org-keep').disabled, true)
  assert.equal(byId('qc-gcb-org-remove').disabled, true)
  byId('qc-gcb-org-remove').click()
  assert.equal(byId('qc-gcb-org-0-undo'), null)
  await settled()
  assert.equal(byId('qc-gcb-org-remove').disabled, false)
  byId('qc-gcb-org-remove').click()
  byId('qc-gcb-org-0-undo').click()
  assert.equal(byId('qc-gcb-org-0-label').value, 'changed')
  assert.equal(fetches.length, 1)
})

test('a key assignment change keeps the credit draft until an explicit retry', async () => {
  const {hooks, byId, fetches} = loadEditor({signedIn: true, answers: [{status: 503, body: {error: 'organizations_unavailable'}}]})
  hooks.render(published())
  const card = byId('google-cloud-credits')
  const save = () => card.querySelector('form').listeners.submit[0]({preventDefault() {}})
  card.querySelector('[aria-label="Enter AI Studio reading for Old reading"]').click()
  typeInto(byId('qc-gcb-credit-4-amount'), '74.25')
  save()
  await settled()
  assert.equal(fetches.length, 1)
  assert.match(card.querySelector('.edit-foot .notice').textContent, /billing accounts.*Nothing was saved.*Check the assigned keys/)
  assert.equal(byId('qc-gcb-credit-4-amount').value, '74.25')
  assert.equal(card.querySelector('button.save').textContent, 'Try again')
  save()
  assert.equal(fetches.length, 2)
  assert.deepEqual(fetches[1].body, fetches[0].body)
})
