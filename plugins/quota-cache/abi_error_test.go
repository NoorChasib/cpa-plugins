package main

import (
	"encoding/json"
	"errors"
	"testing"
	"testing/synctest"

	pluginimpl "github.com/NoorChasib/cpa-plugins/plugins/quota-cache/internal/plugin"
	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/internal/protocol"
)

func TestLifecycleErrorsKeepSafeDiagnosticsAndRedactUnknownDetails(t *testing.T) {
	for _, safe := range []string{"cache path changes require native restart", "cache directory must be private (0700)", "another quota-cache writer owns this path"} {
		if sanitizeError(errors.New(safe)) != safe {
			t.Fatal("safe diagnostic was hidden")
		}
	}
	if sanitizeError(errors.New("access_token=private-canary /private/path")) != "quota cache request failed" {
		t.Fatal("private error escaped")
	}
}

// A method this version does not handle, such as one a newer CPA sends, is
// answered unknown_method, not a plugin failure. The method name is wire input
// and is not echoed: the message stays the fixed one.
func TestAnUnknownMethodAnswersUnknownMethodWithAFixedMessage(t *testing.T) {
	_, err := handleGuarded(pluginimpl.New(nil), "plugin.not-yet/access_token=private-canary", nil)
	if err == nil {
		t.Fatal("an unknown method was handled")
	}
	failure := decodeCallError(t, callErrorEnvelope(err))
	if failure.Code != "unknown_method" || failure.Message != "quota cache request failed" {
		t.Fatalf("error = %+v, want unknown_method with the fixed message", failure)
	}
	// The other failures keep their codes.
	if failure := decodeCallError(t, callErrorEnvelope(errPluginPanic)); failure.Code != "plugin_panic" {
		t.Fatalf("panic = %+v", failure)
	}
	if failure := decodeCallError(t, callErrorEnvelope(errors.New("cache lock unavailable"))); failure.Code != "plugin_error" || failure.Message != "cache lock unavailable" {
		t.Fatalf("failure = %+v", failure)
	}
}

func decodeCallError(t *testing.T, raw []byte) protocol.EnvelopeError {
	t.Helper()
	var envelope protocol.Envelope
	if err := json.Unmarshal(raw, &envelope); err != nil || envelope.OK || envelope.Error == nil {
		t.Fatalf("envelope = %s, %v", raw, err)
	}
	return *envelope.Error
}

func TestSuccessEnvelopeKeepsExplicitResult(t *testing.T) {
	for _, tc := range []struct {
		result any
		want   string
	}{
		{nil, `{"ok":true,"result":null}`},
		{struct{}{}, `{"ok":true,"result":{}}`},
		{[]byte("ABC"), `{"ok":true,"result":"QUJD"}`},
		{json.RawMessage(`{ "amount": 1234567890123456789, "active": false }`), `{"ok":true,"result":{"amount":1234567890123456789,"active":false}}`},
	} {
		raw, err := okEnvelope(tc.result)
		if err != nil || string(raw) != tc.want {
			t.Errorf("%T: %s, %v, want %s", tc.result, raw, err, tc.want)
		}
	}
	for _, bad := range []any{make(chan int), json.RawMessage(`{`)} {
		if raw, err := okEnvelope(bad); err == nil || raw != nil {
			t.Errorf("%T produced a success: %s, %v", bad, raw, err)
		}
	}
}

func TestHostCallDrainWaitsForEveryAdmittedCallback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var gate hostCallGate
		begin := func() func() {
			t.Helper()
			done, ok := gate.begin()
			if !ok || done == nil {
				t.Fatal("callback refused before shutdown")
			}
			return done
		}
		first, last := begin(), begin()
		gate.stopAccepting()
		if done, ok := gate.begin(); ok || done != nil {
			t.Fatal("callback admitted during shutdown")
		}
		drained := make(chan struct{})
		go func() { gate.wait(); close(drained) }()
		first()
		synctest.Wait()
		select {
		case <-drained:
			t.Fatal("host table released while a callback was still active")
		default:
		}
		last()
		<-drained
		gate.reset()
		done := begin()
		done()
		gate.wait()
	})
}
