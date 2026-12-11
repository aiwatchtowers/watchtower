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
// except a watchman entry, which folds a session's day:
// "watchman-<session>-<YYYY-MM-DD>". Exactly one payload is set, the one of
// Kind.
type Entry struct {
	ID       string         `json:"id"`
	At       time.Time      `json:"at"`
	Kind     EntryKind      `json:"kind"`
	Message  *MessageEntry  `json:"message,omitempty"`
	Action   *ActionEntry   `json:"action,omitempty"`
	Watchman *WatchmanEntry `json:"watchman,omitempty"`
	Merge    *MergeEntry    `json:"merge,omitempty"`
	Coach    *CoachEntry    `json:"coach,omitempty"`
}

// MessageEntry is an owner or assistant message of the orchestrator chat.
type MessageEntry struct {
	MessageID int64  `json:"message_id"`
	Role      string `json:"role"`
	Text      string `json:"text"`
	Status    string `json:"status"`
	TurnID    string `json:"turn_id"`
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
	Decision   string    `json:"decision"`
	Why        string    `json:"why"`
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
	sinceText := since.UTC().Format(time.RFC3339)
	conv, err := orchestratorChat(ctx, d, wb)
	if err != nil {
		return nil, err
	}
	var out []Entry
	for _, read := range []func() ([]Entry, error){
		func() ([]Entry, error) { return feedMessages(ctx, d, conv, since) },
		func() ([]Entry, error) { return feedActions(ctx, d, wb, conv, sinceText) },
		func() ([]Entry, error) { return feedWatchman(ctx, d, wb, sinceText) },
		func() ([]Entry, error) { return feedMerges(ctx, d, wb) },
		func() ([]Entry, error) { return feedCoach(ctx, d, wb) },
	} {
		entries, err := read()
		if err != nil {
			return nil, err
		}
		out = append(out, entries...)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].At.Equal(out[j].At) {
			return out[i].At.Before(out[j].At)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// orchestratorChat is wb's orchestrator conversation, 0 = none yet.
func orchestratorChat(ctx context.Context, d *db.DB, wb int64) (int64, error) {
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

func feedMessages(ctx context.Context, d *db.DB, conv int64, since time.Time) ([]Entry, error) {
	if conv == 0 {
		return nil, nil
	}
	sinceUnix := 0.0
	if !since.IsZero() {
		sinceUnix = float64(since.UnixNano()) / 1e9
	}
	rows, err := d.QueryContext(ctx, `SELECT id, role, text, status, turn_id, created_at FROM chat_messages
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
		sec, frac := math.Modf(created)
		out = append(out, Entry{ID: fmt.Sprintf("%s-%d", EntryMessage, m.MessageID), Kind: EntryMessage,
			At: time.Unix(int64(sec), int64(frac*1e9)), Message: &m})
	}
	return out, rows.Err()
}

// feedActions lists the actions of wb's chat — those of a workbench merged
// into wb included, its chat having moved here — and those acting on wb.
func feedActions(ctx context.Context, d *db.DB, wb, conv int64, since string) ([]Entry, error) {
	rows, err := d.QueryContext(ctx, `SELECT a.id, a.tool, a.args_json, a.reason, a.status, COALESCE(a.result_json, ''),
			COALESCE(a.error, ''), a.turn_id, a.context_id, a.created_at,
			a.turn_id <> '' AND NOT EXISTS (SELECT 1 FROM chat_messages m
				WHERE m.conversation_id = a.conversation_id AND m.turn_id = a.turn_id),
			u.kind, u.undone_at
		FROM agent_actions a LEFT JOIN orchestrator_undo u ON u.action_id = a.id
		WHERE a.context_type = ? AND (a.context_id = CAST(? AS TEXT) OR a.conversation_id = ?) AND a.created_at >= ?`,
		db.OrchestratorContextType, wb, conv, since)
	if err != nil {
		return nil, fmt.Errorf("listing orchestrator actions of workbench %d: %w", wb, err)
	}
	defer rows.Close()
	var out []Entry
	for rows.Next() {
		var a ActionEntry
		var contextID, created string
		var undoKind, undoneAt sql.NullString
		if err := rows.Scan(&a.ActionID, &a.Tool, &a.ArgsJSON, &a.Reason, &a.Status, &a.ResultJSON, &a.Error, &a.TurnID,
			&contextID, &created, &a.Cleared, &undoKind, &undoneAt); err != nil {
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
		out = append(out, Entry{ID: fmt.Sprintf("%s-%d", EntryAction, a.ActionID), Kind: EntryAction, At: at, Action: &a})
	}
	return out, rows.Err()
}

// feedWatchman folds wb's twin items and twin decisions by session and local
// day.
func feedWatchman(ctx context.Context, d *db.DB, wb int64, since string) ([]Entry, error) {
	rows, err := d.QueryContext(ctx, `SELECT x.id, x.source, x.session_id, COALESCE(s.title, ''), x.at, x.kind, x.state,
			x.outcome, x.question, x.choice, x.rationale, x.park_reason, x.decision, x.why
		FROM (
			SELECT id, 'item' AS source, COALESCE(session_id, 0) AS session_id, COALESCE(decided_at, created_at) AS at,
				kind, state, outcome, question, choice, rationale, park_reason, '' AS decision, '' AS why
			FROM watchman_items WHERE workbench_id = ?
			UNION ALL
			SELECT id, 'decision', COALESCE(session_id, 0), created_at, '', '', '', '', '', '', '', decision, why
			FROM session_decisions WHERE workbench_id = ? AND decided_by = 'watchman'
		) x LEFT JOIN terminal_sessions s ON s.id = x.session_id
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
		var session int64
		var title, at string
		if err := rows.Scan(&it.ID, &it.Source, &session, &title, &at, &it.Kind, &it.State, &it.Outcome, &it.Question,
			&it.Choice, &it.Rationale, &it.ParkReason, &it.Decision, &it.Why); err != nil {
			return nil, fmt.Errorf("reading a twin item of workbench %d: %w", wb, err)
		}
		if it.At, err = parseStamp(at); err != nil {
			return nil, err
		}
		day := it.At.Local().Format(time.DateOnly)
		id := fmt.Sprintf("%s-%d-%s", EntryWatchman, session, day)
		g, ok := groups[id]
		if !ok {
			g = &Entry{ID: id, Kind: EntryWatchman,
				Watchman: &WatchmanEntry{SessionID: session, SessionTitle: title, Day: day}}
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
			FROM watchman_items WHERE workbench_id = ? AND owner_merge_since IS NOT NULL`, wb)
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
		out = append(out, Entry{ID: fmt.Sprintf("%s-%d", EntryMerge, m.ItemID), Kind: EntryMerge, At: m.Since, Merge: &entry})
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
		out = append(out, Entry{ID: fmt.Sprintf("%s-%d", EntryCoach, c.ProposalID), Kind: EntryCoach, At: at, Coach: &c})
	}
	return out, rows.Err()
}
