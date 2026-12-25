package tracks

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/digest"
	"watchtower/internal/localonly"
)

// modelBackGen refuses every call because the model came back meanwhile.
type modelBackGen struct {
	*smallGenerator
	calls int
}

func (g *modelBackGen) Generate(context.Context, string, string, string) (string, *digest.Usage, string, error) {
	g.calls++
	return "", nil, "", &localonly.Waiting{Reason: localonly.ModelBack}
}

func (w *localWindow) owed() (n int) {
	w.t.Helper()
	require.NoError(w.t, w.db.QueryRow(`SELECT COUNT(*) FROM track_retry_digests`).Scan(&n))
	return n
}

// However often the model comes back in between, no digest is charged and the
// watermark stays: the next run reads them all.
func TestTracks_ModelBackSpendsNoAttempt(t *testing.T) {
	w := newLocalWindow(t, 3)
	back := &modelBackGen{smallGenerator: w.gen}
	w.pipe.generator = back
	for range maxBatchRetryAttempts + 1 {
		require.True(t, digest.ProviderDeferred(w.run()))
	}
	assert.Equal(t, maxBatchRetryAttempts+1, back.calls, "the first batch stops the run")
	assert.Empty(t, w.failing())
	assert.Zero(t, w.skipped())
	assert.Zero(t, w.owed())

	w.pipe.generator = w.gen
	require.NoError(t, w.run())
	assert.Equal(t, 3, w.gen.timesAnswered("\nTopic: "), "the topic of each channel")
}
