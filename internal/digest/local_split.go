package digest

import (
	"context"

	"watchtower/internal/db"
)

// A channel's window that is too long for the local model is digested in
// pieces, oldest first. Each piece is a window like any other: it ends on a
// whole second, moves the channel's mark there, and leaves its running summary
// for the next one. A reply cut off from its parent is shown without it, as it
// is past the load limit and between two cycles. Only a piece that cannot be
// made smaller counts as a failed attempt.

// StaysLocal reports whether the call on ctx would run on the local model. One
// of a plan for the cloud never does, whatever the guard could read by now: no
// failure of it counts as the local model's.
func StaysLocal(ctx context.Context, gen Generator) bool {
	if CloudPlanned(ctx) {
		return false
	}
	gen = ResolveGenerator(ctx, gen)
	if local, ok := gen.(interface{ StaysLocal(context.Context) bool }); ok {
		return local.StaysLocal(ctx)
	}
	if wrapper, ok := gen.(generatorWrapper); ok {
		return StaysLocal(ctx, wrapper.wrappedGenerator())
	}
	return false
}

type cloudPlanKey struct{}

// WithCloudPlan says that the work of the calls on ctx was sized for the cloud,
// although it may hold raw text of a ticked source.
func WithCloudPlan(ctx context.Context) context.Context {
	return context.WithValue(ctx, cloudPlanKey{}, true)
}

// CloudPlanned reports whether ctx carries WithCloudPlan.
func CloudPlanned(ctx context.Context) bool {
	planned, _ := ctx.Value(cloudPlanKey{}).(bool)
	return planned
}

// PlanCall answers in one question whether the calls on ctx would run on the
// local model and under which context to make them, so the plan and its calls
// cannot disagree. A generator with a PlanCall of its own decides; for any
// other it is StaysLocal and ctx as it is.
func PlanCall(ctx context.Context, gen Generator) (planned context.Context, local bool) {
	gen = ResolveGenerator(ctx, gen)
	if planner, ok := gen.(interface {
		PlanCall(context.Context) (context.Context, bool)
	}); ok {
		return planner.PlanCall(ctx)
	}
	if wrapper, ok := gen.(generatorWrapper); ok {
		return PlanCall(ctx, wrapper.wrappedGenerator())
	}
	return ctx, StaysLocal(ctx, gen)
}

// PlanFor is PlanCall for the calls of a tag. The context it returns for them is
// ctx without the tag, which each call still names itself.
func PlanFor(ctx context.Context, gen Generator, tag string) (planned context.Context, local bool) {
	tagged, local := PlanCall(WithSource(ctx, tag), gen)
	if CloudPlanned(tagged) {
		ctx = WithCloudPlan(ctx)
	}
	return ctx, local
}

func isVisible(m db.Message) bool { return m.Text != "" && !m.IsDeleted }

// smaller returns the older half of the entry, by visible messages, cut
// between two seconds and past the window's start. When there is no such cut
// it leaves out the second the window opens on when that is the channel's mark,
// which covers it. What the mark does not know of is lost then: a message of
// that second that came late, or a second past BoundarySecondRowLimit (its mark
// is one second further). False when neither makes the entry smaller. The messages are in order of time.
func (e batchEntry) smaller() (batchEntry, bool) {
	cut, visible, seen := 0, 0, 0
	for i := range len(e.msgs) - 1 {
		if isVisible(e.msgs[i]) {
			seen++
		}
		at := e.msgs[i].TSUnix
		if seen == 0 || seen == e.visibleCount || at <= e.since || at == e.msgs[i+1].TSUnix {
			continue
		}
		if cut > 0 && seen > e.visibleCount/2 {
			break
		}
		cut, visible = i+1, seen
	}
	if cut > 0 {
		return e.firstMessages(cut, visible), true
	}

	opening, visible := 0, e.visibleCount
	for opening < len(e.msgs) && e.msgs[opening].TSUnix <= e.since {
		if isVisible(e.msgs[opening]) {
			visible--
		}
		opening++
	}
	if e.unmarked || e.chosen || opening == 0 || visible == 0 {
		return e, false
	}
	e.msgs, e.visibleCount, e.behind = e.msgs[opening:], visible, true
	return e, true
}

func (e batchEntry) firstMessages(n, visible int) batchEntry {
	e.msgs, e.visibleCount, e.behind = e.msgs[:n], visible, true
	e.consideredThrough = newestTS(e.msgs)
	return e
}

// through is the entry up to tsUnix, where an earlier run cut it.
func (e batchEntry) through(tsUnix float64) batchEntry {
	n, visible := 0, 0
	for n < len(e.msgs) && e.msgs[n].TSUnix <= tsUnix {
		if isVisible(e.msgs[n]) {
			visible++
		}
		n++
	}
	if n == len(e.msgs) || visible == 0 || tsUnix <= e.since {
		return e
	}
	return e.firstMessages(n, visible)
}

// generateFitting digests as much of the entry as the local model takes, and
// returns that part. A prompt the model was not given costs no call. After one
// it was given there may be no call or no time left to go on: the next run
// then starts from the smaller part.
func (p *Pipeline) generateFitting(ctx context.Context, e batchEntry, agg *batchAggregator, nowUnix float64) (batchEntry, *DigestResult, *Usage, int, error) {
	for {
		result, usage, pv, err := p.generateChannelDigest(ctx, e.channelID, e.channelName, e.msgs, e.since, nowUnix)
		if !tooLongForLocal(err) {
			return e, result, usage, pv, err
		}
		less, ok := e.smaller()
		if !ok {
			return e, result, usage, pv, err
		}
		if less.msgs[0].TSUnix != e.msgs[0].TSUnix { // cut at the front, not into a half
			p.logger.Printf("digest: channel %s: left out %d message(s) of the second the last digest ended on: too long for the local model",
				e.channelID, e.visibleCount-less.visibleCount)
		}
		e = less
		if _, sent := localItemFailure(err); sent && (ctx.Err() != nil || !agg.takeCall()) {
			p.resumeAt(e.localItem(), e.consideredThrough)
			return e, nil, usage, pv, localRetry(err)
		}
	}
}

// catchUp goes on with the channels that were cut. They take turns, one piece
// each, while the run has calls left; what remains follows in the next run.
func (p *Pipeline) catchUp(ctx context.Context, total, workers int, agg *batchAggregator, nowUnix float64) {
	for {
		windows := agg.takeBehind()
		if len(windows) == 0 || ctx.Err() != nil || agg.deferred.Load() {
			return
		}
		var batches [][]batchEntry
		for _, e := range p.planLocal(p.applyDigestCooldown(p.buildBatchEntries(windows, nowUnix))) {
			if e.consideredThrough <= e.since {
				continue // only the second the last piece ended on
			}
			if !agg.takeCall() {
				p.logger.Printf("digest: no calls left in this run: the rest of the channels too long for the local model follows in the next one")
				break
			}
			e.behind = true
			batches = append(batches, []batchEntry{e})
		}
		total += len(batches)
		p.runBatches(ctx, batches, total, workers, agg, nowUnix)
	}
}
