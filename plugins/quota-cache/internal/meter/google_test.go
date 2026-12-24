package meter

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/client"
)

// Placeholder CPA auth indexes, in the shape CPA gives a Gemini credential.
// The first three are the v8.1.30 fixtures': gemini-api-key A, B and the
// interactions-api-key. None is a real credential's.
const (
	credA      = "3a2459eb8a461103"
	credB      = "a213c14d9f327e2e"
	credI      = "a1d7632fe310da41"
	credVertex = "37f82d9f5eff2b3a"
)

// googleFixtureAt is when the v8.1.30 fixtures were captured, and a received
// time a few seconds after it.
var (
	googleFixtureAt = time.Date(2026, 12, 18, 5, 57, 22, 0, time.UTC)
	googleReceived  = googleFixtureAt.Add(8 * time.Second)
)

// googleCanaries are what a Google record carries in the fields the Google
// meter must never keep, matched case-insensitively: the v8.1.30 fixtures'
// fake upstream and client keys, auth IDs, alias, base URL and 402 body, and
// the synthetic records' canaries.
var googleCanaries = []string{"FAKE-", "not-a-secret", "gemini:apikey:", "gemini-interactions:apikey:", "vertex:apikey:", "team-flash",
	"vertex-relay", "config-inline", "PREPAID", "prepaid credit", "FAILED_PRECONDITION", "ErrorInfo", "context canceled", "GeminiExecutor",
	"SOURCE-CANARY", "APIKEY-CANARY", "AUTHID-CANARY", "BASEURL-CANARY", "ALIAS-CANARY", "BODY-CANARY", "SESSION-CANARY", "HEADER-CANARY"}

func googleCanaryIn(text string) string {
	lower := strings.ToLower(text)
	for _, canary := range googleCanaries {
		if strings.Contains(lower, strings.ToLower(canary)) {
			return canary
		}
	}
	return ""
}

// gWire is a Google usage record as CPA marshals pluginapi.UsageRecord: Go
// field names, no tags. It carries the fields the Google meter must never
// read, with canaries in them. Provider is any so a test can give it a JSON
// value that is not a plain string.
type gWire struct {
	Provider                                                                               any
	BaseURL, Model, Alias, APIKey, AuthID, AuthIndex, AuthType, Source, SessionID          string
	ServiceTier, EffectiveServiceTier, ResponseServiceTier, ResponseModel, ReasoningEffort string
	RequestedAt                                                                            any
	Latency                                                                                int64
	Failed                                                                                 bool
	Failure                                                                                struct {
		StatusCode int
		Body       string
	}
	Detail          struct{ InputTokens, OutputTokens, ReasoningTokens, CachedTokens, CacheReadTokens, CacheCreationTokens int64 }
	ResponseHeaders map[string][]string
}

// googleRecord is a successful gemini-api-key record on credential, requested
// at at with no latency, carrying 1000 input tokens, 100 output and 50 of
// thinking.
func googleRecord(credential string, at time.Time) gWire {
	w := gWire{Provider: "gemini", BaseURL: "https://BASEURL-CANARY", Model: "gemini-3.6-flash", Alias: "ALIAS-CANARY", APIKey: "APIKEY-CANARY",
		AuthID: "gemini:apikey:AUTHID-CANARY", AuthIndex: credential, AuthType: "apikey", Source: "SOURCE-CANARY", SessionID: "SESSION-CANARY",
		ServiceTier: "auto", RequestedAt: at.Format(time.RFC3339Nano),
		ResponseHeaders: map[string][]string{"X-Canary": {"HEADER-CANARY"}}}
	w.Detail.InputTokens, w.Detail.OutputTokens, w.Detail.ReasoningTokens = 1000, 100, 50
	return w
}

func (w gWire) bytes() []byte {
	raw, err := json.Marshal(w)
	if err != nil {
		panic(err)
	}
	return raw
}

// testGoogleMeter is testMeter for the Google source.
func testGoogleMeter(t *testing.T, linked []string, now time.Time) (*Meter, *fakeLog) {
	t.Helper()
	log := &fakeLog{}
	m := newMeterFor(Google, filepath.Join(t.TempDir(), "snapshot.google-meter.json"), log)
	m.restore(linked, now)
	return m, log
}

// The records marshalled from CPA v8.1.30's own executors, plugin host and
// encoder decode to the events the Google meter keeps: input without the
// cached tokens, thinking added to the output, the auth index as the
// organization, the served tier, a Vertex model kept apart, the 402 as a
// refusal and the 499 as a cancellation. Every key the meter reads is in the
// bytes, so a field renamed upstream fails here rather than silently counting
// nothing.
func TestGoogleGoldenRecordsDecode(t *testing.T) {
	success := fixture(t, "usage-record-gemini-v8.1.30.json")
	for _, key := range []string{"Provider", "AuthIndex", "AuthType", "Model", "ResponseModel", "ResponseServiceTier", "EffectiveServiceTier", "RequestedAt",
		"Latency", "Failed", "Failure", "StatusCode", "Detail", "InputTokens", "OutputTokens", "ReasoningTokens", "CacheReadTokens", "CacheCreationTokens",
		"ResponseHeaders", "X-Gemini-Service-Tier"} {
		if !strings.Contains(string(success), `"`+key+`":`) {
			t.Errorf("the golden record has no %q key; the field the meter reads has moved", key)
		}
	}
	at := googleFixtureAt
	for _, tc := range []struct {
		name string
		want event
	}{
		// promptTokenCount 12450, of which 11264 cached; 182 candidates and 391
		// thoughts; serviceTier standard.
		{"usage-record-gemini-v8.1.30.json", event{at: at, org: credA, model: "gemini-2.5-pro", input: 1186, output: 573, cacheRead: 11264}},
		// The Prepay balance is empty: no tokens, no response model, and no
		// tier anywhere, so the requested one, none, stands.
		{"usage-record-gemini-402-v8.1.30.json", event{at: at, org: credB, model: "gemini-2.5-flash", failed: true, refusal: true}},
		{"usage-record-gemini-interactions-v8.1.30.json", event{at: at, org: credI, model: "gemini-3.1-pro-preview", input: 4104, output: 1850, cacheRead: 4096}},
		// Vertex's trafficType ON_DEMAND is Standard, and its model is kept
		// apart, so it is never priced at the Gemini Developer API's rates.
		{"usage-record-vertex-v8.1.30.json", event{at: at, org: credVertex, model: "vertex/gemini-2.5-pro", input: 1000, output: 420, cacheRead: 4000}},
		// A stream the client left keeps the partial usage CPA saw.
		{"usage-record-gemini-stream-cancel-v8.1.30.json", event{at: at, org: credA, model: "gemini-2.5-pro", failed: true, cancelled: true, input: 1186, output: 394, cacheRead: 11264}},
		// The tier only in the X-Gemini-Service-Tier header.
		{"usage-record-gemini-stream-v8.1.30.json", event{at: at, org: credA, model: "gemini-2.5-pro", input: 1186, output: 573, cacheRead: 11264}},
	} {
		raw := fixture(t, tc.name)
		e, keep, rejected := decodeGoogle(raw, googleReceived)
		if !keep || rejected || e != tc.want {
			t.Errorf("%s: event=%+v keep=%v rejected=%v\nwant %+v", tc.name, e, keep, rejected, tc.want)
		}
		if canary := googleCanaryIn(fmt.Sprintf("%+v %#v", e, e)); canary != "" {
			t.Errorf("%s: the event carries %q", tc.name, canary)
		}
		if !strings.Contains(string(raw), `"Source":"FAKE-`) || !strings.Contains(string(raw), `"APIKey":"FAKE-client-key"`) {
			t.Errorf("%s: the fixture lost its key canaries", tc.name)
		}
	}
	if raw := fixture(t, "usage-record-gemini-402-v8.1.30.json"); !strings.Contains(string(raw), `"StatusCode":402,"Body":"{`) || !strings.Contains(string(raw), "PREPAID_BALANCE_EXHAUSTED") {
		t.Error("the 402 record has no body to leave unread")
	}
}

// The wire has no field for Source, APIKey, AuthID, BaseURL, Alias, a session
// or the failure's body, so none of them is ever materialized, however a
// record is formatted.
func TestGoogleWireNeverMaterializesSecrets(t *testing.T) {
	never := map[string]bool{"Source": true, "APIKey": true, "AuthID": true, "BaseURL": true, "Alias": true, "SessionID": true,
		"ParentSessionID": true, "RequestID": true, "TraceID": true, "SelectionID": true, "AccessProvider": true, "Body": true}
	var check func(reflect.Type, string)
	check = func(typ reflect.Type, path string) {
		for i := range typ.NumField() {
			field := typ.Field(i)
			if never[field.Name] {
				t.Errorf("googleWire has %s%s", path, field.Name)
			}
			if field.Type.Kind() == reflect.Struct {
				check(field.Type, path+field.Name+".")
			}
		}
	}
	check(reflect.TypeFor[googleWire](), "")
	for _, name := range []string{"usage-record-gemini-v8.1.30.json", "usage-record-gemini-402-v8.1.30.json", "usage-record-gemini-interactions-v8.1.30.json",
		"usage-record-vertex-v8.1.30.json", "usage-record-gemini-stream-cancel-v8.1.30.json"} {
		var w googleWire
		if err := json.Unmarshal(fixture(t, name), &w); err != nil || w.Provider == googleNone {
			t.Fatalf("%s: provider %v err %v", name, w.Provider, err)
		}
		if canary := googleCanaryIn(fmt.Sprintf("%+v %#v", w, w)); canary != "" {
			t.Errorf("%s: the wire carries %q", name, canary)
		}
	}
}

// A record's keys, auth IDs and free text never reach the file, the log or an
// event: the fixtures and synthetic records full of canaries, counted for an
// assigned credential and noted for an unassigned one.
func TestGoogleCanariesNeverLeaveTheRecord(t *testing.T) {
	log := &fakeLog{}
	path := filepath.Join(t.TempDir(), "snapshot.google-meter.json")
	m := OpenFor(Google, path, []string{credA, credB}, googleFixtureAt.Add(-time.Hour), log)
	failure := googleRecord(credB, googleFixtureAt)
	failure.Failed, failure.Failure.StatusCode, failure.Failure.Body = true, 402, `{"error":{"code":"payment_required","message":"BODY-CANARY"}}`
	records := [][]byte{
		fixture(t, "usage-record-gemini-v8.1.30.json"), fixture(t, "usage-record-gemini-402-v8.1.30.json"),
		fixture(t, "usage-record-gemini-interactions-v8.1.30.json"), fixture(t, "usage-record-vertex-v8.1.30.json"),
		fixture(t, "usage-record-gemini-stream-cancel-v8.1.30.json"), googleRecord(credA, googleFixtureAt).bytes(), failure.bytes(),
	}
	for i, raw := range records {
		m.Offer(raw, googleReceived.Add(time.Duration(i)*time.Second))
	}
	m.Stop(client.MeterStopShutdown, googleReceived.Add(time.Minute))
	file, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for what, text := range map[string]string{"file": string(file), "log": log.text()} {
		if canary := googleCanaryIn(text); canary != "" {
			t.Fatalf("the %s carries %q", what, canary)
		}
	}
	meter := load(t, path)
	if meter.Received != 7 || meter.Counted != 5 || meter.Organizations[credB].Refusals != 2 || len(meter.Unlinked) != 2 ||
		len(meter.Auths) != 0 || len(meter.AuthIDs) != 0 || meter.AuthIDsSince != nil || meter.Foreign != 0 || meter.Unattributed != 0 {
		t.Fatalf("file: %+v", meter)
	}
	for _, u := range meter.Unlinked {
		if u.OrganizationID != credI && u.OrganizationID != credVertex {
			t.Fatalf("unlinked %+v", u)
		}
	}
}

// Only gemini and gemini-interactions API-key records and vertex records of
// either auth type are counted, on a 16-hex auth index. Every other Google
// credential, any other provider, a Provider that is not a plain string or
// spells one with an escape, and an auth index of another shape are passed
// over, not rejected.
func TestOnlyGeminiAPIKeyAndVertexRecordsAreCounted(t *testing.T) {
	m, _ := testGoogleMeter(t, []string{credA}, googleFixtureAt)
	for name, change := range map[string]func(*gWire){
		"aistudio":                     func(w *gWire) { w.Provider = "aistudio" },
		"google-ultra":                 func(w *gWire) { w.Provider = "google-ultra" },
		"antigravity":                  func(w *gWire) { w.Provider = "antigravity" },
		"gemini-cli":                   func(w *gWire) { w.Provider = "gemini-cli" },
		"claude":                       func(w *gWire) { w.Provider = "claude" },
		"openai-compatibility":         func(w *gWire) { w.Provider = "openai-compatibility" },
		"gemini over oauth":            func(w *gWire) { w.AuthType = "oauth" },
		"gemini-interactions oauth":    func(w *gWire) { w.Provider, w.AuthType = "gemini-interactions", "oauth" },
		"vertex with no auth type":     func(w *gWire) { w.Provider, w.AuthType = "vertex", "" },
		"no auth type":                 func(w *gWire) { w.AuthType = "" },
		"a longer provider":            func(w *gWire) { w.Provider = "geminix" },
		"spaces around the provider":   func(w *gWire) { w.Provider = " gemini " },
		"a null provider":              func(w *gWire) { w.Provider = nil },
		"a number":                     func(w *gWire) { w.Provider = 7 },
		"an object":                    func(w *gWire) { w.Provider = map[string]string{"name": "gemini"} },
		"an escape that spells gemini": func(w *gWire) { w.Provider = json.RawMessage(`"gemin\u0069"`) },
		"an upper-case auth index":     func(w *gWire) { w.AuthIndex = strings.ToUpper(credA) },
		"a short auth index":           func(w *gWire) { w.AuthIndex = credA[:15] },
		"a long auth index":            func(w *gWire) { w.AuthIndex = credA + "0" },
		"spaces around the auth index": func(w *gWire) { w.AuthIndex = " " + credA },
		"no auth index":                func(w *gWire) { w.AuthIndex = "" },
		"an auth ID for an index":      func(w *gWire) { w.AuthIndex = "gemini:apikey:5f7c5ed3e021" },
	} {
		w := googleRecord(credA, googleFixtureAt)
		change(&w)
		if e, keep, rejected := decodeGoogle(w.bytes(), googleReceived); keep || rejected || e != (event{}) {
			t.Fatalf("%s: event=%+v keep=%v rejected=%v", name, e, keep, rejected)
		}
		feed(m, w.bytes(), googleReceived)
	}
	if m.received.Load() != 22 || m.rejected.Load() != 0 || m.data.Counted != 0 || len(m.data.Unlinked) != 0 || org(t, m, credA).LastSeenAt != nil {
		t.Fatalf("received=%d rejected=%d data=%+v", m.received.Load(), m.rejected.Load(), m.data)
	}
	for _, tc := range []struct {
		provider any
		authType string
	}{
		{"gemini", "apikey"}, {"gemini-interactions", "apikey"}, {"vertex", "apikey"}, {"vertex", "oauth"}, {"GEMINI", "APIKey"}, {"Vertex", "OAuth"},
	} {
		w := googleRecord(credA, googleFixtureAt)
		w.Provider, w.AuthType = tc.provider, tc.authType
		feed(m, w.bytes(), googleReceived)
	}
	if m.data.Counted != 6 || len(m.data.Auths) != 0 {
		t.Fatalf("counted=%d auths=%v; provider and auth type are matched case-insensitively", m.data.Counted, m.data.Auths)
	}
}

// Provider is read as one of three values from its raw bytes, so no other
// provider's name ever becomes a string.
func TestGoogleProviderIsReadFromItsBytes(t *testing.T) {
	for raw, want := range map[string]googleProvider{
		`"gemini"`: googleGemini, `"gemini-interactions"`: googleGemini, `"GEMINI-INTERACTIONS"`: googleGemini, `"vertex"`: googleVertex, `"VERTEX"`: googleVertex,
		`"gemini-cli"`: googleNone, `"aistudio"`: googleNone, `"google-ultra"`: googleNone, `"antigravity"`: googleNone, `""`: googleNone,
		`"gemin\u0069"`: googleNone, `"vertex "`: googleNone, `null`: googleNone, `1`: googleNone, `true`: googleNone, `{}`: googleNone, `["gemini"]`: googleNone,
	} {
		p := googleVertex + 1
		if err := p.UnmarshalJSON([]byte(raw)); err != nil || p != want {
			t.Fatalf("%s: %v err=%v, want %v", raw, p, err, want)
		}
	}
}

// Unreadable records and negative token counts, thinking included, are
// rejected before the provider filter, as the other meters' are.
func TestUnreadableGoogleRecordsAndNegativeCountsAreRejected(t *testing.T) {
	m, _ := testGoogleMeter(t, []string{credA}, googleFixtureAt)
	negative := googleRecord(credA, googleFixtureAt)
	negative.Detail.ReasoningTokens = -1
	written := googleRecord(credA, googleFixtureAt)
	written.Detail.CacheCreationTokens = -1
	other := googleRecord(credA, googleFixtureAt)
	other.Provider, other.Detail.OutputTokens = "aistudio", -1
	for _, raw := range [][]byte{[]byte("not json"), []byte(`[]`), []byte(`{"Latency":"slow"}`), negative.bytes(), written.bytes(), other.bytes()} {
		feed(m, raw, googleReceived)
	}
	if m.received.Load() != 6 || m.rejected.Load() != 6 || m.data.Counted != 0 {
		t.Fatalf("received=%d rejected=%d counted=%d", m.received.Load(), m.rejected.Load(), m.data.Counted)
	}
}

// Input is the whole prompt less what was read from and written to the
// cache, never below zero; output is the candidates and the thinking
// together; and the prompt class is judged on the whole input.
func TestGoogleTokensAndPromptClass(t *testing.T) {
	const huge = int64(^uint64(0) >> 1)
	for _, tc := range []struct {
		name                                    string
		input, cacheRead, cacheWrite            int64
		output, reasoning                       int64
		wantInput, wantRead, wantWrite, wantOut uint64
		wantPrompt                              string
	}{
		{"no cache", 1000, 0, 0, 100, 50, 1000, 0, 0, 150, ""},
		{"reads and writes", 1000, 300, 200, 100, 0, 500, 300, 200, 100, ""},
		{"more cached than input", 100, 80, 50, 0, 7, 0, 80, 50, 7, ""},
		{"at 200,000", 200_000, 0, 0, 10, 0, 200_000, 0, 0, 10, ""},
		{"past 200,000, mostly from the cache", 200_001, 200_000, 0, 10, 0, 1, 200_000, 0, 10, client.MeterPromptOver200K},
		// Two counts CPA sends as int64 always fit one uint64.
		{"output and thinking at the top", 1, 0, 0, huge, huge, 1, 0, 0, ^uint64(0) - 1, ""},
	} {
		w := googleRecord(credA, googleFixtureAt)
		w.Detail.InputTokens, w.Detail.CacheReadTokens, w.Detail.CacheCreationTokens = tc.input, tc.cacheRead, tc.cacheWrite
		w.Detail.OutputTokens, w.Detail.ReasoningTokens = tc.output, tc.reasoning
		e, keep, rejected := decodeGoogle(w.bytes(), googleReceived)
		if !keep || rejected || e.input != tc.wantInput || e.cacheRead != tc.wantRead || e.cacheWrite != tc.wantWrite || e.output != tc.wantOut || e.prompt != tc.wantPrompt {
			t.Errorf("%s: event=%+v keep=%v rejected=%v", tc.name, e, keep, rejected)
		}
	}
}

// The model is the response's, else the request's, without "models/", in
// the meter's form; a Vertex model is kept apart behind "vertex/".
func TestGoogleMeterModel(t *testing.T) {
	for _, tc := range []struct {
		model, responseModel string
		vertex               bool
		want                 string
	}{
		{"gemini-3.6-flash", "", false, "gemini-3.6-flash"},
		{"team-flash", "gemini-3.6-flash", false, "gemini-3.6-flash"},
		{"models/gemini-3.6-flash", "", false, "gemini-3.6-flash"},
		{"", "Models/Gemini-4-Carbon", false, "gemini-4-carbon"},
		{"gemini-2.5-pro", "", true, "vertex/gemini-2.5-pro"},
		{"models/gemini-2.5-pro", "", true, "vertex/gemini-2.5-pro"},
		{"", "", false, client.MeterOtherModel},
		{"", "", true, client.MeterOtherModel},
		{strings.Repeat("g", 60), "", true, client.MeterOtherModel},
		{"gemini 3", "", false, client.MeterOtherModel},
	} {
		if got := googleMeterModel(tc.model, tc.responseModel, tc.vertex); got != tc.want {
			t.Errorf("googleMeterModel(%q, %q, %v) = %q, want %q", tc.model, tc.responseModel, tc.vertex, got, tc.want)
		}
	}
}

// The tier is the served one: the response's, else the header's, else the
// requested one when it can only have been Standard. Anything else is
// unknown, and never priced.
func TestGoogleServiceTier(t *testing.T) {
	for _, tc := range []struct {
		response  string
		header    []string
		requested string
		want      string
	}{
		{"standard", nil, "", ""},
		{"STANDARD", nil, "priority", ""},
		{"unspecified", nil, "", ""},
		{"on_demand", nil, "", ""},
		{"ON_DEMAND", nil, "", ""},
		{"flex", nil, "", client.MeterTierFlex},
		{"on_demand_flex", nil, "", client.MeterTierFlex},
		{" Priority ", nil, "", client.MeterTierPriority},
		{"on_demand_priority", nil, "", client.MeterTierPriority},
		{"provisioned_throughput", nil, "", client.MeterTierUnknown},
		{"batch", nil, "", client.MeterTierUnknown},
		{"turbo", []string{"standard"}, "", client.MeterTierUnknown},
		// The header stands in for a response that names none.
		{"", []string{"flex"}, "", client.MeterTierFlex},
		{"", []string{"Priority"}, "priority", client.MeterTierPriority},
		{"", []string{"standard"}, "priority", ""},
		{"", []string{"turbo"}, "", client.MeterTierUnknown},
		// With neither, only a request for Standard is known to be Standard.
		{"", nil, "", ""},
		{"", []string{""}, "auto", ""},
		{"", nil, "default", ""},
		{"", nil, "Standard", ""},
		{"", nil, "flex", client.MeterTierUnknown},
		{"", nil, "priority", client.MeterTierUnknown},
	} {
		if got := googleServiceTier(tc.response, tc.header, tc.requested); got != tc.want {
			t.Errorf("googleServiceTier(%q, %q, %q) = %q, want %q", tc.response, tc.header, tc.requested, got, tc.want)
		}
	}
	// Through a record, the header is matched in any case.
	m, _ := testGoogleMeter(t, []string{credA}, googleFixtureAt)
	for _, tc := range []struct{ response, header, requested string }{
		{"", "flex", ""}, {"priority", "", ""}, {"", "", "flex"}, {"", "", ""},
	} {
		w := googleRecord(credA, googleFixtureAt)
		w.ResponseServiceTier, w.EffectiveServiceTier = tc.response, tc.requested
		if tc.header != "" {
			w.ResponseHeaders["x-gemini-service-tier"] = []string{tc.header}
		}
		feed(m, w.bytes(), googleReceived)
	}
	want := []client.MeterUsage{
		{Model: "gemini-3.6-flash", Requests: 1, Input: 1000, Output: 150},
		{Model: "gemini-3.6-flash", Tier: client.MeterTierFlex, Requests: 1, Input: 1000, Output: 150},
		{Model: "gemini-3.6-flash", Tier: client.MeterTierPriority, Requests: 1, Input: 1000, Output: 150},
		{Model: "gemini-3.6-flash", Tier: client.MeterTierUnknown, Requests: 1, Input: 1000, Output: 150},
	}
	if o := org(t, m, credA); !reflect.DeepEqual(o.Days[0].Usage, want) || !reflect.DeepEqual(o.Hours[0].Usage, want) {
		t.Fatalf("days=%+v\nhours=%+v", o.Days[0].Usage, o.Hours[0].Usage)
	}
}

// A 402 is a refusal whatever its body says, and nothing else is: a 429 that
// names a spend cap, a 402 on a success, a cancellation. A refusal is
// counted on its credential's organization as a failure.
func TestGoogle402IsARefusal(t *testing.T) {
	m, _ := testGoogleMeter(t, []string{credB}, googleFixtureAt.Add(-time.Hour))
	feed(m, fixture(t, "usage-record-gemini-402-v8.1.30.json"), googleReceived)
	o := org(t, m, credB)
	if o.Refusals != 1 || o.LastRefusalAt == nil || !o.LastRefusalAt.Equal(googleFixtureAt) || o.LastSuccessAt != nil || o.ClaudeCodeRefusals != 0 ||
		o.Days[0].Usage[0].Failed != 1 || m.data.Counted != 1 {
		t.Fatalf("the refusal was not counted on its credential: %+v counted=%d", o, m.data.Counted)
	}
	for _, tc := range []struct {
		name      string
		failed    bool
		status    int
		body      string
		refusal   bool
		cancelled bool
	}{
		{"the Interactions API's 402", true, 402, `{"error":{"code":"payment_required","message":"Your Prepay credit balance is depleted."}}`, true, false},
		{"a 402 with no body", true, 402, "", true, false},
		{"a spend cap", true, 429, `{"error":{"code":429,"status":"RESOURCE_EXHAUSTED","message":"spend cap"}}`, false, false},
		{"a 402 on a success", false, 402, "", false, false},
		{"a cancellation", true, 499, "context canceled", false, true},
		{"a server error", true, 500, "", false, false},
	} {
		w := googleRecord(credB, googleFixtureAt)
		w.Failed, w.Failure.StatusCode, w.Failure.Body = tc.failed, tc.status, tc.body
		e, keep, rejected := decodeGoogle(w.bytes(), googleReceived)
		if !keep || rejected || e.refusal != tc.refusal || e.cancelled != tc.cancelled || e.failed != tc.failed {
			t.Fatalf("%s: event=%+v keep=%v rejected=%v", tc.name, e, keep, rejected)
		}
		feed(m, w.bytes(), googleReceived)
	}
	if o := org(t, m, credB); o.Refusals != 3 || m.data.Counted != 7 || o.LastSuccessAt == nil {
		t.Fatalf("refusals=%d counted=%d", o.Refusals, m.data.Counted)
	}
}

// With no credential assigned the Google meter watches: it counts and buckets
// nothing, lists each credential it sees as unlinked with its requests, newest
// first, and writes its file only once it has seen one. Its auth map stays
// empty.
func TestTheGoogleMeterWatchesWithNoCredentialAssigned(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "snapshot.google-meter.json")
	m := newMeterFor(Google, path, &fakeLog{})
	m.restore(nil, googleFixtureAt)
	feed(m, fixture(t, "usage-record-openai-compat-v8.0.77.json"), googleReceived)
	feed(m, fixture(t, "usage-record-v8.0.22.json"), googleReceived)
	other := googleRecord(credA, googleFixtureAt)
	other.Provider = "aistudio"
	feed(m, other.bytes(), googleReceived)
	m.flushIfDue(googleReceived.Add(30 * time.Minute))
	noFileAt(t, path)

	feed(m, googleRecord(credA, googleFixtureAt).bytes(), googleReceived)
	for i := 0; i < 2; i++ {
		feed(m, googleRecord(credB, googleFixtureAt.Add(time.Second)).bytes(), googleReceived)
	}
	if m.data.Counted != 0 || len(m.data.Organizations) != 0 || m.entries != 0 || len(m.data.Auths) != 0 || len(m.data.Unlinked) != 2 {
		t.Fatalf("watching: %+v", m.data)
	}
	m.flushIfDue(googleReceived.Add(31 * time.Minute))
	meter := load(t, path)
	if len(meter.Unlinked) != 2 || meter.Unlinked[0].OrganizationID != credB || meter.Unlinked[0].Requests != 2 || meter.Unlinked[1].OrganizationID != credA ||
		meter.Received != 6 || len(meter.Auths) != 0 {
		t.Fatalf("file: %+v", meter)
	}
	// Assigning one starts counting it from then, and leaves the other noted.
	m.SetLinked([]string{credB}, googleReceived.Add(time.Hour))
	feed(m, googleRecord(credB, googleReceived.Add(time.Hour)).bytes(), googleReceived.Add(time.Hour))
	if o := org(t, m, credB); !o.Since.Equal(googleReceived.Add(time.Hour)) || m.data.Counted != 1 || len(m.data.Unlinked) != 1 || m.data.Unlinked[0].OrganizationID != credA {
		t.Fatalf("assigned: %+v unlinked=%+v", o, m.data.Unlinked)
	}
}

// Every line the Google meter logs names the Google meter, never Claude or
// OpenAI, and no line carries a credential's secret.
func TestGoogleLogLinesNameGoogle(t *testing.T) {
	dir := t.TempDir()
	lines := map[string]logLine{}
	pick := func(log *fakeLog, level string) {
		t.Helper()
		for _, line := range log.logged() {
			if line.level == level {
				lines[line.message] = line
				return
			}
		}
		t.Fatalf("no %s line: %+v", level, log.logged())
	}

	log := &fakeLog{}
	started := OpenFor(Google, filepath.Join(dir, "started.json"), []string{credA, credB}, googleFixtureAt, log)
	started.Stop(client.MeterStopShutdown, googleFixtureAt)
	if logged := log.logged(); len(logged) != 1 || logged[0].fields["organizations"] != 2 {
		t.Fatalf("logged %+v", logged)
	}
	pick(log, "info")

	unreadable := filepath.Join(dir, "unreadable.json")
	if err := os.WriteFile(unreadable, []byte("not json"), 0600); err != nil {
		t.Fatal(err)
	}
	log = &fakeLog{}
	OpenFor(Google, unreadable, nil, googleFixtureAt, log).Stop(client.MeterStopShutdown, googleFixtureAt)
	pick(log, "warn")

	dropping, log := testGoogleMeter(t, []string{credA}, googleFixtureAt)
	for i := 0; i <= intakeSize; i++ {
		dropping.Offer(googleRecord(credA, googleFixtureAt).bytes(), googleReceived)
	}
	dropping.flushIfDue(googleReceived.Add(time.Minute))
	pick(log, "warn")

	log = &fakeLog{}
	unsaved := newMeterFor(Google, filepath.Join(dir, "gone", "snapshot.google-meter.json"), log)
	unsaved.restore([]string{credA}, googleFixtureAt)
	unsaved.flushIfDue(googleReceived.Add(time.Minute))
	pick(log, "warn")

	log = &fakeLog{}
	failed := OpenFor(Google, filepath.Join(dir, "failed.json"), []string{credA}, googleFixtureAt, log)
	failed.beforeApply = func(*event) { panic("injected: BODY-CANARY") }
	failed.Offer(googleRecord(credA, googleFixtureAt).bytes(), googleReceived)
	select {
	case <-failed.exited:
	case <-time.After(10 * time.Second):
		t.Fatal("the worker did not exit")
	}
	pick(log, "error")

	want := []string{
		"quota-cache Google meter counting Gemini API-key traffic",
		"quota-cache could not read its Google meter file and starts counting again",
		"quota-cache Google meter is dropping usage records; Google Cloud credit estimates will be low",
		"quota-cache cannot save its Google meter; Google Cloud credit estimates may lose recent spend",
		"quota-cache Google meter stopped after an internal error; Google Cloud credit estimates are incomplete until Quota Cache reloads",
	}
	for _, message := range want {
		if _, logged := lines[message]; !logged {
			t.Fatalf("never logged %q: %v", message, lines)
		}
	}
	for message := range lines {
		if strings.Contains(message, "Claude") || strings.Contains(message, "OpenAI") || !strings.Contains(message, "Google meter") || googleCanaryIn(message) != "" {
			t.Fatalf("logged %q", message)
		}
	}
}

// Each of the three meters takes in the others' records and counts none of
// them.
func TestEachMeterIgnoresTheGoogleRecordsAndTheyIgnoreTheirs(t *testing.T) {
	claude := fixture(t, "usage-record-v8.0.22.json")
	openai := fixture(t, "usage-record-openai-compat-v8.0.77.json")
	gemini := fixture(t, "usage-record-gemini-v8.1.30.json")
	for name, raw := range map[string][]byte{"Claude": claude, "OpenAI": openai} {
		if e, keep, rejected := decodeGoogle(raw, googleReceived); keep || rejected || e != (event{}) {
			t.Fatalf("the Google meter read the %s record: %+v keep=%v rejected=%v", name, e, keep, rejected)
		}
	}
	for name, decode := range map[string]func([]byte, time.Time) (event, bool, bool){"Claude": decode, "OpenAI": decodeOpenAI} {
		for _, f := range []string{"usage-record-gemini-v8.1.30.json", "usage-record-gemini-402-v8.1.30.json", "usage-record-vertex-v8.1.30.json"} {
			if e, keep, rejected := decode(fixture(t, f), googleReceived); keep || rejected || e != (event{}) {
				t.Fatalf("the %s meter read %s: %+v keep=%v rejected=%v", name, f, e, keep, rejected)
			}
		}
	}
	gm, _ := testGoogleMeter(t, []string{credA}, googleFixtureAt)
	feed(gm, claude, googleReceived)
	feed(gm, openai, googleReceived)
	om, _ := testOpenAIMeter(t, []string{credA}, googleFixtureAt)
	feed(om, gemini, googleReceived)
	cm, _ := testMeter(t, []string{orgA}, googleFixtureAt)
	feed(cm, gemini, googleReceived)
	for name, m := range map[string]*Meter{"Google": gm, "OpenAI": om, "Claude": cm} {
		if m.rejected.Load() != 0 || m.data.Counted != 0 || len(m.data.Auths) != 0 || len(m.data.AuthIDs) != 0 || len(m.data.Unlinked) != 0 || m.entries != 0 {
			t.Fatalf("%s meter: received=%d rejected=%d data=%+v", name, m.received.Load(), m.rejected.Load(), m.data)
		}
	}
}
