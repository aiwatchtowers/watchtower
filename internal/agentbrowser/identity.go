package agentbrowser

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"watchtower/internal/browserwire"
	"watchtower/internal/chatdir"
	"watchtower/internal/db"
	"watchtower/internal/devpack"
)

// Who calls the browser (spec 2026-12-18-webkit-agent-browser-design §4): a
// workbench terminal session or a Watchtower chat, each named by an
// environment variable its host sets and believed only from that caller's
// own folder.
const (
	// SessionEnv names the calling terminal session (tools.TerminalSessionEnv).
	SessionEnv = "WATCHTOWER_TERMINAL_SESSION_ID"
	// ChatEnv names the calling chat conversation. Only the warm Claude chat
	// session sets it (claudeEnv, internal/chat), over any inherited value; a
	// Codex chat has no shell and gets none.
	ChatEnv = "WATCHTOWER_CHAT_CONVERSATION_ID"
)

// MsgNoIdentity is the refusal of a call from anywhere else.
const MsgNoIdentity = "run this from a Watchtower workbench session or the main AI Chat"

// BigChat reports whether a chat on surface with contextType is the big chat,
// the only chat with the browser (owner's ask #2763). An empty contextType
// counts as none: GetChatConversation reads a NULL context_type as "". The
// target chat and the chats embedded elsewhere, which run on main with a
// context type, have none.
func BigChat(surface, contextType string) bool {
	return surface == "main" && contextType == ""
}

// MsgBigChatOnly is the refusal of a call from a chat that has no browser
// (BigChat).
const MsgBigChatOnly = "the agent browser works only in the main AI Chat and in workbench sessions, not in this chat"

// The instance key prefixes (browser_grants.instance_key).
const (
	sessionKeyPrefix = "session:"
	chatKeyPrefix    = "chat:"
	connectKeyPrefix = "connect:"
)

// parseKey splits an instance key: exactly one of the ids is set. A connect
// key is believed no more than the others: the Desktop checks its token.
func parseKey(key string) (sessionID, conversationID, connectRun int64, err error) {
	if raw, ok := strings.CutPrefix(key, connectKeyPrefix); ok {
		if n, ok := parseConnectRun(raw); ok {
			return 0, 0, n, nil
		}
	}
	for prefix, id := range map[string]*int64{sessionKeyPrefix: &sessionID, chatKeyPrefix: &conversationID} {
		if raw, ok := strings.CutPrefix(key, prefix); ok {
			if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n > 0 {
				*id = n
				return sessionID, conversationID, 0, nil
			}
		}
	}
	return 0, 0, 0, &browserwire.Error{Code: browserwire.CodeUnknownKey, Message: MsgNoIdentity}
}

// ResolveKey is the caller's browser key, "session:N" (the terminal session
// SessionEnv names, TerminalSession's rule) or "chat:N" (the conversation
// ChatEnv names, chatCaller's rule), and its workbench (0 for a chat). No
// trusted caller is an *browserwire.Error (unknown_key, MsgNoIdentity), and
// so is a chat without the browser (ChatKey); a failed read is its own
// error.
func ResolveKey(ctx context.Context, d *db.DB, getenv func(string) string, cwd string) (key string, workbenchID int64, err error) {
	session, wb, err := TerminalSession(ctx, d, getenv, cwd)
	if err != nil {
		return "", 0, fmt.Errorf("reading the calling session: %w", err)
	}
	if session > 0 {
		return sessionKeyPrefix + strconv.FormatInt(session, 10), wb, nil
	}
	conv, wb, err := chatCaller(ctx, d, getenv, cwd)
	if err != nil {
		return "", 0, fmt.Errorf("reading the calling chat: %w", err)
	}
	if conv > 0 {
		if key, err = ChatKey(d, conv); err != nil {
			return "", 0, err
		}
		return key, wb, nil
	}
	return "", 0, &browserwire.Error{Code: browserwire.CodeUnknownKey, Message: MsgNoIdentity}
}

// ChatKey is conversation id's browser key. By its stored row a conversation
// with a context type has none (BigChat; MsgBigChatOnly), nor has one that
// is gone (MsgNoIdentity): both unknown_key.
func ChatKey(d *db.DB, id int64) (string, error) {
	chat, err := d.GetChatConversation(id)
	if err != nil {
		return "", err
	}
	if chat == nil {
		return "", &browserwire.Error{Code: browserwire.CodeUnknownKey, Message: MsgNoIdentity}
	}
	if !BigChat("main", chat.ContextType) {
		return "", &browserwire.Error{Code: browserwire.CodeUnknownKey, Message: MsgBigChatOnly}
	}
	return chatKeyPrefix + strconv.FormatInt(id, 10), nil
}

// chatCaller is the conversation ChatEnv names and its workbench (0 =
// none), trusted only when cwd is exactly the folder that chat works in
// (chatdir.Place: its own folder, or its workbench's). Unset, garbage, a
// conversation that is gone or a cwd elsewhere is 0, 0 with no error.
func chatCaller(ctx context.Context, d *db.DB, getenv func(string) string, cwd string) (conversationID, workbenchID int64, err error) {
	id, perr := strconv.ParseInt(strings.TrimSpace(getenv(ChatEnv)), 10, 64)
	if perr != nil || id <= 0 || cwd == "" {
		return 0, 0, nil //nolint:nilerr // garbage in the environment names no chat
	}
	wb, err := d.ChatWorkbenchFor(id)
	if errors.Is(err, db.ErrChatNotFound) {
		return 0, 0, nil
	}
	if err != nil {
		return 0, 0, err
	}
	file, err := chatdir.DatabaseFile(d)
	if err != nil {
		return 0, 0, err
	}
	place, _, err := chatdir.Place(ctx, d, file, id, wb)
	if err != nil {
		return 0, 0, err
	}
	if folderKey(cwd) != folderKey(place) {
		return 0, 0, nil
	}
	return id, wb, nil
}

// TerminalSession is the terminal session the environment names and its
// workbench, trusted only when cwd (the caller's working directory) lies
// inside one of that workbench's live folders, or at the same place
// (devpack.BrowserPlace: a linked worktree's main checkout). The session id
// is an environment variable: a workspace switched after registration, two
// workspaces at one checkout, or a nested claude started in another
// workbench's checkout would otherwise act for the wrong session. Unset,
// garbage, a gone row, a session with no workbench, a gone workbench or a
// cwd elsewhere is 0, 0 with no error. A failed read is the error.
func TerminalSession(ctx context.Context, d *db.DB, getenv func(string) string, cwd string) (sessionID, workbenchID int64, err error) {
	id, perr := strconv.ParseInt(strings.TrimSpace(getenv(SessionEnv)), 10, 64)
	if perr != nil || id <= 0 {
		return 0, 0, nil //nolint:nilerr // garbage in the environment names no session
	}
	s, err := d.GetTerminalSession(id)
	if errors.Is(err, db.ErrTerminalSessionNotFound) {
		return 0, 0, nil
	}
	if err != nil {
		return 0, 0, err
	}
	if !s.WorkbenchID.Valid || s.WorkbenchID.Int64 <= 0 {
		return 0, 0, nil
	}
	w, err := d.GetWorkbench(s.WorkbenchID.Int64)
	if errors.Is(err, db.ErrWorkbenchNotFound) {
		return 0, 0, nil
	} else if err != nil {
		return 0, 0, err
	}
	// The home folder stands in only for a workbench with no folder rows
	// at all; rows that are all removed leave no folder to run in.
	rows, err := d.WorkbenchFolders(ctx, w.ID, true)
	if err != nil {
		return 0, 0, err
	}
	folders := []string{w.FolderPath}
	if len(rows) > 0 {
		folders = folders[:0]
		for _, r := range rows {
			if !r.RemovedAt.Valid {
				folders = append(folders, r.FolderPath)
			}
		}
	}
	if cwd == "" {
		return 0, 0, nil
	}
	cwdKey, placeKey := folderKey(cwd), folderKey(devpack.BrowserPlace(cwd))
	for _, f := range folders {
		if pathWithin(cwdKey, folderKey(f)) || pathWithin(placeKey, folderKey(devpack.BrowserPlace(f))) {
			return id, w.ID, nil
		}
	}
	return 0, 0, nil
}

// folderKey is a path for a containment check: symlinks resolved, compared
// exactly. A path spelled in another case than the folder row is no match
// (fail closed), even on a case-insensitive volume.
func folderKey(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		p = r
	}
	return filepath.Clean(p)
}

// pathWithin reports whether p is root or lies under it.
func pathWithin(p, root string) bool {
	return p == root || strings.HasPrefix(p, strings.TrimSuffix(root, "/")+"/")
}
