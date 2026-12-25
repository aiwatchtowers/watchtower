package cmd

import (
	"context"
	"database/sql"
	"io"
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
	assert.Equal(t, launchBriefSnapshot, lines[0])
	assert.Contains(t, lines[0], "snapshot")
	assert.Contains(t, lines[0], "workbench_board")
	assert.Contains(t, first, "Talk like a pirate.")
	assert.Contains(t, first, "workbench cleanup --session "+strconv.FormatInt(row, 10), "the launched row's own line")

	// The same text the hook prints inside that session.
	t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
	assert.Equal(t, launchBriefSnapshot+"\n"+loadWorkbenchBrief(wb, io.Discard, string(opencode.ID), "startup")+"\n", first)

	addBriefTargets(t, database, wb, "A newer target")
	assert.NotContains(t, first, "A newer target")
	assert.Contains(t, launch(), "A newer target", "a relaunch refreshes the brief")

	p, err := database.GetWorkbench(wb)
	require.NoError(t, err)
	require.NoError(t, os.Remove(p.FolderPath))
	assert.Equal(t, launchBriefSnapshot+"\n"+loadWorkbenchBrief(wb, io.Discard, string(opencode.ID), "")+"\n", launch())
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
		first, rest, _ := strings.Cut(d.Brief(ctx, database, sessionstart.BriefRequest{Workbench: wb, Row: 1, Agent: string(opencode.ID)}), "\n")
		assert.Equal(t, launchBriefSnapshot, first)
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
