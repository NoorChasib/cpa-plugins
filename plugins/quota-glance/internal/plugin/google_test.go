package plugin

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	qc "github.com/NoorChasib/cpa-plugins/plugins/quota-cache/client"
)

// Quota Cache 0.10.0 publishes the Google Cloud credit in a credit state of
// its own beside the snapshot. These test that this plugin finds it there,
// shows it as its own card, and reports it in health beside the Claude and
// OpenAI states.

// googleHealth is the parts of /health about the Google Cloud credit.
type googleHealth struct {
	GoogleMeter       meterFields       `json:"google_meter"`
	GoogleCreditState creditStateFields `json:"google_credit_state"`
}

func googleHealthOf(t *testing.T, p *Plugin) googleHealth {
	t.Helper()
	var h googleHealth
	if err := json.Unmarshal(managementGet(t, p, "/v0/management/plugins/quota-glance/health").Body, &h); err != nil {
		t.Fatal(err)
	}
	return h
}

func googleCreditsOf(doc map[string]any) (map[string]any, bool) {
	credits, ok := doc["googleCloudCredits"].(map[string]any)
	return credits, ok
}

// Health reports the Google meter and credit state as it reports the other
// two: missing on an install that lists no Cloud Billing account, which is
// no fault, then Quota Cache's figures once the state appears, and
// unreadable when it cannot be read. A write to the state alone rebuilds the
// document, and neither the Claude nor the OpenAI state's report moves with
// it.
func TestHealthReportsTheGoogleState(t *testing.T) {
	p, _, cachePath, _ := newPublishedPlugin(t)
	doc := waitForDocument(t, p, publishedDocument)
	if _, ok := doc["googleCloudCredits"]; ok {
		t.Fatalf("a Claude-only install has a Google card: %v", doc["googleCloudCredits"])
	}
	claude, _ := healthOf(t, p)
	openAI := openAIHealthOf(t, p)
	h := googleHealthOf(t, p)
	if h.GoogleCreditState.Path != qc.GoogleCreditsPath(cachePath) || h.GoogleCreditState.LastError != "missing" || h.GoogleCreditState.ComputedAt != nil ||
		h.GoogleMeter.Path != qc.GoogleMeterPath(cachePath) || h.GoogleMeter.LastError != "missing" || !h.GoogleMeter.FlushedAt.IsZero() {
		t.Fatalf("no Google state: %+v", h)
	}

	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "quota-cache", "internal", "credits", "testdata", "golden", "degraded-states.google-credits.json"))
	if err != nil {
		t.Fatal(err)
	}
	commitState(t, qc.GoogleCreditsPath(cachePath), raw)
	doc = waitForDocument(t, p, func(doc map[string]any) bool {
		_, ok := googleCreditsOf(doc)
		return ok
	})
	credits, _ := googleCreditsOf(doc)
	if credits["provider"] != qc.ProviderGoogleCloud || credits["grantModel"] != qc.CreditGrantModelStacking ||
		credits["editing"].(map[string]any)["reason"] != qc.CreditEditingQuotaCache {
		t.Fatalf("googleCloudCredits = %v", credits)
	}
	if _, ok := doc["openaiApiCredits"]; ok {
		t.Fatalf("a Google state built an OpenAI card: %v", doc["openaiApiCredits"])
	}
	h = googleHealthOf(t, p)
	computed, until := time.Date(2026, 9, 10, 4, 0, 0, 0, time.UTC), time.Date(2026, 9, 12, 0, 0, 0, 0, time.UTC)
	if s := h.GoogleCreditState; s.LastError != "" || s.ComputedAt == nil || !s.ComputedAt.Equal(computed) || s.ValidUntil == nil ||
		!s.ValidUntil.Equal(until) || s.SettingsState != "ok" || s.QuotaCacheVersion != "0.10.0" {
		t.Fatalf("Google credit state = %+v", s)
	}
	if m := h.GoogleMeter; m.LastError != "" || !m.FlushedAt.Equal(time.Date(2026, 9, 10, 3, 59, 0, 0, time.UTC)) {
		t.Fatalf("Google meter = %+v", m)
	}
	if now, _ := healthOf(t, p); !reflect.DeepEqual(now, claude) {
		t.Fatalf("the Claude state's report moved with the Google state: %+v, was %+v", now, claude)
	}
	if now := openAIHealthOf(t, p); !reflect.DeepEqual(now, openAI) {
		t.Fatalf("the OpenAI state's report moved with the Google state: %+v, was %+v", now, openAI)
	}

	commitState(t, qc.GoogleCreditsPath(cachePath), []byte(`{"schema":1,`))
	doc = waitForDocument(t, p, func(doc map[string]any) bool {
		_, ok := googleCreditsOf(doc)
		return !ok
	})
	if !publishedDocument(doc) {
		t.Fatal("an unreadable Google state took the Claude card with it")
	}
	if h = googleHealthOf(t, p); h.GoogleCreditState.LastError != "unreadable" || h.GoogleMeter.LastError != "unreadable" {
		t.Fatalf("unreadable Google state: %+v", h)
	}
}
