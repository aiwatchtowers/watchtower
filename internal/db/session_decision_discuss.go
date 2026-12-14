package db

import (
	"database/sql"
	"fmt"
	"strconv"
	"strings"
)

// SessionDecisionDiscussContextType is the chat_conversations.context_type of
// a "Discuss" chat on one recorded session decision: its context_id is
// `<workbench id>:<decision id>`. Like an ask's "Not clear?" chat it stays on
// the decision's card, so it is never mined for knowledge, history or memory
// — except instruction suggestions, which read its owner turns
// (ListOwnerChatTurnsSince) — goes with its workbench, and follows it on a
// merge.
const SessionDecisionDiscussContextType = "session_decision_discuss"

// SessionDecisionDiscussContextID is the context id of the Discuss chat on a
// decision of a workbench.
func SessionDecisionDiscussContextID(workbenchID, decisionID int64) string {
	return strconv.FormatInt(workbenchID, 10) + ":" + strconv.FormatInt(decisionID, 10)
}

// SessionDecisionDiscussWorkbenchID is the workbench of a Discuss chat's
// context id; false for any other form. Both numbers must be canonical (no
// sign, no leading zero), as for AskExplainWorkbenchID: DeleteWorkbench and
// the merge match the `<workbench>:` prefix as FormatInt writes it.
func SessionDecisionDiscussWorkbenchID(contextID string) (int64, bool) {
	parts := strings.SplitN(contextID, ":", 3) // a 3rd part only marks the id as too long
	if len(parts) != 2 {
		return 0, false
	}
	id, ok := canonicalID(parts[0])
	if !ok {
		return 0, false
	}
	if _, ok := canonicalID(parts[1]); !ok {
		return 0, false
	}
	return id, true
}

// SessionDecisionDiscussDraftKeyPrefix is the start of every
// `chat_queued_drafts` surface key of workbench workbenchID's Discuss chats:
// `<context_type>.<context_id>.<conversation>` with context_id
// `<workbench>:<decision>`.
func SessionDecisionDiscussDraftKeyPrefix(workbenchID int64) string {
	return SessionDecisionDiscussContextType + "." + strconv.FormatInt(workbenchID, 10) + ":"
}

// deleteWorkbenchSessionDecisionDiscussChats drops a workbench's decision
// Discuss chats and their queued drafts, the prefix matched exactly so
// workbench 1 never takes 10's. The decisions go with the workbench.
func deleteWorkbenchSessionDecisionDiscussChats(tx *sql.Tx, workbenchID int64) error {
	prefix := strconv.FormatInt(workbenchID, 10) + ":"
	if _, err := tx.Exec(`DELETE FROM chat_conversations WHERE context_type = ?
		AND substr(context_id, 1, length(?)) = ?`, SessionDecisionDiscussContextType, prefix, prefix); err != nil {
		return fmt.Errorf("deleting workbench %d decision discuss chats: %w", workbenchID, err)
	}
	draftPrefix := SessionDecisionDiscussDraftKeyPrefix(workbenchID)
	if _, err := tx.Exec(`DELETE FROM chat_queued_drafts
		WHERE substr(surface_key, 1, length(?)) = ?`, draftPrefix, draftPrefix); err != nil {
		return fmt.Errorf("deleting workbench %d decision discuss drafts: %w", workbenchID, err)
	}
	return nil
}
