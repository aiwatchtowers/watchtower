package codex

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"

	"watchtower/internal/digest"
	"watchtower/internal/logredact"
	"watchtower/internal/providers"
)

// ModelUnavailableError is codex refusing the model before the turn ran:
// the installed CLI is too old for it (NeedsUpdate), or the signed-in
// account does not offer it. Its text names the model and the way out, and
// the surfaces show it as is. Settings → Test Connection words it the same
// (ConnectionTest.codexTurnError; shared fixture testdata/turn_failures.json).
type ModelUnavailableError struct {
	Model       string
	NeedsUpdate bool
}

func (e *ModelUnavailableError) Error() string {
	if e.NeedsUpdate {
		return fmt.Sprintf("Codex needs an update to use %s: run `codex update`, or pick another model in Settings → System → AI", e.Model)
	}
	return fmt.Sprintf("%s isn't available on your Codex account: pick another model in Settings → System → AI", e.Model)
}

// The server's refusal phrasings (codex-cli 0.145, ChatGPT sign-in, and the
// OpenAI API's unknown-model reply), lowercased.
const (
	refusalNeedsUpdate = "model requires a newer version of codex"
	refusalChatGPT     = "model is not supported when using codex with a chatgpt account"
	refusalNoAccess    = "does not exist or you do not have access to it"
)

// streamDisconnected is how codex words a model stream it lost ("stream
// disconnected before completion: …"), lowercased: the network to the
// provider failed, not the request.
const streamDisconnected = "stream disconnected"

// turnError is the error for a failed codex turn with message msg. A JSON
// envelope ({"type":"error","status":429,"error":{"type":…,"message":…}})
// is unwrapped to its message (older envelopes omit the redundant outer
// type). Only a missing or explicit error type is accepted. Keep its type
// and status in the text
// ("codex error (rate_limit_error, status code 429): …") so digest's
// aiUnavailable still sees rate limits and outages; a model refusal becomes
// a *ModelUnavailableError.
func turnError(model, msg string) error {
	var body struct {
		Type   string                  `json:"type"`
		Status int                     `json:"status"`
		Error  providers.FailureDetail `json:"error"`
	}
	if json.Unmarshal([]byte(msg), &body) != nil || (body.Type != "" && body.Type != "error") || body.Error.Message == "" {
		return providers.CodexModelMessageFailure(msg, model, classifyTurn(model, msg, ""))
	}
	var tags []string
	if body.Error.Type != "" {
		tags = append(tags, body.Error.Type)
	}
	if body.Status != 0 {
		tags = append(tags, fmt.Sprintf("status code %d", body.Status))
	}
	return providers.TerminalFailure("codex", body.Error, body.Status, classifyTurn(model, body.Error.Message, strings.Join(tags, ", ")))
}

// classifyTurn is turnError for an unwrapped message and its envelope tags.
func classifyTurn(model, msg, tags string) error {
	lower := strings.ToLower(msg)
	switch {
	case strings.Contains(lower, refusalNeedsUpdate):
		return providers.WithFailure("codex", providers.Model, &ModelUnavailableError{Model: model, NeedsUpdate: true})
	case strings.Contains(lower, refusalChatGPT), strings.Contains(lower, refusalNoAccess):
		return providers.WithFailure("codex", providers.Model, &ModelUnavailableError{Model: model})
	case tags != "":
		return logredact.Errorf("codex error (%s): %s", tags, logredact.Text(msg))
	}
	return logredact.Errorf("codex error: %s", logredact.Text(msg))
}

// failedTurn finds why a codex run failed in its JSONL output: the
// turn.failed event's message, or — only when there is none — the last
// top-level "error" event's (codex exec emits that one first and then
// turn.failed with the same text; on its own it may be a retry notice, so
// it counts only once the run has failed). nil when the output has neither.
func failedTurn(model string, output []byte) error {
	var last string
	var terminal error
	for line := range bytes.SplitSeq(output, []byte("\n")) {
		var event CodexEvent
		if json.Unmarshal(bytes.TrimSpace(line), &event) != nil {
			continue
		}
		switch {
		case (event.Type == "turn.failed" || event.Type == "error") && event.Error != nil:
			terminal = eventTurnError(model, event.Error)
		case event.Type == "turn.completed" || event.Type == "turn.started":
			terminal, last = nil, ""
		case event.Type == "error" && event.Message != "":
			last = event.Message
		}
	}
	if terminal != nil {
		return terminal
	}
	if last != "" {
		return turnError(model, last)
	}
	return nil
}

// runError is the error for a codex run that exited with err: the failed
// turn's reason from its JSONL output when there is one (codex exec reports
// it there, not on stderr), else classifyError. The exit error stays a
// cause (digest.WithCause) so a kill by a signal still classifies as a
// transport failure, and a non-empty stderr stays in the text, except on a
// model refusal.
func runError(model string, output []byte, err error, stderr, codexBin string) error {
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		return classifyError(err, stderr, codexBin)
	}
	turnErr := failedTurn(model, output)
	if turnErr == nil {
		return classifyError(err, stderr, codexBin)
	}
	// A refusal keeps its own text: stderr words ("connection reset", …)
	// would make digest's aiUnavailable call it a transport failure.
	var refused *ModelUnavailableError
	if s := strings.TrimSpace(stderr); s != "" && !errors.As(turnErr, &refused) {
		turnErr = logredact.Errorf("%w (stderr: %s)", turnErr, logredact.Text(s))
	}
	return digest.WithCause(turnErr, exitErr)
}

// eventTurnError accepts structured fields only from a terminal turn.failed.
func eventTurnError(model string, failure *CodexError) error {
	cause := turnError(model, failure.Message)
	if failure.Code == "" && failure.Type == "" {
		// A bare HTTP status types the failure (401/403/429/5xx) only when
		// the message did not already (a usage limit, a refused model).
		var typed *providers.Failure
		if failure.Status == 0 || (errors.As(cause, &typed) && typed.Category != providers.Unknown) {
			return cause
		}
	}
	return providers.TerminalFailure("codex", providers.FailureDetail{Type: failure.Type, Code: failure.Code, Message: failure.Message, ResetsAt: failure.ResetsAt}, failure.Status, cause)
}
