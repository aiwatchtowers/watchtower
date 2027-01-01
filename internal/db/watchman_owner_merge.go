package db

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"
)

// The owner-merge columns of a merge item (00223, spec
// 2026-12-08-watchman-settings-design.md §3). Writers and who wins:
//   - the merge pass, holding the item's lease, stamps the marker and the card
//     (NoteWatchmanOwnerMerge), clears both when it marks the call
//     (NoteWatchmanMergeCall), and records a failed
//     check (NoteWatchmanOwnerMergeNotLanded) or a settle that has to wait
//     (NoteWatchmanSettleHeld); every such write is guarded by
//     the lease, so a pass that lost it writes nothing;
//   - the owner's gesture (RequestWatchmanOwnerMergeCheck) writes only
//     owner_merge_ask, owner_merge_ask_at and not_before, never the marker or
//     the card, and only while the marker is set. A pass clears the gesture
//     only when it still is the token the pass read (ask and its stamp), so a
//     gesture made during a pass — the same verb again included — stays for
//     the next pass, and that pass's defer does not push it back. Only a settle
//     does not outlive its card's place (NoteWatchmanOwnerMerge).
//   - a write that leaves the item elsewhere (a defer, a fix wait, the call
//     mark, any end of the item) drops the marker, the card and any gesture in
//     the same UPDATE (dropOwnerMerge; of an item that goes on leaveOwnerMerge,
//     which keeps the card's reason); a gesture made during that pass still
//     makes the next one run at once (ownerMergeNotBefore), which looks at the
//     PR or the umbrella again. A pass that judged nothing (a release, a failed
//     attempt) keeps all four.

// OwnerMergeAsk is the owner's pending gesture as a pass read it: Ask is
// check | settle, At its token (time plus a random suffix, unique per write;
// compared for equality only); the zero value is none. A pass
// hands it back to NoteWatchmanOwnerMergeNotLanded and NoteWatchmanOwnerMerge,
// which compare it with the stored gesture before they clear or defer it.
type OwnerMergeAsk struct {
	Ask string
	At  string
}

// MergeCallResult is what NoteWatchmanMergeCall did.
type MergeCallResult int

const (
	// MergeCallMarked: the call mark is written; the merge may be called.
	MergeCallMarked MergeCallResult = iota
	// MergeCallLeaseLost: the pass no longer holds the item; nothing written.
	MergeCallLeaseLost
	// MergeCallTakenBack: the owner took the work back; nothing written.
	MergeCallTakenBack
	// MergeCallRefused: the project's auto_merge or the goal's merge_cap (read
	// in the same transaction) does not allow this merge; nothing written.
	MergeCallRefused
)

// OwnerMergeCard is the facts the owner-merge card shows, as the last pass
// saw them. PR 0 is a task merging into its umbrella, -1 unknown (a garbled
// card NotLanded replaced; the next stamp restores it). NotLandedAt is when the
// owner's "I merged it" found nothing (RFC3339, "" = never); it is dropped
// with the marker, and when PR, Base or Branch change. PRURL is the pull
// request's page as gh reports it ("" for a task merge, or a card stamped
// before it was kept): the owner's Open PR, hidden without it. SettleHeld says
// a pending "Settle anyway" waits because the umbrella's repository could not
// be read (NoteWatchmanSettleHeld); the next stamp of the card drops it. Reason
// is why the merge is his when the setting alone would leave it to Watchman
// (OwnerMergeWrote); "" = the setting, also in a card from before the field.
type OwnerMergeCard struct {
	PR          int    `json:"pr"`
	PRURL       string `json:"pr_url,omitempty"`
	Base        string `json:"base"`
	Branch      string `json:"branch"`
	Title       string `json:"title"`
	HasCI       bool   `json:"has_ci"`
	NotLandedAt string `json:"not_landed_at,omitempty"`
	SettleHeld  bool   `json:"settle_held,omitempty"`
	Reason      string `json:"reason,omitempty"`
}

// OwnerMergeWrote is the OwnerMergeCard.Reason of a merge the owner wrote
// before: a line of his that no approval of the branch has read.
const OwnerMergeWrote = "owner_wrote"

// ownerMergeToken is a gesture's owner_merge_ask_at: its time, then 8 random
// bytes in hex, so two writes at one clock value still differ. Only equality
// is ever read from it.
func ownerMergeToken(now time.Time) string {
	var b [8]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read never fails (Go 1.24+)
	return wmNanoTime(now) + "#" + hex.EncodeToString(b[:])
}

// ownerMergeAskIs holds when the stored gesture is the token given as its two
// arguments (ask, at); every SET expression of an UPDATE reads the row as it
// was, so it may appear in several of them.
const ownerMergeAskIs = `(owner_merge_ask = ? AND COALESCE(owner_merge_ask_at, '') = ?)`

// clearServedAsk clears the gesture only when it still is the token given
// twice as its arguments (ask, at, ask, at).
const clearServedAsk = `owner_merge_ask = CASE WHEN ` + ownerMergeAskIs + ` THEN NULL ELSE owner_merge_ask END,
	owner_merge_ask_at = CASE WHEN ` + ownerMergeAskIs + ` THEN NULL ELSE owner_merge_ask_at END`

// ownerMergeNotBefore sets not_before in every lease-holding write that ends a
// pass: now when the stored gesture is not the one the pass read (served) — the
// owner made it meanwhile, so the next pass runs at once — else the pass's own
// time. Its arguments are served.Ask, served.At, wmTime(now), wmTime(notBefore).
const ownerMergeNotBefore = `not_before = CASE WHEN owner_merge_ask IS NOT NULL AND NOT ` + ownerMergeAskIs + ` THEN ? ELSE ? END`

// dropOwnerMerge takes an item off the owner-merge gate for good: it ends, or
// its merge is called.
const dropOwnerMerge = `owner_merge_since = NULL, owner_merge_card = NULL, owner_merge_ask = NULL, owner_merge_ask_at = NULL`

// leaveOwnerMerge takes an item that goes on off the gate: as dropOwnerMerge,
// but a card whose reason is OwnerMergeWrote leaves that reason behind
// (keepMergeReason), with no marker, so nobody shows it.
const leaveOwnerMerge = `owner_merge_since = NULL, ` + keepMergeReason + `, owner_merge_ask = NULL, owner_merge_ask_at = NULL`

// keepMergeReason empties the card but for a reason that stands for as long as
// the item's approval does.
const keepMergeReason = `owner_merge_card = CASE WHEN json_valid(owner_merge_card) THEN
	CASE WHEN json_extract(owner_merge_card, '$.reason') = '` + OwnerMergeWrote + `' THEN json_object('reason', '` + OwnerMergeWrote + `') END ELSE NULL END`

// watchmanLeaseHeld is the WHERE clause of a lease-guarded item write; its two
// arguments are the item id and wmTime(lease).
const watchmanLeaseHeld = `id = ? AND state = 'deciding' AND lease_until = ?`

// NoteWatchmanMergeCall writes the call mark into the item's error column
// (and drops the owner-merge marker and card: the merge goes) only while the
// pass holds the lease, the work is still handed over in its own right
// (WatchmanItemArmedTx) and who merges it, WatchmanMergeRuleOn, is in allowed.
// Both are read in the transaction that writes the mark, so a Take back, or a
// rule narrowed after the pass read it, stops the call. off never allows a call.
func (db *DB) NoteWatchmanMergeCall(item int64, lease time.Time, mark string, allowed []string) (MergeCallResult, error) {
	result := MergeCallLeaseLost
	err := db.WithTx(func(tx *sql.Tx) error {
		var workbench, session, target int64
		switch err := tx.QueryRow(`SELECT workbench_id, COALESCE(session_id, 0), COALESCE(target_id, 0)
			FROM watchman_items WHERE `+watchmanLeaseHeld, item, wmTime(lease)).Scan(&workbench, &session, &target); {
		case errors.Is(err, sql.ErrNoRows):
			return nil
		case err != nil:
			return err
		}
		armed, err := WatchmanItemArmedTx(tx, session, target)
		if err != nil {
			return err
		}
		if !armed {
			result = MergeCallTakenBack
			return nil
		}
		rule, err := WatchmanMergeRuleOn(context.Background(), tx, workbench, session, target)
		if err != nil {
			return err
		}
		if rule.Mode == "off" || !slices.Contains(allowed, rule.Mode) {
			result = MergeCallRefused
			return nil
		}
		result = MergeCallMarked
		_, err = tx.Exec(`UPDATE watchman_items SET error = ?, `+dropOwnerMerge+` WHERE `+watchmanLeaseHeld,
			mark, item, wmTime(lease))
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("noting the merge call of watchman item %d: %w", item, err)
	}
	return result, nil
}

// NoteWatchmanOwnerMerge records that the merge waits for the owner: the
// marker is set at now if it was not (first reports that, for the once-only
// line to the agent), the card's facts are rewritten but a stored
// not_landed_at is kept, unless card brings its own, while it is about the
// same PR, base and branch, a fix request left on the item ends and the ones
// made so far no longer count, and the item goes back to the queue with its
// attempts given back (the pass judged it, so earlier failures do not add up
// over a long wait) — until notBefore, or until now when a gesture other than served
// (the one the pass read) is pending, so a gesture made during the pass is
// served at once. The served gesture itself is cleared: the pass answered it.
// So is any pending settle when the card's PR, base or branch changed: the
// owner pressed it on the old card. ok is false when the pass no longer holds the lease.
func (db *DB) NoteWatchmanOwnerMerge(item int64, lease time.Time, card OwnerMergeCard, served OwnerMergeAsk, notBefore, now time.Time) (first, ok bool, err error) {
	err = db.WithTx(func(tx *sql.Tx) error {
		var since, stored sql.NullString
		var target int64
		switch err := tx.QueryRow(`SELECT owner_merge_since, owner_merge_card, COALESCE(target_id, 0) FROM watchman_items WHERE `+watchmanLeaseHeld,
			item, wmTime(lease)).Scan(&since, &stored, &target); {
		case errors.Is(err, sql.ErrNoRows):
			return nil
		case err != nil:
			return err
		}
		samePlace := false
		if stored.Valid && stored.String != "" {
			// A card that does not decode whole is rewritten whole
			// (scanWatchmanItem reads it as none) and loses its
			// not_landed_at: a partial decode is not trusted.
			var old OwnerMergeCard
			if err := json.Unmarshal([]byte(stored.String), &old); err != nil {
				slog.Warn("watchman: rewriting an unreadable owner-merge card", "item", item, "err", err)
			} else {
				samePlace = old.PR == card.PR && old.Base == card.Base && old.Branch == card.Branch
				// -1: NotLanded just replaced a garbled card in this pass.
				if card.NotLandedAt == "" && (old.PR == -1 || samePlace) {
					card.NotLandedAt = old.NotLandedAt
				}
			}
		}
		if !samePlace {
			if _, err := tx.Exec(`UPDATE watchman_items SET owner_merge_ask = NULL, owner_merge_ask_at = NULL
				WHERE owner_merge_ask = 'settle' AND `+watchmanLeaseHeld, item, wmTime(lease)); err != nil {
				return err
			}
		}
		raw, err := json.Marshal(card)
		if err != nil {
			return err
		}
		res, err := tx.Exec(`UPDATE watchman_items SET state = 'queued', lease_until = NULL, attempts = 0,
			fix_head = '', fix_reason = '', fix_requested_at = NULL, fix_requests = 0,
			owner_merge_since = COALESCE(owner_merge_since, ?), owner_merge_card = ?,
			`+ownerMergeNotBefore+`, `+clearServedAsk+`
			WHERE `+watchmanLeaseHeld,
			wmTime(now), string(raw), served.Ask, served.At, wmTime(now), wmTime(notBefore), served.Ask, served.At, served.Ask, served.At, item, wmTime(lease))
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		first, ok = !since.Valid, n > 0
		if !ok {
			return nil
		}
		// The fix request ended: a refusal the owner dismissed in it is told again in the next.
		return closeWatchmanRefusalCardsTx(context.Background(), tx, target, WatchmanStartFix, item, "")
	})
	if err != nil {
		return false, false, fmt.Errorf("noting the owner merge of watchman item %d: %w", item, err)
	}
	return first, ok, nil
}

// NoteWatchmanOwnerMergeNotLanded records that the owner's "I merged it" found
// nothing at at, and clears the pending gesture only when it still is served
// (the token the pass read; the zero value clears nothing). A garbled card is
// replaced by one holding pr -1 (unknown, so settle stays refused: the item
// may be a PR) and not_landed_at; the pass's next stamp fills the facts. It leaves not_before and the state to the pass's following defer.
// False when the lease is gone or the marker is not set.
func (db *DB) NoteWatchmanOwnerMergeNotLanded(item int64, lease, at time.Time, served OwnerMergeAsk) (bool, error) {
	res, err := db.Exec(`UPDATE watchman_items SET owner_merge_card = CASE WHEN json_valid(owner_merge_card)
			THEN json_set(owner_merge_card, '$.not_landed_at', ?1) ELSE json_object('pr', -1, 'not_landed_at', ?1) END,
		`+clearServedAsk+`
		WHERE owner_merge_since IS NOT NULL AND owner_merge_card IS NOT NULL AND `+watchmanLeaseHeld,
		wmTime(at), served.Ask, served.At, served.Ask, served.At, item, wmTime(lease))
	if err != nil {
		return false, fmt.Errorf("noting the owner merge of watchman item %d did not land: %w", item, err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// NoteWatchmanSettleHeld says on the item's card that the pending "Settle
// anyway" waits for the umbrella's repository to be readable
// (OwnerMergeCard.SettleHeld). The gesture and the rest of the card stay; a
// garbled card is left alone. False when it wrote nothing: the lease is gone,
// or there is no readable card.
func (db *DB) NoteWatchmanSettleHeld(item int64, lease time.Time) (bool, error) {
	res, err := db.Exec(`UPDATE watchman_items SET owner_merge_card = json_set(owner_merge_card, '$.settle_held', json('true'))
		WHERE owner_merge_since IS NOT NULL AND owner_merge_ask = 'settle' AND json_valid(owner_merge_card) AND `+watchmanLeaseHeld,
		item, wmTime(lease))
	if err != nil {
		return false, fmt.Errorf("noting the held settle of watchman item %d: %w", item, err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// RequestWatchmanOwnerMergeCheck stores the owner's gesture on a merge that
// waits for him — check ("I merged it": look again now) or settle ("Settle
// anyway": only a task whose check found nothing) — stamped with now, and
// moves not_before to now so the next pass serves it. It never takes the
// lease: a pass holding the item keeps it, and clears the gesture only if it
// served this very one (ask and stamp). False when the item is not waiting
// for the owner (or, for settle, is not a failed task), or its work is no
// longer handed to Watchman: no pass leases such an item, so the gesture
// would never be served. The arming is read in the write itself, by the
// lease's own rule, so a take-back just before it is seen.
func (db *DB) RequestWatchmanOwnerMergeCheck(item int64, ask string, now time.Time) (bool, error) {
	return RequestWatchmanOwnerMergeCheckIn(context.Background(), db, item, ask, now)
}

// RequestWatchmanOwnerMergeCheckIn is RequestWatchmanOwnerMergeCheck on q, for
// a caller whose transaction writes more than the gesture.
func RequestWatchmanOwnerMergeCheckIn(ctx context.Context, q Querier, item int64, ask string, now time.Time) (bool, error) {
	var extra string
	switch ask {
	case "check":
	case "settle":
		extra = ` AND json_valid(owner_merge_card) AND json_extract(owner_merge_card, '$.pr') = 0
			AND json_extract(owner_merge_card, '$.not_landed_at') IS NOT NULL`
	default:
		return false, fmt.Errorf("owner-merge ask %q, want check or settle", ask)
	}
	res, err := q.ExecContext(ctx, `UPDATE watchman_items SET owner_merge_ask = ?, owner_merge_ask_at = ?, not_before = ?
		WHERE id = ? AND `+WatchmanWaitsForOwnerMergeSQL+` AND `+watchmanItemArmedSQL()+extra,
		ask, ownerMergeToken(now), wmTime(now), item)
	if err != nil {
		return false, fmt.Errorf("requesting an owner-merge %s of watchman item %d: %w", ask, item, err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// WatchmanWaitsForOwnerMergeSQL is a watchman_items row whose merge waits for the owner.
const WatchmanWaitsForOwnerMergeSQL = `state IN ('queued', 'deciding') AND owner_merge_since IS NOT NULL`

// WatchmanOwnerMergeTakenBackIn reports whether item still waits for the
// owner's merge but its work is no longer handed to Watchman: why
// RequestWatchmanOwnerMergeCheckIn refused it.
func WatchmanOwnerMergeTakenBackIn(ctx context.Context, q Querier, item int64) (bool, error) {
	var back bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM watchman_items
		WHERE id = ? AND `+WatchmanWaitsForOwnerMergeSQL+` AND NOT `+watchmanItemArmedSQL()+`)`, item).Scan(&back); err != nil {
		return false, fmt.Errorf("reading the arming of watchman item %d: %w", item, err)
	}
	return back, nil
}
