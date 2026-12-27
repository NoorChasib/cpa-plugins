package plugin_test

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/capture"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/plugin"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/plugin/plugintest"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/protocol"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/safego"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/fingerprint"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/wire"
)

func mgmt(t *testing.T, p *plugin.Plugin, method, path, query string) protocol.ManagementResponse {
	t.Helper()
	q := map[string][]string{}
	for _, kv := range strings.Split(query, "&") {
		if k, v, ok := strings.Cut(kv, "="); ok {
			q[k] = append(q[k], v)
		}
	}
	raw, _ := json.Marshal(map[string]any{"Method": method, "Path": path, "Query": q,
		"Headers": map[string][]string{"Authorization": {"Bearer management-key-canary"}}, "Body": nil})
	r, err := p.Handle(protocol.MethodManagementHandle, raw)
	if err != nil {
		t.Fatal(err)
	}
	return r.(protocol.ManagementResponse)
}

func statusJSON(t *testing.T, p *plugin.Plugin) map[string]any {
	r := mgmt(t, p, http.MethodGet, "/v0/management/plugins/chat-archive/status", "")
	if r.StatusCode != 200 {
		t.Fatalf("status %d %s", r.StatusCode, r.Body)
	}
	var m map[string]any
	json.Unmarshal(r.Body, &m)
	return m
}

func randomToken(prefix string, n int) string {
	b := make([]byte, n)
	rand.Read(b)
	const al = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	for i := range b {
		b[i] = al[int(b[i])%len(al)]
	}
	return prefix + string(b)
}

func TestRegistrationReconfigureQuiesce(t *testing.T) {
	h := plugintest.New(t, nil, "")
	p := h.Plugin
	reg, err := p.Handle(protocol.MethodPluginReconfigure, plugintest.Lifecycle(h.YAML))
	if err != nil {
		t.Fatal(err)
	}
	r := reg.(protocol.Registration)
	if r.SchemaVersion != 7 || r.Metadata.Name != "Chat Archive" || !r.Capabilities.RequestInterceptorOmitBodyAfter || !r.Capabilities.UsagePlugin {
		t.Fatalf("registration = %+v", r)
	}
	ob1, _, _ := p.Runtime()
	// Identical config: idempotent, same runtime.
	p.Handle(protocol.MethodPluginReconfigure, plugintest.Lifecycle(h.YAML))
	if ob2, _, _ := p.Runtime(); ob2 != ob1 {
		t.Fatal("identical reconfigure restarted")
	}
	// Changed config: stop and start.
	p.Handle(protocol.MethodPluginReconfigure, plugintest.Lifecycle(h.YAML+"workers: 1\n"))
	ob3, _, _ := p.Runtime()
	if ob3 == nil || ob3 == ob1 {
		t.Fatal("changed reconfigure did not restart")
	}
	// Quiesce then reconfigure (rollback) restarts cleanly.
	p.Handle(protocol.MethodPluginQuiesce, nil)
	if ob, _, _ := p.Runtime(); ob != nil {
		t.Fatal("quiesce left the runtime running")
	}
	if st, _ := p.State(); st != plugin.StateStopped {
		t.Fatalf("state after quiesce = %s", st)
	}
	if out := p.Hook(protocol.MethodRequestInterceptBefore, plugintest.BeforeAuth("q1", "claude", plugintest.ClaudeBody("x"), http.Header{"X-Archive-Machine": {"m"}}, nil)); !strings.Contains(string(out), "X-Archive-Machine") {
		t.Fatalf("quiesced hook did not clear X-Archive-*: %s", out)
	}
	p.Handle(protocol.MethodPluginReconfigure, plugintest.Lifecycle(h.YAML+"workers: 1\n"))
	if st, _ := p.State(); st != plugin.StateRunning {
		t.Fatalf("state after rollback = %s", st)
	}
	// Bad config: error names the key, never the value.
	if _, err := p.Handle(protocol.MethodPluginReconfigure, plugintest.Lifecycle(h.YAML+"workers: 99\n")); err == nil || !strings.Contains(err.Error(), "workers") || strings.Contains(err.Error(), "99") {
		t.Fatalf("bad config err = %v", err)
	}
	if _, err := p.Handle(protocol.MethodPluginRegister, []byte(`{"config_yaml":"","schema_version":6}`)); err == nil {
		t.Fatal("schema 6 accepted")
	}
}

// A group-readable data directory makes the next hardened open fail.
func refuseOutboxOpen(t *testing.T, h *plugintest.Harness) (*plugin.Plugin, string) {
	t.Helper()
	p := h.Plugin
	data := filepath.Join(h.Dir, "data")
	if _, err := p.Handle(protocol.MethodPluginQuiesce, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(data, 0o755); err != nil {
		t.Fatal(err)
	}
	return p, data
}

// TestOutboxOpenRetriedInBackground: a failed outbox open leaves the plugin storage_unavailable
// (hooks pass through) and a background loop retries it, so capture comes back without a config
// change. A lifecycle call during the retry cancels it without blocking.
func TestOutboxOpenRetriedInBackground(t *testing.T) {
	setVar(t, &plugin.OpenRetryMin, 20*time.Millisecond)
	h := plugintest.New(t, nil, "")
	p, data := refuseOutboxOpen(t, h)
	start := time.Now()
	if _, err := p.Handle(protocol.MethodPluginReconfigure, plugintest.Lifecycle(h.YAML)); err != nil {
		t.Fatal(err)
	}
	if st, why := p.State(); st != plugin.StateUnavailable || why != "outbox_unavailable" {
		t.Fatalf("state %s %s", st, why)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("lifecycle call took %v", time.Since(start))
	}
	// An identical reconfigure while the retry runs is idempotent and returns at once; a changed
	// one cancels the retry and starts a new one without deadlock.
	first := p.OpenRetryDone()
	if first == nil {
		t.Fatal("no background retry")
	}
	start = time.Now()
	if _, err := p.Handle(protocol.MethodPluginReconfigure, plugintest.Lifecycle(h.YAML)); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 500*time.Millisecond {
		t.Fatalf("identical reconfigure during the retry took %v", time.Since(start))
	}
	if p.OpenRetryDone() != first {
		t.Fatal("identical config replaced the retry")
	}
	if _, err := p.Handle(protocol.MethodPluginReconfigure, plugintest.Lifecycle(h.YAML+"workers: 1\n")); err != nil {
		t.Fatal(err)
	}
	if next := p.OpenRetryDone(); next == nil || next == first {
		t.Fatal("changed config did not replace the retry")
	}
	select {
	case <-first:
	default:
		t.Fatal("previous retry still running")
	}
	if st, _ := p.State(); st != plugin.StateUnavailable {
		t.Fatalf("state while the directory is refused = %s", st)
	}
	if err := os.Chmod(data, 0o700); err != nil {
		t.Fatal(err)
	}
	plugintest.WaitFor(t, "background open", func() bool { st, _ := p.State(); return st == plugin.StateRunning })
	if got := statusJSON(t, p)["config"].(map[string]any)["workers"]; got != float64(1) {
		t.Fatalf("recovered workers=%v", got)
	}
	p.Hook(protocol.MethodRequestInterceptBefore, plugintest.BeforeAuth("retry-1", "claude", plugintest.ClaudeBody("x"), nil, nil))
	plugintest.WaitFor(t, "capture after the retry", func() bool { return len(h.Srv.Envelopes(h.SourceID)) >= 1 })
	// Shutdown during a retry cancels it (t.Cleanup runs Shutdown; a leaked loop would race).
	if _, err := p.Handle(protocol.MethodPluginQuiesce, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(data, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Handle(protocol.MethodPluginReconfigure, plugintest.Lifecycle(h.YAML)); err != nil {
		t.Fatal(err)
	}
	stopping := p.OpenRetryDone()
	if stopping == nil {
		t.Fatal("no pending retry at shutdown")
	}
	p.Shutdown()
	if err := os.Chmod(data, 0o700); err != nil {
		t.Fatal(err)
	}
	select {
	case <-stopping:
	default:
		t.Fatal("shutdown returned with a pending retry")
	}
	if ob, _, _ := p.Runtime(); ob != nil {
		t.Fatal("a cancelled retry started the runtime")
	}
}

func TestUnconfiguredPassThrough(t *testing.T) {
	p := plugin.New(nil)
	defer p.Shutdown()
	if _, err := p.Handle(protocol.MethodPluginRegister, plugintest.Lifecycle("enabled: true\nstore:\n  source: x\n")); err != nil {
		t.Fatal(err)
	}
	if st, why := p.State(); st != plugin.StateUnconfigured || why != "archive_url_missing" {
		t.Fatalf("state %s %s", st, why)
	}
	out := p.Hook(protocol.MethodRequestInterceptBefore, plugintest.BeforeAuth("r", "claude", []byte("{}"), http.Header{"X-Archive-Canary": {"n"}}, nil))
	var env protocol.Envelope
	json.Unmarshal(out, &env)
	if !env.OK || !strings.Contains(string(env.Result), `"ClearHeaders":["X-Archive-Canary"]`) {
		t.Fatalf("unconfigured hook = %s", out)
	}
}

func TestEndToEndCaptureMasksSecrets(t *testing.T) {
	h := plugintest.New(t, nil, "")
	p := h.Plugin
	ghp := randomToken("ghp_", 36)
	clientKey := randomToken("sk-cpa-", 40)
	marker := "ordinary-marker-" + hex.EncodeToString([]byte("zeta"))
	hdr := http.Header{"X-Archive-Machine": {"vps-synthetic"}, "Authorization": {"Bearer " + clientKey}, "Anthropic-Version": {"2023-06-01"},
		"X-Claude-Code-Session-Id": {"sess-1"}, "Content-Type": {"application/json"}}
	out := p.Hook(protocol.MethodRequestInterceptBefore, plugintest.BeforeAuth("rid-1", "claude", plugintest.ClaudeBody("token "+ghp+" "+marker), hdr, plugintest.Meta("/v1/messages")))
	if !strings.Contains(string(out), "X-Archive-Machine") {
		t.Fatalf("ClearHeaders missing: %s", out)
	}
	p.Hook(protocol.MethodRequestInterceptAfter, plugintest.AfterAuth("rid-1"))
	resp := []byte(`{"id":"msg_synthetic","type":"message","role":"assistant","content":[{"type":"text","text":"reply ` + marker + `"}],"usage":{"input_tokens":1}}`)
	p.Hook(protocol.MethodResponseInterceptAfter, plugintest.Response("rid-1", "claude", resp, plugintest.Meta("/v1/messages")))
	p.Hook(protocol.MethodRequestComplete, plugintest.Complete("rid-1", "succeeded", plugintest.Meta("/v1/messages")))
	p.Hook(protocol.MethodUsageHandle, plugintest.Usage("usage-1", clientKey, "user@example.invalid", "upstream said "+ghp))
	plugintest.WaitFor(t, "five envelopes", func() bool { return len(h.Srv.Envelopes(h.SourceID)) >= 5 })
	kinds := map[wire.Kind]wire.Envelope{}
	for _, r := range h.Srv.Envelopes(h.SourceID) {
		if r.Status != wire.StatusOK {
			t.Fatalf("envelope %s got %s/%s", r.Envelope.Key, r.Status, r.Reason)
		}
		kinds[r.Envelope.Kind] = r.Envelope
	}
	for _, k := range []wire.Kind{wire.KindExchangeBegin, wire.KindExchangeAttempt, wire.KindExchangeResponse, wire.KindExchangeDone, wire.KindUsage} {
		if _, ok := kinds[k]; !ok {
			t.Fatalf("missing %s", k)
		}
	}
	var begin wire.ExchangeBegin
	json.Unmarshal(kinds[wire.KindExchangeBegin].Body, &begin)
	if begin.Hints.Machine != "vps-synthetic" || begin.CallerFP != strings.Repeat("c", 64) || begin.Body.N == 0 || begin.Kind != "chat" {
		t.Fatalf("begin = %+v", begin)
	}
	var comp wire.ExchangeCompletion
	json.Unmarshal(kinds[wire.KindExchangeDone].Body, &comp)
	if !comp.BeginWritten || comp.Responses != 1 || comp.HookMicros["before_auth"] == 0 {
		t.Fatalf("completion = %+v", comp)
	}
	var ua wire.UsageAttempt
	json.Unmarshal(kinds[wire.KindUsage].Body, &ua)
	if ua.CallerFP != fingerprint.CallerScope(clientKey) || ua.AccountFP != fingerprint.HMAC("k1", []byte(plugintest.HMACKey), "claude", "user@example.invalid") ||
		ua.SourceKind != "hashed" || ua.FailureBody == nil || strings.Contains(ua.BaseURL, "key=") {
		t.Fatalf("usage = %+v", ua)
	}
	var all strings.Builder
	for _, b := range h.Srv.RequestBodies() {
		all.Write(b)
	}
	for _, r := range h.Srv.Envelopes(h.SourceID) {
		all.Write(r.Raw)
	}
	// Outbox side: decompressed pieces and the raw database files.
	ob, _, _ := p.Runtime()
	var local strings.Builder
	for _, r := range h.Srv.Envelopes(h.SourceID) {
		for _, ref := range r.Envelope.Refs {
			_, _, raw, err := ob.Piece(t.Context(), ref)
			if err != nil {
				t.Fatalf("read retained piece: %v", err)
			}
			local.Write(raw)
		}
	}
	if !strings.Contains(local.String(), marker) || !strings.Contains(local.String(), "token [masked:") {
		t.Fatal("local piece scan did not see both the marker and masked text")
	}
	all.WriteString(local.String())
	for _, suffix := range []string{"", "-wal"} {
		b, err := os.ReadFile(ob.Path() + suffix)
		if suffix == "-wal" && os.IsNotExist(err) {
			continue
		}
		if err != nil {
			t.Fatalf("read local database: %v", err)
		}
		all.Write(b)
	}
	blob := all.String()
	for _, secret := range []string{ghp, clientKey, "upstream-request-header-canary", "upstream-synthetic-secret", "auths/synthetic-user.json", "user@example.invalid"} {
		for _, form := range []string{secret, base64.StdEncoding.EncodeToString([]byte(secret))} {
			if strings.Contains(blob, form) {
				t.Errorf("secret reached the archive (%d bytes)", len(secret))
			}
		}
	}
	// Ordinary markers reach the archive (in pieces), and a placeholder sits where the secret was.
	if !piecesContain(h, marker) {
		t.Fatal("ordinary marker missing from uploaded pieces")
	}
	if !piecesContain(h, "token [masked:") {
		t.Fatal("mask placeholder missing where the secret was")
	}
	st, _ := json.Marshal(statusJSON(t, p))
	for _, s := range []string{ghp, clientKey, marker, "management-key-canary", h.Token, plugintest.HMACKey} {
		if strings.Contains(string(st), s) {
			t.Fatal("status leaks a secret or content")
		}
	}
}

func piecesContain(h *plugintest.Harness, s string) bool {
	for _, r := range h.Srv.Envelopes(h.SourceID) {
		for _, ref := range r.Envelope.Refs {
			if _, raw, ok := h.Srv.Piece(ref); ok && strings.Contains(string(raw), s) {
				return true
			}
		}
	}
	return false
}

func TestStatusNeverTouchesSQLite(t *testing.T) {
	setVar(t, &plugin.SnapshotEvery, time.Hour)
	h := plugintest.New(t, nil, "")
	ob, _, _ := h.Plugin.Runtime()
	time.Sleep(50 * time.Millisecond)
	before := ob.StatsCalls.Load()
	for i := 0; i < 50; i++ {
		statusJSON(t, h.Plugin)
	}
	if after := ob.StatsCalls.Load(); after != before {
		t.Fatalf("status route ran %d SQLite stats queries", after-before)
	}
	if r := mgmt(t, h.Plugin, http.MethodGet, "/v0/management/plugins/chat-archive/status", "x=1"); r.StatusCode != 400 {
		t.Fatalf("status with query = %d", r.StatusCode)
	}
	if r := mgmt(t, h.Plugin, http.MethodGet, "/v0/resource/plugins/chat-archive/status", ""); r.StatusCode != 200 || !strings.Contains(r.Headers.Get("Content-Security-Policy"), "sha256-") {
		t.Fatalf("resource = %d %v", r.StatusCode, r.Headers)
	}
	for _, path := range []string{"/v0/management/plugins/chat-archive/config", "/v0/management/plugins/chat-archive/enabled"} {
		if r := mgmt(t, h.Plugin, http.MethodGet, path, ""); r.StatusCode != 404 {
			t.Fatalf("%s = %d", path, r.StatusCode)
		}
	}
}

func TestRequeueReturns202AndRequeues(t *testing.T) {
	setVar(t, &plugin.SnapshotEvery, 50*time.Millisecond)
	h := plugintest.New(t, nil, "")
	p := h.Plugin
	key := wire.ExchangeAttemptKey("rq-1", 1)
	h.Srv.RejectKey(key, wire.ReasonMaskViolation)
	p.Hook(protocol.MethodRequestInterceptBefore, plugintest.BeforeAuth("rq-1", "claude", plugintest.ClaudeBody("x"), nil, nil))
	p.Hook(protocol.MethodRequestInterceptAfter, plugintest.AfterAuth("rq-1"))
	ob, _, _ := p.Runtime()
	plugintest.WaitFor(t, "dead letter", func() bool {
		d, _ := ob.DeadLetters(context.Background(), "mask_violation", 0, ob.Meta().NextSeq, 10)
		return len(d) == 1
	})
	for _, q := range []string{"", "reason=nope", "reason=mask_violation&remask=2", "reason=mask_violation&full=1", "reason=mask_violation&extra=1"} {
		if r := mgmt(t, p, http.MethodPost, "/v0/management/plugins/chat-archive/requeue", q); r.StatusCode != 400 {
			t.Fatalf("query %q = %d", q, r.StatusCode)
		}
	}
	h.Srv.AcceptKey(key)
	start := time.Now()
	r := mgmt(t, p, http.MethodPost, "/v0/management/plugins/chat-archive/requeue", "reason=mask_violation&remask=1")
	if r.StatusCode != 202 || !strings.Contains(string(r.Body), `"job":"rq-`) || time.Since(start) > 100*time.Millisecond {
		t.Fatalf("requeue = %d %s in %v", r.StatusCode, r.Body, time.Since(start))
	}
	var accepted struct {
		Job string `json:"job"`
	}
	if err := json.Unmarshal(r.Body, &accepted); err != nil || accepted.Job == "" {
		t.Fatalf("job response %q: %v", r.Body, err)
	}
	plugintest.WaitFor(t, "requeued envelope accepted", func() bool {
		for _, e := range h.Srv.Envelopes(h.SourceID) {
			if e.Envelope.Key == key && e.Status == wire.StatusOK {
				return true
			}
		}
		return false
	})
	plugintest.WaitFor(t, "accepted job completed", func() bool {
		for _, raw := range statusJSON(t, p)["requeue_jobs"].([]any) {
			j := raw.(map[string]any)
			if j["id"] == accepted.Job {
				return j["state"] == "done" && j["requeued"] == float64(1)
			}
		}
		return false
	})
}

func TestForcedPanicInEachGoroutine(t *testing.T) {
	setVar(t, &safego.MinBackoff, 5*time.Millisecond)
	names := []string{"worker", "stream", "writer", "uploader", "heartbeat", "media_fetch", "maintenance", "labels", "push_alert", "drop_save"}
	for _, n := range names {
		safego.Inject(n, 1)
	}
	h := plugintest.New(t, nil, "")
	p := h.Plugin
	plugintest.WaitFor(t, "every goroutine panicked once", func() bool {
		got := p.Engine().Stats.Panics()
		for _, n := range names {
			if got[n] > 1 {
				t.Fatalf("recovered %d injections for %s, want one", got[n], n)
			}
			if got[n] == 0 {
				return false
			}
		}
		return true
	})
	st := statusJSON(t, p)
	faults, _ := json.Marshal(st["faults"])
	panics, _ := json.Marshal(st["recovered_panics"])
	types, _ := json.Marshal(st["recovered_panic_types"])
	if !strings.Contains(string(faults), "recovered_panic") || strings.Contains(string(panics), "InjectedPanic") ||
		!strings.Contains(string(types), `"worker":"safego.InjectedPanic"`) {
		t.Fatalf("faults %s panics %s types %s", faults, panics, types)
	}
	// Still capturing after the restarts.
	p.Hook(protocol.MethodRequestInterceptBefore, plugintest.BeforeAuth("after-panic", "claude", plugintest.ClaudeBody("x"), nil, nil))
	plugintest.WaitFor(t, "capture after panics", func() bool { return len(h.Srv.Envelopes(h.SourceID)) >= 1 })
}

// TestStreamSpanningRestart: a stream whose chunks straddle an in-place restart (changed
// reconfigure) or a stream-goroutine panic restart still gets its completion written, and no
// reservation stays held while the runtime runs again.
func TestStreamSpanningRestart(t *testing.T) {
	setVar(t, &safego.MinBackoff, 5*time.Millisecond)
	setStopDrain(t, 50*time.Millisecond) // the stream stays open across each restart
	// No stream evidence spans a restart, so each canceled completion below is held until its
	// segment's owner settles (capture.OwnerSettle, checked on the sequencer tick).
	setVar(t, &capture.OwnerSettle, 50*time.Millisecond)
	setVar(t, &capture.SweepInterval, 20*time.Millisecond)
	h := plugintest.New(t, nil, "")
	p := h.Plugin
	e := p.Engine()
	meta := plugintest.Meta("/v1/messages")
	delta := func(s string) []byte {
		return []byte(`event: content_block_delta` + "\n" + `data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"` + s + `"}}` + "\n\n")
	}
	completed := func(rid string) bool {
		for _, r := range h.Srv.Envelopes(h.SourceID) {
			if r.Envelope.Key == wire.ExchangeCompletionKey(rid) {
				return true
			}
		}
		return false
	}
	for i, restart := range []func(){
		func() { p.Handle(protocol.MethodPluginReconfigure, plugintest.Lifecycle(h.YAML+"workers: 1\n")) },
		func() {
			p.Handle(protocol.MethodPluginQuiesce, nil)
			p.Handle(protocol.MethodPluginReconfigure, plugintest.Lifecycle(h.YAML))
		},
		func() {
			safego.Inject("stream", 1)
			// The next stream item makes the goroutine reach its checkpoint and panic.
			p.Hook(protocol.MethodResponseInterceptStreamChunk, plugintest.Chunk("nudge", "claude", -1, nil, meta))
			plugintest.WaitFor(t, "stream goroutine panic", func() bool { return e.Stats.Panics()["stream"] > 0 })
		},
	} {
		rid := "span-" + string(rune('a'+i))
		p.Hook(protocol.MethodRequestInterceptBefore, plugintest.BeforeAuth(rid, "claude", plugintest.ClaudeBody("x"), nil, meta))
		p.Hook(protocol.MethodResponseInterceptStreamChunk, plugintest.Chunk(rid, "claude", -1, nil, meta))
		p.Hook(protocol.MethodResponseInterceptStreamChunk, plugintest.Chunk(rid, "claude", 0, delta("before"), meta))
		time.Sleep(50 * time.Millisecond) // processed by the current stream goroutine
		restart()
		p.Hook(protocol.MethodResponseInterceptStreamChunk, plugintest.Chunk(rid, "claude", 1, delta("after"), meta))
		p.Hook(protocol.MethodRequestComplete, plugintest.Complete(rid, "canceled", meta))
		plugintest.WaitFor(t, "completion of "+rid, func() bool { return completed(rid) })
	}
	p.Hook(protocol.MethodRequestComplete, plugintest.Complete("nudge", "canceled", meta))
	plugintest.WaitFor(t, "pool released while running", func() bool { return e.Pool.Used() == 0 && e.Pool.StreamUsed() == 0 })
	if st, _ := p.State(); st != plugin.StateRunning {
		t.Fatalf("state = %s", st)
	}
}

func TestModelListIgnored(t *testing.T) {
	h := plugintest.New(t, nil, "")
	h.Plugin.Hook(protocol.MethodResponseInterceptAfter, plugintest.ModelList("ml-1"))
	h.Plugin.Hook(protocol.MethodRequestComplete, []byte(`{"RequestID":"ml-1","Model":"","Metadata":null,"Outcome":"succeeded"}`))
	if n := h.Plugin.Engine().Stats.Other()["ignored_model_list"]; n != 2 {
		t.Fatalf("ignored_model_list = %d", n)
	}
	if h.Plugin.Engine().Entries() != 0 {
		t.Fatal("model list left state")
	}
}

// CPA v8.0.70 and later give model-directory calls the caller's identity as Metadata. Lists and
// details stay unarchived, while an execution that reaches the plugin without a begin (its
// before-auth went to an earlier instance, for example) carries requested_model and is still
// archived.
func TestModelDirectoryWithCallerIdentityIgnored(t *testing.T) {
	h := plugintest.New(t, nil, "")
	p := h.Plugin
	ident := plugintest.CallerIdentity()
	p.Hook(protocol.MethodResponseInterceptAfter, plugintest.ModelDirectory("ml-2", ident))
	p.Hook(protocol.MethodRequestComplete, plugintest.ModelDirectoryComplete("ml-2", "succeeded", 200, ident))
	p.Hook(protocol.MethodResponseInterceptAfter, plugintest.ModelDirectory("md-404", ident))
	p.Hook(protocol.MethodRequestComplete, plugintest.ModelDirectoryComplete("md-404", "failed", 404, ident))
	meta := map[string]any{"requested_model": "model-x", "model_execution_source": "internal"}
	p.Hook(protocol.MethodRequestInterceptAfter, plugintest.AfterAuth("ex-1"))
	p.Hook(protocol.MethodResponseInterceptAfter, plugintest.Response("ex-1", "claude", []byte(`{"id":"msg_synthetic","type":"message","role":"assistant","content":[]}`), meta))
	p.Hook(protocol.MethodRequestComplete, plugintest.Complete("ex-1", "succeeded", meta))
	plugintest.WaitFor(t, "begin-less execution completion", func() bool {
		for _, r := range h.Srv.Envelopes(h.SourceID) {
			if r.Envelope.Key == wire.ExchangeCompletionKey("ex-1") {
				return true
			}
		}
		return false
	})
	var comp wire.ExchangeCompletion
	for _, r := range h.Srv.Envelopes(h.SourceID) {
		if strings.Contains(r.Envelope.Key, "/ml-2/") || strings.Contains(r.Envelope.Key, "/md-404/") {
			t.Fatalf("model directory archived: %s", r.Envelope.Key)
		}
		if r.Envelope.Key == wire.ExchangeCompletionKey("ex-1") {
			json.Unmarshal(r.Envelope.Body, &comp)
		}
	}
	if comp.BeginWritten || comp.Responses != 1 {
		t.Fatalf("begin-less execution completion = %+v", comp)
	}
	if n := p.Engine().Stats.Other()["ignored_model_list"]; n != 4 {
		t.Fatalf("ignored_model_list = %d", n)
	}
	if n := p.Engine().Entries(); n != 0 {
		t.Fatalf("entries left = %d", n)
	}
}

func TestHeartbeatReachesArchive(t *testing.T) {
	h := plugintest.New(t, nil, "")
	h.Plugin.Shutdown()
	hbs := h.Srv.Heartbeats(h.SourceID)
	if len(hbs) == 0 {
		t.Fatal("no heartbeat")
	}
	last := hbs[len(hbs)-1]
	if last.Component != "cpa-plugin" || last.State != "stopping" || last.MaskVersion != "mask/v1" || last.HostVersion != "schema:10" || last.OutboxID == "" {
		t.Fatalf("heartbeat = %+v", last)
	}
	b, _ := json.Marshal(hbs)
	if strings.Contains(string(b), h.Token) || strings.Contains(string(b), plugintest.HMACKey) {
		t.Fatal("heartbeat leaks a secret")
	}
}

// TestDropsReachArchiveAfterLostFinalHeartbeat: drops counted after the last heartbeat that reached
// the archive (here the final one at shutdown fails) are reported by the next plugin instance on the
// same data directory, in a heartbeat under the stopped instance's boot_id.
func TestDropsReachArchiveAfterLostFinalHeartbeat(t *testing.T) {
	h := plugintest.New(t, nil, "")
	bootA, _ := statusJSON(t, h.Plugin)["boot_id"].(string)
	plugintest.WaitFor(t, "first heartbeat", func() bool { return len(h.Srv.Heartbeats(h.SourceID)) >= 1 })
	st := h.Plugin.Engine().Stats
	st.Drop("parse_error")
	st.Drop("parse_error")
	st.Drop("stopped")
	h.Srv.FailNext("POST "+wire.PathHeartbeat, 503, 0)
	h.Plugin.Shutdown()
	for _, hb := range h.Srv.Heartbeats(h.SourceID) {
		if hb.Dropped["parse_error"] != 0 {
			t.Fatalf("drops reached the archive before the restart: %+v", hb.Dropped)
		}
	}

	next := plugin.New(nil)
	if _, err := next.Handle(protocol.MethodPluginRegister, plugintest.Lifecycle(h.YAML)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(next.Shutdown)
	bootB, _ := statusJSON(t, next)["boot_id"].(string)
	if bootA == "" || bootB == "" || bootA == bootB {
		t.Fatalf("boot ids %q %q", bootA, bootB)
	}
	plugintest.WaitFor(t, "recovered heartbeat", func() bool {
		for _, hb := range h.Srv.Heartbeats(h.SourceID) {
			if hb.BootID == bootA && hb.State == "recovered" {
				return hb.Dropped["parse_error"] == 2 && hb.Dropped["stopped"] == 1 && hb.Component == "cpa-plugin" && hb.Version == plugin.Version
			}
		}
		return false
	})
}
