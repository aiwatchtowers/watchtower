package ideas

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/digest"
	"watchtower/internal/localonly"
)

// outageGen stands in for the guard while the local model is missing: open says
// that calls are planned for the cloud, back that the model has returned by the
// time of the call.
type outageGen struct {
	*limitGen
	open, back bool
	plans      int
	unmarked   int // calls made without the mark of a cloud plan
}

func (g *outageGen) StaysLocal(ctx context.Context) bool {
	return !g.open && len(digest.RawSourcesFor(ctx)) > 0
}

func (g *outageGen) PlanCall(ctx context.Context) (context.Context, bool) {
	g.plans++
	if g.open {
		return digest.WithCloudPlan(ctx), false
	}
	return ctx, g.StaysLocal(ctx)
}

func (g *outageGen) Generate(ctx context.Context, system, user, session string) (string, *digest.Usage, string, error) {
	planned := digest.CloudPlanned(ctx)
	if !planned {
		g.unmarked++
	}
	if planned && (g.back || !g.open) {
		return "", nil, "", &localonly.Waiting{Reason: localonly.ModelBack}
	}
	return g.limitGen.Generate(ctx, system, user, session)
}

func requireModelBack(t *testing.T, err error) {
	t.Helper()
	require.True(t, digest.ProviderDeferred(err), "%v", err)
	var wait *localonly.Waiting
	require.ErrorAs(t, err, &wait)
	require.Equal(t, localonly.ModelBack, wait.Reason)
}

func (r *mailRig) outage() *outageGen {
	gen := &outageGen{limitGen: r.gen}
	r.p.generator = gen
	return gen
}

// One call holds every thread, the one passed over and the one that failed
// included, as with mail unticked.
func TestIdeasEmail_PlansForTheCloudWhileOpen(t *testing.T) {
	r := newMailRig(t, "alpha", "poison", "gamma", "beta")
	gen := r.outage()
	gen.open = true
	poison := fmt.Sprintf("gmail:%d:thr-poison@m-poison", r.acct)
	gamma := fmt.Sprintf("gmail:%d:thr-gamma@m-gamma", r.acct)
	for _, item := range slices.Concat(slices.Repeat([]string{poison}, 3), []string{gamma}) {
		_, _, err := r.d.RecordLocalFailure("ideas.digest_email", item, time.Now())
		require.NoError(t, err)
	}

	require.NoError(t, r.run())
	assert.Equal(t, []string{"alpha poison gamma beta"}, r.gen.took())
	assert.Equal(t, 4, r.floor())
	assert.Equal(t, 1, gen.plans, "one question a plan")
	assert.Zero(t, gen.unmarked)
}

func TestIdeasEmail_BackInBetween(t *testing.T) {
	r := newMailRig(t, "a", "b", "c", "d")
	gen := r.outage()
	r.p.rememberMailBatch(gmailBox(r.acct), 2) // an earlier local run was cut short
	gen.open, gen.back = true, true
	for range 3 {
		requireModelBack(t, r.run())
	}
	assert.Empty(t, r.gen.took(), "no model got the text")
	assert.Empty(t, r.rows())
	assert.Zero(t, r.floor())
	assert.Empty(t, r.digests())

	gen.open = false
	require.NoError(t, r.run())
	assert.Equal(t, []string{"a b", "c d"}, r.gen.took(), "the portions of the local model")
	assert.Equal(t, 4, r.floor())
	assert.Empty(t, r.rows())
}

// A backfill waits at the chunk it was at.
func TestIdeasEmail_BackInBetweenOfABackfill(t *testing.T) {
	r := newMailRig(t, "a", "b")
	gen := r.outage()
	gen.open, gen.back = true, true
	from := time.Unix(r.base, 0)
	for range 3 {
		reached, complete, err := r.p.BackfillEmail(context.Background(), r.acct, from, time.Now())
		requireModelBack(t, err)
		assert.False(t, complete)
		assert.Equal(t, from.Unix(), reached.Unix())
	}
	assert.Empty(t, r.rows())
}
