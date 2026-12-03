// Package plugintest builds synthetic CPA hook RPCs and a configured plugin against the fake
// archive (pkg/client/clienttest), for tests only. Every value is invented.
package plugintest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/labels"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/plugin"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/protocol"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/client/clienttest"
)

// HMACKey is the synthetic HMAC key the harness configures.
const HMACKey = "synthetic-hmac-key-0123456789abcdefghijklmnop"

// Harness is a plugin configured against a fake archive.
type Harness struct {
	Srv      *clienttest.Server
	SourceID string
	Token    string
	Plugin   *plugin.Plugin
	Dir      string
	YAML     string
}

// New starts a fake archive and registers a plugin with extra YAML appended to the config.
func New(t testing.TB, host labels.Host, extra string) *Harness {
	t.Helper()
	h := &Harness{Srv: clienttest.NewServer(clienttest.Options{}), Dir: t.TempDir()}
	t.Cleanup(h.Srv.Close)
	h.SourceID, h.Token = h.Srv.AddSource("cpa-plugin", "test")
	os.Setenv("CA_TEST_SOURCE_TOKEN", h.Token)
	os.Setenv("CA_TEST_HMAC_KEY", HMACKey)
	h.YAML = fmt.Sprintf("enabled: true\npriority: 100\narchive-url: %s\nsource-token-env: CA_TEST_SOURCE_TOKEN\nhmac-key-env: CA_TEST_HMAC_KEY\ndata-dir: %s\n%s",
		h.Srv.URL, filepath.Join(h.Dir, "data"), extra)
	h.Plugin = plugin.New(host)
	if _, err := h.Plugin.Handle(protocol.MethodPluginRegister, Lifecycle(h.YAML)); err != nil {
		t.Fatalf("register: %v", err)
	}
	t.Cleanup(h.Plugin.Shutdown)
	return h
}

// Lifecycle returns a plugin.register / reconfigure body.
func Lifecycle(yaml string) []byte {
	b, _ := json.Marshal(protocol.LifecycleRequest{ConfigYAML: []byte(yaml), SchemaVersion: 10})
	return b
}

func enc(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// Meta is a synthetic Metadata map.
func Meta(path string) map[string]any {
	return map[string]any{"request_path": path, "generate": true, "reasoning_effort": "high", "service_tier": "auto", "caller_scope": strings.Repeat("c", 64)}
}

// started holds, per RequestID, when its first BeforeAuth was built since its last Complete: CPA
// sets a lifecycle's StartedAt when it creates the request's tracker, just before that before-auth.
var started sync.Map // string -> time.Time

// startedAt returns rid's lifecycle start as CPA would report it and forgets it: just before its
// first before-auth, else one second ago (a request whose before-auth no test built).
func startedAt(rid string, now time.Time) time.Time {
	if v, ok := started.LoadAndDelete(rid); ok {
		return v.(time.Time)
	}
	return now.Add(-time.Second)
}

// BeforeAuth builds request.intercept_before.
func BeforeAuth(rid, format string, body []byte, headers http.Header, meta map[string]any) []byte {
	started.LoadOrStore(rid, time.Now().UTC())
	return enc(map[string]any{"RequestID": rid, "TraceID": "trace-" + rid, "SourceFormat": format, "ToFormat": "", "Model": "model-x",
		"RequestedModel": "model-x", "Stream": false, "Headers": headers, "Body": body, "CallerScope": strings.Repeat("c", 64), "Metadata": meta,
		"host_callback_id": "cb"})
}

// AfterAuth builds request.intercept_after (body omitted).
func AfterAuth(rid string) []byte {
	m := Meta("/v1/messages")
	m["selected_auth_id"] = "auths/synthetic-user.json"
	m["selected_auth_index"] = "0123456789abcdef"
	m["canonical_session_id"] = "claude:synthetic-session"
	return enc(map[string]any{"RequestID": rid, "ToFormat": "claude", "Model": "model-x", "Body": nil, "Metadata": m,
		"Headers": map[string][]string{"Authorization": {"Bearer upstream-synthetic-secret"}}})
}

// Response builds response.intercept_after; the executed RequestHeaders carry a canary.
func Response(rid, format string, body []byte, meta map[string]any) []byte {
	return ResponseWithHeaders(rid, format, body, http.Header{"Content-Type": {"application/json"}, "Request-Id": {"req_synthetic"}}, meta)
}

// ResponseWithHeaders is Response with the given ResponseHeaders.
func ResponseWithHeaders(rid, format string, body []byte, headers http.Header, meta map[string]any) []byte {
	return enc(map[string]any{"RequestID": rid, "SourceFormat": format, "Model": "model-x", "RequestedModel": "model-x", "Stream": false,
		"RequestHeaders":  map[string][]string{"X-Api-Key": {"upstream-request-header-canary"}},
		"ResponseHeaders": headers,
		"OriginalRequest": []byte("{}"), "RequestBody": []byte("{}"), "Body": body, "StatusCode": 200, "Metadata": meta})
}

// ModelList builds the response hook call of a model-list GET as CPA before v8.0.70 sends it
// (Metadata null).
func ModelList(rid string) []byte { return ModelDirectory(rid, nil) }

// ModelDirectory builds the response hook call of a model-list or model-detail GET with the given
// Metadata; CPA v8.0.70 and later send the caller's identity (see CallerIdentity).
func ModelDirectory(rid string, meta map[string]any) []byte {
	return enc(map[string]any{"RequestID": rid, "SourceFormat": "openai", "Model": "", "RequestedModel": "", "Stream": false,
		"RequestHeaders":  map[string][]string{"Authorization": {"Bearer upstream-request-header-canary"}},
		"ResponseHeaders": map[string][]string{"Content-Type": {"application/json; charset=utf-8"}},
		"OriginalRequest": nil, "RequestBody": nil, "Body": []byte(`{"object":"list","data":[]}`), "StatusCode": 200, "Metadata": meta})
}

// ModelDirectoryComplete builds the request.complete call of a model-list or model-detail GET.
func ModelDirectoryComplete(rid, outcome string, status int, meta map[string]any) []byte {
	now := time.Now().UTC()
	return enc(map[string]any{"RequestID": rid, "TraceID": "trace-" + rid, "SourceFormat": "openai", "Model": "", "RequestedModel": "",
		"Stream": false, "Outcome": outcome, "StatusCode": status, "StartedAt": now.Add(-time.Millisecond), "CompletedAt": now, "Metadata": meta})
}

// CallerIdentity is the Metadata CPA v8.0.70 and later give a model-directory call of an
// authenticated caller.
func CallerIdentity() map[string]any {
	return map[string]any{"caller_scope": strings.Repeat("c", 64), "access_provider": "config-inline",
		"frontend_auth_metadata": map[string]any{"name": "synthetic"}}
}

// Chunk builds response.intercept_stream_chunk (index -1 is header-init).
func Chunk(rid, format string, index int, body []byte, meta map[string]any) []byte {
	m := map[string]any{"RequestID": rid, "SourceFormat": format, "Model": "model-x", "RequestedModel": "model-x", "ChunkIndex": index,
		"RequestHeaders": map[string][]string{"Authorization": {"Bearer upstream-request-header-canary"}}, "Metadata": meta}
	if index < 0 {
		m["ResponseHeaders"] = map[string][]string{"Content-Type": {"text/event-stream"}}
		m["OriginalRequest"], m["RequestBody"] = []byte("{}"), []byte("{}")
	} else {
		m["Body"] = body
	}
	return enc(m)
}

// Complete builds request.complete.
func Complete(rid, outcome string, meta map[string]any) []byte {
	return CompleteStatus(rid, outcome, 200, "", meta)
}

// CompleteStatus builds request.complete with an explicit status code and error text. StartedAt is
// just before the RequestID's first BeforeAuth built since its last Complete (startedAt).
func CompleteStatus(rid, outcome string, status int, errText string, meta map[string]any) []byte {
	now := time.Now().UTC()
	return enc(map[string]any{"RequestID": rid, "TraceID": "trace-" + rid, "SourceFormat": "claude", "Model": "model-x", "RequestedModel": "model-x",
		"Stream": false, "Outcome": outcome, "StatusCode": status, "Error": errText, "StartedAt": startedAt(rid, now), "CompletedAt": now, "Metadata": meta})
}

// Usage builds usage.handle; apiKey and source are the secret fields.
func Usage(urid, apiKey, source string, failureBody string) []byte {
	return enc(map[string]any{"RequestID": urid, "TraceID": "trace", "Provider": "claude", "BaseURL": "https://api.invalid/v1?key=q",
		"ExecutorType": "claude", "Model": "model-x", "APIKey": apiKey, "IsNativeKey": true, "AccessProvider": "config-inline",
		"AuthID": "auths/synthetic-user.json", "AuthIndex": "0123456789abcdef", "AuthType": "oauth", "Source": source,
		"Generate": true, "Stream": false, "RequestedAt": time.Now().UTC(), "Latency": int64(time.Second), "TTFT": int64(time.Millisecond),
		"Failed": failureBody != "", "Failure": map[string]any{"StatusCode": 500, "Body": failureBody},
		"Detail": map[string]any{"InputTokens": 10, "OutputTokens": 5, "TotalTokens": 15}, "ResponseHeaders": map[string][]string{"Retry-After": {"1"}}})
}

// ClaudeBody is a synthetic Claude Messages request.
func ClaudeBody(text string) []byte {
	return enc(map[string]any{"model": "model-x", "max_tokens": 16, "system": "synthetic system prompt",
		"messages": []any{map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": text}}}}})
}

// WaitFor polls cond for up to 15 s.
func WaitFor(t testing.TB, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timeout waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// ProgressStall is how long WaitForProgress waits without progress; ProgressCap bounds the
// whole wait.
var ProgressStall, ProgressCap = 15 * time.Second, 5 * time.Minute

// WaitForProgress polls cond while progress keeps changing. It fails once progress has stood
// still for ProgressStall, or after ProgressCap in total. Use it for waits whose length scales
// with a backlog (an outbox drain after a flood): a slow or constrained machine takes longer
// but still advances, which a fixed WaitFor bound would report as a hang.
func WaitForProgress(t testing.TB, what string, cond func() bool, progress func() int64) {
	t.Helper()
	start := time.Now()
	last, lastAt := progress(), start
	for !cond() {
		now := time.Now()
		if p := progress(); p != last {
			last, lastAt = p, now
		}
		if now.Sub(lastAt) > ProgressStall {
			t.Fatalf("timeout waiting for %s: no progress for %v", what, ProgressStall)
		}
		if now.Sub(start) > ProgressCap {
			t.Fatalf("timeout waiting for %s: still progressing after %v", what, ProgressCap)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
