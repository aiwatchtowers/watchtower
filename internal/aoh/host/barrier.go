package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"watchtower/internal/aoh/journal"
	"watchtower/internal/db"
)

// errNotShippable: a row the barrier waits for can never ship as it stands.
var errNotShippable = errors.New("aoh host: ship barrier: the record cannot ship")

// barrierKickGap is the least time between two ticks the barrier kicks, so
// a relay that fails fast is not hammered while the barrier waits.
const barrierKickGap = 500 * time.Millisecond

// ShipThrough blocks until the current state of rows (each by table and
// rowid) has shipped to the relay, and returns nil; it kicks ticks and
// waits for them until then, or returns ctx's error. It is the barrier
// before an external effect (spec §6.3, Task 20): the run's begun record
// (its run row, its agent_actions row claimed executing) is on the relay
// before the effect, so a holder that takes over after a crash sees it and
// never runs the effect again.
//
// It waits for the rows' own log entries only (written at or before the
// call), so a stuck change of another row never holds it. It fails closed
// (errNotShippable) when a row is not journalled (its table's class or
// Where keeps it back) or when the pack sets it aside instead of shipping
// it (handback_skipped: too large, an unresolved account, a fenced void);
// a log entry gone otherwise was shipped and pruned or coalesced into a
// later one of the same key, which is waited for alike. A skip of a key
// counts whenever it was written for the reasons that drop the key's log
// rows (oversize, an unresolved account, a dropped delete), not only after
// the call: a tick may pack between the caller's claim and the call, and
// the record it set aside then has no log row left to wait for. The keys
// of a begun record are its run's row and its own action row, so such a
// skip is about this record (or an earlier version of it: refused, the
// effect is not made, and a retry is the owner's). A fenced void counts
// when its id is above voidMark, the handback_skipped id the caller read
// before it claimed the run (db.HandbackSkipMark): a void since the claim
// dropped this attempt's changes, even one a lease that lapsed and came
// back under the same epoch left (no lease check catches that one), while
// an earlier attempt's void of a resumed run's row does not refuse. An
// 'unresolved_account' skip the next pack would clear (the account
// resolved since) still refuses this attempt.
// HostScoped tables are refused (their log also needs the row's host): no
// begun record lives in one.
//
// It never ships by itself and holds no lock while it waits: the ticks of
// Run ship (shipAll), and a tick that cannot (the relay unreachable, the
// lease not held) leaves the rows unshipped and the wait goes on. The
// caller checks the lease again after the barrier (Executor.beforeEffect).
func (h *Host) ShipThrough(ctx context.Context, rows []db.JournalRow, voidMark int64) error {
	keys, err := h.barrierKeys(ctx, rows)
	if err != nil {
		return err
	}
	var logMark int64
	if err := h.cfg.DB.QueryRowContext(ctx, `SELECT COALESCE(MAX(id), 0) FROM handback_log`).Scan(&logMark); err != nil {
		return fmt.Errorf("aoh host: ship barrier: %w", err)
	}
	var lastKick time.Time
	for {
		h.mu.Lock()
		ch := h.tickDone
		h.mu.Unlock()
		var skipped string
		var waiting bool
		err := h.cfg.DB.QueryRowContext(ctx, `SELECT
			COALESCE((SELECT s.reason FROM handback_skipped s, json_each(?2) k
				WHERE s.tbl = json_extract(k.value, '$[0]') AND s.nkey = json_extract(k.value, '$[1]')
				  AND (s.id > ?4 OR s.reason IN ('unresolved_account', 'oversize', 'unresolved_delete_dropped')) LIMIT 1), ''),
			EXISTS (SELECT 1 FROM handback_log l, json_each(?2) k
				WHERE l.tbl = json_extract(k.value, '$[0]') AND l.nkey = json_extract(k.value, '$[1]') AND l.id <= ?1
				  AND (l.shipped_seq IS NULL OR (l.baseline_id = ?3 AND l.shipped_seq IN
				      (SELECT seq FROM handback_batches WHERE baseline_id = ?3 AND shipped = 0))))`,
			logMark, keys, h.cfg.BaselineID, voidMark).Scan(&skipped, &waiting)
		if err != nil {
			return fmt.Errorf("aoh host: ship barrier: %w", err)
		}
		if skipped != "" {
			return fmt.Errorf("%w (%s)", errNotShippable, skipped)
		}
		if !waiting {
			return nil
		}
		if gap := barrierKickGap - time.Since(lastKick); gap > 0 {
			select {
			case <-ctx.Done():
				return fmt.Errorf("aoh host: ship barrier: %w", context.Cause(ctx))
			case <-time.After(gap):
			}
		}
		lastKick = time.Now()
		h.Kick()
		select {
		case <-ctx.Done():
			return fmt.Errorf("aoh host: ship barrier: %w", context.Cause(ctx))
		case <-ch:
		}
	}
}

// barrierKeys is rows as a JSON array of [table, nkey] pairs, the key each
// row is logged under; errNotShippable for a row no journal entry ships.
func (h *Host) barrierKeys(ctx context.Context, rows []db.JournalRow) (string, error) {
	pairs := make([][2]string, 0, len(rows))
	for _, r := range rows {
		s, ok := journal.Spec(r.Table)
		if !ok || (s.Class != journal.Journal && s.Class != journal.JournalOwner) {
			return "", fmt.Errorf("%w: %s is not journalled", errNotShippable, r.Table)
		}
		where := "1"
		if s.Where != "" {
			where = s.Where
		}
		var key string
		var ships bool
		// The Where is over the bare table name: the key expression reads
		// the same row under its table name.
		err := h.cfg.DB.QueryRowContext(ctx, `SELECT `+journal.KeyExpr(s, `"`+r.Table+`"`)+`, (`+where+`) FROM "`+r.Table+`" WHERE rowid = ?`, r.ID).
			Scan(&key, &ships)
		if err != nil {
			return "", fmt.Errorf("aoh host: ship barrier: %s row %d: %w", r.Table, r.ID, err)
		}
		if !ships {
			return "", fmt.Errorf("%w: %s row %d is kept back", errNotShippable, r.Table, r.ID)
		}
		pairs = append(pairs, [2]string{r.Table, key})
	}
	b, err := json.Marshal(pairs)
	return string(b), err
}
