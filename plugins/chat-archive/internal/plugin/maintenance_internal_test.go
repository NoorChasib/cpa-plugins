package plugin

import (
	"context"
	"testing"
	"time"
)

// TestMaintainDeferral: a routine pass runs while the write path is current (head age at most
// MaintainDeferAge), is skipped while it is behind, runs once the deferral lasted MaintainDeferCap and
// then once per MaintainDeferEvery, and a current queue ends the deferral.
func TestMaintainDeferral(t *testing.T) {
	var d maintDefer
	t0 := time.Unix(1_800_000_000, 0)
	at := func(m time.Duration) time.Time { return t0.Add(m) }
	behind, current := MaintainDeferAge+time.Second, MaintainDeferAge
	steps := []struct {
		at          time.Duration
		age         time.Duration
		run, forced bool
	}{
		{0, current, true, false},
		{time.Minute, behind, false, false},
		{30 * time.Minute, behind, false, false},
		{60*time.Minute + 59*time.Second, behind, false, false}, // 59m59s since the deferral began
		{61 * time.Minute, behind, true, true},                  // the cap
		{62 * time.Minute, behind, false, false},
		{70*time.Minute + 59*time.Second, behind, false, false},
		{71 * time.Minute, behind, true, true}, // MaintainDeferEvery after the capped pass
		{72 * time.Minute, current, true, false},
		{73 * time.Minute, behind, false, false}, // a new deferral starts its own cap
		{133 * time.Minute, behind, true, true},
	}
	for _, s := range steps {
		run, forced := d.due(at(s.at), s.age)
		if run != s.run || forced != s.forced {
			t.Fatalf("at %v head age %v: run %v forced %v, want %v %v", s.at, s.age, run, forced, s.run, s.forced)
		}
	}
}

// TestMaintainPassesBounded (Sol review round 1): with Maintain always reporting more work, a forced
// run (the deferral's cap) makes one pass, not 16; a routine run stops before a further pass once the
// write queue is behind again, and otherwise stops at 16.
func TestMaintainPassesBounded(t *testing.T) {
	calls := 0
	more := func(context.Context) (bool, error) { calls++; return true, nil }
	never := func() bool { return false }
	if n := maintainPasses(context.Background(), true, never, more); n != 1 || calls != 1 {
		t.Fatalf("forced run: %d passes (%d calls), want 1", n, calls)
	}
	calls = 0
	if n := maintainPasses(context.Background(), false, never, more); n != 16 || calls != 16 {
		t.Fatalf("routine run with the queue current: %d passes, want 16", n)
	}
	calls = 0
	behind := func() bool { return calls >= 3 } // the queue falls behind during the third pass
	if n := maintainPasses(context.Background(), false, behind, more); n != 3 || calls != 3 {
		t.Fatalf("routine run with the queue falling behind: %d passes, want 3", n)
	}
	calls = 0
	done := func(context.Context) (bool, error) { calls++; return calls < 2, nil }
	if n := maintainPasses(context.Background(), false, never, done); n != 2 {
		t.Fatalf("routine run until no more work: %d passes, want 2", n)
	}
}
