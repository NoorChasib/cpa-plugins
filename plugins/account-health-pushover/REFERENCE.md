# CLIProxyAPI Account Health → Pushover

`account-health-pushover` is a native CLIProxyAPI (CPA) Go plugin that monitors Claude, Codex, and Grok (xAI) OAuth credentials and sends transition-based Pushover notifications when an account requires reauthentication or remains credential-unhealthy.

Health alerts deliberately do **not** fire for ordinary quota consumption. Five-hour limits, weekly limits, Claude model/Fable limits, HTTP 429 responses, and known quota cooldowns are credential-healthy operational states.

Enable `quota-alerts: true` to check **weekly** usage directly or through Quota Cache. The default thresholds warn at 95% used and report exhaustion at 100%. See [Weekly quota alerts](#weekly-quota-alerts).

## What it does

- Dynamically discovers Claude, Codex, and Grok (CPA provider `xai`) OAuth credentials through `host.auth.list`.
- Reads current runtime health through `host.auth.get_runtime`.
- Classifies accounts as `healthy`, `quota_limited`, `suspect`, `credential_down`, `reauth_required`, `disabled`, or `removed`.
- Immediately alerts on exact definitive refresh-path `unauthorized`/`invalid_grant` runtime states.
- Confirms request-level 401 evidence for 1 minute by default, giving CPA time to refresh successfully before declaring `reauth_required`.
- Confirms transient network/5xx errors for 10 minutes by default before declaring `credential_down`.
- Persists incident/delivery state to prevent restart spam.
- Sends one recovery notification after an alerted account becomes credential-healthy again.
- Supports 12-hour unresolved-incident reminders by default; `0` disables reminders.
- Coalesces simultaneous notifications in a bounded asynchronous worker.
- Decodes only `AuthIndex`, `Failed`, and `Failure.StatusCode` from failed usage records, retains that structured status evidence briefly, and schedules a delayed runtime recheck; it never materializes the failure body or sends from the request callback.
- Provides authenticated JSON status, an authenticated browser status page with **Check now** and **Test notification** buttons, and a redacted read-only browser resource that appears in the Management Center sidebar.
- Renders timestamps in a configurable `display-timezone` as `Tue Sep 1 2026 - 6:25:36 PM PDT` on the status page and in Pushover messages.
- Optionally checks weekly usage every 15 minutes and saves accepted warning and exhaustion notifications for restart deduplication.
- Never changes credential priority, routing policy, quota state, OAuth tokens, or auth files.

This repository has no code-level dependency on the separate reset-priority plugin.

## Compatibility audit

Implementation was audited against CLIProxyAPI commit [`81e1b5374f99c212f196f34956eeed964a46b8fa`](https://github.com/router-for-me/CLIProxyAPI/commit/81e1b5374f99c212f196f34956eeed964a46b8fa) on 2026-09-01.

The plugin uses:

- native ABI version `1`;
- JSON schema version `4`;
- exported entrypoint symbol `cliproxy_plugin_init`;
- host callbacks `host.auth.list`, `host.auth.get_runtime`, and `host.log`, plus `host.auth.get` and `host.http.do` for standalone weekly usage checks.
- capabilities `usage_plugin` and `management_api`;
- build mode `CGO_ENABLED=1 go build -buildmode=c-shared`.

See [docs/upstream-audit.md](docs/upstream-audit.md) for load-bearing upstream facts and current callback limitations.

## Quick Docker Compose / Coolify install

Persist the plugin directory and pass Pushover values as secret environment variables:

```yaml
services:
  cli-proxy-api:
    image: 'eceasy/cli-proxy-api:latest'
    container_name: cli-proxy-api
    restart: unless-stopped
    ports:
      - '8317:8317'
    volumes:
      - './config.yaml:/CLIProxyAPI/config.yaml'
      - 'cliproxy-auths:/root/.cli-proxy-api'
      - 'cliproxy-logs:/CLIProxyAPI/logs'
      - 'cliproxy-plugins:/CLIProxyAPI/plugins'
    environment:
      CPA_PUSHOVER_APP_TOKEN: "${CPA_PUSHOVER_APP_TOKEN}"
      CPA_PUSHOVER_USER_KEY: "${CPA_PUSHOVER_USER_KEY}"

volumes:
  cliproxy-auths:
  cliproxy-logs:
  cliproxy-plugins:
```

In Coolify, create `CPA_PUSHOVER_APP_TOKEN` and `CPA_PUSHOVER_USER_KEY` as **secret environment variables**. Do not put their values in Compose, `config.yaml`, or Git.

Merge this subtree into the existing CPA config; do not replace unrelated settings:

```yaml
plugins:
  enabled: true
  dir: "plugins"
  store-sources:
    - "https://raw.githubusercontent.com/NoorChasib/cpa-plugins/main/registry.json"
  configs:
    account-health-pushover:
      enabled: true
      priority: 20 # Plugin load/order priority only; unrelated to OAuth credential priority.
      providers: [claude, codex, xai]
      scan-interval: 1m
      startup-grace: 30s
      transient-confirm-after: 10m
      unauthorized-confirm-after: 1m
      usage-recheck-delay: 10s
      notify-recovery: true
      notify-disabled: false
      notify-removed: false
      reminder-interval: 12h
      notification-coalesce-window: 5s
      removed-state-retention: 168h
      failure-notification-priority: 1
      recovery-notification-priority: 0
      pushover-app-token-env: CPA_PUSHOVER_APP_TOKEN
      pushover-user-key-env: CPA_PUSHOVER_USER_KEY
      pushover-app-token-file: ""
      pushover-user-key-file: ""
      pushover-device: ""
      management-url: ""
      state-file: ""
      pushover-http-timeout: 10s
      max-concurrent-checks: 4
      display-timezone: UTC # e.g. America/Los_Angeles, or "local" for the host zone
      quota-alerts: false # true enables weekly usage polling and the 5%-remaining / exhausted messages
      quota-poll-interval: 15m
      quota-warning-percent: 95
      quota-exhausted-percent: 100
      quota-notification-priority: 0
      quota-http-timeout: 15s
```

`priority: 20` is CPA's plugin load/order priority. The plugin never reads it as an OAuth priority and never mutates credential priority.

Full deployment instructions: [docs/install-docker-compose.md](docs/install-docker-compose.md).

## Custom Plugin Store install

1. Add the raw registry URL above to `plugins.store-sources`.
2. Restart/reload CPA after changing configuration.
3. Open Management Center → Plugin Store and refresh.
4. Install **Account Health Pushover** (`account-health-pushover`).
5. Verify the installed library with `docker exec cli-proxy-api ls -lahR /CLIProxyAPI/plugins`. Plugin Store installs write a versioned library under the platform subdirectory, for example `/CLIProxyAPI/plugins/linux/amd64/account-health-pushover-v0.6.0.so`; CPA searches `<plugins-dir>/<goos>/<goarch>` before the plugins root.
6. Add the two Coolify secret variables and enable the plugin config.
7. Restart/reload CPA.
8. Open **Account Health Pushover** from the Management Center sidebar. When the console is served from the CPA origin with the management key remembered, the page upgrades itself to the authenticated view with **Test notification** and **Check now** buttons; otherwise use the authenticated Management API.

The official CPA registry remains enabled when custom sources are added. See [docs/custom-plugin-store.md](docs/custom-plugin-store.md) for install, update, rollback, and uninstall.

## Manual Linux install

Run `docker exec cli-proxy-api uname -m`. The published build is for Linux amd64 (`x86_64`). For another architecture, [build from source](#build-test-and-smoke-test) with the matching Go and C toolchains.

Find `account-health-pushover` in the [combined catalog](../../registry.json). Download the ZIP for the listed version and its matching `catalog-entry.json`, `verification.json` and `checksums.txt` into an empty directory. All four files must come from the same release, for example `account-health-pushover/v0.6.0`. Compare the ZIP digest with the catalog's `sha256` value. The release checksum file covers the ZIP and both JSON files.

The commands below use version 0.6.0. Adjust the filename for a different catalog version. Stop if any verification fails.

```bash
sha256sum --check --strict checksums.txt &&
unzip account-health-pushover_0.6.0_linux_amd64.zip account-health-pushover.so &&
docker cp account-health-pushover.so cli-proxy-api:/CLIProxyAPI/plugins/account-health-pushover.so &&
docker restart cli-proxy-api
docker exec cli-proxy-api ls -lahR /CLIProxyAPI/plugins
docker logs --tail=200 cli-proxy-api
```

Manual installs may use the unversioned root path shown above; Plugin Store installs land at `/CLIProxyAPI/plugins/<goos>/<goarch>/account-health-pushover-v<X.Y.Z>.so` instead. Update by verifying and copying the newer `.so` over the old path, then restart CPA. Uninstall by removing **both** layouts so a Plugin Store copy cannot remain loaded:

```bash
docker exec cli-proxy-api sh -c 'rm -f /CLIProxyAPI/plugins/account-health-pushover.so /CLIProxyAPI/plugins/*/*/account-health-pushover-v*.so'
docker restart cli-proxy-api
```

Also disable/remove `plugins.configs.account-health-pushover`. The named plugin volume intentionally preserves installed binaries until explicitly replaced or removed.

## Management routes

Authenticated by CPA's normal management-key boundary:

```text
GET  /v0/management/plugins/account-health-pushover/status
GET  /v0/management/plugins/account-health-pushover/status/html
POST /v0/management/plugins/account-health-pushover/check
POST /v0/management/plugins/account-health-pushover/test
```

Browser resource (sidebar entry):

```text
GET /v0/resource/plugins/account-health-pushover/status
```

### Sidebar and browser views

CPA's Management Center lists the resource route as **Account Health Pushover** in its sidebar and iframes it from the CPA origin. Resource routes are unauthenticated in current CPA, so the server response is always the **redacted** view: it masks account labels, auth indexes, closed reason diagnostics, notifier errors, monitoring errors, warnings, and the state path, and it never renders email addresses, raw auth JSON, OAuth tokens, Pushover values, or upstream response bodies.

A remembered management key on the same CPA origin loads the full status automatically. Without a remembered key the page makes no management request. If your proxy supplies management authentication, select **Use reverse proxy sign-in** for one same-origin request. Otherwise, sign in to the management console with **Remember password** enabled and reload. A refusal leaves the public view in place and stops the request.

The page reads the console’s `cli-proxy-auth` or legacy `managementKey` entry from same-origin localStorage. It supports `enc::v2::` from Management Center v1.27.0 and later, which uses the page’s `location.host`, and `enc::v1::`, which also depends on the browser’s user agent. A recovered key goes only to the same-origin `GET .../status/html` route in the `Authorization` header when loading this view.

The authenticated HTML view at `GET .../status/html` requires the same management authentication as the JSON route. It shows exact safe labels and auth indexes, closed reason codes, sanitized Pushover/monitoring errors, configuration warnings, the state-file path, per-provider account tables, and **Check now** / **Test notification** buttons. Timestamps are rendered in the configured `display-timezone` as `Tue Sep 1 2026 - 6:25:36 PM PDT`; hover any timestamp for the exact RFC3339 UTC instant. The JSON route always stays RFC3339 UTC.

At the audited CPA revision, management authentication is header-only (`Authorization: Bearer ...` or `X-Management-Key`); a query parameter is not a management credential, and ordinary address-bar navigation cannot add that header. Open the HTML route only through the sidebar upgrade, a browser/profile, or an authenticated reverse proxy that supplies the management header to both the page GET and its same-origin action POSTs.

The two mutating routes are CSRF-gated. Browser requests carrying `Sec-Fetch-Site` are accepted only when the value is `same-origin` or `none` **and** the request includes `X-Account-Health-Action: 1`; `same-site`, `cross-site`, and empty metadata are rejected with HTTP 403. Browsers omit fetch metadata entirely for requests to non-secure URLs (plain `http://` on a non-loopback host, which is how many private CPA deployments are reached). In that case the gate accepts a single well-formed `http://` `Origin` plus the action header, because mixed-content blocking means that is the only origin a legitimate browser page can produce against a plain-HTTP server; `https://`, `null`, multi-valued, and malformed origins without metadata are rejected. Over plain HTTP the plugin therefore cannot prove same-origin, only "came from some plain-HTTP page"; serving CPA over HTTPS (for example with `tailscale serve`) restores the strict check automatically. Non-browser clients such as `curl` send neither header and authenticate with the management key alone. A fronting proxy that injects ambient management authentication must still enforce its own CSRF/origin policy for the entire Management API and must pass `Sec-Fetch-Site` unchanged.

Example API actions:

```bash
curl -H "X-Management-Key: $CPA_MANAGEMENT_KEY" \
  http://127.0.0.1:8317/v0/management/plugins/account-health-pushover/status

curl -X POST -H "X-Management-Key: $CPA_MANAGEMENT_KEY" \
  http://127.0.0.1:8317/v0/management/plugins/account-health-pushover/check

curl -X POST -H "X-Management-Key: $CPA_MANAGEMENT_KEY" \
  http://127.0.0.1:8317/v0/management/plugins/account-health-pushover/test
```

Do not paste the management key into shell history on shared systems; use an environment variable or secure prompt.

## Configuration reference

| Field | Default | Purpose |
|---|---:|---|
| `providers` | `[claude, codex, xai]` | OAuth providers monitored dynamically. `xai` is CPA's provider ID for Grok Build OAuth accounts; they display as **Grok**. |
| `scan-interval` | `1m` | Full roster/runtime reconciliation interval. |
| `startup-grace` | `30s` | Initial grace before baseline classification; usage evidence is retained but cannot bypass this delay. |
| `transient-confirm-after` | `10m` | Confirmation time before a typed transient `suspect` becomes `credential_down`. |
| `unauthorized-confirm-after` | `1m` | Confirmation time before continuing recent request-level 401 evidence becomes `reauth_required`; exact refresh-path rejection remains immediate. Request evidence expires after 2 minutes, so longer windows confirm only while repeated 401s refresh that evidence. |
| `usage-recheck-delay` | `10s` | Delay before a usage-triggered reconciliation so CPA's synchronous OAuth refresh can finish; must not exceed `scan-interval`. |
| `notify-recovery` | `true` | Send one recovery after an alerted incident. |
| `notify-disabled` | `false` | Optional informational disabled notice. |
| `notify-removed` | `false` | Optional informational removed notice. |
| `reminder-interval` | `12h` | Unresolved reminder interval; `0` disables. |
| `notification-coalesce-window` | `5s` | Batch simultaneous same-kind transitions. |
| `removed-state-retention` | `168h` | Retain removed non-secret state before pruning. |
| `failure-notification-priority` | `1` | Pushover failure priority, `-2` through `1`. |
| `recovery-notification-priority` | `0` | Pushover recovery priority, `-2` through `1`. |
| `pushover-app-token-env` | `CPA_PUSHOVER_APP_TOKEN` | App-token environment variable name. |
| `pushover-user-key-env` | `CPA_PUSHOVER_USER_KEY` | User/group-key environment variable name. |
| `pushover-app-token-file` | empty | Optional Docker/Kubernetes secret file. |
| `pushover-user-key-file` | empty | Optional Docker/Kubernetes secret file. |
| `pushover-device` | empty | Optional Pushover device; blank means all active devices. |
| `management-url` | empty | Optional safe HTTP(S) management link in incident messages. |
| `state-file` | auto | Override persistence path. Keep it outside the CPA auth directory, or at least not `*.json`, because current CPA lists every `*.json` beneath the auth directory as an auth file. |
| `pushover-http-timeout` | `10s` | Timeout per Pushover HTTP attempt. |
| `max-concurrent-checks` | `4` | Bounded concurrent `host.auth.get_runtime` calls. |
| `display-timezone` | `UTC` | IANA zone (for example `America/Los_Angeles`) or `local` used to render timestamps on the HTML status view and in Pushover message bodies as `Tue Sep 1 2026 - 6:25:36 PM PDT`. Unknown names fall back to UTC with a status warning. The JSON status route always stays RFC3339 UTC. |
| `quota-alerts` | `false` | Poll each account's regular weekly usage window and send the threshold messages described in [Weekly quota alerts](#weekly-quota-alerts). |
| `use-quota-cache` | unset | Set to `true` for cache-only reads or `false` to force standalone polling even with a path. |
| `quota-cache-path` | empty | A path on its own enables cache-only reads. The default with the toggle enabled is `plugins/data/quota-cache/snapshot.json`. |
| `quota-poll-interval` | `15m` | How often to check the configured source. Minimum `1m`. |
| `quota-warning-percent` | `95` | Warning threshold in percent used. Must be positive and below `quota-exhausted-percent`. |
| `quota-exhausted-percent` | `100` | Exhaustion threshold in percent used, at most 100. |
| `quota-notification-priority` | `0` | Pushover priority for quota messages, `-2` through `1`. |
| `quota-http-timeout` | `15s` | Timeout per provider usage request, at most `1m`. |

## Weekly quota alerts

With `quota-alerts: true`, each poll checks the regular weekly allowance of monitored OAuth accounts. **Check now** requests an asynchronous poll after a successful health check.

**Cache-only mode** reads a single Quota Cache snapshot per poll. Set `use-quota-cache: true` or supply `quota-cache-path` alone. An observation must match the provider and auth index, be at most 30 minutes old, have no reported error, and still be before its reset if known. Missing, stale, or failed entries wait for a fresh snapshot. This mode makes no credential or provider requests, including on cache failure.

The snapshot identifies an account by provider and auth index. When Account Health sees an index change hands or an account move, it waits for a reading observed after that change. An older snapshot cannot replace a newer accepted reading.

A move leaves no saved row at the old index. After restoring a nonempty roster, Account Health requires a reading newer than the saved state for any index missing from that roster or already waiting for a refresh. This can delay a new account's first alert by one cache refresh. Unchanged accounts and first runs with no saved accounts can use existing fresh readings.

**Standalone mode** is the default with neither cache setting, or when `use-quota-cache: false` is explicit. It uses `host.auth.get` and `host.http.do` to read the following endpoints.

| Provider | Endpoint | Fields read |
|---|---|---|
| Claude | `GET https://api.anthropic.com/api/oauth/usage` | `seven_day.utilization` and `resets_at`. If utilization is unavailable, use `percent` (or `utilization`) and `resets_at` from the `weekly_all` item in `limits`. |
| Codex | `GET https://chatgpt.com/backend-api/wham/usage` | the window whose `limit_window_seconds` is exactly `604800`: `used_percent`, `reset_at` / `reset_after_seconds` |
| Grok | `GET https://cli-chat-proxy.grok.com/v1/billing?format=credits` | `config.creditUsagePercent` (the shared weekly pool), `config.currentPeriod.end` |

Five-hour windows, Claude model-scoped weekly windows, Codex additional/code-review limits, and credits are ignored.

For each account, usage at or above `quota-warning-percent` triggers a warning. At or above `quota-exhausted-percent` the plugin sends the exhaustion message directly, even if it never observed the warning range. Both messages include usage and the reset time in `display-timezone` when known. Warnings also include the remaining percentage.

The plugin records accepted messages to suppress repeats across polls and restarts. Both alerts rearm when the reset instant changes or usage falls from at least the warning threshold to below it. Even with an unchanged or missing reset, a sequence of 95.1%, 94.9%, then 95.1% can therefore send two warnings at the default threshold. In-memory operation cannot guarantee restart deduplication. Quota checks leave credential health, incident generations, reminders, and recoveries unchanged.

A crossing is visible on the next successful poll of fresh data. The cache writer's refresh interval can add delay. The standalone endpoints are undocumented and may change. The plugin discards raw credentials and provider responses after processing and sanitizes host errors before displaying them.

Environment values take precedence over secret files. Direct Pushover values are intentionally not supported as plugin config fields.

## Persistence

Default path after roster discovery:

```text
<CPA auth dir>/.plugin-state/account-health-pushover/state.ahp
```

The file is JSON, but the name deliberately does not end in `.json`: current CPA (`sdk/auth/filestore.go`) walks the auth directory recursively and loads every `*.json` as a credential, so a `state.json` there shows up in Auth Files as an "Other" entry. Auth-directory detection uses only real credential paths; entries under a `.plugin-state` directory are ignored so the plugin can never derive its state location from its own file.

Without an explicit override, state loading waits until CPA exposes at least one real auth-file path so a transient empty startup roster cannot permanently select the wrong directory. Set `state-file` explicitly when a custom auth directory can remain empty. If `state-file` points at a `*.json` beneath the auth directory, the status page shows a warning. When `notify-removed` is enabled, a retention value shorter than the bounded Pushover delivery window receives a temporary delivery grace so the removal notification is not pruned before dispatch.

On upgrade from 0.3.0 or earlier, the plugin looks for legacy files only at the default location discovered from the auth roster. If `state.ahp` is absent, it checks every nested `.plugin-state/account-health-pushover/state.json` copy, adopts the newest by modification time, then removes the verified copies and their empty directories. A custom path elsewhere never imports neighboring files. The one-time adoption publishes the new file using a hard link so a concurrently created destination wins. On a filesystem without hard-link support, the plugin leaves the old copies intact and reports the load error. It removes a legacy copy only after syncing the destination directory and rechecking the source file’s identity, timestamps and contents. If any legacy copy cannot be inspected or decoded, the plugin leaves the files in place and continues in memory until restart or reconfiguration.

Regular saves are atomic (`temporary file + fsync + rename`), state files use mode `0600`, and state directories use private permissions. Only account identifiers, normalized states, incident generations, timestamps, reason codes, and sanitized delivery errors are stored. A corrupt or unwritable file does not crash CPA; monitoring continues in memory and the status page reports degraded restart deduplication.

## Pushover behavior

Verified against the official Pushover API documentation on 2026-09-01:

- `POST https://api.pushover.net/1/messages.json`;
- acceptance requires HTTP 200 and JSON `status: 1`;
- message/title limits are 1024/250 UTF-8 characters;
- network, HTTP 408, and HTTP 5xx failures use at most three attempts with 5s/10s retry delays;
- HTTP 4xx, JSON `status != 1`, and HTTP 429 are not blindly retried;
- priority `1` is high priority; emergency priority `2` is intentionally rejected by v0.1 config validation.

See [docs/pushover-setup.md](docs/pushover-setup.md).

## Build, test, and smoke test

Go 1.26+ and a working C compiler are required.

```bash
make fmt-check
make vet
make test-race
make build
make c-shared
make package-current
make checksums
make verify-release
```

`make package-current` uses the module's version and creates a local ZIP with one library and a separate checksum sidecar. `make verify-release` checks those local archives in partial mode. This is the target used by active CI and the root release checks. `make verify-release-full` tests the historical five-platform contract. The published archive has its own layout and checksum manifest described below.

Run the disposable Docker integration test:

```bash
make smoke
```

It runs the digest-pinned CPA v8.0.4 image twice, once with a legacy-layout config and once with a v8-layout config. `CPA_SMOKE_IMAGE` overrides the image; `CPA_SMOKE_LAYOUT=legacy|v8` selects one layout when running `scripts/smoke-test.sh` directly.

Without a working Docker daemon the smoke test prints `SKIP: Docker unavailable` and exits 0. CI sets `CPA_SMOKE_REQUIRE_DOCKER=1`, which turns that skip into a hard failure so the integration test can never be silently skipped in CI.

The smoke build enables a compile-time-only local/mock endpoint seam. Release builds ignore `CPA_PUSHOVER_TEST_ENDPOINT` and always use Pushover's fixed HTTPS endpoint.

## Release assets

The [active release workflow](../../.github/workflows/release-plugin.yml) uses tags such as `account-health-pushover/v0.6.0`. It packages the verified Linux amd64 library as `account-health-pushover_<version>_linux_amd64.zip` with `account-health-pushover.so` and `LICENSE` at the root. The other assets are `catalog-entry.json`, `verification.json` and `checksums.txt`. See the [release guide](docs/release.md).

## Historical release assets

The former standalone `v0.4.0` release used a five-platform bundle with the following files.

```text
account-health-pushover_0.4.0_linux_amd64.zip
account-health-pushover_0.4.0_linux_arm64.zip
account-health-pushover_0.4.0_darwin_amd64.zip
account-health-pushover_0.4.0_darwin_arm64.zip
account-health-pushover_0.4.0_windows_amd64.zip
checksums.txt
```

Each historical ZIP contained just the root library with extension `.so`, `.dylib` or `.dll`. The historical checksum manifest listed the platform archives.

## Real deployment acceptance checklist

```text
[ ] /CLIProxyAPI/plugins is persisted
[ ] plugin loads after container restart
[ ] Coolify secrets are present but not printed
[ ] Claude accounts discovered dynamically
[ ] Codex accounts discovered dynamically
[ ] Grok (xai) accounts discovered dynamically
[ ] quota-limited accounts do not send health alerts
[ ] with quota-alerts enabled, each account row shows weekly usage and a reset time
[ ] an accepted warning stays suppressed until usage falls below the warning threshold or the reset changes
[ ] reauth-required account sends exactly one alert
[ ] unchanged incident does not spam
[ ] successful reauth sends exactly one recovery alert
[ ] Test notification succeeds
[ ] Check now succeeds
[ ] sidebar entry upgrades to the authenticated view from the console origin
[ ] status page contains no OAuth/Pushover secrets
[ ] plugin remains installed after Coolify redeploy/container recreation
```

## Security notes

- Standalone quota polling temporarily decodes full auth JSON from `host.auth.get`. The request uses the OAuth access token and, where needed, the Codex account ID (including the ID token claim fallback) or Grok subject. Discovery and cache-only reads never request the raw credential.
- Provider usage responses are parsed for the weekly percentage and reset instant only; bodies and provider error text never reach logs, state, status, or notifications.
- The potentially secret `HostAuthFileEntry.Account` field is deliberately ignored.
- Usage failure bodies are never persisted, logged, rendered, or copied into notifications.
- Pushover response bodies and network error details are never exposed in status.
- TLS verification is enabled in production, redirects are not followed, and no production endpoint override exists.
- Account labels are control-character sanitized and bounded before display or notification formatting.
- The redacted resource page never solicits, embeds, or forwards a management key; its upgrade script only reads a key the same-origin management console already stored and only sends it to same-origin CPA management routes.

Troubleshooting and operator response: [docs/troubleshooting.md](docs/troubleshooting.md).

## License

MIT. See [LICENSE](LICENSE).
