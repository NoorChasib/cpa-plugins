package quota

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/client"
	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/internal/protocol"
)

const expectedClaudeOAuthBeta = "oauth-2025-04-20"

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

type fakeDoer struct {
	request  protocol.HostHTTPRequest
	response protocol.HostHTTPResponse
	err      error
}

func (f *fakeDoer) HTTPDo(_ context.Context, request protocol.HostHTTPRequest) (protocol.HostHTTPResponse, error) {
	f.request = request
	return f.response, f.err
}

var now = time.Date(2026, time.September, 4, 22, 0, 0, 0, time.UTC)

func TestClaudeKeepsRegularSevenDayProjection(t *testing.T) {
	body := `{"five_hour":{"utilization":99.0,"resets_at":"2026-09-04T23:30:00+00:00"},"seven_day":{"utilization":14.0,"resets_at":"2026-09-09T10:00:00.438310+00:00","limit_dollars":null},"seven_day_opus":{"utilization":100.0},"limits":[]}`
	doer := &fakeDoer{response: protocol.HostHTTPResponse{StatusCode: 200, Body: []byte(body)}}
	observation, err := Fetch(context.Background(), doer, "claude", []byte(`{"access_token":"tok-secret","refresh_token":"r"}`), now)
	if err != nil {
		t.Fatal(err)
	}
	if observation.Percent != 14 || observation.Provider != "claude" || !observation.ObservedAt.Equal(now) {
		t.Fatalf("observation=%+v", observation)
	}
	if want := time.Date(2026, time.September, 9, 10, 0, 0, 438310000, time.UTC); !observation.ResetAt.Equal(want) {
		t.Fatalf("reset=%s want %s", observation.ResetAt, want)
	}
	if doer.request.URL != claudeUsageURL || doer.request.Headers["Authorization"][0] != "Bearer tok-secret" || doer.request.Headers["anthropic-beta"][0] != expectedClaudeOAuthBeta {
		t.Fatalf("request=%+v", doer.request)
	}
}

func TestCodexSelectsExactWeeklyWindowAndUnixReset(t *testing.T) {
	body := `{"plan_type":"pro","rate_limit":{"allowed":true,"primary_window":{"used_percent":25,"limit_window_seconds":604800,"reset_after_seconds":380992,"reset_at":1788913971},"secondary_window":{"used_percent":90,"limit_window_seconds":18000,"reset_at":1788500000}},"additional_rate_limits":[{"limit_name":"code_review","rate_limit":{"primary_window":{"used_percent":100,"limit_window_seconds":604800}}}]}`
	doer := &fakeDoer{response: protocol.HostHTTPResponse{StatusCode: 200, Body: []byte(body)}}
	observation, err := Fetch(context.Background(), doer, "codex", []byte(`{"access_token":"tok","account_id":"acct-1"}`), now)
	if err != nil {
		t.Fatal(err)
	}
	if observation.Percent != 25 || !observation.ResetAt.Equal(time.Unix(1788913971, 0).UTC()) {
		t.Fatalf("observation=%+v", observation)
	}
	if doer.request.Headers["Chatgpt-Account-Id"][0] != "acct-1" || !strings.HasPrefix(doer.request.Headers["User-Agent"][0], "codex_cli_rs/") {
		t.Fatalf("request headers=%v", doer.request.Headers)
	}
}

func TestCodexResolvesAccountIDFromIDTokenAndRelativeReset(t *testing.T) {
	claims := base64.RawURLEncoding.EncodeToString([]byte(`{"https://api.openai.com/auth":{"chatgpt_account_id":"acct-jwt"}}`))
	auth := `{"tokens":{"access_token":"tok","id_token":"h.` + claims + `.s"}}`
	body := `{"rate_limits":{"primary":{"usedPercent":97.5,"windowMinutes":10080,"resetAfterSeconds":3600.4}}}`
	doer := &fakeDoer{response: protocol.HostHTTPResponse{StatusCode: 200, Body: []byte(body)}}
	observation, err := Fetch(context.Background(), doer, "codex", []byte(auth), now)
	if err != nil {
		t.Fatal(err)
	}
	if doer.request.Headers["Chatgpt-Account-Id"][0] != "acct-jwt" {
		t.Fatalf("account id not resolved from id_token: %v", doer.request.Headers)
	}
	if observation.Percent != 97.5 || !observation.ResetAt.Equal(now.Add(time.Hour)) {
		t.Fatalf("observation=%+v", observation)
	}
}

func TestCodexWithoutAccountIDFailsBeforeHTTP(t *testing.T) {
	doer := &fakeDoer{}
	_, err := Fetch(context.Background(), doer, "codex", []byte(`{"access_token":"tok"}`), now)
	if !errors.Is(err, ErrNoAccountID) || doer.request.URL != "" {
		t.Fatalf("err=%v request=%+v", err, doer.request)
	}
}

func TestXAIReadsUnifiedCreditsAndPeriodEnd(t *testing.T) {
	body := `{"config":{"creditUsagePercent":28.0,"currentPeriod":{"type":"USAGE_PERIOD_TYPE_WEEKLY","start":"2026-09-01T19:33:46.436099+00:00","end":"2026-09-08T19:33:46.436099+00:00"},"isUnifiedBillingUser":true,"productUsage":[{"product":"BUILD","usagePercent":28.0}]}}`
	doer := &fakeDoer{response: protocol.HostHTTPResponse{StatusCode: 200, Body: []byte(body)}}
	observation, err := Fetch(context.Background(), doer, "xai", []byte(`{"access_token":"tok","sub":"user-123","id_token":"x"}`), now)
	if err != nil {
		t.Fatal(err)
	}
	if observation.Percent != 28 || !observation.ResetAt.Equal(time.Date(2026, time.September, 8, 19, 33, 46, 436099000, time.UTC)) {
		t.Fatalf("observation=%+v", observation)
	}
	if doer.request.URL != "https://cli-chat-proxy.grok.com/v1/billing?format=credits" || doer.request.Headers["X-XAI-Token-Auth"][0] != xaiTokenAuthHeader || doer.request.Headers["x-userid"][0] != "user-123" {
		t.Fatalf("request=%+v", doer.request)
	}
}

func TestXAIExplicitZeroFallsBackToBillingPeriodEnd(t *testing.T) {
	body := `{"config":{"credit_usage_percent":0,"billingPeriodEnd":"2026-09-08T00:00:00Z"}}`
	doer := &fakeDoer{response: protocol.HostHTTPResponse{StatusCode: 200, Body: []byte(body)}}
	observation, err := Fetch(context.Background(), doer, "xai", []byte(`{"access_token":"tok"}`), now)
	if err != nil {
		t.Fatal(err)
	}
	if !observation.ObservedAt.Equal(now) || observation.Percent != 0 || !observation.ResetAt.Equal(time.Date(2026, time.September, 8, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("observation=%+v", observation)
	}
	if _, ok := doer.request.Headers["x-userid"]; ok {
		t.Fatalf("x-userid must be omitted when sub is absent: %v", doer.request.Headers)
	}
}

func TestErrorsAreStaticAndNeverEchoBodiesOrTokens(t *testing.T) {
	secret := "SECRET-TOKEN-VALUE"
	cases := []struct {
		name     string
		provider string
		auth     string
		response protocol.HostHTTPResponse
		err      error
		want     error
	}{
		{"unsupported", "gemini", `{"access_token":"` + secret + `"}`, protocol.HostHTTPResponse{}, nil, ErrUnsupportedProvider},
		{"no token", "claude", `{"refresh_token":"x"}`, protocol.HostHTTPResponse{}, nil, ErrNoAccessToken},
		{"http 401", "claude", `{"access_token":"` + secret + `"}`, protocol.HostHTTPResponse{StatusCode: 401, Body: []byte(`{"error":"bad ` + secret + `"}`)}, nil, HTTPStatusError{StatusCode: 401}},
		{"invalid json", "claude", `{"access_token":"` + secret + `"}`, protocol.HostHTTPResponse{StatusCode: 200, Body: []byte(`not json ` + secret)}, nil, ErrInvalidResponse},
		{"trailing json", "claude", `{"access_token":"` + secret + `"}`, protocol.HostHTTPResponse{StatusCode: 200, Body: []byte(`{"seven_day":{"utilization":1}} {}`)}, nil, ErrInvalidResponse},
		{"missing window", "claude", `{"access_token":"` + secret + `"}`, protocol.HostHTTPResponse{StatusCode: 200, Body: []byte(`{"five_hour":{"utilization":null}}`)}, nil, ErrNoWeeklyWindow},
		{"non weekly codex", "codex", `{"access_token":"` + secret + `","account_id":"a"}`, protocol.HostHTTPResponse{StatusCode: 200, Body: []byte(`{"rate_limit":{"primary_window":{"used_percent":null,"limit_window_seconds":18000}}}`)}, nil, ErrNoWeeklyWindow},
		{"xai no config", "xai", `{"access_token":"` + secret + `"}`, protocol.HostHTTPResponse{StatusCode: 200, Body: []byte(`{"error":"` + secret + `"}`)}, nil, ErrNoWeeklyWindow},
		{"transport", "claude", `{"access_token":"` + secret + `"}`, protocol.HostHTTPResponse{}, errors.New("dial failed"), nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doer := &fakeDoer{response: tc.response, err: tc.err}
			_, err := Fetch(context.Background(), doer, tc.provider, []byte(tc.auth), now)
			if err == nil {
				t.Fatal("expected error")
			}
			if tc.want != nil && !errors.Is(err, tc.want) && err.Error() != tc.want.Error() {
				t.Fatalf("err=%v want %v", err, tc.want)
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("error leaked secret: %v", err)
			}
		})
	}
}

func TestPercentIsClamped(t *testing.T) {
	body := `{"seven_day":{"utilization":143.2,"resets_at":"bad"}}`
	doer := &fakeDoer{response: protocol.HostHTTPResponse{StatusCode: 200, Body: []byte(body)}}
	observation, err := Fetch(context.Background(), doer, "claude", []byte(`{"access_token":"tok"}`), now)
	if err != nil {
		t.Fatal(err)
	}
	if observation.Percent != 100 || !observation.ResetAt.IsZero() {
		t.Fatalf("observation=%+v", observation)
	}
}

// routingDoer answers per URL and records every request, so a test can tell
// whether the reset-credit inventory was asked for at all.
type routingDoer struct {
	bodies map[string]string
	status map[string]int
	err    map[string]error
	urls   []string
}

func (r *routingDoer) HTTPDo(_ context.Context, request protocol.HostHTTPRequest) (protocol.HostHTTPResponse, error) {
	r.urls = append(r.urls, request.URL)
	if err := r.err[request.URL]; err != nil {
		return protocol.HostHTTPResponse{}, err
	}
	status := r.status[request.URL]
	if status == 0 {
		status = 200
	}
	return protocol.HostHTTPResponse{StatusCode: status, Body: []byte(r.bodies[request.URL])}, nil
}

func (r *routingDoer) asked(url string) bool {
	return slices.Contains(r.urls, url)
}

const codexUsageWithBankedResets = `{"plan_type":"pro","rate_limit":{"primary_window":{"used_percent":40,"limit_window_seconds":604800}},"rate_limit_reset_credits":{"available_count":2}}`

// codexInventory polls a Codex account whose usage response banks two resets
// and whose inventory endpoint answers with body, and returns the reset
// credits that reached the snapshot. The inventory is an ornament on the
// poll, so every case also checks that the poll itself came through whole.
func codexInventory(t *testing.T, body string) *client.ResetCredits {
	t.Helper()
	doer := &routingDoer{bodies: map[string]string{codexUsageURL: codexUsageWithBankedResets, codexResetCreditsURL: body}}
	observation, err := Fetch(context.Background(), doer, "codex", []byte(`{"access_token":"tok","account_id":"acct-1"}`), now)
	if err != nil {
		t.Fatal(err)
	}
	if observation.Percent != 40 || !observation.ObservedAt.Equal(now) {
		t.Fatalf("the usage observation was damaged by the inventory: %+v", observation)
	}
	credits := observation.Quota.ResetCredits
	if credits == nil || credits.AvailableCount != 2 {
		t.Fatalf("reset credits = %+v; want the usage response's count of 2", credits)
	}
	return credits
}

// expiryStrings renders expiries as the snapshot writes them, so a test can
// state a whole ordered list, and that every entry is UTC, in one comparison.
func expiryStrings(expiries []time.Time) []string {
	if expiries == nil {
		return nil
	}
	out := make([]string, 0, len(expiries))
	for _, at := range expiries {
		raw, _ := json.Marshal(at)
		out = append(out, strings.Trim(string(raw), `"`))
	}
	return out
}

// The count rides along on the usage response, and the inventory dates each
// credit that can still be spent, soonest first. A redeemed credit and one
// that has already lapsed both carry dates, and neither may be listed or set
// the headline.
func TestCodexBanksResetCountAndDatesEverySpendableCredit(t *testing.T) {
	credits := codexInventory(t, `{"available_count":2,"credits":[`+
		`{"id":"c1","status":"redeemed","expires_at":"2026-09-05T00:00:00Z"},`+
		`{"id":"c2","status":"available","expires_at":"2026-09-20T00:00:00Z"},`+
		`{"id":"c3","status":"available","expires_at":"2026-09-01T00:00:00Z"},`+
		`{"id":"c4","status":"available","expires_at":"2026-09-11T00:00:00Z"}]}`)
	// c3 is available but already expired at the poll instant, and c1 is not
	// spendable at all, so c4 is the soonest deadline that means anything.
	want := time.Date(2026, time.September, 11, 0, 0, 0, 0, time.UTC)
	if credits.SoonestExpiry == nil || !credits.SoonestExpiry.Equal(want) {
		t.Fatalf("soonest expiry = %v, want %s", credits.SoonestExpiry, want)
	}
	// c4 and c2 are the two left, in that order although the response listed
	// c2 first.
	if got, want := expiryStrings(credits.Expiries), []string{"2026-09-11T00:00:00Z", "2026-09-20T00:00:00Z"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("expiries = %q, want %q", got, want)
	}
}

// The list is what lets a reader show every banked reset's own deadline, so
// it must hold one entry per spendable credit, soonest first, whatever order
// the provider used. Two credits that lapse together are two resets the
// account stands to lose, so they are two entries. The count comes from the
// usage response and the dates from the inventory, so the list is neither
// padded to the count nor trimmed to it.
func TestCodexResetExpiriesListEachSpendableCreditSoonestFirst(t *testing.T) {
	for _, tc := range []struct {
		name    string
		credits string
		want    []string
	}{
		{
			name: "unsorted",
			credits: `{"id":"c1","status":"available","expires_at":"2026-09-30T00:00:00Z"},` +
				`{"id":"c2","status":"available","expires_at":"2026-09-07T00:00:00Z"},` +
				`{"id":"c3","status":"available","expires_at":"2026-09-15T12:30:00Z"}`,
			want: []string{"2026-09-07T00:00:00Z", "2026-09-15T12:30:00Z", "2026-09-30T00:00:00Z"},
		},
		{
			// The same instant written two ways is still two credits, and both
			// are stored in UTC.
			name: "ties",
			credits: `{"id":"c1","status":"available","expires_at":"2026-09-20T02:00:00+02:00"},` +
				`{"id":"c2","status":"available","expires_at":"2026-09-10T00:00:00Z"},` +
				`{"id":"c3","status":"available","expires_at":"2026-09-20T00:00:00Z"}`,
			want: []string{"2026-09-10T00:00:00Z", "2026-09-20T00:00:00Z", "2026-09-20T00:00:00Z"},
		},
		{
			// More dated credits than the usage response counted: the list is
			// published whole, for a reader to reconcile.
			name: "more than the count",
			credits: `{"id":"c1","status":"available","expires_at":"2026-09-25T00:00:00Z"},` +
				`{"id":"c2","status":"available","expiresAt":"2026-09-06T00:00:00Z"},` +
				`{"id":"c3","status":"available","expires_at":"2026-09-12T00:00:00Z"}`,
			want: []string{"2026-09-06T00:00:00Z", "2026-09-12T00:00:00Z", "2026-09-25T00:00:00Z"},
		},
		{
			// An undated credit is left out rather than given a guessed date,
			// so the list can be shorter than the count.
			name: "partly undated",
			credits: `{"id":"c1","status":"available"},` +
				`{"id":"c2","status":"available","expires_at":"not a date"},` +
				`{"id":"c3","status":"available","expires_at":"2026-09-18T00:00:00Z"}`,
			want: []string{"2026-09-18T00:00:00Z"},
		},
		{
			// Only "available" is spendable; anything else is left out, however
			// soon it is dated.
			name: "other statuses",
			credits: `{"id":"c1","status":"redeemed","expires_at":"2026-09-05T00:00:00Z"},` +
				`{"id":"c2","expires_at":"2026-09-06T00:00:00Z"},` +
				`{"id":"c3","status":"expired","expires_at":"2026-09-07T00:00:00Z"},` +
				`{"id":"c4","status":"available","expires_at":"2026-09-21T00:00:00Z"},` +
				`{"id":"c5","status":"pending","expires_at":"2026-09-08T00:00:00Z"}`,
			want: []string{"2026-09-21T00:00:00Z"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			credits := codexInventory(t, `{"credits":[`+tc.credits+`]}`)
			if got := expiryStrings(credits.Expiries); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("expiries = %q, want %q", got, tc.want)
			}
			if credits.SoonestExpiry == nil || !credits.SoonestExpiry.Equal(credits.Expiries[0]) {
				t.Fatalf("soonest expiry = %v, want the list's first entry %s", credits.SoonestExpiry, credits.Expiries[0])
			}
		})
	}
}

// The inventory is read no further than every other list in a response, so
// the dates are bounded too. The bound is on what is read, not on what is
// kept after sorting: credits past it are never looked at, however soon they
// lapse.
func TestCodexResetExpiriesAreBounded(t *testing.T) {
	entries := make([]string, 0, maxDetails+8)
	for i := 0; i < maxDetails+8; i++ {
		// Each credit lapses an hour before the one listed ahead of it.
		at := now.Add(time.Duration(200-i) * time.Hour).Format(time.RFC3339)
		entries = append(entries, fmt.Sprintf(`{"id":"c%02d","status":"available","expires_at":%q}`, i, at))
	}
	credits := codexInventory(t, `{"credits":[`+strings.Join(entries, ",")+`]}`)
	if len(credits.Expiries) != maxDetails {
		t.Fatalf("%d expiries, want %d", len(credits.Expiries), maxDetails)
	}
	if want := now.Add(time.Duration(200-(maxDetails-1)) * time.Hour); !credits.Expiries[0].Equal(want) {
		t.Fatalf("soonest = %s, want %s, the last credit within the bound", credits.Expiries[0], want)
	}
	for i := 1; i < len(credits.Expiries); i++ {
		if credits.Expiries[i].Before(credits.Expiries[i-1]) {
			t.Fatalf("expiries out of order at %d: %v", i, credits.Expiries)
		}
	}
}

// The inventory endpoint is an ornament on an observation that is already
// complete. Losing it costs the expiry lines and nothing else: the list and
// the soonest are both left unset, never one without the other, and never an
// empty list a reader could take for "read, and nothing dated".
func TestCodexKeepsTheResetCountWhenTheInventoryCannotBeRead(t *testing.T) {
	for name, doer := range map[string]*routingDoer{
		"transport error": {
			bodies: map[string]string{codexUsageURL: codexUsageWithBankedResets},
			err:    map[string]error{codexResetCreditsURL: errors.New("unreachable")},
		},
		"http error": {
			bodies: map[string]string{codexUsageURL: codexUsageWithBankedResets},
			status: map[string]int{codexResetCreditsURL: 500},
		},
		"rate limited": {
			bodies: map[string]string{codexUsageURL: codexUsageWithBankedResets, codexResetCreditsURL: `{"credits":[]}`},
			status: map[string]int{codexResetCreditsURL: 429},
		},
		"malformed body": {bodies: map[string]string{
			codexUsageURL:        codexUsageWithBankedResets,
			codexResetCreditsURL: `{"credits":[`,
		}},
		"credits not a list": {bodies: map[string]string{
			codexUsageURL:        codexUsageWithBankedResets,
			codexResetCreditsURL: `{"credits":{"id":"c1","status":"available","expires_at":"2026-09-20T00:00:00Z"}}`,
		}},
		"empty inventory": {bodies: map[string]string{
			codexUsageURL:        codexUsageWithBankedResets,
			codexResetCreditsURL: `{"credits":[]}`,
		}},
		"undated entries": {bodies: map[string]string{
			codexUsageURL:        codexUsageWithBankedResets,
			codexResetCreditsURL: `{"credits":[{"id":"c1","status":"available"}]}`,
		}},
		"nothing spendable still ahead": {bodies: map[string]string{
			codexUsageURL: codexUsageWithBankedResets,
			codexResetCreditsURL: `{"credits":[{"id":"c1","status":"redeemed","expires_at":"2026-09-20T00:00:00Z"},` +
				`{"id":"c2","status":"available","expires_at":"2026-09-01T00:00:00Z"}]}`,
		}},
	} {
		observation, err := Fetch(context.Background(), doer, "codex", []byte(`{"access_token":"tok","account_id":"acct-1"}`), now)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		credits := observation.Quota.ResetCredits
		if credits == nil || credits.AvailableCount != 2 || credits.SoonestExpiry != nil || credits.Expiries != nil {
			t.Fatalf("%s: reset credits = %+v", name, credits)
		}
		if raw := mustJSON(t, credits); strings.Contains(string(raw), `"expiries"`) {
			t.Fatalf("%s: an unread inventory still wrote expiries: %s", name, raw)
		}
		if observation.Percent != 40 {
			t.Fatalf("%s: the observation itself was damaged: %+v", name, observation)
		}
	}
}

// Nothing banked must cost nothing. An account with no credits is the common
// case, and it must not turn one poll into two.
func TestCodexAsksForTheInventoryOnlyWhenSomethingIsBanked(t *testing.T) {
	for name, usage := range map[string]string{
		"key absent": `{"rate_limit":{"primary_window":{"used_percent":40,"limit_window_seconds":604800}}}`,
		"key null":   `{"rate_limit":{"primary_window":{"used_percent":40,"limit_window_seconds":604800}},"rate_limit_reset_credits":null}`,
		"count zero": `{"rate_limit":{"primary_window":{"used_percent":40,"limit_window_seconds":604800}},"rate_limit_reset_credits":{"available_count":0}}`,
		"count negative": `{"rate_limit":{"primary_window":{"used_percent":40,"limit_window_seconds":604800}},` +
			`"rate_limit_reset_credits":{"available_count":-3}}`,
		"count not a number": `{"rate_limit":{"primary_window":{"used_percent":40,"limit_window_seconds":604800}},` +
			`"rate_limit_reset_credits":{"available_count":"two"}}`,
	} {
		doer := &routingDoer{bodies: map[string]string{codexUsageURL: usage}}
		observation, err := Fetch(context.Background(), doer, "codex", []byte(`{"access_token":"tok","account_id":"acct-1"}`), now)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if observation.Quota.ResetCredits != nil {
			t.Fatalf("%s: reset credits = %+v, want nil", name, observation.Quota.ResetCredits)
		}
		if doer.asked(codexResetCreditsURL) {
			t.Fatalf("%s: the inventory was requested with nothing banked", name)
		}
	}
}

// The inventory request is account-scoped like every other Codex call here. A
// missing account header reads another account's credits or none at all.
func TestCodexInventoryRequestCarriesTheAccountContext(t *testing.T) {
	claim := "h." + base64.RawURLEncoding.EncodeToString([]byte(`{"https://api.openai.com/auth":{"chatgpt_account_id":" acct-claim "}}`)) + ".s"
	for _, tc := range []struct{ name, auth, want string }{
		{"root account", `{"access_token":"tok","account_id":" acct-root "}`, "acct-root"},
		{"root chatgpt", `{"access_token":"tok","chatgpt_account_id":" acct-root "}`, "acct-root"},
		{"nested account", `{"tokens":{"access_token":"tok","account_id":" acct-nested "}}`, "acct-nested"},
		{"nested chatgpt", `{"tokens":{"access_token":"tok","chatgpt_account_id":" acct-nested "}}`, "acct-nested"},
		{"empty root", `{"account_id":" ","tokens":{"access_token":"tok","chatgpt_account_id":" acct-nested "}}`, "acct-nested"},
		{"root before nested", `{"access_token":"tok","chatgpt_account_id":"acct-root","tokens":{"account_id":"acct-nested"}}`, "acct-root"},
		{"first root before aliases", `{"access_token":"tok","account_id":"acct-root","chatgpt_account_id":"alias","tokens":{"account_id":"acct-nested"}}`, "acct-root"},
		{"claim fallback", `{"access_token":"tok","account_id":" ","tokens":{"id_token":"` + claim + `"}}`, "acct-claim"},
		{"explicit before claim", `{"access_token":"tok","id_token":"` + claim + `","tokens":{"account_id":"acct-nested"}}`, "acct-nested"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			subscription := codexSubscriptionsURL + "?account_id=" + tc.want
			doer := &recordingDoer{routingDoer: routingDoer{bodies: map[string]string{
				codexUsageURL:        codexUsageWithBankedResets,
				codexResetCreditsURL: `{"credits":[{"id":"c1","status":"available","expires_at":"2026-09-20T00:00:00Z"}]}`,
				subscription:         `{}`,
			}}}
			if _, err := Fetch(t.Context(), doer, "codex", []byte(tc.auth), now); err != nil {
				t.Fatal(err)
			}
			RefreshDetails(t.Context(), doer, "codex", []byte(tc.auth), nil, now)
			for _, url := range []string{codexUsageURL, codexResetCreditsURL, subscription} {
				req, ok := doer.sent(url)
				if !ok || header(req, "Chatgpt-Account-Id") != tc.want {
					t.Fatalf("wrong or missing account on %s", url)
				}
			}
		})
	}

}

// Nothing from the inventory response may reach the snapshot except the
// timestamps of the credits that can still be spent: credit ids and labels are
// account identifiers with no display use, and a status or the date of a
// credit that is gone says nothing a reader can act on. Listing every credit's
// date rather than one must not open a way for anything else to follow it.
func TestCodexInventoryLeaksNothingIntoTheSnapshot(t *testing.T) {
	doer := &routingDoer{bodies: map[string]string{
		codexUsageURL: codexUsageWithBankedResets,
		codexResetCreditsURL: `{"credits":[{"id":"RateLimitResetCredit_synthetic-id","status":"available",` +
			`"title":"synthetic-label","expires_at":"2026-09-20T00:00:00Z"},` +
			`{"id":"RateLimitResetCredit_synthetic-twin","status":"available","title":"synthetic-twin-label",` +
			`"description":"synthetic-description","expires_at":"2026-09-20T00:00:00Z"},` +
			`{"id":"RateLimitResetCredit_synthetic-spent","status":"redeemed","title":"synthetic-spent-label",` +
			`"redeemed_at":"2026-09-03T00:00:00Z","expires_at":"2026-09-05T00:00:00Z"}]}`,
	}}
	observation, err := Fetch(context.Background(), doer, "codex", []byte(`{"access_token":"tok","account_id":"acct-1"}`), now)
	if err != nil {
		t.Fatal(err)
	}
	raw := mustJSON(t, observation.Quota)
	for _, secret := range []string{"synthetic-id", "synthetic-label", "synthetic-twin", "synthetic-description", "synthetic-spent",
		"RateLimitResetCredit", "redeemed", "2026-09-03", "2026-09-05"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("the snapshot carries %q from the inventory response: %s", secret, raw)
		}
	}
	// What does reach it is exactly the count and the two spendable credits'
	// dates, the whole reset_credits object stated here.
	const wire = `"reset_credits":{"available_count":2,"soonest_expiry":"2026-09-20T00:00:00Z",` +
		`"expiries":["2026-09-20T00:00:00Z","2026-09-20T00:00:00Z"]}`
	if !strings.Contains(string(raw), wire) {
		t.Fatalf("snapshot = %s\nwant it to carry %s", raw, wire)
	}
}

// The list reaches a reader through the snapshot file as it left the poll,
// under the documented key, as RFC 3339 UTC strings. It is omitted when the
// inventory dated nothing, and a snapshot written before 0.9.0 reads back with
// none, which a reader must take as "not read".
func TestCodexResetExpiriesSurviveTheSnapshot(t *testing.T) {
	dated := &client.Quota{Schema: 1, ObservedAt: now, ResetCredits: codexInventory(t, `{"credits":[`+
		`{"id":"c1","status":"available","expires_at":"2026-09-20T02:00:00+02:00"},`+
		`{"id":"c2","status":"available","expires_at":"2026-09-11T00:00:00Z"}]}`)}
	undated := &client.Quota{Schema: 1, ObservedAt: now, ResetCredits: codexInventory(t, `{"credits":[{"id":"c1","status":"available"}]}`)}
	raw, err := json.Marshal(client.Snapshot{Schema: 1, WrittenAt: now, ProviderCooldown: map[string]time.Time{}, Entries: map[string]client.Entry{
		client.Key("codex", "dated"):   {Provider: "codex", AuthIndex: "dated", ObservedAt: now, Quota: dated},
		client.Key("codex", "undated"): {Provider: "codex", AuthIndex: "undated", ObservedAt: now, Quota: undated},
	}})
	if err != nil {
		t.Fatal(err)
	}
	const wire = `"reset_credits":{"available_count":2,"soonest_expiry":"2026-09-11T00:00:00Z",` +
		`"expiries":["2026-09-11T00:00:00Z","2026-09-20T00:00:00Z"]}`
	if !strings.Contains(string(raw), wire) {
		t.Fatalf("snapshot = %s\nwant it to carry %s", raw, wire)
	}
	if !strings.Contains(string(raw), `"reset_credits":{"available_count":2}`) || strings.Count(string(raw), `"expiries"`) != 1 {
		t.Fatalf("snapshot = %s\nwant the undated account's reset_credits without expiries", raw)
	}
	path := filepath.Join(t.TempDir(), "snapshot.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	for index, want := range map[string][]string{"dated": {"2026-09-11T00:00:00Z", "2026-09-20T00:00:00Z"}, "undated": nil} {
		read, err := client.ReadQuota(path, "codex", index, now, time.Hour)
		if err != nil || read.ResetCredits == nil {
			t.Fatalf("%s: read back %+v, %v", index, read.ResetCredits, err)
		}
		if got := expiryStrings(read.ResetCredits.Expiries); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: expiries read back = %q, want %q", index, got, want)
		}
	}
	var older client.ResetCredits
	if err := json.Unmarshal([]byte(`{"available_count":2,"soonest_expiry":"2026-09-20T00:00:00Z"}`), &older); err != nil {
		t.Fatal(err)
	}
	if older.AvailableCount != 2 || older.SoonestExpiry == nil || older.Expiries != nil {
		t.Fatalf("an older snapshot's reset credits read back as %+v, want no expiries", older)
	}
}

func TestXAIOmittedPercentKeepsOnlyTheReset(t *testing.T) {
	o := fetchDetails(t, "xai", `{"config":{"billingPeriodEnd":"2026-09-08T00:00:00Z"}}`)
	w := o.Quota.Windows["shared"]
	if !o.ObservedAt.IsZero() || len(o.Windows) != 0 || w.UsedPercent != nil || w.ResetsAt == nil || !w.ResetsAt.Equal(time.Date(2026, 9, 8, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("fabricated a primary credit observation or lost the reset: %+v", o)
	}
}
