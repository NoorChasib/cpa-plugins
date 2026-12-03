package plugin_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/hooks"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/outbox"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/plugin"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/plugin/plugintest"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/protocol"
)

// holdLoss records a lost header-init for rid on its entry, as the hooks record a refusal (a full
// stream queue or sub-budget): the loss waits in Entry.Losses, with no accumulator in the sequencer.
func holdLoss(p *plugin.Plugin, rid string) {
	p.Hook(protocol.MethodRequestInterceptBefore, plugintest.BeforeAuth(rid, "claude", plugintest.ClaudeBody("synthetic"), nil, plugintest.Meta("/v1/messages")))
	p.Engine().With(rid, true, func(en *hooks.Entry) {
		en.StreamGen++
		en.Overflow, en.Stream = true, true
		en.Losses = append(en.Losses, hooks.StreamLoss{Gen: en.StreamGen, Pos: en.ChunksQueued, At: time.Now().UnixNano()})
	})
}

// savedDropped sums a dropped counter over the boot records saved in the harness's outbox.
func savedDropped(t *testing.T, h *plugintest.Harness, name string) uint64 {
	t.Helper()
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
		saved += b.Dropped[name]
	}
	return saved
}

// TestShutdownSavesOutstandingStreamLoss: a stream that lost its header-init holds its loss in its
// entry (Entry.Losses) with no accumulator in the sequencer, so the capture drain has nothing to
// flush. When shutdown comes before its completion, the loss is counted before the drop counters are
// saved, and the next boot reports it. (Before, the saved counters omitted it.) Every value is
// synthetic.
func TestShutdownSavesOutstandingStreamLoss(t *testing.T) {
	h := plugintest.New(t, nil, "")
	p := h.Plugin
	holdLoss(p, "loss-at-shutdown")
	p.Shutdown()
	if n := p.Engine().Stats.Dropped()["stream_overflow"]; n != 1 {
		t.Fatalf("stream_overflow %d after shutdown, want 1", n)
	}
	if saved := savedDropped(t, h, "stream_overflow"); saved != 1 {
		t.Fatalf("saved stream_overflow %d, want 1", saved)
	}
}

// TestQuiesceSavesOutstandingStreamLoss: a version upgrade quiesces the instance (a draining stop),
// then shuts it down. The quiesce ends this instance's capture, so a held stream loss is counted before
// the quiesce saves the drop counters; by the shutdown the runtime is gone and the outbox closed.
// (Before, only a stop without drain counted it, so the upgrade path lost it uncounted.) Every value is
// synthetic.
func TestQuiesceSavesOutstandingStreamLoss(t *testing.T) {
	setStopDrain(t, 0)
	h := plugintest.New(t, nil, "")
	p := h.Plugin
	holdLoss(p, "loss-at-quiesce")
	p.Handle(protocol.MethodPluginQuiesce, nil)
	if n := p.Engine().Stats.Dropped()["stream_overflow"]; n != 1 {
		t.Fatalf("stream_overflow %d after the quiesce, want 1", n)
	}
	p.Shutdown()
	if saved := savedDropped(t, h, "stream_overflow"); saved != 1 {
		t.Fatalf("saved stream_overflow %d, want 1", saved)
	}
}
