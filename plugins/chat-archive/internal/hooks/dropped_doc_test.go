package hooks

import (
	"os"
	"strings"
	"testing"
)

func readReference(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("../../REFERENCE.md")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestReferenceGivesEveryDroppedNameAUnit: REFERENCE.md's table of dropped.* units names every
// counter the plugin reports, so a new counter cannot ship without its unit.
func TestReferenceGivesEveryDroppedNameAUnit(t *testing.T) {
	doc := readReference(t)
	start := strings.Index(doc, "| Unit | Counters |")
	if start < 0 {
		t.Fatal("REFERENCE.md has no table of dropped.* units")
	}
	end := strings.Index(doc[start:], "\n\n")
	table := doc[start : start+end]
	for _, n := range DroppedNames {
		if !strings.Contains(table, "`"+n+"`") {
			t.Errorf("dropped.%s has no unit in REFERENCE.md", n)
		}
	}
}

// TestReferenceNamesEveryOtherCounter: every status counter that is not a drop is named, in full, in
// REFERENCE.md, so a new counter cannot ship undocumented.
func TestReferenceNamesEveryOtherCounter(t *testing.T) {
	doc := readReference(t)
	for _, n := range OtherNames {
		if !strings.Contains(doc, "`"+n+"`") {
			t.Errorf("status counter %s is not named in REFERENCE.md", n)
		}
	}
}
