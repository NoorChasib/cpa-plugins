# OpenAI API credits

ChatGPT Pro and Business plans include a monthly OpenAI API credit, granted to the one OpenAI API organization the subscription is linked to. From 0.6.0, Quota Cache counts what that organization spends through CPA's `openai-compatibility` entries and estimates what is left, the same way it does for [Claude API credits](cache-format.md#claude-api-credits). It counts the tokens of the usage records CPA hands it, names the organization from OpenAI's own response header, prices the tokens at OpenAI's list prices, and publishes the estimate beside its snapshot. Unless you give it an OpenAI Admin API key for [OpenAI's cost report](#openais-cost-report-optional), from 0.10.0, it holds no OpenAI key and sends OpenAI nothing. Quota Glance 0.11.0 or newer shows it. Reset Priority does not route on it.

Every figure is an estimate. From time to time you enter what API Platform says is left, which anchors it, and OpenAI's cost report, when you set it up, replaces the meter's figure with OpenAI's own for every settled day. This page says what is counted and how, how to add the organization, what the prices are and what they leave out, how the cost report is used, and what is kept. The files are described in [the cache format](cache-format.md#openai-api-credits), and the page and its save route in [credit settings](credit-settings.md).

## What is counted

Quota Cache counts a usage record only when its `Provider` is `openai-compatibility` or `openai-compatible-` followed by an entry's name, and its `AuthType` is `apikey`, ignoring case: the traffic of CPA's `openai-compatibility` entries. Nothing else is counted: not `codex-api-key` entries, not OAuth credentials, and not Claude traffic, which the Claude API meter counts.

`codex-api-key` traffic is left out on purpose. OpenAI says "Codex usage through API keys is not supported by this benefit", and CPA sends that traffic as Codex: by default it sets `User-Agent: codex-tui/…` and `Originator: codex-tui` on every `codex-api-key` request, after the entry's own `headers:`, so they cannot override it. An `openai-compatibility` entry sends no Codex header of its own, but it passes on the client's `User-Agent`, so a Codex client routed through it still names itself. OpenAI does not say how it tells Codex usage apart; if you route a Codex client through the entry, give the entry a `User-Agent` of its own in its `headers:`.

The organization is counted only when the entry reaches OpenAI itself:

- `base-url: https://api.openai.com/v1`, with an API key of a project in the linked organization. OpenAI applies the credit only to requests made with that organization's project keys.
- A project key is bound to its organization, so the entry needs no `OpenAI-Organization` header.
- A `models:` list naming the OpenAI models the entry serves, as any `openai-compatibility` entry needs, under an `alias`, or with a `prefix` on the entry, that no Codex credential also serves. Otherwise a request for that model name can go to a ChatGPT sign-in or a `codex-api-key` entry instead, and is not counted.

  In CPA's version 8 configuration layout (`config-version: 8`), `openai-compatibility` is a list of groups under `api-keys`, each with its keys under `keys`:

  ```yaml
  api-keys:
    openai-compatibility:
      - name: openai
        base-url: https://api.openai.com/v1
        models:
          - name: gpt-6-sol
            alias: api-gpt-6-sol
        keys:
          - api-key: sk-proj-...
  ```

- CPA v8.0.4 or newer, as for the Claude API meter. CPA gives each upstream attempt its own response headers from v7.2.142, and hands usage plugins the response's service tier from v7.3.11.

An entry pointed at a gateway that mixes upstreams on one address is not supported: its responses that carry OpenAI's header are counted as OpenAI's, and the others are ignored.

## How a request is attributed

OpenAI names the organization of every response in an `openai-organization` header. It carries the organization's name, not the `org-…` Organization ID in API Platform's settings: captured responses show `user-` and 24 letters and digits for a personal organization, and a name with a short suffix, such as `acme-x1wegt`, for one created with a name. OpenAI documents the header but not the form of its value. Quota Cache reads it trimmed, in its case, and only when it is 1 to 64 ASCII letters, digits, dots, underscores or dashes, the first a letter or digit (`client.NormalizeOpenAIOrganization`).

1. **With the header**: that organization. The CPA auth index of the request learns that it belongs to it.
2. **With a header Quota Cache cannot read**, one that does not have that form: the record is `rejected`, and every OpenAI organization's estimate is marked as a lower bound from then on. The form of a named organization's value is undocumented, so a value that does not fit is said rather than lost in silence; it cannot be counted until a Quota Cache release accepts its form.
3. **Without the header, a failed request on an auth index the meter has learned**: the organization that index belongs to. This is what lands a refusal on its organization if OpenAI sends it without the header.
4. **Without the header, anything else**: ignored. That includes every success without the header, even on a known auth index. An `openai-compatibility` entry also serves upstreams that never send the header, such as OpenRouter or a local server, so a record without it is no sign of OpenAI spend; CPA records the response headers on every success from OpenAI; and CPA keys an auth index by the entry, not by the upstream that answered, so behind a gateway a success without the header is another upstream's and would be priced at OpenAI's rates. Unlike the Claude meter, it counts nothing as foreign or unattributed.

An organization absent from the page can appear in `unlinked`, the meter’s list of names seen in traffic. Two names that differ only in case identify different organizations.

## Adding the organization

The OpenAI meter runs whenever the cache is running with an accepted configuration. It remembers up to eight unlinked names with request counts and first and last sightings, and maps CPA auth indexes to the last organization seen on each.

- **Never linked.** The meter records the name when seen, without keeping token buckets.
- **Linked.** The meter keeps usage and refusals from the first link onward. The `counted` counter increases for attempts while linked.
- **Removed.** The meter continues updating the dormant organization’s usage buckets and refusals, even after the last removal. Those attempts leave `counted` unchanged. Re-adding it restores its history for up to 40 days, subject to the 32-organization cap.

On a new installation, `snapshot.openai-meter.json` first appears at a successful save after a response names an organization or you add one by hand. A missing file can mean the first save is still pending.

So the organization's name never has to be found by hand:

1. Send one request through the `openai-compatibility` entry that uses the linked organization's key.
2. Open **Quota Cache** in CPA's sidebar. Under **OpenAI organizations**, **Seen in traffic** lists the organization the response named, with its request count and when it was last seen.
3. Select **Add** beside it. The card opens with the organization filled in. Give it a label, your own name for it, and select **Save**.

You can also type it with **Add organization**. For a personal organization, OpenAI's responses have been seen to name it `user-` followed by 24 letters and digits. This appears to be your user ID, shown in API Platform's profile settings, but OpenAI does not document it. The page warns, without refusing, about a value shaped like an `org-…` Organization ID: OpenAI's responses name the organization differently, so its traffic would not match.

A first link starts the organization’s history at the time you add it. Its row then shows that counting began after the cycle started: enter an API Platform reading to correct it. A wrong name typed shows no traffic, and the right one appears under **Seen in traffic** once a response names it.

**Checking the header yourself** is optional. With the project key in `OPENAI_API_KEY`, `curl -s -o /dev/null -D - -H "Authorization: Bearer $OPENAI_API_KEY" https://api.openai.com/v1/models | grep -i '^openai-organization'` prints it. Checked on 2026-12-24, a chat completion's response and `/v1/models`'s both carry the header, with the same name. Quota Cache never makes such a request.

## Tokens, tiers and long context

OpenAI's input tokens include the cached and written ones, and its output tokens include reasoning. So for each record the meter keeps:

- **input**: the input tokens less cache reads and cache writes, and 0 when a record reports more of those than input;
- **output**: as reported;
- **cache read** and **cache write**: as reported.

**Long context.** A request whose input tokens, cached and written included, are over 272,000 is `over_272k`, which OpenAI prices at 2x the input and cache rates and 1.5x output for the whole request. 272K is read as 272,000, not 272 × 1024, as Claude's 100K is.

**Service tier**, from the response's `service_tier`:

| Response | Priced as |
| --- | --- |
| `auto`, `default`, `scale` or none | Standard |
| `flex` | Flex |
| `priority`, `fast` | Fast (Fast mode, formerly Priority processing) |
| `ultrafast` | Ultrafast |
| anything else | `unknown`: never priced, so the estimate is a lower bound |

Scale Tier is reserved capacity a subscription's organization does not use, and pricing it as Standard can only overstate spend. A tier OpenAI adds later may cost more than Standard, so an unknown one is left unpriced rather than guessed.

**Model.** The model the response named, else the one requested, lower-cased and kept as `client.NormalizeMeterModel` keeps Claude's. A fine-tuned model `ft:<base>:<organization>:<suffix>:<id>` is kept as `ft:<base>`: the rest is the organization's name and a suffix someone chose. Fine-tuned models stay unpriced, since their rates differ from the base model's.

## Prices

Quota Cache prices the tokens itself, from a table of OpenAI's [pricing page](https://developers.openai.com/api/docs/pricing) as of 2026-12-24, in US dollars per million tokens: every model's Standard, Flex, Fast and Ultrafast rows, short and long context, the Healthcare model configurations included. The credit state names that date and page. Each UTC day of the meter is priced at the rates in force that day, so a price that changes inside a cycle applies from its day on, and a reading's baseline is priced at the rates of the reading's day.

- **gpt-5.6-sol** is at its list price from 2026-12-01, in every tier and context, and at its promotion price before then: the pricing page of 2026-11-18 said the promotion was available until 2026-11-30. That page named no time zone for the end. If it was Pacific time, as the Ultrafast promotion's is, the first eight hours of 2026-12-01 UTC are priced at the list price: overstated.
- **GPT-6.2 Astra and Sol in Ultrafast** cost 3x Standard through 2027-02-28, the promotion the page says ends that day (Pacific time). From 2027-03-01 the page says Ultrafast costs 6x Standard for these models and prints no figures, so the table takes each 6x rate from the model's Standard row. The meter's days are UTC, so the first eight hours of 2027-03-01, still February 28 in Pacific time, are priced at 6x: overstated.
- **Models shut down on 2026-12-11**: gpt-5, gpt-5-mini, gpt-5-nano, gpt-5-pro, o3 and o3-pro are no longer on the pricing page. They keep the page's prices of 2026-11-18, so their usage from before the shutdown, which the meter keeps for 40 days, stays priced.
- **gpt-5.2-codex** is not on the pricing page. Its row comes from the comparison table on the [gpt-5.3-codex model page](https://developers.openai.com/api/docs/models/gpt-5.3-codex). That page says the model does not support Chat Completions, which CPA's executor sends, so this traffic is unlikely through CPA.
- **Cache writes** are priced at the 30-minute rate only. The 12-hour rate applies only to the Responses API, CPA's `openai-compatibility` executor sends Chat Completions except for `/responses/compact`, and CPA's usage record does not say which a write was. So no OpenAI account ever shows a cache-write difference.
- **A rate the page prints as "–"**: cached input and cache writes are billed at the input rate. GPT-5.5 and earlier have no cache-write charge, and a model without caching reports no cached tokens.
- **No write rate printed**: gpt-6-astra-law, gpt-6-astra-healthcare and gpt-6.1-sol-healthcare print none, and the page's Fast table of specialized models, the Healthcare configurations among them, has no write columns. Those writes are priced at the input rate: understated, if OpenAI charges them.
- **No figures for long context.** Where the page prices a model by context length but prints no long-context figures for a tier, a long-context request in that tier is unpriced: it never falls back to the short-context row. A model the page prices at one rate whatever the length uses that rate. A tier with no row for the model is unpriced, with no fallback to Standard. So are gpt-5.6-sol's Ultrafast tier, which OpenAI's Responses API reference says is available but the pricing page does not price, gpt-6.3-astra's Flex tier, which the page says it does not support, and its Ultrafast tier, which the page does not list.
- **Not in the table**: Batch rows, since the Batch API does not pass through CPA, and image, audio, realtime, transcription and embedding models, whose usage is listed as unpriced.

Unpriced usage is listed on the account by model, tier and context, such as `gpt-5.5 fast over 272K`, and makes its estimate a lower bound. If the meter could not retain a model name, its tokens still make the estimate a lower bound. The account omits the placeholder from its model list.

The table needs a Quota Cache release to change. A change the page announces with its date, such as GPT-6.2's Ultrafast rate above, is in the table ahead of time. GPT-6.3 Astra for Law's promotion runs through 2027-03-31, and those of the other Law configurations, GPT-6 Rosalind and the Healthcare configurations at least through 2026-12-31. No price is published for after any of them.

## What the estimate leaves out

The meter sees only the token counts of each request that passes through CPA. So:

- **Not counted at all**: built-in tool calls (web search at $10 to $25 per thousand calls, file search at $2.50 per thousand), container sessions, storage, image-generation tool tokens, and anything that does not pass through CPA, such as the API Platform playground or other tools.
- **Overstated**: complimentary data-sharing tokens, background-window discounts, and Scale Tier, priced as Standard; Ultrafast GPT-6.2 in the first eight hours of 2027-03-01 UTC, priced at 6x Standard while the promotion's 3x still applies; and gpt-5.6-sol in the first eight hours of 2026-12-01 UTC, priced at its list price, if its promotion ended in Pacific time.
- **Understated**:
  - the 10% regional-processing uplift: the request's base URL is never read;
  - 12-hour cache writes, priced at the 30-minute rate;
  - the cache writes of gpt-6-astra-law, gpt-6-astra-healthcare, gpt-6.1-sol-healthcare and every Healthcare configuration in Fast, priced at the input rate;
  - a stream the client cancels before its final usage chunk most likely records no tokens, though OpenAI bills what it processed;
  - a success without the `openai-organization` header, which is never counted;
  - a `credit_balance_exhausted` refusal without the header, on an auth index no request with the header has taught the meter: it is lost. Whether OpenAI sends the header on that refusal is unverified;
  - a record whose header Quota Cache cannot read: it is rejected and marks every OpenAI estimate as a lower bound, but cannot be counted.

An API Platform reading corrects all of these up to the time it was taken, and [OpenAI's cost report](#openais-cost-report-optional) corrects them for every day it has settled.

## OpenAI's cost report (optional)

From 0.10.0, Quota Cache can also read what OpenAI itself says the organization spent each UTC day, from OpenAI's [Costs API](https://developers.openai.com/api/reference/resources/admin/subresources/organization/subresources/usage/methods/costs), and use that figure in place of the meter's for every day it has settled. The meter still counts every request, and covers the days the report does not. Without the setup below, Quota Cache never contacts OpenAI.

### Setting it up

1. An Owner of the OpenAI API organization creates an Admin API key at [platform.openai.com/settings/organization/admin-keys](https://platform.openai.com/settings/organization/admin-keys) (**Create new admin key**). Read access to the Usage API is enough: in the dialog, choose **Restricted**, and under **Usage API Scope** choose **Read**. OpenAI's error messages call that scope `api.usage.read`. Admin keys start with `sk-admin-`, belong to one organization, and cannot make model requests. OpenAI does not say whether a personal organization can create one.
2. Set it on CPA's Plugins page: open Quota Cache's **Edit config** and enter it in **openai-admin-key** under **Config fields**. Or add it to `config.yaml`:

   ```yaml
   plugins:
     configs:
       quota-cache:
         openai-admin-key: sk-admin-...
         openai-admin-projects: proj_abc123   # optional
   ```

3. Optionally, set **openai-admin-projects** to the project IDs to count, separated by commas: at most 16, each 1 to 64 letters, digits, underscores or dashes. Leave it empty to count the whole organization. If a project's keys are used by Codex, leave that project out: OpenAI says "Codex usage through API keys is not supported by this benefit", and its cost report cannot tell Codex usage apart except by project or key. Scale Tier bundle costs belong to the organization, not to a project, so a project filter leaves them out.

It takes effect at the next scan, with no restart. Quota Cache then makes one `GET https://api.openai.com/v1/organization/costs?start_time=…&bucket_width=1d&limit=180` per `poll-interval`, with one `project_ids=` per project, from 00:00 UTC 40 days before the day of the poll, the meter's retention. It follows `has_more` for at most three pages; a report longer than that fails the poll. The poll is an account of its own, `openai-costs:key-<fingerprint>`, with the same spacing, failure backoff and 429 pause as every other account, and a failed poll is logged like any other. Clearing the key drops the account at the next scan. A configuration whose **openai-admin-projects** is not such a list is refused with `openai-admin-projects must list at most 16 OpenAI project IDs, separated by commas`.

### Settled days

OpenAI documents no delay before a day's cost is final. Third parties report the last one or two days as incomplete, and a response in OpenAI's own cookbook includes the day in progress. So a day counts only once it ended at least a whole day before the UTC day the report was read on: a report read at any time on Oct 9 settles every day through Oct 7. Days count back from the last such day for as long as each day before is there: a day missing, or one whose amount does not read, costs that day and the days before it, which are metered, and not the days after it. When the last settled day is itself missing, the whole window is metered. A daily bucket with an empty `results` is a day with no spend; one with no `results` at all, or that is not exactly one UTC day, says nothing Quota Cache can use, and fails the poll. A report that cannot be read at all fails the poll, and the last good report stays in use, so its days stay settled and only the days after them are metered.

### Which organization

The report is used only for the organization it is for. OpenAI's cost API answers with the `openai-organization` header, and names the organization there as the organization's other API responses do (checked on 2026-12-24). A response could still come without it, or with one Quota Cache cannot read:

- **With the header**: the report applies to the listed organization of that name, exactly, as the meter matches it (`matchedBy` `header`).
- **Without it**: the report applies to the only OpenAI organization listed (`matchedBy` `only`), and to none while more than one is listed.

When it applies to no organization listed, every OpenAI account shows **OpenAI's cost report is for an organization not listed here**, or **does not say which organization it is for**, and is metered as before. Check that the admin key belongs to the organization of the credit.

### How the estimate uses it

For a window from an instant A, the cycle's start or a reading's time, to now, let `from` be A when it is 00:00 UTC and else the next 00:00 UTC, or the first day the report covers when a missing day makes that later, and `until` the end of the report's settled days. When `until` is after `from`, the spend is

```text
meter[A, from) + report[from, until) + meter[until, now)
```

and otherwise the meter's alone, as before. For a reading, `meter[A, from)` is the reading's day less the usage counted before the reading on it. A reading entered within 5 minutes of taking it counts only what comes after it, to within those minutes and the meter's last save; an older one counts its whole hour again, since the meter's smallest bucket is a UTC hour. The cycle's start is always 00:00 UTC, so with no day missing a cycle is the report's days from the cycle's first day, then the meter. Each day's amounts are summed exactly, adjustments below zero included. When a negative adjustment makes the cycle’s spend negative, a credit-based balance is capped at the monthly grant. A reading-based balance instead uses the reading less spend since its own timestamp. With a grant, the ceiling is the greater of the grant and the reading. For example, a $10 refund after a $480 reading leaves $490 on a $500 grant. A $510 reading with that refund stays at $510. Use the published `basis` and `left` instead of inferring the balance from `spent`.

The account's `costReport` gives the report's part: the days it covers, what OpenAI says was spent on them, and what the meter priced the same days at, for comparison. The flags that make an estimate a lower bound, a meter gap, dropped or rejected records, a full meter, a late start and unpriced models, count only for the time the meter covers. The meter keeps only the latest dropped, rejected or overflowing record, so one inside the report's days still counts when the meter also covers part of the window before them, where an earlier one could hide. Unpriced models are listed only from the meter's days.

The report's amounts are before credits are applied: usage paid from credit grants is reported at its price (checked on 2026-12-24), and OpenAI's help center says "a reported API cost is not necessarily the cash charged after credits are applied". They are after discounts: the reference calls `list_amount` the cost "before discounts and incentives". So Quota Cache takes the report as the organization's spend against the credit, and shows the meter's figure beside it: a large gap between the two means traffic that did not pass through CPA. The report covers everything the organization was billed for, built-in tools and storage included, which the meter cannot see, and Codex usage through the organization's API keys unless its project is left out.

The OpenAI credit state's own `costReport` says when the report in use was read, which organization and projects it is for, the end of its settled days, and how the last poll went ([format](cache-format.md#the-openai-credit-state-file)).

When the last poll failed, the accounts the report applies to show **Quota Cache could not read OpenAI's cost report at its last try, so spend after Oct 7 is metered** (`costsFailing`), with the last settled day, and before any report was read each OpenAI account shows **Quota Cache could not read OpenAI's cost report, so spend is metered**. Neither is a lower bound: the meter covers those days. A poll under way is no failure unless the one before it failed: while Quota Cache retries after a failed poll, the accounts keep showing the failure until the retry succeeds.

### Rollback

Quota Cache 0.9.0 and older decode their configuration strictly and refuse one with `openai-admin-key` or `openai-admin-projects`, with `invalid quota-cache configuration`. Remove both before rolling back. An older Quota Cache drops the `openai-costs` entry from the snapshot at its first scan, and its OpenAI estimate is the meter's alone again.

## Running out

OpenAI spends the subscription's credit before any credit you bought. When none is left, it refuses requests with HTTP 429 and the error code `credit_balance_exhausted`. Quota Cache counts that refusal on the organization, and the account shows the credit as spent (`out`) until a later request succeeds or you enter a reading. A 429 rate limit, or `insufficient_quota` without that code, is not such a refusal. If you have bought credits, requests go on succeeding once the monthly credit is spent, and the account shows spend past the monthly credit instead.

A refusal that arrives inside a stream that started with HTTP 200 loses its code on the way through CPA, so it is not recognised.

## Files

The OpenAI API credit keeps four files of its own beside the snapshot, with the same schemas as Claude's: `snapshot.openai-meter.json`, `snapshot.openai-organizations.json`, `snapshot.openai-settings.json` and `snapshot.openai-credits.json`. No Claude file changes, and `snapshot.json` lists no OpenAI organization. While `openai-admin-key` is set, `snapshot.json` has one `openai-costs` entry for OpenAI's cost report. The organizations and settings files are operator data and must move with `cache-path`. [The cache format](cache-format.md#openai-api-credits) describes them.

## Rollback

Quota Cache 0.5.0 never opens the four OpenAI files and leaves them in place. Returning to 0.6.0, the OpenAI meter carries on from its file, with the time in between as a gap, and every organization and value entered on the page applies again.

## Privacy

The OpenAI meter reads a record's provider and auth type only to decide whether to count it, and keeps only:

- the organization's name from the response header;
- CPA's auth index;
- the model, with a fine-tuned model cut to its base;
- the service tier;
- the token counts;
- the times;
- whether a failure was a low-credit refusal or a client cancellation.

`Provider` and `AuthID` are never kept or turned into a string, since both carry the name the operator gave the entry. The failure body is looked at only for `credit_balance_exhausted`, and never kept. A named organization's name in the header contains the name it was created with, which the meter keeps as it keeps any organization it sees.

The OpenAI organizations, settings and credit state files hold labels, organization names, amounts, dates and token counts. No key, auth ID, email or credential name is in any of them.

The Admin API key for OpenAI's cost report stays in CPA's configuration, in plain text like every plugin setting, readable by anyone who holds the CPA management key. It is sent only to `api.openai.com`, in the `Authorization` header of the cost report's requests. The snapshot names its account by a fingerprint, the first 12 hex digits of a SHA-256 of the key and the project filter, never the key, and keeps of each response only the organization its header names, the project filter and each day's total: no line item, project, key, user or model. Like every Admin key, it can read the organization's usage and costs; give it no more access than Usage API read.

The OpenAI meter writes these lines to CPA's log and no others, none naming an organization, model, label or amount:

- `info` `quota-cache OpenAI API meter counting openai-compatibility traffic`, with `organizations`, when it starts;
- `warn` `quota-cache could not read its OpenAI API meter file and starts counting again`;
- `warn` `quota-cache OpenAI API meter is dropping usage records; OpenAI API credit estimates will be low`, with `dropped`, at most once per 10 minutes;
- `warn` `quota-cache cannot save its OpenAI API meter; OpenAI API credit estimates may lose recent spend`, at most once per 10 minutes;
- `error` `quota-cache OpenAI API meter stopped after an internal error; OpenAI API credit estimates are incomplete until Quota Cache reloads`.

The lines about the page's saves and the files are listed in [credit settings](credit-settings.md#privacy).

## Evidence

The cost report's request and response follow OpenAI's Costs API reference as of 2026-12-18, and were checked against the live API on 2026-12-24:

- An Admin key with only **Usage API Scope** > **Read** is enough.
- The response carries the `openai-organization` header, with the same name as the organization's API responses: a chat completion and `/v1/models` both carry it too.
- `project_ids`, repeated once per project, filters as sent.
- Every day of the window comes back, days and projects without spend included.
- Usage paid from credit grants is reported at its price, so the amounts are before credits are applied.

Its tests decode responses built from the reference's fields. The meter's tests decode two records generated from CPA v8.0.77's own usage record type and JSON encoder, one success and one `credit_balance_exhausted` refusal, and check that every field read is in them and that nothing else they carry leaves the record. CPA's `openai-compatibility` executor records the upstream response headers for a success, an HTTP error, a stream, an image request and a compaction, and hands them to usage plugins unchanged. The forms of the header's value come from responses others captured and published, and the prices, the credit and the refusal from OpenAI's own pages.
