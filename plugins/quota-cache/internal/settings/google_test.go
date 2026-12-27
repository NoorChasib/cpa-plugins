package settings

import (
	"bytes"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/client"
)

// Placeholder Cloud Billing accounts, in the form Google's own example has,
// and CPA auth indexes for their credentials. None is a real account or key.
const (
	billingMain = "010101-F0FFF0-10XX01"
	billingSide = "012345-567890-ABCDEF"
	credOne     = "3a2459eb8a461103"
	credTwo     = "a213c14d9f327e2e"
	credThree   = "a1d7632fe310da41"
)

var googleAccount = client.GoogleCreditAccount(billingMain)

// validGoogleFile is a Google settings file with one of everything it may
// hold: a billing account's monthly credit and grant date, and an AI Studio
// reading whose baseline has Google's service tiers and long-prompt class.
func validGoogleFile() map[string]any {
	return map[string]any{
		"schema":   1,
		"revision": 9,
		"apiCredits": map[string]any{
			googleAccount: map[string]any{
				"monthlyUsd": "100",
				"renews":     "2026-11-15",
				"reading": map[string]any{
					"remainingUsd":   "640.25",
					"at":             "2026-12-17T15:20:00Z",
					"enteredAt":      "2026-12-17T15:24:00Z",
					"organizationId": billingMain,
					"baseline": map[string]any{
						"dayStart": "2026-12-17T00:00:00Z",
						"until":    "2026-12-17T15:00:00Z",
						"usage": []any{
							map[string]any{"model": "gemini-3.6-flash", "requests": 3, "input": 1200, "output": 800},
							map[string]any{"model": "gemini-3.1-pro-preview", "prompt": "over_200k", "tier": "priority", "requests": 1, "input": 250000},
							map[string]any{"model": "vertex/gemini-2.5-pro", "tier": "flex", "requests": 1, "input": 10},
						},
					},
				},
				"rev":       9,
				"updatedAt": "2026-12-17T15:24:00Z",
			},
		},
		"renewals": map[string]any{},
	}
}

// googleOrganizations is a Google organizations file listing two billing
// accounts, the first with two credentials and the second with none.
func googleOrganizations(credentials ...any) map[string]any {
	first := []any{credOne, credTwo}
	if credentials != nil {
		first = credentials
	}
	return map[string]any{
		"schema": 1, "revision": "3",
		"organizations": []any{
			map[string]any{"label": "Ultra", "organization_id": billingMain, "credentials": first, "rev": "3", "updated_at": "2026-12-17T09:00:00Z"},
			map[string]any{"label": "Side", "organization_id": billingSide, "credentials": []any{}, "rev": "2", "updated_at": "2026-12-16T09:00:00Z"},
		},
	}
}

func googleAdd(label, billing string, credentials ...string) OrganizationOp {
	return OrganizationOp{Op: OpAdd, Label: label, OrganizationID: billing, Credentials: credentials}
}

func googleCredentials(billing string, credentials ...string) OrganizationOp {
	if credentials == nil {
		credentials = []string{}
	}
	return OrganizationOp{Op: OpCredentials, ID: client.GoogleCreditAccount(billing), Credentials: credentials}
}

// The Google settings file has the settings file's schema with Google's
// rules: "gcb-" account ids, billing account IDs in their normalized form,
// Google's prompt class and service tiers, and never a renewal date. Each
// file loads under its own provider's rules and fails the others'.
func TestGoogleSettingsFileLoadRules(t *testing.T) {
	snapshot := snapshotIn(t.TempDir())
	path := client.GoogleSettingsPath(snapshot)
	if s := OpenFor(Google, snapshot); s.Path() != path || s.Path() == Open(snapshot).Path() || s.Path() == OpenFor(OpenAI, snapshot).Path() || exists(path) {
		t.Fatalf("the Google store keeps %s", s.Path())
	}
	raw := marshal(t, validGoogleFile())
	place(t, path, raw)
	v := LoadFor(Google, path)
	credit := v.APICredits[googleAccount]
	if v.Unreadable || v.Revision != 9 || len(v.Renewals) != 0 || credit.MonthlyUSD != "100" || credit.Renews != "2026-11-15" || credit.Reading == nil ||
		credit.Reading.OrganizationID != billingMain || len(credit.Reading.Baseline.Usage) != 3 {
		t.Fatalf("values = %+v, reading %+v", v, credit.Reading)
	}
	encoded, err := encode(v)
	if err != nil || !bytes.Contains(encoded, []byte(`"renewals": {}`)) {
		t.Fatalf("encoded %s, %v", encoded, err)
	}
	if again, err := decodeFor(Google, encoded); err != nil || !reflect.DeepEqual(again, v) {
		t.Fatalf("round trip: %+v, %v", again, err)
	}
	if _, err := decodeFor(Claude, raw); err == nil {
		t.Error("the Claude rules loaded the Google file")
	}
	if _, err := decodeFor(OpenAI, raw); err == nil {
		t.Error("the OpenAI rules loaded the Google file")
	}
	if _, err := decodeFor(Google, marshal(t, validOpenAIFile())); err == nil {
		t.Error("the Google rules loaded the OpenAI file")
	}
	if _, err := decodeFor(Google, marshal(t, validFile())); err == nil {
		t.Error("the Google rules loaded the Claude file")
	}
	// Every prompt class and service tier the Google meter writes loads.
	for _, prompt := range []string{"", client.MeterPromptOver200K} {
		for _, tier := range []string{"", client.MeterTierFlex, client.MeterTierPriority, client.MeterTierUnknown} {
			f := validGoogleFile()
			baselineOf(f, googleAccount)["usage"] = []any{map[string]any{"model": "gemini-3.6-flash", "prompt": prompt, "tier": tier, "input": 1}}
			if _, err := decodeFor(Google, marshal(t, f)); err != nil {
				t.Errorf("prompt %q tier %q: %v", prompt, tier, err)
			}
		}
	}
	apiCredit := func(f map[string]any) map[string]any {
		return f["apiCredits"].(map[string]any)[googleAccount].(map[string]any)
	}
	reading := func(f map[string]any) map[string]any { return apiCredit(f)["reading"].(map[string]any) }
	usage := func(f map[string]any, entry map[string]any) { baselineOf(f, googleAccount)["usage"] = []any{entry} }
	for name, break_ := range map[string]func(map[string]any){
		"an OpenAI account id":     func(f map[string]any) { f["apiCredits"] = map[string]any{openAIAccount: apiCredit(f)} },
		"a Claude account id":      func(f map[string]any) { f["apiCredits"] = map[string]any{accountA: apiCredit(f)} },
		"an upper-case account id": func(f map[string]any) { f["apiCredits"] = map[string]any{strings.ToUpper(googleAccount): apiCredit(f)} },
		"a renewal date":           func(f map[string]any) { f["renewals"] = validFile()["renewals"] },
		"a lower-case billing id":  func(f map[string]any) { reading(f)["organizationId"] = strings.ToLower(billingMain) },
		"a padded billing id":      func(f map[string]any) { reading(f)["organizationId"] = " " + billingMain },
		"a billing resource name":  func(f map[string]any) { reading(f)["organizationId"] = "billingAccounts/" + billingMain },
		"an OpenAI organization":   func(f map[string]any) { reading(f)["organizationId"] = openAIPro },
		"OpenAI's long class": func(f map[string]any) {
			usage(f, map[string]any{"model": "gemini-3.6-flash", "prompt": client.MeterPromptOver272K, "input": 1})
		},
		"Claude's long class": func(f map[string]any) {
			usage(f, map[string]any{"model": "gemini-3.6-flash", "prompt": client.MeterPromptOver100K, "input": 1})
		},
		"OpenAI's fast tier": func(f map[string]any) {
			usage(f, map[string]any{"model": "gemini-3.6-flash", "tier": client.MeterTierFast, "input": 1})
		},
		"OpenAI's ultrafast tier": func(f map[string]any) {
			usage(f, map[string]any{"model": "gemini-3.6-flash", "tier": client.MeterTierUltrafast, "input": 1})
		},
		"a tier as Vertex names it": func(f map[string]any) {
			usage(f, map[string]any{"model": "gemini-3.6-flash", "tier": "on_demand_flex", "input": 1})
		},
		"a model not normalized": func(f map[string]any) { usage(f, map[string]any{"model": "Gemini-3.6-Flash", "input": 1}) },
	} {
		dir := t.TempDir()
		f := validGoogleFile()
		break_(f)
		raw := marshal(t, f)
		place(t, client.GoogleSettingsPath(snapshotIn(dir)), raw)
		s := OpenFor(Google, snapshotIn(dir))
		if v := s.Current(); !v.Unreadable || len(v.APICredits) != 0 || s.Status().State != client.CreditSettingsUnreadable {
			t.Errorf("%s: loaded as %+v", name, v)
			continue
		}
		if after := readFile(t, s.Path()); !bytes.Equal(after, raw) {
			t.Errorf("%s: the unreadable file was overwritten", name)
		}
	}
}

// The Google organizations file lists each billing account's credentials:
// present, sorted, CPA auth indexes, at most 16 across every account, and
// none on two accounts.
// Claude's and OpenAI's files keep refusing the key, and Google's an entry
// without it.
func TestGoogleOrganizationsFileLoadRules(t *testing.T) {
	snapshot := snapshotIn(t.TempDir())
	raw := marshal(t, googleOrganizations())
	place(t, client.GoogleOrganizationsPath(snapshot), raw)
	o := OpenOrganizationsFor(Google, snapshot).Current()
	want := []Organization{
		{Label: "Ultra", OrganizationID: billingMain, Credentials: []string{credOne, credTwo}, Rev: 3, UpdatedAt: at(t, "2026-12-17T09:00:00Z")},
		{Label: "Side", OrganizationID: billingSide, Credentials: []string{}, Rev: 2, UpdatedAt: at(t, "2026-12-16T09:00:00Z")},
	}
	if o.State != client.OrganizationsStateOK || o.Revision != 3 || !reflect.DeepEqual(o.Items, want) {
		t.Fatalf("loaded %+v", o)
	}
	if Google.AccountOf(o.Items[0]) != googleAccount || !Google.ValidAPICreditID(googleAccount) || OpenAI.ValidAPICreditID(googleAccount) || ValidAPICreditID(googleAccount) {
		t.Fatalf("account %s", Google.AccountOf(o.Items[0]))
	}
	if !Google.ListsCredentials() || Claude.ListsCredentials() || OpenAI.ListsCredentials() {
		t.Fatal("only Google lists credentials")
	}
	encoded, err := encodeOrganizationsFor(Google, o)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := decodeOrganizationsFor(Google, encoded); err != nil || !reflect.DeepEqual(again, o) {
		t.Fatalf("round trip %+v, %v", again, err)
	}
	if !bytes.Contains(encoded, []byte(`"credentials": []`)) || !bytes.Contains(encoded, []byte(`"organization_id": "`+billingMain+`",
      "credentials": [`)) {
		t.Fatalf("encoded %s", encoded)
	}
	// The other providers' rules refuse the file, and Google's theirs.
	if _, err := decodeOrganizationsFor(OpenAI, raw); err == nil {
		t.Error("the OpenAI rules loaded a file with credentials")
	}
	if _, err := decodeOrganizationsFor(Claude, raw); err == nil {
		t.Error("the Claude rules loaded a file with credentials")
	}
	withoutCredentials := googleOrganizations()
	for _, entry := range withoutCredentials["organizations"].([]any) {
		delete(entry.(map[string]any), "credentials")
	}
	if _, err := decodeOrganizationsFor(Google, marshal(t, withoutCredentials)); err == nil {
		t.Error("the Google rules loaded entries without credentials")
	}
	for name, tc := range map[string]struct {
		entry       int
		credentials any
	}{
		"null":                {0, nil},
		"a string":            {0, credOne},
		"a number in it":      {0, []any{credOne, 7}},
		"unsorted":            {0, []any{credTwo, credOne}},
		"twice":               {0, []any{credOne, credOne}},
		"upper case":          {0, []any{strings.ToUpper(credOne)}},
		"too short":           {0, []any{credOne[:15]}},
		"an auth ID":          {0, []any{"gemini:apikey:5f7c5ed3e021"}},
		"padded":              {0, []any{" " + credOne}},
		"seventeen":           {0, seventeenCredentials()},
		"the other account's": {1, []any{credOne}},
	} {
		f := googleOrganizations()
		f["organizations"].([]any)[tc.entry].(map[string]any)["credentials"] = tc.credentials
		if _, err := decodeOrganizationsFor(Google, marshal(t, f)); err == nil {
			t.Errorf("%s: loaded", name)
		}
	}
	sixteen := seventeenCredentials()[:16]
	if _, err := decodeOrganizationsFor(Google, marshal(t, googleOrganizations(sixteen...))); err != nil {
		t.Errorf("sixteen credentials: %v", err)
	}
	// The 16 are across every billing account, as many as the Google meter
	// links.
	across := googleOrganizations(sixteen...)
	across["organizations"].([]any)[1].(map[string]any)["credentials"] = seventeenCredentials()[16:]
	if _, err := decodeOrganizationsFor(Google, marshal(t, across)); err == nil {
		t.Error("seventeen credentials across two billing accounts: loaded")
	}
	// credentials_changed_at may be absent, is in the one instant form, and is
	// in no other provider's file.
	if bytes.Contains(encoded, []byte("credentials_changed_at")) {
		t.Errorf("an entry without it: %s", encoded)
	}
	for name, tc := range map[string]struct {
		changed any
		loads   bool
	}{
		"an instant":              {"2026-12-17T09:00:00Z", true},
		"empty":                   {"", false},
		"a date":                  {"2026-12-17", false},
		"with a fraction":         {"2026-12-17T09:00:00.5Z", false},
		"in another time zone":    {"2026-12-17T10:00:00+01:00", false},
		"seconds since the epoch": {1797498000, false},
	} {
		f := googleOrganizations()
		f["organizations"].([]any)[0].(map[string]any)["credentials_changed_at"] = tc.changed
		o, err := decodeOrganizationsFor(Google, marshal(t, f))
		if (err == nil) != tc.loads || (tc.loads && !o.Items[0].CredentialsChangedAt.Equal(at(t, "2026-12-17T09:00:00Z"))) {
			t.Errorf("credentials_changed_at %s: %+v, %v", name, o.Items, err)
		}
	}
	for _, p := range []*Provider{Claude, OpenAI} {
		f := validOrganizations()
		f["organizations"].([]any)[0].(map[string]any)["credentials_changed_at"] = "2026-12-17T09:00:00Z"
		if _, err := decodeOrganizationsFor(p, marshal(t, f)); err == nil {
			t.Errorf("%s's rules loaded credentials_changed_at", p.organizationsKind)
		}
	}
	// A Claude or OpenAI file is not a Google file: no credentials key.
	if _, err := decodeOrganizationsFor(Google, marshal(t, validOrganizations())); err == nil {
		t.Error("the Google rules loaded the Claude file")
	}
}

// seventeenCredentials is 17 distinct auth indexes, sorted.
func seventeenCredentials() []any {
	out := []any{}
	for i := range 17 {
		out = append(out, fmt.Sprintf("%016x", i))
	}
	return out
}

// A batch adds billing accounts with or without credentials, replaces an
// account's credentials with the credentials op, keeps each credential on
// one account, and refuses what the rules refuse with its code, writing
// nothing. A rename keeps the credentials.
func TestGoogleOrganizationsBatch(t *testing.T) {
	snapshot := snapshotIn(t.TempDir())
	s := OpenOrganizationsFor(Google, snapshot)
	result, err := s.Apply(OrganizationsBatch{Ops: []OrganizationOp{
		googleAdd("Ultra", strings.ToLower(billingMain), credTwo, credOne),
		googleAdd("Side", " "+billingSide),
	}}, orgNow)
	if err != nil || result.Added != 2 || result.Revision != orgFirst {
		t.Fatalf("added %+v, %v", result, err)
	}
	want := []Organization{
		{Label: "Ultra", OrganizationID: billingMain, Credentials: []string{credOne, credTwo}, CredentialsChangedAt: orgNow, Rev: orgFirst, UpdatedAt: orgNow},
		{Label: "Side", OrganizationID: billingSide, Credentials: []string{}, CredentialsChangedAt: orgNow, Rev: orgFirst, UpdatedAt: orgNow},
	}
	if items := s.Current().Items; !reflect.DeepEqual(items, want) {
		t.Fatalf("items\n%+v\nwant\n%+v", items, want)
	}
	raw := readFile(t, s.Path())
	if !bytes.Contains(raw, []byte(`"credentials": [
        "`+credOne+`",
        "`+credTwo+`"
      ]`)) || !bytes.Contains(raw, []byte(`"credentials": []`)) {
		t.Fatalf("wrote %s", raw)
	}

	base := RevisionText(orgFirst)
	checkRejectedOperations(t, s, base, map[string]rejectedOperation{
		"a billing id of the wrong shape": {googleAdd("Other", "0123-4567"), CodeInvalidOrganizationID, "organizationId"},
		"a billing id listed already":     {googleAdd("Other", billingMain), CodeDuplicateOrganization, "organizationId"},
		"an invalid credential":           {googleAdd("Other", "0A1B2C-3D4E5F-6A7B8C", "nope"), CodeInvalidCredentials, "credentials"},
		"a credential twice":              {googleAdd("Other", "0A1B2C-3D4E5F-6A7B8C", credThree, credThree), CodeDuplicateCredential, "credentials"},
		"another account's credential":    {googleAdd("Other", "0A1B2C-3D4E5F-6A7B8C", credOne), CodeDuplicateCredential, "credentials"},
		"another account's, replaced":     {googleCredentials(billingSide, credTwo), CodeDuplicateCredential, "credentials"},
		"seventeen credentials":           {googleCredentials(billingSide, anyStrings(seventeenCredentials())...), CodeInvalidCredentials, "credentials"},
		"seventeen across the accounts":   {googleCredentials(billingSide, anyStrings(seventeenCredentials()[:15])...), CodeInvalidCredentials, "credentials"},
		"seventeen across, added":         {googleAdd("Other", "0A1B2C-3D4E5F-6A7B8C", anyStrings(seventeenCredentials()[:15])...), CodeInvalidCredentials, "credentials"},
		"an upper-case credential":        {googleCredentials(billingSide, strings.ToUpper(credThree)), CodeInvalidCredentials, "credentials"},
		"an unknown account":              {googleCredentials("0A1B2C-3D4E5F-6A7B8C", credThree), CodeUnknownID, "id"},
		"an OpenAI account id":            {OrganizationOp{Op: OpCredentials, ID: openAIAccount, Credentials: []string{credThree}}, CodeUnknownID, "id"},
	})

	// Moving a credential takes it off one account, then onto the other, in
	// one batch; a rename keeps the credentials.
	later := orgNow.Add(time.Minute)
	result, err = s.Apply(OrganizationsBatch{BaseRevision: base, Ops: []OrganizationOp{
		googleCredentials(billingMain, credOne),
		googleCredentials(billingSide, credThree, credTwo),
		{Op: OpRename, ID: googleAccount, Label: "Ultra 20x"},
	}}, later)
	if err != nil || result.Revision != orgFirst+1 || !reflect.DeepEqual(result, OrganizationsResult{Organizations: s.Current(), Renamed: 1, Credentials: 2}) {
		t.Fatalf("moved %+v, %v", result, err)
	}
	want = []Organization{
		{Label: "Ultra 20x", OrganizationID: billingMain, Credentials: []string{credOne}, CredentialsChangedAt: later, Rev: orgFirst + 1, UpdatedAt: later},
		{Label: "Side", OrganizationID: billingSide, Credentials: []string{credThree, credTwo}, CredentialsChangedAt: later, Rev: orgFirst + 1, UpdatedAt: later},
	}
	if items := s.Current().Items; !reflect.DeepEqual(items, want) {
		t.Fatalf("items\n%+v\nwant\n%+v", items, want)
	}
	// The same credentials again, in any order, change nothing; clearing them
	// leaves an empty list.
	result, err = s.Apply(OrganizationsBatch{BaseRevision: RevisionText(orgFirst + 1), Ops: []OrganizationOp{googleCredentials(billingSide, credThree, credTwo)}}, later.Add(time.Second))
	if err != nil || !result.Unchanged {
		t.Fatalf("unchanged %+v, %v", result, err)
	}
	if _, err := s.Apply(OrganizationsBatch{BaseRevision: RevisionText(orgFirst + 1), Ops: []OrganizationOp{googleCredentials(billingMain)}}, later.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if items := s.Current().Items; items[0].Credentials == nil || len(items[0].Credentials) != 0 {
		t.Fatalf("cleared %+v", items[0])
	}
	// What the store hands out is a copy, credentials included.
	copied := s.Current()
	copied.Items[1].Credentials[0] = "ffffffffffffffff"
	if s.Current().Items[1].Credentials[0] != credThree {
		t.Fatal("a caller changed the store's credentials")
	}
	if o := LoadOrganizationsFor(Google, s.Path()); !reflect.DeepEqual(o, s.Current()) {
		t.Fatalf("loaded %+v", o)
	}
	// Removing an account frees its credentials for another.
	if _, err := s.Apply(OrganizationsBatch{BaseRevision: RevisionText(orgFirst + 2), Ops: []OrganizationOp{
		{Op: OpRemove, ID: client.GoogleCreditAccount(billingSide)}, googleCredentials(billingMain, credTwo),
	}}, later.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	if items := s.Current().Items; len(items) != 1 || !slices.Equal(items[0].Credentials, []string{credTwo}) {
		t.Fatalf("after the remove %+v", items)
	}

	// Neither other provider's store takes credentials.
	for name, p := range map[string]*Provider{"Claude": Claude, "OpenAI": OpenAI} {
		other := OpenOrganizationsFor(p, snapshotIn(t.TempDir()))
		var fail *OpError
		if _, err := other.Apply(OrganizationsBatch{Ops: []OrganizationOp{{Op: OpCredentials, ID: "x", Credentials: []string{credOne}}}}, orgNow); !errors.As(err, &fail) || fail.Code != ErrInvalidRequest.Error() {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// credentials_changed_at is when an account's credentials were last set: its
// add, or a credentials op that changed them, both accounts' when one moves. A
// rename and the same credentials again leave it as it was, removing an
// account and adding it back sets it anew, and it is kept in the file.
func TestGoogleCredentialsChangedAt(t *testing.T) {
	s := OpenOrganizationsFor(Google, snapshotIn(t.TempDir()))
	now := orgNow
	for _, step := range []struct {
		name string
		ops  []OrganizationOp
		// main and side are the minutes after orgNow each account's
		// credentials were set.
		main, side int
	}{
		{"the add", []OrganizationOp{googleAdd("Ultra", billingMain, credOne, credTwo), googleAdd("Side", billingSide)}, 0, 0},
		{"a rename", []OrganizationOp{{Op: OpRename, ID: googleAccount, Label: "Ultra 20x"}}, 0, 0},
		{"the same credentials, and a rename", []OrganizationOp{googleCredentials(billingMain, credTwo, credOne), {Op: OpRename, ID: googleAccount, Label: "Ultra"}}, 0, 0},
		{"a move", []OrganizationOp{googleCredentials(billingMain, credOne), googleCredentials(billingSide, credTwo)}, 3, 3},
		{"one more on one", []OrganizationOp{googleCredentials(billingSide, credTwo, credThree)}, 3, 4},
		{"a rename after it", []OrganizationOp{{Op: OpRename, ID: googleAccount, Label: "Ultra 20x"}}, 3, 4},
		{"removed and added back", []OrganizationOp{{Op: OpRemove, ID: client.GoogleCreditAccount(billingSide)}, googleAdd("Side", billingSide, credTwo)}, 3, 6},
	} {
		if _, err := s.Apply(OrganizationsBatch{BaseRevision: RevisionText(s.Current().Revision), Ops: step.ops}, now); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		o := s.Current()
		for i, minutes := range []int{step.main, step.side} {
			want := orgNow.Add(time.Duration(minutes) * time.Minute)
			if got := o.Items[i].CredentialsChangedAt; !got.Equal(want) {
				t.Errorf("%s: %s changed at %v, want %v", step.name, o.Items[i].Label, got, want)
			}
		}
		if again := LoadOrganizationsFor(Google, s.Path()); !reflect.DeepEqual(again, o) {
			t.Errorf("%s: loaded %+v", step.name, again)
		}
		now = now.Add(time.Minute)
	}
}

// Each change is stamped after the last one, so a reading saved between two
// changes in one second, which is stamped after the first, is never after the
// second.
func TestGoogleCredentialsChangedInOneSecond(t *testing.T) {
	s := OpenOrganizationsFor(Google, snapshotIn(t.TempDir()))
	for i, ops := range [][]OrganizationOp{
		{googleAdd("Ultra", billingMain, credOne, credTwo)}, {googleCredentials(billingMain, credOne)}, {googleCredentials(billingMain, credTwo)},
	} {
		if _, err := s.Apply(OrganizationsBatch{BaseRevision: RevisionText(s.Current().Revision), Ops: ops}, orgNow); err != nil {
			t.Fatal(err)
		}
		item := s.Current().Items[0]
		if want := orgNow.Add(time.Duration(i) * time.Second); !item.CredentialsChangedAt.Equal(want) || !item.UpdatedAt.Equal(orgNow) {
			t.Errorf("change %d: %+v, want changed at %v", i, item, want)
		}
	}
}

func anyStrings(values []any) []string {
	out := []string{}
	for _, v := range values {
		out = append(out, v.(string))
	}
	return out
}

// The file lists at most 16 credentials across every billing account, as
// many as the Google meter links as organizations, so its file keeps the
// meter file's caps. Each op is judged on the list as it stands after it: an
// account's own credentials replaced are not counted twice, and moving some
// off one account in an earlier op makes room for another's.
func TestGoogleCredentialsAcrossBillingAccounts(t *testing.T) {
	all := anyStrings(seventeenCredentials())
	sixteen, seventeenth := all[:16], all[16]
	list := []Organization{
		{Label: "Ultra", OrganizationID: billingMain, Credentials: slices.Clone(sixteen[:10]), Rev: 1, UpdatedAt: orgNow},
		{Label: "Side", OrganizationID: billingSide, Credentials: []string{}, Rev: 1, UpdatedAt: orgNow},
	}
	side := func(credentials ...string) OrganizationOp { return googleCredentials(billingSide, credentials...) }
	for name, tc := range map[string]struct {
		ops  []OrganizationOp
		fail *OpError
	}{
		"sixteen in all":             {ops: []OrganizationOp{side(sixteen[10:]...)}},
		"seventeen in all":           {ops: []OrganizationOp{side(append(slices.Clone(sixteen[10:]), seventeenth)...)}, fail: &OpError{Code: CodeInvalidCredentials, Op: 0, Field: "credentials"}},
		"a seventeenth on an add":    {ops: []OrganizationOp{side(sixteen[10:]...), googleAdd("Other", "0A1B2C-3D4E5F-6A7B8C", seventeenth)}, fail: &OpError{Code: CodeInvalidCredentials, Op: 1, Field: "credentials"}},
		"an account's own, replaced": {ops: []OrganizationOp{googleCredentials(billingMain, sixteen...)}},
		"room made by an earlier op": {ops: []OrganizationOp{googleCredentials(billingMain, sixteen[:9]...), side(append(slices.Clone(sixteen[10:]), seventeenth)...)}},
		"room made by a remove":      {ops: []OrganizationOp{{Op: OpRemove, ID: googleAccount}, side(all[1:]...)}},
	} {
		_, _, fail := OrganizationsBatch{Ops: tc.ops}.apply(Google, list, 2, orgNow)
		if !reflect.DeepEqual(fail, tc.fail) {
			t.Errorf("%s: %v, want %v", name, fail, tc.fail)
		}
	}
}

// The Google billing accounts card's batch is the organizations card's with
// credentials: optional on an add, and the whole of a credentials op. It
// parses only for Google, and neither other provider's parser takes a
// credentials key or op.
func TestParseOrganizationsBatchGoogleKind(t *testing.T) {
	ops := `"ops":[
		{"op":"add","label":"Ultra","organizationId":"` + billingMain + `","credentials":["` + credOne + `"]},
		{"op":"add","label":"Side","organizationId":"` + billingSide + `"},
		{"op":"credentials","id":"` + googleAccount + `","credentials":[]},
		{"op":"rename","id":"` + googleAccount + `","label":"Ultra 20x"},
		{"op":"remove","id":"` + googleAccount + `"}]}`
	google := `{"kind":"googleOrganizations","baseRevision":"4",` + ops
	want := OrganizationsBatch{BaseRevision: "4", Ops: []OrganizationOp{
		{Op: OpAdd, Label: "Ultra", OrganizationID: billingMain, Credentials: []string{credOne}},
		{Op: OpAdd, Label: "Side", OrganizationID: billingSide},
		{Op: OpCredentials, ID: googleAccount, Credentials: []string{}},
		{Op: OpRename, ID: googleAccount, Label: "Ultra 20x"},
		{Op: OpRemove, ID: googleAccount},
	}}
	if b, err := ParseOrganizationsBatchFor(Google, []byte(google)); err != nil || !reflect.DeepEqual(b, want) {
		t.Fatalf("%+v %v", b, err)
	}
	if kind := RequestKind([]byte(google)); kind != KindGoogleOrganizations {
		t.Fatalf("kind %q", kind)
	}
	plain := `{"op":"add","label":"Pro","organizationId":"` + openAIPro + `"}`
	for name, tc := range map[string]struct {
		p   *Provider
		raw string
	}{
		"Google's kind for OpenAI":              {OpenAI, google},
		"Google's kind for Claude":              {Claude, google},
		"OpenAI's kind for Google":              {Google, `{"kind":"openaiOrganizations","baseRevision":"","ops":[` + plain + `]}`},
		"credentials on an OpenAI add":          {OpenAI, `{"kind":"openaiOrganizations","baseRevision":"","ops":[{"op":"add","label":"Pro","organizationId":"` + openAIPro + `","credentials":[]}]}`},
		"a credentials op for OpenAI":           {OpenAI, `{"kind":"openaiOrganizations","baseRevision":"","ops":[{"op":"credentials","id":"` + openAIAccount + `","credentials":[]}]}`},
		"a credentials op for Claude":           {Claude, `{"kind":"organizations","baseRevision":"","ops":[{"op":"credentials","id":"` + accountA + `","credentials":[]}]}`},
		"null credentials on an add":            {Google, `{"kind":"googleOrganizations","baseRevision":"","ops":[{"op":"add","label":"A","organizationId":"` + billingMain + `","credentials":null}]}`},
		"a string for credentials":              {Google, `{"kind":"googleOrganizations","baseRevision":"","ops":[{"op":"credentials","id":"` + googleAccount + `","credentials":"` + credOne + `"}]}`},
		"null element on add":                   {Google, strings.Replace(google, `["`+credOne+`"]`, `[null]`, 1)},
		"null element on credentials op":        {Google, strings.Replace(google, `"credentials":[]`, `"credentials":[null]`, 1)},
		"a number among the credentials":        {Google, `{"kind":"googleOrganizations","baseRevision":"","ops":[{"op":"credentials","id":"` + googleAccount + `","credentials":[1]}]}`},
		"a credentials op without them":         {Google, `{"kind":"googleOrganizations","baseRevision":"","ops":[{"op":"credentials","id":"` + googleAccount + `"}]}`},
		"a credentials op with a label":         {Google, `{"kind":"googleOrganizations","baseRevision":"","ops":[{"op":"credentials","id":"` + googleAccount + `","label":"x","credentials":[]}]}`},
		"credentials on a rename":               {Google, `{"kind":"googleOrganizations","baseRevision":"","ops":[{"op":"rename","id":"` + googleAccount + `","label":"x","credentials":[]}]}`},
		"an API credit kind for Google":         {Google, `{"kind":"googleCloudCredits","baseRevision":"","ops":[` + plain + `]}`},
		"an unknown top key":                    {Google, `{"kind":"googleOrganizations","baseRevision":"","ops":[` + plain + `],"credentials":[]}`},
		"an object for credentials":             {Google, `{"kind":"googleOrganizations","baseRevision":"","ops":[{"op":"credentials","id":"` + googleAccount + `","credentials":{}}]}`},
		"null credentials on a credentials op":  {Google, `{"kind":"googleOrganizations","baseRevision":"","ops":[{"op":"credentials","id":"` + googleAccount + `","credentials":null}]}`},
		"a null id on a credentials op":         {Google, `{"kind":"googleOrganizations","baseRevision":"","ops":[{"op":"credentials","id":null,"credentials":[]}]}`},
		"Google's kind, Claude's way, unparsed": {Claude, `{"kind":"googleOrganizations","baseRevision":"","ops":[` + plain + `]}`},
	} {
		if _, err := ParseOrganizationsBatchFor(tc.p, []byte(tc.raw)); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The Google Cloud credit card's batch has exactly the API credits card's
// shape and bounds, and its kind. A Google reading is never before a refill:
// its grants stack, so only Google's kind skips that rule.
func TestGoogleCloudCreditsBatch(t *testing.T) {
	body := `{"kind":"googleCloudCredits","items":[{"id":"` + googleAccount + `","baseRevision":"9","monthlyUsd":"100","renews":"2026-11-15",
		"reading":{"remainingUsd":"640.25","at":"2026-12-17T15:20:00Z"}}]}`
	b, err := ParseBatch([]byte(body))
	want := []APICreditItem{{ID: googleAccount, BaseRevision: "9", MonthlyUSD: ptr("100"), Renews: ptr("2026-11-15"),
		Reading: &ReadingInput{RemainingUSD: "640.25", At: "2026-12-17T15:20:00Z"}}}
	if err != nil || b.Kind != KindGoogleCloudCredits || !reflect.DeepEqual(b.APICredits, want) || RequestKind([]byte(body)) != KindGoogleCloudCredits {
		t.Fatalf("%+v %v", b, err)
	}
	if _, err := ParseBatch([]byte(strings.Replace(body, `"reading"`, `"credentials":[],"reading"`, 1))); !errors.Is(err, ErrInvalidRequest) {
		t.Errorf("credentials on an API credit row: %v", err)
	}
	// Grant day the 15th; the reading on the 14th is before the last grant.
	now := at(t, "2026-12-15T10:00:00Z")
	reading := &ReadingInput{RemainingUSD: "640.25", At: "2026-12-14T23:00:00Z"}
	for kind, wantCode := range map[string]string{KindGoogleCloudCredits: "", KindOpenAIAPICredits: CodeReadingBeforeRefill, KindAPICredits: CodeReadingBeforeRefill} {
		batch := Batch{Kind: kind, APICredits: []APICreditItem{{ID: googleAccount, MonthlyUSD: ptr("100"), Renews: ptr("2026-11-15"), Reading: reading}}}
		fail := batch.Check(Values{APICredits: map[string]APICredit{}}, now)
		if (fail == nil) != (wantCode == "") || (fail != nil && fail.Code != wantCode) {
			t.Errorf("%s: %+v", kind, fail)
		}
	}
	// The window a new reading's time falls in is the same for Google.
	old := Batch{Kind: KindGoogleCloudCredits, APICredits: []APICreditItem{{ID: googleAccount, Reading: &ReadingInput{RemainingUSD: "1", At: "2026-12-13T09:00:00Z"}}}}
	if fail := old.Check(Values{APICredits: map[string]APICredit{}}, now); fail == nil || fail.Code != CodeReadingTime {
		t.Errorf("a reading two days old: %+v", fail)
	}
}

// A new AI Studio reading's baseline is the merged usage of the billing
// account's credentials, from its day's hours up to its own, and empty when
// none is in the meter. A save to the Google store writes the Google file,
// with the billing account as the reading's organization.
func TestAGoogleReadingTakesTheMergedBaseline(t *testing.T) {
	snapshot := snapshotIn(t.TempDir())
	s := OpenFor(Google, snapshot)
	now := at(t, "2026-12-17T16:00:00Z")
	hour := func(start string, usage ...client.MeterUsage) client.MeterBucket {
		return client.MeterBucket{Start: at(t, start), Usage: usage}
	}
	org := func(hours ...client.MeterBucket) client.MeterOrganization {
		return client.MeterOrganization{Since: at(t, "2026-12-01T00:00:00Z"), Days: []client.MeterBucket{}, Hours: hours}
	}
	meter := &client.APIMeter{Schema: 1, FlushedAt: at(t, "2026-12-17T15:59:00Z"), Organizations: map[string]client.MeterOrganization{
		credOne: org(
			hour("2026-12-16T23:00:00Z", client.MeterUsage{Model: "gemini-3.6-flash", Input: 999}),
			hour("2026-12-17T09:00:00Z", client.MeterUsage{Model: "gemini-3.6-flash", Requests: 2, Input: 1000, Output: 100}),
			hour("2026-12-17T15:00:00Z", client.MeterUsage{Model: "gemini-3.6-flash", Input: 50}),
		),
		credTwo: org(
			hour("2026-12-17T10:00:00Z", client.MeterUsage{Model: "gemini-3.6-flash", Requests: 1, Input: 500, Output: 50},
				client.MeterUsage{Model: "gemini-4-carbon", Tier: client.MeterTierPriority, Requests: 1, Input: 7}),
		),
		// Not this account's credential.
		credThree: org(hour("2026-12-17T10:00:00Z", client.MeterUsage{Model: "gemini-3.6-flash", Requests: 9, Input: 9000})),
	}}
	reading := &ReadingInput{RemainingUSD: "640.25", At: "2026-12-17T15:20:00Z"}
	item := APICreditItem{ID: googleAccount, MonthlyUSD: ptr("100"), Renews: ptr("2026-11-15"), Reading: reading, OrganizationID: billingMain, Credentials: []string{credOne, credTwo}}
	if _, err := s.Apply(Batch{Kind: KindGoogleCloudCredits, APICredits: []APICreditItem{item}}, meter, now); err != nil {
		t.Fatal(err)
	}
	got := s.Current().APICredits[googleAccount].Reading
	wantUsage := []client.MeterUsage{
		{Model: "gemini-3.6-flash", Requests: 3, Input: 1500, Output: 150},
		{Model: "gemini-4-carbon", Tier: client.MeterTierPriority, Requests: 1, Input: 7},
	}
	if got == nil || got.OrganizationID != billingMain || !reflect.DeepEqual(got.Baseline.Usage, wantUsage) || !got.Baseline.Until.Equal(at(t, "2026-12-17T15:00:00Z")) {
		t.Fatalf("reading %+v", got)
	}
	raw := readFile(t, client.GoogleSettingsPath(snapshot))
	if !bytes.Contains(raw, []byte(`"organizationId": "`+billingMain+`"`)) || exists(FilePath(snapshot)) || exists(client.OpenAISettingsPath(snapshot)) {
		t.Fatalf("wrote %s", raw)
	}
	if again := OpenFor(Google, snapshot).Current(); !reflect.DeepEqual(again, s.Current()) {
		t.Fatalf("reopened %+v", again)
	}

	// No credential in the meter, or none listed: an empty baseline.
	for name, credentials := range map[string][]string{"none in the meter": {"0000000000000000"}, "none listed": nil} {
		s := OpenFor(Google, snapshotIn(t.TempDir()))
		item := item
		item.Credentials = credentials
		if _, err := s.Apply(Batch{Kind: KindGoogleCloudCredits, APICredits: []APICreditItem{item}}, meter, now); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if b := s.Current().APICredits[googleAccount].Reading.Baseline; b.Usage == nil || len(b.Usage) != 0 {
			t.Fatalf("%s: %+v", name, b)
		}
	}
	// A meter that no longer keeps the hours refuses it, as for the others.
	ahead := &client.APIMeter{Schema: 1, FlushedAt: at(t, "2026-12-20T16:00:00Z"), Organizations: meter.Organizations}
	var field *FieldError
	if _, err := OpenFor(Google, snapshotIn(t.TempDir())).Apply(Batch{Kind: KindGoogleCloudCredits, APICredits: []APICreditItem{item}}, ahead, now); !errors.As(err, &field) || field.Code != CodeReadingTime {
		t.Fatalf("an uncovered baseline: %v", err)
	}
	// The reading's organization must be a billing account ID in its form.
	for _, organization := range []string{"", strings.ToLower(billingMain), openAIPro} {
		bad := item
		bad.OrganizationID = organization
		var refused *NotEditableError
		if _, err := OpenFor(Google, snapshotIn(t.TempDir())).Apply(Batch{Kind: KindGoogleCloudCredits, APICredits: []APICreditItem{bad}}, meter, now); !errors.As(err, &refused) {
			t.Errorf("organization %q: %v", organization, err)
		}
	}
}

func TestGoogleAddWithUnreadableRetainedSettings(t *testing.T) {
	snapshot := snapshotIn(t.TempDir())
	place(t, client.GoogleSettingsPath(snapshot), []byte("unreadable"))
	s := OpenOrganizationsFor(Google, snapshot)
	if _, err := s.Apply(OrganizationsBatch{Ops: []OrganizationOp{googleAdd("Ultra", billingMain, credOne)}}, orgNow); !errors.Is(err, ErrUnavailable) || exists(s.Path()) {
		t.Fatalf("cannot safely order a retained reading: %v", err)
	}
}

func TestOrganizationBatchesIsolateCredentialLists(t *testing.T) {
	s := OpenOrganizationsFor(Google, snapshotIn(t.TempDir()))
	keys := []string{credTwo, credOne}
	added, err := s.Apply(OrganizationsBatch{Ops: []OrganizationOp{
		googleAdd("main", billingMain, keys...), googleAdd("side", billingSide),
	}}, orgNow)
	if err != nil || !slices.Equal(keys, []string{credTwo, credOne}) {
		t.Fatalf("add changed its input: %v, %v", keys, err)
	}
	base := RevisionText(added.Revision)
	keys[0], added.Items[0].Credentials[0] = credThree, credThree
	old := s.Current()
	if !slices.Equal(old.Items[0].Credentials, []string{credOne, credTwo}) {
		t.Fatalf("add shared credentials with caller: %+v", old)
	}

	// Release a key, then fail on the second operation. The old file and
	// published list must still assign both keys to the first account.
	before := readFile(t, s.Path())
	_, err = s.Apply(OrganizationsBatch{BaseRevision: base, Ops: []OrganizationOp{
		googleCredentials(billingMain, credOne), googleCredentials(billingSide, credOne),
	}}, orgNow)
	var refused *OpError
	if !errors.As(err, &refused) || refused.Op != 1 || refused.Code != CodeDuplicateCredential ||
		!reflect.DeepEqual(s.Current(), old) || !bytes.Equal(readFile(t, s.Path()), before) {
		t.Fatalf("failed operation changed the store: %v", err)
	}

	renamed, err := s.Apply(OrganizationsBatch{BaseRevision: base, Ops: []OrganizationOp{
		{Op: OpRename, ID: googleAccount, Label: "new"},
	}}, orgNow)
	if err != nil {
		t.Fatal(err)
	}
	renamed.Items[0].Credentials[0] = credThree
	_, err = s.Apply(OrganizationsBatch{BaseRevision: base}, orgNow)
	var conflict *OrganizationsConflictError
	if !errors.As(err, &conflict) {
		t.Fatalf("stale revision: %v", err)
	}
	conflict.Organizations.Items[0].Credentials[1] = credThree
	if !slices.Equal(s.Current().Items[0].Credentials, []string{credOne, credTwo}) {
		t.Fatal("a rename or conflict exposed the stored credential slice")
	}
}

func TestUnreadableSettingsPreserveExistingGoogleAssignment(t *testing.T) {
	snapshot := snapshotIn(t.TempDir())
	s := OpenOrganizationsFor(Google, snapshot)
	added, err := s.Apply(OrganizationsBatch{Ops: []OrganizationOp{googleAdd("main", billingMain, credOne)}}, orgNow)
	if err != nil {
		t.Fatal(err)
	}
	place(t, client.GoogleSettingsPath(snapshot), []byte("unreadable"))
	apply := func(op OrganizationOp) error {
		_, err := s.Apply(OrganizationsBatch{BaseRevision: RevisionText(added.Revision), Ops: []OrganizationOp{op}}, orgNow)
		return err
	}
	before := readFile(t, s.Path())
	if err := apply(googleCredentials(billingMain, credTwo)); !errors.Is(err, ErrUnavailable) || !bytes.Equal(before, readFile(t, s.Path())) {
		t.Fatalf("key change with unreadable settings: %v", err)
	}
	if err := apply(OrganizationOp{Op: OpRename, ID: googleAccount, Label: "new"}); err != nil {
		t.Fatal("a rename does not change the reading's baseline", err)
	}
}
