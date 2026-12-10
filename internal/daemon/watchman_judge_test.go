package daemon

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/watchmanact"
	"watchtower/internal/watchmangoal"
)

// A pass at start and on each tick, none while background AI is paused; a
// failed pass does not end the loop.
func TestWatchmanJudgePhase_OwnLoop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, _, _ := newBackfillDaemon(t)
		var passes atomic.Int32
		d.watchmanJudge = func(context.Context, time.Time) error {
			passes.Add(1)
			return errors.New("no model")
		}
		fc := newFakeConsent(consentAllowed)
		d.SetConsent(fc.read)
		stop := d.startWatchmanJudge(context.Background())
		synctest.Wait()
		require.Equal(t, int32(1), passes.Load(), "a pass at start")
		time.Sleep(watchmanJudgeTick)
		synctest.Wait()
		require.Equal(t, int32(2), passes.Load(), "the tick, after a failed pass")
		fc.set(consentPausedByOwner)
		time.Sleep(watchmanJudgeTick)
		synctest.Wait()
		require.Equal(t, int32(2), passes.Load(), "no pass while paused")
		fc.set(consentAllowed)
		time.Sleep(watchmanJudgeTick)
		synctest.Wait()
		require.Equal(t, int32(3), passes.Load())
		stop()
	})
}

// Stopping cancels the run in hand and waits for it.
func TestWatchmanJudgePhase_StopWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, _, _ := newBackfillDaemon(t)
		d.SetConsent(newFakeConsent(consentAllowed).read)
		var ended atomic.Bool
		d.watchmanJudge = func(ctx context.Context, _ time.Time) error {
			<-ctx.Done()
			time.Sleep(time.Second) // puts the run back
			ended.Store(true)
			return ctx.Err()
		}
		stop := d.startWatchmanJudge(context.Background())
		synctest.Wait()
		stop()
		require.True(t, ended.Load())
	})
}

// A wired judge runs on the daemon's own database.
func TestWatchmanJudge_Wired(t *testing.T) {
	d, _, _ := newBackfillDaemon(t)
	d.startWatchmanJudge(context.Background())() // not wired: nothing runs
	d.SetWatchmanJudge(watchmanact.JudgeDeps{})
	require.NoError(t, d.watchmanJudge(context.Background(), time.Now()), "nothing is due")
}

// The consent is read again between the goals of one pass.
func TestWatchmanJudge_ReadsConsentDuringThePass(t *testing.T) {
	d, database, _ := newBackfillDaemon(t)
	for _, text := range []string{"one", "two"} {
		res, err := database.Exec(`INSERT INTO targets (text, level, custom_label, period_start, period_end, source_type)
			VALUES (?, 'custom', 'project', '2026-12-01', '2026-12-01', 'chat')`, text)
		require.NoError(t, err)
		id, _ := res.LastInsertId()
		_, err = watchmangoal.Set(context.Background(), database, watchmangoal.SetRequest{TargetID: id, Goal: text, Criteria: []string{"a"}, By: "owner_ui"})
		require.NoError(t, err)
		require.NoError(t, database.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: id, ArmedAt: time.Now(), ArmedBy: "cli"}))
	}
	_, err := database.Exec(`UPDATE watchman_goals SET judge_due_at = '2026-12-01T00:00:00Z'`)
	require.NoError(t, err)
	fc := newFakeConsent(consentAllowed)
	d.SetConsent(fc.read)
	gen := &pausingGenerator{pause: func() { fc.set(consentPausedByOwner) }}
	old := watchmanGeneratorFactory
	watchmanGeneratorFactory = func(*config.Config) digest.Generator { return gen }
	t.Cleanup(func() { watchmanGeneratorFactory = old })
	d.SetWatchmanJudge(watchmanact.JudgeDeps{})
	require.Error(t, d.watchmanJudge(context.Background(), time.Now()))
	require.Equal(t, 1, gen.calls)
}

type pausingGenerator struct {
	pause func()
	calls int
}

func (g *pausingGenerator) Generate(context.Context, string, string, string) (string, *digest.Usage, string, error) {
	g.calls++
	g.pause()
	return "", nil, "", errors.New("no model")
}
