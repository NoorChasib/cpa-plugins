package hooks

import (
	"sync/atomic"
	"unsafe"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/protocol"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/wire"
)

// The metadata budget (plugin 0.1.7). It bounds the bytes of the records that carry no body: the
// Control items the hooks queue (attempts, metadata-only begins and responses, completions), and the
// envelopes built from them while they wait for the writer. A Control item is charged at its hook,
// before its non-blocking send, so the Control queue is bounded by bytes as well as by slots.
//
// Admission is tiered by kind, so the most valuable records are refused last: attempts and
// metadata-only responses are refused once the budget would pass 75%, begins once it would pass
// 87.5%, completions only at 100%. A refusal counts dropped.metadata_budget (a whole envelope) and
// metadata_budget.<kind>.
//
// An admitted record's charge moves to its envelope once built (capture's enqueue): what the envelope
// keeps less is released, and what it keeps more (escaped JSON, say) is admitted at the record's tier
// again (TryCharge) or the record is refused, so the budget never passes its capacity. Adjust, which
// never refuses, is left for tests.

// MetaKind is a metadata record's admission tier.
type MetaKind int

// Metadata kinds, lowest tier first.
const (
	MetaAttempt MetaKind = iota
	MetaResponse
	MetaBegin
	MetaCompletion
	numMetaKinds
)

var metaKindNames = [numMetaKinds]string{"attempt", "response", "begin", "completion"}

func (k MetaKind) String() string { return metaKindNames[k] }

var metaRefusedNames = [numMetaKinds]string{"metadata_budget.attempt", "metadata_budget.response", "metadata_budget.begin", "metadata_budget.completion"}

// MetadataBytes is the metadata budget, and MetadataTiers each kind's admission limit in thousandths of
// it. Tests override them before NewEngine (or replace Engine.Metadata).
var (
	MetadataBytes int64 = 64 << 20
	MetadataTiers       = [numMetaKinds]int64{750, 750, 875, 1000}
)

// MetaBudget is a lock-free byte budget with an admission limit per kind.
type MetaBudget struct {
	cap   int64
	limit [numMetaKinds]int64
	used  atomic.Int64
	peak  Peak
}

// NewMetaBudget returns an empty budget of capBytes with MetadataTiers' limits.
func NewMetaBudget(capBytes int64) *MetaBudget {
	b := &MetaBudget{cap: capBytes}
	for k := range b.limit {
		b.limit[k] = capBytes * MetadataTiers[k] / 1000
	}
	return b
}

// TryCharge takes n bytes when the budget stays within kind k's limit.
func (b *MetaBudget) TryCharge(k MetaKind, n int64) bool {
	if n < 0 {
		return false
	}
	for {
		u := b.used.Load()
		if u+n > b.limit[k] {
			return false
		}
		if b.used.CompareAndSwap(u, u+n) {
			b.peak.Observe(u + n)
			return true
		}
	}
}

// Adjust adds n bytes (n may be negative) without a limit. Test-only: production charges go through
// TryCharge (or ChargeMeta), so the budget never passes its capacity; tests use Adjust to fill it.
func (b *MetaBudget) Adjust(n int64) {
	if n != 0 {
		b.peak.Observe(b.used.Add(n))
	}
}

// Release returns n bytes.
func (b *MetaBudget) Release(n int64) {
	if n > 0 {
		b.used.Add(-n)
	}
}

// Used, Peak and Cap report the budget's bytes now, at its peak and its capacity. WindowPeak is the
// peak since its last call (Peak.TakeWindow), for heartbeats.
func (b *MetaBudget) Used() int64       { return b.used.Load() }
func (b *MetaBudget) Peak() int64       { return b.peak.Max() }
func (b *MetaBudget) Cap() int64        { return b.cap }
func (b *MetaBudget) WindowPeak() int64 { return b.peak.TakeWindow(b.used.Load()) }

// ChargeMeta takes n bytes of kind k from the metadata budget, or counts the refusal
// (dropped.metadata_budget and metadata_budget.<kind>) and reports false.
func (e *Engine) ChargeMeta(k MetaKind, n int64) bool {
	if e.Metadata.TryCharge(k, n) {
		return true
	}
	e.Stats.Drop("metadata_budget")
	e.Stats.Count(metaRefusedNames[k], 1)
	return false
}

// controlItemBytes is a queued Control item's fixed cost besides its own struct and the strings and
// headers it holds: the Control slot's pointer target rounded to its allocator class, the closures and
// the item's share of the sequencer's working state.
const controlItemBytes = 512

var (
	attemptStructBytes  = int64(unsafe.Sizeof(Attempt{}))
	beginStructBytes    = int64(unsafe.Sizeof(Begin{}))
	responseStructBytes = int64(unsafe.Sizeof(Response{}))
	doneStructBytes     = int64(unsafe.Sizeof(Done{}))
)

// metaStringBytes is the length of every string a hook's Metadata decoded.
func metaStringBytes(m *protocol.Meta) int64 {
	n := 0
	for _, s := range [...]string{m.RequestPath, m.ExecutionSessionID, m.IdempotencyKey, m.Source, m.ReasoningEffort, m.ServiceTier,
		m.CallerScope, m.SelectedAuthID, m.SelectedAuthIndex, m.CanonicalSessionID, m.ParentSessionID, m.SelectionID, m.NodeKind} {
		n += len(s)
	}
	if m.Generate != nil {
		n += 8
	}
	return int64(n)
}

// AttemptCharge is a queued attempt's metadata charge: its struct, its strings and its fixed cost.
func AttemptCharge(a *Attempt) int64 {
	r := &a.Req
	return controlItemBytes + attemptStructBytes + int64(len(r.RequestID)+len(r.ToFormat)+len(r.Model)) + metaStringBytes(&r.Meta)
}

// StreamItemCharge is what a queued stream item holds besides its body: its decoded headers (a
// header-init's) and strings. The hook charges it to the stream sub-budget (StreamItem.Charge), so
// the stream queue's slots are bounded by bytes whatever the Metadata carries.
func StreamItemCharge(it *StreamItem) int64 {
	return headerBytes(it.Headers) + int64(len(it.RequestID)+len(it.SourceFormat)+len(it.Model)) + metaStringBytes(&it.Meta)
}

// BeginCharge is a queued metadata-only begin's charge: its struct, strings and decoded request
// headers (by the header estimator) and its fixed cost.
func BeginCharge(b *Begin) int64 {
	r := &b.Req
	return controlItemBytes + beginStructBytes + headerBytes(r.Headers) + int64(len(r.RequestID)+len(r.TraceID)+len(r.SourceFormat)+
		len(r.Model)+len(r.RequestedModel)+len(r.CallerScope)+len(b.MetaOnly)) + metaStringBytes(&r.Meta)
}

// ResponseCharge is a queued metadata-only response's charge: its struct, strings, decoded response
// headers and its fixed cost. A hook's response carries no stream events or flags.
func ResponseCharge(r *Response) int64 {
	n := controlItemBytes + responseStructBytes + headerBytes(r.Headers) + int64(len(r.RequestID)+len(r.SourceFormat)+len(r.Model)+
		len(r.ContentType)+len(r.ContentEncoding)+len(r.MetaOnly)+len(r.ResponseID)+len(r.PrevResponseID)+len(r.TerminalStatus)+
		len(r.IncompleteReason)) + metaStringBytes(&r.Meta)
	n += int64(cap(r.Flags)) * stringHeaderBytes
	for _, f := range r.Flags {
		n += int64(len(f))
	}
	return n
}

var (
	streamEventStructBytes = int64(unsafe.Sizeof(wire.StreamEvent{}))
	stringHeaderBytes      = int64(unsafe.Sizeof(""))
)

// StreamResponseCharge is what a stream response the sequencer hands off holds besides its body: its
// ResponseCharge without its headers (the segment's shared HeaderCharge covers those) plus its stream
// events. Slices are charged at their capacity, since a queued response holds the whole backing array.
// It is reserved with the body's 4 ×, so a queued stream response is charged for its fields as a hook's
// response is.
func StreamResponseCharge(r *Response) int64 {
	n := ResponseCharge(r) - headerBytes(r.Headers) + int64(cap(r.Events))*streamEventStructBytes
	for _, ev := range r.Events {
		n += int64(len(ev.Type) + len(ev.SteerID) + len(ev.PrevResponseID))
	}
	return n
}

// DoneCharge is a queued completion's charge: its struct, strings (the error text included) and its
// fixed cost.
func DoneCharge(d *Done) int64 {
	r := &d.Req
	return controlItemBytes + doneStructBytes + int64(len(r.RequestID)+len(r.TraceID)+len(r.SourceFormat)+len(r.Model)+
		len(r.RequestedModel)+len(r.Outcome)+len(r.Error)) + metaStringBytes(&r.Meta)
}
