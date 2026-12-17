package journal

import (
	"context"
	"database/sql"
	"fmt"
)

// rowQuerier is the one read AgentActionKeptLocal makes (*sql.DB, *sql.Tx,
// *db.DB).
type rowQuerier interface {
	QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row
}

// AgentActionKeptLocal reports whether agent_actions row id is one the
// journal never ships: its row is outside the table's Where (Tables), the
// condition the capture triggers ship a change under, so no peer holds it
// and only this host ever writes it — a chat proposal (conversation_id
// set), a workbench or project proposal, a workbench recipe's proposal. The
// always-on hub's writer-lease fence leaves such a row's owner decisions
// (approve, reject, retry, dismiss, the run's claim) to this host whatever
// the lease (owner ask #2728). False for a missing row and for one that
// ships. A Where that evaluates to NULL ships nothing, so it counts as
// kept local here too.
func AgentActionKeptLocal(ctx context.Context, q rowQuerier, id int64) (bool, error) {
	query := fmt.Sprintf("SELECT EXISTS (SELECT 1 FROM agent_actions WHERE id = ? AND COALESCE((%s), 0) = 0)",
		Tables["agent_actions"].Where)
	var local bool
	if err := q.QueryRowContext(ctx, query, id).Scan(&local); err != nil {
		return false, fmt.Errorf("journal: reading whether action %d ships: %w", id, err)
	}
	return local, nil
}
