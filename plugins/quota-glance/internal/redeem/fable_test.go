package redeem

import (
	"context"
	"testing"
)

func TestFableBaselineFromGrantCheck(t *testing.T) {
	for _, tc := range []struct {
		name, fields, kind, outcome string
		want                        bool
	}{
		{"shared, not scoped", `"limits":[{"kind":"weekly_scoped","percent":18},{"kind":"weekly_all","percent":97.5,"resets_at":"2026-10-08T00:00:00Z"}]`, "fable", "reset", true},
		{"legacy", `"seven_day":{"utilization":97.5,"resets_at":"2026-10-08T00:00:00Z"}`, "fable", "reset", true},
		{"no percentage", `"limits":[{"kind":"weekly_all","resets_at":"2026-10-08T00:00:00Z"}]`, "fable", "reset", false},
		{"no date", `"limits":[{"kind":"weekly_all","percent":97.5}]`, "fable", "reset", false},
		{"out of bounds", `"limits":[{"kind":"weekly_all","percent":130,"resets_at":"2026-10-08T00:00:00Z"}]`, "fable", "reset", false},
		{"ambiguous", `"limits":[{"kind":"weekly_all","percent":97.5,"resets_at":"2026-10-08T00:00:00Z"},{"kind":"weekly_all"}]`, "fable", "reset", false},
		{"full", `"seven_day":{"utilization":97.5,"resets_at":"2026-10-08T00:00:00Z"}`, "full", "reset", false},
		{"refused", `"seven_day":{"utilization":97.5,"resets_at":"2026-10-08T00:00:00Z"}`, "fable", "cooldown", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host := claudeHost("{"+tc.fields+","+mixedStatus()[1:], `{"result":"`+tc.outcome+`"}`)
			clock := newClock()
			result, err := redeemerOn(host, clock).Redeem(context.Background(), "claude", "c", tc.kind)
			if err != nil || result.Outcome != tc.outcome || host.calls(claudeStatusURL) != 1 || host.calls(claudeClaimURL) != 1 {
				t.Fatalf("reading the baseline changed the claim: %+v %v", result, err)
			}
			if b := result.FableBefore; (b != nil) != tc.want || b != nil && (b.RemainingPercent != 2.5 || b.ResetAt.Day() != 8) {
				t.Fatalf("unexpected weekly baseline %+v", b)
			}
			if got, want := !result.FableConfirmedAt.IsZero(), tc.kind == "fable" && tc.outcome == "reset"; got != want {
				t.Fatalf("confirmed = %v, want %v", got, want)
			}
		})
	}
}
