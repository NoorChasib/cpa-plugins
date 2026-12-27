package capture

import (
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/hooks"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/outbox"
)

// The pop-time shed (plugin 0.1.7). A queued body keeps its content-pool bytes until it is written,
// so a writer that is behind holds bodies in front of the metadata queued after them. Every body
// envelope is queued with a pre-built fallback: the same envelope built metadata only, marked
// body_budget, with no commit callback. While a shed condition holds, the writer swaps each body
// node it pops for its fallback, in place, and returns the node's pool bytes: the envelope is still
// written, in its place, so order is untouched, and the writer reaches the metadata behind the
// bodies at metadata speed. Each swap counts dropped.write_shed. The conditions:
//   - the metadata budget at or above ShedOnPermille of its capacity, until it falls below
//     ShedOffPermille;
//   - a stop in its last StopMargin before its deadline (at most half of the time the stop had).
//
// write_shedding is raised by a swap and cleared ShedFaultHold after the last one, or when the
// runtime stops (a reconfigure's replacement writer starts with it down).
//
// A shed begin has no commit callback, so the prefix map never records it: no later begin's base
// names a begin stored without its body.
var (
	ShedOnPermille  int64 = 500
	ShedOffPermille int64 = 375
	StopMargin            = 10 * time.Second
	ShedFaultHold         = 60 * time.Second
)

// shedState is the writer's shed state. Only the writer goroutine (writer, flushQueued and the swaps
// they run) touches it; Runtime.shedding publishes whether the shed holds.
type shedState struct {
	meta     bool      // the metadata condition holds (with its hysteresis)
	lastSwap time.Time // the last swap
	faultUp  bool      // write_shedding is raised
}

// stopShedAt returns, for a stop that began now with deadline finalBy, when its shed begins: StopMargin
// before the deadline, or half-way to it when the stop has less than twice StopMargin, so a short stop
// still writes bodies in its first half.
func stopShedAt(now, finalBy time.Time) time.Time {
	return finalBy.Add(-min(StopMargin, max(finalBy.Sub(now), 0)/2))
}

// shedder evaluates the shed conditions before a pop and returns the swap to run on the body nodes it
// pops, or nil. It also clears write_shedding once ShedFaultHold passed since the last swap.
func (rt *Runtime) shedder(now time.Time) func(*writeReq) {
	st := &rt.shed
	m := rt.opts.Engine.Metadata
	used, capb := m.Used(), m.Cap()
	if st.meta {
		st.meta = used*1000 >= capb*ShedOffPermille
	} else {
		st.meta = capb > 0 && used*1000 >= capb*ShedOnPermille
	}
	at := rt.shedFrom.Load()
	active := st.meta || (at != 0 && now.UnixNano() >= at)
	rt.shedding.Store(active)
	if st.faultUp && now.Sub(st.lastSwap) >= ShedFaultHold {
		st.faultUp = false
		rt.stats().SetFault("write_shedding", false)
	}
	if !active || rt.cut.Err() != nil {
		// Past the stop's cut nothing more is written: a body is counted stopped once, not swapped.
		return nil
	}
	return rt.swapFn
}

// clearShedFault lowers write_shedding when this writer raised it. StopBy calls it once the writer
// has exited.
func (rt *Runtime) clearShedFault() {
	if rt.shed.faultUp {
		rt.shed.faultUp = false
		rt.stats().SetFault("write_shedding", false)
	}
}

// shedFaultDue returns how long until write_shedding is due to clear, when it is raised.
func (rt *Runtime) shedFaultDue(now time.Time) (time.Duration, bool) {
	st := &rt.shed
	if !st.faultUp {
		return 0, false
	}
	return max(st.lastSwap.Add(ShedFaultHold).Sub(now), 0), true
}

// swap replaces a body node by its fallback in place (under the queue's lock): the pool bytes and the
// full envelope's share of the metadata charge are returned, the commit callback is dropped (a
// fallback is never recorded in the prefix map), and dropped.write_shed counts the body.
func (rt *Runtime) swap(r *writeReq) {
	if r.release != nil {
		r.release()
		r.release = nil
	}
	rt.opts.Engine.Metadata.Release(r.meta - r.fbMeta)
	r.env, r.meta, r.commit = *r.fb, r.fbMeta, nil
	r.fb, r.fbMeta = nil, 0
	rt.stats().Drop("write_shed")
	st := &rt.shed
	st.lastSwap = time.Now()
	if !st.faultUp {
		st.faultUp = true
		rt.stats().SetFault("write_shedding", true)
	}
}

// StopShedAt reports the stop's scheduled fallback threshold, or zero
// before StopBy. Shedding can still be false while a commit is stalled.
func (rt *Runtime) StopShedAt() time.Time {
	if at := rt.shedFrom.Load(); at != 0 {
		return time.Unix(0, at)
	}
	return time.Time{}
}

// Shedding reports whether the writer's last pop ran with a shed condition holding.
func (rt *Runtime) Shedding() bool { return rt.shedding.Load() }

// writeBody queues a body's envelope with its fallback (nil for none). The fallback's retained bytes
// are charged to the metadata budget at kind's admission tier, so every queued body can be shed. When
// the tier refuses them the record is past its reserve: it is refused whole, as a metadata-only record
// of its kind would be (dropped.metadata_budget, and the status counter fallback_refused), its body
// released, rather than queued with a body the shed could not swap. Returns as enqueue.
func (rt *Runtime) writeBody(rid string, env outbox.NewEnvelope, fb *outbox.NewEnvelope, kind hooks.MetaKind, commit func(bool), release func(), carried, extra int64) bool {
	var n int64
	if fb != nil {
		n = retainedBytes(*fb, 0)
		if n > EnvelopeMax || !rt.opts.Engine.ChargeMeta(kind, n) {
			if n > EnvelopeMax {
				rt.stats().Drop("hold_oversize")
			}
			rt.stats().Count("fallback_refused", 1)
			if release != nil {
				release()
			}
			return false
		}
	}
	return rt.enqueueReq(rid, env, fb, n, commit, release, carried, extra, n)
}
