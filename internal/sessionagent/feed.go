package sessionagent

import (
	"context"
	"fmt"
	"slices"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/sessionfeed"
)

// ReadSession is the entries of `workbench session-feed --session S --json`
// read whole (no cursor), or with toolUseID set those of `--subagent T`: the
// one reader the CLI and the hub's session_chat slice share. The session's
// conversations come from its agent's adapter, under its home in e. A missing session wraps
// db.ErrTerminalSessionNotFound; a shell session is refused.
func ReadSession(ctx context.Context, d *db.DB, sessionID int64, toolUseID string, e harness.Env) ([]sessionfeed.Entry, error) {
	convs, lookup, err := feedOf(ctx, d, sessionID, e)
	if err != nil {
		return nil, err
	}
	if toolUseID != "" {
		res, _, err := sessionfeed.FindSubagentContext(ctx, convs, toolUseID)
		if err != nil {
			return nil, err
		}
		return res.Entries, nil
	}
	return readFeed(ctx, convs, lookup)
}

// feedOf is the conversations of session sessionID and the lookup of its
// workbench's asks (nil without a workbench).
func feedOf(ctx context.Context, d *db.DB, sessionID int64, e harness.Env) ([]sessionfeed.Conversation, sessionfeed.AskLookup, error) {
	sess, err := LoadSession(d, sessionID)
	if err != nil {
		return nil, nil, fmt.Errorf("session %d: %w", sessionID, err)
	}
	a, ok := Of(sess.Kind)
	if !ok {
		return nil, nil, fmt.Errorf("session %d is not an agent session", sessionID)
	}
	convs, err := a.Conversations(ctx, d, sessionID, sess.FolderPath, sess.TranscriptPath.String, e)
	if err != nil {
		return nil, nil, err
	}
	var lookup sessionfeed.AskLookup
	if sess.WorkbenchID.Valid {
		lookup = sessionfeed.AskLookupFor(d, sess.WorkbenchID.Int64)
	}
	return convs, lookup, nil
}

// readFeed is the entries of convs read whole.
func readFeed(ctx context.Context, convs []sessionfeed.Conversation, lookup sessionfeed.AskLookup) ([]sessionfeed.Entry, error) {
	feed, err := sessionfeed.BuildContext(ctx, convs, nil, lookup)
	if err != nil {
		return nil, err
	}
	return feed.Entries, nil
}

// DropSession tells the session's module that the reader of what ReadSession
// returned for the same arguments is done with it. A session that cannot be
// looked up drops every chat the modules hold: a read after that is complete
// all the same.
func DropSession(ctx context.Context, d *db.DB, sessionID int64, toolUseID string, e harness.Env) {
	convs, err := func() ([]sessionfeed.Conversation, error) {
		sess, err := LoadSession(d, sessionID)
		if err != nil {
			return nil, err
		}
		a, ok := Of(sess.Kind)
		if !ok {
			return nil, nil
		}
		return a.Conversations(ctx, d, sessionID, sess.FolderPath, sess.TranscriptPath.String, e)
	}()
	if err != nil {
		sessionfeed.DropAll()
		return
	}
	for _, c := range convs {
		c.Drop(toolUseID)
	}
}

// ReadSessionLive is sessionfeed.LiveOf over the session's newest main
// conversation, its conversations located as ReadSession locates them. A
// session no agent runs in, or one with no transcript yet, is nil, nil; a
// missing session wraps db.ErrTerminalSessionNotFound.
func ReadSessionLive(ctx context.Context, d *db.DB, sessionID int64, e harness.Env, now time.Time) (*sessionfeed.Live, error) {
	sess, err := LoadSession(d, sessionID)
	if err != nil {
		return nil, fmt.Errorf("session %d: %w", sessionID, err)
	}
	a, ok := Of(sess.Kind)
	if !ok {
		return nil, nil
	}
	// All, not only those with a transcript: until the current conversation
	// has one, an older one's activity is not what the agent does.
	convs, err := a.AllConversations(ctx, d, sessionID, sess.FolderPath, sess.TranscriptPath.String, e)
	if err != nil {
		return nil, fmt.Errorf("session %d conversations: %w", sessionID, err)
	}
	// The ledger is in order of first use, so after a resume of an older
	// conversation its last one is not the current one: the row's id names it
	// (cmd/watchman_progress.go picks it the same way).
	i := len(convs) - 1
	if sess.AgentSessionID.Valid {
		i = slices.IndexFunc(convs, func(c sessionfeed.Conversation) bool { return c.AgentSessionID == sess.AgentSessionID.String })
	}
	if i < 0 || convs[i].Path == "" {
		return nil, nil
	}
	live, err := sessionfeed.LiveOf(convs[i], false, now)
	if err != nil {
		return nil, fmt.Errorf("session %d live activity: %w", sessionID, err)
	}
	return live, nil
}

// LoadSession is terminal_sessions row id with its stored transcript path
// when the row's agent keeps the path its SessionStart reported
// (Adapter.StoresTranscriptPath): Codex's rows; a Claude row's readers find
// the transcript by id, and a shell has none. A missing row is
// db.ErrTerminalSessionNotFound.
func LoadSession(d *db.DB, id int64) (*db.TerminalSession, error) {
	s, err := d.GetTerminalSession(id)
	if err != nil {
		return nil, err
	}
	if a, ok := Of(s.Kind); ok && a.StoresTranscriptPath() {
		if s.TranscriptPath, err = d.TerminalTranscriptPath(id); err != nil {
			return nil, err
		}
	}
	return s, nil
}
