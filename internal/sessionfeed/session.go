package sessionfeed

import (
	"context"

	"watchtower/internal/agentfiles"
	"watchtower/internal/db"
)

// Dirs are where the agents keep their transcripts: Claude Code's projects
// directory (~/.claude/projects) and the Codex home.
type Dirs struct{ ClaudeProjects, CodexHome string }

// SessionConversations lists the conversations of terminal session id in
// ledger order whose transcripts exist. codex reads Codex rollouts, with
// storedPath the transcript path its hook reported; otherwise Claude Code
// transcripts are searched under folder and its git worktrees.
func SessionConversations(ctx context.Context, d *db.DB, id int64, codex bool, folder, storedPath string, dirs Dirs) ([]Conversation, error) {
	return sessionConversations(ctx, d, id, codex, folder, storedPath, dirs, false)
}

// SessionConversationsAll is SessionConversations that keeps every ledger id:
// one whose transcript is not found comes back with an empty Path, so a
// caller can name what it could not read (record_decision's quote check).
func SessionConversationsAll(ctx context.Context, d *db.DB, id int64, codex bool, folder, storedPath string, dirs Dirs) ([]Conversation, error) {
	return sessionConversations(ctx, d, id, codex, folder, storedPath, dirs, true)
}

func sessionConversations(ctx context.Context, d *db.DB, id int64, codex bool, folder, storedPath string, dirs Dirs, keepUnresolved bool) ([]Conversation, error) {
	ledger, err := d.ListTerminalAgentSessions(id)
	if err != nil {
		return nil, err
	}
	var locate func(agentSessionID string) (string, bool)
	if codex {
		locate = func(agentSessionID string) (string, bool) {
			return LocateCodex(dirs.CodexHome, agentSessionID, storedPath)
		}
	} else {
		roots := append([]string{folder}, agentfiles.WorktreeRoots(ctx, folder)...)
		ids := make([]string, 0, len(ledger))
		for _, l := range ledger {
			ids = append(ids, l.AgentSessionID)
		}
		located := LocateAll(dirs.ClaudeProjects, roots, ids)
		locate = func(agentSessionID string) (string, bool) {
			p, ok := located[agentSessionID]
			return p, ok
		}
	}
	var convs []Conversation
	for _, l := range ledger {
		p, ok := locate(l.AgentSessionID)
		if ok || keepUnresolved {
			convs = append(convs, Conversation{AgentSessionID: l.AgentSessionID, Path: p, Codex: codex})
		}
	}
	return convs, nil
}
