# Install auto-baseline from the Plugin Store

For a first install, [merge the quick-start settings](../README.md#install) into your existing `plugins` mapping **before selecting Install**. Set `plugins.configs.auto-baseline.dry-run: true` and let CPA reload the file. The Store can activate a new install immediately and the default permits live writes.

Add the following source only if it is missing from your Plugin Store.

```text
https://raw.githubusercontent.com/NoorChasib/cpa-plugins/main/registry.json
```

If you already use the identical `preview/registry.json` alias, keep that URL to preserve the installed source identity. Retain your settings on updates.

Select **auto-baseline** and install it. Follow any restart prompt and verify that a first install shows **dry-run** on the status page before sending client requests.

The catalog contains the version and verified download for each plugin independently. When a release is published, its catalog entry advances and CPA can offer that plugin's update. Generated `store.install.artifacts` in CPA config records the installed package; CPA replaces it on update. Do not edit the URL or checksum by hand.

The plugin-local `registry.json` is a format-validation fixture. The combined root catalog is the supported source. See [releases](../../../docs/releases.md) and [settings/data preservation](../../../docs/migration.md).
