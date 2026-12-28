package db

import (
	"fmt"
	"strings"

	"watchtower/internal/agentkind"
)

// RunBriefClaim says which run of a session was handed the workbench's brief,
// for an agent whose hook does it (harness.BriefInjector): "<run>/<conversation>",
// "" for none. It sits beside the run's mark, as agent_turns' brief, but is not
// told by it: a hook that resumes the conversation the row already has renews
// no mark, and cannot say a run of its own from the one before.
//
// Its one writer is ClaimRunBrief. The writes that keep the mark for the same
// process keep it (SwitchTerminalAgentSessionID, MarkTerminalAgentRun,
// RecordTerminalAgentTurn); the ones that drop the mark drop it.
type RunBriefClaim string

// runBriefExpr is the row's RunBriefClaim; NULL for none.
const runBriefExpr = `CASE WHEN json_valid(agent_turns) THEN json_extract(agent_turns, '$.brief') END`

func runBriefClaim(run, sessionID string) RunBriefClaim { return RunBriefClaim(run + "/" + sessionID) }

// Covers reports that run needs no brief at this event of conversation
// sessionID. A conversation that just began needs its own. An event of any
// other needs one when the run has had none; with run unknown ("") nobody can
// tell, and it gets none.
func (c RunBriefClaim) Covers(run, sessionID string, newConversation bool) bool {
	if newConversation {
		return c == runBriefClaim(run, sessionID)
	}
	return run == "" || strings.HasPrefix(string(c), run+"/")
}

// RunBriefClaim reads row id's claim.
func (db *DB) RunBriefClaim(id int64) (RunBriefClaim, error) {
	var c RunBriefClaim
	err := db.QueryRow(`SELECT COALESCE(`+runBriefExpr+`, '') FROM terminal_sessions WHERE id = ?`, id).Scan(&c)
	if err != nil {
		return "", fmt.Errorf("reading the brief's claim of terminal session %d: %w", id, err)
	}
	return c, nil
}

// ClaimRunBrief takes the brief of run for conversation sessionID, which
// workbench workbenchID's agent row id must hold. One statement checks and
// writes, so of two hooks of a run one gets true. false when the stored claim
// covers the event (Covers) or a guard held it back.
func (db *DB) ClaimRunBrief(id, workbenchID int64, sessionID, run string, newConversation bool) (bool, error) {
	if sessionID == "" || run == "" && !newConversation {
		return false, nil
	}
	claim := string(runBriefClaim(run, sessionID))
	res, err := db.Exec(`UPDATE terminal_sessions
		SET agent_turns = json_set(CASE WHEN json_valid(agent_turns) THEN agent_turns ELSE '{}' END, '$.brief', ?1)
		WHERE id = ?2 AND project_id = ?3 AND kind IN `+agentkind.SQLKinds()+` AND agent_session_id = ?4 AND `+NotDeletingSQL+`
		  AND CASE WHEN ?5 THEN `+runBriefExpr+` IS NOT ?1
		      ELSE substr(COALESCE(`+runBriefExpr+`, ''), 1, length(?6)) <> ?6 END`,
		claim, id, workbenchID, sessionID, newConversation, run+"/")
	if err != nil {
		return false, fmt.Errorf("claiming the brief of terminal session %d: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("claiming the brief of terminal session %d: %w", id, err)
	}
	return n > 0, nil
}
