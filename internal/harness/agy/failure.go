package agy

import (
	"encoding/json"
	"errors"
	"regexp"

	"watchtower/internal/harness/acpkit"
	"watchtower/internal/logredact"
	"watchtower/internal/providers"
)

// quotaText is how agy says that a plan limit is used up. UNVERIFIED: both
// sentences are from the 1.5.30 program and its changelog; no live one was
// captured (L0-13). RESOURCE_EXHAUSTED and 429 alone are left out: Google
// answers a short rate limit with them too.
var quotaText = regexp.MustCompile(`(?i)\byou have exhausted your quota on this model\b|\b5-hour usage limit reached\b`)

// classifyFailure types a failed agy call: a used-up plan limit is Quota,
// all else Unknown. Only agy's own JSON-RPC error is read, never an answer,
// a tool's output or stderr. The text names no reset time, so ResetAt is
// zero. It is no method of module yet: ClassifyFailure would make the module
// an LLM harness, which the registry refuses without LLM capabilities.
func classifyFailure(err error) providers.Failure {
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
	if quotaText.MatchString(rpc.Message) || quotaText.MatchString(dataMessage(rpc.Data)) {
		f.Category, f.Scope = providers.Quota, "installation"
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
