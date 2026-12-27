# Release or update one plugin

Every plugin keeps its own version. Releases currently target **Linux amd64 only**.

This covers the CPA plugins in `registry.json`. Quota Glance Menu Bar is a macOS app outside the catalog and this workflow: its `quota-glance-menubar/v*` tags run its own workflow; see its [reference](../plugins/quota-glance-menubar/REFERENCE.md#github-releases).

## Publish a change

1. Change the plugin and bump its native version. Account Health, Chat Archive, Codex Catalog Filter, Quota Cache, Quota Glance, and Token Usage have `Version` in `internal/plugin/plugin.go` and a matching Makefile `VERSION`. Auto Baseline and Reset Priority use `PluginVersion` in `internal/plugin/runtime.go`; their Makefiles derive it automatically.
2. Update any plugin-specific version fixtures and run its existing checks. Token Usage deliberately binds the candidate version in its package helper, local registry, native/browser fixtures, browser package metadata, and historical workflow references. Its `scripts/check-candidate.py` and existing tests must all agree. Chat Archive does the same with its own `scripts/check-candidate.py`, reading the version from its plugin-local `registry.json`. Do not edit the root catalogs' `version` or `install` fields: they describe published downloads, and the release writes them. A release copies every other field of the plugin's entry, such as `description` and `tags`, from `registry.json` in the tagged commit, then replaces the plugin's whole entry on `main` with it, so change those in an ordinary commit before tagging, identically in both `registry.json` and `preview/registry.json`. A plugin with no entry yet takes them from `FIRST_RELEASE` in `scripts/plugin_release.py`.
3. Commit and push the change to `main`. If the release depends on a new peer version, check the tag target as described below. Tag the selected commit with the plugin ID and numeric version.

   ```sh
   git tag quota-cache/v0.1.1
   git push origin quota-cache/v0.1.1
   ```

Push each release tag separately; GitHub does not generate push events when more than three tags are pushed together.

When a consumer needs a new version of another plugin, publish that dependency first and wait for its catalog commit on `main`. The smoke reads the catalog **at the consumer tag**. Before tagging, check the intended consumer code and use `git show <commit>:registry.json` to verify the peer version in the same commit. Tag that commit or a verified descendant. Tagging the original source bump after publication still tests the older peer if its tree predates the catalog update.

For example, Quota Glance 0.7.0's API credit card needed Quota Cache 0.1.14. The `quota-glance/v0.7.0` tag includes the catalog change publishing `quota-cache/v0.1.14`.

Use a version higher than that plugin's catalog version. Other IDs are `account-health-pushover`, `auto-baseline`, `chat-archive`, `codex-catalog-filter`, `quota-glance`, `reset-priority`, and `token-usage`. Generic `v*`, extra tag path segments, and prerelease version strings do not trigger supported publications. Ordinary pushes to `main` run CI; they do not publish a release.

The root **Release one plugin** workflow automatically:

- Runs the selected plugin's tests, race/static checks, and existing native/package acceptance (`scripts/verify-plugin-release.sh`). Account Health, Codex Catalog Filter, Quota Glance, and Reset Priority also run their own smoke in pinned CPA v8.0.4: for Codex Catalog Filter its catalog URL, for Reset Priority its API credit router. Quota Cache also tests its page editor's rules and checks its sidebar in a browser. Token Usage retains its browser, SQLite/native, and official-image store checks. Chat Archive runs its browser check, native acceptance against [pinned CPA sources](../plugins/chat-archive/scripts/native/pins.sh), fuse check and Plugin Store check in the official v8.0.60 image. That store check loads the Chat Archive candidate beside every published peer and supplies its required `dist/chat-archive-evidence.json`.
- For every other candidate, the shared CPA v8.0.4 smoke loads published peers from [its supported set](../scripts/quota-cache-smoke.py). It excludes Chat Archive even as a peer because v8.0.4 lacks RPC schema 7. It skips peers awaiting a first release. This smoke checks coexistence, status access, persistence across restarts and optional Quota Cache operation. Both smokes verify downloaded peer libraries against the tagged catalog's checksums.
- Packages the exact tested library, license, and the Token Usage and Chat Archive third-party notices, with checksums and verification evidence.
- Uploads to a draft GitHub release, reads every asset back, verifies its bytes, and publishes the release. Published bytes are never overwritten.
- Verifies the anonymous ZIP download, then commits only that plugin's entry in both `registry.json` and `preview/registry.json`. Concurrent releases reapply against current `main` with fast-forward retries, preserving other entries.

No version is inferred from the repository-wide GitHub “latest release.” The catalog pins each plugin's own release URL and checksum.

## Verify the workflow without publishing

```sh
gh workflow run release-plugin.yml --ref main -f plugin=quota-cache
```

Manual dispatch verifies and packages the selected current source version. Its downloadable Actions artifact is a rehearsal; it does not publish a GitHub release or change either catalog. It can validate a proposed version before tagging it once the commit is on `main`.

## Install the update in CPA

Keep your existing source URL, including `preview/registry.json` if that is how you installed. Both aliases advance together. Follow the [preparation checklist](migration.md#before-updating-or-changing-source) before a panel save, update, disable or source change. Then refresh the Plugin Store and select **Update** for the plugin you want. CPA compares its installed version with that catalog entry; other plugins keep their installed versions and settings.

Publishing does **not** automatically replace a running CPA library, restart Coolify, or change your configuration. If CPA reports `plugin_update_requires_restart`, disable the affected plugin and follow CPA's restart/update instructions. Installing native updates remains an operator action.

## Failed or simultaneous releases

The publisher needs GitHub Actions `contents: write` and permission to push catalog commits to `main`. If branch rules block the push, the workflow fails visibly; it does not bypass those rules. Allow the intended bot update through your repository rules before rerunning the failed job.

Rerun the failed **publish** job to reuse the same verified Actions artifact. A partial draft upload resumes with missing files only; existing assets must match byte for byte. If assets were published but the catalog commit failed, rerunning verifies them and retries the catalog update. A catalog already containing the exact entry is a successful no-op. A newer entry or conflicting same-version entry is rejected: make a new version instead of moving a tag or replacing assets.

The old `scripts/package-quota-preview.py` remains historical tooling for the fixed suite preview. Do not use it for new releases: it rewrites both catalogs, putting five of their entries back to its fixed preview versions.
