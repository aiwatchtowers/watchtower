package cmd

import (
	"bytes"
	"database/sql"
	"io"
	"os"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/harness"
)

// breakDB replaces the database file with one that does not open.
func breakDB(t *testing.T, path string) (repair func()) {
	t.Helper()
	saved := path + ".saved"
	require.NoError(t, os.Rename(path, saved))
	require.NoError(t, os.WriteFile(path, bytes.Repeat([]byte("not a database "), 400), 0o600))
	return func() { require.NoError(t, os.Rename(saved, path)) }
}

// PROJ-12: agy started inside another agent's terminal inherits that
// terminal's row id. With the database unreadable its hook cannot tell the row
// is not its own, so what it keeps never holds that row's Return, before the
// catch-up or after it.
func TestProj12_AgyInsideAnotherAgentsTerminalHoldsNothing(t *testing.T) {
	for _, kind := range []string{"claude", "codex", "copilot"} {
		t.Run(kind, func(t *testing.T) {
			now := agyClock(t)
			database, pid, _ := agyRowFixture(t)
			row := insertHookRow(t, database, pid, kind)
			t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
			path, started := dbPathOf(t, database), now()
			require.NoError(t, database.Close())

			repair := breakDB(t, path)
			_, errOut := agyHook(t, agyTool(t, "PreToolUse", agyRoot, 2))
			assert.Contains(t, errOut, "session state not recorded")
			repair()

			database, err := db.Open(path)
			require.NoError(t, err)
			t.Cleanup(func() { _ = database.Close() })
			assert.False(t, agyToolOpen(t, database, row, started), "the marker is another agent's")
			hold, err := sessionToolGate{}.Open(path, row)
			require.NoError(t, err)
			defer hold.Close()
			require.NoError(t, hold.CatchUp())
			assert.False(t, agyToolOpen(t, database, row, started), "caught up")
			require.NoError(t, sessionToolGate{}.Ended(path, row, now()))
			var raw sql.NullString
			require.NoError(t, database.QueryRow(`SELECT agent_open_tools FROM terminal_sessions WHERE id = ?`, row).Scan(&raw))
			assert.False(t, raw.Valid, "never replayed: %q", raw.String)
		})
	}
}

// readCounter is a hook's stdin that says whether anybody read it.
type readCounter struct{ reads int }

func (r *readCounter) Read([]byte) (int, error) { r.reads++; return 0, io.EOF }

// Only an agent whose hooks report tool calls has anything to keep: another's
// hook ends at the unreadable database, its stdin unread, as it always did.
func TestHookWithoutItsRowReadsStdinForReportedToolsOnly(t *testing.T) {
	database, pid, _ := agyRowFixture(t)
	path := dbPathOf(t, database)
	rows := map[string]int64{}
	for _, kind := range []string{"agy", "codex", "copilot"} {
		rows[kind] = insertHookRow(t, database, pid, kind)
	}
	require.NoError(t, database.Close())
	breakDB(t, path)
	for kind, row := range rows {
		t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
		h := moduleOf(t, harness.ID(kind))
		var in readCounter
		var errOut bytes.Buffer
		runCodexSessionStateHook(h, &in, io.Discard, &errOut)
		runCodexStopHook(t.Context(), h, &in, io.Discard, &errOut, false)
		assert.Equal(t, kind == "agy", in.reads > 0, "%s: %d reads", kind, in.reads)
	}
}
