package capture

// stream_overflow per response (plugin 0.1.7). The hooks count each refused stream event as the
// status counter stream_overflow_chunks and mark the stream; dropped.stream_overflow counts the
// stream's loss once: with the first response handed off after it, with a synthesized metadata-only
// response when no response carried it, or at the next header-init. The rig runs the real hooks and
// feeds the sequencer in the test's order; a full stream queue is a Stream channel with no room.
// Every value is synthetic.

import (
	"slices"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/hooks"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/wire"
)

// refused runs fn with the stream queue full: every stream event its hooks send is refused.
func (r *rig) refused(fn func()) {
	full := r.e.Stream
	r.e.Stream = make(chan hooks.StreamItem) // no reader, no room
	defer func() { r.e.Stream = full }()
	fn()
}

// overflowCounts returns dropped.stream_overflow and stream_overflow_chunks.
func (r *rig) overflowCounts() (responses, chunks uint64) {
	return r.e.Stats.Dropped()["stream_overflow"], r.counter("stream_overflow_chunks")
}

// seqOrder requires keys stored in this seq order.
func (r *rig) seqOrder(keys ...string) {
	r.t.Helper()
	all := pendingKeys(r.t, r.ob)
	last := -1
	for _, k := range keys {
		i := slices.Index(all, k)
		if i <= last {
			r.t.Fatalf("%s at seq position %d, after %d; stored %v", k, i, last, all)
		}
		last = i
	}
}

// TestStreamOverflowPerResponseHTTP: an HTTP stream that loses its later events stores its partial
// response, truncated, and counts stream_overflow once however many events were refused; one that
// loses its header-init and every event gets a synthesized metadata-only response (truncated,
// body_budget) between its begin and its completion, counted once.
func TestStreamOverflowPerResponseHTTP(t *testing.T) {
	t.Run("partial", func(t *testing.T) {
		r := newRig(t, rigOpts{httpStream: true})
		const id = "ov-http-1"
		s := r.clk.step()
		r.ba(id, "turn")
		r.aa(id)
		r.chunk(id, -1, "")
		r.chunk(id, 0, evCreated("resp_ov1"))
		r.chunk(id, 1, evItem("kept"))
		r.refused(func() { r.chunk(id, 2, evItem("lost")) })
		r.chunk(id, 3, evItem("lost too")) // refused: the stream is truncated
		r.chunk(id, 4, evDone("resp_ov1"))
		r.complete(id, "succeeded", s, r.clk.step())
		r.feedAttempts()
		r.feedStreams()
		r.feedDone(s)
		done := wire.ExchangeCompletionKey(id)
		g := r.waitKeys(wire.ExchangeResponseKey(id, 0), done)
		if begin := g.begin[wire.ExchangeBeginKey(id, 0)]; begin.Transport != "http" || begin.ExecSessionID != "" || !begin.Stream {
			t.Fatalf("expected an HTTP stream, got transport %q session %q stream %t", begin.Transport, begin.ExecSessionID, begin.Stream)
		}
		if resp, chunks := r.overflowCounts(); resp != 1 || chunks != 3 {
			t.Fatalf("stream_overflow %d (want 1), stream_overflow_chunks %d (want 3)", resp, chunks)
		}
		x := g.resp[wire.ExchangeResponseKey(id, 0)]
		if !x.Truncated || x.ResponseID != "resp_ov1" || len(g.resp) != 1 || g.comp[done].Responses != 1 {
			t.Fatalf("response %+v, responses stored %d, completion responses %d", x, len(g.resp), g.comp[done].Responses)
		}
		r.seqOrder(wire.ExchangeBeginKey(id, 0), wire.ExchangeResponseKey(id, 0), done)
		r.noDuplicates()
	})
	t.Run("lost_everything", func(t *testing.T) {
		r := newRig(t, rigOpts{httpStream: true})
		const id = "ov-http-2"
		s := r.clk.step()
		r.ba(id, "turn")
		r.aa(id)
		r.refused(func() { r.chunk(id, -1, "") })
		r.chunk(id, 0, evCreated("resp_ov2"))
		r.chunk(id, 1, evDone("resp_ov2"))
		r.complete(id, "succeeded", s, r.clk.step())
		if len(r.streams) != 0 {
			t.Fatalf("%d stream items queued after a lost header-init", len(r.streams))
		}
		r.feedAttempts()
		r.feedDone(s)
		done := wire.ExchangeCompletionKey(id)
		g := r.waitKeys(wire.ExchangeResponseKey(id, 0), done)
		if begin := g.begin[wire.ExchangeBeginKey(id, 0)]; begin.Transport != "http" || begin.ExecSessionID != "" || !begin.Stream {
			t.Fatalf("expected an HTTP stream, got transport %q session %q stream %t", begin.Transport, begin.ExecSessionID, begin.Stream)
		}
		if resp, chunks := r.overflowCounts(); resp != 1 || chunks != 3 {
			t.Fatalf("stream_overflow %d (want 1), stream_overflow_chunks %d (want 3)", resp, chunks)
		}
		x := g.resp[wire.ExchangeResponseKey(id, 0)]
		if !x.Truncated || !x.Stream || x.Body.Dropped != wire.DroppedBodyBudget || len(g.resp) != 1 || g.comp[done].Responses != 1 {
			t.Fatalf("synthesized response %+v, responses stored %d, completion responses %d", x, len(g.resp), g.comp[done].Responses)
		}
		r.seqOrder(wire.ExchangeBeginKey(id, 0), wire.ExchangeResponseKey(id, 0), done)
		r.settled()
		if r.e.Metadata.Used() != 0 {
			t.Fatalf("metadata budget %d after settling", r.e.Metadata.Used())
		}
	})
}

// TestStreamOverflowPerResponseDuplex: a duplex RequestID's turns share one stream. A loss in its
// second turn counts once and marks only the response that carried it; the first turn's response,
// handed off before the loss, stays whole. When the loss took the whole second turn and every turn
// after it, the lifecycle gets one synthesized response, not one per lost turn.
func TestStreamOverflowPerResponseDuplex(t *testing.T) {
	turn1 := func(r *rig, id string) time.Time {
		s := r.clk.step()
		r.ba(id, "turn")
		r.aa(id)
		r.chunk(id, -1, "")
		r.chunk(id, 0, evCreated("resp_d1"))
		r.chunk(id, 1, evItem("first"))
		r.chunk(id, 2, evDone("resp_d1"))
		r.feedAttempts()
		r.feedStreams()
		return s
	}
	t.Run("partial_second_turn", func(t *testing.T) {
		r := newRig(t, rigOpts{})
		const id = "ov-duplex-1"
		s := turn1(r, id)
		r.chunk(id, 3, evCreated("resp_d2"))
		r.refused(func() { r.chunk(id, 4, evItem("lost")) })
		r.chunk(id, 5, evDone("resp_d2"))
		r.chunk(id, 6, evCreated("resp_d3"))
		r.chunk(id, 7, evDone("resp_d3"))
		r.complete(id, "succeeded", s, r.clk.step())
		r.feedStreams()
		r.feedDone(s)
		done := wire.ExchangeCompletionKey(id)
		g := r.waitKeys(wire.ExchangeResponseKey(id, 0), wire.ExchangeResponseKey(id, 1), done)
		if resp, chunks := r.overflowCounts(); resp != 1 || chunks != 4 {
			t.Fatalf("stream_overflow %d (want 1), stream_overflow_chunks %d (want 4)", resp, chunks)
		}
		first, second := g.resp[wire.ExchangeResponseKey(id, 0)], g.resp[wire.ExchangeResponseKey(id, 1)]
		if first.Truncated || first.ResponseID != "resp_d1" || !second.Truncated || second.ResponseID != "resp_d2" {
			t.Fatalf("first %+v, second %+v", first, second)
		}
		if len(g.resp) != 2 || g.comp[done].Responses != 2 {
			t.Fatalf("responses stored %d, completion responses %d", len(g.resp), g.comp[done].Responses)
		}
		r.seqOrder(wire.ExchangeBeginKey(id, 0), wire.ExchangeResponseKey(id, 0), done)
		r.seqOrder(wire.ExchangeBeginKey(id, 0), wire.ExchangeResponseKey(id, 1), done)
	})
	t.Run("lost_turns_after_first", func(t *testing.T) {
		r := newRig(t, rigOpts{})
		const id = "ov-duplex-2"
		s := turn1(r, id)
		r.refused(func() { r.chunk(id, 3, evCreated("resp_d2")) })
		r.chunk(id, 4, evDone("resp_d2"))
		r.chunk(id, 5, evCreated("resp_d3"))
		r.chunk(id, 6, evDone("resp_d3"))
		r.complete(id, "succeeded", s, r.clk.step())
		r.feedStreams()
		r.feedDone(s)
		done := wire.ExchangeCompletionKey(id)
		g := r.waitKeys(wire.ExchangeResponseKey(id, 0), wire.ExchangeResponseKey(id, 1), done)
		if resp, chunks := r.overflowCounts(); resp != 1 || chunks != 4 {
			t.Fatalf("stream_overflow %d (want 1), stream_overflow_chunks %d (want 4)", resp, chunks)
		}
		first, synth := g.resp[wire.ExchangeResponseKey(id, 0)], g.resp[wire.ExchangeResponseKey(id, 1)]
		if first.Truncated || first.ResponseID != "resp_d1" || !synth.Truncated || synth.Body.Dropped != wire.DroppedBodyBudget || synth.ResponseID != "" {
			t.Fatalf("first %+v, synthesized %+v", first, synth)
		}
		if len(g.resp) != 2 || g.comp[done].Responses != 2 {
			t.Fatalf("responses stored %d, completion responses %d", len(g.resp), g.comp[done].Responses)
		}
		r.seqOrder(wire.ExchangeBeginKey(id, 0), wire.ExchangeResponseKey(id, 0), wire.ExchangeResponseKey(id, 1), done)
	})
}

// TestStreamOverflowResetAtHeaderInit: the overflow mark resets at the next header-init. A bootstrap
// retry (no before-auth since the loss) after its first attempt lost an event counts that loss once,
// at the header-init, and the retry's own response is whole: not truncated, counted no further, and
// no synthesized response.
func TestStreamOverflowResetAtHeaderInit(t *testing.T) {
	r := newRig(t, rigOpts{})
	const id = "ov-reset"
	s := r.clk.step()
	r.ba(id, "turn")
	r.aa(id)
	r.chunk(id, -1, "")
	r.refused(func() { r.chunk(id, 0, evCreated("resp_try1")) })
	var overflow bool
	var losses int
	r.e.With(id, false, func(en *hooks.Entry) { overflow, losses = en.Overflow, len(en.Losses) })
	if resp, _ := r.overflowCounts(); !overflow || losses != 1 || resp != 0 {
		t.Fatalf("after the loss: overflow %v losses %d stream_overflow %d", overflow, losses, resp)
	}
	r.chunk(id, -1, "") // the retry's header-init
	r.e.With(id, false, func(en *hooks.Entry) { overflow, losses = en.Overflow, len(en.Losses) })
	if resp, chunks := r.overflowCounts(); overflow || losses != 0 || resp != 1 || chunks != 1 {
		t.Fatalf("after the header-init: overflow %v losses %d stream_overflow %d chunks %d", overflow, losses, resp, chunks)
	}
	r.chunk(id, 0, evCreated("resp_try2"))
	r.chunk(id, 1, evItem("retry"))
	r.chunk(id, 2, evDone("resp_try2"))
	r.complete(id, "succeeded", s, r.clk.step())
	r.feedAttempts()
	r.feedStreams()
	r.feedDone(s)
	done := wire.ExchangeCompletionKey(id)
	g := r.waitKeys(wire.ExchangeResponseKey(id, 0), done)
	if x := g.resp[wire.ExchangeResponseKey(id, 0)]; x.Truncated || x.ResponseID != "resp_try2" || len(g.resp) != 1 || g.comp[done].Responses != 1 {
		t.Fatalf("retry response %+v, responses stored %d, completion responses %d", x, len(g.resp), g.comp[done].Responses)
	}
	if resp, _ := r.overflowCounts(); resp != 1 {
		t.Fatalf("stream_overflow %d after the retry, want 1", resp)
	}
}

// TestStreamOverflowSpansTheLoss: a loss is carried only by a response that was
// open when the hooks refused the event.
//   - delayed_terminal: a duplex RequestID's first turn ends in events still queued when the hooks
//     refuse every event of its second turn. The first turn's response, handed off after the loss, is
//     whole; the second turn gets the synthesized response, counted once. (Before, the first response
//     took the loss, marked truncated, and the second turn had no response.)
//   - later_header_init: a reused RequestID's first lifecycle loses an event; the next lifecycle's
//     before-auth and header-init reach the hooks before the first completion is processed. The first
//     lifecycle's partial response still carries the loss (truncated, counted once) and the second's
//     response is whole. (Before, the header-init counted the loss and reset it, so the partial response
//     was stored as if whole.)
func TestStreamOverflowSpansTheLoss(t *testing.T) {
	t.Run("delayed_terminal", func(t *testing.T) {
		r := newRig(t, rigOpts{})
		const id = "ov-span-1"
		s := r.clk.step()
		r.ba(id, "turn")
		r.aa(id)
		r.chunk(id, -1, "")
		r.chunk(id, 0, evCreated("resp_s1"))
		r.chunk(id, 1, evItem("first"))
		r.chunk(id, 2, evDone("resp_s1")) // queued, not yet processed
		r.refused(func() { r.chunk(id, 3, evCreated("resp_s2")) })
		r.chunk(id, 4, evItem("lost"))
		r.chunk(id, 5, evDone("resp_s2"))
		r.complete(id, "succeeded", s, r.clk.step())
		r.feedAttempts()
		r.feedStreams()
		r.feedDone(s)
		done := wire.ExchangeCompletionKey(id)
		g := r.waitKeys(wire.ExchangeResponseKey(id, 0), wire.ExchangeResponseKey(id, 1), done)
		if resp, chunks := r.overflowCounts(); resp != 1 || chunks != 3 {
			t.Fatalf("stream_overflow %d (want 1), stream_overflow_chunks %d (want 3)", resp, chunks)
		}
		first, synth := g.resp[wire.ExchangeResponseKey(id, 0)], g.resp[wire.ExchangeResponseKey(id, 1)]
		if first.Truncated || first.ResponseID != "resp_s1" || !synth.Truncated || synth.Body.Dropped != wire.DroppedBodyBudget {
			t.Fatalf("first %+v, synthesized %+v", first, synth)
		}
		if len(g.resp) != 2 || g.comp[done].Responses != 2 {
			t.Fatalf("responses stored %d, completion responses %d", len(g.resp), g.comp[done].Responses)
		}
		r.seqOrder(wire.ExchangeBeginKey(id, 0), wire.ExchangeResponseKey(id, 0), wire.ExchangeResponseKey(id, 1), done)
	})
	t.Run("later_header_init", func(t *testing.T) {
		r := newRig(t, rigOpts{})
		s1 := r.l1()
		r.chunk(rid, 1, evItem("partial"))
		r.refused(func() { r.chunk(rid, 2, evItem("lost")) })
		c1 := r.clk.step()
		s2 := r.l2Start()
		r.l2End()
		r.complete(rid, "failed", s1, c1)
		r.complete(rid, "succeeded", s2, r.clk.step())
		r.feedAttempts()
		r.feedStreams()
		r.feedDone(s1)
		r.feedDone(s2)
		g := r.waitFor("both lifecycles' responses", func(g got) bool {
			return len(g.respByID("resp_l1")) == 1 && len(g.respByID("resp_l2")) == 1 && len(g.comp) == 2
		})
		if resp, _ := r.overflowCounts(); resp != 1 {
			t.Fatalf("stream_overflow %d, want 1", resp)
		}
		if l1, l2 := g.respByID("resp_l1")[0], g.respByID("resp_l2")[0]; !l1.Truncated || l2.Truncated {
			t.Fatalf("first lifecycle's response truncated %v (want true), second's %v (want false)", l1.Truncated, l2.Truncated)
		}
		if len(g.resp) != 2 {
			t.Fatalf("stored %v", g.keys)
		}
		r.noDuplicates()
	})
}

// TestStreamOverflowCanceledHiddenTurn: the canceled variant of delayed_terminal. The newest segment
// ended before the cancel, which alone reads as a delivered WebSocket turn (rewritten to succeeded,
// 200), but the overflow hid the turn after it: the completion takes that loss, so its cancel stands
// (canceled, its own status code) and the lost turn gets the synthesized response. (Before, the
// completion was rewritten to succeeded with 200 and still carried the synthesized truncated response.)
func TestStreamOverflowCanceledHiddenTurn(t *testing.T) {
	run := func(t *testing.T, hidden bool) wire.ExchangeCompletion {
		r := newRig(t, rigOpts{})
		const id = "ov-cancel"
		s := r.clk.step()
		r.ba(id, "turn")
		r.aa(id)
		r.chunk(id, -1, "")
		r.chunk(id, 0, evCreated("resp_c1"))
		r.chunk(id, 1, evItem("first"))
		r.chunk(id, 2, evDone("resp_c1"))
		if hidden {
			r.refused(func() { r.chunk(id, 3, evCreated("resp_c2")) })
			r.chunk(id, 4, evDone("resp_c2"))
		}
		r.complete(id, "canceled", s, r.clk.step())
		r.feedAttempts()
		r.feedStreams()
		r.feedDone(s)
		done := wire.ExchangeCompletionKey(id)
		want := []string{wire.ExchangeResponseKey(id, 0), done}
		if hidden {
			want = append(want, wire.ExchangeResponseKey(id, 1))
		}
		g := r.waitKeys(want...)
		if first := g.resp[wire.ExchangeResponseKey(id, 0)]; first.Truncated || first.ResponseID != "resp_c1" {
			t.Fatalf("first %+v", first)
		}
		if hidden {
			if synth := g.resp[wire.ExchangeResponseKey(id, 1)]; !synth.Truncated || synth.Body.Dropped != wire.DroppedBodyBudget {
				t.Fatalf("synthesized %+v", synth)
			}
		}
		return g.comp[done]
	}
	t.Run("hidden_turn", func(t *testing.T) {
		if c := run(t, true); c.Outcome != "canceled" || c.StatusCode != 0 || c.Responses != 2 {
			t.Fatalf("completion outcome %q status %d responses %d; want canceled, 0, 2", c.Outcome, c.StatusCode, c.Responses)
		}
	})
	t.Run("delivered", func(t *testing.T) {
		// Control: with no loss the delivered turn's cancel is still recorded as CPA's success.
		if c := run(t, false); c.Outcome != "succeeded" || c.StatusCode != 200 || c.Responses != 1 {
			t.Fatalf("completion outcome %q status %d responses %d; want succeeded, 200, 1", c.Outcome, c.StatusCode, c.Responses)
		}
	})
}

// TestStreamOverflowRetryCompletesFirst: a reused RequestID's first lifecycle loses its header-init
// (and so every event); the retry streams whole and its completion is processed first. The retry's
// completion leaves the first lifecycle's loss alone (it was refused before the retry started) and
// keeps the entry for it, though the first lifecycle holds no segment; the first lifecycle's
// completion then takes it with a synthesized response. (Before, the retry's completion took the loss
// because it predates the retry's CompletedAt, so the retry got the synthesized response, the entry
// closed and the first lifecycle got none.)
func TestStreamOverflowRetryCompletesFirst(t *testing.T) {
	r := newRig(t, rigOpts{})
	s1 := r.clk.step()
	r.ba(rid, "turn")
	r.aa(rid)
	r.refused(func() { r.chunk(rid, -1, "") })
	r.chunk(rid, 0, evCreated("resp_l1")) // refused: the stream lost its header-init
	c1 := r.clk.step()
	s2 := r.l2Start()
	r.l2End()
	r.complete(rid, "failed", s1, c1)
	r.complete(rid, "succeeded", s2, r.clk.step())
	r.feedAttempts()
	r.feedStreams()
	// The retry's response is written and its worker done, so the retry's completion is taken at
	// once, before the first lifecycle's (deferred completions are taken in started_at order).
	r.waitFor("the retry's response", func(g got) bool { return len(g.respByID("resp_l2")) == 1 })
	r.beginsWritten(rid)
	r.feedDone(s2)
	r.waitFor("the retry's completion", func(g got) bool { _, ok := g.comp[wire.ExchangeCompletionKeyAt(rid, s2)]; return ok })
	r.feedDone(s1)
	bare, at2 := wire.ExchangeCompletionKey(rid), wire.ExchangeCompletionKeyAt(rid, s2)
	g := r.waitFor("both completions", func(g got) bool {
		_, b := g.comp[bare]
		_, a := g.comp[at2]
		return b && a
	})
	if resp, _ := r.overflowCounts(); resp != 1 {
		t.Fatalf("stream_overflow %d, want 1", resp)
	}
	if c := g.comp[at2]; c.Responses != 1 {
		t.Fatalf("retry's completion counts %d responses, want its own 1", c.Responses)
	}
	if c := g.comp[bare]; c.Responses != 1 {
		t.Fatalf("first lifecycle's completion counts %d responses, want the synthesized 1", c.Responses)
	}
	var synth, whole int
	for _, x := range g.resp {
		switch {
		case x.ResponseID == "resp_l2" && !x.Truncated:
			whole++
		case x.ResponseID == "" && x.Truncated && x.Body.Dropped == wire.DroppedBodyBudget:
			synth++
		}
	}
	if whole != 1 || synth != 1 || len(g.resp) != 2 {
		t.Fatalf("retry's whole response %d, synthesized %d, stored %v", whole, synth, g.keys)
	}
	r.noDuplicates()
}
