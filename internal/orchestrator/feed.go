package orchestrator

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"time"

	"watchtower/internal/db"
)

// EntryKind is what a feed entry shows.
type EntryKind string

// The feed's entry kinds.
const (
	EntryMessage  EntryKind = "message"
	EntryAction   EntryKind = "action"
	EntryWatchman EntryKind = "watchman"
	EntryMerge    EntryKind = "merge"
	EntryCoach    EntryKind = "coach"
)

// Entry is one line of the Watchman tab's feed. ID is "<kind>-<row id>",
// except a watchman entry, which folds a session's day,
// "watchman-<session>-<YYYY-MM-DD>", or, for items of no session, a target's
// day, "watchman-target-<target>-<YYYY-MM-DD>" (target 0 = none). Exactly
// one payload is set, the one of Kind.
//
// Order contract: the feed's order is SortKey's byte order, ascending, and
// nothing else. A client that merges or re-sorts entries (the Mac's and the
// phone's feed, Tasks 12/13) sorts by SortKey alone; At and ID do not
// recover the order (an action and its request can share At, and IDs compare
// as text).
type Entry struct {
	ID   string    `json:"id"`
	At   time.Time `json:"at"`
	Kind EntryKind `json:"kind"`
	// SortKey is "<At in unix ns, 20 digits>.<kind rank>.<row id, 20
	// digits>.<ID>": At first, then a turn's message before the actions it
	// caused, then the numeric row id, then ID. Set by Feed.
	SortKey  string         `json:"sort_key"`
	Message  *MessageEntry  `json:"message,omitempty"`
	Action   *ActionEntry   `json:"action,omitempty"`
	Watchman *WatchmanEntry `json:"watchman,omitempty"`
	Merge    *MergeEntry    `json:"merge,omitempty"`
	Coach    *CoachEntry    `json:"coach,omitempty"`

	row int64 // the row id: the order of entries of one kind at one instant
}

// kindOrder orders entries at one instant: a turn's message before the
// actions it caused.
var kindOrder = map[EntryKind]int{EntryMessage: 0, EntryAction: 1, EntryWatchman: 2, EntryMerge: 3, EntryCoach: 4}

// MessageEntry is an owner or assistant message of the orchestrator chat.
type MessageEntry struct {
	MessageID int64  `json:"message_id"`
	Role      string `json:"role"`
	Text      string `json:"text"`
	Status    string `json:"status"`
	TurnID    string `json:"turn_id"`
	// Attachments are the files bound to an owner message (#3014), in id
	// order; none leaves the key out.
	Attachments []MessageFile `json:"attachments,omitempty"`
}

// MessageFile is a file an owner message of the console chat carries: the
// phone shows it on the bubble and fetches its bytes by id.
type MessageFile struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	Mime string `json:"mime"`
	Size int64  `json:"size"`
}

// ActionEntry is an action the orchestrator chat proposed or took.
type ActionEntry struct {
	ActionID   int64  `json:"action_id"`
	Tool       string `json:"tool"`
	ArgsJSON   string `json:"args_json"`
	Reason     string `json:"reason"`
	Status     string `json:"status"`
	ResultJSON string `json:"result_json"`
	Error      string `json:"error"`
	TurnID     string `json:"turn_id"`
	// Cleared: the messages of its turn were cleared; it stands alone.
	Cleared bool `json:"cleared"`
	// MovedFrom is the workbench the action acted on when that one was merged
	// into this (its chat moved here); 0 = this workbench.
	MovedFrom int64       `json:"moved_from"`
	Undo      *ActionUndo `json:"undo,omitempty"`
	// Interrupted is what an action settled as InterruptedReason left
	// (AfterInterrupted): the sessions it started, or the setup's value now
	// and where to change it by hand; "" otherwise.
	Interrupted string `json:"interrupted,omitempty"`
}

// ActionUndo is an action's undo row; UndoneAt "" = not undone yet.
type ActionUndo struct {
	Kind     string `json:"kind"`
	UndoneAt string `json:"undone_at"`
}

// WatchmanEntry is a session's twin items and twin decisions of one local
// day, oldest first; At is the newest one's.
type WatchmanEntry struct {
	SessionID    int64               `json:"session_id"` // 0 = items of no session
	TargetID     int64               `json:"target_id"`  // the items' target when SessionID is 0, else 0
	SessionTitle string              `json:"session_title"`
	Day          string              `json:"day"` // YYYY-MM-DD, local
	Items        []WatchmanItemEntry `json:"items"`
}

// WatchmanItemEntry is a twin item (Source "item") or a decision the twin
// recorded (Source "decision").
type WatchmanItemEntry struct {
	ID         int64     `json:"id"`
	Source     string    `json:"source"`
	At         time.Time `json:"at"`
	Kind       string    `json:"kind"`
	State      string    `json:"state"`
	Outcome    string    `json:"outcome"`
	Question   string    `json:"question"`
	Choice     string    `json:"choice"`
	Rationale  string    `json:"rationale"`
	ParkReason string    `json:"park_reason"`
	// Unsure: the twin was not sure (watchman_items.unsure); OK / Correct…
	// are owed on the Mac. Always false on a decision.
	Unsure bool `json:"unsure"`
	// Feedback: the owner's OK / Correct… (watchman_items.feedback: "",
	// "ok", "corrected"); the phone drops its pointer once it is given.
	Feedback string `json:"feedback"`
	Decision string `json:"decision"`
	Why      string `json:"why"`
}

// MergeEntry is a merge waiting for the owner, shown while it is armed.
type MergeEntry struct {
	ItemID    int64     `json:"item_id"`
	SessionID int64     `json:"session_id"`
	TargetID  int64     `json:"target_id"`
	Since     time.Time `json:"since"`
	// Card is the pull request as the last pass saw it; PR -1 = unreadable.
	Card db.OwnerMergeCard `json:"card"`
	Ask  string            `json:"ask"`
}

// CoachEntry is an open proposal of the agent coach for this workbench.
type CoachEntry struct {
	ProposalID  int64  `json:"proposal_id"`
	Title       string `json:"title"`
	Why         string `json:"why"`
	Kind        string `json:"kind"`
	Destination string `json:"destination"`
}

// Feed lists workbench wb's feed since since, oldest first (by At, then ID).
// Open state — merges waiting for the owner, open coach proposals — shows
// whatever its age.
func Feed(ctx context.Context, d *db.DB, wb int64, since time.Time) ([]Entry, error) {
	// One cutoff for every source, compared with each entry's own time
	// (an action's is its owner message's when that is later). Action and
	// twin stamps are whole seconds, so their SQL filter keeps the whole
	// second and the rows are cut against since itself.
	sinceText := since.Truncate(time.Second).UTC().Format(time.RFC3339)
	conv, err := ChatOf(ctx, d, wb)
	if err != nil {
		return nil, err
	}
	var out []Entry
	for _, read := range []func() ([]Entry, error){
		func() ([]Entry, error) { return feedMessages(ctx, d, conv, since) },
		func() ([]Entry, error) { return feedActions(ctx, d, wb, conv, since, sinceText) },
		func() ([]Entry, error) { return feedWatchman(ctx, d, wb, since, sinceText) },
		func() ([]Entry, error) { return feedMerges(ctx, d, wb) },
		func() ([]Entry, error) { return feedCoach(ctx, d, wb) },
	} {
		entries, err := read()
		if err != nil {
			return nil, err
		}
		out = append(out, entries...)
	}
	for i := range out {
		e := &out[i]
		e.SortKey = fmt.Sprintf("%020d.%d.%020d.%s", e.At.UnixNano(), kindOrder[e.Kind], e.row, e.ID)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].SortKey < out[j].SortKey })
	return out, nil
}

// ChatOf is wb's orchestrator conversation, 0 = none yet.
func ChatOf(ctx context.Context, d *db.DB, wb int64) (int64, error) {
	var id int64
	err := d.QueryRowContext(ctx, `SELECT id FROM chat_conversations WHERE context_type = ? AND context_id = CAST(? AS TEXT)`,
		db.OrchestratorContextType, wb).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("finding the orchestrator chat of workbench %d: %w", wb, err)
	}
	return id, nil
}

func parseStamp(s string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("parsing feed time %q: %w", s, err)
	}
	return t, nil
}

// unixTime is a chat_messages created_at (unix seconds, REAL) as a time.
func unixTime(sec float64) time.Time {
	whole, frac := math.Modf(sec)
	return time.Unix(int64(whole), int64(frac*1e9))
}

func feedMessages(ctx context.Context, d *db.DB, conv int64, since time.Time) ([]Entry, error) {
	if conv == 0 {
		return nil, nil
	}
	// The REAL column is filtered to the whole second; each row is then cut
	// against since by its decoded time, as the other sources are.
	sinceUnix := 0.0
	if !since.IsZero() {
		sinceUnix = float64(since.Truncate(time.Second).Unix())
	}
	// One read transaction: the messages and their files are one snapshot,
	// so a turn that binds files between the two reads is never half seen.
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("listing orchestrator messages: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	files, err := feedMessageFiles(ctx, tx, conv, sinceUnix)
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, role, text, status, turn_id, created_at FROM chat_messages
		WHERE conversation_id = ? AND role IN ('user', 'assistant') AND created_at >= ?`, conv, sinceUnix)
	if err != nil {
		return nil, fmt.Errorf("listing orchestrator messages: %w", err)
	}
	defer rows.Close()
	var out []Entry
	for rows.Next() {
		var m MessageEntry
		var created float64
		if err := rows.Scan(&m.MessageID, &m.Role, &m.Text, &m.Status, &m.TurnID, &created); err != nil {
			return nil, fmt.Errorf("reading an orchestrator message: %w", err)
		}
		at := unixTime(created)
		if at.Before(since) {
			continue
		}
		m.Attachments = files[m.MessageID]
		out = append(out, Entry{ID: fmt.Sprintf("%s-%d", EntryMessage, m.MessageID), Kind: EntryMessage,
			At: at, Message: &m, row: m.MessageID})
	}
	return out, rows.Err()
}

// feedMessageFiles is the bound files of conv's messages from sinceUnix on,
// by message id, each list in id order. A pending file (no message yet) is
// not one.
func feedMessageFiles(ctx context.Context, tx *sql.Tx, conv int64, sinceUnix float64) (map[int64][]MessageFile, error) {
	rows, err := tx.QueryContext(ctx, `SELECT a.message_id, a.id, a.name, a.mime, a.size FROM chat_attachments a
		JOIN chat_messages m ON m.id = a.message_id
		WHERE m.conversation_id = ? AND m.created_at >= ? ORDER BY a.id`, conv, sinceUnix)
	if err != nil {
		return nil, fmt.Errorf("listing orchestrator message files: %w", err)
	}
	defer rows.Close()
	out := map[int64][]MessageFile{}
	for rows.Next() {
		var msg int64
		var f MessageFile
		if err := rows.Scan(&msg, &f.ID, &f.Name, &f.Mime, &f.Size); err != nil {
			return nil, fmt.Errorf("reading an orchestrator message file: %w", err)
		}
		out[msg] = append(out[msg], f)
	}
	return out, rows.Err()
}

// feedActions lists the actions of wb's chat — those of a workbench merged
// into wb included, its chat having moved here — and those acting on wb. An
// action stands no earlier than its turn's owner message: created_at keeps
// whole seconds, the message's time a fraction. The turns are read in one
// grouped pass over the actions' conversations, not once per action.
func feedActions(ctx context.Context, d *db.DB, wb, conv int64, cutoff time.Time, since string) ([]Entry, error) {
	rows, err := d.QueryContext(ctx, `WITH acts AS (
			SELECT * FROM agent_actions
			WHERE context_type = ? AND (context_id = CAST(? AS TEXT) OR conversation_id = ?) AND created_at >= ?
		), turns AS (
			SELECT conversation_id, turn_id, MAX(CASE WHEN role = 'user' THEN created_at END) AS asked
			FROM chat_messages
			WHERE conversation_id IN (SELECT conversation_id FROM acts) AND turn_id <> ''
			GROUP BY conversation_id, turn_id
		)
		SELECT a.id, a.tool, a.args_json, a.reason, a.status, COALESCE(a.result_json, ''),
			COALESCE(a.error, ''), a.turn_id, a.context_id, a.created_at,
			a.turn_id <> '' AND t.turn_id IS NULL,
			u.kind, u.undone_at, COALESCE(t.asked, 0)
		FROM acts a
		LEFT JOIN turns t ON t.conversation_id = a.conversation_id AND t.turn_id = a.turn_id
		LEFT JOIN orchestrator_undo u ON u.action_id = a.id`,
		db.OrchestratorContextType, wb, conv, since)
	if err != nil {
		return nil, fmt.Errorf("listing orchestrator actions of workbench %d: %w", wb, err)
	}
	defer rows.Close()
	var out []Entry
	var interrupted []db.AgentAction
	for rows.Next() {
		var a ActionEntry
		var contextID, created string
		var undoKind, undoneAt sql.NullString
		var asked float64
		if err := rows.Scan(&a.ActionID, &a.Tool, &a.ArgsJSON, &a.Reason, &a.Status, &a.ResultJSON, &a.Error, &a.TurnID,
			&contextID, &created, &a.Cleared, &undoKind, &undoneAt, &asked); err != nil {
			return nil, fmt.Errorf("reading an orchestrator action: %w", err)
		}
		if acted, err := strconv.ParseInt(contextID, 10, 64); err == nil && acted != wb {
			a.MovedFrom = acted
		}
		if undoKind.Valid {
			a.Undo = &ActionUndo{Kind: undoKind.String, UndoneAt: undoneAt.String}
		}
		at, err := parseStamp(created)
		if err != nil {
			return nil, err
		}
		if t := unixTime(asked); t.After(at) {
			at = t
		}
		if at.Before(cutoff) {
			continue
		}
		if a.Status == "failed" && a.Error == InterruptedReason {
			interrupted = append(interrupted, db.AgentAction{ID: a.ActionID, Tool: a.Tool, ArgsJSON: a.ArgsJSON,
				ContextID: contextID, CreatedAt: created})
		}
		out = append(out, Entry{ID: fmt.Sprintf("%s-%d", EntryAction, a.ActionID), Kind: EntryAction, At: at,
			Action: &a, row: a.ActionID})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing orchestrator actions of workbench %d: %w", wb, err)
	}
	rows.Close() // AfterInterrupted reads on the same handle
	byID := make(map[int64]*ActionEntry, len(out))
	for _, e := range out {
		byID[e.Action.ActionID] = e.Action
	}
	for _, a := range interrupted {
		line, err := AfterInterrupted(ctx, d, a)
		if err != nil {
			// What it left is a detail: a read that fails says so and
			// keeps the feed.
			line = "What it left could not be read"
		}
		if e := byID[a.ID]; e != nil {
			e.Interrupted = line
		}
	}
	return out, nil
}

// feedWatchman folds wb's twin items and twin decisions by session and local
// day.
func feedWatchman(ctx context.Context, d *db.DB, wb int64, cutoff time.Time, since string) ([]Entry, error) {
	rows, err := d.QueryContext(ctx, `SELECT x.id, x.source, x.session_id, x.target_id, COALESCE(s.title, ''), x.at, x.kind, x.state,
			x.outcome, x.question, x.choice, x.rationale, x.park_reason, x.unsure, x.feedback, x.decision, x.why
		FROM (
			SELECT id, 'item' AS source, COALESCE(session_id, 0) AS session_id, COALESCE(target_id, 0) AS target_id,
				COALESCE(decided_at, created_at) AS at,
				kind, state, outcome, question, choice, rationale, park_reason, unsure, feedback, '' AS decision, '' AS why
			FROM watchman_items WHERE workbench_id = ?
			UNION ALL
			SELECT id, 'decision', COALESCE(session_id, 0), COALESCE(target_id, 0), created_at, '', '', '', '', '', '', '', 0, '', decision, why
			FROM session_decisions WHERE workbench_id = ? AND decided_by = 'watchman'
		) x LEFT JOIN terminal_sessions s ON s.id = x.session_id AND s.`+db.NotDeletingSQL+`
		WHERE x.at >= ?
		ORDER BY x.at, x.source DESC, x.id`, wb, wb, since)
	if err != nil {
		return nil, fmt.Errorf("listing twin items of workbench %d: %w", wb, err)
	}
	defer rows.Close()
	groups := map[string]*Entry{}
	var order []string
	for rows.Next() {
		var it WatchmanItemEntry
		var session, target int64
		var title, at string
		if err := rows.Scan(&it.ID, &it.Source, &session, &target, &title, &at, &it.Kind, &it.State, &it.Outcome, &it.Question,
			&it.Choice, &it.Rationale, &it.ParkReason, &it.Unsure, &it.Feedback, &it.Decision, &it.Why); err != nil {
			return nil, fmt.Errorf("reading a twin item of workbench %d: %w", wb, err)
		}
		if it.At, err = parseStamp(at); err != nil {
			return nil, err
		}
		if it.At.Before(cutoff) {
			continue
		}
		day := it.At.Local().Format(time.DateOnly)
		id := fmt.Sprintf("%s-%d-%s", EntryWatchman, session, day)
		if session == 0 {
			id = fmt.Sprintf("%s-target-%d-%s", EntryWatchman, target, day)
		} else {
			target = 0 // a session's items fold together whatever their target
		}
		g, ok := groups[id]
		if !ok {
			g = &Entry{ID: id, Kind: EntryWatchman,
				Watchman: &WatchmanEntry{SessionID: session, TargetID: target, SessionTitle: title, Day: day}}
			groups[id] = g
			order = append(order, id)
		}
		g.Watchman.Items = append(g.Watchman.Items, it)
		g.At = it.At // rows come oldest first: the last one is the newest
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing twin items of workbench %d: %w", wb, err)
	}
	out := make([]Entry, 0, len(order))
	for _, id := range order {
		out = append(out, *groups[id])
	}
	return out, nil
}

// feedMerges lists the merges waiting for the owner whose item the twin may
// still act on: a take-back hides the card.
func feedMerges(ctx context.Context, d *db.DB, wb int64) ([]Entry, error) {
	type merge struct {
		MergeEntry
		card sql.NullString
	}
	var merges []merge
	err := func() error {
		rows, err := d.QueryContext(ctx, `SELECT id, COALESCE(session_id, 0), COALESCE(target_id, 0), owner_merge_since,
				owner_merge_card, COALESCE(owner_merge_ask, '')
			FROM watchman_items WHERE workbench_id = ? AND `+db.WatchmanWaitsForOwnerMergeSQL, wb)
		if err != nil {
			return fmt.Errorf("listing owner merges of workbench %d: %w", wb, err)
		}
		defer rows.Close()
		for rows.Next() {
			var m merge
			var since string
			if err := rows.Scan(&m.ItemID, &m.SessionID, &m.TargetID, &since, &m.card, &m.Ask); err != nil {
				return fmt.Errorf("reading an owner merge of workbench %d: %w", wb, err)
			}
			if m.Since, err = parseStamp(since); err != nil {
				return err
			}
			merges = append(merges, m)
		}
		return rows.Err()
	}()
	if err != nil {
		return nil, err
	}
	// Arming is read after the rows are closed: the test database has one
	// connection.
	var out []Entry
	for _, m := range merges {
		armed, err := d.WatchmanItemArmed(m.SessionID, m.TargetID)
		if err != nil {
			return nil, err
		}
		if !armed {
			continue
		}
		if !m.card.Valid || json.Unmarshal([]byte(m.card.String), &m.Card) != nil {
			m.Card = db.OwnerMergeCard{PR: -1}
		}
		entry := m.MergeEntry
		out = append(out, Entry{ID: fmt.Sprintf("%s-%d", EntryMerge, m.ItemID), Kind: EntryMerge, At: m.Since, Merge: &entry,
			row: m.ItemID})
	}
	return out, nil
}

func feedCoach(ctx context.Context, d *db.DB, wb int64) ([]Entry, error) {
	rows, err := d.QueryContext(ctx, `SELECT id, title, why, kind, destination, created_at FROM coach_proposals
		WHERE workbench_id = ? AND status = 'open'`, wb)
	if err != nil {
		return nil, fmt.Errorf("listing coach proposals of workbench %d: %w", wb, err)
	}
	defer rows.Close()
	var out []Entry
	for rows.Next() {
		var c CoachEntry
		var created string
		if err := rows.Scan(&c.ProposalID, &c.Title, &c.Why, &c.Kind, &c.Destination, &created); err != nil {
			return nil, fmt.Errorf("reading a coach proposal of workbench %d: %w", wb, err)
		}
		at, err := parseStamp(created)
		if err != nil {
			return nil, err
		}
		out = append(out, Entry{ID: fmt.Sprintf("%s-%d", EntryCoach, c.ProposalID), Kind: EntryCoach, At: at, Coach: &c, row: c.ProposalID})
	}
	return out, rows.Err()
}
