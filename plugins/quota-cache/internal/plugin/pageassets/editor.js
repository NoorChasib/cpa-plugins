(function (page) {
  'use strict';
  // The editor: the Organizations, Claude API credits and Claude renewal dates
  // cards, the OpenAI organizations and OpenAI API credits cards, which are
  // the first two again for the OpenAI API credit, and the Google billing
  // accounts and Google Cloud credits cards, the same two for the Google
  // Cloud credit, whose billing accounts also list their keys: each API
  // credit is a lane of two cards, drawn and saved by the same code in its
  // provider's words (PROVIDERS). It is embedded after app.js in the page's one script
  // element and reads the session, refusal and decoding rules from app.js's
  // namespace, so a save follows exactly the rules a status read does:
  //
  // - nothing is sent without a remembered console session on this exact
  //   origin and API base, and a save goes only from a button press;
  // - a key CPA refused (401 or 403) is remembered at once, before the answer
  //   is read, and never sent again, by a save or by the status timer;
  // - a save that gets no answer stops the status timer, and is sent again
  //   only from another press;
  // - every string from a management answer is decoded by unescapeHost before
  //   it reaches a text node, and the page builds every node itself: it never
  //   turns a string into markup or code, and sets no inline handler.
  //
  // Every value rule here mirrors one the plugin enforces, so a value it would
  // refuse is said under its field before anything is sent. The model is a
  // port of Quota Glance's lib/settings.ts editor, which this replaces.

  // ---------------------------------------------------------------------------
  // Money

  // client.ValidMonthlyUSD: 1 to 7 whole digits, at most 2 decimals, zero allowed.
  const MONTHLY_USD = /^[0-9]{1,7}(\.[0-9]{1,2})?$/;
  const groupThousands = digits => digits.replace(/\B(?=(\d{3})+(?!\d))/g, ',');

  // A dollar amount as a reader types one: a leading $, spaces and thousands
  // commas are dropped; what is left must be what the plugin accepts. A comma
  // before one or two final digits is cents in some places and thousands in
  // others, so both readings come back for the reader to pick.
  function readMoney(input) {
    let value = String(input).trim();
    if (value.startsWith('$')) value = value.slice(1);
    value = value.replace(/\s+/g, '');
    if (value === '') return {kind: 'empty'};
    if (value.includes(',')) {
      const tail = /^([0-9,]*),([0-9]{1,2})$/.exec(value);
      if (tail) {
        const whole = tail[1].replace(/,/g, '').replace(/^0+(?=\d)/, '');
        return {kind: 'ambiguous', decimal: (whole === '' ? '0' : whole) + '.' + tail[2].padEnd(2, '0'), thousands: groupThousands(value.replace(/,/g, '').replace(/^0+(?=\d)/, '')) + '.00'};
      }
      if (!/^[0-9]{1,3}(,[0-9]{3})+(\.[0-9]*)?$/.test(value)) return {kind: 'invalid'};
      value = value.replace(/,/g, '');
    }
    return MONTHLY_USD.test(value) ? {kind: 'ok', value} : {kind: 'invalid'};
  }
  // A valid amount as money: 1200.5 is $1,200.50. String work only.
  function moneyText(value) {
    const [whole = '0', cents = ''] = String(value).split('.');
    return '$' + groupThousands(whole.replace(/^0+(?=\d)/, '')) + '.' + cents.padEnd(2, '0');
  }
  // Whether two valid amounts are the same number of cents.
  function sameAmount(a, b) {
    const cents = value => { const [whole = '0', fraction = ''] = value.split('.'); return Number(whole) * 100 + Number(fraction.padEnd(2, '0')); };
    return MONTHLY_USD.test(a) && MONTHLY_USD.test(b) && cents(a) === cents(b);
  }

  // ---------------------------------------------------------------------------
  // Dates

  const MONTH_NAMES = ['January', 'February', 'March', 'April', 'May', 'June', 'July', 'August', 'September', 'October', 'November', 'December'];
  const daysIn = (year, month) => new Date(Date.UTC(year, month, 0)).getUTCDate();

  // A YYYY-MM-DD date as the plugin reads one (client.ParseRenewalDate): a day
  // that exists, in 2000 to 2099. incomplete is the date control's own report
  // of a date half typed, which it hands over as an empty value.
  function readDate(input, incomplete) {
    if (incomplete) return {kind: 'invalid', message: 'Enter a full date.'};
    const value = String(input).trim();
    if (value === '') return {kind: 'empty'};
    const match = /^(\d{4})-(\d{2})-(\d{2})$/.exec(value);
    if (!match) return {kind: 'invalid', message: 'Enter a full date.'};
    const [year, month, day] = [Number(match[1]), Number(match[2]), Number(match[3])];
    if (month < 1 || month > 12 || day < 1) return {kind: 'invalid', message: 'Enter a full date.'};
    const last = daysIn(year, month);
    if (day > last) return {kind: 'invalid', message: month === 2 ? 'February ' + year + ' has ' + last + ' days.' : MONTH_NAMES[month - 1] + ' has ' + last + ' days.'};
    if (year < 2000 || year > 2099) return {kind: 'invalid', message: 'Enter a date between 2000 and 2099.'};
    return {kind: 'ok', value};
  }
  // 00:00 UTC of a valid date, in epoch seconds.
  function dateEpoch(value) {
    const [year, month, day] = value.split('-').map(Number);
    return Date.UTC(year, month - 1, day) / 1000;
  }
  // A calendar day as UTC sees it: "Oct 29".
  const utcDay = epoch => new Date(epoch * 1000).toLocaleDateString([], {month: 'short', day: 'numeric', timeZone: 'UTC'});
  const localDay = epoch => new Date(epoch * 1000).toLocaleDateString([], {month: 'short', day: 'numeric'});
  const localDateTime = epoch => new Date(epoch * 1000).toLocaleString([], {month: 'short', day: 'numeric', hour: 'numeric', minute: '2-digit'});
  function ordinal(day) {
    const tens = day % 100;
    if (tens >= 11 && tens <= 13) return day + 'th';
    return day + (['th', 'st', 'nd', 'rd'][day % 10] || 'th');
  }

  // 00:00 UTC on day of a month, clamped to its last day. month is 0-based and
  // may run past either end.
  function refillIn(year, month, day) {
    const first = new Date(Date.UTC(year, month, 1));
    const y = first.getUTCFullYear();
    const m = first.getUTCMonth();
    return Date.UTC(y, m, Math.min(day, daysIn(y, m + 1))) / 1000;
  }
  // The cycle a refill date gives at an instant, [start, end) in epoch
  // seconds: client.CreditCycleAt, ported. It starts at 00:00 UTC on the most
  // recent occurrence of the date's day of the month, clamped to a shorter
  // month, and ends at the next. Null for a date the plugin would not accept.
  function cycleOn(renews, at) {
    const date = readDate(renews);
    if (date.kind !== 'ok') return null;
    const day = Number(date.value.slice(8, 10));
    const now = new Date(at * 1000);
    const year = now.getUTCFullYear();
    const month = now.getUTCMonth();
    const thisOne = refillIn(year, month, day);
    if (thisOne <= at) return {start: thisOne, end: refillIn(year, month + 1, day)};
    return {start: refillIn(year, month - 1, day), end: thisOne};
  }
  // The cycle a refill date gives, under the field being edited. A stacking
  // credit (Google's) has no cycle that ends: its grant date gives the last
  // grant and the next.
  const cycleText = (cycle, stacking = false) => (stacking ? 'last grant ' + utcDay(cycle.start) + ' · next ' + utcDay(cycle.end) : 'this cycle ' + utcDay(cycle.start) + ' – ' + utcDay(cycle.end));
  // What a refill date means, under the field being edited; days 29 to 31
  // say what happens in a shorter month. verb is what happens on the day:
  // Refills, or Grants arrive for a stacking credit.
  function refillRule(renews, verb = 'Refills') {
    const date = readDate(renews);
    if (date.kind !== 'ok') return null;
    const day = Number(date.value.slice(8, 10));
    return day >= 29 ? verb + ' on the ' + ordinal(day) + ', or on the last day of shorter months.' : verb + ' on the ' + ordinal(day) + ' of every month at 00:00 UTC';
  }

  // ---------------------------------------------------------------------------
  // Reading times

  // How old a new reading may be, and how far ahead of the plugin's clock
  // (internal/settings), and the control's own lower bound, a few minutes
  // inside the plugin's so a slow save still lands. The control's bounds only
  // guide its picker: they are those of the moment the card was drawn, and
  // its form is novalidate, so they never stop a Save.
  const READING_MAX_AGE = 48 * 3600;
  const READING_MAX_AHEAD = 5 * 60;
  const READING_PICK_AGE = 47 * 3600 + 55 * 60;

  // A datetime-local value, read in the reader's own zone; null when it is not
  // one, or when the clock time does not exist there.
  function localInstant(value) {
    if (!/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}(:\d{2})?$/.test(value)) return null;
    if (readDate(value.slice(0, 10)).kind !== 'ok') return null;
    const at = new Date(value);
    const [hour, minute, second = 0] = value.slice(11).split(':').map(Number);
    if (!Number.isFinite(at.getTime()) || at.getHours() !== hour || at.getMinutes() !== minute || at.getSeconds() !== second) return null;
    return Math.floor(at.getTime() / 1000);
  }
  function localInputValue(epoch) {
    const at = new Date(epoch * 1000);
    const pad = n => String(n).padStart(2, '0');
    return at.getFullYear() + '-' + pad(at.getMonth() + 1) + '-' + pad(at.getDate()) + 'T' + pad(at.getHours()) + ':' + pad(at.getMinutes());
  }
  // When a reading entered now was taken: to the minute, or to the second when
  // the stored reading is of this very minute, so the same amount again is a
  // new reading and not the stored one sent back.
  function newReadingAt(stored, now) {
    const minute = localInputValue(now);
    return stored && localInstant(minute) === stored.atEpoch ? minute + ':' + String(Math.floor(now) % 60).padStart(2, '0') : minute;
  }
  // An instant as the plugin takes one: RFC 3339 in UTC, whole seconds.
  const rfc3339 = epoch => new Date(Math.floor(epoch) * 1000).toISOString().replace(/\.\d{3}Z$/, 'Z');
  const utcClock = epoch => new Date(epoch * 1000).toISOString().slice(11, 16) + ' UTC';
  // "Oct 10, 23:30 UTC", or only the clock when the reader's day is the same.
  const utcStamp = epoch => (localDay(epoch) === utcDay(epoch) ? '' : utcDay(epoch) + ', ') + utcClock(epoch);

  // ---------------------------------------------------------------------------
  // Fields

  const AMOUNT_MESSAGE = 'Enter a dollar amount, like 200 or 260.50.';
  const READING_AMOUNT_MESSAGE = 'Enter the amount Console shows, like 143.20.';
  // What a reading's amount is said to be read from, unless a provider's
  // words say otherwise (PROVIDERS).
  const CONSOLE_WORDS = Object.freeze({amount: READING_AMOUNT_MESSAGE, empty: 'Enter the amount Console shows.'});
  const READING_TIME_MESSAGE = 'Enter a time in the last 48 hours.';
  // Quota Cache judges a reading's time by CPA's clock, which this device's
  // may not match, so its refusal says so.
  const READING_TIME_REFUSED = 'Enter a time from 48 hours ago to 5 minutes ahead by CPA’s clock, which this device’s clock may not match.';
  const ambiguousMessage = choice => 'A comma is ambiguous. Did you mean ' + choice.decimal + ' or ' + choice.thousands + '?';

  // One money or date field from what is stored and the reader's edit:
  // {kind: 'set', text, incomplete?} for a value typed, or {kind: 'drop'} for
  // Clear or Use estimate. desired is what the batch sends: a value, or null
  // for none.
  function field(stored, edit, read, same, emptyMessage) {
    const saved = typeof stored === 'string' ? stored : '';
    const current = saved === '' ? null : saved;
    const state = {text: saved, source: saved ? 'dashboard' : 'none', stored: saved, edit, changed: false, error: null, ambiguous: null, desired: current};
    if (edit === undefined) return state;
    if (edit.kind === 'drop') return Object.assign(state, {text: '', desired: null, changed: current !== null});
    state.text = edit.text;
    const value = read(edit);
    switch (value.kind) {
      case 'empty': if (saved !== '') state.error = emptyMessage; return state;
      case 'invalid': state.error = value.message; return state;
      case 'ambiguous': state.error = ambiguousMessage(value); state.ambiguous = {decimal: value.decimal, thousands: value.thousands}; return state;
      default:
        // Typed back to what it opened with: no change.
        if (saved !== '' && same(value.value, saved)) return state;
        return Object.assign(state, {desired: value.value, changed: value.value !== current});
    }
  }
  const moneyReader = message => edit => { const value = readMoney(edit.text); return value.kind === 'invalid' ? {kind: 'invalid', message} : value; };
  const dateReader = edit => readDate(edit.text, edit.incomplete === true);
  const creditField = (settings, edit) => field(settings.monthlyUsd, edit, moneyReader(AMOUNT_MESSAGE), sameAmount, 'Enter a dollar amount.');
  const refillField = (settings, edit) => field(settings.renews, edit, dateReader, (a, b) => a === b, 'Enter a full date.');
  // A Claude renewal date. Its fallback is the estimate, which has no value to show.
  const renewalField = (setting, edit) => field(setting ? setting.date : '', edit, dateReader, (a, b) => a === b, 'Enter a full date.');

  const beforeRefillMessage = start => 'The credit refilled on ' + utcDay(start) + ', after this time. Enter a reading taken since.';
  // A Console reading: cleared ({kind: 'clear'}), or a new one typed
  // ({kind: 'set', amount, at}). renews is the refill date the batch makes
  // effective for the row, which is what the plugin checks a new reading
  // against; now is the page's clock; words, when given, say where the amount
  // is read (CONSOLE_WORDS). A stacking credit's words (Google's) say so: its
  // reading is never before a refill, since every later grant is added to it
  // (settings.Batch.Check), but one taken on a grant day is still flagged.
  function readingField(settings, edit, context) {
    const words = context.words || CONSOLE_WORDS;
    const stored = settings.reading || null;
    const sent = stored ? {remainingUsd: stored.remainingUsd, at: rfc3339(stored.atEpoch)} : null;
    const state = {stored, unusedReason: settings.readingUnusedReason || '', edit, changed: false, amount: null, at: null, atError: null, onRefillDay: false, desired: sent};
    if (edit === undefined) return state;
    if (edit.kind === 'clear') return Object.assign(state, {desired: null, changed: stored !== null});
    const amount = readMoney(edit.amount);
    state.amount = {
      text: edit.amount,
      error: amount.kind === 'ok' ? null : amount.kind === 'ambiguous' ? ambiguousMessage(amount) : amount.kind === 'empty' ? words.empty : words.amount,
      ambiguous: amount.kind === 'ambiguous' ? {decimal: amount.decimal, thousands: amount.thousands} : null,
    };
    const at = localInstant(edit.at);
    const cycle = context.renews ? cycleOn(context.renews, context.now) : null;
    const desired = amount.kind === 'ok' && at !== null ? {remainingUsd: amount.value, at: rfc3339(at)} : null;
    // The stored reading sent back as it was is not judged against the clock
    // again, by the plugin or here.
    const same = desired !== null && sent !== null && desired.remainingUsd === sent.remainingUsd && desired.at === sent.at;
    if (at === null) state.atError = 'Enter a full date and time.';
    else if (same) state.atError = null;
    else if (at < context.now - READING_MAX_AGE || at > context.now + READING_MAX_AHEAD) state.atError = READING_TIME_MESSAGE;
    else if (cycle !== null && at < cycle.start && words.stacking !== true) state.atError = beforeRefillMessage(cycle.start);
    state.at = at;
    state.onRefillDay = at !== null && cycle !== null && at >= cycle.start && at < cycle.start + 86400;
    state.desired = desired || sent;
    state.changed = !same;
    return state;
  }

  // ---------------------------------------------------------------------------
  // Drafts and batches

  // One organization's three fields, and what they add up to. unsaved counts
  // the fields edited and not typed back, whether or not they are valid yet:
  // what leaving the page would lose. words are readingField's.
  function creditRow(settings, edit, now, words) {
    const monthlyUsd = creditField(settings, edit && edit.monthlyUsd);
    const renews = refillField(settings, edit && edit.renews);
    // The refill date the plugin checks a new reading against: the one this
    // row keeps, if any.
    const effective = renews.error === null ? renews.desired : null;
    const reading = readingField(settings, edit && edit.reading, {now, renews: effective, words});
    const fields = [monthlyUsd, renews];
    return {
      monthlyUsd, renews, reading,
      changes: fields.filter(one => one.changed).length + (reading.changed ? 1 : 0),
      errors: fields.filter(one => one.error !== null).length + (reading.amount && reading.amount.error ? 1 : 0) + (reading.atError ? 1 : 0),
      // A reading typed is a change until it is the stored one again, valid
      // or not.
      unsaved: fields.filter(one => one.changed || one.error !== null).length + (reading.changed ? 1 : 0),
    };
  }
  // A draft is {rows: {id: {baseRevision, name, monthlyUsd?, renews?,
  // reading?}}, remove: {id: revision}}: what the reader changed and nothing
  // else. A row's revision is taken at its first edit and kept until its last
  // is undone; an edit of undefined is Undo.
  const emptyDraft = () => ({rows: {}, remove: {}});
  function editCredit(draft, account, name, key, edit) {
    const row = Object.assign({}, draft.rows[account.id] || {baseRevision: account.settings.revision, name});
    if (edit === undefined) delete row[key];
    else row[key] = edit;
    const rows = Object.assign({}, draft.rows);
    if (row.monthlyUsd === undefined && row.renews === undefined && row.reading === undefined) delete rows[account.id];
    else rows[account.id] = row;
    return {rows, remove: draft.remove};
  }
  function markRemoved(draft, orphan, remove) {
    const next = Object.assign({}, draft.remove);
    if (remove) next[orphan.id] = orphan.revision;
    else delete next[orphan.id];
    return {rows: draft.rows, remove: next};
  }
  // What one Save would send: {changes, errors, unsaved, batch, tooLarge}.
  // unsaved counts the edits leaving would lose, those still to fix
  // included. batch is null with nothing to send, anything to fix, or past
  // the limits the plugin reads: maxItems rows and maxBytes of JSON.
  function plan(items, changes, errors, unsaved, kind, limits) {
    if (errors > 0 || items.length === 0) return {changes, errors, unsaved, batch: null, tooLarge: false};
    const batch = {kind, items};
    const tooLarge = items.length > limits.maxItems || new TextEncoder().encode(JSON.stringify(batch)).length > limits.maxBytes;
    return {changes, errors, unsaved, batch: tooLarge ? null : batch, tooLarge};
  }
  // The API credit card's Save: every changed editable row, in account order,
  // each with its full desired state, then each orphan marked for removal
  // with every value null. kind is the batch's: apiCredits,
  // openaiApiCredits for the OpenAI API credit card, or googleCloudCredits
  // for the Google Cloud credit card, whose words say its reading is never
  // before a refill.
  function creditPlan(accounts, draft, now, settingsOf, limits, kind = 'apiCredits', words) {
    const items = [];
    let changes = 0;
    let errors = 0;
    let unsaved = 0;
    for (const account of accounts) {
      const edit = draft.rows[account.id];
      const settings = settingsOf(account);
      if (edit === undefined || !settings.editable) continue;
      const row = creditRow(settings, edit, now, words);
      changes += row.changes;
      errors += row.errors;
      unsaved += row.unsaved;
      if (row.changes === 0) continue;
      items.push({id: account.id, baseRevision: edit.baseRevision, monthlyUsd: row.monthlyUsd.desired, renews: row.renews.desired, reading: row.reading.desired});
    }
    for (const [id, revision] of Object.entries(draft.remove)) {
      changes++;
      unsaved++;
      items.push({id, baseRevision: revision, monthlyUsd: null, renews: null, reading: null});
    }
    return plan(items, changes, errors, unsaved, kind, limits);
  }
  // The draft after the rows changed: rows no longer listed are dropped, each
  // with the sentence that says so, and removals of orphans already gone are
  // forgotten. Everything else is kept. where names the card the
  // organizations are listed on.
  function reconcile(draft, listed, orphaned, gone) {
    const rows = {};
    const dropped = [];
    for (const [id, row] of Object.entries(draft.rows)) {
      if (listed.has(id)) rows[id] = row;
      else dropped.push(gone(row.name));
    }
    const remove = Object.fromEntries(Object.entries(draft.remove).filter(([id]) => orphaned.has(id)));
    const unchanged = dropped.length === 0 && Object.keys(remove).length === Object.keys(draft.remove).length;
    return {draft: unchanged ? draft : {rows, remove}, dropped};
  }
  const reconcileCredits = (draft, accounts, orphans, where = 'Organizations') => reconcile(draft, new Set(accounts.map(a => a.id)), new Set(orphans.map(o => o.id)), name => name + ' is no longer listed under ' + where + '; its unsaved change was dropped.');
  const reconcileRenewals = (draft, credentials, orphans) => reconcile(draft, new Set(credentials.map(c => c.auth_index)), new Set(orphans.map(o => o.id)), name => name + ' is no longer in CPA; its unsaved change was dropped.');
  function editRenewal(draft, credential, name, edit) {
    const rows = Object.assign({}, draft.rows);
    if (edit === undefined) delete rows[credential.auth_index];
    else {
      const held = rows[credential.auth_index];
      rows[credential.auth_index] = {baseRevision: held ? held.baseRevision : credential.renewal ? credential.renewal.revision : '', name: held ? held.name : name, date: edit};
    }
    return {rows, remove: draft.remove};
  }
  // The renewal card's Save: every changed date, in roster order, then each
  // renewal orphan marked for removal with date null.
  function renewalPlan(credentials, draft, settingOf, limits) {
    const items = [];
    let changes = 0;
    let errors = 0;
    for (const credential of credentials) {
      const edit = draft.rows[credential.auth_index];
      if (edit === undefined || credential.renewal_editable !== true) continue;
      const state = renewalField(settingOf(credential), edit.date);
      if (state.error !== null) errors++;
      if (!state.changed) continue;
      changes++;
      items.push({id: credential.auth_index, baseRevision: edit.baseRevision, date: state.desired});
    }
    for (const [id, revision] of Object.entries(draft.remove)) {
      changes++;
      items.push({id, baseRevision: revision, date: null});
    }
    // A date to fix is never also a change, so the two add up to the edits.
    return plan(items, changes, errors, changes + errors, 'renewals', limits);
  }
  // A draft after a 409 conflict: each conflicting row's edit, and any removal
  // it marked, is dropped, since its fields now show what the other device
  // saved; every other row's is kept. retry says whether anything is left.
  function dropConflicts(draft, ids) {
    const rows = Object.assign({}, draft.rows);
    const remove = Object.assign({}, draft.remove);
    for (const id of ids) { delete rows[id]; delete remove[id]; }
    return {draft: Object.assign({}, draft, {rows, remove}), retry: Object.keys(rows).length > 0 || Object.keys(remove).length > 0};
  }
  // A draft after a 409 not_editable: each row the plugin no longer offers,
  // and each removal of an orphan already gone, is dropped and named, by the
  // name its edit kept or else by nameOf(id); every other row's is kept.
  // retry says whether anything is left.
  function dropRefused(draft, ids, nameOf) {
    const names = ids.filter(id => draft.rows[id] !== undefined || draft.remove[id] !== undefined).map(id => (draft.rows[id] && draft.rows[id].name) || nameOf(id));
    return Object.assign(dropConflicts(draft, ids), {names});
  }
  // "alpha", "alpha and bravo", "alpha, bravo and charlie".
  const andList = names => (names.length === 1 ? names[0] : names.slice(0, -1).join(', ') + ' and ' + names[names.length - 1]);
  // The foot after a 409 not_editable: what was dropped, by name.
  function refusedRowsText(names, retry) {
    if (names.length === 0) return saveErrorText('not_editable');
    return 'Not saved. ' + andList(names) + ' can no longer be edited here, so ' + (names.length === 1 ? 'its change was' : 'their changes were') + ' dropped.' + (retry ? ' Your other changes are kept.' : '');
  }
  // The orphans a card being edited offers: those the last status listed,
  // less those a save found gone, each at the revision a conflict said it is
  // stored at now, so a removal marked again is not refused again for the
  // revision the view still shows. The view is held still while a card is
  // open, so nothing else would bring either news.
  function liveOrphans(orphans, gone, revised) {
    return orphans.filter(orphan => !gone.has(orphan.id)).map(orphan => (revised[orphan.id] !== undefined ? Object.assign({}, orphan, {revision: revised[orphan.id]}) : orphan));
  }
  // What a 409 conflict says of an orphan's row: gone when nothing is stored
  // now, else the revision it is stored at.
  function orphanAfterConflict(current, gone, revised, id) {
    const revision = isObject(current) && typeof current.revision === 'string' ? current.revision : '';
    if (revision === '') gone.add(id);
    else revised[id] = revision;
  }
  // Whether a revision the plugin sent is newer than another: decimal, "" for nothing stored.
  const newerRevision = (a, b) => BigInt(a || '0') > BigInt(b || '0');
  // The settings block a row shows while its card is open: the published one,
  // or kept, {settings, over}, what a 409 conflict said is stored now and the
  // published revision it stood in for. The conflict's block wins while the
  // published one has not moved since, even when its own revision is lower,
  // as for a row another device cleared, which is "" once nothing is stored.
  // A published block that moved on is the later news, unless the conflict's
  // is newer still.
  function overlaid(published, kept) {
    if (!kept) return published;
    if (published.revision !== kept.over && !newerRevision(kept.settings.revision, published.revision)) return published;
    return Object.assign({}, kept.settings, {editable: published.editable, notEditableReason: published.notEditableReason});
  }
  // The fields a conflict replaced on one row: those the reader had changed,
  // and those whose stored value moved under them.
  function conflictFields(before, current, edit) {
    const moved = {
      monthlyUsd: before.monthlyUsd !== current.monthlyUsd,
      renews: before.renews !== current.renews,
      reading: (before.reading && before.reading.remainingUsd) !== (current.reading && current.reading.remainingUsd) || (before.reading && before.reading.atEpoch) !== (current.reading && current.reading.atEpoch),
    };
    return ['monthlyUsd', 'renews', 'reading'].filter(key => moved[key] || (edit && edit[key] !== undefined));
  }

  // ---------------------------------------------------------------------------
  // Organizations

  // client.NormalizeOrganizationID, ported: a UUID in its 8-4-4-4-12 hex form,
  // trimmed and lower-cased, and not the nil UUID. Null for anything else.
  const ORGANIZATION_ID = /^[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12}$/;
  function normalizeOrganizationID(input) {
    const value = String(input).trim();
    if (!ORGANIZATION_ID.test(value) || /^[0-]*$/.test(value)) return null;
    return value.toLowerCase();
  }
  // client.NormalizeOpenAIOrganization, ported: an OpenAI API organization as
  // its responses' openai-organization header names it, trimmed, 1 to 64
  // ASCII letters, digits, dots, underscores or dashes, the first a letter or
  // digit. Its case is kept, since the meter matches the header exactly. Null
  // for anything else.
  const OPENAI_ORGANIZATION = /^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/;
  function normalizeOpenAIOrganization(input) {
    const value = String(input).trim();
    return OPENAI_ORGANIZATION.test(value) ? value : null;
  }
  // client.NormalizeGoogleBillingAccount, ported: a Cloud Billing account
  // ID, trimmed of what strings.TrimSpace trims (Unicode's White_Space, which
  // String.prototype.trim does not quite match) and upper-cased a character
  // at a time, as strings.ToUpper does, so ß stays ß rather than becoming
  // SS; then three groups of six letters or digits joined by dashes, 18
  // characters in all, as Google writes 010101-F0FFF0-10XX01. Null for
  // anything else, a billingAccounts/ resource name included.
  const GO_SPACE = /^[\t-\r \u0085\u00a0\u1680\u2000-\u200a\u2028\u2029\u202f\u205f\u3000]+|[\t-\r \u0085\u00a0\u1680\u2000-\u200a\u2028\u2029\u202f\u205f\u3000]+$/g;
  const GOOGLE_BILLING_ACCOUNT = /^[0-9A-Z]{6}-[0-9A-Z]{6}-[0-9A-Z]{6}$/;
  function normalizeGoogleBillingAccount(input) {
    const value = [...String(input).replace(GO_SPACE, '')].map(c => { const upper = c.toUpperCase(); return [...upper].length === 1 ? upper : c; }).join('');
    return GOOGLE_BILLING_ACCOUNT.test(value) ? value : null;
  }
  // client.ValidGoogleCredential: CPA's auth index, 16 lower-case hex digits,
  // the only name the Google meter has for a Gemini API key or a Vertex
  // credential. The page calls them keys.
  const GOOGLE_CREDENTIAL = /^[0-9a-f]{16}$/;
  const validGoogleCredential = id => typeof id === 'string' && GOOGLE_CREDENTIAL.test(id);
  // client.MaxGoogleCredentials: the most keys the billing accounts list,
  // across all of them.
  const MAX_GOOGLE_CREDENTIALS = 16;
  const tooManyCredentials = max => max + ' keys at most across every billing account. Take one off before assigning another.';
  const INVALID_CREDENTIAL_MESSAGE = 'This is not a key Quota Cache counts: its CPA auth index must be 16 lower-case hex digits.';
  const DUPLICATE_CREDENTIAL_MESSAGE = 'This key is already assigned to another billing account. Remove it from that one too, and Save moves it here.';
  // What becomes of a key a save leaves on no billing account: the Google
  // meter forgets it as a key seen, and notes it again at its next request.
  const KEY_LEFT_UNASSIGNED = 'A key saved on no billing account is not counted, and is listed under Seen in traffic again only after its next request through CPA.';
  // A billing account's keys as the status lists them: its credentials.
  const keysOf = item => (isObject(item) && Array.isArray(item.credentials) ? item.credentials.filter(key => typeof key === 'string') : []);
  // settings.ValidOrganizationLabel: 1 to 64 characters, no surrounding
  // spaces, each one printable (a letter, mark, number, punctuation, symbol
  // or the plain space; unicode.IsPrint).
  const PRINTABLE = /^[\p{L}\p{M}\p{N}\p{P}\p{S} ]+$/u;
  const validOrganizationLabel = label => typeof label === 'string' && label !== '' && label === label.trim() && [...label].length <= 64 && PRINTABLE.test(label);
  const sameLabel = (a, b) => a.toLowerCase() === b.toLowerCase();
  const LABEL_MESSAGE = 'Enter a label of 1 to 64 letters, numbers, spaces or punctuation.';
  const DUPLICATE_LABEL_MESSAGE = 'Another organization already has this label.';
  const ORGANIZATION_ID_MESSAGE = 'Enter the Organization ID as Console shows it: 32 hex digits in five groups, like 00000000-0000-4000-8000-000000000000.';
  const DUPLICATE_ORGANIZATION_MESSAGE = 'This organization is already listed.';
  const tooManyOrganizations = max => max + ' organizations at most. Remove one before adding another.';
  // What an organizations batch is judged by: its kind, how the organization
  // of an add is read, and what is said when it cannot be. Each provider's
  // organizations file has its own kind and its own form of organization.
  const CLAUDE_RULES = Object.freeze({kind: 'organizations', normalize: normalizeOrganizationID, idMessage: ORGANIZATION_ID_MESSAGE});
  const OPENAI_RULES = Object.freeze({kind: 'openaiOrganizations', normalize: normalizeOpenAIOrganization,
    idMessage: 'Enter the organization as OpenAI’s responses name it: 1 to 64 letters, digits, dots, underscores or dashes, such as user-… for a personal organization.'});
  // Google's billing accounts also list their keys (credentials), and name
  // what they refuse as billing accounts.
  const GOOGLE_RULES = Object.freeze({kind: 'googleOrganizations', normalize: normalizeGoogleBillingAccount, credentials: true, maxCredentials: MAX_GOOGLE_CREDENTIALS,
    idMessage: 'Enter the billing account ID as the Google Cloud console shows it: 18 letters and digits in three groups of six, like 010101-F0FFF0-10XX01.',
    duplicateMessage: 'This billing account is already listed.', duplicateLabelMessage: 'Another billing account already has this label.',
    tooMany: max => max + ' billing accounts at most. Remove one before adding another.'});

  // The keys a Google organizations draft frees, in list order: each key a
  // billing account it keeps lists and it takes off, and each key of a
  // billing account it removes, as {key, from, removing}, from being the
  // item. The plugin applies a batch's ops in order, so a freed key can be
  // assigned to another billing account in the same save (credentialPlan).
  // Saved unassigned, a key leaves every list, and the Google meter lists it
  // under Seen in traffic again only once it carries another request.
  function freedKeys(items, draft) {
    const unassign = isObject(draft.unassign) ? draft.unassign : {};
    return items.filter(isObject).flatMap(item => {
      const removing = draft.remove[item.id] === true;
      const off = isObject(unassign[item.id]) ? unassign[item.id] : {};
      return keysOf(item).filter(key => removing || off[key] === true).map(key => ({key, from: item, removing}));
    });
  }
  // The keys a Google organizations draft assigns and takes off, judged
  // against items, the list it was made against: {ops, changes, errors,
  // add}. add is the keys the add row takes. A key assigned to an account
  // the draft removes is no change. A key an account the draft keeps still
  // lists cannot be assigned; one the draft frees can (freedKeys).
  //
  // The plugin judges each op against the list the ops before it left, a
  // key on one account at most and max keys in all after each op, so the
  // ops come in two runs, after the removes, which free their accounts'
  // keys: first each account that takes keys off, with the keys it keeps,
  // then each account that takes keys on, with its whole new list. Each list
  // is sorted as the plugin keeps it. Every key leaves before it joins, even
  // when two accounts swap keys, and the total only falls, then only rises
  // to what the draft ends with. An account that does both has an op in
  // each run.
  function credentialPlan(items, draft, max) {
    const assign = isObject(draft.assign) ? draft.assign : {};
    const unassign = isObject(draft.unassign) ? draft.unassign : {};
    const errors = {};
    const kept = items.filter(item => draft.remove[item.id] !== true);
    const freed = new Set(freedKeys(items, draft).map(one => one.key));
    const held = new Set(kept.flatMap(keysOf).filter(key => !freed.has(key)));
    const assigned = to => Object.keys(assign).filter(key => assign[key] === to);
    const judge = (keys, at) => {
      for (const key of keys) {
        if (!validGoogleCredential(key)) errors[at] = INVALID_CREDENTIAL_MESSAGE;
        else if (held.has(key)) errors[at] = DUPLICATE_CREDENTIAL_MESSAGE;
      }
    };
    const leaving = [];
    const joining = [];
    let changes = 0;
    let total = 0;
    for (const item of kept) {
      const before = keysOf(item);
      const off = isObject(unassign[item.id]) ? unassign[item.id] : {};
      const staying = before.filter(key => off[key] !== true);
      const on = assigned(item.id).filter(key => !before.includes(key));
      judge(on, item.id + ':credentials');
      const after = staying.concat(on).sort();
      changes += before.length - staying.length + on.length;
      total += after.length;
      if (staying.length < before.length) leaving.push({op: 'credentials', id: item.id, credentials: staying.slice().sort()});
      if (on.length > 0) joining.push({op: 'credentials', id: item.id, credentials: after});
    }
    const add = assigned('add').sort();
    judge(add, 'add:credentials');
    changes += add.length;
    total += add.length;
    if (total > max) errors.credentials = tooManyCredentials(max);
    return {ops: leaving.concat(joining), changes, errors, add};
  }

  // An organizations draft: {rename: {id: label typed}, remove: {id: true},
  // add: {label, organizationId}}. Its Save is one batch whose ops the plugin
  // applies in order, all or nothing: removes, then renames in list order,
  // then the add, each judged against the list the ops before it left, as the
  // plugin judges them. errors are keyed "<id>:label", "add:label",
  // "add:organizationId" and "add:". refs[i] names the row and field of op i,
  // so a refusal the plugin names by op index lands under its field. rules
  // are the provider's (CLAUDE_RULES, OPENAI_RULES, GOOGLE_RULES).
  //
  // A Google draft also has assign: {key: account id, or "add" for the
  // account on the add row}, for keys seen in traffic and keys it frees
  // (freedKeys), and unassign: {account id: {key: true}}, for keys an
  // account lists. Their credentials ops come after the renames
  // (credentialPlan), and the add carries the keys assigned to it; their
  // errors are keyed "<id>:credentials", "add:credentials" and "credentials"
  // for the total.
  const emptyOrganizationsDraft = () => ({rename: {}, remove: {}, add: {label: '', organizationId: ''}});
  function organizationsPlan(items, draft, revision, limits, rules = CLAUDE_RULES) {
    const ops = [];
    const refs = [];
    const errors = {};
    let changes = 0;
    const duplicateLabel = rules.duplicateLabelMessage || DUPLICATE_LABEL_MESSAGE;
    let list = items.map(item => ({id: item.id, label: item.label, organizationId: item.organization_id}));
    for (const item of items) {
      if (!draft.remove[item.id]) continue;
      changes++;
      list = list.filter(one => one.id !== item.id);
      ops.push({op: 'remove', id: item.id});
      refs.push({row: item.id, field: 'id'});
    }
    for (const item of items) {
      if (draft.remove[item.id] || draft.rename[item.id] === undefined) continue;
      const label = draft.rename[item.id].trim();
      if (label === item.label) continue;
      changes++;
      if (!validOrganizationLabel(label)) { errors[item.id + ':label'] = LABEL_MESSAGE; continue; }
      if (list.some(one => one.id !== item.id && sameLabel(one.label, label))) { errors[item.id + ':label'] = duplicateLabel; continue; }
      list = list.map(one => (one.id === item.id ? Object.assign({}, one, {label}) : one));
      ops.push({op: 'rename', id: item.id, label});
      refs.push({row: item.id, field: 'label'});
    }
    const keys = rules.credentials === true ? credentialPlan(items, draft, rules.maxCredentials) : null;
    if (keys) {
      changes += keys.changes;
      Object.assign(errors, keys.errors);
      for (const op of keys.ops) {
        ops.push(op);
        refs.push({row: op.id, field: 'credentials'});
      }
    }
    const addLabel = draft.add.label.trim();
    const typedID = draft.add.organizationId;
    let normalized = null;
    if (addLabel !== '' || typedID.trim() !== '' || (keys && keys.add.length > 0)) {
      changes++;
      normalized = rules.normalize(typedID);
      if (!validOrganizationLabel(addLabel)) errors['add:label'] = LABEL_MESSAGE;
      else if (list.some(one => sameLabel(one.label, addLabel))) errors['add:label'] = duplicateLabel;
      if (normalized === null) errors['add:organizationId'] = rules.idMessage;
      else if (list.some(one => one.organizationId === normalized)) errors['add:organizationId'] = rules.duplicateMessage || DUPLICATE_ORGANIZATION_MESSAGE;
      if (errors['add:label'] === undefined && errors['add:organizationId'] === undefined) {
        if (list.length >= limits.maxItems) errors['add:'] = (rules.tooMany || tooManyOrganizations)(limits.maxItems);
        else {
          const add = {op: 'add', label: addLabel, organizationId: normalized};
          if (keys && keys.add.length > 0) add.credentials = keys.add;
          ops.push(add);
          refs.push({row: 'add', field: 'label'});
        }
      }
    }
    const count = Object.keys(errors).length;
    // changes already counts the edits still to fix, so it is also unsaved.
    const result = {changes, errors, count, unsaved: changes, ops, refs, normalized, batch: null, tooLarge: false};
    if (count > 0 || ops.length === 0) return result;
    const batch = {kind: rules.kind, baseRevision: revision, ops};
    result.tooLarge = ops.length > limits.maxOps || new TextEncoder().encode(JSON.stringify(batch)).length > limits.maxBytes;
    if (!result.tooLarge) result.batch = batch;
    return result;
  }
  // An organizations draft after a 409 conflict: the rows now are the
  // plugin's, so the renames and removals made against the old list go, and
  // the unsaved add row stays. A Google draft keeps the keys seen in traffic
  // assigned to its add row, and drops those assigned to or taken off a
  // listed account, and those the draft freed from items, the old list
  // (freedKeys), since what freed them is dropped.
  function organizationsAfterConflict(draft, items = []) {
    const next = {rename: {}, remove: {}, add: Object.assign({}, draft.add)};
    const freed = new Set(freedKeys(items, draft).map(one => one.key));
    if (isObject(draft.assign)) next.assign = Object.fromEntries(Object.entries(draft.assign).filter(([key, to]) => to === 'add' && !freed.has(key)));
    if (isObject(draft.unassign)) next.unassign = {};
    return next;
  }
  // Whether a Google draft assigns a key to item or takes one off it.
  const keysEdited = (item, draft) => (isObject(draft.assign) && Object.values(draft.assign).includes(item.id)) ||
    (isObject(draft.unassign) && isObject(draft.unassign[item.id]) && Object.values(draft.unassign[item.id]).includes(true));
  // The items of the list a draft was made against that it renames or
  // removes, or whose keys it changes.
  const organizationEdits = (items, draft) => items.filter(item => draft.remove[item.id] === true || (draft.rename[item.id] !== undefined && draft.rename[item.id].trim() !== item.label) || keysEdited(item, draft));
  // The list an organizations draft keeps when a newer status is drawn while
  // the card is open: the list before, {revision, items}, or null. The file's
  // revision covers the whole list, so renames and removals made against one
  // revision must go out at it: sent at the newer one, the plugin would take
  // them over what another device saved, without the conflict the revision
  // exists to raise. Kept, Save meets that conflict, which shows the plugin's
  // list and names what was dropped. A draft with no rename or removal, such
  // as one with only the add row filled, goes on against the newer list,
  // whose rules it is judged by.
  function organizationsHeld(before, after, draft) {
    if (!isObject(before) || !isObject(after) || before.revision === after.revision) return null;
    const items = Array.isArray(before.items) ? before.items : [];
    return organizationEdits(items, draft).length > 0 ? {revision: before.revision, items} : null;
  }
  // The foot after an organizations 409: the rows are the plugin's list now,
  // so the renames and removals made against the old one, named by the labels
  // they were made against, were dropped. things names what the list holds:
  // organizations, or Google's billing accounts.
  function organizationsConflictText(labels, things = 'organizations') {
    if (labels.length === 0) return ORGANIZATIONS_CONFLICT_FOOT.replace('the organizations', 'the ' + things);
    const one = labels.length === 1;
    return 'Not saved. Another device changed the ' + things + ' first. The list now shows theirs, so your ' + (one ? 'change to ' : 'changes to ') + andList(labels) + (one ? ' was' : ' were') +
      ' dropped; check it, then make ' + (one ? 'it' : 'them') + ' again.';
  }
  // The question Remove asks. What was entered here for the organization
  // stays in the settings file, and comes back with it: same is what brings
  // it back, as its provider names the organization.
  const removeQuestion = (label, same = 'the same Organization ID') => 'Remove ' + label + '? Its amounts and readings entered here stay as an orphan you can clear below, and adding ' + same + ' again brings them back.';
  // The note while Quota Cache's configuration still lists count organizations
  // under claude-api-credits, which this version does not read.
  const configIgnoredText = count => 'Quota Cache’s configuration still lists ' + plural(count, 'organization', 'organizations') + ' under claude-api-credits. This version doesn’t read ' +
    (count === 1 ? 'it' : 'them') + ': add each one here with its label and Organization ID. You can leave the configuration as it is; only an older Quota Cache reads it.';
  // The note while the organizations file, named file, cannot be read. Moved
  // aside, the file is gone at the next view update and the list starts
  // empty.
  const organizationsUnreadableText = file => 'Quota Cache cannot read its organizations file, so no organization is counted and editing them here is unavailable. Fix the file’s owner or permissions, or move ' +
    file + ' aside and add the organizations again. The page picks that up within a few seconds.';
  // An Organization ID cut to its first 8 and last 4 characters.
  const shortOrganizationID = id => (id.length > 12 ? id.slice(0, 8) + '…' + id.slice(-4) : id);
  // An OpenAI organization cut as Quota Glance cuts it, past 16 characters to
  // its first 9 and last 4: "user-AbCd…UvWx".
  const shortOpenAIOrganization = id => (id.length > 16 ? id.slice(0, 9) + '…' + id.slice(-4) : id);
  // A CPA auth index as an orphan line names it: "0123…cdef".
  const shortCredentialID = id => (id.length > 8 ? id.slice(0, 4) + '…' + id.slice(-4) : id);
  // The API credit card's edit button, which its orphan lines name too: Set
  // credits and dates, the primary action, while organizations are listed
  // and none is counted or has a monthly credit, else Edit credits and dates.
  const SET_CREDITS = 'Set credits and dates';
  function creditsEditLabel(accounts, counted) {
    const unset = accounts.length > 0 && counted === 0 && !accounts.some(account => account.settings && account.settings.monthlyUsd);
    return unset ? SET_CREDITS : 'Edit credits and dates';
  }
  // The API credit card's head while no organization is counted. It says to
  // set credits and dates only when every organization lacks one of them: one
  // waiting on the meter may have both, and its row says what it waits for.
  // p, when given, is the provider whose words say it (PROVIDERS): Google's
  // names billing accounts, and its remedy the AI Studio reading too.
  function noneCountedText(accounts, p) {
    const lacks = account => {
      const issues = Array.isArray(account.dataIssues) ? account.dataIssues : [];
      return account.state === 'needsSettings' || issues.includes('needsCredit') || issues.includes('needsRefillDate') || issues.includes('needsReading');
    };
    const remedy = accounts.length > 0 && accounts.every(lacks) ? (p ? p.noneCountedRemedy : ': set each one’s monthly credit and refill date') : '';
    const noun = p ? p.noun : ['organization', 'organizations'];
    return plural(accounts.length, noun[0], noun[1]) + ' · none counted yet' + remedy;
  }

  // ---------------------------------------------------------------------------
  // What came of a save

  const FIELD_CODES = new Set(['invalid_monthly_usd', 'invalid_renews', 'invalid_date', 'invalid_reading_amount', 'invalid_reading_time', 'reading_before_refill']);
  // invalid_credentials and duplicate_credential are a Google billing
  // account's alone, with field credentials.
  const OPERATION_CODES = new Set(['invalid_label', 'duplicate_label', 'invalid_organization_id', 'duplicate_organization', 'too_many_organizations', 'unknown_id',
    'invalid_credentials', 'duplicate_credential']);
  // Every code the save route answers with (settings_route.go).
  const PLUGIN_CODES = new Set([...FIELD_CODES, ...OPERATION_CODES, 'cache_stopped', 'cross_site', 'unsupported_media_type', 'invalid_request', 'settings_unavailable',
    'organizations_unavailable', 'not_editable', 'conflict', 'too_many_writes', 'settings_full', 'settings_unwritable']);
  const FIELD_FOOT = 'Not saved. Fix the marked field.';
  const CONFLICT_FOOT = 'Not saved. Another device saved first. Your other changes are kept.';
  const CONFLICT_FIELD = 'Changed from another device. Showing the latest; check and save again.';
  const ORGANIZATIONS_CONFLICT_FOOT = 'Not saved. Another device changed the organizations first. The list now shows theirs; check it, then save again.';
  // A card's Save keeps the reader's changes after a refusal.
  const KEPT = ' Your changes are kept until you reload.';
  const SIGN_IN_FOOT = 'Sign in to CPA’s management console on this address with “Remember password” ticked, then save again.' + KEPT;
  const LOST = 'No answer came back, so this may or may not have saved. Saving again is safe: a save that already landed is not applied twice.';
  const COUNTED = ' Each refused try counts toward CPA’s limit of five failed sign-ins, after which it locks this address out of management for 30 minutes.';

  function fieldMessage(code) {
    switch (code) {
      case 'invalid_monthly_usd': return AMOUNT_MESSAGE;
      case 'invalid_renews':
      case 'invalid_date': return 'Enter a real date between 2000 and 2099.';
      case 'invalid_reading_amount': return READING_AMOUNT_MESSAGE;
      case 'invalid_reading_time': return READING_TIME_REFUSED;
      case 'reading_before_refill': return 'This is before the credit last refilled. Enter a reading taken since.';
      case 'invalid_label': return LABEL_MESSAGE;
      case 'duplicate_label': return DUPLICATE_LABEL_MESSAGE;
      case 'invalid_organization_id': return ORGANIZATION_ID_MESSAGE;
      case 'duplicate_organization': return DUPLICATE_ORGANIZATION_MESSAGE;
      case 'too_many_organizations': return tooManyOrganizations(16);
      case 'unknown_id': return 'This organization is no longer listed. Cancel, then select Refresh view to see the current list.';
      // The plugin cannot say which of the two rules a key broke.
      case 'invalid_credentials': return 'Quota Cache refused these keys: each must be a CPA auth index of 16 lower-case hex digits, and the billing accounts list 16 keys at most in all. Take one off before assigning another.';
      case 'duplicate_credential': return 'A key belongs to one billing account at most, and one of these is already another billing account’s. Remove it from that one too, then save again.';
      default: return 'Check this value.';
    }
  }
  // "in a minute" from a Retry-After header in seconds; a minute when absent.
  function retryText(header) {
    const seconds = /^\d{1,6}$/.test(String(header || '').trim()) ? Number(header) : 60;
    return seconds <= 60 ? 'in a minute' : 'in ' + Math.ceil(seconds / 60) + ' minutes';
  }
  // The foot's sentence for a save that did not save. Each is proof nothing
  // was written: the plugin answers a code only before it commits, or after a
  // commit that failed and changed nothing.
  function saveErrorText(code, status, retryAfter) {
    switch (code) {
      case 'cache_stopped': return 'Quota Cache is stopped, so nothing was saved. Turn it back on in CPA, then save again.';
      case 'cross_site': return 'Quota Cache refused this request because it did not come from this page. Nothing was saved.';
      case 'unsupported_media_type':
      case 'invalid_request': return 'Quota Cache could not read this save, so nothing was saved. Reload the page and try again.';
      case 'settings_unavailable': return 'Quota Cache cannot read its saved settings, so nothing was saved.';
      case 'organizations_unavailable': return 'Quota Cache cannot read its organizations file, so nothing was saved.';
      case 'settings_unwritable': return 'Quota Cache could not write its file. Nothing was saved; try again.';
      case 'settings_full': return 'Quota Cache’s saved settings are full. Remove saved values for organizations and accounts no longer in use, then save again.';
      case 'too_many_writes': return 'Too many saves in the last minute, so nothing was saved. Try again ' + retryText(retryAfter) + '.';
      case 'not_editable': return 'Some of these can no longer be edited here. Nothing was saved.';
      case 'conflict': return CONFLICT_FOOT;
      case 'route_missing': return 'This server did not offer the save route, so nothing was saved. Reload the page; if this persists, check that Quota Cache 0.2.0 or newer is loaded.';
      case 'no_session': return SIGN_IN_FOOT;
      default:
        if (FIELD_CODES.has(code) || OPERATION_CODES.has(code)) return FIELD_FOOT;
        return status >= 400 && status < 500 ? 'Something between this page and CPA refused the save (HTTP ' + status + '). Nothing was saved.' : LOST;
    }
  }
  // Why a save was refused before or by CPA, from the remembered refusal.
  // over says a lockout has run out.
  function refusedText(record, over) {
    switch (record && record.reason) {
      case 'banned':
        if (over) return 'CPA’s lockout of this address after repeated failed sign-ins should be over.' + KEPT + COUNTED;
        return 'CPA is refusing management requests from this address until about ' + new Date(record.until * 1000).toLocaleTimeString([], {hour: 'numeric', minute: '2-digit'}) + ' after repeated failed sign-ins, so nothing was saved.' + KEPT;
      case 'remote': return 'CPA accepts management sign-ins only on the machine it runs on, so nothing was saved. Open Quota Cache on that machine instead.';
      case 'off': return 'CPA’s management API is switched off on this server, so nothing was saved.';
      case 'refused': return 'CPA refused the remembered management key, so nothing was saved.' + KEPT + ' Sign in to CPA’s management console again on this address with “Remember password” ticked, then save again.' + COUNTED;
      default: return 'Something in front of CPA refused the save' + (record && record.status ? ' (HTTP ' + record.status + ')' : '') + ', so nothing was saved.' + KEPT + COUNTED;
    }
  }
  // What a remembered refusal does to Save: {block} keeps it off whatever the
  // fields say, {note} leaves it on and says what pressing it does; null for
  // no refusal. active is app.js's banned, whether a lockout still runs. A key
  // CPA itself refused is never sent again by a save, so Save stays off until
  // the console holds another; so it does while a lockout runs. Any other refusal
  // was not about the key (a lockout that is over, a proxy in front of CPA),
  // and pressing Save is then the one deliberate try that clears it, as
  // Refresh view is for the status, which is disabled while a card is open.
  function refusalHold(record, active) {
    if (!record) return null;
    if (record.reason === 'refused') return {block: refusedText(record) + ' Save stays off until the console holds a different key. Only Refresh view, once no card is open, sends this key again.'};
    if (record.reason === 'banned' && active(record)) return {block: refusedText(record) + ' Save turns back on then.'};
    return {note: refusedText(record, record.reason === 'banned') + ' Select Save to try once more.'};
  }
  const isObject = value => value !== null && typeof value === 'object' && !Array.isArray(value);
  const strings = value => (Array.isArray(value) ? value.filter(item => typeof item === 'string') : []);
  // What a save came to, from what send() got back: {kind: 'blocked',
  // reason: 'session'} or {kind: 'blocked', reason: 'refused', record} when
  // nothing was sent; {kind: 'lost'} when no answer came; {kind: 'refused',
  // record} for a 401 or 403; else {kind: 'answer', status, body,
  // retryAfter}.
  function outcomeOf(answer) {
    const failed = (code, status, extra) => Object.assign({kind: 'failed', code, text: saveErrorText(code, status, answer.retryAfter), signIn: false}, extra || {});
    if (answer.kind === 'blocked') return answer.reason === 'session' ? Object.assign(failed('no_session', 0), {signIn: true}) : {kind: 'failed', code: 'refused', text: refusedText(answer.record, false), signIn: true};
    if (answer.kind === 'lost') return {kind: 'lost', text: LOST};
    if (answer.kind === 'refused') return {kind: 'failed', code: 'refused', text: refusedText(answer.record, false), signIn: true};
    const body = isObject(answer.body) ? answer.body : null;
    if (answer.status === 200) {
      // The plugin answers 200 only with a body; an unreadable one is that
      // answer lost on the way back.
      if (body === null || body.ok !== true) return {kind: 'lost', text: LOST};
      return {
        kind: 'saved', unchanged: body.unchanged === true, revision: typeof body.revision === 'string' ? body.revision : '',
        settings: isObject(body.settings) ? body.settings : {}, organizations: Array.isArray(body.organizations) ? body.organizations : null,
      };
    }
    const code = body !== null && typeof body.error === 'string' ? body.error : '';
    if (answer.status === 404) return failed('route_missing', 404);
    // Not the plugin's answer: a 4xx is something in front of it turning the
    // request away; anything else is an answer lost.
    if (!PLUGIN_CODES.has(code)) return answer.status >= 400 && answer.status < 500 ? failed('', answer.status) : {kind: 'lost', text: LOST};
    if (code === 'conflict') {
      return {kind: 'conflict', ids: strings(body.conflicts), current: isObject(body.current) ? body.current : {}, revision: typeof body.revision === 'string' ? body.revision : '',
        organizations: Array.isArray(body.organizations) ? body.organizations : null, text: CONFLICT_FOOT};
    }
    if (FIELD_CODES.has(code) && typeof body.id === 'string' && typeof body.field === 'string') return {kind: 'field', code, id: body.id, field: body.field, text: fieldMessage(code)};
    if (OPERATION_CODES.has(code) && Number.isInteger(body.op)) return {kind: 'operation', code, op: body.op, field: typeof body.field === 'string' ? body.field : '', text: fieldMessage(code)};
    if (code === 'not_editable') return failed(code, answer.status, {ids: strings(body.ids).length ? strings(body.ids) : strings([body.id])});
    return failed(code, answer.status);
  }

  // ---------------------------------------------------------------------------
  // Saved values

  const plural = (count, one, many) => count + ' ' + (count === 1 ? one : many);
  // The saved values of organizations no longer listed: api_credits' orphans,
  // or, while no organization is listed and api_credits is null, the
  // editor's.
  function creditOrphansOf(doc, editor) {
    if (isObject(doc)) return Array.isArray(doc.orphans) ? doc.orphans : [];
    return isObject(editor) && Array.isArray(editor.api_credit_orphans) ? editor.api_credit_orphans : [];
  }
  // The saved values while the organizations file cannot be read: no
  // orphans, since they may belong to organizations in the file, so they are
  // shown and never offered to clear.
  const heldCreditsOf = editor => (isObject(editor) && Array.isArray(editor.held_api_credits) ? editor.held_api_credits : []);
  // What to do about a settings file Quota Cache cannot read, named file. A
  // good copy put back keeps what was saved here, so it comes first. Moved
  // aside, the file is gone at the next view update, and Quota Cache starts
  // empty and editable.
  function settingsUnreadableText(file) {
    return 'Quota Cache cannot read its saved settings, so no value saved here applies. To keep the values saved here, put back a good copy of ' + file + '. ' +
      'Moving it aside instead starts Quota Cache empty, and every value saved here has to be entered again.';
  }

  // ---------------------------------------------------------------------------
  // Providers

  // The organizations a lane's meter saw in traffic that none listed, newest
  // first, as {organizationId, requests, lastSeenEpoch}: the published
  // state's own list while there is one, else the meter file's, which the
  // meter keeps while no organization is listed and the lane publishes
  // nothing. One already listed, as just after an add the state has not
  // caught up with, is left out. listedOf names what an item lists: its
  // organization, or a Google billing account's keys, which the Google meter
  // counts as its organizations.
  function seenInTraffic(state, meter, items, listedOf = item => [item.organization_id]) {
    const listed = new Set((Array.isArray(items) ? items : []).filter(isObject).flatMap(listedOf));
    const doc = isObject(state) && isObject(state.api_credits) ? state.api_credits : null;
    const seen = doc
      ? (Array.isArray(doc.unlinked) ? doc.unlinked : []).filter(one => isObject(one) && one.reason === 'notConfigured')
        .map(one => ({organizationId: one.organizationId, requests: one.requests, lastSeenEpoch: one.lastSeenEpoch}))
      : (isObject(meter) && Array.isArray(meter.unlinked) ? meter.unlinked : []).filter(isObject)
        .map(one => ({organizationId: one.organization_id, requests: one.requests, lastSeenEpoch: Date.parse(one.last_seen_at) / 1000}));
    return seen.filter(one => typeof one.organizationId === 'string' && one.organizationId !== '' && !listed.has(one.organizationId))
      .map(one => ({organizationId: one.organizationId, requests: Number.isInteger(one.requests) ? one.requests : 0, lastSeenEpoch: Number.isFinite(one.lastSeenEpoch) ? Math.floor(one.lastSeenEpoch) : null}));
  }
  // How long ago an instant was, as the status's own times say it: "5
  // minutes ago".
  function agoText(epoch, now) {
    const seconds = Math.max(0, now - epoch);
    const units = seconds < 60 ? [seconds, 'second'] : seconds < 3600 ? [Math.round(seconds / 60), 'minute'] : seconds < 86400 ? [Math.round(seconds / 3600), 'hour'] : [Math.round(seconds / 86400), 'day'];
    return new Intl.RelativeTimeFormat(undefined, {numeric: 'auto'}).format(-units[0], units[1]);
  }

  // Each API credit's lane: the status keys its two cards read, their
  // sections, the prefixes of their controls' ids, the batches they send, the
  // files they name, and their words. Claude's are the page's words as they
  // were before the OpenAI API credit had cards of its own; OpenAI's name API
  // Platform where Claude's name Console, and the organization as OpenAI's
  // responses name it. meterKey names the meter whose unlisted organizations
  // the organizations card offers to add: OpenAI's organization is named
  // nowhere the operator can copy it from, so the card is where they find it.
  // Claude's meter panel lists its own. Claude's API credit card shows
  // whenever its editor does; OpenAI's only once it has something to show.
  //
  // Google's lane lists Cloud Billing accounts, each with the keys whose
  // traffic it pays for, which the Google meter counts by CPA auth index: no
  // response names a billing account, so its card offers the keys seen in
  // traffic to assign. Its credit stacks (stacking): each month's grant is
  // added to what is left, so its card says left of available and what the
  // next grant adds, and its reading is never before a refill.
  //
  // ORGANIZATION_WORDS are the words Claude's and OpenAI's lanes share,
  // which name organizations that refill each cycle.
  const ORGANIZATION_WORDS = Object.freeze({
    noun: Object.freeze(['organization', 'organizations']), aNoun: 'an organization', rowNoun: 'Organization',
    orgsCounted: ' · their API credit is counted below',
    addLabel: 'Add organization', addRowTitle: 'Add an organization', editLabel: 'Edit organizations',
    labelHelp: 'Up to 64 characters, not used by another organization.',
    removeNote: '', orgsUnreadable: organizationsUnreadableText,
    unknownId: 'This organization is no longer listed. Cancel, then select Refresh view to see the current list.',
    noneYet: 'No organizations yet', noneCountedRemedy: ': set each one’s monthly credit and refill date',
    tooOld: 'over 31 days old; not used', notEditable: 'This organization cannot be edited here.', noReading: 'None this cycle',
    refillNoun: 'refill date', refillLabel: 'Refills on, UTC', refillColumn: 'Refills (UTC)', refillVerb: 'Refills',
    stacking: false,
  });
  const PROVIDERS = Object.freeze({
    claude: Object.freeze({
      ...ORGANIZATION_WORDS,
      stateKey: 'credit_state', editorKey: 'editor', meterKey: null,
      orgsSection: 'organizations', orgsHeading: 'Organizations',
      creditsSection: 'api-credits', creditsHeading: 'Claude API credits', creditsCardAlways: true,
      ids: Object.freeze({org: 'qc-org', credit: 'qc-credit', reading: 'qc-reading-'}),
      rules: CLAUDE_RULES, creditsKind: 'apiCredits',
      files: Object.freeze({organizations: '.organizations.json', settings: '.settings.json'}),
      orgNoun: Object.freeze(['Claude Console organization', 'Claude Console organizations']),
      orgsLabel: 'Claude Console organizations',
      orgsHint: 'Claude Console organizations whose API credit Quota Cache counts',
      idLabel: 'Organization ID',
      shortId: shortOrganizationID,
      idHelp: () => 'Console → Settings → Organization. It is not a secret.',
      idWarning: () => null,
      orgsEmpty: Object.freeze(['No Console organizations yet. Add one to start counting its API credit.']),
      orgsFoot: 'Set each organization’s monthly credit, refill date and Console reading in Claude API credits below. Renaming an organization keeps its values. Removing one keeps them as an orphan you can clear there.',
      orgsEditHelp: 'Save applies every change together, or none of them. An Organization ID cannot be changed: a different ID is a different organization, so remove this one and add the other.',
      sameOrganization: 'the same Organization ID',
      orgsSaved: '. Claude API credits below lists them from the next view update.',
      listedUnder: 'Organizations',
      noneListed: 'No Claude Console organizations yet. Add one under Organizations above, then set its monthly credit and refill date here.',
      noneReadable: 'No Claude Console organizations are listed: Quota Cache cannot read its organizations file. Organizations can be added above once it can read that file again.',
      creditsLabel: 'Claude API credits by organization',
      creditsFormLabel: 'Monthly credits, refill dates and Console readings',
      readingNoun: 'Console reading', aReading: 'a Console reading', readingLeft: 'Left in Console',
      readingHelp: 'From Console → Settings → Billing, Promotional credits: the amount left.',
      refillDay: 'Today is the refill day. Enter the reading after the new credit shows in Console.',
      words: CONSOLE_WORDS,
      otherOrganization: 'for another Organization ID; not used',
      monthlyHelp: '', refillHelp: '',
      creditsEditHelp: 'A refill date repeats on that day every month, at 00:00 UTC. Labels and Organization IDs are edited under Organizations.',
      creditsFootIntro: 'You set monthly credits, refill dates and Console readings here, and organizations above. ',
      creditsFoot: pricedOn => 'Spend is metered from CPA traffic and priced at Anthropic’s list prices' + (pricedOn ? ' of ' + pricedOn : '') + '. Quota Glance 0.8.0 or newer shows these figures, and Reset Priority routes by them when its API-credit routing is on.',
      creditsSaved: '. Quota Glance 0.8.0 or newer shows them from its next read of the cache.',
      statusLink: 'Enter Console reading',
    }),
    openai: Object.freeze({
      ...ORGANIZATION_WORDS,
      stateKey: 'openai_credits', editorKey: 'openai_editor', meterKey: 'openai_meter',
      orgsSection: 'openai-organizations', orgsHeading: 'OpenAI organizations',
      creditsSection: 'openai-api-credits', creditsHeading: 'OpenAI API credits', creditsCardAlways: false,
      ids: Object.freeze({org: 'qc-oai-org', credit: 'qc-oai-credit', reading: 'qc-oai-reading-'}),
      rules: OPENAI_RULES, creditsKind: 'openaiApiCredits',
      files: Object.freeze({organizations: '.openai-organizations.json', settings: '.openai-settings.json'}),
      orgNoun: Object.freeze(['OpenAI API organization', 'OpenAI API organizations']),
      orgsLabel: 'OpenAI API organizations',
      orgsHint: 'OpenAI API organizations whose monthly credit Quota Cache counts',
      idLabel: 'Organization in responses',
      shortId: shortOpenAIOrganization,
      idHelp: seen => 'What OpenAI’s openai-organization response header names. It is not the org-… Organization ID, and not a secret.' + (seen ? ' Pick one seen in traffic below, or type it.' : ''),
      idWarning: typed => (/^org-[A-Za-z0-9]{20,}$/.test(String(typed).trim())
        ? 'This looks like the Organization ID from API Platform settings. OpenAI’s responses name the organization differently, so traffic would not match it.' : null),
      orgsEmpty: Object.freeze([
        'No OpenAI API organizations yet. Send a request through the openai-compatibility entry that uses your OpenAI API key: the organization OpenAI’s responses name then appears below under Seen in traffic, ready to add. You can also type it. Spend is counted from when the organization is added.',
        'For a personal organization, OpenAI’s responses have been seen to name it user- followed by 24 letters and digits. This appears to be your user ID, shown in API Platform’s profile settings, but OpenAI does not document it.',
      ]),
      orgsFoot: 'Set each organization’s monthly credit, refill date and API Platform reading in OpenAI API credits below. Renaming an organization keeps its values. Removing one keeps them as an orphan you can clear there.',
      orgsEditHelp: 'Save applies every change together, or none of them. An organization’s name in responses cannot be changed: a different name is a different organization, so remove this one and add the other.',
      sameOrganization: 'the same organization',
      orgsSaved: '. OpenAI API credits below lists them from the next view update.',
      listedUnder: 'OpenAI organizations',
      noneListed: 'No OpenAI API organizations yet. Add one under OpenAI organizations above, then set its monthly credit and refill date here.',
      noneReadable: 'No OpenAI API organizations are listed: Quota Cache cannot read its OpenAI organizations file. Organizations can be added above once it can read that file again.',
      creditsLabel: 'OpenAI API credits by organization',
      creditsFormLabel: 'Monthly credits, refill dates and API Platform readings',
      readingNoun: 'API Platform reading', aReading: 'an API Platform reading', readingLeft: 'Left in API Platform',
      readingHelp: 'From API Platform’s billing settings. Where your account has a Credit grants page, it lists each grant with what is left of it; OpenAI does not document it for this credit. ' +
        'If you read the billing overview’s credit balance instead, subtract any credits you bought.',
      refillDay: 'Today is the refill day. Enter the reading after the new credit shows in API Platform.',
      words: Object.freeze({amount: 'Enter the amount API Platform shows, like 143.20.', empty: 'Enter the amount API Platform shows.'}),
      otherOrganization: 'for another organization; not used',
      monthlyHelp: 'Pro: $100, $200 or $500 by plan. Business: $20 per paid Standard seat and $100 per paid Premium seat, shared by the workspace, at most $500 a month. ' +
        'A first grant is prorated: enter what this cycle granted, or an API Platform reading.',
      refillHelp: 'The day your ChatGPT subscription renews; only the day of the month is used.',
      creditsEditHelp: 'A refill date repeats on that day every month, at 00:00 UTC. Labels and organizations are edited under OpenAI organizations.',
      creditsFootIntro: 'You set monthly credits, refill dates and API Platform readings here, and organizations above. ',
      // Where OpenAI's cost report gives an organization's settled days, the
      // last of them through (a UTC day), they are its figure and every
      // other day is metered: those after, and those before a day the report
      // lacks. covers names the organizations it covers when the card lists
      // others, whose spend is all metered. What the meter leaves out is in
      // the report, so it is then said of the metered part.
      creditsFoot: (pricedOn, through, covers) => (!through ? 'Spend'
        : (covers ? 'For ' + covers + ', spend' : 'Spend') + ' on the days OpenAI’s cost report covers, through ' + through + ' (UTC), is its figure; all other spend') +
        ' is metered from openai-compatibility traffic and priced at OpenAI’s list prices' + (pricedOn ? ' of ' + pricedOn : '') +
        ' (Standard, Flex, Fast and Ultrafast; long context over 272K input tokens). ' + (through ? 'In the metered part, built-in' : 'Built-in') + ' tool calls, storage and the 10% regional-processing uplift are not counted; complimentary data-sharing tokens are counted as if billed. ' +
        'Quota Glance 0.11.0 or newer shows these figures; Reset Priority does not route on them.',
      creditsSaved: '. Quota Glance 0.11.0 or newer shows them from its next read of the cache.',
      statusLink: 'Enter API Platform reading',
    }),
    google: Object.freeze({
      stateKey: 'google_credits', editorKey: 'google_editor', meterKey: 'google_meter',
      orgsSection: 'google-billing-accounts', orgsHeading: 'Google billing accounts',
      creditsSection: 'google-cloud-credits', creditsHeading: 'Google Cloud credits', creditsCardAlways: false,
      ids: Object.freeze({org: 'qc-gcb-org', credit: 'qc-gcb-credit', reading: 'qc-gcb-reading-'}),
      rules: GOOGLE_RULES, creditsKind: 'googleCloudCredits',
      files: Object.freeze({organizations: '.google-organizations.json', settings: '.google-settings.json'}),
      noun: Object.freeze(['billing account', 'billing accounts']), aNoun: 'a billing account', rowNoun: 'Billing account',
      orgNoun: Object.freeze(['Cloud Billing account', 'Cloud Billing accounts']),
      orgsLabel: 'Google Cloud Billing accounts',
      orgsHint: 'Cloud Billing accounts whose Google Cloud credit Quota Cache counts, each with its keys',
      orgsCounted: ' · their Google Cloud credit is counted below',
      idLabel: 'Billing account ID',
      // 18 characters, shown whole.
      shortId: id => id,
      idHelp: () => 'From the Google Cloud console → Billing → My Billing Accounts: 18 characters, like 010101-F0FFF0-10XX01, in any case. It is not a secret.',
      idWarning: () => null,
      addLabel: 'Add billing account', addRowTitle: 'Add a billing account', editLabel: 'Edit billing accounts',
      labelHelp: 'Up to 64 characters, not used by another billing account.',
      orgsEmpty: Object.freeze([
        'No Google billing accounts yet. Add the Cloud Billing account your Google AI plan’s monthly credit is applied to, then assign it the Gemini API keys whose projects bill to it.',
        'Each key is listed below under Seen in traffic, by its CPA auth index, once it has carried a request through CPA. A key is counted from when it is assigned.',
      ]),
      orgsFoot: 'Assign each billing account the keys whose projects bill to it, under Seen in traffic; a key belongs to one billing account at most. Set each one’s monthly credit, grant date and AI Studio reading in Google Cloud credits below. ' +
        'Renaming a billing account keeps its values and keys. Removing one keeps its values as an orphan you can clear there.',
      orgsEditHelp: 'Save applies every change together, or none of them. A billing account ID cannot be changed: a different ID is a different billing account, so remove this one, add the other, and assign it the keys in the same save. ' +
        'To move a key, remove it from one billing account and assign it to the other before saving, then enter a new AI Studio reading for both: a reading entered before a billing account’s keys changed is not used.',
      sameOrganization: 'the same billing account ID',
      removeNote: ' Assign its keys to another billing account before saving to keep counting them. ' + KEY_LEFT_UNASSIGNED,
      orgsUnreadable: file => 'Quota Cache cannot read its Google organizations file, so no billing account is listed, no key is counted, and editing them here is unavailable. Fix the file’s owner or permissions, or move ' +
        file + ' aside and add the billing accounts and their keys again. The page picks that up within a few seconds.',
      unknownId: 'This billing account is no longer listed. Cancel, then select Refresh view to see the current list.',
      orgsSaved: '. Google Cloud credits below lists them from the next view update.',
      listedUnder: 'Google billing accounts',
      noneYet: 'No billing accounts yet',
      noneListed: 'No Google billing accounts yet. Add one under Google billing accounts above, then set its monthly credit, grant date and AI Studio reading here.',
      noneReadable: 'No Google billing accounts are listed: Quota Cache cannot read its Google organizations file. Billing accounts can be added above once it can read that file again.',
      noneCountedRemedy: ': set each one’s monthly credit and grant date, and enter an AI Studio reading',
      creditsLabel: 'Google Cloud credits by billing account',
      creditsFormLabel: 'Monthly credits, grant dates and AI Studio readings',
      readingNoun: 'AI Studio reading', aReading: 'an AI Studio reading', readingLeft: 'Left in AI Studio',
      readingHelp: 'From AI Studio → Billing: the promotional credit it says is left. Google’s credit carries over from month to month, so the estimate starts from a reading and adds each grant after it. ' +
        'Enter US dollars: on a billing account in another currency, add up each grant’s Percentage remaining in Cloud console → Billing → Credits times its US dollar amount (one untouched $100 grant is $100.00).',
      refillDay: 'Today is a grant day. If AI Studio does not show today’s grant yet, enter the reading once it does.',
      words: Object.freeze({amount: 'Enter the amount AI Studio shows, like 143.20.', empty: 'Enter the amount AI Studio shows.', stacking: true}),
      otherOrganization: 'for another billing account; not used',
      tooOld: 'over 40 days old; not used', notEditable: 'This billing account cannot be edited here.', noReading: 'None yet',
      refillNoun: 'grant date', refillLabel: 'Grant date, UTC', refillColumn: 'Next grant (UTC)', refillVerb: 'Grants arrive',
      stacking: true,
      monthlyHelp: 'What your Google AI plan grants each month: Ultra 20x $100, Ultra 5x $40, Pro $10.',
      refillHelp: 'The monthly anniversary of your first claim, shown in AI Studio Billing: each grant there expires a year later on that day. Only the day of the month is used.',
      creditsEditHelp: 'A grant date repeats on that day every month, at 00:00 UTC. Labels, billing account IDs and keys are edited under Google billing accounts.',
      creditsFootIntro: 'You set monthly credits, grant dates and AI Studio readings here, and billing accounts and their keys above. ',
      creditsFoot: pricedOn => 'Each month’s grant is added to what is left, up to 12 grants’ worth: left is out of what was available after the latest grant, and the next grant adds to it. ' +
        'After a plan change, set the new monthly credit and enter an AI Studio reading after each grant for the next 12 months. ' +
        'Spend is metered from Gemini API-key traffic and priced at the Gemini API’s list prices' + (pricedOn ? ' of ' + pricedOn : '') +
        ' (Standard, Flex and Priority). Vertex AI usage is counted but not priced; grounding and context-cache storage are not counted. Quota Glance 0.15.0 or newer shows these figures; Reset Priority does not route on them.',
      creditsSaved: '. Quota Glance 0.15.0 or newer shows them from its next read of the cache.',
      statusLink: 'Enter AI Studio reading',
    }),
  });

  // The API credit card's head while organizations are counted: what is left
  // across them, and the soonest refill, naming each account by label(id). A
  // stacking credit's (Google's) is left of what was available after each
  // one's latest grant, and its next refill is a grant that adds to it.
  function poolHint(doc, p, label) {
    const pool = doc.pool || {};
    const refill = isObject(pool.nextRefill) ? pool.nextRefill : null;
    const names = refill ? strings(refill.accountIds).map(label).join(', ') + ' ' + utcDay(refill.refillAtEpoch) : '';
    const across = ' across ' + plural(pool.countedCount, p.noun[0], p.noun[1]);
    if (p.stacking) {
      return (pool.lowerBound ? '≤ ' : '≈ ') + pool.leftText + ' left of ' + (pool.availableText || pool.monthlyCreditText) + ' available' + across + (refill ? ' · next grant ' + names + ' adds ' + refill.gainText : '');
    }
    return (pool.lowerBound ? '≤ ' : '≈ ') + pool.leftText + ' left of ' + pool.monthlyCreditText + across + (refill ? ' · next refill ' + names + ', +' + refill.gainText : '');
  }
  // The API credit card's total row: [what is counted, the figures]. On a
  // bound, used is at least what it says and left at most, as each row says
  // them. Spend missing from before a stacking credit's grant lowers what was
  // available after it, so what was used of that is no bound: only left is. It
  // is never full again, so it says what the next grant adds instead of when
  // everything is refilled.
  function poolTotal(pool, p) {
    const atLeast = pool.lowerBound && !p.stacking ? '≥' : '≈';
    const approx = pool.lowerBound ? '≤' : '≈';
    const counted = (pool.countedCount === pool.accountCount ? 'All ' + plural(pool.accountCount, p.noun[0], p.noun[1]) : pool.countedCount + ' of ' + pool.accountCount + ' ' + p.noun[1] + ' counted') + ':';
    if (p.stacking) {
      const refill = isObject(pool.nextRefill) ? pool.nextRefill : null;
      return [counted, ' ' + atLeast + ' ' + pool.usedText + ' used of ' + (pool.availableText || pool.monthlyCreditText) + ' available · ' + approx + ' ' + pool.leftText + ' left' +
        (refill ? ' · the next grant, ' + utcDay(refill.refillAtEpoch) + ', adds ' + refill.gainText : '')];
    }
    return [counted, ' ' + atLeast + ' ' + pool.usedText + ' used of ' + pool.monthlyCreditText + ' this cycle · ' + approx + ' ' + pool.leftText + ' left' +
      (typeof pool.fullAtEpoch === 'number' ? ' · all refilled by ' + utcDay(pool.fullAtEpoch) : '')];
  }
  // An account's monthly credit as its row prints it: the state's text, else,
  // for a pending account, whose state stops before it, the amount saved on
  // the page; "" when neither is there.
  function monthlyCreditTextOf(account) {
    if (account.monthlyCreditText) return account.monthlyCreditText;
    const saved = isObject(account.settings) ? account.settings.monthlyUsd : '';
    return typeof saved === 'string' && MONTHLY_USD.test(saved) ? moneyText(saved) : '';
  }
  // What an account's credit used is taken against: its monthly credit, or a
  // stacking credit's available, what it held after its latest grant.
  const creditOf = (account, p) => (p.stacking && account.availableText ? account.availableText + ' available' : account.monthlyCreditText);
  // The days of an OpenAI account's window that OpenAI's cost report covers,
  // [fromEpoch, throughEpoch) in whole UTC days: what the report says was
  // spent on them, beside what the meter priced them at, and that the days
  // after are metered. Null for anything else.
  function costReportText(report) {
    if (!isObject(report) || !Number.isInteger(report.fromEpoch) || !Number.isInteger(report.throughEpoch) || report.throughEpoch <= report.fromEpoch) return null;
    const last = report.throughEpoch - 86400;
    const days = last > report.fromEpoch ? utcDay(report.fromEpoch) + ' – ' + utcDay(last) : utcDay(report.fromEpoch);
    return days + ' (UTC) from OpenAI’s cost report: ' + report.spentText + ', where the meter had ' + report.meteredText + '; metered since';
  }
  // The last day OpenAI's cost report gives the card's spend for, a UTC day,
  // the latest among the accounts it covers; "" when it covers none.
  function costReportThrough(accounts) {
    const days = accounts.map(account => account.costReport)
      .filter(report => isObject(report) && Number.isInteger(report.fromEpoch) && Number.isInteger(report.throughEpoch) && report.throughEpoch > report.fromEpoch)
      .map(report => report.throughEpoch - 86400);
    return days.length > 0 ? utcDay(Math.max(...days)) : '';
  }
  // An account's state, as its row's pill says it: [words, tone]. p's words
  // name the refill date (Google's is a grant date), and only Google's
  // account can lack just a reading, or have its requests refused for an
  // empty Prepay balance (prepayEmpty), which pauses its credit while it
  // stays counted, ok or stale: said first, in red, as Quota Glance's chip
  // says it.
  function statePill(account, p = PROVIDERS.claude) {
    const issues = Array.isArray(account.dataIssues) ? account.dataIssues : [];
    if ((account.state === 'ok' || account.state === 'stale') && issues.includes('prepayEmpty')) return ['Prepay empty', 'error'];
    switch (account.state) {
      case 'ok': return account.level === 'critical' ? ['Critical', 'error'] : account.level === 'low' ? ['Low', 'warn'] : ['OK', 'ok'];
      case 'stale': return ['Stale', 'warn'];
      case 'out': return ['Out', 'error'];
      case 'needsSettings': {
        const credit = issues.includes('needsCredit');
        const date = issues.includes('needsRefillDate');
        if (credit) return [date ? 'Needs credit and date' : 'Needs credit', 'warn'];
        return [date || !issues.includes('needsReading') ? 'Needs ' + p.refillNoun : 'Needs reading', 'warn'];
      }
      case 'pending': return ['Pending', ''];
      default: return [account.state || 'Unknown', ''];
    }
  }

  // The rules above, for scripts/tests/editor.test.mjs, openai.test.mjs and
  // google.test.mjs.
  const logic = Object.freeze({
    readMoney, moneyText, sameAmount, readDate, dateEpoch, utcDay, cycleOn, cycleText, refillRule, ordinal, localInstant, localInputValue, newReadingAt, rfc3339, utcClock,
    READING_MAX_AGE, READING_MAX_AHEAD, AMOUNT_MESSAGE, READING_AMOUNT_MESSAGE, READING_TIME_MESSAGE, READING_TIME_REFUSED, creditField, refillField, renewalField, readingField,
    creditRow, emptyDraft, editCredit, markRemoved, creditPlan, reconcileCredits, reconcileRenewals, editRenewal, renewalPlan, dropConflicts, dropRefused, refusedRowsText,
    liveOrphans, orphanAfterConflict, newerRevision,
    overlaid, conflictFields, normalizeOrganizationID, validOrganizationLabel, emptyOrganizationsDraft, organizationsPlan, organizationsAfterConflict, organizationsHeld, organizationsConflictText, removeQuestion,
    configIgnoredText, organizationsUnreadableText, shortOrganizationID, shortCredentialID, creditsEditLabel, noneCountedText, FIELD_CODES, OPERATION_CODES, PLUGIN_CODES, FIELD_FOOT, CONFLICT_FOOT, CONFLICT_FIELD, SIGN_IN_FOOT, LOST,
    fieldMessage, saveErrorText, refusedText, refusalHold, retryText, outcomeOf, creditOrphansOf, heldCreditsOf, settingsUnreadableText,
    normalizeOpenAIOrganization, shortOpenAIOrganization, CLAUDE_RULES, OPENAI_RULES, PROVIDERS, seenInTraffic, agoText,
    normalizeGoogleBillingAccount, validGoogleCredential, MAX_GOOGLE_CREDENTIALS, GOOGLE_RULES, credentialPlan, freedKeys, KEY_LEFT_UNASSIGNED, keysOf, poolHint, poolTotal, creditOf, costReportText, costReportThrough, monthlyCreditTextOf, statePill,
  });

  // ---------------------------------------------------------------------------
  // The page

  if (!page || typeof document === 'undefined') {
    if (page && typeof page.attach === 'function') page.attach(Object.freeze({render() {}, editing: () => false, logic}));
    return;
  }

  const SETTINGS_PATH = '/v0/management/plugins/quota-cache/settings';
  const DISMISSED_NAME = 'quota-cache.dismissed';
  const LIMITS = {maxApiCreditItems: 16, maxRenewalItems: 32, maxBytes: 4096, maxOrganizations: 16, maxOrganizationOps: 16};
  const SAVED_FOR = 20000;
  const $ = id => document.getElementById(id);
  // An element of a form not yet in the page, by id.
  const within = (root, id) => root.querySelector('#' + CSS.escape(id));
  const nowSeconds = () => Math.floor(Date.now() / 1000);

  // A node with attributes and children. Attribute values are set as
  // attributes or, for value, checked, disabled and hidden, as properties;
  // listeners go in on. Text is always a text node.
  function h(tag, attributes, ...children) {
    const element = document.createElement(tag);
    for (const [name, value] of Object.entries(attributes || {})) {
      if (value === undefined || value === null || value === false) continue;
      if (name === 'on') { for (const [type, listener] of Object.entries(value)) element.addEventListener(type, listener); continue; }
      if (name === 'value' || name === 'checked' || name === 'disabled' || name === 'hidden') element[name] = value;
      else element.setAttribute(name, value === true ? '' : String(value));
    }
    for (const child of children.flat(Infinity)) {
      if (child === null || child === undefined || child === false || child === '') continue;
      element.append(typeof child === 'string' ? document.createTextNode(child) : child);
    }
    return element;
  }
  const sep = () => h('span', {class: 'sep', 'aria-hidden': 'true'}, '·');
  const setMark = () => h('span', {class: 'mark', 'aria-hidden': 'true'});
  const secondary = (...children) => h('span', {class: 'secondary'}, ...children);
  const muted = text => h('span', {class: 'muted'}, text);
  function pencil() {
    const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
    svg.setAttribute('class', 'ico'); svg.setAttribute('viewBox', '0 0 12 12'); svg.setAttribute('fill', 'none'); svg.setAttribute('aria-hidden', 'true');
    const path = document.createElementNS('http://www.w3.org/2000/svg', 'path');
    path.setAttribute('d', 'M8.4 1.6 10.4 3.6 4.2 9.8 1.6 10.4 2.2 7.8Z'); path.setAttribute('stroke', 'currentColor'); path.setAttribute('stroke-width', '1.2'); path.setAttribute('stroke-linejoin', 'round');
    svg.append(path);
    return svg;
  }
  function tick() {
    const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
    svg.setAttribute('viewBox', '0 0 12 12'); svg.setAttribute('fill', 'none'); svg.setAttribute('aria-hidden', 'true');
    const path = document.createElementNS('http://www.w3.org/2000/svg', 'path');
    path.setAttribute('d', 'M2.4 6.4 4.9 8.8 9.6 3.4'); path.setAttribute('stroke', 'currentColor'); path.setAttribute('stroke-width', '1.6'); path.setAttribute('stroke-linecap', 'round'); path.setAttribute('stroke-linejoin', 'round');
    svg.append(path);
    return svg;
  }
  const link = (text, onClick, attributes) => h('button', Object.assign({type: 'button', class: 'link', on: {click: onClick}}, attributes || {}), text);
  const editButton = (text, onClick, primary, disabled, id) => h('button', {id, type: 'button', class: primary ? null : 'secondary', disabled, on: {click: onClick}}, primary ? null : pencil(), text);
  // Dismiss for the note remembered under key, which the link carries, so a
  // link kept from an earlier render (settle) always dismisses what it shows.
  const dismissLink = (key, id) => link('Dismiss', event => dismiss(key, event.currentTarget), {id, 'data-dismiss': key});

  // Dismissed notes, remembered per value and per CPA, in this origin's
  // storage or, when that is full, this tab's, like the refusal record.
  function dismissedKeys() {
    for (const store of page.stores()) {
      try {
        const raw = store.getItem(DISMISSED_NAME);
        if (raw === null || raw.length > 32768) continue;
        const record = JSON.parse(raw);
        if (isObject(record) && record.v === 1 && record.root === page.root && Array.isArray(record.keys)) return record.keys.filter(key => typeof key === 'string');
      } catch {}
    }
    return [];
  }
  const dismissed = key => dismissedKeys().includes(key);
  // The note goes, and its Dismiss with it, so focus moves on to the control
  // that followed the note, as Tab from it would have, found again by its id
  // when the render rebuilt it.
  function dismiss(key, from) {
    const keys = dismissedKeys().filter(one => one !== key).concat([key]).slice(-32);
    for (const store of page.stores()) {
      try { store.setItem(DISMISSED_NAME, JSON.stringify({v: 1, root: page.root, keys})); break; } catch {}
    }
    const note = from && document.activeElement === from ? from.closest('.alert') || from : null;
    const after = note ? controlsAfter(note) : [];
    renderAtRest();
    if (!note || (document.activeElement !== null && document.activeElement !== document.body)) return;
    focusOnward(after);
  }
  // Focus on the first of controls that can take it, each found again by its
  // id when a render rebuilt it.
  function focusOnward(controls) {
    for (const control of controls) {
      const element = control.isConnected ? control : control.id ? $(control.id) : null;
      if (element && !element.disabled && element.getClientRects().length > 0) { element.focus(); return; }
    }
  }

  // What the page last read, and each card's own state while it is edited.
  // A card's section is its element's id, key prefixes the ids of its foot's
  // controls, and rest lists where focus goes once it is at rest again: its
  // Edit button, else the first other control it has then.
  let status = null;
  let scrolled = false;
  const card = (section, key, rest) => ({section, key, rest, editing: false, saving: false, failed: false, status: null, saved: null, savedTimer: 0, marks: {}});
  const orgs = Object.assign(card('organizations', 'qc-orgs', ['qc-orgs-edit', 'qc-orgs-add', 'qc-orgs-table']), {draft: emptyOrganizationsDraft(), base: null, confirmRemove: null});
  // gone and revised are what saves learned of the orphans and rows while the
  // card is open (liveOrphans).
  const credits = Object.assign(card('api-credits', 'qc-credits', ['qc-credits-edit', 'qc-credits-table']), {draft: emptyDraft(), overlay: {}, focused: null, gone: new Set(), revised: {}});
  const renewals = Object.assign(card('renewals', 'qc-renewals', ['qc-renewals-edit', 'qc-renewals-table']), {draft: emptyDraft(), overlay: {}, gone: new Set(), revised: {}});
  const openaiOrgs = Object.assign(card('openai-organizations', 'qc-oai-orgs', ['qc-oai-orgs-edit', 'qc-oai-orgs-add', 'qc-oai-orgs-table']), {draft: emptyOrganizationsDraft(), base: null, confirmRemove: null});
  const openaiCredits = Object.assign(card('openai-api-credits', 'qc-oai-credits', ['qc-oai-credits-edit', 'qc-oai-credits-table']), {draft: emptyDraft(), overlay: {}, focused: null, gone: new Set(), revised: {}});
  const googleOrgs = Object.assign(card('google-billing-accounts', 'qc-gcb-orgs', ['qc-gcb-orgs-edit', 'qc-gcb-orgs-add', 'qc-gcb-orgs-table']), {draft: emptyOrganizationsDraft(), base: null, confirmRemove: null});
  const googleCredits = Object.assign(card('google-cloud-credits', 'qc-gcb-credits', ['qc-gcb-credits-edit', 'qc-gcb-credits-table']), {draft: emptyDraft(), overlay: {}, focused: null, gone: new Set(), revised: {}});
  const cards = [orgs, credits, renewals, openaiOrgs, openaiCredits, googleOrgs, googleCredits];
  const editing = () => cards.some(one => one.editing);
  // Each API credit's organizations and API credit cards, with its
  // provider's keys and words.
  const claudeLane = {p: PROVIDERS.claude, orgs, credits};
  const openaiLane = {p: PROVIDERS.openai, orgs: openaiOrgs, credits: openaiCredits};
  const googleLane = {p: PROVIDERS.google, orgs: googleOrgs, credits: googleCredits};
  const lanes = [claudeLane, openaiLane, googleLane];

  const creditStateOf = lane => (status && isObject(status[lane.p.stateKey]) ? status[lane.p.stateKey] : null);
  const creditDocumentOf = lane => { const state = creditStateOf(lane); return state && isObject(state.api_credits) ? state.api_credits : null; };
  const editorInfoOf = lane => (status && isObject(status[lane.p.editorKey]) ? status[lane.p.editorKey] : null);
  const editorInfo = () => editorInfoOf(claudeLane);
  const accountsOf = doc => (doc && Array.isArray(doc.accounts) ? doc.accounts : []);
  const orphansOf = lane => creditOrphansOf(creditDocumentOf(lane), editorInfoOf(lane));
  const credentialsOf = editor => (editor && Array.isArray(editor.credentials) ? editor.credentials : []);
  const renewalOrphansOf = editor => (editor && Array.isArray(editor.renewal_orphans) ? editor.renewal_orphans : []);
  // The organizations the status lists for a lane, overlaid while its card
  // is open by orgs.base, the list it saves against when that is not the
  // status's: the plugin's after a conflict, or the one its renames and
  // removals were made against (organizationsHeld).
  function organizationsInfoOf(lane) {
    const editor = editorInfoOf(lane);
    const info = editor && isObject(editor.organizations) ? editor.organizations : {available: false, reason: '', revision: '', max_items: 16, max_ops: 16, items: []};
    return lane.orgs.base ? Object.assign({}, info, lane.orgs.base) : info;
  }
  // What a lane's organizations card offers to add (seenInTraffic), or for
  // Google's, the keys it offers to assign.
  function seenOf(lane) {
    if (!lane.p.meterKey) return [];
    const meter = status && isObject(status[lane.p.meterKey]) ? status[lane.p.meterKey] : null;
    return seenInTraffic(creditStateOf(lane), meter, organizationsInfoOf(lane).items, lane.p.rules.credentials === true ? keysOf : undefined);
  }
  const limits = editor => ({
    maxApiCreditItems: editor && Number.isInteger(editor.max_api_credit_items) ? editor.max_api_credit_items : LIMITS.maxApiCreditItems,
    maxRenewalItems: editor && Number.isInteger(editor.max_renewal_items) ? editor.max_renewal_items : LIMITS.maxRenewalItems,
    maxBytes: editor && Number.isInteger(editor.max_batch_bytes) ? editor.max_batch_bytes : LIMITS.maxBytes,
  });
  // The file beside the snapshot, named as Quota Cache names it.
  function besideSnapshot(suffix) {
    const path = status && typeof status.cache_path === 'string' ? status.cache_path : '';
    const base = path.split(/[\\/]/).pop() || 'snapshot.json';
    return base.replace(/\.json$/, '') + suffix;
  }
  const organizationsUnreadableOf = lane => organizationsInfoOf(lane).reason === 'organizationsUnreadable';
  function unavailableText(editor, p) {
    if (!editor || editor.available) return null;
    return settingsUnreadableText(besideSnapshot(p.files.settings));
  }
  // What the console's session means for Save (refusalHold): {block},
  // {note}, or null. A lockout that ends while a card is open turns Save back
  // on by itself.
  let releaseTimer = 0;
  function sessionState() {
    const session = page.readSession();
    if (!page.root || !session) return {block: SIGN_IN_FOOT};
    const record = page.refusal(session);
    clearTimeout(releaseTimer);
    if (page.banned(record)) releaseTimer = setTimeout(() => resync(), record.until * 1000 - Date.now() + 1000);
    return refusalHold(record, page.banned);
  }

  // ---------------------------------------------------------------------------
  // Sending

  // One save: a POST of one batch with the console's remembered key, from a
  // button press only and never repeated by the page itself.
  async function send(body) {
    const session = page.readSession();
    if (!page.root || !session) return {kind: 'blocked', reason: 'session'};
    const held = page.refusal(session);
    const hold = refusalHold(held, page.banned);
    if (hold && hold.block) return {kind: 'blocked', reason: 'refused', record: held};
    // A refusal that was not about the key: this press is the one deliberate
    // try that clears it.
    if (held) page.forget();
    let response;
    try {
      response = await fetch(page.root + SETTINGS_PATH, {method: 'POST', headers: {Authorization: ['Bearer', session.key].join(' '), 'Content-Type': 'application/json', Accept: 'application/json'}, body: JSON.stringify(body), mode: 'same-origin', credentials: 'same-origin', cache: 'no-store', redirect: 'error', signal: AbortSignal.timeout(15000)});
    } catch {
      page.unansweredSave();
      return {kind: 'lost'};
    }
    if (response.status === 401 || response.status === 403) {
      // Remember the refusal before anything else runs, then refine its
      // reason from CPA's message, as the status request does.
      let record = page.remember(session, response.status, null);
      let error = null;
      try { const answer = await response.json(); if (isObject(answer) && typeof answer.error === 'string' && answer.error.length <= 512) error = answer.error; } catch {}
      record = page.remember(session, response.status, error);
      page.refusedSave(record);
      return {kind: 'refused', record};
    }
    let answer = null;
    try { answer = page.unescapeAll(await response.json()); } catch {}
    return {kind: 'answer', status: response.status, body: answer, retryAfter: response.headers.get('Retry-After')};
  }

  // ---------------------------------------------------------------------------
  // Shared parts of a card

  // Starts or ends editing a card; the status timer and Refresh view follow.
  function setEditing(target, on) {
    target.editing = on;
    target.status = null;
    target.failed = false;
    target.marks = {};
    target.gone = new Set();
    target.revised = {};
    if (on) { target.saved = null; clearTimeout(target.savedTimer); }
    page.editingChanged();
  }
  function showSaved(target, text) {
    target.saved = text;
    clearTimeout(target.savedTimer);
    target.savedTimer = setTimeout(() => { target.saved = null; renderAtRest(); }, SAVED_FOR);
  }
  function countText(changes, errors) {
    if (errors > 0) return errors + ' to fix';
    if (changes === 0) return 'no changes';
    return plural(changes, 'change', 'changes');
  }
  // The pinned foot of a card being edited: what its fields mean, then the
  // change count, Cancel and Save; the reason a save failed, or cannot be
  // pressed, or what the next press does after a refusal (note), sits above
  // them. It is built at each full render of the card, which keeps its live
  // regions' nodes (replaceEdit); a keystroke brings it up to date in place
  // (fillFoot). Save submits the card's form, which is
  // novalidate: the page judges every field itself and says why under it, so
  // the browser's own checks, such as a time's bounds or a length counted in
  // UTF-16 units, never stop a Save the page offers.
  function editFoot(target, help, plan, blocked, onCancel, note) {
    const foot = h('div', {class: 'edit-foot'},
      h('p', {class: 'edit-help'}, help),
      h('div', {class: 'edit-acts'},
        h('span', {class: 'count', 'aria-live': 'polite'}),
        h('button', {id: target.key + '-cancel', type: 'button', class: 'secondary', disabled: target.saving, on: {click: onCancel}}, 'Cancel'),
        h('button', {id: target.key + '-save', type: 'submit', class: 'save'})));
    return fillFoot(foot, target, plan, blocked, note);
  }
  // Brings a foot up to date. The alert and the count are live regions, so
  // each keeps its node and changes its text only when the text changes: a
  // screen reader then announces each change once, not at every keystroke.
  // The alert is added when there is something to say and removed when
  // there is not.
  function fillFoot(foot, target, plan, blocked, note) {
    const off = target.saving || blocked !== null || plan.errors > 0 || plan.changes === 0;
    const notice = blocked || note || (target.status && target.status.text) || '';
    const tone = blocked ? 'error' : note ? 'warn' : target.status ? (target.status.tone === 'bad' ? 'error' : 'warn') : '';
    let shown = foot.querySelector(':scope > .notice');
    if (notice && !shown) { shown = h('div', {id: target.key + '-notice', class: 'notice', role: 'alert', tabindex: '-1'}); foot.prepend(shown); }
    if (!notice && shown) shown.remove();
    if (notice) {
      shown.className = 'notice alert ' + tone;
      if (shown.textContent !== notice) shown.textContent = notice;
    }
    const count = foot.querySelector('.count');
    const counted = countText(plan.changes, plan.errors);
    count.className = 'count' + (plan.errors > 0 ? ' bad' : '');
    if (count.textContent !== counted) count.textContent = counted;
    // While a save is under way Save cannot be pressed again (the save
    // itself checks), but it stays focusable, so the press that started the
    // save keeps focus until its answer moves it (renderAndRefocus).
    const save = foot.querySelector('button.save');
    save.className = 'save' + (off && !target.saving ? ' idle' : '');
    save.disabled = off && !target.saving;
    if (target.saving) save.setAttribute('aria-disabled', 'true');
    else save.removeAttribute('aria-disabled');
    const label = target.saving ? 'Saving…' : target.failed && plan.changes > 0 ? 'Try again' : 'Save';
    if (save.textContent !== label) save.replaceChildren(...(target.saving ? [h('span', {class: 'spin', 'aria-hidden': 'true'}), label] : [label]));
    return foot;
  }
  // A full render of a card being edited, as each press on it makes, builds
  // the card afresh, foot and all. The foot's alert and count still keep
  // their nodes, as fillFoot keeps them on a keystroke: an alert taken out of
  // the page and put back is announced again, though it says the same. So
  // the form, its foot, the foot's row of actions, the alert and the count
  // never leave the page: each takes the attributes of its fresh counterpart,
  // the alert and the count its text where that changed, and everything else
  // in them is the fresh render's. An alert with nothing to say goes, and
  // one where there was none is added.
  function replaceEdit(section, nodes) {
    const form = section.querySelector(':scope > form');
    const foot = form && form.querySelector(':scope > .edit-foot');
    const acts = foot && foot.querySelector(':scope > .edit-acts');
    const next = nodes.find(node => node instanceof HTMLFormElement);
    const nextFoot = next && next.querySelector(':scope > .edit-foot');
    const nextActs = nextFoot && nextFoot.querySelector(':scope > .edit-acts');
    if (!acts || !nextActs) { section.replaceChildren(...nodes); watchFeet(); return; }
    const live = (parent, fresh, selector) => {
      const kept = parent.querySelector(selector);
      const now = fresh.querySelector(selector);
      if (!kept || !now) return [];
      sameAttributes(kept, now);
      if (kept.textContent !== now.textContent) kept.textContent = now.textContent;
      return [[kept, now]];
    };
    placeAround(acts, [...nextActs.childNodes], live(acts, nextActs, ':scope > .count'));
    placeAround(foot, [...nextFoot.childNodes], [...live(foot, nextFoot, ':scope > .notice'), [acts, nextActs]]);
    placeAround(form, [...next.childNodes], [[foot, nextFoot]]);
    placeAround(section, nodes, [[form, next]]);
    for (const [kept, now] of [[acts, nextActs], [foot, nextFoot], [form, next]]) sameAttributes(kept, now);
    watchFeet();
  }
  // The pinned foot covers the bottom of the window, where the browser
  // scrolls a control that focus moves to, so every control of a card being
  // edited keeps --edit-foot clear below it (style.css), and the foot's own
  // are always in view (WCAG 2.4.11). --edit-foot is the tallest foot's
  // height, set on the page's root, whose attributes no render touches. A
  // foot's height changes as it wraps and as its alert comes and goes, so
  // each foot in the page is watched. One taken out of the page stops
  // counting at once, as its size drops to nothing, and stops being watched
  // when a card is next drawn for editing.
  const feet = typeof ResizeObserver === 'function' ? new ResizeObserver(() => {
    let tallest = 0;
    for (const foot of document.querySelectorAll('form > .edit-foot')) tallest = Math.max(tallest, foot.offsetHeight);
    document.documentElement.style.setProperty('--edit-foot', tallest + 'px');
  }) : null;
  function watchFeet() {
    if (!feet) return;
    feet.disconnect();
    for (const foot of document.querySelectorAll('form > .edit-foot')) feet.observe(foot);
  }
  // Gives parent the nodes of children, in order, except that a node kept
  // pairs with one of them stays where it is in the page, standing for it.
  function placeAround(parent, children, kept) {
    const stays = new Map(kept.map(([node, child]) => [child, node]));
    const staying = new Set(stays.values());
    for (const child of [...parent.childNodes]) if (!staying.has(child)) child.remove();
    let last = null;
    for (const child of children) {
      if (stays.has(child)) { last = stays.get(child); continue; }
      if (last) last.after(child); else parent.prepend(child);
      last = child;
    }
  }
  function sameAttributes(element, like) {
    for (const {name} of [...element.attributes]) if (!like.hasAttribute(name)) element.removeAttribute(name);
    for (const {name, value} of [...like.attributes]) if (element.getAttribute(name) !== value) element.setAttribute(name, value);
  }
  function editHead(id, title, target, unsaved) {
    return h('div', {class: 'section-head'},
      h('h2', {id}, title),
      h('span', {class: 'pill' + (target.failed ? ' error' : '')}, target.saving ? 'Saving' : target.failed ? 'Not saved' : 'Editing'),
      unsaved > 0 ? h('span', {class: 'hint'}, unsaved + ' unsaved') : null);
  }
  function savedLine(text) {
    return h('span', {class: 'saved', role: 'status'}, tick(), text);
  }
  // A full render keeps the field the reader was in, by its id.
  function keepFocus(render) {
    const active = document.activeElement;
    const id = active && active.id;
    let selection = null;
    try { if (active && typeof active.selectionStart === 'number') selection = [active.selectionStart, active.selectionEnd]; } catch {}
    render();
    const next = id ? $(id) : null;
    if (next && next !== active) {
      next.focus();
      try { if (selection) next.setSelectionRange(selection[0], selection[1]); } catch {}
    }
  }
  // Brings a card at rest, or a caption under a field of a card being edited,
  // up to date from nodes built afresh, keeping each child
  // that is unchanged: a live region keeps its node, so a screen reader
  // announces an alert once and not at every view update, and a control the
  // reader is on, or is pressing, stays where it was. A changed child is
  // replaced, and focus follows its control by id (keepFocus). Equal nodes
  // may differ only in their listeners, so every listener at rest acts on
  // what its node shows: a key in a data- attribute, or the status read again
  // when pressed. A caption's controls act on the draft as it is when
  // pressed, and on the status the card was last drawn from, which a full
  // render draws again with captions of its own.
  function settle(parent, nodes) {
    keepFocus(() => {
      nodes.forEach((node, i) => {
        const current = parent.childNodes[i];
        if (!current) parent.append(node);
        else if (!current.isEqualNode(node)) parent.replaceChild(node, current);
      });
      while (parent.childNodes.length > nodes.length) parent.lastChild.remove();
    });
  }
  function focusLater(id) {
    const element = $(id);
    if (element) { element.focus(); element.scrollIntoView({block: 'center'}); }
  }
  // Focus on the first of ids that is in the page and can take it. A full
  // render replaces every control of a card being edited (replaceEdit), so
  // each press that changes what the card shows says where focus goes next;
  // keepFocus alone finds only a control that is still there under its id.
  function focusFirst(...ids) {
    for (const id of ids) {
      const element = $(id);
      if (element && !element.disabled && element.getClientRects().length > 0) { element.focus(); return; }
    }
  }
  // The first field of the form in section that can take focus, else its
  // first such button, where focus goes when the card opens: a card may have
  // nothing to type in, as the renewal card whose only row is a saved date
  // for an account no longer in CPA, and the button that opened it is gone.
  function firstControl(section) {
    const form = $(section) && $(section).querySelector('form');
    return form && (form.querySelector('input:not(:disabled)') || form.querySelector('button:not(:disabled)'));
  }
  // Every control after element in the page's order, outside it.
  function controlsAfter(element) {
    return [...document.querySelectorAll('button, input, select, textarea, a[href], [tabindex]:not([tabindex="-1"])')]
      .filter(control => !element.contains(control) && (element.compareDocumentPosition(control) & Node.DOCUMENT_POSITION_FOLLOWING));
  }
  // Where focus goes in a card at rest: the first of its rest controls it
  // has now, else its heading, so focus never drops to the top of the page.
  function focusAtRest(target) {
    focusFirst(...target.rest);
    const section = $(target.section);
    const heading = section && section.querySelector('h2');
    if (heading && !section.contains(document.activeElement)) heading.focus();
  }
  // Renders every card, then puts focus where the reader of target goes
  // next: once the card is at rest, on its Edit button (focusAtRest); while
  // it is still edited, on Save when it can be pressed, else on the foot's
  // notice, which says why not, else on Cancel. A reader who moved on while
  // a save was under way, to anything outside the card, is left where they
  // are.
  function renderAndRefocus(target) {
    const section = $(target.section);
    const active = document.activeElement;
    const elsewhere = active && active !== document.body && !(section && section.contains(active));
    renderAll();
    if (elsewhere) return;
    if (target.editing) focusFirst(target.key + '-save', target.key + '-notice', target.key + '-cancel');
    else focusAtRest(target);
  }
  function box(classes, prefix, input) {
    return h('span', {class: 'box' + classes}, prefix ? h('span', {class: 'pre', 'aria-hidden': 'true'}, prefix) : null, input);
  }
  const boxClasses = state => (state.changed ? ' is-changed' : '') + (state.dropped ? ' is-back' : '') + (state.bad ? ' is-bad' : '') + (state.busy ? ' is-busy' : '');
  // Redraws the box an input sits in, and its aria-invalid from the same
  // state, so a field marked bad is marked for every reader.
  function fillBox(input, kind, state) {
    input.parentElement.className = 'box' + kind + boxClasses(state);
    input.setAttribute('aria-invalid', state.bad ? 'true' : 'false');
  }

  // ---------------------------------------------------------------------------
  // Organizations: a lane's organizations, above its API credit card, whose
  // rows they decide. Claude's are the Claude Console organizations; OpenAI's
  // are OpenAI API organizations, named as OpenAI's responses name them;
  // Google's are Cloud Billing accounts, each with its keys.

  function organizationNotesOf(lane) {
    const {p, orgs} = lane;
    const state = creditStateOf(lane);
    const info = organizationsInfoOf(lane);
    const notes = [];
    if (info.reason === 'organizationsUnreadable') notes.push(h('div', {class: 'alert error', role: 'alert'}, p.orgsUnreadable(besideSnapshot(p.files.organizations))));
    const block = state && isObject(state.organizations) ? state.organizations : null;
    const ignored = block && Number.isInteger(block.config_items_ignored) ? block.config_items_ignored : 0;
    const key = p.orgsSection + '-config:' + ignored;
    if (ignored > 0 && !dismissed(key)) {
      notes.push(h('div', {class: 'alert dismissible', role: 'status'},
        h('span', {class: 'pill'}, 'Config not used'),
        h('p', null, configIgnoredText(ignored)),
        dismissLink(key, orgs.key + '-config-dismiss')));
    }
    return notes;
  }
  // Opens the card, on its add row when adding, with organizationId filled in
  // and marked picked when one seen in traffic was picked. A Google draft
  // also holds the keys it assigns and takes off.
  function startOrganizationsOf(lane, adding, organizationId) {
    const {p, orgs} = lane;
    if (editing()) return;
    orgs.draft = Object.assign(emptyOrganizationsDraft(), {add: organizationId ? {label: '', organizationId, picked: true} : {label: '', organizationId: ''}},
      p.rules.credentials === true ? {assign: {}, unassign: {}} : {});
    orgs.base = null;
    orgs.confirmRemove = null;
    setEditing(orgs, true);
    renderAll();
    focusLater(adding ? p.ids.org + '-add-label' : p.ids.org + '-0-label');
  }
  // Opens Google's card to assign key, seen in traffic: to the one billing
  // account listed, with focus where it is assigned, or with several, where
  // one is picked; with none, to a new billing account on the add row, which
  // the page filled, so its empty fields are not marked to fix until typed in
  // or tried with a save (addErrorOf).
  function startAssignOf(lane, key) {
    const {p, orgs} = lane;
    if (editing()) return;
    const items = organizationsInfoOf(lane).items || [];
    const to = items.length === 0 ? 'add' : items.length === 1 ? items[0].id : null;
    orgs.draft = Object.assign(emptyOrganizationsDraft(), {assign: to ? {[key]: to} : {}, unassign: {}}, to === 'add' ? {add: {label: '', organizationId: '', picked: true}} : {});
    orgs.base = null;
    orgs.confirmRemove = null;
    setEditing(orgs, true);
    renderAll();
    const index = seenOf(lane).findIndex(one => one.organizationId === key);
    focusLater(to === 'add' ? p.ids.org + '-add-label' : p.ids.org + '-seen-' + index + '-to');
  }
  // A key seen in traffic assigned to the billing account to, "add" for the
  // add row's, or "" for none. Focus stays on where it was picked.
  function assignKeyOf(lane, key, to) {
    const {orgs} = lane;
    const assign = Object.assign({}, orgs.draft.assign || {});
    if (to) assign[key] = to;
    else delete assign[key];
    orgs.draft = Object.assign({}, orgs.draft, {assign});
    for (const mark of Object.keys(orgs.marks)) if (mark === 'credentials' || mark.endsWith(':credentials')) delete orgs.marks[mark];
    renderAll();
  }
  // A key item lists, taken off it (on) or kept again, then focus on focus,
  // the link that undoes the press. Kept again, it is no longer moved to
  // another billing account either.
  function unassignKeyOf(lane, item, key, on, focus) {
    const {orgs} = lane;
    const unassign = Object.assign({}, orgs.draft.unassign || {});
    const off = Object.assign({}, unassign[item.id] || {});
    if (on) off[key] = true;
    else delete off[key];
    if (Object.keys(off).length > 0) unassign[item.id] = off;
    else delete unassign[item.id];
    orgs.draft = Object.assign({}, orgs.draft, {unassign}, on ? {} : {assign: keysUnmoved(orgs.draft.assign, [key])});
    delete orgs.marks[item.id + ':credentials'];
    delete orgs.marks.credentials;
    renderAll();
    focusFirst(focus);
  }
  // A Google draft's assign without keys, which their billing account keeps
  // again: they are no longer moved. Any other draft's, unchanged.
  const keysUnmoved = (assign, keys) => (isObject(assign) ? Object.fromEntries(Object.entries(assign).filter(([key]) => !keys.includes(key))) : assign);
  function cancelOrganizationsOf(lane) {
    const {orgs} = lane;
    orgs.draft = emptyOrganizationsDraft();
    orgs.base = null;
    orgs.confirmRemove = null;
    setEditing(orgs, false);
    renderAndRefocus(orgs);
  }
  // What the add row says to fix at key. An empty label is not said while the
  // organization on the row is one picked under Seen in traffic and the label
  // was neither typed in nor tried with a save: the page filled the row, not
  // the user. organizationsPlan still counts it, so Save stays held off. On
  // Google's card the page fills the add row with a key, not the billing
  // account, so an empty billing account ID is not said then either.
  function addErrorOf(orgs, result, key) {
    if (key === 'add:label' && orgs.draft.add.picked === true && orgs.draft.add.label === '') return null;
    if (key === 'add:organizationId' && isObject(orgs.draft.assign) && orgs.draft.add.picked === true && orgs.draft.add.organizationId === '') return null;
    return result.errors[key] || (orgs.marks[key] && orgs.marks[key].text) || null;
  }
  // The organizations seen in traffic that none listed, each with Add, which
  // opens the card with it on the add row, or puts it there while the card is
  // open. While none is listed the card says so when none is seen either.
  // Nothing is shown for a lane whose meter the card does not read, or while
  // the organizations cannot be edited.
  function seenPart(lane, seen, empty) {
    const {p, orgs} = lane;
    if (p.rules.credentials === true) return seenKeysPart(lane, seen, null);
    if (!p.meterKey || (!seen.length && !empty)) return null;
    const now = nowSeconds();
    const pick = organizationId => () => {
      if (!orgs.editing) { startOrganizationsOf(lane, true, organizationId); return; }
      orgs.draft.add = Object.assign({}, orgs.draft.add, {organizationId, picked: true});
      delete orgs.marks['add:organizationId'];
      renderAll();
      focusLater(p.ids.org + '-add-label');
    };
    const off = orgs.editing ? orgs.saving : editing();
    return h('div', {class: 'seen'}, h('h3', null, 'Seen in traffic'),
      seen.length
        ? h('ul', {class: 'meter-list'}, seen.map((one, index) => h('li', null,
          h('span', {class: 'num'}, one.organizationId), sep(), plural(one.requests, 'request', 'requests'),
          one.lastSeenEpoch === null ? null : [sep(), 'last seen ' + agoText(one.lastSeenEpoch, now)], sep(),
          link('Add', pick(one.organizationId), {id: p.ids.org + '-seen-' + index, disabled: off, 'aria-label': 'Add ' + one.organizationId}))))
        : h('p', null, 'Nothing seen yet.'));
  }
  // Google's keys seen in traffic that no billing account lists, each named
  // by its CPA auth index, shortened, with its requests and when it was last
  // seen. At rest each has Assign, which opens the card to assign it, or,
  // while no billing account is listed, Add billing account, which opens it
  // with the key on the add row. While the card is edited each has where it
  // is assigned: a listed billing account, the one on the add row, or none.
  // Google's card always shows the part, since a billing account needs its
  // keys assigned there before anything is counted. result, while the card
  // is edited, says what is to fix about the keys in all.
  function seenKeysPart(lane, seen, result) {
    const {p, orgs} = lane;
    const now = nowSeconds();
    const items = organizationsInfoOf(lane).items || [];
    const off = orgs.editing ? orgs.saving : editing();
    const line = (one, index, control) => h('li', null,
      h('span', {id: p.ids.org + '-seen-' + index + '-key', class: 'num', title: one.organizationId}, shortCredentialID(one.organizationId)), sep(), plural(one.requests, 'request', 'requests'),
      one.lastSeenEpoch === null ? null : [sep(), 'last seen ' + agoText(one.lastSeenEpoch, now)], sep(), control);
    const pick = (one, index) => {
      const short = shortCredentialID(one.organizationId);
      if (!orgs.editing) {
        const start = () => startAssignOf(lane, one.organizationId);
        return items.length > 0
          ? link('Assign', start, {id: p.ids.org + '-seen-' + index, disabled: off, 'aria-label': 'Assign key ' + short})
          : link(p.addLabel, start, {id: p.ids.org + '-seen-' + index, disabled: off, 'aria-label': p.addLabel + ' for key ' + short});
      }
      const id = p.ids.org + '-seen-' + index + '-to';
      const to = isObject(orgs.draft.assign) && typeof orgs.draft.assign[one.organizationId] === 'string' ? orgs.draft.assign[one.organizationId] : '';
      return [h('span', {id: id + '-label'}, 'assign to '),
        h('select', {id, disabled: off, 'aria-labelledby': p.ids.org + '-seen-' + index + '-key ' + id + '-label', on: {change: event => assignKeyOf(lane, one.organizationId, event.target.value)}},
          h('option', {value: '', selected: to === ''}, 'Not assigned'),
          items.map(item => h('option', {value: item.id, selected: to === item.id, disabled: orgs.draft.remove[item.id] === true}, item.label + (orgs.draft.remove[item.id] === true ? ' (removing)' : ''))),
          h('option', {value: 'add', selected: to === 'add'}, 'A new billing account, below'))];
    };
    const assigned = items.some(item => keysOf(item).length > 0);
    const total = result && (result.errors.credentials || (orgs.marks.credentials && orgs.marks.credentials.text));
    return h('div', {class: 'seen'}, h('h3', null, 'Seen in traffic'),
      seen.length
        ? h('ul', {class: 'meter-list'}, seen.map((one, index) => line(one, index, pick(one, index))))
        : h('p', null, assigned ? 'Every key seen in traffic is assigned.' : 'Nothing seen yet.'),
      total ? h('p', {class: 'cap bad'}, total) : null);
  }
  // A billing account's keys while Google's card is edited, item's or, with
  // item null, the add row's: each key it lists with Remove, or once taken
  // off, Undo; then those assigned to it under Seen in traffic or moved to
  // it from another billing account; and what is to fix about them. A key
  // taken off, and each key of a billing account being removed, has where
  // it moves in the same save: another billing account listed, the one on
  // the add row, or none, which the line says leaves it uncounted.
  function keysLineOf(lane, item, index, result) {
    const {p, orgs} = lane;
    const busy = orgs.saving;
    const at = item ? item.id : 'add';
    const removing = item !== null && orgs.draft.remove[item.id] === true;
    const listed = item ? keysOf(item) : [];
    const off = item && isObject(orgs.draft.unassign) && isObject(orgs.draft.unassign[item.id]) ? orgs.draft.unassign[item.id] : {};
    const assign = isObject(orgs.draft.assign) ? orgs.draft.assign : {};
    const joining = Object.keys(assign).filter(key => assign[key] === at && !listed.includes(key));
    const name = item ? item.label : 'the new billing account';
    const idOf = k => p.ids.org + '-' + index + '-key-' + k;
    const items = organizationsInfoOf(lane).items || [];
    const moved = key => typeof assign[key] === 'string' && assign[key] !== '' && orgs.draft.remove[assign[key]] !== true;
    // Where a key freed from item moves, as Seen in traffic's assign to.
    const moveTo = (key, k) => {
      const id = idOf(k) + '-to';
      const to = typeof assign[key] === 'string' ? assign[key] : '';
      return [sep(), h('span', {id: id + '-label'}, 'assign to '),
        h('select', {id, disabled: busy, 'aria-labelledby': idOf(k) + '-key ' + id + '-label', on: {change: event => assignKeyOf(lane, key, event.target.value)}},
          h('option', {value: '', selected: to === ''}, 'Not assigned'),
          items.filter(other => other.id !== item.id).map(other => h('option', {value: other.id, selected: to === other.id, disabled: orgs.draft.remove[other.id] === true}, other.label + (orgs.draft.remove[other.id] === true ? ' (removing)' : ''))),
          h('option', {value: 'add', selected: to === 'add'}, 'A new billing account, below'))];
    };
    const keys = listed.map((key, k) => {
      const short = shortCredentialID(key);
      const act = removing ? moveTo(key, k) : off[key] === true
        ? [sep(), h('span', {class: 'dirty'}, 'taking off'), sep(), link('Undo', () => unassignKeyOf(lane, item, key, false, idOf(k) + '-remove'), {id: idOf(k) + '-undo', disabled: busy, 'aria-label': 'Undo taking key ' + short + ' off ' + name}), moveTo(key, k)]
        : [sep(), link('Remove', () => unassignKeyOf(lane, item, key, true, idOf(k) + '-undo'), {id: idOf(k) + '-remove', disabled: busy, 'aria-label': 'Remove key ' + short + ' from ' + name})];
      return h('li', null, h('span', {id: idOf(k) + '-key', class: 'num', title: key}, short), act);
    });
    const unmoved = listed.some(key => (removing || off[key] === true) && !moved(key));
    // A key being assigned can be undone here too, even once a newer status
    // no longer lists it under Seen in traffic.
    if (!removing) {
      joining.forEach((key, k) => keys.push(h('li', null, h('span', {class: 'num', title: key}, shortCredentialID(key)), sep(), h('span', {class: 'dirty'}, 'assigning'), sep(),
        link('Undo', () => { assignKeyOf(lane, key, ''); focusFirst(p.ids.org + '-' + index + '-key-' + (listed.length + k) + '-undo', p.ids.org + '-' + index + '-label', p.ids.org + '-add-label'); },
          {id: idOf(listed.length + k) + '-undo', disabled: busy, 'aria-label': 'Undo assigning key ' + shortCredentialID(key) + ' to ' + name}))));
    }
    const error = result.errors[at + ':credentials'] || (orgs.marks[at + ':credentials'] && orgs.marks[at + ':credentials'].text);
    return h('div', {class: 'keys'}, h('span', {class: 'label'}, 'Keys'),
      keys.length ? h('ul', {class: 'key-list'}, keys) : h('span', {class: 'cap'}, item ? 'None assigned. Assign its keys under Seen in traffic below.' : 'Assign its keys under Seen in traffic below.'),
      unmoved ? h('span', {class: 'cap'}, KEY_LEFT_UNASSIGNED) : null,
      error ? h('span', {class: 'cap bad'}, error) : null);
  }
  function renderOrganizationsOf(lane) {
    const {p, orgs} = lane;
    const section = $(p.orgsSection);
    if (!section) return;
    const editor = editorInfoOf(lane);
    section.hidden = editor === null;
    if (!editor) return;
    if (orgs.editing) { keepFocus(() => replaceEdit(section, organizationsEditOf(lane))); return; }
    const info = organizationsInfoOf(lane);
    const items = Array.isArray(info.items) ? info.items : [];
    const canEdit = info.available === true && !editing();
    const counted = plural(items.length, p.orgNoun[0], p.orgNoun[1]);
    const head = h('div', {class: 'section-head'},
      h('h2', {id: p.orgsSection + '-heading', tabindex: '-1'}, p.orgsHeading),
      orgs.saved ? savedLine(orgs.saved) : h('span', {class: 'hint'}, items.length ? counted + p.orgsCounted : p.orgsHint),
      info.available === true && items.length ? h('div', {class: 'head-actions'}, editButton(p.editLabel, () => startOrganizationsOf(lane, false), false, !canEdit, orgs.key + '-edit')) : null);
    const seen = info.available === true ? seenPart(lane, seenOf(lane), items.length === 0) : null;
    // Google's billing accounts list their keys, each by its CPA auth index,
    // shortened.
    const keys = p.rules.credentials === true;
    const keysCell = item => (keysOf(item).length ? keysOf(item).map((key, k) => [k ? sep() : null, h('span', {class: 'num', title: key}, shortCredentialID(key))]) : muted('None assigned'));
    let body = null;
    if (items.length) {
      body = h('div', {class: 'card'},
        h('div', {id: orgs.key + '-table', class: 'table-wrap', tabindex: '0', role: 'region', 'aria-label': p.orgsLabel}, h('table', null,
          h('thead', null, h('tr', null, h('th', {scope: 'col'}, 'Label'), h('th', {scope: 'col'}, p.idLabel), keys ? h('th', {scope: 'col'}, 'Keys') : null)),
          h('tbody', null, items.map(item => h('tr', null,
            h('td', {class: 'account'}, item.label),
            h('td', null, h('span', {class: 'org-id', title: item.organization_id}, p.shortId(item.organization_id))),
            keys ? h('td', null, keysCell(item)) : null))))),
        seen,
        h('div', {class: 'card-foot'}, h('p', null, p.orgsFoot)));
    } else if (info.available === true) {
      body = h('div', {class: 'card'}, h('div', {class: 'empty-cta'},
        p.orgsEmpty.map(text => h('p', null, text)),
        h('button', {id: orgs.key + '-add', type: 'button', disabled: !canEdit, on: {click: () => startOrganizationsOf(lane, true)}}, p.addLabel)),
      seen);
    }
    settle(section, [head, ...organizationNotesOf(lane), ...(body ? [body] : [])]);
  }
  function organizationsPlanNowOf(lane) {
    const info = organizationsInfoOf(lane);
    return organizationsPlan(Array.isArray(info.items) ? info.items : [], lane.orgs.draft, typeof info.revision === 'string' ? info.revision : '',
      {maxItems: Number.isInteger(info.max_items) ? info.max_items : LIMITS.maxOrganizations, maxOps: Number.isInteger(info.max_ops) ? info.max_ops : LIMITS.maxOrganizationOps, maxBytes: limits(editorInfoOf(lane)).maxBytes},
      lane.p.rules);
  }
  function organizationsEditOf(lane) {
    const {p, orgs} = lane;
    const org = p.ids.org;
    const info = organizationsInfoOf(lane);
    const items = Array.isArray(info.items) ? info.items : [];
    const result = organizationsPlanNowOf(lane);
    const busy = orgs.saving;
    const keys = p.rules.credentials === true;
    const rows = items.map((item, index) => {
      const removing = orgs.draft.remove[item.id] === true;
      const typed = orgs.draft.rename[item.id];
      const changed = typed !== undefined && typed.trim() !== item.label;
      const bad = Boolean(result.errors[item.id + ':label'] || orgs.marks[item.id + ':label']);
      const id = org + '-' + index + '-label';
      const input = h('input', {id, type: 'text', value: typed !== undefined ? typed : item.label, autocomplete: 'off', spellcheck: 'false', disabled: removing || busy,
        'aria-label': 'Label for ' + p.noun[0] + ' ' + item.organization_id, 'aria-describedby': id + '-caps', 'aria-invalid': bad ? 'true' : null,
        on: {input: event => { orgs.draft.rename = Object.assign({}, orgs.draft.rename, {[item.id]: event.target.value}); delete orgs.marks[item.id + ':label']; updateOrganizationsOf(lane); }}});
      const caps = h('span', {id: id + '-caps', class: 'caps', 'data-row': item.id});
      fillOrganizationCapsOf(lane, caps, item, result);
      const row = h('div', {class: 'org-edit'},
        h('div', {class: 'edit-grid orgs-grid'},
          h('div', {class: 'field'}, box(boxClasses({changed: changed && !removing, bad, busy}) + (removing ? ' is-removed' : ''), null, input), caps),
          h('div', {class: 'field'}, h('span', {class: 'org-id' + (removing ? ' muted' : '')}, item.organization_id)),
          h('div', {class: 'field row-acts'}, removing ? null : link('Remove', () => { orgs.confirmRemove = item.id; renderAll(); focusLater(org + '-keep'); }, {id: org + '-' + index + '-remove', disabled: busy, 'aria-expanded': orgs.confirmRemove === item.id ? 'true' : 'false', 'aria-label': 'Remove ' + item.label}))),
        keys ? keysLineOf(lane, item, index, result) : null);
      if (orgs.confirmRemove === item.id && !removing) {
        const label = typed !== undefined && typed.trim() ? typed.trim() : item.label;
        row.append(h('div', {class: 'alert warn confirm', role: 'group', 'aria-labelledby': org + '-remove-question'},
          h('p', {id: org + '-remove-question'}, removeQuestion(label, p.sameOrganization) + p.removeNote),
          h('div', {class: 'edit-acts'},
            h('button', {id: org + '-keep', type: 'button', class: 'secondary', on: {click: () => { orgs.confirmRemove = null; renderAll(); focusFirst(org + '-' + index + '-remove'); }}}, 'Keep'),
            h('button', {id: org + '-remove', type: 'button', class: 'danger', on: {click: () => {
              orgs.draft.remove = Object.assign({}, orgs.draft.remove, {[item.id]: true});
              orgs.confirmRemove = null;
              renderAll();
              focusFirst(org + '-' + index + '-undo');
            }}}, 'Remove'))));
      }
      return row;
    });
    const addBad = key => Boolean(addErrorOf(orgs, result, key));
    const addLabel = h('input', {id: org + '-add-label', type: 'text', value: orgs.draft.add.label, autocomplete: 'off', spellcheck: 'false', disabled: busy, 'aria-describedby': org + '-add-label-caps', 'aria-invalid': addBad('add:label') ? 'true' : null,
      on: {input: event => { orgs.draft.add = Object.assign({}, orgs.draft.add, {label: event.target.value, picked: false}); delete orgs.marks['add:label']; updateOrganizationsOf(lane); }}});
    const addID = h('input', {id: org + '-add-id', type: 'text', value: orgs.draft.add.organizationId, autocomplete: 'off', spellcheck: 'false', disabled: busy, 'aria-describedby': org + '-add-id-caps', 'aria-invalid': addBad('add:organizationId') ? 'true' : null,
      on: {input: event => { orgs.draft.add = Object.assign({}, orgs.draft.add, {organizationId: event.target.value}); delete orgs.marks['add:organizationId']; updateOrganizationsOf(lane); }}});
    const max = Number.isInteger(info.max_items) ? info.max_items : LIMITS.maxOrganizations;
    const addRow = h('div', {class: 'org-edit org-add'},
      h('div', {class: 'org-head'}, h('b', null, p.addRowTitle), secondary(max + ' at most')),
      h('div', {class: 'edit-grid orgs-grid'},
        h('div', {class: 'field'}, h('label', {class: 'label', for: org + '-add-label'}, 'Label'),
          box(boxClasses({changed: orgs.draft.add.label !== '', bad: addBad('add:label'), busy}), null, addLabel), h('span', {id: org + '-add-label-caps', class: 'caps', 'data-row': 'add:label'})),
        h('div', {class: 'field'}, h('label', {class: 'label', for: org + '-add-id'}, p.idLabel),
          box(' id' + boxClasses({changed: orgs.draft.add.organizationId !== '', bad: addBad('add:organizationId'), busy}), null, addID), h('span', {id: org + '-add-id-caps', class: 'caps', 'data-row': 'add:organizationId'}))),
      keys ? keysLineOf(lane, null, 'add', result) : null);
    // Google's keys are assigned where they are seen, so its part is there
    // whatever it lists, with what is to fix about the keys in all.
    const seen = info.available !== true ? null : keys ? seenKeysPart(lane, seenOf(lane), result) : seenPart(lane, seenOf(lane), false);
    const form = h('form', {novalidate: true, class: 'card', 'aria-label': p.orgsLabel, 'aria-busy': busy ? 'true' : null, on: {submit: event => { event.preventDefault(); saveOrganizationsOf(lane); }}},
      items.length ? h('div', {class: 'edit-head orgs-grid', 'aria-hidden': 'true'}, h('span', null, 'Label'), h('span', null, p.idLabel), h('span')) : null,
      rows, addRow, seen, h('div', {class: 'foot-slot'}));
    const nodes = [editHead(p.orgsSection + '-heading', p.orgsHeading, orgs, result.unsaved), form];
    fillOrganizationAddCapsOf(lane, form, result);
    form.querySelector('.foot-slot').replaceWith(organizationsFootOf(lane, result, null));
    return nodes;
  }
  // A label's caption, which keeps every node that did not change (settle),
  // so the window taking focus again (resync) leaves its Undo in place.
  function fillOrganizationCapsOf(lane, caps, item, result) {
    const {p, orgs} = lane;
    const key = item.id + ':label';
    const removing = orgs.draft.remove[item.id] === true;
    const typed = orgs.draft.rename[item.id];
    const error = result.errors[key] || (orgs.marks[key] && orgs.marks[key].text);
    if (removing) {
      const index = organizationIndexOf(lane, item.id);
      // Kept again, a billing account keeps its keys, other than those taken
      // off it, so they are no longer moved.
      settle(caps, [h('span', {class: 'cap'}, h('span', {class: 'dirty'}, 'removing'), sep(), link('Undo', () => {
        const remove = Object.assign({}, orgs.draft.remove); delete remove[item.id]; orgs.draft.remove = remove;
        const off = isObject(orgs.draft.unassign) && isObject(orgs.draft.unassign[item.id]) ? orgs.draft.unassign[item.id] : {};
        if (isObject(orgs.draft.assign)) orgs.draft.assign = keysUnmoved(orgs.draft.assign, keysOf(item).filter(key => off[key] !== true));
        renderAll(); focusFirst(p.ids.org + '-' + index + '-remove');
      }, {id: p.ids.org + '-' + index + '-undo', disabled: orgs.saving}))]);
      return;
    }
    const nodes = [];
    if (error) nodes.push(h('span', {class: 'cap bad'}, error));
    if (typed !== undefined && typed.trim() !== item.label) {
      nodes.push(h('span', {class: 'cap'}, h('span', {class: 'dirty'}, 'changed'), sep(), 'was ', h('b', null, item.label), sep(), link('Undo', () => {
        const rename = Object.assign({}, orgs.draft.rename); delete rename[item.id]; orgs.draft.rename = rename; renderAll(); focusLater(p.ids.org + '-' + organizationIndexOf(lane, item.id) + '-label');
      }, {disabled: orgs.saving})));
    }
    settle(caps, nodes);
  }
  const organizationIndexOf = (lane, id) => (organizationsInfoOf(lane).items || []).findIndex(item => item.id === id);
  // The add row's captions. An organization that is valid but looks like
  // what the provider's settings show under another name is said to be one,
  // without holding Save off (PROVIDERS' idWarning).
  function fillOrganizationAddCapsOf(lane, root, result) {
    const {p, orgs} = lane;
    const labelCaps = root.querySelector('[data-row="add:label"]');
    const idCaps = root.querySelector('[data-row="add:organizationId"]');
    if (!labelCaps || !idCaps) return;
    const message = key => addErrorOf(orgs, result, key);
    settle(labelCaps, [message('add:label') ? h('span', {class: 'cap bad'}, message('add:label')) : h('span', {class: 'cap'}, p.labelHelp)]);
    const nodes = [];
    const warning = p.idWarning(orgs.draft.add.organizationId);
    if (message('add:organizationId')) nodes.push(h('span', {class: 'cap bad'}, message('add:organizationId')));
    else {
      if (warning) nodes.push(h('span', {class: 'cap warn'}, warning));
      if (result.normalized !== null && result.normalized !== orgs.draft.add.organizationId) nodes.push(h('span', {class: 'cap'}, 'Will be saved as ', h('span', {class: 'num'}, result.normalized)));
    }
    if (message('add:')) nodes.push(h('span', {class: 'cap bad'}, message('add:')));
    nodes.push(h('span', {class: 'cap help'}, p.idHelp(seenOf(lane).length > 0)));
    settle(idCaps, nodes);
  }
  // The organizations card's foot: foot brought up to date, or a new one.
  function organizationsFootOf(lane, result, foot) {
    const {p, orgs} = lane;
    const session = sessionState() || {};
    const blocked = session.block || (result.tooLarge ? 'Too many changes for one save; undo some, save, then make the rest.' : null);
    const plan = {changes: result.changes, errors: result.count};
    if (foot) return fillFoot(foot, orgs, plan, blocked, session.note || null);
    return editFoot(orgs, p.orgsEditHelp, plan, blocked, () => cancelOrganizationsOf(lane), session.note || null);
  }
  // On each keystroke only the captions, the boxes and the foot change, so
  // the field being typed in is never rebuilt.
  function updateOrganizationsOf(lane) {
    const {p, orgs} = lane;
    const section = $(p.orgsSection);
    if (!section || !orgs.editing) return;
    const result = organizationsPlanNowOf(lane);
    const items = organizationsInfoOf(lane).items || [];
    items.forEach((item, index) => {
      const caps = section.querySelector('[data-row="' + CSS.escape(item.id) + '"]');
      if (caps) fillOrganizationCapsOf(lane, caps, item, result);
      const input = within(section, p.ids.org + '-' + index + '-label');
      if (input) {
        const typed = orgs.draft.rename[item.id];
        const removing = orgs.draft.remove[item.id] === true;
        const bad = Boolean(result.errors[item.id + ':label'] || orgs.marks[item.id + ':label']);
        input.setAttribute('aria-invalid', bad ? 'true' : 'false');
        input.parentElement.className = 'box' + boxClasses({changed: typed !== undefined && typed.trim() !== item.label && !removing, bad, busy: orgs.saving}) + (removing ? ' is-removed' : '');
      }
    });
    const label = within(section, p.ids.org + '-add-label');
    const id = within(section, p.ids.org + '-add-id');
    if (label) fillBox(label, '', {changed: orgs.draft.add.label !== '', bad: Boolean(addErrorOf(orgs, result, 'add:label')), busy: orgs.saving});
    if (id) fillBox(id, ' id', {changed: orgs.draft.add.organizationId !== '', bad: Boolean(addErrorOf(orgs, result, 'add:organizationId')), busy: orgs.saving});
    fillOrganizationAddCapsOf(lane, section, result);
    const foot = section.querySelector('.edit-foot');
    if (foot) organizationsFootOf(lane, result, foot);
    const hint = section.querySelector('.section-head .hint');
    const head = section.querySelector('.section-head');
    if (hint) hint.textContent = result.unsaved + ' unsaved';
    else if (head && result.unsaved > 0) head.append(h('span', {class: 'hint'}, result.unsaved + ' unsaved'));
    if (hint && result.unsaved === 0) hint.remove();
  }
  const renderOrganizations = () => renderOrganizationsOf(claudeLane);
  const organizationsPlanNow = () => organizationsPlanNowOf(claudeLane);
  const updateOrganizations = () => updateOrganizationsOf(claudeLane);
  // What a refusal says on a lane's card: the organization and the reading
  // named as its provider names them. outcomeOf's words are Claude's.
  function refusalWords(lane, outcome) {
    const {p} = lane;
    switch (outcome.code) {
      case 'invalid_organization_id': return p.rules.idMessage;
      case 'invalid_reading_amount': return p.words.amount;
      case 'duplicate_organization': return p.rules.duplicateMessage || outcome.text;
      case 'duplicate_label': return p.rules.duplicateLabelMessage || outcome.text;
      case 'too_many_organizations': return p.rules.tooMany ? p.rules.tooMany(LIMITS.maxOrganizations) : outcome.text;
      case 'unknown_id': return p.unknownId;
      default: return outcome.text;
    }
  }
  async function saveOrganizationsOf(lane) {
    const {p, orgs} = lane;
    const result = organizationsPlanNowOf(lane);
    if (result.batch === null || orgs.saving) {
      // A save tried on a picked organization says its label is to fix.
      if (!orgs.saving && orgs.draft.add.picked === true) {
        orgs.draft.add = Object.assign({}, orgs.draft.add, {picked: false});
        updateOrganizationsOf(lane);
      }
      return;
    }
    orgs.saving = true;
    orgs.status = null;
    orgs.marks = {};
    renderAndRefocus(orgs);
    const outcome = outcomeOf(await send(result.batch));
    orgs.saving = false;
    switch (outcome.kind) {
      case 'saved':
        setEditing(orgs, false);
        orgs.draft = emptyOrganizationsDraft();
        orgs.base = null;
        showSaved(orgs, outcome.unchanged ? 'Already saved. Nothing needed changing.' : 'Saved ' + plural(result.changes, 'change', 'changes') + p.orgsSaved);
        page.reload();
        break;
      case 'conflict': {
        // The rows become the plugin's list, and the renames and removals
        // made against the old one go, by name; the unsaved add row stays.
        const before = Array.isArray(organizationsInfoOf(lane).items) ? organizationsInfoOf(lane).items : [];
        const dropped = organizationEdits(before, orgs.draft).map(item => item.label);
        orgs.base = {revision: outcome.revision, items: (outcome.organizations || []).filter(isObject)};
        orgs.draft = organizationsAfterConflict(orgs.draft, before);
        orgs.status = {tone: 'bad', text: organizationsConflictText(dropped, p.noun[1])};
        orgs.failed = orgs.draft.add.label.trim() !== '' || orgs.draft.add.organizationId.trim() !== '';
        break;
      }
      case 'operation': {
        // A Google billing account's keys refused land under its keys, or
        // the add row's.
        const ref = result.refs[outcome.op];
        const key = !ref ? '' : outcome.field === 'credentials' ? ref.row + ':credentials'
          : ref.row === 'add' ? 'add:' + (outcome.field === 'organizationId' ? 'organizationId' : outcome.field === '' ? '' : 'label') : ref.row + ':label';
        if (ref) orgs.marks[key] = {text: refusalWords(lane, outcome), tone: 'bad'};
        orgs.status = {tone: 'bad', text: ref ? FIELD_FOOT : refusalWords(lane, outcome)};
        orgs.failed = true;
        break;
      }
      case 'failed':
        // Without a session, or with a key CPA refused, the foot says so
        // itself from the session, for as long as it holds.
        if (outcome.signIn) break;
        orgs.status = {tone: 'bad', text: outcome.text};
        orgs.failed = true;
        break;
      default:
        orgs.status = {tone: 'unknown', text: 'No answer came back, so this may or may not have saved. Saving again is safe: if it already landed, the page shows the current list instead.'};
        orgs.failed = true;
    }
    renderAndRefocus(orgs);
  }

  // ---------------------------------------------------------------------------
  // API credits: one row per published organization of a lane, with its
  // monthly credit, refill date and reading (Console's for Claude, API
  // Platform's for OpenAI), and the orphans to clear

  const settingsIn = (lane, account) => overlaid(account.settings, lane.credits.overlay[account.id]);
  const creditName = account => account.label;
  // Whether a reading would settle what the row says: it is out, it is
  // counted but incomplete for want of one, or it lacks only a refill date,
  // which a reading stands in for, or, a Google billing account, the reading
  // its credit is rolled forward from.
  const READING_SETTLES = ['meterStartedLate', 'meterGap', 'readingOnRefillDay', 'claudeCodeRefused'];
  function wantsReading(account) {
    const issues = Array.isArray(account.dataIssues) ? account.dataIssues : [];
    if (account.state === 'out') return true;
    if (account.state === 'needsSettings') return issues.includes('needsReading') || (issues.includes('needsRefillDate') && !issues.includes('needsCredit'));
    return account.counted === true && READING_SETTLES.some(issue => issues.includes(issue));
  }
  function untilText(epoch, now) {
    const remaining = epoch - now;
    if (remaining <= 0) return 'due';
    if (remaining < 86400) return 'in ' + Math.max(1, Math.round(remaining / 3600)) + 'h';
    return 'in ' + plural(Math.floor(epoch / 86400) - Math.floor(now / 86400), 'day', 'days');
  }
  function unusedText(reason, at, p) {
    switch (reason) {
      case '': return localDateTime(at) + ' · ' + utcStamp(at) + ' · in use';
      case 'beforeRefill': return 'on ' + utcDay(at) + ', before the last refill; not used';
      case 'otherOrganization': return p.otherOrganization;
      case 'tooOld': return p.tooOld;
      // Google's only: the keys its spend is counted from are no longer the
      // ones the reading was entered with.
      case 'credentialsChanged': return 'on ' + utcDay(at) + ', entered before its keys changed; not used';
      case 'future': return 'dated in the future; not used';
      default: return 'on ' + utcDay(at) + '; not used';
    }
  }
  function creditCellsOf(lane, account, now) {
    const {p} = lane;
    const s = account.settings || {};
    // A value entered here carries its mark; it is the only kind there is. A
    // pending account's state carries no monthly credit text, so its amount
    // is the one saved.
    const credit = account.monthlyCreditSource === 'dashboard'
      ? [h('span', {class: 'num'}, monthlyCreditTextOf(account)), secondary(setMark(), 'entered here')]
      : [muted('Not set')];
    const refill = typeof account.renewsAtEpoch === 'number'
      ? [utcDay(account.renewsAtEpoch), secondary(setMark(), 'entered here · ', untilText(account.renewsAtEpoch, now))]
      : [muted('Not set')];
    const reading = s.reading
      ? [h('span', {class: 'num'}, moneyText(s.reading.remainingUsd)), secondary(unusedText(s.readingUnusedReason || '', s.reading.atEpoch, p))]
      : [muted(p.noReading)];
    let used;
    if (account.hasEstimate) {
      const out = account.state === 'out';
      const percent = Math.max(0, Math.min(100, 100 - (Number.isFinite(account.remainingPercent) ? account.remainingPercent : 0)));
      const left = out && account.estimateLeftText ? 'out · the estimate had ' + account.estimateLeftText + ' left' : (account.lowerBound ? '≤ ' : '≈ ') + account.leftText + ' left';
      const progress = h('progress', {max: '100', 'aria-label': creditName(account) + ' credit used'});
      progress.value = percent;
      used = [h('span', {class: 'num'}, (account.lowerBound && !p.stacking ? '≥ ' : '') + account.usedText + ' of ' + creditOf(account, p)), progress, secondary(left)];
    } else if (typeof account.spentSinceEpoch === 'number' && account.spentText) used = [h('span', {class: 'num'}, account.spentText + (isObject(account.costReport) ? ' spent' : ' metered')), secondary('no credit to count against')];
    else used = [muted('—')];
    // An OpenAI account's settled days, from OpenAI's cost report.
    const report = costReportText(account.costReport);
    if (report) used.push(secondary(report));
    const [word, tone] = statePill(account, p);
    const statusCell = [h('span', {class: 'pill' + (tone ? ' ' + tone : '')}, word), account.issue ? secondary(account.issue) : null];
    const info = editorInfoOf(lane);
    if (info && info.available === true && s.editable && wantsReading(account)) {
      statusCell.push(h('span', {class: 'secondary'}, link(p.statusLink, () => enterReadingOf(lane, account.id),
        {id: p.ids.reading + account.id, 'data-account': account.id, disabled: editing(), 'aria-label': p.statusLink + ' for ' + creditName(account)})));
    }
    return [credit, refill, reading, used, statusCell];
  }
  function creditsHint(doc, p) {
    const pool = doc.pool || {};
    const accounts = accountsOf(doc);
    if (!pool.hasEstimate) return noneCountedText(accounts, p);
    return poolHint(doc, p, id => { const account = accounts.find(item => item.id === id); return account ? creditName(account) : id; });
  }
  // A reading for the account id names, as the status now lists it.
  function enterReadingOf(lane, id) {
    const {p, credits} = lane;
    const account = accountsOf(creditDocumentOf(lane)).find(item => item.id === id);
    if (!account || editing()) return;
    startCreditsOf(lane);
    credits.draft = editCredit(credits.draft, {id: account.id, settings: settingsIn(lane, account)}, creditName(account), 'reading', {kind: 'set', amount: '', at: newReadingAt(settingsIn(lane, account).reading, nowSeconds())});
    renderAll();
    const index = accountsOf(creditDocumentOf(lane)).findIndex(item => item.id === account.id);
    focusLater(p.ids.credit + '-' + index + '-amount');
  }
  function startCreditsOf(lane) {
    const {p, credits} = lane;
    if (editing()) return;
    credits.draft = emptyDraft();
    credits.overlay = {};
    setEditing(credits, true);
    renderAll();
    const first = firstControl(p.creditsSection);
    if (first) first.focus();
  }
  function cancelCreditsOf(lane) {
    const {credits} = lane;
    credits.draft = emptyDraft();
    credits.overlay = {};
    setEditing(credits, false);
    renderAndRefocus(credits);
  }
  function renderCreditsOf(lane) {
    const {p, credits} = lane;
    const section = $(p.creditsSection);
    if (!section) return;
    const editor = editorInfoOf(lane);
    const state = creditStateOf(lane);
    const doc = creditDocumentOf(lane);
    const orphans = orphansOf(lane);
    // A card being edited stays, whatever the status says, so it can be
    // saved or cancelled.
    const shown = editor !== null && (p.creditsCardAlways || credits.editing || doc !== null || orphans.length > 0 || heldCreditsOf(editor).length > 0);
    section.hidden = !shown;
    if (!shown) return;
    if (credits.editing) { keepFocus(() => replaceEdit(section, creditsEditOf(lane))); return; }
    const accounts = accountsOf(doc);
    const off = unavailableText(editor, p);
    const canEdit = editor.available === true && (accounts.some(account => account.settings && account.settings.editable) || orphans.length > 0);
    const counted = doc && doc.pool ? doc.pool.countedCount : 0;
    const editLabel = creditsEditLabel(accounts, counted);
    const head = h('div', {class: 'section-head'},
      h('h2', {id: p.creditsSection + '-heading', tabindex: '-1'}, p.creditsHeading),
      credits.saved ? savedLine(credits.saved) : h('span', {class: 'hint'}, off ? 'Saved values cannot be read' : doc ? creditsHint(doc, p) : state ? p.noneYet : 'Waiting for Quota Cache’s first figures'),
      canEdit ? h('div', {class: 'head-actions'}, editButton(editLabel, () => startCreditsOf(lane), editLabel === SET_CREDITS, editing(), credits.key + '-edit')) : null);
    const alerts = off ? [h('div', {class: 'alert error', role: 'alert'}, off)] : [];
    const orphanLines = orphans.map(orphan => h('p', {class: 'orphan'}, 'Saved values for ' + p.aNoun + ' no longer listed under ' + p.listedUnder + ': ', h('span', {class: 'num'}, orphan.id), canEdit ? ' · clear them under ' + editLabel : ''));
    const heldLines = heldLinesOf(editor);
    const unreadable = organizationsUnreadableOf(lane);
    if (!doc) {
      settle(section, [head, ...alerts, h('div', {class: 'card'}, h('p', {class: 'empty'}, !state
        ? 'Quota Cache has not worked out its credit figures yet. They appear here shortly after it starts.'
        : unreadable ? p.noneReadable : p.noneListed), orphanLines, heldLines)]);
      return;
    }
    const now = nowSeconds();
    const pool = doc.pool || {};
    const [totalHead, totalFigures] = poolTotal(pool, p);
    const total = pool.hasEstimate ? h('tfoot', null, h('tr', null, h('td', {colspan: '6'}, h('b', null, totalHead), totalFigures))) : null;
    const table = h('table', null,
      h('thead', null, h('tr', null, [p.rowNoun, 'Monthly credit', p.refillColumn, p.readingNoun, 'Credit used (est.)', 'Status'].map(title => h('th', {scope: 'col'}, title)))),
      h('tbody', null, accounts.map(account => {
        const cells = creditCellsOf(lane, account, now);
        return h('tr', null,
          h('td', {class: 'account', title: account.organizationId}, creditName(account), secondary(p.shortId(account.organizationId))),
          cells.map(content => h('td', null, content)));
      })),
      total);
    const pricedOn = doc.pricing && /^\d{4}-\d{2}-\d{2}$/.test(doc.pricing.asOf) ? utcDay(dateEpoch(doc.pricing.asOf)) : doc.pricing ? doc.pricing.asOf : '';
    // The accounts OpenAI's cost report covers, which the foot names when
    // there are others.
    const covered = accounts.filter(account => costReportText(account.costReport) !== null);
    const covers = covered.length < accounts.length ? covered.map(creditName).join(', ') : '';
    settle(section, [head, ...alerts, h('div', {class: 'card'}, h('div', {id: credits.key + '-table', class: 'table-wrap', tabindex: '0', role: 'region', 'aria-label': p.creditsLabel}, table), orphanLines, heldLines,
      h('div', {class: 'card-foot'}, h('p', null, p.creditsFootIntro +
        (accounts.some(account => account.monthlyCreditSource === 'dashboard' || account.renewsSource === 'dashboard') ? '● marks a value entered here. ' : '') +
        p.creditsFoot(pricedOn, costReportThrough(accounts), covers))))]);
  }
  // One line per held value, with nothing to press: clearing one could delete
  // values an organization in the unreadable file still uses.
  function heldLinesOf(editor) {
    return heldCreditsOf(editor).map(row => h('p', {class: 'orphan'}, 'Saved values kept while Quota Cache cannot read its organizations file: ', h('span', {class: 'num'}, row.id),
      ' · used again once the file is fixed or a good copy put back'));
  }
  function creditsPlanNowOf(lane) {
    const editor = editorInfoOf(lane);
    return creditPlan(accountsOf(creditDocumentOf(lane)), lane.credits.draft, nowSeconds(), account => settingsIn(lane, account),
      {maxItems: limits(editor).maxApiCreditItems, maxBytes: limits(editor).maxBytes}, lane.p.creditsKind, lane.p.words);
  }
  const markOf = (lane, id, key) => lane.credits.marks[id + ':' + key] || null;
  function editCreditFieldOf(lane, account, key, edit) {
    const {credits} = lane;
    credits.draft = editCredit(credits.draft, {id: account.id, settings: settingsIn(lane, account)}, creditName(account), key, edit);
    // A mark is about the value it was left under; a new one replaces it.
    const prefix = account.id + ':' + key;
    for (const at of Object.keys(credits.marks)) if (at.startsWith(prefix)) delete credits.marks[at];
  }
  function creditsEditOf(lane) {
    const {p, credits} = lane;
    const doc = creditDocumentOf(lane);
    const accounts = accountsOf(doc);
    const now = nowSeconds();
    const busy = credits.saving;
    const rows = accounts.map((account, index) => {
      const settings = settingsIn(lane, account);
      const name = creditName(account);
      const idOf = part => p.ids.credit + '-' + index + '-' + part;
      // Every row's fields share their visible labels, so each input is
      // named by its organization first, then its label.
      const named = part => idOf('name') + ' ' + idOf(part);
      const head = h('div', {class: 'org-head'}, h('b', {id: idOf('name')}, name), secondary(account.organizationId));
      if (credits.gone.has(account.id)) return h('div', {class: 'org-edit'}, head, h('p', {class: 'locked'}, 'Quota Cache no longer offers this ' + p.noun[0] + ' for editing, so your change to it was dropped. Cancel, then select Refresh view to see why.'));
      // Every organization is editable while the saved settings can be read.
      if (!settings.editable) return h('div', {class: 'org-edit'}, head, h('p', {class: 'locked'}, p.notEditable));
      const row = creditRow(settings, credits.draft.rows[account.id], now, p.words);
      const monthly = h('input', {id: idOf('monthly'), type: 'text', inputmode: 'decimal', value: row.monthlyUsd.text, placeholder: 'not set', disabled: busy, spellcheck: 'false', autocomplete: 'off', 'aria-labelledby': named('monthly-label'), 'aria-describedby': idOf('monthly-caps'),
        on: {input: event => { editCreditFieldOf(lane, account, 'monthlyUsd', {kind: 'set', text: event.target.value}); updateCreditsOf(lane); }}});
      const refill = h('input', {id: idOf('refill'), type: 'date', value: row.renews.text, min: '2000-01-01', max: '2099-12-31', disabled: busy, 'aria-labelledby': named('refill-label'), 'aria-describedby': idOf('refill-caps'),
        on: {
          input: event => { editCreditFieldOf(lane, account, 'renews', {kind: 'set', text: event.target.value, incomplete: event.target.validity.badInput || undefined}); updateCreditsOf(lane); },
          focus: () => { credits.focused = account.id; updateCreditsOf(lane); },
          blur: () => { credits.focused = null; updateCreditsOf(lane); },
        }});
      return h('div', {class: 'org-edit', 'data-account': account.id},
        head,
        h('div', {class: 'edit-grid'},
          h('div', {class: 'field'}, h('label', {class: 'label', for: idOf('monthly'), id: idOf('monthly-label')}, 'Monthly credit, USD'), box('', '$', monthly), h('span', {id: idOf('monthly-caps'), class: 'caps', 'data-caps': 'monthlyUsd'})),
          h('div', {class: 'field'}, h('label', {class: 'label', for: idOf('refill'), id: idOf('refill-label')}, p.refillLabel), box('', null, refill), h('span', {id: idOf('refill-caps'), class: 'caps', 'data-caps': 'renews'})),
          readingPartOf(lane, account, settings, row, index, busy, now)));
    });
    const orphans = liveOrphans(orphansOf(lane), credits.gone, credits.revised).map((orphan, index) => {
      const removing = credits.draft.remove[orphan.id] !== undefined;
      const idOf = part => p.ids.credit + '-orphan-' + index + '-' + part;
      return h('p', {class: 'orphan'}, 'Saved values for ' + p.aNoun + ' no longer listed under ' + p.listedUnder + ': ', h('span', {class: 'num'}, orphan.id), sep(),
        removing ? [h('span', {class: 'dirty'}, 'removing'), sep(), link('Undo', () => { credits.draft = markRemoved(credits.draft, orphan, false); renderAll(); focusFirst(idOf('remove')); }, {id: idOf('undo'), disabled: busy})]
          : link('Remove', () => { credits.draft = markRemoved(credits.draft, orphan, true); renderAll(); focusFirst(idOf('undo')); }, {id: idOf('remove'), disabled: busy, 'aria-label': 'Remove saved values for ' + orphan.id}));
    });
    const form = h('form', {novalidate: true, class: 'card', 'aria-label': p.creditsFormLabel, 'aria-busy': busy ? 'true' : null, on: {submit: event => { event.preventDefault(); saveCreditsOf(lane); }}},
      rows, orphans, heldLinesOf(editorInfoOf(lane)), h('div', {class: 'foot-slot'}));
    const plan = creditsPlanNowOf(lane);
    const nodes = [editHead(p.creditsSection + '-heading', p.creditsHeading, credits, plan.unsaved), form];
    fillCreditsOf(lane, form, plan);
    return nodes;
  }
  function readingPartOf(lane, account, settings, row, index, busy, now) {
    const {p, credits} = lane;
    const reading = row.reading;
    const idOf = part => p.ids.credit + '-' + index + '-' + part;
    // Each press says where focus goes next, the first of focus that is
    // there: the link that undoes it, or the reading's first action again.
    const set = (edit, ...focus) => { editCreditFieldOf(lane, account, 'reading', edit); renderAll(); focusFirst(...focus); };
    const atRest = [idOf('reading-change'), idOf('reading-add'), idOf('reading-clear')];
    if (reading.edit && reading.edit.kind === 'set') {
      const edit = reading.edit;
      const amount = h('input', {id: idOf('amount'), type: 'text', inputmode: 'decimal', value: reading.amount.text, disabled: busy, spellcheck: 'false', autocomplete: 'off',
        'aria-labelledby': [idOf('name'), idOf('amount-label')].join(' '), 'aria-describedby': idOf('reading-caps'),
        on: {input: event => { editCreditFieldOf(lane, account, 'reading', Object.assign({}, credits.draft.rows[account.id].reading, {amount: event.target.value})); updateCreditsOf(lane); }}});
      const at = h('input', {id: idOf('at'), type: 'datetime-local', value: edit.at, min: localInputValue(now - READING_PICK_AGE), max: localInputValue(now + READING_MAX_AHEAD), disabled: busy,
        'aria-labelledby': [idOf('name'), idOf('reading-label'), idOf('at-label')].join(' '), 'aria-describedby': idOf('reading-caps'),
        on: {input: event => { editCreditFieldOf(lane, account, 'reading', Object.assign({}, credits.draft.rows[account.id].reading, {at: event.target.value})); updateCreditsOf(lane); }}});
      return h('div', {class: 'field'}, h('span', {class: 'label', id: idOf('reading-label')}, p.readingNoun),
        h('div', {class: 'reading-fields'},
          h('div', null, h('label', {class: 'sublabel', for: idOf('amount'), id: idOf('amount-label')}, p.readingLeft), box(' is-changed', '$', amount)),
          h('div', null, h('label', {class: 'sublabel', for: idOf('at'), id: idOf('at-label')}, 'at, your time'), box(' when is-changed', null, at))),
        h('span', {id: idOf('reading-caps'), class: 'caps', 'data-caps': 'reading'}),
        h('span', {class: 'cap'}, link(reading.stored ? 'Keep the saved one' : 'Cancel', () => set(undefined, ...atRest), {id: idOf('reading-cancel'), disabled: busy, 'aria-label': (reading.stored ? 'Keep the saved one: ' + p.readingNoun + ' for ' : 'Cancel the new ' + p.readingNoun + ' for ') + creditName(account)})),
        h('span', {class: 'cap help'}, p.readingHelp));
    }
    const stored = reading.stored;
    const change = () => { set({kind: 'set', amount: stored ? stored.remainingUsd : '', at: localInputValue(stored ? stored.atEpoch : nowSeconds())}); focusLater(idOf('amount')); };
    const add = () => { set({kind: 'set', amount: '', at: newReadingAt(stored, nowSeconds())}); focusLater(idOf('amount')); };
    let line;
    if (reading.edit && reading.edit.kind === 'clear') line = [h('span', {class: 'dirty'}, 'cleared'), sep(), link('Undo', () => set(undefined, ...atRest), {id: idOf('reading-undo'), disabled: busy})];
    else if (!stored) line = [p.noReading, sep(), link('Add', add, {id: idOf('reading-add'), disabled: busy, 'aria-label': 'Add ' + p.aReading + ' for ' + creditName(account)})];
    else {
      line = [h('b', {class: 'num'}, moneyText(stored.remainingUsd)), ' ', reading.unusedReason === '' ? 'at ' + localDateTime(stored.atEpoch) + ' · ' + utcStamp(stored.atEpoch) : unusedText(reading.unusedReason, stored.atEpoch, p)];
      if (reading.unusedReason === '') line.push(sep(), link('Change', change, {id: idOf('reading-change'), disabled: busy, 'aria-label': 'Change the ' + p.readingNoun + ' for ' + creditName(account)}));
      else line.push(sep(), link('Add', add, {id: idOf('reading-add'), disabled: busy, 'aria-label': 'Add ' + p.aReading + ' for ' + creditName(account)}));
      line.push(sep(), link('Clear', () => set({kind: 'clear'}, idOf('reading-undo')), {id: idOf('reading-clear'), disabled: busy, 'aria-label': 'Clear the ' + p.readingNoun + ' for ' + creditName(account)}));
    }
    return h('div', {class: 'field'}, h('span', {class: 'label'}, p.readingNoun), h('span', {class: 'cap'}, line), h('span', {class: 'caps', 'data-caps': 'reading'}));
  }
  // Under a money or date field: where its value comes from, or what is
  // about to happen to it (Quota Glance's FieldCap), then hints, the
  // captions that say what to enter.
  function fieldCapsOf(lane, account, key, state, kind, busy, hints) {
    const {p} = lane;
    const shown = value => (kind === 'money' ? moneyText(value) : utcDay(dateEpoch(value)));
    const index = accountsOf(creditDocumentOf(lane)).findIndex(item => item.id === account.id);
    const input = p.ids.credit + '-' + index + '-' + (key === 'monthlyUsd' ? 'monthly' : 'refill');
    const edit = next => { editCreditFieldOf(lane, account, key, next); renderAll(); focusLater(input); };
    const undo = () => link('Undo', () => edit(undefined), {disabled: busy});
    const clear = () => link('Clear', () => edit({kind: 'drop'}), {disabled: busy, 'aria-label': 'Clear the ' + (kind === 'money' ? 'monthly credit' : p.refillNoun) + ' for ' + creditName(account)});
    const mark = markOf(lane, account.id, key);
    const out = [];
    if (state.error !== null) {
      out.push(h('span', {class: 'cap bad'}, state.ambiguous
        ? ['A comma is ambiguous. Did you mean ', link(state.ambiguous.decimal, () => edit({kind: 'set', text: state.ambiguous.decimal}), {class: 'link num', 'aria-label': 'Use ' + state.ambiguous.decimal}), ' or ',
          link(state.ambiguous.thousands, () => edit({kind: 'set', text: state.ambiguous.thousands}), {class: 'link num', 'aria-label': 'Use ' + state.ambiguous.thousands}), '?']
        : state.error, sep(), undo()));
      return out;
    }
    if (mark) out.push(h('span', {class: 'cap ' + mark.tone}, mark.text));
    if (state.edit && state.edit.kind === 'drop') {
      out.push(h('span', {class: 'cap'}, h('span', {class: 'dirty'}, 'cleared'), sep(), undo()));
    } else if (state.changed) {
      out.push(h('span', {class: 'cap'}, h('span', {class: 'dirty'}, 'changed'), sep(), state.stored ? ['was ', h('b', {class: 'num'}, shown(state.stored))] : 'was not set', sep(), undo()));
      // A value set here can still be cleared while it is being changed.
      if (state.source === 'dashboard') out.push(h('span', {class: 'cap'}, clear()));
    } else if (state.source === 'dashboard') {
      out.push(h('span', {class: 'cap'}, setMark(), 'entered here', sep(), clear()));
    } else {
      out.push(h('span', {class: 'cap'}, 'not set'));
    }
    out.push(...hints);
    return out;
  }
  function readingCapsOf(lane, account, reading) {
    const {p, credits} = lane;
    const out = [];
    const edit = reading.edit;
    const mark = markOf(lane, account.id, 'reading.remainingUsd') || markOf(lane, account.id, 'reading.at');
    if (edit && edit.kind === 'set') {
      const index = accountsOf(creditDocumentOf(lane)).findIndex(item => item.id === account.id);
      // The reading as the draft holds it when pressed: the node stays while
      // its time is typed (settle).
      const pick = value => { editCreditFieldOf(lane, account, 'reading', Object.assign({}, credits.draft.rows[account.id].reading, {amount: value})); renderAll(); focusLater(p.ids.credit + '-' + index + '-amount'); };
      if (reading.at !== null) out.push(h('span', {class: 'cap'}, h('span', {class: 'num'}, '= ' + utcDay(reading.at) + ', ' + utcClock(reading.at))));
      if (reading.amount.error !== null) {
        out.push(h('span', {class: 'cap bad'}, reading.amount.ambiguous
          ? ['A comma is ambiguous. Did you mean ', link(reading.amount.ambiguous.decimal, () => pick(reading.amount.ambiguous.decimal), {class: 'link num'}), ' or ', link(reading.amount.ambiguous.thousands, () => pick(reading.amount.ambiguous.thousands), {class: 'link num'}), '?']
          : reading.amount.error));
      }
      if (reading.atError !== null) out.push(h('span', {class: 'cap bad'}, reading.atError));
      if (reading.onRefillDay) out.push(h('span', {class: 'cap warn'}, p.refillDay));
    }
    if (mark) out.push(h('span', {class: 'cap ' + mark.tone}, mark.text));
    return out;
  }
  // Fills every caption, box and the foot from the draft; the inputs stay.
  function fillCreditsOf(lane, root, plan) {
    const {p, credits} = lane;
    const accounts = accountsOf(creditDocumentOf(lane));
    const now = nowSeconds();
    const busy = credits.saving;
    // What to enter in a field, where the provider says (OpenAI's and
    // Google's monthly credit and refill or grant date), on a row with no
    // value of its own there yet.
    const help = (text, field) => (text && !field.stored ? [h('span', {class: 'cap help'}, text)] : []);
    accounts.forEach((account, index) => {
      const settings = settingsIn(lane, account);
      if (!settings.editable) return;
      const holder = root.querySelector('[data-account="' + CSS.escape(account.id) + '"]');
      if (!holder) return;
      const row = creditRow(settings, credits.draft.rows[account.id], now, p.words);
      const refillValue = row.renews.error === null ? row.renews.desired || row.renews.text : '';
      const cycle = refillValue ? cycleOn(refillValue, now) : null;
      const rule = refillValue ? refillRule(refillValue, p.refillVerb) : null;
      const hint = (credits.focused === account.id || row.renews.changed) && (cycle || rule)
        ? [h('span', {class: 'cap help'}, rule, rule && cycle ? h('br') : null, cycle ? cycleText(cycle, p.stacking) : null)] : [];
      // Captions keep every node that did not change (settle): focus
      // entering or leaving a refill date, which shows or hides its hint,
      // and the window taking focus again (resync) must not take away the
      // link the reader is on or is pressing.
      const caps = key => holder.querySelector('[data-caps="' + key + '"]');
      settle(caps('monthlyUsd'), fieldCapsOf(lane, account, 'monthlyUsd', row.monthlyUsd, 'money', busy, help(p.monthlyHelp, row.monthlyUsd)));
      settle(caps('renews'), fieldCapsOf(lane, account, 'renews', row.renews, 'date', busy, [...hint, ...help(p.refillHelp, row.renews)]));
      settle(caps('reading'), readingCapsOf(lane, account, row.reading));
      // A field is bad when the page refuses its value, or when Quota Cache
      // refused it at the last save; its box and aria-invalid say so alike.
      const refused = key => (markOf(lane, account.id, key) || {}).tone === 'bad';
      const state = (field, key) => ({changed: field.changed, dropped: Boolean(field.edit && field.edit.kind === 'drop'), bad: field.error !== null || refused(key), busy});
      const monthly = within(root, p.ids.credit + '-' + index + '-monthly');
      const refill = within(root, p.ids.credit + '-' + index + '-refill');
      if (monthly) fillBox(monthly, '', state(row.monthlyUsd, 'monthlyUsd'));
      if (refill) fillBox(refill, '', state(row.renews, 'renews'));
      const amount = within(root, p.ids.credit + '-' + index + '-amount');
      const at = within(root, p.ids.credit + '-' + index + '-at');
      if (amount && row.reading.amount) fillBox(amount, '', {changed: true, bad: row.reading.amount.error !== null || refused('reading.remainingUsd'), busy});
      if (at) fillBox(at, ' when', {changed: true, bad: row.reading.atError !== null || refused('reading.at'), busy});
    });
    const session = sessionState() || {};
    const blocked = session.block || (plan.tooLarge ? 'Too many changes for one save; undo some, save, then make the rest.' : null);
    const foot = root.querySelector('.edit-foot');
    if (foot) { fillFoot(foot, credits, plan, blocked, session.note || null); return; }
    const slot = root.querySelector('.foot-slot');
    if (slot) slot.replaceWith(editFoot(credits, p.creditsEditHelp, plan, blocked, () => cancelCreditsOf(lane), session.note || null));
  }
  function updateCreditsOf(lane) {
    const {p, credits} = lane;
    const section = $(p.creditsSection);
    if (!section || !credits.editing) return;
    const plan = creditsPlanNowOf(lane);
    fillCreditsOf(lane, section, plan);
    const head = section.querySelector('.section-head');
    const hint = head && head.querySelector('.hint');
    if (hint && plan.unsaved === 0) hint.remove();
    else if (hint) hint.textContent = plan.unsaved + ' unsaved';
    else if (head && plan.unsaved > 0) head.append(h('span', {class: 'hint'}, plan.unsaved + ' unsaved'));
  }
  const renderCredits = () => renderCreditsOf(claudeLane);
  const creditsPlanNow = () => creditsPlanNowOf(claudeLane);
  const updateCredits = () => updateCreditsOf(claudeLane);
  async function saveCreditsOf(lane) {
    const {p, credits} = lane;
    const plan = creditsPlanNowOf(lane);
    if (plan.batch === null || credits.saving) return;
    credits.saving = true;
    credits.status = null;
    credits.marks = {};
    renderAndRefocus(credits);
    const outcome = outcomeOf(await send(plan.batch));
    credits.saving = false;
    const accounts = accountsOf(creditDocumentOf(lane));
    switch (outcome.kind) {
      case 'saved':
        setEditing(credits, false);
        credits.draft = emptyDraft();
        credits.overlay = {};
        showSaved(credits, outcome.unchanged ? 'Already saved. Nothing needed changing.' : 'Saved ' + plural(plan.changes, 'change', 'changes') + p.creditsSaved);
        page.reload();
        break;
      case 'conflict': {
        // Each conflicting row takes what is stored now, and says so under
        // the fields that moved; every other row's draft is kept.
        const marks = {};
        for (const id of outcome.ids) {
          const account = accounts.find(item => item.id === id);
          const current = outcome.current[id];
          if (account && isObject(current)) {
            for (const key of conflictFields(settingsIn(lane, account), current, credits.draft.rows[id])) marks[id + ':' + (key === 'reading' ? 'reading.remainingUsd' : key)] = {text: CONFLICT_FIELD, tone: 'warn'};
            credits.overlay[id] = {settings: current, over: account.settings.revision};
          } else if (!account) orphanAfterConflict(current, credits.gone, credits.revised, id);
        }
        const next = dropConflicts(credits.draft, outcome.ids);
        credits.draft = next.draft;
        credits.marks = marks;
        credits.status = {tone: 'bad', text: outcome.text};
        credits.failed = next.retry;
        break;
      }
      case 'field':
        credits.marks = {[outcome.id + ':' + outcome.field]: {text: refusalWords(lane, outcome), tone: 'bad'}};
        credits.status = {tone: 'bad', text: FIELD_FOOT};
        credits.failed = true;
        break;
      case 'failed':
        // Without a session, or with a key CPA refused, the foot says so
        // itself from the session, for as long as it holds.
        if (outcome.signIn) break;
        if (outcome.code === 'not_editable' && outcome.ids.length > 0) {
          // The rows the plugin no longer offers go, by name, so the others
          // can be saved; the held view would never drop them itself.
          const next = dropRefused(credits.draft, outcome.ids, id => id);
          for (const id of outcome.ids) credits.gone.add(id);
          credits.draft = next.draft;
          credits.status = {tone: 'bad', text: refusedRowsText(next.names, next.retry)};
          credits.failed = next.retry;
          break;
        }
        credits.status = {tone: 'bad', text: outcome.text};
        credits.failed = true;
        break;
      default:
        credits.status = {tone: 'unknown', text: outcome.text};
        credits.failed = true;
    }
    renderAndRefocus(credits);
  }

  // ---------------------------------------------------------------------------
  // Claude renewal dates: one row per Claude credential that can take a date,
  // and the dates saved for credentials CPA no longer lists

  function renewalSettingOf(credential) {
    return Object.prototype.hasOwnProperty.call(renewals.overlay, credential.auth_index) ? renewals.overlay[credential.auth_index] : credential.renewal || null;
  }
  const credentialName = credential => credential.name || credential.auth_index;
  function planOf(credential) {
    const entries = status && isObject(status.entries) ? status.entries : {};
    const entry = entries['claude:' + credential.auth_index];
    const plan = entry && (entry.plan || (entry.account_details && entry.account_details.plan));
    if (typeof plan !== 'string' || plan === '') return '';
    return plan.replace(/_/g, ' ').replace(/^./, first => first.toUpperCase());
  }
  function renewalCells(credential, now) {
    const at = credential.renewal_at_epoch;
    const source = credential.renewal_source;
    const period = credential.billing_period === 'annual' ? 'yearly' : credential.billing_period === 'monthly' ? 'monthly' : '';
    const renews = typeof at === 'number' ? [(source === 'estimated' ? '~' : '') + utcDay(at), secondary(untilText(at, now) + (period ? ' · ' + period : ''))] : [muted('—')];
    const estimate = typeof credential.renewal_estimate_at_epoch === 'number' ? credential.renewal_estimate_at_epoch : null;
    let from;
    if (source === 'dashboard') from = [setMark(), 'entered here', estimate !== null ? secondary('estimate ~' + utcDay(estimate)) : null];
    else if (source === 'estimated') from = ['estimated', secondary('from when the subscription started')];
    else if (source === 'reported') from = ['reported', secondary('by the provider')];
    else from = [muted('not known yet')];
    return [renews, from];
  }
  function startRenewals() {
    if (editing()) return;
    renewals.draft = emptyDraft();
    renewals.overlay = {};
    setEditing(renewals, true);
    renderAll();
    const first = firstControl('renewals');
    if (first) { first.focus(); first.scrollIntoView({block: 'center'}); }
  }
  function cancelRenewals() {
    renewals.draft = emptyDraft();
    renewals.overlay = {};
    setEditing(renewals, false);
    renderAndRefocus(renewals);
  }
  function renderRenewals() {
    const section = $('renewals');
    if (!section) return;
    const editor = editorInfo();
    section.hidden = editor === null;
    if (!editor) return;
    if (renewals.editing) { keepFocus(() => replaceEdit(section, renewalsEdit())); return; }
    const credentials = credentialsOf(editor);
    const orphans = renewalOrphansOf(editor);
    const off = unavailableText(editor, claudeLane.p);
    const canEdit = editor.available === true && (credentials.some(c => c.renewal_editable === true) || orphans.length > 0);
    const now = nowSeconds();
    const head = h('div', {class: 'section-head'},
      h('h2', {id: 'renewals-heading', tabindex: '-1'}, 'Claude renewal dates'),
      renewals.saved ? savedLine(renewals.saved) : h('span', {class: 'hint'}, 'When each Claude subscription renews · Codex reports its own'),
      canEdit ? h('div', {class: 'head-actions'}, editButton('Set renewal dates', startRenewals, false, editing(), 'qc-renewals-edit')) : null);
    const alerts = off ? [h('div', {class: 'alert error', role: 'alert'}, off)] : [];
    if (!credentials.length && !orphans.length) {
      settle(section, [head, ...alerts, h('div', {class: 'card'}, h('p', {class: 'empty'}, 'No Claude subscriptions in CPA yet. They are listed here after Quota Cache’s next scan.'))]);
      return;
    }
    const table = credentials.length ? h('div', {id: 'qc-renewals-table', class: 'table-wrap', tabindex: '0', role: 'region', 'aria-label': 'Claude renewal dates by account'}, h('table', null,
      h('thead', null, h('tr', null, ['Account', 'Plan', 'Renews (UTC)', 'Source'].map(title => h('th', {scope: 'col'}, title)))),
      h('tbody', null, credentials.map(credential => {
        const [renews, from] = renewalCells(credential, now);
        return h('tr', null,
          h('td', {class: 'account', title: credential.auth_index}, credentialName(credential), secondary('…' + credential.auth_index.slice(-12) + (credential.disabled ? ' · disabled in CPA' : ''))),
          h('td', null, planOf(credential) || muted('—')), h('td', null, renews), h('td', null, from));
      })))) : null;
    const orphanLines = orphans.map(orphan => h('p', {class: 'orphan'}, 'Saved renewal date for an account no longer in CPA: ', h('span', {class: 'num'}, shortCredentialID(orphan.id)), canEdit ? ' · remove it under Set renewal dates' : ''));
    settle(section, [head, ...alerts, h('div', {class: 'card'}, table, orphanLines,
      h('div', {class: 'card-foot'}, h('p', null, 'An estimate comes from when the subscription started, because Anthropic does not report the renewal date. A date entered here replaces it and repeats monthly, or yearly on an annual plan.')))]);
  }
  function renewalsPlanNow() {
    return renewalPlan(credentialsOf(editorInfo()), renewals.draft, renewalSettingOf, {maxItems: limits(editorInfo()).maxRenewalItems, maxBytes: limits(editorInfo()).maxBytes});
  }
  function renewalsEdit() {
    const editor = editorInfo();
    const busy = renewals.saving;
    const rows = credentialsOf(editor).map((credential, index) => {
      const name = credentialName(credential);
      const who = h('div', {class: 'field'}, h('span', null, name), h('span', {class: 'cap'}, [planOf(credential), credential.disabled ? 'disabled in CPA' : ''].filter(Boolean).join(' · ') || '…' + credential.auth_index.slice(-12)));
      if (credential.renewal_editable !== true || renewals.gone.has(credential.auth_index)) {
        const [renews, from] = renewalCells(credential, nowSeconds());
        return h('div', {class: 'org-edit'}, h('div', {class: 'edit-grid renew-grid'}, who, h('div', {class: 'field'}, renews), h('div', {class: 'field'}, from)),
          renewals.gone.has(credential.auth_index) ? h('p', {class: 'locked'}, 'Quota Cache no longer offers a renewal date for this account, so your change to it was dropped. Cancel, then select Refresh view to see why.') : null);
      }
      const state = renewalField(renewalSettingOf(credential), renewals.draft.rows[credential.auth_index] && renewals.draft.rows[credential.auth_index].date);
      const input = h('input', {id: 'qc-renewal-' + index, type: 'date', value: state.text, min: '2000-01-01', max: '2099-12-31', disabled: busy, 'aria-label': name + ' renews on, UTC', 'aria-describedby': 'qc-renewal-' + index + '-caps',
        on: {input: event => {
          renewals.draft = editRenewal(renewals.draft, Object.assign({}, credential, {renewal: renewalSettingOf(credential)}), name, {kind: 'set', text: event.target.value, incomplete: event.target.validity.badInput || undefined});
          delete renewals.marks[credential.auth_index];
          updateRenewals();
        }}});
      return h('div', {class: 'org-edit', 'data-credential': credential.auth_index},
        h('div', {class: 'edit-grid renew-grid'}, who, h('div', {class: 'field'}, box('', null, input)), h('div', {class: 'field'}, h('span', {id: 'qc-renewal-' + index + '-caps', class: 'caps', 'data-caps': 'date'}))));
    });
    const orphans = liveOrphans(renewalOrphansOf(editor), renewals.gone, renewals.revised).map((orphan, index) => {
      const removing = renewals.draft.remove[orphan.id] !== undefined;
      const idOf = part => 'qc-renewal-orphan-' + index + '-' + part;
      return h('p', {class: 'orphan'}, 'Saved renewal date for an account no longer in CPA: ', h('span', {class: 'num', title: orphan.id}, shortCredentialID(orphan.id)), sep(),
        removing ? [h('span', {class: 'dirty'}, 'removing'), sep(), link('Undo', () => { renewals.draft = markRemoved(renewals.draft, orphan, false); renderAll(); focusFirst(idOf('remove')); }, {id: idOf('undo'), disabled: busy})]
          : link('Remove', () => { renewals.draft = markRemoved(renewals.draft, orphan, true); renderAll(); focusFirst(idOf('undo')); }, {id: idOf('remove'), disabled: busy, 'aria-label': 'Remove the saved renewal date for ' + shortCredentialID(orphan.id)}));
    });
    const form = h('form', {novalidate: true, class: 'card', 'aria-label': 'Subscription renewal dates', 'aria-busy': busy ? 'true' : null, on: {submit: event => { event.preventDefault(); saveRenewals(); }}},
      rows.length ? h('div', {class: 'edit-head renew-grid', 'aria-hidden': 'true'}, h('span', null, 'Account'), h('span', null, 'Renews on, UTC'), h('span', null, 'Source')) : null,
      rows, orphans, h('div', {class: 'foot-slot'}));
    const plan = renewalsPlanNow();
    const nodes = [editHead('renewals-heading', 'Claude renewal dates', renewals, plan.unsaved), form];
    fillRenewals(form, plan);
    return nodes;
  }
  // Under a renewal date field: where the date comes from, or what is about
  // to happen to it (Quota Glance's RenewalCap).
  function renewalCaps(credential, state, index) {
    const busy = renewals.saving;
    const estimateAt = typeof credential.renewal_estimate_at_epoch === 'number' ? credential.renewal_estimate_at_epoch : credential.renewal_source === 'estimated' && typeof credential.renewal_at_epoch === 'number' ? credential.renewal_at_epoch : null;
    const estimate = estimateAt === null ? null : '~' + utcDay(estimateAt);
    const name = credentialName(credential);
    const edit = next => {
      renewals.draft = editRenewal(renewals.draft, Object.assign({}, credential, {renewal: renewalSettingOf(credential)}), name, next);
      delete renewals.marks[credential.auth_index];
      renderAll();
      focusLater('qc-renewal-' + index);
    };
    const undo = () => link('Undo', () => edit(undefined), {disabled: busy});
    const mark = renewals.marks[credential.auth_index];
    if (state.error !== null) return [h('span', {class: 'cap bad'}, state.error, sep(), undo())];
    const out = mark ? [h('span', {class: 'cap ' + mark.tone}, mark.text)] : [];
    if (state.edit && state.edit.kind === 'drop') out.push(h('span', {class: 'cap'}, h('span', {class: 'dirty'}, 'back to the estimate'), sep(), undo()));
    else if (state.changed) out.push(h('span', {class: 'cap'}, h('span', {class: 'dirty'}, 'changed'), sep(), state.stored ? ['was ', h('b', null, utcDay(dateEpoch(state.stored)))] : estimate ? ['was ', h('b', null, estimate), ', estimated'] : 'was not known', sep(), undo()));
    else if (state.source === 'dashboard') out.push(h('span', {class: 'cap'}, setMark(), 'entered here', estimate ? [sep(), 'estimate ', h('b', null, estimate)] : null, sep(), link('Use estimate', () => edit({kind: 'drop'}), {disabled: busy, 'aria-label': 'Use estimate for ' + name})));
    else if (estimate) out.push(h('span', {class: 'cap'}, 'estimate ', h('b', null, estimate), estimateAt - nowSeconds() > 31 * 86400 ? [sep(), 'yearly plan'] : null));
    else out.push(h('span', {class: 'cap'}, 'not known yet'));
    return out;
  }
  function fillRenewals(root, plan) {
    credentialsOf(editorInfo()).forEach((credential, index) => {
      if (credential.renewal_editable !== true) return;
      const holder = root.querySelector('[data-credential="' + CSS.escape(credential.auth_index) + '"]');
      if (!holder) return;
      const state = renewalField(renewalSettingOf(credential), renewals.draft.rows[credential.auth_index] && renewals.draft.rows[credential.auth_index].date);
      // Kept node by node (settle), so the window taking focus again
      // (resync) leaves Use estimate or Undo in place.
      settle(holder.querySelector('[data-caps="date"]'), renewalCaps(credential, state, index));
      const input = within(root, 'qc-renewal-' + index);
      const mark = renewals.marks[credential.auth_index];
      if (input) fillBox(input, '', {changed: state.changed, dropped: Boolean(state.edit && state.edit.kind === 'drop'), bad: state.error !== null || Boolean(mark && mark.tone === 'bad'), busy: renewals.saving});
    });
    const session = sessionState() || {};
    const blocked = session.block || (plan.tooLarge ? 'Too many changes for one save; undo some, save, then make the rest.' : null);
    const foot = root.querySelector('.edit-foot');
    if (foot) { fillFoot(foot, renewals, plan, blocked, session.note || null); return; }
    const slot = root.querySelector('.foot-slot');
    if (slot) slot.replaceWith(editFoot(renewals, 'The date on claude.ai under Settings, Billing. It repeats monthly, or yearly on an annual plan, and replaces the estimate. Codex reports its own date, so Codex accounts are not listed.', plan, blocked, cancelRenewals, session.note || null));
  }
  function updateRenewals() {
    const section = $('renewals');
    if (!section || !renewals.editing) return;
    const plan = renewalsPlanNow();
    fillRenewals(section, plan);
    const head = section.querySelector('.section-head');
    const hint = head && head.querySelector('.hint');
    if (hint && plan.unsaved === 0) hint.remove();
    else if (hint) hint.textContent = plan.unsaved + ' unsaved';
    else if (head && plan.unsaved > 0) head.append(h('span', {class: 'hint'}, plan.unsaved + ' unsaved'));
  }
  async function saveRenewals() {
    const plan = renewalsPlanNow();
    if (plan.batch === null || renewals.saving) return;
    renewals.saving = true;
    renewals.status = null;
    renewals.marks = {};
    renderAndRefocus(renewals);
    const outcome = outcomeOf(await send(plan.batch));
    renewals.saving = false;
    switch (outcome.kind) {
      case 'saved':
        setEditing(renewals, false);
        renewals.draft = emptyDraft();
        renewals.overlay = {};
        showSaved(renewals, outcome.unchanged ? 'Already saved. Nothing needed changing.' : 'Saved ' + plural(plan.changes, 'renewal date', 'renewal dates') + '.');
        page.reload();
        break;
      case 'conflict': {
        const marks = {};
        const listed = new Set(credentialsOf(editorInfo()).map(credential => credential.auth_index));
        for (const id of outcome.ids) {
          const current = outcome.current[id];
          if (!listed.has(id)) { orphanAfterConflict(current, renewals.gone, renewals.revised, id); continue; }
          renewals.overlay[id] = isObject(current) ? current : null;
          marks[id] = {text: CONFLICT_FIELD, tone: 'warn'};
        }
        const next = dropConflicts(renewals.draft, outcome.ids);
        renewals.draft = next.draft;
        renewals.marks = marks;
        renewals.status = {tone: 'bad', text: outcome.text};
        renewals.failed = next.retry;
        break;
      }
      case 'field':
        renewals.marks = {[outcome.id]: {text: outcome.text, tone: 'bad'}};
        renewals.status = {tone: 'bad', text: FIELD_FOOT};
        renewals.failed = true;
        break;
      case 'failed':
        // Without a session, or with a key CPA refused, the foot says so
        // itself from the session, for as long as it holds.
        if (outcome.signIn) break;
        if (outcome.code === 'not_editable' && outcome.ids.length > 0) {
          const next = dropRefused(renewals.draft, outcome.ids, shortCredentialID);
          for (const id of outcome.ids) renewals.gone.add(id);
          renewals.draft = next.draft;
          renewals.status = {tone: 'bad', text: refusedRowsText(next.names, next.retry)};
          renewals.failed = next.retry;
          break;
        }
        renewals.status = {tone: 'bad', text: outcome.text};
        renewals.failed = true;
        break;
      default:
        renewals.status = {tone: 'unknown', text: outcome.text};
        renewals.failed = true;
    }
    renderAndRefocus(renewals);
  }

  // ---------------------------------------------------------------------------
  // Rendering and the page's hooks

  function renderAll() {
    renderOrganizations();
    renderCredits();
    renderRenewals();
    renderOrganizationsOf(openaiLane);
    renderCreditsOf(openaiLane);
    renderOrganizationsOf(googleLane);
    renderCreditsOf(googleLane);
  }
  // Every card at rest, for a timer, a dismissal or the same status drawn
  // again, which change only what those show. A card being
  // edited is not rebuilt: its draft cannot hold a date typed halfway, which
  // a rebuild would clear, and the control the reader is on would lose focus.
  function renderAtRest() {
    if (!orgs.editing) renderOrganizations();
    if (!credits.editing) renderCredits();
    if (!renewals.editing) renderRenewals();
    if (!openaiOrgs.editing) renderOrganizationsOf(openaiLane);
    if (!openaiCredits.editing) renderCreditsOf(openaiLane);
    if (!googleOrgs.editing) renderOrganizationsOf(googleLane);
    if (!googleCredits.editing) renderCreditsOf(googleLane);
  }
  // A new status: a card being edited keeps its draft, minus rows the status
  // no longer lists, which are dropped and said so. An organizations card,
  // whose revision covers its whole list, keeps the list its renames and
  // removals were made against instead, so its Save meets the conflict
  // (organizationsHeld). Each lane's cards are judged against that lane's
  // part of the status. The same status drawn again, as when the Accounts
  // table's provider filter changes, changes nothing a card shows, so a card
  // being edited is not rebuilt.
  //
  // A status can also take away the control the reader is on in a card at
  // rest, leaving nothing under its id for keepFocus to follow. Saving the
  // first organization replaces Add organization with Edit organizations,
  // and clearing the last orphan of a card with no row to edit takes its
  // Edit button away. A save puts focus on what the card showed before the
  // status it asked for arrives (renderAndRefocus), so focus moves on here,
  // and stays in the card (focusAtRest).
  function render(next) {
    const active = document.activeElement;
    const holder = active ? cards.find(one => !one.editing && $(one.section) && $(one.section).contains(active)) : undefined;
    if (next === status) renderAtRest();
    else {
      const before = lanes.map(organizationsInfoOf);
      status = next;
      for (const lane of lanes) {
        if (!lane.credits.editing) continue;
        const held = reconcileCredits(lane.credits.draft, accountsOf(creditDocumentOf(lane)), orphansOf(lane), lane.p.listedUnder);
        lane.credits.draft = held.draft;
        if (held.dropped.length) lane.credits.status = {tone: 'warn', text: held.dropped.join(' ')};
      }
      if (renewals.editing) {
        const held = reconcileRenewals(renewals.draft, credentialsOf(editorInfo()), renewalOrphansOf(editorInfo()));
        renewals.draft = held.draft;
        if (held.dropped.length) renewals.status = {tone: 'warn', text: held.dropped.join(' ')};
      }
      lanes.forEach((lane, i) => {
        if (!lane.orgs.editing) lane.orgs.base = null;
        else if (lane.orgs.base === null) lane.orgs.base = organizationsHeld(before[i], organizationsInfoOf(lane), lane.orgs.draft);
      });
      renderAll();
    }
    const lost = document.activeElement === null || document.activeElement === document.body;
    if (holder && lost && !active.isConnected) focusAtRest(holder);
    // A link from Quota Glance names a section by its fragment, which exists
    // only once a status has drawn it, and can be scrolled to only once the
    // view around it is shown. Until then it is tried again at each render.
    if (!scrolled && /^#(organizations|api-credits|renewals|openai-organizations|openai-api-credits|google-billing-accounts|google-cloud-credits)$/.test(location.hash)) {
      const target = $(location.hash.slice(1));
      if (target && !target.hidden && target.getClientRects().length > 0) {
        scrolled = true;
        target.scrollIntoView();
      }
    }
  }
  // Leaving with unsaved edits asks first, those still to fix included.
  window.addEventListener('beforeunload', event => {
    const unsaved = (orgs.editing && organizationsPlanNow().unsaved > 0) || (credits.editing && creditsPlanNow().unsaved > 0) || (renewals.editing && renewalsPlanNow().unsaved > 0) ||
      (openaiOrgs.editing && organizationsPlanNowOf(openaiLane).unsaved > 0) || (openaiCredits.editing && creditsPlanNowOf(openaiLane).unsaved > 0) ||
      (googleOrgs.editing && organizationsPlanNowOf(googleLane).unsaved > 0) || (googleCredits.editing && creditsPlanNowOf(googleLane).unsaved > 0);
    if (unsaved) { event.preventDefault(); event.returnValue = ''; }
  });
  // Save follows the console's session: signing in again with another key in
  // another tab turns it back on without a reload.
  const resync = () => {
    if (orgs.editing) updateOrganizations(); if (credits.editing) updateCredits(); if (renewals.editing) updateRenewals();
    if (openaiOrgs.editing) updateOrganizationsOf(openaiLane); if (openaiCredits.editing) updateCreditsOf(openaiLane);
    if (googleOrgs.editing) updateOrganizationsOf(googleLane); if (googleCredits.editing) updateCreditsOf(googleLane);
  };
  window.addEventListener('focus', resync);
  window.addEventListener('storage', resync);
  document.addEventListener('visibilitychange', () => { if (!document.hidden) resync(); });

  page.attach(Object.freeze({render, editing, logic}));
})(typeof window === 'object' ? window.QuotaCachePage : undefined);
