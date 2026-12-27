// Package credits works out the monthly Claude API credit of every Console
// organization quota-cache lists: the amounts, the cycle and the refill, the
// out and stale states, and the issues. Compute turns its inputs into the
// credit state quota-cache publishes beside its snapshot (client.CreditState).
// It works out the monthly OpenAI API credit of the OpenAI API organizations
// quota-cache lists the same way, into a credit state of its own
// (Input.Provider OpenAI), and the Google Cloud credit of the Cloud Billing
// accounts it lists, whose grants stack, into a third (Input.Provider Google).
//
// Everything here is pure: Compute takes the current instant as an input and
// nothing in this package calls time.Now(). That is what makes the golden
// states meaningful, and it is enforced by a test.
//
// The logic and the Claude price table came from Quota Glance's aggregate
// package unchanged, so the published figures are the ones Quota Glance
// showed.
package credits

import (
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/client"
	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/internal/settings"
)

// Item is one Claude Console organization quota-cache lists: its account id
// and the organization, as the anthropic-api snapshot entry for it carries
// them. Its credit and refill date are the settings file's, never the item's.
// An OpenAI API organization or a Google Cloud Billing account is an item the
// same way, though no snapshot entry carries it.
type Item struct {
	// ID is client.APICreditOrgAccount of the organization, for an OpenAI
	// organization client.OpenAICreditOrgAccount of its slug, and for a
	// billing account client.GoogleCreditAccount of its ID.
	ID string
	// Credit is the organization's label, position and Organization ID, from
	// the page's list, so quota-cache always sets it, with an Organization ID
	// and no Problem. A nil one, or one with a Problem, is misconfigured, and
	// one with no Organization ID is cacheTooOld: the contract's states for
	// what quota-cache 0.1.x listed from its configuration.
	Credit *client.APICredit
	// Credentials are, for a Google billing account, the CPA credentials it
	// lists on the page, whose meter organizations make up its own; nil for
	// every other provider's item.
	Credentials []string
	// CredentialsChangedAt is when Credentials were last set on the page, the
	// add of the billing account included; zero for every other provider's
	// item. A reading entered before it is not used.
	CredentialsChangedAt time.Time
}

// Input is everything Compute needs. It holds no clock and no file handle: the
// caller reads the files and passes them in.
type Input struct {
	// Provider is which credit the state is for, nil for Claude. Every other
	// field is that provider's: its items, its meter, its settings and its
	// organizations file.
	Provider *Provider
	// Now is the instant to compute at, truncated to the second by Compute.
	Now time.Time
	// Snapshot is the snapshot the state is published beside. Only its
	// written_at is read.
	Snapshot client.Snapshot
	// Items is every organization quota-cache lists, in any order. The
	// accounts come from here, not from the snapshot's entries, so a change on
	// the page is published before the next scan. No item, no api_credits.
	Items []Item
	// Meter is quota-cache's API meter, nil when its file is missing or
	// unreadable; MeterError then says which (client.CreditMeterError*).
	Meter      *client.APIMeter
	MeterError string
	// Settings is what the operator saved on the page. It applies only while
	// SettingsState is client.CreditSettingsOK.
	Settings settings.Values
	// SettingsState is a client.CreditSettings value, "" for
	// client.CreditSettingsOK. Either is client.CreditSettingsUnreadable
	// when Settings.Unreadable is set.
	SettingsState string
	// Organizations is the state of the organizations file Items come from,
	// published as organizations.
	Organizations client.CreditOrganizations
	// Version is quota-cache's version, published.
	Version string
	// StaleAfter is always 0 when quota-cache publishes: stale is each
	// reader's judgement, with client.CreditsAt. A test sets it to compare a
	// published state judged later with one computed then.
	StaleAfter time.Duration
	// OpenAICosts is OpenAI's cost report, from the snapshot's openai-costs
	// entry, and nil when there is none: no openai-admin-key is configured.
	// Only the OpenAI provider reads it.
	OpenAICosts *OpenAICosts
}

// Compute works out the credit state at in.Now. It is pure and deterministic:
// the same input gives the same state, byte for byte once encoded.
func Compute(in Input) *client.CreditState {
	now := in.Now.UTC().Truncate(time.Second)
	state := settingsStateOf(in)
	in.SettingsState = state
	if state != client.CreditSettingsOK {
		// Nothing stored applies.
		in.Settings = settings.Values{APICredits: map[string]settings.APICredit{}, Renewals: map[string]settings.Renewal{}}
	}
	revision := settings.RevisionText(in.Settings.Revision)
	out := &client.CreditState{
		Schema:            client.CreditsSchema,
		QuotaCacheVersion: in.Version,
		ComputedAt:        now,
		Inputs: client.CreditInputs{
			SnapshotWrittenAt: timePointerOf(in.Snapshot.WrittenAt),
			MeterError:        in.MeterError,
			SettingsRevision:  revision,
		},
		Settings: client.CreditSettingsState{
			State:    state,
			Editable: state == client.CreditSettingsOK,
			Revision: revision,
		},
		APICredits:    apiCreditsOf(in, now),
		Renewals:      renewalsOf(in.Settings),
		Organizations: in.Organizations,
	}
	if in.Meter != nil {
		out.Inputs.MeterFlushedAt = timePointerOf(in.Meter.FlushedAt)
	}
	out.ValidUntil = validUntilOf(out.APICredits, now)
	return out
}

// settingsStateOf is the state of the saved values Compute publishes: values
// the store could not read are unreadable.
func settingsStateOf(in Input) string {
	if in.Settings.Unreadable || in.SettingsState == client.CreditSettingsUnreadable {
		return client.CreditSettingsUnreadable
	}
	return client.CreditSettingsOK
}

// renewalsOf is every stored renewal date, keyed by auth index.
func renewalsOf(v settings.Values) map[string]client.RenewalSetting {
	out := make(map[string]client.RenewalSetting, len(v.Renewals))
	for id, renewal := range v.Renewals {
		out[id] = client.RenewalSetting{Date: renewal.Date, Revision: settings.RevisionText(renewal.Rev), UpdatedAtEpoch: renewal.UpdatedAt.Unix()}
	}
	return out
}

// validUntilOf is the soonest instant at which a figure of d would change
// with nothing else changing, or nil when there is none:
//
//   - the end of an account's cycle, when the next one begins;
//   - the first whole second after the inclusive reading age limit of
//     31 days without a cycle or client.MeterDays days for stacking credits;
//   - a stored reading's time, while it is unused because it is dated ahead;
//   - the next UTC day while a future report is capped by today's settlement.
//
// Every other rule that reads the clock is one client.CreditsAt re-applies.
func validUntilOf(d *client.CreditDocument, now time.Time) *time.Time {
	if d == nil {
		return nil
	}
	var soonest *time.Time
	consider := func(t time.Time) {
		if soonest == nil || t.Before(*soonest) {
			soonest = &t
		}
	}
	if report := d.CostReport; report != nil && report.FetchedAtEpoch != nil {
		midnight := client.MeterDayStart(now).Add(24 * time.Hour)
		if *report.FetchedAtEpoch >= midnight.Unix() {
			consider(midnight)
		}
	}
	for _, a := range d.Accounts {
		if a.RenewsAtEpoch != nil {
			consider(time.Unix(*a.RenewsAtEpoch, 0).UTC())
		}
		stored := a.Settings.Reading
		if stored == nil {
			continue
		}
		switch a.Settings.ReadingUnusedReason {
		case "":
			switch {
			case d.GrantModel == client.CreditGrantModelStacking:
				consider(time.Unix(stored.AtEpoch, 0).UTC().Add(stackingReadingMaxAge + time.Second))
			case a.RenewsAtEpoch == nil:
				consider(time.Unix(stored.AtEpoch, 0).UTC().Add(readingWithoutCycle + time.Second))
			}
		case client.CreditReadingFuture:
			consider(time.Unix(stored.AtEpoch, 0).UTC())
		}
	}
	return soonest
}

// timePointerOf is the nullable form of an instant, nil for the zero time.
func timePointerOf(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	t = t.UTC()
	return &t
}
