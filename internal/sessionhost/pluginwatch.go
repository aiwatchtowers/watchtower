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
	// linesUnreadBy is how long our own lines still wait after the last look
	// that found the session checked or not covered, when no later one
	// succeeded: longer than any lock on the database is held.
	linesUnreadBy = 60 * time.Second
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
	MarkHeldPromptTyped(id int64, start, text string) error
	ClearTypedHeldPrompt(id int64, start, text string, sent bool, at time.Time) (done, other bool, err error)
	RecordPluginStop(id int64, start, why string, at time.Time) error
	ClearHookPluginMark(id int64, start string) error
	Close() error
}

// pluginWatch watches one run. Its fields belong to the goroutine of run; a
// delivery reads session.linesWait only.
type pluginWatch struct {
	s     *Server
	sess  *session
	row   int64
	open  func() (PluginWatchStore, error)
	store PluginWatchStore // nil until it opened
	// lostFile is the plugin's own word that its guard no longer answers; ""
	// for an agent without one. lostBefore is its time before the launch, zero
	// for no file: a file with another time is this run's.
	lostFile   string
	lostBefore time.Time
	// running is how long the host has run since launched: a Mac asleep does
	// not count.
	running  func() time.Duration
	launched time.Time
	logged   map[string]bool

	// before is the run start the row held before this run's process existed;
	// known false: it could not be read.
	before string
	known  bool
	// began: a look saw this run's own start, at beganAt of running().
	began   bool
	beganAt time.Duration
	start   string // what this run wrote then
	// checked: the last look that succeeded, at lookedAt, found the session
	// marked or not covered.
	checked  bool
	lookedAt time.Duration
	// mustStop: a look found that the session must stop, and it still runs: no
	// line goes in until a look finds no reason to.
	mustStop bool
	// submits is the session's count of Returns, the owner's and ours, at the
	// last look, sentAt the running() of the look that saw it grow.
	submits int
	sentAt  time.Duration

	// pasted: the first prompt went into the terminal, once per run.
	pasted   bool
	text     string        // what was pasted
	pastedAt time.Duration // running() after the Return, or when it was left out
	// left: it was pasted and its Return left out.
	left bool
	// parked: the owner was told the prompt still held was not sent.
	parked bool
	// owed: it was typed without the plugin, which then reports nothing, so
	// the watch takes it off the row itself, and has not yet.
	owed bool
	// stopped is the reason of a stop not written yet; "" = none.
	stopped      string
	stoppedStart string
}

// newPluginWatch is the watch of the run req is about to start, nil for one
// that needs none. Called before the process exists, so what it reads here is
// the last run's: any other start or guard-lost file is this one's, whatever
// the wall clock did meanwhile.
func (s *Server) newPluginWatch(req LaunchReq) *pluginWatch {
	if s.opts.PluginWatch == nil || req.Watch == nil || req.Watch.Database == "" || !agentkind.Kind(req.Watch.Agent).HookPlugin() {
		return nil
	}
	w := &pluginWatch{s: s, row: req.Row, logged: map[string]bool{},
		open: func() (PluginWatchStore, error) { return s.opts.PluginWatch(req.Watch.Database) }}
	if h, err := harness.Lookup(harness.ID(req.Watch.Agent)); err == nil {
		if g, ok := harness.As[harness.GuardLossReporter](h); ok {
			w.lostFile = g.GuardLostFile(harness.SessionDir(req.Watch.Database, req.Row))
			w.lostBefore = w.lostAt()
		}
	}
	r, err := w.look()
	if err != nil {
		w.logOnce("reading the row before the launch", err)
		return w
	}
	w.before, w.known = r.Start, true
	return w
}

// bind gives the watch its session, which no delivery sees yet: they wait
// until the watch has read the row.
func (w *pluginWatch) bind(sess *session) {
	w.sess, w.launched = sess, time.Now()
	// The monotonic clock stands still while the machine sleeps.
	w.running = func() time.Duration { return time.Since(w.launched) }
	sess.linesWait = true
}

func (w *pluginWatch) close() {
	if w != nil && w.store != nil {
		_ = w.store.Close() // nothing is left to write
	}
}

// run ticks until the run ends. A reason still owed then is tried for
// stopReasonTicks more.
func (w *pluginWatch) run(ctx context.Context, every time.Duration) {
	defer w.close()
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
	// Before the read: the report of a Return counted here may be in it.
	w.countSubmits()
	r, err := w.read()
	if errors.Is(err, db.ErrTerminalSessionNotFound) {
		// Gone, or marked for deletion, which a close takes back when a new run
		// began meanwhile: the end of the run ends the watch, not this.
		w.setLinesWait(true)
		return false
	}
	if err != nil {
		w.logOnce("reading the row", err)
		w.linesUnread()
		return false
	}
	if why := w.nothingChecks(r); why != "" {
		if w.stop(why) {
			return true
		}
		w.mustStop = true // or taken back meanwhile: the next look says
		w.setLinesWait(true)
		return false
	}
	w.mustStop = false
	if w.marked(r) && w.guardLost() { // not covered: a hand-over must refuse it
		if err := w.store.ClearHookPluginMark(w.row, w.start); err != nil {
			w.logOnce("clearing the plugin's mark", err)
		}
		r.Mark = ""
	}
	w.firstPrompt(r)
	return false
}

func (w *pluginWatch) look() (db.PluginRun, error) {
	if w.store == nil {
		store, err := w.open()
		if err != nil {
			return db.PluginRun{}, err
		}
		w.store = store
	}
	return w.store.PluginRunOf(w.row) //nolint:wrapcheck // the db names the row
}

func (w *pluginWatch) read() (db.PluginRun, error) {
	r, err := w.look()
	if err != nil {
		return r, err
	}
	if !w.began && w.starts(r.Start) {
		w.began, w.beganAt, w.start = true, w.running(), r.Start
	}
	w.checked, w.lookedAt = !r.Covered || w.marked(r), w.running()
	return r, nil
}

// starts: start on the row is this run's. By the clock only when the row could
// not be read before the launch.
func (w *pluginWatch) starts(start string) bool {
	if start == "" {
		return false
	}
	if w.known {
		return start != w.before
	}
	return start >= db.AgentStateStamp(w.sess.startedAt)
}

// ran is how long the agent of this run has run, 0 before it started.
func (w *pluginWatch) ran() time.Duration {
	if !w.began {
		return 0
	}
	return w.running() - w.beganAt
}

// countSubmits notes whether anything was sent since the last look, by the
// owner or by us.
func (w *pluginWatch) countSubmits() {
	if n := w.sess.submits(); n != w.submits {
		w.submits, w.sentAt = n, w.running()
	}
}

// reportDue: the report of the first prompt typed here had its time.
func (w *pluginWatch) reportDue() bool {
	return w.pasted && w.running()-w.pastedAt >= heldReportBy
}

// marked: the plugin answered in this run. A mark of another run, such as the
// one before until this one marks itself, does not count, and a mark or a start
// taken back is silence again.
func (w *pluginWatch) marked(r db.PluginRun) bool { return r.MarkedIn(w.start) }

// nothingChecks is why a covered session must stop now, "" to let it run.
func (w *pluginWatch) nothingChecks(r db.PluginRun) string {
	if !w.began {
		return ""
	}
	return PluginStopReason(r, w.start, w.ran(), w.guardLost())
}

// PluginStopReason is why the watch stops the run that wrote start on its row,
// whose agent has run for running, whose row reads r and whose plugin says its
// guard is lost or not; "" to let it run. A session no arming covers always runs
// (WATCHMAN-04).
func PluginStopReason(r db.PluginRun, start string, running time.Duration, guardLost bool) string {
	switch {
	case !r.Covered:
		return ""
	case guardLost:
		return db.PluginLostStop
	case !r.MarkedIn(start) && running >= pluginGrace:
		return db.PluginSilentStop
	}
	return ""
}

// guardLost: the plugin of this run says its guard no longer answers. A file
// that was there before the launch is an earlier run's.
func (w *pluginWatch) guardLost() bool {
	at := w.lostAt()
	return !at.IsZero() && !at.Equal(w.lostBefore)
}

// lostAt is the time of the plugin's guard-lost file, zero for none.
func (w *pluginWatch) lostAt() time.Time {
	if w.lostFile == "" {
		return time.Time{}
	}
	st, err := os.Stat(w.lostFile)
	if err != nil {
		return time.Time{}
	}
	return st.ModTime()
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
	w.stopped, w.stoppedStart = why, w.start
	if r.Start == "" { // cleared under this run; no other has the row
		w.stoppedStart = ""
	}
	w.recordStop()
	return w.stopped == ""
}

// recordStop writes the reason of the watch's stop; stopped stays set while it
// is not written.
func (w *pluginWatch) recordStop() {
	err := w.store.RecordPluginStop(w.row, w.stoppedStart, w.stopped, w.s.opts.Now())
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
		w.setLinesWait(!w.checked && !w.reportDue())
		return
	}
	if !w.pasted && w.mayType(r) {
		w.typePrompt()
	}
	if w.owed {
		done, other, err := w.store.ClearTypedHeldPrompt(w.row, w.start, w.text, !w.left, w.s.opts.Now())
		if err != nil {
			w.logOnce("taking the first prompt off the row", err)
			w.setLinesWait(!w.reportDue())
			return
		}
		// Neither: the plugin answered meanwhile and reports it. Another text
		// is one of a launch being refused, which puts ours back.
		w.owed = other
		if done {
			w.setLinesWait(false)
			return
		}
	}
	if !w.parked && (w.left || w.reportDue() || !w.pasted && w.ran() >= heldTypeBy) {
		if err := w.store.ParkHeldPrompt(w.row, w.s.opts.Now()); err != nil {
			w.logOnce("telling the owner about the first prompt", err)
		} else {
			w.parked = true
		}
	}
	w.setLinesWait(!w.reportDue() && (!w.checked || !w.pasted || !w.parked))
}

// linesUnread says whether our own lines wait after a look that failed. For as
// long as it lasts when the session must stop; else never longer than
// heldReportBy behind a prompt typed here. Without one, only a look that
// found the session checked, or not covered, lets them go, linesUnreadBy later
// at most: a line sets the agent to work, and nothing may be checking it.
func (w *pluginWatch) linesUnread() {
	if w.mustStop {
		return
	}
	if w.reportDue() || w.checked && w.running()-w.lookedAt >= linesUnreadBy {
		w.setLinesWait(false)
	}
}

// mayType: the row is this run's, and the plugin answered, or the session needs
// none and it stayed silent. Never into a permission dialog, nor while its
// events are lost: an agent at a dialog then reads as any other (PROJ-12).
func (w *pluginWatch) mayType(r db.PluginRun) bool {
	return w.began && r.Start == w.start && !r.EventsLost && !r.Approval && (r.Mark != "" || !r.Covered && w.ran() >= pluginGrace)
}

// typePrompt pastes the first prompt into a drawn, empty input box and submits
// it, as a line of ours: one paste, a pause, one Return. The row is read again
// right before each of the two: the session may be covered by now, have lost
// its events, or have begun with other words. After any Return, the owner's or
// one behind a line of ours, nothing is pasted for heldReportBy: its report may
// be on its way, and drops this prompt.
func (w *pluginWatch) typePrompt() {
	sess := w.sess
	if w.submits > 0 && w.running()-w.sentAt < heldReportBy || !sess.takesFirstPrompt() {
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
	if !sess.takesFirstPromptLocked() || sess.prompt.submits != w.submits {
		sess.mu.Unlock()
		sess.wmu.Unlock()
		return
	}
	sess.prompt.pasteLine(payload, true)
	sess.mu.Unlock()
	_, err = sess.ptmx.Write(payload)
	sess.wmu.Unlock()
	w.pasted, w.text, w.pastedAt = true, r.HeldPrompt, w.running()
	if err != nil { // only a closed PTY refuses a write: the session is gone
		sess.endPauseLocked()
		return
	}
	sess.event(EventPasted, false)
	// Before the Return, so no report comes first. Not stored: a command that
	// was sent is told to the owner as not sent.
	if err := w.store.MarkHeldPromptTyped(w.row, w.start, w.text); err != nil {
		w.logOnce("noting the first prompt as typed", err)
	}
	w.s.opts.settle(settleFor(0, sess.profile))
	if w.s.opts.inPause != nil {
		w.s.opts.inPause()
	}
	now, err := w.read()
	if err != nil {
		w.logOnce("reading the row", err)
	}
	out := w.s.afterPause(sess, DeliverReq{Row: sess.key.row, Run: sess.key.run},
		DeliverCheckReplyMsg{Fresh: err == nil, CanSubmit: now.HeldPrompt == r.HeldPrompt && w.mayType(now),
			AnswersDialog: now.Approval})
	w.pastedAt = w.running()
	w.left = out.Outcome == OutcomeTyped
	if out.Outcome != OutcomeNoSession && !w.marked(r) {
		w.owed = true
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

func (s *session) submits() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.prompt.submits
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
	w.s.opts.Logf("session-host: plugin watch: session %d: %s: %s", w.row, what, logredact.Text(err.Error()))
}
