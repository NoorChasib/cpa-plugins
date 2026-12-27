package aggregate

import (
	"fmt"
	"math"
	"time"
)

// sessionValue projects only known resets, with no further consumption. A
// weekly reset unlocks a session; it does not refill that session itself.
// An elapsed known session reset also clears that prerequisite for a future
// weekly unlock, even while its displayed reading awaits the next poll.
func sessionValue(m member, now, through time.Time) (float64, bool) {
	restored := func(reset time.Time) bool { return reset.After(now) && !reset.After(through) }
	if m.heldOut {
		if !restored(m.weekly.reset) {
			return 0, false
		}
		if !m.window.ResetAt.IsZero() && !m.window.ResetAt.After(through) {
			return 1, true
		}
	}
	if restored(m.window.ResetAt) {
		return 1, true
	}
	return m.remaining, true
}

// forecastSession keeps today's mean over weekly-eligible accounts, but
// projects recovery over every reporting account. Rejoining accounts change
// the denominator: a new usable account can add capacity while lowering the
// mean. In that case the UI names the returning account without a false +%.
func forecastSession(row *Row, members []member, now time.Time) {
	agg := &row.Aggregate
	// Pick the first event that actually restores capacity before grouping.
	// Members are in entry order, which breaks ties at the same instant.
	var event time.Time
	var name, verb string
	latest, fullKnown := now, true
	for _, m := range members {
		var needed []time.Time
		if m.remaining < 1 {
			needed = append(needed, m.window.ResetAt)
		}
		if m.heldOut {
			needed = append(needed, m.weekly.reset)
		}
		for _, reset := range needed {
			if reset.IsZero() {
				fullKnown = false
			}
			if reset.After(latest) {
				latest = reset
			}
			if !reset.After(now) || (!event.IsZero() && !reset.Before(event)) {
				continue
			}
			before, _ := sessionValue(m, now, now)
			if after, _ := sessionValue(m, now, reset); after > before {
				event = reset
				name = shortName(emailOf(m.record.identity))
				verb = "resets"
				if m.heldOut {
					verb = "becomes available"
				}
			}
		}
	}
	if fullKnown && latest.After(now) {
		epoch, seconds := latest.Unix(), int64(latest.Sub(now)/time.Second)
		agg.FullAtEpoch, agg.FullInSeconds = &epoch, &seconds
	}
	if event.IsZero() {
		return
	}

	through := event.Add(time.Minute)
	afterSum, totalGain, afterCount := 0.0, 0.0, 0
	gains := make(map[string]float64)
	for _, m := range members {
		before, _ := sessionValue(m, now, now)
		after, eligible := sessionValue(m, now, through)
		if eligible {
			afterCount++
			afterSum += after
		}
		if gain := after - before; gain > 0 {
			gains[m.record.identity.AuthIndex] = gain
			totalGain += gain
		}
	}
	// The exact event had a positive gain. All resets through the end of
	// the grouping minute can only increase that account's usable capacity.
	agg.ProjectedGainFraction = math.Max(0, afterSum/float64(afterCount)-agg.RemainingFraction)
	agg.ProjectedGainPercent = percentOf(agg.ProjectedGainFraction)
	epoch, seconds := event.Unix(), int64(event.Sub(now)/time.Second)
	agg.SoonestResetAtEpoch, agg.SoonestResetInSeconds = &epoch, &seconds
	for i := range row.Entries {
		entry := &row.Entries[i]
		gain := gains[entry.CredentialID]
		if gain <= 0 {
			continue
		}
		entry.ResetsNext, entry.RecoveryKind = true, "session"
		entry.RecoveryShare = agg.ProjectedGainFraction * gain / totalGain
		if entry.HeldOut {
			entry.RecoveryKind = "weekly"
			agg.ReturningAccountCount++
		}
	}
	agg.Subtext = fmt.Sprintf("%s %s in %s", name, verb, humanDuration(event.Sub(now)))
	if agg.ProjectedGainPercent > 0 {
		agg.Subtext = fmt.Sprintf("+%d%% when %s", agg.ProjectedGainPercent, agg.Subtext)
	}
}
