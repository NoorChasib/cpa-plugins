package capture

// Every budget returns to 0 through the whole pipeline under concurrency (plugin 0.1.7): hooks on
// many goroutines, the sequencer, two workers and the writer, with a write that is slow and then
// stalls until the stop, and a metadata budget small enough that every tier refuses. Run under -race
// (make test-race) it also checks the queue's and the budgets' synchronization. Every value is
// synthetic.

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/hooks"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/outbox"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/protocol"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/safego"
)

func TestBudgetsReturnUnderConcurrency(t *testing.T) {
	for _, capture := range []string{"full", "metadata"} {
		t.Run(capture, func(t *testing.T) {
			rt, e := queueRuntime(t, 2)
			e.Metadata = hooks.NewMetaBudget(192 << 10)
			var writes atomic.Int32
			var stalled atomic.Bool
			rt.obWrite = func(ctx context.Context, envs []outbox.NewEnvelope) (outbox.WriteResult, error) {
				if writes.Add(1) > 3 {
					stalled.Store(true)
					<-ctx.Done() // stalled until the stop's cut
					return outbox.WriteResult{}, ctx.Err()
				}
				time.Sleep(5 * time.Millisecond)
				return rt.opts.Outbox.Write(ctx, envs)
			}
			e.SetConfig(&hooks.Config{Configured: true, Capture: capture, MaxRPC: protocol.MaxRPCDefault})
			e.Start()
			for i := 0; i < 2; i++ {
				safego.Loop(rt.runCtx, &rt.wg, "worker", e.Stats.Panic, rt.worker)
			}
			safego.Loop(rt.seqCtx, &rt.seqWG, "stream", e.Stats.Panic, rt.sequencer)
			safego.Loop(rt.writerCtx, &rt.writerWG, "writer", e.Stats.Panic, rt.writer)

			const goroutines, exchanges = 8, 60
			var wg sync.WaitGroup
			for g := 0; g < goroutines; g++ {
				wg.Add(1)
				go func(g int) {
					defer wg.Done()
					for i := 0; i < exchanges; i++ {
						rid := fmt.Sprintf("conc-%d-%d", g, i)
						text := synthText(int64(g*exchanges+i), 2048)
						e.BeforeAuth(rawJSON(map[string]any{"RequestID": rid, "SourceFormat": "claude", "Model": "model-x", "RequestedModel": "model-x",
							"Body": []byte(`{"model":"model-x","max_tokens":1,"messages":[{"role":"user","content":"` + text + `"}]}`), "Metadata": rigMeta}))
						e.AfterAuth(rawJSON(map[string]any{"RequestID": rid, "Model": "model-x", "Metadata": rigMeta}))
						if i%2 == 0 {
							for j, ev := range []string{"", evCreated("resp_" + rid), evItem(text[:512]), evDone("resp_" + rid)} {
								m := map[string]any{"RequestID": rid, "SourceFormat": "openai-response", "Model": "model-x", "RequestedModel": "model-x",
									"ChunkIndex": j - 1, "Metadata": rigMeta}
								if j == 0 {
									m["ResponseHeaders"] = map[string][]string{"Content-Type": {"text/event-stream"}}
								} else {
									m["Body"] = []byte(ev)
								}
								e.StreamChunk(rawJSON(m))
							}
						} else {
							e.Response(rawJSON(map[string]any{"RequestID": rid, "SourceFormat": "claude", "Model": "model-x", "RequestedModel": "model-x",
								"StatusCode": 200, "Body": []byte(`{"id":"msg","type":"message","role":"assistant","content":[{"type":"text","text":"` + text[:512] + `"}]}`),
								"Metadata": rigMeta}))
						}
						e.UsageHook(rawJSON(map[string]any{"RequestID": rid, "Provider": "claude", "Model": "model-x",
							"Failure": map[string]any{"Body": strings.Repeat("f", 256)}}))
						e.Complete(rawJSON(map[string]any{"RequestID": rid, "Model": "model-x", "RequestedModel": "model-x", "Outcome": "succeeded",
							"StatusCode": 200, "Metadata": rigMeta}))
					}
				}(g)
			}
			wg.Wait()
			waitUntil(t, "the writer stalled", 20*time.Second, stalled.Load)
			e.BeginStop()
			rt.StopBy(time.Now().Add(3 * time.Second))
			e.Stopped()
			d := nonZero(e.Stats.Dropped())
			t.Logf("%s: writes %d, dropped %v, metadata peak %d of %d, by kind %v", capture, writes.Load(), d, e.Metadata.Peak(), e.Metadata.Cap(), nonZero(e.Stats.Other()))
			if e.Metadata.Peak() > e.Metadata.Cap()+64<<10 {
				t.Fatalf("metadata peak %d past its %d bytes by more than the estimate error of a few records", e.Metadata.Peak(), e.Metadata.Cap())
			}
			if d["metadata_budget"] == 0 || d["stopped"] == 0 {
				t.Fatalf("dropped %v: want refusals by the metadata budget and envelopes cut by the stop", d)
			}
			if e.Pool.Used() != 0 || e.Pool.StreamUsed() != 0 || e.Metadata.Used() != 0 || e.UsageBytes() != 0 || queued(rt) != 0 {
				t.Fatalf("after the stop: pool %d, stream %d, metadata %d, usage %d, queued %d; every budget must return to 0",
					e.Pool.Used(), e.Pool.StreamUsed(), e.Metadata.Used(), e.UsageBytes(), queued(rt))
			}
		})
	}
}
