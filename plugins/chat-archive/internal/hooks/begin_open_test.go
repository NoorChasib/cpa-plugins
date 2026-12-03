package hooks

import (
	"testing"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/protocol"
)

// closeByCompletion takes a completion with no completed_at for rid, which closes its entry (no
// later lifecycle shown, nothing held), and checks that it did.
func closeByCompletion(t *testing.T, e *Engine, rid string) {
	t.Helper()
	if _, ok := e.TakeCompletion(&Done{Req: protocol.Completion{RequestID: rid, Outcome: "succeeded"}}); !ok {
		t.Fatal("the completion was deferred")
	}
	if e.With(rid, false, func(*Entry) {}) {
		t.Fatal("the completion did not close the entry")
	}
}

// TestBeginOpenSurvivesEntryClose: a before-auth creates its entry, then an earlier lifecycle's
// completion closes it before the begin registers as open; and a metadata-only begin registered on the
// entry has its refused send rolled back after a completion closed the entry. Both go through the
// tombstone: the begin is registered (recreating the entry from its tombstone, numbering kept), and
// the rollback ends the open count the tombstone carries. (Before, registration and rollback looked up
// the live entry only: the begin did not hold the exchange's records behind it, and a rolled-back
// begin's count stayed open on the tombstone.) Every value is synthetic.
func TestBeginOpenSurvivesEntryClose(t *testing.T) {
	t.Run("before_registration", func(t *testing.T) {
		e := running(t, "full")
		const rid = "bo-reg"
		e.With(rid, true, func(en *Entry) { en.NextInputSeq = 2 }) // the before-auth's entry
		closeByCompletion(t, e, rid)
		e.openBegin(rid, true)
		if n := e.BeginsOpen(rid); n != 1 {
			t.Fatalf("open begins %d after registration, want 1", n)
		}
		var pending int32
		var seq uint32
		if !e.With(rid, false, func(en *Entry) { pending, seq = en.Pending, en.NextInputSeq }) || pending != 1 || seq != 2 {
			t.Fatalf("entry pending %d, next input seq %d: want it recreated from its tombstone with the begin pending", pending, seq)
		}
		e.unopenBegin(rid, true)
		if n := e.BeginsOpen(rid); n != 0 {
			t.Fatalf("open begins %d after the rollback", n)
		}
	})
	t.Run("before_rollback", func(t *testing.T) {
		e := running(t, "full")
		const rid = "bo-roll"
		e.With(rid, true, func(*Entry) {})
		e.openBegin(rid, false) // a metadata-only begin: no pending work keeps the entry open
		closeByCompletion(t, e, rid)
		if n := e.BeginsOpen(rid); n != 1 {
			t.Fatalf("open begins %d on the tombstone, want 1", n)
		}
		e.unopenBegin(rid, false)
		if n := e.BeginsOpen(rid); n != 0 {
			t.Fatalf("open begins %d after the rollback: the tombstone kept the refused begin open", n)
		}
	})
}
