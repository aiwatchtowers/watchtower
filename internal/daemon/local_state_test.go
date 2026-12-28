package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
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

func TestPhaseLocalStatePrunesSentCalls(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	d, database := llmLedgerDaemon(t, "ws")
	now := time.Now()
	d.llmNow = func() time.Time { return now }
	day := 24 * time.Hour
	for tag, age := range map[string]time.Duration{"old": 31 * day, "recent": 29 * day} {
		require.NoError(t, database.AddLocalSent(db.LocalSent{
			At: now.Add(-age), Tag: tag, Provider: "claude", Reason: "server_down",
		}))
	}
	d.phaseLocalState(context.Background())
	sent, err := database.ListLocalSent(time.Time{})
	require.NoError(t, err)
	require.Len(t, sent, 1)
	assert.Equal(t, "recent", sent[0].Tag)
}
