// Package testutil provides synchronization helpers for Account Health tests.
package testutil

import (
	"testing"
	"time"
)

// Wait requires one signal within timeout. Each call has its own deadline.
func Wait[T any](t testing.TB, signal <-chan T, timeout time.Duration, message string) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(timeout):
		t.Fatal(message)
	}
}
