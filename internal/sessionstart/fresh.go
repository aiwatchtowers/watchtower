package sessionstart

import (
	"context"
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

// conversationToResume is the conversation the reopen l of row resumes: l's
// own, or "" when the row starts fresh. Only an agent whose conversation is
// known by the row's stored transcript alone (harness.LookupStoredPath) is
// looked at. One whose transcript is gone is taken off the row first, so the
// new conversation's hook stores its own id; the start notice says why the
// session is empty until a later launch resumes. A look at the file that
// fails is no proof that it is gone.
//
// A row launched again meanwhile, or moved to another conversation, keeps
// what it has: this launch starts fresh all the same, and the session host
// keeps one run of the two.
func (d Deps) conversationToResume(ctx context.Context, row int64, agent agentkind.Kind, l db.SessionLaunch, transcript string) (string, error) {
	h, err := harness.Lookup(harness.ID(agent))
	if err != nil || !looksAtStoredPath(h) {
		return l.Conversation, nil //nolint:nilerr // launch refuses an unknown agent itself
	}
	sentence, conversation := "", l.Conversation
	switch {
	case l.Conversation == "":
		sentence = freshNotice(h, freshNoConversation)
	case transcript == "" || fileGone(transcript):
		if _, err := d.DB.ClearSessionConversation(ctx, row, l); err != nil {
			return "", fmt.Errorf("opening session %d: %w", row, err)
		}
		sentence, conversation = freshNotice(h, freshConversationGone), ""
	}
	if err := d.recordHookNotice(context.WithoutCancel(ctx), row, h, sentence); err != nil {
		log.Printf("sessionstart: session %d: the start notice was not recorded (%s)", row, errClass(err))
	}
	return conversation, nil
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
