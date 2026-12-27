package outbox

// Outbox write-throughput gates G1 to G3 (0.1.7 design, section 10). Opt-in: CA_WRITE_BENCH=1. They
// write a session-shaped synthetic load (no real content) to an outbox on the file system of
// CA_WRITE_BENCH_DIR (default: the system temporary directory), which must be a disk-backed file
// system, because G1 reads the bytes this process sent to storage from /proc/self/io.
//
//	CA_WRITE_BENCH=1 go test -run TestWriteThroughputGates -v -count=1 -timeout 30m ./internal/outbox/
//
// -run TestWriteThroughputGates/G1G2 or /G3 runs one part (each prefills its own outbox).
//
// Optional: CA_WRITE_BENCH_SECONDS (per cell, default 8), CA_WRITE_BENCH_PREFILL (keyframe
// exchanges written before the cells, default 600).
//
// The load: 24 sessions whose histories start at 190 to 270 pieces of 1 KiB and grow by 4 pieces
// per exchange, so after the default prefill a keyframe begin carries about 340 refs. One exchange is 5 envelopes: attempt, begin, response (2 new pieces), completion and
// usage. A keyframe begin references the whole history; a delta begin the 4 pieces added since the
// previous begin. Every cell starts from a copy of the same prefilled outbox and writes groups of
// 50 envelopes (the capture writer's group size for envelopes with bodies) back to back, for the
// cell's duration and at least benchMinGroups groups.
//
// Gates, as regression guards at the levels accepted for 0.1.7 (its measured results were 353.0 KiB,
// 2.41x and 36.7%). The 0.1.7 design targets, 300 KiB, 3x and 30%, were not met and carry over to
// 0.1.8.
//   - G1: keyframe exchanges write at most 400 KiB to storage per envelope.
//   - G2: keyframe throughput is at least 2 times 0.1.6's writer (every reference rewrites
//     last_ref_at, no dedupe, 2 MiB cache), measured back to back in this run.
//   - G3: with every fsync delayed 100 ms, an ack and counter-save storm costs at most 40% of the
//     writer's throughput. The storm is an uploader with no network delay that acks everything
//     pending as soon as it is committed (one Apply per batch of up to 500), and a counter save
//     every 5 s, 0.1.7's cadence. The same storm with 0.1.6's 100 ms counter saves is reported, not
//     gated.

import (
	"bufio"
	"cmp"
	"context"
	"fmt"
	"io"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/diskstall"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/canon"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/wire"
)

// The guards' limits (see the gates above).
const (
	benchG1MaxKiB   = 400
	benchG2MinRatio = 2
	benchG3MaxCost  = 0.40
)

const (
	benchSessions   = 24
	benchPieceBytes = 1024
	benchGroup      = 50
	benchMinGroups  = 12
)

// benchSession is one synthetic conversation: its stored history and the pieces added since its
// previous begin (what a delta begin carries).
type benchSession struct {
	id      int
	turn    int
	history []canon.Piece
	recent  []canon.Piece
}

// benchLoad generates exchanges round-robin over the sessions, deterministically from its seed.
type benchLoad struct {
	rng      *rand.Rand
	sessions []*benchSession
	next     int
	tag      string // keeps keys unique per cell and prefill

	begins, beginRefs int // begins generated and the refs they carry
}

func newBenchLoad(seed int64, tag string) *benchLoad {
	l := &benchLoad{rng: rand.New(rand.NewSource(seed)), tag: tag}
	for i := range benchSessions {
		s := &benchSession{id: i}
		for range 190 + l.rng.Intn(81) {
			s.history = append(s.history, l.piece(s))
		}
		l.sessions = append(l.sessions, s)
	}
	return l
}

const benchAlphabet = "abcdefghijklmnopqrstuvwxyz      ,.ABCDEFGHIJ0123456789"

// piece returns a new synthetic text piece of benchPieceBytes (random words, so it compresses
// about as prose does).
func (l *benchLoad) piece(s *benchSession) canon.Piece {
	b := make([]byte, benchPieceBytes)
	for i := range b {
		b[i] = benchAlphabet[l.rng.Intn(len(benchAlphabet))]
	}
	copy(b, fmt.Sprintf("s%d-t%d-%d ", s.id, s.turn, l.rng.Int63()))
	return canon.NewPiece(wire.PieceText, "", b)
}

func benchBody(fields map[string]any) []byte {
	b, err := canon.Marshal(fields)
	if err != nil {
		panic(err)
	}
	return b
}

func benchRefs(ps []canon.Piece) []wire.Hash {
	out := make([]wire.Hash, len(ps))
	for i, p := range ps {
		out[i] = p.Hash
	}
	return out
}

// exchange returns the next session's 5 envelopes. A keyframe begin carries the whole history plus
// the new request pieces; a delta begin only the pieces added since the previous begin.
func (l *benchLoad) exchange(keyframe bool) []NewEnvelope {
	s := l.sessions[l.next]
	l.next = (l.next + 1) % len(l.sessions)
	s.turn++
	rid := fmt.Sprintf("bench-%s-s%d-t%d", l.tag, s.id, s.turn)
	now := time.Now()
	meta := func(kind wire.Kind, pad int) NewEnvelope {
		return NewEnvelope{Kind: kind, Key: string(kind) + ":" + rid, CreatedAt: now,
			Body: benchBody(map[string]any{"request_id": rid, "kind": string(kind), "pad": strings.Repeat("m", pad)})}
	}
	user := []canon.Piece{l.piece(s), l.piece(s)}
	s.recent = append(s.recent, user...)
	var begin []canon.Piece
	if keyframe {
		begin = append(slices.Clone(s.history), user...)
	} else {
		begin = slices.Clone(s.recent)
	}
	s.history = append(s.history, user...)
	s.recent = nil
	l.begins++
	l.beginRefs += len(begin)
	frames := make([]string, len(begin))
	for i, p := range begin {
		frames[i] = fmt.Sprintf("%x", p.Hash[:])
	}
	b := meta(wire.KindExchangeBegin, 0)
	b.Body = benchBody(map[string]any{"request_id": rid, "frames": frames, "keyframe": keyframe})
	b.Refs, b.Pieces = benchRefs(begin), begin
	resp := []canon.Piece{l.piece(s), l.piece(s)}
	s.history = append(s.history, resp...)
	s.recent = append(s.recent, resp...)
	r := meta(wire.KindExchangeResponse, 200)
	r.Refs, r.Pieces = benchRefs(resp), resp
	return []NewEnvelope{meta(wire.KindExchangeAttempt, 400), b, r, meta(wire.KindExchangeDone, 300), meta(wire.KindUsage, 300)}
}

// cellLoad returns the load as it stands after the prefill's exchanges, so a cell's keyframes
// reference the history the prefill stored. Keys carry tag.
func cellLoad(seed int64, prefill int, tag string) *benchLoad {
	l := newBenchLoad(seed, "prefill")
	for range prefill {
		l.exchange(true)
	}
	l.tag, l.begins, l.beginRefs = tag, 0, 0
	return l
}

// group returns benchGroup envelopes (10 exchanges).
func (l *benchLoad) group(keyframe bool) []NewEnvelope {
	var out []NewEnvelope
	for len(out) < benchGroup {
		out = append(out, l.exchange(keyframe)...)
	}
	return out
}

// procIO is this process's storage accounting.
type procIO struct{ writeBytes, wchar int64 }

func readProcIO(t *testing.T) procIO {
	t.Helper()
	f, err := os.Open("/proc/self/io")
	if err != nil {
		t.Fatalf("/proc/self/io: %v", err)
	}
	defer f.Close()
	pi, err := parseProcIO(f)
	if err != nil {
		t.Fatalf("/proc/self/io: %v", err)
	}
	return pi
}

func parseProcIO(r io.Reader) (procIO, error) {
	pi := procIO{writeBytes: -1, wchar: -1}
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		k, v, _ := strings.Cut(sc.Text(), ":")
		if k != "write_bytes" && k != "wchar" {
			continue
		}
		n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		if err != nil || n < 0 {
			return procIO{}, fmt.Errorf("invalid %s counter", k)
		}
		if k == "write_bytes" {
			pi.writeBytes = n
		} else {
			pi.wchar = n
		}
	}
	if err := sc.Err(); err != nil {
		return procIO{}, err
	}
	if pi.writeBytes < 0 || pi.wchar < 0 {
		return procIO{}, fmt.Errorf("incomplete write counters")
	}
	return pi, nil
}

// copyOutbox copies a closed outbox directory, keeping the modes Open checks, and syncs the copy so
// its writeback does not land in a measured cell.
func copyOutbox(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		out := filepath.Join(dst, rel)
		if info.IsDir() {
			if err := os.MkdirAll(out, 0o700); err != nil {
				return err
			}
			return os.Chmod(out, 0o700)
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		f, err := os.OpenFile(out, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		if _, err = io.Copy(f, in); err == nil {
			err = f.Sync()
		}
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

type cellResult struct {
	name          string
	envelopes     int
	elapsed       time.Duration
	p50, p99      time.Duration
	writeBytesEnv float64 // bytes sent to storage per envelope
	wcharEnv      float64 // bytes written by syscalls per envelope
	commits       int
	acks, saves   int
	walSyncs      int // fsyncs of the WAL, by every user of the connection
	dbSyncs       int // fsyncs of the main database file (checkpoints)
	refsPerBegin  float64
}

func (r cellResult) perSec() float64 { return float64(r.envelopes) / r.elapsed.Seconds() }

func (r cellResult) String() string {
	return fmt.Sprintf("%-34s %7.1f env/s %6.1f exch/s  commit p50 %7.1f ms p99 %7.1f ms  storage %7.1f KiB/env  wchar %7.1f KiB/env  refs/begin %5.0f  (%d env in %d commits in %.1f s; %d acks, %d saves; fsyncs %d wal, %d db)",
		r.name, r.perSec(), r.perSec()/5, float64(r.p50.Microseconds())/1000, float64(r.p99.Microseconds())/1000,
		r.writeBytesEnv/1024, r.wcharEnv/1024, r.refsPerBegin, r.envelopes, r.commits, r.elapsed.Seconds(), r.acks, r.saves, r.walSyncs, r.dbSyncs)
}

type cellOpts struct {
	name     string
	keyframe bool
	legacy   bool          // 0.1.6's writer: refresh on every reference, no dedupe, 2 MiB cache
	fsync    time.Duration // every fsync of the outbox's SQLite files waits this long
	ackStorm bool          // an uploader with no network delay acks everything committed
	saveGap  time.Duration // a counter save every saveGap (0: none)
	minGroup int           // groups written at least (0: benchMinGroups)
}

func runCell(t *testing.T, base, root string, seed int64, prefill int, dur time.Duration, co cellOpts) cellResult {
	t.Helper()
	dir := filepath.Join(root, strings.NewReplacer(" ", "-", ",", "", "(", "", ")", "", "/", "-").Replace(co.name))
	copyOutbox(t, base, dir)
	o, err := Open(Options{Dir: dir, CapBytes: 1 << 40, Retention: 168 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		o.Close()
		os.RemoveAll(dir)
	}()
	saved := refRefresh
	defer func() { refRefresh = saved }()
	if co.legacy {
		refRefresh = 0
		if _, err := o.db.Exec("PRAGMA cache_size=-2000"); err != nil {
			t.Fatal(err)
		}
	}
	var delay *diskstall.Handle
	if co.fsync > 0 {
		delay = diskstall.Arm(diskstall.Rule{Dir: dir, Ops: diskstall.Sync, Delay: co.fsync})
		defer delay.Disarm()
	}
	walSync := diskstall.Arm(diskstall.Rule{Dir: dir, Ops: diskstall.Sync, Files: diskstall.WAL}) // counts only
	defer walSync.Disarm()
	dbSync := diskstall.Arm(diskstall.Rule{Dir: dir, Ops: diskstall.Sync, Files: diskstall.MainDB})
	defer dbSync.Disarm()
	load := cellLoad(seed, prefill, co.name)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	stopWorkers := sync.OnceFunc(func() { close(stop); wg.Wait() })
	defer stopWorkers() // also join on Fatal, before closing the outbox
	var ackErr, saveErr error
	var acks, saves int
	if co.ackStorm {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				items, err := o.Pending(context.Background(), time.Now(), wire.TargetCommitEnvelopes, wire.TargetCommitBytes)
				if err != nil {
					ackErr = fmt.Errorf("pending: %w", err)
					return
				}
				if len(items) == 0 {
					time.Sleep(25 * time.Millisecond)
					continue
				}
				outs := make([]Outcome, len(items))
				for i, it := range items {
					outs[i] = Outcome{Seq: it.Seq, Kind: OutAck}
				}
				if err := o.Apply(context.Background(), 1, 0, outs); err != nil {
					ackErr = fmt.Errorf("apply: %w", err)
					return
				}
				acks++
			}
		}()
	}
	if co.saveGap > 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tick := time.NewTicker(co.saveGap)
			defer tick.Stop()
			for n := uint64(1); ; n++ {
				select {
				case <-stop:
					return
				case <-tick.C:
				}
				b := BootCounters{BootID: "b0", StartedAt: time.Now(), Component: "bench", Version: "0", N: n, Dropped: map[string]uint64{"bench": n}}
				if err := o.SaveBootCounters(context.Background(), b); err != nil {
					saveErr = err
					return
				}
				saves++
			}
		}()
	}
	before := readProcIO(t)
	wal0, db0 := walSync.Stats().Matched, dbSync.Stats().Matched
	start := time.Now()
	var lat []time.Duration
	envs := 0
	minGroups := cmp.Or(co.minGroup, benchMinGroups)
	for time.Since(start) < dur || len(lat) < minGroups {
		g := load.group(co.keyframe)
		t0 := time.Now()
		res, err := o.Write(context.Background(), g)
		if err != nil {
			t.Fatalf("%s: write: %v", co.name, err)
		}
		lat = append(lat, time.Since(t0))
		if len(res.Inserted) != len(g) {
			t.Fatalf("%s: inserted %d of %d envelopes", co.name, len(res.Inserted), len(g))
		}
		envs += len(res.Inserted)
	}
	elapsed := time.Since(start)
	after := readProcIO(t)
	stopWorkers()
	if ackErr != nil || saveErr != nil {
		t.Fatalf("%s: competing worker failed: ack=%v save=%v", co.name, ackErr, saveErr)
	}
	if delay != nil {
		if st := delay.Stats(); st.Affected == 0 || st.Waited <= 0 {
			t.Fatalf("%s: no delayed syncs", co.name)
		}
	}
	if co.ackStorm && acks == 0 {
		t.Fatalf("%s: no acknowledgments", co.name)
	}
	if co.saveGap > 0 && saves == 0 {
		t.Fatalf("%s: no counter saves in %s (interval %s); increase CA_WRITE_BENCH_SECONDS to measure the storm", co.name, elapsed, co.saveGap)
	}
	if after.writeBytes <= before.writeBytes || after.wchar <= before.wchar {
		t.Fatalf("%s: nonpositive storage counter delta: before=%+v after=%+v", co.name, before, after)
	}
	wal1, db1 := walSync.Stats().Matched, dbSync.Stats().Matched
	if co.legacy {
		var cs int
		if err := o.db.QueryRow("PRAGMA cache_size").Scan(&cs); err != nil || cs != -2000 {
			t.Fatalf("%s: the write connection's cache_size is %d (%v), not 0.1.6's", co.name, cs, err)
		}
	}
	slices.Sort(lat)
	r := cellResult{
		name: co.name, envelopes: envs, elapsed: elapsed,
		p50: lat[len(lat)/2], p99: lat[min(len(lat)*99/100, len(lat)-1)],
		writeBytesEnv: float64(after.writeBytes-before.writeBytes) / float64(envs),
		wcharEnv:      float64(after.wchar-before.wchar) / float64(envs),
		commits:       len(lat), acks: acks, saves: saves, walSyncs: wal1 - wal0, dbSyncs: db1 - db0,
		refsPerBegin: float64(load.beginRefs) / float64(max(load.begins, 1)),
	}
	if rate := r.perSec(); rate <= 0 || math.IsNaN(rate) || math.IsInf(rate, 0) {
		t.Fatalf("%s: invalid throughput %g", co.name, rate)
	}
	return r
}

func benchEnvInt(name string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(name)); err == nil && v > 0 {
		return v
	}
	return def
}

func TestWriteThroughputGates(t *testing.T) {
	if os.Getenv("CA_WRITE_BENCH") != "1" {
		t.Skip("set CA_WRITE_BENCH=1 to run the write-throughput gates")
	}
	if err := diskstall.Install(); err != nil {
		t.Fatal(err)
	}
	root, err := os.MkdirTemp(os.Getenv("CA_WRITE_BENCH_DIR"), "ca-write-bench-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	var fs syscall.Statfs_t
	if err := syscall.Statfs(root, &fs); err != nil {
		t.Fatal(err)
	}
	if fs.Type == 0x01021994 { // TMPFS_MAGIC: nothing reaches storage, so G1 cannot be measured
		t.Fatal("the bench directory is on tmpfs; set CA_WRITE_BENCH_DIR to a disk-backed directory")
	}
	dur := time.Duration(benchEnvInt("CA_WRITE_BENCH_SECONDS", 8)) * time.Second
	prefill := benchEnvInt("CA_WRITE_BENCH_PREFILL", 600)
	const seed = 17

	// Prefill: keyframe exchanges, as an outbox that has run in the keyframe regime holds.
	base := filepath.Join(root, "base")
	o, err := Open(Options{Dir: base, CapBytes: 1 << 40, Retention: 168 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	defer o.Close()
	load := newBenchLoad(seed, "prefill")
	pstart := time.Now()
	// The prefill is not measured: 50 exchanges per transaction (the same rows in fewer commits).
	for n := 0; n < prefill; {
		var g []NewEnvelope
		for ; len(g) < 5*benchGroup && n < prefill; n++ {
			g = append(g, load.exchange(true)...)
		}
		res, err := o.Write(context.Background(), g)
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Inserted) != len(g) {
			t.Fatalf("prefill: inserted %d of %d envelopes", len(res.Inserted), len(g))
		}
	}
	var refRows, pieceRows, pages, pageSize int64
	for _, q := range []struct {
		query string
		value *int64
	}{
		{"SELECT count(*) FROM envelope_refs", &refRows}, {"SELECT count(*) FROM pieces", &pieceRows},
		{"PRAGMA page_count", &pages}, {"PRAGMA page_size", &pageSize},
	} {
		if err := o.db.QueryRow(q.query).Scan(q.value); err != nil {
			t.Fatal(err)
		}
	}
	if err := o.Close(); err != nil {
		t.Fatal(err)
	}
	t.Logf("prefill: %d keyframe exchanges in %.1f s; %d ref rows, %d pieces, %.1f MiB",
		prefill, time.Since(pstart).Seconds(), refRows, pieceRows, float64(pages*pageSize)/(1<<20))
	logLoad := func(t *testing.T, when string) {
		if la, err := os.ReadFile("/proc/loadavg"); err == nil {
			t.Logf("load %s: %s", when, strings.TrimSpace(string(la)))
		}
	}
	cell := func(t *testing.T, co cellOpts) cellResult {
		logLoad(t, fmt.Sprintf("before %q", co.name))
		r := runCell(t, base, root, seed, prefill, dur, co)
		t.Log(r)
		return r
	}
	// G1 and G2: back to back, from the same prefilled state with the same load.
	t.Run("G1G2", func(t *testing.T) {
		legacyKF := cell(t, cellOpts{name: "keyframe 0.1.6 writer", keyframe: true, legacy: true})
		coarseKF := cell(t, cellOpts{name: "keyframe 0.1.7 writer", keyframe: true})
		cell(t, cellOpts{name: "delta 0.1.7 writer (reference)"})
		logLoad(t, "after the cells")
		if coarseKF.writeBytesEnv <= 0 {
			t.Error("G1: no bytes reached storage; /proc/self/io write_bytes is not accounted on this file system")
		} else if kib := coarseKF.writeBytesEnv / 1024; kib > benchG1MaxKiB {
			t.Errorf("G1: keyframe exchanges wrote %.1f KiB to storage per envelope, limit %d", kib, benchG1MaxKiB)
		} else {
			t.Logf("G1: keyframe exchanges wrote %.1f KiB to storage per envelope", kib)
		}
		if ratio := coarseKF.perSec() / legacyKF.perSec(); ratio < benchG2MinRatio {
			t.Errorf("G2: keyframe throughput %.2f times 0.1.6's, want at least %d", ratio, benchG2MinRatio)
		} else {
			t.Logf("G2: keyframe throughput %.2f times 0.1.6's", ratio)
		}
	})

	// G3: every fsync delayed 100 ms; delta-shaped groups, the shortest commits, so the storm's
	// share of the connection is largest.
	t.Run("G3", func(t *testing.T) {
		quiet := cell(t, cellOpts{name: "fsync+100ms delta, quiet", fsync: 100 * time.Millisecond})
		storm := cell(t, cellOpts{name: "fsync+100ms delta, storm 0.1.7", fsync: 100 * time.Millisecond, ackStorm: true, saveGap: 5 * time.Second})
		// 0.1.6's cadence starves the writer; this cell is reported, not gated, so it stops at its
		// duration.
		old := cell(t, cellOpts{name: "fsync+100ms delta, storm 0.1.6", fsync: 100 * time.Millisecond, ackStorm: true, saveGap: 100 * time.Millisecond, minGroup: 3})
		logLoad(t, "after the cells")
		cost := 1 - storm.perSec()/quiet.perSec()
		t.Logf("G3: storm cost %.1f%% at 0.1.7's counter-save cadence, %.1f%% at 0.1.6's (not gated)", 100*cost, 100*(1-old.perSec()/quiet.perSec()))
		if cost > benchG3MaxCost {
			t.Errorf("G3: an ack and counter-save storm cost %.1f%% of throughput, limit %.0f%%", 100*cost, 100*benchG3MaxCost)
		}
	})
}

func TestProcIORequiresCompleteCounters(t *testing.T) {
	const valid = "wchar: 101\nread_bytes: 12\nwrite_bytes: 42\n"
	if got, err := parseProcIO(strings.NewReader(valid)); err != nil || got.writeBytes != 42 || got.wchar != 101 {
		t.Fatalf("valid counters: %+v %v", got, err)
	}
	for name, s := range map[string]string{
		"truncated":     "wchar: 202\n",
		"missing_wchar": "write_bytes: 102\n",
		"malformed":     "wchar: 202\nwrite_bytes: bad\n",
		"negative":      "wchar: -1\nwrite_bytes: 12\n",
		"scanner":       valid + strings.Repeat("x", 128<<10),
	} {
		if _, err := parseProcIO(strings.NewReader(s)); err == nil {
			t.Errorf("accepted %s sample", name)
		}
	}
}
