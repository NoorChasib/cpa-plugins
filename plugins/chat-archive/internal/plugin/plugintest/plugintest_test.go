package plugintest

import (
	"fmt"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
)

// fatalTB records Fatalf and stops the calling goroutine, as testing.T does.
type fatalTB struct {
	testing.TB
	msg string
}

func (f *fatalTB) Helper() {}
func (f *fatalTB) Fatalf(format string, args ...any) {
	f.msg = fmt.Sprintf(format, args...)
	runtime.Goexit()
}

func runWait(cond func() bool, progress func() int64) string {
	f := &fatalTB{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		WaitForProgress(f, "x", cond, progress)
	}()
	<-done
	return f.msg
}

// TestWaitForProgress: a wait that outlasts the stall bound passes while progress advances, and
// fails once progress stops.
func TestWaitForProgress(t *testing.T) {
	stall, limit := ProgressStall, ProgressCap
	ProgressStall, ProgressCap = 50*time.Millisecond, 5*time.Second
	t.Cleanup(func() { ProgressStall, ProgressCap = stall, limit })

	start := time.Now()
	var n atomic.Int64
	if msg := runWait(func() bool { return time.Since(start) > 6*ProgressStall },
		func() int64 { return n.Add(1) }); msg != "" {
		t.Fatalf("progressing wait failed: %s", msg)
	}
	if msg := runWait(func() bool { return false }, func() int64 { return 7 }); msg == "" {
		t.Fatal("a wait without progress passed")
	}
	ProgressCap = 4 * ProgressStall
	if msg := runWait(func() bool { return false }, func() int64 { return n.Add(1) }); msg == "" {
		t.Fatal("a wait past the cap passed")
	}
}
