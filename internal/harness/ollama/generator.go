package ollama

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"watchtower/internal/digest"
	"watchtower/internal/harness/localserver"
	"watchtower/internal/providers"
)

// applyOptions adds a call's options to its request.
func applyOptions(o localserver.CallOptions, r *chatRequest) {
	r.ReasoningEffort = o.Reasoning
	if o.Schema != nil {
		r.ResponseFormat = &responseFormat{
			Type:       "json_schema",
			JSONSchema: replySchema{Name: "reply", Strict: true, Schema: o.Schema},
		}
	}
}

// Generator implements digest.Generator using the Ollama OpenAI-compatible API.
type Generator struct {
	modelLight  string
	modelStrong string
	baseURL     string
	http        *http.Client
}

// NewGenerator creates a digest generator backed by an OpenAI-compatible
// server. modelLight/modelStrong are the per-tier models (see
// digest.TierForSource); baseURL is the server address, "" for the default.
func NewGenerator(modelLight, modelStrong, baseURL string) *Generator {
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	return &Generator{
		modelLight:  modelLight,
		modelStrong: modelStrong,
		baseURL:     strings.TrimRight(baseURL, "/"),
		http:        NewHTTPClient(),
	}
}

// Generate calls the server and returns the response text, token usage, and
// an empty session ID (no session concept in the chat completions API).
func (g *Generator) Generate(ctx context.Context, systemPrompt, userMessage, _ string) (string, *digest.Usage, string, error) {
	model := g.modelStrong
	if s, ok := digest.SourceFromContext(ctx); ok && digest.TierForSource(s) == digest.TierLight {
		model = g.modelLight
	}

	chat := chatRequest{
		Model:    model,
		Messages: buildMessages(systemPrompt, userMessage),
		Stream:   false,
	}
	options, hasOptions := localserver.CallOptionsOf(ctx)
	applyOptions(options, &chat)
	body, err := json.Marshal(chat)
	if err != nil {
		return "", nil, "", providers.WithFailure("ollama", providers.Unknown, fmt.Errorf("marshaling request: %w", err))
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.baseURL+"/v1/chat/completions", bytes.NewReader(body))
	if err != nil {
		return "", nil, "", providers.WithFailure("ollama", providers.Unknown, fmt.Errorf("creating request: %w", err))
	}
	req.Header.Set("Content-Type", "application/json")

	// One ledger row per request, recorded on every return below: the
	// response's usage, estimated when absent.
	start := time.Now()
	var result chatResponse
	var text string
	ok := false
	defer func() {
		recordOllamaCall(ctx, model, start, result.Usage, systemPrompt+userMessage, text, ok)
	}()

	resp, err := Do(g.http, req)
	if err != nil {
		return "", nil, "", providers.OllamaRequestFailure(fmt.Errorf("ollama request failed: %w", err))
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return "", nil, "", statusFailure(resp.StatusCode, b)
	}

	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return "", nil, "", providers.OllamaRequestFailure(fmt.Errorf("decoding ollama response: %w", err))
	}

	// A 200 response can still carry an inline error object with zero choices
	// (the same shape client.go's streamSSE guards against,
	// either error envelope) — report it directly instead of the generic
	// "no choices" below, which would otherwise hide the real reason.
	if errObj := result.asError(); errObj != nil {
		return "", nil, "", inlineFailure(errObj)
	}

	if len(result.Choices) == 0 {
		return "", nil, "", providers.WithFailure("ollama", providers.InvalidOutput, errors.New("ollama returned no choices"))
	}

	text = strings.TrimSpace(result.Choices[0].Message.Content)
	// Before the empty check: reasoning can use up the limit and leave no text.
	if hasOptions && result.Choices[0].FinishReason == "length" {
		return "", nil, "", providers.WithFailure("ollama", providers.InvalidOutput, localserver.ErrCutReply)
	}
	if text == "" {
		return "", nil, "", providers.WithFailure("ollama", providers.InvalidOutput, errors.New("ollama returned empty result"))
	}
	ok = true

	var usage *digest.Usage
	if result.Usage != nil {
		usage = &digest.Usage{Model: model, Tokens: result.Usage.tokens()}
	}

	return text, usage, "", nil
}
