package memory

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/digest"
	"watchtower/internal/localonly"
)

// outageGen stands in for the guard while the local model is missing: open says
// that calls are planned for the cloud, back that the model has returned by the
// time of the call.
type outageGen struct {
	*mailLimitGen
	open, back  bool
	plans       int
	opensAtPlan int  // sending opens at this question, 0 for never
	unmarked    int  // calls made without the mark of a cloud plan
	refused     int  // calls planned for the cloud that the model's return stopped
	unread      bool // the outage cannot be read after the plan: the work counts as local
}

func (g *outageGen) StaysLocal(context.Context) bool { return !g.open || g.unread }

func (g *outageGen) PlanCall(ctx context.Context) (context.Context, bool) {
	g.plans++
	if g.plans == g.opensAtPlan {
		g.open = true
	}
	if g.open {
		return digest.WithCloudPlan(ctx), false
	}
	return ctx, true
}

func (g *outageGen) Generate(ctx context.Context, system, user, session string) (string, *digest.Usage, string, error) {
	planned := digest.CloudPlanned(ctx)
	if !planned {
		g.unmarked++
	}
	if planned && (g.back || !g.open) {
		g.refused++
		return "", nil, "", &localonly.Waiting{Reason: localonly.ModelBack}
	}
	return g.mailLimitGen.Generate(ctx, system, user, session)
}

func (r *mailLimitRig) outage() *outageGen {
	gen := &outageGen{mailLimitGen: r.gen}
	r.p.generator = gen
	return gen
}

// One call holds every thread, the one that failed included, as with mail
// unticked.
func TestMemoryMail_PlansForTheCloudWhileOpen(t *testing.T) {
	r := newMailLimitRig(t, "poison", "alpha", "beta")
	r.gen.bad["poison"] = badReply()
	r.run()
	require.Len(t, r.rows(), 1)
	r.gen.took()

	gen := r.outage()
	gen.open = true
	delete(r.gen.bad, "poison")
	r.run()
	assert.Equal(t, []string{"poison alpha beta"}, r.gen.took())
	assert.Equal(t, r.ts["beta"], r.watermark(1))
	assert.Equal(t, 1, gen.plans, "one question a plan")
	assert.Zero(t, gen.unmarked)
	assert.Empty(t, r.rows(), "the success clears the count")
}

func TestMemoryMail_BackInBetween(t *testing.T) {
	r := newMailLimitRig(t, "alpha", "poison", "beta")
	r.gen.bad["poison"] = badReply()
	r.run()
	require.Equal(t, []string{"failing 1:thr-poison@m-poison 1"}, r.rows())
	r.gen.took()
	watermark := r.watermark(1)

	gen := r.outage()
	gen.open, gen.back = true, true
	for range 3 {
		stats := r.run()
		var wait *localonly.Waiting
		require.ErrorAs(t, stats.Waits, &wait)
		assert.Equal(t, localonly.ModelBack, wait.Reason)
		assert.Zero(t, stats.GmailThreadsFailed)
	}
	assert.Empty(t, r.gen.took(), "no model got the text")
	assert.Equal(t, []string{"failing 1:thr-poison@m-poison 1"}, r.rows(), "nothing is counted")
	assert.Equal(t, watermark, r.watermark(1))

	gen.open = false
	delete(r.gen.bad, "poison")
	r.run()
	assert.Equal(t, []string{"poison", "beta"}, r.gen.took(), "the portions of the local model")
	assert.Equal(t, r.ts["beta"], r.watermark(1))
}

// A useless reply of the cloud is no attempt of the local model, although the
// guard says "local" on both sides of the call: the outage could not be read
// before it, and the model was back after it.
func TestMemoryMail_BadCloudReplyIsNoLocalAttempt(t *testing.T) {
	r := newMailLimitRig(t, "alpha")
	gen := r.outage()
	gen.wrong = map[string]bool{"alpha": true}
	gen.on = func(int) error { gen.open = false; return nil }
	gen.unread = true
	for range 3 {
		gen.open = true
		assert.Equal(t, 1, r.run().GmailThreadsFailed)
	}
	assert.Equal(t, []string{"alpha", "alpha", "alpha"}, r.gen.took())
	assert.Zero(t, gen.unmarked)
	assert.Empty(t, r.rows())
	assert.Zero(t, r.watermark(1), "the watermark stays, as after any bad cloud reply")
}

// A thread the local model could not take whole gets its messages back when
// sending opens before the next try, and that try is planned for the cloud too.
func TestMemoryMail_ShortenedThreadIsWholeForTheCloud(t *testing.T) {
	for name, back := range map[string]bool{"sent": false, "the model is back": true} {
		t.Run(name, func(t *testing.T) {
			r := newMailLimitRig(t)
			for i := range 4 {
				r.seed(1, "long", fmt.Sprintf("m%d", i), i*60)
			}
			r.gen.on = func(n int) error {
				if n == 1 {
					return &localonly.ItemError{Kind: localonly.TooLong}
				}
				return nil
			}
			gen := r.outage()
			gen.opensAtPlan, gen.back = 2, back // the first one is the run's
			stats := r.run()
			assert.Empty(t, r.rows())
			if back {
				assert.Equal(t, 1, gen.refused)
				assert.True(t, digest.ProviderDeferred(stats.Waits), "%v", stats.Waits)
				assert.Zero(t, r.watermark(1))
				return
			}
			require.Len(t, r.gen.calls, 2)
			assert.Contains(t, r.gen.calls[1], "(mail:m0)", "the whole thread")
			assert.Equal(t, r.ts["long"], r.watermark(1))
		})
	}
}
