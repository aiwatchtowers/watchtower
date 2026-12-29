// Package agentbus holds the coordination state agents of one workbench
// share: claims (spec 2026-12-13-agent-bus-design §4.3), and the channels and
// wakes other files of this package add.
package agentbus

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"

	"watchtower/internal/db"
	"watchtower/internal/workbenchfolders"
)

// Claim refusal codes ("<code>: <sentence>", spec D42).
const (
	CodeHeldBy      = "held_by"
	CodeNotYours    = "not_yours"
	CodeInvalidKey  = "invalid_key"
	CodeInvalidNote = "invalid_note"
)

// MaxKeyRunes bounds a claim key; MaxNoteRunes its note.
const (
	MaxKeyRunes  = 120
	MaxNoteRunes = 300
)

// StaleAfter is how long a holder with no live run may show no agent
// activity before its claims are released.
const StaleAfter = 24 * time.Hour

// MergeClaimPrefix starts the key a session takes before it merges into the
// umbrella branch ("merge:<branch>"). The step it guards is short, so such a
// claim is released once its holder has no live run and both the claim and the
// holder's last activity are older than MergeStaleAfter; StaleAfter does not
// apply to it.
const (
	MergeClaimPrefix = "merge:"
	MergeStaleAfter  = 10 * time.Minute
)

// launchGrace is how long before the sweep's clock a launch counts as one
// the live read may have missed. Every launch writes the row's
// last_active_at before it asks the host for the run (the Desktop's open and
// Start fresh through TerminalSessionQueries.touch, Go's reopen in
// sessionstart), a Codex row's too, which writes nothing else before its
// first SessionStart; the run reaches the host's runs (live) only later, and
// its first hook later still. A holder touched within this grace keeps its
// claims for this sweep; a later sweep that still finds no run releases
// them.
const launchGrace = time.Minute

// claimTimeLayout is session_claims.created_at's column default form.
const claimTimeLayout = "2006-01-02T15:04:05Z"

func refuse(code, format string, args ...any) error {
	return &workbenchfolders.Refusal{Code: code, Detail: fmt.Sprintf(format, args...)}
}

// foldKey is s as the filesystem compares names: NFC, Unicode case folded
// (so "Σ" and "ς" are one key).
func foldKey(s string) string {
	return norm.NFC.String(cases.Fold().String(norm.NFC.String(s)))
}

// NormalizeKey trims and case-folds a claim key; 1-120 runes remain.
func NormalizeKey(s string) (string, error) {
	if !utf8.ValidString(s) {
		return "", refuse(CodeInvalidKey, "key: must be valid UTF-8.")
	}
	k := foldKey(strings.TrimSpace(s))
	if k == "" {
		return "", refuse(CodeInvalidKey, "key: required.")
	}
	if utf8.RuneCountInString(k) > MaxKeyRunes {
		return "", refuse(CodeInvalidKey, "key: at most %d characters.", MaxKeyRunes)
	}
	return k, nil
}

// Claim is one held key.
type Claim struct {
	Key          string
	SessionID    int64
	SessionTitle string
	Note         string
	Since        string
}

// querier is what the read helpers need; *db.DB and *sql.Tx satisfy it.
type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// takeSeamFn lets a test act inside Take's retry loop: stage "insert" is
// before an insert, "conflict" after an insert lost to a holder and before
// the holder is read.
var takeSeamFn func(stage string, attempt int)

func takeSeam(stage string, attempt int) {
	if takeSeamFn != nil {
		takeSeamFn(stage, attempt)
	}
}

// Take claims key for sessionID in the workbench. One autocommit insert: of
// two takes of a key the primary key lets the first commit win and the other
// gets held_by with the holder's id, title, time and note. A key the caller
// already holds is a no-op success.
func Take(ctx context.Context, d *db.DB, workbenchID, sessionID int64, key, note string, now time.Time) error {
	if !utf8.ValidString(note) {
		return refuse(CodeInvalidNote, "note: must be valid UTF-8.")
	}
	if utf8.RuneCountInString(note) > MaxNoteRunes {
		return refuse(CodeInvalidNote, "note: at most %d characters.", MaxNoteRunes)
	}
	// A holder released between the insert and the read gives the key back:
	// one more insert settles it.
	for attempt := range 2 {
		takeSeam("insert", attempt)
		res, err := d.ExecContext(ctx, `INSERT INTO session_claims (workbench_id, key, session_id, note, created_at)
			VALUES (?, ?, ?, ?, ?) ON CONFLICT (workbench_id, key) DO NOTHING`,
			workbenchID, key, sessionID, note, now.UTC().Format(claimTimeLayout))
		if err != nil {
			return fmt.Errorf("taking claim %q: %w", key, err)
		}
		if n, err := res.RowsAffected(); err != nil || n == 1 {
			return err //nolint:wrapcheck // nil, or the driver's own message
		}
		takeSeam("conflict", attempt)
		holder, ok, err := holderOf(ctx, d, workbenchID, key)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		if holder.SessionID == sessionID {
			return nil
		}
		return heldByErr(holder)
	}
	return fmt.Errorf("taking claim %q: the holder kept changing", key)
}

func heldByErr(holder Claim) error {
	detail := fmt.Sprintf("#%d “%s” since %s", holder.SessionID, holder.SessionTitle, holder.Since)
	if holder.Note != "" {
		detail += " — " + holder.Note
	}
	return refuse(CodeHeldBy, "%s", detail)
}

func notYoursErr(key string, holder Claim) error {
	return refuse(CodeNotYours, "claim %q is held by #%d “%s”; only the holder releases it.", key, holder.SessionID, holder.SessionTitle)
}

// Conflict is the refusal a Take (or, with release, a Release) of key by
// sessionID would get right now, nil when it would go through. It lets a
// caller refuse before writing an audit row; Take and Release still decide
// for themselves, so a claim changing in between is caught there.
func Conflict(ctx context.Context, d *db.DB, workbenchID, sessionID int64, key string, release bool) error {
	holder, ok, err := holderOf(ctx, d, workbenchID, key)
	if err != nil || !ok || holder.SessionID == sessionID {
		return err
	}
	if release {
		return notYoursErr(key, holder)
	}
	return heldByErr(holder)
}

func holderOf(ctx context.Context, d *db.DB, workbenchID int64, key string) (Claim, bool, error) {
	var c Claim
	err := d.QueryRowContext(ctx, `SELECT c.key, c.session_id, s.title, COALESCE(c.note, ''), c.created_at
		FROM session_claims c JOIN terminal_sessions s ON s.id = c.session_id
		WHERE c.workbench_id = ? AND c.key = ?`, workbenchID, key).
		Scan(&c.Key, &c.SessionID, &c.SessionTitle, &c.Note, &c.Since)
	if err == sql.ErrNoRows {
		return Claim{}, false, nil
	}
	if err != nil {
		return Claim{}, false, fmt.Errorf("reading claim %q: %w", key, err)
	}
	return c, true, nil
}

// Release deletes the caller's own claim on key; a key nobody holds is a
// no-op, a key another session holds is refused not_yours.
func Release(ctx context.Context, d *db.DB, workbenchID, sessionID int64, key string) error {
	res, err := d.ExecContext(ctx, `DELETE FROM session_claims WHERE workbench_id = ? AND key = ? AND session_id = ?`,
		workbenchID, key, sessionID)
	if err != nil {
		return fmt.Errorf("releasing claim %q: %w", key, err)
	}
	if n, err := res.RowsAffected(); err != nil || n == 1 {
		return err //nolint:wrapcheck // nil, or the driver's own message
	}
	holder, ok, err := holderOf(ctx, d, workbenchID, key)
	if err != nil || !ok || holder.SessionID == sessionID {
		return err
	}
	return notYoursErr(key, holder)
}

// ReleaseAll deletes every claim sessionID holds (finish_session).
func ReleaseAll(ctx context.Context, d *db.DB, sessionID int64) error {
	if _, err := d.ExecContext(ctx, `DELETE FROM session_claims WHERE session_id = ?`, sessionID); err != nil {
		return fmt.Errorf("releasing the claims of session %d: %w", sessionID, err)
	}
	return nil
}

// List is every claim of the workbench, by key.
func List(ctx context.Context, q querier, workbenchID int64) ([]Claim, error) {
	rows, err := q.QueryContext(ctx, `SELECT c.key, c.session_id, s.title, COALESCE(c.note, ''), c.created_at
		FROM session_claims c JOIN terminal_sessions s ON s.id = c.session_id
		WHERE c.workbench_id = ? ORDER BY c.key`, workbenchID)
	if err != nil {
		return nil, fmt.Errorf("listing claims of workbench %d: %w", workbenchID, err)
	}
	defer func() { _ = rows.Close() }()
	var out []Claim
	for rows.Next() {
		var c Claim
		if err := rows.Scan(&c.Key, &c.SessionID, &c.SessionTitle, &c.Note, &c.Since); err != nil {
			return nil, fmt.Errorf("reading a claim: %w", err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing claims of workbench %d: %w", workbenchID, err)
	}
	return out, nil
}

// HeldBy is the keys each session of the workbench holds, by session id.
func HeldBy(ctx context.Context, q querier, workbenchID int64) (map[int64][]string, error) {
	claims, err := List(ctx, q, workbenchID)
	if err != nil {
		return nil, err
	}
	out := map[int64][]string{}
	for _, c := range claims {
		out[c.SessionID] = append(out[c.SessionID], c.Key)
	}
	return out, nil
}

// afterSweepRead lets a test act between the sweep's read and its deletes.
var afterSweepRead func()

// SweepStaleClaims releases the claims of holders with no live run (live) and
// no agent activity for StaleAfter, returning how many it deleted. A
// MergeClaimPrefix claim goes instead once both it and that activity are older
// than MergeStaleAfter; for every other claim its own age never counts.
// Activity is agent_state_at, written only by the agent's hooks (a resume does not
// move it; a session that never reported falls back to its creation). A holder whose row a launch touched (last_active_at)
// at or after now less launchGrace is spared too: its run may have started
// after live was read, so now must be taken before live is read. Each claim
// goes in one statement keyed on (key, holder, created_at) that re-checks
// staleness and the launch, so a key re-taken by another session, or a
// holder that became active or launched since the read, is spared.
//
// Both statements read the holder's last activity through strftime in
// AgentStateStamp's millisecond form, so it compares as text with cutoff:
// created_at is stored to the second, and its 'Z' would otherwise sort after
// the cutoff's '.' within the same second.
func SweepStaleClaims(ctx context.Context, d *db.DB, live map[int64]bool, now time.Time) (int64, error) {
	cutoff := db.AgentStateStamp(now.Add(-StaleAfter))
	mergeTaken := now.Add(-MergeStaleAfter).UTC().Format(claimTimeLayout)
	mergeActive := db.AgentStateStamp(now.Add(-MergeStaleAfter))
	launched := now.Add(-launchGrace).UTC().Format(claimTimeLayout)
	cands, err := staleCandidates(ctx, d, cutoff, mergeTaken, mergeActive, launched, live)
	if err != nil {
		return 0, err
	}
	if afterSweepRead != nil {
		afterSweepRead()
	}
	var released int64
	for _, c := range cands {
		res, err := d.ExecContext(ctx, `DELETE FROM session_claims
			WHERE workbench_id = ? AND key = ? AND session_id = ? AND created_at = ?
			  AND EXISTS (SELECT 1 FROM terminal_sessions s
			    WHERE s.id = session_claims.session_id AND s.last_active_at < ?
			      AND strftime('%Y-%m-%dT%H:%M:%fZ', COALESCE(s.agent_state_at, s.created_at)) <
			        CASE WHEN instr(session_claims.key, ?) = 1 THEN ? ELSE ? END
			      AND (instr(session_claims.key, ?) <> 1 OR session_claims.created_at < ?))`,
			c.wb, c.key, c.session, c.at, launched, MergeClaimPrefix, mergeActive, cutoff, MergeClaimPrefix, mergeTaken)
		if err != nil {
			return released, fmt.Errorf("releasing stale claim %q: %w", c.key, err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return released, fmt.Errorf("counting released claim %q: %w", c.key, err)
		}
		released += n
	}
	return released, nil
}

type staleCand struct {
	wb, session int64
	key, at     string
}

// staleCandidates reads the claims whose holder was not launched at or after
// launched, has no live run and last showed activity before cutoff; for a
// MergeClaimPrefix claim, before mergeActive instead, the claim itself taken
// before mergeTaken.
func staleCandidates(ctx context.Context, d *db.DB, cutoff, mergeTaken, mergeActive, launched string, live map[int64]bool) ([]staleCand, error) {
	rows, err := d.QueryContext(ctx, `SELECT c.workbench_id, c.key, c.session_id, c.created_at
		FROM session_claims c JOIN terminal_sessions s ON s.id = c.session_id
		WHERE s.last_active_at < ?
		  AND strftime('%Y-%m-%dT%H:%M:%fZ', COALESCE(s.agent_state_at, s.created_at)) <
		    CASE WHEN instr(c.key, ?) = 1 THEN ? ELSE ? END
		  AND (instr(c.key, ?) <> 1 OR c.created_at < ?)`, launched, MergeClaimPrefix, mergeActive, cutoff, MergeClaimPrefix, mergeTaken)
	if err != nil {
		return nil, fmt.Errorf("reading stale claim candidates: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []staleCand
	for rows.Next() {
		var c staleCand
		if err := rows.Scan(&c.wb, &c.key, &c.session, &c.at); err != nil {
			return nil, fmt.Errorf("reading a stale claim candidate: %w", err)
		}
		if !live[c.session] {
			out = append(out, c)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading stale claim candidates: %w", err)
	}
	return out, nil
}
