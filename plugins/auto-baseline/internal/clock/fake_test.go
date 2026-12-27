package clock

import (
	"slices"
	"testing"
	"time"
)

func TestFakeFiresInOrderIncludingNestedSchedules(t *testing.T) {
	start := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	clk := NewFake(start)
	var order []string

	clk.AfterFunc(2*time.Second, func() { order = append(order, "b") })
	clk.AfterFunc(1*time.Second, func() {
		order = append(order, "a")
		// Nested timer due within the same advance window.
		clk.AfterFunc(500*time.Millisecond, func() { order = append(order, "a.5") })
	})
	clk.Advance(3 * time.Second)

	want := []string{"a", "a.5", "b"}
	if !slices.Equal(order, want) {
		t.Fatalf("order = %v, want %v", order, want)
	}
	if !clk.Now().Equal(start.Add(3 * time.Second)) {
		t.Errorf("Now = %s", clk.Now())
	}
}

func TestFakeStopPreventsFiring(t *testing.T) {
	clk := NewFake(time.Unix(0, 0))
	fired := false
	timer := clk.AfterFunc(time.Second, func() { fired = true })
	if !timer.Stop() {
		t.Errorf("Stop = false, want true")
	}
	clk.Advance(2 * time.Second)
	if fired {
		t.Errorf("stopped timer fired")
	}
	if timer.Stop() {
		t.Errorf("second Stop = true, want false")
	}
}

func TestFakeExactSubSecondFireTime(t *testing.T) {
	start := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	clk := NewFake(start)
	var firedAt time.Time
	d := 90*time.Minute + 123456789*time.Nanosecond
	clk.AfterFunc(d, func() { firedAt = clk.Now() })

	pending := clk.PendingAt()
	if len(pending) != 1 || !pending[0].Equal(start.Add(d)) {
		t.Fatalf("pending = %v, want exactly %s", pending, start.Add(d))
	}
	clk.Advance(2 * time.Hour)
	if !firedAt.Equal(start.Add(d)) {
		t.Errorf("fired at %s, want %s", firedAt, start.Add(d))
	}
}

func TestFakeDeadlineTiesAndCancellation(t *testing.T) {
	for _, cancel := range []bool{false, true} {
		clk := NewFake(time.Unix(0, 0))
		var order []int
		var first Timer
		first = clk.AfterFunc(time.Second, func() {
			if first.Stop() {
				t.Error("callback stopped itself after firing")
			}
			order = append(order, 1)
			clk.AfterFunc(0, func() { order = append(order, 3) })
		})
		second := clk.AfterFunc(time.Second, func() { order = append(order, 2) })
		want := []int{1, 2, 3}
		if cancel {
			if !second.Stop() || second.Stop() {
				t.Fatal("cancellation must succeed once")
			}
			want = []int{1, 3}
		}
		clk.Advance(time.Second)
		if !slices.Equal(order, want) || len(clk.PendingAt()) != 0 || second.Stop() {
			t.Errorf("cancel=%v order=%v pending=%v", cancel, order, clk.PendingAt())
		}
	}
}
