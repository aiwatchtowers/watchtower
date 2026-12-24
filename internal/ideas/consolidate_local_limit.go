package ideas

import (
	"context"
	"slices"

	"watchtower/internal/localonly"
	"watchtower/internal/prompts"
)

// unitPlan is what earlier failures of the local model ask of the next input.
// The zero value, a cloud call's, asks nothing.
type unitPlan struct {
	limit   int                    // the most units, 0 for any
	failing map[string]bool        // the units that go alone
	skipped func(item string) bool // the units passed over; nil for none
}

func (p *Pipeline) planUnits(ctx context.Context, limit int) unitPlan {
	if !p.staysLocal(ctx, prompts.IdeasConsolidate) {
		return unitPlan{limit: limit}
	}
	return unitPlan{
		limit:   limit,
		failing: p.localFailing(prompts.IdeasConsolidate),
		skipped: func(item string) bool { return p.localSkipped(prompts.IdeasConsolidate, item) },
	}
}

// localRun is the progress of one consolidate run through the units its first
// input held. A cloud run needs one call for them, the local model may need
// several, each committing its own part.
type localRun struct {
	left  int // the units of the first input still to do
	limit int // the most units the next call may hold, 0 for any
	// registryCap is how many registry entries a local prompt may show, 0 for
	// all, -1 for none.
	registryCap int
}

func (r *localRun) begin(in *consolidateInput) {
	if r.left == 0 {
		r.left = in.included
	}
}

// finish notes that the input is done and reports whether the run is. It goes
// on after a unit that had to go alone: that one cut the input short.
func (r *localRun) finish(in *consolidateInput) bool {
	r.left -= in.included
	r.limit = min(2*r.limit, r.left)
	return r.left == 0 && !in.cutAtFailing
}

// smaller sets up another try at the input the local model failed at with err,
// false when there is nothing smaller: half the units, then, for one unit too
// long, half the registry. The registry is no part of the unit, which must not
// be given up on for its length.
func (r *localRun) smaller(in *consolidateInput, registryShown int, err error) bool {
	switch {
	case in.included > 1:
		r.limit = in.included / 2
	case tooLongForLocal(err) && registryShown > 0:
		r.limit = 1
		if r.registryCap = registryShown / 2; r.registryCap == 0 {
			r.registryCap = -1
		}
	default:
		return false
	}
	return true
}

// afterUnitFailure decides how a run goes on after err: again with a smaller
// input, past the unit when it is given up on (both nil), or not at all.
func (p *Pipeline) afterUnitFailure(ctx context.Context, run *localRun, in *consolidateInput, registryShown int, err error) (again bool, _ error) {
	if !localonly.IsItemError(err) {
		return false, err
	}
	if run.smaller(in, registryShown, err) {
		p.logf("ideas: consolidate of %d unit(s): %v; trying less at once", in.included, err)
		return true, nil
	}
	if err := p.countLocalFailure(ctx, prompts.IdeasConsolidate, in.units[0], err); err != nil {
		return false, err
	}
	return false, p.consumeWithoutOps(in)
}

// citesOnlyInvented reports whether the ops cite refs and none was shown.
func (in *consolidateInput) citesOnlyInvented(ops []consolidateOp) bool {
	cited := false
	for _, op := range ops {
		mentions := op.Mentions
		if op.Mention != nil {
			mentions = append(slices.Clone(mentions), *op.Mention)
		}
		for _, m := range mentions {
			if len(in.mentionSources(m)) > 0 {
				return false
			}
			cited = true
		}
	}
	return cited
}

// clearLocalUnits forgets the attempts at units that succeeded.
func (p *Pipeline) clearLocalUnits(in *consolidateInput) {
	for item := range p.localFailing(prompts.IdeasConsolidate) {
		if slices.Contains(in.units, item) {
			p.clearLocalFailure(prompts.IdeasConsolidate, item)
		}
	}
}
