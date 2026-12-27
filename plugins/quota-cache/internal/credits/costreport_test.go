package credits

import (
	"bytes"
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/client"
	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/internal/settings"
)

// The cost report cases run at workedNow, Oct 9 12:00 UTC, on a report read
// at 06:00 that day: its days from Aug 30, forty days before, are settled
// through Oct 7, so it covers [Aug 30, Oct 8). It also returns Oct 8 and the
// day in progress, which are not settled and must never count.
//
//	report:  Aug 30 to Oct 2 $10.00 a day, Oct 3 $4.10, Oct 4 $0, Oct 5 $2.25,
//	         Oct 6 -$0.505 (an adjustment), Oct 7 $1.005, Oct 8 $50, Oct 9 $70
//	meter:   gpt-6-sol input at $2.00 per million: Oct 2 $2.00, Oct 3 $2.00,
//	         Oct 5 $1.00 ($0.40 of it before 15:00), Oct 7 $1.00,
//	         Oct 8 $4.00, Oct 9 $2.00
//
// Oct 6 and Oct 7 come to exactly $0.50, which float64 sums to
// 0.4999999999999999.
const costsFetchedAt = "2026-10-09T06:00:00Z"

func costsReport(t *testing.T) *client.OpenAICostReport {
	t.Helper()
	start := instant(t, "2026-08-30T00:00:00Z")
	r := &client.OpenAICostReport{Organization: openAISlug, Projects: []string{}, StartingAt: start, FetchedAt: instant(t, costsFetchedAt)}
	amounts := map[string]string{"2026-10-03": "4.10", "2026-10-04": "0", "2026-10-05": "2.25", "2026-10-06": "-0.505", "2026-10-07": "1.005",
		"2026-10-08": "50", "2026-10-09": "70"}
	for day := start; !day.After(instant(t, "2026-10-09T00:00:00Z")); day = day.Add(24 * time.Hour) {
		usd, ok := amounts[day.Format(time.DateOnly)]
		if !ok {
			usd = "10.00"
		}
		r.Days = append(r.Days, client.OpenAICostDay{StartingAt: day, USD: usd})
	}
	return r
}

func gptSol(tokens uint64) client.MeterUsage {
	return client.MeterUsage{Model: "gpt-6-sol", Requests: 1, Input: tokens}
}

// costsOrg is the meter's count of openAISlug above, last seen today.
func costsOrg(t *testing.T) client.MeterOrganization {
	return client.MeterOrganization{
		Since:      instant(t, "2026-09-01T00:00:00Z"),
		LastSeenAt: ptrAt(t, "2026-10-09T11:00:00Z"), LastSuccessAt: ptrAt(t, "2026-10-09T11:00:00Z"),
		Days: []client.MeterBucket{
			bucket(t, "2026-10-02T00:00:00Z", gptSol(1_000_000)),
			bucket(t, "2026-10-03T00:00:00Z", gptSol(1_000_000)),
			bucket(t, "2026-10-05T00:00:00Z", gptSol(500_000)),
			bucket(t, "2026-10-07T00:00:00Z", gptSol(500_000)),
			bucket(t, "2026-10-08T00:00:00Z", gptSol(2_000_000)),
			bucket(t, "2026-10-09T00:00:00Z", gptSol(1_000_000)),
		},
	}
}

// costCase is one or more OpenAI organizations, the first openAISlug metered
// as org and the others as costsOrg, each with stored, but for a reading,
// which is openAISlug's alone, and a cost report as costs gives it.
type costCase struct {
	org    client.MeterOrganization
	meter  func(*client.APIMeter)
	stored *settings.APICredit
	costs  *OpenAICosts
	// others are more organizations listed after openAISlug.
	others []string
}

func (c costCase) document(t *testing.T) *client.CreditDocument {
	t.Helper()
	now := instant(t, workedNow)
	id := client.OpenAICreditOrgAccount(openAISlug)
	in := Input{Provider: OpenAI, Now: now, SettingsState: client.CreditSettingsOK, OpenAICosts: c.costs,
		Items:    []Item{{ID: id, Credit: &client.APICredit{Label: "Pro", OrganizationID: openAISlug}}},
		Settings: settings.Values{APICredits: map[string]settings.APICredit{}, Renewals: map[string]settings.Renewal{}}}
	orgs := map[string]client.MeterOrganization{openAISlug: c.org}
	if c.stored != nil {
		in.Settings.APICredits[id] = *c.stored
	}
	for i, slug := range c.others {
		in.Items = append(in.Items, Item{ID: client.OpenAICreditOrgAccount(slug), Credit: &client.APICredit{Label: slug, Position: i + 1, OrganizationID: slug}})
		orgs[slug] = costsOrg(t)
		if c.stored != nil && c.stored.Reading == nil {
			in.Settings.APICredits[client.OpenAICreditOrgAccount(slug)] = *c.stored
		}
	}
	in.Meter = meterOf(now.Add(-time.Minute), orgs)
	if c.meter != nil {
		c.meter(in.Meter)
	}
	d := Compute(in).APICredits
	checkCreditPoolAddsUp(t, d)
	return d
}

func (c costCase) build(t *testing.T) client.CreditAccount {
	t.Helper()
	return c.document(t).Accounts[0]
}

// readingAt is an API Platform reading of $480.00 at 15:00 on Oct 5, when
// 0.2M of the day's gpt-6-sol tokens were already counted, with the credit
// and refill date.
func readingAt(t *testing.T) *settings.APICredit {
	stored := storedReading(t, openAISlug, "480.00", "2026-10-05T15:00:00Z", gptSol(200_000))
	stored.MonthlyUSD, stored.Renews = "500", "2026-10-03"
	return stored
}

func dayEpoch(t *testing.T, day string) int64 { return instant(t, day+"T00:00:00Z").Unix() }

// Spend over a window is the meter before the first 00:00 UTC in it, OpenAI's
// figure for the settled days after, and the meter again from the first day
// not settled. On the credit's cycle from Oct 3 that is $6.85 from the report,
// where the meter has $4.00, and $6.00 metered since Oct 8; from a reading at
// 15:00 on Oct 5 it is the rest of that day, $1.00 less the $0.40 before the
// reading, then Oct 6 and 7 from the report, $0.50 where the meter has $1.00,
// then $6.00. Without a report, or with one for another organization, every
// day is metered, as before: $10.00 on the cycle, $7.60 since the reading.
func TestCostReportReplacesSettledDays(t *testing.T) {
	report := &OpenAICosts{Report: costsReport(t), LastAttempt: instant(t, costsFetchedAt)}
	for _, tc := range []struct {
		name                     string
		c                        costCase
		basis, spent, left, used string
		readingSince             string
		part                     *client.CreditAccountCostReport
		issues                   []string
	}{
		{"credit basis", costCase{org: costsOrg(t), stored: openAIStored(t, "500", "2026-10-03"), costs: report},
			client.CreditBasisCredit, "$12.85", "$487.15", "$12.85", "",
			&client.CreditAccountCostReport{FromEpoch: dayEpoch(t, "2026-10-03"), ThroughEpoch: dayEpoch(t, "2026-10-08"),
				Spent: 6.85, SpentText: "$6.85", Metered: 4, MeteredText: "$4.00", MatchedBy: client.CreditCostReportMatchedHeader}, nil},
		{"mid-day reading basis", costCase{org: costsOrg(t), stored: readingAt(t), costs: report},
			client.CreditBasisReading, "$12.85", "$472.90", "$27.10", "$7.10",
			&client.CreditAccountCostReport{FromEpoch: dayEpoch(t, "2026-10-06"), ThroughEpoch: dayEpoch(t, "2026-10-08"),
				Spent: 0.5, SpentText: "$0.50", Metered: 1, MeteredText: "$1.00", MatchedBy: client.CreditCostReportMatchedHeader}, nil},
		{"credit basis without a report", costCase{org: costsOrg(t), stored: openAIStored(t, "500", "2026-10-03")},
			client.CreditBasisCredit, "$10.00", "$490.00", "$10.00", "", nil, nil},
		{"reading basis without a report", costCase{org: costsOrg(t), stored: readingAt(t)},
			client.CreditBasisReading, "$10.00", "$472.40", "$27.60", "$7.60", nil, nil},
		{"a report for another organization", costCase{org: costsOrg(t), stored: openAIStored(t, "500", "2026-10-03"),
			costs: &OpenAICosts{Report: func() *client.OpenAICostReport { r := costsReport(t); r.Organization = "acme-x1wegt"; return r }()}},
			client.CreditBasisCredit, "$10.00", "$490.00", "$10.00", "", nil, []string{client.CreditIssueCostsOtherOrganization}},
		// A report read with no openai-organization header applies to the
		// only organization listed.
		{"a report naming no organization", costCase{org: costsOrg(t), stored: openAIStored(t, "500", "2026-10-03"),
			costs: &OpenAICosts{Report: func() *client.OpenAICostReport { r := costsReport(t); r.Organization = ""; return r }()}},
			client.CreditBasisCredit, "$12.85", "$487.15", "$12.85", "",
			&client.CreditAccountCostReport{FromEpoch: dayEpoch(t, "2026-10-03"), ThroughEpoch: dayEpoch(t, "2026-10-08"),
				Spent: 6.85, SpentText: "$6.85", Metered: 4, MeteredText: "$4.00", MatchedBy: client.CreditCostReportMatchedOnly}, nil},
	} {
		a := tc.c.build(t)
		if a.Basis != tc.basis || a.SpentText != tc.spent || a.LeftText != tc.left || a.UsedText != tc.used || a.State != client.CreditStateOK || a.LowerBound {
			t.Errorf("%s: %s", tc.name, jsonOf(t, a))
		}
		if (a.Reading != nil) != (tc.readingSince != "") || (a.Reading != nil && a.Reading.SpentSinceText != tc.readingSince) {
			t.Errorf("%s: reading %+v, want spent since %q", tc.name, a.Reading, tc.readingSince)
		}
		if !reflect.DeepEqual(a.CostReport, tc.part) {
			t.Errorf("%s: cost report %s, want %s", tc.name, jsonOf(t, a.CostReport), jsonOf(t, tc.part))
		}
		if want := tc.issues; !slices.Equal(a.DataIssues, append([]string{}, want...)) {
			t.Errorf("%s: issues %v, want %v", tc.name, a.DataIssues, want)
		}
	}
}

// A day counts once it ended a whole day before the UTC day the report was
// read on, and only while every day from it to the last such day is there,
// with an amount that reads. A day missing costs the days before it, which
// are metered, and not those after it; without the last such day itself
// nothing counts. from and through are the days an account whose cycle began
// on Oct 3 takes from the report.
func TestCostReportSettledDays(t *testing.T) {
	edit := func(f func(r *client.OpenAICostReport)) *client.OpenAICostReport {
		r := costsReport(t)
		f(r)
		return r
	}
	drop := func(day string) func(r *client.OpenAICostReport) {
		return func(r *client.OpenAICostReport) {
			r.Days = slices.DeleteFunc(r.Days, func(d client.OpenAICostDay) bool { return d.StartingAt.Format(time.DateOnly) == day })
		}
	}
	set := func(day, usd string) func(r *client.OpenAICostReport) {
		return func(r *client.OpenAICostReport) {
			for i := range r.Days {
				if r.Days[i].StartingAt.Format(time.DateOnly) == day {
					r.Days[i].USD = usd
				}
			}
		}
	}
	for _, tc := range []struct {
		name          string
		report        *client.OpenAICostReport
		from, through string
	}{
		{"read in the morning", costsReport(t), "2026-10-03", "2026-10-08"},
		{"read at midnight", edit(func(r *client.OpenAICostReport) { r.FetchedAt = instant(t, "2026-10-09T00:00:00Z") }), "2026-10-03", "2026-10-08"},
		{"read just before midnight", edit(func(r *client.OpenAICostReport) { r.FetchedAt = instant(t, "2026-10-08T23:59:59Z") }), "2026-10-03", "2026-10-07"},
		{"read days ago", edit(func(r *client.OpenAICostReport) { r.FetchedAt = instant(t, "2026-10-04T12:00:00Z") }), "", "2026-10-03"},
		{"a day missing", edit(drop("2026-10-04")), "2026-10-05", "2026-10-08"},
		{"the first day missing", edit(drop("2026-08-30")), "2026-10-03", "2026-10-08"},
		{"the last settled day missing", edit(drop("2026-10-07")), "", ""},
		{"a day not settled missing", edit(drop("2026-10-08")), "2026-10-03", "2026-10-08"},
		{"no days", edit(func(r *client.OpenAICostReport) { r.Days = nil }), "", ""},
		{"an amount that does not read", edit(set("2026-10-06", "1/2")), "2026-10-07", "2026-10-08"},
		{"an empty amount", edit(set("2026-10-05", "")), "2026-10-06", "2026-10-08"},
		{"a repeated day", edit(func(r *client.OpenAICostReport) {
			r.Days = append(r.Days, client.OpenAICostDay{StartingAt: instant(t, "2026-10-06T00:00:00Z"), USD: "1"})
		}), "2026-10-07", "2026-10-08"},
		{"days out of order", edit(func(r *client.OpenAICostReport) { slices.Reverse(r.Days) }), "2026-10-03", "2026-10-08"},
		{"a start not at midnight", edit(func(r *client.OpenAICostReport) { r.StartingAt = r.StartingAt.Add(time.Hour) }), "", ""},
		// A report read ahead of now, by a clock set back, settles no more
		// than one read now.
		{"read ahead of now", edit(func(r *client.OpenAICostReport) { r.FetchedAt = instant(t, "2026-10-12T06:00:00Z") }), "2026-10-03", "2026-10-08"},
	} {
		d := costCase{org: costsOrg(t), stored: openAIStored(t, "500", "2026-10-03"), costs: &OpenAICosts{Report: tc.report}}.document(t)
		var want *int64
		if tc.through != "" {
			want = epoch(dayEpoch(t, tc.through))
		}
		if d.CostReport == nil || !reflect.DeepEqual(d.CostReport.ThroughEpoch, want) {
			t.Errorf("%s: through %s, want %s", tc.name, jsonOf(t, d.CostReport), tc.through)
		}
		part := d.Accounts[0].CostReport
		if (part == nil) != (tc.from == "") || (part != nil && (part.FromEpoch != dayEpoch(t, tc.from) || part.ThroughEpoch != *want)) {
			t.Errorf("%s: the account's part %s, want from %s", tc.name, jsonOf(t, part), tc.from)
		}
	}
	// Without Oct 4 the cycle is metered on Oct 3 and 4, $2.00, then the
	// report's $2.75 for Oct 5 to 7, then metered since, $6.00.
	hole := costCase{org: costsOrg(t), stored: openAIStored(t, "500", "2026-10-03"), costs: &OpenAICosts{Report: edit(drop("2026-10-04"))}}.build(t)
	if hole.SpentText != "$10.75" || hole.LeftText != "$489.25" {
		t.Errorf("a day missing: spent %s, left %s", hole.SpentText, hole.LeftText)
	}
}

// An adjustment can make a cycle's spend negative. Left is then the whole
// monthly credit, never more than it, and spent says what the report does.
func TestCostReportAdjustmentLeavesNoMoreThanTheCredit(t *testing.T) {
	report := costsReport(t)
	for i := range report.Days {
		report.Days[i].USD = "0"
		if report.Days[i].StartingAt.Equal(instant(t, "2026-10-04T00:00:00Z")) {
			report.Days[i].USD = "-10"
		}
	}
	org := costsOrg(t)
	org.Days = nil
	d := costCase{org: org, stored: openAIStored(t, "500", "2026-10-03"), costs: &OpenAICosts{Report: report}}.document(t)
	if a := d.Accounts[0]; a.SpentText != "-$10.00" || a.Spent != -10 || a.LeftText != "$500.00" || a.UsedText != "$0.00" || a.OverageText != "$0.00" ||
		a.RemainingFraction != 1 || a.CostReport.SpentText != "-$10.00" || d.Pool.LeftText != "$500.00" {
		t.Errorf("a -$10.00 day: %s, pool left %s", jsonOf(t, a), d.Pool.LeftText)
	}
	// Since a reading it stops at the credit too, or at a reading above it.
	for _, tc := range []struct{ remaining, left string }{{"495.00", "$500.00"}, {"480.00", "$490.00"}, {"510.00", "$510.00"}} {
		stored := openAIStored(t, "500", "2026-10-03")
		stored.Reading = &settings.Reading{RemainingUSD: tc.remaining, At: instant(t, "2026-10-03T12:00:00Z"), EnteredAt: instant(t, "2026-10-03T12:00:00Z"),
			OrganizationID: openAISlug, Baseline: settings.Baseline{DayStart: instant(t, "2026-10-03T00:00:00Z"), Until: instant(t, "2026-10-03T12:00:00Z"), Usage: []client.MeterUsage{}}}
		if a := (costCase{org: org, stored: stored, costs: &OpenAICosts{Report: report}}).build(t); a.LeftText != tc.left || a.Reading.SpentSinceText != "-$10.00" {
			t.Errorf("a -$10.00 day after a reading of %s: %s", tc.remaining, jsonOf(t, a))
		}
	}
}

// The report applies to the organization its header names, or with no
// header to the only organization listed. Otherwise it applies to none, and
// every account says so; nothing is a bound for it.
func TestCostReportOrganizationMatching(t *testing.T) {
	named := func(organization string) *OpenAICosts {
		r := costsReport(t)
		r.Organization = organization
		return &OpenAICosts{Report: r}
	}
	for _, tc := range []struct {
		name    string
		costs   *OpenAICosts
		others  []string
		matched []string
		other   bool
		issue   string
	}{
		{"header, one listed", named(openAISlug), nil, []string{client.CreditCostReportMatchedHeader}, false, ""},
		{"header, two listed", named(openAISlug), []string{"acme-x1wegt"}, []string{client.CreditCostReportMatchedHeader, ""}, false, ""},
		{"header names the second", named("acme-x1wegt"), []string{"acme-x1wegt"}, []string{"", client.CreditCostReportMatchedHeader}, false, ""},
		{"header in another case", named("USER-ABCDEFGHIJKLMNOPQRSTUVWX"), nil, []string{""}, true,
			"OpenAI's cost report is for an organization not listed here, so spend is metered."},
		{"header names one not listed", named("side-k2m9qz"), []string{"acme-x1wegt"}, []string{"", ""}, true,
			"OpenAI's cost report is for an organization not listed here, so spend is metered."},
		{"no header, only one listed", named(""), nil, []string{client.CreditCostReportMatchedOnly}, false, ""},
		{"no header, two listed", named(""), []string{"acme-x1wegt"}, []string{"", ""}, true,
			"OpenAI's cost report does not say which organization it is for, and more than one is listed, so spend is metered."},
	} {
		d := costCase{org: costsOrg(t), stored: openAIStored(t, "500", "2026-10-03"), costs: tc.costs, others: tc.others}.document(t)
		for i, a := range d.Accounts {
			matched := ""
			if a.CostReport != nil {
				matched = a.CostReport.MatchedBy
			}
			if matched != tc.matched[i] {
				t.Errorf("%s: %s matched by %q, want %q", tc.name, a.Label, matched, tc.matched[i])
			}
			if slices.Contains(a.DataIssues, client.CreditIssueCostsOtherOrganization) != tc.other {
				t.Errorf("%s: %s issues %v", tc.name, a.Label, a.DataIssues)
			}
		}
		if a := d.Accounts[0]; tc.issue != "" && (a.Issue != tc.issue || a.LowerBound) {
			t.Errorf("%s: %q, lower bound %v; want %q", tc.name, a.Issue, a.LowerBound, tc.issue)
		}
	}
}

// Where the report covers whole days, what the meter missed on them costs
// nothing: a gap, a drop, an overflow, a rejected record, a late start or an
// unpriced model there is no bound. The same after the report's days, or in
// a reading's day before them, still is. The meter keeps only the latest
// drop, overflow and rejection, so with metered time before the report's
// days one inside them may hide an earlier one, and still counts.
func TestCostReportLimitsLowerBoundsToTheMeter(t *testing.T) {
	report := &OpenAICosts{Report: costsReport(t)}
	credit := openAIStored(t, "500", "2026-10-03")
	// A cycle starts at 00:00 UTC to the second: counting that began within its
	// first minute missed the seconds before.
	added := costsOrg(t)
	added.Since = instant(t, "2026-10-03T00:00:55Z")
	if a := (costCase{org: added, stored: credit}).build(t); !a.LowerBound || !slices.Contains(a.DataIssues, client.CreditIssueMeterStartedLate) {
		t.Errorf("counting began 55 seconds into the cycle: %s", jsonOf(t, a))
	}
	gap := func(from, to string) func(*client.APIMeter) {
		return func(m *client.APIMeter) {
			m.Gaps = []client.MeterGap{{From: instant(t, from), To: instant(t, to), Reason: client.MeterStopShutdown}}
		}
	}
	dropped := func(at string) func(*client.APIMeter) {
		return func(m *client.APIMeter) { m.Dropped, m.LastDroppedAt = 1, ptrAt(t, at) }
	}
	rejected := func(at string) func(*client.APIMeter) {
		return func(m *client.APIMeter) { m.Rejected, m.LastRejectedAt = 1, ptrAt(t, at) }
	}
	org := func(f func(*client.MeterOrganization)) client.MeterOrganization {
		o := costsOrg(t)
		f(&o)
		return o
	}
	unpricedOn := func(day string) client.MeterOrganization {
		return org(func(o *client.MeterOrganization) {
			for i := range o.Days {
				if o.Days[i].Start.Format(time.DateOnly) == day {
					o.Days[i].Usage = client.MergeMeterUsage(o.Days[i].Usage, client.MeterUsage{Model: "gpt-image-9", Requests: 1, Input: 1000})
					return
				}
			}
			t.Fatalf("no meter bucket on %s", day)
		})
	}
	settled := unpricedOn("2026-10-05")
	for _, tc := range []struct {
		name  string
		c     costCase
		issue string
		bound bool
	}{
		{"a gap inside the report's days", costCase{org: costsOrg(t), stored: credit, costs: report, meter: gap("2026-10-04T01:00:00Z", "2026-10-04T03:00:00Z")}, client.CreditIssueMeterGap, false},
		{"a gap across the cycle's start", costCase{org: costsOrg(t), stored: credit, costs: report, meter: gap("2026-10-02T22:00:00Z", "2026-10-03T01:00:00Z")}, client.CreditIssueMeterGap, false},
		{"a gap after them", costCase{org: costsOrg(t), stored: credit, costs: report, meter: gap("2026-10-08T01:00:00Z", "2026-10-08T03:00:00Z")}, client.CreditIssueMeterGap, true},
		{"a gap across their end", costCase{org: costsOrg(t), stored: credit, costs: report, meter: gap("2026-10-07T23:00:00Z", "2026-10-08T01:00:00Z")}, client.CreditIssueMeterGap, true},
		{"a gap without a report", costCase{org: costsOrg(t), stored: credit, meter: gap("2026-10-04T01:00:00Z", "2026-10-04T03:00:00Z")}, client.CreditIssueMeterGap, true},
		{"a gap in the reading's day", costCase{org: costsOrg(t), stored: readingAt(t), costs: report, meter: gap("2026-10-05T20:00:00Z", "2026-10-05T21:00:00Z")}, client.CreditIssueMeterGap, true},
		{"a gap after the reading's day", costCase{org: costsOrg(t), stored: readingAt(t), costs: report, meter: gap("2026-10-06T01:00:00Z", "2026-10-06T03:00:00Z")}, client.CreditIssueMeterGap, false},
		{"a drop inside the report's days", costCase{org: costsOrg(t), stored: credit, costs: report, meter: dropped("2026-10-04T12:00:00Z")}, client.CreditIssueMeterDropped, false},
		{"a drop after them", costCase{org: costsOrg(t), stored: credit, costs: report, meter: dropped("2026-10-08T00:00:00Z")}, client.CreditIssueMeterDropped, true},
		{"a drop inside them after a reading", costCase{org: costsOrg(t), stored: readingAt(t), costs: report, meter: dropped("2026-10-06T12:00:00Z")}, client.CreditIssueMeterDropped, true},
		{"a rejection inside them", costCase{org: costsOrg(t), stored: credit, costs: report, meter: rejected("2026-10-07T12:00:00Z")}, client.CreditIssueMeterRejected, false},
		{"an overflow inside them", costCase{org: org(func(o *client.MeterOrganization) { o.LastOverflowAt = ptrAt(t, "2026-10-05T12:00:00Z") }), stored: credit, costs: report}, client.CreditIssueMeterFull, false},
		{"an overflow after them", costCase{org: org(func(o *client.MeterOrganization) { o.LastOverflowAt = ptrAt(t, "2026-10-09T01:00:00Z") }), stored: credit, costs: report}, client.CreditIssueMeterFull, true},
		{"counted from inside them", costCase{org: org(func(o *client.MeterOrganization) { o.Since = instant(t, "2026-10-05T00:00:00Z") }), stored: credit, costs: report}, client.CreditIssueMeterStartedLate, false},
		{"counted from after them", costCase{org: org(func(o *client.MeterOrganization) { o.Since = instant(t, "2026-10-08T06:00:00Z") }), stored: credit, costs: report}, client.CreditIssueMeterStartedLate, true},
		{"counted from after a reading", costCase{org: org(func(o *client.MeterOrganization) { o.Since = instant(t, "2026-10-06T00:00:00Z") }), stored: readingAt(t), costs: report}, client.CreditIssueMeterStartedLate, true},
		{"the same unpriced model without a report", costCase{org: settled, stored: credit}, client.CreditIssueUnpricedModel, true},
		{"an unpriced model inside them", costCase{org: settled, stored: credit, costs: report}, client.CreditIssueUnpricedModel, false},
		{"an unpriced model after them", costCase{org: unpricedOn("2026-10-08"), stored: credit, costs: report}, client.CreditIssueUnpricedModel, true},
	} {
		a := tc.c.build(t)
		if slices.Contains(a.DataIssues, tc.issue) != tc.bound || a.LowerBound != tc.bound || (len(a.Unpriced) > 0) != (tc.bound && tc.issue == client.CreditIssueUnpricedModel) {
			t.Errorf("%s: lower bound %v, issues %v, unpriced %v; want %s %v", tc.name, a.LowerBound, a.DataIssues, a.Unpriced, tc.issue, tc.bound)
		}
	}
}

// A failed poll keeps the last report in use and says how far it reaches;
// with no report yet it says spend is metered. A poll under way is no
// failure, but a retry after one is: the last poll that finished failed,
// though the cache has replaced its last_error. Neither is a bound, and an
// account the report does not apply to is not told its poll failed.
func TestCostReportFailingSentences(t *testing.T) {
	credit := openAIStored(t, "500", "2026-10-03")
	for _, tc := range []struct {
		name   string
		costs  *OpenAICosts
		others []string
		issue  string
		doc    *client.CreditCostReport
	}{
		{"the last poll failed", &OpenAICosts{Report: costsReport(t), LastError: "quota fetch failed", LastAttempt: instant(t, "2026-10-09T11:00:00Z")}, nil,
			"Quota Cache could not read OpenAI's cost report at its last try, so spend after Oct 7 is metered.",
			&client.CreditCostReport{FetchedAtEpoch: epoch(instant(t, costsFetchedAt).Unix()), Organization: openAISlug, Projects: []string{},
				ThroughEpoch: epoch(dayEpoch(t, "2026-10-08")), LastError: "quota fetch failed", LastAttemptEpoch: epoch(instant(t, "2026-10-09T11:00:00Z").Unix())}},
		{"rate limited", &OpenAICosts{Report: costsReport(t), LastError: "provider rate limited"}, nil,
			"Quota Cache could not read OpenAI's cost report at its last try, so spend after Oct 7 is metered.",
			&client.CreditCostReport{FetchedAtEpoch: epoch(instant(t, costsFetchedAt).Unix()), Organization: openAISlug, Projects: []string{},
				ThroughEpoch: epoch(dayEpoch(t, "2026-10-08")), LastError: "provider rate limited"}},
		{"never read", &OpenAICosts{LastError: "quota fetch failed", LastAttempt: instant(t, "2026-10-09T11:00:00Z")}, []string{"acme-x1wegt"},
			"Quota Cache could not read OpenAI's cost report, so spend is metered.",
			&client.CreditCostReport{Projects: []string{}, LastError: "quota fetch failed", LastAttemptEpoch: epoch(instant(t, "2026-10-09T11:00:00Z").Unix())}},
		{"first poll under way", &OpenAICosts{LastError: "refresh pending", LastAttempt: instant(t, "2026-10-09T11:00:00Z")}, nil, "",
			&client.CreditCostReport{Projects: []string{}, LastAttemptEpoch: epoch(instant(t, "2026-10-09T11:00:00Z").Unix())}},
		{"a poll under way", &OpenAICosts{Report: costsReport(t), LastError: "refresh pending"}, nil, "",
			&client.CreditCostReport{FetchedAtEpoch: epoch(instant(t, costsFetchedAt).Unix()), Organization: openAISlug, Projects: []string{},
				ThroughEpoch: epoch(dayEpoch(t, "2026-10-08"))}},
		{"a retry under way", &OpenAICosts{Report: costsReport(t), LastError: "refresh pending", Failures: 2, LastAttempt: instant(t, "2026-10-09T11:00:00Z")}, nil,
			"Quota Cache could not read OpenAI's cost report at its last try, so spend after Oct 7 is metered.",
			&client.CreditCostReport{FetchedAtEpoch: epoch(instant(t, costsFetchedAt).Unix()), Organization: openAISlug, Projects: []string{},
				ThroughEpoch: epoch(dayEpoch(t, "2026-10-08")), LastError: "quota fetch failed", LastAttemptEpoch: epoch(instant(t, "2026-10-09T11:00:00Z").Unix())}},
		{"a retry before any report", &OpenAICosts{LastError: "refresh pending", Failures: 1, LastAttempt: instant(t, "2026-10-09T11:00:00Z")}, []string{"acme-x1wegt"},
			"Quota Cache could not read OpenAI's cost report, so spend is metered.",
			&client.CreditCostReport{Projects: []string{}, LastError: "quota fetch failed", LastAttemptEpoch: epoch(instant(t, "2026-10-09T11:00:00Z").Unix())}},
	} {
		d := costCase{org: costsOrg(t), stored: credit, costs: tc.costs, others: tc.others}.document(t)
		if !reflect.DeepEqual(d.CostReport, tc.doc) {
			t.Errorf("%s: document %s, want %s", tc.name, jsonOf(t, d.CostReport), jsonOf(t, tc.doc))
		}
		for _, a := range d.Accounts {
			if a.LowerBound || a.State != client.CreditStateOK {
				t.Errorf("%s: %s %s", tc.name, a.Label, jsonOf(t, a))
			}
			if failing := slices.Contains(a.DataIssues, client.CreditIssueCostsFailing); failing != (tc.issue != "") {
				t.Errorf("%s: %s issues %v", tc.name, a.Label, a.DataIssues)
			}
		}
		if a := d.Accounts[0]; tc.issue != "" && a.Issue != tc.issue {
			t.Errorf("%s: %q, want %q", tc.name, a.Issue, tc.issue)
		}
	}
	// A failing report for another organization tells no account its poll
	// failed: none uses it.
	other := costsReport(t)
	other.Organization = "acme-x1wegt"
	a := costCase{org: costsOrg(t), stored: credit, costs: &OpenAICosts{Report: other, LastError: "quota fetch failed"}}.build(t)
	if !slices.Equal(a.DataIssues, []string{client.CreditIssueCostsOtherOrganization}) {
		t.Errorf("another organization's failing report: %v", a.DataIssues)
	}
	// Before the meter's first save the account is pending, and still says so.
	d := costCase{org: costsOrg(t), stored: credit, costs: &OpenAICosts{Report: other}, meter: func(m *client.APIMeter) { delete(m.Organizations, openAISlug) }}.document(t)
	if a := d.Accounts[0]; a.State != client.CreditStatePending || !slices.Contains(a.DataIssues, client.CreditIssueCostsOtherOrganization) {
		t.Errorf("another organization's report before the meter counts: %s", jsonOf(t, a))
	}
}

// Only the OpenAI credit reads the report: a Claude state given one is byte
// for byte the state without, and an OpenAI state without one has no
// costReport at all.
func TestCostReportIsOpenAIOnly(t *testing.T) {
	in := inputOf(t, fixtureNamed(t, "api-credits"))
	plain, err := json.Marshal(Compute(in))
	if err != nil {
		t.Fatal(err)
	}
	in.OpenAICosts = &OpenAICosts{Report: costsReport(t), LastError: "quota fetch failed"}
	with, err := json.Marshal(Compute(in))
	if err != nil || !bytes.Equal(with, plain) {
		t.Errorf("a cost report changed Claude's state: %v", err)
	}
	openAI := openAIInputOf(t)
	if d := Compute(openAI).APICredits; d.CostReport != nil {
		t.Errorf("an OpenAI state without a report has one: %s", jsonOf(t, d.CostReport))
	}
}

func TestReadingBaselineCannotCancelLaterMeterDays(t *testing.T) {
	const reading = "2026-10-03T09:00:00Z"
	const later = "2026-10-04T00:00:00Z"
	// A $10 baseline survives the loss of the reading day's meter file.
	// $5 and 17 unpriced tokens on the next day are still known.
	for _, provider := range []string{"claude", "openai", "hole in report"} {
		t.Run(provider, func(t *testing.T) {
			orgID, model := openAISlug, "gpt-6-sol"
			if provider == "claude" {
				orgID, model = fakeOrg("a"), "claude-sonnet-5-5"
			}
			stored := storedReading(t, orgID, "100", reading, client.MeterUsage{Model: model, Input: 5_000_000}, client.MeterUsage{Model: "unknown-model", Input: 100})
			stored.MonthlyUSD = "100"
			org := client.MeterOrganization{Since: instant(t, later), LastSeenAt: ptrAt(t, later), Days: []client.MeterBucket{bucket(t, later, client.MeterUsage{Model: model, Input: 2_500_000}, client.MeterUsage{Model: "unknown-model", Input: 17})}}
			var got client.CreditAccount
			if provider == "claude" {
				got = creditCase{entry: creditEntry("alpha", 0, orgID, "100", ""), org: org, stored: stored}.build(t)
			} else {
				c := costCase{org: org, stored: stored}
				if provider == "hole in report" {
					report := costsReport(t)
					report.Days = slices.DeleteFunc(report.Days, func(d client.OpenAICostDay) bool { return d.StartingAt.Equal(instant(t, "2026-10-05T00:00:00Z")) })
					// Oct 6 and 7 are settled, with a net adjustment of zero here.
					for i := range report.Days {
						report.Days[i].USD = "0"
					}
					c.costs = &OpenAICosts{Report: report}
				}
				got = c.build(t)
				if provider == "hole in report" && (got.CostReport == nil || got.CostReport.FromEpoch != dayEpoch(t, "2026-10-06")) {
					t.Fatal("report hole ignored")
				}
			}
			if got.Reading == nil || got.Reading.SpentSinceText != "$5.00" || got.LeftText != "$95.00" || !got.LowerBound || !slices.Contains(got.DataIssues, client.CreditIssueMeterStartedLate) || !slices.Equal(got.Unpriced, []client.CreditUnpriced{{Model: "unknown-model", Tokens: 17}}) {
				t.Fatalf("spent %s left %s unpriced %+v issues %v", got.SpentText, got.LeftText, got.Unpriced, got.DataIssues)
			}
		})
	}
}

func TestFutureCostReportExpiresAtNextSettlement(t *testing.T) {
	midnight := instant(t, "2026-10-10T00:00:00Z")
	id := client.OpenAICreditOrgAccount(openAISlug)
	report := costsReport(t)
	report.FetchedAt = midnight.Add(time.Minute)
	in := Input{Provider: OpenAI, Now: midnight.Add(-time.Second), OpenAICosts: &OpenAICosts{Report: report},
		Items:    []Item{{ID: id, Credit: &client.APICredit{Label: "Pro", OrganizationID: openAISlug}}},
		Meter:    meterOf(midnight.Add(-time.Minute), map[string]client.MeterOrganization{openAISlug: costsOrg(t)}),
		Settings: settings.Values{APICredits: map[string]settings.APICredit{id: *openAIStored(t, "500", "2026-10-03")}}}
	before := Compute(in)
	in.Now = midnight
	after := Compute(in)
	if before.ValidUntil == nil || !before.ValidUntil.Equal(midnight) || before.Current(midnight, time.Minute) || before.APICredits.Accounts[0].SpentText != "$12.85" || after.APICredits.Accounts[0].SpentText != "$58.85" || after.ValidUntil == nil || !after.ValidUntil.Equal(instant(t, "2026-11-03T00:00:00Z")) {
		t.Fatalf("settlement changed %s to %s, deadlines %v and %v", before.APICredits.Accounts[0].SpentText, after.APICredits.Accounts[0].SpentText, before.ValidUntil, after.ValidUntil)
	}
}
