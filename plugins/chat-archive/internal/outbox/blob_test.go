package outbox

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/canon"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/wire"
	sqlite "github.com/mattn/go-sqlite3"
)

// At the exact point of unlink, let a same-hash writer publish its file
// first if the collector has released ownership. Otherwise the writer
// waits for the unlink and must recreate the file afterwards.
func TestBlobReplacementDuringCollection(t *testing.T) {
	for _, orphan := range []bool{false, true} {
		t.Run(map[bool]string{false: "collected", true: "orphan"}[orphan], func(t *testing.T) {
			o, c := openTest(t)
			blob, _ := gcPieces(t)
			path := o.blobPath(blob.Hash)
			env := attemptEnv(t, "replacement", 1, blob)
			if orphan {
				if _, err := o.writeBlob(blob.Hash, blob.Bytes); err != nil {
					t.Fatal(err)
				}
				then := c.t.Add(-2 * time.Hour)
				if err := os.Chtimes(path, then, then); err != nil {
					t.Fatal(err)
				}
				mustWrite(t, o, attemptEnv(t, "replacement", 1))
				if err := o.Apply(ctx, 1, 0, []Outcome{{Seq: 1, Kind: OutDead, Reason: string(wire.ReasonMaskViolation)}}); err != nil {
					t.Fatal(err)
				}
			} else {
				mustWrite(t, o, attemptEnv(t, "old", 1, blob))
				if _, err := o.db.Exec("DELETE FROM envelopes"); err != nil {
					t.Fatal(err)
				}
			}
			rewrite := func() error {
				if orphan {
					_, err := o.Requeue(ctx, 1, env)
					return err
				}
				_, err := o.Write(ctx, []NewEnvelope{env})
				return err
			}
			done := make(chan error, 1)
			removed := false
			o.removeBlob = func(p string) error {
				if p != path || removed {
					t.Fatalf("unexpected blob unlink")
				}
				removed = true
				if o.writeMu.TryLock() {
					o.writeMu.Unlock()
					done <- rewrite()
				} else {
					go func() { done <- rewrite() }()
				}
				return os.Remove(p)
			}
			if orphan {
				o.gcOrphanBlobs(c.t)
			} else if _, err := o.gcPieces(ctx, c.t.Add(time.Second).UnixNano()); err != nil {
				t.Fatal(err)
			}
			if !removed {
				t.Fatal("did not reach unlink")
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			_, _, got, err := o.Piece(ctx, blob.Hash)
			if err != nil || !bytes.Equal(got, blob.Bytes) || o.blobBytes.Load() != int64(len(blob.Bytes)) || countPieces(t, o) != 1 {
				t.Fatalf("replacement: read %d bytes (%v), accounted %d", len(got), err, o.blobBytes.Load())
			}
		})
	}
}

func TestRequeueRollsBackPublishedBlob(t *testing.T) {
	for name, target := range map[string]string{"refs": "envelope_refs", "sequence": "metadata WHEN NEW.key='next_seq'"} {
		t.Run(name, func(t *testing.T) {
			o, _ := openTest(t)
			mustWrite(t, o, attemptEnv(t, "dead", 1))
			if err := o.Apply(ctx, 1, 0, []Outcome{{Seq: 1, Kind: OutDead, Reason: string(wire.ReasonMaskViolation)}}); err != nil {
				t.Fatal(err)
			}
			if _, err := o.db.Exec("CREATE TRIGGER refuse BEFORE INSERT ON " + target + " BEGIN SELECT RAISE(ABORT,'failed after publication'); END"); err != nil {
				t.Fatal(err)
			}
			blob, _ := gcPieces(t)
			if _, err := o.Requeue(ctx, 1, attemptEnv(t, "dead", 1, blob)); err == nil || !strings.Contains(err.Error(), "failed after publication") {
				t.Fatalf("requeue error=%v", err)
			}
			if _, err := os.Stat(o.blobPath(blob.Hash)); !os.IsNotExist(err) {
				t.Errorf("file after rollback: %v", err)
			}
			dead, err := o.DeadLetters(ctx, string(wire.ReasonMaskViolation), 0, o.Meta().NextSeq, 2)
			if err != nil || len(dead) != 1 || dead[0].Seq != 1 || o.Meta().NextSeq != 2 || countPieces(t, o) != 0 || o.blobBytes.Load() != 0 {
				t.Fatalf("partial requeue persisted: %d dead rows, %v", len(dead), err)
			}
		})
	}
}

func TestDirectorySyncFailureAbortsBlobPublication(t *testing.T) {
	o, _ := openTest(t)
	blob, _ := gcPieces(t)
	injected := errors.New("directory sync failed")
	o.syncBlobDir = func(string) error {
		if _, err := os.Stat(o.blobPath(blob.Hash)); err != nil {
			t.Fatalf("not yet renamed: %v", err)
		}
		return injected
	}
	if _, err := o.Write(ctx, []NewEnvelope{attemptEnv(t, "sync", 1, blob)}); !errors.Is(err, injected) {
		t.Errorf("write err=%v", err)
	}
	if _, err := os.Stat(o.blobPath(blob.Hash)); !os.IsNotExist(err) || countPieces(t, o) != 0 || o.Meta().NextSeq != 1 || o.blobBytes.Load() != 0 {
		t.Fatalf("sync failure left a file or durable reference: %v", err)
	}
}

func TestPieceCollectionStopsAtIterationError(t *testing.T) {
	o, c := openTest(t)
	b1, _ := gcPieces(t)
	b2, _ := gcPieces(t)
	mustWrite(t, o, attemptEnv(t, "victims", 1, b1, b2))
	if _, err := o.db.Exec("DELETE FROM envelopes"); err != nil {
		t.Fatal(err)
	}
	initial := o.blobBytes.Load()
	conn, err := o.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	step := 0
	err = conn.Raw(func(driver any) error {
		return driver.(*sqlite.SQLiteConn).RegisterFunc("read_length", func(v int64) (int64, error) {
			step++
			if step == 2 {
				return 0, errors.New("second victim failed")
			}
			return v, nil
		}, false)
	})
	conn.Close()
	if err != nil {
		t.Fatal(err)
	}
	// A one-shot step error leaves the context live. Record any DELETE
	// attempted on the successfully read prefix.
	if _, err = o.db.Exec(`CREATE TEMP VIEW pieces AS SELECT hash,inline,read_length(stored_len) AS stored_len,last_ref_at FROM main.pieces;
CREATE TEMP TABLE deletions(n INTEGER);
CREATE TEMP TRIGGER attempted INSTEAD OF DELETE ON pieces BEGIN INSERT INTO deletions VALUES(1); END;`); err != nil {
		t.Fatal(err)
	}
	if _, err = o.gcPieces(ctx, c.t.Add(time.Second).UnixNano()); err == nil || !strings.Contains(err.Error(), "second victim failed") {
		t.Errorf("gc error=%v", err)
	}
	var deletes int
	if err = o.db.QueryRow("SELECT count(*) FROM deletions").Scan(&deletes); err != nil || deletes != 0 || step != 2 || o.blobBytes.Load() != initial {
		t.Fatalf("step=%d deletes=%d bytes=%d: %v", step, deletes, o.blobBytes.Load(), err)
	}
	readable(t, o, b1, b2)
}

// SQL NULL means that the bytes live in a blob file. Both representations
// of a zero-length piece must remain readable without a file.
func TestEmptyPieceIsInline(t *testing.T) {
	for _, data := range [][]byte{nil, {}} {
		t.Run(map[bool]string{true: "nil", false: "empty"}[data == nil], func(t *testing.T) {
			o, _ := openTest(t)
			p := canon.NewPiece(wire.PieceText, "", data)
			other := canon.NewPiece(wire.PieceText, "", []byte("other"))
			mustWrite(t, o, attemptEnv(t, "empty", 1, p, other))
			var storage string
			if err := o.db.QueryRow("SELECT typeof(inline) FROM pieces WHERE hash=?", p.Hash[:]).Scan(&storage); err != nil || storage != "blob" {
				t.Errorf("empty piece storage=%s err=%v", storage, err)
			}
			sp, err := o.StoredPiece(ctx, p.Hash)
			if err != nil || sp.Data == nil || len(sp.Data) != 0 || sp.RawLen != 0 {
				t.Errorf("empty single read: %v, err=%v", sp, err)
			}
			seen := false
			for h, piece := range o.StoredPieces(ctx, []wire.Hash{p.Hash, other.Hash}) {
				if h == p.Hash {
					seen = piece.Data != nil && len(piece.Data) == 0 && piece.RawLen == 0
				}
			}
			if !seen {
				t.Error("batch skipped empty piece")
			}
		})
	}
}
