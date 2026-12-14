package orchestrator

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"watchtower/internal/db"
	"watchtower/internal/fsutil"
	"watchtower/internal/watchmangoal"
)

// InterruptedReason is the error of an action settled while executing: its
// process went away and whether its write landed is not known.
const InterruptedReason = "interrupted — result unknown"

// turnLocksDirName is chatstore.TurnLocksDirName (chatstore imports this
// package; a cmd test holds the two equal).
const turnLocksDirName = "chat_turns"

// turnLockPath is the compose turn lock of conversation conv.
func turnLockPath(dbDir string, conv int64) string {
	return filepath.Join(dbDir, turnLocksDirName, strconv.FormatInt(conv, 10)+".lock")
}

// DatabaseDir is the directory of d's database file, symlinks resolved as
// ApplyLockPath and chatstore.TurnLockPathFor resolve them, so the sweep
// names the same lock files as the turns and the writes.
func DatabaseDir(ctx context.Context, d *db.DB) (string, error) {
	var file string
	if err := d.QueryRowContext(ctx, `SELECT file FROM pragma_database_list WHERE name = 'main'`).Scan(&file); err != nil {
		return "", fmt.Errorf("reading the database file: %w", err)
	}
	path, err := ApplyLockPath(file, 0)
	if err != nil {
		return "", err
	}
	return filepath.Dir(filepath.Dir(path)), nil
}

// SettleInterrupted settles the executing rows (settledRowsWhere) of every
// orchestrator or Watchman goal conversation whose turn is gone: failed, InterruptedReason. A
// conversation is settled only while its turn lock is free and its apply
// lock is taken without waiting, and the apply lock is held while its rows
// are settled — an action running (a Confirm applied with no turn, or a
// call of a live turn) holds one of them, so it is never settled under
// itself. dbDir is the database file's directory. It returns how many rows
// it settled. Called by the daemon's sweep.
func SettleInterrupted(ctx context.Context, d *db.DB, dbDir string) (int, error) {
	if !filepath.IsAbs(dbDir) {
		return 0, fmt.Errorf("settling interrupted actions: %q is not an absolute directory", dbDir)
	}
	q, args := settledRowsWhere()
	convs, err := queryIDs(ctx, d, `SELECT DISTINCT conversation_id FROM agent_actions
		WHERE status = 'executing' AND conversation_id <> 0 AND `+q, args...)
	if err != nil {
		return 0, fmt.Errorf("listing interrupted orchestrator actions: %w", err)
	}
	total := 0
	for _, conv := range convs {
		n, err := settle(ctx, d, dbDir, conv, true)
		if err != nil {
			return total, err
		}
		total += n
	}
	return total, nil
}

// settledRowsWhere is the agent_actions condition of the rows a settle may
// close: every console row, and a Watchman goal chat's rows of the tools in
// ToolGrants and GoalToolGrants (its session tools and, since ask #2543, its
// three watchman_* tools), which all run under the conversation's apply lock
// and finish inside their Execute (a line is one queued session_messages
// row, typed later by the deliverer), so a row still executing once the lock
// is free really was interrupted.
func settledRowsWhere() (string, []any) {
	args := []any{db.OrchestratorContextType, db.WatchmanGoalContextType}
	marks := make([]string, 0, len(ToolGrants)+len(GoalToolGrants))
	for _, grants := range []map[string]Grant{ToolGrants, GoalToolGrants} {
		for _, name := range slices.Sorted(maps.Keys(grants)) {
			marks = append(marks, "?")
			args = append(args, name)
		}
	}
	return `(context_type = ? OR (context_type = ? AND tool IN (` + strings.Join(marks, ", ") + `)))`, args
}

// SettleConversation is SettleInterrupted for one conversation, called by a
// new turn that holds conv's turn lock itself (its turn lock is not probed).
func SettleConversation(ctx context.Context, d *db.DB, dbDir string, conv int64) (int, error) {
	return settle(ctx, d, dbDir, conv, false)
}

func settle(ctx context.Context, d *db.DB, dbDir string, conv int64, probeTurn bool) (int, error) {
	// No lock file for no conversation, or under the working directory.
	if conv <= 0 || !filepath.IsAbs(dbDir) {
		return 0, fmt.Errorf("settling conversation %d in %q: needs a conversation and an absolute directory", conv, dbDir)
	}
	turn := turnLockPath(dbDir, conv)
	if probeTurn {
		if held, err := fsutil.ProbeLockFile(turn); err != nil || held {
			return 0, err //nolint:wrapcheck // names the file
		}
	}
	apply := filepath.Join(dbDir, ApplyLocksDirName, strconv.FormatInt(conv, 10)+".lock")
	if err := os.MkdirAll(filepath.Dir(apply), 0o700); err != nil {
		return 0, fmt.Errorf("creating the apply locks' directory: %w", err)
	}
	unlock, ok, err := fsutil.TryLockFile(apply)
	if err != nil || !ok {
		return 0, err //nolint:wrapcheck // names the file
	}
	defer unlock()
	// A turn that started between the probe and the apply lock owns its rows.
	if probeTurn {
		if held, err := fsutil.ProbeLockFile(turn); err != nil || held {
			return 0, err //nolint:wrapcheck // as above
		}
	}
	var ids []int64
	var notify func()
	err = withTxContext(ctx, d, func(tx *sql.Tx) error {
		q, args := settledRowsWhere()
		open, err := queryIDs(ctx, tx, `SELECT id FROM agent_actions
			WHERE status = 'executing' AND conversation_id = ? AND `+q, append([]any{conv}, args...)...)
		if err != nil {
			return fmt.Errorf("listing executing actions of conversation %d: %w", conv, err)
		}
		if len(open) == 0 {
			return nil
		}
		ids, notify, err = d.SettleAgentActionsTx(tx, open, []string{"executing"}, InterruptedReason)
		return err //nolint:wrapcheck // names the action
	})
	if err != nil {
		return 0, err
	}
	if notify != nil {
		notify()
	}
	return len(ids), nil
}

// actionTarget reads the ids an action's args name.
type actionTarget struct {
	SessionID int64  `json:"session_id"`
	TargetID  int64  `json:"target_id"`
	Key       string `json:"key"`
	Field     string `json:"field"`
	Kind      string `json:"kind"`
	Pattern   string `json:"pattern"`
}

// AfterInterrupted is what an interrupted action left, as the feed shows it
// under the row: the sessions started on its target since the call, or the
// setup's current value and where the owner changes it by hand. "" for a
// tool with nothing to read.
func AfterInterrupted(ctx context.Context, d *db.DB, a db.AgentAction) (string, error) {
	var t actionTarget
	if err := json.Unmarshal([]byte(a.ArgsJSON), &t); err != nil {
		return "", nil //nolint:nilerr // a row with unreadable args has nothing to show
	}
	wb, err := actionWorkbench(ctx, d, a)
	if err != nil {
		return "", err
	}
	switch a.Tool {
	case "start_project_session":
		return startedSince(ctx, d, wb, t.TargetID, a.CreatedAt)
	case "restart_session":
		return restartedSince(ctx, d, wb, t.SessionID, a.CreatedAt)
	case "hand_over", "take_back":
		armed, err := withWatchman(ctx, d, t.SessionID)
		if err != nil {
			return "", err
		}
		state := "is not"
		if armed {
			state = "is"
		}
		return fmt.Sprintf("#%d %s with the Watchman now — change it with the session's Watchman switch", t.SessionID, state), nil
	case "set_goal":
		g, err := watchmangoal.Get(ctx, d, t.TargetID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) { // no row: the target never had a goal
			return "", err //nolint:wrapcheck // names the target
		}
		goal := "no goal"
		if g.Goal != "" {
			goal = "“" + clipLine(g.Goal) + "”"
		}
		return fmt.Sprintf("#%d's goal now: %s — change it in the target's goal", t.TargetID, goal), nil
	case "add_hard_limit":
		limits, err := d.WatchmanExtraLimits()
		if err != nil {
			return "", err //nolint:wrapcheck // names the table
		}
		state := "is not"
		for _, l := range limits {
			if l.Kind == strings.TrimSpace(t.Kind) && l.Pattern == strings.TrimSpace(t.Pattern) {
				state = "is"
			}
		}
		return fmt.Sprintf("The limit %s in force — change it in %s", state, limitsPlace), nil
	case "set_watchman_setting":
		if _, ok := settingTitles[t.Key]; !ok {
			return "", nil
		}
		cur, err := storedSetting(ctx, d, wb, t.Key)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("%s now: %s — change it in Project setup → Watchman", settingTitles[t.Key], settingLabel(t.Key, cur)), nil
	case "move_target":
		p, err := readPlace(ctx, d, t.TargetID)
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("#%d is in %s now — move it on the board", t.TargetID, placeLabel(p)), nil
	case "set_instructions":
		if _, ok := instructionTitles[t.Field]; !ok {
			return "", nil
		}
		text, err := readInstruction(ctx, d, wb, t.Field)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("%s now: %s — change them in Project setup", instructionTitles[t.Field], firstLine(text)), nil
	case "set_project_goal":
		text, err := db.WatchmanInstructionText(d, "workbench", wb)
		if err != nil {
			return "", err //nolint:wrapcheck // names the workbench
		}
		return "Project goal now: " + firstLine(text) + " — change it in Project setup → Watchman", nil
	case "set_board_columns":
		cols, err := d.GetBoardColumns(wb)
		if err != nil {
			return "", err //nolint:wrapcheck // as above
		}
		return "Board columns now: " + clipLine(columnsLine(cols)) + " — change them in Project setup → Board", nil
	}
	return "", nil
}

// actionWorkbench is the workbench an action ran on: a console row's
// context id, or a Watchman goal chat row's target's workbench now (0 for a
// target that is gone or has none).
func actionWorkbench(ctx context.Context, d *db.DB, a db.AgentAction) (int64, error) {
	id, _ := strconv.ParseInt(a.ContextID, 10, 64)
	if a.ContextType != db.WatchmanGoalContextType {
		return id, nil
	}
	var wb int64
	err := d.QueryRowContext(ctx, `SELECT COALESCE(project_id, 0) FROM targets WHERE id = ?`, id).Scan(&wb)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("reading the workbench of target #%d: %w", id, err)
	}
	return wb, nil
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "empty"
	}
	line, _, _ := strings.Cut(s, "\n")
	return "“" + clipLine(strings.TrimSpace(line)) + "”"
}

// startedSince lists the sessions of target (of wb when target is 0)
// created at or after since.
func startedSince(ctx context.Context, d *db.DB, wb, target int64, since string) (string, error) {
	ids, err := sessionsSince(ctx, d, wb, target, since, 0)
	if err != nil {
		return "", err
	}
	if len(ids) == 0 {
		return "No session started since", nil
	}
	return "Started since: " + strings.Join(ids, ", "), nil
}

// restartedSince is what an interrupted restart left: the sessions started
// on the old session's target since, the old one left out.
func restartedSince(ctx context.Context, d *db.DB, wb, session int64, since string) (string, error) {
	var target int64
	err := d.QueryRowContext(ctx, `SELECT COALESCE(target_id, 0) FROM terminal_sessions
		WHERE id = ? AND project_id = ? AND `+db.NotDeletingSQL, session, wb).Scan(&target)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && target == 0) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("reading session #%d: %w", session, err)
	}
	ids, err := sessionsSince(ctx, d, wb, target, since, session)
	if err != nil {
		return "", err
	}
	// A restart stops the launch and leaves the session unfinished, and the
	// stop is written nowhere: whether it happened is not known here.
	if len(ids) == 0 {
		return fmt.Sprintf("whether #%d was stopped is not known; no session started on #%d since", session, target), nil
	}
	return fmt.Sprintf("whether #%d was stopped is not known; started on #%d since: %s", session, target, strings.Join(ids, ", ")), nil
}

// sessionsSince is "#id" of the sessions of target (of wb when target is
// 0) created at or after since, but except (0 = none): created_at has whole
// seconds, so the action's own source session can fall in its second.
func sessionsSince(ctx context.Context, d *db.DB, wb, target int64, since string, except int64) ([]string, error) {
	q := `SELECT id FROM terminal_sessions WHERE project_id = ? AND created_at >= ? AND id != ? AND ` + db.NotDeletingSQL
	args := []any{wb, since, except}
	if target != 0 {
		q += ` AND target_id = ?`
		args = append(args, target)
	}
	ids, err := queryIDs(ctx, d, q+` ORDER BY id`, args...)
	if err != nil {
		return nil, fmt.Errorf("listing sessions started since %s: %w", since, err)
	}
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		out = append(out, "#"+strconv.FormatInt(id, 10))
	}
	return out, nil
}

// withWatchman: the session's own arming, or an armed target covering it.
func withWatchman(ctx context.Context, d *db.DB, session int64) (bool, error) {
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return false, fmt.Errorf("reading the arming of #%d: %w", session, err)
	}
	defer func() { _ = tx.Rollback() }()
	var own int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM watchman_arming WHERE scope = 'session' AND ref_id = ?`, session).Scan(&own); err != nil {
		return false, fmt.Errorf("reading the arming of #%d: %w", session, err)
	}
	if own > 0 {
		return true, nil
	}
	target, err := db.WatchmanCoveringTargetTx(ctx, tx, session)
	return target != 0, err //nolint:wrapcheck // wrapped in db
}

// queryIDs reads a one-column integer query.
func queryIDs(ctx context.Context, q interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}, query string, args ...any) ([]int64, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err //nolint:wrapcheck // the caller names the query
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err //nolint:wrapcheck // as above
		}
		ids = append(ids, id)
	}
	return ids, rows.Err() //nolint:wrapcheck // as above
}
