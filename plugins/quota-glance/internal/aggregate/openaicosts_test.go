package aggregate

import (
	"encoding/json"
	"testing"
	"time"

	qc "github.com/NoorChasib/cpa-plugins/plugins/quota-cache/client"
)

// openAICostsEntries are Quota Cache 0.10.0's openai-costs snapshot entries
// for OpenAI's cost report: one read a minute ago, and one whose last poll
// failed. Neither is a CPA credential, nor a balance.
func openAICostsEntries(now time.Time) map[string]qc.Entry {
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).Add(-48 * time.Hour)
	report := &qc.OpenAICostReport{Organization: "user-AbCdEfGhIjKlMnOpQrStUvWx", Projects: []string{}, StartingAt: day, FetchedAt: now.Add(-time.Minute),
		Days: []qc.OpenAICostDay{{StartingAt: day, USD: "12.5"}}}
	return map[string]qc.Entry{
		qc.Key(qc.ProviderOpenAICosts, "key-000000000001"): {Provider: qc.ProviderOpenAICosts, AuthIndex: "key-000000000001",
			LastAttempt: now.Add(-time.Minute), NextAttempt: now.Add(14 * time.Minute),
			Quota: &qc.Quota{Schema: 1, ObservedAt: now.Add(-time.Minute)}, OpenAICosts: report},
		qc.Key(qc.ProviderOpenAICosts, "key-000000000002"): {Provider: qc.ProviderOpenAICosts, AuthIndex: "key-000000000002",
			LastAttempt: now.Add(-time.Minute), NextAttempt: now.Add(time.Hour), LastError: "quota fetch failed", Failures: 3,
			Quota: &qc.Quota{Schema: 1, ObservedAt: now.Add(-time.Hour)}, OpenAICosts: report},
	}
}

// An openai-costs entry beside the credentials changes nothing in the
// summary: Quota Glance shows only openrouter entries as balances and looks
// every other entry up by credential, so the document is byte for byte the
// one built without it, in the happy and the degraded contract alike.
func TestOpenAICostsEntryChangesNothing(t *testing.T) {
	for name, build := range map[string]func(qc.Snapshot) Document{
		"seven-credentials": func(snapshot qc.Snapshot) Document {
			return Build(Input{Snapshot: snapshot, Identities: fixtureRoster(), StaleAfter: 45 * time.Minute, Redeemable: true,
				BalanceWarnBelow: 5, Credits: fixtureCredits(t, "seven-credentials")}, at(t, 0))
		},
		"degraded-states": func(snapshot qc.Snapshot) Document {
			return Build(Input{Snapshot: snapshot, Identities: degradedRoster(), Samples: degradedSamples(t), StaleAfter: 45 * time.Minute,
				Redeemable: true, BalanceWarnBelow: 5, Credits: fixtureCredits(t, "degraded-states"),
				OpenAICredits: fixtureOpenAICredits(t, "degraded-states")}, at(t, 0))
		},
	} {
		plain := build(loadSnapshot(t, name+".json"))
		snapshot := loadSnapshot(t, name+".json")
		for key, entry := range openAICostsEntries(at(t, 0)) {
			snapshot.Entries[key] = entry
		}
		with := build(snapshot)
		a, _ := json.Marshal(plain)
		b, _ := json.Marshal(with)
		if string(a) != string(b) {
			t.Errorf("%s: an openai-costs entry changed the summary", name)
		}
		for _, balance := range with.Balances {
			if balance.Provider == qc.ProviderOpenAICosts {
				t.Errorf("%s: the cost report is shown as a balance: %+v", name, balance)
			}
		}
	}
}
