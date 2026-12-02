package hub

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"syscall"
	"time"

	"watchtower/internal/aiconsent"
	"watchtower/internal/chat"
	"watchtower/internal/chatstore"
	"watchtower/internal/fsutil"
	"watchtower/internal/hub/actions/handlers"
	"watchtower/internal/providers"
	"watchtower/internal/tools"
)

// The Inbox Tune chat's turns from the phone (inbox redesign spec, "Phone
// Tune over the hub", ask #1997): each is one composed `watchtower ai query
// --persist --compose inbox_tuning` child — the path the Mac's Tune panel
// runs —, which takes the conversation's turn lock, writes every row of its
// turn and ends its reply itself. The hub only spawns it, reads its start
// from its events and can stop it; it is no engine session (CHAT-03 does
// not count it).

// TuneOptions is how the daemon runs a Tune turn's child: its own binary
// and the --config it was started with (never the CLI's defaults); the
// database is the one the hub reads. Provider is the configured AI provider
// id: a turn mounts the Tune tools only on a provider the registry runs as
// a CLI child (providers.RunsChild, AGENT-04), else it is draft-only.
type TuneOptions struct {
	Exe      string
	Config   string
	Provider func() string
}

// maxTuneChildren is how many Tune children the hub runs at once.
const maxTuneChildren = 2

// tunePublishEvery is the least time between two tune_feed nudges on a
// child's stdout events; its exit always nudges.
const tunePublishEvery = time.Second

// tuneRunnerConfig is a runner's setup: TuneOptions with the hub's database
// file, its tracked background (wiring.spawn: the hub's stop waits for the
// children's readers), the tune_feed nudge and the clock.
type tuneRunnerConfig struct {
	Exe, Config, DBPath string
	Provider            func() string
	Spawn               func(work func()) bool
	Publish             func()
	Now                 func() time.Time
}

// tuneRunner is the hub's handlers.TuneRunner and the tune_feed source's
// sources.TuneTurns.
type tuneRunner struct {
	c tuneRunnerConfig

	mu       sync.Mutex
	children map[string]*tuneChild // by turn id
	notices  map[int64]string      // the last save_error line, by conversation
	stopping bool
	lastPub  time.Time
}

// tuneChild is one running child: started once it wrote `started`.
type tuneChild struct {
	conv    int64
	cmd     *exec.Cmd
	stdout  io.ReadCloser
	started bool
	done    chan struct{}
}

func newTuneRunner(c tuneRunnerConfig) *tuneRunner {
	if c.Now == nil {
		c.Now = time.Now
	}
	return &tuneRunner{c: c, children: map[string]*tuneChild{}, notices: map[int64]string{}}
}

// TuneArgv is a Tune turn's `watchtower` arguments: the composed turn of
// conversation t.ConversationID with turn id t.TurnID on the hub's database
// and config, with the Tune tools bound to the conversation's folder when
// withTools is true. The text is never on it: it goes on stdin (CHAT-04).
func TuneArgv(config, dbPath string, t handlers.TuneTurn, withTools bool) []string {
	args := []string{"ai", "query", "--prompt-stdin", "--events", "v2", "--persist",
		"--conversation", strconv.FormatInt(t.ConversationID, 10), "--turn", t.TurnID,
		"--compose", chatstore.TuneContextType, "--owner-instructions",
		"--config", config, "--db-path", dbPath, "--purpose", tunePurpose}
	if withTools {
		args = append(args, "--tools", "chat", "--surface", tools.SurfaceInboxTuning,
			"--context-type", chatstore.TuneContextType, "--context-id", t.Folder)
	}
	return args
}

// tunePurpose is the usage ledger's tag of a Tune turn (the Mac panel's
// InboxTuningChatSurface.purpose).
const tunePurpose = "inbox_tune.chat"

// command is t's child and its stdin: the daemon's binary in its own process
// group (a crash of the hub leaves it running to its end), as an owner call
// (BGAI-02: the owner's gesture the daemon hosts), with the text only on
// stdin.
func (r *tuneRunner) command(t handlers.TuneTurn) (*exec.Cmd, []byte, error) {
	withTools := r.c.Provider != nil && providers.RunsChild(r.c.Provider())
	text := t.Text
	stdin, err := json.Marshal(struct {
		Prompt    string  `json:"prompt"`
		OwnerText *string `json:"owner_text"`
	}{Prompt: text, OwnerText: &text})
	if err != nil {
		return nil, nil, err
	}
	cmd := exec.Command(r.c.Exe, TuneArgv(r.c.Config, r.c.DBPath, t, withTools)...)
	cmd.Env = aiconsent.OwnerEnv(os.Environ())
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return cmd, stdin, nil
}

// startResult is what a child's reader reports about its start.
type startResult struct {
	st  handlers.TuneStart
	err error
}

// Start spawns t's child and waits for its start: `started`, an error event
// before it, or its end. ctx ending stops the wait, never the child.
func (r *tuneRunner) Start(ctx context.Context, t handlers.TuneTurn) (handlers.TuneStart, error) {
	cmd, stdin, err := r.command(t)
	if err != nil {
		return handlers.TuneStart{}, err
	}
	cmd.Stdin = bytes.NewReader(stdin)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return handlers.TuneStart{}, err
	}
	r.mu.Lock()
	switch {
	case r.stopping:
		r.mu.Unlock()
		return handlers.TuneStart{}, handlers.ErrTuneStopping
	case len(r.children) >= maxTuneChildren:
		r.mu.Unlock()
		return handlers.TuneStart{}, handlers.ErrTuneFull
	}
	if err := cmd.Start(); err != nil {
		r.mu.Unlock()
		return handlers.TuneStart{}, fmt.Errorf("starting a Tune child: %w", err)
	}
	child := &tuneChild{conv: t.ConversationID, cmd: cmd, stdout: stdout, done: make(chan struct{})}
	r.children[t.TurnID] = child
	r.mu.Unlock()

	res := make(chan startResult, 1)
	if !r.c.Spawn(func() { r.read(t.TurnID, child, res) }) {
		// The hub began stopping between the check and here: the child
		// gets the stop's SIGTERM and is reaped here.
		// Its stdout is closed first, so a child writing on its way out
		// never blocks on a pipe nobody reads.
		_ = cmd.Process.Signal(syscall.SIGTERM)
		_ = stdout.Close()
		_ = cmd.Wait()
		r.forget(t.TurnID)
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
func (r *tuneRunner) read(turnID string, c *tuneChild, res chan<- startResult) {
	answered := false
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
		case chat.EventError:
			answer(handlers.TuneStart{Errored: true, Reason: ev.Reason})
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
	answer(handlers.TuneStart{})
	r.forget(turnID)
	close(c.done)
	r.nudge(true)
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

func (r *tuneRunner) forget(turnID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.children, turnID)
}

// Cancel sends SIGTERM to the hub's own child of turnID in conv (`ai query`
// takes it as the owner's Stop: its reply ends partial).
func (r *tuneRunner) Cancel(conv int64, turnID string) bool {
	r.mu.Lock()
	c, ok := r.children[turnID]
	r.mu.Unlock()
	if !ok || c.conv != conv {
		return false
	}
	return c.cmd.Process.Signal(syscall.SIGTERM) == nil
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

// Stoppable says whether a started child of the hub's runs a turn of conv.
func (r *tuneRunner) Stoppable(conv int64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.children {
		if c.conv == conv && c.started {
			return true
		}
	}
	return false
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
	children := make([]*tuneChild, 0, len(r.children))
	for _, c := range r.children {
		children = append(children, c)
	}
	r.mu.Unlock()
	for _, c := range children {
		_ = c.cmd.Process.Signal(syscall.SIGTERM)
	}
}
