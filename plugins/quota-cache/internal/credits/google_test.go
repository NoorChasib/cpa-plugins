package credits

import (
	"fmt"
	"math/big"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/client"
	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/internal/settings"
)

// The Google lane of the degraded-states fixture: the Google meter and
// settings beside the degraded-states snapshot, computed at fixtureNow. Like
// the OpenAI lane's, only the tests here read it.
var (
	googleFixtureSnapshot = filepath.Join("testdata", "snapshots", "degraded-states.json")
	googleFixtureSettings = client.GoogleSettingsPath(filepath.Join("testdata", "settings", "degraded-states.json"))
	googleFixtureGolden   = client.GoogleCreditsPath(filepath.Join("testdata", "golden", "degraded-states.json"))
)

// googleFixtureAccount is one billing account of the fixture: its label,
// its billing account ID and the credentials it lists.
type googleFixtureAccount struct {
	label, billing string
	credentials    []string
}

// googleFixtureAccounts are the fixture's billing accounts, in the page's
// order:
//
//   - Ultra 20x: $100 a month on the 20th, read at $640.25 on Aug 18 before
//     the Aug 20 grant; two credentials, a gemini-api-key and an
//     interactions-api-key, counted as one.
//   - Ultra 5x: $40 a month on the 5th, read at $470.00 on Sep 3, so the Sep 5
//     grant is capped at 12 grants' worth, $480.00; a Vertex request is left
//     unpriced.
//   - Pro: $10 a month on the 28th, read at $3.00 on Sep 8, then $7.50 spent.
//   - Prepay: $100 a month on the 12th, read at $200.00 on Sep 1, and a 402
//     on Sep 9 with no success since.
//   - Old reading: a reading from Jul 20, older than the meter keeps.
//   - No keys: a credit and a grant date, and no credential.
//   - Pending: a credential the meter has not counted yet, and nothing set.
var googleFixtureAccounts = []googleFixtureAccount{
	{"Ultra 20x", "010101-F0FFF0-10XX01", []string{"3a2459eb8a461103", "a1d7632fe310da41"}},
	{"Ultra 5x", "012345-567890-ABCDEF", []string{"c0ffee0000000003"}},
	{"Pro", "0A1B2C-3D4E5F-6A7B8C", []string{"c0ffee0000000004"}},
	{"Prepay", "01D2E3-F4A5B6-C7D8E9", []string{"a213c14d9f327e2e"}},
	{"Old reading", "09F8E7-D6C5B4-A3B2C1", []string{"c0ffee0000000005"}},
	{"No keys", "0F0F0F-0F0F0F-0F0F0F", []string{}},
	{"Pending", "00C0FF-EE1234-ABCDEF", []string{"c0ffee0000000007"}},
}

// googleFixtureItems is the billing account list of the fixture, as the
// publisher passes it.
func googleFixtureItems() []Item {
	items := make([]Item, 0, len(googleFixtureAccounts))
	for i, a := range googleFixtureAccounts {
		items = append(items, Item{
			ID:          client.GoogleCreditAccount(a.billing),
			Credit:      &client.APICredit{Label: a.label, Position: i, OrganizationID: a.billing},
			Credentials: slices.Clone(a.credentials),
		})
	}
	return items
}

// googleInputOf is what the publisher would pass for the fixture's Google
// lane at fixtureNow. The settings file is read with the Google store's own
// rules, so the fixture is one quota-cache would load.
func googleInputOf(t *testing.T) Input {
	t.Helper()
	snapshot, err := client.Load(googleFixtureSnapshot)
	if err != nil {
		t.Fatal(err)
	}
	meter, err := client.LoadMeter(client.GoogleMeterPath(googleFixtureSnapshot))
	if err != nil {
		t.Fatalf("Google meter beside %s: %v", googleFixtureSnapshot, err)
	}
	values := settings.LoadFor(settings.Google, googleFixtureSettings)
	if values.Unreadable || len(values.APICredits) == 0 {
		t.Fatalf("%s does not load as Google settings", googleFixtureSettings)
	}
	return Input{
		Provider:      Google,
		Now:           time.Unix(fixtureNow, 0).UTC(),
		Snapshot:      snapshot,
		Items:         googleFixtureItems(),
		Meter:         meter,
		Settings:      values,
		SettingsState: client.CreditSettingsOK,
		Organizations: client.CreditOrganizations{State: client.OrganizationsStateOK, Revision: "7"},
		Version:       "0.10.0",
	}
}

// The committed Google state is what quota-cache publishes for the fixture's
// Google lane. Quota Glance's tests read it as published input.
func TestGoldenGoogleCreditStates(t *testing.T) {
	checkProviderGolden(t, googleInputOf, googleFixtureGolden, `"provider": "google-cloud"`, `"grantModel": "stacking"`)
}

// The fixture's billing accounts come out as designed, as published and as a
// reader with the default stale-after sees them at the fixture's instant.
func TestGoogleFixtureOutcomes(t *testing.T) {
	in := googleInputOf(t)
	published := Compute(in)
	for name, state := range map[string]*client.CreditState{
		"published": published,
		"judged":    client.CreditsAt(published, in.Now, client.DefaultCreditStaleAfter),
	} {
		d := state.APICredits
		if d == nil || len(d.Accounts) != len(googleFixtureAccounts) {
			t.Fatalf("%s: api_credits %+v", name, d)
		}
		checkCreditPoolAddsUp(t, d)
		for i, a := range d.Accounts {
			if a.ID != client.GoogleCreditAccount(googleFixtureAccounts[i].billing) || a.OrganizationID != googleFixtureAccounts[i].billing || !a.Settings.Editable {
				t.Errorf("%s: account %d is %s for %q, editable %v", name, i, a.ID, a.OrganizationID, a.Settings.Editable)
			}
		}
		ultra, capped, pro, prepay, old, noKeys, pending := d.Accounts[0], d.Accounts[1], d.Accounts[2], d.Accounts[3], d.Accounts[4], d.Accounts[5], d.Accounts[6]

		// Ultra 20x: $640.25 less $7.50 to the Aug 20 grant, $100.00 added,
		// then $18.20 spent: $714.55 left of $732.75.
		//   Aug 18: 3.6 Flash 2M in $1.50, 0.2M out $0.75, less the 1M in before the reading $0.75
		//   Aug 19: 3.1 Pro over 200K 1M in $4.00, 0.1M out $1.80, 0.5M cached $0.20
		//   Aug 25: Carbon Priority 1M in $7.20, 0.1M out $3.60
		//   Sep 2:  3.1 Pro Flex 2M in $2.00, 0.5M out $3.00 (the interactions key)
		//   Sep 9:  3.6 Flash Flex 4M in $1.50, 0.4M out $0.75, 4M cached $0.15
		if ultra.State != client.CreditStateOK || ultra.Basis != client.CreditBasisReading || ultra.LowerBound || ultra.Level != client.LevelOK ||
			len(ultra.DataIssues) != 0 || ultra.LeftText != "$714.55" || ultra.AvailableText != "$732.75" || ultra.UsedText != "$18.20" ||
			ultra.SpentText != "$25.70" || ultra.Reading == nil || ultra.Reading.SpentSinceText != "$25.70" || ultra.MonthlyCreditText != "$100.00" ||
			ultra.OverageText != "$0.00" || *ultra.RenewsAtEpoch != instant(t, "2026-09-20T00:00:00Z").Unix() || ultra.RemainingPercent != 98 {
			t.Errorf("%s: Ultra 20x %s", name, jsonOf(t, ultra))
		}
		// Ultra 5x: $470.00 less $5.50, then the grant to $504.50 capped at
		// $480.00, less $1.60; the Vertex request is a bound.
		if capped.State != client.CreditStateOK || !capped.LowerBound || capped.LeftText != "$478.40" || capped.AvailableText != "$480.00" ||
			capped.UsedText != "$1.60" || capped.SpentText != "$7.10" ||
			!reflect.DeepEqual(capped.DataIssues, []string{client.CreditIssueUnpricedModel}) ||
			!reflect.DeepEqual(capped.Unpriced, []client.CreditUnpriced{{Model: "vertex/gemini-2.5-pro", Tokens: 120_000}}) ||
			capped.Issue != "Some requests used a model with no listed price and are left out: vertex/gemini-2.5-pro (120K tokens)." {
			t.Errorf("%s: Ultra 5x %s", name, jsonOf(t, capped))
		}
		// Pro: $7.50 spent of $3.00, $4.50 past it.
		if pro.State != client.CreditStateOK || pro.LeftText != "$0.00" || pro.AvailableText != "$3.00" || pro.UsedText != "$3.00" ||
			pro.OverageText != "$4.50" || pro.Level != client.LevelCritical || pro.RemainingFraction != 0 ||
			!reflect.DeepEqual(pro.DataIssues, []string{client.CreditIssueOverCredit}) ||
			pro.Issue != "Spend is $4.50 past the credit. Google bills spend past the credit to the billing account." {
			t.Errorf("%s: Pro %s", name, jsonOf(t, pro))
		}
		// Prepay: paused, not spent: left stands and it is not out.
		if prepay.State != client.CreditStateOK || prepay.LeftText != "$197.50" || prepay.AvailableText != "$200.00" || prepay.Refusals.Total != 1 ||
			!reflect.DeepEqual(prepay.DataIssues, []string{client.CreditIssuePrepayEmpty}) || prepay.EstimateLeftText != "" || len(prepay.Unpriced) != 0 ||
			prepay.Issue != "Google refused a request with 402 Payment Required: this billing account's Prepay balance is $0, so its credit is paused and its Gemini API requests fail until you add funds." {
			t.Errorf("%s: Prepay %s", name, jsonOf(t, prepay))
		}
		if old.State != client.CreditStateNeedsSettings || old.Basis != "" || old.HasEstimate || old.Available != nil || old.AvailableText != "" ||
			!reflect.DeepEqual(old.DataIssues, []string{client.CreditIssueNeedsReading, client.CreditIssueReadingUnused}) ||
			old.Settings.ReadingUnusedReason != client.CreditReadingTooOld {
			t.Errorf("%s: Old reading %s", name, jsonOf(t, old))
		}
		if noKeys.State != client.CreditStatePending || !reflect.DeepEqual(noKeys.DataIssues, []string{client.CreditIssueNeedsCredentials, client.CreditIssueNeedsReading}) ||
			!strings.HasPrefix(noKeys.Issue, "No Gemini API key is assigned to this billing account.") {
			t.Errorf("%s: No keys %s", name, jsonOf(t, noKeys))
		}
		if pending.State != client.CreditStatePending || pending.Issue != "Counting starts at Quota Cache's next save." ||
			!reflect.DeepEqual(pending.DataIssues, []string{client.CreditIssueOrgNotCounted, client.CreditIssueNeedsCredit, client.CreditIssueNeedsRefillDate, client.CreditIssueNeedsReading}) {
			t.Errorf("%s: Pending %s", name, jsonOf(t, pending))
		}

		// The pool: what is available, used and left, summed, and the next
		// grant, Prepay's on Sep 12, adding its $100.00. On the bar it fills
		// the $25.30 used, and no more.
		p := d.Pool
		if !p.HasEstimate || p.CountedCount != 4 || p.MissingCount != 3 || !p.LowerBound || p.MonthlyCreditText != "$250.00" || p.AvailableText != "$1,415.75" ||
			p.UsedText != "$25.30" || p.LeftText != "$1,390.45" || p.OverageText != "$4.50" || p.RemainingPercent != 98 || p.FullAtEpoch != nil || p.FullInSeconds != nil ||
			p.NextRefill == nil || p.NextRefill.GainText != "$100.00" || p.NextRefill.RefillAtEpoch != instant(t, "2026-09-12T00:00:00Z").Unix() ||
			!slices.Equal(p.NextRefill.AccountIDs, []string{prepay.ID}) || p.NextRefill.GainFraction != floatOf(big.NewRat(2530, 141575)) ||
			p.NextRefill.GainPercent != 2 || p.RemainingFraction+p.NextRefill.GainFraction > 1 {
			t.Errorf("%s: pool %s", name, jsonOf(t, p))
		}
		if d.Provider != client.ProviderGoogleCloud || d.GrantModel != client.CreditGrantModelStacking || d.Title != "Google Cloud Credit" {
			t.Errorf("%s: document %q %q %q", name, d.Provider, d.GrantModel, d.Title)
		}
		if len(d.Unlinked) != 1 || d.Unlinked[0].OrganizationID != "c0ffee00000000ff" || d.Unlinked[0].Requests != 4 || d.Unlinked[0].Reason != client.CreditUnlinkedNotConfigured {
			t.Errorf("%s: unlinked %s", name, jsonOf(t, d.Unlinked))
		}
		if len(d.Orphans) != 1 || d.Orphans[0].ID != client.GoogleCreditAccount("0E0E0E-0E0E0E-0E0E0E") || d.Orphans[0].MonthlyUSD != "10" {
			t.Errorf("%s: orphans %s", name, jsonOf(t, d.Orphans))
		}
		// The long gap is before every reading: listed, and no account's issue.
		if d.Meter == nil || len(d.Meter.Gaps) != 1 || d.Meter.Foreign != 0 || d.Meter.Unattributed != 0 {
			t.Errorf("%s: meter %s", name, jsonOf(t, d.Meter))
		}
		if len(state.Renewals) != 0 || state.Renewals == nil {
			t.Errorf("%s: renewals %v", name, state.Renewals)
		}
	}
	// The next grant is when the state changes first.
	if published.ValidUntil == nil || !published.ValidUntil.Equal(instant(t, "2026-09-12T00:00:00Z")) {
		t.Errorf("valid_until %v", published.ValidUntil)
	}
}

// googleCredential is the one credential the rule cases below count.
const googleCredential = "3a2459eb8a461103"

// googleBilling is the billing account the rule cases below count.
const googleBilling = "010101-F0FFF0-10XX01"

// googleCase is one billing account, metered and set as given, for the rule
// cases below: openAICase for the Google lane. credentials nil lists
// googleCredential.
type googleCase struct {
	org         client.MeterOrganization
	meter       func(*client.APIMeter)
	stored      *settings.APICredit
	credentials []string
	now         string
	stale       time.Duration
	noMeter     bool
	noOrg       bool
}

func (c googleCase) document(t *testing.T) *client.CreditDocument {
	t.Helper()
	now := instant(t, workedNow)
	if c.now != "" {
		now = instant(t, c.now)
	}
	credentials := c.credentials
	if credentials == nil {
		credentials = []string{googleCredential}
	}
	id := client.GoogleCreditAccount(googleBilling)
	in := Input{Provider: Google, Now: now, StaleAfter: c.stale, SettingsState: client.CreditSettingsOK,
		Items:    []Item{{ID: id, Credit: &client.APICredit{Label: "Ultra", OrganizationID: googleBilling}, Credentials: credentials}},
		Settings: settings.Values{APICredits: map[string]settings.APICredit{}, Renewals: map[string]settings.Renewal{}}}
	if c.stored != nil {
		in.Settings.APICredits[id] = *c.stored
	}
	if !c.noMeter {
		orgs := map[string]client.MeterOrganization{}
		if !c.noOrg {
			orgs[googleCredential] = c.org
		}
		in.Meter = meterOf(now.Add(-time.Minute), orgs)
		if c.meter != nil {
			c.meter(in.Meter)
		}
	}
	d := Compute(in).APICredits
	checkCreditPoolAddsUp(t, d)
	return d
}

func (c googleCase) build(t *testing.T) client.CreditAccount {
	t.Helper()
	return c.document(t).Accounts[0]
}

// googleStored is a monthly credit, a grant date and an AI Studio reading of
// amount at at, with an empty baseline, entered on the page.
func googleStored(t *testing.T, monthly, renews, amount, at string) *settings.APICredit {
	t.Helper()
	stored := &settings.APICredit{MonthlyUSD: monthly, Renews: renews, Rev: 1, UpdatedAt: instant(t, "2026-09-01T00:00:00Z")}
	if amount != "" {
		r := storedReading(t, googleBilling, amount, at)
		stored.Reading, stored.UpdatedAt = r.Reading, r.UpdatedAt
	}
	return stored
}

// flashDay is a day on which $spend was spent on gemini-3.6-flash input at
// $0.75 a million tokens, before 2027.
func flashDay(t *testing.T, day string, dollars int64) client.MeterBucket {
	t.Helper()
	return bucket(t, day+"T00:00:00Z", client.MeterUsage{Model: "gemini-3.6-flash", Requests: 1, Input: uint64(dollars) * 4_000_000 / 3})
}

// googleOrgWith is a credential counted since Sep 1, last seen and served at
// its last day, with these days.
func googleOrgWith(t *testing.T, days ...client.MeterBucket) client.MeterOrganization {
	o := client.MeterOrganization{Since: instant(t, "2026-09-01T00:00:00Z"), Days: days}
	if len(days) > 0 {
		last := days[len(days)-1].Start.Add(12 * time.Hour)
		o.LastSeenAt, o.LastSuccessAt = &last, &last
	}
	return o
}

// The roll forward from a reading through every grant since, segment by
// segment: spend first, clamped at nothing with the excess as overage, then
// the grant, capped at 12 grants' worth. available is the balance right
// after the latest grant, else the reading; used is available less left.
// Each spend day is gemini-3.6-flash input, priced exactly.
func TestStackingRollForward(t *testing.T) {
	const now = "2026-10-09T12:00:00Z"
	for _, tc := range []struct {
		name                                         string
		monthly, renews, reading, at                 string
		days                                         []client.MeterBucket
		left, available, used, spent, overage, level string
		percent                                      int
	}{
		{name: "no grant since the reading",
			monthly: "100", renews: "2026-10-20", reading: "500.00", at: "2026-10-01T09:00:00Z",
			days: []client.MeterBucket{flashDay(t, "2026-10-02", 30), flashDay(t, "2026-10-05", 15)},
			left: "$455.00", available: "$500.00", used: "$45.00", spent: "$45.00", overage: "$0.00", percent: 91, level: client.LevelOK},
		{name: "one grant",
			monthly: "100", renews: "2026-10-05", reading: "300.00", at: "2026-10-01T09:00:00Z",
			days: []client.MeterBucket{flashDay(t, "2026-10-02", 30), flashDay(t, "2026-10-06", 15)},
			left: "$355.00", available: "$370.00", used: "$15.00", spent: "$45.00", overage: "$0.00", percent: 96, level: client.LevelOK},
		{name: "two grants",
			monthly: "40", renews: "2026-09-05", reading: "100.00", at: "2026-09-01T09:00:00Z",
			days: []client.MeterBucket{flashDay(t, "2026-09-02", 30), flashDay(t, "2026-09-20", 60), flashDay(t, "2026-10-01", 6), flashDay(t, "2026-10-06", 3)},
			left: "$81.00", available: "$84.00", used: "$3.00", spent: "$99.00", overage: "$0.00", percent: 96, level: client.LevelOK},
		{name: "clamped to nothing, then a grant",
			monthly: "10", renews: "2026-10-05", reading: "3.00", at: "2026-10-01T09:00:00Z",
			days: []client.MeterBucket{flashDay(t, "2026-10-02", 9), flashDay(t, "2026-10-07", 3)},
			left: "$7.00", available: "$10.00", used: "$3.00", spent: "$12.00", overage: "$6.00", percent: 70, level: client.LevelOK},
		{name: "past the credit in two segments",
			monthly: "10", renews: "2026-10-05", reading: "3.00", at: "2026-10-01T09:00:00Z",
			days: []client.MeterBucket{flashDay(t, "2026-10-02", 6), flashDay(t, "2026-10-07", 15)},
			left: "$0.00", available: "$10.00", used: "$10.00", spent: "$21.00", overage: "$8.00", percent: 0, level: client.LevelCritical},
		{name: "a grant capped at 12 grants' worth",
			monthly: "40", renews: "2026-10-05", reading: "470.00", at: "2026-10-01T09:00:00Z",
			days: []client.MeterBucket{flashDay(t, "2026-10-02", 3), flashDay(t, "2026-10-07", 6)},
			left: "$474.00", available: "$480.00", used: "$6.00", spent: "$9.00", overage: "$0.00", percent: 99, level: client.LevelOK},
		{name: "a reading above 12 grants' worth is cut to it at the next grant",
			monthly: "40", renews: "2026-10-05", reading: "600.00", at: "2026-10-01T09:00:00Z",
			days: []client.MeterBucket{flashDay(t, "2026-10-02", 3)},
			left: "$480.00", available: "$480.00", used: "$0.00", spent: "$3.00", overage: "$0.00", percent: 100, level: client.LevelOK},
		// Every grant held is taken to be the monthly credit entered: after an
		// upgrade from $40, the $40 grant that expires is not taken off, so
		// left reads $40.00 high (docs/google-credits.md asks for a reading
		// after each grant for 12 months).
		{name: "a grant after an upgrade is added whole",
			monthly: "100", renews: "2026-10-05", reading: "480.00", at: "2026-10-01T09:00:00Z",
			left: "$580.00", available: "$580.00", used: "$0.00", spent: "$0.00", overage: "$0.00", percent: 100, level: client.LevelOK},
		{name: "a grant at the midnight after a late reading",
			monthly: "100", renews: "2026-10-02", reading: "50.00", at: "2026-10-01T23:00:00Z",
			days: []client.MeterBucket{flashDay(t, "2026-10-01", 3), flashDay(t, "2026-10-02", 6)},
			left: "$141.00", available: "$147.00", used: "$6.00", spent: "$9.00", overage: "$0.00", percent: 96, level: client.LevelOK},
		{name: "no grant without a grant date",
			monthly: "100", renews: "", reading: "50.00", at: "2026-10-01T09:00:00Z",
			days: []client.MeterBucket{flashDay(t, "2026-10-02", 30)},
			left: "$20.00", available: "$50.00", used: "$30.00", spent: "$30.00", overage: "$0.00", percent: 40, level: client.LevelLow},
		{name: "no grant from a monthly credit of $0",
			monthly: "0", renews: "2026-10-05", reading: "50.00", at: "2026-10-01T09:00:00Z",
			days: []client.MeterBucket{flashDay(t, "2026-10-07", 30)},
			left: "$20.00", available: "$50.00", used: "$30.00", spent: "$30.00", overage: "$0.00", percent: 40, level: client.LevelLow},
		// Nothing available is nothing left: critical, as a Claude or OpenAI
		// credit with $0.00 left of it is.
		{name: "a reading of $0.00 and nothing spent since",
			monthly: "10", renews: "2026-10-20", reading: "0.00", at: "2026-10-01T09:00:00Z",
			left: "$0.00", available: "$0.00", used: "$0.00", spent: "$0.00", overage: "$0.00", percent: 0, level: client.LevelCritical},
		{name: "a reading of $0.00, then spend",
			monthly: "10", renews: "2026-10-20", reading: "0.00", at: "2026-10-01T09:00:00Z",
			days: []client.MeterBucket{flashDay(t, "2026-10-02", 3)},
			left: "$0.00", available: "$0.00", used: "$0.00", spent: "$3.00", overage: "$3.00", percent: 0, level: client.LevelCritical},
		{name: "a reading of $0.00 and a monthly credit of $0",
			monthly: "0", renews: "2026-10-05", reading: "0.00", at: "2026-10-01T09:00:00Z",
			left: "$0.00", available: "$0.00", used: "$0.00", spent: "$0.00", overage: "$0.00", percent: 0, level: client.LevelCritical},
	} {
		d := googleCase{org: googleOrgWith(t, tc.days...), now: now, stored: googleStored(t, tc.monthly, tc.renews, tc.reading, tc.at)}.document(t)
		got := d.Accounts[0]
		// The pool of this one counted account reads as it does.
		if p := d.Pool; !p.HasEstimate || p.LeftText != tc.left || p.AvailableText != tc.available || p.RemainingPercent != tc.percent || p.Level != tc.level {
			t.Errorf("%s: pool %s", tc.name, jsonOf(t, p))
		}
		if got.Basis != client.CreditBasisReading || got.LeftText != tc.left || got.AvailableText != tc.available || got.UsedText != tc.used ||
			got.SpentText != tc.spent || got.Reading == nil || got.Reading.SpentSinceText != tc.spent || got.OverageText != tc.overage ||
			got.RemainingPercent != tc.percent || got.Level != tc.level || got.Available == nil || *got.Available != floatOf(exactDollarsText(t, tc.available)) {
			t.Errorf("%s: %s", tc.name, jsonOf(t, got))
		}
		if over := got.OverageText != "$0.00"; over != slices.Contains(got.DataIssues, client.CreditIssueOverCredit) {
			t.Errorf("%s: overage %s, issues %v", tc.name, got.OverageText, got.DataIssues)
		}
	}
}

// Spend past the credit is said as it is while nothing is left, and as past
// once a later grant has added to what is left: the overage stays, and the
// fraction and level are the balance's.
func TestGoogleOverCreditSentence(t *testing.T) {
	const now = "2026-10-09T12:00:00Z"
	for _, tc := range []struct {
		name                  string
		days                  []client.MeterBucket
		left, level, sentence string
	}{
		{"past the credit, then a grant", []client.MeterBucket{flashDay(t, "2026-10-02", 9), flashDay(t, "2026-10-07", 3)}, "$7.00", client.LevelOK,
			"Spend went $6.00 past the credit before a later grant. Google bills spend past the credit to the billing account."},
		{"past the credit now", []client.MeterBucket{flashDay(t, "2026-10-02", 6), flashDay(t, "2026-10-07", 15)}, "$0.00", client.LevelCritical,
			"Spend is $8.00 past the credit. Google bills spend past the credit to the billing account."},
	} {
		got := googleCase{org: googleOrgWith(t, tc.days...), now: now, stored: googleStored(t, "10", "2026-10-05", "3.00", "2026-10-01T09:00:00Z")}.build(t)
		if got.LeftText != tc.left || got.Level != tc.level || len(got.DataIssues) == 0 || got.DataIssues[0] != client.CreditIssueOverCredit || got.Issue != tc.sentence {
			t.Errorf("%s: left %s, level %s, issues %v, sentence %q", tc.name, got.LeftText, got.Level, got.DataIssues, got.Issue)
		}
	}
}

// exactDollarsText is a printed amount, "$1,234.50", exactly.
func exactDollarsText(t *testing.T, text string) *big.Rat {
	t.Helper()
	amount, ok := amountOf(strings.ReplaceAll(strings.TrimPrefix(text, "$"), ",", ""))
	if !ok {
		t.Fatalf("amount %q", text)
	}
	return amount
}

// A reading's baseline is priced at its own day's rates and taken off that
// day's spend only; the grants after it follow the rule. The reading on Oct 1
// at 09:00 had $6.00 of the day's $9.00 already spent.
func TestStackingRollForwardTakesTheBaselineOff(t *testing.T) {
	stored := googleStored(t, "100", "2026-10-05", "200.00", "2026-10-01T09:00:00Z")
	stored.Reading.Baseline.Usage = []client.MeterUsage{{Model: "gemini-3.6-flash", Requests: 1, Input: 8_000_000}}
	got := googleCase{org: googleOrgWith(t, flashDay(t, "2026-10-01", 9), flashDay(t, "2026-10-06", 30)), stored: stored}.build(t)
	if got.SpentText != "$33.00" || got.LeftText != "$267.00" || got.AvailableText != "$297.00" || got.UsedText != "$30.00" {
		t.Errorf("%s", jsonOf(t, got))
	}
}

// The account's meter organization is every listed credential's, merged: its
// buckets summed, counted from the latest Since, and refused or served at the
// latest of any. A credential the meter does not count yet adds nothing.
func TestAGoogleAccountMergesItsCredentials(t *testing.T) {
	two, three := "a1d7632fe310da41", "c0ffee0000000003"
	stored := googleStored(t, "100", "2026-10-20", "500.00", "2026-10-01T09:00:00Z")
	first := googleOrgWith(t, flashDay(t, "2026-10-02", 30))
	second := googleOrgWith(t, flashDay(t, "2026-10-02", 15), flashDay(t, "2026-10-04", 3))
	second.Since = instant(t, "2026-10-03T00:00:00Z")
	merged := googleCase{org: first, stored: stored, credentials: []string{googleCredential, two, three}, meter: func(m *client.APIMeter) {
		m.Organizations[two] = second
	}}.build(t)
	if merged.SpentText != "$48.00" || merged.LeftText != "$452.00" || *merged.MeterSinceEpoch != instant(t, "2026-10-03T00:00:00Z").Unix() ||
		*merged.LastSeenEpoch != instant(t, "2026-10-04T12:00:00Z").Unix() || !slices.Contains(merged.DataIssues, client.CreditIssueMeterStartedLate) || !merged.LowerBound {
		t.Errorf("merged: %s", jsonOf(t, merged))
	}
	// mergedOrganization itself: buckets of one start summed, in order.
	m := meterOf(instant(t, workedNow), map[string]client.MeterOrganization{googleCredential: first, two: second})
	o, found := mergedOrganization(m, []string{two, googleCredential, three})
	if !found || len(o.Days) != 2 || !o.Days[0].Start.Equal(instant(t, "2026-10-02T00:00:00Z")) || o.Days[0].Usage[0].Input != 60_000_000 ||
		o.Days[1].Usage[0].Input != 4_000_000 || !o.Since.Equal(second.Since) {
		t.Errorf("merged %+v", o)
	}
	if first.Days[0].Usage[0].Input != 40_000_000 {
		t.Error("merging changed a credential's own buckets")
	}
	if _, found := mergedOrganization(m, []string{three}); found {
		t.Error("a credential not in the meter was found")
	}
	if _, found := mergedOrganization(nil, []string{googleCredential}); found {
		t.Error("found without a meter")
	}
	dormant := first
	at := instant(t, "2026-10-05T00:00:00Z")
	dormant.UnlinkedAt = &at
	m.Organizations[googleCredential] = dormant
	if o, found := mergedOrganization(m, []string{googleCredential}); found || len(o.Days) != 0 {
		t.Error("a dormant credential was merged")
	}
}

// A 402 after the reading with no success since, on any of the account's
// credentials, is prepayEmpty: the credit is paused, not spent, so left
// stands and the account stays ok. A success on another credential since,
// or a 402 before the reading, is not.
func TestGooglePrepayEmpty(t *testing.T) {
	stored := googleStored(t, "100", "2026-10-20", "500.00", "2026-10-01T09:00:00Z")
	refused := func(o client.MeterOrganization, at string) client.MeterOrganization {
		o.Refusals, o.LastRefusalAt = 1, ptrAt(t, at)
		return o
	}
	got := googleCase{org: refused(googleOrgWith(t, flashDay(t, "2026-10-02", 30)), "2026-10-08T10:00:00Z"), stored: stored}.build(t)
	if got.State != client.CreditStateOK || got.LeftText != "$470.00" || got.Level != client.LevelOK || got.EstimateLeftText != "" ||
		!reflect.DeepEqual(got.DataIssues, []string{client.CreditIssuePrepayEmpty}) || got.Refusals.Total != 1 {
		t.Errorf("refused: %s", jsonOf(t, got))
	}
	other := "a1d7632fe310da41"
	served := googleCase{org: refused(googleOrgWith(t, flashDay(t, "2026-10-02", 30)), "2026-10-08T10:00:00Z"), stored: stored,
		credentials: []string{googleCredential, other}, meter: func(m *client.APIMeter) {
			o := googleOrgWith(t, flashDay(t, "2026-10-08", 3))
			m.Organizations[other] = o
		}}.build(t)
	if slices.Contains(served.DataIssues, client.CreditIssuePrepayEmpty) {
		t.Errorf("served since on another credential: %s", jsonOf(t, served))
	}
	before := googleCase{org: refused(googleOrgWith(t, flashDay(t, "2026-10-02", 30)), "2026-09-30T10:00:00Z"), stored: stored}.build(t)
	if len(before.DataIssues) != 0 {
		t.Errorf("refused before the reading: %s", jsonOf(t, before))
	}
}

// Every rule a Google account meets, with its first issue and sentence.
func TestGoogleRules(t *testing.T) {
	healthy := func() client.MeterOrganization { return googleOrgWith(t, flashDay(t, "2026-10-02", 30)) }
	full := googleStored(t, "100", "2026-10-20", "500.00", "2026-10-01T09:00:00Z")
	for _, tc := range []struct {
		name, state, issue, sentence string
		c                            googleCase
	}{
		{"no credential listed", client.CreditStatePending, client.CreditIssueNeedsCredentials,
			"No Gemini API key is assigned to this billing account. Assign its keys under Seen in traffic, where each one is listed once it has carried a request through CPA.",
			googleCase{org: healthy(), stored: full, credentials: []string{}}},
		{"no meter file", client.CreditStatePending, client.CreditIssueMeterMissing,
			"Quota Cache has not saved its Google meter yet; counting starts when it next saves.", googleCase{stored: full, noMeter: true}},
		{"not in the meter yet", client.CreditStatePending, client.CreditIssueOrgNotCounted, "Counting starts at Quota Cache's next save.",
			googleCase{stored: full, noOrg: true}},
		{"nothing set", client.CreditStateNeedsSettings, client.CreditIssueNeedsCredit,
			"Set this billing account's monthly credit and grant date, and enter an AI Studio reading.", googleCase{org: healthy()}},
		{"no reading", client.CreditStateNeedsSettings, client.CreditIssueNeedsReading,
			"Enter an AI Studio reading of the credit left. Google's credit carries over from month to month, so it cannot be worked out from the monthly credit alone.",
			googleCase{org: healthy(), stored: googleStored(t, "100", "2026-10-20", "", "")}},
		{"no grant date", client.CreditStateOK, client.CreditIssueNeedsRefillDate,
			"Set the grant date, so the grants after your AI Studio reading are added.",
			googleCase{org: healthy(), stored: googleStored(t, "100", "", "500.00", "2026-10-01T09:00:00Z")}},
		{"no monthly credit", client.CreditStateNeedsSettings, client.CreditIssueNeedsCredit, "Set this billing account's monthly credit to count it in the total.",
			googleCase{org: healthy(), stored: googleStored(t, "", "2026-10-20", "500.00", "2026-10-01T09:00:00Z")}},
		{"a monthly credit of $0", client.CreditStateOK, client.CreditIssueZeroCredit, "This billing account's monthly credit is set to $0.00.",
			googleCase{org: healthy(), stored: googleStored(t, "0", "2026-10-20", "500.00", "2026-10-01T09:00:00Z")}},
		{"a reading on a grant day", client.CreditStateOK, client.CreditIssueReadingOnRefillDay,
			"This AI Studio reading was taken on a grant day. If AI Studio did not show that day's grant yet, enter a new reading once it does.",
			googleCase{org: healthy(), stored: googleStored(t, "100", "2026-09-01", "500.00", "2026-10-01T09:00:00Z")}},
		{"a reading dated ahead", client.CreditStateNeedsSettings, client.CreditIssueNeedsReading, "",
			googleCase{org: healthy(), stored: googleStored(t, "100", "2026-10-20", "500.00", "2026-10-09T13:00:00Z")}},
		{"a reading of 40 days ago and a second", client.CreditStateNeedsSettings, client.CreditIssueNeedsReading, "",
			googleCase{org: healthy(), stored: googleStored(t, "100", "2026-10-20", "500.00", "2026-08-30T11:59:59Z")}},
		{"stale", client.CreditStateStale, client.CreditIssueStale, client.CreditSentenceStale,
			googleCase{org: healthy(), stored: full, stale: 45 * time.Minute, meter: func(m *client.APIMeter) { m.FlushedAt = instant(t, "2026-10-09T11:00:00Z") }}},
		{"counting began after the reading", client.CreditStateOK, client.CreditIssueMeterStartedLate,
			"Counting began after your AI Studio reading, so spend in between is missing.",
			googleCase{org: func() client.MeterOrganization {
				o := healthy()
				o.Since = instant(t, "2026-10-01T10:00:00Z")
				return o
			}(), stored: full}},
		{"a long gap", client.CreditStateOK, client.CreditIssueMeterGap, client.CreditSentenceGoogleMeterGap,
			googleCase{org: healthy(), stored: full, meter: func(m *client.APIMeter) {
				m.Gaps = []client.MeterGap{{From: instant(t, "2026-10-03T00:00:00Z"), To: instant(t, "2026-10-03T01:00:00Z"), Reason: client.MeterStopShutdown}}
			}}},
		{"no traffic", client.CreditStateOK, client.CreditIssueNoTraffic,
			"No Gemini API traffic on this billing account's keys has reached CPA since counting began.",
			googleCase{org: googleOrgWith(t), stored: full}},
	} {
		got := tc.c.build(t)
		if got.State != tc.state || len(got.DataIssues) == 0 || got.DataIssues[0] != tc.issue || (tc.sentence != "" && got.Issue != tc.sentence) {
			t.Errorf("%s: state %s, issues %v, sentence %q; want %s, %s first, %q", tc.name, got.State, got.DataIssues, got.Issue, tc.state, tc.issue, tc.sentence)
		}
	}
	// A billing account added and read within one minute missed nothing: the
	// page's readings are to the minute.
	added := healthy()
	added.Since = full.Reading.At.Add(45 * time.Second)
	if got := (googleCase{org: added, stored: full}).build(t); got.LowerBound || len(got.DataIssues) != 0 {
		t.Errorf("added and read within a minute: %s", jsonOf(t, got))
	}
	// Each unused reading says why, and the reading of exactly 40 days ago is
	// still used.
	for at, want := range map[string]string{
		"2026-08-30T11:59:59Z": "Your AI Studio reading is over 40 days old, older than the meter keeps, so it is not used.",
		"2026-10-09T13:00:00Z": "Your AI Studio reading is dated in the future, so it is not used.",
	} {
		got := googleCase{org: healthy(), stored: googleStored(t, "100", "2026-10-20", "500.00", at)}.build(t)
		if !slices.Contains(got.DataIssues, client.CreditIssueReadingUnused) || got.HasEstimate {
			t.Errorf("%s: %s", at, jsonOf(t, got))
		}
		a := &creditAccount{provider: Google, issues: map[string]bool{}, unused: got.Settings.ReadingUnusedReason}
		if sentence := a.issueSentenceOf(client.CreditIssueReadingUnused, nil); sentence != want {
			t.Errorf("%s: %q", at, sentence)
		}
	}
	mismatch := googleStored(t, "100", "2026-10-20", "500.00", "2026-10-01T09:00:00Z")
	mismatch.Reading.OrganizationID = "012345-567890-ABCDEF"
	wrong := googleCase{org: healthy(), stored: mismatch}.build(t)
	if wrong.State != client.CreditStateNeedsSettings || wrong.HasEstimate || wrong.Settings.ReadingUnusedReason != client.CreditReadingOtherOrganization ||
		!slices.Equal(wrong.DataIssues, []string{client.CreditIssueNeedsReading, client.CreditIssueReadingUnused}) {
		t.Fatalf("mismatched billing account: %s", jsonOf(t, wrong))
	}
	other := &creditAccount{provider: Google, issues: map[string]bool{}, unused: wrong.Settings.ReadingUnusedReason}
	if sentence := other.issueSentenceOf(client.CreditIssueReadingUnused, nil); sentence != "Your AI Studio reading was for a different billing account, so it is not used." {
		t.Errorf("another billing account: %q", sentence)
	}
	if got := (googleCase{org: healthy(), stored: googleStored(t, "100", "2026-10-20", "500.00", "2026-08-30T12:00:00Z")}).build(t); !got.HasEstimate || got.Settings.ReadingUnusedReason != "" {
		t.Errorf("a reading of exactly 40 days ago: %s", jsonOf(t, got))
	}
	if client.MeterDays != 40 {
		t.Fatal("the too-old sentence names 40 days")
	}
	// A Google reading is never before a refill, however old its cycle.
	if got := (googleCase{org: healthy(), stored: googleStored(t, "100", "2026-10-05", "500.00", "2026-10-01T09:00:00Z")}).build(t); got.Settings.ReadingUnusedReason != "" || !got.HasEstimate {
		t.Errorf("a reading before the last grant: %s", jsonOf(t, got))
	}
}

// googleWords are what a Google account's sentence must never say.
var googleWords = []string{"Console", "Anthropic", "Claude", "organization", "OpenAI", "API Platform", "refill"}

// A reading taken before a billing account's keys changed is not used: its
// baseline is the old keys' spend, and what the account counts now is the new
// keys'. $70.00 is read with $30.00 already spent that day on one of two keys,
// that key is taken off an hour later, and the other spends $12.00 the next
// day: rolled forward, the $30.00 would hide the $12.00. A rename keeps the
// reading, and a reading entered after the change counts.
func TestAReadingBeforeItsKeysChangedIsNotUsed(t *testing.T) {
	kept, taken := googleCredential, "a213c14d9f327e2e"
	id := client.GoogleCreditAccount(googleBilling)
	dir := t.TempDir()
	list := settings.OpenOrganizationsFor(settings.Google, filepath.Join(dir, "snapshot.json"))
	values := settings.OpenFor(settings.Google, filepath.Join(dir, "snapshot.json"))
	meterAt := func(flushed string, keptDays ...client.MeterBucket) *client.APIMeter {
		thirty := client.MeterUsage{Model: "gemini-3.6-flash", Requests: 1, Input: 40_000_000}
		return meterOf(instant(t, flushed), map[string]client.MeterOrganization{
			kept: {Since: instant(t, "2026-10-01T00:00:00Z"), LastSeenAt: ptrAt(t, "2026-10-07T09:00:00Z"), Days: keptDays},
			taken: {Since: instant(t, "2026-10-01T00:00:00Z"), LastSeenAt: ptrAt(t, "2026-10-07T09:00:00Z"),
				Days: []client.MeterBucket{bucket(t, "2026-10-07T00:00:00Z", thirty)}, Hours: []client.MeterBucket{bucket(t, "2026-10-07T09:00:00Z", thirty)}},
		})
	}
	change := func(when string, ops ...settings.OrganizationOp) {
		t.Helper()
		if _, err := list.Apply(settings.OrganizationsBatch{BaseRevision: settings.RevisionText(list.Current().Revision), Ops: ops}, instant(t, when)); err != nil {
			t.Fatal(err)
		}
	}
	read := func(amount, when string, meter *client.APIMeter) {
		t.Helper()
		monthly, renews := "100", "2026-09-20"
		item := settings.APICreditItem{ID: id, BaseRevision: settings.RevisionText(values.Current().APICredits[id].Rev), MonthlyUSD: &monthly, Renews: &renews,
			Reading: &settings.ReadingInput{RemainingUSD: amount, At: when}, OrganizationID: googleBilling, Credentials: list.Current().Items[0].Credentials, CredentialsChangedAt: list.Current().Items[0].CredentialsChangedAt}
		if _, err := values.Apply(settings.Batch{Kind: settings.KindGoogleCloudCredits, APICredits: []settings.APICreditItem{item}}, meter, instant(t, when)); err != nil {
			t.Fatal(err)
		}
	}
	account := func(now string, meter *client.APIMeter) client.CreditAccount {
		o := list.Current().Items[0]
		return Compute(Input{Provider: Google, Now: instant(t, now), Meter: meter, Settings: values.Current(), SettingsState: client.CreditSettingsOK,
			Items: []Item{{ID: id, Credit: &client.APICredit{Label: o.Label, OrganizationID: o.OrganizationID}, Credentials: o.Credentials, CredentialsChangedAt: o.CredentialsChangedAt}}}).APICredits.Accounts[0]
	}

	change("2026-10-06T09:00:00Z", settings.OrganizationOp{Op: settings.OpAdd, Label: "Ultra", OrganizationID: googleBilling, Credentials: []string{kept, taken}})
	read("70.00", "2026-10-07T12:00:00Z", meterAt("2026-10-07T12:00:00Z"))
	change("2026-10-07T12:30:00Z", settings.OrganizationOp{Op: settings.OpRename, ID: id, Label: "Ultra 20x"})
	if got := account("2026-10-07T12:40:00Z", meterAt("2026-10-07T12:39:00Z")); got.LeftText != "$70.00" || got.Settings.ReadingUnusedReason != "" || got.State != client.CreditStateOK {
		t.Fatalf("after a rename: %s", jsonOf(t, got))
	}

	change("2026-10-07T13:00:00Z", settings.OrganizationOp{Op: settings.OpCredentials, ID: id, Credentials: []string{kept}})
	twelve := bucket(t, "2026-10-08T00:00:00Z", client.MeterUsage{Model: "gemini-3.6-flash", Requests: 1, Input: 16_000_000})
	got := account("2026-10-08T15:00:00Z", meterAt("2026-10-08T14:59:00Z", twelve))
	if got.LeftText != "" || got.HasEstimate || got.State != client.CreditStateNeedsSettings || got.Settings.ReadingUnusedReason != client.CreditReadingCredentialsChanged ||
		got.Settings.Reading == nil || !slices.Equal(got.DataIssues, []string{client.CreditIssueNeedsReading, client.CreditIssueReadingUnused}) {
		t.Errorf("after the change: %s", jsonOf(t, got))
	}
	if sentence := googleReadingUnusedSentenceOf(got.Settings.ReadingUnusedReason); sentence != "This billing account's keys changed after your AI Studio reading, so it is not used. Enter a new one." {
		t.Errorf("the sentence %q", sentence)
	}

	afterChange := meterAt("2026-10-08T15:00:00Z", twelve)
	retained := afterChange.Organizations[kept]
	retained.Hours = []client.MeterBucket{bucket(t, "2026-10-08T12:00:00Z", twelve.Usage[0])}
	afterChange.Organizations[kept] = retained
	read("58.00", "2026-10-08T15:00:00Z", afterChange)
	if r := values.Current().APICredits[id].Reading; r == nil || !slices.Equal(r.Baseline.Usage, twelve.Usage) {
		t.Fatalf("retained key baseline: %+v", r)
	}
	if got := account("2026-10-09T09:00:00Z", meterAt("2026-10-09T08:59:00Z", twelve, bucket(t, "2026-10-09T00:00:00Z", client.MeterUsage{Model: "gemini-3.6-flash", Requests: 1, Input: 4_000_000}))); got.State != client.CreditStateOK ||
		got.Settings.ReadingUnusedReason != "" || got.LeftText != "$55.00" {
		t.Errorf("a new reading: %s", jsonOf(t, got))
	}

	// Within one second, a reading saved after the keys were set counts, and one
	// saved before does not.
	const second = "2026-10-09T10:00:00Z"
	change(second, settings.OrganizationOp{Op: settings.OpCredentials, ID: id, Credentials: []string{kept, taken}})
	read("40.00", second, meterAt(second, twelve))
	if got := account("2026-10-09T10:01:00Z", meterAt("2026-10-09T10:00:30Z", twelve)); got.Settings.ReadingUnusedReason != "" {
		t.Errorf("a reading in the second its keys were set: %s", jsonOf(t, got))
	}
	read("39.00", "2026-10-09T10:05:00Z", meterAt("2026-10-09T10:05:00Z", twelve))
	change("2026-10-09T10:05:00Z", settings.OrganizationOp{Op: settings.OpCredentials, ID: id, Credentials: []string{kept}})
	if got := account("2026-10-09T10:06:00Z", meterAt("2026-10-09T10:05:30Z", twelve)); got.Settings.ReadingUnusedReason != client.CreditReadingCredentialsChanged {
		t.Errorf("keys changed in the second the reading was saved: %s", jsonOf(t, got))
	}
	for _, separate := range []bool{false, true} {
		const at = "2026-10-09T11:00:00Z"
		path := filepath.Join(t.TempDir(), "snapshot.json")
		list = settings.OpenOrganizationsFor(settings.Google, path)
		values = settings.OpenFor(settings.Google, path)
		add := settings.OrganizationOp{Op: settings.OpAdd, Label: "Ultra", OrganizationID: googleBilling, Credentials: []string{taken}}
		remove := settings.OrganizationOp{Op: settings.OpRemove, ID: id}
		change(at, add)
		read("37.00", at, meterAt(at))
		if got := account(at, meterAt(at)); !got.HasEstimate || got.Settings.ReadingUnusedReason != "" {
			t.Fatal("valid reading rejected", got)
		}
		add.Credentials = []string{kept}
		if separate {
			change(at, remove)
			list.Close()
			list = settings.OpenOrganizationsFor(settings.Google, path)
			change(at, add)
		} else {
			change(at, remove, add)
		}
		list.Close()
		values.Close()
		list = settings.OpenOrganizationsFor(settings.Google, path)
		values = settings.OpenFor(settings.Google, path)
		if got := account(at, meterAt(at, twelve)); got.HasEstimate || got.Settings.ReadingUnusedReason != client.CreditReadingCredentialsChanged {
			t.Fatalf("separate saves %t: re-added key reused old reading (%s)", separate, got.Settings.ReadingUnusedReason)
		}
		read("36.00", at, meterAt(at, twelve))
		if got := account(at, meterAt(at, twelve)); !got.HasEstimate || got.Settings.ReadingUnusedReason != "" {
			t.Fatal("replacement reading rejected", got)
		}
		// A request can sample its clock before a concurrent reading but
		// commit the key change afterward. Commit order must win.
		read("35.00", "2026-10-09T11:01:00Z", meterAt("2026-10-09T11:01:00Z", twelve))
		change("2026-10-09T11:00:59Z", settings.OrganizationOp{Op: settings.OpCredentials, ID: id, Credentials: []string{taken}})
		if got := account("2026-10-09T11:02:00Z", meterAt("2026-10-09T11:02:00Z")); got.HasEstimate || got.Settings.ReadingUnusedReason != client.CreditReadingCredentialsChanged {
			t.Fatalf("earlier request clock revived the old keys' reading: %s", got.LeftText)
		}
	}
}

// googleNeverIssues are the issues a Google account never has: no Google
// refusal spends the credit or comes from a Claude Code-based client, the
// Google meter never leaves a failure unattributed, a reading is never above
// a monthly credit that stacks, there is no cost report, and every item is a
// billing account from the page.
var googleNeverIssues = []string{
	client.CreditIssueRefused, client.CreditIssueRefusedNearlySpent, client.CreditIssueClaudeCodeRefused, client.CreditIssueMeterUnattributed,
	client.CreditIssueReadingAboveCredit, client.CreditIssueCostsFailing, client.CreditIssueCostsOtherOrganization, client.CreditIssueCacheTooOld,
	client.CreditIssueMisconfigured, client.CreditIssueConfigMonthlyUSDInvalid, client.CreditIssueConfigRenewsInvalid, client.CreditIssueAdminKeyIgnored,
}

// A Google account's sentences say AI Studio, billing account and grant, and
// never name another provider, an organization or a refill: every sentence
// written for an issue the Google lane can raise, whatever its basis, reading
// and estimate, and every sentence the fixture publishes or a reader judging
// it later writes.
func TestGoogleSentencesNameAIStudio(t *testing.T) {
	credit := &client.APICredit{Label: "Ultra", OrganizationID: googleBilling}
	for _, issue := range client.CreditIssueOrder {
		if slices.Contains(googleNeverIssues, issue) {
			continue
		}
		for _, basis := range []string{"", client.CreditBasisReading} {
			for _, unused := range []string{"", client.CreditReadingOtherOrganization, client.CreditReadingTooOld, client.CreditReadingFuture, client.CreditReadingCredentialsChanged} {
				for _, flags := range [][]string{nil, {client.CreditIssueNeedsRefillDate}, {client.CreditIssueNeedsReading}, {client.CreditIssueNeedsRefillDate, client.CreditIssueNeedsReading}} {
					a := &creditAccount{provider: Google, issues: map[string]bool{}, unused: unused}
					for _, flag := range flags {
						a.issues[flag] = true
					}
					a.out.Basis, a.out.OverageText = basis, "$1.00"
					a.out.Unpriced = []client.CreditUnpriced{{Model: "vertex/gemini-2.5-pro", Tokens: 1_200_000}}
					if sentence := a.issueSentenceOf(issue, credit); sentence == "" || containsProviderWord(sentence, googleWords) {
						t.Errorf("%s (basis %q, reading %q, flags %v): %q", issue, basis, unused, flags, sentence)
					}
				}
			}
		}
	}
	in := googleInputOf(t)
	stopped := *in.Meter
	stoppedAt := stopped.FlushedAt
	stopped.StoppedAt, stopped.StopReason = &stoppedAt, client.MeterStopQuiesce
	for _, meter := range []*client.APIMeter{in.Meter, &stopped} {
		in.Meter = meter
		published := Compute(in)
		for _, later := range []time.Duration{0, time.Hour, 6 * time.Hour} {
			for _, a := range client.CreditsAt(published, in.Now.Add(later), client.DefaultCreditStaleAfter).APICredits.Accounts {
				if containsProviderWord(a.Issue, googleWords) {
					t.Errorf("%s %v later: %q", a.Label, later, a.Issue)
				}
				for _, issue := range a.DataIssues {
					if slices.Contains(googleNeverIssues, issue) {
						t.Errorf("%s %v later raises %s", a.Label, later, issue)
					}
				}
			}
		}
	}
	// The meter-gap sentence a reader writes is the one quota-cache would.
	in.Meter = &stopped
	judged := client.CreditsAt(Compute(in), in.Now.Add(10*time.Minute), 0).APICredits.Accounts[0]
	in.Now = in.Now.Add(10 * time.Minute)
	if recomputed := Compute(in).APICredits.Accounts[0]; judged.Issue != client.CreditSentenceGoogleMeterGap || judged.Issue != recomputed.Issue {
		t.Errorf("a stopped meter, judged %q, recomputed %q", judged.Issue, recomputed.Issue)
	}
}

// The pool's next refill is the soonest next grant that adds anything; each
// account refilling then adds min(G, 12 G - left); FullAtEpoch is null, and
// the fraction is of what is available, at most what is used.
func TestStackingPoolNextGrant(t *testing.T) {
	now := instant(t, workedNow)
	accounts := []struct {
		billing, monthly, renews, reading string
		day                               client.MeterBucket
	}{
		// Oct 20: $100 adds $100.
		{"010101-F0FFF0-10XX01", "100", "2026-10-20", "500.00", flashDay(t, "2026-10-02", 30)},
		// Oct 20: $40, with $474.00 left and 12 grants' worth $480.00, adds
		// $6.00.
		{"012345-567890-ABCDEF", "40", "2026-10-20", "477.00", flashDay(t, "2026-10-02", 3)},
		// Oct 15: $10, with $120.00 left already, adds nothing, so is no
		// refill.
		{"0A1B2C-3D4E5F-6A7B8C", "10", "2026-10-15", "123.00", flashDay(t, "2026-10-02", 3)},
		// Oct 25: later.
		{"01D2E3-F4A5B6-C7D8E9", "10", "2026-10-25", "50.00", flashDay(t, "2026-10-02", 3)},
	}
	in := Input{Provider: Google, Now: now, SettingsState: client.CreditSettingsOK,
		Settings: settings.Values{APICredits: map[string]settings.APICredit{}, Renewals: map[string]settings.Renewal{}}}
	orgs := map[string]client.MeterOrganization{}
	for i, a := range accounts {
		id, credential := client.GoogleCreditAccount(a.billing), "c0ffee000000000"+string(rune('a'+i))
		in.Items = append(in.Items, Item{ID: id, Credit: &client.APICredit{Label: a.billing, Position: i, OrganizationID: a.billing}, Credentials: []string{credential}})
		r := storedReading(t, a.billing, a.reading, "2026-10-01T09:00:00Z")
		in.Settings.APICredits[id] = settings.APICredit{MonthlyUSD: a.monthly, Renews: a.renews, Reading: r.Reading, Rev: 1, UpdatedAt: r.UpdatedAt}
		orgs[credential] = googleOrgWith(t, a.day)
	}
	in.Meter = meterOf(now.Add(-time.Minute), orgs)
	d := Compute(in).APICredits
	checkCreditPoolAddsUp(t, d)
	p := d.Pool
	ids := []string{d.Accounts[0].ID, d.Accounts[1].ID}
	if p.NextRefill == nil || p.NextRefill.RefillAtEpoch != instant(t, "2026-10-20T00:00:00Z").Unix() || !slices.Equal(p.NextRefill.AccountIDs, ids) ||
		p.NextRefill.GainText != "$106.00" || p.NextRefill.RefillInSeconds != instant(t, "2026-10-20T00:00:00Z").Unix()-now.Unix() ||
		p.FullAtEpoch != nil || p.FullInSeconds != nil {
		t.Errorf("next refill %s", jsonOf(t, p))
	}
	// $470.00 + $474.00 + $120.00 + $47.00 left of $1,150.00 available. The
	// grant adds $106.00, more than the $39.00 used, so on the bar it fills
	// what was used.
	if p.MonthlyCreditText != "$160.00" || p.AvailableText != "$1,150.00" || p.LeftText != "$1,111.00" || p.UsedText != "$39.00" ||
		p.RemainingFraction != floatOf(big.NewRat(111100, 115000)) || p.NextRefill.GainFraction != floatOf(big.NewRat(3900, 115000)) ||
		p.NextRefill.GainPercent != 3 || p.RemainingFraction+p.NextRefill.GainFraction > 1 {
		t.Errorf("pool %s", jsonOf(t, p))
	}
	// Judged later, the countdown runs and nothing else moves.
	later := client.CreditsAt(Compute(in), now.Add(time.Hour), 0).APICredits.Pool
	if later.NextRefill.RefillInSeconds != p.NextRefill.RefillInSeconds-3600 || later.FullInSeconds != nil {
		t.Errorf("later %s", jsonOf(t, later))
	}
	// With no counted account, nothing is available.
	in.Settings.APICredits = map[string]settings.APICredit{}
	if p := Compute(in).APICredits.Pool; p.HasEstimate || p.Available != nil || p.AvailableText != "" || p.NextRefill != nil {
		t.Errorf("nothing counted %s", jsonOf(t, p))
	}
}

// A bar draws what is left and then what the next grant adds, on the scale of
// what is available. A grant can add more than has been used since the latest
// grant, $100 to the $2.00 left of a $5.00 reading, so its fraction is of what
// was used at most: the bar fills and never passes the whole, while its gain
// says what is added. A grant smaller than what was used keeps its own share.
func TestStackingNextGrantFractionStaysOnTheBar(t *testing.T) {
	now := instant(t, workedNow)
	for _, c := range []struct {
		name, monthly, reading string
		spent                  int64
		left, gain             string
		fraction               float64
		percent                int
	}{
		// $3.00 used of $5.00: the $100.00 grant fills the $3.00.
		{"more than used", "100", "5.00", 3, "$2.00", "$100.00", 0.6, 60},
		// $30.00 used of $50.00: the $10.00 grant is a fifth of the bar.
		{"less than used", "10", "50.00", 30, "$20.00", "$10.00", 0.2, 20},
	} {
		billing, credential := "010101-F0FFF0-10XX01", "c0ffee0000000001"
		id := client.GoogleCreditAccount(billing)
		in := Input{Provider: Google, Now: now, SettingsState: client.CreditSettingsOK,
			Settings: settings.Values{APICredits: map[string]settings.APICredit{}, Renewals: map[string]settings.Renewal{}},
			Items:    []Item{{ID: id, Credit: &client.APICredit{Label: billing, OrganizationID: billing}, Credentials: []string{credential}}},
			Meter:    meterOf(now.Add(-time.Minute), map[string]client.MeterOrganization{credential: googleOrgWith(t, flashDay(t, "2026-10-02", c.spent))})}
		r := storedReading(t, billing, c.reading, "2026-10-01T09:00:00Z")
		in.Settings.APICredits[id] = settings.APICredit{MonthlyUSD: c.monthly, Renews: "2026-10-20", Reading: r.Reading, Rev: 1, UpdatedAt: r.UpdatedAt}
		d := Compute(in).APICredits
		checkCreditPoolAddsUp(t, d)
		// Judged later, nothing on the bar moves.
		for when, p := range map[string]client.CreditPool{"published": d.Pool, "later": client.CreditsAt(Compute(in), now.Add(time.Hour), 0).APICredits.Pool} {
			if p.AvailableText != "$"+c.reading || p.LeftText != c.left || p.NextRefill == nil || p.NextRefill.GainText != c.gain ||
				p.NextRefill.GainFraction != c.fraction || p.NextRefill.GainPercent != c.percent || p.RemainingFraction+p.NextRefill.GainFraction > 1 {
				t.Errorf("%s, %s: pool %s", c.name, when, jsonOf(t, p))
			}
		}
	}
}

// The Google document names its provider, its title, its grant model and its
// price table's provenance, and the Claude and OpenAI ones none of it.
func TestGoogleDocumentNamesItsProvider(t *testing.T) {
	d := Compute(googleInputOf(t)).APICredits
	if d.Provider != client.ProviderGoogleCloud || d.Title != "Google Cloud Credit" || d.Currency != "USD" || d.GrantModel != client.CreditGrantModelStacking ||
		d.Pricing != (client.CreditPricing{AsOf: "2026-12-24", Source: "https://ai.google.dev/gemini-api/docs/pricing", CacheWrites: "5m"}) {
		t.Errorf("document: %q %q %q %+v", d.Provider, d.Title, d.GrantModel, d.Pricing)
	}
	if raw := jsonOf(t, d); !strings.HasPrefix(raw, `{"provider":"google-cloud","title":`) || !strings.Contains(raw, `"grantModel":"stacking","meter":`) {
		t.Errorf("keys: %.160s", raw)
	}
	for name, raw := range map[string]string{"Claude": jsonOf(t, computeFixture(t, "degraded-states")), "OpenAI": jsonOf(t, Compute(openAIInputOf(t)))} {
		// Only editing's available, which every document has, comes first in
		// its object.
		if strings.Contains(raw, "grantModel") || strings.Contains(raw, `,"available":`) || strings.Contains(raw, "availableText") {
			t.Errorf("the %s state names what only Google's has", name)
		}
	}
	// No Google account carries a cache-write difference: every write is at
	// one rate.
	for _, a := range d.Accounts {
		if a.CacheWriteExtra != 0 || a.CacheWriteExtraText != "" {
			t.Errorf("%s: %s", a.Label, jsonOf(t, a))
		}
	}
}

// The Google state, published once and judged by client.CreditsAt at any
// later instant before its valid_until, is the state computed then, with its
// meter counting and stopped at its last save, at every boundary the overlay
// or valid_until covers: the grants and every reading's 40th day.
func TestGoogleOverlayEqualsRecompute(t *testing.T) {
	in := googleInputOf(t)
	checkProviderOverlay(t, "google", in)
	// valid_until is where it stops: at the Sep 12 grant, Prepay's left
	// grows.
	in.Now = in.Meter.FlushedAt
	published := Compute(in)
	in.Now = *published.ValidUntil
	if reflect.DeepEqual(client.CreditsAt(published, in.Now, 0).APICredits.Accounts, Compute(in).APICredits.Accounts) {
		t.Errorf("nothing changes at valid_until %s", in.Now)
	}
}

// The fixture's Google meter is one the Google meter could have written:
// credentials as organizations, buckets in order, usage sorted and in the
// meter's forms, hours within the hours kept and never more than their day,
// and no auth, auth ID, foreign or unattributed count.
func TestGoogleFixtureMeterKeepsTheMetersInvariants(t *testing.T) {
	m, err := client.LoadMeter(client.GoogleMeterPath(googleFixtureSnapshot))
	if err != nil {
		t.Fatal(err)
	}
	if len(m.AuthIDs) != 0 || m.AuthIDsSince != nil || len(m.Auths) != 0 || m.Foreign != 0 || m.Unattributed != 0 || m.LastUnattributedAt != nil {
		t.Errorf("auths %v, auth ids %v, foreign %d, unattributed %d", m.Auths, m.AuthIDs, m.Foreign, m.Unattributed)
	}
	tiers := map[string]bool{"": true, client.MeterTierFlex: true, client.MeterTierPriority: true, client.MeterTierUnknown: true}
	for credential, org := range m.Organizations {
		if !client.ValidGoogleCredential(credential) {
			t.Errorf("%q is not a credential", credential)
		}
		for kind, buckets := range map[string][]client.MeterBucket{"day": org.Days, "hour": org.Hours} {
			for i, b := range buckets {
				if (kind == "day" && !b.Start.Equal(client.MeterDayStart(b.Start))) || (kind == "hour" && !b.Start.Equal(client.MeterHourStart(b.Start))) {
					t.Errorf("%s: misaligned %s bucket %v", credential, kind, b.Start)
				}
				merged := []client.MeterUsage{}
				for _, u := range b.Usage {
					merged = client.MergeMeterUsage(merged, u)
					if client.NormalizeMeterModel(u.Model, "") != u.Model || (u.Prompt != "" && u.Prompt != client.MeterPromptOver200K) || !tiers[u.Tier] {
						t.Errorf("%s: %+v is not a Google meter entry", credential, u)
					}
				}
				if (i > 0 && !buckets[i-1].Start.Before(b.Start)) || b.Start.After(m.FlushedAt) || !reflect.DeepEqual(merged, b.Usage) {
					t.Errorf("%s: bucket %s is out of place or unsorted", credential, b.Start)
				}
			}
		}
		checkMeterHours(t, credential, org, m.FlushedAt)
	}
	for _, u := range m.Unlinked {
		if _, linked := m.Organizations[u.OrganizationID]; linked || !client.ValidGoogleCredential(u.OrganizationID) || u.LastSeenAt.Before(u.FirstSeenAt) {
			t.Errorf("unlinked %+v", u)
		}
	}
}

func TestLostGoogleReadingDayPreservesSpendBeforeGrant(t *testing.T) {
	stored := googleStored(t, "100", "2026-10-05", "200.00", "2026-10-01T09:00:00Z")
	stored.Reading.Baseline.Usage = []client.MeterUsage{{Model: "gemini-3.6-flash", Input: 8_000_000}, {Model: "unknown-model", Input: 200}}
	day := flashDay(t, "2026-10-02", 3)
	day.Usage = append(day.Usage, client.MeterUsage{Model: "unknown-model", Input: 23})
	org := googleOrgWith(t, day)
	org.Since = day.Start
	got := googleCase{org: org, stored: stored}.build(t)
	if got.SpentText != "$3.00" || got.LeftText != "$297.00" || !got.LowerBound || !slices.Contains(got.DataIssues, client.CreditIssueMeterStartedLate) || !slices.Equal(got.Unpriced, []client.CreditUnpriced{{Model: "unknown-model", Tokens: 23}}) {
		t.Fatalf("spent %s left %s unpriced %+v issues %v", got.SpentText, got.LeftText, got.Unpriced, got.DataIssues)
	}
}

func TestGoogleReadingWithTruncatedMergedBaselineDoesNotInventSpend(t *testing.T) {
	at := instant(t, "2026-12-24T12:00:00Z")
	id := client.GoogleCreditAccount(googleBilling)
	keys := []string{googleCredential, "a213c14d9f327e2e"}
	var usage []client.MeterUsage
	for _, model := range []string{"gemini-4-neon", "gemini-4-hydrogen", "gemini-helium", "gemini-3.8-flash", "gemini-3.6-flash"} {
		for _, tier := range []string{"", client.MeterTierFlex, client.MeterTierPriority} {
			usage = append(usage, client.MeterUsage{Model: model, Tier: tier, Requests: 1, Input: 200_000})
		}
	}
	for _, tier := range []string{"", client.MeterTierPriority} {
		usage = append(usage, client.MeterUsage{Model: "gemini-4-carbon", Tier: tier, Requests: 1, Input: 100_000})
	}
	// When an existing (other) entry is in the top fifteen, the excess
	// merges into it and the stored list has only fifteen rows.
	usage = append(usage, client.MeterUsage{Model: client.MeterOtherModel, Requests: 1, Input: 250_000})
	for _, n := range []int{16, 17, 18} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			orgs := map[string]client.MeterOrganization{}
			for i, part := range [][]client.MeterUsage{usage[:9], usage[9:n]} {
				orgs[keys[i]] = client.MeterOrganization{Since: at.Add(-24 * time.Hour), LastSeenAt: &at,
					Days: []client.MeterBucket{bucket(t, "2026-12-24T00:00:00Z", part...)}, Hours: []client.MeterBucket{bucket(t, "2026-12-24T11:00:00Z", part...)}}
			}
			meter := meterOf(at, orgs)
			path := filepath.Join(t.TempDir(), "snapshot.json")
			s := settings.OpenFor(settings.Google, path)
			monthly, renews := "100", "2026-12-20"
			item := settings.APICreditItem{ID: id, OrganizationID: googleBilling, Credentials: keys, MonthlyUSD: &monthly, Renews: &renews, Reading: &settings.ReadingInput{At: at.Format(time.RFC3339), RemainingUSD: "100"}}
			if _, err := s.Apply(settings.Batch{Kind: settings.KindGoogleCloudCredits, APICredits: []settings.APICreditItem{item}}, meter, at); err != nil {
				t.Fatal(err)
			}
			s.Close()
			in := Input{Provider: Google, Now: at, Meter: meter, Settings: settings.OpenFor(settings.Google, path).Current(),
				Items: []Item{{ID: id, Credit: &client.APICredit{Label: "Ultra", OrganizationID: googleBilling}, Credentials: keys}}}
			wantRows := 16
			if n == 18 {
				wantRows = 15
			}
			if r := in.Settings.APICredits[id].Reading; in.Settings.Unreadable || r == nil || len(r.Baseline.Usage) != wantRows {
				t.Fatal("changed the schema-1 baseline cap")
			}
			d := Compute(in).APICredits
			a := d.Accounts[0]
			if n == 16 {
				if !a.HasEstimate || a.LeftText != "$100.00" || a.SpentText != "$0.00" {
					t.Fatal("complete reading lost", a)
				}
			} else if a.HasEstimate || a.Counted || a.State != client.CreditStateNeedsSettings || a.Settings.ReadingUnusedReason != "baselineIncomplete" || a.Settings.Reading == nil || d.Pool.HasEstimate || !strings.Contains(a.Issue, "baseline") {
				t.Fatalf("incomplete reading published left=%q spent=%q reason=%q issue=%q", a.LeftText, a.SpentText, a.Settings.ReadingUnusedReason, a.Issue)
			}
		})
	}
}
