package watchmanblock

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// Due is what Watchman owes a held task itself, with no press of the owner.
// It is never set for a session that is not handed over (WATCHMAN-04).
type Due int

const (
	DueNothing Due = iota
	DueEnd         // the awaited task is done: end the block
	DueGone        // the awaited task is dismissed or deleted: tell the agent
	DueAsk         // nobody said what is needed: ask the agent
	DueLook        // the wait outside is past its time: ask whether it goes on
)

// Held is a block with what Watchman's own pass needs to act on it.
type Held struct {
	Block
	Due  Due
	Step string // the stored one
	On   int64  // the awaited task, also one that is gone
	// Readers are the sessions that work on the task and are handed over, the
	// newest first; none when Due is DueNothing.
	Readers []int64
	Reading bool // a stopped merge whose pull request nobody has read yet
	Stamped bool // the moment it started to need the owner is stored
	// Quiet: an ask on the task was answered a moment ago and the agent has yet
	// to act on it, so what it said before is no news for the owner.
	Quiet bool
}

// Asks reports that Watchman owes the agent a question, not the end of a wait.
func (h Held) Asks() bool { return h.Due != DueNothing && h.Due != DueEnd }

// LoadHeld is Load for Watchman's own pass, which writes in the same
// transaction: AgentWords is without the agent's comment, which nothing there
// needs.
func LoadHeld(ctx context.Context, tx *sql.Tx, targets []int64, now time.Time) (map[int64]Held, error) {
	return loadHeld(ctx, reader{tx: tx, now: now, held: map[int64]*task{}, noComments: true}, targets)
}

func loadHeld(ctx context.Context, r reader, targets []int64) (map[int64]Held, error) {
	now := r.now
	if err := r.run(ctx, targets); err != nil {
		return nil, fmt.Errorf("reading what holds the tasks: %w", err)
	}
	out := make(map[int64]Held, len(r.held))
	for id, t := range r.held {
		if !t.wanted {
			continue
		}
		h := Held{Block: t.fullBlock(now), Step: t.step, On: t.on, Stamped: t.stamped}
		h.Reading = h.Row == RowStop && h.Note == readingPR
		h.Quiet = h.Row >= RowStep && t.quiet(now)
		if h.Due = t.due(h.Row, now); h.Due != DueNothing {
			h.Readers = t.readers
		}
		out[id] = h
	}
	return out, nil
}

// due is what Watchman owes t, whose block is row.
func (t *task) due(row int, now time.Time) Due {
	switch {
	case !t.armed:
	case row == RowWait && t.who == "task":
		if t.onStatus == "done" {
			return DueEnd
		}
	case t.quiet(now):
	case row == RowWait:
		if at := t.lookAt(); at != nil && !now.Before(*at) && (t.askedAt == nil || t.askedAt.Before(*at)) {
			return DueLook
		}
	case row == RowNoWords && t.asked() == nil:
		if t.who == "task" {
			return DueGone
		}
		return DueAsk
	}
	return DueNothing
}

// quietUntil is until when the agent has to act on the answer to an ask on t
// before its block counts; nil when it named the block after the answer.
func (t *task) quietUntil() *time.Time {
	if t.answeredAt == nil || !t.answeredAt.After(latest(t.since, t.storedAt)) {
		return nil
	}
	until := t.answeredAt.Add(AnswerWait)
	return &until
}

// quiet reports that the agent has that time still; with no session left there
// is no agent to act, and an awaited task that is done is no news of the agent's.
func (t *task) quiet(now time.Time) bool {
	until := t.quietUntil()
	return t.live && until != nil && (t.who != "task" || t.onStatus != "done") && now.Before(*until)
}

// asked is when the agent was asked what holds t. A question from before the
// awaited task was dismissed was about something else.
func (t *task) asked() *time.Time {
	if t.askedAt != nil && t.onEnded != nil && t.askedAt.Before(*t.onEnded) {
		return nil
	}
	return t.askedAt
}

// lookAt is when a wait for something outside is looked at again.
func (t *task) lookAt() *time.Time {
	if t.until != nil || t.since == nil {
		return t.until
	}
	from := t.since
	if t.storedAt != nil {
		from = t.storedAt
	}
	at := from.Add(OutsideWait)
	return &at
}
