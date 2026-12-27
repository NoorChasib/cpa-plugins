package credits

import (
	"math/big"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/client"
	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/internal/settings"
)

// The Google Cloud credit's grant model, client.CreditGrantModelStacking.
//
// Google grants the credit, G a month, on the monthly anniversary of the
// first claim; each grant is valid for 12 months, grants stack, and the
// earliest to expire is spent first. Google publishes no balance quota-cache
// can read, and what is unspent carries over, so G alone says nothing about
// what is left: an AI Studio reading is required, and the credit is rolled
// forward from it. With equal grants spent oldest first, a grant expires
// unspent only when more than 11 G is left at the next grant, as the grant
// from 12 months before expires, and then exactly the part above 11 G
// expires. Capping the balance after the grant at 12 G takes off exactly that
// part, so while every grant held is G the roll forward is exact:
//
//	for each grant instant g, 00:00 UTC on the grant day, after the reading:
//	    balance = max(0, balance - spend since the last instant)
//	    balance = min(balance + G, 12 G)
//	left = max(0, balance - spend since the last instant)
//
// Spend past the balance is overage, which Google bills to the billing
// account's Prepay balance. For up to 12 months after a plan change the
// balance holds grants of the old amount and it is not: the cap cuts a
// balance a downgrade left above 12 G, and an older, smaller grant that
// expires after an upgrade is not taken off. docs/google-credits.md asks for
// a reading after each grant then.

// stackingGrants is how many grants a stacking credit holds at most: each is
// valid for 12 months.
const stackingGrants = 12

// stackingReadingMaxAge is how old a reading may be: the meter must still
// hold its day, so the spend since it can be counted.
const stackingReadingMaxAge = client.MeterDays * 24 * time.Hour

// stacking reports whether the account's credit stacks, as Google's does.
func (a *creditAccount) stacking() bool {
	return a.provider.grantModel == client.CreditGrantModelStacking
}

// mergedOrganization is the meter's count for the credentials a billing
// account lists, as one organization: every linked credential's day buckets
// summed, Since the latest of theirs, since counting is complete only from
// then, and each latest instant the latest of theirs, with the refusals
// summed. found is false when no credential is linked in the meter.
func mergedOrganization(m *client.APIMeter, credentials []string) (merged client.MeterOrganization, found bool) {
	merged.Days = []client.MeterBucket{}
	if m == nil {
		return merged, false
	}
	for _, credential := range credentials {
		o, ok := m.Organizations[credential]
		if !ok || o.UnlinkedAt != nil {
			continue
		}
		if !found || o.Since.After(merged.Since) {
			merged.Since = o.Since
		}
		found = true
		merged.LastSeenAt = laterOf(merged.LastSeenAt, o.LastSeenAt)
		merged.LastSuccessAt = laterOf(merged.LastSuccessAt, o.LastSuccessAt)
		merged.LastRefusalAt = laterOf(merged.LastRefusalAt, o.LastRefusalAt)
		merged.LastClaudeCodeRefusalAt = laterOf(merged.LastClaudeCodeRefusalAt, o.LastClaudeCodeRefusalAt)
		merged.LastOverflowAt = laterOf(merged.LastOverflowAt, o.LastOverflowAt)
		merged.Refusals = addTokens(merged.Refusals, o.Refusals)
		merged.ClaudeCodeRefusals = addTokens(merged.ClaudeCodeRefusals, o.ClaudeCodeRefusals)
		merged.Days = mergeBuckets(merged.Days, o.Days)
	}
	return merged, found
}

// laterOf is the later of two optional instants.
func laterOf(a, b *time.Time) *time.Time {
	if a == nil || (b != nil && b.After(*a)) {
		return b
	}
	return a
}

// mergeBuckets adds from's buckets into into's, bucket by start, keeping both
// in start order. Neither is changed.
func mergeBuckets(into, from []client.MeterBucket) []client.MeterBucket {
	out := make([]client.MeterBucket, 0, len(into)+len(from))
	i, j := 0, 0
	for i < len(into) || j < len(from) {
		switch {
		case j == len(from) || (i < len(into) && into[i].Start.Before(from[j].Start)):
			out = append(out, into[i])
			i++
		case i == len(into) || from[j].Start.Before(into[i].Start):
			out = append(out, client.MeterBucket{Start: from[j].Start, Usage: append([]client.MeterUsage{}, from[j].Usage...)})
			j++
		default:
			usage := append([]client.MeterUsage{}, into[i].Usage...)
			for _, u := range from[j].Usage {
				usage = client.MergeMeterUsage(usage, u)
			}
			out = append(out, client.MeterBucket{Start: into[i].Start, Usage: usage})
			i, j = i+1, j+1
		}
	}
	return out
}

// stackingReadingUnusedReason is why a stored AI Studio reading cannot be
// rolled forward, or "" when it can: it is for another billing account, the
// account's credentials changed after it was entered, so its baseline is not
// their spend, it is dated ahead, or it is older than the meter keeps. A
// stacking credit has no refill that would make it stale.
func (a *creditAccount) stackingReadingUnusedReason(r *settings.Reading, now time.Time) string {
	switch {
	case r.OrganizationID != a.out.OrganizationID:
		return client.CreditReadingOtherOrganization
	case !a.credentialsChangedAt.IsZero() && !a.credentialsChangedAt.Before(r.EnteredAt):
		// Both are kept to the second, so a change in the same one counts as
		// after the reading.
		return client.CreditReadingCredentialsChanged
	case r.At.After(now):
		return client.CreditReadingFuture
	case r.At.Before(now.Add(-stackingReadingMaxAge)):
		return client.CreditReadingTooOld
	}
	// capBaseline merges excess keys into (other), which may already be
	// one of the retained entries. Schema 1 has no separate truncation bit.
	// In either possible shape, pricing the merged baseline could count
	// pre-reading spend twice. Keep the reading but withhold the estimate.
	if len(r.Baseline.Usage) >= settings.MaxBaseline-1 {
		for _, u := range r.Baseline.Usage {
			if u.Model == client.MeterOtherModel && u.Tier == "" && u.Prompt == "" && tokensOf(u) > 0 {
				return client.CreditReadingBaselineIncomplete
			}
		}
	}
	return ""
}

// rolled is a stacking credit rolled forward from its reading to now.
type rolled struct {
	// left is the balance now; available the balance right after the latest
	// grant since the reading, or the reading itself without one.
	left, available *big.Rat
	// overage is the spend past the balance, segment by segment.
	overage *big.Rat
	// window is the spend since the reading, with what was left unpriced.
	window costs
}

// rollForward rolls the account's reading forward to now through the grants
// after it: each segment between grant instants is the meter's day buckets in
// it, priced day by day, the reading's own day less its baseline. A grant is
// added only with a monthly credit above zero and a grant date.
func (a *creditAccount) rollForward(org client.MeterOrganization, now time.Time) rolled {
	r := a.reading
	out := rolled{left: exactDollars(r.RemainingUSD), overage: new(big.Rat), window: noCosts()}
	out.available = new(big.Rat).Set(out.left)
	from, baseline := r.Baseline.DayStart, r.Baseline.Usage
	spend := func(to time.Time) {
		c := a.provider.priceWindow(org, from, to, baseline)
		baseline = nil
		out.window.add(c)
		if c.at5m.Cmp(out.left) > 0 {
			out.overage.Add(out.overage, new(big.Rat).Sub(c.at5m, out.left))
			out.left = new(big.Rat)
			return
		}
		out.left = new(big.Rat).Sub(out.left, c.at5m)
	}
	if renews := a.renews; a.cycle.OK && a.grant != nil && a.grant.Sign() > 0 {
		ceiling := new(big.Rat).Mul(a.grant, big.NewRat(stackingGrants, 1))
		for g := nextGrant(renews, r.At); !g.IsZero() && !g.After(now); g = nextGrant(renews, g) {
			spend(g)
			out.left = new(big.Rat).Add(out.left, a.grant)
			if out.left.Cmp(ceiling) > 0 {
				out.left.Set(ceiling)
			}
			out.available = new(big.Rat).Set(out.left)
			from = g
		}
	}
	spend(time.Time{})
	return out
}

// nextGrant is the first grant instant after t, 00:00 UTC on the grant day,
// and the zero time when renews gives none.
func nextGrant(renews string, t time.Time) time.Time {
	cycle, _ := client.CreditCycleAt(renews, t) // the grant date was validated when setting a.cycle
	return cycle.End
}

// judgeStacking is judge for a stacking credit. The rules and their order are
// judge's, but for these:
//
//   - The account's meter organization is the merge of its credentials'
//     (mergedOrganization). With none listed it is pending, needsCredentials.
//   - The reading is required (needsReading, needsSettings without one), it
//     is never before a refill, it may be as old as the meter keeps, and it
//     is unused once the account's credentials change after it was entered.
//   - left is rolled forward from the reading through every grant since
//     (rollForward); available, used and the fraction are taken against the
//     balance after the latest grant.
//   - A 402 after the reading with no success since on any credential is
//     prepayEmpty: the credit is paused, not spent, so left stands and the
//     account is never out.
//   - The grant date is needed whatever the basis (needsRefillDate), and a
//     reading on any grant day is readingOnRefillDay; readingAboveCredit
//     does not apply.
func (a *creditAccount) judgeStacking(in Input, now time.Time) {
	out, c, m := &a.out, a.credit, in.Meter
	org, inMeter := mergedOrganization(m, a.credentials)
	switch {
	case c == nil || c.Problem != "":
		out.State = client.CreditStateMisconfigured
		a.flag(true, client.CreditIssueMisconfigured)
		a.finish(c)
		return
	case c.OrganizationID == "":
		out.State = client.CreditStateCacheTooOld
		a.flag(true, client.CreditIssueCacheTooOld)
		a.finish(c)
		return
	case !inMeter:
		// No credential of the account's is counted yet: none is listed, or
		// the meter has not saved since one was.
		out.State = client.CreditStatePending
		a.flag(len(a.credentials) == 0, client.CreditIssueNeedsCredentials)
		a.flag(len(a.credentials) > 0 && m == nil, client.CreditIssueMeterMissing)
		a.flag(len(a.credentials) > 0 && m != nil, client.CreditIssueOrgNotCounted)
		a.flag(a.grant == nil, client.CreditIssueNeedsCredit)
		a.flag(!a.cycle.OK, client.CreditIssueNeedsRefillDate)
		a.flag(a.reading == nil, client.CreditIssueNeedsReading)
		a.flag(a.unused != "", client.CreditIssueReadingUnused)
		a.finish(c)
		return
	}
	out.MeterSinceEpoch = epochPointerOf(org.Since)
	out.LastSeenEpoch = timePointerEpoch(org.LastSeenAt)
	out.Refusals = client.CreditRefusals{
		Total: org.Refusals, LastAtEpoch: timePointerEpoch(org.LastRefusalAt),
		ClaudeCodeTotal: org.ClaudeCodeRefusals, ClaudeCodeLastAtEpoch: timePointerEpoch(org.LastClaudeCodeRefusalAt),
	}

	// 4 and 5. The reading rolled forward to now.
	var anchor time.Time
	var window costs
	if a.reading != nil {
		anchor = a.reading.At
		roll := a.rollForward(org, now)
		window = roll.window
		remaining := exactDollars(a.reading.RemainingUSD)
		out.Basis = client.CreditBasisReading
		a.left, a.overage, a.available = roll.left, roll.overage, roll.available
		a.setSpent(window.at5m, anchor)
		out.Reading = &client.CreditReading{
			Remaining: floatOf(remaining), RemainingText: moneyOf(remaining),
			AtEpoch: anchor.Unix(), EnteredAtEpoch: a.reading.EnteredAt.Unix(),
			SpentSince: out.Spent, SpentSinceText: out.SpentText,
		}
		if a.cycle.OK {
			day, _ := client.CreditCycleAt(a.renews, anchor)
			a.flag(anchor.Before(day.Start.Add(24*time.Hour)), client.CreditIssueReadingOnRefillDay)
		}
		a.used = nonNegative(new(big.Rat).Sub(a.available, a.left))
		a.flag(a.overage.Sign() > 0, client.CreditIssueOverCredit)

		// 6. A 402 since the reading, with no success since.
		if t := org.LastRefusalAt; t != nil && t.After(anchor) && (org.LastSuccessAt == nil || !org.LastSuccessAt.After(*t)) {
			a.flag(true, client.CreditIssuePrepayEmpty)
		}
	}

	// 9. A meter that has not saved within stale-after has stopped.
	stale := in.StaleAfter > 0 && now.Sub(m.FlushedAt) > in.StaleAfter
	a.flag(stale, client.CreditIssueStale)

	// 7. What could be missing since the reading makes every figure a bound.
	if !anchor.IsZero() {
		a.checkMeterCoverage(m, org, anchor, now, nil, &window)
	}

	// 8. What is not set, and nothing seen at all.
	a.flag(org.LastSeenAt == nil, client.CreditIssueNoTraffic)
	a.flag(a.grant == nil, client.CreditIssueNeedsCredit)
	a.flag(!a.cycle.OK, client.CreditIssueNeedsRefillDate)
	a.flag(a.reading == nil, client.CreditIssueNeedsReading)
	a.flag(a.unused != "", client.CreditIssueReadingUnused)

	// 10. The fraction and level, of what was available after the latest
	// grant. Left is never more than available, so with nothing available
	// nothing is left: critical, as a credit with $0.00 left of it is.
	if a.grant != nil {
		out.MonthlyCredit, out.MonthlyCreditText = floatOf(a.grant), moneyOf(a.grant)
		a.flag(a.grant.Sign() == 0, client.CreditIssueZeroCredit)
	}
	if a.left != nil {
		out.HasEstimate = true
		out.Left, out.LeftText = floatOf(a.left), moneyOf(a.left)
		out.Overage, out.OverageText = floatOf(a.overage), moneyOf(a.overage)
		out.Used, out.UsedText = floatOf(a.used), moneyOf(a.used)
		available := floatOf(a.available)
		out.Available, out.AvailableText = &available, moneyOf(a.available)
		out.RemainingFraction, out.RemainingPercent = shareOf(a.left, a.available)
		out.Level = levelOf(out.RemainingPercent)
	}

	switch {
	case a.grant == nil || out.Basis == "":
		out.State = client.CreditStateNeedsSettings
	case stale:
		out.State = client.CreditStateStale
	default:
		out.State = client.CreditStateOK
	}
	a.counted = out.State == client.CreditStateOK || out.State == client.CreditStateStale
	out.Counted = a.counted
	a.finish(c)
}

// stackingPoolOf measures the counted accounts against the available
// balance. The next refill is the soonest grant that adds anything
// among the counted accounts with a monthly credit and a grant date; each adds
// its monthly credit, or what is left of 12 grants' worth when that is less,
// and its fraction is of what is available, at most the share used, so that
// with the fraction left it never passes the whole bar. There is no full to
// return to, so FullAtEpoch is null.
func stackingPoolOf(pool client.CreditPool, counted []*creditAccount, used, left *big.Rat, now time.Time) client.CreditPool {
	available := new(big.Rat)
	var soonest time.Time
	for _, a := range counted {
		available.Add(available, a.available)
		if a.cycle.OK && a.grantGain().Sign() > 0 && (soonest.IsZero() || a.cycle.End.Before(soonest)) {
			soonest = a.cycle.End
		}
	}
	availableFloat := floatOf(available)
	pool.Available, pool.AvailableText = &availableFloat, moneyOf(available)
	// With nothing available nothing is left, and shareOf gives 0:
	// critical.
	pool.RemainingFraction, pool.RemainingPercent = shareOf(left, available)
	pool.Level = levelOf(pool.RemainingPercent)

	if soonest.IsZero() {
		return pool
	}
	refill := &client.CreditRefill{AccountIDs: []string{}, RefillAtEpoch: soonest.Unix(), RefillInSeconds: soonest.Unix() - now.Unix()}
	gain := new(big.Rat)
	for _, a := range counted {
		if g := a.grantGain(); a.cycle.OK && g.Sign() > 0 && a.cycle.End.Equal(soonest) {
			refill.AccountIDs = append(refill.AccountIDs, a.out.ID)
			gain.Add(gain, g)
		}
	}
	refill.Gain, refill.GainText = floatOf(gain), moneyOf(gain)
	// A bar draws what is left and then what the grant adds, on the scale of
	// what is available. A grant can add more than has been used since the
	// latest grant, say $100 to the $2.00 left of a $5.00 reading, and the
	// bar ends at what is available, so the fraction is of what has been used
	// at most: with what is left it fills the bar and never passes it.
	shown := gain
	if shown.Cmp(used) > 0 {
		shown = used
	}
	refill.GainFraction, refill.GainPercent = shareOf(shown, available)
	pool.NextRefill = refill
	return pool
}

// grantGain is what the account's next grant adds: its monthly credit, or
// what is left of 12 grants' worth, min(G, 12 G - left), never below zero.
// Both callers pass only counted accounts with a grant and an estimate.
func (a *creditAccount) grantGain() *big.Rat {
	room := new(big.Rat).Mul(a.grant, big.NewRat(stackingGrants, 1))
	room.Sub(room, a.left)
	if room.Cmp(a.grant) > 0 {
		room.Set(a.grant)
	}
	return nonNegative(room)
}
