package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/token-usage/internal/config"
	"github.com/NoorChasib/cpa-plugins/plugins/token-usage/internal/protocol"
	"github.com/NoorChasib/cpa-plugins/plugins/token-usage/internal/usage"
	sqlite "github.com/mattn/go-sqlite3"
)

var now = time.Date(2026, 9, 9, 12, 0, 0, 0, time.UTC)

func settings(path string) config.Config {
	return config.Config{DatabasePath: path, QueueCapacity: 64, BatchSize: 16, FlushInterval: 10 * time.Millisecond, RawRetention: time.Hour, MaintenanceInterval: time.Second, MaxDiskBytes: 1 << 30, MaxModels: 10000, QueryTimeout: time.Second}
}
func openTest(t *testing.T) (*Store, config.Config) {
	t.Helper()
	cfg := settings(filepath.Join(t.TempDir(), "private", "usage.sqlite"))
	s, _, err := Open(cfg, now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, cfg
}
func event(id, provider, model string, at time.Time) usage.Event {
	return usage.Event{ID: id, Provider: provider, Model: model, ExecutorType: "TestExecutor", Alias: "request-alias", RequestedAt: at, ReceivedAt: at, Generate: true, Tokens: protocol.UsageDetail{InputTokens: 9223372036854775807, OutputTokens: 20, TotalTokens: 41, ReasoningTokens: 2, CachedTokens: 5, CacheReadTokens: 5, CacheCreationTokens: 3}}
}
func write(t *testing.T, s *Store, events ...usage.Event) BatchResult {
	t.Helper()
	result, err := s.WriteBatch(context.Background(), events, now)
	if err != nil {
		t.Fatal(err)
	}
	return result
}
func filter(from, to time.Time) Filter { return Filter{From: from, To: to, Models: true, Limit: 100} }

func TestExactAggregationDimensionsAndLocalIdempotency(t *testing.T) {
	s, _ := openTest(t)
	a := event("1", "p", "same", now)
	b := event("2", "p", "same", now)
	b.Failed = true
	b.Status = 500
	c := event("3", "other", "same", now)
	r := write(t, s, a, b, c)
	if r.Inserted != 3 || r.Committed != "3" {
		t.Fatalf("write %+v", r)
	}
	r = write(t, s, a, b, c)
	if r.Inserted != 0 || r.Committed != "3" {
		t.Fatalf("duplicate %+v", r)
	}
	q, err := s.Query(context.Background(), filter(now, now.Add(time.Second)), now.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if len(q.Models) != 2 || q.Totals.Observed != "3" || q.Totals.Failed != "1" || q.Totals.Tokens["input_tokens"] != "27670116110564327421" || q.Totals.Tokens["total_tokens"] != "123" {
		t.Fatalf("totals %+v", q)
	}
	f := filter(now, now.Add(time.Second))
	f.Provider = "p"
	q, err = s.Query(context.Background(), f, now.Add(time.Second))
	if err != nil || q.Totals.Tokens["input_tokens"] != "18446744073709551614" {
		t.Fatalf("overflow-safe sum %+v %v", q, err)
	}
	var alias, executor string
	if err = s.db.QueryRow("SELECT alias,executor_type FROM usage_events WHERE id='1'").Scan(&alias, &executor); err != nil || alias != "request-alias" || executor != "TestExecutor" {
		t.Fatal("provenance not preserved")
	}
}
func TestQueryProjectsOnlyRequestedTotals(t *testing.T) {
	s, _ := openTest(t)
	events := []usage.Event{event("p2", "other", "m", now), event("m2", "p", "other", now)}
	for i := range 33 {
		e := event(fmt.Sprint(i), "p", "m", now)
		e.Tokens.CacheReadTokens = 7
		e.ExecutorType = fmt.Sprintf("executor-%02d", i)
		e.Failed = i%2 == 0
		e.Flags = uint64(i)
		events = append(events, e)
	}
	write(t, s, events...)
	f := filter(now, now.Add(time.Second))
	f.Provider, f.Model = "p", "m"
	all, err := s.Query(t.Context(), f, f.To)
	if err != nil || len(all.Models) != 1 || all.Totals.Observed != "33" || !all.Totals.ExecutorsTruncated || len(all.Totals.Executors) != 32 {
		t.Fatalf("full result: %+v %v", all, err)
	}
	want := map[string]string{
		"input_tokens": "304371277216207601631", "output_tokens": "660", "total_tokens": "1353",
		"reasoning_tokens": "66", "cached_tokens": "165", "cache_read_tokens": "231", "cache_creation_tokens": "99",
	}
	if all.Totals.Successful != "16" || all.Totals.Failed != "17" || all.Totals.Anomalous != "32" ||
		!reflect.DeepEqual(all.Totals.Tokens, want) || !reflect.DeepEqual(all.Models[0].Totals, all.Totals) {
		t.Fatalf("filtered model and overall totals: %+v", all)
	}
	f.SkipTotals = true
	models, err := s.Query(t.Context(), f, f.To)
	if err != nil || !reflect.DeepEqual(models.Models, all.Models) || models.Totals.Tokens != nil {
		t.Fatalf("models: %+v %v", models, err)
	}
	f.Models = false
	summary, err := s.Query(t.Context(), f, f.To)
	if err != nil || len(summary.Models) != 0 || !reflect.DeepEqual(summary.Totals, all.Totals) {
		t.Fatalf("summary: %+v %v", summary, err)
	}
}

func TestQueryRejectsInvalidCoverage(t *testing.T) {
	for _, key := range []string{"coverage_start", "retention_floor"} {
		s, _ := openTest(t)
		for _, statement := range []string{"UPDATE metadata SET value='bad' WHERE key=?", "UPDATE metadata SET key='other',value='0' WHERE key=?"} {
			if _, err := s.db.Exec(statement, key); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Query(t.Context(), filter(now, now.Add(time.Second)), now); err == nil {
				t.Fatalf("query succeeded with invalid %s", key)
			}
		}
	}
}

func TestWriterStatementCacheDSN(t *testing.T) {
	for _, read := range []bool{false, true} {
		u, err := url.Parse(dsn("/tmp/usage.sqlite", read))
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		if read {
			if q.Get("_query_only") != "true" || q.Has("_stmt_cache_size") {
				t.Fatalf("reader settings changed: %v", q)
			}
		} else if q.Get("_stmt_cache_size") != "32" || q.Has("_query_only") {
			t.Fatalf("writer cache is not bounded to 32: %v", q)
		}
	}
}

func TestBatchModelCachePreservesIdentityAndCardinality(t *testing.T) {
	s, _ := openTest(t)
	s.cfg.MaxModels = 2
	write(t, s, event("seed", "p", "same", now))
	result := write(t, s,
		event("a", "p", "same", now), event("b", "p", "same", now),
		event("c", "q", "same", now), event("d", "q", "same", now),
		event("reject-1", "r", "same", now), event("reject-2", "r", "same", now),
		event("seed", "r", "different", now), // Existing ID must skip before cardinality checks.
	)
	if result.Inserted != 4 || result.Rejected != 2 || result.Committed != "5" {
		t.Fatalf("cached model admission changed: %+v", result)
	}
	q, err := s.Query(context.Background(), filter(now, now.Add(time.Second)), now.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if len(q.Models) != 2 || q.Models[0].Provider != "p" || q.Models[0].Observed != "3" || q.Models[1].Provider != "q" || q.Models[1].Observed != "2" {
		t.Fatalf("provider/model grouping changed: %+v", q.Models)
	}
	var models int
	if err := s.db.QueryRow("SELECT count(*) FROM model_keys").Scan(&models); err != nil || models != 2 {
		t.Fatalf("model cardinality: %d %v", models, err)
	}
}

func TestBatchAdmissionAcrossChunks(t *testing.T) {
	s, _ := openTest(t)
	s.cfg.MaxModels = 513
	events := make([]usage.Event, 513)
	for i := range events {
		events[i] = event(fmt.Sprint(i), "p", fmt.Sprint(i), now)
	}
	// A replay with invalid counters or a different model must never be
	// inserted or rejected. A capacity rejection must not reserve its ID.
	replay := event("0", "other", "m", now.Add(-time.Hour))
	replay.Tokens.InputTokens = -1
	rejected := event("retry", "other", "m", now.Add(-time.Hour))
	accepted := event("retry", "p", "512", now.Add(-time.Minute))
	events = append(events, replay, rejected, rejected, accepted, rejected)
	r := write(t, s, events...)
	if r.Inserted != 514 || r.Rejected != 2 || r.Committed != "514" || r.CoverageStart != accepted.RequestedAt.UnixNano() {
		t.Fatalf("admission %+v", r)
	}
	if r = write(t, s, events...); r.Inserted != 0 || r.Rejected != 0 || r.Committed != "514" {
		t.Fatalf("replay %+v", r)
	}
	// The second lookup chunk must also find existing models at capacity.
	for i := range events[:513] {
		events[i].ID += "-next"
	}
	if r = write(t, s, events[:513]...); r.Inserted != 513 || r.Rejected != 0 {
		t.Fatalf("existing models %+v", r)
	}
}

func TestLateInsertFailureRollsBackEarlierChunks(t *testing.T) {
	s, _ := openTest(t)
	events := usageBatch(513)
	events[512].Tokens.OutputTokens = -1
	if _, err := s.WriteBatch(t.Context(), events, now); err == nil {
		t.Fatal("accepted invalid event in final chunk")
	}
	var models int
	if err := s.db.QueryRow("SELECT count(*) FROM model_keys").Scan(&models); err != nil || models != 0 {
		t.Fatalf("partial model admission: %d %v", models, err)
	}
	events[512].Tokens.OutputTokens = 1
	if r := write(t, s, events...); r.Inserted != len(events) || r.Committed != "513" {
		t.Fatalf("retry %+v", r)
	}
}

func TestBatchModelCacheDoesNotSurviveRollback(t *testing.T) {
	s, _ := openTest(t)
	a := event("a", "p", "same", now)
	bad := event("bad", "p", "same", now)
	bad.Tokens.InputTokens = -1
	if _, err := s.WriteBatch(context.Background(), []usage.Event{a, bad}, now); err == nil {
		t.Fatal("expected transaction rollback")
	}
	result := write(t, s, a)
	if result.Inserted != 1 || result.Committed != "1" {
		t.Fatalf("model cache escaped its transaction: %+v", result)
	}
	var models int
	if err := s.db.QueryRow("SELECT count(*) FROM model_keys").Scan(&models); err != nil || models != 1 {
		t.Fatalf("model key was not recreated after rollback: %d %v", models, err)
	}
}

func TestBatchRollbackAndSQLiteFull(t *testing.T) {
	s, _ := openTest(t)
	a := event("1", "p", "m", now)
	bad := event("2", "q", "n", now)
	bad.Tokens.InputTokens = -1
	if _, err := s.WriteBatch(context.Background(), []usage.Event{a, bad}, now); err == nil {
		t.Fatal("negative store value accepted")
	}
	checkRollback := func() {
		t.Helper()
		rows, models := storedCounts(t, s)
		if rows != 0 || models != 0 {
			t.Fatalf("partial transaction committed: events=%d models=%d", rows, models)
		}
	}
	checkRollback()
	var pages int
	if err := s.db.QueryRow("PRAGMA page_count").Scan(&pages); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(fmt.Sprintf("PRAGMA max_page_count=%d", pages)); err != nil {
		t.Fatal(err)
	}
	events := make([]usage.Event, 1000)
	for i := range events {
		events[i] = event(fmt.Sprint(i), "p", "m", now)
		events[i].Alias = strings.Repeat("x", 512)
	}
	_, err := s.WriteBatch(context.Background(), events, now)
	var sqliteErr sqlite.Error
	if !errors.As(err, &sqliteErr) || sqliteErr.Code != sqlite.ErrFull {
		t.Fatalf("expected real SQLite FULL, got %v", err)
	}
	checkRollback()
}
func TestHalfOpenRetentionAndBoundedCleanup(t *testing.T) {
	s, cfg := openTest(t)
	start := now.Add(-30 * time.Minute)
	write(t, s, event("lower", "p", "m", start), event("upper", "p", "m", now))
	q, err := s.Query(context.Background(), filter(start, now), now)
	if err != nil || q.Totals.Observed != "1" {
		t.Fatalf("half-open %+v %v", q, err)
	}
	later := now.Add(2 * time.Hour)
	if _, err = s.Query(context.Background(), filter(start, now), later); !errors.Is(err, ErrCoverage) {
		t.Fatalf("expired query: %v", err)
	}
	many := make([]usage.Event, 600)
	for i := range many {
		many[i] = event(fmt.Sprintf("expired-%d", i), "p", "m", now)
	}
	write(t, s, many...)
	if _, err = s.Maintain(context.Background(), later); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.db.QueryRow("SELECT count(*) FROM usage_events").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 90 {
		t.Fatalf("cleanup was not bounded to 512: %d", n)
	}
	if _, err = s.Maintain(context.Background(), later); err != nil {
		t.Fatal(err)
	}
	oldFloor, err := integer(context.Background(), s.db, "retention_floor")
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	cfg.RawRetention = 24 * time.Hour
	reopened, _, err := Open(cfg, later)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	f := filter(time.Unix(0, oldFloor-1), later)
	if _, err = reopened.Query(context.Background(), f, later); !errors.Is(err, ErrCoverage) {
		t.Fatal("retention extension invented old coverage")
	}
}
func TestCardinalityAndPagination(t *testing.T) {
	s, _ := openTest(t)
	s.cfg.MaxModels = 2
	r := write(t, s, event("1", "a", "m", now), event("2", "b", "m", now), event("3", "c", "m", now))
	if r.Inserted != 2 || r.Rejected != 1 {
		t.Fatalf("cardinality %+v", r)
	}
	f := filter(now, now.Add(time.Second))
	f.Limit = 1
	q, err := s.Query(context.Background(), f, now.Add(time.Second))
	if err != nil || len(q.Models) != 1 || q.Models[0].Provider != "a" || !q.HasMore {
		t.Fatalf("page %+v %v", q, err)
	}
	f.Offset = 1
	q, err = s.Query(context.Background(), f, now.Add(time.Second))
	if err != nil || q.Models[0].Provider != "b" || q.HasMore {
		t.Fatal("second page incorrect")
	}
	f.Offset = 100
	q, err = s.Query(context.Background(), f, now.Add(time.Second))
	if err != nil || len(q.Models) != 0 || q.HasMore {
		t.Fatal("past-end page incorrect")
	}
	if _, err = s.Maintain(context.Background(), now.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	r = write(t, s, event("4", "new", "m", now.Add(2*time.Hour)))
	if r.Rejected != 0 {
		t.Fatal("expired model cardinality was not released")
	}
}
func TestUnrecognizedHistoryIsUnchanged(t *testing.T) {
	for _, tc := range []struct {
		table   string
		version int
	}{{"unowned", 0}, {"sqliteHistory", 0}, {"unrelated", 1}} {
		t.Run(tc.table, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "usage.sqlite")
			if err := os.Chmod(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			db, err := sql.Open("sqlite3", path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(fmt.Sprintf("CREATE TABLE %[1]s(x); INSERT INTO %[1]s VALUES(42); PRAGMA user_version=%[2]d", tc.table, tc.version)); err != nil {
				t.Fatal(err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(path, 0600); err != nil {
				t.Fatal(err)
			}
			checkRejectedFiles(t, path, "")
			db, err = sql.Open("sqlite3", dsn(path, true))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			var version, value int
			if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != tc.version {
				t.Errorf("user_version = %d, want %d: %v", version, tc.version, err)
			}
			if err := db.QueryRow("SELECT x FROM " + tc.table).Scan(&value); err != nil || value != 42 {
				t.Errorf("original row = %d, want 42: %v", value, err)
			}
		})
	}
}

func TestUnrecognizedWALIsUnchanged(t *testing.T) {
	for _, version := range []int{0, 1, 2} {
		t.Run(fmt.Sprint(version), func(t *testing.T) {
			src := filepath.Join(t.TempDir(), "source.sqlite")
			db, err := sql.Open("sqlite3", src)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err := db.Exec(fmt.Sprintf("PRAGMA journal_mode=WAL; CREATE TABLE sqliteHistory(x); INSERT INTO sqliteHistory VALUES(42); PRAGMA user_version=%d", version)); err != nil {
				t.Fatal(err)
			}
			// A live connection to the original must not mask a last-close
			// checkpoint on the copy. Only its WAL contains the foreign table.
			path := copyStoreFiles(t, src, "", "-wal")
			checkRejectedFiles(t, path, "", "-wal")
			if _, err := os.Lstat(path + "-shm"); !os.IsNotExist(err) {
				t.Errorf("rejection left a new WAL index: %v", err)
			}
			path = copyStoreFiles(t, src, "", "-wal", "-shm")
			checkRejectedFiles(t, path, "", "-wal", "-shm")
		})
	}
}

func TestForeignIndexWithoutWALIsUnchanged(t *testing.T) {
	src := filepath.Join(t.TempDir(), "source.sqlite")
	db, err := sql.Open("sqlite3", src)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("PRAGMA journal_mode=WAL; CREATE TABLE sqliteHistory(x)"); err != nil {
		db.Close()
		t.Fatal(err)
	}
	shm, err := os.ReadFile(src + "-shm")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	path := copyStoreFiles(t, src, "")
	if err := os.WriteFile(path+"-shm", shm, 0600); err != nil {
		t.Fatal(err)
	}
	checkRejectedFiles(t, path, "", "-shm")
	if _, err := os.Lstat(path + "-wal"); !os.IsNotExist(err) {
		t.Fatalf("refusal left a WAL: %v", err)
	}
}

func TestInterruptedInitialSchema(t *testing.T) {
	for _, tc := range []struct {
		name, pragma string
		cold         bool
	}{{"cold", "", true}, {"rollback required", "PRAGMA cache_size=2;", false}} {
		t.Run(tc.name, func(t *testing.T) {
			src := filepath.Join(t.TempDir(), "initial.sqlite")
			db, err := sql.Open("sqlite3", src)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err := db.Exec(tc.pragma + "PRAGMA auto_vacuum=INCREMENTAL; BEGIN; CREATE TABLE draft(v); INSERT INTO draft VALUES(zeroblob(65536))"); err != nil {
				t.Fatal(err)
			}
			// The copy has no open connection and no committed user tables.
			path := copyStoreFiles(t, src, "", "-journal")
			if !tc.cold {
				checkRejectedFiles(t, path, "", "-journal")
				return
			}
			store, _, err := Open(settings(path), now)
			if err != nil {
				t.Fatalf("cannot resume empty first open: %v", err)
			}
			store.Close()
		})
	}
}

func copyStoreFiles(t *testing.T, src string, suffixes ...string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "copy")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "usage.sqlite")
	for _, ext := range suffixes {
		b, err := os.ReadFile(src + ext)
		if err != nil || len(b) == 0 {
			t.Fatalf("copy %q: bytes=%d, err=%v", ext, len(b), err)
		}
		if err := os.WriteFile(path+ext, b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func TestInvalidRetentionDoesNotSwitchJournal(t *testing.T) {
	for _, value := range []string{"missing", "invalid", "3599999999999", "31536000000000001"} {
		t.Run(value, func(t *testing.T) {
			s, cfg := openTest(t)
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			db, err := sql.Open("sqlite3", dsn(cfg.DatabasePath, false))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			var mode string
			if err := db.QueryRow("PRAGMA journal_mode=DELETE").Scan(&mode); err != nil || mode != "delete" {
				t.Fatalf("mode=%s: %v", mode, err)
			}
			if value == "missing" {
				_, err = db.Exec("DELETE FROM metadata WHERE key='retention_duration_ns'")
			} else {
				_, err = db.Exec("UPDATE metadata SET value=? WHERE key='retention_duration_ns'", value)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			checkRejectedFiles(t, cfg.DatabasePath, "")
		})
	}
}

func checkRejectedFiles(t *testing.T, path string, suffixes ...string) {
	t.Helper()
	before := make(map[string][]byte)
	for _, ext := range suffixes {
		b, err := os.ReadFile(path + ext)
		if err != nil {
			t.Fatal(err)
		}
		before[ext] = b
	}
	if s, _, err := Open(settings(path), now); !errors.Is(err, ErrUnavailable) || s != nil {
		s.Close()
		t.Errorf("opened unrecognized history: %v", err)
	}
	for ext, want := range before {
		if got, err := os.ReadFile(path + ext); err != nil || !bytes.Equal(got, want) {
			t.Errorf("rejection changed %q (%d -> %d bytes): %v", ext, len(want), len(got), err)
		}
	}
}

func TestOwnershipPermissionsCorruptionAndSchemaFailClosed(t *testing.T) {
	s, cfg := openTest(t)
	if other, _, err := Open(cfg, now); err == nil {
		other.Close()
		t.Fatal("second owner accepted")
	}
	for _, suffix := range []string{"", ".lock", "-wal", "-shm"} {
		if info, err := os.Stat(cfg.DatabasePath + suffix); err == nil && info.Mode().Perm() != 0600 {
			t.Fatalf("insecure file mode %s", suffix)
		}
	}
	s.Close()
	t.Run("newer", func(t *testing.T) {
		db, err := sql.Open("sqlite3", dsn(cfg.DatabasePath, false))
		if err != nil {
			t.Fatal(err)
		}
		db.Exec("PRAGMA user_version=99")
		db.Close()
		if other, _, err := Open(cfg, now); err == nil {
			other.Close()
			t.Fatal("newer schema accepted")
		}
	})
	for _, mode := range []string{"corrupt", "readonly", "directory", "symlink", "hardlink"} {
		t.Run(mode, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "private", "usage.sqlite")
			os.MkdirAll(filepath.Dir(path), 0700)
			c := settings(path)
			switch mode {
			case "corrupt":
				os.WriteFile(path, []byte("not a SQLite database"), 0600)
			case "readonly":
				os.WriteFile(path, nil, 0400)
			case "directory":
				os.Chmod(filepath.Dir(path), 0755)
			case "symlink":
				target := filepath.Join(t.TempDir(), "target")
				os.WriteFile(target, nil, 0600)
				os.Symlink(target, path)
			case "hardlink":
				target := filepath.Join(filepath.Dir(path), "target")
				os.WriteFile(target, nil, 0600)
				os.Link(target, path)
			}
			if opened, _, err := Open(c, now); err == nil {
				opened.Close()
				t.Fatalf("accepted %s", mode)
			}
			if mode == "corrupt" {
				raw, _ := os.ReadFile(path)
				if string(raw) != "not a SQLite database" {
					t.Fatal("corrupt database silently replaced")
				}
			}
		})
	}
}
func TestBusyBudgetCancellationAndReadOnlyQueries(t *testing.T) {
	s, cfg := openTest(t)
	external, _ := sql.Open("sqlite3", dsn(cfg.DatabasePath, false)+"&_txlock=immediate")
	defer external.Close()
	tx, err := external.Begin()
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.WriteBatch(context.Background(), []usage.Event{event("1", "p", "m", now)}, now)
	if !Retryable(err) {
		t.Fatalf("busy not retryable: %v", err)
	}
	tx.Rollback()
	if _, err = s.read.Exec("DELETE FROM usage_events"); err == nil {
		t.Fatal("query connection permits writes")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err = s.Query(ctx, filter(now, now.Add(time.Second)), now); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled query %v", err)
	}
	if err = os.Truncate(cfg.DatabasePath+".lock", cfg.MaxDiskBytes+1); err != nil {
		t.Fatal(err)
	}
	if size, err := s.DiskBytes(); err != nil || size <= cfg.MaxDiskBytes {
		t.Fatal("disk budget omitted lock/diagnostic footprint")
	}
	if _, err = s.WriteBatch(context.Background(), []usage.Event{event("2", "p", "m", now)}, now); !errors.Is(err, ErrBudget) {
		t.Fatalf("budget accepted write: %v", err)
	}
}
func TestProcessCrashAndDiagnosticsRecovery(t *testing.T) {
	path := filepath.Join(t.TempDir(), "private", "usage.sqlite")
	command := exec.Command(os.Args[0], "-test.run=^TestCrashHelper$")
	command.Env = append(os.Environ(), "TOKEN_USAGE_CRASH_HELPER="+path)
	if out, err := command.CombinedOutput(); err != nil {
		t.Fatalf("helper %v %s", err, out)
	}
	s, initial, err := Open(settings(path), now)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if initial.Committed != "1" || initial.Diagnostics["dropped_queue"] != "2" {
		t.Fatalf("recovered %+v", initial)
	}
	unclean, err := s.StartRun(context.Background(), "next", now.Add(time.Second))
	if err != nil || unclean != 1 {
		t.Fatalf("unclean %d %v", unclean, err)
	}
	if err = s.SaveDiagnostics(context.Background(), initial.Diagnostics, "next", now.Add(2*time.Second), true); err != nil {
		t.Fatal(err)
	}
	s.Close()
	again, _, err := Open(settings(path), now)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	unclean, err = again.StartRun(context.Background(), "third", now.Add(3*time.Second))
	if err != nil || unclean != 1 {
		t.Fatalf("unclean counted again %d %v", unclean, err)
	}
}
func TestClockRollbackPreservesActiveRun(t *testing.T) {
	s, cfg := openTest(t)
	if _, err := s.db.Exec(`WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<128)
		INSERT INTO collection_runs SELECT i,?+i,?+i,1 FROM n`, now.UnixNano(), now.UnixNano()); err != nil {
		t.Fatal(err)
	}
	at := now.Add(-time.Hour)
	if n, err := s.StartRun(t.Context(), "interrupted", at); err != nil || n != 0 {
		t.Fatalf("first start: unclean=%d, err=%v", n, err)
	}
	var count, active, oldest int
	if err := s.db.QueryRow(`SELECT count(*),sum(clean=0 AND id='interrupted'),sum(id='1')
		FROM collection_runs`).Scan(&count, &active, &oldest); err != nil || count != 128 || active != 1 || oldest != 0 {
		t.Errorf("runs=%d active=%d oldest=%d, want 128/1/0: %v", count, active, oldest, err)
	}
	// No final diagnostics for the interrupted run. Reopen with the clock
	// still behind all of the original completed runs.
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, _, err := Open(cfg, at)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if n, err := reopened.StartRun(t.Context(), "next", at); err != nil || n != 1 {
		t.Errorf("after interruption: unclean=%d, err=%v", n, err)
	}
	if err := reopened.SaveDiagnostics(t.Context(), map[string]string{}, "next", at, true); err != nil {
		t.Fatal(err)
	}
	var clean int
	var stopped int64
	if err := reopened.db.QueryRow("SELECT clean,stopped_at FROM collection_runs WHERE id='next'").Scan(&clean, &stopped); err != nil || clean != 1 || stopped != at.UnixNano() {
		t.Errorf("finished run: clean=%d stopped=%d, err=%v", clean, stopped, err)
	}
	if n, err := reopened.StartRun(t.Context(), "third", at); err != nil || n != 1 {
		t.Errorf("after clean shutdown: unclean=%d, err=%v", n, err)
	}
}

func TestFinishRequiresAnActiveRun(t *testing.T) {
	s, _ := openTest(t)
	if _, err := s.StartRun(t.Context(), "current", now); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveDiagnostics(t.Context(), map[string]string{}, "current", now, true); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"missing", "current"} {
		if err := s.SaveDiagnostics(t.Context(), map[string]string{"retries": "1"}, id, now.Add(time.Second), true); !errors.Is(err, ErrUnavailable) {
			t.Errorf("finished inactive run %q: %v", id, err)
		}
		if got, err := get(t.Context(), s.db, "diagnostics"); err != nil || got != "{}" {
			t.Errorf("failed finish persisted diagnostics: %s %v", got, err)
		}
	}
}

func TestCrashHelper(t *testing.T) {
	path := os.Getenv("TOKEN_USAGE_CRASH_HELPER")
	if path == "" {
		return
	}
	s, _, err := Open(settings(path), now)
	if err != nil {
		os.Exit(2)
	}
	if _, err = s.StartRun(context.Background(), "crashed", now); err != nil {
		os.Exit(3)
	}
	if _, err = s.WriteBatch(context.Background(), []usage.Event{event("1", "p", "m", now)}, now); err != nil {
		os.Exit(4)
	}
	if err = s.SaveDiagnostics(context.Background(), map[string]string{"dropped_queue": "2"}, "crashed", now, false); err != nil {
		os.Exit(5)
	}
	os.Exit(0) // Deliberately no FinishRun or Close: committed WAL must survive.
}

func TestWriterTemporaryStoragePreservesDurability(t *testing.T) {
	s, _ := openTest(t)
	check := func(t *testing.T) {
		t.Helper()
		for _, tc := range []struct {
			db           *sql.DB
			pragma, want string
		}{
			{s.db, "temp_store", "2"},
			{s.db, "synchronous", "2"},
			{s.db, "journal_mode", "wal"},
			{s.db, "wal_autocheckpoint", "256"},
			{s.read, "query_only", "1"},
			{s.read, "temp_store", "0"},
		} {
			var got string
			if err := tc.db.QueryRow("PRAGMA " + tc.pragma).Scan(&got); err != nil || got != tc.want {
				t.Errorf("%s=%q, want %q: %v", tc.pragma, got, tc.want, err)
			}
		}
	}
	t.Run("initial", check)
	// Force a replacement, as database/sql can after a canceled transaction.
	s.db.SetMaxIdleConns(0)
	s.db.SetMaxIdleConns(1)
	t.Run("replacement", check)
}

func TestSaveDiagnosticsAdvancesFloorMonotonically(t *testing.T) {
	s, cfg := openTest(t)
	next := now.Add(time.Minute)
	for i, at := range []time.Time{next, next, now} {
		value := fmt.Sprint(i + 1)
		if err := s.SaveDiagnostics(t.Context(), map[string]string{"retries": value}, "run", at, false); err != nil {
			t.Fatal(err)
		}
		got, err := s.loadInitial(t.Context())
		if err != nil || got.Diagnostics["retries"] != value || got.RetentionFloor != next.Add(-cfg.RawRetention).UnixNano() {
			t.Fatalf("save %d: %+v %v", i, got, err)
		}
	}
	if _, err := s.db.Exec("UPDATE metadata SET value='bad' WHERE key='retention_floor'"); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveDiagnostics(t.Context(), map[string]string{"retries": "4"}, "run", next, false); err == nil {
		t.Fatal("accepted malformed floor")
	}
	if got, err := get(t.Context(), s.db, "diagnostics"); err != nil || got != `{"retries":"3"}` {
		t.Fatalf("failed save persisted partial diagnostics: %s %v", got, err)
	}
}

func TestKnownModelsAndReplaysAfterLimitReduction(t *testing.T) {
	s, _ := openTest(t)
	write(t, s, event("a", "p", "1", now), event("b", "p", "2", now))
	s.cfg.MaxModels = 1
	known := event("c", "p", "2", now)
	if got := write(t, s, known); got.Inserted != 1 || got.Rejected != 0 {
		t.Fatalf("existing key rejected above limit: %+v", got)
	}
	if got := write(t, s, known, event("d", "p", "3", now)); got.Inserted != 0 || got.Rejected != 1 || got.Committed != "3" {
		t.Fatalf("limit or replay bypassed: %+v", got)
	}
	if _, err := s.db.Exec("UPDATE metadata SET value='bad' WHERE key='committed_total'"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.WriteBatch(t.Context(), []usage.Event{known}, now); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("invalid committed_total on replay: %v", err)
	}
}
