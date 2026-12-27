package quota

import (
	"sort"
	"strings"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/client"
)

// Canonical window derivation.
//
// Upstream window identifiers are provider vocabulary: free-form, unvalidated,
// and changeable. Normalizing them once here means no consumer pattern-matches
// a provider string. The verbatim projection stays available under Entry.Quota;
// this layer only adds a canonical view of it.
//
// A window with no canonical meaning is emitted under a raw: prefix rather than
// dropped, so an unrecognized upstream window is visible before it is mapped.

// sessionWindowSeconds is Claude's and Codex's five-hour window. The weekly
// duration is weeklyWindowSeconds, already defined for the primary parser.
const sessionWindowSeconds = 18000

type canonical struct{ key, model, title string }

// order ranks canonical keys so the emitted array is deterministic. The
// snapshot is rewritten on every poll; map iteration order would churn the file
// and make byte-for-byte comparison useless.
func order(key string) int {
	switch key {
	case client.WindowSession:
		return 0
	case client.WindowWeekly:
		return 1
	case client.WindowWeeklyFable:
		return 2
	case client.WindowModelSession:
		return 3
	case client.WindowModelWeekly:
		return 4
	case client.WindowCredits:
		return 5
	case client.WindowMonthly:
		return 6
	}
	return 7 // raw: sorts last
}

func raw(provider, id string) canonical {
	return canonical{key: client.WindowRawPrefix + provider + ":" + id, title: id}
}

// Synthetic ids for entries read out of the structured limits[] array. They are
// namespaced so they can never collide with a flat key Anthropic ships later,
// and the scoped one carries its model rather than being enumerated here.
const (
	limitsSession      = "limits/session"
	limitsWeeklyAll    = "limits/weekly_all"
	limitsWeeklyScoped = "limits/weekly_scoped/"
)

// fableScope reports whether a model-scoped weekly window is the premium
// allowance this document calls Fable. Anthropic has shipped it under more than
// one display name; both land on the same row rather than on two that each show
// half the picture.
func fableScope(model string) bool { return scopeConcept(model) == "fable" }

// scopeConcept normalises a scoped model's display name to the concept the flat
// keys spell out, so the two shapes can be recognised as the same window.
func scopeConcept(model string) string {
	normalized := strings.ToLower(strings.TrimSpace(model))
	normalized = strings.TrimPrefix(normalized, "claude ")
	if normalized == "opus" {
		return "fable"
	}
	return normalized
}

// mapClaude. Claude names its windows after their duration; seven_day is the
// account-wide allowance that Entry.Percent already mirrors. The limits/ ids
// come from the structured array that superseded those flat keys.
func mapClaude(id string) canonical {
	if scope, ok := strings.CutPrefix(id, limitsWeeklyScoped); ok {
		if fableScope(scope) {
			return canonical{key: client.WindowWeeklyFable, title: "Weekly (Fable)"}
		}
		return canonical{key: client.WindowModelWeekly, model: scope, title: "Weekly (" + scope + ")"}
	}
	switch id {
	case limitsSession, "five_hour":
		return canonical{key: client.WindowSession, title: "Session"}
	case limitsWeeklyAll, "seven_day":
		return canonical{key: client.WindowWeekly, title: "Weekly"}
	case "seven_day_opus":
		return canonical{key: client.WindowWeeklyFable, title: "Weekly (Fable)"}
	case "seven_day_sonnet":
		return canonical{key: client.WindowModelWeekly, model: "sonnet", title: "Weekly (sonnet)"}
	}
	return raw("claude", id)
}

// mapCodex. Collected ids are "<group>/<slot>", where slot is the provider's
// primary/secondary naming. The slots are not stable across responses, so the
// window's declared duration decides the canonical key, never the slot name.
// The "regular" group is the account-wide limit; every other group is a
// per-feature or per-model limit and carries its name as Model.
func mapCodex(id string, duration int64) canonical {
	group := id
	if cut := strings.LastIndex(id, "/"); cut > 0 {
		group = id[:cut]
	}
	if group == "regular" {
		switch duration {
		case sessionWindowSeconds:
			return canonical{key: client.WindowSession, title: "Session"}
		case weeklyWindowSeconds:
			return canonical{key: client.WindowWeekly, title: "Weekly"}
		}
		return raw("codex", id)
	}
	model := strings.TrimPrefix(group, "additional/")
	switch duration {
	case sessionWindowSeconds:
		return canonical{key: client.WindowModelSession, model: model, title: "Session (" + model + ")"}
	case weeklyWindowSeconds:
		return canonical{key: client.WindowModelWeekly, model: model, title: "Weekly (" + model + ")"}
	}
	return raw("codex", id)
}

// mapXAI. Grok bills a shared consumable credit pool rather than a rate window,
// which is what the credits key exists to distinguish.
func mapXAI(id string) canonical {
	if id == "shared" {
		return canonical{key: client.WindowCredits, title: "Credits"}
	}
	return raw("xai", id)
}

func mapWindow(provider, id string, w client.Window) canonical {
	switch provider {
	case "claude":
		return mapClaude(id)
	case "codex":
		if w.DurationSeconds == nil {
			return raw(provider, id)
		}
		return mapCodex(id, *w.DurationSeconds)
	case "xai":
		return mapXAI(id)
	}
	return raw(provider, id)
}

// primaryKeyOf reports which canonical window a provider's TOP-LEVEL
// observation corresponds to. Claude and Codex report a weekly allowance there;
// Grok's headline figure is its shared credit pool, which is a consumable
// balance rather than a rate window. Synthesis is keyed off this so a provider
// never gains a window it does not actually have.
func primaryKeyOf(provider string) (key, title string) {
	if provider == "xai" {
		return client.WindowCredits, "Credits"
	}
	return client.WindowWeekly, "Weekly"
}

func identityOf(w client.EntryWindow) string { return w.Key + "\x00" + w.Model }

// canonicalWindows projects the collected per-provider windows into the
// canonical vocabulary.
//
// A window without a usable percentage is skipped: EntryWindow.UsedPercent is
// not a pointer, so emitting one would publish 0% used, which reads as full
// remaining capacity and is a silent lie. Nothing is lost — the verbatim window
// remains under Entry.Quota.
//
// If the provider's primary observation succeeded but produced no canonical
// window of its own key, one is synthesized from the top-level fields. That
// covers both a provider that yields nothing extended and the subtler case
// where the extended parser rejected a percentage the primary parser accepted:
// without it a credential looks fully observed yet silently vanishes from the
// row its top-level figures describe.
func canonicalWindows(provider string, q *client.Quota, primary Observation) []client.EntryWindow {
	// Iterate in sorted id order, not map order: the result must be identical
	// for identical input, or an unchanged poll rewrites the snapshot.
	ids := make([]string, 0, len(q.Windows))
	for id := range q.Windows {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	items := make([]client.EntryWindow, 0, len(ids))
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		w := q.Windows[id]
		if w.UsedPercent == nil {
			continue
		}
		mapped := mapWindow(provider, id, w)
		window := client.EntryWindow{
			Key:   mapped.key,
			Title: mapped.title,
			Model: mapped.model,
			// Clamped to match Entry.Percent's convention. The unclamped value
			// stays available under Entry.Quota for callers that want it.
			UsedPercent: clampPercent(*w.UsedPercent),
			ObservedAt:  q.ObservedAt,
		}
		// Two upstream windows can reduce to one canonical identity — Codex
		// declares the same duration in both slots of a group, for instance.
		// The later one is demoted to raw: rather than emitted twice, because a
		// consumer grouping by key would otherwise count one credential twice
		// and skew the row it belongs to.
		if seen[identityOf(window)] {
			fallback := raw(provider, id)
			window.Key, window.Title, window.Model = fallback.key, fallback.title, fallback.model
		}
		seen[identityOf(window)] = true
		if w.ResetsAt != nil {
			window.ResetAt = *w.ResetsAt
		}
		if provider == "claude" && window.Key == client.WindowWeekly && !primary.ObservedAt.IsZero() {
			// Keep the canonical row in step with parseClaude's flat-first,
			// first-usable precedence when the two shapes disagree.
			window.UsedPercent, window.ResetAt = primary.Percent, primary.ResetAt
		}
		items = append(items, window)
	}

	if key, title := primaryKeyOf(provider); !primary.ObservedAt.IsZero() && !seen[key+"\x00"] {
		items = append(items, client.EntryWindow{
			Key:         key,
			Title:       title,
			UsedPercent: primary.Percent,
			ResetAt:     primary.ResetAt,
			ObservedAt:  primary.ObservedAt,
		})
	}

	sort.Slice(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if ra, rb := order(a.Key), order(b.Key); ra != rb {
			return ra < rb
		}
		if a.Key != b.Key {
			return a.Key < b.Key
		}
		return a.Model < b.Model
	})
	return items
}

// identity reads the subscription fields the dashboard shows beside a
// credential. Nothing here costs a request: every value comes from the response
// already fetched for quota.
//
// Codex has no renewal field in its usage payload; the spend-control limit's
// reset, which is already collected, is the nearest it has. It is the last
// resort: Fetch lays the id_token's subscription claim over it, and
// ApplyDetails the subscription endpoint's own date over that.
func identity(provider string, q *client.Quota) (plan, tier string, renewal time.Time) {
	plan, tier = q.Plan, q.TierName
	if provider == "codex" {
		if balance, ok := q.Balances["spend_control"]; ok && balance.ResetsAt != nil {
			renewal = *balance.ResetsAt
		}
	}
	return plan, tier, renewal
}
