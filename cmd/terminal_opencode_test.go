package cmd

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/harness"
)

const openCodeOwnerLine = `{"id":"evt_1","created":1797275014000,"type":"session.inbox.enqueued","durable":{"aggregateID":"ses_0000","seq":16,"version":1},"data":{"sessionID":"ses_0000","inboxID":"msg_1","item":{"type":"user","payload":{"text":"fix the login redirect","files":[],"agents":[]},"delivery":"steer"}}}` + "\n"

// openCodeTitleRow is an OpenCode session row and the path of its event log,
// which is not there yet.
func openCodeTitleRow(t *testing.T, titleSource string) (d *db.DB, id int64, log string) {
	t.Helper()
	dbPath := filepath.Join(os.Getenv("HOME"), ".local", "share", "watchtower", "test-ws", "watchtower.db")
	d, err := db.Open(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	res, err := d.Exec(`INSERT INTO terminal_sessions (kind, title, title_source, folder_path, agent_session_id)
		VALUES ('opencode', 'Session', ?, '/tmp/acme', 'ses_0000')`, titleSource)
	require.NoError(t, err)
	id, err = res.LastInsertId()
	require.NoError(t, err)
	log = filepath.Join(harness.SessionDir(dbPath, id), "opencode", "events.jsonl")
	require.NoError(t, os.MkdirAll(filepath.Dir(log), 0o700))
	return d, id, log
}

// An OpenCode session is named from the owner's words in the plugin's log.
// One that has none yet (the host closed first, a half-written line) makes no
// call and gives no error, and the next ask after the line is whole names it.
func TestTerminalTitle_OpenCodeFromTheEventLog(t *testing.T) {
	defer setupWatchTestEnv(t)()
	gen := &chatTitleMockGen{reply: "Fix login redirect"}
	stubTerminalTitleGenerator(t, gen)
	d, id, log := openCodeTitleRow(t, "auto")

	for _, content := range []string{"", openCodeOwnerLine[:200]} {
		if content != "" {
			require.NoError(t, os.WriteFile(log, []byte(content), 0o600))
		}
		out, err := runTerminalTitleCmd(t, id)
		require.NoError(t, err)
		assert.Equal(t, false, out["written"])
		assert.Zero(t, gen.calls)
	}

	require.NoError(t, os.WriteFile(log, []byte(openCodeOwnerLine), 0o600))
	out, err := runTerminalTitleCmd(t, id)
	require.NoError(t, err)
	assert.Equal(t, "Fix login redirect", out["title"])
	assert.Equal(t, true, out["written"])
	assert.Equal(t, "fix the login redirect", gen.lastMsg)
	s, err := d.GetTerminalSession(id)
	require.NoError(t, err)
	assert.Equal(t, "ai", s.TitleSource)

	// Named once: a later ask, after a restart too, makes no second call.
	_, err = runTerminalTitleCmd(t, id)
	require.NoError(t, err)
	assert.Equal(t, 1, gen.calls)
}

// The first prompt of a session another session or an automation started is
// not the owner's: no call, and the owner's own prompt names it later.
func TestTerminalTitle_OpenCodeStartedByAnotherSession(t *testing.T) {
	for _, column := range []string{"parent_session_id", "automation_run_id"} {
		t.Run(column, func(t *testing.T) {
			defer setupWatchTestEnv(t)()
			gen := &chatTitleMockGen{reply: "Write docs page"}
			stubTerminalTitleGenerator(t, gen)
			d, id, log := openCodeTitleRow(t, "auto")
			// The starter's own row does not matter here, only the link.
			_, err := d.Exec(`PRAGMA foreign_keys = OFF; UPDATE terminal_sessions SET `+column+` = 99 WHERE id = ?`, id)
			require.NoError(t, err)

			require.NoError(t, os.WriteFile(log, []byte(openCodeOwnerLine), 0o600))
			out, err := runTerminalTitleCmd(t, id)
			require.NoError(t, err)
			assert.Equal(t, false, out["written"])
			assert.Zero(t, gen.calls)

			owner := strings.NewReplacer("msg_1", "msg_2", `"seq":16`, `"seq":17`, "fix the login redirect", "write the docs page").Replace(openCodeOwnerLine)
			require.NoError(t, os.WriteFile(log, []byte(openCodeOwnerLine+owner), 0o600))
			_, err = runTerminalTitleCmd(t, id)
			require.NoError(t, err)
			assert.Equal(t, "write the docs page", gen.lastMsg)
		})
	}
}

// The owner's name for the session wins, whether it is there before the ask
// or comes while the model answers.
func TestTerminalTitle_OpenCodeOwnerRenameWins(t *testing.T) {
	defer setupWatchTestEnv(t)()
	gen := &chatTitleMockGen{reply: "Fix login redirect"}
	stubTerminalTitleGenerator(t, gen)
	d, named, log := openCodeTitleRow(t, "user")
	require.NoError(t, os.WriteFile(log, []byte(openCodeOwnerLine), 0o600))
	_, err := runTerminalTitleCmd(t, named)
	require.NoError(t, err)
	assert.Zero(t, gen.calls)

	_, racing, log := openCodeTitleRow(t, "auto")
	require.NoError(t, os.WriteFile(log, []byte(openCodeOwnerLine), 0o600))
	stubTerminalTitleGenerator(t, renamingGen{chatTitleMockGen: gen, rename: func() {
		_, err := d.Exec(`UPDATE terminal_sessions SET title = 'Mine', title_source = 'user' WHERE id = ?`, racing)
		require.NoError(t, err)
	}})
	out, err := runTerminalTitleCmd(t, racing)
	require.NoError(t, err)
	assert.Equal(t, false, out["written"])
	s, err := d.GetTerminalSession(racing)
	require.NoError(t, err)
	assert.Equal(t, "Mine", s.Title)
	assert.Equal(t, "user", s.TitleSource)
}

// renamingGen renames the row while the model answers.
type renamingGen struct {
	*chatTitleMockGen
	rename func()
}

func (g renamingGen) Generate(ctx context.Context, system, user, model string) (string, *digest.Usage, string, error) {
	g.rename()
	return g.chatTitleMockGen.Generate(ctx, system, user, model)
}
