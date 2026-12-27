package api

import (
	"net/http"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/quota-glance/internal/aggregate"
	"github.com/NoorChasib/cpa-plugins/plugins/quota-glance/internal/redeem"
)

const (
	fablePressAt int64 = 1789012800
	fableWeekEnd       = fablePressAt + 86400
)

func fablePoll(when int64, remaining float64) aggregate.Document {
	row := func(name string, left float64) aggregate.Row {
		return aggregate.Row{RowID: name, Entries: []aggregate.RowEntry{
			{CredentialID: "other", HasReading: true, State: "ok", ObservedAtEpoch: when, ResetAtEpoch: new(fableWeekEnd), RemainingFraction: .9},
			{CredentialID: claudeID, HasReading: true, State: "ok", ObservedAtEpoch: when, ResetAtEpoch: new(fableWeekEnd), RemainingFraction: left},
		}}
	}
	return aggregate.Document{
		GeneratedAtEpoch: when,
		Credentials:      []aggregate.Credential{{Provider: "claude", ID: claudeID, LastObservedEpoch: when}},
		Providers:        []aggregate.Provider{{ID: "claude", Rows: []aggregate.Row{row("weekly", remaining), row("session", .98)}}},
	}
}

func TestFableConfirmedThenFirstCleanPoll(t *testing.T) {
	a, fake := redeemableAPI(t)
	fake.result = redeem.Result{Outcome: redeem.OutcomeReset, Kind: "fable", MayHaveSpent: true,
		FableConfirmedAt: time.Unix(fablePressAt, 0), FableBefore: &redeem.WeeklyReading{RemainingPercent: 0, ResetAt: time.Unix(fableWeekEnd, 0)}}
	press := map[string]any{"credentialId": claudeID, "confirmed": true, "kind": "fable", "pressId": pressID(60)}
	send := func() {
		if res := post(a, redeemPath, nil, press); res.StatusCode != http.StatusOK {
			t.Fatalf("press failed: %s", res.Body)
		}
	}
	send()
	publish := func(doc aggregate.Document) *aggregate.FableRecovery {
		t.Helper()
		a.Publish(doc, Health{})
		if doc.Credentials[0].LastFableReset != nil {
			t.Fatal("publish mutated the input")
		}
		return a.Document().Credentials[0].LastFableReset
	}
	for name, alter := range map[string]func(*aggregate.Document){
		"old": func(d *aggregate.Document) {
			*d = fablePoll(fablePressAt-1, .99)
			d.GeneratedAtEpoch = fablePressAt + 1
		},
		"unreported kinds": func(d *aggregate.Document) {
			d.Credentials[0].ResetCredits = &aggregate.ResetCredits{AvailableCount: 2}
		},
		"stale": func(d *aggregate.Document) { d.Stale = true },
		"same inventory": func(d *aggregate.Document) {
			d.Credentials[0].ResetCredits = &aggregate.ResetCredits{Kinds: []aggregate.ResetKind{{Kind: "fable", AvailableCount: 1}}}
		},
		"failed":         func(d *aggregate.Document) { d.Providers[0].Rows[0].Entries[1].State = "error" },
		"pending":        func(d *aggregate.Document) { d.Providers[0].Rows[0].Entries[1].DataIssues = []string{"refreshPending"} },
		"earlier window": func(d *aggregate.Document) { d.Providers[0].Rows[0].Entries[1].ObservedAtEpoch = fablePressAt - 1 },
		"other week": func(d *aggregate.Document) {
			d.Providers[0].Rows[0].Entries[1].ResetAtEpoch = new(fableWeekEnd + 86400)
		},
	} {
		doc := fablePoll(fablePressAt+1, .99)
		alter(&doc)
		if r := publish(doc); r == nil || r.WeeklyAfterPercent != nil {
			t.Errorf("%s resolved a reset: %+v", name, r)
		}
	}
	r := publish(fablePoll(fablePressAt, .08))
	if r == nil || r.WeeklyBeforePercent != 0 || r.CachedBefore || r.WeeklyAfterPercent == nil || *r.WeeklyAfterPercent != 8 ||
		r.SessionAfterPercent == nil || *r.SessionAfterPercent != 98 || r.ObservedAtEpoch != fablePressAt {
		t.Fatalf("first fresh poll with no grants left: %+v", r)
	}
	send()
	if got := publish(fablePoll(fablePressAt+300, .03)); got == nil || *got.WeeklyAfterPercent != 8 || fake.called() != 1 {
		t.Fatalf("later traffic or a replay changed the observation: %+v", got)
	}
	if got := publish(fablePoll(fableWeekEnd, 1)); got != nil {
		t.Fatal("reported across a rollover")
	}
}

func TestFableFallbackAndOverlappingResets(t *testing.T) {
	a, _ := redeemableAPI(t)
	c := aggregate.Credential{ID: claudeID, Provider: "claude", ResetCredits: &aggregate.ResetCredits{Kinds: []aggregate.ResetKind{
		{Kind: "fable", FablePreview: &aggregate.FablePreview{WeeklyRemainingPercent: 43, WeeklyResetAtEpoch: fableWeekEnd, EstimatedWeeklyGainPoints: 2.5}},
	}}}
	result := redeem.Result{Kind: "fable", Outcome: redeem.OutcomeReset, FableConfirmedAt: time.Unix(fablePressAt, 0), MayHaveSpent: true}
	a.recordFable(c, result, true)
	if len(a.fable) != 0 {
		t.Fatal("used stale fallback")
	}
	a.recordFable(c, result, false)
	if r := a.fable[c.ID].reading; !r.CachedBefore || r.WeeklyBeforePercent != 43 || r.EstimatedWeeklyGainPoints == nil || *r.EstimatedWeeklyGainPoints != 2.5 {
		t.Fatalf("fallback %+v", r)
	}
	a.recordFable(c, redeem.Result{MayHaveSpent: true, Kind: "full"}, false)
	if len(a.fable) != 0 {
		t.Fatal("compared across another possible reset")
	}
	a.recordFable(c, result, false)
	a.Publish(fablePoll(fablePressAt+1801, .49), Health{})
	if len(a.fable) != 0 || a.Document().Credentials[0].LastFableReset != nil {
		t.Fatal("attributed a late poll")
	}
}
