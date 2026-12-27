package capture

// The stream goroutine's idle sweep (IdleAfter, 2 hours without a stream item) on the fake-clock rig:
// what it writes for an accumulator it retires, and when it keeps one. Every value is synthetic.

import (
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/hooks"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/wire"
)

// sweepIdle advances the rig's clock past IdleAfter and runs the stream goroutine's sweep tick.
func (r *rig) sweepIdle() {
	r.clk.advance(hooks.IdleAfter + SweepInterval)
	r.tick()
	r.rt.sweepAccs(r.sq, r.clk.Now().Add(-hooks.IdleAfter))
}

// TestIdleSweepWritesOpenResponse: a stream whose response is still open when its accumulator goes idle
// keeps what it captured: the sweep writes it as a partial response (incomplete, plugin_stopped,
// truncated, its response id kept), as a stop does. (Before, the sweep retired the open segment and the
// response was lost with no dropped.* count.)
//   - completion_refused: the completion was refused under overload (control_full), so nothing else
//     ever claims the segment.
//   - completion_after_sweep: the completion arrives after the sweep and is written with no second
//     response.
//   - completed_turn: an accumulator whose last response already ended (a WebSocket turn with no
//     completion yet) writes nothing more.
func TestIdleSweepWritesOpenResponse(t *testing.T) {
	open := func(r *rig, id string) time.Time {
		s := r.clk.step()
		r.ba(id, "turn")
		r.aa(id)
		r.chunk(id, -1, "")
		r.chunk(id, 0, evCreated("resp_"+id))
		r.chunk(id, 1, evItem("partial"))
		r.feedAttempts()
		r.feedStreams()
		return s
	}
	partial := func(t *testing.T, g got, id string) {
		t.Helper()
		x := g.resp[wire.ExchangeResponseKey(id, 0)]
		if !x.Truncated || x.ResponseID != "resp_"+id || x.TerminalStatus != "incomplete" || x.IncompleteReason != IncompleteStopped {
			t.Fatalf("swept response %+v, want the partial response truncated with its id", x)
		}
	}
	t.Run("completion_refused", func(t *testing.T) {
		r := newRig(t, rigOpts{})
		const id = "sw-open-1"
		s := open(r, id)
		full := r.e.Control
		r.e.Control = make(chan hooks.Control) // no reader, no room
		r.e.Complete(completeRaw(id, "succeeded", s, r.clk.step()))
		r.e.Control = full
		if n := r.e.Stats.Dropped()["control_full"]; n != 1 {
			t.Fatalf("control_full %d, want the completion refused", n)
		}
		r.sweepIdle()
		if len(r.sq.accs) != 0 {
			t.Fatal("the idle accumulator was kept")
		}
		partial(t, r.waitKeys(wire.ExchangeResponseKey(id, 0)), id)
	})
	t.Run("completion_after_sweep", func(t *testing.T) {
		r := newRig(t, rigOpts{})
		const id = "sw-open-2"
		s := open(r, id)
		r.sweepIdle()
		r.waitKeys(wire.ExchangeResponseKey(id, 0))
		r.complete(id, "succeeded", s, r.clk.step())
		r.feedDone(s)
		done := wire.ExchangeCompletionKey(id)
		g := r.waitKeys(done)
		partial(t, g, id)
		if len(g.resp) != 1 || g.comp[done].Responses != 1 {
			t.Fatalf("%d responses stored, completion responses %d: want the swept partial only", len(g.resp), g.comp[done].Responses)
		}
		if d := r.e.Stats.Dropped(); d["stopped"] != 0 || d["stream_overflow"] != 0 {
			t.Fatalf("dropped %v", d)
		}
	})
	t.Run("completed_turn", func(t *testing.T) {
		r := newRig(t, rigOpts{})
		const id = "sw-done"
		r.ba(id, "turn")
		r.aa(id)
		r.chunk(id, -1, "")
		r.chunk(id, 0, evCreated("resp_done"))
		r.chunk(id, 1, evItem("whole"))
		r.chunk(id, 2, evDone("resp_done"))
		r.feedAttempts()
		r.feedStreams()
		r.waitKeys(wire.ExchangeResponseKey(id, 0))
		r.beginsWritten(id)
		if r.sq.accs[id] == nil {
			t.Fatal("no completed accumulator to sweep")
		}
		r.sweepIdle()
		if r.sq.accs[id] != nil {
			t.Fatal("completed accumulator survived sweep")
		}
		if rows := r.e.Numbering(); len(rows) != 1 || rows[0].RequestID != id || rows[0].NextResponse != 1 {
			t.Fatalf("sweep changed response numbering: %+v", rows)
		}
		waitWriterPublished(t, r.rt)
		r.noDuplicates()
		g := r.read()
		x := g.resp[wire.ExchangeResponseKey(id, 0)]
		if len(g.resp) != 1 || x.Truncated || x.TerminalStatus != "completed" || len(r.e.Handoff) != 0 {
			t.Fatalf("after the sweep: %d responses, response 0 %+v", len(g.resp), x)
		}
	})
}

// TestIdleSweepKeepsAccumulatorForRecentCompletion: a stream's accumulator last fed just under
// IdleAfter ago holds a completion that waits for the stream's last queued chunk. At the next sweep
// tick the accumulator is past IdleAfter, but its completion is recent: the accumulator is kept, and
// once the chunk is processed the completion and the whole response are written. (Before, the sweep
// dropped the accumulator with its completion, counted stopped, and wrote the response truncated.)
func TestIdleSweepKeepsAccumulatorForRecentCompletion(t *testing.T) {
	r := newRig(t, rigOpts{})
	const id = "sw-recent"
	s := r.clk.step()
	r.ba(id, "turn")
	r.aa(id)
	r.chunk(id, -1, "")
	r.chunk(id, 0, evCreated("resp_recent"))
	r.chunk(id, 1, evItem("whole"))
	r.feedAttempts()
	r.feedStreams()
	r.clk.advance(hooks.IdleAfter - 30*time.Second)
	r.chunk(id, 2, evDone("resp_recent")) // queued, not yet processed
	r.complete(id, "succeeded", s, r.clk.step())
	r.feedDone(s)
	if len(r.sq.pend[id]) != 1 {
		t.Fatal("the completion was not held for its queued chunk")
	}
	r.clk.advance(SweepInterval)
	r.tick()
	r.rt.sweepAccs(r.sq, r.clk.Now().Add(-hooks.IdleAfter))
	if r.sq.accs[id] == nil || len(r.sq.pend[id]) != 1 {
		t.Fatalf("the sweep dropped the accumulator (stopped %d)", r.e.Stats.Dropped()["stopped"])
	}
	r.feedStreams()
	done := wire.ExchangeCompletionKey(id)
	g := r.waitKeys(wire.ExchangeResponseKey(id, 0), done)
	if x := g.resp[wire.ExchangeResponseKey(id, 0)]; x.Truncated || x.TerminalStatus != "completed" || g.comp[done].Responses != 1 {
		t.Fatalf("response %+v, completion responses %d", x, g.comp[done].Responses)
	}
	if n := r.e.Stats.Dropped()["stopped"]; n != 0 {
		t.Fatalf("stopped %d", n)
	}
}
