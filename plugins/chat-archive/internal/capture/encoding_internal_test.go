package capture

// Begin-encoding counters (plugin 0.1.7): why a begin is a keyframe (PrefixMap.Choose) and the
// counters by reason. Every value is synthetic.

import (
	"fmt"
	"testing"
	"time"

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
	// The interval keyframe comes when the conversation's begin count (6 by now: 1 from Committed, then
	// one per Choose after it) reaches a multiple of prefixKeyframe.
	n := 0
	for {
		n++
		d := p.Choose(key, append(ids, idsN("f", 2)...), "", "", 0)
		if d.Keyframe == KeyframeInterval {
			break
		}
		if d.Keyframe != "" || n > prefixKeyframe {
			t.Fatalf("begin %d: %+v", n, d)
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
