//go:build sqlite_trace

package store

import (
	"database/sql"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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
		if n < 1 || n > int64(limit) {
			t.Errorf("%s: %d statements, want 1..%d", label, n, limit)
		}
	}
}

func TestStatementBudget(t *testing.T) {
	s, _ := openTest(t)
	events := usageBatch(256)
	for i := range events {
		events[i].Model = "one"
	}
	writer, reader := traceStatements(t, s.db), traceStatements(t, s.read)
	if r := write(t, s, events...); r.Inserted != 256 || r.Rejected != 0 || r.Committed != "256" {
		t.Fatalf("first batch: %+v", r)
	}
	writer("256 new events, one new model", 13)
	if r := write(t, s, events...); r.Inserted != 0 || r.Rejected != 0 || r.Committed != "256" {
		t.Fatalf("replay: %+v", r)
	}
	writer("256 replayed events", 3)
	if err := s.SaveDiagnostics(t.Context(), map[string]string{"retries": "1"}, "run", now.Add(time.Second), false); err != nil {
		t.Fatal(err)
	}
	writer("diagnostics and advancing floor", 2)
	for _, models := range []bool{false, true} {
		f := filter(now, now.Add(time.Second))
		f.Models = models
		q, err := s.Query(t.Context(), f, f.To)
		if err != nil || q.Totals.Observed != "256" {
			t.Fatalf("query: %+v %v", q, err)
		}
		reader("coverage and events", 2)
	}
	// The management models endpoint skips the unused interval accumulator.
	f := filter(now, now.Add(time.Second))
	f.SkipTotals = true
	q, err := s.Query(t.Context(), f, f.To)
	if err != nil || len(q.Models) != 1 || q.Models[0].Observed != "256" || q.Models[0].Tokens["input_tokens"] != "512000" || q.Totals.Tokens != nil {
		t.Fatalf("models-only query: %+v %v", q, err)
	}
	reader("coverage and models only", 2)
}
