package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// The chat context types ResolveChatWorkbench reads a workbench from (spec
// 2026-12-03-chat-workbench-parity-design §1, "Workbench tools in chats").
const (
	chatContextTarget          = "target"
	chatContextAutomation      = "automation"
	chatContextAutomationDraft = "automation_draft"
	chatContextReviewer        = "review_reviewer"
	chatContextAskExplain      = "owner_ask_explain"
)

// ResolveChatWorkbench is the workbench a chat works on, from its context:
// a target chat → the target's workbench; a Watchman goal chat → its
// target's, while it is still the hint the turn was composed with (0 = no
// hint: the target's now); the automation editor → the
// automation's (0 = a personal one); a spec review thread and a "Not clear?"
// chat → their ask's workbench; the Reviewer → the workbench its context
// names; the "New automation" chat (no context, or its draft context) →
// hint, the workbench its prompt names. Every other chat — main, Idea,
// Track, Meeting, Inbox Tune — is 0. A row or workbench that no longer
// exists, or a context id that does not parse, is 0 with no error: such a
// chat simply has no workbench (it keeps the workbench tools through their
// workbench_id argument). Only a failed read is an error.
//
// Called once per tool call by the chat bindings (cmd's chatWorkbenchFunc,
// through tools.ResolveChatWorkbench), so a workbench deleted mid-chat stops
// binding the next call.
func (db *DB) ResolveChatWorkbench(contextType, contextID string, hint int64) (int64, error) {
	id, err := db.chatContextWorkbench(contextType, strings.TrimSpace(contextID), hint)
	if err != nil || id <= 0 {
		return 0, err
	}
	return db.chatLiveWorkbench(id)
}

// chatContextWorkbench is the workbench id the context names, not yet
// checked to exist.
func (db *DB) chatContextWorkbench(contextType, contextID string, hint int64) (int64, error) {
	switch contextType {
	case chatContextTarget:
		return db.chatTargetWorkbench(contextID)
	case WatchmanGoalContextType:
		// A goal chat works on its target's workbench. The turn pins the
		// one it was composed with (`--chat-workbench`): a target moved to
		// another workbench since leaves this turn with none, so it never
		// acts on a workbench its prompt did not show; the next turn
		// follows the target.
		id, err := db.chatTargetWorkbench(contextID)
		if err != nil || (hint != 0 && id != hint) {
			return 0, err
		}
		return id, nil
	case chatContextAutomation:
		id, ok := parseChatRowID(contextID)
		if !ok {
			return 0, nil
		}
		a, err := db.GetAutomation(id)
		if errors.Is(err, ErrAutomationNotFound) {
			return 0, nil
		}
		if err != nil {
			return 0, fmt.Errorf("reading the chat's automation %d: %w", id, err)
		}
		return a.ProjectID, nil
	case SpecReviewThreadContextType, chatContextAskExplain:
		// "<workbench>:<ask>[:<item>]": the ask decides, not the leading id.
		return db.chatAskWorkbench(chatContextField(contextID, 1))
	case chatContextReviewer:
		// "<workbench>:<branch>" or "<workbench>:f<folder>:<branch>": no ask.
		id, _ := parseChatRowID(chatContextField(contextID, 0))
		return id, nil
	case "", chatContextAutomationDraft:
		return hint, nil
	}
	return 0, nil
}

// chatTargetWorkbench is the workbench of the target whose id is raw; 0 for an
// id that does not parse, a target that no longer exists or one with none.
func (db *DB) chatTargetWorkbench(raw string) (int64, error) {
	id, ok := parseChatRowID(raw)
	if !ok {
		return 0, nil
	}
	t, err := db.GetTargetByID(int(id))
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("reading the chat's target %d: %w", id, err)
	}
	return t.WorkbenchID.Int64, nil
}

// chatAskWorkbench is the workbench of the ask whose id is raw; 0 for an id that
// does not parse or an ask that no longer exists.
func (db *DB) chatAskWorkbench(raw string) (int64, error) {
	id, ok := parseChatRowID(raw)
	if !ok {
		return 0, nil
	}
	wb, err := db.OwnerAskWorkbenchID(id)
	if errors.Is(err, ErrAskNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("reading the chat's ask %d: %w", id, err)
	}
	return wb, nil
}

// chatLiveWorkbench is id while that workbench exists, else 0.
func (db *DB) chatLiveWorkbench(id int64) (int64, error) {
	_, err := db.GetWorkbench(id)
	if errors.Is(err, ErrWorkbenchNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return id, nil
}

// chatContextField is the i-th ':'-separated field of a context id ("" past the end).
func chatContextField(contextID string, i int) string {
	fields := strings.Split(contextID, ":")
	if i >= len(fields) {
		return ""
	}
	return fields[i]
}

// parseChatRowID reads a positive row id of a context id.
func parseChatRowID(raw string) (int64, bool) {
	id, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	return id, err == nil && id > 0
}

// draftContextWorkbench is the workbench a "New automation" chat's context id
// names: its last "-wb<id>", as the Desktop writes it
// (AutomationEditorChatSurface.draftContextID) and reads it back
// (AutomationListSections.workbenchID(fromContextID:)); 0 for a personal
// draft or a suffix that is not a positive id in plain digits.
func draftContextWorkbench(contextID string) int64 {
	i := strings.LastIndex(contextID, "-wb")
	if i < 0 {
		return 0
	}
	digits := contextID[i+len("-wb"):]
	if strings.Trim(digits, "0123456789") != "" {
		return 0
	}
	id, ok := parseChatRowID(digits)
	if !ok {
		return 0
	}
	return id
}

// ErrChatNotFound is a conversation id with no chat_conversations row.
var ErrChatNotFound = errors.New("the chat does not exist")

// ChatWorkbenchFor is the live workbench chat conversationID works on, by
// its stored context (ResolveChatWorkbench); 0 = none. A "New automation"
// chat's workbench, which ResolveChatWorkbench takes as its turn's hint, is
// read here from its context id (draftContextWorkbench). A conversation that
// does not exist is an error.
func (db *DB) ChatWorkbenchFor(conversationID int64) (int64, error) {
	c, err := db.GetChatConversation(conversationID)
	if err != nil {
		return 0, err
	}
	if c == nil {
		return 0, fmt.Errorf("chat #%d: %w", conversationID, ErrChatNotFound)
	}
	var hint int64
	if c.ContextType == chatContextAutomationDraft {
		hint = draftContextWorkbench(c.ContextID)
	}
	wb, err := db.ResolveChatWorkbench(c.ContextType, c.ContextID, hint)
	if err != nil {
		return 0, fmt.Errorf("reading the workbench of chat #%d: %w", conversationID, err)
	}
	return wb, nil
}

// ChatSwitchFor is the agent browser switch that decides for chat
// conversationID: a chat whose stored context names a live workbench
// (ChatWorkbenchFor) follows that workbench's switch only
// (AgentBrowserEnabled), every other chat AgentBrowserInChats. One switch
// decides for any chat, never two (spec
// 2026-12-18-webkit-agent-browser-design §11, S6). A conversation that does
// not exist is an error: callers treat any error as off.
func (db *DB) ChatSwitchFor(ctx context.Context, conversationID int64) (bool, error) {
	wb, err := db.ChatWorkbenchFor(conversationID)
	if err != nil {
		return false, err
	}
	if wb > 0 {
		return db.AgentBrowserEnabled(ctx, wb)
	}
	return db.AgentBrowserInChats(ctx)
}
