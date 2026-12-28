package sessionstart

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"syscall"

	"watchtower/internal/agentkind"
	"watchtower/internal/db"
	"watchtower/internal/harness"
)

// resumeDecision is what a reopen launches (conversationToResume): the
// conversation, "" for a fresh start, and what its row says of that once the
// run is up (sayHowItStarted).
type resumeDecision struct {
	conversation string
	speaker      harness.Harness // whose sentence it is; nil leaves the start notice as it is
	sentence     string          // "" takes an earlier launch's back
}

// conversationToResume is the conversation the reopen l of row resumes: l's
// own, or "" when the row starts fresh. Only an agent whose conversation is
// known by the row's stored transcript alone (harness.LookupStoredPath) is
// looked at. One whose transcript is gone is taken off the row first, so the
// new conversation's hook stores its own id. A look at the file that fails is
// no proof that it is gone.
//
// A row that another launch or a hook changed since keeps what it has. When it
// holds another conversation by now, or the same one with a transcript that
// may be there, this launch resumes that and says nothing of it (the session
// host keeps one run of the two). Else the other launch, whose generation is
// the row's, is the one that may forget the conversation, start the new one
// and say so: this one yields (ErrRelaunched). A row deleted meanwhile is
// db.ErrTerminalSessionNotFound. A wake, which was admitted for the
// conversation it read, is ErrWakeReplaced in each of these cases.
func (d Deps) conversationToResume(ctx context.Context, row int64, agent agentkind.Kind, l db.SessionLaunch, transcript string) (resumeDecision, error) {
	h, err := harness.Lookup(harness.ID(agent))
	if err != nil || !looksAtStoredPath(h) {
		return resumeDecision{conversation: l.Conversation}, nil //nolint:nilerr // launch refuses an unknown agent itself
	}
	if l.Conversation == "" {
		return resumeDecision{speaker: h, sentence: freshNotice(h, freshNoConversation)}, nil
	}
	if transcript != "" && !fileGone(transcript) {
		return resumeDecision{conversation: l.Conversation, speaker: h}, nil
	}
	cleared, err := d.DB.ClearSessionConversation(ctx, row, l)
	if err != nil {
		return resumeDecision{}, fmt.Errorf("opening session %d: %w", row, err)
	}
	if cleared {
		return resumeDecision{speaker: h, sentence: freshNotice(h, freshConversationGone)}, nil
	}
	if d.wake != nil {
		return resumeDecision{}, ErrWakeReplaced
	}
	var now, path string
	err = d.DB.QueryRowContext(ctx, `SELECT COALESCE(agent_session_id, ''), COALESCE(agent_transcript_path, '')
		FROM terminal_sessions WHERE id = ? AND `+db.NotDeletingSQL, row).Scan(&now, &path)
	if errors.Is(err, sql.ErrNoRows) {
		return resumeDecision{}, fmt.Errorf("session %d: %w", row, db.ErrTerminalSessionNotFound)
	}
	if err != nil {
		return resumeDecision{}, fmt.Errorf("opening session %d: %w", row, err)
	}
	moved := path != "" && path != transcript && !fileGone(path)
	if now == "" || now == l.Conversation && !moved {
		return resumeDecision{}, fmt.Errorf("session %d: %w", row, ErrRelaunched)
	}
	return resumeDecision{conversation: now}, nil
}

// sayHowItStarted puts what was decided into row's start notice, once the run
// of the launch gen is up: a launch that did not start says nothing. A row
// launched again since is left to that launch (recordHookNotice): also when the
// other open only found this run and launched none, since the row does not say
// which run it holds; the notice then stays as it was, as it does when this
// process ends before the write.
func (d Deps) sayHowItStarted(ctx context.Context, row, gen int64, r resumeDecision) {
	if r.speaker == nil {
		return
	}
	if err := d.recordHookNotice(context.WithoutCancel(ctx), row, gen, r.speaker, r.sentence); err != nil {
		log.Printf("sessionstart: session %d: the start notice was not recorded (%s)", row, errClass(err))
	}
}

func looksAtStoredPath(h harness.Harness) bool {
	p, ok := harness.As[harness.Presenter](h)
	if !ok {
		return false
	}
	s := p.Presentation().Session
	return s != nil && s.TranscriptLookup == harness.LookupStoredPath
}

// fileGone says that path is certainly not there.
func fileGone(path string) bool {
	_, err := os.Stat(path)
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}
