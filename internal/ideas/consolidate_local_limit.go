package ideas

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"watchtower/internal/db"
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

// planUnits plans the next input of run. One for the cloud holds all that is
// left, also after the local model cut the inputs before it.
func (p *Pipeline) planUnits(local bool, run *localRun) unitPlan {
	if !local {
		return unitPlan{limit: run.left}
	}
	return unitPlan{
		limit:   run.limit,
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
	// more: that first input was cut at a unit that has to go alone, so the run
	// goes on after it. Its halves end at their limit and do not tell.
	more bool
	// registryStep is how far the registry of a local prompt is cut for the
	// unit at hand: 0 in full, 1 every entry by its title, each step more
	// without the older half of what is left.
	registryStep int
	registrySize int  // the entries of the uncut registry at the last call
	titlesOnly   bool // the uncut registry cannot fit even without material

	halved bool // the units were split, in this run or in the one before
	worked int  // the most units of a call that worked
}

// begin takes in as the run's input. It is false when in is larger than what an
// earlier run that was cut short left to start with (Pipeline.unitBatch): the
// caller then gathers again, with the limit set.
func (p *Pipeline) begin(local bool, r *localRun, in *consolidateInput) bool {
	if r.left > 0 {
		return true
	}
	r.left, r.more = in.included, in.cutAtFailing
	if in.memFloors != nil || p.unitBatch == 0 || p.unitBatch >= in.included || !local {
		return true
	}
	r.limit, r.halved = p.unitBatch, true
	p.unitBatch = 0
	return false
}

// cutShort notes for the next run how many units to start with, when the run
// was ended or has to wait after its units were split. A local call may take
// ten of the run's fifteen minutes, so starting with all of them again could use
// up every run and move no floor. What the units failed at says nothing here.
func (p *Pipeline) cutShort(r *localRun, in *consolidateInput, err error) {
	if in.memFloors != nil || !r.halved || localonly.IsItemError(err) {
		return
	}
	p.unitBatch = r.worked
	if r.worked == 0 {
		p.unitBatch = in.included
	}
}

// finish notes that the input is done and reports whether the run is. The next
// input starts with the full registry, or with all its titles if it cannot fit
// in full; entries left out are always back.
func (r *localRun) finish(in *consolidateInput) bool {
	r.registryStep = 0
	if r.titlesOnly {
		r.registryStep = 1
	}
	r.left -= in.included
	r.limit = min(2*r.limit, r.left)
	return r.left == 0 && !r.more
}

// smaller sets up another try at the input the local model failed at with err,
// false when there is nothing smaller: for a prompt too long the registry by its
// titles, then half the units, then, for one unit too long, less of the registry.
// The registry is no part of the unit, which must not be given up on for its
// length.
func (r *localRun) smaller(in *consolidateInput, err error) bool {
	switch {
	case tooLongForLocal(err) && r.registrySize > 0 && r.registryStep == 0:
		r.registryStep = 1
	case in.included > 1:
		r.limit, r.halved = in.included/2, true
	case tooLongForLocal(err) && canCutRegistry(r.registrySize, r.registryStep):
		r.limit = 1
		r.registryStep++
	default:
		return false
	}
	return true
}

// maxRegistryStep leaves the newest quarter of the entries.
const maxRegistryStep = 3

// registryEntries is how many of n entries a step shows, never none of some.
func registryEntries(n, step int) int {
	if step <= 1 || n == 0 {
		return n
	}
	return max(1, n>>(step-1))
}

// canCutRegistry reports whether the step after this one shows fewer entries.
func canCutRegistry(n, step int) bool {
	return step < maxRegistryStep && registryEntries(n, step+1) < registryEntries(n, step)
}

// titlesOnlyNote says what the lines under it lack: the template describes them
// as "title — essence".
const titlesOnlyNote = "(titles only: the essence of every item is left out)\n"

// shortRegistrySection is registrySection with only what an entry is recognised
// by: "#<id> [<kind>/<status>] <title>".
func shortRegistrySection(registry []db.Idea) string {
	var b strings.Builder
	b.WriteString(titlesOnlyNote)
	for _, idea := range registry {
		fmt.Fprintf(&b, "#%d [%s/%s] %s\n", idea.ID, idea.Kind, idea.Status, idea.Title)
	}
	return b.String()
}

// afterUnitFailure decides how a run goes on after err: again with a smaller
// input, past the unit when it is given up on (both nil), or not at all.
func (p *Pipeline) afterUnitFailure(ctx context.Context, run *localRun, in *consolidateInput, err error) (again bool, _ error) {
	if !localonly.IsItemError(err) {
		return false, err
	}
	if run.smaller(in, err) {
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
