package capture

import (
	"slices"
	"sync"
	"time"
)

// Write-path gauges (plugin 0.1.7): the write queue's length and head age, each with its peak, and
// the writer's commits over the last minute. The status route's write_path and the heartbeat's
// runtime.write_path read them.

// rateWindow is the span of the writer's envelope rate and commit percentiles; commitSamples bounds
// the commit durations kept for the percentiles (the most recent ones within rateWindow).
const (
	rateWindow    = time.Minute
	commitSamples = 1024
)

// writeStats records the writer's successful outbox writes: a commit count, envelopes per second
// (one bucket per second of the window, so the rate is exact whatever the commit rate) and the latest
// commitSamples commit durations. Fixed size; only the writer records, and readers take the mutex.
type writeStats struct {
	mu      sync.Mutex
	commits uint64
	secs    [60]struct{ sec, envs int64 }
	lat     [commitSamples]struct{ at, dur int64 }
	next    int // lat's next slot
	n       int // lat's filled slots
}

func (w *writeStats) record(now time.Time, envs int, d time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.commits++
	sec := now.Unix()
	b := &w.secs[sec%int64(len(w.secs))]
	if b.sec != sec {
		b.sec, b.envs = sec, 0
	}
	b.envs += int64(envs)
	w.lat[w.next] = struct{ at, dur int64 }{now.UnixNano(), int64(d)}
	w.next = (w.next + 1) % commitSamples
	w.n = min(w.n+1, commitSamples)
}

// WriterStats is the writer's activity: Commits since the start; over the last minute, EnvelopesPerS
// and the commit duration's p50 and p99 (0 without a commit in that minute).
type WriterStats struct {
	Commits       uint64
	EnvelopesPerS float64
	CommitP50     time.Duration
	CommitP99     time.Duration
}

func (w *writeStats) snapshot(now time.Time) WriterStats {
	w.mu.Lock()
	defer w.mu.Unlock()
	s := WriterStats{Commits: w.commits}
	sec := now.Unix()
	var envs int64
	for _, b := range w.secs {
		if b.sec > sec-int64(len(w.secs)) && b.sec <= sec {
			envs += b.envs
		}
	}
	s.EnvelopesPerS = float64(envs) / rateWindow.Seconds()
	from := now.Add(-rateWindow).UnixNano()
	durs := make([]int64, 0, w.n)
	for _, l := range w.lat[:w.n] {
		if l.at > from {
			durs = append(durs, l.dur)
		}
	}
	if len(durs) > 0 {
		slices.Sort(durs)
		s.CommitP50 = time.Duration(durs[len(durs)/2])
		s.CommitP99 = time.Duration(durs[min(len(durs)-1, len(durs)*99/100)])
	}
	return s
}

// WritePath is the capture runtime's part of the write-path gauges (HeadAge: the oldest envelope not
// yet written). The queue length and head age come with their peak since the start (QueuePeak, HeadAgePeak) and, for heartbeats, since the last
// call with window set (the window peaks then restart at the values now).
type WritePath struct {
	Queue, QueuePeak     int64
	HeadAge, HeadAgePeak time.Duration
	Shedding             bool
	Writer               WriterStats
}

// WritePath returns the gauges at now. With window set the peaks are the ones since the previous
// window call (heartbeats); without, since the start (the status route).
func (rt *Runtime) WritePath(now time.Time, window bool) WritePath {
	age := rt.HeadAge(now)
	q := rt.q.n.Load()
	wp := WritePath{Queue: q, HeadAge: age, Shedding: rt.Shedding(), Writer: rt.wstats.snapshot(now)}
	if window {
		wp.QueuePeak = rt.q.peak.TakeWindow(q)
		wp.HeadAgePeak = time.Duration(rt.headAge.TakeWindow(int64(age)))
	} else {
		wp.QueuePeak = rt.q.peak.Max()
		wp.HeadAgePeak = time.Duration(rt.headAge.Max())
	}
	return wp
}

// HeadAge returns how long the oldest envelope not yet written has waited since it entered the write
// queue (0 when none waits; time held in the order gate is not included), and records it in the head age's peaks. That is the queue's head, or the first envelope
// of the write in progress when it is older: a writer held in one commit is behind even with nothing
// queued after it.
func (rt *Runtime) HeadAge(now time.Time) time.Duration {
	at := rt.q.headAt()
	if f := rt.inflightAt.Load(); f != 0 && (at == 0 || f < at) {
		at = f
	}
	if at == 0 {
		return 0
	}
	age := max(time.Duration(now.UnixNano()-at), 0)
	rt.headAge.Observe(int64(age))
	return age
}

// notePopped records the head age of a group's first envelope as the writer pops it.
func (rt *Runtime) notePopped(g *writeGroup, now time.Time) {
	if len(g.reqs) > 0 {
		rt.headAge.Observe(max(now.UnixNano()-g.reqs[0].at, 0))
	}
}

// flushGroup is flush with the group's first enqueue time published for HeadAge while it runs. Its
// age when the write returns is recorded too, so a slow commit with no gauge read during it still
// reaches the head age's peaks.
func (rt *Runtime) flushGroup(g *writeGroup) {
	at := g.reqs[0].at
	rt.inflightAt.Store(at)
	defer func() {
		rt.headAge.Observe(max(time.Now().UnixNano()-at, 0))
		rt.inflightAt.Store(0)
	}()
	rt.flush(g.reqs)
}
