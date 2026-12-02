package hooks

import "sync/atomic"

// Peak records a gauge's highest value twice: since the start (Max, the status route's peaks) and
// since the last TakeWindow (the heartbeat's peaks, so each heartbeat reports its own minute and a
// second episode is not hidden behind the first). Observe is lock-free and costs one load per value
// that is not a new peak, so hooks may call it.
type Peak struct {
	all, win atomic.Int64
}

// Observe records v.
func (p *Peak) Observe(v int64) {
	raise(&p.all, v)
	raise(&p.win, v)
}

// Max returns the highest value observed since the start.
func (p *Peak) Max() int64 { return p.all.Load() }

// TakeWindow returns the highest value observed since the last TakeWindow (or the start), counting
// cur, the gauge's value now, and starts the next window at cur.
func (p *Peak) TakeWindow(cur int64) int64 {
	p.Observe(cur)
	return max(p.win.Swap(cur), cur)
}

func raise(a *atomic.Int64, v int64) {
	for {
		p := a.Load()
		if v <= p || a.CompareAndSwap(p, v) {
			return
		}
	}
}
