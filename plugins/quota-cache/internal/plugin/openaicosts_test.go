package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/client"
	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/internal/cache"
	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/internal/protocol"
	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/internal/quota"
	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/internal/settings"
)

const costsAdminKey = "sk-admin-SECRET-ADMIN-KEY-0123456789"

// costsHost answers OpenAI's cost report with one day of $1.25 for the
// organization its header names, or with status when that is set, and keeps
// every request and log line. It holds no CPA credential.
type costsHost struct {
	mu       sync.Mutex
	requests []protocol.HostHTTPRequest
	lines    []logLine
	status   int
}

func (*costsHost) ListAuth(context.Context) ([]protocol.HostAuthFileEntry, error) { return nil, nil }
func (*costsHost) GetAuth(context.Context, string) ([]byte, error) {
	panic("the cost report must not read a CPA credential")
}
func (h *costsHost) HTTPDo(_ context.Context, req protocol.HostHTTPRequest) (protocol.HostHTTPResponse, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.requests = append(h.requests, req)
	if h.status != 0 {
		return protocol.HostHTTPResponse{StatusCode: h.status}, nil
	}
	day := client.MeterDayStart(time.Now().UTC()).Add(-2 * 24 * time.Hour).Unix()
	body, _ := json.Marshal(map[string]any{"object": "page", "has_more": false, "data": []any{
		map[string]any{"start_time": day, "end_time": day + 86400, "results": []any{map[string]any{"amount": map[string]any{"value": 1.25, "currency": "usd"}}}},
	}})
	return protocol.HostHTTPResponse{StatusCode: 200, Headers: map[string][]string{"Openai-Organization": {proSlug}}, Body: body}, nil
}
func (h *costsHost) Log(_ context.Context, level, message string, fields map[string]any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.lines = append(h.lines, logLine{level, message, fields})
}

func (h *costsHost) sent() []protocol.HostHTTPRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]protocol.HostHTTPRequest(nil), h.requests...)
}

func costsFetcher(host Host, key string, projects []string) hostFetcher {
	holder := &atomic.Pointer[openAICostsConfig]{}
	holder.Store(&openAICostsConfig{key: key, projects: projects})
	return hostFetcher{host: host, openAICosts: holder}
}

// openai-admin-projects is read trimmed, sorted and without repeats, so two
// spellings of one filter are one; anything else rejects the configuration.
func TestOpenAIAdminProjectsAreRead(t *testing.T) {
	for _, tc := range []struct {
		text string
		want []string
	}{
		{"", []string{}},
		{"   ", []string{}},
		{"proj_abc", []string{"proj_abc"}},
		{" proj_b , proj_a,proj_b ", []string{"proj_a", "proj_b"}},
		{"proj_" + strings.Repeat("x", 59), []string{"proj_" + strings.Repeat("x", 59)}},
		{strings.TrimSuffix(strings.Repeat("p,", 16), ","), []string{"p"}},
		{"a", []string{"a"}},
		{"proj_a,", nil},
		{",proj_a", nil},
		{"proj_a,,proj_b", nil},
		{"proj a", nil},
		{"proj_a;proj_b", nil},
		{"proj_é", nil},
		{"proj_" + strings.Repeat("x", 60), nil},
		{strings.TrimSuffix(strings.Repeat("p,", 17), ","), nil},
	} {
		got, ok := parseOpenAIAdminProjects(tc.text)
		if (tc.want == nil) == ok || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%q: %q, %v; want %q", tc.text, got, ok, tc.want)
		}
	}
}

// The cost report's account reaches the snapshot, the status page and the
// log, so it is a fingerprint of the key and the filter, never any part of
// either. Rotating the key or changing the filter is a new account; the same
// filter spelled otherwise is the same one.
func TestOpenAICostsAccountIsAFingerprintOfKeyAndFilter(t *testing.T) {
	sorted, _ := parseOpenAIAdminProjects("proj_b,proj_a")
	again, _ := parseOpenAIAdminProjects(" proj_a , proj_b ")
	id := openAICostsAccount(costsAdminKey, sorted)
	if !strings.HasPrefix(id, "key-") || len(id) != len("key-")+12 {
		t.Fatalf("id = %q", id)
	}
	for i := 0; i+6 <= len(costsAdminKey); i++ {
		if strings.Contains(id, costsAdminKey[i:i+6]) {
			t.Fatalf("id %q contains part of the key", id)
		}
	}
	if openAICostsAccount(costsAdminKey, again) != id {
		t.Fatal("one filter spelled two ways is two accounts")
	}
	for name, other := range map[string]string{
		"rotated key":       openAICostsAccount(costsAdminKey+"x", sorted),
		"narrower filter":   openAICostsAccount(costsAdminKey, []string{"proj_a"}),
		"whole org":         openAICostsAccount(costsAdminKey, []string{}),
		"OpenRouter's name": openRouterAccount(costsAdminKey),
	} {
		if other == id {
			t.Errorf("%s keeps the account name", name)
		}
	}
	if openAICostsAccount(costsAdminKey, nil) != openAICostsAccount(costsAdminKey, []string{}) {
		t.Error("no filter is two accounts")
	}
}

// Listed only while a key is configured, polled with that key and filter,
// and never with a key or filter the account no longer names.
func TestOpenAICostsIsListedAndFetchedWithTheConfiguredKey(t *testing.T) {
	host := &costsHost{}
	if accounts, err := costsFetcher(host, "", nil).List(context.Background()); err != nil || len(accounts) != 0 {
		t.Fatalf("no key: %+v %v", accounts, err)
	}
	f := costsFetcher(host, costsAdminKey, []string{"proj_a"})
	accounts, err := f.List(context.Background())
	if err != nil || len(accounts) != 1 || accounts[0].Provider != quota.OpenAICostsProvider || accounts[0].AuthIndex != openAICostsAccount(costsAdminKey, []string{"proj_a"}) {
		t.Fatalf("accounts = %+v %v", accounts, err)
	}
	observation, err := f.Fetch(context.Background(), accounts[0], nil)
	if err != nil {
		t.Fatal(err)
	}
	sent := host.sent()
	if len(sent) != 1 || sent[0].Headers["Authorization"][0] != "Bearer "+costsAdminKey || !strings.HasSuffix(sent[0].URL, "&project_ids=proj_a") {
		t.Fatalf("sent = %+v", sent)
	}
	if r := observation.OpenAICosts; r == nil || r.Organization != proSlug || len(r.Days) != 1 || r.Days[0].USD != "1.25" ||
		!reflect.DeepEqual(r.Projects, []string{"proj_a"}) || !observation.RequestSent || observation.HTTPStatus != 200 || observation.Quota == nil {
		t.Fatalf("observation = %+v", observation)
	}
	for _, retired := range []openAICostsConfig{{key: "", projects: []string{"proj_a"}}, {key: "sk-admin-new", projects: []string{"proj_a"}}, {key: costsAdminKey, projects: []string{"proj_b"}}} {
		f.openAICosts.Store(&retired)
		if _, err := f.Fetch(context.Background(), accounts[0], nil); err == nil {
			t.Fatalf("%+v: fetched an account its configuration no longer names", retired)
		}
	}
	if len(host.sent()) != 1 {
		t.Fatal("a request was sent for a retired key or filter")
	}
}

// Each page of the report is the poll's own request: a 429 on the second
// page is the poll's rate limit, as on the first.
func TestOpenAICostsRateLimitOnALaterPage(t *testing.T) {
	host := &pagedHost{responses: []protocol.HostHTTPResponse{
		{StatusCode: 200, Body: []byte(`{"data":[],"has_more":true,"next_page":"p2"}`)},
		{StatusCode: 429, Headers: map[string][]string{"Retry-After": {"120"}}},
	}}
	f := costsFetcher(host, costsAdminKey, nil)
	accounts, _ := f.List(context.Background())
	observation, err := f.Fetch(context.Background(), accounts[0], nil)
	var limited cache.RateLimited
	if !errors.As(err, &limited) || limited.RetryAfter.IsZero() || observation.HTTPStatus != 429 || !observation.RequestSent {
		t.Fatalf("observation = %+v, err = %v", observation, err)
	}
}

// pagedHost answers each request with the next of its responses.
type pagedHost struct {
	testHost
	mu        sync.Mutex
	responses []protocol.HostHTTPResponse
	n         int
}

func (h *pagedHost) HTTPDo(context.Context, protocol.HostHTTPRequest) (protocol.HostHTTPResponse, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.n++
	return h.responses[h.n-1], nil
}

func checkCostsLog(t *testing.T, lines []logLine) {
	t.Helper()
	for _, line := range lines {
		raw, err := json.Marshal(line.fields)
		if err != nil {
			t.Fatal(err)
		}
		text := line.message + string(raw)
		if strings.Contains(text, costsAdminKey) || strings.Contains(text, proSlug) {
			t.Fatal("log contains private cost information")
		}
	}
}

func checkCostsFiles(t *testing.T, path string) {
	t.Helper()
	dir := filepath.Dir(path)
	files, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, file := range files {
		name := filepath.Join(dir, file.Name())
		raw, err := os.ReadFile(name)
		if name != path && os.IsNotExist(err) {
			continue // A temporary file may already have been renamed.
		}
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), costsAdminKey) {
			t.Fatalf("admin key reached %s", file.Name())
		}
		found = found || name == path
	}
	if !found {
		t.Fatal("no snapshot to inspect")
	}
}

// End to end through configure and the real writer: adding the key starts
// polling on the running cache, changing the filter retires the entry for a
// new one, and removing the key retires it. The key never reaches the
// snapshot, any file beside it, or the log. A filter that is not one rejects
// the configuration.
func TestOpenAICostsKeyIsLiveAndNeverPersisted(t *testing.T) {
	host := &costsHost{}
	p := New(host)
	defer p.Shutdown()
	path := filepath.Join(t.TempDir(), "cache", "snapshot.json")
	configure := func(method, extra string) error {
		t.Helper()
		raw, _ := json.Marshal(protocol.LifecycleRequest{SchemaVersion: 6, ConfigYAML: []byte("cache-path: " + path + "\nrequest-spacing: 1s\n" + extra)})
		_, err := p.Handle(method, raw)
		return err
	}
	if err := configure(protocol.MethodPluginRegister, ""); err != nil {
		t.Fatal(err)
	}
	writer := p.cache
	if err := configure(protocol.MethodPluginReconfigure, "openai-admin-key: "+costsAdminKey+"\nopenai-admin-projects: proj_b, proj_a\n"); err != nil {
		t.Fatal(err)
	}
	if p.cache != writer {
		t.Fatal("adding the key restarted the writer")
	}
	key := client.Key(client.ProviderOpenAICosts, openAICostsAccount(costsAdminKey, []string{"proj_a", "proj_b"}))
	snapshot := waitFor(t, path, func(s client.Snapshot) bool {
		entry, ok := s.Entries[key]
		return ok && entry.OpenAICosts != nil && entry.LastError == ""
	})
	entry := snapshot.Entries[key]
	checkCostsFiles(t, path)
	if r := entry.OpenAICosts; r.Organization != proSlug || !reflect.DeepEqual(r.Projects, []string{"proj_a", "proj_b"}) || len(r.Days) != 1 ||
		entry.Quota == nil || entry.Quota.Schema != 1 || !entry.ObservedAt.IsZero() {
		t.Fatalf("entry = %+v", entry)
	}
	if sent := host.sent(); !strings.HasSuffix(sent[0].URL, "&project_ids=proj_a&project_ids=proj_b") {
		t.Fatalf("url = %s", sent[0].URL)
	}

	if err := configure(protocol.MethodPluginReconfigure, "openai-admin-key: "+costsAdminKey+"\n"); err != nil {
		t.Fatal(err)
	}
	whole := client.Key(client.ProviderOpenAICosts, openAICostsAccount(costsAdminKey, nil))
	waitFor(t, path, func(s client.Snapshot) bool {
		_, old := s.Entries[key]
		entry, ok := s.Entries[whole]
		return !old && ok && entry.OpenAICosts != nil
	})
	checkCostsFiles(t, path)

	if err := configure(protocol.MethodPluginReconfigure, "openai-admin-key: "+costsAdminKey+"\nopenai-admin-projects: proj_a,\n"); err == nil ||
		err.Error() != "openai-admin-projects must list at most 16 OpenAI project IDs, separated by commas" {
		t.Fatalf("a filter that is not one: %v", err)
	}
	if err := configure(protocol.MethodPluginReconfigure, ""); err != nil {
		t.Fatal(err)
	}
	waitFor(t, path, func(s client.Snapshot) bool {
		_, ok := s.Entries[whole]
		return !ok
	})
	checkCostsFiles(t, path)
	host.mu.Lock()
	defer host.mu.Unlock()
	checkCostsLog(t, host.lines)
}

// A failed poll of the report is logged as any failed poll is: the provider
// and the fingerprint, never the key.
func TestOpenAICostsFailureIsLoggedWithoutTheKey(t *testing.T) {
	host := &costsHost{status: 403}
	f := costsFetcher(host, costsAdminKey, nil)
	accounts, _ := f.List(context.Background())
	if _, err := f.Fetch(context.Background(), accounts[0], nil); err == nil || err.Error() != "quota fetch failed" {
		t.Fatalf("err = %v", err)
	}
	f.ReportFailure(context.Background(), cache.Failure{Provider: accounts[0].Provider, AuthIndex: accounts[0].AuthIndex, HTTPStatus: 403, NextAttempt: time.Now()})
	if len(host.lines) != 1 || host.lines[0].fields["provider"] != "openai-costs" || host.lines[0].fields["auth_index"] != accounts[0].AuthIndex || host.lines[0].fields["http_status"] != 403 {
		t.Fatalf("lines = %+v", host.lines)
	}
	checkCostsLog(t, host.lines)
}

// The OpenAI lane's publisher reads the report from the snapshot's
// openai-costs entry, the newest observed when two are listed, and the
// state uses it; Claude's never reads it.
func TestOpenAIStateReadsTheCostReportFromTheSnapshot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cache", "snapshot.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 10, 7, 0, 0, 0, 0, time.UTC)
	reportOf := func(usd string, observed time.Time) client.Entry {
		return client.Entry{Provider: client.ProviderOpenAICosts, Quota: &client.Quota{Schema: 1, ObservedAt: observed}, LastAttempt: observed,
			OpenAICosts: &client.OpenAICostReport{Organization: proSlug, Projects: []string{}, StartingAt: day, FetchedAt: observed,
				Days: []client.OpenAICostDay{{StartingAt: day, USD: usd}}}}
	}
	older, newer := reportOf("99", publishAt.Add(-48*time.Hour)), reportOf("3.5", publishAt.Add(-time.Hour))
	newer.LastError = "quota fetch failed"
	raw, _ := json.Marshal(client.Snapshot{Schema: 1, WrittenAt: publishAt, ProviderCooldown: map[string]time.Time{}, Entries: map[string]client.Entry{
		"openai-costs:key-000000000001": older, "openai-costs:key-000000000002": newer,
	}})
	writeFile(t, path, raw)
	raw, _ = json.Marshal(map[string]any{"schema": 1, "revision": 1, "renewals": map[string]any{}, "apiCredits": map[string]any{
		proAccount: map[string]any{"monthlyUsd": "500", "renews": "2026-10-05", "rev": 1, "updatedAt": "2026-10-01T00:00:00Z"},
	}})
	writeFile(t, client.OpenAISettingsPath(path), raw)
	meter := client.APIMeter{Schema: client.MeterSchema, Since: day.Add(-48 * time.Hour), StartedAt: day, FlushedAt: publishAt,
		Gaps: []client.MeterGap{}, Unlinked: []client.MeterUnlinked{}, Auths: map[string]client.MeterAuth{}, AuthIDs: map[string]client.MeterAuthID{},
		Organizations: map[string]client.MeterOrganization{proSlug: {Since: day.Add(-48 * time.Hour), Hours: []client.MeterBucket{},
			Days: []client.MeterBucket{{Start: day, Usage: []client.MeterUsage{{Model: "gpt-6-sol", Requests: 1, Input: 1_000_000}}}}}}}
	raw, _ = json.Marshal(meter)
	writeFile(t, client.OpenAIMeterPath(path), raw)
	items := []creditItem{{id: proAccount, credit: client.APICredit{Label: "Pro", OrganizationID: proSlug}}}
	source := client.CreditOrganizations{State: client.OrganizationsStateOK, Revision: "1"}
	publish := func(spec *laneSpec) *client.CreditState {
		p := newPublisher(path, "test", spec, settings.OpenFor(spec.settings, path), func() ([]creditItem, client.CreditOrganizations) { return items, source }, nil)
		state, ok := p.compute(publishAt)
		if !ok {
			t.Fatal("nothing computed")
		}
		return state
	}
	d := publish(openAISpec).APICredits
	want := &client.CreditCostReport{FetchedAtEpoch: epochPointer(publishAt.Add(-time.Hour)), Organization: proSlug, Projects: []string{},
		ThroughEpoch: epochPointer(day.Add(24 * time.Hour)), LastError: "quota fetch failed", LastAttemptEpoch: epochPointer(publishAt.Add(-time.Hour))}
	if !reflect.DeepEqual(d.CostReport, want) {
		t.Fatalf("cost report = %+v", d.CostReport)
	}
	a := d.Accounts[0]
	if a.CostReport == nil || a.CostReport.SpentText != "$3.50" || a.CostReport.MatchedBy != client.CreditCostReportMatchedHeader || a.SpentText != "$3.50" {
		t.Fatalf("account = %+v %+v", a, a.CostReport)
	}
	if d := publish(claudeSpec).APICredits; d.CostReport != nil || d.Accounts[0].CostReport != nil {
		t.Fatalf("Claude's state read the cost report: %+v", d)
	}
	// A retry under way after the failure still reads as failing, though the
	// cache has replaced the entry's last_error with "refresh pending".
	newer.LastError, newer.Failures, newer.LastAttempt = "refresh pending", 1, publishAt
	raw, _ = json.Marshal(client.Snapshot{Schema: 1, WrittenAt: publishAt, ProviderCooldown: map[string]time.Time{}, Entries: map[string]client.Entry{
		"openai-costs:key-000000000001": older, "openai-costs:key-000000000002": newer,
	}})
	writeFile(t, path, raw)
	d = publish(openAISpec).APICredits
	want.LastError, want.LastAttemptEpoch = "quota fetch failed", epochPointer(publishAt)
	if !reflect.DeepEqual(d.CostReport, want) || !slices.Contains(d.Accounts[0].DataIssues, client.CreditIssueCostsFailing) {
		t.Fatalf("retry: cost report = %+v, issues %v", d.CostReport, d.Accounts[0].DataIssues)
	}
}

func epochPointer(t time.Time) *int64 {
	epoch := t.Unix()
	return &epoch
}

// The browser checks nested observation freshness in cost_report_checks.
// The status page names the entry, offers it in the provider filter, and
// says in its footnote that only openai-admin-key makes Quota Cache ask
// OpenAI anything.
func TestStatusPageNamesTheCostReport(t *testing.T) {
	for _, rule := range []string{
		"'openai-costs': 'OpenAI cost report'",
		"'openai-costs': 'api.openai.com/v1/organization/costs'",
	} {
		if !strings.Contains(sidebarApp, rule) {
			t.Fatalf("page script lost %q", rule)
		}
	}
	for _, rule := range []string{
		`<option value="openai-costs">OpenAI cost report</option>`,
		"and sends nothing to OpenAI. Only with openai-admin-key in its configuration does Quota Cache ask OpenAI anything",
	} {
		if !strings.Contains(sidebarHTML, rule) {
			t.Fatalf("the page lost %q", rule)
		}
	}
}

func TestInvalidCostDayCannotBlockAnotherPoll(t *testing.T) {
	host := &pagedHost{responses: []protocol.HostHTTPResponse{
		{StatusCode: 200, Body: []byte(`{"data":[]}`)},
		{StatusCode: 200, Body: []byte(`{"data":[{"start_time":253402300800,"end_time":253402387200,"results":[]}]}`)},
		{StatusCode: 200, Body: []byte(`{"data":{"total_credits":20,"total_usage":7.5}}`)},
	}}
	f := costsFetcher(host, costsAdminKey, nil)
	f.openRouterKey = &atomic.Pointer[string]{}
	path := filepath.Join(t.TempDir(), "cache", "snapshot.json")
	c, err := cache.Open(cache.Options{Path: path, Interval: time.Minute, Spacing: time.Second}, f)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	poll := func(at time.Time) client.Snapshot {
		t.Helper()
		if err := c.Step(t.Context(), at); err != nil {
			t.Fatal(err)
		}
		s, err := client.Load(path)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	now := time.Now().UTC()
	key := client.Key(client.ProviderOpenAICosts, openAICostsAccount(costsAdminKey, nil))
	first := poll(now).Entries[key]
	if first.OpenAICosts == nil {
		t.Fatal("no initial report")
	}
	failed := poll(now.Add(time.Minute)).Entries[key]
	if failed.LastError == "" || !reflect.DeepEqual(failed.OpenAICosts, first.OpenAICosts) {
		t.Fatal("lost last good report")
	}
	router := "synthetic-router-key"
	f.openRouterKey.Store(&router)
	next := poll(now.Add(time.Minute + time.Second))
	if host.n != 3 || next.Entries[client.Key(quota.OpenRouterProvider, openRouterAccount(router))].Quota == nil || next.Totals.Successes != 2 {
		t.Fatal("unrelated poll blocked")
	}
}
