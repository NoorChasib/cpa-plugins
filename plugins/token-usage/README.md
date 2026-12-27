# Token Usage

Keep CPA-reported token usage in SQLite and view statistics from the CPA sidebar. These are observed usage records, not guaranteed lossless accounting or billing totals.

## Install

1. Ensure CPA supports this plugin's native ABI/platform and persist its plugin directory. In the standard Docker image, mount your existing plugins volume at `/CLIProxyAPI/plugins`.
2. Add the store source below to the existing `plugins.store-sources` list, then install the plugin from CPA's Plugin Store.
3. Merge the configuration below into your existing configuration, enable the plugin, and follow CPA's restart prompt. Do not create a second `plugins:` mapping.

The combined catalog lists all plugins in this repository. If this plugin is already installed from an old source, follow the [migration guide](../../docs/migration.md) before switching. CPA v7.2.155 will otherwise reject the source change.

```yaml
plugins:
  enabled: true
  store-sources:
    - "https://raw.githubusercontent.com/NoorChasib/cpa-plugins/main/registry.json"
  configs:
    token-usage:
      enabled: true
```

## First use and data

Token Usage targets **Linux amd64**, ABI 1 and RPC schema 6. To read a remembered session saved by Management Center v1.27.0 or later, use **Token Usage 0.1.4 or later**. See the [compatibility reference](REFERENCE.md#compatibility-and-verification) for the tested CPA and console versions.

Sign into CPA with **Remember password** enabled, then click **Token Usage** in the sidebar. The page uses the compatible remembered session on the same origin. It shows the last 24 hours by default; choose another interval or provider/model filter as needed.

In the standard image, the default database is `/CLIProxyAPI/plugins/data/token-usage/usage.sqlite`, inside your existing plugin volume. Preserve any explicit `database-path`; removing it does not move existing history. Back up the entire database directory while CPA is stopped, including any SQLite companions. See [operations](docs/operations.md) for storage requirements and recovery.

Token Usage collects CPA usage events and does not poll provider quota endpoints.

## More detail

- [Complete behavior and compatibility reference](REFERENCE.md)
- [Migration without losing settings or data](../../docs/migration.md)

Quota Cache is not required or used by this plugin.
