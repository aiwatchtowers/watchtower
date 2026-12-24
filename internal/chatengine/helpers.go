package chatengine

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"slices"
	"time"

	"watchtower/internal/chat"
	"watchtower/internal/chatstore"
	"watchtower/internal/db"
	"watchtower/internal/wiretime"
)

const (
	// maxFeedHelpers is how many helpers a message lists; helpers_more
	// counts the rest.
	maxFeedHelpers = 50
	// helperPageSize is how many events one chat_helper answer holds.
	helperPageSize = 200
)

// FeedHelper is one helper (a short sub-agent) of an answer. Its description,
// action and error are the model's words: shown, never acted on.
type FeedHelper struct {
	ID int64 `json:"id"`
	// ToolID is the call id of the answer's Agent step that started it.
	ToolID string `json:"tool_id"`
	// Step is the place of that step in the message's steps, from 0: the
	// client opens the helper from it. Nil when the message does not hold it.
	Step        *int           `json:"step,omitempty"`
	Type        string         `json:"type"`
	Description string         `json:"description"`
	Status      string         `json:"status"` // running, done, failed or stopped
	StartedAt   wiretime.Time  `json:"started_at"`
	EndedAt     *wiretime.Time `json:"ended_at,omitempty"`
	// Action is the label of the step it is at; "" between steps.
	Action string `json:"action,omitempty"`
	// Steps counts the stored steps, not those past the helper's limit.
	Steps int `json:"steps"`
	// Rev changes whenever chat_helper would answer something new.
	Rev   string `json:"rev"`
	Error string `json:"error,omitempty"`
}

// HelperPage is chat_helper's answer: the helper as it is now and a page of
// its events.
type HelperPage struct {
	Task    string        `json:"task"`
	Status  string        `json:"status"`
	Result  string        `json:"result,omitempty"`
	Error   string        `json:"error,omitempty"`
	Dropped int           `json:"dropped,omitempty"` // events past the helper's limit
	Events  []HelperEvent `json:"events"`
	// NextSeq is the after_seq of the next page.
	NextSeq int64 `json:"next_seq"`
	HasMore bool  `json:"has_more"`
}

// HelperEvent is one text or tool step of a helper. A step with no ended_at
// is open; in a helper that has ended it never finished (see helperEnded). A
// step that has ended can still get its name or its result (see opHelper).
type HelperEvent struct {
	Seq       int64           `json:"seq"`
	Kind      string          `json:"kind"` // text or tool
	Text      string          `json:"text,omitempty"`
	Name      string          `json:"name,omitempty"`
	Args      json.RawMessage `json:"args,omitempty"`
	OK        *bool           `json:"ok,omitempty"`
	Waiting   bool            `json:"waiting,omitempty"`
	Summary   string          `json:"summary,omitempty"`
	Sources   []chat.Source   `json:"sources,omitempty"`
	StartedAt wiretime.Time   `json:"started_at"`
	EndedAt   *wiretime.Time  `json:"ended_at,omitempty"`
}

// helperEnded: a helper stored as running has ended all the same when its
// turn holds no live lease (the write that closes it failed, or the host went
// away and no sweep has run). It is shown as the sweep would store it. Its
// open steps keep no end: the lease may come back (a Mac that slept), and
// they end then.
func helperEnded(status string, live bool) bool { return status == "running" && !live }

// chatFeedHelpersTx puts the helpers of msgs on them, and the helpers'
// sources for BuildParts. liveTurn is the turn of the conversation's live
// lease, "" with none. Read apart from chatFeedMessagesTx: an Inbox Tune chat
// shares that one and has no helpers.
func chatFeedHelpersTx(ctx context.Context, tx *sql.Tx, msgs []FeedMessage, liveTurn string) error {
	byID := map[int64]*FeedMessage{}
	ids := []int64{}
	for i := range msgs {
		if msgs[i].Role == "assistant" {
			byID[msgs[i].ID] = &msgs[i]
			ids = append(ids, msgs[i].ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	in, args := inList(ids)
	extra, err := chatFeedHelperRowsTx(ctx, tx, in, args, byID, liveTurn)
	if err != nil {
		return err
	}
	if err := chatFeedHelperSourcesTx(ctx, tx, in, args, byID); err != nil {
		return err
	}
	for id, sources := range extra {
		byID[id].helperSources = append(byID[id].helperSources, sources...)
	}
	linkHelperSteps(msgs)
	return nil
}

// linkHelperSteps sets each helper's Step by the call id, after the live
// steps are in: an Agent call the owner denied is a step with no helper, so
// the order alone does not tell.
func linkHelperSteps(msgs []FeedMessage) {
	for i := range msgs {
		for h := range msgs[i].Helpers {
			helper := &msgs[i].Helpers[h]
			at := slices.IndexFunc(msgs[i].Steps, func(s FeedStep) bool { return s.toolID != "" && s.toolID == helper.ToolID })
			if at >= 0 {
				helper.Step = &at
			}
		}
	}
}

// chatFeedHelperRowsTx reads the helpers and returns, by message, the sources
// of their steps past the limit.
func chatFeedHelperRowsTx(ctx context.Context, tx *sql.Tx, in string, args []any, byID map[int64]*FeedMessage, liveTurn string) (map[int64][]chat.Source, error) {
	//nolint:gosec // G202: in is "?,?,…" placeholders only
	rows, err := tx.QueryContext(ctx, `SELECT h.message_id, h.id, h.tool_id, h.type, h.description, h.status, h.error, h.dropped, h.task, h.result <> '',
			h.extra_sources_json, h.started_at, h.ended_at, COALESCE(MAX(e.seq), -1),
			COUNT(CASE WHEN e.kind = 'tool' THEN 1 END), COUNT(CASE WHEN e.kind = 'tool' THEN e.ended_at END),
			COUNT(CASE WHEN e.kind = 'tool' AND e.name <> '' THEN 1 END), COUNT(CASE WHEN e.kind = 'tool' THEN e.ok END),
			COUNT(CASE WHEN e.waiting <> 0 THEN 1 END), COALESCE(MAX(COALESCE(e.ended_at, e.started_at)), h.started_at),
			COALESCE((SELECT COALESCE(NULLIF(o.summary, ''), o.name) FROM chat_turn_helper_events o
				WHERE o.helper_id = h.id AND o.kind = 'tool' AND o.ended_at IS NULL ORDER BY o.seq DESC LIMIT 1), '')
		FROM chat_turn_helpers h LEFT JOIN chat_turn_helper_events e ON e.helper_id = h.id
		WHERE h.message_id IN (`+in+`) GROUP BY h.id ORDER BY h.message_id, h.seq, h.id`, args...)
	if err != nil {
		return nil, fmt.Errorf("reading the helpers: %w", err)
	}
	defer func() { _ = rows.Close() }()
	extra := map[int64][]chat.Source{}
	for rows.Next() {
		var h FeedHelper
		var msg, lastSeq int64
		var dropped, ended, named, results, waiting int
		var hasResult bool
		var started, lastAt float64
		var endedAt sql.NullFloat64
		var task, sources string
		if err := rows.Scan(&msg, &h.ID, &h.ToolID, &h.Type, &h.Description, &h.Status, &h.Error, &dropped, &task, &hasResult, &sources,
			&started, &endedAt, &lastSeq, &h.Steps, &ended, &named, &results, &waiting, &lastAt, &h.Action); err != nil {
			return nil, fmt.Errorf("reading the helpers: %w", err)
		}
		m := byID[msg]
		if m == nil {
			continue
		}
		if list := storedSources(sources); len(list) > 0 {
			extra[msg] = append(extra[msg], list...)
		}
		if len(m.Helpers) >= maxFeedHelpers {
			m.HelpersMore++
			continue
		}
		if helperEnded(h.Status, liveTurn != "" && liveTurn == m.turnID) {
			h.Status, h.Error, h.Action = chat.HelperFailed, db.ChatStoppedReason, ""
			endedAt = sql.NullFloat64{Float64: lastAt, Valid: true} // the last thing it did
		}
		// Steps run in parallel and parts of one can come late, so all of
		// this moves with no new event. Each step changes only by gaining a
		// name, a result, an end or a wait; the two counts of a settled step
		// (a name and a result) are apart, since either alone is shown.
		h.Rev = fmt.Sprintf("%d.%d.%d.%d.%d.%d.%t.%x.%s", lastSeq, ended, named, results, waiting, dropped, hasResult,
			textMark(task, h.Error), h.Status)
		h.Type, _ = clipText(h.Type, maxLabel)
		h.Description, _ = clipText(h.Description, maxLabel)
		h.Error, _ = clipText(h.Error, maxLabel)
		h.Action, _ = clipText(h.Action, maxLabel)
		h.StartedAt, h.EndedAt = secondsTime(started), optionalTime(endedAt)
		m.Helpers = append(m.Helpers, h)
	}
	return extra, rows.Err()
}

// textMark is a short mark of texts that can be set late or replaced.
func textMark(texts ...string) uint64 {
	h := fnv.New64a()
	for _, s := range texts {
		_, _ = h.Write([]byte(s)) // a hash never fails
		_, _ = h.Write([]byte{0})
	}
	return h.Sum64()
}

// chatFeedHelperSourcesTx collects the sources of the helpers' steps, those
// of helpers past maxFeedHelpers too.
func chatFeedHelperSourcesTx(ctx context.Context, tx *sql.Tx, in string, args []any, byID map[int64]*FeedMessage) error {
	//nolint:gosec // G202: in is "?,?,…" placeholders only
	rows, err := tx.QueryContext(ctx, `SELECT h.message_id, e.sources_json
		FROM chat_turn_helpers h JOIN chat_turn_helper_events e ON e.helper_id = h.id
		WHERE h.message_id IN (`+in+`) AND e.sources_json <> '[]' ORDER BY h.message_id, h.seq, h.id, e.seq`, args...)
	if err != nil {
		return fmt.Errorf("reading the helpers' sources: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var msg int64
		var raw string
		if err := rows.Scan(&msg, &raw); err != nil {
			return fmt.Errorf("reading the helpers' sources: %w", err)
		}
		if m := byID[msg]; m != nil {
			m.helperSources = append(m.helperSources, storedSources(raw)...)
		}
	}
	return rows.Err()
}

// DropHelperSources takes the helpers' sources out of m's sources part (the
// hub's fit: a source never costs a message its place); false with none.
func (m *FeedMessage) DropHelperSources() bool {
	if len(m.helperSources) == 0 {
		return false
	}
	m.helperSources = nil
	m.RefitParts()
	return true
}

// TakeHelperSources puts the helpers' sources of whole, the same message
// before a cut, back into m's sources part; false with none.
func (m *FeedMessage) TakeHelperSources(whole FeedMessage) bool {
	if len(whole.helperSources) == 0 {
		return false
	}
	m.helperSources = whole.helperSources
	m.RefitParts()
	return true
}

// WithoutHelpers is msgs without what only the Mac shows, for the phone:
// their helpers and their steps' browser verbs; msgs is not changed.
func WithoutHelpers(msgs []FeedMessage) []FeedMessage {
	out := make([]FeedMessage, len(msgs))
	for i, m := range msgs {
		m.Helpers, m.HelpersMore = nil, 0
		if slices.ContainsFunc(m.Steps, func(s FeedStep) bool { return s.Browser != "" }) {
			m.Steps = slices.Clone(m.Steps)
			for j := range m.Steps {
				m.Steps[j].Browser = ""
			}
		}
		out[i] = m
	}
	return out
}

// opHelper is chat_helper: a page of one helper's events, in seq order.
//
// A stored step can still change until it is settled: it has a result (ok)
// and a name. An end that comes before its start leaves the name for later,
// and a step closed with its helper can still get its result. The engine
// keeps no state per reader: the client sends as after_seq the lowest seq of
// a tool step it holds as not settled, less one (with every step settled, the
// next_seq of its last page), and replaces its events by seq. So it gets
// every event that is new and every one that has changed since. It asks when
// the helper's rev changes: a helper that ended with steps that never got a
// result keeps its rev, and is not read again. That rule is for a new read
// after rev changes: while has_more is true, the client continues from
// next_seq, otherwise an unsettled step on the first page asks for that page
// forever. Without after_seq, or with -1, the page starts at the first event,
// whose seq is 0.
func (e *Engine) opHelper(ctx context.Context, params json.RawMessage, _ Client) (any, error) {
	var p struct {
		ConversationID int64  `json:"conversation_id"`
		HelperID       int64  `json:"helper_id"`
		AfterSeq       *int64 `json:"after_seq"`
	}
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	after := int64(-1)
	if p.AfterSeq != nil {
		after = *p.AfterSeq
	}
	if p.ConversationID <= 0 || p.HelperID <= 0 || after < -1 {
		return nil, errBadParams
	}
	page, err := readHelperPage(ctx, e.c.DB, p.ConversationID, p.HelperID, after, e.c.Clock())
	if err != nil {
		return nil, err
	}
	return page, nil
}

// readHelperPage reads the helper and its events after a seq in one snapshot.
// A helper of another conversation, or of a chat that is not the main one's,
// is chatstore.ErrNotFound.
func readHelperPage(ctx context.Context, d *db.DB, conv, helper, after int64, now time.Time) (HelperPage, error) {
	var out HelperPage
	err := readTx(ctx, d, func(tx *sql.Tx) error {
		var live bool
		var err error
		if out, live, err = helperRowTx(ctx, tx, conv, helper, now); err != nil {
			return err
		}
		if helperEnded(out.Status, live) {
			out.Status, out.Error = chat.HelperFailed, db.ChatStoppedReason
		}
		if out.Events, err = helperEventsTx(ctx, tx, helper, after); err != nil {
			return err
		}
		if len(out.Events) > helperPageSize {
			out.Events, out.HasMore = out.Events[:helperPageSize], true
		}
		out.NextSeq = after
		for i := range out.Events {
			out.Events[i].Waiting = out.Events[i].Waiting && out.Status == "running"
			out.NextSeq = out.Events[i].Seq
		}
		return nil
	})
	if err != nil {
		return HelperPage{}, err
	}
	return out, nil
}

// helperRowTx reads a helper of conv, and whether its turn holds the
// conversation's live lease (the rule of the chat list's running state).
func helperRowTx(ctx context.Context, tx *sql.Tx, conv, helper int64, now time.Time) (p HelperPage, live bool, err error) {
	var beat sql.NullInt64
	err = tx.QueryRowContext(ctx, `SELECT h.task, h.status, h.result, h.error, h.dropped, l.heartbeat_at_ms
		FROM chat_turn_helpers h JOIN chat_messages m ON m.id = h.message_id JOIN chat_conversations c ON c.id = m.conversation_id
		LEFT JOIN chat_turn_leases l ON l.conversation_id = m.conversation_id AND l.turn_id = m.turn_id AND m.turn_id <> ''
		WHERE h.id = ? AND m.conversation_id = ? AND c.context_type IS NULL`, helper, conv).
		Scan(&p.Task, &p.Status, &p.Result, &p.Error, &p.Dropped, &beat)
	if errors.Is(err, sql.ErrNoRows) {
		return p, false, chatstore.ErrNotFound
	}
	if err != nil {
		return p, false, fmt.Errorf("reading a helper: %w", err)
	}
	return p, beat.Valid && liveLease(beat.Int64, now), nil
}

// helperEventsTx reads one event more than a page.
func helperEventsTx(ctx context.Context, tx *sql.Tx, helper, after int64) ([]HelperEvent, error) {
	rows, err := tx.QueryContext(ctx, `SELECT seq, kind, text, name, args_json, ok, waiting, summary, sources_json, started_at, ended_at
		FROM chat_turn_helper_events WHERE helper_id = ? AND seq > ? ORDER BY seq LIMIT ?`, helper, after, helperPageSize+1)
	if err != nil {
		return nil, fmt.Errorf("reading a helper's events: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []HelperEvent{}
	for rows.Next() {
		var ev HelperEvent
		var args, sources string
		var ok sql.NullBool
		var started float64
		var ended sql.NullFloat64
		if err := rows.Scan(&ev.Seq, &ev.Kind, &ev.Text, &ev.Name, &args, &ok, &ev.Waiting, &ev.Summary, &sources, &started, &ended); err != nil {
			return nil, fmt.Errorf("reading a helper's events: %w", err)
		}
		if ok.Valid {
			ev.OK = &ok.Bool
		}
		// A broken value would fail the whole page's encoding.
		if ev.Kind == "tool" && json.Valid([]byte(args)) {
			ev.Args = json.RawMessage(args)
		}
		ev.Sources = storedSources(sources)
		ev.StartedAt, ev.EndedAt = secondsTime(started), optionalTime(ended)
		out = append(out, ev)
	}
	return out, rows.Err()
}

// storedSources is a sources column; nil for none or a broken one, as a chat
// step's (chatFeedStepsTx).
func storedSources(raw string) []chat.Source {
	var list []chat.Source
	if json.Unmarshal([]byte(raw), &list) != nil {
		return nil
	}
	return list
}

func optionalTime(sec sql.NullFloat64) *wiretime.Time {
	if !sec.Valid {
		return nil
	}
	at := secondsTime(sec.Float64)
	return &at
}
