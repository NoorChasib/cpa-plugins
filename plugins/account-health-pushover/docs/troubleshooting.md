# Troubleshooting and operator runbook

## Plugin does not appear

Check:

```bash
docker exec cli-proxy-api ls -lahR /CLIProxyAPI/plugins
docker logs --tail=200 cli-proxy-api
```

On Linux the installed library must keep the plugin-ID basename in one of the two accepted forms: `account-health-pushover.so` (manual installs at the plugins root) or `account-health-pushover-v<X.Y.Z>.so` (Plugin Store installs under `/CLIProxyAPI/plugins/linux/<goarch>/`). CPA searches `<plugins-dir>/<goos>/<goarch>` first, then the plugins root. Confirm `plugins.enabled: true`, `plugins.dir: "plugins"` for the standard `/CLIProxyAPI` working directory, and `plugins.configs.account-health-pushover.enabled: true`.

A shared library built for the wrong OS/architecture cannot load. Compare the release archive with:

```bash
docker exec cli-proxy-api uname -m
```

## Pushover configuration is missing or invalid

The status page reports only `configured`, `missing`, or `invalid`; it never prints the values.

Check that both secret variables are present inside the container without printing them:

```bash
docker exec cli-proxy-api sh -c 'test -n "$CPA_PUSHOVER_APP_TOKEN" && test -n "$CPA_PUSHOVER_USER_KEY"'
```

Pushover app/user keys must each be 30 case-sensitive alphanumeric characters. If using files, confirm the configured paths exist and are readable by the CPA process.

## Test notification fails

- HTTP 400/other 4xx: credentials/device/request configuration is invalid; the exact request is not retried.
- HTTP 429: Pushover application message allowance is exhausted; notifier status becomes unhealthy.
- HTTP 5xx/network: the plugin attempts at most three sends. Health monitoring continues even if notification delivery fails.
- `missing`/`invalid`: correct the Coolify secret or file, then run the test again; a full plugin restart is not required for environment values already visible to the process, but changing container environment variables requires container recreation/restart.

The status error is intentionally sanitized. Use Pushover's dashboard and CPA network diagnostics for further detail.

## Accounts do not appear

Invoke **Check now** through CPA's authenticated Management API, then verify:

- provider is `claude`, `codex`, or `xai` (Grok);
- the credential is OAuth, not an API key;
- CPA exposes a non-empty `auth_index`;
- CPA has finished loading the auth file;
- `providers` includes the provider.

Discovery uses the CPA roster and runtime callbacks. Only standalone weekly usage checks call `host.auth.get` to obtain the credential for a provider request.

## Account shows `quota_limited`

This is not a credential incident and does not send a failure notification. Expected examples:

- 5-hour limit;
- weekly limit;
- Claude Fable/model-scoped limit;
- HTTP 429;
- a canonical quota cooldown or recent structured HTTP 429 observation.

Routing resumes according to CPA's own cooldown logic.

## Weekly quota alerts do not arrive

Check, in order:

- `quota-alerts: true` is set and the status page's **Weekly quota alerts** tile is not `disabled`.
- The status `warnings` list does not say the host lacks `host.auth.get`/`host.http.do`; that means an older or portable CPA build without those callbacks.
- In cache-only mode, confirm that Quota Cache is running and both plugins use the same snapshot path. Check that the entry for the provider and auth index has no error, is at most 30 minutes old and has not reached its reset time. A failed cache read never triggers a direct provider request.
- For standalone polling, check the **Weekly usage** cell. A prior percentage can remain visible after a failed poll. Use the row error to diagnose the failure.
  - `usage endpoint rejected the credential (HTTP 401/403)`: the stored access token is expired or revoked. CPA refreshes tokens on use; make one request through the account or reauthenticate.
  - `codex account id could not be resolved`: the Codex auth JSON has no `account_id`/`chatgpt_account_id` and no `id_token` claim. Re-login through CPA.
  - `usage endpoint rate limited the poll (HTTP 429)`: raise `quota-poll-interval`.
  - `usage endpoint did not report a weekly window`: the provider changed its response shape. Open an issue with the field names (never values) from a manual call.
  - `usage request timed out`: raise `quota-http-timeout` or check egress from the CPA container.
- Check `warning_sent_at` and `exhausted_sent_at` in JSON status. A changed reset instant or a drop from at least the warning threshold to below it clears both. At a 95% threshold, 96%, 94%, then 96% can send two warnings even with the same reset or no reported reset.

A successful **Check now** queues a poll without waiting for the result. In cache-only mode it reads the current snapshot, so a new observation also depends on the cache writer.

## Account shows `suspect`

A current condition is ambiguous, such as a request-level 401, timeout, provider 5xx, network failure, non-definitive 403, or an unclassified future cooldown. A first ambiguous failure does not alert. Typed transient evidence uses the 10-minute `transient-confirm-after` threshold; request-level 401 evidence uses the 1-minute `unauthorized-confirm-after` threshold after the delayed recheck gives CPA time to refresh. Request evidence expires after 2 minutes, so a longer unauthorized threshold requires repeated 401s to keep the evidence current.

If the runtime returns active and available during confirmation, the state clears silently. Persistent request-level 401 evidence becomes `reauth_required`; persistent typed transient evidence becomes `credential_down`. An unknown cooldown remains non-promotable rather than being guessed to be either quota or credential failure. An elapsed retry timestamp alone is not treated as recovery; CPA must report the auth active and available.

## Account shows `reauth_required`

Current CPA runtime reported exact definitive refresh-path unauthorized/invalid-grant evidence, or request-level 401 evidence persisted beyond confirmation. Reauthenticate through CPA's normal provider flow. After CPA shows the auth active/available, invoke **Check now** through the authenticated Management API or wait for the next scan. One recovery notification is sent only if the incident alert was accepted by Pushover.

## Duplicate alerts after restart

Check `State file health` and the configured/default state path. If persistence is unavailable, monitoring continues but restart deduplication is degraded.

Default:

```text
<auth-dir>/.plugin-state/account-health-pushover/state.ahp
```

For a custom auth directory with no files at startup, set `state-file` explicitly. Confirm the directory is writable. Do not edit state while CPA is running.

## Auth Files shows `.plugin-state/account-health-pushover/...` entries

Current CPA lists every `*.json` beneath the auth directory, recursively, as an auth file. Plugin versions up to 0.3.0 stored `state.json` there, and because the plugin derived its state directory from the first listed auth file (which sorted to its own state file), every restart nested a new copy one level deeper. Each copy appeared in Auth Files as an "Other" credential with zero traffic.

Upgrade to 0.3.1 or later and restart CPA. On first load at the discovered default location, the plugin adopts the newest legacy `state.json`, saves it as `state.ahp`, and removes only verified copies and empty directories. The stale cards disappear after the next auth refresh. If you set `state-file` to a `*.json` path beneath the auth directory, the status page warns and the entry remains until you move it.

## State file is corrupt

If state is unreadable, corrupt, from a newer version, or could not be migrated, `load_error_in_memory_only` means the plugin continues monitoring without writing over the files. Existing failures may alert again because the plugin cannot read their delivery history. Stop CPA, back up the state tree, then repair permissions or restore a compatible copy. For a newer format, use a compatible plugin version. Restart CPA or reload the plugin to retry loading. **Check now** alone keeps the in-memory state.

## Monitoring snapshot is stale

A `host.auth.list` or one/more `host.auth.get_runtime` callback failed. The plugin retains the previous snapshot and does not mass-transition accounts to down. Check CPA logs and retry **Check now**.

## Status resource exposure

Current CPA resource routes are unauthenticated. The server response for the sidebar page is always the redacted, read-only view: it never solicits a management key and masks account labels/email addresses, auth indexes, reason diagnostics, notifier/monitoring errors, warnings, and state paths. It excludes tokens, raw auth JSON, and upstream response bodies. Keep CPA's port on the intended private network or protect it with the deployment reverse proxy.

A remembered management key on the same CPA origin loads the full status automatically. Without a remembered key the page makes no management request. If your proxy supplies management authentication, select **Use reverse proxy sign-in** for one same-origin request. Otherwise, sign in to the management console with **Remember password** enabled and reload. A refusal leaves the public view in place and stops the request. The authenticated view retains exact safe labels/indexes and closed reason codes, and the **Check now** / **Test notification** buttons remain protected by CPA's management key plus the plugin's same-origin CSRF gate.

## Sidebar page stays on the redacted view

The note under the status pills explains why. Common causes:

- the management console is hosted on a different origin than CPA, so its localStorage entries are not visible to the page;
- the console was signed in without **Remember password**, so no key is persisted;
- the console's `cli-proxy-auth` entry is in a format the page cannot decode. The page reads `enc::v2::` entries (Management Center v1.27.0 and later) and legacy `enc::v1::` entries; a legacy entry stops decoding when the browser's user agent changes (for example after a browser update) until the console is signed in again with **Remember password**;
- a reverse proxy strips `Authorization` or the browser session does not carry ambient management auth.

Sign in to the management console served from the same origin as CPA with **Remember password** enabled and reload, or use the authenticated JSON route and `curl`.

## Check now or Test notification returns HTTP 403

The mutating routes require browser requests to be same-origin (`Sec-Fetch-Site: same-origin` or `none`) and to include `X-Account-Health-Action: 1`; `same-site`, `cross-site`, and empty fetch metadata are rejected. When CPA is reached over plain `http://` on a non-loopback host, browsers send no fetch metadata at all; the gate then accepts a single well-formed `http://` `Origin` plus the action header and rejects `https://`, `null`, multi-valued, or malformed origins. Versions before 0.3.0 rejected every plain-HTTP browser request with this 403; upgrade the plugin. Non-browser clients such as `curl` may omit both headers. A proxy that injects management authentication must pass `Sec-Fetch-Site` unchanged. Serving CPA over HTTPS restores the strict same-origin check.

## Grok accounts show `suspect` or `credential_down` instead of `reauth_required`

At the audited CPA revision, an xAI `bad-credentials` rejection is cooled down as `payment_required` rather than triggering an immediate refresh (upstream issue #4046). The plugin treats `payment_required` as `suspect` and confirms it over `transient-confirm-after` before alerting as `credential_down`. You are still notified; the reason code is less specific until CPA changes that behavior.

## Timestamps show the wrong zone

Set `display-timezone` to an IANA zone such as `America/Los_Angeles`, or `local` for the host process zone, then reload/restart CPA. An unknown zone name falls back to UTC and adds a warning to the status page and JSON `warnings` field. Zone data is embedded in the plugin, so minimal containers without `/usr/share/zoneinfo` still resolve IANA names.

## Incident response checklist

1. Confirm whether the row is `quota_limited` or a real failure.
2. For `reauth_required`, complete provider sign-in through CPA.
3. For `credential_down`, inspect CPA auth status/provider availability; do not rotate credentials solely because one transient provider request failed.
4. Invoke **Check now** through CPA's authenticated Management API after corrective action.
5. Confirm exactly one recovery arrives.
6. Confirm status contains no tokens or Pushover values.
