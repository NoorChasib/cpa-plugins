# Google Cloud credits

Google AI Pro and Ultra plans include a monthly Google Cloud credit, granted through the Google Developer Program to one Cloud Billing account: $100 a month with Google AI Ultra 20x, $40 with Ultra 5x and $10 with Pro. From 0.10.0, Quota Cache counts what the Gemini API keys you route through CPA spend on that billing account and estimates what is left of the credit, as it does for [Claude](cache-format.md#claude-api-credits) and [OpenAI](openai-credits.md) API credits. It counts the tokens of the usage records CPA hands it, prices them at the Gemini Developer API's list prices, and publishes the estimate beside its snapshot. It holds no Google key and sends Google nothing.

Every figure is an estimate. Google publishes no balance Quota Cache could read, and unlike the other two credits this one carries over from month to month, so the estimate starts from an **AI Studio reading** you enter: what AI Studio says is left of the credit, and when. Quota Cache rolls that reading forward, taking off what CPA's traffic spent and adding each monthly grant. This page says what is counted and how, how to set it up, how the grants are added, what the prices are and what the estimate leaves out, and what is kept. The files are described in [the cache format](cache-format.md#google-cloud-credits), and the page's save route in [credit settings](credit-settings.md).

## What is counted

Quota Cache counts a usage record only when it is one of these, ignoring case:

- `Provider` `gemini`, CPA's `gemini-api-key` keys, or `gemini-interactions`, its `interactions-api-key` keys, with `AuthType` `apikey`;
- `Provider` `vertex`, CPA's `vertex-api-key` keys and Vertex service accounts, with `AuthType` `apikey` or `oauth`.

Its CPA auth index must also be 16 lower-case hex digits, as CPA gives every such credential. Nothing else is counted: not an AI Studio relay (`aistudio`), not a Google AI Ultra or Antigravity login (`google-ultra`, `antigravity`), whose traffic is the plan's own quota and is not billed to a billing account, and not Claude or OpenAI traffic, which their own meters count.

No response names the billing account it was billed to. So the Google meter counts traffic per credential, by its auth index, and you assign each credential to its billing account on the page. A credential no billing account lists is noted as seen, with its requests and when it was last seen, and never counted. For a `gemini-api-key` or `interactions-api-key`, the auth index is the first 16 hex digits of a SHA-256 over the key's kind, base URL and key, and in current CPA the entry's connection-pool settings (`connection-pool`): it names the key without revealing it, and it stays the same across restarts and changes to the entry's prefix, headers or proxy. Changing the key, the base URL or the connection-pool settings gives the credential a new index, which then shows under **Seen in traffic** and must be assigned. Two entries with the same key, base URL and connection-pool settings share one auth index.

Vertex AI traffic is counted but never priced: Vertex has a price list of its own, which Quota Cache does not carry. Its usage is listed unpriced under its model with `vertex/` in front, such as `vertex/gemini-2.5-pro`, or under **other models** when that name is over 64 characters, and makes the estimate a lower bound.

## Tokens, tiers and long prompts

CPA reports a Gemini response's whole prompt as input, cached tokens included, and its thinking apart from its output; Google bills thinking as output. So for each record the meter keeps:

- **input**: the input tokens less cache reads and cache writes, and 0 when a record reports more of those than input;
- **output**: the output tokens and the thinking tokens together;
- **cache read**: as reported, the prompt's cached tokens;
- **cache write**: as reported, which CPA leaves at 0 for Gemini.

**Long prompts.** A request whose input tokens, cached included, are over 200,000 is `over_200k`. Only Gemini 3.1 Pro Preview is priced by prompt size, at its "prompts > 200k tokens" rates; every other model has one rate whatever the size. Google does not say whether cached tokens count toward the 200,000; Quota Cache counts them.

**Service tier**, the tier the request was served at, which is what Google bills: a Priority request that Google downgrades under load is billed at Standard and reported as `standard`.

| The response's tier, else its `X-Gemini-Service-Tier` header | Priced as |
| --- | --- |
| `standard`, `unspecified`, Vertex's `on_demand` | Standard |
| `flex`, `on_demand_flex` | Flex |
| `priority`, `on_demand_priority` | Priority |
| neither, and the client asked for none, `auto`, `default` or `standard` | Standard |
| neither, and the client asked for another tier | `unknown`: never priced, so the estimate is a lower bound |
| anything else | `unknown` |

**Model.** The model the response named, else the one requested, without a leading `models/`, lower-cased and kept as `client.NormalizeMeterModel` keeps Claude's.

## Setting it up

1. **Claim the credit in AI Studio.** Sign in to [AI Studio](https://aistudio.google.com) with the personal `@gmail.com` account that is your plan's primary subscriber, and select **Claim monthly credits** in the left menu. Pick a project and key, or keep **Default Gemini Project**. Select **Set up billing** to link a Cloud Billing account or create one, and on a Prepay account, which new ones are, buy at least $5 of credit. Accept the Google Developer Program terms, select **Redeem and Continue**, and leave **Auto-apply future Google Developer Program credits to this billing account** checked, so each month's grant reaches the account without a claim. Then select **Select key** to link the paid key. Claiming creates your Google Developer Program profile if you have none; credits are granted from then on, never for earlier months.
2. **Keep a Prepay balance above $0.** On a Prepay billing account, the credit pays only while the paid balance is above $0, and is spent before it. At $0, every key on the billing account stops: Gemini API requests fail with HTTP 402 until you add funds.
3. **Create a Gemini API key** on AI Studio's API keys page, in a project whose **Billing Tier** shows it is paid. A key takes its billing from its project, and a project from its billing account. A new key can answer 401 for about a minute.
4. **Add the key to CPA** as a Gemini API key: a `gemini-api-key` entry, pointed at Google's own API, `https://generativelanguage.googleapis.com`, which is CPA's default. An `interactions-api-key` entry works the same way. In CPA's version 8 configuration layout (`config-version: 8`) they are `gemini` and `interactions` under `api-keys`, each a list of groups with their keys under `keys`:

   ```yaml
   api-keys:
     gemini:
       - name: gemini
         models:   # optional
           - name: gemini-4-carbon
             alias: gemini-4-carbon
         keys:
           - api-key: AIzaSy...
   ```

   CPA's built-in model list for a Gemini API key can lack new models: v8.1.31 served none of Gemini 4 Carbon, Neon, Hydrogen or Gemini Helium. Name them under the entry's `models:`. That list replaces the built-in one for the entry, so name every model you use.
5. **Find the billing account ID.** In the Google Cloud console, open **Billing**: the ID is at the top of **Account management**, in the **Billing account ID** column of **My Billing Accounts**, and on **Billing > My Projects**. It is 18 characters, such as `010101-F0FFF0-10XX01`.
6. **Add the billing account on the page.** Open **Quota Cache** in CPA's sidebar. Under **Google billing accounts**, select **Add billing account**, give it a label, your own name for it, and paste the billing account ID, in any case.
7. **Assign the key.** Send one request through CPA with the key. **Seen in traffic** then lists its credential, its auth index shortened, with its request count and when it was last seen. Select **Assign** beside it and pick the billing account. Assign every key whose project bills to that account. A credential belongs to one billing account at most, and the billing accounts list at most 16 credentials in all.
8. **Enter the credit.** Under **Google Cloud credits**, set the **monthly credit** (Ultra 20x $100, Ultra 5x $40, Pro $10), the **grant date** (the monthly anniversary of your first claim: AI Studio's Billing page shows each grant's expiry date, a year after it was granted, on that day of the month) and an **AI Studio reading**: the promotional credit AI Studio's Billing page says is left, and when you read it. Cloud console **Billing > Credits** lists each credit with its remaining value and end date; the reading is the total left of the Developer Program's. On a billing account in another currency, enter the reading in US dollars: there, each monthly grant shows its **Percentage remaining**, so add up that share of each grant's US dollar amount. One untouched $100 grant is $100.00. Enter the reading as you take it, after every key is assigned: one entered more than 5 minutes later counts its whole hour again.

A credential assigned for the first time is counted from then; its traffic before that is not. Once a credential has been assigned, the Google meter keeps counting it, even after it is taken off, and keeps up to 40 days of its counts, all of which go to whichever billing account lists it. So a credential moved from one billing account to another brings the spend it had on the first with it, one taken off and assigned again brings what it spent in between, and the billing account it left no longer counts that spend. A reading entered before such a change was set against other credentials' spend, so it is no longer used: every billing account whose credentials a save changes, both of them when one moves, needs a new one (`needsReading`, with the reading unused for `credentialsChanged`) and has no estimate until you enter it. A rename keeps the reading. Removing a billing account and adding it again brings its monthly credit and grant date back. Its old reading stays unused, even if both edits happen in the same second. Adding an account requires a readable Google settings file when one exists, so Quota Cache can check for a retained reading. Several keys behind one billing account are added together, and the account's count is complete from when its last credential was assigned. To tell several keys apart under **Seen in traffic**, send a request through one at a time. CPA's management API also answers `GET /v0/management/gemini-api-key` with each key's `auth-index`, the key itself included, so keep that answer to yourself.

If a key assignment changes while you save a reading, Quota Cache uses commit order to decide which keys the reading covers. A later key change invalidates the earlier reading even if both saves fell in the same second. If the change is still reaching the page, the credit save can return `organizations_unavailable`. Your draft stays open. Check the latest assignments before trying again. If the Google settings file cannot be read, restore it before adding a billing account or changing its keys.

## How the credit is worked out

Google grants the credit on the monthly anniversary of the first claim, not on the 1st of the month or the plan's billing date. Each grant is valid for 12 months, grants stack month to month, and the earliest to expire is spent first. So an unspent credit carries over, and the balance holds at most 12 grants. With equal grants spent oldest first, a grant expires unspent only when more than 11 grants' worth is left at the next grant, as the grant from 12 months before expires, and then exactly the part above 11 grants' worth expires. Capping the balance after each grant at 12 grants' worth takes off exactly that part, so while every grant the balance holds is the monthly credit entered, rolling a reading forward is exact. For 12 months after a plan change it is not ([what the estimate leaves out](#what-the-estimate-leaves-out)). From the reading, for each grant instant after it, 00:00 UTC on the grant day each month, up to now:

```text
balance = max(0, balance - spend since the last instant)   spend past it is overage
balance = min(balance + monthly credit, 12 x monthly credit)
left    = max(0, balance - spend since the last grant)
```

- **left** is the balance now.
- **available** is the balance right after the latest grant since the reading, or the reading itself when no grant has come since. **used** is available less left, and the bar and level are left over available. With $0.00 available, nothing is left and the level is critical.
- **overage** is spend past the balance, which Google bills to the billing account. While nothing is left, the account says **Spend is $4.50 past the credit**. The overage is everything spent past the balance since the reading, so it stays after a later grant adds to what is left; the account then says **Spend went $4.50 past the credit before a later grant**, and its bar and level are of what is left.
- **spent** is everything counted since the reading.

A reading is required: without one the account needs settings (`needsReading`). It is used while it is at most 40 days old, as long as the meter keeps its day, and while the billing account's credentials are the ones it was entered for. A reading is never before a refill: every later grant is added to it. A reading taken on a grant day is flagged, since Google does not say at what time of day a grant arrives: if AI Studio did not show that day's grant yet, enter a new reading once it does. Without a monthly credit or a grant date no grant is added, and the account asks for them. A monthly credit of $0 adds none either.

Each segment's spend is the meter's UTC days in it, each priced at the rates in force that day; the reading's own day counts only what came after the reading, as for the other credits. A reading entered within 5 minutes of taking it counts only what comes after it, to within those minutes and the meter's last save; an older one counts its whole hour again, since the meter's smallest bucket is a UTC hour. A credential's day buckets are added up with its billing account's other credentials'.

**When the baseline is incomplete.** The settings file keeps up to 16 combinations of model, prompt size and tier for the entire billing account at the time of a reading. Each key can have up to 16 in the meter. Combining several keys can exceed the settings limit even when none did on its own. The file groups excess usage under `(other)`. Subtracting that group without its original prices could count earlier spend twice. Quota Cache keeps the reading and withholds the estimate (`baselineIncomplete`) when the saved data could have been grouped this way. Enter a fresh AI Studio reading soon after the next UTC midnight, before many different models have been used.

**Running out.** When the credit is spent, Google bills the billing account without a word, so nothing in CPA's traffic says the credit ran out: the estimate's left reaching $0 and its overage are the signs. On a Prepay account, when the paid balance reaches $0, Google answers every request on the billing account with HTTP 402 and pauses the credit until you add funds. A 402 on any of the account's credentials after the reading, with no success since on any of them, shows **Google refused a request with 402 Payment Required: this billing account's Prepay balance is $0** (`prepayEmpty`). The credit itself is not spent by it, so left is unchanged and the account is not shown as out. CPA cools a credential down for 30 minutes after a 402, unless cooling is disabled in CPA's configuration (`disable-cooling`), so the next requests may go to other credentials.

**The pool** adds up the counted billing accounts: monthly credits, available, used, left and overage, with left over available as its bar. Its next refill is the soonest next grant among them that adds anything: each account's monthly credit, or what is left of 12 grants' worth when that is less. There is no time at which the pool is full again.

## Prices

Quota Cache prices the tokens itself, from a table of the Gemini Developer API's [pricing page](https://ai.google.dev/gemini-api/docs/pricing), now served at [aistudio.google.com/docs/pricing](https://aistudio.google.com/docs/pricing), as of 2026-12-24, Paid tier, in US dollars per million tokens: Standard, Flex and Priority for Gemini 4 Carbon, Neon and Hydrogen, Gemini Helium, Gemini 3.8 and 3.6 Flash, 3.5 Flash-Lite, 3.1 Pro Preview and its Custom Tools endpoint, 3.1 Flash-Lite, 3 Flash Preview, 2.5 Flash-Lite, and Robotics-ER 2 Preview, which has Standard only. The credit state names that date and page. Each UTC day of the meter is priced at the rates in force that day.

- **Gemini 3.8 Flash, 3.6 Flash and Robotics-ER 2 Preview** double every price on 2027-01-01: the page prints them "through December 31, 2026" and "starting January 1, 2027".
- **Gemini Helium** (`gemini-helium`) is a Gemini 4 model: Google's caching page lists it with Gemini 4's 95% discount, and calls the id `gemini-4-helium` "Gemini 4 Helium". The API answers a request for `gemini-4-helium` as `gemini-helium`, the id the meter keeps and the table prices.
- **Gemini 4 cache writes**, Gemini Helium's included, cost 1.25x the tier's input rate from 2027-01-12, as the page says; it prints the rule, not the figures, so the table takes each write rate from the input. Before then, writes have no surcharge and are priced at the input rate. CPA reports no cache writes for Gemini, though, so a write is counted as input: from 2027-01-12 the surcharge is left out.
- **A model the page prices with no write rate** is priced at the input rate for its writes.
- **Gemini 3.1 Pro Preview** is priced by prompt size, and a long prompt never falls back to the short rates. On Flex, its cache hits are billed at the Standard cached rate, as the page prints them. Gemini 3.5 Flash-Lite's Flex cached rate is kept as the page prints it, $0.02.
- **Not in the table**: Batch, since the Batch API does not pass through CPA; the Contributor tier, which is invite-only; image, video, audio, live, speech, embedding and other models whose usage is not text generation; every model the page does not print, such as gemini-2.5-pro and gemini-2.5-flash, though the models page says their requests are now served by other models; and every Vertex model. Their usage is listed unpriced, by model and tier, such as `gemini-3.6-flash unknown tier`, and makes the estimate a lower bound. A model id is matched exactly, so a dated or other variant of a model in the table is unpriced too.

The table needs a Quota Cache release to change. A change the page announces with its date, like the two above, is in the table ahead of time. The page names no time zone for either date; the meter's days are UTC.

## What the estimate leaves out

The credit belongs to the billing account, not to CPA. The meter sees only the tokens of the requests that pass through CPA on the credentials you assigned. So:

- **Not counted at all**: anything else the billing account pays for. That includes the AI Studio Playground and Build mode with a paid key, other projects and keys on the same billing account, other Google Cloud and Google Maps Platform services, which the credit also pays for, and Vertex traffic, which is counted but not priced. Use a billing account for CPA alone, or enter readings often.
- **Not priced**: grounding with Google Search or Google Maps, billed per request past the free allowance; explicit context-cache storage, billed per hour; and the models above.
- **Understated**:
  - audio input, priced at the text rate though the page prices it higher for some models;
  - Gemini 4 cache writes from 2027-01-12, priced at the input rate;
  - an Interactions or Vertex stream the client cancels: CPA records no tokens for it, though Google bills what it delivered;
  - a request whose tier is unknown, which is left unpriced.
- **Overstated**: a response Google does not bill, or bills only in part, still counts what CPA reports. Google does not bill HTTP errors, a blocked prompt, or the output of a response stopped for safety, and a 200 answer that is not billed can still report token counts.
- **Assumed**: each grant arrives at 00:00 UTC on the grant day, every grant the balance holds is the monthly credit entered, and every amount is in US dollars. After a grant claimed by hand, enter a new reading. A plan change changes the grant, and for up to 12 months the balance still holds grants of the old amount, which a new reading does not fix: at each grant, after a downgrade, a balance above 12 times the new monthly credit is cut to that, though Google expires only the grant from 12 months before, so left reads low; after an upgrade, an older, smaller grant that expires unspent is not taken off, so left reads high. So after a plan change, set the new monthly credit, and for the next 12 months enter an AI Studio reading after each grant. On a billing account in another currency, enter each reading in US dollars ([setting it up](#setting-it-up)). Google converts the grant at the exchange rate of the claim, and usage at a rate of its own, so left drifts with the exchange rate until the next reading.

Google does not say for certain that the credit covers every Gemini API model and tier: its benefits FAQ names the Gemini API, while the Discount Exclusions page it points to lists Generative AI. The **Scope** column of Cloud console **Billing > Credits** says what a grant covers. An AI Studio reading corrects all of this up to the time it was taken.

## Files

The Google Cloud credit keeps four files of its own beside the snapshot, with the same schemas as Claude's: `snapshot.google-meter.json`, `snapshot.google-organizations.json`, `snapshot.google-settings.json` and `snapshot.google-credits.json`. The organizations file also lists each billing account's credentials. No Claude or OpenAI file changes, and `snapshot.json` lists no billing account. The organizations and settings files are operator data and must move with `cache-path`. [The cache format](cache-format.md#google-cloud-credits) describes them.

The Google meter runs whenever Quota Cache's cache runs, with or without a billing account listed, and writes no file until it has seen a credential: an install that serves no Gemini API-key or Vertex traffic writes no Google file at all, and one that lists no billing account publishes no Google credit state.

## Rollback

Quota Cache 0.9.0 and older never open the four Google files and leave them in place. Returning to 0.10.0, the Google meter carries on from its file, with the time in between as a gap, and every billing account, credential and value entered on the page applies again. Enter a new AI Studio reading if the gap matters.

## Privacy

For a `gemini-api-key`, `interactions-api-key` or `vertex-api-key` credential, CPA's usage record carries the raw upstream key in `Source` and the client's key in `APIKey`, and a failure's body is Google's text. The Google meter has no field for any of them, or for the record's `AuthID`, `BaseURL`, alias or session, so none is ever read into memory. It reads the provider only to compare it with `gemini`, `gemini-interactions` and `vertex`, and keeps only:

- CPA's auth index, as the credential's name;
- the model;
- the service tier;
- the token counts;
- the times;
- whether a failure was a 402 or a client cancellation, from its status alone.

The Google organizations, settings and credit state files hold labels, billing account IDs, auth indexes, amounts, dates and token counts. No key, auth ID, email or credential name is in any of them. A billing account ID is not a secret, but it names your billing account.

The Google meter writes these lines to CPA's log and no others, none naming a credential, billing account, model, label or amount:

- `info` `quota-cache Google meter counting Gemini API-key traffic`, with `organizations`, the number of credentials assigned, when it starts;
- `warn` `quota-cache could not read its Google meter file and starts counting again`;
- `warn` `quota-cache Google meter is dropping usage records; Google Cloud credit estimates will be low`, with `dropped`, at most once per 10 minutes;
- `warn` `quota-cache cannot save its Google meter; Google Cloud credit estimates may lose recent spend`, at most once per 10 minutes;
- `error` `quota-cache Google meter stopped after an internal error; Google Cloud credit estimates are incomplete until Quota Cache reloads`.

The lines about the page's saves and the files are listed in [credit settings](credit-settings.md#privacy).

## Evidence

A live `generateContent` answer from the Gemini Developer API, on 2026-12-24, carried `usageMetadata.serviceTier` `standard`, the `x-gemini-service-tier` header, `thoughtsTokenCount` apart from `candidatesTokenCount`, and a `modelVersion` equal to the model id. The meter's tests decode six records generated by CPA v8.1.30's own Gemini, Interactions and Vertex executors, with an in-process transport answering in Google's documented shapes and fake keys, captured through CPA's plugin host and its JSON encoder: a generateContent success with thinking and cached tokens, a 402, an Interactions success, a Vertex success, a stream and a stream the client cancelled. They check that every field read is in them and that nothing else they carry leaves the record. CPA's source gives the token mapping: input is the prompt and tool-use prompt, cached tokens included; output is the candidates; thinking is apart. Google's own pages give the prices, read on 2026-12-24, and, read on 2026-12-18, the credit and its grants (developers.google.com/profile/help/benefits, the Google Developer Program FAQ, AI Studio's Google AI plans and billing pages), the 402 and the billing account ID's form (Cloud Billing's "find your billing account ID").
