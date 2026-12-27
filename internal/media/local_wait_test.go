package media

import (
	"context"
	"testing"

	"watchtower/internal/digest"
	"watchtower/internal/localonly"
	"watchtower/internal/providerrouting"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A call that has to wait spends no attempt, whatever made it wait: a
// deferral caused by a provider's timeout is not the item's timeout.
func TestPipeline_WaitingCallSpendsNoAttempt(t *testing.T) {
	for name, waitErr := range map[string]error{
		"settings unread": &localonly.Waiting{Reason: localonly.SettingsUnread},
		"a deadline":      &providerrouting.Deferred{Provider: "claude", Attempts: 1, Cause: context.DeadlineExceeded},
	} {
		require.True(t, digest.ProviderDeferred(waitErr))
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.gen.describe = func(context.Context, string, string) (string, error) { return "", waitErr }
			id := e.image("1:C1", "1758000000.000100", "F1", noisePNG(t, 64, 64, 1))
			st := e.run()
			assert.Zero(t, st.Failed)
			assert.Equal(t, "pending", e.row(id).Status)
			assert.Zero(t, e.row(id).Attempts)
		})
	}
}
