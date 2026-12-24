package cache

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/client"
)

// The openai-costs pseudo-account is scheduled like any account, and its
// report behaves as its quota does: a successful poll replaces both, a failed
// one keeps both under last_error, and a later success replaces them again.
func TestOpenAICostsEntryKeepsItsReportOnFailure(t *testing.T) {
	report := func(day, usd string) *client.OpenAICostReport {
		at, _ := time.Parse(time.DateOnly, day)
		return &client.OpenAICostReport{Organization: "user-x", Projects: []string{}, StartingAt: at, FetchedAt: at,
			Days: []client.OpenAICostDay{{StartingAt: at, USD: usd}}}
	}
	var next *client.OpenAICostReport
	var failure error
	f := &creditFetcher{
		accounts: []Account{{Provider: client.ProviderOpenAICosts, AuthIndex: "key-0123456789ab"}},
		result: func(Account) (Observation, error) {
			return Observation{Quota: &client.Quota{Schema: 1, ObservedAt: creditStart}, OpenAICosts: next, RequestSent: true, HTTPStatus: 200}, failure
		},
	}
	c, path := creditCache(t, f)
	entry := func() client.Entry {
		t.Helper()
		snapshot, err := client.Load(path)
		if err != nil {
			t.Fatal(err)
		}
		return snapshot.Entries[client.Key(client.ProviderOpenAICosts, "key-0123456789ab")]
	}

	first := report("2026-10-08", "1.25")
	next = first
	if err := c.Step(context.Background(), creditStart); err != nil {
		t.Fatal(err)
	}
	if e := entry(); e.Provider != client.ProviderOpenAICosts || !reflect.DeepEqual(e.OpenAICosts, first) || e.LastError != "" || !e.ObservedAt.IsZero() {
		t.Fatalf("after a success: %+v", e)
	}

	next, failure = report("2026-10-09", "9"), errors.New("quota fetch failed")
	failed := creditStart.Add(15 * time.Minute)
	if err := c.Step(context.Background(), failed); err != nil {
		t.Fatal(err)
	}
	if e := entry(); !reflect.DeepEqual(e.OpenAICosts, first) || e.LastError != "quota fetch failed" || !e.LastAttempt.Equal(failed) {
		t.Fatalf("a failed poll changed the report: %+v", e)
	}

	second := report("2026-10-10", "2")
	next, failure = second, nil
	if err := c.Step(context.Background(), failed.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if e := entry(); !reflect.DeepEqual(e.OpenAICosts, second) || e.LastError != "" {
		t.Fatalf("a later success kept the old report: %+v", e)
	}
	if len(f.fetched) != 3 {
		t.Fatalf("fetched %v", f.fetched)
	}
}
