package workbenchfolders

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"watchtower/internal/db"
)

// LiveBenchSessions counts the session host's live runs of workbench
// workbenchID's agent rows (advisory; see Merge).
type LiveBenchSessions func(ctx context.Context, workbenchID int64) (int, error)

// MergeReport is what a merge moved, and where the devpack is reinstalled
// with the surviving bench's id after the commit.
type MergeReport struct {
	// MovedFolders are the merged bench's live folders as they now are on
	// the surviving bench (renamed when a name clashed); never nil.
	MovedFolders []db.WorkbenchFolder
	// Targets is how many targets moved.
	Targets int
	// Reinstall is every moved live folder, then every linked worktree of
	// one of them that the merged bench's agent sessions ran in or reported
	// and that is still on disk (spec §6.13); never nil. Nothing else: a
	// repository outside the bench is never written.
	Reinstall []string
	// ClosedActions are the chat proposals the merge closed
	// (closeChatProposals); the approval hook has been told of each.
	ClosedActions []int64
	// GoalMerged is what became of the merged bench's Watchman project
	// goal (moveWatchmanGoal): GoalMoved, GoalAppended, or "" when it had
	// none.
	GoalMerged string
}

// MergeReport.GoalMerged values.
const (
	// GoalMoved: the surviving bench had no goal; the merged bench's row is
	// now its.
	GoalMoved = "moved"
	// GoalAppended: the merged bench's goal was appended to the surviving
	// bench's under goalMergeLabel.
	GoalAppended = "appended"
)

// mergeOp is what a merge does with one table's rows of the merged bench.
type mergeOp int

const (
	// opMove re-keys the rows to the surviving bench.
	opMove mergeOp = iota
	// opDedupe re-keys them, dropping a row whose unique key the surviving
	// bench already holds (its own row is kept).
	opDedupe
	// opDrop deletes them.
	opDrop
	// opCustom runs mergeTable.apply.
	opCustom
)

// mergeTable is one table keyed by the merged bench's id: column is the key
// column, op what the merge does with the rows (apply for opCustom), inside
// the merge transaction.
type mergeTable struct {
	table, column string
	op            mergeOp
	apply         func(ctx context.Context, tx *sql.Tx, m *merger) error
}

// mergeTables is every table keyed by a workbench id — a foreign key to
// projects, or a project_id/workbench_id column
// (TestMergeCoversEveryWorkbenchKeyedTable fails on one missing). Order
// matters: the folders move first (the rows naming the merged bench's home
// folder by NULL are pinned to it on their way), the targets before the
// board columns they point at are dropped.
var mergeTables = []mergeTable{
	{table: "workbench_folders", column: "workbench_id", op: opCustom, apply: moveFolders},
	{table: "targets", column: "project_id", op: opCustom, apply: moveTargets},
	// B's columns go; its targets land in A's first column of their status
	// (PROJ-19: board_column_id NULL).
	{table: "workbench_board_columns", column: "project_id", op: opDrop},
	{table: "workbench_folder_declines", column: "workbench_id", op: opDrop},
	{table: "project_sources", column: "project_id", op: opDedupe},
	{table: "project_target_images", column: "project_id", op: opMove},
	{table: "project_comments", column: "project_id", op: opMove},
	{table: "terminal_sessions", column: "project_id", op: opCustom, apply: pinHomeThenMove("terminal_sessions", "workbench_folder_id", "")},
	{table: "owner_asks", column: "project_id", op: opCustom, apply: moveAsks},
	{table: "coach_proposals", column: "workbench_id", op: opMove},
	// The decisions journal (00219, SDEC-02): rows are re-keyed, never dropped; the
	// unique key (session_id, decision) has no workbench_id, so no clash.
	{table: "session_decisions", column: "workbench_id", op: opMove},
	// Keyed by folder too (00209): B's folders came along, so no clash.
	{table: "workbench_pr_states", column: "project_id", op: opMove},
	{table: "review_reviewer_threads", column: "project_id", op: opMove},
	{table: "automations", column: "project_id", op: opCustom, apply: moveAutomations},
	// The push queue (00275): the key is the recipe's path, so no clash; what is
	// known about main (pushed_blob) comes along.
	{table: "automation_pushes", column: "workbench_id", op: opMove},
	{table: "review_rounds", column: "project_id", op: opMove},
	{table: "review_notes", column: "project_id", op: opMove},
	// Caches keyed by content: the surviving bench's copy stays.
	{table: "review_overviews", column: "project_id", op: opDedupe},
	{table: "review_overview_parts", column: "project_id", op: opDedupe},
	{table: "review_lessons", column: "project_id", op: opMove},
	{table: "instruction_suggestions", column: "workbench_id", op: opMove},
	// No foreign key: re-keyed explicitly, or it would point at nothing.
	{table: "permission_requests", column: "workbench_id", op: opMove},
	{table: "session_messages", column: "workbench_id", op: opMove},
	{table: "agent_log_sessions", column: "project_id", op: opMove},
	// The agent bus (00236): posts and wakes re-key; a claim whose key the
	// surviving bench already holds is dropped (its holder wins); the wake
	// switch keeps the stricter. channel_cursors is session-keyed and moves
	// with the sessions.
	{table: "channel_posts", column: "workbench_id", op: opMove},
	// A goal's Watchman cursors (00278), rewound first (rewindChannelCursors);
	// the key has no workbench_id, so no clash.
	{table: "watchman_channel_cursors", column: "workbench_id", op: opMove},
	{table: "session_wakes", column: "workbench_id", op: opMove},
	{table: "session_claims", column: "workbench_id", op: opDedupe},
	{table: "workbench_bus_settings", column: "workbench_id", op: opCustom, apply: stricterBusSettings},
	// Watchman (00198..00207): the twin's items and backtests move with the
	// sessions they are of; learned state keyed by a unique key keeps the
	// surviving bench's row on a clash; B's per-source cursors go (they
	// index B's sources, and A's own cursors carry on).
	{table: "watchman_workbenches", column: "workbench_id", op: opDedupe},
	{table: "watchman_precedents", column: "workbench_id", op: opDedupe},
	{table: "watchman_skipped_keys", column: "workbench_id", op: opDedupe},
	{table: "watchman_profile", column: "workbench_id", op: opDedupe},
	{table: "watchman_cursors", column: "workbench_id", op: opDrop},
	{table: "watchman_backtests", column: "workbench_id", op: opMove},
	// What the owner wrote and what the approvals had read (00291): the keys have
	// no workbench_id, so no clash; the lines are keyed by session.
	{table: "watchman_owner_sessions", column: "workbench_id", op: opMove},
	{table: "watchman_owner_reads", column: "workbench_id", op: opMove},
	// The Now paragraph is rebuilt from the merged state: B's is dropped (00225).
	{table: "orchestrator_now", column: "workbench_id", op: opDrop},
	// The project's settings (00223): the stricter of the two was written onto
	// the surviving bench first (stricterWatchmanSettings), so its row stays;
	// a lone review left to Watchman and a lone parallel_sessions above the
	// default are gone by now.
	{table: "watchman_project_settings", column: "workbench_id", op: opDedupe},
	// Worktree cleanup cache folders (00235): B's rows move; on a path both
	// store (without case) the owner's row wins, else the surviving bench's
	// (ownerCacheFoldersThenDedupe). The stricter cleanup mode was written
	// onto the survivor first (stricterWorktreeCleanup).
	{table: "workbench_cache_folders", column: "workbench_id", op: opCustom, apply: ownerCacheFoldersThenDedupe},
	// A merge item's NULL folder means B's home, as a target's does
	// (#2568 X3).
	{table: "watchman_items", column: "workbench_id", op: opCustom, apply: pinWatchmanItemsThenMove},
}

// mergeStepHook, when set (tests only), runs before each table's step; its
// error fails the merge — the "crash mid-move" injection (spec §7).
var mergeStepHook func(table string) error

// rollupTrigger is PROJ-05's status rollup on a target's move. A merge moves
// whole trees whose statuses already agree, but the trigger fires per row
// and would re-derive a parent from the part of its children moved so far;
// the merge drops it for its one UPDATE and re-creates it from its stored
// text, inside the transaction.
const rollupTrigger = "targets_project_status_rollup_au"

// merger is one merge's state inside its transaction.
type merger struct {
	d          *db.DB
	from, into int64
	// afterCommit runs once the merge committed (the approval hook of the
	// chat proposals it closed).
	afterCommit []func()
	fromName    string
	intoName    string
	// fromHome is the merged bench's home folder: its rows that name it by
	// NULL are pinned to it before they move (on the surviving bench NULL
	// means that bench's own home).
	fromHome int64
	// folders is every folder row the merged bench had, as moved.
	folders []db.WorkbenchFolder
	report  *MergeReport
	// fromGoal and intoGoal are the benches' Watchman project goals ("" =
	// none), read before the first write (readWatchmanGoals).
	fromGoal, intoGoal string
}

// Merge merges workbench from into workbench into (spec §6.13; PROJ-09 as
// amended by ask #1548). One BEGIN IMMEDIATE transaction re-counts from's
// live sessions — sessions_running refuses the merge and writes nothing —
// moves every row keyed by from's id (mergeTables) and deletes from's
// projects row: all of it or nothing. The reinstall and the re-index run
// after it, in the caller, which holds the folder lock (LockPath) from
// before this call. live (nil = no host) is the host's count, asked before
// the transaction; inside it the rows that may have started since count
// too, as in Remove.
func Merge(ctx context.Context, d *db.DB, from, into int64, live LiveBenchSessions) (MergeReport, error) {
	if from == into {
		return MergeReport{}, &Refusal{Code: CodeAlreadyHere, Detail: "a workbench cannot be merged into itself."}
	}
	hostCount, asked := 0, false
	var snap liveSnapshot
	if live != nil {
		// Taken before the host is asked: a start (a new row) or a resume
		// (its row touched) after it is what the recount catches.
		var err error
		if snap, err = takeLiveSnapshot(ctx, d); err != nil {
			return MergeReport{}, err
		}
		if n, err := live(ctx, from); err == nil {
			hostCount, asked = n, true
		}
	}
	report := MergeReport{MovedFolders: []db.WorkbenchFolder{}, Reinstall: []string{}}
	var cwds []string
	var m *merger
	err := withTx(ctx, d, func(tx *sql.Tx) error {
		m = &merger{d: d, from: from, into: into, report: &report}
		if err := tx.QueryRowContext(ctx, `SELECT name FROM projects WHERE id = ?`, into).Scan(&m.intoName); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("workbench %d: %w", into, db.ErrWorkbenchNotFound)
			}
			return fmt.Errorf("reading workbench %d: %w", into, err)
		}
		if err := tx.QueryRowContext(ctx, `SELECT name FROM projects WHERE id = ?`, from).Scan(&m.fromName); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("workbench %d: %w", from, db.ErrWorkbenchNotFound)
			}
			return fmt.Errorf("reading workbench %d: %w", from, err)
		}
		running, err := countBenchLiveRows(ctx, tx, from, asked, snap)
		if err != nil {
			return err
		}
		if n := max(hostCount, running); n > 0 {
			return &Refusal{Code: CodeSessionsRunning, Detail: strconv.Itoa(n), OtherBench: &db.Workbench{ID: from, Name: m.fromName}}
		}
		if err := tx.QueryRowContext(ctx, `SELECT f.id FROM workbench_folders f JOIN projects p ON p.id = f.workbench_id
			WHERE f.workbench_id = ?
			ORDER BY (f.removed_at IS NULL AND f.folder_path = p.folder_path COLLATE NOCASE) DESC, f.position, f.id
			LIMIT 1`, from).Scan(&m.fromHome); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return &Refusal{Code: CodeNotFound, Detail: fmt.Sprintf("workbench %d has no folder.", from)}
			}
			return fmt.Errorf("reading the home folder of workbench %d: %w", from, err)
		}
		if cwds, err = sessionCwds(ctx, tx, from); err != nil {
			return err
		}
		// Read and checked before the first write: goal_too_long refuses
		// the merge with nothing moved.
		if err := m.readWatchmanGoals(ctx, tx); err != nil {
			return err
		}
		if err := stricterWatchmanSettings(ctx, tx, from, into); err != nil {
			return fmt.Errorf("merging the Watchman settings of workbench %d: %w", from, err)
		}
		if err := stricterWorktreeCleanup(ctx, tx, from, into); err != nil {
			return fmt.Errorf("merging the worktree cleanup mode of workbench %d: %w", from, err)
		}
		// Before anything moves: each session still names its own bench.
		if err := rewindChannelCursors(ctx, tx, m); err != nil {
			return fmt.Errorf("rewinding the channel cursors of workbench %d: %w", from, err)
		}
		for _, t := range mergeTables {
			if mergeStepHook != nil {
				if err := mergeStepHook(t.table); err != nil {
					return err
				}
			}
			if err := t.run(ctx, tx, m); err != nil {
				return fmt.Errorf("merging %s of workbench %d: %w", t.table, from, err)
			}
		}
		if mergeStepHook != nil {
			if err := mergeStepHook(chatContextsStep); err != nil {
				return err
			}
		}
		if err := reKeyChats(ctx, tx, m); err != nil {
			return fmt.Errorf("re-keying the chats of workbench %d: %w", from, err)
		}
		if mergeStepHook != nil {
			if err := mergeStepHook(watchmanGoalStep); err != nil {
				return err
			}
		}
		if err := moveWatchmanGoal(ctx, tx, m); err != nil {
			return fmt.Errorf("merging the Watchman goal of workbench %d: %w", from, err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM projects WHERE id = ?`, from); err != nil {
			return fmt.Errorf("deleting workbench %d: %w", from, err)
		}
		return nil
	})
	if err != nil {
		return MergeReport{}, err
	}
	// After the commit, outside the transaction: Needs approval drops them.
	for _, notify := range m.afterCommit {
		notify()
	}
	report.Reinstall = reinstallPlaces(report.MovedFolders, cwds)
	return report, nil
}

// stricterWatchmanSettings writes from's Watchman setting onto into for each
// key both benches store where from's is stricter, so the opDedupe that
// follows keeps the stricter one: a merge never lets Watchman do more (D15).
// Both are stored rows, ranked as stored: "" or an unlisted value reads as the
// strictest. The row keeps from's updated_at — a merge is not a save, so it
// must not become the last saved value. A key only from stores moves with the
// dedupe, though into's missing row is not the loosest for every key: a
// missing auto_merge or review row means the owner did not choose yet, which
// a new hand-over asks for (decision 53, WATCHMAN-09). A review left to
// Watchman is dropped for that reason, and so is a lone auto_merge "all"
// (Watchman merges everything): the surviving bench is asked again (ask
// #2360). A lone "off" or "umbrella" still moves. A lone parallel_sessions
// above the default is dropped too: the survivor ran the default many, and a
// merge lets Watchman run no more. Not covered, a named exception to D15: a
// lone checkin_every shorter than the default (15m) still moves, so the
// survivor's goals get their reports more often than before the merge.
func stricterWatchmanSettings(ctx context.Context, tx *sql.Tx, from, into int64) error {
	rows, err := tx.QueryContext(ctx, `SELECT f.key, f.value, f.updated_at, i.value FROM watchman_project_settings f
		JOIN watchman_project_settings i ON i.workbench_id = ? AND i.key = f.key
		WHERE f.workbench_id = ?`, into, from)
	if err != nil {
		return err
	}
	defer rows.Close()
	type pick struct{ key, value, at string }
	var picks []pick
	for rows.Next() {
		var key, fromV, fromAt, intoV string
		if err := rows.Scan(&key, &fromV, &fromAt, &intoV); err != nil {
			return err
		}
		vals, listed := db.WatchmanProjectSettingKeys[key]
		fromRank, intoRank := max(slices.Index(vals, fromV), 0), max(slices.Index(vals, intoV), 0)
		if listed && fromRank < intoRank {
			// The value as read: a garbled one lands as the strictest listed.
			picks = append(picks, pick{key, vals[fromRank], fromAt})
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	// Free the connection's read before the writes below.
	if err := rows.Close(); err != nil {
		return err
	}
	for _, p := range picks {
		if _, err := tx.ExecContext(ctx, `UPDATE watchman_project_settings SET value = ?, updated_at = ?
			WHERE workbench_id = ? AND key = ?`, p.value, p.at, into, p.key); err != nil {
			return err
		}
	}
	type setting struct{ key, value string }
	lone := []setting{{"auto_merge", "all"}}
	for _, key := range db.WatchmanReviewKeys {
		lone = append(lone, setting{key, "watchman"})
	}
	def, _ := db.WatchmanSettingRank("parallel_sessions", "")
	for _, value := range db.WatchmanProjectSettingKeys["parallel_sessions"][def+1:] {
		lone = append(lone, setting{"parallel_sessions", value})
	}
	for _, l := range lone {
		if _, err := tx.ExecContext(ctx, `DELETE FROM watchman_project_settings
			WHERE workbench_id = ?1 AND key = ?2 AND value = ?4
				AND NOT EXISTS (SELECT 1 FROM watchman_project_settings i WHERE i.workbench_id = ?3 AND i.key = ?2)`, from, l.key, into, l.value); err != nil {
			return err
		}
	}
	return nil
}

// rewindChannelCursors rewinds, for every session of either bench, its cursor
// on a channel the other bench has posts in to just before the oldest of
// them: once both benches' posts share the channel, a cursor past the
// session's own newest post must not hide the other bench's older ones. A
// channel only one side had keeps its cursor. The goals' Watchman cursors
// (00278) rewind by the same rule, on the workbench each was read on. Merge
// runs it before the posts, the sessions and the goals' cursors move
// (channel_cursors is session-keyed and not in mergeTables).
func rewindChannelCursors(ctx context.Context, tx *sql.Tx, m *merger) error {
	_, err := tx.ExecContext(ctx, `UPDATE channel_cursors SET last_id = MIN(last_id, COALESCE((
			SELECT MIN(p.id) - 1 FROM channel_posts p
			WHERE p.channel = channel_cursors.channel
			  AND p.workbench_id = (SELECT CASE s.project_id WHEN ?1 THEN ?2 ELSE ?1 END
			                        FROM terminal_sessions s WHERE s.id = channel_cursors.session_id)), last_id))
		WHERE session_id IN (SELECT id FROM terminal_sessions WHERE project_id IN (?1, ?2))`, m.from, m.into)
	if err != nil {
		return err //nolint:wrapcheck // Merge names the step
	}
	_, err = tx.ExecContext(ctx, `UPDATE watchman_channel_cursors SET last_id = MIN(last_id, COALESCE((
			SELECT MIN(p.id) - 1 FROM channel_posts p
			WHERE p.channel = watchman_channel_cursors.channel
			  AND p.workbench_id = CASE watchman_channel_cursors.workbench_id WHEN ?1 THEN ?2 ELSE ?1 END), last_id))
		WHERE workbench_id IN (?1, ?2)`, m.from, m.into)
	return err //nolint:wrapcheck // Merge names the step
}

// stricterBusSettings keeps the stricter wake switch: from's "off" lands on
// into's row, then the dedupe moves a lone from row and drops the rest. No
// row counts as "on", so a lone from "on" moves and changes nothing.
func stricterBusSettings(ctx context.Context, tx *sql.Tx, m *merger) error {
	if _, err := tx.ExecContext(ctx, `UPDATE workbench_bus_settings SET agent_wakes = 'off'
		WHERE workbench_id = ? AND EXISTS (SELECT 1 FROM workbench_bus_settings f
			WHERE f.workbench_id = ? AND f.agent_wakes = 'off')`, m.into, m.from); err != nil {
		return err //nolint:wrapcheck // Merge names the table
	}
	return mergeTable{table: "workbench_bus_settings", column: "workbench_id", op: opDedupe}.run(ctx, tx, m)
}

// stricterWorktreeCleanup writes from's worktree cleanup mode onto into when
// it removes less (leave > caches_only > remove_merged, NULL read as
// remove_merged): a merge never lets the cleanup remove more than either
// bench allowed. A merge is not a save, so updated_at stays.
func stricterWorktreeCleanup(ctx context.Context, tx *sql.Tx, from, into int64) error {
	_, err := tx.ExecContext(ctx, `UPDATE projects
		SET worktree_cleanup = (SELECT f.worktree_cleanup FROM projects f WHERE f.id = ?1)
		WHERE id = ?2
			AND (SELECT CASE f.worktree_cleanup WHEN 'leave' THEN 2 WHEN 'caches_only' THEN 1 ELSE 0 END
				FROM projects f WHERE f.id = ?1)
			> CASE worktree_cleanup WHEN 'leave' THEN 2 WHEN 'caches_only' THEN 1 ELSE 0 END`, from, into)
	return err //nolint:wrapcheck // Merge names the step
}

// ownerCacheFoldersThenDedupe merges the cache folder rows. On a path both
// benches store, an owner's row beats an agent's, so an agent's remove can
// never take a path the owner added (or switched off); with the same writer
// the surviving bench's row stays. The survivor's clashing agent rows go
// first, then the plain dedupe keeps what is left of the survivor's.
func ownerCacheFoldersThenDedupe(ctx context.Context, tx *sql.Tx, m *merger) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM workbench_cache_folders
		WHERE workbench_id = ?1 AND added_by = 'agent'
			AND EXISTS (SELECT 1 FROM workbench_cache_folders f
				WHERE f.workbench_id = ?2 AND f.path = workbench_cache_folders.path AND f.added_by = 'owner')`,
		m.into, m.from); err != nil {
		return err //nolint:wrapcheck // Merge names the table
	}
	return mergeTable{table: "workbench_cache_folders", column: "workbench_id", op: opDedupe}.run(ctx, tx, m)
}

// run applies t to the merged bench's rows.
func (t mergeTable) run(ctx context.Context, tx *sql.Tx, m *merger) error {
	if t.op == opCustom {
		return t.apply(ctx, tx, m)
	}
	//nolint:gosec // G202: table and column names are mergeTables' constants; every value is a bound arg.
	rekey, drop := `UPDATE `+t.table+` SET `+t.column+` = ? WHERE `+t.column+` = ?`, `DELETE FROM `+t.table+` WHERE `+t.column+` = ?`
	switch t.op {
	case opDrop:
		_, err := tx.ExecContext(ctx, drop, m.from)
		return err //nolint:wrapcheck // Merge names the table
	case opDedupe:
		ignoring := strings.Replace(rekey, "UPDATE ", "UPDATE OR IGNORE ", 1)
		if _, err := tx.ExecContext(ctx, ignoring, m.into, m.from); err != nil {
			return err //nolint:wrapcheck // Merge names the table
		}
		// What is left clashed with a row the surviving bench already had.
		_, err := tx.ExecContext(ctx, drop, m.from)
		return err //nolint:wrapcheck // Merge names the table
	default:
		_, err := tx.ExecContext(ctx, rekey, m.into, m.from)
		return err //nolint:wrapcheck // Merge names the table
	}
}

// moveFolders moves every folder row of the merged bench, positioned after
// the surviving bench's; a live folder whose name a live folder there
// already has is renamed (db.UniqueFolderName).
func moveFolders(ctx context.Context, tx *sql.Tx, m *merger) error {
	var last int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(position), -1) FROM workbench_folders WHERE workbench_id = ?`,
		m.into).Scan(&last); err != nil {
		return fmt.Errorf("reading the folders of workbench %d: %w", m.into, err)
	}
	live, err := liveFolders(ctx, tx, m.into, 0)
	if err != nil {
		return err
	}
	taken := map[string]bool{}
	for _, f := range live {
		taken[strings.ToLower(f.Name)] = true
	}
	rows, err := tx.QueryContext(ctx, `SELECT `+folderCols+` FROM workbench_folders WHERE workbench_id = ? ORDER BY position, id`, m.from)
	if err != nil {
		return fmt.Errorf("reading the folders of workbench %d: %w", m.from, err)
	}
	moving, err := scanFolders(rows)
	if err != nil {
		return err
	}
	for i := range moving {
		f := &moving[i]
		last++
		f.WorkbenchID, f.Position = m.into, last
		if !f.RemovedAt.Valid {
			if taken[strings.ToLower(f.Name)] {
				f.Name = db.UniqueFolderName(f.FolderPath, func(n string) bool { return taken[strings.ToLower(n)] })
			}
			taken[strings.ToLower(f.Name)] = true
		}
		if _, err := tx.ExecContext(ctx, `UPDATE workbench_folders SET workbench_id = ?, position = ?, name = ? WHERE id = ?`,
			f.WorkbenchID, f.Position, f.Name, f.ID); err != nil {
			return fmt.Errorf("moving folder %d: %w", f.ID, err)
		}
		if !f.RemovedAt.Valid {
			m.report.MovedFolders = append(m.report.MovedFolders, *f)
		}
	}
	m.folders = moving
	return nil
}

// moveTargets moves every target of the merged bench with its tree, status
// and folder: a target on the merged bench's home folder (NULL) is pinned
// to it, and each lands in the surviving bench's first column of its status
// (PROJ-19). The rollup trigger is suspended meanwhile (rollupTrigger).
func moveTargets(ctx context.Context, tx *sql.Tx, m *merger) error {
	var trigger string
	if err := tx.QueryRowContext(ctx, `SELECT sql FROM sqlite_master WHERE type = 'trigger' AND name = ?`,
		rollupTrigger).Scan(&trigger); err != nil {
		return fmt.Errorf("reading trigger %s: %w", rollupTrigger, err)
	}
	if _, err := tx.ExecContext(ctx, `DROP TRIGGER `+rollupTrigger); err != nil {
		return fmt.Errorf("suspending trigger %s: %w", rollupTrigger, err)
	}
	res, err := tx.ExecContext(ctx, `UPDATE targets SET project_id = ?, board_column_id = NULL,
		workbench_folder_id = COALESCE(workbench_folder_id, ?) WHERE project_id = ?`, m.into, m.fromHome, m.from)
	if err != nil {
		return err //nolint:wrapcheck // Merge names the table
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err //nolint:wrapcheck // Merge names the table
	}
	m.report.Targets = int(n)
	if _, err := tx.ExecContext(ctx, trigger); err != nil {
		return fmt.Errorf("restoring trigger %s: %w", rollupTrigger, err)
	}
	return nil
}

// pinHomeThenMove re-keys table's rows after pinning the ones whose column
// is NULL — the merged bench's home folder — to that folder (where, when
// set, narrows the rows the NULL means a folder for).
func pinHomeThenMove(table, column, where string) func(ctx context.Context, tx *sql.Tx, m *merger) error {
	pin, move := pinHomeSQL(table, column, where), moveSQL(table)
	return func(ctx context.Context, tx *sql.Tx, m *merger) error {
		if _, err := tx.ExecContext(ctx, pin, m.fromHome, m.from); err != nil {
			return err //nolint:wrapcheck // Merge names the table
		}
		_, err := tx.ExecContext(ctx, move, m.into, m.from)
		return err //nolint:wrapcheck // Merge names the table
	}
}

// moveSQL moves table's rows from the bench in the second argument to the
// bench in the first.
func moveSQL(table string) string {
	// table is a mergeTables constant; every value is a bound arg.
	return `UPDATE ` + table + ` SET project_id = ? WHERE project_id = ?`
}

// pinHomeSQL sets table's column to the first argument on the rows of the
// bench in the second whose column is NULL — the rows naming that bench's
// home folder by NULL (where, when set, narrows the rows the NULL means a
// folder for).
func pinHomeSQL(table, column, where string) string {
	pin := `UPDATE ` + table + ` SET ` + column + ` = ? WHERE project_id = ? AND ` + column + ` IS NULL`
	if where != "" {
		pin += ` AND ` + where
	}
	return pin
}

// homePins is every column that names its bench's home folder by NULL;
// Remove of the home folder pins those rows to it before the home moves.
var homePins = []struct{ table, column, where string }{
	{"targets", "workbench_folder_id", ""},
	{"terminal_sessions", "workbench_folder_id", ""},
	{"owner_asks", "doc_folder_id", "doc_path <> ''"},
}

// pinHomeRows pins every homePins row of workbench wb to its home folder
// home, inside tx, and its Watchman merge items' NULL folder too
// (pinWatchmanItemsSQL).
func pinHomeRows(ctx context.Context, tx *sql.Tx, wb, home int64) error {
	for _, p := range homePins {
		if _, err := tx.ExecContext(ctx, pinHomeSQL(p.table, p.column, p.where), home, wb); err != nil {
			return fmt.Errorf("pinning the %s of workbench %d to its home folder: %w", p.table, wb, err)
		}
	}
	if _, err := tx.ExecContext(ctx, pinWatchmanItemsSQL, home, wb); err != nil {
		return fmt.Errorf("pinning the watchman_items of workbench %d to its home folder: %w", wb, err)
	}
	return nil
}

// pinWatchmanItemsSQL pins the merge items of the bench in the second
// argument whose workbench_folder_id is NULL — its home folder, the drift
// check's COALESCE rule — to the folder in the first. Keyed by workbench_id,
// not project_id, so it is not a homePins row.
const pinWatchmanItemsSQL = `UPDATE watchman_items SET workbench_folder_id = ?
	WHERE workbench_id = ? AND kind = 'merge' AND workbench_folder_id IS NULL`

// pinWatchmanItemsThenMove pins the merged bench's merge items naming its
// home by NULL to that folder, then re-keys every item of the bench: on the
// surviving bench NULL would read as its own home, a false folder drift for
// a final item whose target was pinned to B's home (moveTargets).
func pinWatchmanItemsThenMove(ctx context.Context, tx *sql.Tx, m *merger) error {
	if _, err := tx.ExecContext(ctx, pinWatchmanItemsSQL, m.fromHome, m.from); err != nil {
		return err //nolint:wrapcheck // Merge names the table
	}
	_, err := tx.ExecContext(ctx, `UPDATE watchman_items SET workbench_id = ? WHERE workbench_id = ?`, m.into, m.from)
	return err //nolint:wrapcheck // Merge names the table
}

// moveAsks moves the merged bench's asks (a review ask naming B's home by a
// NULL doc folder pinned to it first), then rewrites every folder
// suggestion's other_bench that the merge made stale: one naming B now names
// A, and one on A naming A or B is dropped — the folder is on its own bench.
func moveAsks(ctx context.Context, tx *sql.Tx, m *merger) error {
	if err := askMove(ctx, tx, m); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE owner_asks SET payload = json_remove(payload, '$.other_bench')
		WHERE kind = 'folder' AND project_id = ? AND json_valid(payload)
		  AND json_extract(payload, '$.other_bench.id') IN (?, ?)`, m.into, m.into, m.from); err != nil {
		return err //nolint:wrapcheck // Merge names the table
	}
	_, err := tx.ExecContext(ctx, `UPDATE owner_asks SET payload = json_set(payload, '$.other_bench', json_object('id', ?, 'name', ?))
		WHERE kind = 'folder' AND project_id <> ? AND json_valid(payload)
		  AND json_extract(payload, '$.other_bench.id') = ?`, m.into, m.intoName, m.into, m.from)
	return err //nolint:wrapcheck // Merge names the table
}

// askMove is owner_asks' re-key: the review asks' NULL doc folder (B's home)
// pinned first.
var askMove = pinHomeThenMove("owner_asks", "doc_folder_id", "doc_path <> ''")

// watchmanGoalStep is the mergeStepHook name of moveWatchmanGoal.
const watchmanGoalStep = "watchman_instructions"

// goalMergeLabel heads the merged bench's goal appended to the surviving
// bench's (spec #2727 §2).
func goalMergeLabel(fromName string) string { return "From workbench " + fromName + ":" }

// readWatchmanGoals reads both benches' Watchman project goals
// (watchman_instructions scope 'workbench', keyed by ref_id rather than a
// workbench_id column, so not in mergeTables) and refuses the merge with
// goal_too_long when the appended text would be over
// db.WatchmanInstructionMaxRunes — before anything is written; nothing is
// ever truncated.
func (m *merger) readWatchmanGoals(ctx context.Context, tx *sql.Tx) error {
	read := func(wb int64) (string, error) {
		var text string
		err := tx.QueryRowContext(ctx, `SELECT text FROM watchman_instructions WHERE scope = 'workbench' AND ref_id = ?`, wb).Scan(&text)
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil
		}
		if err != nil {
			return "", fmt.Errorf("reading the Watchman goal of workbench %d: %w", wb, err)
		}
		return text, nil
	}
	var err error
	if m.fromGoal, err = read(m.from); err != nil {
		return err
	}
	if m.intoGoal, err = read(m.into); err != nil {
		return err
	}
	if m.fromGoal != "" && m.intoGoal != "" && utf8.RuneCountInString(m.appendedGoal()) > db.WatchmanInstructionMaxRunes {
		return &Refusal{Code: CodeGoalTooLong, Detail: fmt.Sprintf(
			"The Watchman goals of %s and %s together are longer than %d characters — shorten one of them, then merge",
			m.intoName, m.fromName, db.WatchmanInstructionMaxRunes)}
	}
	return nil
}

// appendedGoal is the surviving bench's goal, a blank line, the label and
// the merged bench's goal: both are the owner's own words, labelled.
func (m *merger) appendedGoal() string {
	return m.intoGoal + "\n\n" + goalMergeLabel(m.fromName) + "\n" + m.fromGoal
}

// moveWatchmanGoal carries the merged bench's Watchman project goal to the
// surviving bench (spec #2727 §2): re-keyed when the survivor has none,
// appended under goalMergeLabel otherwise (the merged bench's row is
// deleted). readWatchmanGoals has already refused a too-long result.
func moveWatchmanGoal(ctx context.Context, tx *sql.Tx, m *merger) error {
	if m.fromGoal == "" {
		return nil
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if m.intoGoal == "" {
		if _, err := tx.ExecContext(ctx, `UPDATE watchman_instructions SET ref_id = ?, updated_at = ?
			WHERE scope = 'workbench' AND ref_id = ?`, m.into, now, m.from); err != nil {
			return err //nolint:wrapcheck // Merge names the step
		}
		m.report.GoalMerged = GoalMoved
		return nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE watchman_instructions SET text = ?, updated_at = ?
		WHERE scope = 'workbench' AND ref_id = ?`, m.appendedGoal(), now, m.into); err != nil {
		return err //nolint:wrapcheck // Merge names the step
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM watchman_instructions WHERE scope = 'workbench' AND ref_id = ?`, m.from); err != nil {
		return err //nolint:wrapcheck // Merge names the step
	}
	m.report.GoalMerged = GoalAppended
	return nil
}

// chatContextsStep is the mergeStepHook name of the chat re-key.
const chatContextsStep = "chat_conversations"

// reKeyChats re-keys the merged bench's chats whose context id starts with
// its id — the conversations of its code questions (`<wb>:<path>:<line>`),
// spec review threads (`<wb>:<root ask>:<key>`) and reviewer threads
// (`<wb>:f<folder>:<branch>`, or `<wb>:<branch>` for its home folder,
// which on the surviving bench needs its folder: B's home is not A's) —
// and its agent action proposals still waiting for a decision or an apply
// (agent_actions context 'project' = tools.WorkbenchContextType, context_id
// the bench id; status pending or approved). A decided, running or applied
// row stays B's: audit rows outlive their workbench (inventory). A chat's
// proposal of a workbench tool names its bench in args_json's pinned
// workbench_id (tools.pinWorkbenchArg) rather than its context; a pending or
// approved one is closed as failed (closeChatProposals), never re-pinned:
// the owner approved those arguments (AGENT-07), and B's paths and folder
// names need not mean the same on A. The unsent
// texts of these chats (`chat_queued_drafts`) move with them.
func reKeyChats(ctx context.Context, tx *sql.Tx, m *merger) error {
	from, into := strconv.FormatInt(m.from, 10)+":", strconv.FormatInt(m.into, 10)+":"
	if _, err := tx.ExecContext(ctx, `UPDATE agent_actions SET context_id = ?
		WHERE context_type = 'project' AND context_id = ? AND status IN ('pending', 'approved')`,
		strconv.FormatInt(m.into, 10), strconv.FormatInt(m.from, 10)); err != nil {
		return err //nolint:wrapcheck // Merge names the step
	}
	if err := closeChatProposals(ctx, tx, m); err != nil {
		return err
	}
	// The orchestrator chat is keyed by the bare workbench id, not `<wb>:`; its
	// open actions are closed, never moved (the approval hash omits the bench).
	reason := fmt.Sprintf("workbench %d (%s) was merged into workbench %d (%s); ask the chat again",
		m.from, m.fromName, m.into, m.intoName)
	closed, notify, err := m.d.MergeOrchestratorChatTx(tx, m.from, m.into, reason)
	if err != nil {
		return err //nolint:wrapcheck // db names the row
	}
	m.report.ClosedActions = append(m.report.ClosedActions, closed...)
	m.afterCommit = append(m.afterCommit, notify)
	if _, err := tx.ExecContext(ctx, `UPDATE chat_conversations SET context_id = ? || substr(context_id, length(?) + 1)
		WHERE context_type IN ('code_question', ?, ?, ?) AND substr(context_id, 1, length(?)) = ?`,
		into, from, db.SpecReviewThreadContextType, db.AskExplainContextType, db.SessionDecisionDiscussContextType, from, from); err != nil {
		return err //nolint:wrapcheck // Merge names the step
	}
	// A branch name never holds a colon (git refuses one): a rest with a
	// colon is already `f<folder>:<branch>`.
	if _, err := tx.ExecContext(ctx, `UPDATE chat_conversations SET context_id = ? ||
		CASE WHEN instr(substr(context_id, length(?) + 1), ':') > 0 THEN '' ELSE 'f' || ? || ':' END
		|| substr(context_id, length(?) + 1)
		WHERE context_type = 'review_reviewer' AND substr(context_id, 1, length(?)) = ?`,
		into, from, m.fromHome, from, from, from); err != nil {
		return err //nolint:wrapcheck // Merge names the step
	}
	return reKeyUnsentTexts(ctx, tx, m)
}

// reKeyUnsentTexts moves the unsent texts of the chats reKeyChats moved. The
// Desktop saves one under `<context type>.<context id>.<conversation>`, so the
// context id changes inside it by the same rules. OR REPLACE: a row already on
// the new key is a leftover of the same conversation, whose words were B's
// until now.
func reKeyUnsentTexts(ctx context.Context, tx *sql.Tx, m *merger) error {
	from, into := strconv.FormatInt(m.from, 10)+":", strconv.FormatInt(m.into, 10)+":"
	for _, kind := range []string{"code_question", db.SpecReviewThreadContextType, db.AskExplainContextType,
		db.SessionDecisionDiscussContextType} {
		oldKey, newKey := kind+"."+from, kind+"."+into
		if _, err := tx.ExecContext(ctx, `UPDATE OR REPLACE chat_queued_drafts
			SET surface_key = ? || substr(surface_key, length(?) + 1)
			WHERE substr(surface_key, 1, length(?)) = ?`, newKey, oldKey, oldKey, oldKey); err != nil {
			return err //nolint:wrapcheck // Merge names the step
		}
	}
	oldKey, newKey := "review_reviewer."+from, "review_reviewer."+into
	_, err := tx.ExecContext(ctx, `UPDATE OR REPLACE chat_queued_drafts SET surface_key = ? ||
		CASE WHEN instr(substr(surface_key, length(?) + 1), ':') > 0 THEN '' ELSE 'f' || ? || ':' END
		|| substr(surface_key, length(?) + 1)
		WHERE substr(surface_key, 1, length(?)) = ?`,
		newKey, oldKey, m.fromHome, oldKey, oldKey, oldKey)
	return err //nolint:wrapcheck // Merge names the step
}

// ChatPinnedTools are the workbench write tools a chat may propose — the
// tools whose chat rows carry a pinned workbench_id (tools.pinWorkbenchArg;
// internal/tools pins this list to the registry). ChatSurfaces are the
// surfaces such a row is proposed on (tools.AllChatSurfaces, pinned there
// too). This package cannot import tools (tools imports it).
var (
	ChatPinnedTools = []string{"add_comment", "add_workbench_source", "ask_owner", "create_targets",
		"remove_workbench_source", "reply_review_comment", "resolve_comment", "suggest_workbench_folder",
		"update_target", "update_workbench", "withdraw_ask"}
	ChatSurfaces = []string{"main", "target", "automation_editor", "inbox_tuning"}
)

// closeChatProposals settles every pending or approved chat proposal of a
// workbench tool pinned to the merged bench (db.SettleAgentActionsTx: failed
// with the reason, dismissed, applied_at stamped — a terminal close that
// waits on no one and offers no Retry): its Apply would fail on the gone
// bench, and re-pinning would change what the owner approved. An executing
// row is its Apply's (that Apply fails on the gone bench); a decided row is
// history; any other row is not touched. Merge notifies the approval hook
// of the closed ids after its commit.
func closeChatProposals(ctx context.Context, tx *sql.Tx, m *merger) error {
	args := []any{}
	for _, v := range ChatSurfaces {
		args = append(args, v)
	}
	for _, v := range ChatPinnedTools {
		args = append(args, v)
	}
	args = append(args, m.from)
	ids, err := chatProposalIDs(ctx, tx, args)
	if err != nil {
		return err
	}
	reason := fmt.Sprintf("workbench %d (%s) was merged into workbench %d (%s); ask the chat again",
		m.from, m.fromName, m.into, m.intoName)
	closed, notify, err := m.d.SettleAgentActionsTx(tx, ids, []string{"pending", "approved"}, reason)
	if err != nil {
		return err //nolint:wrapcheck // db names the row
	}
	m.report.ClosedActions = append(m.report.ClosedActions, closed...)
	m.afterCommit = append(m.afterCommit, notify)
	return nil
}

// chatProposalIDs is the ids of closeChatProposals' rows (args: the chat
// surfaces, the pinned tools, the merged bench's id).
func chatProposalIDs(ctx context.Context, tx *sql.Tx, args []any) ([]int64, error) {
	//nolint:gosec // G202: only "?" placeholders are joined in; every value is a bound arg.
	rows, err := tx.QueryContext(ctx, `SELECT id FROM agent_actions WHERE status IN ('pending', 'approved')
		AND surface IN (`+placeholders(len(ChatSurfaces))+`) AND tool IN (`+placeholders(len(ChatPinnedTools))+`)
		AND json_valid(args_json) AND json_type(args_json, '$.workbench_id') = 'integer'
		AND json_extract(args_json, '$.workbench_id') = ?`, args...)
	if err != nil {
		return nil, err //nolint:wrapcheck // Merge names the step
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err //nolint:wrapcheck // Merge names the step
		}
		ids = append(ids, id)
	}
	return ids, rows.Err() //nolint:wrapcheck // Merge names the step
}

// placeholders is n comma-separated "?".
func placeholders(n int) string { return strings.TrimSuffix(strings.Repeat("?, ", n), ", ") }

// moveAutomations moves the merged bench's recipes; a slug the surviving
// bench already holds becomes <folder name>/<slug> (the indexer's own name
// for such a recipe, spec §6.11), its folder being the moved folder the
// recipe lies in.
func moveAutomations(ctx context.Context, tx *sql.Tx, m *merger) error {
	held, err := benchRecipes(ctx, tx, m.into)
	if err != nil {
		return err
	}
	taken := map[string]bool{}
	for _, r := range held {
		taken[r.slug] = true
	}
	moving, err := benchRecipes(ctx, tx, m.from)
	if err != nil {
		return err
	}
	for _, r := range moving {
		slug := r.slug
		if taken[slug] {
			slug = m.recipeSlug(r.slug, r.path, taken)
		}
		taken[slug] = true
		if _, err := tx.ExecContext(ctx, `UPDATE automations SET project_id = ?, slug = ? WHERE id = ?`, m.into, slug, r.id); err != nil {
			return fmt.Errorf("moving automation %d: %w", r.id, err)
		}
	}
	return nil
}

// recipe is one automations row of a bench.
type recipe struct {
	id         int64
	slug, path string
}

// benchRecipes is workbench wb's automations rows, by id.
func benchRecipes(ctx context.Context, tx *sql.Tx, wb int64) ([]recipe, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, slug, path FROM automations WHERE project_id = ? ORDER BY id`, wb)
	if err != nil {
		return nil, fmt.Errorf("reading the automations of workbench %d: %w", wb, err)
	}
	defer rows.Close()
	var out []recipe
	for rows.Next() {
		var r recipe
		if err := rows.Scan(&r.id, &r.slug, &r.path); err != nil {
			return nil, fmt.Errorf("reading the automations of workbench %d: %w", wb, err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading the automations of workbench %d: %w", wb, err)
	}
	return out, nil
}

// recipeSlug is <folder name>/<stem> for the recipe at path whose slug is
// taken, with -2, -3… after the stem while that is taken too. The folder is
// the moved folder holding path (the merged bench's name when none does).
func (m *merger) recipeSlug(slug, path string, taken map[string]bool) string {
	if _, stem, ok := strings.Cut(slug, "/"); ok {
		slug = stem
	}
	name, depth := m.fromName, -1
	for _, f := range m.folders {
		if d := len(f.FolderPath); within(path, f.FolderPath) && d > depth {
			name, depth = f.Name, d
		}
	}
	cand := name + "/" + slug
	for n := 2; taken[cand]; n++ {
		cand = name + "/" + slug + "-" + strconv.Itoa(n)
	}
	return cand
}

// runningInBench is a merge's sessions_running sentence (spec §6.13).
func (r *Refusal) runningInBench() string {
	if r.Detail == "1" {
		return fmt.Sprintf("%s: 1 session is running in %s. Finish it first.", r.Code, r.OtherBench.Name)
	}
	return fmt.Sprintf("%s: %s sessions are running in %s. Finish them first.", r.Code, r.Detail, r.OtherBench.Name)
}

// liveSnapshot is the session rows as they were before the host was asked:
// the highest row id and the time (last_active_at's format).
type liveSnapshot struct {
	mark int64
	at   string
}

// takeLiveSnapshot reads the snapshot a recount compares against; it is
// taken before the host is asked, so a start (a new row) or a resume (its
// row touched) after it is what the recount catches.
func takeLiveSnapshot(ctx context.Context, d *db.DB) (liveSnapshot, error) {
	var snap liveSnapshot
	if err := d.QueryRowContext(ctx, `SELECT COALESCE(MAX(id), 0), strftime('%Y-%m-%dT%H:%M:%SZ','now')
		FROM terminal_sessions WHERE `+db.NotDeletingSQL).Scan(&snap.mark, &snap.at); err != nil {
		return snap, fmt.Errorf("reading the terminal sessions: %w", err)
	}
	return snap, nil
}

// mayRunSQL is the " AND …" condition (with its arguments) picking the
// session rows a recount counts. With asked (the host answered for what ran
// at the snapshot), only the rows that may have started since count: newer
// than its mark, never reported by a hook, or touched since its time — a
// resume keeps its row id and may keep finished_at until its first state
// report, but every resume (Go's reopen, the Desktop's) sets last_active_at
// first. The time is to the second, so a row touched in the snapshot's own
// second counts too (a refusal, never a missed run). Without asked, every
// row not finished and not failed to launch counts.
func (snap liveSnapshot) mayRunSQL(asked bool) (string, []any) {
	if !asked {
		return ` AND finished_at IS NULL AND agent_failed_at IS NULL`, nil
	}
	return ` AND ((finished_at IS NULL AND agent_failed_at IS NULL AND (id > ? OR agent_state IS NULL)) OR last_active_at >= ?)`,
		[]any{snap.mark, snap.at}
}

// countBenchLiveRows is countLiveRows for a whole bench: its agent rows that
// may be running (F2, liveSnapshot.mayRunSQL).
func countBenchLiveRows(ctx context.Context, tx *sql.Tx, wb int64, asked bool, snap liveSnapshot) (int, error) {
	cond, condArgs := snap.mayRunSQL(asked)
	q := `SELECT COUNT(*) FROM terminal_sessions WHERE project_id = ? AND kind <> 'shell' AND ` + db.NotDeletingSQL + cond
	args := append([]any{wb}, condArgs...)
	var n int
	if err := tx.QueryRowContext(ctx, q, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("counting the sessions of workbench %d: %w", wb, err)
	}
	return n, nil
}

// sessionCwds is every place the merged bench's agent sessions ran in: the
// rows' folder_path and every worktree root they reported.
func sessionCwds(ctx context.Context, tx *sql.Tx, wb int64) ([]string, error) {
	// A row being deleted (#1716) is on its way out with its worktree: no
	// install goes there.
	//nolint:gosec // G202: db.NotDeletingSQL is a constant predicate; every value is a bound arg.
	q := `SELECT folder_path FROM terminal_sessions WHERE project_id = ? AND kind <> 'shell' AND ` + db.NotDeletingSQL + `
		UNION SELECT w.root FROM terminal_session_worktrees w JOIN terminal_sessions s ON s.id = w.session_id
		WHERE s.project_id = ? AND s.kind <> 'shell' AND s.` + db.NotDeletingSQL
	rows, err := tx.QueryContext(ctx, q, wb, wb)
	if err != nil {
		return nil, fmt.Errorf("reading the session folders of workbench %d: %w", wb, err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, fmt.Errorf("reading the session folders of workbench %d: %w", wb, err)
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading the session folders of workbench %d: %w", wb, err)
	}
	return out, nil
}

// reinstallPlaces is the moved folders, then each cwd that is a linked
// worktree of one of them (isWorktreeOf), once each.
func reinstallPlaces(folders []db.WorkbenchFolder, cwds []string) []string {
	out := []string{}
	seen := map[string]bool{}
	add := func(p string) {
		if key := strings.ToLower(filepath.Clean(p)); !seen[key] {
			seen[key] = true
			out = append(out, p)
		}
	}
	for _, f := range folders {
		add(f.FolderPath)
	}
	for _, p := range cwds {
		if isWorktreeOf(p, folders) {
			add(p)
		}
	}
	return out
}

// isWorktreeOf reports whether dir is a linked worktree (its `.git` a file
// naming `<repo>/.git/worktrees/<name>`) whose main repository is one of
// folders. Anything else a session ran in or reported — another repository,
// a folder that left the bench, one on a third bench — is not the merge's:
// no install goes there, and none is taken out.
func isWorktreeOf(dir string, folders []db.WorkbenchFolder) bool {
	fi, err := os.Lstat(filepath.Join(dir, ".git"))
	if err != nil || !fi.Mode().IsRegular() {
		return false
	}
	main, ok := worktreeMain(dir)
	if !ok {
		return false
	}
	for _, f := range folders {
		if strings.EqualFold(filepath.Clean(main), filepath.Clean(f.FolderPath)) {
			return true
		}
	}
	return false
}
