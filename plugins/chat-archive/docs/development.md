# Development

Run everything from `plugins/chat-archive`. On a shared host, keep the footprint small: `GOMAXPROCS=4`, `go test -p 4`, `nice -n 10`.

## Build and unit gates

| Target | What it does |
|---|---|
| `make ci` | `fmt-check vet test test-race build c-shared glibc-check pure-check` |
| `make c-shared` | `dist/chat-archive.so` (`CGO_ENABLED=1`, `-trimpath`, `-s -w`, version stamped) |
| `make glibc-check` | fails if the library needs a glibc symbol newer than 2.36 (CPA's image is Debian 12) |
| `make pure-check` | `pkg/` and the importer build without cgo for darwin/arm64 and linux/amd64; `pkg/` imports neither mattn/go-sqlite3 nor `internal/` |
| `make importer-dist` | `dist/chat-archive-import_linux_amd64` and `_darwin_arm64` |
| `make test` | Go tests plus `python3 scripts/run-tests.py` for Python discovery and required acceptance modules |

The sidebar tests in `internal/plugin/status_page_test.go` run the served script in Node's `vm` (console session codecs, 401/403 stop, counters-only rendering); they need `node` and skip without it outside CI.

## Browser gate

The browser gate requires Node 26.8.1 and npm 11.19.0 on `PATH` before `make browser-tools` starts. From the plugin directory on Linux amd64, install the pinned toolchain in a new directory as CI does.

```sh
tools=$(mktemp -d)
bash scripts/browser/install-node.sh "$tools/node"
export PATH="$tools/node/bin:$PATH"
make browser-tools
make browser
```

`make browser-tools` installs the locked agent-browser 0.37.1 and Chrome for Testing 153.0.8010.36 under `scripts/browser/`. The installer checks the Node and Chrome archive digests. The tools check verifies the CLI digest and versions. `make browser` requires `TestSidebarBrowser` to pass against a synthetic loopback console. It covers remembered sessions, counters-only rendering, failure after a successful refresh, one request on a 401 or 403, and no request without a session.

## Native acceptance

All native runs use synthetic data, loopback networking and throwaway containers. None reads an operator config, auth file or log, and none calls a production CPA.

| Target | What it runs |
|---|---|
| `make smoke` | `scripts/native/run-smoke.sh`: builds CPA v8.0.73 (commit `43806c865da7d47f9252316e95e315ad9f885b84`, codeload archive sha256 `54196b15...3acb`; pinned in `scripts/native/pins.sh`) and, for the `failover` phase only, CPA v8.0.76 (commit `7df56074b252384d878ec4fca840552c6fb5236e`, sha256 `4dc68704...9361`, also in `pins.sh`), the production library, a 9.9.9 reload library, the nativefixture library, the reject-fixture test plugin (`rejectplugin.c`) and the fake archive (`scripts/native/fakearchive`, wrapping `pkg/client/clienttest`); then, in a `--network none --read-only --cap-drop ALL` Python container: `abi_probe.py` on both libraries and `acceptance.py` (all phases) |
| `make native-spike` | the ABI probes and the nativefixture phase only |
| `make fuse-smoke` | `scripts/native/fuse-smoke.sh`: applies `fuse-v8.0.73.patch` to a copy of the pinned source (fails loudly if it no longer applies), then `fuse.py` |
| `make store-smoke CPA_SMOKE_WORK=<smoke dir>` | `scripts/native/store_smoke.py`: the official `eceasy/cli-proxy-api@sha256:873ec3df...dc0d` image on an `--internal` network, Plugin Store install of the smoke-tested library beside every published peer (downloaded with catalog sha256 checks), configure, capture, default data path and modes |

Useful variables: `CPA_SOURCE_DIR` (a local checkout of the pinned commit, copied with `git archive`, never modified), `CPA_SOURCE_ARCHIVE` (a downloaded codeload archive), `CPA_FAILOVER_SOURCE_DIR` and `CPA_FAILOVER_SOURCE_ARCHIVE` (the same for the v8.0.76 pin), `SMOKE_ONLY=main,duplex,failover,fixture,memory,latency,blackhole` (phases), `SMOKE_CPUS` and `SMOKE_MEMORY` (container limits, default 2 and 3g), `SMOKE_LABEL` (container name `ca-test-<label>-…`, default `smoke`).

The acceptance phases:

- `main`: every format stream and non-stream (Claude, OpenAI chat, Responses via Codex, Gemini, Vertex, Gemini Interactions), the native Codex fixture with an empty `response.completed.output`, failover to a second auth, mid-stream error, cancellation before and after the first chunk, bootstrap retry (see below), rejection by a higher-priority plugin, Responses WebSocket merged and native (every turn's completion `succeeded`, although the client closes the socket right after the last `response.completed`), image, video (media fetch), speech and PDF, keyed model-list and model-detail GETs (OpenAI and Anthropic lists, a known and an unknown model id, the Gemini list: since CPA v8.0.70 each carries the caller's identity as Metadata, and `ignored_model_list` must rise by exactly 2 per GET with no envelope), the request, response and usage canaries in every encoding, the CPA log and management responses, reload with a new version file while a stream is open (the stream outlasts the old instance's drain: its partial response 0 and the new instance's response 1 are both stored, and the new instance reports `dropped.duplicate_key` 0), a live copy of the outbox (with its non-empty `-wal`) scanned raw and decoded while CPA runs, clean exit, outbox scan and modes, restart without duplicates.
- `duplex`: `upstream.codex.response-steering: true`, three turns on one socket, `input_seq` in call order, every response `completed` and the RequestID's completion `succeeded` (CPA reports the client's close as `canceled`); then a socket left open across a reload with a new version file: turn 0 on the old instance, turn 1 on the new one, with `input_seq` 0, 1, response index 0, 1, attempt ordinals 1, 2, one completion counting both responses, and `dropped.duplicate_key` 0.
- `failover` (CPA v8.0.76): an in-place Responses WebSocket failover under one RequestID. A provider with two WebSocket credentials serves turn 1 on one of them, which CPA pins; the mock then answers every later request on that credential with a usage-limit 429 error event before any output. Turn 2, a full `response.create`, fails on the pinned credential and CPA retries it on the other one on the same socket and under the same RequestID. The case requires both turns to complete, one bare and one `completion/<started_at>` key for turn 2's RequestID (the failed attempt and the retry, keyed by the retry's `started_at`), begins `input_seq` 0 and 1, distinct attempt ordinals, `lifecycle_input_seq` 1, one completed response, `reused_request_id` 1, `dropped.duplicate_key` 0, no key received twice and no conflict. With the 0.1.4 library the same case fails: the retry's completion is skipped as a duplicate key.
- `fixture`: the nativefixture library's status trace holds hook names, counts and reason codes only.
- `memory`: 10 MB and 50 MB prompts (text and base64 image), 8 concurrent 8.5 MB plus one 50 MB, a 40-response WebSocket stream. The plugin runs with the default `memory-limit-mib` (768), and its peak `runtime.sys` must stay strictly below the limit the status route reports.
- `latency`: client chunk gaps idle and under the same load, with and without the plugin; time to first byte of streaming requests with 1 MB and 8.5 MB prompts under that load (three 4 MiB bodies in flight, which keeps the plugin's writer saturated), with and without the plugin, as p50/p99; and the plugin's `hook_micros` per completion (all sync hooks of one request) as p50/p99.
- `blackhole`: heartbeats reach the fake archive, then every archive route is held for longer than one heartbeat interval while CPA serves requests (no heartbeat arrives, the outbox grows, request and hook latency stay within the stated bound of the reachable baseline, and heartbeats resume after the release); plus an unroutable archive address.

The bootstrap retry case needs CPA to call the stream header-init hook twice for one request. CPA calls header-init lazily, with the first payload chunk, so an upstream that fails before its first byte gives only one header-init: CPA turns that failure into a stream whose first chunk is the error and retries before any payload. The case therefore uses CPA's own Responses SSE validator. With `requests.streaming.bootstrap-retries: 1`, the mock Codex upstream's first attempt sends an event whose JSON is cut short and then a `response.failed` event. CPA passes the cut event to the plugins (header-init, then chunk 0), holds it back from the client because it is not valid JSON, sees the failure before any deliverable byte, and runs the stream again, which calls header-init a second time. The check asserts two upstream attempts, `bootstrap_resets` 1 on the one stored response, a completed response and a succeeded completion.

Canary values are generated per run (`scripts/native/canaries.py`); `fakearchive maskcheck` confirms each body canary is one mask/v1 catches before the run plants it. Output holds canary ids, counts, sizes and timings only.

## Release helpers

`scripts/release.py package|checksums|verify|validate-library` (local only; rejects nativefixture builds), `scripts/check-candidate.py` (every version binding equals `registry.json`), `scripts/verify-cpa-package.py --cpa-source <dir>` (both registry contracts through CPA v8's `sdk/pluginstore`, offline), `scripts/native/release_evidence.py` (writes `dist/chat-archive-evidence.json` for the root packager).
