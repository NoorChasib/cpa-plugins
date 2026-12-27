package sanitize

import (
	"errors"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestMessageRedactsBearerTokens(t *testing.T) {
	secret := "<TEST_BEARER_TOKEN>"
	got := Message("request failed: Authorization: Bearer " + secret)
	if strings.Contains(got, secret) {
		t.Errorf("bearer token survived: %q", got)
	}
}

func TestMessageRedactsJWTs(t *testing.T) {
	jwt := strings.Join([]string{"eyJdummy", "testpart", "signature"}, ".")
	got := Message("token " + jwt + " rejected")
	if strings.Contains(got, jwt) {
		t.Errorf("jwt survived: %q", got)
	}
}

func TestMessageRedactsAPIKeys(t *testing.T) {
	key := "sk-" + strings.Repeat("test", 3)
	got := Message("bad key " + key)
	if strings.Contains(got, key) {
		t.Errorf("api key survived: %q", got)
	}
}

func TestMessageStripsQueryStrings(t *testing.T) {
	secret := "<TEST_QUERY_VALUE>"
	got := Message("GET https://api.example.com/usage?access_token=" + secret + " failed")
	if strings.Contains(got, secret) {
		t.Errorf("query string survived: %q", got)
	}
	if !strings.Contains(got, "https://api.example.com/usage") {
		t.Errorf("base URL lost: %q", got)
	}
}

func TestMessageRedactsLongTokenRuns(t *testing.T) {
	long := strings.Repeat("Ab1", 20) // 60 chars of token-ish material
	got := Message("blob " + long + " end")
	if strings.Contains(got, long) {
		t.Errorf("long token run survived: %q", got)
	}
}

func TestMessageKeepsOrdinaryText(t *testing.T) {
	msg := "claude usage endpoint returned HTTP 429"
	if got := Message(msg); got != msg {
		t.Errorf("ordinary message mangled: %q", got)
	}
}

func TestErrorNil(t *testing.T) {
	if got := Error(nil); got != "" {
		t.Errorf("Error(nil) = %q", got)
	}
	if got := Error(errors.New("plain failure")); got != "plain failure" {
		t.Errorf("Error = %q", got)
	}
}

func TestMessageTruncationKeepsWholeRunes(t *testing.T) {
	// The ASCII prefixes put the 240-byte cut inside the three- and
	// four-byte runes. Preserve the entire prefix that fits.
	for _, tc := range []struct{ name, input, prefix string }{
		{"ASCII", strings.Repeat("x ", 400), strings.Repeat("x ", 120)},
		{"two-byte runes", strings.Repeat("é", 400), strings.Repeat("é", 120)},
		{"three-byte runes", "x" + strings.Repeat("日", 200), "x" + strings.Repeat("日", 79)},
		{"four-byte runes", "xy" + strings.Repeat("𝄞", 200), "xy" + strings.Repeat("𝄞", 59)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Message(tc.input)
			if got != tc.prefix+"..." {
				t.Errorf("truncation lost the expected prefix or marker: %q", got)
			}
			if limit := min(250, maxMessageLength+len("...")); len(got) > limit {
				t.Errorf("truncated message is %d bytes, want at most %d", len(got), limit)
			}
			if !utf8.ValidString(got) || strings.ContainsRune(got, utf8.RuneError) {
				t.Errorf("truncation split a rune: %q", got)
			}
		})
	}
}

func TestMessageByteLimit(t *testing.T) {
	for _, n := range []int{239, 240, 241} {
		input := strings.Repeat("!", n)
		want := input
		if n > 240 {
			want = input[:240] + "..."
		}
		if got := Message(input); got != want {
			t.Errorf("%d bytes: got %q, want %q", n, got, want)
		}
	}
}
