package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"watchtower/internal/fsutil"
	"watchtower/internal/logredact"
	"watchtower/internal/providers"
	"watchtower/internal/streamline"
)

// streamDrainGrace bounds how long a stream-json child may keep its output
// open after its result event and the end of its input; a var for tests.
var streamDrainGrace = 5 * time.Second

// errOversizedProtocolLine ends a gated stream-json run whose reader
// skipped a line over its limit that may carry the protocol (a control
// request, a result): the child would wait for an answer nobody sends, so
// it is cancelled instead (the warm reader's rule, internal/chat).
var errOversizedProtocolLine = errors.New("a claude protocol line over the reader's limit")

// skippableStreamLine matches the start of a line a gated run may skip: a
// message or stream event (a huge tool result or its echo). Any other
// line — a result, a control request, one whose type does not lead — ends
// the run (errOversizedProtocolLine).
var skippableStreamLine = regexp.MustCompile(`^\s*\{\s*"type"\s*:\s*"(?:user|assistant|stream_event)"`)

// cancelOnProtocolSkip has lines cancel the run (cancel) when it skips a
// line that may carry the protocol; the returned flag reports it.
func cancelOnProtocolSkip(lines *streamline.Reader, cancel func()) *atomic.Bool {
	lost := &atomic.Bool{}
	lines.OnSkip(func(head []byte) {
		if !skippableStreamLine.Match(head) && !lost.Swap(true) {
			cancel()
		}
	})
	return lost
}

// StreamJSONHooks drive a stream-json run (SetStreamJSONInput). The caller
// owns the protocol answers, so this package needs no chat or connector code.
type StreamJSONHooks struct {
	// ExtraAllowed are appended to --allowedTools (e.g. the Slack connector's
	// read tools as mcp__claude_ai_Slack__<name>).
	ExtraAllowed []string
	// ExtraDisallowed are appended to --disallowedTools.
	ExtraDisallowed []string
	// WaitReady runs once the child started, before the user message is
	// sent: lines is the child's stdout (closed when it ends), write sends
	// one line to its stdin. An error ends the run with it. nil = none.
	WaitReady func(ctx context.Context, lines <-chan string, write func(string) error) error
	// OnControl answers one control_request line with the line to write
	// back ("" = no answer). Every tool not in --allowedTools reaches it as
	// a can_use_tool request (--permission-prompt-tool stdio), so it must
	// deny what it does not know. nil = every request is left unanswered,
	// which the CLI never gets past: set it.
	OnControl func(line string) string
	// OnToolResult observes each finished tool call: its name as the model
	// called it, whether it failed, and its result text. nil = none.
	OnToolResult func(name string, isError bool, text string)
	// Gate, when set, is a chat run's permission gate (#2595) and takes
	// every control line in place of OnControl: it answers through write
	// itself, now or — after the owner's Allow — later, from its own
	// goroutine. It hears each tool result by id and the child's end. A run
	// with a gate keeps --strict-mcp-config (only Watchtower's servers load)
	// and, with the chat built-ins on (ChatBuiltinsOn), sees the chat set
	// (ChatBuiltinTools). Query and QuerySync both drive it.
	Gate StreamGate
	// Wrap turns the CLI and its argv into the program to start: the file
	// sandbox the claude.ai connectors' children run in (CHAT-05,
	// chat.ChildSandbox.Command). Required: nil = the run is refused and no
	// child starts.
	Wrap func(bin string, args []string) (string, []string)
}

// StreamGate answers one stream-json child's permission requests
// (StreamJSONHooks.Gate; chat.StreamGate).
type StreamGate interface {
	// Control gets every control line of the child (control_request,
	// control_cancel_request); write sends one line to its stdin and fails
	// once the input is closed.
	Control(line string, write func(string) error)
	// ToolResult reports one finished tool call by its tool_use id.
	ToolResult(toolUseID string, isError bool, text string)
	// Ended runs once the child is gone (reaped), however the run ended.
	Ended()
}

// chatGated reports whether the run is a gated chat run with the chat
// built-ins on: the chat set, its deny list and its pre-allowed names.
func (c *Client) chatGated() bool {
	return c.streamJSON && c.streamHooks.Gate != nil && ChatBuiltinsOn() && !c.browser && !c.browserProbe
}

// ErrStreamJSONNoSandbox refuses a stream-json run without its file sandbox
// (StreamJSONHooks.Wrap).
var ErrStreamJSONNoSandbox = errors.New("the claude.ai connectors run only inside the file sandbox, and none is set")

// SetStreamJSONInput turns the stream-json input mode on for QuerySync and
// Query (an automation agent() child with slack:live, #1709; a chat run
// with its permission gate, #2595): the CLI starts with --input-format
// stream-json --output-format stream-json --verbose --permission-prompt-tool
// stdio — without --strict-mcp-config unless the hooks carry a Gate, so the
// account's claude.ai connectors load for a Live run; the hooks
// (SetStreamJSONHooks) wait for the connector and answer every permission
// prompt. Off (the default) keeps every argv byte-for-byte as before.
func (c *Client) SetStreamJSONInput(on bool) { c.streamJSON = on }

// SetStreamJSONHooks sets the stream-json run's hooks (SetStreamJSONInput).
func (c *Client) SetStreamJSONHooks(h StreamJSONHooks) { c.streamHooks = h }

// withStreamTools appends extra to a comma-separated tool list in
// stream-json mode only.
func (c *Client) withStreamTools(list string, extra []string) string {
	if !c.streamJSON || len(extra) == 0 {
		return list
	}
	if list == "" {
		return strings.Join(extra, ",")
	}
	return list + "," + strings.Join(extra, ",")
}

// streamJSONArgs turns the batch argv into the stream-json one: the
// stream-json input and the permission prompts on stdio, and no
// --strict-mcp-config (the claude.ai connectors load) unless the run is a
// chat run with its gate (only Watchtower's servers). --output-format
// stream-json and --verbose come from the caller's output format.
func (c *Client) streamJSONArgs(args []string) []string {
	if c.streamHooks.Gate == nil {
		args = slices.DeleteFunc(args, func(a string) bool { return a == "--strict-mcp-config" })
	}
	return append(args, "--input-format", "stream-json", "--permission-prompt-tool", "stdio")
}

// streamInput is a stream-json child's stdin: one line per write,
// serialised, and refused once closed (the run's result came, or it ended).
type streamInput struct {
	mu     sync.Mutex // one line at a time
	w      io.WriteCloser
	closed atomic.Bool
	once   sync.Once
}

func newStreamInput(cmd *exec.Cmd) (*streamInput, error) {
	w, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("creating stdin pipe: %w", err)
	}
	return &streamInput{w: w}, nil
}

// write sends one line (its newline added).
func (in *streamInput) write(line string) error {
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.closed.Load() {
		return errors.New("claude input is closed")
	}
	_, err := io.WriteString(in.w, line+"\n")
	return err
}

// close ends the input once; nil (a run without stream-json input) is a
// no-op. It never waits for a write: a write blocked on a child that
// stopped reading its input is interrupted (the pipe's close fails it).
func (in *streamInput) close() {
	if in == nil {
		return
	}
	in.once.Do(func() {
		in.closed.Store(true)
		_ = in.w.Close()
	})
}

// queryProgram is the program a run starts for args: the CLI itself, or
// the CLI inside its file sandbox — on a stream-json run
// (StreamJSONHooks.Wrap, required there: none refuses the run), or on
// another run given one (SetChildWrap).
func (c *Client) queryProgram(args []string) (string, []string, error) {
	wrap := c.wrap
	if c.streamJSON {
		if c.streamHooks.Wrap == nil {
			return "", nil, ErrStreamJSONNoSandbox
		}
		wrap = c.streamHooks.Wrap
	}
	if wrap == nil {
		return c.claudeCmd, args, nil
	}
	// Resolved first: under the sandbox the program started is its wrapper,
	// so a missing CLI would not fail the start.
	bin, err := exec.LookPath(c.claudeCmd)
	if err != nil {
		return "", nil, classifyError(err, "")
	}
	name, argv := wrap(bin, args)
	return name, argv, nil
}

// streamControl is Query's half of the stream-json protocol for one decoded
// line: a control line goes to the gate (or OnControl's answer is written)
// and is consumed (true); a tool result is reported to the gate and the
// line is read on as usual (false).
func (c *Client) streamControl(ev *streamEvent, line string, in *streamInput) bool {
	h := c.streamHooks
	switch ev.Type {
	case "control_request", "control_cancel_request":
		switch {
		case h.Gate != nil:
			h.Gate.Control(line, in.write)
		case ev.Type == "control_request" && h.OnControl != nil:
			if reply := h.OnControl(line); reply != "" {
				_ = in.write(reply)
			}
		}
		return true
	case "user":
		if h.Gate != nil && ev.Message != nil {
			for _, b := range ev.Message.Content {
				if b.Type == "tool_result" {
					h.Gate.ToolResult(b.ToolUseID, b.IsError, ToolResultText(b.Content))
				}
			}
		}
	}
	return false
}

// streamUserLine is one user message in the stream-json input protocol:
// the file content blocks (SetUserBlocks), then the text.
func streamUserLine(text string, blocks ...json.RawMessage) string {
	content := make([]any, 0, len(blocks)+1)
	for _, b := range blocks {
		content = append(content, b)
	}
	content = append(content, map[string]string{"type": "text", "text": text})
	b, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": content}})
	return string(b)
}

// SetUserBlocks hands the next Query, and only it, the user message's file
// content blocks (an attachment's image/document/text blocks, as the chat
// builds them): the message then goes as one stream-json input line, the
// blocks before the text. The prompt and the files travel on stdin, never
// on argv (CHAT-04).
func (c *Client) SetUserBlocks(blocks []json.RawMessage) { c.userBlocks = blocks }

// queryStreamJSON is QuerySync in stream-json mode: start the child, let
// WaitReady settle the connectors, send the message, answer control
// requests through OnControl until the result event, then end the input.
func (c *Client) queryStreamJSON(ctx context.Context, systemPrompt, userMessage string) (text string, _ *Usage, err error) {
	h := c.streamHooks
	if h.Wrap == nil {
		return "", nil, ErrStreamJSONNoSandbox
	}
	// Resolved first: under the sandbox the program started is its wrapper,
	// so a missing CLI would not fail the start.
	bin, err := exec.LookPath(c.claudeCmd)
	if err != nil {
		return "", nil, classifyError(err, "")
	}
	args, _, payloads := c.buildArgs(systemPrompt, userMessage, "stream-json")
	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()
	name, argv := h.Wrap(bin, args)
	cmd := exec.CommandContext(runCtx, name, argv...)
	_, closePayloads, err := fsutil.AttachPayloads(cmd, payloads...)
	if err != nil {
		return "", nil, err
	}
	defer closePayloads()
	reap := ConfigureChild(cmd)
	defer reap()
	cmd.Dir = c.workDir()
	cmd.Env = c.childEnviron()
	in, err := newStreamInput(cmd)
	if err != nil {
		return "", nil, err
	}
	if h.Gate != nil {
		// Every return after the start follows the child's Wait.
		defer h.Gate.Ended()
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", nil, fmt.Errorf("creating stdout pipe: %w", err)
	}
	var stderrBuf strings.Builder
	cmd.Stderr = &limitedWriter{w: &stderrBuf, limit: 64 * 1024}

	start := time.Now()
	var result *cliResponse
	defer func() {
		var u *resultUsage
		if result != nil {
			u = &result.resultUsage
		}
		recordClaude(ctx, c.model, u, cmd.Process != nil, start, err, systemPrompt+userMessage, text)
	}()
	if err := cmd.Start(); err != nil {
		return "", nil, classifyError(err, "")
	}
	closePayloads()

	lines := make(chan string)
	done := make(chan struct{})
	reader := streamline.NewWithLimit(stdout, maxStreamLine)
	var protocolLost *atomic.Bool
	if h.Gate != nil {
		protocolLost = cancelOnProtocolSkip(reader, cancelRun)
	}
	var readWG sync.WaitGroup
	readWG.Add(1)
	go func() {
		defer readWG.Done()
		defer close(lines)
		for {
			line, err := reader.Next()
			// Nothing after a lost protocol line is forwarded: a result
			// read past it must not end the run as a success.
			if err != nil || (protocolLost != nil && protocolLost.Load()) {
				return
			}
			if len(line) == 0 {
				continue
			}
			select {
			case lines <- string(line):
			case <-done:
				return
			}
		}
	}()
	write, closeInput := in.write, in.close
	// stop ends the child and reaps the reader before returning.
	stop := func() {
		closeInput()
		cancelRun()
		close(done)
		_ = cmd.Wait()
		readWG.Wait()
	}

	if h.WaitReady != nil {
		if werr := h.WaitReady(runCtx, lines, write); werr != nil {
			stop()
			return "", nil, werr
		}
	}
	if werr := write(streamUserLine(userMessage)); werr != nil {
		stop()
		return "", nil, classifyError(werr, stderrBuf.String())
	}

	names := map[string]string{} // tool_use id → name
	for result == nil {
		var line string
		var ok bool
		select {
		case <-ctx.Done():
			stop()
			return "", nil, ctx.Err()
		case line, ok = <-lines:
		}
		if !ok {
			break
		}
		result = c.handleStreamLine(line, names, write)
	}
	closeInput()
	// Drain to EOF so Wait never races the reader; a child that does not
	// end within streamDrainGrace of its result is cancelled (its group
	// interrupted, then killed), which ends the output.
	grace := time.NewTimer(streamDrainGrace)
	for open := true; open; {
		select {
		case _, open = <-lines:
		case <-grace.C:
			cancelRun()
		}
	}
	grace.Stop()
	close(done)
	waitErr := cmd.Wait()
	readWG.Wait()

	switch {
	case protocolLost != nil && protocolLost.Load() && result == nil:
		// A result handled before the loss stands; none after it is read.
		return "", nil, errOversizedProtocolLine
	case result != nil && result.IsError:
		return "", nil, providers.ClaudeResultFailure(result.Type, result.Subtype, result.IsError, result.Error, result.Result, result.limit,
			withCause(logredact.Errorf("claude returned error (subtype=%s): %s", result.Subtype, envelopeMessage(result.Result)), waitErr))
	case waitErr != nil && result == nil:
		return "", nil, classifyError(waitErr, stderrBuf.String())
	case result == nil:
		return "", nil, noResultFailure(errNoResultEvent, stderrBuf.String())
	}
	return strings.TrimRight(result.Result, "\n"), &Usage{Tokens: result.tokens()}, nil
}

// handleStreamLine answers a control request, reports finished tool calls
// and returns the result event when line is one.
func (c *Client) handleStreamLine(line string, names map[string]string, write func(string) error) *cliResponse {
	h := c.streamHooks
	var ev streamEvent
	if json.Unmarshal([]byte(line), &ev) != nil {
		return nil
	}
	switch ev.Type {
	case "control_request", "control_cancel_request":
		if h.Gate != nil {
			h.Gate.Control(line, write)
			return nil
		}
		if ev.Type == "control_request" && h.OnControl != nil {
			if reply := h.OnControl(line); reply != "" {
				_ = write(reply)
			}
		}
	case "assistant", "user":
		if ev.Message == nil {
			return nil
		}
		for _, b := range ev.Message.Content {
			switch b.Type {
			case "tool_use":
				names[b.ID] = b.Name
			case "tool_result":
				if h.OnToolResult != nil {
					h.OnToolResult(names[b.ToolUseID], b.IsError, ToolResultText(b.Content))
				}
				if h.Gate != nil {
					h.Gate.ToolResult(b.ToolUseID, b.IsError, ToolResultText(b.Content))
				}
				delete(names, b.ToolUseID)
			}
		}
	case "result":
		var resp cliResponse
		if json.Unmarshal([]byte(line), &resp) != nil {
			return nil
		}
		resp.limit = providers.ClaudeResultLimit([]byte(line))
		return &resp
	}
	return nil
}
