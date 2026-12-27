//go:build sqlite_trace

package outbox

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/wire"
	sqlite "github.com/mattn/go-sqlite3"
)

// SQLite's trace callback sees actual executions, including cached statements.
// Exclude transaction control and never expand bound parameters.
func traceStatements(t *testing.T, db *sql.DB) func(string, int) {
	t.Helper()
	db.SetMaxOpenConns(1)
	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var count atomic.Int64
	err = conn.Raw(func(driver any) error {
		return driver.(*sqlite.SQLiteConn).SetTrace(&sqlite.TraceConfig{EventMask: sqlite.TraceStmt, Callback: func(info sqlite.TraceInfo) int {
			switch strings.ToUpper(strings.Fields(info.StmtOrTrigger)[0]) {
			case "SELECT", "INSERT", "UPDATE", "WITH":
				count.Add(1)
			}
			return 0
		}})
	})
	if err != nil {
		t.Fatal(err)
	}
	return func(label string, limit int) {
		t.Helper()
		n := count.Swap(0)
		t.Logf("%s: %d SQL statements", label, n)
		if (n < 1 && limit != 0) || n > int64(limit) {
			t.Errorf("%s: %d statements, limit %d", label, n, limit)
		}
	}
}

func TestStatementBudget(t *testing.T) {
	o, _ := openTest(t)
	writer, reader := traceStatements(t, o.db), traceStatements(t, o.read)
	e := history(340)
	mustWrite(t, o, e)
	// Allow one cached insert per new piece and per reference, plus the
	// envelope, metadata and two bounded probes. No per-hash SELECT or UPDATE.
	writer("340 new pieces", 2*len(e.Refs)+4)
	e.Key = "repeat"
	mustWrite(t, o, e)
	writer("340 fresh pieces", len(e.Refs)+4)
	for _, h := range e.Refs {
		if _, err := o.StoredPiece(ctx, h); err != nil {
			t.Fatal(err)
		}
	}
	reader("340 individual piece reads", 340)
	nread := 0
	for range o.StoredPieces(ctx, e.Refs) {
		nread++
	}
	if nread != 340 {
		t.Fatalf("read %d pieces", nread)
	}
	reader("340 batched piece reads", 43)
	const n = wire.TargetCommitEnvelopes
	batch := make([]NewEnvelope, n-2)
	for i := range batch {
		batch[i] = attemptEnv(t, strconv.Itoa(i), 1)
	}
	mustWrite(t, o, batch...)
	writer("fill batch", n-1)
	items, err := o.Pending(ctx, time.Now(), n, wire.TargetCommitBytes)
	if err != nil || len(items) != n {
		t.Fatalf("pending=%d: %v", len(items), err)
	}
	reader("500 pending", 2)
	outcomes := make([]Outcome, n)
	for i, it := range items {
		outcomes[i] = Outcome{Seq: it.Seq, Kind: OutAck}
	}
	if err := o.Apply(ctx, 1, n, outcomes); err != nil {
		t.Fatal(err)
	}
	writer("500 acknowledgments", 3)
	if s, err := o.Stats(ctx); err != nil || s.Pending != 0 {
		t.Fatalf("stats %+v: %v", s, err)
	}
	reader("outbox stats", 1)
	for range 60 {
		if items, err := o.Pending(ctx, time.Now(), n, wire.TargetCommitBytes); err != nil || len(items) != 0 {
			t.Fatalf("idle pending=%d: %v", len(items), err)
		}
	}
	reader("60 idle checks", 0)
}

// A new piece repeated across the 256-hash boundary must not be probed twice.
func TestOneLookupForRepeatedAbsentHash(t *testing.T) {
	o, _ := openTest(t)
	e := history(1)
	for range 256 {
		e.Pieces = append(e.Pieces, e.Pieces[0])
	}
	writes := traceStatements(t, o.db)
	mustWrite(t, o, e)
	writes("one envelope, one piece probe and insert, one ref, one metadata write", 5)
}

func TestStatementBudgetForStaleHistory(t *testing.T) {
	o, c := openTest(t)
	e := history(340)
	mustWrite(t, o, e)
	c.t = c.t.Add(refRefresh + time.Minute)
	e.Key = "stale"
	writer := traceStatements(t, o.db)
	mustWrite(t, o, e)
	writer("340 stale pieces", len(e.Refs)+6)
}

func TestInterruptedSnapshotReturnsIterationError(t *testing.T) {
	o, _ := openTest(t)
	for i, reason := range []string{"one", "two", "three"} {
		mustWrite(t, o, attemptEnv(t, "dead", uint32(i+1)))
		if err := o.Apply(ctx, 1, 0, []Outcome{{Seq: uint64(i + 1), Kind: OutDead, Reason: reason}}); err != nil {
			t.Fatal(err)
		}
	}
	o.read.SetMaxOpenConns(1)
	conn, err := o.read.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	readCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var n atomic.Int64
	err = conn.Raw(func(driver any) error {
		return driver.(*sqlite.SQLiteConn).SetTrace(&sqlite.TraceConfig{EventMask: sqlite.TraceRow, Callback: func(sqlite.TraceInfo) int {
			// Pending, retained, tombstones and the first dead reason
			// have been read by the time SQLite steps into the fifth row.
			if n.Add(1) == 5 {
				cancel()
			}
			return 0
		}})
	})
	conn.Close()
	if err != nil {
		t.Fatal(err)
	}
	s, err := o.Stats(readCtx)
	if !errors.Is(err, context.Canceled) || s.Dead < 1 || s.Dead >= 3 {
		t.Fatalf("rows=%d partial dead count=%d err=%v", n.Load(), s.Dead, err)
	}
}

func TestPendingTombstoneStatementBudget(t *testing.T) {
	o, c := openTest(t)
	mustWrite(t, o, attemptEnv(t, "first", 1), attemptEnv(t, "middle", 1), attemptEnv(t, "last", 1))
	if err := o.Apply(ctx, 1, 0, []Outcome{
		{Seq: 1, Kind: OutDeadLocal, Reason: "local", TombReason: wire.TombRejectedLocal},
		{Seq: 3, Kind: OutDeadLocal, Reason: wire.TombMissingRef},
	}); err != nil {
		t.Fatal(err)
	}
	reader := traceStatements(t, o.read)
	items, err := o.Pending(ctx, c.t, 3, wire.TargetCommitBytes)
	if err != nil || len(items) != 3 || items[0].Tomb == nil || items[0].Tomb.Reason != wire.TombRejectedLocal ||
		items[1].Tomb != nil || items[1].Seq != 2 || items[2].Tomb == nil || items[2].Tomb.Reason != wire.TombMissingRef {
		t.Fatalf("mixed page: %d items, err=%v", len(items), err)
	}
	reader("two tombstones and one envelope", 2)
}

func TestStatementBudgetForRecentFullHistory(t *testing.T) {
	o, c := openTest(t)
	e := history(1024)
	for _, key := range []string{"seed", "first", "second"} {
		e.Key = key
		mustWrite(t, o, e)
	}
	writer := traceStatements(t, o.db)
	e.Key = "repeat"
	mustWrite(t, o, e)
	// Only the envelope, the references and next_seq need SQL. Every
	// piece was just confirmed present by a committed read.
	writer("recent full history", len(e.Refs)+2)
	c.t = c.t.Add(refRefresh + time.Second)
	e.Key = "expired"
	mustWrite(t, o, e)
	writer("expired full history", len(e.Refs)+2+2*4)
	if at, ok := lastRefAt(t, o, e.Refs[0]); !ok || !at.Equal(c.t) {
		t.Fatalf("expired timestamp not refreshed: %v", at)
	}
}
