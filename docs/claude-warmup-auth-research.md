# Claude subscription warm-up authentication research

Research date: **2026-10-15**. Scope: avoid an additional Claude Code browser
sign-in for each subscription account already authenticated in CPA. This note
separates documented interfaces, source-backed implementation facts, and
inferences. This research read no account credentials, performed no login, and
sent no inference requests.

## Finding

The extra native login is an implementation choice in Quota Cache 0.3.0. CPA
already has a host execution callback that can select one exact authenticated
account without falling back to another. The preferred technical design is to
use that callback: **no additional native login, CLI installation, or token
copying is required**. Existing CPA authorization and refresh remain in CPA.
This is a verified CPA capability; it is not an Anthropic endorsement of CPA
subscription inference.

The main unresolved integration issue is bounded cancellation/shutdown of a
background host model callback; the current contract does not automatically
preserve the native runner's 60-second kill bound.

Each distinct subscription account still needs its own initial authorization
in CPA. The proposed change removes the *second* set of native browser logins;
it does not let one account authorize unrelated subscriptions.

| Option | Extra authorization | Technical assessment |
| --- | --- | --- |
| CPA `host.model.execute`, pinned to the existing account | None | Preferred: one auth owner, no credential handoff, no CLI dependency. Preserve the quota scheduler and replace its runner. |
| Native CLI with CPA access token in `CLAUDE_CODE_OAUTH_TOKEN` | None if compatible | Plausible alternative; adds CLI dependency, token exposure to another process, issuer/scope compatibility, and expiry handling. |
| Native CLI profiles or per-account `setup-token` | A second native authorization per account | Documented native automation; fails the user's preference to reuse only the existing CPA logins. |
| Native CLI behind CPA with a gateway API key | None | Account selection still occurs inside CPA; the CLI layer adds no identity guarantee. Prefer the explicit host account pin. |

## What Anthropic documents

| Interface | Verified behavior | Consequence for this task |
| --- | --- | --- |
| `CLAUDE_CODE_OAUTH_TOKEN` | The environment reference calls it a claude.ai OAuth **access token** for automated environments. It outranks stored credentials and remains fixed for a session; replace an expired token and restart. | A short-lived access-token handoff is technically plausible. The reference does not explicitly promise compatibility with tokens minted by CPA. [Environment reference](https://code.claude.com/docs/en/env-vars#variables) |
| `claude setup-token` | Produces a one-year subscription token after Anthropic's browser authorization flow. The command prints the token without storing it. Pro, Max, Team, or Enterprise is required. | A documented native automation option, but obtaining one per account adds authorization work and does not meet the existing-CPA-auth-only preference. [Authentication](https://code.claude.com/docs/en/authentication#generate-a-long-lived-token) |
| `CLAUDE_CONFIG_DIR` | Gives each account separate configuration and native credentials. A new directory normally starts its own login/setup flow. | Useful isolation; it does not import CPA authentication. Empty per-attempt directories can instead isolate a token-supplied process without maintaining permanent signed-in profiles. [Authentication](https://code.claude.com/docs/en/authentication#log-in-with-multiple-accounts) |
| `CLAUDE_CODE_OAUTH_REFRESH_TOKEN` plus `CLAUDE_CODE_OAUTH_SCOPES` | `claude auth login` can exchange a supplied refresh token instead of opening a browser. The actual issued scopes are required. | Documented provisioning exists, but handing CPA's refresh token to a second refresh owner creates a separate coordination problem. It is unnecessary for the access-token candidate. [Environment reference](https://code.claude.com/docs/en/env-vars#variables) |
| `apiKeyHelper` | Runs a shell command returning a current API/gateway credential; output is cached, normally for five minutes, and sent in both authorization headers. | It is not documented as a subscription OAuth credential provider. Do not disguise a CPA subscription token as a helper/API key. [Gateway connection guide](https://code.claude.com/docs/en/llm-gateway-connect#rotate-credentials-with-apikeyhelper) |

The authentication precedence also puts `ANTHROPIC_AUTH_TOKEN`,
`ANTHROPIC_API_KEY`, and `apiKeyHelper` ahead of the OAuth-token environment
variable. A child process must exclude those alternate credentials and cloud
provider selection. [Authentication](https://code.claude.com/docs/en/authentication#authentication-precedence)

`claude auth status` documents a local JSON status with an `authMethod` that can
be `oauth_token`. That method is not an account identity or proof that a server
accepted the token. A CPA-token runner cannot retain the old assumption that a
persistent profile's email identifies the selected account. [CLI reference](https://code.claude.com/docs/en/cli-reference#cli-commands)

Use normal `-p` mode for subscription authentication. **Do not use `--bare`**:
it skips OAuth credentials and the keychain. `-p` runs non-interactively and its
output/exit status must be checked. [Programmatic usage](https://code.claude.com/docs/en/headless#start-faster-with-bare-mode)

## Native Claude Code behind CPA

Claude Code supports a custom `ANTHROPIC_BASE_URL` and gateway credentials.
Those credentials replace the saved subscription login, and documented gateway
traffic normally bills the upstream API/cloud credential. With *only* a base
URL override, the native subscription credential remains active; the gateway
must forward its OAuth capability header. This documents subscription
passthrough, not a general endorsement of server-side subscription-account
pooling. [Gateway subscriptions](https://code.claude.com/docs/en/llm-gateway#subscriptions-and-gateways)

Consequently, launching native Claude Code against CPA with a CPA API key does
not by itself prove a selected subscription account was warmed. CPA owns the
upstream account choice. Its host callback provides an explicit account pin,
which avoids adding a native CLI merely to call back into CPA. The execution
is still CPA subscription inference and does not become native subscription
authentication merely because a CLI made the request.

## Provider boundary

Anthropic documents subscription OAuth for ordinary use of its native apps.
Its developer guidance prohibits third-party applications offering claude.ai
login, routing Free/Pro/Max credentials on users' behalf, or collecting, storing,
or intermediating claude.ai credentials/session tokens. It separately allows
users to sign into an unmodified Claude Code binary, including hosted copies,
under stated conditions. [Authentication and credential use](https://code.claude.com/docs/en/legal-and-compliance#authentication-and-credential-use)

These statements support native automation, but do **not** establish that a
plugin extracting CPA subscription access tokens is a provider-approved
integration. Personal local automation and a distributed multi-user token
broker must not be treated as identical situations. No published exemption
specifically authorizing a CPA token bridge was found. This is a support-scope
limitation, not evidence that a second browser login is technically necessary.

## CPA source findings

Static source inspection verified the following in CPA **v8.0.4**, immutable commit
`d33f63f8e3d98428440ebca5a5b6a981a61ff71e`; current v8.0.29 retains the relevant
fields and regression test.

- [`HostModelExecutionRequest`](https://github.com/router-for-me/CLIProxyAPI/blob/d33f63f8e3d98428440ebca5a5b6a981a61ff71e/sdk/pluginapi/types.go#L625)
  contains `auth_id` and `forced_provider`.
- [`modelExecutionRequestFromPlugin`](https://github.com/router-for-me/CLIProxyAPI/blob/d33f63f8e3d98428440ebca5a5b6a981a61ff71e/internal/pluginhost/host_callbacks.go#L405)
  forwards both fields.
- [`ExecuteModel`](https://github.com/router-for-me/CLIProxyAPI/blob/d33f63f8e3d98428440ebca5a5b6a981a61ff71e/sdk/api/handlers/model_execution.go)
  applies `WithPinnedAuthID` before calling CPA's normal auth manager. Provider
  auth, token refresh, proxy selection, and account state remain in the host.
- `host.auth.list` and `host.auth.get_runtime` expose distinct auth `ID` and
  `AuthIndex`. Resolve the cache account's `auth_index` to **ID**; passing the
  auth index itself as `auth_id` is incorrect.
  [Auth callbacks](https://github.com/router-for-me/CLIProxyAPI/blob/d33f63f8e3d98428440ebca5a5b6a981a61ff71e/internal/pluginhost/auth_callbacks.go),
  [record fields](https://github.com/router-for-me/CLIProxyAPI/blob/d33f63f8e3d98428440ebca5a5b6a981a61ff71e/sdk/pluginapi/types.go#L697).
- [`model_execution_test.go`](https://github.com/router-for-me/CLIProxyAPI/blob/d33f63f8e3d98428440ebca5a5b6a981a61ff71e/sdk/api/handlers/model_execution_test.go):
  `TestExecuteModelPinsExactAuthAcrossPrioritiesWithoutFallback` verifies that
  an explicitly selected lower-priority account is used, and a missing or
  disabled selected account fails without another-account fallback.

The following **mocked** tests passed against both inspected revisions:

```sh
go test ./sdk/api/handlers -run '^TestExecuteModel(PropagatesForcedProviderAndAuthID|PinsExactAuthAcrossPrioritiesWithoutFallback)$' -count=1
```

| Source | Result |
| --- | --- |
| Pinned v8.0.4, `d33f63f8e3d98428440ebca5a5b6a981a61ff71e`, isolated unmodified source archive | Pass, 0.026 seconds |
| Current v8.0.29, `5fc580b1d72d87a7bcfe5cfb6f479c1aea5625b3` | Pass, 0.035 seconds |

This validates the host contract, not a real subscription request or the
plugin's unimplemented host runner.

### Cancellation and minimum host version

Account pinning is present in the pinned v8.0.4 host, so that capability does
not require upgrading to v8.0.29. Bounded cancellation still needs a design:

- Quota Cache's [`callHost`](../plugins/quota-cache/abi.go#L296) checks the Go
  context before entering a synchronous `C.call_host_api`; cancelling afterward
  does not itself interrupt that call.
- The pinned host's [`callHostModelExecute`](https://github.com/router-for-me/CLIProxyAPI/blob/d33f63f8e3d98428440ebca5a5b6a981a61ff71e/internal/pluginhost/host_callbacks.go#L378)
  can bind an incoming context through `host_callback_id`. Background scheduled
  warm-up has no incoming callback context. The model callback exposes neither
  an explicit timeout nor the operation ID used by cancellable HTTP callbacks.
- CPA's HTTP operation open/cancel support must not be assumed to cancel model
  callbacks; those paths do not consume the same operation ID.

Preserving the current hard timeout and safe plugin unload may require a host
callback extension and a minimum compatible host revision. A goroutine that
returns after 60 seconds while the C callback remains active is not equivalent
to stopping upstream work. This is an implementation issue to resolve and test,
not a need for another subscription login.

## Proposed verification and implementation plan

1. Add a host-backed runner under the existing scheduler. Resolve the eligible
   cache account's auth index to its current host auth **ID**, and require the
   expected Claude subscription provider. Fail closed on missing, disabled,
   ambiguous, or mismatched records; never select by email alone.
2. Establish cancellation/deadline propagation for background model execution
   and safe unload, extending the host callback contract if necessary. Test the
   actual native bridge; a mock that simply obeys Go context is insufficient.
   Declare the minimum host version that provides the verified contract.
3. Send one small non-streaming model request with both `auth_id` and
   `forced_provider` set, retaining the existing model/effort choice. Use CPA's
   published execution contract rather than production Management API probes.
   Do not read or copy tokens into the plugin, filesystem, or child process.
4. Preserve eligibility, working hours, request spacing, durable per-account
   duplicate protection, cancellation, and targeted quota confirmation. Keep
   the existing conservative behavior after an uncertain request outcome.
5. Remove native-profile readiness as a prerequisite for the host runner.
   Preserve existing configuration keys compatibly; document their meaning
   for a retained legacy native runner if one remains. Update setup/UI text so
   it asks only for accounts already authenticated in CPA.
6. Cover account-index-to-ID mapping, provider pinning, disabled/missing auth,
   host failure/timeout, cancellation, no fallback, and quota confirmation with
   mocked host callbacks. Run the plugin's existing Makefile checks and the
   pinned CPA host regression. Do not claim live subscription priming from
   mocked tests.
7. A later live verification should issue one short request to one explicitly
   selected existing account and then observe that same account's quota reset.
   Avoid repeated inference/auth retries. No live request was made for this
   research.

## Uncertainties that remain

- Official docs do not specify every accepted access-token issuer/client/scope
  combination for `CLAUDE_CODE_OAUTH_TOKEN`; a matching string type is not proof.
  This uncertainty does not block the preferred host callback design.
- No source reviewed promises that reading quota or refreshing auth starts the
  five-hour session window. Warm-up success should remain tied to a successful
  model request followed by a fresh provider reset observation.
- Claude and Claude Code share Pro/Max usage limits, but API-key traffic uses
  API billing. An API ping is therefore not evidence of subscription priming.
  [Pro/Max usage](https://support.claude.com/en/articles/11145838-use-claude-code-with-your-pro-or-max-plan)
- Provider approval of a distributed CPA access-token bridge was not verified.
  Preserve this distinction in any product claim or implementation decision.

## Outcome (2026-10-15)

Quota Cache 0.4.0 replaces the native runner with the host runner; there is no
dual mode. Behavior and setup are in
[claude-warmup.md](../plugins/quota-cache/docs/claude-warmup.md). Review of
this plan against CPA source changed four things:

- **The pin is not universal.** CPA v7.2.155 has no `auth_id` or
  `forced_provider` and decodes the request with plain `json.Unmarshal`, so it
  drops both silently and could spend another account. The fields first ship
  in v7.3.3 (748d5767). ABI and schema versions do not distinguish these
  hosts, so each warm-up first calls `host.http.cancel` with a fresh random
  operation ID: v7.3.16 (855a7223) and every v8 release answer it as a no-op,
  and anything older errors, which sends nothing (`host_unsupported`).
  The verified floor is v8.0.4.
- **Cancellation needs no host change for safety.** The callback has no
  deadline, cannot be cancelled, and the Claude client's own timeout is 0. The
  runner waits at most 60 seconds on a worker goroutine, then records
  `outcome_unknown` with the five-hour guard, and admits no other model
  request until that one returns. Only final unload remains unbounded: it must
  drain the in-flight call before CPA may free the library. Bounding that
  needs a CPA change (a deadline or cancellation for model callbacks).
- **Subscription gating is explicit.** Claude API keys from CPA's
  configuration are `claude` credentials too, so the runner requires
  `account_type` `oauth` from `host.auth.get_runtime` and a paid plan in the
  snapshot before sending anything.
- **A warm-up CPA answers is not proof of priming.** If no active session
  appears within the five-hour guard, the account is marked `unconfirmed` and
  only a manual **Warm all now** retries it, so a request billed as extra
  usage cannot repeat every five hours.
- **One warm-up can mean more than one upstream request.** CPA may retry the
  same pinned account after a 429 with a short `Retry-After` or a transport
  error; no per-request switch disables that.

Live check, 2026-10-15, CPA v8.0.29: Quota Cache 0.4.0 hot-reloaded at
05:27:24 UTC and sent one warm-up to one account at 05:27:41, with extra
usage off on it. CPA logged a single
`claude-haiku-5-5` request on that credential and answered with a message.
The poll three seconds later still showed the session idle; the next, at
05:29:44, showed a new five-hour window resetting at 10:19:59 UTC. A
CPA-sent request therefore starts the session window and, with extra usage
off, is not refused as third-party usage. No other account was warmed.
