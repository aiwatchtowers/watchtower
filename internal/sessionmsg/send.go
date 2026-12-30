// Package sessionmsg is the sending side of agent messages (multi-folder
// workbench spec 2026-11-18 §6.6, PROJ-23): a message from one live agent
// session to another of the same workbench, the finish line a sub-session
// sends its parent, and the failure lines a sender gets back. It validates
// and queues rows in session_messages; the daemon's deliverer
// (sessionmsg/delivery) alone types them into the receiving session. Every
// pasted line carries one of the fixed prefixes below, and a sender's own
// line that starts with one is quoted, so a message can never pass for
// another kind or for the owner.
package sessionmsg

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"watchtower/internal/agentbus"
	"watchtower/internal/agentkind"
	"watchtower/internal/aiconsent"
	"watchtower/internal/db"
	"watchtower/internal/sessionfeed"
	"watchtower/internal/sessionhost"
	"watchtower/internal/sessionmsg/msgtext"
	"watchtower/internal/workbenchfolders"
)

// The kinds of session_messages rows.
const (
	KindMessage  = "message"
	KindFinished = "finished"
	KindFailure  = "failure"
)

// StateQueued is a row the deliverer has not taken yet: what Send answers.
const StateQueued = "queued"

// MaxTextRunes caps a message's text (after its control characters are
// stripped).
const MaxTextRunes = msgtext.MaxTextRunes

// Send's refusal codes ("<code>: <sentence>", spec D42).
const (
	CodeSelf             = "self"
	CodeNotSameWorkbench = "not_same_workbench"
	CodeNotFound         = workbenchfolders.CodeNotFound
	CodeNotRunning       = "not_running"
	CodeTooLong          = msgtext.CodeTooLong
	CodeEmpty            = msgtext.CodeEmpty
	// CodeFolderGone: the stopped receiver's folder is gone, so it can
	// never run again; nothing is queued (the deliverer would fail the row
	// folder_gone on its next tick).
	CodeFolderGone = ReasonFolderGone
)

// The reasons a queued row fails with; the sender reads them in
// FailureLine.
const (
	ReasonNotRunning          = "not_running"
	ReasonNotFound            = "not_found"
	ReasonExpired             = "expired"
	ReasonPromptNotCleared    = "prompt_not_cleared"
	ReasonUnknownAfterRestart = "unknown_after_restart"
	ReasonParentDeleted       = "parent_deleted"
	ReasonCannotType          = "cannot_type"
	ReasonDeliveryUnknown     = "delivery_unknown"
	// ReasonTooLarge: the line does not fit one session host frame; it was
	// refused before any byte went out and no retry can send it.
	ReasonTooLarge = "too_large"
	// ReasonNotAPeer: the row's receiver is not an agent session of the
	// row's workbench (a shell, another bench); dropped, nobody told.
	ReasonNotAPeer = "not_a_peer"
	// ReasonFolderGone: the stopped receiver's folder is gone, so it can
	// never run there again; its sender reads FolderGoneLine.
	ReasonFolderGone = "folder_gone"
	// ReasonLeftGoal: a goal chat's line whose receiver is no longer the
	// goal's when it would be typed (taken back, closed, moved to another
	// goal, deleted); dropped. The goal's chat gets a note, as for every
	// goal line that did not go in (delivery/goal_notes.go).
	ReasonLeftGoal = "left_goal: the session left this goal"
)

// Goal ties a line a Watchman goal chat queues to its goal: the deliverer
// types it only while the receiver is still the goal's (db.SessionInGoalScope).
// The zero Goal names no goal and has no such check: every chat that queues
// today names its goal (the project console, which named none, was removed,
// #3058).
type Goal struct {
	TargetID int64
	// Armed: the scope is the goal's handed-over sessions
	// (watchman_agent_line), not its whole session tree.
	Armed bool
}

// DeliveryUnknownLine is the sender's line when its message was pasted but
// the session stopped before it was known to land.
func DeliveryUnknownLine(toID int64) string {
	return FailureLine(toID, ReasonDeliveryUnknown+": the session stopped while the message was typed; it may not have arrived")
}

// UnconfirmedLine is the sender's line when its message went to session
// toID's live run and the session never confirmed it (#3436): it may have
// arrived, and it is not sent again.
func UnconfirmedLine(toID int64) string {
	return FailureLine(toID, ReasonDeliveryUnknown+": the session did not confirm it; it may have arrived")
}

// ParentNoticeLine tells a parent that a finish or start-failure line of
// sub-session sub may not have reached it (#3436); it repeats no content.
func ParentNoticeLine(sub int64) string {
	return fmt.Sprintf("[A line about sub-session #%d may not have reached you: read its state with list_sessions, include_stopped: true]", sub)
}

// DaemonNotRunningWarning is the warning send_to_session and finish_session
// return when no daemon runs to deliver the row they queued.
const DaemonNotRunningWarning = "daemon_not_running: Watchtower's background sync is stopped; the message is delivered when it runs."

// OwnerChatHeader is the first line of a message the project's Watchman
// chat sends (SendFromOwnerChat): the owner's words, relayed by the chat;
// the session feed classes it as Watchtower's line (ViaOrchestrator).
const OwnerChatHeader = sessionfeed.OwnerChatPrefix

// LiveFunc reports whether session sessionID has a run in the session host
// (the agent process exists, whatever its state).
type LiveFunc func(ctx context.Context, sessionID int64) (bool, error)

func refuse(code, format string, args ...any) error {
	return &workbenchfolders.Refusal{Code: code, Detail: fmt.Sprintf(format, args...)}
}

// Clean is text as it is queued (msgtext.Clean, shared with channel posts):
// control characters stripped, at most MaxTextRunes, every line that starts
// with a fixed prefix quoted. Empty and over-long text are refusals.
func Clean(text string) (string, error) {
	return msgtext.Clean(text) //nolint:wrapcheck // a refusal the caller shows as is
}

// oneLine is s with every control character and line break dropped: a
// title or folder name inside a fixed line.
func oneLine(s string) string { return strings.TrimSpace(sessionhost.PasteText(s, false, false)) }

// PeerHeaderPrefix starts every Header line; Clean quotes it in any sender's
// text, so only a peer's message starts with it.
const PeerHeaderPrefix = "[Message from #"

// Header is the first line of a message from session from, started in
// folder: the one format that marks another agent's words.
func Header(from db.TerminalSession, folder string) string {
	return fmt.Sprintf(PeerHeaderPrefix+"%d “%s” · %s — another agent of this workbench, not the owner]",
		from.ID, oneLine(from.Title), oneLine(folder))
}

// SubSessionHeader is the fixed first line of the brief a sub-session
// starts with (spec 2026-11-18 §6.5): its parent parentID, titled
// parentTitle, working in the bench folder folder.
func SubSessionHeader(parentID int64, parentTitle, folder string) string {
	return fmt.Sprintf("You are a sub-session of #%d “%s” (folder %s). Message it with send_to_session(%d, …). "+
		"When done, call finish_session — your summary is sent to #%d.", parentID, oneLine(parentTitle), oneLine(folder), parentID, parentID)
}

// Body is the pasted text of a message: header, the sender's text, and
// how to reply.
func Body(fromID int64, header, text string) string {
	return header + "\n" + text + "\n" + fmt.Sprintf("(Reply with send_to_session(%d, …))", fromID)
}

// FinishLine is the message a sub-session's finish_session sends its parent.
func FinishLine(id int64, title, folder, summary string) string {
	return fmt.Sprintf("[Sub-session #%d “%s” finished · %s] %s", id, oneLine(title), oneLine(folder),
		msgtext.QuoteForged(strings.TrimSpace(sessionhost.PasteText(summary, true, false))))
}

// FailureLine tells a sender its message to session toID failed; toID 0 is
// a receiver whose row was deleted (its id went with it).
func FailureLine(toID int64, reason string) string {
	if toID == 0 {
		return fmt.Sprintf("[Message to a deleted session not delivered: %s]", reason)
	}
	return fmt.Sprintf("[Message to #%d not delivered: %s]", toID, reason)
}

// WaitingLine tells a sender its message to stopped session toID waits in
// the queue for the session's next run, and why it does not wake it.
func WaitingLine(toID int64, reason string) string {
	return fmt.Sprintf("[Message to #%d waits for its next run: %s]", toID, oneLine(reason))
}

// FolderGoneLine tells a sender its message to session toID failed: the
// session's folder path is gone.
func FolderGoneLine(toID int64, path string) string {
	return FailureLine(toID, "its folder is gone ("+oneLine(path)+")")
}

// WakeFailedLine tells a sender the wake of session toID for its message
// failed; the message stays queued for the session's next run.
func WakeFailedLine(toID int64, err error) string {
	return FailureLine(toID, "wake failed: "+oneLine(err.Error()))
}

// WokeLine marks a message that woke its receiver; at is the wake's time
// (shown local, HH:MM).
func WokeLine(at time.Time) string {
	return "[Woke this session at " + at.Local().Format("15:04") + "]"
}

// TypedLine tells a sender its message was typed into session toID's
// prompt but not submitted.
func TypedLine(toID int64) string {
	return fmt.Sprintf("[Message to #%d was typed into the session but not submitted; it waits in its prompt.]", toID)
}

// TypedHeldLine is TypedLine for a message whose Return the session host
// holds until the receiver's open tool call ends. The end is not followed: a
// Return given up later leaves the text in the prompt, so the line does not
// promise more.
func TypedHeldLine(toID int64) string {
	return fmt.Sprintf("[Message to #%d was typed into the session while a tool call runs there; it goes by itself when the call ends. Do not send it again.]", toID)
}

// StartFailureReason is the FailureLine reason of a sub-session whose launch
// failed after the host answered.
func StartFailureReason(launchError string) string {
	return "the sub-session did not start: " + oneLine(launchError)
}

// The paths a sent message takes (SendResult.State): the receiver is live,
// is stopped and will be woken, or is stopped and waits for its next run.
const (
	StateDelivering        = "delivering"
	StateWaking            = "waking"
	StateWaitingForNextRun = "waiting_for_next_run"
)

// RunsFunc is the set of sessions the session host runs now.
type RunsFunc func(ctx context.Context) (map[int64]bool, error)

// SendResult is the queued row and the path it takes; Reason says why a
// waiting_for_next_run message is not woken.
type SendResult struct {
	ID     int64
	State  string
	Reason string
}

// Send queues text from session from to session to and answers at once with
// the row's id and the path it takes (spec 2026-12-13 §4.4); the daemon
// delivers it and wakes a stopped receiver. The target must be another agent
// session of the same workbench, running or not (a stopped one whose folder
// is gone is refused folder_gone); every refusal is a
// *workbenchfolders.Refusal and writes nothing. The path is the deliverer's
// rule read now (agentbus.Wakeable), not a promise: the deliverer re-checks
// it on its tick.
func Send(ctx context.Context, d *db.DB, runs RunsFunc, from, to int64, text string) (SendResult, error) {
	body, err := Clean(text)
	if err != nil {
		return SendResult{}, err
	}
	sender, err := CheckTarget(ctx, d, from, to)
	if err != nil {
		return SendResult{}, err
	}
	folder, err := FolderName(ctx, d, sender)
	if err != nil {
		return SendResult{}, err
	}
	live, err := runs(ctx)
	if err != nil {
		return SendResult{}, fmt.Errorf("reading the sessions that run: %w", err)
	}
	res := SendResult{State: StateDelivering}
	if !live[to] {
		dec, err := agentbus.Wakeable(ctx, d, to, from, live, time.Now())
		if err != nil {
			return SendResult{}, err //nolint:wrapcheck // Wakeable names the read
		}
		// Background AI paused: the deliverer holds the wake, so the answer
		// is waiting_for_next_run with the pause as its reason (BGAI-01).
		dec = agentbus.HeldByConsent(dec, aiconsent.Current())
		if dec.FolderGone {
			return SendResult{}, refuse(CodeFolderGone, "#%d's folder is gone (%s); it cannot run again.", to, dec.Path)
		}
		res = SendResult{State: StateWaking}
		if !dec.OK {
			res = SendResult{State: StateWaitingForNextRun, Reason: dec.Reason}
		}
	}
	res.ID, err = d.InsertSessionMessage(ctx, db.SessionMessage{WorkbenchID: sender.WorkbenchID.Int64,
		FromSessionID: validID(from), ToSessionID: validID(to), Kind: KindMessage,
		Text: Body(from, Header(*sender, folder), body)})
	if err != nil {
		return SendResult{}, err //nolint:wrapcheck // InsertSessionMessage names the write
	}
	return res, nil
}

// SendFromOwnerChat queues text from a goal's Watchman chat to session
// to of workbench wb: the row has no sender (from_session_id NULL), so a
// failed delivery tells nobody — the chat's line said it was queued, and the
// feed shows the row's state. Its body is OwnerChatHeader and the text, with
// no reply line (the chat is not a session). The target must be a live
// agent session of wb; one of another workbench is "not found". Every
// refusal is a *workbenchfolders.Refusal and writes nothing. A goal chat's
// row names its goal (Goal).
func SendFromOwnerChat(ctx context.Context, d *db.DB, live LiveFunc, wb, to int64, text string, goal Goal) (id int64, state string, err error) {
	return sendOwner(ctx, d, live, wb, to, text, OwnerChatHeader+"\n", goal)
}

// SendOwnerLine is SendFromOwnerChat for a goal chat's watchman_agent_line:
// the same checks and refusals, but the line goes in as the owner's own
// words, with no header (Clean still quotes a forged prefix).
func SendOwnerLine(ctx context.Context, d *db.DB, live LiveFunc, wb, to int64, text string, goal Goal) (id int64, state string, err error) {
	return sendOwner(ctx, d, live, wb, to, text, "", goal)
}

func sendOwner(ctx context.Context, d *db.DB, live LiveFunc, wb, to int64, text, header string, goal Goal) (id int64, state string, err error) {
	body, err := Clean(text)
	if err != nil {
		return 0, "", err
	}
	target, ok, err := LoadSession(ctx, d, to)
	if err != nil {
		return 0, "", err
	}
	if !ok || !IsPeer(target, wb) {
		return 0, "", refuse(CodeNotFound, "there is no session #%d in this project.", to)
	}
	running, err := live(ctx, to)
	if err != nil {
		return 0, "", fmt.Errorf("reading whether session %d runs: %w", to, err)
	}
	if !running {
		return 0, "", refuse(CodeNotRunning, "#%d is not running", to)
	}
	id, err = d.InsertSessionMessage(ctx, ownerRow(wb, to, header+body, goal))
	if err != nil {
		return 0, "", err //nolint:wrapcheck // InsertSessionMessage names the write
	}
	return id, StateQueued, nil
}

func ownerRow(wb, to int64, text string, goal Goal) db.SessionMessage {
	return db.SessionMessage{WorkbenchID: wb, ToSessionID: validID(to), Kind: KindMessage, Text: text,
		GoalTargetID: sql.NullInt64{Int64: goal.TargetID, Valid: goal.TargetID != 0}, GoalArmed: goal.Armed}
}

// QueueFromOwnerChatTx queues SendFromOwnerChat's row in the caller's
// transaction, for a line that must be there exactly when another write of it
// is. The caller has read in tx that to is an agent session of wb which is not
// being deleted. Whether it runs is not asked: a stopped one's line fails at
// its delivery (not_running) and wakes nothing.
func QueueFromOwnerChatTx(ctx context.Context, tx *sql.Tx, wb, to int64, text string, goal Goal) error {
	body, err := Clean(text)
	if err != nil {
		return err
	}
	_, err = db.InsertSessionMessageTx(ctx, tx, ownerRow(wb, to, OwnerChatHeader+"\n"+body, goal))
	return err //nolint:wrapcheck // InsertSessionMessageTx names the write
}

// CheckTarget is Send's refusals of the pair (from, to) without the text:
// the sender must be an agent session of a workbench, the target another
// agent session of the same workbench (running or not: a stopped one is
// woken or waits). It returns the sender's row.
func CheckTarget(ctx context.Context, d *db.DB, from, to int64) (*db.TerminalSession, error) {
	if from == to {
		return nil, refuse(CodeSelf, "a session cannot message itself.")
	}
	sender, ok, err := LoadSession(ctx, d, from)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, refuse(CodeNotFound, "there is no sending session #%d.", from)
	}
	if _, agent := agentkind.Parse(sender.Kind); !agent || !sender.WorkbenchID.Valid {
		return nil, refuse(CodeNotSameWorkbench, "the sending session #%d is not an agent session of a workbench.", from)
	}
	target, ok, err := LoadSession(ctx, d, to)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, refuse(CodeNotFound, "there is no session #%d.", to)
	}
	if !IsPeer(target, sender.WorkbenchID.Int64) {
		return nil, refuse(CodeNotSameWorkbench, "session #%d is not an agent session of this workbench.", to)
	}
	return sender, nil
}

// QueueFinished queues child's finish line (summary) to its parent and
// returns its id; queued is false when there is no parent to tell — none,
// or one deleted (a grandchild's finish is never re-routed past it). An
// approved branch is the parent's to take, so when a live session replaced
// the parent, that one is told of it, in a line of its own queued in the same
// transaction.
func QueueFinished(ctx context.Context, d *db.DB, child *db.TerminalSession, summary string) (id int64, queued bool, err error) {
	parent, ok, err := parentOf(ctx, d, child)
	if err != nil || !ok {
		return 0, false, err
	}
	folder, err := FolderName(ctx, d, child)
	if err != nil {
		return 0, false, err
	}
	branch, err := d.BranchLeftToParent(ctx, child.ID)
	if err != nil {
		log.Printf("sessionmsg: the finish line of session %d names no branch: %v", child.ID, err)
	}
	line := db.SessionMessage{WorkbenchID: parent.WorkbenchID.Int64, FromSessionID: validID(child.ID),
		ToSessionID: validID(parent.ID), Kind: KindFinished, Text: FinishLine(child.ID, child.Title, folder, summary)}
	lines := []db.SessionMessage{line}
	if branch != "" {
		if to := replacementOf(ctx, d, parent); to != parent.ID {
			line.ToSessionID = validID(to)
			lines = append(lines, line)
		}
		lines[len(lines)-1].Text += fmt.Sprintf("\n(Watchman approved its branch %s and does not merge it: take the branch into your work.)", oneLine(branch))
	}
	id, err = d.InsertSessionMessages(ctx, lines...)
	if err != nil {
		return 0, false, err //nolint:wrapcheck // InsertSessionMessages names the write
	}
	return id, true, nil
}

// replacementOf is the live session of parent's workbench that replaced
// parent; parent itself when there is none, or when it cannot be read: the
// finish is told all the same.
func replacementOf(ctx context.Context, d *db.DB, parent *db.TerminalSession) int64 {
	id, err := db.LiveSessionOrReplacement(ctx, d, parent.ID)
	if err == nil && id != 0 && id != parent.ID {
		var s *db.TerminalSession
		var ok bool
		if s, ok, err = LoadSession(ctx, d, id); err == nil && ok && IsPeer(s, parent.WorkbenchID.Int64) {
			return id
		}
	}
	if err != nil {
		log.Printf("sessionmsg: reading what replaced session %d: %v", parent.ID, err)
	}
	return parent.ID
}

// QueueStartFailure tells sub-session childID's parent that its launch
// failed with launchError; queued is false when there is no parent to tell.
func QueueStartFailure(ctx context.Context, d *db.DB, childID int64, launchError string) (queued bool, err error) {
	child, ok, err := LoadSession(ctx, d, childID)
	if err != nil || !ok {
		return false, err
	}
	parent, ok, err := parentOf(ctx, d, child)
	if err != nil || !ok {
		return false, err
	}
	if _, err := d.InsertSessionMessage(ctx, db.SessionMessage{WorkbenchID: parent.WorkbenchID.Int64,
		FromSessionID: validID(child.ID), ToSessionID: validID(parent.ID), Kind: KindFailure,
		Text: FailureLine(child.ID, StartFailureReason(launchError))}); err != nil {
		return false, err //nolint:wrapcheck // InsertSessionMessage names the write
	}
	return true, nil
}

// parentOf is child's parent row when it has one that exists, is not being
// deleted and is of child's workbench.
func parentOf(ctx context.Context, d *db.DB, child *db.TerminalSession) (*db.TerminalSession, bool, error) {
	if !child.ParentSessionID.Valid || !child.WorkbenchID.Valid {
		return nil, false, nil
	}
	parent, ok, err := LoadSession(ctx, d, child.ParentSessionID.Int64)
	if err != nil || !ok || !IsPeer(parent, child.WorkbenchID.Int64) {
		return nil, false, err
	}
	return parent, true, nil
}

// IsPeer reports whether s is an agent session (not a shell) of workbench
// wb: the only kind of row a message is ever typed into.
func IsPeer(s *db.TerminalSession, wb int64) bool {
	_, agent := agentkind.Parse(s.Kind)
	return agent && s.WorkbenchID.Valid && s.WorkbenchID.Int64 == wb
}

// LoadSession is session id's row; ok is false for a row that is gone or
// whose delete was requested (#1716).
func LoadSession(ctx context.Context, d *db.DB, id int64) (*db.TerminalSession, bool, error) {
	var one int
	err := d.QueryRowContext(ctx, `SELECT 1 FROM terminal_sessions WHERE id = ? AND `+db.NotDeletingSQL, id).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("reading session %d: %w", id, err)
	}
	s, err := d.GetTerminalSession(id)
	if errors.Is(err, db.ErrTerminalSessionNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err //nolint:wrapcheck // GetTerminalSession names the session
	}
	return s, true, nil
}

// FolderName is the stored name of the bench folder s was started for (the
// home folder for a row with none).
func FolderName(ctx context.Context, d *db.DB, s *db.TerminalSession) (string, error) {
	var f *db.WorkbenchFolder
	var err error
	if s.WorkbenchFolderID.Valid {
		f, err = d.WorkbenchFolderByID(ctx, s.WorkbenchFolderID.Int64)
	} else {
		f, err = d.HomeFolder(ctx, s.WorkbenchID.Int64)
	}
	if err != nil {
		return "", fmt.Errorf("reading session %d's folder: %w", s.ID, err)
	}
	return f.Name, nil
}

func validID(id int64) sql.NullInt64 { return sql.NullInt64{Int64: id, Valid: true} }
