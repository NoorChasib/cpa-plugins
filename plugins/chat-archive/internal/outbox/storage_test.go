package outbox

import (
	"bytes"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRefuseForeignDatabaseUnchanged(t *testing.T) {
	for _, tc := range []struct {
		name, setup string
		version     int
	}{
		{"unversioned", "", 0},
		{"unrelated schema", "CREATE TABLE runs(clean INTEGER); PRAGMA user_version=1;", 1},
		{"missing identity", schema, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "data")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "outbox.sqlite")
			if err := os.WriteFile(path, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			db, err := sql.Open("sqlite3", dsn(path, false))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			// Only sqlite_ is reserved. The H in sqliteHistory is literal.
			if _, err := db.Exec(tc.setup + "CREATE TABLE sqliteHistory(value TEXT); INSERT INTO sqliteHistory VALUES('untouched')"); err != nil {
				t.Fatal(err)
			}
			checkOutboxRefusal(t, dir, "")
			var version int
			if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != tc.version {
				t.Fatalf("user_version=%d, err=%v", version, err)
			}
			var value string
			if err := db.QueryRow("SELECT value FROM sqliteHistory").Scan(&value); err != nil || value != "untouched" {
				t.Fatalf("foreign row changed: %q, err=%v", value, err)
			}
		})
	}
}

func TestRefuseForeignWALUnchanged(t *testing.T) {
	for _, setup := range []string{"", "PRAGMA user_version=1;", "PRAGMA user_version=2;", schema} {
		src := t.TempDir()
		path := filepath.Join(src, "outbox.sqlite")
		db, err := sql.Open("sqlite3", path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec("PRAGMA journal_mode=WAL;" + setup + "CREATE TABLE sqliteHistory(x); INSERT INTO sqliteHistory VALUES(42)"); err != nil {
			db.Close()
			t.Fatal(err)
		}
		// Copy while the only committed schema is still in the WAL.
		// A second connection to the original would mask close-time writes.
		dir := filepath.Join(t.TempDir(), "copy")
		copyOutbox(t, src, dir)
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		checkOutboxRefusal(t, dir, "", "-wal", "-shm")
		shm := filepath.Join(dir, "outbox.sqlite-shm")
		if err := os.Remove(shm); err != nil {
			t.Fatal(err)
		}
		checkOutboxRefusal(t, dir, "", "-wal")
		if _, err := os.Lstat(shm); !os.IsNotExist(err) {
			t.Errorf("rejection left a new WAL index: %v", err)
		}
	}
}

func TestRefuseForeignIndexWithoutWAL(t *testing.T) {
	src := t.TempDir()
	path := filepath.Join(src, "outbox.sqlite")
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("PRAGMA journal_mode=WAL; CREATE TABLE sqliteHistory(x)"); err != nil {
		db.Close()
		t.Fatal(err)
	}
	shm, err := os.ReadFile(path + "-shm")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+"-shm", shm, 0600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "copy")
	copyOutbox(t, src, dir)
	checkOutboxRefusal(t, dir, "", "-shm")
	if _, err := os.Lstat(filepath.Join(dir, "outbox.sqlite-wal")); !os.IsNotExist(err) {
		t.Fatalf("refusal left a WAL: %v", err)
	}
}

func checkOutboxRefusal(t *testing.T, dir string, suffixes ...string) {
	t.Helper()
	path := filepath.Join(dir, "outbox.sqlite")
	files := make(map[string][]byte)
	for _, ext := range suffixes {
		b, err := os.ReadFile(path + ext)
		if err != nil || len(b) == 0 {
			t.Fatalf("missing %q: %v", ext, err)
		}
		files[ext] = b
	}
	if o, err := Open(Options{Dir: dir, CapBytes: 1 << 40, Retention: time.Hour}); !errors.Is(err, ErrUnavailable) || o != nil {
		o.Close()
		t.Errorf("opened a foreign database: %v", err)
	}
	for ext, want := range files {
		if got, err := os.ReadFile(path + ext); err != nil || !bytes.Equal(got, want) {
			t.Errorf("rejection changed %q (%d -> %d bytes): %v", ext, len(want), len(got), err)
		}
	}
}

func TestInterruptedInitialSchema(t *testing.T) {
	for _, tc := range []struct {
		name, pragma string
		cold         bool
	}{{"cold", "", true}, {"rollback required", "PRAGMA cache_size=2;", false}} {
		t.Run(tc.name, func(t *testing.T) {
			src := t.TempDir()
			db, err := sql.Open("sqlite3", filepath.Join(src, "outbox.sqlite"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err := db.Exec(tc.pragma + "PRAGMA auto_vacuum=INCREMENTAL; BEGIN; CREATE TABLE draft(v); INSERT INTO draft VALUES(zeroblob(65536))"); err != nil {
				t.Fatal(err)
			}
			// The copy has no open connection and no committed user tables.
			dir := filepath.Join(t.TempDir(), "crash")
			copyOutbox(t, src, dir)
			if _, err := os.Stat(filepath.Join(dir, "outbox.sqlite-journal")); err != nil {
				t.Fatal(err)
			}
			if !tc.cold {
				checkOutboxRefusal(t, dir, "", "-journal")
				return
			}
			o, err := Open(Options{Dir: dir, CapBytes: 1 << 40, Retention: time.Hour})
			if err != nil {
				t.Fatalf("cannot resume empty first open: %v", err)
			}
			o.Close()
		})
	}
}

func TestIncrementalVacuumBudget(t *testing.T) {
	for _, tc := range []struct {
		name  string
		pages int
	}{
		{"maintenance", 128},
		{"eviction", 1024},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, _ := openGC(t, 168*time.Hour, 1)
			mustWrite(t, o, attemptEnv(t, "keep", 1))
			var pageSize int
			if err := o.db.QueryRow("PRAGMA page_size").Scan(&pageSize); err != nil {
				t.Fatal(err)
			}
			if _, err := o.db.Exec("CREATE TABLE scratch AS SELECT zeroblob(?) AS payload", (tc.pages+64)*pageSize); err != nil {
				t.Fatal(err)
			}
			if _, err := o.db.Exec("DROP TABLE scratch"); err != nil {
				t.Fatal(err)
			}
			free := func() int {
				t.Helper()
				var n int
				if err := o.db.QueryRow("PRAGMA freelist_count").Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			before := free()
			if before <= tc.pages {
				t.Fatalf("need more than %d free pages, have %d", tc.pages, before)
			}
			if tc.name == "maintenance" {
				if _, err := o.Maintain(t.Context()); err != nil {
					t.Fatal(err)
				}
			} else if err := o.Evict(t.Context()); err != nil {
				t.Fatal(err)
			}
			if released := before - free(); released != tc.pages {
				t.Fatalf("reclaimed %d pages, want %d", released, tc.pages)
			}
			items, err := o.Pending(t.Context(), time.Now(), 2, 1<<20)
			if err != nil || len(items) != 1 || items[0].Seq != 1 {
				t.Fatalf("pending item lost: count=%d, err=%v", len(items), err)
			}
		})
	}
}
