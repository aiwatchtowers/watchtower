package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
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

// Waits beside another failure in one chunk. A quota wait strikes the chunk, as
// before On This Mac Only; a wait for the local model holds it, unless the other
// failure is about the data.
func TestBackfillErr_OnlyALocalWaitBesideATransientFailureHolds(t *testing.T) {
	quota, local := error(historyProviderWait{}), fmt.Errorf("wrapped: %w", errServerDown)
	transient := map[string]error{
		"AI call": digest.ErrAICall,
		"timeout": context.DeadlineExceeded,
		"network": io.ErrUnexpectedEOF,
		"lock":    digest.ErrDigestLocked,
	}
	for name, other := range transient {
		t.Run(name, func(t *testing.T) {
			assert.NotErrorIs(t, backfillErr(&digest.ChunkErrors{Errs: []error{quota, other}}), historybackfill.ErrHold, "quota")
			assert.ErrorIs(t, backfillErr(&digest.ChunkErrors{Errs: []error{local, other}}), historybackfill.ErrHold, "local")
			assert.NotErrorIs(t, backfillErr(&digest.ChunkErrors{Errs: []error{local, quota, other}}), historybackfill.ErrHold, "both")
		})
	}
	assert.ErrorIs(t, backfillErr(&digest.ChunkErrors{Errs: []error{local, digest.ErrLocalRetry}}), historybackfill.ErrHold)
	assert.NotErrorIs(t, backfillErr(&digest.ChunkErrors{Errs: []error{local, errors.New("not JSON")}}), historybackfill.ErrHold)
	assert.True(t, digest.ProviderDeferred(backfillErr(&digest.ChunkErrors{Errs: []error{local, quota}})), "nothing but waits")
}

// fetchedSource is a slackSource whose messages are already stored.
type fetchedSource struct{ slackSource }

func (fetchedSource) Fetch(context.Context, time.Time, time.Time) error { return nil }

// scriptedChannels answers for the channels whose messages (<name>-<n>) it is
// shown: a wait when one of them is away, a bad reply when one is bad. It
// fails every batch, so each channel ends up in a call of its own.
type scriptedChannels struct {
	countingGenerator
	bad, away []string
}

func (g *scriptedChannels) Generate(ctx context.Context, system, user, model string) (string, *digest.Usage, string, error) {
	shown := func(names []string) bool {
		return slices.ContainsFunc(names, func(name string) bool { return strings.Contains(system+user, name+"-") })
	}
	tag, _ := digest.SourceFromContext(ctx)
	if tag == "digest.channel_batch" {
		return "", nil, "", errBadItem
	}
	if tag == "digest.channel" && shown(g.away) {
		return "", nil, "", &localonly.Waiting{Reason: localonly.OnBattery}
	}
	if tag == "digest.channel" && shown(g.bad) {
		return "", nil, "", errBadItem
	}
	return g.countingGenerator.Generate(ctx, system, user, model)
}

// Neither a counted failure of the local model nor a wait says anything about
// the chunk, so a call that meets both does not strike it either.
func TestHistoryBackfill_ItemFailureBesideAWaitHoldsTheChunk(t *testing.T) {
	d, database, _ := newBackfillDaemon(t)
	d.config.Digest = config.DigestConfig{Enabled: true, MinMessages: 3}
	from, to := seedBackfillChunk(t, database) // 1:C1 "alpha"
	for i, name := range []string{"beta", "gamma"} {
		id := fmt.Sprintf("1:C%d", i+3)
		require.NoError(t, database.UpsertChannel(db.Channel{ID: id, Name: name, Type: "public"}))
		for n := range 5 {
			require.NoError(t, database.UpsertMessage(db.Message{
				ChannelID: id, TS: fmt.Sprintf("%d.%06d", from.Unix()+3600+int64(n*60), n),
				UserID: "U1", Text: fmt.Sprintf("%s-%d", name, n),
			}))
		}
	}
	gen := &scriptedChannels{bad: []string{"alpha", "beta"}}
	d.SetDigestPipeline(digest.New(database, d.config, gen, d.logger))
	_, err := database.StartHistoryBackfill("slack", 1, float64(from.Unix()), float64(to.Unix()), time.Now())
	require.NoError(t, err)
	runner := &historybackfill.Runner{
		Store:   database,
		Sources: []historybackfill.Source{fetchedSource{slackSource{id: 1, d: d}}},
		Account: func(string, int64) historybackfill.AccountState { return historybackfill.AccountOK },
		Budget:  time.Minute, Now: time.Now, Logger: d.logger,
	}
	step := func() db.HistoryBackfill {
		t.Helper()
		require.NoError(t, runner.Step(context.Background()))
		rows, err := database.ListHistoryBackfills()
		require.NoError(t, err)
		require.Len(t, rows, 1)
		return rows[0]
	}

	// The model goes away after the first bad channel of each run.
	for run, away := range [][]string{{"beta", "gamma"}, {"beta", "gamma"}, {"gamma"}} {
		gen.away = away
		row := step()
		assert.Equal(t, "running", row.Status, "run %d", run+1)
		assert.Zero(t, row.ChunkFailures, "run %d", run+1)
		assert.NotNil(t, row.HeldSince, "run %d", run+1)
	}
	assert.Equal(t, 1, countSkipped(t, database), "alpha had its three attempts")

	gen.away = nil
	step()
	row := step()
	assert.Equal(t, "done", row.Status)
	assert.Empty(t, row.LastError)
	assert.Equal(t, 2, countSkipped(t, database))
	digests, err := database.GetDigests(db.DigestFilter{ChannelID: "1:C4", Type: "channel"})
	require.NoError(t, err)
	assert.Len(t, digests, 1, "the healthy channel has its digest")
}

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
