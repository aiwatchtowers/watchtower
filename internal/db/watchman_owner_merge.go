package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// The owner-merge columns of a merge item (00222, spec
// 2026-12-08-watchman-settings-design.md §3). Writers and who wins:
//   - the merge pass, holding the item's lease, stamps the marker and the card
//     (NoteWatchmanOwnerMerge), clears both (ClearWatchmanOwnerMerge, and
//     NoteWatchmanMergeCall when it marks the call), and records a failed
//     check (NoteWatchmanOwnerMergeNotLanded); every such write is guarded by
//     the lease, so a pass that lost it writes nothing;
//   - the owner's gesture (RequestWatchmanOwnerMergeCheck) writes only
//     owner_merge_ask and not_before, never the marker or the card, and only
//     while the marker is set. A pass clears only the ask value it read
//     (compare-and-clear), so a gesture made during a pass stays for the next.

// MergeCallResult is what NoteWatchmanMergeCall did.
type MergeCallResult int

const (
	// MergeCallMarked: the call mark is written; the merge may be called.
	MergeCallMarked MergeCallResult = iota
	// MergeCallLeaseLost: the pass no longer holds the item; nothing written.
	MergeCallLeaseLost
	// MergeCallRefused: the project's auto_merge (read in the same statement)
	// does not allow this merge; nothing written.
	MergeCallRefused
)

// OwnerMergeCard is the facts the owner-merge card shows, as the last pass
// saw them. PR 0 is a task merging into its umbrella. NotLandedAt is when the
// owner's "I merged it" found nothing (RFC3339, "" = never); it is only
// dropped with the marker.
type OwnerMergeCard struct {
	PR          int    `json:"pr"`
	Base        string `json:"base"`
	Branch      string `json:"branch"`
	Title       string `json:"title"`
	HasCI       bool   `json:"has_ci"`
	NotLandedAt string `json:"not_landed_at,omitempty"`
}

// watchmanLeaseHeld is the WHERE clause of a lease-guarded item write; its two
// arguments are the item id and wmTime(lease).
const watchmanLeaseHeld = `id = ? AND state = 'deciding' AND lease_until = ?`

// NoteWatchmanMergeCall writes the call mark into the item's error column
// (and drops the owner-merge marker and card: the merge goes) in one UPDATE
// that holds only while the pass holds the lease and the project's auto_merge
// is in allowed — no row reads as all, an unlisted value as none of them. On
// no write it re-reads the lease to tell LeaseLost from Refused.
func (db *DB) NoteWatchmanMergeCall(item int64, lease time.Time, mark string, allowed []string) (MergeCallResult, error) {
	cond := "0"
	args := []any{mark}
	if len(allowed) > 0 {
		cond = `COALESCE((SELECT s.value FROM watchman_project_settings s
			WHERE s.workbench_id = watchman_items.workbench_id AND s.key = 'auto_merge'), 'all') IN (` +
			strings.TrimSuffix(strings.Repeat("?, ", len(allowed)), ", ") + `)`
		for _, a := range allowed {
			args = append(args, a)
		}
	}
	args = append(args, item, wmTime(lease))
	res, err := db.Exec(`UPDATE watchman_items SET error = ?, owner_merge_since = NULL, owner_merge_card = NULL
		WHERE `+cond+` AND `+watchmanLeaseHeld, args...)
	if err != nil {
		return 0, fmt.Errorf("noting the merge call of watchman item %d: %w", item, err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return 0, fmt.Errorf("noting the merge call of watchman item %d: %w", item, err)
	} else if n > 0 {
		return MergeCallMarked, nil
	}
	var held bool
	if err := db.QueryRow(`SELECT EXISTS (SELECT 1 FROM watchman_items WHERE `+watchmanLeaseHeld+`)`,
		item, wmTime(lease)).Scan(&held); err != nil {
		return 0, fmt.Errorf("re-reading the lease of watchman item %d: %w", item, err)
	}
	if held {
		return MergeCallRefused, nil
	}
	return MergeCallLeaseLost, nil
}

// NoteWatchmanOwnerMerge records that the merge waits for the owner: the
// marker is set if it was not (first reports that, for the once-only line to
// the agent), the card's facts are rewritten but a stored not_landed_at is
// kept, and the item goes back to the queue until notBefore without spending
// an attempt. A pending gesture keeps its own not_before (now), so it is not
// pushed back. ok is false when the pass no longer holds the lease.
func (db *DB) NoteWatchmanOwnerMerge(item int64, lease time.Time, card OwnerMergeCard, notBefore time.Time) (first, ok bool, err error) {
	err = db.WithTx(func(tx *sql.Tx) error {
		var since, stored sql.NullString
		switch err := tx.QueryRow(`SELECT owner_merge_since, owner_merge_card FROM watchman_items WHERE `+watchmanLeaseHeld,
			item, wmTime(lease)).Scan(&since, &stored); {
		case errors.Is(err, sql.ErrNoRows):
			return nil
		case err != nil:
			return err
		}
		if stored.Valid && stored.String != "" {
			var old OwnerMergeCard
			if err := json.Unmarshal([]byte(stored.String), &old); err != nil {
				return fmt.Errorf("parsing the stored owner-merge card %q: %w", stored.String, err)
			}
			card.NotLandedAt = old.NotLandedAt
		}
		raw, err := json.Marshal(card)
		if err != nil {
			return err
		}
		res, err := tx.Exec(`UPDATE watchman_items SET state = 'queued', lease_until = NULL, attempts = MAX(attempts - 1, 0),
			owner_merge_since = COALESCE(owner_merge_since, ?), owner_merge_card = ?,
			not_before = CASE WHEN owner_merge_ask IS NOT NULL THEN not_before ELSE ? END
			WHERE `+watchmanLeaseHeld,
			wmTime(time.Now()), string(raw), wmTime(notBefore), item, wmTime(lease))
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		first, ok = !since.Valid, n > 0
		return nil
	})
	if err != nil {
		return false, false, fmt.Errorf("noting the owner merge of watchman item %d: %w", item, err)
	}
	return first, ok, nil
}

// ClearWatchmanOwnerMerge drops the marker and the card (with its
// not_landed_at) under the lease; it records nothing else. Callers that write
// a new state fold the same two NULLs into that write instead.
func (db *DB) ClearWatchmanOwnerMerge(item int64, lease time.Time) (bool, error) {
	res, err := db.Exec(`UPDATE watchman_items SET owner_merge_since = NULL, owner_merge_card = NULL WHERE `+watchmanLeaseHeld,
		item, wmTime(lease))
	if err != nil {
		return false, fmt.Errorf("clearing the owner merge of watchman item %d: %w", item, err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// NoteWatchmanOwnerMergeNotLanded records that the owner's "I merged it" found
// nothing at at, and clears the pending gesture only when it is still served
// (the ask the pass read; "" clears nothing). It leaves not_before and the
// state to the pass's following defer. False when the lease is gone or the
// marker is not set.
func (db *DB) NoteWatchmanOwnerMergeNotLanded(item int64, lease, at time.Time, served string) (bool, error) {
	res, err := db.Exec(`UPDATE watchman_items SET owner_merge_card = json_set(owner_merge_card, '$.not_landed_at', ?),
		owner_merge_ask = CASE WHEN owner_merge_ask = ? THEN NULL ELSE owner_merge_ask END
		WHERE owner_merge_since IS NOT NULL AND owner_merge_card IS NOT NULL AND `+watchmanLeaseHeld,
		wmTime(at), served, item, wmTime(lease))
	if err != nil {
		return false, fmt.Errorf("noting the owner merge of watchman item %d did not land: %w", item, err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// RequestWatchmanOwnerMergeCheck stores the owner's gesture on a merge that
// waits for him — check ("I merged it": look again now) or settle ("Settle
// anyway": only a task whose check found nothing) — and moves not_before to
// now so the next pass serves it. It never takes the lease: a pass holding the
// item keeps it, and clears the ask only if it served this value. False when
// the item is not waiting for the owner (or, for settle, is not a failed
// task).
func (db *DB) RequestWatchmanOwnerMergeCheck(item int64, ask string) (bool, error) {
	var extra string
	switch ask {
	case "check":
	case "settle":
		extra = ` AND json_extract(owner_merge_card, '$.pr') = 0 AND json_extract(owner_merge_card, '$.not_landed_at') IS NOT NULL`
	default:
		return false, fmt.Errorf("owner-merge ask %q, want check or settle", ask)
	}
	res, err := db.Exec(`UPDATE watchman_items SET owner_merge_ask = ?, not_before = ?
		WHERE id = ? AND state IN ('queued', 'deciding') AND owner_merge_since IS NOT NULL`+extra,
		ask, wmTime(time.Now()), item)
	if err != nil {
		return false, fmt.Errorf("requesting an owner-merge %s of watchman item %d: %w", ask, item, err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}
