package aggregate

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	qc "github.com/NoorChasib/cpa-plugins/plugins/quota-cache/client"
)

// Build must take the instant as an argument and never read the clock itself.
// A single time.Now() in here would make the golden document unreproducible and
// every countdown in it untestable, and it would do so quietly.
func TestPackageNeverReadsTheClock(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Join(".", name), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ambientClockReads(file, func(pos token.Pos, fn string) {
			t.Errorf("%s uses time.%s, Build must take now as an argument", fset.Position(pos), fn)
		})
	}
}

func ambientClockReads(file *ast.File, report func(token.Pos, string)) {
	aliases := map[string]bool{}
	for _, imp := range file.Imports {
		if path, _ := strconv.Unquote(imp.Path.Value); path == "time" {
			name := "time"
			if imp.Name != nil {
				name = imp.Name.Name
			}
			aliases[name] = true
		}
	}
	// Inspect references, including function values saved for later calls.
	ast.PreorderStack(file, nil, func(node ast.Node, stack []ast.Node) bool {
		id, ok := node.(*ast.Ident)
		if !ok || (id.Name != "Now" && id.Name != "Since" && id.Name != "Until") {
			return true
		}
		if selector, ok := stack[len(stack)-1].(*ast.SelectorExpr); ok && selector.Sel == id {
			pkg, ok := selector.X.(*ast.Ident)
			if ok && aliases[pkg.Name] {
				report(id.Pos(), id.Name)
			}
		} else if aliases["."] {
			// An injected field named Now is a declaration or a label.
			switch parent := stack[len(stack)-1].(type) {
			case *ast.Field:
				return true
			case *ast.KeyValueExpr:
				if parent.Key == id {
					return true
				}
			}
			report(id.Pos(), id.Name)
		}
		return true
	})
}

func TestClockCheckFollowsTimeImports(t *testing.T) {
	for src, want := range map[string]string{
		`import "time"
		var t = time.Now()`: "Now",
		`import clock "time"
		var elapsed = clock.Since`: "Since",
		`import clock "time"
		var _ = clock.Until(clock.Time{})`: "Until",
		`import . "time"
		var _ = Now()`: "Now",
		`import . "time"
		var remaining = Until`: "Until",
		`import . "time"
		type clock struct { Now func() Time }
		func f(box clock) Time {return box.Now()}
		var stub = clock{Now: nil}`: "",
		`import "time"
		func f(now time.Time) time.Time {return now.UTC()}`: "",
	} {
		file, err := parser.ParseFile(token.NewFileSet(), "fixture.go", "package fixture\n"+src, 0)
		if err != nil {
			t.Fatal(err)
		}
		got := ""
		ambientClockReads(file, func(_ token.Pos, fn string) { got += fn })
		if got != want {
			t.Errorf("%s: detected %q, want %q", src, got, want)
		}
	}
}

// Injecting a different clock must move every derived countdown with it.
func TestClockIsInjectedNotAmbient(t *testing.T) {
	first := buildFixture(t)
	later := Build(Input{
		Snapshot:   loadSnapshot(t, "seven-credentials.json"),
		Identities: fixtureRoster(),
		StaleAfter: 45 * time.Minute,
	}, at(t, 900))

	if later.GeneratedAtEpoch-first.GeneratedAtEpoch != 900 {
		t.Fatalf("generatedAt did not follow the injected clock")
	}
	a := rowOf(t, first, "claude", qc.WindowSession).Aggregate
	b := rowOf(t, later, "claude", qc.WindowSession).Aggregate
	if *a.SoonestResetInSeconds-*b.SoonestResetInSeconds != 900 {
		t.Fatalf("countdown did not follow the injected clock: %d then %d",
			*a.SoonestResetInSeconds, *b.SoonestResetInSeconds)
	}
	if *a.SoonestResetAtEpoch != *b.SoonestResetAtEpoch {
		t.Fatal("the reset instant itself must not move with the clock")
	}
	if b.Subtext != "+6% when sierra resets in 1h" {
		t.Fatalf("subtext = %q", b.Subtext)
	}
}
