package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"watchtower/internal/harness/acpkit"
	"watchtower/internal/logredact"
	"watchtower/internal/providers"
)

// ErrTransportCrashed is in the error of a call whose OpenCode process died
// before it answered. The next call starts a new process and a new session.
var ErrTransportCrashed = errors.New("transport_crashed")

// JSON-RPC codes OpenCode answers with (captures L0-1).
const (
	authRequired  = -32000
	invalidParams = -32602
)

// errorTypes types OpenCode's own error types. Captured: provider.auth (L0-1),
// provider.free-limit, provider.quota and provider.rate-limit (l1live A7). The
// others are names found in the text of the CLI's program (2.5.1), never seen
// in an answer; the two chatgpt ones are there for a ChatGPT plan's limit and
// the limit a ChatGPT workspace sets for one person. One that is not here is
// Unknown.
var errorTypes = map[string]providers.ErrorCategory{
	"provider.auth":                    providers.Auth,
	"provider.free-limit":              providers.Quota,
	"provider.quota":                   providers.Quota,
	"provider.go-limit":                providers.Quota,
	"provider.budget-limit":            providers.Quota,
	"provider.model-budget-limit":      providers.Quota,
	"provider.chatgpt-limit":           providers.Quota,
	"provider.chatgpt-workspace-limit": providers.Quota,
	"provider.rate-limit":              providers.RateLimit,
	"provider.timeout":                 providers.Overload,
	"provider.transport":               providers.Transport,
}

// errorType is a type name that starts an error's text, as a whole word: one
// inside a sentence can be the name of a config field.
var errorType = regexp.MustCompile(`^(?:Internal error: )?(provider\.[a-z][a-z-]*)(?:[:\s]|$)`)

// loggedType is a type name anywhere in a line of stderr: an error line there
// may name others before it (stderrCategory).
var loggedType = regexp.MustCompile(`\bprovider\.[a-z][a-z-]*[a-z]`)

func typeInWords(texts ...string) string {
	for _, text := range texts {
		if m := errorType.FindStringSubmatch(text); m != nil {
			return m[1]
		}
	}
	return ""
}

// errorData is what is read of a JSON-RPC error's data. The type's name comes
// as errorName (l1live A7); type is the name it has in OpenCode's own events.
type errorData struct {
	Type       string `json:"type"`
	ErrorName  string `json:"errorName"`
	Message    string `json:"message"`
	Details    string `json:"details"`
	ProviderID string `json:"providerId"`
	ModelID    string `json:"modelId"`
	// RetryAfterMs is raw: an odd one must not cost the type.
	RetryAfterMs json.RawMessage `json:"retryAfterMs"`
}

func readErrorData(raw json.RawMessage) errorData {
	var d errorData
	if json.Unmarshal(raw, &d) == nil {
		if !strings.HasPrefix(d.Type, "provider.") && d.ErrorName != "" {
			d.Type = d.ErrorName
		}
		return d
	}
	_ = json.Unmarshal(raw, &d.Message)
	return d
}

// categoryOf types OpenCode's JSON-RPC error: by its type name, then by the
// captured shapes. Any other is Unknown, never a guess.
func categoryOf(e *acpkit.RPCError) providers.ErrorCategory {
	data := readErrorData(e.Data)
	name := data.Type
	if !strings.HasPrefix(name, "provider.") { // "unknown" says less than a type in the words
		name = typeInWords(e.Message, data.Message)
	}
	if category, ok := errorTypes[name]; ok {
		return category
	}
	switch text := strings.ToLower(e.Message + " " + data.Message); {
	case e.Code == authRequired:
		return providers.Auth
	case e.Code == invalidParams && strings.Contains(text, "model not found"):
		return providers.Model
	// The text of the captured free limit, should its type name be missing.
	case strings.Contains(text, "free usage limit reached"):
		return providers.Quota
	}
	return providers.Unknown
}

// maxReset is the longest wait that is believed: a plan's window is a month at
// most, and a wrong one would keep the provider aside for all of it.
const maxReset = 32 * 24 * time.Hour

// resetAt is when a limit ends that OpenCode says is over in retryAfterMs
// milliseconds (l1live A7, the free limit), to the next full second. Without a
// sane number it is the zero time: no reset known. It is part of the failure
// only: OpenCode has no Caps.Quota, so providerhealth keeps no wait for it.
func resetAt(retryAfterMs json.RawMessage, now time.Time) time.Time {
	var ms float64
	if json.Unmarshal(retryAfterMs, &ms) != nil || ms <= 0 || ms > float64(maxReset.Milliseconds()) {
		return time.Time{}
	}
	return providers.ResetTime(now.Add(time.Duration(ms*float64(time.Millisecond)) + time.Second - 1).Unix())
}

// ClassifyFailure implements harness.LLM. nil is the zero Failure.
func (module) ClassifyFailure(err error) providers.Failure {
	var f *providers.Failure
	if errors.As(typeFailure(err), &f) {
		return *f
	}
	return providers.Failure{}
}

// typeFailure is err as this provider's Failure. Only what OpenCode itself
// reports as a failure is read, never an answer or a tool's output. Its words
// are for the owner (logredact.Full); Error() and so a log has only their
// fingerprint (FILES-01).
func typeFailure(err error) error {
	if err == nil {
		return nil
	}
	var typed *providers.Failure
	if errors.As(err, &typed) && typed.Provider != "" {
		return err
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return failure(providers.Timeout, context.DeadlineExceeded)
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, acpkit.ErrClosed) {
		return failure(providers.Cancelled, context.Canceled)
	}
	var rpc *acpkit.RPCError
	switch {
	case errors.As(err, &rpc):
		category := categoryOf(rpc)
		said := described(category, rpc.Error()+dataText(rpc))
		if category == providers.Quota && errors.As(said, &typed) { // as the other providers: only a spent limit has one
			typed.ResetAt = resetAt(readErrorData(rpc.Data).RetryAfterMs, time.Now())
		}
		return said
	case errors.Is(err, acpkit.ErrToolRefused): // neither replayed nor given to another provider
		return failure(providers.Capability, logredact.Errorf(
			"OpenCode was stopped, because it used a tool that this call does not allow (%w): %s", acpkit.ErrToolRefused, logredact.Text(redact(err.Error()))))
	case errors.Is(err, acpkit.ErrCrashed):
		if errors.Is(err, acpkit.ErrCleanExit) {
			if category := stderrCategory(err); category != providers.Unknown {
				return described(category, err.Error())
			}
		}
		return failure(providers.Transport, logredact.Errorf(
			"OpenCode stopped before it answered (%w): %s", ErrTransportCrashed, logredact.Text(redact(err.Error()))))
	case typed != nil: // the kit's own: it leaves the provider to the module
		return described(typed.Category, typed.Error())
	}
	return described(providers.Unknown, err.Error())
}

// typePromptFailure is typeFailure for a turn whose prompt was sent: a clean
// exit is then an answer that never came, unless OpenCode said why on stderr.
// Before the prompt it is a process that did not start, a crash as any other.
func typePromptFailure(err error) error {
	if errors.Is(err, acpkit.ErrCleanExit) && stderrCategory(err) == providers.Unknown {
		return failure(providers.InvalidOutput, logredact.Errorf(
			"OpenCode ended without finishing its answer: %s", logredact.Text(redact(err.Error()))))
	}
	return typeFailure(err)
}

// stderrRules type the last line OpenCode wrote to stderr, the first match
// wins. These are the phrases of the other CLIs: OpenCode wrote nothing to
// stderr in any captured exit: after a turn that was done, failed, cancelled or
// rejected, each ended by closing stdin (l1live A8). None is of a crash.
var (
	stderrRules = []struct {
		category providers.ErrorCategory
		says     *regexp.Regexp
	}{
		{providers.Quota, regexp.MustCompile(`(?i)free usage limit reached`)},
		{providers.RateLimit, regexp.MustCompile(`(?i)\brate[ _-]?limit(ed\b| (reached|exceeded|hit)\b)|too many requests|\b(http|status|error|code)[:= ]*429\b`)},
		{providers.Auth, regexp.MustCompile(`(?i)not (logged|signed) in|not authenticated|authentication required|\bunauthorized\b|\b(http|status|error|code)[:= ]*401\b`)},
	}
	saysError = regexp.MustCompile(`(?i)^(\w*error|fatal)\b`)
)

// stderrCategory is the category of what a dead agent said last on stderr. A
// line counts only when it starts as an error or with the phrase itself: a log
// line may well tell of an MCP server's 401. All else is Unknown.
func stderrCategory(err error) providers.ErrorCategory {
	_, said, _ := strings.Cut(err.Error(), "; stderr: ")
	said = strings.TrimSpace(said)
	said = strings.TrimSpace(said[strings.LastIndexByte(said, '\n')+1:])
	isError := saysError.MatchString(said)
	for _, at := range loggedType.FindAllStringIndex(said, -1) {
		if category, ok := errorTypes[said[at[0]:at[1]]]; ok && (isError || at[0] == 0) {
			return category
		}
	}
	for _, rule := range stderrRules {
		if at := rule.says.FindStringIndex(said); at != nil && (isError || at[0] == 0) {
			return rule.category
		}
	}
	return providers.Unknown
}

func failure(category providers.ErrorCategory, cause error) error {
	return providers.WithFailure(string(ID), category, cause)
}

// toolsFailure is why the answer of a folder call does not count: its tools
// were not there from start to end, so it may rest on a part of what it was to
// read. err is ToolServerAlive's; one that is neither of the two is a check
// that could not be made, and then nobody knows.
func toolsFailure(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, acpkit.ErrToolsNotStarted):
		return failure(providers.Transport, fmt.Errorf("Watchtower's tools did not start in OpenCode (%w). Try again", acpkit.ErrToolsNotStarted)) //nolint:staticcheck // ST1005: sentences for the owner
	case errors.Is(err, acpkit.ErrToolsStopped):
		return failure(providers.Transport, fmt.Errorf("Watchtower's tools stopped during the answer (%w). Try again", acpkit.ErrToolsStopped)) //nolint:staticcheck // ST1005: sentences for the owner
	}
	return failure(providers.Transport, logredact.Errorf("Watchtower could not check that its tools were there to the end of the answer. Try again. The check said: %s", logredact.Text(errClean(err).Error())))
}

// described is a failure in OpenCode's own words behind what the owner can do
// about it.
func described(category providers.ErrorCategory, text string) error {
	said := logredact.Text(redact(text))
	switch category { //nolint:exhaustive // the others need no advice
	case providers.Auth:
		return failure(category, logredact.Errorf(signInText+". OpenCode said: %s", said))
	case providers.Model:
		return failure(category, logredact.Errorf("OpenCode does not offer this model to Watchtower. "+configOnlyText+". OpenCode said: %s", said))
	case providers.Quota, providers.RateLimit:
		return failure(category, logredact.Errorf("OpenCode reached a limit: %s", said))
	}
	return failure(category, logredact.Errorf("OpenCode failed: %s", said))
}

const (
	signInText = "Sign in to OpenCode: run opencode auth login in a terminal"
	// configOnlyText is the limit of writeCallConfig, for the owner.
	configOnlyText = "Watchtower's own AI calls use the providers that you signed in to with opencode auth login, " +
		"and those of your global opencode.json with the key as {env:NAME} or {file:path}. A project's opencode.json is not used"
)

// maxDataText bounds, in runes, what an error's data adds to its text.
const maxDataText = 500

// secretShapes are keys and tokens an error can echo. The kit takes only the
// values it knows out.
var secretShapes = regexp.MustCompile(`\b(?:sk|pk|rk|gsk|xai|hf|gh[a-z]|github_pat)[-_][A-Za-z0-9_-]{6,}|\bAIza[A-Za-z0-9_-]{10,}|\beyJ[A-Za-z0-9_.-]+` +
	`|(?i:\bbearer\s+)[^\s"',]+|(?i:[A-Z0-9_-]*(?:token|secret|password|key)["']?\s*[=:]\s*["']?)[^\s"',]+`)

func redact(text string) string { return secretShapes.ReplaceAllString(text, "[redacted]") }

// dataText is the words of a JSON-RPC error's data, to go after its message.
func dataText(e *acpkit.RPCError) string {
	data := readErrorData(e.Data)
	hide := func(text string) string { return redact(e.Redact(text)) }
	text := data.Message
	if text == "" {
		text = data.Details
	}
	// Redacted before the cut, so no part of a secret is left at its edge.
	text = hide(strings.TrimSpace(text))
	if r := []rune(text); len(r) > maxDataText {
		text = string(r[:maxDataText]) + "…"
	}
	if data.Type != "" {
		text = strings.TrimSpace(hide(data.Type) + " " + text)
	}
	if text == "" {
		return ""
	}
	return ": " + text
}
