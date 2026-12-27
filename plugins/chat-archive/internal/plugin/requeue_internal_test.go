package plugin

import (
	"net/http"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/outbox"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/uploader"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/canon"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/wire"
)

// No background worker: each runJob is exactly one maintenance tick.
func openJobOutbox(t *testing.T, p *Plugin, dir string) *runtimeState {
	t.Helper()
	ob, err := outbox.Open(outbox.Options{Dir: dir, Retention: 24 * time.Hour, CapBytes: 1 << 30})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ob.Close() })
	rs := &runtimeState{ob: ob, up: uploader.New(uploader.Options{Outbox: ob, Stats: p.engine.Stats})}
	p.rt, p.state = rs, StateRunning
	return rs
}

func seedJobRow(t *testing.T, rs *runtimeState) {
	t.Helper()
	body, err := canon.Marshal(wire.ExchangeAttempt{RequestID: "retry", Ordinal: 1, ObservedAt: time.Unix(5, 0).UTC(), ToFormat: "claude", Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	e := outbox.NewEnvelope{Kind: wire.KindExchangeAttempt, Key: wire.ExchangeAttemptKey("retry", 1), CreatedAt: time.Unix(5, 0), Body: body}
	if _, err := rs.ob.Write(t.Context(), []outbox.NewEnvelope{e}); err != nil {
		t.Fatal(err)
	}
	rejectJobRow(t, rs, 1)
}

func rejectJobRow(t *testing.T, rs *runtimeState, seq uint64) {
	t.Helper()
	if err := rs.ob.Apply(t.Context(), 1, seq, []outbox.Outcome{{Seq: seq, Kind: outbox.OutDead, Reason: string(wire.ReasonMaskViolation)}}); err != nil {
		t.Fatal(err)
	}
}

func enqueueJob(t *testing.T, p *Plugin) {
	t.Helper()
	q := url.Values{"reason": {string(wire.ReasonMaskViolation)}}
	if r := p.requeue(q); r.StatusCode != http.StatusAccepted {
		t.Fatalf("enqueue=%d", r.StatusCode)
	}
	if r := p.requeue(q); r.StatusCode != http.StatusConflict || string(r.Body) != `{"error":"job_running"}` {
		t.Fatalf("busy=%d %s", r.StatusCode, r.Body)
	}
}

func TestRequeueBoundToOriginalOutbox(t *testing.T) {
	for _, same := range []bool{false, true} {
		t.Run(map[bool]string{false: "different", true: "same"}[same], func(t *testing.T) {
			p := New(nil)
			dir := filepath.Join(t.TempDir(), "a")
			a := openJobOutbox(t, p, dir)
			seedJobRow(t, a)
			enqueueJob(t, p)
			if err := a.ob.Close(); err != nil {
				t.Fatal(err)
			}
			if !same {
				dir = filepath.Join(t.TempDir(), "b")
			}
			b := openJobOutbox(t, p, dir)
			if !same {
				seedJobRow(t, b)
			}
			p.runJob(t.Context(), b)
			j := p.jobs.snapshot()[0]
			if same {
				if j.State != "done" || j.Requeued != 1 || b.ob.Meta().NextSeq != 3 {
					t.Fatalf("same-outbox resume=%+v", j)
				}
			} else if j.State != "failed" || j.Processed != 0 || b.ob.Meta().NextSeq != 2 {
				t.Fatalf("job crossed outboxes: %+v next_seq=%d", j, b.ob.Meta().NextSeq)
			}
		})
	}
}

func TestRequeueExcludesRejectedReplacements(t *testing.T) {
	old := RequeueChunk
	RequeueChunk = 1
	defer func() { RequeueChunk = old }()
	p := New(nil)
	rs := openJobOutbox(t, p, filepath.Join(t.TempDir(), "rejections"))
	seedJobRow(t, rs)
	enqueueJob(t, p)
	p.runJob(t.Context(), rs)
	rejectJobRow(t, rs, 2)
	p.runJob(t.Context(), rs)
	j := p.jobs.snapshot()[0]
	if j.State != "done" || j.Requeued != 1 || j.Processed != 1 || rs.ob.Meta().NextSeq != 3 {
		t.Fatalf("job selected replacement: %+v next_seq=%d", j, rs.ob.Meta().NextSeq)
	}
	enqueueJob(t, p)
	p.runJob(t.Context(), rs)
	if rs.ob.Meta().NextSeq != 4 {
		t.Fatal("a new job could not requeue the replacement")
	}
}
