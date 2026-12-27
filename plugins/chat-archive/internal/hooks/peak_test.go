package hooks

import (
	"sync"
	"testing"
)

// TestPeakWindows: Max is the highest value since the start; TakeWindow the highest since its last
// call, counting the value at that call (the window's start) and the value now.
func TestPeakWindows(t *testing.T) {
	var p Peak
	for _, v := range []int64{3, 9, 4} {
		p.Observe(v)
	}
	if p.Max() != 9 {
		t.Fatalf("max %d", p.Max())
	}
	if w := p.TakeWindow(4); w != 9 {
		t.Fatalf("window 1 %d", w)
	}
	p.Observe(2)
	if w := p.TakeWindow(1); w != 4 {
		t.Fatalf("window 2 (began at 4) %d", w)
	}
	if w := p.TakeWindow(7); w != 7 {
		t.Fatalf("window 3 (value now 7) %d", w)
	}
	if p.Max() != 9 {
		t.Fatalf("max after windows %d", p.Max())
	}
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range int64(1000) {
				p.Observe(int64(g)*1000 + i)
			}
		}()
	}
	wg.Wait()
	if p.Max() != 7999 || p.TakeWindow(0) != 7999 {
		t.Fatalf("concurrent max %d", p.Max())
	}
}

// TestPoolAndMetadataPeaks: the content pool and the metadata budget keep their peak since the start
// and a window peak for heartbeats; releases do not lower either.
func TestPoolAndMetadataPeaks(t *testing.T) {
	p := NewPool(1000, 500)
	if !p.TryReserve(300) || !p.TryReserveRequest(200) || !p.TryReserveStream(100) {
		t.Fatal("reservations refused")
	}
	p.Release(500)
	p.ReleaseStream(100)
	if p.Used() != 0 || p.Peak() != 600 || p.Cap() != 1000 {
		t.Fatalf("pool used %d peak %d", p.Used(), p.Peak())
	}
	if w := p.WindowPeak(); w != 600 {
		t.Fatalf("pool window 1 %d", w)
	}
	if w := p.WindowPeak(); w != 0 {
		t.Fatalf("pool window 2 %d", w)
	}
	if p.TryReserve(2000) || p.Peak() != 600 {
		t.Fatalf("a refused reservation moved the peak to %d", p.Peak())
	}

	m := NewMetaBudget(1000)
	if !m.TryCharge(MetaCompletion, 400) {
		t.Fatal("charge refused")
	}
	m.Adjust(200)
	m.Release(600)
	if m.Used() != 0 || m.Peak() != 600 || m.WindowPeak() != 600 || m.WindowPeak() != 0 || m.Peak() != 600 {
		t.Fatalf("metadata used %d peak %d", m.Used(), m.Peak())
	}
}

func TestReservationsRejectOverflow(t *testing.T) {
	const large = int64(1<<63 - 1)
	for name, reserve := range map[string]func(*Pool, int64) bool{
		"pool": (*Pool).TryReserve, "request": (*Pool).TryReserveRequest, "stream": (*Pool).TryReserveStream,
	} {
		t.Run(name, func(t *testing.T) {
			p := NewPool(100, 50)
			if !p.TryReserveStream(1) || reserve(p, large) || p.Used() != 1 || p.StreamUsed() != 1 || p.Peak() != 1 {
				t.Fatal("admitted an overflowing charge or changed the balance")
			}
		})
	}
	m := NewMetaBudget(100)
	if !m.TryCharge(MetaBegin, 1) || m.TryCharge(MetaBegin, large) || m.Used() != 1 || m.Peak() != 1 {
		t.Error("metadata charge wrapped")
	}
	e := NewEngine()
	if !e.TryUsageCharge(1) || e.TryUsageCharge(large) || e.TryUsageExtrasCharge(large) || e.UsageBytes() != 1 {
		t.Error("usage charge wrapped")
	}
}
