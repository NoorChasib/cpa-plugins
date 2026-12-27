package hooks

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/fingerprint"
)

func rpc(v map[string]any) []byte {
	b, _ := json.Marshal(v)
	return b
}

func running(t *testing.T, capture string) *Engine {
	e := NewEngine()
	e.SetConfig(&Config{Configured: true, Capture: capture, MaxRPC: 8 << 20, HMACKeyID: "k1", HMACKey: []byte(strings.Repeat("k", 32))})
	e.Start()
	return e
}

// input_seq per RequestID equals call order, with many RequestIDs interleaved concurrently.
func TestInputSeqFollowsCallOrder(t *testing.T) {
	e := running(t, "full")
	const rids, calls = 40, 12
	got := make(chan *Begin, rids*calls)
	done := make(chan struct{})
	go func() {
		for {
			select {
			case w := <-e.Handoff:
				e.Pool.Release(w.Begin.Reserved)
				got <- w.Begin
			case c := <-e.Control:
				got <- c.Begin
			case <-done:
				return
			}
		}
	}()
	var wg sync.WaitGroup
	for r := 0; r < rids; r++ {
		wg.Add(1)
		go func(r int) {
			defer wg.Done()
			for i := 0; i < calls; i++ {
				body := []byte(fmt.Sprintf(`{"call":%d}`, i))
				e.BeforeAuth(rpc(map[string]any{"RequestID": fmt.Sprintf("rid-%d", r), "SourceFormat": "claude", "Body": body}))
			}
		}(r)
	}
	wg.Wait()
	defer close(done)
	next := map[string]uint32{}
	deadline := time.After(5 * time.Second)
	for range rids * calls {
		var b *Begin
		select {
		case b = <-got:
		case <-deadline:
			t.Fatal("not every begin reached a queue")
		}
		if b == nil || b.Req.Body == nil {
			t.Fatal("full capture did not enqueue a body")
		}
		var m struct{ Call *uint32 }
		if err := json.Unmarshal(b.Req.Body, &m); err != nil || m.Call == nil {
			t.Fatalf("missing call number: %v", err)
		}
		rid := b.Req.RequestID
		if *m.Call != b.InputSeq || b.InputSeq != next[rid] {
			t.Fatalf("%s call=%d input_seq=%d want=%d", rid, *m.Call, b.InputSeq, next[rid])
		}
		next[rid]++
	}
	for r := range rids {
		rid := fmt.Sprintf("rid-%d", r)
		if next[rid] != calls {
			t.Fatalf("%s: %d begins", rid, next[rid])
		}
		if !e.With(rid, false, func(en *Entry) {
			if en.NextInputSeq != calls {
				t.Fatalf("%s next input seq=%d", rid, en.NextInputSeq)
			}
		}) {
			t.Fatalf("%s: missing entry", rid)
		}
	}
	if e.Pool.Used() != 0 {
		t.Fatalf("pool leak %d", e.Pool.Used())
	}
}

func TestInputSeqOnMetadataFallback(t *testing.T) {
	e := running(t, "full")
	if !e.Pool.TryReserve(e.Pool.Cap()) {
		t.Fatal("fill pool")
	}
	defer e.Pool.Release(e.Pool.Cap())
	for i := range 3 {
		e.BeforeAuth(rpc(map[string]any{"RequestID": "fallback", "Body": []byte("{}")}))
		if len(e.Control) != 1 {
			t.Fatalf("no metadata fallback at %d", i)
		}
		item := <-e.Control
		if item.Begin == nil || item.Begin.InputSeq != uint32(i) || item.Begin.Req.Body != nil || item.Begin.MetaOnly != "body_budget" {
			t.Fatalf("metadata sequence at %d", i)
		}
		e.Metadata.Release(item.Charge)
	}
	if e.Stats.Dropped()["body_budget"] != 3 || len(e.Handoff) != 0 {
		t.Fatal("did not exercise budget fallback")
	}
}

func TestOversizeAndModelList(t *testing.T) {
	e := running(t, "full")
	big := make([]byte, 9<<20)
	out := e.BeforeAuth(rpc(map[string]any{"RequestID": "r", "Headers": map[string][]string{"X-Archive-Machine": {"m"}, "x-archive-bogus": {"1"}}, "Body": big}))
	if !strings.Contains(string(out), `"ClearHeaders":["X-Archive-Machine","x-archive-bogus"]`) {
		t.Fatalf("oversize before-auth = %s", out)
	}
	if e.Stats.Dropped()["oversize_rpc"] != 1 || len(e.Handoff) != 0 || len(e.Control) != 0 {
		t.Fatal("oversize call captured or not counted")
	}
	e.StreamChunk(rpc(map[string]any{"RequestID": "r", "ChunkIndex": 3, "Body": make([]byte, 17<<20)}))
	e.UsageHook(rpc(map[string]any{"RequestID": "u", "Failure": map[string]any{"Body": strings.Repeat("x", 5<<20)}}))
	if e.Stats.Dropped()["oversize_rpc"] != 3 {
		t.Fatalf("oversize_rpc = %d", e.Stats.Dropped()["oversize_rpc"])
	}
	e.Response(rpc(map[string]any{"RequestID": "ml", "Body": []byte(`{"data":[]}`), "Metadata": nil}))
	if e.Stats.Other()["ignored_model_list"] != 1 || len(e.Handoff) != 0 {
		t.Fatal("model list not ignored")
	}
	// Admission stopped: pass-through, counted stopped while stopping.
	e.BeginStop()
	if out := e.AfterAuth(rpc(map[string]any{"RequestID": "s"})); string(out) != string(OK) || e.Stats.Dropped()["stopped"] != 1 {
		t.Fatalf("stopping hook = %s", out)
	}
}

// CPA v8.0.70 and later send a model-directory call (list or detail) with the caller's identity in
// Metadata instead of null. Both hooks still ignore it and leave no state. A call that has
// requested_model in Metadata (every CPA execution, even with an empty model) or follows a
// before-auth is kept.
func TestModelDirectoryWithCallerIdentity(t *testing.T) {
	e := running(t, "full")
	ident := map[string]any{"caller_scope": strings.Repeat("c", 64), "access_provider": "config-inline",
		"frontend_auth_metadata": map[string]any{"requested_model": "nested keys are not read"}}
	dir := func(rid string, meta map[string]any) []byte {
		return rpc(map[string]any{"RequestID": rid, "SourceFormat": "openai", "Model": "", "RequestedModel": "", "Stream": false,
			"RequestHeaders": map[string][]string{"Authorization": {"Bearer client-canary"}}, "ResponseHeaders": map[string][]string{"Content-Type": {"application/json; charset=utf-8"}},
			"OriginalRequest": nil, "RequestBody": nil, "Body": []byte(`{"object":"list","data":[]}`), "StatusCode": 200, "Metadata": meta})
	}
	done := func(rid, outcome string, status int, meta map[string]any) []byte {
		return rpc(map[string]any{"RequestID": rid, "SourceFormat": "openai", "Model": "", "RequestedModel": "", "Stream": false,
			"Outcome": outcome, "StatusCode": status, "Metadata": meta})
	}
	e.Response(dir("list", ident))
	e.Complete(done("list", "succeeded", 200, ident))
	e.Response(dir("detail-404", ident))
	e.Complete(done("detail-404", "failed", 404, ident))
	if n := e.Stats.Other()["ignored_model_list"]; n != 4 || len(e.Handoff) != 0 || len(e.Control) != 0 || e.Entries() != 0 || e.Pool.Used() != 0 {
		t.Fatalf("model directory captured: ignored %d handoff %d control %d entries %d pool %d", n, len(e.Handoff), len(e.Control), e.Entries(), e.Pool.Used())
	}
	// requested_model marks an execution even when empty: kept without a before-auth.
	exec := map[string]any{"requested_model": "", "caller_scope": strings.Repeat("c", 64)}
	e.Response(dir("exec", exec))
	e.Complete(done("exec", "succeeded", 200, exec))
	if len(e.Handoff) != 1 || len(e.Control) != 1 {
		t.Fatalf("begin-less execution ignored: handoff %d control %d", len(e.Handoff), len(e.Control))
	}
	// The model-directory shape after a before-auth is an execution of this plugin's own: kept.
	e.BeforeAuth(rpc(map[string]any{"RequestID": "seen", "Body": []byte("{}")}))
	e.Response(dir("seen", ident))
	e.Complete(done("seen", "succeeded", 200, ident))
	if n := e.Stats.Other()["ignored_model_list"]; n != 4 || len(e.Handoff) != 3 || len(e.Control) != 2 {
		t.Fatalf("seen request ignored: ignored %d handoff %d control %d", n, len(e.Handoff), len(e.Control))
	}
}

// The model-list response and completion CPA v8.0.76 really sends (moego-encoded, with the
// caller's identity) are ignored; the execution it encodes the same way is captured.
func TestModelDirectoryCPAMoegoWire(t *testing.T) {
	wire := func(name string) []byte {
		raw, err := os.ReadFile(filepath.Join("..", "protocol", "testdata", "cpa-v8.0.76-moego", name+".json"))
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	e := running(t, "full")
	e.Response(wire("model-list-response"))
	e.Complete(wire("model-list-complete"))
	if n := e.Stats.Other()["ignored_model_list"]; n != 2 || len(e.Handoff) != 0 || len(e.Control) != 0 || e.Entries() != 0 {
		t.Fatalf("model list captured: ignored %d handoff %d control %d entries %d", n, len(e.Handoff), len(e.Control), e.Entries())
	}
	e.BeforeAuth(wire("before-auth"))
	e.Response(wire("response"))
	e.Complete(wire("complete"))
	if n := e.Stats.Other()["ignored_model_list"]; n != 2 || len(e.Handoff) != 2 || len(e.Control) != 1 {
		t.Fatalf("execution not captured: ignored %d handoff %d control %d", n, len(e.Handoff), len(e.Control))
	}
}

func TestUsageFingerprintsMatchPkgFingerprint(t *testing.T) {
	if CallerScopeBytes([]byte("  key-1 \n")) != fingerprint.CallerScope("key-1") || CallerScopeBytes([]byte(" ")) != "" {
		t.Fatal("CallerScopeBytes differs")
	}
	k := []byte(strings.Repeat("h", 32))
	if HMACBytes("k1", k, []byte("claude"), []byte("src")) != fingerprint.HMAC("k1", k, "claude", "src") {
		t.Fatal("HMACBytes differs")
	}
}

func TestStreamBudgets(t *testing.T) {
	e := running(t, "full")
	e.StreamChunk(rpc(map[string]any{"RequestID": "s1", "ChunkIndex": -1}))
	chunk := make([]byte, 1<<20)
	for i := 0; i < 70; i++ {
		e.StreamChunk(rpc(map[string]any{"RequestID": "s1", "ChunkIndex": i, "Body": chunk}))
	}
	var overflow bool
	var losses []StreamLoss
	var queued uint64
	e.With("s1", false, func(en *Entry) { overflow, losses, queued = en.Overflow, slices.Clone(en.Losses), en.ChunksQueued })
	// The refused events count as stream_overflow_chunks at the hook, and the stream's loss is
	// recorded once, at the position of the first refused event; dropped.stream_overflow counts the
	// response that spans it, once, when the sequencer hands it off (0.1.7).
	if !overflow || len(losses) != 1 || losses[0].Pos != queued || e.Stats.Other()["stream_overflow_chunks"] == 0 ||
		e.Stats.Dropped()["stream_overflow"] != 0 || e.Pool.StreamUsed() > StreamPerStream {
		t.Fatalf("per-stream cap not enforced: overflow=%v losses=%+v queued=%d used=%d", overflow, losses, queued, e.Pool.StreamUsed())
	}
	// The reservation includes Base64 padding slack, so only 63
	// one-MiB chunks fit under the 64 MiB per-stream cap.
	const accepted = 63
	if queued != 1+accepted || e.Stats.Other()["stream_overflow_chunks"] != 70-accepted {
		t.Fatalf("queued=%d refusals=%d, want header plus 63 payloads and 7 refusals", queued, e.Stats.Other()["stream_overflow_chunks"])
	}
	if int(queued) != len(e.Stream) {
		t.Fatalf("queued %d, channel %d", queued, len(e.Stream))
	}
	for i := -1; i < accepted; i++ {
		it := <-e.Stream
		if it.ChunkIndex != i || (i >= 0 && len(it.Body) != len(chunk)) {
			t.Fatalf("stream item %d: index=%d bytes=%d", i, it.ChunkIndex, len(it.Body))
		}
		e.Pool.ReleaseStream(it.Reserved + it.Charge)
	}
	if e.Pool.Used() != 0 || e.Pool.StreamUsed() != 0 {
		t.Fatal("stream charges not returned")
	}
}

// TestDropSignals: a counted drop signals DropSignal once per burst (one slot, never blocking the
// hook); an unknown name neither counts nor signals.
func TestDropSignals(t *testing.T) {
	s := NewStats()
	s.Drop("no_such_counter")
	select {
	case <-s.DropSignal():
		t.Fatal("unknown drop signalled")
	default:
	}
	for range 1000 {
		s.Drop("handoff_full")
	}
	select {
	case <-s.DropSignal():
	default:
		t.Fatal("drop did not signal")
	}
	select {
	case <-s.DropSignal():
		t.Fatal("a burst signalled more than once")
	default:
	}
	if s.Dropped()["handoff_full"] != 1000 || s.DroppedTotal() != 1000 {
		t.Fatalf("dropped = %v", s.Dropped())
	}
}

// TestWaitOpen: a stop waits, while admission stays open, until every request open when it began
// finished, and gives up at its deadline with the number still open. A request that begins during
// the wait does not extend it.
func TestWaitOpen(t *testing.T) {
	e := running(t, "metadata")
	if n := e.WaitOpen(time.Now().Add(time.Second)); n != 0 {
		t.Fatalf("idle engine: %d open", n)
	}
	e.AfterAuth(rpc(map[string]any{"RequestID": "w1"}))
	e.AfterAuth(rpc(map[string]any{"RequestID": "w2"}))
	start := time.Now()
	if n := e.WaitOpen(start.Add(30 * time.Millisecond)); n != 2 || time.Since(start) < 30*time.Millisecond {
		t.Fatalf("WaitOpen = %d after %v, want 2 at the deadline", n, time.Since(start))
	}
	go func() {
		time.Sleep(20 * time.Millisecond)
		e.AfterAuth(rpc(map[string]any{"RequestID": "w3"})) // begins during the wait, stays open
		e.Delete("w1")
		time.Sleep(20 * time.Millisecond)
		e.Delete("w2")
	}()
	start = time.Now()
	if n := e.WaitOpen(start.Add(10 * time.Second)); n != 0 || time.Since(start) > 5*time.Second {
		t.Fatalf("WaitOpen = %d after %v, want 0 once the requests open at its start finished", n, time.Since(start))
	}
	if n := e.Entries(); n != 1 {
		t.Fatalf("entries = %d, want the request begun during the wait", n)
	}
	if e.State() != StateRunning {
		t.Fatal("WaitOpen changed admission")
	}
}

// TestAdoptContinuesNumbering: a new engine that adopts an open request's carried state gives its
// next before-auth, after-auth and response the next input_seq, ordinal and index, and keeps the
// larger counter when the request already has state.
func TestAdoptContinuesNumbering(t *testing.T) {
	old := running(t, "metadata")
	old.BeforeAuth(rpc(map[string]any{"RequestID": "c1", "SourceFormat": "codex", "Body": []byte("{}")}))
	old.AfterAuth(rpc(map[string]any{"RequestID": "c1"}))
	old.Response(rpc(map[string]any{"RequestID": "c1", "SourceFormat": "codex", "Model": "m", "Body": []byte("{}"), "StatusCode": 200}))
	carried := old.OpenRequests()
	if len(carried) != 1 || carried[0].NextInputSeq != 1 || carried[0].NextOrdinal != 1 || carried[0].NextResponse != 1 || !carried[0].BeforeAuth {
		t.Fatalf("carried = %+v", carried)
	}
	e := running(t, "metadata")
	if n := e.Adopt(carried); n != 1 {
		t.Fatalf("adopted %d", n)
	}
	e.BeforeAuth(rpc(map[string]any{"RequestID": "c1", "SourceFormat": "codex", "Body": []byte("{}")}))
	e.AfterAuth(rpc(map[string]any{"RequestID": "c1"}))
	e.Response(rpc(map[string]any{"RequestID": "c1", "SourceFormat": "codex", "Model": "m", "Body": []byte("{}"), "StatusCode": 200}))
	var seq, ord, idx uint32
	for i := 0; i < 3; i++ {
		c := <-e.Control
		switch {
		case c.Begin != nil:
			seq = c.Begin.InputSeq
		case c.Attempt != nil:
			ord = c.Attempt.Ordinal
		case c.Response != nil:
			idx = c.Response.Index
		}
	}
	if seq != 1 || ord != 2 || idx != 1 {
		t.Fatalf("after adopt: input_seq %d ordinal %d index %d, want 1 2 1", seq, ord, idx)
	}
	e.Adopt(carried) // lower counters never move numbering back
	if got := e.OpenRequests(); len(got) != 1 || got[0].NextInputSeq != 2 || got[0].NextOrdinal != 2 || got[0].NextResponse != 2 {
		t.Fatalf("after a second adopt = %+v", got)
	}
}

func TestLastHookAtMonotonicAcrossOverlappingCalls(t *testing.T) {
	s := NewStats()
	now := time.Unix(1750000000, 0)
	s.Call(HookBeforeAuth, now.Add(time.Second), time.Microsecond)
	s.Call(HookBeforeAuth, now, 1024*time.Microsecond)
	got := s.Hooks()
	if !got.LastHookAt["before_auth"].Equal(now.Add(time.Second)) || got.Calls["before_auth"] != 2 || got.P99us["before_auth"] <= got.P50us["before_auth"] {
		t.Fatalf("last=%v calls=%d p50=%d p99=%d", got.LastHookAt["before_auth"], got.Calls["before_auth"], got.P50us["before_auth"], got.P99us["before_auth"])
	}
}
