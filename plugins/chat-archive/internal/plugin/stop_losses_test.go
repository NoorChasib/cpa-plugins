package plugin_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/hooks"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/outbox"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/plugin/plugintest"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/protocol"
)

// TestShutdownSavesOutstandingStreamLoss: a stream that lost its header-init holds its loss in its
// entry (Entry.Losses) with no accumulator in the sequencer, so the capture drain has nothing to
// flush. When shutdown comes before its completion, the loss is counted before the drop counters are
// saved, and the next boot reports it. (Before, the saved counters omitted it.) Every value is
// synthetic.
func TestShutdownSavesOutstandingStreamLoss(t *testing.T) {
	h := plugintest.New(t, nil, "")
	p := h.Plugin
	e := p.Engine()
	const rid = "loss-at-shutdown"
	p.Hook(protocol.MethodRequestInterceptBefore, plugintest.BeforeAuth(rid, "claude", plugintest.ClaudeBody("synthetic"), nil, plugintest.Meta("/v1/messages")))
	// The header-init's refusal as the hooks record it (a full stream queue or sub-budget).
	e.With(rid, true, func(en *hooks.Entry) {
		en.StreamGen++
		en.Overflow, en.Stream = true, true
		en.Losses = append(en.Losses, hooks.StreamLoss{Gen: en.StreamGen, Pos: en.ChunksQueued, At: time.Now().UnixNano()})
	})
	p.Shutdown()
	if n := e.Stats.Dropped()["stream_overflow"]; n != 1 {
		t.Fatalf("stream_overflow %d after shutdown, want 1", n)
	}
	ob, err := outbox.Open(outbox.Options{Dir: filepath.Join(h.Dir, "data"), CapBytes: 1 << 30, Retention: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	defer ob.Close()
	boots, err := ob.BootCounters(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var saved uint64
	for _, b := range boots {
		saved += b.Dropped["stream_overflow"]
	}
	if saved != 1 {
		t.Fatalf("saved stream_overflow %d, want 1 (boots %d)", saved, len(boots))
	}
}
