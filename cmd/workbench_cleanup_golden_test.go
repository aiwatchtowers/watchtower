package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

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
func (goldenOrphanProcs) Terminate(sessioncleanup.Proc) error { return nil }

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
