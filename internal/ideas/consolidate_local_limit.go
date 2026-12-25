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
	// recapsLocal: recaps are made on this Mac, so a waiting one has no end date.
	recapsLocal bool
}

func (p *Pipeline) planUnits(ctx context.Context, limit int) unitPlan {
	recapsLocal := p.staysLocal(ctx, prompts.MeetingRecap)
	if !p.staysLocal(ctx, prompts.IdeasConsolidate) {
		return unitPlan{limit: limit, recapsLocal: recapsLocal}
	}
	return unitPlan{
		limit:       limit,
		recapsLocal: recapsLocal,
		failing:     p.localFailing(prompts.IdeasConsolidate),
		skipped:     func(item string) bool { return p.localSkipped(prompts.IdeasConsolidate, item) },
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
}

func (r *localRun) begin(in *consolidateInput) {
	if r.left == 0 {
		r.left, r.more = in.included, in.cutAtFailing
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
		r.limit = in.included / 2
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
