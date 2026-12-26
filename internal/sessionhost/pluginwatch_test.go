package sessionhost

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/harness/opencode"
	"watchtower/internal/harness/opencode/opencodetest"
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

func (s *watchDB) ClearTypedHeldPrompt(id int64, start string, sent bool, at time.Time) (bool, error) {
	if err := s.call("clear"); err != nil {
		return false, err
	}
	return s.DB.ClearTypedHeldPrompt(id, start, sent, at)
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
	opencodetest.Guarded(t)
	p := &pluginStub{hook: &pauseHook{}, ws: t.TempDir()}
	p.db = watchTestDB(t, p.ws)
	p.store = &watchDB{DB: p.db, before: map[string]func() error{}}
	var err error
	p.wb, err = p.db.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	_, err = p.db.Exec(`INSERT INTO terminal_sessions (id, project_id, title, folder_path, kind, agent_session_id)
		VALUES (1, ?, 'acme', '/tmp/acme', 'opencode', ?)`, p.wb, pluginSession)
	require.NoError(t, err)
	if prompt != "" {
		require.NoError(t, p.db.HoldPrompt(t.Context(), 1, prompt))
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
	p.w = p.srv.newPluginWatch(LaunchReq{Row: 1, Watch: &WatchSpec{Agent: "opencode", Database: p.dbPath()}}, p.sess)
	require.NotNil(p.t, p.w)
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

// runStarted is `workbench run-started` of this run; mark is its plugin's hello.
func (p *pluginStub) runStarted() {
	p.t.Helper()
	require.NoError(p.t, p.db.StartHookPluginRun(1, pluginSession, time.Now()))
}

func (p *pluginStub) mark() {
	p.t.Helper()
	require.NoError(p.t, p.db.RecordHookPluginHeartbeat(1, p.wb, pluginSession, time.Now(), ""))
	require.True(p.t, p.w.marked(p.run()), "the hello did not mark the run")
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
	p.draws(drawnScreen)
	require.False(t, p.tick(2*time.Second))
	wantBytes(t, p.written(), nil, "on the last run's mark")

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

// An hour of wall clock passed while the host ran five seconds: the Mac slept.
func TestPluginWatch_Sleep(t *testing.T) {
	now := time.Now()
	p := newPluginStubOn(t, true, firstPrompt, Options{Now: func() time.Time { return now }})
	now = now.Add(time.Hour)
	require.False(t, p.tick(5*time.Second))
	p.wantRunning()
	assert.Empty(t, p.items())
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
	t.Run("a session with none", func(t *testing.T) {
		p := newPluginStub(t, false, "")
		require.False(t, p.tick(0))
		wantOutcome(t, p.deliver(p.hub(), p.phoneReq("hi"), nil), OutcomeSubmitted, "")
	})
}

// A launch through the host starts the watch and offers the feature; a host
// without the watch offers none.
func TestPluginWatch_RunsForALaunch(t *testing.T) {
	opencodetest.Guarded(t)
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
