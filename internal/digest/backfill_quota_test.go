package digest

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/llmusage"
	"watchtower/internal/providers"
)

// limitedGenerator answers the first `answers` calls and fails the others with err.
type limitedGenerator struct {
	answers, calls int
	err            error
}

func (g *limitedGenerator) Generate(context.Context, string, string, string) (string, *Usage, string, error) {
	g.calls++
	if g.calls > g.answers {
		return "", nil, "", g.err
	}
	return validDigestJSON(), &Usage{Tokens: llmusage.Tokens{Input: 1}}, "", nil
}

// A spent AI limit stops a backfill chunk at the first call that meets it. What
// was digested before stays, and the next cycle does the rest. Any other
// failure still lets the other channels through.
func TestRunBackfillWindow_QuotaStopsTheOtherBatches(t *testing.T) {
	quota := fmt.Errorf("digest: %w", providers.WithFailure("acme", providers.Quota, errors.New("limit reached")))
	for name, tc := range map[string]struct {
		answers int
		err     error
		calls   int
	}{
		"quota at once":        {0, quota, 1},
		"quota after a digest": {1, quota, 2},
		"another failure":      {1, errors.New("bad answer"), 5},
	} {
		t.Run(name, func(t *testing.T) {
			database := testDB(t)
			seedUser(t, database, "U1", "alice", "Alice")
			from, to := backfillRange()
			for i := range 5 {
				id := fmt.Sprintf("1:C%d", i)
				seedChannel(t, database, id, id)
				seedRangeMessages(t, database, id, "text", from+3600, 5)
			}
			gen := &limitedGenerator{answers: tc.answers, err: tc.err}
			p := backfillPipeline(t, database, gen)
			p.cfg.Digest.BatchMaxChannels = 1 // one call per channel
			p.cfg.Digest.BatchMaxMessages = 5
			p.cfg.AI.Workers = 1

			res, _, err := p.RunBackfillWindow(context.Background(), 1, from, to)
			require.ErrorIs(t, err, tc.err)
			var chunk *ChunkErrors
			require.ErrorAs(t, err, &chunk)
			assert.Len(t, chunk.Errs, tc.calls-tc.answers)
			assert.Equal(t, tc.calls, gen.calls)
			assert.Equal(t, tc.answers, res.Digests)
			assert.False(t, res.Complete)

			// The limit is back: only the channels without a digest are asked for.
			gen.answers, gen.calls = 5, 0
			res, _, err = p.RunBackfillWindow(context.Background(), 1, from, to)
			require.NoError(t, err)
			assert.True(t, res.Complete)
			assert.Equal(t, 5-tc.answers, gen.calls)
		})
	}
}
