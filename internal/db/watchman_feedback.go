package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// The owner's OK / Correct… on a twin decision from the phone (hub action
// watchman_feedback). It is the Desktop's WatchmanFeedbackQueries.ok/correct
// in Go: the same columns, the same predicate and the same time format, so a
// precedent comes from the journal's feedback whichever side wrote it
// (WATCHMAN-03). The first write wins; the other side's then writes nothing.

// WatchmanTwinDecisionSQL holds for a finished twin decision: what OK and
// Correct… may judge. A parked, handed or owner-first item, a merge, a check
// a guard item (a command allowed or refused) and a permission prompt sent back
// to be rewritten are not. It is the Desktop's
// undecidedTwinDecision without the id and feedback terms.
const WatchmanTwinDecisionSQL = `state = 'done' AND kind NOT IN ('check', 'guard') AND NOT ` + watchmanSentBackSQL + ` AND outcome IN ('answered', 'approved', 'changes')`

// ErrWatchmanFeedbackBlank is a correction without text.
var ErrWatchmanFeedbackBlank = errors.New("a correction needs text")

// WatchmanFeedbackResult is what a feedback write found.
type WatchmanFeedbackResult struct {
	// Wrote: this call stored the feedback.
	Wrote bool
	// Gone: no such item (deleted with its workbench, or never there).
	Gone bool
	// Feedback and Text are what the row holds after the call: the other
	// side's when it judged first, "" when the item is no twin decision.
	Feedback, Text string
	// Judgeable: the item is a finished twin decision.
	Judgeable bool
}

// WatchmanItemFeedback writes the owner's OK (verdict "ok") or correction
// (verdict "corrected", text trimmed and required) on item itemID, as the
// Desktop does. It writes only on a finished twin decision without feedback;
// otherwise it reports what the row holds. device is the phone that judged
// (feedback_device; "" = the Mac), written with the judgement only.
func (db *DB) WatchmanItemFeedback(ctx context.Context, itemID int64, verdict, text, device string, now time.Time) (WatchmanFeedbackResult, error) {
	text = strings.TrimSpace(text)
	switch verdict {
	case "ok":
		text = ""
	case "corrected":
		if text == "" {
			return WatchmanFeedbackResult{}, ErrWatchmanFeedbackBlank
		}
	default:
		return WatchmanFeedbackResult{}, fmt.Errorf("unknown feedback %q: ok or corrected", verdict)
	}
	var out WatchmanFeedbackResult
	err := db.WithTx(func(tx *sql.Tx) error {
		// The text column is written only by a correction, as on the Desktop.
		set := `feedback = 'ok', feedback_at = ?2, feedback_device = ?4`
		if verdict == "corrected" {
			set = `feedback = 'corrected', feedback_text = ?3, feedback_at = ?2, feedback_device = ?4`
		}
		res, err := tx.ExecContext(ctx, `UPDATE watchman_items SET `+set+`
			WHERE id = ?1 AND feedback = '' AND `+WatchmanTwinDecisionSQL, itemID, watchmanFeedbackStamp(now), text, device)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		out.Wrote = n > 0
		err = tx.QueryRowContext(ctx, `SELECT feedback, feedback_text, `+WatchmanTwinDecisionSQL+` FROM watchman_items WHERE id = ?`, itemID).
			Scan(&out.Feedback, &out.Text, &out.Judgeable)
		if errors.Is(err, sql.ErrNoRows) {
			out.Gone = true
			return nil
		}
		return err
	})
	if err != nil {
		return WatchmanFeedbackResult{}, fmt.Errorf("the feedback on watchman item %d: %w", itemID, err)
	}
	return out, nil
}

// watchmanFeedbackStamp is the Desktop's AutomationDates.format: RFC 3339
// UTC, whole seconds.
func watchmanFeedbackStamp(t time.Time) string {
	return t.UTC().Format(time.RFC3339)
}

// WatchmanCorrectionUnconfirmed is the correction_problem the Mac stores for
// a correction its session did not confirm: it may have been sent, so nobody
// offers to send it again (Swift twin WatchmanItem.unconfirmedCorrection).
const WatchmanCorrectionUnconfirmed = "the session did not confirm it: it may have been sent, so look at its terminal"

// WatchmanCorrectionMayHaveGone reports a correction_problem that says the
// correction may have been sent (Swift twin
// WatchmanItem.correctionUnconfirmed). A reason stored before
// WatchmanCorrectionUnconfirmed existed counts too.
func WatchmanCorrectionMayHaveGone(problem string) bool {
	return problem == WatchmanCorrectionUnconfirmed ||
		(strings.HasPrefix(problem, "the line to session ") && strings.HasSuffix(problem, " was cut off and may be in its prompt"))
}
