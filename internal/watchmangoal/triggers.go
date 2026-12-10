package watchmangoal

import (
	"database/sql"
	"fmt"
	"time"
)

// judgeDelay lets a burst of changes settle into one judge run.
const judgeDelay = 2 * time.Minute

// MarkJudgeDue asks for a judge run of targetID's goal at now + 2 min; an
// earlier one already due stays. A target without a goal is a no-op.
func MarkJudgeDue(tx *sql.Tx, targetID int64, now time.Time) error {
	due := stamp(now.Add(judgeDelay))
	if _, err := tx.Exec(`UPDATE watchman_goals SET judge_due_at = ?1
		WHERE target_id = ?2 AND (judge_due_at IS NULL OR judge_due_at > ?1)`, due, targetID); err != nil {
		return fmt.Errorf("making the judge due for target %d: %w", targetID, err)
	}
	return nil
}
