package watchmangoal

import (
	"cmp"
	"context"
	"database/sql"
	"slices"

	"watchtower/internal/textutil"
)

const (
	// maxChatProposals is how many earlier proposals a turn reads.
	maxChatProposals = 10
	// maxProposalRunes caps each of a proposal's args, result and error.
	maxProposalRunes = 600
)

type proposalData struct {
	ID        int64  `json:"action_id"`
	Tool      string `json:"tool"`
	Status    string `json:"status"`
	Args      string `json:"args"` // the stored JSON, cut
	Result    string `json:"result,omitempty"`
	Error     string `json:"error,omitempty"`
	CreatedAt string `json:"created_at"`
	DecidedAt string `json:"decided_at,omitempty"`
}

// latestProposals are conv's proposals, oldest first: the ones without an
// outcome before the decided ones, the newest of each, maxChatProposals
// together; notShown counts the rest.
func latestProposals(ctx context.Context, tx *sql.Tx, conv int64) (out []proposalData, notShown int, err error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, tool, status, args_json, result_json, error, created_at, decided_at, COUNT(*) OVER ()
		FROM agent_actions WHERE conversation_id = ? AND surface = ?
		ORDER BY status IN ('pending', 'approved', 'executing') DESC, id DESC LIMIT ?`, conv, ChatSurface, maxChatProposals)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out = []proposalData{}
	total := 0
	for rows.Next() {
		var p proposalData
		if err := rows.Scan(&p.ID, &p.Tool, &p.Status, &p.Args, &p.Result, &p.Error, &p.CreatedAt, &p.DecidedAt, &total); err != nil {
			return nil, 0, err
		}
		for _, s := range []*string{&p.Args, &p.Result, &p.Error} {
			*s = textutil.Truncate(*s, maxProposalRunes, "…")
		}
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b proposalData) int { return cmp.Compare(a.ID, b.ID) })
	return out, total - len(out), rows.Err()
}
