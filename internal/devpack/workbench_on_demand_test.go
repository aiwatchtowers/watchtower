package devpack

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/asks"
	"watchtower/internal/skills"
	"watchtower/internal/workbenchcheck"
)

// Spec 2026-12-17: the body re-inserted after every compaction stays small.
func TestWorkbenchSkill_BodyIsAtMost27000Bytes(t *testing.T) {
	_, body := WorkbenchSkill()
	assert.LessOrEqual(t, len(body), 27000, "the watchtower-workbench body grew past its budget; move a rare section to workbenchguide/")
}

// v30lineChanged are the v30 lines the cut rewrote on purpose (spec
// 2026-12-17): the Tools entries are the guide's Tool reference word for word
// (checked there), and the review-rounds pointer replaced "as above".
var v30lineChanged = []string{
	"## Tools",
	"revise, then ask again as above.",
}

// Spec 2026-12-17: nothing the v30 skill taught is lost — every line of it is
// in the body or in the on-demand guide.
func TestWorkbenchSkill_NothingLostSinceV30(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "watchtower-workbench-v30.md"))
	require.NoError(t, err)
	delivered := DeliveredWorkbenchSkill()
	for line := range strings.SplitSeq(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, MarkerKey+":") || changedOnPurpose(line) {
			continue
		}
		assert.Contains(t, delivered, v30Rewrites.Replace(line))
	}
}

// v30Rewrites are in-line rewrites the cut made: the rest of the line is
// still checked word for word.
var v30Rewrites = strings.NewReplacer(
	// The Chat bullet names the section that now holds "Raised from chat".
	`(see "Raised from chat")`, "(section `Design, spec and plan reviews`)",
	// Watchman runs several sessions under one goal: the wake rule counts them.
	"and one under an armed Watchman target where another session runs are not woken;",
	"one that Watchman replaced while its replacement runs or starts, and one under an armed Watchman target that already runs its limit of sessions (`parallel_sessions`, 3 by default; a sub-session is woken at the limit too) are not woken;",
)

func changedOnPurpose(line string) bool {
	for _, c := range v30lineChanged {
		if strings.Contains(line, c) {
			return true
		}
	}
	return false
}

// onDemandBullets maps each bullet of the body's "Sections on demand" to the
// section it names.
func onDemandBullets(t *testing.T) map[string]string {
	t.Helper()
	_, body := WorkbenchSkill()
	section, ok := skills.Section(string(body), "Sections on demand")
	require.True(t, ok, "the body has no Sections on demand")
	out := map[string]string{}
	for line := range strings.SplitSeq(section, "\n") {
		if !strings.HasPrefix(line, "- `") {
			continue
		}
		name := line[len("- `"):]
		name = name[:strings.Index(name, "`")]
		out[name] = line
	}
	return out
}

// Every pointer names a section the guide serves, and every guide section has
// a pointer.
func TestWorkbenchSkill_PointersMatchTheGuide(t *testing.T) {
	bullets := onDemandBullets(t)
	headings := skills.SectionHeadings(string(WorkbenchGuide()))
	require.NotEmpty(t, headings)
	for _, h := range headings {
		assert.Contains(t, bullets, h, "the guide section %q has no pointer in the body", h)
	}
	for name := range bullets {
		_, ok := skills.Section(string(WorkbenchGuide()), name)
		assert.True(t, ok, "the body points to %q, which the guide does not serve", name)
	}
}

// A section lost to a compaction is loaded again when the next review line
// arrives: the pointer names the lines Watchtower really types.
func TestWorkbenchSkill_ReviewPointerFiresOnTheTypedLines(t *testing.T) {
	pointer := onDemandBullets(t)["Design, spec and plan reviews"]
	require.NotEmpty(t, pointer)
	for _, line := range []string{asks.SpecReviewLine(7, 1, 2), asks.SpecReviewQuestionLine(7, 3, "q")} {
		prefix := line[:strings.Index(line, "#")+1]
		assert.Contains(t, pointer, "`"+prefix, "the review pointer misses the trigger %q", line)
	}
	for _, want := range []string{"`origin: chat`", "`doc_type` `design`, `spec` or `plan`"} {
		assert.Contains(t, pointer, want)
	}
}

// The board pointer names every drift kind the Stop hook stops a turn for;
// the kinds come from workbenchcheck's sources, the blocking ones from
// Finding.Blocking, so a new blocking kind fails here until it is named.
func TestWorkbenchSkill_BoardPointerNamesTheDriftKinds(t *testing.T) {
	pointer := onDemandBullets(t)["Keeping the board in step with git"]
	require.NotEmpty(t, pointer)
	kinds := driftKinds(t)
	require.Contains(t, kinds, workbenchcheck.KindMergedOpen, "the parse found no kinds")
	for _, k := range kinds {
		if (workbenchcheck.Finding{Kind: k}).Blocking() {
			assert.Contains(t, pointer, "`"+k+"`", "the board pointer misses the blocking kind %s", k)
		}
	}
	// The Desktop's Fix prompt runs `watchtower workbench check`, which also
	// reports done targets the brief leaves out (done_but_unmerged).
	assert.Contains(t, pointer, "`watchtower workbench check` reports drift")
}

// driftKinds returns the value of every Kind* string constant declared in
// package workbenchcheck's non-test sources.
func driftKinds(t *testing.T) []string {
	t.Helper()
	dir := filepath.Join("..", "workbenchcheck")
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	var kinds []string
	fset := token.NewFileSet()
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(dir, e.Name()), nil, 0)
		require.NoError(t, err)
		for _, decl := range f.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST {
				continue
			}
			for _, spec := range gen.Specs {
				vs := spec.(*ast.ValueSpec)
				for i, name := range vs.Names {
					if !strings.HasPrefix(name.Name, "Kind") || i >= len(vs.Values) {
						continue
					}
					if lit, ok := vs.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
						v, err := strconv.Unquote(lit.Value)
						require.NoError(t, err)
						kinds = append(kinds, v)
					}
				}
			}
		}
	}
	return kinds
}

// Pack v33 (#1397): a blocked target names its step; the body points at the
// tool's reference, which gives the shape and says what a step is.
func TestWorkbenchSkill_BlockedNamesTheStep(t *testing.T) {
	_, body := WorkbenchSkill()
	assert.Contains(t, string(body), "`blocked` (name the step, see `Tool reference`)")
	ref := ToolReference(t)
	for _, want := range []string{`"who": "owner"`, "`task` (with `target_id`", "`outside` (with an optional `until`",
		"an action the reader can take (\"Sign in to the test account\"), not a state (\"the commit is stopped\")",
		"no git words unless the task is about git", "On a board where `blocked` is turned off", "`blocked: null`"} {
		assert.Contains(t, ref, want)
	}
}
