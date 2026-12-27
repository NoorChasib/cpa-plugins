//go:build cgo

package main

import (
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/token-usage/internal/protocol"
)

type stubNativePlugin struct {
	handle   func(string, []byte) (any, error)
	shutdown func()
}

func (p stubNativePlugin) Handle(method string, raw []byte) (any, error) {
	return p.handle(method, raw)
}
func (p stubNativePlugin) Shutdown() {
	if p.shutdown != nil {
		p.shutdown()
	}
}

func TestABIEnvelopes(t *testing.T) {
	raw, err := okEnvelope(map[string]bool{"registered": true})
	if err != nil {
		t.Fatal(err)
	}
	// Check the keys CPA reads independently of the plugin's JSON tags.
	var success, failure map[string]json.RawMessage
	if err := json.Unmarshal(raw, &success); err != nil {
		t.Fatal(err)
	}
	if string(success["ok"]) != "true" || success["error"] != nil || string(success["result"]) != `{"registered":true}` {
		t.Fatalf("envelope = %s", raw)
	}
	if raw, err := okEnvelope(nil); err != nil || string(raw) != `{"ok":true,"result":null}` {
		t.Fatalf("nil success must include a result: %s %v", raw, err)
	}
	raw = errorEnvelope("rejected", "request rejected")
	if err := json.Unmarshal(raw, &failure); err != nil {
		t.Fatal(err)
	}
	var detail map[string]string
	if err := json.Unmarshal(failure["error"], &detail); err != nil {
		t.Fatal(err)
	}
	if string(failure["ok"]) != "false" || failure["result"] != nil ||
		detail["code"] != "rejected" || detail["message"] != "request rejected" {
		t.Fatalf("envelope = %s", raw)
	}
}

func TestNativeResponseBounds(t *testing.T) {
	if cliproxyPluginCall(nil, nil, 0, nil) == 0 {
		t.Fatal("accepted a null response buffer")
	}
	var response nativeBuffer
	if writeResponse(&response, nil) || response.ptr != nil || response.len != 0 {
		t.Fatal("allocated an empty native response")
	}
}

func TestABIErrorsAndPanicsDoNotEchoPayload(t *testing.T) {
	for _, panicInstead := range []bool{false, true} {
		globalMu.Lock()
		globalPlugin = stubNativePlugin{handle: func(string, []byte) (any, error) {
			if panicInstead {
				panic("secret-payload")
			}
			return nil, errors.New("secret-payload")
		}}
		globalMu.Unlock()
		globalMu.RLock()
		raw, ok := dispatch("usage.handle", nil)
		globalMu.RUnlock()
		if ok || strings.Contains(string(raw), "secret-payload") {
			t.Fatalf("unsafe result %s", raw)
		}
		cliproxyPluginShutdown()
	}
}

func TestShutdownDrainsAdmittedNativeCall(t *testing.T) {
	entered, release, stopped := make(chan struct{}), make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	globalMu.Lock()
	globalPlugin = stubNativePlugin{
		handle:   func(string, []byte) (any, error) { close(entered); <-release; return struct{}{}, nil },
		shutdown: func() { close(stopped) },
	}
	globalMu.Unlock()
	call := func() int {
		var method [len(protocol.MethodUsageHandle) + 1]nativeChar
		for i, b := range []byte(protocol.MethodUsageHandle) {
			method[i] = nativeChar(b)
		}
		var response nativeBuffer
		rc := cliproxyPluginCall(&method[0], nil, 0, &response)
		defer cliproxyPluginFree(response.ptr, response.len)
		if response.ptr == nil || response.len == 0 {
			t.Error("empty native response")
		}
		return int(rc)
	}
	callDone := make(chan int, 1)
	go func() { callDone <- call() }()
	select {
	case <-entered:
	case rc := <-callDone:
		t.Fatalf("native call returned before reaching the plugin: %d", rc)
	case <-time.After(time.Second):
		t.Fatal("native call did not reach the plugin")
	}
	if globalMu.TryLock() {
		globalMu.Unlock()
		t.Error("native call held no read lock during dispatch")
	}
	shutdownDone := make(chan struct{})
	go func() { cliproxyPluginShutdown(); close(shutdownDone) }()
	select {
	case <-stopped:
		t.Error("shutdown ran while an admitted native call was in flight")
	case <-time.After(20 * time.Millisecond):
	}
	unblock()
	select {
	case <-shutdownDone:
	case <-time.After(time.Second):
		t.Fatal("shutdown did not drain")
	}
	select {
	case rc := <-callDone:
		if rc != 0 {
			t.Fatalf("admitted call failed: %d", rc)
		}
	case <-time.After(time.Second):
		t.Fatal("admitted call did not return after shutdown drained")
	}
	select {
	case <-stopped:
	default:
		t.Fatal("shutdown did not call the plugin")
	}
	if call() == 0 {
		t.Fatal("dispatch accepted after shutdown")
	}
	cliproxyPluginShutdown() // idempotent
}
