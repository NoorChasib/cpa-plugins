package hooks_test

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/capture"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/hooks"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/plugin"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/plugin/plugintest"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/protocol"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/wire"
)

// TestConcurrentHookFuzzer drives every hook from many goroutines for overlapping RequestIDs
// (duplex follow-ups included) while reconfigure, quiesce and restart cycles run. Run under
// -race. It asserts lifecycle transitions, no panic or observed duplex conflicts,
// and no reservation or state leak after the idle sweep. Deliberate drops
// make the sequence sparse. A separate controlled test checks every input.
func TestConcurrentHookFuzzer(t *testing.T) {
	// Duplex RequestIDs never complete, so every stop would wait the whole drain bound; and a stop
	// processes what the flood queued until the capture drain deadline, which 1 s still exercises
	// together with the past-deadline drop path.
	drain, capDrain := plugin.StopDrainTimeout, capture.DrainTimeout
	plugin.StopDrainTimeout, capture.DrainTimeout = 20*time.Millisecond, time.Second
	t.Cleanup(func() { plugin.StopDrainTimeout, capture.DrainTimeout = drain, capDrain })
	// Overlapping before-auths and header-inits on one RequestID look like reused lifecycles, so a
	// non-succeeded completion is held until its segments' owner settles (capture.OwnerSettle). The
	// settle runs on the sequencer tick; shorten both so the leak checks below see it.
	settle, sweep := capture.OwnerSettle, capture.SweepInterval
	capture.OwnerSettle, capture.SweepInterval = 50*time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() { capture.OwnerSettle, capture.SweepInterval = settle, sweep })
	h := plugintest.New(t, nil, "")
	p := h.Plugin
	e := p.Engine()
	stop := make(chan struct{})
	var cycles int
	var lifecycleErr error
	transition := func(method, yaml string) error {
		var raw []byte
		want := plugin.StateStopped
		if method == protocol.MethodPluginReconfigure {
			raw = plugintest.Lifecycle(yaml)
			want = plugin.StateRunning
		}
		old, _, _ := p.Runtime()
		if _, err := p.Handle(method, raw); err != nil {
			return fmt.Errorf("%s: %w", method, err)
		}
		state, reason := p.State()
		ob, _, _ := p.Runtime()
		if state != want || (ob != nil) != (want == plugin.StateRunning) {
			return fmt.Errorf("%s state=%s reason=%s want=%s", method, state, reason, want)
		}
		if ob != nil {
			if yaml != h.YAML && ob == old {
				return fmt.Errorf("non-default reconfigure kept the old runtime")
			}
			if (e.Config().Capture == "metadata") != strings.Contains(yaml, "capture: metadata") {
				return fmt.Errorf("capture mode did not change")
			}
		}
		return nil
	}
	var lifecycle sync.WaitGroup
	lifecycle.Go(func() {
		defer close(stop)
		alt := []string{h.YAML + "workers: 1\n", h.YAML + "capture: metadata\n", h.YAML}
		for i := range 16 {
			switch i % 4 {
			case 0, 3:
				lifecycleErr = transition(protocol.MethodPluginReconfigure, h.YAML)
			case 1:
				choice := i / 4
				if choice >= 2 {
					choice = rand.IntN(len(alt))
				}
				lifecycleErr = transition(protocol.MethodPluginReconfigure, alt[choice])
			case 2:
				lifecycleErr = transition(protocol.MethodPluginQuiesce, "")
			}
			if lifecycleErr != nil {
				return
			}
			cycles++
			time.Sleep(time.Duration(5+rand.IntN(20)) * time.Millisecond)
		}
	})

	const workers = 16
	var wg sync.WaitGroup
	var calls atomic.Int64
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
				}
				rid := fmt.Sprintf("fz-%d", rand.IntN(24)) // overlapping RequestIDs across goroutines
				meta := plugintest.Meta("/v1/messages")
				switch rand.IntN(8) {
				case 0, 1:
					p.Hook(protocol.MethodRequestInterceptBefore, plugintest.BeforeAuth(rid, "claude", plugintest.ClaudeBody(fmt.Sprintf("synthetic %d %d", w, i)),
						http.Header{"X-Archive-Origin": {"fuzz"}}, meta))
				case 2:
					p.Hook(protocol.MethodRequestInterceptAfter, plugintest.AfterAuth(rid))
				case 3:
					p.Hook(protocol.MethodResponseInterceptStreamChunk, plugintest.Chunk(rid, "claude", -1, nil, meta))
					for c := 0; c < 3; c++ {
						p.Hook(protocol.MethodResponseInterceptStreamChunk, plugintest.Chunk(rid, "claude", c,
							[]byte(fmt.Sprintf("event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"c%d\"}}\n\n", c)), meta))
					}
				case 4:
					p.Hook(protocol.MethodResponseInterceptAfter, plugintest.Response(rid, "openai", []byte(`{"id":"chatcmpl-x","choices":[{"index":0,"message":{"role":"assistant","content":"hi"}}]}`), meta))
				case 5:
					p.Hook(protocol.MethodRequestComplete, plugintest.Complete(rid, []string{"succeeded", "failed", "canceled"}[rand.IntN(3)], meta))
				case 6:
					p.Hook(protocol.MethodUsageHandle, plugintest.Usage(fmt.Sprintf("u-%d-%d", w, i), "sk-cpa-synthetic", "src", "fail body"))
				case 7:
					// Duplex follow-ups: before-auth again on one RequestID from one goroutine.
					d := fmt.Sprintf("duplex-%d", w)
					for k := 0; k < 3; k++ {
						p.Hook(protocol.MethodRequestInterceptBefore, plugintest.BeforeAuth(d, "openai-response",
							[]byte(fmt.Sprintf(`{"type":"response.create","input":"follow %d"}`, k)), nil, map[string]any{"execution_session_id": "ws-1"}))
					}
				}
				calls.Add(1)
			}
		}(w)
	}
	lifecycle.Wait()
	wg.Wait()
	if lifecycleErr != nil {
		t.Fatal(lifecycleErr)
	}
	if cycles != 16 {
		t.Fatalf("only %d lifecycle cycles ran", cycles)
	}
	if n := e.Stats.Panics(); len(n) != 0 {
		t.Fatalf("recovered panics: %v", n)
	}
	// Retry duplicates are legitimate. A conflicting body under the same
	// key or an archive rejection is not.
	if err := transition(protocol.MethodPluginReconfigure, h.YAML); err != nil {
		t.Fatal(err)
	}
	ob, _, _ := p.Runtime()
	// The backlog the flood left scales with the machine's speed, and so does its drain (about
	// 2,500 envelopes/s under -race here): wait while acks keep arriving rather than for a fixed
	// time a slower machine can exceed.
	plugintest.WaitForProgress(t, "outbox drained", func() bool {
		items, err := ob.Pending(context.Background(), time.Now().Add(time.Hour), 10, 1<<30)
		if err != nil {
			t.Fatalf("cannot verify outbox drain: %v", err)
		}
		return len(items) == 0
	}, func() int64 { return ob.Meta().LastAckAt.UnixNano() })
	duplexBegins := 0
	for _, r := range h.Srv.Envelopes(h.SourceID) {
		if strings.HasPrefix(r.Envelope.Key, "ex/duplex-") && strings.Contains(r.Envelope.Key, "/begin/") {
			duplexBegins++
			// duplicate is a legitimate re-send (an ack cut off by a restart); a reused input_seq
			// would put a different body under the same key: conflict.
			if r.Status == wire.StatusConflict || r.Status == wire.StatusRejected {
				t.Fatalf("duplex begin %s answered %s", r.Envelope.Key, r.Status)
			}
		}
	}
	if duplexBegins == 0 {
		t.Fatal("no duplex begin reached the archive")
	}
	// Streams that straddled the restarts above: completing every RequestID while the runtime
	// runs must release every reservation (a completion held for chunks a previous runtime
	// processed would keep its accumulator and stream bytes). A completion claims only its own
	// lifecycle's segments, and the random completions above carry lifecycle times that leave many
	// segments to lifecycles that never complete; a completion without started_at tells no
	// lifecycles apart and claims every segment with no hook after its CompletedAt.
	meta := plugintest.Meta("/v1/messages")
	spanning := func(rid, outcome string) []byte {
		b, _ := json.Marshal(map[string]any{"RequestID": rid, "SourceFormat": "claude", "Model": "model-x", "RequestedModel": "model-x",
			"Outcome": outcome, "StatusCode": 0, "CompletedAt": time.Now().UTC(), "Metadata": meta})
		return b
	}
	for i := 0; i < 24; i++ {
		p.Hook(protocol.MethodRequestComplete, spanning(fmt.Sprintf("fz-%d", i), "canceled"))
	}
	for w := 0; w < workers; w++ {
		p.Hook(protocol.MethodRequestComplete, spanning(fmt.Sprintf("duplex-%d", w), "succeeded"))
	}
	plugintest.WaitFor(t, "no reservation while running", func() bool { return e.Pool.Used() == 0 && e.Pool.StreamUsed() == 0 })
	// Stop the runtime: every queued item is released, then the idle sweep removes all state.
	if err := transition(protocol.MethodPluginQuiesce, ""); err != nil {
		t.Fatal(err)
	}
	if used, stream := e.Pool.Used(), e.Pool.StreamUsed(); used != 0 || stream != 0 {
		t.Fatalf("reservation leak after stop: pool %d stream %d", used, stream)
	}
	e.Sweep(time.Now().Add(hooks.IdleAfter + time.Minute))
	if meta, usage := e.Metadata.Used(), e.UsageBytes(); meta != 0 || usage != 0 {
		t.Fatalf("reservation leak after sweep: metadata=%d usage=%d", meta, usage)
	}
	if n := e.Entries(); n != 0 {
		t.Fatalf("%d entries after the idle sweep", n)
	}
	t.Logf("%d hook calls, %d lifecycle cycles, dropped %v", calls.Load(), cycles, e.Stats.Dropped())
}

// Four admitted calls across a fresh instance on the same outbox must
// produce exactly the original per-request call order and keys.
func TestDuplexSequenceAcrossReplacement(t *testing.T) {
	old := plugin.StopDrainTimeout
	plugin.StopDrainTimeout = 0
	t.Cleanup(func() { plugin.StopDrainTimeout = old })
	h := plugintest.New(t, nil, "")
	const rid = "duplex-controlled"
	meta := map[string]any{"execution_session_id": "socket", "request_path": "/v1/responses"}
	p := h.Plugin
	for i := range 4 {
		if i == 2 {
			if _, err := p.Handle(protocol.MethodPluginQuiesce, nil); err != nil {
				t.Fatal(err)
			}
			p = plugin.New(nil)
			t.Cleanup(p.Shutdown)
			if _, err := p.Handle(protocol.MethodPluginRegister, plugintest.Lifecycle(h.YAML)); err != nil {
				t.Fatal(err)
			}
		}
		text := fmt.Sprintf("turn-%d", i)
		body := []byte(fmt.Sprintf(`{"type":"response.create","input":%q}`, text))
		p.Hook(protocol.MethodRequestInterceptBefore, plugintest.BeforeAuth(rid, "openai-response", body, nil, meta))
		plugintest.WaitFor(t, "admitted duplex begin", func() bool { return len(h.Srv.Envelopes(h.SourceID)) > i })
		got := h.Srv.Envelopes(h.SourceID)
		r := got[i]
		var begin wire.ExchangeBegin
		if err := json.Unmarshal(r.Envelope.Body, &begin); err != nil || len(got) != i+1 || r.Status != wire.StatusOK || begin.InputSeq != uint32(i) ||
			r.Envelope.Key != wire.ExchangeBeginKey(rid, uint32(i)) || begin.ExecSessionID != "socket" {
			t.Fatalf("duplex turn %d: key=%s input_seq=%d status=%s err=%v", i, r.Envelope.Key, begin.InputSeq, r.Status, err)
		}
		found := false
		for _, hash := range r.Envelope.Refs {
			_, raw, ok := h.Srv.Piece(hash)
			if ok && string(raw) == text {
				found = true
			}
		}
		if !found {
			t.Fatalf("turn %d did not carry its own text", i)
		}
		ob, _, _ := p.Runtime()
		plugintest.WaitFor(t, "durable ack before switching", func() bool { return ob.Meta().HW == uint64(i+1) })
	}
}
