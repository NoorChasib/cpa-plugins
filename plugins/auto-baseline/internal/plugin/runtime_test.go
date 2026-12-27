package plugin

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/auto-baseline/internal/clock"
	"github.com/NoorChasib/cpa-plugins/plugins/auto-baseline/internal/config"
	"github.com/NoorChasib/cpa-plugins/plugins/auto-baseline/internal/configfile"
	"github.com/NoorChasib/cpa-plugins/plugins/auto-baseline/internal/engine"
	"github.com/NoorChasib/cpa-plugins/plugins/auto-baseline/internal/fingerprint"
	"github.com/NoorChasib/cpa-plugins/plugins/auto-baseline/internal/hostapi"
	"github.com/NoorChasib/cpa-plugins/plugins/auto-baseline/internal/learner"
	"github.com/NoorChasib/cpa-plugins/plugins/auto-baseline/internal/statefile"
)

var t0 = time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC)

type fakeHost struct {
	t    *testing.T
	mu   sync.Mutex
	logs []string
}

func (h *fakeHost) Call(method string, request []byte) ([]byte, error) {
	if method == hostapi.MethodHostLog {
		var req hostapi.LogRequest
		if err := json.Unmarshal(request, &req); err != nil {
			h.t.Errorf("host.log request is not JSON: %v: %s", err, request)
		}
		h.mu.Lock()
		h.logs = append(h.logs, req.Level+": "+req.Message)
		h.mu.Unlock()
	}
	return []byte(`{"ok":true}`), nil
}

func (h *fakeHost) logged(sub string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, l := range h.logs {
		if strings.Contains(l, sub) {
			return true
		}
	}
	return false
}

func mustMarshal(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal %T: %v", v, err)
	}
	return raw
}

func mustUnmarshal(t *testing.T, raw []byte, out any) {
	t.Helper()
	if err := json.Unmarshal(raw, out); err != nil {
		t.Fatalf("unmarshal into %T: %v: %s", out, err, raw)
	}
}

type fixture struct {
	t      *testing.T
	host   *fakeHost
	rt     *Runtime
	config string
	state  string
}

// baseConfig enables the plugin on disk (the worker refuses to write when
// plugins.enabled / plugins.configs.auto-baseline.enabled is not true).
const baseConfig = "port: 8317\napi-keys: [\"k\"]\nplugins:\n  enabled: true\n  configs:\n    auto-baseline:\n      enabled: true\n"

func newFixture(t *testing.T) *fixture {
	t.Helper()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfgPath, []byte(baseConfig), 0o644); err != nil {
		t.Fatal(err)
	}
	host := &fakeHost{t: t}
	rt := NewRuntime(host, WithClock(clock.NewFake(t0)), WithRunAsync(func(f func()) { f() }))
	return &fixture{t: t, host: host, rt: rt, config: cfgPath, state: filepath.Join(dir, "state")}
}

func (f *fixture) pluginYAML(extra string) string {
	return "enabled: true\npriority: 10\nconfig-path: " + f.config + "\nstate-dir: " + f.state + "\npromotion-cooldown: 0s\n" + extra
}

func (f *fixture) lifecycle(method, yaml string, schema uint32) hostapi.Envelope {
	raw := mustMarshal(f.t, map[string]any{
		"config_yaml":    base64.StdEncoding.EncodeToString([]byte(yaml)),
		"schema_version": schema,
	})
	return decode(f.t, f.rt.Dispatch(method, raw))
}

func (f *fixture) register(extra string) hostapi.Envelope {
	return f.lifecycle(hostapi.MethodPluginRegister, f.pluginYAML(extra), hostapi.SchemaVersion)
}

func (f *fixture) intercept(headers map[string][]string) hostapi.Envelope {
	raw := mustMarshal(f.t, hostapi.RequestInterceptRequest{
		RequestID:      "req-1",
		SourceFormat:   "claude",
		Model:          "claude-opus-4-1",
		Headers:        headers,
		Body:           json.RawMessage(`"` + base64.StdEncoding.EncodeToString([]byte(`{"model":"x"}`)) + `"`),
		Metadata:       json.RawMessage(`{"k":"v"}`),
		HostCallbackID: "cb-1",
	})
	return decode(f.t, f.rt.Dispatch(hostapi.MethodRequestInterceptBefore, raw))
}

func (f *fixture) manage(method, path string, headers map[string][]string, body []byte) hostapi.ManagementResponse {
	f.t.Helper()
	return f.manageRequest(hostapi.ManagementRequest{Method: method, Path: path, Headers: headers, Body: body})
}

func (f *fixture) manageRequest(req hostapi.ManagementRequest) hostapi.ManagementResponse {
	f.t.Helper()
	if strings.HasPrefix(req.Path, mgmtPrefix+"/") {
		headers := map[string][]string{"Authorization": {"Bearer fixture"}}
		maps.Copy(headers, req.Headers)
		req.Headers = headers
	}
	raw := mustMarshal(f.t, req)
	env := decode(f.t, f.rt.Dispatch(hostapi.MethodManagementHandle, raw))
	if !env.OK {
		f.t.Fatalf("management envelope error: %+v", env.Error)
	}
	var resp hostapi.ManagementResponse
	mustUnmarshal(f.t, env.Result, &resp)
	return resp
}

func (f *fixture) readConfig() string {
	f.t.Helper()
	raw, err := os.ReadFile(f.config)
	if err != nil {
		f.t.Fatal(err)
	}
	return string(raw)
}

func (f *fixture) statusJSON() engine.Snapshot {
	f.t.Helper()
	resp := f.manage("GET", mgmtPrefix+managementStatusPath, nil, nil)
	if resp.StatusCode != 200 {
		f.t.Fatalf("status = %d %s", resp.StatusCode, resp.Body)
	}
	var snap engine.Snapshot
	mustUnmarshal(f.t, resp.Body, &snap)
	return snap
}

func (f *fixture) claudePending() int {
	f.t.Helper()
	for _, p := range f.statusJSON().Baselines {
		if p.Provider == "claude" {
			return len(p.Pending)
		}
	}
	f.t.Fatal("claude provider missing from status")
	return 0
}

func decode(t *testing.T, raw []byte) hostapi.Envelope {
	t.Helper()
	var env hostapi.Envelope
	mustUnmarshal(t, raw, &env)
	return env
}

func claudeHeaders(session string) map[string][]string {
	return map[string][]string{
		"User-Agent":                  {"claude-cli/2.1.318 (external, sdk-ts, agent-sdk/0.3.170)"},
		"X-App":                       {"cli"},
		"Anthropic-Version":           {"2023-06-01"},
		"Anthropic-Beta":              {"claude-code-20250219,oauth-2025-04-20"},
		"X-Stainless-Lang":            {"js"},
		"X-Stainless-Runtime":         {"node"},
		"X-Stainless-Package-Version": {"0.112.1"},
		"X-Stainless-Runtime-Version": {"v26.3.0"},
		"X-Stainless-Os":              {"Linux"},
		"X-Stainless-Arch":            {"x64"},
		"X-Claude-Code-Session-Id":    {session},
		"Authorization":               {"Bearer smoke-key"},
	}
}

func csrfHeaders(extra map[string][]string) map[string][]string {
	out := map[string][]string{actionRequestHeader: {actionRequestHeaderValue}}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

const mgmtPrefix = "/v0/management"

// registration is the typed view of the plugin.register result.
type registration struct {
	SchemaVersion uint32 `json:"schema_version"`
	Metadata      struct {
		Name         string `json:"Name"`
		Version      string `json:"Version"`
		Author       string `json:"Author"`
		ConfigFields []struct {
			Name string `json:"Name"`
			Type string `json:"Type"`
		} `json:"ConfigFields"`
	} `json:"metadata"`
	Capabilities map[string]bool `json:"capabilities"`
}

func TestRegisterReturnsMetadataAndCapabilities(t *testing.T) {
	f := newFixture(t)
	env := f.register("")
	if !env.OK {
		t.Fatalf("register failed: %+v", env.Error)
	}
	var reg registration
	mustUnmarshal(t, env.Result, &reg)
	if reg.SchemaVersion != hostapi.SchemaVersion {
		t.Errorf("schema = %d", reg.SchemaVersion)
	}
	if reg.Metadata.Name != PluginName || reg.Metadata.Version != PluginVersion || reg.Metadata.Author != PluginAuthor {
		t.Errorf("metadata = %+v", reg.Metadata)
	}
	if !reg.Capabilities["request_interceptor"] || !reg.Capabilities["management_api"] {
		t.Errorf("capabilities = %v", reg.Capabilities)
	}
	for _, forbidden := range []string{"request_lifecycle_plugin", "scheduler", "executor"} {
		if _, ok := reg.Capabilities[forbidden]; ok {
			t.Errorf("capability %q must not be declared", forbidden)
		}
	}
	names := map[string]bool{}
	for _, fld := range reg.Metadata.ConfigFields {
		names[fld.Name] = true
	}
	for _, want := range []string{"enabled", "priority", "dry-run", "config-path", "state-dir", "backup-dir", "manage-claude", "manage-codex", "claude-entrypoints", "require-claude-code-beta", "min-observations", "min-distinct-sessions", "observation-window", "promotion-cooldown", "claude-min-version", "codex-min-version", "display-timezone", "require-explicit-baseline"} {
		if !names[want] {
			t.Errorf("config field %q missing", want)
		}
	}
	// Casing check on the raw wire shape: untagged upstream structs use
	// capitalized keys; the registration wrapper uses lowercase.
	var raw map[string]json.RawMessage
	mustUnmarshal(t, env.Result, &raw)
	if _, ok := raw["metadata"]; !ok {
		t.Errorf("registration wrapper keys = %v", raw)
	}
	if !strings.Contains(string(raw["metadata"]), `"ConfigFields"`) {
		t.Errorf("metadata keys must be capitalized: %s", raw["metadata"])
	}
	if !f.host.logged("learning enabled") {
		t.Errorf("start not logged: %v", f.host.logs)
	}
}

func TestRegisterInvalidConfigRejected(t *testing.T) {
	f := newFixture(t)
	env := f.register("min-observations: 0\n")
	if env.OK || env.Error == nil || env.Error.Code != "invalid_config" {
		t.Fatalf("envelope = %+v", env)
	}
	env = f.register("dry_run: true\n")
	if env.OK || env.Error == nil || !strings.Contains(env.Error.Message, "dry_run") {
		t.Fatalf("misspelled key accepted: %+v", env)
	}
	env = decode(t, f.rt.Dispatch(hostapi.MethodPluginRegister, []byte("{nope")))
	if env.OK || env.Error == nil || env.Error.Code != "invalid_request" {
		t.Fatalf("envelope = %+v", env)
	}
}

func TestSchemaNegotiation(t *testing.T) {
	f := newFixture(t)
	for _, tc := range []struct{ offered, want uint32 }{{0, 1}, {2, 2}, {4, 4}, {9, 4}} {
		env := f.lifecycle(hostapi.MethodPluginRegister, f.pluginYAML(""), tc.offered)
		if !env.OK {
			t.Fatalf("offered %d: %+v", tc.offered, env.Error)
		}
		var reg registration
		mustUnmarshal(t, env.Result, &reg)
		if reg.SchemaVersion != tc.want {
			t.Errorf("offered %d -> %d, want %d", tc.offered, reg.SchemaVersion, tc.want)
		}
	}
}

func TestInterceptObservesAndReturnsNoop(t *testing.T) {
	f := newFixture(t)
	f.register("")
	for _, s := range []string{"s1", "s2"} {
		env := f.intercept(claudeHeaders(s))
		if !env.OK || strings.TrimSpace(string(env.Result)) != "{}" {
			t.Fatalf("intercept response must be an empty object: %s", env.Result)
		}
	}
	if strings.Contains(f.readConfig(), "claude-header-defaults") {
		t.Fatal("promoted before quorum")
	}
	f.intercept(claudeHeaders("s1"))
	text := f.readConfig()
	if !strings.Contains(text, `user-agent: "claude-cli/2.1.318 (external, cli)"`) || !strings.Contains(text, `package-version: "0.112.1"`) {
		t.Errorf("config after quorum:\n%s", text)
	}
	if !f.host.logged("promoted claude baseline 2.1.280 -> 2.1.318") {
		t.Errorf("promotion not logged: %v", f.host.logs)
	}
	env := decode(t, f.rt.Dispatch(hostapi.MethodRequestInterceptAfter, []byte(`{"Headers":{}}`)))
	if !env.OK || strings.TrimSpace(string(env.Result)) != "{}" {
		t.Errorf("after-auth = %s", env.Result)
	}
	// The precomputed envelope decodes as an empty RequestInterceptResponse.
	var resp hostapi.RequestInterceptResponse
	mustUnmarshal(t, env.Result, &resp)
	if resp.Headers != nil || resp.Terminate || len(resp.Body) != 0 {
		t.Errorf("noop response is not empty: %+v", resp)
	}
}

func TestInterceptNeverErrorsOnBadInput(t *testing.T) {
	f := newFixture(t)
	assertNoChange := func(raw []byte) {
		t.Helper()
		env := decode(t, f.rt.Dispatch(hostapi.MethodRequestInterceptBefore, raw))
		if !env.OK || string(env.Result) != "{}" {
			t.Errorf("input %q returned %+v", raw, env)
		}
	}
	assertNoChange([]byte("{bad"))
	if env := f.register(""); !env.OK {
		t.Fatal(env.Error)
	}
	for _, raw := range [][]byte{nil, []byte("{bad"), []byte(`{"Headers":"not a map"}`)} {
		assertNoChange(raw)
		if got := f.statusJSON().Counters.Requests; got != 0 {
			t.Fatalf("invalid request reached observer: %q", raw)
		}
	}
	for i, raw := range []string{`{"Headers":null}`, `{"Headers":{"User-Agent":["curl"]}}`} {
		assertNoChange([]byte(raw))
		if c := f.statusJSON().Counters; c.Requests != uint64(i+1) || c.Ignored != c.Requests {
			t.Errorf("decoded headers did not reach observer: %+v", c)
		}
	}
}

func TestDispatchUnknownMethodAndNilRuntime(t *testing.T) {
	f := newFixture(t)
	f.register("")
	var nilRT *Runtime
	env := decode(t, nilRT.Dispatch("x", nil))
	if env.OK || env.Error == nil || env.Error.Code != "plugin_shutdown" {
		t.Errorf("nil runtime dispatch = %+v", env)
	}
	env = decode(t, f.rt.Dispatch("bogus.method", nil))
	if env.OK || env.Error == nil || env.Error.Code != "unknown_method" {
		t.Errorf("unknown method = %+v", env)
	}
}

func TestDispatchRecoversFromHandlerPanic(t *testing.T) {
	f := newFixture(t)
	f.register("")
	// Inject a rendering panic to exercise the RPC recovery boundary.
	prev := renderResourcePageForTest
	renderResourcePageForTest = func(engine.Snapshot) []byte { panic("boom in resource page") }
	defer func() { renderResourcePageForTest = prev }()
	raw := mustMarshal(t, hostapi.ManagementRequest{Method: "GET", Path: "/v0/resource/plugins/auto-baseline/status"})
	env := decode(t, f.rt.Dispatch(hostapi.MethodManagementHandle, raw))
	if env.OK || env.Error == nil || env.Error.Code != "plugin_panic" || !strings.Contains(env.Error.Message, "boom in resource page") {
		t.Fatalf("panic not converted to an error envelope: %+v", env)
	}
	// The runtime keeps working afterwards.
	if resp := f.manage("GET", mgmtPrefix+managementStatusPath, nil, nil); resp.StatusCode != 200 {
		t.Errorf("status after panic = %d", resp.StatusCode)
	}
}

func TestQuiesceAndReconfigureResume(t *testing.T) {
	f := newFixture(t)
	f.register("")
	env := decode(t, f.rt.Dispatch(hostapi.MethodPluginQuiesce, nil))
	if !env.OK {
		t.Fatal("quiesce failed")
	}
	f.intercept(claudeHeaders("a"))
	status := f.statusJSON()
	if !status.Stopped || status.Counters.Requests != 0 {
		t.Errorf("quiesced runtime still observing: %+v", status.Counters)
	}
	env = f.lifecycle(hostapi.MethodPluginReconfigure, f.pluginYAML("min-observations: 2\nmin-distinct-sessions: 1\n"), hostapi.SchemaVersion)
	if !env.OK {
		t.Fatalf("reconfigure: %+v", env.Error)
	}
	f.intercept(claudeHeaders("a"))
	f.intercept(claudeHeaders("a"))
	if !strings.Contains(f.readConfig(), "2.1.318") {
		t.Error("learning did not resume after reconfigure")
	}
	env = f.lifecycle(hostapi.MethodPluginReconfigure, "enabled: false\nstate-dir: "+f.state+"\n", hostapi.SchemaVersion)
	if !env.OK {
		t.Fatalf("disable reconfigure: %+v", env.Error)
	}
	if s := f.statusJSON(); !s.Stopped || s.Enabled {
		t.Errorf("status after disable = stopped=%t enabled=%t", s.Stopped, s.Enabled)
	}
}

func TestShutdownGatesDispatch(t *testing.T) {
	f := newFixture(t)
	f.register("")
	f.intercept(claudeHeaders("a"))
	f.rt.Shutdown()
	env := decode(t, f.rt.Dispatch(hostapi.MethodRequestInterceptBefore, nil))
	if env.OK || env.Error == nil || env.Error.Code != "plugin_shutdown" {
		t.Errorf("post-shutdown dispatch = %+v", env)
	}
	if _, err := os.Stat(filepath.Join(f.state, "state.json")); err != nil {
		t.Errorf("state not saved on shutdown: %v", err)
	}
	f.rt.Shutdown() // idempotent
}

func TestManagementRegistrationRouteCasing(t *testing.T) {
	f := newFixture(t)
	env := decode(t, f.rt.Dispatch(hostapi.MethodManagementRegister, nil))
	if !env.OK {
		t.Fatal("management.register failed")
	}
	// Struct decoders would also accept capitalized wrapper keys.
	var raw map[string][]map[string]any
	mustUnmarshal(t, env.Result, &raw)
	want := map[string]string{
		"/plugins/auto-baseline/status":      "GET",
		"/plugins/auto-baseline/status/html": "GET",
		"/plugins/auto-baseline/observe":     "POST",
		"/plugins/auto-baseline/reset":       "POST",
		"/plugins/auto-baseline/dry-run":     "POST",
	}
	if len(raw) != 2 || len(raw["routes"]) != len(want) || len(raw["resources"]) != 1 {
		t.Fatalf("registration wrapper or route count: %v", raw)
	}
	for _, route := range raw["routes"] {
		path, ok := route["Path"].(string)
		if !ok || want[path] == "" || route["Method"] != want[path] {
			t.Errorf("unexpected route: %v", route)
		}
		delete(want, path)
		if route["Method"] == "GET" && route["Menu"] != nil {
			t.Errorf("authenticated GET route must not declare Menu: %v", route)
		}
	}
	if len(want) != 0 {
		t.Errorf("missing routes: %v", want)
	}
	if res := raw["resources"][0]; res["Path"] != "/status" || res["Menu"] != "Auto Baseline" {
		t.Errorf("resource = %v", res)
	}
}

func TestManagementBeforeRegistrationReturns503(t *testing.T) {
	f := newFixture(t)
	if resp := f.manage("GET", mgmtPrefix+managementStatusPath, nil, nil); resp.StatusCode != 503 {
		t.Errorf("status = %d %s", resp.StatusCode, resp.Body)
	}
	resp := f.manage("GET", "/v0/resource/plugins/auto-baseline/status", nil, nil)
	if resp.StatusCode != 200 || !strings.Contains(string(resp.Body), "<title>Auto Baseline</title>") || !strings.Contains(string(resp.Body), `<span class="pill">redacted view</span>`) {
		t.Errorf("resource = %d %s", resp.StatusCode, resp.Body)
	}
}

func TestStatusJSONHasNoSecrets(t *testing.T) {
	f := newFixture(t)
	f.register("")
	f.intercept(claudeHeaders("11111111-2222-3333-4444-555555555555"))
	resp := f.manage("GET", mgmtPrefix+managementStatusPath, nil, nil)
	body := string(resp.Body)
	if resp.StatusCode != 200 || len(resp.Headers["Content-Type"]) == 0 || resp.Headers["Content-Type"][0] != "application/json; charset=utf-8" {
		t.Fatalf("resp = %d %v", resp.StatusCode, resp.Headers)
	}
	for _, leak := range []string{"smoke-key", "Bearer", "11111111-2222", "api-keys"} {
		if strings.Contains(body, leak) {
			t.Errorf("status leaks %q: %s", leak, body)
		}
	}
	var snap engine.Snapshot
	mustUnmarshal(t, resp.Body, &snap)
	if snap.Plugin != PluginID || snap.Version != PluginVersion || len(snap.Baselines) != 2 {
		t.Fatalf("snapshot = %+v", snap)
	}
	if len(snap.Baselines[0].Pending) != 1 || snap.Baselines[0].Pending[0].Observations != 1 || snap.Baselines[0].Pending[0].DistinctSessions != 1 {
		t.Errorf("pending = %+v", snap.Baselines[0].Pending)
	}
}

func TestStatusHTMLRendersAndEscapes(t *testing.T) {
	f := newFixture(t)
	f.register("display-timezone: America/Los_Angeles\ndry-run: true\n")
	f.intercept(claudeHeaders("a"))
	resp := f.manage("GET", mgmtPrefix+managementStatusPagePath, nil, nil)
	if resp.StatusCode != 200 || len(resp.Headers["Content-Type"]) == 0 || !strings.HasPrefix(resp.Headers["Content-Type"][0], "text/html") {
		t.Fatalf("resp = %d %v", resp.StatusCode, resp.Headers)
	}
	body := string(resp.Body)
	for _, want := range []string{"<title>Auto Baseline", "dry-run", "America/Los_Angeles", "2.1.318", "claude-cli/2.1.280 (external, cli)", "disable-codex-cloaking", "X-Auto-Baseline-Action", "PDT", "Assumed CPA build", "floor 2.1.280", "Backup dir", "legacy layout", "user-agent default", "writes <code>claude-header-defaults</code>", `<span class="pill info">authenticated view</span>`} {
		if !strings.Contains(body, want) {
			t.Errorf("HTML missing %q", want)
		}
	}
	if resp.Headers["Content-Security-Policy"] == nil {
		t.Error("CSP header missing")
	}
	resp = f.manage("GET", "/v0/resource/plugins/auto-baseline/status/html", nil, nil)
	if !strings.Contains(string(resp.Body), "redacted view") || strings.Contains(string(resp.Body), f.config) {
		t.Error("resource path served the authenticated view")
	}
	for _, h := range []string{"Content-Security-Policy", "X-Content-Type-Options", "Cache-Control", "Referrer-Policy"} {
		if len(resp.Headers[h]) == 0 {
			t.Errorf("resource response missing %s", h)
		}
	}
}

func TestRenderManagementStatusPageEscapesRenderedFields(t *testing.T) {
	snap := engine.Snapshot{
		GeneratedAt: t0,
		LastError:   `<script>alert("x")</script>`,
		LastErrorAt: t0,
		Warnings:    []string{"<img src=x onerror=alert(1)>"},
		Config:      engine.ConfigStatus{Path: "/etc/<b>cpa</b>/config.yaml", Error: "<i>nope</i>"},
	}
	body := string(renderStatusPage(snap, true))
	for _, raw := range []string{`<script>alert("x")</script>`, "<img src=x", "<b>cpa</b>", "<i>nope</i>"} {
		if strings.Contains(body, raw) {
			t.Errorf("unescaped %q in HTML", raw)
		}
	}
	for _, escaped := range []string{"&lt;script&gt;", "&lt;img src=x", "&lt;b&gt;cpa&lt;/b&gt;"} {
		if !strings.Contains(body, escaped) {
			t.Errorf("escaped form %q missing", escaped)
		}
	}
	if !strings.Contains(body, "No promotions yet") {
		t.Error("empty snapshot did not render")
	}
	// The redacted variant of the same snapshot drops the sensitive text
	// entirely rather than escaping it, and hides the deployment topology.
	snap.Config.Mode = "home"
	snap.Config.ModeReason = "-home-jwt flag"
	snap.Config.ModeUnsupported = true
	if r := redactResourceStatus(snap); r.Config.Mode != "" || r.Config.ModeReason != "" || r.Config.ModeUnsupported {
		t.Errorf("deployment mode not redacted: %+v", r.Config)
	}
	redacted := string(renderStatusPage(redactResourceStatus(snap), false))
	if strings.Contains(redacted, "home mode") || strings.Contains(redacted, "home-jwt") {
		t.Error("redacted page leaks the deployment mode")
	}
	for _, gone := range []string{"alert(", "img src", "cpa&lt;", "nope"} {
		if strings.Contains(redacted, gone) {
			t.Errorf("redacted page still contains %q", gone)
		}
	}
	// data-* attributes on Promote now rows are attribute-escaped.
	snap.Baselines = []engine.ProviderStatus{{Provider: fingerprint.ProviderClaude, Managed: true, Pending: []learner.Evidence{{Candidate: fingerprint.Candidate{Provider: fingerprint.ProviderClaude, Version: fingerprint.MustParseVersion("2.1.318"), UserAgent: `x" onmouseover="alert(1)`, OS: "Linux", Arch: "x64"}}}}}
	body = string(renderStatusPage(snap, true))
	if strings.Contains(body, `data-user-agent="x" onmouseover`) {
		t.Error("data attribute not escaped")
	}
	if !strings.Contains(body, "data-user-agent=\"x&#34; onmouseover=&#34;alert(1)\"") {
		t.Errorf("expected attribute-escaped user agent in:\n%s", body[strings.Index(body, "data-user-agent"):strings.Index(body, "data-user-agent")+80])
	}
	if relativeTime(t0.Add(90*time.Second), t0) != "in 1m" || relativeTime(t0.Add(-25*time.Hour), t0) != "1d 1h ago" || relativeTime(t0, t0) != "now" {
		t.Error("relativeTime formatting")
	}
	if displayZoneName("local", time.UTC) != "host local time (UTC)" || displayZoneName("", nil) != "UTC" {
		t.Error("displayZoneName")
	}
}

func TestResourcePageIsRedacted(t *testing.T) {
	f := newFixture(t)
	f.register("")
	f.intercept(claudeHeaders("11111111-2222-3333-4444-555555555555"))
	// Make the real toggle fail on a missing instance, then prove the error
	// is visible in authenticated status before checking resource redaction.
	if err := os.WriteFile(f.config, []byte("port: 8317\nplugins:\n  enabled: true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	toggle := f.manage("POST", mgmtPrefix+managementDryRunPath, csrfHeaders(nil), []byte(`{"enabled":true}`))
	full := f.statusJSON()
	if toggle.StatusCode != 422 || !strings.Contains(full.LastError, "plugin_subtree_missing") || len(full.Baselines[0].Pending) != 1 {
		t.Fatalf("redaction fixture: status=%d last=%q", toggle.StatusCode, full.LastError)
	}
	before := full.Baselines[0].Pending
	resp := f.manageRequest(hostapi.ManagementRequest{Method: "GET", Path: "/v0/resource/plugins/auto-baseline/status", Headers: csrfHeaders(nil), Query: map[string][]string{"reset": {"1"}, "force": {"true"}}})
	if !slices.Equal(f.statusJSON().Baselines[0].Pending, before) {
		t.Error("resource query changed pending evidence")
	}
	body := string(resp.Body)
	if resp.StatusCode != 200 || !strings.Contains(body, `<span class="pill">redacted view</span>`) || strings.Contains(body, `<span class="pill info">authenticated view</span>`) {
		t.Fatalf("resource = %d, pills wrong", resp.StatusCode)
	}
	for _, leak := range []string{full.LastError, "plugin_subtree_missing", f.config, f.state, "11111111-2222", "smoke-key", "Bearer ", "config-path", "Last error", "mode</span>", "mode:"} {
		if strings.Contains(body, leak) {
			t.Errorf("resource page leaks %q", leak)
		}
	}
	for _, want := range []string{"2.1.318", "claude-cli/2.1.280 (external, cli)", "Assumed CPA build", "Requests seen", "autoBaselineAuth", `"enc::v2::"`, `"enc::v1::"`, `managementPath("/status/html")`, "session-note", `id="proxy-session" hidden>Use authenticated proxy</button>`} {
		if !strings.Contains(body, want) {
			t.Errorf("resource page missing %q", want)
		}
	}
	if strings.Contains(body, "data-action=") {
		t.Error("resource page carries action buttons")
	}
	// A defensive direct resource POST must be rejected without mutation.
	resp = f.manage("POST", "/v0/resource/plugins/auto-baseline/reset", csrfHeaders(nil), nil)
	if resp.StatusCode != 404 {
		t.Errorf("resource POST status = %d", resp.StatusCode)
	}
	if !slices.Equal(f.statusJSON().Baselines[0].Pending, before) {
		t.Error("resource POST changed pending evidence")
	}
	// The authenticated view of the same snapshot shows paths and actions.
	auth := string(f.manage("GET", mgmtPrefix+managementStatusPagePath, nil, nil).Body)
	for _, want := range []string{"authenticated view", f.config, "data-action=\"promote\"", "data-action=\"dry-run\"", "data-action=\"reset\"", "data-action=\"refresh\"", "X-Auto-Baseline-Action", "Switch to dry-run"} {
		if !strings.Contains(auth, want) {
			t.Errorf("authenticated page missing %q", want)
		}
	}
	if strings.Contains(auth, "11111111-2222") {
		t.Error("authenticated page renders a session id")
	}
}

func TestDryRunRoute(t *testing.T) {
	f := newFixture(t)
	f.register("dry-run: true\n")
	if resp := f.manage("POST", mgmtPrefix+managementDryRunPath, nil, []byte(`{"enabled":false}`)); resp.StatusCode != 403 {
		t.Errorf("no CSRF header -> %d", resp.StatusCode)
	}
	if resp := f.manage("POST", mgmtPrefix+managementDryRunPath, csrfHeaders(nil), []byte(`{}`)); resp.StatusCode != 400 {
		t.Errorf("missing enabled -> %d", resp.StatusCode)
	}
	if resp := f.manage("POST", mgmtPrefix+managementDryRunPath, csrfHeaders(nil), []byte(`{"enabled":"yes"}`)); resp.StatusCode != 400 {
		t.Errorf("bad type -> %d", resp.StatusCode)
	}
	// Without the plugin subtree on disk the toggle is refused, never created.
	noSubtree := "port: 8317\napi-keys: [\"k\"]\nplugins:\n  enabled: true\n"
	if err := os.WriteFile(f.config, []byte(noSubtree), 0o644); err != nil {
		t.Fatal(err)
	}
	f.lifecycle(hostapi.MethodPluginReconfigure, f.pluginYAML("dry-run: true\n"), hostapi.SchemaVersion)
	resp := f.manage("POST", mgmtPrefix+managementDryRunPath, csrfHeaders(nil), []byte(`{"enabled":false}`))
	if resp.StatusCode != 422 || !strings.Contains(string(resp.Body), "plugin_subtree_missing") {
		t.Fatalf("missing subtree -> %d %s", resp.StatusCode, resp.Body)
	}
	if f.readConfig() != noSubtree {
		t.Errorf("subtree created or config changed:\n%s", f.readConfig())
	}
	// Give the on-disk config a real plugin subtree and toggle.
	if err := os.WriteFile(f.config, []byte(baseConfig+"      dry-run: true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.lifecycle(hostapi.MethodPluginReconfigure, f.pluginYAML("dry-run: true\n"), hostapi.SchemaVersion)
	resp = f.manage("POST", mgmtPrefix+managementDryRunPath, csrfHeaders(nil), []byte(`{"enabled":false}`))
	if resp.StatusCode != 200 || !strings.Contains(string(resp.Body), `"awaiting_reload":true`) {
		t.Fatalf("toggle -> %d %s", resp.StatusCode, resp.Body)
	}
	if !strings.Contains(f.readConfig(), "dry-run: false") {
		t.Errorf("config not updated:\n%s", f.readConfig())
	}
	if s := f.statusJSON(); !s.DryRun || !s.DryRunAwaitingReload {
		t.Errorf("status = dry_run=%t awaiting=%t", s.DryRun, s.DryRunAwaitingReload)
	}
	page := string(f.manage("GET", mgmtPrefix+managementStatusPagePath, nil, nil).Body)
	if !strings.Contains(page, "dry-run change awaiting reload") {
		t.Error("HTML lacks the awaiting-reload pill")
	}
	// CPA reload delivers the new value: confirmed and the button flips.
	f.lifecycle(hostapi.MethodPluginReconfigure, f.pluginYAML(""), hostapi.SchemaVersion)
	if s := f.statusJSON(); s.DryRun || s.DryRunAwaitingReload {
		t.Errorf("after reload = dry_run=%t awaiting=%t", s.DryRun, s.DryRunAwaitingReload)
	}
	page = string(f.manage("GET", mgmtPrefix+managementStatusPagePath, nil, nil).Body)
	if !strings.Contains(page, "Switch to dry-run") || strings.Contains(page, "Switch to live writes") {
		t.Error("button label did not flip")
	}
}

func TestMutationCSRFGate(t *testing.T) {
	cases := []struct {
		name    string
		headers map[string][]string
		want    int
	}{
		{"no header", nil, 403},
		{"header only (non-browser client)", csrfHeaders(nil), 200},
		{"lowercase header", map[string][]string{"x-auto-baseline-action": {"1"}}, 200},
		{"wrong header value", map[string][]string{actionRequestHeader: {"yes"}}, 403},
		{"same-origin fetch", csrfHeaders(map[string][]string{"Sec-Fetch-Site": {"same-origin"}}), 200},
		{"none fetch", csrfHeaders(map[string][]string{"Sec-Fetch-Site": {"none"}}), 200},
		{"same-origin with https origin", csrfHeaders(map[string][]string{"Sec-Fetch-Site": {"same-origin"}, "Origin": {"https://cpa.example"}}), 200},
		{"cross-site", csrfHeaders(map[string][]string{"Sec-Fetch-Site": {"cross-site"}}), 403},
		{"same-site sibling", csrfHeaders(map[string][]string{"Sec-Fetch-Site": {"same-site"}}), 403},
		{"empty fetch site", csrfHeaders(map[string][]string{"Sec-Fetch-Site": {""}}), 403},
		{"unknown fetch site", csrfHeaders(map[string][]string{"Sec-Fetch-Site": {"unknown"}}), 403},
		{"mixed fetch site", csrfHeaders(map[string][]string{"Sec-Fetch-Site": {"same-origin, cross-site"}}), 403},
		// Plain-HTTP fallback: no fetch metadata, Origin is the only signal.
		{"plain http origin tailnet", csrfHeaders(map[string][]string{"Origin": {"http://vps-code.example.ts.net:8317"}, "Content-Length": {"0"}, "Accept": {"*/*"}}), 200},
		{"plain http origin ip", csrfHeaders(map[string][]string{"Origin": {"http://192.0.2.10:8317"}}), 200},
		{"plain http origin uppercase", csrfHeaders(map[string][]string{"Origin": {"HTTP://CPA.EXAMPLE"}}), 200},
		{"plain http origin without csrf header", map[string][]string{"Origin": {"http://cpa.example:8317"}}, 403},
		{"https origin without metadata", csrfHeaders(map[string][]string{"Origin": {"https://unknown-origin.example"}}), 403},
		{"null origin", csrfHeaders(map[string][]string{"Origin": {"null"}}), 403},
		{"empty origin", csrfHeaders(map[string][]string{"Origin": {""}}), 403},
		{"origin no host", csrfHeaders(map[string][]string{"Origin": {"http://"}}), 403},
		{"origin with userinfo", csrfHeaders(map[string][]string{"Origin": {"http://user:pw@cpa.example:8317"}}), 403},
		{"origin with path", csrfHeaders(map[string][]string{"Origin": {"http://cpa.example:8317/path"}}), 403},
		{"origin with query", csrfHeaders(map[string][]string{"Origin": {"http://cpa.example:8317?q=1"}}), 403},
		{"ftp origin", csrfHeaders(map[string][]string{"Origin": {"ftp://cpa.example"}}), 403},
		{"two origins", csrfHeaders(map[string][]string{"Origin": {"http://a.example, http://b.example"}}), 403},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.register("")
			f.intercept(claudeHeaders("a"))
			resp := f.manage("POST", mgmtPrefix+managementResetPath, tc.headers, nil)
			if resp.StatusCode != tc.want {
				t.Fatalf("status = %d, want %d: %s", resp.StatusCode, tc.want, resp.Body)
			}
			pending := f.claudePending()
			if tc.want == 200 && pending != 0 {
				t.Errorf("pending not cleared")
			}
			if tc.want == 403 && pending == 0 {
				t.Errorf("forbidden request still mutated")
			}
		})
	}
}

func TestObserveRoute(t *testing.T) {
	f := newFixture(t)
	f.register("")
	body := []byte(`{"provider":"claude","user_agent":"claude-cli/2.1.318 (external, cli)","package_version":"0.112.1","runtime_version":"v26.3.0","os":"Linux","arch":"x64","session_id":"host-a"}`)
	if resp := f.manage("POST", mgmtPrefix+managementObservePath, nil, body); resp.StatusCode != 403 {
		t.Errorf("no CSRF header -> %d %s", resp.StatusCode, resp.Body)
	}
	resp := f.manage("POST", mgmtPrefix+managementObservePath, csrfHeaders(nil), body)
	if resp.StatusCode != 202 {
		t.Fatalf("observe -> %d %s", resp.StatusCode, resp.Body)
	}
	var out engine.ReportOutcome
	mustUnmarshal(t, resp.Body, &out)
	if !out.Accepted || out.Decision != "tracked" || out.Queued {
		t.Errorf("outcome = %+v", out)
	}
	resp = f.manage("POST", mgmtPrefix+managementObservePath, csrfHeaders(nil), []byte(`{"provider":"claude","user_agent":"claude-cli/2.1.318 (external, cli)","package_version":"x"}`))
	if resp.StatusCode != 422 || !strings.Contains(string(resp.Body), "claude_package_version_malformed") {
		t.Errorf("invalid -> %d %s", resp.StatusCode, resp.Body)
	}
	if resp = f.manage("POST", mgmtPrefix+managementObservePath, csrfHeaders(nil), []byte("{")); resp.StatusCode != 400 {
		t.Errorf("bad json -> %d %s", resp.StatusCode, resp.Body)
	}
	if resp = f.manage("POST", mgmtPrefix+managementObservePath, csrfHeaders(nil), []byte(strings.Repeat("x", maxObserveBodyBytes+1))); resp.StatusCode != 413 {
		t.Errorf("oversize -> %d %s", resp.StatusCode, resp.Body)
	}
	resp = f.manage("POST", mgmtPrefix+managementObservePath, csrfHeaders(nil), []byte(`{"provider":"codex","user_agent":"codex-tui/0.160.1 (Ubuntu 24.4.0; x86_64) WezTerm/1 (codex-tui; 0.160.1)","force":true}`))
	mustUnmarshal(t, resp.Body, &out)
	if resp.StatusCode != 202 || !out.Queued || !strings.Contains(out.Reason, "queued") {
		t.Errorf("force -> %d %+v", resp.StatusCode, out)
	}
	if !strings.Contains(f.readConfig(), "codex-tui/0.160.1") {
		t.Errorf("forced promotion missing:\n%s", f.readConfig())
	}
}

func TestUnknownManagementRoute(t *testing.T) {
	f := newFixture(t)
	f.register("")
	if resp := f.manage("GET", mgmtPrefix+"/plugins/auto-baseline/nope", nil, nil); resp.StatusCode != 404 {
		t.Errorf("unknown -> %d %s", resp.StatusCode, resp.Body)
	}
	if resp := f.manage("DELETE", mgmtPrefix+managementStatusPath, nil, nil); resp.StatusCode != 404 {
		t.Errorf("wrong method -> %d %s", resp.StatusCode, resp.Body)
	}
	env := decode(t, f.rt.Dispatch(hostapi.MethodManagementHandle, []byte("{bad")))
	if env.OK || env.Error == nil || env.Error.Code != "invalid_request" {
		t.Errorf("bad request = %+v", env)
	}
}

func TestInvalidReconfigureQuiescesRunningEngine(t *testing.T) {
	f := newFixture(t)
	f.register("")
	f.intercept(claudeHeaders("a"))
	env := f.lifecycle(hostapi.MethodPluginReconfigure, f.pluginYAML("min-observations: 0\n"), hostapi.SchemaVersion)
	if env.OK || env.Error == nil || env.Error.Code != "invalid_config" {
		t.Fatalf("envelope = %+v", env)
	}
	// The host drops the plugin without quiesce; the old engine must already
	// be stopped so it can neither learn nor write.
	if s := f.statusJSON(); !s.Stopped {
		t.Errorf("engine still running after invalid reconfigure: stopped=%t", s.Stopped)
	}
	f.intercept(claudeHeaders("b"))
	f.intercept(claudeHeaders("a"))
	if strings.Contains(f.readConfig(), "2.1.318") {
		t.Error("write happened after an invalid reconfigure")
	}
	if _, err := os.Stat(filepath.Join(f.state, "state.json")); err != nil {
		t.Errorf("state not flushed on quiesce: %v", err)
	}
}

func TestEnableAfterDisabledAppliesNewConfigBeforeStart(t *testing.T) {
	t.Chdir(t.TempDir())
	assertDefaultUntouched := func() {
		t.Helper()
		if _, err := os.Stat(filepath.Join("plugins", "auto-baseline")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unexpected default state directory: %v", err)
		}
	}
	f := newFixture(t)
	// Register disabled with the default (cwd-relative) state dir.
	env := f.lifecycle(hostapi.MethodPluginRegister, "enabled: false\n", hostapi.SchemaVersion)
	if !env.OK {
		t.Fatalf("register: %+v", env.Error)
	}
	if s := f.statusJSON(); !s.Stopped {
		t.Fatal("disabled registration started the engine")
	}
	assertDefaultUntouched()
	// Enable with an explicit state dir: Start must use the NEW dir, never
	// touch the default one.
	env = f.lifecycle(hostapi.MethodPluginReconfigure, f.pluginYAML(""), hostapi.SchemaVersion)
	if !env.OK {
		t.Fatalf("reconfigure: %+v", env.Error)
	}
	s := f.statusJSON()
	if s.Stopped || s.State.Dir != f.state || s.Config.Path != f.config {
		t.Errorf("status after enable = stopped=%t state=%s config=%s", s.Stopped, s.State.Dir, s.Config.Path)
	}
	assertDefaultUntouched()
	for _, sess := range []string{"a", "b", "a"} {
		f.intercept(claudeHeaders(sess))
	}
	if !strings.Contains(f.readConfig(), "2.1.318") {
		t.Error("learning did not work after enable")
	}
}

func TestLifecycleCallsAreSerialized(t *testing.T) {
	f := newFixture(t)
	f.register("")
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(3)
		go func() {
			defer wg.Done()
			f.rt.Dispatch(hostapi.MethodPluginQuiesce, nil)
		}()
		go func(i int) {
			defer wg.Done()
			extra := ""
			if i%2 == 0 {
				extra = "dry-run: true\n"
			}
			f.lifecycle(hostapi.MethodPluginReconfigure, f.pluginYAML(extra), hostapi.SchemaVersion)
		}(i)
		go func() {
			defer wg.Done()
			f.intercept(claudeHeaders("x"))
			f.manage("GET", mgmtPrefix+managementStatusPath, nil, nil)
		}()
	}
	wg.Wait()
	// Settle into a known state and confirm the runtime still works.
	env := f.lifecycle(hostapi.MethodPluginReconfigure, f.pluginYAML(""), hostapi.SchemaVersion)
	if !env.OK {
		t.Fatalf("final reconfigure: %+v", env.Error)
	}
	if s := f.statusJSON(); s.Stopped || s.Faulted {
		t.Errorf("runtime unhealthy after concurrent lifecycle: stopped=%t faulted=%t", s.Stopped, s.Faulted)
	}
	f.rt.Shutdown()
}

func TestSuccessEnvelopeMatchesProtocol(t *testing.T) {
	for _, value := range []any{nil, struct{}{}, "<tag>&", hostapi.Registration{}, hostapi.ManagementResponse{StatusCode: 200, Body: []byte{0, 1, 255}}} {
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		want, err := json.Marshal(hostapi.Envelope{OK: true, Result: raw})
		if err != nil {
			t.Fatal(err)
		}
		if got := okEnvelope(value); string(got) != string(want) {
			t.Fatalf("result %T: got %s, want %s", value, got, want)
		}
	}
	if got := okEnvelope(json.RawMessage("{")); string(got) != string(errorEnvelope("encode_failed", "encode result failed")) {
		t.Fatalf("malformed result: %s", got)
	}
}

func TestDispatchDuringInitialRestoreWaitsForAdmission(t *testing.T) {
	f := newFixture(t)
	if env := f.lifecycle(hostapi.MethodPluginRegister, "enabled: false\n", hostapi.SchemaVersion); !env.OK {
		t.Fatal(env.Error)
	}
	seed := statefile.New()
	seed.Counters.Requests = 7
	if err := statefile.Save(f.state, seed, t0); err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	f.rt.engine = engine.New(config.Defaults(), engine.Deps{
		Clock: clock.NewFake(t0),
		LoadState: func(dir string) (*statefile.State, error) {
			close(entered)
			<-release
			return statefile.Load(dir)
		},
	})
	done := make(chan hostapi.Envelope, 1)
	go func() { done <- f.lifecycle(hostapi.MethodPluginReconfigure, f.pluginYAML(""), hostapi.SchemaVersion) }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("restore did not reach state load")
	}
	// An early intercept is a no-op until both state and config are ready.
	f.intercept(claudeHeaders("early"))
	early := f.statusJSON()
	close(release)
	select {
	case env := <-done:
		if !env.OK {
			t.Fatal(env.Error)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("first start hung")
	}
	f.intercept(claudeHeaders("admitted"))
	s := f.statusJSON()
	if !early.Stopped || s.Counters.Requests != 8 || s.Counters.Accepted != 1 || len(s.Baselines[0].Pending) != 1 || s.Baselines[0].Pending[0].Observations != 1 {
		t.Fatalf("early stopped=%t final counters=%+v pending=%+v", early.Stopped, s.Counters, s.Baselines[0].Pending)
	}
	f.rt.Shutdown()
}

func TestDryRunPanicReturnsManagementError(t *testing.T) {
	f := newFixture(t)
	cfg, err := config.Parse([]byte(f.pluginYAML("")))
	if err != nil {
		t.Fatal(err)
	}
	f.rt.engine = engine.New(cfg, engine.Deps{
		Clock: clock.NewFake(t0),
		ApplyDryRun: func(string, string, bool, func(configfile.Snapshot) error) (configfile.Snapshot, bool, error) {
			panic("toggle failed Bearer synthetic.value")
		},
	})
	f.rt.engine.Start()
	defer f.rt.Shutdown()
	resp := f.manage("POST", mgmtPrefix+managementDryRunPath, csrfHeaders(map[string][]string{"Authorization": {"Bearer fixture"}}), []byte(`{"enabled":true}`))
	var body engine.DryRunOutcome
	mustUnmarshal(t, resp.Body, &body)
	if resp.StatusCode != 500 || body.Result != "error" || !strings.Contains(body.Detail, "toggle failed") || strings.Contains(string(resp.Body), "synthetic") {
		t.Errorf("management response=%d %s", resp.StatusCode, resp.Body)
	}
}

func TestStatusRoutePublishesUTCTimes(t *testing.T) {
	f := newFixture(t)
	local := t0.In(time.FixedZone("fixture", 5*3600+1800))
	clk := clock.NewFake(local)
	f.rt = NewRuntime(f.host, WithClock(clk), WithRunAsync(func(f func()) { f() }))
	defer f.rt.Shutdown()
	st := statefile.New()
	c := fingerprint.Classify(claudeHeaders("old"), config.Defaults().Rules()).Candidate
	st.RecordPromotion(statefile.Promotion{At: local, Provider: c.Provider, Candidate: c, NotEffectiveAt: local})
	st.Paused[c.Provider] = &statefile.Pause{At: local, Candidate: c, Reason: engine.DecisionPromotionNotEffective}
	st.LastError = "prior error"
	st.LastErrorAt = local
	if err := statefile.Save(f.state, st, local); err != nil {
		t.Fatal(err)
	}
	yaml := strings.Replace(f.pluginYAML("display-timezone: Local\n"), "promotion-cooldown: 0s", "promotion-cooldown: 1h", 1)
	if env := f.lifecycle(hostapi.MethodPluginRegister, yaml, hostapi.SchemaVersion); !env.OK {
		t.Fatal(env.Error)
	}
	f.intercept(claudeHeaders("new"))
	clk.Advance(5 * time.Minute)
	s := f.statusJSON()
	p := s.Baselines[0]
	if p.Provider != fingerprint.ProviderClaude || p.Paused == nil || p.LastPromotion == nil || len(p.Pending) != 1 || len(s.History) != 1 || s.DisplayTimezone != "Local" {
		t.Fatalf("unexpected fixture: %+v %q", p, s.DisplayTimezone)
	}
	check := func(name string, got, want time.Time) {
		t.Helper()
		if !got.Equal(want) || got.Location() != time.UTC {
			t.Errorf("%s = %s, want %s", name, got, want.UTC())
		}
	}
	check("generated", s.GeneratedAt, clk.Now())
	check("read", s.Config.ReadAt, local)
	check("saved", s.State.SavedAt, clk.Now())
	check("error", s.LastErrorAt, local)
	check("next write", p.NextWriteAfter, local.Add(time.Hour))
	check("pause", p.Paused.At, local)
	check("first seen", p.Pending[0].FirstSeen, local)
	check("last seen", p.Pending[0].LastSeen, local)
	check("promotion", p.LastPromotion.At, local)
	check("lost promotion", p.LastPromotion.NotEffectiveAt, local)
	check("history", s.History[0].At, local)
	check("lost history", s.History[0].NotEffectiveAt, local)
	f.rt.Quiesce()
	st, err := statefile.Load(f.state)
	if err != nil {
		t.Fatal(err)
	}
	if _, offset := st.LastPromotion[c.Provider].At.Zone(); offset != 5*3600+1800 {
		t.Fatal("status mutated persisted promotion time")
	}
}

func TestQuorumLabelsMatchAnonymousEvidence(t *testing.T) {
	for _, tc := range []struct {
		setting, rule, sessions, status string
		minimum                         int
	}{
		{"", "3 observations · no session minimum", "0 (optional)", "quorum met", 1},
		{"min-distinct-sessions: 2\n", "3 observations · 2 named sessions", "0 / 2", "collecting", 2},
	} {
		f := newFixture(t)
		if env := f.register("dry-run: true\n" + tc.setting); !env.OK {
			t.Fatal(env.Error)
		}
		for range 3 {
			f.intercept(claudeHeaders(""))
		}
		s := f.statusJSON()
		if s.Rules.MinDistinctSessions != tc.minimum || len(s.Baselines[0].Pending) != 1 || s.Baselines[0].Pending[0].DistinctSessions != 0 {
			t.Fatalf("raw session values: %+v", s.Rules)
		}
		page := string(f.manage("GET", mgmtPrefix+managementStatusPagePath, nil, nil).Body)
		for _, want := range []string{tc.rule, `<td class="num">` + tc.sessions + `</td>`, ">" + tc.status + "</span>"} {
			if !strings.Contains(page, want) {
				t.Errorf("minimum %d: missing %s", tc.minimum, want)
			}
		}
		f.rt.Shutdown()
	}
}
