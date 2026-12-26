package handlers

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"watchtower/internal/hub/actions"
	"watchtower/internal/hub/wire"
)

// closeEnv is a lineEnv whose hub has session_close: a fake cleanup
// (cleanup, called with each CloseRequest), the Desktop's session_closed
// sink (closed) and a stop wait that advances the env's clock by one poll
// instead of sleeping (onPoll runs at each poll).
type closeEnv struct {
	*lineEnv
	mu       sync.Mutex
	requests []CloseRequest
	cleanup  func(ctx context.Context, r CloseRequest) (CloseResult, error)
	closed   [][2]int64
	noSink   bool
	onPoll   func()
	polls    int
}

func newCloseEnv(t *testing.T) *closeEnv {
	t.Helper()
	ce := &closeEnv{lineEnv: newLineEnv(t)}
	ce.cleanup = func(context.Context, CloseRequest) (CloseResult, error) {
		return CloseResult{Summary: "Removed 1 worktree", Kept: []CloseItem{}}, nil
	}
	ce.deps = func(d *Deps) {
		d.SessionClose = func(ctx context.Context, r CloseRequest) (CloseResult, error) {
			ce.mu.Lock()
			ce.requests = append(ce.requests, r)
			f := ce.cleanup
			ce.mu.Unlock()
			return f(ctx, r)
		}
		if !ce.noSink {
			d.SessionClosed = func(wb, sid int64) {
				ce.mu.Lock()
				defer ce.mu.Unlock()
				ce.closed = append(ce.closed, [2]int64{wb, sid})
			}
		}
	}
	ce.register()
	return ce
}

// register is a hub (re)start with the env's close deps and fake poll.
func (ce *closeEnv) register() *Handlers {
	h := ce.lineEnv.register()
	h.closePoll = func(context.Context) error {
		ce.mu.Lock()
		ce.polls++
		f := ce.onPoll
		ce.mu.Unlock()
		ce.clock.advance(closeStopPoll)
		if f != nil {
			f()
		}
		return nil
	}
	ce.h = h
	return h
}

// closeReq is the phone's close after the confirmation that says the agent
// is stopped (stop: true), as every close of a live session is sent.
func (ce *closeEnv) closeReq(sid int64) actions.Request {
	return ce.action(sessionCloseKind, entityStr(sid), map[string]any{"stop": true}, ce.device)
}

func (ce *closeEnv) closeSession(sid int64) actions.Outcome {
	return ce.h.sessionClose(context.Background(), ce.closeReq(sid))
}

func (ce *closeEnv) cleanups() []CloseRequest {
	ce.mu.Lock()
	defer ce.mu.Unlock()
	return append([]CloseRequest(nil), ce.requests...)
}

func (ce *closeEnv) closedEvents() [][2]int64 {
	ce.mu.Lock()
	defer ce.mu.Unlock()
	return append([][2]int64(nil), ce.closed...)
}

// mark is the row's delete_requested_at ("" none); gone when the row is.
func (ce *closeEnv) mark(sid int64) (mark string, gone bool) {
	ce.t.Helper()
	var at sql.NullString
	err := ce.db.QueryRow(`SELECT delete_requested_at FROM terminal_sessions WHERE id = ?`, sid).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return "", true
	}
	if err != nil {
		ce.t.Fatal(err)
	}
	return at.String, false
}

func (ce *closeEnv) wantRowUnmarked(sid int64) {
	ce.t.Helper()
	if m, gone := ce.mark(sid); gone || m != "" {
		ce.t.Fatalf("row gone %v, mark %q; want present and unmarked", gone, m)
	}
}

func (ce *closeEnv) wantRowGone(sid int64) {
	ce.t.Helper()
	if _, gone := ce.mark(sid); !gone {
		ce.t.Fatal("the row stayed")
	}
}

// exit marks the session's run exited on the host.
func (ce *closeEnv) exit(sid int64) {
	ce.port.mu.Lock()
	defer ce.port.mu.Unlock()
	l := ce.port.live[sid]
	l.Exited = true
	ce.port.live[sid] = l
}

func wantCloseResult(t *testing.T, got actions.Outcome, outcome string) []CloseItem {
	t.Helper()
	wantOutcome(t, got, wire.StatusApplied, "")
	if got.Result["outcome"] != outcome {
		t.Fatalf("result = %+v, want outcome %s", got.Result, outcome)
	}
	kept, ok := got.Result["kept"].([]CloseItem)
	if !ok {
		t.Fatalf("result kept = %#v, want a list", got.Result["kept"])
	}
	return kept
}

func keptReturning(items ...CloseItem) func(context.Context, CloseRequest) (CloseResult, error) {
	return func(context.Context, CloseRequest) (CloseResult, error) {
		return CloseResult{Summary: "Kept 1", Kept: items}, nil
	}
}

func TestSessionClose_NoGrantRefused(t *testing.T) {
	ce := newCloseEnv(t)
	sid := ce.agentSession("claude")
	ce.linkDevice(false, false, false)

	got := ce.closeSession(sid)

	wantOutcome(t, got, wire.StatusFailed, reasonDeviceNotAllowed)
	ce.wantRowUnmarked(sid)
	if n := len(ce.cleanups()); n != 0 {
		t.Fatalf("%d cleanups", n)
	}
}

func TestSessionClose_MarkedRowNotFound(t *testing.T) {
	ce := newCloseEnv(t)
	sid := ce.agentSession("claude")
	ce.exec(`DELETE FROM terminal_sessions WHERE id = ?`, sid)

	got := ce.closeSession(sid)

	wantOutcome(t, got, wire.StatusFailed, reasonNotFound)
	wantMessage(t, got, closeGoneMessage)
	if n := len(ce.cleanups()); n != 0 {
		t.Fatalf("%d cleanups", n)
	}
}

// The Desktop's delete marks the row after the close read it, before the
// close's mark: the Desktop wins, its mark stays and nothing is cleaned.
func TestSessionClose_DesktopMarkedFirst(t *testing.T) {
	ce := newCloseEnv(t)
	sid := ce.agentSession("claude")
	ce.lp.duringLive = func() {
		ce.exec(`UPDATE terminal_sessions SET delete_requested_at = ? WHERE id = ?`, deletingStamp, sid)
	}

	got := ce.closeSession(sid)

	wantOutcome(t, got, wire.StatusFailed, reasonNotFound)
	wantMessage(t, got, closeGoneMessage)
	if n := len(ce.cleanups()); n != 0 {
		t.Fatalf("%d cleanups, want none", n)
	}
	if m, gone := ce.mark(sid); gone || m != deletingStamp {
		t.Fatalf("mark %q (gone %v), want the Desktop's %q", m, gone, deletingStamp)
	}
}

func TestSessionClose_SecondCloseRefused(t *testing.T) {
	ce := newCloseEnv(t)
	sid := ce.agentSession("claude")
	entered, release := make(chan struct{}), make(chan struct{})
	first := ce.cleanup
	ce.cleanup = func(ctx context.Context, r CloseRequest) (CloseResult, error) {
		close(entered)
		<-release
		return first(ctx, r)
	}
	firstReq, secondReq := ce.closeReq(sid), ce.closeReq(sid)
	done := make(chan actions.Outcome, 1)
	go func() { done <- ce.h.sessionClose(context.Background(), firstReq) }()
	<-entered

	second := ce.h.sessionClose(context.Background(), secondReq)

	wantOutcome(t, second, wire.StatusFailed, reasonConflict)
	wantMessage(t, second, closeBusyMessage)
	close(release)
	wantCloseResult(t, <-done, closeOutcomeClosed)
	ce.wantRowGone(sid)
	if n := len(ce.cleanups()); n != 1 {
		t.Fatalf("%d cleanups, want 1", n)
	}
	// The set is emptied with the first close: a later close of another
	// row is not refused.
	ce.mu.Lock()
	ce.cleanup = first
	ce.mu.Unlock()
	other := ce.agentSession("claude")
	wantCloseResult(t, ce.closeSession(other), closeOutcomeClosed)
}

func TestSessionClose_LiveSessionStoppedThenClosed(t *testing.T) {
	ce := newCloseEnv(t)
	sid := ce.liveSession()
	ce.onPoll = func() { ce.exit(sid) }

	got := ce.closeSession(sid)

	if kept := wantCloseResult(t, got, closeOutcomeClosed); len(kept) != 0 {
		t.Fatalf("kept %+v", kept)
	}
	if got.Result["summary"] != "Removed 1 worktree" {
		t.Fatalf("summary %v", got.Result["summary"])
	}
	if s, l := ce.lp.stopCalls(), ce.lp.launchCalls(); len(s) != 1 || s[0] != sid || l[0] != 1 {
		t.Fatalf("stops %v launches %v, want the observed run stopped once", s, l)
	}
	ce.wantRowGone(sid)
	if reqs := ce.cleanups(); len(reqs) != 1 || reqs[0].SessionID != sid || reqs[0].WorkbenchID != ce.wb {
		t.Fatalf("cleanups %+v", reqs)
	}
	if ev := ce.closedEvents(); len(ev) != 1 || ev[0] != [2]int64{ce.wb, sid} {
		t.Fatalf("session_closed events %v", ev)
	}
	// The session's own folder goes once the delete committed.
	ce.lp.mu.Lock()
	removed, there := slices.Clone(ce.lp.removed), slices.Clone(ce.lp.rowThere)
	ce.lp.mu.Unlock()
	if len(removed) != 1 || removed[0] != sid || there[0] {
		t.Fatalf("folder removals %v (row there %v), want %d after its delete", removed, there, sid)
	}
}

// A launch replaced before the stop reached it is stopped once more; a run
// gone by then needs no stop.
func TestSessionClose_RelaunchedRunIsStoppedOnceMore(t *testing.T) {
	ce := newCloseEnv(t)
	sid := ce.liveSession()
	ce.lp.duringStop = func() error {
		ce.port.mu.Lock()
		l := ce.port.live[sid]
		l.Run = 2
		ce.port.live[sid] = l
		ce.port.mu.Unlock()
		return ErrRunChanged
	}
	ce.onPoll = func() { ce.exit(sid) }

	wantCloseResult(t, ce.closeSession(sid), closeOutcomeClosed)

	if l := ce.lp.launchCalls(); len(l) != 1 || l[0] != 2 {
		t.Fatalf("launches stopped %v, want the new run 2", l)
	}
}

func TestSessionClose_AgentDoesNotStop(t *testing.T) {
	ce := newCloseEnv(t)
	sid := ce.liveSession()
	start := ce.clock.Now()

	got := ce.closeSession(sid)

	wantOutcome(t, got, wire.StatusFailed, reasonConflict)
	wantMessage(t, got, closeNotStoppedMessage)
	if waited := ce.clock.Now().Sub(start); waited < closeStopWait {
		t.Fatalf("gave up after %v, want %v", waited, closeStopWait)
	}
	if ce.polls > int(closeStopWait/closeStopPoll)+1 {
		t.Fatalf("%d polls past the bound", ce.polls)
	}
	ce.wantRowUnmarked(sid)
	if n := len(ce.cleanups()); n != 0 {
		t.Fatalf("%d cleanups", n)
	}
}

func TestSessionClose_KeptClearsTheMark(t *testing.T) {
	ce := newCloseEnv(t)
	sid := ce.agentSession("claude")
	ce.cleanup = keptReturning(CloseItem{Kind: "worktree", Name: "/w/a", Reason: "uncommitted_changes", Detail: "2 files"})

	kept := wantCloseResult(t, ce.closeSession(sid), closeOutcomeKept)

	if len(kept) != 1 || kept[0].Reason != "uncommitted_changes" || kept[0].Detail != "2 files" {
		t.Fatalf("kept %+v", kept)
	}
	ce.wantRowUnmarked(sid)
	if ev := ce.closedEvents(); len(ev) != 0 {
		t.Fatalf("events %v on kept", ev)
	}
}

func TestSessionClose_LockTimeoutClearsTheMark(t *testing.T) {
	ce := newCloseEnv(t)
	sid := ce.agentSession("claude")
	var markedDuring string
	ce.cleanup = func(context.Context, CloseRequest) (CloseResult, error) {
		markedDuring, _ = ce.mark(sid)
		return CloseResult{}, fmt.Errorf("session cleanup: waiting for another cleanup of /w/repo/.git: %w", ErrCloseRepositoryBusy)
	}

	got := ce.closeSession(sid)

	wantOutcome(t, got, wire.StatusFailed, reasonFailed)
	wantMessage(t, got, closeLockedMessage)
	if markedDuring == "" {
		t.Fatal("the row was not marked while the cleanup ran")
	}
	ce.wantRowUnmarked(sid)
}

// A cleanup error's text (paths, SQLite's words) stays on the tower: the
// phone gets the spec's form with a safe description, the row back.
func TestSessionClose_CleanupErrorTextStaysOnTheTower(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"other", errors.New("session cleanup: reading /w/repo: database disk image is malformed"),
			"Could not clean up: " + closeFailedOther + ". Nothing was removed."},
		{"slow", fmt.Errorf("session cleanup: git status in /w/repo: %w", context.DeadlineExceeded),
			"Could not clean up: " + closeFailedSlow + ". Nothing was removed."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ce := newCloseEnv(t)
			sid := ce.agentSession("claude")
			ce.cleanup = func(context.Context, CloseRequest) (CloseResult, error) { return CloseResult{}, tc.err }

			got := ce.closeSession(sid)

			wantOutcome(t, got, wire.StatusFailed, reasonFailed)
			wantMessage(t, got, tc.want)
			if strings.Contains(got.Message, "/") || strings.Contains(got.Message, "malformed") {
				t.Fatalf("message %q carries the error's text", got.Message)
			}
			ce.wantRowUnmarked(sid)
		})
	}
}

func TestSessionClose_GitRefusedIsKept(t *testing.T) {
	ce := newCloseEnv(t)
	sid := ce.agentSession("claude")
	ce.cleanup = keptReturning(CloseItem{Kind: "branch", Name: "feat/x", Reason: "git_refused", Detail: "branch is locked"})

	kept := wantCloseResult(t, ce.closeSession(sid), closeOutcomeKept)

	if len(kept) != 1 || kept[0].Reason != "git_refused" {
		t.Fatalf("kept %+v", kept)
	}
	ce.wantRowUnmarked(sid)
}

// A Mac Resume that launches the row during the cleanup: the live re-check
// keeps the row (process_running) and nothing is deleted.
func TestSessionClose_RunAppearsDuringCleanup(t *testing.T) {
	ce := newCloseEnv(t)
	sid := ce.agentSession("claude")
	ce.cleanup = func(context.Context, CloseRequest) (CloseResult, error) {
		ce.lp.start(sid)
		return CloseResult{Kept: []CloseItem{}}, nil
	}

	kept := wantCloseResult(t, ce.closeSession(sid), closeOutcomeKept)

	if len(kept) != 1 || kept[0].Reason != closeReasonProcessRunning {
		t.Fatalf("kept %+v", kept)
	}
	ce.wantRowUnmarked(sid)
	if ev := ce.closedEvents(); len(ev) != 0 {
		t.Fatalf("events %v", ev)
	}
}

// A mark replaced during the cleanup (cleared and set again by another
// writer) is not this close's: the DELETE writes nothing, the row stays
// with the other writer's mark.
func TestSessionClose_MarkReplacedIsKept(t *testing.T) {
	ce := newCloseEnv(t)
	sid := ce.agentSession("claude")
	ce.cleanup = func(context.Context, CloseRequest) (CloseResult, error) {
		ce.exec(`UPDATE terminal_sessions SET delete_requested_at = ? WHERE id = ?`, deletingStamp, sid)
		return CloseResult{Kept: []CloseItem{}}, nil
	}

	kept := wantCloseResult(t, ce.closeSession(sid), closeOutcomeKept)

	if len(kept) != 1 || kept[0].Reason != closeReasonSessionInIt {
		t.Fatalf("kept %+v", kept)
	}
	if m, gone := ce.mark(sid); gone || m != deletingStamp {
		t.Fatalf("mark %q (gone %v), want the other writer's", m, gone)
	}
}

// A hub with no Desktop sink still closes; with one, the event names the
// workbench and the session.
func TestSessionClose_ClosedNotifiesTheDesktop(t *testing.T) {
	ce := newCloseEnv(t)
	sid := ce.agentSession("claude")
	wantCloseResult(t, ce.closeSession(sid), closeOutcomeClosed)
	if ev := ce.closedEvents(); len(ev) != 1 || ev[0] != [2]int64{ce.wb, sid} {
		t.Fatalf("events %v", ev)
	}

	ce.noSink = true
	ce.register()
	other := ce.agentSession("claude")
	wantCloseResult(t, ce.closeSession(other), closeOutcomeClosed)
	ce.wantRowGone(other)
	if ev := ce.closedEvents(); len(ev) != 1 {
		t.Fatalf("events %v after a close with no sink", ev)
	}
}

// Without SessionClose the kind is not registered: the phone gets the
// dispatcher's unsupported and hides Close.
func TestSessionClose_NotRegisteredWithoutCleanup(t *testing.T) {
	le := newLineEnv(t)
	d := actions.NewDispatcher()
	h := Register(d, Deps{DB: le.db, Store: le.store, Sessions: le.lp})
	defer h.ReleaseAnswerer()
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("session_close was registered without SessionClose: %v", r)
		}
	}()
	d.Register(sessionCloseKind, func(context.Context, actions.Request) actions.Outcome { return actions.Outcome{} }, actions.KindOptions{})
}

// A close past the handler deadline is held; its outcome follows as the
// late echo.
func TestSessionClose_LateOutcomeEchoes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ce := newCloseEnv(t)
		ce.timeout = 50 * time.Millisecond
		h := ce.register()
		sid := ce.agentSession("claude")
		release := make(chan struct{})
		first := ce.cleanup
		ce.cleanup = func(ctx context.Context, r CloseRequest) (CloseResult, error) {
			<-release
			return first(ctx, r)
		}
		req := ce.closeReq(sid)

		wantOutcome(t, h.sessionClose(context.Background(), req), wire.StatusHeld, "")
		close(release)
		h.d.Running.Wait()

		got := ce.echoes.of(req)
		if len(got) != 1 || got[0].Status != wire.StatusApplied || got[0].Result["outcome"] != closeOutcomeClosed {
			t.Fatalf("late echoes = %+v", got)
		}
		ce.wantRowGone(sid)
	})
}

// A hub that stops after the close ran (the mark written, the outcome not
// committed): after the restart the phone gets outcome_unknown and the
// close does not run again.
func TestSessionClose_ReplayAfterStopIsOutcomeUnknown(t *testing.T) {
	ce := newCloseEnv(t)
	sid := ce.agentSession("claude")
	var calls, crashed atomic.Int32
	disp := actions.NewDispatcher()
	disp.Register(sessionCloseKind, func(ctx context.Context, r actions.Request) actions.Outcome {
		calls.Add(1)
		out := ce.h.sessionClose(ctx, r)
		if crashed.Add(1) == 1 {
			panic("the Mac stops before the outcome commits")
		}
		return out
	}, actions.KindOptions{})
	clock := ce.clock.Now
	cfg, phone := linkedPhone(t, ce.store, disp, clock)
	a := phone.NewAction(sessionCloseKind)
	id := entityStr(sid)
	a.EntityID = id
	seq, err := phone.Queue(a)
	if err != nil {
		t.Fatal(err)
	}
	if err := phone.Send(seq); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("the pass did not stop mid-apply")
			}
		}()
		_, _ = actions.NewProcessor(cfg).Pass(ctx)
	}()
	restarted := actions.NewProcessor(cfg)
	var echo wire.ActionRequest
	for range 10 {
		if _, err := restarted.Pass(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := phone.Sync(); err != nil {
			t.Fatal(err)
		}
		if e, ok := phone.Echoes[seq]; ok && e.Status != wire.StatusReceived {
			echo = e
			break
		}
	}
	if echo.Status != wire.StatusFailed || echo.Reason == nil || *echo.Reason != reasonOutcomeUnknown {
		t.Fatalf("echo %s/%v, want failed/outcome_unknown", echo.Status, echo.Reason)
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("handler ran %d times, want 1", n)
	}
	if n := len(ce.cleanups()); n != 1 {
		t.Fatalf("%d cleanups, want 1", n)
	}
}

// stateOf is the row's agent state columns, to compare across a close.
func (ce *closeEnv) stateOf(sid int64) string {
	ce.t.Helper()
	var st string
	err := ce.db.QueryRow(`SELECT COALESCE(agent_state,'') || '|' || COALESCE(agent_state_at,'') || '|' ||
		COALESCE(finished_at,'') || '|' || COALESCE(last_active_at,'') FROM terminal_sessions WHERE id = ?`, sid).Scan(&st)
	if err != nil {
		ce.t.Fatal(err)
	}
	return st
}

// A kept close writes no agent state: the row resolves as the phone's Stop
// alone leaves it (session_stop writes none either).
func TestSessionClose_KeptLeavesTheStateStopLeaves(t *testing.T) {
	ce := newCloseEnv(t)
	sid := ce.liveSession()
	ce.onPoll = func() { ce.exit(sid) }
	before := ce.stateOf(sid)
	ce.cleanup = keptReturning(CloseItem{Kind: "worktree", Name: "wt", Reason: "uncommitted_changes"})

	wantCloseResult(t, ce.closeSession(sid), closeOutcomeKept)

	if after := ce.stateOf(sid); after != before {
		t.Fatalf("state %q after the close, %q before", after, before)
	}
	ce.wantRowUnmarked(sid)
}

// trigger adds a SQLite trigger that refuses the statement it names.
func (ce *closeEnv) trigger(name, when string) {
	ce.t.Helper()
	ce.exec(`CREATE TRIGGER ` + name + ` ` + when + ` BEGIN SELECT RAISE(ABORT, 'refused by the test'); END`)
}

func TestSessionClose_MarkWriteFails(t *testing.T) {
	ce := newCloseEnv(t)
	sid := ce.agentSession("claude")
	ce.trigger("no_mark", `BEFORE UPDATE OF delete_requested_at ON terminal_sessions WHEN NEW.delete_requested_at IS NOT NULL`)

	got := ce.closeSession(sid)

	wantOutcome(t, got, wire.StatusFailed, reasonWriteFailed)
	wantMessage(t, got, closeMarkFailedMessage)
	ce.wantRowUnmarked(sid)
	if n := len(ce.cleanups()); n != 0 {
		t.Fatalf("%d cleanups", n)
	}
}

func TestSessionClose_TargetReadFails(t *testing.T) {
	ce := newCloseEnv(t)
	sid := ce.agentSession("claude")
	ce.exec(`ALTER TABLE projects RENAME TO projects_gone`)

	got := ce.closeSession(sid)

	wantOutcome(t, got, wire.StatusFailed, reasonWriteFailed)
	wantMessage(t, got, closeUnreadableMessage)
	if n := len(ce.cleanups()); n != 0 {
		t.Fatalf("%d cleanups", n)
	}
}

// A DELETE that fails keeps the row (check_failed), visible again.
func TestSessionClose_DeleteFailsIsKeptAndUnmarked(t *testing.T) {
	ce := newCloseEnv(t)
	sid := ce.agentSession("claude")
	ce.trigger("no_delete", `BEFORE DELETE ON terminal_sessions`)

	kept := wantCloseResult(t, ce.closeSession(sid), closeOutcomeKept)

	if len(kept) != 1 || kept[0] != (CloseItem{Kind: "session", Name: closeItemSession, Reason: closeReasonDeleteFailed}) {
		t.Fatalf("kept %+v", kept)
	}
	ce.wantRowUnmarked(sid)
	if ev := ce.closedEvents(); len(ev) != 0 {
		t.Fatalf("events %v", ev)
	}
}

// A mark that cannot be taken back (both tries) is said: the row may stay
// hidden until the Mac app's launch recovery — never a plain kept or a
// "nothing was removed".
func TestSessionClose_ClearFailsSaysTheRowMayStayHidden(t *testing.T) {
	for _, tc := range []struct {
		name    string
		cleanup func(context.Context, CloseRequest) (CloseResult, error)
	}{
		{"kept", keptReturning(CloseItem{Kind: "worktree", Name: "wt", Reason: "uncommitted_changes"})},
		{"cleanup error", func(context.Context, CloseRequest) (CloseResult, error) {
			return CloseResult{}, errors.New("session cleanup: boom")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ce := newCloseEnv(t)
			sid := ce.agentSession("claude")
			ce.cleanup = tc.cleanup
			ce.trigger("no_clear", `BEFORE UPDATE OF delete_requested_at ON terminal_sessions WHEN NEW.delete_requested_at IS NULL`)

			got := ce.closeSession(sid)

			wantOutcome(t, got, wire.StatusFailed, reasonFailed)
			wantMessage(t, got, closeHiddenMessage)
			if m, gone := ce.mark(sid); gone || m == "" {
				t.Fatalf("mark %q gone %v; the refused clear left it", m, gone)
			}
		})
	}
}

// A host that stalls before the mark ends at its call bound: nothing
// marked, nothing cleaned.
func TestSessionClose_StalledHostBeforeTheMark(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ce := newCloseEnv(t)
		sid := ce.liveSession()
		ce.lp.stallLive = func() bool { return true }
		start := time.Now()

		got := ce.closeSession(sid)

		wantOutcome(t, got, wire.StatusFailed, reasonWriteFailed)
		wantMessage(t, got, sessionHostUnreachableMessage)
		if waited := time.Since(start); waited != closeHostCallTimeout {
			t.Fatalf("gave up after %v, want the host call bound %v", waited, closeHostCallTimeout)
		}
		ce.wantRowUnmarked(sid)
		if n := len(ce.cleanups()); n != 0 {
			t.Fatalf("%d cleanups", n)
		}
	})
}

// A stop the host never answers ends at its call bound.
func TestSessionClose_StalledStopIsBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ce := newCloseEnv(t)
		sid := ce.liveSession()
		ce.lp.stallStop = true
		start := time.Now()

		got := ce.closeSession(sid)

		wantOutcome(t, got, wire.StatusFailed, reasonConflict)
		wantMessage(t, got, closeNotStoppedMessage)
		// The stop's share ends closeStopVerify early; the Live after it
		// answers at once that the run is still there.
		if waited := time.Since(start); waited != closeStopWait-closeStopVerify {
			t.Fatalf("gave up after %v, want the stop's share %v", waited, closeStopWait-closeStopVerify)
		}
		ce.wantRowUnmarked(sid)
	})
}

// A host stalled for the stop and the read after it: the close still ends
// at the stop's whole budget, nothing marked.
func TestSessionClose_StalledHostEndsAtTheBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ce := newCloseEnv(t)
		sid := ce.liveSession()
		ce.lp.stallStop = true
		reads := 0
		ce.lp.stallLive = func() bool { reads++; return reads > 1 }
		ce.clock.follow() // the hub's Clock runs with the bubble's time
		start := time.Now()

		got := ce.closeSession(sid)

		wantOutcome(t, got, wire.StatusFailed, reasonConflict)
		wantMessage(t, got, closeNotStoppedMessage)
		if waited := time.Since(start); waited != closeStopWait {
			t.Fatalf("gave up after %v, want the stop's bound %v", waited, closeStopWait)
		}
		ce.wantRowUnmarked(sid)
	})
}

// A launch replaced near the end of the stop's budget (codex re-review 2):
// the re-read of the new run gets only what is left of the budget, not a
// fresh host-call bound, and a host that does not answer in it is the
// agent not stopping. Nothing is marked.
func TestSessionClose_RecheckAfterRelaunchKeepsTheBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ce := newCloseEnv(t)
		sid := ce.liveSession()
		ce.lp.duringStop = func() error {
			ce.clock.advance(closeStopWait - time.Second)
			ce.lp.mu.Lock()
			ce.lp.stallLive = func() bool { return true }
			ce.lp.mu.Unlock()
			return ErrRunChanged
		}
		start := time.Now()

		got := ce.closeSession(sid)

		wantOutcome(t, got, wire.StatusFailed, reasonConflict)
		wantMessage(t, got, closeNotStoppedMessage)
		if waited := time.Since(start); waited != time.Second {
			t.Fatalf("the re-read waited %v, want the budget's last %v", waited, time.Second)
		}
		ce.wantRowUnmarked(sid)
	})
}

// The stop's call ran out of the budget although the agent had exited (the
// production StopLaunch's last Forget took the rest, Claude re-review M4):
// the run's state read in the budget's last second says it exited, so the
// close goes on instead of saying the agent did not stop.
func TestSessionClose_StopOutOfTimeButExitedCloses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ce := newCloseEnv(t)
		sid := ce.liveSession()
		ce.lp.stallStop = true
		reads := 0
		ce.lp.stallLive = func() bool {
			if reads++; reads == 2 { // the read after the stop
				ce.exit(sid)
			}
			return false
		}
		start := time.Now()

		wantCloseResult(t, ce.closeSession(sid), closeOutcomeClosed)

		if waited := time.Since(start); waited > closeStopWait {
			t.Fatalf("took %v, past the stop's budget %v", waited, closeStopWait)
		}
		ce.wantRowGone(sid)
	})
}

// A stop that ran out of its share before its own Forget (codex residual
// P2): the run read as exited is forgotten on the host, best-effort, so the
// exited record does not keep the host from going idle.
func TestSessionClose_OverrunStopForgetsTheExitedRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ce := newCloseEnv(t)
		sid := ce.liveSession()
		ce.lp.stallStop = true
		reads := 0
		ce.lp.stallLive = func() bool {
			if reads++; reads == 2 {
				ce.exit(sid)
			}
			return false
		}

		wantCloseResult(t, ce.closeSession(sid), closeOutcomeClosed)

		if f := ce.lp.forgetCalls(); len(f) != 1 || f[0] != [2]uint64{uint64(sid), 1} {
			t.Fatalf("forgets %v, want row %d run 1", f, sid)
		}
		ce.wantRowGone(sid)
	})
}

// The best-effort Forget has its own bound outside the stop's budget, and
// neither its error nor its stall changes the close.
func TestSessionClose_ForgetFailureKeepsTheClose(t *testing.T) {
	for name, set := range map[string]func(*linePort){
		"error":   func(p *linePort) { p.forgetErr = errors.New("host refused") },
		"stalled": func(p *linePort) { p.stallForget = true },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ce := newCloseEnv(t)
				sid := ce.liveSession()
				ce.lp.stallStop = true
				set(ce.lp)
				reads := 0
				ce.lp.stallLive = func() bool {
					if reads++; reads == 2 {
						ce.exit(sid)
					}
					return false
				}
				start := time.Now()

				wantCloseResult(t, ce.closeSession(sid), closeOutcomeClosed)

				if len(ce.lp.forgetCalls()) != 1 {
					t.Fatalf("forgets %v, want one", ce.lp.forgetCalls())
				}
				if waited := time.Since(start); waited > closeStopWait-closeStopVerify+closeForgetTimeout {
					t.Fatalf("took %v, past the stop share plus the forget bound", waited)
				}
				ce.wantRowGone(sid)
			})
		})
	}
}

// A socket deadline (os.ErrDeadlineExceeded from the host client) can fire
// before the context's timer (codex residual P2): it is the stop running out
// of time, so the run's state is read before anything is claimed.
func TestSessionClose_SocketDeadlineOnStopIsVerified(t *testing.T) {
	sockErr := fmt.Errorf("listing the session host: %w", os.ErrDeadlineExceeded)
	t.Run("exited", func(t *testing.T) {
		ce := newCloseEnv(t)
		sid := ce.liveSession()
		ce.lp.duringStop = func() error { ce.exit(sid); return sockErr }

		wantCloseResult(t, ce.closeSession(sid), closeOutcomeClosed)

		if len(ce.lp.forgetCalls()) != 1 {
			t.Fatalf("forgets %v, want one", ce.lp.forgetCalls())
		}
		ce.wantRowGone(sid)
	})
	t.Run("still running", func(t *testing.T) {
		ce := newCloseEnv(t)
		sid := ce.liveSession()
		ce.lp.duringStop = func() error { return sockErr }

		got := ce.closeSession(sid)

		wantOutcome(t, got, wire.StatusFailed, reasonConflict)
		wantMessage(t, got, closeNotStoppedMessage)
		if n := len(ce.lp.forgetCalls()); n != 0 {
			t.Fatalf("%d forgets of a running run", n)
		}
		ce.wantRowUnmarked(sid)
	})
}

// A launch replaced close to the end of the budget, with time still left
// (codex residual P3): the new run still gets its stop, not a context that
// has already ended.
func TestSessionClose_RelaunchNearTheEdgeIsStillStopped(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ce := newCloseEnv(t)
		sid := ce.liveSession()
		ce.lp.duringStop = func() error {
			ce.clock.advance(closeStopWait - 800*time.Millisecond)
			ce.port.mu.Lock()
			l := ce.port.live[sid]
			l.Run = 2
			ce.port.live[sid] = l
			ce.port.mu.Unlock()
			return ErrRunChanged
		}
		ce.onPoll = func() { ce.exit(sid) }

		wantCloseResult(t, ce.closeSession(sid), closeOutcomeClosed)

		if l := ce.lp.launchCalls(); len(l) != 1 || l[0] != 2 {
			t.Fatalf("launches stopped %v, want the new run 2", l)
		}
	})
}

// The production StopLaunch waits for the exit itself and answers
// ErrStopNoExit when the run outlived its wait (codex P2-8): that is the
// agent not stopping, never "could not stop".
func TestSessionClose_StopWithoutExitIsNotStopped(t *testing.T) {
	ce := newCloseEnv(t)
	sid := ce.liveSession()
	ce.lp.duringStop = func() error { return ErrStopNoExit }

	got := ce.closeSession(sid)

	wantOutcome(t, got, wire.StatusFailed, reasonConflict)
	wantMessage(t, got, closeNotStoppedMessage)
	ce.wantRowUnmarked(sid)
	if n := len(ce.cleanups()); n != 0 {
		t.Fatalf("%d cleanups", n)
	}
}

// The phone confirmed a close of a finished session (no stop: true), and
// the agent started meanwhile (codex P1-2): the close never stops a run the
// owner was not told about. Nothing is stopped, marked or cleaned.
func TestSessionClose_LiveWithoutStopIsRefused(t *testing.T) {
	ce := newCloseEnv(t)
	sid := ce.liveSession()

	got := ce.h.sessionClose(context.Background(), ce.action(sessionCloseKind, entityStr(sid), nil, ce.device))

	wantOutcome(t, got, wire.StatusFailed, reasonConflict)
	wantMessage(t, got, closeStartedMessage)
	if s := ce.lp.stopCalls(); len(s) != 0 {
		t.Fatalf("stops %v, want none", s)
	}
	ce.wantRowUnmarked(sid)
	if n := len(ce.cleanups()); n != 0 {
		t.Fatalf("%d cleanups", n)
	}
}

// The Desktop's launch recovery deleted the marked row while the close's
// cleanup ran (it won the repository lock first): the DELETE writes no row,
// and the answer is closed, not kept (review M1, codex P1-1).
func TestSessionClose_RowDeletedElsewhereIsClosed(t *testing.T) {
	ce := newCloseEnv(t)
	sid := ce.agentSession("claude")
	ce.cleanup = func(context.Context, CloseRequest) (CloseResult, error) {
		ce.exec(`DELETE FROM terminal_sessions WHERE id = ?`, sid)
		return CloseResult{Kept: []CloseItem{}}, nil
	}

	wantCloseResult(t, ce.closeSession(sid), closeOutcomeClosed)

	ce.wantRowGone(sid)
	if ev := ce.closedEvents(); len(ev) != 1 || ev[0] != [2]int64{ce.wb, sid} {
		t.Fatalf("events %v", ev)
	}
}

// The Desktop's run of the same cleanup deleted the row and the close's
// own cleanup then failed (it found nothing left): the row is gone, so the
// answer is closed, not "nothing was removed" (codex P1-1).
func TestSessionClose_CleanupFailsAfterTheRowWentIsClosed(t *testing.T) {
	ce := newCloseEnv(t)
	sid := ce.agentSession("claude")
	ce.cleanup = func(context.Context, CloseRequest) (CloseResult, error) {
		ce.exec(`DELETE FROM terminal_sessions WHERE id = ?`, sid)
		return CloseResult{}, errors.New("session cleanup: no such session")
	}

	wantCloseResult(t, ce.closeSession(sid), closeOutcomeClosed)

	if ev := ce.closedEvents(); len(ev) != 1 {
		t.Fatalf("events %v", ev)
	}
}

// A Mac Resume took the mark back while the cleanup ran: the row stays, and
// the kept item says it was reopened, not that a session is in it (review
// M1/M2).
func TestSessionClose_MarkClearedIsReopened(t *testing.T) {
	ce := newCloseEnv(t)
	sid := ce.agentSession("claude")
	ce.cleanup = func(context.Context, CloseRequest) (CloseResult, error) {
		ce.exec(`UPDATE terminal_sessions SET delete_requested_at = NULL WHERE id = ?`, sid)
		return CloseResult{Kept: []CloseItem{}}, nil
	}

	kept := wantCloseResult(t, ce.closeSession(sid), closeOutcomeKept)

	if len(kept) != 1 || kept[0] != (CloseItem{Kind: "session", Name: closeItemSession, Reason: closeReasonReopened}) {
		t.Fatalf("kept %+v", kept)
	}
	ce.wantRowUnmarked(sid)
	if ev := ce.closedEvents(); len(ev) != 0 {
		t.Fatalf("events %v", ev)
	}
}

// A host that stalls on the re-check after the cleanup ends at its own
// bound: the row is kept (process_unknown) and visible again.
func TestSessionClose_StalledRecheckKeepsTheRow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ce := newCloseEnv(t)
		sid := ce.agentSession("claude")
		var cleaned atomic.Bool
		ce.cleanup = func(context.Context, CloseRequest) (CloseResult, error) {
			cleaned.Store(true)
			return CloseResult{Kept: []CloseItem{}}, nil
		}
		ce.lp.stallLive = cleaned.Load
		start := time.Now()

		kept := wantCloseResult(t, ce.closeSession(sid), closeOutcomeKept)

		if len(kept) != 1 || kept[0].Reason != closeReasonProcessUnknown {
			t.Fatalf("kept %+v", kept)
		}
		if waited := time.Since(start); waited != closeHostCallTimeout {
			t.Fatalf("re-check gave up after %v, want %v", waited, closeHostCallTimeout)
		}
		ce.wantRowUnmarked(sid)
	})
}

// The exit wait's 15 s start once the stop was accepted: host calls that
// took 13 s before it do not eat into it (spec: "within 15 s of the stop").
func TestSessionClose_StopBudgetStartsAtTheStop(t *testing.T) {
	ce := newCloseEnv(t)
	sid := ce.liveSession()
	ce.lp.duringLive = func() { ce.clock.advance(7 * time.Second) }
	ce.lp.duringStop = func() error {
		ce.clock.advance(6 * time.Second)
		return nil
	}
	polls := 0
	ce.onPoll = func() {
		if polls++; time.Duration(polls)*closeStopPoll >= 3*time.Second {
			ce.exit(sid)
		}
	}

	wantCloseResult(t, ce.closeSession(sid), closeOutcomeClosed)
	ce.wantRowGone(sid)
}

// A panic past the mark never leaves the row hidden: the mark is taken
// back and the answer says the close failed.
func TestSessionClose_PanicAfterTheMarkClearsIt(t *testing.T) {
	t.Run("cleanup", func(t *testing.T) {
		ce := newCloseEnv(t)
		sid := ce.agentSession("claude")
		ce.cleanup = func(context.Context, CloseRequest) (CloseResult, error) { panic("boom") }

		got := ce.closeSession(sid)

		wantOutcome(t, got, wire.StatusFailed, reasonFailed)
		wantMessage(t, got, closeInternalMessage)
		ce.wantRowUnmarked(sid)
	})
	t.Run("delete", func(t *testing.T) {
		ce := newCloseEnv(t)
		sid := ce.agentSession("claude")
		var cleaned atomic.Bool
		ce.cleanup = func(context.Context, CloseRequest) (CloseResult, error) {
			cleaned.Store(true)
			return CloseResult{Kept: []CloseItem{}}, nil
		}
		ce.lp.stallLive = func() bool {
			if cleaned.Load() {
				panic("boom")
			}
			return false
		}

		got := ce.closeSession(sid)

		wantOutcome(t, got, wire.StatusFailed, reasonFailed)
		wantMessage(t, got, closeInternalMessage)
		ce.wantRowUnmarked(sid)
		if ev := ce.closedEvents(); len(ev) != 0 {
			t.Fatalf("events %v", ev)
		}
	})
	t.Run("clear fails too", func(t *testing.T) {
		ce := newCloseEnv(t)
		sid := ce.agentSession("claude")
		ce.cleanup = func(context.Context, CloseRequest) (CloseResult, error) { panic("boom") }
		ce.trigger("no_clear", `BEFORE UPDATE OF delete_requested_at ON terminal_sessions WHEN NEW.delete_requested_at IS NULL`)

		got := ce.closeSession(sid)

		wantOutcome(t, got, wire.StatusFailed, reasonFailed)
		wantMessage(t, got, closeHiddenMessage)
	})
}
