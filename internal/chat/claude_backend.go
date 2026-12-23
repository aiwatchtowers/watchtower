package chat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"watchtower/internal/agentbrowser"
	"watchtower/internal/aiconsent"
	"watchtower/internal/chatdir"
	"watchtower/internal/fsutil"
	"watchtower/internal/harness/claude"
	"watchtower/internal/logredact"
	"watchtower/internal/providers"
	"watchtower/internal/streamline"
)

// ClaudeOptions configures the warm Claude backend.
type ClaudeOptions struct {
	Binary       string // claude executable; "" = claude.FindBinary("")
	Model        string // --model; "" = the CLI default
	SystemPrompt string // --system-prompt-file, over an inherited pipe
	MCPConfig    string // mcp-config JSON for --mcp-config, over an inherited pipe; "" = none
	// Tools is the --tools allowlist over Claude Code's built-in tools; it is
	// always passed, so "" hides every built-in (MCP tools are unaffected) —
	// a built-in a later CLI release adds is never visible by default.
	Tools           string
	AllowedTools    string // --allowedTools
	DisallowedTools string // --disallowedTools
	// ClaudeAI is the main chat's claude.ai mode (publishing and the
	// account's connectors); off = argv and environment as without it. The
	// caller pairs it with ai.ClaudeAISessionBuiltinTools and
	// ai.ClaudeAISessionDisallowedTools.
	ClaudeAI ClaudeAIMode
	// Gate answers the child's permission requests: claude.ai mode's (#737)
	// and the chat built-ins' (#2595); nil denies every request ("not
	// available in this chat"), so a child that asks is never left waiting.
	Gate *GateOptions
	// ConnectorsFile is the claude.ai connectors sidecar (ConnectorsFileName
	// beside the database) a claude.ai-mode session rewrites from each
	// child's mcp_status; "" writes none.
	ConnectorsFile string
	// WorkDir is the child's working directory; "" = NeutralWorkDir(). A
	// chat's is ChatCwd: its workbench's home folder or its own
	// chat-work/<id>. The child loads no settings source from it
	// (--setting-sources "", so no project hook, agent or CLAUDE.md).
	WorkDir string
	// WorkbenchWorkDir says WorkDir is a workbench's folder: used as it is,
	// never created, narrowed or checked for privacy like the chat's own.
	WorkbenchWorkDir bool
	// Sandbox is the file sandbox every child runs in (CHAT-05, #2595:
	// every Claude chat child), built for WorkDir (ChildSandbox.WithCwd);
	// nil falls back to ClaudeAI.Sandbox. A child whose Tools name a
	// built-in that touches files or runs commands never starts without
	// one (sandboxRequired).
	Sandbox *ChildSandbox
	// ForwardHelpers makes the CLI print the lines of a turn's helpers
	// (sub-agents) too, and keeps every helper inside its turn: the main
	// chat's warm session only. A CLI that does not know the flag runs
	// without it (forwardRejected).
	ForwardHelpers bool
	// Notice, when set, is the first text of the session's first turn (a
	// machine without the file sandbox: ai.SandboxlessNotice).
	Notice string
	// ConversationID is the chat's row id, handed to the child as
	// agentbrowser.ChatEnv; 0 = none.
	ConversationID int64
	Env            []string // extra environment (tests)
	// Replay renders the history before turnID (BuildReplaySteps output; ""
	// when there is none). The first turn of every child is prefixed with it:
	// no Claude session is stored (--no-session-persistence, #604 G11), so a
	// new child knows the conversation only from Watchtower's own history.
	// nil = no history to replay. current is the turn's own attachments: a
	// file among them is sent with the turn and left out of the replay.
	Replay func(turnID string, current []Attachment) (string, error)
	// ProjectAttachments are the project's binary files. They are sent ahead
	// of the owner's own attachments on the first turn of every child
	// (spec §6.1).
	ProjectAttachments []Attachment
	// Warn receives the name of a project file skipped at turn time and
	// the note that a group-writable work dir was narrowed to 0700
	// (default os.Stderr).
	Warn           io.Writer
	InterruptGrace time.Duration // default 5 s: kill if no result after an interrupt
	CloseGrace     time.Duration // default 2 s per step: stdin EOF → SIGTERM → SIGKILL

	// start, a test seam, starts the child; nil = startClaudeProcess. A
	// test runs an in-process fake CLI behind it.
	start func(childSpec) (*claudeChild, error)
}

// childSpec is what spawnLocked starts: the command, its working
// directory, environment, and the payloads handed over on inherited pipes
// at fsutil.PayloadPath(i).
type childSpec struct {
	name     string
	args     []string
	dir      string
	env      []string
	payloads []string
}

// claudeChild is a started child: its stdio and its process group.
type claudeChild struct {
	stdin          io.WriteCloser
	stdout, stderr io.ReadCloser
	// wait blocks until the child exits (called once) and reports whether
	// it exited 0, and how it ended ("exit status 3", "signal: killed").
	wait func() (ok bool, state string)
	// signal signals the child's whole process group.
	signal func(syscall.Signal)
}

// startClaudeProcess starts spec as a real process in its own process
// group (so Close can reap the MCP servers claude spawns).
func startClaudeProcess(spec childSpec) (*claudeChild, error) {
	cmd := exec.Command(spec.name, spec.args...)
	_, closePayloads, err := fsutil.AttachPayloads(cmd, spec.payloads...)
	if err != nil {
		return nil, fmt.Errorf("claude prompt pipes: %w", err)
	}
	// After Start below (or a failed one) the child holds its own ends.
	defer closePayloads()
	cmd.Dir = spec.dir
	cmd.Env = spec.env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("claude stdin: %w", err)
	}
	// os.Pipe (not StdoutPipe): Wait must not depend on stdout EOF, which a
	// grandchild holding the pipe would delay.
	outR, outW, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("claude stdout: %w", err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		outR.Close()
		outW.Close()
		return nil, fmt.Errorf("claude stderr: %w", err)
	}
	cmd.Stdout, cmd.Stderr = outW, errW
	if err := cmd.Start(); err != nil {
		outR.Close()
		outW.Close()
		errR.Close()
		errW.Close()
		return nil, fmt.Errorf("starting claude: %w", err)
	}
	outW.Close()
	errW.Close()
	pgid := cmd.Process.Pid
	return &claudeChild{
		stdin: stdin, stdout: outR, stderr: errR,
		wait: func() (bool, string) {
			_ = cmd.Wait()
			return cmd.ProcessState.Success(), cmd.ProcessState.String()
		},
		signal: func(sig syscall.Signal) {
			// Never kill(0) or kill(-1): the caller's group or everything.
			if pgid > 1 {
				_ = syscall.Kill(-pgid, sig)
			}
		},
	}, nil
}

// claudeProc is one running `claude -p --input-format stream-json` child.
type claudeProc struct {
	child *claudeChild // nil in a test's constructed proc
	stdin io.WriteCloser
	// writeLock (one slot) serialises the writes to stdin; a channel, not
	// a sync.Mutex, so a writer queued behind a stuck write is durably
	// blocked (testing/synctest can run the grace timer that kills it).
	writeLock chan struct{}
	events    chan Event
	exited    chan struct{} // closed once the child's wait returns
	exitOK    bool          // the child exited 0 (set before exited closes)
	exitState string        // how it ended (set before exited closes)
	outDone   chan struct{} // closed when stdout reaches EOF
	errDone   chan struct{} // closed when stderr reaches EOF
	stop      chan struct{} // closed to release a reader blocked on events
	stopOnce  sync.Once
	stderr    *boundedBuffer
	served    bool // a turn's message was sent to this child (under b.mu)
	// interruptDone (under b.mu) is closed once Cancel's interrupt write to
	// this child returned — written, or failed and the child is gone (the
	// grace timer kills a child that stopped reading, whatever turn runs by
	// then). The next turn waits for it, so a late interrupt never reaches the
	// child after that message and interrupts the new turn. Nil: none sent.
	interruptDone chan struct{}
	sessionID     atomic.Value // string: the latest session id the child reported (see noteSessionID)
	// unreadable is set once a JSON line the translator could not read was
	// reported, so a protocol change is noted once per child, not per line.
	unreadable atomic.Bool
	// readErr holds the readError that stopped the stdout reader (a failed
	// read, an over-long protocol line); exitOutcome turns it into the
	// turn's failure.
	readErr atomic.Value
	// forwards says the child got forwardHelpersFlag, binary is the CLI it
	// runs, spoke is set at its first stdout line (forwardRejected).
	forwards bool
	binary   cliBinary
	spoke    atomic.Bool
}

// readError is what claudeProc.readErr holds.
type readError struct{ err error }

// exitedOutputWait bounds how long an exited child's stdout may take to be
// fully read before the exit is judged (exitOutcome). It waits after a
// sweep, so no grandchild still holds the pipe: the wait ends at EOF,
// normally at once — the bound is only a backstop, generous because under
// load the reader can lag the exit.
const exitedOutputWait = 5 * time.Second

func (p *claudeProc) lockWrite()   { p.writeLock <- struct{}{} }
func (p *claudeProc) unlockWrite() { <-p.writeLock }

func (p *claudeProc) write(b []byte) error {
	p.lockWrite()
	defer p.unlockWrite()
	_, err := p.stdin.Write(b)
	return err
}

// closeStdin closes the child's stdin without taking writeLock: a write blocked
// on a child that stopped reading must not block Close. The pipe is
// pollable, so closing it fails the pending write instead of waiting on it.
func (p *claudeProc) closeStdin() {
	_ = p.stdin.Close()
}

type claudeBackend struct {
	opts      ClaudeOptions
	tr        *ClaudeTranslator
	gate      *gate        // nil without ClaudeOptions.Gate
	gateErr   error        // invalid ClaudeOptions.Gate: Start refuses
	curTurn   atomic.Value // string: the running turn id (read by the translator)
	active    atomic.Bool  // a Turn is in flight
	closeOnce sync.Once

	// catalog is the claude.ai-mode connector catalog (the gate's own when
	// there is a gate); nil when the mode is off.
	catalog *connectorCatalog
	// statusWaits are the mcp_status requests awaiting the CLI's answer,
	// by request id.
	statusMu    sync.Mutex
	statusWaits map[string]chan mcpStatusAnswer
	statusSeq   atomic.Int64
	fileMu      sync.Mutex     // serialises the sidecar writes
	watchers    sync.WaitGroup // each child's watchConnectors
	// connPoll, connSettle and connAnswer bound the connector watch: an
	// mcp_status is re-sent every connPoll while the list settles, for at
	// most connSettle, and each answer is awaited up to connAnswer (also the
	// gate's refresh bound).
	connPoll, connSettle, connAnswer time.Duration
	// graceAfter, a test seam, is stopProc's timer for each CloseGrace step
	// (stdin EOF, then SIGTERM); nil = time.After. A test fires it itself,
	// so the escalation is checked step by step instead of by wall clock.
	graceAfter func(time.Duration) <-chan time.Time
	// writeInterrupt, a test seam, writes Cancel's interrupt line to the
	// child; nil = p.write. A test holds it to land the interrupt late.
	writeInterrupt func(p *claudeProc, line []byte) error

	mu        sync.Mutex
	proc      *claudeProc
	cancelled bool // Cancel arrived for the turn in flight (reset when Turn returns)
	closed    bool // Close ran: nothing may spawn again
	inFlight  bool // this turn's message reached the child (reset when Turn returns)

	// projectPending is true until a turn of the current fresh provider
	// session carrying the project files ends with turn_done. Touched only
	// by Start and the (single-flight) Turn goroutine.
	projectPending bool
	// projectFailures counts the turns carrying the project files that
	// failed in a way the files may have caused, since they last reached a
	// session; at maxProjectFailures projectGivenUp is set for this
	// backend's life: no fresh session (the app replays after every failed
	// turn) attaches them again — each one's first turn says so instead —
	// so a file the provider refuses cannot fail every turn.
	projectFailures int
	projectGivenUp  bool
	// noticed is set once Notice was shown (the Turn goroutine only).
	noticed bool
}

// maxProjectFailures is how many failed turns may carry the project files.
const maxProjectFailures = 2

// errBackendClosed ends a turn that raced with Close: after Close no child
// may be spawned, or it would outlive the session unreaped.
var errBackendClosed = errors.New("the chat session is closed")

// ClaudeOptionsForTest is the options b runs with when b is a warm Claude
// backend (tests outside this package: cmd's session wiring).
func ClaudeOptionsForTest(b Backend) (ClaudeOptions, bool) {
	c, ok := b.(*claudeBackend)
	if !ok {
		return ClaudeOptions{}, false
	}
	return c.opts, true
}

// NewClaudeBackend returns a backend that keeps one warm claude process for
// the conversation: turns go to its stdin as stream-json user messages, its
// stream-json stdout is translated to protocol v2.
func NewClaudeBackend(opts ClaudeOptions) Backend {
	if opts.Binary == "" {
		opts.Binary = claude.FindBinary("")
	}
	if opts.InterruptGrace <= 0 {
		opts.InterruptGrace = 5 * time.Second
	}
	if opts.CloseGrace <= 0 {
		opts.CloseGrace = 2 * time.Second
	}
	if opts.Warn == nil {
		opts.Warn = os.Stderr
	}
	if opts.WorkDir == "" {
		opts.WorkDir = NeutralWorkDir()
	}
	b := &claudeBackend{opts: opts}
	b.curTurn.Store("")
	turnID := func() string { s, _ := b.curTurn.Load().(string); return s }
	b.tr = NewClaudeTranslator(turnID)
	if opts.Gate != nil {
		gopts := *opts.Gate
		if gopts.WorkDir == "" {
			gopts.WorkDir = opts.WorkDir // the child's cwd (defaulted above), recorded on built-in cards
		}
		gopts.Helper = b.tr.HelperByAgent
		if b.gate, b.gateErr = newGate(gopts, turnID, opts.Warn); b.gate != nil {
			b.gate.helperCall = b.tr.helperCall
		}
	}
	if opts.ClaudeAI.On {
		b.statusWaits = map[string]chan mcpStatusAnswer{}
		b.connPoll, b.connSettle, b.connAnswer = connectorsPollInterval, connectorsSettleWindow, connectorsAnswerWait
		if b.gate == nil {
			b.catalog = newConnectorCatalog()
		} else {
			b.catalog = b.gate.catalog
			if opts.ClaudeAI.Connectors {
				// Off, the CLI lists none: a refresh would only
				// overwrite the sidecar's carried-over list.
				b.gate.refresh = b.refreshConnectors
			}
		}
	}
	return b
}

// claudeArgs builds the child's argv. It never carries content (CHAT-04): the
// system prompt and MCP config are /dev/fd paths of inherited pipes, the
// owner's text goes to stdin.
func claudeArgs(o ClaudeOptions, promptFile, mcpFile string) []string {
	args := []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json",
		"--include-partial-messages", "--verbose",
		// No session store on disk (#604 G11): a new child replays the
		// history from the database instead of resuming.
		"--no-session-persistence",
		// No settings source at all (#2595, spec 2026-12-03 §3): user-level
		// plugins/hooks probe ~/Desktop and ~/Documents at startup (TCC
		// prompts, see internal/ai), and a workbench folder's own .claude
		// carries hooks (the ask guard, the board drift Stop hook) and
		// agents that must not run on a chat turn. claude.ai mode keeps
		// this: the connectors come from the account, not from settings.
		"--setting-sources", "",
		// Every call not pre-allowed by --allowedTools reaches the session's
		// permission gate as a can_use_tool control request instead of being
		// denied silently (#2595: every Claude chat child; a session without
		// a gate denies each request, routeControl).
		"--permission-prompt-tool", "stdio"}
	if o.ForwardHelpers {
		args = append(args, forwardHelpersFlag)
	}
	if !o.ClaudeAI.On {
		// Only the servers in --mcp-config (watchtower + Quick Connections):
		// never the owner's claude.ai connectors or other auto-loaded servers.
		// claude.ai mode loads the account's connectors.
		args = append(args, "--strict-mcp-config")
	}
	if o.Model != "" {
		args = append(args, "--model", o.Model)
	}
	if mcpFile != "" {
		args = append(args, "--mcp-config", mcpFile)
	}
	args = append(args, "--tools", o.Tools)
	allowed := o.AllowedTools
	if o.ClaudeAI.On {
		// A pre-allowed tool never reaches the gate: no entry may name a
		// server in the account connectors' namespace (a Quick Connection
		// named claude_ai_Gmail would pre-allow the real Gmail's send).
		allowed = withoutReservedAllowTokens(allowed)
	}
	if allowed != "" {
		args = append(args, "--allowedTools", allowed)
	}
	if o.DisallowedTools != "" {
		args = append(args, "--disallowedTools", o.DisallowedTools)
	}
	return append(args, "--system-prompt-file", promptFile)
}

// claudeEnv is the child's environment: this process's, a PATH that finds
// the CLI's own helpers (only its absolute entries: a relative one would
// run a file of a cd folder, #2874), the shell kept in the start folder
// (claude.KeepStartFolderEnv), the claude.ai mode values, then the extra
// ClaudeOptions.Env (a later entry of a key wins), all without any of
// claude.GatedChildEnvDrop (CDPATH, GREP_OPTIONS, MAGIC, POSIXLY_CORRECT),
// so a leading cd and the programs after it run as the Bash gate read them,
// and with GIT_OPTIONAL_LOCKS=0 (git never refreshes .git/index). With
// ForwardHelpers the CLI runs no helper in the background: one that outlived
// its turn would have no answer to report to, so the owner's own value of
// that variable loses. Last comes the chat's own agentbrowser.ChatEnv, which
// names it to the CLI verbs it runs ("watchtower browser …"): an inherited
// one is dropped, and so is a terminal session's id, which those verbs would
// act as (#3215).
func claudeEnv(o ClaudeOptions) []string {
	env := append(os.Environ(), providers.ChildAPIKeyEnv("claude")...)
	env = append(env, "PATH="+claude.AbsolutePATH(claude.RichPATH()), claude.KeepStartFolderEnv)
	env = append(env, claudeAIEnv(o.ClaudeAI)...)
	drop := slices.Concat(claude.GatedChildEnvDrop,
		[]string{"GIT_OPTIONAL_LOCKS", agentbrowser.ChatEnv, aiconsent.TerminalSessionEnv})
	if o.ForwardHelpers {
		drop = append(drop, noBackgroundTasksEnv)
	}
	env = claude.WithoutEnv(append(env, o.Env...), drop)
	if o.ForwardHelpers {
		env = append(env, noBackgroundTasksEnv+"=1")
	}
	env = append(env, claude.GitNoOptionalLocksEnv)
	if o.ConversationID > 0 {
		env = append(env, agentbrowser.ChatEnv+"="+strconv.FormatInt(o.ConversationID, 10))
	}
	return env
}

// Start spawns the warm process.
func (b *claudeBackend) Start(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if b.gateErr != nil {
		return "", b.gateErr
	}
	// Before the first spawn: no row a dead session of this conversation
	// left open may ever be claimed or shown as waiting (AGENT-05).
	if err := b.gate.expireOrphans(ctx); err != nil {
		return "", fmt.Errorf("closing the connector calls a previous session left open: %w", err)
	}
	b.markFreshSession()
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, err := b.spawnLocked(); err != nil {
		return "", err
	}
	return b.currentSessionLocked(), nil
}

// markFreshSession is called wherever the backend starts a child: every
// child is a fresh provider session, so its first turn carries the project
// files.
func (b *claudeBackend) markFreshSession() {
	b.projectPending = len(b.opts.ProjectAttachments) > 0
}

// projectSent clears the pending flag once the files reached the session —
// with whatever files were still loadable, so a skipped file is never
// retried.
func (b *claudeBackend) projectSent() {
	b.projectPending = false
	b.projectFailures = 0
}

// settleProject decides, after a turn that carried the project files,
// whether the session now holds them: a completed turn, or one killed after
// the owner's cancel (the next child is a fresh session and gets them again
// — attemptTurn marks it). A turn that failed in a way the files may have caused
// (projectFileFailure) — an error result, or the CLI crashing on the turn
// (owner decision 2026-10-01: a crash counts too) — keeps them pending once
// more, and the second such failure gives them up. Any other failure (rate
// limit, auth, an outage) keeps them pending without counting: the app
// replays after it, and the fresh session carries them.
func (b *claudeBackend) settleProject(out outcome) {
	switch {
	case out.kind == outcomeDone && !out.failed:
		b.projectSent()
	case out.kind == outcomeExited && b.wasCancelled():
		b.projectSent()
	case out.kind == outcomeDone && out.failed && projectFileFailure(out.code, out.msg):
		b.countProjectFailure()
	case out.kind == outcomeExited:
		if reason := crashNotFileCaused(out.msg); reason != "" {
			fmt.Fprintf(b.warn(), "chat: CLI exit on a project-file turn not counted (%s)\n", reason)
			return
		}
		b.countProjectFailure()
	}
}

// crashNotFileCaused returns why a CLI exit mid-turn is not blamed on the
// project files ("" = it may be). It reads only the last lines of stderr —
// the head is startup noise — and matches phrases, never bare status
// numbers, which a stack trace's line numbers would hit.
func crashNotFileCaused(stderr string) string {
	lines := strings.Split(strings.TrimSpace(stderr), "\n")
	if len(lines) > crashTailLines {
		lines = lines[len(lines)-crashTailLines:]
	}
	tail := strings.ToLower(strings.Join(lines, "\n"))
	for _, phrase := range []string{
		"not logged in", "/login", "invalid api key", "authentication_error", "oauth token has expired",
		"rate limit", "rate_limit", "usage limit", "overloaded",
		"internal server error", "api_error", "service unavailable", "bad gateway", "temporarily unavailable",
		// Network trouble: the tail is three lines, so the broad words are
		// safe here (startup noise sits above it).
		"connection", "timeout", "timed out", "network", "econnreset", "econnrefused", "etimedout",
		"enotfound", "eai_again", "socket hang up", "fetch failed",
	} {
		if strings.Contains(tail, phrase) {
			return phrase
		}
	}
	return ""
}

// crashTailLines is how much of a crashed CLI's stderr crashNotFileCaused reads.
const crashTailLines = 3

func (b *claudeBackend) countProjectFailure() {
	if b.projectFailures++; b.projectFailures >= maxProjectFailures && !b.projectGivenUp {
		b.projectGivenUp = true
		fmt.Fprintf(b.warn(), "chat project files given up after %d failed turns: %s\n",
			b.projectFailures, strings.Join(b.projectNames(), ", "))
	}
}

// projectFileFailure reports whether a failed turn may have been caused by
// a bad project file. Only an internal error can be (the provider refusing
// the request lands there), and only when it is not a provider outage —
// internal is also ClassifyClaudeError's catch-all for a 5xx or a dropped
// connection. A rate limit, an auth or a start failure, a lost session or
// an interrupt says nothing about the files.
func projectFileFailure(code, msg string) bool {
	if code != CodeInternal {
		return false
	}
	m := strings.ToLower(msg)
	return !serverErrorRe.MatchString(m) && !containsAny(m, "internal server error", "api_error",
		"connection", "timed out", "timeout", "temporarily unavailable")
}

// serverErrorRe finds an HTTP 5xx status in an error message.
var serverErrorRe = regexp.MustCompile(`\b5\d\d\b`)

func (b *claudeBackend) projectNames() []string {
	names := make([]string, len(b.opts.ProjectAttachments))
	for i, a := range b.opts.ProjectAttachments {
		names[i] = a.Name
	}
	return names
}

func (b *claudeBackend) wasCancelled() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.cancelled
}

// projectBlocks is the project files' content blocks for this turn: nil
// unless it opens a fresh provider session. Each file is read now; one that
// is gone or no longer valid (removed on the project page after the session
// started), or that does not fit in what the per-message encoded cap leaves
// after the owner's own files (ownSize), is skipped and named on Warn: a
// project file never fails the turn, unlike the owner's own attachments.
//
// note tells the model about the files the prompt lists as attached but
// this turn does not carry: those squeezed out by the owner's files, or all
// of them once given up. "Listed" re-runs the prompt's fit against the whole
// cap in the same order — approximately: the prompt sizes from the DB and
// also counts a file missing on disk, which this loop cannot.
func (b *claudeBackend) projectBlocks(ownSize int64) (blocks []json.RawMessage, note string) {
	if !b.projectPending {
		return nil, ""
	}
	if b.projectGivenUp {
		return nil, fmt.Sprintf("[Project files not attached in this session (a message carrying them failed "+
			"twice): %s]\n\n", strings.Join(b.projectNames(), ", "))
	}
	budget, promptBudget := MaxTurnAttachmentEncodedBytes-ownSize, MaxTurnAttachmentEncodedBytes
	var squeezed []string
	blocks = make([]json.RawMessage, 0, len(b.opts.ProjectAttachments))
	for _, a := range b.opts.ProjectAttachments {
		l, err := loadAttachment(a, allAttachments)
		if err == nil {
			size := l.encodedSize()
			listed := size <= promptBudget
			if listed {
				promptBudget -= size
			}
			if size > budget {
				if listed {
					squeezed = append(squeezed, a.Name)
				}
				err = fmt.Errorf("over the %d MB one message carries", MaxTurnAttachmentEncodedBytes>>20)
			}
		}
		var blk json.RawMessage
		if err == nil {
			blk, err = l.block()
		}
		if err != nil {
			fmt.Fprintf(b.warn(), "chat project file %q skipped: %v\n", a.Name, err)
			continue
		}
		budget -= l.encodedSize()
		blocks = append(blocks, blk)
	}
	if len(squeezed) > 0 {
		note = fmt.Sprintf("[Project files not attached to this message (over the %d MB one message carries, "+
			"next to the owner's own files): %s]\n\n", MaxTurnAttachmentEncodedBytes>>20, strings.Join(squeezed, ", "))
	}
	return blocks, note
}

// userLine builds the turn's stdin line. A rejected attachment
// (*AttachmentError) returns here, before anything reaches the child's stdin
// (CHAT-04): the session maps it to attachment_unsupported via
// fallbackTerminal. Project files are lenient (projectBlocks) and only get
// what the owner's files leave of the per-message cap; only the owner's own
// fail the turn.
func (b *claudeBackend) userLine(text string, atts []Attachment) ([]byte, error) {
	own, ownSize, err := buildContentBlocks(atts)
	if err != nil {
		return nil, err
	}
	lead, note := b.projectBlocks(ownSize)
	return claudeUserLine(append(lead, own...), note+text)
}

func (b *claudeBackend) warn() io.Writer {
	if b.opts.Warn == nil {
		return io.Discard
	}
	return b.opts.Warn
}

func (b *claudeBackend) spawnLocked() (*claudeProc, error) {
	dir, err := b.workDir()
	if err != nil {
		return nil, err
	}
	// The MCP config (it can hold connection secrets) and the system prompt
	// reach the child over inherited pipes, fresh for every spawn (#604
	// G7/G8): never argv (CHAT-04), never a temp file.
	var payloads []string
	viaFD := func(content string) string {
		payloads = append(payloads, content)
		return fsutil.PayloadPath(len(payloads) - 1)
	}
	var mcpPath, promptPath string
	if b.opts.MCPConfig != "" {
		mcpPath = viaFD(b.opts.MCPConfig)
	}
	promptPath = viaFD(b.opts.SystemPrompt)
	opts := b.opts
	var binary cliBinary
	if opts.ForwardHelpers {
		binary = statCLI(opts.Binary)
		opts.ForwardHelpers = !noForwardFlag.has(binary)
	}
	name, args := opts.Binary, claudeArgs(opts, promptPath, mcpPath)
	sandbox := b.opts.Sandbox
	if sandbox == nil {
		sandbox = b.opts.ClaudeAI.Sandbox
	}
	switch {
	case sandbox != nil:
		// Resolved here, as exec.Command would: sandbox-exec searches the
		// child's PATH instead.
		bin, err := exec.LookPath(name)
		if err != nil {
			return nil, fmt.Errorf("starting claude: %w", err)
		}
		name, args = sandbox.command(bin, args)
	case b.opts.ClaudeAI.On:
		// claude.ai mode exposes Write and Artifact, whose paths the CLI
		// touches before the gate decides: never without the sandbox.
		return nil, errors.New("claude.ai mode needs its file sandbox")
	case sandboxRequired(b.opts.Tools):
		return nil, errors.New("the chat's commands and file tools need the file sandbox")
	}
	start := b.opts.start
	if start == nil {
		start = startClaudeProcess
	}
	// A TCC-neutral, empty cwd: never inherit one inside ~/Documents or
	// ~/Desktop, and never one holding a project CLAUDE.md (see WorkDir).
	child, err := start(childSpec{name: name, args: args, dir: dir, env: claudeEnv(b.opts), payloads: payloads})
	if err != nil {
		return nil, err
	}

	p := &claudeProc{
		child: child, stdin: child.stdin, writeLock: make(chan struct{}, 1),
		events: make(chan Event, 256), exited: make(chan struct{}), outDone: make(chan struct{}),
		errDone: make(chan struct{}), stop: make(chan struct{}),
		stderr: &boundedBuffer{limit: 64 << 10},
		binary: binary, forwards: opts.ForwardHelpers,
	}
	go func() {
		p.exitOK, p.exitState = child.wait()
		close(p.exited)
	}()
	go func() {
		_, _ = io.Copy(p.stderr, child.stderr)
		child.stderr.Close()
		close(p.errDone)
	}()
	go b.read(p, child.stdout)
	b.proc = p
	if p.forwards {
		go b.replaceRefusing(p)
	}
	if b.catalog != nil {
		b.watchers.Add(1)
		go b.watchConnectors(p)
	}
	return p, nil
}

// maxWarmLine is the longest stdout line the warm reader takes (tool
// results arrive as one line each; streamline.MaxLine); a variable so tests
// can lower it.
var maxWarmLine = streamline.MaxLine

// errOversizedProtocolLine fails a turn whose skipped line may have been
// one the turn cannot go on without (its result, a permission request):
// skipping it would leave the turn waiting for good.
var errOversizedProtocolLine = errors.New("a claude protocol line over the reader's limit")

// skippableLineType matches the start of a line that may be skipped: a
// message or stream event (a huge tool result or its echo). Any other line
// — a result, a control request, an init, or one whose type does not lead —
// fails the turn instead (errOversizedProtocolLine).
var skippableLineType = regexp.MustCompile(`^\s*\{\s*"type"\s*:\s*"(?:user|assistant|stream_event)"`)

// read translates the child's stdout into events on p.events. A line over
// maxWarmLine is skipped and counted, as every other CLI reader does
// (streamline): the turn goes on and ends with the result event, which
// closes the tool calls whose result may have been that line. A skipped
// line that may carry the turn's control flow ends the child instead.
func (b *claudeBackend) read(p *claudeProc, r io.ReadCloser) {
	defer close(p.outDone)
	defer r.Close()
	// The child is gone or replaced: a claimed call's result can no longer
	// arrive.
	defer b.gate.procGone(p)
	lines := streamline.NewWithLimit(r, maxWarmLine)
	protocolLost := false
	lines.OnSkip(func(head []byte) {
		switch {
		case protocolLost:
		case skippableLineType.Match(head):
			b.tr.MarkLineSkipped()
		default:
			// Ended at once: Next goes on to the following line, which a
			// child waiting for its next message never writes.
			protocolLost = true
			b.failRead(p, errOversizedProtocolLine)
		}
	})
	skipped := 0
	for {
		line, readErr := lines.Next()
		if n := lines.Skipped(); n > skipped {
			// Counts only, never content (FILES-01).
			fmt.Fprintf(b.warn(), "chat: skipped %d claude output line(s) over %d bytes\n", n-skipped, maxWarmLine)
			skipped = n
		}
		if protocolLost {
			return // failRead already ended the child
		}
		if readErr != nil {
			if !errors.Is(readErr, io.EOF) {
				b.failRead(p, readErr)
			}
			return
		}
		p.spoke.Store(true)
		if !b.feedLine(p, line) {
			return
		}
	}
}

// failRead ends a child whose stdout can no longer be read: the turn's
// result never arrives, so the turn ends through exitOutcome with a typed
// failure instead of waiting for a cancel. The next turn gets a fresh
// child, which replays.
func (b *claudeBackend) failRead(p *claudeProc, err error) {
	p.readErr.Store(readError{err})
	fmt.Fprintf(b.warn(), "chat: reading claude output: %v\n", err)
	killGroup(p)
}

// feedLine routes one stdout line; false once the reader must stop (the
// child was released).
func (b *claudeBackend) feedLine(p *claudeProc, line []byte) bool {
	if b.routeStatusAnswer(line) || b.routeControl(p, line) {
		return true
	}
	f, err := b.tr.feed(line)
	if err != nil {
		// Non-JSON noise on stdout is not a protocol event; a JSON line
		// the translator cannot read is a protocol change worth a note.
		if json.Valid(line) && !p.unreadable.Swap(true) {
			fmt.Fprintf(b.warn(), "chat: unreadable CLI line skipped: %v\n", err)
		}
		return true
	}
	if f.sessionID != "" {
		b.noteSessionID(p, f.sessionID)
	}
	if f.init {
		b.noteAPIKeySource(f.apiKeySource)
	}
	for _, r := range f.results {
		b.gate.onResult(r)
	}
	for _, id := range f.lost {
		b.gate.lost(id)
	}
	for _, e := range f.events {
		select {
		case p.events <- e:
		case <-p.stop:
			return false
		}
	}
	return true
}

// routeControl answers the CLI's control lines: a can_use_tool goes to the
// gate (denied without one), a withdrawn request stops its wait, and any
// other control request gets an error answer instead of a silent hang.
// False for every other line, which the translator reads.
func (b *claudeBackend) routeControl(p *claudeProc, line []byte) bool {
	if !bytes.Contains(line, []byte(`"control_`)) {
		return false // the cheap test keeps the stream's hot path decode-free
	}
	if req, ok := parseControlRequest(line); ok {
		if b.gate != nil {
			b.gate.dispatch(p, req)
			return true
		}
		tool := req.ToolName
		if tool == "" {
			tool = "This tool"
		}
		go answerControl(p, permissionDenyLine(req.RequestID, tool+" is not available in this chat"), b.warn())
		return true
	}
	if id, ok := parseControlCancel(line); ok {
		b.gate.withdraw(id)
		return true
	}
	if id, subtype, ok := parseOtherControlRequest(line); ok {
		go answerControl(p, controlErrorLine(id, fmt.Sprintf("unsupported control request %q", subtype)), b.warn())
		return true
	}
	if env, ok := decodeObject(line); ok && env.str("type") == "control_request" {
		// No request_id: it cannot be answered, and the CLI may wait on it.
		fmt.Fprintf(b.warn(), "chat: unanswerable control request without a request_id\n")
		return true
	}
	return false
}

// noteSessionID records the session id the live child reports (its init
// line carries it), which turn events report to the app. It never takes
// b.mu: the reader must not block on the turn that waits for it.
func (b *claudeBackend) noteSessionID(p *claudeProc, sid string) {
	p.sessionID.Store(sid)
}

// currentSessionLocked is the session id the current child reported ("" for
// none yet). Called under b.mu.
func (b *claudeBackend) currentSessionLocked() string {
	if b.proc == nil {
		return ""
	}
	sid, _ := b.proc.sessionID.Load().(string)
	return sid
}

// errNoResult is a clean child exit mid-turn: claude ended without the
// turn's result line.
var errNoResult = errors.New("claude ended the turn without a result")

type outcomeKind int

const (
	outcomeDone outcomeKind = iota
	outcomeExited
	outcomeContext
)

type outcome struct {
	kind   outcomeKind
	msg    string
	failed bool   // outcomeDone whose terminal event was an error
	code   string // that error's code (msg holds its message)
	cause  error  // outcomeExited with a typed failure (a clean exit, L12)
}

// Turn sends one owner message to the warm process and relays its events.
func (b *claudeBackend) Turn(ctx context.Context, c Command, emit func(Event)) error {
	// A cancel may land before this turn reaches the child; it stays recorded
	// until the turn returns, so it is never lost nor carried to the next turn.
	defer func() {
		b.mu.Lock()
		b.cancelled, b.inFlight = false, false
		b.mu.Unlock()
	}()
	b.tr.SetTurnContext(ctx)
	b.curTurn.Store(c.TurnID)
	b.tr.startTurn()
	// A Stop of the last turn may still be letting its calls go: it must not
	// stop this turn's.
	if err := b.awaitInterrupt(ctx); err != nil {
		return err
	}
	b.gate.resume()
	b.active.Store(true)
	defer b.active.Store(false)

	if c.Replay {
		// The app says the current child is not continuous with the branch
		// (an edit, a regenerate): the turn goes to a new child.
		b.restartFresh()
	}
	if b.opts.Notice != "" && !b.noticed {
		b.noticed = true
		emit(Event{Type: EventTextDelta, TurnID: c.TurnID, Text: b.opts.Notice + "\n\n"})
	}
	out, err := b.attemptTurn(ctx, c, emit)
	if err != nil {
		return err
	}
	switch out.kind {
	case outcomeDone:
		return nil
	case outcomeContext:
		return ctx.Err()
	default:
		emit(b.exitedTerminal(c.TurnID, out))
		return nil
	}
}

// attemptTurn sends the turn and relays its events until an outcome. The
// first turn a child gets is prefixed with the replayed history: no Claude
// session is stored, so the child knows nothing of the conversation yet.
func (b *claudeBackend) attemptTurn(ctx context.Context, c Command, emit func(Event)) (outcome, error) {
	text := c.Text
	if b.nextChildIsNew() {
		b.markFreshSession() // its history holds no project files either
		prefix, err := b.replayText(c.TurnID, c.Attachments)
		if err != nil {
			return outcome{}, fmt.Errorf("building the replay: %w", err)
		}
		text = prefix + c.Text
	}
	withProject := b.projectPending
	line, err := b.userLine(text, c.Attachments)
	if err != nil {
		return outcome{}, err
	}
	p, out, err := b.exchange(ctx, c.TurnID, line, emit)
	if err == nil && out.kind == outcomeExited && forwardRejected(p) {
		// The CLI refused to start and read nothing: the same message goes to
		// a child without the flag, once (that child cannot refuse it).
		p, out, err = b.exchange(ctx, c.TurnID, line, emit)
	}
	if err != nil {
		return outcome{}, err
	}
	if withProject && p != nil {
		b.settleProject(out)
	}
	return out, nil
}

// exchange sends one message line and relays the turn's events until an
// outcome. A cancel that landed before the message reached the child ends the
// turn as interrupted, with a nil child.
func (b *claudeBackend) exchange(ctx context.Context, turnID string, line []byte, emit func(Event)) (*claudeProc, outcome, error) {
	p, sent, err := b.send(ctx, line)
	if err != nil {
		return nil, outcome{}, err
	}
	if !sent {
		emit(Event{Type: EventTurnDone, TurnID: turnID, Status: StatusInterrupted, SessionID: b.currentSession()})
		return nil, outcome{kind: outcomeDone}, nil
	}
	return p, b.await(ctx, p, emit), nil
}

// exitedTerminal is the terminal event of a turn whose child exited without a
// result: interrupted when the owner cancelled (the child was killed after
// the grace), a typed failure when the exit carries one (a clean exit, L12),
// otherwise the classified exit message.
func (b *claudeBackend) exitedTerminal(turnID string, out outcome) Event {
	b.mu.Lock()
	cancelled, sid := b.cancelled, b.currentSessionLocked()
	b.mu.Unlock()
	if cancelled {
		return Event{Type: EventTurnDone, TurnID: turnID, Status: StatusInterrupted, SessionID: sid}
	}
	if out.cause != nil {
		return failureEvent(turnID, out.cause)
	}
	code, retry := ClassifyClaudeError(out.msg)
	return errorEvent(turnID, code, out.msg, retry)
}

// await relays events until the turn's terminal event, the child's exit, or
// ctx cancellation.
func (b *claudeBackend) await(ctx context.Context, p *claudeProc, emit func(Event)) outcome {
	handle := func(e Event) (outcome, bool) {
		emit(e)
		if isTerminal(e) {
			return outcome{kind: outcomeDone, failed: e.Type == EventError, code: e.Code, msg: e.Message}, true
		}
		return outcome{}, false
	}
	for {
		select {
		case e := <-p.events:
			if o, done := handle(e); done {
				return o
			}
		case <-p.exited:
			return exitOutcome(p, handle)
		case <-ctx.Done():
			return outcome{kind: outcomeContext}
		}
	}
}

// exitOutcome judges a child that exited mid-turn: it first delivers what the
// child printed before it died, then reads stderr. The next turn goes to a
// new child, which replays the history.
func exitOutcome(p *claudeProc, handle func(Event) (outcome, bool)) outcome {
	sweep(p) // nothing left in the group may hold stdout open
	waitClosed(p.outDone, exitedOutputWait)
	if o, done := drainPending(p.events, handle); done {
		return o
	}
	if re, ok := p.readErr.Load().(readError); ok {
		return readOutcome(re.err)
	}
	waitClosed(p.errDone, 500*time.Millisecond)
	stderr := strings.TrimSpace(p.stderr.String())
	if p.exitOK {
		// A clean exit mid-turn left the answer without its end: never a
		// blank or partial success (L12), as codex and the batch path. Its
		// stderr decides the category when it is one of the CLI's own auth
		// or rate-limit diagnostics (providers.CleanExitFailure).
		cause := errNoResult
		if stderr != "" {
			cause = logredact.Errorf("%w: %s", errNoResult, logredact.Text(stderr))
		}
		return outcome{kind: outcomeExited, msg: logredact.Full(cause), cause: providers.CleanExitFailure("claude", stderr, cause)}
	}
	msg := stderr
	if msg == "" {
		msg = "claude exited: " + p.exitState
	}
	return outcome{kind: outcomeExited, msg: msg}
}

// readOutcome is the outcome of a turn whose child was ended because its
// stdout could not be read: an over-long protocol line is invalid output,
// any other read failure a broken transport.
func readOutcome(err error) outcome {
	cause := fmt.Errorf("reading claude output: %w", err)
	category := providers.Transport
	if errors.Is(err, errOversizedProtocolLine) {
		category = providers.InvalidOutput
	}
	return outcome{kind: outcomeExited, msg: cause.Error(), cause: providers.WithFailure("claude", category, cause)}
}

// send writes the user message to the live child (spawning one if needed).
// It returns sent=false when a cancel landed first.
//
// The cancel/closed checks, the spawn and taking the child's write lock
// happen under b.mu, shared with Cancel and Close: a cancel either finds the
// message in flight (its interrupt then queues behind the message on
// writeLock) or stops it being sent, and no child is spawned after Close. The
// write itself runs outside b.mu — it can block on a child that stopped
// reading, and Cancel and Close must still get through to kill it.
func (b *claudeBackend) send(ctx context.Context, line []byte) (*claudeProc, bool, error) {
	if err := b.awaitInterrupt(ctx); err != nil {
		return nil, false, err
	}
	p, err := b.claimForSend(ctx)
	if p == nil || err != nil {
		return nil, false, err
	}
	_, werr := p.stdin.Write(line)
	p.unlockWrite()
	if werr != nil {
		b.mu.Lock()
		closed := b.closed
		b.mu.Unlock()
		if closed {
			return nil, false, fmt.Errorf("%w: %v", errBackendClosed, werr)
		}
		// Otherwise a dead child surfaces as an exit in await, with its stderr.
	}
	return p, true, nil
}

// awaitInterrupt waits until the interrupt a Stop of an earlier turn sent
// to the current child has been written or failed (see interruptDone): a
// Stop can end its turn before that write — the deny of a waiting call
// alone may end it — and the next message must not overtake the interrupt.
// It waits outside b.mu, so Cancel and Close still get through.
func (b *claudeBackend) awaitInterrupt(ctx context.Context) error {
	b.mu.Lock()
	var done chan struct{}
	if b.proc != nil {
		done = b.proc.interruptDone
	}
	b.mu.Unlock()
	if done == nil {
		return nil
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// claimForSend returns the live child with its writeLock held, or nil when the
// turn was cancelled (nil error) or may not run (closed, ctx done).
func (b *claudeBackend) claimForSend(ctx context.Context) (*claudeProc, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cancelled {
		return nil, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	p, err := b.ensureProcLocked()
	if err != nil {
		return nil, err
	}
	drain(p.events)
	p.lockWrite()
	b.inFlight = true
	p.served = true
	return p, nil
}

func (b *claudeBackend) currentSession() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.currentSessionLocked()
}

// nextChildIsNew reports whether the next message goes to a child that has
// had no turn yet: none is running, the running one exited (the send
// respawns), or it has not been sent a message. Turns are single-flight, so
// the answer holds until the send.
func (b *claudeBackend) nextChildIsNew() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.proc == nil || !b.proc.served {
		return true
	}
	select {
	case <-b.proc.exited:
		return true
	default:
		return false
	}
}

// ensureProcLocked returns the live child, respawning a fresh one when it has
// exited. Never spawns after Close.
func (b *claudeBackend) ensureProcLocked() (*claudeProc, error) {
	if b.closed {
		return nil, errBackendClosed
	}
	if b.proc != nil {
		select {
		case <-b.proc.exited:
			sweep(b.proc)
			forwardRejected(b.proc) // remembered: the spawn below leaves the flag out
		default:
			return b.proc, nil
		}
	}
	// attemptTurn saw the child was new and marked the session fresh.
	return b.spawnLocked()
}

// restartFresh replaces the child with a fresh session; the next turn
// carries the replayed history.
func (b *claudeBackend) restartFresh() {
	b.mu.Lock()
	p := b.proc
	b.proc = nil
	b.mu.Unlock()
	b.markFreshSession()
	if p != nil {
		b.stopProc(p)
	}
}

func (b *claudeBackend) replayText(turnID string, current []Attachment) (string, error) {
	if b.opts.Replay == nil {
		return "", nil
	}
	return b.opts.Replay(turnID, current)
}

// Cancel sends the interrupt control request; if the turn has not ended
// within InterruptGrace the child is killed and the next turn goes to a new
// child with the history replayed.
//
// The session calls Cancel only while a turn is in flight, possibly before
// Turn has reached the child: the recorded flag then stops the message from
// being sent at all (see send).
func (b *claudeBackend) Cancel() error {
	turn, _ := b.curTurn.Load().(string)
	req, err := json.Marshal(map[string]any{
		"type": "control_request", "request_id": "interrupt-" + turn,
		"request": map[string]string{"subtype": "interrupt"},
	})
	if err != nil {
		return err
	}
	write := b.writeInterrupt
	if write == nil {
		write = (*claudeProc).write
	}
	b.mu.Lock()
	b.cancelled = true
	p, inFlight := b.proc, b.inFlight
	var done, prev chan struct{}
	if p != nil && inFlight {
		// A second Stop in the same turn chains behind the first interrupt, so
		// the one slot awaitInterrupt reads still covers every pending write.
		prev = p.interruptDone
		done = make(chan struct{})
		p.interruptDone = done
		// Before the gate lets the waiting calls go: the CLI may report a
		// denied call's helper, or the whole turn, as failed before the
		// interrupt reaches it. Under b.mu, while the message is in flight:
		// the mark never outlives this turn (startTurn clears it).
		b.tr.MarkInterrupted()
	}
	b.mu.Unlock()
	// A call waiting for the owner is denied and its row rejected (or
	// expired, when approved but not yet claimed) before the interrupt.
	b.gate.halt(false)
	if done == nil {
		return nil // nothing reached the child yet: send will not send it
	}
	// The interrupt queues behind the message on writeLock, which may be stuck
	// on a child that stopped reading, so it is written asynchronously; the
	// grace timer below kills such a child, which also fails the writes. The
	// next turn waits for done (awaitInterrupt).
	//
	// settled goes to the first of the two: the finished write, or the timer
	// that gives up on it. After a kill done closes only once the child is
	// gone, so the next turn never goes to a dying one.
	var settled atomic.Bool
	go func() {
		defer close(done)
		if prev != nil {
			<-prev // closed once the earlier write finished or failed
		}
		if werr := write(p, append(req, '\n')); werr != nil {
			// stdin is gone: the child cannot be interrupted, only killed;
			// the turn then ends as interrupted through the exit path.
			killGroup(p)
			<-p.exited
		} else if !settled.CompareAndSwap(false, true) {
			<-p.exited
		}
	}()
	time.AfterFunc(b.opts.InterruptGrace, func() {
		// A write still stuck costs the child, whatever turn runs: that turn
		// waits for it.
		stuck := settled.CompareAndSwap(false, true)
		if t, _ := b.curTurn.Load().(string); !stuck && (t != turn || !b.active.Load()) {
			return
		}
		select {
		case <-p.exited:
		default:
			killGroup(p)
		}
	})
	return nil
}

// sandboxFreeTools are the built-ins a child may see without the file
// sandbox: they touch no file and run nothing on the Mac.
var sandboxFreeTools = []string{"", "ToolSearch", "WebSearch"}

// sandboxRequired reports whether a child with tools (a --tools value) may
// start only inside the file sandbox.
func sandboxRequired(tools string) bool {
	for t := range strings.SplitSeq(tools, ",") {
		if !slices.Contains(sandboxFreeTools, strings.TrimSpace(t)) {
			return true
		}
	}
	return false
}

// neutralWorkDirName is the stable, empty directory under the system temp dir
// every chat child runs in (NeutralWorkDir).
const neutralWorkDirName = "watchtower-chat-cwd"

// NeutralWorkDir is the default ClaudeOptions.WorkDir: a dedicated directory
// under the per-user system temp dir, whose parents hold no CLAUDE.md, at
// the same path on every spawn.
func NeutralWorkDir() string {
	return filepath.Join(os.TempDir(), neutralWorkDirName)
}

// PrepareNeutralWorkDir creates NeutralWorkDir and checks it is private as
// the warm session's spawn does (checkPrivateDir): a run with no chat
// folder of its own (no conversation, no database file) works there, and
// with TMPDIR unset it sits in the shared /tmp, where another user could
// have planted it. A link, a file or another user's folder is a
// *WorkDirError.
func PrepareNeutralWorkDir(warn io.Writer) (string, error) {
	if warn == nil {
		warn = io.Discard
	}
	dir := NeutralWorkDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		if info, lerr := os.Lstat(dir); lerr == nil && !info.IsDir() {
			return "", &WorkDirError{Dir: dir, Reason: "it is not a folder"}
		}
		return "", fmt.Errorf("chat work dir %s: %w", dir, err)
	}
	if err := checkPrivateDir(dir, warn); err != nil {
		return "", err
	}
	return dir, nil
}

// workDir (re)creates the child's working directory — macOS sweeps unused
// temp entries — and checks it is private before the child runs in it: the
// child writes there without a card (its own chat-work/<id>), and with
// TMPDIR unset the neutral dir sits in the shared /tmp, where another user
// could have planted it. Never falls back to the temp dir itself, which is
// just as shared. A workbench folder (WorkbenchWorkDir) is used as it is.
func (b *claudeBackend) workDir() (string, error) {
	dir := b.opts.WorkDir
	if b.opts.WorkbenchWorkDir {
		// The owner's repository: it exists (ChatCwd checked) and is never
		// created or narrowed here; one gone since is the turn's error.
		info, err := os.Stat(dir)
		switch {
		case err != nil:
			return "", &WorkbenchFolderError{Dir: dir, Err: err}
		case !info.IsDir():
			return "", &WorkbenchFolderError{Dir: dir, Err: errors.New("it is not a folder")}
		}
		return dir, nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		if info, lerr := os.Lstat(dir); lerr == nil && !info.IsDir() {
			return "", &WorkDirError{Dir: dir, Reason: "it is not a folder"}
		}
		return "", fmt.Errorf("chat work dir %s: %w", dir, err)
	}
	if err := checkPrivateDir(dir, b.warn()); err != nil {
		return "", err
	}
	return dir, nil
}

// WorkDirError is a chat work dir that is not private and that Watchtower
// will not repair itself (a symlink, a file, another user's directory). The
// session maps it to the protocol error code "workdir_unsafe" (not
// retryable: retrying meets the same directory until the owner deletes it).
type WorkDirError struct {
	Dir    string
	Reason string
}

func (e *WorkDirError) Error() string {
	return fmt.Sprintf("Watchtower's chat folder %s isn't private (%s); delete it and try again.", e.Dir, e.Reason)
}

// WorkbenchFolderError is a chat's workbench folder — the owner's own
// repository — that cannot be used now (no access, a disk not mounted, gone
// since the session started). Unlike a *WorkDirError it is never Watchtower's
// to delete: the owner restores access or reopens the chat. The session maps
// it to "workbench_folder_unavailable" (retryable once access is back).
type WorkbenchFolderError = chatdir.FolderError

// workDirErrorEvent maps a *WorkDirError or a *WorkbenchFolderError to the
// protocol error event.
func workDirErrorEvent(turnID string, err error) (Event, bool) {
	var wf *WorkbenchFolderError
	if errors.As(err, &wf) {
		return errorEvent(turnID, CodeWorkbenchFolderUnavailable, wf.Error(), true), true
	}
	var we *WorkDirError
	if !errors.As(err, &we) {
		return Event{}, false
	}
	return errorEvent(turnID, CodeWorkDirUnsafe, we.Error(), false), true
}

// checkPrivateDir accepts dir only as a real directory (not a symlink) owned
// by this user that nobody else can write to. A directory of ours that is
// group/other-writable (an old umask, a manual chmod) may already hold what
// another user planted there — a .claude/settings.json with hooks, a
// CLAUDE.md — so it is narrowed to 0700 first (closing the door) and then
// kept only if everything in it is ours, private and no symlink
// (narrowWorkDir); anything else is a *WorkDirError.
func checkPrivateDir(dir string, warn io.Writer) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("inspecting chat work dir %s: %w", dir, err)
	}
	if !info.IsDir() {
		return &WorkDirError{Dir: dir, Reason: "it is a symlink, not a folder"}
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return &WorkDirError{Dir: dir, Reason: "its owner is unknown"}
	}
	if int(st.Uid) != os.Getuid() {
		return &WorkDirError{Dir: dir, Reason: fmt.Sprintf("it belongs to another user, uid %d", st.Uid)}
	}
	if perm := info.Mode().Perm(); perm&0o022 != 0 {
		if err := narrowWorkDir(dir); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(warn, "chat work dir %s was writable by other users (mode %v); narrowed it to 0700\n", dir, perm)
	}
	return nil
}

// narrowWorkDir sets dir to 0700 through a descriptor opened without
// following a link (fchmod, so a directory swapped for a symlink since the
// Lstat is never what gets changed), then walks its contents without
// following links: every entry must be ours and not group/other-writable,
// and none may be a symlink. Finally the path must still name the directory
// it narrowed.
func narrowWorkDir(dir string) error {
	fd, err := syscall.Open(dir, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.ENOTDIR) {
			return &WorkDirError{Dir: dir, Reason: "it is a symlink, not a folder"}
		}
		return fmt.Errorf("opening chat work dir %s: %w", dir, err)
	}
	defer func() { _ = syscall.Close(fd) }()
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		return fmt.Errorf("inspecting chat work dir %s: %w", dir, err)
	}
	if int(st.Uid) != os.Getuid() {
		return &WorkDirError{Dir: dir, Reason: fmt.Sprintf("it belongs to another user, uid %d", st.Uid)}
	}
	if err := syscall.Fchmod(fd, 0o700); err != nil {
		return fmt.Errorf("narrowing chat work dir %s to 0700: %w", dir, err)
	}
	if err := checkWorkDirEntries(dir); err != nil {
		return err
	}
	var now syscall.Stat_t
	if err := syscall.Lstat(dir, &now); err != nil {
		return fmt.Errorf("inspecting chat work dir %s: %w", dir, err)
	}
	if now.Dev != st.Dev || now.Ino != st.Ino {
		return &WorkDirError{Dir: dir, Reason: "it was replaced while being checked"}
	}
	return nil
}

// checkWorkDirEntries refuses dir when anything under it is a symlink,
// belongs to another user, or is group/other-writable: it was open to other
// users, so such an entry may be theirs to control.
func checkWorkDirEntries(dir string) error {
	uid := os.Getuid()
	return filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return fmt.Errorf("inspecting chat work dir %s: %w", dir, err)
		}
		if path == dir {
			return nil
		}
		rel, _ := filepath.Rel(dir, path)
		if d.Type()&fs.ModeSymlink != 0 {
			return &WorkDirError{Dir: dir, Reason: "it holds a symlink, " + rel}
		}
		info, err := d.Info() // Lstat: WalkDir never follows links
		if err != nil {
			return fmt.Errorf("inspecting chat work dir entry %s: %w", path, err)
		}
		if st, ok := info.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != uid {
			return &WorkDirError{Dir: dir, Reason: "it holds " + rel + ", which belongs to another user"}
		}
		if info.Mode().Perm()&0o022 != 0 {
			return &WorkDirError{Dir: dir, Reason: "it holds " + rel + ", which other users can write to"}
		}
		return nil
	})
}

// Close ends the child (stdin EOF → SIGTERM → SIGKILL, CloseGrace apart),
// sweeps its process group and removes the temp files. Idempotent.
func (b *claudeBackend) Close() error {
	b.closeOnce.Do(func() {
		b.gate.halt(true)
		b.mu.Lock()
		b.closed = true
		p := b.proc
		b.proc = nil
		b.mu.Unlock()
		if p != nil {
			b.stopProc(p)
			if b.gate != nil {
				// The reader records the results the child printed before
				// it went; whatever is still claimed after that is unknown.
				waitClosed(p.outDone, exitedOutputWait)
			}
		}
		// Every child is stopped, so each watch is ending: no sidecar
		// write outlives the session.
		watched := make(chan struct{})
		go func() {
			b.watchers.Wait()
			close(watched)
		}()
		if !waitClosed(watched, gateStopWait) {
			fmt.Fprintf(b.warn(), "chat: a claude.ai connector watch did not stop within %v\n", gateStopWait)
		}
		b.gate.shutdown()
	})
	return nil
}

func (b *claudeBackend) stopProc(p *claudeProc) {
	p.stopOnce.Do(func() { close(p.stop) })
	p.closeStdin()
	if !b.waitGrace(p.exited) {
		signalGroup(p, syscall.SIGTERM)
		if !b.waitGrace(p.exited) {
			killGroup(p)
			<-p.exited
		}
	}
	sweep(p)
}

// waitGrace waits one CloseGrace step for ch; false when the step ran out.
func (b *claudeBackend) waitGrace(ch <-chan struct{}) bool {
	after := time.After
	if b.graceAfter != nil {
		after = b.graceAfter
	}
	select {
	case <-ch:
		return true
	case <-after(b.opts.CloseGrace):
		return false
	}
}

// signalGroup signals the child and everything in its process group; a
// test's constructed proc has no child and is never signalled.
func signalGroup(p *claudeProc, sig syscall.Signal) {
	if p.child != nil {
		p.child.signal(sig)
	}
}

// killGroup SIGKILLs the child and everything in its process group.
func killGroup(p *claudeProc) { signalGroup(p, syscall.SIGKILL) }

// sweep terminates what is left of the child's process group (the MCP
// servers claude spawned) once claude itself is gone.
func sweep(p *claudeProc) { signalGroup(p, syscall.SIGTERM) }

func waitClosed(ch <-chan struct{}, d time.Duration) bool {
	select {
	case <-ch:
		return true
	case <-time.After(d):
		return false
	}
}

func drain(ch chan Event) {
	for {
		select {
		case <-ch:
		default:
			return
		}
	}
}

// drainPending feeds every buffered event to handle until one ends the turn
// (done=true) or the buffer is empty (done=false).
func drainPending(ch chan Event, handle func(Event) (outcome, bool)) (outcome, bool) {
	for {
		select {
		case e := <-ch:
			if o, done := handle(e); done {
				return o, true
			}
		default:
			return outcome{}, false
		}
	}
}

// boundedBuffer keeps the first limit bytes written to it (stderr capture).
type boundedBuffer struct {
	mu    sync.Mutex
	buf   []byte
	limit int
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if room := b.limit - len(b.buf); room > 0 {
		if len(p) > room {
			b.buf = append(b.buf, p[:room]...)
		} else {
			b.buf = append(b.buf, p...)
		}
	}
	return len(p), nil
}

func (b *boundedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}
