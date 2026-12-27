package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

// ToolOp is what one event says about the tool calls open in a session.
type ToolOp string

const (
	// ToolOpen opens one call.
	ToolOpen ToolOp = "open"
	// ToolClose closes one call.
	ToolClose ToolOp = "close"
	// ToolCloseConversation closes every call of one conversation.
	ToolCloseConversation ToolOp = "close_conversation"
	// ToolCloseAll closes every call of the session, subagents' included.
	ToolCloseAll ToolOp = "close_all"
)

// ToolChange is one change of terminal_sessions.agent_open_tools.
// Conversation is the conversation the call belongs to (a subagent has its
// own), Step the call's key in it.
type ToolChange struct {
	Op           ToolOp
	Conversation string
	Step         string
}

// openTools is the stored value: conversation -> step -> open time.
type openTools map[string]map[string]string

// decodeOpenTools reads a stored agent_open_tools value; NULL is no call. ok
// is false for a value that cannot be read, a stamp in it included.
func decodeOpenTools(raw sql.NullString) (doc openTools, ok bool) {
	if !raw.Valid {
		return openTools{}, true
	}
	if json.Unmarshal([]byte(raw.String), &doc) != nil || doc == nil { // JSON null
		return openTools{}, false
	}
	for _, steps := range doc {
		if steps == nil {
			return openTools{}, false
		}
		for _, stamp := range steps {
			if _, ok := ParseAgentStateStamp(stamp); !ok {
				return openTools{}, false
			}
		}
	}
	return doc, true
}

// apply does c, whose event came at stamp. A close never takes a call opened
// after its event; one of many leaves a call of the same millisecond too, as
// nothing says which came first and an open call only holds a Return.
func (t openTools) apply(c ToolChange, stamp string) error {
	closeOlder := func(conversation string) {
		maps.DeleteFunc(t[conversation], func(_, opened string) bool { return opened < stamp })
	}
	switch c.Op {
	case ToolOpen:
		if t[c.Conversation] == nil {
			t[c.Conversation] = map[string]string{}
		}
		t[c.Conversation][c.Step] = max(t[c.Conversation][c.Step], stamp)
	case ToolClose:
		if t[c.Conversation][c.Step] <= stamp {
			delete(t[c.Conversation], c.Step)
		}
	case ToolCloseConversation:
		closeOlder(c.Conversation)
	case ToolCloseAll:
		for conversation := range t {
			closeOlder(conversation)
		}
	default:
		return fmt.Errorf("unknown tool change %q", c.Op)
	}
	maps.DeleteFunc(t, func(_ string, steps map[string]string) bool { return len(steps) == 0 })
	return nil
}

// readOpenTools reads row id's column through queryRow; found is false for a
// row that is gone.
func readOpenTools(queryRow func(string, ...any) *sql.Row, id int64) (raw sql.NullString, found bool, err error) {
	err = queryRow(`SELECT agent_open_tools FROM terminal_sessions WHERE id = ?`, id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return raw, false, nil
	}
	if err != nil {
		return raw, false, fmt.Errorf("reading terminal session %d's open tools: %w", id, err)
	}
	return raw, true, nil
}

// ApplyToolChange applies c, an event of time at, to row id's open tool calls,
// after every kept change of the row (KeepToolChange): read, changed and
// written in one write transaction, so hooks of parallel calls and subagents
// and the session host never lose each other's change. A value that cannot be
// read stays (its readers hold the Return) until a ToolCloseAll replaces it. A
// row that is gone changes nothing. A close over no open call takes no write
// lock: a call opened since is newer than it.
func (db *DB) ApplyToolChange(id int64, c ToolChange, at time.Time) error {
	switch c.Op {
	case ToolOpen, ToolClose, ToolCloseConversation, ToolCloseAll:
	default:
		return fmt.Errorf("terminal session %d: unknown tool change %q", id, c.Op)
	}
	if c.Op != ToolOpen && ToolsUnrecordedAt(db.path(), id) == "" {
		if raw, _, err := readOpenTools(db.QueryRow, id); err != nil || !raw.Valid {
			return err
		}
	}
	return db.writeToolChanges(id, &keptToolChange{ToolChange: c, At: AgentStateStamp(at)})
}

// ApplyKeptToolChanges applies the kept changes of row id, if any.
func (db *DB) ApplyKeptToolChanges(id int64) error {
	if ToolsUnrecordedAt(db.path(), id) == "" {
		return nil
	}
	return db.writeToolChanges(id, nil)
}

// writeToolChanges applies the row's kept changes and c (nil: none) in the
// order of their events. The files it applied go only after the commit: a
// crash between the two applies them once more, which can only open a closed
// call again until the turn or the process ends.
func (db *DB) writeToolChanges(id int64, c *keptToolChange) error {
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("changing terminal session %d's open tools: %w", id, err)
	}
	defer func() { _ = tx.Rollback() }()
	raw, found, err := readOpenTools(tx.QueryRow, id)
	if err != nil || !found {
		return err
	}
	changes, err := readKeptToolChanges(db.path(), id)
	if err != nil {
		return fmt.Errorf("terminal session %d: %w", id, err)
	}
	if c != nil {
		changes = append(changes, *c)
	}
	slices.SortStableFunc(changes, func(a, b keptToolChange) int { return strings.Compare(a.At, b.At) })
	closedAll := "" // the newest close of all, from wherever it was read
	for _, change := range changes {
		if !change.unreadable && change.Op == ToolCloseAll {
			closedAll = change.At
		}
	}
	doc, ok := decodeOpenTools(raw)
	applied := make([]string, 0, len(changes))
	for _, change := range changes {
		if change.unreadable {
			// Its readers hold the Return: only a close of all, from
			// after it, ends that.
			if change.At <= closedAll {
				applied = append(applied, change.file)
			}
			continue
		}
		if err := doc.apply(change.ToolChange, change.At); err != nil {
			return fmt.Errorf("terminal session %d: %w", id, err)
		}
		ok = ok || change.Op == ToolCloseAll
		if change.file != "" {
			applied = append(applied, change.file)
		}
	}
	var next sql.NullString
	if len(doc) > 0 {
		body, err := json.Marshal(doc)
		if err != nil {
			return fmt.Errorf("encoding terminal session %d's open tools: %w", id, err)
		}
		next = sql.NullString{String: string(body), Valid: true}
	}
	if ok && next != raw {
		if _, err := tx.Exec(`UPDATE terminal_sessions SET agent_open_tools = ? WHERE id = ?`, next, id); err != nil {
			return fmt.Errorf("writing terminal session %d's open tools: %w", id, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("writing terminal session %d's open tools: %w", id, err)
		}
	}
	return removeKeptToolChanges(applied)
}

// OpenTools reports whether a tool call of row id is open (ToolCallOpen), or
// a change of its calls is only kept (ToolsUnrecordedAt).
// GetTerminalSession leaves the column out, as TerminalAgentTurns' is.
func (db *DB) OpenTools(id int64, since time.Time) (open bool, err error) {
	stamp := AgentStateStamp(since)
	kept := ToolsUnrecordedAt(db.path(), id)
	raw, _, err := readOpenTools(db.QueryRow, id)
	if kept = max(kept, ToolsUnrecordedAt(db.path(), id)); kept != "" && kept >= stamp {
		return true, nil
	}
	if err != nil || !raw.Valid {
		return false, err
	}
	return ToolCallOpen(raw.String, stamp), nil
}

// ToolCallOpen reports whether stored, an agent_open_tools value, holds a call
// opened at or after since, the agent-state stamp of the running process's
// start: a call an earlier run left behind is not open. A value that cannot
// be read counts as open.
func ToolCallOpen(stored, since string) bool {
	doc, ok := decodeOpenTools(sql.NullString{String: stored, Valid: true})
	if !ok {
		return true
	}
	for _, steps := range doc {
		for _, opened := range steps {
			if opened >= since {
				return true
			}
		}
	}
	return false
}
