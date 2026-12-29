package db

import (
	"context"
	"fmt"

	"watchtower/internal/agentkind"
)

// WatchmanClosableSessions are the sessions the twin may close after their
// merge (spec 2026-12-29-watchman-manager §4.6), finished ones too, by id:
// each has coverage of its own (its own arming row, or its target or one
// above it armed; a covered parent session gives none), its target is a done
// leaf, no agent session names it as its parent, and nothing of it is still
// waited for: no open ask, no twin item still to be decided, no next session
// its hand-over owes. only != 0 asks about that session alone. Whether the
// work is merged, and whether anything unsaved is left, is not read here
// (watchmanact.MergedHeads, sessioncleanup.CloseChecks).
func (db *DB) WatchmanClosableSessions(ctx context.Context, only int64) ([]ArmedSession, error) {
	return WatchmanClosableSessionsOn(ctx, db, only)
}

// WatchmanClosableSessionsOn is WatchmanClosableSessions read through q.
func WatchmanClosableSessionsOn(ctx context.Context, q Querier, only int64) ([]ArmedSession, error) {
	rows, err := q.QueryContext(ctx, armedTargetsCTE(watchmanArmingTable)+`
		SELECT ts.id, ts.project_id, ts.folder_path, p.folder_path, ts.target_id, ts.kind
		FROM terminal_sessions ts JOIN projects p ON p.id = ts.project_id JOIN targets ON targets.id = ts.target_id
		WHERE ts.`+NotDeletingSQL+` AND ts.kind <> 'shell'`+agentkind.SQLGuarded("ts.kind")+`
		  AND (?1 = 0 OR ts.id = ?1)
		  AND (EXISTS (SELECT 1 FROM watchman_arming a WHERE a.scope = 'session' AND a.ref_id = ts.id)
		       OR ts.target_id IN (SELECT id FROM sub))
		  AND targets.status = 'done' AND `+watchmanLeafSQL+`
		  AND NOT EXISTS (SELECT 1 FROM terminal_sessions c WHERE c.parent_session_id = ts.id AND c.kind <> 'shell')
		  AND NOT EXISTS (SELECT 1 FROM owner_asks o WHERE o.session_id = ts.id AND o.status = 'open')
		  AND NOT EXISTS (SELECT 1 FROM watchman_items wi WHERE wi.session_id = ts.id
		       AND (wi.state IN ('queued', 'deciding', 'waiting_fix')
		         OR (wi.kind = 'handover' AND wi.state = 'done' AND wi.error IN (?2, ?3))))
		ORDER BY ts.id`, only, WatchmanStartPending, WatchmanStartClaimed)
	if err != nil {
		return nil, fmt.Errorf("listing the sessions to close after their merge: %w", err)
	}
	list, err := scanArmedSessions(rows)
	if err != nil {
		return nil, fmt.Errorf("listing the sessions to close after their merge: %w", err)
	}
	return list, nil
}
