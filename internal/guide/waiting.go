package guide

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"watchtower/internal/aiconsent"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/localonly"
	"watchtower/internal/prompts"
)

// A person whose own call (people.reduce) has to wait for the local model is
// kept as a waiting row of ai_local_state, with the window of the run that left
// them out. While there are such rows the next run is only for them: nobody
// else is made again, and the cloud gets no second batch. Only background work
// keeps rows; an owner's command says who waits and is done.

const backfillWindow = "backfill:"

// waitingPerson is one waiting row.
type waitingPerson struct {
	userID   string
	from, to float64
	item     string
	since    time.Time
}

// waitingItem names the person in ai_local_state. It starts with the namespaced
// user id, by which an account purge finds it.
func (p *Pipeline) waitingItem(userID string, from, to float64) string {
	kind := ""
	if p.backfilling {
		kind = backfillWindow
	}
	return fmt.Sprintf("%s@%s%d-%d", userID, kind, int64(from), int64(to))
}

// waitingPeople returns the rows of the scheduled run, or of the one after a
// history backfill.
func (p *Pipeline) waitingPeople(backfill bool) ([]waitingPerson, error) {
	rows, err := p.db.LocalWaiting(prompts.PeopleReduce)
	if err != nil {
		return nil, err
	}
	var out []waitingPerson
	for _, r := range rows {
		userID, window, _ := strings.Cut(r.Item, "@")
		window, isBackfill := strings.CutPrefix(window, backfillWindow)
		if isBackfill != backfill {
			continue
		}
		fromText, toText, _ := strings.Cut(window, "-")
		from, fromErr := strconv.ParseInt(fromText, 10, 64)
		to, toErr := strconv.ParseInt(toText, 10, 64)
		w := waitingPerson{userID: userID, from: float64(from), to: float64(to), item: r.Item, since: r.At}
		if err := errors.Join(fromErr, toErr); err != nil {
			p.logger.Printf("people: warning: dropping a waiting row that names no window: %v", err)
			p.forgetWaiting(w)
			continue
		}
		out = append(out, w)
	}
	return out, nil
}

// todaysWaiting is who the scheduled run left out today. The rows of an earlier
// day do not count: that day's cards are due for everyone.
func (p *Pipeline) todaysWaiting() ([]waitingPerson, error) {
	people, err := p.waitingPeople(false)
	if from, _ := p.currentWindow(); err != nil || len(people) == 0 || people[0].from != from {
		return nil, err
	}
	return people, nil
}

// HasWaiting reports whether the next Run is only for people who wait for the
// local model. Such a run needs no cloud model.
func (p *Pipeline) HasWaiting() (bool, error) {
	people, err := p.todaysWaiting()
	return len(people) > 0, err
}

// HasBackfillWaiting is HasWaiting for RunBackfill.
func (p *Pipeline) HasBackfillWaiting() (bool, error) {
	people, err := p.waitingPeople(true)
	return len(people) > 0, err
}

// backfillRest is the pass that ends a backfill run some people waited in: an
// account may have been filled from the same floor meanwhile. It is kept in
// memory until it succeeds; after a restart the whole window is run again.
type backfillRest struct {
	from, to float64
	tried    map[string]bool // got a card, a fallback one, or were dropped
}

// RunBackfill makes the cards of the window a history backfill filled. While
// an earlier run from the same floor has people waiting for the local model it
// is only for them, and then for those the window had not reached yet. Rows of
// another floor are replaced by a run for everyone. lastTry says that a failure
// of the local model now would be the last one allowed today: whom it fails at
// is then dropped, so that they cannot hold the backfill for good.
func (p *Pipeline) RunBackfill(ctx context.Context, from, to float64, lastTry bool) (int, error) {
	p.localWait = nil
	p.backfilling, p.lastTry = true, lastTry
	defer func() { p.backfilling, p.lastTry = false, false }()
	people, err := p.waitingPeople(true)
	if err != nil {
		return 0, err
	}
	made := 0
	if len(people) > 0 {
		p.rest = nil
		if people[0].from == from {
			if made, err = p.runWaiting(ctx, people); err != nil {
				return made, err
			}
			if p.rest, err = p.newBackfillRest(people); err != nil {
				return made, err
			}
		}
	}
	if p.rest != nil && p.rest.from == from {
		to = p.rest.to
	} else {
		p.rest = nil
	}
	n, err := p.RunForWindow(ctx, from, to)
	if p.rest != nil && len(people) == 0 && lastTry && localonly.IsItemError(err) { // not at the first try of the pass
		p.logger.Printf("people: giving up on the people a history backfill reached last: %v", err)
		err = nil
	}
	if err == nil {
		p.rest = nil
	}
	return made + n, err
}

func (p *Pipeline) newBackfillRest(people []waitingPerson) (*backfillRest, error) {
	rest := &backfillRest{from: people[0].from, to: people[0].to, tried: map[string]bool{}}
	cards, err := p.db.GetPeopleCardsForWindow(rest.from, rest.to)
	if err != nil {
		return nil, fmt.Errorf("checking existing people cards: %w", err)
	}
	for _, c := range cards {
		rest.tried[c.UserID] = true
	}
	for _, w := range people {
		rest.tried[w.userID] = true
	}
	return rest, nil
}

// ReduceStaysLocal reports whether a person's own call would run on the local
// model now.
func (p *Pipeline) ReduceStaysLocal(ctx context.Context) bool {
	return digest.StaysLocal(digest.WithSource(ctx, prompts.PeopleReduce), p.generator)
}

func (p *Pipeline) keepsWaiting(ctx context.Context) bool {
	origin, _ := aiconsent.OriginOf(ctx)
	return origin == aiconsent.OriginBackground && !p.ForceRegenerate
}

// keepWaiting makes the rows of this kind of run name the people it left out,
// none when it left out nobody. Who waited before keeps the time. wait is what
// stopped them.
func (p *Pipeline) keepWaiting(ctx context.Context, userIDs []string, wait *localonly.Waiting, from, to float64) {
	if !p.keepsWaiting(ctx) {
		return
	}
	before, err := p.waitingPeople(p.backfilling)
	if err != nil {
		p.logger.Printf("people: warning: %v", err)
	}
	since := make(map[string]time.Time, len(before))
	for _, w := range before {
		since[w.userID] = w.since
	}
	kept := make(map[string]bool, len(userIDs))
	for _, id := range userIDs {
		at, waited := since[id]
		if !waited {
			at = time.Now()
		}
		item := p.waitingItem(id, from, to)
		kept[item] = true
		if err := p.db.MarkLocalWaiting(prompts.PeopleReduce, item, at); err != nil {
			p.logger.Printf("people: warning: %v", err)
		}
		p.noteReason(item, wait)
	}
	for _, w := range before {
		if !kept[w.item] {
			p.forgetWaiting(w)
		}
	}
}

// noteReason keeps with a person's row how their last call ended.
func (p *Pipeline) noteReason(item string, err error) {
	if err := localonly.NoteReason(p.db, prompts.PeopleReduce, item, err); err != nil {
		p.logger.Printf("people: warning: %v", err)
	}
}

func (p *Pipeline) forgetWaiting(w waitingPerson) {
	if err := p.db.ClearLocalState(prompts.PeopleReduce, w.item); err != nil {
		p.logger.Printf("people: warning: %v", err)
	}
}

// runWaiting makes the cards of the people an earlier run left out, all of one
// window. It stops at the first who still has to wait, and returns that wait.
// For a call that fails otherwise see settleFailedWaiting.
func (p *Pipeline) runWaiting(ctx context.Context, people []waitingPerson) (int, error) {
	p.lastOutcome = OutcomeGenerated
	p.loadCaches()
	from, to := people[0].from, people[0].to
	stats, _, err := p.cardStats(from, to)
	if err != nil {
		return 0, err
	}
	covered, err := p.coveredUsers(from, to)
	if err != nil {
		return 0, err
	}
	situations, err := p.db.GetSituationsForWindow(from, to)
	if err != nil {
		return 0, fmt.Errorf("loading situations: %w", err)
	}
	byID := make(map[string]db.UserStats, len(stats))
	for _, s := range stats {
		byID[s.UserID] = s
	}

	made := 0
	var failed []waitingPerson
	var failure error // of one of them, the local model's if there is one
	for i, w := range people {
		s, ok := byID[w.userID]
		if !ok || covered[w.userID] { // excluded or gone, or made meanwhile
			p.forgetWaiting(w)
			continue
		}
		p.clearLastStep()
		err := p.processUser(ctx, s, from, to, situations[w.userID])
		p.noteReason(w.item, err)
		var wait *localonly.Waiting
		if errors.As(err, &wait) {
			p.localWait = wait
			p.logger.Printf("people: %d user(s) still wait for the local model; no card", len(people)-i)
		}
		if digest.ProviderDeferred(err) {
			if ferr := p.settleFailedWaiting(failed, failure, made); ferr != nil {
				return made, errors.Join(err, ferr) // not a mere wait: it spends an attempt
			}
			return made, err
		}
		if err != nil && ctx.Err() != nil {
			return made, fmt.Errorf("people cards interrupted: %w", ctx.Err())
		}
		if err != nil && !errors.Is(err, errCardSkipped) {
			p.logger.Printf("people: card error for %s: %v", w.userID, err)
			failed = append(failed, w)
			if failure == nil || localonly.IsItemError(err) {
				failure = err
			}
		} else {
			p.forgetWaiting(w)
			if err == nil {
				made++
			}
		}
		p.progress(i+1, len(people), fmt.Sprintf("@%s done", p.userName(w.userID)))
	}
	if err := p.settleFailedWaiting(failed, failure, made); err != nil {
		return made, err
	}
	if made > 0 {
		if err := p.generateTeamSummary(ctx, from, to); err != nil {
			p.logger.Printf("people: team summary error: %v", err)
		}
	}
	return made, nil
}

// settleFailedWaiting ends a run of runWaiting for the people whose call
// failed. Beside a card that was made they are dropped until the next window,
// as in a run for everyone. With no card at all they stay due and the run
// fails, or it would be stamped as done; only the last try of a backfill drops
// them then too.
func (p *Pipeline) settleFailedWaiting(failed []waitingPerson, failure error, made int) error {
	if len(failed) == 0 {
		return nil
	}
	if made == 0 && !(p.lastTry && localonly.IsItemError(failure)) {
		return fmt.Errorf("no people card was made, the calls for %d user(s) failed: %w", len(failed), failure)
	}
	p.logger.Printf("people: the calls for %d user(s) failed; no card", len(failed))
	for _, w := range failed {
		p.forgetWaiting(w)
	}
	return nil
}
