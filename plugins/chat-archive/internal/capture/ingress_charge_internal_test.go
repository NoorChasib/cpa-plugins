package capture

// The ingress queues hold more than bodies: a stream item keeps its decoded strings and Metadata (a
// header-init its headers too), and a handoff item its request or response fields. These tests give
// tiny bodies a large Metadata string with the sequencer and the workers paused, and check that what
// the queues hold stays inside the budgets they are charged to, and that taking or draining the items
// returns every charge. Every value is synthetic.

import (
	"fmt"
	"strings"
	"testing"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/hooks"
)

// TestIngressQueuesChargeMetadata: 200 stream chunks and 200 before-auths with a 4-byte body and a
// 64 KiB session id (about 12.5 MiB each) meet a 4 MiB pool with a 2 MiB stream sub-budget. The queued
// stream items' bodies and fields stay within the stream sub-budget and the queued begins' fields within
// the pool, the rest refused (stream_overflow_chunks, body_budget). The sequencer taking a stream item
// returns its field charge and keeps only the body as assembled state; a stop's drain returns the rest.
// (Before, the queues held every item: chunks and begins reserved their bodies and headers only.)
func TestIngressQueuesChargeMetadata(t *testing.T) {
	rt, e := queueRuntime(t, 1)
	const poolCap, streamCap = 4 << 20, 2 << 20
	e.Pool = hooks.NewPool(poolCap, streamCap)
	e.SetConfig(&hooks.Config{Configured: true, Capture: "full", MaxRPC: 1 << 20})
	e.Start()
	meta := map[string]any{"request_path": "/v1/responses", "execution_session_id": strings.Repeat("s", 64<<10)}

	// Stream: one header-init, then small payload chunks, all of one RequestID.
	e.StreamChunk(rawJSON(map[string]any{"RequestID": "im-s", "SourceFormat": "openai-response", "Model": "model-x",
		"ChunkIndex": -1, "ResponseHeaders": map[string][]string{"Content-Type": {"text/event-stream"}}, "Metadata": meta}))
	for i := 0; i < 200; i++ {
		e.StreamChunk(rawJSON(map[string]any{"RequestID": "im-s", "SourceFormat": "openai-response", "Model": "model-x",
			"ChunkIndex": i, "Body": []byte("abcd"), "Metadata": meta}))
	}
	var items []hooks.StreamItem
	var held int64
	for len(e.Stream) > 0 {
		it := <-e.Stream
		items = append(items, it)
		held += it.Reserved + hooks.StreamItemCharge(&it)
	}
	if held > streamCap || e.Pool.StreamUsed() != held {
		t.Fatalf("%d stream items hold %d bytes, stream sub-budget %d of %d", len(items), held, e.Pool.StreamUsed(), streamCap)
	}
	if e.Stats.Other()["stream_overflow_chunks"] == 0 || len(items) < 2 {
		t.Fatalf("%d of 201 stream items queued, %d refused", len(items), e.Stats.Other()["stream_overflow_chunks"])
	}

	// Handoff: small request bodies whose Metadata is large.
	for i := 0; i < 200; i++ {
		e.BeforeAuth(rawJSON(map[string]any{"RequestID": fmt.Sprintf("im-b-%d", i), "SourceFormat": "claude",
			"Body": []byte(`{"a":1}`), "Metadata": meta}))
	}
	var begins int64
	for i, n := 0, len(e.Handoff); i < n; i++ {
		w := <-e.Handoff
		begins += hooks.BeginCharge(w.Begin)
		e.Handoff <- w
	}
	if begins > poolCap || e.Pool.Used() > poolCap || e.Stats.Dropped()["body_budget"] == 0 {
		t.Fatalf("%d begins hold %d bytes of fields; pool %d of %d, body_budget %d", len(e.Handoff), begins, e.Pool.Used(), poolCap,
			e.Stats.Dropped()["body_budget"])
	}

	// The sequencer takes the header-init and one chunk: their field charges come back, the chunk's
	// body stays as the segment's assembled state.
	sq := newSeqState()
	rt.onStream(sq, items[0])
	rt.onStream(sq, items[1])
	var rest int64
	for _, it := range items[2:] {
		rest += it.Reserved + it.Charge
		e.Stream <- it
	}
	if got, want := e.Pool.StreamUsed(), rest+items[1].Reserved; got != want {
		t.Fatalf("stream sub-budget %d after taking two items, want queued %d + assembled %d", got, rest, items[1].Reserved)
	}
	// A stop drains the queues: everything they held is returned; the segment keeps its state.
	rt.drainChannels()
	if got, want := e.Pool.StreamUsed(), items[1].Reserved; got != want || e.Pool.Used() != want {
		t.Fatalf("after the drain: stream %d, pool %d; want only the segment's %d", got, e.Pool.Used(), want)
	}
}
