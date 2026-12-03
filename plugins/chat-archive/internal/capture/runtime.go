package capture

import (
	"context"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/hooks"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/labels"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/outbox"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/safego"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/canon"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/headers"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/wire"
)

// Drain bounds: a stop waits at most this long for the workers.
var DrainTimeout = 10 * time.Second

// WriteFunc is one outbox write attempt (Outbox.Write).
type WriteFunc func(context.Context, []outbox.NewEnvelope) (outbox.WriteResult, error)

// Test seams, read when a runtime starts; production leaves both nil. WriteSeam wraps the runtime's
// outbox write (the stall harness's writer throttle). SequencerPause is called by the stream
// goroutine before it takes each item, so a test can hold it (CPU starvation); it must return once
// its context is done, so a stop is never held by it.
var (
	WriteSeam      func(next WriteFunc) WriteFunc
	SequencerPause func(ctx context.Context)
)

// MediaSink receives media URLs for the archive's media fetch (memory only, never written).
type MediaSink interface {
	Enqueue(wire.MediaFetch) bool
}

// Options configure a capture runtime.
type Options struct {
	Engine    *hooks.Engine
	Outbox    *outbox.Outbox
	Workers   int
	HMACKeyID string
	HMACKey   []byte
	Masker    *MaskerHolder
	Limits    func() wire.Limits
	Media     MediaSink
	Labels    *labels.Cache
	Notify    func() // wakes the uploader after a commit
	Prefix    *PrefixMap
}

// Runtime is one started capture pipeline.
type Runtime struct {
	opts   Options
	prefix *PrefixMap
	// q is the write queue (queue.go): producers append without waiting, the writer pops.
	q *writeQueue
	// gate holds an exchange's other records until its begin is queued (order.go).
	gate orderGate

	pressure      atomic.Int32
	pressureByCap atomic.Bool
	maskStats     maskStats

	runCtx    context.Context // workers
	runCancel context.CancelFunc
	seqCtx    context.Context // the stream goroutine
	seqCancel context.CancelFunc
	drainCtx  context.Context
	drainStop context.CancelFunc
	wg        sync.WaitGroup
	seqWG     sync.WaitGroup
	writerWG  sync.WaitGroup
	writerCtx context.Context
	writerEnd context.CancelFunc
	// cut is the writer's outbox context: it has no deadline while the runtime runs, so the writer
	// never gives up on a stalled or failing disk, and StopBy cancels it at the stop's deadline.
	cut     context.Context
	cutStop context.CancelFunc
	// obWrite is the outbox write (Outbox.Write unless a test replaces it or WriteSeam wraps it).
	obWrite WriteFunc
	// seqPause is SequencerPause as the runtime started.
	seqPause func(ctx context.Context)

	activeStreams atomic.Int64
	streamAccum   atomic.Int64

	// The pop-time shed (shed.go): shed is the writer's state, shedding whether its last pop shed,
	// shedFrom when a stop's shed begins (unix ns, 0 while no stop is under way), swapFn rt.swap.
	shed     shedState
	shedding atomic.Bool
	shedFrom atomic.Int64
	swapFn   func(*writeReq)

	// Write-path gauges (writestats.go): the queue head's age peaks and the writer's commits.
	headAge    hooks.Peak
	wstats     writeStats
	inflightAt atomic.Int64 // the write in progress' first enqueue time (unix ns), 0 between writes
}

// finished returns a written or dropped envelope's budgets. The writer's compressed copy is made
// for one piece or envelope at a time while it inserts it and is garbage once inserted.
func (rt *Runtime) finished(r writeReq) {
	if r.release != nil {
		r.release()
	}
	rt.opts.Engine.Metadata.Release(r.meta)
}

func (rt *Runtime) stats() *hooks.Stats { return rt.opts.Engine.Stats }

func (rt *Runtime) limits() wire.Limits {
	if rt.opts.Limits != nil {
		return rt.opts.Limits()
	}
	return wire.DefaultLimits
}

// Start launches the workers, the stream goroutine and the writer.
func Start(opts Options) *Runtime {
	if opts.Prefix == nil {
		opts.Prefix = NewPrefixMap()
	}
	rt := &Runtime{opts: opts, prefix: opts.Prefix, seqPause: SequencerPause}
	if WriteSeam != nil {
		rt.obWrite = WriteSeam(opts.Outbox.Write)
	}
	rt.initContexts()
	rec := opts.Engine.Stats.Panic
	ps := opts.Outbox.Pressure()
	rt.setPressure(ps)
	for i := 0; i < max(opts.Workers, 1); i++ {
		safego.Loop(rt.runCtx, &rt.wg, "worker", rec, rt.worker)
	}
	safego.Loop(rt.seqCtx, &rt.seqWG, "stream", rec, rt.sequencer)
	safego.Loop(rt.writerCtx, &rt.writerWG, "writer", rec, rt.writer)
	return rt
}

// initContexts creates the runtime's contexts: the workers', the stream goroutine's, the drain's,
// the writer's and the writer's outbox context (cut).
func (rt *Runtime) initContexts() {
	rt.runCtx, rt.runCancel = context.WithCancel(context.Background())
	rt.seqCtx, rt.seqCancel = context.WithCancel(context.Background())
	rt.drainCtx, rt.drainStop = context.WithCancel(context.Background())
	rt.writerCtx, rt.writerEnd = context.WithCancel(context.Background())
	rt.cut, rt.cutStop = context.WithCancel(context.Background())
	if rt.q == nil {
		rt.q = newWriteQueue()
	}
	rt.swapFn = rt.swap
}

func (rt *Runtime) setPressure(ps outbox.PressureState) {
	rt.pressure.Store(int32(ps.Level))
	rt.pressureByCap.Store(ps.ByCap)
}

// Prefix returns the prefix map (dead-letter notifications).
func (rt *Runtime) Prefix() *PrefixMap { return rt.prefix }

// Stop is StopBy with no deadline but DrainTimeout.
func (rt *Runtime) Stop() { rt.StopBy(time.Time{}) }

// StopBy drains what admission let in, within DrainTimeout and before deadline (when not zero).
// The engine's admission must already be stopping, so the queues only shrink. First the stream
// goroutine processes the queued stream and control items and writes each stream still open as a
// partial response (finishStreams), while the workers keep running; then the workers process the
// queued bodies and usage items; then the writer flushes what it holds, its outbox writes also
// bounded by deadline. None of them waits on the writer: enqueueing never waits. Past the drain
// bound, unfinished bodies and whatever is still queued on the hook queues are counted stopped and
// released, never written; an exchange's completion that waited for a drained body is still queued
// for the writer. The writer's outbox context (cut) ends at deadline (or DrainTimeout): a write still
// waiting for the connection or in a retry's backoff then stops, its group and every envelope still
// queued are counted stopped.
func (rt *Runtime) StopBy(deadline time.Time) {
	bound := DrainTimeout
	finalBy := time.Now().Add(DrainTimeout)
	if !deadline.IsZero() {
		finalBy = deadline
		bound = min(bound, max(time.Until(deadline), 0))
	}
	// The writer writes queued bodies as their metadata-only fallbacks from the stop's last
	// StopMargin on (shed.go), so the metadata of everything queued goes first, as far as the
	// deadline allows.
	rt.shedFrom.Store(stopShedAt(time.Now(), finalBy).UnixNano())
	expire := time.AfterFunc(bound, rt.drainStop)
	defer expire.Stop()
	cut := time.AfterFunc(max(time.Until(finalBy), 0), rt.cutStop)
	defer func() { cut.Stop(); rt.cutStop() }()
	rt.seqCancel()
	rt.seqWG.Wait()
	rt.runCancel()
	rt.wg.Wait()
	rt.drainStop()
	rt.drainChannels()
	// Every begin is queued or dropped by now: what the order gate still holds goes to the writer.
	rt.releaseHeld()
	rt.writerEnd()
	rt.writerWG.Wait()
	// write_shedding is this writer's: the next runtime's writer starts with it down (it shares the
	// engine's faults), so it is cleared here rather than left for a clear only a later swap arms.
	rt.clearShedFault()
	// The writer flushed the queue as it exited; what is left (no writer ran, or it exited by a panic)
	// is counted stopped. The queue is closed, so nothing can be queued after this.
	for _, r := range rt.q.close() {
		rt.stats().Drop("stopped")
		if r.commit != nil {
			r.commit(false)
		}
		rt.finished(r)
	}
}

// drainChannels counts every queued item stopped and releases its reservation. When a drained
// body was the last work an exchange's completion waited for, the completion (recording the begin
// or response as not written) still goes to the writer, which is running.
func (rt *Runtime) drainChannels() {
	e := rt.opts.Engine
	for {
		select {
		case w := <-e.Handoff:
			e.Stats.Drop("stopped")
			if w.Begin != nil {
				e.Pool.Release(w.Begin.Reserved)
				rt.endBegin(w.Begin.Req.RequestID, nil)
				for _, d := range e.WorkDone(w.Begin.Req.RequestID, true, false) {
					rt.completeDeferred(d)
				}
			}
			if w.Response != nil {
				e.Pool.Release(w.Response.Reserved)
				w.Response.HeaderCharge.Unref()
				for _, d := range e.WorkDone(w.Response.RequestID, false, false) {
					rt.completeDeferred(d)
				}
			}
		case c := <-e.Control:
			e.Stats.Drop("stopped")
			e.Metadata.Release(c.Charge)
			if c.Begin != nil {
				rt.endBegin(c.Begin.Req.RequestID, nil)
			}
		case s := <-e.Stream:
			e.Stats.Drop("stopped")
			e.Pool.ReleaseStream(s.Charge)
			if s.Reserved > 0 {
				e.Pool.ReleaseStream(s.Reserved)
				e.With(s.RequestID, false, func(en *hooks.Entry) { en.StreamBytes -= s.Reserved })
			}
			// A drained item counts as done so a completion after the restart is not held for
			// it; the stream lost data, so it is truncated.
			e.ChunkDone(s.RequestID, true)
		case u := <-e.Usage:
			e.Stats.Drop("stopped")
			e.UsageDequeued(u.Bytes)
		default:
			return
		}
	}
}

// write hands an envelope of no exchange (a usage record) to the writer (enqueue) with nothing charged
// to the metadata budget yet.
func (rt *Runtime) write(env outbox.NewEnvelope, commit func(bool), release func(), carried, extra int64) bool {
	return rt.enqueue("", env, commit, release, carried, extra, 0)
}

// enqueue appends an envelope to the write queue. It never waits. It owns release (nil for envelopes
// with no budget), which returns carried bytes, and charged, the metadata-budget bytes already taken
// for the envelope (a Control item's charge from its hook): both are returned at once when the
// envelope is not queued, else by the writer once it is written or dropped. extra is the commit
// callback's data. What the envelope keeps beyond carried is its metadata charge, which charged moves
// to: what charged has over it is returned, and what it lacks (an envelope built bigger than its
// hook's estimate, say escaped JSON; one a worker built metadata only with no pool bytes to cover it)
// is admitted at its kind's tier like any metadata record, or the envelope is refused
// (metadata_budget), so the budget never passes its capacity. One that keeps more than EnvelopeMax
// is not written (hold_oversize). rid is the envelope's RequestID ("" for none): an exchange's
// attempts, responses and completion wait in the order gate while one of its begins is open (order.go);
// a begin is enqueued inside endBegin.
func (rt *Runtime) enqueue(rid string, env outbox.NewEnvelope, commit func(bool), release func(), carried, extra, charged int64) bool {
	return rt.enqueueReq(rid, env, nil, 0, commit, release, carried, extra, charged)
}

// enqueueReq is enqueue with a body envelope's fallback (fb, nil for none) whose fbMeta bytes of the
// metadata budget are already part of charged; the node keeps them on top of what env keeps.
func (rt *Runtime) enqueueReq(rid string, env outbox.NewEnvelope, fb *outbox.NewEnvelope, fbMeta int64, commit func(bool), release func(), carried, extra, charged int64) bool {
	meta := rt.opts.Engine.Metadata
	fail := func(name string) bool {
		rt.stats().Drop(name)
		if release != nil {
			release()
		}
		meta.Release(charged)
		return false
	}
	if !wire.ValidKey(env.Key) {
		return fail("encode_error")
	}
	held := heldBytes(env, extra, carried)
	if held > EnvelopeMax {
		return fail("hold_oversize")
	}
	if over := held + fbMeta - charged; over <= 0 {
		meta.Release(-over)
	} else if !rt.opts.Engine.ChargeMeta(metaKindOf(env.Kind), over) {
		if release != nil {
			release()
		}
		meta.Release(charged)
		return false // counted metadata_budget
	}
	r := writeReq{env: env, commit: commit, release: release, meta: held + fbMeta, fb: fb, fbMeta: fbMeta}
	if !rt.push(rid, r) {
		// The writer exited at a stop: nothing more can be written.
		rt.stats().Drop("stopped")
		rt.finished(r)
		return false
	}
	return true
}

// metaKindOf is an envelope kind's metadata admission tier (a usage record keeps nothing beyond its
// usage-budget bytes, so it never reaches one).
func metaKindOf(k wire.Kind) hooks.MetaKind {
	switch k {
	case wire.KindExchangeAttempt:
		return hooks.MetaAttempt
	case wire.KindExchangeBegin:
		return hooks.MetaBegin
	case wire.KindExchangeDone:
		return hooks.MetaCompletion
	}
	return hooks.MetaResponse
}

// ---- workers ----

// worker processes bodies and usage records. Usage records come first: a worker takes a queued
// usage record before it waits on both queues, so token rows are not held behind body splits. Once
// the runtime stops, the rest goes through finishWork, bounded by the drain.
func (rt *Runtime) worker(ctx context.Context) {
	e := rt.opts.Engine
	for {
		safego.Checkpoint("worker")
		if ctx.Err() != nil {
			rt.finishWork()
			return
		}
		select {
		case u := <-e.Usage:
			rt.doUsage(&u)
			continue
		default:
		}
		select {
		case <-ctx.Done():
			rt.finishWork()
			return
		case w := <-e.Handoff:
			rt.doWork(w)
		case u := <-e.Usage:
			rt.doUsage(&u)
		}
	}
}

func (rt *Runtime) doWork(w hooks.Work) {
	if w.Begin != nil {
		rt.doBegin(w.Begin)
	} else if w.Response != nil {
		rt.doResponse(w.Response)
	}
}

// finishWork runs at a stop: it processes the bodies and usage items still queued (admission is
// closed, so the queues only shrink) until they are empty or the drain deadline passed.
func (rt *Runtime) finishWork() {
	e := rt.opts.Engine
	for rt.drainCtx.Err() == nil {
		select {
		case u := <-e.Usage:
			rt.doUsage(&u)
			continue
		default:
		}
		select {
		case w := <-e.Handoff:
			rt.doWork(w)
		case u := <-e.Usage:
			rt.doUsage(&u)
		default:
			return
		}
	}
}

// poolRelease returns a func releasing n content-pool bytes (nil for n <= 0).
func (rt *Runtime) poolRelease(n int64) func() {
	if n <= 0 {
		return nil
	}
	p := rt.opts.Engine.Pool
	return func() { p.Release(n) }
}

// trimKept releases a built envelope's content-pool reservation down to the bytes the envelope
// retains (retainedBytes) and returns what is left, which the writer releases once the envelope is
// written or dropped. The reservation (BodyReserveFactor times the raw body, plus its decoded
// headers; a stream response's headers are charged with its segment instead, see handOff) covers the raw body, the decoded body and the split while the worker builds; once the
// envelope is built only its own bytes stay alive, so a queued begin or response holds about its
// envelope's size in the pool during a stall instead of four times its body. When the envelope
// retains more than its reservation, the reservation was topped up first (topUp), so the whole of it
// is kept. The caller drops its references to the raw body, the headers and the split before calling
// it, so nothing the released bytes covered stays reachable.
func (rt *Runtime) trimKept(reserved int64, env outbox.NewEnvelope, extra int64) int64 {
	keep := min(reserved, retainedBytes(env, extra))
	rt.opts.Engine.Pool.Release(reserved - keep)
	return keep
}

func (rt *Runtime) doBegin(b *hooks.Begin) {
	e := rt.opts.Engine
	rid := b.Req.RequestID
	written := false
	reserved := b.Reserved
	b.Reserved = 0
	handed := false // the reservation went to the writer with the envelope
	ended := false  // the begin ended in the order gate (endBegin)
	defer func() {
		if !handed {
			e.Pool.Release(reserved)
		}
		if !ended {
			rt.endBegin(rid, nil) // not written: the exchange's held records go on without it
		}
		b.Req.Body = nil
		for _, d := range e.WorkDone(rid, true, written) {
			rt.completeDeferred(d)
		}
	}()
	ms := rt.opts.Masker.Get()
	kept, hints, _ := headers.FilterRequest(b.Req.Headers, ms.Masker, rt.opts.HMACKeyID, rt.opts.HMACKey)
	in := canon.Input{Format: CanonFormat(b.Req.SourceFormat), Body: b.Req.Body,
		ContentType: hooks.HeaderGet(b.Req.Headers, "Content-Type"), ContentEncoding: hooks.HeaderList(b.Req.Headers, "Content-Encoding")}
	sr, err := rt.split(rt.drainCtx, in, reserved, false)
	if err != nil {
		e.Stats.Drop("stopped")
		return
	}
	env, fb, commit, err := rt.buildBeginFB(b, sr, kept, hints, true)
	if err != nil {
		return
	}
	if sr.sp != nil {
		if r, ok := rt.topUp(env, commit.bytes(), reserved, true); ok {
			reserved = r
		} else {
			// Its split outgrew its reservation by more than one envelope may keep (a highly
			// compressed body, say), or the pool cannot cover the rest: the body is shed and the
			// begin written as metadata only.
			// The pre-built fallback is that record, with what the split read from the body (its
			// input type); it is rebuilt only when there is none.
			e.Stats.Drop("body_budget")
			if fb != nil {
				env, commit = *fb, nil
			} else if env, commit, err = rt.buildBegin(b, splitResult{dropped: wire.DroppedBodyBudget}, kept, hints); err != nil {
				return
			}
			fb = nil
		}
	}
	b.Req.Body, b.Req.Headers = nil, nil
	reserved = rt.trimKept(reserved, env, commit.bytes())
	handed, ended = true, true
	written = rt.endBegin(rid, func() bool {
		return rt.writeBody(rid, env, fb, hooks.MetaBegin, rt.beginCommitted(commit), rt.poolRelease(reserved), reserved, commit.bytes())
	})
}

func (rt *Runtime) beginCommitted(c *beginCommit) func(bool) {
	if c == nil {
		return nil
	}
	return func(inserted bool) {
		if inserted {
			rt.prefix.Committed(c.conv, c.key, c.ids, c.dropped)
		}
	}
}

func (rt *Runtime) doResponse(r *hooks.Response) {
	e := rt.opts.Engine
	written := false
	reserved := r.Reserved
	r.Reserved = 0
	// A stream response's headers are its segment's map, charged once for the segment and every
	// response handed off from it (hooks.HeaderCharge); this response drops its reference with them.
	hdr := r.HeaderCharge
	r.HeaderCharge = nil
	handed := false // the reservation went to the writer with the envelope
	defer func() {
		if !handed {
			e.Pool.Release(reserved)
		}
		hdr.Unref() // nil once dropped with the headers
		r.Body = nil
		for _, d := range e.WorkDone(r.RequestID, false, written) {
			rt.completeDeferred(d)
		}
	}()
	in := canon.Input{Format: CanonFormat(r.SourceFormat), Body: r.Body, ContentType: r.ContentType, ContentEncoding: r.ContentEncoding}
	sr, err := rt.split(rt.drainCtx, in, reserved, true)
	if err != nil {
		e.Stats.Drop("stopped")
		return
	}
	env, fb, commit, urls, err := rt.buildResponseFB(r, sr, true)
	if err != nil {
		return
	}
	if sr.sp != nil {
		if rr, ok := rt.topUp(env, commit.bytes(), reserved, false); ok {
			reserved = rr
		} else {
			// As in doBegin: the body is shed and the response written as metadata only, its
			// pre-built fallback keeping the response IDs and status the split read.
			e.Stats.Drop("body_budget")
			if fb != nil {
				env, commit, urls = *fb, nil, nil
			} else if env, commit, urls, err = rt.buildResponse(r, splitResult{dropped: wire.DroppedBodyBudget}); err != nil {
				return
			}
			fb = nil
		}
	}
	// A media URL can be a slice of the decoded body; the copies keep only their own bytes.
	for i := range urls {
		urls[i].URL, urls[i].MaskedURL = strings.Clone(urls[i].URL), strings.Clone(urls[i].MaskedURL)
	}
	// ContentType and ContentEncoding are the decoded header values themselves (HeaderGet and a
	// one-line HeaderList return them unchanged), so they go with the headers: the trim returns their
	// charge while r may stay reachable (a caller that keeps the item).
	// A stream response's header charge is not trimmed: its segment may still hold the same map, and
	// the last reference returns it.
	r.Body, r.Headers, r.ContentType, r.ContentEncoding = nil, nil, "", ""
	hdr.Unref()
	hdr = nil
	reserved = rt.trimKept(reserved, env, commit.bytes())
	handed = true
	written = rt.writeBody(r.RequestID, env, fb, hooks.MetaResponse, func(inserted bool) {
		if inserted && commit != nil {
			rt.prefix.ResponseCommitted(commit.beginKey, commit.key, commit.index, commit.ids, commit.execSession, commit.responseID)
		}
	}, rt.poolRelease(reserved), reserved, commit.bytes())
	if written && rt.opts.Media != nil {
		for i, u := range urls {
			exp := time.Now().Add(time.Hour).UTC()
			if !rt.opts.Media.Enqueue(wire.MediaFetch{RequestID: r.RequestID, Ordinal: uint32(i), URL: u.URL, MaskedURL: u.MaskedURL, ExpiresAt: &exp}) {
				e.Stats.Drop("media_fetch")
			}
		}
	}
}

// doUsage writes usage.attempt. The item's usage-queue bytes stay counted until the writer wrote
// the envelope, so masked failure bodies queued for a slow writer stay inside the usage budget. What
// the envelope keeps beyond the hook's charge is charged to the usage budget too, within its capacity,
// so usage records never use the metadata budget. As at the hook, a record that keeps a failure body or
// response headers is charged only while the budget stays within the extras share; when it does not
// fit, it is rebuilt without its failure body, then without its response headers (usage_queue, once),
// and a record whose envelope does not fit even bare is not written, as one the hook could not admit.
func (rt *Runtime) doUsage(u *hooks.UsageItem) {
	e := rt.opts.Engine
	n := u.Bytes
	shed := false
	for {
		extras := u.Rec.FailureBody != "" || u.Rec.ResponseHeaders != nil
		env, err := rt.buildUsage(rt.drainCtx, u)
		if err != nil {
			if err == errStopped {
				rt.stats().Drop("stopped")
			}
			e.UsageDequeued(n)
			return
		}
		over := heldBytes(env, 0, n)
		if over <= 0 || over > EnvelopeMax || extras && e.TryUsageExtrasCharge(over) || !extras && e.TryUsageCharge(over) {
			u.Rec.FailureBody = ""
			if over > 0 && over <= EnvelopeMax {
				n += over
			} else if keep := retainedBytes(env, 0); shed && keep < n {
				e.UsageDequeued(n - keep) // the shed extras' bytes go back
				n = keep
			}
			rt.write(env, nil, func() { e.UsageDequeued(n) }, n, 0)
			return
		}
		if !shed {
			shed = true
			rt.stats().Drop("usage_queue")
		}
		switch {
		case u.Rec.FailureBody != "":
			u.Rec.FailureBody = ""
		case u.Rec.ResponseHeaders != nil:
			u.Rec.ResponseHeaders = nil
		default:
			e.UsageDequeued(n)
			return
		}
	}
}

// completeDeferred writes a completion whose Handoff work just finished.
func (rt *Runtime) completeDeferred(d *hooks.Done) {
	cs := rt.opts.Engine.FinishDeferred(d)
	rt.writeCompletion(d, cs)
}

// topUp covers what a built body envelope keeps beyond its reservation: it reserves the rest from
// the content pool without waiting (a request body within hooks.RequestPoolPermille of it) and returns
// the grown reservation. It reports false, reserving nothing, when the rest is over EnvelopeMax or
// does not fit; the caller then sheds the body (body_budget).
func (rt *Runtime) topUp(env outbox.NewEnvelope, extra, reserved int64, request bool) (int64, bool) {
	over := heldBytes(env, extra, reserved)
	if over == 0 {
		return reserved, true
	}
	if over > EnvelopeMax {
		return reserved, false
	}
	p := rt.opts.Engine.Pool
	if request && !p.TryReserveRequest(over) || !request && !p.TryReserve(over) {
		return reserved, false
	}
	return reserved + over, true
}

// writeCompletion queues a completion. Its hook's metadata charge (d.Charge) moves to its envelope,
// adjusted to the envelope's size. A stream whose overflow no handed-off response carried (cs.Overflow)
// gets its synthesized response queued first.
func (rt *Runtime) writeCompletion(d *hooks.Done, cs hooks.CompletionState) {
	if cs.Overflow {
		rt.stats().Drop("stream_overflow")
		if rt.overflowResponse(d, cs.OverflowIndex) {
			cs.Responses++
		}
	}
	charged := d.Charge
	d.Charge = 0
	env, err := rt.buildCompletion(d, cs)
	if err != nil {
		rt.opts.Engine.Metadata.Release(charged)
		return
	}
	rt.enqueue(d.Req.RequestID, env, nil, nil, 0, 0, charged)
}

// overflowResponse queues the metadata-only response of a stream that lost its header-init or every
// event since an overflow, so the exchange has a response envelope (its status and timing, marked
// truncated and body_budget) where 0.1.6 stored none. It is admitted to the metadata budget as a
// metadata-only response (refused from 75%, metadata_budget). It runs when the completion is written,
// after every Handoff item of the exchange was queued, so it follows the begin and precedes the
// completion. It reports whether the response was queued.
func (rt *Runtime) overflowResponse(d *hooks.Done, index uint32) bool {
	e := rt.opts.Engine
	r := &hooks.Response{RequestID: d.Req.RequestID, SourceFormat: d.Req.SourceFormat, Model: d.Req.Model, Index: index,
		StatusCode: 200, Stream: true, ObservedAt: d.ObservedAt, Meta: d.Req.Meta, Truncated: true}
	env, _, _, err := rt.buildResponse(r, splitResult{dropped: wire.DroppedBodyBudget})
	if err != nil {
		return false
	}
	n := heldBytes(env, 0, 0)
	if n > EnvelopeMax || !e.ChargeMeta(hooks.MetaResponse, n) {
		return false
	}
	return rt.enqueue(d.Req.RequestID, env, nil, nil, 0, 0, n)
}

// ---- writer ----

// Write retries: a group whose outbox write fails is written again, in order, after a backoff that
// doubles from RetryBackoffMin to RetryBackoffMax, for RetryWindow from its first failed attempt. It
// is dropped (disk_hard) only when an attempt that started RetryWindow or more after the first
// failure fails too. WriteAlertAfter raises write_unavailable for an attempt that has not returned.
var (
	RetryWindow     = 60 * time.Second
	RetryBackoffMin = 25 * time.Millisecond
	RetryBackoffMax = 2 * time.Second
	WriteAlertAfter = 10 * time.Second
)

// writer pops a contiguous prefix of the write queue per transaction (writeGroup), waiting up to
// groupLinger for a group to fill, and flushes it. Before each pop it evaluates the shed (shed.go):
// while a shed condition holds, each body node it pops is swapped for its metadata-only fallback in
// place. At its end it flushes everything still queued, in order and in groups, then returns; flush
// counts what the stop's cut leaves unwritten.
func (rt *Runtime) writer(ctx context.Context) {
	for {
		safego.Checkpoint("writer")
		var g writeGroup
		now := time.Now()
		full := rt.q.popShed(&g, rt.shedder(now))
		rt.notePopped(&g, now)
		if len(g.reqs) == 0 {
			// Idle: wake for a push, the stop, or write_shedding's clear time.
			var clear <-chan time.Time
			var ct *time.Timer
			if d, ok := rt.shedFaultDue(now); ok {
				ct = time.NewTimer(d)
				clear = ct.C
			}
			select {
			case <-rt.q.ready:
			case <-clear:
			case <-ctx.Done():
				if ct != nil {
					ct.Stop()
				}
				rt.flushQueued()
				return
			}
			if ct != nil {
				ct.Stop()
			}
			continue
		}
		if !full {
			timer := time.NewTimer(groupLinger)
		gather:
			for !full {
				select {
				case <-rt.q.ready:
					full = rt.q.popShed(&g, rt.shedder(time.Now()))
				case <-timer.C:
					break gather
				case <-ctx.Done():
					break gather
				}
			}
			timer.Stop()
		}
		rt.flushGroup(&g)
	}
}

// flushQueued flushes everything queued, in order and in groups (the writer's exit).
func (rt *Runtime) flushQueued() {
	for {
		var g writeGroup
		now := time.Now()
		rt.q.popShed(&g, rt.shedder(now))
		rt.notePopped(&g, now)
		if len(g.reqs) == 0 {
			return
		}
		rt.flushGroup(&g)
	}
}

// outboxWrite is one write attempt of envs, bounded only by ctx. write_unavailable is raised when
// the attempt has not returned after WriteAlertAfter, so a stalled disk alerts while it holds the
// writer.
func (rt *Runtime) outboxWrite(ctx context.Context, envs []outbox.NewEnvelope) (outbox.WriteResult, error) {
	fired := make(chan struct{})
	alert := time.AfterFunc(WriteAlertAfter, func() {
		defer close(fired)
		rt.stats().SetFault("write_unavailable", true)
	})
	defer func() {
		if !alert.Stop() {
			<-fired // the alert ran or is running: let it finish before the caller clears the fault
		}
	}()
	if rt.obWrite != nil {
		return rt.obWrite(ctx, envs)
	}
	return rt.opts.Outbox.Write(ctx, envs)
}

// flush writes one group. While the runtime runs it never gives up on a stall: an attempt has no
// timeout, and a failed attempt is retried in order (RetryWindow). Only a permanent error, pressure
// level 3 or a failure run past RetryWindow drops the group (disk_hard). Once the stop's deadline
// cut the writer's context, a group not yet written is counted stopped: the cut is checked before
// the pressure check (no file-system call after the deadline) and right before every attempt, so
// no attempt enters Outbox.Write, whose write mutex cannot be cancelled, after the deadline.
func (rt *Runtime) flush(group []writeReq) {
	// Every path out of flush, a recovered panic included, returns the group's budgets: by then
	// the envelopes are written or dropped.
	defer func() {
		for _, r := range group {
			rt.finished(r)
		}
	}()
	drop := func(name string) {
		for _, r := range group {
			rt.stats().Drop(name)
			if r.commit != nil {
				r.commit(false)
			}
		}
	}
	if rt.cut.Err() != nil {
		drop("stopped")
		return
	}
	ps := rt.opts.Outbox.Pressure()
	rt.setPressure(ps)
	if ps.Level >= outbox.PressureHard {
		drop("disk_hard")
		return
	}
	envs := make([]outbox.NewEnvelope, len(group))
	for i, r := range group {
		envs[i] = r.env
	}
	var res outbox.WriteResult
	var first time.Time // the start of the group's first failed attempt
	backoff := RetryBackoffMin
	for {
		if rt.cut.Err() != nil {
			drop("stopped")
			return
		}
		start := time.Now()
		var err error
		if res, err = rt.outboxWrite(rt.cut, envs); err == nil {
			end := time.Now()
			rt.wstats.record(end, len(envs), end.Sub(start))
			break
		}
		if rt.cut.Err() != nil {
			drop("stopped") // the stop's deadline cut the write, not the disk
			return
		}
		rt.stats().SetFault("write_unavailable", true)
		if outbox.Permanent(err) {
			drop("disk_hard")
			return
		}
		if first.IsZero() {
			first = start
		}
		end := first.Add(RetryWindow)
		if !start.Before(end) {
			drop("disk_hard") // an attempt started at or after the window's end failed too
			return
		}
		// The wait never ends past the window's end, so one attempt always starts at or after it.
		if wait := min(backoff, time.Until(end)); wait > 0 {
			t := time.NewTimer(wait)
			select {
			case <-rt.cut.Done():
				t.Stop()
				drop("stopped")
				return
			case <-t.C:
			}
		}
		backoff = min(2*backoff, RetryBackoffMax)
	}
	rt.stats().SetFault("write_unavailable", false)
	// A skipped key is an envelope that is not stored. Keys are unique per exchange part, and a new
	// plugin instance continues the open requests' numbering (hooks.Engine.Adopt), so this counts a loss.
	// A bare completion key already queued moves the completion to its started_at key instead.
	rt.stats().DropN("duplicate_key", uint64(res.Duplicates))
	rt.stats().Count("completion_rekeyed.outbox", uint64(res.Rekeyed))
	rt.stats().Count("reused_request_id", uint64(res.Rekeyed))
	inserted := make(map[string]bool, len(res.Inserted))
	for _, in := range res.Inserted {
		inserted[in.Key] = true
	}
	for _, r := range group {
		if r.commit != nil {
			r.commit(inserted[r.env.Key])
		}
		if res.Rekeyed > 0 && r.env.AltKey != "" && inserted[r.env.AltKey] && !namedLifecycle(r.env.Body) {
			// A completion built bare (so not counted at build) and stored at its started_at key.
			rt.stats().Count("lifecycle_unverified", 1)
		}
	}
	if rt.opts.Notify != nil && len(res.Inserted) > 0 {
		rt.opts.Notify()
	}
}

// ---- masking stats ----

type maskStats struct {
	mu       sync.Mutex
	bodies   uint64
	bytes    uint64
	timeouts atomic.Uint64
	lat      []float64
	byRule   map[string]uint64
}

func (m *maskStats) observe(d time.Duration, n int64, sp *canon.Split) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.bodies++
	m.bytes += uint64(max(n, 0))
	m.lat = append(m.lat, float64(d.Microseconds())/1000)
	if len(m.lat) > 1024 {
		m.lat = m.lat[len(m.lat)-1024:]
	}
	if sp != nil {
		if m.byRule == nil {
			m.byRule = map[string]uint64{}
		}
		for k, v := range sp.Hits {
			m.byRule[k] += uint64(v)
		}
	}
}

// MaskerStats returns the heartbeat masker block.
func (rt *Runtime) MaskerStats() wire.MaskerStats {
	m := &rt.maskStats
	m.mu.Lock()
	defer m.mu.Unlock()
	s := wire.MaskerStats{Bodies: m.bodies, Bytes: m.bytes, Timeouts: m.timeouts.Load(), MatchesByRule: map[string]uint64{}}
	for k, v := range m.byRule {
		s.MatchesByRule[k] = v
	}
	if rt.opts.Masker != nil && rt.opts.Masker.Memo != nil {
		s.MemoHits, s.MemoMisses = rt.opts.Masker.Memo.Hits.Load(), rt.opts.Masker.Memo.Misses.Load()
	}
	if len(m.lat) > 0 {
		l := append([]float64(nil), m.lat...)
		sort.Float64s(l)
		s.P50MS = l[len(l)/2]
		s.P99MS = l[min(len(l)-1, len(l)*99/100)]
	}
	return s
}

// Pressure returns the last pressure level the writer saw.
func (rt *Runtime) Pressure() int { return int(rt.pressure.Load()) }

// RefreshPressure recomputes pressure (maintenance, every 60 s).
func (rt *Runtime) RefreshPressure() outbox.PressureState {
	ps := rt.opts.Outbox.Pressure()
	rt.setPressure(ps)
	return ps
}

// ActiveStreams and StreamAccumBytes feed the heartbeat runtime block.
func (rt *Runtime) ActiveStreams() int64    { return rt.activeStreams.Load() }
func (rt *Runtime) StreamAccumBytes() int64 { return rt.streamAccum.Load() }
