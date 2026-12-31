package hub

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"log"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"watchtower/internal/aiconsent"
	"watchtower/internal/chat"
	"watchtower/internal/chatstore"
	"watchtower/internal/db"
	"watchtower/internal/fsutil"
	"watchtower/internal/hub/actions/handlers"
	"watchtower/internal/hub/state"
	"watchtower/internal/inboxtune"
	"watchtower/internal/orchestrator"
	"watchtower/internal/providers"
	"watchtower/internal/tools"
)

// The composed chats' turns from the phone — Inbox Tune (inbox redesign spec,
// "Phone Tune over the hub", ask #1997) and Watchman (Watchman mode spec §7):
// each is one composed `watchtower ai query
// --persist --compose <context type>` child — the path the Mac's panel
// runs —, which takes the conversation's turn lock, writes every row of its
// turn and ends its reply itself. The hub only spawns it, reads its start
// from its events and can stop it; it is no engine session (CHAT-03 does
// not count it).

// TuneOptions is how the daemon runs a Tune turn's child: its own binary,
// the --config it was started with and its resolved workspace (never the
// CLI's defaults: with several workspaces and no default a child naming
// none would be refused); the database is the one the hub reads. Provider is the configured AI provider
// id: a turn mounts the Tune tools only on a provider the registry runs as
// a CLI child (providers.RunsChild, AGENT-04), else it is draft-only.
type TuneOptions struct {
	Exe       string
	Workspace string
	Config    string
	Provider  func() string
}

// maxTuneChildren is how many Tune children the hub runs at once.
const maxTuneChildren = 2

// tunePublishEvery is the least time between two tune_feed nudges on a
// child's stdout events; its exit always nudges.
const tunePublishEvery = time.Second

// tuneRunnerConfig is a runner's setup: TuneOptions with the hub's database
// file, its tracked background (wiring.spawn: the hub's stop waits for the
// children's readers), the tune_feed nudge, the clock and the device
// records a Watchman goal turn's grants are read from (nil = unreadable).
type tuneRunnerConfig struct {
	Exe, Workspace, Config, DBPath string
	Provider                       func() string
	Spawn                          func(work func()) bool
	Publish                        func()
	Now                            func() time.Time
	Devices                        deviceReader
	// Ended (nil = none) runs after a child is reaped: its chat is free.
	Ended func()
	// Latency (nil = none) stores the timing samples of a taken message.
	Latency func([]state.LatencySample) error
}

// deviceReader reads one device record (state.Store.Device).
type deviceReader interface {
	Device(id string) (state.Device, bool, error)
}

// turnGrants are the grants a phone turn of a Watchman goal chat carries,
// as orchestrator.ParseAccess names, read from the device record at the
// spawn (a grant revoked while the turn waited is gone): "none" for a
// device that holds none, "" with no reader wired (no --turn-grants: the
// turn reads only). A record that cannot be read starts no child: whether the
// phone may still chat is not known, and a waiting message is tried again
// (handlers.startTaken). A device no longer linked
// (handlers.ErrTuneUnlinked) or whose Chat is now off
// (handlers.ErrTuneNotAllowed) is refused: no child.
func turnGrants(devices deviceReader, id string) (string, error) {
	if devices == nil {
		return "", nil
	}
	d, linked, err := devices.Device(id)
	if err != nil {
		return "", fmt.Errorf("reading the device of a phone turn: %w", err)
	}
	if !linked {
		return "", handlers.ErrTuneUnlinked
	}
	if !d.ChatAllowed {
		return "", handlers.ErrTuneNotAllowed
	}
	var grants []string
	if d.TypingAllowed {
		grants = append(grants, orchestrator.GrantTyping)
	}
	// As session_start: the owner's grant, the device's allow and typing.
	if d.StartSessionsGranted && d.StartSessionsAllowed && d.TypingAllowed {
		grants = append(grants, orchestrator.GrantStartSessions)
	}
	if d.PermissionsAllowed {
		grants = append(grants, orchestrator.GrantPermissions)
	}
	if len(grants) == 0 {
		return "none", nil
	}
	return strings.Join(grants, ","), nil
}

// tuneRunner is the hub's handlers.TuneRunner and the tune_feed source's
// sources.TuneTurns.
type tuneRunner struct {
	c tuneRunnerConfig

	mu       sync.Mutex
	children map[tuneKey]*tuneChild
	notices  map[int64]string // the last save_error line, by conversation
	stopping bool
	lastPub  time.Time

	// Test seams: beforeFork runs between a child's admission and its fork;
	// cancelPending once a Stop was recorded for a child not yet forked;
	// signalWaiting when a Stop waits on another's signal in flight; signal
	// (nil = SIGTERM) stops a child.
	beforeFork    func()
	cancelPending func()
	signalWaiting func()
	signal        func(*os.Process) error
}

// tuneKey names one child: its conversation and turn id.
type tuneKey struct {
	conv int64
	turn string
}

// tuneChild is one child, from its admission on: cmd and stdout are set
// once it runs, started once it wrote `started`; device is the phone that
// sent the turn (only it may stop it).
type tuneChild struct {
	conv    int64
	turn    string
	device  string
	takenAt time.Time // a taken message's (handlers.TuneTurn.TakenAt)
	cmd     *exec.Cmd
	stdout  io.ReadCloser
	started bool
	// cancel: a Stop came before the process was installed; Start sends it
	// right after the fork, records its result in cancelErr (os.ErrProcessDone
	// when the fork failed: nothing runs) and closes forked, which the
	// waiting Stop reads.
	cancel    bool
	cancelErr error
	forked    chan struct{}
	// The child's SIGTERM, sent once (signalOnce): sigDone with its
	// terminal result (delivered: nil, or os.ErrProcessDone), else the
	// attempt in flight that other callers wait on.
	sigDone   bool
	sigErr    error
	sigFlight *signalAttempt
	done      chan struct{}
}

// signalAttempt is one signal in flight: done closes once err is set.
type signalAttempt struct {
	done chan struct{}
	err  error
}

func newTuneRunner(c tuneRunnerConfig) *tuneRunner {
	if c.Now == nil {
		c.Now = time.Now
	}
	return &tuneRunner{c: c, children: map[tuneKey]*tuneChild{}, notices: map[int64]string{}}
}

// composedChat is how the hub runs the turns of one composed chat: its usage
// ledger purpose ("" = the plain chat's) and the tool surface it mounts ("" =
// none).
type composedChat struct{ purpose, surface string }

// composedChats are the hub's side of cmd's composeKinds, by context type. A
// Watchman turn mounts the surface's three tools (watchmangoal.ChatTools) and
// nothing else, as the Mac's does; the phone answers their cards through
// inbox_act. Its turn says it is the phone's (ownerTurnChat).
var composedChats = map[string]composedChat{
	chatstore.TuneContextType:  {purpose: inboxtune.ChatPurpose, surface: tools.SurfaceInboxTuning},
	db.WatchmanGoalContextType: {surface: tools.SurfaceWatchman},
}

// ownerTurnChat reports whether a turn of contextType carries the phone's
// access (--turn-origin phone, its grants and send time): the Watchman goal
// chat's, whose session tools write only what the grants allow (spec
// 2026-12-13-watchman-chat-session-control §4).
func ownerTurnChat(contextType string) bool {
	return contextType == db.WatchmanGoalContextType
}

// TuneArgv is a Tune turn's `watchtower` arguments: the composed turn of
// conversation t.ConversationID with turn id t.TurnID on the hub's
// workspace, database and config, with its chat's tools (composedChats) bound
// to the conversation's context when withTools is true. The text is never on it: it goes on stdin (CHAT-04).
// An edit or a regenerate adds --edit or --regenerate with its message id.
// A Watchman goal turn is always the phone's (--turn-origin
// phone, never the Mac's) with its send time and, when they were read, its
// grants.
func TuneArgv(workspace, config, dbPath string, t handlers.TuneTurn, withTools bool) []string {
	kind := composedChats[t.ContextType]
	args := []string{"ai", "query", "--prompt-stdin", "--events", "v2", "--persist",
		"--conversation", strconv.FormatInt(t.ConversationID, 10), "--turn", t.TurnID,
		"--compose", t.ContextType, "--owner-instructions"}
	if workspace != "" {
		args = append(args, "--workspace", workspace)
	}
	args = append(args, "--config", config, "--db-path", dbPath)
	if kind.purpose != "" {
		args = append(args, "--purpose", kind.purpose)
	}
	if withTools && kind.surface != "" {
		args = append(args, "--tools", "chat", "--surface", kind.surface,
			"--context-type", t.ContextType, "--context-id", t.ContextID)
	}
	if ownerTurnChat(t.ContextType) {
		args = append(args, "--turn-origin", orchestrator.OriginPhone)
		if t.Grants != "" {
			args = append(args, "--turn-grants", t.Grants)
		}
		// RFC3339Nano: a send time cut to the second ages the turn (TurnOrigin
		// parses both forms).
		args = append(args, "--turn-sent-at", t.SentAt.UTC().Format(time.RFC3339Nano))
	}
	// The child takes the message out of chat_taken_turns by --turn.
	if t.Taken() {
		args = append(args, "--taken")
	}
	for _, id := range t.AttachmentIDs {
		args = append(args, "--attachment", strconv.FormatInt(id, 10))
	}
	// An edit or a regenerate of a Watchman goal chat names its message by
	// id only (#3014 D8b).
	switch t.Mode {
	case handlers.TuneModeEdit:
		args = append(args, "--edit", strconv.FormatInt(t.MessageID, 10))
	case handlers.TuneModeRegenerate:
		args = append(args, "--regenerate", strconv.FormatInt(t.MessageID, 10))
	}
	return args
}

// command is t's child and its stdin: the daemon's binary in its own process
// group (a crash of the hub leaves it running to its end), as an owner call
// (BGAI-02: the owner's gesture the daemon hosts), with the text only on
// stdin and its stderr reduced to one content-free log line (tuneStderr). The
// child records its model call's usage itself (`ai query`).
func (r *tuneRunner) command(t handlers.TuneTurn) (*exec.Cmd, []byte, error) {
	// A Watchman chat's turn always mounts its tools: the child reads the
	// chat's model pick once, at its start, and drops them there when the
	// provider it runs on has no CLI child (#3014 D-M4), so the provider
	// and the tools come from one read. The hub never reads the pick.
	withTools := r.c.Provider != nil && (chatstore.PicksModel(t.ContextType) || providers.RunsChild(r.c.Provider()))
	var err error
	if ownerTurnChat(t.ContextType) {
		if t.Grants, err = turnGrants(r.c.Devices, t.Device); err != nil {
			return nil, nil, err
		}
	}
	text := t.Text
	ownerText := &text
	if t.Mode == handlers.TuneModeRegenerate {
		// A regenerate writes no owner row: its text is the prompt only.
		ownerText = nil
	}
	stdin, err := json.Marshal(struct {
		Prompt    string  `json:"prompt"`
		OwnerText *string `json:"owner_text"`
	}{Prompt: text, OwnerText: ownerText})
	if err != nil {
		return nil, nil, err
	}
	cmd := exec.Command(r.c.Exe, TuneArgv(r.c.Workspace, r.c.Config, r.c.DBPath, t, withTools)...)
	// The turn is the owner's (a phone turn verified by its grants): a hub
	// started from an agent's shell must not hand the child the markers the
	// CLI refuses an owner turn under.
	cmd.Env = aiconsent.WithoutAgentMarkers(aiconsent.OwnerEnv(os.Environ()))
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Stderr = &tuneStderr{conv: t.ConversationID, turn: t.TurnID, logf: log.Printf}
	return cmd, stdin, nil
}

// tuneStderr is a Tune child's stderr. A line may carry error detail (a
// path, a provider's message), and FILES-01 allows ids and error classes
// only, so nothing it writes reaches the hub's log: at the child's end one
// fixed line names the chat, the turn, how many lines it wrote and a
// fingerprint of them (report).
type tuneStderr struct {
	conv    int64
	turn    string
	logf    func(format string, args ...any)
	lines   int  // complete lines
	midLine bool // the last write ended inside a line
	sum     hash.Hash
}

func (w *tuneStderr) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if w.sum == nil {
		w.sum = sha256.New()
	}
	_, _ = w.sum.Write(p)
	w.lines += bytes.Count(p, []byte{'\n'})
	w.midLine = p[len(p)-1] != '\n'
	return len(p), nil
}

// report logs the child's stderr line, if it wrote any.
func (w *tuneStderr) report() {
	if w.sum == nil || w.logf == nil {
		return
	}
	lines := w.lines
	if w.midLine {
		lines++
	}
	w.logf("hub tune: chat %d turn %s: the child wrote %d stderr lines (fingerprint %s)",
		w.conv, w.turn, lines, hex.EncodeToString(w.sum.Sum(nil))[:12])
}

// startResult is what a child's reader reports about its start.
type startResult struct {
	st  handlers.TuneStart
	err error
}

// Start spawns t's child and waits for its start: `started`, an error event
// before it, or its end. ctx ending stops the wait, never the child. A turn
// whose child still runs is refused (ErrTuneTurnRunning), never replaced.
// The slot is taken before any descriptor is made, and the fork runs
// outside the runner's lock.
func (r *tuneRunner) Start(ctx context.Context, t handlers.TuneTurn) (handlers.TuneStart, error) {
	cmd, stdin, err := r.command(t)
	if err != nil {
		return handlers.TuneStart{}, err
	}
	key := tuneKey{conv: t.ConversationID, turn: t.TurnID}
	child := &tuneChild{conv: t.ConversationID, turn: t.TurnID, device: t.Device, takenAt: t.TakenAt, forked: make(chan struct{}), done: make(chan struct{})}
	r.mu.Lock()
	switch {
	case r.stopping:
		r.mu.Unlock()
		return handlers.TuneStart{}, handlers.ErrTuneStopping
	case r.children[key] != nil:
		r.mu.Unlock()
		return handlers.TuneStart{}, handlers.ErrTuneTurnRunning
	case len(r.children) >= maxTuneChildren:
		r.mu.Unlock()
		return handlers.TuneStart{}, handlers.ErrTuneFull
	}
	r.children[key] = child
	r.mu.Unlock()

	if r.beforeFork != nil {
		r.beforeFork()
	}
	cmd.Stdin = bytes.NewReader(stdin)
	stdout, err := cmd.StdoutPipe()
	if err == nil {
		if err = cmd.Start(); err != nil {
			_ = stdout.Close()
		}
	}
	if err != nil {
		r.mu.Lock()
		child.cancelErr = os.ErrProcessDone
		r.mu.Unlock()
		close(child.forked)
		r.forget(key, child)
		return handlers.TuneStart{}, fmt.Errorf("starting a Tune child: %w", err)
	}
	r.mu.Lock()
	child.cmd, child.stdout = cmd, stdout
	stopping, cancel := r.stopping, child.cancel
	r.mu.Unlock()
	if cancel {
		err := r.signalOnce(child)
		r.mu.Lock()
		child.cancelErr = err
		r.mu.Unlock()
	}
	close(child.forked)

	res := make(chan startResult, 1)
	if stopping || !r.c.Spawn(func() { r.read(key, child, res) }) {
		// The hub began stopping meanwhile: the child gets SIGTERM and is
		// reaped here. Its stdout is closed first, so a child writing on
		// its way out never blocks on a pipe nobody reads.
		_ = r.signalOnce(child)
		_ = stdout.Close()
		_ = cmd.Wait()
		cmd.Stderr.(*tuneStderr).report()
		r.forget(key, child)
		close(child.done)
		return handlers.TuneStart{}, handlers.ErrTuneStopping
	}
	select {
	case got := <-res:
		return got.st, got.err
	case <-ctx.Done():
		return handlers.TuneStart{}, ctx.Err()
	}
}

// read follows the child's stdout until it ends: the first `started` or
// error event answers Start, every event nudges tune_feed (at most once a
// tunePublishEvery), a save_error line is kept as the conversation's
// notice. Then it reaps the child and nudges once more.
func (r *tuneRunner) read(key tuneKey, c *tuneChild, res chan<- startResult) {
	answered := false
	var startedAt time.Time // of a taken message whose first text is to come
	answer := func(st handlers.TuneStart) {
		if !answered {
			answered = true
			res <- startResult{st: st}
		}
	}
	sc := bufio.NewScanner(c.stdout)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		var ev chat.Event
		if json.Unmarshal(sc.Bytes(), &ev) != nil {
			continue
		}
		switch ev.Type {
		case chat.EventStarted:
			r.mu.Lock()
			c.started = true
			delete(r.notices, c.conv)
			r.mu.Unlock()
			answer(handlers.TuneStart{Started: true, OwnerMessageID: ev.OwnerMessageID})
			if !c.takenAt.IsZero() {
				startedAt = r.c.Now()
				r.sample(state.StepTakenStarted, c.takenAt, startedAt)
			}
		case chat.EventTextDelta:
			if !startedAt.IsZero() {
				r.sample(state.StepStartedText, startedAt, r.c.Now())
				startedAt = time.Time{}
			}
		case chat.EventError:
			// The hub's stop cancels the child's work on its start, which the
			// child reports as an error: its end answers instead (below).
			if c.takenAt.IsZero() || !r.isStopping() {
				answer(handlers.TuneStart{Errored: true, Reason: ev.Reason, Message: ev.Message})
			}
		case chat.EventSaveError:
			r.mu.Lock()
			r.notices[c.conv] = ev.Message
			r.mu.Unlock()
		}
		r.nudge(false)
	}
	// Drain what the scanner left (a line over its buffer) so the child
	// never blocks on a full pipe, then reap it.
	_, _ = io.Copy(io.Discard, c.stdout)
	if err := c.cmd.Wait(); err != nil && !answered {
		log.Printf("hub tune: a turn's child ended before its start (%s)", errClass(err))
	}
	last := startResult{}
	if !c.takenAt.IsZero() && r.isStopping() {
		// The hub's stop ended it: no failed start of the message, which
		// waits for the next hub.
		last.err = handlers.ErrTuneStopping
	}
	if !answered {
		res <- last
	}
	if w, ok := c.cmd.Stderr.(*tuneStderr); ok {
		w.report()
	}
	r.forget(key, c)
	close(c.done)
	r.nudge(true)
	if r.c.Ended != nil {
		r.c.Ended()
	}
}

func (r *tuneRunner) isStopping() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stopping
}

// sample stores how long step of a taken message took; a failed write costs
// only the number.
func (r *tuneRunner) sample(step string, from, to time.Time) {
	if r.c.Latency == nil {
		return
	}
	s := state.LatencySample{At: to, Transport: state.TransportMac, Step: step, Kind: "tune_turn", MS: max(0, to.Sub(from).Milliseconds())}
	if err := r.c.Latency([]state.LatencySample{s}); err != nil {
		log.Printf("hub tune: storing a timing sample failed (%s)", errClass(err))
	}
}

// nudge publishes tune_feed: always when force, else at most once a
// tunePublishEvery.
func (r *tuneRunner) nudge(force bool) {
	if r.c.Publish == nil {
		return
	}
	now := r.c.Now()
	r.mu.Lock()
	due := force || r.lastPub.IsZero() || now.Sub(r.lastPub) >= tunePublishEvery
	if due {
		r.lastPub = now
	}
	r.mu.Unlock()
	if due {
		r.c.Publish()
	}
}

// forget drops c from the children, only while key still names c.
func (r *tuneRunner) forget(key tuneKey, c *tuneChild) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.children[key] == c {
		delete(r.children, key)
	}
}

// Cancel sends SIGTERM to the hub's own child of turnID in conv when device
// sent its turn (`ai query` takes it as the owner's Stop: its reply ends
// partial). found is false when the hub runs no such child; otherDevice
// when another phone sent it (nothing is sent). A child admitted but not
// yet forked keeps the Stop: Cancel waits for the fork and answers with the
// signal Start sends then. err is the signal's result: os.ErrProcessDone
// when the child already ended (or never forked), any other error when the
// Stop was not delivered. A child already signalled is not signalled again.
func (r *tuneRunner) Cancel(conv int64, turnID, device string) (found, otherDevice bool, err error) {
	r.mu.Lock()
	c, ok := r.children[tuneKey{conv: conv, turn: turnID}]
	pending := ok && c.device == device && c.cmd == nil
	if pending {
		c.cancel = true
	}
	r.mu.Unlock()
	if pending && r.cancelPending != nil {
		r.cancelPending()
	}
	switch {
	case !ok:
		return false, false, nil
	case c.device != device:
		return true, true, nil
	case pending:
		<-c.forked
		r.mu.Lock()
		defer r.mu.Unlock()
		return true, false, c.cancelErr
	}
	return true, false, r.signalOnce(c)
}

// signalOnce sends c SIGTERM once, whoever asks (a Stop, the pending Stop,
// the hub's stop). A caller that finds a signal in flight waits for it and
// gets its result; once a signal was delivered, or found the child gone,
// every later caller gets that terminal result (nil or os.ErrProcessDone)
// without a second signal. A real failure is returned to the callers of
// that attempt and leaves the child to be signalled again. The signal is
// never sent under r.mu. A child not yet forked is not signalled here (its
// Stop is pending: Start sends it).
func (r *tuneRunner) signalOnce(c *tuneChild) error {
	r.mu.Lock()
	switch {
	case c.sigDone:
		err := c.sigErr
		r.mu.Unlock()
		return err
	case c.sigFlight != nil:
		a := c.sigFlight
		r.mu.Unlock()
		if r.signalWaiting != nil {
			r.signalWaiting()
		}
		<-a.done
		return a.err
	case c.cmd == nil:
		r.mu.Unlock()
		return nil
	}
	a := &signalAttempt{done: make(chan struct{})}
	c.sigFlight = a
	p := c.cmd.Process
	r.mu.Unlock()
	var err error
	if r.signal != nil {
		err = r.signal(p)
	} else {
		err = p.Signal(syscall.SIGTERM)
	}
	r.mu.Lock()
	a.err, c.sigFlight = err, nil
	if err == nil || errors.Is(err, os.ErrProcessDone) {
		c.sigDone, c.sigErr = true, err
	}
	r.mu.Unlock()
	close(a.done)
	return err
}

// Held says whether conv's turn lock is held by any process (the Mac's
// child, the hub's, an orphan of a previous hub).
func (r *tuneRunner) Held(conv int64) (bool, error) {
	path, err := r.lockPath(conv)
	if err != nil {
		return false, err
	}
	return fsutil.ProbeLockFile(path)
}

func (r *tuneRunner) lockPath(conv int64) (string, error) {
	return chatstore.TurnLockPathFor(r.c.DBPath, conv)
}

// HubTurn is the turn id of a started child of the hub's in conv and the
// phone that sent it.
func (r *tuneRunner) HubTurn(conv int64) (turn, device string, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.children {
		if c.conv == conv && c.started {
			return c.turn, c.device, true
		}
	}
	return "", "", false
}

// Runs says whether the hub's child of turnID in conv lives, started or not.
func (r *tuneRunner) Runs(conv int64, turnID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.children[tuneKey{conv: conv, turn: turnID}] != nil
}

// Notice is the last save_error line a child of the hub's wrote for conv
// while the hub lives ("" = none since its newest start).
func (r *tuneRunner) Notice(conv int64) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.notices[conv]
}

// close refuses new children and sends SIGTERM to every running one: each
// ends its reply partial. The readers run on the hub's tracked background,
// which the hub's stop waits for (bounded).
func (r *tuneRunner) close() {
	r.mu.Lock()
	r.stopping = true
	var children []*tuneChild
	for _, c := range r.children {
		if c.cmd != nil { // a child still forking sees stopping in Start
			children = append(children, c)
		}
	}
	r.mu.Unlock()
	for _, c := range children {
		_ = r.signalOnce(c)
	}
}
