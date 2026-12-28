package agy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/ai"
	enginechat "watchtower/internal/chat"
	"watchtower/internal/harness/acpkit"
	"watchtower/internal/harness/acpkit/acpkittest"
	"watchtower/internal/logredact"
	"watchtower/internal/providers"
)

// said is the error of a fixture in each place agy could put its words.
func said(t *testing.T, file string) map[string]error {
	t.Helper()
	var rpc acpkit.RPCError
	require.NoError(t, json.Unmarshal(readFile(t, "testdata/failures/"+file), &rpc))
	words, err := json.Marshal(rpc.Message)
	require.NoError(t, err)
	return map[string]error{
		"message":      &rpc,
		"data":         &acpkit.RPCError{Code: -32603, Message: "Internal error", Data: words},
		"data message": &acpkit.RPCError{Code: -32603, Message: "Internal error", Data: json.RawMessage(`{"message":` + string(words) + `}`)},
	}
}

// peerError is the error of a prompt that a fake ACP agent answers with the
// JSON-RPC error object.
func peerError(t *testing.T, object string) error {
	t.Helper()
	conn, err := acpkit.Start(t.Context(), acpkit.Spec{Argv: acpkittest.Command(t, "ok"), Dir: t.TempDir()})
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	session, err := conn.NewSession(t.Context(), "/", nil, nil)
	require.NoError(t, err)
	out := make(chan ai.StreamChunk, 16)
	_, err = session.Prompt(t.Context(), []acpkit.ContentBlock{{Text: "error " + object}}, out)
	require.Error(t, err)
	return err
}

func TestAgyClassifyFailure(t *testing.T) {
	const model = "synthetic-model"
	t.Run("quota", func(t *testing.T) {
		for _, c := range []struct{ file, model, scope, bucket string }{
			{"quota_model_synthetic.txt", model, "model", model},
			{"quota_five_hour_synthetic.txt", model, "installation", ""},
			{"quota_five_hour_synthetic.txt", "", "installation", ""},
		} {
			for where, err := range said(t, c.file) {
				f := classifyFailure(fmt.Errorf("prompt: %w", err), c.model)
				assert.Equal(t, providers.Quota, f.Category, "%s in %s", c.file, where)
				assert.Equal(t, "agy", f.Provider)
				assert.Equal(t, c.scope, f.Scope)
				assert.Equal(t, c.bucket, f.Bucket)
				assert.True(t, f.ResetAt.IsZero(), "no reset time is guessed")
			}
		}
	})
	t.Run("a model's limit with no model known", func(t *testing.T) {
		for where, err := range said(t, "quota_model_synthetic.txt") {
			f := classifyFailure(err, "")
			assert.Equal(t, providers.Unknown, f.Category, where)
			assert.Empty(t, f.Scope, where)
		}
	})
	t.Run("both limits are the account's", func(t *testing.T) {
		f := classifyFailure(&acpkit.RPCError{Message: "You have exhausted your quota on this model. 5-hour usage limit reached"}, model)
		assert.Equal(t, "installation", f.Scope)
		assert.Empty(t, f.Bucket)
	})
	t.Run("not quota", func(t *testing.T) {
		for name, err := range map[string]error{
			"mentions a quota":    &acpkit.RPCError{Code: -32603, Message: "could not read quota settings"},
			"the request echoed":  &acpkit.RPCError{Code: -32603, Message: "Internal error", Data: json.RawMessage(`{"prompt":"You have exhausted your quota on this model."}`)},
			"not agy's own error": errors.New("You have exhausted your quota on this model."),
		} {
			f := classifyFailure(err, model)
			assert.Equal(t, providers.Unknown, f.Category, name)
			assert.Equal(t, "agy", f.Provider, name)
			assert.Empty(t, f.Scope, name)
		}
	})
	t.Run("other refusals", func(t *testing.T) {
		for name, c := range map[string]struct {
			err  error
			want providers.ErrorCategory
		}{
			"captured unknown model": {&acpkit.RPCError{Code: -32602, Message: "Unknown model ID: no-such-model"}, providers.Model},
			"captured signed out":    {&acpkit.RPCError{Code: -32000, Message: "Authentication required"}, providers.Auth},
			"synthetic bare 429":     {&acpkit.RPCError{Code: 429, Message: "429 Too Many Requests"}, providers.RateLimit},
			"synthetic bare status":  {&acpkit.RPCError{Code: -32603, Message: "RESOURCE_EXHAUSTED"}, providers.RateLimit},
			"synthetic overload":     {&acpkit.RPCError{Code: -32603, Message: "UNAVAILABLE"}, providers.Overload},
			"synthetic no plan":      {&acpkit.RPCError{Code: -32000, Message: "No Antigravity plan for this account"}, providers.Capability},
			"another invalid param":  {&acpkit.RPCError{Code: -32602, Message: "Invalid params"}, providers.Unknown},
			"crash":                  {fmt.Errorf("acp: %w", acpkit.ErrCrashed), providers.Transport},
			"cancel":                 {fmt.Errorf("acp: %w", context.Canceled), providers.Cancelled},
			"deadline":               {fmt.Errorf("acp: %w", context.DeadlineExceeded), providers.Timeout},
			"the kit's own":          {&providers.Failure{Category: providers.Model, Cause: errors.New("x")}, providers.Model},
		} {
			f := module{}.ClassifyFailure(c.err)
			assert.Equal(t, c.want, f.Category, name)
			assert.Equal(t, "agy", f.Provider, name)
			assert.Empty(t, f.Scope, name)
		}
		f := module{}.ClassifyFailure(&acpkit.RPCError{Message: "No Antigravity plan"})
		assert.Contains(t, f.Error(), "This Google account has no Antigravity plan. Sign in with an account that has one, or pick another agent.")
	})
	// The error comes over the wire: one made by hand prints no message, so
	// nothing could leak from it.
	t.Run("agy's words stay out of the error", func(t *testing.T) {
		const address = "user@example.com"
		err := peerError(t, `{"code":-32603,"message":"You have exhausted your quota on this model. `+address+`"}`)
		require.ErrorContains(t, err, address)
		f := classifyFailure(err, model)
		require.Equal(t, providers.Quota, f.Category)
		assert.NotContains(t, f.Error(), address)
		assert.NotContains(t, f.Cause.Error(), address)
	})
	t.Run("no error, and one already typed", func(t *testing.T) {
		assert.Equal(t, providers.Failure{}, classifyFailure(nil, model))
		typed := &providers.Failure{Provider: "agy", Category: providers.Auth}
		assert.Equal(t, *typed, classifyFailure(fmt.Errorf("chat: %w", typed), model))
	})
}

// The words of an error's data are not the owner's text: the chat reads that
// text for the code of an Unknown failure.
func TestAgyErrorDataDoesNotDecideTheChatCode(t *testing.T) {
	f := classifyFailure(&acpkit.RPCError{
		Code: -32603, Message: "Internal error", Data: json.RawMessage(`"HTTP 401 from tool"`),
	}, "")
	require.Equal(t, providers.Unknown, f.Category)
	code, _, _ := enginechat.ClassifyFailure(&f)
	assert.NotEqual(t, enginechat.CodeAuth, code)
	assert.NotContains(t, logredact.Full(&f), "401")
}
