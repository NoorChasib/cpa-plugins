package aggregate

import (
	"math"
	"testing"
	"time"

	qc "github.com/NoorChasib/cpa-plugins/plugins/quota-cache/client"
)

func fableAccount(now time.Time, weekly, fable float64) qc.Entry {
	observed, end := now.Add(-time.Minute), now.Add(time.Hour)
	return qc.Entry{
		Provider: "claude", AuthIndex: "one", ObservedAt: observed,
		Windows: []qc.EntryWindow{
			{Key: qc.WindowWeekly, UsedPercent: weekly, ObservedAt: observed, ResetAt: end},
			{Key: qc.WindowWeeklyFable, UsedPercent: fable, ObservedAt: observed, ResetAt: end},
		},
		Quota: &qc.Quota{
			Schema: 1, ObservedAt: observed,
			Windows: map[string]qc.Window{
				"limits/weekly_all":          {UsedPercent: &weekly, ResetsAt: &end},
				"limits/weekly_scoped/Fable": {UsedPercent: &fable, ResetsAt: &end},
			},
			ResetCredits: &qc.ResetCredits{AvailableCount: 3, Kinds: []qc.ResetKindCredits{
				{Kind: "full", AvailableCount: 1}, {Kind: "fable", AvailableCount: 2},
			}},
		},
	}
}

func TestFablePreviewUsesOnlyThisAccountsUncappedFableUsage(t *testing.T) {
	now := at(t, 0)
	for _, tc := range []struct{ weekly, fable, gain float64 }{
		{100, 18, 9}, {100, 5, 2.5}, {58, 4, 2}, {5, 0, 0}, {80, 100, 50}, {2, 5, 2},
	} {
		entry := fableAccount(now, tc.weekly, tc.fable)
		doc := Build(Input{
			Identities: []Identity{{Provider: "claude", AuthIndex: "one", Unavailable: true}},
			Snapshot:   qc.Snapshot{Entries: map[string]qc.Entry{qc.Key("claude", "one"): entry}},
			Redeemable: true,
		}, now)
		kinds := doc.Credentials[0].ResetCredits.Kinds
		if len(kinds) != 2 || kinds[0].FablePreview != nil || !kinds[1].Redeemable {
			t.Fatalf("changed other kind or parked credential's offer: %+v", kinds)
		}
		got := kinds[1].FablePreview
		if got == nil || got.EstimatedWeeklyGainPoints != tc.gain || got.WeeklyRemainingPercent != 100-tc.weekly ||
			got.UsedPercent != tc.fable || got.SessionRemainingPercent != nil || got.ObservedAtEpoch != entry.ObservedAt.Unix() ||
			got.WeeklyResetAtEpoch != now.Add(time.Hour).Unix() {
			t.Errorf("usage %+v: preview %+v", tc, got)
		}
	}
}

func TestFablePreviewRequiresComparableNamedReadings(t *testing.T) {
	now := at(t, 0)
	preview := func(e qc.Entry) *FablePreview {
		return fablePreviewOf(record{entry: e, freshest: e.ObservedAt, stale: now.Sub(e.ObservedAt) > time.Hour}, now)
	}
	const scope = "limits/weekly_scoped/Fable"
	for name, change := range map[string]func(*qc.Entry){
		"legacy Opus only": func(e *qc.Entry) {
			e.Quota.Windows["seven_day_opus"] = e.Quota.Windows[scope]
			delete(e.Quota.Windows, scope)
		},
		"wrong scope": func(e *qc.Entry) {
			e.Quota.Windows["limits/weekly_scoped/Opus"] = e.Quota.Windows[scope]
			delete(e.Quota.Windows, scope)
		},
		"ambiguous":      func(e *qc.Entry) { e.Quota.Windows["limits/weekly_scoped/Claude Fable"] = e.Quota.Windows[scope] },
		"missing weekly": func(e *qc.Entry) { delete(e.Quota.Windows, "limits/weekly_all") },
		"no reset":       func(e *qc.Entry) { e.Quota.Windows[scope] = qc.Window{UsedPercent: new(18.0)} },
		"other week": func(e *qc.Entry) {
			e.Quota.Windows[scope] = qc.Window{UsedPercent: new(18.0), ResetsAt: new(now.Add(2 * time.Hour))}
		},
		"expired":     func(e *qc.Entry) { *e.Quota.Windows[scope].ResetsAt = now },
		"truncated":   func(e *qc.Entry) { e.Quota.Truncated = true },
		"failed":      func(e *qc.Entry) { e.Failures = 1 },
		"pending":     func(e *qc.Entry) { e.LastError = "refresh pending" },
		"older reply": func(e *qc.Entry) { e.Quota.ObservedAt = e.ObservedAt.Add(-time.Second) },
		"stale":       func(e *qc.Entry) { e.ObservedAt = now.Add(-2 * time.Hour); e.Quota.ObservedAt = e.ObservedAt },
		"bad weekly":  func(e *qc.Entry) { *e.Quota.Windows["limits/weekly_all"].UsedPercent = 101 },
		"bad Fable":   func(e *qc.Entry) { *e.Quota.Windows[scope].UsedPercent = math.NaN() },
	} {
		e := fableAccount(now, 58, 4)
		change(&e)
		if got := preview(e); got != nil {
			t.Errorf("%s gave %+v", name, got)
		}
	}
	e := fableAccount(now, 58, 4)
	e.Quota.Windows["limits/session"] = qc.Window{UsedPercent: new(41.0)}
	if got := preview(e); got == nil || got.SessionRemainingPercent == nil || *got.SessionRemainingPercent != 59 {
		t.Fatalf("five-hour reading = %+v", got)
	}
}
