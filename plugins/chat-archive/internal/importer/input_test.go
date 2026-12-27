package importer

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/wire"
)

func TestOversizedWorkflowDoesNotHideSeparateScript(t *testing.T) {
	x := newH(t)
	lim := wire.DefaultLimits
	lim.TextPiece, lim.Attachment = 1024, 1024
	x.enrollWithLimits(lim)
	root := filepath.Join(x.projects(), gProject, gSession, "workflows")
	for _, name := range []string{"large", "small"} {
		script := "// " + name + " script"
		padding := ""
		if name == "large" {
			padding = strings.Repeat("x", 4096)
		}
		x.writeRaw(filepath.Join(root, "wf_"+name+".json"), jsonLine(t, M{"script": script, "pad": padding}))
		x.writeRaw(filepath.Join(root, "scripts", name+".js"), []byte(script))
	}
	x.mustRun()
	var paths []string
	for _, r := range x.envelopes() {
		if r.Status == wire.StatusOK {
			paths = append(paths, filepath.Base(r.Envelope.Loc.FileKey))
		}
	}
	slices.Sort(paths)
	if !slices.Equal(paths, []string{"large.js", "wf_small.json"}) {
		t.Fatalf("imported files %v", paths)
	}
	if tombs := x.srv.Tombstones(x.sourceID); len(tombs) != 1 || tombs[0].Reason != wire.TombRejectedTooLarge {
		t.Fatalf("oversized run tombstones %d", len(tombs))
	}
	x.checkHW()
}

func TestMemoRefusesSingleOverBudgetValue(t *testing.T) {
	m := newMemo()
	small, big := wire.Hash{1}, wire.Hash{2}
	m.Add(small, "retained", nil)
	s := strings.Repeat("x", (64<<20)+1)
	m.Add(big, s, nil)
	if _, _, ok := m.Get(big); ok {
		t.Error("oversized value retained")
	}
	if v, _, ok := m.Get(small); !ok || v != "retained" {
		t.Error("oversized value evicted the memo")
	}
	m.Add(big, s[:64<<20], nil)
	if v, _, ok := m.Get(big); !ok || len(v) != 64<<20 || m.bytes != 64<<20 {
		t.Errorf("exact boundary: hit=%v bytes=%d", ok, m.bytes)
	}
}

func TestDryRunExcludesUnreadableInputs(t *testing.T) {
	x := newH(t)
	x.enroll()
	zpath := filepath.Join(x.codex(), zstRel+zstSuffix)
	compressed := zstBytes(t, zstLines(x.g)...)
	x.writeRaw(zpath, compressed[:len(compressed)/2])
	valid := &dryInput{size: gateSmallBytes + 1}
	inputs := []*dryInput{valid}
	for _, ref := range []fileRef{
		{Path: filepath.Join(x.home, "vanished"), Whole: true},
		{Path: x.home, Whole: true},
		{Path: zpath, Zstd: true, Role: RoleCodexRollout},
	} {
		in := &dryInput{ref: ref, size: gateSmallBytes}
		in.err = dryInputRun(testBuilder(t), in) != nil
		if !in.err {
			t.Errorf("unreadable input counted as a success: whole=%v zstd=%v", ref.Whole, ref.Zstd)
		}
		inputs = append(inputs, in)
	}
	if small, _ := gateInputs(inputs); small != valid {
		t.Error("an unreadable input won the timing gate")
	}
	x.out.Reset()
	if err := x.env.maskDryRun(dryRunOpts{}); err != nil {
		t.Fatal(err)
	}
	out := x.out.String()
	if !strings.Contains(out, "excluded from the gate): 1") || strings.Contains(out, x.home) || strings.Contains(out, "rollout-2026") {
		t.Error("failed count missing or raw path disclosed")
	}
	if !strings.Contains(out, "at the worst real density: unmeasured") {
		t.Error("missing density reported as a measurement")
	}
}

func TestWholeJSONVisitor(t *testing.T) {
	for _, role := range []string{FileWorkflowRun, FileAgentMeta} {
		f := fileRef{Path: filepath.Join(t.TempDir(), "input.json"), Role: role, Whole: true}
		for _, data := range []string{`{"name":"alpha","nested":[{"key":"beta"}]}`, `{
  "name": "alpha",
  "nested": [
    {"key": "beta"}
  ]
}`} {
			if err := os.WriteFile(f.Path, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			var got []string
			forEachString(f, func(s string) { got = append(got, s) })
			slices.Sort(got)
			if !slices.Equal(got, []string{"alpha", "beta", "key", "name", "nested"}) {
				t.Errorf("%s visited %q", role, got)
			}
		}
	}
}

func TestReviewSpansIgnoreLiteralsAndKeepUnicode(t *testing.T) {
	const literal = "[masked:r]"
	if got := reviewSpans(literal+" then original", literal+" then "+literal, "r"); !slices.Equal(got, []string{`"[masked:r] then " [["original"]] ""`}) {
		t.Errorf("literal placeholder sampled: %q", got)
	}
	side := strings.Repeat("界", 45)
	want := "\"" + side[:40*3] + "\" [[\"original\"]] \"" + side[:40*3] + "\""
	if got := reviewSpans(side+"original"+side, side+literal+side, "r"); !slices.Equal(got, []string{want}) {
		t.Errorf("split unicode context: %q", got)
	}
}

func TestStatusDoesNotHideTombstoneQueryError(t *testing.T) {
	x := newH(t)
	x.enroll()
	if _, err := x.state().db.Exec("ALTER TABLE tombstones RENAME COLUMN state TO missing"); err != nil {
		t.Fatal(err)
	}
	x.out.Reset()
	if rc := Main([]string{"status"}, x.env); rc == 0 || strings.Contains(x.out.String(), "tombstones pending: 0") {
		t.Fatalf("unreadable tombstones reported as zero: rc=%d", rc)
	}
}

func TestReportingDistinguishesInaccessibleStateFromMissing(t *testing.T) {
	x := newH(t)
	p := pathsFor(x.home)
	queries := [][]string{{"status"}, {"dead", "list"}}
	for _, args := range queries {
		if rc := Main(args, x.env); rc != 0 {
			t.Fatalf("missing state %v rc=%d", args, rc)
		}
	}
	if err := os.MkdirAll(filepath.Dir(p.StateDB), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(p.StateDB, p.StateDB); err != nil {
		t.Fatal(err)
	}
	for _, args := range queries {
		x.out.Reset()
		x.errb.Reset()
		rc := Main(args, x.env)
		if rc != 1 || strings.Contains(x.out.String(), "state: none") || strings.Contains(x.out.String(), "no dead letters") || strings.Contains(x.errb.String(), x.home) {
			t.Errorf("inaccessible state %v rc=%d, misleading or unsafe report", args, rc)
		}
	}
}

func TestStatusReportsUnavailableRoot(t *testing.T) {
	x := newH(t)
	x.enroll()
	if err := os.MkdirAll(x.projects(), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(x.projects(), 0111); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(x.projects(), 0700) })
	if _, err := os.ReadDir(x.projects()); err == nil {
		t.Skip("test process can list a mode 0111 directory")
	}
	x.out.Reset()
	if rc := Main([]string{"status"}, x.env); rc != 1 || strings.Contains(x.out.String(), "backlog 0 bytes") || strings.Contains(x.errb.String(), x.home) {
		t.Errorf("unlistable root rc=%d, misleading or unsafe report", rc)
	}
}
