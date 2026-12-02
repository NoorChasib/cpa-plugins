package capture

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/hooks"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/outbox"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/protocol"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/mask"
)

// TestBodyReservationHeldUntilWritten: the part of a begin's content-pool reservation that its
// envelope retains travels with the envelope to the writer and is released only after the outbox
// transaction, so a slow writer cannot hold pieces outside every budget while hooks admit new
// bodies into the freed pool. A small body's envelope retains more than its reservation, which is
// topped up from the pool to what the envelope retains (plugin 0.1.7).
func TestBodyReservationHeldUntilWritten(t *testing.T) {
	e := hooks.NewEngine()
	ob, err := outbox.Open(outbox.Options{Dir: filepath.Join(t.TempDir(), "data"), CapBytes: 1 << 40, Retention: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	defer ob.Close()
	m, _ := mask.New(mask.Config{})
	rt := &Runtime{opts: Options{Engine: e, Outbox: ob, Workers: 1, Masker: NewMaskerHolder(m, 0, 1<<20)},
		prefix: NewPrefixMap()}
	rt.initContexts()
	defer rt.drainStop()

	body := []byte(`{"model":"m","max_tokens":1,"messages":[{"role":"user","content":"synthetic budget text"}]}`)
	need := int64(len(body)) * hooks.BodyReserveFactor
	if !e.Pool.TryReserve(need) {
		t.Fatal("reserve")
	}
	b := &hooks.Begin{Req: protocol.BeforeAuth{RequestID: "budget-1", SourceFormat: "claude", Body: body, BodyLen: len(body)},
		ObservedAt: time.Now(), Reserved: need}
	rt.doBegin(b)
	r := takeWrite(t, rt)
	if got, want := e.Pool.Used(), retainedBytes(r.env, 0); got < want || got > max(need, want)+4096 {
		t.Fatalf("pool after the worker handed the begin over = %d, want what the envelope retains (%d; reservation %d) held until written", got, want, need)
	}
	rt.flush([]writeReq{r})
	if got := e.Pool.Used(); got != 0 {
		t.Fatalf("pool after the writer committed = %d", got)
	}
	if items, _ := ob.Pending(context.Background(), time.Now(), 10, 1<<30); len(items) != 1 {
		t.Fatalf("pending = %d", len(items))
	}
	// A request the writer drops (a permanent write error) is released too.
	rt.obWrite = func(context.Context, []outbox.NewEnvelope) (outbox.WriteResult, error) {
		return outbox.WriteResult{}, outbox.ErrClosed
	}
	e.Pool.TryReserve(100)
	rt.flush([]writeReq{{env: r.env, release: func() { e.Pool.Release(100) }}})
	if got := e.Pool.Used(); got != 0 {
		t.Fatalf("pool after a dropped group = %d", got)
	}
}
