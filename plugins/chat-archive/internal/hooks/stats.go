package hooks

import (
	"math/bits"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

// Hook identifies one synchronous or callback hook (heartbeat last_hook_at names).
type Hook int

// Hooks.
const (
	HookBeforeAuth Hook = iota
	HookAfterAuth
	HookResponse
	HookStreamHeaderInit
	HookStreamChunk
	HookLifecycle
	HookUsage
	HookManagement
	numHooks
)

var hookNames = [numHooks]string{"before_auth", "after_auth", "response", "stream_header_init", "stream_chunk", "lifecycle", "usage", "management"}

func (h Hook) String() string { return hookNames[h] }

// Dropped counter names, as the heartbeat and status report them. duplicate_key counts envelopes
// the outbox skipped because their key was already queued: the envelope it skipped is not stored.
var DroppedNames = []string{"body_budget", "handoff_full", "control_full", "usage_queue", "stream_overflow",
	"mask_timeout", "oversize", "oversize_rpc", "parse_error", "disk_guard", "outbox_cap", "disk_hard",
	"encode_error", "stopped", "media_fetch", "duplicate_key", "hold_oversize", "storage_unavailable",
	"metadata_budget", "write_shed"}

// OtherNames are plugin counters that are not drops. recovered_refused counts the saved counters of an
// earlier boot that the archive refused for good, so they were deleted unreported (uploader).
//
// For a RequestID that CPA reuses (an in-place WebSocket failover): reused_request_id counts
// completions written under a started_at key; lifecycle_unverified those of them written without
// lifecycle_input_seq; numbering_evicted tombstones dropped for capacity; segments_parked stream
// segments parked at a later header-init; ownership_held completions held until a candidate
// segment's owner was settled; segments_uncertain completions settled without causal evidence;
// completion_rekeyed.outbox and completion_rekeyed.archive bare completions moved to their
// started_at key because the outbox or the archive already held the bare key.
//
// metadata_budget.<kind> counts, by kind, the records the metadata budget refused (each also counts
// dropped.metadata_budget). stream_overflow_chunks counts the stream events the hooks refused (a full
// stream queue or stream budget, or a stream already truncated by an oversized or undecodable chunk or
// a stop past its drain bound; dropped.stream_overflow counts the responses that lost them).
// fallback_refused counts body records refused whole at admission because their metadata-only fallback
// could not be admitted (capture's writeBody): the fallback's tier refused its bytes (each also counts
// dropped.metadata_budget and metadata_budget.<kind>), or the fallback alone keeps more than the 32 MiB
// envelope limit (each also counts dropped.hold_oversize). No body is queued without a fallback to shed.
//
// Begins with a body, by encoding (capture.PrefixMap.Choose): begin_delta names a base and carries
// only the items after it; begin_keyframe.<reason> carries the whole history, because the conversation
// had no committed and acked base (no_base), its keyframe interval came round (interval), the longest
// shared prefix covered under half of the items (short_prefix), or a dropped.* counter changed since the
// base was built (dropped).
//
// order_held counts the records of an exchange (attempts, responses, completions) that capture held
// until the exchange's begin was queued for the writer, so the begin is stored first.
//
// drop_saves counts writes of this boot's dropped counters to the outbox (the uploader's drop-save
// loop and the save before each heartbeat). maintain_deferred counts routine maintenance passes skipped
// because the write queue was behind; maintain_forced the passes run anyway once the deferral had
// lasted its cap.
var OtherNames = []string{"state_evicted", "ignored_model_list", "recovered_refused", "reused_request_id", "lifecycle_unverified",
	"numbering_evicted", "segments_parked", "ownership_held", "segments_uncertain", "completion_rekeyed.outbox",
	"completion_rekeyed.archive", "metadata_budget.attempt", "metadata_budget.response", "metadata_budget.begin",
	"metadata_budget.completion", "stream_overflow_chunks", "fallback_refused", "begin_delta", "begin_keyframe.no_base",
	"begin_keyframe.interval", "begin_keyframe.short_prefix", "begin_keyframe.dropped", "drop_saves", "maintain_deferred",
	"maintain_forced", "order_held"}

// Stats holds every counter the plugin reports. Counters are cumulative for the plugin instance
// (one boot_id). Hook-side updates are atomics only, plus, for a drop, a non-blocking send on a
// one-slot channel (DropSignal) that costs no lock while the slot is already full.
type Stats struct {
	calls    [numHooks]atomic.Uint64
	errors   [numHooks]atomic.Uint64
	lastHook [numHooks]atomic.Int64
	lat      [numHooks]histogram
	lastUse  atomic.Int64
	dropped  map[string]*atomic.Uint64
	dropSig  chan struct{}
	other    map[string]*atomic.Uint64

	mu         sync.Mutex
	panics     map[string]uint64
	panicTypes map[string]string
	faults     map[string]bool
}

// NewStats returns zeroed counters.
func NewStats() *Stats {
	s := &Stats{dropped: map[string]*atomic.Uint64{}, dropSig: make(chan struct{}, 1), other: map[string]*atomic.Uint64{}, panics: map[string]uint64{}, panicTypes: map[string]string{}, faults: map[string]bool{}}
	for _, n := range DroppedNames {
		s.dropped[n] = new(atomic.Uint64)
	}
	for _, n := range OtherNames {
		s.other[n] = new(atomic.Uint64)
	}
	return s
}

// Drop increments dropped.<name> and signals DropSignal; unknown names are ignored.
func (s *Stats) Drop(name string) { s.DropN(name, 1) }

// DropN adds n to dropped.<name> and signals DropSignal; unknown names and n == 0 are ignored.
func (s *Stats) DropN(name string, n uint64) {
	if c := s.dropped[name]; c != nil && n > 0 {
		c.Add(n)
		select {
		case s.dropSig <- struct{}{}:
		default:
		}
	}
}

// DropSignal receives after one or more Drop calls (coalesced in one slot). The uploader persists
// the dropped counters to the outbox on it, so a crash before the next heartbeat loses no count.
func (s *Stats) DropSignal() <-chan struct{} { return s.dropSig }

// Count increments a non-drop counter.
func (s *Stats) Count(name string, n uint64) {
	if c := s.other[name]; c != nil {
		c.Add(n)
	}
}

// Dropped returns a snapshot of dropped counters.
func (s *Stats) Dropped() map[string]uint64 {
	out := make(map[string]uint64, len(s.dropped))
	for k, v := range s.dropped {
		out[k] = v.Load()
	}
	return out
}

// DroppedTotal is the sum of every dropped counter (prefix-delta keyframe rule).
func (s *Stats) DroppedTotal() uint64 {
	var t uint64
	for _, v := range s.dropped {
		t += v.Load()
	}
	return t
}

// Other returns a snapshot of the non-drop counters.
func (s *Stats) Other() map[string]uint64 {
	out := make(map[string]uint64, len(s.other))
	for k, v := range s.other {
		out[k] = v.Load()
	}
	return out
}

// Call records one hook call: count, last time, latency.
func (s *Stats) Call(h Hook, start time.Time, d time.Duration) {
	s.calls[h].Add(1)
	storeMax(&s.lastHook[h], start.UnixNano()) // overlapping hooks can finish in reverse order
	s.lat[h].add(d)
}

// HookError counts one handled internal error.
func (s *Stats) HookError(h Hook) { s.errors[h].Add(1) }

// UsageSeen records the time of the last usage record.
func (s *Stats) UsageSeen(t time.Time) { s.lastUse.Store(t.UnixNano()) }

// Panic records one recovered panic by goroutine or hook name and the panic value's type
// (fmt %T), never its value, which could hold content or a secret.
func (s *Stats) Panic(name, typ string) {
	s.mu.Lock()
	s.panics[name]++
	if len(typ) > 128 {
		typ = typ[:128]
	}
	s.panicTypes[name] = typ
	s.faults["recovered_panic"] = true
	s.mu.Unlock()
}

// PanicTypes returns the last recovered panic type per name.
func (s *Stats) PanicTypes() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]string, len(s.panicTypes))
	for k, v := range s.panicTypes {
		out[k] = v
	}
	return out
}

// SetFault raises or clears a named fault.
func (s *Stats) SetFault(name string, on bool) {
	s.mu.Lock()
	if on {
		s.faults[name] = true
	} else {
		delete(s.faults, name)
	}
	s.mu.Unlock()
}

// Faults returns the active faults, sorted.
func (s *Stats) Faults() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.faults))
	for k := range s.faults {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// HasFault reports whether a fault is active.
func (s *Stats) HasFault(name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.faults[name]
}

// Panics returns recovered panics by name.
func (s *Stats) Panics() map[string]uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]uint64, len(s.panics))
	for k, v := range s.panics {
		out[k] = v
	}
	return out
}

// HookSnapshot is the per-hook part of status and heartbeats.
type HookSnapshot struct {
	Calls       map[string]uint64
	Errors      map[string]uint64
	LastHookAt  map[string]time.Time
	P50us       map[string]uint32
	P99us       map[string]uint32
	LastUsageAt *time.Time
}

// Hooks returns the per-hook counters.
func (s *Stats) Hooks() HookSnapshot {
	hs := HookSnapshot{Calls: map[string]uint64{}, Errors: map[string]uint64{}, LastHookAt: map[string]time.Time{},
		P50us: map[string]uint32{}, P99us: map[string]uint32{}}
	for h := Hook(0); h < numHooks; h++ {
		n := hookNames[h]
		hs.Calls[n] = s.calls[h].Load()
		hs.Errors[n] = s.errors[h].Load()
		if t := s.lastHook[h].Load(); t != 0 {
			hs.LastHookAt[n] = time.Unix(0, t).UTC()
		}
		p50, p99 := s.lat[h].quantiles()
		hs.P50us[n], hs.P99us[n] = p50, p99
	}
	if t := s.lastUse.Load(); t != 0 {
		u := time.Unix(0, t).UTC()
		hs.LastUsageAt = &u
	}
	return hs
}

// histogram is a lock-free log2 latency histogram in microseconds.
type histogram struct {
	b [32]atomic.Uint64
}

func (h *histogram) add(d time.Duration) {
	us := uint64(max(d.Microseconds(), 0))
	i := bits.Len64(us)
	if i >= len(h.b) {
		i = len(h.b) - 1
	}
	h.b[i].Add(1)
}

// quantiles returns the upper bound (µs) of the buckets holding p50 and p99.
func (h *histogram) quantiles() (uint32, uint32) {
	var counts [32]uint64
	var total uint64
	for i := range h.b {
		counts[i] = h.b[i].Load()
		total += counts[i]
	}
	if total == 0 {
		return 0, 0
	}
	q := func(p float64) uint32 {
		want := uint64(float64(total)*p + 0.5)
		var run uint64
		for i, c := range counts {
			run += c
			if run >= want {
				if i == 0 {
					return 0
				}
				return uint32(1) << i
			}
		}
		return 1 << 31
	}
	return q(0.5), q(0.99)
}
