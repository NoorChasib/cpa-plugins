package outbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/diskstall"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/wire"
)

func TestApplyOrderedAckGroups(t *testing.T) {
	o, c := openTest(t)
	var envs []NewEnvelope
	for i := range 517 {
		envs = append(envs, attemptEnv(t, "ack", uint32(i+1)))
	}
	mustWrite(t, o, envs...)
	var outs []Outcome
	for i := range 513 {
		outs = append(outs, Outcome{Seq: uint64(i + 1), Kind: OutAck})
	}
	due := c.t.Add(time.Hour)
	outs = append(outs,
		Outcome{Seq: 513, Kind: OutAck},
		Outcome{Seq: 513, Kind: OutDeadLocal, Reason: wire.TombRejectedLocal}, // already acked
		Outcome{Seq: 514, Kind: OutDeadLocal, Reason: wire.TombRejectedLocal},
		Outcome{Seq: 514, Kind: OutAck}, // envelope ack cannot retire the tomb
		Outcome{Seq: 515, Kind: OutDeadLocal, Reason: wire.TombRejectedTooLarge},
		Outcome{Seq: 515, Kind: OutAck, Tomb: true},
		Outcome{Seq: 516, Kind: OutRetry, NextAttempt: due},
		Outcome{Seq: 517, Kind: OutRetry, NextAttempt: due},
		Outcome{Seq: 517, Kind: OutAck},
	)
	if err := o.Apply(ctx, 7, 513, outs); err != nil {
		t.Fatal(err)
	}
	var got int
	if err := o.read.QueryRow("SELECT count(*) FROM envelopes WHERE state=2 AND acked_at=? AND acked_epoch=7 AND attempts=0", c.t.UnixNano()).Scan(&got); err != nil || got != 514 {
		t.Fatalf("acked %d: %v", got, err)
	}
	if meta := o.Meta(); meta.HW != 513 || !meta.LastAckAt.Equal(c.t) {
		t.Fatalf("meta %+v", meta)
	}
	items, err := o.Pending(ctx, due, 10, 1<<20)
	if err != nil || len(items) != 2 || items[0].Seq != 514 || items[0].Tomb == nil || items[0].Tomb.Reason != wire.TombRejectedLocal || items[1].Seq != 516 || items[1].Attempts != 1 {
		t.Fatalf("pending=%+v: %v", items, err)
	}
}

func TestPendingSparseRefsAndByteLimit(t *testing.T) {
	o, c := openTest(t)
	e := history(3)
	seed := make([]NewEnvelope, 520)
	for i := range seed {
		seed[i] = e
		seed[i].Key = fmt.Sprint(i)
		if i%3 == 0 {
			seed[i].Refs = nil
			seed[i].Pieces = nil
		}
	}
	mustWrite(t, o, seed...)
	due := c.t.Add(time.Hour)
	if err := o.Apply(ctx, 1, 0, []Outcome{
		{Seq: 1, Kind: OutRetry, NextAttempt: due},
		{Seq: 3, Kind: OutDeadLocal, Reason: wire.TombRejectedTooLarge},
		{Seq: 5, Kind: OutAck},
		{Seq: 6, Kind: OutRetry, NextAttempt: c.t},
		{Seq: 514, Kind: OutDeadLocal, Reason: wire.TombRejectedLocal},
	}); err != nil {
		t.Fatal(err)
	}
	// Confirm the raw fallback owns its bytes across cursor advances.
	raw := []byte(`{"raw":true}`)
	if _, err := o.db.Exec("UPDATE envelopes SET body=?,body_len=? WHERE seq=2", raw, len(raw)); err != nil {
		t.Fatal(err)
	}
	items, err := o.Pending(ctx, c.t, 1000, 1<<30)
	if err != nil || len(items) != 518 || !bytes.Equal(items[0].Envelope, raw) {
		t.Fatalf("pending=%d: %v", len(items), err)
	}
	want := slices.Clone(e.Refs)
	slices.SortFunc(want, func(a, b wire.Hash) int { return bytes.Compare(a[:], b[:]) })
	for i, it := range items {
		if i > 0 && items[i-1].Seq >= it.Seq {
			t.Fatalf("unordered seq %d", it.Seq)
		}
		switch it.Seq {
		case 1, 5:
			t.Fatalf("not due: %d", it.Seq)
		case 3, 514:
			reason := wire.TombRejectedTooLarge
			if it.Seq == 514 {
				reason = wire.TombRejectedLocal
			}
			if it.Tomb == nil || it.Tomb.Reason != reason || len(it.Refs) != 0 || it.Envelope != nil {
				t.Fatalf("bad tombstone %+v", it)
			}
		default:
			if it.Tomb != nil || it.Seq == 6 && it.Attempts != 1 {
				t.Fatalf("bad envelope %+v", it)
			}
			refs := want
			if (it.Seq-1)%3 == 0 {
				refs = nil
			}
			if !slices.Equal(it.Refs, refs) {
				t.Fatalf("incorrect refs on %d", it.Seq)
			}
		}
	}
	exact := items[0].Size() + items[1].Size() + items[2].Size()
	for _, test := range []struct {
		limit  int
		budget int64
		want   int
	}{{0, exact, 0}, {1, exact, 1}, {10, 0, 1}, {10, exact - 1, 2}, {10, exact, 3}} {
		got, err := o.Pending(ctx, c.t, test.limit, test.budget)
		if err != nil || len(got) != test.want || !reflect.DeepEqual(got, items[:test.want]) && test.want > 0 {
			t.Fatalf("%+v: got %d items, %v", test, len(got), err)
		}
	}
}

func TestPendingEmptySnapshotInvalidation(t *testing.T) {
	o, c := openTest(t)
	check := func(want uint64) {
		t.Helper()
		s, err := o.Stats(ctx)
		if err != nil || s.Pending != want || o.pendingEmpty != (want == 0) {
			t.Fatalf("stats=%+v empty=%v err=%v", s, o.pendingEmpty, err)
		}
	}
	pending := func(at time.Time, seq uint64) {
		t.Helper()
		items, err := o.Pending(ctx, at, 1, 1<<20)
		if err != nil || seq == 0 && len(items) != 0 || seq != 0 && (len(items) != 1 || items[0].Seq != seq) {
			t.Fatalf("pending=%+v, want seq %d, err=%v", items, seq, err)
		}
	}
	check(0)
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := o.Pending(canceled, c.t, 1, 1<<20); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled lookup: %v", err)
	}
	if _, err := o.Stats(canceled); err == nil || o.pendingEmpty {
		t.Fatal("failed snapshot certified idle")
	}
	check(0)
	e := attemptEnv(t, "one", 1)
	mustWrite(t, o, e)
	pending(c.t, 1)
	due := c.t.Add(time.Hour)
	if err := o.Apply(ctx, 1, 0, []Outcome{{Seq: 1, Kind: OutRetry, NextAttempt: due}}); err != nil {
		t.Fatal(err)
	}
	check(1)
	pending(c.t, 0)
	pending(due, 1)
	if err := o.Apply(ctx, 1, 0, []Outcome{{Seq: 1, Kind: OutDeadLocal, Reason: wire.TombRejectedLocal}}); err != nil {
		t.Fatal(err)
	}
	check(1)
	pending(c.t, 1)
	if err := o.Apply(ctx, 1, 1, []Outcome{{Seq: 1, Tomb: true, Kind: OutAck}}); err != nil {
		t.Fatal(err)
	}
	check(0)
	if _, err := o.Requeue(ctx, 1, e); err != nil {
		t.Fatal(err)
	}
	pending(c.t, 2)
	if err := o.Apply(ctx, 1, 2, []Outcome{{Seq: 2, Kind: OutAck}}); err != nil {
		t.Fatal(err)
	}
	check(0)
	if _, _, err := o.Replay(ctx, 2, "archive", 1); err != nil {
		t.Fatal(err)
	}
	pending(c.t, 2)
}

func TestConcurrentStatsNeverHideCommittedWrites(t *testing.T) {
	o, c := openTest(t)
	for i := range 20 {
		if _, err := o.Stats(ctx); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { _, err := o.Stats(ctx); done <- err }()
		mustWrite(t, o, attemptEnv(t, "race", uint32(i+1)))
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		items, err := o.Pending(ctx, c.t, 1, 1<<20)
		if err != nil || len(items) != 1 || items[0].Seq != uint64(i+1) {
			t.Fatalf("invisible write %d: %+v %v", i, items, err)
		}
		if err := o.Apply(ctx, 1, 0, []Outcome{{Seq: items[0].Seq, Kind: OutAck}}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestStoredPiecesPreservesOrderAndIsolatesFailures(t *testing.T) {
	o, _ := openTest(t)
	o.read.SetMaxOpenConns(1)
	blob, inline := gcPieces(t)
	e := history(10)
	e.Pieces = append(e.Pieces, blob, inline)
	e.Refs = benchRefs(e.Pieces)
	mustWrite(t, o, e)
	// One reference is missing. A duplicate and the blob span two groups.
	hashes := append([]wire.Hash{inline.Hash, blob.Hash, {}, inline.Hash}, e.Refs...)
	want := append([]wire.Hash{inline.Hash, blob.Hash, inline.Hash}, e.Refs...)
	check := func(want []wire.Hash) {
		t.Helper()
		var got []wire.Hash
		readCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		for h, sp := range o.StoredPieces(readCtx, hashes) {
			// A consumer can take the only reader while the iterator is paused.
			single, err := o.StoredPiece(readCtx, h)
			if err != nil || !reflect.DeepEqual(sp, single) {
				t.Fatalf("piece %x: %v", h[:4], err)
			}
			got = append(got, h)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("piece order or membership changed: %v", got)
		}
	}
	check(want)
	// A malformed raw length in one row fails the batched scan. Its peers
	// must still be loaded, with only that piece missing.
	if _, err := o.db.Exec("UPDATE pieces SET raw_len='invalid' WHERE hash=?", e.Refs[1][:]); err != nil {
		t.Fatal(err)
	}
	check(slices.DeleteFunc(want, func(h wire.Hash) bool { return h == e.Refs[1] }))
	readCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	n := 0
	for range o.StoredPieces(readCtx, hashes) {
		n++
		cancel()
	}
	if n != 1 {
		t.Fatalf("yielded %d pieces despite cancellation", n)
	}
}

func TestPendingMergesFreshAndRetryRanges(t *testing.T) {
	o, _ := openTest(t)
	var envs []NewEnvelope
	for i := range 7 {
		envs = append(envs, attemptEnv(t, "ranges", uint32(i+1)))
	}
	mustWrite(t, o, envs...)
	if err := o.Apply(ctx, 1, 0, []Outcome{
		{Seq: 1, Kind: OutRetry, NextAttempt: time.Unix(0, 2)},
		{Seq: 2, Kind: OutRetry, NextAttempt: time.Unix(0, -1)},
		{Seq: 4, Kind: OutDeadLocal, Reason: wire.TombRejectedLocal},
		{Seq: 5, Kind: OutRetry, NextAttempt: time.Unix(0, -3)},
		{Seq: 6, Kind: OutRetry, NextAttempt: time.Unix(0, 1)},
	}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		at  int64
		seq []uint64
	}{
		{-4, []uint64{4}},
		{-3, []uint64{4, 5}},
		{-1, []uint64{2, 4, 5}},
		{0, []uint64{2, 3, 4, 5, 7}},
		{1, []uint64{2, 3, 4, 5, 6, 7}},
		{2, []uint64{1, 2, 3, 4, 5, 6, 7}},
	} {
		for _, limit := range []int{0, 1, 3, 7} {
			items, err := o.Pending(ctx, time.Unix(0, tc.at), limit, 1<<20)
			var got []uint64
			for _, it := range items {
				got = append(got, it.Seq)
			}
			if err != nil || !slices.Equal(got, tc.seq[:min(limit, len(tc.seq))]) {
				t.Fatalf("time=%d limit=%d: sequences=%v %v", tc.at, limit, got, err)
			}
		}
	}
}

// Hold the WAL sync between invalidation and publication, when a reader
// can legitimately see the old empty snapshot. It must not cache that result.
func TestStatsDuringPendingCommit(t *testing.T) {
	if err := diskstall.Install(); err != nil {
		t.Fatal(err)
	}
	o, c := openTest(t)
	if s, err := o.Stats(ctx); err != nil || s.Pending != 0 || !o.pendingEmpty {
		t.Fatal("initial empty snapshot missing")
	}
	hold := make(chan struct{})
	stall := diskstall.Arm(diskstall.Rule{Dir: filepath.Dir(o.Path()), Ops: diskstall.Sync, Files: diskstall.WAL, Hold: hold})
	defer stall.Disarm()
	done := make(chan error, 1)
	e := attemptEnv(t, "overlap", 1)
	go func() { _, err := o.Write(ctx, []NewEnvelope{e}); done <- err }()
	if !stall.WaitFor(5*time.Second, func(s diskstall.Stats) bool { return s.Waiting == 1 }) {
		t.Fatal("commit never reached WAL sync")
	}
	read := make(chan error, 1)
	go func() {
		s, err := o.Stats(ctx)
		if err == nil && s.Pending != 0 {
			err = fmt.Errorf("incomplete commit already visible: %d pending", s.Pending)
		}
		read <- err
	}()
	select {
	case err := <-read:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("read blocked by writer sync")
	}
	o.mu.Lock()
	empty, committing := o.pendingEmpty, o.pendingCommits
	o.mu.Unlock()
	if empty || committing != 1 {
		t.Fatalf("empty=%v, commits=%d", empty, committing)
	}
	close(hold)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got, err := o.Pending(ctx, c.t, 1, 1<<20); err != nil || len(got) != 1 || got[0].Key != e.Key {
		t.Fatalf("committed write missing: %v %v", got, err)
	}
}

func TestSequenceBoundsWithSparseTombstones(t *testing.T) {
	o, _ := openTest(t)
	check := func(next, first uint64) {
		t.Helper()
		if err := o.loadMeta(ctx); err != nil {
			t.Fatal(err)
		}
		if got := o.Meta().NextSeq; got != next {
			t.Fatalf("next sequence=%d, want %d", got, next)
		}
		from, to, err := o.Replay(ctx, 1, "archive", 0)
		if err != nil || to != first-1 || (from == 0) != (to == 0) {
			t.Fatalf("gap %d..%d before %d: %v", from, to, first, err)
		}
	}
	check(1, 1)
	if _, err := o.db.Exec("INSERT INTO tombstones(seq,key,reason,state,created_at) VALUES(9,'nine','local',0,1)"); err != nil {
		t.Fatal(err)
	}
	check(10, 9)
	if _, err := o.db.Exec(`INSERT INTO envelopes(seq,key,kind,created_at,state,body,body_len,bytes_total)
 VALUES(3,'three','attempt',1,0,x'7b7d',2,2),(15,'fifteen','attempt',1,0,x'7b7d',2,2)`); err != nil {
		t.Fatal(err)
	}
	check(16, 3)
	if _, err := o.db.Exec("INSERT INTO tombstones(seq,key,reason,state,created_at) VALUES(1,'one','local',0,1),(27,'last','local',0,1)"); err != nil {
		t.Fatal(err)
	}
	check(28, 1)
}

func TestAckGroupsSeekSequenceIDs(t *testing.T) {
	o, _ := openTest(t)
	for _, n := range []int{1, 2, 32, wire.TargetCommitEnvelopes, 512} {
		for _, stride := range []int{1, 2} {
			acks := make([]Outcome, n)
			for i := range acks {
				acks[i] = Outcome{Seq: uint64(i*stride + 1), Kind: OutAck}
			}
			statement, args := ackStatement(1, 2, acks)
			want := n + 2
			if stride == 1 && n > 2 {
				want = 4
			}
			if len(args) != want {
				t.Fatalf("ack %d stride %d has %d binds, want %d", n, stride, len(args), want)
			}
			rows, err := o.db.Query("EXPLAIN QUERY PLAN "+statement, args...)
			if err != nil {
				t.Fatal(err)
			}
			var plan string
			for rows.Next() {
				var id, parent, unused int
				var detail string
				if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
					rows.Close()
					t.Fatal(err)
				}
				plan += detail + " "
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(plan, "SEARCH envelopes USING INTEGER PRIMARY KEY") {
				t.Errorf("ack %d stride %d: %s", n, stride, plan)
			}
		}
	}
}

func TestAckRangeDoesNotBridgeMissingOutcomes(t *testing.T) {
	o, c := openTest(t)
	envs := make([]NewEnvelope, 10)
	for i := range envs {
		envs[i] = attemptEnv(t, "entry", uint32(i+1))
	}
	mustWrite(t, o, envs...)
	apply := func(ids ...uint64) error {
		acks := make([]Outcome, len(ids))
		for i, id := range ids {
			acks[i] = Outcome{Seq: id, Kind: OutAck}
		}
		return o.Apply(t.Context(), 1, 0, acks)
	}
	if err := apply(1, 2, 2, 4); err != nil {
		t.Fatal(err)
	}
	if err := apply(7, 6, 5); err != nil {
		t.Fatal(err)
	}
	if err := apply(8, 9, 10); err != nil {
		t.Fatal(err)
	}
	if err := apply(math.MaxUint64, 0, 1); err == nil {
		t.Fatal("acknowledged out-of-range sequence numbers")
	}
	items, err := o.Pending(t.Context(), c.t, 10, 1<<20)
	if err != nil || len(items) != 1 || items[0].Seq != 3 {
		t.Fatalf("pending items after sparse ACKs: %d, err=%v", len(items), err)
	}
}

func TestAckConstraintRollsBackAllOutcomes(t *testing.T) {
	o, c := openTest(t)
	mustWrite(t, o, attemptEnv(t, "a", 1), attemptEnv(t, "b", 1), attemptEnv(t, "c", 1), attemptEnv(t, "d", 1))
	before := o.Meta()
	// Make the second row of an ACK group fail after the earlier retry.
	if _, err := o.db.Exec("CREATE UNIQUE INDEX test_one_ack ON envelopes(acked_epoch) WHERE state=2"); err != nil {
		t.Fatal(err)
	}
	outcomes := []Outcome{{Seq: 1, Kind: OutRetry, NextAttempt: c.t.Add(time.Hour)}, {Seq: 2, Kind: OutAck}, {Seq: 3, Kind: OutAck}, {Seq: 4, Kind: OutAck}}
	// Two ACKs use the exact ID list. Three consecutive ACKs use a range.
	for _, n := range []int{3, 4} {
		if err := o.Apply(ctx, 1, uint64(n), outcomes[:n]); err == nil {
			t.Fatal("expected unique constraint failure")
		}
		items, err := o.Pending(ctx, c.t, 5, 1<<20)
		if err != nil || len(items) != 4 || items[0].Attempts != 0 || o.Meta() != before {
			t.Fatalf("failed update changed pending state: %d %v", len(items), err)
		}
	}
	if _, err := o.db.Exec("DROP INDEX test_one_ack"); err != nil {
		t.Fatal(err)
	}
	if err := o.Apply(ctx, 1, 4, outcomes); err != nil {
		t.Fatal(err)
	}
	if items, err := o.Pending(ctx, c.t, 5, 1<<20); err != nil || len(items) != 0 || o.Meta().HW != 4 {
		t.Fatalf("retry: %d pending, %v", len(items), err)
	}
}

func TestPendingDistinctRefsAcrossPageBoundary(t *testing.T) {
	o, c := openTest(t)
	pieces := history(530).Pieces
	var envs []NewEnvelope
	for i, p := range pieces {
		envs = append(envs, attemptEnv(t, "distinct", uint32(i+1), p))
	}
	mustWrite(t, o, envs...)
	// The first ref group is contiguous. The next contains a hole and a
	// tombstone whose original envelope still has a reference.
	if err := o.Apply(ctx, 1, 0, []Outcome{{Seq: 515, Kind: OutAck}, {Seq: 520, Kind: OutDeadLocal, Reason: wire.TombRejectedLocal}}); err != nil {
		t.Fatal(err)
	}
	items, err := o.Pending(ctx, c.t, 1000, 1<<26)
	if err != nil || len(items) != 529 {
		t.Fatalf("pending %d: %v", len(items), err)
	}
	for _, it := range items {
		if it.Seq == 515 {
			t.Fatal("returned an acknowledged envelope")
		}
		if it.Seq == 520 {
			if it.Tomb == nil || len(it.Refs) != 0 {
				t.Fatal("attached a dead envelope's references to a tombstone")
			}
			continue
		}
		if len(it.Refs) != 1 || it.Refs[0] != pieces[it.Seq-1].Hash {
			t.Fatalf("incorrect ref for seq %d", it.Seq)
		}
	}
}
