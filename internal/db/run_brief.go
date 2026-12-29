package db

import (
	"database/sql"
	"fmt"
	"slices"
	"strings"

	"watchtower/internal/agentkind"
)

// RunBriefClaim says which run of a session was handed the workbench's brief,
// for an agent whose hook does it (harness.BriefInjector): Given is
// "<run>/<conversation>", "" for none, and Owed holds the conversations that
// began in a run and have not had theirs, in the same form. It sits beside the
// run's mark, as agent_turns' brief and brief_owed, but is not told by it: a
// hook that resumes the conversation the row already has renews no mark, and
// cannot say a run of its own from the one before.
//
// Its writers are ClaimRunBrief and, for a debt, AgentStartTx.OweRunBrief. The
// writes that keep the mark for the same process keep it
// (SwitchTerminalAgentSessionID, MarkTerminalAgentRun,
// RecordTerminalAgentTurn); the ones that drop the mark drop it.
type RunBriefClaim struct {
	Given string
	Owed  []string
}

// runBriefExpr is the row's RunBriefClaim.Given; NULL for none.
const runBriefExpr = `CASE WHEN json_valid(agent_turns) THEN json_extract(agent_turns, '$.brief') END`

// agentTurnsObject is agent_turns, an empty object for none or a broken one.
const agentTurnsObject = `CASE WHEN json_valid(agent_turns) THEN agent_turns ELSE '{}' END`

// owedBriefsExpr is the JSON array of the row's Owed that stay when the claim
// ?1 of the run with the prefix ?5 is written: its own and other runs' go.
const owedBriefsExpr = `(SELECT json_group_array(value) FROM json_each(` + agentTurnsObject + `, '$.brief_owed')
	WHERE value <> ?1 AND substr(value, 1, length(?5)) = ?5)`

func runBriefClaim(run, sessionID string) string { return run + "/" + sessionID }

// Covers reports that run needs no brief at this event of conversation
// sessionID. A conversation that just began needs its own, at a later event
// too when it is still owed. An event of any other needs one when the run has
// had none; with run unknown ("") nobody can tell, and it gets none.
func (c RunBriefClaim) Covers(run, sessionID string, newConversation bool) bool {
	claim := runBriefClaim(run, sessionID)
	if newConversation {
		return c.Given == claim
	}
	return run == "" || strings.HasPrefix(c.Given, run+"/") && !slices.Contains(c.Owed, claim)
}

// RunBriefClaim reads row id's claim.
func (db *DB) RunBriefClaim(id int64) (RunBriefClaim, error) {
	var raw sql.NullString
	if err := db.QueryRow(`SELECT agent_turns FROM terminal_sessions WHERE id = ?`, id).Scan(&raw); err != nil {
		return RunBriefClaim{}, fmt.Errorf("reading the brief's claim of terminal session %d: %w", id, err)
	}
	doc, _ := decodeAgentTurns(raw)
	return RunBriefClaim{Given: doc.Brief, Owed: doc.BriefOwed}, nil
}

// ClaimRunBrief takes the brief of run for conversation sessionID, which
// workbench workbenchID's agent row id must hold. One statement checks and
// writes, so of two hooks of a run one gets true. false when the stored claim
// covers the event (Covers) or a guard held it back. It pays the
// conversation's debt.
func (db *DB) ClaimRunBrief(id, workbenchID int64, sessionID, run string, newConversation bool) (bool, error) {
	if sessionID == "" || run == "" && !newConversation {
		return false, nil
	}
	claim := runBriefClaim(run, sessionID)
	res, err := db.Exec(`UPDATE terminal_sessions
		SET agent_turns = json_patch(`+agentTurnsObject+`, json_object('brief', ?1, 'brief_owed', json(NULLIF(`+owedBriefsExpr+`, '[]'))))
		WHERE id = ?2 AND project_id = ?3 AND kind IN `+agentkind.SQLKinds()+` AND agent_session_id = ?4 AND `+NotDeletingSQL+`
		  AND CASE WHEN ?6 THEN `+runBriefExpr+` IS NOT ?1
		      ELSE substr(COALESCE(`+runBriefExpr+`, ''), 1, length(?5)) <> ?5
		        OR EXISTS (SELECT 1 FROM json_each(`+agentTurnsObject+`, '$.brief_owed') WHERE value = ?1) END`,
		claim, id, workbenchID, sessionID, run+"/", newConversation)
	if err != nil {
		return false, fmt.Errorf("claiming the brief of terminal session %d: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("claiming the brief of terminal session %d: %w", id, err)
	}
	return n > 0, nil
}
