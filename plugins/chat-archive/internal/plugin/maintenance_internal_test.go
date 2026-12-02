package plugin

import (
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
