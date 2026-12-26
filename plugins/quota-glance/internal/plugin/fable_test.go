package plugin

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	qc "github.com/NoorChasib/cpa-plugins/plugins/quota-cache/client"
	"github.com/NoorChasib/cpa-plugins/plugins/quota-glance/internal/aggregate"
	"github.com/NoorChasib/cpa-plugins/plugins/quota-glance/internal/protocol"
)

type fableHost struct {
	*fakeHost
	end time.Time
}

func (h *fableHost) HTTPDo(ctx context.Context, request protocol.HostHTTPRequest) (protocol.HostHTTPResponse, error) {
	_, _ = h.fakeHost.HTTPDo(ctx, request)
	var body string
	switch {
	case strings.HasSuffix(request.URL, "/oauth/profile"):
		body = `{"organization":{"uuid":"0f8fad5b-d9cb-469f-a165-70867728950e"}}`
	case strings.Contains(request.URL, "/oauth/usage?"):
		body = `{"limits":[{"kind":"weekly_all","percent":60,"resets_at":"` + h.end.Format(time.RFC3339) + `"}],
			"cedar_ember":{"eligible":true,"grants":[{"id":"test-fable","resets_left":1,
			"usable_now":true,"use_requires_limit":false,"gives_back_weekly":true}]}}`
	case request.Method == http.MethodPost && strings.HasSuffix(request.URL, "/reset_rate_limits"):
		body = `{"result":"reset","resets_left":0}`
	default:
		return protocol.HostHTTPResponse{StatusCode: 404}, nil
	}
	return protocol.HostHTTPResponse{StatusCode: 200, Body: []byte(body)}, nil
}

// Exercise the complete flow against the plugin host interface. The poll,
// the fresh grant check and the post-spend poll deliberately disagree.
func TestFablePreviewClaimAndRebuild(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "snapshot.json")
	now := time.Now().UTC().Truncate(time.Second)
	end := now.Add(24 * time.Hour)
	host := &fableHost{fakeHost: &fakeHost{files: []protocol.HostAuthFileEntry{{AuthIndex: refreshAuth, Provider: "claude"}}}, end: end}
	publishCredits(t, path, now)
	write := func(at time.Time, weekly, fable float64, banked bool) {
		t.Helper()
		quota := &qc.Quota{Schema: 1, ObservedAt: at, Windows: map[string]qc.Window{
			"limits/weekly_all":          {UsedPercent: &weekly, ResetsAt: &end},
			"limits/weekly_scoped/Fable": {UsedPercent: &fable, ResetsAt: &end},
		}}
		if banked {
			quota.ResetCredits = &qc.ResetCredits{AvailableCount: 1, Kinds: []qc.ResetKindCredits{{Kind: "fable", AvailableCount: 1}}}
		}
		entry := qc.Entry{AuthIndex: refreshAuth, Provider: "claude", Quota: quota, ObservedAt: at, ResetAt: end, Percent: weekly, LastAttempt: at,
			Windows: []qc.EntryWindow{
				{Key: qc.WindowWeekly, UsedPercent: weekly, ResetAt: end, ObservedAt: at},
				{Key: qc.WindowWeeklyFable, UsedPercent: fable, ResetAt: end, ObservedAt: at},
			},
		}
		raw, err := json.Marshal(qc.Snapshot{
			Schema: 1, WrittenAt: at, NextRequest: at.Add(10 * time.Second), ProviderCooldown: map[string]time.Time{},
			Entries: map[string]qc.Entry{qc.Key("claude", refreshAuth): entry},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path+".next", raw, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(path+".next", path); err != nil {
			t.Fatal(err)
		}
	}
	write(now.Add(-time.Minute), 58, 18, true)
	p := New(host)
	t.Cleanup(p.Shutdown)
	if _, err := configure(t, p, "cache-path: "+path+"\ndata-dir: "+dir+"/data\nweb-token: test-token\n"); err != nil {
		t.Fatal(err)
	}
	read := func() aggregate.Credential {
		t.Helper()
		p.Rebuild()
		var d aggregate.Document
		if err := json.Unmarshal(summary(t, p).Body, &d); err != nil || len(d.Credentials) != 1 {
			t.Fatalf("summary: %v, credentials %d", err, len(d.Credentials))
		}
		return d.Credentials[0]
	}
	before := read()
	if before.ResetCredits == nil || len(before.ResetCredits.Kinds) != 1 {
		t.Fatal("the initial snapshot did not offer the Fable reset")
	}
	preview := before.ResetCredits.Kinds[0].FablePreview
	if preview == nil || preview.EstimatedWeeklyGainPoints != 9 || preview.WeeklyRemainingPercent != 42 || len(host.providerRequests()) != 0 {
		t.Fatalf("preview %+v, requests %d", preview, len(host.providerRequests()))
	}
	raw, _ := json.Marshal(protocol.ManagementRequest{Method: "POST", Path: "/v0/management/plugins/quota-glance/redeem",
		Headers: http.Header{"Content-Type": {"application/json"}},
		Body:    []byte(`{"credentialId":"` + refreshAuth + `","confirmed":true,"kind":"fable"}`)})
	res, err := p.Handle(protocol.MethodManagementHandle, raw)
	if err != nil || res.(protocol.ManagementResponse).StatusCode != 200 {
		t.Fatalf("claim %v: %v", res, err)
	}
	if requests := refreshRequests(t, path); len(requests) != 1 || requests[0].AuthIndex != refreshAuth || requests[0].Provider != "claude" {
		t.Fatalf("expected one targeted refresh, got %+v", requests)
	}
	if pending := read().LastFableReset; pending == nil || pending.WeeklyAfterPercent != nil || pending.WeeklyBeforePercent != 40 || pending.CachedBefore {
		t.Fatalf("expected fresh pre-claim baseline: %+v", pending)
	}
	write(time.Now().UTC(), 52, 0, false)
	after := read()
	r := after.LastFableReset
	if after.ResetCredits != nil || r == nil || r.WeeklyAfterPercent == nil || *r.WeeklyAfterPercent-r.WeeklyBeforePercent != 8 ||
		r.EstimatedWeeklyGainPoints == nil || *r.EstimatedWeeklyGainPoints != 9 || len(host.providerRequests()) != 3 {
		t.Fatalf("observed %+v, requests %d", r, len(host.providerRequests()))
	}
}
