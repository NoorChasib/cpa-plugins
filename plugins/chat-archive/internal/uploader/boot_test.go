package uploader

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/hooks"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/outbox"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/client/clienttest"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/wire"
)

const (
	bootA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	bootB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

// boot is one plugin boot against an outbox directory: its own counters and uploader.
type boot struct {
	ob    *outbox.Outbox
	stats *hooks.Stats
	up    *Uploader
	n     atomic.Uint64
}

func startBoot(t *testing.T, srv *clienttest.Server, token, dir, id string) *boot {
	t.Helper()
	ob, err := outbox.Open(outbox.Options{Dir: dir, CapBytes: 1 << 40, Retention: 168 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	b := &boot{ob: ob, stats: hooks.NewStats()}
	started := time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)
	b.up = New(Options{BaseURL: srv.URL, Token: token, Outbox: ob, Stats: b.stats,
		Heartbeat: func(state string) wire.Heartbeat {
			if state == "" {
				state = "running"
			}
			return wire.Heartbeat{V: wire.ProtocolV1, OutboxID: ob.Meta().OutboxID, BootID: id, N: b.n.Add(1), StartedAt: started,
				Component: "cpa-plugin", Version: "0.0.0-test", State: state, MaskVersion: "mask/v1", Dropped: b.stats.Dropped(),
				Outbox: wire.OutboxStats{Dead: 2}}
		},
		Boot: outbox.BootCounters{BootID: id, StartedAt: started, Component: "cpa-plugin", Version: "0.0.0-" + id[:1]}})
	b.up.Start()
	t.Cleanup(func() { b.up.Stop(); ob.Close() })
	return b
}

// crash stops the loops the way a killed process does: no final heartbeat, no final save.
func (b *boot) crash() {
	b.up.once.Do(func() {
		close(b.up.stop)
		b.up.cancel()
		b.up.wg.Wait()
	})
	b.ob.Close()
}

func heartbeatsOf(srv *clienttest.Server, src, bootID string) []wire.Heartbeat {
	var out []wire.Heartbeat
	for _, hb := range srv.Heartbeats(src) {
		if hb.BootID == bootID {
			out = append(out, hb)
		}
	}
	return out
}

func setHeartbeatEvery(t *testing.T, d time.Duration) {
	old := HeartbeatEvery
	HeartbeatEvery = d
	t.Cleanup(func() { HeartbeatEvery = old })
}

// TestDropCountsSurviveCrash: drops counted after a boot's last heartbeat reach the archive when the
// process dies before the next one. The boot saves them to the outbox as they happen; the next boot
// reports them under the dead boot's id, before its own first heartbeat, then deletes the record.
func TestDropCountsSurviveCrash(t *testing.T) {
	setHeartbeatEvery(t, time.Hour) // one heartbeat at start, then none before the crash
	srv := clienttest.NewServer(clienttest.Options{})
	t.Cleanup(srv.Close)
	src, token := srv.AddSource("cpa-plugin", "test")
	dir := filepath.Join(t.TempDir(), "d")

	a := startBoot(t, srv, token, dir, bootA)
	waitFor(t, "boot A heartbeat", func() bool { return len(heartbeatsOf(srv, src, bootA)) == 1 })
	for range 3 {
		a.stats.Drop("parse_error")
	}
	a.stats.Drop("stopped")
	waitFor(t, "boot A counters saved", func() bool {
		recs, err := a.ob.BootCounters(context.Background())
		return err == nil && len(recs) == 1 && recs[0].Dropped["parse_error"] == 3 && recs[0].Dropped["stopped"] == 1
	})
	a.crash()
	if hbs := heartbeatsOf(srv, src, bootA); len(hbs) != 1 || hbs[0].Dropped["parse_error"] != 0 {
		t.Fatalf("boot A heartbeats before restart: %+v", hbs)
	}

	b := startBoot(t, srv, token, dir, bootB)
	waitFor(t, "boot B heartbeat", func() bool { return len(heartbeatsOf(srv, src, bootB)) == 1 })
	all := srv.Heartbeats(src)
	if len(all) != 3 {
		t.Fatalf("heartbeats = %d, want A, recovered A, B", len(all))
	}
	rec := all[1]
	if rec.BootID != bootA || rec.State != StateRecovered || rec.N != 2 || rec.Version != "0.0.0-a" || rec.Component != "cpa-plugin" ||
		!rec.StartedAt.Equal(time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("recovered heartbeat identity = %+v", rec)
	}
	if rec.Dropped["parse_error"] != 3 || rec.Dropped["stopped"] != 1 {
		t.Fatalf("recovered dropped = %v", rec.Dropped)
	}
	// The archive's checks read outbox and mask fields from a source's newest heartbeat: the
	// recovered one carries the sender's; per-boot counters stay empty.
	if rec.Outbox.Dead != 2 || rec.MaskVersion != "mask/v1" || rec.OutboxID != b.ob.Meta().OutboxID || len(rec.Calls) != 0 || len(rec.LastHookAt) != 0 {
		t.Fatalf("recovered heartbeat fields = %+v", rec)
	}
	if all[2].BootID != bootB {
		t.Fatalf("newest heartbeat is boot %s, want B", all[2].BootID)
	}
	waitFor(t, "record deleted", func() bool {
		recs, err := b.ob.BootCounters(context.Background())
		return err == nil && len(recs) == 0
	})
}

func seedBoots(t *testing.T, dir string, dropped map[string]uint64, ids ...string) {
	t.Helper()
	ob, err := outbox.Open(outbox.Options{Dir: dir, CapBytes: 1 << 40, Retention: 168 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	defer ob.Close()
	for _, id := range ids {
		if err := ob.SaveBootCounters(t.Context(), outbox.BootCounters{BootID: id, Dropped: dropped}); err != nil {
			t.Fatal(err)
		}
	}
}

// TestRecoveredCountsRetriedUntilTaken: a recovered heartbeat the archive refuses is sent again on
// the next tick (the record stays until then), this boot's own heartbeat still goes out each tick,
// and this boot's own record is never reported as a recovered one.
func TestRecoveredCountsRetriedUntilTaken(t *testing.T) {
	setHeartbeatEvery(t, 50*time.Millisecond)
	srv := clienttest.NewServer(clienttest.Options{})
	t.Cleanup(srv.Close)
	src, token := srv.AddSource("cpa-plugin", "test")
	dir := filepath.Join(t.TempDir(), "d")
	seedBoots(t, dir, map[string]uint64{"disk_guard": 4}, bootA, bootB)
	srv.FailNext("POST "+wire.PathHeartbeat, 503, 0)

	b := startBoot(t, srv, token, dir, bootB)
	waitFor(t, "recovered heartbeat", func() bool { return len(heartbeatsOf(srv, src, bootA)) == 1 })
	waitFor(t, "record of A deleted", func() bool {
		recs, err := b.ob.BootCounters(context.Background())
		return err == nil && len(recs) == 1 && recs[0].BootID == bootB
	})
	all := srv.Heartbeats(src)
	if len(all) < 2 || all[0].BootID != bootB || all[0].N != 1 || all[0].State != "running" || all[1].BootID != bootA || all[1].State != StateRecovered {
		t.Fatal("the failed recovery tick did not send the current heartbeat before retrying A")
	}
	n := len(heartbeatsOf(srv, src, bootB))
	waitFor(t, "two more B heartbeats", func() bool { return len(heartbeatsOf(srv, src, bootB)) >= n+2 })
	if hbs := heartbeatsOf(srv, src, bootA); len(hbs) != 1 || hbs[0].Dropped["disk_guard"] != 4 {
		t.Fatalf("boot A heartbeats = %+v", hbs)
	}
	for _, hb := range heartbeatsOf(srv, src, bootB) {
		if hb.State == StateRecovered {
			t.Fatal("this boot's own record was reported as recovered")
		}
	}
}

// TestSaveDropsOnlyOnChange: nothing is saved before the first drop, a drop is saved with the last
// heartbeat's n, and an unchanged total writes nothing.
func TestSaveDropsOnlyOnChange(t *testing.T) {
	setHeartbeatEvery(t, time.Hour)
	srv := clienttest.NewServer(clienttest.Options{})
	t.Cleanup(srv.Close)
	src, token := srv.AddSource("cpa-plugin", "test")
	b := startBoot(t, srv, token, filepath.Join(t.TempDir(), "d"), bootA)
	waitFor(t, "heartbeat", func() bool { return len(heartbeatsOf(srv, src, bootA)) == 1 })
	if err := b.up.SaveDrops(context.Background()); err != nil {
		t.Fatal(err)
	}
	if recs, err := b.ob.BootCounters(context.Background()); err != nil {
		t.Fatalf("read boot counters: %v", err)
	} else if len(recs) != 0 {
		t.Fatalf("saved without drops: %+v", recs)
	}
	b.stats.Drop("oversize")
	waitFor(t, "saved", func() bool {
		recs, err := b.ob.BootCounters(context.Background())
		return err == nil && len(recs) == 1 && recs[0].Dropped["oversize"] == 1 && recs[0].N == 1
	})
	// Unchanged total: no write (a deleted record stays deleted).
	if err := b.ob.DeleteBootCounters(context.Background(), bootA); err != nil {
		t.Fatal(err)
	}
	if err := b.up.SaveDrops(context.Background()); err != nil {
		t.Fatal(err)
	}
	if recs, err := b.ob.BootCounters(context.Background()); err != nil {
		t.Fatalf("read boot counters: %v", err)
	} else if len(recs) != 0 {
		t.Fatalf("unchanged counters saved again: %+v", recs)
	}
}

func setDropSaveGap(t *testing.T, d time.Duration) {
	old := DropSaveGap
	DropSaveGap = d
	t.Cleanup(func() { DropSaveGap = old })
}

// TestRecoveredHeartbeatAfterLaterHeartbeats: a boot that keeps sending heartbeats after it saved its
// counters, then crashes, is recovered with an n past every n it sent and with counters at least its
// last heartbeat's. Each heartbeat re-saves the record before it goes out; without that, the record kept
// the n of the drop's save and the recovered heartbeat repeated an n the archive already had. A drop a
// heartbeat carries before the drop's own save (inside DropSaveGap) is in the record too.
func TestRecoveredHeartbeatAfterLaterHeartbeats(t *testing.T) {
	for _, gap := range []time.Duration{time.Millisecond, time.Hour} {
		t.Run(gap.String(), func(t *testing.T) {
			setHeartbeatEvery(t, 30*time.Millisecond)
			setDropSaveGap(t, gap)
			srv := clienttest.NewServer(clienttest.Options{})
			t.Cleanup(srv.Close)
			src, token := srv.AddSource("cpa-plugin", "test")
			dir := filepath.Join(t.TempDir(), "d")
			a := startBoot(t, srv, token, dir, bootA)
			waitFor(t, "boot A heartbeat", func() bool { return len(heartbeatsOf(srv, src, bootA)) >= 1 })
			a.stats.Drop("parse_error")
			a.stats.Drop("parse_error")
			sentWithDrops := func() int {
				n := 0
				for _, hb := range heartbeatsOf(srv, src, bootA) {
					if hb.Dropped["parse_error"] == 2 {
						n++
					}
				}
				return n
			}
			waitFor(t, "two boot A heartbeats with the drops", func() bool { return sentWithDrops() >= 2 })
			a.crash()
			sent := heartbeatsOf(srv, src, bootA)
			var maxN uint64
			for _, hb := range sent {
				maxN = max(maxN, hb.N)
			}

			startBoot(t, srv, token, dir, bootB)
			var rec *wire.Heartbeat
			waitFor(t, "recovered heartbeat", func() bool {
				for _, hb := range heartbeatsOf(srv, src, bootA) {
					if hb.State == StateRecovered {
						rec = &hb
						return true
					}
				}
				return false
			})
			if rec.N <= maxN {
				t.Fatalf("recovered n %d, but boot A already sent n up to %d", rec.N, maxN)
			}
			if rec.Dropped["parse_error"] != 2 {
				t.Fatalf("recovered dropped %v, behind boot A's last heartbeat", rec.Dropped)
			}
		})
	}
}

// TestRecoveredRefusedForGood: a recovered record the archive refuses with a final answer (here 400) is
// deleted and counted in recovered_refused instead of being sent every minute forever, and the records
// after it are still reported.
func TestRecoveredRefusedForGood(t *testing.T) {
	setHeartbeatEvery(t, 50*time.Millisecond)
	const bootC = "cccccccccccccccccccccccccccccccc"
	srv := clienttest.NewServer(clienttest.Options{})
	t.Cleanup(srv.Close)
	src, token := srv.AddSource("cpa-plugin", "test")
	dir := filepath.Join(t.TempDir(), "d")
	seedBoots(t, dir, map[string]uint64{"oversize": 1}, bootA, bootC)
	srv.FailNext("POST "+wire.PathHeartbeat, 400, 0) // A's recovered heartbeat

	b := startBoot(t, srv, token, dir, bootB)
	waitFor(t, "C reported", func() bool { return len(heartbeatsOf(srv, src, bootC)) == 1 })
	n := len(heartbeatsOf(srv, src, bootB))
	waitFor(t, "three more B heartbeats", func() bool { return len(heartbeatsOf(srv, src, bootB)) >= n+3 })
	if hbs := heartbeatsOf(srv, src, bootA); len(hbs) != 0 {
		t.Fatalf("the refused record was sent again: %+v", hbs)
	}
	if recs, err := b.ob.BootCounters(context.Background()); err != nil || len(recs) != 0 {
		t.Fatalf("records left: %+v (%v)", recs, err)
	}
	if got := b.stats.Other()["recovered_refused"]; got != 1 {
		t.Fatalf("recovered_refused = %d", got)
	}
}

func setDropSaveEvery(t *testing.T, d time.Duration) {
	old := DropSaveEvery
	DropSaveEvery = d
	t.Cleanup(func() { DropSaveEvery = old })
}

// TestDropSavesLimitedWhileDropsContinue: the first drop is saved DropSaveGap after it, and while drops
// continue the drop-save loop writes at most once per DropSaveEvery, each write carrying the counters
// at that time. The last drop of a storm is saved once DropSaveEvery has passed since the last write.
// (0.1.6 wrote every DropSaveGap: one fsynced commit per 100 ms on the writer's connection.)
func TestDropSavesLimitedWhileDropsContinue(t *testing.T) {
	setHeartbeatEvery(t, time.Hour) // one heartbeat at start (no drops: no save), then none
	setDropSaveGap(t, 5*time.Millisecond)
	const every = 400 * time.Millisecond
	setDropSaveEvery(t, every)
	srv := clienttest.NewServer(clienttest.Options{})
	t.Cleanup(srv.Close)
	src, token := srv.AddSource("cpa-plugin", "test")
	b := startBoot(t, srv, token, filepath.Join(t.TempDir(), "d"), bootA)
	waitFor(t, "heartbeat", func() bool { return len(heartbeatsOf(srv, src, bootA)) == 1 })
	saves := func() uint64 { return b.stats.Other()["drop_saves"] }
	saved := func() uint64 {
		recs, _ := b.ob.BootCounters(context.Background())
		if len(recs) != 1 {
			return 0
		}
		return recs[0].Dropped["parse_error"]
	}

	start := time.Now()
	b.stats.Drop("parse_error")
	waitFor(t, "the first drop saved", func() bool { return saved() == 1 })
	if d := time.Since(start); d >= every {
		t.Fatalf("the first drop was saved after %v, not within DropSaveGap", d)
	}
	if saves() != 1 {
		t.Fatalf("drop_saves = %d after the first drop", saves())
	}

	const storm = 2 * time.Second
	stormStart := time.Now()
	n := uint64(1)
	for time.Since(stormStart) < storm {
		b.stats.Drop("parse_error")
		n++
		time.Sleep(2 * time.Millisecond)
	}
	elapsed := time.Since(start)
	// The loop's writes are at least DropSaveEvery apart, so a span of elapsed holds at most
	// elapsed/every of them after the first.
	limit := 1 + uint64(elapsed/every)
	if s := saves(); s > limit || s < 2 {
		t.Fatalf("%d saves in %v of continuous drops, want at least 2 and at most %d", s, elapsed, limit)
	}
	if got := saved(); got < 2 {
		t.Fatalf("no save during the storm: saved %d of %d drops", got, n)
	}
	waitFor(t, "the storm's last drop saved", func() bool { return saved() == n })
	if s := saves(); s > 2+uint64(time.Since(start)/every) {
		t.Fatalf("%d saves in %v", s, time.Since(start))
	}
}

// TestDropSaveRetryAfterFailure: while saves fail, continuous drops do not drive save attempts at the
// DropSaveGap cadence: after a failed attempt the loop waits DropSaveRetry, whatever drops signal
// meanwhile, then saves the counters once the outbox takes them again.
func TestDropSaveRetryAfterFailure(t *testing.T) {
	setHeartbeatEvery(t, time.Hour)
	setDropSaveGap(t, 5*time.Millisecond)
	setDropSaveEvery(t, 50*time.Millisecond)
	const retry = 300 * time.Millisecond
	oldRetry := DropSaveRetry
	DropSaveRetry = retry
	t.Cleanup(func() { DropSaveRetry = oldRetry })
	var mu sync.Mutex
	var attempts []time.Time
	failing := true
	old := saveBootCounters
	saveBootCounters = func(ctx context.Context, ob *outbox.Outbox, b outbox.BootCounters) error {
		mu.Lock()
		attempts = append(attempts, time.Now())
		f := failing
		mu.Unlock()
		if f {
			return errors.New("synthetic save failure")
		}
		return old(ctx, ob, b)
	}
	t.Cleanup(func() { saveBootCounters = old })
	srv := clienttest.NewServer(clienttest.Options{})
	t.Cleanup(srv.Close)
	src, token := srv.AddSource("cpa-plugin", "test")
	b := startBoot(t, srv, token, filepath.Join(t.TempDir(), "d"), bootA)
	waitFor(t, "heartbeat", func() bool { return len(heartbeatsOf(srv, src, bootA)) == 1 })

	const storm = 1500 * time.Millisecond
	start := time.Now()
	for time.Since(start) < storm {
		b.stats.Drop("parse_error")
		time.Sleep(2 * time.Millisecond)
	}
	mu.Lock()
	got := slices.Clone(attempts)
	failing = false
	mu.Unlock()
	if len(got) < 2 {
		t.Fatalf("%d save attempts in %v of drops with failing saves", len(got), storm)
	}
	for i := 1; i < len(got); i++ {
		if d := got[i].Sub(got[i-1]); d < retry-20*time.Millisecond {
			t.Fatalf("attempt %d came %v after a failed one, want at least DropSaveRetry (%v); %d attempts", i, d, retry, len(got))
		}
	}
	if limit := 1 + int(time.Since(start)/retry); len(got) > limit {
		t.Fatalf("%d attempts in %v, want at most %d", len(got), time.Since(start), limit)
	}
	waitFor(t, "the counters saved once saves succeed", func() bool {
		recs, _ := b.ob.BootCounters(context.Background())
		return len(recs) == 1 && recs[0].Dropped["parse_error"] > 0
	})
}
