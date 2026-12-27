package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/coach"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/harness"
	"watchtower/internal/harness/opencode/opencodetest"
	"watchtower/internal/instructions"
	"watchtower/internal/sessionfeed"
)

const (
	envVersionCall = "--version"
	envExportCall  = "session export ses_0000 --standalone"
	envExport      = `{"info":{"id":"ses_0000"},"messages":[
		{"id":"msg_1","type":"user","time":{"created":1797275000000},"text":"keep it short","files":[],"agents":[]}]}`
)

// opencodeDaemon is a daemon whose config names bin as OpenCode's CLI, with
// one OpenCode session whose event log is not there: only the CLI has its
// chat. No other harness's home is read.
func opencodeDaemon(t *testing.T, bin string) (*Daemon, db.RecentWorkbenchSession) {
	t.Helper()
	d, _ := coachDaemon(t)
	t.Setenv("SHELL", "/bin/sh")
	d.config.Agents = map[string]config.AgentConfig{"opencode": {Path: bin}}
	ws := t.TempDir()
	database, err := db.Open(filepath.Join(ws, "acme.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = database.Close() })
	d.SetDB(database)
	wb, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	id, err := database.CreateTerminalSession(t.Context(), db.NewTerminalSession{
		WorkbenchID: wb, Kind: "opencode", Title: "s", FolderPath: t.TempDir(), AgentSessionID: "ses_0000"})
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Join(ws, "sessions", strconv.FormatInt(id, 10), "opencode"), 0o700))
	rows, err := database.ListWorkbenchTerminalSessionsSince(time.Time{})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	return d, rows[0]
}

// The daemon's readers of the owner's lines ask the CLI the config names.
func TestDaemonFeedReadersUseTheConfiguredCLI(t *testing.T) {
	script := opencodetest.Script{envVersionCall: {Stdout: "2.0.1\n"}, envExportCall: {Stdout: envExport}}
	t.Run("Watchman", func(t *testing.T) {
		bin := opencodetest.FakeBinary(t, script)
		d, row := opencodeDaemon(t, bin)
		entries, err := watchmanFeedReader(t.Context(), d)(row)
		require.NoError(t, err)
		require.Len(t, entries, 1)
		assert.Equal(t, "keep it short", entries[0].Text)
		assert.Contains(t, opencodetest.Calls(t, bin), envExportCall)
	})
	t.Run("the coach", func(t *testing.T) {
		bin := opencodetest.FakeBinary(t, script)
		d, _ := opencodeDaemon(t, bin)
		stubCoach(t, nil)
		var lines []string
		runCoachProposer = func(_ context.Context, _ *coach.Proposer, in coach.Inputs) (int, *digest.Usage, error) {
			for _, s := range in.Signals {
				if s.Kind == coach.KindOwnerLine {
					lines = append(lines, s.Text)
				}
			}
			return 0, nil, nil
		}
		d.phaseCoach(t.Context())
		assert.Equal(t, []string{"keep it short"}, lines)
	})
	t.Run("a chat the CLI does not give is partial", func(t *testing.T) {
		bin := opencodetest.FakeBinary(t, opencodetest.Script{envVersionCall: {Stdout: "2.0.1\n"}, envExportCall: {Exit: 1}})
		d, row := opencodeDaemon(t, bin)
		entries, err := watchmanFeedReader(t.Context(), d)(row)
		require.ErrorIs(t, err, instructions.ErrPartialFeed)
		require.Len(t, entries, 1, "the notice")
		assert.Equal(t, sessionfeed.KindEvent, entries[0].Kind)
	})
	t.Run("a config of the seam's own stays", func(t *testing.T) {
		d, _, _ := newBackfillDaemon(t)
		own := &config.Config{}
		old := coachSessionEnv
		coachSessionEnv = func() harness.Env { return harness.Env{Config: own} }
		t.Cleanup(func() { coachSessionEnv = old })
		assert.Same(t, own, d.sessionEnv().Config)
	})
}
