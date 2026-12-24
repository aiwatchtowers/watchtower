package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/sessioncleanup"
)

// goldenOrphanProcs lists one orphan of root: a stray build product.
type goldenOrphanProcs struct{ root string }

func (p goldenOrphanProcs) Scan(context.Context) ([]sessioncleanup.Proc, error) {
	return []sessioncleanup.Proc{{PID: 501, PPID: 1, UID: os.Getuid(), Start: "Mon Oct 12 10:00:00 2026",
		Exe: filepath.Join(p.root, ".build", "stub"), Cwd: p.root}}, nil
}
func (goldenOrphanProcs) Terminate(sessioncleanup.Proc, ...syscall.Signal) error { return nil }

// goldenLS lists one bundle in every worktree.
type goldenLS struct{}

func (goldenLS) Bundles(root string) []string {
	return []string{filepath.Join(root, "Build", "App.app")}
}
func (goldenLS) Unregister(context.Context, string) error        { return nil }
func (goldenLS) Register(context.Context, string) error          { return nil }
func (goldenLS) Stale(context.Context, string) ([]string, error) { return nil, nil }

var goldenCommitDate = regexp.MustCompile(`"last_commit_at":"[^"]+"`)

// TestCleanupCmd_StreamGoldenForTheDesktop pins the Desktop's decoding
// fixture to what `workbench cleanup --json --stream` prints for one
// session worktree with its branch, a bundle, an orphan process and the
// subagent records note: the Swift CleanupScreenModel test builds its row
// from these very lines and reads the note, so a name/root mix-up or a
// renamed note between the two sides fails there. Placeholders only: the
// temp folder reads /work/acme and the commit dates are fixed.
//
//	go test ./cmd -run TestCleanupCmd_StreamGoldenForTheDesktop -update
func TestCleanupCmd_StreamGoldenForTheDesktop(t *testing.T) {
	f := newCleanupFixture(t)
	root := f.pushedWorktree("wt-golden", "feat/golden")
	// No Claude Code projects directory: the plan carries the note
	// subagent_records_unreadable, so the fixture pins its spelling for the
	// Desktop too (auto cleanup spec 2026-11-10 §2a).
	withProjects := agentsClaudeDir
	agentsClaudeDir = func() string { return filepath.Join(f.base, "no-claude-home") }
	t.Cleanup(func() { agentsClaudeDir = withProjects })
	withFixture := cleanupDeps
	cleanupDeps = func(d *db.DB) sessioncleanup.Deps {
		deps := withFixture(d)
		deps.Procs, deps.LS = goldenOrphanProcs{root: root}, goldenLS{}
		return deps
	}
	t.Cleanup(func() { cleanupDeps = withFixture })

	out, err := runCleanupCmd(t, "--session", f.sessionArg(), "--json", "--stream", "--no-size")
	require.NoError(t, err, out)
	got := strings.ReplaceAll(out, f.base, "/work/acme")
	got = goldenCommitDate.ReplaceAllString(got, `"last_commit_at":"2026-10-01T10:00:00Z"`)

	file := filepath.Join("..", "WatchtowerDesktop", "Tests", "Core", "Fixtures", "session-cleanup-stream.jsonl")
	if *updateSessionReportGolden {
		require.NoError(t, os.WriteFile(file, []byte(got), 0o644))
		return
	}
	want, err := os.ReadFile(file)
	require.NoError(t, err, "run with -update to write the fixture")
	require.Equal(t, string(want), got)
}

// TestCleanupCmd_LeftoverLinesGolden pins the text lines of a sweep plan
// with leftovers — a removable folder and file, a former worktree, an
// interrupted removal and one kept per catch L1–L5 — printed from the
// shared fixture internal/sessioncleanup/testdata/leftover_plan.json (a
// real sweep, which TestLeftoverPlanFixture keeps current).
//
//	go test ./cmd -run TestCleanupCmd_LeftoverLinesGolden -update
func TestCleanupCmd_LeftoverLinesGolden(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "internal", "sessioncleanup", "testdata", "leftover_plan.json"))
	require.NoError(t, err)
	var res sessioncleanup.Result
	require.NoError(t, json.Unmarshal(raw, &res))
	var buf bytes.Buffer
	printCleanupResult(&buf, res)
	got := buf.String()

	file := filepath.Join("testdata", "cleanup_leftovers.golden")
	if *updateSessionReportGolden {
		require.NoError(t, os.WriteFile(file, []byte(got), 0o644))
		return
	}
	want, err := os.ReadFile(file)
	require.NoError(t, err, "run with -update to write the golden file")
	require.Equal(t, string(want), got)
}

// fixedLeftoverSizer answers every path with 4096 bytes.
type fixedLeftoverSizer struct{}

func (fixedLeftoverSizer) Size(context.Context, string, time.Duration) (int64, bool) {
	return 4096, true
}

var (
	goldenLeftoverIdentity = regexp.MustCompile(`"leftover:(\d+):(\d+):`)
	goldenModifiedAt       = regexp.MustCompile(`"modified_at":"[^"]+"`)
)

// TestCleanupCmd_LeftoverApplyStreamGolden writes the stream the Desktop
// reads for a sweep apply that names two leftovers
// (internal/sessioncleanup/testdata/leftover_apply.jsonl, beside the plan
// fixture): the listed, checked and sized events of the apply's own
// evaluation, removing/removed for the one that goes, and the done result.
// The other was replaced after the owner's plan, so its result row is
// check_failed with the re-check's words in detail ("replaced since the
// check") — on an apply's result rows a leftover's detail is words, and the
// row's tag (folder, file, …) comes from the plan row. Placeholders only:
// the temp root reads <base>, identities <devN>/<inoN> (numbered by first
// appearance, so the replaced entry's new identity differs from the
// ticked one), mtimes are fixed.
//
//	go test ./cmd -run TestCleanupCmd_LeftoverApplyStreamGolden -update
func TestCleanupCmd_LeftoverApplyStreamGolden(t *testing.T) {
	f := newCleanupFixture(t)
	dir := filepath.Join(f.repo, ".claude", "worktrees")
	old := time.Now().Add(-48 * time.Hour)
	mkLeftover := func(name string) string {
		p := filepath.Join(dir, name)
		require.NoError(t, os.MkdirAll(p, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(p, "notes.txt"), []byte("x\n"), 0o644))
		require.NoError(t, os.Chtimes(filepath.Join(p, "notes.txt"), old, old))
		require.NoError(t, os.Chtimes(p, old, old))
		return p
	}
	mkLeftover("scratch")
	replaced := mkLeftover("replaced")
	withFixture := cleanupDeps
	cleanupDeps = func(d *db.DB) sessioncleanup.Deps {
		deps := withFixture(d)
		deps.Sizer = fixedLeftoverSizer{}
		return deps
	}
	t.Cleanup(func() { cleanupDeps = withFixture })
	wb := strconv.FormatInt(f.wb, 10)

	out, err := runCleanupCmd(t, "--workbench", wb, "--sweep", "--json")
	require.NoError(t, err, out)
	plan := decodeCleanup(t, out)
	var keys []string
	for _, name := range []string{"scratch", "replaced"} {
		for _, it := range plan.Items {
			if it.Kind == sessioncleanup.KindLeftover && it.Name == name {
				keys = append(keys, it.Key)
			}
		}
	}
	require.Len(t, keys, 2, out)
	require.NoError(t, os.Rename(replaced, filepath.Join(f.base, "replaced-gone")))
	mkLeftover("replaced")
	require.NoError(t, os.Chtimes(dir, old, old))

	out, err = runCleanupCmd(t, "--workbench", wb, "--sweep", "--apply", "--item", keys[0], "--item", keys[1],
		"--json", "--stream")
	require.NoError(t, err, out)
	got := strings.ReplaceAll(out, f.base, "<base>")
	got = numberLeftoverIdentities(got)
	got = goldenModifiedAt.ReplaceAllString(got, `"modified_at":"2026-11-26T12:00:00Z"`)
	got = sortSizedRuns(got)
	require.NotContains(t, got, `"/`, "an absolute path was not normalised")
	require.NotContains(t, got, `:/`, "an absolute path was not normalised")
	require.Contains(t, got, `"detail":"replaced since the check"`)
	require.Contains(t, got, `"event":"sized","key":"leftover:<dev1>:<ino`)

	file := filepath.Join("..", "internal", "sessioncleanup", "testdata", "leftover_apply.jsonl")
	if *updateSessionReportGolden {
		require.NoError(t, os.WriteFile(file, []byte(got), 0o644))
		return
	}
	want, err := os.ReadFile(file)
	require.NoError(t, err, "run with -update to write the fixture")
	require.Equal(t, string(want), got)
}

// sortSizedRuns sorts each run of consecutive "sized" lines: the sizes are
// measured concurrently, so they arrive in any order.
func sortSizedRuns(stream string) string {
	lines := strings.SplitAfter(stream, "\n")
	for i := 0; i < len(lines); {
		j := i
		for j < len(lines) && strings.HasPrefix(lines[j], `{"event":"sized"`) {
			j++
		}
		if j > i {
			slices.Sort(lines[i:j])
			i = j
			continue
		}
		i++
	}
	return strings.Join(lines, "")
}

// numberLeftoverIdentities replaces each leftover key's device and inode
// with a placeholder numbered by first appearance (<dev1>, <ino1>, …), as
// internal/sessioncleanup's fixture test does.
func numberLeftoverIdentities(s string) string {
	devs, inos := map[string]int{}, map[string]int{}
	number := func(m map[string]int, v string) int {
		if _, ok := m[v]; !ok {
			m[v] = len(m) + 1
		}
		return m[v]
	}
	return goldenLeftoverIdentity.ReplaceAllStringFunc(s, func(k string) string {
		m := goldenLeftoverIdentity.FindStringSubmatch(k)
		return fmt.Sprintf(`"leftover:<dev%d>:<ino%d>:`, number(devs, m[1]), number(inos, m[2]))
	})
}
