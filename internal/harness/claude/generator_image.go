package claude

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"watchtower/internal/digest"
	"watchtower/internal/fsutil"
	"watchtower/internal/providers"
)

// imageArgs builds the CLI args for an image call: stream-json in (the image
// travels as a content block on stdin) and out, no tools, and
// --strict-mcp-config with no --mcp-config so no MCP server loads at all.
// argv carries flags and paths only. See validateModelArgs for why
// --setting-sources project,local is required.
func imageArgs(model, systemPromptFile string) []string {
	args := []string{
		"-p",
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--verbose",
		"--model", model,
		"--no-session-persistence",
		"--tools", "",
		"--setting-sources", "project,local",
	}
	if systemPromptFile != "" {
		args = append(args, "--system-prompt-file", systemPromptFile)
	}
	return append(args, providers.ClaudeNoToolsArgs()...)
}

// The stream-json user line, the shape internal/chat/attachments.go sends
// (copied: chat imports digest).
type imageSource struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type"`
	Data      string `json:"data"`
}

type imageBlock struct {
	Type   string       `json:"type"`
	Source *imageSource `json:"source,omitempty"`
	Text   string       `json:"text,omitempty"`
}

type imageUserMessage struct {
	Role    string       `json:"role"`
	Content []imageBlock `json:"content"`
}

type imageUserEnvelope struct {
	Type    string           `json:"type"`
	Message imageUserMessage `json:"message"`
}

// imageUserLine renders the one stdin line: the image block first (the
// API's recommended order), then the text; an all-whitespace text is
// omitted (an empty text block is rejected).
func imageUserLine(data []byte, mediaType, text string) ([]byte, error) {
	content := []imageBlock{{Type: "image", Source: &imageSource{
		Type: "base64", MediaType: mediaType, Data: base64.StdEncoding.EncodeToString(data),
	}}}
	if strings.TrimSpace(text) != "" {
		content = append(content, imageBlock{Type: "text", Text: text})
	}
	line, err := json.Marshal(imageUserEnvelope{Type: "user", Message: imageUserMessage{Role: "user", Content: content}})
	if err != nil {
		return nil, fmt.Errorf("encoding the image message: %w", err)
	}
	return append(line, '\n'), nil
}

// parseStreamResult finds the last result event in stream-json output (one
// JSON event per line).
func parseStreamResult(output []byte) (*generatorResponse, error) {
	lines := bytes.Split(output, []byte("\n"))
	for i := len(lines) - 1; i >= 0; i-- {
		line := bytes.TrimSpace(lines[i])
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var ev generatorResponse
		if err := json.Unmarshal(line, &ev); err == nil && ev.Type == "result" {
			ev.limit = ResultLimit(output)
			return &ev, nil
		}
	}
	return nil, fmt.Errorf("no result event in claude CLI stream-json output (%d lines)", len(lines))
}

// GenerateWithImage sends one image and a text to the model, with no tools
// and no MCP servers, from a fresh empty 0700 directory under the
// WithWorkDir root that is removed when the call returns. The image is a
// base64 content block on stdin, the system prompt a 0600 file: neither
// reaches argv. The reply and usage come from the final result event.
func (g *Generator) GenerateWithImage(ctx context.Context, systemPrompt, userMessage, imagePath, mediaType string) (string, *digest.Usage, error) {
	root, ok := digest.WorkDirFromContext(ctx)
	if !ok {
		return "", nil, errors.New("image call without a work directory (digest.WithWorkDir)")
	}
	data, err := digest.ReadImage(imagePath)
	if err != nil {
		return "", nil, err
	}
	line, err := imageUserLine(data, mediaType, userMessage)
	if err != nil {
		return "", nil, err
	}
	if err := fsutil.MakePrivateDir(root); err != nil {
		return "", nil, fmt.Errorf("creating the media work root: %w", err)
	}
	dir, err := os.MkdirTemp(root, "media-call-")
	if err != nil {
		return "", nil, fmt.Errorf("creating the call's work directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()

	// The system prompt over an inherited pipe, never a temp file (#604 G7).
	systemPromptFile, payloads := systemPromptPayload(systemPrompt)

	model := g.modelForContext(ctx)
	// The usage estimate (no envelope) covers the text only, not the image.
	resp, err := g.runClaude(ctx, providers.Image, model, systemPrompt+userMessage, imageArgs(model, systemPromptFile),
		bytes.NewReader(line), dir, parseStreamResult, payloads...)
	if err != nil {
		return "", nil, err
	}
	return resp.Result, generatorUsageOf(model, resp), nil
}
