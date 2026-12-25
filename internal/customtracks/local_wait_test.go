package customtracks

import (
	"context"
	"errors"
	"testing"

	"watchtower/internal/aiconsent"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/localonly"
	"watchtower/internal/providerrouting"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newWaitFixture(t *testing.T) (*db.DB, []int) {
	t.Helper()
	d, err := db.Open(":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { d.Close() })
	seedActivity(t, d)
	return d, []int{newCustomTrack(t, d, "ONE"), newCustomTrack(t, d, "TWO")}
}

func waiting(t *testing.T, d *db.DB) bool {
	t.Helper()
	rows, err := d.LocalWaiting("customtrack.run")
	require.NoError(t, err)
	return len(rows) == 1
}

// A scan that waits, for the local model or for a provider's quota, stops the
// run: the other tracks would wait too. No track loses an attempt and no
// watermark moves; the next run scans them all. Only the local model's wait is
// noted as such.
func TestRun_WaitStopsAndRecordsNoFailure(t *testing.T) {
	for name, tc := range map[string]struct {
		wait error
		row  bool
	}{
		"local model":    {&localonly.Waiting{Reason: localonly.ServerDown}, true},
		"provider quota": {&providerrouting.Deferred{Provider: "claude"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			d, ids := newWaitFixture(t)
			gen := &mockGenerator{err: tc.wait}
			p := New(d, gen, "", nil)
			ctx := aiconsent.WithAdmitted(context.Background(), "phase:custom_tracks")

			for range maxDailyScanAttempts + 1 {
				_, err := p.Run(ctx)
				require.True(t, digest.ProviderDeferred(err), "err = %v", err)
			}
			assert.Equal(t, maxDailyScanAttempts+1, gen.calls, "one call a run")
			for _, id := range ids {
				assert.Zero(t, scanAttempts(t, d, id))
				assert.Empty(t, watermark(t, d, id))
			}
			assert.Equal(t, tc.row, waiting(t, d))

			gen.err, gen.out = nil, `{"events":[]}`
			_, err := p.Run(ctx)
			require.NoError(t, err)
			for _, id := range ids {
				assert.NotEmpty(t, watermark(t, d, id))
			}
			assert.False(t, waiting(t, d))
		})
	}
}

func TestRun_OrdinaryErrorsAreFailures(t *testing.T) {
	for name, cause := range map[string]error{
		"cloud":        errors.New("boom"),
		"at the track": &localonly.ItemError{Kind: localonly.BadReply},
	} {
		t.Run(name, func(t *testing.T) {
			d, ids := newWaitFixture(t)
			_, err := New(d, &mockGenerator{err: cause}, "", nil).Run(context.Background())
			require.EqualError(t, err, "all 2 custom track scan(s) failed")
			for _, id := range ids {
				assert.Equal(t, 1, scanAttempts(t, d, id))
			}
		})
	}
}

// Scan history is the owner's action: it ends with the reason and leaves the
// track as it was.
func TestRunForTrackSince_LocalWaitEndsTheScan(t *testing.T) {
	d, ids := newWaitFixture(t)
	gen := &mockGenerator{err: &localonly.Waiting{Reason: localonly.ServerDown}}
	_, err := New(d, gen, "", nil).RunForTrackSince(context.Background(), ids[0], "1970-01-01T00:00:00Z")
	require.True(t, digest.ProviderDeferred(err))
	assert.Equal(t, 1, gen.calls)
	assert.Empty(t, watermark(t, d, ids[0]))
	assert.False(t, waiting(t, d))
}
