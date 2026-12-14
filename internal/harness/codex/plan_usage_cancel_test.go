package codex

import (
	"context"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"watchtower/internal/db"

	"github.com/stretchr/testify/require"
)

// A read can have a result ready when cancellation arrives. Returning that
// result must not let the adapter publish after the operation was cancelled.
type pausedCodexStore struct {
	*db.DB
	entered, release chan struct{}
	point            string
	reads            int
	once             sync.Once
}

func (s *pausedCodexStore) pause() { s.once.Do(func() { close(s.entered) }); <-s.release }
func (s *pausedCodexStore) GetCodexPlanUsageStatusContext(ctx context.Context) (*db.CodexPlanUsageStatus, error) {
	st, err := s.DB.GetCodexPlanUsageStatusContext(ctx)
	s.reads++
	if s.point == "retained" && s.reads == 2 {
		s.pause()
	}
	return st, err
}
func (s *pausedCodexStore) CodexPlanUsageHistoryContext(ctx context.Context, scope, key string, since, published, reset time.Time) ([]db.PlanUsageSample, error) {
	samples, err := s.DB.CodexPlanUsageHistoryContext(ctx, scope, key, since, published, reset)
	if s.point == "history" {
		s.pause()
	}
	return samples, err
}

func TestCodexPoller_CancelDuringStorageDoesNotPublish(t *testing.T) {
	for _, point := range []string{"history", "retained"} {
		for _, deadline := range []bool{false, true} {
			t.Run(point+"/"+fmtBoolForTest(deadline), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					d, err := db.Open(":memory:")
					require.NoError(t, err)
					defer d.Close()
					now := at(10, 0)
					scope := strings.Repeat("a", 64)
					reset := now.Add(time.Hour)
					require.NoError(t, StoreCodexUsage(d, now, testCodexSnapshot(scope, reset, 10)))
					before, err := d.GetCodexPlanUsageStatus()
					require.NoError(t, err)
					store := &pausedCodexStore{DB: d, point: point, entered: make(chan struct{}), release: make(chan struct{})}
					p := &CodexPoller{Store: store, Now: func() time.Time { return now.Add(time.Minute) }, failures: 3,
						Read: func(context.Context) (UsageSnapshot, error) {
							if point == "retained" {
								return UsageSnapshot{}, &UsageError{Code: "network"}
							}
							return testCodexSnapshot(scope, reset, 90), nil
						}}
					var ctx context.Context
					var cancel context.CancelFunc
					if deadline {
						ctx, cancel = context.WithTimeout(context.Background(), 100*time.Millisecond)
					} else {
						ctx, cancel = context.WithCancel(context.Background())
					}
					defer cancel()
					done := make(chan error, 1)
					go func() { _, err := p.PollOnce(ctx); done <- err }()
					<-store.entered
					if deadline {
						<-ctx.Done()
					} else {
						cancel()
					}
					close(store.release)
					require.ErrorIs(t, <-done, ctx.Err())
					after, err := d.GetCodexPlanUsageStatus()
					require.NoError(t, err)
					require.Equal(t, before, after)
					var count int
					require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM plan_usage_samples WHERE provider = 'codex'`).Scan(&count))
					require.Equal(t, 1, count)
					require.Equal(t, 3, p.failures, "a cancelled store does not change backoff")
				})
			})
		}
	}
}

func fmtBoolForTest(v bool) string {
	if v {
		return "deadline"
	}
	return "cancel"
}
