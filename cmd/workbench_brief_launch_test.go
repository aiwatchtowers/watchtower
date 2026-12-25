package cmd

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/harness/opencode"
	"watchtower/internal/kb"
	"watchtower/internal/sessionhost"
	"watchtower/internal/sessionstart"
)

// launchBriefFile is the brief `launch-args --row` left for row.
func launchBriefFile(t *testing.T, workspace string, row int64) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(workspace, "sessions", strconv.FormatInt(row, 10), string(opencode.ID), "workbench-brief.md"))
	require.NoError(t, err)
	return string(b)
}

// addBriefTargets puts todo targets on workbench wb's board.
func addBriefTargets(t *testing.T, database *db.DB, wb int64, titles ...string) {
	t.Helper()
	var in []db.WorkbenchTargetInput
	for _, title := range titles {
		in = append(in, db.WorkbenchTargetInput{Title: title})
	}
	require.NoError(t, database.WithTx(func(tx *sql.Tx) error {
		_, err := database.CreateWorkbenchTargetsTx(tx, wb, db.ActorAgent, in)
		return err
	}))
}

// An agent without a SessionStart hook gets the brief Claude's hook prints,
// behind the line that says it is a snapshot: the owner's instructions, the
// board, new comments and the session's own answered asks. The session is the
// launched row, not the one this process runs in. A relaunch refreshes it, and
// a brief that cannot be built replaces it with the hook's one line while the
// session still starts.
func TestLaunchArgs_WritesTheBrief(t *testing.T) {
	database, ws, row, args := preparedLaunchRow(t, string(opencode.ID))
	args = append(args, "--row", strconv.FormatInt(row, 10))
	r, err := database.GetTerminalSession(row)
	require.NoError(t, err)
	wb := r.WorkbenchID.Int64
	t.Setenv(terminalSessionEnv, "999999") // the launcher's own session
	launch := func() string {
		t.Helper()
		out, code := runLaunchArgs(t, args...)
		require.Equal(t, 0, code, out)
		return launchBriefFile(t, ws, row)
	}
	setSessionTexts(t, database, wb, "Talk like a pirate.", "")
	first := launch()
	lines := strings.Split(first, "\n")
	assert.Equal(t, launchBriefHead, strings.Join(lines[:2], "\n"))
	assert.Contains(t, lines[0], "snapshot")
	assert.Contains(t, lines[0], "workbench_board")
	// That tool answers with instructions for editing them, not for work.
	assert.NotContains(t, first, "get_agent_instructions")
	assert.Contains(t, first, "Talk like a pirate.")
	assert.Contains(t, first, "workbench cleanup --session "+strconv.FormatInt(row, 10), "the launched row's own line")

	// The same text the hook prints inside that session.
	t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
	assert.Equal(t, launchBriefHead+"\n"+loadWorkbenchBrief(wb, io.Discard, string(opencode.ID), "startup")+"\n", first)

	addBriefTargets(t, database, wb, "A newer target")
	assert.NotContains(t, first, "A newer target")
	assert.Contains(t, launch(), "A newer target", "a relaunch refreshes the brief")

	p, err := database.GetWorkbench(wb)
	require.NoError(t, err)
	require.NoError(t, os.Remove(p.FolderPath))
	assert.Equal(t, launchBriefHead+"\n"+loadWorkbenchBrief(wb, io.Discard, string(opencode.ID), "")+"\n", launch())
	assert.Contains(t, launchBriefFile(t, ws, row), "is missing (moved or deleted?)")
	assert.NotContains(t, launchBriefFile(t, ws, row), "A newer target", "an earlier brief never stays")
}

// The wiring of a start in Go, and its brief where nothing can be read: one
// line, never an error, and no more than the brief's own bound otherwise.
func TestLaunchBrief_Unavailable(t *testing.T) {
	database := writeActionsConfig(t)
	cfg, err := config.Load(flagConfig)
	require.NoError(t, err)
	d := sessionStartDeps(cfg, database)
	require.NotNil(t, d.Brief)
	brief := func(ctx context.Context, wb int64) string {
		rest, ok := strings.CutPrefix(d.Brief(ctx, database, sessionstart.BriefRequest{Workbench: wb, Row: 1, Agent: string(opencode.ID)})(), launchBriefHead+"\n")
		assert.True(t, ok)
		return rest
	}
	assert.Equal(t, "Watchtower: workbench 77 no longer exists.", brief(t.Context(), 77))

	wb, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	titles := make([]string, 200)
	for i := range titles {
		titles[i] = "Target " + strconv.Itoa(i) + strings.Repeat(" long", 30)
	}
	addBriefTargets(t, database, wb, titles...)
	full := brief(t.Context(), wb)
	assert.Contains(t, full, "more targets")
	assert.LessOrEqual(t, utf8.RuneCountInString(full), briefMaxChars)

	// Another process holds the write lock: the brief only reads.
	other, err := db.OpenExistingRW(cfg.DBPath(), time.Second)
	require.NoError(t, err)
	defer other.Close()
	tx, err := other.Begin()
	require.NoError(t, err)
	assert.Contains(t, brief(t.Context(), wb), "more targets")
	require.NoError(t, tx.Rollback())

	require.NoError(t, database.Close())
	got := brief(t.Context(), wb)
	assert.Contains(t, got, "Watchtower: workbench "+strconv.FormatInt(wb, 10)+" is unavailable: ")
	assert.NotContains(t, got, "\n")
}

// The file keeps no text of a synced source: the hook's brief names a recent
// issue, the file says where to look for one.
func TestLaunchArgs_BriefFileHoldsNoSyncedText(t *testing.T) {
	database, ws, row, args := preparedLaunchRow(t, string(opencode.ID))
	r, err := database.GetTerminalSession(row)
	require.NoError(t, err)
	wb := r.WorkbenchID.Int64
	seedRecentIssue(t, database, wb, "PROJ-1", "Confidential outage")

	assert.Contains(t, loadWorkbenchBrief(wb, io.Discard, "claude", "startup"), "PROJ-1 Confidential outage")
	out, code := runLaunchArgs(t, append(args, "--row", strconv.FormatInt(row, 10))...)
	require.Equal(t, 0, code, out)
	file := launchBriefFile(t, ws, row)
	assert.NotContains(t, file, "Confidential outage")
	assert.NotContains(t, file, "PROJ-1")
	assert.NotContains(t, file, "Recent in workbench sources")
	assert.Contains(t, file, "is not included: use search_knowledge")
}

// The folder rules are those of the folder the session was placed in after the
// slow parts were read: a worktree has its own workflow.md.
func TestLaunchBrief_TheRulesAreOfThePlacedFolder(t *testing.T) {
	database, wb, row := claudeRowFixture(t)
	cfg, err := config.Load(flagConfig)
	require.NoError(t, err)
	p, err := database.GetWorkbench(wb)
	require.NoError(t, err)
	placed := t.TempDir()
	for dir, rule := range map[string]string{p.FolderPath: "Rule of the checkout.", placed: "Rule of the worktree."} {
		require.NoError(t, os.MkdirAll(filepath.Join(dir, ".watchtower"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, ".watchtower", "workflow.md"), []byte(rule+"\n"), 0o600))
	}
	finish := launchBrief(cfg)(t.Context(), database, sessionstart.BriefRequest{Workbench: wb, Row: row, Agent: string(opencode.ID)})
	_, err = database.Exec(`UPDATE terminal_sessions SET folder_path = ? WHERE id = ?`, placed, row)
	require.NoError(t, err)
	got := finish()
	assert.Contains(t, got, "Rule of the worktree.")
	assert.NotContains(t, got, "Rule of the checkout.")
}

// A slow part never holds a launch past the budget of the whole brief: it is
// cut, the brief says that the check is partial and keeps the rest.
func TestLaunchBrief_ASlowPartIsCutAtTheBudget(t *testing.T) {
	database, wb, row := claudeRowFixture(t)
	cfg, err := config.Load(flagConfig)
	require.NoError(t, err)
	p, err := database.GetWorkbench(wb)
	require.NoError(t, err)
	require.NoError(t, os.Mkdir(filepath.Join(p.FolderPath, ".git"), 0o755)) // the drift check calls git only in a repository
	briefPost(t, database, wb, "bench", "one")
	addBriefTargets(t, database, wb, "Ship it")
	setSessionTexts(t, database, wb, "Talk like a pirate.", "")

	origContext, origGit := launchBriefContext, briefDriftGit
	t.Cleanup(func() { launchBriefContext, briefDriftGit = origContext, origGit })
	var end context.CancelFunc
	type budgetKey struct{}
	launchBriefContext = func(ctx context.Context) (context.Context, context.CancelFunc) {
		budget, cancel := origContext(ctx)
		until, ok := budget.Deadline()
		assert.True(t, ok)
		assert.LessOrEqual(t, time.Until(until), launchBriefBudget)
		end = cancel
		return context.WithValue(budget, budgetKey{}, true), cancel
	}
	calls := 0
	briefDriftGit = func(ctx context.Context, _ string, _ []byte, _ string, _ ...string) ([]byte, int, error) {
		calls++
		// The drift check has a limit of its own too: that git is cut by the
		// budget shows only in whose context it gets.
		assert.Equal(t, true, ctx.Value(budgetKey{}))
		end() // the budget runs out while git works
		<-ctx.Done()
		return nil, -1, ctx.Err()
	}
	got := launchBrief(cfg)(t.Context(), database, sessionstart.BriefRequest{Workbench: wb, Row: row, Agent: string(opencode.ID)})()
	assert.Positive(t, calls)
	assert.Contains(t, got, "the drift check ran out of time, so only part of the board was checked")
	assert.Contains(t, got, "Unread in channels: bench 1", "read before the slow part")
	assert.Contains(t, got, "Ship it")
	assert.Contains(t, got, "Talk like a pirate.")
}

// launch-args for a row the session host runs already (another client
// started it) leaves the brief that session reads; a run that ended, a run of
// another workspace and a host that does not answer do not.
func TestLaunchArgs_KeepsTheBriefOfARunningSession(t *testing.T) {
	database, ws, row, args := preparedLaunchRow(t, string(opencode.ID))
	args = append(args, "--row", strconv.FormatInt(row, 10))
	r, err := database.GetTerminalSession(row)
	require.NoError(t, err)
	launch := func() string {
		t.Helper()
		out, code := runLaunchArgs(t, args...)
		require.Equal(t, 0, code, out)
		return launchBriefFile(t, ws, row)
	}
	first := launch()
	scope := sessionhost.Scope(filepath.Join(ws, "watchtower.db"))
	other := sessionhost.SessionInfo{Row: row, Scope: "another"}

	addBriefTargets(t, database, r.WorkbenchID.Int64, "A newer target")
	listingHost(t, other, sessionhost.SessionInfo{Row: row, Scope: scope})
	assert.Equal(t, first, launch())
	listingHost(t, other, sessionhost.SessionInfo{Row: row, Scope: scope, Exited: true})
	assert.Contains(t, launch(), "A newer target")
}

// A database that cannot be read (here damaged; the same for one whose key is
// locked) refuses the launch at the row, before the brief: nothing is written,
// not even a one-line brief.
func TestLaunchArgs_UnreadableDatabaseWritesNoBrief(t *testing.T) {
	database, ws, row, args := preparedLaunchRow(t, string(opencode.ID))
	require.NoError(t, database.Close())
	require.NoError(t, os.WriteFile(filepath.Join(ws, "watchtower.db"), []byte(strings.Repeat("not a database ", 512)), 0o600))
	out, code := runLaunchArgs(t, append(args, "--row", strconv.FormatInt(row, 10))...)
	assert.Equal(t, 1, code)
	assert.JSONEq(t, `{"error":"prepare_failed"}`, out)
	assert.NoDirExists(t, filepath.Join(ws, "sessions"))
}

// listingHost is a session host that answers List with runs, for one test.
func listingHost(t *testing.T, runs ...sessionhost.SessionInfo) {
	t.Helper()
	prev := dialSessionHost
	t.Cleanup(func() { dialSessionHost = prev })
	dialSessionHost = func(ctx context.Context, _ string) (*sessionhost.Client, error) {
		client, host := net.Pipe()
		done := make(chan struct{})
		go func() {
			defer close(done)
			defer func() { _ = host.Close() }()
			if !answerHello(host) {
				return
			}
			if ft, _, err := sessionhost.ReadFrame(host); err != nil || ft != sessionhost.List {
				return
			}
			if b, err := json.Marshal(sessionhost.ListResp{Sessions: runs}); err == nil {
				_ = sessionhost.WriteFrame(host, sessionhost.Listed, b)
			}
		}()
		t.Cleanup(func() { _ = client.Close(); <-done })
		return sessionhost.NewClient(ctx, client)
	}
}

// seedRecentIssue puts an issue updated an hour ago in a Jira source of
// workbench wb and in the knowledge index.
func seedRecentIssue(t *testing.T, database *db.DB, wb int64, key, summary string) {
	t.Helper()
	_, err := database.AddWorkbenchSource(db.WorkbenchSource{WorkbenchID: wb, Kind: "jira_project", Ref: "PROJ"})
	require.NoError(t, err)
	at := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	require.NoError(t, database.UpsertJiraIssue(db.JiraIssue{AccountID: db.SeedTestJiraAccount(t, database), ID: key, Key: key, ProjectKey: "PROJ",
		Summary: summary, Status: "Open", StatusCategory: "new", CreatedAt: at, UpdatedAt: at, SyncedAt: at}))
	_, err = kb.Run(context.Background(), database, kb.Options{})
	require.NoError(t, err)
}
