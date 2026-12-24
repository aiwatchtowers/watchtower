package tracks

import (
	"context"
	"log"
	"testing"
	"time"

	"watchtower/internal/aiconsent"
	"watchtower/internal/digest"
	"watchtower/internal/localonly"
	"watchtower/internal/providerrouting"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// scriptedGenerator fails call n with errs[n-1] and answers once the script is
// over or its entry is nil.
type scriptedGenerator struct {
	errs     []error
	calls    int
	response string
}

func (g *scriptedGenerator) Generate(_ context.Context, sys, user, _ string) (string, *digest.Usage, string, error) {
	g.calls++
	if g.calls <= len(g.errs) && g.errs[g.calls-1] != nil {
		return "", nil, "", g.errs[g.calls-1]
	}
	return answerForFirstChannel(g.response, sys+user), nil, "", nil
}

// A run whose batch waits, for the local model or for a provider's quota, stops
// there: the waiting batch owes no retry, and the error keeps the run from
// being stamped. Only the local model's wait is noted as such.
func TestRunForWindow_WaitStopsTheRunAndChargesNothing(t *testing.T) {
	wait := &localonly.Waiting{Reason: localonly.ServerDown}
	quota := &providerrouting.Deferred{Provider: "claude"}
	for name, tc := range map[string]struct {
		errs     []error
		calls    int
		deferred bool
		owed     bool
		waiting  bool
	}{
		"the first batch waits":             {errs: []error{wait}, calls: 1, deferred: true, waiting: true},
		"a batch worked, the next waits":    {errs: []error{nil, wait}, calls: 2, deferred: true, waiting: true},
		"the first batch has no quota":      {errs: []error{quota}, calls: 1, deferred: true},
		"a batch worked, the next has none": {errs: []error{nil, quota}, calls: 2, deferred: true},
		"an ordinary error goes on":         {errs: []error{errBatchGenerator}, calls: 2, owed: true},
		"a failure at the item is a charge": {errs: []error{&localonly.ItemError{Kind: localonly.BadReply}}, calls: 2, owed: true},
	} {
		t.Run(name, func(t *testing.T) {
			database := testDB(t)
			gen := &scriptedGenerator{errs: tc.errs, response: seedTrackWindow(t, database, 16)}
			owner, err := database.ResolveOwner()
			require.NoError(t, err)
			cfg := testConfig()
			cfg.AI.Workers = 1
			now := time.Now()
			ctx := aiconsent.WithAdmitted(context.Background(), "phase:tracks")

			_, err = New(database, cfg, gen, log.Default()).RunForWindow(ctx, owner,
				float64(now.Add(-3*time.Hour).Unix()), float64(now.Unix()))

			assert.Equal(t, tc.deferred, digest.ProviderDeferred(err), "err = %v", err)
			if !tc.deferred {
				require.NoError(t, err, "a partial failure stays a success")
			}
			assert.Equal(t, tc.calls, gen.calls)
			assert.Equal(t, tc.owed, retryDigestCount(t, database) > 0)
			waiting, err := database.LocalWaitingByTag()
			require.NoError(t, err)
			assert.Equal(t, tc.waiting, len(waiting) > 0)
		})
	}
}

// A digest already owed keeps its attempts while the local model is away.
func TestRunForWindow_LocalWaitKeepsOwedDigests(t *testing.T) {
	database := testDB(t)
	response := seedTrackWindow(t, database, 16)
	owner, err := database.ResolveOwner()
	require.NoError(t, err)
	cfg := testConfig()
	cfg.AI.Workers = 1
	now := time.Now()
	from, to := float64(now.Add(-3*time.Hour).Unix()), float64(now.Unix())
	ctx := aiconsent.WithAdmitted(context.Background(), "phase:tracks")

	partial := &scriptedGenerator{errs: []error{errBatchGenerator}, response: response}
	_, err = New(database, cfg, partial, log.Default()).RunForWindow(ctx, owner, from, to)
	require.NoError(t, err)
	owed := retryDigestCount(t, database)
	require.Positive(t, owed)

	wait := &localonly.Waiting{Reason: localonly.OnBattery}
	away := &scriptedGenerator{errs: []error{wait, wait}}
	_, err = New(database, cfg, away, log.Default()).RunForWindow(ctx, owner, from, to, futureWatermark())
	require.True(t, digest.ProviderDeferred(err), "err = %v", err)
	assert.Equal(t, owed, retryDigestCount(t, database))
	var attempts int
	require.NoError(t, database.QueryRow(`SELECT MAX(attempts) FROM track_retry_digests`).Scan(&attempts))
	assert.Equal(t, 1, attempts)
}
