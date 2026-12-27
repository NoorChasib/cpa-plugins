package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	qc "github.com/NoorChasib/cpa-plugins/plugins/quota-cache/client"
	"github.com/NoorChasib/cpa-plugins/plugins/quota-glance/internal/protocol"
	"github.com/NoorChasib/cpa-plugins/plugins/quota-glance/internal/watch"
)

type logLine struct {
	level   string
	message string
	fields  map[string]any
}

type fakeHost struct {
	mu    sync.Mutex
	files []protocol.HostAuthFileEntry
	err   error
	lines []logLine
	// requests records every provider request the plugin made. The lifecycle
	// tests assert it stays empty: building and serving the document must never
	// reach a provider, whatever redemption is configured to allow.
	requests []protocol.HostHTTPRequest
	// cooldowns records every CPA cooldown clear the plugin asked for. Only a
	// confirmed reset clears one, so serving, reconfiguring and a press that
	// is refused before the provider must leave it empty.
	cooldowns []string
	// panicking, when set, is what ListAuth panics with: a fault deep inside a
	// rebuild.
	panicking string
}

func (h *fakeHost) ListAuth(context.Context) ([]protocol.HostAuthFileEntry, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.panicking != "" {
		panic(h.panicking)
	}
	return h.files, h.err
}

func (h *fakeHost) panicWith(value string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.panicking = value
}

func (h *fakeHost) Log(_ context.Context, level, message string, fields map[string]any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.lines = append(h.lines, logLine{level, message, fields})
}

func (h *fakeHost) GetAuth(context.Context, string) ([]byte, error) {
	return []byte(`{"access_token":"synthetic","account_id":"synthetic-account"}`), nil
}

func (h *fakeHost) HTTPDo(_ context.Context, request protocol.HostHTTPRequest) (protocol.HostHTTPResponse, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.requests = append(h.requests, request)
	return protocol.HostHTTPResponse{StatusCode: 200, Body: []byte(`{"credits":[]}`)}, nil
}

func (h *fakeHost) ResetCooldown(_ context.Context, authIndex string) (protocol.HostRoutingResetCooldownResponse, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.cooldowns = append(h.cooldowns, authIndex)
	return protocol.HostRoutingResetCooldownResponse{AuthIndex: authIndex}, nil
}

func (h *fakeHost) cooldownClears() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.cooldowns...)
}

func (h *fakeHost) providerRequests() []protocol.HostHTTPRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]protocol.HostHTTPRequest, len(h.requests))
	copy(out, h.requests)
	return out
}

func (h *fakeHost) logged() []logLine {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]logLine, len(h.lines))
	copy(out, h.lines)
	return out
}

func fixtureSnapshot(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "testdata", "snapshots", "seven-credentials.json"))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func configure(t *testing.T, p *Plugin, yaml string) (protocol.Registration, error) {
	t.Helper()
	return lifecycle(t, p, protocol.MethodPluginRegister, yaml, 4)
}

func reconfigure(t *testing.T, p *Plugin, yaml string) (protocol.Registration, error) {
	t.Helper()
	return lifecycle(t, p, protocol.MethodPluginReconfigure, yaml, 4)
}

func lifecycle(t *testing.T, p *Plugin, method, yaml string, schema uint32) (protocol.Registration, error) {
	t.Helper()
	raw, err := json.Marshal(protocol.LifecycleRequest{ConfigYAML: []byte(yaml), SchemaVersion: schema})
	if err != nil {
		t.Fatal(err)
	}
	result, err := p.Handle(method, raw)
	if err != nil {
		return protocol.Registration{}, err
	}
	return result.(protocol.Registration), nil
}

func newFixturePlugin(t *testing.T) (*Plugin, *fakeHost, string) {
	t.Helper()
	dir := t.TempDir()
	cachePath := filepath.Join(dir, "snapshot.json")
	if err := os.WriteFile(cachePath, fixtureSnapshot(t), 0o600); err != nil {
		t.Fatal(err)
	}
	host := &fakeHost{files: []protocol.HostAuthFileEntry{
		{AuthIndex: "claude-sierra@example.com.json", Provider: "claude"},
		{AuthIndex: "claude-agency@example.com.json", Provider: "claude"},
		{AuthIndex: "claude-charlie@example.com.json", Provider: "claude"},
		{AuthIndex: "claude-noor@example.com.json", Provider: "claude"},
		{AuthIndex: "5f2b8c41d09e7a36", Provider: "claude", Email: "november@example.com"},
		{AuthIndex: "codex-noor@example.com.json", Provider: "codex"},
		{AuthIndex: "xai-noor@example.com.json", Provider: "xai"},
	}}
	p := New(host)
	t.Cleanup(p.Shutdown)
	if _, err := configure(t, p, fixtureConfig(cachePath)); err != nil {
		t.Fatal(err)
	}
	return p, host, cachePath
}

// fixtureConfig is newFixturePlugin's configuration, for a test that
// reconfigures it unchanged.
func fixtureConfig(cachePath string) string {
	return "cache-path: " + cachePath + "\ndata-dir: " + filepath.Join(filepath.Dir(cachePath), "data") + "\nweb-token: test-token\nstale-after: 45m\n"
}

// dispatch invokes the plugin in process. No test needs a CPA server.
func dispatch(t *testing.T, p *Plugin, req protocol.ManagementRequest) protocol.ManagementResponse {
	t.Helper()
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	result, err := p.Handle(protocol.MethodManagementHandle, raw)
	if err != nil {
		t.Fatal(err)
	}
	return result.(protocol.ManagementResponse)
}

func postJSON(t *testing.T, p *Plugin, path string, body []byte) protocol.ManagementResponse {
	t.Helper()
	return dispatch(t, p, protocol.ManagementRequest{Method: "POST", Path: path, Body: body,
		Headers: http.Header{"Content-Type": {"application/json"}, "Authorization": {"Bearer test-key"}},
	})
}

func resource(t *testing.T, p *Plugin, suffix string, headers http.Header) protocol.ManagementResponse {
	t.Helper()
	return dispatch(t, p, protocol.ManagementRequest{Method: "GET", Path: "/v0/resource/plugins/quota-glance" + suffix, Headers: headers})
}

func summary(t *testing.T, p *Plugin) protocol.ManagementResponse {
	t.Helper()
	return managementGet(t, p, "/v0/management/plugins/quota-glance/summary")
}

func managementGet(t *testing.T, p *Plugin, path string) protocol.ManagementResponse {
	t.Helper()
	return dispatch(t, p, protocol.ManagementRequest{Method: "GET", Path: path, Headers: http.Header{"Authorization": {"Bearer test-key"}}})
}

func waitForDocument(t *testing.T, p *Plugin, match func(map[string]any) bool) map[string]any {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var last map[string]any
	for time.Now().Before(deadline) {
		res := summary(t, p)
		if res.StatusCode == http.StatusOK {
			var doc map[string]any
			if json.Unmarshal(res.Body, &doc) == nil {
				last = doc
				if match(doc) {
					return doc
				}
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("document never matched; last = %v", last)
	return nil
}

func TestPluginServesTheSnapshotItWasPointedAt(t *testing.T) {
	p, _, _ := newFixturePlugin(t)
	doc := waitForDocument(t, p, builtDocument)
	// The runtime builds against the wall clock, and the committed fixture was
	// observed well before now, so it must be reported as stale rather than
	// presented as current. Freshness follows observed_at, not written_at.
	if doc["stale"] != true || doc["staleReason"] != "cacheStale" {
		t.Fatalf("stale=%v reason=%v", doc["stale"], doc["staleReason"])
	}
	// The fallback path is public, so it authenticates itself.
	if res := resource(t, p, "/summary", nil); res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d; the fallback path must authenticate", res.StatusCode)
	}
	if res := resource(t, p, "/summary", http.Header{"Authorization": {"Bearer test-token"}}); res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d; the configured token must work", res.StatusCode)
	}
}

// If the snapshot goes away, the last good document keeps being served, marked
// stale with a reason. An empty response is indistinguishable from a broken
// install, which is the worse failure.
func TestSnapshotLossServesStaleRatherThanEmpty(t *testing.T) {
	p, _, cachePath := newFixturePlugin(t)
	waitForDocument(t, p, builtDocument)

	if err := os.Remove(cachePath); err != nil {
		t.Fatal(err)
	}
	p.Rebuild()

	res := summary(t, p)
	var doc map[string]any
	if err := json.Unmarshal(res.Body, &doc); err != nil {
		t.Fatal(err)
	}
	if doc["stale"] != true || doc["staleReason"] != "cacheMissing" {
		t.Fatalf("stale=%v reason=%v", doc["stale"], doc["staleReason"])
	}
	credentials, _ := doc["credentials"].([]any)
	if len(credentials) != 7 {
		t.Fatalf("credentials = %d; the last good document must keep being served", len(credentials))
	}

	// A quota-cache schema bump blinds this plugin too, and must say so rather
	// than report a generic read failure.
	if err := os.WriteFile(cachePath, []byte(`{"schema":2,"entries":{},"provider_cooldown":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	p.Rebuild()
	res = summary(t, p)
	if err := json.Unmarshal(res.Body, &doc); err != nil {
		t.Fatal(err)
	}
	if doc["staleReason"] != "snapshotSchemaUnsupported" {
		t.Fatalf("reason = %v", doc["staleReason"])
	}

	health := managementGet(t, p, "/v0/management/plugins/quota-glance/health")
	if !strings.Contains(string(health.Body), "snapshotSchemaUnsupported") {
		t.Fatalf("health does not surface the schema problem: %s", health.Body)
	}
}

// Refusing plainly beats serving an empty document that looks like a working
// install with no quota anywhere.
func TestUnreadableCachePathRefusesToStart(t *testing.T) {
	dir := t.TempDir()
	host := &fakeHost{}
	p := New(host)
	t.Cleanup(p.Shutdown)
	_, err := configure(t, p, "cache-path: "+filepath.Join(dir, "absent.json")+"\ndata-dir: "+dir+"\n")
	if err == nil {
		t.Fatal("an unreadable cache-path was accepted")
	}
	if !strings.Contains(err.Error(), "unreadable") {
		t.Fatalf("err = %v; it should name the problem plainly", err)
	}
}

func TestConfigurationIsValidated(t *testing.T) {
	dir := t.TempDir()
	cachePath := filepath.Join(dir, "snapshot.json")
	if err := os.WriteFile(cachePath, fixtureSnapshot(t), 0o600); err != nil {
		t.Fatal(err)
	}
	base := "cache-path: " + cachePath + "\ndata-dir: " + filepath.Join(dir, "data") + "\n"
	for _, tc := range []struct{ name, yaml string }{
		{"unknown field", base + "refresh-interval: 5m\n"},
		{"stale-after too small", base + "stale-after: 10s\n"},
		{"stale-after too large", base + "stale-after: 48h\n"},
		{"stale-after unparseable", base + "stale-after: soon\n"},
		{"empty cache path", "cache-path: \"\"\ndata-dir: " + dir + "\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := New(&fakeHost{})
			t.Cleanup(p.Shutdown)
			if _, err := configure(t, p, tc.yaml); err == nil {
				t.Fatal("invalid configuration accepted")
			}
		})
	}
}

// The schema answered is the one CPA offers, at most 6, at which CPA stops
// HTML-escaping management JSON; below 4 is refused, as before. A configure
// that turns the plugin off answers the same way.
func TestTheSchemaAnsweredIsTheOneOfferedAtMostSix(t *testing.T) {
	p, _, cachePath := newFixturePlugin(t)
	for _, cfg := range []string{fixtureConfig(cachePath), "enabled: false\n"} {
		for offered, answered := range map[uint32]uint32{4: 4, 5: 5, 6: 6, 9: 6} {
			registration, err := lifecycle(t, p, protocol.MethodPluginReconfigure, cfg, offered)
			if err != nil || registration.SchemaVersion != answered {
				t.Fatalf("%q offered %d: answered %d, %v; want %d", cfg, offered, registration.SchemaVersion, err, answered)
			}
		}
		if _, err := lifecycle(t, p, protocol.MethodPluginReconfigure, cfg, 3); err == nil {
			t.Fatalf("%q: schema 3 accepted", cfg)
		}
	}
}

// Below schema 6 CPA HTML-escapes every string of a management JSON answer,
// so an apostrophe in an address reaches the console's page as &#39;. The page
// may decode only when told, or a label that really holds &amp; would change,
// so each answer the management tree reads out says whether CPA escapes it:
// the summary as stringsEscaped, health and windows as strings_escaped, like
// Quota Cache's status. The resource tree is never escaped.
func TestManagementAnswersSayWhetherCPAEscapesThem(t *testing.T) {
	p, _, cachePath := newFixturePlugin(t)
	decode := func(res protocol.ManagementResponse) map[string]any {
		t.Helper()
		var body map[string]any
		if res.StatusCode != http.StatusOK || json.Unmarshal(res.Body, &body) != nil {
			t.Fatalf("status %d, body %.200s", res.StatusCode, res.Body)
		}
		return body
	}
	for schema, escaped := range map[uint32]bool{4: true, 5: true, 6: false, 9: false} {
		if _, err := lifecycle(t, p, protocol.MethodPluginReconfigure, fixtureConfig(cachePath), schema); err != nil {
			t.Fatal(err)
		}
		if got := decode(summary(t, p))["stringsEscaped"]; got != escaped {
			t.Errorf("schema %d: console summary says stringsEscaped %v", schema, got)
		}
		if got := decode(resource(t, p, "/summary", http.Header{"Authorization": {"Bearer test-token"}}))["stringsEscaped"]; got != false {
			t.Errorf("schema %d: resource summary says stringsEscaped %v", schema, got)
		}
		for _, route := range []string{"/health", "/windows"} {
			if got := decode(managementGet(t, p, "/v0/management/plugins/quota-glance"+route))["strings_escaped"]; got != escaped {
				t.Errorf("schema %d: %s says strings_escaped %v", schema, route, got)
			}
		}
	}
}

func toString(value any) string {
	if s, ok := value.(string); ok {
		return s
	}
	raw, _ := json.Marshal(value)
	return string(raw)
}

// Menu on a management route would make CPA publish it as a public resource.
func TestManagementRoutesCarryNoMenu(t *testing.T) {
	p := New(&fakeHost{})
	t.Cleanup(p.Shutdown)
	result, err := p.Handle(protocol.MethodManagementRegister, nil)
	if err != nil {
		t.Fatal(err)
	}
	registration := result.(protocol.ManagementRegistration)
	// Five authenticated routes, and five public ones: the page, which carries
	// no data, then the document's fallback path, the redeem action and the
	// spend action that carries the same press as a GET, which carry this
	// plugin's own token check because CPA carries none, and the retired
	// settings save, which answers 410 settings_moved to anyone.
	if len(registration.Routes) != 5 || len(registration.Resources) != 5 {
		t.Fatalf("registration = %+v", registration)
	}
	for i, path := range []string{"/app", "/summary", "/redeem", "/spend", "/save-settings"} {
		if registration.Resources[i].Path != path {
			t.Fatalf("public resources = %+v", registration.Resources)
		}
	}
	// Consume every expected route once, including the retired settings POST.
	expected := map[string]string{
		"/plugins/quota-glance/summary":  "GET",
		"/plugins/quota-glance/windows":  "GET",
		"/plugins/quota-glance/health":   "GET",
		"/plugins/quota-glance/redeem":   "POST",
		"/plugins/quota-glance/settings": "POST",
	}
	for _, route := range registration.Routes {
		if route.Menu != "" {
			t.Fatalf("management route %s carries Menu %q, which CPA turns into a public resource", route.Path, route.Menu)
		}
		want, ok := expected[route.Path]
		if !ok {
			t.Fatalf("duplicate or unexpected route %s", route.Path)
		}
		delete(expected, route.Path)
		if route.Method != want {
			t.Fatalf("route %s is %s, want %s", route.Path, route.Method, want)
		}
		if route.Path == "/plugins/"+ID+"/settings" && route.Description != retiredSettingsDescription {
			t.Fatalf("route %s is described %q", route.Path, route.Description)
		}
	}
	if len(expected) != 0 {
		t.Fatalf("unregistered routes: %v", expected)
	}
	if registration.Resources[4].Description != retiredSettingsDescription {
		t.Fatalf("resource /save-settings is described %q", registration.Resources[4].Description)
	}
	// Every registered resource path has at least one segment after the plugin
	// id; a bare "/" is rejected by CPA.
	for _, resource := range registration.Resources {
		if len(resource.Path) < 2 || !strings.HasPrefix(resource.Path, "/") {
			t.Fatalf("resource path %q needs a segment after the plugin id", resource.Path)
		}
	}
}

// CPA's plugin list HTML-escapes the metadata, every config field and every
// menu entry, which is a resource route carrying a Menu, and the console draws
// them as plain text, so an apostrophe in a field description shows as &#39;
// in the plugin's Edit config form. None of that text may hold a character
// html.EscapeString changes. Descriptions of routes without a menu are not
// listed.
func TestRegisteredTextSurvivesPluginListEscaping(t *testing.T) {
	p := New(&fakeHost{})
	t.Cleanup(p.Shutdown)
	result, err := p.Handle(protocol.MethodManagementRegister, nil)
	if err != nil {
		t.Fatal(err)
	}
	meta := registration(rawManagementSchema).Metadata
	text := map[string]string{
		"metadata Name":             meta.Name,
		"metadata Version":          meta.Version,
		"metadata Author":           meta.Author,
		"metadata GitHubRepository": meta.GitHubRepository,
		"metadata Logo":             meta.Logo,
	}
	if len(meta.ConfigFields) == 0 {
		t.Fatal("registration lists no config fields")
	}
	for _, field := range meta.ConfigFields {
		text["config field "+field.Name+" Name"] = field.Name
		text["config field "+field.Name+" Type"] = field.Type
		text["config field "+field.Name+" Description"] = field.Description
		for i, value := range field.EnumValues {
			text[fmt.Sprintf("config field %s EnumValues[%d]", field.Name, i)] = value
		}
	}
	menus := 0
	for _, resource := range result.(protocol.ManagementRegistration).Resources {
		if resource.Menu == "" {
			continue
		}
		menus++
		text["menu "+resource.Path+" Path"] = resource.Path
		text["menu "+resource.Path+" Menu"] = resource.Menu
		text["menu "+resource.Path+" Description"] = resource.Description
	}
	if menus == 0 {
		t.Fatal("registration lists no menu entry")
	}
	for where, value := range text {
		if escaped := html.EscapeString(value); escaped != value {
			t.Errorf("%s reaches the console as %q", where, escaped)
		}
	}
}

func currentWatcher(p *Plugin) *watch.Watcher {
	p.configMu.RLock()
	defer p.configMu.RUnlock()
	return p.watcher
}

func TestRejectedReconfigureKeepsTheWorkingRegistration(t *testing.T) {
	for _, fail := range []string{"store", "watcher"} {
		t.Run(fail, func(t *testing.T) {
			p, host, path := newFixturePlugin(t)
			waitForDocument(t, p, builtDocument)
			original := currentWatcher(p)
			if original == nil || !original.State().Watching {
				t.Fatal("fixture did not attach a watcher")
			}
			dir := t.TempDir()
			nextPath := filepath.Join(dir, "snapshot.json")
			if err := os.WriteFile(nextPath, fixtureSnapshot(t), 0600); err != nil {
				t.Fatal(err)
			}
			data := filepath.Join(dir, "data")
			if fail == "store" {
				if err := os.WriteFile(data, []byte("not a directory"), 0600); err != nil {
					t.Fatal(err)
				}
			} else {
				p.startWatcher = func(watch.Options) (*watch.Watcher, error) {
					return nil, errors.New("watcher unavailable")
				}
			}
			cfg := "cache-path: " + nextPath + "\ndata-dir: " + data + "\nweb-token: replacement\nallow-redeem: false\n"
			if _, err := lifecycle(t, p, protocol.MethodPluginReconfigure, cfg, 6); err == nil {
				t.Fatal("accepted broken replacement")
			}
			if currentWatcher(p) != original {
				t.Error("original watcher detached")
			}
			if res := resource(t, p, "/summary", http.Header{"Authorization": {"Bearer test-token"}}); res.StatusCode != 200 {
				t.Errorf("original token returned %d", res.StatusCode)
			}
			if status, _ := pressReset(t, p, "nobody"); status != 409 {
				t.Errorf("redeem route returned %d for an unoffered credential, want 409", status)
			}
			if len(host.providerRequests()) != 0 {
				t.Fatal("unoffered credential reached a provider")
			}
			// Only the original watcher can publish this new count.
			snapshot, err := qc.Load(path)
			if err != nil {
				t.Fatal(err)
			}
			snapshot.Entries[qc.Key("codex", "codex-noor@example.com.json")].Quota.ResetCredits.AvailableCount = 4
			fresh, err := json.Marshal(snapshot)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path+".next", fresh, 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(path+".next", path); err != nil {
				t.Fatal(err)
			}
			waitForDocument(t, p, func(doc map[string]any) bool {
				return doc["stringsEscaped"] == true && credentialOf(t, doc, "codex-noor@example.com.json")["resetCredits"].(map[string]any)["availableCount"] == float64(4)
			})
		})
	}
}

func TestStaleRosterRespectsCurrentRedemptionSetting(t *testing.T) {
	p, host, path := newFixturePlugin(t)
	check := func(doc map[string]any, enabled bool) {
		t.Helper()
		codex := credentialOf(t, doc, "codex-noor@example.com.json")["resetCredits"].(map[string]any)
		claude := credentialOf(t, doc, "claude-sierra@example.com.json")["resetCredits"].(map[string]any)
		kinds := claude["kinds"].([]any)
		if codex["availableCount"] != float64(2) || codex["redeemable"] != enabled || claude["availableCount"] != float64(3) || claude["redeemable"] != false || len(kinds) != 2 {
			t.Fatalf("unexpected reset offers: codex=%v, claude=%v", codex, claude)
		}
		for _, kind := range kinds {
			if kind.(map[string]any)["redeemable"] != enabled {
				t.Fatalf("kind %+v: want redeemable=%t", kind, enabled)
			}
		}
	}
	check(waitForDocument(t, p, builtDocument), true)
	host.mu.Lock()
	host.err = errors.New("roster unavailable")
	host.mu.Unlock()
	for _, enabled := range []bool{false, true} {
		if _, err := reconfigure(t, p, fixtureConfig(path)+fmt.Sprintf("allow-redeem: %t\n", enabled)); err != nil {
			t.Fatal(err)
		}
		p.Rebuild()
		doc := decode(t, summary(t, p))
		if doc["staleReason"] != "rosterUnavailable" {
			t.Fatal("expected stale roster")
		}
		check(doc, enabled)
		if !enabled {
			if status, _ := pressReset(t, p, "codex-noor@example.com.json"); status != 404 {
				t.Fatalf("redeem status=%d, want 404", status)
			}
		}
	}
	if len(host.providerRequests()) != 0 {
		t.Fatal("disabled reset reached the provider")
	}
}

func TestDisablingStopsTheWatcherWithoutError(t *testing.T) {
	p, _, cachePath := newFixturePlugin(t)
	waitForDocument(t, p, builtDocument)
	if currentWatcher(p) == nil {
		t.Fatal("no watcher before disable")
	}
	cfg := "enabled: false\ncache-path: " + cachePath + "\ndata-dir: " + filepath.Join(t.TempDir(), "data") + "\n"
	if _, err := reconfigure(t, p, cfg); err != nil {
		t.Fatal(err)
	}
	if currentWatcher(p) != nil {
		t.Error("watcher still attached after disable")
	}
	if res := summary(t, p); res.StatusCode != http.StatusServiceUnavailable || decode(t, res)["error"] != "disabled" {
		t.Fatalf("status=%d, want disabled summary", res.StatusCode)
	}
	if _, err := p.Handle(protocol.MethodPluginQuiesce, nil); err != nil {
		t.Fatal(err)
	}
}

// A transient host.auth.list failure must not blank the dashboard, and must not
// be latched as the last good document. Latching an empty document destroys the
// fallback that every later failure depends on.
func TestRosterFailureKeepsServingTheLastGoodDocument(t *testing.T) {
	p, host, cachePath := newFixturePlugin(t)
	waitForDocument(t, p, builtDocument)

	host.mu.Lock()
	host.err = errors.New("host unavailable")
	host.mu.Unlock()
	p.Rebuild()

	doc := decode(t, summary(t, p))
	credentials, _ := doc["credentials"].([]any)
	if len(credentials) != 7 {
		t.Fatalf("credentials = %d; a roster failure blanked the dashboard", len(credentials))
	}
	if doc["stale"] != true || doc["staleReason"] != "rosterUnavailable" {
		t.Fatalf("stale=%v reason=%v", doc["stale"], doc["staleReason"])
	}

	// And the fallback still works afterwards: the empty result must not have
	// overwritten the last good document.
	if err := os.Remove(cachePath); err != nil {
		t.Fatal(err)
	}
	host.mu.Lock()
	host.err = nil
	host.mu.Unlock()
	p.Rebuild()
	doc = decode(t, summary(t, p))
	credentials, _ = doc["credentials"].([]any)
	if len(credentials) != 7 || doc["staleReason"] != "cacheMissing" {
		t.Fatalf("the last good document was lost: %d credentials, reason %v", len(credentials), doc["staleReason"])
	}
}

// A rebuild runs on the watcher's goroutine, which nothing above recovers, and
// in a native plugin a panic that escapes it aborts CPA. One that panics
// publishes nothing: the last document keeps being served, health says why
// until a rebuild works, and the CPA log says so once per configure, without
// the panic value.
func TestARebuildThatPanicsKeepsServingTheLastDocument(t *testing.T) {
	p, host, _ := newFixturePlugin(t)
	waitForDocument(t, p, builtDocument)
	served := summary(t, p).Headers.Get("ETag")

	host.panicWith("roster for /private/path")
	p.Rebuild()
	p.Rebuild()

	if res := summary(t, p); res.StatusCode != http.StatusOK || res.Headers.Get("ETag") != served {
		t.Fatalf("summary %d %s; want the last document, %s, still served", res.StatusCode, res.Headers.Get("ETag"), served)
	}
	lastError := func() any {
		var health map[string]any
		if err := json.Unmarshal(managementGet(t, p, "/v0/management/plugins/quota-glance/health").Body, &health); err != nil {
			t.Fatal(err)
		}
		return health["last_error"]
	}
	if got := lastError(); got != errRebuildFailed {
		t.Fatalf("health last_error = %v, want %q", got, errRebuildFailed)
	}
	warned := 0
	for _, line := range host.logged() {
		if strings.Contains(line.message, "/private/path") || strings.Contains(fmt.Sprint(line.fields), "/private/path") {
			t.Fatalf("logged the panic value: %+v", line)
		}
		if line.message == logRebuildFailed && line.level == "warn" {
			warned++
		}
	}
	if warned != 1 {
		t.Fatalf("warned %d times, want once", warned)
	}

	host.panicWith("")
	p.Rebuild()
	if got := lastError(); got == errRebuildFailed {
		t.Fatal("a rebuild that worked left the failure in health")
	}
}

// The operator has no other way to learn a generated token, so it is logged
// once at generation. A configured token is never logged at all.
func TestGeneratedTokenIsLoggedOnceAndConfiguredTokensNever(t *testing.T) {
	dir := t.TempDir()
	cachePath := filepath.Join(dir, "snapshot.json")
	if err := os.WriteFile(cachePath, fixtureSnapshot(t), 0o600); err != nil {
		t.Fatal(err)
	}
	base := "cache-path: " + cachePath + "\ndata-dir: " + filepath.Join(dir, "data") + "\n"

	host := &fakeHost{}
	p := New(host)
	t.Cleanup(p.Shutdown)
	if _, err := configure(t, p, base+"web-token: \"\"\n"); err != nil {
		t.Fatal(err)
	}
	generated := 0
	var token string
	for _, line := range host.logged() {
		if value, ok := line.fields["web_token"].(string); ok {
			generated++
			token = value
		}
	}
	if generated != 1 || token == "" {
		t.Fatalf("generated token logged %d times", generated)
	}
	// The generated token actually works.
	if res := resource(t, p, "/summary", http.Header{"Authorization": {"Bearer " + token}}); res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", res.StatusCode)
	}

	configured := &fakeHost{}
	q := New(configured)
	t.Cleanup(q.Shutdown)
	if _, err := configure(t, q, base+"web-token: configured-secret-value\n"); err != nil {
		t.Fatal(err)
	}
	for _, line := range configured.logged() {
		rendered := line.message
		for _, value := range line.fields {
			rendered += " " + strings.TrimSpace(strings.Join(strings.Fields(toString(value)), " "))
		}
		if strings.Contains(rendered, "configured-secret-value") {
			t.Fatalf("a configured token reached the log: %s", rendered)
		}
	}
}

// A generated token is persisted, so a restart does not silently invalidate a
// bookmarked dashboard URL.
func TestGeneratedTokenSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	cachePath := filepath.Join(dir, "snapshot.json")
	if err := os.WriteFile(cachePath, fixtureSnapshot(t), 0o600); err != nil {
		t.Fatal(err)
	}
	dataDir := filepath.Join(dir, "data")
	cfg := "cache-path: " + cachePath + "\ndata-dir: " + dataDir + "\nweb-token: \"\"\n"

	tokenOf := func(host *fakeHost) string {
		t.Helper()
		for _, line := range host.logged() {
			if value, ok := line.fields["web_token"].(string); ok {
				return value
			}
		}
		return ""
	}

	first := &fakeHost{}
	p := New(first)
	if _, err := configure(t, p, cfg); err != nil {
		t.Fatal(err)
	}
	token := tokenOf(first)
	if token == "" {
		t.Fatal("no token was generated")
	}
	p.Shutdown()

	// A fresh process against the same data directory reuses it, and does not
	// log it a second time.
	second := &fakeHost{}
	q := New(second)
	t.Cleanup(q.Shutdown)
	if _, err := configure(t, q, cfg); err != nil {
		t.Fatal(err)
	}
	if again := tokenOf(second); again != "" {
		t.Fatalf("a persisted token was regenerated and logged again")
	}
	if res := resource(t, q, "/summary", http.Header{"Authorization": {"Bearer " + token}}); res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d; the token from the first start must still work", res.StatusCode)
	}

	// Reconfiguring within a process must not mint a new one either.
	if _, err := reconfigure(t, q, cfg); err != nil {
		t.Fatal(err)
	}
	if tokenOf(second) != "" {
		t.Fatal("reconfigure regenerated the token")
	}
	info, err := os.Stat(filepath.Join(dataDir, tokenFile))
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("token file mode = %v; want 0600", perm)
	}
}

// builtDocument is the first document with the fixture roster in it. The API
// serves a valid empty one from construction, so a test that waits for "a
// document" is served that instead and asserts against nothing.
func builtDocument(doc map[string]any) bool {
	credentials, ok := doc["credentials"].([]any)
	return ok && len(credentials) == 7
}

// samplesOn counts the trend history on disk.
func samplesOn(t *testing.T, dataDir string) int {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dataDir, "history.json"))
	if err != nil {
		t.Fatalf("history unreadable: %v", err)
	}
	var doc struct {
		Samples []json.RawMessage `json:"samples"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	return len(doc.Samples)
}

// Rebuilds now run on a timer as well as on a write, because request activity
// moves while the snapshot sits still. History must not follow: a sample is an
// observation, and quota-cache makes one every fifteen minutes however often
// this plugin redraws. Recording every rebuild would store the same reading
// sixty times an hour, inflate the ring fifteenfold, and feed the trend an hour
// of history that contains one actual poll.
func TestHistoryRecordsSnapshotsNotRebuilds(t *testing.T) {
	p, _, cachePath := newFixturePlugin(t)
	dataDir := filepath.Join(filepath.Dir(cachePath), "data")

	// The API serves an empty document until the first build lands, so wait for
	// the built one rather than for any document at all.
	waitForDocument(t, p, builtDocument)
	first := samplesOn(t, dataDir)
	if first == 0 {
		t.Fatal("the startup read recorded no history at all")
	}

	// What the heartbeat does: rebuild, with the same snapshot underneath.
	for range 5 {
		p.Rebuild()
	}
	if got := samplesOn(t, dataDir); got != first {
		t.Fatalf("history grew from %d to %d samples across five rebuilds of one snapshot", first, got)
	}

	// A new write of the same readings adds exactly one round, even if a
	// reconfigure opens the same history while a rebuild is appending it.
	snapshot, err := qc.Load(cachePath)
	if err != nil {
		t.Fatal(err)
	}
	snapshot.WrittenAt = snapshot.WrittenAt.Add(15 * time.Minute)
	fresh, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cachePath, fresh, 0o600); err != nil {
		t.Fatal(err)
	}
	var builds sync.WaitGroup
	for range 4 {
		builds.Go(p.Rebuild)
	}
	_, err = reconfigure(t, p, fixtureConfig(cachePath))
	builds.Wait()
	if err != nil {
		t.Fatal(err)
	}
	p.configMu.RLock()
	current := p.store
	p.configMu.RUnlock()
	if disk, memory := samplesOn(t, dataDir), len(current.Samples()); disk != 2*first || memory != disk {
		t.Fatalf("after two writes, history has %d samples on disk and %d in memory, want %d each", disk, memory, 2*first)
	}
}

func TestHistoryFailureIsReportedOnlyOnTheAffectedBuild(t *testing.T) {
	p, _, cachePath := newFixturePlugin(t)
	waitForDocument(t, p, builtDocument)
	read := func() map[string]any {
		return decode(t, managementGet(t, p, "/v0/management/plugins/quota-glance/health"))
	}
	first := read()
	w := first["watcher"].(map[string]any)
	if w["watching"] != true || w["directory"] != filepath.Dir(cachePath) || w["reloads"] != float64(1) ||
		w["backstops"] != float64(0) || w["heartbeats"] != float64(0) || w["last_event"] == nil || w["last_error"] != nil {
		t.Fatalf("startup watcher=%v", w)
	}
	// Take sole control of rebuild timing during the forced write error.
	if _, err := p.Handle(protocol.MethodPluginQuiesce, nil); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(filepath.Dir(cachePath), "data", "history.json")
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(file, 0700); err != nil {
		t.Fatal(err)
	}
	snapshot, err := qc.Load(cachePath)
	if err != nil {
		t.Fatal(err)
	}
	snapshot.WrittenAt = snapshot.WrittenAt.Add(time.Minute)
	fresh, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cachePath, fresh, 0600); err != nil {
		t.Fatal(err)
	}
	p.Rebuild()
	failed := read()
	if failed["last_error"] != "history cannot be committed" || failed["built_at"] == first["built_at"] || failed["snapshot_written_at"] == first["snapshot_written_at"] {
		t.Fatalf("failed build health=%v", failed)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	p.Rebuild()
	if next := read(); next["last_error"] != nil || next["snapshot_written_at"] != failed["snapshot_written_at"] {
		t.Fatalf("next build health=%v", next)
	}
}

// The strip is only as live as the document, and the document is only as live
// as the roster read that built it. A rebuild with an unchanged snapshot must
// still pick up new traffic.
func TestARebuildPicksUpNewActivityWithoutANewSnapshot(t *testing.T) {
	p, host, _ := newFixturePlugin(t)
	waitForDocument(t, p, builtDocument)

	host.mu.Lock()
	for i := range host.files {
		if host.files[i].AuthIndex == "claude-agency@example.com.json" {
			host.files[i].RecentRequests = []protocol.HostRecentRequestEntry{
				{Time: "03:50-04:00", Success: 2},
				{Time: "04:00-04:10", Success: 9},
			}
		}
	}
	host.mu.Unlock()

	p.Rebuild()
	doc := waitForDocument(t, p, func(doc map[string]any) bool {
		for _, raw := range doc["credentials"].([]any) {
			credential := raw.(map[string]any)
			if credential["id"] != "claude-agency@example.com.json" {
				continue
			}
			return credential["activity"] != nil
		}
		return false
	})

	activity := credentialOf(t, doc, "claude-agency@example.com.json")["activity"].(map[string]any)
	if activity["success"] != float64(11) || activity["live"] != true {
		t.Fatalf("activity did not follow the roster: %+v", activity)
	}
}

// One redeemer lives for the life of the plugin. Its journal holds the claims
// whose outcome is unknown, and a fresh one per reconfigure would forget them:
// the press after saving an unrelated setting would make a new claim where it
// should have repeated the unresolved one.
func TestTheRedeemerOutlivesAReconfigure(t *testing.T) {
	p, host, cachePath := newFixturePlugin(t)
	dataDir := filepath.Join(filepath.Dir(cachePath), "data")
	base := "cache-path: " + cachePath + "\ndata-dir: " + dataDir + "\nweb-token: test-token\n"
	p.mu.Lock()
	first := p.redeemer
	p.mu.Unlock()
	if first == nil {
		t.Fatal("redemption is on by default but no redeemer was built")
	}
	if _, err := reconfigure(t, p, base+"stale-after: 30m\n"); err != nil {
		t.Fatal(err)
	}
	// Switched off, the route is gone; switched back on, it is the same
	// redeemer, journal and all.
	if _, err := reconfigure(t, p, base+"allow-redeem: false\n"); err != nil {
		t.Fatal(err)
	}
	if status, _ := pressReset(t, p, "nobody"); status != http.StatusNotFound {
		t.Fatalf("redeem with allow-redeem false = %d, want 404", status)
	}
	if _, err := reconfigure(t, p, base+"allow-redeem: true\n"); err != nil {
		t.Fatal(err)
	}
	if status, _ := pressReset(t, p, "nobody"); status != http.StatusConflict {
		t.Fatalf("redeem for a credential the document does not offer = %d, want 409", status)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.redeemer != first {
		t.Fatal("a reconfigure replaced the redeemer and dropped its journal")
	}
	// Serving, three reconfigures and two refused presses reached neither a
	// provider nor CPA's routing state.
	if requests, clears := host.providerRequests(), host.cooldownClears(); len(requests) != 0 || len(clears) != 0 {
		t.Fatalf("provider requests %v and cooldown clears %v, want none", requests, clears)
	}
}

// A plugin that never had redemption switched on never builds the capability.
func TestARedeemerIsNeverBuiltWhileRedemptionIsOff(t *testing.T) {
	dir := t.TempDir()
	cachePath := filepath.Join(dir, "snapshot.json")
	if err := os.WriteFile(cachePath, fixtureSnapshot(t), 0o600); err != nil {
		t.Fatal(err)
	}
	p := New(&fakeHost{})
	t.Cleanup(p.Shutdown)
	cfg := "cache-path: " + cachePath + "\ndata-dir: " + filepath.Join(dir, "data") + "\nweb-token: test-token\nallow-redeem: false\n"
	if _, err := configure(t, p, cfg); err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.redeemer != nil {
		t.Fatal("a redeemer was built with redemption switched off")
	}
}

// The redeem path's adapter passes CPA's cooldown callback through for the
// credential it names, and a plugin with no host clears nothing.
func TestTheRedeemAdapterForwardsOnlyTheNamedCooldown(t *testing.T) {
	host := &fakeHost{}
	response, err := hostRedeem{host}.ResetCooldown(context.Background(), "claude-a")
	if err != nil || response.AuthIndex != "claude-a" {
		t.Fatalf("ResetCooldown = %+v, %v", response, err)
	}
	if got := host.cooldownClears(); len(got) != 1 || got[0] != "claude-a" {
		t.Fatalf("cleared %v, want claude-a alone", got)
	}
	if _, err := (hostRedeem{}).ResetCooldown(context.Background(), "claude-a"); err == nil {
		t.Fatal("an adapter with no host reported a clear")
	}
}
