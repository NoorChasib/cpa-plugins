package capture

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/hooks"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/protocol"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/safego"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/canon"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/fingerprint"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/mask"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/wire"
)

func TestMaskerSwapKeepsSplitAndCommitConsistent(t *testing.T) {
	const value = "synthetic-inline-name-for-masker-update"
	for _, rev := range []uint32{0, 2} {
		t.Run(fmt.Sprint(rev), func(t *testing.T) {
			rt, _ := queueRuntime(t, 1)
			in := []byte(`{"messages":[{"role":"user","name":"` + value + `","content":"one"}]}`)
			out := []byte(`{"choices":[{"message":{"role":"assistant","name":"` + value + `","content":"two"}}]}`)
			split := func(data []byte, response bool) splitResult {
				t.Helper()
				sr, err := rt.split(t.Context(), canon.Input{Format: canon.FormatOpenAIChat, Body: data}, 1<<20, response)
				if err != nil || sr.sp == nil || len(sr.sp.Items) != 2 || !strings.Contains(string(sr.sp.Items[0].M), value) {
					t.Fatalf("split fixture: %v", err)
				}
				return sr
			}
			request, reply := split(in, false), split(out, true)
			next, err := mask.New(mask.Config{ExactFPs: [][32]byte{fingerprint.ExactFP(value)}, ExactRev: rev})
			if err != nil {
				t.Fatal(err)
			}
			rt.opts.Masker.Set(next, rev)
			begin, c, err := rt.buildBegin(&hooks.Begin{Req: protocol.BeforeAuth{RequestID: "swap", SourceFormat: "openai", Body: in}}, request, nil, wire.ArchiveHints{})
			if err != nil {
				t.Fatal(err)
			}
			resp, rc, _, err := rt.buildResponse(&hooks.Response{RequestID: "swap", SourceFormat: "openai", Body: out}, reply)
			if err != nil {
				t.Fatal(err)
			}
			check := func(body []byte, revision uint32, ids []wire.Hash) {
				t.Helper()
				var v struct {
					Body wire.Body `json:"body"`
				}
				if err := json.Unmarshal(body, &v); err != nil {
					t.Fatal(err)
				}
				actual := canon.ItemIDs(v.Body.Items)
				if revision != 0 || v.Body.ListSHA != canon.ListSHA(actual) || !slices.Equal(actual, ids) {
					t.Errorf("split and serialized IDs diverged, rev=%d", revision)
				}
			}
			check(begin.Body, begin.ExactRev, c.ids)
			check(resp.Body, resp.ExactRev, rc.ids)
		})
	}
}

func TestPrefixReleasesDeadRecords(t *testing.T) {
	p := NewPrefixMap()
	key := wire.Hash{1}
	for _, id := range []string{"first", "second", "last"} {
		p.Committed(key, id, idsN(id, 2), 0)
	}
	c := p.convs[key]
	p.Dead("second")
	if len(c.recs) != 2 || c.recs[:3][2] != nil {
		t.Error("removed middle record retained at slice tail")
	}
	p.Dead("first")
	p.Dead("last")
	if c.recs[:1][0] != nil || len(p.convs) != 0 || p.lru.Len() != 0 || len(p.byBegin) != 0 || p.Bytes() != 0 {
		t.Error("last dead record still reachable or charged")
	}
}

func TestPrefixBoundsResponseAndEmptyConversations(t *testing.T) {
	p := NewPrefixMap()
	key := wire.Hash{1}
	p.Committed(key, "first", make([]wire.Hash, (32<<20)/32), 0)
	p.ResponseCommitted("first", "response", 0, []wire.Hash{{1}}, "socket", "response")
	if p.Bytes() > 32<<20 || len(p.byBegin) != 0 || len(p.byResp) != 0 || len(p.byRKey) != 0 || len(p.convs) != 0 {
		t.Errorf("response exceeded the ID budget or retained evicted indexes: %d bytes", p.Bytes())
	}
	p = NewPrefixMap()
	m, err := mask.New(mask.Config{})
	if err != nil {
		t.Fatal(err)
	}
	format := canon.FormatMediaPrefix + "images"
	begin, err := canon.SplitRequest(t.Context(), canon.Input{Format: format, Body: []byte(`{"prompt":"synthetic image"}`)}, canon.Options{Masker: m})
	if err != nil || len(begin.Items) != 0 || begin.Skeleton == nil {
		t.Fatalf("image request split: %v", err)
	}
	reply, err := canon.SplitResponse(t.Context(), canon.Input{Format: format, Body: []byte(`{"data":[]}`)}, canon.Options{Masker: m})
	if err != nil || len(reply.Items) != 0 || reply.Skeleton == nil {
		t.Fatalf("image response split: %v", err)
	}
	for i := range 16385 {
		id := fmt.Sprint(i)
		key = ConvKey("caller", "image", "session-"+id, nil, nil)
		p.Committed(key, "begin-"+id, canon.ItemIDs(begin.Items), 0)
		p.ResponseCommitted("begin-"+id, "reply-"+id, 0, canon.ItemIDs(reply.Items), "", "")
	}
	if len(p.convs) > 16384 || len(p.byBegin) > 16384 || len(p.byRKey) > 16384 || p.byBegin["begin-0"] != nil || p.lru.Len() != len(p.convs) {
		t.Errorf("empty conversations retained=%d", len(p.convs))
	}
	// An empty input can still gain a real native response.
	p.Committed(key, "native", nil, 0)
	p.ResponseCommitted("native", "reply", 0, []wire.Hash{{2}}, "ws", "resp")
	p.Acked("native")
	p.Acked("reply")
	if d := p.Choose(key, []wire.Hash{{3}}, "ws", "resp", 0); d.Base == nil || d.Base.Kept != 1 || d.From != 0 {
		t.Fatal("lost native turn after empty begin")
	}
}

func TestHeadAgeDuringGroupLinger(t *testing.T) {
	old := groupLinger
	groupLinger = time.Hour
	t.Cleanup(func() { groupLinger = old })
	rec := newGroupRecorder()
	close(rec.gate)
	rt, e := queueRuntime(t, 1)
	rt.obWrite = rec.write
	if !queueEnv(rt, metaEnv(1)) {
		t.Fatal("no admission")
	}
	at := rt.q.headAt()
	safego.Loop(rt.writerCtx, &rt.writerWG, "writer", e.Stats.Panic, rt.writer)
	t.Cleanup(func() { rt.StopBy(time.Now().Add(2 * time.Second)) })
	waitUntil(t, "group popped", 2*time.Second, func() bool { return rt.q.n.Load() == 0 })
	if age := rt.HeadAge(time.Unix(0, at).Add(time.Second)); age != time.Second || rec.calls.Load() != 0 {
		t.Fatalf("age while grouping=%v writes=%d", age, rec.calls.Load())
	}
	rt.writerEnd()
	rt.writerWG.Wait()
	if age := rt.HeadAge(time.Now()); age != 0 || rec.calls.Load() != 1 {
		t.Fatalf("after flush age=%v writes=%d", age, rec.calls.Load())
	}
}

func TestRemaskOnlyRewritesWireReferences(t *testing.T) {
	old, next := wire.Hash{1}, wire.Hash{2}
	h := old.String()
	for _, tc := range []struct {
		kind wire.Kind
		data string
		n    int
	}{
		{wire.KindExchangeBegin, `{"body":{"skeleton":"H","tools":"H","system":[{"p":"H"}],"items":[{"p":"H","f":{"unrelated":"H"}}]},"request_id":"H"}`, 4},
		{wire.KindExchangeResponse, `{"body":{"items":[{"p":"H","m":{"name":"H"}}]},"headers":[{"sha256":"H"}]}`, 1},
		{wire.KindUsage, `{"failure_body":"H","response_headers":[{"sha256":"H"}]}`, 1},
		{wire.KindImportRecord, `{"extra":"H","items":[{"p":"H"}],"frame":{"p":"H"}}`, 2},
		{wire.KindImportFile, `{"content":"H","file_key":"H"}`, 1},
	} {
		in := strings.ReplaceAll(tc.data, "H", h)
		got, err := rewriteReferences(tc.kind, []byte(in), map[wire.Hash]wire.Hash{old: next})
		if err != nil || strings.Count(string(got), next.String()) != tc.n || strings.Count(string(got), h) != strings.Count(in, h)-tc.n {
			t.Errorf("%s changed unexpected digests: %s, %v", tc.kind, got, err)
		}
	}
}

func TestCaptureMalformedFormKeepsOpaqueText(t *testing.T) {
	rt, e := queueRuntime(t, 1)
	e.SetConfig(&hooks.Config{Configured: true, Capture: "full", MaxRPC: 8 << 20})
	e.Start()
	payload := []byte("--actual\r\nContent-Disposition: form-data; name=\"prompt\"\r\n\r\nsynthetic prompt\r\n--actual--\r\n")
	e.BeforeAuth(rawJSON(map[string]any{"RequestID": "wrong-boundary", "SourceFormat": "openai-image", "Body": payload, "Headers": map[string][]string{"Content-Type": {"multipart/form-data; boundary=declared"}}}))
	if len(e.Handoff) != 1 {
		t.Fatal("image hook did not hand off the body")
	}
	rt.doBegin((<-e.Handoff).Begin)
	w := takeWrite(t, rt)
	defer rt.finished(w)
	var begin wire.ExchangeBegin
	if err := json.Unmarshal(w.env.Body, &begin); err != nil || begin.Body.Format != canon.FormatOpaque || len(w.env.Pieces) != 1 || string(w.env.Pieces[0].Bytes) != string(payload) {
		t.Fatalf("malformed form lost on capture: format=%s pieces=%d err=%v", begin.Body.Format, len(w.env.Pieces), err)
	}
}
