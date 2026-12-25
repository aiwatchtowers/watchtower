package tracks

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/digest"
	"watchtower/internal/localonly"
	"watchtower/internal/prompts"
)

// outageGen stands in for the guard while the local model is missing: open says
// that sending is open, back that the model has returned by the time of a call
// planned for the cloud.
type outageGen struct {
	*smallGenerator
	open, back bool
	plans      int
	unmarked   int // calls made without the mark of a cloud plan
	refused    int // calls that ended with ModelBack
	onCall     func(call int) error
	calls      int
}

func (g *outageGen) StaysLocal(context.Context) bool { return !g.open }

func (g *outageGen) PlanCall(ctx context.Context) (context.Context, bool) {
	g.plans++
	if g.open {
		return digest.WithCloudPlan(ctx), false
	}
	return ctx, true
}

func (g *outageGen) Generate(ctx context.Context, sys, user, session string) (string, *digest.Usage, string, error) {
	g.calls++
	planned := digest.CloudPlanned(ctx)
	if !planned {
		g.unmarked++
	}
	if planned && (g.back || !g.open) {
		g.refused++
		return "", nil, "", &localonly.Waiting{Reason: localonly.ModelBack}
	}
	if g.onCall != nil {
		if err := g.onCall(g.calls); err != nil {
			return "", nil, "", err
		}
	}
	return g.smallGenerator.Generate(ctx, sys, user, session)
}

func (w *localWindow) outage() *outageGen {
	gen := &outageGen{smallGenerator: w.gen}
	w.pipe.generator = gen
	return gen
}

// giveUp has the local model fail at the channel's digest until it is skipped.
func (w *localWindow) giveUp(channelID string) {
	w.t.Helper()
	digests, err := w.db.GetDigestsCreatedAfter("channel", "0000-01-01T00:00:00Z")
	require.NoError(w.t, err)
	for _, d := range digests {
		if d.ChannelID != channelID {
			continue
		}
		for range 3 {
			_, _, err := w.db.RecordLocalFailure(prompts.TracksExtractBatch, localItem(d), time.Now())
			require.NoError(w.t, err)
		}
	}
	require.Equal(w.t, 1, w.skipped())
}

const anyTopic = "\nTopic: "

// A run planned for the cloud reads every digest in one batch, the one given up
// on included. It starts beside a local run that is still ending and leaves
// alone what that one remembers.
func TestTracks_PlansForTheCloudWhileOpen(t *testing.T) {
	w := newLocalWindow(t, 3)
	gen := w.outage()
	gen.open = true
	w.giveUp("C1")
	cut := cutRuns{oneFirst: true, read: map[string]bool{"left alone": true}}
	w.pipe.cut = cut
	w.pipe.running.Lock()
	defer w.pipe.running.Unlock()

	require.NoError(t, w.run())
	assert.Len(t, w.gen.answered, 1)
	assert.Equal(t, 3, w.gen.timesAnswered(anyTopic))
	assert.Equal(t, 1, gen.plans, "one question a run")
	assert.Zero(t, gen.unmarked)
	assert.Equal(t, cut, w.pipe.cut)
}

// However often the model comes back in between, the run ends at its first
// batch, no digest is charged and the watermark stays. The next run is a local one.
func TestTracks_BackInBetween(t *testing.T) {
	w := newLocalWindow(t, 3)
	gen := w.outage()
	w.giveUp("C1")
	require.NoError(t, w.db.OweTrackRetryDigests([]int{w.digestOf("C2")}))
	owed := w.retryRows()
	gen.open, gen.back = true, true
	for range maxBatchRetryAttempts + 1 {
		require.True(t, digest.ProviderDeferred(w.run()))
	}
	assert.Equal(t, maxBatchRetryAttempts+1, gen.refused, "the first batch stops the run")
	assert.Zero(t, gen.unmarked)
	assert.Empty(t, w.gen.answered, "no model got the text")
	assert.Empty(t, w.failing())
	assert.Equal(t, 1, w.skipped())
	assert.Equal(t, owed, w.retryRows())
	assert.Equal(t, cutRuns{}, w.pipe.cut)

	gen.open = false
	w.pipe.running.Lock()
	require.ErrorIs(t, w.run(), ErrStillRunning, "a local run takes the lock")
	w.pipe.running.Unlock()
	require.NoError(t, w.run())
	assert.Equal(t, 2, w.gen.timesAnswered(anyTopic), "without the one given up on")
	assert.Empty(t, w.retryRows())
}

// Sending opens in the middle of a run planned for the local model. Its calls
// stay unmarked, so the guard decides about each by its own rules. One that was
// sent and failed is no failure of the local model.
func TestTracks_LocalRunThatTurnsToSending(t *testing.T) {
	w := newLocalWindow(t, 4)
	gen := w.outage()
	gen.onCall = func(call int) error {
		if call == 1 {
			gen.open = true
			return &localonly.ItemError{Kind: localonly.TooLong}
		}
		return errors.New("overloaded")
	}
	require.Error(t, w.run())
	assert.Equal(t, 1, gen.plans)
	assert.Equal(t, 3, gen.calls, "the batch and its two halves")
	assert.Equal(t, 3, gen.unmarked)
	assert.Zero(t, gen.refused)
	assert.Empty(t, w.failing())
	assert.Zero(t, w.skipped())
}

func (w *localWindow) retryRows() (rows []string) {
	w.t.Helper()
	res, err := w.db.Query(`SELECT digest_id || ':' || attempts FROM track_retry_digests ORDER BY digest_id`)
	require.NoError(w.t, err)
	defer res.Close()
	for res.Next() {
		var row string
		require.NoError(w.t, res.Scan(&row))
		rows = append(rows, row)
	}
	require.NoError(w.t, res.Err())
	return rows
}
