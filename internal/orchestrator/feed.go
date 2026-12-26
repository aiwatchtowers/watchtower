package orchestrator

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/watchmangoal"
)

// EntryKind is what a feed entry shows.
type EntryKind string

// The feed's entry kinds.
const (
	EntryWatchman EntryKind = "watchman"
	EntryMerge    EntryKind = "merge"
)

// Entry is one line of a workbench's Watchman feed (the orchestrator_feed
// slice). ID is "merge-<item id>" for a merge, and for a watchman entry,
// which folds a session's day, "watchman-<session>-<YYYY-MM-DD>", or, for
// items of no session, a target's day, "watchman-target-<target>-<YYYY-MM-DD>"
// (target 0 = none). Exactly one payload is set, the one of Kind.
//
// Order contract: the feed's order is SortKey's byte order, ascending, and
// nothing else. A client that merges or re-sorts entries sorts by SortKey
// alone; At and ID do not recover the order (IDs compare as text).
type Entry struct {
	ID   string    `json:"id"`
	At   time.Time `json:"at"`
	Kind EntryKind `json:"kind"`
	// SortKey is "<At in unix ns, 20 digits>.<kind rank>.<row id, 20
	// digits>.<ID>": At first, then the kind's rank, then the numeric row
	// id, then ID. Set by Feed.
	SortKey  string         `json:"sort_key"`
	Watchman *WatchmanEntry `json:"watchman,omitempty"`
	Merge    *MergeEntry    `json:"merge,omitempty"`

	row int64 // the row id: the order of entries of one kind at one instant
}

// kindOrder orders entries at one instant. The ranks are the ones the feed
// had with the project console's kinds (#3058), so a key an older client
// holds sorts the same.
var kindOrder = map[EntryKind]int{EntryWatchman: 2, EntryMerge: 3}

// WatchmanEntry is a session's twin items and twin decisions of one local
// day, oldest first; At is the newest one's.
type WatchmanEntry struct {
	SessionID    int64               `json:"session_id"` // 0 = items of no session
	TargetID     int64               `json:"target_id"`  // the items' target when SessionID is 0, else 0
	SessionTitle string              `json:"session_title"`
	Day          string              `json:"day"` // YYYY-MM-DD, local
	Items        []WatchmanItemEntry `json:"items"`
}

// WatchmanItemEntry is a twin item (Source "item") or a decision the twin
// recorded (Source "decision").
type WatchmanItemEntry struct {
	ID         int64     `json:"id"`
	Source     string    `json:"source"`
	At         time.Time `json:"at"`
	Kind       string    `json:"kind"`
	State      string    `json:"state"`
	Outcome    string    `json:"outcome"`
	Question   string    `json:"question"`
	Choice     string    `json:"choice"`
	Rationale  string    `json:"rationale"`
	ParkReason string    `json:"park_reason"`
	// Unsure: the twin was not sure (watchman_items.unsure); OK / Correct…
	// are owed on the Mac. Always false on a decision.
	Unsure bool `json:"unsure"`
	// Feedback: the owner's OK / Correct… (watchman_items.feedback: "",
	// "ok", "corrected"); the phone drops its pointer once it is given.
	Feedback string `json:"feedback"`
	Decision string `json:"decision"`
	Why      string `json:"why"`
}

// MergeEntry is a merge waiting for the owner, shown while it is armed.
type MergeEntry struct {
	ItemID    int64     `json:"item_id"`
	SessionID int64     `json:"session_id"`
	TargetID  int64     `json:"target_id"`
	Since     time.Time `json:"since"`
	// Card is the pull request as the last pass saw it; PR -1 = unreadable.
	Card db.OwnerMergeCard `json:"card"`
	Ask  string            `json:"ask"`
}

// Feed lists workbench wb's feed since since, oldest first (by SortKey).
// A merge waiting for the owner shows whatever its age.
func Feed(ctx context.Context, d *db.DB, wb int64, since time.Time) ([]Entry, error) {
	// Twin stamps are whole seconds, so the SQL filter keeps the whole
	// second and the rows are cut against since itself.
	sinceText := since.Truncate(time.Second).UTC().Format(time.RFC3339)
	out, err := feedWatchman(ctx, d, wb, since, sinceText)
	if err != nil {
		return nil, err
	}
	merges, err := feedMerges(ctx, d, wb)
	if err != nil {
		return nil, err
	}
	out = append(out, merges...)
	for i := range out {
		e := &out[i]
		e.SortKey = fmt.Sprintf("%020d.%d.%020d.%s", e.At.UnixNano(), kindOrder[e.Kind], e.row, e.ID)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].SortKey < out[j].SortKey })
	return out, nil
}

func parseStamp(s string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("parsing feed time %q: %w", s, err)
	}
	return t, nil
}

// feedWatchman folds wb's twin items and twin decisions by session and local
// day.
func feedWatchman(ctx context.Context, d *db.DB, wb int64, cutoff time.Time, since string) ([]Entry, error) {
	rows, err := d.QueryContext(ctx, `SELECT x.id, x.source, x.session_id, x.target_id, COALESCE(s.title, ''), x.at, x.kind, x.state,
			x.outcome, x.question, x.choice, x.rationale, x.park_reason, x.unsure, x.feedback, x.decision, x.why
		FROM (
			SELECT id, 'item' AS source, COALESCE(session_id, 0) AS session_id, COALESCE(target_id, 0) AS target_id,
				COALESCE(decided_at, created_at) AS at,
				kind, state, outcome, question, `+db.WatchmanShownChoiceSQL+` AS choice, rationale, park_reason, unsure, feedback, '' AS decision, '' AS why
			FROM watchman_items WHERE workbench_id = ?
			UNION ALL
			SELECT id, 'decision', COALESCE(session_id, 0), COALESCE(target_id, 0), created_at, '', '', '', '', '', '', '', 0, '', decision, why
			FROM session_decisions WHERE workbench_id = ? AND decided_by = 'watchman'
		) x LEFT JOIN terminal_sessions s ON s.id = x.session_id AND s.`+db.NotDeletingSQL+`
		WHERE x.at >= ?
		ORDER BY x.at, x.source DESC, x.id`, wb, wb, since)
	if err != nil {
		return nil, fmt.Errorf("listing twin items of workbench %d: %w", wb, err)
	}
	defer rows.Close()
	groups := map[string]*Entry{}
	var order []string
	for rows.Next() {
		var it WatchmanItemEntry
		var session, target int64
		var title, at string
		if err := rows.Scan(&it.ID, &it.Source, &session, &target, &title, &at, &it.Kind, &it.State, &it.Outcome, &it.Question,
			&it.Choice, &it.Rationale, &it.ParkReason, &it.Unsure, &it.Feedback, &it.Decision, &it.Why); err != nil {
			return nil, fmt.Errorf("reading a twin item of workbench %d: %w", wb, err)
		}
		if it.Kind == "guard" {
			// The phone gets the limit and the tool, never the command, which
			// the model's reason may quote.
			it.Question, it.Rationale = watchmangoal.GuardText(it.Question), ""
		}
		if it.At, err = parseStamp(at); err != nil {
			return nil, err
		}
		if it.At.Before(cutoff) {
			continue
		}
		day := it.At.Local().Format(time.DateOnly)
		id := fmt.Sprintf("%s-%d-%s", EntryWatchman, session, day)
		if session == 0 {
			id = fmt.Sprintf("%s-target-%d-%s", EntryWatchman, target, day)
		} else {
			target = 0 // a session's items fold together whatever their target
		}
		g, ok := groups[id]
		if !ok {
			g = &Entry{ID: id, Kind: EntryWatchman,
				Watchman: &WatchmanEntry{SessionID: session, TargetID: target, SessionTitle: title, Day: day}}
			groups[id] = g
			order = append(order, id)
		}
		g.Watchman.Items = append(g.Watchman.Items, it)
		g.At = it.At // rows come oldest first: the last one is the newest
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing twin items of workbench %d: %w", wb, err)
	}
	out := make([]Entry, 0, len(order))
	for _, id := range order {
		out = append(out, *groups[id])
	}
	return out, nil
}

// feedMerges lists the merges waiting for the owner whose item the twin may
// still act on: a take-back hides the card.
func feedMerges(ctx context.Context, d *db.DB, wb int64) ([]Entry, error) {
	type merge struct {
		MergeEntry
		card sql.NullString
	}
	var merges []merge
	err := func() error {
		rows, err := d.QueryContext(ctx, `SELECT id, COALESCE(session_id, 0), COALESCE(target_id, 0), owner_merge_since,
				owner_merge_card, COALESCE(owner_merge_ask, '')
			FROM watchman_items WHERE workbench_id = ? AND `+db.WatchmanWaitsForOwnerMergeSQL, wb)
		if err != nil {
			return fmt.Errorf("listing owner merges of workbench %d: %w", wb, err)
		}
		defer rows.Close()
		for rows.Next() {
			var m merge
			var since string
			if err := rows.Scan(&m.ItemID, &m.SessionID, &m.TargetID, &since, &m.card, &m.Ask); err != nil {
				return fmt.Errorf("reading an owner merge of workbench %d: %w", wb, err)
			}
			if m.Since, err = parseStamp(since); err != nil {
				return err
			}
			merges = append(merges, m)
		}
		return rows.Err()
	}()
	if err != nil {
		return nil, err
	}
	// Arming is read after the rows are closed: the test database has one
	// connection.
	var out []Entry
	for _, m := range merges {
		armed, err := d.WatchmanItemArmed(m.SessionID, m.TargetID)
		if err != nil {
			return nil, err
		}
		if !armed {
			continue
		}
		if !m.card.Valid || json.Unmarshal([]byte(m.card.String), &m.Card) != nil {
			m.Card = db.OwnerMergeCard{PR: -1}
		}
		entry := m.MergeEntry
		out = append(out, Entry{ID: fmt.Sprintf("%s-%d", EntryMerge, m.ItemID), Kind: EntryMerge, At: m.Since, Merge: &entry,
			row: m.ItemID})
	}
	return out, nil
}
