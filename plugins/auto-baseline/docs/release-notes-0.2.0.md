# Auto Baseline 0.2.0

Reliability and safety fixes from the codebase audit. The plugin ID, routes, settings, and the state and backup paths are unchanged.

## Changes

- **Configuration edits stay safe.** Pruning keeps nested YAML anchors and unrelated settings intact, reports an unsafe toggle as a refusal, rejects oversized output and duplicate merges, and keeps a backup even when an edit changes nothing.
- **Forces and promotions report what happened.** Force ownership is rechecked while planning and again before editing the configuration. The queue reports when a lower or competing force loses, and when a higher-priority promotion is already queued. A pause cancels queued forces and keeps ordinary evidence.
- **Learned evidence survives restarts and migration.** Pending evidence merges against the destination baseline before recovery state is saved. Each snapshot records its state directory across migration, expired evidence is pruned in the same pass that counts it, and the earliest provider cooldown wins.
- **Worker faults no longer strand locks.** A failed worker releases its locks and no longer reports success. Published timestamps are normalized to UTC.
- **The status page respects sign-out.** It upgrades automatically only with a remembered session, and stays redacted after sign-out or with **Remember password** off.

Install or update Auto Baseline from the [combined catalog](../../../README.md#get-started). This release targets Linux amd64.
