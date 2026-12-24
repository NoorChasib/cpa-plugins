package plugin

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/client"
	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/internal/protocol"
	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/internal/settings"
)

// The Cloud Billing accounts these tests list, and the credentials of CPA
// v8.1.30's Gemini records: gemini-api-key A's success, gemini-api-key B's
// 402, and the interactions-api-key's success.
const (
	ultraBilling = "010101-F0FFF0-10XX01"
	sideBilling  = "012345-567890-ABCDEF"
	geminiKeyA   = "3a2459eb8a461103"
	geminiKeyB   = "a213c14d9f327e2e"
	interactions = "a1d7632fe310da41"
)

var ultraAccount = client.GoogleCreditAccount(ultraBilling)

const googleCounting = "quota-cache Google meter counting Gemini API-key traffic"

func geminiRecord(t *testing.T) []byte {
	return meterFixture(t, "usage-record-gemini-v8.1.30.json")
}

func gemini402(t *testing.T) []byte {
	return meterFixture(t, "usage-record-gemini-402-v8.1.30.json")
}

func interactionsRecord(t *testing.T) []byte {
	return meterFixture(t, "usage-record-gemini-interactions-v8.1.30.json")
}

var requestedAt = regexp.MustCompile(`"RequestedAt":"[^"]*"`)

// recordAt is record requested at at.
func recordAt(t *testing.T, record []byte, at time.Time) []byte {
	t.Helper()
	out := requestedAt.ReplaceAll(record, []byte(`"RequestedAt":"`+at.Format(time.RFC3339Nano)+`"`))
	if string(out) == string(record) {
		t.Fatal("the record has no RequestedAt")
	}
	return out
}

// googleParts is the running cache's Google lane.
func (p *meterPlugin) googleParts() laneParts {
	p.t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	parts := p.google.partsLocked()
	if parts.store == nil || parts.organizations == nil || parts.publisher == nil {
		p.t.Fatal("the cache is not running")
	}
	return parts
}

// googleOrganizationOps sends one Google billing accounts batch from the
// current revision and requires it to be accepted.
func (p *meterPlugin) googleOrganizationOps(ops ...map[string]any) map[string]any {
	p.t.Helper()
	revision := settings.RevisionText(p.googleParts().organizations.Current().Revision)
	code, body, _ := p.post(map[string]any{"kind": settings.KindGoogleOrganizations, "baseRevision": revision, "ops": ops})
	if code != http.StatusOK {
		p.t.Fatalf("Google billing accounts batch %v: %d %v", ops, code, body)
	}
	return body
}

func googleAddOp(label, billing string, credentials ...string) map[string]any {
	op := addOp(label, billing)
	if credentials != nil {
		op["credentials"] = credentials
	}
	return op
}

func googleCredentialsOp(billing string, credentials ...string) map[string]any {
	if credentials == nil {
		credentials = []string{}
	}
	return map[string]any{"op": settings.OpCredentials, "id": client.GoogleCreditAccount(billing), "credentials": credentials}
}

// googleMeterFile is the Google meter file, nil when there is none.
func (p *meterPlugin) googleMeterFile() *client.APIMeter {
	p.t.Helper()
	meter, err := client.LoadMeter(client.GoogleMeterPath(p.path))
	if errors.Is(err, client.ErrMeterMissing) {
		return nil
	}
	if err != nil {
		p.t.Fatalf("Google meter file: %v", err)
	}
	return meter
}

// googleCreditsFile is the Google credit state file, nil when there is none.
func (p *meterPlugin) googleCreditsFile() *client.CreditState {
	p.t.Helper()
	state, err := client.LoadCredits(client.GoogleCreditsPath(p.path))
	if errors.Is(err, client.ErrCreditsMissing) {
		return nil
	}
	if err != nil {
		p.t.Fatalf("Google credits file: %v", err)
	}
	return state
}

// googlePublished publishes the Google lane now and returns its credit state
// file, nil when there is none.
func (p *meterPlugin) googlePublished() *client.CreditState {
	p.t.Helper()
	p.googleParts().publisher.PublishNow()
	return p.googleCreditsFile()
}

// googleFiles names every snapshot.google-*.json file beside the snapshot.
func (p *meterPlugin) googleFiles() []string {
	p.t.Helper()
	matches, err := filepath.Glob(filepath.Join(filepath.Dir(p.path), "snapshot.google-*"))
	if err != nil {
		p.t.Fatal(err)
	}
	names := []string{}
	for _, match := range matches {
		names = append(names, filepath.Base(match))
	}
	return names
}

// wantGoogleItems requires an answer's billing accounts to be the ones given,
// in order, each with its Google account id and its credentials.
func wantGoogleItems(t *testing.T, name string, organizations any, want ...googleItem) {
	t.Helper()
	listed, _ := organizations.([]any)
	if len(listed) != len(want) {
		t.Fatalf("%s: billing accounts %v, want %v", name, organizations, want)
	}
	for i, w := range want {
		item, _ := listed[i].(map[string]any)
		id, _ := item["id"].(string)
		credentials := anyStrings(item["credentials"])
		if item["organization_id"] != w.billing || id != client.GoogleCreditAccount(w.billing) || !regexp.MustCompile(`^gcb-[0-9a-f]{12}$`).MatchString(id) ||
			!slices.Equal(credentials, w.credentials) || item["credentials"] == nil {
			t.Fatalf("%s: billing account %d %v, want %+v", name, i, item, w)
		}
	}
}

type googleItem struct {
	billing     string
	credentials []string
}

// Every usage record CPA sends is offered to all three meters, and each keeps
// only its own source's: the Google meter counts the Gemini records of the
// credentials a billing account lists, notes the rest as seen in traffic, and
// never the Claude or OpenAI ones.
func TestUsageRecordsReachAllThreeMeters(t *testing.T) {
	p := newMeterPlugin(t)
	p.writeOrganizations([2]string{"sierra", fakeOrgA})
	p.writeOpenAIOrganizations([2]string{"pro", proSlug})
	p.configure(protocol.MethodPluginRegister, "")
	p.googleOrganizationOps(googleAddOp("Ultra", ultraBilling, geminiKeyA, geminiKeyB))
	for _, record := range [][]byte{goldenRecord(t), openAIRecord(t), geminiRecord(t), gemini402(t), interactionsRecord(t)} {
		p.usage(record)
	}
	p.Shutdown()
	if claude := p.meterFile(); claude.Received != 5 || claude.Counted != 1 {
		t.Fatalf("the Claude meter: %+v", claude)
	}
	if openAI := p.openAIMeterFile(); openAI.Received != 5 || openAI.Counted != 1 {
		t.Fatalf("the OpenAI meter: %+v", openAI)
	}
	google := p.googleMeterFile()
	if google == nil || google.Received != 5 || google.Counted != 2 || !slices.Equal(slices.Sorted(maps.Keys(google.Organizations)), []string{geminiKeyA, geminiKeyB}) ||
		len(google.Unlinked) != 1 || google.Unlinked[0].OrganizationID != interactions || len(google.Auths) != 0 || len(google.AuthIDs) != 0 {
		t.Fatalf("the Google meter: %+v", google)
	}
	a, b := google.Organizations[geminiKeyA], google.Organizations[geminiKeyB]
	if len(a.Days) != 1 || a.Days[0].Usage[0] != (client.MeterUsage{Model: "gemini-2.5-pro", Requests: 1, Input: 1186, Output: 573, CacheRead: 11264}) ||
		b.Refusals != 1 || b.LastRefusalAt == nil {
		t.Fatalf("the credentials: %+v %+v", a, b)
	}
}

// With no billing account listed the Google meter still runs while the cache
// does: it counts nothing, notes each credential it sees, and writes no file
// until it has noted one, nor does the lane publish a state. Listing a
// billing account with a seen credential links that credential in the same
// meter; removing the last leaves it watching.
func TestTheGoogleMeterWatchesWithNoBillingAccountListed(t *testing.T) {
	p := newMeterPlugin(t)
	p.configure(protocol.MethodPluginRegister, "")
	if p.google.meter.Load() == nil || p.claude.meter.Load() != nil {
		t.Fatalf("with nothing listed: Google meter %v, Claude meter %v", p.google.meter.Load(), p.claude.meter.Load())
	}
	if said := p.said(googleCounting); said != 1 {
		t.Fatalf("said %d times that the Google meter is counting", said)
	}
	p.usage(goldenRecord(t))
	p.usage(openAIRecord(t))
	p.quiesce()
	if files := p.googleFiles(); len(files) != 0 {
		t.Fatalf("with nothing seen, wrote %v", files)
	}

	p.configure(protocol.MethodPluginRegister, "")
	p.usage(geminiRecord(t))
	p.usage(interactionsRecord(t))
	p.quiesce()
	file := p.googleMeterFile()
	if file == nil || file.Counted != 0 || len(file.Organizations) != 0 || file.StopReason != client.MeterStopQuiesce || len(file.Unlinked) != 2 {
		t.Fatalf("after two credentials were seen: %+v", file)
	}
	if files := p.googleFiles(); !slices.Equal(files, []string{"snapshot.google-meter.json"}) {
		t.Fatalf("files %v", files)
	}

	p.configure(protocol.MethodPluginRegister, "")
	watching := p.google.meter.Load()
	if watching == nil {
		t.Fatal("no Google meter")
	}
	// The status shows the credentials seen, for the page to offer, and no
	// Google state.
	status := p.statusOf()
	if meter, _ := status["google_meter"].(map[string]any); len(meter["unlinked"].([]any)) != 2 || status["google_credits"] != nil {
		t.Fatalf("status google_meter %v, google_credits %v", status["google_meter"], status["google_credits"])
	}
	// Assigning one links it in the same meter and drops it from the seen
	// list; a billing account with no credential links nothing.
	p.googleOrganizationOps(googleAddOp("Ultra", ultraBilling), googleAddOp("Side", sideBilling))
	p.googleOrganizationOps(googleCredentialsOp(ultraBilling, geminiKeyA))
	if p.google.meter.Load() != watching {
		t.Fatal("assigning a credential replaced the meter")
	}
	p.usage(geminiRecord(t))
	p.googleOrganizationOps(map[string]any{"op": settings.OpRemove, "id": ultraAccount}, map[string]any{"op": settings.OpRemove, "id": client.GoogleCreditAccount(sideBilling)})
	if p.google.meter.Load() != watching {
		t.Fatal("removing the last billing account stopped the meter")
	}
	p.configure(protocol.MethodPluginReconfigure, "enabled: false\n")
	if p.google.meter.Load() != nil {
		t.Fatal("the Google meter outlived the cache")
	}
	file = p.googleMeterFile()
	a, kept := file.Organizations[geminiKeyA]
	if file.StopReason != client.MeterStopDisabled || !kept || a.UnlinkedAt == nil || file.Counted != 1 || len(file.Unlinked) != 1 || file.Unlinked[0].OrganizationID != interactions {
		t.Fatalf("after disabled: %+v", file)
	}
}

// The save route takes the Google cards' kinds with the same checks, codes
// and answers as the others', on the Google files: the billing accounts card
// answers with Google account ids and each account's credentials, refuses a
// credential that is not an auth index or is another account's, or a 17th
// across every billing account, which the Google meter could not link, and a
// row of one lane is not editable on another's card. A new reading stores the
// billing account and the merged baseline of its credentials.
func TestGoogleSaveRoute(t *testing.T) {
	p := newRoutePlugin(t)
	googleOrganizations := func(base string, ops ...map[string]any) map[string]any {
		return map[string]any{"kind": settings.KindGoogleOrganizations, "baseRevision": base, "ops": ops}
	}
	body := p.googleOrganizationOps(googleAddOp("Ultra", strings.ToLower(ultraBilling), geminiKeyB, geminiKeyA), googleAddOp("Side", sideBilling))
	wantGoogleItems(t, "the add", body["organizations"], googleItem{ultraBilling, []string{geminiKeyA, geminiKeyB}}, googleItem{sideBilling, []string{}})
	read, _ := body["revision"].(string)
	fifteen := []string{}
	for i := range 15 {
		fifteen = append(fifteen, fmt.Sprintf("c0ffee%010x", i))
	}
	for _, tc := range []struct {
		name, code, field string
		op                map[string]any
	}{
		{"a 17th credential across billing accounts", settings.CodeInvalidCredentials, "credentials", googleCredentialsOp(sideBilling, fifteen...)},
		{"a 17th credential on an add", settings.CodeInvalidCredentials, "credentials", googleAddOp("Other", "0A1B2C-3D4E5F-6A7B8C", fifteen...)},
		{"a billing id of the wrong shape", settings.CodeInvalidOrganizationID, "organizationId", googleAddOp("Other", "billingAccounts/"+ultraBilling)},
		{"a billing id listed already", settings.CodeDuplicateOrganization, "organizationId", googleAddOp("Again", ultraBilling)},
		{"a credential that is no auth index", settings.CodeInvalidCredentials, "credentials", googleCredentialsOp(sideBilling, "AIzaSy-not-an-index")},
		{"another account's credential", settings.CodeDuplicateCredential, "credentials", googleCredentialsOp(sideBilling, geminiKeyA)},
		{"an OpenAI account id", settings.CodeUnknownID, "id", map[string]any{"op": settings.OpRemove, "id": proAccount}},
	} {
		if answer := p.wantError(tc.name, http.StatusBadRequest, tc.code, googleOrganizations(read, tc.op)); answer["op"] != 0.0 || answer["field"] != tc.field {
			t.Fatalf("%s: %v", tc.name, answer)
		}
	}
	p.wantError("credentials on the OpenAI card", http.StatusBadRequest, "invalid_request",
		map[string]any{"kind": settings.KindOpenAIOrganizations, "baseRevision": "", "ops": []any{googleCredentialsOp(sideBilling, interactions)}})
	p.wantError("a billing id on Claude's card", http.StatusBadRequest, settings.CodeInvalidOrganizationID,
		map[string]any{"kind": settings.KindOrganizations, "baseRevision": p.organizationsRevision(), "ops": []any{addOp("Ultra", ultraBilling)}})
	body = p.googleOrganizationOps(googleCredentialsOp(sideBilling, interactions))
	wantGoogleItems(t, "the credentials", body["organizations"], googleItem{ultraBilling, []string{geminiKeyA, geminiKeyB}}, googleItem{sideBilling, []string{interactions}})
	conflict := p.wantError("a stale batch", http.StatusConflict, "conflict", googleOrganizations(read, googleAddOp("Late", "0A1B2C-3D4E5F-6A7B8C")))
	wantGoogleItems(t, "the conflict", conflict["organizations"], googleItem{ultraBilling, []string{geminiKeyA, geminiKeyB}}, googleItem{sideBilling, []string{interactions}})
	raw, _ := os.ReadFile(client.GoogleOrganizationsPath(p.path))
	if !strings.Contains(string(raw), `"credentials": [`) {
		t.Fatalf("the Google organizations file %s", raw)
	}
	if raw, _ := os.ReadFile(client.OrganizationsPath(p.path)); strings.Contains(string(raw), "credentials") {
		t.Fatal("Claude's organizations file has credentials")
	}

	// The Google Cloud credit card. Its traffic first, an hour ago, so a
	// reading has a baseline: the meter saves at its stop.
	sent := time.Now().UTC().Add(-time.Hour)
	p.usage(recordAt(t, geminiRecord(t), sent))
	p.usage(recordAt(t, gemini402(t), sent))
	p.quiesce()
	p.configure(protocol.MethodPluginRegister, "")
	p.published()
	p.googlePublished()
	renews := time.Now().UTC().AddDate(0, 0, -2).Format(time.DateOnly)
	code, body, _ := p.post(batchOf(settings.KindGoogleCloudCredits, creditRow(ultraAccount, "", "100", renews, nil)))
	block, _ := body["settings"].(map[string]any)[ultraAccount].(map[string]any)
	saved, _ := body["revision"].(string)
	if code != http.StatusOK || block["monthlyUsd"] != "100" || block["revision"] != saved {
		t.Fatalf("Ultra's credit: %d %v", code, body)
	}
	p.wantError("Claude's account on the Google card", http.StatusConflict, "not_editable",
		batchOf(settings.KindGoogleCloudCredits, creditRow(alphaAccount, "", "300", nil, nil)))
	p.wantError("the Google account on the OpenAI card", http.StatusConflict, "not_editable",
		batchOf(settings.KindOpenAIAPICredits, creditRow(ultraAccount, "", "300", nil, nil)))
	p.wantError("the Google account on Claude's card", http.StatusConflict, "not_editable",
		batchOf(settings.KindAPICredits, creditRow(ultraAccount, "", "300", nil, nil)))
	// A reading stores the billing account the published state names, and
	// takes its baseline from both credentials.
	at := time.Now().UTC().Add(-time.Minute)
	if code, body, _ := p.post(batchOf(settings.KindGoogleCloudCredits, creditRow(ultraAccount, saved, "100", renews, readingOf("640.25", at)))); code != http.StatusOK {
		t.Fatalf("Ultra's reading: %d %v", code, body)
	}
	reading := p.googleParts().store.Current().APICredits[ultraAccount].Reading
	if reading == nil || reading.OrganizationID != ultraBilling || reading.RemainingUSD != "640.25" {
		t.Fatalf("the stored reading %+v", reading)
	}
	// The baseline is both credentials' hours of the reading's day through its
	// own, since it is taken now, merged, as the meter saved them; an hour ago
	// is among them unless the day began since.
	meter := p.googleMeterFile()
	want := []client.MeterUsage{}
	for _, credential := range []string{geminiKeyA, geminiKeyB} {
		usage, _ := meter.Organizations[credential].UsageInHours(client.MeterDayStart(at), client.MeterHourStart(at).Add(time.Hour), meter.FlushedAt)
		for _, u := range usage {
			want = client.MergeMeterUsage(want, u)
		}
	}
	if !slices.Equal(reading.Baseline.Usage, want) {
		t.Fatalf("the baseline %+v, want %+v", reading.Baseline.Usage, want)
	}
	if !client.MeterHourStart(sent).Before(client.MeterDayStart(at)) && len(want) != 2 {
		t.Fatalf("an hour ago is not in the baseline: %+v", want)
	}
	account := accountIn(t, p.googleCreditsFile(), ultraAccount)
	if account.Settings.Reading == nil || account.Basis != client.CreditBasisReading || account.Available == nil || account.OrganizationID != ultraBilling {
		t.Fatalf("published %+v", account)
	}
	for _, path := range []string{settings.FilePath(p.path), client.OpenAISettingsPath(p.path)} {
		if raw, _ := os.ReadFile(path); strings.Contains(string(raw), "gcb-") {
			t.Fatalf("a Google value reached %s", filepath.Base(path))
		}
	}

	// A Google settings file that cannot be read refuses only the Google
	// credit card.
	saved = settings.RevisionText(p.googleParts().store.Current().Revision)
	writeFile(t, client.GoogleSettingsPath(p.path), []byte(`{"schema":2}`))
	p.googleParts().publisher.tick(time.Now().UTC())
	p.wantError("the Google settings unreadable", http.StatusServiceUnavailable, "settings_unavailable",
		batchOf(settings.KindGoogleCloudCredits, creditRow(ultraAccount, saved, "40", nil, nil)))
	if editor := p.statusOf()["google_editor"].(map[string]any); editor["available"] != false || editor["reason"] != client.CreditEditingSettingsUnreadable {
		t.Fatalf("the Google editor %v", editor)
	}
	if code, body, _ := p.post(batchOf(settings.KindAPICredits, creditRow(alphaAccount, "", "300", nil, nil))); code != http.StatusOK {
		t.Fatalf("Claude's credit: %d %v", code, body)
	}
	p.configure(protocol.MethodPluginReconfigure, "")
	if said := p.said("quota-cache cannot read its saved Google Cloud credit settings; none apply until the file is moved aside"); said != 1 {
		t.Fatalf("warned %d times about the Google settings file", said)
	}

	// The lane logs its own lines, with kinds, counts and account ids, and
	// never a billing account, a label, a credential or an amount.
	changes := []map[string]any{}
	kinds := []any{}
	for _, line := range p.host.logged() {
		switch line.message {
		case "quota-cache Google billing accounts changed":
			changes = append(changes, line.fields)
		case "quota-cache settings changed":
			kinds = append(kinds, line.fields["kind"])
		}
	}
	if len(changes) != 2 || changes[0]["added"] != 2 || changes[0]["credentials"] != 0 || changes[1]["credentials"] != 1 {
		t.Fatalf("Google billing accounts changes %v", changes)
	}
	if want := []any{settings.KindGoogleCloudCredits, settings.KindGoogleCloudCredits, settings.KindAPICredits}; !slices.Equal(kinds, want) {
		t.Fatalf("settings changes %v, want %v", kinds, want)
	}
	p.noValueLogged(ultraBilling, sideBilling, geminiKeyA, geminiKeyB, interactions, "640.25", "Ultra")
	for _, line := range p.host.logged() {
		if line.message == "quota-cache organizations changed" || line.message == "quota-cache OpenAI organizations changed" {
			if _, has := line.fields["credentials"]; has {
				t.Fatalf("%q logs credentials", line.message)
			}
		}
	}
}

// A new reading's baseline is the merged usage of the account's
// credentials, as the meter last saved them: fillCredentials gives each row
// its organization's credentials from the item list in force, never from the
// request.
func TestFillCredentialsComesFromTheItemList(t *testing.T) {
	batch := settings.Batch{Kind: settings.KindGoogleCloudCredits, APICredits: []settings.APICreditItem{
		{ID: ultraAccount, Credentials: []string{"ffffffffffffffff"}}, {ID: "gcb-000000000000"},
	}}
	items := []creditItem{{id: ultraAccount, credentials: []string{geminiKeyA, geminiKeyB}}}
	fillCredentials(&batch, items)
	if !slices.Equal(batch.APICredits[0].Credentials, []string{geminiKeyA, geminiKeyB}) || batch.APICredits[1].Credentials != nil {
		t.Fatalf("%+v", batch.APICredits)
	}
	batch.APICredits[0].Credentials[0] = "changed"
	if items[0].credentials[0] != geminiKeyA {
		t.Fatal("the batch shares the item list's credentials")
	}
	// The item list links each credential once, and only with credentials.
	if linked := linkedOrganizations([]creditItem{items[0], {id: "gcb-000000000000", credit: client.APICredit{OrganizationID: sideBilling}}}, true); !slices.Equal(linked, []string{geminiKeyA, geminiKeyB}) {
		t.Fatalf("linked %v", linked)
	}
	if linked := linkedOrganizations([]creditItem{{credit: client.APICredit{OrganizationID: fakeOrgA}, credentials: []string{geminiKeyA}}}, false); !slices.Equal(linked, []string{fakeOrgA}) {
		t.Fatalf("linked %v", linked)
	}
}

// A billing account's credentials_changed_at reaches the credit state from the
// organizations file: a reading entered before it is published as unused.
func TestAReadingFromBeforeItsKeysChangedIsPublishedUnused(t *testing.T) {
	p := newRoutePlugin(t)
	p.googleOrganizationOps(googleAddOp("Ultra", ultraBilling, geminiKeyA))
	p.googlePublished()
	if code, body, _ := p.post(batchOf(settings.KindGoogleCloudCredits, creditRow(ultraAccount, "", "100", nil, readingOf("640.25", time.Now().UTC())))); code != http.StatusOK {
		t.Fatalf("the reading: %d %v", code, body)
	}
	if a := accountIn(t, p.googleCreditsFile(), ultraAccount); a.Settings.Reading == nil || a.Settings.ReadingUnusedReason != "" {
		t.Fatalf("published %+v", a.Settings)
	}
	path := client.GoogleOrganizationsPath(p.path)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	later := time.Now().UTC().Add(time.Minute)
	changed := regexp.MustCompile(`"credentials_changed_at": *"[^"]*"`).ReplaceAllString(string(raw), `"credentials_changed_at": "`+later.Format("2006-01-02T15:04:05Z")+`"`)
	writeFile(t, path, []byte(changed))
	p.googleParts().publisher.tick(time.Now().UTC())
	if a := accountIn(t, p.googleCreditsFile(), ultraAccount); a.Settings.Reading == nil || a.Settings.ReadingUnusedReason != client.CreditReadingCredentialsChanged {
		t.Fatalf("published %+v", a.Settings)
	}
}

// A Claude-only install writes no file of the Google Cloud credit: with no
// billing account listed, no value saved and no Gemini traffic, nothing is
// added beside the snapshot through traffic, publishes, status reads, saves
// and every kind of stop, and the status shows no Google meter and no Google
// state.
func TestAClaudeOnlyInstallWritesNoGoogleFile(t *testing.T) {
	p := newRoutePlugin(t)
	p.usage(goldenRecord(t))
	p.usage(openAIRecord(t))
	other := strings.Replace(string(geminiRecord(t)), `"Provider":"gemini"`, `"Provider":"aistudio"`, 1)
	p.usage([]byte(other))
	if code, body, _ := p.post(batchOf(settings.KindAPICredits, creditRow(alphaAccount, "", "300", nil, nil))); code != http.StatusOK {
		t.Fatalf("%d %v", code, body)
	}
	if state := p.googlePublished(); state != nil {
		t.Fatalf("published %+v", state)
	}
	status := p.statusOf()
	if _, has := status["google_meter"]; has || status["google_credits"] != nil {
		t.Fatalf("status google_meter %v, google_credits %v", status["google_meter"], status["google_credits"])
	}
	p.configure(protocol.MethodPluginReconfigure, "enabled: false\n")
	p.configure(protocol.MethodPluginReconfigure, "")
	p.published()
	p.quiesce()
	p.configure(protocol.MethodPluginRegister, "")
	p.Shutdown()
	if files := p.googleFiles(); len(files) != 0 {
		t.Fatalf("wrote %v", files)
	}
}

// The Google credit state is a file of its own beside the snapshot, naming
// its provider and its grant model, with each billing account's account
// rolled forward from its reading. Claude's and OpenAI's states are the same
// with billing accounts listed as without.
func TestGoogleStateIsPublishedBesideTheSnapshot(t *testing.T) {
	p := newRoutePlugin(t)
	p.claude.meter.Load().Stop(client.MeterStopQuiesce, time.Now().UTC())
	before, _ := json.Marshal(comparableOf(p.published()))
	p.googleOrganizationOps(googleAddOp("Ultra", ultraBilling, geminiKeyA))
	p.usage(geminiRecord(t))
	state := p.googlePublished()
	if state == nil || state.Schema != 1 || state.APICredits == nil {
		t.Fatalf("published %+v", state)
	}
	d := state.APICredits
	if d.Provider != client.ProviderGoogleCloud || d.GrantModel != client.CreditGrantModelStacking || d.Title != "Google Cloud Credit" ||
		len(d.Accounts) != 1 || d.Accounts[0].ID != ultraAccount || d.Accounts[0].OrganizationID != ultraBilling {
		t.Fatalf("the Google document %+v", d)
	}
	// Listed and not yet saved by the meter: pending, needing everything.
	if a := d.Accounts[0]; a.State != client.CreditStatePending || !slices.Contains(a.DataIssues, client.CreditIssueNeedsReading) {
		t.Fatalf("the account %+v", a)
	}
	if raw, _ := os.ReadFile(client.GoogleCreditsPath(p.path)); !strings.Contains(string(raw), `"api_credits":{"provider":"google-cloud",`) || !strings.Contains(string(raw), `"renewals":{}`) {
		t.Fatalf("the Google state file %s", raw)
	}
	if after, _ := json.Marshal(comparableOf(p.published())); string(before) != string(after) {
		t.Fatalf("Claude's state changed:\n%s\n%s", before, after)
	}
	if raw, _ := os.ReadFile(client.CreditsPath(p.path)); strings.Contains(string(raw), "grantModel") || strings.Contains(string(raw), "gcb-") {
		t.Fatalf("Claude's state names Google: %s", raw)
	}
}

// The status route carries the Google meter file once there is one, the
// Google state as a reader sees it, null while the lane publishes nothing,
// and the Google editor, with the same keys as Claude's and OpenAI's, and each
// billing account's credentials.
func TestStatusCarriesGoogle(t *testing.T) {
	p := newRoutePlugin(t)
	status := p.statusOf()
	if _, has := status["google_meter"]; has {
		t.Fatalf("a Google meter with no file: %v", status["google_meter"])
	}
	if state, has := status["google_credits"]; !has || state != nil {
		t.Fatalf("google_credits %v, present %v", state, has)
	}
	editor, _ := status["openai_editor"].(map[string]any)
	google, _ := status["google_editor"].(map[string]any)
	if keys, want := slices.Sorted(maps.Keys(google)), slices.Sorted(maps.Keys(editor)); len(want) == 0 || !slices.Equal(keys, want) {
		t.Fatalf("google_editor keys %v, openai_editor keys %v", keys, want)
	}
	for key, want := range map[string]any{"available": true, "reason": "", "revision": "", "max_api_credit_items": 16.0, "max_renewal_items": 0.0, "max_batch_bytes": 4096.0} {
		if google[key] != want {
			t.Errorf("google_editor %s %v, want %v", key, google[key], want)
		}
	}
	for _, key := range []string{"credentials", "renewal_orphans", "api_credit_orphans", "held_api_credits"} {
		if list, ok := google[key].([]any); !ok || len(list) != 0 {
			t.Errorf("google_editor %s %v", key, google[key])
		}
	}

	p.googleOrganizationOps(googleAddOp("Ultra", ultraBilling, geminiKeyA), googleAddOp("Side", sideBilling))
	p.usage(geminiRecord(t))
	p.usage(interactionsRecord(t))
	p.quiesce()
	p.configure(protocol.MethodPluginRegister, "")
	status = p.statusOf()
	meter, _ := status["google_meter"].(map[string]any)
	if meter["schema"] != 1.0 || meter["organizations"].(map[string]any)[geminiKeyA] == nil || len(meter["unlinked"].([]any)) != 1 {
		t.Fatalf("google_meter %v", status["google_meter"])
	}
	if _, has := meter["auth_ids_since"]; has {
		t.Fatalf("google_meter %v", meter)
	}
	state, _ := status["google_credits"].(map[string]any)
	document, _ := state["api_credits"].(map[string]any)
	if document["provider"] != client.ProviderGoogleCloud || document["grantModel"] != client.CreditGrantModelStacking || len(document["accounts"].([]any)) != 2 ||
		len(document["unlinked"].([]any)) != 1 || document["unlinked"].([]any)[0].(map[string]any)["organizationId"] != interactions {
		t.Fatalf("google_credits %v", status["google_credits"])
	}
	wantGoogleItems(t, "google_editor", status["google_editor"].(map[string]any)["organizations"].(map[string]any)["items"],
		googleItem{ultraBilling, []string{geminiKeyA}}, googleItem{sideBilling, []string{}})
	// The other lanes' keys are as they were: no credentials on their items.
	for _, key := range []string{"editor", "openai_editor"} {
		for _, item := range status[key].(map[string]any)["organizations"].(map[string]any)["items"].([]any) {
			if _, has := item.(map[string]any)["credentials"]; has {
				t.Fatalf("%s carries credentials: %v", key, item)
			}
		}
	}
}

// A stop stops the Google lane with the others: its meter records the stop's
// reason, its stores are closed, and its credit state written last says its
// meter stopped.
func TestStopStopsTheGoogleLane(t *testing.T) {
	p := newRoutePlugin(t)
	p.googleOrganizationOps(googleAddOp("Ultra", ultraBilling, geminiKeyA))
	p.usage(geminiRecord(t))
	p.googlePublished()
	for _, stop := range []struct {
		reason  string
		do      func()
		restart func()
	}{
		{client.MeterStopDisabled, func() { p.configure(protocol.MethodPluginReconfigure, "enabled: false\n") }, func() { p.configure(protocol.MethodPluginReconfigure, "") }},
		{client.MeterStopQuiesce, p.quiesce, func() { p.configure(protocol.MethodPluginRegister, "") }},
		{client.MeterStopShutdown, p.Shutdown, nil},
	} {
		google := p.googleParts()
		stop.do()
		storesClosed(t, stop.reason+", Google", google.store, google.organizations)
		if p.google.meter.Load() != nil {
			t.Fatalf("%s: the Google meter outlived the stop", stop.reason)
		}
		if file := p.googleMeterFile(); file == nil || file.StopReason != stop.reason {
			t.Fatalf("%s: the Google meter %+v", stop.reason, file)
		}
		if m := p.googleCreditsFile().APICredits.Meter; m == nil || m.StoppedAtEpoch == nil || m.StopReason != stop.reason {
			t.Fatalf("%s: the Google state's last word on its meter %+v", stop.reason, m)
		}
		if stop.restart != nil {
			stop.restart()
			p.published()
			p.googlePublished()
		}
	}
}
