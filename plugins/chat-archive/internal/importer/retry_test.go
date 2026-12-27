package importer

import (
	"context"
	"crypto/sha256"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/wire"
)

func TestMissingRefMustBeConsecutive(t *testing.T) {
	x := newH(t)
	x.enroll()
	path := x.mainFile(gProject, gSession)
	x.write(path, x.claude(gSession).UserText("one"))
	key := keyOfLine(t, x, path, 1)
	want := []wire.Reason{wire.ReasonMissingRef, wire.ReasonBusy, wire.ReasonMissingRef, wire.ReasonStoreUnavailable, wire.ReasonMissingRef, ""}
	n := 0
	x.env.HTTPClient = &http.Client{Transport: testTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == wire.PathCommit {
			if n < len(want) && want[n] != "" {
				x.srv.RejectKey(key, want[n])
			} else {
				x.srv.AcceptKey(key)
			}
			n++
		}
		return http.DefaultTransport.RoundTrip(req)
	})}
	x.mustRun()
	got := x.envelopes()
	if len(got) != len(want) || len(x.srv.Tombstones(x.sourceID)) != 0 {
		t.Fatalf("%d attempts, %d tombstones", len(got), len(x.srv.Tombstones(x.sourceID)))
	}
	for i, r := range got {
		if r.Envelope.Key != key || r.Envelope.Seq != 1 || r.Reason != want[i] || (i < 5 && r.Status != wire.StatusRetry) || (i == 5 && r.Status != wire.StatusOK) {
			t.Errorf("attempt %d: %s/%s", i, r.Status, r.Reason)
		}
	}
	x.checkHW()
}

func TestTransientRequestBudget(t *testing.T) {
	x := newH(t)
	x.enroll()
	x.write(x.mainFile(gProject, gSession), x.claude(gSession).UserText("retry"))
	var sleeps []time.Duration
	x.env.Sleep = func(_ context.Context, d time.Duration) error { sleeps = append(sleeps, d); return nil }
	for range 5 {
		x.srv.FailNext("POST "+wire.PathCommit, http.StatusServiceUnavailable, 10*time.Minute)
	}
	if rc := x.run(); rc != 1 || len(x.envelopes()) != 0 || !strings.Contains(x.meta().Faults, "upload_failed") {
		t.Errorf("first run rc=%d deliveries=%d faults=%s", rc, len(x.envelopes()), x.meta().Faults)
	}
	if !slices.Equal(sleeps, []time.Duration{10 * time.Minute, 10 * time.Minute, 10 * time.Minute, 10 * time.Minute}) {
		t.Errorf("sleep requests: %v", sleeps)
	}
	x.mustRun()
	if got := x.envelopes(); len(got) != 1 || got[0].Status != wire.StatusOK {
		t.Fatalf("recovery: %d deliveries", len(got))
	}
	x.checkHW()
}

func TestSkippedLinesAdvanceWithoutAcknowledgment(t *testing.T) {
	x := newH(t)
	x.enroll()
	x.writeRaw(x.mainFile(gProject, gSession), []byte("\n\n"))
	x.mustRun()
	c, err := x.state().cursors()
	if err != nil || len(c) != 1 {
		t.Fatalf("cursors=%v err=%v", c, err)
	}
	for _, cur := range c {
		if cur.EndOffset != 2 || cur.LineOrdinal != 2 || cur.LastSeq != 0 {
			t.Fatalf("skipped cursor=%+v", cur)
		}
	}
	h := x.srv.Heartbeats(x.sourceID)
	if len(x.envelopes()) != 0 || len(h) != 1 || !h[0].Outbox.LastAckAt.IsZero() || !h[0].Uploader.LastSuccessAt.IsZero() {
		t.Fatal("empty batch reported an upload or acknowledgment")
	}
}

func TestRejectedPieceKeepsItsReasonAfterTombstoneRefusal(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusRequestEntityTooLarge} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			x := newH(t)
			lim := wire.DefaultLimits
			lim.PieceInline = 64
			x.enrollWithLimits(lim)
			x.write(x.mainFile(gProject, gSession), x.claude(gSession).UserText(strings.Repeat("rejected text ", 40)))
			x.srv.FailNext("PUT "+wire.PathPiecePrefix, http.StatusUnprocessableEntity, 0)
			x.srv.FailNext("POST "+wire.PathCommit, status, 0)
			if rc := x.run(); rc != 1 || !strings.Contains(x.out.String(), "tombstone-only commit refused") {
				t.Errorf("tombstone refusal not reported: %d", rc)
			}
			stored, err := x.state().deadRows(string(wire.ReasonMaskViolation), "dead", 0)
			if err != nil || len(stored) != 1 || stored[0].Seq != 1 {
				t.Fatalf("missing mask violation: dead=%d err=%v", len(stored), err)
			}
			pending, err := x.state().pendingTombstones()
			if err != nil || len(pending) != 1 || pending[0].Reason != wire.TombRejectedLocal || pending[0].Seq != 1 {
				t.Fatalf("missing original tombstone: pending=%d err=%v", len(pending), err)
			}
			x.mustRun()
			tombs := x.srv.Tombstones(x.sourceID)
			if len(tombs) != 1 || tombs[0].Reason != wire.TombRejectedLocal || tombs[0].Seq != 1 || len(x.envelopes()) != 0 {
				t.Fatalf("tombstones=%d envelopes=%d", len(tombs), len(x.envelopes()))
			}
			x.checkHW()
			if rc := Main([]string{"requeue", "--reason", "mask_violation", "--remask"}, x.env); rc != 0 {
				t.Fatalf("remask retry rc=%d", rc)
			}
			if got := x.envelopes(); len(got) != 1 || got[0].Envelope.Seq != 2 || got[0].Status != wire.StatusOK {
				t.Fatal("remasked envelope did not reach the archive under a fresh sequence")
			}
			x.checkHW()
		})
	}
}

func TestRejectedPieceOmitsUnreferencedInlineData(t *testing.T) {
	x := newH(t)
	lim := wire.DefaultLimits
	lim.PieceInline = 64
	x.enrollWithLimits(lim)
	c := x.claude(gSession)
	// Only the image is large enough for PUT. Its rejected record also
	// contains a small text piece that the accepted record does not need.
	image := make([]byte, 2048)
	for i := range image {
		image[i] = byte(i)
	}
	x.write(x.mainFile(gProject, gSession), c.UserBlocks("only in rejected record", image), c.UserText("surviving text"))
	x.srv.FailNext("PUT "+wire.PathPiecePrefix, http.StatusUnprocessableEntity, 0)
	x.mustRun()
	if got := x.envelopes(); len(got) != 1 || got[0].Envelope.Seq != 2 || got[0].Status != wire.StatusOK {
		t.Fatal("expected only the second envelope")
	}
	if _, _, ok := x.srv.Piece(sha256.Sum256([]byte("only in rejected record"))); ok {
		t.Fatal("sent an inline piece belonging only to a rejected record")
	}
	if _, _, ok := x.srv.Piece(sha256.Sum256([]byte("surviving text"))); !ok {
		t.Fatal("lost the surviving inline piece")
	}
	x.checkHW()
}
