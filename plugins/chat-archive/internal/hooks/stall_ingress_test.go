package hooks

// These K10 ingress tests exercise the current queue limits and charges
// with the synthetic workload from design revision 4.

import (
	"bytes"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// TestBurstOverHandoffShedsBodies: Handoff holds HandoffEntries (256 in 0.1.5 and 0.1.6, 1,024 since
// 0.1.7). A burst of 44 more small body-bearing before-auth calls sheds the bodies of the 44 that find
// Handoff full while no worker has dequeued yet (handoff_full). Their envelopes are kept as
// metadata-only begins on Control, and their pool reservations are returned.
func TestBurstOverHandoffShedsBodies(t *testing.T) {
	e := running(t, "full")
	const burst = HandoffEntries + 44
	for i := 0; i < burst; i++ {
		e.BeforeAuth(rpc(map[string]any{"RequestID": fmt.Sprintf("burst-%d", i), "SourceFormat": "claude",
			"Body": []byte(`{"synthetic":` + fmt.Sprint(i) + `}`)}))
	}
	shed := burst - HandoffEntries
	if len(e.Handoff) != HandoffEntries || e.Stats.Dropped()["handoff_full"] != uint64(shed) {
		t.Fatalf("handoff %d of %d, handoff_full %d; want %d shed", len(e.Handoff), HandoffEntries, e.Stats.Dropped()["handoff_full"], shed)
	}
	meta := 0
	for len(e.Control) > 0 {
		if c := <-e.Control; c.Begin != nil && c.Begin.MetaOnly != "" && c.Begin.Req.Body == nil {
			meta++
		}
	}
	if meta != shed {
		t.Fatalf("%d metadata-only begins for %d shed bodies", meta, shed)
	}
	var held int64
	for len(e.Handoff) > 0 {
		held += (<-e.Handoff).Begin.Reserved
	}
	if e.Pool.Used() != held {
		t.Fatalf("pool %d, queued reservations %d: a shed body kept its reservation", e.Pool.Used(), held)
	}
}

// TestHeaderInitHeadersCharged: a stream header-init may be as large as max-rpc-mib (it carries
// two request copies), and its decoded response headers stay on the Stream queue item. Since 0.1.7
// the hook charges them, with the item's strings and Metadata, to the stream sub-budget
// (StreamItem.Charge), so W's byte sum bounds the queue; the sequencer returns the charge when it
// takes the item.
func TestHeaderInitHeadersCharged(t *testing.T) {
	e := running(t, "full")
	h := http.Header{}
	val := strings.Repeat("h", 4<<10)
	for i := 0; i < 256; i++ { // about 1 MiB of synthetic header values
		h.Add(fmt.Sprintf("X-Synthetic-%d", i), val)
	}
	e.StreamChunk(rpc(map[string]any{"RequestID": "hdr-init", "ChunkIndex": -1, "ResponseHeaders": h}))
	if len(e.Stream) != 1 {
		t.Fatalf("header-init not queued: %d items", len(e.Stream))
	}
	it := <-e.Stream
	if it.Charge < 1<<20 || it.Charge != StreamItemCharge(&it) {
		t.Fatalf("the queued header-init is charged %d; want its headers and fields, %d", it.Charge, StreamItemCharge(&it))
	}
	if e.Pool.StreamUsed() != it.Charge || e.Pool.Used() != it.Charge || e.usageBytes.Load() != 0 {
		t.Fatalf("header-init charge %d: pool %d stream %d usage %d", it.Charge, e.Pool.Used(), e.Pool.StreamUsed(), e.usageBytes.Load())
	}
}

func TestHeaderAndPayloadHaveIndependentRPCLimits(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		maxMiB, sizeMiB, index int
		accepted               bool
	}{
		{"small config header", 8, 9, -1, false},
		{"same size payload", 8, 9, 0, true},
		{"large header", 160, 17, -1, true},
		{"large payload", 160, 17, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := running(t, "full")
			e.SetConfig(&Config{Configured: true, Capture: "full", MaxRPC: tc.maxMiB << 20})
			field, hook := "Body", HookStreamChunk
			if tc.index < 0 {
				field, hook = "OriginalRequest", HookStreamHeaderInit
			}
			raw := rpc(map[string]any{"RequestID": "limit", "ChunkIndex": tc.index, field: strings.Repeat("A", tc.sizeMiB<<20)})
			if got := e.StreamChunk(raw); !bytes.Equal(got, OK) {
				t.Fatal("stream RPC did not pass through")
			}
			dropped := e.Stats.Dropped()["oversize_rpc"]
			if tc.accepted {
				if len(e.Stream) != 1 || dropped != 0 {
					t.Fatalf("queue=%d drops=%d", len(e.Stream), dropped)
				}
				item := <-e.Stream
				if item.ChunkIndex != tc.index || tc.index >= 0 && len(item.Body) != (tc.sizeMiB<<20)*3/4 {
					t.Fatal("wrong retained chunk")
				}
			} else if len(e.Stream) != 0 || dropped != 1 {
				t.Errorf("queue=%d drops=%d, want one oversized refusal", len(e.Stream), dropped)
			}
			if got := e.Stats.Hooks().Calls[hook.String()]; got != 1 {
				t.Errorf("%s calls=%d", hook, got)
			}
		})
	}
}
