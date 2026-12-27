package uploader

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/safego"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/client"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/wire"
)

// MediaQueueSize bounds the in-memory media-fetch queue; a full queue drops the
// URL and counts dropped.media_fetch.
const MediaQueueSize = 256

// Media is the media-fetch sender: an in-memory queue of 256 MediaFetch values (the only place
// an unmasked media URL lives in the plugin), sent best-effort to POST /v1/media-fetch with
// backoff until 202 or expiry. Shutdown and a full queue drop and count media_fetch. URLs are
// never logged, persisted or put in status.
type Media struct {
	u    *Uploader
	wake chan struct{}

	mu      sync.Mutex
	pending []mediaItem
}

type mediaItem struct {
	mf       wire.MediaFetch
	next     time.Time
	attempts uint32
}

func newMedia(u *Uploader) *Media {
	return &Media{u: u, wake: make(chan struct{}, 1)}
}

// Enqueue queues one fetch without blocking; false when the queue is full.
func (m *Media) Enqueue(mf wire.MediaFetch) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.u.stopping() || len(m.pending) >= MediaQueueSize {
		return false
	}
	m.pending = append(m.pending, mediaItem{mf: mf})
	select {
	case m.wake <- struct{}{}:
	default:
	}
	return true
}

// Len includes queued, retrying and in-flight fetches.
func (m *Media) Len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.pending)
}

// Stop closes u.stop and joins the sender before draining. Under this lock
// an enqueue either precedes the drain or observes that admission stopped.
func (m *Media) dropAll() {
	m.mu.Lock()
	n := len(m.pending)
	m.pending = nil
	m.mu.Unlock()
	for range n {
		m.u.opts.Stats.Drop("media_fetch")
	}
}

func (m *Media) run(ctx context.Context) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	retry := t.C
	for {
		safego.Checkpoint("media_fetch")
		// New work wakes the select directly. Only retries need a clock,
		// including any left in pending when this loop was restarted.
		pending := m.Len() > 0
		if !pending && retry != nil {
			t.Stop()
			retry = nil
		} else if pending && retry == nil {
			t.Reset(time.Second)
			retry = t.C
		}
		select {
		case <-ctx.Done():
			return
		case <-m.u.stop:
			return
		case <-m.wake:
		case <-retry:
		}
		m.sendDue(ctx)
	}
}

func (m *Media) sendDue(ctx context.Context) {
	// Only this sender removes entries. Producers append and wake the next
	// pass. Keep the current slot reserved while the network call runs.
	for i, n := 0, m.Len(); i < n; {
		if m.u.stopping() || ctx.Err() != nil {
			return
		}
		m.mu.Lock()
		it := m.pending[i]
		m.mu.Unlock()
		retry := m.send(ctx, &it)
		m.mu.Lock()
		if retry {
			m.pending[i] = it
			i++
		} else {
			m.pending = slices.Delete(m.pending, i, i+1)
			n--
		}
		m.mu.Unlock()
	}
}

// send returns whether to keep the fetch for a later pass.
func (m *Media) send(ctx context.Context, it *mediaItem) bool {
	now := time.Now()
	if it.mf.ExpiresAt != nil && !now.Before(*it.mf.ExpiresAt) {
		m.u.opts.Stats.Drop("media_fetch")
		return false
	}
	if now.Before(it.next) || m.u.authPaused() {
		return true
	}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	err := m.u.cl.MediaFetch(cctx, it.mf)
	if err == nil {
		return false
	}
	if errors.Is(err, client.ErrUnauthorized) {
		m.u.fail(err)
	}
	if errors.Is(err, client.ErrMalformed) || errors.Is(err, client.ErrTooLarge) {
		m.u.opts.Stats.Drop("media_fetch")
		return false
	}
	it.attempts++
	it.next = time.Now().Add(retryDelay(err, it.attempts))
	return true
}
