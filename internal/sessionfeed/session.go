package sessionfeed

import (
	"context"
	"path/filepath"

	"watchtower/internal/agentfiles"
	"watchtower/internal/db"
	"watchtower/internal/harness"
)

// SessionConversations lists the conversations of terminal session id in
// ledger order whose transcripts exist. h is the session's harness and dir
// its transcript root (the module's Feed.TranscriptDir). Claude Code's
// transcripts are searched under dir/projects for folder and its git
// worktrees; any other harness's rollouts are located with its module's
// dialect, storedPath being the transcript path its hook reported.
func SessionConversations(ctx context.Context, d *db.DB, id int64, h harness.ID, folder, storedPath, dir string) ([]Conversation, error) {
	return sessionConversations(ctx, d, id, h, folder, storedPath, dir, false)
}

// SessionConversationsAll is SessionConversations that keeps every ledger id:
// one whose transcript is not found comes back with an empty Path, so a
// caller can name what it could not read (record_decision's quote check).
func SessionConversationsAll(ctx context.Context, d *db.DB, id int64, h harness.ID, folder, storedPath, dir string) ([]Conversation, error) {
	return sessionConversations(ctx, d, id, h, folder, storedPath, dir, true)
}

func sessionConversations(ctx context.Context, d *db.DB, id int64, h harness.ID, folder, storedPath, dir string, keepUnresolved bool) ([]Conversation, error) {
	ledger, err := d.ListTerminalAgentSessions(id)
	if err != nil {
		return nil, err
	}
	var locate func(agentSessionID string) (string, bool)
	if c := (Conversation{Harness: h}); c.Rollout() {
		locate = func(agentSessionID string) (string, bool) {
			return locateRollout(h, dir, agentSessionID, storedPath)
		}
	} else {
		roots := append([]string{folder}, agentfiles.WorktreeRoots(ctx, folder)...)
		ids := make([]string, 0, len(ledger))
		for _, l := range ledger {
			ids = append(ids, l.AgentSessionID)
		}
		located := LocateAll(filepath.Join(dir, "projects"), roots, ids)
		locate = func(agentSessionID string) (string, bool) {
			p, ok := located[agentSessionID]
			return p, ok
		}
	}
	var convs []Conversation
	for _, l := range ledger {
		p, ok := locate(l.AgentSessionID)
		if ok || keepUnresolved {
			convs = append(convs, Conversation{AgentSessionID: l.AgentSessionID, Path: p, Harness: h})
		}
	}
	return convs, nil
}
