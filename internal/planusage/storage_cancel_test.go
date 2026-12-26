package planusage

import (
	"context"
	"sync"
	"testing"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/harness/claude"

	"github.com/stretchr/testify/require"
)

type pausedClaudeStore struct {
	*db.DB
	entered, release chan struct{}
	point            string
	once             sync.Once
}

func (s *pausedClaudeStore) pause() { s.once.Do(func() { close(s.entered) }); <-s.release }
func (s *pausedClaudeStore) PlanUsageSamplesSinceContext(ctx context.Context, key string, since time.Time) ([]db.PlanUsageSample, error) {
	samples, err := s.DB.PlanUsageSamplesSinceContext(ctx, key, since)
	if s.point == "history" {
		s.pause()
	}
	return samples, err
}
func (s *pausedClaudeStore) UpsertPlanUsageStatusContext(ctx context.Context, st db.PlanUsageStatus) error {
	if s.point == "publication" {
		s.pause()
	}
	return s.DB.UpsertPlanUsageStatusContext(ctx, st)
}

func TestPollOnce_CancelDuringStorageDoesNotPublish(t *testing.T) {
	for _, point := range []string{"history", "publication"} {
		t.Run(point, func(t *testing.T) {
			read := okRead()
			p, d := newPoller(t, read, at(10, 0))
			_, err := p.PollOnce(context.Background())
			require.NoError(t, err)
			before, err := d.GetPlanUsageStatus()
			require.NoError(t, err)
			store := &pausedClaudeStore{DB: d, point: point, entered: make(chan struct{}), release: make(chan struct{})}
			p.Store = store
			p.Now = func() time.Time { return at(10, 5) }
			p.failures = 3
			if point == "publication" {
				read.push(claude.UsageSnapshot{}, usageErr("network"))
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() { _, err := p.PollOnce(ctx); done <- err }()
			<-store.entered
			cancel()
			close(store.release)
			require.ErrorIs(t, <-done, context.Canceled)
			after, err := d.GetPlanUsageStatus()
			require.NoError(t, err)
			require.Equal(t, before, after)
			require.Equal(t, 3, p.failures)
			// Claude samples still precede status. Unpublished observations remain
			// invisible to the published-history query after cancellation.
			var limits []WindowLimit
			limits, err = DecodeWindowLimits(before.LimitsJSON)
			require.NoError(t, err)
			for _, l := range limits {
				if l.ResetsAt != nil {
					reset := *l.ResetsAt
					history, err := d.PlanUsageHistory(l.Key, at(9, 0), *before.FetchedAt, reset)
					require.NoError(t, err)
					for _, s := range history {
						require.False(t, s.TakenAt.After(*before.FetchedAt))
					}
				}
			}
		})
	}
}
