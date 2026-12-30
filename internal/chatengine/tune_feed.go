package chatengine

// The Inbox Tune chat's feed (inbox redesign spec, "Phone Tune over the
// hub", ask #1997): an embedded chat the engine never runs — each turn is
// its own composed `ai query --persist` child — read in the chat_feed
// message shape, so the phone's chat views draw it. The hub's tune_feed
// record carries it.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"watchtower/internal/chatstore"
	"watchtower/internal/db"
	"watchtower/internal/orchestrator"
	"watchtower/internal/wiretime"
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
	// Previous is what an applied goal chat write (previousTools) replaced,
	// as the Mac card's "Was:" row shows it (clipped to maxResultValueBytes, a cut one ending "…"); omitted for
	// any other row and when nothing was replaced.
	Previous string `json:"previous,omitempty"`
	// StateText is what became of the line an applied watchman_agent_line
	// queued (FeedAction.StateText); omitted for any other row and when the
	// message row is gone.
	StateText string `json:"state_text,omitempty"`
}

// TuneFeed is a Tune chat read in one snapshot: its newest PageSize messages
// with every part (text, attachments, steps, sources, published links,
// error; a remember mark only from the recorded outcome, no knowledge mark,
// no approval part) and its newest maxProposals proposals, oldest first.
type TuneFeed struct {
	Feed      Feed
	Proposals []TuneProposal
	// Branches says this tower handles the chat as a tree: tune_turn's
	// edit/regenerate modes and tune_branch_select (#3014 D6b). Only a
	// Watchman goal chat sets it. An older tower already sent siblings
	// {1,1} on every row, so siblings alone cannot tell the phone.
	Branches bool
	// Routing and Models are a Watchman goal chat's model pick and what it
	// may pick (#3014 D-M5): Routing is "auto" or "pinned" with the stored
	// provider and model (a stored provider no longer offered reads as auto,
	// as the turn runs it); Models are the registry's chat models whose
	// provider runs a child (providers.RunsChild). nil for any other chat.
	Routing *FeedRouting
	Models  []ChatModel
	// Notes are the ids of the shown rows that are Watchman notes — a
	// decision line or a goal report (db.NotWatchmanNoteSQL), no turn's
	// answer: the phone offers them no Regenerate or Retry, and a trailing
	// one does not hide Retry on the newest failed reply. Only a Watchman
	// goal chat sets it; nil when none is shown.
	Notes []int64
	// Taken are a Watchman goal chat's messages the Mac holds for their turn
	// or could not start, oldest first; read with the messages, so one that
	// starts is in exactly one of the two. nil for any other chat.
	Taken []TakenMessage
}

// TakenMessage is one message the Mac took from a phone and that is not in
// the chat yet: CreatedAt is when it was sent, StartedBy the phone that sent
// it, Error why it never will be ("" while it waits). Its text is never cut.
type TakenMessage struct {
	TurnID    string        `json:"turn_id"`
	Text      string        `json:"text"`
	CreatedAt wiretime.Time `json:"created_at"`
	StartedBy string        `json:"started_by"`
	Error     string        `json:"error"`
}

// ReadTuneFeed reads composed conversation conv (an Inbox Tune or a Watchman
// chat: chatstore.ComposedContextTypes); maxProposals bounds the proposals.
// chatstore.ErrConversationGone when conv is gone or is any other chat.
func ReadTuneFeed(ctx context.Context, d *db.DB, conv int64, maxProposals int, now time.Time) (TuneFeed, error) {
	var out TuneFeed
	err := readTx(ctx, d, func(tx *sql.Tx) error {
		var meta FeedConversation
		var ok bool
		var contextType string
		for _, contextType = range chatstore.ComposedContextTypes {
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
		window := tuneWindowTx
		if contextType == db.WatchmanGoalContextType {
			window, out.Branches = goalWindowTx, true
			out.Routing, out.Models = pickRouting(meta.Routing), PickableModels()
		}
		path, more, err := window(ctx, tx, conv)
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
		if out.Branches {
			if out.Notes, err = goalNotesTx(ctx, tx, conv, msgs); err != nil {
				return err
			}
			if err = goalTurnMarksTx(ctx, tx, conv, msgs); err != nil {
				return err
			}
			if out.Taken, err = takenMessagesTx(ctx, tx, conv); err != nil {
				return err
			}
		}
		out.Feed = Feed{Conversation: meta, Messages: msgs, HasMore: more,
			Artifacts: []FeedArtifact{}, Actions: []FeedAction{}}
		out.Proposals, err = tuneProposalsTx(ctx, tx, conv, maxProposals, now)
		return err
	})
	return out, err
}

// goalNotesTx are the ids among msgs of goal chat conv's Watchman notes
// (db.NotWatchmanNoteSQL), in msgs' order; nil when none. It reads only the
// shown window's rows (one page, PageSize at most).
func goalNotesTx(ctx context.Context, tx *sql.Tx, conv int64, msgs []FeedMessage) ([]int64, error) {
	if len(msgs) == 0 {
		return nil, nil
	}
	args := make([]any, 0, len(msgs)+1)
	args = append(args, conv)
	for _, m := range msgs {
		args = append(args, m.ID)
	}
	marks := strings.TrimSuffix(strings.Repeat("?,", len(msgs)), ",")
	//nolint:gosec // G202: NotWatchmanNoteSQL is a constant clause and marks only placeholders; every value is bound.
	rows, err := tx.QueryContext(ctx, `SELECT m.id FROM chat_messages m
		WHERE m.conversation_id = ? AND m.id IN (`+marks+`) AND NOT `+db.NotWatchmanNoteSQL, args...)
	if err != nil {
		return nil, fmt.Errorf("goal chat notes: %w", err)
	}
	defer rows.Close()
	notes := map[int64]bool{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("goal chat notes: %w", err)
		}
		notes[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("goal chat notes: %w", err)
	}
	var out []int64
	for _, m := range msgs {
		if notes[m.ID] {
			out = append(out, m.ID)
		}
	}
	return out, nil
}

// takenMessagesTx are goal chat conv's taken messages, never nil.
func takenMessagesTx(ctx context.Context, tx *sql.Tx, conv int64) ([]TakenMessage, error) {
	taken, err := db.TakenTurns(ctx, tx, conv)
	if err != nil {
		return nil, err
	}
	out := make([]TakenMessage, 0, len(taken))
	for _, t := range taken {
		out = append(out, TakenMessage{TurnID: t.TurnID, Text: t.Text, CreatedAt: wiretime.Time{Time: t.SentAt}, StartedBy: t.Device, Error: t.Error})
	}
	return out, nil
}

// goalTurnMarksTx sets ReadOnly and PickDropped on goal chat conv's owner
// messages among msgs, from the newest turn that answered each (a Regenerate
// is a turn of its own). A turn's age is judged as its MCP child judges it:
// at the time the turn was composed, and one with no readable time only reads.
func goalTurnMarksTx(ctx context.Context, tx *sql.Tx, conv int64, msgs []FeedMessage) error {
	byID := map[int64]*FeedMessage{}
	args := []any{conv}
	for i := range msgs {
		if msgs[i].Role == "user" {
			byID[msgs[i].ID] = &msgs[i]
			args = append(args, msgs[i].ID)
		}
	}
	if len(byID) == 0 {
		return nil
	}
	marks := strings.TrimSuffix(strings.Repeat("?,", len(byID)), ",")
	//nolint:gosec // G202: marks holds only placeholders; every value is bound.
	rows, err := tx.QueryContext(ctx, `SELECT owner_message_id, origin, sent_at, created_at, pick_dropped FROM orchestrator_turns
		WHERE conversation_id = ? AND owner_message_id IN (`+marks+`) ORDER BY rowid`, args...)
	if err != nil {
		return fmt.Errorf("goal chat turns: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var owner int64
		var origin, sentAt, composed string
		var dropped bool
		if err := rows.Scan(&owner, &origin, &sentAt, &composed, &dropped); err != nil {
			return fmt.Errorf("goal chat turns: %w", err)
		}
		m := byID[owner]
		m.PickDropped = dropped
		at, err := time.Parse(time.RFC3339, composed)
		m.ReadOnly = origin == orchestrator.OriginPhone && (err != nil || orchestrator.TurnOrigin(origin, sentAt, at) == orchestrator.OriginStale)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("goal chat turns: %w", err)
	}
	return nil
}

// pickRouting is a Watchman goal chat's pick as the next turn runs it
// (chatstore.ReadModelPick): pinned on an offered provider, else auto.
func pickRouting(stored FeedRouting) *FeedRouting {
	if stored.Provider == nil || !chatstore.OffersPick(*stored.Provider) {
		return &FeedRouting{Mode: "auto"}
	}
	return &FeedRouting{Mode: "pinned", Provider: stored.Provider, Model: stored.Model}
}

// PickableModels are the chat models a Watchman goal chat may pick: the
// registry's (RegistryChatModels, policy applied) whose provider runs a
// child, filtered on the capability, never a name (LLMTRANSPORT-01).
func PickableModels() []ChatModel {
	return slices.DeleteFunc(RegistryChatModels(), func(m ChatModel) bool { return !chatstore.OffersPick(m.Provider) })
}

// RunningReply is the id of the reply turn turnID of composed chat conv
// is writing, for the phone to mark live (#3014 F-485-1): turnID is the
// turn lock's holder (chatstore.TurnLockHolder), so a reply is named only
// when it provably belongs to the turn that holds the lock, on whichever
// branch. 0 when turnID is "" (no known holder), its reply is not written
// yet, or it has ended.
func RunningReply(ctx context.Context, d *db.DB, conv int64, turnID string) (int64, error) {
	if turnID == "" {
		return 0, nil
	}
	var id int64
	err := readTx(ctx, d, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, `SELECT m.id FROM chat_messages m
			WHERE m.conversation_id = ? AND m.turn_id = ? AND m.role = 'assistant' AND m.status = 'partial' AND `+db.NotWatchmanNoteSQL+`
			ORDER BY m.id DESC LIMIT 1`, conv, turnID).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			id = 0
			return nil
		}
		if err != nil {
			return fmt.Errorf("chatengine: reading chat %d's running reply: %w", conv, err)
		}
		return nil
	})
	return id, err
}

// tuneWindowTx is a Tune chat's newest PageSize messages, oldest first, and
// whether older ones exist (a Watchman goal chat reads goalWindowTx): an
// Inbox Tune chat is linear (each composed turn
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

// goalWindowTx is a Watchman goal chat's window (#3014 D6b): the newest
// PageSize messages of its effective path (db.ChatPathTx: the active branch,
// plus the unlinked tail an older binary appended), oldest first, each with
// its siblings — the children of its parent, a root's the chat's other
// roots. A tail row has none: it reads as chained, not as a branch.
func goalWindowTx(ctx context.Context, tx *sql.Tx, conv int64) (chatBranch, bool, error) {
	p, err := db.ChatPathTx(ctx, tx, conv, 0)
	if err != nil {
		return chatBranch{}, false, err
	}
	b := chatBranch{siblings: map[int64]FeedSiblings{}}
	if p.End == 0 {
		return b, false, nil
	}
	if b.nodes, err = goalPathNodesTx(ctx, tx, conv, p); err != nil {
		return chatBranch{}, false, err
	}
	more := len(b.nodes) > PageSize
	if more {
		b.nodes = b.nodes[:PageSize]
	}
	slices.Reverse(b.nodes)
	byParent, err := goalSiblingsTx(ctx, tx, conv, b.nodes, p)
	if err != nil {
		return chatBranch{}, false, err
	}
	for _, n := range b.nodes {
		sibs := []int64{n.id}
		switch {
		case n.parent.Valid:
			sibs = byParent[n.parent.Int64]
		case !p.Unlinked(n.id):
			sibs = byParent[0]
		}
		if !slices.Contains(sibs, n.id) {
			sibs = []int64{n.id}
		}
		sib := FeedSiblings{Index: slices.Index(sibs, n.id) + 1, Count: len(sibs)}
		if len(sibs) > 1 {
			sib.IDs = sibs
		}
		b.siblings[n.id] = sib
	}
	// A check-in's trigger row is the tower's own note: the phone never sees
	// it, and the page (more, the siblings) is the same with it counted.
	b.nodes = slices.DeleteFunc(b.nodes, func(n chatNode) bool { return n.hidden })
	return b, more, nil
}

// goalPathNodesTx reads the newest PageSize+1 rows of a Watchman goal
// chat's effective path p, newest first.
func goalPathNodesTx(ctx context.Context, tx *sql.Tx, conv int64, p db.ChatPath) ([]chatNode, error) {
	on, args := p.OnPathSQL()
	//nolint:gosec // G202: on is OnPathSQL's fixed condition with placeholders
	rows, err := tx.QueryContext(ctx, `SELECT m.id, m.parent_id, m.role = 'user' AND substr(COALESCE(m.client_key, ''), 1, ?) = ? FROM chat_messages m
		WHERE m.conversation_id = ? AND `+on+` ORDER BY m.id DESC LIMIT ?`,
		append(append([]any{len(db.CheckinTriggerKeyPrefix), db.CheckinTriggerKeyPrefix, conv}, args...), PageSize+1)...)
	if err != nil {
		return nil, fmt.Errorf("reading a Watchman chat's path: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var nodes []chatNode
	for rows.Next() {
		var n chatNode
		if err := rows.Scan(&n.id, &n.parent, &n.hidden); err != nil {
			return nil, fmt.Errorf("reading a Watchman chat's path: %w", err)
		}
		nodes = append(nodes, n)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading a Watchman chat's path: %w", err)
	}
	return nodes, nil
}

// goalSiblingsTx is the children of every parent the path nodes name, by
// parent id, in id order, in one read; key 0 holds the chat's roots outside
// p's unlinked tail, read only when a node on the path is such a root.
func goalSiblingsTx(ctx context.Context, tx *sql.Tx, conv int64, nodes []chatNode, p db.ChatPath) (map[int64][]int64, error) {
	var parents []int64
	roots := false
	for _, n := range nodes {
		switch {
		case n.parent.Valid:
			if !slices.Contains(parents, n.parent.Int64) {
				parents = append(parents, n.parent.Int64)
			}
		case !p.Unlinked(n.id):
			roots = true
		}
	}
	out := map[int64][]int64{}
	if len(parents) == 0 && !roots {
		return out, nil
	}
	q, args := goalSiblingsSQL(conv, parents, roots)
	rows, err := tx.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("reading a Watchman chat's branches: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id, parent int64
		if err := rows.Scan(&id, &parent); err != nil {
			return nil, fmt.Errorf("reading a Watchman chat's branches: %w", err)
		}
		if parent == 0 && p.Unlinked(id) {
			continue
		}
		out[parent] = append(out[parent], id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading a Watchman chat's branches: %w", err)
	}
	return out, nil
}

// goalSiblingsSQL is goalSiblingsTx's read: the parents' children through
// idx_chat_messages_parent (the unary + keeps the conversation index from
// driving it: with a plain conversation_id = ? SQLite walks the whole chat,
// TestGoalSiblingsSQL_UsesTheParentIndex), and with roots the chat's rows
// with no parent, through the conversation index, in one UNION ALL.
func goalSiblingsSQL(conv int64, parents []int64, roots bool) (string, []any) {
	var parts []string
	var args []any
	if len(parents) > 0 {
		in, ids := inList(parents)
		parts = append(parts, `SELECT id, parent_id FROM chat_messages WHERE parent_id IN (`+in+`) AND +conversation_id = ?`)
		args = append(ids, conv)
	}
	if roots {
		parts = append(parts, `SELECT id, 0 FROM chat_messages WHERE conversation_id = ? AND parent_id IS NULL`)
		args = append(args, conv)
	}
	return strings.Join(parts, " UNION ALL ") + " ORDER BY 1", args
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
func tuneProposalsTx(ctx context.Context, tx *sql.Tx, conv int64, limit int, now time.Time) ([]TuneProposal, error) {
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
	lines := map[int]int64{}
	for rows.Next() {
		var p TuneProposal
		var surface, result string
		if err := rows.Scan(&p.ActionID, &p.Tool, &p.Status, &surface, &result, &p.MessageID); err != nil {
			return nil, fmt.Errorf("reading Tune proposals: %w", err)
		}
		if p.Status == "applied" {
			p.Line = ResultLine(p.Tool, surface, result)
			p.Previous = ResultPrevious(p.Tool, surface, result)
			if id := lineMessageID(p.Tool, surface, p.Status, result); id != 0 {
				lines[len(out)] = id
			}
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading Tune proposals: %w", err)
	}
	states, err := readLinesTx(ctx, tx, lines)
	if err != nil {
		return nil, err
	}
	for i, id := range lines {
		if r, ok := states[id]; ok {
			out[i].StateText = r.text(now.Location())
		}
	}
	slices.Reverse(out)
	return out, nil
}
