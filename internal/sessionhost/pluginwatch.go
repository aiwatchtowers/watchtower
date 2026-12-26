package sessionhost

import (
	"context"
	"errors"
	"os"
	"time"

	"watchtower/internal/agentkind"
	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/logredact"
)

// The plugin watch (spec 2026-12-26-opencode-watchman-design §3): an agent
// whose hooks a plugin of ours runs works on unchecked when the plugin did not
// load or its guard stopped answering. The session host, which lives as long
// as the run, reads the plugin's mark on the row and stops such a session when
// an arming covers it. It also types the first prompt a covered launch left on
// the row (terminal_sessions.held_prompt), once the plugin has answered.
//
// Its clocks count from the first look that sees the run's own start on the
// row, written right before the agent starts: until then a setup command or a
// login profile runs, for as long as it needs, and nothing goes unchecked.

// PluginWatchEvery is how often the watch reads its row.
const PluginWatchEvery = 2 * time.Second

const (
	// pluginGrace is how long after the run's start the plugin may stay silent.
	pluginGrace = 20 * time.Second
	// heldTypeBy is how long after the run's start the owner is told that the
	// first prompt could not be typed.
	heldTypeBy = 60 * time.Second
	// heldReportBy is how long after its Return the agent has to report a
	// prompt, the first one or the owner's own.
	heldReportBy = 10 * time.Second
	// stopReasonTicks is how many ticks the reason of a stop is tried again
	// after the run ended.
	stopReasonTicks = 15
)

// The DEC modes that say OpenCode's input box is drawn: the alternate screen
// and a visible cursor. A paste before that is lost without a trace.
const (
	altScreenMode     = 1049
	visibleCursorMode = 25
)

// PluginWatchStore is the database side of the watch (*db.DB).
type PluginWatchStore interface {
	PluginRunOf(id int64) (db.PluginRun, error)
	ParkHeldPrompt(id int64, at time.Time) error
	ClearTypedHeldPrompt(id int64, start string, sent bool, at time.Time) (done bool, err error)
	RecordPluginStop(id int64, start, why string, at time.Time) error
	ClearHookPluginMark(id int64, start string) error
	Close() error
}

// pluginWatch watches one run. Its fields belong to the goroutine of run; a
// delivery reads session.linesWait only.
type pluginWatch struct {
	s     *Server
	sess  *session
	open  func() (PluginWatchStore, error)
	store PluginWatchStore // nil until it opened
	// lostFile is the plugin's own word that its guard no longer answers; ""
	// for an agent without one.
	lostFile string
	// running is how long the host has run since launched: a Mac asleep does
	// not count.
	running  func() time.Duration
	launched time.Time
	logged   map[string]bool

	// seen: the row was read once.
	seen bool
	// began: a look saw this run's own start, at beganAt of running().
	began   bool
	beganAt time.Duration
	// ownerSubmits is the session's count of the owner's Returns at the last
	// look, ownerSentAt the running() of the look that saw it grow.
	ownerSubmits int
	ownerSentAt  time.Duration

	// pasted: the first prompt went into the terminal, once per run.
	pasted   bool
	pastedAt time.Duration // running() after the Return, or when it was left out
	// left: it was pasted and its Return left out.
	left bool
	// parked: the owner was told the prompt still held was not sent.
	parked bool
	// owed: it was typed without the plugin, which then reports nothing, so
	// the watch takes it off the row itself, and has not yet. owedStart is the
	// row's run then.
	owed      bool
	owedStart string
	// stopped is the reason of a stop not written yet; "" = none.
	stopped      string
	stoppedStart string
}

// newPluginWatch is the watch of req's run, nil for one that needs none. The
// session is not visible to deliveries yet: they wait until the watch has read
// the row.
func (s *Server) newPluginWatch(req LaunchReq, sess *session) *pluginWatch {
	if s.opts.PluginWatch == nil || req.Watch == nil || req.Watch.Database == "" || !agentkind.Kind(req.Watch.Agent).HookPlugin() {
		return nil
	}
	w := &pluginWatch{s: s, sess: sess, logged: map[string]bool{}, launched: time.Now(),
		open: func() (PluginWatchStore, error) { return s.opts.PluginWatch(req.Watch.Database) }}
	// The monotonic clock stands still while the machine sleeps.
	w.running = func() time.Duration { return time.Since(w.launched) }
	if h, err := harness.Lookup(harness.ID(req.Watch.Agent)); err == nil {
		if g, ok := harness.As[harness.GuardLossReporter](h); ok {
			w.lostFile = g.GuardLostFile(harness.SessionDir(req.Watch.Database, req.Row))
		}
	}
	sess.linesWait = true
	return w
}

// run ticks until the run ends. A reason still owed then is tried for
// stopReasonTicks more.
func (w *pluginWatch) run(ctx context.Context, every time.Duration) {
	defer func() {
		if w.store != nil {
			_ = w.store.Close() // nothing is left to write
		}
	}()
	t := time.NewTicker(every)
	defer t.Stop()
	for !w.tick() {
		select {
		case <-ctx.Done():
			for i := 0; w.stopped != "" && i < stopReasonTicks; i++ {
				<-t.C
				w.recordStop()
			}
			return
		case <-t.C:
		}
	}
}

// tick is one look at the row; done ends the watch. A database that does not
// answer is asked again on the next tick, and nothing is stopped on a guess.
func (w *pluginWatch) tick() (done bool) {
	if w.stopped != "" {
		w.recordStop()
		return w.stopped == ""
	}
	// Our own lines wait for no database: not behind a prompt already typed,
	// nor behind one nobody could read.
	if w.reportDue() || !w.seen && w.running() >= heldReportBy {
		w.setLinesWait(false)
	}
	// Before the read: the report of a Return counted here may be in it.
	w.ownerSent()
	r, err := w.read()
	if errors.Is(err, db.ErrTerminalSessionNotFound) {
		w.setLinesWait(false)
		return true
	}
	if err != nil {
		w.logOnce("reading the row", err)
		return false
	}
	if why := w.nothingChecks(r); why != "" {
		return w.stop(why)
	}
	if r.Mark != "" && w.guardLost() { // not covered: a hand-over must refuse it
		if err := w.store.ClearHookPluginMark(w.sess.key.row, r.Start); err != nil {
			w.logOnce("clearing the plugin's mark", err)
		}
		r.Mark = ""
	}
	w.firstPrompt(r)
	return false
}

func (w *pluginWatch) read() (db.PluginRun, error) {
	if w.store == nil {
		store, err := w.open()
		if err != nil {
			return db.PluginRun{}, err
		}
		w.store = store
	}
	r, err := w.store.PluginRunOf(w.sess.key.row)
	if err != nil {
		return r, err //nolint:wrapcheck // the db names the row
	}
	w.seen = true
	if !w.began && r.Start != "" && r.Start >= db.AgentStateStamp(w.sess.startedAt) {
		w.began, w.beganAt = true, w.running()
	}
	return r, nil
}

// ran is how long the agent of this run has run, 0 before it started.
func (w *pluginWatch) ran() time.Duration {
	if !w.began {
		return 0
	}
	return w.running() - w.beganAt
}

// ownerSent notes whether the owner sent something since the last look.
func (w *pluginWatch) ownerSent() {
	if n := w.sess.ownerSubmits(); n != w.ownerSubmits {
		w.ownerSubmits, w.ownerSentAt = n, w.running()
	}
}

// reportDue: the report of the first prompt typed here had its time.
func (w *pluginWatch) reportDue() bool {
	return w.pasted && w.running()-w.pastedAt >= heldReportBy
}

// marked: the plugin answered in this run. A mark of the run before it, still
// on the row until this one marks itself, does not count, and a mark taken
// back is silence again.
func (w *pluginWatch) marked(r db.PluginRun) bool { return r.MarkedSince(w.sess.startedAt) }

// nothingChecks is why a covered session must stop now, "" to let it run.
func (w *pluginWatch) nothingChecks(r db.PluginRun) string {
	if !w.began {
		return ""
	}
	return PluginStopReason(r, w.sess.startedAt, w.ran(), w.guardLost())
}

// PluginStopReason is why the watch stops the run launched at launched, whose
// agent has run for running, whose row reads r and whose plugin says its guard is lost
// or not; "" to let it run. A session no arming covers always runs
// (WATCHMAN-04).
func PluginStopReason(r db.PluginRun, launched time.Time, running time.Duration, guardLost bool) string {
	switch {
	case !r.Covered:
		return ""
	case guardLost:
		return db.PluginLostStop
	case !r.MarkedSince(launched) && running >= pluginGrace:
		return db.PluginSilentStop
	}
	return ""
}

// guardLost: the plugin of this run says its guard no longer answers. A file
// older than the launch is an earlier run's.
func (w *pluginWatch) guardLost() bool {
	if w.lostFile == "" {
		return false
	}
	st, err := os.Stat(w.lostFile)
	return err == nil && !st.ModTime().Before(w.sess.startedAt)
}

// stop stops this run as the owner's Stop does and then writes the reason: a
// host that dies in between leaves a stopped session, never a running one that
// reads as stopped. The row is read again first, for a take-back meanwhile. A
// stop that fails is tried again on the next tick.
func (w *pluginWatch) stop(why string) (done bool) {
	r, err := w.read()
	if err != nil {
		w.logOnce("reading the row", err)
		return false
	}
	if w.nothingChecks(r) == "" {
		return false
	}
	ours, err := w.sess.stopByWatch()
	if err != nil {
		w.logOnce("stopping the session", err)
		return false
	}
	if !ours {
		return false // the run is ending without us; its end ends the watch
	}
	w.stopped, w.stoppedStart = why, r.Start
	w.recordStop()
	return w.stopped == ""
}

// recordStop writes the reason of the watch's stop; stopped stays set while it
// is not written.
func (w *pluginWatch) recordStop() {
	err := w.store.RecordPluginStop(w.sess.key.row, w.stoppedStart, w.stopped, w.s.opts.Now())
	if err != nil && !errors.Is(err, db.ErrTerminalSessionNotFound) {
		w.logOnce("writing why the session was stopped", err)
		return
	}
	w.stopped = ""
}

// firstPrompt types the prompt the row holds as soon as it can, tells the
// owner when it does not get through, and lets our own lines in behind it. The
// agent's report ends it (db.ReportHeldPrompt); the watch does so itself only
// for one typed without the plugin.
func (w *pluginWatch) firstPrompt(r db.PluginRun) {
	if r.HeldPrompt == "" {
		w.parked = false
		w.setLinesWait(false)
		return
	}
	if !w.pasted && w.mayType(r) {
		w.typePrompt()
	}
	if w.owed {
		done, err := w.store.ClearTypedHeldPrompt(w.sess.key.row, w.owedStart, !w.left, w.s.opts.Now())
		if err != nil {
			w.logOnce("taking the first prompt off the row", err)
			w.setLinesWait(!w.reportDue())
			return
		}
		w.owed = false // not done: the plugin answered meanwhile and reports it
		if done {
			w.setLinesWait(false)
			return
		}
	}
	if !w.parked && (w.left || w.reportDue() || !w.pasted && w.ran() >= heldTypeBy) {
		if err := w.store.ParkHeldPrompt(w.sess.key.row, w.s.opts.Now()); err != nil {
			w.logOnce("telling the owner about the first prompt", err)
		} else {
			w.parked = true
		}
	}
	w.setLinesWait(!w.pasted || !w.parked && !w.reportDue())
}

// mayType: the plugin answered, or the session needs none and it stayed silent.
// Never while its events are lost: an agent at a dialog of its own then reads
// as any other (PROJ-12).
func (w *pluginWatch) mayType(r db.PluginRun) bool {
	return !r.EventsLost && (w.marked(r) || !r.Covered && w.began && w.ran() >= pluginGrace)
}

// typePrompt pastes the first prompt into a drawn, empty input box and submits
// it, as a line of ours: one paste, a pause, one Return. The row is read again
// right before each of the two: the session may be covered by now, have lost
// its events, or have begun with other words. After a Return of the owner's
// nothing is pasted for heldReportBy: its report may be on its way, and drops
// this prompt.
func (w *pluginWatch) typePrompt() {
	sess := w.sess
	if w.ownerSubmits > 0 && w.running()-w.ownerSentAt < heldReportBy || !sess.takesFirstPrompt() {
		return
	}
	r, err := w.read()
	if err != nil {
		w.logOnce("reading the row", err)
		return
	}
	if r.HeldPrompt == "" || !w.mayType(r) {
		return
	}
	// The space closes a list a short "/word" or "@word" opens, which would
	// take the Return.
	payload := PastePayload(PasteText(r.HeldPrompt, true, true) + " ")
	sess.wmu.Lock()
	sess.mu.Lock()
	if !sess.takesFirstPromptLocked() || sess.prompt.ownerSubmits != w.ownerSubmits {
		sess.mu.Unlock()
		sess.wmu.Unlock()
		return
	}
	sess.prompt.pasteLine(payload, true)
	sess.mu.Unlock()
	_, err = sess.ptmx.Write(payload)
	sess.wmu.Unlock()
	w.pasted, w.pastedAt = true, w.running()
	if err != nil { // only a closed PTY refuses a write: the session is gone
		sess.endPauseLocked()
		return
	}
	sess.event(EventPasted, false)
	w.s.opts.settle(settleFor(0, sess.profile))
	if w.s.opts.inPause != nil {
		w.s.opts.inPause()
	}
	now, err := w.read()
	if err != nil {
		w.logOnce("reading the row", err)
	}
	out := w.s.afterPause(sess, DeliverReq{Row: sess.key.row, Run: sess.key.run},
		DeliverCheckReplyMsg{Fresh: err == nil, CanSubmit: now.HeldPrompt == r.HeldPrompt && w.mayType(now)})
	w.pastedAt = w.running()
	w.left = out.Outcome == OutcomeTyped
	if out.Outcome != OutcomeNoSession && !w.marked(r) {
		w.owed, w.owedStart = true, r.Start
	}
}

// takesFirstPrompt: the input box is drawn and empty, and no dialog is over it.
func (s *session) takesFirstPrompt() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.takesFirstPromptLocked()
}

func (s *session) takesFirstPromptLocked() bool {
	return !s.exited && !s.reaped && !s.prompt.dialog && !s.prompt.holdsText() &&
		s.modes.On(altScreenMode) && s.modes.On(visibleCursorMode) && s.modes.On(bracketedPasteMode)
}

func (s *session) ownerSubmits() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.prompt.ownerSubmits
}

func (w *pluginWatch) setLinesWait(on bool) {
	w.sess.mu.Lock()
	defer w.sess.mu.Unlock()
	w.sess.linesWait = on
}

// heldPromptFirst: a line of ours has to wait behind the row's first prompt.
func (s *session) heldPromptFirst() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.linesWait
}

// logOnce logs what failed the first time only: the watch tries again on every
// tick.
func (w *pluginWatch) logOnce(what string, err error) {
	if w.logged[what] {
		return
	}
	w.logged[what] = true
	w.s.opts.Logf("session-host: plugin watch: session %d: %s: %s", w.sess.key.row, what, logredact.Text(err.Error()))
}
