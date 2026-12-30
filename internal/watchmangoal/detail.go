package watchmangoal

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"watchtower/internal/db"
)

// The goal's detail screens (spec §4 "Side panel", §7): each criterion's
// History, the target a goal was drafted from, and the goal's decision lines
// with the owner's feedback on each. Everything is read; nothing is stored
// for these beyond what the goal, the judge and the twin write anyway.

// draftedLabel marks the one evidence entry of an owner_edit event that says
// where the criterion was drafted (SetRequest.DraftedFrom). The judge never
// writes an owner_edit event, so it can not forge one.
const draftedLabel = "drafted"

func draftedFromEvidence(targetID int64) string {
	b, _ := json.Marshal([]Evidence{{Kind: "target", Ref: strconv.FormatInt(targetID, 10), Label: draftedLabel}})
	return string(b)
}

// draftedFrom reads an owner_edit event's evidence: the target it was drafted
// from, 0 for none.
func draftedFrom(by, evidence string) int64 {
	if by != "owner_edit" {
		return 0
	}
	var es []Evidence
	if json.Unmarshal([]byte(evidence), &es) != nil {
		return 0
	}
	for _, e := range es {
		if e.Kind == "target" && e.Label == draftedLabel {
			if n, err := strconv.ParseInt(e.Ref, 10, 64); err == nil && n > 0 {
				return n
			}
		}
	}
	return 0
}

// CriterionEvent is one row of a criterion's History.
type CriterionEvent struct {
	At      time.Time `json:"at"`
	Verdict string    `json:"verdict"` // open | met | not_met
	Why     string    `json:"why"`
	By      string    `json:"by"` // judge | owner_edit | watchman_start
	// DraftedFrom is the target an owner_edit row's criterion was drafted
	// from, 0 = typed by the owner.
	DraftedFrom int64 `json:"drafted_from,omitempty"`
}

// historyMax is how many rows a criterion's History keeps: its first (where
// it came from) and the newest others.
const historyMax = 20

// HistoryTx reads the History of target's criteria, oldest first, by
// criterion id, and the target the goal was drafted from (0 = none): the
// one its first drafted criterion names.
func HistoryTx(ctx context.Context, tx *sql.Tx, target int64) (map[int64][]CriterionEvent, int64, error) {
	rows, err := tx.QueryContext(ctx, `SELECT criterion_id, at, verdict, why, evidence, by FROM watchman_criterion_events
		WHERE target_id = ? ORDER BY at, id`, target)
	if err != nil {
		return nil, 0, fmt.Errorf("reading the criteria history of target %d: %w", target, err)
	}
	defer func() { _ = rows.Close() }()
	out := map[int64][]CriterionEvent{}
	var drafted int64
	for rows.Next() {
		var id int64
		var at, evidence string
		var e CriterionEvent
		if err := rows.Scan(&id, &at, &e.Verdict, &e.Why, &evidence, &e.By); err != nil {
			return nil, 0, fmt.Errorf("reading the criteria history of target %d: %w", target, err)
		}
		if e.At, err = time.Parse(time.RFC3339, at); err != nil {
			continue // a row no writer of ours made
		}
		e.DraftedFrom = draftedFrom(e.By, evidence)
		if drafted == 0 {
			drafted = e.DraftedFrom
		}
		if h := out[id]; len(h) == historyMax {
			out[id] = append(append(h[:1:1], h[2:]...), e)
		} else {
			out[id] = append(h, e)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("reading the criteria history of target %d: %w", target, err)
	}
	return out, drafted, nil
}

// Decision is one decision line in a goal's Watchman chat and the item it
// tells of.
type Decision struct {
	ItemID    int64     `json:"item_id"`
	MessageID int64     `json:"message_id"` // chat_messages.id of the line
	SessionID int64     `json:"session_id"` // 0 = none
	Kind      string    `json:"kind"`
	Outcome   string    `json:"outcome"`
	Question  string    `json:"question"`
	Choice    string    `json:"choice"`
	DecidedAt time.Time `json:"decided_at"`
	// Feedback is the owner's: "" (new), "ok" or "corrected" with Text.
	Feedback string `json:"feedback"`
	Text     string `json:"feedback_text"`
	// Judgeable: OK and Correct… apply (db.WatchmanTwinDecisionSQL).
	Judgeable bool `json:"judgeable"`
	// CorrectionSentAt is when the Mac sent the correction to a session
	// (watchman_items.correction_sent_at); nil until then.
	CorrectionSentAt *time.Time `json:"correction_sent_at,omitempty"`
	// CorrectionProblem is why the Mac's courier did not send it
	// (watchman_items.correction_problem); "" once sent or never tried.
	CorrectionProblem string `json:"correction_problem,omitempty"`
	// CorrectionUnconfirmed: it may have been sent, with nothing to confirm
	// it (db.WatchmanCorrectionMayHaveGone); CorrectionProblem is "" then.
	CorrectionUnconfirmed bool `json:"correction_unconfirmed,omitempty"`
}

// DecisionsTx reads the newest limit decision lines of target's Watchman
// chat, newest first. A line whose item is gone is left out.
func DecisionsTx(ctx context.Context, tx *sql.Tx, target int64, limit int) ([]Decision, error) {
	prefix := db.WatchmanChatKeyPrefix + "item:"
	// #nosec G202 -- db.WatchmanTwinDecisionSQL is a constant predicate; every value is a bound parameter.
	rows, err := tx.QueryContext(ctx, `SELECT m.id, i.id, COALESCE(i.session_id, 0), i.kind, i.outcome, i.question, i.choice,
			COALESCE(i.decided_at, i.created_at), i.feedback, i.feedback_text, `+db.WatchmanTwinDecisionSQL+`,
			COALESCE(i.correction_sent_at, ''), i.correction_problem
		FROM chat_conversations c
		JOIN chat_messages m ON m.conversation_id = c.id AND m.client_key LIKE ?3 || '%'
		JOIN watchman_items i ON i.id = CAST(substr(m.client_key, length(?3) + 1) AS INTEGER)
		WHERE c.context_type = ?1 AND c.context_id = ?2
		ORDER BY m.id DESC LIMIT ?4`, db.WatchmanGoalContextType, strconv.FormatInt(target, 10), prefix, limit)
	if err != nil {
		return nil, fmt.Errorf("reading the decisions of target %d: %w", target, err)
	}
	defer func() { _ = rows.Close() }()
	out := []Decision{}
	for rows.Next() {
		var d Decision
		var at, sent string
		if err := rows.Scan(&d.MessageID, &d.ItemID, &d.SessionID, &d.Kind, &d.Outcome, &d.Question, &d.Choice, &at,
			&d.Feedback, &d.Text, &d.Judgeable, &sent, &d.CorrectionProblem); err != nil {
			return nil, fmt.Errorf("reading the decisions of target %d: %w", target, err)
		}
		d.DecidedAt, _ = time.Parse(time.RFC3339Nano, at)
		if t, err := time.Parse(time.RFC3339Nano, sent); err == nil {
			d.CorrectionSentAt = &t
			d.CorrectionProblem = ""
		} else if db.WatchmanCorrectionMayHaveGone(d.CorrectionProblem) {
			d.CorrectionUnconfirmed, d.CorrectionProblem = true, ""
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading the decisions of target %d: %w", target, err)
	}
	return out, nil
}
