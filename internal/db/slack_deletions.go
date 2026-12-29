package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
)

// SlackMessageKey names one stored Slack message: the namespaced channel id
// ("<account>:<raw id>") and the Slack ts.
type SlackMessageKey struct{ ChannelID, TS string }

// LiveSlackMessageKeys lists the account's live, plain messages (empty subtype
// and not deleted) by a known human author with from <= ts_unix < to. These
// are the rows search.messages is expected to return: it never returns
// join/leave events, and app/bot posts (no user, or a bot user, honouring
// is_bot_override) may never reach it, so those are left out too, as is an
// author with no users row (most likely an app, bot or external user).
func (db *DB) LiveSlackMessageKeys(accountID int64, from, to float64) ([]SlackMessageKey, error) {
	prefix := strconv.FormatInt(accountID, 10)
	rows, err := db.Query(`SELECT m.channel_id, m.ts FROM messages m
		JOIN users u ON u.id = m.user_id
		WHERE m.channel_id >= ? AND m.channel_id < ? AND m.subtype = '' AND m.is_deleted = 0
		  AND m.ts_unix >= ? AND m.ts_unix < ?
		  AND COALESCE(u.is_bot_override, u.is_bot) = 0`, prefix+":", prefix+";", from, to)
	if err != nil {
		return nil, fmt.Errorf("listing live slack messages of account %d: %w", accountID, err)
	}
	defer rows.Close()
	var keys []SlackMessageKey
	for rows.Next() {
		var k SlackMessageKey
		if err := rows.Scan(&k.ChannelID, &k.TS); err != nil {
			return nil, fmt.Errorf("scanning live slack message: %w", err)
		}
		keys = append(keys, k)
	}
	return keys, rows.Err()
}

// TombstoneSlackMessages turns each live message into a tombstone in one
// transaction: is_deleted = 1, empty text and raw_json = "{}" (ts, user and
// thread_ts stay so threads and ids still resolve), and deletes its reactions,
// files and media_items rows (image and link descriptions). The inbox items
// made from the message stay, but their copies of its text (snippet, context,
// raw_text, and its entry in a channel item's mentions list) are blanked.
// FTS and kb_dirty follow through triggers. A key that is already a
// tombstone, or not stored, is skipped. Keys are written in transactions of
// at most tombstoneBatch, so no write holds the lock long. It returns how
// many rows were tombstoned (those of committed batches when a later batch
// fails).
func (db *DB) TombstoneSlackMessages(keys []SlackMessageKey) (int, error) {
	total := 0
	for start := 0; start < len(keys); start += tombstoneBatch {
		n, err := db.tombstoneSlackBatch(keys[start:min(start+tombstoneBatch, len(keys))])
		total += n
		if err != nil {
			return total, err
		}
	}
	return total, nil
}

// tombstoneBatch caps the keys one tombstone transaction writes.
const tombstoneBatch = 200

// clearSlackCopies are the statements that clear what is left of one
// tombstoned message, each taking (channel id, ts).
var clearSlackCopies = []string{
	`DELETE FROM reactions WHERE channel_id = ? AND message_ts = ?`,
	`DELETE FROM files WHERE message_channel_id = ? AND message_ts = ?`,
	// A tombstone is an UPDATE, so the media_items cascade never fires:
	// the image and link descriptions go explicitly. media_items_kb_dirty_del
	// marks each ok row's stored kb_ref, which can be stale (a top-level
	// message that gained replies moved from its day document to its
	// thread); messages_kb_dirty marks the document the message renders
	// into now (the SQL twin of kb.MediaParentRef). A fetch that returns
	// the message lets discovery record its media again.
	`DELETE FROM media_items WHERE slack_channel_id = ? AND slack_ts = ?`,
	`UPDATE inbox_items SET snippet = '', context = '', raw_text = ''
	 WHERE channel_id = ? AND message_ts = ? AND (snippet != '' OR context != '' OR raw_text != '')`,
}

// blankSlackMention blanks the message's text in a channel-level item's
// mentions list (ts deduped, so at most one entry matches). An entry with no
// text is a deleted message, which the owner's Inbox rules no longer count.
const blankSlackMention = `UPDATE inbox_items SET mentions = json_set(mentions, '$[' || (
	     SELECT key FROM json_each(inbox_items.mentions) WHERE json_extract(value, '$.ts') = ?2) || '].text', '')
	 WHERE channel_id = ?1 AND json_valid(mentions) AND EXISTS (
	     SELECT 1 FROM json_each(inbox_items.mentions)
	     WHERE json_extract(value, '$.ts') = ?2 AND json_extract(value, '$.text') != '')`

// openItemsListingSlackMessage finds the open items whose mentions list the
// message (channel id, ts).
const openItemsListingSlackMessage = `SELECT id FROM inbox_items
	 WHERE channel_id = ?1 AND ` + openInboxItemClause + ` AND json_valid(mentions) AND EXISTS (
	     SELECT 1 FROM json_each(inbox_items.mentions) WHERE json_extract(value, '$.ts') = ?2)`

func (db *DB) tombstoneSlackBatch(keys []SlackMessageKey) (int, error) {
	tx, err := db.Begin()
	if err != nil {
		return 0, fmt.Errorf("begin slack tombstone tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// The items that lost a listed message are matched again at the end of
	// the batch, with the rules read once. A batch that blanks no listed
	// message reads no rule.
	rematch := map[int64]bool{}
	n := 0
	for _, k := range keys {
		res, err := tx.Exec(`UPDATE messages SET is_deleted = 1, text = '', raw_json = '{}'
			WHERE channel_id = ? AND ts = ? AND is_deleted = 0`, k.ChannelID, k.TS)
		if err != nil {
			return 0, fmt.Errorf("tombstoning %s/%s: %w", k.ChannelID, k.TS, err)
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return 0, fmt.Errorf("tombstoning %s/%s: %w", k.ChannelID, k.TS, err)
		}
		if affected == 0 {
			continue
		}
		n++
		for _, q := range clearSlackCopies {
			if _, err := tx.Exec(q, k.ChannelID, k.TS); err != nil {
				return 0, fmt.Errorf("clearing copies of %s/%s: %w", k.ChannelID, k.TS, err)
			}
		}
		if err := blankListedSlackMention(tx, k, rematch); err != nil {
			return 0, err
		}
	}
	if err := applyInboxRulesToAll(tx, rematch); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit slack tombstones: %w", err)
	}
	return n, nil
}

// blankListedSlackMention blanks the message's entry in the mentions of the
// items that list it and adds the open ones among them to rematch.
func blankListedSlackMention(tx *sql.Tx, k SlackMessageKey, rematch map[int64]bool) error {
	res, err := tx.Exec(blankSlackMention, k.ChannelID, k.TS)
	if err != nil {
		return fmt.Errorf("clearing copies of %s/%s: %w", k.ChannelID, k.TS, err)
	}
	blanked, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("clearing copies of %s/%s: %w", k.ChannelID, k.TS, err)
	}
	if blanked == 0 {
		return nil
	}
	rows, err := tx.Query(openItemsListingSlackMessage, k.ChannelID, k.TS)
	if err != nil {
		return fmt.Errorf("finding the inbox items that listed %s/%s: %w", k.ChannelID, k.TS, err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return fmt.Errorf("finding the inbox items that listed %s/%s: %w", k.ChannelID, k.TS, err)
		}
		rematch[id] = true
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("finding the inbox items that listed %s/%s: %w", k.ChannelID, k.TS, err)
	}
	return nil
}

// applyInboxRulesToAll matches the given items again, reading the rules
// once; no item, no read.
func applyInboxRulesToAll(tx *sql.Tx, ids map[int64]bool) error {
	if len(ids) == 0 {
		return nil
	}
	rules, _, err := loadInboxRules(context.Background(), tx)
	if err != nil {
		return err
	}
	for _, id := range slices.Sorted(maps.Keys(ids)) {
		if err := applyInboxRulesTo(tx, rules, id); err != nil {
			return err
		}
	}
	return nil
}

// SlackDeletionSweepDay returns the last UTC day ("YYYY-MM-DD") the Slack
// deletion sweep finished for the account; "" means it never ran.
func (db *DB) SlackDeletionSweepDay(accountID int64) (string, error) {
	var day string
	if err := db.QueryRow(`SELECT deletion_sweep_day FROM slack_accounts WHERE id = ?`, accountID).Scan(&day); err != nil {
		return "", fmt.Errorf("reading deletion sweep day of slack account %d: %w", accountID, err)
	}
	return day, nil
}

// SetSlackDeletionSweepDay stores day ("YYYY-MM-DD", UTC) as the last day the
// Slack deletion sweep finished for the account.
func (db *DB) SetSlackDeletionSweepDay(accountID int64, day string) error {
	res, err := db.Exec(`UPDATE slack_accounts SET deletion_sweep_day = ? WHERE id = ?`, day, accountID)
	if err != nil {
		return fmt.Errorf("setting deletion sweep day of slack account %d: %w", accountID, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("setting deletion sweep day: no slack_accounts row %d", accountID)
	}
	return nil
}

// NextSlackSweepDay returns the newest UTC day holding a live plain message
// (empty subtype, not deleted) of the account with ts_unix < before; ok is
// false when there is none.
func (db *DB) NextSlackSweepDay(accountID int64, before float64) (day string, ok bool, err error) {
	prefix := strconv.FormatInt(accountID, 10)
	err = db.QueryRow(`SELECT date(ts_unix, 'unixepoch') FROM messages
		WHERE channel_id >= ? AND channel_id < ? AND subtype = '' AND is_deleted = 0 AND ts_unix < ?
		ORDER BY ts_unix DESC LIMIT 1`, prefix+":", prefix+";", before).Scan(&day)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("finding next sweep day of slack account %d: %w", accountID, err)
	}
	return day, true, nil
}
