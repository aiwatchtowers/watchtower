package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"
)

// A project's Watchman settings (00223, spec 2026-12-08-watchman-settings-design.md
// §4): one row per (workbench, key), a missing row is the key's default.
// Nothing is cached: every reader goes through WatchmanEffectiveSettings. Who
// merges a piece of work is WatchmanMergeRuleOn, which adds the goal's own rule.

// WatchmanProjectSettingKeys lists every project setting and its values,
// strictest first. A missing row is the key's default
// (watchmanProjectSettingDefault); a stored value not listed
// reads as the strictest. The list lives here, not in internal/watchman (which
// imports db); watchman.ProjectSettingKeys is this map.
var WatchmanProjectSettingKeys = map[string][]string{
	"auto_merge":    {"off", "umbrella", "all"},
	"review_design": {"me", "watchman"},
	"review_spec":   {"me", "watchman"},
	"review_plan":   {"me", "watchman"},
	"checkin_every": {"off", "6h", "4h", "3h", "2h", "1h", "30m", "15m"},
	// How many sessions of one goal run at once (WatchmanParallelSessions).
	"parallel_sessions": {"1", "2", "3", "4", "5", "6"},
}

// WatchmanReviewKeys maps the document type to the setting that says who
// approves it (spec 2026-12-10-watchman-checkpoints-design.md §1).
var WatchmanReviewKeys = map[string]string{"design": "review_design", "spec": "review_spec", "plan": "review_plan"}

// watchmanReviewOrder is the order the keys are listed and checked in.
var watchmanReviewOrder = []string{"review_design", "review_spec", "review_plan"}

// The refusals of a hand-over on a project without its review choices, worded
// as the owner reads them.
var (
	// ErrAutoMergeUnset: a new hand-over on a project that has not chosen who
	// merges, and does not choose it either.
	ErrAutoMergeUnset = errors.New("Choose who merges first") //nolint:staticcheck // ST1005: shown to the owner as is
	// ErrReviewsUnset: a choice is neither stored nor given.
	ErrReviewsUnset = errors.New("Choose who approves the design, the spec and the plan first") //nolint:staticcheck // ST1005: shown to the owner as is
	// ErrReviewsChanged: the project stored another choice than the one given.
	ErrReviewsChanged = errors.New("Who approves was set elsewhere. Check it, then hand over again") //nolint:staticcheck // ST1005: shown to the owner as is
)

// watchmanProjectSettingDefault is each key's value when its row is missing:
// auto_merge all (D5), every review Watchman's (C7), today's behaviour, and
// a check-in every 30m (spec 2026-12-29-watchman-manager-design.md §2.3, D11)
// and three sessions of a goal at once (§4.1, D13 there).
var watchmanProjectSettingDefault = map[string]string{
	"auto_merge":        "all",
	"review_design":     "watchman",
	"review_spec":       "watchman",
	"review_plan":       "watchman",
	"checkin_every":     "30m",
	"parallel_sessions": "3",
}

// The pre-fill hints of the setup card (D6; the mockup's copy).
const (
	watchmanPreFillArmedHint = "Now: Watchman merges everything, as before. Pick another and Save to change it."
	watchmanPreFillLastHint  = "Pre-filled from your last project. Skip it and the first hand-over asks. Anything else — tell it in the chat below."
	watchmanPreFillFirstHint = "Skip it and the first hand-over asks. Anything else — tell it in the chat below."
)

// The hints of the reviews' pre-fill.
const (
	watchmanReviewArmedHint = "Now: Watchman approves all three, as before."
	watchmanReviewLastHint  = "Pre-filled from your last project."
	watchmanReviewFirstHint = "All three are yours until you change them."
)

// ValidWatchmanProjectSetting refuses a key or a value that is not listed.
func ValidWatchmanProjectSetting(key, value string) error {
	vals, ok := WatchmanProjectSettingKeys[key]
	if !ok {
		return fmt.Errorf("unknown Watchman setting %q", key)
	}
	if !slices.Contains(vals, value) {
		return fmt.Errorf("setting %s of Watchman takes %v, not %q", key, vals, value)
	}
	return nil
}

// WatchmanSettingRank is value's place in key's list, strictest 0; a missing
// row ("") is the default's place and an unlisted value the strictest. ok is
// false for an unknown key.
func WatchmanSettingRank(key, value string) (rank int, ok bool) {
	vals, ok := WatchmanProjectSettingKeys[key]
	if !ok {
		return 0, false
	}
	if value == "" {
		value = watchmanProjectSettingDefault[key]
	}
	if i := slices.Index(vals, value); i >= 0 {
		return i, true
	}
	return 0, true
}

// effectiveWatchmanValue is a stored value as it is read: an unlisted one is
// the key's strictest.
func effectiveWatchmanValue(key, stored string) string {
	vals := WatchmanProjectSettingKeys[key]
	if slices.Contains(vals, stored) {
		return stored
	}
	return vals[0]
}

// WatchmanParallelSessions is workbenchID's parallel_sessions through q: how
// many live sessions a goal of it may have when Watchman starts one more. A
// workbench with no row (0, a target with no project, included) has the
// default; a stored value not listed reads as the strictest, 1.
func (db *DB) WatchmanParallelSessions(ctx context.Context, q Querier, workbenchID int64) (int, error) {
	return watchmanParallelSessionsIn(ctx, q, workbenchID)
}

// WatchmanGoalSessionsIn is what a wake is counted by, read through q: the root
// sessions bound to goal or anywhere in its subtree, finished ones included (a
// finished one the owner opened again runs), and the parallel_sessions of
// goal's workbench.
func WatchmanGoalSessionsIn(ctx context.Context, q Querier, goal int64) (ids []int64, limit int, err error) {
	workbench, err := targetWorkbenchOn(ctx, q, goal)
	if err != nil {
		return nil, 0, err
	}
	if limit, err = watchmanParallelSessionsIn(ctx, q, workbench); err != nil {
		return nil, 0, err
	}
	ids, err = readSessionIDs(ctx, q, watchmanTreeCTE+` SELECT ts.id FROM terminal_sessions ts
		WHERE ts.target_id IN (SELECT id FROM down) AND ts.`+NotDeletingSQL+` AND ts.kind <> 'shell'
			AND ts.parent_session_id IS NULL
		ORDER BY ts.id`, goal)
	return ids, limit, err
}

func watchmanParallelSessionsIn(ctx context.Context, q Querier, workbenchID int64) (int, error) {
	stored := watchmanProjectSettingDefault["parallel_sessions"]
	err := q.QueryRowContext(ctx, `SELECT value FROM watchman_project_settings WHERE workbench_id = ? AND key = 'parallel_sessions'`,
		workbenchID).Scan(&stored)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("reading parallel_sessions of workbench %d: %w", workbenchID, err)
	}
	n, err := strconv.Atoi(effectiveWatchmanValue("parallel_sessions", stored))
	if err != nil {
		return 0, fmt.Errorf("reading parallel_sessions of workbench %d: %w", workbenchID, err)
	}
	return n, nil
}

// WatchmanSetting is one key's value and where it comes from: project (a
// stored row) or default (none).
type WatchmanSetting struct {
	Value, Source string
}

// WatchmanSettings is a project's Watchman settings as the screens and the
// merge job read them.
type WatchmanSettings struct {
	// Values has every listed key.
	Values map[string]WatchmanSetting
	// LastSaved is auto_merge of the newest stored row of any project ("" =
	// none saved yet), read as WatchmanEffectiveSettings reads a value.
	LastSaved string
	// Armed: the workbench has an armed session (not being deleted) or target.
	Armed bool
	// PreFill and PreFillHint are the setup card's merge choice and its hint
	// (D6), computed once here so the Mac and the phone agree.
	PreFill, PreFillHint string
	// ReviewPreFill is the choice each review key is shown with, by key, and
	// ReviewPreFillHint says where those of the unset keys come from ("" when
	// all three are stored).
	ReviewPreFill     map[string]string
	ReviewPreFillHint string
	// ReviewLastSaved is LastSaved of the review keys, by key; no entry = no
	// project saved one.
	ReviewLastSaved map[string]string
}

// WatchmanEffectiveSettings reads workbenchID's settings through q (a *DB or
// a caller's transaction). A workbench that does not exist is
// ErrWorkbenchNotFound, never the defaults.
func WatchmanEffectiveSettings(q Querier, workbenchID int64) (WatchmanSettings, error) {
	ctx := context.Background()
	var exists bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM projects WHERE id = ?)`, workbenchID).Scan(&exists); err != nil {
		return WatchmanSettings{}, fmt.Errorf("reading workbench %d: %w", workbenchID, err)
	}
	if !exists {
		return WatchmanSettings{}, fmt.Errorf("workbench %d: %w", workbenchID, ErrWorkbenchNotFound)
	}
	out := WatchmanSettings{Values: make(map[string]WatchmanSetting, len(WatchmanProjectSettingKeys))}
	for key, def := range watchmanProjectSettingDefault {
		out.Values[key] = WatchmanSetting{Value: def, Source: "default"}
	}
	rows, err := q.QueryContext(ctx, `SELECT key, value FROM watchman_project_settings WHERE workbench_id = ?`, workbenchID)
	if err != nil {
		return WatchmanSettings{}, fmt.Errorf("reading the Watchman settings of workbench %d: %w", workbenchID, err)
	}
	defer rows.Close()
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return WatchmanSettings{}, fmt.Errorf("reading the Watchman settings of workbench %d: %w", workbenchID, err)
		}
		if _, listed := WatchmanProjectSettingKeys[key]; listed {
			out.Values[key] = WatchmanSetting{Value: effectiveWatchmanValue(key, value), Source: "project"}
		}
	}
	if err := rows.Err(); err != nil {
		return WatchmanSettings{}, fmt.Errorf("reading the Watchman settings of workbench %d: %w", workbenchID, err)
	}
	last, err := lastSavedWatchmanSettings(ctx, q)
	if err != nil {
		return WatchmanSettings{}, err
	}
	out.LastSaved = last["auto_merge"]
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM watchman_arming a WHERE
			(a.scope = 'session' AND a.ref_id IN (SELECT id FROM terminal_sessions WHERE project_id = ?1 AND `+NotDeletingSQL+`))
			OR (a.scope = 'target' AND a.ref_id IN (SELECT id FROM targets WHERE project_id = ?1)))`,
		workbenchID).Scan(&out.Armed); err != nil {
		return WatchmanSettings{}, fmt.Errorf("reading the arming of workbench %d: %w", workbenchID, err)
	}
	switch {
	case out.Armed && out.Values["auto_merge"].Source == "default":
		out.PreFill, out.PreFillHint = "all", watchmanPreFillArmedHint
	case out.LastSaved != "":
		out.PreFill, out.PreFillHint = out.LastSaved, watchmanPreFillLastHint
	default:
		out.PreFill, out.PreFillHint = "umbrella", watchmanPreFillFirstHint
	}
	out.preFillReviews(last)
	return out, nil
}

// WatchmanAutoMerge is workbenchID's effective auto_merge: off, umbrella or all.
// It is the project's setting alone; whether a merge is Watchman's is
// WatchmanEffectiveMerge's to say (TestMergeMode_OneReader).
func (db *DB) WatchmanAutoMerge(workbenchID int64) (string, error) {
	s, err := WatchmanEffectiveSettings(db, workbenchID)
	if err != nil {
		return "", fmt.Errorf("reading auto_merge: %w", err)
	}
	return s.Values["auto_merge"].Value, nil
}

// lastSavedWatchmanSettings is each key's newest stored value of any project,
// as it is read; no entry = none saved.
func lastSavedWatchmanSettings(ctx context.Context, q Querier) (map[string]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT key, value FROM watchman_project_settings ORDER BY updated_at DESC, rowid DESC`)
	if err != nil {
		return nil, fmt.Errorf("reading the last saved Watchman settings: %w", err)
	}
	defer rows.Close()
	last := map[string]string{}
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return nil, fmt.Errorf("reading the last saved Watchman settings: %w", err)
		}
		_, listed := WatchmanProjectSettingKeys[key]
		if _, newer := last[key]; listed && !newer {
			last[key] = effectiveWatchmanValue(key, value)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading the last saved Watchman settings: %w", err)
	}
	return last, nil
}

// preFillReviews fills the review fields from s.Values, s.Armed and the last
// saved values: a key's own value, else Watchman while the project has work
// handed over (pressing Hand over must not change how it is treated, C10),
// else the last project's choice, else the owner.
func (s *WatchmanSettings) preFillReviews(last map[string]string) {
	s.ReviewPreFill, s.ReviewLastSaved = map[string]string{}, map[string]string{}
	for _, key := range watchmanReviewOrder {
		saved, ok := last[key]
		if ok {
			s.ReviewLastSaved[key] = saved
		}
		switch own := s.Values[key]; {
		case own.Source == "project":
			s.ReviewPreFill[key] = own.Value
		case s.Armed:
			s.ReviewPreFill[key], s.ReviewPreFillHint = "watchman", watchmanReviewArmedHint
		case ok:
			s.ReviewPreFill[key], s.ReviewPreFillHint = saved, watchmanReviewLastHint
		default:
			s.ReviewPreFill[key] = "me"
			if s.ReviewPreFillHint == "" {
				s.ReviewPreFillHint = watchmanReviewFirstHint
			}
		}
	}
}

// storedWatchmanReviews is workbenchID's stored review choices by key, as they
// are read.
func storedWatchmanReviews(q Querier, workbenchID int64) (map[string]string, error) {
	rows, err := q.QueryContext(context.Background(), `SELECT key, value FROM watchman_project_settings WHERE workbench_id = ?`, workbenchID)
	if err != nil {
		return nil, fmt.Errorf("reading who approves on workbench %d: %w", workbenchID, err)
	}
	defer rows.Close()
	stored := map[string]string{}
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return nil, fmt.Errorf("reading who approves on workbench %d: %w", workbenchID, err)
		}
		if slices.Contains(watchmanReviewOrder, key) {
			stored[key] = effectiveWatchmanValue(key, value)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading who approves on workbench %d: %w", workbenchID, err)
	}
	return stored, nil
}

// MissingWatchmanReviews lists the review keys workbenchID has no row for, in
// the order design, spec, plan.
func MissingWatchmanReviews(q Querier, workbenchID int64) ([]string, error) {
	stored, err := storedWatchmanReviews(q, workbenchID)
	if err != nil {
		return nil, err
	}
	var missing []string
	for _, key := range watchmanReviewOrder {
		if _, ok := stored[key]; !ok {
			missing = append(missing, key)
		}
	}
	return missing, nil
}

// StoreWatchmanReviews makes sure, in a new hand-over's transaction, that
// workbenchID has all three review choices: one without a row is stored from
// given (by key), or refused with ErrReviewsUnset when given lacks it; a stored
// one is never written, and one that given contradicts is ErrReviewsChanged. A
// refusal writes nothing.
func StoreWatchmanReviews(tx *sql.Tx, workbenchID int64, given map[string]string, now time.Time) error {
	missing, err := CheckWatchmanReviews(tx, workbenchID, given)
	if err != nil {
		return err
	}
	for _, key := range missing {
		if _, err := SetWatchmanProjectSetting(tx, workbenchID, key, given[key], now); err != nil {
			return err
		}
	}
	return nil
}

// CheckWatchmanReviews is StoreWatchmanReviews without the writes: its
// refusals, or the keys it would store from given.
func CheckWatchmanReviews(q Querier, workbenchID int64, given map[string]string) (missing []string, err error) {
	for key, value := range given {
		if !slices.Contains(watchmanReviewOrder, key) {
			return nil, fmt.Errorf("%q does not say who approves a document", key)
		}
		if err := ValidWatchmanProjectSetting(key, value); err != nil {
			return nil, err
		}
	}
	stored, err := storedWatchmanReviews(q, workbenchID)
	if err != nil {
		return nil, err
	}
	for _, key := range watchmanReviewOrder {
		was, isStored := stored[key]
		value, isGiven := given[key]
		switch {
		case !isStored && !isGiven:
			return nil, ErrReviewsUnset
		case !isStored:
			missing = append(missing, key)
		case isGiven && value != was:
			return nil, ErrReviewsChanged
		}
	}
	return missing, nil
}

// validWatchmanWrite checks a write of value to key; "" (delete the row) needs
// a listed key only.
func validWatchmanWrite(key, value string) error {
	if value == "" {
		if _, ok := WatchmanProjectSettingKeys[key]; !ok {
			return fmt.Errorf("unknown Watchman setting %q", key)
		}
		return nil
	}
	return ValidWatchmanProjectSetting(key, value)
}

// SetWatchmanProjectSetting writes one key of workbenchID through q; value ""
// deletes the row (the default returns). prev is the stored value before ("" =
// no row), what an undo writes back. The read and the write share one
// transaction: q's own when it is a *sql.Tx, else a new BEGIN IMMEDIATE one.
// now stamps updated_at.
func SetWatchmanProjectSetting(q Querier, workbenchID int64, key, value string, now time.Time) (prev string, err error) {
	if err := validWatchmanWrite(key, value); err != nil {
		return "", err
	}
	ctx := context.Background()
	err = inTx(q, func(q Querier) error {
		switch err := q.QueryRowContext(ctx, `SELECT value FROM watchman_project_settings WHERE workbench_id = ? AND key = ?`,
			workbenchID, key).Scan(&prev); {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return fmt.Errorf("reading Watchman setting %s of workbench %d: %w", key, workbenchID, err)
		}
		var err error
		if value == "" {
			_, err = q.ExecContext(ctx, `DELETE FROM watchman_project_settings WHERE workbench_id = ? AND key = ?`, workbenchID, key)
		} else {
			_, err = q.ExecContext(ctx, `INSERT INTO watchman_project_settings (workbench_id, key, value, updated_at) VALUES (?, ?, ?, ?)
				ON CONFLICT(workbench_id, key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
				workbenchID, key, value, wmNanoTime(now))
		}
		if err != nil {
			return fmt.Errorf("writing Watchman setting %s of workbench %d: %w", key, workbenchID, err)
		}
		if key == "checkin_every" {
			return retimeWatchmanCheckins(ctx, q, workbenchID, prev, value, now)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return prev, nil
}

// inTx runs fn in one transaction: q itself when it is a *sql.Tx (the
// caller's), (*DB).WithTx on a *DB, else a new one on a *sql.DB (BEGIN
// IMMEDIATE, see db.Open). Any other Querier is refused rather than run
// without one.
func inTx(q Querier, fn func(Querier) error) error {
	var sqlDB *sql.DB
	switch q := q.(type) {
	case *sql.Tx:
		return fn(q)
	case *DB:
		return q.WithTx(func(tx *sql.Tx) error { return fn(tx) })
	case *sql.DB:
		sqlDB = q
	default:
		return fmt.Errorf("no transaction on a %T", q)
	}
	tx, err := sqlDB.Begin()
	if err != nil {
		return fmt.Errorf("beginning transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// SetWatchmanProjectSettingIf writes value only while the stored value is
// still expect ("" = no row; value "" deletes it) — an undo that must not
// overwrite a newer change (D8). applied is false when it was not expect.
func SetWatchmanProjectSettingIf(q Querier, workbenchID int64, key, expect, value string, now time.Time) (applied bool, err error) {
	if err := validWatchmanWrite(key, value); err != nil {
		return false, err
	}
	ctx := context.Background()
	stamp := wmNanoTime(now)
	err = inTx(q, func(q Querier) error {
		var res sql.Result
		var err error
		switch {
		case expect == "" && value == "":
			var n int
			if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM watchman_project_settings WHERE workbench_id = ? AND key = ?`,
				workbenchID, key).Scan(&n); err != nil {
				return fmt.Errorf("reading Watchman setting %s of workbench %d: %w", key, workbenchID, err)
			}
			applied = n == 0
			return nil
		case expect == "":
			res, err = q.ExecContext(ctx, `INSERT INTO watchman_project_settings (workbench_id, key, value, updated_at) VALUES (?, ?, ?, ?)
				ON CONFLICT(workbench_id, key) DO NOTHING`, workbenchID, key, value, stamp)
		case value == "":
			res, err = q.ExecContext(ctx, `DELETE FROM watchman_project_settings WHERE workbench_id = ? AND key = ? AND value = ?`,
				workbenchID, key, expect)
		default:
			res, err = q.ExecContext(ctx, `UPDATE watchman_project_settings SET value = ?, updated_at = ?
				WHERE workbench_id = ? AND key = ? AND value = ?`, value, stamp, workbenchID, key, expect)
		}
		if err != nil {
			return fmt.Errorf("writing Watchman setting %s of workbench %d: %w", key, workbenchID, err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("writing Watchman setting %s of workbench %d: %w", key, workbenchID, err)
		}
		if applied = n > 0; applied && key == "checkin_every" {
			return retimeWatchmanCheckins(ctx, q, workbenchID, expect, value, now)
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	return applied, nil
}
