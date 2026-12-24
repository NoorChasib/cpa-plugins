package credits

import (
	"maps"
	"math/big"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/client"
)

// Every cell of the Gemini table parses, every dated row's date too, and
// every dated row has an undated row it takes over from: a price that failed
// to parse would leave its model unpriced without a word.
func TestEveryGooglePriceParses(t *testing.T) {
	if googlePricesErr != nil {
		t.Fatal(googlePricesErr)
	}
	dated := 0
	for _, rows := range googleDatedPrices {
		dated += len(rows)
	}
	if len(googlePrices)+dated != len(googlePriceTable) {
		t.Fatalf("%d rows parsed, %d of them dated, from %d", len(googlePrices)+dated, dated, len(googlePriceTable))
	}
	for _, row := range googlePriceTable {
		if row.input == "" || row.output == "" || row.cached == "" {
			t.Errorf("%+v: every row prints input, output and cached input", row)
		}
	}
	for _, table := range [][]googlePriceRow{
		{{model: "x", input: "1e3", cached: "1", output: "1"}},
		{{model: "x", input: "1", cached: "1"}},
		{{model: "x", input: "1", output: "1"}},
		{{model: "x", input: "1", cached: "1", write: "-", output: "1"}},
		{{model: "x", input: "1", cached: "1", output: "1"}, {model: "x", input: "2", cached: "2", output: "2"}},
		{{model: "x", from: "2027-1-1", input: "1", cached: "1", output: "1"}},
		{{model: "x", from: "2027-01-01", input: "1", cached: "1", output: "1"}},
		{{model: "x", input: "1", cached: "1", output: "1"}, {model: "x", from: "2027-01-01", input: "1", cached: "1", output: "1"},
			{model: "x", from: "2027-01-01", input: "2", cached: "2", output: "2"}},
	} {
		if _, _, _, err := parseGooglePrices(table); err == nil {
			t.Errorf("%+v parsed", table)
		}
	}
}

// The table's rows as the Gemini Developer API's pricing page read on
// 2026-12-24, Paid tier, row by row: input (text, image and video), output
// (thinking included), cached input, and the cache write, which only the
// Gemini 4 rows from 2027-01-12 print, as 1.25x their input. A dated row is
// keyed by its first day.
func TestGooglePriceTableMatchesThePricingPage(t *testing.T) {
	type key struct{ model, tier, prompt, from string }
	type row = [4]string // input, output, cached input, write
	flex, priority := client.MeterTierFlex, client.MeterTierPriority
	want := map[key]row{
		{"gemini-4-carbon", "", "", ""}:             {"4.00", "20.00", "0.20", ""},
		{"gemini-4-carbon", flex, "", ""}:           {"2.00", "10.00", "0.10", ""},
		{"gemini-4-carbon", priority, "", ""}:       {"7.20", "36.00", "0.36", ""},
		{"gemini-4-carbon", "", "", "2027-01-12"}:   {"4.00", "20.00", "0.20", "5.00"},
		{"gemini-4-carbon", flex, "", "2027-01-12"}: {"2.00", "10.00", "0.10", "2.50"},
		{"gemini-4-carbon", priority, "", "2027-01-12"}: {
			"7.20", "36.00", "0.36", "9.00"},
		{"gemini-4-neon", "", "", ""}:                 {"3.00", "15.00", "0.15", ""},
		{"gemini-4-neon", flex, "", ""}:               {"1.50", "7.50", "0.075", ""},
		{"gemini-4-neon", priority, "", ""}:           {"5.40", "27.00", "0.27", ""},
		{"gemini-4-neon", "", "", "2027-01-12"}:       {"3.00", "15.00", "0.15", "3.75"},
		{"gemini-4-neon", flex, "", "2027-01-12"}:     {"1.50", "7.50", "0.075", "1.875"},
		{"gemini-4-neon", priority, "", "2027-01-12"}: {"5.40", "27.00", "0.27", "6.75"},
		{"gemini-4-hydrogen", "", "", ""}:             {"1.50", "7.50", "0.075", ""},
		{"gemini-4-hydrogen", flex, "", ""}:           {"0.75", "3.75", "0.0375", ""},
		{"gemini-4-hydrogen", priority, "", ""}:       {"2.70", "13.50", "0.135", ""},
		{"gemini-4-hydrogen", "", "", "2027-01-12"}:   {"1.50", "7.50", "0.075", "1.875"},
		{"gemini-4-hydrogen", flex, "", "2027-01-12"}: {"0.75", "3.75", "0.0375", "0.9375"},
		{"gemini-4-hydrogen", priority, "", "2027-01-12"}: {
			"2.70", "13.50", "0.135", "3.375"},
		{"gemini-helium", "", "", ""}:                      {"1.50", "7.50", "0.075", ""},
		{"gemini-helium", flex, "", ""}:                    {"0.75", "3.75", "0.0375", ""},
		{"gemini-helium", priority, "", ""}:                {"2.70", "13.50", "0.135", ""},
		{"gemini-helium", "", "", "2027-01-12"}:            {"1.50", "7.50", "0.075", "1.875"},
		{"gemini-helium", flex, "", "2027-01-12"}:          {"0.75", "3.75", "0.0375", "0.9375"},
		{"gemini-helium", priority, "", "2027-01-12"}:      {"2.70", "13.50", "0.135", "3.375"},
		{"gemini-3.8-flash", "", "", ""}:                   {"0.75", "3.75", "0.075", ""},
		{"gemini-3.8-flash", flex, "", ""}:                 {"0.375", "1.875", "0.0375", ""},
		{"gemini-3.8-flash", priority, "", ""}:             {"1.35", "6.75", "0.135", ""},
		{"gemini-3.8-flash", "", "", "2027-01-01"}:         {"1.50", "7.50", "0.15", ""},
		{"gemini-3.8-flash", flex, "", "2027-01-01"}:       {"0.75", "3.75", "0.075", ""},
		{"gemini-3.8-flash", priority, "", "2027-01-01"}:   {"2.70", "13.50", "0.27", ""},
		{"gemini-3.6-flash", "", "", ""}:                   {"0.75", "3.75", "0.075", ""},
		{"gemini-3.6-flash", flex, "", ""}:                 {"0.375", "1.875", "0.0375", ""},
		{"gemini-3.6-flash", priority, "", ""}:             {"1.35", "6.75", "0.135", ""},
		{"gemini-3.6-flash", "", "", "2027-01-01"}:         {"1.50", "7.50", "0.15", ""},
		{"gemini-3.6-flash", flex, "", "2027-01-01"}:       {"0.75", "3.75", "0.075", ""},
		{"gemini-3.6-flash", priority, "", "2027-01-01"}:   {"2.70", "13.50", "0.27", ""},
		{"gemini-3.5-flash-lite", "", "", ""}:              {"0.30", "2.50", "0.03", ""},
		{"gemini-3.5-flash-lite", flex, "", ""}:            {"0.15", "1.25", "0.02", ""},
		{"gemini-3.5-flash-lite", priority, "", ""}:        {"0.54", "4.50", "0.05", ""},
		{"gemini-3.1-pro-preview", "", "", ""}:             {"2.00", "12.00", "0.20", ""},
		{"gemini-3.1-pro-preview", "", over200K, ""}:       {"4.00", "18.00", "0.40", ""},
		{"gemini-3.1-pro-preview", flex, "", ""}:           {"1.00", "6.00", "0.20", ""},
		{"gemini-3.1-pro-preview", flex, over200K, ""}:     {"2.00", "9.00", "0.40", ""},
		{"gemini-3.1-pro-preview", priority, "", ""}:       {"3.60", "21.60", "0.36", ""},
		{"gemini-3.1-pro-preview", priority, over200K, ""}: {"7.20", "32.40", "0.72", ""},
		{"gemini-3.1-pro-preview-customtools", "", "", ""}: {"2.00", "12.00", "0.20", ""},
		{"gemini-3.1-pro-preview-customtools", "", over200K, ""}: {
			"4.00", "18.00", "0.40", ""},
		{"gemini-3.1-pro-preview-customtools", flex, "", ""}: {"1.00", "6.00", "0.20", ""},
		{"gemini-3.1-pro-preview-customtools", flex, over200K, ""}: {
			"2.00", "9.00", "0.40", ""},
		{"gemini-3.1-pro-preview-customtools", priority, "", ""}: {
			"3.60", "21.60", "0.36", ""},
		{"gemini-3.1-pro-preview-customtools", priority, over200K, ""}: {
			"7.20", "32.40", "0.72", ""},
		{"gemini-3.1-flash-lite", "", "", ""}:                  {"0.25", "1.50", "0.025", ""},
		{"gemini-3.1-flash-lite", flex, "", ""}:                {"0.125", "0.75", "0.0125", ""},
		{"gemini-3.1-flash-lite", priority, "", ""}:            {"0.45", "2.70", "0.045", ""},
		{"gemini-3-flash-preview", "", "", ""}:                 {"0.50", "3.00", "0.05", ""},
		{"gemini-3-flash-preview", flex, "", ""}:               {"0.25", "1.50", "0.05", ""},
		{"gemini-3-flash-preview", priority, "", ""}:           {"0.90", "5.40", "0.09", ""},
		{"gemini-2.5-flash-lite", "", "", ""}:                  {"0.10", "0.40", "0.01", ""},
		{"gemini-2.5-flash-lite", flex, "", ""}:                {"0.05", "0.20", "0.01", ""},
		{"gemini-2.5-flash-lite", priority, "", ""}:            {"0.18", "0.72", "0.018", ""},
		{"gemini-robotics-er-2-preview", "", "", ""}:           {"1.00", "5.00", "0.10", ""},
		{"gemini-robotics-er-2-preview", "", "", "2027-01-01"}: {"2.00", "10.00", "0.20", ""},
	}
	got := map[key]row{}
	for _, r := range googlePriceTable {
		k := key{r.model, r.tier, r.prompt, r.from}
		if _, twice := got[k]; twice {
			t.Errorf("%v is in the table twice", k)
		}
		got[k] = row{r.input, r.output, r.cached, r.write}
	}
	if !maps.Equal(got, want) {
		for k, w := range want {
			if g, ok := got[k]; !ok || g != w {
				t.Errorf("%v: %v, want %v", k, g, w)
			}
		}
		for k := range got {
			if _, ok := want[k]; !ok {
				t.Errorf("%v is not on the page", k)
			}
		}
	}
	// Gemini 4's derived writes are exactly 1.25x the tier's input.
	for k, r := range got {
		if r[3] == "" {
			continue
		}
		input, _ := amountOf(r[0])
		write, _ := amountOf(r[3])
		if new(big.Rat).Mul(input, big.NewRat(5, 4)).Cmp(write) != 0 || k.from != "2027-01-12" {
			t.Errorf("%v: write %s is not 1.25x input %s from 2027-01-12", k, r[3], r[0])
		}
	}
}

// googleTableDay is the day the Gemini table was read.
var googleTableDay = time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)

// One million of each kind of token, priced on a day: the rows in force,
// writes at the input rate where the page prints none, a model priced by
// prompt size never falling back, one priced flat taking a long prompt at
// its one rate, and everything else unpriced, Vertex, a tier the table has no
// row for and an unknown tier included.
func TestGoogleLookup(t *testing.T) {
	million := uint64(1_000_000)
	every := func(model, tier, prompt string) client.MeterUsage {
		return client.MeterUsage{Model: model, Tier: tier, Prompt: prompt, Input: million, Output: million, CacheRead: million, CacheWrite: million}
	}
	for _, tc := range []struct {
		name     string
		day      time.Time
		usage    client.MeterUsage
		want     string
		unpriced string
	}{
		// $0.75 + $3.75 + $0.075 + a write at the input rate, $0.75.
		{"3.6 Flash Standard", googleTableDay, every("gemini-3.6-flash", "", ""), "$5.33", ""},
		{"3.6 Flash, a long prompt at its one rate", googleTableDay, every("gemini-3.6-flash", "", over200K), "$5.33", ""},
		{"3.1 Pro, a short prompt", googleTableDay, every("gemini-3.1-pro-preview", "", ""), "$16.20", ""},
		{"3.1 Pro, a long prompt", googleTableDay, every("gemini-3.1-pro-preview", "", over200K), "$26.40", ""},
		{"3.1 Pro Priority, a long prompt", googleTableDay, every("gemini-3.1-pro-preview", client.MeterTierPriority, over200K), "$47.52", ""},
		{"Custom Tools, as 3.1 Pro", googleTableDay, every("gemini-3.1-pro-preview-customtools", client.MeterTierFlex, ""), "$8.20", ""},
		{"a models/ prefix", googleTableDay, every("models/gemini-3.6-flash", "", ""), "$5.33", ""},
		// $4.00 + $20.00 + $0.20 + a write at the input rate before Jan 12.
		{"Carbon before the write surcharge", googleTableDay, every("gemini-4-carbon", "", ""), "$28.20", ""},
		{"Robotics-ER Standard", googleTableDay, every("gemini-robotics-er-2-preview", "", ""), "$7.10", ""},
		{"Robotics-ER Flex", googleTableDay, every("gemini-robotics-er-2-preview", client.MeterTierFlex, ""), "$0.00", "gemini-robotics-er-2-preview flex"},
		{"an unknown tier", googleTableDay, every("gemini-3.6-flash", client.MeterTierUnknown, ""), "$0.00", "gemini-3.6-flash unknown tier"},
		{"OpenAI's Fast tier", googleTableDay, every("gemini-3.6-flash", client.MeterTierFast, ""), "$0.00", "gemini-3.6-flash fast"},
		{"Vertex", googleTableDay, every("vertex/gemini-3.6-flash", "", ""), "$0.00", "vertex/gemini-3.6-flash"},
		{"a model off the page", googleTableDay, every("gemini-2.5-pro", "", ""), "$0.00", "gemini-2.5-pro"},
		{"a dated snapshot is not the model", googleTableDay, every("gemini-3.6-flash-001", "", ""), "$0.00", "gemini-3.6-flash-001"},
	} {
		c := googlePriceDay(tc.day, []client.MeterUsage{tc.usage})
		if moneyOf(c.at5m) != tc.want || c.at1h.Cmp(c.at5m) != 0 {
			t.Errorf("%s: %s, at1h %s, want %s", tc.name, moneyOf(c.at5m), moneyOf(c.at1h), tc.want)
		}
		if tc.unpriced == "" && len(c.unpriced) != 0 || tc.unpriced != "" && (len(c.unpriced) != 1 || c.unpriced[tc.unpriced] != 4*million) {
			t.Errorf("%s: unpriced %v, want %q", tc.name, c.unpriced, tc.unpriced)
		}
	}
	// (other) is listed, with no model's name.
	if c := googlePriceDay(googleTableDay, []client.MeterUsage{{Model: client.MeterOtherModel, Input: million}}); c.at5m.Sign() != 0 || c.unpriced["other models"] != million {
		t.Errorf("(other): %s %v", moneyOf(c.at5m), c.unpriced)
	}
	for in, want := range map[string]string{" Models/Gemini-3.6-Flash ": "gemini-3.6-flash", "vertex/gemini-3.6-flash": "vertex/gemini-3.6-flash", "gemini-4-carbon": "gemini-4-carbon"} {
		if got := googleCanonicalModel(in); got != want {
			t.Errorf("googleCanonicalModel(%q) = %q, want %q", in, got, want)
		}
	}
}

// The page's two dated changes, priced day by day across each:
// gemini-3.6-flash, gemini-3.8-flash and gemini-robotics-er-2-preview double
// on 2027-01-01, and Gemini 4's cache writes cost 1.25x input from
// 2027-01-12. Each day is 1M input and 1M output, and for Gemini 4 1M
// written too.
//
//	3.6 Flash Dec 31: $0.75 + $3.75 = $4.50; Jan 1: $1.50 + $7.50 = $9.00
//	Carbon Jan 11: $4.00 + $20.00 + $4.00 written = $28.00; Jan 12: written at $5.00, $29.00
func TestGooglePriceDaysAcrossTheDatedChanges(t *testing.T) {
	million := uint64(1_000_000)
	day := func(start, model, tier string, write uint64) client.MeterBucket {
		return bucket(t, start+"T00:00:00Z", client.MeterUsage{Model: model, Tier: tier, Requests: 1, Input: million, Output: million, CacheWrite: write})
	}
	org := client.MeterOrganization{
		Since: instant(t, "2026-12-01T00:00:00Z"),
		Days: []client.MeterBucket{
			day("2026-12-31", "gemini-3.6-flash", "", 0),
			day("2027-01-01", "gemini-3.6-flash", "", 0),
			day("2027-01-11", "gemini-4-carbon", "", million),
			day("2027-01-12", "gemini-4-carbon", "", million),
		},
	}
	var none time.Time
	for _, tc := range []struct {
		name     string
		from, to time.Time
		want     string
	}{
		{"the last day before the doubling", instant(t, "2026-12-31T00:00:00Z"), instant(t, "2027-01-01T00:00:00Z"), "$4.50"},
		{"the first day after it", instant(t, "2027-01-01T00:00:00Z"), instant(t, "2027-01-02T00:00:00Z"), "$9.00"},
		{"the last day writes cost input", instant(t, "2027-01-11T00:00:00Z"), instant(t, "2027-01-12T00:00:00Z"), "$28.00"},
		{"the first day writes cost 1.25x", instant(t, "2027-01-12T00:00:00Z"), none, "$29.00"},
		{"every day", instant(t, "2026-12-31T00:00:00Z"), none, "$70.50"},
	} {
		c := Google.priceDays(org, tc.from, tc.to)
		if moneyOf(c.at5m) != tc.want || c.at1h.Cmp(c.at5m) != 0 || len(c.unpriced) != 0 {
			t.Errorf("%s: %s, at1h %s, unpriced %v; want %s", tc.name, moneyOf(c.at5m), moneyOf(c.at1h), c.unpriced, tc.want)
		}
	}
	// Every tier of the three doubling models doubles, every cell.
	for _, model := range []string{"gemini-3.6-flash", "gemini-3.8-flash", "gemini-robotics-er-2-preview"} {
		for _, tier := range []string{"", client.MeterTierFlex, client.MeterTierPriority} {
			before, okBefore := googleRatesOf(instant(t, "2026-12-31T00:00:00Z"), model, tier, "")
			after, okAfter := googleRatesOf(instant(t, "2027-01-01T00:00:00Z"), model, tier, "")
			// Robotics-ER is priced at Standard only.
			wantPriced := model != "gemini-robotics-er-2-preview" || tier == ""
			if okBefore != wantPriced || okAfter != wantPriced {
				t.Errorf("%s %q: priced %v then %v", model, tier, okBefore, okAfter)
				continue
			}
			if !wantPriced {
				continue
			}
			two := big.NewRat(2, 1)
			for i, pair := range [][2]*big.Rat{{before.input, after.input}, {before.out, after.out}, {before.read, after.read}, {before.write5m, after.write5m}} {
				if new(big.Rat).Mul(pair[0], two).Cmp(pair[1]) != 0 {
					t.Errorf("%s %q cell %d: %s then %s", model, tier, i, pair[0].RatString(), pair[1].RatString())
				}
			}
		}
	}
	// A reading's baseline on Jan 1 is priced at Jan 1's rates: an account
	// read on Jan 1 at 10:00 with 1M input already spent that day.
	stored := googleStored(t, "100", "2026-12-20", "500.00", "2027-01-01T10:00:00Z")
	stored.Reading.Baseline.Usage = []client.MeterUsage{{Model: "gemini-3.6-flash", Requests: 1, Input: million}}
	flash := client.MeterOrganization{Since: instant(t, "2026-12-01T00:00:00Z"), LastSeenAt: ptrAt(t, "2027-01-02T10:00:00Z"),
		Days: []client.MeterBucket{day("2026-12-31", "gemini-3.6-flash", "", 0), day("2027-01-01", "gemini-3.6-flash", "", 0), day("2027-01-02", "gemini-3.6-flash", "", 0)}}
	// Jan 1 less the baseline: $9.00 - $1.50; Jan 2: $9.00.
	if got := (googleCase{org: flash, now: "2027-01-02T12:00:00Z", stored: stored}).build(t); got.SpentText != "$16.50" || got.LeftText != "$483.50" {
		t.Errorf("a reading on the first day of the new rates: %s", jsonOf(t, got))
	}
}

// With no dated row in force, pricing day by day is pricing the merged
// usage, exactly: every credential of the Google fixture from each of its
// days.
func TestGooglePriceDaysIsTheMergedPriceWithoutADatedRow(t *testing.T) {
	checked := 0
	for id, org := range googleInputOf(t).Meter.Organizations {
		for _, day := range org.Days {
			got, want := Google.priceDays(org, day.Start, time.Time{}), googlePriceDay(googleTableDay, org.UsageFromDay(day.Start))
			if got.at5m.Cmp(want.at5m) != 0 || got.at1h.Cmp(want.at1h) != 0 || !maps.Equal(got.unpriced, want.unpriced) {
				t.Errorf("%s from %s: %s %v, merged %s %v", id, day.Start.Format(time.DateOnly), got.at5m.RatString(), got.unpriced, want.at5m.RatString(), want.unpriced)
			}
			checked++
		}
	}
	if checked == 0 {
		t.Fatal("no day was checked")
	}
}
