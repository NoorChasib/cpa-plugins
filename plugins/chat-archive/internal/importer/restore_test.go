package importer

import (
	"bytes"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/importer/synth"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/canon"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/client/clienttest"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/wire"
)

type testTransport func(*http.Request) (*http.Response, error)

func (f testTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestRestoreWithdrawsCoverageDuringSweep(t *testing.T) {
	x := newH(t)
	x.enroll()
	x.coveredRollout()
	coverage, commits := 0, 0
	x.env.HTTPClient = &http.Client{Transport: testTransport(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case wire.PathSessionCoverage:
			coverage++
		case wire.PathCommit:
			commits++
			if commits == 1 {
				x.srv.SetCoverage("codex:"+gThread, wire.Coverage{})
				x.srv.SetEpoch(2)
			}
		}
		return http.DefaultTransport.RoundTrip(req)
	})}
	x.mustRun("--dry-run")
	if coverage != 0 || commits != 0 {
		t.Fatal("run preview requested coverage or committed records")
	}
	x.mustRun()
	if coverage != 2 || commits != 2 || x.meta().EpochSeen != 2 {
		t.Errorf("coverage calls=%d commits=%d epoch=%d", coverage, commits, x.meta().EpochSeen)
	}
	all := x.envelopes()
	if len(all) != 14 {
		t.Fatalf("restored archive received %d records", len(all))
	}
	for _, idx := range []int{4, 5, 8} {
		e := all[idx].Envelope
		rec := decodeRecord(t, e)
		hasPayload := false
		for _, item := range rec.Items {
			if item.P != nil && slices.Contains(e.Refs, *item.P) {
				_, _, hasPayload = x.srv.Piece(*item.P)
				if hasPayload {
					break
				}
			}
		}
		if rec.Mode != ModeFull || !hasPayload {
			t.Errorf("previously covered line %d: mode=%s refs=%d", e.Loc.LineOrdinal, rec.Mode, len(e.Refs))
		}
	}
	x.checkHW()
}

func TestReenrollAfterRestore(t *testing.T) {
	x := newH(t)
	x.enroll()
	x.write(x.mainFile(gProject, gSession), x.claude(gSession).UserText("retained locally"))
	x.mustRun()
	old := x.meta()
	// Same identity, new epoch, no surviving receipts.
	x.srv = clienttest.NewServer(clienttest.Options{ArchiveID: old.ArchiveID, Epoch: old.EpochSeen + 1})
	t.Cleanup(x.srv.Close)
	x.enroll()
	x.mustRun()
	if got := x.envelopes(); len(got) != 1 || got[0].Status != wire.StatusOK || got[0].Envelope.Loc.ScanGen != 1 {
		t.Fatalf("unchanged file after restore: %d deliveries, want one fresh scan", len(got))
	}
	x.checkHW()
}

func TestRequeuePreviewUsesCurrentCoverage(t *testing.T) {
	for _, tc := range []struct {
		name               string
		coveredAtRejection bool
		want               string
	}{
		{"still covered", true, "found=1 gone=0"},
		{"coverage gained", false, "found=0 gone=1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prepare := func() *h {
				x := newH(t)
				x.enroll()
				x.coveredRollout()
				if !tc.coveredAtRejection {
					x.srv.SetCoverage("codex:"+gThread, wire.Coverage{})
				}
				return x
			}
			probe := prepare()
			probe.mustRun()
			key := probe.envelopes()[4].Envelope.Key
			x := prepare()
			x.srv.RejectKey(key, wire.ReasonSchema)
			x.mustRun()
			x.srv.AcceptKey(key)
			x.srv.SetCoverage("codex:"+gThread, wire.Coverage{CPASeen: true, Responses: []string{"resp_b"}})
			n := len(x.envelopes())
			for _, preview := range []bool{true, false} {
				args := []string{"requeue", "--reason", "schema"}
				if preview {
					args = append(args, "--dry-run")
				}
				x.out.Reset()
				if rc := Main(args, x.env); rc != 0 || !strings.Contains(x.out.String(), tc.want) {
					t.Errorf("preview=%v rc=%d %q, want %s", preview, rc, x.out.String(), tc.want)
				}
				if preview {
					dead, err := x.state().deadRows("schema", "dead", 0)
					if err != nil || len(dead) != 1 || len(x.envelopes()) != n {
						t.Fatalf("preview changed dead rows or delivered records: %v", err)
					}
				}
			}
			if tc.coveredAtRejection {
				n++
			}
			if got := len(x.envelopes()); got != n {
				t.Errorf("deliveries=%d, want %d", got, n)
			}
		})
	}
}

func TestEpochMtimeResumesIncompleteCursors(t *testing.T) {
	for _, compressed := range []bool{false, true} {
		t.Run(strconv.FormatBool(compressed), func(t *testing.T) {
			x := newH(t)
			x.enroll()
			path := filepath.Join(x.codex(), zstRel)
			lines := zstLines(x.g)
			if compressed {
				path += zstSuffix
				x.writeRaw(path, zstBytes(t, lines...))
			} else {
				x.write(path, lines...)
			}
			setEpochMtime(t, path)
			x.mustRun("--max-bytes", "1")
			if n := len(x.envelopes()); n != 1 {
				t.Fatalf("first sweep sent %d records", n)
			}
			x.mustRun()
			if got := x.envelopes(); len(got) != len(lines) || got[1].Envelope.Loc.LineOrdinal != 2 || got[1].Envelope.Loc.ScanGen != 0 {
				t.Fatalf("resumed with %d total records, want unchanged generation and %d records", len(got), len(lines))
			}
			x.mustRun()
			if len(x.envelopes()) != len(lines) {
				t.Error("idle sweep resent records")
			}
			x.checkHW()
		})
	}
}

func setEpochMtime(t *testing.T, path string) {
	t.Helper()
	epoch := time.Unix(0, 0)
	if err := os.Chtimes(path, epoch, epoch); err != nil {
		t.Fatal(err)
	}
}

func TestEpochMtimeRetriesOnlyUnacknowledgedWholeFiles(t *testing.T) {
	x := newH(t)
	x.enroll()
	path := filepath.Join(x.projects(), gProject, gSession, "tool-results", "out.txt")
	x.writeRaw(path, []byte("synthetic output"))
	setEpochMtime(t, path)
	// Interrupt the first commit. Its cursor has the file's size but no receipt.
	x.srv.FailNext("POST "+wire.PathCommit, http.StatusForbidden, 0)
	if x.run() == 0 {
		t.Fatal("refused commit succeeded")
	}
	x.now = x.now.Add(2 * authBackoff)
	x.mustRun()
	if got := x.envelopes(); len(got) != 1 || got[0].Status != wire.StatusOK {
		t.Fatalf("retry delivered %d records", len(got))
	}
	before, err := x.state().cursors()
	if err != nil {
		t.Fatal(err)
	}
	x.mustRun()
	after, err := x.state().cursors()
	if err != nil || len(before) != 1 || !maps.Equal(before, after) || len(x.envelopes()) != 1 {
		t.Fatalf("idle sweep changed whole-file cursor or sent records: %v", err)
	}
	x.checkHW()
}

func TestBacklogIncludesReplacedWholeFile(t *testing.T) {
	x := newH(t)
	x.enroll()
	path := filepath.Join(x.projects(), gProject, gSession, "tool-results", "out.txt")
	x.writeRaw(path, []byte("first"))
	x.mustRun()
	x.writeRaw(path+".tmp", []byte("other"))
	if err := os.Rename(path+".tmp", path); err != nil {
		t.Fatal(err)
	}
	if line := x.statusLine("cursors:"); !strings.Contains(line, "1 of 1 discovered files with new bytes, backlog 5 bytes") {
		t.Errorf("status %q", line)
	}
	r, err := x.env.newRunner(runOpts{})
	if err != nil {
		t.Fatal(err)
	}
	defer r.close()
	if err := r.start(); err != nil {
		t.Fatal(err)
	}
	r.files, err = discover(r.cfg.Roots)
	if err != nil {
		t.Fatal(err)
	}
	if got := r.heartbeat("partial", nil).Importer.BacklogBytes; got != 5 {
		t.Errorf("heartbeat backlog=%d, want 5", got)
	}
	x.mustRun()
	if got := x.envelopes(); len(got) != 2 || got[1].Envelope.Loc.ScanGen != 1 || got[0].Envelope.Key == got[1].Envelope.Key {
		t.Fatal("replacement was not archived")
	}
}

func TestProgressHeartbeatAuthStopsRequests(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusServiceUnavailable} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			x := newH(t)
			x.enroll()
			x.write(x.mainFile(gProject, gSession), x.claude(gSession).UserText("one"), x.claude(gSession).UserText("two"))
			x.env.Now = func() time.Time { x.now = x.now.Add(runHeartbeatEvery); return x.now }
			x.srv.FailNext("POST "+wire.PathHeartbeat, status, 0)
			failed := false
			var after []string
			x.env.HTTPClient = &http.Client{Transport: testTransport(func(req *http.Request) (*http.Response, error) {
				if failed {
					after = append(after, req.URL.Path)
				}
				resp, err := http.DefaultTransport.RoundTrip(req)
				if err == nil && req.URL.Path == wire.PathHeartbeat && resp.StatusCode == status {
					failed = true
				}
				return resp, err
			})}
			rc := x.run()
			m := x.meta()
			if !failed {
				t.Fatal("did not exercise a failed progress heartbeat")
			}
			if status == http.StatusServiceUnavailable {
				if rc != 0 || m.LastRunState != "ok" || len(x.envelopes()) != 2 {
					t.Fatal("transient heartbeat interrupted upload")
				}
				return
			}
			if rc == 0 || len(after) > 0 || m.AuthBackoffUntil <= x.now.Unix() || m.LastRunState != "partial" || !strings.Contains(m.Faults, "auth_failed") {
				t.Fatalf("rc=%d requests after refusal=%v backoff=%d state=%q faults=%s", rc, after, m.AuthBackoffUntil, m.LastRunState, m.Faults)
			}
		})
	}
}

func TestCodexVolatileOnlyReplayKeepsIdentity(t *testing.T) {
	x := newH(t)
	x.enroll()
	cx := &synth.Codex{G: x.g, ThreadID: gThread, Session: gThread}
	image := `{"timestamp":"2026-10-02T01:02:03Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_image","image_url":"https://image.invalid/x","cache_control":{"type":"ephemeral"}}]}}`
	lines := []string{cx.SessionMeta("cliproxyapi", "", 0), image, cx.AssistantMessage("answer"), cx.TokenUsage("resp_image")}
	x.write(filepath.Join(x.codex(), zstRel), lines...)
	x.mustRun()
	first := x.requireRollout(4)[1].Envelope
	rec := decodeRecord(t, first)
	if rec.Mode != ModeFull || len(rec.Items) != 2 || len(rec.Items[1].V) == 0 || rec.Items[1].P != nil {
		t.Fatal("fixture lacks volatile-only input")
	}
	x.srv.SetCoverage("codex:"+gThread, wire.Coverage{CPASeen: true, Responses: []string{"resp_image"}})
	x.write(filepath.Join(x.codex(), "2026/10/02/rollout-other.jsonl"), lines...)
	x.mustRun()
	got := x.envelopes()
	if len(got) != 8 {
		t.Fatalf("deliveries=%d", len(got))
	}
	replay := got[5]
	if replay.Status != wire.StatusDuplicate || replay.Envelope.Key != first.Key || !bytes.Equal(replay.Envelope.Body, first.Body) || replay.Envelope.Loc.FileKey == first.Loc.FileKey {
		t.Errorf("image replay status=%s, same body=%v", replay.Status, bytes.Equal(replay.Envelope.Body, first.Body))
	}
	if rec := decodeRecord(t, got[6].Envelope); rec.Mode != ModeMetadata || len(got[6].Envelope.Refs) != 0 {
		t.Error("covered text retained its payload")
	}
	x.checkHW()

	// An older covered writer could have stored a different body under
	// this same key. The wire protocol retains that first body. Replaying
	// it must not create a second identity or block the next receipt.
	legacy := newH(t)
	legacy.enroll()
	r, err := legacy.env.newRunner(runOpts{})
	if err != nil {
		t.Fatal(err)
	}
	defer r.close()
	rec.Mode, rec.Items[1].V = ModeMetadata, nil
	old := first
	old.OutboxID = strings.Repeat("a", 32)
	old.Seq = 1
	if old.Body, err = canon.Marshal(rec); err != nil {
		t.Fatal(err)
	}
	raw, err := canon.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	result, err := r.cl.Commit(t.Context(), r.meta.EpochSeen, r.meta.ArchiveID, nil, [][]byte{raw}, nil)
	if err != nil || len(result.Results) != 1 || result.Results[0].Status != wire.StatusOK {
		t.Fatalf("legacy receipt: %+v, %v", result.Results, err)
	}
	legacy.write(filepath.Join(legacy.codex(), zstRel), lines...)
	legacy.mustRun()
	if arrivals := legacy.envelopes(); len(arrivals) != 5 || arrivals[2].Envelope.Key != first.Key || arrivals[2].Status != wire.StatusConflict {
		t.Error("legacy body resolution changed")
	}
	legacy.checkHW()
}
