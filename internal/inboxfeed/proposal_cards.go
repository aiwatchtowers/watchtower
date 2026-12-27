package inboxfeed

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/tower/api"
)

// ProposalCards are the native approval cards (a<id>, the Needs approval
// folder's) of the rows among ids that still wait on the owner (status
// pending, and a row the Needs approval folder shows: AwaitingOwnerClause),
// keyed by id; a row that is gone or decided has none. A chat
// that proposed them (the phone's Tune sheet and Watchman chat, #2985)
// carries them in its own record, so Approve and Decline work while the
// phone's Inbox record of the card has not come yet; the decision is the
// same inbox.act a<id> the Inbox card sends, pinned by the same args hash.
// The card is clipped as the hub's phone feed clips it (clipForPhone);
// its folder is 0 and its group empty: the chat draws it outside any
// folder. One read-only transaction.
func ProposalCards(ctx context.Context, d *db.DB, ids []int64, now time.Time) (map[int64]api.Card, error) {
	out := map[int64]api.Card{}
	if len(ids) == 0 {
		return out, nil
	}
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("inboxfeed: proposal cards: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	var rows []actionRow
	err = eachRow(ctx, tx, `SELECT id, tool, args_json, result_json, reason, status, error, context_type, context_id,
		created_at, external, surface FROM agent_actions WHERE status = 'pending' AND `+db.AwaitingOwnerClause()+` AND id IN (?`+strings.Repeat(",?", len(ids)-1)+`)
		ORDER BY id`, args, func(r *sql.Rows) error {
		var a actionRow
		if err := r.Scan(&a.ID, &a.Tool, &a.ArgsJSON, &a.ResultJSON, &a.Reason, &a.Status, &a.Error, &a.ContextType,
			&a.ContextID, &a.CreatedAt, &a.External, &a.Surface); err != nil {
			return err
		}
		rows = append(rows, a)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("inboxfeed: proposal cards: %w", err)
	}
	if len(rows) == 0 {
		return out, nil
	}
	s := &snapshot{now: now}
	if err := readApprovalExtras(ctx, tx, s); err != nil {
		return nil, err
	}
	for _, a := range rows {
		c := s.actionCard(a, 0)
		c.Waiting = 1
		clipForPhone(&c)
		out[a.ID] = c
	}
	return out, nil
}
