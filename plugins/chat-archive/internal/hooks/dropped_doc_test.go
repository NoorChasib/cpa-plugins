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
	table, _, _ := strings.Cut(doc[start:], "\n\n")
	named := map[string]bool{}
	lines := strings.Split(table, "\n")
	if len(lines) < 3 {
		t.Fatal("empty table of dropped-counter units")
	}
	for _, line := range lines[2:] {
		unit, counters, ok := strings.Cut(strings.Trim(line, "|"), "|")
		if !ok || strings.TrimSpace(unit) == "" {
			t.Fatalf("missing dropped-counter unit: %s", line)
		}
		// A label begins a comma-separated entry outside parentheses.
		// Names mentioned in a counter's explanation do not count.
		depth, at := 0, 0
		for i, ch := range counters + "," {
			switch ch {
			case '(':
				depth++
			case ')':
				depth--
			case ',':
				if depth != 0 {
					continue
				}
				part := strings.TrimSpace(counters[at:i])
				if label, ok := strings.CutPrefix(part, "`"); ok {
					if name, _, ok := strings.Cut(label, "`"); ok {
						named[name] = true
					}
				}
				at = i + 1
			}
		}
	}
	for _, n := range DroppedNames {
		if !named[n] {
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
