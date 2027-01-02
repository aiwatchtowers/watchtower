package db

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// The agent's own merge and what the owner wrote (spec
// 2026-12-31-watchman-sub-sessions-view, Part 4 "The agent's own merge"):
// Watchman's pass for it, looked at before it is taken and withdrawn when he
// wrote, and the moments from which his lines count.

// PinnedMerge is the one command a yes to the merge of pr lets through.
func (pr GuardPR) PinnedMerge() string {
	repo := pr.Repo
	if pr.Host != "" {
		repo = pr.Host + "/" + pr.Repo
	}
	return fmt.Sprintf("gh pr merge %d -R %s --%s --match-head-commit %s", pr.Number, repo, pr.Method, pr.Head)
}

// MergeGuardPass is Watchman's pass that TakeMergeGuardPass would take for the
// merge named key, with its pull request; id 0 = none. Nothing is written.
func (db *DB) MergeGuardPass(ctx context.Context, sessionID int64, key string, now time.Time) (id int64, pr GuardPR, err error) {
	if key == "" {
		return 0, pr, nil
	}
	var raw string
	var folder sql.NullInt64
	err = db.QueryRowContext(ctx, `SELECT id, merge_pr, workbench_folder_id FROM watchman_items WHERE id = (`+guardPassSQL(1)+`)`,
		sessionID, key, GuardByWatchman, wmTime(now)).Scan(&id, &raw, &folder)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, pr, nil
	}
	if err == nil {
		err = json.Unmarshal([]byte(cmp.Or(raw, "{}")), &pr)
	}
	if err != nil {
		return 0, GuardPR{}, fmt.Errorf("reading Watchman's pass for a merge of session %d: %w", sessionID, err)
	}
	pr.Folder = folder.Int64
	return id, pr, nil
}

// WithdrawMergePass turns Watchman's unused pass for a merge, item itemID, into
// the owner's stop of that merge, for reason; his other passes for the pull
// request end with it. False, and nothing written, when it is no such pass any
// more: used, run out or withdrawn.
func (db *DB) WithdrawMergePass(itemID int64, reason string, now time.Time) (bool, error) {
	done := false
	err := db.WithTx(func(tx *sql.Tx) error {
		var raw string
		err := tx.QueryRow(`SELECT merge_pr FROM watchman_items WHERE id = ? AND kind = 'guard' AND outcome = 'answered' AND merge_pr != ''
			AND pass_by = '`+GuardByWatchman+`' AND pass_used_at IS NULL AND pass_until > ?`, itemID, wmTime(now)).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		var pr GuardPR
		if err == nil {
			err = json.Unmarshal([]byte(raw), &pr)
		}
		if err != nil {
			return err
		}
		// As old as the stop, as in ParkGuardCheckTx. The answer emptied the text,
		// and without one he could not allow it.
		if _, err := tx.Exec(`UPDATE watchman_items SET outcome = 'parked', choice = '', rationale = ?, error = '', delivery = '', guard_text = ?,
			pass_by = '', pass_until = NULL, created_at = ?, decided_at = ? WHERE id = ?`, reason, pr.PinnedMerge(), wmTime(now), wmTime(now), itemID); err != nil {
			return err
		}
		done = true
		return endGuardMergePasses(tx, itemID)
	})
	if err != nil {
		return false, fmt.Errorf("withdrawing the merge pass %d: %w", itemID, err)
	}
	return done, nil
}

// NewestApproval is the newest approved round of branch in a workbench folder
// (0 = the home one), nil when there is none. Two repositories of one
// workbench may share a branch name; a round is in its session's, and one whose
// session is gone counts only where there is one folder.
func (db *DB) NewestApproval(ctx context.Context, workbenchID int64, branch string, folder int64) (*ReviewRound, error) {
	if branch == "" {
		return nil, nil
	}
	home, err := db.homeFolderOrZero(ctx, workbenchID)
	if err != nil {
		return nil, fmt.Errorf("reading the home folder of workbench %d: %w", workbenchID, err)
	}
	var id int64
	err = db.QueryRowContext(ctx, `SELECT r.id FROM review_rounds r LEFT JOIN terminal_sessions s ON s.id = r.session_id
		WHERE r.id IN (SELECT round_id FROM watchman_owner_reads WHERE workbench_id = :wb AND branch = :branch)
		  AND CASE WHEN s.id IS NULL THEN (SELECT COUNT(*) FROM workbench_folders WHERE workbench_id = :wb) = 1
			ELSE COALESCE(s.workbench_folder_id, :home) = :folder END
		ORDER BY r.id DESC LIMIT 1`,
		sql.Named("wb", workbenchID), sql.Named("branch", branch), sql.Named("home", home), sql.Named("folder", cmp.Or(folder, home))).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading the newest approval of branch %s: %w", branch, err)
	}
	return db.ReviewRoundByID(id)
}

// MergeSettledAt is the last moment, for the whole branch of pr, before which
// the owner's lines do not count at its merge: its last merge that landed in
// pr.Folder, or his last yes to a merge of it, whichever is later; zero = neither. What
// each approval has read is OwnerApprovals'. A merge counts from Watchman's call of
// it or, called by another, from its time on GitHub where that is stored, else from
// when it was queued: never from when it was found landed, as a line before that
// may have come after the merge.
func (db *DB) MergeSettledAt(ctx context.Context, workbenchID int64, pr GuardPR) (time.Time, error) {
	home, err := db.homeFolderOrZero(ctx, workbenchID)
	if err != nil {
		return time.Time{}, fmt.Errorf("reading the home folder of workbench %d: %w", workbenchID, err)
	}
	branch := strings.TrimSpace(pr.Branch)
	rows, err := db.QueryContext(ctx, `SELECT wi.kind, wi.error, CASE wi.kind WHEN 'merge' THEN wi.decided_at ELSE wi.pass_until END,
			wi.created_at, COALESCE((SELECT s.merged_at FROM workbench_pr_states s WHERE s.project_id = wi.workbench_id AND s.state = 'merged'
				AND s.workbench_folder_id = :folder AND wi.choice LIKE 'PR #' || s.pr_number || ' into %' ORDER BY s.merged_at LIMIT 1), '')
		FROM watchman_items wi
		WHERE wi.workbench_id = :wb AND (
			(wi.kind = 'merge' AND wi.outcome = 'merged' AND :branch != '' AND TRIM(wi.question) = :branch AND `+watchmanMergeFolderSQL+` = :folder)
			OR (wi.kind = 'guard' AND wi.pass_by = '`+GuardByOwner+`' AND CASE WHEN json_valid(wi.merge_pr)
				THEN json_extract(wi.merge_pr, '$.repo') = :repo COLLATE NOCASE
					AND COALESCE(NULLIF(json_extract(wi.merge_pr, '$.host'), ''), 'github.com') = :host COLLATE NOCASE
					AND (json_extract(wi.merge_pr, '$.number') = :number OR (:branch != '' AND json_extract(wi.merge_pr, '$.branch') = :branch)) END))`,
		sql.Named("wb", workbenchID), sql.Named("branch", branch), sql.Named("home", home), sql.Named("folder", cmp.Or(pr.Folder, home)),
		sql.Named("repo", pr.Repo), sql.Named("host", cmp.Or(pr.Host, "github.com")), sql.Named("number", pr.Number))
	if err != nil {
		return time.Time{}, fmt.Errorf("reading the last merge of pull request #%d: %w", pr.Number, err)
	}
	defer rows.Close()
	var last time.Time
	for rows.Next() {
		var kind, errText, queued, merged string
		var raw sql.NullString
		if err := rows.Scan(&kind, &errText, &raw, &queued, &merged); err != nil {
			return time.Time{}, fmt.Errorf("reading the last merge of pull request #%d: %w", pr.Number, err)
		}
		at, err := wmParseNullTime(raw)
		if err != nil {
			return time.Time{}, fmt.Errorf("reading the last merge of pull request #%d: %w", pr.Number, err)
		}
		if at == nil {
			continue
		}
		if kind == "guard" {
			*at = at.Add(-GuardPassFor)
		} else {
			since := cmp.Or(merged, queued)
			if _, called, ok := strings.Cut(errText, " at "); ok && strings.HasPrefix(errText, WatchmanMergeCallPrefix) {
				since = called
			}
			t, err := time.Parse(time.RFC3339, since)
			if err != nil {
				if t, err = time.Parse(time.RFC3339, queued); err != nil {
					return time.Time{}, fmt.Errorf("reading the last merge of pull request #%d: %w", pr.Number, err)
				}
			}
			if t.Before(*at) {
				*at = t
			}
		}
		if at.After(last) {
			last = *at
		}
	}
	if err := rows.Err(); err != nil {
		return time.Time{}, fmt.Errorf("reading the last merge of pull request #%d: %w", pr.Number, err)
	}
	return last, nil
}
