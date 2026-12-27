package plugin

import (
	"context"
	"testing"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/outbox"
)

// SetCloseOutbox replaces the stop's outbox close for the test.
func SetCloseOutbox(t *testing.T, f func(*outbox.Outbox, context.Context) error) {
	old := closeOutbox
	closeOutbox = f
	t.Cleanup(func() { closeOutbox = old })
}

// SetDefaultDataDir replaces the plugin's default data directory (empty: no working directory).
func SetDefaultDataDir(p *Plugin, dir string) { p.defaultDataDir = dir }

// OpenRetryDone identifies the running attempt without exposing its config.
func (p *Plugin) OpenRetryDone() <-chan struct{} {
	p.lifecycle.Lock()
	defer p.lifecycle.Unlock()
	if p.retry == nil {
		return nil
	}
	return p.retry.done
}
