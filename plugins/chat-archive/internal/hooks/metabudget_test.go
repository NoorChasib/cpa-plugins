package hooks

// The metadata budget and admission (plugin 0.1.7): tier order, the hook-side charge against the heap
// a queued Control item keeps, hook latency with every queue and budget full, the queues' fixed slot
// cost, the request-body pool rule and the usage extras rule. Every value is synthetic.

import (
	"fmt"
	"net/http"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/protocol"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/wire"
)

// TestMetaBudgetTiers: a charge is admitted while the budget stays within its kind's limit (75% for
// attempts and metadata-only responses, 87.5% for begins, 100% for completions); Adjust and Release
// never refuse and keep the peak.
func TestMetaBudgetTiers(t *testing.T) {
	b := NewMetaBudget(1000)
	if !b.TryCharge(MetaAttempt, 750) || b.TryCharge(MetaAttempt, 1) || b.TryCharge(MetaResponse, 1) {
		t.Fatal("attempts and responses: admitted to 75% and not past it")
	}
	if !b.TryCharge(MetaBegin, 125) || b.TryCharge(MetaBegin, 1) {
		t.Fatal("begins: admitted to 87.5% and not past it")
	}
	if !b.TryCharge(MetaCompletion, 125) || b.TryCharge(MetaCompletion, 1) {
		t.Fatal("completions: admitted to 100% and not past it")
	}
	b.Adjust(50) // an admitted record re-charged at its built size
	if b.Used() != 1050 || b.Peak() != 1050 || b.TryCharge(MetaCompletion, 0) {
		t.Fatalf("used %d peak %d after an adjustment past the capacity; a 0-byte completion must be refused there", b.Used(), b.Peak())
	}
	b.Adjust(-300)
	b.Release(700)
	if b.Used() != 50 || b.Peak() != 1050 || b.TryCharge(MetaAttempt, -1) {
		t.Fatalf("used %d peak %d", b.Used(), b.Peak())
	}
}

// exchangeCalls returns the four metadata-mode hook calls of one synthetic exchange whose model name
// is pad bytes long, so each item's charge is about pad bytes.
func exchangeCalls(e *Engine, i, pad int) []func() {
	rid := fmt.Sprintf("tier-%d", i)
	model := "model-" + strings.Repeat("m", pad)
	return []func(){
		func() { e.BeforeAuth(rpc(map[string]any{"RequestID": rid, "SourceFormat": "claude", "Model": model})) },
		func() { e.AfterAuth(rpc(map[string]any{"RequestID": rid, "Model": model})) },
		func() {
			e.Response(rpc(map[string]any{"RequestID": rid, "SourceFormat": "claude", "Model": model, "StatusCode": 200, "Body": []byte("{}")}))
		},
		func() {
			e.Complete(rpc(map[string]any{"RequestID": rid, "Model": model, "Outcome": "succeeded", "StatusCode": 200}))
		},
	}
}

// TestMetadataTierOrder: with nothing taking the Control queue, exchanges in metadata capture fill a
// small metadata budget. Nothing is refused below 75%; attempts and metadata-only responses are
// refused first, then begins, then completions; refusals by kind add up to dropped.metadata_budget and
// to the items missing from the queue; the budget is never passed; every refusal happened above its
// kind's limit less one item's charge.
func TestMetadataTierOrder(t *testing.T) {
	e := running(t, "metadata")
	const capBytes = 256 << 10
	e.Metadata = NewMetaBudget(capBytes)
	const pad = 2000
	var first [numMetaKinds]int // the exchange of each kind's first refusal (0: none)
	kinds := []MetaKind{MetaBegin, MetaAttempt, MetaResponse, MetaCompletion}
	offered := 0
	for i := 1; i <= 200; i++ {
		for j, call := range exchangeCalls(e, i, pad) {
			k := kinds[j]
			before, refused := e.Metadata.Used(), e.Stats.Other()[metaRefusedNames[k]]
			call()
			offered++
			if e.Stats.Other()[metaRefusedNames[k]] > refused {
				if first[k] == 0 {
					first[k] = i
				}
				if lim := capBytes * MetadataTiers[k] / 1000; before < lim-2*pad-2048 {
					t.Fatalf("%s refused at %d of %d bytes, well under its limit %d", k, before, capBytes, lim)
				}
			}
			if used := e.Metadata.Used(); used > capBytes {
				t.Fatalf("budget %d past its %d bytes", used, capBytes)
			}
		}
	}
	t.Logf("first refusal by exchange: attempt %d, response %d, begin %d, completion %d; budget %d of %d",
		first[MetaAttempt], first[MetaResponse], first[MetaBegin], first[MetaCompletion], e.Metadata.Used(), capBytes)
	if first[MetaAttempt] == 0 || first[MetaResponse] == 0 || first[MetaBegin] == 0 || first[MetaCompletion] == 0 {
		t.Fatalf("a kind was never refused: %v", first)
	}
	if !(first[MetaAttempt] < first[MetaBegin] && first[MetaResponse] < first[MetaBegin] && first[MetaBegin] < first[MetaCompletion]) {
		t.Fatalf("refusal order by exchange %v: want attempts and responses, then begins, then completions", first)
	}
	var byKind uint64
	for k := range metaRefusedNames {
		byKind += e.Stats.Other()[metaRefusedNames[k]]
	}
	d := e.Stats.Dropped()
	if byKind != d["metadata_budget"] || d["control_full"] != 0 || int(byKind)+len(e.Control) != offered {
		t.Fatalf("refused by kind %d, metadata_budget %d, control_full %d, queued %d, offered %d", byKind, d["metadata_budget"], d["control_full"], len(e.Control), offered)
	}
	var charged int64
	for len(e.Control) > 0 {
		charged += (<-e.Control).Charge
	}
	if charged != e.Metadata.Used() {
		t.Fatalf("queued items carry %d bytes of charge, the budget holds %d", charged, e.Metadata.Used())
	}
}

// TestControlChargeCoversAllocation: for each Control kind, the heap a queued item keeps alive
// (measured after a GC, with the items on the queue) is at most the charge its hook took. The items
// carry realistic decoded headers and an error text; one RequestID keeps the per-request state fixed.
func TestControlChargeCoversAllocation(t *testing.T) {
	hdr := map[string][]string{}
	for i := 0; i < 24; i++ {
		hdr[fmt.Sprintf("X-Synthetic-Header-%02d", i)] = []string{strings.Repeat("v", 60+i)}
	}
	meta := map[string]any{"request_path": "/v1/messages", "execution_session_id": "sess-synthetic", "idempotency_key": "idem-synthetic",
		"requested_model": "model-x", "reasoning_effort": "high", "selected_auth_id": "auth-synthetic", "canonical_session_id": "canon-synthetic"}
	calls := map[string]func(e *Engine){
		"begin": func(e *Engine) {
			e.BeforeAuth(rpc(map[string]any{"RequestID": "alloc", "SourceFormat": "claude", "Model": "model-x", "RequestedModel": "model-x",
				"Headers": hdr, "Metadata": meta}))
		},
		"attempt": func(e *Engine) {
			e.AfterAuth(rpc(map[string]any{"RequestID": "alloc", "Model": "model-x", "ToFormat": "claude", "Metadata": meta}))
		},
		"response": func(e *Engine) {
			e.Response(rpc(map[string]any{"RequestID": "alloc", "SourceFormat": "claude", "Model": "model-x", "StatusCode": 200,
				"ResponseHeaders": hdr, "Body": []byte("{}"), "Metadata": meta}))
		},
		"completion": func(e *Engine) {
			e.Complete(rpc(map[string]any{"RequestID": "alloc", "Model": "model-x", "Outcome": "failed", "StatusCode": 529,
				"Error": strings.Repeat("e", 1500), "Metadata": meta}))
		},
	}
	const n = 2000
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			e := running(t, "metadata")
			call(e) // warm up: the request's entry and lazily built tables
			<-e.Control
			e.Metadata.Release(e.Metadata.Used())
			var before, after runtime.MemStats
			runtime.GC()
			runtime.ReadMemStats(&before)
			for range n {
				call(e)
			}
			runtime.GC()
			runtime.ReadMemStats(&after)
			live := int64(after.HeapAlloc) - int64(before.HeapAlloc)
			if len(e.Control) != n {
				t.Fatalf("%d queued of %d", len(e.Control), n)
			}
			charged := e.Metadata.Used()
			t.Logf("%s: live %d B per item, charge %d B", name, live/n, charged/n)
			if live > charged {
				t.Fatalf("%s keeps %d B per queued item alive, over its charge %d B", name, live/n, charged/n)
			}
			if charged > 6*max(live, 1)+n*controlItemBytes {
				t.Fatalf("%s charged %d B per item for %d B live: the estimate is far too high", name, charged/n, live/n)
			}
		})
	}
}

// TestChargesCountEveryString: each Control charge counts every string field of its record and of
// its Metadata, so a field added later cannot escape the metadata budget.
func TestChargesCountEveryString(t *testing.T) {
	check := func(name string, rec reflect.Value, charge func() int64) {
		t.Helper()
		var walk func(v reflect.Value, path string)
		walk = func(v reflect.Value, path string) {
			for i := 0; i < v.NumField(); i++ {
				f, sf := v.Field(i), v.Type().Field(i)
				switch {
				case f.Kind() == reflect.String && f.CanSet():
					base := charge()
					f.SetString(strings.Repeat("s", 1000))
					if got := charge() - base; got < 1000 {
						t.Errorf("%s: a 1000-byte %s%s adds %d to the charge", name, path, sf.Name, got)
					}
					f.SetString("")
				case f.Kind() == reflect.Struct && sf.Type == reflect.TypeOf(protocol.Meta{}):
					walk(f, path+sf.Name+".")
				}
			}
		}
		walk(rec, "")
	}
	a := &Attempt{}
	check("attempt", reflect.ValueOf(&a.Req).Elem(), func() int64 { return AttemptCharge(a) })
	b := &Begin{}
	check("begin", reflect.ValueOf(&b.Req).Elem(), func() int64 { return BeginCharge(b) })
	d := &Done{}
	check("completion", reflect.ValueOf(&d.Req).Elem(), func() int64 { return DoneCharge(d) })
	r := &Response{}
	check("response", reflect.ValueOf(r).Elem(), func() int64 { return ResponseCharge(r) })
	if BeginCharge(&Begin{Req: protocol.BeforeAuth{Headers: http.Header{"X-A": {"b"}}}}) <= BeginCharge(&Begin{}) {
		t.Error("a begin's headers are not charged")
	}
	if ResponseCharge(&Response{Headers: http.Header{"X-A": {"b"}}}) <= ResponseCharge(&Response{}) {
		t.Error("a response's headers are not charged")
	}
}

// TestStreamResponseChargeCoversSliceCapacity: a queued stream response holds the whole backing array
// of its events and flags, not only the slots in use, so the charge counts their capacity.
func TestStreamResponseChargeCoversSliceCapacity(t *testing.T) {
	events := make([]wire.StreamEvent, 75, 128)
	r := &Response{Events: events}
	base := StreamResponseCharge(&Response{})
	backing := int64(cap(events)) * int64(unsafe.Sizeof(wire.StreamEvent{}))
	if got := StreamResponseCharge(r) - base; got != backing {
		t.Errorf("event array charge %d, want %d", got, backing)
	}
	const label = "response.steer.pending"
	for i := range events {
		events[i].Type = label
	}
	if got := StreamResponseCharge(r) - base - backing; got != int64(len(events)*len(label)) {
		t.Errorf("event string charge %d", got)
	}
	flags := make([]string, 1, 64)
	flagBacking := int64(cap(flags)) * int64(unsafe.Sizeof(""))
	if got := ResponseCharge(&Response{Flags: flags}) - ResponseCharge(&Response{}); got < flagBacking {
		t.Errorf("a flag slice of capacity %d adds %d to the charge, below its %d-byte array", cap(flags), got, flagBacking)
	}
}

func fillHookQueues(e *Engine) {
	for len(e.Control) < cap(e.Control) {
		e.Control <- Control{}
	}
	for len(e.Handoff) < cap(e.Handoff) {
		e.Handoff <- Work{}
	}
	for len(e.Stream) < cap(e.Stream) {
		e.Stream <- StreamItem{}
	}
	for len(e.Usage) < cap(e.Usage) {
		e.Usage <- UsageItem{}
	}
}

// Full channels with free budgets reach the nonblocking send branches.
// There is no consumer to save a blocking implementation.
func TestFullHookChannelsRollbackCharges(t *testing.T) {
	e := running(t, "full")
	fillHookQueues(e)
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.BeforeAuth(rpc(map[string]any{"RequestID": "full", "Body": []byte("{}")}))
		e.AfterAuth(rpc(map[string]any{"RequestID": "full", "Model": "m"}))
		e.StreamChunk(rpc(map[string]any{"RequestID": "full", "ChunkIndex": 0, "Body": []byte("data: {}\n\n")}))
		e.Response(rpc(map[string]any{"RequestID": "full", "Model": "m", "Body": []byte("{}"), "StatusCode": 200}))
		e.UsageHook(rpc(map[string]any{"RequestID": "usage", "Provider": "claude", "Model": "m"}))
		e.Complete(rpc(map[string]any{"RequestID": "full", "Model": "m", "Outcome": "succeeded"}))
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("a hook blocked on a full channel")
	}
	d := e.Stats.Dropped()
	if d["handoff_full"] != 2 || d["control_full"] != 4 || d["usage_queue"] != 1 || e.Stats.Other()["stream_overflow_chunks"] != 1 || d["body_budget"] != 0 || d["metadata_budget"] != 0 {
		t.Fatalf("wrong full-channel outcomes: %v other=%v", d, e.Stats.Other())
	}
	if e.Pool.Used() != 0 || e.Pool.StreamUsed() != 0 || e.Metadata.Used() != 0 || e.UsageBytes() != 0 {
		t.Fatal("failed sends leaked charges")
	}
}

// TestHookLatencyWithEverythingFull: hooks never wait on a queue or a budget. With the Control,
// Handoff, Stream and Usage queues full and the metadata budget, the pool and the usage budget
// exhausted, every hook returns, counting its loss; the slowest call stays far under anything a wait
// would show (the bound is loose for a loaded host).
func TestHookLatencyWithEverythingFull(t *testing.T) {
	e := running(t, "full")
	fillHookQueues(e)
	e.Metadata.Adjust(e.Metadata.Cap())
	e.Pool.TryReserve(PoolBytes)
	e.usageBytes.Add(UsageQueueBytes)
	const per = 300
	var mu sync.Mutex
	var lat []time.Duration
	var wg sync.WaitGroup
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < per; i++ {
				rid := fmt.Sprintf("lat-%d-%d", w, i)
				for _, call := range []func(){
					func() {
						e.BeforeAuth(rpc(map[string]any{"RequestID": rid, "SourceFormat": "claude", "Model": "m", "Body": []byte(`{"synthetic":1}`)}))
					},
					func() { e.AfterAuth(rpc(map[string]any{"RequestID": rid, "Model": "m"})) },
					func() {
						e.StreamChunk(rpc(map[string]any{"RequestID": rid, "SourceFormat": "claude", "Model": "m", "ChunkIndex": 0, "Body": []byte("data: {}\n\n")}))
					},
					func() {
						e.Response(rpc(map[string]any{"RequestID": rid, "SourceFormat": "claude", "Model": "m", "StatusCode": 200, "Body": []byte("{}")}))
					},
					func() { e.UsageHook(rpc(map[string]any{"RequestID": rid, "Provider": "claude", "Model": "m"})) },
					func() { e.Complete(rpc(map[string]any{"RequestID": rid, "Model": "m", "Outcome": "succeeded"})) },
				} {
					t0 := time.Now()
					call()
					d := time.Since(t0)
					mu.Lock()
					lat = append(lat, d)
					mu.Unlock()
				}
			}
		}(w)
	}
	wg.Wait()
	sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
	p50, p99, worst := lat[len(lat)/2], lat[len(lat)*99/100], lat[len(lat)-1]
	t.Logf("%d hook calls with every queue and budget full: p50 %v, p99 %v, max %v", len(lat), p50, p99, worst)
	if worst > 2*time.Second {
		t.Fatalf("a hook call took %v with everything full: something waited", worst)
	}
	d := e.Stats.Dropped()
	if d["metadata_budget"] == 0 || d["body_budget"] == 0 || d["usage_queue"] == 0 || e.Stats.Other()["stream_overflow_chunks"] == 0 {
		t.Fatalf("dropped %v, refused stream events %d: every kind of loss should be counted", d, e.Stats.Other()["stream_overflow_chunks"])
	}
}

// TestQueueSlotsBounded: the hook queues' slots are a fixed, stated cost outside the counted budgets.
// 0.1.7's deeper Stream, Control and Handoff queues add about 9.5 MiB to 0.1.6's (measured on
// linux/amd64: 21.3 MiB in all, the usage queue's 8.6 MiB unchanged).
func TestQueueSlotsBounded(t *testing.T) {
	slots := map[string]int64{
		"stream":  int64(unsafe.Sizeof(StreamItem{})) * StreamEntries,
		"control": int64(unsafe.Sizeof(Control{})) * ControlEntries,
		"handoff": int64(unsafe.Sizeof(Work{})) * HandoffEntries,
		"usage":   int64(unsafe.Sizeof(UsageItem{})) * UsageQueueEntries,
	}
	var total int64
	for name, n := range slots {
		total += n
		t.Logf("%s queue slots: %.2f MiB", name, float64(n)/(1<<20))
	}
	old := int64(unsafe.Sizeof(StreamItem{}))*8192 + int64(unsafe.Sizeof(Control{}))*4096 + int64(unsafe.Sizeof(Work{}))*256 + slots["usage"]
	t.Logf("hook queue slots: %.2f MiB, %.2f MiB more than 0.1.6's depths", float64(total)/(1<<20), float64(total-old)/(1<<20))
	if total > 24<<20 || total-old > 12<<20 {
		t.Fatalf("hook queue slots take %d bytes (%d more than 0.1.6's), over 24 MiB (12 MiB more)", total, total-old)
	}
}

// TestRequestBodiesStopAtSevenEighths: request bodies reserve only up to 87.5% of the content pool,
// so the last eighth stays for response bodies, the only copy of the model's output.
func TestRequestBodiesStopAtSevenEighths(t *testing.T) {
	e := running(t, "full")
	limit := int64(PoolBytes) * 7 / 8
	if !e.Pool.TryReserveRequest(limit) || e.Pool.TryReserveRequest(1) {
		t.Fatal("request boundary must be exactly seven eighths")
	}
	e.Pool.Release(limit)
	if !e.Pool.TryReserve(limit - 100) {
		t.Fatal("reserve")
	}
	e.BeforeAuth(rpc(map[string]any{"RequestID": "rq-1", "SourceFormat": "claude", "Model": "m", "Body": []byte(`{"synthetic":"request body"}`)}))
	if e.Stats.Dropped()["body_budget"] != 1 || len(e.Handoff) != 0 {
		t.Fatalf("a request body past 87.5%% of the pool: body_budget %d, handoff %d", e.Stats.Dropped()["body_budget"], len(e.Handoff))
	}
	e.Response(rpc(map[string]any{"RequestID": "rq-1", "SourceFormat": "claude", "Model": "m", "StatusCode": 200, "Body": []byte(`{"synthetic":"response body"}`)}))
	if e.Stats.Dropped()["body_budget"] != 1 || len(e.Handoff) != 1 {
		t.Fatalf("a response body under 100%% of the pool: body_budget %d, handoff %d", e.Stats.Dropped()["body_budget"], len(e.Handoff))
	}
	if e.Pool.TryReserveRequest(1) || !e.Pool.TryReserve(1<<20) {
		t.Fatal("past 87.5% of the pool TryReserveRequest must refuse and TryReserve still admit")
	}
}

// TestUsageExtrasOnlyBelowHalf: a usage record keeps its failure body and response headers only while
// the usage budget stays within half; past it the extras are shed (usage_queue, once) and the bare
// record is kept, and bare records are admitted up to the whole budget.
func TestUsageExtrasOnlyBelowHalf(t *testing.T) {
	e := running(t, "full")
	half := int64(UsageQueueBytes) / 2
	e.usageBytes.Add(half - 500) // room under half for less than the record's headers and metadata
	e.UsageHook(rpc(map[string]any{"RequestID": "ux-1", "Provider": "claude", "Model": "m", "Failure": map[string]any{"Body": strings.Repeat("f", 4000)},
		"ResponseHeaders": map[string][]string{"Retry-After": {"1"}}}))
	u := <-e.Usage
	if u.Rec.FailureBody != "" || u.Rec.ResponseHeaders != nil || e.Stats.Dropped()["usage_queue"] != 1 {
		t.Fatalf("past half: failure body %d bytes, headers %v, usage_queue %d; want both shed, counted once",
			len(u.Rec.FailureBody), u.Rec.ResponseHeaders, e.Stats.Dropped()["usage_queue"])
	}
	e.UsageDequeued(u.Bytes)
	e.usageBytes.Add(-(half - 500))
	e.UsageHook(rpc(map[string]any{"RequestID": "ux-2", "Provider": "claude", "Model": "m", "Failure": map[string]any{"Body": strings.Repeat("f", 100)}}))
	if u = <-e.Usage; u.Rec.FailureBody == "" || e.Stats.Dropped()["usage_queue"] != 1 {
		t.Fatalf("within half: failure body %q, usage_queue %d", u.Rec.FailureBody, e.Stats.Dropped()["usage_queue"])
	}
	e.UsageDequeued(u.Bytes)
	e.usageBytes.Add(UsageQueueBytes - 1000)
	e.UsageHook(rpc(map[string]any{"RequestID": "ux-3", "Provider": "claude", "Model": "m"}))
	if len(e.Usage) != 1 || e.Stats.Dropped()["usage_queue"] != 1 {
		t.Fatalf("a bare record near the full budget: queued %d, usage_queue %d", len(e.Usage), e.Stats.Dropped()["usage_queue"])
	}
}

// An extra-bearing input one byte over half still fits with just
// the failure body removed. The header is specific to this input.
func TestUsageAtHalfAndHeaderFallback(t *testing.T) {
	e := running(t, "full")
	const body = "synthetic failure text"
	raw := rpc(map[string]any{"RequestID": "usage-boundary", "Provider": "claude", "Model": "m", "Failure": map[string]any{"Body": body},
		"ResponseHeaders": map[string][]string{"Retry-After": {"17"}}})
	take := func() UsageItem {
		t.Helper()
		e.UsageHook(raw)
		if len(e.Usage) != 1 {
			t.Fatal("missing usage record")
		}
		return <-e.Usage
	}
	first := take()
	if first.Rec.FailureBody != body || first.Rec.ResponseHeaders.Get("Retry-After") != "17" {
		t.Fatal("missing initial usage extras")
	}
	e.UsageDequeued(first.Bytes)
	half := int64(UsageQueueBytes) / 2
	for extra := range int64(2) {
		occupied := half - first.Bytes + extra
		e.usageBytes.Add(occupied)
		u := take()
		want, charge := body, first.Bytes
		if extra == 1 {
			want = ""
			charge -= int64(len(body))
		}
		if u.Rec.FailureBody != want || u.Rec.ResponseHeaders.Get("Retry-After") != "17" || u.Bytes != charge || e.UsageBytes() != occupied+charge || e.Stats.Dropped()["usage_queue"] != uint64(extra) {
			t.Errorf("usage half + %d: body bytes=%d headers=%d charge=%d drops=%d", extra, len(u.Rec.FailureBody), len(u.Rec.ResponseHeaders), u.Bytes, e.Stats.Dropped()["usage_queue"])
		}
		e.UsageDequeued(u.Bytes)
		e.usageBytes.Add(-occupied)
		if e.UsageBytes() != 0 {
			t.Fatal("usage reservation not returned")
		}
	}
}
