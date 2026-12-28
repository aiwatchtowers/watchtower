package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"watchtower/internal/asks"
)

// OwnerAsk is the agent's ask of the owner on a workbench: a document review,
// a check or questions (spec 2026-10-03-workbench-owner-asks Part 2). Go
// writes open, withdrawn and delivered; the Desktop writes only
// open -> answered, with Answer and AnsweredAt.
type OwnerAsk struct {
	ID              int64
	WorkbenchID     int64
	SessionID       sql.NullInt64 // terminal_sessions row; NULL = an external terminal or a gone session
	TargetID        sql.NullInt64
	Kind            string // review | check | question | folder (AskKind*)
	Title           string
	Summary         string
	Changes         string // review re-round: what changed
	Payload         string // JSON: focus, questions, checklist
	DocPath         string // review only
	DocSnapshot     string // review only; left empty by the list readers
	PreviousAskID   sql.NullInt64
	Status          string // open | answered | delivered | withdrawn
	WithdrawnReason string // agent | superseded, on withdrawn only
	Answer          string // JSON, Desktop-written
	CreatedAt       string
	AnsweredAt      string
	DeliveredAt     string
	Level           string // quick | full (asks.Level, stored); '' on insert = full
	Origin          string // agent | chat; '' on insert = agent
	ChatAskedAt     string // origin chat only: when it was asked in the terminal (agent_state_at format)
	WithdrawnAt     string // when it was withdrawn (created_at's format); '' while not, or withdrawn before 00107
	// AutomationRunID is the automation run the ask belongs to (00122); NULL = not an automation's.
	AutomationRunID sql.NullInt64
	// DocType is a review ask's document kind (00158): design | spec | plan | other; '' for any other ask.
	DocType string
	// DocFolderID is the workbench folder DocPath is relative to (00209);
	// NULL = the home folder.
	DocFolderID sql.NullInt64
}

// The kinds of an ask (owner_asks.kind); folder is the agent's suggestion to
// put a folder on the bench (00209).
const (
	AskKindReview   = "review"
	AskKindCheck    = "check"
	AskKindQuestion = "question"
	AskKindFolder   = "folder"
)

// OwnerAskFilter selects the asks of one workbench.
type OwnerAskFilter struct {
	// Statuses keeps these statuses; empty = answered and open (list_asks' default).
	Statuses []string
	// SessionID keeps one session's asks; 0 = any.
	SessionID int64
	// Limit caps the rows; 0 = no cap.
	Limit int
	// ExcludeAutomation leaves automation runs' asks out (a session-side
	// reader: list_asks).
	ExcludeAutomation bool
	// ExcludeSpecLoop leaves out asks whose spec review is still in the
	// author loop (hidden from the owner until it ends).
	ExcludeSpecLoop bool
}

// Withdrawn reasons (owner_asks.withdrawn_reason).
const (
	WithdrawnByAgent    = "agent"
	WithdrawnSuperseded = "superseded"
)

var (
	ErrAskNotFound = errors.New("ask not found")
	ErrAskNotOpen  = errors.New("not open")
	// ErrTooManyOpenAsks refuses an ask past the per-workbench cap; its text
	// is the agent-facing message.
	ErrTooManyOpenAsks = fmt.Errorf("too many open asks (%d) — withdraw or wait for answers", asks.MaxOpenPerWorkbench)
)

const (
	ownerAskHead = `a.id, a.project_id, a.session_id, a.target_id, a.kind, a.title, a.summary, a.changes,
	a.payload, a.doc_path, `
	ownerAskTail = `, a.previous_ask_id, a.status, a.withdrawn_reason, a.answer, a.created_at,
	a.answered_at, a.delivered_at, a.level, a.origin, a.chat_asked_at, a.withdrawn_at, a.automation_run_id, a.doc_type, `
	// ownerAskListCols leaves doc_snapshot out: it holds up to 2 MiB a row.
	// Writes only (the database is migrated); readers use askCols.
	ownerAskListCols = ownerAskHead + `''` + ownerAskTail + `a.doc_folder_id`
)

// askCols is the ask columns, doc_snapshot included when withSnapshot, for a reader
// outside a transaction. doc_folder_id (00209) reads as NULL on a database
// not yet migrated past it: `workbench asks` and the ask guard open the
// database without migrating. A write path (the database is migrated) uses
// the constants.
func (db *DB) askCols(ctx context.Context, withSnapshot bool) (string, error) {
	snapshot := `''`
	if withSnapshot {
		snapshot = `a.doc_snapshot`
	}
	folder := `a.doc_folder_id`
	ok, err := db.hasColumnsCached(ctx, "owner_asks", "doc_folder_id")
	if err != nil {
		return "", err
	}
	if !ok {
		folder = `NULL`
	}
	return ownerAskHead + snapshot + ownerAskTail + folder, nil
}

// answeredForSessionPredicate (over alias a, s = the LEFT JOINed session):
// the ask's session is the given one, none, or a row that is gone.
const answeredForSessionPredicate = `(a.session_id = ? OR a.session_id IS NULL OR s.id IS NULL)`

// notAutomationAsk (over alias a) keeps the asks no automation run filed:
// every session-side reader applies it, so an automation's ask never reaches
// a session (its run waits for the answer itself).
const notAutomationAsk = `a.automation_run_id IS NULL`

func scanOwnerAsk(row interface{ Scan(...any) error }) (*OwnerAsk, error) {
	var a OwnerAsk
	if err := row.Scan(&a.ID, &a.WorkbenchID, &a.SessionID, &a.TargetID, &a.Kind, &a.Title, &a.Summary, &a.Changes,
		&a.Payload, &a.DocPath, &a.DocSnapshot, &a.PreviousAskID, &a.Status, &a.WithdrawnReason, &a.Answer,
		&a.CreatedAt, &a.AnsweredAt, &a.DeliveredAt, &a.Level, &a.Origin, &a.ChatAskedAt, &a.WithdrawnAt, &a.AutomationRunID, &a.DocType, &a.DocFolderID); err != nil {
		return nil, err
	}
	return &a, nil
}

// InsertOwnerAsk files a as a new open ask of a.WorkbenchID inside the
// caller's transaction (status and answer fields are ignored). A previous ask
// that is still open is withdrawn as superseded in the same transaction, and
// its id comes back as superseded (0 when there was nothing to supersede). An
// ask past asks.MaxOpenPerWorkbench open asks fails with ErrTooManyOpenAsks;
// the caller's rollback then undoes the supersede too. The target, the
// session and the previous ask (of the same kind) must belong to the
// workbench. An empty Level stores full and an empty Origin agent; an ask of
// origin chat needs ChatAskedAt and any other must leave it empty (refused
// otherwise, before anything is written).
func (db *DB) InsertOwnerAsk(tx *sql.Tx, a OwnerAsk) (id, superseded int64, err error) {
	if a.Level == "" {
		a.Level = asks.LevelFull
	}
	if a.Origin == "" {
		a.Origin = asks.OriginAgent
	}
	if (a.Origin == asks.OriginChat) != (a.ChatAskedAt != "") {
		return 0, 0, fmt.Errorf("chat_asked_at: set exactly when origin is %s (origin %q, chat_asked_at %q)",
			asks.OriginChat, a.Origin, a.ChatAskedAt)
	}
	if a.TargetID.Valid {
		if err := checkTargetInWorkbench(tx, a.WorkbenchID, a.TargetID.Int64); err != nil {
			return 0, 0, err
		}
	}
	if a.SessionID.Valid {
		if err := checkOwnedBy(tx, `SELECT project_id FROM terminal_sessions WHERE id = ?`,
			"terminal session", a.WorkbenchID, a.SessionID.Int64); err != nil {
			return 0, 0, err
		}
	}
	if a.DocFolderID.Valid {
		if err := checkOwnedBy(tx, workbenchFolderOwnerQuery, "workbench folder", a.WorkbenchID, a.DocFolderID.Int64); err != nil {
			return 0, 0, err
		}
	}
	if a.PreviousAskID.Valid {
		if superseded, err = supersedeOwnerAsk(tx, a); err != nil {
			return 0, 0, err
		}
	}
	open, err := countOpenOwnerAsks(tx, a.WorkbenchID)
	if err != nil {
		return 0, 0, err
	}
	if open >= asks.MaxOpenPerWorkbench {
		return 0, 0, ErrTooManyOpenAsks
	}
	if a.Payload == "" {
		a.Payload = "{}"
	}
	res, err := tx.Exec(`INSERT INTO owner_asks
		(project_id, session_id, target_id, kind, title, summary, changes, payload, doc_path, doc_snapshot, previous_ask_id,
		 level, origin, chat_asked_at, automation_run_id, doc_type, doc_folder_id)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		a.WorkbenchID, a.SessionID, a.TargetID, a.Kind, a.Title, a.Summary, a.Changes, a.Payload,
		a.DocPath, a.DocSnapshot, a.PreviousAskID, a.Level, a.Origin, a.ChatAskedAt, a.AutomationRunID, a.DocType,
		a.DocFolderID)
	if err != nil {
		return 0, 0, fmt.Errorf("inserting ask: %w", err)
	}
	id, err = res.LastInsertId()
	if err != nil {
		return 0, 0, err
	}
	return id, superseded, nil
}

// FolderAskPayload is a folder ask's payload (00209, spec 2026-11-18 §4 item
// 4): the folder the agent suggests, its repository root, how many tool
// calls of the session touched it, the agent's reason and, when the folder
// is on another bench, that bench (the card offers the merge).
type FolderAskPayload struct {
	Path       string           `json:"path"`
	RepoRoot   string           `json:"repo_root"`
	Touches    int              `json:"touches"`
	Why        string           `json:"why"`
	OtherBench *FolderAskOthers `json:"other_bench,omitempty"`
}

// FolderAskOthers is the bench a suggested folder is on.
type FolderAskOthers struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// OpenFolderAsk is the id of workbench workbenchID's open folder ask for
// path (its payload's path, compared NOCASE), read inside tx; 0 when there
// is none. One open folder ask per bench and path (spec §6.7).
func (db *DB) OpenFolderAsk(tx *sql.Tx, workbenchID int64, path string) (int64, error) {
	var id int64
	err := tx.QueryRow(`SELECT id FROM owner_asks WHERE project_id = ? AND kind = 'folder' AND status = 'open'
		AND json_extract(payload, '$.path') = ? COLLATE NOCASE ORDER BY id LIMIT 1`, workbenchID, path).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("finding the open folder ask of workbench %d for %s: %w", workbenchID, path, err)
	}
	return id, nil
}

// CountOpenOwnerAsks returns how many asks of workbench workbenchID are open —
// for a refusal before anything is recorded; InsertOwnerAsk enforces the cap.
func (db *DB) CountOpenOwnerAsks(workbenchID int64) (int, error) {
	return countOpenOwnerAsks(db, workbenchID)
}

func countOpenOwnerAsks(q targetsQuerier, workbenchID int64) (int, error) {
	var open int
	if err := q.QueryRow(`SELECT COUNT(*) FROM owner_asks WHERE project_id = ? AND status = 'open'`,
		workbenchID).Scan(&open); err != nil {
		return 0, fmt.Errorf("counting open asks: %w", err)
	}
	return open, nil
}

// supersedeOwnerAsk withdraws a.PreviousAskID as superseded when it is still
// open and returns its id; an ask in any other status is left alone (0).
func supersedeOwnerAsk(tx *sql.Tx, a OwnerAsk) (int64, error) {
	prev, err := getOwnerAsk(tx, ownerAskListCols, a.WorkbenchID, a.PreviousAskID.Int64)
	if err != nil {
		return 0, err
	}
	if prev.Kind != a.Kind {
		return 0, fmt.Errorf("previous_ask_id: ask %d is a %s ask, not a %s ask", prev.ID, prev.Kind, a.Kind)
	}
	if prev.Status != "open" {
		return 0, nil
	}
	if _, err := tx.Exec(`UPDATE owner_asks SET status = 'withdrawn', withdrawn_reason = ?, withdrawn_at = `+askNowSQL+`
		WHERE id = ? AND status = 'open'`, WithdrawnSuperseded, prev.ID); err != nil {
		return 0, fmt.Errorf("superseding ask %d: %w", prev.ID, err)
	}
	return prev.ID, nil
}

// askCreatedAtLayout is the form of owner_asks.created_at and withdrawn_at
// (askNowSQL in SQL).
const askCreatedAtLayout = "2006-01-02T15:04:05Z"

// askNowSQL is the current time in askCreatedAtLayout, as created_at's default.
const askNowSQL = `strftime('%Y-%m-%dT%H:%M:%SZ','now')`

// LastWithdrawnByTitle returns workbench workbenchID's ask of kind the agent
// withdrew (withdrawn_reason agent) most recently, at or after since, whose
// asks.NormalizeTitle equals normTitle; nil when there is none. Another kind
// never matches: a revision must keep the kind, nor does an automation's ask. An ask
// withdrawn before migration 00107 has no withdrawn_at and never matches.
// DocSnapshot is left empty.
func (db *DB) LastWithdrawnByTitle(workbenchID int64, kind, normTitle string, since time.Time) (*OwnerAsk, error) {
	cols, err := db.askCols(context.Background(), false)
	if err != nil {
		return nil, err
	}
	list, err := db.queryOwnerAsks(context.Background(), `SELECT `+cols+` FROM owner_asks a
		WHERE a.project_id = ? AND a.kind = ? AND a.status = 'withdrawn' AND a.withdrawn_reason = ? AND a.withdrawn_at >= ?
		AND `+notAutomationAsk+`
		ORDER BY a.withdrawn_at DESC, a.id DESC`, workbenchID, kind, WithdrawnByAgent, since.UTC().Format(askCreatedAtLayout))
	if err != nil {
		return nil, err
	}
	for i := range list {
		if asks.NormalizeTitle(list[i].Title) == normTitle {
			return &list[i], nil
		}
	}
	return nil, nil
}

// RecentOpenQuestionAsk returns session sessionID's newest open question ask
// filed at or after since, other than excludeID (0 = none: the ask the new
// one supersedes), for ask_owner's series hint; nil when there is none (an
// automation's ask never counts). Call
// it before filing the new ask, which would otherwise find itself.
// DocSnapshot is left empty.
func (db *DB) RecentOpenQuestionAsk(sessionID int64, since time.Time, excludeID int64) (*OwnerAsk, error) {
	cols, err := db.askCols(context.Background(), false)
	if err != nil {
		return nil, err
	}
	list, err := db.queryOwnerAsks(context.Background(), `SELECT `+cols+` FROM owner_asks a
		WHERE a.session_id = ? AND a.status = 'open' AND a.kind = 'question' AND a.created_at >= ? AND a.id != ?
		AND `+notAutomationAsk+`
		ORDER BY a.id DESC LIMIT 1`, sessionID, since.UTC().Format(askCreatedAtLayout), excludeID)
	if err != nil || len(list) == 0 {
		return nil, err
	}
	return &list[0], nil
}

// GetOwnerAsk returns ask id of workbench workbenchID, snapshot included;
// another workbench's ask is ErrAskNotFound.
func (db *DB) GetOwnerAsk(workbenchID, id int64) (*OwnerAsk, error) {
	cols, err := db.askCols(context.Background(), true)
	if err != nil {
		return nil, err
	}
	return getOwnerAsk(db, cols, workbenchID, id)
}

// OwnerAskOpenTx reports, inside tx, whether ask id exists and is open
// (a Watchman park's re-read before its finish).
func (db *DB) OwnerAskOpenTx(tx *sql.Tx, id int64) (bool, error) {
	var status string
	err := tx.QueryRow(`SELECT status FROM owner_asks WHERE id = ?`, id).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading the status of ask %d: %w", id, err)
	}
	return status == "open", nil
}

// GetOwnerAskByID returns ask id of any workbench, snapshot included, or
// ErrAskNotFound: for a caller that knows only the id (the spec reviewer).
func (db *DB) GetOwnerAskByID(id int64) (*OwnerAsk, error) {
	return db.getOwnerAskByID(id, true)
}

// GetOwnerAskMetaByID is GetOwnerAskByID with the document snapshot left
// empty: for a caller that needs only the status, the type and the path
// (Watchman's lease filter, once per probe).
func (db *DB) GetOwnerAskMetaByID(id int64) (*OwnerAsk, error) {
	return db.getOwnerAskByID(id, false)
}

func (db *DB) getOwnerAskByID(id int64, withSnapshot bool) (*OwnerAsk, error) {
	cols, err := db.askCols(context.Background(), withSnapshot)
	if err != nil {
		return nil, err
	}
	a, err := scanOwnerAsk(db.QueryRow(`SELECT `+cols+` FROM owner_asks a WHERE a.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("ask %d: %w", id, ErrAskNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("loading ask %d: %w", id, err)
	}
	return a, nil
}

// OwnerAskWorkbenchID is the workbench ask id belongs to, or ErrAskNotFound:
// one column, for a caller that only routes by the ask (a chat resolving its
// workbench on every tool call).
func (db *DB) OwnerAskWorkbenchID(id int64) (int64, error) {
	var wb int64
	err := db.QueryRow(`SELECT project_id FROM owner_asks WHERE id = ?`, id).Scan(&wb)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("ask %d: %w", id, ErrAskNotFound)
	}
	if err != nil {
		return 0, fmt.Errorf("loading the workbench of ask %d: %w", id, err)
	}
	return wb, nil
}

func getOwnerAsk(q targetsQuerier, cols string, workbenchID, id int64) (*OwnerAsk, error) {
	a, err := scanOwnerAsk(q.QueryRow(`SELECT `+cols+` FROM owner_asks a WHERE a.id = ? AND a.project_id = ?`, id, workbenchID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("ask %d: %w", id, ErrAskNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("loading ask %d: %w", id, err)
	}
	return a, nil
}

// AskInSpecLoopSQL is the predicate "this ask is hidden in the spec review's
// author loop" over an owner_asks row aliased alias: a spec_reviews row with
// loop = 'author' exists for it. Owner-facing reads use "NOT " + it.
func AskInSpecLoopSQL(alias string) string {
	return "EXISTS (SELECT 1 FROM spec_reviews r WHERE r.ask_id = " + alias + ".id AND r.loop = 'author')"
}

// SpecLoopRoundSQL is a scalar subquery: the highest spec review round among
// the open asks hidden in the author loop of the session whose id sessionCol
// names (0 = none). Its aliases (sr, a2) cannot clash with a caller's "a".
func SpecLoopRoundSQL(sessionCol string) string {
	return "(SELECT COALESCE(MAX(sr.round), 0) FROM spec_reviews sr JOIN owner_asks a2 ON a2.id = sr.ask_id" +
		" WHERE a2.session_id = " + sessionCol + " AND a2.status = 'open' AND sr.loop = 'author')"
}

// ListOwnerAsks returns workbench workbenchID's asks matching f, answered first,
// then open, then the rest, newest first within each; DocSnapshot is left empty.
func (db *DB) ListOwnerAsks(workbenchID int64, f OwnerAskFilter) ([]OwnerAsk, error) {
	return db.ListOwnerAsksContext(context.Background(), workbenchID, f)
}

// ListOwnerAsksContext is ListOwnerAsks under ctx.
func (db *DB) ListOwnerAsksContext(ctx context.Context, workbenchID int64, f OwnerAskFilter) ([]OwnerAsk, error) {
	statuses := f.Statuses
	if len(statuses) == 0 {
		statuses = []string{"answered", "open"}
	}
	cols, err := db.askCols(ctx, false)
	if err != nil {
		return nil, err
	}
	q := `SELECT ` + cols + ` FROM owner_asks a WHERE a.project_id = ?
		AND a.status IN (?` + strings.Repeat(", ?", len(statuses)-1) + `)`
	args := []any{workbenchID}
	for _, s := range statuses {
		args = append(args, s)
	}
	if f.SessionID != 0 {
		q += ` AND a.session_id = ?`
		args = append(args, f.SessionID)
	}
	if f.ExcludeAutomation {
		q += ` AND ` + notAutomationAsk
	}
	if f.ExcludeSpecLoop {
		q += ` AND NOT ` + AskInSpecLoopSQL("a")
	}
	q += ` ORDER BY CASE a.status WHEN 'answered' THEN 0 WHEN 'open' THEN 1 ELSE 2 END, a.id DESC`
	if f.Limit > 0 {
		q += ` LIMIT ?`
		args = append(args, f.Limit)
	}
	return db.queryOwnerAsks(ctx, q, args...)
}

func (db *DB) queryOwnerAsks(ctx context.Context, q string, args ...any) ([]OwnerAsk, error) {
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("listing asks: %w", err)
	}
	defer rows.Close()
	var out []OwnerAsk
	for rows.Next() {
		a, err := scanOwnerAsk(rows)
		if err != nil {
			return nil, fmt.Errorf("scanning ask: %w", err)
		}
		out = append(out, *a)
	}
	return out, rows.Err()
}

// WithdrawOwnerAsk withdraws open ask id of workbench workbenchID for reason
// (WithdrawnByAgent or WithdrawnSuperseded). An ask in any other status fails
// with ErrAskNotOpen ("ask N is <status>"), another workbench's with
// ErrAskNotFound.
func (db *DB) WithdrawOwnerAsk(workbenchID, id int64, reason string) error {
	if reason != WithdrawnByAgent && reason != WithdrawnSuperseded {
		return fmt.Errorf("invalid withdrawn reason %q", reason)
	}
	cols, err := db.askCols(context.Background(), false) // before the transaction: the pool holds one connection
	if err != nil {
		return err
	}
	return db.WithTx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE owner_asks SET status = 'withdrawn', withdrawn_reason = ?, withdrawn_at = `+askNowSQL+`
			WHERE id = ? AND project_id = ? AND status = 'open'`, reason, id, workbenchID)
		if err != nil {
			return fmt.Errorf("withdrawing ask %d: %w", id, err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 1 {
			return nil
		}
		a, err := getOwnerAsk(tx, cols, workbenchID, id)
		if err != nil {
			return err
		}
		return fmt.Errorf("ask %d is %s: %w", id, a.Status, ErrAskNotOpen)
	})
}

// MarkOwnerAskDelivered moves answered ask id of workbench workbenchID to
// delivered (get_ask has read the answer) and reports whether it did; an ask
// in any other status, or of another workbench, is left alone (false).
func (db *DB) MarkOwnerAskDelivered(workbenchID, id int64) (bool, error) {
	res, err := db.Exec(`UPDATE owner_asks SET status = 'delivered',
		delivered_at = strftime('%Y-%m-%dT%H:%M:%SZ','now')
		WHERE id = ? AND project_id = ? AND status = 'answered'`, id, workbenchID)
	if err != nil {
		return false, fmt.Errorf("delivering ask %d: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// MarkAskLineUnknown records that ask id's answer line went to its session
// natively and the session never confirmed it (it may have arrived). Only an
// ask still 'answered' is marked; nothing clears the mark (00254).
func (db *DB) MarkAskLineUnknown(id int64) error {
	if _, err := db.Exec(`UPDATE owner_asks SET line_unknown = 1 WHERE id = ? AND status = 'answered'`, id); err != nil {
		return fmt.Errorf("marking ask %d line unknown: %w", id, err)
	}
	return nil
}

// AnsweredAsksForBrief returns workbench workbenchID's answered asks for the
// brief of session sessionID (0 = no session): those of that session, of no
// session or of a session row that is gone, oldest answer first; others counts
// the answered asks of the workbench's other sessions. An automation's ask is
// in neither. DocSnapshot is left empty.
func (db *DB) AnsweredAsksForBrief(workbenchID, sessionID int64) (list []OwnerAsk, others int, err error) {
	const from = ` FROM owner_asks a LEFT JOIN terminal_sessions s ON s.id = a.session_id
		WHERE a.project_id = ? AND a.status = 'answered' AND ` + notAutomationAsk + ` AND `
	cols, err := db.askCols(context.Background(), false)
	if err != nil {
		return nil, 0, err
	}
	list, err = db.queryOwnerAsks(context.Background(), `SELECT `+cols+from+answeredForSessionPredicate+
		` ORDER BY a.answered_at, a.id`, workbenchID, sessionID)
	if err != nil {
		return nil, 0, err
	}
	if err := db.QueryRow(`SELECT COUNT(*)`+from+`NOT `+answeredForSessionPredicate,
		workbenchID, sessionID).Scan(&others); err != nil {
		return nil, 0, fmt.Errorf("counting other sessions' answered asks: %w", err)
	}
	return list, others, nil
}

// endedRunAskSQL (over alias a) selects the open asks whose automation run
// has ended.
const endedRunAskSQL = `a.status = 'open' AND a.automation_run_id IN (
	SELECT id FROM automation_runs WHERE status NOT IN ('queued','running','waiting'))`

// WithdrawAsksOfEndedAutomationRuns withdraws (WithdrawnByAgent) every open
// ask whose automation run has ended — a daemon restart, or a cancel racing
// the ask's insert, leaves one no run waits for — and returns how many. The
// executor calls it on every poll, so it checks read-only first.
func (db *DB) WithdrawAsksOfEndedAutomationRuns() (int, error) {
	var found bool
	if err := db.QueryRow(`SELECT EXISTS (SELECT 1 FROM owner_asks a WHERE ` + endedRunAskSQL + `)`).Scan(&found); err != nil {
		return 0, fmt.Errorf("finding asks of ended automation runs: %w", err)
	}
	if !found {
		return 0, nil
	}
	res, err := db.Exec(`UPDATE owner_asks AS a SET status = 'withdrawn', withdrawn_reason = ?, withdrawn_at = `+askNowSQL+`
		WHERE `+endedRunAskSQL, WithdrawnByAgent)
	if err != nil {
		return 0, fmt.Errorf("withdrawing asks of ended automation runs: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("withdrawing asks of ended automation runs: %w", err)
	}
	return int(n), nil
}
