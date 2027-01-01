package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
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
	// GoneAt is when its transcript was found missing; zero = it was not.
	GoneAt time.Time `json:"gone_at,omitzero"`
}

// OwnerSession is what is kept of a session beside its owner's lines.
type OwnerSession struct {
	SessionID, WorkbenchID    int64
	Title                     string
	TargetID, ParentSessionID int64   // 0 = none
	GoalTargets               []int64 // the targets of the goals over it, nearest first
	Conversations             map[string]OwnerConversation
	ReadTo                    time.Time // the newest entry read, of any kind
	FirstSavedAt              time.Time // the first save's stays
	SavedAt                   time.Time // the last save in which every conversation was read or known
}

// ownerCursors are the cursors of the conversations of m that have one.
func ownerCursors(m map[string]OwnerConversation) map[string]string {
	out := map[string]string{}
	for id, c := range m {
		if c.Cursor != "" {
			out[id] = c.Cursor
		}
	}
	return out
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
// cursor of every conversation that had one when the caller read s; saved is
// false, and nothing is written, when the stored cursors are others by now:
// another process saved first, or the rows were pruned. Earlier lines stay;
// one saved again keeps its place and takes the text given.
func (db *DB) SaveOwnerLines(s OwnerSession, from map[string]string, lines []OwnerLine) (saved bool, err error) {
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
		if !maps.Equal(ownerCursors(stored), from) {
			return nil
		}
		if _, err := tx.Exec(`INSERT INTO watchman_owner_sessions
				(session_id, workbench_id, title, target_id, parent_session_id, goal_targets, conversations, read_to, first_saved_at, saved_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(session_id) DO UPDATE SET workbench_id = excluded.workbench_id, title = excluded.title,
				target_id = excluded.target_id, parent_session_id = excluded.parent_session_id, goal_targets = excluded.goal_targets,
				conversations = excluded.conversations, read_to = excluded.read_to, saved_at = excluded.saved_at`,
			s.SessionID, s.WorkbenchID, s.Title, s.TargetID, s.ParentSessionID, string(goals), string(conversations),
			wmOptTime(s.ReadTo), wmOptTime(s.FirstSavedAt), wmOptTime(s.SavedAt)); err != nil {
			return err
		}
		for _, l := range lines {
			if _, err := tx.Exec(`INSERT INTO watchman_owner_lines (session_id, conv, entry_id, at, text) VALUES (?, ?, ?, ?, ?)
				ON CONFLICT(session_id, conv, entry_id) DO UPDATE SET at = excluded.at, text = excluded.text`,
				s.SessionID, l.Conv, l.EntryID, wmNanoTime(l.At), l.Text); err != nil {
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
	var goals, conversations, readTo, first, savedAt string
	err = tx.QueryRow(`SELECT workbench_id, title, target_id, parent_session_id, goal_targets, conversations, read_to, first_saved_at, saved_at
		FROM watchman_owner_sessions WHERE session_id = ?`, id).
		Scan(&s.WorkbenchID, &s.Title, &s.TargetID, &s.ParentSessionID, &goals, &conversations, &readTo, &first, &savedAt)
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
// sessions went. While a Take back can still be undone it removes nothing:
// for a closed session the rows are the only copy.
func (db *DB) PruneOwnerLines(ctx context.Context, now time.Time) (n int64, err error) {
	// Found with no write lock held, then again in the transaction that
	// deletes: a hand-over or a Take back in between counts.
	ids, err := ownerSessionsToPrune(ctx, db, now)
	if err == nil && len(ids) > 0 {
		err = db.WithTx(func(tx *sql.Tx) error {
			if ids, err = ownerSessionsToPrune(ctx, tx, now); err != nil || len(ids) == 0 {
				return err
			}
			list, err := json.Marshal(ids)
			if err != nil {
				return err
			}
			for _, del := range []string{
				`DELETE FROM watchman_owner_lines WHERE session_id IN (SELECT value FROM json_each(?))`,
				`DELETE FROM watchman_owner_reads WHERE session_id IN (SELECT value FROM json_each(?))`,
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

func ownerSessionsToPrune(ctx context.Context, q Querier, now time.Time) ([]int64, error) {
	var undoable bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM watchman_takebacks WHERE taken_at >= ?)`,
		wmNanoTime(now.Add(-WatchmanTakebackKeep))).Scan(&undoable); err != nil || undoable {
		return nil, err
	}
	saved, err := ownerLinks(ctx, q, `SELECT session_id, 0 FROM watchman_owner_sessions
		UNION SELECT session_id, 0 FROM watchman_owner_lines UNION SELECT session_id, 0 FROM watchman_owner_reads`)
	if err != nil || len(saved) == 0 {
		return nil, err
	}
	k, err := newOwnerKeep(ctx, q)
	if err != nil {
		return nil, err
	}
	var out []int64
	for _, id := range slices.Sorted(maps.Keys(saved)) {
		keep, err := k.session(id)
		if err != nil {
			return nil, err
		}
		if !keep {
			out = append(out, id)
		}
	}
	return out, nil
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
	ctx     context.Context
	q       Querier
	saved   map[int64]ownerPlace
	live    map[int64]ownerPlace // terminal_sessions, finished ones too
	parents map[int64]int64      // targets: id -> parent, 0 = none
	goals   map[int64]int64      // the targets with a goal
	armed   map[int64]int64      // the armed targets
	covered map[int64]int64      // the sessions Watchman covers, finished ones too
	inHand  map[int64]bool       // a goal's target -> handed over; filled as asked
}

func newOwnerKeep(ctx context.Context, q Querier) (*ownerKeep, error) {
	k := &ownerKeep{ctx: ctx, q: q, inHand: map[int64]bool{}}
	var err error
	if k.saved, err = ownerPlaces(ctx, q, `SELECT session_id, target_id, parent_session_id, goal_targets FROM watchman_owner_sessions`); err != nil {
		return nil, err
	}
	if k.live, err = ownerPlaces(ctx, q, `SELECT id, COALESCE(target_id, 0), COALESCE(parent_session_id, 0), '[]' FROM terminal_sessions WHERE `+NotDeletingSQL); err != nil {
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
func ownerLinks(ctx context.Context, q Querier, query string) (map[int64]int64, error) {
	rows, err := q.QueryContext(ctx, query)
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

// ownerPlaces reads a query's rows of a session id and its place.
func ownerPlaces(ctx context.Context, q Querier, query string) (map[int64]ownerPlace, error) {
	rows, err := q.QueryContext(ctx, query)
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
			return nil, fmt.Errorf("the goals saved with session %d: %w", id, err)
		}
		out[id] = p
	}
	return out, rows.Err()
}
