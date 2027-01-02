package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Workbench is a folder-bound workbench (Projects POC, migration 00081). Its
// targets and comments live only on its board (PROJ-01,
// docs/inventory/workbench.md).
type Workbench struct {
	ID          int64
	Name        string
	FolderPath  string // absolute, symlinks resolved (ResolveWorkbenchFolder)
	Description string
	CreatedAt   string
	UpdatedAt   string
	// ArchiveAfterDays: closed targets older than this many days leave the
	// board (workbench_target_archive, PROJ-15); 0 = never. Default 14.
	ArchiveAfterDays int
	// ArchivedThrough: the "Archive Closed Targets Now" moment (UTC,
	// YYYY-MM-DDTHH:MM:SSZ); closed work not closed after it is archived
	// whatever ArchiveAfterDays says (PROJ-15). "" = never pressed.
	ArchivedThrough string
}

// WorkbenchSource is a source the workbench's docs name (a channel, a Jira
// project, a Confluence space, a person, a link).
type WorkbenchSource struct {
	ID          int64
	WorkbenchID int64
	Kind        string
	Ref         string
	Label       string
}

var (
	ErrWorkbenchFolderTaken = errors.New("folder is already bound to a workbench")
	ErrWorkbenchNotFound    = errors.New("workbench not found")
	// ErrNotInWorkbench is returned when a target, source or comment
	// named by a workbench write belongs to another workbench, or to none.
	ErrNotInWorkbench = errors.New("does not belong to this workbench")
)

var workbenchSourceKinds = map[string]bool{"slack_channel": true, "jira_project": true, "confluence_space": true, "person": true, "link": true}

// workbenchCols leaves out board_language (00087): the board always follows the
// session language (board item #153), so the column is kept but never read.
const workbenchCols = `id, name, folder_path, description, created_at, updated_at, archive_after_days, archived_through`

// WithTx runs fn in one transaction, committing when it returns nil. fn must
// use only the *sql.Tx it is given: the pool holds a single connection, so a
// db.X call inside fn would wait on itself.
func (db *DB) WithTx(fn func(*sql.Tx) error) error {
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("beginning transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// ResolveWorkbenchFolder turns dir into the absolute, symlink-resolved path of
// an existing directory — the only form CreateWorkbench stores, so two spellings
// of one folder can never bind two projects. A folder a workbench must not own
// — root, home or an ancestor, or overlapping one of the protected dirs the
// caller passes (Watchtower's own data) — fails with ErrWorkbenchFolderNotAllowed.
func ResolveWorkbenchFolder(dir string, protected []string) (string, error) {
	if strings.TrimSpace(dir) == "" {
		return "", errors.New("workbench folder is required")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("resolving folder %q: %w", dir, err)
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("resolving folder %q: %w", dir, err)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", fmt.Errorf("resolving folder %q: %w", dir, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%s is not a directory", resolved)
	}
	if err := checkWorkbenchFolderAllowed(resolved, protected); err != nil {
		return "", err
	}
	return resolved, nil
}

// CreateWorkbench binds a new workbench to folder, which must already be resolved
// (ResolveWorkbenchFolder), and inserts its home folder row (position 0) in
// the same transaction. A live folder of any workbench fails with
// ErrWorkbenchFolderTaken.
func (db *DB) CreateWorkbench(name, folder string) (int64, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return 0, errors.New("workbench name is required")
	}
	if !filepath.IsAbs(folder) {
		return 0, fmt.Errorf("workbench folder %q must be an absolute, resolved path", folder)
	}
	if err := checkFolderLineBreaks(folder); err != nil {
		return 0, err
	}
	var id int64
	err := db.WithTx(func(tx *sql.Tx) error {
		// APFS is case-insensitive, so another spelling of a live folder is
		// the same folder (the live-path index compares NOCASE too).
		var taken int64
		err := tx.QueryRow(`SELECT id FROM workbench_folders
			WHERE folder_path = ? COLLATE NOCASE AND removed_at IS NULL LIMIT 1`, folder).Scan(&taken)
		if err == nil {
			return fmt.Errorf("%s: %w", folder, ErrWorkbenchFolderTaken)
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("checking folder %s: %w", folder, err)
		}
		res, err := tx.Exec(`INSERT INTO projects (name, folder_path) VALUES (?, ?)`, name, folder)
		if err != nil {
			return folderInsertError(folder, "inserting workbench", err)
		}
		if id, err = res.LastInsertId(); err != nil {
			return fmt.Errorf("inserting workbench: %w", err)
		}
		_, err = tx.Exec(`INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name)
			VALUES (?, ?, 0, 'owner', ?)`, id, folder, UniqueFolderName(folder, func(string) bool { return false }))
		if err != nil {
			return folderInsertError(folder, "inserting the workbench's folder", err)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return id, nil
}

// folderInsertError maps a unique-path violation (a racing bind of the same
// folder) to ErrWorkbenchFolderTaken.
func folderInsertError(folder, doing string, err error) error {
	msg := err.Error()
	if strings.Contains(msg, "UNIQUE constraint failed: projects.folder_path") ||
		strings.Contains(msg, "UNIQUE constraint failed: workbench_folders.folder_path") {
		return fmt.Errorf("%s: %w", folder, ErrWorkbenchFolderTaken)
	}
	return fmt.Errorf("%s: %w", doing, err)
}

func scanWorkbench(row interface{ Scan(...any) error }) (*Workbench, error) {
	var p Workbench
	var archivedThrough sql.NullString
	if err := row.Scan(&p.ID, &p.Name, &p.FolderPath, &p.Description, &p.CreatedAt, &p.UpdatedAt,
		&p.ArchiveAfterDays, &archivedThrough); err != nil {
		return nil, err
	}
	p.ArchivedThrough = archivedThrough.String
	return &p, nil
}

// GetWorkbench returns workbench id, or ErrWorkbenchNotFound.
func (db *DB) GetWorkbench(id int64) (*Workbench, error) {
	return db.GetWorkbenchContext(context.Background(), id)
}

// GetWorkbenchContext is GetWorkbench under ctx.
func (db *DB) GetWorkbenchContext(ctx context.Context, id int64) (*Workbench, error) {
	p, err := scanWorkbench(db.QueryRowContext(ctx, `SELECT `+workbenchCols+` FROM projects WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("workbench %d: %w", id, ErrWorkbenchNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("getting workbench %d: %w", id, err)
	}
	return p, nil
}

// WorkbenchByFolder returns the workbench one of whose live folders is
// folder — an absolute, symlink-resolved path (ResolveWorkbenchFolder's
// form), compared the way CreateWorkbench does (case-insensitively: APFS) —
// or ErrWorkbenchNotFound. A subfolder of a workbench folder is not that
// workbench, nor is a folder removed from its bench.
func (db *DB) WorkbenchByFolder(folder string) (*Workbench, error) {
	p, err := scanWorkbench(db.QueryRow(`SELECT `+workbenchCols+` FROM projects WHERE id = (
		SELECT workbench_id FROM workbench_folders
		WHERE folder_path = ? COLLATE NOCASE AND removed_at IS NULL ORDER BY id LIMIT 1)`, folder))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%s: %w", folder, ErrWorkbenchNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("finding the workbench of %s: %w", folder, err)
	}
	return p, nil
}

// WorkbenchIDs returns every workbench's id in order, reading under ctx.
func (db *DB) WorkbenchIDs(ctx context.Context) ([]int64, error) {
	rows, err := db.QueryContext(ctx, `SELECT id FROM projects ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("listing project ids: %w", err)
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scanning project id: %w", err)
		}
		out = append(out, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing project ids: %w", err)
	}
	return out, nil
}

// ListWorkbenches returns every workbench in id order.
func (db *DB) ListWorkbenches() ([]Workbench, error) {
	rows, err := db.Query(`SELECT ` + workbenchCols + ` FROM projects ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("listing projects: %w", err)
	}
	defer rows.Close()
	var out []Workbench
	for rows.Next() {
		p, err := scanWorkbench(rows)
		if err != nil {
			return nil, fmt.Errorf("scanning workbench: %w", err)
		}
		out = append(out, *p)
	}
	return out, rows.Err()
}

// UpdateWorkbenchDescription replaces the workbench's description (trimmed).
func (db *DB) UpdateWorkbenchDescription(id int64, description string) error {
	res, err := db.Exec(`UPDATE projects SET description = ?,
		updated_at = strftime('%Y-%m-%dT%H:%M:%SZ','now') WHERE id = ?`, strings.TrimSpace(description), id)
	if err != nil {
		return fmt.Errorf("updating workbench %d: %w", id, err)
	}
	return requireAffected(res, fmt.Errorf("workbench %d: %w", id, ErrWorkbenchNotFound))
}

// SetWorkbenchArchiveDays sets after how many days closed targets of
// workbench workbenchID are archived (0 = never). It is the Go writer for
// tests and tooling; the only production writer is the Desktop's
// WorkbenchQueries.setArchiveAfterDays (WatchtowerCore, via GRDB). The
// column's CHECK (0...365) is the rule both share.
func (db *DB) SetWorkbenchArchiveDays(workbenchID int64, days int) error {
	res, err := db.Exec(`UPDATE projects SET archive_after_days = ?,
		updated_at = strftime('%Y-%m-%dT%H:%M:%SZ','now') WHERE id = ?`, days, workbenchID)
	if err != nil {
		return fmt.Errorf("setting workbench %d archive days to %d: %w", workbenchID, days, err)
	}
	return requireAffected(res, fmt.Errorf("workbench %d: %w", workbenchID, ErrWorkbenchNotFound))
}

// ArchiveWorkbenchClosedNow sets workbench workbenchID's archived_through to
// now, so every closed subtree whose newest close is not after it leaves the
// board ("Archive Closed Targets Now", PROJ-15). Nothing is written per
// target. It is the Go writer for tests and tooling; the only production
// writer is the Desktop's WorkbenchQueries.archiveClosedTargetsNow
// (WatchtowerCore, via GRDB). Both stamp with SQL strftime, never a client
// clock.
func (db *DB) ArchiveWorkbenchClosedNow(workbenchID int64) error {
	res, err := db.Exec(`UPDATE projects SET archived_through = strftime('%Y-%m-%dT%H:%M:%SZ','now'),
		updated_at = strftime('%Y-%m-%dT%H:%M:%SZ','now') WHERE id = ?`, workbenchID)
	if err != nil {
		return fmt.Errorf("archiving workbench %d's closed targets: %w", workbenchID, err)
	}
	return requireAffected(res, fmt.Errorf("workbench %d: %w", workbenchID, ErrWorkbenchNotFound))
}

// ClearWorkbenchArchivedThrough forgets workbench workbenchID's Archive Now
// moment ("Undo Archive Now"): what only the moment archived is back, what
// the age rule archives stays archived. The Desktop's dual path is
// WorkbenchQueries.clearArchivedThrough (WatchtowerCore).
func (db *DB) ClearWorkbenchArchivedThrough(workbenchID int64) error {
	res, err := db.Exec(`UPDATE projects SET archived_through = NULL,
		updated_at = strftime('%Y-%m-%dT%H:%M:%SZ','now') WHERE id = ?`, workbenchID)
	if err != nil {
		return fmt.Errorf("clearing workbench %d's archive moment: %w", workbenchID, err)
	}
	return requireAffected(res, fmt.Errorf("workbench %d: %w", workbenchID, ErrWorkbenchNotFound))
}

// WorkbenchMethodology is a workbench's personal methodology overrides
// (migration 00123, spec 2026-10-15-workbench-configurable-methodology §8):
// "" = NULL, so the folder's .watchtower/workflow.md, else the built-in
// default, applies. Read apart from GetWorkbench (workbenchCols leaves the
// columns out) so a hook running against a database a migration behind fails
// only this read, which resolves to strict (PROJ-13).
type WorkbenchMethodology struct {
	Preset      string // watchtower-flow | none
	AskGuard    string // strict | soft | off
	FinishCheck string // on | off
}

// WorkbenchChecksCarried is when each check was carried over from the folder
// file by the board #558 upgrade (migration 00133); "" = the owner's own
// pick, or never carried.
type WorkbenchChecksCarried struct {
	AskGuard    string
	FinishCheck string
}

// GetWorkbenchChecksCarried returns workbench id's carry-over moments.
func (db *DB) GetWorkbenchChecksCarried(id int64) (WorkbenchChecksCarried, error) {
	var guard, finish sql.NullString
	err := db.QueryRow(`SELECT ask_guard_carried_at, finish_check_carried_at FROM projects WHERE id = ?`, id).Scan(&guard, &finish)
	if errors.Is(err, sql.ErrNoRows) {
		return WorkbenchChecksCarried{}, fmt.Errorf("workbench %d: %w", id, ErrWorkbenchNotFound)
	}
	if err != nil {
		return WorkbenchChecksCarried{}, fmt.Errorf("reading workbench %d carried checks: %w", id, err)
	}
	return WorkbenchChecksCarried{AskGuard: guard.String, FinishCheck: finish.String}, nil
}

// WorkbenchCarryPending is a workbench still marked carry-pending by migration 00133.
type WorkbenchCarryPending struct {
	ID         int64
	FolderPath string
}

// ListWorkbenchesCarryPending returns the workbenches that existed at the
// 00133 upgrade and have not been through the carry-over yet.
func (db *DB) ListWorkbenchesCarryPending() ([]WorkbenchCarryPending, error) {
	rows, err := db.Query(`SELECT id, folder_path FROM projects WHERE methodology_carry_pending = 1 ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("listing carry-pending workbenches: %w", err)
	}
	defer rows.Close()
	var out []WorkbenchCarryPending
	for rows.Next() {
		var w WorkbenchCarryPending
		if err := rows.Scan(&w.ID, &w.FolderPath); err != nil {
			return nil, fmt.Errorf("scanning carry-pending workbench: %w", err)
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// CarryWorkflowChecks is the one-time board #558 carry-over of workbench id,
// in one statement: only while it is carry-pending, askGuard / finishCheck
// ("" = the file asks for nothing weaker) become the owner's setting where
// that setting is unset at write time — a value the owner set meanwhile is
// never overwritten — with now as the carry moment, and the mark is cleared
// either way. It reports whether a pending row was processed.
func (db *DB) CarryWorkflowChecks(id int64, askGuard, finishCheck, now string) (bool, error) {
	res, err := db.Exec(`UPDATE projects SET
		ask_guard_mode = CASE WHEN ask_guard_mode IS NULL AND ?1 <> '' THEN ?1 ELSE ask_guard_mode END,
		ask_guard_carried_at = CASE WHEN ask_guard_mode IS NULL AND ?1 <> '' THEN ?3 ELSE ask_guard_carried_at END,
		finish_check = CASE WHEN finish_check IS NULL AND ?2 <> '' THEN ?2 ELSE finish_check END,
		finish_check_carried_at = CASE WHEN finish_check IS NULL AND ?2 <> '' THEN ?3 ELSE finish_check_carried_at END,
		methodology_carry_pending = 0
		WHERE id = ?4 AND methodology_carry_pending = 1`, askGuard, finishCheck, now, id)
	if err != nil {
		return false, fmt.Errorf("carrying workbench %d checks over: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("carrying workbench %d checks over: %w", id, err)
	}
	return n == 1, nil
}

// GetWorkbenchMethodology returns workbench id's overrides, or
// ErrWorkbenchNotFound.
func (db *DB) GetWorkbenchMethodology(id int64) (WorkbenchMethodology, error) {
	var preset, guard, finish sql.NullString
	err := db.QueryRow(`SELECT methodology_preset, ask_guard_mode, finish_check FROM projects WHERE id = ?`, id).
		Scan(&preset, &guard, &finish)
	if errors.Is(err, sql.ErrNoRows) {
		return WorkbenchMethodology{}, fmt.Errorf("workbench %d: %w", id, ErrWorkbenchNotFound)
	}
	if err != nil {
		return WorkbenchMethodology{}, fmt.Errorf("reading workbench %d methodology: %w", id, err)
	}
	return WorkbenchMethodology{Preset: preset.String, AskGuard: guard.String, FinishCheck: finish.String}, nil
}

// SetWorkbenchMethodology writes all three overrides of workbench id ("" stores
// NULL). The only production writer is `watchtower workbench methodology`,
// which the Desktop runs; the column CHECKs are the value rules. A check whose
// value changes loses its carry-over moment (00133): it is now the owner's pick.
func (db *DB) SetWorkbenchMethodology(id int64, m WorkbenchMethodology) error {
	res, err := db.Exec(`UPDATE projects SET methodology_preset = ?1,
		ask_guard_carried_at = CASE WHEN ask_guard_mode IS ?2 THEN ask_guard_carried_at ELSE NULL END,
		finish_check_carried_at = CASE WHEN finish_check IS ?3 THEN finish_check_carried_at ELSE NULL END,
		ask_guard_mode = ?2, finish_check = ?3,
		updated_at = strftime('%Y-%m-%dT%H:%M:%SZ','now') WHERE id = ?4`,
		methodologyValue(m.Preset), methodologyValue(m.AskGuard), methodologyValue(m.FinishCheck), id)
	if err != nil {
		return fmt.Errorf("setting workbench %d methodology: %w", id, err)
	}
	return requireAffected(res, fmt.Errorf("workbench %d: %w", id, ErrWorkbenchNotFound))
}

// methodologyValue stores "" as NULL.
func methodologyValue(s string) sql.NullString { return sql.NullString{String: s, Valid: s != ""} }

// DeleteWorkbench removes the workbench; the foreign keys cascade to its targets,
// sources and comments, and its folder files' search index entries
// (kb source project_doc, PROJ-08), its code questions and its spec review
// threads go in the same
// transaction, so the delete is all-or-nothing (PROJ-02). The folder install
// is removed by the caller.
func (db *DB) DeleteWorkbench(id int64) error {
	_, err := db.DeleteWorkbenchChats(id)
	return err
}

// DeleteWorkbenchChats is DeleteWorkbench returning the chats the delete
// took with it (its code questions, spec review threads, "Not clear?"
// chats, reviewer threads' and targets' Watchman chats): the caller removes their own chat-work folders after the commit.
func (db *DB) DeleteWorkbenchChats(id int64) (chats []int64, err error) {
	var notify func()
	err = db.WithTx(func(tx *sql.Tx) error {
		var err error
		if chats, err = workbenchChatsTx(tx, id); err != nil {
			return err
		}
		res, err := tx.Exec(`DELETE FROM projects WHERE id = ?`, id)
		if err != nil {
			return fmt.Errorf("deleting workbench %d: %w", id, err)
		}
		if err := requireAffected(res, fmt.Errorf("workbench %d: %w", id, ErrWorkbenchNotFound)); err != nil {
			return err
		}
		if err := deleteWorkbenchDocIndex(tx, id); err != nil {
			return err
		}
		if err := deleteWorkbenchCodeQuestions(tx, id); err != nil {
			return err
		}
		if err := deleteWorkbenchSpecReviewThreads(tx, id); err != nil {
			return err
		}
		if err := deleteWorkbenchChatDrafts(tx, id, chatContextReviewer); err != nil {
			return err
		}
		if err := deleteWorkbenchAskExplainChats(tx, id); err != nil {
			return err
		}
		if err := deleteWorkbenchSessionDecisionDiscussChats(tx, id); err != nil {
			return err
		}
		// Its orchestrator actions still waiting leave Needs approval.
		if _, notify, err = db.closeOrchestratorActionsTx(tx, id, fmt.Sprintf("workbench %d was deleted", id)); err != nil {
			return err
		}
		return deleteWorkbenchOrchestratorTx(tx, id)
	})
	if err != nil {
		return nil, err
	}
	notify()
	return chats, nil
}

// workbenchChatsTx are the ids of workbench id's code questions, spec
// review threads, "Not clear?" chats, reviewer threads' chats and its
// targets' Watchman chats (the chats its delete takes).
func workbenchChatsTx(tx *sql.Tx, id int64) ([]int64, error) {
	prefix := strconv.FormatInt(id, 10) + ":"
	// Its reviewer threads' chats and its targets' Watchman chats go by
	// cascade (review_reviewer_threads_ad, targets_watchman_chat_ad).
	rows, err := tx.Query(`SELECT id FROM chat_conversations
		WHERE context_type IN ('code_question', ?, ?) AND substr(context_id, 1, length(?)) = ?
		UNION SELECT c.id FROM review_reviewer_threads r
		JOIN chat_conversations c ON c.id = r.conversation_id AND c.context_type = 'review_reviewer'
		WHERE r.project_id = ?
		UNION SELECT c.id FROM targets t
		JOIN chat_conversations c ON c.context_type = ? AND c.context_id = CAST(t.id AS TEXT)
		WHERE t.project_id = ?
		UNION SELECT id FROM chat_conversations WHERE context_type = ? AND context_id = CAST(? AS TEXT)`,
		SpecReviewThreadContextType, AskExplainContextType, prefix, prefix, id, WatchmanGoalContextType, id,
		OrchestratorContextType, id)
	if err != nil {
		return nil, fmt.Errorf("deleting workbench %d: reading its chats: %w", id, err)
	}
	defer func() { _ = rows.Close() }()
	var out []int64
	for rows.Next() {
		var c int64
		if err := rows.Scan(&c); err != nil {
			return nil, fmt.Errorf("deleting workbench %d: reading its chats: %w", id, err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("deleting workbench %d: reading its chats: %w", id, err)
	}
	return out, nil
}

// deleteWorkbenchAskExplainChats drops a workbench's "Not clear?" chats on its
// asks: `chat_conversations` rows of context type `owner_ask_explain` whose
// `context_id` starts with `<id>:`, the prefix matched exactly as in
// deleteWorkbenchCodeQuestions. The asks go with the workbench. Their queued
// follow-ups in `chat_queued_drafts` go too: the Desktop keys them by the
// chat's surface key `owner_ask_explain.<id>:<ask>.<conversation>` or, for
// an item chat, `owner_ask_explain.<id>:<ask>:<item>.<conversation>` (spec
// 2026-11-27 D3) (AskExplainDraftKeyPrefix), matched exactly by prefix — the
// one prefix covers both shapes.
func deleteWorkbenchAskExplainChats(tx *sql.Tx, workbenchID int64) error {
	prefix := strconv.FormatInt(workbenchID, 10) + ":"
	if _, err := tx.Exec(`DELETE FROM chat_conversations WHERE context_type = ?
		AND substr(context_id, 1, length(?)) = ?`, AskExplainContextType, prefix, prefix); err != nil {
		return fmt.Errorf("deleting workbench %d ask explain chats: %w", workbenchID, err)
	}
	draftPrefix := AskExplainDraftKeyPrefix(workbenchID)
	if _, err := tx.Exec(`DELETE FROM chat_queued_drafts
		WHERE substr(surface_key, 1, length(?)) = ?`, draftPrefix, draftPrefix); err != nil {
		return fmt.Errorf("deleting workbench %d ask explain drafts: %w", workbenchID, err)
	}
	return nil
}

// AskExplainDraftKeyPrefix is the start of every `chat_queued_drafts`
// surface key of workbench workbenchID's "Not clear?" chats: the Desktop's
// EmbeddedChatKey description `<context_type>.<context_id>.<conversation>`
// with context_id `<workbench>:<ask>` or `<workbench>:<ask>:<item>` (an item
// chat, spec 2026-11-27 D3): both start `<workbench>:`.
func AskExplainDraftKeyPrefix(workbenchID int64) string {
	return AskExplainContextType + "." + strconv.FormatInt(workbenchID, 10) + ":"
}

// deleteWorkbenchCodeQuestions drops a workbench's code questions (spec
// 2026-10-02 §9.4): `chat_conversations` rows of context type
// `code_question` whose `context_id` starts with `<id>:` — the prefix matched
// exactly, so workbench 1 never takes 10's. Their messages, steps and search
// rows go by cascade and the FTS triggers; the questions quote the folder's
// code, so none may outlive the workbench (migration 00104 removed the ones
// earlier deletes left behind).
func deleteWorkbenchCodeQuestions(tx *sql.Tx, workbenchID int64) error {
	prefix := strconv.FormatInt(workbenchID, 10) + ":"
	if _, err := tx.Exec(`DELETE FROM chat_conversations WHERE context_type = 'code_question'
		AND substr(context_id, 1, length(?)) = ?`, prefix, prefix); err != nil {
		return fmt.Errorf("deleting workbench %d code questions: %w", workbenchID, err)
	}
	return nil
}

// deleteWorkbenchSpecReviewThreads drops a workbench's spec review threads
// (spec 2026-11-08 §3): `chat_conversations` rows of context type
// `spec_review_thread` whose `context_id` starts with `<id>:`, the prefix
// matched exactly as in deleteWorkbenchCodeQuestions. A thread lives while an
// ask of its chain does, and the asks go with the workbench. Their queued
// drafts go too.
func deleteWorkbenchSpecReviewThreads(tx *sql.Tx, workbenchID int64) error {
	prefix := strconv.FormatInt(workbenchID, 10) + ":"
	if _, err := tx.Exec(`DELETE FROM chat_conversations WHERE context_type = ?
		AND substr(context_id, 1, length(?)) = ?`, SpecReviewThreadContextType, prefix, prefix); err != nil {
		return fmt.Errorf("deleting workbench %d spec review threads: %w", workbenchID, err)
	}
	return deleteWorkbenchChatDrafts(tx, workbenchID, SpecReviewThreadContextType)
}

// deleteWorkbenchChatDrafts drops the queued drafts of a workbench's chats of
// one context type: the Desktop keys them `<context_type>.<id>:…`, the prefix
// matched exactly as in deleteWorkbenchCodeQuestions.
func deleteWorkbenchChatDrafts(tx *sql.Tx, workbenchID int64, contextType string) error {
	prefix := fmt.Sprintf("%s.%d:", contextType, workbenchID)
	if _, err := tx.Exec(`DELETE FROM chat_queued_drafts
		WHERE substr(surface_key, 1, length(?)) = ?`, prefix, prefix); err != nil {
		return fmt.Errorf("deleting workbench %d %s drafts: %w", workbenchID, contextType, err)
	}
	return nil
}

// deleteWorkbenchDocIndex drops a workbench's folder files from the knowledge index
// (kb_chunks first: the FTS triggers hang off it).
func deleteWorkbenchDocIndex(tx *sql.Tx, workbenchID int64) error {
	const docs = `SELECT id FROM kb_documents WHERE source = 'project_doc'
		AND json_extract(anchor_json, '$.project_id') = ?`
	pid := strconv.FormatInt(workbenchID, 10)
	if _, err := tx.Exec(`DELETE FROM kb_chunks WHERE doc_id IN (`+docs+`)`, pid); err != nil {
		return fmt.Errorf("deleting workbench %d search index: %w", workbenchID, err)
	}
	if _, err := tx.Exec(`DELETE FROM kb_documents WHERE id IN (`+docs+`)`, pid); err != nil {
		return fmt.Errorf("deleting workbench %d search index: %w", workbenchID, err)
	}
	return nil
}

func requireAffected(res sql.Result, notFound error) error {
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return notFound
	}
	return nil
}

// requireWorkbench fails with ErrWorkbenchNotFound unless workbench id exists.
func requireWorkbench(q targetsQuerier, id int64) error {
	var one int
	err := q.QueryRow(`SELECT 1 FROM projects WHERE id = ?`, id).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("workbench %d: %w", id, ErrWorkbenchNotFound)
	}
	if err != nil {
		return fmt.Errorf("checking workbench %d: %w", id, err)
	}
	return nil
}

const targetWorkbenchQuery = `SELECT project_id FROM targets WHERE id = ?`

// checkTargetInWorkbench fails with ErrNotInWorkbench unless target id is on
// workbench workbenchID's board.
func checkTargetInWorkbench(q targetsQuerier, workbenchID, id int64) error {
	return checkOwnedBy(q, targetWorkbenchQuery, "target", workbenchID, id)
}

func checkOwnedBy(q targetsQuerier, query, noun string, workbenchID, id int64) error {
	var owner sql.NullInt64
	err := q.QueryRow(query, id).Scan(&owner)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return fmt.Errorf("%s %d does not exist: %w", noun, id, ErrNotInWorkbench)
	case err != nil:
		return fmt.Errorf("checking %s %d: %w", noun, id, err)
	case !owner.Valid || owner.Int64 != workbenchID:
		return fmt.Errorf("%s %d: %w", noun, id, ErrNotInWorkbench)
	}
	return nil
}

// AddWorkbenchSource adds a source; adding an existing (kind, ref) again returns
// the existing row's id.
func (db *DB) AddWorkbenchSource(s WorkbenchSource) (int64, error) {
	if !workbenchSourceKinds[s.Kind] {
		return 0, fmt.Errorf("invalid workbench source kind %q", s.Kind)
	}
	if strings.TrimSpace(s.Ref) == "" {
		return 0, errors.New("workbench source ref is required")
	}
	if _, err := db.Exec(`INSERT INTO project_sources (project_id, kind, ref, label) VALUES (?, ?, ?, ?)
		ON CONFLICT(project_id, kind, ref) DO NOTHING`, s.WorkbenchID, s.Kind, s.Ref, s.Label); err != nil {
		return 0, fmt.Errorf("adding workbench source: %w", err)
	}
	var id int64
	if err := db.QueryRow(`SELECT id FROM project_sources WHERE project_id = ? AND kind = ? AND ref = ?`,
		s.WorkbenchID, s.Kind, s.Ref).Scan(&id); err != nil {
		return 0, fmt.Errorf("reading workbench source id: %w", err)
	}
	return id, nil
}

// RemoveWorkbenchSource deletes one source of the workbench.
func (db *DB) RemoveWorkbenchSource(workbenchID, sourceID int64) error {
	res, err := db.Exec(`DELETE FROM project_sources WHERE id = ? AND project_id = ?`, sourceID, workbenchID)
	if err != nil {
		return fmt.Errorf("removing workbench source %d: %w", sourceID, err)
	}
	return requireAffected(res, fmt.Errorf("workbench source %d: %w", sourceID, ErrNotInWorkbench))
}

// ListWorkbenchSources returns the workbench's sources by kind, then id.
func (db *DB) ListWorkbenchSources(workbenchID int64) ([]WorkbenchSource, error) {
	rows, err := db.Query(`SELECT id, project_id, kind, ref, label FROM project_sources
		WHERE project_id = ? ORDER BY kind, id`, workbenchID)
	if err != nil {
		return nil, fmt.Errorf("listing workbench sources: %w", err)
	}
	defer rows.Close()
	var out []WorkbenchSource
	for rows.Next() {
		var s WorkbenchSource
		if err := rows.Scan(&s.ID, &s.WorkbenchID, &s.Kind, &s.Ref, &s.Label); err != nil {
			return nil, fmt.Errorf("scanning workbench source: %w", err)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}
