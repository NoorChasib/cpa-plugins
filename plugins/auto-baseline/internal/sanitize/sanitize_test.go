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

func TestMessageTruncates(t *testing.T) {
	exact := strings.Repeat("x.", 120)
	if got := Message(exact); got != exact {
		t.Errorf("exact limit = %q", got)
	}
	if got := Message(strings.Repeat("x ", 400)); got != strings.Repeat("x ", 120)+"..." {
		t.Errorf("ASCII prefix = %q", got)
	}
}

func TestMessageKeepsOrdinaryText(t *testing.T) {
	msg := "config file is not writable by the CPA process"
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
	// A leading ASCII offset places the byte cap inside the next rune.
	for name, tc := range map[string]struct{ input, prefix string }{
		"two-byte runes":   {strings.Repeat("é", 400), strings.Repeat("é", 120)},
		"three-byte runes": {"x" + strings.Repeat("日", 200), "x" + strings.Repeat("日", 79)},
		"four-byte runes":  {"xy" + strings.Repeat("𝄞", 200), "xy" + strings.Repeat("𝄞", 59)},
	} {
		t.Run(name, func(t *testing.T) {
			got := Message(tc.input)
			if got != tc.prefix+"..." {
				t.Errorf("truncation = %q, want %q", got, tc.prefix+"...")
			}
			if !utf8.ValidString(got) || strings.ContainsRune(got, utf8.RuneError) {
				t.Errorf("truncation split a rune: %q", got)
			}
		})
	}
}
