package capture

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/hooks"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/outbox"
)

// The write queue (plugin 0.1.7). It replaces 0.1.6's 16,384-slot write channel and its blocking
// 64 MiB hold budget: one mutex-guarded FIFO that no producer ever waits on. Enqueueing appends a node
// under a short critical section, wakes the writer and returns. The queue has no slot limit; what its
// nodes keep alive is charged to the budgets the hooks already admit against:
//   - a body's envelope keeps its content-pool reservation, trimmed to what the envelope retains, or
//     topped up from the pool when it retains more (non-blocking; when the top-up fails the body is
//     shed and the envelope written as metadata only, body_budget);
//   - a usage record keeps its usage-budget bytes;
//   - every other byte a queued envelope keeps (a metadata envelope's keys, JSON and callback data)
//     is charged to the metadata budget (hooks.MetaBudget).
//
// One writer pops a contiguous prefix of the FIFO per transaction, so the outbox's seq order is the
// enqueue order.

// EnvelopeMax is the most one envelope may keep beyond the budget its release returns (0.1.6's
// per-envelope ceiling). A begin or response over it is written as metadata only (body_budget); an
// envelope over it even then is not written (hold_oversize).
const EnvelopeMax = 32 << 20

// Retained-byte estimate: a fixed overhead per envelope (its queue node, the closures, the outbox's
// envelope and the commit callback's struct), and one per piece (the canon.Piece struct and its slice
// slot).
const (
	envelopeOverhead = 512
	pieceOverhead    = 96
)

// retainedBytes estimates what a queued envelope keeps alive: its keys, the body JSON's capacity,
// the refs' capacity, each piece's bytes and content type with its overhead, and extra (the commit
// callback's data). A piece's bytes are counted by length with an eighth more for the allocator's
// size classes: piecesFor copies a split's pieces into one allocation of exactly their bytes (a
// usage failure body is its own string copy), so no piece keeps a larger decoder or body buffer
// alive. TestHeldBytesCoversAllocation pins that the estimate covers the measured heap per
// envelope; TestQueueChargesDecodedBuffers and TestSpeechCeiling pin it for decoded bodies whose
// decoder buffer is far larger than the body.
func retainedBytes(env outbox.NewEnvelope, extra int64) int64 {
	n := int64(envelopeOverhead+len(env.Key)+len(env.AltKey)+cap(env.Body)+32*cap(env.Refs)+pieceOverhead*cap(env.Pieces)) + extra
	for _, p := range env.Pieces {
		n += int64(len(p.Bytes) + len(p.Bytes)/8 + len(p.ContentType))
	}
	return n
}

// heldBytes is what an envelope keeps beyond carried, the budget its release returns.
func heldBytes(env outbox.NewEnvelope, extra, carried int64) int64 {
	return max(retainedBytes(env, extra)-carried, 0)
}

// writeReq is one queued envelope. release returns the budget the envelope's bytes are counted
// against (what is left of the body's content-pool reservation once trimKept cut it down to the bytes
// the envelope retains, or a usage item's queue bytes); meta is what it holds of the metadata budget.
// The writer returns both after the outbox transaction that wrote the envelope returned, or when it
// drops the envelope, so a queued envelope's bytes stay inside the budgets until they are on disk.
// at is when the node entered the queue (unix ns; a record the order gate held, when it was released).
//
// fb is a body envelope's fallback: the same envelope built metadata only (body.dropped body_budget),
// with no commit callback, so a begin written as its fallback never becomes a prefix base. fbMeta is
// the fallback's share of meta. The writer swaps a node for its fallback in place when it pops it
// while the shed holds (shed.go).
type writeReq struct {
	env     outbox.NewEnvelope
	commit  func(inserted bool)
	release func()
	meta    int64
	at      int64
	fb      *outbox.NewEnvelope
	fbMeta  int64
}

// writeQueue is the FIFO of queued envelopes. Pushes never wait; one consumer (the writer) pops.
type writeQueue struct {
	mu     sync.Mutex
	nodes  []writeReq
	head   int
	closed bool
	ready  chan struct{} // one slot: a push since the consumer last looked
	n      atomic.Int64
	peak   hooks.Peak
}

func newWriteQueue() *writeQueue { return &writeQueue{ready: make(chan struct{}, 1)} }

// push appends r and wakes the consumer. It reports false, and keeps nothing, once the queue closed.
func (q *writeQueue) push(r writeReq) bool {
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return false
	}
	// Stamped at insertion: a record the order gate held is stamped when it is released into the
	// queue, so the head is always the oldest node and its age is time spent in this queue.
	r.at = time.Now().UnixNano()
	q.nodes = append(q.nodes, r)
	l := int64(len(q.nodes) - q.head)
	q.n.Store(l)
	q.mu.Unlock()
	q.peak.Observe(l)
	select {
	case q.ready <- struct{}{}:
	default:
	}
	return true
}

// writeGroup is the envelopes of one outbox transaction.
type writeGroup struct {
	reqs   []writeReq
	bytes  int64
	pieces bool
}

// Writer grouping: up to groupMetaEnvelopes envelopes while the group holds no pieces, else up to
// groupEnvelopes; a group stops growing once it holds groupBytes of bodies and pieces; the writer
// waits up to groupLinger for a group to fill.
var (
	groupEnvelopes     = 50
	groupMetaEnvelopes = 500
	groupBytes         = int64(32 << 20)
	groupLinger        = 25 * time.Millisecond
)

func reqBytes(r writeReq) int64 {
	n := int64(len(r.env.Body))
	for _, p := range r.env.Pieces {
		n += int64(len(p.Bytes))
	}
	return n
}

func (g *writeGroup) limit(pieces bool) int {
	if pieces {
		return groupEnvelopes
	}
	return groupMetaEnvelopes
}

// accepts reports whether r may join the group: always as its first envelope, else while the group
// is under groupBytes and under its envelope limit counting r's pieces.
func (g *writeGroup) accepts(r writeReq) bool {
	if len(g.reqs) == 0 {
		return true
	}
	return g.bytes < groupBytes && len(g.reqs) < g.limit(g.pieces || len(r.env.Pieces) > 0)
}

// full reports whether no envelope can join the group.
func (g *writeGroup) full() bool {
	return g.bytes >= groupBytes || len(g.reqs) >= g.limit(g.pieces)
}

func (g *writeGroup) add(r writeReq) {
	g.reqs = append(g.reqs, r)
	g.bytes += reqBytes(r)
	g.pieces = g.pieces || len(r.env.Pieces) > 0
}

// popInto moves the queue's head into g while g accepts it: a contiguous prefix of the FIFO. It
// reports whether the group is closed, full or stopped by a head it cannot take.
func (q *writeQueue) popInto(g *writeGroup) (closed bool) { return q.popShed(g, nil) }

// popShed is popInto that, when swap is not nil, first swaps each node it reaches that has a fallback
// for that fallback, in place, so a shed body joins the group under the metadata limit. A full group
// takes nothing, so the node after it is left unswapped: the next pop decides its shed again.
func (q *writeQueue) popShed(g *writeGroup, swap func(*writeReq)) (closed bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for q.head < len(q.nodes) {
		if g.full() {
			closed = true
			break
		}
		if swap != nil && q.nodes[q.head].fb != nil {
			swap(&q.nodes[q.head])
		}
		r := q.nodes[q.head]
		if !g.accepts(r) {
			closed = true
			break
		}
		g.add(r)
		q.nodes[q.head] = writeReq{} // the node no longer keeps the envelope
		q.head++
	}
	q.compactLocked()
	q.n.Store(int64(len(q.nodes) - q.head))
	return closed || g.full()
}

// compactLocked drops the popped slots: an empty queue starts over (and gives a large array back),
// and a queue whose popped prefix is most of its array moves its nodes down.
func (q *writeQueue) compactLocked() {
	switch {
	case q.head == len(q.nodes):
		if cap(q.nodes) > 4096 {
			q.nodes = nil
		} else {
			q.nodes = q.nodes[:0]
		}
		q.head = 0
	case q.head >= 1024 && 2*q.head >= len(q.nodes):
		n := copy(q.nodes, q.nodes[q.head:])
		clear(q.nodes[n:])
		q.nodes = q.nodes[:n]
		q.head = 0
	}
}

// close stops further pushes and returns what is still queued, in order.
func (q *writeQueue) close() []writeReq {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.closed = true
	rest := append([]writeReq(nil), q.nodes[q.head:]...)
	q.nodes, q.head = nil, 0
	q.n.Store(0)
	return rest
}

// headAt returns the oldest queued envelope's enqueue time (unix ns), 0 when the queue is empty.
func (q *writeQueue) headAt() int64 {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.head < len(q.nodes) {
		return q.nodes[q.head].at
	}
	return 0
}

// WriteQueue returns the write queue's length now and at its peak since the start.
func (rt *Runtime) WriteQueue() (now, peak int) { return int(rt.q.n.Load()), int(rt.q.peak.Max()) }

// MetadataBytes returns the metadata budget's bytes now and at its peak.
func (rt *Runtime) MetadataBytes() (now, peak int64) {
	m := rt.opts.Engine.Metadata
	return m.Used(), m.Peak()
}
