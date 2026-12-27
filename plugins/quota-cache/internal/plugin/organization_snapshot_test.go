package plugin

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/client"
	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/internal/protocol"
	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/internal/settings"
)

type pauseOrganizationLog struct {
	Host
	entered, release chan struct{}
}

func (h pauseOrganizationLog) Log(ctx context.Context, level, message string, fields map[string]any) {
	h.Host.Log(ctx, level, message, fields)
	if message == "quota-cache organizations changed" && fields["added"] == 1 {
		close(h.entered)
		<-h.release
	}
}

func TestOrganizationResponseDescribesItsOwnCommit(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	p := newRoutePlugin(t, func(p *meterPlugin) { p.Plugin.host = pauseOrganizationLog{p.Plugin.host, entered, release} })
	resume := sync.OnceFunc(func() { close(release) })
	defer resume()
	raw, err := json.Marshal(map[string]any{"kind": settings.KindOrganizations, "baseRevision": p.organizationsRevision(), "ops": []any{addOp("bravo", fakeOrgB)}})
	if err != nil {
		t.Fatal(err)
	}
	result := make(chan protocol.ManagementResponse, 1)
	go func() {
		result <- p.saveSettings(protocol.ManagementRequest{Headers: http.Header{"Content-Type": {"application/json"}}, Body: raw})
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("first save did not log")
	}
	first := p.organizationsRevision()
	next := p.organizationOps(removeOp(fakeOrgB))
	resume()
	response := <-result
	var got struct {
		Revision      string
		Organizations []organizationItem
	}
	if err := json.Unmarshal(response.Body, &got); err != nil || response.StatusCode != 200 || got.Revision != first || len(got.Organizations) != 2 || got.Organizations[1].OrganizationID != fakeOrgB {
		t.Fatalf("first commit %s returned %s (%v)", first, response.Body, err)
	}
	if next["revision"] != organizationsAfter(t, first, 1) || len(next["organizations"].([]any)) != 1 {
		t.Fatalf("second commit: %v", next)
	}
}

func TestPublisherReadsOneOrganizationRevision(t *testing.T) {
	p := New(&testHost{})
	var stores [2]*settings.OrganizationStore
	for i := range stores {
		stores[i] = settings.OpenOrganizations(filepath.Join(t.TempDir(), "snapshot.json"))
		ops := []settings.OrganizationOp{{Op: settings.OpAdd, Label: "alpha", OrganizationID: fakeOrgA}}
		if i == 1 {
			ops = append(ops, settings.OrganizationOp{Op: settings.OpAdd, Label: "bravo", OrganizationID: fakeOrgB})
		}
		if _, err := stores[i].Apply(settings.OrganizationsBatch{Ops: ops}, publishAt.Add(time.Duration(i)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	expected := map[string]int{settings.RevisionText(stores[0].Current().Revision): 1, settings.RevisionText(stores[1].Current().Revision): 2}
	link := func(i int) {
		p.linkMu.Lock()
		defer p.linkMu.Unlock()
		p.claude.linkOrganizations = stores[i]
		p.relinkLaneLocked(&p.claude, publishAt, false)
	}
	link(0)
	tp := newTestPublisher(t)
	tp.items = func() ([]creditItem, client.CreditOrganizations) {
		items, source := p.claude.itemsInForce()
		if len(items) != expected[source.Revision] {
			t.Fatalf("publisher saw %d items at revision %s", len(items), source.Revision)
		}
		return items, source
	}
	checkPublished := func() {
		t.Helper()
		state, ok := tp.compute(publishAt)
		if !ok || state.APICredits == nil || len(state.APICredits.Accounts) != expected[state.Organizations.Revision] {
			t.Fatalf("published %+v", state)
		}
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		for i := range 5000 {
			link(i % 2)
		}
	})
	defer wg.Wait()
	for i := range 20000 {
		if i%500 == 0 {
			checkPublished()
		} else {
			tp.items()
		}
	}
	wg.Wait()
	for i := range stores {
		link(i)
		checkPublished()
	}
}

// A billing account can be removed and added with a different key in one
// second. A reading must never be saved with the former key's hour buckets
// while the new list is committed but has not reached the publisher.
func TestGoogleReadingDuringAccountReplacement(t *testing.T) {
	p := newRoutePlugin(t)
	parts := p.runningParts(&p.google)
	now := time.Now().UTC().Truncate(time.Second)
	raw := func(value any) []byte {
		t.Helper()
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	batch := func(base string, ops ...map[string]any) []byte {
		return raw(map[string]any{"kind": settings.KindGoogleOrganizations, "baseRevision": base, "ops": ops})
	}
	add := batch("", googleAddOp("Ultra", ultraBilling, geminiKeyA))
	if res := p.saveOrganizations(parts, add, now); res.StatusCode != http.StatusOK {
		t.Fatalf("add: %s", res.Body)
	}
	base := parts.organizations.Current().Revision
	replace := batch(settings.RevisionText(base), map[string]any{"op": settings.OpRemove, "id": ultraAccount}, googleAddOp("Ultra", ultraBilling, geminiKeyB))
	reading := raw(batchOf(settings.KindGoogleCloudCredits, creditRow(ultraAccount, "", "100", nil, readingOf("90", now))))
	usage := func(n uint64) client.MeterOrganization {
		return client.MeterOrganization{Hours: []client.MeterBucket{{Start: client.MeterHourStart(now), Usage: []client.MeterUsage{{Model: "gemini-3.6-flash", Input: n}}}}}
	}
	meter := &client.APIMeter{FlushedAt: now, Organizations: map[string]client.MeterOrganization{geminiKeyA: usage(111), geminiKeyB: usage(222)}}

	p.linkMu.Lock()
	resume := sync.OnceFunc(p.linkMu.Unlock)
	defer resume()
	changed := make(chan protocol.ManagementResponse, 1)
	go func() { changed <- p.saveOrganizations(parts, replace, now) }()
	for deadline := time.Now().Add(5 * time.Second); parts.organizations.Current().Revision == base; {
		if time.Now().After(deadline) {
			t.Fatal("replacement did not reach the store")
		}
		time.Sleep(time.Millisecond)
	}
	parts.publisher.lastMeter.Store(meter)
	res := p.saveBatch(parts, reading, now)
	resume()
	if saved := <-changed; saved.StatusCode != http.StatusOK {
		t.Fatalf("replacement: %s", saved.Body)
	}
	var refusal struct{ Error string }
	if err := json.Unmarshal(res.Body, &refusal); err != nil || res.StatusCode != http.StatusServiceUnavailable || refusal.Error != "organizations_unavailable" || parts.store.Current().Revision != 0 {
		t.Fatalf("unpublished replacement accepted a stale reading: %d %s, stored %+v", res.StatusCode, res.Body, parts.store.Current().APICredits[ultraAccount].Reading)
	}

	parts.publisher.lastMeter.Store(meter)
	if res := p.saveBatch(parts, reading, now); res.StatusCode != http.StatusOK {
		t.Fatalf("retry: %d %s", res.StatusCode, res.Body)
	}
	saved := parts.store.Current().APICredits[ultraAccount].Reading
	if saved == nil || len(saved.Baseline.Usage) != 1 || saved.Baseline.Usage[0].Input != 222 {
		t.Fatalf("retry used the wrong keys: %+v", saved)
	}
}
