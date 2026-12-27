package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/quota-glance/internal/aggregate"
	"github.com/NoorChasib/cpa-plugins/plugins/quota-glance/internal/protocol"
)

const (
	summaryPath = "/v0/management/plugins/quota-glance/summary"
	// The fallback path, for a reader with no CPA console session.
	tokenPath = "/v0/resource/plugins/quota-glance/summary"
	testToken = "8Zx1q-test-token-not-a-real-secret"
)

func bearer(token string) http.Header {
	return http.Header{"Authorization": {"Bearer " + token}}
}

func newTestAPI() *API {
	a := New("quota-glance", testToken)
	a.Publish(aggregate.Document{
		SchemaVersion: 1, GeneratedAtEpoch: 1789012800,
		Credentials: []aggregate.Credential{{ID: "claude-a@example.com.json"}},
		Providers:   []aggregate.Provider{},
	}, Health{Version: "test"})
	return a
}

func get(a *API, path string, headers http.Header) protocol.ManagementResponse {
	return a.Handle(protocol.ManagementRequest{Method: "GET", Path: path, Headers: headers}, time.Now())
}

// Two paths to one document, each with its own gate. The management path is
// CPA's: its middleware has required the full management key before this plugin
// sees the request, so nothing further is checked here. The resource path is
// this plugin's, because CPA authenticates nothing there.
func TestBothSummaryPathsServeTheSameDocumentBehindTheirOwnGate(t *testing.T) {
	a := newTestAPI()

	viaCPA := get(a, summaryPath, nil)
	if viaCPA.StatusCode != http.StatusOK || len(viaCPA.Body) == 0 {
		t.Fatalf("management summary: %d, %d bytes", viaCPA.StatusCode, len(viaCPA.Body))
	}
	if res := get(a, tokenPath, nil); res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("the public path served the document unauthenticated: %d", res.StatusCode)
	}
	viaToken := get(a, tokenPath, bearer(testToken))
	if viaToken.StatusCode != http.StatusOK {
		t.Fatalf("token summary: %d", viaToken.StatusCode)
	}
	if string(viaCPA.Body) != string(viaToken.Body) {
		t.Fatal("the two paths served different documents")
	}
	if viaCPA.Headers.Get("ETag") != viaToken.Headers.Get("ETag") {
		t.Fatal("the two paths disagree on the ETag for one document")
	}
	for _, res := range []protocol.ManagementResponse{viaCPA, viaToken} {
		if got := res.Headers.Get("Cache-Control"); got != "no-store" {
			t.Fatalf("Cache-Control = %q; the document must not be cached by a proxy", got)
		}
	}
}

// While CPA escapes the management tree's strings, the console's copy of the
// summary says so and is otherwise the document the resource tree serves,
// under an ETag of its own, since its bytes differ. Otherwise the two doors
// serve the same bytes again.
func TestTheConsoleSummarySaysWhenCPAEscapesIt(t *testing.T) {
	a := newTestAPI()
	for _, escaped := range []bool{true, false} {
		a.SetStringsEscaped(escaped)
		viaCPA, viaToken := get(a, summaryPath, nil), get(a, tokenPath, bearer(testToken))
		var console, token map[string]any
		if json.Unmarshal(viaCPA.Body, &console) != nil || json.Unmarshal(viaToken.Body, &token) != nil {
			t.Fatalf("escaped %v: %s / %s", escaped, viaCPA.Body, viaToken.Body)
		}
		if console["stringsEscaped"] != escaped || token["stringsEscaped"] != false {
			t.Fatalf("escaped %v: console says %v, token door says %v", escaped, console["stringsEscaped"], token["stringsEscaped"])
		}
		delete(console, "stringsEscaped")
		delete(token, "stringsEscaped")
		if !reflect.DeepEqual(console, token) {
			t.Fatalf("escaped %v: the doors serve different documents", escaped)
		}
		if bytes.Equal(viaCPA.Body, viaToken.Body) == escaped {
			t.Errorf("escaped %v: wrong body equality", escaped)
		}
		plain, consoleTag := viaToken.Headers.Get("ETag"), viaCPA.Headers.Get("ETag")
		if plain == "" || consoleTag == "" || (consoleTag == plain) == escaped {
			t.Errorf("escaped %v: console tag %q, plain tag %q", escaped, consoleTag, plain)
		}
		if escaped {
			headers := bearer(testToken)
			headers.Set("If-None-Match", plain)
			if res := get(a, summaryPath, headers); res.StatusCode != http.StatusOK || !bytes.Equal(res.Body, viaCPA.Body) {
				t.Errorf("request with plain tag did not return the escaped document: %d", res.StatusCode)
			}
		}
		// A conditional request is answered against the copy its door serves.
		if res := get(a, summaryPath, http.Header{"If-None-Match": {viaCPA.Headers.Get("ETag")}}); res.StatusCode != http.StatusNotModified {
			t.Fatalf("escaped %v: console If-None-Match -> %d", escaped, res.StatusCode)
		}
	}
}

func checkRevalidation(t *testing.T, a *API, path, etag string, headers http.Header) {
	t.Helper()
	if len(etag) < 3 || etag[0] != '"' || etag[len(etag)-1] != '"' {
		t.Fatalf("%s returned a non-strong tag %q", path, etag)
	}
	for _, value := range []string{etag, "W/" + etag, "*", `"old", W/` + etag + ` , "other"`} {
		headers.Set("If-None-Match", value)
		res := get(a, path, headers)
		if res.StatusCode != http.StatusNotModified || len(res.Body) != 0 || res.Headers.Get("ETag") != etag {
			t.Fatalf("%s for %q returned %d, %d bytes and ETag %q", path, value, res.StatusCode, len(res.Body), res.Headers.Get("ETag"))
		}
	}
}

func TestETagYields304(t *testing.T) {
	a := newTestAPI()
	headers := bearer(testToken)
	first := get(a, summaryPath, headers)
	etag := first.Headers.Get("ETag")
	checkRevalidation(t, a, summaryPath, etag, headers.Clone())
	checkRevalidation(t, a, tokenPath, etag, headers.Clone())
	headers.Set("If-None-Match", etag)
	// A new document must invalidate the old tag.
	a.Publish(aggregate.Document{SchemaVersion: 1, GeneratedAtEpoch: 1789012900}, Health{})
	for _, path := range []string{summaryPath, tokenPath} {
		if updated := get(a, path, headers); updated.StatusCode != http.StatusOK || updated.Headers.Get("ETag") == etag {
			t.Fatalf("%s did not invalidate the old tag: %d", path, updated.StatusCode)
		}
	}
}

func TestRoutesAreExactAndGETOnly(t *testing.T) {
	a := newTestAPI()
	for _, path := range []string{
		"/v0/management/plugins/quota-glance/summary/",
		"/v0/management/plugins/quota-glance/summary/extra",
		"/v0/resource/plugins/quota-glance/summary/",
		"/v0/resource/plugins/quota-glance/app/",
		"/v0/resource/plugins/quota-glance/",
		"/v0/resource/plugins/quota-glance",
		"/v0/management/plugins/quota-glance/../summary",
		"/v0/management/plugins/quota-glance/status",
		"/v0/resource/plugins/quota-glance/spend/",
		"/v0/resource/plugins/quota-glance/spend/x",
		// /spend exists on the resource tree only.
		"/v0/management/plugins/quota-glance/spend",
	} {
		if res := get(a, path, nil); res.StatusCode != http.StatusNotFound {
			t.Fatalf("%s -> %d; paths match exactly, with no prefix matching", path, res.StatusCode)
		}
	}
	res := a.Handle(protocol.ManagementRequest{Method: "POST", Path: summaryPath}, time.Now())
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("POST -> %d; these routes are GET only", res.StatusCode)
	}
}

func TestSummaryRequiresTheTokenAndFailsBare(t *testing.T) {
	a := newTestAPI()

	for _, tc := range []struct {
		name    string
		headers http.Header
	}{
		{"no header", http.Header{}},
		{"wrong token", bearer("wrong")},
		{"empty bearer", bearer("")},
		{"no scheme", http.Header{"Authorization": {testToken}}},
		// A prefix of the real token must not pass.
		{"prefix", bearer(testToken[:len(testToken)-1])},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := get(a, tokenPath, tc.headers)
			if res.StatusCode != http.StatusUnauthorized {
				t.Fatalf("status = %d; want 401", res.StatusCode)
			}
			// Bare: no body, and nothing hinting at why it failed.
			if len(res.Body) != 0 {
				t.Fatalf("401 carried a body: %s", res.Body)
			}
		})
	}

	res := get(a, tokenPath, bearer(testToken))
	if res.StatusCode != http.StatusOK || len(res.Body) == 0 {
		t.Fatalf("valid token rejected: %d", res.StatusCode)
	}
}

// Throttling must slow a brute force without ever being able to lock the
// operator out. The request carries no peer address — only headers the caller
// supplies — so anything keyed on those is both trivially rotated and trivially
// forged as the operator's own address. Failures are therefore counted
// globally, and a correct token is never throttled at all.
func TestValidTokenIsNeverThrottledAndFailuresAreLimited(t *testing.T) {
	a := newTestAPI()
	const path = tokenPath
	start := time.Unix(1789012800, 0)

	// All three resource routes must share the same twenty-failure window.
	routes := []struct{ method, path string }{{"GET", path}, {"GET", spendPath}, {"POST", redeemTokenPath}}
	for i := 1; i <= 400; i++ {
		headers := bearer("wrong")
		headers.Set("X-Forwarded-For", fmt.Sprintf("203.0.113.%d", i%254+1))
		headers.Set("X-Real-Ip", fmt.Sprintf("198.51.100.%d", i%254+1))
		route := routes[(i-1)%len(routes)]
		res := a.Handle(protocol.ManagementRequest{Method: route.method, Path: route.path, Headers: headers}, start)
		want := http.StatusUnauthorized
		if i > 20 {
			want = http.StatusTooManyRequests
		}
		if res.StatusCode != want {
			t.Fatalf("failure %d on %s: got %d, want %d", i, route.path, res.StatusCode, want)
		}
	}

	// The operator, mid-flood, with the correct token. This must always work.
	if res := a.Handle(protocol.ManagementRequest{
		Method: "GET", Path: path, Headers: bearer(testToken),
	}, start); res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d; a correct token must never be throttled", res.StatusCode)
	}

	// Forging the operator's address cannot throttle them either.
	forged := bearer(testToken)
	forged.Set("X-Forwarded-For", "203.0.113.7")
	if res := a.Handle(protocol.ManagementRequest{Method: "GET", Path: path, Headers: forged}, start); res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d; a forged address must not lock anyone out", res.StatusCode)
	}

	// The window rolls over; failures are never a lasting ban.
	next := start.Add(rateWindow)
	if res := a.Handle(protocol.ManagementRequest{
		Method: "GET", Path: path, Headers: bearer("wrong"),
	}, next); res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d; want 401 once the window elapsed", res.StatusCode)
	}
}

// The limiter must retain nothing derived from caller input.
func TestLimiterRetainsNoCallerSuppliedData(t *testing.T) {
	a := newTestAPI()
	const path = tokenPath
	headers := bearer("wrong")
	headers.Set("X-Forwarded-For", "synthetic-address")
	a.Handle(protocol.ManagementRequest{Method: "GET", Path: path, Headers: headers}, time.Unix(1789012800, 0))
	// This is the complete retained state. A new input-bearing field must
	// trigger review even if all the counting checks continue to pass.
	type counter struct {
		mu    sync.Mutex
		start time.Time
		count int
	}
	if !reflect.TypeFor[limiter]().ConvertibleTo(reflect.TypeFor[counter]()) {
		t.Error("unexpected retained limiter state")
	}
	// A counter, not a map keyed on unbounded input.
	if a.limiter.count == 0 {
		t.Fatal("failures were not counted")
	}
}

// The token is compared in constant time and never held in recoverable form.
func TestTokenIsHashedComparedInConstantTimeAndNeverEmitted(t *testing.T) {
	source, err := os.ReadFile("api.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(source), "subtle.ConstantTimeCompare") {
		t.Fatal("token comparison must use crypto/subtle.ConstantTimeCompare")
	}

	a := newTestAPI()
	if a.tokenHash != sha256.Sum256([]byte(testToken)) {
		t.Fatal("wrong configured digest")
	}
	// Check direct fields independently of the digest. A second plaintext
	// field alongside a correct digest must still fail.
	state := reflect.ValueOf(a).Elem()
	for i := range state.NumField() {
		field := state.Field(i)
		switch field.Kind() {
		case reflect.String:
			if strings.Contains(field.String(), testToken) {
				t.Errorf("configured token retained in %s", state.Type().Field(i).Name)
			}
		case reflect.Array, reflect.Slice:
			if field.Type().Elem().Kind() == reflect.Uint8 && bytes.Contains(field.Bytes(), []byte(testToken)) {
				t.Errorf("configured bytes retained in %s", state.Type().Field(i).Name)
			}
		}
	}
	// Nothing the API emits on any route contains the token.
	for _, path := range []string{
		tokenPath,
		"/v0/resource/plugins/quota-glance/app",
		"/v0/management/plugins/quota-glance/health",
		"/v0/management/plugins/quota-glance/windows",
		"/v0/resource/plugins/quota-glance/missing",
		"/v0/resource/plugins/quota-glance/spend",
	} {
		res := get(a, path, bearer(testToken))
		emitted := string(res.Body)
		for _, values := range res.Headers {
			emitted += strings.Join(values, " ")
		}
		if strings.Contains(emitted, testToken) {
			t.Fatalf("%s echoed the token", path)
		}
	}
}

// Until a token is configured the summary route is closed, not open. A blank
// credential must never satisfy it, and "Bearer " plus whitespace trims to the
// empty string.
func TestUnconfiguredTokenClosesTheRouteRatherThanOpeningIt(t *testing.T) {
	a := New("quota-glance", "")
	for _, value := range []string{"", " ", "   ", "\t"} {
		res := get(a, tokenPath, http.Header{"Authorization": {"Bearer " + value}})
		if res.StatusCode != http.StatusUnauthorized {
			t.Fatalf("Bearer %q -> %d; an unset token must not authenticate", value, res.StatusCode)
		}
	}
	// And a blank value is still refused once a real token exists.
	a.SetToken(testToken)
	if res := get(a, tokenPath, http.Header{"Authorization": {"Bearer  "}}); res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d", res.StatusCode)
	}
	if res := get(a, tokenPath, bearer(testToken)); res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", res.StatusCode)
	}
}

// The app shell is served without authentication because CPA runs none on a
// resource route. It must therefore carry no data at all.
func TestAppShellIsPublicAndDataFree(t *testing.T) {
	a := newTestAPI()
	res := get(a, "/v0/resource/plugins/quota-glance/app", nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", res.StatusCode)
	}
	body := string(res.Body)
	for _, secret := range []string{"claude-a@example.com.json", "1789012800"} {
		if strings.Contains(body, secret) {
			t.Fatalf("the public shell leaked %q", secret)
		}
	}
	for _, header := range []string{"Content-Security-Policy", "X-Content-Type-Options", "ETag"} {
		if res.Headers.Get(header) == "" {
			t.Fatalf("missing %s", header)
		}
	}
}

func TestManagementRoutesServeDiagnostics(t *testing.T) {
	a := newTestAPI()
	// CPA's management middleware has already required the management key, so
	// nothing is presented here.
	if res := get(a, "/v0/management/plugins/quota-glance/health", nil); res.StatusCode != http.StatusOK ||
		!strings.Contains(string(res.Body), `"watcher"`) {
		t.Fatalf("health = %d %s", res.StatusCode, res.Body)
	}
	if res := get(a, "/v0/management/plugins/quota-glance/windows", nil); res.StatusCode != http.StatusOK ||
		!strings.Contains(string(res.Body), `"windows"`) {
		t.Fatalf("windows = %d %s", res.StatusCode, res.Body)
	}
}

func TestWindowsListOnlyReportingCredentials(t *testing.T) {
	data, err := os.ReadFile("../../testdata/golden/summary-degraded.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc aggregate.Document
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	a := newTestAPI()
	a.Publish(doc, Health{})
	res := get(a, "/v0/management/plugins/quota-glance/windows", bearer(testToken))
	var body struct {
		Windows []struct {
			Provider string   `json:"provider"`
			RowID    string   `json:"row_id"`
			Key      string   `json:"window_key"`
			IDs      []string `json:"credentials"`
		} `json:"windows"`
	}
	if res.StatusCode != 200 || json.Unmarshal(res.Body, &body) != nil {
		t.Fatalf("windows=%d %s", res.StatusCode, res.Body)
	}
	expected := map[string][]string{
		"weekly_fable": {"claude-fresh@example.com.json", "claude-weekly-spent@example.com.json"},
		"session":      {"claude-fresh@example.com.json", "claude-weekly-spent@example.com.json", "claude-stale@example.com.json", "claude-failing@example.com.json", "claude-disabled@example.com.json", "claude-unavailable@example.com.json"},
	}
	for _, w := range body.Windows {
		if ids, ok := expected[w.RowID]; ok && w.Provider == "claude" {
			if w.Key != w.RowID || !reflect.DeepEqual(w.IDs, ids) {
				t.Errorf("unexpected reporters for %s: %+v", w.RowID, w)
			}
			delete(expected, w.RowID)
		}
	}
	if len(expected) > 0 {
		t.Errorf("missing Claude windows %v", expected)
	}
}

// Serving a summary must not depend on the file readers or watcher.
func TestAPIDoesNotDependOnSourceOrWatch(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", ".").CombinedOutput()
	if err != nil {
		t.Fatalf("go list -deps . failed: %v\n%s", err, out)
	}
	for _, forbidden := range []string{
		"github.com/NoorChasib/cpa-plugins/plugins/quota-glance/internal/source",
		"github.com/NoorChasib/cpa-plugins/plugins/quota-glance/internal/watch",
		"github.com/fsnotify/fsnotify",
	} {
		for _, dep := range strings.Fields(string(out)) {
			if dep == forbidden {
				t.Fatalf("internal/api depends on %s; serving must not be able to read or watch the filesystem", forbidden)
			}
		}
	}
}

func TestAppShellRevalidates(t *testing.T) {
	a := newTestAPI()
	const path = "/v0/resource/plugins/quota-glance/app"
	first := get(a, path, nil)
	etag := first.Headers.Get("ETag")
	if etag == "" {
		t.Fatal("no ETag on the shell")
	}
	if got := first.Headers.Get("Cache-Control"); got == "no-store" {
		t.Fatalf("Cache-Control = %q; no-store prevents revalidation entirely", got)
	}
	checkRevalidation(t, a, path, etag, http.Header{})
	// Revalidation must stay unauthenticated, like the shell itself.
	if third := get(a, path, http.Header{"If-None-Match": {`"stale"`}}); third.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", third.StatusCode)
	}
}
