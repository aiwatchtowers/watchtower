// Package watchmanblock says what holds a blocked board task: one question or
// step in plain words, whether it needs the owner, and which buttons settle it
// (docs/superpowers/specs/2026-12-25-watchman-fewer-handoffs-design.md, Part
// 3). It only reads. A Block holds a stopped command: it goes to the Mac and
// never to the phone.
package watchmanblock

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"watchtower/internal/textutil"
	"watchtower/internal/watchman"
)

// Button is one way to settle a block.
type Button string

const (
	ButtonAllow      Button = "allow"
	ButtonDeny       Button = "deny"
	ButtonAnswer     Button = "answer"
	ButtonDecide     Button = "decide"
	ButtonDone       Button = "done"
	ButtonCant       Button = "cant"
	ButtonAsk        Button = "ask"
	ButtonGoOn       Button = "go_on"
	ButtonKeep       Button = "keep"
	ButtonSend       Button = "send"
	ButtonRetry      Button = "retry"
	ButtonUnblock    Button = "unblock"
	ButtonStartAgain Button = "start_again"
)

// Buttons are all of them; a new one is added here and to
// watchmangoal/testdata/progress.json, which the Mac's tests read.
var Buttons = []Button{ButtonAllow, ButtonDeny, ButtonAnswer, ButtonDecide, ButtonDone, ButtonCant, ButtonAsk,
	ButtonGoOn, ButtonKeep, ButtonSend, ButtonRetry, ButtonUnblock, ButtonStartAgain}

// The rows of the spec's table, the first that fits wins.
const (
	RowHold    = 0 // the owner put the task on hold himself
	RowStop    = 1 // a stopped command that is the owner's
	RowAsk     = 2 // an open ask on the task
	RowItem    = 3 // a Watchman item that waits for the owner
	RowStep    = 4 // a step the agent named for the owner
	RowWait    = 5 // another task, or something outside
	RowNoWords = 6 // nobody said what is needed
)

// Block is what holds one task.
type Block struct {
	// Key names what holds the task, for a press on it (blockKey).
	Key        string   `json:"key"`
	Row        int      `json:"row"`
	NeedsOwner bool     `json:"needs_owner"`
	Lines      []string `json:"lines"` // the question or step, a line for each action
	Note       string   `json:"note,omitempty"`
	Buttons    []Button `json:"buttons"`
	// StartVerb is the verb of `watchman block` that ends the block before
	// ButtonStartAgain starts the agent; "" = the block stays, it is the new
	// session's to settle.
	StartVerb string `json:"start_verb,omitempty"`
	Prefill   string `json:"prefill,omitempty"` // the note Don't allow… starts with
	ItemID    int64  `json:"item_id,omitempty"`
	AskID     int64  `json:"ask_id,omitempty"`
	OnTarget  int64  `json:"on_target,omitempty"`
	// Command is the stopped command as the store keeps it, redacted.
	// ShowCommand: it stands under the question, not in Details.
	Command     string     `json:"command,omitempty"`
	ShowCommand bool       `json:"show_command,omitempty"`
	Reason      string     `json:"reason,omitempty"`
	Since       *time.Time `json:"since,omitempty"`
	AgentWords  string     `json:"agent_words,omitempty"`
}

// OutsideWait is how long a wait for something outside lasts when the agent
// named no time; AnswerWait how long Watchman waits for the agent's answer
// before the task is the owner's; AskWait how long Watchman has to ask it, or
// to end the wait itself; ReadWait how long the daemon has for its first read
// of a stopped merge's pull request before the owner may ask for it;
// stopBefore how long before the block a stop still belongs to it.
const (
	OutsideWait = 24 * time.Hour
	AnswerWait  = 30 * time.Minute
	AskWait     = 10 * time.Minute
	ReadWait    = 2 * time.Minute
	stopBefore  = time.Hour
)

// Load says what holds each of targets that is held (db.TargetHeldSQL) and
// has no live sub-target; the others are not in the map. It runs one query
// per table, however many targets there are. Times are shown in now's
// location.
func Load(ctx context.Context, tx *sql.Tx, targets []int64, now time.Time) (map[int64]Block, error) {
	held, err := loadHeld(ctx, reader{tx: tx, now: now, held: map[int64]*task{}}, targets)
	if err != nil {
		return nil, err
	}
	out := make(map[int64]Block, len(held))
	for id, h := range held {
		out[id] = h.Block
	}
	return out, nil
}

// TaskBlock is the block of the task Target.
type TaskBlock struct {
	Target int64 `json:"target"`
	Block  Block `json:"block"`
}

// LoadTasks says what holds each of targets that Load has a block for and that
// belongs to a workbench, in the order given, each once.
func LoadTasks(ctx context.Context, tx *sql.Tx, targets []int64, now time.Time) ([]TaskBlock, error) {
	r := reader{tx: tx, now: now, held: map[int64]*task{}}
	held, err := loadHeld(ctx, r, targets)
	if err != nil {
		return nil, err
	}
	out := []TaskBlock{}
	for _, id := range targets {
		if h, ok := held[id]; ok && r.held[id].workbench != 0 {
			out = append(out, TaskBlock{Target: id, Block: h.Block})
		}
		delete(held, id)
	}
	return out, nil
}

// fullBlock is t's block with what is the same for every row.
func (t *task) fullBlock(now time.Time) Block {
	b := t.block(now)
	if b.Buttons == nil {
		b.Buttons = []Button{}
	}
	b.Key = blockKey(b, t, t.stop)
	b.Since = t.since
	b.AgentWords = strings.TrimSpace(t.why)
	if b.Row == RowNoWords {
		b.AgentWords = cmp.Or(b.AgentWords, textutil.Truncate(strings.TrimSpace(t.comment), maxWords, "…"))
	}
	return b
}

const (
	maxWords    = 1000 // runes of the agent's comment
	maxQuestion = 300  // runes of an item's question
)

const (
	readingPR = "Reading the pull request…"
	answered  = "You answered. The agent goes on."
)

// block is what holds t now: its row, but while the agent has the owner's
// answer to act on (quiet) what it said before is no question to him.
func (t *task) block(now time.Time) Block {
	b := t.row(now)
	if b.Row >= RowStep && (b.NeedsOwner || b.Row == RowNoWords) && t.quiet(now) {
		return Block{Row: b.Row, OnTarget: b.OnTarget, Lines: []string{answered}}
	}
	if i := slices.Index(b.Buttons, ButtonGoOn); i >= 0 && !t.live { // nobody would go on
		b.Buttons[i], b.StartVerb = ButtonStartAgain, "go-on"
	}
	return b
}

// row is the first row of the table that fits t.
func (t *task) row(now time.Time) Block {
	switch {
	case t.onHold && t.who == "":
		return Block{Row: RowHold, Lines: []string{"You put this task on hold."}, Buttons: []Button{ButtonGoOn}}
	case t.stop != nil:
		return t.stop.block(now)
	case t.askID != 0:
		return Block{Row: RowAsk, NeedsOwner: true, Lines: []string{t.askTitle}, Buttons: []Button{ButtonAnswer}, AskID: t.askID}
	case t.itemID != 0:
		return Block{Row: RowItem, NeedsOwner: true, Lines: []string{textutil.Truncate(oneLine(t.itemQuestion), maxQuestion, "…")},
			Buttons: []Button{ButtonDecide}, ItemID: t.itemID}
	}
	switch {
	case t.who == "owner":
		b := Block{Row: RowStep, NeedsOwner: true, Lines: []string{t.step}, Buttons: []Button{ButtonDone, ButtonCant}}
		if !t.live {
			b.Buttons[0] = ButtonStartAgain
		}
		return b
	case t.who == "task" && t.onStatus != "" && t.onStatus != "dismissed":
		return t.waitsForTask(now)
	case t.who == "outside":
		return t.waitsOutside(now)
	}
	b := Block{Row: RowNoWords, NeedsOwner: true}
	asked := t.asked()
	switch {
	case !t.armed, asked == nil && t.unasked(latest(t.since, t.storedAt, t.onEnded, t.quietUntil()), now):
		b.Lines, b.Buttons = []string{"The agent did not say what it needs."}, []Button{ButtonAsk, ButtonUnblock}
		if t.who == "task" && t.on != 0 { // it did say
			b.Lines = []string{fmt.Sprintf("#%d, the task it waits for, is gone.", t.on)}
		}
		if !t.live { // nobody to ask
			b.Buttons[0] = ButtonStartAgain
		}
	case asked != nil && !now.Before(asked.Add(AnswerWait)):
		b.Lines, b.Buttons = []string{"The agent cannot say what it needs. What should it do?"}, []Button{ButtonSend}
	case asked != nil:
		b.NeedsOwner, b.Lines = false, []string{"Watchman asked the agent what it needs."}
	default:
		b.NeedsOwner, b.Lines = false, []string{"Watchman is asking the agent what it needs."}
	}
	return b
}

// blockKey is a short digest of what b is about, from the stored state alone:
// t and s are the held task and the stop it is read from, nil = none. The words
// shown, a title, a session's name and the times Watchman asked or told the
// owner are not in it, so it changes only when something else holds the task,
// or the time moved it to another row.
func blockKey(b Block, t *task, s *stop) string {
	at := func(when *time.Time) string {
		if when == nil {
			return ""
		}
		return when.UTC().Format(time.RFC3339)
	}
	parts := []any{b.Row, b.ItemID, b.AskID}
	if t != nil {
		parts = append(parts, t.id, t.who, t.on, t.step, at(t.until), at(t.since), at(t.storedAt))
	}
	if b.Row == RowStop && s != nil && s.asked.pr != nil {
		parts = append(parts, s.asked.pr.Head, s.asked.pr.Base)
	}
	if b.Row == RowStop && s != nil && s.asked.push != nil {
		parts = append(parts, s.asked.push.Remote, s.asked.push.URLs, s.asked.push.Refs)
	}
	raw, _ := json.Marshal(parts) // plain values: it cannot fail
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:8])
}

func latest(times ...*time.Time) (last time.Time) {
	for _, at := range times {
		if at != nil && at.After(last) {
			last = *at
		}
	}
	return last
}

// unasked reports that Watchman let AskWait pass since from, when its turn
// came: it is off, or the agent cannot be reached.
func (t *task) unasked(from, now time.Time) bool { return !now.Before(from.Add(AskWait)) }

// waitsForTask is row 5 for another task. Only Watchman ends the wait by
// itself, so a session that is not armed gets no promise, nor one whose wait
// Watchman left standing.
func (t *task) waitsForTask(now time.Time) Block {
	b := Block{Row: RowWait, OnTarget: t.on, Lines: []string{fmt.Sprintf("Waits for #%d, %s.", t.on, strings.TrimRight(oneLine(t.onText), "."))}}
	switch {
	case t.onStatus == "done" && (!t.armed || t.unasked(latest(t.onEnded, t.since, t.storedAt), now)):
		b.NeedsOwner, b.Lines, b.Buttons = true, []string{fmt.Sprintf("#%d is finished. Go on?", t.on)}, []Button{ButtonGoOn}
	case t.armed:
		b.Note = "Goes on by itself."
	}
	return b
}

// waitsOutside is row 5 for something outside: past its time the owner's at
// once, or, armed, once the agent left Watchman's question open or Watchman
// did not ask.
func (t *task) waitsOutside(now time.Time) Block {
	until := t.lookAt()
	b := Block{Row: RowWait}
	past := until != nil && !now.Before(*until)
	over := past
	switch {
	case !past || !t.armed:
	case t.askedAt != nil && !t.askedAt.Before(*until):
		over = !now.Before(t.askedAt.Add(AnswerWait))
	default:
		over = t.unasked(latest(until, t.since, t.storedAt, t.quietUntil()), now)
	}
	if over {
		b.NeedsOwner, b.Lines, b.Buttons = true, []string{"Is this still waiting? " + t.step}, []Button{ButtonGoOn, ButtonKeep}
		return b
	}
	b.Lines = []string{"Waits: " + strings.TrimRight(t.step, ".") + "."}
	if until != nil && !past {
		b.Note = "You are asked again on " + dayTime(*until, now) + "."
		if t.armed { // Watchman asks the agent first
			b.Note = "Checked again on " + dayTime(*until, now) + "."
		}
	}
	return b
}

// block is row 1 for the stop.
func (s *stop) block(now time.Time) Block {
	q := s.asked.read()
	b := Block{Row: RowStop, NeedsOwner: true, ItemID: s.id, Command: s.shown, ShowCommand: q.show, Lines: q.lines,
		Buttons: []Button{ButtonAllow, ButtonDeny}, Reason: "Stopped at " + s.made.In(now.Location()).Format("15:04") + ": " + limitWords(s.asked.limit)}
	if y, m, d := s.made.In(now.Location()).Date(); now.Day() != d || now.Month() != m || now.Year() != y {
		b.Reason = "Stopped on " + dayTime(s.made, now) + ": " + limitWords(s.asked.limit)
	}
	if s.expired {
		b.Note = "The agent did not use it in time."
	}
	pr := q.pr
	if pr == nil {
		pr = s.asked.pr
	}
	switch noPR := slices.Equal(q.lines, []string{noPRLine}); {
	case noPR:
		b.Note, b.Buttons, b.Prefill = "", []Button{ButtonDeny}, "Name the pull request."
	case !q.merges && pr == nil || pr != nil && pr.Head != "":
	// Without a head to pin the merge to there is no Allow, and where none is
	// stored, or no number, nothing can read it (watchmanact.RetryGuardPR).
	case s.asked.pr == nil || pr.Number <= 0:
		b.Note = "Watchman cannot read this pull request, so you cannot allow the merge here. Merge it yourself, or don't allow it."
		b.Buttons = []Button{ButtonDeny}
	case pr.Error != "":
		b.Note, b.Buttons = fmt.Sprintf("Could not read pull request #%d: %s", pr.Number, oneLine(pr.Error)), []Button{ButtonRetry, ButtonDeny}
	case !now.Before(s.made.Add(ReadWait)):
		b.Note = fmt.Sprintf("Pull request #%d is not read yet. Watchtower's background service may be off.", pr.Number)
		b.Buttons = []Button{ButtonRetry, ButtonDeny}
	default:
		b.Note, b.Buttons = readingPR, []Button{ButtonDeny}
	}
	if !s.live && b.Buttons[0] == ButtonAllow { // a pass belongs to one session
		b.Buttons[0], b.Note = ButtonStartAgain, "The agent's session has ended. A new one will ask again."
	}
	return b
}

// limitWords says in Details what the limit is about.
func limitWords(l watchman.HardLimit) string {
	switch l {
	case watchman.LimitMainRef:
		return "a change of the main branch or a merge"
	case watchman.LimitTag:
		return "a change of a version tag"
	case watchman.LimitRelease:
		return "a change of a release"
	case watchman.LimitTestFlight:
		return "a build sent to TestFlight"
	case watchman.LimitForcePush, watchman.LimitResetShared:
		return "a change of a branch's history"
	case watchman.LimitSendPack:
		return "a push that skips the checks"
	case watchman.LimitDeleteOutside:
		return "a delete outside the project"
	case watchman.LimitOutward:
		return "something other people see"
	case watchman.LimitStandingGrant:
		return "a change of the agent's own permissions"
	case watchman.LimitKeyFiles:
		return "a file with keys or passwords"
	case watchman.LimitSystemFiles:
		return "a change of a system file"
	case watchman.LimitOwner:
		return "a command on your stop list"
	case watchman.LimitUnreadable, watchman.LimitOutsideFolder: // Watchman's, never the owner's
	}
	return string(l)
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// dayTime is at in now's location, with the year when it is another one.
func dayTime(at, now time.Time) string {
	at = at.In(now.Location())
	if at.Year() != now.Year() {
		return at.Format("2 Jan 2006, 15:04")
	}
	return at.Format("2 Jan, 15:04")
}
