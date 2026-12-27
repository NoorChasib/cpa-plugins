package catalog

import (
	"strings"
	"testing"
)

// Large instructions dominate the bytes in CPA's catalog.
func BenchmarkCatalogResponse(b *testing.B) {
	body := []byte(fixtureBody(func(slug, raw string) (string, bool) {
		return raw[:len(raw)-1] + `,"instructions":"` + strings.Repeat("x", 16<<10) + `"}`, true
	}))
	rules, _ := NewRules(offOthers, true, Remove)
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	for b.Loop() {
		entries, filtered := rules.SummarizeAndRewrite(body)
		if len(entries) != len(fixture) || filtered == nil {
			b.Fatal("missing catalog")
		}
	}
}
