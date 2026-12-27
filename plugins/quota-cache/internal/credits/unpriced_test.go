package credits

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/client"
	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/internal/meter"
)

type meterLog struct{}

func (meterLog) Log(context.Context, string, string, map[string]any) {}

func TestOpenAIDiscardedModelBoundsTheEstimate(t *testing.T) {
	at := instant(t, "2026-10-05T12:00:00Z")
	path := filepath.Join(t.TempDir(), "snapshot.openai-meter.json")
	raw, err := json.Marshal(map[string]any{
		"Provider": "openai-compatible-fixture", "AuthType": "apikey", "AuthIndex": "0000000000000001",
		"Model": "gpt-6-sol", "ResponseModel": strings.Repeat("m", 65), "ResponseServiceTier": "new-tier",
		"RequestedAt": at, "Detail": map[string]int{"InputTokens": 1000},
		"ResponseHeaders": map[string][]string{"Openai-Organization": {openAISlug}},
	})
	if err != nil {
		t.Fatal(err)
	}
	m := meter.OpenFor(meter.OpenAI, path, []string{openAISlug}, at.Add(-7*24*time.Hour), meterLog{})
	m.Offer(raw, at)
	m.Stop(client.MeterStopShutdown, at.Add(time.Second))
	file, err := client.LoadMeter(path)
	if err != nil {
		t.Fatal(err)
	}
	org := file.Organizations[openAISlug]
	if len(org.Days) != 1 || len(org.Days[0].Usage) != 1 || org.Days[0].Usage[0].Model != client.MeterOtherModel || org.Days[0].Usage[0].Tier != client.MeterTierUnknown || org.Days[0].Usage[0].Input != 1000 {
		t.Fatalf("unexpected wire fixture: %+v", org)
	}
	c := costCase{org: org, stored: openAIStored(t, "500", "2026-10-03")}
	d := c.document(t)
	a := d.Accounts[0]
	if !a.LowerBound || !d.Pool.LowerBound || !slices.Contains(a.DataIssues, client.CreditIssueUnpricedModel) || len(a.Unpriced) != 0 || a.Issue == "" || strings.Contains(a.Issue, client.MeterOtherModel) {
		t.Fatalf("unpriced loss hidden or placeholder listed: %+v", a)
	}
	c.costs = &OpenAICosts{Report: costsReport(t)}
	if got := c.build(t); got.LowerBound || len(got.DataIssues) != 0 {
		t.Fatalf("settled report did not replace missing price: %+v", got)
	}
	c.costs = nil
	c.stored = storedReading(t, openAISlug, "400", "2026-10-05T13:00:00Z", org.Days[0].Usage...)
	c.stored.MonthlyUSD = "500"
	if got := c.build(t); got.LowerBound || len(got.DataIssues) != 0 {
		t.Fatalf("pre-reading placeholder leaked: %+v", got)
	}
}
