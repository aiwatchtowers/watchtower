// Package agentloop is runtime B: a Go-owned tool-calling loop for
// OpenAI-compatible HTTP providers (Ollama and any /v1/chat/completions server).
// It gives the ollama chat provider the same registry tools that claude/codex
// reach through the MCP subprocess, but in-process — no subprocess, no MCP.
//
// The registry stays the only authority. A write-tool call goes through
// Registry.Propose (never Execute): it records one agent_actions proposal row
// and hands the model a receipt, so AGENT-01 ("the model never writes") holds on
// this path exactly as it does through MCP. Read-tool calls go through
// Registry.CallRead with the loop's binding and touch no proposal row.
package agentloop

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"

	"watchtower/internal/ai"
	"watchtower/internal/aiconsent"
	"watchtower/internal/llmusage"
	"watchtower/internal/logredact"
	"watchtower/internal/ollama"
	"watchtower/internal/providers"
	"watchtower/internal/tools"
)

// defaultMaxIterations bounds the tool loop: a weak local model can call tools
// forever, so the loop always terminates, returning whatever text it has.
const defaultMaxIterations = 6

// registry is the subset of *tools.Registry the loop needs; an interface so the
// loop logic can be tested without a database.
type registry interface {
	ListFor(b tools.Binding) ([]*tools.Tool, error)
	Get(name string) (*tools.Tool, bool)
	Propose(ctx context.Context, name string, args json.RawMessage, b tools.Binding) (tools.Receipt, error)
	CallRead(ctx context.Context, name string, args json.RawMessage, b tools.Binding) (any, error)
}

// Client implements ai.Provider by running the tool loop against an
// OpenAI-compatible endpoint.
type Client struct {
	model   string
	baseURL string
	httpc   *http.Client
	reg     registry
	binding tools.Binding
	maxIter int
	opts    Options
	allowed map[string]bool // nil = every surface tool (Options.Tools nil)

	toolEvents bool // the protocol-v2 chat events: tool start/end chunks and the turn's usage (EmitToolEvents)

	hidden func() []string // the sources kept on this Mac (SetHiddenSources); nil = none

	extLoader   func() []ai.ExternalMCPServer // the Quick Connections of a turn (external.go); nil = none
	extListings map[string]externalListing    // tools/list per server, for the client's life
}

// EmitToolEvents switches on the protocol-v2 chat events: Query reports
// every tool call as a start and an end chunk (ai.StreamChunk.Tool) around
// its dispatch, so a chat can show the call as a step, and ends a turn with
// one ai.StreamChunk{Usage} when the server reported usage. Off by default:
// v1 consumers see only the boundary and the text, unchanged.
func (c *Client) EmitToolEvents() { c.toolEvents = true }

// SetHiddenSources tells the loop which sources are kept on this Mac, as
// tools.Registry.SetHiddenSources tells the registry; fn runs before every
// model request. While it names one, the loop checks that its model runs on
// this Mac and only then reads raw text (tools.Binding.LocalModel).
func (c *Client) SetHiddenSources(fn func() []string) { c.hidden = fn }

// Options restrict and meter a runtime-B loop (an automation's agent(),
// spec 2026-10-14-automations-design §6.5). The zero value is NewClient's
// unrestricted loop.
type Options struct {
	// Tools is the allowlist: only Tools ∩ List(surface) is offered, and a
	// call naming any other tool is refused before the registry sees it. nil
	// offers every surface tool.
	Tools []string
	// Gate runs before each offered tool call and returns the args to
	// dispatch; its error is fed back to the model as the call's result.
	Gate func(ctx context.Context, t *tools.Tool, args json.RawMessage) (json.RawMessage, error)
	// ResultCheck sees each successful tool result as encoded for the model;
	// its error replaces the result (fed back as the call's error).
	ResultCheck func(result []byte) error
	// MaxIterations caps the model calls; 0 = defaultMaxIterations.
	MaxIterations int
	// BeforeModelCall runs before every model call; its error stops the loop
	// and is returned.
	BeforeModelCall func() error
	// AfterModelCall receives each model response's token usage (0, 0 when
	// the server reports none).
	AfterModelCall func(inputTokens, outputTokens int)
	// RawInput are the sources whose raw text the user message may carry.
	// While one of them is kept on this Mac, no request goes to a model that
	// is not confirmed to run here.
	RawInput []string
	// OnRawRead learns, right before the read, which sources' raw text a tool
	// read as a model on this Mac can return: the answer may then quote it.
	OnRawRead func(sources []string)
}

// NewClient builds a runtime-B client. baseURL is the OpenAI-compatible server
// ("" for the Ollama default); reg is the tool registry; b carries the chat
// surface/conversation/turn a proposal is bound to.
func NewClient(model, baseURL string, reg *tools.Registry, b tools.Binding) *Client {
	return NewClientWithOptions(model, baseURL, reg, b, Options{})
}

// NewClientWithOptions is NewClient restricted and metered by opts.
func NewClientWithOptions(model, baseURL string, reg *tools.Registry, b tools.Binding, opts Options) *Client {
	if baseURL == "" {
		baseURL = ollama.DefaultBaseURL
	}
	c := &Client{
		model:   model,
		baseURL: strings.TrimRight(baseURL, "/"),
		httpc:   ollama.NewHTTPClient(),
		reg:     reg,
		binding: b,
		maxIter: defaultMaxIterations,
		opts:    opts,
	}
	if opts.MaxIterations > 0 {
		c.maxIter = opts.MaxIterations
	}
	if opts.Tools != nil {
		c.allowed = make(map[string]bool, len(opts.Tools))
		for _, name := range opts.Tools {
			c.allowed[name] = true
		}
	}
	return c
}

// Query runs the loop and streams the assistant turn. Each model message's
// text is sent as it arrives (text_stream=token: the request streams, and a
// server that answers with one JSON body has the message sent whole), before
// that message's tool steps. Each round that makes a tool call then emits an
// ai.StreamChunk{ToolBoundary: true} before the tools run, so a v1 consumer
// drops the pre-tool text and starts the visible answer fresh from what
// follows (ai.StreamChunk's contract). With the chat events on, nothing is
// dropped: a later message starts after a blank line, as on claude and
// codex, and the turn's summed usage follows the answer. Write proposals
// still surface through the Desktop's AgentActionFeed. An unadmitted
// background call while background AI is paused (aiconsent.Check) gets
// aiconsent.ErrPaused on errCh and reaches no model; so does QuerySync.
func (c *Client) Query(ctx context.Context, systemPrompt, userMessage, _ string) (<-chan ai.StreamChunk, <-chan error, <-chan string) {
	textCh := make(chan ai.StreamChunk, 8)
	errCh := make(chan error, 1)
	sidCh := make(chan string, 1)
	if err := aiconsent.Check(ctx); err != nil {
		errCh <- err
		close(textCh)
		close(errCh)
		close(sidCh)
		return textCh, errCh, sidCh
	}
	go func() {
		defer close(textCh)
		defer close(errCh)
		defer close(sidCh)
		// A consumer that stopped reading never parks the loop: a stop drops
		// the chunk, and the run then ends on the stopped context.
		emit := func(ch ai.StreamChunk) {
			select {
			case textCh <- ch:
			case <-ctx.Done():
			}
		}
		_, usage, err := c.run(ctx, systemPrompt, userMessage, emit)
		if c.toolEvents && usage != nil {
			// The calls made count on a failed turn too (a budget stop at the
			// cap); a stop now drops the usage, nothing else.
			select {
			case textCh <- ai.StreamChunk{Usage: &ai.TurnUsage{Model: c.model, Tokens: usage.Tokens}}:
			case <-ctx.Done():
			}
		}
		if err != nil {
			errCh <- err
		}
	}()
	return textCh, errCh, sidCh
}

// QuerySync runs the loop and returns the final answer (no streaming, so no
// boundary emission).
func (c *Client) QuerySync(ctx context.Context, systemPrompt, userMessage, _ string) (string, *ai.Usage, error) {
	if err := aiconsent.Check(ctx); err != nil {
		return "", nil, err
	}
	return c.run(ctx, systemPrompt, userMessage, nil)
}

// run is the tool loop. It calls the model, dispatches any tool calls against
// the registry, feeds the results back, and returns the first assistant turn
// that makes no tool call. It always terminates: past the iteration cap it
// fails with a budget failure (claude's error_max_turns: AUTO-08's turn
// cap, L13), the text already streamed staying shown. emit (nil for the
// sync path, which sends unstreamed requests) receives each message's text
// as it arrives, a ToolBoundary chunk before each tool round, and the tool
// events.
func (c *Client) run(ctx context.Context, systemPrompt, userMessage string, emit func(ai.StreamChunk)) (string, *ai.Usage, error) {
	out := &textOut{emit: emit, keep: c.toolEvents}
	ext := c.mountExternal(ctx)
	systemPrompt = ext.withUnavailableNote(ai.WithExternalDataRule(systemPrompt, ext.servers))
	msgs := make([]oaMessage, 0, 4)
	if systemPrompt != "" {
		msgs = append(msgs, oaMessage{Role: "system", Content: systemPrompt})
	}
	msgs = append(msgs, oaMessage{Role: "user", Content: userMessage})

	oaTools := append(c.buildTools(), ext.defs...)
	var usage *ai.Usage
	var lastContent string
	turn := localTurn{binding: c.binding, readRaw: ollama.HasCallOptions(ctx)}

	for i := 0; i < c.maxIter; i++ {
		out.startMessage()
		callCtx, err := c.beforeRequest(ctx, &turn)
		if err != nil {
			return "", usage, err
		}
		resp, err := c.meteredChat(callCtx, msgs, oaTools, out.onText())
		if err != nil {
			return "", usage, err
		}
		usage = addUsage(usage, resp.Usage)
		m := resp.Choices[0].Message
		if strings.TrimSpace(m.Content) != "" {
			lastContent = strings.TrimSpace(m.Content)
		}
		if len(m.ToolCalls) == 0 {
			if !out.shown {
				// Nothing on the consumer's screen: a message with no text
				// after a v1 boundary still answers with the last text.
				out.send(lastContent)
			}
			return lastContent, usage, nil
		}
		// This turn makes a tool call: signal the boundary so a v1 consumer
		// starts the visible answer fresh from what follows (ai.StreamChunk
		// contract); a v2 consumer keeps the text.
		out.boundary()
		msgs = append(msgs, m)
		for _, call := range m.ToolCalls {
			// A stop dispatches nothing more: a registry tool need not honour
			// a stopped context, and a write must never run after Stop.
			if err := ctx.Err(); err != nil {
				return "", usage, err
			}
			c.emitTool(emit, &ai.ToolEvent{ID: call.ID, Name: call.Function.Name, Args: json.RawMessage(call.Function.Arguments)})
			if err := ctx.Err(); err != nil {
				// The start's send may have been what the stop released.
				return "", usage, err
			}
			result := c.dispatch(ctx, call, ext, &turn)
			c.emitTool(emit, &ai.ToolEvent{ID: call.ID, Name: call.Function.Name, Done: true,
				OK: !strings.HasPrefix(result, `{"error":`), Result: result})
			msgs = append(msgs, oaMessage{
				Role:       "tool",
				ToolCallID: call.ID,
				Name:       call.Function.Name,
				Content:    result,
			})
		}
	}

	// The cap is reached only while the model still emits tool calls: the
	// run stops unfinished, as a claude run past --max-turns does.
	return "", usage, providers.WithFailure("ollama", providers.Budget, fmt.Errorf("stopped after %d model turns", c.maxIter))
}

// meteredChat is one model call between the BeforeModelCall and
// AfterModelCall hooks; a response with no choices is an error. The call's
// ledger row is written by chat, which sends it. A non-nil onText streams the
// request and receives the message's text as it arrives.
func (c *Client) meteredChat(ctx context.Context, msgs []oaMessage, oaTools []oaTool, onText func(string)) (*oaResponse, error) {
	if c.opts.BeforeModelCall != nil {
		if err := c.opts.BeforeModelCall(); err != nil {
			return nil, err
		}
	}
	resp, err := c.chat(ctx, msgs, oaTools, onText)
	if err != nil {
		return nil, err
	}
	if c.opts.AfterModelCall != nil {
		var in, out int
		if resp.Usage != nil {
			in, out = resp.Usage.PromptTokens, resp.Usage.CompletionTokens
		}
		c.opts.AfterModelCall(in, out)
	}
	if len(resp.Choices) == 0 {
		return nil, providers.WithFailure("ollama", providers.InvalidOutput, errors.New("model returned no choices"))
	}
	return resp, nil
}

// emitTool forwards a tool start/end chunk when tool events are on.
func (c *Client) emitTool(emit func(ai.StreamChunk), ev *ai.ToolEvent) {
	if emit != nil && c.toolEvents {
		emit(ai.StreamChunk{Tool: ev})
	}
}

// dispatch runs one tool call against the registry and returns the JSON string
// that becomes the tool-result message. A tool error is returned as an error
// JSON fed back to the model, never up the stack — one bad call must not kill
// the turn. A name in ext is a mounted Quick Connection tool (external.go).
func (c *Client) dispatch(ctx context.Context, call oaToolCall, ext mountedExternal, turn *localTurn) string {
	name := call.Function.Name
	// The allowlist is checked first: a tool outside it was never offered,
	// whatever the registry or the surface would say about it.
	if c.allowed != nil && !c.allowed[name] {
		return errJSON("tool " + name + " is not offered here")
	}
	if t, ok := ext.tools[name]; ok {
		return c.callExternal(ctx, t, json.RawMessage(call.Function.Arguments))
	}
	t, ok := c.reg.Get(name)
	if !ok {
		return errJSON("unknown tool " + name)
	}
	// A model may name a tool it was never offered on this surface (buildTools
	// advertises only List(surface)). Get is surface-blind, so enforce the same
	// boundary the MCP adapter gets for free by mounting only List(surface) —
	// without it a target-surface call could reach a main-only tool like
	// create_target (TGT-BRIEF-01 axis 3).
	if len(t.Surfaces) > 0 && !slices.Contains(t.Surfaces, c.binding.Surface) {
		return errJSON("tool " + name + " is not available on this surface")
	}
	// Pass the raw arguments through: Propose and CallRead both normalise an
	// empty body and reject invalid JSON with a model-facing message, so a
	// pre-coercion here would only hide that message from the model.
	args := json.RawMessage(call.Function.Arguments)
	if c.opts.Gate != nil {
		gated, err := c.opts.Gate(ctx, t, args)
		if err != nil {
			return errJSON(err.Error())
		}
		args = gated
	}
	var result any
	switch t.Access {
	case tools.AccessWrite:
		rc, err := c.reg.Propose(ctx, name, args, c.binding)
		if err != nil {
			return errJSON(err.Error())
		}
		result = rc
	default:
		turn.readRaw = turn.readRaw || turn.binding.LocalModel
		if turn.binding.LocalModel && c.opts.OnRawRead != nil {
			if raw := t.RawSourcesOf(args); len(raw) > 0 {
				c.opts.OnRawRead(raw)
			}
		}
		data, err := c.reg.CallRead(ctx, name, args, turn.binding)
		if err != nil {
			return errJSON(err.Error())
		}
		result = data
	}
	out := marshalResult(result)
	if c.opts.ResultCheck != nil {
		if err := c.opts.ResultCheck([]byte(out)); err != nil {
			return errJSON(err.Error())
		}
	}
	return out
}

// buildTools renders the tools the registry offers the loop's binding
// (ListFor, narrowed to Options.Tools when set) as OpenAI function
// definitions, each tool's declared InputSchema becoming the parameters
// schema.
func (c *Client) buildTools() []oaTool {
	list, err := c.reg.ListFor(c.binding)
	if err != nil {
		log.Printf("runtime B: %v; listing the tools as with no workbench, each call fails until it reads", err)
	}
	out := make([]oaTool, 0, len(list))
	for _, t := range list {
		if c.allowed != nil && !c.allowed[t.Name] {
			continue
		}
		var params json.RawMessage
		if t.InputSchema != nil {
			b, err := json.Marshal(t.InputSchema)
			if err != nil {
				// A schema that cannot render (practically impossible — Register
				// already Resolved it) would advertise the tool with no parameters,
				// inviting invented args. Skip it rather than offer it half-formed.
				continue
			}
			params = b
		}
		out = append(out, oaTool{Type: "function", Function: oaToolDef{
			Name: t.Name, Description: t.Description, Parameters: params,
		}})
	}
	return out
}

// chat makes one chat-completions request and records it in the LLM ledger
// on every return (recordModelCall); a response with no choices is recorded
// as failed. With onText nil the request is unstreamed. Otherwise it asks
// for a stream (with the usage chunk) and onText receives the message's text
// deltas; a server that answers with one JSON body anyway has its message's
// text passed whole.
func (c *Client) chat(ctx context.Context, msgs []oaMessage, oaTools []oaTool, onText func(string)) (*oaResponse, error) {
	r := oaRequest{Model: c.model, Messages: msgs, Tools: oaTools}
	if onText != nil {
		r.Stream, r.StreamOptions = true, &oaStreamOptions{IncludeUsage: true}
	}
	body, err := json.Marshal(r)
	if err != nil {
		return nil, fmt.Errorf("marshaling request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/v1/chat/completions", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("creating request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	start := time.Now()
	var out oaResponse
	ok := false
	defer func() { recordModelCall(ctx, c.model, start, msgs, &out, ok) }()

	resp, err := ollama.Do(c.httpc, req)
	if err != nil {
		return nil, providers.OllamaRequestFailure(fmt.Errorf("model request failed: %w", err))
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return nil, providers.OllamaFailure(resp.StatusCode, string(b),
			logredact.Errorf("model returned HTTP %d: %s", resp.StatusCode, logredact.Text(b)))
	}
	br := bufio.NewReader(resp.Body)
	if onText != nil && !jsonBody(br) {
		if err := readStream(ctx, br, &out, onText, toolNames(oaTools)); err != nil {
			return nil, err
		}
	} else {
		if err := json.NewDecoder(br).Decode(&out); err != nil {
			return nil, providers.OllamaRequestFailure(fmt.Errorf("decoding model response: %w", err))
		}
		if onText != nil && len(out.Choices) > 0 {
			onText(strings.TrimSpace(out.Choices[0].Message.Content))
		}
	}
	ok = len(out.Choices) > 0
	return &out, nil
}

// recordModelCall records one runtime-B model call in the LLM ledger
// (provider ollama — runtime B's only base URL is ai.ollama_url, N3 — and
// the request's model): the response's usage, or — when the
// server sent none — length/4 estimates of the request's messages and the
// response's first message.
func recordModelCall(ctx context.Context, model string, start time.Time, msgs []oaMessage, resp *oaResponse, ok bool) {
	c := llmusage.Call{Provider: "ollama", Model: model, DurationMS: time.Since(start).Milliseconds(), OK: ok}
	if u := resp.Usage; u != nil && (u.PromptTokens > 0 || u.CompletionTokens > 0) {
		c.Tokens = u.tokens()
	} else {
		var output string
		if len(resp.Choices) > 0 {
			output = messageText(resp.Choices[0].Message)
		}
		var prompt strings.Builder
		for _, m := range msgs {
			prompt.WriteString(messageText(m))
		}
		c.Input, c.Output, c.Estimated = llmusage.EstimateTokens(prompt.String()), llmusage.EstimateTokens(output), true
	}
	llmusage.Record(ctx, c)
}

// messageText is a message's content and tool-call arguments, the text the
// length/4 estimate counts.
func messageText(m oaMessage) string {
	s := m.Content
	for _, tc := range m.ToolCalls {
		s += tc.Function.Name + tc.Function.Arguments
	}
	return s
}

// toolNames is the set of the offered tools' names.
func toolNames(oaTools []oaTool) map[string]bool {
	names := make(map[string]bool, len(oaTools))
	for _, t := range oaTools {
		names[t.Function.Name] = true
	}
	return names
}

func errJSON(msg string) string {
	b, _ := json.Marshal(map[string]string{"error": msg})
	return string(b)
}

func marshalResult(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return errJSON("could not encode tool result")
	}
	return string(b)
}

func addUsage(acc *ai.Usage, u *oaUsage) *ai.Usage {
	if u == nil {
		return acc
	}
	if acc == nil {
		acc = &ai.Usage{}
	}
	acc.Add(u.tokens())
	return acc
}
