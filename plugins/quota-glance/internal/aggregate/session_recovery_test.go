package aggregate

import (
	"math"
	"strings"
	"testing"
	"time"

	qc "github.com/NoorChasib/cpa-plugins/plugins/quota-cache/client"
)

func TestSessionRecoveryIncludesWeeklyUnlocks(t *testing.T) {
	for _, active := range []bool{false, true} {
		t.Run(map[bool]string{false: "every_weekly_spent", true: "weekly_before_session"}[active], func(t *testing.T) {
			accounts := map[string][]qc.EntryWindow{
				"claude-blocked@example.com.json": {win(qc.WindowSession, 0, time.Time{}), win(qc.WindowWeekly, 100, at(t, 3600))},
			}
			if active {
				accounts["claude-active@example.com.json"] = []qc.EntryWindow{win(qc.WindowSession, 100, at(t, 7200)), win(qc.WindowWeekly, 20, at(t, 86400))}
			}
			row := rowOf(t, buildAccounts(t, accounts, nil), "claude", qc.WindowSession)
			if got := row.Aggregate.SoonestResetInSeconds; got == nil || *got != 3600 {
				t.Fatalf("next recovery = %v; want weekly unlock in 3600s", got)
			}
			wantGain := 100
			if active {
				wantGain = 50
			}
			if row.Aggregate.ProjectedGainPercent != wantGain || row.Aggregate.ReturningAccountCount != 1 {
				t.Fatalf("forecast = %+v; want +%d%% and one returning account", row.Aggregate, wantGain)
			}
			entry := entryOf(t, row, "claude-blocked@example.com.json")
			if !entry.HeldOut || !entry.ResetsNext || entry.RecoveryKind != "weekly" || entry.PoolShare != 0 {
				t.Fatalf("weekly unlock = %+v", entry)
			}
			checkPoolAddsUp(t, "weekly unlock", Document{Providers: []Provider{{ID: "claude", CredentialCount: len(accounts), Rows: []Row{row}}}})
		})
	}
}

func TestSessionRecoveryRequiresBothExhaustedWindows(t *testing.T) {
	for _, offsets := range [][2]int64{{3600, 7200}, {7200, 3600}} {
		row := rowOf(t, buildAccounts(t, map[string][]qc.EntryWindow{
			"claude-blocked@example.com.json": {win(qc.WindowSession, 100, at(t, offsets[0])), win(qc.WindowWeekly, 100, at(t, offsets[1]))},
		}, nil), "claude", qc.WindowSession)
		if !epochIs(row.Aggregate.SoonestResetAtEpoch, at(t, 7200)) || !epochIs(row.Aggregate.FullAtEpoch, at(t, 7200)) {
			t.Fatalf("session and weekly at %v: %+v; want recovery and full at 2h", offsets, row.Aggregate)
		}
	}
}

func TestSessionNamesTheFirstUsableRecoveryBeforeGrouping(t *testing.T) {
	const a, b = "claude-a@example.com.json", "claude-b@example.com.json"
	for _, tc := range []struct {
		name              string
		sessionA, weeklyA int64
		usedA             float64
		want              string
	}{
		{"later in catalog", 3630, 7200, 20, "b resets"},
		{"mixed return after first refill", 7200, 3630, 100, "b resets"},
		{"mixed return before first refill", 7200, 3590, 100, "a becomes available"},
		{"tie in catalog order", 3600, 7200, 20, "a resets"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := rowOf(t, buildAccounts(t, map[string][]qc.EntryWindow{
				a: {win(qc.WindowSession, 50, at(t, tc.sessionA)), win(qc.WindowWeekly, tc.usedA, at(t, tc.weeklyA))},
				b: {win(qc.WindowSession, 50, at(t, 3600)), win(qc.WindowWeekly, 20, at(t, 86400))},
			}, nil), "claude", qc.WindowSession)
			wantTime := min(tc.weeklyA, int64(3600))
			if !epochIs(row.Aggregate.SoonestResetAtEpoch, at(t, wantTime)) || !strings.Contains(row.Aggregate.Subtext, tc.want+" in ") {
				t.Errorf("want %q at +%ds: %+v", tc.want, wantTime, row.Aggregate)
			}
			first, second := entryOf(t, row, a), entryOf(t, row, b)
			if !first.ResetsNext || !second.ResetsNext || first.RecoveryShare <= 0 || second.RecoveryShare <= 0 ||
				math.Abs(first.RecoveryShare+second.RecoveryShare-row.Aggregate.ProjectedGainFraction) > 1e-12 {
				t.Fatalf("missing grouped shares: %+v", row.Entries)
			}
		})
	}
}

func TestGroupedSessionMustWaitForBothLimits(t *testing.T) {
	for _, offsets := range [][2]int64{{3600, 3630}, {3630, 3600}} {
		row := rowOf(t, buildAccounts(t, map[string][]qc.EntryWindow{
			"claude-a@example.com.json": {win(qc.WindowSession, 100, at(t, offsets[0])), win(qc.WindowWeekly, 100, at(t, offsets[1]))},
		}, nil), "claude", qc.WindowSession)
		if !epochIs(row.Aggregate.SoonestResetAtEpoch, at(t, 3630)) || row.Aggregate.SoonestResetInSeconds == nil || *row.Aggregate.SoonestResetInSeconds != 3630 {
			t.Errorf("first reset alone gave capacity with offsets %v: %+v", offsets, row.Aggregate)
		}
	}
}

func TestTinySessionGainsHaveNamedShares(t *testing.T) {
	row := rowOf(t, buildAccounts(t, map[string][]qc.EntryWindow{
		"claude-a@example.com.json": {win(qc.WindowSession, 6e-8, at(t, 3600))},
		"claude-b@example.com.json": {win(qc.WindowSession, 6e-8, at(t, 3600))},
		"claude-c@example.com.json": {win(qc.WindowSession, 50, at(t, 7200))},
	}, nil), "claude", qc.WindowSession)
	if !epochIs(row.Aggregate.SoonestResetAtEpoch, at(t, 3600)) || !strings.Contains(row.Aggregate.Subtext, "a resets") || row.Aggregate.ProjectedGainFraction <= 0 {
		t.Fatalf("missing first recovery: %+v", row.Aggregate)
	}
	for _, id := range []string{"claude-a@example.com.json", "claude-b@example.com.json"} {
		entry := entryOf(t, row, id)
		if !entry.ResetsNext || entry.RecoveryShare <= 0 || math.Abs(2*entry.RecoveryShare-row.Aggregate.ProjectedGainFraction) > 1e-16 {
			t.Errorf("missing tiny gain for %s: %+v", id, entry)
		}
	}
	if entryOf(t, row, "claude-c@example.com.json").ResetsNext {
		t.Fatal("included later refill")
	}
}

func TestSessionWeeklyUnlockRecomputesTheMean(t *testing.T) {
	row := rowOf(t, buildAccounts(t, map[string][]qc.EntryWindow{
		"claude-active@example.com.json":  {win(qc.WindowSession, 20, at(t, 10800)), win(qc.WindowWeekly, 20, at(t, 86400))},
		"claude-blocked@example.com.json": {win(qc.WindowSession, 60, at(t, 7200)), win(qc.WindowWeekly, 100, at(t, 3600))},
	}, nil), "claude", qc.WindowSession)
	// More usable capacity, but the mean becomes (80 + 40)/2 = 60%, below
	// today's 80%. Announce the account returning without inventing a gain.
	if row.Aggregate.RemainingPercent != 80 || row.Aggregate.ProjectedGainPercent != 0 || row.Aggregate.ReturningAccountCount != 1 {
		t.Fatalf("forecast = %+v", row.Aggregate)
	}
	if !epochIs(row.Aggregate.SoonestResetAtEpoch, at(t, 3600)) || !epochIs(row.Aggregate.FullAtEpoch, at(t, 10800)) {
		t.Fatalf("forecast times = %+v", row.Aggregate)
	}
}

func TestSessionUsesTheFirstWeeklyEvenWhenItsUnlockIsUnknown(t *testing.T) {
	row := rowOf(t, buildAccounts(t, map[string][]qc.EntryWindow{
		"claude-a": {win(qc.WindowSession, 60, at(t, 3600)), win(qc.WindowWeekly, 100, time.Time{}), win(qc.WindowWeekly, 0, at(t, 7200))},
	}, nil), "claude", qc.WindowSession)
	if !row.Entries[0].HeldOut || row.Aggregate.SoonestResetAtEpoch != nil || row.Aggregate.FullAtEpoch != nil || row.Entries[0].ResetsNext {
		t.Fatalf("a duplicate weekly supplied a false unlock: %+v", row)
	}
}

func TestSessionWeeklyUnlockAfterSessionTurnover(t *testing.T) {
	row := rowOf(t, buildAccounts(t, map[string][]qc.EntryWindow{
		"claude-blocked@example.com.json": {win(qc.WindowSession, 100, at(t, -300)), win(qc.WindowWeekly, 100, at(t, 3600))},
	}, nil), "claude", qc.WindowSession)
	if row.Aggregate.RemainingPercent != 0 {
		t.Fatal("forecast changed the current quota reading")
	}
	if !epochIs(row.Aggregate.SoonestResetAtEpoch, at(t, 3600)) || !epochIs(row.Aggregate.FullAtEpoch, at(t, 3600)) {
		t.Fatalf("turnover recovery = %+v; want recovery and full at the weekly reset", row.Aggregate)
	}
	if row.Aggregate.ProjectedGainPercent != 100 || row.Aggregate.ReturningAccountCount != 1 {
		t.Fatalf("turnover gain = %+v; want a full returning account", row.Aggregate)
	}
}

func TestSessionForecastDoesNotNameAnElapsedResetAsANewRecovery(t *testing.T) {
	row := rowOf(t, buildAccounts(t, map[string][]qc.EntryWindow{
		"claude-elapsed@example.com.json": {win(qc.WindowSession, 100, at(t, -300)), win(qc.WindowWeekly, 20, at(t, 86400))},
		"claude-next@example.com.json":    {win(qc.WindowSession, 100, at(t, 3600)), win(qc.WindowWeekly, 20, at(t, 86400))},
	}, nil), "claude", qc.WindowSession)
	if !epochIs(row.Aggregate.SoonestResetAtEpoch, at(t, 3600)) || !entryOf(t, row, "claude-next@example.com.json").ResetsNext {
		t.Fatalf("next recovery = %+v", row)
	}
	if entryOf(t, row, "claude-elapsed@example.com.json").ResetsNext {
		t.Fatal("elapsed reset was attributed to an unrelated future event")
	}
}
