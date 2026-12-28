package memory

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aiconsent"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/localonly"
	"watchtower/internal/providerrouting"
)

// deferrals are the two waits an extraction call can end with; row says whether
// the step is noted as waiting for the local model.
var deferrals = map[string]struct {
	wait error
	row  bool
}{
	"local model":    {&localonly.Waiting{Reason: localonly.ServerDown}, true},
	"provider quota": {&providerrouting.Deferred{Provider: "claude"}, false},
}

// tagsIf is the waiting tags expected of a wait that is (row) the local model's.
func tagsIf(row bool, tags ...string) []string {
	if row {
		return tags
	}
	return nil
}

func waitingTags(t *testing.T, d *db.DB) []string {
	t.Helper()
	rows, err := d.Query(`SELECT tag FROM ai_local_state WHERE kind = 'waiting' AND item = '' ORDER BY tag`)
	require.NoError(t, err)
	defer rows.Close()
	var tags []string
	for rows.Next() {
		var tag string
		require.NoError(t, rows.Scan(&tag))
		tags = append(tags, tag)
	}
	require.NoError(t, rows.Err())
	return tags
}

func seedTwoChannels(t *testing.T, d *db.DB) (base int64) {
	t.Helper()
	seedWorkspaceRow(t, d)
	seedUserRow(t, d, "U1ALICE", "alice")
	seedChannelRow(t, d, "C1GEN", "general")
	seedChannelRow(t, d, "C2OPS", "ops")
	base = time.Now().Add(-time.Hour).Unix()
	seedMessageRow(t, d, "C1GEN", fmt.Sprintf("%d.000100", base), "U1ALICE", "first window")
	seedMessageRow(t, d, "C2OPS", fmt.Sprintf("%d.000200", base+60), "U1ALICE", "second window")
	return base
}

// An extraction that waits stops: no window is counted as failed, no step is
// recorded for the call that never ran, and the watermark stays behind the
// waiting window until a run gets through.
func TestExtract_WaitStopsAndCountsNothing(t *testing.T) {
	for name, tc := range deferrals {
		t.Run(name, func(t *testing.T) { testExtractWaits(t, tc.wait, tc.row) })
	}
}

func testExtractWaits(t *testing.T, wait error, row bool) {
	v, d := newTestVault(t), newTestDB(t)
	base := seedTwoChannels(t, d)
	away := true
	gen := &fakeGen{reply: func(user string) (string, error) {
		if away && strings.Contains(user, "second window") {
			return "", wait
		}
		return "[]", nil
	}}
	p := NewPipeline(d, v, gen, pipelineTestConfig(), t.Logf)
	ctx := aiconsent.WithAdmitted(context.Background(), "phase:memory")

	for range extractBatchAttempts + 1 {
		stats, err := p.Run(ctx)
		require.NoError(t, err)
		assert.Zero(t, stats.WindowsFailed)
		require.ErrorIs(t, stats.Waits, wait)
	}
	assert.Len(t, gen.calls, 1+extractBatchAttempts+1, "the first window once, the waiting one every run")
	wm, err := d.MemoryWatermark()
	require.NoError(t, err)
	assert.Equal(t, float64(base), wm)
	rows, err := d.ListMemoryExtractFailures()
	require.NoError(t, err)
	assert.Empty(t, rows)
	var failedSteps int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM pipeline_steps WHERE status = 'error'`).Scan(&failedSteps))
	assert.Zero(t, failedSteps)
	assert.Equal(t, tagsIf(row, "memory.extract_episodes"), waitingTags(t, d))

	away = false
	stats, err := p.Run(ctx)
	require.NoError(t, err)
	require.NoError(t, stats.Waits)
	wm, err = d.MemoryWatermark()
	require.NoError(t, err)
	assert.Equal(t, float64(base+60), wm)
	assert.Empty(t, waitingTags(t, d))
}

// One step, one waiting row, whichever of its two prompts the next batch uses.
func TestExtract_BatchPromptClearsTheWaitingRow(t *testing.T) {
	v, d := newTestVault(t), newTestDB(t)
	seedTwoChannels(t, d)
	require.NoError(t, d.MarkLocalWaiting("memory.extract_episodes", "", time.Now()))
	cfg := pipelineTestConfig()
	cfg.BatchMaxChannels = 2
	gen := &fakeGen{reply: func(string) (string, error) { return "[]", nil }}
	_, err := NewPipeline(d, v, gen, cfg, t.Logf).Run(aiconsent.WithAdmitted(context.Background(), "phase:memory"))
	require.NoError(t, err)
	require.Len(t, gen.calls, 1)
	assert.Empty(t, waitingTags(t, d))
}

// Ordinary failures count as before, the local model's at one window too.
func TestExtract_OrdinaryErrorsStillCount(t *testing.T) {
	for name, cause := range map[string]error{
		"cloud":         errors.New("boom"),
		"at the window": &localonly.ItemError{Kind: localonly.TimedOut},
	} {
		t.Run(name, func(t *testing.T) {
			v, d := newTestVault(t), newTestDB(t)
			seedTwoChannels(t, d)
			gen := &fakeGen{reply: func(string) (string, error) { return "", cause }}
			stats, err := NewPipeline(d, v, gen, pipelineTestConfig(), t.Logf).Run(context.Background())
			require.NoError(t, err)
			require.NoError(t, stats.Waits)
			assert.Equal(t, 2, stats.WindowsFailed)
			assert.Len(t, gen.calls, 2)
			rows, err := d.ListMemoryExtractFailures()
			require.NoError(t, err)
			assert.Len(t, rows, 2)
		})
	}
}

// Mail waits by itself: Slack's wait does not stop it, and its own wait stops
// every account, since they share the model.
func TestGmailExtract_WaitStopsEveryAccount(t *testing.T) {
	for name, tc := range deferrals {
		t.Run(name, func(t *testing.T) { testMailExtractWaits(t, tc.wait, tc.row) })
	}
}

func testMailExtractWaits(t *testing.T, wait error, row bool) {
	v, d := newTestVault(t), newTestDB(t)
	seedTwoChannels(t, d)
	isoA, _ := gmailMsgTime(0)
	isoB, _ := gmailMsgTime(180)
	seedGmailMessageForAccount(t, d, 1, "a1", "thr-a", "a@example.com", "Ann", "Account A thread", "hi", isoA)
	seedGmailMessageForAccount(t, d, 2, "b1", "thr-b", "b@example.com", "Bob", "Account B thread", "yo", isoB)
	away := true
	gen := &fakeGen{reply: func(string) (string, error) {
		if away {
			return "", fmt.Errorf("model: %w", wait)
		}
		return "[]", nil
	}}
	p := NewPipeline(d, v, gen, gmailPipelineConfig(), t.Logf)

	stats, err := p.Run(aiconsent.WithAdmitted(context.Background(), "phase:memory"))

	require.NoError(t, err)
	assert.True(t, digest.ProviderDeferred(stats.Waits))
	assert.Zero(t, stats.GmailThreadsFailed)
	assert.Zero(t, stats.WindowsFailed)
	assert.Len(t, gen.calls, 2, "one Slack call and one mail call")
	for _, acct := range []int64{1, 2} {
		wm, err := d.MemoryGmailWatermark(acct)
		require.NoError(t, err)
		assert.Zero(t, wm)
	}
	assert.Equal(t, tagsIf(row, "memory.extract_email_episodes", "memory.extract_episodes"), waitingTags(t, d))

	away = false
	stats, err = p.Run(aiconsent.WithAdmitted(context.Background(), "phase:memory"))
	require.NoError(t, err)
	require.NoError(t, stats.Waits)
	for _, acct := range []int64{1, 2} {
		wm, err := d.MemoryGmailWatermark(acct)
		require.NoError(t, err)
		assert.Positive(t, wm)
	}
	assert.Empty(t, waitingTags(t, d))
}

// A compare run that waits stops with the reason and writes no shadow row, so
// the next one renders the window.
func TestCompareDigests_WaitStops(t *testing.T) {
	for name, tc := range deferrals {
		t.Run(name, func(t *testing.T) { testCompareWaits(t, tc.wait) })
	}
}

func testCompareWaits(t *testing.T, wait error) {
	v, d := newTestVault(t), newTestDB(t)
	base, _, _, _ := compareFixture(t, d)
	indexEpisodeWithProvenance(t, v, d, episodeNode("ep_00000000000000000000000001", "Rollout incident", "C0AAA",
		"The deploy broke prod.", "Rolled back.", fmt.Sprintf("%d.000100", base)))
	gen := &fakeGen{reply: func(string) (string, error) { return "", wait }}
	p := NewPipeline(d, v, gen, pipelineTestConfig(), t.Logf)

	cs, err := p.CompareDigests(context.Background(), time.Now().Add(-24*time.Hour))

	require.True(t, digest.ProviderDeferred(err), "err = %v", err)
	assert.Zero(t, cs.Failed)
	rows, err := d.ListDigestShadow("1970-01-01T00:00:00Z")
	require.NoError(t, err)
	assert.Empty(t, rows)
	assert.Empty(t, waitingTags(t, d), "the owner's command keeps no waiting row")
}
