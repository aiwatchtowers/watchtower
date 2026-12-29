package sessionhost

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/harness/opencode"
)

// watchDB is the watch's store over a real database: a hook runs before a
// call, and an error it returns stands for a database that did not answer.
type watchDB struct {
	*db.DB
	before map[string]func() error
	calls  []string
	closed chan struct{} // closed by Close; nil = nobody waits
}

func (s *watchDB) call(name string) error {
	s.calls = append(s.calls, name)
	if f := s.before[name]; f != nil {
		return f()
	}
	return nil
}

func (s *watchDB) PluginRunOf(id int64) (db.PluginRun, error) {
	if err := s.call("read"); err != nil {
		return db.PluginRun{}, err
	}
	return s.DB.PluginRunOf(id)
}

func (s *watchDB) ParkHeldPrompt(id int64, at time.Time) error {
	if err := s.call("park"); err != nil {
		return err
	}
	return s.DB.ParkHeldPrompt(id, at)
}

func (s *watchDB) MarkHeldPromptTyped(id int64, start, text string) error {
	if err := s.call("typed"); err != nil {
		return err
	}
	return s.DB.MarkHeldPromptTyped(id, start, text)
}

func (s *watchDB) ClearTypedHeldPrompt(id int64, start, text string, sent bool, at time.Time) (done, other bool, err error) {
	if err := s.call("clear"); err != nil {
		return false, false, err
	}
	return s.DB.ClearTypedHeldPrompt(id, start, text, sent, at)
}

func (s *watchDB) RecordPluginStop(id int64, start, why string, at time.Time) error {
	if err := s.call("reason"); err != nil {
		return err
	}
	return s.DB.RecordPluginStop(id, start, why, at)
}

// Close leaves the test's database open.
func (s *watchDB) Close() error {
	if s.closed != nil {
		close(s.closed)
	}
	return nil
}

// migratedDB is an empty workspace database, made once: applying every
// migration takes a second.
var migratedDB = sync.OnceValues(func() ([]byte, error) {
	dir, err := os.MkdirTemp("", "pw")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	path := filepath.Join(dir, "watchtower.db")
	d, err := db.Open(path)
	if err != nil {
		return nil, err
	}
	if err := d.Close(); err != nil {
		return nil, err
	}
	return os.ReadFile(path)
})

// watchTestDB is a workspace database of the test in dir.
func watchTestDB(t *testing.T, dir string) *db.DB {
	t.Helper()
	empty, err := migratedDB()
	require.NoError(t, err)
	path := filepath.Join(dir, "watchtower.db")
	require.NoError(t, os.WriteFile(path, empty, 0o600))
	d, err := db.Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	return d
}

// pluginStub is an OpenCode session on a stub agent in a real host and a real
// database, with a watch the test ticks and whose clock it sets.
type pluginStub struct {
	*stubSession
	db    *db.DB
	store *watchDB
	w     *pluginWatch
	hook  *pauseHook
	at    time.Duration // the host's running time since the launch
	wb    int64
	ws    string
}

const (
	pluginSession = "ses_0123456789ABCDEFGHIJKLMNOP"
	firstPrompt   = "Fix the login\n\nand say when done"
)

// firstPromptPaste is what the terminal gets of firstPrompt before the Return.
var firstPromptPaste = PastePayload(firstPrompt + " ")

// newPluginStub: covered arms the session itself; prompt is the row's held
// one, "" for none. No run has marked itself yet and the screen is not drawn.
func newPluginStub(t *testing.T, covered bool, prompt string) *pluginStub {
	t.Helper()
	return newPluginStubOn(t, covered, prompt, Options{})
}

func newPluginStubOn(t *testing.T, covered bool, prompt string, opts Options) *pluginStub {
	t.Helper()
	p := &pluginStub{stubSession: &stubSession{t: t}, hook: &pauseHook{}, ws: t.TempDir()}
	p.db = watchTestDB(t, p.ws)
	p.store = &watchDB{DB: p.db, before: map[string]func() error{}}
	var err error
	p.wb, err = p.db.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	_, err = p.db.Exec(`INSERT INTO terminal_sessions (id, project_id, title, folder_path, kind, agent_session_id)
		VALUES (1, ?, 'acme', '/tmp/acme', 'opencode', ?)`, p.wb, pluginSession)
	require.NoError(t, err)
	if prompt != "" {
		p.hold(prompt)
	}
	if covered {
		p.arm(t)
	}
	opts.inPause = p.hook.opts().inPause
	opts.Logf = t.Logf
	opts.PluginWatch = func(string) (PluginWatchStore, error) { return p.store, nil }
	p.stubSession = newStub(t, opts, "opencode", rawEchoAgent)
	p.watchRun()
	return p
}

// watchRun is the watch of the stub's current run, from its launch on.
func (p *pluginStub) watchRun() {
	p.at = 0
	p.w = p.srv.newPluginWatch(LaunchReq{Row: 1, Watch: &WatchSpec{Agent: "opencode", Database: p.dbPath()}})
	require.NotNil(p.t, p.w)
	p.w.bind(p.sess)
	p.w.running = func() time.Duration { return p.at }
}

func (p *pluginStub) dbPath() string { return filepath.Join(p.ws, "watchtower.db") }

func (p *pluginStub) arm(t *testing.T) {
	t.Helper()
	_, err := p.db.ArmWatchman(db.WatchmanArming{Scope: "session", RefID: 1, ArmedAt: time.Now(), ArmedBy: "cli"})
	require.NoError(t, err)
}

func (p *pluginStub) takeBack() {
	p.t.Helper()
	_, err := p.db.DeleteWatchmanArming("session", 1)
	require.NoError(p.t, err)
}

// marksItself is `workbench run-started` of this run, right before its agent
// starts; mark is its plugin's hello.
func (p *pluginStub) marksItself() {
	p.t.Helper()
	require.NoError(p.t, p.db.StartHookPluginRun(1, pluginSession, time.Now()))
}

// runStarted is a run that marks itself and that the watch sees at once: its
// clocks count from now.
func (p *pluginStub) runStarted() {
	p.t.Helper()
	p.marksItself()
	require.False(p.t, p.tick(p.at))
}

func (p *pluginStub) mark() {
	p.t.Helper()
	require.NoError(p.t, p.db.RecordHookPluginHeartbeat(1, p.wb, pluginSession, time.Now(), ""))
	require.True(p.t, p.w.marked(p.run()), "the hello did not mark the run")
}

// hold is another launch of the row storing its first prompt.
func (p *pluginStub) hold(text string) {
	p.t.Helper()
	_, err := p.db.HoldPrompt(p.t.Context(), 1, p.run().Start, text)
	require.NoError(p.t, err)
}

func (p *pluginStub) run() db.PluginRun {
	p.t.Helper()
	r, err := p.db.PluginRunOf(1)
	require.NoError(p.t, err)
	return r
}

// report is the plugin's word that OpenCode sent text.
func (p *pluginStub) report(text string) {
	p.t.Helper()
	require.NoError(p.t, p.db.ReportHeldPrompt(1, p.wb, pluginSession, text, time.Now()))
}

// draws has the agent switch screen modes on or off.
func (p *pluginStub) draws(modes string) {
	p.t.Helper()
	_, err := p.sess.ptmx.Write([]byte(modes))
	require.NoError(p.t, err)
	p.written()
}

const drawnScreen = "\x1b[?25l\x1b[?1049h\x1b[?25h"

// tick is the watch's look at `at` after the launch.
func (p *pluginStub) tick(at time.Duration) (done bool) {
	p.at = at
	return p.w.tick()
}

func (p *pluginStub) running() bool {
	p.sess.mu.Lock()
	defer p.sess.mu.Unlock()
	return !p.sess.exited && !p.sess.reaped && p.sess.killTime == nil
}

type guardItem struct{ question, reason string }

// items are the session's journal items the owner has not closed.
func (p *pluginStub) items() []guardItem {
	p.t.Helper()
	rows, err := p.db.Query(`SELECT question, park_reason FROM watchman_items
		WHERE session_id = 1 AND kind = 'guard' AND outcome = 'parked' AND owner_done_at IS NULL ORDER BY id`)
	require.NoError(p.t, err)
	defer rows.Close()
	var out []guardItem
	for rows.Next() {
		var it guardItem
		require.NoError(p.t, rows.Scan(&it.question, &it.reason))
		out = append(out, it)
	}
	require.NoError(p.t, rows.Err())
	return out
}

func (p *pluginStub) watchIssue() string {
	p.t.Helper()
	var s string
	require.NoError(p.t, p.db.QueryRow(`SELECT COALESCE(agent_watch_issue, '') FROM terminal_sessions WHERE id = 1`).Scan(&s))
	return s
}

func (p *pluginStub) wantStopped(why string) {
	p.t.Helper()
	<-p.exited
	assert.Equal(p.t, []guardItem{{why, "unreadable"}}, p.items())
	assert.Equal(p.t, db.WatchIssueMissing, p.watchIssue())
}

func (p *pluginStub) wantRunning() {
	p.t.Helper()
	assert.True(p.t, p.running(), "the session was stopped")
	assert.Empty(p.t, p.watchIssue())
}

func notSent() []guardItem {
	return []guardItem{{"The first prompt was not sent.\n\n" + firstPrompt, db.HeldPromptNotSent}}
}

// guardLost writes the plugin's file, changed at.
func (p *pluginStub) guardLost(at time.Time) {
	p.t.Helper()
	h, err := harness.Lookup(opencode.ID)
	require.NoError(p.t, err)
	g, ok := harness.As[harness.GuardLossReporter](h)
	require.True(p.t, ok)
	path := g.GuardLostFile(harness.SessionDir(p.dbPath(), 1))
	require.NoError(p.t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(p.t, os.WriteFile(path, nil, 0o600))
	require.NoError(p.t, os.Chtimes(path, at, at))
}

func TestPluginWatch_StopsSilentArmed(t *testing.T) {
	for _, c := range []struct {
		name  string
		setup func(p *pluginStub)
	}{
		{"started under an arming", func(p *pluginStub) {
			p.arm(p.t)
			p.runStarted()
		}},
		{"started by Watchman on an armed target", func(p *pluginStub) {
			p.armTarget()
			p.runStarted()
		}},
		{"restarted, the row marked by the run before", func(p *pluginStub) {
			p.arm(p.t)
			earlier := time.Now().Add(-time.Hour)
			require.NoError(p.t, p.db.StartHookPluginRun(1, pluginSession, earlier))
			require.NoError(p.t, p.db.RecordHookPluginHeartbeat(1, p.wb, pluginSession, earlier.Add(time.Second), ""))
			require.NotEmpty(p.t, p.run().Mark)
			p.watchRun()
			require.False(p.t, p.tick(0))
			p.runStarted()
		}},
		{"moved under one", func(p *pluginStub) {
			p.runStarted()
			require.False(p.t, p.tick(40*time.Second))
			p.wantRunning()
			p.armTarget()
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := newPluginStub(t, false, "")
			c.setup(p)
			require.False(t, p.tick(pluginGrace-time.Second))
			p.wantRunning()
			require.True(t, p.tick(pluginGrace), "the watch goes on after its stop")
			p.wantStopped(db.PluginSilentStop)
		})
	}
}

// armTarget puts the session under an armed target.
func (p *pluginStub) armTarget() {
	p.t.Helper()
	res, err := p.db.Exec(`INSERT INTO targets (text, period_start, period_end, project_id) VALUES ('Ship it', '2026-01-01', '2026-12-31', ?)`, p.wb)
	require.NoError(p.t, err)
	id, err := res.LastInsertId()
	require.NoError(p.t, err)
	_, err = p.db.Exec(`UPDATE terminal_sessions SET target_id = ? WHERE id = 1`, id)
	require.NoError(p.t, err)
	_, err = p.db.ArmWatchman(db.WatchmanArming{Scope: "target", RefID: id, ArmedAt: time.Now(), ArmedBy: "cli"})
	require.NoError(p.t, err)
}

// The mark on the row is the previous run's until this one marks itself: it
// types nothing. A mark taken back later is silence again.
func TestPluginWatch_CountsOnlyThisRunsMark(t *testing.T) {
	p := newPluginStub(t, true, firstPrompt)
	earlier := time.Now().Add(-time.Hour)
	require.NoError(t, p.db.StartHookPluginRun(1, pluginSession, earlier))
	require.NoError(t, p.db.RecordHookPluginHeartbeat(1, p.wb, pluginSession, earlier.Add(time.Second), ""))
	p.watchRun()
	p.draws(drawnScreen)
	require.False(t, p.tick(2*time.Second))
	wantBytes(t, p.written(), nil, "on the last run's mark")

	p.at = 0
	p.runStarted()
	require.False(t, p.tick(4*time.Second))
	wantBytes(t, p.written(), nil, "before this run's mark")
	p.mark()
	require.False(t, p.tick(6*time.Second))
	wantBytes(t, p.written(), cat(firstPromptPaste, []byte{0x0D}), "on this run's mark")

	require.NoError(t, p.db.ClearHookPluginMark(1, p.run().Start))
	require.True(t, p.tick(pluginGrace+time.Second))
	p.wantStopped(db.PluginSilentStop)
}

// The run's start is told from the one the row held before the launch, not by
// the clock, which may step back in between.
func TestPluginWatch_ClockBack(t *testing.T) {
	setup := func(t *testing.T) *pluginStub {
		p := newPluginStub(t, true, firstPrompt)
		p.sess.startedAt = time.Now().Add(time.Hour)
		require.NoError(t, p.db.StartHookPluginRun(1, pluginSession, p.sess.startedAt.Add(-time.Minute)))
		require.NoError(t, p.db.RecordHookPluginHeartbeat(1, p.wb, pluginSession, p.sess.startedAt, ""))
		p.watchRun()
		p.draws(drawnScreen)
		require.False(t, p.tick(0))
		p.runStarted()
		return p
	}
	t.Run("a silent plugin", func(t *testing.T) {
		p := setup(t)
		require.True(t, p.tick(pluginGrace))
		p.wantStopped(db.PluginSilentStop)
	})
	t.Run("a marked one", func(t *testing.T) {
		p := setup(t)
		p.mark()
		require.False(t, p.tick(2*time.Second))
		wantBytes(t, p.written(), cat(firstPromptPaste, []byte{0x0D}), "on this run's mark")
		p.report(firstPrompt)
		require.False(t, p.tick(time.Hour))
		p.wantRunning()
	})
	t.Run("the guard lost", func(t *testing.T) {
		p := setup(t)
		p.mark()
		p.guardLost(time.Now())
		require.True(t, p.tick(2*time.Second))
		p.wantStopped(db.PluginLostStop)
	})
}

// The row could not be read before the launch: the clock tells the run then.
func TestPluginWatch_NoBaseline(t *testing.T) {
	setup := func(t *testing.T) *pluginStub {
		p := newPluginStub(t, true, firstPrompt)
		earlier := time.Now().Add(-time.Hour)
		require.NoError(t, p.db.StartHookPluginRun(1, pluginSession, earlier))
		require.NoError(t, p.db.RecordHookPluginHeartbeat(1, p.wb, pluginSession, earlier, ""))
		p.store.before["read"] = func() error { return errors.New("database is locked") }
		p.watchRun()
		p.store.before["read"] = nil
		p.draws(drawnScreen)
		require.False(t, p.tick(pluginGrace))
		wantBytes(t, p.written(), nil, "on the last run's mark")
		p.runStarted()
		return p
	}
	t.Run("a silent plugin", func(t *testing.T) {
		p := setup(t)
		require.True(t, p.tick(2*pluginGrace))
		p.wantStopped(db.PluginSilentStop)
	})
	t.Run("a marked one", func(t *testing.T) {
		p := setup(t)
		p.mark()
		require.False(t, p.tick(2*pluginGrace))
		wantBytes(t, p.written(), cat(firstPromptPaste, []byte{0x0D}), "on this run's mark")
		p.wantRunning()
	})
}

// A start on the row that this run did not write is no word of its plugin,
// whatever mark stands beside it.
func TestPluginWatch_StartNotItsOwn(t *testing.T) {
	for name, change := range map[string]func(p *pluginStub){
		"cleared": func(p *pluginStub) {
			_, err := p.db.Exec(`UPDATE terminal_sessions SET agent_turns = NULL WHERE id = 1`)
			require.NoError(p.t, err)
		},
		"another run's": func(p *pluginStub) {
			later := time.Now().Add(time.Second)
			require.NoError(p.t, p.db.StartHookPluginRun(1, pluginSession, later))
			require.NoError(p.t, p.db.RecordHookPluginHeartbeat(1, p.wb, pluginSession, later, ""))
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPluginStub(t, true, firstPrompt)
			p.runStarted()
			p.mark()
			change(p)
			p.draws(drawnScreen)
			require.False(t, p.tick(2*time.Second))
			wantBytes(t, p.written(), nil, "for another run")
			require.True(t, p.tick(pluginGrace))
			<-p.exited
			assert.Equal(t, []guardItem{{db.PluginSilentStop, "unreadable"}}, p.items())
		})
	}
}

func TestPluginWatch_GuardLost(t *testing.T) {
	p := newPluginStub(t, true, "")
	p.runStarted()
	p.mark()
	require.False(t, p.tick(time.Hour))
	p.wantRunning()
	p.guardLost(time.Now())
	require.True(t, p.tick(time.Hour+PluginWatchEvery))
	p.wantStopped(db.PluginLostStop)
}

func TestPluginWatch_GuardLostOldFile(t *testing.T) {
	p := newPluginStub(t, true, "")
	p.guardLost(p.sess.startedAt.Add(-time.Second))
	p.watchRun()
	p.runStarted()
	p.mark()
	require.False(t, p.tick(time.Minute))
	p.wantRunning()
	assert.NotEmpty(t, p.run().Mark)
}

// Outside an arming a lost guard stops nothing: it only takes the mark, on
// every tick, so a hand-over refuses the session.
func TestPluginWatch_GuardLostClearsMark(t *testing.T) {
	p := newPluginStub(t, false, "")
	p.runStarted()
	p.guardLost(time.Now())
	for i := range 2 {
		p.mark() // a later state hook sets it again
		require.False(t, p.tick(time.Minute+time.Duration(i)*PluginWatchEvery))
		assert.Empty(t, p.run().Mark)
	}
	p.wantRunning()
	assert.Empty(t, p.items())
}

func TestPluginWatch_PromptWaitsForScreen(t *testing.T) {
	p := newPluginStub(t, true, firstPrompt)
	p.runStarted()
	p.mark()
	at := time.Second
	for _, modes := range []string{"", "\x1b[?25l\x1b[?1049h", "\x1b[?1049l\x1b[?25h", "\x1b[?1049h\x1b[?2004l"} {
		if modes != "" {
			p.draws(modes)
		}
		require.False(t, p.tick(at))
		wantBytes(t, p.written(), nil, "on a screen not drawn, "+modes)
		at += time.Second
	}
	p.draws("\x1b[?2004h")
	p.hint(true)
	require.False(t, p.tick(at))
	wantBytes(t, p.written(), nil, "under a dialog")
	p.hint(false)
	p.desktop.typeChunks([]byte("a"))
	wantBytes(t, p.written(), []byte("a"), "the owner's key")
	require.False(t, p.tick(at))
	wantBytes(t, p.written(), nil, "over the owner's draft")
	p.desktop.typeChunks([]byte("\x7f"))
	p.written()
	require.False(t, p.tick(at))
	wantBytes(t, p.written(), cat(firstPromptPaste, []byte{0x0D}), "the first prompt")
	assert.Equal(t, firstPrompt, p.run().HeldPrompt, "the host cleared what only the report may")
	require.False(t, p.tick(at+time.Second))
	wantBytes(t, p.written(), nil, "a second time")
}

// Never typed within 60 s: the owner is told, once, with the mark or without,
// and the host goes on trying. The report closes the item.
func TestPluginWatch_PromptNotSent(t *testing.T) {
	for _, marked := range []bool{true, false} {
		t.Run(map[bool]string{true: "marked", false: "no mark, not covered"}[marked], func(t *testing.T) {
			p := newPluginStub(t, marked, firstPrompt)
			p.runStarted()
			if marked {
				p.mark()
			}
			require.False(t, p.tick(heldTypeBy-time.Second))
			assert.Empty(t, p.items())
			require.False(t, p.tick(heldTypeBy))
			require.False(t, p.tick(heldTypeBy+PluginWatchEvery))
			assert.Equal(t, notSent(), p.items())
			p.wantRunning()
			p.draws(drawnScreen)
			require.False(t, p.tick(2*heldTypeBy))
			wantBytes(t, p.written(), cat(firstPromptPaste, []byte{0x0D}), "typed late")
			if marked {
				p.report(firstPrompt)
			}
			assert.Empty(t, p.items(), "the item stayed open")
			assert.Empty(t, p.run().HeldPrompt)
		})
	}
}

// The owner's key in the pause: no Return of ours, and the owner is told at
// once. The owner's own Return sends it, and the report closes the item.
func TestPluginWatch_PromptLeftTyped(t *testing.T) {
	p := newPluginStub(t, true, firstPrompt)
	p.runStarted()
	p.mark()
	p.draws(drawnScreen)
	p.hook.during = func() { p.desktop.typeChunks([]byte("x")) }
	require.False(t, p.tick(2*time.Second))
	p.hook.during = nil
	wantBytes(t, p.written(), cat(firstPromptPaste, []byte("x")), "no Return beside the owner's key")
	assert.Equal(t, notSent(), p.items())
	require.False(t, p.tick(time.Minute))
	wantBytes(t, p.written(), nil, "again")
	assert.Equal(t, notSent(), p.items())
	p.report(firstPrompt + " ")
	assert.Empty(t, p.items())
}

// The Return went out and no turn was reported for 10 s: the owner is told,
// and no second Return is written.
func TestPluginWatch_PromptNoTurn(t *testing.T) {
	p := newPluginStub(t, true, firstPrompt)
	p.runStarted()
	p.mark()
	p.draws(drawnScreen)
	require.False(t, p.tick(2*time.Second))
	p.written()
	require.False(t, p.tick(2*time.Second+heldReportBy-time.Millisecond))
	assert.Empty(t, p.items())
	require.False(t, p.tick(2*time.Second+heldReportBy))
	assert.Equal(t, notSent(), p.items())
	require.False(t, p.tick(time.Hour))
	wantBytes(t, p.written(), nil, "after the Return")
	assert.Equal(t, firstPrompt, p.run().HeldPrompt, "a restart must still have it")
	p.wantRunning()
}

func TestPluginWatch_PromptAfterTakenBack(t *testing.T) {
	setup := func(t *testing.T) *pluginStub {
		p := newPluginStub(t, true, firstPrompt)
		p.runStarted()
		p.draws(drawnScreen)
		p.takeBack()
		require.False(t, p.tick(pluginGrace-time.Second))
		wantBytes(t, p.written(), nil, "before the grace is over")
		return p
	}
	t.Run("typed and cleared", func(t *testing.T) {
		p := setup(t)
		require.False(t, p.tick(pluginGrace))
		wantBytes(t, p.written(), cat(firstPromptPaste, []byte{0x0D}), "without the plugin")
		assert.Empty(t, p.run().HeldPrompt)
		assert.Empty(t, p.items())
		p.wantRunning()
	})
	t.Run("the owner typed in the pause", func(t *testing.T) {
		p := setup(t)
		p.hook.during = func() { p.desktop.typeChunks([]byte("x")) }
		require.False(t, p.tick(pluginGrace))
		wantBytes(t, p.written(), cat(firstPromptPaste, []byte("x")), "no Return")
		assert.Empty(t, p.run().HeldPrompt)
		assert.Equal(t, notSent(), p.items())
	})
	t.Run("covered again before the paste", func(t *testing.T) {
		p := setup(t)
		reads := 0
		p.store.before["read"] = func() error {
			if reads++; reads == 2 {
				p.arm(t)
			}
			return nil
		}
		require.False(t, p.tick(pluginGrace))
		wantBytes(t, p.written(), nil, "into a covered session")
		assert.Equal(t, firstPrompt, p.run().HeldPrompt)
		require.True(t, p.tick(pluginGrace+PluginWatchEvery))
		p.wantStopped(db.PluginSilentStop)
	})
	t.Run("the plugin answers in the pause", func(t *testing.T) {
		p := setup(t)
		p.hook.during = p.mark
		require.False(t, p.tick(pluginGrace))
		assert.Equal(t, firstPrompt, p.run().HeldPrompt, "the plugin's report ends it")
		p.report(firstPrompt)
		assert.Empty(t, p.run().HeldPrompt)
	})
	t.Run("the clearing fails once", func(t *testing.T) {
		p := setup(t)
		p.store.before["clear"] = func() error { return errors.New("database is locked") }
		require.False(t, p.tick(pluginGrace))
		assert.Equal(t, firstPrompt, p.run().HeldPrompt)
		p.store.before["clear"] = nil
		require.False(t, p.tick(pluginGrace+PluginWatchEvery))
		assert.Empty(t, p.run().HeldPrompt)
		assert.Empty(t, p.items())
		wantBytes(t, p.written(), cat(firstPromptPaste, []byte{0x0D}), "typed once")
	})
	// P9: nothing says whether the prompt went, so the next run types it.
	t.Run("the host dies between the Return and the clearing", func(t *testing.T) {
		p := setup(t)
		p.store.before["clear"] = func() error { return errors.New("the host is gone") }
		require.False(t, p.tick(pluginGrace))
		p.store.before["clear"] = nil
		p.stubSession = p.relaunch("opencode")
		p.watchRun()
		p.runStarted()
		p.draws(drawnScreen)
		require.False(t, p.tick(pluginGrace))
		wantBytes(t, p.written(), cat(firstPromptPaste, []byte{0x0D}), "in the next run")
		assert.Empty(t, p.run().HeldPrompt)
	})
}

// A second launch of the live row puts its own text there for a moment: the
// text typed here is still taken off once it is back.
func TestPluginWatch_OtherTextMeanwhile(t *testing.T) {
	p := newPluginStub(t, false, firstPrompt)
	p.runStarted()
	p.draws(drawnScreen)
	p.store.before["clear"] = func() error {
		p.store.before["clear"] = nil
		p.hold("Ours.")
		return nil
	}
	require.False(t, p.tick(pluginGrace))
	wantBytes(t, p.written(), cat(firstPromptPaste, []byte{0x0D}), "the first prompt")
	require.Equal(t, "Ours.", p.run().HeldPrompt)
	taken, _, err := p.db.TakeBackHeldPrompt(t.Context(), 1, "Ours.", firstPrompt)
	require.NoError(t, err)
	require.True(t, taken)
	require.False(t, p.tick(pluginGrace+PluginWatchEvery))
	assert.Empty(t, p.run().HeldPrompt)
	assert.Empty(t, p.items(), "it was sent")
}

// A command reports its own text, not the prompt's: only one that was typed
// may take the report for its own.
func TestPluginWatch_Command(t *testing.T) {
	setup := func(t *testing.T) *pluginStub {
		p := newPluginStub(t, true, "/review main")
		p.runStarted()
		p.mark()
		return p
	}
	t.Run("typed", func(t *testing.T) {
		p := setup(t)
		p.draws(drawnScreen)
		require.False(t, p.tick(2*time.Second))
		require.False(t, p.tick(2*time.Second+heldReportBy))
		require.Len(t, p.items(), 1)
		p.report("Review the changes against main.")
		assert.Empty(t, p.items())
		assert.Empty(t, p.run().HeldPrompt)
	})
	t.Run("never typed", func(t *testing.T) {
		p := setup(t)
		require.False(t, p.tick(heldTypeBy))
		p.report("my own words")
		assert.Empty(t, p.run().HeldPrompt)
		assert.Equal(t, []guardItem{{"The first prompt was not sent. Other words came first, so Watchtower will not send it.\n\n/review main",
			db.HeldPromptNotSent}}, p.items())
	})
}

// A host that dies between the two leaves a stopped session, never a running
// one that reads as stopped.
func TestPluginWatch_StopBeforeReason(t *testing.T) {
	p := newPluginStub(t, true, "")
	p.runStarted()
	p.store.before["reason"] = func() error {
		assert.False(t, p.running(), "the reason was written before the stop")
		return errors.New("database is locked")
	}
	require.False(t, p.tick(pluginGrace))
	<-p.exited
	assert.Empty(t, p.items())
	p.store.before["reason"] = nil
	require.True(t, p.tick(pluginGrace+PluginWatchEvery))
	assert.Equal(t, []guardItem{{db.PluginSilentStop, "unreadable"}}, p.items(), "the reason still owed")
}

// A database that does not answer stops nothing and is asked again.
func TestPluginWatch_DatabaseBusy(t *testing.T) {
	p := newPluginStub(t, true, "")
	p.runStarted()
	logs := 0
	p.srv.opts.Logf = func(string, ...any) { logs++ }
	p.store.before["read"] = func() error { return errors.New("database is locked") }
	for i := range 5 {
		require.False(t, p.tick(pluginGrace+time.Duration(i)*PluginWatchEvery))
	}
	p.wantRunning()
	assert.Equal(t, 1, logs, "logged once")
	// The stop's own read right before it, too.
	reads := 0
	p.store.before["read"] = func() error {
		if reads++; reads == 2 {
			return errors.New("database is locked")
		}
		return nil
	}
	require.False(t, p.tick(time.Minute))
	p.wantRunning()
	p.store.before["read"] = nil
	require.True(t, p.tick(2*time.Minute))
	p.wantStopped(db.PluginSilentStop)
}

// No line goes into a session that must stop, while the stop fails and the
// database does too.
func TestPluginWatch_StopFailsLinesWait(t *testing.T) {
	for _, prompt := range []string{"", firstPrompt} {
		t.Run("first prompt "+strconv.Quote(prompt), func(t *testing.T) {
			p := newPluginStub(t, true, prompt)
			p.runStarted()
			p.mark()
			p.draws(drawnScreen)
			require.False(t, p.tick(time.Second))
			if prompt != "" {
				p.report(prompt)
			}
			cl, r := p.hub(), p.phoneReq("hi")
			p.guardLost(time.Now())
			p.sess.mu.Lock()
			p.sess.signal = func(int, syscall.Signal) error { return syscall.EPERM }
			p.sess.mu.Unlock()
			require.False(t, p.tick(time.Minute))
			p.store.before["read"] = func() error { return errors.New("database is locked") }
			require.False(t, p.tick(time.Hour))
			wantOutcome(t, p.deliver(cl, r, noCheck(t)), OutcomeHeld, HeldPromptHasText)
		})
	}
}

// A close marks the row for deletion and takes the mark back when a new run
// began meanwhile: that run is still watched.
func TestPluginWatch_DeletionTakenBack(t *testing.T) {
	p := newPluginStub(t, true, "")
	p.runStarted()
	_, err := p.db.Exec(`UPDATE terminal_sessions SET delete_requested_at = '2026-12-26T00:00:00Z' WHERE id = 1`)
	require.NoError(t, err)
	require.False(t, p.tick(time.Second))
	wantOutcome(t, p.deliver(p.hub(), p.phoneReq("hi"), noCheck(t)), OutcomeHeld, HeldPromptHasText)
	_, err = p.db.Exec(`UPDATE terminal_sessions SET delete_requested_at = NULL WHERE id = 1`)
	require.NoError(t, err)
	require.True(t, p.tick(pluginGrace))
	p.wantStopped(db.PluginSilentStop)
}

func TestPluginWatch_StopRetries(t *testing.T) {
	p := newPluginStub(t, true, "")
	p.runStarted()
	signal := p.sess.signal
	setSignal := func(f func(int, syscall.Signal) error) {
		p.sess.mu.Lock()
		defer p.sess.mu.Unlock()
		p.sess.signal = f
	}
	setSignal(func(int, syscall.Signal) error { return syscall.EPERM })
	require.False(t, p.tick(pluginGrace))
	assert.Empty(t, p.items())
	assert.True(t, p.running())
	setSignal(signal)
	require.True(t, p.tick(pluginGrace+PluginWatchEvery))
	p.wantStopped(db.PluginSilentStop)
}

// The watch of a run that is over leaves the row's next run alone, and says
// nothing about it; the owner's own stop needs no reason of ours either.
func TestPluginWatch_OtherLaunch(t *testing.T) {
	p := newPluginStub(t, true, "")
	p.runStarted()
	old := p.w
	next := p.relaunch("opencode")
	p.at = pluginGrace
	require.False(t, old.tick())
	assert.Empty(t, p.items())
	p.stubSession = next
	p.wantRunning()

	p.watchRun()
	_, err := p.sess.stop()
	require.NoError(t, err)
	require.False(t, p.tick(pluginGrace))
	<-p.exited
	assert.Empty(t, p.items())
	assert.Empty(t, p.watchIssue())
}

// Taken back between the look and the stop: no stop.
func TestPluginWatch_TakenBack(t *testing.T) {
	p := newPluginStub(t, true, "")
	p.runStarted()
	reads := 0
	p.store.before["read"] = func() error {
		if reads++; reads == 2 {
			p.takeBack()
		}
		return nil
	}
	require.False(t, p.tick(pluginGrace))
	require.Equal(t, 2, reads)
	p.wantRunning()
	assert.Empty(t, p.items())
}

// The Mac slept an hour: every wall clock is an hour on, and the host's
// monotonic one, which counts here for real, stood still.
func TestPluginWatch_Sleep(t *testing.T) {
	now := time.Now()
	p := newPluginStubOn(t, true, firstPrompt, Options{Now: func() time.Time { return now }})
	p.watchRun()
	p.w.bind(p.sess) // the real clock again
	p.marksItself()
	require.False(t, p.w.tick())

	now = now.Add(time.Hour)
	p.sess.startedAt = p.sess.startedAt.Add(-time.Hour)
	// A time.Time holds both clocks; the wall's seconds sit above 30 bits of
	// nanoseconds in its first word.
	*(*uint64)(unsafe.Pointer(&p.w.launched)) -= 3600 << 30 //nolint:gosec // moves one of the two clocks, which no API does
	require.Greater(t, time.Now().Round(0).Sub(p.w.launched.Round(0)), 59*time.Minute, "the wall clock did not move")
	require.Less(t, time.Since(p.w.launched), 10*time.Minute, "the monotonic clock moved")

	require.False(t, p.w.tick())
	p.wantRunning()
	assert.Empty(t, p.items())
}

// Before the run marks itself no agent runs: a setup command or a login
// profile does, for as long as it needs. The clocks start behind it.
func TestPluginWatch_SlowSetup(t *testing.T) {
	const setup = 10 * time.Minute
	start := func(t *testing.T, covered bool) *pluginStub {
		p := newPluginStub(t, covered, firstPrompt)
		earlier := time.Now().Add(-time.Hour)
		require.NoError(t, p.db.StartHookPluginRun(1, pluginSession, earlier))
		require.NoError(t, p.db.RecordHookPluginHeartbeat(1, p.wb, pluginSession, earlier.Add(time.Second), ""))
		p.watchRun()
		p.draws(drawnScreen)
		for _, at := range []time.Duration{0, pluginGrace, heldTypeBy, setup - PluginWatchEvery} {
			require.False(t, p.tick(at))
		}
		p.wantRunning()
		assert.Empty(t, p.items())
		wantBytes(t, p.written(), nil, "into the setup")
		p.marksItself()
		require.False(t, p.tick(setup))
		return p
	}
	t.Run("then a normal run", func(t *testing.T) {
		p := start(t, true)
		p.mark()
		require.False(t, p.tick(setup+PluginWatchEvery))
		wantBytes(t, p.written(), cat(firstPromptPaste, []byte{0x0D}), "after the setup")
		p.report(firstPrompt)
		require.False(t, p.tick(setup+time.Hour))
		p.wantRunning()
		assert.Empty(t, p.items())
	})
	t.Run("then a silent plugin", func(t *testing.T) {
		p := start(t, true)
		require.False(t, p.tick(setup+pluginGrace-time.Second))
		p.wantRunning()
		require.True(t, p.tick(setup+pluginGrace))
		p.wantStopped(db.PluginSilentStop)
	})
	t.Run("then a silent plugin, not covered", func(t *testing.T) {
		p := start(t, false)
		require.False(t, p.tick(setup+pluginGrace-time.Second))
		wantBytes(t, p.written(), nil, "before the grace is over")
		require.False(t, p.tick(setup+pluginGrace))
		wantBytes(t, p.written(), cat(firstPromptPaste, []byte{0x0D}), "without the plugin")
	})
	t.Run("then a screen never drawn", func(t *testing.T) {
		p := start(t, true)
		p.mark()
		p.draws("\x1b[?1049l")
		require.False(t, p.tick(setup+heldTypeBy-time.Second))
		assert.Empty(t, p.items())
		require.False(t, p.tick(setup+heldTypeBy))
		assert.Equal(t, notSent(), p.items())
	})
}

// A plugin that lost its events cannot tell an idle agent from one at a
// dialog: neither the paste nor the Return goes in, on a read that failed or
// at a reported dialog either (PROJ-12). The owner is told as for any prompt not sent.
func TestPluginWatch_LostEvents(t *testing.T) {
	setup := func(t *testing.T) *pluginStub {
		p := newPluginStub(t, true, firstPrompt)
		p.runStarted()
		p.mark()
		p.draws(drawnScreen)
		return p
	}
	lost := func(p *pluginStub) {
		require.NoError(p.t, p.db.MarkHookPluginLost(1, p.wb, pluginSession, time.Now()))
	}
	leftInThePause := func(t *testing.T, during func(p *pluginStub)) {
		p := setup(t)
		p.hook.during = func() { during(p) }
		require.False(t, p.tick(2*time.Second))
		p.hook.during = nil
		p.store.before["read"] = nil
		wantBytes(t, p.written(), firstPromptPaste, "no Return")
		require.False(t, p.tick(4*time.Second))
		assert.Equal(t, notSent(), p.items())
		require.False(t, p.tick(time.Hour))
		wantBytes(t, p.written(), nil, "later")
	}
	t.Run("before the paste", func(t *testing.T) {
		p := setup(t)
		lost(p)
		require.False(t, p.tick(2*time.Second))
		require.False(t, p.tick(heldTypeBy))
		wantBytes(t, p.written(), nil, "with the events lost")
		assert.Equal(t, notSent(), p.items())
		assert.Equal(t, firstPrompt, p.run().HeldPrompt)
	})
	t.Run("before the paste, the read fails", func(t *testing.T) {
		p := setup(t)
		reads := 0
		p.store.before["read"] = func() error {
			if reads++; reads == 2 {
				return errors.New("database is locked")
			}
			return nil
		}
		require.False(t, p.tick(2*time.Second))
		require.Equal(t, 2, reads)
		wantBytes(t, p.written(), nil, "on a read that failed")
	})
	t.Run("in the pause", func(t *testing.T) { leftInThePause(t, lost) })
	dialog := func(p *pluginStub) {
		_, err := p.db.Exec(`UPDATE terminal_sessions SET agent_state = 'approval' WHERE id = 1`)
		require.NoError(p.t, err)
	}
	t.Run("a permission dialog before the paste", func(t *testing.T) {
		p := setup(t)
		dialog(p)
		require.False(t, p.tick(2*time.Second))
		wantBytes(t, p.written(), nil, "into a dialog")
		_, err := p.db.Exec(`UPDATE terminal_sessions SET agent_state = 'working' WHERE id = 1`)
		require.NoError(t, err)
		p.tick(4 * time.Second)
		wantBytes(t, p.written(), []byte(string(firstPromptPaste)+"\r"), "after the dialog")
	})
	t.Run("a permission dialog in the pause", func(t *testing.T) { leftInThePause(t, dialog) })
	t.Run("in the pause, the read fails", func(t *testing.T) {
		leftInThePause(t, func(p *pluginStub) {
			p.store.before["read"] = func() error { return errors.New("database is locked") }
		})
	})
	t.Run("the owner's Return in the pause, the read fails", func(t *testing.T) {
		p := setup(t)
		p.hook.during = func() {
			p.desktop.typeChunks([]byte("\r"))
			p.store.before["read"] = func() error { return errors.New("database is locked") }
		}
		require.False(t, p.tick(2*time.Second))
		assert.Equal(t, notSent(), p.items())
	})
	t.Run("taken back in the pause", func(t *testing.T) {
		p := setup(t)
		p.hook.during = func() {
			taken, _, err := p.db.TakeBackHeldPrompt(t.Context(), 1, firstPrompt, "earlier words")
			require.NoError(t, err)
			require.True(t, taken)
		}
		require.False(t, p.tick(2*time.Second))
		wantBytes(t, p.written(), firstPromptPaste, "no Return for a text the row holds no more")
		assert.Equal(t, []guardItem{{"The first prompt was not sent.\n\nearlier words", db.HeldPromptNotSent}}, p.items())
	})
	t.Run("covered again in the pause", func(t *testing.T) {
		p := newPluginStub(t, false, firstPrompt)
		p.runStarted()
		p.draws(drawnScreen)
		p.hook.during = func() { p.arm(t) }
		require.False(t, p.tick(pluginGrace))
		wantBytes(t, p.written(), firstPromptPaste, "no Return into a session nothing checks")
		require.True(t, p.tick(pluginGrace+PluginWatchEvery))
		<-p.exited
		assert.Equal(t, append(notSent(), guardItem{db.PluginSilentStop, "unreadable"}), p.items())
		assert.Equal(t, firstPrompt, p.run().HeldPrompt, "the restart types it")
	})
}

// The owner sent words of their own: ours wait until the plugin has had the
// time to report them, and are dropped by that report. Without one they still
// go in, or the owner is told.
func TestPluginWatch_OwnerSentFirst(t *testing.T) {
	setup := func(t *testing.T) *pluginStub {
		p := newPluginStub(t, true, firstPrompt)
		p.runStarted()
		p.draws(drawnScreen)
		return p
	}
	sends := func(p *pluginStub) {
		p.desktop.typeChunks([]byte("h"), []byte("\r"))
		wantBytes(p.t, p.written(), []byte("h\r"), "the owner's keys")
	}
	dropped := []guardItem{{"The first prompt was not sent. Other words came first, so Watchtower will not send it.\n\n" + firstPrompt,
		db.HeldPromptNotSent}}
	t.Run("a late report", func(t *testing.T) {
		p := setup(t)
		sends(p)
		p.mark()
		require.False(t, p.tick(2*time.Second))
		require.False(t, p.tick(2*time.Second+heldReportBy-time.Millisecond))
		wantBytes(t, p.written(), nil, "before the report had its time")
		p.report("h")
		require.False(t, p.tick(2*time.Second+heldReportBy))
		require.False(t, p.tick(time.Hour))
		wantBytes(t, p.written(), nil, "after other words")
		assert.Equal(t, dropped, p.items())
	})
	t.Run("right before the paste", func(t *testing.T) {
		p := setup(t)
		p.mark()
		reads := 0
		p.store.before["read"] = func() error {
			if reads++; reads == 2 {
				sends(p)
			}
			return nil
		}
		require.False(t, p.tick(2*time.Second))
		require.Equal(t, 2, reads)
		wantBytes(t, p.written(), nil, "behind the owner's Return")
	})
	t.Run("a line of ours", func(t *testing.T) {
		p := newPluginStub(t, true, firstPrompt)
		p.runStarted()
		p.mark()
		require.False(t, p.tick(2*time.Second)) // no screen yet
		p.draws(drawnScreen)
		p.store.before["read"] = func() error { return errors.New("database is locked") }
		require.False(t, p.tick(2*time.Second+time.Minute))
		wantOutcome(t, p.deliver(p.hub(), p.phoneReq("h"), nil), OutcomeSubmitted, "")
		p.written()
		p.store.before["read"] = nil
		const next = 4*time.Second + time.Minute
		require.False(t, p.tick(next))
		require.False(t, p.tick(next+heldReportBy-time.Millisecond))
		wantBytes(t, p.written(), nil, "before the report had its time")
		p.report("h")
		require.False(t, p.tick(next+heldReportBy))
		wantBytes(t, p.written(), nil, "after other words")
		assert.Equal(t, dropped, p.items())
	})
	t.Run("the report lands in the pause", func(t *testing.T) {
		p := setup(t)
		p.mark()
		p.hook.during = func() { p.report("h") }
		require.False(t, p.tick(2*time.Second))
		wantBytes(t, p.written(), firstPromptPaste, "no Return for a prompt dropped")
		require.False(t, p.tick(time.Minute))
		assert.Equal(t, dropped, p.items())
	})
	t.Run("no report ever", func(t *testing.T) {
		p := setup(t)
		sends(p)
		p.mark()
		require.False(t, p.tick(2*time.Second))
		require.False(t, p.tick(2*time.Second+heldReportBy))
		wantBytes(t, p.written(), cat(firstPromptPaste, []byte{0x0D}), "typed after all")
	})
	t.Run("one after the other, no report", func(t *testing.T) {
		p := setup(t)
		p.mark()
		for at := time.Duration(0); at <= heldTypeBy; at += PluginWatchEvery {
			sends(p)
			require.False(t, p.tick(at))
		}
		wantBytes(t, p.written(), nil, "between the owner's own")
		assert.Equal(t, notSent(), p.items())
	})
}

// Our own lines wait behind the first prompt: until its report, or until the
// owner was told that none came. They never go into our text left there.
func TestDeliver_WaitsForHeldPrompt(t *testing.T) {
	setup := func(t *testing.T) (*pluginStub, *Client, DeliverReq) {
		p := newPluginStub(t, true, firstPrompt)
		p.runStarted()
		cl := p.hub()
		r := p.phoneReq("Ask #7 answered")
		wantOutcome(t, p.deliver(cl, r, noCheck(t)), OutcomeHeld, HeldPromptHasText) // before the first look
		p.mark()
		p.draws(drawnScreen)
		return p, cl, r
	}
	t.Run("until the report", func(t *testing.T) {
		p, cl, r := setup(t)
		require.False(t, p.tick(2*time.Second))
		wantBytes(t, p.written(), cat(firstPromptPaste, []byte{0x0D}), "the first prompt first")
		wantOutcome(t, p.deliver(cl, r, noCheck(t)), OutcomeHeld, HeldPromptHasText)
		p.report(firstPrompt)
		require.False(t, p.tick(4*time.Second))
		wantOutcome(t, p.deliver(cl, r, nil), OutcomeSubmitted, "")
		wantBytes(t, p.written(), cat(paste("Ask #7 answered"), []byte{0x0D}), "then the line")
	})
	t.Run("until a lost report is told", func(t *testing.T) {
		p, cl, r := setup(t)
		require.False(t, p.tick(2*time.Second))
		require.False(t, p.tick(2*time.Second+heldReportBy))
		require.Equal(t, notSent(), p.items())
		p.written()
		wantOutcome(t, p.deliver(cl, r, nil), OutcomeSubmitted, "")
	})
	t.Run("never into our text left there", func(t *testing.T) {
		p, cl, r := setup(t)
		p.hook.during = func() { p.desktop.typeChunks([]byte("x")) }
		require.False(t, p.tick(2*time.Second))
		p.hook.during = nil
		require.False(t, p.tick(time.Minute))
		p.written()
		wantOutcome(t, p.deliver(cl, r, noCheck(t)), OutcomeHeld, HeldPromptHasText)
		wantBytes(t, p.written(), nil, "over the first prompt")
	})
	t.Run("while it was not typed, told or not", func(t *testing.T) {
		p, cl, r := setup(t)
		p.draws("\x1b[?1049l")
		require.False(t, p.tick(heldTypeBy))
		require.Equal(t, notSent(), p.items())
		p.written()
		wantOutcome(t, p.deliver(cl, r, noCheck(t)), OutcomeHeld, HeldPromptHasText)
	})
	const typed = 2 * time.Second
	fails := func() error { return errors.New("database is locked") }
	t.Run("at most 10 s behind the Return, the item not stored", func(t *testing.T) {
		p, cl, r := setup(t)
		p.store.before["park"] = fails
		require.False(t, p.tick(typed))
		require.False(t, p.tick(typed+heldReportBy-time.Millisecond))
		wantOutcome(t, p.deliver(cl, r, noCheck(t)), OutcomeHeld, HeldPromptHasText)
		require.False(t, p.tick(typed+heldReportBy))
		p.written()
		wantOutcome(t, p.deliver(cl, r, nil), OutcomeSubmitted, "")
	})
	t.Run("at most 10 s behind the Return, the row not read", func(t *testing.T) {
		p, cl, r := setup(t)
		require.False(t, p.tick(typed))
		p.store.before["read"] = fails
		require.False(t, p.tick(typed+heldReportBy-time.Millisecond))
		wantOutcome(t, p.deliver(cl, r, noCheck(t)), OutcomeHeld, HeldPromptHasText)
		require.False(t, p.tick(typed+heldReportBy))
		p.written()
		wantOutcome(t, p.deliver(cl, r, nil), OutcomeSubmitted, "")
	})
	t.Run("at most 10 s behind the Return, the prompt not cleared", func(t *testing.T) {
		p := newPluginStub(t, false, firstPrompt)
		p.store.before["clear"] = fails
		p.runStarted()
		p.draws(drawnScreen)
		require.False(t, p.tick(pluginGrace))
		cl, r := p.hub(), p.phoneReq("hi")
		wantOutcome(t, p.deliver(cl, r, noCheck(t)), OutcomeHeld, HeldPromptHasText)
		require.False(t, p.tick(pluginGrace+heldReportBy))
		p.written()
		wantOutcome(t, p.deliver(cl, r, nil), OutcomeSubmitted, "")
		assert.Empty(t, p.items(), "it was sent")
	})
	// A line sets the agent to work: none goes in while nobody could tell that
	// something checks it.
	t.Run("a database that never opens", func(t *testing.T) {
		p := newPluginStub(t, false, "")
		open := p.w.open
		p.w.store = nil
		p.w.open = func() (PluginWatchStore, error) { return nil, errors.New("no watch columns yet") }
		cl, r := p.hub(), p.phoneReq("hi")
		require.False(t, p.tick(heldReportBy))
		require.False(t, p.tick(time.Hour))
		wantOutcome(t, p.deliver(cl, r, noCheck(t)), OutcomeHeld, HeldPromptHasText)

		// It opens after all, on a row that holds a prompt.
		p.w.open = open
		p.hold(firstPrompt)
		require.False(t, p.tick(time.Hour+PluginWatchEvery))
		wantOutcome(t, p.deliver(cl, r, noCheck(t)), OutcomeHeld, HeldPromptHasText)
	})
	t.Run("covered and silent, then not read", func(t *testing.T) {
		p := newPluginStub(t, true, "")
		p.runStarted()
		p.store.before["read"] = fails
		require.False(t, p.tick(time.Hour))
		wantOutcome(t, p.deliver(p.hub(), p.phoneReq("hi"), noCheck(t)), OutcomeHeld, HeldPromptHasText)
	})
	for name, covered := range map[string]bool{"marked, then not read": true, "not covered, then not read": false} {
		t.Run(name, func(t *testing.T) {
			p := newPluginStub(t, covered, firstPrompt)
			p.runStarted()
			if covered {
				p.mark()
			}
			require.False(t, p.tick(typed))
			p.store.before["read"] = fails
			cl, r := p.hub(), p.phoneReq("hi")
			require.False(t, p.tick(typed+time.Minute-time.Millisecond))
			wantOutcome(t, p.deliver(cl, r, noCheck(t)), OutcomeHeld, HeldPromptHasText)
			require.False(t, p.tick(typed+time.Minute))
			wantOutcome(t, p.deliver(cl, r, nil), OutcomeSubmitted, "")
		})
	}
	t.Run("covered later and silent", func(t *testing.T) {
		p := newPluginStub(t, false, "")
		p.runStarted()
		cl, r := p.hub(), p.phoneReq("hi")
		p.arm(t)
		require.False(t, p.tick(typed))
		wantOutcome(t, p.deliver(cl, r, noCheck(t)), OutcomeHeld, HeldPromptHasText)
		p.mark()
		require.False(t, p.tick(2*typed))
		wantOutcome(t, p.deliver(cl, r, nil), OutcomeSubmitted, "")
	})
	t.Run("a session with none", func(t *testing.T) {
		p := newPluginStub(t, false, "")
		require.False(t, p.tick(0))
		wantOutcome(t, p.deliver(p.hub(), p.phoneReq("hi"), nil), OutcomeSubmitted, "")
	})
}

// A launch through the host starts the watch and offers the feature; a host
// without the watch offers none.
func TestPluginWatch_RunsForALaunch(t *testing.T) {
	d := watchTestDB(t, t.TempDir())
	wb, err := d.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	_, err = d.Exec(`INSERT INTO terminal_sessions (id, project_id, title, folder_path, kind, agent_session_id, held_prompt)
		VALUES (1, ?, 'acme', '/tmp/acme', 'opencode', ?, ?)`, wb, pluginSession, firstPrompt)
	require.NoError(t, err)
	store := &watchDB{DB: d, before: map[string]func() error{}, closed: make(chan struct{})}
	path, srv := startHost(t, Options{Logf: t.Logf, pluginWatchEvery: 5 * time.Millisecond, settle: (&pauseLog{}).record,
		PluginWatch: func(p string) (PluginWatchStore, error) {
			assert.Equal(t, "/work/watchtower.db", p)
			return store, nil
		}})
	c := dial(t, path)
	c.send(Launch, LaunchReq{Row: 1, Run: "r1", Executable: "/bin/sh", Cwd: os.TempDir(), Cols: 80, Rows: 24, Agent: "opencode",
		Args:  []string{"-c", `stty raw -echo; printf '\033[?2004h\033[?1049h\033[?25h'; exec cat`},
		Watch: &WatchSpec{Agent: "opencode", Database: "/work/watchtower.db"}})
	c.expect(Launched)
	st := &stubSession{t: t, srv: srv, path: path, desktop: c, sess: srv.lookup(1, "r1")}
	t.Cleanup(func() { _ = syscall.Kill(-st.sess.pid, syscall.SIGKILL); <-store.closed })
	require.NoError(t, d.StartHookPluginRun(1, pluginSession, time.Now()))
	require.NoError(t, d.RecordHookPluginHeartbeat(1, wb, pluginSession, time.Now(), ""))
	st.waitRing(string(firstPromptPaste) + "\r")

	cl := st.hub()
	assert.True(t, cl.Supports(FeaturePluginWatch))
	old, _ := startHost(t, Options{})
	oldClient, err := Dial(ctxT(t), old)
	require.NoError(t, err)
	t.Cleanup(func() { _ = oldClient.Close() })
	assert.False(t, oldClient.Supports(FeaturePluginWatch))
}

// watchedStub prints whether the run's hooks may say that its host watches it.
const watchedStub = `if [ -n "$WATCHTOWER_RUN_TOKEN" ] && [ "$WATCHTOWER_RUN_WATCHED" = "$WATCHTOWER_RUN_TOKEN" ]; then printf 'ready<watched>'; else printf 'ready<%s>' "${WATCHTOWER_RUN_WATCHED-unset}"; fi; exec cat`

// Only a run whose plugin the host watches is told so, whatever the app's own
// environment carries from an outer run.
func TestLaunchTellsAWatchedRun(t *testing.T) {
	watching := Options{Logf: t.Logf, PluginWatch: func(string) (PluginWatchStore, error) { return nil, errors.New("no database") }}
	spec := &WatchSpec{Agent: "opencode", Database: "/work/watchtower.db"}
	for name, tc := range map[string]struct {
		opts  Options
		agent string
		watch *WatchSpec
		want  string
	}{
		"watched":                   {watching, "opencode", spec, "watched"},
		"a host without the watch":  {Options{}, "opencode", spec, "unset"},
		"an agent without a plugin": {watching, "claude", nil, "unset"},
		"a shell":                   {watching, "", nil, "unset"},
	} {
		t.Run(name, func(t *testing.T) {
			path, srv := startHost(t, tc.opts)
			c := dial(t, path)
			c.send(Launch, LaunchReq{Row: 1, Run: "r1", Executable: "/bin/sh", Cwd: os.TempDir(), Cols: 80, Rows: 24, Agent: tc.agent,
				Args: []string{"-c", watchedStub}, Watch: tc.watch, Env: []string{"PATH=/usr/bin:/bin", RunWatchedEnv + "=" + markToken}})
			c.expect(Launched)
			t.Cleanup(func() { reap(t, path, SessionInfo{Row: 1, Run: "r1", Pid: srv.lookup(1, "r1").pid}) })
			out := c.outputUntil(func(s string) bool { return strings.Contains(s, ">") })
			assert.Contains(t, out, "ready<"+tc.want+">")
		})
	}
}

// A host of an older build passes on what the app's environment carries, with
// a fresh token of its own: that is no watched run.
func TestRunWatched(t *testing.T) {
	for name, tc := range map[string]struct {
		env  map[string]string
		want bool
	}{
		"watched":                {map[string]string{RunTokenEnv: "a", RunWatchedEnv: "a"}, true},
		"another run's variable": {map[string]string{RunTokenEnv: "b", RunWatchedEnv: "a"}, false},
		"an older host":          {map[string]string{RunTokenEnv: "a"}, false},
		"no host":                {nil, false},
	} {
		assert.Equal(t, tc.want, RunWatched(func(k string) string { return tc.env[k] }), name)
	}
}

// TestRunIDNamesTheRunNotItsToken: two runs have two ids, one run has one,
// and the stored id does not hold the token.
func TestRunIDNamesTheRunNotItsToken(t *testing.T) {
	id := func(token string) string {
		return RunID(func(name string) string { return map[string]string{RunTokenEnv: token}[name] })
	}
	assert.Empty(t, id(""), "no host started it")
	assert.Equal(t, id("first-run"), id("first-run"))
	assert.NotEqual(t, id("first-run"), id("second-run"))
	assert.NotContains(t, id("first-run"), "first-run")
}
