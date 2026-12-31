package orchestrator

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"watchtower/internal/db"
	"watchtower/internal/fsutil"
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
// three watchman_* tools; the board writes through BoardTools), which all run
// under the conversation's apply lock and finish inside their Execute (a line
// is one queued session_messages row, typed later by the deliverer), so a row
// still executing once the lock is free really was interrupted.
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

// withTxContext runs fn in one write transaction opened with ctx: a ctx
// cancelled before the commit rolls it back.
func withTxContext(ctx context.Context, d *db.DB, fn func(tx *sql.Tx) error) error {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("beginning transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit() //nolint:wrapcheck // the commit's own error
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
