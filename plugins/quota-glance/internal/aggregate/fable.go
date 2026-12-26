package aggregate

import (
	"math"
	"strings"
	"time"

	qc "github.com/NoorChasib/cpa-plugins/plugins/quota-cache/client"
)

// FablePreview describes one reset on one account. Fable usage is a share
// of its own allowance. The gain is in points of the shared weekly limit.
type FablePreview struct {
	UsedPercent               float64  `json:"usedPercent"`
	WeeklyRemainingPercent    float64  `json:"weeklyRemainingPercent"`
	EstimatedWeeklyGainPoints float64  `json:"estimatedWeeklyGainPoints"`
	SessionRemainingPercent   *float64 `json:"sessionRemainingPercent,omitempty"`
	ObservedAtEpoch           int64    `json:"observedAtEpoch"`
	WeeklyResetAtEpoch        int64    `json:"weeklyResetAtEpoch"`
}

// FableRecovery compares the reading just before a confirmed claim with
// the first comparable poll afterward. Later usage must not move the result.
type FableRecovery struct {
	ConfirmedAtEpoch          int64    `json:"confirmedAtEpoch"`
	WeeklyResetAtEpoch        int64    `json:"weeklyResetAtEpoch"`
	WeeklyBeforePercent       float64  `json:"weeklyBeforePercent"`
	EstimatedWeeklyGainPoints *float64 `json:"estimatedWeeklyGainPoints,omitempty"`
	CachedBefore              bool     `json:"cachedBefore,omitempty"`
	WeeklyAfterPercent        *float64 `json:"weeklyAfterPercent,omitempty"`
	SessionAfterPercent       *float64 `json:"sessionAfterPercent,omitempty"`
	ObservedAtEpoch           int64    `json:"observedAtEpoch,omitempty"`
}

// Anthropic caps included Fable usage at half the weekly allowance.
// https://support.claude.com/en/articles/17506494-claude-fable-5-2-launch-offers
// The scale of the provider's percentage is an assumption, so the UI always
// labels the conversion as an estimate, even at zero.
const fableShare = 0.5

func fablePreviewOf(r record, now time.Time) *FablePreview {
	q := r.entry.Quota
	if q == nil || q.Schema != 1 || q.Truncated || q.ObservedAt.IsZero() || !q.ObservedAt.Equal(r.freshest) ||
		q.ObservedAt.Unix() > now.Unix() || r.stale || r.entry.Failures > 0 || r.entry.LastError != "" {
		return nil
	}
	// The historical weekly_fable row also covers Opus. Only a window
	// explicitly scoped to Fable can tell us what this reset might return.
	// Use the two original, uncapped readings from the same provider reply.
	var fable qc.Window
	found := false
	for key, window := range q.Windows {
		scope, ok := strings.CutPrefix(key, "limits/weekly_scoped/")
		if ok && (strings.EqualFold(scope, "Fable") || strings.EqualFold(scope, "Claude Fable")) {
			if found {
				return nil
			}
			fable, found = window, true
		}
	}
	weekly := q.Windows["limits/weekly_all"]
	if !validUsage(fable) || !validUsage(weekly) || weekly.ResetsAt == nil || !weekly.ResetsAt.After(now) ||
		fable.ResetsAt == nil || !fable.ResetsAt.Equal(*weekly.ResetsAt) {
		return nil
	}
	preview := &FablePreview{
		UsedPercent:               *fable.UsedPercent,
		WeeklyRemainingPercent:    100 - *weekly.UsedPercent,
		EstimatedWeeklyGainPoints: math.Min(*weekly.UsedPercent, *fable.UsedPercent*fableShare),
		ObservedAtEpoch:           q.ObservedAt.Unix(),
		WeeklyResetAtEpoch:        weekly.ResetsAt.Unix(),
	}
	if session := q.Windows["limits/session"]; validUsage(session) && (session.ResetsAt == nil || session.ResetsAt.After(now)) {
		left := 100 - *session.UsedPercent
		preview.SessionRemainingPercent = &left
	}
	return preview
}

func validUsage(w qc.Window) bool {
	return w.UsedPercent != nil && *w.UsedPercent >= 0 && *w.UsedPercent <= 100
}
