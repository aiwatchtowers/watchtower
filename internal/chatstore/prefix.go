package chatstore

import (
	"watchtower/internal/ideas"
	"watchtower/internal/instructions"
)

// Remember outcomes beyond db.RememberOutcome's (added, already_present,
// too_long): the parse found the prefix
// with nothing after it, or the line is not the owner's own words in a Live
// Slack conversation (LIVE-01), as `instructions remember` reports them.
const (
	RememberEmpty        = "empty"
	RememberNotOwnerText = "not_owner_text"
	// RememberFailed: the line could not be stored (a database error); a
	// composed Tune turn records it (instruction_chat_outcomes), best effort.
	RememberFailed = "failed"
)

// runPrefixes is the Mac's onOwnerMessageStored for a new owner row
// (RememberCenter + ChatKnowledgeCenter, main chat: knowledge saves): a
// remember prefix runs the code `instructions remember` runs, a knowledge
// prefix writes a chat-born idea. In-process, after the start commit; a
// failure never undoes the turn, it lands in st.PrefixErr.
func (s *Store) runPrefixes(st *Started, text string) {
	if line, ok := instructions.ParseRemember(text); ok {
		st.RememberOutcome, _, st.PrefixErr = s.remember(line, st.ConversationID, st.UserMessageID)
	}
	if kind, body, ok := ideas.ParseKnowledgePrefix(text); ok && body != "" {
		id, _, err := s.db.SaveChatIdea(kind, body, st.ConversationID, st.UserMessageID, s.writer)
		st.IdeaID = id
		if st.PrefixErr == nil {
			st.PrefixErr = err
		}
	}
}

// RememberOwnerLine is runPrefixes' remember half alone, for an owner row
// an embedded turn wrote (a composed Tune turn, `ai query --compose`): when
// text carries the remember prefix, the line runs the code `instructions
// remember` runs. ok is false without the prefix. lineID is the ledger row
// of an added line, 0 otherwise. No knowledge prefix: the Tune chat saves
// none.
func (s *Store) RememberOwnerLine(conv, messageID int64, text string) (outcome string, lineID int64, ok bool, err error) {
	line, ok := instructions.ParseRemember(text)
	if !ok {
		return "", 0, false, nil
	}
	outcome, lineID, err = s.remember(line, conv, messageID)
	return outcome, lineID, true, err
}

func (s *Store) remember(line string, conv, messageID int64) (string, int64, error) {
	if line == "" {
		return RememberEmpty, 0, nil
	}
	own, err := s.db.LiveSlackOwnerLineOK(conv, messageID, line)
	if err != nil {
		return "", 0, err
	}
	if !own {
		return RememberNotOwnerText, 0, nil
	}
	row, outcome, err := s.db.RememberChatLine(line, conv, messageID, s.now(), instructions.MaxRunes)
	if err != nil {
		return "", 0, err
	}
	return string(outcome), row.ID, nil
}
