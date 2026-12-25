package copilot

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"strings"

	"watchtower/internal/harness/acpkit"
	"watchtower/internal/logredact"
	"watchtower/internal/providers"
)

// ErrTransportCrashed is in the error of a call whose Copilot process died
// before it answered. The next call starts a new process and a new session.
var ErrTransportCrashed = errors.New("transport_crashed")

// errNoAnswer is a Copilot that exited cleanly without its answer.
var errNoAnswer = errors.New("Copilot ended without finishing its answer") //nolint:staticcheck // ST1005: starts with the product name

// tokenVars are the variables Copilot takes a token from before its stored
// sign-in, in its own order.
var tokenVars = []string{"COPILOT_GITHUB_TOKEN", "GH_TOKEN", "GITHUB_TOKEN"}

// tokenVarHint names the first token variable set in env, "" for none. It
// only looks whether there is a value and never what it is.
func tokenVarHint(env []string) string {
	for _, name := range tokenVars {
		for _, kv := range env {
			if strings.HasPrefix(kv, name+"=") && len(kv) > len(name)+1 {
				return name
			}
		}
	}
	return ""
}

// authRequired is ACP's own code for a call that needs a sign-in first.
const authRequired = -32000

// textRules type what Copilot says about a failure, the first match wins.
// The specific phrases of a dead connection come first, since the URL in them
// can have any word; "proxied request failed" alone comes last, since a
// server's refusal can follow it. Both are Copilot's words, captured offline
// (capture 0.5), but of `sessions list`: ACP's own were never seen.
// UNVERIFIED: C0 met no signed-out state and no limit (captures 0.5, 0.6 and
// 0.8), so these are the phrases of GitHub's docs and of the other CLIs. A
// text that matches none is Unknown, never a guess.
var textRules = []struct {
	category providers.ErrorCategory
	any      []string
	also     string // the text must have this too
}{
	{category: providers.Transport, any: []string{
		"error sending request for url", "connection refused", "connection reset", "connection timed out", "econnrefused",
		"econnreset", "etimedout", "enotfound", "eai_again", "dns error", "failed to lookup address", "no such host",
		"could not resolve host", "network is unreachable", "no route to host",
	}},
	// Copilot tells no confirmed plan quota (Caps.Quota is false), so a used-up
	// allowance is a rate limit too, with no reset time but its own words.
	{category: providers.RateLimit, any: []string{
		"rate limit", "rate-limit", "rate_limit", "too many requests", "quota", "usage limit", "premium request",
		"out of credits", "weekly limit", "session limit",
	}},
	{category: providers.Overload, any: []string{
		"overloaded", "service unavailable", "temporarily unavailable", "at capacity", "high demand",
	}},
	{category: providers.Auth, any: []string{
		"not logged in", "not signed in", "sign in", "please log in", "copilot login", "/login", "not authenticated",
		"no authentication", "authentication required", "authentication failed", "unauthorized", "bad credentials",
		"classic personal access token", "personal access tokens (classic)", "token has expired", "token expired",
	}},
	{category: providers.Policy, any: []string{"policy", "policies"}, also: "copilot"},
	{category: providers.ContextLimit, any: []string{"context window", "context length", "maximum context", "prompt is too long"}},
	{category: providers.Model, any: []string{
		"not available", "not supported", "unsupported model", "not found", "unknown model", "does not exist", "not enabled", "invalid model",
	}, also: "model"},
	{category: providers.Transport, any: []string{"proxied request failed"}},
}

func categoryOf(text string) providers.ErrorCategory {
	text = strings.ToLower(text)
	for _, r := range textRules {
		if !strings.Contains(text, r.also) {
			continue
		}
		for _, phrase := range r.any {
			if strings.Contains(text, phrase) {
				return r.category
			}
		}
	}
	return providers.Unknown
}

// saidCategory is the category of Copilot's own words in err: its JSON-RPC
// error or, of a process that died, its stderr.
func saidCategory(err error) providers.ErrorCategory {
	var rpc *acpkit.RPCError
	switch {
	case errors.As(err, &rpc):
		category := categoryOf(rpc.Message + " " + string(rpc.Data))
		if category == providers.Unknown && rpc.Code == authRequired {
			category = providers.Auth
		}
		return category
	case errors.Is(err, acpkit.ErrCrashed):
		_, stderr, _ := strings.Cut(err.Error(), "; stderr: ")
		return categoryOf(stderr)
	}
	return providers.Unknown
}

// ClassifyFailure implements harness.LLM. nil is the zero Failure.
func (Module) ClassifyFailure(err error) providers.Failure {
	if err == nil {
		return providers.Failure{}
	}
	var f *providers.Failure
	if errors.As(typeFailure(err, tokenVarHint(os.Environ())), &f) {
		return *f
	}
	return providers.Failure{}
}

// typeFailure is err as this provider's Failure. Only what Copilot itself
// reports as a failure is read: its JSON-RPC error and, of a process that
// died, its stderr; never an answer or a tool's output. The agent's words are
// for the owner (logredact.Full); Error() and so a log has only their
// fingerprint (FILES-01). tokenVar is the variable to name when it is signed
// out.
func typeFailure(err error, tokenVar string) error {
	if err == nil {
		return nil
	}
	var typed *providers.Failure
	if errors.As(err, &typed) && typed.Provider != "" {
		return err
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return providers.ProcessFailure(string(ID), stripped(err))
	}
	var rpc *acpkit.RPCError
	switch {
	case errors.As(err, &rpc):
		return described(saidCategory(err), rpc.Error()+dataText(rpc.Data), tokenVar)
	case errors.Is(err, acpkit.ErrCrashed):
		text := err.Error()
		if category := saidCategory(err); category != providers.Unknown {
			return described(category, text, tokenVar)
		}
		return failure(providers.Transport, logredact.Errorf("Copilot stopped before it answered (%w): %s", ErrTransportCrashed, logredact.Text(text)))
	case typed != nil: // the kit's own: it leaves the provider to the module
		return failure(typed.Category, logredact.Errorf("Copilot CLI: %s", logredact.Text(typed.Error())))
	}
	return providers.ProcessFailure(string(ID), err)
}

// typePromptFailure is typeFailure for a turn whose prompt was sent: a clean
// exit is then an answer that never came, unless Copilot said why on stderr.
// Before the prompt it is a process that did not start, a crash as any other.
func typePromptFailure(err error, tokenVar string) error {
	if errors.Is(err, acpkit.ErrCleanExit) && saidCategory(err) == providers.Unknown {
		return failure(providers.InvalidOutput, logredact.Errorf("%w: %s", errNoAnswer, logredact.Text(err.Error())))
	}
	return typeFailure(err, tokenVar)
}

// maxDataText bounds, in runes, what an error's data adds to its text.
const maxDataText = 500

// tokenShapes are secrets an error's data can echo; the kit takes them out of
// the message only.
var tokenShapes = regexp.MustCompile(`gh[a-z]_[A-Za-z0-9]+|github_pat_[A-Za-z0-9_]+|\beyJ[A-Za-z0-9_.-]+` +
	`|(?i:\bbearer\s+)[^\s"',]+|(?i:[A-Z0-9_-]*(?:token|secret|password|key)["']?\s*[=:]\s*["']?)[^\s"',]+`)

// dataText is the words of a JSON-RPC error's data, after its message: a
// string, or the object's message or details. Any other data adds nothing.
func dataText(data json.RawMessage) string {
	var text string
	if json.Unmarshal(data, &text) != nil {
		var fields struct{ Message, Details any }
		if json.Unmarshal(data, &fields) != nil {
			return ""
		}
		if text, _ = fields.Message.(string); text == "" {
			text, _ = fields.Details.(string)
		}
	}
	// Redacted before the cut, so no part of a secret is left at its edge.
	text = tokenShapes.ReplaceAllString(strings.TrimSpace(text), "[redacted]")
	if text == "" {
		return ""
	}
	if r := []rune(text); len(r) > maxDataText {
		text = string(r[:maxDataText]) + "…"
	}
	return ": " + text
}

// stripped keeps of a cut call only what cut it.
func stripped(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	return context.Canceled
}

func failure(category providers.ErrorCategory, cause error) error {
	return providers.WithFailure(string(ID), category, cause)
}

// described is a failure in Copilot's own words, which carry the reset text
// of a limit, behind what the owner can do about it.
func described(category providers.ErrorCategory, text, tokenVar string) error {
	said := logredact.Text(text)
	switch {
	case category == providers.Auth && tokenVar != "":
		return failure(category, logredact.Errorf(
			"Sign in to Copilot CLI: %s is set, and Copilot uses it instead of its own sign-in (a classic token does not work). Remove it or set another token. Copilot said: %s",
			tokenVar, said))
	case category == providers.Auth:
		return failure(category, logredact.Errorf("Sign in to Copilot CLI: run copilot login in a terminal. Copilot said: %s", said))
	case category == providers.RateLimit:
		return failure(category, logredact.Errorf("Copilot reached a limit: %s", said))
	}
	return failure(category, logredact.Errorf("Copilot CLI failed: %s", said))
}
