package daemon

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/historybackfill"
	"watchtower/internal/localonly"
)

var errBadItem = &localonly.ItemError{Kind: localonly.BadReply, Sent: true}

func countSkipped(t *testing.T, d *db.DB) int {
	t.Helper()
	n, err := d.CountLocalSkipped(time.Now().Add(-time.Hour))
	require.NoError(t, err)
	return n
}

func TestDigests_LocalItemFailureIsSkippedOnTheThirdCycle(t *testing.T) {
	f := newSlotFixture(t, nil)
	seedDigestMessages(t, f)
	gen := &tagGenerator{err: map[string]error{"digest.channel": errBadItem}}
	f.d.SetDigestPipeline(digest.New(f.db, f.cfg, gen, f.d.logger))
	for range 5 {
		f.d.phaseChannelDigests(asBackground())
	}
	assert.Equal(t, 3, gen.calls["digest.channel"])
	assert.Equal(t, 1, countSkipped(t, f.db))
	assert.False(t, localWaits(t, f.db, "digest.channel"))
}

// The digests count a channel's failures at the local model themselves: the
// chunk is held meanwhile, not struck, and goes on once the channel is skipped.
func TestHistoryBackfill_LocalItemFailureHoldsTheChunk(t *testing.T) {
	d, database, _ := newBackfillDaemon(t)
	d.config.Digest = config.DigestConfig{Enabled: true, MinMessages: 3}
	from, to := seedBackfillChunk(t, database)
	src := slackSource{id: 1, d: d}

	gen := &tagGenerator{err: map[string]error{"digest.channel": errors.New("the reply is not JSON")}}
	d.SetDigestPipeline(digest.New(database, d.config, gen, d.logger))
	_, err := src.Process(context.Background(), from, to)
	require.Error(t, err)
	assert.NotErrorIs(t, err, historybackfill.ErrHold, "a cloud model's bad reply is a strike, as before")

	gen.err["digest.channel"] = fmt.Errorf("wrapped: %w", errBadItem)
	for range 2 {
		_, err := src.Process(context.Background(), from, to)
		require.ErrorIs(t, err, historybackfill.ErrHold)
	}
	complete, err := src.Process(context.Background(), from, to)
	require.NoError(t, err)
	assert.True(t, complete)
	assert.Equal(t, 1, countSkipped(t, database))
}

// fetchedSource is a slackSource whose messages are already stored.
type fetchedSource struct{ slackSource }

func (fetchedSource) Fetch(context.Context, time.Time, time.Time) error { return nil }

func TestHistoryBackfill_ChunkPassesOnceTheChannelIsSkipped(t *testing.T) {
	d, database, _ := newBackfillDaemon(t)
	d.config.Digest = config.DigestConfig{Enabled: true, MinMessages: 3}
	from, to := seedBackfillChunk(t, database)
	gen := &tagGenerator{err: map[string]error{"digest.channel": errBadItem}}
	d.SetDigestPipeline(digest.New(database, d.config, gen, d.logger))
	_, err := database.StartHistoryBackfill("slack", 1, float64(from.Unix()), float64(to.Unix()), time.Now())
	require.NoError(t, err)
	runner := &historybackfill.Runner{
		Store:   database,
		Sources: []historybackfill.Source{fetchedSource{slackSource{id: 1, d: d}}},
		Account: func(string, int64) historybackfill.AccountState { return historybackfill.AccountOK },
		Budget:  time.Minute, Now: time.Now, Logger: d.logger,
	}
	for range 2 {
		require.NoError(t, runner.Step(context.Background()))
		rows, err := database.ListHistoryBackfills()
		require.NoError(t, err)
		require.Len(t, rows, 1)
		assert.Equal(t, "running", rows[0].Status)
		assert.NotNil(t, rows[0].HeldSince)
		assert.Zero(t, rows[0].ChunkFailures)
	}
	require.NoError(t, runner.Step(context.Background()))
	rows, err := database.ListHistoryBackfills()
	require.NoError(t, err)
	assert.Equal(t, "done", rows[0].Status)
	assert.Nil(t, rows[0].HeldSince)
	assert.Empty(t, rows[0].LastError, "passed, not skipped as a whole")
	assert.Equal(t, 1, countSkipped(t, database))
}
