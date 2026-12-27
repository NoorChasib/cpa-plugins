# Preserve settings and data during updates

All plugins are developed, packaged, and published from [NoorChasib/cpa-plugins](https://github.com/NoorChasib/cpa-plugins). Install and update each plugin independently through CPA's Plugin Store.

## Store source

```text
https://raw.githubusercontent.com/NoorChasib/cpa-plugins/main/registry.json
```

`preview/registry.json` is an identical compatibility alias. If you installed from that URL, keep it: CPA v7.2.155 derives source identity from the exact URL, so swapping aliases is a source change.

## Before updating or changing source

Stop CPA for a consistent private backup of `config.yaml` and the [data paths below](#data-paths-to-preserve). When CPA is running again, complete the applicable steps **before** selecting **Update**, disabling a plugin or uninstalling it to change source. Keep the prepared settings for any reinstall.

- **Auto Baseline 0.1.4 on CPA v8** needs [dry-run before any panel save](../plugins/auto-baseline/docs/install-docker-compose.md#upgrading-from-014-to-015-cpa-v8). Use its **Switch to dry-run** control or edit `config.yaml` by hand. Wait for `dry_run: true` and `dry_run_awaiting_reload: false`. A panel save can change the file layout while 0.1.4 still writes the old keys. Check the new version's write targets before resuming writes.
- **Account Health Pushover 0.6.0** [rejects `antigravity`](../plugins/account-health-pushover/README.md#optional-shared-quota-cache). Remove it from an explicit `providers` list carried over from 0.5.0. If it was the only entry, choose which supported providers to monitor. If the list was omitted, leave it omitted.
- **Reset Priority with API credit routing** needs to [withdraw its scheduler](../plugins/reset-priority/REFERENCE.md#updating-or-removing-reset-priority). Set `route-api-credits: false` and wait for two consecutive requests to leave `router.counters.picks` unchanged. Restore routing after the replacement is registered.
- **Quota Glance 0.7** users should [record their settings and follow the update sequence](#updating-from-quota-glance-07) below.
- **Model Picker** still accepts a local `cpa-url` such as `http://:8317`. It resolves to `http://127.0.0.1:8317` without rewriting your settings. For an IPv6-only listener, [specify the address](../plugins/codex-catalog-filter/REFERENCE.md#configuration) explicitly, for example `http://[::1]:8317`.

## Update an installed plugin

1. Complete the [preparation checklist](#before-updating-or-changing-source) for your installed version and options.
2. Refresh the Plugin Store and update the selected plugin. CPA saves the new version and artifact metadata while preserving its configured options.
3. Follow any restart prompt, then confirm the plugin is registered and its sidebar shows the expected settings and data.

If Account Health or Reset Priority opens in its public view, sign in to the same-origin management console with **Remember password** enabled and reload. If your reverse proxy supplies management authentication, select **Use reverse proxy sign-in**. With no remembered key these pages wait for that action before requesting full status.

Do not uninstall merely to update. In CPA v7.2.155, uninstalling removes the plugin's configuration subtree. A reinstall needs those options restored. A source conflict also requires CPA's supported uninstall/reinstall procedure; save the plugin settings first and restore options without the generated `store` block before installing from the source above.

### Updating from Quota Glance 0.7

**Before you start**, write down from Quota Glance 0.7.2 each organization's monthly credit and refill date, plus its Console reading if you use them, and each Claude account's renewal date. Quota Cache 0.2.0 doesn't read them, and Quota Glance 0.7.2's **Monthly API Credit** card is gone until the organizations are added again.

1. Update Quota Cache first.
2. Open Quota Cache's page. Under **Organizations**, add each Claude Console organization: a label and its Organization ID (Console → Settings → Organization). Use the same Organization IDs as before, so counting carries on.
3. Under **Claude API credits**, enter each organization's monthly credit and refill date, plus a Console reading if you use them. Enter each Claude account's renewal date where you had set one.
4. Then update Quota Glance, then Reset Priority.

Until Quota Glance is updated, save nothing in its editor: Quota Cache doesn't read those saves, and while only some organizations are added, Quota Glance 0.7.2 offers **Remove** for the others' saved values.

**Counting across the update.** Claude API spend is not counted from the update until the first organization is added. From then on the meter keeps the traffic of every organization Quota Cache 0.1.14 counted, so organizations added later lose nothing more. Add the organizations right after updating. If the gap matters, take a Console reading for each organization once it is added and enter it: the reading covers the gap.

`claude-api-credits` can stay in `config.yaml`: Quota Cache 0.2.0 ignores it and an older Quota Cache reads it, which keeps a rollback simple. Quota Glance's `settings.json` stays where it is, untouched and unread, and rolling Quota Glance back to 0.7.2 shows its old values again. To carry the values entered on Quota Cache's page back instead, first keep a copy of Quota Glance's `settings.json`. Then, while CPA is stopped, for example for the downgrade, copy `snapshot.settings.json` over Quota Glance's `settings.json`: the formats are identical. The copy is a one-off: a value changed afterwards on either side stays where it was changed. See [rollback](../plugins/quota-cache/docs/credit-settings.md#rollback).

## Data paths to preserve

| Plugin | Preserve |
| --- | --- |
| Account Health Pushover | `state-file`; default `<auth-dir>/.plugin-state/account-health-pushover/state.ahp` |
| Auto Baseline | `state-dir`, `backup-dir`, `config-path`, and learned header defaults in CPA config |
| Chat Archive | The whole configured `data-dir` (default `<CPA cwd>/plugins/data/chat-archive`), including `outbox.sqlite`, any SQLite companions such as `-wal` and `-shm`, and `blobs/`. These preserve the outbox identity and uploads awaiting acknowledgment. |
| Model Picker | The whole configured `data-dir` (default `<CPA cwd>/plugins/data/codex-catalog-filter`), including the saved lists in `catalog.json` and `clients.json` used at startup and for fallback. |
| Reset Priority | Auth files containing priority/quarantine values and all policy settings |
| Quota Cache | `cache-path`; default `<CPA cwd>/plugins/data/quota-cache/snapshot.json` and its whole directory, which also holds the API meter and operator data (below) |
| Quota Glance | `data-dir`; default `<CPA cwd>/plugins/data/quota-glance` and its whole directory: `history.json`, the generated web token in `web-token`, and `settings.json` from Quota Glance 0.7 (below) |
| Token Usage | `database-path`; default `<CPA cwd>/plugins/data/token-usage/usage.sqlite` and its whole directory |

Optional Claude warm-up also keeps `snapshot.warmup.json`, its attempt journal, beside the snapshot. Preserve it across restarts, moves and restores: losing it can repeat an unresolved warm-up. The warm-up settings remain in CPA's plugin configuration. From 0.4.0, CPA sends warm-ups through the accounts it already holds, and the Claude Code profile directories 0.3.0 used (by default `claude-profiles` beside the snapshot) are no longer read. Keep them private, and keep them only while a rollback to 0.3.0 is possible; they contain sign-ins. See [warm-up requirements](../plugins/quota-cache/docs/claude-warmup.md).

Quota Cache's directory is not only cache. Beside the snapshot of observations, request history, and provider cooldowns, it keeps `snapshot.meter.json`, the Claude API usage counted for the credit estimates. From 0.2.0 it also keeps the only copy of what you enter on Quota Cache's page: the organizations in `snapshot.organizations.json`, and monthly credits, refill dates, Console readings, and Claude renewal dates in `snapshot.settings.json`. Quota Cache writes `snapshot.credits.json` again from them within a minute. From 0.6.0 it also keeps the OpenAI API credit's files: the meter in `snapshot.openai-meter.json`, the OpenAI organizations in `snapshot.openai-organizations.json`, their monthly credits, refill dates and API Platform readings in `snapshot.openai-settings.json`, and the published state in `snapshot.openai-credits.json`. A rollback to 0.5.0 leaves them in place and unread. From 0.10.0 it also keeps the Google Cloud credit's files: the meter in `snapshot.google-meter.json`, the Cloud Billing accounts and the credentials assigned to each in `snapshot.google-organizations.json`, their monthly credits, grant dates and AI Studio readings in `snapshot.google-settings.json`, and the published state in `snapshot.google-credits.json`. A rollback to 0.9.0 leaves them in place and unread. The names follow `cache-path`: for `/data/qc.json` they are `qc.meter.json` and so on. Move and restore them with the snapshot. Only a save on the page writes any of the organizations files; nothing fills them from `claude-api-credits` in the configuration. So a location without these files looks like a first start: Quota Cache starts with no organizations and no saved values, and everything entered on the page must be entered again. See [operator data beside the snapshot](../plugins/quota-cache/docs/cache-format.md#operator-data-beside-the-snapshot). Quota Glance 0.8.0 may also leave `snapshot.refresh.json` there: a short-lived request, written after a banked reset is spent, for Quota Cache to poll that account next and every other account after it. It holds nothing to keep, so leave it behind or delete it ([refresh after a banked reset](../plugins/quota-cache/docs/cache-format.md#refresh-after-a-banked-reset)).

Quota Glance's `settings.json` holds the monthly credits, refill dates, Console readings, and Claude renewal dates saved in Quota Glance 0.7 and older. Neither Quota Glance 0.8.0 nor Quota Cache reads or writes it. Keep it with the rest of the directory all the same: until those values are entered on Quota Cache's page it is their only copy, and a rollback to Quota Glance 0.7.2 shows them from it again ([updating from Quota Glance 0.7](#updating-from-quota-glance-07)).

Keep these paths on persistent Coolify storage. A consistent filesystem backup requires stopping CPA; copy SQLite's whole directory, including any `-wal` and `-shm` files. Retain volume names, ownership, and permissions. Pushover environment variables or secret files must remain available after redeployment.

For cache consumers, preserve `use-quota-cache: true` and a `quota-cache-path` matching Quota Cache's `cache-path`. Missing or stale observations cause consumers to wait without direct provider requests.

Quota Cache 0.10.0 adds two optional configuration keys for [OpenAI's cost report](../plugins/quota-cache/docs/openai-credits.md#openais-cost-report-optional): `openai-admin-key`, an OpenAI Admin API key, and `openai-admin-projects`. Keep the key with the rest of `config.yaml`'s secrets; Quota Cache never writes it to its directory. Quota Cache 0.9.0 and older refuse a configuration with either key, so remove both before rolling back to 0.9.0 or older.

## Recovery

Stop CPA before restoring a coherent set of plugin libraries, configuration, and any required data backup. Restoring data discards changes made since that backup. Keep recovery libraries outside the plugin directory CPA scans so they cannot shadow the selected version.

See [release and update behavior](releases.md) and each plugin's README for installation and verification commands.
