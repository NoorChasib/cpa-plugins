package outbox

import (
	"fmt"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/diskstall"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/wire"
)

// Seed a full history, then read it in two consecutive commits so a
// subsequent occurrence can hit the cache.
func warmHistory(t *testing.T, o *Outbox, h NewEnvelope) {
	t.Helper()
	h.Key = "seed"
	mustWrite(t, o, h)
	h.Key = "first"
	mustWrite(t, o, h)
	if len(o.fresh) != 0 {
		t.Fatal("cache populated before a repeated history")
	}
	h.Key = "second"
	mustWrite(t, o, h)
	if len(o.fresh) == 0 || len(o.fresh) > maxFreshPieces {
		t.Fatalf("cached %d pieces", len(o.fresh))
	}
}

func TestFreshHistoryTimestamp(t *testing.T) {
	o, c := openTest(t)
	start := c.t
	e := history(1024)
	mustWrite(t, o, e)
	c.t = start.Add(refRefresh - time.Second)
	e.Key = "first"
	mustWrite(t, o, e)
	e.Key = "second"
	mustWrite(t, o, e)
	if len(o.fresh) != 1024 {
		t.Fatal(len(o.fresh))
	}
	c.t = start.Add(refRefresh)
	e.Key = "exact"
	mustWrite(t, o, e)
	if at, ok := lastRefAt(t, o, e.Refs[0]); !ok || !at.Equal(start) {
		t.Fatalf("early refresh: %v", at)
	}
	c.t = c.t.Add(time.Nanosecond)
	e.Key = "stale"
	mustWrite(t, o, e)
	if at, ok := lastRefAt(t, o, e.Refs[0]); !ok || !at.Equal(c.t) {
		t.Fatalf("missed refresh: %v", at)
	}
	c.t = start.Add(-time.Second)
	e.Key = "backwards"
	mustWrite(t, o, e)
	if len(o.fresh) > 0 || !o.lastBurst.IsZero() {
		t.Fatal("cache survived backwards clock")
	}
}

func TestFreshHistoryDistinct(t *testing.T) {
	o, _ := openTest(t)
	warmHistory(t, o, history(1024))
	e := history(1023)
	e.Pieces = append(e.Pieces, e.Pieces[0])
	e.Refs = benchRefs(e.Pieces)
	e.Key = "repeated"
	mustWrite(t, o, e)
	if !o.lastHistory.IsZero() || !o.lastBurst.IsZero() || len(o.fresh) != 0 {
		t.Fatal("cached duplicate counted twice or cache retained after a short history")
	}
}

func TestFreshHistoryCollection(t *testing.T) {
	for _, evict := range []bool{true, false} {
		t.Run(fmt.Sprintf("evict=%t", evict), func(t *testing.T) {
			o, c := openGC(t, time.Nanosecond, 1)
			blob, inline := gcPieces(t)
			h := history(1022)
			h.Pieces = append(h.Pieces, blob, inline)
			h.Refs = benchRefs(h.Pieces)
			warmHistory(t, o, h)
			if err := o.Apply(ctx, 1, 3, []Outcome{{Seq: 1, Kind: OutAck}, {Seq: 2, Kind: OutAck}, {Seq: 3, Kind: OutAck}}); err != nil {
				t.Fatal(err)
			}
			c.t = c.t.Add(time.Second)
			if evict {
				if err := o.Evict(ctx); err != nil {
					t.Fatal(err)
				}
			} else {
				for range 3 {
					if _, err := o.Maintain(ctx); err != nil {
						t.Fatal(err)
					}
				}
			}
			if countPieces(t, o) != 0 || len(o.fresh) != 0 || o.blobBytes.Load() != 0 {
				t.Fatalf("after deletion: %d pieces, %d cached, %d bytes", countPieces(t, o), len(o.fresh), o.blobBytes.Load())
			}
			h.Key = "again"
			mustWrite(t, o, h)
			if countPieces(t, o) != 1024 || !o.lastHistory.IsZero() {
				t.Fatal("collected pieces counted as stored")
			}
			readable(t, o, blob, inline)
		})
	}
}

func TestFreshHistoryFailedCommit(t *testing.T) {
	if err := diskstall.Install(); err != nil {
		t.Fatal(err)
	}
	o, _ := openTest(t)
	warmHistory(t, o, history(1024))
	e := history(1025)
	e.Key = "extra"
	wal := diskstall.Arm(diskstall.Rule{Dir: o.opts.Dir, Files: diskstall.WAL, Ops: diskstall.Sync, Fail: diskstall.IOErrFsync, Count: 1})
	defer wal.Disarm()
	if _, err := o.Write(t.Context(), []NewEnvelope{e}); err == nil || wal.Stats().Affected != 1 {
		t.Fatalf("expected WAL failure, got %v", err)
	}
	wal.Disarm()
	if len(o.fresh) != 0 || countPieces(t, o) != 1024 || o.Meta().NextSeq != 4 {
		t.Fatal("failed commit left cached pieces or advanced the outbox")
	}
	mustWrite(t, o, e)
	if countPieces(t, o) != 1025 {
		t.Fatal("lost new piece on retry")
	}
	readable(t, o, e.Pieces[1024])
}

func TestFreshHistoryRequeue(t *testing.T) {
	o, _ := openTest(t)
	warmHistory(t, o, history(1024))
	if err := o.Apply(ctx, 1, 0, []Outcome{{Seq: 3, Kind: OutDead, Reason: string(wire.ReasonMaskViolation)}}); err != nil {
		t.Fatal(err)
	}
	e := history(1025)
	e.Key = "second"
	if seq, err := o.Requeue(ctx, 3, e); err != nil || seq != 4 {
		t.Fatalf("seq=%d err=%v", seq, err)
	}
	if len(o.fresh) != 0 || countPieces(t, o) != 1025 {
		t.Fatal("cache not invalidated on requeue")
	}
	readable(t, o, e.Pieces[1024])
}

func TestFreshHistoryBound(t *testing.T) {
	o, _ := openTest(t)
	h := history(maxFreshPieces + 5)
	warmHistory(t, o, h)
	if countPieces(t, o) != len(h.Pieces) {
		t.Fatal("missing pieces after cache recycling")
	}
}

func TestFreshHistoryLegacy(t *testing.T) {
	o, c := openTest(t)
	h := history(1024)
	warmHistory(t, o, h)
	previous := refRefresh
	defer func() { refRefresh = previous }()
	refRefresh = 0
	c.t = c.t.Add(time.Second)
	h.Key = "legacy"
	mustWrite(t, o, h)
	if len(o.fresh) > 0 || !o.lastHistory.IsZero() {
		t.Fatal("legacy used cache")
	}
	if at, ok := lastRefAt(t, o, h.Refs[0]); !ok || !at.Equal(c.t) {
		t.Fatalf("legacy missed refresh: %v", at)
	}
}

// If GC runs first, the writer must recreate the previously unreferenced
// piece. If the writer wins, its new reference protects the existing piece.
func TestFreshHistoryConcurrentCollection(t *testing.T) {
	for range 4 {
		o, c := openTest(t)
		e := history(1025)
		e.Refs = e.Refs[:1024]
		warmHistory(t, o, e)
		if _, ok := o.fresh[e.Pieces[1024].Hash]; !ok {
			t.Fatal("missing test candidate")
		}
		done := make(chan error, 1)
		go func() { _, err := o.gcPieces(ctx, c.t.Add(time.Second).UnixNano()); done <- err }()
		e.Refs = benchRefs(e.Pieces)
		e.Key = "protect"
		_, err := o.Write(ctx, []NewEnvelope{e})
		select {
		case gcErr := <-done:
			if gcErr != nil || err != nil {
				t.Fatalf("write=%v collect=%v", err, gcErr)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("piece collection did not finish after the concurrent write")
		}
		readable(t, o, e.Pieces[1024])
	}
}
