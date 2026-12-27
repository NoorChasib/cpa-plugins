package main

import (
	"encoding/json"
	"sync"
	"testing"
	"unsafe"

	"github.com/NoorChasib/cpa-plugins/plugins/auto-baseline/internal/abitest"
	"github.com/NoorChasib/cpa-plugins/plugins/auto-baseline/internal/hostapi"
)

// terminalShutdownOnce guards the irreversible, process-global terminal
// shutdown transition so the test can run under -count>1: only the first
// run performs and asserts the transition; later runs skip.
var terminalShutdownOnce sync.Once

// TestTerminalNativeShutdownGatesInitAndCallsButNotBufferRelease covers the
// resident-image lifecycle contract in one ordered sequence, because the
// terminal transition is package-global and irreversible within a process:
//
//  1. before terminal native shutdown, init and calls are accepted;
//  2. after terminal native shutdown, cliproxy_plugin_init must be rejected
//     (nonzero) rather than reinitialize terminal Go runtime state, and new
//     native calls are rejected;
//  3. buffer release remains available after terminal shutdown so response
//     buffers still held by the host are freed, not leaked.
func TestTerminalNativeShutdownGatesInitAndCallsButNotBufferRelease(t *testing.T) {
	ran := false
	terminalShutdownOnce.Do(func() { ran = true })
	if !ran {
		t.Skip("terminal native shutdown is process-global and already ran in this process")
	}
	var api abitest.API
	if code := api.Init(); code != 0 || !api.Valid() {
		t.Fatalf("invalid native table, init=%d", code)
	}
	sentinel := cBytes([]byte{0})
	defer freeNativeBuffer(sentinel)
	assertRejected := func(method string, size uintptr) {
		t.Helper()
		code, ptr, n := api.Call(method, size, sentinel)
		if code == 0 || ptr != nil || n != 0 {
			t.Errorf("rejected call %q size %d returned code=%d ptr=%p len=%d", method, size, code, ptr, n)
		}
	}
	assertRejected("", 0)
	assertRejected(hostapi.MethodManagementRegister, maxCGoBytesLength+1)
	code, ptr, n := api.Call(hostapi.MethodManagementRegister, 0, nil)
	if code != 0 || ptr == nil || n == 0 || n > 1<<20 {
		t.Fatalf("registered call: code=%d ptr=%p len=%d", code, ptr, n)
	}
	var env hostapi.Envelope
	if err := json.Unmarshal(unsafe.Slice((*byte)(ptr), n), &env); err != nil || !env.OK || len(env.Result) == 0 {
		t.Fatalf("invalid native response: %+v %v", env, err)
	}
	api.Shutdown()
	var restarted abitest.API
	if restarted.Init() == 0 {
		t.Error("native init succeeded after shutdown")
	}
	assertRejected(hostapi.MethodManagementRegister, 0)

	realFree := freeNativeBuffer
	defer func() { freeNativeBuffer = realFree }()
	released := 0
	freeNativeBuffer = func(p unsafe.Pointer) {
		if p == ptr {
			released++
			if released > 1 {
				return
			}
		}
		realFree(p)
	}
	api.Free(ptr, n)
	api.Free(nil, 0)
	if released != 1 {
		t.Errorf("registered free callback released host-held buffer %d times", released)
	}
}
