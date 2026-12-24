package client

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"
)

// The Google Cloud credit is the monthly Google Cloud credit a Google AI Pro
// or Ultra plan grants through the Google Developer Program, applied to one
// Cloud Billing account. quota-cache tracks it beside the Claude and OpenAI
// API credits, in four files of its own next to the snapshot with the Claude
// files' schemas: a meter (GoogleMeterPath, an APIMeter LoadMeter reads), the
// billing accounts listed on its page (GoogleOrganizationsPath), their saved
// values (GoogleSettingsPath) and the published credit state
// (GoogleCreditsPath, a CreditState LoadCredits reads and CreditsAt judges).
// No Claude or OpenAI file changes, and the snapshot has no entry for a
// billing account.
//
// Unlike the other two, the credit is not replaced each month. Google grants
// it on the monthly anniversary of the first claim, each grant is valid for
// 12 months, and grants stack, so the credit state of a billing account is
// rolled forward from an AI Studio reading (CreditGrantModelStacking).
//
// The meter counts CPA's Gemini API-key traffic (gemini-api-key and
// interactions-api-key) and Vertex traffic per credential, by CPA's auth
// index: no response names a billing account. The operator assigns each
// credential to its billing account on the page, and the organizations file
// keeps the assignment. Nothing is ever sent to Google.

// ProviderGoogleCloud names a Cloud Billing account's Google Cloud credit:
// the provider of the credit document in GoogleCreditsPath. Billing accounts
// have no snapshot entry.
const ProviderGoogleCloud = "google-cloud"

// GoogleMeterPath is where quota-cache saves its Google meter for the
// snapshot at snapshotPath: the same path with a final ".json" replaced by
// ".google-meter.json", else with ".google-meter.json" appended. For
// DefaultPath it is plugins/data/quota-cache/snapshot.google-meter.json.
func GoogleMeterPath(snapshotPath string) string {
	return strings.TrimSuffix(snapshotPath, ".json") + ".google-meter.json"
}

// GoogleCreditsPath is where quota-cache saves its Google Cloud credit state
// for the snapshot at snapshotPath: the same path with a final ".json"
// replaced by ".google-credits.json", else with ".google-credits.json"
// appended. For DefaultPath it is
// plugins/data/quota-cache/snapshot.google-credits.json.
func GoogleCreditsPath(snapshotPath string) string {
	return strings.TrimSuffix(snapshotPath, ".json") + ".google-credits.json"
}

// GoogleOrganizationsPath is where quota-cache keeps the Cloud Billing
// accounts the operator edits on its page, each with the credentials whose
// traffic it pays for, for the snapshot at snapshotPath: the same path with a
// final ".json" replaced by ".google-organizations.json", else with
// ".google-organizations.json" appended. It is operator data, not cache, and
// must move with the snapshot.
func GoogleOrganizationsPath(snapshotPath string) string {
	return strings.TrimSuffix(snapshotPath, ".json") + ".google-organizations.json"
}

// GoogleSettingsPath is where quota-cache keeps the monthly credits, grant
// dates and AI Studio readings saved on its page for the Cloud Billing
// accounts, for the snapshot at snapshotPath: the same path with a final
// ".json" replaced by ".google-settings.json", else with
// ".google-settings.json" appended. It is operator data, not cache, and must
// move with the snapshot.
func GoogleSettingsPath(snapshotPath string) string {
	return strings.TrimSuffix(snapshotPath, ".json") + ".google-settings.json"
}

// googleBillingAccountShape is a Cloud Billing account ID: 18 characters, three
// groups of six letters or digits joined by dashes, as Google's own example
// 010101-F0FFF0-10XX01 is written.
var googleBillingAccountShape = regexp.MustCompile(`^[0-9A-Z]{6}-[0-9A-Z]{6}-[0-9A-Z]{6}$`)

// NormalizeGoogleBillingAccount reads a Cloud Billing account ID as typed on
// Quota Cache's page: trimmed and upper-cased, three groups of six ASCII
// letters or digits joined by dashes, 18 characters in all. False for
// anything else, a "billingAccounts/" resource name included. Like a Console
// organization id it is not a secret, and no response names it: the
// operator's assignment of credentials is what links it to traffic.
func NormalizeGoogleBillingAccount(s string) (string, bool) {
	s = strings.ToUpper(strings.TrimSpace(s))
	if !googleBillingAccountShape.MatchString(s) {
		return "", false
	}
	return s, true
}

// GoogleCreditAccountPrefix begins every Google account id, apart from
// Claude's "org-" and OpenAI's "oai-".
const GoogleCreditAccountPrefix = "gcb-"

// GoogleCreditAccount is the account id of the Cloud Billing account whose ID
// NormalizeGoogleBillingAccount returned: "gcb-" and the first 12 hex digits
// of the SHA-256 of the ID, trimmed and upper-cased. Like
// APICreditOrgAccount, it depends on nothing but the billing account, so the
// values saved on Quota Cache's page follow it through a label rename and a
// change of its credentials.
func GoogleCreditAccount(billingAccount string) string {
	// For a valid ID, trimming and upper-casing is exactly what
	// NormalizeGoogleBillingAccount does.
	sum := sha256.Sum256([]byte(strings.ToUpper(strings.TrimSpace(billingAccount))))
	return GoogleCreditAccountPrefix + hex.EncodeToString(sum[:6])
}

// googleCredentialShape is CPA's auth index as the Google meter keys a
// credential by it: 16 lower-case hex digits.
var googleCredentialShape = regexp.MustCompile(`^[0-9a-f]{16}$`)

// ValidGoogleCredential reports whether id is a credential the Google meter
// counts and a billing account may list: CPA's auth index, 16 lower-case hex
// digits. For a gemini-api-key or interactions-api-key it is the first 16 hex
// digits of a SHA-256 over the key's kind, base URL and key, and in current
// CPA the entry's connection-pool settings, so it names the key without
// revealing it, and it stays the same across restarts and edits to the
// entry's prefix, headers or proxy. Another key, base URL or connection-pool
// setting is a new credential.
func ValidGoogleCredential(id string) bool { return googleCredentialShape.MatchString(id) }

// MaxGoogleCredentials is the most credentials the Google organizations file
// lists, across every billing account, and so the most one lists. The Google
// meter links each listed credential as an organization, so this keeps it to
// as many as the Claude and OpenAI meters link, and its file within the meter
// file's caps: MaxMeterOrganizations, 16 linked and 16 dormant.
const MaxGoogleCredentials = MaxAPICreditItems

// MeterPromptOver200K is the prompt class of a Gemini request with more than
// 200,000 input tokens, cached tokens included, which Google prices higher
// for the models it prices by prompt size. Only the Google meter uses it.
const MeterPromptOver200K = "over_200k"

// MeterTierPriority is Google's Priority service tier. The Google meter's
// other tiers are Standard (""), MeterTierFlex and MeterTierUnknown.
const MeterTierPriority = "priority"

// googleLongPrompt is the prompt size, in tokens, above which Google prices a
// request to a model priced by prompt size higher: the pricing page's
// "prompts > 200k tokens", read as 200,000.
const googleLongPrompt = 200_000

// GoogleMeterPromptClass is MeterPromptOver200K when inputTokens > 200000,
// else "". inputTokens is the request's whole input as CPA reports it, cached
// tokens included.
func GoogleMeterPromptClass(inputTokens uint64) string {
	if inputTokens > googleLongPrompt {
		return MeterPromptOver200K
	}
	return ""
}

// GoogleVertexModelPrefix begins the model of every Vertex AI request the
// Google meter keeps. Vertex AI has a price list of its own, which
// quota-cache does not carry, so such usage is always listed unpriced.
const GoogleVertexModelPrefix = "vertex/"
