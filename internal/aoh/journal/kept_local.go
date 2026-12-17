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
// journal never ships, so no peer holds it and only this host ever writes
// it — a chat proposal (conversation_id set), a workbench or project
// proposal, a workbench recipe's proposal. The always-on hub's writer-lease
// fence leaves such a row's owner decisions (approve, reject, retry,
// dismiss, the run's claim) to this host whatever the lease (owner ask
// #2728). It reads agentActionKeptLocalWhere (tables.go), a positive
// predicate over the row's own columns and an existing parent, not the
// negation of the table's Where: a personal recipe's proposal whose run or
// output was deleted since it shipped stays fenced. False for a missing row,
// a row a peer wrote and one that ships.
func AgentActionKeptLocal(ctx context.Context, q rowQuerier, id int64) (bool, error) {
	query := "SELECT EXISTS (SELECT 1 FROM agent_actions WHERE id = ? AND " + agentActionKeptLocalWhere + ")"
	var local bool
	if err := q.QueryRowContext(ctx, query, id).Scan(&local); err != nil {
		return false, fmt.Errorf("journal: reading whether action %d ships: %w", id, err)
	}
	return local, nil
}
