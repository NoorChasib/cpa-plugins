package uploader

import (
	"context"
	"io"
	"net/http"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/hooks"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/safego"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/client"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/wire"
)

func TestMediaSleepsOnlyWhenDrained(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stats := hooks.NewStats()
		m := newMedia(&Uploader{opts: Options{Stats: stats}, stop: make(chan struct{})})
		// A restarted sender must still service an old retry without a new enqueue.
		expiry := time.Now().Add(500 * time.Millisecond)
		m.pending = []mediaItem{{mf: wire.MediaFetch{ExpiresAt: &expiry}, next: time.Now().Add(time.Hour)}}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan bool, 1)
		go func() { done <- safego.Run("media_fetch", nil, func() { m.run(ctx) }) }()
		time.Sleep(1500 * time.Millisecond)
		synctest.Wait()
		if m.Len() != 0 || stats.Dropped()["media_fetch"] != 1 {
			t.Fatal("pending retry never expired")
		}

		// The next checkpoint marks the next loop iteration. An entire idle
		// hour should not reach it. An enqueue must reach it immediately.
		safego.Inject("media_fetch", 1)
		time.Sleep(time.Hour)
		synctest.Wait()
		if len(done) != 0 {
			t.Fatal("idle sender woke up")
		}
		if !m.Enqueue(wire.MediaFetch{ExpiresAt: &expiry}) {
			t.Fatal("enqueue failed")
		}
		synctest.Wait()
		if len(done) != 1 || <-done || stats.Dropped()["media_fetch"] != 2 {
			t.Fatal("enqueue did not wake the sender")
		}
	})
}

type mediaTransport func(*http.Request) (*http.Response, error)

func (f mediaTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func testMedia(rt mediaTransport) *Media {
	u := &Uploader{opts: Options{Stats: hooks.NewStats()}, stop: make(chan struct{})}
	u.cl = client.New("https://archive.invalid", "synthetic", client.Options{HTTPClient: &http.Client{Transport: rt}})
	return newMedia(u)
}

func TestMediaOwnsBlockedBatchThroughRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started, release := make(chan struct{}), make(chan struct{})
		calls := 0
		m := testMedia(func(req *http.Request) (*http.Response, error) {
			calls++
			if calls == 1 {
				close(started)
				<-release
			}
			return nil, io.ErrUnexpectedEOF
		})
		soon := time.Now().Add(time.Second)
		m.pending = []mediaItem{{mf: wire.MediaFetch{RequestID: "blocked"}}, {mf: wire.MediaFetch{RequestID: "expires", ExpiresAt: &soon}}}
		done := make(chan struct{})
		go func() { defer close(done); m.sendDue(t.Context()) }()
		<-started
		if n := m.Len(); n != 2 {
			t.Errorf("blocked batch length=%d, want 2", n)
		}
		// Exactly one more arrival than the remaining capacity. As in capture,
		// producers count each refusal and the sender counts each later loss.
		var producers sync.WaitGroup
		for range MediaQueueSize - 1 {
			producers.Go(func() {
				if !m.Enqueue(wire.MediaFetch{RequestID: "next"}) {
					m.u.opts.Stats.Drop("media_fetch")
				}
			})
		}
		producers.Wait()
		if n, d := m.Len(), m.u.opts.Stats.Dropped()["media_fetch"]; n != MediaQueueSize || d != 1 {
			t.Errorf("blocked queue=%d drops=%d", n, d)
		}
		time.Sleep(3 * time.Second)
		close(release)
		<-done
		if n, d := m.Len(), m.u.opts.Stats.Dropped()["media_fetch"]; calls != 1 || n != MediaQueueSize-1 || d != 2 {
			t.Errorf("calls=%d queue=%d drops=%d after retry and expiry", calls, n, d)
		}
		var scheduled bool
		for _, it := range m.pending {
			if it.mf.RequestID == "blocked" && it.attempts == 1 && it.next.After(time.Now()) {
				scheduled = true
			}
		}
		if !scheduled {
			t.Error("retry backoff did not start at completion")
		}
		close(m.u.stop)
		m.dropAll()
		if m.Enqueue(wire.MediaFetch{}) || m.Len() != 0 || m.u.opts.Stats.Dropped()["media_fetch"] != MediaQueueSize+1 {
			t.Error("shutdown lost work or admitted a new fetch")
		}
	})
}

func TestMediaAdmissionRacingShutdown(t *testing.T) {
	for range 10 {
		m := newMedia(&Uploader{opts: Options{Stats: hooks.NewStats()}, stop: make(chan struct{})})
		start := make(chan struct{})
		var producers sync.WaitGroup
		for range MediaQueueSize {
			producers.Go(func() {
				<-start
				if !m.Enqueue(wire.MediaFetch{}) {
					m.u.opts.Stats.Drop("media_fetch")
				}
			})
		}
		close(start)
		close(m.u.stop)
		m.dropAll()
		producers.Wait()
		if n, d := m.Len(), m.u.opts.Stats.Dropped()["media_fetch"]; n != 0 || d != MediaQueueSize {
			t.Fatalf("after shutdown queued=%d, counted=%d of %d", n, d, MediaQueueSize)
		}
	}
}
