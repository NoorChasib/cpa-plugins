# Token Usage 0.2.0

Storage and reliability fixes from the codebase audit. The plugin ID, routes, configuration, database paths and collection behavior are unchanged.

## Changes

- **The database is protected before it is changed.** Token Usage checks that a database belongs to it, reads recovery journals read-only, and rejects invalid retention metadata before SQLite can modify the files. A readable but empty first start that was interrupted resumes. A store that SQLite would have to write before identifying it is left intact for recovery.
- **Writer settings hold on every connection.** Memory and checkpoint settings are restored whenever SQLite replaces its writer connection, and incremental vacuum work finishes in bounded passes.
- **Clock changes keep the current run.** History pruning reserves the current collection run when the wall clock moves.
- **Labels and retention disclosures.** Usage labels up to 512 bytes are kept. Custom retention notices stay visible when the dashboard filters change.

Query budgets are unchanged: 13 statements for a new batch, 3 for a replay and 2 per query.

Install or update Token Usage from the [combined catalog](../../../README.md#get-started). This release targets Linux amd64.
