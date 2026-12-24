package meter

import (
	"bytes"
	"encoding/json"
	"strings"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/client"
)

// googleWire is the part of CPA's pluginapi.UsageRecord the Google meter
// reads. It has no Source, APIKey, BaseURL, Alias, TraceID, RequestID,
// SelectionID, AccessProvider, SessionID, ParentSessionID or AuthID field, and
// its Failure has no Body: for a gemini-api-key, interactions-api-key or
// vertex-api-key credential CPA puts the raw upstream key in Source and the
// client's key in APIKey, and a failure's body is Google's text, so none of
// them is ever materialized. Provider is read only through googleProvider. As
// with usageWire, every key is the Go field name and the header is matched
// case-insensitively.
type googleWire struct {
	Provider                                                                             googleProvider
	AuthIndex, AuthType, Model, ResponseModel, ResponseServiceTier, EffectiveServiceTier string
	// RequestedAt is raw so that a timestamp that is not a string never
	// rejects the record; the received time stands in for it.
	RequestedAt json.RawMessage
	Latency     int64
	Failed      bool
	Failure     struct {
		StatusCode int
	}
	Detail          struct{ InputTokens, OutputTokens, ReasoningTokens, CacheReadTokens, CacheCreationTokens int64 }
	ResponseHeaders struct {
		ServiceTier []string `json:"X-Gemini-Service-Tier"`
	}
}

// googleProvider is which of the Google meter's providers a record's Provider
// names: googleGemini for CPA's "gemini" (a gemini-api-key) and
// "gemini-interactions" (an interactions-api-key), googleVertex for "vertex"
// (a vertex-api-key or a Vertex service account), and googleNone for anything
// else, "aistudio", "google-ultra" and "antigravity" included. The raw JSON is
// compared with fixed literals before any string is made, so no other
// provider's name is ever materialized. It never fails, so an odd Provider
// never rejects a record.
type googleProvider uint8

const (
	googleNone googleProvider = iota
	googleGemini
	googleVertex
)

func (p *googleProvider) UnmarshalJSON(b []byte) error {
	*p = googleNone
	// A plain JSON string, compared byte for byte, in any case, with literals
	// that hold no backslash, so an escaped spelling never matches.
	if len(b) < 2 || b[0] != '"' || b[len(b)-1] != '"' {
		return nil
	}
	switch key := b[1 : len(b)-1]; {
	case bytes.EqualFold(key, []byte("gemini")), bytes.EqualFold(key, []byte("gemini-interactions")):
		*p = googleGemini
	case bytes.EqualFold(key, []byte("vertex")):
		*p = googleVertex
	}
	return nil
}

// decodeGoogle reads one record for the Google meter. rejected is set when it
// cannot be read or carries a negative token count. keep is set when it is a
// gemini or gemini-interactions API-key record, or a vertex record of either
// auth type, whose auth index is CPA's 16 hex digits, with e filled in: its
// organization is that auth index, the credential the operator assigns to a
// billing account on the page. A record of any other Google credential, an AI
// Studio relay, a Google AI Ultra login or Antigravity, is per-user plan
// quota, not billed to a Cloud Billing account, and is never kept.
func decodeGoogle(raw []byte, received time.Time) (e event, keep, rejected bool) {
	var w googleWire
	if json.Unmarshal(raw, &w) != nil {
		return event{}, false, true
	}
	d := w.Detail
	if d.InputTokens < 0 || d.OutputTokens < 0 || d.ReasoningTokens < 0 || d.CacheReadTokens < 0 || d.CacheCreationTokens < 0 {
		return event{}, false, true
	}
	switch {
	case w.Provider == googleGemini && strings.EqualFold(w.AuthType, "apikey"):
	case w.Provider == googleVertex && (strings.EqualFold(w.AuthType, "apikey") || strings.EqualFold(w.AuthType, "oauth")):
	default:
		return event{}, false, false
	}
	if !client.ValidGoogleCredential(w.AuthIndex) {
		return event{}, false, false
	}
	// CPA reports the whole prompt as input, cached tokens included, and the
	// thinking apart from the output; Google bills thinking as output. The
	// meter keeps input without what was read from or written to the cache,
	// as for the other meters. A record whose cached and written tokens exceed
	// its input is kept as reported, with no input.
	total, cacheRead, cacheWrite := uint64(d.InputTokens), uint64(d.CacheReadTokens), uint64(d.CacheCreationTokens)
	e = event{at: completedAt(w.RequestedAt, w.Latency, received), failed: w.Failed, org: w.AuthIndex,
		input: total - min(total, cacheRead+cacheWrite), output: addSaturating(uint64(d.OutputTokens), uint64(d.ReasoningTokens)),
		cacheRead: cacheRead, cacheWrite: cacheWrite}
	e.model = googleMeterModel(w.Model, w.ResponseModel, w.Provider == googleVertex)
	// The pricing page's "prompts > 200k tokens", judged on the whole input.
	e.prompt = client.GoogleMeterPromptClass(total)
	e.tier = googleServiceTier(w.ResponseServiceTier, w.ResponseHeaders.ServiceTier, w.EffectiveServiceTier)
	if w.Failed {
		// Google's answer when the billing account's Prepay balance is $0:
		// every key on it fails with 402, and its credit is paused. The status
		// alone says so; the body is never read.
		e.refusal = w.Failure.StatusCode == 402
		// CPA's status for a client that went away before the attempt
		// finished, which says nothing about the credential.
		e.cancelled = w.Failure.StatusCode == 499
	}
	return e, true, false
}

// googleMeterModel is client.NormalizeMeterModel's name for the record: the
// response's model, else the requested one, without a leading "models/", and
// for Vertex behind client.GoogleVertexModelPrefix, so its usage is never
// priced at the Gemini Developer API's rates.
func googleMeterModel(model, responseModel string, vertex bool) string {
	name := strings.TrimSpace(responseModel)
	if name == "" {
		name = strings.TrimSpace(model)
	}
	if len(name) >= len("models/") && strings.EqualFold(name[:len("models/")], "models/") {
		name = name[len("models/"):]
	}
	if vertex && name != "" {
		name = client.GoogleVertexModelPrefix + name
	}
	return client.NormalizeMeterModel(name, "")
}

// googleServiceTier is the tier the request was served and billed at:
//
//   - the response's tier, lower-cased: "standard", "unspecified" and Vertex's
//     "on_demand" are Standard (""); "flex" and "on_demand_flex" are
//     client.MeterTierFlex; "priority" and "on_demand_priority" are
//     client.MeterTierPriority, Google bills a Priority request downgraded
//     under load at Standard and reports it as "standard";
//   - with none, the X-Gemini-Service-Tier response header, read the same
//     way: CPA does not read it, but passes every header on;
//   - with neither, the tier the client asked for: none, "auto", "default" or
//     "standard" is Standard, and any other, which Google may not have
//     served, client.MeterTierUnknown.
//
// Any other value is client.MeterTierUnknown, which is never priced.
func googleServiceTier(response string, header []string, requested string) string {
	served := strings.ToLower(strings.TrimSpace(response))
	if served == "" && len(header) > 0 {
		served = strings.ToLower(strings.TrimSpace(header[0]))
	}
	switch served {
	case "standard", "unspecified", "on_demand":
		return ""
	case "flex", "on_demand_flex":
		return client.MeterTierFlex
	case "priority", "on_demand_priority":
		return client.MeterTierPriority
	case "":
		switch strings.ToLower(strings.TrimSpace(requested)) {
		case "", "auto", "default", "standard":
			return ""
		}
	}
	return client.MeterTierUnknown
}
