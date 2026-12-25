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
	unread     bool // the outage cannot be read after the plan: the work counts as local
	plans      int
	unmarked   int // calls made without the mark of a cloud plan
}

func (g *outageGen) StaysLocal(ctx context.Context) bool {
	return (!g.open || g.unread) && len(digest.RawSourcesFor(ctx)) > 0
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

func (r *unitRig) outage() *outageGen {
	gen := &outageGen{limitGen: r.gen}
	r.p.generator = gen
	return gen
}

// One call holds every unit and the full registry, the unit passed over and the
// one that failed included, as with the sources unticked.
func TestIdeasConsolidate_PlansForTheCloudWhileOpen(t *testing.T) {
	r := newUnitRig(t, "a", "poison", "failed", "d")
	gen := r.outage()
	gen.open = true
	r.know(1, "Known", "its essence")
	poison := fmt.Sprintf("stream digest %d", r.ids["poison"])
	failed := fmt.Sprintf("stream digest %d", r.ids["failed"])
	for _, item := range slices.Concat(slices.Repeat([]string{poison}, 3), []string{failed}) {
		_, _, err := r.d.RecordLocalFailure("ideas.consolidate", item, time.Now())
		require.NoError(t, err)
	}

	_, err := r.run()
	require.NoError(t, err)
	assert.Equal(t, []string{"a poison failed d"}, r.gen.took())
	assert.Contains(t, r.lastPrompt(), "its essence")
	assert.Equal(t, r.ids["d"], r.floor())
	assert.Equal(t, 1, gen.plans, "one question a plan")
	assert.Zero(t, gen.unmarked)
}

// The model goes away in the middle of a run that already cut its input: what
// is left goes to the cloud in one portion, with the full registry.
func TestIdeasConsolidate_OpensDuringARun(t *testing.T) {
	r := newUnitRig(t, "a", "b", "c", "d", "e", "f", "g", "h")
	gen := r.outage()
	r.know(1, "Known", "its essence")
	r.gen.on = func(call int) error {
		switch call {
		case 1, 2, 3:
			return tooLong()
		case 4:
			gen.open = true
		}
		return nil
	}
	_, err := r.run()
	require.NoError(t, err)
	took := r.gen.took()
	require.Len(t, took, 5)
	assert.Equal(t, []string{"a b", "c d e f g h"}, took[3:])
	assert.Contains(t, r.lastPrompt(), "its essence")
	assert.NotContains(t, r.lastPrompt(), titlesOnlyNote)
	assert.Equal(t, r.ids["h"], r.floor())
	assert.Empty(t, r.rows())
}

// The owner's Find Ideas gets the reason alone from the same error (cmd's
// ownerError).
func TestIdeasConsolidate_BackInBetween(t *testing.T) {
	r := newUnitRig(t, "a", "failed", "c")
	gen := r.outage()
	item := fmt.Sprintf("stream digest %d", r.ids["failed"])
	_, _, err := r.d.RecordLocalFailure("ideas.consolidate", item, time.Now())
	require.NoError(t, err)
	before := r.rows()
	gen.open, gen.back = true, true
	for range 3 {
		_, err := r.run()
		requireModelBack(t, err)
		assert.Equal(t, "The local model is back. Try again.", localonly.AsWait(err).Error())
	}
	assert.Empty(t, r.gen.took(), "no model got the text")
	assert.Zero(t, r.floor())
	assert.Subset(t, r.rows(), before, "the count stays")
	assert.NotContains(t, fmt.Sprint(r.rows()), "skipped")

	gen.open = false
	_, err = r.run()
	require.NoError(t, err)
	assert.Equal(t, []string{"a", "failed", "c"}, r.gen.took(), "the portions of the local model")
	assert.Equal(t, r.ids["c"], r.floor())
}

// A useless reply of the cloud is no attempt of the local model, although the
// guard says "local" on both sides of the call: the outage could not be read
// before it, and the model was back after it.
func TestIdeas_BadCloudReplyIsNoLocalAttempt(t *testing.T) {
	for name, rig := range map[string]func() (*outageGen, func() error, func() []string){
		"e-mail": func() (*outageGen, func() error, func() []string) {
			r := newMailRig(t, "a")
			return r.outage(), r.run, r.rows
		},
		"consolidation": func() (*outageGen, func() error, func() []string) {
			r := newUnitRig(t, "a")
			return r.outage(), func() error { _, err := r.run(); return err }, r.rows
		},
	} {
		t.Run(name, func(t *testing.T) {
			gen, run, rows := rig()
			gen.open, gen.unread, gen.invent = true, true, true
			gen.on = func(int) error { gen.open = false; return nil }
			require.NoError(t, run(), "made-up refs are dropped, as for any cloud reply")
			assert.Len(t, gen.took(), 1)
			assert.Zero(t, gen.unmarked)
			assert.Empty(t, rows())
		})
	}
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
