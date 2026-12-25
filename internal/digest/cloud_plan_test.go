package digest

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// outageGen stands in for the guard while the local model is missing: open says
// that calls are planned for the cloud, back that the model has returned by the
// time of the call. The local model takes one channel at a time.
type outageGen struct {
	*limitGenerator
	open, back bool
	plans      int
	unmarked   int // calls made without the mark of a cloud plan
}

func (g *outageGen) StaysLocal(context.Context) bool { return !g.open }

func (g *outageGen) PlanCall(ctx context.Context) (context.Context, bool) {
	g.plans++
	if g.open {
		return WithCloudPlan(ctx), false
	}
	return ctx, true
}

func (g *outageGen) Generate(ctx context.Context, system, user, session string) (string, *Usage, string, error) {
	planned := CloudPlanned(ctx)
	if !planned {
		g.unmarked++
	}
	if g.open && !g.back {
		return g.limitGenerator.Generate(ctx, system, user, session)
	}
	if planned {
		return "", nil, "", testProviderWait{}
	}
	g.on = func(_ int, seen string) error {
		if strings.Contains(seen, " ") {
			return itemFailure{tooLong: true}
		}
		return nil
	}
	return g.limitGenerator.Generate(ctx, system, user, session)
}

func newOutageRig(t *testing.T, start float64) (*limitRig, *outageGen) {
	t.Helper()
	r := newLimitRig(t, start)
	gen := &outageGen{limitGenerator: r.gen}
	r.p = backfillPipeline(t, r.db, gen)
	return r, gen
}

func (r *limitRig) countRows(query string) int {
	r.t.Helper()
	var n int
	require.NoError(r.t, r.db.QueryRow(query).Scan(&n))
	return n
}

func TestChannelDigests_PlansForTheCloudWhileOpen(t *testing.T) {
	r, gen := newOutageRig(t, hourAgo())
	_, _, err := r.db.RecordLocalFailure(localItemTag, r.gen.ids["poison"]+"@0", time.Now())
	require.NoError(t, err)
	gen.open = true

	n, err := r.run()
	require.NoError(t, err)
	assert.Equal(t, 4, n)
	assert.Equal(t, []string{"alpha beta gamma poison"}, r.gen.took(), "one batch, as with the source unticked")
	assert.Equal(t, 1, gen.plans, "one question a plan")
	assert.Zero(t, gen.unmarked)
}

// A channel the local model gave up on is the cloud's while sending is open.
func TestChannelDigests_CloudPlanIncludesSkipped(t *testing.T) {
	from, to := backfillRange()
	r, gen := newOutageRig(t, from+3600)
	r.gen.bad["poison"] = errBadReply
	for range 3 {
		_, _, _ = r.p.RunBackfillWindow(context.Background(), 1, from, to)
	}
	require.Equal(t, 1, r.skipped())
	r.gen.took()

	gen.open, gen.unmarked = true, 0
	r.gen.on = nil
	delete(r.gen.bad, "poison")
	_, _, err := r.p.RunBackfillWindow(context.Background(), 1, from, to)
	require.NoError(t, err)
	assert.Equal(t, []string{"poison"}, r.gen.took())
	assert.Zero(t, gen.unmarked)
}

func TestChannelDigests_BackInBetween(t *testing.T) {
	r, gen := newOutageRig(t, hourAgo())
	gen.open, gen.back = true, true
	for range 3 {
		n, err := r.run()
		require.True(t, ProviderDeferred(err), "%v", err)
		assert.Zero(t, n)
	}
	assert.Empty(t, r.gen.took(), "no model got the text")
	assert.Zero(t, r.countRows(`SELECT COUNT(*) FROM ai_local_state`), "nothing is counted or skipped")
	assert.Zero(t, r.countRows(`SELECT COUNT(*) FROM channels WHERE digest_considered_ts IS NOT NULL`), "no mark moves")

	gen.open = false
	n, err := r.run()
	require.NoError(t, err)
	assert.Equal(t, 4, n)
	assert.Equal(t, []string{"alpha beta gamma poison", "alpha beta", "alpha", "beta", "gamma poison", "gamma", "poison"},
		r.gen.took(), "planned for the local model, which gets it in parts")
	assert.Zero(t, r.skipped())
}
