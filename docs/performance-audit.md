# Plugin performance audit

The baseline is `e28e232`. The reviewed worktree is on `perf/cost-and-latency-audit`. All measurements use synthetic data or the checked-in Quota Glance fixtures. They describe local processing and simulated requests. No production traffic, provider bills or customer records were available. No dollar savings are inferred.

## SQLite work

The trace callback counts individual SQL executions on local databases, excluding transaction control, PRAGMAs and fixture setup. A combined aggregate can still scan several indexes. These counts are independent of network traffic.

| Workload | Before | After | What changed |
| --- | ---: | ---: | --- |
| Token Usage, 256 new events for one new model | 520 | 13 | Batch ID and model lookups, insert up to 32 events at a time, and group metadata writes within the transaction |
| Token Usage, replay those 256 IDs | 262 | 3 | Check existing IDs together before model admission |
| Token Usage, coverage and event scan | 3 | 2 | Read both coverage values within the same snapshot |
| Token Usage, diagnostics with an advancing floor | 3 | 2 | Save both metadata values together after validating the floor |
| Chat Archive, one envelope with 340 new pieces | 1,362 | 684 | Check piece presence in groups and keep cached single-row inserts |
| Chat Archive, another envelope reusing those 340 pieces | 1,022 | 344 | Resolve stored hashes in groups and refresh only stale pieces |
| Chat Archive, the same history after the refresh interval | 682 | 346 | Check and update timestamps in groups, with the entire transaction rolled back on failure |
| Chat Archive, read 500 pending items | 501 | 2 | Fetch tombstone reasons with the page and retrieve its envelope references together |
| Chat Archive, acknowledge 500 envelopes and advance the high-water mark | 502 | 3 | Group adjacent acknowledgments without reordering mixed outcomes |
| Chat Archive, read 340 pieces for upload | 340 | 43 | Fetch up to eight inline pieces per read and open external files on demand |
| Chat Archive, one status refresh | 4 | 1 | Get pending, retained, tombstone and dead-letter counts in one statement |
| Chat Archive, 60 idle checks after a confirmed empty snapshot | 60 | 0 | Invalidate the empty result before each commit that could introduce pending work |
| Importer, 500 file positions in one commit | 500 cursor writes | 8 cursor writes | Upsert at most 64 positions at once and publish in memory after commit |
| Importer, whole file finishing exactly on a flush boundary | 2 position saves | 1 position save | Compare every field before skipping the final save |
| Importer, one acknowledged tombstone carried through 100 saves | 100 updates | 1 update | Remember only committed acknowledgments, preserving the original receipts |

The idle count excludes the existing five-second status refresh. Future retries, a failed status read or an overlapping write prevent publishing an empty result. Upload prefetch is bounded to 2 MiB of inline data, plus the current external file. The reader is released before network I/O.

Opening an archive and computing replay gaps now take the maximum or minimum of two indexed endpoints. With 10,000 envelopes and 10,000 tombstones, each query fell from **160,016 to 42 SQLite virtual machine instructions**. A progress handler counted instructions using SQLite 3.53.4 and the outbox schema. On two empty tables the count rose from 16 to 34. Both versions returned the same null or sequence number.

## Local timings

Numbers are medians on the same Linux amd64 worker (`noor-pc`, Ryzen 9 5950X, four Go processors). The archive pending-page measurements used eight alternating trials of the original, intermediate and final queries. The last three rows used five side-by-side repetitions. Token Usage write timings used four alternating runs. The other workloads used six paired comparisons. Allocation figures count Go allocations and exclude SQLite’s native memory.

| Workload | Before | After | Additional evidence |
| --- | ---: | ---: | --- |
| Token Usage, write 256 events across 16 models | 7.58 ms | 6.92 ms | 512 KB to 318 KB allocated |
| Token Usage, one event for a known model at 100,000 keys | 5.04 ms | 2.95 ms | Skip counting unrelated model keys when the whole batch is known |
| Token Usage, totals from 10,000 events | 13.28 ms | 10.17 ms | 12 to 10 projected columns, 2.33 MB to 0.41 MB allocated |
| Token Usage, 16 models from 10,000 events | 14.54 ms | 12.39 ms | 2.44 MB to 0.99 MB allocated, skipping the unused overall aggregate |
| Chat Archive, one pending envelope with four references | 44.15 µs | 37.03 µs | Four cached statements per reader, with bindings cleared on return |
| Chat Archive, 500 pending envelopes with four references each | 6.62 ms | 2.73 ms | 23,680 to 11,665 allocations |
| Chat Archive, 500 candidates with a 1 MiB batch limit | 41.76 ms | 0.79 ms | Only 23 envelopes fit. Sorting no longer copies all candidate bodies |
| Chat Archive, first 500 of 100,000 fresh envelopes | 9.11 ms | 1.58 ms | Stream fresh rows directly from the pending index. Due retries still require sorting |
| Chat Archive, 340 new 768-byte pieces | 30.47 ms | 28.68 ms | 1.64 MB to 1.33 MB allocated |
| Chat Archive, writing a 340-piece repeated history | 8.96 ms | 8.10 ms | 736 KB to 436 KB allocated |
| Chat Archive, one 4 MiB stream event | 3.13 ms | 2.70 ms | 12.61 MB to 8.41 MB allocated by transferring the completed buffer |
| Importer, persist 500 file positions | 10.42 ms | 5.15 ms | 7,539 to 3,184 allocations. The batch holds 132 KB more temporary Go data |
| Model Picker, 15 models with 16 KiB of instructions each | 6.38 ms | 3.44 ms | Two catalog parses to one, 3.46 MB to 1.19 MB allocated |
| Model Picker, unchanged response interception | 285 ns | 27 ns | Reuse the unchanged response after the handler succeeds |
| Quota Glance, encoding a 400 KiB native response | 2.64 ms | 0.31 ms | 1.11 MB to 0.55 MB allocated. All eight Go plugins now encode the common success envelope in one pass |
| Chat Archive, retrieving 340 inline pieces | 1.68 ms | 0.70 ms | 5,780 to 3,154 allocations |
| Importer, 8,192 already-staged hashes | 72.34 ms | 0.47 ms | A per-chunk set uses about 641 KiB extra in this case |
| Account Health, 100 cache-only lookups | 27.01 ms | 0.29 ms | 100 file reads and decodes to one per poll, and zero for an empty poll |

Consecutive references use one index range. Sparse pages keep an exact ID list so gaps and tombstones never pull in excluded histories. On 500 envelopes with four references each, this final step lowered the intermediate 3.05 ms to 2.73 ms.

The high-cardinality measurement used four alternating runs of 30 single-event writes to the same known model. The table reports the median of the four per-run p50 values. At 100,000 keys, the median change in `/proc/self/io`'s `rchar` across 30 writes fell from 167.24 MB to 32.89 KB. This measures bytes returned to the process, including cached reads. At the default 10,000-key limit the same workload stayed around 2.94 ms per write. New models still require the exact count to enforce admission.

Small writes were effectively flat. One Token Usage event took 3.33 to 3.28 ms, one new archive piece 3.14 to 3.17 ms, and one importer position 3.16 to 3.17 ms. The grouped acknowledgment test separately measured 500 consecutive IDs on a 25,000-row queue, including the SQLite commit. The mean of two trial medians fell from 9.23 to 7.25 ms. A plan check covers 1, 2, 32, 500 and 512 IDs.

## Payloads, logs and idle work

| Scenario | Before | After |
| --- | ---: | ---: |
| Quota Glance standard summary, uncompressed | 50,368 B | 28,111 B |
| Quota Glance degraded summary, uncompressed | 89,366 B | 54,860 B |
| Token Usage and Chat Archive, one disk check with a database, WAL, SHM and lock file | 9 file metadata calls | 5 file metadata calls |
| Quota Cache generic warnings during one continuous hour of failures, 10-second spacing | 360 | 6 |
| Chat Archive media sender timer wakeups during an idle hour | 3,600 | 0 |
| Importer backfill ordering, 1,000 current JSONL files | 1,000 header reads | 0 |
| Importer, timestamp-only change to a fully consumed covered rollout | 1 archive coverage request | 0 |

System call tracing counted file metadata lookups on the same four-file fixture in both plugins. The summary keeps its final newline and hashes the exact served bytes for each ETag. The warning count is a schedule calculation exercised with a simulated clock. Individual provider failure logs are unchanged. The idle media test runs on virtual time. The backfill test verifies that all 1,000 current files are excluded before opening headers. The rollout test counts requests at the fake archive and checks the next append still uploads.

## What stayed unchanged

- Account Health reads one snapshot per poll only when configured to use Quota Cache. Each observation still passes its own identity, age, error and reset-window checks. A new poll reloads the file even after a failure. Standalone provider polling, cooldowns and credentials are unchanged.
- Reset Priority can recheck configuration and reset state immediately before each admission. Sharing one file across a run could use data from the wrong generation. Its native scheduler response also takes a separate path from the common JSON encoder.
- Quota Cache keeps its 15-minute default polling interval, 10-second spacing, provider error records, optional warm-up settings and cost readers. Quota Glance retains conditional requests and its two response variants. The menu bar can still show a visible quota readout while the popover is closed, so that readout keeps refreshing. Icon-only mode already stops its timer.
- Model Picker still fetches the catalog on each request. No response is shared between callers. Auto Baseline's post-authentication interceptor is unchanged.
- Token Usage still makes the documented status, summary and model requests in order. The model page still scans all matching events. Trying to fetch keys before events helped dense, high-cardinality histories but regressed sparse intervals. Totals remain exact beyond signed 64-bit range. Recovery probes, periodic diagnostics and maintenance continue on their existing schedules.
- Archive uploads still honor retry times, replay, sequence gaps, the byte limit and local failures. Startup and maintenance can each refresh status. Skipping a refresh blindly could hide a failed startup read or a resumed job. Stat-only saves for different files still commit separately so a later failure cannot invalidate earlier progress. No change was made to expiry, eviction, data removal, schema versions or migrations.

## Measurement details

Fixed-count writes keep checkpoint frequency comparable. The paired test compiled both revisions with the same benchmark fixtures, using the previous separate catalog calls and default model query flags on the baseline. Times include local filesystem sync where the operation commits. They do not measure end-to-end provider latency. The trace tests are opt-in because the SQLite driver needs a build tag. They run independently of the regular test suites.

Run the following regression checks from the repository root in a test environment. On the shared server use the offload runner for suites and benchmarks. The checked-in `BenchmarkKnownModelWrite` reports mean time per operation over 50 iterations. The separate 30-write I/O measurement above also sampled individual write latencies and process read counters. At 100,000 keys, the median across four runs of the 50-iteration benchmark was 3.06 ms per operation.

```sh
(cd plugins/token-usage && go test -tags sqlite_trace -count=1 -v -run '^TestStatementBudget$' ./internal/store)
(cd plugins/chat-archive && go test -tags sqlite_trace -count=1 -v -run '^Test(StatementBudget.*|OneLookupForRepeatedAbsentHash)$' ./internal/outbox)
(cd plugins/token-usage && go test -run '^$' -bench '^Benchmark(WriteBatch|KnownModelWrite)$' -benchtime=50x -benchmem -count=4 ./internal/store)
(cd plugins/token-usage && go test -run '^$' -bench '^BenchmarkUsageQuery$' -benchtime=400ms -benchmem -count=6 ./internal/store)
(cd plugins/chat-archive && go test -run '^$' -bench '^BenchmarkWriteHistory$' -benchtime=50x -benchmem -count=6 ./internal/outbox)
(cd plugins/chat-archive && go test -run '^$' -bench '^Benchmark(FreshPieces|Cursors)$' -benchtime=40x -benchmem -count=6 ./internal/outbox ./internal/importer)
(cd plugins/chat-archive && go test -run '^$' -bench '^BenchmarkPending' -benchtime=650ms -benchmem -count=8 ./internal/outbox)
(cd plugins/chat-archive && go test -run '^$' -bench '^Benchmark(UploadPieces|StagedMembership)$' -benchtime=400ms -benchmem -count=5 ./internal/outbox ./internal/importer)
(cd plugins/chat-archive && go test -run '^$' -bench '^BenchmarkLargeStreamEvent$' -benchtime=400ms -benchmem -count=6 ./internal/stream)
(cd plugins/account-health-pushover && go test -run '^$' -bench '^BenchmarkCacheOnlyPoll$' -benchtime=400ms -benchmem -count=5 ./internal/monitor)
(cd plugins/codex-catalog-filter && go test -run '^$' -bench '^Benchmark(CatalogResponse|InterceptPassThrough)$' -benchtime=400ms -benchmem -count=6 . ./internal/catalog)
(cd plugins/quota-glance && go test -run '^$' -bench '^BenchmarkManagementEnvelope$' -benchtime=400ms -benchmem -count=6 .)
```

## Tradeoffs and non-default checks

The archive's opt-in `TestWriteThroughputGates` writes a growing synthetic conversation history for a fixed time. It measures storage through `/proc/self/io` and runs separately from `make ci`. Both the original and revised versions missed the first two limits on both Linux workers. The delayed-sync test passed on both.

| Check | vps-runner before | vps-runner after | vps-hhc before | vps-hhc after | Target |
| --- | ---: | ---: | ---: | ---: | ---: |
| G1, KiB written per full-history envelope | 415.3 | 437.3 | 1,036.6 | 1,042.3 | ≤400 |
| G2, throughput versus the historical 0.1.6 writer | 1.47× | 1.90× | 1.33× | 1.47× | ≥2× |
| G3, throughput cost of concurrent acknowledgments and counter saves | 35.1% | 39.7% | 39.0% | 39.2% | ≤40% |
| Full-history envelopes per second | 252.4 | 312.3 | 296.9 | 318.2 | Measured |
| Full-history commit p99 | 918.5 ms | 685.4 ms | 203.4 ms | 189.1 ms | Measured |

Each pair ran in the same container against `e28e232`. The revised code ran at `67a5c58` on vps-runner and `947352c` on vps-hhc. The faster runs reached longer histories, averaging 376 references per entry on both workers compared with 368 and 373 respectively.

A separate fixed-work comparison on vps-runner held the workload at 2,000 envelopes in 40 commits, with 367 references per full-history entry. Averaging two runs of each version with the execution order reversed, throughput rose from **236.4 to 274.2 envelopes per second**. Bytes sent to write calls held at **412.1 KiB per envelope**. The process wrote about 413 KiB per envelope to storage in both cases. The evidence supports a throughput gain and no measurable reduction in physical writes on this workload. The fixed-work test does not replace the original thresholds.

Checkpoint timing and disk-pressure thresholds remain unchanged. A larger WAL could bring forward eviction under the disk cap. Changes to indexes, migrations and eviction require a separate decision.

Three measurements informed the implementation.

- Inserting new archive pieces in groups of 2 to 32 increased temporary journal writes. For 340 new pieces, single-row inserts took 29.32 ms and the fastest group took 32.43 ms in the batch-size comparison. Grouping reference inserts also increased syscall bytes, from 421.5 to 809.8 KiB per envelope in a VPS comparison. Both use cached individual inserts. The expensive existence probes are batched.
- Grouping 500 metadata-only envelopes in 64-row statements increased bytes sent to write calls across 25 commits from about 45.5 MB to 104.5 MB. Keeping individual inserts also preserves duplicate and alternate-key handling without speculative retries.
- Token Usage uses bounded temporary statement journals in the single writer's memory. Across 50 batches of 256 events using fixed-width IDs, the baseline sent 20.6 MB to write calls, a grouped prototype sent 75.3 MB, and the revised version sent 20.6 MB. WAL and full synchronization remain enabled. The median peak process footprint for writing and replaying 4,096 large events was 25,800 KiB before and 25,724 KiB after, over five runs.

A 24-write stale-history trial with 340 pieces of 768 bytes each showed why the update also requests full transaction rollback on constraint failure. The original sent 25.33 MB through write calls, the first grouped attempt sent 41.47 MB, and the revised version sent 25.33 MB.

The archive still checks acknowledgment constraints. A failed grouped update rolls back the entire transaction. The tests inject a failure on the second acknowledgment, verify that an earlier retry and metadata were rolled back, and successfully repeat the operation.

## Standards review

The work stays within each plugin's own Go module. No dependencies, workflow files or release packages changed. Two issues from the review were fixed.

- Quota Glance's committed contracts must match both routes byte for byte. The generators and both examples now use the compact form. Comparing the examples with the baseline after stripping only insignificant whitespace confirmed identical JSON tokens, including all reported amounts. The new route tests compare the unmodified fixture bytes and ETags. A single-line fixture is harder to review in a raw diff.
- Chat Archive now probes a repeated, initially absent hash only once even when occurrences span two lookup groups. The statement test covers that boundary. An additional test holds WAL sync open and verifies that an older empty snapshot cannot hide the newly committed write.

A flaky Account Health check observed the fake provider's request before the result had been published. It now waits for both events within its original five-second timeout and retains the exact request counts and timestamp assertions. It passed 50 consecutive race-enabled runs.

## Scope and independent review

Independent reviewers challenged the proposals before implementation. Seven additional database reviews followed. The last two produced no change worth shipping.

| Round | Outcome |
| --- | --- |
| 1 | Stream ready archive sequences, batch acknowledged file positions and avoid duplicate final saves. Reject grouped new-piece inserts after disk tests. |
| 2 | Reject speculative metadata and cross-envelope batching. The disk and error-order costs outweighed the statement savings. |
| 3 | Seek acknowledgments by primary key and reuse the same file metadata for validation and size. Keep independent startup status attempts. |
| 4 | Use a range for contiguous reference pages and merge results in sequence order. Preserve exact lookups for gaps. |
| 5 | Skip the model-table count for known keys. Eliminate unnecessary rollback journals on stale timestamp refreshes. Keep separate immediate stat-only saves. |
| 6 | Reject a version cache that would reserve one of four readers and still need a database call. Keep the documented arbitrary-precision streaming sums. |
| 7 | Combining 20 piece probes across a 50-envelope group saved only 51 µs even with the inputs already assembled. It could introduce read failures for skipped duplicates or change which write error determines the retry. |

The independent Gemini 4 Neon high recheck found no outstanding code defects or changes to reserved behavior. Its measurement clarification is reflected above. No live provider or management calls were used to estimate cost. The checks do not establish a production bill reduction, installation in a live CPA instance, or a measured speedup on a user's deployment.

A separate randomized comparison fed both revisions the same 240 usage queries, six archive batches with mixed outcomes and one replay, and 2,500 catalog filter cases. The result digests matched in all three comparisons. Native response comparisons also covered binary bodies, nil and empty values, escaped text and rejected malformed JSON.

## Verification record

The following offloaded Linux amd64 jobs cover the delivered module versions. The elapsed time is for the entire job. Each plugin's code matches the listed revision. The uncommitted file in the final two module jobs was the report.

| Coverage | Checks | Revision | Worker | Elapsed | Exit |
| --- | --- | --- | --- | ---: | ---: |
| Auto Baseline | `make all race` | `0822527` | vps-hhc | 282 s | 0 |
| Account Health, Quota Cache and Reset Priority | `make test all`, `make test ci` and `make all race`, respectively | `7c62543` | vps-runner | 226 s | 0 |
| Quota Glance and Model Picker | `make test ci` and `make ci`, including 495 web tests and a byte-identical web bundle rebuild | `bbd0e08` | vps-runner | 322 s | 0 |
| Token Usage | SQL trace and `make ci`, including 39 Python checks and both race builds | `127d0d5` | noor-pc | 181 s | 0 |
| Chat Archive | SQL trace and `make ci`, including 15 Python checks, both race builds, disk-stall tests, glibc and pure-Go cross-builds | `127d0d5` | vps-hhc | 1,420 s | 0 |
| Before and after SQL traces | Token Usage and Chat Archive against `e28e232` | `67a5c58` | noor-pc | 66 s | 0 |
| Randomized equivalence | Usage queries, archive batches and catalog responses | `67a5c58` | noor-pc | 66 s | 0 |
| Opt-in full-history stress comparison | G1 and G2 missed on both revisions, G3 passed | `947352c` | vps-hhc | 160 s | 1 |
| Opt-in full-history stress comparison | G1 and G2 missed on both revisions, G3 passed | `67a5c58` | vps-runner | 169 s | 1 |
| Equal-work control | Same 2,000 envelopes and 40 commits in both versions | `67a5c58` | vps-runner | 106 s | 0 |

No release or live deployment was performed. The standalone macOS menu bar app was reviewed without changes or a macOS build.
