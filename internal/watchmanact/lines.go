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
	"unicode/utf8"

	"watchtower/internal/askanswer"
	"watchtower/internal/asks"
	"watchtower/internal/db"
	"watchtower/internal/watchmanblock"
)

// The owner's buttons on a blocked task and the lines they leave for the agent
// (spec 2026-12-25-watchman-fewer-handoffs part 3, "The buttons"). A line is
// typed because the owner pressed something, so it goes to a session that is
// not handed to Watchman too (WATCHMAN-04).

// BlockVerb is a button of a blocked task, other than those of a stopped
// command (AllowGuardStop, DenyGuardStop).
type BlockVerb string

const (
	BlockDone    BlockVerb = "done"
	BlockCant    BlockVerb = "cant"
	BlockUnblock BlockVerb = "unblock"
	BlockGoOn    BlockVerb = "go-on"
	BlockKeep    BlockVerb = "keep"
	BlockAsk     BlockVerb = "ask"
	BlockSend    BlockVerb = "send"
)

// noteMax bounds the owner's note, in characters.
const noteMax = 2000

// ownerNote is the owner's note as it is typed: one line, no control
// characters.
func ownerNote(note string) (string, error) {
	note = onOneLine(asks.OneLine(note))
	if n := utf8.RuneCountInString(note); n > noteMax {
		return "", fmt.Errorf("the note has %d characters, at most %d fit", n, noteMax)
	}
	return note, nil
}

// typed joins the parts of a line that are not empty, each ended as a
// sentence, on one line without control characters.
func typed(parts ...string) string {
	var out []string
	for _, p := range parts {
		if p = onOneLine(asks.OneLine(p)); p == "" {
			continue
		}
		if !strings.ContainsAny(p[len(p)-1:], ".!?") && !strings.HasSuffix(p, "…") {
			p += "."
		}
		out = append(out, p)
	}
	return strings.Join(out, " ")
}

// Recipient says whether a press left a line, and the sessions that may read
// it, the first that runs (none = the task's next one).
type Recipient struct {
	Stored  bool
	Readers []int64
}

// BlockPress is what a button of a blocked task did. Settled: the task is not
// held any more, or by something the button is not for. Moved: something else
// holds it than the owner saw. Either way nothing was written.
type BlockPress struct {
	Settled, Moved bool
	Recipient
}

// fits reports that verb is a button of b.
func (v BlockVerb) fits(b watchmanblock.Block) bool {
	switch v {
	case BlockDone, BlockCant:
		// Not while the agent has an answer to act on: the step is not shown then.
		return b.Row == watchmanblock.RowStep && slices.Contains(b.Buttons, watchmanblock.ButtonCant)
	case BlockGoOn:
		return b.Row == watchmanblock.RowHold || b.Row == watchmanblock.RowWait
	case BlockKeep:
		return slices.Contains(b.Buttons, watchmanblock.ButtonKeep)
	case BlockAsk, BlockSend:
		return b.Row == watchmanblock.RowNoWords
	case BlockUnblock:
		return true
	}
	return false
}

// line is what the agent of task reads; "" for a verb that tells it nothing.
func (v BlockVerb) line(task int64, b watchmanblock.Block, note string) string {
	step := strings.TrimRight(strings.Join(b.Lines, " "), ".")
	switch v {
	case BlockDone:
		return typed("The owner did it: "+step, note, fmt.Sprintf("Go on with #%d.", task))
	case BlockCant:
		return typed("The owner cannot do it: "+step, note, "Find another way.")
	case BlockUnblock:
		if b.Row == watchmanblock.RowStop { // else it reads as leave to run the command
			return typed("The owner took the block off.", note, "The stopped command is still not allowed: do not run it. Go on another way.")
		}
		return typed(fmt.Sprintf(db.WatchmanUnblockedLine, task), note, db.WatchmanUnblockedEnd)
	case BlockGoOn:
		return typed(fmt.Sprintf(db.WatchmanGoOnLine, task), note)
	case BlockAsk:
		return typed(askLine(task), note)
	case BlockSend:
		return fmt.Sprintf("The owner on #%d: %s", task, note)
	case BlockKeep:
	}
	return ""
}

// askLine asks the agent of task what holds it.
func askLine(task int64) string {
	return fmt.Sprintf(db.WatchmanAskLine+"%d, and by whom? Set it with update_target.", task)
}

// blockNow is task's block, held false when nothing holds it.
func blockNow(ctx context.Context, tx *sql.Tx, task int64, now time.Time) (b watchmanblock.Block, held bool, err error) {
	var one int
	if err := tx.QueryRowContext(ctx, `SELECT 1 FROM targets WHERE id = ?`, task).Scan(&one); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return b, false, fmt.Errorf("there is no task #%d", task)
		}
		return b, false, fmt.Errorf("reading task #%d: %w", task, err)
	}
	blocks, err := watchmanblock.Load(ctx, tx, []int64{task}, now)
	b, held = blocks[task]
	return b, held, err
}

// PressBlock is the owner's button verb on the held task, once he confirms what
// it writes: the task's status, its block and the agent's line change together
// or not at all. A block that changed between the question to him and the
// write counts as settled: the line would speak of something he did not see.
// seen is the key of the block he pressed on (watchmanblock.Block.Key), "" =
// not known: with another block on the task the press moved.
func PressBlock(ctx context.Context, d *db.DB, confirm OwnerConfirms, verb BlockVerb, task int64, note, seen string, clock func() time.Time) (BlockPress, error) {
	note, err := ownerNote(note)
	switch {
	case err != nil:
		return BlockPress{}, err
	case verb == BlockSend && note == "":
		return BlockPress{}, errors.New("say what the agent should do with --note")
	case verb == BlockKeep && note != "":
		return BlockPress{}, errors.New("nothing is typed to the agent, so --note has no reader")
	}
	shown, held, err := readPress(ctx, d, task, clock())
	switch {
	case err != nil:
		return BlockPress{}, err
	case held && seen != "" && shown.Key != seen:
		return BlockPress{Moved: true}, nil
	case !held || !verb.fits(shown):
		return BlockPress{Settled: true}, nil
	}
	line := verb.line(task, shown, note)
	detail := fmt.Sprintf("Task #%d: %s\n", task, strings.Join(shown.Lines, "\n"))
	if line == "" {
		detail += "It waits 24 hours more."
	} else {
		detail += "The agent reads:\n" + line
	}
	if err := confirm(detail); err != nil {
		return BlockPress{}, err
	}
	var res BlockPress
	err = d.WithTx(func(tx *sql.Tx) error {
		now := clock()
		b, held, err := blockNow(ctx, tx, task, now)
		if err != nil {
			return err
		}
		if held && seen != "" && b.Key != seen {
			res.Moved = true
			return nil
		}
		if !held || !verb.fits(b) || b.ItemID != shown.ItemID || verb.line(task, b, note) != line {
			res.Settled = true
			return nil
		}
		res.Settled, err = pressTx(tx, d, verb, task, b, line, now)
		if err != nil || res.Settled || line == "" {
			return err
		}
		res.Recipient, err = storedFor(ctx, tx)
		return err
	})
	if err != nil {
		return BlockPress{}, err
	}
	return res, nil
}

// readPress is blockNow before the owner is asked.
func readPress(ctx context.Context, d *db.DB, task int64, now time.Time) (b watchmanblock.Block, held bool, err error) {
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return b, false, fmt.Errorf("reading task #%d: %w", task, err)
	}
	defer func() { _ = tx.Rollback() }()
	return blockNow(ctx, tx, task, now)
}

func pressTx(tx *sql.Tx, d *db.DB, verb BlockVerb, task int64, b watchmanblock.Block, line string, now time.Time) (settled bool, err error) {
	switch verb {
	case BlockKeep:
		step, err := db.TargetBlockTx(tx, task)
		if err != nil || step == nil {
			return err == nil, err
		}
		until := now.Add(watchmanblock.OutsideWait)
		step.Until, step.AskedAt, step.NeedsOwnerAt = &until, nil, nil
		return false, d.SetTargetBlockTx(tx, task, step)
	case BlockAsk:
		asked, err := d.AskTargetBlockTx(tx, task, watchmanblock.AnswerWait, now)
		if err != nil || !asked {
			return err == nil, err
		}
		return false, d.AddWatchmanLineTx(tx, 0, task, line, now)
	case BlockDone, BlockCant, BlockUnblock, BlockGoOn, BlockSend:
	}
	var session int64
	if b.Row == watchmanblock.RowStop { // only unblock: the stop is not what holds the task, and it goes with the block
		if err := tx.QueryRow(`SELECT COALESCE(session_id, 0) FROM watchman_items WHERE id = ?`, b.ItemID).Scan(&session); err != nil {
			return false, fmt.Errorf("reading the stop %d: %w", b.ItemID, err)
		}
		if _, err := d.DenyGuardStopTx(tx, b.ItemID, now); err != nil {
			return false, err
		}
	}
	return d.SettleBlockTx(tx, task, db.ActorOwner, session, line, now)
}

// storedFor is who reads the line this transaction stored last.
func storedFor(ctx context.Context, tx *sql.Tx) (Recipient, error) {
	l, err := db.LastWatchmanLineTx(ctx, tx)
	if err != nil {
		return Recipient{}, err
	}
	readers, err := db.WatchmanLineReaders(ctx, tx, l)
	return Recipient{Stored: true, Readers: readers}, err
}

// answerStopTx stores line, the owner's answer to the stop s of item id, and
// ends the block of its task once no other open stop holds that. freed is the
// task it set free, 0 = none.
func answerStopTx(ctx context.Context, tx *sql.Tx, d *db.DB, id int64, s *watchmanblock.Stop, line string, now time.Time) (freed int64, r Recipient, err error) {
	task := s.Task
	if task == 0 {
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(target_id, 0) FROM watchman_items WHERE id = ?`, id).Scan(&task); err != nil {
			return 0, r, fmt.Errorf("reading the stop %d: %w", id, err)
		}
	} else {
		b, held, err := blockNow(ctx, tx, task, now)
		if err != nil {
			return 0, r, err
		}
		if held && b.Row != watchmanblock.RowStop {
			settled, err := d.SettleBlockTx(tx, task, db.ActorOwner, s.Session, line, now)
			if err != nil {
				return 0, r, err
			}
			if !settled {
				r, err = storedFor(ctx, tx)
				return task, r, err
			}
		}
	}
	if err := d.AddWatchmanLineTx(tx, s.Session, task, line, now); err != nil {
		return 0, r, err
	}
	r, err = storedFor(ctx, tx)
	return 0, r, err
}

// allowedLine tells the agent to run its stopped command, or for a merge the
// pinned one; beside: the stopped command had other steps.
func allowedLine(question, note, pinned string, beside bool) string {
	if pinned == "" {
		return typed(db.WatchmanAllowedLine+question, note, "Run the same command again within 30 minutes, exactly as before; it runs once.")
	}
	rest := ""
	if beside {
		rest = "The yes covers the merge alone; run the other steps yourself."
	}
	return typed(db.WatchmanAllowedLine+question, note, "Run exactly this within 30 minutes; it runs once: `"+pinned+"`.", rest)
}

const (
	// lineLostAfter is how long after its mark a line whose end is not stored
	// counts as lost in this process.
	lineLostAfter = 2 * time.Minute
	// noPasteAgain is how long a run that could not take a paste is left alone.
	noPasteAgain = 5 * time.Minute
)

// DeliverLines types the lines the owner's buttons left, oldest first, each
// into the first of its sessions that runs, once that can take it. A line stays
// in the database until then, so a restart loses none. It is marked right
// before it is typed and given back only when it surely was not. A mark whose
// end was never stored, one of a process before this or older than
// lineLostAfter, is typed once more and never a third time; an unsure one is
// not typed again. Watchman's own lines go the same way, each only while its
// session is handed over; one that tellDenied is at work on is left to it.
func (t *Twin) DeliverLines(ctx context.Context) {
	t.typingLines.Lock()
	defer t.typingLines.Unlock()
	now := t.d.Clock()
	lost := now
	if t.linesRead {
		lost = lost.Add(-lineLostAfter)
	}
	lines, err := t.d.DB.WaitingWatchmanLines(ctx, lost, now)
	if err != nil {
		log.Printf("watchman twin: %v", err)
		return
	}
	pass := linePass{t: t, state: map[int64]lineReader{}}
	t.linesRead = true
	for _, l := range lines {
		if ctx.Err() != nil {
			return
		}
		if _, held := t.ownLines.Load(l.ID); held {
			continue
		}
		if err := pass.deliver(ctx, l); err != nil {
			log.Printf("watchman twin: %v", err)
		}
	}
}

// noPasteRun is a run that could not take a pasted line at at.
type noPasteRun struct {
	run uint64
	at  time.Time
}

// lineReader is what a pass learned about a session.
type lineReader int

const (
	readerReady lineReader = iota
	readerAway             // it does not run
	readerWaits            // it could not take a line now: its later lines keep their order
)

// linePass is one pass over the waiting lines.
type linePass struct {
	t     *Twin
	state map[int64]lineReader
}

func (p *linePass) deliver(ctx context.Context, l db.WatchmanLine) error {
	d, now := p.t.d.DB, p.t.d.Clock()
	switch {
	case l.PassOver(now):
		return d.EndWatchmanLine(l.ID, 0, db.WatchmanLineTooLate, now)
	case l.Over:
		return d.EndWatchmanLine(l.ID, 0, db.WatchmanLineOver, now)
	}
	if l.ItemID != 0 { // WATCHMAN-04; a failed read keeps the line
		armed, err := d.WatchmanSessionArmed(l.SessionID)
		if err != nil {
			return err
		}
		if !armed {
			return d.EndWatchmanLine(l.ID, 0, db.WatchmanLineOver, now)
		}
	}
	readers, err := db.WatchmanLineReaders(ctx, d, l)
	if err != nil {
		return err
	}
	for _, session := range readers {
		if p.state[session] == readerReady {
			if p.state[session], err = p.typeLine(ctx, l, session); err != nil {
				return err
			}
		}
		if p.state[session] != readerAway {
			return nil // typed, or it waits for this one
		}
	}
	return nil
}

// typeLine types l into session and says how that session stands after it. A
// run that could not take a paste is tried again after noPasteAgain, or the line
// waits for the session's next start.
func (p *linePass) typeLine(ctx context.Context, l db.WatchmanLine, session int64) (lineReader, error) {
	d := p.t.d.DB
	var run uint64
	if p.t.d.Live != nil {
		live, ok, err := p.t.d.Live(ctx, session)
		if err != nil {
			return readerWaits, fmt.Errorf("reading session %d: %w", session, err)
		}
		if last, no := p.t.noPaste[session]; ok && no && last.run == live.Run && p.t.d.Clock().Before(last.at.Add(noPasteAgain)) {
			return readerWaits, nil
		}
		run = live.Run
	}
	marked := false
	var markErr error
	res, unsure := p.t.d.Answerer.DeliverLineOnceUnsure(ctx, session, l.Text(), func() bool {
		if l.ItemID != 0 {
			armed, err := d.WatchmanSessionArmed(session)
			if markErr = err; err != nil || !armed {
				return false
			}
		}
		marked, markErr = d.MarkWatchmanLine(l, p.t.d.Clock())
		return marked
	})
	switch {
	case markErr != nil:
		return readerWaits, markErr
	case !marked && res == askanswer.DeliveryNoSession:
		return readerAway, nil
	case !marked:
		return readerWaits, nil
	case unsure:
		return readerReady, d.EndWatchmanLine(l.ID, session, db.WatchmanLineUnsure, p.t.d.Clock())
	case res == askanswer.DeliverySubmitted, res == askanswer.DeliveryTyped:
		return readerReady, errors.Join(d.EndWatchmanLine(l.ID, session, res, p.t.d.Clock()), d.NoteWatchmanDenialDelivery(l.ItemID, res))
	case res == askanswer.DeliveryCannotType && run != 0:
		if p.t.noPaste == nil {
			p.t.noPaste = map[int64]noPasteRun{}
		}
		if p.t.noPaste[session].run != run {
			log.Printf("watchman twin: session %d cannot take a line (paste mode is off); line %d waits", session, l.ID)
		}
		p.t.noPaste[session] = noPasteRun{run, p.t.d.Clock()}
	}
	return readerWaits, d.GiveBackWatchmanLines(l)
}
