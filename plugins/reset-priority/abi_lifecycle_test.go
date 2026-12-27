package main

import (
	"context"
	"os"
	"os/exec"
	"testing"
	"time"
	"unsafe"

	"github.com/NoorChasib/cpa-plugins/plugins/reset-priority/internal/hostapi"
	"github.com/NoorChasib/cpa-plugins/plugins/reset-priority/internal/plugin"
	"github.com/NoorChasib/cpa-plugins/plugins/reset-priority/testdata/native"
)

// Terminal shutdown is irreversible for the resident image. A fresh test
// process lets the sequence run repeatedly without reopening the gate.
func TestTerminalNativeShutdownGatesInitAndCallsButNotBufferRelease(t *testing.T) {
	const child = "RESET_PRIORITY_LIFECYCLE_TEST"
	if os.Getenv(child) != "1" {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^"+t.Name()+"$")
		cmd.Env = append(os.Environ(), child+"=1")
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("native lifecycle: %v\n%s", err, output)
		}
		return
	}

	var api native.API
	if !nativeInitAllowed() || api.Init() != 0 || !api.Valid() {
		t.Fatal("expected a complete ABI v1 table before shutdown")
	}
	if !beginNativeCall() {
		t.Fatal("native calls must be accepted before terminal native shutdown")
	}
	nativeCallWG.Done()

	// Exercise the exported callbacks with a known routable request, keeping
	// the first reply alive until after shutdown. No real host is needed.
	calls := 0
	runtimeOnce.Do(func() {
		pluginRT = routingRuntime(t, true, plugin.WithBeforeSchedulerPick(func() { calls++ }))
	})
	request := pickFixture(t)
	var held native.Buffer
	if rc := api.Call("scheduler.pick", request, len(request), &held); rc != 0 || string(held.Bytes()) != routedEnvelope || calls != 1 {
		t.Fatalf("live pick: rc %d, reply %s, router entries %d", rc, held.Bytes(), calls)
	}
	oversized := make([]byte, maxSchedulerPickBytes+1)
	for _, input := range []struct {
		raw    []byte
		length int
	}{{nil, 1}, {oversized, len(oversized)}} {
		var reply native.Buffer
		if rc := api.Call("scheduler.pick", input.raw, input.length, &reply); rc != 0 || string(reply.Bytes()) != string(unhandledEnvelope) || calls != 1 {
			t.Fatalf("invalid pick: rc %d, reply %s, router entries %d", rc, reply.Bytes(), calls)
		}
		api.Free(reply)
	}
	var empty native.Buffer
	if rc := api.Call("", nil, 0, &empty); rc == 0 || !empty.Empty() {
		t.Fatal("nil method left a dirty output buffer or succeeded")
	}
	if rc := api.Call(hostapi.MethodManagementRegister, []byte{0}, maxCGoBytesLength+1, &empty); rc == 0 || !empty.Empty() {
		t.Fatal("oversized request left a dirty output buffer or succeeded")
	}
	if rc := api.Call("scheduler.pick", nil, 0, nil); rc != 0 {
		t.Fatalf("nil output scheduler pick: rc %d", rc)
	}

	api.Shutdown()
	if nativeInitAllowed() || new(native.API).Init() == 0 {
		t.Fatal("terminal shutdown must reject initialization")
	}
	if beginNativeCall() {
		t.Fatal("native calls must be rejected after terminal native shutdown")
	}
	if rc := api.Call(hostapi.MethodManagementRegister, nil, 0, &empty); rc == 0 || !empty.Empty() {
		t.Fatal("denied management call left a dirty output buffer or succeeded")
	}

	// Unlike ordinary calls, a scheduler rejection must still return rc 0
	// and the exact decline, including for invalid input.
	before := calls
	for _, raw := range [][]byte{request, oversized} {
		var reply native.Buffer
		if rc := api.Call("scheduler.pick", raw, len(raw), &reply); rc != 0 || string(reply.Bytes()) != `{"ok":true,"result":{"handled":false}}` || calls != before {
			t.Fatalf("post-shutdown pick: rc %d, reply %s, router entries %d", rc, reply.Bytes(), calls-before)
		}
		api.Free(reply)
	}

	// Count the actual callback's hand-off to the C deallocator in this
	// isolated process. A no-op exported free must fail this test.
	realFree := freeNativeBuffer
	defer func() { freeNativeBuffer = realFree }()
	releases := 0
	freeNativeBuffer = func(ptr unsafe.Pointer) {
		if ptr == held.Pointer() {
			releases++
		}
		realFree(ptr)
	}
	api.Free(held)
	api.Free(native.Buffer{})
	if releases != 1 {
		t.Fatalf("host-held reply freed %d times after shutdown, want 1", releases)
	}
}
