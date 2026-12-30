package hub

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"watchtower/internal/aiconsent"
	"watchtower/internal/chat"
	"watchtower/internal/chatstore"
	"watchtower/internal/fsutil"
	"watchtower/internal/hub/actions/handlers"
	hubslices "watchtower/internal/hub/slices"
	"watchtower/internal/hub/state"
	"watchtower/internal/hub/transport"
	"watchtower/internal/policy"
)

// The Tune runner's tests run the test binary itself as the `watchtower ai
// query` child (TestMain hands a process started with `ai query` and
// tuneStubDirEnv to runTuneStub). The stub reads its behaviour from its turn
// id, hub-<mode>-<n>:
//   - started: takes the turn lock, writes `started`, waits on its FIFO
//     (<dir>/<turn>.fifo) for one line, writes a text delta, a save_error
//     and turn_done, and exits;
//   - error: writes an error event with reason <n> (exit 0);
//   - die: exits 1 without a line;
//   - orphan: as started, but ignores SIGPIPE and, released, keeps writing
//     to its stdout, then marks <dir>/<turn>.done and exits;
//   - prepare: once SIGTERM is handled writes a line to its FIFO and hangs,
//     as the CLI preparing the message: the SIGTERM cancels that, and the CLI
//     says so in an error event without a reason.
//
// A SIGTERM marks <dir>/<turn>.term and exits 0. Every test kills the
// stubs' process groups and waits for them in its cleanup.
const tuneStubDirEnv = "WATCHTOWER_TEST_TUNE_STUB_DIR"

// runTuneStub is the stub child's main; it returns the exit code.
func runTuneStub(dir string, args []string) int {
	var conv int64
	var turn, dbPath string
	for i := 0; i+1 < len(args); i++ {
		switch args[i] {
		case "--conversation":
			conv, _ = strconv.ParseInt(args[i+1], 10, 64)
		case "--turn":
			turn = args[i+1]
		case "--db-path":
			dbPath = args[i+1]
		}
	}
	mode, arg, _ := strings.Cut(strings.TrimPrefix(turn, "hub-"), "-")
	mark := func(name string) { _ = os.WriteFile(filepath.Join(dir, turn+"."+name), nil, 0o600) }
	emit := func(e chat.Event) error {
		b, _ := json.Marshal(e)
		_, err := os.Stdout.Write(append(b, '\n'))
		return err
	}
	term := make(chan os.Signal, 1)
	signal.Notify(term, syscall.SIGTERM)
	go func() {
		<-term
		mark("term")
		if mode == "prepare" {
			_ = emit(chat.Event{Type: chat.EventError, Code: chat.CodeInternal, Message: "context canceled"})
		}
		os.Exit(0)
	}()
	switch mode {
	case "prepare":
		if os.WriteFile(filepath.Join(dir, turn+".fifo"), []byte("ready\n"), 0o600) != nil {
			return 5
		}
		select {}
	case "error":
		_ = emit(chat.Event{Type: chat.EventError, Code: chat.CodeInternal, Reason: arg, Message: "refused"})
		return 0
	case "die":
		return 1
	case "orphan":
		signal.Ignore(syscall.SIGPIPE)
	}
	path, err := chatstore.TurnLockPathFor(dbPath, conv)
	if err != nil || os.MkdirAll(filepath.Dir(path), 0o700) != nil {
		return 3
	}
	release, err := fsutil.LockFile(context.Background(), path)
	if err != nil {
		return 4
	}
	defer release()
	_ = emit(chat.Event{Type: chat.EventStarted, TurnID: turn, ConversationID: conv, OwnerMessageID: 41, AssistantMessageID: 42})
	f, err := os.Open(filepath.Join(dir, turn+".fifo"))
	if err != nil {
		return 5
	}
	_, _ = bufio.NewReader(f).ReadString('\n')
	_ = f.Close()
	if mode == "orphan" {
		for range 50 {
			_ = emit(chat.Event{Type: chat.EventTextDelta, TurnID: turn, Text: "more"})
		}
		mark("done")
		return 0
	}
	_ = emit(chat.Event{Type: chat.EventTextDelta, TurnID: turn, Text: "Hello"})
	_ = emit(chat.Event{Type: chat.EventSaveError, TurnID: turn, Message: "Your Mac could not save the end of this reply"})
	_ = emit(chat.Event{Type: chat.EventTurnDone, TurnID: turn, Status: chat.StatusComplete})
	return 0
}

// tuneRunnerRig is a runner over the test binary as its child, with a
// tracked background (as the wiring's spawn) and a fake clock.
type tuneRunnerRig struct {
	t         *testing.T
	r         *tuneRunner
	dir       string
	dbPath    string
	bg        sync.WaitGroup
	mu        sync.Mutex
	now       time.Time
	published int
}

func newTuneRunnerRig(t *testing.T) *tuneRunnerRig {
	t.Helper()
	g := &tuneRunnerRig{t: t, dir: t.TempDir(), now: time.Unix(1_800_000_000, 0)}
	t.Setenv(tuneStubDirEnv, g.dir)
	g.dbPath = filepath.Join(t.TempDir(), "watchtower.db")
	if err := os.WriteFile(g.dbPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	g.r = newTuneRunner(tuneRunnerConfig{
		Exe: exe, Config: filepath.Join(g.dir, "config.yaml"), DBPath: g.dbPath,
		Provider: func() string { return "claude" },
		Spawn: func(work func()) bool {
			g.bg.Add(1)
			go func() { defer g.bg.Done(); work() }()
			return true
		},
		Publish: func() { g.mu.Lock(); g.published++; g.mu.Unlock() },
		Now:     func() time.Time { g.mu.Lock(); defer g.mu.Unlock(); return g.now },
	})
	t.Cleanup(func() {
		for _, pid := range g.r.pids() {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
		}
		g.bg.Wait()
	})
	return g
}

// fifo makes turn's hold FIFO; the returned func releases the stub.
func (g *tuneRunnerRig) fifo(turn string) func() {
	g.t.Helper()
	path := filepath.Join(g.dir, turn+".fifo")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		g.t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		g.t.Fatal(err)
	}
	g.t.Cleanup(func() { _ = f.Close() })
	return func() { _, _ = f.WriteString("go\n") }
}

func (g *tuneRunnerRig) marked(turn, name string) bool {
	_, err := os.Stat(filepath.Join(g.dir, turn+"."+name))
	return err == nil
}

func (g *tuneRunnerRig) start(conv int64, turn string) (handlers.TuneStart, error) {
	return g.r.Start(context.Background(), handlers.TuneTurn{ConversationID: conv, ContextType: "inbox_tuning", ContextID: "7", TurnID: turn, Text: "secret words",
		Device: "phone-A"})
}

func (g *tuneRunnerRig) publishes() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.published
}

func TestTuneRunner_StartReadByEventsNotExitStatus(t *testing.T) {
	g := newTuneRunnerRig(t)
	release := g.fifo("hub-started-1")
	st, err := g.start(5, "hub-started-1")
	if err != nil || !st.Started || st.OwnerMessageID != 41 {
		t.Fatalf("started: %+v %v", st, err)
	}
	release()
	g.r.waitConversation(5)
	for name, want := range map[string]handlers.TuneStart{
		"hub-error-conversation_busy":      {Errored: true, Reason: "conversation_busy", Message: "refused"},
		"hub-error-attachment_unsupported": {Errored: true, Reason: "attachment_unsupported", Message: "refused"},
		"hub-error-":                       {Errored: true, Message: "refused"},
		"hub-die-1":                        {},
	} {
		st, err := g.start(6, name)
		if err != nil || st != want {
			t.Errorf("%s: %+v %v, want %+v", name, st, err, want)
		}
		g.r.waitConversation(6) // an answered child counts until it exits
	}
	g.bg.Wait()
}

func TestTuneRunner_ThirdChildIsRefused(t *testing.T) {
	g := newTuneRunnerRig(t)
	one, two := g.fifo("hub-started-1"), g.fifo("hub-started-2")
	for i, turn := range []string{"hub-started-1", "hub-started-2"} {
		if st, err := g.start(int64(i+1), turn); err != nil || !st.Started {
			t.Fatalf("%s: %+v %v", turn, st, err)
		}
	}
	fds := openFDs(t)
	if _, err := g.start(3, "hub-started-3"); !errors.Is(err, handlers.ErrTuneFull) {
		t.Fatalf("a third child: %v", err)
	}
	if got := openFDs(t); got != fds {
		t.Fatalf("a refused start left %d descriptors open (%d before)", got, fds)
	}
	one()
	g.r.waitConversation(1)
	g.fifo("hub-started-3")()
	if st, err := g.start(3, "hub-started-3"); err != nil || !st.Started {
		t.Fatalf("after one ended: %+v %v", st, err)
	}
	two()
	g.bg.Wait()
}

func TestTuneRunner_CancelSignalsOnlyItsOwnChild(t *testing.T) {
	g := newTuneRunnerRig(t)
	g.fifo("hub-started-1")
	if st, err := g.start(5, "hub-started-1"); err != nil || !st.Started {
		t.Fatalf("%+v %v", st, err)
	}
	if turn, device, ok := g.r.HubTurn(5); !ok || turn != "hub-started-1" || device != "phone-A" {
		t.Fatalf("hub turn %q by %q %v", turn, device, ok)
	}
	if _, _, ok := g.r.HubTurn(6); ok {
		t.Fatal("a hub turn in a chat it does not run")
	}
	if found, _, _ := g.r.Cancel(5, "mac-turn", "phone-A"); found {
		t.Fatal("cancelled a turn the hub does not run")
	}
	if found, _, _ := g.r.Cancel(6, "hub-started-1", "phone-A"); found {
		t.Fatal("cancelled a turn of another chat")
	}
	if found, other, _ := g.r.Cancel(5, "hub-started-1", "phone-B"); !found || !other || g.marked("hub-started-1", "term") {
		t.Fatalf("another phone's Stop: found %v other %v", found, other)
	}
	if found, other, _ := g.r.Cancel(5, "hub-started-1", "phone-A"); !found || other {
		t.Fatal("the phone's own turn was not cancelled")
	}
	g.bg.Wait()
	if !g.marked("hub-started-1", "term") {
		t.Fatal("the child got no SIGTERM")
	}
	if _, _, ok := g.r.HubTurn(5); ok {
		t.Fatal("an ended turn is still the hub's")
	}
	if found, _, _ := g.r.Cancel(5, "hub-started-1", "phone-A"); found {
		t.Fatal("an ended turn is still the hub's")
	}
}

// TestTuneRunner_ResendWhileAliveKeepsTheChild: a second Start of a turn
// whose child still runs is refused and never replaces it: the count, the
// Stop and the hub's stop still reach the first child.
func TestTuneRunner_ResendWhileAliveKeepsTheChild(t *testing.T) {
	g := newTuneRunnerRig(t)
	g.fifo("hub-started-1")
	g.fifo("hub-started-2")
	if st, err := g.start(5, "hub-started-1"); err != nil || !st.Started {
		t.Fatalf("%+v %v", st, err)
	}
	if _, err := g.start(5, "hub-started-1"); !errors.Is(err, handlers.ErrTuneTurnRunning) {
		t.Fatalf("a resend while the child runs: %v", err)
	}
	if st, err := g.start(6, "hub-started-2"); err != nil || !st.Started {
		t.Fatalf("a second turn: %+v %v", st, err)
	}
	if _, err := g.start(7, "hub-started-3"); !errors.Is(err, handlers.ErrTuneFull) {
		t.Fatalf("the refused resend changed the count: %v", err)
	}
	if found, _, _ := g.r.Cancel(5, "hub-started-1", "phone-A"); !found {
		t.Fatal("the first child is no longer tracked")
	}
	g.r.close()
	g.bg.Wait()
	for _, turn := range []string{"hub-started-1", "hub-started-2"} {
		if !g.marked(turn, "term") {
			t.Errorf("%s got no SIGTERM", turn)
		}
	}
}

// TestTuneRunner_ChildStderrNeverReachesTheLog: the child's stderr may
// carry error detail (FILES-01 allows ids and error classes only), so the
// hub logs one fixed line per child — the chat, the turn, the line count
// and a fingerprint — and never a byte of what it wrote.
func TestTuneRunner_ChildStderrNeverReachesTheLog(t *testing.T) {
	var logged strings.Builder
	w := &tuneStderr{conv: 5, turn: "hub-K", logf: func(format string, args ...any) { fmt.Fprintf(&logged, format+"\n", args...) }}
	_, _ = w.Write([]byte("ai query: conversation 5: open /Users/someone/secret.db: permission denied\nthe owner's secret words\npartial"))
	w.report()
	got := logged.String()
	if strings.Contains(got, "secret") || strings.Contains(got, "permission") || strings.Contains(got, "/Users") {
		t.Fatalf("error detail in the hub log: %q", got)
	}
	if !strings.Contains(got, "chat 5") || !strings.Contains(got, "turn hub-K") || !strings.Contains(got, "3 stderr lines") ||
		!strings.Contains(got, "fingerprint ") {
		t.Fatalf("logged %q", got)
	}
	logged.Reset()
	(&tuneStderr{conv: 5, turn: "hub-K", logf: func(format string, args ...any) { fmt.Fprintf(&logged, format, args...) }}).report()
	if logged.Len() != 0 {
		t.Fatalf("a silent child logged %q", logged.String())
	}
	g := newTuneRunnerRig(t)
	cmd, _, err := g.r.command(handlers.TuneTurn{ConversationID: 5, ContextType: "inbox_tuning", ContextID: "7", TurnID: "hub-K", Text: "x"})
	if _, ok := cmd.Stderr.(*tuneStderr); err != nil || !ok {
		t.Fatalf("the child's stderr is %T (%v)", cmd.Stderr, err)
	}
}

// TestTuneRunner_CancelBeforeTheProcessIsInstalled: a Stop that lands while
// the child is admitted but not yet forked waits for the fork and answers
// with the real result of the signal Start sends then — never "done" before
// it was delivered.
func TestTuneRunner_CancelBeforeTheProcessIsInstalled(t *testing.T) {
	for name, fail := range map[string]bool{"delivered": false, "the signal fails": true} {
		t.Run(name, func(t *testing.T) {
			g := newTuneRunnerRig(t)
			releaseStub := g.fifo("hub-started-1")
			entered, release := make(chan struct{}), make(chan struct{})
			g.r.beforeFork = func() { close(entered); <-release }
			var signalled atomic.Int32
			g.r.signal = func(p *os.Process) error {
				signalled.Add(1)
				if fail {
					return errors.New("operation not permitted")
				}
				return p.Signal(syscall.SIGTERM)
			}
			pending := make(chan struct{})
			g.r.cancelPending = func() { close(pending) }
			done := make(chan error, 1)
			go func() { _, err := g.start(5, "hub-started-1"); done <- err }()
			<-entered
			cancelled := make(chan error, 1)
			go func() {
				found, other, err := g.r.Cancel(5, "hub-started-1", "phone-A")
				if !found || other {
					err = fmt.Errorf("found %v other %v", found, other)
				}
				cancelled <- err
			}()
			<-pending // the Stop is registered before the fork goes on
			close(release)
			err := <-cancelled
			if fail != (err != nil) {
				t.Fatalf("the Stop answered %v; the signal failed: %v", err, fail)
			}
			if signalled.Load() != 1 {
				t.Fatalf("the pending Stop was sent %d times", signalled.Load())
			}
			// Released, the stub ends either way (it may take the signal
			// before it handles it).
			releaseStub()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			g.bg.Wait()
		})
	}
}

// TestTuneRunner_OneSignalPerChild: a pending Stop and the hub's stop in the
// same window send one SIGTERM, not two.
func TestTuneRunner_OneSignalPerChild(t *testing.T) {
	g := newTuneRunnerRig(t)
	releaseStub := g.fifo("hub-started-1")
	entered, release := make(chan struct{}), make(chan struct{})
	g.r.beforeFork = func() { close(entered); <-release }
	var signalled atomic.Int32
	g.r.signal = func(p *os.Process) error { signalled.Add(1); return p.Signal(syscall.SIGTERM) }
	pending := make(chan struct{})
	g.r.cancelPending = func() { close(pending) }
	done := make(chan error, 1)
	go func() { _, err := g.start(5, "hub-started-1"); done <- err }()
	<-entered
	cancelled := make(chan error, 1)
	go func() {
		found, _, err := g.r.Cancel(5, "hub-started-1", "phone-A")
		if !found {
			err = errors.New("the Stop found no child")
		}
		cancelled <- err
	}()
	<-pending // the Stop is registered before the hub's stop and the fork
	g.r.close()
	close(release)
	if err := <-cancelled; err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, handlers.ErrTuneStopping) {
		t.Fatalf("start: %v", err)
	}
	releaseStub()
	g.bg.Wait()
	if n := signalled.Load(); n != 1 {
		t.Fatalf("%d signals", n)
	}
	// close() after a delivered Stop does not signal again.
	g2 := newTuneRunnerRig(t)
	g2.fifo("hub-started-2")
	var second atomic.Int32
	g2.r.signal = func(p *os.Process) error { second.Add(1); return p.Signal(syscall.SIGTERM) }
	if st, err := g2.start(6, "hub-started-2"); err != nil || !st.Started {
		t.Fatalf("%+v %v", st, err)
	}
	if found, _, err := g2.r.Cancel(6, "hub-started-2", "phone-A"); !found || err != nil {
		t.Fatalf("found %v err %v", found, err)
	}
	g2.r.close()
	g2.bg.Wait()
	if n := second.Load(); n != 1 {
		t.Fatalf("Stop then close: %d signals", n)
	}
}

// TestTuneRunner_FailedSignalIsAnError: a signal that fails is the Stop's
// error, never a silent success.
func TestTuneRunner_FailedSignalIsAnError(t *testing.T) {
	g := newTuneRunnerRig(t)
	g.fifo("hub-started-1")
	if st, err := g.start(5, "hub-started-1"); err != nil || !st.Started {
		t.Fatalf("%+v %v", st, err)
	}
	g.r.signal = func(*os.Process) error { return errors.New("operation not permitted") }
	if found, _, err := g.r.Cancel(5, "hub-started-1", "phone-A"); !found || err == nil {
		t.Fatalf("found %v err %v", found, err)
	}
	g.r.signal = nil
	if _, _, err := g.r.Cancel(5, "hub-started-1", "phone-A"); err != nil {
		t.Fatal(err)
	}
	g.bg.Wait()
}

// TestTuneRunner_ConcurrentStopsShareOneSignal: a second Stop while the
// first one's signal is in flight waits for it and gets its result — one
// signal, the same failure for both — and a failure leaves the child
// stoppable again.
func TestTuneRunner_ConcurrentStopsShareOneSignal(t *testing.T) {
	g := newTuneRunnerRig(t)
	g.fifo("hub-started-1")
	if st, err := g.start(5, "hub-started-1"); err != nil || !st.Started {
		t.Fatalf("%+v %v", st, err)
	}
	inSignal, release := make(chan struct{}), make(chan struct{})
	// Released on every path, a failed assertion included: the first Stop
	// never stays stuck in its signal.
	var releaseOnce sync.Once
	releaseSignal := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseSignal)
	var calls atomic.Int32
	g.r.signal = func(*os.Process) error {
		if calls.Add(1) == 1 {
			close(inSignal)
			<-release
		}
		return errors.New("operation not permitted")
	}
	waiting := make(chan struct{})
	g.r.signalWaiting = func() { close(waiting) }
	results := make(chan error, 2)
	stop := func() {
		found, _, err := g.r.Cancel(5, "hub-started-1", "phone-A")
		if !found {
			err = errors.New("the Stop found no child")
		}
		results <- err
	}
	go stop()
	select {
	case <-inSignal:
	case err := <-results:
		t.Fatalf("the first Stop answered %v without signalling", err)
	}
	go stop()
	select {
	case <-waiting: // the second Stop waits on the first one's signal
	case err := <-results:
		t.Fatalf("the second Stop answered %v without waiting on the first one's signal", err)
	}
	releaseSignal()
	for range 2 {
		if err := <-results; err == nil || err.Error() != "operation not permitted" {
			t.Fatalf("a Stop answered %v", err)
		}
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("%d signals", n)
	}
	g.r.signal, g.r.signalWaiting = nil, nil
	if _, _, err := g.r.Cancel(5, "hub-started-1", "phone-A"); err != nil {
		t.Fatalf("a Stop after a failure retries: %v", err)
	}
	g.bg.Wait()
}

// TestTuneRunner_RepeatedStopAfterProcessDone: once the signal found the
// child gone, a repeated Stop answers the same ErrProcessDone (already:
// true at the handler) without signalling again.
func TestTuneRunner_RepeatedStopAfterProcessDone(t *testing.T) {
	g := newTuneRunnerRig(t)
	releaseStub := g.fifo("hub-started-1")
	if st, err := g.start(5, "hub-started-1"); err != nil || !st.Started {
		t.Fatalf("%+v %v", st, err)
	}
	var calls atomic.Int32
	g.r.signal = func(*os.Process) error { calls.Add(1); return os.ErrProcessDone }
	for i := range 2 {
		if found, _, err := g.r.Cancel(5, "hub-started-1", "phone-A"); !found || !errors.Is(err, os.ErrProcessDone) {
			t.Fatalf("Stop %d: found %v err %v", i+1, found, err)
		}
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("%d signals", n)
	}
	releaseStub()
	g.bg.Wait()
}

// openFDs is how many descriptors this process holds open.
func openFDs(t *testing.T) int {
	t.Helper()
	n := 0
	for fd := range 4096 {
		if _, _, errno := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), syscall.F_GETFD, 0); errno == 0 {
			n++
		}
	}
	return n
}

func TestTuneRunner_StopEndsChildrenAsPartial(t *testing.T) {
	g := newTuneRunnerRig(t)
	g.fifo("hub-started-1")
	g.fifo("hub-started-2")
	for i, turn := range []string{"hub-started-1", "hub-started-2"} {
		if st, err := g.start(int64(i+1), turn); err != nil || !st.Started {
			t.Fatalf("%s: %+v %v", turn, st, err)
		}
	}
	g.r.close()
	g.bg.Wait()
	for _, turn := range []string{"hub-started-1", "hub-started-2"} {
		if !g.marked(turn, "term") {
			t.Errorf("%s got no SIGTERM at the hub's stop", turn)
		}
	}
	if _, err := g.start(3, "hub-started-3"); !errors.Is(err, handlers.ErrTuneStopping) {
		t.Fatalf("a start after the stop: %v", err)
	}
}

// TestTuneRunner_OrphanedChildFinishesItsTurn: the hub's end of the pipe
// closed under a live child (the hub died): the child, which ignores
// SIGPIPE, runs its turn to the end and its lock frees.
func TestTuneRunner_OrphanedChildFinishesItsTurn(t *testing.T) {
	g := newTuneRunnerRig(t)
	release := g.fifo("hub-orphan-1")
	if st, err := g.start(5, "hub-orphan-1"); err != nil || !st.Started {
		t.Fatalf("%+v %v", st, err)
	}
	if held, err := g.r.Held(5); err != nil || !held {
		t.Fatalf("running: held %v, %v", held, err)
	}
	g.r.abandon(5)
	release()
	g.bg.Wait()
	if !g.marked("hub-orphan-1", "done") || g.marked("hub-orphan-1", "term") {
		t.Fatal("the orphan did not finish its turn")
	}
	if held, err := g.r.Held(5); err != nil || held {
		t.Fatalf("finished: held %v, %v", held, err)
	}
}

func TestTuneRunner_NoticeAndNudges(t *testing.T) {
	g := newTuneRunnerRig(t)
	release := g.fifo("hub-started-1")
	if st, err := g.start(5, "hub-started-1"); err != nil || !st.Started {
		t.Fatalf("%+v %v", st, err)
	}
	release()
	g.bg.Wait()
	if got := g.r.Notice(5); got != "Your Mac could not save the end of this reply" {
		t.Fatalf("notice %q", got)
	}
	// The clock did not move: the stdout events nudge once, the exit once.
	if n := g.publishes(); n != 2 {
		t.Fatalf("%d nudges", n)
	}
}

func TestTuneRunner_ChildUsesTheHubsWorkspace(t *testing.T) {
	r := newChatRigWith(t, policy.MobileAllowed, transport.KindRelay, func(o *Options) {
		o.Tune = &TuneOptions{Exe: "/opt/hub/watchtower", Workspace: "zenith", Config: "/hub/config.yaml", Provider: func() string { return "claude" }}
	})
	t.Setenv("HOME", t.TempDir()) // a different default config: never read
	cmd, _, err := r.w.tune.command(handlers.TuneTurn{ConversationID: 5, ContextType: "inbox_tuning", ContextID: "7", TurnID: "hub-K", Text: "x"})
	if err != nil {
		t.Fatal(err)
	}
	dbPath, err := mainFile(context.Background(), r.d)
	if err != nil {
		t.Fatal(err)
	}
	want := append([]string{"/opt/hub/watchtower"}, TuneArgv("zenith", "/hub/config.yaml", dbPath,
		handlers.TuneTurn{ConversationID: 5, ContextType: "inbox_tuning", ContextID: "7", TurnID: "hub-K"}, true)...)
	if !slices.Equal(cmd.Args, want) {
		t.Fatalf("argv %q\nwant %q", cmd.Args, want)
	}
	for _, flag := range []string{"--workspace zenith", "--config /hub/config.yaml", "--db-path " + dbPath, "--compose inbox_tuning", "--owner-instructions",
		"--purpose inbox_tune.chat", "--turn hub-K", "--conversation 5", "--persist", "--events v2", "--prompt-stdin"} {
		if !strings.Contains(strings.Join(cmd.Args, " "), flag) {
			t.Errorf("argv lacks %q", flag)
		}
	}
}

func TestChat04_TuneTurnArgvCarriesNoContent(t *testing.T) {
	g := newTuneRunnerRig(t)
	text := "the owner's private words"
	cmd, stdin, err := g.r.command(handlers.TuneTurn{ConversationID: 5, ContextType: "inbox_tuning", ContextID: "7", TurnID: "hub-K", Text: text})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(cmd.Args, "\x00"), "private") {
		t.Fatalf("argv carries the text: %q", cmd.Args)
	}
	var q struct {
		Prompt    string  `json:"prompt"`
		OwnerText *string `json:"owner_text"`
	}
	if err := json.Unmarshal(stdin, &q); err != nil || q.Prompt != text || q.OwnerText == nil || *q.OwnerText != text {
		t.Fatalf("stdin %s (%v)", stdin, err)
	}
	// A message the Mac took and stored: its child gets the ids, a flag and
	// the text on stdin, as any other.
	cmd, stdin, err = g.r.command(handlers.TuneTurn{ConversationID: 5, ContextType: "watchman_goal", ContextID: "7", TurnID: "hub-K", Text: text,
		TakenAt: time.Unix(1_800_000_000, 0)})
	if err != nil {
		t.Fatal(err)
	}
	if argv := strings.Join(cmd.Args, "\x00"); strings.Contains(argv, "private") || !strings.Contains(argv, "--taken") {
		t.Fatalf("a taken message's argv: %q", cmd.Args)
	}
	if err := json.Unmarshal(stdin, &q); err != nil || q.Prompt != text {
		t.Fatalf("a taken message's stdin %s (%v)", stdin, err)
	}
}

func TestTuneTurn_DraftOnlyOnARuntimeBProvider(t *testing.T) {
	g := newTuneRunnerRig(t)
	turn := handlers.TuneTurn{ConversationID: 5, ContextType: "inbox_tuning", ContextID: "7", TurnID: "hub-K", Text: "x"}
	for provider, tools := range map[string]bool{"claude": true, "codex": true, "ollama": false} {
		g.r.c.Provider = func() string { return provider }
		cmd, _, err := g.r.command(turn)
		if err != nil {
			t.Fatal(err)
		}
		argv := strings.Join(cmd.Args, " ")
		hasTools := strings.Contains(argv, "--tools chat --surface inbox_tuning --context-type inbox_tuning --context-id 7")
		if hasTools != tools || (!tools && strings.Contains(argv, "--tools")) {
			t.Errorf("%s: argv %q", provider, argv)
		}
	}
}

// A Watchman chat's turn mounts its own surface, bound to the chat's target,
// and has no Tune purpose. It mounts its tools under every configured
// provider: the child decides from the chat's model pick, read once at its
// start, and drops them on a provider with no CLI child (#3014 D-M4).
func TestTuneRunner_WatchmanTurnArgv(t *testing.T) {
	g := newTuneRunnerRig(t)
	for provider, tools := range map[string]bool{"claude": true, "codex": true, "ollama": true} {
		g.r.c.Provider = func() string { return provider }
		cmd, _, err := g.r.command(handlers.TuneTurn{ConversationID: 5, ContextType: "watchman_goal", ContextID: "31", TurnID: "hub-K", Text: "x"})
		if err != nil {
			t.Fatal(err)
		}
		argv := strings.Join(cmd.Args, " ")
		if !strings.Contains(argv, "--compose watchman_goal") || strings.Contains(argv, "--purpose") ||
			strings.Contains(argv, "--tools chat --surface watchman --context-type watchman_goal --context-id 31") != tools ||
			strings.Contains(argv, "--tools") != tools {
			t.Errorf("%s: argv %q", provider, argv)
		}
	}
	if got := slices.Sorted(maps.Keys(composedChats)); !slices.Equal(got, slices.Sorted(slices.Values(chatstore.ComposedContextTypes))) {
		t.Fatalf("the hub runs %v, the chat store lists %v", got, chatstore.ComposedContextTypes)
	}
}

// TestTuneArgv_NeverWatchmanOrigin: the hub runs the owner's turns (phone),
// never a check-in: no TuneTurn shape gets --turn-origin watchman or
// --checkin, which only the daemon's check-in spawn passes (#3048 §6).
func TestTuneArgv_NeverWatchmanOrigin(t *testing.T) {
	sent := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	var turns []handlers.TuneTurn
	for _, ct := range slices.Sorted(maps.Keys(composedChats)) {
		for _, grants := range []string{"", "none", "typing,start_sessions,permissions"} {
			turns = append(turns,
				handlers.TuneTurn{ConversationID: 5, ContextType: ct, ContextID: "31", TurnID: "hub-K", Text: "x", Grants: grants, SentAt: sent},
				handlers.TuneTurn{ConversationID: 5, ContextType: ct, ContextID: "31", TurnID: "hub-K", Text: "x", Grants: grants,
					SentAt: sent, Device: "d1", AttachmentIDs: []int64{4, 5}})
		}
	}
	for _, turn := range turns {
		for _, withTools := range []bool{true, false} {
			argv := TuneArgv("ws", "/hub/config.yaml", "/hub/watchtower.db", turn, withTools)
			for i, a := range argv {
				if a == "--turn-origin" && i+1 < len(argv) && argv[i+1] == "watchman" {
					t.Errorf("%s tools=%v: argv %q passes the check-in origin", turn.ContextType, withTools, argv)
				}
				if a == "--checkin" || strings.HasPrefix(a, "--checkin=") || strings.HasPrefix(a, "--turn-origin=") {
					t.Errorf("%s tools=%v: argv %q", turn.ContextType, withTools, argv)
				}
			}
		}
	}
}

// TestTuneTurn_ModesMapToFlags: an edit and a regenerate of a Watchman goal
// chat name their message on argv by id only (#3014 D8b, CHAT-04); an edit's
// new text rides stdin as owner_text, a regenerate's prompt rides stdin with
// no owner_text (it writes no owner row); a send adds neither flag.
func TestTuneTurn_ModesMapToFlags(t *testing.T) {
	g := newTuneRunnerRig(t)
	for _, c := range []struct {
		mode, flag string
		owner      bool
	}{
		{"", "", true},
		{handlers.TuneModeSend, "", true},
		{handlers.TuneModeEdit, "--edit 41", true},
		{handlers.TuneModeRegenerate, "--regenerate 41", false},
	} {
		text := "the owner's private words"
		cmd, stdin, err := g.r.command(handlers.TuneTurn{ConversationID: 5, ContextType: "watchman_goal", ContextID: "31", TurnID: "hub-K",
			Text: text, Mode: c.mode, MessageID: 41})
		if err != nil {
			t.Fatal(err)
		}
		argv := strings.Join(cmd.Args, " ")
		if strings.Contains(argv, "private") {
			t.Fatalf("%s: argv carries the text: %q", c.mode, argv)
		}
		if c.flag != "" && !strings.HasSuffix(argv, " "+c.flag) {
			t.Errorf("%s: argv %q lacks %q", c.mode, argv, c.flag)
		}
		if c.flag == "" && (strings.Contains(argv, "--edit") || strings.Contains(argv, "--regenerate")) {
			t.Errorf("a send: argv %q", argv)
		}
		var q struct {
			Prompt    string  `json:"prompt"`
			OwnerText *string `json:"owner_text"`
		}
		if err := json.Unmarshal(stdin, &q); err != nil || q.Prompt != text || (q.OwnerText != nil) != c.owner {
			t.Errorf("%s: stdin %s (%v)", c.mode, stdin, err)
		}
	}
}

func TestBGAI02_TuneChildIsOwner(t *testing.T) {
	g := newTuneRunnerRig(t)
	t.Setenv(aiconsent.EnvOrigin, "background")
	t.Setenv(aiconsent.EnvAdmitted, "1")
	cmd, _, err := g.r.command(handlers.TuneTurn{ConversationID: 5, ContextType: "inbox_tuning", ContextID: "7", TurnID: "hub-K", Text: "x"})
	if err != nil {
		t.Fatal(err)
	}
	for _, kv := range cmd.Env {
		if strings.HasPrefix(kv, aiconsent.EnvOrigin+"=") || strings.HasPrefix(kv, aiconsent.EnvAdmitted+"=") {
			t.Fatalf("the child inherits %s: not an owner call", kv)
		}
	}
	if cmd.SysProcAttr == nil || !cmd.SysProcAttr.Setpgid {
		t.Fatal("the child runs in the hub's process group")
	}
}

// TestTuneWiring_ServedOnlyWithChat: the runner, the Tune watches and the
// tune_feed source are built under MobileSync allowed, and the heartbeat
// says inbox_tune only while chat is on.
func TestTuneWiring_ServedOnlyWithChat(t *testing.T) {
	r := newChatRigWith(t, policy.MobileAllowed, transport.KindRelay, func(o *Options) {
		o.Tune = &TuneOptions{Exe: "/opt/hub/watchtower", Workspace: "zenith", Config: "/hub/config.yaml", Provider: func() string { return "claude" }}
	})
	if r.w.tune == nil || r.w.set.TuneWatches == nil {
		t.Fatal("no Tune runner or watches")
	}
	found := false
	for _, s := range r.w.set.Sources {
		if s.Kind() == hubslices.KindTuneFeed {
			found = true
		}
	}
	if !found {
		t.Fatal("no tune_feed source")
	}
	hb := r.h.heartbeat(r.st, "Hub")
	if hb.InboxTune == nil || !hb.InboxTune() {
		t.Fatal("chat on, Tune served: no inbox_tune")
	}
	off := newChatRig(t, policy.MobileAllowed, transport.KindRelay)
	if hb := off.h.heartbeat(off.st, "Hub"); hb.InboxTune != nil && hb.InboxTune() {
		t.Fatal("a hub without the runner says inbox_tune")
	}
}

// TestChatTimer_TuneWatchesLocksAndCapability: the chat timer republishes
// tune_feed when a Tune watch starts or ends, when a watched conversation's
// lock changes with no commit (a child killed with kill -9), and with the
// heartbeat when the capability changes.
func TestChatTimer_TuneWatchesLocksAndCapability(t *testing.T) {
	r := newChatRigWith(t, policy.MobileAllowed, transport.KindRelay, func(o *Options) {
		o.Tune = &TuneOptions{Exe: "/opt/hub/watchtower", Workspace: "zenith", Config: "/hub/config.yaml", Provider: func() string { return "claude" }}
	})
	tm := r.w.chatTimer
	tm.check()
	r.published = nil
	tuned := func() bool {
		for _, ks := range r.published {
			if slices.Contains(ks, hubslices.KindTuneFeed) {
				return true
			}
		}
		return false
	}
	r.w.set.TuneWatches.Watch(5, "open", r.now.Add(time.Minute))
	tm.check()
	if !tuned() {
		t.Fatal("a Tune watch: no tune_feed publish")
	}
	r.published = nil
	tm.check()
	if tuned() {
		t.Fatal("nothing changed: published")
	}
	dbPath, _ := mainFile(context.Background(), r.d)
	lock, err := chatstore.TurnLockPathFor(dbPath, 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(lock), 0o700); err != nil {
		t.Fatal(err)
	}
	unlock, err := fsutil.LockFile(context.Background(), lock)
	if err != nil {
		t.Fatal(err)
	}
	tm.check()
	if !tuned() {
		t.Fatal("the lock taken: no publish")
	}
	r.published = nil
	unlock()
	tm.check()
	if !tuned() {
		t.Fatal("the lock freed with no commit: no publish")
	}
	r.published = nil
	tm.available = func() (bool, string) { return false, "not_relay" }
	tm.check()
	if !tuned() || !r.publishedHeartbeat() {
		t.Fatalf("the capability turned off: %v", r.published)
	}
}

// TestTuneFeed_DroppedOnGrantRevoke: with no phone holding chat any more
// the timer republishes tune_feed and the source drops its watches, so the
// publisher deletes the record.
func TestTuneFeed_DroppedOnGrantRevoke(t *testing.T) {
	r := newChatRigWith(t, policy.MobileAllowed, transport.KindRelay, func(o *Options) {
		o.Tune = &TuneOptions{Exe: "/opt/hub/watchtower", Workspace: "zenith", Config: "/hub/config.yaml", Provider: func() string { return "claude" }}
	})
	if err := r.st.WithTx(context.Background(), func(tx *sql.Tx) error {
		return state.LinkDevice(tx, state.Device{ID: "BBBBBBBB-0000-4000-8000-000000000002", Name: "p", Scope: "private",
			LinkedAt: r.now, ChatAllowed: true})
	}); err != nil {
		t.Fatal(err)
	}
	res, err := r.d.Exec(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
		VALUES ('', 'inbox_tuning', '7', 1, 1)`)
	if err != nil {
		t.Fatal(err)
	}
	conv, _ := res.LastInsertId()
	r.w.set.TuneWatches.Watch(conv, "open", r.now.Add(time.Minute))
	src := tuneSource(t, r)
	if items, err := src.Items(context.Background()); err != nil || len(items) != 1 {
		t.Fatalf("granted: %d items, %v", len(items), err)
	}
	tm := r.w.chatTimer
	tm.check()
	r.published = nil
	if err := r.st.WithTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE devices SET chat_allowed = 0`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	tm.check()
	if !slices.ContainsFunc(r.published, func(ks []hubslices.Kind) bool { return slices.Contains(ks, hubslices.KindTuneFeed) }) {
		t.Fatalf("revoked: published %v", r.published)
	}
	if items, err := src.Items(context.Background()); err != nil || len(items) != 0 {
		t.Fatalf("revoked: %d items, %v", len(items), err)
	}
}

func tuneSource(t *testing.T, r *chatRig) hubslices.Source {
	t.Helper()
	for _, s := range r.w.set.Sources {
		if s.Kind() == hubslices.KindTuneFeed {
			return s
		}
	}
	t.Fatal("no tune_feed source")
	return nil
}

// pids are the running children's process ids (the cleanup kills their
// groups).
func (r *tuneRunner) pids() []int {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []int
	for _, c := range r.children {
		if c.cmd != nil {
			out = append(out, c.cmd.Process.Pid)
		}
	}
	return out
}

// waitConversation waits until no child of conv runs.
func (r *tuneRunner) waitConversation(conv int64) {
	r.mu.Lock()
	var done []chan struct{}
	for _, c := range r.children {
		if c.conv == conv {
			done = append(done, c.done)
		}
	}
	r.mu.Unlock()
	for _, d := range done {
		<-d
	}
}

// abandon closes the hub's end of conv's children's stdout, as a hub that
// died would leave it.
func (r *tuneRunner) abandon(conv int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.children {
		if c.conv == conv {
			_ = c.stdout.Close()
		}
	}
}

// TestTuneRunner_ChildDropsAgentMarkers: a hub started from an agent's shell
// hands an owner turn's child none of the agent markers (the CLI refuses an
// owner turn under them); the rest of its environment stays.
func TestTuneRunner_ChildDropsAgentMarkers(t *testing.T) {
	for _, name := range aiconsent.AgentEnvMarkers {
		t.Setenv(name, "1")
	}
	t.Setenv("WATCHTOWER_TEST_KEEP", "kept")
	g := newTuneRunnerRig(t)
	g.r.c.Devices = fakeDevices{linked: true, d: state.Device{ChatAllowed: true, TypingAllowed: true}}
	for _, kind := range []string{"orchestrator", "watchman_goal", "inbox_tuning"} {
		cmd, _, err := g.r.command(handlers.TuneTurn{ConversationID: 5, ContextType: kind, ContextID: "7", TurnID: "hub-K",
			Text: "x", Device: "dev-1"})
		if err != nil {
			t.Fatal(err)
		}
		for _, kv := range cmd.Env {
			name, _, _ := strings.Cut(kv, "=")
			if slices.Contains(aiconsent.AgentEnvMarkers, name) {
				t.Fatalf("%s child carries %s", kind, kv)
			}
		}
		if !slices.Contains(cmd.Env, "WATCHTOWER_TEST_KEEP=kept") {
			t.Fatalf("%s child lost the rest of its environment", kind)
		}
	}
}
