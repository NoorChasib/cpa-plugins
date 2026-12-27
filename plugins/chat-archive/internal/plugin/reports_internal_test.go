package plugin

import (
	"context"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/capture"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/config"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/client/clienttest"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/fingerprint"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/mask"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/wire"
)

func TestActiveReportsUseCurrentOutboxAndFaults(t *testing.T) {
	srv := clienttest.NewServer(clienttest.Options{})
	t.Cleanup(srv.Close)
	id, token := srv.AddSource("cpa-plugin", "reports")
	p := New(nil)
	previous := openJobOutbox(t, p, filepath.Join(t.TempDir(), "old"))
	p.refreshSnapshot(t.Context(), previous)
	stale := *p.snap.Load()
	current := openJobOutbox(t, p, filepath.Join(t.TempDir(), "current"))
	seedJobRow(t, current)
	p.cfg = config.Default()
	p.cfg.ArchiveURL = srv.URL
	p.startWith(p.cfg, config.Secrets{SourceToken: token, HMACKey: []byte("synthetic")}, current.ob)
	t.Cleanup(p.Shutdown)
	until := time.Now().Add(5 * time.Second)
	for len(srv.Heartbeats(id)) == 0 && time.Now().Before(until) {
		time.Sleep(5 * time.Millisecond)
	}
	hbs := srv.Heartbeats(id)
	if len(hbs) == 0 || hbs[0].OutboxID != current.ob.Meta().OutboxID || hbs[0].Outbox.Dead != 1 {
		t.Error("first heartbeat did not include the current outbox's dead row")
	}
	p.mu.RLock()
	rs := p.rt
	p.mu.RUnlock()
	// Simulate a delayed first refresh. Even an unrelated valid snapshot
	// cannot be read with the new ID. Use a distinctive count.
	stale.outbox.Pending = 77
	p.snap.Store(&stale)
	if hb := p.heartbeat(rs, ""); hb.Outbox.Pending == 77 {
		t.Error("heartbeat used the prior outbox's counts")
	}
	if ob, ok := p.status()["outbox"].(wire.OutboxStats); ok && ob.Pending == 77 {
		t.Error("status used the prior outbox's counts")
	}
	p.refreshSnapshot(t.Context(), rs)
	p.engine.Stats.Drop("write_shed")
	for _, active := range []bool{true, false} {
		p.engine.Stats.SetFault("synthetic", active)
		want := StateRunning
		if active {
			want = StateDegraded
		}
		st := p.status()
		dropped := st["dropped"].(map[string]uint64)["write_shed"]
		if shed := st["write_path"].(map[string]any)["shed_bodies"]; dropped == 0 || shed != dropped {
			t.Errorf("status disagrees on shed bodies: dropped=%d write_path=%v", dropped, shed)
		}
		hb := p.heartbeat(rs, "")
		if st["state"] != want || hb.State != want || !slices.Equal(st["faults"].([]string), hb.Faults) || slices.Contains(hb.Faults, "synthetic") != active {
			t.Errorf("active=%v status=%v heartbeat=%s faults=%v", active, st["state"], hb.State, hb.Faults)
		}
		if state, _ := p.State(); state != StateRunning || p.heartbeat(rs, StateStopping).State != StateStopping {
			t.Fatal("reporting affected lifecycle or explicit state")
		}
	}
}

func TestFailedRefreshKeepsSameOutboxSnapshot(t *testing.T) {
	p := New(nil)
	rs := openJobOutbox(t, p, filepath.Join(t.TempDir(), "snapshot"))
	seedJobRow(t, rs)
	p.refreshSnapshot(t.Context(), rs)
	first := p.snap.Load()
	if !first.ok || first.outbox.Dead != 1 {
		t.Fatal("missing baseline snapshot")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	p.refreshSnapshot(ctx, rs)
	after := p.snap.Load()
	if after.ok || after.at != first.at || after.outbox.Dead != 1 || after.outbox.DeadByReason[string(wire.ReasonMaskViolation)] != 1 {
		t.Fatal("failed refresh discarded or refreshed the previous counts")
	}
}

func TestStatusRequiresBothPushoverReferences(t *testing.T) {
	p := New(nil)
	for _, a := range []string{"", "env", "file"} {
		for _, u := range []string{"", "env", "file"} {
			p.cfg = config.Default()
			if a == "env" {
				p.cfg.PushoverAppTokenEnv = "APP"
			} else if a == "file" {
				p.cfg.PushoverAppTokenFile = "/app"
			}
			if u == "env" {
				p.cfg.PushoverUserKeyEnv = "USER_KEY"
			} else if u == "file" {
				p.cfg.PushoverUserKeyFile = "/user"
			}
			if got := p.status()["config"].(map[string]any)["pushover"]; got != (a != "" && u != "") {
				t.Errorf("app=%s user=%s got=%v", a, u, got)
			}
		}
	}
}

func TestRuntimeReportsInUseSpans(t *testing.T) {
	old := debug.SetGCPercent(-1)
	defer debug.SetGCPercent(old)
	p := New(nil)
	var before, after runtime.MemStats
	for range 10 {
		runtime.ReadMemStats(&before)
		s := readRuntime(&capture.Runtime{}, p.engine.Pool)
		runtime.ReadMemStats(&after)
		if before.HeapInuse != after.HeapInuse || before.HeapInuse == before.HeapAlloc {
			continue
		}
		if s.HeapInuse != before.HeapInuse {
			t.Errorf("heap_inuse=%d want %d (%d object bytes)", s.HeapInuse, before.HeapInuse, before.HeapAlloc)
		}
		return
	}
	t.Fatal("no stable non-empty heap spans observed")
}

func TestApplyExactUsesInstalledRevision(t *testing.T) {
	const local = "local-synthetic-value-0678"
	const remote = "remote-synthetic-value-1234"
	fps := [][32]byte{fingerprint.ExactFP(local)}
	m, err := mask.New(mask.Config{ExactFPs: fps})
	if err != nil {
		t.Fatal(err)
	}
	p := New(nil)
	rs := &runtimeState{localFPs: fps, masker: capture.NewMaskerHolder(m, 0, 1<<20)}
	for _, tc := range []struct {
		rev            uint32
		remote, cached bool
	}{{0, true, false}, {0, false, false}, {1, true, false}, {1, true, true}, {2, false, false}} {
		prev := rs.masker.Get()
		var key wire.Hash
		prev.Memo.Add(key, "from previous split", nil)
		set := wire.ExactSet{Rev: tc.rev}
		if tc.remote {
			set.FPs = []wire.Hash{fingerprint.ExactFP(remote)}
		}
		p.applyExact(rs, set)
		cur := rs.masker.Get()
		_, _, hit := cur.Memo.Get(key)
		if cur.Rev != tc.rev || cur.Masker.ExactRev() != tc.rev || (cur == prev) != tc.cached || hit != tc.cached {
			t.Fatalf("revision %d, reused=%v memo hit=%v, want both %v", tc.rev, cur == prev, hit, tc.cached)
		}
		if got, _ := cur.Masker.String(remote); (got != remote) != tc.remote {
			t.Fatalf("wrong remote membership at revision %d", tc.rev)
		}
		if got, _ := cur.Masker.String(local); got == local {
			t.Fatalf("lost local fingerprint at revision %d", tc.rev)
		}
	}
}
