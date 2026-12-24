package client

import (
	"math"
	"regexp"
	"strings"
	"testing"
)

// A Cloud Billing account ID is read as Google writes one, 010101-F0FFF0-10XX01:
// trimmed, upper-cased, three groups of six letters or digits. Anything else,
// a resource name included, is refused whole.
func TestNormalizeGoogleBillingAccount(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"010101-F0FFF0-10XX01", "010101-F0FFF0-10XX01"},
		{"010101-f0fff0-10xx01", "010101-F0FFF0-10XX01"},
		{"  012345-567890-ABCDEF\n", "012345-567890-ABCDEF"},
		{"\t000000-000000-000000 ", "000000-000000-000000"},
	} {
		got, ok := NormalizeGoogleBillingAccount(tc.in)
		if !ok || got != tc.want {
			t.Errorf("NormalizeGoogleBillingAccount(%q) = %q, %v; want %q", tc.in, got, ok, tc.want)
			continue
		}
		if again, ok := NormalizeGoogleBillingAccount(got); !ok || again != got {
			t.Errorf("NormalizeGoogleBillingAccount(%q) = %q, %v; not stable", got, again, ok)
		}
	}
	for _, bad := range []string{
		"", "   ",
		"billingAccounts/012345-567890-ABCDEF",
		"012345567890ABCDEF",
		"012345-567890-ABCDE",
		"012345-567890-ABCDEFG",
		"0123456-67890-ABCDEF",
		"012345_567890_ABCDEF",
		"012345 567890 ABCDEF",
		"012345-567890-ABCDÉF",
		"012345-567890-ABC\x00EF",
		"０12345-567890-ABCDEF",
		"012345-567890-ABCDEF,012345-567890-ABCDEF",
	} {
		if got, ok := NormalizeGoogleBillingAccount(bad); ok || got != "" {
			t.Errorf("NormalizeGoogleBillingAccount(%q) = %q, %v; want refused", bad, got, ok)
		}
	}
}

// A billing account's account id is the hash of its ID, in any case, and
// cannot be read back. Its prefix keeps it apart from Claude's and OpenAI's.
func TestGoogleCreditAccount(t *testing.T) {
	if GoogleCreditAccountPrefix != "gcb-" {
		t.Fatalf("GoogleCreditAccountPrefix = %q", GoogleCreditAccountPrefix)
	}
	for id, want := range map[string]string{
		"010101-F0FFF0-10XX01": "gcb-be8f20d6e234",
		"012345-567890-ABCDEF": "gcb-a43bbd3a25b9",
	} {
		for _, spelling := range []string{id, strings.ToLower(id), " " + id + "\n"} {
			if got := GoogleCreditAccount(spelling); got != want {
				t.Errorf("GoogleCreditAccount(%q) = %q, want %q", spelling, got, want)
			}
		}
		account := GoogleCreditAccount(id)
		if !regexp.MustCompile(`^gcb-[0-9a-f]{12}$`).MatchString(account) {
			t.Errorf("account = %q", account)
		}
		for _, part := range strings.Split(id, "-") {
			if strings.Contains(strings.ToUpper(account), part) {
				t.Errorf("%q leaked into the account id %q", part, account)
			}
		}
		if account == APICreditOrgAccount(id) || account == OpenAICreditOrgAccount(id) {
			t.Errorf("%s is another provider's account too", account)
		}
	}
}

// The four Google files sit beside the snapshot under its name, apart from
// every Claude and OpenAI file.
func TestGooglePaths(t *testing.T) {
	for in, want := range map[string][4]string{
		DefaultPath: {
			"plugins/data/quota-cache/snapshot.google-meter.json", "plugins/data/quota-cache/snapshot.google-credits.json",
			"plugins/data/quota-cache/snapshot.google-organizations.json", "plugins/data/quota-cache/snapshot.google-settings.json",
		},
		"/data/cache.json": {"/data/cache.google-meter.json", "/data/cache.google-credits.json", "/data/cache.google-organizations.json", "/data/cache.google-settings.json"},
		"/data/snapshot":   {"/data/snapshot.google-meter.json", "/data/snapshot.google-credits.json", "/data/snapshot.google-organizations.json", "/data/snapshot.google-settings.json"},
	} {
		for i, path := range []func(string) string{GoogleMeterPath, GoogleCreditsPath, GoogleOrganizationsPath, GoogleSettingsPath} {
			if got := path(in); got != want[i] {
				t.Errorf("path %d of %q = %q, want %q", i, in, got, want[i])
			}
		}
		others := map[string]bool{MeterPath(in): true, CreditsPath(in): true, OrganizationsPath(in): true,
			OpenAIMeterPath(in): true, OpenAICreditsPath(in): true, OpenAIOrganizationsPath(in): true, OpenAISettingsPath(in): true}
		for _, path := range want {
			if others[path] {
				t.Errorf("%q is another lane's file's path too", path)
			}
		}
	}
}

// A credential is CPA's auth index exactly: 16 lower-case hex digits.
func TestValidGoogleCredential(t *testing.T) {
	for id, want := range map[string]bool{
		"3a2459eb8a461103": true, "a1d7632fe310da41": true, "0000000000000000": true,
		"3A2459EB8A461103": false, "3a2459eb8a46110": false, "3a2459eb8a4611030": false, " 3a2459eb8a461103": false,
		"3a2459eb8a46110g": false, "gemini:apikey:5f7c5ed3e021": false, "": false,
	} {
		if got := ValidGoogleCredential(id); got != want {
			t.Errorf("ValidGoogleCredential(%q) = %v, want %v", id, got, want)
		}
	}
	if MaxGoogleCredentials != 16 {
		t.Errorf("MaxGoogleCredentials = %d", MaxGoogleCredentials)
	}
	// Every credential listed is a linked organization of the Google meter,
	// which keeps as many dormant: the meter file's cap holds both.
	if 2*MaxGoogleCredentials > MaxMeterOrganizations {
		t.Errorf("%d credentials, linked and dormant, pass the meter file's %d organizations", 2*MaxGoogleCredentials, MaxMeterOrganizations)
	}
}

// A long prompt is over 200,000 input tokens, not 200×1024, whatever the
// model; the names are the meter file's.
func TestGoogleMeterPromptClass(t *testing.T) {
	if MeterPromptOver200K != "over_200k" || MeterTierPriority != "priority" || GoogleVertexModelPrefix != "vertex/" {
		t.Fatalf("names %q %q %q", MeterPromptOver200K, MeterTierPriority, GoogleVertexModelPrefix)
	}
	for _, tc := range []struct {
		tokens uint64
		want   string
	}{
		{0, ""},
		{200_000, ""},
		{200_001, MeterPromptOver200K},
		{200 * 1024, MeterPromptOver200K},
		{math.MaxUint64, MeterPromptOver200K},
	} {
		if got := GoogleMeterPromptClass(tc.tokens); got != tc.want {
			t.Errorf("GoogleMeterPromptClass(%d) = %q, want %q", tc.tokens, got, tc.want)
		}
	}
	if got := OpenAIMeterPromptClass(250_000); got != "" {
		t.Errorf("OpenAI's class of a Google long prompt = %q", got)
	}
}
