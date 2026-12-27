# Release account-health-pushover

Releases are published independently from `NoorChasib/cpa-plugins`. The active workflow is the root `.github/workflows/release-plugin.yml`. See the [shared release guide](../../../docs/releases.md) for version selection, checks, publication, catalog updates, and recovery.

From the repository root, after committing the version bump and required changes to `main`:

```sh
git push origin main
git tag account-health-pushover/v0.6.0
git push origin account-health-pushover/v0.6.0
```

Use a fresh version for each release. The shared CPA v8.0.4 smoke tests this candidate with supported published peers. It excludes Chat Archive, which requires RPC schema 7 and runs its own coexistence check on v8.0.60 when it releases. The workflow publishes this candidate’s Linux amd64 ZIP, checksums and release metadata, then updates only its entry in both combined catalogs. A normal branch push runs CI without publishing.

CPA discovers available updates from the catalog. It does not select the repository-wide latest GitHub release, which could belong to a different plugin. Operators install the offered update through CPA and follow any restart prompt. Settings and persistent data paths remain unchanged.

## Local checks

Run the Makefile checks from `plugins/account-health-pushover`. The authoritative full release checks live in root `scripts/verify-plugin-release.sh`, followed by `scripts/quota-cache-smoke.py --candidate account-health-pushover`. The root workflow executes both before packaging the exact tested bytes.

Plugin-local workflow and registry files are nonexecuting contract fixtures for existing format/platform validation. They are not store sources or publication workflows. Keep their checks meaningful when changing packaging; install from the root catalog.
