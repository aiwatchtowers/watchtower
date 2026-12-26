package inbox

import (
	"context"
	"log"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// TestPipeline_FreshDB_WatermarkSurvivesSecondRun is the fresh-install case:
// nothing in production creates the workspace singleton row (only installs
// that predate multi-account Slack have one), so the watermark write must
// create it. Before the fix the UPDATE matched no row, the cursor read back
// as an error/0 and every run fell back to the lookback window.
func TestPipeline_FreshDB_WatermarkSurvivesSecondRun(t *testing.T) {
	database := testDB(t) // deliberately no workspace row
	_, err := database.CreateSlackAccount(db.SlackAccount{CurrentUserID: "1:U_ME"})
	require.NoError(t, err)

	p := New(database, testConfig(), nil, log.Default())
	_, _, err = p.Run(context.Background())
	require.NoError(t, err)

	first, err := database.GetInboxLastProcessedTS()
	require.NoError(t, err, "the first run must leave a readable cursor")
	require.Greater(t, first, float64(0))

	// The second run starts from the stored cursor, not the lookback window.
	from, _ := p.resolveWatermarkWindow("test")
	assert.Equal(t, first, from)

	_, _, err = p.Run(context.Background())
	require.NoError(t, err)
	second, err := database.GetInboxLastProcessedTS()
	require.NoError(t, err)
	assert.GreaterOrEqual(t, second, first, "the cursor survives the second run and never moves back")
}
