package uploader

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/hooks"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/outbox"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/canon"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/client"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/wire"
)

func TestAuthPauseSurvivesLateResults(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		u := &Uploader{opts: Options{Stats: hooks.NewStats()}, stop: make(chan struct{})}
		u.fail(client.ErrUnauthorized)
		until := time.Now().Add(15 * time.Minute)
		check := func(label string) {
			t.Helper()
			if !u.authPaused() || u.pauseTil.Before(until) || !u.opts.Stats.HasFault("auth_failed") {
				t.Errorf("%s canceled auth pause: deadline=%v state=%v", label, u.pauseTil, u.Stats())
			}
		}
		u.succeeded()
		check("late success")
		u.fail(io.ErrUnexpectedEOF)
		check("late connection error")
		time.Sleep(15*time.Minute - time.Nanosecond)
		check("just before deadline")
		time.Sleep(time.Nanosecond)
		if u.authPaused() {
			t.Fatal("pause did not expire")
		}
		u.succeeded()
		if u.opts.Stats.HasFault("auth_failed") {
			t.Fatal("fault not cleared after recovery")
		}
	})
}

func TestRetryAfterIsAMinimum(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := testMedia(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusServiceUnavailable, Header: http.Header{"Retry-After": {"5"}}, Body: io.NopCloser(strings.NewReader(""))}, nil
		})
		m.u.fail(&client.RetryAfterError{After: 10 * time.Minute})
		if got := time.Until(m.u.pauseTil); got < 10*time.Minute {
			t.Errorf("upload retries after %s", got)
		}
		m.pending = []mediaItem{{mf: wire.MediaFetch{RequestID: "retry"}}}
		m.sendDue(t.Context())
		if len(m.pending) != 1 || time.Until(m.pending[0].next) < 5*time.Second {
			t.Errorf("media retry shortened: %+v", m.pending)
		}
	})
}

func TestPartialLimitsDoNotDisableUploader(t *testing.T) {
	for _, field := range []string{"need_hashes", "commit_envelopes", "commit_raw"} {
		t.Run(field, func(t *testing.T) {
			lim := wire.DefaultLimits
			switch field {
			case "need_hashes":
				lim.NeedHashes = 0
			case "commit_envelopes":
				lim.CommitEnvelopes = 0
			case "commit_raw":
				lim.CommitRaw = 0
			}
			f := setup(t, lim)
			err := f.up.sync(t.Context())
			if err == nil || f.up.Limits() != wire.DefaultLimits || f.up.synced || !strings.Contains(err.Error(), "limits") {
				t.Fatalf("accepted incomplete limits: %+v err=%v", f.up.Limits(), err)
			}
			f.up.fail(err)
			if f.up.Stats().ConsecutiveFailures != 1 || f.up.pauseTil.IsZero() {
				t.Error("invalid limits did not trigger backoff")
			}
			f.srv.SetLimits(wire.DefaultLimits)
			if err := f.up.sync(t.Context()); err != nil || !f.up.synced {
				t.Fatalf("valid limits rejected: %v", err)
			}
		})
	}
}

func TestTerminalRejectionClearsMissingCount(t *testing.T) {
	for _, put := range []bool{false, true} {
		t.Run(map[bool]string{false: "commit", true: "put"}[put], func(t *testing.T) {
			f := setup(t, wire.DefaultLimits)
			p := canon.NewPiece(wire.PieceText, "", []byte("missing"))
			e := beginEnv(t, "miss", p)
			if _, err := f.ob.Write(t.Context(), []outbox.NewEnvelope{e}); err != nil {
				t.Fatal(err)
			}
			batch, err := f.ob.Pending(t.Context(), time.Now(), 10, 1<<20)
			if err != nil || len(batch) != 1 {
				t.Fatalf("pending=%d err=%v", len(batch), err)
			}
			apply := func(status wire.Status, reason wire.Reason) error {
				return f.up.apply(t.Context(), batch, wire.CommitResponse{Epoch: 1, Results: []wire.CommitResult{{Seq: 1, Status: status, Reason: reason}}}, nil)
			}
			if err := apply(wire.StatusRetry, wire.ReasonMissingRef); err != nil || f.up.missing[1] != 1 {
				t.Fatalf("missing_ref not counted: %v", err)
			}
			if put {
				_, err = f.up.deadForPieces(t.Context(), batch, map[wire.Hash]bool{p.Hash: true})
			} else {
				err = apply(wire.StatusRejected, wire.ReasonMaskViolation)
			}
			if err != nil {
				t.Fatal(err)
			}
			dead, err := f.ob.DeadLetters(t.Context(), string(wire.ReasonMaskViolation), 0, 2, 1)
			if err != nil || len(dead) != 1 || len(f.up.missing) != 0 {
				t.Fatalf("dead=%d missing counters=%v err=%v", len(dead), f.up.missing, err)
			}
		})
	}
}

func TestIncompleteCommitResultsStayPending(t *testing.T) {
	f := setup(t, wire.DefaultLimits)
	var envs []outbox.NewEnvelope
	for _, id := range []string{"absent", "unknown", "busy", "missing", "ok", "tomb"} {
		envs = append(envs, beginEnv(t, id))
	}
	ctx := t.Context()
	if _, err := f.ob.Write(ctx, envs); err != nil {
		t.Fatal(err)
	}
	if err := f.ob.Apply(ctx, 1, 0, []outbox.Outcome{{Seq: 6, Kind: outbox.OutDeadLocal, Reason: wire.TombRejectedLocal}}); err != nil {
		t.Fatal(err)
	}
	items, err := f.ob.Pending(ctx, time.Now(), 10, 1<<20)
	if err != nil || len(items) != 6 {
		t.Fatalf("initial page=%d err=%v", len(items), err)
	}
	resp := wire.CommitResponse{Epoch: 1, Results: []wire.CommitResult{
		{Seq: 2, Status: "unknown"},
		{Seq: 3, Status: wire.StatusRetry, Reason: wire.ReasonBusy},
		{Seq: 4, Status: wire.StatusRetry, Reason: wire.ReasonMissingRef},
		{Seq: 5, Status: wire.StatusOK},
	}}
	if err := f.up.apply(ctx, items, resp, nil); err != nil {
		t.Fatal(err)
	}
	pending, err := f.ob.Pending(ctx, time.Now().Add(time.Hour), 10, 1<<20)
	if err != nil || len(pending) != 5 || pending[4].Seq != 6 || pending[4].Tomb == nil {
		t.Fatalf("pending=%d err=%v, want four retries and a tombstone", len(pending), err)
	}
	for i, it := range pending[:4] {
		if it.Seq != uint64(i+1) || it.Attempts != 1 || it.Tomb != nil {
			t.Errorf("retry %d: seq=%d attempts=%d", i, it.Seq, it.Attempts)
		}
	}
	if len(f.up.missing) != 1 || f.up.missing[4] != 1 {
		t.Errorf("missing reference counters: %v", f.up.missing)
	}
}

// A terminal decision for one hash must survive a later failure in the
// same batch. Drive the next poll explicitly so the whole sequence is observable.
func TestRejectedPieceSurvivesLaterBatchFailure(t *testing.T) {
	for _, tc := range []struct {
		name   string
		route  string
		status int
	}{
		{"split commit", "POST " + wire.PathCommit, http.StatusRequestEntityTooLarge},
		{"split after second PUT", "PUT " + wire.PathPiecePrefix, http.StatusBadRequest},
		{"transient second PUT", "PUT " + wire.PathPiecePrefix, http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lim := wire.DefaultLimits
			lim.PieceInline = 64
			f := setup(t, lim)
			ctx := t.Context()
			if err := f.up.sync(ctx); err != nil {
				t.Fatal(err)
			}
			bad := canon.NewPiece(wire.PieceText, "", []byte(strings.Repeat("first refused ", 20)))
			good := canon.NewPiece(wire.PieceText, "", []byte(strings.Repeat("second accepted ", 20)))
			rows := []outbox.NewEnvelope{beginEnv(t, "r1", bad), beginEnv(t, "r2", good), beginEnv(t, "r3")}
			if _, err := f.ob.Write(ctx, rows); err != nil {
				t.Fatal(err)
			}
			f.srv.FailNext("PUT "+wire.PathPiecePrefix, http.StatusUnprocessableEntity, 0)
			f.srv.FailNext(tc.route, tc.status, 0)
			for round := range 4 {
				items, err := f.ob.Pending(ctx, time.Now().Add(time.Hour), 10, 1<<20)
				if err != nil || round == 0 && len(items) != 3 {
					t.Fatalf("pending=%d err=%v", len(items), err)
				}
				if len(items) == 0 {
					break
				}
				err = f.up.upload(ctx, items)
				if round == 0 && tc.status == http.StatusServiceUnavailable {
					var busy *client.RetryAfterError
					if !errors.As(err, &busy) {
						t.Fatalf("missing transient error: %v", err)
					}
				} else if err != nil {
					t.Fatal(err)
				}
			}
			dead, err := f.ob.DeadLetters(ctx, string(wire.ReasonMaskViolation), 0, 4, 4)
			if err != nil || len(dead) != 1 || dead[0].Seq != 1 || len(f.deads) != 1 || f.deads[0] != rows[0].Key {
				t.Errorf("lost piece refusal: dead rows=%d notifications=%d err=%v", len(dead), len(f.deads), err)
			}
			if _, _, ok := f.srv.Piece(bad.Hash); ok {
				t.Error("re-uploaded a piece after rejecting it")
			}
			got := f.srv.Envelopes(f.src)
			if len(got) != 2 || got[0].Envelope.Seq != 2 || got[1].Envelope.Seq != 3 || got[0].Status != wire.StatusOK || got[1].Status != wire.StatusOK {
				t.Errorf("archive processed %d envelopes, want only two unaffected records", len(got))
			}
			tombs := f.srv.Tombstones(f.src)
			if len(tombs) != 1 || tombs[0].Seq != 1 || tombs[0].Reason != wire.TombRejectedLocal || f.ob.Meta().HW != 3 || f.srv.HW(f.src, f.ob.Meta().OutboxID) != 3 || pending(t, f.ob) != 0 {
				t.Errorf("tombstones=%d HW=%d pending=%d", len(tombs), f.ob.Meta().HW, pending(t, f.ob))
			}
		})
	}
}
