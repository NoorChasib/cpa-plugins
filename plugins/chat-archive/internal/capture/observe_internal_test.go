package capture

// Write-path gauges (plugin 0.1.7): the writer's commit statistics, and the queue's length and
// head-age peaks since the start and per heartbeat window. Every value is synthetic.

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/hooks"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/outbox"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/wire"
)

// TestWriteStatsWindow: the writer's rate is envelopes over the last minute per second, the
// percentiles cover the commits of that minute, older commits leave both, and the commit count
// covers everything.
func TestWriteStatsWindow(t *testing.T) {
	var w writeStats
	t0 := time.Unix(1_800_000_000, 0)
	for i := range 100 {
		w.record(t0.Add(time.Duration(i)*100*time.Millisecond), 6, time.Duration(i+1)*time.Millisecond)
	}
	s := w.snapshot(t0.Add(10 * time.Second))
	if s.Commits != 100 || s.EnvelopesPerS != 10 {
		t.Fatalf("snapshot %+v, want 100 commits and 600 envelopes a minute", s)
	}
	if s.CommitP50 != 51*time.Millisecond || s.CommitP99 != 100*time.Millisecond {
		t.Fatalf("percentiles %v %v", s.CommitP50, s.CommitP99)
	}
	// At 65 s the rate counts whole seconds 6 to 65 (4 s of commits, 60 envelopes each) and the
	// percentiles the commits after 5 s (5.1 to 9.9 s: 52 to 100 ms).
	s = w.snapshot(t0.Add(65 * time.Second))
	if s.Commits != 100 || s.EnvelopesPerS != 4 || s.CommitP50 != 76*time.Millisecond {
		t.Fatalf("snapshot after 65 s %+v", s)
	}
	if s = w.snapshot(t0.Add(3 * time.Minute)); s.EnvelopesPerS != 0 || s.CommitP50 != 0 || s.CommitP99 != 0 {
		t.Fatalf("snapshot after the window %+v", s)
	}
	// The durations kept are bounded: more commits than commitSamples within one minute keep the latest.
	var b writeStats
	for i := range 3 * commitSamples {
		b.record(t0.Add(time.Duration(i)*time.Millisecond), 1, time.Duration(i)*time.Microsecond)
	}
	s = b.snapshot(t0.Add(5 * time.Second))
	if s.Commits != 3*commitSamples || s.CommitP50 < time.Duration(2*commitSamples)*time.Microsecond {
		t.Fatalf("bounded samples %+v", s)
	}
	if s.EnvelopesPerS != float64(3*commitSamples)/60 {
		t.Fatalf("rate %v", s.EnvelopesPerS)
	}
}

// TestWritePathPeaks: the queue length and the head's age report their peak since the start for the
// status route, and per window for heartbeats: a window's peak is the highest value since the last
// window call, counting the value when that window began.
func TestWritePathPeaks(t *testing.T) {
	rt, _ := queueRuntime(t, 1)
	t.Cleanup(func() { finishQueued(rt) })
	now := time.Now()
	for i := range 3 {
		queueEnv(rt, metaEnv(i))
	}
	at := rt.q.headAt()
	wp := rt.WritePath(time.Unix(0, at).Add(3*time.Second), true)
	if wp.Queue != 3 || wp.QueuePeak != 3 || wp.HeadAge != 3*time.Second || wp.HeadAgePeak != 3*time.Second {
		t.Fatalf("window 1: %+v", wp)
	}
	finishQueued(rt)
	wp = rt.WritePath(now, true)
	if wp.Queue != 0 || wp.QueuePeak != 3 || wp.HeadAge != 0 || wp.HeadAgePeak != 3*time.Second {
		t.Fatalf("window 2 (began at 3 queued, 3 s old): %+v", wp)
	}
	wp = rt.WritePath(now, true)
	if wp.QueuePeak != 0 || wp.HeadAgePeak != 0 {
		t.Fatalf("window 3 (empty throughout): %+v", wp)
	}
	wp = rt.WritePath(now, false)
	if wp.QueuePeak != 3 || wp.HeadAgePeak != 3*time.Second {
		t.Fatalf("since the start: %+v", wp)
	}
}

// TestWriterRecordsCommits: the writer records each successful outbox write with its envelopes and
// duration, and the head age a held write leaves behind it is observed by the next read.
func TestWriterRecordsCommits(t *testing.T) {
	rec := newGroupRecorder()
	rt, _ := recordingRuntime(t, rec)
	queueEnv(rt, metaEnv(0))
	waitUntil(t, "the first write held", 2*time.Second, func() bool { return rec.calls.Load() == 1 })
	for i := 1; i <= 9; i++ {
		queueEnv(rt, metaEnv(i))
	}
	time.Sleep(50 * time.Millisecond)
	if age := rt.HeadAge(time.Now()); age < 50*time.Millisecond {
		t.Fatalf("head age behind a held write %v", age)
	}
	close(rec.gate)
	waitUntil(t, "every envelope written", 5*time.Second, func() bool { return rt.WritePath(time.Now(), false).Writer.Commits == 2 && rt.inflightAt.Load() == 0 })
	wp := rt.WritePath(time.Now(), false)
	if wp.Queue != 0 || wp.HeadAge != 0 || wp.HeadAgePeak < 50*time.Millisecond || wp.Writer.EnvelopesPerS != 10.0/60 {
		t.Fatalf("after the writes: %+v", wp)
	}
	if wp.Writer.CommitP99 < 50*time.Millisecond {
		t.Fatalf("the held commit's duration %v", wp.Writer.CommitP99)
	}
}

// TestHeadAgePeakIsolatedSlowCommit: a lone envelope's write is held for 100 ms with nothing queued
// behind it and no gauge read while it runs. The head age's peaks, since the start and in the
// heartbeat window, still record the held commit. (Before, the age was sampled only at the pop and by
// a read during the write, so the peak stayed near zero.)
func TestHeadAgePeakIsolatedSlowCommit(t *testing.T) {
	rec := newGroupRecorder()
	rt, _ := recordingRuntime(t, rec)
	queueEnv(rt, metaEnv(0))
	waitUntil(t, "the write held", 2*time.Second, func() bool { return rec.calls.Load() == 1 })
	time.Sleep(100 * time.Millisecond)
	close(rec.gate)
	waitUntil(t, "the write finished", 5*time.Second, func() bool {
		return rt.wstats.snapshot(time.Now()).Commits == 1 && rt.inflightAt.Load() == 0
	})
	if all := rt.WritePath(time.Now(), false).HeadAgePeak; all < 100*time.Millisecond {
		t.Fatalf("head age peak since the start %v, want the held commit's 100 ms", all)
	}
	if win := rt.WritePath(time.Now(), true).HeadAgePeak; win < 100*time.Millisecond {
		t.Fatalf("head age peak in the window %v, want the held commit's 100 ms", win)
	}
}

// TestHeadAgeExcludesOrderGateWait: a completion waits 100 ms in the order gate behind its open begin,
// then the begin is queued and the completion right behind it. The head age is time spent in the write
// queue: neither the begin at the head nor, once the begin is popped, the completion reports the gate
// wait, and the queue's stamps rise from its head. (Before, a released record kept the stamp it got
// before the gate, so the gauge read the gate wait as writer lag when that record reached the head.)
func TestHeadAgeExcludesOrderGateWait(t *testing.T) {
	rt, e := queueRuntime(t, 1)
	const rid = "q-gate"
	e.With(rid, true, func(en *hooks.Entry) { en.BeginsOpen++ })
	done := metaEnv(1) // a completion: held while its begin is open
	if !rt.enqueue(rid, done, nil, nil, 0, 0, 0) || rt.heldRecords() != 1 {
		t.Fatalf("the completion was not held (held %d)", rt.heldRecords())
	}
	time.Sleep(100 * time.Millisecond)
	begin := outbox.NewEnvelope{Kind: wire.KindExchangeBegin, Key: "ex/q-gate/begin/0", CreatedAt: time.Now(), Body: json.RawMessage(`{"request_id":"q-gate"}`)}
	rt.endBegin(rid, func() bool { return rt.enqueue(rid, begin, nil, nil, 0, 0, 0) })
	if queued(rt) != 2 {
		t.Fatalf("%d queued, want the begin and the completion", queued(rt))
	}
	if age := rt.HeadAge(time.Now()); age >= 50*time.Millisecond {
		t.Fatalf("head age %v with the begin at the head", age)
	}
	first, _ := popOne(rt)
	if age := rt.HeadAge(time.Now()); age >= 50*time.Millisecond {
		t.Fatalf("head age %v once the completion is the head: the gate wait counted as queue wait", age)
	}
	second, _ := popOne(rt)
	if first.env.Kind != wire.KindExchangeBegin || second.at < first.at {
		t.Fatalf("queue order %v then %v, stamps %d then %d", first.env.Kind, second.env.Kind, first.at, second.at)
	}
	if rt.headAge.Max() >= int64(50*time.Millisecond) {
		t.Fatalf("head age peak %v", time.Duration(rt.headAge.Max()))
	}
	rt.finished(first)
	rt.finished(second)
}
