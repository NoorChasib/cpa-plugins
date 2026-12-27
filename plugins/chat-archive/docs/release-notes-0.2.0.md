# Chat Archive 0.2.0

Integrity, importer and storage fixes from the codebase audit, plus faster full-history writes. The plugin ID, routes, settings, outbox schema and wire format are unchanged.

## Changes

- **Rejected content stays accounted for.** A piece the archive rejects creates a durable dead letter and a tombstone in the same transaction. Later upload or commit failures retry only the surviving envelopes, and an importer mask violation keeps its original reason when a tombstone-only commit fails.
- **Requeue tells a read error from a missing file.** Temporary stat, open and read failures, truncated input and empty compressed files no longer count as disappearance. Requeue jobs stay with their original outbox and admission range.
- **Restores and imports start from current state.** A restore refreshes the coverage and piece caches. Incomplete timestamp cursors resume. Idle importer heartbeats keep the reported high-water mark, journal keys stay within the wire limit, and literal mask placeholders are not sampled as new matches.
- **Capture keeps roles and accounting consistent.** A delta keeps the role of changed text, capture keeps the right mask revision across splits, rejected reservations are released, and the prefix ID budget is enforced.
- **Blob files follow their database rows.** Collection and publication preserve blob ownership and roll back together. Empty content is stored inline, and in-flight media counts against the bounded queue through retries and shutdown.
- **The outbox is checked before it is changed.** Chat Archive checks ownership before switching journal mode and leaves a foreign or unidentifiable database untouched. After a crash, keep the database and all its companion files together.
- **Full-history bursts write faster.** Two consecutive batches that each reuse at least 1,024 stored pieces can use a 128 MiB checkpoint window on stores with a 4 GiB cap and over 512 MiB of headroom, and skip lookups for pieces confirmed in the previous batch. Ordinary writes keep the normal checkpoint schedule. See [SQLite checkpoints](../REFERENCE.md#sqlite-checkpoints).

On the fixed 2,000-envelope test, full-history writes went from 467 to 707–724 envelopes per second with unchanged storage per envelope. Measurements are synthetic.

Install or update Chat Archive from the [combined catalog](../../../README.md#get-started). This release targets Linux amd64.
