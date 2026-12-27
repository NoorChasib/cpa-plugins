package credits

import (
	"maps"
	"math/big"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/client"
)

// Every priced cell of the OpenAI table parses, the 12-hour column included,
// every dated row's date too, and a long-context line the page prints without
// figures has none at all: a price that failed to parse would leave its model
// unpriced without a word.
func TestEveryOpenAIPriceParses(t *testing.T) {
	if openAIPricesErr != nil {
		t.Fatal(openAIPricesErr)
	}
	type datedKey struct {
		openAIPriceKey
		from string
	}
	priced, keys := 0, map[datedKey]bool{}
	for _, row := range openAIPriceTable {
		key := openAIPriceKey{row.model, row.tier, row.prompt}
		if keys[datedKey{key, row.from}] {
			t.Errorf("%v from %q is in the table twice", key, row.from)
		}
		keys[datedKey{key, row.from}] = true
		cells := []string{row.input, row.cached, row.write30m, row.write12h, row.output}
		if row.input == "" && row.output == "" {
			if row.prompt != over272K || strings.Join(cells, "") != "" {
				t.Errorf("%v: a row with no input or output must be a long-context row with no figures: %q", key, cells)
			}
			continue
		}
		priced++
		if row.input == "" || row.output == "" {
			t.Errorf("%v: a priced row needs its input and output: %q", key, cells)
		}
		for _, cell := range cells {
			if _, ok := amountOf(cell); cell != "" && (!ok || !priceShape.MatchString(cell)) {
				t.Errorf("%v: %q does not parse", key, cell)
			}
		}
	}
	dated := 0
	for _, rows := range openAIDatedPrices {
		dated += len(rows)
	}
	if len(openAIPrices)+dated != priced {
		t.Fatalf("%d rows parsed, %d of them dated, from %d priced", len(openAIPrices)+dated, dated, priced)
	}
	for _, table := range [][]openAIPriceRow{
		{{model: "x", input: "1e3", output: "1"}},
		{{model: "x", input: "1/3", output: "1"}},
		{{model: "x", input: "1"}},
		{{model: "x", input: "1", output: "1", write12h: "-"}},
		{{model: "x", from: "2027-3-1", input: "1", output: "1"}},
		{{model: "x", from: "2027-02-30", input: "1", output: "1"}},
		{{model: "x", from: "2027-03-01T00:00:00Z", input: "1", output: "1"}},
		{{model: "x", prompt: over272K, from: "2027-03-01"}},
		{{model: "x", from: "2027-03-01", input: "1", output: "1"}, {model: "x", from: "2027-03-01", input: "2", output: "2"}},
	} {
		if _, _, _, err := parseOpenAIPrices(table); err == nil {
			t.Errorf("%+v parsed", table)
		}
	}
	// Two dates for one row are kept oldest first, whatever the table's order.
	_, twice, _, err := parseOpenAIPrices([]openAIPriceRow{
		{model: "x", from: "2027-06-01", input: "3", output: "3"},
		{model: "x", from: "2027-03-01", input: "2", output: "2"},
	})
	if rows := twice[openAIPriceKey{"x", "", ""}]; err != nil || len(rows) != 2 || !rows[0].from.Before(rows[1].from) {
		t.Errorf("two dated rows: %v %+v", err, rows)
	}
}

// The table's rows in force on 2026-12-24 as OpenAI's pricing page read that
// day, row by row, in the page's own column order: input, output, cached
// input, 30-minute write and 12-hour write, "" where the page prints "–" or
// has no such column. The models shut down on 2026-12-11 keep the page's
// figures of 2026-11-18, and so do the undated rows a dated row has replaced
// by 2026-12-24, gpt-5.6-sol's promotion price. Rows dated after 2026-12-24
// are not on the page: TestOpenAIUltrafastIsSixTimesStandardFromMarch holds
// them.
func TestOpenAIPriceTableMatchesThePricingPage(t *testing.T) {
	type row = [5]string // input, output, cached input, 30m write, 12h write
	want := map[openAIPriceKey]row{
		{"gpt-6.3-astra", "", ""}:                              {"8.00", "40.00", "0.40", "10.00", "20.00"},
		{"gpt-6.3-astra", "", over272K}:                        {"16.00", "60.00", "0.80", "20.00", "40.00"},
		{"gpt-6.2-astra", "", ""}:                              {"8.00", "40.00", "0.40", "10.00", "20.00"},
		{"gpt-6.2-astra", "", over272K}:                        {"16.00", "60.00", "0.80", "20.00", "40.00"},
		{"gpt-6.2-sol", "", ""}:                                {"2.00", "10.00", "0.10", "2.50", "5.00"},
		{"gpt-6.2-sol", "", over272K}:                          {"4.00", "15.00", "0.20", "5.00", "10.00"},
		{"gpt-6-astra", "", ""}:                                {"10.00", "50.00", "1.00", "12.50", "25.00"},
		{"gpt-6-astra", "", over272K}:                          {"20.00", "75.00", "2.00", "25.00", "50.00"},
		{"gpt-6.1-sol", "", ""}:                                {"2.00", "10.00", "0.10", "2.50", "5.00"},
		{"gpt-6.1-sol", "", over272K}:                          {"4.00", "15.00", "0.20", "5.00", "10.00"},
		{"gpt-6.1-terra", "", ""}:                              {"1.00", "5.00", "0.05", "1.25", "2.50"},
		{"gpt-6.1-terra", "", over272K}:                        {"2.00", "7.50", "0.10", "2.50", "5.00"},
		{"gpt-6-luna", "", ""}:                                 {"0.10", "0.50", "0.01", "0.125", "0.25"},
		{"gpt-6-luna", "", over272K}:                           {"0.20", "0.75", "0.02", "0.25", "0.50"},
		{"gpt-6-sol", "", ""}:                                  {"2.00", "10.00", "0.20", "2.50", "5.00"},
		{"gpt-6-sol", "", over272K}:                            {"4.00", "15.00", "0.40", "5.00", "10.00"},
		{"gpt-5.6-sol", "", ""}:                                {"5.00", "30.00", "0.50", "6.25", "12.50"},
		{"gpt-5.6-sol", "", over272K}:                          {"10.00", "45.00", "1.00", "12.50", "25.00"},
		{"gpt-5.6-terra", "", ""}:                              {"2.00", "12.00", "0.20", "2.50", "5.00"},
		{"gpt-5.6-terra", "", over272K}:                        {"4.00", "18.00", "0.40", "5.00", "10.00"},
		{"gpt-5.6-luna", "", ""}:                               {"0.20", "1.20", "0.02", "0.25", "0.50"},
		{"gpt-5.6-luna", "", over272K}:                         {"0.40", "1.80", "0.04", "0.50", "1.00"},
		{"gpt-5.5", "", ""}:                                    {"5.00", "30.00", "0.50", "", ""},
		{"gpt-5.5", "", over272K}:                              {"10.00", "45.00", "1.00", "", ""},
		{"gpt-5.5-pro", "", ""}:                                {"30.00", "180.00", "", "", ""},
		{"gpt-5.5-pro", "", over272K}:                          {"60.00", "270.00", "", "", ""},
		{"gpt-5.4", "", ""}:                                    {"2.50", "15.00", "0.25", "", ""},
		{"gpt-5.4", "", over272K}:                              {"5.00", "22.50", "0.50", "", ""},
		{"gpt-5.4-pro", "", ""}:                                {"30.00", "180.00", "", "", ""},
		{"gpt-5.4-pro", "", over272K}:                          {"60.00", "270.00", "", "", ""},
		{"gpt-5.4-mini", "", ""}:                               {"0.75", "4.50", "0.075", "", ""},
		{"gpt-5.4-nano", "", ""}:                               {"0.20", "1.25", "0.02", "", ""},
		{"gpt-5.2", "", ""}:                                    {"1.75", "14.00", "0.175", "", ""},
		{"gpt-5.2-pro", "", ""}:                                {"21.00", "168.00", "", "", ""},
		{"gpt-5.1", "", ""}:                                    {"1.25", "10.00", "0.125", "", ""},
		{"gpt-5", "", ""}:                                      {"1.25", "10.00", "0.125", "", ""},
		{"gpt-5-mini", "", ""}:                                 {"0.25", "2.00", "0.025", "", ""},
		{"gpt-5-nano", "", ""}:                                 {"0.05", "0.40", "0.005", "", ""},
		{"gpt-5-pro", "", ""}:                                  {"15.00", "120.00", "", "", ""},
		{"gpt-4.1", "", ""}:                                    {"2.00", "8.00", "0.50", "", ""},
		{"gpt-4.1-mini", "", ""}:                               {"0.40", "1.60", "0.10", "", ""},
		{"gpt-4o", "", ""}:                                     {"2.50", "10.00", "1.25", "", ""},
		{"gpt-4o-mini", "", ""}:                                {"0.15", "0.60", "0.075", "", ""},
		{"o3-pro", "", ""}:                                     {"20.00", "80.00", "", "", ""},
		{"o3", "", ""}:                                         {"2.00", "8.00", "0.50", "", ""},
		{"gpt-6-astra", client.MeterTierFlex, ""}:              {"5.00", "25.00", "0.50", "6.25", "12.50"},
		{"gpt-6-astra", client.MeterTierFlex, over272K}:        {"10.00", "37.50", "1.00", "12.50", "25.00"},
		{"gpt-6.1-sol", client.MeterTierFlex, ""}:              {"1.00", "5.00", "0.05", "1.25", "2.50"},
		{"gpt-6.1-sol", client.MeterTierFlex, over272K}:        {"2.00", "7.50", "0.10", "2.50", "5.00"},
		{"gpt-6.1-terra", client.MeterTierFlex, ""}:            {"0.50", "2.50", "0.025", "0.625", "1.25"},
		{"gpt-6.1-terra", client.MeterTierFlex, over272K}:      {"1.00", "3.75", "0.05", "1.25", "2.50"},
		{"gpt-6-luna", client.MeterTierFlex, ""}:               {"0.05", "0.25", "0.005", "0.0625", "0.125"},
		{"gpt-6-luna", client.MeterTierFlex, over272K}:         {"0.10", "0.375", "0.01", "0.125", "0.25"},
		{"gpt-6-sol", client.MeterTierFlex, ""}:                {"1.00", "5.00", "0.10", "1.25", "2.50"},
		{"gpt-6-sol", client.MeterTierFlex, over272K}:          {"2.00", "7.50", "0.20", "2.50", "5.00"},
		{"gpt-5.6-sol", client.MeterTierFlex, ""}:              {"2.50", "15.00", "0.25", "3.125", "6.25"},
		{"gpt-5.6-sol", client.MeterTierFlex, over272K}:        {"5.00", "22.50", "0.50", "6.25", "12.50"},
		{"gpt-5.6-terra", client.MeterTierFlex, ""}:            {"1.00", "6.00", "0.10", "1.25", "2.50"},
		{"gpt-5.6-terra", client.MeterTierFlex, over272K}:      {"2.00", "9.00", "0.20", "2.50", "5.00"},
		{"gpt-5.6-luna", client.MeterTierFlex, ""}:             {"0.10", "0.60", "0.01", "0.125", "0.25"},
		{"gpt-5.6-luna", client.MeterTierFlex, over272K}:       {"0.20", "0.90", "0.02", "0.25", "0.50"},
		{"gpt-5.5", client.MeterTierFlex, ""}:                  {"2.50", "15.00", "0.25", "", ""},
		{"gpt-5.5", client.MeterTierFlex, over272K}:            {"5.00", "22.50", "0.50", "", ""},
		{"gpt-5.5-pro", client.MeterTierFlex, ""}:              {"15.00", "90.00", "", "", ""},
		{"gpt-5.5-pro", client.MeterTierFlex, over272K}:        {"", "", "", "", ""},
		{"gpt-5.4", client.MeterTierFlex, ""}:                  {"1.25", "7.50", "0.13", "", ""},
		{"gpt-5.4", client.MeterTierFlex, over272K}:            {"2.50", "11.25", "0.25", "", ""},
		{"gpt-5.4-pro", client.MeterTierFlex, ""}:              {"15.00", "90.00", "", "", ""},
		{"gpt-5.4-pro", client.MeterTierFlex, over272K}:        {"30.00", "135.00", "", "", ""},
		{"gpt-5.4-mini", client.MeterTierFlex, ""}:             {"0.375", "2.25", "0.0375", "", ""},
		{"gpt-5.4-nano", client.MeterTierFlex, ""}:             {"0.10", "0.625", "0.01", "", ""},
		{"gpt-5.2", client.MeterTierFlex, ""}:                  {"0.875", "7.00", "0.0875", "", ""},
		{"gpt-5.1", client.MeterTierFlex, ""}:                  {"0.625", "5.00", "0.0625", "", ""},
		{"gpt-5", client.MeterTierFlex, ""}:                    {"0.625", "5.00", "0.0625", "", ""},
		{"gpt-5-mini", client.MeterTierFlex, ""}:               {"0.125", "1.00", "0.0125", "", ""},
		{"gpt-5-nano", client.MeterTierFlex, ""}:               {"0.025", "0.20", "0.0025", "", ""},
		{"o3", client.MeterTierFlex, ""}:                       {"1.00", "4.00", "0.25", "", ""},
		{"gpt-6.3-astra", client.MeterTierFast, ""}:            {"16.00", "80.00", "0.80", "20.00", "40.00"},
		{"gpt-6.3-astra", client.MeterTierFast, over272K}:      {"32.00", "120.00", "1.60", "40.00", "80.00"},
		{"gpt-6.2-astra", client.MeterTierFast, ""}:            {"16.00", "80.00", "0.80", "20.00", "40.00"},
		{"gpt-6.2-astra", client.MeterTierFast, over272K}:      {"32.00", "120.00", "1.60", "40.00", "80.00"},
		{"gpt-6.2-sol", client.MeterTierFast, ""}:              {"4.00", "20.00", "0.20", "5.00", "10.00"},
		{"gpt-6.2-sol", client.MeterTierFast, over272K}:        {"8.00", "30.00", "0.40", "10.00", "20.00"},
		{"gpt-6-astra", client.MeterTierFast, ""}:              {"20.00", "100.00", "2.00", "25.00", "50.00"},
		{"gpt-6-astra", client.MeterTierFast, over272K}:        {"40.00", "150.00", "4.00", "50.00", "100.00"},
		{"gpt-6.1-sol", client.MeterTierFast, ""}:              {"4.00", "20.00", "0.20", "5.00", "10.00"},
		{"gpt-6.1-sol", client.MeterTierFast, over272K}:        {"8.00", "30.00", "0.40", "10.00", "20.00"},
		{"gpt-6.1-terra", client.MeterTierFast, ""}:            {"2.00", "10.00", "0.10", "2.50", "5.00"},
		{"gpt-6.1-terra", client.MeterTierFast, over272K}:      {"4.00", "15.00", "0.20", "5.00", "10.00"},
		{"gpt-6-luna", client.MeterTierFast, ""}:               {"0.20", "1.00", "0.02", "0.25", "0.50"},
		{"gpt-6-luna", client.MeterTierFast, over272K}:         {"0.40", "1.50", "0.04", "0.50", "1.00"},
		{"gpt-6-sol", client.MeterTierFast, ""}:                {"4.00", "20.00", "0.40", "5.00", "10.00"},
		{"gpt-6-sol", client.MeterTierFast, over272K}:          {"8.00", "30.00", "0.80", "10.00", "20.00"},
		{"gpt-5.6-sol", client.MeterTierFast, ""}:              {"10.00", "60.00", "1.00", "12.50", "25.00"},
		{"gpt-5.6-sol", client.MeterTierFast, over272K}:        {"20.00", "90.00", "2.00", "25.00", "50.00"},
		{"gpt-5.6-terra", client.MeterTierFast, ""}:            {"4.00", "24.00", "0.40", "5.00", "10.00"},
		{"gpt-5.6-terra", client.MeterTierFast, over272K}:      {"8.00", "36.00", "0.80", "10.00", "20.00"},
		{"gpt-5.6-luna", client.MeterTierFast, ""}:             {"0.40", "2.40", "0.04", "0.50", "1.00"},
		{"gpt-5.6-luna", client.MeterTierFast, over272K}:       {"0.80", "3.60", "0.08", "1.00", "2.00"},
		{"gpt-5.5", client.MeterTierFast, ""}:                  {"12.50", "75.00", "1.25", "", ""},
		{"gpt-5.5", client.MeterTierFast, over272K}:            {"", "", "", "", ""},
		{"gpt-5.4", client.MeterTierFast, ""}:                  {"5.00", "30.00", "0.50", "", ""},
		{"gpt-5.4", client.MeterTierFast, over272K}:            {"", "", "", "", ""},
		{"gpt-5.4-mini", client.MeterTierFast, ""}:             {"1.50", "9.00", "0.15", "", ""},
		{"gpt-5.2", client.MeterTierFast, ""}:                  {"3.50", "28.00", "0.35", "", ""},
		{"gpt-5.1", client.MeterTierFast, ""}:                  {"2.50", "20.00", "0.25", "", ""},
		{"gpt-5", client.MeterTierFast, ""}:                    {"2.50", "20.00", "0.25", "", ""},
		{"gpt-5-mini", client.MeterTierFast, ""}:               {"0.45", "3.60", "0.045", "", ""},
		{"gpt-4.1", client.MeterTierFast, ""}:                  {"3.50", "14.00", "0.875", "", ""},
		{"gpt-4.1-mini", client.MeterTierFast, ""}:             {"0.70", "2.80", "0.175", "", ""},
		{"gpt-4o", client.MeterTierFast, ""}:                   {"4.25", "17.00", "2.125", "", ""},
		{"gpt-4o-mini", client.MeterTierFast, ""}:              {"0.25", "1.00", "0.125", "", ""},
		{"o3", client.MeterTierFast, ""}:                       {"3.50", "14.00", "0.875", "", ""},
		{"gpt-6-astra", client.MeterTierUltrafast, ""}:         {"60.00", "300.00", "6.00", "75.00", "150.00"},
		{"gpt-6-astra", client.MeterTierUltrafast, over272K}:   {"120.00", "450.00", "12.00", "150.00", "300.00"},
		{"gpt-6.1-sol", client.MeterTierUltrafast, ""}:         {"12.00", "60.00", "0.60", "15.00", "30.00"},
		{"gpt-6.1-sol", client.MeterTierUltrafast, over272K}:   {"24.00", "90.00", "1.20", "30.00", "60.00"},
		{"gpt-6.2-astra", client.MeterTierUltrafast, ""}:       {"24.00", "120.00", "1.20", "30.00", "60.00"},
		{"gpt-6.2-astra", client.MeterTierUltrafast, over272K}: {"48.00", "180.00", "2.40", "60.00", "120.00"},
		{"gpt-6.2-sol", client.MeterTierUltrafast, ""}:         {"6.00", "30.00", "0.30", "7.50", "15.00"},
		{"gpt-6.2-sol", client.MeterTierUltrafast, over272K}:   {"12.00", "45.00", "0.60", "15.00", "30.00"},
		{"gpt-6.2-cyber", "", ""}:                              {"40.00", "200.00", "2.00", "50.00", "100.00"},
		{"gpt-6.2-cyber", "", over272K}:                        {"80.00", "300.00", "4.00", "100.00", "200.00"},
		{"gpt-6-cyber", "", ""}:                                {"20.00", "100.00", "2.00", "25.00", "50.00"},
		{"gpt-6-cyber", "", over272K}:                          {"40.00", "150.00", "4.00", "50.00", "100.00"},
		{"gpt-5.6-cyber", "", ""}:                              {"12.50", "75.00", "1.25", "15.625", "31.25"},
		{"gpt-5.6-cyber", "", over272K}:                        {"", "", "", "", ""},
		{"gpt-5.5-cyber-preview", "", ""}:                      {"12.50", "75.00", "1.25", "", ""},
		{"gpt-5.5-cyber-preview", "", over272K}:                {"", "", "", "", ""},
		{"gpt-6-rosalind", "", ""}:                             {"10.00", "50.00", "1.00", "12.50", "25.00"},
		{"gpt-6-rosalind", "", over272K}:                       {"20.00", "75.00", "2.00", "25.00", "50.00"},
		{"gpt-rosalind-research", "", ""}:                      {"5.00", "25.00", "0.50", "", ""},
		{"gpt-rosalind-research", "", over272K}:                {"", "", "", "", ""},
		{"gpt-rosalind-discovery", "", ""}:                     {"5.00", "25.00", "0.50", "", ""},
		{"gpt-rosalind-discovery", "", over272K}:               {"", "", "", "", ""},
		{"gpt-6.3-astra-law", "", ""}:                          {"8.00", "40.00", "0.40", "10.00", "20.00"},
		{"gpt-6.3-astra-law", "", over272K}:                    {"16.00", "60.00", "0.80", "20.00", "40.00"},
		{"gpt-6.2-astra-law", "", ""}:                          {"8.00", "40.00", "0.40", "10.00", "20.00"},
		{"gpt-6.2-astra-law", "", over272K}:                    {"16.00", "60.00", "0.80", "20.00", "40.00"},
		{"gpt-6-astra-law", "", ""}:                            {"10.00", "50.00", "1.00", "", ""},
		{"gpt-6-astra-law", "", over272K}:                      {"20.00", "75.00", "2.00", "", ""},
		{"gpt-6.3-astra-healthcare", "", ""}:                   {"8.00", "40.00", "0.40", "10.00", "20.00"},
		{"gpt-6.3-astra-healthcare", "", over272K}:             {"16.00", "60.00", "0.80", "20.00", "40.00"},
		{"gpt-6.2-astra-healthcare", "", ""}:                   {"8.00", "40.00", "0.40", "10.00", "20.00"},
		{"gpt-6.2-astra-healthcare", "", over272K}:             {"16.00", "60.00", "0.80", "20.00", "40.00"},
		{"gpt-6.2-sol-healthcare", "", ""}:                     {"2.00", "10.00", "0.10", "2.50", "5.00"},
		{"gpt-6.2-sol-healthcare", "", over272K}:               {"4.00", "15.00", "0.20", "5.00", "10.00"},
		{"gpt-6-astra-healthcare", "", ""}:                     {"10.00", "50.00", "1.00", "", ""},
		{"gpt-6-astra-healthcare", "", over272K}:               {"20.00", "75.00", "2.00", "", ""},
		{"gpt-6.1-sol-healthcare", "", ""}:                     {"2.00", "10.00", "0.10", "", ""},
		{"gpt-6.1-sol-healthcare", "", over272K}:               {"4.00", "15.00", "0.20", "", ""},
		{"gpt-6.1-terra-healthcare", "", ""}:                   {"1.00", "5.00", "0.05", "1.25", "2.50"},
		{"gpt-6.1-terra-healthcare", "", over272K}:             {"2.00", "7.50", "0.10", "2.50", "5.00"},
		{"gpt-6-luna-healthcare", "", ""}:                      {"0.10", "0.50", "0.01", "0.125", "0.25"},
		{"gpt-6-luna-healthcare", "", over272K}:                {"0.20", "0.75", "0.02", "0.25", "0.50"},
		// The Fast table of specialized models has no write columns.
		{"gpt-6.3-astra-healthcare", client.MeterTierFast, ""}:       {"16.00", "80.00", "0.80", "", ""},
		{"gpt-6.3-astra-healthcare", client.MeterTierFast, over272K}: {"32.00", "120.00", "1.60", "", ""},
		{"gpt-6.2-astra-healthcare", client.MeterTierFast, ""}:       {"16.00", "80.00", "0.80", "", ""},
		{"gpt-6.2-astra-healthcare", client.MeterTierFast, over272K}: {"32.00", "120.00", "1.60", "", ""},
		{"gpt-6.2-sol-healthcare", client.MeterTierFast, ""}:         {"4.00", "20.00", "0.20", "", ""},
		{"gpt-6.2-sol-healthcare", client.MeterTierFast, over272K}:   {"8.00", "30.00", "0.40", "", ""},
		{"gpt-6-astra-healthcare", client.MeterTierFast, ""}:         {"20.00", "100.00", "2.00", "", ""},
		{"gpt-6-astra-healthcare", client.MeterTierFast, over272K}:   {"40.00", "150.00", "4.00", "", ""},
		{"gpt-6.1-sol-healthcare", client.MeterTierFast, ""}:         {"4.00", "20.00", "0.20", "", ""},
		{"gpt-6.1-sol-healthcare", client.MeterTierFast, over272K}:   {"8.00", "30.00", "0.40", "", ""},
		{"gpt-6.1-terra-healthcare", client.MeterTierFast, ""}:       {"2.00", "10.00", "0.10", "", ""},
		{"gpt-6.1-terra-healthcare", client.MeterTierFast, over272K}: {"4.00", "15.00", "0.20", "", ""},
		{"gpt-6-luna-healthcare", client.MeterTierFast, ""}:          {"0.20", "1.00", "0.02", "", ""},
		{"gpt-6-luna-healthcare", client.MeterTierFast, over272K}:    {"0.40", "1.50", "0.04", "", ""},
		{"chat-latest", "", ""}:                                      {"5.00", "30.00", "0.50", "", ""},
		{"gpt-5.3-codex", "", ""}:                                    {"1.75", "14.00", "0.175", "", ""},
		{"gpt-5-search-api", "", ""}:                                 {"1.25", "10.00", "0.125", "", ""},
		{"gpt-5.3-codex", client.MeterTierFast, ""}:                  {"3.50", "28.00", "0.35", "", ""},
		// Not on the pricing page: the comparison table on gpt-5.3-codex's
		// model page.
		{"gpt-5.2-codex", "", ""}: {"1.75", "14.00", "0.175", "", ""},
	}
	// gpt-5.6-sol's undated rows, its promotion price, as the page read on
	// 2026-11-18 printed them. Its rows from 2026-12-01 are in want.
	promotion := map[openAIPriceKey]row{
		{"gpt-5.6-sol", "", ""}:                         {"4.00", "20.00", "0.40", "5.00", "10.00"},
		{"gpt-5.6-sol", "", over272K}:                   {"8.00", "30.00", "0.80", "10.00", "20.00"},
		{"gpt-5.6-sol", client.MeterTierFlex, ""}:       {"2.00", "10.00", "0.20", "2.50", "5.00"},
		{"gpt-5.6-sol", client.MeterTierFlex, over272K}: {"4.00", "15.00", "0.40", "5.00", "10.00"},
		{"gpt-5.6-sol", client.MeterTierFast, ""}:       {"8.00", "40.00", "0.80", "10.00", "20.00"},
		{"gpt-5.6-sol", client.MeterTierFast, over272K}: {"16.00", "60.00", "1.60", "20.00", "40.00"},
	}

	// Each key's row in force on the day the page was read: its newest row
	// dated on or before that day, else its undated row. ISO dates compare as
	// strings, and "" is before every date.
	pageDay := openAITableDay.Format(time.DateOnly)
	inForce := map[openAIPriceKey]openAIPriceRow{}
	for _, r := range openAIPriceTable {
		key := openAIPriceKey{r.model, r.tier, r.prompt}
		if current, ok := inForce[key]; r.from > pageDay || (ok && current.from > r.from) {
			continue
		}
		inForce[key] = r
	}
	if len(inForce) != len(want) {
		t.Fatalf("the table has %d rows in force on %s; the page lists %d", len(inForce), pageDay, len(want))
	}
	same := func(a, b string) bool {
		if a == "" || b == "" {
			return a == b
		}
		x, okX := new(big.Rat).SetString(a)
		y, okY := new(big.Rat).SetString(b)
		return okX && okY && x.Cmp(y) == 0
	}
	matches := func(r openAIPriceRow, page row, when string) {
		t.Helper()
		key := openAIPriceKey{r.model, r.tier, r.prompt}
		got := row{r.input, r.output, r.cached, r.write30m, r.write12h}
		for i := range got {
			if !same(got[i], page[i]) {
				t.Errorf("%v from %q column %d = %q, the page of %s prints %q", key, r.from, i, got[i], when, page[i])
			}
		}
	}
	for key, r := range inForce {
		page, ok := want[key]
		if !ok {
			t.Errorf("%v is not on the page", key)
			continue
		}
		matches(r, page, pageDay)
	}
	// An undated row a dated one has replaced by then is the earlier page's.
	replaced := 0
	for _, r := range openAIPriceTable {
		key := openAIPriceKey{r.model, r.tier, r.prompt}
		if r.from != "" || inForce[key].from == "" {
			continue
		}
		replaced++
		page, ok := promotion[key]
		if !ok {
			t.Errorf("%v: an undated row replaced by %s, from no earlier page", key, inForce[key].from)
			continue
		}
		matches(r, page, "2026-11-18")
	}
	if replaced != len(promotion) {
		t.Errorf("%d undated rows are replaced by %s; want gpt-5.6-sol's %d", replaced, pageDay, len(promotion))
	}

	// What each row prices at: cached input and the write at the input rate
	// where the page prints "–", every write at the 30-minute rate, and
	// nothing for a line with no figures.
	for key, page := range want {
		r, priced := openAIRowOn(openAITableDay, key)
		if page[0] == "" && page[1] == "" {
			if priced {
				t.Errorf("%v has no figures but is priced", key)
			}
			continue
		}
		if !priced {
			t.Errorf("%v is not priced", key)
			continue
		}
		orInput := func(cell string) string {
			if cell == "" {
				return page[0]
			}
			return cell
		}
		write := orInput(page[3])
		for i, c := range []struct {
			got  *big.Rat
			want string
		}{{r.input, page[0]}, {r.out, page[1]}, {r.read, orInput(page[2])}, {r.write5m, write}, {r.write1h, write}} {
			expected, _ := new(big.Rat).SetString(c.want)
			if got := new(big.Rat).Mul(c.got, tokensPerMillion); got.Cmp(expected) != 0 {
				t.Errorf("%v priced column %d = %s per million, want %s", key, i, got.FloatString(4), c.want)
			}
		}
	}
}

// The page prices a request over 272K input tokens at 2x input, cached input
// and writes and 1.5x output, for the whole request. Every cell the page
// prints in both a priced short row and a priced long row of one model and
// tier follows that rule, but one, and so does each dated row with the short
// row of its date.
func TestOpenAILongContextRowsFollowTheRule(t *testing.T) {
	type datedKey struct {
		openAIPriceKey
		from string
	}
	short := map[datedKey]openAIPriceRow{}
	for _, row := range openAIPriceTable {
		if row.prompt == "" {
			short[datedKey{openAIPriceKey{row.model, row.tier, ""}, row.from}] = row
		}
	}
	ratOf := func(text string) *big.Rat {
		r, ok := new(big.Rat).SetString(text)
		if !ok {
			t.Fatalf("%q is not a number", text)
		}
		return r
	}
	two, oneAndAHalf := big.NewRat(2, 1), big.NewRat(3, 2)
	pairs := 0
	for _, long := range openAIPriceTable {
		if long.prompt != over272K || (long.input == "" && long.output == "") {
			continue
		}
		key := openAIPriceKey{long.model, long.tier, ""}
		s, ok := short[datedKey{key, long.from}]
		if !ok {
			t.Errorf("%v from %q has a long-context row and no short one", key, long.from)
			continue
		}
		pairs++
		for _, c := range []struct {
			name, short, long string
			factor            *big.Rat
		}{
			{"input", s.input, long.input, two}, {"cached", s.cached, long.cached, two},
			{"30m write", s.write30m, long.write30m, two}, {"12h write", s.write12h, long.write12h, two},
			{"output", s.output, long.output, oneAndAHalf},
		} {
			if c.short == "" || c.long == "" {
				continue
			}
			// The one exception: Flex gpt-5.4's short cached rate is printed
			// 0.13, the page's rounding of 0.125, and its long one 0.25.
			if key == (openAIPriceKey{"gpt-5.4", client.MeterTierFlex, ""}) && c.name == "cached" {
				if c.short != "0.13" || c.long != "0.25" {
					t.Errorf("Flex gpt-5.4 cached is %s and %s; the exception no longer applies", c.short, c.long)
				}
				continue
			}
			if want := new(big.Rat).Mul(ratOf(c.short), c.factor); ratOf(c.long).Cmp(want) != 0 {
				t.Errorf("%v %s: long %s, short %s times %s is %s", key, c.name, c.long, c.short, c.factor.RatString(), want.FloatString(4))
			}
		}
	}
	if pairs == 0 {
		t.Fatal("no short and long pair was checked")
	}
}

// The page: "Promotional Ultrafast pricing for GPT-6.2 Astra and Sol ends
// February 28, 2027 (Pacific time). Starting March 1, Ultrafast costs 6x the
// Standard rate for these models." Until then their Ultrafast rows are 3x
// Standard; from 2027-03-01 the table's dated rows are 6x, every cell, short
// and long. The only other dated rows are gpt-5.6-sol's list price from
// 2026-12-01, Standard, Flex and Fast, short and long, which
// TestOpenAIPriceTableMatchesThePricingPage holds.
func TestOpenAIUltrafastIsSixTimesStandardFromMarch(t *testing.T) {
	standard := map[openAIPriceKey]openAIPriceRow{}
	for _, row := range openAIPriceTable {
		if row.tier == "" && row.from == "" {
			standard[openAIPriceKey{row.model, "", row.prompt}] = row
		}
	}
	cells := func(r openAIPriceRow) []string { return []string{r.input, r.cached, r.write30m, r.write12h, r.output} }
	timesStandard := func(row openAIPriceRow, factor int64) {
		t.Helper()
		s, ok := standard[openAIPriceKey{row.model, "", row.prompt}]
		if !ok {
			t.Fatalf("%s %q has no Standard row", row.model, row.prompt)
		}
		for i, cell := range cells(row) {
			got, okGot := new(big.Rat).SetString(cell)
			base, okBase := new(big.Rat).SetString(cells(s)[i])
			if !okGot || !okBase || got.Cmp(base.Mul(base, big.NewRat(factor, 1))) != 0 {
				t.Errorf("%s %q from %q cell %d = %q, want %dx Standard %q", row.model, row.prompt, row.from, i, cell, factor, cells(s)[i])
			}
		}
	}
	dated, listed := 0, 0
	for _, row := range openAIPriceTable {
		promoted := (row.model == "gpt-6.2-astra" || row.model == "gpt-6.2-sol") && row.tier == client.MeterTierUltrafast
		switch {
		case row.from == "" && promoted:
			timesStandard(row, 3)
		case row.from == "":
		case row.model == "gpt-5.6-sol" && row.tier != client.MeterTierUltrafast && row.from == "2026-12-01":
			listed++
		case !promoted || row.from != "2027-03-01":
			t.Errorf("%s %s %q is dated %s", row.model, row.tier, row.prompt, row.from)
		default:
			dated++
			timesStandard(row, 6)
		}
	}
	if dated != 4 {
		t.Errorf("%d dated rows; want GPT-6.2 Astra and Sol, short and long", dated)
	}
	if listed != 6 {
		t.Errorf("%d gpt-5.6-sol rows from 2026-12-01; want Standard, Flex and Fast, short and long", listed)
	}
}

// The models the page prices by context length are exactly those with a
// long-context row, priced or not; every other priced model is single-rate.
func TestOpenAILongContextModels(t *testing.T) {
	want := []string{
		"gpt-6.3-astra", "gpt-6.2-astra", "gpt-6.2-sol", "gpt-6-astra", "gpt-6.1-sol", "gpt-6.1-terra", "gpt-6-luna", "gpt-6-sol",
		"gpt-5.6-sol", "gpt-5.6-terra", "gpt-5.6-luna", "gpt-5.5", "gpt-5.5-pro", "gpt-5.4", "gpt-5.4-pro",
		"gpt-6.2-cyber", "gpt-6-cyber", "gpt-5.6-cyber", "gpt-5.5-cyber-preview", "gpt-6-rosalind", "gpt-rosalind-research",
		"gpt-rosalind-discovery", "gpt-6.3-astra-law", "gpt-6.2-astra-law", "gpt-6-astra-law",
		"gpt-6.3-astra-healthcare", "gpt-6.2-astra-healthcare", "gpt-6.2-sol-healthcare", "gpt-6-astra-healthcare",
		"gpt-6.1-sol-healthcare", "gpt-6.1-terra-healthcare", "gpt-6-luna-healthcare",
	}
	got := slices.Sorted(maps.Keys(openAILongContextModels))
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("long-context models\n got %v\nwant %v", got, want)
	}
}

func TestOpenAICanonicalModel(t *testing.T) {
	for in, want := range map[string]string{
		"gpt-6-sol":             "gpt-6-sol",
		"GPT-6-Sol-2026-08-01":  "gpt-6-sol",
		"  gpt-5.4-mini  ":      "gpt-5.4-mini",
		"gpt-4.1-2025-04-14":    "gpt-4.1",
		"gpt-4o-2024-08-06":     "gpt-4o",
		"o3-2025-04-16":         "o3",
		"gpt-5.2-codex":         "gpt-5.2-codex",
		"chat-latest":           "chat-latest",
		"ft:gpt-4.1-2025-04-14": "ft:gpt-4.1",
		// Only OpenAI's dated form is a snapshot.
		"gpt-6-sol-20260801": "gpt-6-sol-20260801",
		"gpt-6.1-terra-2026": "gpt-6.1-terra-2026",
	} {
		if got := openAICanonicalModel(in); got != want {
			t.Errorf("openAICanonicalModel(%q) = %q, want %q", in, got, want)
		}
	}
}

// openAITableDay is the day the OpenAI pricing page was read.
var openAITableDay = time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)

// Which row prices an entry on the day the table was read, and what an
// unpriced one is listed as.
func TestOpenAILookup(t *testing.T) {
	million := uint64(1_000_000)
	for _, tc := range []struct {
		name     string
		usage    client.MeterUsage
		priced   string
		unpriced string
	}{
		{"a single-rate model over 272K is priced at its one rate",
			client.MeterUsage{Model: "gpt-5.4-mini", Prompt: over272K, Input: million}, "$0.75", ""},
		{"chat-latest over 272K", client.MeterUsage{Model: "chat-latest", Prompt: over272K, Output: million}, "$30.00", ""},
		{"a model priced by length, over 272K", client.MeterUsage{Model: "gpt-6-sol", Prompt: over272K, Input: million, Output: million}, "$19.00", ""},
		{"a dated snapshot", client.MeterUsage{Model: "gpt-6-sol-2026-08-01", Input: million}, "$2.00", ""},
		{"Fast gpt-5.5 has no long-context figures",
			client.MeterUsage{Model: "gpt-5.5", Tier: client.MeterTierFast, Prompt: over272K, Input: million}, "", "gpt-5.5 fast over 272K"},
		{"Fast gpt-5.4 has none either",
			client.MeterUsage{Model: "gpt-5.4", Tier: client.MeterTierFast, Prompt: over272K, Input: million}, "", "gpt-5.4 fast over 272K"},
		{"nor Flex gpt-5.5-pro",
			client.MeterUsage{Model: "gpt-5.5-pro", Tier: client.MeterTierFlex, Prompt: over272K, Input: million}, "", "gpt-5.5-pro flex over 272K"},
		{"nor gpt-5.6-cyber", client.MeterUsage{Model: "gpt-5.6-cyber", Prompt: over272K, Input: million}, "", "gpt-5.6-cyber over 272K"},
		{"a tier with no row for the model",
			client.MeterUsage{Model: "gpt-5.6-sol", Tier: client.MeterTierUltrafast, Input: million}, "", "gpt-5.6-sol ultrafast"},
		{"the same over 272K: the tier has no short row either",
			client.MeterUsage{Model: "gpt-5.6-sol", Tier: client.MeterTierUltrafast, Prompt: over272K, Input: million}, "", "gpt-5.6-sol ultrafast"},
		{"no tier falls back to Standard",
			client.MeterUsage{Model: "gpt-6.2-astra", Tier: client.MeterTierFlex, Input: million}, "", "gpt-6.2-astra flex"},
		{"an unknown tier", client.MeterUsage{Model: "gpt-6-sol", Tier: client.MeterTierUnknown, Input: million}, "", "gpt-6-sol unknown tier"},
		{"gpt-5.5's cache writes are billed at the input rate", client.MeterUsage{Model: "gpt-5.5", CacheWrite: million}, "$5.00", ""},
		{"so are gpt-6-astra-law's", client.MeterUsage{Model: "gpt-6-astra-law", CacheWrite: million}, "$10.00", ""},
		{"and gpt-5.5-pro's cached input", client.MeterUsage{Model: "gpt-5.5-pro", CacheRead: million}, "$30.00", ""},
		{"gpt-6-cyber's short-context writes", client.MeterUsage{Model: "gpt-6-cyber", CacheWrite: million}, "$25.00", ""},
		{"gpt-6-cyber's long-context writes, now printed",
			client.MeterUsage{Model: "gpt-6-cyber", Prompt: over272K, CacheWrite: million}, "$50.00", ""},
		{"gpt-5.6-sol after its promotion",
			client.MeterUsage{Model: "gpt-5.6-sol", Input: million, Output: million, CacheRead: million, CacheWrite: million}, "$41.75", ""},
		{"gpt-5.6-sol Flex over 272K",
			client.MeterUsage{Model: "gpt-5.6-sol", Tier: client.MeterTierFlex, Prompt: over272K, Input: million, Output: million}, "$27.50", ""},
		{"gpt-5.6-sol Fast", client.MeterUsage{Model: "gpt-5.6-sol", Tier: client.MeterTierFast, Output: million}, "$60.00", ""},
		{"gpt-6.3-astra", client.MeterUsage{Model: "gpt-6.3-astra", Input: million, Output: million, CacheRead: million, CacheWrite: million}, "$58.40", ""},
		{"gpt-6.3-astra over 272K",
			client.MeterUsage{Model: "gpt-6.3-astra", Prompt: over272K, Input: million, Output: million, CacheRead: million, CacheWrite: million}, "$96.80", ""},
		{"gpt-6.3-astra Fast over 272K",
			client.MeterUsage{Model: "gpt-6.3-astra", Tier: client.MeterTierFast, Prompt: over272K, Input: million, Output: million}, "$152.00", ""},
		{"gpt-6.3-astra has no Flex row",
			client.MeterUsage{Model: "gpt-6.3-astra", Tier: client.MeterTierFlex, Input: million}, "", "gpt-6.3-astra flex"},
		{"nor an Ultrafast one",
			client.MeterUsage{Model: "gpt-6.3-astra", Tier: client.MeterTierUltrafast, Prompt: over272K, Input: million}, "", "gpt-6.3-astra ultrafast"},
		{"a healthcare configuration",
			client.MeterUsage{Model: "gpt-6.1-terra-healthcare", Input: million, Output: million, CacheRead: million, CacheWrite: million}, "$7.30", ""},
		{"a healthcare configuration over 272K",
			client.MeterUsage{Model: "gpt-6.2-sol-healthcare", Prompt: over272K, Input: million, Output: million}, "$19.00", ""},
		{"healthcare writes the page prints none for, at the input rate",
			client.MeterUsage{Model: "gpt-6-astra-healthcare", CacheWrite: million}, "$10.00", ""},
		{"healthcare Fast writes, at the Fast input rate",
			client.MeterUsage{Model: "gpt-6.3-astra-healthcare", Tier: client.MeterTierFast, Input: million, CacheWrite: million}, "$32.00", ""},
		{"a dated healthcare snapshot",
			client.MeterUsage{Model: "gpt-6-luna-healthcare-2026-12-11", Output: million}, "$0.50", ""},
		{"no healthcare Flex row",
			client.MeterUsage{Model: "gpt-6-luna-healthcare", Tier: client.MeterTierFlex, Input: million}, "", "gpt-6-luna-healthcare flex"},
		{"GPT-6.2 Ultrafast at the promotion price",
			client.MeterUsage{Model: "gpt-6.2-sol", Tier: client.MeterTierUltrafast, Input: million}, "$6.00", ""},
		{"a model shut down on 2026-12-11 stays priced", client.MeterUsage{Model: "o3-pro", Input: million}, "$20.00", ""},
		{"writes are at the 30-minute rate", client.MeterUsage{Model: "gpt-6-sol", CacheWrite: million}, "$2.50", ""},
		{"gpt-5.2-codex", client.MeterUsage{Model: "gpt-5.2-codex", Input: million, Output: million}, "$15.75", ""},
		{"a fine-tuned model", client.MeterUsage{Model: "ft:gpt-4.1-2025-04-14", Input: million}, "", "ft:gpt-4.1-2025-04-14"},
		{"an image model", client.MeterUsage{Model: "gpt-image-2", Input: million}, "", "gpt-image-2"},
	} {
		c := openAIPriceDay(openAITableDay, []client.MeterUsage{tc.usage})
		list := c.unpricedList()
		switch {
		case tc.priced != "" && (moneyOf(c.at5m) != tc.priced || len(list) != 0):
			t.Errorf("%s: %s, unpriced %v; want %s", tc.name, moneyOf(c.at5m), list, tc.priced)
		case tc.unpriced != "" && (c.at5m.Sign() != 0 || len(list) != 1 || list[0].Model != tc.unpriced || list[0].Tokens != tc.usage.Input+tc.usage.Output+tc.usage.CacheRead+tc.usage.CacheWrite):
			t.Errorf("%s: %s, unpriced %v; want %q", tc.name, moneyOf(c.at5m), list, tc.unpriced)
		}
		if c.at1h.Cmp(c.at5m) != 0 {
			t.Errorf("%s: at1h %s, at5m %s", tc.name, c.at1h.RatString(), c.at5m.RatString())
		}
	}

	// Price every column while its row is actually in force, including
	// promotional rows superseded before the pricing page was captured.
	for _, row := range openAIPriceTable {
		if row.input == "" && row.output == "" {
			continue
		}
		day := openAITableDay
		if row.from != "" {
			var err error
			day, err = time.Parse(time.DateOnly, row.from)
			if err != nil {
				t.Fatal(err)
			}
		} else if replaced := openAIDatedPrices[openAIPriceKey{row.model, row.tier, row.prompt}]; len(replaced) > 0 {
			day = replaced[0].from.Add(-24 * time.Hour)
		}
		for i, column := range []struct {
			price string
			usage client.MeterUsage
		}{
			{row.input, client.MeterUsage{Input: million}},
			{row.output, client.MeterUsage{Output: million}},
			{row.cached, client.MeterUsage{CacheRead: million}},
			{row.write30m, client.MeterUsage{CacheWrite: million}},
		} {
			cell := column.price
			if cell == "" {
				cell = row.input
			}
			want, ok := new(big.Rat).SetString(cell)
			if !ok {
				t.Fatal(cell)
			}
			u := column.usage
			u.Model, u.Tier, u.Prompt = row.model, row.tier, row.prompt
			c := openAIPriceDay(day, []client.MeterUsage{u})
			if c.at5m.Cmp(want) != 0 || c.at1h.Cmp(want) != 0 || len(c.unpriced) != 0 {
				t.Errorf("%s %s %q on %s column %d: at5m %s at1h %s unpriced %v want %s", row.model, row.tier, row.prompt, day.Format(time.DateOnly), i, c.at5m.RatString(), c.at1h.RatString(), c.unpriced, want.RatString())
			}
		}
	}

	// (other) is left out and never listed; entries of one label add up.
	c := openAIPriceDay(openAITableDay, []client.MeterUsage{
		{Model: client.MeterOtherModel, Input: 50 * million},
		{Model: "gpt-6-sol", Tier: client.MeterTierUnknown, Input: million, Output: 3, CacheRead: 50, CacheWrite: 700},
		{Model: "gpt-6-sol", Tier: client.MeterTierUnknown, Prompt: over272K, Output: 200_000},
	})
	if c.at5m.Sign() != 0 || len(c.unpriced) != 1 || c.unpriced["gpt-6-sol unknown tier"] != 1_200_753 {
		t.Errorf("unpriced %v at %s", c.unpriced, moneyOf(c.at5m))
	}
}

// ultrafastAcrossMarch is an organization's days on both sides of the day
// GPT-6.2's Ultrafast rate goes from 3x to 6x Standard, at the rates of each:
//
//	Feb 27: gpt-6.2-sol Ultrafast 1M in at $6.00                      $6.00
//	Feb 28: gpt-6.2-sol Ultrafast 1M in $6.00, 1M out $30.00         $36.00
//	        gpt-5.6-sol Ultrafast 1M in, unpriced
//	Mar 1:  gpt-6.2-sol Ultrafast 1M in $12.00, 1M out $60.00        $72.00
//	        gpt-5.6-sol Ultrafast 0.5M in, unpriced
//	Mar 2:  gpt-6.2-astra Ultrafast over 272K 0.1M in at $96.00       $9.60
//	        gpt-6-sol 1M in, undated                                  $2.00
func ultrafastAcrossMarch(t *testing.T) client.MeterOrganization {
	t.Helper()
	sol := func(in, out uint64) client.MeterUsage {
		return client.MeterUsage{Model: "gpt-6.2-sol", Tier: client.MeterTierUltrafast, Requests: 1, Input: in, Output: out}
	}
	unpriced := func(in uint64) client.MeterUsage {
		return client.MeterUsage{Model: "gpt-5.6-sol", Tier: client.MeterTierUltrafast, Requests: 1, Input: in}
	}
	return client.MeterOrganization{
		Since:      instant(t, "2027-02-01T00:00:00Z"),
		LastSeenAt: ptrAt(t, "2027-03-02T10:00:00Z"), LastSuccessAt: ptrAt(t, "2027-03-02T10:00:00Z"),
		Days: []client.MeterBucket{
			bucket(t, "2027-02-27T00:00:00Z", sol(1_000_000, 0)),
			bucket(t, "2027-02-28T00:00:00Z", sol(1_000_000, 1_000_000), unpriced(1_000_000)),
			bucket(t, "2027-03-01T00:00:00Z", sol(1_000_000, 1_000_000), unpriced(500_000)),
			bucket(t, "2027-03-02T00:00:00Z",
				client.MeterUsage{Model: "gpt-6.2-astra", Tier: client.MeterTierUltrafast, Prompt: over272K, Requests: 1, Input: 100_000},
				client.MeterUsage{Model: "gpt-6-sol", Requests: 1, Input: 1_000_000}),
		},
	}
}

// A window is priced day by day, each day at the rates in force that day,
// from its first bucket at or after from up to the last before to (none when
// to is zero); unpriced tokens add up across days.
func TestPriceDaysAcrossADatedRow(t *testing.T) {
	org := ultrafastAcrossMarch(t)
	var none time.Time
	for _, tc := range []struct {
		name     string
		from, to time.Time
		want     string
		unpriced uint64
	}{
		{"every day", instant(t, "2027-02-27T00:00:00Z"), none, "$125.60", 1_500_000},
		{"from the last day of the promotion", instant(t, "2027-02-28T00:00:00Z"), none, "$119.60", 1_500_000},
		{"that day alone", instant(t, "2027-02-28T00:00:00Z"), instant(t, "2027-03-01T00:00:00Z"), "$36.00", 1_000_000},
		{"the first day at 6x alone", instant(t, "2027-03-01T00:00:00Z"), instant(t, "2027-03-02T00:00:00Z"), "$72.00", 500_000},
		{"from 6x on", instant(t, "2027-03-01T00:00:00Z"), none, "$83.60", 500_000},
		{"from inside a day: its bucket started before", instant(t, "2027-02-28T12:00:00Z"), none, "$83.60", 500_000},
		{"to inside a day: its bucket started before", instant(t, "2027-02-27T00:00:00Z"), instant(t, "2027-03-01T12:00:00Z"), "$114.00", 1_500_000},
		{"after the last day", instant(t, "2027-03-03T00:00:00Z"), none, "$0.00", 0},
	} {
		c := OpenAI.priceDays(org, tc.from, tc.to)
		if moneyOf(c.at5m) != tc.want || c.at1h.Cmp(c.at5m) != 0 || c.unpriced["gpt-5.6-sol ultrafast"] != tc.unpriced || len(c.unpricedList()) != min(1, int(tc.unpriced)) {
			t.Errorf("%s: %s, at1h %s, unpriced %v; want %s and %d unpriced", tc.name, moneyOf(c.at5m), moneyOf(c.at1h), c.unpriced, tc.want, tc.unpriced)
		}
	}

	// The same usage merged and priced at one day's rates is neither: the
	// days must be priced one by one.
	merged := org.UsageFromDay(instant(t, "2027-02-28T00:00:00Z"))
	for day, want := range map[string]string{"2027-02-28T00:00:00Z": "$78.80", "2027-03-01T00:00:00Z": "$155.60"} {
		if got := moneyOf(openAIPriceDay(instant(t, day), merged).at5m); got != want {
			t.Errorf("merged at the rates of %s: %s, want %s", day, got, want)
		}
	}
}

// gpt-5.6-sol's promotion ran until 2026-11-30: a day before 2026-12-01 is
// priced at the promotion price and a day from it at the list price, in every
// tier and context. Four days of 1M input and 1M output each:
//
//	Nov 29, Nov 30: $4.00 + $20.00 = $24.00 a day
//	Dec 1, Dec 2:   $5.00 + $30.00 = $35.00 a day
func TestPriceDaysAcrossTheEndOfGPT56SolsPromotion(t *testing.T) {
	million := uint64(1_000_000)
	day := func(start string) client.MeterBucket {
		return bucket(t, start, client.MeterUsage{Model: "gpt-5.6-sol", Requests: 1, Input: million, Output: million})
	}
	org := client.MeterOrganization{
		Since:      instant(t, "2026-11-01T00:00:00Z"),
		LastSeenAt: ptrAt(t, "2026-12-02T10:00:00Z"), LastSuccessAt: ptrAt(t, "2026-12-02T10:00:00Z"),
		Days: []client.MeterBucket{
			day("2026-11-29T00:00:00Z"), day("2026-11-30T00:00:00Z"), day("2026-12-01T00:00:00Z"), day("2026-12-02T00:00:00Z"),
		},
	}
	var none time.Time
	for _, tc := range []struct {
		name     string
		from, to time.Time
		want     string
	}{
		{"every day", instant(t, "2026-11-29T00:00:00Z"), none, "$118.00"},
		{"the last day of the promotion alone", instant(t, "2026-11-30T00:00:00Z"), instant(t, "2026-12-01T00:00:00Z"), "$24.00"},
		{"the first day at the list price alone", instant(t, "2026-12-01T00:00:00Z"), instant(t, "2026-12-02T00:00:00Z"), "$35.00"},
		{"across the end", instant(t, "2026-11-30T00:00:00Z"), instant(t, "2026-12-02T00:00:00Z"), "$59.00"},
		{"from the list price on", instant(t, "2026-12-01T00:00:00Z"), none, "$70.00"},
	} {
		c := OpenAI.priceDays(org, tc.from, tc.to)
		if moneyOf(c.at5m) != tc.want || c.at1h.Cmp(c.at5m) != 0 || len(c.unpriced) != 0 {
			t.Errorf("%s: %s, at1h %s, unpriced %v; want %s", tc.name, moneyOf(c.at5m), moneyOf(c.at1h), c.unpriced, tc.want)
		}
	}
	// The four days merged and priced at the list price would be $140.00.
	if got := moneyOf(openAIPriceDay(openAITableDay, org.UsageFromDay(instant(t, "2026-11-29T00:00:00Z"))).at5m); got != "$140.00" {
		t.Errorf("merged at the list price: %s", got)
	}

	// Each tier and context on the promotion's last day and the list price's
	// first.
	for _, tc := range []struct {
		name            string
		usage           client.MeterUsage
		promotion, list string
	}{
		{"Standard, every kind of token",
			client.MeterUsage{Model: "gpt-5.6-sol", Input: million, Output: million, CacheRead: million, CacheWrite: million}, "$29.40", "$41.75"},
		{"Standard over 272K", client.MeterUsage{Model: "gpt-5.6-sol", Prompt: over272K, Input: million, Output: million}, "$38.00", "$55.00"},
		{"Flex", client.MeterUsage{Model: "gpt-5.6-sol", Tier: client.MeterTierFlex, Input: million, Output: million}, "$12.00", "$17.50"},
		{"Flex over 272K",
			client.MeterUsage{Model: "gpt-5.6-sol", Tier: client.MeterTierFlex, Prompt: over272K, Input: million, Output: million}, "$19.00", "$27.50"},
		{"Fast", client.MeterUsage{Model: "gpt-5.6-sol", Tier: client.MeterTierFast, Input: million, Output: million}, "$48.00", "$70.00"},
		{"Fast over 272K",
			client.MeterUsage{Model: "gpt-5.6-sol", Tier: client.MeterTierFast, Prompt: over272K, Input: million, Output: million}, "$76.00", "$110.00"},
		{"a dated snapshot", client.MeterUsage{Model: "gpt-5.6-sol-2026-04-22", Input: million}, "$4.00", "$5.00"},
	} {
		for _, at := range []struct{ day, want string }{{"2026-11-30T00:00:00Z", tc.promotion}, {"2026-12-01T00:00:00Z", tc.list}} {
			c := openAIPriceDay(instant(t, at.day), []client.MeterUsage{tc.usage})
			if moneyOf(c.at5m) != at.want || len(c.unpriced) != 0 {
				t.Errorf("%s on %s: %s, unpriced %v; want %s", tc.name, at.day[:10], moneyOf(c.at5m), c.unpriced, at.want)
			}
		}
	}
}

// With no dated row in force, pricing day by day is pricing the merged
// usage, exactly: every fixture organization from each of its days, Claude's
// and OpenAI's.
func TestPriceDaysIsTheMergedPriceWithoutADatedRow(t *testing.T) {
	checked := 0
	for _, f := range fixtures {
		if m := inputOf(t, f).Meter; m != nil {
			checked += checkMergedPrices(t, Claude, m.Organizations, priceUsage)
		}
	}
	if checked == 0 {
		t.Fatal("no Claude day was checked")
	}
	atTableDay := func(usage []client.MeterUsage) costs { return openAIPriceDay(openAITableDay, usage) }
	if checkMergedPrices(t, OpenAI, openAIInputOf(t).Meter.Organizations, atTableDay) == 0 {
		t.Fatal("no OpenAI day was checked")
	}
}

func checkMergedPrices(t *testing.T, provider *Provider, orgs map[string]client.MeterOrganization, merged func([]client.MeterUsage) costs) int {
	t.Helper()
	checked := 0
	for id, org := range orgs {
		for _, day := range org.Days {
			got, want := provider.priceDays(org, day.Start, time.Time{}), merged(org.UsageFromDay(day.Start))
			if got.at5m.Cmp(want.at5m) != 0 || got.at1h.Cmp(want.at1h) != 0 || !maps.Equal(got.unpriced, want.unpriced) || got.unnamed != want.unnamed {
				t.Errorf("%s from %s: %s/%s %v, merged %s/%s %v", id, day.Start.Format(time.DateOnly),
					got.at5m.RatString(), got.at1h.RatString(), got.unpriced, want.at5m.RatString(), want.at1h.RatString(), want.unpriced)
			}
			checked++
		}
	}
	return checked
}
