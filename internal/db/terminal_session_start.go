package db

import (
	"database/sql"
	"time"
)

// AgentStartTx is the writes of one agent session start on a row (its id,
// the run's mark, the transcript path), made inside one transaction
// (WithAgentStartTx): a start that fails part-way leaves the row as it was,
// never on the new id without its path or mark (#3436). Each method is the
// DB method of the same name, with the same guards and result.
type AgentStartTx struct{ tx txExecer }

// WithAgentStartTx runs fn in one write transaction and commits when fn
// returns nil; an error from fn, or from the commit, rolls every write
// back. fn must make only AgentStartTx's writes (the pool holds one
// connection, so a DB call inside fn waits on itself) and nothing slow: the
// transaction holds the write lock from its first statement.
func (db *DB) WithAgentStartTx(fn func(AgentStartTx) error) error {
	return db.WithTx(func(tx *sql.Tx) error { return fn(AgentStartTx{tx: tx}) })
}

// SwitchTerminalAgentSessionID is DB.SwitchTerminalAgentSessionID inside the transaction.
func (w AgentStartTx) SwitchTerminalAgentSessionID(id, workbenchID int64, sessionID string) (bool, error) {
	return switchAgentSessionIDOn(w.tx, id, workbenchID, sessionID)
}

// SetTerminalAgentSessionID is DB.SetTerminalAgentSessionID inside the transaction.
func (w AgentStartTx) SetTerminalAgentSessionID(id, workbenchID int64, sessionID, transcriptPath string) (bool, error) {
	return setAgentSessionIDOn(w.tx, id, workbenchID, sessionID, transcriptPath)
}

// SetTerminalTranscriptPath is DB.SetTerminalTranscriptPath inside the transaction.
func (w AgentStartTx) SetTerminalTranscriptPath(id, workbenchID int64, sessionID, path string) (bool, error) {
	return setTranscriptPathOn(w.tx, id, workbenchID, sessionID, path)
}

// MarkTerminalAgentRun is DB.MarkTerminalAgentRun inside the transaction.
func (w AgentStartTx) MarkTerminalAgentRun(id, workbenchID int64, sessionID string, at time.Time, cwd string) (bool, error) {
	return markAgentRunOn(w.tx, id, workbenchID, sessionID, at, cwd)
}
