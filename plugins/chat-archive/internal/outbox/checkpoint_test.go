package outbox

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/diskstall"
)

// The last group reuses existing pieces and writes enough new data to
// cross the default checkpoint threshold even on a fresh database.
func historyBurst(t *testing.T) (*Outbox, []NewEnvelope) {
	t.Helper()
	if err := diskstall.Install(); err != nil {
		t.Fatal(err)
	}
	o, _ := openTest(t)
	if ps := o.Pressure(); !o.checkpointRoom(ps) {
		t.Fatalf("history fixture requires a writable disk with more than 1.5 GiB free: %+v", ps)
	}
	h := history(1024)
	mustWrite(t, o, h)
	h.Key = "first"
	mustWrite(t, o, h)
	if o.bulkWAL.Load() {
		t.Fatal("one isolated full history changed the checkpoint window")
	}
	if _, err := o.db.Exec("PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		t.Fatal(err)
	}
	load := newBenchLoad(17, "recovery")
	group := load.group(true)
	h.Key = "second"
	group[len(group)-1] = h
	return o, group
}

func TestHistoryBurstRequiresDistinctStoredBeginPieces(t *testing.T) {
	o, _ := openTest(t)
	h := history(1024)
	mustWrite(t, o, h)
	if !o.lastHistory.IsZero() {
		t.Fatal("newly stored pieces counted as reused history")
	}
	repeated := history(1023)
	repeated.Pieces = append(repeated.Pieces, repeated.Pieces[0])
	repeated.Refs = append(repeated.Refs, repeated.Refs[0])
	for key, e := range map[string]NewEnvelope{
		"below": history(1023), "repeated": repeated,
		"attempt": attemptEnv(t, "other", 1, h.Pieces...),
	} {
		e.Key = key
		mustWrite(t, o, e)
		if !o.lastHistory.IsZero() {
			t.Errorf("%s started a full-history burst", key)
		}
	}
	h.Key = "threshold"
	mustWrite(t, o, h)
	if o.lastHistory.IsZero() || o.bulkWAL.Load() {
		t.Fatal("the first qualifying begin should prime but not extend the window")
	}
}

func writeBurst(t *testing.T, o *Outbox, group []NewEnvelope) {
	t.Helper()
	if res, err := o.Write(t.Context(), group); err != nil || len(res.Inserted) != len(group) {
		t.Fatalf("write: %d inserted, err=%v", len(res.Inserted), err)
	}
	checkWriterDefaults(t, o)
}

func TestFullHistoryCheckpointAndRecovery(t *testing.T) {
	o, group := historyBurst(t)
	dir := filepath.Dir(o.Path())
	mainSync := diskstall.Arm(diskstall.Rule{Dir: dir, Files: diskstall.MainDB, Ops: diskstall.Sync})
	defer mainSync.Disarm()
	walSync := diskstall.Arm(diskstall.Rule{Dir: dir, Files: diskstall.WAL, Ops: diskstall.Sync})
	defer walSync.Disarm()
	writeBurst(t, o, group)
	if walSync.Stats().Matched == 0 {
		t.Fatal("full-history commit returned before syncing its WAL")
	}
	if mainSync.Stats().Matched != 0 {
		t.Error("full-history group checkpointed immediately despite available space")
	}
	if err := o.Apply(t.Context(), 1, 2, []Outcome{{Seq: 1, Kind: OutAck}, {Seq: 2, Kind: OutAck}}); err != nil {
		t.Fatal(err)
	}
	if mainSync.Stats().Matched != 0 {
		t.Fatal("active uploader checkpointed the group before the crash test")
	}
	reopened := recoverBurst(t, o)
	if m := reopened.Meta(); m.UncleanRuns != 1 || m.NextSeq != uint64(len(group))+3 || m.HW != 2 {
		t.Fatalf("recovery metadata: %+v", m)
	}
	if s, err := reopened.Stats(t.Context()); err != nil || s.AckedRetained != 2 {
		t.Fatalf("recovered acknowledgments: %+v, err=%v", s, err)
	}
	got, err := reopened.Pending(t.Context(), time.Now(), len(group)+3, 64<<20)
	if err != nil || len(got) != len(group) {
		t.Fatalf("recovered %d envelopes: %v", len(got), err)
	}
	for i, e := range group {
		if got[i].Seq != uint64(i+3) || got[i].Key != e.Key || len(got[i].Refs) != len(e.Refs) {
			t.Fatalf("lost envelope or references at %d", i)
		}
	}
	readable(t, reopened, group[1].Pieces[0])
	// Opening can checkpoint recovered frames. Ordinary traffic must then
	// shrink the inherited log even when no new full histories arrive.
	mustWrite(t, reopened, attemptEnv(t, "resume", 1))
	mustWrite(t, reopened, attemptEnv(t, "resume", 2))
	if _, wal, err := reopened.diskUsage(); err != nil || wal > 1<<20 {
		t.Fatalf("retained recovered WAL after ordinary writes: bytes=%d err=%v", wal, err)
	}
	if !reopened.lastBurst.IsZero() {
		t.Fatal("reclaiming an inherited log started a new burst")
	}

	// A small write uses the original checkpoint setting even when the
	// preceding full-history write had enough headroom for a larger window.
	before := mainSync.Stats().Matched
	mustWrite(t, o, attemptEnv(t, "small", 1))
	if mainSync.Stats().Matched <= before {
		t.Fatal("ordinary traffic did not checkpoint the outstanding log")
	}
	if !o.lastBurst.IsZero() {
		t.Fatal("ordinary write left a burst active for the uploader")
	}
}

// Simulate a crash between commits with the WAL still carrying the only
// copy of the committed pages. SQLite must rebuild its shared memory.
func recoverBurst(t *testing.T, o *Outbox) *Outbox {
	t.Helper()
	restart := filepath.Join(t.TempDir(), "restart")
	copyOutbox(t, filepath.Dir(o.Path()), restart)
	if err := os.Remove(filepath.Join(restart, "outbox.sqlite-shm")); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(Options{Dir: restart, CapBytes: 1 << 40, Retention: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reopened.Close() })
	return reopened
}

func checkWriterDefaults(t *testing.T, o *Outbox) {
	t.Helper()
	settings := map[string]int{"synchronous": 2, "wal_autocheckpoint": 256}
	if o.bulkWAL.Load() {
		settings["journal_size_limit"] = 1 << 20
	}
	for pragma, want := range settings {
		s, err := o.db.PrepareContext(t.Context(), "PRAGMA "+pragma)
		if err != nil {
			t.Fatal(err)
		}
		var got int
		err = s.QueryRowContext(t.Context()).Scan(&got)
		s.Close()
		if err != nil || got != want {
			t.Fatalf("%s = %d, want %d: %v", pragma, got, want, err)
		}
	}
}

func TestCheckpointConnectionReplacement(t *testing.T) {
	o, group := historyBurst(t)
	writeBurst(t, o, group)
	o.db.SetMaxIdleConns(0)
	checkWriterDefaults(t, o)
}

func TestCheckpointGuard(t *testing.T) {
	o, _ := openTest(t)
	const gib = 1 << 30
	const mib = 1 << 20
	normal := PressureState{Cap: 20 * gib, Total: gib, FSBytes: 100 * gib, Free: 22 * gib}
	o.opts.MinFreeBytes = 10 * gib
	if !o.checkpointRoom(normal) {
		t.Fatal("sufficient headroom refused")
	}
	for _, tc := range []struct {
		name   string
		change func(*PressureState)
	}{
		{"unknown filesystem", func(p *PressureState) { p.FSBytes = 0 }},
		{"unknown total", func(p *PressureState) { p.Total = 0 }},
		{"hard pressure", func(p *PressureState) { p.Level = PressureHard }},
		{"cap", func(p *PressureState) { p.Total = 16*gib - 511*mib }},
		{"bytes guarded", func(p *PressureState) { p.Free = 20*gib + 511*mib }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ps := normal
			tc.change(&ps)
			if o.checkpointRoom(ps) {
				t.Fatal("extended checkpoint despite insufficient room")
			}
		})
	}
	o.opts.MinFreePercent = 12
	if o.checkpointRoom(normal) {
		t.Fatal("ignored percent guard")
	}
	o.opts.MinFreePercent = 0
	o.opts.MinFreeBytes = 0
	normal.Free = gib + 511*mib
	if o.checkpointRoom(normal) {
		t.Fatal("ignored hard free-space floor")
	}
	o.opts.CapBytes = gib
	if o.canCoalesce(0) {
		t.Fatal("extended checkpoint on a small store")
	}
	o.opts.CapBytes = 20 * gib
	if o.canCoalesce(16 * gib) {
		t.Fatal("did not account for newly staged blobs")
	}
	o.pageSize = 8192
	if o.canCoalesce(0) {
		t.Fatal("extended checkpoint on large pages")
	}
	o.pageSize = 4096
	if err := os.Chmod(o.Path()+".lock", 0644); err != nil {
		t.Fatal(err)
	}
	if o.canCoalesce(0) {
		t.Fatal("extended checkpoint without trusted file sizes")
	}
}

func TestPinnedLargeLogStopsCoalescing(t *testing.T) {
	// Use a separate sparse file so the size check cannot modify a live WAL.
	o := Outbox{opts: Options{CapBytes: 20 << 30}, pageSize: 4096, path: filepath.Join(t.TempDir(), "sizing.sqlite")}
	for _, suffix := range []string{"", ".lock", "-wal"} {
		if err := os.WriteFile(o.path+suffix, []byte{0}, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if !o.canCoalesce(0) {
		t.Fatal("small log with available room refused")
	}
	if err := os.Truncate(o.path+"-wal", 160<<20); err != nil {
		t.Fatal(err)
	}
	if o.canCoalesce(0) {
		t.Fatal("extended the checkpoint window while the log was pinned")
	}
}

func TestCheckpointFailedCommitReleasesWriter(t *testing.T) {
	if err := diskstall.Install(); err != nil {
		t.Fatal(err)
	}
	o, c := openTest(t)
	e := history(1024)
	mustWrite(t, o, e)
	e.Key = "first"
	mustWrite(t, o, e)
	c.t = c.t.Add(6 * time.Second)
	e.Key = "isolated"
	mustWrite(t, o, e)
	if o.bulkWAL.Load() {
		t.Fatal("stale history advanced a burst")
	}
	wal := diskstall.Arm(diskstall.Rule{Dir: filepath.Dir(o.Path()), Files: diskstall.WAL, Ops: diskstall.Sync, Fail: diskstall.IOErrFsync, Count: 1})
	defer wal.Disarm()
	e.Key = "failed"
	if _, err := o.Write(t.Context(), []NewEnvelope{e}); err == nil || wal.Stats().Affected != 1 {
		t.Fatalf("expected failed WAL sync, got %v (%+v)", err, wal.Stats())
	}
	wal.Disarm()
	checkWriterDefaults(t, o)
	if o.Meta().NextSeq != 4 {
		t.Fatal("failed commit moved sequence number")
	}
	res := mustWrite(t, o, e)
	if res.Inserted[0].Seq != 4 {
		t.Fatal("retry lost sequence number")
	}
}

func TestCheckpointReaderAndRestart(t *testing.T) {
	o, group := historyBurst(t)
	r, err := o.read.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Rollback()
	checkSnapshot := func() {
		t.Helper()
		var count int
		if err := r.QueryRow("SELECT count(*) FROM envelopes").Scan(&count); err != nil || count != 2 {
			t.Fatalf("reader snapshot: %d %v", count, err)
		}
	}
	checkSnapshot()
	writeBurst(t, o, group)
	mustWrite(t, o, attemptEnv(t, "follow", 1))
	checkSnapshot()
	if _, wal, err := o.diskUsage(); err != nil || wal <= 1<<20 {
		t.Fatalf("expected pinned WAL, bytes=%d: %v", wal, err)
	}
	if err := r.Commit(); err != nil {
		t.Fatal(err)
	}
	// The first write can checkpoint the pages, the next restarts the log.
	mustWrite(t, o, attemptEnv(t, "checkpoint", 1))
	mustWrite(t, o, attemptEnv(t, "restart", 1))
	if _, wal, err := o.diskUsage(); err != nil || wal > 1<<20 {
		t.Fatalf("WAL not reclaimed, bytes=%d: %v", wal, err)
	}
}

func TestCheckpointBeforeEvictingHistory(t *testing.T) {
	o, group := historyBurst(t)
	syncs := diskstall.Arm(diskstall.Rule{Dir: o.opts.Dir, Files: diskstall.MainDB, Ops: diskstall.Sync})
	defer syncs.Disarm()
	writeBurst(t, o, group)
	if err := o.Apply(t.Context(), 1, 2, []Outcome{{Seq: 1, Kind: OutAck}, {Seq: 2, Kind: OutAck}}); err != nil {
		t.Fatal(err)
	}
	if syncs.Stats().Matched != 0 {
		t.Fatal("test must recover a burst whose WAL has not yet been checkpointed")
	}
	t.Run("after recovery", func(t *testing.T) {
		verifyReclaimBeforeEviction(t, recoverBurst(t, o), len(group))
	})
	t.Run("during burst", func(t *testing.T) {
		// Account for the growth of the main database before setting a
		// tight cap. PASSIVE leaves the reusable WAL on disk.
		if _, err := o.db.Exec("PRAGMA wal_checkpoint(PASSIVE)"); err != nil {
			t.Fatal(err)
		}
		verifyReclaimBeforeEviction(t, o, len(group))
	})
}

func verifyReclaimBeforeEviction(t *testing.T, o *Outbox, pending int) {
	t.Helper()
	size, wal, err := o.diskUsage()
	if err != nil || wal <= 1<<20 {
		t.Fatalf("expected reusable log space: size=%d wal=%d err=%v", size, wal, err)
	}
	// The database alone is below the eviction target, the database and
	// retained WAL together are above it.
	o.opts.CapBytes = (size - wal/2) * 10 / 7
	if err := o.Evict(t.Context()); err != nil {
		t.Fatal(err)
	}
	s, err := o.Stats(t.Context())
	if err != nil || s.AckedRetained != 2 || s.Pending != uint64(pending) || o.TotalBytes() > o.opts.CapBytes*7/10 {
		t.Fatalf("eviction stats %+v: %v", s, err)
	}
}

func TestFinalSavesDoNotCheckpointHistory(t *testing.T) {
	o, group := historyBurst(t)
	writeBurst(t, o, group)
	guard := diskstall.Arm(diskstall.Rule{Dir: o.opts.Dir, Ops: diskstall.Sync, Files: diskstall.MainDB})
	defer guard.Disarm()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	o.DeferCheckpointUntilClose(ctx)
	if err := o.SaveBootCounters(ctx, BootCounters{BootID: "ab", N: 3}); err != nil {
		t.Fatal(err)
	}
	num := Numbering{RequestID: "carry", NextInputSeq: 9}
	if _, err := o.SaveCarry(ctx, nil, []Numbering{num}); err != nil {
		t.Fatal(err)
	}
	if guard.Stats().Matched != 0 {
		t.Fatal("a checkpoint consumed the final save budget")
	}
	if err := o.Close(); err != nil || guard.Stats().Matched == 0 {
		t.Fatalf("missing close checkpoint: %v", err)
	}
	guard.Disarm()
	back, err := Open(o.opts)
	if err != nil {
		t.Fatal(err)
	}
	defer back.Close()
	if counters, err := back.BootCounters(t.Context()); err != nil || len(counters) != 1 || counters[0].N != 3 {
		t.Fatalf("boot counters %+v: %v", counters, err)
	}
	if _, got, err := back.TakeCarry(t.Context(), time.Minute); err != nil || len(got) != 1 || got[0] != num {
		t.Fatalf("carry %+v: %v", got, err)
	}
}

func TestBatchedAcksShareButCannotExtendHistoryBurst(t *testing.T) {
	o, group := historyBurst(t)
	writeBurst(t, o, group)
	syncs := diskstall.Arm(diskstall.Rule{Dir: o.opts.Dir, Files: diskstall.MainDB, Ops: diskstall.Sync})
	defer syncs.Disarm()
	start := o.opts.Now()
	ack := func(after time.Duration, first uint64) {
		t.Helper()
		o.opts.Now = func() time.Time { return start.Add(after) }
		outcomes := make([]Outcome, 16)
		for i := range outcomes {
			outcomes[i] = Outcome{Seq: first + uint64(i), Kind: OutAck}
		}
		if err := o.Apply(t.Context(), 1, first+15, outcomes); err != nil {
			t.Fatal(err)
		}
		checkWriterDefaults(t, o)
	}
	ack(3*time.Second, 1)
	ack(4*time.Second, 17)
	if syncs.Stats().Matched != 0 {
		t.Fatal("interleaved acknowledgments checkpointed the active burst")
	}
	ack(6*time.Second, 33)
	if syncs.Stats().Matched == 0 {
		t.Fatal("acknowledgments extended a burst after the writer stopped")
	}
	s, err := o.Stats(t.Context())
	if err != nil || s.AckedRetained != 48 || s.Pending != 4 || s.HW != 48 {
		t.Fatalf("acknowledgments lost: %+v %v", s, err)
	}
}

func TestAcksRecheckHeadroom(t *testing.T) {
	o, group := historyBurst(t)
	writeBurst(t, o, group)
	syncs := diskstall.Arm(diskstall.Rule{Dir: o.opts.Dir, Files: diskstall.MainDB, Ops: diskstall.Sync})
	defer syncs.Disarm()
	o.opts.MinFreePercent = 50
	if err := o.Apply(t.Context(), 1, 2, []Outcome{{Seq: 1, Kind: OutAck}, {Seq: 2, Kind: OutAck}}); err != nil {
		t.Fatal(err)
	}
	if syncs.Stats().Matched == 0 {
		t.Fatal("ACKs did not restore the normal checkpoint under pressure")
	}
	checkWriterDefaults(t, o)
}
