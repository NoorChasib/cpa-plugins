package plugin

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/codex-catalog-filter/internal/agy"
	"github.com/NoorChasib/cpa-plugins/plugins/codex-catalog-filter/internal/catalog"
	"github.com/NoorChasib/cpa-plugins/plugins/codex-catalog-filter/internal/claudelist"
	"github.com/NoorChasib/cpa-plugins/plugins/codex-catalog-filter/internal/protocol"
)

func snapshotSize(t *testing.T, data any) int {
	t.Helper()
	raw, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return len(raw) + 1 // writeSnapshot appends a newline
}

func TestCatalogSnapshotSizeLimit(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	const limit = 4 << 20
	models := []catalog.Entry{{Slug: "x", DisplayName: "a"}}
	models[0].DisplayName += strings.Repeat("a", limit-snapshotSize(t, seenCatalog{SeenAt: at, Models: models}))
	var s seenState
	s.load(dir)
	s.remember(dir, models, at)
	if _, saved := s.current(); !saved {
		t.Fatal("4 MiB catalog reported unsaved")
	}
	path := filepath.Join(dir, seenFile)
	if info, err := os.Stat(path); err != nil || info.Size() != limit {
		t.Fatalf("catalog at limit: %v, %v", info, err)
	}
	if got, err := readSeen(path); err != nil || !slices.Equal(got.Models, models) {
		t.Fatalf("cannot reload catalog at limit: %v", err)
	}
	large := slices.Clone(models)
	large[0].DisplayName += "b"
	s.remember(dir, large, at.Add(time.Minute))
	if got, saved := s.current(); saved || !slices.Equal(got.Models, large) {
		t.Errorf("oversized catalog must be current in memory only, saved = %v", saved)
	}
	if got, err := readSeen(path); err != nil || !slices.Equal(got.Models, models) {
		t.Errorf("previous catalog lost on overflow: %v", err)
	}
	s.remember(dir, []catalog.Entry{{Slug: "small"}}, at.Add(2*time.Minute))
	if got, err := readSeen(path); err != nil || got.Models[0].Slug != "small" {
		t.Fatalf("small catalog did not recover: %v", err)
	}
}

func TestCombinedSnapshotSizeLimitAndKeyRemoval(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	const limit = 4 << 20
	gemini := make([]agy.Model, 2000)
	for i := range gemini {
		gemini[i] = agy.Model{ID: fmt.Sprintf("x-%04d", i), Description: strings.Repeat("g", 1024)}
	}
	claude := []claudelist.Entry{{ID: "claude-x", DisplayName: "c"}}
	var s clientStore
	s.load(dir)
	s.rememberGemini(dir, gemini, clientKey, at)
	s.acceptKey(dir, otherKey, at)
	data, err := readClients(filepath.Join(dir, clientsFile))
	if err != nil {
		t.Fatal(err)
	}
	data.Claude = &claudeSnapshot{SeenAt: at, Models: claude}
	claude[0].DisplayName += strings.Repeat("c", limit-snapshotSize(t, data))
	s.rememberClaude(dir, claude, false, at)
	if !s.view().saved {
		t.Fatal("4 MiB client lists reported unsaved")
	}
	path := filepath.Join(dir, clientsFile)
	if info, err := os.Stat(path); err != nil || info.Size() != limit {
		t.Fatalf("client lists at limit: %v, %v", info, err)
	}
	checkDisk := func() *clientStore {
		t.Helper()
		var restarted clientStore
		restarted.load(dir)
		v := restarted.view()
		if v.gemini == nil || !slices.EqualFunc(v.gemini.Models, gemini, sameModel) || v.claude == nil || !slices.Equal(v.claude.Models, claude) {
			t.Fatal("previous client lists did not survive restart")
		}
		return &restarted
	}
	checkDisk()
	large := slices.Clone(claude)
	large[0].DisplayName += "x"
	s.rememberClaude(dir, large, false, at.Add(time.Minute))
	if v := s.view(); v.saved || !slices.Equal(v.claude.Models, large) {
		t.Errorf("oversized client lists must be current in memory only, saved = %v", v.saved)
	}
	checkDisk()
	// The new data must remain oversized even after a key record is removed.
	large = slices.Clone(large)
	large[0].DisplayName += strings.Repeat("x", 1024)
	s.rememberClaude(dir, large, false, at.Add(2*time.Minute))
	s.forgetKey(dir, clientKey, at.Add(3*time.Minute))
	if s.view().saved || s.lastGoodGemini(clientKey, at.Add(4*time.Minute)) != nil {
		t.Fatal("removal did not take effect in memory or marked oversized lists saved")
	}
	restarted := checkDisk()
	if restarted.lastGoodGemini(clientKey, at.Add(4*time.Minute)) != nil || restarted.lastGoodGemini(otherKey, at.Add(4*time.Minute)) == nil {
		t.Fatal("restart lost the removal or removed the unrelated key")
	}
	s.rememberClaude(dir, []claudelist.Entry{{ID: "claude-small"}}, false, at.Add(5*time.Minute))
	if got, err := readClients(path); err != nil || !s.view().saved || got.Claude == nil || got.Claude.Models[0].ID != "claude-small" || len(got.AgyKeys) != 1 || got.AgyKeys[0].Hash != agyKeyHash(otherKey) {
		t.Fatalf("smaller snapshot did not recover with the remaining key: %v", err)
	}
}

func TestDataDirChangeReportsRetainedListsUnsaved(t *testing.T) {
	cpa := newFakeCPA(t)
	a, b := agyConfig(cpa, t.TempDir(), ""), agyConfig(cpa, t.TempDir(), "")
	p := configured(t, a)
	fetchAll := func() {
		serve(t, p, codexRequest())
		agyIDs(t, serve(t, p, agyRequest(clientKey)))
		interceptBody(t, p, interceptRequest(t, "claude", "claude-code/2.1.327", "", claudeListBody))
	}
	check := func(p *Plugin, saved, present bool) {
		t.Helper()
		s := readState(t, p)
		if s.Saved != saved || s.Antigravity.Saved != saved || s.ClaudeCode.Saved != saved {
			t.Errorf("saved = %v/%v/%v, want %v", s.Saved, s.Antigravity.Saved, s.ClaudeCode.Saved, saved)
		}
		if (s.SeenAt != nil) != present || (s.Antigravity.FetchedAt != nil) != present || (s.ClaudeCode.SeenAt != nil) != present {
			t.Fatalf("timestamps = %v/%v/%v, want lists present = %v", s.SeenAt, s.Antigravity.FetchedAt, s.ClaudeCode.SeenAt, present)
		}
	}
	check(p, true, false)
	fetchAll()
	check(p, true, true)
	register(t, p, protocol.MethodPluginReconfigure, b)
	check(p, false, true)
	check(configured(t, b), true, false)
	register(t, p, protocol.MethodPluginReconfigure, a)
	check(p, true, true)
	register(t, p, protocol.MethodPluginReconfigure, b)
	fetchAll()
	check(p, true, true)
	check(configured(t, b), true, true)
}

func TestExpandedStateFromSavedCodexCatalog(t *testing.T) {
	dir := t.TempDir()
	p := configured(t, "data-dir: "+dir+"\n")
	const count = 3000
	models := make([]catalog.Entry, count)
	for i := range models {
		id := fmt.Sprintf("m%04d", i)
		models[i] = catalog.Entry{Slug: id, DisplayName: id + strings.Repeat("a", 395), Visibility: "list"}
	}
	p.seen.remember(dir, models, time.Now())
	out := serve(t, configured(t, "data-dir: "+dir+"\n"), stateRequest())
	// A 4 MiB file limit cannot double as the budget for the expanded page.
	if len(out.Body) <= 4<<20 || len(out.Body) > 32<<20 {
		t.Fatalf("expanded state size = %d", len(out.Body))
	}
	var got fullState
	if err := json.Unmarshal(out.Body, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Models) != count || len(got.Antigravity.Models) != count || len(got.ClaudeCode.Models) != count ||
		got.Antigravity.ModelsSource != "codex" || got.ClaudeCode.ModelsSource != "codex" {
		t.Fatal("saved catalog did not populate all three sections")
	}
	for i, m := range models {
		if got.Models[i].DisplayName != m.DisplayName || got.Antigravity.Models[i].Label != m.DisplayName ||
			got.Antigravity.Models[i].DisplayName != m.DisplayName || got.ClaudeCode.Models[i].DisplayName != m.DisplayName {
			t.Fatalf("lost name at row %d", i)
		}
	}
}
