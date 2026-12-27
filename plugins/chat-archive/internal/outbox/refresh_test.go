package outbox

import (
	"bytes"
	"crypto/rand"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/canon"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/wire"
)

// openGC opens an outbox whose replay window and cap a test chooses: a window shorter than
// refRefresh makes a coarsely refreshed piece look collectable to Maintain, and a 1-byte cap makes
// Evict collect every unreferenced piece whatever its last_ref_at.
func openGC(t *testing.T, retention time.Duration, capBytes int64) (*Outbox, *clock) {
	t.Helper()
	c := &clock{t: time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)}
	o, err := Open(Options{Dir: filepath.Join(t.TempDir(), "data"), CapBytes: capBytes, Retention: retention, Now: c.now})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { o.Close() })
	return o, c
}

// gcPieces returns a blob piece (stored in a blob file) and an inline piece, both synthetic.
func gcPieces(t *testing.T) (blob, inline canon.Piece) {
	t.Helper()
	return gcPiecesWithMargin(t, 4096)
}

func gcPiecesWithMargin(t *testing.T, extra int) (blob, inline canon.Piece) {
	t.Helper()
	big := make([]byte, BlobThreshold+extra)
	if _, err := rand.Read(big); err != nil {
		t.Fatal(err)
	}
	return canon.NewPiece(wire.PieceAttachment, "image/png", big), canon.NewPiece(wire.PieceText, "", []byte("synthetic inline piece"))
}

func lastRefAt(t *testing.T, o *Outbox, h wire.Hash) (time.Time, bool) {
	t.Helper()
	var ns int64
	err := o.db.QueryRow("SELECT last_ref_at FROM pieces WHERE hash=?", h[:]).Scan(&ns)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return time.Unix(0, ns).UTC(), true
}

func countPieces(t *testing.T, o *Outbox) int {
	t.Helper()
	var n int
	if err := o.db.QueryRow("SELECT count(*) FROM pieces").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// readable asserts that every piece reads back whole, blob files included.
func readable(t *testing.T, o *Outbox, ps ...canon.Piece) {
	t.Helper()
	for _, p := range ps {
		_, _, raw, err := o.Piece(ctx, p.Hash)
		if err != nil || len(raw) != len(p.Bytes) {
			t.Fatalf("piece %x: err %v, %d of %d bytes", p.Hash[:4], err, len(raw), len(p.Bytes))
		}
	}
}

func mustWrite(t *testing.T, o *Outbox, envs ...NewEnvelope) WriteResult {
	t.Helper()
	res, err := o.Write(ctx, envs)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Inserted) != len(envs) {
		t.Fatalf("inserted %d of %d", len(res.Inserted), len(envs))
	}
	return res
}

// TestCoarseRefresh: a write refreshes a stored piece's last_ref_at only when it is older than
// refRefresh, and a new piece gets the write's time.
func TestCoarseRefresh(t *testing.T) {
	o, c := openGC(t, 168*time.Hour, 1<<40)
	_, p := gcPieces(t)
	t0 := c.t
	mustWrite(t, o, attemptEnv(t, "refresh-a", 1, p))
	if at, ok := lastRefAt(t, o, p.Hash); !ok || !at.Equal(t0) {
		t.Fatalf("new piece last_ref_at = %v (stored %v), want %v", at, ok, t0)
	}
	c.t = t0.Add(refRefresh - time.Minute)
	mustWrite(t, o, attemptEnv(t, "refresh-b", 1, p))
	if at, _ := lastRefAt(t, o, p.Hash); !at.Equal(t0) {
		t.Fatalf("a reference within refRefresh rewrote last_ref_at to %v", at)
	}
	c.t = t0.Add(refRefresh + time.Minute)
	mustWrite(t, o, attemptEnv(t, "refresh-c", 1, p))
	if at, _ := lastRefAt(t, o, p.Hash); !at.Equal(c.t) {
		t.Fatalf("a reference past refRefresh left last_ref_at at %v, want %v", at, c.t)
	}
}

// TestCoarselyRefreshedPieceSurvivesGC: a piece whose last_ref_at the coarse refresh left older than
// the GC cutoff is never collected while a new envelope references it, by Maintain or by Evict; once
// that envelope is acked and past the window, the piece and its blob file go.
func TestCoarselyRefreshedPieceSurvivesGC(t *testing.T) {
	// A 10-minute window (shorter than refRefresh) and a 1-byte cap: both GC paths see the piece as
	// collectable by age.
	o, c := openGC(t, 10*time.Minute, 1)
	bp, ip := gcPieces(t)
	t0 := c.t
	res := mustWrite(t, o, attemptEnv(t, "gc-a", 1, bp, ip))
	if err := o.Apply(ctx, 1, 0, []Outcome{{Seq: res.Inserted[0].Seq, Kind: OutAck}}); err != nil {
		t.Fatal(err)
	}
	c.t = t0.Add(30 * time.Minute)
	resB := mustWrite(t, o, attemptEnv(t, "gc-b", 1, bp, ip))
	for _, p := range []canon.Piece{bp, ip} {
		if at, _ := lastRefAt(t, o, p.Hash); !at.Equal(t0) {
			t.Fatalf("piece %x refreshed to %v; the test needs a coarsely skipped refresh", p.Hash[:4], at)
		}
	}
	if _, err := o.Maintain(ctx); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := o.db.QueryRow("SELECT count(*) FROM envelopes WHERE seq=?", res.Inserted[0].Seq).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("Maintain kept the acked envelope past the window; the test needs it gone")
	}
	if err := o.Evict(ctx); err != nil {
		t.Fatal(err)
	}
	if n := countPieces(t, o); n != 2 {
		t.Fatalf("GC collected referenced pieces: %d of 2 left", n)
	}
	readable(t, o, bp, ip)
	items, err := o.Pending(ctx, c.t, 10, 1<<30)
	if err != nil || len(items) != 1 || len(items[0].Refs) != 2 {
		t.Fatalf("pending = %+v err %v", items, err)
	}
	// Ack the referencing envelope; past the window both pieces and the blob file go.
	if err := o.Apply(ctx, 1, 0, []Outcome{{Seq: resB.Inserted[0].Seq, Kind: OutAck}}); err != nil {
		t.Fatal(err)
	}
	c.t = c.t.Add(time.Hour)
	if _, err := o.Maintain(ctx); err != nil {
		t.Fatal(err)
	}
	if n := countPieces(t, o); n != 0 {
		t.Fatalf("pieces after the last reference went = %d", n)
	}
	if _, err := os.Stat(o.blobPath(bp.Hash)); !os.IsNotExist(err) {
		t.Fatalf("blob file after GC: %v", err)
	}
	if b := o.blobBytes.Load(); b != 0 {
		t.Fatalf("blob bytes after GC = %d", b)
	}
}

// TestCollectedPieceReinserted: a piece GC removed within refRefresh of its last reference is
// stored again, blob file and accounting included, by the next envelope that carries it. The
// refresh UPDATE changes no row for it, so only the existence probe tells it from a fresh piece.
func TestCollectedPieceReinserted(t *testing.T) {
	o, c := openGC(t, 168*time.Hour, 1)
	bp, ip := gcPieces(t)
	t0 := c.t
	res := mustWrite(t, o, attemptEnv(t, "re-a", 1, bp, ip))
	if err := o.Apply(ctx, 1, 0, []Outcome{{Seq: res.Inserted[0].Seq, Kind: OutAck}}); err != nil {
		t.Fatal(err)
	}
	c.t = t0.Add(5 * time.Minute)
	if err := o.Evict(ctx); err != nil { // the cap is 1 byte: the acked envelope and its pieces go
		t.Fatal(err)
	}
	if n := countPieces(t, o); n != 0 {
		t.Fatalf("pieces after eviction = %d", n)
	}
	if _, err := os.Stat(o.blobPath(bp.Hash)); !os.IsNotExist(err) {
		t.Fatalf("blob file after eviction: %v", err)
	}
	c.t = t0.Add(10 * time.Minute) // still within refRefresh of the pieces' last reference
	mustWrite(t, o, attemptEnv(t, "re-b", 1, bp, ip))
	if n := countPieces(t, o); n != 2 {
		t.Fatalf("pieces after re-insert = %d", n)
	}
	readable(t, o, bp, ip)
	for _, p := range []canon.Piece{bp, ip} {
		if at, _ := lastRefAt(t, o, p.Hash); !at.Equal(c.t) {
			t.Fatalf("re-inserted piece last_ref_at = %v, want %v", at, c.t)
		}
	}
	var stored int64
	if err := o.db.QueryRow("SELECT stored_len FROM pieces WHERE hash=?", bp.Hash[:]).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if b := o.blobBytes.Load(); b != stored {
		t.Fatalf("blob bytes = %d, want %d", b, stored)
	}
}

// TestPieceDedupeInTransaction: a piece repeated within an envelope and across the envelopes of
// one Write is stored once, every envelope keeps its refs, and a failed Write leaves no blob file.
func TestPieceDedupeInTransaction(t *testing.T) {
	o, _ := openGC(t, 168*time.Hour, 1<<40)
	bp, ip := gcPieces(t)
	a := attemptEnv(t, "dd-a", 1, bp, ip, bp)
	b := attemptEnv(t, "dd-b", 1, ip, bp)
	mustWrite(t, o, a, b)
	if n := countPieces(t, o); n != 2 {
		t.Fatalf("pieces = %d", n)
	}
	readable(t, o, bp, ip)
	items, err := o.Pending(ctx, time.Now(), 10, 1<<30)
	if err != nil || len(items) != 2 || len(items[0].Refs) != 2 || len(items[1].Refs) != 2 {
		t.Fatalf("pending = %+v err %v", items, err)
	}
	var stored int64
	o.db.QueryRow("SELECT stored_len FROM pieces WHERE hash=?", bp.Hash[:]).Scan(&stored)
	if got := o.blobBytes.Load(); got != stored {
		t.Fatalf("blob bytes = %d, want %d (a repeated blob piece counted twice)", got, stored)
	}

	// A Write that fails after storing a new blob piece rolls it back and removes its file, also when
	// another envelope in the same Write carries the piece again.
	bp2, _ := gcPieces(t)
	bad := attemptEnv(t, "dd-c", 1, bp2)
	bad2 := attemptEnv(t, "dd-d", 1, bp2)
	bad2.Key = strings.Repeat("k", 300) // violates the key length CHECK: the Write fails
	if _, err := o.Write(ctx, []NewEnvelope{bad, bad2}); err == nil {
		t.Fatal("Write with an invalid key succeeded")
	}
	if _, err := os.Stat(o.blobPath(bp2.Hash)); !os.IsNotExist(err) {
		t.Fatalf("blob file of a rolled-back Write: %v", err)
	}
	if n := countPieces(t, o); n != 2 {
		t.Fatalf("pieces after a rolled-back Write = %d", n)
	}
}

// TestWriteCacheSize: the write connection has the larger page cache; the readers keep SQLite's
// default.
func TestWriteCacheSize(t *testing.T) {
	o, _ := openGC(t, 168*time.Hour, 1<<40)
	var w, r int
	if err := o.db.QueryRow("PRAGMA cache_size").Scan(&w); err != nil {
		t.Fatal(err)
	}
	if err := o.read.QueryRow("PRAGMA cache_size").Scan(&r); err != nil {
		t.Fatal(err)
	}
	if w != -WriteCacheKiB || r == w {
		t.Fatalf("cache_size: write %d (want %d), read %d", w, -WriteCacheKiB, r)
	}
}

// Mix new, fresh, exactly-at-cutoff and stale pieces across both SQL batch
// boundaries, and carry the same piece in multiple envelopes.
func TestBatchedPieceRefresh(t *testing.T) {
	o, c := openTest(t)
	all := history(600)
	t0 := c.t
	seed := func(key string, ps []canon.Piece) {
		e := attemptEnv(t, key, 1, ps...)
		mustWrite(t, o, e)
	}
	seed("stale", all.Pieces[:257])
	c.t = c.t.Add(time.Minute)
	seed("cutoff", all.Pieces[257:400])
	c.t = c.t.Add(time.Minute)
	seed("fresh", all.Pieces[400:550])
	c.t = t0.Add(refRefresh + time.Minute)
	all.Pieces = append(all.Pieces, all.Pieces[599], all.Pieces[0])
	all.Refs = benchRefs(all.Pieces)
	mustWrite(t, o, all, attemptEnv(t, "again", 1, all.Pieces[599]))
	if n := countPieces(t, o); n != 600 {
		t.Fatalf("stored %d pieces", n)
	}
	for _, tc := range []struct {
		i    int
		want time.Time
	}{{0, c.t}, {256, c.t}, {257, t0.Add(time.Minute)}, {400, t0.Add(2 * time.Minute)}, {599, c.t}} {
		if got, ok := lastRefAt(t, o, all.Refs[tc.i]); !ok || !got.Equal(tc.want) {
			t.Fatalf("piece %d refreshed at %v, want %v", tc.i, got, tc.want)
		}
	}
	items, err := o.Pending(ctx, c.t, 5, 1<<30)
	if err != nil || len(items) != 5 || len(items[3].Refs) != 600 || len(items[4].Refs) != 1 {
		t.Fatalf("pending items or refs lost: %d %v", len(items), err)
	}
}

func TestPieceWritesRollbackAfterBlob(t *testing.T) {
	o, _ := openTest(t)
	blob, _ := gcPieces(t)
	large := canon.NewPiece(wire.PieceText, "", []byte(strings.Repeat("compressible ", 340000)))
	good := history(70)
	mixed := append(good.Pieces[:35:35], large, blob)
	mixed = append(mixed, good.Pieces[35:]...)
	bad := canon.NewPiece(wire.PieceText, "", []byte("invalid kind"))
	bad.Kind = wire.PieceKind(99)
	if _, err := o.Write(ctx, []NewEnvelope{attemptEnv(t, "bad-batch", 1, append(mixed, bad)...)}); err == nil {
		t.Fatal("invalid last piece was accepted")
	}
	if n := countPieces(t, o); n != 0 || o.blobBytes.Load() != 0 || o.Meta().NextSeq != 1 {
		t.Fatalf("partial write: %d pieces, %d bytes", n, o.blobBytes.Load())
	}
	if _, err := os.Stat(o.blobPath(blob.Hash)); !os.IsNotExist(err) {
		t.Fatalf("blob retained after rollback: %v", err)
	}
	mustWrite(t, o, attemptEnv(t, "good-batch", 1, mixed...))
	for _, p := range mixed {
		kind, content, data, err := o.Piece(ctx, p.Hash)
		if err != nil || kind != p.Kind || content != p.ContentType || !bytes.Equal(data, p.Bytes) {
			t.Fatalf("piece %x not stored exactly: %v", p.Hash[:4], err)
		}
	}
}

func TestStaleRefreshRollsBackWithEnvelope(t *testing.T) {
	o, c := openTest(t)
	e := history(300)
	mustWrite(t, o, e)
	before := c.t
	c.t = c.t.Add(refRefresh + time.Minute)
	e.Key = "after-refresh"
	bad := canon.NewPiece(wire.PieceText, "", []byte("invalid kind"))
	bad.Kind = wire.PieceKind(99)
	e.Pieces = append(e.Pieces, bad)
	if _, err := o.Write(ctx, []NewEnvelope{e}); err == nil {
		t.Fatal("expected a failure after refreshing stored pieces")
	}
	if o.Meta().NextSeq != 2 {
		t.Fatal("failed refresh advanced the sequence")
	}
	for _, idx := range []int{0, 255, 256, 299} {
		if got, ok := lastRefAt(t, o, e.Refs[idx]); !ok || !got.Equal(before) {
			t.Fatalf("refresh leaked at %d: %v", idx, got)
		}
	}
	e.Pieces = e.Pieces[:300]
	mustWrite(t, o, e)
	if got, ok := lastRefAt(t, o, e.Refs[299]); !ok || !got.Equal(c.t) {
		t.Fatalf("retry did not refresh: %v", got)
	}
}

func TestPressureCanShortenRetentionWindows(t *testing.T) {
	o, c := openGC(t, 168*time.Hour, 1)
	mustWrite(t, o, attemptEnv(t, "older", 1), attemptEnv(t, "boundary", 1), attemptEnv(t, "pending", 1), attemptEnv(t, "recent", 1))
	reject := func(seq uint64) {
		t.Helper()
		if err := o.Apply(ctx, 1, 0, []Outcome{{Seq: seq, Kind: OutDead, Reason: string(wire.ReasonSchema)}}); err != nil {
			t.Fatal(err)
		}
	}
	reject(1)
	c.t = c.t.Add(24 * time.Hour)
	reject(2)
	c.t = c.t.Add(30 * 24 * time.Hour)
	if err := o.Apply(ctx, 1, 0, []Outcome{{Seq: 4, Kind: OutAck}}); err != nil {
		t.Fatal(err)
	}
	if _, err := o.Maintain(ctx); err != nil {
		t.Fatal(err)
	}
	before, err := o.Stats(ctx)
	if err != nil || before.Pending != 1 || before.AckedRetained != 1 || before.Dead != 2 {
		t.Fatalf("routine retention: %+v %v", before, err)
	}
	if err := o.Evict(ctx); err != nil {
		t.Fatal(err)
	}
	after, err := o.Stats(ctx)
	if err != nil || after.Pending != 1 || after.AckedRetained != 0 || after.Dead != 1 {
		t.Fatalf("pressure retention: %+v %v", after, err)
	}
	dead, err := o.DeadLetters(ctx, "", 0, o.Meta().NextSeq, 5)
	if err != nil || len(dead) != 1 || dead[0].Seq != 2 {
		t.Fatalf("30-day boundary lost: %+v, %v", dead, err)
	}
}
