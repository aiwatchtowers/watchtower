package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"strconv"
	"time"
)

// What the owner wrote in the sessions Watchman covers (00290, spec
// 2026-12-31-watchman-sub-sessions-view Part 4). internal/ownerlines reads
// the transcripts; the rows here outlive them and the session itself, until
// no goal handed over is left above it (PruneOwnerLines).

// OwnerLine is one line the owner wrote in a session, secrets redacted.
type OwnerLine struct {
	Conv, EntryID string // the conversation and its feed entry
	At            time.Time
	Text          string
}

// OwnerConversation is how far one conversation of a session was read.
type OwnerConversation struct {
	// Cursor is a sessionfeed.Cursor's String (that package imports this
	// one); "" = not read yet.
	Cursor string    `json:"cursor,omitempty"`
	ReadAt time.Time `json:"read_at,omitzero"`
	// Complete: read with no turn running in it.
	Complete bool `json:"complete"`
	// Current: it was the session's current conversation at that read, so a turn
	// reported since may be in it also when another one is current now.
	Current bool `json:"current,omitempty"`
	// GoneAt is when its transcript was found missing; zero = it was not.
	GoneAt time.Time `json:"gone_at,omitzero"`
	// Another: the cursor is of another transcript that stands in the lost
	// one's place; GoneAt stays.
	Another bool `json:"another,omitempty"`
	// Begun: its first prompt, or something that comes after one, was read, so
	// no later entry can be that prompt.
	Begun bool `json:"begun,omitempty"`
}

// OwnerSession is what is kept of a session beside its owner's lines.
type OwnerSession struct {
	SessionID, WorkbenchID    int64
	Title                     string
	TargetID, ParentSessionID int64   // 0 = none
	GoalTargets               []int64 // the targets of the goals over it, nearest first
	Conversations             map[string]OwnerConversation
	Since                     time.Time // the earliest hand-over its lines were read with
	ReadTo                    time.Time // the newest entry read, of any kind
	FirstSavedAt              time.Time // the first save's stays
	SavedAt                   time.Time // the last save in which every conversation was read or known
}

// equal reports whether c and o say the same; times compare as moments.
func (c OwnerConversation) equal(o OwnerConversation) bool {
	return c.Cursor == o.Cursor && c.Complete == o.Complete && c.Current == o.Current && c.Another == o.Another && c.Begun == o.Begun &&
		c.ReadAt.Equal(o.ReadAt) && c.GoneAt.Equal(o.GoneAt)
}

// wmOptTime is wmNanoTime, "" for the zero time; wmParseOptTime reads it.
func wmOptTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return wmNanoTime(t)
}

func wmParseOptTime(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	return time.Parse(time.RFC3339Nano, s)
}

// SaveOwnerLines stores s and adds lines in one transaction. from is the
// Conversations of the session as the caller read them, nil when nothing was
// saved: an unchanged copy, so the caller clones the map before it changes it
// for s. saved is false, and nothing is written, when the stored ones differ
// in anything by now: another process saved first, or the rows were pruned.
//
// What is saved is not lost to a later save. A deleted parent or target reads
// as 0 in terminal_sessions, so 0 keeps the stored link, and with no target an
// empty GoalTargets keeps the stored list; ReadTo and SavedAt never go back, Since never forward;
// a line stays as it was first saved (saveOwnerLine). Only what was saved of a
// line that waited in the agent's queue can be put right: the saved line of each
// of fixed gets its text, or goes when that is "" (it was not the owner's).
func (db *DB) SaveOwnerLines(s OwnerSession, from map[string]OwnerConversation, lines []OwnerLine, fixed ...OwnerLine) (saved bool, err error) {
	goals, conversations := []byte("[]"), []byte("{}")
	if len(s.GoalTargets) > 0 {
		goals, err = json.Marshal(s.GoalTargets)
	}
	if err == nil && len(s.Conversations) > 0 {
		conversations, err = json.Marshal(s.Conversations)
	}
	if err != nil {
		return false, fmt.Errorf("saving the owner's lines of session %d: %w", s.SessionID, err)
	}
	err = db.WithTx(func(tx *sql.Tx) error {
		var raw string
		var stored map[string]OwnerConversation
		err := tx.QueryRow(`SELECT conversations FROM watchman_owner_sessions WHERE session_id = ?`, s.SessionID).Scan(&raw)
		if err == nil {
			err = json.Unmarshal([]byte(raw), &stored)
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if !maps.EqualFunc(stored, from, OwnerConversation.equal) {
			return nil
		}
		if _, err := tx.Exec(`INSERT INTO watchman_owner_sessions
				(session_id, workbench_id, title, target_id, parent_session_id, goal_targets, conversations, since, read_to, first_saved_at, saved_at, restarted_from)
			VALUES (?1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, COALESCE((SELECT restarted_from FROM terminal_sessions WHERE id = ?1), 0))
			ON CONFLICT(session_id) DO UPDATE SET workbench_id = excluded.workbench_id, title = excluded.title,
				goal_targets = CASE WHEN excluded.target_id = 0 AND excluded.goal_targets = '[]' THEN goal_targets ELSE excluded.goal_targets END,
				target_id = CASE WHEN excluded.target_id = 0 THEN target_id ELSE excluded.target_id END,
				parent_session_id = CASE WHEN excluded.parent_session_id = 0 THEN parent_session_id ELSE excluded.parent_session_id END,
				restarted_from = MAX(restarted_from, excluded.restarted_from),
				conversations = excluded.conversations, since = MIN(since, excluded.since),
				read_to = MAX(read_to, excluded.read_to), saved_at = MAX(saved_at, excluded.saved_at)`,
			s.SessionID, s.WorkbenchID, s.Title, s.TargetID, s.ParentSessionID, string(goals), string(conversations),
			wmNanoTime(s.Since), wmOptTime(s.ReadTo), wmOptTime(s.FirstSavedAt), wmOptTime(s.SavedAt)); err != nil {
			return err
		}
		for _, l := range fixed {
			if _, err := tx.Exec(`DELETE FROM watchman_owner_lines WHERE ?1 = '' AND session_id = ?2 AND conv = ?3 AND entry_id = ?4`,
				l.Text, s.SessionID, l.Conv, l.EntryID); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE watchman_owner_lines SET text = ? WHERE session_id = ? AND conv = ? AND entry_id = ?`,
				l.Text, s.SessionID, l.Conv, l.EntryID); err != nil {
				return err
			}
		}
		for _, l := range lines {
			if err := saveOwnerLine(tx, s.SessionID, l); err != nil {
				return err
			}
		}
		saved = true
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("saving the owner's lines of session %d: %w", s.SessionID, err)
	}
	return saved, nil
}

// saveOwnerLine adds l unless it is saved already: the same entry with the
// same text, whose row and time stay. An entry id may be an offset, so after a
// transcript is written anew the same id can be another line: that one gets a
// row of its own, under the id with "#2", "#3" and so on.
func saveOwnerLine(tx *sql.Tx, session int64, l OwnerLine) error {
	id := l.EntryID
	for n := 2; ; n++ {
		var text string
		err := tx.QueryRow(`SELECT text FROM watchman_owner_lines WHERE session_id = ? AND conv = ? AND entry_id = ?`,
			session, l.Conv, id).Scan(&text)
		if errors.Is(err, sql.ErrNoRows) {
			_, err = tx.Exec(`INSERT INTO watchman_owner_lines (session_id, conv, entry_id, at, text) VALUES (?, ?, ?, ?, ?)`,
				session, l.Conv, id, wmNanoTime(l.At), l.Text)
			return err
		}
		if err != nil || text == l.Text {
			return err
		}
		id = l.EntryID + "#" + strconv.Itoa(n)
	}
}

// OwnerSessionSaved returns what is saved of session id and its lines, oldest
// first, those of one moment in the order they were saved; nil when nothing
// is.
func (db *DB) OwnerSessionSaved(id int64) (*OwnerSession, []OwnerLine, error) {
	s, lines, err := db.ownerSessionSaved(id)
	if err != nil {
		return nil, nil, fmt.Errorf("reading the owner's lines of session %d: %w", id, err)
	}
	return s, lines, nil
}

func (db *DB) ownerSessionSaved(id int64) (*OwnerSession, []OwnerLine, error) {
	// One snapshot: the lines are those of the cursors.
	tx, err := db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = tx.Rollback() }()
	s := OwnerSession{SessionID: id}
	var goals, conversations, since, readTo, first, savedAt string
	err = tx.QueryRow(`SELECT workbench_id, title, target_id, parent_session_id, goal_targets, conversations, since, read_to, first_saved_at, saved_at
		FROM watchman_owner_sessions WHERE session_id = ?`, id).
		Scan(&s.WorkbenchID, &s.Title, &s.TargetID, &s.ParentSessionID, &goals, &conversations, &since, &readTo, &first, &savedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	if err := json.Unmarshal([]byte(goals), &s.GoalTargets); err != nil {
		return nil, nil, err
	}
	if len(s.GoalTargets) == 0 {
		s.GoalTargets = nil
	}
	if err := json.Unmarshal([]byte(conversations), &s.Conversations); err != nil {
		return nil, nil, err
	}
	if s.Since, err = time.Parse(time.RFC3339Nano, since); err != nil {
		return nil, nil, err
	}
	if s.ReadTo, err = wmParseOptTime(readTo); err != nil {
		return nil, nil, err
	}
	if s.FirstSavedAt, err = wmParseOptTime(first); err != nil {
		return nil, nil, err
	}
	if s.SavedAt, err = wmParseOptTime(savedAt); err != nil {
		return nil, nil, err
	}
	rows, err := tx.Query(`SELECT conv, entry_id, at, text FROM watchman_owner_lines WHERE session_id = ? ORDER BY at, id`, id)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var lines []OwnerLine
	for rows.Next() {
		var l OwnerLine
		var at string
		if err := rows.Scan(&l.Conv, &l.EntryID, &at, &l.Text); err != nil {
			return nil, nil, err
		}
		if l.At, err = time.Parse(time.RFC3339Nano, at); err != nil {
			return nil, nil, err
		}
		lines = append(lines, l)
	}
	return &s, lines, rows.Err()
}

// OwnerLinesGone is watchman_items.error of an item left to the owner because a
// conversation of its session is gone, with what he wrote there.
const OwnerLinesGone = "owner_lines_gone"

// ownerLinesGoneSettledSQL is the query of OwnerLinesGoneSettled: ?1 the
// session, ?2 the time. What ends the wait of an item without the owner does not
// count: an ask the agent withdrew or Watchman's chat answered, a prompt whose
// hook stopped waiting, a stop the agent went on without (settleGuardStops). A
// pass of the owner's counts also once it ran out unused.
var ownerLinesGoneSettledSQL = `SELECT EXISTS (SELECT 1 FROM watchman_items INDEXED BY idx_watchman_items_session
	WHERE session_id = ?1 AND state = 'done' AND outcome = 'parked' AND error = '` + OwnerLinesGone + `' AND decided_at >= ?2
	  AND (pass_by = '` + GuardByOwner + `' OR NOT ` + watchmanItemWaitsForOwnerSQL + `
	  AND (owner_done_at IS NOT NULL OR feedback != '' OR NOT (
		(ref_kind = 'ask' AND EXISTS (SELECT 1 FROM owner_asks a WHERE a.id = watchman_items.ref_id AND (a.status = 'withdrawn' OR ` + wmOrchestratorAnswered("a") + `)))
		OR (ref_kind = 'permission' AND EXISTS (SELECT 1 FROM permission_requests r WHERE r.id = watchman_items.ref_id AND r.status = '` + PermissionExpired + `'))))))`

// OwnerLinesGoneSettled reports whether the owner dealt with an item of the
// session that was left to him for a lost conversation (OwnerLinesGone) at or
// after goneAt: it waited for him and no longer does
// (watchmanItemWaitsForOwnerSQL).
func (db *DB) OwnerLinesGoneSettled(ctx context.Context, sessionID int64, goneAt time.Time) (bool, error) {
	var settled bool
	if err := db.QueryRowContext(ctx, ownerLinesGoneSettledSQL, sessionID, wmTime(goneAt)).Scan(&settled); err != nil {
		return false, fmt.Errorf("reading whether the owner dealt with the lost conversation of session %d: %w", sessionID, err)
	}
	return settled, nil
}

// SaveOwnerReadsTx records, in the transaction of roundID's approval, up to
// when it had read each session of its set.
func SaveOwnerReadsTx(tx *sql.Tx, roundID, workbenchID int64, folderRoot, branch string, readTo map[int64]time.Time) error {
	for session, to := range readTo {
		if _, err := tx.Exec(`INSERT INTO watchman_owner_reads (round_id, workbench_id, folder_root, branch, session_id, read_to) VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT(round_id, session_id) DO UPDATE SET workbench_id = excluded.workbench_id, folder_root = excluded.folder_root,
				branch = excluded.branch, read_to = excluded.read_to`,
			roundID, workbenchID, folderRoot, branch, session, wmNanoTime(to)); err != nil {
			return fmt.Errorf("saving what review round %d read of session %d: %w", roundID, session, err)
		}
	}
	return nil
}

// PruneOwnerLines removes the saved rows, in all three tables, of every
// session Watchman has no use for any more (ownerKeep); n is how many
// sessions went. What an approval of the owner's own had read covers every
// session of its branch: it stays while Watchman has any session of the
// workbench. While a Take back can still be undone it removes nothing:
// for a closed session the rows are the only copy. A session whose saved row
// cannot be read stays and is logged; it does not stop the others.
func (db *DB) PruneOwnerLines(ctx context.Context, now time.Time) (n int64, err error) {
	return db.pruneOwnerLines(ctx, now, func() {})
}

// pruneOwnerLines is PruneOwnerLines; between runs before the transaction that
// deletes (a test's seam).
func (db *DB) pruneOwnerLines(ctx context.Context, now time.Time, between func()) (n int64, err error) {
	// Found with no write lock held, then again in the transaction that
	// deletes: a hand-over or a Take back in between counts.
	ids, _, unreadable, err := ownerSessionsToPrune(ctx, db, now)
	for _, id := range slices.Sorted(maps.Keys(unreadable)) { // the error's type only: its text may quote the row
		log.Printf("watchman: the saved owner's lines of session %d are kept, its goals cannot be read: %T", id, unreadable[id])
	}
	if err == nil && len(ids) > 0 {
		between()
		err = db.WithTx(func(tx *sql.Tx) error {
			var inUse []int64
			if ids, inUse, _, err = ownerSessionsToPrune(ctx, tx, now); err != nil || len(ids) == 0 {
				return err
			}
			list, err := json.Marshal(ids)
			if err != nil {
				return err
			}
			benches, err := json.Marshal(inUse)
			if err != nil {
				return err
			}
			// #nosec G202 -- twinsApprovalSQL takes a column name of this file
			if _, err := tx.ExecContext(ctx, `DELETE FROM watchman_owner_reads WHERE session_id IN (SELECT value FROM json_each(?))
				AND NOT (workbench_id IN (SELECT value FROM json_each(?)) AND NOT `+twinsApprovalSQL("watchman_owner_reads.round_id")+`)`,
				string(list), string(benches)); err != nil {
				return err
			}
			for _, del := range []string{
				`DELETE FROM watchman_owner_lines WHERE session_id IN (SELECT value FROM json_each(?))`,
				`DELETE FROM watchman_owner_sessions WHERE session_id IN (SELECT value FROM json_each(?))`,
			} {
				if _, err := tx.ExecContext(ctx, del, string(list)); err != nil {
					return err
				}
			}
			return nil
		})
	}
	if err != nil {
		return 0, fmt.Errorf("pruning the owner's lines: %w", err)
	}
	return int64(len(ids)), nil
}

// ownerSessionsToPrune lists the sessions to prune, the workbenches with a
// session that stays (inUse; their reads by the owner's own approvals stay, and
// a session with only such reads is not listed), and the saved sessions whose row
// cannot be read, which stay, with the error.
func ownerSessionsToPrune(ctx context.Context, q Querier, now time.Time) (ids, inUse []int64, unreadable map[int64]error, err error) {
	var undoable bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM watchman_takebacks WHERE taken_at >= ?)`,
		wmNanoTime(now.Add(-WatchmanTakebackKeep))).Scan(&undoable); err != nil || undoable {
		return nil, nil, nil, err
	}
	saved, err := ownerLinks(ctx, q, `SELECT session_id, 0 FROM watchman_owner_sessions
		UNION SELECT session_id, 0 FROM watchman_owner_lines UNION SELECT session_id, 0 FROM watchman_owner_reads`)
	if err != nil || len(saved) == 0 {
		return nil, nil, nil, err
	}
	k, err := newOwnerKeep(ctx, q)
	if err != nil {
		return nil, nil, nil, err
	}
	for _, id := range slices.Sorted(maps.Keys(saved)) {
		keep, err := k.session(id)
		if err != nil {
			return nil, nil, nil, err
		}
		if !keep {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil, nil, k.unreadable, nil
	}
	if inUse, err = k.workbenches(); err != nil {
		return nil, nil, nil, err
	}
	benches, err := json.Marshal(inUse)
	if err != nil {
		return nil, nil, nil, err
	}
	// The sessions with a row that goes.
	goes, err := ownerLinks(ctx, q, `SELECT session_id, 0 FROM watchman_owner_sessions UNION SELECT session_id, 0 FROM watchman_owner_lines
		UNION SELECT session_id, 0 FROM watchman_owner_reads r WHERE r.workbench_id NOT IN (SELECT value FROM json_each(?)) OR `+twinsApprovalSQL("r.round_id"), string(benches))
	if err != nil {
		return nil, nil, nil, err
	}
	return slices.DeleteFunc(ids, func(id int64) bool { _, ok := goes[id]; return !ok }), inUse, k.unreadable, nil
}

// workbenches lists those with a session, saved or there, that stays; never nil,
// as JSON's null would be a row to json_each.
func (k *ownerKeep) workbenches() ([]int64, error) {
	of, err := ownerLinks(k.ctx, k.q, `SELECT session_id, workbench_id FROM watchman_owner_sessions
		UNION ALL SELECT id, project_id FROM terminal_sessions WHERE project_id IS NOT NULL AND `+NotDeletingSQL)
	if err != nil {
		return nil, err
	}
	in := map[int64]bool{}
	for id, bench := range of {
		if in[bench] {
			continue
		}
		keep, err := k.session(id)
		if err != nil {
			return nil, err
		}
		if keep {
			in[bench] = true
		}
	}
	return slices.AppendSeq([]int64{}, maps.Keys(in)), nil
}

// ownerPlace is where a session stands: its target, its parent and, from a
// saved row, the goals saved with it.
type ownerPlace struct {
	target, parent int64
	goals          []int64
}

// ownerKeep decides which sessions' rows stay: those Watchman covers now, and
// those with a goal handed over above them. Above is the board as it is now,
// from the session's target up (from the goals saved with it when that target
// is deleted or there is none), and whatever is above its parent session: a
// sub-session's work lands with the parent's branch. A session that is gone is
// read from its saved row.
type ownerKeep struct {
	ctx   context.Context
	q     Querier
	saved map[int64]ownerPlace
	// unreadable are the saved rows whose goals do not parse: they stay, and
	// so does what is under them.
	unreadable map[int64]error
	live       map[int64]ownerPlace // terminal_sessions, finished ones too
	parents    map[int64]int64      // targets: id -> parent, 0 = none
	goals      map[int64]int64      // the targets with a goal
	armed      map[int64]int64      // the armed targets
	covered    map[int64]int64      // the sessions Watchman covers, finished ones too
	inHand     map[int64]bool       // a goal's target -> handed over; filled as asked
}

func newOwnerKeep(ctx context.Context, q Querier) (*ownerKeep, error) {
	k := &ownerKeep{ctx: ctx, q: q, unreadable: map[int64]error{}, inHand: map[int64]bool{}}
	var err error
	if k.saved, err = ownerPlaces(ctx, q, `SELECT session_id, target_id, parent_session_id, goal_targets FROM watchman_owner_sessions`, k.unreadable); err != nil {
		return nil, err
	}
	if k.live, err = ownerPlaces(ctx, q, `SELECT id, COALESCE(target_id, 0), COALESCE(parent_session_id, 0), '[]' FROM terminal_sessions WHERE `+NotDeletingSQL, k.unreadable); err != nil {
		return nil, err
	}
	if k.parents, err = ownerLinks(ctx, q, `SELECT id, COALESCE(parent_id, 0) FROM targets`); err != nil {
		return nil, err
	}
	if k.goals, err = ownerLinks(ctx, q, `SELECT target_id, 0 FROM watchman_goals`); err != nil {
		return nil, err
	}
	if k.armed, err = ownerLinks(ctx, q, `SELECT ref_id, 0 FROM watchman_arming WHERE scope = 'target'`); err != nil {
		return nil, err
	}
	k.covered, err = ownerLinks(ctx, q, armedTargetsCTE(watchmanArmingTable)+`, `+coveredCTE(watchmanArmingTable)+` SELECT id, via FROM covered`)
	return k, err
}

// session reports whether the rows of session id stay.
func (k *ownerKeep) session(id int64) (bool, error) {
	for seen := map[int64]bool{0: true}; !seen[id]; {
		seen[id] = true
		if _, ok := k.covered[id]; ok {
			return true, nil
		}
		if _, bad := k.unreadable[id]; bad {
			return true, nil
		}
		at, live := k.live[id]
		saved, kept := k.saved[id]
		if !live {
			at = saved
		}
		if at.target == 0 {
			at.target = saved.target // its target was deleted under it
		}
		if at.parent == 0 {
			at.parent = saved.parent // so was its parent
		}
		from := []int64{at.target}
		if _, ok := k.parents[at.target]; !ok {
			from = saved.goals
		}
		if !live && !kept {
			return false, nil
		}
		for _, target := range from {
			if in, err := k.above(target); err != nil || in {
				return in, err
			}
		}
		id = at.parent
	}
	return false, nil
}

// above reports whether target or one above it is handed over, or has a goal
// that is (WatchmanGoalArming: through a task or a session of it).
func (k *ownerKeep) above(target int64) (bool, error) {
	for seen := map[int64]bool{}; !seen[target]; {
		seen[target] = true
		parent, ok := k.parents[target]
		if !ok {
			return false, nil
		}
		if _, ok := k.armed[target]; ok {
			return true, nil
		}
		if _, ok := k.goals[target]; ok {
			in, known := k.inHand[target]
			if !known {
				rows, err := WatchmanGoalArming(k.ctx, k.q, target)
				if err != nil {
					return false, err
				}
				in = len(rows) > 0
				k.inHand[target] = in
			}
			if in {
				return true, nil
			}
		}
		target = parent
	}
	return false, nil
}

// ownerLinks reads a query's rows of two ids.
func ownerLinks(ctx context.Context, q Querier, query string, args ...any) (map[int64]int64, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]int64{}
	for rows.Next() {
		var id, to int64
		if err := rows.Scan(&id, &to); err != nil {
			return nil, err
		}
		out[id] = to
	}
	return out, rows.Err()
}

// ownerPlaces reads a query's rows of a session id and its place; a row whose
// goals do not parse goes to unreadable.
func ownerPlaces(ctx context.Context, q Querier, query string, unreadable map[int64]error, args ...any) (map[int64]ownerPlace, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]ownerPlace{}
	for rows.Next() {
		var id int64
		var p ownerPlace
		var goals string
		if err := rows.Scan(&id, &p.target, &p.parent, &goals); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(goals), &p.goals); err != nil {
			unreadable[id] = err
			continue
		}
		out[id] = p
	}
	return out, rows.Err()
}
