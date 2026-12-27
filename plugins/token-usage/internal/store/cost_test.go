package store

import (
	"fmt"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/token-usage/internal/usage"
)

func benchmarkStore(b *testing.B) *Store {
	b.Helper()
	s, _, err := Open(settings(filepath.Join(b.TempDir(), "private", "usage.sqlite")), now)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { s.Close() })
	return s
}

func usageBatch(n int) []usage.Event {
	events := make([]usage.Event, n)
	for i := range events {
		events[i] = event(strconv.Itoa(i), "example-provider", fmt.Sprintf("model-%02d", i%16), now)
		events[i].Tokens.InputTokens = 2000
	}
	return events
}

func BenchmarkWriteBatch(b *testing.B) {
	for _, n := range []int{1, 256} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			s := benchmarkStore(b)
			events := usageBatch(n)
			next := 0
			b.ReportAllocs()
			for b.Loop() {
				for i := range events {
					events[i].ID = strconv.Itoa(next)
					next++
				}
				res, err := s.WriteBatch(b.Context(), events, now)
				if err != nil || res.Inserted != n {
					b.Fatalf("write %+v: %v", res, err)
				}
			}
		})
	}
}

func BenchmarkUsageQuery(b *testing.B) {
	s := benchmarkStore(b)
	events := usageBatch(10000)
	for len(events) > 0 {
		n := min(len(events), 256)
		if _, err := s.WriteBatch(b.Context(), events[:n], now); err != nil {
			b.Fatal(err)
		}
		events = events[n:]
	}
	for _, models := range []bool{false, true} {
		b.Run(fmt.Sprintf("models=%t", models), func(b *testing.B) {
			f := filter(now, now.Add(time.Second))
			f.Models = models
			f.SkipTotals = models
			b.ReportAllocs()
			for b.Loop() {
				res, err := s.Query(b.Context(), f, f.To)
				if err != nil || (!models && res.Totals.Observed != "10000") || (models && len(res.Models) != 16) {
					b.Fatalf("query: %v", err)
				}
			}
		})
	}
}

// The common write to a known model should not scale with the rest of the
// catalog. Include the default and largest supported model limits.
func BenchmarkKnownModelWrite(b *testing.B) {
	for _, n := range []int{16, 10000, 100000} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			s := benchmarkStore(b)
			s.cfg.MaxModels = n
			if _, err := s.db.Exec(`WITH RECURSIVE nums(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM nums WHERE i<?)
    INSERT INTO model_keys SELECT 'example-provider',printf('sample-model-revision-%08d',i) FROM nums`, n); err != nil {
				b.Fatal(err)
			}
			ev := []usage.Event{event("", "example-provider", "sample-model-revision-00000001", now)}
			i := 0
			for b.Loop() {
				i++
				ev[0].ID = strconv.Itoa(i)
				if got, err := s.WriteBatch(b.Context(), ev, now); err != nil || got.Inserted != 1 {
					b.Fatalf("write %+v: %v", got, err)
				}
			}
		})
	}
}
