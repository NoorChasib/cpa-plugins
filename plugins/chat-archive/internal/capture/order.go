package capture

import (
	"sync"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/wire"
)

// The order gate (plugin 0.1.7): an exchange's begin is queued for the writer before any other
// record of its RequestID, so the outbox stores begin < response < completion per exchange.
//
// A begin is open from just before its hook sends it to Handoff or Control (hooks.Entry.BeginsOpen)
// until capture queues it for the writer or drops it (endBegin). While a RequestID has an open begin,
// its attempts, responses and completions are held here instead of being queued; the begin's
// endBegin queues them right behind it, in the order they came. Nothing waits: a held record is a
// node kept aside, and the thread that ends the begin moves it into the queue.
//
// The rules:
//   - A begin written as its metadata-only fallback (the body shed, at build or at pop) is the begin:
//     it is queued, so it releases what it held.
//   - A begin its metadata tier refused never opens, so it holds nothing; one
//     dropped after admission (a stop's drain, a failed split or build, encode_error, hold_oversize)
//     ends like a queued one. Either way the exchange's records are queued as they come.
//   - A begin whose hook opened it and then could not queue it (a full Control queue) closes without
//     endBegin. What it held is queued by the RequestID's next record or, at the latest, by the stream
//     goroutine's sweep (SweepInterval), which queues the held records of every RequestID with no open
//     begin, an entry the idle sweep evicted included (releaseClosed).
//   - A stop queues everything still held once the hook queues are drained, before the writer's
//     final flush (releaseHeld).
//
// Memory: a held record keeps exactly the budgets it was admitted against (its content-pool bytes
// and metadata-budget charge, as if queued), and the gate adds one map entry per RequestID that
// holds records. Usage records have their own keys and budget and are not gated.
type orderGate struct {
	mu   sync.Mutex
	held map[string][]writeReq
}

// gated reports whether an envelope kind is held behind its exchange's begin.
func gated(kind wire.Kind) bool {
	switch kind {
	case wire.KindExchangeAttempt, wire.KindExchangeResponse, wire.KindExchangeDone:
		return true
	}
	return false
}

// push queues r, an envelope of RequestID rid ("" for none), for the writer, or holds it while one
// of rid's begins is open. A begin is pushed straight to the queue: its caller runs it inside
// endBegin. It reports false when the queue is closed (a stop).
func (rt *Runtime) push(rid string, r writeReq) bool {
	if rid == "" || !gated(r.env.Kind) {
		return rt.q.push(r)
	}
	g := &rt.gate
	g.mu.Lock()
	defer g.mu.Unlock()
	if rt.opts.Engine.BeginsOpen(rid) > 0 {
		if g.held == nil {
			g.held = map[string][]writeReq{}
		}
		g.held[rid] = append(g.held[rid], r)
		rt.stats().Count("order_held", 1)
		return true
	}
	rt.flushHeld(rid) // records left by a begin that closed without endBegin go first
	return rt.q.push(r)
}

// endBegin ends one open begin of rid. Under the gate's lock it runs enq (the begin's enqueue; nil
// for a begin that is not written), then, once no begin of rid is open, queues the records held
// behind it in their order. It returns enq's result. The begin ends even when enq panics.
func (rt *Runtime) endBegin(rid string, enq func() bool) bool {
	g := &rt.gate
	g.mu.Lock()
	defer func() {
		if rt.opts.Engine.BeginQueued(rid) == 0 {
			rt.flushHeld(rid)
		}
		g.mu.Unlock()
	}()
	return enq != nil && enq()
}

// flushHeld queues rid's held records, in order. The caller holds the gate's lock. A record the
// closed queue refuses (a stop) is counted stopped, as a refused enqueue is.
func (rt *Runtime) flushHeld(rid string) {
	g := &rt.gate
	rs := g.held[rid]
	if len(rs) == 0 {
		return
	}
	delete(g.held, rid)
	for _, r := range rs {
		if !rt.q.push(r) {
			rt.stats().Drop("stopped")
			if r.commit != nil {
				r.commit(false)
			}
			rt.finished(r)
		}
	}
}

// releaseHeld queues every held record (a stop, once no begin can still be queued).
func (rt *Runtime) releaseHeld() {
	g := &rt.gate
	g.mu.Lock()
	defer g.mu.Unlock()
	for rid := range g.held {
		rt.flushHeld(rid)
	}
}

// releaseClosed queues the held records of every RequestID with no open begin (the stream
// goroutine's sweep).
func (rt *Runtime) releaseClosed() {
	g := &rt.gate
	g.mu.Lock()
	defer g.mu.Unlock()
	for rid := range g.held {
		if rt.opts.Engine.BeginsOpen(rid) == 0 {
			rt.flushHeld(rid)
		}
	}
}

// heldRecords returns how many records the gate holds (tests).
func (rt *Runtime) heldRecords() int {
	g := &rt.gate
	g.mu.Lock()
	defer g.mu.Unlock()
	n := 0
	for _, rs := range g.held {
		n += len(rs)
	}
	return n
}
