package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"watchtower/internal/agentkind"
)

// The first prompt a covered session starts with (terminal_sessions.held_prompt,
// spec 2026-12-26-opencode-watchman-design §3): it is no launch argument, the
// session host types it once the plugin has marked the run. Its writers:
//   - the launch sets it (HoldPrompt), and takes it back when the host refuses
//     it because the session already runs (TakeBackHeldPrompt); a Start fresh
//     clears or replaces it;
//   - the hook that reports the user's first prompt clears it (ReportHeldPrompt);
//   - the host clears it only when it typed it without a mark into a session
//     that is not covered (ClearTypedHeldPrompt).
//
// The second of two that clear finds nothing and does nothing.

// HeldPromptNotSent is the park_reason of the item that says so: the key by
// which it is found again.
const HeldPromptNotSent = "the first prompt was not sent"

const (
	heldNotSentTitle  = "The first prompt was not sent."
	heldOtherWordsWhy = " Other words came first, so Watchtower will not send it."
)

// PluginRun is what the session host's watch reads of a session whose hooks a
// plugin of ours runs.
type PluginRun struct {
	Start      string // the run's mark (agent_turns' since); "" = none
	Mark       string // hook_plugin_at; "" = the plugin has not reported
	HeldPrompt string // "" = none
	Covered    bool   // by an arming, the session's own or its target's
	EventsLost bool   // the plugin lost OpenCode's events (EventsLost)
}

// MarkedSince reports whether the plugin reported in a run that began at from
// or later: a mark of the run before it, still on the row until this run marks
// itself, does not count.
func (r PluginRun) MarkedSince(from time.Time) bool {
	return r.Mark != "" && r.Start != "" && r.Start >= AgentStateStamp(from)
}

// PluginRunOf reads session id. ErrTerminalSessionNotFound when it is gone, is
// being deleted or its agent has no plugin of ours.
func (db *DB) PluginRunOf(id int64) (PluginRun, error) {
	return pluginRunOf(context.Background(), db, id)
}

func pluginRunOf(ctx context.Context, q interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}, id int64) (PluginRun, error) {
	var r PluginRun
	var kind, issue string
	err := q.QueryRowContext(ctx, `SELECT COALESCE(`+runStartExpr+`, ''), COALESCE(hook_plugin_at, ''), COALESCE(held_prompt, ''),
			kind, COALESCE(agent_watch_issue, ''), EXISTS (SELECT 1 FROM (`+armedSessionsFrom()+` AND ts.id = ?1))
		FROM terminal_sessions WHERE id = ?1 AND `+NotDeletingSQL+` AND kind IN `+agentkind.SQLHookPlugins(), id).
		Scan(&r.Start, &r.Mark, &r.HeldPrompt, &kind, &issue, &r.Covered)
	if errors.Is(err, sql.ErrNoRows) {
		return r, ErrTerminalSessionNotFound
	}
	if err != nil {
		return r, fmt.Errorf("reading the plugin's run of terminal session %d: %w", id, err)
	}
	r.EventsLost = EventsLost(kind, issue)
	return r, nil
}

// HoldPrompt stores text as the first prompt of session id and returns what the
// row held before, "" for nothing: a launch refused because the session already
// runs gives that back (TakeBackHeldPrompt). An error when no row took it: the
// launch must then not go on without the prompt.
func (db *DB) HoldPrompt(ctx context.Context, id int64, text string) (before string, err error) {
	if text == "" {
		return "", errors.New("an empty first prompt cannot be held")
	}
	err = db.WithTx(func(tx *sql.Tx) error {
		r, err := pluginRunOf(ctx, tx, id)
		if err != nil {
			return err
		}
		before = r.HeldPrompt
		_, err = tx.ExecContext(ctx, `UPDATE terminal_sessions SET held_prompt = ? WHERE id = ?`, text, id)
		return err
	})
	if err != nil {
		return "", fmt.Errorf("storing the first prompt of terminal session %d: %w", id, err)
	}
	return before, nil
}

// TakeBackHeldPrompt undoes HoldPrompt for a launch that did not run because the
// session already does: while the row still holds text, it holds before again,
// the prompt of the live run. taken false: it does not, and left is what it
// holds instead: "" when text was sent or dropped meanwhile, else the text of
// another launch.
func (db *DB) TakeBackHeldPrompt(ctx context.Context, id int64, text, before string) (taken bool, left string, err error) {
	err = db.WithTx(func(tx *sql.Tx) error {
		r, err := pluginRunOf(ctx, tx, id)
		if err != nil {
			return err
		}
		if r.HeldPrompt != text {
			left = r.HeldPrompt
			return nil
		}
		taken = true
		_, err = tx.ExecContext(ctx, `UPDATE terminal_sessions SET held_prompt = NULLIF(?, '') WHERE id = ?`, before, id)
		return err
	})
	if err != nil {
		return false, "", fmt.Errorf("taking the first prompt back from terminal session %d: %w", id, err)
	}
	return taken, left, nil
}

// ReportHeldPrompt is the plugin's report, at the time at, of a prompt of the
// user in conversation sessionID of workbench workbenchID's row id: OpenCode's
// own word that something was sent. It ends a held first prompt. The same
// words: it was sent, and an open item that says otherwise closes. Other
// words: it is dropped, and the item keeps the whole text for the owner. One
// that starts with "/" was sent too: a command reports its own text.
// Nothing for a hook of an earlier run or with no prompt held.
func (db *DB) ReportHeldPrompt(id, workbenchID int64, sessionID, text string, at time.Time) error {
	stamp := AgentStateStamp(at)
	const own = ` AND id = ? AND project_id = ? AND agent_session_id = ? AND held_prompt IS NOT NULL AND COALESCE(` + runStartExpr + ` <= ?, 1)`
	args := []any{id, workbenchID, sessionID, stamp}
	// Read outside the transaction first: nearly every prompt finds nothing,
	// and must not wait for the write lock.
	var held string
	err := db.QueryRow(`SELECT held_prompt FROM terminal_sessions WHERE `+NotDeletingSQL+own, args...).Scan(&held)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading the held prompt of terminal session %d: %w", id, err)
	}
	err = db.WithTx(func(tx *sql.Tx) error {
		err := tx.QueryRow(`SELECT held_prompt FROM terminal_sessions WHERE `+NotDeletingSQL+own, args...).Scan(&held)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE terminal_sessions SET held_prompt = NULL WHERE id = ?`, id); err != nil {
			return err
		}
		switch {
		case held == "":
			return nil
		case sameWords(held, text), strings.HasPrefix(strings.TrimSpace(held), "/"):
			_, err := tx.Exec(`UPDATE watchman_items SET owner_done_at = ? WHERE `+heldItemOpenSQL, wmTime(at), id)
			return err
		}
		return parkHeldPrompt(tx, id, held, heldOtherWordsWhy, at)
	})
	if err != nil {
		return fmt.Errorf("recording the first prompt of terminal session %d: %w", id, err)
	}
	return nil
}

// ParkHeldPrompt tells the owner that session id's first prompt was not sent,
// while one is still held. The row keeps it.
func (db *DB) ParkHeldPrompt(id int64, at time.Time) error {
	err := db.WithTx(func(tx *sql.Tx) error {
		r, err := pluginRunOf(context.Background(), tx, id)
		if err != nil || r.HeldPrompt == "" {
			return err
		}
		return parkHeldPrompt(tx, id, r.HeldPrompt, "", at)
	})
	if err != nil {
		return fmt.Errorf("journalling the first prompt of session %d: %w", id, err)
	}
	return nil
}

// ClearTypedHeldPrompt ends the first prompt the host typed without a mark into
// the run that began at start: only while the row is still that run's, has no
// mark and is not covered (else the plugin's report ends it, or a restart types
// it again). sent false: the Return was left out, so the item goes to the owner
// with the text. done false: nothing was cleared.
func (db *DB) ClearTypedHeldPrompt(id int64, start string, sent bool, at time.Time) (done bool, err error) {
	err = db.WithTx(func(tx *sql.Tx) error {
		r, err := pluginRunOf(context.Background(), tx, id)
		if err != nil {
			return err
		}
		if r.Start != start || r.Mark != "" || r.Covered || r.HeldPrompt == "" {
			return nil
		}
		if _, err := tx.Exec(`UPDATE terminal_sessions SET held_prompt = NULL WHERE id = ?`, id); err != nil {
			return err
		}
		done = true
		if sent {
			_, err := tx.Exec(`UPDATE watchman_items SET owner_done_at = ? WHERE `+heldItemOpenSQL, wmTime(at), id)
			return err
		}
		return parkHeldPrompt(tx, id, r.HeldPrompt, "", at)
	})
	if err != nil {
		return false, fmt.Errorf("clearing the first prompt of terminal session %d: %w", id, err)
	}
	return done, nil
}

// heldItemOpenSQL is session ?'s item of an unsent first prompt that still
// waits for the owner.
const heldItemOpenSQL = `kind = 'guard' AND outcome = 'parked' AND park_reason = '` + HeldPromptNotSent + `'
	AND owner_done_at IS NULL AND feedback = '' AND session_id = ?`

// parkHeldPrompt opens session id's item of an unsent first prompt, or writes
// the open one again: a session has one at a time.
func parkHeldPrompt(tx *sql.Tx, id int64, held, why string, at time.Time) error {
	question := heldNotSentTitle + why + "\n\n" + held
	res, err := tx.Exec(`UPDATE watchman_items SET question = ? WHERE `+heldItemOpenSQL, question, id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n > 0 {
		return err
	}
	return parkSessionItem(tx, id, question, HeldPromptNotSent, at)
}

// parkSessionItem parks a guard item about session id itself, no call of its.
func parkSessionItem(tx *sql.Tx, id int64, question, reason string, at time.Time) error {
	it := WatchmanItem{SessionID: id, Question: question, ParkReason: reason}
	if err := tx.QueryRow(`SELECT project_id, COALESCE(target_id, 0) FROM terminal_sessions WHERE id = ? AND `+NotDeletingSQL, id).
		Scan(&it.WorkbenchID, &it.TargetID); err != nil {
		return err
	}
	return parkGuard(tx, it, at)
}

// sameWords compares two prompts by what they show: OpenCode adds or drops
// whitespace at the ends of a paste, and a paste leaves control characters out.
func sameWords(a, b string) bool {
	shown := func(s string) string {
		return strings.Map(func(r rune) rune {
			if unicode.IsSpace(r) || unicode.In(r, unicode.Cc, unicode.Cf) {
				return -1
			}
			return r
		}, s)
	}
	return shown(a) == shown(b)
}

const (
	// PluginSilentStop and PluginLostStop are what the owner reads when the
	// session host stopped a covered session nothing checked.
	PluginSilentStop = "Stopped: OpenCode did not load Watchtower's plugin, so nothing checked its calls. Restart the session."
	PluginLostStop   = "Stopped: Watchtower's check stopped answering, so nothing checked the last calls."
	// pluginStopLimit is the stop's park_reason, watchmanblock's name for a
	// call nothing could read.
	pluginStopLimit = "unreadable"
)

// RecordPluginStop writes why the session host stopped session id's run that
// began at start: one parked item with why, and the session's watch issue
// unless the row has another run by now.
func (db *DB) RecordPluginStop(id int64, start, why string, at time.Time) error {
	err := db.WithTx(func(tx *sql.Tx) error {
		if _, err := pluginRunOf(context.Background(), tx, id); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE terminal_sessions SET agent_watch_issue = ?, agent_watch_issue_at = ?
			WHERE id = ? AND COALESCE(`+runStartExpr+`, '') = ?`, WatchIssueMissing, AgentStateStamp(at), id, start); err != nil {
			return err
		}
		return parkSessionItem(tx, id, why, pluginStopLimit, at)
	})
	if err != nil {
		return fmt.Errorf("recording the stop of session %d: %w", id, err)
	}
	return nil
}

// ClearHookPluginMark takes the plugin's mark from the run that began at
// start: its guard no longer answers, so a hand-over refuses the session as
// silent. The next state hook sets it again; the host clears it on its next
// tick while the guard is still lost.
func (db *DB) ClearHookPluginMark(id int64, start string) error {
	if _, err := db.Exec(`UPDATE terminal_sessions SET hook_plugin_at = NULL
		WHERE id = ? AND hook_plugin_at IS NOT NULL AND COALESCE(`+runStartExpr+`, '') = ?`, id, start); err != nil {
		return fmt.Errorf("clearing the plugin's mark of terminal session %d: %w", id, err)
	}
	return nil
}
