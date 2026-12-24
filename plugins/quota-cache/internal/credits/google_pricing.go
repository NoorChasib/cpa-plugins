package credits

import (
	"errors"
	"fmt"
	"math/big"
	"sort"
	"strings"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/client"
)

// The Gemini price table's provenance, emitted in the Google credit document.
const (
	googlePricingAsOf = "2026-12-24"
	// googlePricingSource is the Gemini Developer API's pricing page. It is
	// now served at https://aistudio.google.com/docs/pricing, to which it
	// redirects.
	googlePricingSource = "https://ai.google.dev/gemini-api/docs/pricing"
	// googlePricingCacheWrites is the cache-write rate every Google amount
	// uses. Gemini 4's implicit cache writes have a default 5-minute TTL and,
	// from 2027-01-12, cost 1.25x the tier's input rate; every other write is
	// billed at the input rate. CPA's Gemini records seldom report a write at
	// all. With one rate there is no cache-write difference to report.
	googlePricingCacheWrites = "5m"
)

// googlePriceRow is one row of the Gemini Developer API's pricing page on
// googlePricingAsOf, Paid tier, in US dollars per million tokens, as the page
// prints it. input is the text, image and video rate, output includes thinking,
// and cached is the context-cache read rate. write is "" for every model the
// page prints no write rate for, whose writes are billed at the input rate.
type googlePriceRow struct {
	// model is the canonical id googleCanonicalModel reduces a request's
	// model to.
	model string
	// tier is the meter's service tier the row prices: "" (Standard),
	// client.MeterTierFlex or client.MeterTierPriority.
	tier string
	// prompt is "" for every model the page prices at one rate whatever the
	// prompt size, and for the short prompts of one it prices by size, at most
	// 200,000 tokens; client.MeterPromptOver200K for the long ones.
	prompt string
	// from, when set, is the first UTC day the row prices, "2027-01-01": the
	// meter's day buckets from 00:00 UTC that day on are priced at it instead
	// of the undated row of the same model, tier and prompt.
	from                         string
	input, cached, write, output string
}

// over200K is the prompt class of the table's long-prompt rows.
const over200K = client.MeterPromptOver200K

// googlePriceTable is the pricing page on 2026-12-24, Standard, Flex and
// Priority, the tiers a request through CPA can be served at. Batch is left
// out, since the Batch API does not pass through CPA; so is the Contributor
// tier, which is invite-only and printed for two models alone. So are image,
// video, audio, live, speech, embedding and other models whose usage is not
// text generation: their usage is listed unpriced, as is every model the page
// does not print, gemini-2.5-pro and gemini-2.5-flash among them, though the
// models page says their requests are now served by other models. The page
// prints audio input at a higher rate for some models, which the meter cannot
// tell apart, so audio is priced at the text rate and understated.
//
// The page dates three changes: gemini-3.6-flash, gemini-3.8-flash and
// gemini-robotics-er-2-preview are printed "through December 31, 2026" and
// "starting January 1, 2027", the undated rows and the rows from 2027-01-01;
// and "Starting January 12, 2027, cache writes on all Gemini 4 models cost
// 1.25x your service tier's base input rate", the Gemini 4 rows from
// 2027-01-12, derived. Before that, the caching page says "Cache writes have
// no surcharge today", so the undated Gemini 4 rows bill writes at the input
// rate. The page names no time zone for either date, and the meter's days are
// UTC.
var googlePriceTable = []googlePriceRow{
	// Gemini 4, implicit caching only. The 1.25x writes from 2027-01-12 are
	// below. gemini-helium is one of them: the caching page lists it with
	// Gemini 4's 95% discount, and Google displays the id gemini-4-helium as
	// "Gemini 4 Helium". The API answers a request for gemini-4-helium as
	// gemini-helium, the id the page prints.
	{model: "gemini-4-carbon", input: "4.00", cached: "0.20", output: "20.00"},
	{model: "gemini-4-carbon", tier: client.MeterTierFlex, input: "2.00", cached: "0.10", output: "10.00"},
	{model: "gemini-4-carbon", tier: client.MeterTierPriority, input: "7.20", cached: "0.36", output: "36.00"},
	{model: "gemini-4-neon", input: "3.00", cached: "0.15", output: "15.00"},
	{model: "gemini-4-neon", tier: client.MeterTierFlex, input: "1.50", cached: "0.075", output: "7.50"},
	{model: "gemini-4-neon", tier: client.MeterTierPriority, input: "5.40", cached: "0.27", output: "27.00"},
	{model: "gemini-4-hydrogen", input: "1.50", cached: "0.075", output: "7.50"},
	{model: "gemini-4-hydrogen", tier: client.MeterTierFlex, input: "0.75", cached: "0.0375", output: "3.75"},
	{model: "gemini-4-hydrogen", tier: client.MeterTierPriority, input: "2.70", cached: "0.135", output: "13.50"},
	{model: "gemini-helium", input: "1.50", cached: "0.075", output: "7.50"},
	{model: "gemini-helium", tier: client.MeterTierFlex, input: "0.75", cached: "0.0375", output: "3.75"},
	{model: "gemini-helium", tier: client.MeterTierPriority, input: "2.70", cached: "0.135", output: "13.50"},

	// Gemini 3.8 and 3.6 Flash, through 2026-12-31; from 2027-01-01 below.
	{model: "gemini-3.8-flash", input: "0.75", cached: "0.075", output: "3.75"},
	{model: "gemini-3.8-flash", tier: client.MeterTierFlex, input: "0.375", cached: "0.0375", output: "1.875"},
	{model: "gemini-3.8-flash", tier: client.MeterTierPriority, input: "1.35", cached: "0.135", output: "6.75"},
	{model: "gemini-3.6-flash", input: "0.75", cached: "0.075", output: "3.75"},
	{model: "gemini-3.6-flash", tier: client.MeterTierFlex, input: "0.375", cached: "0.0375", output: "1.875"},
	{model: "gemini-3.6-flash", tier: client.MeterTierPriority, input: "1.35", cached: "0.135", output: "6.75"},

	// The page prints 0.02 for Flex's cached rate, half of Standard's 0.03
	// being 0.015; it is kept as printed.
	{model: "gemini-3.5-flash-lite", input: "0.30", cached: "0.03", output: "2.50"},
	{model: "gemini-3.5-flash-lite", tier: client.MeterTierFlex, input: "0.15", cached: "0.02", output: "1.25"},
	{model: "gemini-3.5-flash-lite", tier: client.MeterTierPriority, input: "0.54", cached: "0.05", output: "4.50"},

	// Gemini 3.1 Pro Preview, by prompt size. Its Custom Tools endpoint is
	// priced "Same as Gemini 3.1 Pro Preview pricing". On Flex, cache hits are
	// billed at the Standard cached rate, as the page prints them.
	{model: "gemini-3.1-pro-preview", input: "2.00", cached: "0.20", output: "12.00"},
	{model: "gemini-3.1-pro-preview", prompt: over200K, input: "4.00", cached: "0.40", output: "18.00"},
	{model: "gemini-3.1-pro-preview", tier: client.MeterTierFlex, input: "1.00", cached: "0.20", output: "6.00"},
	{model: "gemini-3.1-pro-preview", tier: client.MeterTierFlex, prompt: over200K, input: "2.00", cached: "0.40", output: "9.00"},
	{model: "gemini-3.1-pro-preview", tier: client.MeterTierPriority, input: "3.60", cached: "0.36", output: "21.60"},
	{model: "gemini-3.1-pro-preview", tier: client.MeterTierPriority, prompt: over200K, input: "7.20", cached: "0.72", output: "32.40"},
	{model: "gemini-3.1-pro-preview-customtools", input: "2.00", cached: "0.20", output: "12.00"},
	{model: "gemini-3.1-pro-preview-customtools", prompt: over200K, input: "4.00", cached: "0.40", output: "18.00"},
	{model: "gemini-3.1-pro-preview-customtools", tier: client.MeterTierFlex, input: "1.00", cached: "0.20", output: "6.00"},
	{model: "gemini-3.1-pro-preview-customtools", tier: client.MeterTierFlex, prompt: over200K, input: "2.00", cached: "0.40", output: "9.00"},
	{model: "gemini-3.1-pro-preview-customtools", tier: client.MeterTierPriority, input: "3.60", cached: "0.36", output: "21.60"},
	{model: "gemini-3.1-pro-preview-customtools", tier: client.MeterTierPriority, prompt: over200K, input: "7.20", cached: "0.72", output: "32.40"},

	{model: "gemini-3.1-flash-lite", input: "0.25", cached: "0.025", output: "1.50"},
	{model: "gemini-3.1-flash-lite", tier: client.MeterTierFlex, input: "0.125", cached: "0.0125", output: "0.75"},
	{model: "gemini-3.1-flash-lite", tier: client.MeterTierPriority, input: "0.45", cached: "0.045", output: "2.70"},
	{model: "gemini-3-flash-preview", input: "0.50", cached: "0.05", output: "3.00"},
	{model: "gemini-3-flash-preview", tier: client.MeterTierFlex, input: "0.25", cached: "0.05", output: "1.50"},
	{model: "gemini-3-flash-preview", tier: client.MeterTierPriority, input: "0.90", cached: "0.09", output: "5.40"},
	{model: "gemini-2.5-flash-lite", input: "0.10", cached: "0.01", output: "0.40"},
	{model: "gemini-2.5-flash-lite", tier: client.MeterTierFlex, input: "0.05", cached: "0.01", output: "0.20"},
	{model: "gemini-2.5-flash-lite", tier: client.MeterTierPriority, input: "0.18", cached: "0.018", output: "0.72"},

	// Standard only.
	{model: "gemini-robotics-er-2-preview", input: "1.00", cached: "0.10", output: "5.00"},

	// From 2027-01-01, every price of these three doubles.
	{model: "gemini-3.8-flash", from: "2027-01-01", input: "1.50", cached: "0.15", output: "7.50"},
	{model: "gemini-3.8-flash", tier: client.MeterTierFlex, from: "2027-01-01", input: "0.75", cached: "0.075", output: "3.75"},
	{model: "gemini-3.8-flash", tier: client.MeterTierPriority, from: "2027-01-01", input: "2.70", cached: "0.27", output: "13.50"},
	{model: "gemini-3.6-flash", from: "2027-01-01", input: "1.50", cached: "0.15", output: "7.50"},
	{model: "gemini-3.6-flash", tier: client.MeterTierFlex, from: "2027-01-01", input: "0.75", cached: "0.075", output: "3.75"},
	{model: "gemini-3.6-flash", tier: client.MeterTierPriority, from: "2027-01-01", input: "2.70", cached: "0.27", output: "13.50"},
	{model: "gemini-robotics-er-2-preview", from: "2027-01-01", input: "2.00", cached: "0.20", output: "10.00"},

	// Gemini 4 from 2027-01-12, derived: the page prints the rule, not the
	// figure, so each write cell is 1.25x the tier's input cell.
	{model: "gemini-4-carbon", from: "2027-01-12", input: "4.00", cached: "0.20", write: "5.00", output: "20.00"},
	{model: "gemini-4-carbon", tier: client.MeterTierFlex, from: "2027-01-12", input: "2.00", cached: "0.10", write: "2.50", output: "10.00"},
	{model: "gemini-4-carbon", tier: client.MeterTierPriority, from: "2027-01-12", input: "7.20", cached: "0.36", write: "9.00", output: "36.00"},
	{model: "gemini-4-neon", from: "2027-01-12", input: "3.00", cached: "0.15", write: "3.75", output: "15.00"},
	{model: "gemini-4-neon", tier: client.MeterTierFlex, from: "2027-01-12", input: "1.50", cached: "0.075", write: "1.875", output: "7.50"},
	{model: "gemini-4-neon", tier: client.MeterTierPriority, from: "2027-01-12", input: "5.40", cached: "0.27", write: "6.75", output: "27.00"},
	{model: "gemini-4-hydrogen", from: "2027-01-12", input: "1.50", cached: "0.075", write: "1.875", output: "7.50"},
	{model: "gemini-4-hydrogen", tier: client.MeterTierFlex, from: "2027-01-12", input: "0.75", cached: "0.0375", write: "0.9375", output: "3.75"},
	{model: "gemini-4-hydrogen", tier: client.MeterTierPriority, from: "2027-01-12", input: "2.70", cached: "0.135", write: "3.375", output: "13.50"},
	{model: "gemini-helium", from: "2027-01-12", input: "1.50", cached: "0.075", write: "1.875", output: "7.50"},
	{model: "gemini-helium", tier: client.MeterTierFlex, from: "2027-01-12", input: "0.75", cached: "0.0375", write: "0.9375", output: "3.75"},
	{model: "gemini-helium", tier: client.MeterTierPriority, from: "2027-01-12", input: "2.70", cached: "0.135", write: "3.375", output: "13.50"},
}

type googlePriceKey struct{ model, tier, prompt string }

// googlePrices is googlePriceTable's undated rows parsed once,
// googleDatedPrices its dated rows, oldest first for each key, and
// googlePromptSizedModels every model it prices by prompt size. A string or
// date that does not parse leaves its row out and is reported in
// googlePricesErr, which a test requires to be nil, as pricesErr is.
var googlePrices, googleDatedPrices, googlePromptSizedModels, googlePricesErr = parseGooglePrices(googlePriceTable)

func parseGooglePrices(table []googlePriceRow) (map[googlePriceKey]rates, map[googlePriceKey][]datedRates, map[string]bool, error) {
	parsed := make(map[googlePriceKey]rates, len(table))
	dated := map[googlePriceKey][]datedRates{}
	sized := map[string]bool{}
	var failed []string
	for _, row := range table {
		key := googlePriceKey{row.model, row.tier, row.prompt}
		name := fmt.Sprint(key)
		if row.from != "" {
			name += " from " + row.from
		}
		if row.prompt == over200K {
			sized[row.model] = true
		}
		from, okFrom := pricedFrom(row.from)
		input, okInput := openAIRateOf(row.input, "")
		out, okOut := openAIRateOf(row.output, "")
		read, okRead := openAIRateOf(row.cached, "")
		write, okWrite := openAIRateOf(row.write, row.input)
		if (row.from != "" && !okFrom) || !okInput || !okOut || !okRead || !okWrite {
			failed = append(failed, name)
			continue
		}
		r := rates{input: input, write5m: write, write1h: write, read: read, out: out}
		if row.from == "" {
			if _, twice := parsed[key]; twice {
				failed = append(failed, name+" twice")
			}
			parsed[key] = r
			continue
		}
		dated[key] = append(dated[key], datedRates{from: from, rates: r})
	}
	for key, rows := range dated {
		sort.Slice(rows, func(i, j int) bool { return rows[i].from.Before(rows[j].from) })
		for i := 1; i < len(rows); i++ {
			if rows[i].from.Equal(rows[i-1].from) {
				failed = append(failed, fmt.Sprint(key)+" twice from "+rows[i].from.Format(time.DateOnly))
			}
		}
		if _, undated := parsed[key]; !undated {
			failed = append(failed, fmt.Sprint(key)+" dated with no undated row")
		}
	}
	if len(failed) > 0 {
		sort.Strings(failed)
		return parsed, dated, sized, errors.New("Google price table rows do not parse: " + strings.Join(failed, ", "))
	}
	return parsed, dated, sized, nil
}

// googleCanonicalModel is the id lower-cased and trimmed, without a leading
// "models/". Nothing else is stripped: a model id is priced only when the
// table names it exactly, so a Vertex model, which the meter keeps behind
// "vertex/", never is.
func googleCanonicalModel(model string) string {
	model = strings.ToLower(strings.TrimSpace(model))
	return strings.TrimPrefix(model, "models/")
}

// googleRowOn is key's row in force on day: its newest dated row from on or
// before day, else its undated row. ok is false when it has neither.
func googleRowOn(day time.Time, key googlePriceKey) (rates, bool) {
	r, ok := googlePrices[key]
	return ratesOn(day, googleDatedPrices[key], r, ok)
}

// googleRatesOf finds the row for one usage entry on day: the entry's tier at
// its prompt class, at the rates in force that day. A model the page prices
// at one rate whatever the prompt size has only "" rows, which price a long
// prompt too; one it prices by size (googlePromptSizedModels) never falls
// back. A tier with no row for the model is unpriced, and no tier falls back
// to Standard. ok is false when unpriced.
func googleRatesOf(day time.Time, model, tier, prompt string) (rates, bool) {
	canonical := googleCanonicalModel(model)
	if r, ok := googleRowOn(day, googlePriceKey{canonical, tier, prompt}); ok {
		return r, true
	}
	if prompt == over200K && !googlePromptSizedModels[canonical] {
		return googleRowOn(day, googlePriceKey{canonical, tier, ""})
	}
	return rates{}, false
}

// googlePriceDay prices one day of usage as openAIPriceDay does, with
// googleRatesOf on day, and at1h equal to at5m: every write is priced at the
// one write rate, so there is no 1-hour difference to report. An unpriced
// entry is listed under googleUnpricedLabel, (other) included: a model name too
// long for the meter, as a Vertex one can be, reaches it only as that.
func googlePriceDay(day time.Time, usage []client.MeterUsage) costs {
	c := noCosts()
	for _, u := range usage {
		r, ok := googleRatesOf(day, u.Model, u.Tier, u.Prompt)
		if !ok {
			label := googleUnpricedLabel(u)
			c.unpriced[label] = addTokens(c.unpriced[label], tokensOf(u))
			continue
		}
		c.at5m.Add(c.at5m, tokenCost(u.Input, r.input))
		c.at5m.Add(c.at5m, tokenCost(u.Output, r.out))
		c.at5m.Add(c.at5m, tokenCost(u.CacheRead, r.read))
		c.at5m.Add(c.at5m, tokenCost(u.CacheWrite, r.write5m))
	}
	c.at1h = new(big.Rat).Set(c.at5m)
	return c
}

// googleUnpricedLabel names an unpriced entry: its meter model, then " " and
// the tier when it is not Standard ("flex", "priority", or "unknown tier").
// "vertex/gemini-2.5-pro", "gemini-robotics-er-2-preview flex",
// "gemini-3.6-flash unknown tier"; "other models" for (other). It has no
// parentheses: unpricedSentenceOf adds the token count in them.
func googleUnpricedLabel(u client.MeterUsage) string {
	model := u.Model
	if model == client.MeterOtherModel {
		model = "other models"
	}
	switch u.Tier {
	case "":
		return model
	case client.MeterTierUnknown:
		return model + " unknown tier"
	}
	return model + " " + u.Tier
}
