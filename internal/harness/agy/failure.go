package agy

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"regexp"

	"watchtower/internal/digest"
	"watchtower/internal/harness/acpkit"
	"watchtower/internal/logredact"
	"watchtower/internal/providers"
)

// How agy says that a limit is used up: the account's, or one model's.
// UNVERIFIED: both sentences are from the 1.5.30 program and its changelog;
// no live one was captured (L0-13). RESOURCE_EXHAUSTED and 429 alone are
// no quota: Google answers a short rate limit with them too.
var (
	accountQuotaText = regexp.MustCompile(`(?i)\b5-hour usage limit reached\b`)
	modelQuotaText   = regexp.MustCompile(`(?i)\byou have exhausted your quota on this model\b`)
)

// Other refusals in agy's own words. UNVERIFIED, none was captured: Google's
// status names for a short limit and an overload, and an account without a
// plan, whose real sentence is not known.
var (
	rateLimitText = regexp.MustCompile(`(?i)\bRESOURCE_EXHAUSTED\b|\b429\b|\btoo many requests\b|\brate limit (reached|exceeded)\b`)
	overloadText  = regexp.MustCompile(`\bUNAVAILABLE\b|\b503\b|(?i:\bmodel is overloaded\b)`)
	noPlanText    = regexp.MustCompile(`(?i)\bno (active )?antigravity (plan|subscription)\b|\bnot eligible for antigravity\b`)
)

// unknownModelText is the captured answer to a model agy does not have.
var unknownModelText = regexp.MustCompile(`^Unknown model ID\b`)

// JSON-RPC codes agy answers with (captures acp_session_new_signed_out,
// acp_unknown_model).
const (
	authRequired  = -32000
	invalidParams = -32602
	tooMany       = 429 // UNVERIFIED as a code
)

const (
	signInText = "Sign in to Antigravity CLI: run agy login in a terminal"
	noPlanSays = "This Google account has no Antigravity plan. Sign in with an account that has one, or pick another agent"
)

// ErrTransportCrashed is in the error of a call whose agy process died before
// it answered, also one that refused the private root at its start. The next
// call starts a new process.
var ErrTransportCrashed = errors.New("transport_crashed")

// ClassifyFailure implements harness.LLM. The model of the call is not known
// here, so the transport types its own errors first (typeFailure), and those
// come back unchanged.
func (module) ClassifyFailure(err error) providers.Failure { return classifyFailure(err, "") }

// classifyFailure types a failed agy call that ran on model. A model's own
// limit has that model as Bucket, spelled as the caller asked for it, which is
// what the router compares. With no model known ("") it stays Unknown, as
// Codex's unknown labels do: one model's limit never makes the whole account
// wait. Only agy's own JSON-RPC error is read, never an answer, a tool's
// output or stderr. The texts name no reset time, so ResetAt is zero.
func classifyFailure(err error, model string) providers.Failure {
	if err == nil {
		return providers.Failure{}
	}
	var typed *providers.Failure
	if errors.As(err, &typed) && typed.Provider != "" {
		return *typed
	}
	f := providers.Failure{Provider: string(ID), Category: providers.Unknown}
	// Its words can name the account or a file: they are for the owner
	// (logredact.Full), and Error() has only their fingerprint.
	said := logredact.Text(err.Error())
	var rpc *acpkit.RPCError
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		f.Category, f.Cause = providers.Timeout, context.DeadlineExceeded
	case errors.Is(err, context.Canceled), errors.Is(err, acpkit.ErrClosed):
		f.Category, f.Cause = providers.Cancelled, context.Canceled
	case errors.As(err, &rpc):
		classifyRPC(&f, rpc, model)
	case errors.Is(err, acpkit.ErrToolRefused): // neither replayed nor given to another provider
		f.Category, f.Cause = providers.Capability, logredact.Errorf(
			"Antigravity CLI was stopped, because it used a tool that this call does not allow (%w): %s", acpkit.ErrToolRefused, said)
	case errors.Is(err, acpkit.ErrCrashed):
		f.Category, f.Cause = providers.Transport, logredact.Errorf(
			"Antigravity CLI stopped before it answered (%w): %s", ErrTransportCrashed, said)
	case typed != nil: // the kit's own: it leaves the provider to the module
		f.Category, f.Cause = typed.Category, logredact.Errorf("Antigravity CLI cannot run this call: %s", logredact.Text(typed.Error()))
	default:
		f.Cause = logredact.Errorf("Antigravity CLI failed: %s", said)
	}
	return f
}

// classifyRPC types agy's own JSON-RPC error. The two quota sentences come
// first: one can stand beside a status that a short limit has too.
func classifyRPC(f *providers.Failure, rpc *acpkit.RPCError, model string) {
	advice := "Antigravity CLI failed"
	says := func(text *regexp.Regexp) bool {
		return text.MatchString(rpc.Message) || text.MatchString(dataMessage(rpc.Data))
	}
	switch {
	case says(accountQuotaText):
		f.Category, f.Scope = providers.Quota, "installation"
	case says(modelQuotaText):
		if model != "" {
			f.Category, f.Scope, f.Bucket = providers.Quota, "model", model
		}
	case says(noPlanText): // before the sign-in: another sign-in of this account changes nothing
		f.Category, advice = providers.Capability, noPlanSays
	case rpc.Code == authRequired:
		f.Category, advice = providers.Auth, signInText
	case rpc.Code == invalidParams && says(unknownModelText):
		f.Category, advice = providers.Model, "Antigravity CLI does not have this model. Choose another one in Settings"
	case rpc.Code == tooMany, says(rateLimitText):
		f.Category = providers.RateLimit
	case says(overloadText):
		f.Category = providers.Overload
	}
	// Not rpc.Data: it can hold secrets, and its words would set the chat code of an Unknown failure.
	f.Cause = logredact.Errorf(advice+". Antigravity CLI said: %s", logredact.Text(rpc.Error()))
}

// typeFailure is err of a call on model as this provider's Failure.
func typeFailure(err error, model string) error {
	if err == nil {
		return nil
	}
	var typed *providers.Failure
	if errors.As(err, &typed) && typed.Provider != "" {
		return err
	}
	f := classifyFailure(err, model)
	return &f
}

func failure(category providers.ErrorCategory, cause error) error {
	return providers.WithFailure(string(ID), category, cause)
}

// toolsFailure is the failure of a folder turn whose tool server was not there
// to its end (acpkit.ToolServerAlive); nil for nil. The answer may be made up
// without the files, so it is none.
func toolsFailure(err error) error {
	var cause error
	switch {
	case err == nil:
		return nil
	case errors.Is(err, acpkit.ErrToolsNotStarted):
		cause = logredact.Errorf("Watchtower's tools did not start in Antigravity CLI (%w). Try again", acpkit.ErrToolsNotStarted)
	case errors.Is(err, acpkit.ErrToolsStopped):
		cause = logredact.Errorf("Watchtower's tools stopped during the answer (%w). Try again", acpkit.ErrToolsStopped)
	default:
		var at *fs.PathError
		if errors.As(err, &at) {
			err = at.Err // without the path
		}
		cause = logredact.Errorf("Watchtower could not check that its tools were there to the end of the answer. Try again. The check said: %s", logredact.Text(err.Error()))
	}
	return failure(providers.Transport, digest.WithCause(cause, digest.ErrAICall))
}

// dataMessage is the words of a JSON-RPC error's data: a string, or an
// object's message. Other fields can hold the request, so they are not read.
func dataMessage(data json.RawMessage) string {
	var text string
	if json.Unmarshal(data, &text) == nil {
		return text
	}
	var fields struct {
		Message string `json:"message"`
	}
	_ = json.Unmarshal(data, &fields)
	return fields.Message
}
