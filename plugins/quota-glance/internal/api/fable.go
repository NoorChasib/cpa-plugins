package api

import (
	"slices"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/quota-glance/internal/aggregate"
	"github.com/NoorChasib/cpa-plugins/plugins/quota-glance/internal/redeem"
)

type fableReset struct {
	reading   aggregate.FableRecovery
	remaining int
}

// Called once per spend that could have landed, never on a press-ledger
// replay. Another spend before the poll makes a pending comparison ambiguous.
func (a *API) recordFable(c aggregate.Credential, result redeem.Result, stale bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if previous, ok := a.fable[c.ID]; ok && previous.reading.WeeklyAfterPercent == nil {
		delete(a.fable, c.ID)
	}
	if result.FableConfirmedAt.IsZero() || result.Kind != "fable" || result.Outcome != redeem.OutcomeReset {
		return
	}
	delete(a.fable, c.ID)
	rec := aggregate.FableRecovery{ConfirmedAtEpoch: result.FableConfirmedAt.Unix()}
	if before := result.FableBefore; before != nil {
		rec.WeeklyBeforePercent = before.RemainingPercent
		rec.WeeklyResetAtEpoch = before.ResetAt.Unix()
	}
	if !stale && c.ResetCredits != nil {
		for _, kind := range c.ResetCredits.Kinds {
			preview := kind.FablePreview
			if kind.Kind != "fable" || preview == nil {
				continue
			}
			// Some versions of the grant check omit usage. Attribute the
			// baseline to the last poll explicitly in that case.
			if result.FableBefore == nil {
				rec.WeeklyBeforePercent = preview.WeeklyRemainingPercent
				rec.WeeklyResetAtEpoch = preview.WeeklyResetAtEpoch
				rec.CachedBefore = true
			}
			if preview.WeeklyResetAtEpoch == rec.WeeklyResetAtEpoch {
				rec.EstimatedWeeklyGainPoints = new(preview.EstimatedWeeklyGainPoints)
			}
		}
	}
	if rec.WeeklyResetAtEpoch <= rec.ConfirmedAtEpoch {
		return
	}
	if a.fable == nil {
		a.fable = make(map[string]fableReset)
	}
	a.fable[c.ID] = fableReset{reading: rec, remaining: result.RemainingCount}
}

// The dashboard can close before the refresh arrives. Freeze the first clean
// post-claim observation in the plugin, and never compare across a weekly
// rollover. A much later poll could include hours of unrelated traffic.
func (a *API) observeFable(doc *aggregate.Document) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.fable) == 0 {
		return
	}
	for id, reset := range a.fable {
		r := reset.reading
		if doc.GeneratedAtEpoch >= r.WeeklyResetAtEpoch ||
			(r.WeeklyAfterPercent == nil && doc.GeneratedAtEpoch-r.ConfirmedAtEpoch > int64(30*time.Minute/time.Second)) {
			delete(a.fable, id)
		}
	}
	// Builds can share their backing slices with the last good document.
	doc.Credentials = slices.Clone(doc.Credentials)
	for i, c := range doc.Credentials {
		reset, ok := a.fable[c.ID]
		if !ok || c.Provider != "claude" {
			continue
		}
		r := reset.reading
		if r.WeeklyAfterPercent == nil && !doc.Stale && c.LastObservedEpoch >= r.ConfirmedAtEpoch &&
			matchesFableCount(c, reset.remaining) {
			weekly := readingFor(doc, c, "weekly")
			if weekly != nil && weekly.ResetAtEpoch != nil && *weekly.ResetAtEpoch == r.WeeklyResetAtEpoch {
				left := weekly.RemainingFraction * 100
				r.WeeklyAfterPercent, r.ObservedAtEpoch = &left, weekly.ObservedAtEpoch
				if session := readingFor(doc, c, "session"); session != nil {
					sessionLeft := session.RemainingFraction * 100
					r.SessionAfterPercent = &sessionLeft
				}
				reset.reading = r
				a.fable[c.ID] = reset
			}
		}
		doc.Credentials[i].LastFableReset = &r
	}
}

func matchesFableCount(c aggregate.Credential, want int) bool {
	if credits := c.ResetCredits; credits != nil {
		// Older snapshots report only a total. They cannot establish that
		// the last Fable grant is gone while another kind remains.
		if credits.AvailableCount > 0 && len(credits.Kinds) == 0 {
			return false
		}
		for _, k := range credits.Kinds {
			if k.Kind == "fable" {
				return k.AvailableCount == want
			}
		}
	}
	return want == 0
}

func readingFor(doc *aggregate.Document, c aggregate.Credential, key string) *aggregate.RowEntry {
	for _, provider := range doc.Providers {
		if provider.ID != c.Provider {
			continue
		}
		for _, row := range provider.Rows {
			if row.RowID != key {
				continue
			}
			for i, e := range row.Entries {
				if e.CredentialID == c.ID && e.HasReading && e.State == aggregate.StatusOK && len(e.DataIssues) == 0 &&
					e.ObservedAtEpoch == c.LastObservedEpoch && e.RemainingFraction >= 0 && e.RemainingFraction <= 1 {
					return &row.Entries[i]
				}
			}
		}
	}
	return nil
}
