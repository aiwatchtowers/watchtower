package chatstore

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"watchtower/internal/chat"
	"watchtower/internal/db"
)

// maxExtraSources is how many sources of steps past the limit a helper keeps.
const maxExtraSources = 200

// applyHelper stores one event of a helper (a short sub-agent of the answer)
// in its own transaction, as it arrives (CHAT-02). The rows are written by
// this, by finalize and by db.MarkChatTurnSessionLost; the chat's MCP server
// only sets waiting on an open step (db.MarkChatHelperStepWaiting).
//
// After a hub restart the turn is replayed from its start through a new
// Turn, so every write is an upsert that changes nothing already stored. A
// helper that is closed stays closed: a late event never moves its status,
// result, error or end. What the event says is still kept (a text, a step's
// result), and a step that starts late is stored as ended.
func (t *Turn) applyHelper(ev chat.Event) error {
	at := seconds(t.s.now())
	if ev.Type == chat.EventHelperToolStart {
		t.usedLiveSlack = t.usedLiveSlack || isSlackConnectorStep(ev.Name)
	}
	isStep := false
	switch ev.Type {
	case chat.EventHelperToolStart, chat.EventHelperToolWait, chat.EventHelperToolEnd:
		isStep = ev.ID != ""
	}
	err := t.write(func(tx *sql.Tx) error {
		h, err := upsertHelperTx(tx, t.messageID, ev, at)
		if err != nil {
			return err
		}
		waited := false
		if isStep {
			if waited, err = takeWaitTx(tx, t.messageID, ev.ID); err != nil {
				return err
			}
		}
		switch ev.Type {
		case chat.EventHelperStart:
			return h.describe(tx, ev)
		case chat.EventHelperText:
			return h.insertEvent(tx, ev.EventKey, "text", ev.Text, at)
		case chat.EventHelperToolStart:
			if isSlackConnectorStep(ev.Name) {
				if err := h.markLiveSlack(tx, t.conv, t.messageID); err != nil {
					return err
				}
			}
			if err := h.startStep(tx, ev, at); err != nil || !waited {
				return err
			}
			return waitHelperStepTx(tx, t.messageID, ev.ID)
		case chat.EventHelperToolWait:
			// As for the chat's own wait: a field missing is a broken line.
			if ev.ID == "" || ev.Message == "" || ev.ActionID <= 0 {
				return nil
			}
			return h.waitStep(tx, ev, at)
		case chat.EventHelperToolEnd:
			return h.endStep(tx, ev, at)
		case chat.EventHelperEnd:
			return h.end(tx, ev, at)
		}
		return nil
	})
	if err != nil && !errors.Is(err, ErrConversationGone) {
		return fmt.Errorf("storing %s: %w", ev.Type, err)
	}
	if err == nil && isStep {
		t.giveToHelper(ev.ID)
	}
	return err
}

// takeWaitTx removes the answer's nameless open step toolID: the trace of a
// wait that came before anything said its call is a helper's (the gate and
// the reader of the session's lines race). False when there is none; a step
// with a name or an end is the answer's own and stays.
func takeWaitTx(tx *sql.Tx, messageID int64, toolID string) (bool, error) {
	res, err := tx.Exec(`DELETE FROM chat_turn_steps
		WHERE message_id = ? AND tool_id = ? AND name = '' AND ended_at IS NULL`, messageID, toolID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// giveToHelper remembers that the call toolID is a helper's and does to the
// live steps what takeWaitTx did to the rows.
func (t *Turn) giveToHelper(toolID string) {
	if t.helperCalls == nil {
		t.helperCalls = map[string]bool{}
	}
	t.helperCalls[toolID] = true
	t.mu.Lock()
	defer t.mu.Unlock()
	kept := slices.DeleteFunc(t.steps, func(s Step) bool { return s.ToolID == toolID && s.Name == "" && s.EndedAt == nil })
	t.moved += len(t.steps) - len(kept)
	t.steps = kept
}

// waitHelperStepTx shows the open step toolID of one of the message's helpers
// as waiting.
func waitHelperStepTx(tx *sql.Tx, messageID int64, toolID string) error {
	_, err := tx.Exec(`UPDATE chat_turn_helper_events SET waiting = 1
		WHERE helper_id IN (SELECT id FROM chat_turn_helpers WHERE message_id = ?) AND event_key = ?
		AND kind = 'tool' AND ended_at IS NULL`, messageID, toolID)
	return err
}

// storedHelper is a helper's row during one write.
type storedHelper struct {
	id     int64
	closed bool
}

// upsertHelperTx is the row of ev's helper. An event of an unknown helper
// makes one, of type "Helper", so that no event is lost; a helper_start
// fills it in.
func upsertHelperTx(tx *sql.Tx, messageID int64, ev chat.Event, at float64) (storedHelper, error) {
	if err := requireMessageTx(tx, messageID); err != nil {
		return storedHelper{}, err
	}
	var h storedHelper
	err := tx.QueryRow(`INSERT INTO chat_turn_helpers (message_id, seq, tool_id, dropped, started_at)
		VALUES (?, (SELECT COALESCE(MAX(seq) + 1, 0) FROM chat_turn_helpers WHERE message_id = ?), ?, ?, ?)
		ON CONFLICT (message_id, tool_id) DO UPDATE SET dropped = MAX(dropped, excluded.dropped)
		RETURNING id, status <> 'running'`, messageID, messageID, ev.HelperID, ev.Dropped, at).Scan(&h.id, &h.closed)
	return h, err
}

func (h storedHelper) describe(tx *sql.Tx, ev chat.Event) error {
	_, err := tx.Exec(`UPDATE chat_turn_helpers SET agent_id = COALESCE(NULLIF(?, ''), agent_id),
		type = COALESCE(NULLIF(?, ''), type), description = COALESCE(NULLIF(?, ''), description),
		task = COALESCE(NULLIF(?, ''), task) WHERE id = ?`, ev.AgentID, ev.HelperType, ev.Description, ev.Task, h.id)
	return err
}

// insertEvent adds an event unless its key is stored; in a closed helper it
// is ended at once.
func (h storedHelper) insertEvent(tx *sql.Tx, key, kind, text string, at float64) error {
	ended := sql.NullFloat64{Float64: at, Valid: h.closed && kind == "tool"}
	_, err := tx.Exec(`INSERT INTO chat_turn_helper_events (helper_id, seq, event_key, kind, text, started_at, ended_at)
		VALUES (?, (SELECT COALESCE(MAX(seq) + 1, 0) FROM chat_turn_helper_events WHERE helper_id = ?), ?, ?, ?, ?, ?)
		ON CONFLICT (helper_id, event_key) DO NOTHING`, h.id, h.id, key, kind, text, at, ended)
	return err
}

// startStep stores a step, or names one its wait or its end stored first.
// Past the limit it only names.
func (h storedHelper) startStep(tx *sql.Tx, ev chat.Event, at float64) error {
	if !ev.DroppedStep {
		if err := h.insertEvent(tx, ev.ID, "tool", "", at); err != nil {
			return err
		}
	}
	_, err := tx.Exec(`UPDATE chat_turn_helper_events SET name = ?, args_json = ?
		WHERE helper_id = ? AND event_key = ? AND kind = 'tool' AND name = ''`, ev.Name, stepArgsJSON(ev.Name, ev.Args), h.id, ev.ID)
	return err
}

// waitStep shows an open step as waiting. Past the limit a step has no row
// and gets none, but one stored before the limit still waits.
func (h storedHelper) waitStep(tx *sql.Tx, ev chat.Event, at float64) error {
	if !ev.DroppedStep {
		if err := h.insertEvent(tx, ev.ID, "tool", "", at); err != nil {
			return err
		}
	}
	_, err := tx.Exec(`UPDATE chat_turn_helper_events SET waiting = 1
		WHERE helper_id = ? AND event_key = ? AND kind = 'tool' AND ended_at IS NULL`, h.id, ev.ID)
	return err
}

// endStep writes a step's first result. Past the limit a step has no row and
// only its sources are kept; below it, an end whose start never came is
// still a step (CHAT-02).
func (h storedHelper) endStep(tx *sql.Tx, ev chat.Event, at float64) error {
	if ev.DroppedStep {
		var stored bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM chat_turn_helper_events WHERE helper_id = ? AND event_key = ?)`,
			h.id, ev.ID).Scan(&stored); err != nil {
			return err
		}
		if !stored {
			return h.addSources(tx, ev.Sources)
		}
	} else if err := h.insertEvent(tx, ev.ID, "tool", "", at); err != nil {
		return err
	}
	_, err := tx.Exec(`UPDATE chat_turn_helper_events SET ok = ?, summary = ?, sources_json = ?, waiting = 0,
		ended_at = COALESCE(ended_at, ?) WHERE helper_id = ? AND event_key = ? AND kind = 'tool' AND ok IS NULL`,
		ev.OK != nil && *ev.OK, ev.Summary, sourcesJSON(ev.Sources), at, h.id, ev.ID)
	return err
}

// addSources adds sources to the helper's extra ones: each link once (a
// source without one counts by its kind and ref), maxExtraSources in all.
func (h storedHelper) addSources(tx *sql.Tx, sources []chat.Source) error {
	if len(sources) == 0 {
		return nil
	}
	var raw string
	if err := tx.QueryRow(`SELECT extra_sources_json FROM chat_turn_helpers WHERE id = ?`, h.id).Scan(&raw); err != nil {
		return err
	}
	var kept []chat.Source
	if err := json.Unmarshal([]byte(raw), &kept); err != nil {
		return fmt.Errorf("reading the stored sources: %w", err)
	}
	key := func(s chat.Source) [2]string {
		if s.URL != "" {
			return [2]string{"", s.URL}
		}
		return [2]string{s.Kind, s.Ref}
	}
	seen := make(map[[2]string]bool, len(kept))
	for _, s := range kept {
		seen[key(s)] = true
	}
	for _, s := range sources {
		if len(kept) >= maxExtraSources {
			break
		}
		if !seen[key(s)] {
			seen[key(s)] = true
			kept = append(kept, s)
		}
	}
	_, err := tx.Exec(`UPDATE chat_turn_helpers SET extra_sources_json = ? WHERE id = ?`, sourcesJSON(kept), h.id)
	return err
}

// markLiveSlack is the LIVE-01 mark of a helper's Slack connector step, in
// the step's own transaction: on the chat, and on the helper for the check
// at the answer's end (usedSlackConnector).
func (h storedHelper) markLiveSlack(tx *sql.Tx, conv, messageID int64) error {
	if _, err := tx.Exec(`UPDATE chat_turn_helpers SET used_live_slack = 1 WHERE id = ?`, h.id); err != nil {
		return err
	}
	_, err := tx.Exec(`UPDATE chat_conversations SET live_slack_since = ? WHERE id = ? AND live_slack_since IS NULL`, messageID, conv)
	return err
}

// end closes a running helper and its open steps. An unknown status is a
// failure.
func (h storedHelper) end(tx *sql.Tx, ev chat.Event, at float64) error {
	if h.closed {
		return nil
	}
	status := ev.Status
	switch status {
	case chat.HelperDone, chat.HelperFailed, chat.HelperStopped:
	default:
		status = chat.HelperFailed
	}
	if _, err := tx.Exec(`UPDATE chat_turn_helper_events SET waiting = 0, ended_at = ?
		WHERE helper_id = ? AND kind = 'tool' AND ended_at IS NULL`, at, h.id); err != nil {
		return err
	}
	_, err := tx.Exec(`UPDATE chat_turn_helpers SET status = ?, result = ?, error = ?, ended_at = ? WHERE id = ?`,
		status, ev.Summary, ev.Error, at, h.id)
	return err
}

// closeHelpersTx ends the message's helpers still running with status and
// reason, their open steps with them.
func closeHelpersTx(tx *sql.Tx, messageID int64, status, reason string, at float64) error {
	return db.CloseChatHelpersTx(tx, messageID, status, reason, at)
}

// helperEndTx is how the answer's end closes a helper still running. An
// answer cut short (no failure, or the interrupted code) stops them only when
// the owner asked for it, which the turn's lease records whichever client
// sent the Stop; with no such request the app or the session closed (quit, a
// wipe, a purge) and the reason is a lost session's. Any other end fails them.
func helperEndTx(tx *sql.Tx, conv int64, turnID, status string, f *Failure) (helperStatus, reason string, err error) {
	cut := f == nil && status == StatusPartial || f != nil && f.PersistenceCode() == chat.CodeInterrupted
	if !cut {
		return chat.HelperFailed, "the helper did not finish", nil
	}
	var asked bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM chat_turn_leases
		WHERE conversation_id = ? AND turn_id = ? AND cancel_requested_at_ms IS NOT NULL)`, conv, turnID).Scan(&asked); err != nil {
		return "", "", fmt.Errorf("reading the stop request: %w", err)
	}
	if asked {
		return chat.HelperStopped, "", nil
	}
	return chat.HelperFailed, db.ChatStoppedReason, nil
}
