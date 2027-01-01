package sessionstart

import (
	"context"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"watchtower/internal/askanswer"
	"watchtower/internal/hub/actions/handlers"
	"watchtower/internal/sessionhost"
)

// ErrNotRunning means the session has no running launch of that run in this
// workspace's scope.
var ErrNotRunning = errors.New("the session is not running")

// Port is the hub's handlers.SessionPort over session-host. Each Deliver
// dials its own connection, kept for the pause plus up to
// sessionhost.CheckTimeout of re-check (a native line up to the host's
// confirmation), so a slow session never holds a line for another one up
// (#3436). One connection serves everything else (lists, launches, InputTo,
// stops); Runs and PromptState have their own. A connection the client
// closed after a failure is dropped and dialled again (the host started
// first when none answers) on the next call.
type Port struct {
	d Deps
	// deliver is Warm's connection and the dial every Deliver copies.
	deliver slot
	// open are the Deliver connections in flight, closed by Close.
	openMu  sync.Mutex
	open    map[*sessionhost.Client]struct{}
	control slot
	// list is Runs' connection: a plain dial, never a host start.
	list slot
	// prompt is PromptState's connection (a plain dial), so its bounded
	// read never queues behind a control call.
	prompt slot
	closed atomic.Bool
	// work is the early starts' background part. Close cancels it and waits
	// for it until closeBound's channel fires (a seam for the tests).
	work       *earlyWork
	closeBound func() <-chan struct{}
}

// NewPort is the hub's session port (a handlers.SessionPort); client (may
// be nil: dialled on first use) is its delivery connection.
func NewPort(d Deps, client *sessionhost.Client) *Port { return newPort(d, client) }

var _ handlers.SessionPort = (*Port)(nil)
var _ handlers.LaunchForgetter = (*Port)(nil)
var _ handlers.InterruptedStartFailer = (*Port)(nil)

// OpenPort makes sure a host answers (starting one when none does) and
// returns the port on a fresh delivery connection; Close it with the hub.
func OpenPort(ctx context.Context, d Deps) (*Port, error) {
	socket, err := d.socket()
	if err != nil {
		return nil, err
	}
	c, err := dialHost(ctx, socket, d.CLIPath)
	if err != nil {
		return nil, err
	}
	return newPort(d, c), nil
}

// newPort resolves the socket once; a socket that cannot be resolved (an
// unusable Linux socket folder) is every slot's answer.
func newPort(d Deps, client *sessionhost.Client) *Port {
	if d.LaunchWatch == 0 {
		d.LaunchWatch = DefaultLaunchWatch
	}
	socket, err := d.socket()
	p := &Port{d: d, open: map[*sessionhost.Client]struct{}{}, work: newEarlyWork(), closeBound: defaultCloseBound}
	p.deliver = newSlot(socket, err, d.CLIPath, false)
	p.deliver.c = client
	p.control = newSlot(socket, err, d.CLIPath, false)
	p.list = newSlot(socket, err, "", true)
	p.prompt = newSlot(socket, err, "", true)
	return p
}

// CheckWatchmanStart is the refusal a start Watchman makes of agent ("" =
// the default agent now) would get for having no guard, with nothing
// started; nil for any other agent, one the start itself refuses included.
func (p *Port) CheckWatchmanStart(ctx context.Context, agent string) error {
	kind, err := startAgent(p.d, agent)
	if err != nil {
		return nil //nolint:nilerr // the start reports it, as an ordinary failure
	}
	return checkGuarded(WithWatchmanStart(ctx), kind)
}

// Warm reaches the host now (starting one when none answers) on the
// delivery connection, instead of at the first session action.
func (p *Port) Warm(ctx context.Context) error {
	_, err := p.deliver.get(ctx)
	return err
}

// Close closes every connection, the deliveries in flight included (their
// calls end with an error; later calls fail; a Start refuses before writing
// a row); the hosted sessions keep running. The background part of early
// starts is cancelled first and given closeBound to end and record why; past
// it, it loses its connections and records its reason without the host.
func (p *Port) Close() error {
	p.closed.Store(true)
	p.work.close(p.closeBound)
	p.openMu.Lock()
	open := p.open
	p.open = nil
	p.openMu.Unlock()
	for c := range open {
		_ = c.Close()
	}
	p.deliver.close()
	p.control.close()
	p.list.close()
	p.prompt.close()
	return nil
}

// Live reads the session from the host's list, this workspace's scope only.
func (p *Port) Live(ctx context.Context, sessionID int64) (handlers.LiveRun, bool, error) {
	info, ok, err := p.find(ctx, sessionID)
	if err != nil {
		return handlers.LiveRun{}, false, err
	}
	if !ok || info.Exited {
		// A run still live in an earlier session host (#3134) is the
		// session's live run (StopLaunch stops it there; typing into it is
		// not offered: Deliver and Interrupt read the primary host only).
		lr, lok, lerr := p.d.legacyRunOf(ctx, sessionID)
		if lerr != nil {
			return handlers.LiveRun{}, false, lerr
		}
		if lok {
			info, ok = lr.Info, true
			// Each host numbers a row's launches from 1: an earlier host's
			// launch is tagged with that host, so StopLaunch never stops a
			// run of another host that carries the same number.
			info.Launch = p.d.tagLegacyLaunch(lr)
		}
	}
	if !ok {
		return handlers.LiveRun{}, false, nil
	}
	l := handlers.LiveRun{SessionID: sessionID, Run: info.Launch, Agent: info.Agent, Exited: info.Exited}
	if info.StartedAtMs > 0 {
		l.StartedAt = time.UnixMilli(info.StartedAtMs)
	}
	return l, true, nil
}

// ErrHostNotRunning is Runs' answer when no session host answers: nothing
// runs (Runs never starts a host).
var ErrHostNotRunning = errors.New("no session host answers")

// Runs is every session of this workspace's scope that has a running launch
// on the host, by row, with the newest running launch's start (the hub's
// slice liveness: the same host list Live reads, in one call). It only dials
// a host that runs, on its own connection — a poll never starts one (the
// host's idle exit stays in force); none answering is ErrHostNotRunning.
func (p *Port) Runs(ctx context.Context) (map[int64]time.Time, error) {
	runs, _, err := p.RunsWithPrompts(ctx)
	return runs, err
}

// RunsWithPrompts reads the run starts and the visible Codex permission dialogs
// in the same host snapshot. A row absent from prompts has no display signal.
func (p *Port) RunsWithPrompts(ctx context.Context) (runs map[int64]time.Time, prompts map[int64]bool, err error) {
	c, err := p.list.get(ctx)
	if err != nil {
		if errors.Is(err, errPortClosed) {
			return nil, nil, err
		}
		if !hostAbsent(err) {
			// A primary host that is there but does not answer is not "no
			// run": the error stays as it was, and the caller (cleanup's
			// LiveRows) refuses it (fail closed).
			return nil, nil, fmt.Errorf("%w: %w", ErrHostNotRunning, err)
		}
		// No primary host: the earlier hosts' live runs (#3134) are still
		// live; none there keeps ErrHostNotRunning.
		legacy, lerr := p.d.legacyLive(ctx)
		if lerr != nil {
			return nil, nil, lerr
		}
		if len(legacy) > 0 {
			return withLegacyRuns(nil, legacy), map[int64]bool{}, nil
		}
		return nil, nil, fmt.Errorf("%w: %w", ErrHostNotRunning, err)
	}
	list, err := c.List(ctx)
	p.list.done(c, err)
	if err != nil {
		return nil, nil, fmt.Errorf("listing the session host: %w", err)
	}
	runs, prompts = liveRunSnapshot(list, p.d.scope())
	legacy, err := p.d.legacyLive(ctx)
	if err != nil {
		return nil, nil, err
	}
	return withLegacyRuns(runs, legacy), prompts, nil
}

func liveRunSnapshot(list []sessionhost.SessionInfo, scope string) (runs map[int64]time.Time, prompts map[int64]bool) {
	runs = map[int64]time.Time{}
	prompts = map[int64]bool{}
	launches := map[int64]uint64{}
	for _, info := range list {
		if info.Scope != scope || info.Exited {
			continue
		}
		if launch, seen := launches[info.Row]; seen {
			// More than one live PTY names this row. Keep its newest run's
			// start for liveness, but neither screen owns the displayed dialog.
			delete(prompts, info.Row)
			if launch >= info.Launch {
				continue
			}
		} else if info.CodexPermissionPrompt != nil && info.StartedAtMs > 0 {
			prompts[info.Row] = *info.CodexPermissionPrompt
		}
		launches[info.Row] = info.Launch
		var at time.Time
		if info.StartedAtMs > 0 {
			at = time.UnixMilli(info.StartedAtMs)
		}
		runs[info.Row] = at
	}
	return runs, prompts
}

// Deliver types one line through the host's typed-never-submitted delivery
// (PROJ-12): the caller's check runs once before the paste (its answer is
// the request's SubmitIf: no Return unless the hooks reported and no dialog
// shows; an open tool call only delays it) and again after the pause. A launch other than r.Run, or none, is
// no_session; a text that cleans to nothing comes back as the host's error.
// An error from before the request went to the host (the session not read,
// no connection) wraps askanswer.ErrDeliverNotSent: nothing was pasted.
func (p *Port) Deliver(ctx context.Context, r handlers.DeliverRequest) (handlers.DeliverResult, error) {
	info, ok, err := p.find(ctx, r.SessionID)
	if err != nil {
		return handlers.DeliverResult{}, fmt.Errorf("%w: %w", askanswer.ErrDeliverNotSent, err)
	}
	if !ok || info.Exited || info.Launch != r.Run {
		return handlers.DeliverResult{Outcome: handlers.DeliverNoSession}, nil
	}
	check := func(ctx context.Context) sessionhost.DeliverCheckReplyMsg {
		if r.Check == nil {
			return sessionhost.DeliverCheckReplyMsg{Fresh: true, CanSubmit: true}
		}
		a := r.Check(ctx)
		return sessionhost.DeliverCheckReplyMsg{Fresh: a.Fresh, CanSubmit: a.CanSubmit, AnswersDialog: a.AnswersDialog, ToolOpen: a.ToolOpen}
	}
	pctx, cancel := context.WithTimeout(ctx, sessionhost.CheckTimeout)
	pre := check(pctx)
	cancel()
	c, err := p.dialDelivery(ctx)
	if err != nil {
		return handlers.DeliverResult{}, fmt.Errorf("%w: %w", askanswer.ErrDeliverNotSent, err)
	}
	defer p.endDelivery(c)
	req := sessionhost.DeliverReq{
		Row: info.Row, Run: info.Run, Launch: info.Launch, Text: r.Text,
		KeepLineBreaks: r.KeepLineBreaks, KeepFormat: r.KeepFormat, SettleMs: int(r.Settle / time.Millisecond),
		SubmitIf: pre.Fresh && (pre.CanSubmit || pre.ToolOpen), HoldIfPromptText: r.HoldIfPromptText,
		NeverHold: r.NeverHold,
	}
	if r.AllowNative {
		// No conversation id (none recorded, or the row not read) leaves the
		// line to the paste: the host routes natively only for a match.
		req.AllowNative, req.Conversation = true, p.conversation(r.SessionID)
	}
	out, err := c.Deliver(ctx, req, check)
	if errors.Is(err, sessionhost.ErrDeliverNotWritten) {
		return handlers.DeliverResult{}, fmt.Errorf("%w: %w", askanswer.ErrDeliverNotSent, err)
	}
	if err != nil {
		return handlers.DeliverResult{}, fmt.Errorf("delivering into session %d: %w", r.SessionID, err)
	}
	return handlers.DeliverResult{Outcome: out.Outcome, Reason: out.Reason, ReturnHeld: out.ReturnHeld}, nil
}

// dialDelivery dials a connection for one Deliver and registers it, so
// Close ends it; after Close it refuses.
func (p *Port) dialDelivery(ctx context.Context) (*sessionhost.Client, error) {
	if p.closed.Load() {
		return nil, errPortClosed
	}
	c, err := p.deliver.dialNew(ctx)
	if err != nil {
		return nil, err
	}
	p.openMu.Lock()
	defer p.openMu.Unlock()
	if p.open == nil {
		_ = c.Close()
		return nil, errPortClosed
	}
	p.open[c] = struct{}{}
	return c, nil
}

func (p *Port) endDelivery(c *sessionhost.Client) {
	p.openMu.Lock()
	if p.open != nil {
		delete(p.open, c)
	}
	p.openMu.Unlock()
	_ = c.Close()
}

// conversation is the agent's conversation id the session's row holds ("" =
// none, or no database). A failed read is logged and gives "": the line is
// pasted, as on the Mac (SessionLineDelivery.conversationReader).
func (p *Port) conversation(sessionID int64) string {
	if p.d.DB == nil {
		return ""
	}
	s, err := p.d.DB.GetTerminalSession(sessionID)
	if err != nil {
		log.Printf("sessionstart: session %d: conversation read failed (%v); the line is pasted", sessionID, err)
		return ""
	}
	if s == nil || !s.AgentSessionID.Valid {
		return ""
	}
	return s.AgentSessionID.String
}

// Interrupt writes one Esc to the session's run through InputTo: it never
// attaches and never counts as the owner's typing (PROJ-21).
func (p *Port) Interrupt(ctx context.Context, sessionID int64, run uint64) error {
	info, ok, err := p.find(ctx, sessionID)
	if err != nil {
		return err
	}
	if !ok || info.Exited || info.Launch != run {
		return ErrNotRunning
	}
	c, err := p.control.get(ctx)
	if err != nil {
		return err
	}
	err = c.InputTo(ctx, sessionhost.InputToReq{Row: info.Row, Run: info.Run, Launch: info.Launch, Data: []byte{0x1b}})
	p.control.done(c, err)
	if err != nil {
		return fmt.Errorf("interrupting session %d: %w", sessionID, err)
	}
	return nil
}

// PromptState reads whether the prompt of the session's run holds text not
// submitted (the host writes nothing), on its own connection and within
// sessionhost.PromptStateTimeout however busy the other connections are.
// known is false on every error: a run that is not this one, or that exited
// before the host read it (ErrNotRunning), a host without the request
// (sessionhost.ErrFeatureMissing, never sent there), no host, a timeout or a
// dropped connection — none of them is an empty prompt.
func (p *Port) PromptState(ctx context.Context, sessionID int64, run uint64) (holds, known bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, sessionhost.PromptStateTimeout)
	defer cancel()
	c, err := p.prompt.get(ctx)
	if err != nil {
		return false, false, err
	}
	list, err := c.List(ctx)
	p.prompt.done(c, err)
	if err != nil {
		return false, false, fmt.Errorf("listing the session host: %w", err)
	}
	info, ok := findRun(list, p.d.scope(), sessionID)
	if !ok || info.Exited || info.Launch != run {
		return false, false, ErrNotRunning
	}
	r, err := c.PromptState(ctx, sessionhost.PromptStateMsg{Row: info.Row, Run: info.Run, Launch: info.Launch})
	p.prompt.done(c, err)
	if hostSaysNotRunning(err) {
		// The run exited (or was forgotten, or relaunched) since the list.
		return false, false, ErrNotRunning
	}
	if err != nil {
		return false, false, fmt.Errorf("reading session %d's prompt: %w", sessionID, err)
	}
	return r.HoldsText, r.Known, nil
}

// hostSaysNotRunning reports the host's refusal of a request for a run it
// has no running launch of (Server.running's three answers); any other
// Error frame is not one.
func hostSaysNotRunning(err error) bool {
	var he *sessionhost.HostError
	if !errors.As(err, &he) {
		return false
	}
	m := he.Message
	return strings.Contains(m, ": no session row ") || strings.Contains(m, " is not running") || strings.Contains(m, " is launch ")
}

// Start starts a session (Start) and answers once its launch was checked,
// as the Swift handler's launchCheck and launch watch do: a refused launch,
// an unreachable host or a failed placement is an error (failed
// write_failed), an exit 127 within the watch *handlers.AgentNotFoundError.
// The row itself is written first, so the Desktop shows it Starting… while
// this runs. With r.Early the answer comes earlier and the rest runs in the
// background (startEarly).
func (p *Port) Start(ctx context.Context, r handlers.StartRequest) (handlers.StartResult, error) {
	if p.closed.Load() {
		return handlers.StartResult{}, errPortClosed
	}
	d := p.d
	d.host = p.control.lease
	if r.Early != nil {
		return p.startEarly(ctx, d, r)
	}
	return Start(ctx, d, r)
}

// Stop is a host Stop request (Stop).
func (p *Port) Stop(ctx context.Context, sessionID int64) error {
	// An earlier host that cannot be asked stops nothing (Stop).
	if _, err := p.d.legacyLive(ctx); err != nil {
		return err
	}
	c, err := p.control.get(ctx)
	if err != nil {
		return err
	}
	err = stopOn(ctx, c, p.d.scope(), sessionID)
	p.control.done(c, err)
	if err != nil {
		return err
	}
	_, err = p.d.stopLegacyIn(ctx, "", sessionID, 0)
	return err
}

// StopLaunch is Stop for the one launch the caller observed: a run that is
// gone or relaunched since is ErrRunChanged, nothing stopped. A launch Live
// read in an earlier host (tagged legacyLaunch) is stopped there only.
func (p *Port) StopLaunch(ctx context.Context, sessionID int64, launch uint64) error {
	if p.closed.Load() {
		return errPortClosed
	}
	if socket, n, ok := p.d.untagLegacyLaunch(launch); ok {
		if socket == "" {
			return ErrRunChanged // that host is no longer asked
		}
		stopped, err := p.d.stopLegacyIn(ctx, socket, sessionID, n)
		if err != nil {
			return err
		}
		if !stopped {
			return ErrRunChanged
		}
		return nil
	}
	c, err := p.control.get(ctx)
	if err != nil {
		return err
	}
	list, err := c.List(ctx)
	if err != nil {
		p.control.done(c, err)
		return fmt.Errorf("listing the session host: %w", err)
	}
	if info, ok := findRun(list, p.d.scope(), sessionID); !ok || info.Exited {
		p.control.done(c, nil)
		if launch != 0 {
			return ErrRunChanged // this host's launch is gone
		}
		// Nothing live here: the row's runs in an earlier host (#3134).
		_, lerr := p.d.stopLegacyIn(ctx, "", sessionID, 0)
		return lerr
	}
	err = stopLaunchOn(ctx, c, p.d.scope(), sessionID, launch)
	if errors.Is(err, ErrRunChanged) {
		p.control.done(c, nil) // the connection is fine
	} else {
		p.control.done(c, err)
	}
	return err
}

// ForgetLaunch drops the session's exited launch from the host
// (handlers.LaunchForgetter): a launch gone, or still running, is left as it
// is, and a run the host already forgot is not an error.
func (p *Port) ForgetLaunch(ctx context.Context, sessionID int64, launch uint64) error {
	c, err := p.control.get(ctx)
	if err != nil {
		return err
	}
	err = forgetLaunchOn(ctx, c, p.d.scope(), sessionID, launch)
	p.control.done(c, err)
	return err
}

// RemoveSessionFolder removes the deleted session's own folder
// (handlers.SessionFolderRemover, RemoveSessionDirs): a row still there or a
// launch still running keeps it.
func (p *Port) RemoveSessionFolder(ctx context.Context, sessionID int64) error {
	return RemoveSessionDirs(ctx, p.d.DB, filepath.Dir(p.d.DBPath), []int64{sessionID}, p.Runs)
}

var _ handlers.SessionFolderRemover = (*Port)(nil)

// find is the session's run in this scope on the control connection.
func (p *Port) find(ctx context.Context, sessionID int64) (sessionhost.SessionInfo, bool, error) {
	c, err := p.control.get(ctx)
	if err != nil {
		return sessionhost.SessionInfo{}, false, err
	}
	list, err := c.List(ctx)
	p.control.done(c, err)
	if err != nil {
		return sessionhost.SessionInfo{}, false, fmt.Errorf("listing the session host: %w", err)
	}
	info, ok := findRun(list, p.d.scope(), sessionID)
	return info, ok, nil
}

// slot is one lazily dialled host connection.
type slot struct {
	socket, exe string
	// socketErr is why the socket could not be resolved; get returns it.
	socketErr error
	// dialOnly dials a host that runs and never starts one.
	dialOnly bool
	// dial replaces the socket dial (tests: an in-memory host).
	dial func(context.Context) (*sessionhost.Client, error)

	// turn guards the fields below: a one-slot channel, so a get waiting
	// out another caller's dial gives up when its ctx ends.
	turn   chan struct{}
	c      *sessionhost.Client
	closed bool
}

func newSlot(socket string, socketErr error, exe string, dialOnly bool) slot {
	return slot{socket: socket, socketErr: socketErr, exe: exe, dialOnly: dialOnly, turn: make(chan struct{}, 1)}
}

// errPortClosed answers a call after Close.
var errPortClosed = errors.New("the session port is closed")

func (s *slot) lock(ctx context.Context) error {
	select {
	case s.turn <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err() //nolint:wrapcheck // the caller's own cancellation
	}
}

func (s *slot) unlock() { <-s.turn }

func (s *slot) get(ctx context.Context) (*sessionhost.Client, error) {
	if err := s.lock(ctx); err != nil {
		return nil, err
	}
	defer s.unlock()
	if s.closed {
		return nil, errPortClosed
	}
	if s.c != nil && !s.c.Dead() {
		return s.c, nil
	}
	if s.c != nil {
		// Dead after a caller's failure that has not dropped it (done never
		// waits for the slot): replaced here.
		_ = s.c.Close()
		s.c = nil
	}
	c, err := s.dialNew(ctx)
	if err != nil {
		return nil, err
	}
	s.c = c
	return c, nil
}

// dialNew dials a connection the slot does not keep.
func (s *slot) dialNew(ctx context.Context) (*sessionhost.Client, error) {
	if s.socketErr != nil {
		return nil, s.socketErr
	}
	switch {
	case s.dial != nil:
		return s.dial(ctx)
	case s.dialOnly:
		return sessionhost.Dial(ctx, s.socket)
	default:
		return dialHost(ctx, s.socket, s.exe)
	}
}

// done drops c once the client closed it (a failure that left its stream
// out of step): the next call dials again. Other errors (the host's own
// answer, a database or build error of the caller) keep it. It never waits:
// while another caller holds the slot (a redial, say), the dead client is
// left to get, which replaces a dead client itself.
func (s *slot) done(c *sessionhost.Client, _ error) {
	if !c.Dead() {
		return
	}
	select {
	case s.turn <- struct{}{}:
	default:
		return
	}
	defer s.unlock()
	if s.c == c {
		_ = s.c.Close()
		s.c = nil
	}
}

func (s *slot) lease(ctx context.Context) (*sessionhost.Client, func(error), error) {
	c, err := s.get(ctx)
	if err != nil {
		return nil, nil, err
	}
	return c, func(err error) { s.done(c, err) }, nil
}

func (s *slot) close() {
	_ = s.lock(context.Background())
	defer s.unlock()
	s.closed = true
	if s.c != nil {
		_ = s.c.Close()
		s.c = nil
	}
}
