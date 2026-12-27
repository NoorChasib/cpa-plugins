# Claude session warm-up

Warm-up sends one short prompt to an idle Claude subscription account so its
five-hour session window starts before you need it. It is off by default.
Quota Cache owns the scheduler; Quota Glance only displays its published status.
This does not advance weekly resets or spend banked resets.

## Requirements

Warm-up uses the Claude accounts CPA already holds. There is no second sign-in
and nothing to install: CPA sends each warm-up itself, through the same
executor, token refresh and proxy settings as any other request it serves.
A warm-up never touches the account's token; CPA adds it itself.

- **CPA v8.0.4 or newer.** Each warm-up is pinned to one CPA credential.
  CPA before v7.3.3, including v7.2.155, silently ignores the pin and could
  send the request through another account. Quota Cache therefore checks
  first that CPA knows the `host.http.cancel` callback, which CPA added in
  v7.3.16, after the pin. A host without it gets no warm-up and shows
  `host_unsupported`. Releases from v7.3.16 to v8.0.3 pass this check but are
  untested.
- **A Claude OAuth sign-in with a paid plan.** CPA must list the credential
  as a Claude OAuth account, enabled, and not held back by a cooldown that is
  still running. The cache must also have
  recorded a Pro, Max, Team or Enterprise plan for it, which it reads from
  Claude's account endpoints when it first polls the account. Claude API
  keys are never warmed.
- **The model in CPA's model list for that account.** `claude-haiku-5-5` is
  built into CPA from v8.0.28. On earlier releases CPA has it only once its
  model catalog download succeeds, at startup and every three hours, from
  GitHub or CPA's own mirror. A host that can reach neither fails every
  warm-up with `request_failed` until another model is chosen.

## Configure from the plugin settings page

Open **Plugins → Quota Cache → Edit config**. All of these fields appear in the
settings form; YAML edits are optional:

```yaml
warmup-enabled: true
warmup-model: claude-haiku-5-5
warmup-effort: low
warmup-hours: 00:00-24:00
warmup-timezone: UTC
```

### Restrict warm-ups to selected accounts

In Quota Cache 0.11.0 or later, set `warmup-allowlist` to the full Claude
email addresses, separated by commas.
For example, this allows two accounts for both automatic warm-ups and
**Warm all now**.

```yaml
warmup-allowlist: "one@example.com, two@example.com"
```

The list lives in CPA's saved plugin configuration. Matching ignores case
and surrounding spaces. A display label, a username alone or a missing email
cannot match. New accounts stay excluded until you add their address. Quota
Cache checks the email again before sending. Quota polling and ordinary
request routing still include the other accounts.

Omitting the key keeps the original behavior of warming all eligible accounts.
An explicit empty string (`""`) allows none. Invalid entries, including
wildcards, cause configuration rejection and stop warm-ups. Editing the list
preserves existing attempt guards. CPA cannot recall a request already sent.
Before downgrading to 0.10.0 or earlier, disable warm-ups **before**
removing `warmup-allowlist` to avoid enabling every account. For a target
older than 0.3.0, remove every `warmup-*` field, including
`warmup-enabled: false`. See the [rollback steps](credit-settings.md#rollback).

### Model and schedule

The model is a free-text field so a future model needs no plugin release.
Effort accepts `low`, `medium`, `high`, `xhigh`, or `max`. The selected model
must support the chosen value; Haiku 5.5 supports all five. Model, effort and
schedule changes apply to the next attempt without restarting the plugin.
Warm-up does not change CPA's normal request routing or model selection.
An invalid plugin configuration disables warm-up until a valid configuration
is saved again.

Hours are a daily `HH:MM-HH:MM` range in the configured IANA timezone, such as
`09:00-17:00` with `Australia/Sydney`. Overnight ranges such as `22:00-06:00`
are supported. The default enables automatic warming throughout the day once
`warmup-enabled` is switched on. Startup and session/weekly turnover become
eligible as soon as fresh quota data and the schedule allow.

On **Quota Cache** in the sidebar, **Warm all now** queues eligible accounts
outside automatic working hours too. It still skips active windows, disabled
accounts, spent weekly allowances, unknown or stale observations, provider
cooldowns, and attempts waiting out the duplicate-request guard. Reading either
dashboard never triggers a warm-up.

## Requests, confirmation and recovery

One warm-up runs at a time. It is a non-streaming CPA model request for the
`claude` provider, pinned to the account's CPA credential. The body is the
prompt `Reply only OK.` as one user turn, with `max_tokens` 32 and the
configured effort. There is no system prompt, no tools, no `thinking` field
and no alternative model. CPA never moves the request to another account: a
missing, disabled or cooling-down account fails instead. Within one warm-up,
CPA can retry the same account after a 429 with a short `Retry-After` or a
network error, up to its `request-retry` setting. No per-request switch turns
this off.

Before each request, Quota Cache checks the credential again: same auth
index, a Claude OAuth account, enabled and past any cooldown, with a paid
plan recorded. A failed check sends nothing.

Quota Cache waits at most 60 seconds. CPA's model callback has no deadline and
cannot be stopped once sent. So after 60 seconds, when warm-up is disabled, or
when the cache stops, Quota Cache stops waiting and records `outcome_unknown`
with the five-hour guard; the request may still finish upstream. No other
warm-up from the same loaded plugin starts until it returns. Quota HTTP
requests share a gate with warm-ups only while Quota Cache is waiting, so a
stalled request delays scheduled quota polls by at most a minute. Warm-up
starts are at least `request-spacing` apart.

Unloading the plugin's library waits until CPA returns from that request: at
CPA shutdown, and when the plugin is deleted or switched off in CPA. Until
then CPA applies no other configuration change and cannot load the plugin
again. A plugin update does not wait. CPA retires the old version, whose
request may still be running when the new version starts its first warm-up,
on another account: the five-hour guard in the journal still covers the
first one.

The page initially says **Waiting for quota confirmation**. A targeted poll of
that account is brought forward through the existing poller, respecting its
spacing, provider pauses and failure backoff. Only a fresh provider reset time
confirms an active session. Natural session expiry is eligible for another
warm-up after a successful observation of the new idle state. A spent weekly
must also be observed as available again first.
At session or weekly turnover, a targeted poll is brought forward rather than
waiting for the regular poll interval. It keeps the same spacing and backoff.

If CPA answered a warm-up but no observation in the next five hours showed
an active session, the account shows `unconfirmed`. A lost response remains
`outcome_unknown`. Either request may already have been billed. Automatic
retries pause until a fresh reading confirms a session or you select
**Warm all now** after the five-hour guard. A manual retry has its own guard.
If that retry fails before sending a request, the account keeps its earlier
`unconfirmed` or `outcome_unknown` status and stays manual-only.

Before a request, the attempt and a five-hour duplicate guard are saved to
`snapshot.warmup.json` beside the snapshot. Timeouts, uncertain results and
request failures keep that guard across restarts and repeated button presses.
The provider's confirmed session reset replaces it when available. Failures
that prove no request was sent retry after 15 minutes. Multiple CPA
credentials for the same email share the attempt guard, including when the
remaining login is temporarily excluded. If existing credential files switch
accounts, warm-ups for the changed logins wait until CPA has assigned all
indexes and the previous guards on those files have expired. A changed
login must also receive fresh weekly and session readings before it can
start or confirm a warm-up. Restarting while waiting can defer eligibility
until the next poll. When an index reappears after a gap, a reading from
before or at the last roster check cannot authorize a prompt. A login that
inherits an unresolved attempt or an unexpired guard, or returns to the
allowlist, must receive fresh quota after it returns. A login that loses its
email during a guard is treated as unlisted until the guard ends. An
attempt made before a login had an email is attributed to that email only
once the login takes it, and not over a session the subscription confirmed
later. An active session on another login for the
same email blocks an idle login, even if the active credential is disabled.
A setup retry for one subscription cannot clear
another's unconfirmed attempt. If the roster and runtime provide conflicting
emails, no model request is sent.

The journal retains one unresolved guard per known subscription even when
all of its logins disappear. The existing email hash lets the guard follow
a returning subscription to a different index. Without an email hash, only
the same index can be protected. If a replacement would overwrite the last
copy of another subscription's guard, that reassignment and any moves that
depend on it wait for a matching login. Unrelated logins can still run.
Expired, resolved entries are still retired.

If the roster and retained guards would exceed 256 rows, the page reports
that the journal is full. No prompts are sent. Warm-up resumes once they
fit, for example after a returning subscription takes over its retained
row. Reducing the roster can also free space. Keep the journal intact.

No token, credential ID, email, model response or upstream error is saved in
the journal. Keep it alongside the other cache data. If it is malformed or
unwritable, warm-up stops instead of discarding the duplicate protection.
Stop CPA, keep a backup of the journal and restore a known-good copy that
includes every unresolved attempt. Only move the journal aside to start over
if you have verified that no attempt is unresolved. Start CPA again to
reopen the cache and verify that the warning clears. Editing warm-up settings
alone leaves the error latched in the existing manager.

| Account error | Meaning | Next attempt |
| --- | --- | --- |
| `host_unsupported` | This CPA cannot pin a request to one account | 15 minutes |
| `subscription_login_required` | Not a Claude OAuth sign-in, or no paid plan recorded yet | 15 minutes |
| `account_unavailable` | CPA reports the account disabled, unavailable or not listed | 15 minutes |
| `identity_unknown` | CPA reported a different credential for the auth index | 15 minutes |
| `runner_busy` | An earlier request is still running in CPA | 15 minutes |
| `runner_unavailable` | The warm-up was stopped, or waited out its minute behind a quota poll, before sending | 15 minutes |
| `outcome_unknown` | Quota Cache stopped waiting and the request may have succeeded | Warm all now after five hours, unless a session is confirmed |
| `request_failed` | CPA or Anthropic refused the request, or it did not answer with a message | five-hour guard |
| `unconfirmed` | CPA answered, but no session appeared within five hours | Warm all now only |

## Spending and provider policy

Warm-up consumes subscription allowance. CPA presents subscription traffic to
Anthropic as Claude Code, as it does for every request it sends with that
account; the warm-up adds one small request per account per session window.
It is not unmodified Claude Code. Anthropic has billed traffic it treats as a
third-party app against an account's extra usage instead of its plan, and has
refused such requests with "Third-party apps now draw from your extra usage".
Warm-up that is billed this way would spend extra usage without starting the
session. Turn extra usage off in the Claude account's Usage settings if
warm-up must never spend it. A refused warm-up then fails with
`request_failed` and keeps the five-hour guard. If extra usage stays on and
a warm-up is billed to it, the account stops at `unconfirmed` after one such
request. Narrower working hours send fewer requests. API-key requests do not warm subscription quota.

The authenticated status route includes a `warmup` object. The action is
`POST /v0/management/plugins/quota-cache/warmup`, protected by CPA's management
key. There is no public-resource action. Quota Glance reads the private journal
and shows model, effort and account status; older consumers ignore the file.

## Updating from 0.3.0

Quota Cache 0.3.0 ran a separately signed-in Claude Code profile for each
account. 0.4.0 sends warm-ups through CPA instead, so there is nothing to set
up. The journal, settings and routes carry over unchanged. `warmup-cli-path`
and `warmup-profile-root` are still accepted, so the same configuration loads
on either version, and ignored: Edit config no longer offers them, and CPA's
log says on each configure that they are ignored. Quota Cache 0.4.0 leaves
the `claude-profiles` directory alone. Rolling back to 0.3.0 needs it, so
delete it only when you no longer plan to; it holds Claude sign-ins.

## Verification

`make ci` covers scheduler and runner tests, live configuration, credential
checks, durable attempts, the bounded wait and native compilation. The runner
tests use a fake host whose model callback ignores cancellation, as CPA's
does. `scripts/native-probe.py` drives one synthetic warm-up through the real
shared library and checks the pinned request, and that a host without
`host.http.cancel` gets none. None of this sends a model request. Page tests
cover the authenticated action and refusal handling. Live subscription
priming is not part of CI.
