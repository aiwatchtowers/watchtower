package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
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
	if json.Unmarshal([]byte(raw.String), &doc) != nil {
		return openTools{}, false
	}
	for _, steps := range doc {
		for _, stamp := range steps {
			if _, ok := ParseAgentStateStamp(stamp); !ok {
				return openTools{}, false
			}
		}
	}
	if doc == nil {
		doc = openTools{}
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

// ApplyToolChange applies c, an event of time at, to row id's open tool calls:
// read, changed and written in one write transaction, so hooks of parallel
// calls and subagents and the session host never lose each other's change. A
// value that cannot be read stays (its readers hold the Return) until a
// ToolCloseAll replaces it. A row that is gone changes nothing.
func (db *DB) ApplyToolChange(id int64, c ToolChange, at time.Time) error {
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("changing terminal session %d's open tools: %w", id, err)
	}
	defer func() { _ = tx.Rollback() }()
	var raw sql.NullString
	err = tx.QueryRow(`SELECT agent_open_tools FROM terminal_sessions WHERE id = ?`, id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading terminal session %d's open tools: %w", id, err)
	}
	doc, ok := decodeOpenTools(raw)
	if err := doc.apply(c, AgentStateStamp(at)); err != nil {
		return fmt.Errorf("terminal session %d: %w", id, err)
	}
	if !ok && c.Op != ToolCloseAll {
		return nil
	}
	var next sql.NullString
	if len(doc) > 0 {
		body, err := json.Marshal(doc)
		if err != nil {
			return fmt.Errorf("encoding terminal session %d's open tools: %w", id, err)
		}
		next = sql.NullString{String: string(body), Valid: true}
	}
	if next == raw {
		return nil
	}
	if _, err := tx.Exec(`UPDATE terminal_sessions SET agent_open_tools = ? WHERE id = ?`, next, id); err != nil {
		return fmt.Errorf("writing terminal session %d's open tools: %w", id, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("writing terminal session %d's open tools: %w", id, err)
	}
	return nil
}

// OpenTools reports whether a tool call of row id is open that was opened at
// or after since, the start of the running process: a call an earlier run left
// behind is not open. A value that cannot be read counts as open. Only a
// reader about to press Return asks (GetTerminalSession leaves the column out,
// as TerminalAgentTurns' is).
func (db *DB) OpenTools(id int64, since time.Time) (open bool, err error) {
	var raw sql.NullString
	err = db.QueryRow(`SELECT agent_open_tools FROM terminal_sessions WHERE id = ?`, id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading terminal session %d's open tools: %w", id, err)
	}
	doc, ok := decodeOpenTools(raw)
	if !ok {
		return true, nil
	}
	from := AgentStateStamp(since)
	for _, steps := range doc {
		for _, opened := range steps {
			if opened >= from {
				return true, nil
			}
		}
	}
	return false, nil
}
