package plugin

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	qc "github.com/NoorChasib/cpa-plugins/plugins/quota-cache/client"
	"github.com/NoorChasib/cpa-plugins/plugins/quota-glance/internal/protocol"
	"github.com/NoorChasib/cpa-plugins/plugins/quota-glance/internal/store"
)

// Drive the two writes of a poll separately, without relying on watcher timing.
func historyFixture(t *testing.T) (*Plugin, string, qc.Snapshot) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "snapshot.json")
	writeRefreshSnapshot(t, path, refreshAuth, -time.Minute, time.Second)
	p := New(&fakeHost{files: []protocol.HostAuthFileEntry{{Provider: "codex", AuthIndex: refreshAuth}}})
	t.Cleanup(p.Shutdown)
	if _, err := configure(t, p, fixtureConfig(path)); err != nil {
		t.Fatal(err)
	}
	p.stopWatcher()
	p.Rebuild()
	if got := len(p.store.Samples()); got != 1 {
		t.Fatalf("startup samples = %d", got)
	}
	snapshot, err := qc.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return p, path, snapshot
}

func rebuildHistory(t *testing.T, p *Plugin, path string, snapshot qc.Snapshot) {
	t.Helper()
	raw, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	commitState(t, path, raw)
	p.Rebuild()
}

func TestHistoryRecordsOnlySettledPoll(t *testing.T) {
	for _, schedule := range []bool{false, true} {
		name := "admission then result"
		if schedule {
			name = "schedule write before admission"
		}
		t.Run(name, func(t *testing.T) {
			p, path, snapshot := historyFixture(t)
			key := qc.Key("codex", refreshAuth)
			entry := snapshot.Entries[key]
			// Applying a new schedule at the start of the same Cache step can
			// publish a snapshot even before the admission write.
			if !schedule {
				snapshot.WrittenAt = snapshot.WrittenAt.Add(time.Nanosecond)
			}
			entry.LastAttempt, entry.LastError = snapshot.WrittenAt, "refresh pending"
			snapshot.Entries[key] = entry
			rebuildHistory(t, p, path, snapshot)
			p.Rebuild()
			if got := len(p.store.Samples()); got != 1 {
				t.Errorf("admission sampled the previous reading: %d samples", got)
			}
			// Cache commits the completed poll with exactly the same written_at.
			entry.LastError, entry.Percent, entry.ObservedAt = "", 25, snapshot.WrittenAt
			snapshot.Entries[key] = entry
			snapshot.Totals.Attempts++
			snapshot.Totals.Successes++
			rebuildHistory(t, p, path, snapshot)
			p.Rebuild()
			want := p.store.Samples()
			if len(want) != 2 || want[0].Remaining != 0 || want[1].Remaining != 0.75 {
				t.Fatalf("want just the startup reading and settled 75%%, got %+v", want)
			}
			// A failed poll retains the previous reading and has no new observation.
			snapshot.WrittenAt = snapshot.WrittenAt.Add(time.Nanosecond)
			entry.LastAttempt, entry.LastError, entry.Failures = snapshot.WrittenAt, "quota fetch failed", 1
			snapshot.Entries[key] = entry
			snapshot.Totals.Attempts++
			snapshot.Totals.Failures++
			rebuildHistory(t, p, path, snapshot)
			p.Rebuild()
			if got := p.store.Samples(); !slices.Equal(got, want) {
				t.Fatalf("failed poll changed history: %+v", got)
			}
		})
	}
}

func TestHistoryRetriesFailedWriteWithoutResampling(t *testing.T) {
	for _, reload := range []bool{false, true} {
		name := "unchanged snapshot"
		if reload {
			name = "same directory reconfigure"
		}
		t.Run(name, func(t *testing.T) {
			p, path, snapshot := historyFixture(t)
			dir := filepath.Join(filepath.Dir(path), "data")
			// Keep the previous file intact while the append fails, even as root.
			if err := os.Rename(dir, dir+".away"); err != nil {
				t.Fatal(err)
			}
			snapshot.WrittenAt = snapshot.WrittenAt.Add(time.Nanosecond)
			rebuildHistory(t, p, path, snapshot)
			want := p.store.Samples()
			if len(want) != 2 {
				t.Fatalf("after failed append: %+v", want)
			}
			// The failed append remains pending after another unsuccessful save.
			p.Rebuild()
			if err := os.Rename(dir+".away", dir); err != nil {
				t.Fatal(err)
			}
			if got := samplesOn(t, dir); got != 1 {
				t.Fatalf("expected previous file to have 1 sample, got %d", got)
			}
			if reload {
				if _, err := reconfigure(t, p, fixtureConfig(path)); err != nil {
					t.Fatal(err)
				}
				p.stopWatcher()
			}
			p.Rebuild()
			p.Rebuild()
			restored, err := store.Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			disk, memory := restored.Samples(), p.store.Samples()
			if !slices.Equal(disk, want) || !slices.Equal(memory, want) {
				t.Fatalf("failed write lost or duplicated samples: disk=%+v memory=%+v want=%+v", disk, memory, want)
			}
		})
	}
}
