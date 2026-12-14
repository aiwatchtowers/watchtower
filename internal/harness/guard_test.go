package harness_test

import (
	"bufio"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"unicode"

	"watchtower/internal/harness"
	_ "watchtower/internal/harness/all"
)

// HARNESS-03 — a harness's name lives only in its own module (spec "The
// strict name guard (D4)"). Phase 0 runs it against a baseline that may only
// shrink; the last phase-0 task deletes the baseline and the guard runs with
// no allowlist. Only the Go half lives here; the Swift half is
// HarnessNameGuardTests.

// modulePath is the Go module of the repository (go.mod).
const modulePath = "watchtower"

const baselineFile = "guard_baseline.txt"

// shrinkBaseline rewrites the baseline to what is left: every count drops
// to the hits that remain and entries at zero go. It never adds an entry or
// raises a count, so it cannot hide a new site.
var shrinkBaseline = flag.Bool("harness03.shrink", false, "lower "+baselineFile+" to the remaining hits (never raises)")

// TestHARNESS03_NamesStayInModules fails on a harness name outside the
// modules that the baseline does not cover: a string literal equal to a
// registered id, label, display, product or wire name (any case); an
// identifier with a registered id as one of its words (codexHome,
// ClaudeFailure, agentkind.Codex, a struct field or map key alike); an
// import of a module package outside internal/harness/all.
func TestHARNESS03_NamesStayInModules(t *testing.T) {
	hits := repoHits(t)
	base := readBaseline(t)
	for _, key := range slices.Sorted(maps.Keys(hits)) {
		if n, allowed := hits[key], base[key].count; n > allowed {
			t.Errorf("%s: %d harness name(s), baseline allows %d. Read the name from the registry "+
				"(internal/harness) or move the code into the harness's module; the baseline only "+
				"shrinks (HARNESS-03)", key, n, allowed)
		}
	}
}

// TestHARNESS03_BaselineOnlyShrinks fails on a baseline entry that no longer
// matches: lower its count or delete it (go test ./internal/harness -run
// HARNESS03 -harness03.shrink does both).
func TestHARNESS03_BaselineOnlyShrinks(t *testing.T) {
	hits := repoHits(t)
	base := readBaseline(t)
	if *shrinkBaseline {
		writeShrunk(t, base, hits)
		base = readBaseline(t)
	}
	for _, key := range slices.Sorted(maps.Keys(base)) {
		if got, e := hits[key], base[key]; got < e.count {
			t.Errorf("%s (line %d) allows %d hit(s) but %d remain: lower the count or delete the entry, "+
				"the baseline only shrinks", key, e.line, e.count, got)
		}
	}
}

// TestHARNESS03_CatchesNewForms runs the scanner over a synthetic file:
// every form the old LLMTRANSPORT-01 scanner missed is caught, and names
// that only contain an id inside a longer word are not.
func TestHARNESS03_CatchesNewForms(t *testing.T) {
	const src = `package consumer

import (
	"strings"

	"watchtower/internal/harness/codex"
	"watchtower/internal/harness"
)

const defaultAgent = "claude"

type paths struct {
	CodexHome string
	claudeai  string
}

var labels = map[string]int{"Codex CLI": 1, "other": 2}

func pick(p string) bool {
	_ = codex.New
	_ = harness.All
	return strings.EqualFold(p, "OLLAMA") || strings.HasPrefix(p, "Claude Code")
}
`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "consumer.go", src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	for _, h := range fileHits(f, "x/consumer.go", names(t)) {
		got[h]++
	}
	const file = "x/consumer.go | "
	want := map[string]int{
		file + `import watchtower/internal/harness/codex`: 1,
		file + `ident codex`:                              1, // codex.New
		file + `ident CodexHome`:                          1, // struct field
		file + `literal "claude"`:                         1, // named constant
		file + `literal "Codex CLI"`:                      1, // map key, product name
		file + `literal "OLLAMA"`:                         1, // EqualFold argument
		file + `literal "Claude Code"`:                    1, // HasPrefix argument, display name
	}
	if !maps.Equal(got, want) {
		t.Fatalf("hits:\n  %v\nwant:\n  %v", got, want)
	}
}

// TestHARNESS03_IdentWords pins how an identifier splits into words.
func TestHARNESS03_IdentWords(t *testing.T) {
	for in, want := range map[string][]string{
		"codexHome":        {"codex", "home"},
		"ClaudeFailure":    {"claude", "failure"},
		"CODEX_HOME":       {"codex", "home"},
		"newHTTPCodex2Run": {"new", "http", "codex", "2", "run"},
		"claudeai":         {"claudeai"},
		"_":                nil,
	} {
		if got := identWords(in); !slices.Equal(got, want) {
			t.Errorf("identWords(%q) = %q, want %q", in, got, want)
		}
	}
}

// nameSet is what the scanner looks for, read from the registry.
type nameSet struct {
	ids      map[string]bool // lower-case ids, matched as identifier words
	literals map[string]bool // lower-case ids and names, matched as whole literals
	modules  map[string]bool // module import paths
}

func names(t *testing.T) nameSet {
	t.Helper()
	s := nameSet{ids: map[string]bool{}, literals: map[string]bool{}, modules: map[string]bool{}}
	for _, h := range harness.All() {
		id := string(h.ID())
		s.ids[strings.ToLower(id)] = true
		s.modules[modulePath+"/internal/harness/"+id] = true
		in := h.Info()
		for _, n := range []string{id, in.Label, in.DisplayName, in.ProductName, in.WireAgent} {
			if n != "" {
				s.literals[strings.ToLower(n)] = true
			}
		}
	}
	if len(s.ids) == 0 {
		t.Fatal("no harness is registered: the guard would scan for nothing")
	}
	return s
}

// fileHits returns one "<file> | <kind> <name>" key per harness name in f.
func fileHits(f *ast.File, rel string, ns nameSet) []string {
	var out []string
	prefix := rel + " | "
	for _, imp := range f.Imports {
		if p, err := strconv.Unquote(imp.Path.Value); err == nil && ns.modules[p] {
			out = append(out, prefix+"import "+p)
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.ImportSpec:
			return false // counted above; an alias is no name of its own
		case *ast.BasicLit:
			if n.Kind != token.STRING {
				return true
			}
			if v, err := strconv.Unquote(n.Value); err == nil && ns.literals[strings.ToLower(v)] {
				out = append(out, prefix+"literal "+n.Value)
			}
		case *ast.Ident:
			if slices.ContainsFunc(identWords(n.Name), func(w string) bool { return ns.ids[w] }) {
				out = append(out, prefix+"ident "+n.Name)
			}
		}
		return true
	})
	return out
}

// identWords splits an identifier into lower-case words at underscores,
// case changes (an acronym run ends before its last capital when a lower
// case letter follows) and digit runs.
func identWords(s string) []string {
	var words []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			words = append(words, strings.ToLower(string(cur)))
			cur = cur[:0]
		}
	}
	rs := []rune(s)
	for i, r := range rs {
		switch {
		case r == '_':
			flush()
			continue
		case unicode.IsDigit(r):
			if len(cur) > 0 && !unicode.IsDigit(cur[len(cur)-1]) {
				flush()
			}
		case unicode.IsUpper(r):
			if len(cur) > 0 {
				prev := cur[len(cur)-1]
				nextLower := i+1 < len(rs) && unicode.IsLower(rs[i+1])
				if !unicode.IsUpper(prev) || nextLower {
					flush()
				}
			}
		default:
			if len(cur) > 0 && unicode.IsDigit(cur[len(cur)-1]) {
				flush()
			}
		}
		cur = append(cur, r)
	}
	flush()
	return words
}

var (
	repoScanOnce sync.Once
	repoScan     map[string]int
	repoScanErr  error
)

// repoHits scans the repository once per test binary.
func repoHits(t *testing.T) map[string]int {
	t.Helper()
	root := repoRoot(t)
	ns := names(t)
	repoScanOnce.Do(func() { repoScan, repoScanErr = scanRepo(root, ns) })
	if repoScanErr != nil {
		t.Fatal(repoScanErr)
	}
	return repoScan
}

// scanRepo returns every harness name in non-test Go files outside the
// modules (internal/harness/<id>/**) and internal/harness/all, keyed
// "<file> | <kind> <name>", with its count.
func scanRepo(root string, ns nameSet) (map[string]int, error) {
	inModule := func(rel string) bool {
		if rel == "internal/harness/all" {
			return true
		}
		return ns.modules[modulePath+"/"+rel]
	}
	fset := token.NewFileSet()
	hits := map[string]int{}
	files := 0
	visit := func(rel string) error {
		f, err := parser.ParseFile(fset, filepath.Join(root, rel), nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		files++
		for _, h := range fileHits(f, rel, ns) {
			hits[h]++
		}
		return nil
	}
	top, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	for _, e := range top {
		if !e.IsDir() && isSource(e.Name()) {
			if err := visit(e.Name()); err != nil {
				return nil, err
			}
		}
	}
	for _, dir := range []string{"cmd", "internal"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			if d.IsDir() {
				if d.Name() == "testdata" || inModule(rel) {
					return filepath.SkipDir
				}
				return nil
			}
			if !isSource(d.Name()) {
				return nil
			}
			return visit(rel)
		})
		if err != nil {
			return nil, err
		}
	}
	if files == 0 {
		return nil, os.ErrNotExist
	}
	return hits, nil
}

func isSource(name string) bool {
	return strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go")
}

type baselineEntry struct {
	count int
	line  int
}

// readBaseline parses "<file> | <kind> <name> | <count>" per line; blank
// lines and lines starting with # are skipped. A bad count or a duplicate
// key fails.
func readBaseline(t *testing.T) map[string]baselineEntry {
	t.Helper()
	f, err := os.Open(baselineFile)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	out := map[string]baselineEntry{}
	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		i := strings.LastIndex(line, " | ")
		if i < 0 || !strings.Contains(line[:i], " | ") {
			t.Fatalf("%s:%d: want \"<file> | <kind> <name> | <count>\", got %q", baselineFile, n, line)
		}
		count, err := strconv.Atoi(line[i+3:])
		if err != nil || count < 1 {
			t.Fatalf("%s:%d: bad count %q", baselineFile, n, line[i+3:])
		}
		key := line[:i]
		if _, dup := out[key]; dup {
			t.Fatalf("%s:%d: %s is listed twice", baselineFile, n, key)
		}
		out[key] = baselineEntry{count: count, line: n}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// writeShrunk rewrites the baseline with min(baseline, hits) per entry,
// keeping the header comment.
func writeShrunk(t *testing.T, base map[string]baselineEntry, hits map[string]int) {
	t.Helper()
	raw, err := os.ReadFile(baselineFile)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, line := range strings.Split(string(raw), "\n") {
		if !strings.HasPrefix(line, "#") {
			break
		}
		b.WriteString(line + "\n")
	}
	for _, key := range slices.Sorted(maps.Keys(base)) {
		if n := min(base[key].count, hits[key]); n > 0 {
			fmt.Fprintf(&b, "%s | %d\n", key, n)
		}
	}
	if err := os.WriteFile(baselineFile, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no go.mod above the test's working directory")
		}
		dir = parent
	}
}
