package sessionstart

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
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
	// The start's caller hands the session to Watchman between its row and its
	// launch.
	t.Run("handed over by the start", func(t *testing.T) {
		w := newWorld(t)
		tid := w.target("Ship it")
		ctx := WithHandOver(context.Background(), func(_ context.Context, id int64) error {
			assert.Empty(t, w.list(), "before its agent is launched")
			assert.Equal(t, w.folder, w.row(id).folder, "its place is on the row")
			_, err := w.db.ArmWatchman(db.WatchmanArming{Scope: "session", RefID: id, ArmedAt: time.Now(), ArmedBy: "cli"})
			return err
		})
		res, err := Start(ctx, w.preparedDeps(), handlers.StartRequest{Workbench: w.wb, Target: ptr(tid), Place: "folder"})
		require.NoError(t, err)
		w.launched(res.SessionID)
		assert.Equal(t, "--standalone\n-s\n"+w.row(res.SessionID).claudeID, w.stubFile("argv", res.SessionID))
		assert.Equal(t, WorkOnPrompt(tid, false, true), w.heldPrompt(res.SessionID))
	})
	t.Run("the brief's end follows the hand-over", func(t *testing.T) {
		w := newWorld(t)
		tid := w.target("Ship it")
		said := ""
		ctx := WithHandOver(context.Background(), func(context.Context, int64) error { said = "\nIt is yours."; return nil })
		ctx = WithBriefTail(ctx, func() string { return said })
		res, err := Start(ctx, w.preparedDeps(), handlers.StartRequest{Workbench: w.wb, Target: ptr(tid), Place: "folder", Brief: "Go on."})
		require.NoError(t, err)
		w.launched(res.SessionID)
		assert.Contains(t, w.stubFile("argv", res.SessionID), "Go on.\nIt is yours.")
	})
	// No agent runs outside the arming it was meant to have, and no later run of
	// the row finds a prompt to type.
	t.Run("the hand-over fails", func(t *testing.T) {
		w := newWorld(t)
		tid := w.target("Ship it")
		refused := errors.New("disk is full")
		ctx := WithHandOver(context.Background(), func(context.Context, int64) error { return refused })
		res, err := Start(ctx, w.preparedDeps(), handlers.StartRequest{Workbench: w.wb, Target: ptr(tid), Place: "folder"})
		require.ErrorIs(t, err, refused)
		assert.Empty(t, w.list(), "the agent started")
		assert.Empty(t, w.heldPrompt(res.SessionID))
		assert.Equal(t, HandOverFailedReason, w.row(res.SessionID).agentError)
	})
	// A Take back after the hand-over is seen by the last look: no agent, no
	// prompt for a later run, and the owner's line waits for the next session.
	t.Run("the launch check refuses", func(t *testing.T) {
		w := newWorld(t)
		tid := w.target("Ship it")
		const did = "The owner did it: Sign in."
		require.NoError(t, w.db.WithTx(func(tx *sql.Tx) error { return w.db.AddWatchmanLineTx(tx, 0, tid, did, time.Now()) }))
		refused := errors.New("taken back")
		ctx := WithHandOver(context.Background(), func(_ context.Context, id int64) error {
			_, err := w.db.ArmWatchman(db.WatchmanArming{Scope: "session", RefID: id, ArmedAt: time.Now(), ArmedBy: "cli"})
			return err
		})
		ctx = WithLaunchCheck(ctx, func(_ context.Context, id int64) error {
			assert.Contains(t, w.heldPrompt(id), did, "asked after everything else")
			assert.Empty(t, w.list(), "before the host launches")
			return refused
		})
		res, err := Start(ctx, w.preparedDeps(), handlers.StartRequest{Workbench: w.wb, Target: ptr(tid), Place: "folder"})
		require.ErrorIs(t, err, refused)
		assert.Empty(t, w.list(), "the agent started")
		assert.Empty(t, w.heldPrompt(res.SessionID))
		assert.Equal(t, LaunchCheckFailedReason, w.row(res.SessionID).agentError)
		var waits bool
		require.NoError(t, w.db.QueryRow(`SELECT delivered_at IS NULL FROM watchman_lines`).Scan(&waits))
		assert.True(t, waits)
	})
	t.Run("the launch check passes", func(t *testing.T) {
		w := newWorld(t)
		tid := w.target("Ship it")
		ctx := WithLaunchCheck(context.Background(), func(context.Context, int64) error { return nil })
		res, err := Start(ctx, w.preparedDeps(), handlers.StartRequest{Workbench: w.wb, Target: ptr(tid), Place: "folder"})
		require.NoError(t, err)
		w.launched(res.SessionID)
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
			_, err := w.db.HoldPrompt(context.Background(), row, "", "earlier words")
			require.NoError(w.t, err)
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

// The owner's lines go with the first message: they wait on the row while it
// does, and for the next session when it went nowhere. Never both, and never
// neither.
func TestLaunch_HeldPromptAndOwnerLines(t *testing.T) {
	const did, earlier = "The owner did it: Sign in.", "earlier words"
	type start struct {
		w      *world
		d      Deps
		row    int64
		prompt string // the whole first message
	}
	// races starts another client's run of the row right before ours is asked.
	races := func(s *start, then func()) {
		s.d.beforeHost = func(row int64) {
			_, err := s.w.client().Launch(context.Background(), sessionhost.LaunchReq{
				Row: row, Run: "desktop-run", Executable: "/bin/sh", Args: []string{"-c", "exec cat"},
				Cwd: s.w.folder, Cols: 80, Rows: 24, Scope: sessionhost.Scope(s.w.dbPath),
			})
			assert.NoError(t, err)
			assert.NoError(t, s.w.db.StartHookPluginRun(row, s.w.row(row).claudeID, time.Now().Add(-time.Second)))
			assert.Equal(t, s.prompt, s.w.heldPrompt(row), "stored before the host is asked")
			if then != nil {
				then()
			}
		}
	}
	exec := func(w *world, sql string, args ...any) {
		_, err := w.db.Exec(sql, args...)
		assert.NoError(t, err)
	}
	for _, c := range []struct {
		name     string
		oldHost  bool
		setup    func(s *start)
		is       error
		contains string
		held     string // on the row after; "ours" = the whole message
		waits    bool   // the line waits for the next session
	}{
		{name: "it runs", held: "ours"},
		{name: "host outdated", oldHost: true, contains: "terminal host", held: "ours"},
		{name: "the host refuses it", setup: func(s *start) {
			s.d.beforeHost = func(int64) { assert.NoError(t, os.RemoveAll(s.w.folder)) }
		}, contains: "did not launch", held: "ours"},
		{name: "the host refuses it, another launch stored its own", setup: func(s *start) {
			s.d.beforeHost = func(row int64) {
				_, err := s.w.db.HoldPrompt(context.Background(), row, "", earlier)
				assert.NoError(t, err)
				assert.NoError(t, os.RemoveAll(s.w.folder))
			}
		}, contains: "did not launch", held: earlier, waits: true},
		{name: "the host refuses it, the prompt is off the row", setup: func(s *start) {
			s.d.beforeHost = func(row int64) {
				exec(s.w, `UPDATE terminal_sessions SET held_prompt = NULL WHERE id = ?`, row)
				assert.NoError(t, os.RemoveAll(s.w.folder))
			}
		}, contains: "did not launch", waits: true},
		{name: "the run did not record itself", setup: func(s *start) {
			s.d.LaunchWatch = time.Hour // ends with the run
			s.w.setRefuseMark(true)
		}, is: ErrRunNotMarked, held: "ours"},
		{name: "the run did not record itself, another launch stored its own", setup: func(s *start) {
			s.d.LaunchWatch = time.Hour
			s.w.setRefuseMark(true)
			s.d.beforeHost = func(row int64) {
				_, err := s.w.db.HoldPrompt(context.Background(), row, "", earlier)
				assert.NoError(t, err)
			}
		}, is: ErrRunNotMarked, held: earlier, waits: true},
		{name: "already running", setup: func(s *start) { races(s, nil) }, is: ErrAlreadyLaunched, waits: true},
		{name: "already running with a prompt of its own", setup: func(s *start) {
			_, err := s.w.db.HoldPrompt(context.Background(), s.row, "", earlier)
			require.NoError(t, err)
			races(s, nil)
		}, is: ErrAlreadyLaunched, held: earlier, waits: true},
		{name: "already running and it was sent there", setup: func(s *start) {
			races(s, func() {
				assert.NoError(t, s.w.db.ReportHeldPrompt(s.row, s.w.wb, s.w.row(s.row).claudeID, s.prompt, time.Now()))
			})
		}, is: ErrAlreadyLaunched},
		{name: "already running, another launch stored its own", setup: func(s *start) {
			races(s, func() { exec(s.w, `UPDATE terminal_sessions SET held_prompt = ? WHERE id = ?`, earlier, s.row) })
		}, is: ErrAlreadyLaunched, held: earlier, waits: true},
		{name: "already running, not taken back", setup: func(s *start) {
			races(s, func() {
				exec(s.w, `CREATE TRIGGER full BEFORE UPDATE OF held_prompt ON terminal_sessions BEGIN SELECT RAISE(ABORT, 'disk is full'); END`)
			})
		}, is: ErrAlreadyLaunched, held: "ours"},
		{name: "never stored", setup: func(s *start) {
			exec(s.w, `CREATE TRIGGER full BEFORE UPDATE OF held_prompt ON terminal_sessions BEGIN SELECT RAISE(ABORT, 'disk is full'); END`)
		}, contains: "disk is full", waits: true},
		{name: "another run began since the look at the host", setup: func(s *start) {
			login := s.d.LoginEnv
			s.d.LoginEnv = func() map[string]string { // read while the files are made
				exec(s.w, `UPDATE terminal_sessions SET held_prompt = ? WHERE id = ?`, earlier, s.row)
				assert.NoError(t, s.w.db.StartHookPluginRun(s.row, s.w.row(s.row).claudeID, time.Now()))
				if login == nil {
					return nil
				}
				return login()
			}
			s.d.beforeHost = func(int64) { assert.Fail(t, "the host was asked") }
		}, is: ErrAlreadyLaunched, held: earlier, waits: true},
		{name: "the row deleted meanwhile", setup: func(s *start) {
			s.d.beforeHost = func(row int64) { exec(s.w, `DELETE FROM terminal_sessions WHERE id = ?`, row) }
		}, contains: "was deleted before it started", held: "gone", waits: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t)
			if c.oldHost {
				w = newWorldOn(t, func(w *world) sessionhost.Options { return sessionhost.Options{CodexWatch: w.codexWatch} })
			}
			s := &start{w: w, d: w.preparedDeps()}
			tid := w.target("Ship it")
			w.armTarget(tid)
			res, err := Begin(context.Background(), s.d, handlers.StartRequest{Workbench: w.wb, Target: ptr(tid), Place: "folder"})
			require.NoError(t, err)
			s.row, s.prompt = res.SessionID, WorkOnPrompt(tid, false, true)+"\n\n"+did
			require.NoError(t, w.db.WithTx(func(tx *sql.Tx) error { return w.db.AddWatchmanLineTx(tx, 0, tid, did, time.Now()) }))
			if c.setup != nil {
				c.setup(s)
			}
			err = Finish(context.Background(), s.d, s.row, "folder", "", false)
			switch {
			case c.is != nil:
				require.ErrorIs(t, err, c.is)
			case c.contains != "":
				require.ErrorContains(t, err, c.contains)
			default:
				require.NoError(t, err)
				w.launched(s.row)
			}
			switch c.held {
			case "gone":
			case "ours":
				assert.Equal(t, s.prompt, w.heldPrompt(s.row))
			default:
				assert.Equal(t, c.held, w.heldPrompt(s.row))
			}
			var waits bool
			var delivery string
			require.NoError(t, w.db.QueryRow(`SELECT delivered_at IS NULL, delivery FROM watchman_lines`).Scan(&waits, &delivery))
			assert.Equal(t, c.waits, waits)
			if !c.waits {
				assert.Equal(t, db.WatchmanLineOpened, delivery)
			}
		})
	}
}

// A launcher that dies between storing the first message and ending its lines
// leaves both: the lines are said again, never lost.
func TestLaunch_DiesWithOwnerLinesStored(t *testing.T) {
	w := newWorld(t)
	d := w.preparedDeps()
	tid := w.target("Ship it")
	w.armTarget(tid)
	const did = "The owner did it: Sign in."
	require.NoError(t, w.db.WithTx(func(tx *sql.Tx) error { return w.db.AddWatchmanLineTx(tx, 0, tid, did, time.Now()) }))
	res, err := Begin(context.Background(), d, handlers.StartRequest{Workbench: w.wb, Target: ptr(tid), Place: "folder"})
	require.NoError(t, err)
	looked := false
	d.beforeHost = func(row int64) { // where it dies
		looked = true
		assert.Contains(t, w.heldPrompt(row), did)
		later := time.Now().Add(db.WatchmanOpeningLostAfter + time.Minute)
		lines, err := w.db.TakeTargetLines(context.Background(), tid, func(int64) bool { return false }, later)
		assert.NoError(t, err)
		if assert.Len(t, lines, 1) {
			assert.Equal(t, "If you have not seen this yet: "+did, lines[0].Text())
		}
	}
	require.NoError(t, Finish(context.Background(), d, res.SessionID, "folder", "", false))
	require.True(t, looked)
	w.launched(res.SessionID)
}
