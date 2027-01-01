package cmd

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"watchtower/internal/aiconsent"
	"watchtower/internal/asks"
	"watchtower/internal/chat"
	"watchtower/internal/config"
	"watchtower/internal/daemon"
	"watchtower/internal/db"
	"watchtower/internal/logredact"
	"watchtower/internal/orchestrator"
	"watchtower/internal/providers"
	"watchtower/internal/sessionstart"
	"watchtower/internal/tools"
	"watchtower/internal/watchmangoal"
)

// The Watchman check-in's turn (#3048 spec 2026-12-14-watchman-checkin-design
// §3, §5): the daemon's loop (internal/daemon) claims a slot, runCheckin
// runs its turn as a composed `ai query` child and files the owner ask its
// reply ends with.

// checkinSpawner runs one check-in child: `watchtower <argv…>` with env
// added to the owner's environment. It answers the child's exit code and the
// reason of the last error event it wrote on stdout ("" when none); err is a
// start failure or ctx's end. The real one (execCheckinSpawner) runs the
// child in its own process group and kills and waits for it on cancel.
type checkinSpawner func(ctx context.Context, argv []string, env []string) (exitCode int, reason string, err error)

// checkinHost is what a check-in runs on: the spawner, whether the turn gets
// the goal chat's tools (a provider with an MCP child, as the hub's Tune
// runner decides), the clock and the log.
type checkinHost struct {
	spawn     checkinSpawner
	withTools func() bool
	now       func() time.Time
	logf      func(format string, args ...any)
	// For checkinDigest: the PR reader, and the sessions the session host
	// runs (checkinRuns).
	pr   checkinPRReader
	live func(context.Context) (map[int64]bool, error)
	// starts is when each of those runs started (checkinRunStarts); nil = no
	// session's log is read, and a parked stall is one by its row.
	starts func(context.Context) (map[int64]time.Time, error)
	// replies reads what the sessions answered; nil = no reply is read.
	replies func(*db.DB) watchmangoal.RepliesFunc
	// lines reads what the owner wrote in the sessions; nil = every session is
	// unread.
	lines watchmangoal.OwnerLinesFunc
}

// checkinOwnerAskFence opens the reply's owner-ask block (§5).
const checkinOwnerAskFence = "```owner-ask"

// checkinStdin is the check-in child's stdin: no owner text, the prompt is
// composed from the database.
const checkinStdin = `{"prompt":""}`

// errCheckinNoReply is a check-in run that ended without its reply.
var errCheckinNoReply = errors.New("the check-in ended without a reply")

// errCheckinLeaseRanOut is a claim whose lease ended before its turn could
// start: no child is spawned, another pass may hold the slot by now.
var errCheckinLeaseRanOut = errors.New("the check-in's lease ran out before its turn")

// checkinSlotRows is what runCheckin reads of a slot before and after its turn:
// the goal chat, the trigger row and its turn id, and the slot's done reply.
type checkinSlotRows struct {
	conv, trigger, reply int64
	turn, replyText      string
	replyAt              time.Time
}

// runCheckin runs claim c's check-in (§3). A slot whose digest is the one the
// last report was made on is CheckinQuiet: no turn, no chat, message or digest
// written (spec 2026-12-29-watchman-manager-design.md §2.3, D12; reading the
// digest may store a PR line in checkin_pr_seen); the goal's start turn is
// never quiet, nor are the first ones after the judge found a criterion that
// nothing can settle, while no new text for it was proposed
// (watchmangoal.RewriteCardMissing). Before that every slot moves on a goal
// whose start turn found no tasks (watchmangoal.NoTasksStep). Before the spawn one write
// transaction checks that c still holds its slot, under the hand-over it
// was claimed for, and that the goal is not reached
// (db.CheckWatchmanCheckinHoldTx: else CheckinGone, or the lost lease as the
// error, nothing written), and only then opens the goal chat when it has
// none: goal reached deletes the chat in one transaction too, so a reached
// goal's chat is never made again. A slot whose done reply is already there
// takes no turn; a trigger without one reruns under the trigger's turn id.
// The child's busy refusal is CheckinBusy; checkin_stale (the owner chatted
// past a failed run) is CheckinStale; a done reply files its owner ask
// (fileCheckinAsk) and is CheckinDone, at the time the turn's reply was
// read, with the host's time before the spawn as its digest time; anything
// else is an error (CheckinFailed).
func runCheckin(ctx context.Context, d *db.DB, h checkinHost, c db.WatchmanCheckinClaim) (daemon.CheckinResult, error) {
	if err := watchmangoal.NoTasksStep(ctx, d, c.TargetID, h.now()); err != nil {
		h.logf("watchman check-in of goal %d: following up on its tasks: %v", c.TargetID, err)
	}
	digest, same := readCheckinDigest(ctx, d, h, c)
	if err := ctx.Err(); err != nil {
		return daemon.CheckinResult{}, fmt.Errorf("the check-in of goal %d: %w", c.TargetID, err)
	}
	if same {
		starting, err := d.WatchmanStartPending(ctx, c.TargetID)
		if err != nil {
			h.logf("watchman check-in of goal %d: %v; it runs", c.TargetID, err)
		}
		same = err == nil && !starting
	}
	if same {
		missing, err := watchmangoal.RewriteCardMissing(ctx, d, c.TargetID)
		if err != nil {
			h.logf("watchman check-in of goal %d: whether a criterion waits for a new text is not known, so it runs: %v", c.TargetID, err)
		}
		same = err == nil && !missing
	}
	s, end, err := openCheckinSlot(ctx, d, c, same)
	if err != nil {
		return daemon.CheckinResult{}, err
	}
	if end != 0 {
		return daemon.CheckinResult{Outcome: end}, nil
	}
	if s.reply != 0 {
		// Landed under an earlier run: its row's time is the closest known;
		// that run read its digest at some time at or after the slot. What it
		// read is not known, so the stored digest goes: the next slot runs.
		return finishCheckin(ctx, d, h, c, s, s.replyAt, c.Slot, "")
	}
	turn := s.turn
	if turn == "" {
		turn = fmt.Sprintf("checkin-%d-%d", c.TargetID, c.Slot.Unix())
	}
	// The child reads its digest after it starts: the time before it is
	// the turn's digest time (a change after it comes again next report,
	// never goes missing).
	digestAt := h.now()
	// The child gets what is left of the claim's lease: a late goal in a
	// serial pass cannot outlive it while another pass takes the slot.
	left := c.Lease.Sub(digestAt)
	if left <= 0 {
		return daemon.CheckinResult{}, fmt.Errorf("the check-in of goal %d: %w", c.TargetID, errCheckinLeaseRanOut)
	}
	runCtx, cancel := context.WithTimeout(ctx, left)
	defer cancel()
	code, reason, spawnErr := h.spawn(runCtx, checkinArgv(s.conv, turn, c, h.withTools()), checkinEnv(ctx))
	// A reply that landed counts whatever the child said after it, and
	// is read and filed even while the daemon stops (short reads and one
	// short write).
	ctx = context.WithoutCancel(ctx)
	after, err := readCheckinSlot(ctx, d, s.conv, c)
	if err != nil {
		return daemon.CheckinResult{}, err
	}
	if after.reply != 0 {
		// The reply row is written when the turn starts; it is done now.
		return finishCheckin(ctx, d, h, c, after, h.now(), digestAt, digest)
	}
	switch {
	case spawnErr != nil:
		return daemon.CheckinResult{}, fmt.Errorf("running the check-in of goal %d: %w", c.TargetID, spawnErr)
	case reason == chat.ReasonConversationBusy:
		return daemon.CheckinResult{Outcome: daemon.CheckinBusy}, nil
	case reason == chat.ReasonCheckinStale:
		return daemon.CheckinResult{Outcome: daemon.CheckinStale}, nil
	case reason != "":
		return daemon.CheckinResult{}, fmt.Errorf("the check-in of goal %d: %s (exit %d): %w", c.TargetID, reason, code, errCheckinNoReply)
	}
	return daemon.CheckinResult{}, fmt.Errorf("the check-in of goal %d (exit %d): %w", c.TargetID, code, errCheckinNoReply)
}

// readCheckinDigest is the digest of what claim c's turn would read now, and
// whether it is the one stored with the last report. It runs before the turn
// lock and in no write transaction: only c's holder stores a digest, and
// openCheckinSlot checks that c still is. A failure is logged and is never
// "nothing new": same is false, and an unread digest is "", which equals no
// later one. It has a third of what is left of the lease, so a git or gh that
// hangs leaves the turn its time.
func readCheckinDigest(ctx context.Context, d *db.DB, h checkinHost, c db.WatchmanCheckinClaim) (digest string, same bool) {
	ctx, cancel := context.WithTimeout(ctx, c.Lease.Sub(h.now())/3)
	defer cancel()
	digest, err := checkinDigest(ctx, d, h, c.TargetID, h.now())
	if err != nil {
		h.logf("watchman check-in of goal %d: what it would read is not known, so it runs: %v", c.TargetID, err)
		return "", false
	}
	stored, err := d.WatchmanCheckinDigest(ctx, c.TargetID)
	if err != nil {
		h.logf("watchman check-in of goal %d: the last digest is not known, so it runs: %v", c.TargetID, err)
		return digest, false
	}
	return digest, digest != "" && digest == stored
}

// finishCheckin ends a slot whose done reply landed: its owner ask is filed
// (a failure is logged; the report stands and is never doubled), the digest
// its turn was run on is stored, and the result is CheckinDone with the reply.
// The stored digest is always the newest report's: "" (not known) goes over an
// older report's one too, and when the write fails DigestLost has the write
// that ends the claim clear it. The digest comes after the reply and before
// that write: after a death in between the claim is still held, so no slot is
// compared with the older digest before the rerun stores "". Each costs one
// extra turn, never a lost one. A lost lease is the error: the run that took
// the slot over files the ask.
//
// The reply of the goal's start turn ends it (start_done_at), in the ask's
// transaction when there is one. A death before that leaves the slot claimed
// and the goal in its start turn: the rerun finds the reply and ends it here,
// with no second turn. A failure to end it is the error, for the same reason.
// The follow-ups come after the commit: a goal with no tasks (NoTasksStep,
// picked up by the next slot when the process dies here) and the "Under
// control" line, written again by a rerun of this slot, lost when the slot
// ended.
func finishCheckin(ctx context.Context, d *db.DB, h checkinHost, c db.WatchmanCheckinClaim, s checkinSlotRows,
	replyAt, digestAt time.Time, digest string) (daemon.CheckinResult, error) {
	done := daemon.CheckinResult{Outcome: daemon.CheckinDone, ReplyAt: replyAt, DigestAt: digestAt, ReplyID: s.reply}
	starting, err := d.WatchmanStartPending(ctx, c.TargetID)
	if err != nil {
		return done, err
	}
	ended := false
	ask, rest, ok := parseOwnerAsk(s.replyText)
	switch {
	case ok:
		ended, err = fileCheckinAsk(ctx, d, h, c, s.reply, ask, rest, starting)
		if errors.Is(err, db.ErrWatchmanCheckinLeaseLost) {
			return done, err
		}
		if err != nil {
			h.logf("watchman check-in of goal %d: the owner ask of reply %d was not filed: %v", c.TargetID, s.reply, err)
		}
	case strings.Contains(s.replyText, checkinOwnerAskFence):
		h.logf("watchman check-in of goal %d: reply %d has a malformed owner-ask block, left as is", c.TargetID, s.reply)
	}
	if starting && !ended {
		if ended, err = watchmangoal.EndStartTurn(ctx, d, c, h.now()); err != nil {
			return done, err
		}
	}
	if err := d.SetWatchmanCheckinDigest(ctx, c, digest); err != nil {
		h.logf("watchman check-in of goal %d: the digest was not stored, so the next slot runs: %v", c.TargetID, err)
		done.DigestLost = true
	}
	afterStartTurn(ctx, d, h, c, ended)
	return done, nil
}

// afterStartTurn is what follows a start turn that ended: now (ended), or in
// an earlier run of claim c's slot that may have died before the "Under
// control" line; that line's key keeps a second one out.
func afterStartTurn(ctx context.Context, d *db.DB, h checkinHost, c db.WatchmanCheckinClaim, ended bool) {
	if ended {
		if err := watchmangoal.NoTasksStep(ctx, d, c.TargetID, h.now()); err != nil {
			h.logf("watchman check-in of goal %d: following up on its tasks: %v", c.TargetID, err)
		}
	} else {
		inSlot, err := d.WatchmanStartEndedSince(ctx, c.TargetID, c.Slot)
		if err != nil {
			h.logf("watchman check-in of goal %d: %v", c.TargetID, err)
		}
		if err != nil || !inSlot {
			return
		}
	}
	if err := watchmangoal.WriteUnderControl(ctx, d, c.TargetID); err != nil {
		h.logf("watchman check-in of goal %d: %v", c.TargetID, err)
	}
}

// openCheckinSlot is runCheckin's write transaction before the spawn. end is
// the outcome of a slot that takes no turn: daemon.CheckinGone when the goal
// has no row, is reached, or is not handed over as it was at the claim, and
// daemon.CheckinQuiet when same says that the turn would read nothing new (not
// for a slot tried before: its trigger waits for a reply).
// db.ErrWatchmanCheckinLeaseLost when another claim took the slot. Nothing is
// written in any of these; else (end 0) the goal chat, opened when missing,
// and the slot's rows in it.
func openCheckinSlot(ctx context.Context, d *db.DB, c db.WatchmanCheckinClaim, same bool) (s checkinSlotRows, end daemon.CheckinOutcome, err error) {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return s, 0, fmt.Errorf("opening the check-in of goal %d: %w", c.TargetID, err)
	}
	defer func() { _ = tx.Rollback() }()
	switch err := db.CheckWatchmanCheckinHoldTx(ctx, tx, c); {
	case errors.Is(err, db.ErrWatchmanCheckinGone):
		return s, daemon.CheckinGone, nil
	case err != nil:
		return s, 0, err
	}
	conv, err := watchmangoal.ConversationFor(tx, c.TargetID)
	if err != nil {
		return s, 0, err
	}
	if s, err = readCheckinSlot(ctx, tx, conv, c); err != nil {
		return s, 0, err
	}
	if same && s.trigger == 0 && s.reply == 0 {
		return s, daemon.CheckinQuiet, nil // rolled back: a chat just made goes too
	}
	if err := tx.Commit(); err != nil {
		return s, 0, fmt.Errorf("opening the check-in of goal %d: %w", c.TargetID, err)
	}
	return s, 0, nil
}

// readCheckinSlot reads claim c's rows in goal chat conv: the trigger (by
// its key) with its turn id, and the done reply under it with that turn id
// (an owner's Regenerate of it has another turn id and does not count).
func readCheckinSlot(ctx context.Context, q db.Querier, conv int64, c db.WatchmanCheckinClaim) (checkinSlotRows, error) {
	s := checkinSlotRows{conv: conv}
	err := q.QueryRowContext(ctx, `SELECT id, turn_id FROM chat_messages WHERE conversation_id = ? AND client_key = ?`,
		conv, db.CheckinTriggerKey(c.TargetID, c.Slot)).Scan(&s.trigger, &s.turn)
	if errors.Is(err, sql.ErrNoRows) {
		return s, nil
	}
	if err != nil {
		return s, fmt.Errorf("reading the check-in trigger of goal %d: %w", c.TargetID, err)
	}
	var at float64
	err = q.QueryRowContext(ctx, `SELECT id, text, created_at FROM chat_messages WHERE conversation_id = ? AND parent_id = ?
		AND role = 'assistant' AND status = 'complete' AND turn_id = ? ORDER BY id DESC LIMIT 1`, conv, s.trigger, s.turn).
		Scan(&s.reply, &s.replyText, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return s, nil
	}
	if err != nil {
		return s, fmt.Errorf("reading the check-in reply of goal %d: %w", c.TargetID, err)
	}
	s.replyAt = time.Unix(0, int64(at*1e9)).UTC()
	return s, nil
}

// checkinArgv is the check-in child's arguments (§3), without the host's
// --workspace, --config and --db-path (the spawner adds them). withTools
// mounts the goal chat's tools bound to the goal.
func checkinArgv(conv int64, turn string, c db.WatchmanCheckinClaim, withTools bool) []string {
	argv := []string{"ai", "query", "--prompt-stdin", "--events", "v2", "--persist",
		"--conversation", strconv.FormatInt(conv, 10), "--turn", turn,
		"--compose", db.WatchmanGoalContextType, "--owner-instructions",
		"--turn-origin", orchestrator.OriginWatchman, "--checkin", c.Slot.UTC().Format(time.RFC3339),
		"--purpose", watchmangoal.CheckinPurpose}
	if withTools {
		argv = append(argv, "--tools", "chat", "--surface", tools.SurfaceWatchman,
			"--context-type", db.WatchmanGoalContextType, "--context-id", strconv.FormatInt(c.TargetID, 10))
	}
	return argv
}

// checkinEnv is the check-in child's AI origin (BGAI-01): the loop's
// admitted background unit, and background in any case.
func checkinEnv(ctx context.Context) []string {
	if env := aiconsent.ChildEnv(ctx); len(env) > 0 {
		return env
	}
	return []string{aiconsent.EnvOrigin + "=background"}
}

// ownerAskBlock is the reply's owner-ask block (§5), validated.
type ownerAskBlock struct {
	Title    string   `json:"title"`
	Question string   `json:"question"`
	Options  []string `json:"options"`
	payload  asks.Payload
}

// fallback is the block as readable text, when no ask is filed for it.
func (a ownerAskBlock) fallback() string {
	return fmt.Sprintf("Вопрос: %s (%s)", a.Question, strings.Join(a.Options, " / "))
}

// parseOwnerAsk reads the last ```owner-ask block of a reply: ok when it is
// closed and holds {"title", "question", "options": [2–4]} that asks.Validate
// takes as an agent's question. rest is the text without that block; an
// earlier block stays in it as text. A block that is not well formed is
// ok false.
func parseOwnerAsk(text string) (ask ownerAskBlock, rest string, ok bool) {
	start := strings.LastIndex(text, checkinOwnerAskFence)
	for start > 0 && text[start-1] != '\n' {
		start = strings.LastIndex(text[:start], checkinOwnerAskFence)
	}
	if start < 0 {
		return ask, text, false
	}
	open := strings.IndexByte(text[start:], '\n')
	if open < 0 || strings.TrimSpace(text[start+len(checkinOwnerAskFence):start+open]) != "" {
		return ask, text, false
	}
	bodyAt := start + open + 1
	body, after, closed := "", "", false
	// The block ends at the first line that is the fence alone: three
	// backticks inside a JSON string do not end it.
	for at := bodyAt; at < len(text) && !closed; {
		end := strings.IndexByte(text[at:], '\n')
		next := len(text)
		if end >= 0 {
			next = at + end + 1
		}
		if strings.TrimSpace(text[at:next]) == "```" {
			body, after, closed = text[bodyAt:at], text[next:], true
		}
		at = next
	}
	if !closed {
		return ask, text, false
	}
	if err := json.Unmarshal([]byte(body), &ask); err != nil || len(ask.Options) < 2 || len(ask.Options) > 4 {
		return ownerAskBlock{}, text, false
	}
	ask.Title, ask.Question = strings.TrimSpace(ask.Title), strings.TrimSpace(ask.Question)
	opts := make([]asks.Option, 0, len(ask.Options))
	for i, o := range ask.Options {
		ask.Options[i] = strings.TrimSpace(o)
		opts = append(opts, asks.Option{Label: ask.Options[i]})
	}
	p, err := asks.Validate(asks.Input{Kind: asks.KindQuestion, Title: ask.Title,
		Questions: []asks.Question{{Question: ask.Question, Options: opts}}}, asks.OriginAgent)
	if err != nil {
		return ownerAskBlock{}, text, false
	}
	ask.payload = p
	before, tail := strings.TrimRight(text[:start], " \t\n"), strings.TrimLeft(after, " \t\n")
	switch {
	case before == "":
		rest = tail
	case tail == "":
		rest = before
	default:
		rest = before + "\n\n" + tail
	}
	return ask, rest, true
}

// fileCheckinAsk files ask, the block of claim c's reply replyID, in one
// write transaction (§5): a session-less question on the workbench the goal
// is on now (a merge may have moved it since the claim) with the goal as its
// target (origin agent), recorded as the check-in's ask, and the reply's
// text rewritten to rest. While the last check-in's ask is still open, or
// at the workbench's open-ask cap, no ask is filed and the block becomes its
// readable fallback line. A goal reached, taken back or handed over again
// since the claim gets no question: the block just leaves the reply.
// starting: the reply ends the goal's start turn too (ended), except for such
// a goal. ErrWatchmanCheckinLeaseLost when c lost its slot: nothing is written.
func fileCheckinAsk(ctx context.Context, d *db.DB, h checkinHost, c db.WatchmanCheckinClaim, replyID int64, ask ownerAskBlock, rest string,
	starting bool) (ended bool, err error) {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("filing the check-in ask: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	gone := false
	switch err := db.CheckWatchmanCheckinHoldTx(ctx, tx, c); {
	case errors.Is(err, db.ErrWatchmanCheckinGone):
		h.logf("watchman check-in of goal %d: the goal was reached or handed over again; its question is dropped", c.TargetID)
		gone = true
	case err != nil:
		return false, err
	}
	var lastOpen bool
	var workbench sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM watchman_goals g JOIN owner_asks a ON a.id = g.checkin_ask_id
		WHERE g.target_id = ? AND a.status = 'open'), (SELECT project_id FROM targets WHERE id = ?)`, c.TargetID, c.TargetID).
		Scan(&lastOpen, &workbench); err != nil {
		return false, fmt.Errorf("reading the last check-in ask: %w", err)
	}
	text := rest
	switch {
	case gone:
	case lastOpen || !workbench.Valid:
		text = joinCheckinText(rest, ask.fallback())
	default:
		id, err := insertCheckinAsk(d, tx, workbench.Int64, c.TargetID, ask)
		if errors.Is(err, db.ErrTooManyOpenAsks) {
			h.logf("watchman check-in of goal %d: the workbench is at its open-ask cap; the question stays in the reply", c.TargetID)
			text = joinCheckinText(rest, ask.fallback())
			break
		}
		if err != nil {
			return false, err
		}
		if err := db.SetWatchmanCheckinAskTx(tx, c, id); err != nil {
			return false, err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE chat_messages SET text = ? WHERE id = ?`, text, replyID); err != nil {
		return false, fmt.Errorf("rewriting the check-in reply: %w", err)
	}
	if ended = starting && !gone; ended {
		if err := db.MarkWatchmanStartDoneTx(tx, c, h.now()); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("filing the check-in ask: %w", err)
	}
	return ended, nil
}

// insertCheckinAsk inserts ask as the goal's open question (the
// fileAutomationAsk shape without a run).
func insertCheckinAsk(d *db.DB, tx *sql.Tx, workbench, goal int64, ask ownerAskBlock) (int64, error) {
	payload, err := json.Marshal(ask.payload)
	if err != nil {
		return 0, fmt.Errorf("encoding the check-in ask: %w", err)
	}
	id, _, err := d.InsertOwnerAsk(tx, db.OwnerAsk{
		WorkbenchID: workbench, TargetID: sql.NullInt64{Int64: goal, Valid: true},
		Kind: asks.KindQuestion, Title: ask.Title, Payload: string(payload),
		Level: asks.Level(asks.KindQuestion, ask.payload, asks.OriginAgent), Origin: asks.OriginAgent,
	})
	return id, err
}

func joinCheckinText(rest, line string) string {
	if rest == "" {
		return line
	}
	return rest + "\n\n" + line
}

// checkinKillGrace is how long a cancelled check-in child has after SIGTERM
// before its process group is killed.
const checkinKillGrace = 10 * time.Second

// Test seams of execCheckinSpawner. checkinChildStarted (nil outside tests)
// gets, right after the start, the spawner's own group signal, which is a
// no-op once the child is reaped. checkinWaitExit is the non-reaping exit
// watch.
var (
	checkinChildStarted func(signal func(syscall.Signal))
	checkinWaitExit     = waitChildExit
)

// execCheckinSpawner runs `exe <argv…> --workspace … --config … --db-path …`
// as the hub's Tune children run: its own process group, the owner's
// environment plus originEnv, checkinStdin on stdin, its stdout's events read
// for the last error reason, its stderr dropped (it may carry content; the
// result is logged by ids and reasons only). ctx's end sends the whole group
// SIGTERM and, grace later, SIGKILL, apart from the stdout reader: a
// descendant that ignores SIGTERM and holds stdout open dies with the group,
// which ends the read. Once stdout ends (the rest of it is drained should a
// line be too long to read), the spawner waits for the child's own exit
// without reaping it (waitChildExit), kills what the child left in its group,
// and only then reaps it: a child that closed stdout early keeps running and
// keeps its exit code, and every signal goes out under mu while the child is
// unreaped, so its pid still names this group and never a later one that
// reused it. A failed exit watch is logged and the group, child included,
// is killed before the reap, so the reap never waits on a live child no
// signal can reach. A ctx already ended starts nothing.
func execCheckinSpawner(exe, workspace, configPath, dbPath string, grace time.Duration) checkinSpawner {
	return func(ctx context.Context, argv []string, originEnv []string) (int, string, error) {
		args := slices.Clone(argv)
		if workspace != "" {
			args = append(args, "--workspace", workspace)
		}
		args = append(args, "--config", configPath, "--db-path", dbPath)
		if err := ctx.Err(); err != nil {
			return -1, "", err
		}
		c := exec.Command(exe, args...)
		c.Env = append(aiconsent.OwnerEnv(os.Environ()), originEnv...)
		c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		c.Stdin = strings.NewReader(checkinStdin)
		out, err := c.StdoutPipe()
		if err != nil {
			return -1, "", err
		}
		if err := c.Start(); err != nil {
			return -1, "", err
		}
		pid := c.Process.Pid
		var mu sync.Mutex
		reaped := false
		signal := func(sig syscall.Signal) {
			mu.Lock()
			defer mu.Unlock()
			if !reaped && pid > 1 {
				_ = syscall.Kill(-pid, sig)
			}
		}
		if checkinChildStarted != nil {
			checkinChildStarted(signal)
		}
		exited := make(chan struct{})
		go func() {
			select {
			case <-ctx.Done():
			case <-exited:
				return
			}
			signal(syscall.SIGTERM)
			t := time.NewTimer(grace)
			defer t.Stop()
			select {
			case <-t.C:
			case <-exited:
				return
			}
			signal(syscall.SIGKILL)
		}()
		var reason string
		sc := bufio.NewScanner(out)
		sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
		for sc.Scan() {
			var ev chat.Event
			if json.Unmarshal(sc.Bytes(), &ev) == nil && ev.Type == chat.EventError {
				reason = ev.Reason
			}
		}
		// A line past the buffer stops the scan: drain the rest, so the
		// child never blocks writing to a pipe nobody reads.
		_, _ = io.Copy(io.Discard, out)
		// A failed watch leaves the child possibly running, but unreaped,
		// so its group id is still its own: the group is killed either
		// way, never waited on blind.
		watchErr := checkinWaitExit(pid)
		// Whatever the child left in its group goes with it, while its
		// zombie (or the child itself) still holds the group id.
		signal(syscall.SIGKILL)
		mu.Lock()
		reaped = true
		mu.Unlock()
		waitErr := c.Wait()
		close(exited)
		if watchErr != nil {
			// Logged only after the kill and the reap: a slow log writer
			// never holds them up.
			log.Printf("watchman check-in: exit watch for pid %d failed, its group was killed: %v", pid, watchErr)
		}
		code := c.ProcessState.ExitCode()
		if ctx.Err() != nil {
			return code, reason, ctx.Err()
		}
		var exitErr *exec.ExitError
		if waitErr != nil && !errors.As(waitErr, &exitErr) {
			return code, reason, waitErr
		}
		return code, reason, nil
	}
}

// checkinRuns is the sessions the session host runs, for a digest. Unlike
// hostRuns it takes a host that is there but does not answer as an error
// (liveSessions): "nothing runs" at two slots in a row would be two equal
// digests.
func checkinRuns(ctx context.Context, cfg *config.Config) (map[int64]bool, error) {
	p := sessionstart.NewPort(sessionStartDeps(cfg, nil), nil)
	defer func() { _ = p.Close() }()
	return boundedRuns(ctx, liveSessions(p))
}

// checkinRunStarts is checkinRuns with when each run started, for
// liveActivity.
func checkinRunStarts(ctx context.Context, cfg *config.Config) (map[int64]time.Time, error) {
	p := sessionstart.NewPort(sessionStartDeps(cfg, nil), nil)
	defer func() { _ = p.Close() }()
	return boundedRuns(ctx, liveRunStarts(p))
}

// boundedRuns is read under HostRunsTimeout: a silent host is given up on. Its
// error may name the host's socket, so a log line shows only its class and a
// fingerprint (FILES-01).
func boundedRuns[T any](ctx context.Context, read func(context.Context) (map[int64]T, error)) (map[int64]T, error) {
	ctx, cancel := context.WithTimeout(ctx, sessionstart.HostRunsTimeout)
	defer cancel()
	runs, err := read(ctx)
	if err != nil {
		return nil, logredact.Errorf("asking the session host (%s): %s", logredact.Class(err), logredact.Text(err.Error()))
	}
	return runs, nil
}

// watchmanCheckinHost is the daemon's checkinHost, with exe as the child.
func watchmanCheckinHost(cfg *config.Config, database *db.DB, exe string, provider func() string) checkinHost {
	starts := func(ctx context.Context) (map[int64]time.Time, error) { return checkinRunStarts(ctx, cfg) }
	return checkinHost{
		spawn:     execCheckinSpawner(exe, cfg.ActiveWorkspace, flagConfig, cfg.DBPath(), checkinKillGrace),
		withTools: func() bool { return providers.RunsChild(provider()) },
		now:       time.Now,
		logf:      log.Printf,
		pr:        readCheckinPR,
		live:      func(ctx context.Context) (map[int64]bool, error) { return checkinRuns(ctx, cfg) },
		starts:    starts,
		replies:   sessionReplyList,
		lines:     ownerLinesReader(database, starts).Session,
	}
}

// watchmanCheckinDeps is the daemon's check-in runner (#3048): the daemon's
// own binary as the child, on its workspace, --config and database, with
// the goal chat's tools when the configured provider runs an MCP child (as
// the hub's Tune runner decides). No binary: the check-in stays unwired.
func watchmanCheckinDeps(cfg *config.Config, database *db.DB) daemon.CheckinDeps {
	exe, err := os.Executable()
	if err != nil {
		log.Printf("watchman check-in: off, the watchtower binary was not found: %v", err)
		return daemon.CheckinDeps{}
	}
	h := watchmanCheckinHost(cfg, database, exe, daemonProvider(cfg, log.Default()))
	return daemon.CheckinDeps{
		Run: func(ctx context.Context, c db.WatchmanCheckinClaim) (daemon.CheckinResult, error) {
			return runCheckin(ctx, database, h, c)
		},
		Feed: func(ctx context.Context, now time.Time) (int, error) {
			return watchmangoal.WriteFeed(ctx, database, now)
		},
	}
}
