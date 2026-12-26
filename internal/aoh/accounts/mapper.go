package accounts

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"watchtower/internal/aoh/journal"
	"watchtower/internal/aoh/peer"
)

// ErrIdentityMismatch means the provider answered another identity than the
// account row holds; nothing is mapped.
var ErrIdentityMismatch = errors.New("aoh accounts: the provider's identity does not match the account")

// ErrAccountGone means the account was removed or purged here; it is not mapped.
var ErrAccountGone = errors.New("aoh accounts: the account was removed here")

// icsCalendar says the account is an ICS feed calendar, by its provider
// alone: an incomplete CalDAV row (no username, no URL) has no identity
// (ErrNoIdentity) and is refused, never taken for an ICS feed.
func icsCalendar(ctx context.Context, q journal.RowQuerier, source string, id int64) (bool, error) {
	if source != "calendar" {
		return false, nil
	}
	var provider string
	err := q.QueryRowContext(ctx, `SELECT provider FROM calendar_accounts WHERE id = ?`, id).Scan(&provider)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil // accountKey answers ErrNoAccount
	case err != nil:
		return false, fmt.Errorf("aoh accounts: reading calendar %d: %w", id, err)
	}
	return provider == "ics", nil
}

// Verify maps this host's account of source with id localID to its
// workspace account key in handback_account_map, after checking the
// provider's identity answer (providerIdentity: the key without its
// "<source>:", as AccountKey forms it; an ICS feed's URL, whose hash is
// its key) against the account row. Called from sign-in on the AOH (Task
// 24) and on the primary for its own accounts at link.
//
// Writers of handback_account_map: Verify (this, the only one that adds
// rows), the account purge steps (internal/db aohPurgeSteps, which
// delete an account's rows; the delete leaves the key in
// handback_purge_pending, journal.PurgeCaptureTrigger) and the purge
// runner (internal/aoh/purge: raises a mapped account's generation on the
// peer's purge record). All run in write transactions, so they never
// interleave: a purge that commits first leaves Verify a purged
// row, which it refuses (ErrAccountGone); a Verify that commits first is
// undone by the purge. Apply resolves keys inside its own write
// transaction (Mapper.Resolve), so it sees either side whole.
//
// Verify also records the key's hash in handback_account_seen (its only
// writer; rows are never deleted; keyed by the host secret, hostSecret),
// so once the map row goes (a purge, a re-map of the row under another
// identity, the key moving to another row) Resolve answers AccountGone, not AccountUnmapped. When the key was
// mapped to another local row Y (a CalDAV or Slack account removed and
// added again), Y loses it: Y then has no map row, and Keys answers
// journal.ErrAccountKeyGone for Y while Y's row is removed or deleted, or
// waits (not ok) while Y is live, until Y is verified again. Verify drops
// the key's stall note (handback_account_stall). Failure: any error rolls
// the whole transaction back; the map is as before.
func Verify(ctx context.Context, db *sql.DB, source string, localID int64, providerIdentity string) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("aoh accounts: verifying %s %d: %w", source, localID, err)
	}
	defer func() { _ = tx.Rollback() }()
	gone, err := removed(ctx, tx, source, localID)
	if err != nil {
		return err
	}
	if gone {
		return fmt.Errorf("%w: %s %d", ErrAccountGone, source, localID)
	}
	ics, err := icsCalendar(ctx, tx, source, localID)
	if err != nil {
		return err
	}
	var key string
	if !ics {
		key, err = accountKey(ctx, tx, source, localID)
	}
	switch {
	case ics:
		if strings.TrimSpace(providerIdentity) == "" {
			return fmt.Errorf("%w: an ICS calendar needs its feed URL", ErrIdentityMismatch)
		}
		key = icsKey(providerIdentity)
	case err != nil:
		return err
	default:
		if !sameIdentity(source, key, source+":"+providerIdentity) {
			return fmt.Errorf("%w: %s %d", ErrIdentityMismatch, source, localID)
		}
	}
	// One key per local account: a row that now holds another identity
	// (re-signed in as another user) loses its old key, whose hash stays
	// in handback_account_seen: that account is gone here.
	// The re-key delete is no purge: the guard row keeps the purge
	// capture trigger (journal.PurgeCaptureTrigger) from queueing it.
	if err := rekeyDelete(ctx, tx, source, localID, key); err != nil {
		return fmt.Errorf("aoh accounts: verifying %s %d: %w", source, localID, err)
	}
	secret, err := hostSecret(ctx, tx)
	if err != nil {
		return fmt.Errorf("aoh accounts: verifying %s %d: %w", source, localID, err)
	}
	hash := keyHash(secret, key)
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO handback_account_seen (account_source, key_hash) VALUES (?, ?)`, source, hash); err != nil {
		return fmt.Errorf("aoh accounts: verifying %s %d: %w", source, localID, err)
	}
	// One local account per key: the last verified wins. The generation
	// starts at the purge floor (a purge of the key, converted into
	// handback_purge_generation or still pending, so the new records carry a tag no
	// retried delete of the purged generation matches) and an existing
	// row's is raised to it, never lowered.
	var floor int
	if err := tx.QueryRowContext(ctx, `SELECT max(1,
			COALESCE((SELECT generation FROM handback_purge_generation WHERE account_source = ?1 AND key_hash = ?2), 1),
			COALESCE((SELECT max(generation) + 1 FROM handback_purge_pending WHERE account_key = ?3), 1))`, source, hash, key).Scan(&floor); err != nil {
		return fmt.Errorf("aoh accounts: verifying %s %d: %w", source, localID, err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO handback_account_map (account_key, account_source, account_id, generation, verified_at)
		VALUES (?, ?, ?, ?, strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
		ON CONFLICT (account_key) DO UPDATE SET account_source = excluded.account_source,
			account_id = excluded.account_id, verified_at = excluded.verified_at,
			generation = max(handback_account_map.generation, excluded.generation)`, key, source, localID, floor); err != nil {
		return fmt.Errorf("aoh accounts: verifying %s %d: %w", source, localID, err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM handback_account_stall WHERE account_key = ?`, key); err != nil {
		return fmt.Errorf("aoh accounts: verifying %s %d: %w", source, localID, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("aoh accounts: verifying %s %d: %w", source, localID, err)
	}
	return nil
}

// sameIdentity compares two keys; addresses and hosts compare without case.
func sameIdentity(source, a, b string) bool {
	if source == "google" || source == "imap" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// removed says whether the account row is gone or marked removed/purged.
func removed(ctx context.Context, q querier, source string, id int64) (bool, error) {
	if source == "calendar" {
		// calendar_accounts has no removed status: deleting the row is
		// its removal.
		var one int
		err := q.QueryRowContext(ctx, `SELECT 1 FROM calendar_accounts WHERE id = ?`, id).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			return true, nil
		}
		if err != nil {
			return false, fmt.Errorf("aoh accounts: reading calendar account %d: %w", id, err)
		}
		return false, nil
	}
	table, ok := journal.ProjectionTable(source)
	if !ok || table == "workspace" {
		return false, fmt.Errorf("aoh accounts: unknown account source %q", source)
	}
	var status string
	err := q.QueryRowContext(ctx, `SELECT status FROM `+table+` WHERE id = ?`, id).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("aoh accounts: reading %s account %d: %w", source, id, err)
	}
	return status == "removed" || status == "purged", nil
}

// Mapper resolves a peer's account keys for Apply (journal.AccountMapper)
// from handback_account_map, handback_account_seen and the account rows.
// It never writes.
type Mapper struct{}

// Resolve says what accountKey of source is here, read through q (Apply's
// write transaction): AccountMapped with the local id while its mapped row
// is live and still holds the key's identity; AccountGone when it was
// mapped once and the row was since removed, purged, deleted (a Google
// removal) or re-signed in as another identity, or when it has no map
// row but its hash is in handback_account_seen (mapped once: purged
// since, or moved); AccountUnmapped when it was never mapped. An ICS feed, whose key only Verify knows, is Mapped while its
// row is there. err is a read failure, distinct from not found.
func (Mapper) Resolve(ctx context.Context, q journal.RowQuerier, source, key string) (int64, journal.AccountState, error) {
	var id int64
	err := q.QueryRowContext(ctx, `SELECT account_id FROM handback_account_map WHERE account_key = ? AND account_source = ?`, key, source).Scan(&id)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		var secret []byte
		err := q.QueryRowContext(ctx, `SELECT secret FROM handback_host_secret WHERE id = 1`).Scan(&secret)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			// No secret: Verify never ran here, so nothing was seen.
			return 0, journal.AccountUnmapped, nil
		case err != nil:
			return 0, 0, fmt.Errorf("aoh accounts: resolving a %s key: %w", source, err)
		}
		var one int
		err = q.QueryRowContext(ctx, `SELECT 1 FROM handback_account_seen WHERE account_source = ? AND key_hash = ?`, source, keyHash(secret, key)).Scan(&one)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return 0, journal.AccountUnmapped, nil
		case err != nil:
			return 0, 0, fmt.Errorf("aoh accounts: resolving a %s key: %w", source, err)
		}
		return 0, journal.AccountGone, nil
	case err != nil:
		return 0, 0, fmt.Errorf("aoh accounts: resolving a %s key: %w", source, err)
	}
	gone, err := removed(ctx, q, source, id)
	if err != nil {
		return 0, 0, err
	}
	if gone {
		return 0, journal.AccountGone, nil
	}
	cur, err := accountKey(ctx, q, source, id)
	switch {
	case errors.Is(err, ErrNoIdentity):
		return id, journal.AccountMapped, nil
	case errors.Is(err, ErrNoAccount):
		return 0, journal.AccountGone, nil
	case err != nil:
		return 0, 0, err
	case !sameIdentity(source, cur, key):
		return 0, journal.AccountGone, nil // repurposed: another identity now
	}
	return id, journal.AccountMapped, nil
}

// Keys gives the writer its accounts' keys and tags (journal.AccountKeys)
// from handback_account_map, read through the caller's transaction: an
// account not verified yet has neither (ok false), and its rows wait
// unpacked. An account with no map row whose row is removed, purged or
// deleted here (a purge deleted its map row, or Verify moved its key to
// another row) answers journal.ErrAccountKeyGone: Pack drops its own
// rows and ships a reference to it as gone. Nothing here keeps a purged
// account's key: a live row at a reused id never takes an old key.
//
// Tags are taken under Ring's current key when Ring is set (the host
// runner: Task 34 rotates the key while it runs, and an epoch it drops
// must not keep naming new records, or a purge, which derives its tags
// from the epochs left in the ring, would miss them); WorkspaceKey
// otherwise, or while the ring holds no key.
type Keys struct {
	WorkspaceKey peer.WorkspaceKey
	Ring         CurrentKey
}

// CurrentKey is the ring's current workspace key (peer.KeyStore).
type CurrentKey interface {
	Current() (peer.WorkspaceKey, bool)
}

func (k Keys) tagKey() peer.WorkspaceKey {
	if k.Ring != nil {
		if c, ok := k.Ring.Current(); ok {
			return c
		}
	}
	return k.WorkspaceKey
}

func (Keys) row(ctx context.Context, q journal.RowQuerier, source string, id int64) (string, int, bool, error) {
	var key string
	var gen int
	err := q.QueryRowContext(ctx, `SELECT account_key, generation FROM handback_account_map WHERE account_source = ? AND account_id = ?`, source, id).Scan(&key, &gen)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		gone, err := removed(ctx, q, source, id)
		switch {
		case err != nil:
			return "", 0, false, err
		case gone:
			return "", 0, false, fmt.Errorf("%w: %s %d", journal.ErrAccountKeyGone, source, id)
		}
		return "", 0, false, nil
	case err != nil:
		return "", 0, false, fmt.Errorf("aoh accounts: reading the account map: %w", err)
	}
	return key, gen, true, nil
}

// rekeyDelete drops localID's map row under any key but key, holding the
// handback_map_rekey guard row for the statement so the purge capture
// trigger (journal.PurgeCaptureTrigger) skips it. Inside Verify's write
// transaction: the guard row is never seen outside it, and a rollback
// takes it with the rest.
func rekeyDelete(ctx context.Context, tx *sql.Tx, source string, localID int64, key string) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO handback_map_rekey (one) VALUES (1)`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM handback_account_map WHERE account_source = ? AND account_id = ? AND account_key != ?`, source, localID, key); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM handback_map_rekey`)
	return err
}

// SeenHash is key's hash as handback_account_seen holds it on this host,
// read through q; ok false when no Verify ran here yet (no host secret, so
// nothing was seen). For the purge runner, which keeps a purged key's
// next generation under it (handback_purge_generation).
func SeenHash(ctx context.Context, q journal.RowQuerier, key string) (string, bool, error) {
	var secret []byte
	err := q.QueryRowContext(ctx, `SELECT secret FROM handback_host_secret WHERE id = 1`).Scan(&secret)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", false, nil
	case err != nil:
		return "", false, fmt.Errorf("aoh accounts: reading the host secret: %w", err)
	}
	return keyHash(secret, key), true, nil
}

// keyHash is a key's hash as handback_account_seen holds it: HMAC-SHA256
// under this host's secret (handback_host_secret), hex. Keyed, so a seen
// hash cannot be matched against a guessed key without this database, and
// two hosts store unrelated values for one key; seen is only ever compared
// on the host that wrote it.
func keyHash(secret []byte, key string) string {
	m := hmac.New(sha256.New, secret)
	m.Write([]byte(key))
	return hex.EncodeToString(m.Sum(nil))
}

// hostSecret is this host's secret for keyHash, created on first use
// inside Verify's write transaction. Only writer: this function (INSERT OR
// IGNORE of a fresh random 32 bytes, then a read): two racing Verifies are
// serialized by their write transactions, the first insert wins and both
// read it. A crash before commit leaves no secret and no seen row; the
// next Verify creates one. The row is never journalled (HostLocal) and
// never rotated: a new secret would make every seen hash unreachable.
func hostSecret(ctx context.Context, tx *sql.Tx) ([]byte, error) {
	fresh := make([]byte, 32)
	if _, err := rand.Read(fresh); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO handback_host_secret (id, secret) VALUES (1, ?)`, fresh); err != nil {
		return nil, err
	}
	var secret []byte
	if err := tx.QueryRowContext(ctx, `SELECT secret FROM handback_host_secret WHERE id = 1`).Scan(&secret); err != nil {
		return nil, err
	}
	return secret, nil
}

// Tag is the account's acct_tag (peer.AcctTag over its key and generation).
func (k Keys) Tag(ctx context.Context, q journal.RowQuerier, source string, accountID int64) (string, bool, error) {
	key, gen, ok, err := k.row(ctx, q, source, accountID)
	if !ok || err != nil {
		return "", false, err
	}
	return peer.AcctTag(k.tagKey(), key, gen), true, nil
}

// Key is the account's workspace account key, for a reference to it in
// another row (the directory). A removed account Y with no map row whose
// identity was signed in again as a live account X here (Verify moved the
// key K to X) answers K: the reference names that identity, which this
// host still has, so the receiver maps it rather than dropping it. Y's own
// rows still answer gone through Tag (they belong to the removed row).
// Read through the caller's transaction, so a Verify or a purge is seen
// whole or not at all.
func (k Keys) Key(ctx context.Context, q journal.RowQuerier, source string, accountID int64) (string, int64, bool, error) {
	key, _, ok, err := k.row(ctx, q, source, accountID)
	if errors.Is(err, journal.ErrAccountKeyGone) {
		if moved, via, found, merr := movedKey(ctx, q, source, accountID); merr != nil {
			return "", 0, false, merr
		} else if found {
			return moved, via, true, nil
		}
	}
	return key, accountID, ok, err
}

// movedKey is the key of removed account id's identity, and the live
// account it is mapped to (via), when it is mapped to another live account
// here; found false when id's row has no identity
// left (deleted, ErrNoAccount/ErrNoIdentity) or the key is not mapped to a
// live row.
func movedKey(ctx context.Context, q journal.RowQuerier, source string, id int64) (string, int64, bool, error) {
	cur, err := accountKey(ctx, q, source, id)
	switch {
	case errors.Is(err, ErrNoAccount), errors.Is(err, ErrNoIdentity):
		return "", 0, false, nil
	case err != nil:
		return "", 0, false, err
	}
	var other int64
	err = q.QueryRowContext(ctx, `SELECT account_id FROM handback_account_map WHERE account_source = ? AND account_key = ?`, source, cur).Scan(&other)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", 0, false, nil
	case err != nil:
		return "", 0, false, fmt.Errorf("aoh accounts: reading the account map: %w", err)
	}
	gone, err := removed(ctx, q, source, other)
	if err != nil || gone {
		return "", 0, false, err
	}
	return cur, other, true, nil
}

var (
	_ journal.AccountMapper = Mapper{}
	_ journal.AccountKeys   = Keys{}
)
