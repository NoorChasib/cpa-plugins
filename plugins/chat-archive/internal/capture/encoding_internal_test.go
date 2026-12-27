package capture

// Begin-encoding counters (plugin 0.1.7): why a begin is a keyframe (PrefixMap.Choose) and the
// counters by reason. Every value is synthetic.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/hooks"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/outbox"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/protocol"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/canon"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/wire"
)

func idsN(tag string, n int) []wire.Hash {
	out := make([]wire.Hash, n)
	for i := range out {
		copy(out[i][:], fmt.Sprintf("%s-%04d", tag, i))
	}
	return out
}

// TestKeyframeReasons: Choose names why a begin is a keyframe: a conversation it has never seen or
// with nothing acked yet (no_base), every prefixKeyframe-th begin (interval), a prefix that covers
// under half of the items (short_prefix), and a dropped.* change since the base was built (dropped).
// A begin that names a base has no reason.
func TestKeyframeReasons(t *testing.T) {
	p := NewPrefixMap()
	var key wire.Hash
	copy(key[:], "conversation")
	ids := idsN("a", 10)
	if d := p.Choose(key, ids, "", "", 0); d.Keyframe != KeyframeNoBase || d.Base != nil {
		t.Fatalf("first begin: %+v", d)
	}
	p.Committed(key, "ex/k1/begin/0", ids, 0)
	if d := p.Choose(key, append(ids, idsN("b", 2)...), "", "", 0); d.Keyframe != KeyframeNoBase || d.Base != nil {
		t.Fatalf("begin before the base's ack: %+v", d)
	}
	p.Acked("ex/k1/begin/0")
	if d := p.Choose(key, append(ids, idsN("b", 2)...), "", "", 0); d.Keyframe != "" || d.Base == nil || d.Base.Key != "ex/k1/begin/0" {
		t.Fatalf("begin with an acked base: %+v", d)
	}
	if d := p.Choose(key, idsN("c", 10), "", "", 0); d.Keyframe != KeyframeShortPrefix {
		t.Fatalf("no shared prefix: %+v", d)
	}
	if d := p.Choose(key, append(ids[:4:4], idsN("d", 6)...), "", "", 0); d.Keyframe != KeyframeShortPrefix {
		t.Fatalf("prefix under half: %+v", d)
	}
	if d := p.Choose(key, append(ids, idsN("e", 2)...), "", "", 1); d.Keyframe != KeyframeDropped || d.Base != nil {
		t.Fatalf("drop since the base: %+v", d)
	}
	// The first committed begin counts as one. The next two interval
	// keyframes follow 32 and 64 further choices, with deltas in between.
	p = NewPrefixMap()
	p.Committed(key, "ex/interval/begin/0", ids, 0)
	p.Acked("ex/interval/begin/0")
	for begin := 2; begin <= 65; begin++ {
		d := p.Choose(key, append(ids, idsN("f", 2)...), "", "", 0)
		if begin == 33 || begin == 65 {
			if d.Keyframe != KeyframeInterval || d.Base != nil {
				t.Fatalf("missing interval keyframe at begin %d", begin)
			}
		} else if d.Keyframe != "" || d.Base == nil || d.Base.Key != "ex/interval/begin/0" {
			t.Fatalf("expected ordinary delta at begin %d", begin)
		}
	}
}

// TestBeginEncodingCounted: each begin with a body counts its encoding: a new conversation's first
// begin is a no_base keyframe, the next one after the ack is a delta, and one after a drop is a
// dropped keyframe.
func TestBeginEncodingCounted(t *testing.T) {
	r := newRig(t, rigOpts{})
	begin := func(rid string) wire.ExchangeBegin {
		t.Helper()
		k := wire.ExchangeBeginKey(rid, 0)
		r.ba(rid, "turn")
		g := r.waitKeys(k)
		waitUntil(t, rid+" recorded", 5*time.Second, func() bool {
			r.rt.prefix.mu.Lock()
			defer r.rt.prefix.mu.Unlock()
			return r.rt.prefix.byBegin[k] != nil
		})
		r.rt.prefix.Acked(k)
		return g.begin[k]
	}
	want := func(step string, delta, noBase, dropped uint64) {
		t.Helper()
		if r.counter("begin_delta") != delta || r.counter("begin_keyframe.no_base") != noBase ||
			r.counter("begin_keyframe.dropped") != dropped || r.counter("begin_keyframe.interval") != 0 ||
			r.counter("begin_keyframe.short_prefix") != 0 {
			t.Fatalf("%s: counters %v", step, r.e.Stats.Other())
		}
	}
	if b := begin("rid-enc-1"); b.Body.Base != nil {
		t.Fatalf("first begin has a base")
	}
	want("first", 0, 1, 0)
	if b := begin("rid-enc-2"); b.Body.Base == nil {
		t.Fatalf("second begin has no base")
	}
	want("second", 1, 1, 0)
	r.e.Stats.Drop("parse_error")
	if b := begin("rid-enc-3"); b.Body.Base != nil {
		t.Fatalf("begin after a drop has a base")
	}
	want("after a drop", 1, 1, 1)
}

// The archive classifies pieces on the transmitted suffix, before it
// expands a delta. A new text hash must still carry its message role.
func TestDeltaRetainsMessageForChangedText(t *testing.T) {
	for _, tc := range []struct {
		role, text string
		want       canon.Role
	}{
		{"developer", "new instruction", canon.RoleSystem},
		{"system", "revised system text", canon.RoleSystem},
		{"user", canon.ReminderPrefix + "updated", canon.RoleReminder},
	} {
		t.Run(tc.role, func(t *testing.T) {
			rt, _ := queueRuntime(t, 1)
			build := func(id, text string) (outbox.NewEnvelope, *beginCommit, *canon.Split) {
				t.Helper()
				data := []byte(fmt.Sprintf(`{"messages":[{"role":"user","content":"earlier"},{"role":%q,"content":%q}]}`, tc.role, text))
				b := &hooks.Begin{Req: protocol.BeforeAuth{RequestID: id, SourceFormat: "openai", Body: data, Headers: http.Header{"Session-Id": {"synthetic"}}}, ObservedAt: time.Unix(1, 0)}
				sr, err := rt.split(t.Context(), canon.Input{Format: canon.FormatOpenAIChat, Body: data}, 1<<20, false)
				if err != nil || sr.sp == nil {
					t.Fatalf("split: %s, %v", sr.dropped, err)
				}
				env, c, err := rt.buildBegin(b, sr, nil, wire.ArchiveHints{})
				if err != nil || c == nil {
					t.Fatalf("build: %v", err)
				}
				return env, c, sr.sp
			}
			_, base, _ := build("first", "old text")
			rt.beginCommitted(base)(true)
			rt.prefix.Acked(base.key)
			env, c, sp := build("second", tc.text)
			var delta wire.ExchangeBegin
			if err := json.Unmarshal(env.Body, &delta); err != nil {
				t.Fatal(err)
			}
			if delta.Body.Base == nil || delta.Body.Base.Key != base.key {
				t.Fatal("did not exercise an acknowledged delta")
			}
			if len(sp.Items) != 4 || sp.Items[3].P == nil {
				t.Fatal("expected two framed messages")
			}
			hash := *sp.Items[3].P
			head := func(h wire.Hash) ([]byte, bool) { return []byte(tc.text), h == hash }
			full := delta
			full.Body = sp.Body()
			for name, body := range map[string][]byte{"full": rawJSON(full), "delta": env.Body} {
				roles, err := canon.PieceRoles(wire.KindExchangeBegin, body, nil, head)
				if err != nil || roles[hash] != tc.want {
					t.Errorf("%s role=%q err=%v, want %q", name, roles[hash], err, tc.want)
				}
			}
			got := append(slices.Clone(base.ids[:delta.Body.Base.Kept]), canon.ItemIDs(delta.Body.Items)...)
			if !slices.Equal(got, c.ids) || delta.Body.ListSHA != canon.ListSHA(got) || !slices.Contains(env.Refs, hash) {
				t.Fatal("delta expansion or refs changed")
			}
		})
	}
}
