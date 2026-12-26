package agy

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/harness/acpkit"
	"watchtower/internal/providers"
)

func TestAgyClassifyFailure(t *testing.T) {
	t.Run("quota", func(t *testing.T) {
		for _, name := range []string{"quota_model_synthetic.txt", "quota_five_hour_synthetic.txt"} {
			var rpc acpkit.RPCError
			require.NoError(t, json.Unmarshal(readFile(t, "testdata/failures/"+name), &rpc))
			words, err := json.Marshal(rpc.Message)
			require.NoError(t, err)
			for where, err := range map[string]error{
				"message":      &rpc,
				"data":         &acpkit.RPCError{Code: -32603, Message: "Internal error", Data: words},
				"data message": &acpkit.RPCError{Code: -32603, Message: "Internal error", Data: json.RawMessage(`{"message":` + string(words) + `}`)},
			} {
				f := classifyFailure(fmt.Errorf("prompt: %w", err))
				assert.Equal(t, providers.Quota, f.Category, "%s in %s", name, where)
				assert.Equal(t, "agy", f.Provider)
				assert.Equal(t, "installation", f.Scope)
				assert.True(t, f.ResetAt.IsZero(), "no reset time is guessed")
			}
		}
	})
	t.Run("not quota", func(t *testing.T) {
		for name, err := range map[string]error{
			"captured unknown model": &acpkit.RPCError{Code: -32602, Message: "Unknown model ID: no-such-model"},
			"captured signed out":    &acpkit.RPCError{Code: -32000, Message: "Authentication required"},
			"bare 429":               &acpkit.RPCError{Code: 429, Message: "429 Too Many Requests"},
			"bare status":            &acpkit.RPCError{Code: -32603, Message: "RESOURCE_EXHAUSTED"},
			"mentions a quota":       &acpkit.RPCError{Code: -32603, Message: "could not read quota settings"},
			"the request echoed":     &acpkit.RPCError{Code: -32603, Message: "Internal error", Data: json.RawMessage(`{"prompt":"You have exhausted your quota on this model."}`)},
			"not agy's own error":    errors.New("You have exhausted your quota on this model."),
		} {
			f := classifyFailure(err)
			assert.Equal(t, providers.Unknown, f.Category, name)
			assert.Equal(t, "agy", f.Provider, name)
			assert.Empty(t, f.Scope, name)
		}
	})
	t.Run("agy's words stay out of the error", func(t *testing.T) {
		f := classifyFailure(&acpkit.RPCError{Code: -32603, Message: "You have exhausted your quota on this model. user@example.com"})
		require.Equal(t, providers.Quota, f.Category)
		assert.NotContains(t, f.Error(), "user@example.com")
	})
	t.Run("no error, and one already typed", func(t *testing.T) {
		assert.Equal(t, providers.Failure{}, classifyFailure(nil))
		typed := &providers.Failure{Provider: "agy", Category: providers.Auth}
		assert.Equal(t, *typed, classifyFailure(fmt.Errorf("chat: %w", typed)))
	})
}
