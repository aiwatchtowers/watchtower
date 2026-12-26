package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/harness/acpkit"
	"watchtower/internal/logredact"
	"watchtower/internal/providerhealth"
	"watchtower/internal/providers"
)

func rpcError(code int, message, data string) error {
	return fmt.Errorf("prompting: %w", &acpkit.RPCError{Code: code, Message: message, Data: json.RawMessage(data)})
}

func TestOpenCodeClassifyFailure(t *testing.T) {
	const freeLimit = "Free usage limit reached. Connect a provider or subscribe to OpenCode Go to keep going, or switch models."
	for name, tc := range map[string]struct {
		err  error
		want providers.ErrorCategory
	}{
		"captured: auth":                {rpcError(-32000, "Authentication required: provider authentication required", "{}"), providers.Auth},
		"captured: model":               {rpcError(-32602, "Invalid params: model not found: nosuch/model", `{"providerId":"nosuch","modelId":"nosuch/model"}`), providers.Model},
		"captured text: free limit":     {rpcError(-32603, "Internal error: "+freeLimit, ""), providers.Quota},
		"documented: free limit":        {rpcError(-32603, "Internal error", `{"type":"provider.free-limit"}`), providers.Quota},
		"documented: quota":             {rpcError(-32603, "provider.quota: over", ""), providers.Quota},
		"documented: go limit":          {rpcError(-32603, "x", `{"type":"provider.go-limit"}`), providers.Quota},
		"documented: budget":            {rpcError(-32603, "x", `{"type":"provider.budget-limit"}`), providers.Quota},
		"documented: model budget":      {rpcError(-32603, "x", `{"type":"provider.model-budget-limit"}`), providers.Quota},
		"in the binary: ChatGPT plan":   {rpcError(-32603, "x", `{"errorName":"provider.chatgpt-limit"}`), providers.Quota},
		"in the binary: workspace":      {rpcError(-32603, "x", `{"errorName":"provider.chatgpt-workspace-limit"}`), providers.Quota},
		"another name, type in words":   {rpcError(-32603, "Internal error: provider.quota: over", `{"errorName":"unknown"}`), providers.Quota},
		"another name, type in data":    {rpcError(-32603, "x", `{"errorName":"UnknownError","message":"provider.rate-limit"}`), providers.RateLimit},
		"type and name differ":          {rpcError(-32603, "x", `{"type":"unknown","errorName":"provider.quota"}`), providers.Quota},
		"a field name in a sentence":    {rpcError(-32603, "Internal error", `{"errorName":"UnknownError","message":"Unknown field provider.quota_override"}`), providers.Unknown},
		"a longer name in its place":    {rpcError(-32603, "Internal error: provider.quota_override: x", ""), providers.Unknown},
		"a new type beats the words":    {rpcError(-32603, "provider.quota", `{"errorName":"provider.brand-new"}`), providers.Unknown},
		"an odd wait keeps the type":    {rpcError(-32603, "x", `{"errorName":"provider.quota","retryAfterMs":"soon"}`), providers.Quota},
		"documented: rate limit":        {rpcError(-32603, "x", `"provider.rate-limit"`), providers.RateLimit},
		"documented: timeout":           {rpcError(-32603, "x", `{"type":"provider.timeout"}`), providers.Overload},
		"documented: transport":         {rpcError(-32603, "x", `{"type":"provider.transport"}`), providers.Transport},
		"documented: auth type":         {rpcError(-32603, "x", `{"type":"provider.auth"}`), providers.Auth},
		"a type nobody knows":           {rpcError(-32603, "x", `{"type":"provider.brand-new"}`), providers.Unknown},
		"words that only sound like it": {rpcError(-32603, "quota rate limit overloaded login 401", ""), providers.Unknown},
		"other invalid params":          {rpcError(-32602, "Invalid params: cwd", ""), providers.Unknown},
		"not from OpenCode":             {errors.New("odd"), providers.Unknown},
		"kit: model":                    {providers.WithFailure("", providers.Model, errors.New("not offered")), providers.Model},
		"kit: capability":               {providers.WithFailure("", providers.Capability, errors.New("no http")), providers.Capability},
		"crash":                         {fmt.Errorf("acp agent exited: %w", acpkit.ErrCrashed), providers.Transport},
		"closed":                        {acpkit.ErrClosed, providers.Cancelled},
		"cancel":                        {context.Canceled, providers.Cancelled},
		"deadline":                      {fmt.Errorf("x: %w", context.DeadlineExceeded), providers.Timeout},
	} {
		got := module{}.ClassifyFailure(tc.err)
		assert.Equal(t, tc.want, got.Category, name)
		assert.Equal(t, "opencode", got.Provider, name)
		again := module{}.ClassifyFailure(typeFailure(tc.err))
		assert.Equal(t, got.Category, again.Category, "%s: typed twice", name)
	}
	assert.Equal(t, providers.Failure{}, module{}.ClassifyFailure(nil))
}

// What OpenCode says of the end of a spent limit is the failure's reset time,
// as with the other providers; no other category has one.
func TestOpenCodeQuotaResetTime(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 500, time.UTC)
	hour := time.Date(2026, 1, 1, 1, 0, 1, 0, time.UTC)
	for wait, want := range map[string]time.Time{
		`3600000`: hour, `3600000.5`: hour,
		``: {}, `null`: {}, `0`: {}, `-1`: {}, `"3600000"`: {}, `{}`: {},
		`2764800001`: {}, `9223372036854775807`: {}, `1e300`: {}, `1e999`: {},
	} {
		assert.Equal(t, want, resetAt(json.RawMessage(wait), now).UTC(), "%q", wait)
	}

	reset := func(name string) time.Time {
		return module{}.ClassifyFailure(rpcError(-32603, "x", `{"errorName":"`+name+`","retryAfterMs":3600000}`)).ResetAt
	}
	assert.WithinDuration(t, time.Now().Add(time.Hour), reset("provider.free-limit"), 5*time.Second)
	assert.Zero(t, reset("provider.rate-limit"))
	assert.Zero(t, module{}.ClassifyFailure(rpcError(-32603, "x", `{"errorName":"provider.quota"}`)).ResetAt)
}

// Where the reset time goes. Nowhere yet: the shared quota record takes no
// provider without Caps.Quota. A provider that has it waits for such a time
// instead of the first step of five minutes; an absurd one leaves the step.
func TestOpenCodeQuotaResetAndTheBackoff(t *testing.T) {
	for wait, want := range map[string]time.Duration{"3600000": time.Hour, "-5": 5 * time.Minute, "99999999999": 5 * time.Minute} {
		now := time.Now()
		store := providerhealth.New(t.TempDir(), func() time.Time { return now })
		f := module{}.ClassifyFailure(rpcError(-32603, "x", `{"errorName":"provider.free-limit","retryAfterMs":`+wait+`}`))
		require.ErrorIs(t, store.RecordQuota(t.Context(), providerhealth.AccountScope(f.Provider, "acme"), &f), providerhealth.ErrInvalid)

		f.Provider = "claude" // stands for any provider with Caps.Quota
		scope := providerhealth.AccountScope(f.Provider, "acme")
		require.NoError(t, store.RecordQuota(t.Context(), scope, &f))
		state, err := store.Read(t.Context(), scope)
		require.NoError(t, err)
		assert.Equal(t, providerhealth.QuotaWait, state.State)
		assert.WithinDuration(t, now.Add(want), state.NextProbeAt, 5*time.Second, wait)
	}
}

// An error nobody typed comes through a whole call as unknown with OpenCode's
// words for the owner, without its secrets, and with none of them in a log.
func TestOpenCodeUnknownFailureKeepsTheWords(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "env-value-123456")
	f := scripted(t, map[string]string{"session/prompt": rpcFails("-32603", "Something odd with env-value-123456",
		`{"message":"key sk-ant-abcdef123456 Authorization: Bearer abc.def and api_key=hidden9 AIzaSyAbcdefghijklm"}`)})
	_, _, err := generateWith(t, f, "")
	assert.Equal(t, providers.Unknown, failureOf(t, err).Category)
	full := logredact.Full(err)
	assert.Contains(t, full, "Something odd")
	for _, hidden := range []string{"env-value-123456", "sk-ant", "abc.def", "hidden9", "AIzaSy"} {
		assert.NotContains(t, full, hidden)
	}
	assert.NotContains(t, err.Error(), "Something odd")
}

func TestOpenCodeReplayFailure(t *testing.T) {
	require.Error(t, module{}.ReplayFailure([]byte("no json")))
	assert.ErrorContains(t, module{}.ReplayFailure([]byte(`{"result":{}}`)), "is no error")
}

// A secret of the call's environment has no shape of its own: only the kit
// knows it. OpenCode puts it in the data alone.
func TestOpenCodeFailureDataHidesTheEnvironment(t *testing.T) {
	const secret = "blue-horse-42"
	t.Setenv("ACME_API_KEY", secret)
	for _, field := range []string{"message", "details", "type", "errorName"} {
		t.Run(field, func(t *testing.T) {
			f := scripted(t, map[string]string{"session/prompt": rpcFails("-32603", "Internal error", `{"`+field+`":"key `+secret+` refused"}`)})
			_, _, err := generateWith(t, f, "")
			require.Error(t, err)
			full := logredact.Full(err)
			assert.NotContains(t, full, secret)
			assert.NotContains(t, err.Error(), secret)
			assert.Contains(t, full, "refused")
		})
	}
}
