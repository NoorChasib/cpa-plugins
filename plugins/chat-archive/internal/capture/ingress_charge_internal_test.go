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
	"time"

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
	var held, sessions int64
	for len(e.Stream) > 0 {
		it := <-e.Stream
		items = append(items, it)
		held += it.Reserved + hooks.StreamItemCharge(&it)
		sessions += int64(len(it.Meta.ExecutionSessionID))
	}
	if sessions != int64(len(items))*(64<<10) || sessions > e.Pool.StreamUsed() {
		t.Fatalf("retained %d session bytes for %d items, charged %d", sessions, len(items), e.Pool.StreamUsed())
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

// TestStreamHandoffChargesResponseFields: 200 distinct streams, each a header-init whose Metadata
// carries a 64 KiB session id and one small complete response, meet a 4 MiB pool with the workers
// paused. Each stream's completion retires its segment, so only the handed-off responses keep their
// strings and Metadata. Every response handed off reserves its own fields with its body, so what the
// handoff queue holds stays inside the pool, and the streams that come once it is full are refused
// (counted); a stop's drain returns every charge. (Before, a handed-off stream response reserved its
// body and the shared headers only: all 200 were queued, holding about 12.5 MiB of Metadata against a
// few hundred KiB charged.)
func TestStreamHandoffChargesResponseFields(t *testing.T) {
	rt, e := queueRuntime(t, 1)
	const poolCap, streamCap = 4 << 20, 2 << 20
	e.Pool = hooks.NewPool(poolCap, streamCap)
	e.SetConfig(&hooks.Config{Configured: true, Capture: "full", MaxRPC: 1 << 20})
	e.Start()
	meta := map[string]any{"request_path": "/v1/responses", "execution_session_id": strings.Repeat("s", 64<<10)}
	sq := newSeqState()
	for i := 0; i < 200; i++ {
		rid := fmt.Sprintf("hf-%d", i)
		send := func(index int, body string) {
			m := map[string]any{"RequestID": rid, "SourceFormat": "openai-response", "Model": "model-x", "ChunkIndex": index, "Metadata": meta}
			if index < 0 {
				m["ResponseHeaders"] = map[string][]string{"Content-Type": {"text/event-stream"}}
			} else {
				m["Body"] = []byte(body)
			}
			e.StreamChunk(rawJSON(m))
		}
		send(-1, "")
		for j, ev := range []string{evCreated("resp_" + rid), evItem("ok"), evDone("resp_" + rid)} {
			send(j, ev)
		}
		for len(e.Stream) > 0 {
			rt.onStream(sq, <-e.Stream)
		}
		e.Complete(completeRaw(rid, "succeeded", time.Time{}, time.Now()))
		rt.onControl(sq, <-e.Control)
	}
	if len(sq.accs) != 0 {
		t.Fatalf("%d segments still open: the completions did not retire them", len(sq.accs))
	}
	var metaHeld, fields int64
	n := len(e.Handoff)
	for i := 0; i < n; i++ {
		w := <-e.Handoff
		metaHeld += int64(len(w.Response.Meta.ExecutionSessionID))
		fields += hooks.StreamResponseCharge(w.Response)
		if w.Response.Reserved < hooks.StreamResponseCharge(w.Response) {
			t.Fatalf("response %s reserved %d, below its fields' %d", w.Response.RequestID, w.Response.Reserved, hooks.StreamResponseCharge(w.Response))
		}
		e.Handoff <- w
	}
	if used := e.Pool.Used(); n == 0 || n == 200 || metaHeld > used || fields > used || used > poolCap {
		t.Fatalf("%d responses queued hold %d bytes of Metadata (%d of fields); pool %d of %d, dropped %v, other %v", n, metaHeld, fields, used,
			poolCap, e.Stats.Dropped(), e.Stats.Other())
	}
	rt.drainChannels()
	finishQueued(rt)
	balanced(t, rt, e)
}
