package importer

import (
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/importer/synth"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/wire"
)

func TestTouchedRolloutSkipsCoverage(t *testing.T) {
	x := newH(t)
	x.enroll()
	x.coveredRollout()
	calls := func() int {
		n := 0
		for _, body := range x.srv.RequestBodies() {
			var req wire.CoverageRequest
			if json.Unmarshal(body, &req) == nil && len(req.SessionIDs) > 0 {
				n++
			}
		}
		return n
	}
	x.mustRun()
	if calls() != 1 {
		t.Fatal("initial coverage missing")
	}
	path := filepath.Join(x.codex(), zstRel)
	next := pinTime.Add(time.Hour)
	if err := os.Chtimes(path, next, next); err != nil {
		t.Fatal(err)
	}
	n := len(x.envelopes())
	x.mustRun()
	if len(x.envelopes()) != n || calls() != 1 {
		t.Errorf("stat-only update: %d new envelopes, %d extra coverage calls", len(x.envelopes())-n, calls()-1)
	}
	curs, err := x.state().cursors()
	if err != nil || curs[zstKey].MtimeNS != next.UnixNano() {
		t.Fatalf("stat not recorded: %+v %v", curs[zstKey], err)
	}
	cx := &synth.Codex{G: x.g, ThreadID: gThread, Session: gThread}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(cx.UserMessage("next") + "\n"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	x.mustRun()
	if len(x.envelopes()) != n+1 || calls() != 2 {
		t.Errorf("append: %d new envelopes, %d total coverage calls", len(x.envelopes())-n, calls())
	}
}

func TestBackfillSkipsCurrentFilesBeforeOrdering(t *testing.T) {
	r := runner{cursors: map[string]Cursor{}}
	for i := range 1000 {
		key := strconv.Itoa(i)
		r.files = append(r.files, fileRef{Key: key, Size: 100, MtimeNS: 10, Inode: 1, Zstd: i%2 == 0})
		r.cursors[key] = Cursor{FileKey: key, Size: 100, MtimeNS: 10, Inode: 1, EndOffset: 100}
	}
	if pending := r.backfillFiles(r.files); len(pending) != 0 {
		t.Fatalf("ordered %d current files", len(pending))
	}
	r.files[0].Inode++
	r.files[1].Size++
	r.files[2].MtimeNS++
	r.cursors["3"] = Cursor{FileKey: "3", Size: -1}
	r.files = append(r.files, fileRef{Key: "new", MtimeNS: 1, Whole: true})
	pending := r.backfillFiles(r.files)
	if len(pending) != 5 || len(r.files) != 1001 || r.files[0].Key != "0" {
		t.Fatalf("ordered %d, tracked %d", len(pending), len(r.files))
	}
	for i, want := range []string{"new", "0", "1", "3", "2"} {
		if pending[i].Key != want {
			t.Fatalf("file %d: %s, want %s", i, pending[i].Key, want)
		}
	}
}

func TestRememberAvailableExcludesStagedAndNeeded(t *testing.T) {
	hashes := []wire.Hash{{1}, {2}, {3}, {4}}
	r := runner{have: map[wire.Hash]bool{hashes[1]: true}}
	need := map[wire.Hash]bool{hashes[0]: true}
	r.rememberAvailable(hashes, hashes[1:3], need)
	if len(r.have) != 1 || !r.have[hashes[3]] {
		t.Fatal("cached a missing or staged hash")
	}
	r.rememberAvailable(hashes, hashes, need)
	if len(r.have) != 0 {
		t.Fatal("all staged response left a cache hit")
	}
	r.rememberAvailable(hashes, nil, need)
	if len(r.have) != 3 || r.have[hashes[0]] {
		t.Fatal("need set was not retained")
	}
}

func BenchmarkStagedMembership(b *testing.B) {
	hashes := make([]wire.Hash, 8192)
	for i := range hashes {
		binary.LittleEndian.PutUint64(hashes[i][:], uint64(i+1))
	}
	r := runner{have: map[wire.Hash]bool{}}
	need := map[wire.Hash]bool{}
	b.Run("slice", func(b *testing.B) {
		for b.Loop() {
			for _, h := range hashes {
				delete(r.have, h)
			}
			for _, h := range hashes {
				if !need[h] && !slices.Contains(hashes, h) {
					r.addHave(h)
				}
			}
		}
	})
	b.Run("set", func(b *testing.B) {
		for b.Loop() {
			r.rememberAvailable(hashes, hashes, need)
		}
	})
}

func TestTombAcknowledgmentWrittenOncePerReceipt(t *testing.T) {
	st, err := openState(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	r := runner{st: st, env: &Env{}, meta: Meta{NextSeq: 2, OutboxID: "test"}}
	// Count acknowledged state updates on the synthetic database, including
	// those which write the same value. Keep the original rows for replay.
	if _, err := st.db.Exec(`CREATE TEMP TABLE updates(n INTEGER);
 CREATE TEMP TRIGGER count_acks AFTER UPDATE OF state ON tombstones
 WHEN NEW.state='acked' BEGIN INSERT INTO updates VALUES(1); END`); err != nil {
		t.Fatal(err)
	}
	r.addTomb(TombRow{Seq: 1, Key: "first", Reason: wire.TombRejectedLocal})
	r.tombs[0].acked = true
	for range 100 {
		if err := r.persist(nil); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := st.count("SELECT count(*) FROM updates"); err != nil || n != 1 {
		t.Errorf("ack updates=%d want 1: %v", n, err)
	}
	if len(r.tombs) != 1 || !r.tombs[0].acked {
		t.Fatal("changed retained receipt or commit budget")
	}
	r.addTomb(TombRow{Seq: 1, Key: "replacement", Reason: wire.TombRejectedLocal})
	if err := r.persist(nil); err != nil {
		t.Fatal(err)
	}
	if got, err := st.pendingTombstones(); err != nil || len(got) != 1 || got[0].Key != "replacement" {
		t.Fatalf("replacement=%+v %v", got, err)
	}
	r.tombs[0].acked = true
	if err := r.persist(nil); err != nil {
		t.Fatal(err)
	}
	if n, err := st.count("SELECT count(*) FROM updates"); err != nil || n != 2 {
		t.Errorf("replacement ack updates=%d want 2: %v", n, err)
	}
}

func TestTombAcknowledgmentSurvivesRollback(t *testing.T) {
	st, err := openState(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	r := runner{st: st, env: &Env{}, meta: Meta{NextSeq: 2, OutboxID: "test"}}
	r.addTomb(TombRow{Seq: 1, Key: "retry", Reason: wire.TombRejectedLocal})
	r.tombs[0].acked = true
	stop := errors.New("injected rollback")
	err = st.tx(func(tx *sql.Tx) error {
		if err := persistTombs(tx, r.tombs); err != nil {
			return err
		}
		return stop
	})
	if !errors.Is(err, stop) || !r.tombs[0].isNew || r.tombs[0].ackSaved {
		t.Fatalf("rollback changed marker %v: %+v", err, r.tombs[0])
	}
	if err := r.persist(nil); err != nil {
		t.Fatal(err)
	}
	if n, err := st.count("SELECT count(*) FROM tombstones WHERE state='acked'"); err != nil || n != 1 {
		t.Fatalf("receipt after retry=%d: %v", n, err)
	}
}

func TestCursorBatchPublishesOnlyAfterCommit(t *testing.T) {
	st, err := openState(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	r := runner{st: st, env: &Env{}, cursors: map[string]Cursor{}, meta: Meta{NextSeq: 1, OutboxID: "test"}}
	var units []*unitRec
	for i := range 500 {
		f := fileRef{Key: strconv.Itoa(i), Size: 1, Inode: ^uint64(i), MtimeNS: 100, Whole: true}
		fs := &fileState{ref: f, prefix: []byte("a"), complete: true}
		units = append(units, &unitRec{fs: fs, seq: uint64(i + 1), ordinal: 1, end: 1, done: true})
	}
	// A line at the batch boundary is acknowledged before we know it is the last.
	line := units[0].fs
	line.ref.Whole, line.complete = false, false
	if _, err := st.db.Exec(`CREATE TEMP TRIGGER reject_meta BEFORE INSERT ON meta BEGIN SELECT RAISE(ABORT,'after cursor writes'); END`); err != nil {
		t.Fatal(err)
	}
	if err := r.persist(units); err == nil {
		t.Fatal("expected failed metadata write")
	}
	if disk, err := st.cursors(); err != nil || len(disk) != 0 || len(r.cursors) != 0 || r.meta.NextSeq != 1 {
		t.Fatalf("failed commit advanced cursors: %d/%d, %v", len(disk), len(r.cursors), err)
	}
	if _, err := st.db.Exec("DROP TRIGGER reject_meta"); err != nil {
		t.Fatal(err)
	}
	if err := r.persist(units); err != nil {
		t.Fatal(err)
	}
	disk, err := st.cursors()
	if err != nil || len(disk) != 500 || len(r.cursors) != 500 || r.meta.NextSeq != 501 {
		t.Fatalf("retry: %d/%d, %v", len(disk), len(r.cursors), err)
	}
	for _, u := range units {
		want := r.cursorFor(u.fs, u.fs.complete)
		if r.cursors[want.FileKey] != want || disk[want.FileKey] != want {
			t.Fatalf("cursor %s differs", want.FileKey)
		}
	}
	changes := func() int64 {
		n, err := st.count("SELECT total_changes()")
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := changes()
	if err := r.fileDone(units[499].fs); err != nil || changes() != before {
		t.Fatalf("rewrote complete whole-file cursor: %v", err)
	}
	line.complete = true
	if err := r.fileDone(line); err != nil || changes() != before+1 {
		t.Fatalf("did not save final mtime: %v", err)
	}
	if got, err := st.cursors(); err != nil || got[line.ref.Key].MtimeNS != 100 {
		t.Fatalf("line cursor: %+v %v", got[line.ref.Key], err)
	}
}

func BenchmarkCursors(b *testing.B) {
	for _, n := range []int{1, 500} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			s, err := openState(filepath.Join(b.TempDir(), "state.sqlite"))
			if err != nil {
				b.Fatal(err)
			}
			defer s.Close()
			r := runner{st: s, env: &Env{Now: time.Now}, cursors: map[string]Cursor{}, meta: Meta{NextSeq: 1, OutboxID: "test"}}
			var units []*unitRec
			for i := range n {
				fs := &fileState{ref: fileRef{Key: strconv.Itoa(i), Size: 50, MtimeNS: 1}, complete: true, prefix: make([]byte, 50)}
				units = append(units, &unitRec{fs: fs, done: true, seq: uint64(i + 1), end: 50, ordinal: 1})
			}
			for b.Loop() {
				for i := range units {
					units[i].fs.ref.MtimeNS++
				}
				if err := r.persist(units); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
