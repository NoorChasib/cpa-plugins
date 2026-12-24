// Command fixtureserve serves a snapshot fixture through the real plugin
// handler, so the routes can be exercised with curl without a CPA instance.
//
// It is a development tool: it stands in for CPA's request dispatch and nothing
// else. The handler, the document, the token check, and the ETag are the
// production ones. It never contacts a provider: with -redeem set, a press on
// the button is answered by a stand-in that returns the ending named, so each
// one can be looked at without spending anything.
//
// Quota Cache's published credit state is read from -credits. By default that
// is the file beside the snapshot, where the plugin reads it, or, for a
// fixture with none there, Quota Cache's own committed state for the fixture
// of the same name. Its OpenAI API credit state and its Google Cloud credit
// state are found the same way, beside the snapshot or else Quota Cache's
// committed one for the fixture, with no flag of their own. The API credit
// cards are read-only: their values are edited on Quota Cache's page, and the
// retired settings routes answer 410 here too.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	qc "github.com/NoorChasib/cpa-plugins/plugins/quota-cache/client"
	"github.com/NoorChasib/cpa-plugins/plugins/quota-glance/internal/aggregate"
	"github.com/NoorChasib/cpa-plugins/plugins/quota-glance/internal/api"
	"github.com/NoorChasib/cpa-plugins/plugins/quota-glance/internal/protocol"
	"github.com/NoorChasib/cpa-plugins/plugins/quota-glance/internal/redeem"
	"github.com/NoorChasib/cpa-plugins/plugins/quota-glance/internal/source"
)

type roster struct{ files []protocol.HostAuthFileEntry }

func (r roster) ListAuth(context.Context) ([]protocol.HostAuthFileEntry, error) { return r.files, nil }

func main() {
	snapshot := flag.String("snapshot", "testdata/snapshots/seven-credentials.json", "snapshot fixture to serve")
	rosterPath := flag.String("roster", "", "host.auth.list fixture: a JSON array of auth entries. Defaults to one plain entry per snapshot entry.")
	token := flag.String("token", "dev-token", "fallback web token for the public summary route")
	addr := flag.String("addr", "127.0.0.1:8787", "listen address")
	epoch := flag.Int64("now", 1789012800, "build clock, in Unix seconds")
	ending := flag.String("redeem", "", "answer every confirmed redeem with this ending and offer the button: "+
		"an outcome (reset, nothingToReset, noCredit, failed, notLimited, cooldown, paused, ineligible, alreadyUsed), "+
		"a reset whose CPA cooldown was not cleared (cooldownFailed, cooldownUnsupported, cooldownUnconfirmed) "+
		"or an error (outcome_unknown, retry_window_closed, provider_rate_limited, provider_refused, provider_unavailable, already_in_flight, credential_unusable, "+
		"other_kind_unresolved, invalid_kind). "+
		"Empty leaves redemption off")
	creditsPath := flag.String("credits", "", "Quota Cache's published credit state. Defaults to the file beside the snapshot, "+
		"else Quota Cache's committed state for the fixture of the same name, when there is one")
	flag.Parse()
	stand, err := standInFor(*ending)
	if err != nil {
		log.Fatal(err)
	}

	now := time.Unix(*epoch, 0).UTC()
	files, err := rosterFor(*snapshot, *rosterPath)
	if err != nil {
		log.Fatal(err)
	}
	result := source.Read(context.Background(), roster{files: files}, *snapshot)
	if result.Reason != "" {
		log.Printf("snapshot could not be read: %s", result.Reason)
		os.Exit(1)
	}
	credits, creditsError := creditsFor(*snapshot, *creditsPath, result)
	if creditsError != "" {
		log.Printf("no usable credit state from Quota Cache (%s); the API credit card lists its organizations without figures", creditsError)
	}
	openAICredits, openAICreditsError := openAICreditsFor(*snapshot, result)
	googleCredits, googleCreditsError := googleCreditsFor(*snapshot, result)
	served := api.New("quota-glance", *token)
	served.Publish(aggregate.Build(aggregate.Input{
		Warmup:             result.Warmup,
		Snapshot:           result.Snapshot,
		Identities:         result.Identities,
		StaleAfter:         45 * time.Minute,
		Redeemable:         stand != nil,
		Credits:            credits,
		CreditsError:       creditsError,
		OpenAICredits:      openAICredits,
		OpenAICreditsError: openAICreditsError,
		GoogleCredits:      googleCredits,
		GoogleCreditsError: googleCreditsError,
	}, now), api.Health{Version: "fixtureserve", CachePath: *snapshot, StaleAfter: "45m"})
	if stand != nil {
		served.SetRedeemer(stand)
		served.SetRefresher(refreshStandIn{})
	}

	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		// The redeem body, bounded well past what the route accepts so the
		// route's own size check is the one that answers.
		body, _ := io.ReadAll(io.LimitReader(r.Body, 64<<10))
		res := served.Handle(protocol.ManagementRequest{
			Method: r.Method, Path: r.URL.Path, Headers: r.Header, Query: r.URL.Query(), Body: body,
		}, time.Now())
		for name, values := range res.Headers {
			for _, value := range values {
				w.Header().Add(name, value)
			}
		}
		w.WriteHeader(res.StatusCode)
		_, _ = w.Write(res.Body)
	})
	fmt.Printf("serving %s on http://%s\n", *snapshot, *addr)
	fmt.Printf("  page     http://%s/v0/resource/plugins/quota-glance/app\n", *addr)
	fmt.Printf("  document http://%s/v0/management/plugins/quota-glance/summary\n", *addr)
	fmt.Printf("  fallback http://%s/v0/resource/plugins/quota-glance/summary  (Bearer %s)\n", *addr, *token)
	if stand != nil {
		fmt.Printf("  redeem   POST http://%s/v0/management/plugins/quota-glance/redeem  (answers %q, contacts nothing)\n", *addr, *ending)
		fmt.Printf("  spend    GET http://%s/v0/resource/plugins/quota-glance/spend  (Bearer %s + X-Quota-Glance-Spend)\n", *addr, *token)
	}
	fmt.Println("  (CPA authenticates the management tree in production; this stand-in does not)")
	log.Fatal(http.ListenAndServe(*addr, nil))
}

// creditsFor is the credit state to build with: the -credits file when one is
// named, else what source.Read found beside the snapshot, else Quota Cache's
// committed state for a fixture of the same name. Its error is the card's
// CreditsError.
func creditsFor(snapshotPath, creditsPath string, result source.Result) (*qc.CreditState, string) {
	if creditsPath == "" {
		if result.CreditsError != aggregate.CreditsMissing {
			return result.Credits, result.CreditsError
		}
		name := strings.TrimSuffix(filepath.Base(snapshotPath), ".json") + ".credits.json"
		candidate := filepath.Join(filepath.Dir(snapshotPath), "..", "..", "..", "quota-cache", "internal", "credits", "testdata", "golden", name)
		if _, err := os.Stat(candidate); err != nil {
			return nil, aggregate.CreditsMissing
		}
		creditsPath = candidate
	}
	state, err := qc.LoadCredits(creditsPath)
	switch {
	case errors.Is(err, qc.ErrCreditsMissing):
		return nil, aggregate.CreditsMissing
	case err != nil:
		return nil, aggregate.CreditsUnreadable
	}
	return state, ""
}

// openAICreditsFor is the OpenAI API credit state to build with: what
// source.Read found beside the snapshot unless there was none, else Quota
// Cache's committed OpenAI state for a fixture of the same name, when there is
// one. Without either the document has no OpenAI card, as an install that
// lists no OpenAI organization has none.
func openAICreditsFor(snapshotPath string, result source.Result) (*qc.CreditState, string) {
	if result.OpenAICreditsError != aggregate.CreditsMissing {
		return result.OpenAICredits, result.OpenAICreditsError
	}
	return committedStateFor(snapshotPath, ".openai-credits.json")
}

// googleCreditsFor is the Google Cloud credit state to build with, found as
// openAICreditsFor finds the OpenAI one: beside the snapshot, else Quota
// Cache's committed Google state for a fixture of the same name. Without
// either the document has no Google card, as an install that lists no Cloud
// Billing account has none.
func googleCreditsFor(snapshotPath string, result source.Result) (*qc.CreditState, string) {
	if result.GoogleCreditsError != aggregate.CreditsMissing {
		return result.GoogleCredits, result.GoogleCreditsError
	}
	return committedStateFor(snapshotPath, ".google-credits.json")
}

// committedStateFor is Quota Cache's committed credit state for the fixture
// of the snapshot's name, the file whose name ends in suffix, and the error a
// card takes without it.
func committedStateFor(snapshotPath, suffix string) (*qc.CreditState, string) {
	name := strings.TrimSuffix(filepath.Base(snapshotPath), ".json") + suffix
	state, err := qc.LoadCredits(filepath.Join(filepath.Dir(snapshotPath), "..", "..", "..", "quota-cache", "internal", "credits", "testdata", "golden", name))
	switch {
	case errors.Is(err, qc.ErrCreditsMissing):
		return nil, aggregate.CreditsMissing
	case err != nil:
		return nil, aggregate.CreditsUnreadable
	}
	return state, ""
}

// standIn answers every press with one fixed ending, in place of a redeemer
// that would reach a provider.
type standIn struct {
	result redeem.Result
	err    error
}

func (s standIn) Redeem(_ context.Context, _, _, kind string) (redeem.Result, error) {
	// The real redeemer names the instant its unresolved claim stops being
	// repeated. Ten minutes from the press is what a first unknown answer
	// would say.
	switch s.err {
	case redeem.ErrOutcomeUnknown:
		return redeem.Result{MayHaveSpent: true, Kind: kind}, &redeem.OutcomeUnknownError{RetryUntil: time.Now().Add(10 * time.Minute)}
	case redeem.ErrOtherKindUnresolved:
		// An earlier press of another kind, still unknown, with most of its
		// window left: a Fable one, unless this press is itself for Fable.
		pending := qc.ResetKindFable
		if kind == qc.ResetKindFable {
			pending = qc.ResetKindFull
		}
		return redeem.Result{}, &redeem.OtherKindUnresolvedError{Kind: pending, RetryUntil: time.Now().Add(8 * time.Minute)}
	}
	// The kind the press named is the kind the real redeemer spends.
	result := s.result
	result.Kind = kind
	return result, s.err
}

// refreshStandIn says Quota Cache was asked to refresh, now, and writes
// nothing: there is no Quota Cache here to read it.
type refreshStandIn struct{}

func (refreshStandIn) RequestRefresh(string, string) (time.Time, bool) { return time.Now(), true }

// standInFor maps a -redeem value onto the ending the real redeemer would
// produce: an outcome, or the error the API turns into that code.
func standInFor(ending string) (*standIn, error) {
	switch ending {
	case "":
		return nil, nil
	// alreadyUsed as the press after an unknown outcome hears it, which is
	// the earlier spend confirmed.
	case redeem.OutcomeReset, redeem.OutcomeAlreadyUsed:
		return &standIn{result: redeem.Result{Outcome: ending, WindowsReset: 2, RemainingCount: 1, Cooldown: redeem.CooldownCleared, MayHaveSpent: true}}, nil
	case redeem.OutcomeNothingToReset:
		return &standIn{result: redeem.Result{Outcome: ending, WindowsReset: 2, RemainingCount: 1, MayHaveSpent: true}}, nil
	// A reset the provider confirmed, and CPA's cooldown on the credential
	// not cleared after it.
	case "cooldownFailed", "cooldownUnsupported", "cooldownUnconfirmed":
		cooldown := map[string]string{
			"cooldownFailed": redeem.CooldownFailed, "cooldownUnsupported": redeem.CooldownUnsupported,
			"cooldownUnconfirmed": redeem.CooldownUnconfirmed,
		}[ending]
		return &standIn{result: redeem.Result{Outcome: redeem.OutcomeReset, WindowsReset: 2, RemainingCount: 1, Cooldown: cooldown, MayHaveSpent: true}}, nil
	case redeem.OutcomeNoCredit, redeem.OutcomeFailed, redeem.OutcomeNotLimited,
		redeem.OutcomeCooldown, redeem.OutcomePaused, redeem.OutcomeIneligible:
		return &standIn{result: redeem.Result{Outcome: ending, RemainingCount: 2}}, nil
	}
	for code, err := range map[string]error{
		"outcome_unknown":       redeem.ErrOutcomeUnknown,
		"retry_window_closed":   redeem.ErrRetryWindowClosed,
		"provider_rate_limited": redeem.ErrRateLimited,
		"provider_refused":      redeem.ErrRefused,
		"provider_unavailable":  redeem.ErrUnavailable,
		"already_in_flight":     redeem.ErrInFlight,
		"credential_unusable":   redeem.ErrNoAccessToken,
		"other_kind_unresolved": redeem.ErrOtherKindUnresolved,
		// The redeemer's own guard; the document check answers a press
		// whose kind does not fit before it would ever get here.
		"invalid_kind": redeem.ErrInvalidKind,
	} {
		if code == ending {
			return &standIn{err: err}, nil
		}
	}
	return nil, fmt.Errorf("-redeem %q is not an ending this stand-in knows", ending)
}

// rosterFor stands in for host.auth.list.
//
// Derived from the snapshot by default: every credential in the fixture, in an
// order that is deliberately not the display order. A roster file overrides
// that, because the roster carries facts the snapshot cannot — disabled,
// unavailable, a credential CPA knows about that quota-cache has never polled,
// and `recent_requests`, the routing activity under each address — and those
// are exactly the states worth looking at a page for. A derived roster carries
// no activity, so the page renders as it does against a CPA that reports none:
// pass -roster to see the strips.
func rosterFor(snapshotPath, rosterPath string) ([]protocol.HostAuthFileEntry, error) {
	if rosterPath != "" {
		raw, err := os.ReadFile(rosterPath)
		if err != nil {
			return nil, fmt.Errorf("roster fixture: %w", err)
		}
		files := []protocol.HostAuthFileEntry{}
		if err := json.Unmarshal(raw, &files); err != nil {
			return nil, fmt.Errorf("roster fixture: %w", err)
		}
		return files, nil
	}
	snapshot := source.Read(context.Background(), nil, snapshotPath)
	files := []protocol.HostAuthFileEntry{}
	for _, entry := range snapshot.Snapshot.Entries {
		// OpenRouter is read with quota-cache's own management key, and an
		// API credit item is a Console organization from quota-cache's own
		// configuration; neither is ever in CPA's roster, and listing one
		// would invent a credential.
		if entry.Provider == "openrouter" || entry.Provider == qc.ProviderAnthropicAPI {
			continue
		}
		files = append(files, protocol.HostAuthFileEntry{
			AuthIndex: entry.AuthIndex, Provider: entry.Provider, Name: entry.AuthIndex,
		})
	}
	return files, nil
}
