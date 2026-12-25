package agentlogdb

import (
	"database/sql"
	"errors"
	"fmt"
	"math"
	"time"
)

// PriceReported is the price_version of an api_call whose cost the agent
// itself reported: newer than every price table, so RepriceAgentLogEvents
// never replaces it.
const PriceReported = math.MaxInt32

// cursorStampLayout is fixed-width UTC: string order is time order.
const cursorStampLayout = "2006-01-02T15:04:05.000Z"

// CursorStamp is at the way agent_log_cursors stores it.
func CursorStamp(at time.Time) string { return at.UTC().Format(cursorStampLayout) }

// ParseCursorStamp reads a stored stamp; zero when s is none.
func ParseCursorStamp(s string) time.Time {
	at, err := time.Parse(cursorStampLayout, s)
	if err != nil {
		return time.Time{}
	}
	return at
}

// AgentLogCursor is one agent_log_cursors row (migration 00007).
type AgentLogCursor struct {
	Agent, SessionID, Folder      string
	LastMessageID                 string
	ImportedAt, IdleAt, WaitingAt string // CursorStamp; "" = never
	// Revision counts the row's writes; 0 is a conversation with no row yet.
	Revision int64
}

// AgentLogCursors is every cursor of agent that a scan of folder keeps, by
// conversation id.
func (d *DB) AgentLogCursors(agent, folder string) (map[string]AgentLogCursor, error) {
	out := map[string]AgentLogCursor{}
	err := d.agentLogRows(`SELECT agent, session_id, folder_path, last_message_id, imported_at, idle_at, waiting_at, revision
		FROM agent_log_cursors WHERE agent = ? AND folder_path = ?`, []any{agent, folder}, func(r *sql.Rows) error {
		var c AgentLogCursor
		if err := r.Scan(&c.Agent, &c.SessionID, &c.Folder, &c.LastMessageID, &c.ImportedAt, &c.IdleAt, &c.WaitingAt, &c.Revision); err != nil {
			return err
		}
		out[c.SessionID] = c
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("listing agent log cursors: %w", err)
	}
	return out, nil
}

// ApplyPulledBatch writes b's rows (its File and ExpectOffset are not used)
// and moves one conversation's cursor from old to next in the same short
// transaction. The move is a compare-and-set on the revision, which every
// write of the row raises: when another writer touched the cursor since old
// was read, nothing is written and applied is false. The new row's revision
// is old's plus one, whatever next says. The zero old is a conversation with
// no cursor yet.
func (d *DB) ApplyPulledBatch(b AgentLogBatch, old, next AgentLogCursor) (applied bool, err error) {
	err = d.withTx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`INSERT INTO agent_log_cursors (agent, session_id, folder_path, last_message_id, imported_at, idle_at, waiting_at, revision)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(agent, session_id, folder_path) DO UPDATE SET last_message_id = excluded.last_message_id,
			  imported_at = excluded.imported_at, idle_at = excluded.idle_at, waiting_at = excluded.waiting_at,
			  revision = excluded.revision
			WHERE revision = ?`,
			next.Agent, next.SessionID, next.Folder, next.LastMessageID, next.ImportedAt, next.IdleAt, next.WaitingAt,
			old.Revision+1, old.Revision)
		if err != nil {
			return fmt.Errorf("moving agent log cursor: %w", err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return errCASLost
		}
		return applyBatchRows(tx, b)
	})
	if errors.Is(err, errCASLost) {
		return false, nil
	}
	return err == nil, err
}

// TouchAgentLogCursor records an attempt that failed: imported_at moves, so
// the conversation stays to be read, after the ones tried less recently, and
// waiting_at is cleared, so the next scan does try it.
func (d *DB) TouchAgentLogCursor(agent, sessionID, folder, at string) error {
	if _, err := d.Exec(`INSERT INTO agent_log_cursors
		(agent, session_id, folder_path, last_message_id, imported_at, idle_at, waiting_at, revision)
		VALUES (?, ?, ?, '', ?, '', '', 1) ON CONFLICT(agent, session_id, folder_path) DO UPDATE SET
		  imported_at = excluded.imported_at, waiting_at = '', revision = revision + 1`,
		agent, sessionID, folder, at); err != nil {
		return fmt.Errorf("recording an agent log attempt: %w", err)
	}
	return nil
}
