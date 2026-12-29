package cmd

import (
	"database/sql"
	"io"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

const watchmanBriefLine = "The owner handed this session to Watchman; asks are answered by his twin; do not wait, keep working."

func armBriefSession(t *testing.T, database *db.DB, row int64) {
	t.Helper()
	require.NoError(t, database.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: row, ArmedAt: time.Now(), ArmedBy: "cli"}))
}

// claudeRowFixture is a workbench with a claude terminal row the hook env points at.
func claudeRowFixture(t *testing.T) (database *db.DB, pid, row int64) {
	t.Helper()
	database, pid, _ = codexRowFixture(t, "")
	row = insertHookRow(t, database, pid, "claude")
	t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
	return database, pid, row
}

func TestProj12_BriefCarriesWatchmanLineWhileArmed(t *testing.T) {
	database, pid, row := claudeRowFixture(t)
	setSessionTexts(t, database, pid, "Answer briefly.", "")
	armBriefSession(t, database, row)

	out, _ := runBriefHook(t, pid, "")

	slot := slotHeader + "\nAnswer briefly."
	require.Contains(t, out, slot+"\n"+watchmanBriefLine, "the line follows the owner's instructions block")
	require.Contains(t, out, strconv.FormatInt(pid, 10))
}

func TestProj12_BriefWithoutWatchmanLineWhenUnarmed(t *testing.T) {
	database, pid, row := claudeRowFixture(t)
	setSessionTexts(t, database, pid, "Answer briefly.", "")

	out, _ := runBriefHook(t, pid, "")
	require.NotContains(t, out, watchmanBriefLine)

	armBriefSession(t, database, row)
	_, err := database.DeleteWatchmanArming("session", row)
	require.NoError(t, err)
	out, _ = runBriefHook(t, pid, "")
	require.NotContains(t, out, watchmanBriefLine)
}

func TestProj12_BriefIgnoresInheritedRowOfAnotherAgent(t *testing.T) {
	database, pid, row := codexRowFixture(t, "") // an armed codex row inherited into a claude brief
	armBriefSession(t, database, row)

	out, _ := runBriefHook(t, pid, "")
	require.NotContains(t, out, watchmanBriefLine)

	other, err := database.CreateWorkbench("other", t.TempDir())
	require.NoError(t, err)
	require.Equal(t, 1, strings.Count(loadWorkbenchBrief(pid, io.Discard, "codex", ""), watchmanBriefLine), "the same row in a codex brief of its workbench")
	require.NotContains(t, loadWorkbenchBrief(other, io.Discard, "codex", ""), watchmanBriefLine, "another workbench")
}

// Final review E-1: a failed arming read is logged to the hook's stderr
// (the writer the brief was given), and the brief goes on without the line.
func TestProj12_BriefWatchmanReadErrorGoesToStderr(t *testing.T) {
	database, pid, _ := claudeRowFixture(t)
	_, err := database.Exec(`ALTER TABLE watchman_arming RENAME TO watchman_arming_gone`)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = database.Exec(`ALTER TABLE watchman_arming_gone RENAME TO watchman_arming`) })
	var stderr strings.Builder
	out := loadWorkbenchBrief(pid, &stderr, "claude", "")
	require.NotContains(t, out, watchmanBriefLine)
	require.Contains(t, stderr.String(), "brief: watchman arming:")
}

// branchTarget adds a target of workbench pid under parent (0 = none) on
// branch ("" = none) and returns its id.
func branchTarget(t *testing.T, database *db.DB, pid, parent int64, branch string) int64 {
	t.Helper()
	id, err := database.CreateTarget(db.Target{Text: "acme task", Status: "todo", Priority: "medium", Ownership: "mine",
		SourceType: "manual", ParentID: sql.NullInt64{Int64: parent, Valid: parent != 0},
		WorkbenchID: sql.NullInt64{Int64: pid, Valid: true}})
	require.NoError(t, err)
	_, err = database.Exec(`UPDATE targets SET branch = ? WHERE id = ?`, branch, id)
	require.NoError(t, err)
	return id
}

func setBriefSessionTarget(t *testing.T, database *db.DB, row, target int64) {
	t.Helper()
	_, err := database.Exec(`UPDATE terminal_sessions SET target_id = ? WHERE id = ?`, target, row)
	require.NoError(t, err)
}

func mergeClaimLine(branch string) string {
	return "Before you merge into the umbrella branch, claim `merge:" + branch + "`; release it after the push."
}

func TestBriefWatchmanLine_NamesTheMergeClaim(t *testing.T) {
	database, pid, row := claudeRowFixture(t)
	umbrella := branchTarget(t, database, pid, 0, "feature/acme")
	setBriefSessionTarget(t, database, row, branchTarget(t, database, pid, umbrella, "wt/task"))

	out, _ := runBriefHook(t, pid, "")
	require.NotContains(t, out, "claim `merge:", "not armed")

	armBriefSession(t, database, row)
	out, _ = runBriefHook(t, pid, "")
	require.Contains(t, out, watchmanBriefLine+"\n"+mergeClaimLine("feature/acme"))

	// The default branch is no umbrella, and neither is no branch at all.
	for _, parent := range []string{"main", ""} {
		setBriefSessionTarget(t, database, row, branchTarget(t, database, pid, branchTarget(t, database, pid, 0, parent), ""))
		out, _ = runBriefHook(t, pid, "")
		require.Contains(t, out, watchmanBriefLine)
		require.NotContains(t, out, "claim `merge:", "parent branch %q", parent)
	}
}

// A target's own branch is an umbrella only when the target has sub-targets.
func TestBriefWatchmanLine_OwnBranchNeedsSubTargets(t *testing.T) {
	database, pid, row := claudeRowFixture(t)
	own := branchTarget(t, database, pid, 0, "feature/x")
	setBriefSessionTarget(t, database, row, own)
	armBriefSession(t, database, row)

	out, _ := runBriefHook(t, pid, "")
	require.Contains(t, out, watchmanBriefLine)
	require.NotContains(t, out, "claim `merge:", "a lone target")

	branchTarget(t, database, pid, own, "")
	out, _ = runBriefHook(t, pid, "")
	require.Contains(t, out, mergeClaimLine("feature/x"), "the umbrella's own session")
}

// The default branch is the session folder's own: origin/HEAD's, whatever its
// name.
func TestBriefWatchmanLine_DefaultBranchOfTheSessionFolderIsNoUmbrella(t *testing.T) {
	repo := gitBranchRepo(t)
	gitIn(t, repo, "update-ref", "refs/remotes/origin/trunk", "HEAD")
	gitIn(t, repo, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/trunk")
	database, pid, row := claudeRowFixture(t)
	_, err := database.Exec(`UPDATE terminal_sessions SET folder_path = ? WHERE id = ?`, repo, row)
	require.NoError(t, err)
	armBriefSession(t, database, row)
	setBriefSessionTarget(t, database, row, branchTarget(t, database, pid, branchTarget(t, database, pid, 0, "trunk"), ""))

	out, _ := runBriefHook(t, pid, "")
	require.Contains(t, out, watchmanBriefLine)
	require.NotContains(t, out, "claim `merge:")
}
