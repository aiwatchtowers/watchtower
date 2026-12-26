package agy

import (
	"encoding/json"
	"errors"
	"regexp"

	"watchtower/internal/harness/acpkit"
	"watchtower/internal/logredact"
	"watchtower/internal/providers"
)

// How agy says that a limit is used up: the account's, or one model's.
// UNVERIFIED: both sentences are from the 1.5.30 program and its changelog;
// no live one was captured (L0-13). RESOURCE_EXHAUSTED and 429 alone are left
// out: Google answers a short rate limit with them too.
var (
	accountQuotaText = regexp.MustCompile(`(?i)\b5-hour usage limit reached\b`)
	modelQuotaText   = regexp.MustCompile(`(?i)\byou have exhausted your quota on this model\b`)
)

// classifyFailure types a failed agy call that ran on model: a used-up limit
// is Quota, all else Unknown. A model's own limit has that model as Bucket,
// spelled as the caller asked for it, which is what the router compares. With
// no model known ("") it stays Unknown, as Codex's unknown labels do: one
// model's limit never makes the whole account wait. Only agy's own JSON-RPC
// error is read, never an answer, a tool's output or stderr. The text names
// no reset time, so ResetAt is zero. It is no method of module yet:
// ClassifyFailure would make the module an LLM harness, which the registry
// refuses without LLM capabilities.
func classifyFailure(err error, model string) providers.Failure {
	if err == nil {
		return providers.Failure{}
	}
	var typed *providers.Failure
	if errors.As(err, &typed) && typed.Provider != "" {
		return *typed
	}
	f := providers.Failure{Provider: string(ID), Category: providers.Unknown, Cause: err}
	var rpc *acpkit.RPCError
	if !errors.As(err, &rpc) {
		return f
	}
	// agy's words can name the account: they are for the owner
	// (logredact.Full), and Error() has only their fingerprint.
	f.Cause = logredact.Errorf("Antigravity CLI failed: %s", logredact.Text(rpc.Error()))
	says := func(text *regexp.Regexp) bool {
		return text.MatchString(rpc.Message) || text.MatchString(dataMessage(rpc.Data))
	}
	switch {
	case says(accountQuotaText):
		f.Category, f.Scope = providers.Quota, "installation"
	case model != "" && says(modelQuotaText):
		f.Category, f.Scope, f.Bucket = providers.Quota, "model", model
	}
	return f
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
