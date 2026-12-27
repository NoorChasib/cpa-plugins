package quota

import (
	"context"
	"encoding/base64"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/account-health-pushover/internal/protocol"
)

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

func assertUsageRequest(t *testing.T, request protocol.HostHTTPRequest, url string, headers map[string][]string) {
	t.Helper()
	if request.Method != "GET" || request.URL != url || !reflect.DeepEqual(request.Headers, headers) {
		t.Fatalf("unexpected method, endpoint or headers for %s", url)
	}
}

func TestClaudeReadsSevenDayWindowOnly(t *testing.T) {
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
	assertUsageRequest(t, doer.request, "https://api.anthropic.com/api/oauth/usage", map[string][]string{"Authorization": {"Bearer tok-secret"}, "Accept": {"application/json"}, "anthropic-beta": {"oauth-2025-04-20"}})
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
	assertUsageRequest(t, doer.request, "https://chatgpt.com/backend-api/wham/usage", map[string][]string{"Authorization": {"Bearer tok"}, "Accept": {"application/json"}, "User-Agent": {"codex_cli_rs/0.0.0 (account-health-pushover)"}, "Chatgpt-Account-Id": {"acct-1"}})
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
	assertUsageRequest(t, doer.request, "https://cli-chat-proxy.grok.com/v1/billing?format=credits", map[string][]string{"Authorization": {"Bearer tok"}, "Accept": {"application/json"}, "X-XAI-Token-Auth": {"xai-grok-cli"}, "x-userid": {"user-123"}})
}

func TestXAIExplicitZeroAndBillingPeriodEnd(t *testing.T) {
	// proto3 JSON omits zero-valued scalars: an absent creditUsagePercent in a
	// current period is reported by the CLI as 0% used. We require the field to
	// exist so an unrelated response shape cannot be mistaken for 0%.
	body := `{"config":{"credit_usage_percent":0,"billingPeriodEnd":"2026-09-08T00:00:00Z"}}`
	doer := &fakeDoer{response: protocol.HostHTTPResponse{StatusCode: 200, Body: []byte(body)}}
	observation, err := Fetch(context.Background(), doer, "xai", []byte(`{"access_token":"tok"}`), now)
	if err != nil {
		t.Fatal(err)
	}
	if observation.Percent != 0 || !observation.ResetAt.Equal(time.Date(2026, time.September, 8, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("observation=%+v", observation)
	}
	if _, ok := doer.request.Headers["x-userid"]; ok {
		t.Fatalf("x-userid must be omitted when sub is absent: %v", doer.request.Headers)
	}
}

func TestQuotaErrorsKeepIdentityAndDoNotEchoProviderData(t *testing.T) {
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
		{"missing window", "claude", `{"access_token":"` + secret + `"}`, protocol.HostHTTPResponse{StatusCode: 200, Body: []byte(`{"five_hour":{"utilization":1}}`)}, nil, ErrNoWeeklyWindow},
		{"non weekly codex", "codex", `{"access_token":"` + secret + `","account_id":"a"}`, protocol.HostHTTPResponse{StatusCode: 200, Body: []byte(`{"rate_limit":{"primary_window":{"used_percent":5,"limit_window_seconds":18000}}}`)}, nil, ErrNoWeeklyWindow},
		{"xai missing percent", "xai", `{"access_token":"tok"}`, protocol.HostHTTPResponse{StatusCode: 200, Body: []byte(`{"config":{"currentPeriod":{"end":"2026-09-08T00:00:00Z"}}}`)}, nil, ErrNoWeeklyWindow},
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
			if tc.want != nil && !errors.Is(err, tc.want) {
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

func TestUsageResponseMustEndAfterOneObject(t *testing.T) {
	for _, suffix := range []string{" {", "garbage", "{}", " \n\t"} {
		body := []byte(`{"seven_day":{"utilization":42}}` + suffix)
		got, err := parse("claude", body, now)
		if strings.TrimSpace(suffix) == "" {
			if err != nil || got.Percent != 42 {
				t.Fatalf("whitespace rejected: %+v, %v", got, err)
			}
		} else if !errors.Is(err, ErrInvalidResponse) {
			t.Errorf("accepted trailing %q: %+v, %v", suffix, got, err)
		}
	}
}

func TestClaudeSelectsOnlyTheAccountWideWeeklyAllowance(t *testing.T) {
	const structured = `"limits":[{"kind":"session","percent":31},{"kind":"weekly_scoped","percent":88,"scope":{"model":{"display_name":"Fable"}}},{"kind":"weekly_all","percent":76,"resets_at":"2026-09-17T03:00:00Z"}]`
	tests := []struct {
		name, body string
		want       float64
		reset      string
		err        error
	}{
		{"structured", `{"seven_day":null,` + structured + `}`, 76, "2026-09-17T03:00:00Z", nil},
		{"flat authoritative", `{"seven_day":{"utilization":0,"resets_at":"2026-09-16T13:00:00Z"},` + structured + `}`, 0, "2026-09-16T13:00:00Z", nil},
		{"fallback alias", `{"seven_day":{},"limits":[null,{"kind":"weekly_all"},{"kind":"weekly_all","utilization":104}]}`, 100, "", nil},
		{"scoped only", `{"limits":[{"kind":"session","percent":98},{"kind":"weekly_scoped","percent":99}]}`, 0, "", ErrNoWeeklyWindow},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parse("claude", []byte(tc.body), now)
			reset := ""
			if !got.ResetAt.IsZero() {
				reset = got.ResetAt.Format(time.RFC3339)
			}
			if !errors.Is(err, tc.err) || got.Percent != tc.want || reset != tc.reset {
				t.Fatalf("got %+v err=%v", got, err)
			}
		})
	}
}

func TestWeeklyUsageRequiresFiniteJSONNumber(t *testing.T) {
	for _, raw := range []string{"1e999", `"42"`, "null", "true"} {
		if _, err := parse("claude", []byte(`{"seven_day":{"utilization":`+raw+`}}`), now); !errors.Is(err, ErrNoWeeklyWindow) {
			t.Errorf("accepted usage %s: %v", raw, err)
		}
	}
}

func TestXAIPeriodPrecedence(t *testing.T) {
	const camel = `"currentPeriod":{"end":"2026-09-08T00:00:00Z"}`
	const snake = `"current_period":{"end":"2026-09-09T00:00:00Z"}`
	const billing = `"billing_period_end":"2026-09-10T00:00:00Z"`
	for _, tc := range []struct {
		fields string
		day    int
	}{
		{camel + "," + snake, 8},
		{snake, 9},
		{`"currentPeriod":null,` + snake, 9},
		{`"currentPeriod":{"end":"invalid"},` + snake + "," + billing, 10},
		{billing, 10},
	} {
		body := []byte(`{"config":{"creditUsagePercent":8.5,` + tc.fields + `}}`)
		o, err := parse("xai", body, now)
		if err != nil || o.Percent != 8.5 || !o.ResetAt.Equal(time.Date(2026, 9, tc.day, 0, 0, 0, 0, time.UTC)) {
			t.Errorf("%s: observation=%+v err=%v", tc.fields, o, err)
		}
	}
}
