package watchmanact

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"watchtower/internal/askanswer"
	"watchtower/internal/db"
	"watchtower/internal/textutil"
	"watchtower/internal/watchman"
	"watchtower/internal/watchmanblock"
)

// Blocks that end by themselves (spec 2026-12-25-watchman-fewer-handoffs part
// 3): Watchman ends a wait that is over, asks the agent about a block nobody
// explained, brings an unused yes back to the owner, and stamps the moment a
// task starts to need him. Its lines are Watchman's own word, so they go only
// to a session that is handed over (WATCHMAN-04).

const (
	// BlockAnswerWait is how long the agent has to answer before the task is
	// the owner's.
	BlockAnswerWait = watchmanblock.AnswerWait
	// OutsideWaitDefault is how long a wait for something outside lasts when
	// the agent named no time.
	OutsideWaitDefault = watchmanblock.OutsideWait
	// AllowReminderAfter is how long an owner's pass stays unused before the
	// agent is reminded, once.
	AllowReminderAfter = 10 * time.Minute

	// blocksPerPass bounds the tasks of one pass, the next one goes on behind
	// them; stopsPerPass the owner's passes.
	blocksPerPass = 50
	stopsPerPass  = 20
	// stepMax is how much of the question a task held again keeps as its step,
	// in characters, as an agent's step.
	stepMax = 120
)

// CheckBlocks is one pass over the blocked tasks (the daemon's twin loop, on
// every pass and tick). It asks no model and reads no network. A write is made
// right before its line is typed, in a transaction that reads the block again,
// so a session that cannot take a line now leaves the block as it is. An error
// of one task is logged and the others go on.
func (t *Twin) CheckBlocks(ctx context.Context) {
	p := blockPass{t: t, waits: map[int64]bool{}, asked: map[int64]bool{}}
	p.returnStops(ctx)
	p.remind(ctx)
	p.planHolds(ctx)
	p.tasks(ctx)
}

type blockPass struct {
	t *Twin
	// waits are the sessions that could not take a line in this pass.
	waits map[int64]bool
	// asked are the sessions that got their one question of this pass.
	asked map[int64]bool
}

// behind is where the next pass goes on after one that read list, of at most
// limit; 0 = from the start.
func behind(list []int64, limit int) int64 {
	if len(list) < limit {
		return 0
	}
	return list[len(list)-1]
}

func logBlocks(err error) {
	if err != nil {
		log.Printf("watchman blocks: %v", err)
	}
}

// returnStops opens the stops again whose owner's pass ran out unused.
func (p *blockPass) returnStops(ctx context.Context) {
	d, now := p.t.d.DB, p.t.d.Clock()
	stops, err := d.UnusedGuardPasses(ctx, p.t.stopsAfter, now, stopsPerPass)
	if err != nil {
		logBlocks(err)
		return
	}
	p.t.stopsAfter = behind(stops, stopsPerPass)
	for _, id := range stops {
		if ctx.Err() != nil {
			return
		}
		step, err := stopStep(ctx, d, id, now)
		if err != nil {
			logBlocks(err)
			continue
		}
		logBlocks(d.WithTx(func(tx *sql.Tx) error { return d.ReturnGuardStopTx(tx, id, step, now) }))
	}
}

// stopStep is the question of the stop id as the step of the task it holds.
func stopStep(ctx context.Context, d *db.DB, id int64, now time.Time) (string, error) {
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return "", fmt.Errorf("reading the stop %d: %w", id, err)
	}
	defer func() { _ = tx.Rollback() }()
	return stopStepTx(ctx, tx, id, now)
}

func stopStepTx(ctx context.Context, tx *sql.Tx, id int64, now time.Time) (string, error) {
	blocks, err := watchmanblock.LoadStops(ctx, tx, []int64{id}, now)
	if err != nil {
		return "", err
	}
	if len(blocks) == 0 {
		return "", fmt.Errorf("the stop %d has no question", id)
	}
	return textutil.Truncate(ownerText(blocks[0].Block), stepMax, "…"), nil
}

// ownerText is the question or step of b on one line.
func ownerText(b watchmanblock.Block) string { return strings.Join(b.Lines, " ") }

// remind tells the agents once about the owner's passes they left unused.
func (p *blockPass) remind(ctx context.Context) {
	d, now := p.t.d.DB, p.t.d.Clock()
	stops, err := d.WaitingGuardPasses(ctx, p.t.remindAfter, AllowReminderAfter, now, stopsPerPass)
	if err != nil {
		logBlocks(err)
		return
	}
	p.t.remindAfter = 0
	if len(stops) == stopsPerPass {
		p.t.remindAfter = stops[len(stops)-1].ID
	}
	for _, s := range stops {
		if ctx.Err() != nil {
			return
		}
		_, lost, err := p.offer(ctx, []int64{s.SessionID}, reminderLine(s, now), func(tx *sql.Tx, session int64) (bool, error) {
			armed, err := db.WatchmanArmedSessionIDsTx(tx)
			if err != nil || !armed[session] {
				return false, err
			}
			return d.RemindGuardPassTx(tx, s.ID, p.t.d.Clock())
		})
		if err == nil && lost {
			err = d.UnremindGuardPass(s.ID)
		}
		logBlocks(err)
	}
}

// reminderLine tells the agent to run the command of the stop s, or for a merge
// the pinned one.
func reminderLine(s db.WatchmanItem, now time.Time) string {
	left := 1
	if s.PassUntil != nil {
		left = max(left, int(s.PassUntil.Sub(now).Minutes()))
	}
	within := fmt.Sprintf("within %d minutes", left)
	if left == 1 {
		within = "within 1 minute"
	}
	const told = "Watchman: the owner allowed this and you have not run it. "
	if s.MergePR != nil && s.MergePR.Head != "" {
		return fmt.Sprintf(told+"Run exactly this %s; it runs once: `%s`", within, PinnedMerge(*s.MergePR))
	}
	call := s.GuardText
	if c, err := ReadGuardCheckedCall(call); err == nil && c.Tool != "" {
		call = c.Tool + ": " + c.Call
	}
	return fmt.Sprintf(told+"Run it %s, exactly as before; it runs once: %s", within, textutil.Truncate(onOneLine(call), guardLineCall, "…"))
}

// tasks does what Watchman owes the next held tasks, then stamps those of them
// that need the owner.
func (p *blockPass) tasks(ctx context.Context) {
	t := p.t
	ids, err := t.d.DB.HeldLeavesAfter(ctx, t.blocksAfter, blocksPerPass)
	if err != nil {
		logBlocks(err)
		return
	}
	t.blocksAfter = behind(ids, blocksPerPass)
	if len(ids) == 0 {
		return
	}
	held, acted := p.load(ctx, ids), false
	for _, id := range ids {
		if ctx.Err() != nil {
			return
		}
		if h, ok := held[id]; ok && h.Due != watchmanblock.DueNothing {
			acted = true
			logBlocks(p.act(ctx, id, h))
		}
	}
	if acted {
		held = p.load(ctx, ids)
	}
	for _, id := range ids {
		if h, ok := held[id]; ok && startsToNeedOwner(h) && !p.nextPass(h) {
			logBlocks(p.stamp(ctx, id))
		}
	}
}

// nextPass reports that h's question waits for a later pass: a session gets one
// at a time, and the agent's time to answer starts with its own.
func (p *blockPass) nextPass(h watchmanblock.Held) bool {
	return h.Asks() && slices.ContainsFunc(h.Readers, func(session int64) bool { return p.asked[session] })
}

// load reads what holds tasks; when they cannot be read together, one by one,
// without those that fail.
func (p *blockPass) load(ctx context.Context, tasks []int64) map[int64]watchmanblock.Held {
	held, err := p.read(ctx, tasks)
	if err == nil {
		return held
	}
	held = map[int64]watchmanblock.Held{}
	for _, id := range tasks {
		one, err := p.read(ctx, []int64{id})
		if err != nil {
			logBlocks(fmt.Errorf("task #%d: %w", id, err))
			continue
		}
		if h, ok := one[id]; ok {
			held[id] = h
		}
	}
	return held
}

func (p *blockPass) read(ctx context.Context, tasks []int64) (map[int64]watchmanblock.Held, error) {
	tx, err := p.t.d.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("reading the held tasks: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	return watchmanblock.LoadHeld(ctx, tx, tasks, p.t.d.Clock())
}

// dueLine is what the agent of task reads about what Watchman owes it.
func dueLine(task int64, h watchmanblock.Held) string {
	switch h.Due {
	case watchmanblock.DueEnd:
		return fmt.Sprintf("Watchman: #%d is finished. Go on with #%d.", h.On, task)
	case watchmanblock.DueGone:
		return fmt.Sprintf("Watchman: #%d, the task #%d waits for, is gone. Go on with #%d, or name a new step with update_target.", h.On, task, task)
	case watchmanblock.DueAsk:
		return askLine(task)
	case watchmanblock.DueLook:
		return fmt.Sprintf("Watchman: does #%d still wait for this: %s? If it does, set blocked again with update_target and a new until. "+
			"If the owner must act, name the step he must take. Else go on with #%d.", task, strings.TrimRight(onOneLine(h.Step), ".?!"), task)
	case watchmanblock.DueNothing:
	}
	return ""
}

// act does what Watchman owes task, whose block is h: it ends the block or
// notes the question, and types the line that says so.
func (p *blockPass) act(ctx context.Context, task int64, h watchmanblock.Held) error {
	if p.nextPass(h) {
		return nil
	}
	d, now, line := p.t.d.DB, p.t.d.Clock(), dueLine(task, h)
	session, lost, err := p.offer(ctx, h.Readers, line, func(tx *sql.Tx, session int64) (bool, error) {
		fresh, err := watchmanblock.LoadHeld(ctx, tx, []int64{task}, now)
		if err != nil {
			return false, err
		}
		is, ok := fresh[task]
		if !ok || is.Key != h.Key || dueLine(task, is) != line || !slices.Contains(is.Readers, session) {
			return false, nil // the block or the hand-over changed
		}
		if is.Due == watchmanblock.DueEnd {
			settled, err := d.SettleBlockTx(tx, task, db.ActorSystem, 0, "", now)
			return !settled, err
		}
		return d.AskTargetBlockTx(tx, task, 0, now)
	})
	switch {
	case err != nil:
		return fmt.Errorf("task #%d: %w", task, err)
	case !lost:
		if session != 0 && h.Asks() {
			p.asked[session] = true
		}
		return nil
	case h.Due != watchmanblock.DueEnd:
		return d.UnaskTargetBlock(task, now)
	}
	// The task is free already: the line is kept in memory and tried again while
	// it is true. One lost for good leaves the agent to the stall watch.
	res, _ := p.t.d.Answerer.DeliverLineUnsure(ctx, session, line, func() bool {
		armed, err := d.WatchmanSessionArmed(session)
		if err != nil || !armed {
			logBlocks(err)
			return false
		}
		goes, err := d.TargetGoesOn(task)
		logBlocks(err)
		return err == nil && goes
	})
	if !lineTyped(res) && res != askanswer.DeliveryHeld {
		return fmt.Errorf("task #%d goes on, its agent was not told: %s", task, res)
	}
	return nil
}

// offer types line into the first of readers that runs, once write has stored
// what it says, for that session; false = there is nothing to say any more.
// session is who it was meant for, 0 = nothing was written; lost: it was
// written and the line surely not typed, so another try may help. A session
// that cannot take a paste is not tried again: what was written stays.
func (p *blockPass) offer(ctx context.Context, readers []int64, line string, write func(tx *sql.Tx, session int64) (bool, error)) (session int64, lost bool, err error) {
	for _, id := range readers {
		if p.waits[id] {
			return 0, false, nil
		}
		wrote := false
		var writeErr error
		res, unsure := p.t.d.Answerer.DeliverLineOnceUnsure(ctx, id, line, func() bool {
			writeErr = p.t.d.DB.WithTx(func(tx *sql.Tx) (err error) {
				wrote, err = write(tx, id)
				return err
			})
			wrote = wrote && writeErr == nil
			return wrote
		})
		switch {
		case writeErr != nil:
			return 0, false, writeErr
		case wrote:
			if res == askanswer.DeliveryCannotType {
				log.Printf("watchman blocks: session %d cannot take a line", id)
				return id, false, nil
			}
			return id, !unsure && !lineTyped(res), nil
		case res == askanswer.DeliveryNoSession:
			continue
		case res == askanswer.DeliveryHeld:
			p.waits[id] = true
		}
		return 0, false, nil
	}
	return 0, false, nil
}

// startsToNeedOwner reports that h needs the owner and he was not told. An ask
// tells him itself, its answer is for the agent to act on first, and a merge
// waits for the first read of its pull request.
func startsToNeedOwner(h watchmanblock.Held) bool {
	return h.NeedsOwner && !h.Stamped && !h.Reading && !h.Quiet && h.Row != watchmanblock.RowAsk
}

// stamp notes that task needs the owner from now on, with the text of his
// notification: it leaves the database, so no secret goes with it.
func (p *blockPass) stamp(ctx context.Context, task int64) error {
	d, now := p.t.d.DB, p.t.d.Clock()
	err := d.WithTx(func(tx *sql.Tx) error {
		fresh, err := watchmanblock.LoadHeld(ctx, tx, []int64{task}, now)
		if err != nil {
			return err
		}
		h, ok := fresh[task]
		if !ok || !startsToNeedOwner(h) {
			return nil
		}
		return d.StampNeedsOwnerTx(tx, task, watchman.Redact(ownerText(h.Block)), now)
	})
	if err != nil && !errors.Is(err, context.Canceled) {
		return fmt.Errorf("task #%d: %w", task, err)
	}
	return nil
}
