package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/quota-glance/internal/aggregate"
	"github.com/NoorChasib/cpa-plugins/plugins/quota-glance/internal/redeem"
	"github.com/NoorChasib/cpa-plugins/plugins/quota-glance/internal/source"
)

func TestFixtureUsesTheDefaultBalanceWarning(t *testing.T) {
	const path = "../../testdata/snapshots/degraded-states.json"
	files, err := rosterFor(path, "")
	if err != nil {
		t.Fatal(err)
	}
	result := source.Read(t.Context(), roster{files: files}, path)
	if result.Reason != "" {
		t.Fatal(result.Reason)
	}
	doc := fixtureDocument(result, time.Unix(1789012800, 0).UTC(), false)
	if len(doc.Balances) != 1 {
		t.Fatalf("balances=%v", doc.Balances)
	}
	b := doc.Balances[0]
	if b.RemainingText != "$3.20" || b.WarnBelow != 5 || b.Level != "low" {
		t.Fatalf("balance=%+v", b)
	}
}

func TestCreditFixturePrecedence(t *testing.T) {
	const path = "../../testdata/snapshots/degraded-states.json"
	missing := source.Result{CreditsError: aggregate.CreditsMissing, OpenAICreditsError: aggregate.CreditsMissing, GoogleCreditsError: aggregate.CreditsMissing}
	result := fixtureCredits(path, "", missing)
	if result.Credits == nil || result.OpenAICredits == nil || result.GoogleCredits == nil ||
		result.OpenAICredits.APICredits.Provider != "openai-api" || result.GoogleCredits.APICredits.Provider != "google-cloud" {
		t.Fatal("expected all three distinct published states")
	}
	result.OpenAICreditsError = aggregate.CreditsAbandoned
	result.GoogleCreditsError = aggregate.CreditsUnreadable
	override := filepath.Join(t.TempDir(), "invalid.json")
	if got := fixtureCredits(path, override, result); got.Credits != nil || got.CreditsError != aggregate.CreditsMissing ||
		got.OpenAICreditsError != aggregate.CreditsAbandoned || got.GoogleCreditsError != aggregate.CreditsUnreadable {
		t.Fatal("missing explicit state or existing error was hidden")
	}
	if err := os.WriteFile(override, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := fixtureCredits(path, override, result); got.Credits != nil || got.CreditsError != aggregate.CreditsUnreadable {
		t.Fatal("malformed override was hidden")
	}
}

func TestStandInErrorEndings(t *testing.T) {
	for name, want := range map[string]error{
		"outcome_unknown": redeem.ErrOutcomeUnknown, "retry_window_closed": redeem.ErrRetryWindowClosed,
		"provider_rate_limited": redeem.ErrRateLimited, "provider_refused": redeem.ErrRefused,
		"provider_unavailable": redeem.ErrUnavailable, "already_in_flight": redeem.ErrInFlight,
		"credential_unusable": redeem.ErrNoAccessToken, "other_kind_unresolved": redeem.ErrOtherKindUnresolved,
		"invalid_kind": redeem.ErrInvalidKind,
	} {
		fake, err := standInFor(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fake.Redeem(t.Context(), "claude", "fixture", "full"); !errors.Is(err, want) {
			t.Errorf("%s: got %v, want %v", name, err, want)
		}
	}
	if fake, err := standInFor("unknown"); fake != nil || err == nil {
		t.Fatal("unknown ending accepted")
	}
}
