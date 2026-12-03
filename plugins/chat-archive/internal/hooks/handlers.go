package hooks

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/fixture"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/protocol"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/headers"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/wire"
)

// OK is the pre-encoded pass-through result of every synchronous hook.
var OK = []byte(`{"ok":true,"result":{}}`)

func okClear(clear []string) []byte {
	if len(clear) == 0 {
		return OK
	}
	b, err := json.Marshal(protocol.Envelope{OK: true, Result: mustJSON(protocol.RequestInterceptResponse{ClearHeaders: clear})})
	if err != nil {
		return OK
	}
	return b
}

func mustJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

// credentialHeaders are deleted from the decoded before-auth headers at once, so a raw client
// key never travels in a queued work item (pkg/headers drops them later anyway).
var credentialHeaders = []string{"authorization", "proxy-authorization", "x-api-key", "x-goog-api-key", "cookie", "x-management-key"}

func (e *Engine) finish(h Hook, rid string, start time.Time) {
	d := e.Now().Sub(start)
	e.Stats.Call(h, start, d)
	if rid != "" {
		us := uint32(min(max(d.Microseconds(), 0), 1<<31))
		e.With(rid, false, func(en *Entry) { en.HookMicros[h] += us })
	}
}

func (e *Engine) record(h Hook, chunk, n int, reason string) {
	if fixture.Enabled {
		e.Fixture.Add(fixture.Record{Hook: h.String(), Chunk: chunk, Len: n, Reason: reason})
	}
}

// BeforeAuth handles request.intercept_before. raw aliases the C request buffer.
func (e *Engine) BeforeAuth(raw []byte) []byte {
	start := e.Now()
	cfg := e.cfg.Load()
	if len(raw) > cfg.MaxRPC {
		// Oversize: the body is never decoded, but X-Archive-* headers are still cleared and the
		// input_seq still advances; no begin is written (begin_written=false).
		e.Stats.Drop("oversize_rpc")
		rid, h, _ := protocol.ScanHeaders(raw)
		if rid == "" {
			e.StampBlind(start)
		}
		if rid != "" && cfg.Configured && cfg.Capture != "off" && e.admit() {
			e.With(rid, true, func(en *Entry) {
				en.BeforeAuthSeen = true
				e.noteBeforeAuth(en, start.UnixNano(), en.NextInputSeq)
				en.NextInputSeq++
			})
			e.leave()
		}
		e.record(HookBeforeAuth, 0, len(raw), "oversize_rpc")
		e.finish(HookBeforeAuth, rid, start)
		return okClear(headers.ArchiveHeaderNames(h))
	}
	req, sp, err := protocol.ScanBeforeAuth(raw)
	if err != nil {
		e.StampBlind(start)
		e.Stats.HookError(HookBeforeAuth)
		e.finish(HookBeforeAuth, "", start)
		return OK
	}
	out := okClear(headers.ArchiveHeaderNames(req.Headers))
	defer e.finish(HookBeforeAuth, req.RequestID, start)
	if !cfg.Configured && req.RequestID != "" {
		e.unavailable(cfg, false)
	}
	if !cfg.Configured || cfg.Capture == "off" || req.RequestID == "" || !e.admit() {
		return out
	}
	defer e.leave()
	for k := range req.Headers {
		for _, c := range credentialHeaders {
			if strings.EqualFold(k, c) {
				delete(req.Headers, k)
			}
		}
	}
	b := &Begin{Req: req, ObservedAt: start}
	e.With(req.RequestID, true, func(en *Entry) {
		en.BeforeAuthSeen = true
		b.InputSeq = en.NextInputSeq
		e.noteBeforeAuth(en, start.UnixNano(), b.InputSeq)
		en.NextInputSeq++
	})
	if cfg.Capture != "full" {
		e.metaBegin(b, "")
		return out
	}
	// The queued begin holds its decoded headers, strings and Metadata as well as its body: all of it
	// is charged (BeginCharge), so the handoff queue is bounded by bytes. The worker keeps what its
	// envelope retains and returns the rest (trimKept).
	need := int64(req.BodyLen)*BodyReserveFactor + BeginCharge(b)
	if !e.Pool.TryReserveRequest(need) {
		e.Stats.Drop("body_budget")
		e.record(HookBeforeAuth, 0, req.BodyLen, "body_budget")
		e.metaBegin(b, wire.DroppedBodyBudget)
		return out
	}
	b.Reserved = need
	body, err := protocol.DecodeBase64(sp.Body)
	if err != nil {
		e.Pool.Release(need)
		e.Stats.HookError(HookBeforeAuth)
		e.metaBegin(b, wire.DroppedParseError)
		return out
	}
	b.Req.Body = body
	b.Req.BodyLen = len(body)
	e.openBegin(req.RequestID, true)
	select {
	case e.Handoff <- Work{Begin: b}:
		e.record(HookBeforeAuth, 0, len(body), "")
	default:
		e.unopenBegin(req.RequestID, true)
		e.Pool.Release(need)
		b.Req.Body, b.Reserved = nil, 0
		e.Stats.Drop("handoff_full")
		e.record(HookBeforeAuth, 0, len(body), "handoff_full")
		e.metaBegin(b, wire.DroppedBodyBudget)
	}
	return out
}

// metaBegin queues a metadata-only begin. It is charged to the metadata budget first (begins are
// refused from 87.5%); a refused begin is reported by its completion as begin_written=false. An admitted
// begin is open (Entry.BeginsOpen) from just before its send until capture queues or drops it; a begin
// the budget refuses never opens, so it holds none of the exchange's other records.
func (e *Engine) metaBegin(b *Begin, reason string) {
	b.MetaOnly = reason
	if reason == "" {
		b.MetaOnly = "metadata"
	}
	b.Req.Body = nil
	n := BeginCharge(b)
	if !e.ChargeMeta(MetaBegin, n) {
		return
	}
	rid := b.Req.RequestID
	e.openBegin(rid, false)
	select {
	case e.Control <- Control{Begin: b, Charge: n}:
	default:
		e.unopenBegin(rid, false)
		e.Metadata.Release(n)
		e.Stats.Drop("control_full")
	}
}

// openBegin opens an admitted begin of rid just before its send (with pending, a Handoff begin, also
// its pending work). A completion may have closed the entry since the begin's hook created it: the
// entry is then recreated from its tombstone, which carries the numbering and the open count, so the
// begin is always registered.
func (e *Engine) openBegin(rid string, pending bool) {
	e.With(rid, true, func(en *Entry) {
		if pending {
			en.Pending++
		}
		en.BeginsOpen++
	})
}

// unopenBegin undoes openBegin for a begin whose send was refused. The open count is ended through
// BeginQueued, which finds the entry or its tombstone. Pending work keeps the entry open, so its
// count is on the live entry.
func (e *Engine) unopenBegin(rid string, pending bool) {
	if pending {
		e.With(rid, false, func(en *Entry) { en.Pending-- })
	}
	e.BeginQueued(rid)
}

// sendControl charges a Control item of kind k to the metadata budget and makes its non-blocking
// send; a refused charge (metadata_budget) or a full queue (control_full) drops the item, counted.
func (e *Engine) sendControl(c Control, k MetaKind, n int64) {
	if !e.ChargeMeta(k, n) {
		return
	}
	c.Charge = n
	select {
	case e.Control <- c:
	default:
		e.Metadata.Release(n)
		e.Stats.Drop("control_full")
	}
}

// AfterAuth handles request.intercept_after (body omitted).
func (e *Engine) AfterAuth(raw []byte) []byte {
	start := e.Now()
	cfg := e.cfg.Load()
	if len(raw) > protocol.MaxSmallHook {
		e.StampBlind(start)
		e.Stats.Drop("oversize_rpc")
		e.finish(HookAfterAuth, "", start)
		return OK
	}
	req, err := protocol.DecodeAfterAuth(raw)
	if err != nil {
		e.StampBlind(start)
		e.Stats.HookError(HookAfterAuth)
		e.finish(HookAfterAuth, "", start)
		return OK
	}
	defer e.finish(HookAfterAuth, req.RequestID, start)
	if !cfg.Configured && req.RequestID != "" {
		e.unavailable(cfg, false)
	}
	if !cfg.Configured || cfg.Capture == "off" || req.RequestID == "" || !e.admit() {
		return OK
	}
	defer e.leave()
	a := &Attempt{Req: req, ObservedAt: start}
	e.With(req.RequestID, true, func(en *Entry) {
		noteHook(en, start.UnixNano())
		en.NextOrdinal++
		a.Ordinal = en.NextOrdinal
	})
	e.sendControl(Control{Attempt: a}, MetaAttempt, AttemptCharge(a))
	return OK
}

// modelDirectory reports whether a response or completion call has the shape of CPA's
// model-directory handler (WriteModelListResponse: /v1/models, /v1/models/{id}, /v1beta/models
// and the other catalogs): no model, no requested model, and Metadata without requested_model.
// CPA sets requested_model on every model execution; a model-directory call has none, because
// its Metadata is null (CPA before v8.0.70, or a caller without identity) or only the caller's
// identity (caller_scope, access_provider, frontend_auth_metadata since v8.0.70). The hooks
// also require that no before-auth was seen for the RequestID.
func modelDirectory(model, requestedModel string, m protocol.Meta) bool {
	return model == "" && requestedModel == "" && !m.Execution
}

// Response handles response.intercept_after.
func (e *Engine) Response(raw []byte) []byte {
	start := e.Now()
	cfg := e.cfg.Load()
	if len(raw) > cfg.MaxRPC {
		e.StampBlind(start)
		e.Stats.Drop("oversize_rpc")
		e.record(HookResponse, 0, len(raw), "oversize_rpc")
		e.finish(HookResponse, "", start)
		return OK
	}
	req, sp, err := protocol.ScanResponse(raw)
	if err != nil {
		e.StampBlind(start)
		e.Stats.HookError(HookResponse)
		e.finish(HookResponse, "", start)
		return OK
	}
	defer e.finish(HookResponse, req.RequestID, start)
	if !cfg.Configured && req.RequestID != "" && !(req.OriginalAbsent && modelDirectory(req.Model, req.RequestedModel, req.Meta)) {
		e.unavailable(cfg, false) // a model-directory call would have been ignored
	}
	if !cfg.Configured || cfg.Capture == "off" || req.RequestID == "" {
		return OK
	}
	if req.OriginalAbsent && modelDirectory(req.Model, req.RequestedModel, req.Meta) {
		seen := false
		e.With(req.RequestID, false, func(en *Entry) { seen = en.BeforeAuthSeen })
		if !seen {
			e.Stats.Count("ignored_model_list", 1)
			return OK
		}
	}
	if !e.admit() {
		return OK
	}
	defer e.leave()
	r := &Response{RequestID: req.RequestID, SourceFormat: req.SourceFormat, Model: req.Model, StatusCode: req.StatusCode,
		Stream: req.Stream, Headers: req.ResponseHeaders, ObservedAt: start, Meta: req.Meta, RawLen: int64(req.BodyLen)}
	if req.ResponseHeaders != nil {
		r.ContentType = HeaderGet(req.ResponseHeaders, "Content-Type")
		r.ContentEncoding = HeaderList(req.ResponseHeaders, "Content-Encoding") // every field line, any key case
	}
	e.With(req.RequestID, true, func(en *Entry) {
		noteHook(en, start.UnixNano())
		r.Index = en.NextResponse
		en.NextResponse++
	})
	if cfg.Capture != "full" {
		e.metaResponse(r, "")
		return OK
	}
	// As for a begin: the queued response's headers, strings and Metadata are charged with its body.
	need := int64(req.BodyLen)*BodyReserveFactor + ResponseCharge(r)
	if !e.Pool.TryReserve(need) {
		e.Stats.Drop("body_budget")
		e.metaResponse(r, wire.DroppedBodyBudget)
		return OK
	}
	r.Reserved = need
	body, err := protocol.DecodeBase64(sp.Body)
	if err != nil {
		e.Pool.Release(need)
		e.Stats.HookError(HookResponse)
		e.metaResponse(r, wire.DroppedParseError)
		return OK
	}
	r.Body = body
	e.With(req.RequestID, false, func(en *Entry) { en.Pending++ })
	select {
	case e.Handoff <- Work{Response: r}:
		e.record(HookResponse, 0, len(body), "")
	default:
		e.With(req.RequestID, false, func(en *Entry) { en.Pending-- })
		e.Pool.Release(need)
		r.Body, r.Reserved = nil, 0
		e.Stats.Drop("handoff_full")
		e.metaResponse(r, wire.DroppedBodyBudget)
	}
	return OK
}

func (e *Engine) metaResponse(r *Response, reason string) {
	r.MetaOnly = reason
	if reason == "" {
		r.MetaOnly = "metadata"
	}
	r.Body = nil
	e.sendControl(Control{Response: r}, MetaResponse, ResponseCharge(r))
}

// StreamChunk handles response.intercept_stream_chunk: header-init (ChunkIndex -1) and payload
// chunks. Never sets DropChunk.
func (e *Engine) StreamChunk(raw []byte) []byte {
	start := e.Now()
	cfg := e.cfg.Load()
	hook := HookStreamChunk
	limit := protocol.MaxStreamChunk
	if len(raw) > protocol.MaxStreamChunk {
		// Could be a header-init (two request copies) under the body-hook cap; peek the index.
		idx := chunkIndex(raw)
		if idx == protocol.StreamHeaderInit {
			hook, limit = HookStreamHeaderInit, cfg.MaxRPC
		}
	}
	if len(raw) > limit {
		e.Stats.Drop("oversize_rpc")
		e.record(hook, 0, len(raw), "oversize_rpc")
		rid := protocol.ScanRequestID(raw)
		if rid == "" {
			e.StampBlind(start)
		}
		if rid != "" && cfg.Configured && cfg.Capture == "full" && e.admit() {
			e.With(rid, false, func(en *Entry) { noteHook(en, start.UnixNano()); en.Truncated = true })
			e.leave()
		}
		e.finish(hook, rid, start)
		return OK
	}
	req, sp, err := protocol.ScanStreamChunk(raw)
	if err != nil {
		e.StampBlind(start)
		e.Stats.HookError(hook)
		e.finish(hook, "", start)
		return OK
	}
	if req.ChunkIndex == protocol.StreamHeaderInit {
		hook = HookStreamHeaderInit
	}
	defer e.finish(hook, req.RequestID, start)
	payload := req.ChunkIndex != protocol.StreamHeaderInit
	if !cfg.Configured && req.RequestID != "" {
		e.unavailable(cfg, payload)
	}
	if !cfg.Configured || cfg.Capture == "off" || req.RequestID == "" || !e.admitEvent(payload) {
		return OK
	}
	defer e.leave()
	it := StreamItem{RequestID: req.RequestID, SourceFormat: req.SourceFormat, Model: req.Model, ChunkIndex: req.ChunkIndex,
		Headers: req.ResponseHeaders, At: start, Meta: req.Meta}
	if req.ChunkIndex == protocol.StreamHeaderInit {
		it.Charge = StreamItemCharge(&it)
		charged := e.Pool.TryReserveStream(it.Charge)
		e.With(req.RequestID, true, func(en *Entry) {
			noteHook(en, start.UnixNano())
			e.evidence(en, &it)
			e.newStreamGen(en)
			it.Gen = en.StreamGen
			en.ChunksQueued++
			en.Stream = true
		})
		if charged {
			select {
			case e.Stream <- it:
				e.record(hook, -1, 0, "")
				return OK
			default:
				e.Pool.ReleaseStream(it.Charge)
			}
		}
		// A full queue or stream sub-budget loses the header-init. In metadata capture a stream
		// yields no response, so a lost header-init loses none.
		full := cfg.Capture == "full"
		e.With(req.RequestID, false, func(en *Entry) {
			en.ChunksQueued--
			if full {
				e.noteLoss(en, start.UnixNano())
			} else {
				en.Truncated = true
			}
		})
		e.Stats.Count("stream_overflow_chunks", 1)
		return OK
	}
	if cfg.Capture != "full" {
		return OK
	}
	n := int64(req.BodyLen)
	// The body counts toward the stream's own cap (Entry.StreamBytes); the decoded strings and
	// Metadata the queued item holds are charged to the stream sub-budget with it (StreamItem.Charge),
	// so a large Metadata on small chunks cannot fill the queue past the budget.
	it.Charge = StreamItemCharge(&it)
	ok := false
	e.With(req.RequestID, true, func(en *Entry) {
		noteHook(en, start.UnixNano())
		e.evidence(en, &it)
		en.Stream = true
		it.Gen = en.StreamGen
		if en.Truncated || en.Overflow || en.StreamBytes+n > StreamPerStream || !e.Pool.TryReserveStream(n+it.Charge) {
			e.noteLoss(en, start.UnixNano())
			return
		}
		en.StreamBytes += n
		en.ChunksQueued++
		ok = true
	})
	if !ok {
		e.Stats.Count("stream_overflow_chunks", 1)
		e.record(hook, req.ChunkIndex, req.BodyLen, "stream_overflow")
		return OK
	}
	body, err := protocol.DecodeBase64(sp.Body)
	if err != nil {
		e.Pool.ReleaseStream(it.Charge)
		e.unqueueChunk(req.RequestID, n, 0)
		e.Stats.HookError(hook)
		return OK
	}
	it.Body, it.Reserved = body, n
	select {
	case e.Stream <- it:
		e.record(hook, req.ChunkIndex, len(body), "")
	default:
		e.Pool.ReleaseStream(it.Charge)
		e.unqueueChunk(req.RequestID, n, start.UnixNano())
		e.Stats.Count("stream_overflow_chunks", 1)
		e.record(hook, req.ChunkIndex, len(body), "stream_overflow")
	}
	return OK
}

// unqueueChunk takes back a payload chunk the hook could not queue. overflowAt, the hook's time, marks
// the loss as an overflow (a full stream queue); 0 (a hook error) marks the stream truncated.
func (e *Engine) unqueueChunk(rid string, n int64, overflowAt int64) {
	e.Pool.ReleaseStream(n)
	e.With(rid, false, func(en *Entry) {
		en.StreamBytes -= n
		en.ChunksQueued--
		if overflowAt != 0 {
			e.noteLoss(en, overflowAt)
		} else {
			en.Truncated = true
		}
	})
}

func chunkIndex(raw []byte) int {
	idx := 0
	_ = protocol.Fields(raw, func(k, v []byte) error {
		if string(k) == "ChunkIndex" {
			_ = json.Unmarshal(v, &idx)
		}
		return nil
	})
	return idx
}

// Complete handles request.complete (CPA calls it on its own goroutine).
func (e *Engine) Complete(raw []byte) []byte {
	start := e.Now()
	cfg := e.cfg.Load()
	if len(raw) > protocol.MaxSmallHook {
		e.StampBlind(start)
		e.Stats.Drop("oversize_rpc")
		e.finish(HookLifecycle, "", start)
		return OK
	}
	req, err := protocol.DecodeCompletion(raw)
	if err != nil {
		e.StampBlind(start)
		e.Stats.HookError(HookLifecycle)
		e.finish(HookLifecycle, "", start)
		return OK
	}
	e.finish(HookLifecycle, req.RequestID, start)
	if !cfg.Configured && req.RequestID != "" && !modelDirectory(req.Model, req.RequestedModel, req.Meta) {
		e.unavailable(cfg, false) // a model-directory completion would have been ignored
	}
	if !cfg.Configured || cfg.Capture == "off" || req.RequestID == "" {
		return OK
	}
	seen := false
	var queued uint64
	exists := e.With(req.RequestID, false, func(en *Entry) { seen = en.BeforeAuthSeen; queued = en.ChunksQueued })
	if modelDirectory(req.Model, req.RequestedModel, req.Meta) && !seen {
		e.Stats.Count("ignored_model_list", 1)
		if exists {
			e.Delete(req.RequestID)
		}
		return OK
	}
	if !e.admit() {
		return OK
	}
	defer e.leave()
	d := &Done{Req: req, ChunksQueued: queued, ObservedAt: start}
	e.sendControl(Control{Done: d}, MetaCompletion, DoneCharge(d))
	return OK
}

// Usage handles usage.handle (CPA's single shared usage dispatcher). APIKey, Source and AuthID
// are reduced to fingerprints from a zeroed scratch buffer inside the call.
func (e *Engine) UsageHook(raw []byte) []byte {
	start := e.Now()
	cfg := e.cfg.Load()
	defer func() { e.Stats.Call(HookUsage, start, e.Now().Sub(start)) }()
	if len(raw) > protocol.MaxUsage {
		e.Stats.Drop("oversize_rpc")
		return OK
	}
	if !cfg.Configured {
		e.unavailable(cfg, false)
	}
	if !cfg.Configured || cfg.Capture == "off" {
		return OK
	}
	rec, err := protocol.DecodeUsage(raw, func(u *protocol.Usage, s protocol.UsageSecrets) {
		fingerprintUsage(cfg, u, s)
	})
	if err != nil {
		e.Stats.HookError(HookUsage)
		return OK
	}
	e.Stats.UsageSeen(start)
	if !e.admit() {
		return OK
	}
	defer e.leave()
	// The record reserves its bytes from the usage budget whole; when it does not fit it sheds its failure body, then
	// its response headers, and a record that does not fit even bare is dropped whole. The extras (failure body and
	// response headers) are kept only while the budget stays within UsageExtrasPermille, so they never crowd out bare
	// records, which may use all of it. A failed whole reservation counts usage_queue once, however many steps follow;
	// a full usage channel drops the record and counts it once more. Every step charges the metadata the record keeps
	// (usageMetaBytes), whose fields have no cap of their own.
	meta := usageMetaBytes(&rec)
	extras := e.usageCap * UsageExtrasPermille / 1000
	limit := e.usageCap
	if rec.FailureBody != "" || rec.ResponseHeaders != nil {
		limit = extras
	}
	size := int64(len(rec.FailureBody)) + headerBytes(rec.ResponseHeaders) + meta
	if !e.reserveUsage(size, limit) {
		e.Stats.Drop("usage_queue")
		rec.FailureBody = ""
		if size = headerBytes(rec.ResponseHeaders) + meta; rec.ResponseHeaders == nil || !e.reserveUsage(size, extras) {
			rec.ResponseHeaders = nil
			if size = meta; !e.reserveUsage(size, e.usageCap) {
				return OK
			}
		}
	}
	select {
	case e.Usage <- UsageItem{Rec: rec, Bytes: size, ObservedAt: start}:
	default:
		e.usageBytes.Add(-size)
		e.Stats.Drop("usage_queue")
	}
	return OK
}

// reserveUsage adds n to the usage queue's bytes when the total stays within limit (at most the usage budget), and
// reports whether it did.
func (e *Engine) reserveUsage(n, limit int64) bool {
	for {
		cur := e.usageBytes.Load()
		if cur+n > limit {
			return false
		}
		if e.usageBytes.CompareAndSwap(cur, cur+n) {
			return true
		}
	}
}

// usageRecordBytes is a usage record's fixed size (its struct, times, counts and map header), charged with its strings.
const usageRecordBytes = 512

// usageMetaBytes is what a usage record keeps besides its failure body and response headers: its fixed size and every
// string it decoded or derived. MaxUsage bounds the call, not one field, so a long model, base URL or session id is
// charged as it is (review 2 of the round-4 fixes).
func usageMetaBytes(u *protocol.Usage) int64 {
	n := usageRecordBytes
	for _, s := range [...]string{u.RequestID, u.TraceID, u.SelectionID, u.Provider, u.BaseURL, u.ExecutorType, u.Model, u.Alias,
		u.AccessProvider, u.SessionID, u.ParentSessionID, u.AuthIndex, u.AuthType, u.ReasoningEffort, u.ServiceTier,
		u.EffectiveServiceTier, u.ResponseServiceTier, u.ResponseModel, u.CallerFP, u.AuthFP, u.AccountFP, u.SourceClear,
		u.SourceKind} {
		n += len(s)
	}
	return int64(n)
}

// Decoded header storage beyond the strings' contents (review 3 of the round-4 fixes), charged conservatively for amd64:
// the map's first group (8 slots of a string key and a []string value, 40 bytes each, and control bytes); per key, its
// slot again with the table's growth slack (a table is at least 7/16 full after it doubles, so a slot costs up to 94
// bytes) and the decoder's smallest value array (4 string headers); per value, its string header (16 bytes) with
// append's up to 2x capacity slack. So many short or empty values are charged for what they hold.
const (
	headerMapBytes   = 8*40 + 64
	headerKeyBytes   = 128 + 4*16
	headerValueBytes = 2 * 16
)

// HandoffHeaderBytes is the content-pool charge of a Handoff item's decoded headers, taken with its body's 4 × and
// released with it: a queued body's headers are charged until the writer wrote its envelope, like the body.
func HandoffHeaderBytes(h map[string][]string) int64 { return headerBytes(h) }

// headerBytes is what decoded response headers hold: the keys' and values' contents and their container storage.
func headerBytes(h map[string][]string) int64 {
	if h == nil {
		return 0
	}
	n := int64(headerMapBytes)
	for k, vs := range h {
		n += int64(len(k)) + headerKeyBytes
		for _, v := range vs {
			n += int64(len(v)) + headerValueBytes
		}
	}
	return n
}

const callerScopePrefix = "cli-proxy-api:caller-scope:v1\x00"

// CallerScopeBytes equals fingerprint.CallerScope without creating a string of the key.
func CallerScopeBytes(key []byte) string {
	key = bytes.TrimSpace(key)
	if len(key) == 0 {
		return ""
	}
	h := sha256.New()
	h.Write([]byte(callerScopePrefix))
	h.Write(key)
	return hex.EncodeToString(h.Sum(nil))
}

// HMACBytes equals fingerprint.HMAC(keyID, key, parts...) for byte parts.
func HMACBytes(keyID string, key []byte, parts ...[]byte) string {
	m := hmac.New(sha256.New, key)
	for i, p := range parts {
		if i > 0 {
			m.Write([]byte{'|'})
		}
		m.Write(p)
	}
	return keyID + ":" + hex.EncodeToString(m.Sum(nil))
}

func fingerprintUsage(cfg *Config, u *protocol.Usage, s protocol.UsageSecrets) {
	u.CallerFP = CallerScopeBytes(s.APIKey)
	if len(s.AuthID) > 0 {
		u.AuthFP = HMACBytes(cfg.HMACKeyID, cfg.HMACKey, s.AuthID)
	}
	u.AccountFP = HMACBytes(cfg.HMACKeyID, cfg.HMACKey, []byte(u.Provider), s.Source)
	if len(s.Source) == 0 {
		u.SourceKind = "empty"
		return
	}
	u.SourceKind = "hashed"
	if cfg.Labels == nil || u.AuthIndex == "" {
		return
	}
	email, project, ok := cfg.Labels.Lookup(u.AuthIndex)
	if !ok {
		cfg.Labels.Want(u.AuthIndex)
		return
	}
	switch {
	case email != "" && string(s.Source) == email:
		u.SourceClear, u.SourceKind = email, "email"
	case project != "" && string(s.Source) == project:
		u.SourceClear, u.SourceKind = project, "project"
	}
}
