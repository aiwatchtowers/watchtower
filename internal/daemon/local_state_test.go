package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPhaseLocalStatePrunesSkippedDaily(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	d, database := llmLedgerDaemon(t, "ws")
	now := time.Now()
	d.llmNow = func() time.Time { return now }
	skip := func(item string, age time.Duration) {
		for range 3 {
			_, _, err := database.RecordLocalFailure("digest.channel", item, now.Add(-age))
			require.NoError(t, err)
		}
	}
	isSkipped := func(item string) bool {
		skipped, err := database.IsLocalSkipped("digest.channel", item)
		require.NoError(t, err)
		return skipped
	}
	day := 24 * time.Hour
	skip("old", 31*day)
	skip("recent", 29*day)

	// Through the cycle, so the call itself is covered.
	d.runSync(context.Background(), context.Background())
	assert.False(t, isSkipped("old"))
	assert.True(t, isSkipped("recent"))

	// Within a day of the last prune, an old row stays.
	skip("old", 31*day)
	d.phaseLocalState(context.Background())
	assert.True(t, isSkipped("old"))

	now = now.Add(25 * time.Hour)
	d.phaseLocalState(context.Background())
	assert.False(t, isSkipped("old"))
}
