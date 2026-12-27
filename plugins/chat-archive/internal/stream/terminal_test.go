package stream

import (
	"bytes"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/wire"
)

func TestClaudeToolInputRequiresCompleteJSON(t *testing.T) {
	for _, tc := range []struct {
		input, want string
		bad         bool
	}{
		{`{"q":1}}`, "", true}, {`{"q":1}]`, "", true}, {`{"q":1}{}`, "", true},
		{" \n", "{}", false}, {"{\"q\":12345678901234567890} \t", `{"q":12345678901234567890}`, false},
	} {
		quoted, err := json.Marshal(tc.input)
		if err != nil {
			t.Fatal(err)
		}
		rs := feed(t, "claude", []string{
			`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","input":{}}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":` + string(quoted) + `}}`,
			`{"type":"content_block_stop","index":0}`, `{"type":"message_stop"}`}, StatusCompleted)
		if len(rs) != 1 || rs[0].TerminalStatus != StatusCompleted || slices.Contains(rs[0].Flags, wire.FlagInputParseError) != tc.bad {
			t.Errorf("input %q did not produce the expected status and flag", tc.input)
			continue
		}
		var msg struct {
			Content []struct{ Input json.RawMessage }
		}
		if err := json.Unmarshal(rs[0].Body, &msg); err != nil || len(msg.Content) != 1 {
			t.Fatalf("tool input: %v", err)
		}
		want := tc.want
		if tc.bad {
			want = string(quoted)
		}
		if got := string(msg.Content[0].Input); got != want {
			t.Errorf("input %q became %q, want %q", tc.input, got, want)
		}
	}
}

func TestTerminalEventsReleaseDecodedPayloads(t *testing.T) {
	payload := strings.Repeat("synthetic", 1<<15)
	for _, tc := range []struct{ format, first, terminal, status string }{
		{"claude", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"PAYLOAD"}}`, `{"type":"message_stop"}`, StatusCompleted},
		{"openai", `{"choices":[{"index":0,"delta":{"content":"PAYLOAD"}}]}`, "[DONE]", StatusCompleted},
		{"gemini", `{"candidates":[{"content":{"parts":[{"text":"PAYLOAD"}]}}]}`, `{"error":{"message":"terminal"}}`, StatusFailed},
	} {
		t.Run(tc.format, func(t *testing.T) {
			re := New(tc.format)
			send := func(raw string) []Response { return re.Feed(Event{Data: []byte(raw)}, t0) }
			if len(send(strings.Replace(tc.first, "PAYLOAD", payload, 1))) != 0 {
				t.Fatal("premature terminal response")
			}
			got := send(tc.terminal)
			if len(got) != 1 || got[0].TerminalStatus != tc.status || !bytes.Contains(got[0].Body, []byte(payload)) || !got[0].TerminalAt.Equal(t0) {
				t.Fatal("terminal response lost its body or status")
			}
			if !reflect.ValueOf(re).Elem().IsZero() {
				t.Error("finished receiver retained decoded state")
			}
			if len(re.Flush(StatusIncomplete, t0)) != 0 {
				t.Fatal("second flush repeated the response")
			}
			send(strings.Replace(tc.first, "PAYLOAD", "fresh", 1))
			next := send(tc.terminal)
			if len(next) != 1 || !bytes.Contains(next[0].Body, []byte("fresh")) || bytes.Contains(next[0].Body, []byte(payload)) || !bytes.Contains(got[0].Body, []byte(payload)) {
				t.Fatal("reused receiver mixed responses")
			}
		})
	}
}

func TestFlushRespectsIncompleteStop(t *testing.T) {
	for format, chunk := range map[string]string{
		"openai": `{"choices":[{"index":0,"delta":{"content":"answer"},"finish_reason":"stop"}]}`,
		"gemini": `{"candidates":[{"content":{"parts":[{"text":"answer"}]},"finishReason":"STOP"}]}`,
	} {
		for _, status := range []string{StatusIncomplete, StatusFailed, StatusCanceled, StatusCompleted} {
			got := feed(t, format, []string{chunk}, status)
			if len(got) != 1 || got[0].TerminalStatus != status || !got[0].TerminalAt.IsZero() {
				t.Errorf("%s flush %s: %+v", format, status, got)
			}
		}
	}
}
