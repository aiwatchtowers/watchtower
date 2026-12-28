package gitpush

import (
	"fmt"
	"slices"
	"time"

	"watchtower/internal/db"
)

// dueRows are the rows req asks for, in the queue's order.
func dueRows(rows []db.AutomationPush, req Request, now time.Time) ([]db.AutomationPush, error) {
	if req.Path != "" {
		return namedRow(rows, req.Path)
	}
	fresh := map[string]bool{} // folders with a save nobody tried to push yet
	for _, p := range rows {
		if p.State == db.PushPending && p.Attempts == 0 && p.NextAttemptAt == nil {
			fresh[recipeFolder(p.Path)] = true
		}
	}
	var due []db.AutomationPush
	for _, p := range rows {
		if isDue(p, req.RetryNow, fresh[recipeFolder(p.Path)], now) {
			due = append(due, p)
		}
	}
	return due, nil
}

func isDue(p db.AutomationPush, retryNow, freshFolder bool, now time.Time) bool {
	inTime := retryNow || p.NextAttemptAt == nil || !p.NextAttemptAt.After(now)
	switch p.State {
	case db.PushPending, db.PushWaitingNetwork:
		return inTime
	case db.PushRefusedRemote, db.PushRefusedSetup:
		return retryNow || freshFolder
	case db.PushPushed, db.PushIdle:
		return !p.Synced && inTime
	}
	return false // a hook's refusal, a conflict: the owner is next
}

// namedRow is the row of path when the owner may try it again. A settled one
// needs nothing, so it is no row and no error.
func namedRow(rows []db.AutomationPush, path string) ([]db.AutomationPush, error) {
	i := slices.IndexFunc(rows, func(p db.AutomationPush) bool { return p.Path == path })
	if i < 0 {
		return nil, fmt.Errorf("%s: %w", path, db.ErrAutomationPushNotFound)
	}
	p := rows[i]
	deletion := p.Op == db.PushOpDelete
	switch {
	case p.State == db.PushConflict, p.State == db.PushRefusedHook && !deletion:
		return nil, fmt.Errorf("%s is %s: %w", path, p.State, ErrNotRetryable)
	case p.Synced && (p.State == db.PushPushed || p.State == db.PushIdle && !deletion):
		return nil, nil
	}
	return rows[i : i+1], nil
}
