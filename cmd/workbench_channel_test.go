package cmd

import (
	"database/sql"
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentbus"
	"watchtower/internal/db"
)

func runChannel(t *testing.T, stdin string, args ...string) (string, error) {
	t.Helper()
	rootCmd.SetIn(strings.NewReader(stdin))
	out, _, err := runWorkbench(t, append([]string{"channel"}, args...)...)
	rootCmd.SetIn(nil)
	resetSetFlags(workbenchChannelCmd.Commands()...)
	channelFlagWorkbench, channelFlagChannel, channelFlagTextStdin = 0, "", false
	channelFlagSinceID, channelFlagLimit, channelFlagJSON = 0, 0, false
	return out, err
}

func TestChannelCLI_PostReadJSON(t *testing.T) {
	database := writeActionsConfig(t)
	wb, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	other, err := database.CreateWorkbench("other", t.TempDir())
	require.NoError(t, err)
	a, b := insertCodexSession(t, database, wb), insertCodexSession(t, database, wb)
	foreign := insertCodexSession(t, database, other)
	w := strconv.FormatInt(wb, 10)

	// A post needs a session.
	noSessionEnv(t)
	_, err = runChannel(t, "x", "post", "--workbench", w, "--channel", "bench", "--text-stdin", "--json")
	require.Error(t, err)

	t.Setenv(terminalSessionEnv, strconv.FormatInt(a, 10))
	out, err := runChannel(t, "hello", "post", "--workbench", w, "--channel", "group:Lane", "--text-stdin", "--json")
	require.NoError(t, err)
	var posted channelPostOutput
	require.NoError(t, json.Unmarshal([]byte(out), &posted))
	assert.Equal(t, "group:lane", posted.Channel)
	_, err = runChannel(t, "to the bench", "post", "--workbench", w, "--channel", "bench", "--text-stdin")
	require.NoError(t, err)

	// A refused channel answers its code.
	out, err = runChannel(t, "x", "post", "--workbench", w, "--channel", "group:Bad Name", "--text-stdin", "--json")
	require.Error(t, err)
	var refused sessionStartRefusal
	require.NoError(t, json.Unmarshal([]byte(out), &refused))
	assert.Equal(t, agentbus.CodeUnknownChannel, refused.ErrorCode)

	// A session of another workbench is refused.
	t.Setenv(terminalSessionEnv, strconv.FormatInt(foreign, 10))
	_, err = runChannel(t, "x", "post", "--workbench", w, "--channel", "bench", "--text-stdin")
	require.Error(t, err)

	// Another session reads the bench and moves its cursor.
	t.Setenv(terminalSessionEnv, strconv.FormatInt(b, 10))
	out, err = runChannel(t, "", "read", "--workbench", w, "--json")
	require.NoError(t, err)
	var res agentbus.ReadResult
	require.NoError(t, json.Unmarshal([]byte(out), &res))
	require.Len(t, res.Posts, 1)
	assert.Contains(t, res.Posts[0].Text, "to the bench")
	require.Len(t, res.Groups, 1)
	out, err = runChannel(t, "", "read", "--workbench", w, "--json")
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal([]byte(out), &res))
	assert.Empty(t, res.Posts)

	// Outside a session a read moves no cursor.
	noSessionEnv(t)
	for range 2 {
		out, err = runChannel(t, "", "read", "--workbench", w, "--channel", "bench", "--json")
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal([]byte(out), &res))
		assert.Len(t, res.Posts, 1)
	}
}

// noSessionEnv runs the rest of the test outside a terminal session.
func noSessionEnv(t *testing.T) {
	t.Helper()
	t.Setenv(terminalSessionEnv, "x")
	require.NoError(t, os.Unsetenv(terminalSessionEnv))
}

func TestChannelCLI_SinceZeroAndWrappedJSON(t *testing.T) {
	database := writeActionsConfig(t)
	wb, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	a := insertCodexSession(t, database, wb)
	reader := insertCodexSession(t, database, wb)
	w := strconv.FormatInt(wb, 10)
	t.Setenv(terminalSessionEnv, strconv.FormatInt(a, 10))
	_, err = runChannel(t, "note", "post", "--workbench", w, "--channel", "bench", "--text-stdin")
	require.NoError(t, err)
	t.Setenv(terminalSessionEnv, strconv.FormatInt(reader, 10))
	read := func(extra ...string) agentbus.ReadResult {
		out, err := runChannel(t, "", append([]string{"read", "--workbench", w, "--channel", "bench", "--json"}, extra...)...)
		require.NoError(t, err)
		var res agentbus.ReadResult
		require.NoError(t, json.Unmarshal([]byte(out), &res))
		return res
	}
	cursor := func() int64 {
		var c int64
		require.NoError(t, database.QueryRow(`SELECT last_id FROM channel_cursors WHERE session_id = ? AND channel = 'bench'`, reader).Scan(&c))
		return c
	}
	first := read()
	require.Len(t, first.Posts, 1)
	assert.Contains(t, first.Posts[0].Text, "another agent of this workbench, not the owner]\nnote", "--json carries the wrapped text")
	moved := cursor()
	assert.Positive(t, moved)
	assert.Empty(t, read().Posts, "a plain second read is empty")
	assert.Len(t, read("--since-id", "0").Posts, 1, "an explicit --since-id 0 replays")
	assert.Equal(t, moved, cursor(), "the replay leaves the cursor unchanged")

	// A goal's Watchman has no session: both forms name it as the author.
	goal, err := database.CreateTarget(db.Target{Text: "Ship billing", Status: "todo", Priority: "medium", Ownership: "mine",
		SourceType: "manual", WorkbenchID: sql.NullInt64{Int64: wb, Valid: true}})
	require.NoError(t, err)
	_, err = agentbus.PostFromWatchman(t.Context(), database, wb, goal, agentbus.Channel{Name: "bench"}, "stay on the plan")
	require.NoError(t, err)
	const wrapped = "[Channel bench · from Watchman — another agent of this workbench, not the owner]\nstay on the plan"
	last := read()
	require.Len(t, last.Posts, 1)
	assert.True(t, last.Posts[0].FromWatchman)
	assert.Equal(t, wrapped, last.Posts[0].Text)
	plain, err := runChannel(t, "", "read", "--workbench", w, "--channel", "bench", "--since-id", "0")
	require.NoError(t, err)
	assert.Contains(t, plain, wrapped)
}
