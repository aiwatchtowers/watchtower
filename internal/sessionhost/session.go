package sessionhost

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"
	"golang.org/x/sys/unix"

	"watchtower/internal/sessionagent"
)

// readChunk is the PTY read size; one read becomes one Output frame.
const readChunk = 32 << 10

// drainGrace is how long the exit path waits for the PTY reader to see the
// end of the stream after the child exited. A background process that still
// holds the terminal keeps the stream open, so the wait is bounded.
const drainGrace = 250 * time.Millisecond

// stopGrace is how long a Stop request waits after SIGHUP before it kills the
// session's process group (the same 3 s as the app's Stop Sessions).
const stopGrace = 3 * time.Second

type sessionKey struct {
	row int64
	run string
}

// session is one hosted PTY and its child.
type session struct {
	key       sessionKey
	scope     string
	agent     string
	profile   Profile // ProfileFor(agent)
	launch    uint64
	pid       int
	startedAt time.Time
	ptmx      *os.File
	cmd       *exec.Cmd
	ring      *Ring
	readDone  chan struct{}
	signal    func(pgid int, sig syscall.Signal) error // Stop's group signal
	// afterFunc starts Stop's kill timer: time.AfterFunc, or a test's.
	afterFunc func(time.Duration, func()) *time.Timer
	afterReap func()                           // test hook: between reap and drain
	logf      func(format string, args ...any) // Options.Logf; nil logs nothing
	// ringWritten is closed by the next output written to the ring; nil
	// until a waiter (a test) asks for it. Guarded by mu.
	ringWritten chan struct{}
	stopWatch   func() // ends the codex rollout watch; nil = none
	watched     bool   // a rollout watch runs for this session (SessionInfo.Watched)

	// wmu orders writes to the PTY: an owner's Input (with its prompt
	// update), an InputTo and a delivery's decide-then-write steps, so no
	// owner key lands between a delivery's prompt read and its bytes. Never
	// held while waiting for anything but the write; taken before mu.
	wmu sync.Mutex

	mu            sync.Mutex // guards the fields below
	modes         ModeTracker
	programStatus sessionagent.ProgramStatus
	conn          *conn
	exited        bool
	code          *int
	// reaped: cmd.Wait returned (the child is gone, its output may still
	// drain). A Stop after this point finds the exit natural.
	reaped bool
	// requested: a Stop request's SIGHUP reached the group; the Exit says so.
	requested bool
	// prompt: what the agent's prompt holds not submitted (Deliver's input).
	prompt   promptState
	killTime *time.Timer
}

// startSession launches req under a fresh PTY with exactly req.Env.
func startSession(req LaunchReq, launch uint64, ringSize int, now time.Time) (*session, error) {
	if req.Executable == "" {
		return nil, errors.New("launch: empty executable")
	}
	cmd := exec.Command(req.Executable, req.Args...) // the host runs what its owner's app asks for
	// A nil Env would make exec inherit the host's environment.
	cmd.Env = append([]string{}, req.Env...)
	cmd.Dir = req.Cwd
	ptmx, err := pty.StartWithAttrs(cmd, &pty.Winsize{Rows: req.Rows, Cols: req.Cols},
		&syscall.SysProcAttr{Setsid: true, Setctty: true})
	if err != nil {
		return nil, fmt.Errorf("launch %s: %w", req.Executable, err)
	}
	var programStatus sessionagent.ProgramStatus
	if a, ok := sessionagent.Of(req.Agent); ok {
		programStatus = a.NewProgramStatus()
	}
	return &session{
		programStatus: programStatus,
		key:           sessionKey{row: req.Row, run: req.Run},
		scope:         req.Scope,
		agent:         req.Agent,
		profile:       ProfileFor(req.Agent),
		launch:        launch,
		pid:           cmd.Process.Pid,
		startedAt:     now,
		ptmx:          ptmx,
		cmd:           cmd,
		ring:          NewRing(ringSize),
		readDone:      make(chan struct{}),
		signal:        killGroup,
		afterFunc:     time.AfterFunc,
	}, nil
}

// readLoop copies PTY output into the ring, the mode tracker and the bound
// connection until the stream ends. While no connection is bound it answers
// the terminal queries an agent waits for at startup (ModeTracker.TakeAnswers)
// in the viewer's place: a session launched in the background has no viewer,
// and Claude Code that gets no answer never switches the kitty keyboard
// protocol on, so Shift+Return would stay a plain Return for the whole run.
// A bound viewer answers itself; a viewer that attaches later gets the queries
// in the replay and drops its replies to it up to the attach's ReplayEnd, so
// a query is answered at most once. It goes unanswered when the reply queue
// is full (queueReplies drops and logs) and under an older app, which drops
// its replies for a fixed quiet period instead of up to ReplayEnd.
func (s *session) readLoop() {
	defer close(s.readDone)
	replies := make(chan []byte, replyQueue)
	defer close(replies)
	go s.writeReplies(replies)
	buf := make([]byte, readChunk)
	for {
		n, err := s.ptmx.Read(buf)
		if n > 0 {
			chunk := append([]byte(nil), buf[:n]...)
			s.mu.Lock()
			s.ring.Write(chunk)
			if s.ringWritten != nil {
				close(s.ringWritten)
				s.ringWritten = nil
			}
			s.modes.Observe(chunk)
			answers := s.modes.TakeAnswers()
			if s.programStatus != nil {
				s.programStatus.Observe(chunk)
			}
			if s.conn != nil {
				s.conn.send(Output, chunk)
			} else if len(answers) > 0 {
				s.queueReplies(replies, answers)
			}
			s.mu.Unlock()
		}
		if err != nil {
			return
		}
	}
}

// replyQueue bounds the host's query replies waiting to be written.
const replyQueue = 16

// queueReplies hands answers to the writer without blocking the read loop.
// When the writer is behind (a child that does not read its input, a long
// delivery holding wmu) the queue is full and the answers are dropped: the
// program that asked waits in vain (Claude Code then runs without the kitty
// keyboard protocol), so the drop is logged. Reports whether they were queued.
func (s *session) queueReplies(replies chan<- []byte, answers []byte) bool {
	select {
	case replies <- answers:
		return true
	default:
		if s.logf != nil {
			s.logf("session-host: session %d: dropped %d bytes of terminal query replies: the reply writer is behind",
				s.key.row, len(answers))
		}
		return false
	}
}

// writeReplies writes the host's query replies to the PTY in order, apart
// from readLoop so a child that does not read its input never stalls the
// output. It takes wmu, so a reply never lands inside a delivery's bytes.
func (s *session) writeReplies(replies <-chan []byte) {
	for b := range replies {
		s.wmu.Lock()
		_, _ = s.ptmx.Write(b) // the PTY closed: the run is over, nobody waits for the reply
		s.wmu.Unlock()
	}
}

// wait blocks until the child exits and its output is drained, then closes
// the PTY and returns the exit code (nil when killed by a signal).
func (s *session) wait() *int {
	_ = s.cmd.Wait() // the exit status is read from ProcessState below
	s.mu.Lock()
	s.reaped = true
	s.mu.Unlock()
	if s.afterReap != nil {
		s.afterReap()
	}
	select {
	case <-s.readDone:
	case <-time.After(drainGrace):
	}
	// Best effort: when a background process still holds the terminal, the
	// reader is blocked in Read and the close of a non-pollable fd defers
	// until that Read returns, so Output can still follow Exit. The client
	// ignores Output after Exit.
	_ = s.ptmx.Close()
	ps := s.cmd.ProcessState
	if ps == nil {
		return nil
	}
	if ws, ok := ps.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return nil
	}
	code := ps.ExitCode()
	if code < 0 {
		return nil
	}
	return &code
}

// writeOwnerInput records an attached client's Input in the prompt state and
// writes it to the PTY, in one step under wmu.
func (s *session) writeOwnerInput(b []byte) error {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	s.ownerInput(b)
	if _, err := s.ptmx.Write(b); err != nil {
		return err //nolint:wrapcheck // the caller names the operation
	}
	return nil
}

// ownerInput feeds one chunk of the owner's typing — an attached client's
// Input, never an InputTo (app writes such as the phone's Interrupt Esc are
// not the owner's and leave no draft) — into the prompt state. The caller writes the chunk to
// the PTY after this returns, so a delivery that checks the state under s.mu
// sees the draft before its bytes land.
func (s *session) ownerInput(b []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prompt.ownerInput(b, s.profile)
}

// setDialog records a PromptHint: whether a permission dialog is up.
func (s *session) setDialog(on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prompt.dialog = on
}

// promptHoldsText reports whether the prompt holds text not submitted (the
// owner's draft, a line left typed, or a line in its pause).
func (s *session) promptHoldsText() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.prompt.holdsText()
}

// bracketedPaste reports whether the session's terminal has bracketed paste
// on (DEC mode 2004, read from its output). Without it a delivery types
// nothing (no_paste_mode).
func (s *session) bracketedPaste() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.modes.On(bracketedPasteMode)
}

// infoLocked returns the session's list entry. The caller holds s.mu.
func (s *session) infoLocked() SessionInfo {
	var permissionPrompt *bool
	if !s.reaped && !s.exited && s.programStatus != nil {
		permissionPrompt = s.programStatus.PermissionPrompt()
	}
	return SessionInfo{
		Row:                   s.key.row,
		Run:                   s.key.run,
		Pid:                   s.pid,
		StartedAtMs:           s.startedAt.UnixMilli(),
		Exited:                s.exited,
		Code:                  s.code,
		Scope:                 s.scope,
		Launch:                s.launch,
		Agent:                 s.agent,
		Watched:               s.watched,
		CodexPermissionPrompt: permissionPrompt,
	}
}

// killGroup signals a process group: the default Options.signalGroup.
func killGroup(pgid int, sig syscall.Signal) error { return syscall.Kill(-pgid, sig) }

// stop signals the process group SIGHUP and kills it after stopGrace unless
// the child was reaped by then. Only a delivered SIGHUP marks the run
// requested, so its Exit carries Requested. alreadyExited reports that the
// child was already reaped (or its group gone): nothing was signalled and the
// exit stays natural. The decision is taken under s.mu against reaped, which
// wait sets as soon as cmd.Wait returns, so a Stop during the output drain
// never marks a natural exit. A child that exits on its own in the instant
// before the SIGHUP, before it is reaped, still reads as stopped.
func (s *session) stop() (alreadyExited bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reaped || s.exited {
		return true, nil
	}
	if s.killTime != nil {
		return false, nil // a stop is already under way
	}
	if err := s.signal(s.pid, syscall.SIGHUP); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return true, nil
		}
		return false, fmt.Errorf("stop: signal group: %w", err)
	}
	s.requested = true
	s.killTime = s.afterFunc(stopGrace, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if !s.reaped {
			_ = s.signal(s.pid, syscall.SIGKILL) // ESRCH: the group is already gone
		}
	})
	return false, nil
}

// resize sets the window size and signals the process group even when the
// size did not change, so a client can force a redraw. The ioctl runs inside
// the file's own reference (RawConn.Control) rather than on Fd(): a resize can
// race wait's Close, and Fd() would read the descriptor unsynchronised.
// Control fails only once the file is closed; that surfaces as os.ErrClosed.
func (s *session) resize(cols, rows uint16) error {
	rc, err := s.ptmx.SyscallConn()
	if err != nil {
		return fmt.Errorf("resize: %w", err)
	}
	var ioctlErr error
	if err := rc.Control(func(fd uintptr) {
		ioctlErr = unix.IoctlSetWinsize(int(fd), unix.TIOCSWINSZ, &unix.Winsize{Row: rows, Col: cols})
	}); err != nil {
		return fmt.Errorf("resize: %w (%v)", os.ErrClosed, err)
	}
	if ioctlErr != nil {
		return fmt.Errorf("resize: %w", ioctlErr)
	}
	if err := syscall.Kill(-s.pid, syscall.SIGWINCH); err != nil {
		return fmt.Errorf("resize: signal group: %w", err)
	}
	return nil
}
