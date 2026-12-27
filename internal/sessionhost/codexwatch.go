package sessionhost

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"syscall"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/sessionagent"
	"watchtower/internal/sessionfeed"
)

// The codex rollout watch (spec 2026-11-05 §3.5, decision C, board #972):
// Codex fires no Stop on a failed turn and has no StopFailure hook, so the
// session host — which owns the terminal and outlives the app — reads each
// hosted codex session's rollout while its row reads `working`, and writes
// the failure (PROJ-11's Error state) or the interrupt (`waiting`) through
// the hooks' own write path. When it cannot read the rollout it marks the
// row not watched instead of leaving a silent `working`. It also reconciles
// a denied tool’s approval when the live TUI and its own rollout report the
// same turn failed (checkFailedApproval).

// CodexWatchEvery is how often a watch stats its rollout.
const CodexWatchEvery = 2 * time.Second

// CodexMissingGiveUp is how long a rollout may be missing before the row is
// marked not watched (`missing`); the app's bridge uses it too.
const CodexMissingGiveUp = 30 * time.Second

// codexUnreadableTicks is how many ticks in a row with an undecodable tail
// mark the row not watched (`unreadable`).
const codexUnreadableTicks = 3

// CodexUnreadableGiveUp is how long an unchanged rollout with an
// undecodable tail lasts before the row is marked not watched: the watch's
// codexUnreadableTicks, for the app's bridge, which keeps no ticks.
const CodexUnreadableGiveUp = codexUnreadableTicks * CodexWatchEvery

// codexStoreGiveUpTicks is how many ticks in a row whose database work
// failed mark the row `unreadable`, so a database that keeps failing never
// leaves a silent `working`. The watch goes on: an attached app learns
// `watched` only from Launched/Attached, so a watch that stopped would leave
// its run covered by nobody once the database recovers.
const codexStoreGiveUpTicks = int(CodexMissingGiveUp / CodexWatchEvery)

// CodexWatchStore is the database side of a watch: the row it reads each
// tick and the two writes. RecordTurn writes a failed or aborted turn the
// way the hooks do (recordAgentState, stamped with the rollout line's time;
// over working, or the exact approval snapshot for checkFailedApproval); SetIssue is db.SetAgentWatchIssue over the row as
// the tick read it (false on a repeat, when a guard held it back or when the
// row moved since). Close releases the store when the
// session ends.
type CodexWatchStore interface {
	Row(id int64) (db.CodexWatchRow, error)
	RecordTurn(row db.CodexWatchRow, turn sessionfeed.Turn) error
	SetIssue(seen db.CodexWatchRow, issue string, at time.Time) (bool, error)
	Close() error
}

// CodexWatch is one hosted session's rollout watch, for an agent kind whose
// turn ends are pulled (sessionagent.PullerOf).
type CodexWatch struct {
	row       int64
	kind      string
	store     CodexWatchStore
	codexHome string
	logf      func(format string, args ...any)
	locate    func(codexHome, sessionID, storedPath string) (string, bool)
	read      func(path string) (sessionfeed.Turn, error)
	// approvalFailure is the puller's ApprovalFailure.
	approvalFailure func(home, path, sessionID, turnID string) (sessionfeed.Turn, bool)
	// reportedError belongs to this PTY launch; a legacy watch has no such signal.
	reportedError func() bool
	launchAt      time.Time
	// abortEndsApproval is the kind's Caps.PullEndsApproval.
	abortEndsApproval bool
	// approvalGaveUp is the approval row this watch gave up on (no
	// not-watched mark lands on an approval row): it is read no more until
	// its state changes or its transcript does.
	approvalGaveUp approvalGiveUp

	// seen is the row as this tick read it: a give-up's verdict is about it.
	seen db.CodexWatchRow
	// arm is reset whenever the row stops reading `working`, its issue
	// clears or its transcript path changes.
	arm codexArm
	// logged holds the database errors already logged, by what failed:
	// one line each for the watch's life.
	logged map[string]bool
	// notWatched holds the issues already logged as a not-watched mark:
	// a hook clears the issue and re-arms the watch, and a rollout still
	// missing is marked again, but logged once per row and issue.
	notWatched map[string]bool
	// storeFailed says this tick's database work failed; storeFails counts
	// such ticks in a row.
	storeFailed bool
	storeFails  int
}

// codexArm is one arm's state of a CodexWatch.
type codexArm struct {
	armed        bool
	storedPath   string // the row's agent_transcript_path this arm follows
	path         string // the file read: storedPath, or what LocateCodex found
	located      bool   // LocateCodex was tried this arm
	missingSince time.Time
	file         fileStamp // the file as last read; zero = never read
	clean        bool      // the last read was complete: an unchanged file is not read again
	undecodable  int       // ticks in a row with an undecodable tail or a failed read
	lastTurnAt   time.Time // the newest failed/aborted turn the store took
	// tried is path's stat at this tick's attempt (triedOK false when it
	// could not be stat'ed): what a give-up remembers, taken before the
	// failed read, so a line appended after it still changes the file.
	tried   fileStamp
	triedOK bool
	// triedCtime is the same stat's inode change time; only an approval
	// give-up compares it (a chmod back after a permission give-up).
	triedCtime time.Time
	triedPerm  os.FileMode // the same stat's permission bits
}

// approvalGiveUp is a give-up over an approval row: its agent_state_at,
// its stored agent_transcript_path, the file the failed attempt read
// (storedPath or what LocateCodex found) and that file as the attempt
// stat'ed it (statOK false when it could not be).
type approvalGiveUp struct {
	set        bool
	stateAt    time.Time
	storedPath string
	path       string
	statOK     bool
	file       fileStamp
	ctime      time.Time
	perm       os.FileMode
}

// holds reports whether the give-up still covers a row in state, stamped
// stateAt, following transcriptPath, at this tick: the same approval and
// stored path, and a transcript that cannot be stat'ed or is unchanged
// since the failed attempt (its permission bits and inode change time
// included, so a chmod back after a permission give-up counts on every
// OS, coarse Linux ctime too). A transcript that appeared or
// changed (a recovered file that gained the abort line) ends it, as does
// any change of state, agent_state_at or stored path.
func (g approvalGiveUp) holds(state string, stateAt time.Time, transcriptPath string) bool {
	if !g.set || state != "approval" || !stateAt.Equal(g.stateAt) || transcriptPath != g.storedPath {
		return false
	}
	st, err := os.Stat(g.path)
	if err != nil {
		return true
	}
	return g.statOK && stampOf(st) == g.file && ctimeOf(st).Equal(g.ctime) && st.Mode().Perm() == g.perm
}

// fileStamp is what tells a rollout changed between two ticks.
type fileStamp struct {
	ino  uint64
	size int64
	mod  time.Time
}

// NewCodexWatch is the watch of terminal session row, whose agent kind
// reads its turn ends through p (sessionagent.PullerOf(kind)), over store,
// reading rollouts under codexHome and logging through logf.
func NewCodexWatch(row int64, kind string, p sessionagent.Puller, store CodexWatchStore, codexHome string, logf func(string, ...any)) *CodexWatch {
	return &CodexWatch{row: row, kind: kind, store: store, codexHome: codexHome, logf: logf,
		locate: p.Locate, read: p.LastTurn, approvalFailure: p.ApprovalFailure, logged: map[string]bool{}, notWatched: map[string]bool{},
		abortEndsApproval: sessionagent.CapsOf(kind).PullEndsApproval()}
}

// run ticks every interval until ctx ends or the row is gone, then closes
// the store.
func (w *CodexWatch) run(ctx context.Context, every time.Duration, now func() time.Time) {
	defer func() {
		if err := w.store.Close(); err != nil {
			w.logf("session-host: codex watch: session %d: closing the database: %v", w.row, err)
		}
	}()
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if w.Tick(now()) {
				return
			}
		}
	}
}

// disarm forgets the arm's state.
func (w *CodexWatch) disarm() { w.arm = codexArm{} }

// Tick is one step of §3.5's table at now; done is true once the row is
// gone (or is no row of the watch's kind), and the watch ends.
func (w *CodexWatch) Tick(now time.Time) (done bool) {
	w.storeFailed = false
	if w.step(now) {
		return true
	}
	if !w.storeFailed {
		w.storeFails = 0
		return false
	}
	w.storeFails++
	if w.storeFails >= codexStoreGiveUpTicks {
		w.storeGiveUp(now)
	}
	return false
}

// storeGiveUp is codexStoreGiveUpTicks ticks in a row of failed database
// work: the row as last read is marked `unreadable` (one line the first
// time); when even that mark fails, the next codexStoreGiveUpTicks failing
// ticks try again. The watch goes on either way.
func (w *CodexWatch) storeGiveUp(now time.Time) {
	w.storeFails = 0
	if w.seen.ID == 0 {
		return // never read the row: nothing to mark it over
	}
	ok, err := w.store.SetIssue(w.seen, db.WatchIssueUnreadable, now)
	if err != nil {
		w.logOnce("marking the row not watched", err)
		return
	}
	w.disarm()
	w.logNotWatched(ok, db.WatchIssueUnreadable)
}

// step is Tick's table; done ends the watch.
func (w *CodexWatch) step(now time.Time) (done bool) {
	r, err := w.store.Row(w.row)
	if errors.Is(err, db.ErrTerminalSessionNotFound) {
		return true
	}
	if err != nil {
		w.storeError("reading the row", err)
		return false
	}
	if r.Kind != w.kind {
		return true
	}
	w.seen = r
	// A kind whose pulled abort ends an approval (PullEndsApproval: Esc in
	// the permission dialog fires no hook) reads an approval row like a
	// working one; RecordTurn sees the row's own state. An approval it gave
	// up on is left alone while the give-up holds.
	if w.approvalGaveUp.set && !w.approvalGaveUp.holds(r.State, r.StateAt, r.TranscriptPath) {
		w.approvalGaveUp = approvalGiveUp{}
	}
	pulled := r.State == "working" || r.State == "approval" && w.abortEndsApproval && !w.approvalGaveUp.set
	if r.State == "approval" && !pulled && !w.abortEndsApproval {
		w.disarm()
		w.checkFailedApproval(r, now)
		return false
	}
	if !pulled || r.Finished || r.Failed || r.WatchIssue != "" || r.TranscriptPath == "" || r.SessionID == "" {
		w.disarm() // not armed: hooks alone drive the row; armed again when it works
		return false
	}
	if !w.arm.armed || r.TranscriptPath != w.arm.storedPath {
		w.disarm()
		w.arm.armed, w.arm.storedPath, w.arm.path = true, r.TranscriptPath, r.TranscriptPath
	}
	w.arm.tried, w.arm.triedOK, w.arm.triedCtime, w.arm.triedPerm = fileStamp{}, false, time.Time{}, 0
	st, err := os.Stat(w.arm.path)
	if err == nil {
		w.arm.tried, w.arm.triedOK, w.arm.triedCtime, w.arm.triedPerm = stampOf(st), true, ctimeOf(st), st.Mode().Perm()
	}
	switch {
	case errors.Is(err, fs.ErrNotExist):
		w.missing(r, now)
		return false
	case errors.Is(err, fs.ErrPermission):
		w.giveUp(db.WatchIssuePermission, now)
		return false
	case err != nil:
		w.unreadableTick(now)
		return false
	}
	w.arm.missingSince = time.Time{}
	stamp := w.arm.tried
	if w.arm.file != (fileStamp{}) && (stamp.ino != w.arm.file.ino || stamp.size < w.arm.file.size) {
		// Rotated: replaced or rewritten shorter. Read it from the start.
		w.arm.file, w.arm.clean, w.arm.undecodable, w.arm.lastTurnAt = fileStamp{}, false, 0, time.Time{}
	}
	if w.arm.clean && stamp == w.arm.file {
		return false
	}
	w.readTurn(r, stamp, now)
	return false
}

// A TUI error only triggers the check. The turn named by the approval hook
// must have a later failed completion in this session's own rollout. The
// update compares the original row snapshot again under the write lock.
func (w *CodexWatch) checkFailedApproval(r db.CodexWatchRow, now time.Time) {
	if w.reportedError == nil || w.approvalFailure == nil || w.launchAt.IsZero() || r.StateAt.IsZero() || r.ApprovalTurnID == "" || r.Finished || r.Failed ||
		r.StateAt.Before(w.launchAt) || !w.reportedError() {
		return
	}
	turn, ok := w.approvalFailure(w.codexHome, r.TranscriptPath, r.SessionID, r.ApprovalTurnID)
	if !ok || !turn.At.After(r.StateAt) || turn.At.After(now) || !w.reportedError() {
		return
	}
	if err := w.store.RecordTurn(r, turn); err != nil {
		w.storeError("recording the failed approval turn", err)
	}
}

// missing is a tick with no file: one LocateCodex per arm, then the 30 s
// give-up.
func (w *CodexWatch) missing(r db.CodexWatchRow, now time.Time) {
	if w.arm.missingSince.IsZero() {
		w.arm.missingSince = now
	}
	if !w.arm.located {
		w.arm.located = true
		if p, ok := w.locate(w.codexHome, r.SessionID, r.TranscriptPath); ok && p != w.arm.path {
			w.arm.path, w.arm.file, w.arm.clean = p, fileStamp{}, false
			return
		}
	}
	if now.Sub(w.arm.missingSince) >= CodexMissingGiveUp {
		w.giveUp(db.WatchIssueMissing, now)
	}
}

func (w *CodexWatch) readTurn(r db.CodexWatchRow, stamp fileStamp, now time.Time) {
	turn, err := w.read(w.arm.path)
	var wi *sessionfeed.WatchIssueError
	if errors.As(err, &wi) {
		switch wi.Issue {
		case db.WatchIssuePermission, db.WatchIssueCompressed:
			w.giveUp(wi.Issue, now)
		case db.WatchIssueMissing:
			w.missing(r, now)
		default:
			w.unreadableTick(now)
		}
		return
	}
	if err != nil {
		w.unreadableTick(now)
		return
	}
	w.arm.file = stamp
	if turn.TailUndecodable {
		w.arm.clean = false
		w.unreadableTick(now)
	} else {
		w.arm.clean, w.arm.undecodable = true, 0
	}
	if !turn.Failed && !turn.Aborted {
		return
	}
	if turn.At.IsZero() {
		// A turn that ended with no readable time cannot be ordered against
		// the row's state, so it is never written: the row is not watched.
		w.giveUp(db.WatchIssueUnreadable, now)
		return
	}
	if !turn.At.After(w.arm.lastTurnAt) {
		return
	}
	if err := w.store.RecordTurn(r, turn); err != nil {
		w.storeError("recording the turn", err)
		w.arm.clean = false // read again next tick: the write is retried
		return
	}
	w.arm.lastTurnAt = turn.At
}

func (w *CodexWatch) unreadableTick(now time.Time) {
	w.arm.undecodable++
	if w.arm.undecodable >= codexUnreadableTicks {
		w.giveUp(db.WatchIssueUnreadable, now)
	}
}

// giveUp marks the row not watched; one log line per row and issue for the
// watch's life (re-arms included), with the row id and the class only
// (FILES-01). A stored verdict ends the arm:
// a hook may clear the issue before the next tick, and the next prompt then
// starts a fresh arm, never this one's expired grace. A failed write leaves
// the file to be read again next tick, so the verdict is retried.
func (w *CodexWatch) giveUp(issue string, now time.Time) {
	// The transcript as the failed attempt saw it, taken before the write:
	// a line appended while SetIssue runs must still read as a change.
	tried := approvalGiveUp{set: true, stateAt: w.seen.StateAt, storedPath: w.seen.TranscriptPath,
		path: w.arm.path, statOK: w.arm.triedOK, file: w.arm.tried, ctime: w.arm.triedCtime, perm: w.arm.triedPerm}
	ok, err := w.store.SetIssue(w.seen, issue, now)
	if err != nil {
		w.storeError("marking the row not watched", err)
		w.arm.clean = false
		return
	}
	if w.seen.State == "approval" {
		// No mark lands on an approval row (SetAgentWatchIssue writes over
		// `working` only): without this the next tick would arm and fail
		// again, forever. A change of state or stored path, or a changed
		// transcript, re-arms.
		w.approvalGaveUp = tried
	}
	w.disarm()
	w.logNotWatched(ok, issue)
}

// logNotWatched logs a stored not-watched mark once per issue.
func (w *CodexWatch) logNotWatched(stored bool, issue string) {
	if !stored || w.notWatched[issue] {
		return
	}
	w.notWatched[issue] = true
	w.logf("session-host: codex watch: session %d not watched (%s)", w.row, issue)
}

// storeError is a failed database call of this tick: logged once per what,
// and counted toward codexStoreGiveUpTicks.
func (w *CodexWatch) storeError(what string, err error) {
	w.storeFailed = true
	w.logOnce(what, err)
}

// logOnce logs an error once per what for the watch's life. The error is
// the database's, never the rollout's (a rollout read failure is a class,
// not a message).
func (w *CodexWatch) logOnce(what string, err error) {
	if w.logged[what] {
		return
	}
	w.logged[what] = true
	w.logf("session-host: codex watch: session %d: %s: %v", w.row, what, err)
}

func stampOf(st os.FileInfo) fileStamp {
	s := fileStamp{size: st.Size(), mod: st.ModTime()}
	if sys, ok := st.Sys().(*syscall.Stat_t); ok {
		s.ino = uint64(sys.Ino) //nolint:unconvert // Ino's width differs by platform
	}
	return s
}

// DBWatchStore is the CodexWatchStore over a workspace database: the row
// read and the not-watched write are the db package's; RecordTurn is the
// caller's (the hooks' write path lives in cmd), and Close closes DB.
type DBWatchStore struct {
	DB     *db.DB
	Record func(d *db.DB, row db.CodexWatchRow, turn sessionfeed.Turn) error
}

// Row reads the row for the watch.
func (s *DBWatchStore) Row(id int64) (db.CodexWatchRow, error) { return s.DB.GetCodexWatchRow(id) }

// RecordTurn writes a failed or aborted turn through Record.
func (s *DBWatchStore) RecordTurn(row db.CodexWatchRow, turn sessionfeed.Turn) error {
	return s.Record(s.DB, row, turn)
}

// SetIssue marks the row not watched (db.SetAgentWatchIssue).
func (s *DBWatchStore) SetIssue(seen db.CodexWatchRow, issue string, at time.Time) (bool, error) {
	return s.DB.SetAgentWatchIssue(seen, issue, at, sessionagent.RolloutWatchKinds())
}

// Close closes the database.
func (s *DBWatchStore) Close() error { return s.DB.Close() }
