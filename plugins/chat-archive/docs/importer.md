# chat-archive-import

`chat-archive-import` uploads a machine's local AI-client history to the chat archive: Claude Code transcripts (main sessions, subagents, workflow agents and journals), workflow runs and scripts, agent meta files, saved tool outputs, skills and Codex rollouts. It masks and splits everything with the same `pkg/mask` and `pkg/canon` as the CPA plugin, so a block the plugin captured and the same block in a transcript hash equal. It is pure Go (`CGO_ENABLED=0`) for linux/amd64 and darwin/arm64.

It never prints, logs or stores content. Output, state and heartbeats hold counts, sizes, ids, rule ids, file key shapes and times only. The one exception is `mask-review`, which exists for the operator's own terminal and refuses to run anywhere else.

## Build

```sh
cd plugins/chat-archive
CGO_ENABLED=0 GOOS=linux  GOARCH=amd64 go build -o dist/chat-archive-import_linux_amd64  ./cmd/chat-archive-import
CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -o dist/chat-archive-import_darwin_arm64 ./cmd/chat-archive-import
```

`make importer-dist` (the plugin's Makefile) does the same.

## First use

1. Get an enrollment code (`archive enroll-code --label <name>` on the archive, or `POST /v1/admin/enroll-codes`). Codes are single use and expire after 30 minutes.
2. Enroll the machine, with the archive's address on your tailnet or WireGuard network:

   ```sh
   chat-archive-import enroll --archive-url http://archive.example.ts.net:8790 --code cha_enr_… --label macbook [--intermittent]
   ```

   It creates the machine id on the first enrollment and keeps it afterwards. It writes `~/.config/chat-archive/config.json` and the source token `~/.config/chat-archive/token` (0600, in a 0700 directory). The token is never printed. Use `--intermittent` for a laptop (24-hour dead-man threshold).
3. Optionally name the machine's CPA client key fingerprint: `chat-archive-import register-caller --key-file ~/.config/cpa/key --name macbook`. Only the fingerprint leaves the machine, in one attempt.
4. Check without uploading: `chat-archive-import run --dry-run`.
5. **Before the first real upload or backfill**, the operator runs `CHAT_ARCHIVE_MASK_REVIEW_OPERATOR=1 chat-archive-import mask-review --rule generic-api-key --sample 50` in their own terminal and decides whether generic-api-key stays in mask/v1. Over-masking is permanent, so the backfill waits for that decision.
6. Backfill once, then install the timer:

   ```sh
   chat-archive-import backfill
   chat-archive-import install-timer   # prints the systemctl or launchctl command that enables it
   ```

## Commands

| Command | What it does |
|---|---|
| `enroll --archive-url U --code C [--label L] [--intermittent]` | Enrolls this machine (above). Waits for the lock. Re-enrolling starts a fresh outbox. If the archive ID or epoch has changed, the new source cannot verify the old receipts. The next run rescans every file |
| `register-caller --key-file F --name N` | Names `CallerScope(key)` with `PUT /v1/callers/{fp}`, one attempt |
| `run [--session ID] [--max-bytes N] [--dry-run]` | One sweep. Exits 0 at once when another run holds the lock. `--max-bytes` (default 256 MiB, 0 = none) is a stop threshold checked between records. A single JSONL line or whole file can take the total past it. The next run continues. `--session` limits the sweep to one Claude Code session (the SessionEnd hook) or Codex thread |
| `backfill` | `run` with no byte limit, files in the order of their first record's timestamp. Waits for the lock |
| `status` | Enrollment, outbox, last run, faults, files tracked, backlog bytes, pending tombstones, dead letters by reason |
| `dead list [--reason R]` | Dead letters: time, key, reason, rule ids, state, file key shape, position |
| `requeue --reason R [--since T] [--remask] [--split] [--dry-run]` | Re-reads each dead record at its recorded position and uploads it again with a new seq. `--dry-run` prints, per row, the rule ids the archive's re-check would find (below) |
| `exact-fp` | Reads one value from stdin (echo off on a terminal) and prints only `hex(ExactFP(value))`, for `ARCHIVE_EXTRA_EXACT_FPS`. Sends nothing. A value exact masking can never match (under 20 or over 512 bytes, or with a character outside `[A-Za-z0-9_-+/=.~]`, such as a space, `:` or `!`) gets no fingerprint: it exits 1, and stderr names the reason, never the value. Such a secret needs a regex rule instead |
| `mask-dry-run [--root R] [--sample-bytes N] [--synth-mb N] [--seed S]` | Masks everything without uploading and prints matches per rule and per GB, MB/s per rule and cold-input timings against the masking gate |
| `mask-review --rule R --sample N` | Operator only, in their own terminal: masked spans with 40 characters of context. Refuses unless stdout is a terminal and `CHAT_ARCHIVE_MASK_REVIEW_OPERATOR=1` is set |
| `install-timer` | Writes `~/.config/systemd/user/chat-archive-import.{service,timer}` (Linux) or `~/Library/LaunchAgents/com.chat-archive.import.plist` (macOS): `run` every 5 minutes at nice 10 and idle I/O. The systemd service also sets `GOMEMLIMIT=1GiB`, `MemoryHigh=1536M` and `MemoryMax=2G` |

Exit codes: 0 success (also a `run` that found the lock busy), 1 failure or an incomplete run, 2 usage error.

## Files

| Path | Holds |
|---|---|
| `~/.config/chat-archive/config.json` | `archive_url`, `source_id`, `machine_id`, `label`, `roots` |
| `~/.config/chat-archive/token` | the source token (0600) |
| `~/.local/state/chat-archive/state.sqlite` | `meta`, `cursors`, `dead`, `tombstones` (modernc.org/sqlite, WAL, 0600): positions, reasons and counters, never content |
| `~/.local/state/chat-archive/lock` | the exclusive `flock` that `run`, `backfill`, `enroll` and `requeue` hold |

Roots: `claude-projects` = `~/.claude/projects`, `codex-sessions` = `~/.codex/sessions`, `claude-skills` = `~/.claude/skills` (UTF-8 text files of at most 1 MiB). Under `codex-sessions` the importer reads `rollout-*.jsonl` and `rollout-*.jsonl.zst`. Codex compresses a rollout it has not written to for about a week in place, and restores the plain file when the thread is resumed. A compressed rollout is read as its decompressed content under the plain file's key, so the archive sees one file however Codex stores it. When both forms exist, the plain file is read, as Codex does. `config.json` can point them elsewhere. A root may be a symlink (for example to another disk); file keys stay relative to the root.

## How a run works

1. **Lock and server view.** The run takes the lock, then `GET /v1/sources/self`: exact set (plus the fingerprint of its own token), limits, epoch, archive id, the hw of each of its outboxes, and whether the archive reconciles prior keys (`accepted.prior_key_sha256`, see [What leaves the machine](#what-leaves-the-machine)).
2. **Epoch.** If the epoch or archive id differs from the stored one (a restore), the importer starts a new `outbox_id` (seq from 1). Every file whose last committed seq is above its outbox's hw is read again from offset 0, and pending tombstones of old outboxes are dropped. Keys are source- and position-independent, so re-sent records come back `duplicate`. An epoch change found mid-run does this and sweeps once more.
3. **Change detection.** A completed file is skipped when its inode, size and mtime match its cursor. At an exact Unix epoch timestamp, the importer also checks the acknowledged range and revalidates the end of a compressed stream. Otherwise it is read from `end_offset`, complete lines only. A changed inode, a size below `end_offset`, or a changed sha256 of its first `min(4 KiB, end_offset)` bytes starts a rescan from 0, and `scan_gen` grows by one. For a compressed rollout, offsets, line ordinals and the head hash are those of the decompressed content. Codex rewrites a rollout only to compress or restore it, with the same content, so a Codex rollout's new inode alone never starts a rescan: the head and the size decide. A cursor carries over in both directions, and only lines written since are uploaded. Content shorter than the cursor's `end_offset` starts a rescan. A compressed stream that is empty, cut short or fails to decompress is never recorded as read (`zst_error` or `read_error` in the run's drops); its cursor stays, and it is tried again on the next run. The backlog counts a compressed rollout's compressed size until it is read, and `mask-dry-run` sizes it by its decompressed length. Whole files (workflow runs, scripts, agent meta, tool outputs, skills) are read again when their stat changes; each re-read after the first increments `scan_gen`.
4. **Records.** Each line becomes one `import.record` envelope, keyed by `sha256` of the masked canonical record (`cc/u/…`, `cc/n/…`, `cc/j/…` or `cx/…`). Locators (`machine_id`, `file_key`, `scan_gen`, 1-based `line_ordinal`, `byte_offset`, `byte_len` without the newline, `end_offset`) travel in `Envelope.Loc`, outside the hashed body. The locator's `file_key` is the path as it may leave the machine (see [What leaves the machine](#what-leaves-the-machine)). An identical body re-read elsewhere is `duplicate` with a new locator. Changed identity fields produce a new key. A different body under the same key can be acknowledged as `conflict` without retaining the new locator.
5. **Upload.** Batches of at most 500 envelopes or about 8 MiB go through need, `PUT` (pieces over 4 MiB, or over the inline budget) and commit. A batch also goes once the pieces it holds reach 64 MiB, `PUT` pieces included, so memory stays bounded on large saved outputs. Cursors, `next_seq`, dead letters and tombstones move in one transaction after the commit is acknowledged. A file's cursor stops before its first record without a receipt, and `next_seq` moves back to the first seq without one. Pending tombstones at or above that seq are dropped then, because the next run gives those seqs to new envelopes. Their dead rows stay, so `requeue` still finds them.
6. **Heartbeat.** After setup, a live sweep attempts a final heartbeat (`ok` or `partial`), even when it found no new records. A dry run, a busy-lock exit, failed initial setup, an authentication pause or a 401/403 skips this attempt. Long runs also attempt `partial` heartbeats with current backlog at record boundaries after five minutes have passed. A 401 or 403 on a progress heartbeat stops the run immediately and starts the same 15-minute pause as an upload refusal.

### What each record becomes

Claude Code (`main`, `subagent`, `workflow_agent`):

- `user`, `assistant`, `system`, `attachment`: the frame is the record minus `message.content`, `toolUseResult`, `wireToolInputs` and `wireIngestContext`. Content is split with the Claude block rules as one `{role, content}` message, after each `tool_use.input` is replaced by `wireToolInputs[<tool_use id>]` when present, so the pieces hash equal to CPA's.
- `toolUseResult`: only its structured fields go to `Extra`, as one json piece: `interrupted`, `returnCodeInterpretation`, `filePath`, `structuredPatch`, agent stats (`agentId`, `agentType`, `resolvedModel`, `status`, `totalDurationMs`, `totalTokens`, `totalToolUseCount`, `usage`, `toolStats`, `toolsUsed`), workflow fields (`runId`, `taskId`, `taskType`, `scriptPath`, `transcriptDir`, `workflowName`) and Bash fields (`gitOperation`, `persistedOutputPath`, `persistedOutputSize`, `backgroundTaskId`, `timedOutAfterMs`). Everything else, string and list results included, is dropped; it repeats the tool_result text.
- `attachment`: `prompt_snapshot` puts each `systemPrompt[]` and `tools[]` entry in its own json piece, and the rest stays in the frame. Any other attachment becomes one json piece, and the frame keeps `{"type": …}`.
- `api-request` and the other records without a uuid: the frame stays inline. Exceptions: `queue-operation.content` and `last-prompt.lastPrompt` become text pieces, `api-request-shape` puts its `shape.system[]` and `shape.tools[]` entries in json pieces, and `api-request-blob` keeps only system-role content (as items); user and assistant blob bodies are dropped.
- Workflow journals: key `cc/j/<runId>/<agentId or ->/<type>/<sha>`; `result.result` becomes a json piece.

A piece taken out of a frame appears as an item `{"f":{"path":"<JSON pointer>"},"p":"<hash>"}`. The pointer is RFC 6901, into the record, with keys as masked in the frame. An object member is removed from the frame, and an array element becomes `null` there. Every pointer resolves into the frame. The archive re-checks the pointer as one string, and the `/` between two keys that are clean on their own can complete a secret (`ca-aws-secret`'s 40-character class holds `/`). So nothing is moved under a pointer the masker would change. A string leaf under such a pointer stays in the frame, masked like every frame string. If that leaves the record over `limits.envelope_json`, the fit (below) moves a larger subtree from its nearest ancestor whose pointer is clean.

The body's `session_id`, `thread_id`, `agent_id`, `record_uuid` and `record_type` are copied from the record or its path (a subagent file's name, Codex's `type/payload.type`) and masked like every other body string. Real ids and types match no rule and stay as written, in the body and in the envelope key.

Codex (`codex_rollout`): key `cx/<thread_id>/<ordinal>/<sha>`, with ids from the first `session_meta`. A forked rollout's second (parent) `session_meta` is skipped, and records with `ordinal < subagent_history_start_ordinal` (other than the first line) are `inherited`. `response_item` payloads use the Responses block rules. `item_completed` CommandExecution drops `stdout` and `formatted_output` where they equal `aggregated_output`. Everything else keeps an inline frame with string leaves of at least 1 KiB as text pieces.

**The fit.** A record built by the rules above can still be over `limits.envelope_json` when its frame holds many short values, for example a tool call whose arguments are thousands of short strings in nested objects and arrays. When every piece is within its limit, the importer then fits the record instead of dead-lettering it. It moves whole objects or arrays out of the masked frame into json pieces. Each one becomes a path item as above, appended after the record's other items. To choose one, it starts at the root and steps into the largest object or array child as long as that child alone would bring the envelope under the limit with 1 KiB to spare for its path item and ref, then moves the node where it stops. Only a child whose pointer the masker leaves as it is counts, so a subtree under a secret-shaped pointer moves inside its nearest clean ancestor. Ties go to the first key in byte order, or the lowest index. When no child of the root is enough on its own, it moves the root's largest child and measures again. Only objects and arrays of at least 1 KiB move, and strings stay where the rules above put them. Codex `response_item` records are never fitted, because their content is already in items.

- To get the masked record back, apply the path items to the frame in reverse order. A later move can contain an earlier one, never the other way round.
- A fitted record's key covers its new frame and items, so it differs from the key the record had before the fit. It is the same on every build of the same line with the same masker and `limits.envelope_json`. A record under the limit is built exactly as before.
- `run`, `backfill` and `requeue` count fitted records as `fitted=N` in their summary line.
- A frame-only Claude Code record (such as `api-request` or `file-history-*`) that gains a path item this way becomes a `system` turn on the archive, as it does with `requeue --split`.
- A Claude Code record with content items keeps them and its turn, and on the archive the path item becomes one more (opaque) block of its message. A user record that holds only tool results then derives as a `message` turn instead of `tool_result`, as it does when `requeue --split` moves a string out of its frame. Its tool results still pair with their tool calls.

Whole files become `import.file` envelopes. Workflow runs and agent meta are masked JSON pieces. Scripts, skills and saved tool outputs are masked text pieces, and bytes that are not UTF-8 are an attachment through canon's attachment rules. An identical script embedded in a workflow run in the same session normally suppresses the separate script. Runs larger than both piece limits are skipped during this check. The importer keeps the separate script even if the oversized run can later be requeued. The body's `file_key` is the path as it may leave the machine, the same as the locator's (below), while the envelope key hashes the raw path. So a file the archive refused as `mask_violation` because of its path requeues under its old key with `requeue --reason mask_violation`.

### What leaves the machine

Every string of an envelope or tombstone is masked or made of ids the masker leaves as they are, not only the body and pieces the archive re-checks. A real id, type or path matches no rule, so it leaves as written and its key is byte-identical to importer 0.1.1's.

- **Keys.** An id segment of a record key (session id, uuid, type, thread id, run id or agent id) that the masker would change becomes `h` plus 32 hex of its sha256, the form a segment over 64 bytes already took. Distinct ids stay distinct, and every build of the same line gives the same key. When the segments are clean alone but the joined key would still be masked, every id segment is hashed. A plain `requeue` still matches a dead row written under the old key (it proves the same bytes), sends the record under the new key and marks the old row `requeued`. A tombstone queued by an older importer and not yet sent has its key cleaned the same way.
- **Long workflow journals.** If a journal key exceeds 200 bytes, the importer hashes its ID segments. It recognizes the overlong spelling for local requeue. That spelling could never have been accepted by the archive.
- **Records archived under an old key.** When such an id is also in the body, importer 0.1.1 sent it raw there and the archive refused the record as `mask_violation`, so nothing is archived under its old key. The archive's re-check reads only bodies and pieces, though. A record whose body masks nothing may be archived under the key 0.1.1 gave it. That covers a secret-shaped workflow run id (only in the key and the path), segments that are clean alone but join into a secret, and a segment that the key alphabet's `_` substitution turns into one. Its new key would store it a second time on a rescan, a relocation or a replay. So the envelope also carries `prior_key_sha256`: the sha256 of the 0.1.1 key, never the key itself. Like the hashed segments of the new key, the digest can be checked against a guess but not read back. An archive that advertises `accepted.prior_key_sha256` in `GET /v1/sources/self` answers such an envelope against the record stored under the old key, with `duplicate` (or `conflict`), and moves that record to the new key. It also keeps answering an envelope still sent under the old key, by an older importer elsewhere, against the same record. An archive without that capability would store the record twice, and the 0.1.1 key would send the raw value again. So the importer sends neither: the record becomes a local `key_migration` dead letter, and its tombstone carries the clean key. Once the archive advertises the capability, `requeue --reason key_migration` sends these records. This applies to every record that fits the case, including one 0.1.1 never read, because the importer keeps no receipts of its own.
- **File keys.** In `Envelope.Loc` and in an `import.file` body, a path segment the masker would change (a project directory or file named like a key) becomes `h` plus 32 hex of its sha256. The path keeps its root, its other segments and its shape, and two files never share one. A path whose clean segments complete a secret across a `/` keeps only its root as written. Dead rows, cursors and `dead list` keep the raw path locally.

### Codex and CPA

For a rollout whose `session_meta.model_provider` is `cliproxyapi`, the importer asks `POST /v1/ingest/session-coverage` for `codex:<session_id>` and `codex:<thread_id>`. A record goes metadata-only when it has a payload and belongs to a response CPA holds with content. Its items keep their frames and lose payloads and volatile fields. Records with only volatile fields keep their full representation because those fields do not affect their key. When an earlier importer already sent a different metadata representation under that key, the archive keeps the first body and can report a conflict.

A `token_usage_record` closes a model call and names its response. Only two kinds of record belong to that response: the input items sent with the call (user and developer messages, tool outputs, `agent_message`, `additional_tools`) and its output items (the other `response_item` records). Every other record belongs to no response and always goes full, even inside a covered call: `item_completed` (CPA does not hold `aggregated_output`), `world_state`, `turn_context`, `task_*`, `compacted` and the `token_usage_record` itself. A call counts only when its shape is unambiguous: at least one input, then at least one output, no input after an output, and a response id no other record uses. Anything else, including records after the last `token_usage_record`, goes full.

This relies on the order Codex writes rollouts in: a call's output items, then at most some `item_completed` records, then its `token_usage_record`, then the next call's inputs. A shapes-only probe of 446 real rollouts found that order in every call it could check, and never an input between a call's outputs and its usage record. About 95% of calls passed the shape check. The rest were calls without a usage record of their own, compaction calls and interrupted turns, and they upload full. A Codex version that wrote the usage record before its outputs would leave calls of only inputs, or with outputs first. Those fail the shape check too, so an unexpected order uploads full instead of losing content.

Claude Code always uploads full content; the archive's staging tier drops the CPA copies.

### Errors and dead letters

| Answer | Importer |
|---|---|
| `ok`, `duplicate`, `conflict` | acknowledged |
| `rejected` (any reason) | dead row with that reason; the cursor moves past it |
| `retry` `missing_ref` | need runs again; after 3 in a row, local dead letter `missing_ref` plus a tombstone |
| `retry` `busy`, `store_unavailable` | re-sent with backoff, up to 6 rounds; then the run stops and the next run re-reads from the cursor |
| envelope over `limits.envelope_json`, piece over `limits.text_piece`, attachment file over `limits.attachment` | local dead letter `rejected_too_large` plus a tombstone, never sent. An envelope over the limit is fitted first (above). Only a record the fit cannot bring under the limits is dead-lettered, under its key from before the fit. A text piece is measured after masking. A placeholder can be longer than the secret it replaces, so a file at or just under `limits.text_piece` can come out a few bytes over it. A whole file larger than both piece limits is never held in memory or masked. It is hashed as it streams, and its dead row is keyed by the sha256 of its bytes |
| `PUT` 422 `mask_violation` | local dead letter `mask_violation` (rule ids kept) plus a `rejected_local` tombstone. The commit omits inline pieces used only by the rejected records |
| a record whose key changed since importer 0.1.1 while its body did not, to an archive without `accepted.prior_key_sha256` | local dead letter `key_migration` plus a `rejected_local` tombstone under the clean key, never sent ([What leaves the machine](#what-leaves-the-machine)) |
| commit `rejected` `mask_violation` | dead row with the result's `rules`. An archive that sends none gets them from the same re-check run locally (`canon.DetectPiece` on the body and every piece, and detection over the key and locator); `rules=-` remains only when that finds nothing |
| 400, 413 | halve the batch; one envelope that still fails becomes `rejected_local` or `rejected_too_large` |
| 401, 403 | no upload for 15 minutes (kept across runs), fault `auth_failed`, never retried, no heartbeat |
| 400 `unsupported_protocol` | nothing dead-lettered, fault `server_too_old` |
| 409 `epoch_changed` | the epoch procedure above |
| 429, 503, 5xx, network | backoff with full jitter (honouring Retry-After), up to 5 failures, then fault `upload_failed` |

Tombstones go in the next commit and at the end of the run so the archive's high-water mark can advance past locally rejected records. If the archive refuses a tombstone-only commit with 400 or 413, the run stops. The tombstone stays pending for the next run and the dead letter keeps its original reason.

A crash between a commit and its cursor transaction re-reads the same records into the same envelopes, and the archive answers `duplicate`. If files grew in between, a seq may now carry another key, which the archive allows (receipts are by key).

`requeue` rebuilds a dead record from its file at the recorded position. Without `--remask` or `--split` the rebuilt key must equal the dead key, or the rebuilt record's key from before the fit, which checks the record identity. Equal keys do not establish that all source bytes are unchanged. A row keyed by importer 0.1.1 with a raw secret-shaped id matches the same way ([What leaves the machine](#what-leaves-the-machine)). So a plain `requeue --reason rejected_too_large` takes back a row dead-lettered before its record could be fitted (by an importer without the fit, or while the moved piece was over `limits.text_piece`). It sends the record under its fitted key and marks the old row `requeued`. With `--remask` (after `mask_violation` or `mask_version_retired`) the current masker may produce a new key. `--split` additionally moves frame strings of at least 1 KiB into text pieces, so an envelope that was too large can fit. A record whose file was rescanned since, or whose bytes are no longer one complete line at that position, is marked `gone`. A plain `requeue --reason key_migration` sends records held for their prior key once the archive reconciles prior keys. Until then they stay `key_migration` dead letters.

`requeue --dry-run` uploads nothing and prints one line per dead row: `check <key> rules=none` when the rebuilt envelope would pass the archive's re-check, `check <key> rules=<ids> in=<parts>` when it would be refused again (parts among `key`, `loc`, `body` and `pieces`), `check <key> too_large` when it is still over the limits (it is never sent, so never re-checked), `check <key> key_migration` while the archive cannot reconcile its prior key (it is held again), or `check <key> gone`. It reads the archive's exact set from `GET /v1/sources/self` and checks Codex session coverage just as a live requeue does. A change in coverage can change the rebuilt key. A failed input read stops the command and leaves that row eligible for retry. Repair the file or restore access before trying again. For a `mask_violation` row whose `dead list` shows `rules=-`, run `requeue --reason mask_violation --remask --dry-run`: `rules=none` means the local re-check found no matching mask rule.

After a limit increase or an importer update, preview the rows with `requeue --reason rejected_too_large --dry-run`. Check the result before removing `--dry-run`.

- If any row is `gone`, stop. A live requeue marks those rows `gone` and excludes them from further requeue attempts. Check for missing files, rescans, position changes and changed keys.
- A changed masker or an old key derived from raw bytes can require `--remask`. First run `requeue --reason rejected_too_large --remask --dry-run`. **Stop if this preview fails or still reports any gone rows.** Remasking bypasses the key comparison. A different record of the same length can occupy the same position.
- Proceed only after a successful preview with `gone=0` and after verifying that the source records and any intended key changes are correct. Use exactly the previewed options without `--dry-run`. Repeat the preview if inputs or archive coverage change.

The dry run's summary line shows `fitted=N` for the rows the fit now brings under the limit. Each row's check line reads `too_large` while the rebuilt record is still over the limits the archive reports now. A row that is still too large is dead-lettered again and can be requeued later.

## mask-dry-run and the masking gate

`mask-dry-run` runs every input (one file, or the `--synth-mb` invented text) through the same builders as `run`, one at a time, each with a cold memo. On Linux the time per input is the thread's CPU time (`RUSAGE_THREAD`), so the numbers are per core even on a busy machine; wall time is printed too. The gate is one cold 8.5 MB-class input in at most 3 s and one 50 MB-class input in at most 20 s per core. The tool reports the inputs nearest those sizes, scaled to them.

It also lists the ten largest inputs and the ten slowest real inputs of at least 1 MiB (kind, size, time, rate and the rule that took most of the input's scan time) and extrapolates the worst real density to the two gate sizes. Unreadable inputs are counted as failures and excluded from the gate. With no successful real input of at least 1 MiB, the density result is `unmeasured`. File names are never printed.

`--sample-bytes N` takes a stratified sample of at most N bytes. It includes the largest file of each kind and the files nearest the two gate sizes, then random files from each (kind, month) stratum in proportion to its bytes (seeded by `--seed`). Per-rule MB/s comes from a second, profiled scan of each input's string leaves and keys (`pkg/mask`'s `(*Masker).ProfileRules`), on Linux scaled by that scan's thread CPU/wall ratio so it reads as per-core time.

## Tests

```sh
cd plugins/chat-archive
CGO_ENABLED=0 go test ./internal/importer/...
CGO_ENABLED=1 go test -race ./internal/importer/...
CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go test -c -o /dev/null ./internal/importer/   # compile check
```

All test data is synthetic (`internal/importer/synth`). Secret canaries are generated at test time. Regenerate goldens with `go test ./internal/importer/ -run 'Golden' -args -update`.
