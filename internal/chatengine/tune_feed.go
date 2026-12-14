package chatengine

// The Inbox Tune chat's feed (inbox redesign spec, "Phone Tune over the
// hub", ask #1997): an embedded chat the engine never runs — each turn is
// its own composed `ai query --persist` child — read in the chat_feed
// message shape, so the phone's chat views draw it. The hub's tune_feed
// record carries it.

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"time"

	"watchtower/internal/chatstore"
	"watchtower/internal/db"
)

// TuneProposal is one agent_actions row of a Tune chat: the phone's strip
// above the composer draws it with its Inbox approval card. MessageID is
// the reply of the turn that proposed it (0 = none).
type TuneProposal struct {
	ActionID  int64  `json:"action_id"`
	Tool      string `json:"tool"`
	Status    string `json:"status"`
	MessageID int64  `json:"message_id"`
	// Line is a goal chat row's outcome line ("Closed #12: worktree
	// removed"), which the phone's strip shows under a row the Inbox does
	// not hold; omitted for any other row.
	Line string `json:"line,omitempty"`
	// Previous is what an applied goal chat watchman_goal_set or
	// watchman_instruction_set replaced, as the Mac card's "Was:" row shows
	// it (clipped to maxResultValueBytes, a cut one ending "…"); omitted for
	// any other row and when nothing was replaced.
	Previous string `json:"previous,omitempty"`
}

// TuneFeed is a Tune chat read in one snapshot: its newest PageSize messages
// with every part (text, attachments, steps, sources, published links,
// error; a remember mark only from the recorded outcome, no knowledge mark,
// no approval part) and its newest maxProposals proposals, oldest first.
type TuneFeed struct {
	Feed      Feed
	Proposals []TuneProposal
}

// ReadTuneFeed reads composed conversation conv (an Inbox Tune or a Watchman
// chat: chatstore.ComposedContextTypes); maxProposals bounds the proposals.
// chatstore.ErrConversationGone when conv is gone or is any other chat.
func ReadTuneFeed(ctx context.Context, d *db.DB, conv int64, maxProposals int, now time.Time) (TuneFeed, error) {
	var out TuneFeed
	err := readTx(ctx, d, func(tx *sql.Tx) error {
		var meta FeedConversation
		var ok bool
		for _, contextType := range chatstore.ComposedContextTypes {
			var err error
			if meta, _, ok, err = chatFeedConversationTx(ctx, tx, conv, contextType, now); err != nil {
				return err
			}
			if ok {
				break
			}
		}
		if !ok {
			return chatstore.ErrConversationGone
		}
		path, more, err := tuneWindowTx(ctx, tx, conv)
		if err != nil {
			return err
		}
		msgs, err := chatFeedMessagesTx(ctx, tx, path, path.nodes)
		if err != nil {
			return err
		}
		outcomes, err := rememberOutcomesTx(ctx, tx, msgs)
		if err != nil {
			return err
		}
		for i := range msgs {
			if msgs[i].Role == "user" {
				msgs[i].recorded, msgs[i].remember = true, outcomes[msgs[i].ID]
			}
		}
		fillParts(msgs, meta, nil)
		out.Feed = Feed{Conversation: meta, Messages: msgs, HasMore: more,
			Artifacts: []FeedArtifact{}, Actions: []FeedAction{}}
		out.Proposals, err = tuneProposalsTx(ctx, tx, conv, maxProposals)
		return err
	})
	return out, err
}

// tuneWindowTx is a Tune chat's newest PageSize messages, oldest first, and
// whether older ones exist: a Tune chat is linear (each composed turn
// appends its rows, no branches), so only the newest PageSize+1 ids are
// read, never the whole tree.
func tuneWindowTx(ctx context.Context, tx *sql.Tx, conv int64) (chatBranch, bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id FROM chat_messages WHERE conversation_id = ? ORDER BY id DESC LIMIT ?`, conv, PageSize+1)
	if err != nil {
		return chatBranch{}, false, fmt.Errorf("reading a Tune chat's messages: %w", err)
	}
	defer func() { _ = rows.Close() }()
	b := chatBranch{siblings: map[int64]FeedSiblings{}}
	for rows.Next() {
		var n chatNode
		if err := rows.Scan(&n.id); err != nil {
			return chatBranch{}, false, fmt.Errorf("reading a Tune chat's messages: %w", err)
		}
		b.nodes = append(b.nodes, n)
		b.siblings[n.id] = FeedSiblings{Index: 1, Count: 1}
	}
	if err := rows.Err(); err != nil {
		return chatBranch{}, false, fmt.Errorf("reading a Tune chat's messages: %w", err)
	}
	more := len(b.nodes) > PageSize
	if more {
		b.nodes = b.nodes[:PageSize]
	}
	slices.Reverse(b.nodes)
	return b, more, nil
}

// rememberOutcomesTx is each owner message's recorded remember outcome
// (instruction_chat_outcomes), by message id; a message with a ledger line
// (instruction_chat_lines) and no outcome row reads as added: its turn
// stopped between the two writes.
func rememberOutcomesTx(ctx context.Context, tx *sql.Tx, msgs []FeedMessage) (map[int64]string, error) {
	out := map[int64]string{}
	var ids []int64
	for _, m := range msgs {
		if m.Role == "user" {
			ids = append(ids, m.ID)
		}
	}
	if len(ids) == 0 {
		return out, nil
	}
	in, args := inList(ids)
	//nolint:gosec // G202: in is "?,?,…" placeholders only
	rows, err := tx.QueryContext(ctx, `SELECT message_id, outcome FROM instruction_chat_outcomes WHERE message_id IN (`+in+`)
		UNION ALL
		SELECT message_id, 'added' FROM instruction_chat_lines WHERE message_id IN (`+in+`)
			AND message_id NOT IN (SELECT message_id FROM instruction_chat_outcomes)`, append(slices.Clone(args), args...)...)
	if err != nil {
		return nil, fmt.Errorf("reading remember outcomes: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id int64
		var outcome string
		if err := rows.Scan(&id, &outcome); err != nil {
			return nil, fmt.Errorf("reading remember outcomes: %w", err)
		}
		out[id] = outcome
	}
	return out, rows.Err()
}

// tuneProposalsTx is conv's newest limit agent_actions rows, oldest first,
// each with the reply of the turn that proposed it.
func tuneProposalsTx(ctx context.Context, tx *sql.Tx, conv int64, limit int) ([]TuneProposal, error) {
	rows, err := tx.QueryContext(ctx, `SELECT a.id, a.tool, a.status, a.surface, a.result_json,
		       COALESCE((SELECT MIN(m.id) FROM chat_messages m
		                 WHERE a.turn_id <> '' AND m.conversation_id = a.conversation_id AND m.turn_id = a.turn_id AND m.role = 'assistant'), 0)
		FROM agent_actions a
		WHERE a.conversation_id = ?
		ORDER BY a.id DESC
		LIMIT ?`, conv, limit)
	if err != nil {
		return nil, fmt.Errorf("reading Tune proposals: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []TuneProposal{}
	for rows.Next() {
		var p TuneProposal
		var surface, result string
		if err := rows.Scan(&p.ActionID, &p.Tool, &p.Status, &surface, &result, &p.MessageID); err != nil {
			return nil, fmt.Errorf("reading Tune proposals: %w", err)
		}
		if p.Status == "applied" {
			p.Line = ResultLine(p.Tool, surface, result)
			p.Previous = ResultPrevious(p.Tool, surface, result)
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading Tune proposals: %w", err)
	}
	slices.Reverse(out)
	return out, nil
}
