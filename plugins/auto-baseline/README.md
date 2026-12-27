# Auto Baseline

Keep CPA’s Claude Code and Codex CLI fingerprint baselines current by learning genuine client headers and updating selected keys in CPA’s configuration.

## Install

The 0.1.7 Store package targets Linux amd64 and requires CPA’s native plugin ABI v1. Persist CPA’s plugin directory, mounted at `/CLIProxyAPI/plugins` in the standard Docker image.

**Before the first install**, merge the following settings into the existing `plugins` mapping in `config.yaml` and let CPA reload it. Append the catalog URL to any existing sources. The Store can enable the plugin immediately, and omitting `dry-run: true` allows live writes as soon as a candidate reaches quorum.

```yaml
plugins:
  enabled: true
  store-sources:
    - "https://raw.githubusercontent.com/NoorChasib/cpa-plugins/main/registry.json"
  configs:
    auto-baseline:
      enabled: true
      dry-run: true
```

Now install **Auto Baseline** from CPA’s Plugin Store and follow any restart prompt. On updates, retain the existing settings, including the current `dry-run` value. If you are switching from an older source, follow the [migration guide](../../docs/migration.md) first.

## First use and data

Confirm that the status page shows **dry-run**. CPA needs write access to its existing `config.yaml` for promotion. Send normal requests from your Claude Code/Codex clients, then inspect Auto Baseline's status page. Once it reports the expected candidate, set `dry-run: false` to allow promotion.

The plugin reads and writes both CPA config layouts, and status shows which keys it uses. **Upgrading from 0.1.4 on CPA v8:** switch to dry-run with the plugin's own switch *before* updating; see [the upgrade steps](docs/install-docker-compose.md#upgrading-from-014-to-015-cpa-v8).

For learned **Codex** baselines to affect outgoing requests, the existing implementation requires `disable-codex-cloaking: true` (`upstream.codex.disable-codex-cloaking` on CPA v8.0.11+, `oauth.providers.codex.disable-codex-cloaking` before that, legacy name `codex.disable-codex-cloaking`). Review that deliberate setting before enabling it; see the [architecture reference](docs/architecture.md).

The default state directory is `plugins/auto-baseline` relative to CPA's working directory. Preserve it, any custom `state-dir`/`backup-dir`/`config-path`, and the promoted header defaults in `config.yaml`.

## More detail

- [Complete behavior and compatibility reference](REFERENCE.md)
- [Migration without losing settings or data](../../docs/migration.md)
- [All configuration options](config.example.yaml)

Quota Cache is not required or used by this plugin.
