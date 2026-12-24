package plugin

import (
	"reflect"
	"testing"
	"time"

	qc "github.com/NoorChasib/cpa-plugins/plugins/quota-cache/client"
)

// Quota Cache 0.10.0 keeps OpenAI's cost report in an openai-costs snapshot
// entry. Reset Priority reads the snapshot only by CPA credential, and its
// router routes Claude API keys from the Claude credit state alone, so a
// router beside a snapshot holding that entry shows exactly the status of one
// beside a snapshot without it.
func TestOpenAICostsEntryLeavesTheTableIdentical(t *testing.T) {
	plain := newRoutingRig(t, "route-api-credits: true\n")
	with := newRoutingRig(t, "route-api-credits: true\n")
	snapshot := func(entries map[string]qc.Entry) qc.Snapshot {
		return qc.Snapshot{Schema: 1, WrittenAt: routingAt, ProviderCooldown: map[string]time.Time{}, Entries: entries}
	}
	day := time.Date(2026, 10, 9, 0, 0, 0, 0, time.UTC)
	plain.write(t, plain.path, snapshot(map[string]qc.Entry{}))
	with.write(t, with.path, snapshot(map[string]qc.Entry{
		qc.Key(qc.ProviderOpenAICosts, "key-000000000001"): {Provider: qc.ProviderOpenAICosts, AuthIndex: "key-000000000001",
			LastAttempt: routingAt.Add(-time.Minute), NextAttempt: routingAt.Add(14 * time.Minute),
			Quota: &qc.Quota{Schema: 1, ObservedAt: routingAt.Add(-time.Minute)},
			OpenAICosts: &qc.OpenAICostReport{Organization: "user-AbCdEfGhIjKlMnOpQrStUvWx", Projects: []string{}, StartingAt: day,
				FetchedAt: routingAt.Add(-time.Minute), Days: []qc.OpenAICostDay{{StartingAt: day, USD: "12.5"}}}},
	}))
	plain.clk.Advance(routerEvery)
	with.clk.Advance(routerEvery)

	want, got := plain.status(t), with.status(t)
	if !want.Active || len(want.Orgs) != 4 {
		t.Fatalf("the Claude files alone do not route, so there is nothing to compare: %+v", want)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("beside an openai-costs entry the router is %+v; want %+v", got, want)
	}
}
