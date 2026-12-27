//go:build cgo

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/hooks"
	pluginimpl "github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/plugin"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/plugin/plugintest"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/protocol"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/uploader"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/wire"
)

type stubPlugin struct {
	hook     func(string, []byte) []byte
	handle   func(string, []byte) (any, error)
	shutdown func()
	panics   []string
}

func (s *stubPlugin) Hook(m string, raw []byte) []byte         { return s.hook(m, raw) }
func (s *stubPlugin) HookPanicked(m, typ string)               { s.panics = append(s.panics, m+":"+typ) }
func (s *stubPlugin) Handle(m string, raw []byte) (any, error) { return s.handle(m, raw) }
func (s *stubPlugin) Shutdown() {
	if s.shutdown != nil {
		s.shutdown()
	}
}

func install(p nativePlugin) {
	globalMu.Lock()
	globalPlugin = p
	globalMu.Unlock()
}

func TestHookPanicStillReturnsOK(t *testing.T) {
	s := &stubPlugin{hook: func(string, []byte) []byte { panic("secret-payload-canary") },
		handle: func(string, []byte) (any, error) { panic("secret-payload-canary") }}
	install(s)
	defer shutdownNative()
	for _, m := range []string{protocol.MethodRequestInterceptBefore, protocol.MethodRequestInterceptAfter, protocol.MethodResponseInterceptAfter,
		protocol.MethodResponseInterceptStreamChunk, protocol.MethodRequestComplete, protocol.MethodUsageHandle} {
		out, rc := handleCall(m, []byte(`{}`))
		if rc != 0 || string(out) != string(hooks.OK) {
			t.Fatalf("%s: rc %d out %s", m, rc, out)
		}
	}
	if len(s.panics) != 6 || !strings.HasSuffix(s.panics[0], ":string") || strings.Contains(strings.Join(s.panics, ","), "canary") {
		t.Fatalf("panics recorded = %v", s.panics)
	}
	out, rc := handleCall(protocol.MethodManagementHandle, []byte(`{}`))
	if rc != 1 || strings.Contains(string(out), "canary") || !strings.Contains(string(out), "plugin_panic") {
		t.Fatalf("management panic = %d %s", rc, out)
	}
}

type failedRecorder struct{ *stubPlugin }

func (failedRecorder) HookPanicked(string, string) { panic("recorder failed") }

func TestPanicReportingCannotReplaceGuardedResults(t *testing.T) {
	p := failedRecorder{&stubPlugin{
		hook:   func(string, []byte) []byte { panic("hook failed") },
		handle: func(string, []byte) (any, error) { panic("handler failed") },
	}}
	if got := hookGuarded(p, "hook", nil); string(got) != string(hooks.OK) {
		t.Fatal("hook fallback was lost")
	}
	if got, err := handleGuarded(p, "management", nil); got != nil || err != errPluginPanic {
		t.Fatal("management fallback was lost")
	}
}

func TestErrorsDoNotEchoPayload(t *testing.T) {
	install(&stubPlugin{hook: func(string, []byte) []byte { return hooks.OK },
		handle: func(string, []byte) (any, error) { return nil, errFromPayload("secret-payload-canary") }})
	defer shutdownNative()
	out, rc := handleCall(protocol.MethodManagementRegister, nil)
	if rc != 1 || strings.Contains(string(out), "canary") {
		t.Fatalf("error echoed: %s", out)
	}
}

type errFromPayload string

func (e errFromPayload) Error() string { return string(e) }

func TestOversizeCallsPassThroughAndCount(t *testing.T) {
	h := plugintest.New(t, nil, "max-rpc-mib: 8\n")
	install(h.Plugin)
	defer shutdownNative()
	big := make([]byte, 9<<20)
	out, rc := handleCall(protocol.MethodRequestInterceptBefore,
		plugintest.BeforeAuth("big-1", "claude", big, http.Header{"X-Archive-Machine": {"m"}}, plugintest.Meta("/v1/messages")))
	if rc != 0 || !strings.Contains(string(out), `"ClearHeaders":["X-Archive-Machine"]`) {
		t.Fatalf("oversize before-auth = %d %.200s", rc, out)
	}
	if out, rc := handleCall(protocol.MethodResponseInterceptAfter, plugintest.Response("big-1", "claude", big, nil)); rc != 0 || string(out) != string(hooks.OK) {
		t.Fatalf("oversize response = %d", rc)
	}
	if out, rc := handleCall(protocol.MethodResponseInterceptStreamChunk, plugintest.Chunk("big-1", "claude", 0, make([]byte, 17<<20), nil)); rc != 0 || string(out) != string(hooks.OK) {
		t.Fatalf("oversize chunk = %d", rc)
	}
	if out, rc := handleCall(protocol.MethodUsageHandle, plugintest.Usage("u", "k", "s", strings.Repeat("f", 5<<20))); rc != 0 || string(out) != string(hooks.OK) {
		t.Fatalf("oversize usage = %d", rc)
	}
	handleCall(protocol.MethodRequestComplete, plugintest.Complete("big-1", "succeeded", plugintest.Meta("/v1/messages")))
	if n := h.Plugin.Engine().Stats.Dropped()["oversize_rpc"]; n != 4 {
		t.Fatalf("oversize_rpc = %d", n)
	}
	out, rc = handleCall(protocol.MethodManagementHandle, []byte(`{"Method":"GET","Path":"/x","Body":"`+strings.Repeat("A", 2<<20)+`"}`))
	var env protocol.Envelope
	json.Unmarshal(out, &env)
	if rc != 0 || !strings.Contains(string(env.Result), `"StatusCode":413`) {
		t.Fatalf("oversize management = %d %.200s", rc, out)
	}
	lifecycle := plugintest.Lifecycle(h.YAML)
	lifecycle = append(lifecycle, strings.Repeat(" ", protocol.MaxLifecycle-len(lifecycle))...)
	var accepted protocol.Envelope
	if out, rc := handleCall(protocol.MethodPluginReconfigure, lifecycle); rc != 0 || json.Unmarshal(out, &accepted) != nil || !accepted.OK {
		t.Fatalf("valid reconfigure at limit: rc %d", rc)
	}
	out, rc = handleCall(protocol.MethodPluginReconfigure, append(lifecycle, ' '))
	var rejected protocol.Envelope
	if err := json.Unmarshal(out, &rejected); err != nil || rc != 1 || rejected.Error == nil || rejected.Error.Code != "invalid_request" {
		t.Fatalf("expected invalid_request one byte over lifecycle limit, rc %d error %v", rc, rejected.Error)
	}
	// The completion records that no begin was written for the oversize request.
	plugintest.WaitFor(t, "completion", func() bool {
		for _, r := range h.Srv.Envelopes(h.SourceID) {
			if r.Envelope.Kind == wire.KindExchangeDone {
				var c wire.ExchangeCompletion
				json.Unmarshal(r.Envelope.Body, &c)
				if c.BeginWritten {
					t.Fatal("begin_written for an oversize request")
				}
				return true
			}
		}
		return false
	})
}

// Shutdown completes within its deadline while an upload is stuck: the commit route is held,
// the uploader gets StopDeadline for in-flight HTTP, the outbox keeps the envelope pending.
func TestShutdownWithinDeadlineWithStuckUpload(t *testing.T) {
	h := plugintest.New(t, nil, "")
	install(h.Plugin)
	release := h.Srv.Hold("POST " + wire.PathCommit)
	defer release()
	handleCall(protocol.MethodRequestInterceptBefore, plugintest.BeforeAuth("stuck-1", "claude", plugintest.ClaudeBody("held"), nil, plugintest.Meta("/v1/messages")))
	ob, _, _ := h.Plugin.Runtime()
	plugintest.WaitFor(t, "envelope queued", func() bool {
		items, err := ob.Pending(context.Background(), time.Now().Add(time.Hour), 10, 1<<30)
		return err == nil && len(items) == 1
	})
	plugintest.WaitFor(t, "archive holding commit", func() bool { return h.Srv.Holding("POST " + wire.PathCommit) })
	start := time.Now()
	shutdownNative()
	elapsed := time.Since(start)
	limit := uploader.StopDeadline + uploader.FinalHeartbeat + 3*time.Second
	if elapsed > limit {
		t.Fatalf("shutdown took %v (limit %v)", elapsed, limit)
	}
	t.Logf("shutdown with a held commit took %v (uploader deadline %v)", elapsed, uploader.StopDeadline)
	if out, rc := handleCall(protocol.MethodRequestInterceptBefore, []byte(`{}`)); rc != 0 || string(out) != string(hooks.OK) {
		t.Fatal("hook after shutdown did not pass through")
	}
	if len(h.Srv.Envelopes(h.SourceID)) != 0 {
		t.Fatal("held commit was answered")
	}
	// Init works again in the same process; the envelope is still pending and now uploads. The fake
	// archive may still answer the held commit once released: Go's server notices a client that went away
	// only after the handler reads the body, and the hold comes before that read. So the envelope can
	// arrive twice (ok, then duplicate, in either order); it must be acknowledged and stored once.
	release()
	install(pluginimpl.New(nil))
	defer shutdownNative()
	p := globalPlugin.(*pluginimpl.Plugin)
	if _, err := p.Handle(protocol.MethodPluginRegister, plugintest.Lifecycle(h.YAML)); err != nil {
		t.Fatal(err)
	}
	plugintest.WaitFor(t, "pending envelope acknowledged after restart", func() bool {
		ob2, _, _ := p.Runtime()
		if ob2 == nil {
			return false
		}
		items, err := ob2.Pending(context.Background(), time.Now().Add(time.Hour), 10, 1<<30)
		return err == nil && len(items) == 0
	})
	stored := 0
	for _, e := range h.Srv.Envelopes(h.SourceID) {
		if e.Status == wire.StatusOK {
			stored++
		}
	}
	if stored != 1 {
		t.Fatalf("envelope stored %d times, want 1", stored)
	}
}

func TestShutdownDrainsAdmittedNativeCall(t *testing.T) {
	entered, releaseCall := make(chan struct{}), make(chan struct{})
	stopped := make(chan struct{})
	install(&stubPlugin{
		hook:     func(string, []byte) []byte { close(entered); <-releaseCall; return hooks.OK },
		handle:   func(string, []byte) (any, error) { return struct{}{}, nil },
		shutdown: func() { close(stopped) },
	})
	callDone := make(chan struct{})
	go func() { handleCall(protocol.MethodRequestInterceptAfter, []byte(`{}`)); close(callDone) }()
	<-entered
	shutdownDone := make(chan struct{})
	go func() { shutdownNative(); close(shutdownDone) }()
	<-stopped // the plugin stops while the call is in flight (hooks pass through by state)
	select {
	case <-shutdownDone:
		t.Fatal("shutdown cleared the instance while a call was in flight")
	case <-time.After(50 * time.Millisecond):
	}
	close(releaseCall)
	<-callDone
	select {
	case <-shutdownDone:
	case <-time.After(2 * time.Second):
		t.Fatal("shutdown did not drain")
	}
	if _, rc := handleCall(protocol.MethodManagementRegister, nil); rc != 1 {
		t.Fatal("call accepted after shutdown")
	}
	shutdownNative() // idempotent
}

// consumeMeasured checks the actual work before returning its charges. A
// metadata fallback or empty queue would measure a much cheaper path.
func consumeMeasured(e *hooks.Engine, name string, size int64) error {
	if len(e.Control) != 0 {
		return fmt.Errorf("metadata fallback")
	}
	switch name {
	case "before_auth", "response":
		if len(e.Handoff) != 1 || len(e.Stream) != 0 {
			return fmt.Errorf("expected one handoff")
		}
		w := <-e.Handoff
		if name == "before_auth" {
			b := w.Begin
			if b == nil || b.MetaOnly != "" || int64(len(b.Req.Body)) != size || b.Reserved < size {
				return fmt.Errorf("missing full begin")
			}
			e.Pool.Release(b.Reserved)
			e.BeginQueued(b.Req.RequestID)
			e.WorkDone(b.Req.RequestID, true, false)
		} else {
			r := w.Response
			if r == nil || r.MetaOnly != "" || int64(len(r.Body)) != size || r.Reserved < size {
				return fmt.Errorf("missing full response")
			}
			e.Pool.Release(r.Reserved)
			r.HeaderCharge.Unref()
			e.WorkDone(r.RequestID, false, false)
		}
	case "stream_header_init", "stream_chunk":
		if len(e.Stream) != 1 || len(e.Handoff) != 0 {
			return fmt.Errorf("expected one stream item")
		}
		it := <-e.Stream
		// The pre-decode reservation includes up to two base64 padding bytes.
		if it.Charge <= 0 || it.Reserved != (size+2)/3*3 || int64(len(it.Body)) != size {
			return fmt.Errorf("incomplete stream item")
		}
		if name == "stream_header_init" {
			if it.ChunkIndex != protocol.StreamHeaderInit || hooks.HeaderGet(it.Headers, "Content-Type") != "text/event-stream" {
				return fmt.Errorf("missing header-init")
			}
		} else if it.ChunkIndex != 0 {
			return fmt.Errorf("unexpected chunk index %d", it.ChunkIndex)
		}
		e.Pool.ReleaseStream(it.Reserved + it.Charge)
		var truncated bool
		e.With(it.RequestID, false, func(en *hooks.Entry) {
			en.StreamBytes -= it.Reserved
			truncated = en.Truncated
		})
		if truncated {
			return fmt.Errorf("stream was truncated")
		}
		if _, ok := e.ChunkDone(it.RequestID, false); !ok {
			return fmt.Errorf("missing stream entry")
		}
	default:
		return fmt.Errorf("unknown allocation fixture %s", name)
	}
	if e.Pool.Used() != 0 || e.Pool.StreamUsed() != 0 || e.Metadata.Used() != 0 {
		return fmt.Errorf("retained budget after drain")
	}
	return nil
}

func measureHook(t *testing.T, e *hooks.Engine, name string, call func([]byte) []byte, raw []byte, size int64) testing.BenchmarkResult {
	t.Helper()
	var failure error
	res := testing.Benchmark(func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			call(raw)
			if failure = consumeMeasured(e, name, size); failure != nil {
				b.FailNow()
			}
		}
	})
	if failure != nil || res.N == 0 {
		t.Fatalf("%s allocation workload failed: %v", name, failure)
	}
	return res
}

// Allocation per before-auth call stays within 1.1 × the decoded body + 1 MiB: the
// base64 RPC is decoded in place, never copied into the Go heap.
func TestBeforeAuthAllocationBound(t *testing.T) {
	if testing.Short() {
		t.Skip("allocation measurement")
	}
	const size = 8 << 20
	raw := plugintest.BeforeAuth("alloc", "claude", make([]byte, size), http.Header{"User-Agent": {"x"}}, plugintest.Meta("/v1/messages"))
	e := hooks.NewEngine()
	e.SetConfig(&hooks.Config{Configured: true, Capture: "full", MaxRPC: 160 << 20})
	e.Start()
	res := measureHook(t, e, "before_auth", e.BeforeAuth, raw, size)
	limit := int64(size)*11/10 + 1<<20
	if got := res.AllocedBytesPerOp(); got > limit {
		t.Fatalf("before-auth allocates %d bytes/op for an %d-byte body (limit %d)", got, size, limit)
	}
	t.Logf("before-auth: %d bytes/op, %d allocs/op for %d-byte body", res.AllocedBytesPerOp(), res.AllocsPerOp(), size)
	runtime.KeepAlive(raw)
}

// bigHeaders is a multi-MiB executed-upstream RequestHeaders map (synthetic).
func bigHeaders(n int) map[string][]string {
	h := map[string][]string{"X-Api-Key": {"upstream-request-header-canary"}}
	for i := 0; i < n/(64<<10); i++ {
		h["X-Synthetic-"+strings.Repeat("h", 8)+string(rune('A'+i%26))+string(rune('a'+i/26%26))] = []string{strings.Repeat("v", 64<<10)}
	}
	return h
}

// TestResponseAndStreamAllocationBound: the allocation bound (Go-heap allocation per hook call
// ≤ 1.1 × the decoded size of the kept fields + 1 MiB) holds for response.intercept_after and both
// stream calls when the fields the plugin skips (RequestHeaders, OriginalRequest, RequestBody,
// HistoryChunks) are multi-MiB: they are skipped in the C buffer, never materialized, so the upstream credentials in
// RequestHeaders never reach the Go heap.
func TestResponseAndStreamAllocationBound(t *testing.T) {
	if testing.Short() {
		t.Skip("allocation measurement")
	}
	const size = 8 << 20
	big := make([]byte, 4<<20)
	history := [][]byte{make([]byte, 512<<10), make([]byte, 512<<10)}
	meta := plugintest.Meta("/v1/messages")
	enc := func(v any) []byte {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	response := enc(map[string]any{"RequestID": "alloc-r", "SourceFormat": "claude", "Model": "model-x", "RequestedModel": "model-x",
		"RequestHeaders": bigHeaders(4 << 20), "ResponseHeaders": map[string][]string{"Content-Type": {"application/json"}},
		"OriginalRequest": big, "RequestBody": big, "Body": make([]byte, size), "StatusCode": 200, "Metadata": meta})
	headerInit := enc(map[string]any{"RequestID": "alloc-s", "SourceFormat": "claude", "Model": "model-x", "ChunkIndex": -1,
		"RequestHeaders": bigHeaders(4 << 20), "ResponseHeaders": map[string][]string{"Content-Type": {"text/event-stream"}},
		"OriginalRequest": big, "RequestBody": big, "HistoryChunks": history, "Metadata": meta})
	const chunkSize = 4 << 20
	chunk := enc(map[string]any{"RequestID": "alloc-s", "SourceFormat": "claude", "Model": "model-x", "ChunkIndex": 0,
		"RequestHeaders": bigHeaders(4 << 20), "HistoryChunks": history, "Body": make([]byte, chunkSize), "Metadata": meta})

	e := hooks.NewEngine()
	e.SetConfig(&hooks.Config{Configured: true, Capture: "full", MaxRPC: 160 << 20})
	e.Start()
	for _, c := range []struct {
		name string
		call func([]byte) []byte
		raw  []byte
		kept int64
	}{
		{"response", e.Response, response, size},
		{"stream_header_init", e.StreamChunk, headerInit, 0},
		{"stream_chunk", e.StreamChunk, chunk, chunkSize},
	} {
		res := measureHook(t, e, c.name, c.call, c.raw, c.kept)
		limit := c.kept*11/10 + 1<<20
		if got := res.AllocedBytesPerOp(); got > limit {
			t.Errorf("%s allocates %d bytes/op for %d kept bytes in a %d-byte RPC (limit %d)", c.name, got, c.kept, len(c.raw), limit)
		}
		t.Logf("%s: %d bytes/op, %d allocs/op (RPC %d bytes, kept %d)", c.name, res.AllocedBytesPerOp(), res.AllocsPerOp(), len(c.raw), c.kept)
	}
	runtime.KeepAlive(response)
}

func BenchmarkBeforeAuth8MiB(b *testing.B) {
	raw := plugintest.BeforeAuth("alloc", "claude", make([]byte, 8<<20), nil, nil)
	e := hooks.NewEngine()
	e.SetConfig(&hooks.Config{Configured: true, Capture: "full", MaxRPC: 160 << 20})
	e.Start()
	b.ReportAllocs()
	b.SetBytes(8 << 20)
	for i := 0; i < b.N; i++ {
		e.BeforeAuth(raw)
		if err := consumeMeasured(e, "before_auth", 8<<20); err != nil {
			b.Fatal(err)
		}
	}
}
