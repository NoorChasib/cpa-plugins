# CPA Plugins

Native plugins for CLIProxyAPI (CPA), developed together and installed separately.

| Plugin | What you get |
| --- | --- |
| [Account Health Pushover](plugins/account-health-pushover/README.md) | Notifications when credentials need attention; optional weekly quota alerts |
| [Auto Baseline](plugins/auto-baseline/README.md) | Automatically updated Claude Code and Codex CLI fingerprint baselines |
| [Chat Archive](plugins/chat-archive/README.md) | Every chat exchange CPA serves, masked and uploaded to your private chat archive server, with a health page in the sidebar (needs CPA v8.0.60 or newer) |
| [Model Picker](plugins/codex-catalog-filter/README.md) (ID `codex-catalog-filter`) | One page to switch each model on or off per client: Codex and Antigravity get their own catalog URLs, and Claude Code's model list is filtered in place |
| [Reset Priority](plugins/reset-priority/README.md) | Account priority ordered by the next weekly quota reset |
| [Quota Cache](plugins/quota-cache/README.md) | One scheduled quota poller with cached observations for other plugins (opt-in preview) |
| [Quota Glance](plugins/quota-glance/README.md) | One page showing remaining capacity across every credential and window, which credential is taking the requests, banked Codex and Claude resets you can spend from the sidebar, a browser or the menu bar, and optionally your OpenRouter balance, Claude and OpenAI API credit spend, and Google Cloud credit spend |
| [Token Usage](plugins/token-usage/README.md) | Persistent token statistics in a CPA sidebar page |

For macOS, [Quota Glance Menu Bar](plugins/quota-glance-menubar/README.md) embeds
your hosted dashboard in a compact menu bar popover. It installs on your Mac
separately from the CPA plugins.

## Get started

Open the README for the plugin you want. Each has a short installation/configuration guide. Install only the plugins you need.

For updates and reinstalls, see [settings and data preservation](docs/migration.md).

Add this one source in CPA's Plugin Store:

```text
https://raw.githubusercontent.com/NoorChasib/cpa-plugins/main/registry.json
```

All catalog entries, download assets, and current native repository links use **NoorChasib/cpa-plugins**. Current packages target Linux amd64/glibc and include the optional [quota-cache preview](docs/quota-cache-preview.md). `preview/registry.json` is a compatibility alias with the same entries; if you already added that URL, keep it to avoid changing CPA's installed source identity.

**For Quota Glance, enable Quota Cache first and let it poll once.** An enabled Quota Glance needs a readable snapshot at its `cache-path` to register. It makes no scheduled provider requests of its own. It contacts Codex or Claude only to spend a banked reset you confirm, and reads routing activity from CPA's in-process request counter.

Account Health and Reset Priority poll independently by default. Set `use-quota-cache: true` to share observations. A nonempty `quota-cache-path` also opts in if the switch is omitted. Both consumers wait for fresh data in cache mode. Set `use-quota-cache: false` to restore standalone polling even with a path configured.

Reset Priority's optional API credit routing (`route-api-credits: true`) reads Quota Cache 0.2.0 or newer independently of that switch. Missing or stale credit data leaves routing to CPA. Auto Baseline, Chat Archive and Token Usage do not consume provider quotas.

Publish updates independently with a tag such as `quota-cache/v0.1.1`. The root workflow verifies that plugin, publishes its Linux amd64 package, and updates only its catalog entry in both source aliases. CPA then offers that plugin's update; installation/restarts remain under your control. See [release commands and recovery](docs/releases.md).

## Development

Each directory retains its own Go module, tests, and Makefile:

```sh
cd plugins/account-health-pushover
make ci
```

See each plugin's reference documentation for its exact build and verification commands. Detailed existing documentation is retained in `REFERENCE.md` and `docs/`. Root GitHub workflows run each plugin's existing CI checks from its new directory.


## Compatibility

Account Health and Auto Baseline currently declare ABI 1 / RPC schema 4. Reset Priority 0.2.0 declares ABI 1 / RPC schema 6. Quota Cache 0.2.0 declares ABI 1, needs RPC schema 4 or newer, and registers the schema CPA offers, up to 6; so does Quota Glance from 0.8.1. Token Usage declares ABI 1 / RPC schema 6 and documents Linux amd64 runtime validation. Model Picker (`codex-catalog-filter`) declares ABI 1 / RPC schema 6; 0.2.0 is verified at runtime in CPA v8.0.73, and its release smoke runs in the pinned v8.0.4 image. Chat Archive declares ABI 1 / RPC schema 7, needs CPA v8.0.60 or newer, and is verified in CPA v8.0.73 built from source and in the official v8.0.60 image beside every published plugin. See each plugin's reference for exact CPA versions, platform requirements, evidence, and limitations. Consult each plugin’s verification record for tested behavior.

## Shared quota polling

[Quota Cache](plugins/quota-cache/README.md) and cache-only consumer support are available in an [installable preview](docs/quota-cache-preview.md). See the quota-cache README for configuration and the verification record for tested scope.

CPA v7.2.155 has no native quota-provider capability. Its stock dashboard can still issue independent quota requests; installing this cache does not redirect those requests. Auto Baseline and Token Usage do not poll provider quota endpoints.
