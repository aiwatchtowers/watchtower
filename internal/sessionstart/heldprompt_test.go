package sessionstart

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/harness/opencode/opencodetest"
	"watchtower/internal/hub/actions/handlers"
	"watchtower/internal/sessionhost"
	"watchtower/internal/workbenchfolders"
)

func (w *world) armTarget(id int64) {
	w.t.Helper()
	_, err := w.db.ArmWatchman(db.WatchmanArming{Scope: "target", RefID: id, ArmedAt: time.Now(), ArmedBy: "cli"})
	require.NoError(w.t, err)
}

func (w *world) heldPrompt(row int64) string {
	w.t.Helper()
	r, err := w.db.PluginRunOf(row)
	require.NoError(w.t, err)
	return r.HeldPrompt
}

// A launch an arming covers keeps the first prompt on the row; one outside an
// arming passes it. One that cannot be stored starts nothing.
func TestLaunch_CoveredPromptWaits(t *testing.T) {
	opencodetest.Guarded(t)
	start := func(t *testing.T, w *world, d Deps, armed bool) (row, tid int64, err error) {
		tid = w.target("Ship it")
		if armed {
			w.armTarget(tid)
		}
		res, err := Begin(context.Background(), d, handlers.StartRequest{Workbench: w.wb, Target: ptr(tid), Place: "folder"})
		require.NoError(t, err)
		return res.SessionID, tid, Finish(context.Background(), d, res.SessionID, "folder", "", false)
	}
	t.Run("covered", func(t *testing.T) {
		w := newWorld(t)
		row, tid, err := start(t, w, w.preparedDeps(), true)
		require.NoError(t, err)
		w.launched(row)
		assert.Equal(t, "--standalone\n-s\n"+w.row(row).claudeID, w.stubFile("argv", row))
		assert.Equal(t, WorkOnPrompt(tid, false, true), w.heldPrompt(row))
	})
	t.Run("not covered", func(t *testing.T) {
		w := newWorld(t)
		row, tid, err := start(t, w, w.preparedDeps(), false)
		require.NoError(t, err)
		w.launched(row)
		assert.Equal(t, "--standalone\n-s\n"+w.row(row).claudeID+"\n-p\n"+WorkOnPrompt(tid, false, true), w.stubFile("argv", row))
		assert.Empty(t, w.heldPrompt(row))
	})
	t.Run("cannot be stored", func(t *testing.T) {
		w := newWorld(t)
		_, err := w.db.Exec(`CREATE TRIGGER full BEFORE UPDATE OF held_prompt ON terminal_sessions
			BEGIN SELECT RAISE(ABORT, 'disk is full'); END`)
		require.NoError(t, err)
		row, _, err := start(t, w, w.preparedDeps(), true)
		require.ErrorContains(t, err, "disk is full")
		assert.Empty(t, w.list(), "the agent started without its prompt")
		assert.Contains(t, w.row(row).agentError, "disk is full")
	})
}

// A session stopped before its first prompt went in still has it: the next
// run's host types it.
func TestLaunch_HeldPromptAfterRestart(t *testing.T) {
	opencodetest.Guarded(t)
	w := newWorld(t)
	d := w.preparedDeps()
	writeScript(t, filepath.Join(w.stub, "bin", "agent2"), "out='"+w.stub+"'\nrow=\"$"+SessionRowEnv+"\"\n"+
		"printf '%s\\n' \"$@\" > \"$out/argv.$row\"\n"+
		"stty raw -echo\nprintf '\\033[?2004h\\033[?1049h\\033[?25h'\nexec cat >> \"$out/pty.$row\"\n")
	tid := w.target("Ship it")
	w.armTarget(tid)
	res, err := Start(context.Background(), d, handlers.StartRequest{Workbench: w.wb, Target: ptr(tid), Place: "folder"})
	require.NoError(t, err)
	row := res.SessionID
	w.launched(row)
	w.reapAll()
	require.Empty(t, w.pty(row), "typed with no mark")
	require.NoError(t, os.Remove(filepath.Join(w.stub, "pty."+strconv.FormatInt(row, 10))))

	w.setOnRunStarted(w.working)
	_, err = Start(context.Background(), d, handlers.StartRequest{Workbench: w.wb, Target: ptr(tid), OpenExisting: true})
	require.NoError(t, err)
	w.launched(row)
	prompt := WorkOnPrompt(tid, false, true)
	w.waitPTY(row, string(sessionhost.PastePayload(prompt+" "))+"\r")
	assert.Equal(t, prompt, w.heldPrompt(row), "OpenCode's report ends it")
}

// A host from before the plugin watch would type no prompt and stop no silent
// session: what needs it is refused, the rest starts as before.
func TestStart_HostWithoutPluginWatch(t *testing.T) {
	opencodetest.Guarded(t)
	for _, c := range []struct {
		name    string
		setup   func(w *world, row, tid int64)
		ctx     context.Context
		refused bool
		held    bool
	}{
		{name: "a launch under an arming", setup: func(w *world, _, tid int64) { w.armTarget(tid) }, refused: true, held: true},
		{name: "a Watchman start", ctx: WithWatchmanStart(context.Background()), refused: true},
		{name: "a held row outside an arming", setup: func(w *world, row, _ int64) {
			require.NoError(w.t, w.db.HoldPrompt(context.Background(), row, "earlier words"))
		}, refused: true, held: true},
		{name: "any other launch"},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWorldOn(t, func(w *world) sessionhost.Options { return sessionhost.Options{CodexWatch: w.codexWatch} })
			d := w.preparedDeps()
			tid := w.target("Ship it")
			ctx := c.ctx
			if ctx == nil {
				ctx = context.Background()
			}
			res, err := Begin(ctx, d, handlers.StartRequest{Workbench: w.wb, Target: ptr(tid), Place: "folder"})
			require.NoError(t, err)
			if c.setup != nil {
				c.setup(w, res.SessionID, tid)
			}
			err = Finish(ctx, d, res.SessionID, "folder", "", false)
			prompt := WorkOnPrompt(tid, false, true)
			if !c.refused {
				require.NoError(t, err)
				w.launched(res.SessionID)
				assert.Contains(t, w.stubFile("argv", res.SessionID), prompt)
				return
			}
			var refusal *workbenchfolders.Refusal
			require.ErrorAs(t, err, &refusal)
			assert.Equal(t, workbenchfolders.CodeHostOutdated, refusal.Code)
			assert.Equal(t, "Restart Watchtower's terminal host, then start the session.", w.row(res.SessionID).agentError)
			assert.Empty(t, w.list())
			if !c.held {
				prompt = ""
			}
			assert.Equal(t, prompt, w.heldPrompt(res.SessionID), "the next launch sends it")
		})
	}
}
