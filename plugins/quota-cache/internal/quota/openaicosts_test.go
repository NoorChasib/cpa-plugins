package quota

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/client"
	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/internal/protocol"
)

// pagesDoer answers each request with the next of its responses, and records
// every request.
type pagesDoer struct {
	requests  []protocol.HostHTTPRequest
	responses []protocol.HostHTTPResponse
	err       error
}

func (d *pagesDoer) HTTPDo(_ context.Context, request protocol.HostHTTPRequest) (protocol.HostHTTPResponse, error) {
	d.requests = append(d.requests, request)
	if d.err != nil {
		return protocol.HostHTTPResponse{}, d.err
	}
	if len(d.requests) > len(d.responses) {
		return protocol.HostHTTPResponse{StatusCode: 500}, nil
	}
	return d.responses[len(d.requests)-1], nil
}

func costsPage(body string, header ...string) protocol.HostHTTPResponse {
	response := protocol.HostHTTPResponse{StatusCode: 200, Body: []byte(body)}
	if len(header) > 0 {
		response.Headers = map[string][]string{"Openai-Organization": header}
	}
	return response
}

// The poll at now (2026-09-04 22:00 UTC) asks from 00:00 UTC forty days
// before its day: 2026-07-26, 1785024000.
const (
	costsStart  = 1785024000
	costsURL    = "https://api.openai.com/v1/organization/costs?start_time=1785024000&bucket_width=1d&limit=180"
	costsSecret = "sk-admin-SECRET-ADMIN-KEY"
)

func costsDay(day int) time.Time {
	return time.Unix(costsStart, 0).UTC().Add(time.Duration(day) * 24 * time.Hour)
}

// Every bucket from the start is kept, oldest first, each summed exactly
// from its results as given: an adjustment below zero subtracts, an amount
// written with an exponent is exact, a day with no result is "0", and a
// bucket before the start is left out.
func TestOpenAICostsSumsEveryDayExactly(t *testing.T) {
	body := `{"object":"page","data":[
	 {"object":"bucket","start_time":1785196800,"end_time":1785283200,"results":[
	  {"object":"organization.costs.result","amount":{"value":1.5,"currency":"usd"},"line_item":null,"project_id":null},
	  {"object":"organization.costs.result","amount":{"value":-2.25,"currency":"usd"}}]},
	 {"object":"bucket","start_time":1784937600,"end_time":1785024000,"results":[{"amount":{"value":9,"currency":"usd"}}]},
	 {"object":"bucket","start_time":1785024000,"end_time":1785110400,"results":[
	  {"amount":{"value":0.06,"currency":"usd"},"list_amount":{"value":0.08,"currency":"usd"},"organization_id":"org-abc"},
	  {"amount":{"value":0.04,"currency":"USD"}}]},
	 {"object":"bucket","start_time":1785110400,"end_time":1785196800,"results":[]},
	 {"object":"bucket","start_time":1785283200,"end_time":1785369600,"results":[
	  {"amount":{"value":0.00012073404268330895,"currency":"usd"}},
	  {"amount":{"value":1.2e-05,"currency":"usd"}}]}
	],"has_more":false,"next_page":null}`
	doer := &pagesDoer{responses: []protocol.HostHTTPResponse{costsPage(body, " user-AbCdEfGhIjKlMnOpQrStUvWx ")}}
	observation, err := FetchOpenAICosts(context.Background(), doer, " "+costsSecret+" ", []string{}, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(doer.requests) != 1 {
		t.Fatalf("requests = %d", len(doer.requests))
	}
	request := doer.requests[0]
	if request.Method != "GET" || request.URL != costsURL || len(request.Headers) != 2 ||
		!reflect.DeepEqual(request.Headers["Authorization"], []string{"Bearer " + costsSecret}) ||
		!reflect.DeepEqual(request.Headers["Accept"], []string{"application/json"}) || request.Body != nil {
		t.Fatalf("request = %+v", request)
	}
	if OpenAICostsProvider != "openai-costs" || observation.Provider != OpenAICostsProvider ||
		observation.Quota == nil || !reflect.DeepEqual(*observation.Quota, client.Quota{Schema: 1, ObservedAt: now}) {
		t.Fatalf("observation = %+v", observation)
	}
	// No weekly window: the compatibility fields stay empty.
	if !observation.ObservedAt.IsZero() || !observation.ResetAt.IsZero() || observation.Percent != 0 || len(observation.Windows) != 0 {
		t.Fatalf("observation claims a weekly window: %+v", observation)
	}
	want := &client.OpenAICostReport{
		Organization: "user-AbCdEfGhIjKlMnOpQrStUvWx",
		Projects:     []string{},
		StartingAt:   costsDay(0),
		FetchedAt:    now,
		Days: []client.OpenAICostDay{
			{StartingAt: costsDay(0), USD: "0.1"},
			{StartingAt: costsDay(1), USD: "0"},
			{StartingAt: costsDay(2), USD: "-0.75"},
			{StartingAt: costsDay(3), USD: "0.00013273404268330895"},
		},
	}
	if !reflect.DeepEqual(observation.OpenAICosts, want) {
		got, _ := json.Marshal(observation.OpenAICosts)
		t.Fatalf("report = %s", got)
	}
}

// The project filter is one project_ids per project, repeated without
// brackets as the reference's own example repeats an array parameter, and
// is kept on the report.
func TestOpenAICostsSendsTheProjectFilter(t *testing.T) {
	doer := &pagesDoer{responses: []protocol.HostHTTPResponse{costsPage(`{"data":[],"has_more":false}`)}}
	observation, err := FetchOpenAICosts(context.Background(), doer, costsSecret, []string{"proj_A1", "proj_b-2"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if doer.requests[0].URL != costsURL+"&project_ids=proj_A1&project_ids=proj_b-2" {
		t.Fatalf("url = %s", doer.requests[0].URL)
	}
	if r := observation.OpenAICosts; !reflect.DeepEqual(r.Projects, []string{"proj_A1", "proj_b-2"}) || len(r.Days) != 0 || r.Days == nil {
		t.Fatalf("report = %+v", r)
	}
}

// has_more is followed with page= until a page says there is no more, three
// pages at most, each asked for with the same filter. The days of every
// page are kept; the organization is the first page's.
func TestOpenAICostsFollowsPages(t *testing.T) {
	doer := &pagesDoer{responses: []protocol.HostHTTPResponse{
		costsPage(`{"data":[{"start_time":1785024000,"end_time":1785110400,"results":[{"amount":{"value":"0.5","currency":"usd"}}]}],"has_more":true,"next_page":"page_AAAAAGdGxdEiJdKOAAAAAGcqsYA="}`, "acme-x1wegt"),
		costsPage(`{"data":[{"start_time":1785110400,"end_time":1785196800,"results":[{"amount":{"value":0.25,"currency":"usd"}}]}],"has_more":true,"next_page":"page_2"}`, "side-k2m9qz"),
		costsPage(`{"data":[{"start_time":1785196800,"end_time":1785283200,"results":[]}],"has_more":false,"next_page":null}`),
	}}
	observation, err := FetchOpenAICosts(context.Background(), doer, costsSecret, []string{"proj_x"}, now)
	if err != nil {
		t.Fatal(err)
	}
	urls := []string{}
	for _, r := range doer.requests {
		urls = append(urls, r.URL)
	}
	want := []string{
		costsURL + "&project_ids=proj_x",
		costsURL + "&project_ids=proj_x&page=page_AAAAAGdGxdEiJdKOAAAAAGcqsYA%3D",
		costsURL + "&project_ids=proj_x&page=page_2",
	}
	if !reflect.DeepEqual(urls, want) {
		t.Fatalf("urls = %q", urls)
	}
	r := observation.OpenAICosts
	if r.Organization != "acme-x1wegt" || !reflect.DeepEqual(r.Days, []client.OpenAICostDay{
		{StartingAt: costsDay(0), USD: "0.5"}, {StartingAt: costsDay(1), USD: "0.25"}, {StartingAt: costsDay(2), USD: "0"},
	}) {
		t.Fatalf("report = %+v", r)
	}
}

// A response with no openai-organization header, or one Quota Cache cannot
// read, names no organization.
func TestOpenAICostsOrganizationHeader(t *testing.T) {
	for _, tc := range []struct {
		name   string
		header []string
		want   string
	}{
		{"absent", nil, ""},
		{"personal", []string{"user-AbCdEfGhIjKlMnOpQrStUvWx"}, "user-AbCdEfGhIjKlMnOpQrStUvWx"},
		{"unreadable", []string{"not an organization"}, ""},
		{"empty", []string{""}, ""},
	} {
		doer := &pagesDoer{responses: []protocol.HostHTTPResponse{costsPage(`{"data":[]}`, tc.header...)}}
		observation, err := FetchOpenAICosts(context.Background(), doer, costsSecret, nil, now)
		if err != nil || observation.OpenAICosts.Organization != tc.want {
			t.Errorf("%s: %v %q", tc.name, err, observation.OpenAICosts)
		}
	}
}

// Anything not the documented shape fails the poll, so the last good report
// stays up, marked failed, and no error carries the key or the response.
func TestOpenAICostsRefusesWhatItCannotRead(t *testing.T) {
	page := func(data string) protocol.HostHTTPResponse {
		return costsPage(`{"data":[` + data + `],"has_more":false}`)
	}
	more := costsPage(`{"data":[],"has_more":true,"next_page":"p"}`)
	for _, tc := range []struct {
		name      string
		responses []protocol.HostHTTPResponse
		transport error
		want      error
		requests  int
	}{
		{"unencodable midnight", []protocol.HostHTTPResponse{page(`{"start_time":253402300800,"end_time":253402387200,"results":[]}`)}, nil, ErrInvalidResponse, 1},
		{"not usd", []protocol.HostHTTPResponse{page(`{"start_time":1785024000,"end_time":1785110400,"results":[{"amount":{"value":1,"currency":"eur"}}]}`)}, nil, ErrInvalidResponse, 1},
		{"no currency", []protocol.HostHTTPResponse{page(`{"start_time":1785024000,"end_time":1785110400,"results":[{"amount":{"value":1}}]}`)}, nil, ErrInvalidResponse, 1},
		{"no amount", []protocol.HostHTTPResponse{page(`{"start_time":1785024000,"end_time":1785110400,"results":[{"amount":null}]}`)}, nil, ErrInvalidResponse, 1},
		{"no value", []protocol.HostHTTPResponse{page(`{"start_time":1785024000,"end_time":1785110400,"results":[{"amount":{"currency":"usd"}}]}`)}, nil, ErrInvalidResponse, 1},
		{"a value that is no number", []protocol.HostHTTPResponse{page(`{"start_time":1785024000,"end_time":1785110400,"results":[{"amount":{"value":"lots","currency":"usd"}}]}`)}, nil, ErrInvalidResponse, 1},
		{"an exponent past 64 places", []protocol.HostHTTPResponse{page(`{"start_time":1785024000,"end_time":1785110400,"results":[{"amount":{"value":1e-65,"currency":"usd"}}]}`)}, nil, ErrInvalidResponse, 1},
		{"a huge exponent", []protocol.HostHTTPResponse{page(`{"start_time":1785024000,"end_time":1785110400,"results":[{"amount":{"value":1e999999999,"currency":"usd"}}]}`)}, nil, ErrInvalidResponse, 1},
		{"a bucket not at midnight", []protocol.HostHTTPResponse{page(`{"start_time":1785027600,"end_time":1785114000,"results":[]}`)}, nil, ErrInvalidResponse, 1},
		{"no results", []protocol.HostHTTPResponse{page(`{"start_time":1785024000,"end_time":1785110400}`)}, nil, ErrInvalidResponse, 1},
		{"null results", []protocol.HostHTTPResponse{page(`{"start_time":1785024000,"end_time":1785110400,"results":null}`)}, nil, ErrInvalidResponse, 1},
		{"a bucket of an hour", []protocol.HostHTTPResponse{page(`{"start_time":1785024000,"end_time":1785027600,"results":[]}`)}, nil, ErrInvalidResponse, 1},
		{"a bucket of two days", []protocol.HostHTTPResponse{page(`{"start_time":1785024000,"end_time":1785196800,"results":[]}`)}, nil, ErrInvalidResponse, 1},
		{"no end", []protocol.HostHTTPResponse{page(`{"start_time":1785024000,"results":[]}`)}, nil, ErrInvalidResponse, 1},
		{"a null end", []protocol.HostHTTPResponse{page(`{"start_time":1785024000,"end_time":null,"results":[]}`)}, nil, ErrInvalidResponse, 1},
		{"no start", []protocol.HostHTTPResponse{page(`{"results":[]}`)}, nil, ErrInvalidResponse, 1},
		{"a repeated bucket", []protocol.HostHTTPResponse{
			costsPage(`{"data":[{"start_time":1785024000,"end_time":1785110400,"results":[]}],"has_more":true,"next_page":"p"}`),
			page(`{"start_time":1785024000,"end_time":1785110400,"results":[]}`)}, nil, ErrInvalidResponse, 2},
		{"more without a cursor", []protocol.HostHTTPResponse{costsPage(`{"data":[],"has_more":true,"next_page":null}`)}, nil, ErrInvalidResponse, 1},
		{"a fourth page", []protocol.HostHTTPResponse{more, more, more, page(``)}, nil, ErrInvalidResponse, 3},
		{"no data", []protocol.HostHTTPResponse{costsPage(`{"object":"page","has_more":false}`)}, nil, ErrInvalidResponse, 1},
		{"data not a list", []protocol.HostHTTPResponse{costsPage(`{"data":{}}`)}, nil, ErrInvalidResponse, 1},
		{"trailing data", []protocol.HostHTTPResponse{costsPage(`{"data":[]} {}`)}, nil, ErrInvalidResponse, 1},
		{"not JSON", []protocol.HostHTTPResponse{costsPage(`not json ` + costsSecret)}, nil, ErrInvalidResponse, 1},
		{"over the limit", []protocol.HostHTTPResponse{costsPage(`{"data":[]}` + strings.Repeat(" ", maxResponseBytes))}, nil, ErrInvalidResponse, 1},
		{"key refused", []protocol.HostHTTPResponse{{StatusCode: 401, Body: []byte(`{"error":{"message":"Incorrect API key provided: ` + costsSecret + `"}}`)}}, nil, HTTPStatusError{StatusCode: 401}, 1},
		{"missing scope", []protocol.HostHTTPResponse{{StatusCode: 403, Body: []byte(`{"error":{"message":"Missing scopes: api.usage.read."}}`)}}, nil, HTTPStatusError{StatusCode: 403}, 1},
		{"second page fails", []protocol.HostHTTPResponse{more, {StatusCode: 503}}, nil, HTTPStatusError{StatusCode: 503}, 2},
		{"transport", nil, errors.New("dial failed"), nil, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doer := &pagesDoer{responses: tc.responses, err: tc.transport}
			observation, err := FetchOpenAICosts(context.Background(), doer, costsSecret, nil, now)
			if err == nil || observation.OpenAICosts != nil || observation.Quota != nil {
				t.Fatalf("err = %v, observation = %+v", err, observation)
			}
			if tc.want != nil && !errors.Is(err, tc.want) && err.Error() != tc.want.Error() {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if strings.Contains(err.Error(), costsSecret) {
				t.Fatalf("the error carries the key: %v", err)
			}
			if len(doer.requests) != tc.requests {
				t.Fatalf("requests = %d, want %d", len(doer.requests), tc.requests)
			}
		})
	}
}

func TestOpenAICostsWithoutAKeySendsNothing(t *testing.T) {
	doer := &pagesDoer{}
	if _, err := FetchOpenAICosts(context.Background(), doer, "  ", nil, now); !errors.Is(err, ErrNoAccessToken) {
		t.Fatalf("err = %v", err)
	}
	if len(doer.requests) != 0 {
		t.Fatal("a request was made without a key")
	}
}

// The snapshot is written to disk and served on the status route: the report
// carries the days, the organization and the filter, and nothing else of the
// response, never the key.
func TestOpenAICostsReportCarriesNothingElse(t *testing.T) {
	body := `{"data":[{"start_time":1785024000,"end_time":1785110400,"results":[{"amount":{"value":1,"currency":"usd"},"line_item":"gpt-6.3-astra, input_tokens",` +
		`"project_id":"proj_secret","api_key_id":"key_secret","user_id":"user@example.com"}]}],"has_more":false}`
	doer := &pagesDoer{responses: []protocol.HostHTTPResponse{costsPage(body)}}
	observation, err := FetchOpenAICosts(context.Background(), doer, costsSecret, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	raw := mustJSON(t, observation.OpenAICosts)
	quota := mustJSON(t, observation.Quota)
	for _, secret := range []string{costsSecret, "gpt-6.3-astra", "proj_secret", "key_secret", "user@example.com"} {
		if strings.Contains(string(raw)+string(quota), secret) {
			t.Fatalf("the report carries %q: %s %s", secret, raw, quota)
		}
	}
	if string(raw) != `{"organization":"","projects":[],"starting_at":"2026-07-26T00:00:00Z","fetched_at":"2026-09-04T22:00:00Z","days":[{"starting_at":"2026-07-26T00:00:00Z","usd":"1"}]}` {
		t.Fatalf("report = %s", raw)
	}
}
