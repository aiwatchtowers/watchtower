// Package ollama implements ai.Provider and digest.Generator using the Ollama
// OpenAI-compatible API (http://localhost:11434/v1/chat/completions).
package ollama

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"

	"watchtower/internal/ai"
	"watchtower/internal/harness/localserver"
	"watchtower/internal/llmusage"
	"watchtower/internal/logredact"
	"watchtower/internal/providers"
)

// DefaultBaseURL is the default Ollama API endpoint. Kept in sync with
// config.DefaultOllamaURL (config cannot be imported here without widening
// this package's dependency surface).
const DefaultBaseURL = localserver.DefaultBaseURL

// Client implements ai.Provider by calling the Ollama OpenAI-compatible API.
type Client struct {
	model   string
	baseURL string
	http    *http.Client

	chatEvents bool // send the turn's usage as a final chunk (EmitToolEvents)
}

// EmitToolEvents switches on the protocol-v2 chat events Query can send.
// Plain ollama runs no tools, so the only one is the turn's usage: one
// ai.StreamChunk{Usage} after the text, when the server reported usage. Off
// by default: a v1 consumer reads every chunk as text.
func (c *Client) EmitToolEvents() { c.chatEvents = true }

// NewClient creates a new Ollama AI client.
// baseURL is the Ollama server address (e.g. "http://localhost:11434"); pass "" for default.
func NewClient(model, baseURL string) *Client {
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	return &Client{
		model:   model,
		baseURL: strings.TrimRight(baseURL, "/"),
		http:    NewHTTPClient(),
	}
}

// chatRequest is the OpenAI-compatible chat completion request body.
type chatRequest struct {
	Model         string         `json:"model"`
	Messages      []chatMessage  `json:"messages"`
	Stream        bool           `json:"stream"`
	StreamOptions *streamOptions `json:"stream_options,omitempty"`

	// Set from CallOptions only; without them the body stays as it was.
	ResponseFormat  *responseFormat `json:"response_format,omitempty"`
	ReasoningEffort string          `json:"reasoning_effort,omitempty"`
}

// responseFormat asks the server to hold the reply to a JSON schema.
type responseFormat struct {
	Type       string      `json:"type"`
	JSONSchema replySchema `json:"json_schema"`
}

type replySchema struct {
	Name   string             `json:"name"`
	Strict bool               `json:"strict"`
	Schema *jsonschema.Schema `json:"schema"`
}

// streamOptions asks a streaming server for a final chunk with the call's
// usage (OpenAI's stream_options.include_usage, honoured by Ollama's
// OpenAI-compatible endpoint); a server that ignores it reports none.
type streamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

// recordOllamaCall records one chat-completions call in the LLM ledger: the
// response's usage, or — when the server sent none — length/4 estimates of
// prompt and output.
func recordOllamaCall(ctx context.Context, model string, start time.Time, u *chatUsage, prompt, output string, ok bool) {
	c := llmusage.Call{Provider: "ollama", Model: model, DurationMS: time.Since(start).Milliseconds(), OK: ok}
	if u != nil && (u.PromptTokens > 0 || u.CompletionTokens > 0) {
		c.Tokens = u.tokens()
	} else {
		c.Input, c.Output, c.Estimated = llmusage.EstimateTokens(prompt), llmusage.EstimateTokens(output), true
	}
	llmusage.Record(ctx, c)
}

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// chatResponse is the non-streaming response from the chat completions API,
// and also the shape of one SSE data line in the streaming path. A failure
// after the initial 200 (model OOM, context overflow while generating) is
// reported this way rather than as an HTTP status — an OpenAI-compatible
// server (Ollama/vLLM/LM Studio) sends it as an "error" object with zero
// choices instead of tearing down the connection. Object/Message additionally
// catch vLLM's legacy top-level error shape, {"object":"error","message":
// "..."} — no nested "error" key at all — alongside the standard one; see
// asError.
type chatResponse struct {
	Choices []chatChoice `json:"choices"`
	Usage   *chatUsage   `json:"usage,omitempty"`
	Error   *chatError   `json:"error,omitempty"`
	Object  string       `json:"object,omitempty"`
	Message string       `json:"message,omitempty"`
}

// asError normalizes both inline-error shapes an OpenAI-compatible server
// can send into one chatError: the standard {"error":{"message":...}}
// object, and vLLM's legacy top-level {"object":"error","message":"..."}
// shape. Returns nil when neither is present.
func (r *chatResponse) asError() *chatError {
	if r.Error != nil {
		return r.Error
	}
	if r.Object == "error" && strings.TrimSpace(r.Message) != "" {
		return &chatError{Message: r.Message}
	}
	return nil
}

type chatChoice struct {
	Message      chatMessage `json:"message"`
	Delta        chatMessage `json:"delta"`
	FinishReason string      `json:"finish_reason"`
}

type chatUsage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

// tokens is the usage as a block. prompt_tokens has no cache split, so it
// is all fresh input.
func (u *chatUsage) tokens() llmusage.Tokens {
	return llmusage.Tokens{Input: int64(u.PromptTokens), Output: int64(u.CompletionTokens)}
}

// chatError is the OpenAI-compatible inline error object. Deliberately no
// "code" field: vLLM and llama.cpp send it as a JSON number ("code":400),
// and formatChatError never reads it anyway — a string-typed field here
// would fail json.Unmarshal on the WHOLE chunk on those servers, which is
// exactly the silent-failure shape this type exists to catch (an unmarshal
// error on the SSE data line makes streamSSE `continue` right past the
// error line, same as having no Error field at all).
type chatError struct {
	Message string `json:"message"`
	Type    string `json:"type,omitempty"`
}

// formatChatError renders a chatError as the owner reads it: bounded,
// rune-safe, never empty (providers.ServerErrorText, shared with runtime B).
func formatChatError(e *chatError) string { return providers.ServerErrorText(e.Message, e.Type) }

// buildMessages creates the message array from system prompt and user message.
func buildMessages(systemPrompt, userMessage string) []chatMessage {
	var msgs []chatMessage
	if systemPrompt != "" {
		msgs = append(msgs, chatMessage{Role: "system", Content: systemPrompt})
	}
	msgs = append(msgs, chatMessage{Role: "user", Content: userMessage})
	return msgs
}

// Query sends a streaming request and returns channels for text chunks, errors,
// and session ID (always empty for Ollama — no session support).
func (c *Client) Query(ctx context.Context, systemPrompt, userMessage, _ string) (<-chan ai.StreamChunk, <-chan error, <-chan string) {
	textCh := make(chan ai.StreamChunk, 64)
	errCh := make(chan error, 1)
	sidCh := make(chan string, 1)

	go func() {
		defer close(textCh)
		defer close(errCh)
		defer close(sidCh)

		body, err := json.Marshal(chatRequest{
			Model:         c.model,
			Messages:      buildMessages(systemPrompt, userMessage),
			Stream:        true,
			StreamOptions: &streamOptions{IncludeUsage: true},
		})
		if err != nil {
			errCh <- providers.WithFailure("ollama", providers.Unknown, fmt.Errorf("marshaling request: %w", err))
			return
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/v1/chat/completions", bytes.NewReader(body))
		if err != nil {
			errCh <- providers.WithFailure("ollama", providers.Unknown, fmt.Errorf("creating request: %w", err))
			return
		}
		req.Header.Set("Content-Type", "application/json")

		start := time.Now()
		resp, err := Do(c.http, req)
		if err != nil {
			recordOllamaCall(ctx, c.model, start, nil, systemPrompt+userMessage, "", false)
			errCh <- providers.OllamaRequestFailure(fmt.Errorf("ollama request failed: %w", err))
			return
		}
		defer resp.Body.Close()

		if resp.StatusCode != http.StatusOK {
			recordOllamaCall(ctx, c.model, start, nil, systemPrompt+userMessage, "", false)
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
			errCh <- statusFailure(resp.StatusCode, b)
			return
		}

		usage, text, ok := streamSSE(ctx, resp.Body, textCh, errCh)
		recordOllamaCall(ctx, c.model, start, usage, systemPrompt+userMessage, text, ok)
		if ok && c.chatEvents && usage != nil {
			// The answer is complete: a stop now drops the usage, nothing else.
			select {
			case textCh <- ai.StreamChunk{Usage: &ai.TurnUsage{Model: c.model, Tokens: usage.tokens()}}:
			case <-ctx.Done():
			}
		}
	}()

	return textCh, errCh, sidCh
}

// streamSSE reads an SSE chat-completions stream and forwards each delta's
// text to textCh until "[DONE]", the stream ends, or ctx is cancelled. Ollama's
// chat surface has no tools, so it never emits a tool-boundary chunk.
//
// A failure reported mid-stream — an inline "error" object, or the
// connection closing before either "[DONE]" or a chunk carrying
// finish_reason — is surfaced as an error rather than silently treated as a
// clean, if short, end of stream: both would otherwise unmarshal to zero
// choices and fall through to a normal return, leaving the caller with an
// empty or truncated answer indistinguishable from a real (if terse) reply.
//
// It returns the usage of the chunk that carried one (the final chunk under
// stream_options.include_usage; nil when the server sent none), the streamed
// text, and whether the stream completed without an error on errCh.
func streamSSE(ctx context.Context, body io.Reader, textCh chan<- ai.StreamChunk, errCh chan<- error) (usage *chatUsage, text string, ok bool) {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	sawTerminal := false
	var out strings.Builder

	for scanner.Scan() {
		// SSE format: "data: {...}" or "data: [DONE]"
		data, isData := strings.CutPrefix(scanner.Text(), "data: ")
		if !isData {
			continue
		}
		if data == "[DONE]" {
			return usage, out.String(), true
		}

		var chunk chatResponse
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			continue
		}
		if errObj := chunk.asError(); errObj != nil {
			msg := formatChatError(errObj)
			errCh <- providers.OllamaFailure(0, msg, fmt.Errorf("ollama stream error: %s", msg))
			return usage, out.String(), false
		}
		if chunk.Usage != nil {
			usage = chunk.Usage
		}
		if len(chunk.Choices) == 0 {
			continue
		}
		if chunk.Choices[0].FinishReason != "" {
			sawTerminal = true
		}
		if chunk.Choices[0].Delta.Content == "" {
			continue
		}
		out.WriteString(chunk.Choices[0].Delta.Content)
		select {
		case textCh <- ai.StreamChunk{Text: chunk.Choices[0].Delta.Content}:
		case <-ctx.Done():
			errCh <- providers.OllamaRequestFailure(ctx.Err())
			return usage, out.String(), false
		}
	}

	if err := scanner.Err(); err != nil {
		errCh <- providers.OllamaRequestFailure(fmt.Errorf("reading ollama stream: %w", err))
		return usage, out.String(), false
	}

	// The scanner ended (EOF) with no [DONE] and no chunk ever carrying a
	// finish_reason: the connection closed early (server crash/restart) —
	// scanner.Err() is nil for a clean EOF, so this is the only signal left
	// that the stream was cut short rather than completed.
	if !sawTerminal {
		errCh <- providers.WithFailure("ollama", providers.Transport,
			errors.New("ollama stream ended without [DONE] or a finish_reason (connection closed early)"))
		return usage, out.String(), false
	}
	return usage, out.String(), true
}

// QuerySync sends a non-streaming request and returns the full response.
func (c *Client) QuerySync(ctx context.Context, systemPrompt, userMessage, _ string) (string, *ai.Usage, error) {
	body, err := json.Marshal(chatRequest{
		Model:    c.model,
		Messages: buildMessages(systemPrompt, userMessage),
		Stream:   false,
	})
	if err != nil {
		return "", nil, providers.WithFailure("ollama", providers.Unknown, fmt.Errorf("marshaling request: %w", err))
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/v1/chat/completions", bytes.NewReader(body))
	if err != nil {
		return "", nil, providers.WithFailure("ollama", providers.Unknown, fmt.Errorf("creating request: %w", err))
	}
	req.Header.Set("Content-Type", "application/json")

	// One ledger row per request, recorded on every return below.
	start := time.Now()
	var result chatResponse
	var text string
	ok := false
	defer func() {
		recordOllamaCall(ctx, c.model, start, result.Usage, systemPrompt+userMessage, text, ok)
	}()

	resp, err := Do(c.http, req)
	if err != nil {
		return "", nil, providers.OllamaRequestFailure(fmt.Errorf("ollama request failed: %w", err))
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return "", nil, statusFailure(resp.StatusCode, b)
	}

	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return "", nil, providers.OllamaRequestFailure(fmt.Errorf("decoding ollama response: %w", err))
	}

	// A 200 response can still carry an inline error object with zero
	// choices (the same shape streamSSE now checks, either error envelope) —
	// report it directly instead of the generic "no choices" below, which
	// would otherwise hide the real reason.
	if errObj := result.asError(); errObj != nil {
		return "", nil, inlineFailure(errObj)
	}

	if len(result.Choices) == 0 {
		return "", nil, providers.WithFailure("ollama", providers.InvalidOutput, errors.New("ollama returned no choices"))
	}

	text = strings.TrimRight(result.Choices[0].Message.Content, "\n")
	ok = true

	var usage *ai.Usage
	if result.Usage != nil {
		usage = &ai.Usage{Tokens: result.Usage.tokens()}
	}

	return text, usage, nil
}

// statusFailure is the typed failure of a non-200 answer: the status and
// the first KiB of the body, which the owner reads in full (logredact.Full)
// and every log sees fingerprinted.
func statusFailure(status int, body []byte) error {
	return providers.OllamaFailure(status, string(body),
		logredact.Errorf("ollama returned HTTP %d: %s", status, logredact.Text(body)))
}

// inlineFailure is the typed failure of an error object a 200 answer carried.
func inlineFailure(e *chatError) error {
	msg := formatChatError(e)
	return providers.OllamaFailure(0, msg, fmt.Errorf("ollama returned an error: %s", msg))
}
