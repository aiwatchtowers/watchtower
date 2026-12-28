package conformance

import (
	"context"
	"flag"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"watchtower/internal/harness"
	_ "watchtower/internal/harness/all"
	"watchtower/internal/providers"
	"watchtower/internal/providers/caps"
)

func init() {
	// The suite's goldens: go test ./internal/harness/conformance -update.
	flag.Bool("update", false, "rewrite the conformance goldens")
}

// The per-module rows: one test per registered module, named
// TestConformance_<id> (a "-" of the id is "_" in the name). Each runs the
// whole suite on its module against internal/harness/<id>/testdata/conformance.

func TestConformance_agy(t *testing.T)      { runModule(t) }
func TestConformance_claude(t *testing.T)   { runModule(t) }
func TestConformance_codex(t *testing.T)    { runModule(t) }
func TestConformance_copilot(t *testing.T)  { runModule(t) }
func TestConformance_ollama(t *testing.T)   { runModule(t) }
func TestConformance_opencode(t *testing.T) { runModule(t) }

// runModule runs the suite on the registered module the test's name names.
func runModule(t *testing.T) {
	t.Helper()
	id := moduleOfTest(t.Name())
	h, err := harness.Lookup(id)
	if err != nil {
		t.Fatal(err)
	}
	Run(t, h, Fixtures{Dir: filepath.Join("..", string(id), "testdata", "conformance")})
}

func moduleOfTest(name string) harness.ID {
	return harness.ID(strings.ReplaceAll(strings.TrimPrefix(name, "TestConformance_"), "_", "-"))
}

// moduleTest is a per-module test function in this file.
var moduleTest = regexp.MustCompile(`(?m)^func (TestConformance_[a-z][a-z0-9_]*)\(t \*testing\.T\) +\{ runModule\(t\) \}$`)

// TestConformance_EveryModuleHasARow: every registered module has its
// TestConformance_<id>, and every such test names a registered module, so a
// new module cannot skip the suite.
func TestConformance_EveryModuleHasARow(t *testing.T) {
	src, err := os.ReadFile("conformance_test.go")
	if err != nil {
		t.Fatal(err)
	}
	var tested []harness.ID
	for _, m := range moduleTest.FindAllSubmatch(src, -1) {
		tested = append(tested, moduleOfTest(string(m[1])))
	}
	var registered []harness.ID
	for _, h := range harness.All() {
		registered = append(registered, h.ID())
	}
	for _, id := range registered {
		if !slices.Contains(tested, id) {
			t.Errorf("module %q has no TestConformance_%s in conformance_test.go", id, strings.ReplaceAll(string(id), "-", "_"))
		}
	}
	for _, id := range tested {
		if !slices.Contains(registered, id) {
			t.Errorf("TestConformance_%s names no registered module", strings.ReplaceAll(string(id), "-", "_"))
		}
	}
}

// fake is a module with the LLM facet and nothing to back it: no transport
// suite rows, no recorded failures, no install recipe.
type fake struct{ unsupported map[string]string }

func (fake) ID() harness.ID       { return "fake-gap" }
func (fake) Info() harness.Info   { return harness.Info{DisplayName: "Fake"} }
func (fake) Setup() harness.Setup { return fakeSetup{} }
func (f fake) Caps() harness.Caps {
	return harness.Caps{LLM: caps.Capabilities{TextStream: "token"}, Unsupported: f.unsupported}
}
func (fake) ClassifyFailure(error) providers.Failure { return providers.Failure{} }

type fakeSetup struct{}

func (fakeSetup) Binary(harness.Env) (string, string) { return "", "" }
func (fakeSetup) InstallRecipe() harness.Install      { return harness.Install{} }
func (fakeSetup) LoginArgv() []string                 { return nil }
func (fakeSetup) AuthStatus(context.Context, harness.Env) harness.AuthState {
	return harness.AuthUnknown
}

// verdictsOf is the suite's verdict on h, problems only.
func verdictsOf(t *testing.T, h harness.Harness) (cells []cell, problems []string) {
	t.Helper()
	r, err := evaluate(h, Fixtures{Dir: t.TempDir()}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return r.cells, judgeAll(r.cells, h.Caps().Unsupported)
}

// TestConformance_UndeclaredGapFails: a module missing a facet's cells
// without declaring them fails the suite, cell by cell.
func TestConformance_UndeclaredGapFails(t *testing.T) {
	_, problems := verdictsOf(t, fake{})
	for _, want := range []string{"failure/quota", "llm/batch/plain-answer", "setup/install-recipe"} {
		if !slices.ContainsFunc(problems, func(p string) bool {
			return strings.HasPrefix(p, want+": undeclared gap")
		}) {
			t.Errorf("no undeclared-gap failure for %s in %q", want, problems)
		}
	}
}

// TestConformance_DeclaredGapPasses: the same module declaring every cell
// it cannot pass is clean; a declaration with no reason, of a cell that
// passes, or of a cell the suite does not know is a failure.
func TestConformance_DeclaredGapPasses(t *testing.T) {
	cells, _ := verdictsOf(t, fake{})
	declared := map[string]string{}
	var passing string
	for _, c := range cells {
		if c.status != statusPass {
			declared[c.id] = "the fake backs nothing"
		} else if passing == "" {
			passing = c.id
		}
	}
	if _, problems := verdictsOf(t, fake{unsupported: declared}); len(problems) != 0 {
		t.Fatalf("every gap declared, still failing: %q", problems)
	}
	if passing == "" {
		t.Fatal("the fake passes no cell: nothing to declare stale")
	}
	for name, edit := range map[string]struct {
		key, reason, want string
	}{
		"no reason": {"failure/quota", "", "failure/quota: declared unsupported with no reason"},
		"passes":    {passing, "stale", passing + ": passes, but Caps.Unsupported declares it"},
		"unknown":   {"llm/batch/no-such-scenario", "typo", "llm/batch/no-such-scenario: Caps.Unsupported names no cell of the suite"},
	} {
		t.Run(name, func(t *testing.T) {
			d := maps.Clone(declared)
			d[edit.key] = edit.reason
			_, problems := verdictsOf(t, fake{unsupported: d})
			if !slices.ContainsFunc(problems, func(p string) bool { return strings.HasPrefix(p, edit.want) }) {
				t.Errorf("want a problem starting %q, got %q", edit.want, problems)
			}
		})
	}
}

// TestConformance_PlanUsageGapWithoutTheFacet: a module with no PlanUsage
// facet has no plan-usage cell, unless it declares why it has no plan
// limits; the declaration needs a reason, like any other.
func TestConformance_PlanUsageGapWithoutTheFacet(t *testing.T) {
	for name, c := range map[string]struct {
		declared map[string]string
		cell     bool
		problem  string
	}{
		"not declared": {},
		"declared":     {declared: map[string]string{planUsageCell: "no plan of its own"}, cell: true},
		"no reason": {declared: map[string]string{planUsageCell: ""}, cell: true,
			problem: planUsageCell + ": declared unsupported with no reason"},
	} {
		t.Run(name, func(t *testing.T) {
			cells, problems := verdictsOf(t, fake{unsupported: c.declared})
			if got := slices.ContainsFunc(cells, func(c cell) bool { return c.id == planUsageCell }); got != c.cell {
				t.Errorf("plan-usage cell present = %v, want %v", got, c.cell)
			}
			i := slices.IndexFunc(problems, func(p string) bool { return strings.HasPrefix(p, planUsageCell) })
			switch {
			case c.problem == "" && i >= 0:
				t.Errorf("unexpected problem %q", problems[i])
			case c.problem != "" && (i < 0 || !strings.HasPrefix(problems[i], c.problem)):
				t.Errorf("want a problem starting %q, got %q", c.problem, problems)
			}
		})
	}
}

// TestConformance_RowsBelongToOneModule: a transport suite row is claimed by
// one module at most, so a module cannot pass the LLM and session cells on
// another module's adapter, and every claimed row is in the matrix.
func TestConformance_RowsBelongToOneModule(t *testing.T) {
	m, err := readMatrix()
	if err != nil {
		t.Fatal(err)
	}
	owner := map[string]harness.ID{}
	for _, h := range harness.All() {
		rows, err := transportRows(h.ID(), Fixtures{Dir: filepath.Join("..", string(h.ID()), "testdata", "conformance")})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			if prev, dup := owner[r]; dup {
				t.Errorf("row %q is claimed by %s and %s", r, prev, h.ID())
			}
			owner[r] = h.ID()
			if _, isLLM := harness.As[harness.LLM](h); isLLM && len(m.rowsOf([]string{r})) == 0 {
				t.Errorf("%s claims row %q, which the transport suite matrix does not have", h.ID(), r)
			}
		}
	}
}
