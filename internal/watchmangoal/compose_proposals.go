package watchmangoal

import (
	"cmp"
	"context"
	"database/sql"
	"slices"

	"watchtower/internal/chat"
	"watchtower/internal/db"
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
	Args      string `json:"args,omitempty"` // the stored JSON, cut
	Result    string `json:"result,omitempty"`
	Error     string `json:"error,omitempty"`
	CreatedAt string `json:"created_at"`
	DecidedAt string `json:"decided_at,omitempty"`
}

// latestProposals are conv's proposals, oldest first: the ones without an
// outcome before the decided ones, the newest of each, maxChatProposals
// together; notShown counts the rest. For a turn that leaves out local turns
// (chat.LeavesOutLocalTurns) they say no result or error, and no arguments the
// local model wrote: each may quote raw text of a source kept on this Mac.
// and is a constant "AND …" clause more ("" = none).
func latestProposals(ctx context.Context, tx *sql.Tx, conv int64, and string) (out []proposalData, notShown int, err error) {
	//nolint:gosec // G202: NotLocalChatReply and `and` are fixed clauses; the values are bound
	rows, err := tx.QueryContext(ctx, `SELECT id, tool, status, args_json, result_json, error, created_at, decided_at, COUNT(*) OVER (),
			EXISTS (SELECT 1 FROM chat_messages m WHERE m.conversation_id = a.conversation_id AND m.turn_id = a.turn_id
				AND m.role = 'assistant' AND `+db.NotLocalChatReply+`)
		FROM agent_actions a WHERE conversation_id = ? AND surface = ? `+and+`
		ORDER BY status IN ('pending', 'approved', 'executing') DESC, id DESC LIMIT ?`, conv, ChatSurface, maxChatProposals)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	statusOnly := chat.LeavesOutLocalTurns(conv)
	out = []proposalData{}
	total := 0
	for rows.Next() {
		var p proposalData
		var byCloud bool // a model elsewhere wrote the arguments itself
		if err := rows.Scan(&p.ID, &p.Tool, &p.Status, &p.Args, &p.Result, &p.Error, &p.CreatedAt, &p.DecidedAt, &total, &byCloud); err != nil {
			return nil, 0, err
		}
		if statusOnly {
			p.Result, p.Error = "", ""
			if !byCloud {
				p.Args = "" // left out of the prompt
			}
		}
		for _, s := range []*string{&p.Args, &p.Result, &p.Error} {
			*s = textutil.Truncate(*s, maxProposalRunes, "…")
		}
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b proposalData) int { return cmp.Compare(a.ID, b.ID) })
	return out, total - len(out), rows.Err()
}
