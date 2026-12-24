package credits

import (
	"math/big"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/client"
)

// OpenAICosts is OpenAI's cost report as the snapshot's openai-costs entry
// holds it: the last good report, and how the entry's last poll went.
type OpenAICosts struct {
	// Report is the entry's openai_costs, nil before its first good poll.
	Report *client.OpenAICostReport
	// LastError and LastAttempt are the entry's last_error and last_attempt.
	LastError   string
	LastAttempt time.Time
	// Failures is the entry's failures: the polls that have failed since
	// the last that succeeded.
	Failures int
}

// costsPending is the last_error of an entry whose poll is under way. That is
// no failure, but a retry is: the last poll that finished failed, and the
// cache replaced its last_error when the retry began, so the retry reads as
// costsFailed, the cache's own word for a failed poll, until it ends.
const (
	costsPending = "refresh pending"
	costsFailed  = "quota fetch failed"
)

// costView is OpenAI's cost report as an OpenAI credit state uses it: the
// settled days it covers, and the organization it applies to.
//
// OpenAI documents no delay before a day's cost is final, and third parties
// report the last one or two days as incomplete. So a day counts only once it
// ended at least a day before the UTC day the report was read on, and only
// while every day from it to the last such day is there: [from, until) is
// the unbroken run of days that ends at the settled limit, which is what the
// report covers, and nothing when until is from. A day missing costs the days
// before it, not the report.
type costView struct {
	report      *client.OpenAICostReport
	from, until time.Time
	// days is each covered day's amount, by its start in Unix seconds.
	days map[int64]*big.Rat
	// lastError is the entry's last_error, "" for a poll under way and
	// costsFailed for a retry under way, and failing is set when there is
	// one.
	lastError   string
	failing     bool
	lastAttempt time.Time
	// matched is how the report applies to each organization it applies
	// to: client.CreditCostReportMatchedHeader or ...MatchedOnly. other is
	// set when a report applies to none.
	matched map[string]string
	other   bool
}

// costViewOf is the provider's view of in.OpenAICosts for the accounts, nil
// when the provider reads none or there is none.
//
// The report applies to the organization its openai-organization header
// names. A report that names none applies to the only organization listed,
// and to none while more than one is.
func costViewOf(in Input, provider *Provider, accounts []*creditAccount, now time.Time) *costView {
	c := in.OpenAICosts
	if !provider.costReports || c == nil {
		return nil
	}
	v := &costView{report: c.Report, days: map[int64]*big.Rat{}, matched: map[string]string{}, lastAttempt: c.LastAttempt}
	switch {
	case c.LastError != costsPending:
		v.lastError = c.LastError
	case c.Failures > 0:
		v.lastError = costsFailed
	}
	v.failing = v.lastError != ""
	r := c.Report
	if r == nil {
		return v
	}
	v.until = client.MeterDayStart(r.FetchedAt).Add(-24 * time.Hour)
	// A report read ahead of now, by a clock set back, settles no more than
	// one read now would.
	if limit := client.MeterDayStart(now).Add(-24 * time.Hour); v.until.After(limit) {
		v.until = limit
	}
	v.from = v.until
	if start := r.StartingAt.UTC(); start.Equal(client.MeterDayStart(start)) {
		amounts, unusable := map[int64]*big.Rat{}, map[int64]bool{}
		for _, day := range r.Days {
			at := day.StartingAt.Unix()
			amount, ok := amountOf(day.USD)
			if _, repeated := amounts[at]; repeated || !ok {
				unusable[at] = true
				continue
			}
			amounts[at] = amount
		}
		for day := v.until.Add(-24 * time.Hour); !day.Before(start); day = day.Add(-24 * time.Hour) {
			at := day.Unix()
			amount, ok := amounts[at]
			if !ok || unusable[at] {
				break
			}
			v.days[at], v.from = amount, day
		}
	}
	listed := map[string]bool{}
	for _, a := range accounts {
		if a.credit != nil && a.credit.OrganizationID != "" {
			listed[a.credit.OrganizationID] = true
		}
	}
	switch {
	case r.Organization != "":
		if listed[r.Organization] {
			v.matched[r.Organization] = client.CreditCostReportMatchedHeader
		}
	case len(listed) == 1:
		for organization := range listed {
			v.matched[organization] = client.CreditCostReportMatchedOnly
		}
	}
	v.other = len(v.matched) == 0
	return v
}

// covers reports whether any day is settled.
func (v *costView) covers() bool { return v.until.After(v.from) }

// sum is the report's amount for its covered days in [from, to).
func (v *costView) sum(from, to time.Time) *big.Rat {
	total := new(big.Rat)
	for at, amount := range v.days {
		if day := time.Unix(at, 0); !day.Before(from) && day.Before(to) {
			total.Add(total, amount)
		}
	}
	return total
}

// document is the report as the credit document carries it.
func (v *costView) document() *client.CreditCostReport {
	out := &client.CreditCostReport{Projects: []string{}, LastError: v.lastError, LastAttemptEpoch: epochPointerOf(v.lastAttempt)}
	if r := v.report; r != nil {
		out.FetchedAtEpoch = epochPointerOf(r.FetchedAt)
		out.Organization = r.Organization
		out.Projects = append(out.Projects, r.Projects...)
		if v.covers() {
			out.ThroughEpoch = epochPointerOf(v.until)
		}
	}
	return out
}

// reportPart is the part of an account's window the cost report covers:
// [from, until), whole UTC days, what OpenAI says was spent on them, and what
// the meter priced them at.
type reportPart struct {
	from, until     time.Time
	amount, metered *big.Rat
}

// spendSince is the spend from anchor on, in a window whose first meter day
// is day, less what baseline, the usage before a reading on that day, comes
// to when there is one. It is the meter's day buckets priced day by day,
// except where OpenAI's cost report applies to the account and covers whole
// days of the window: from the first 00:00 UTC at or after the anchor, or the
// report's first covered day when that is later, to the end of its settled
// days, the window is OpenAI's figure, and the meter prices the rest:
//
//	meter[anchor, from) + report[from, until) + meter[until, now)
//
// The meter's part before from is, for a reading, the reading's day less its
// baseline. Only the meter's parts can be unpriced, or cost more with 1-hour
// cache writes. The part is nil when the report covers none of the window.
func (a *creditAccount) spendSince(org client.MeterOrganization, anchor, day time.Time, baseline *[]client.MeterUsage) (costs, *reportPart) {
	less := func(c costs) costs {
		if baseline == nil {
			return c
		}
		return c.minus(a.provider.priceDay(day, *baseline))
	}
	if v := a.costs; v != nil && a.matchedBy != "" {
		from := day
		if anchor.After(day) {
			from = day.Add(24 * time.Hour)
		}
		if v.from.After(from) {
			from = v.from
		}
		if v.until.After(from) {
			part := &reportPart{from: from, until: v.until, amount: v.sum(from, v.until), metered: a.provider.priceDays(org, from, v.until).at5m}
			total := less(a.provider.priceDays(org, day, from))
			total.add(a.provider.priceDays(org, v.until, time.Time{}))
			total.at5m.Add(total.at5m, part.amount)
			total.at1h.Add(total.at1h, part.amount)
			return total, part
		}
	}
	return less(a.provider.priceDays(org, day, time.Time{})), nil
}

// meteredAt reports whether an event at t, of a kind the meter keeps only the
// latest instant of, may have cost the window spend the meter missed: it is
// outside the report's days, or the meter covers part of the window before
// them, where an earlier one could hide behind it.
func meteredAt(t, anchor time.Time, part *reportPart) bool {
	return part == nil || anchor.Before(part.from) || !t.Before(part.until)
}

// accountCostReport is the part as the account carries it.
func (a *creditAccount) accountCostReport(part *reportPart) *client.CreditAccountCostReport {
	return &client.CreditAccountCostReport{
		FromEpoch: part.from.Unix(), ThroughEpoch: part.until.Unix(),
		Spent: floatOf(part.amount), SpentText: moneyOf(part.amount),
		Metered: floatOf(part.metered), MeteredText: moneyOf(part.metered),
		MatchedBy: a.matchedBy,
	}
}
