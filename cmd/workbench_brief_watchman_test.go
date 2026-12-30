package cmd

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/watchmangoal"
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

// A helper session has the line through its covered parent alone, and keeps it
// once it is on the parent's target (Watchman manager D34).
func TestBriefWatchmanLine_ChildOfArmed(t *testing.T) {
	database, pid, row := claudeRowFixture(t)
	target := branchTarget(t, database, pid, 0, "")
	parent := insertHookRow(t, database, pid, "claude")
	setBriefSessionTarget(t, database, parent, target)
	require.NoError(t, database.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: target, ArmedAt: time.Now(), ArmedBy: "cli"}))
	_, err := database.Exec(`UPDATE terminal_sessions SET parent_session_id = ? WHERE id = ?`, parent, row)
	require.NoError(t, err)

	out, _ := runBriefHook(t, pid, "")
	require.Contains(t, out, watchmanBriefLine)

	n, err := database.BindArmedChildren(context.Background())
	require.NoError(t, err)
	require.Equal(t, 1, n)
	out, _ = runBriefHook(t, pid, "")
	require.Contains(t, out, watchmanBriefLine)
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

// A folder whose git cannot name the default branch keeps main and master, and
// the hook says so on stderr without git's own text.
func TestBriefWatchmanLine_UnreadDefaultBranchIsLogged(t *testing.T) {
	repo := gitBranchRepo(t)
	database, pid, row := claudeRowFixture(t)
	_, err := database.Exec(`UPDATE terminal_sessions SET folder_path = ? WHERE id = ?`, repo, row)
	require.NoError(t, err)
	armBriefSession(t, database, row)
	setBriefSessionTarget(t, database, row, branchTarget(t, database, pid, branchTarget(t, database, pid, 0, "feature/acme"), "wt/task"))
	require.NoError(t, os.WriteFile(filepath.Join(repo, ".git", "config"), []byte("[canary\n"), 0o600))

	out, errOut := runBriefHook(t, pid, "")
	require.Contains(t, out, mergeClaimLine("feature/acme"))
	require.Contains(t, errOut, fmt.Sprintf("watchtower: workbench %d brief: merge claim: default branch: other\n", pid))
	require.NotContains(t, errOut, "bad config") // git's own words for it
}

// The claim names the branch the merge goes to: a parent's branch in another
// repository is not one this session's work can be merged into.
func TestBriefWatchmanLine_UmbrellaOfAnotherRepositoryIsNotClaimed(t *testing.T) {
	home, other := gitBranchRepo(t), gitBranchRepo(t)
	database, pid, row := claudeRowFixture(t)
	_, err := database.Exec(`UPDATE projects SET folder_path = ? WHERE id = ?`, home, pid)
	require.NoError(t, err)
	armBriefSession(t, database, row)
	setBriefSessionTarget(t, database, row, branchTarget(t, database, pid, branchTarget(t, database, pid, 0, "feature/acme"), "wt/task"))
	for folder, claimed := range map[string]bool{home: true, other: false} {
		_, err = database.Exec(`UPDATE terminal_sessions SET folder_path = ? WHERE id = ?`, folder, row)
		require.NoError(t, err)
		out, _ := runBriefHook(t, pid, "")
		require.Contains(t, out, watchmanBriefLine)
		require.Equal(t, claimed, strings.Contains(out, mergeClaimLine("feature/acme")), "the session's folder is the umbrella's: %v", claimed)
	}
}

// briefGoalTarget puts row on a task under a workbench goal and returns the
// goal's id (spec 2026-12-29 §1.4).
func briefGoalTarget(t *testing.T, database *db.DB, pid, row int64, withGoal bool) int64 {
	t.Helper()
	insert := func(parent any) int64 {
		res, err := database.Exec(`INSERT INTO targets (text, period_start, period_end, project_id, parent_id)
			VALUES ('acme', '2026-12-29', '2026-12-29', ?, ?)`, pid, parent)
		require.NoError(t, err)
		id, err := res.LastInsertId()
		require.NoError(t, err)
		return id
	}
	root := insert(nil)
	_, err := database.Exec(`UPDATE terminal_sessions SET target_id = ? WHERE id = ?`, insert(root), row)
	require.NoError(t, err)
	if withGoal {
		_, err = database.Exec(`INSERT INTO watchman_goals (target_id, goal, updated_at, updated_by)
			VALUES (?, 'Ship it', '2026-12-29T09:00:00Z', 'owner_ui')`, root)
		require.NoError(t, err)
	}
	return root
}

func TestProj12_BriefCarriesWatchmanLineNamingTheGoal(t *testing.T) {
	database, pid, row := claudeRowFixture(t)
	goal := briefGoalTarget(t, database, pid, row, true)
	armBriefSession(t, database, row)

	out, _ := runBriefHook(t, pid, "")

	require.Contains(t, out, fmt.Sprintf("The owner handed this session to Watchman with goal #%d; asks are answered by his twin; "+
		"do not wait, keep working. Create this goal's tasks under #%d. "+
		"Break the goal into tasks under #%d (create_targets) and set their statuses as you work. "+
		"Reply in your next turn with: what done means, the tasks left, what blocks you. "+
		"Create a target under target #%d for every task that is not on the board.", goal, goal, goal, goal))
	require.NotContains(t, out, watchmanBriefLine)
}

func TestProj12_BriefWatchmanLineWithoutAGoalStaysAsItWas(t *testing.T) {
	database, pid, row := claudeRowFixture(t)
	briefGoalTarget(t, database, pid, row, false)
	armBriefSession(t, database, row)

	out, _ := runBriefHook(t, pid, "")

	require.Contains(t, out, watchmanBriefLine)
}

func TestProj12_BriefWatchmanGoalReadErrorKeepsTheLine(t *testing.T) {
	database, pid, row := claudeRowFixture(t)
	briefGoalTarget(t, database, pid, row, true)
	armBriefSession(t, database, row)
	_, err := database.Exec(`ALTER TABLE watchman_goals RENAME TO watchman_goals_gone`)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = database.Exec(`ALTER TABLE watchman_goals_gone RENAME TO watchman_goals`) })

	var stderr strings.Builder
	out := loadWorkbenchBrief(pid, &stderr, "claude", "")

	require.Contains(t, out, watchmanBriefLine)
	require.Contains(t, out, "Board rules:", "the rest of the brief prints")
	require.Contains(t, stderr.String(), "brief: watchman goal:")
}

// A reached goal is no longer judged, so the line does not name it.
func TestBriefWatchmanLine_ReachedGoalGetsTheGenericLine(t *testing.T) {
	database, pid, row := claudeRowFixture(t)
	goal := briefGoalTarget(t, database, pid, row, true)
	armBriefSession(t, database, row)
	_, err := database.Exec(`UPDATE watchman_goals SET reached_at = '2026-12-29T10:00:00Z' WHERE target_id = ?`, goal)
	require.NoError(t, err)

	require.Equal(t, watchmanBriefLine, briefWatchmanLine(context.Background(), database, pid, row, "claude", io.Discard))
}

// The hand-over's message and the brief of the session's next run say the
// same: a session with no live run gets only the brief.
func TestBriefWatchmanLine_SaysWhatTheHandOverMessageSays(t *testing.T) {
	database, pid, row := claudeRowFixture(t)
	merge := "all"
	res, err := watchmangoal.HandOver(context.Background(), watchmangoal.Deps{
		DB:         database,
		ArmedRoots: func(context.Context) (map[string]bool, error) { return nil, nil },
		Sync:       func(context.Context, map[string]bool) watchmangoal.SyncResult { return watchmangoal.SyncResult{} },
	}, watchmangoal.HandOverRequest{SessionID: row, Goal: "Ship it", Criteria: []string{"a"}, Origin: "owner_ui",
		AutoMerge: &merge, Reviews: map[string]string{"design": "me", "spec": "me", "plan": "me"}})
	require.NoError(t, err)
	require.True(t, res.Told)

	var message string
	require.NoError(t, database.QueryRow(`SELECT text FROM session_messages WHERE to_session_id = ?`, row).Scan(&message))
	require.Equal(t, message, "Watchman: "+briefWatchmanLine(context.Background(), database, pid, row, "claude", io.Discard))
}
