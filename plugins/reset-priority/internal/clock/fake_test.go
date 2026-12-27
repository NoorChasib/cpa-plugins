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

func TestFakeTiedTimersKeepRegistrationOrder(t *testing.T) {
	clk := NewFake(time.Unix(0, 0))
	var order []string
	stopped := clk.AfterFunc(time.Second, func() { t.Fatal("stopped timer ran") })
	var first Timer
	first = clk.AfterFunc(time.Second, func() {
		if first.Stop() {
			t.Error("a running timer could be stopped")
		}
		order = append(order, "first")
		clk.AfterFunc(0, func() { order = append(order, "nested") })
	})
	clk.AfterFunc(time.Second, func() { order = append(order, "second") })
	if !stopped.Stop() || len(clk.PendingAt()) != 2 {
		t.Fatal("expected two pending timers")
	}
	clk.Advance(time.Second)
	if !slices.Equal(order, []string{"first", "second", "nested"}) || first.Stop() || len(clk.PendingAt()) != 0 {
		t.Fatalf("order = %v, pending = %v", order, clk.PendingAt())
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
