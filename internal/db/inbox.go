package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"watchtower/internal/inboxrules"
	watchtowerslack "watchtower/internal/slack"
)

// inboxSelectCols is the standard SELECT column list for inbox_items.
const inboxSelectCols = `id, channel_id, message_ts, thread_ts, sender_user_id,
	trigger_type, snippet, context, raw_text, permalink, status, priority,
	ai_reason, resolved_reason, snooze_until, COALESCE(waiting_user_ids,''), target_id,
	COALESCE(read_at,''), created_at, updated_at,
	COALESCE(item_class,'actionable'), COALESCE(archived_at,''), COALESCE(archive_reason,''),
	COALESCE(why_matters,''), COALESCE(thread_digest,''), COALESCE(draft_reply,''), COALESCE(card_status,'none'), COALESCE(card_generated_at,''),
	COALESCE(composed_at,''), mentions, mentions_earlier, unlisted_messages, rule_action`

// inboxItemColumns is an alias for inboxSelectCols used by feed queries.
const inboxItemColumns = inboxSelectCols

// scanInboxItem scans an InboxItem from a row with the standard SELECT column list.
func scanInboxItem(row interface{ Scan(...any) error }) (*InboxItem, error) {
	var it InboxItem
	var cardGeneratedAt string
	if err := row.Scan(
		&it.ID, &it.ChannelID, &it.MessageTS, &it.ThreadTS, &it.SenderUserID,
		&it.TriggerType, &it.Snippet, &it.Context, &it.RawText, &it.Permalink, &it.Status, &it.Priority,
		&it.AIReason, &it.ResolvedReason, &it.SnoozeUntil, &it.WaitingUserIDs, &it.TargetID,
		&it.ReadAt, &it.CreatedAt, &it.UpdatedAt,
		&it.ItemClass, &it.ArchivedAt, &it.ArchiveReason,
		&it.WhyMatters, &it.ThreadDigest, &it.DraftReply, &it.CardStatus, &cardGeneratedAt,
		&it.ComposedAt, &it.Mentions, &it.MentionsEarlier, &it.UnlistedMessages, &it.RuleAction,
	); err != nil {
		return nil, err
	}
	it.CardGeneratedAt = cardGeneratedAt
	return &it, nil
}

// scanInboxItems scans all rows into a slice of InboxItem.
func scanInboxItems(rows interface {
	Next() bool
	Scan(...any) error
	Err() error
}) ([]InboxItem, error) {
	var items []InboxItem
	for rows.Next() {
		it, err := scanInboxItem(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, *it)
	}
	return items, rows.Err()
}

// CreateInboxItem inserts a new inbox item and returns its ID. In the same
// transaction the owner's Inbox rules decide its rule_action and rule_key
// (applyInboxRules).
//
// UnlistedMessages "" is filled here: a Slack thread item, which lists no
// message in Mentions, starts with its own sender and trigger
// (backfill-mentions creates such items one message at a time), any other
// item with "[]".
func (db *DB) CreateInboxItem(it InboxItem) (int64, error) {
	if it.Status == "" {
		it.Status = "pending"
	}
	if it.Priority == "" {
		it.Priority = "medium"
	}
	if it.ItemClass == "" {
		it.ItemClass = "actionable"
	}
	now := time.Now().UTC().Format("2006-01-02T15:04:05Z")
	if it.Mentions == "" {
		it.Mentions = "[]"
	}
	if it.UnlistedMessages == "" {
		row := ruleItem{threadTS: it.ThreadTS, sender: it.SenderUserID, trigger: it.TriggerType}
		it.UnlistedMessages = "[]"
		if row.slackThread() {
			it.UnlistedMessages = packMessages([]inboxrules.Message{row.own()})
		}
	}
	var id int64
	err := db.WithTx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`INSERT INTO inbox_items (channel_id, message_ts, thread_ts, sender_user_id,
			trigger_type, snippet, context, raw_text, permalink, status, priority, ai_reason, waiting_user_ids, item_class, mentions, mentions_earlier, unlisted_messages, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			it.ChannelID, it.MessageTS, it.ThreadTS, it.SenderUserID,
			it.TriggerType, it.Snippet, it.Context, it.RawText, it.Permalink, it.Status, it.Priority, it.AIReason, it.WaitingUserIDs, it.ItemClass, it.Mentions, it.MentionsEarlier, it.UnlistedMessages, now, now,
		)
		if err != nil {
			return fmt.Errorf("inserting inbox item: %w", err)
		}
		if id, err = res.LastInsertId(); err != nil {
			return fmt.Errorf("inserting inbox item: %w", err)
		}
		return applyInboxRules(tx, id)
	})
	if err != nil {
		return 0, err
	}
	return id, nil
}

// FindPendingInboxByThread returns the ID of an existing pending inbox item
// for the same thread (channel_id + thread_ts). For non-threaded messages
// (threadTS=""), finds the channel-level inbox item. Returns 0, nil if there
// is none; any other read error is returned — read as "none" it would mint a
// duplicate item and hide the failure from the INBOX-09 watermark gate.
func (db *DB) FindPendingInboxByThread(channelID, threadTS string) (int, error) {
	var id int
	err := db.QueryRow(`SELECT id FROM inbox_items
		WHERE channel_id = ? AND thread_ts = ? AND status = 'pending'
		ORDER BY created_at DESC LIMIT 1`,
		channelID, threadTS).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("finding pending inbox item for %s/%q: %w", channelID, threadTS, err)
	}
	return id, nil
}

// UpdateInboxItemSnippet updates the snippet, context, raw_text, sender,
// message_ts and permalink of an existing inbox item (the detector's
// thread-fold path), marks it unread and stamps mentioned_at, so a reply
// folded into an older thread item reaches Catch-Up's window (#586).
//
// group is every message of the group that is folded in (only SenderID and
// Trigger are read); nil stands for the one message given here. Their
// senders and kinds join the item's unlisted_messages, beside the ones it
// had, and the owner's Inbox rules decide the item again, all in one
// transaction.
func (db *DB) UpdateInboxItemSnippet(id int, messageTS, senderUserID, snippet, context, rawText, permalink string, group []InboxMention) error {
	return db.WithTx(func(tx *sql.Tx) error {
		before, err := scanRuleItem(tx.QueryRow(`SELECT `+ruleItemCols+` FROM inbox_items WHERE id = ?`, id))
		if errors.Is(err, sql.ErrNoRows) {
			return nil // no such item: nothing to update, as before
		}
		if err != nil {
			return fmt.Errorf("reading inbox item %d: %w", id, err)
		}
		add := mentionPairs(group)
		if len(group) == 0 {
			latest := before
			latest.sender = senderUserID
			add = []inboxrules.Message{latest.own()}
		}
		_, err = tx.Exec(`UPDATE inbox_items SET
			message_ts = ?, sender_user_id = ?, snippet = ?, context = ?, raw_text = ?, permalink = ?,
			unlisted_messages = ?,
			ai_reason = '', read_at = NULL,
			mentioned_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now'),
			updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
			WHERE id = ?`,
			messageTS, senderUserID, snippet, context, rawText, permalink,
			nextUnlisted(before, before.mentions, add), id)
		if err != nil {
			return fmt.Errorf("updating inbox item %d snippet: %w", id, err)
		}
		return applyInboxRules(tx, int64(id))
	})
}

// GetInboxItem returns a single inbox item by ID (int64 variant).
func (db *DB) GetInboxItem(id int64) (InboxItem, error) {
	row := db.QueryRow(`SELECT `+inboxItemColumns+` FROM inbox_items WHERE id=?`, id)
	it, err := scanInboxItem(row)
	if err != nil {
		return InboxItem{}, fmt.Errorf("getting inbox item %d: %w", id, err)
	}
	return *it, nil
}

// GetInboxItemByID returns a single inbox item by ID.
func (db *DB) GetInboxItemByID(id int) (*InboxItem, error) {
	row := db.QueryRow(`SELECT `+inboxSelectCols+` FROM inbox_items WHERE id = ?`, id)
	it, err := scanInboxItem(row)
	if err != nil {
		return nil, fmt.Errorf("getting inbox item %d: %w", id, err)
	}
	return it, nil
}

// GetInboxItemByMessage returns an inbox item by channel_id + message_ts.
func (db *DB) GetInboxItemByMessage(channelID, messageTS string) (*InboxItem, error) {
	row := db.QueryRow(`SELECT `+inboxSelectCols+` FROM inbox_items WHERE channel_id = ? AND message_ts = ?`,
		channelID, messageTS)
	it, err := scanInboxItem(row)
	if err != nil {
		return nil, fmt.Errorf("getting inbox item by message: %w", err)
	}
	return it, nil
}

// GetInboxItems returns inbox items matching the filter.
func (db *DB) GetInboxItems(f InboxFilter) ([]InboxItem, error) {
	query := `SELECT ` + inboxSelectCols + ` FROM inbox_items`
	var conditions []string
	var args []any

	if !f.IncludeResolved {
		conditions = append(conditions, "status NOT IN ('resolved', 'dismissed')")
	}
	if !f.IncludeArchived {
		conditions = append(conditions, "archived_at IS NULL")
	}
	if f.Status != "" {
		conditions = append(conditions, "status = ?")
		args = append(args, f.Status)
	}
	if f.Priority != "" {
		conditions = append(conditions, "priority = ?")
		args = append(args, f.Priority)
	}
	if f.TriggerType != "" {
		conditions = append(conditions, "trigger_type = ?")
		args = append(args, f.TriggerType)
	}
	if f.ChannelID != "" {
		conditions = append(conditions, "channel_id = ?")
		args = append(args, f.ChannelID)
	}

	if len(conditions) > 0 {
		query += " WHERE " + strings.Join(conditions, " AND ")
	}
	query += ` ORDER BY
		CASE priority WHEN 'high' THEN 0 WHEN 'medium' THEN 1 WHEN 'low' THEN 2 END,
		updated_at DESC`
	if f.Limit > 0 {
		query += fmt.Sprintf(" LIMIT %d", f.Limit)
	}

	rows, err := db.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("querying inbox items: %w", err)
	}
	defer rows.Close()

	var items []InboxItem
	for rows.Next() {
		it, err := scanInboxItem(rows)
		if err != nil {
			return nil, fmt.Errorf("scanning inbox item: %w", err)
		}
		items = append(items, *it)
	}
	return items, rows.Err()
}

// UpdateInboxItemStatus changes the status of an inbox item.
func (db *DB) UpdateInboxItemStatus(id int, newStatus string) error {
	_, err := db.Exec(`UPDATE inbox_items SET status = ?,
		updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
		WHERE id = ?`, newStatus, id)
	if err != nil {
		return fmt.Errorf("updating inbox item %d status: %w", id, err)
	}
	return nil
}

// UpdateInboxItemPriority changes the priority of an inbox item.
func (db *DB) UpdateInboxItemPriority(id int, priority string) error {
	_, err := db.Exec(`UPDATE inbox_items SET priority = ?,
		updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
		WHERE id = ?`, priority, id)
	if err != nil {
		return fmt.Errorf("updating inbox item %d priority: %w", id, err)
	}
	return nil
}

// ResolveInboxItem marks an inbox item as resolved with a reason.
func (db *DB) ResolveInboxItem(id int, reason string) error {
	return db.WithTx(func(tx *sql.Tx) error { return ResolveInboxItemTx(tx, id, reason) })
}

// DismissInboxItem marks an inbox item as dismissed.
func (db *DB) DismissInboxItem(id int) error {
	return db.WithTx(func(tx *sql.Tx) error { return DismissInboxItemTx(tx, id) })
}

// SnoozeInboxItem snoozes an inbox item until the given date.
func (db *DB) SnoozeInboxItem(id int, until string) error {
	return db.WithTx(func(tx *sql.Tx) error { return SnoozeInboxItemTx(tx, id, until) })
}

// UnsnoozeExpiredInboxItems moves snoozed inbox items past snooze_until back to pending.
func (db *DB) UnsnoozeExpiredInboxItems() (int, error) {
	today := time.Now().UTC().Format("2006-01-02")
	res, err := db.Exec(`UPDATE inbox_items SET status = 'pending', snooze_until = '',
		updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
		WHERE status = 'snoozed' AND snooze_until != '' AND snooze_until <= ?`, today)
	if err != nil {
		return 0, fmt.Errorf("unsnoozing inbox items: %w", err)
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// MarkInboxRead sets read_at=now for an inbox item.
func (db *DB) MarkInboxRead(id int) error {
	_, err := db.Exec(`UPDATE inbox_items SET read_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now') WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("marking inbox item %d read: %w", id, err)
	}
	return nil
}

// LinkInboxTarget sets the target_id for an inbox item.
func (db *DB) LinkInboxTarget(id int, targetID int) error {
	_, err := db.Exec(`UPDATE inbox_items SET target_id = ?,
		updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
		WHERE id = ?`, targetID, id)
	if err != nil {
		return fmt.Errorf("linking inbox item %d to target %d: %w", id, targetID, err)
	}
	return nil
}

// GetInboxCounts counts the pending items of the list `watchtower inbox`
// prints (GetInboxItems: any trigger, not archived), how many of those are
// unread, and the pending ones a rule folds, which are in neither (INBOX-10).
// It is wider than what waits in the Inbox (openAnyInboxClause): the header
// agrees with the rows under it.
func (db *DB) GetInboxCounts() (pending, unread, folded int, err error) {
	err = db.QueryRow(`SELECT
		COUNT(*) FILTER (WHERE rule_action != 'fold'),
		COUNT(*) FILTER (WHERE rule_action != 'fold' AND read_at IS NULL),
		COUNT(*) FILTER (WHERE rule_action = 'fold')
		FROM inbox_items WHERE status = 'pending' AND archived_at IS NULL`).Scan(&pending, &unread, &folded)
	return pending, unread, folded, err
}

// GetInboxItemsForBriefing returns pending inbox items for the daily
// briefing: none a rule folds, the raised ones first (quiet start D23, C28).
func (db *DB) GetInboxItemsForBriefing() ([]InboxItem, error) {
	rows, err := db.Query(`SELECT ` + inboxSelectCols + ` FROM inbox_items
		WHERE status = 'pending' AND archived_at IS NULL AND rule_action != 'fold'
		ORDER BY rule_action = 'top' DESC,
			CASE priority WHEN 'high' THEN 0 WHEN 'medium' THEN 1 WHEN 'low' THEN 2 END,
			MAX(created_at, mentioned_at) DESC
		LIMIT 20`)
	if err != nil {
		return nil, fmt.Errorf("querying inbox items for briefing: %w", err)
	}
	defer rows.Close()

	var items []InboxItem
	for rows.Next() {
		it, err := scanInboxItem(rows)
		if err != nil {
			return nil, fmt.Errorf("scanning inbox item for briefing: %w", err)
		}
		items = append(items, *it)
	}
	return items, rows.Err()
}

// DeduplicateThreadInboxItems merges duplicate pending inbox items for the same
// thread and trigger type. A mention and a DM landing in the same thread are
// distinct signals, not duplicates of each other, so trigger_type is part of
// the dedup key alongside channel_id/thread_ts.
// Keeps the most recently updated item and resolves the rest.
//
// Restricted to genuine threads (thread_ts <> ”) — non-threaded items all
// share thread_ts = ”, so grouping them by (channel_id, thread_ts,
// trigger_type) with no guard would collapse every unrelated plain-channel
// mention in a channel into a single surviving item (audit #112).
//
// It is one transaction: the item that stays takes over the messages of the
// ones it closes (their senders and kinds join its unlisted_messages) and the
// owner's Inbox rules decide it again, so a folded person's item cannot
// swallow somebody else's message.
func (db *DB) DeduplicateThreadInboxItems() (int, error) {
	closed := 0
	err := db.WithTx(func(tx *sql.Tx) error {
		var err error
		closed, err = deduplicateThreadInboxItemsTx(tx)
		return err
	})
	if err != nil {
		return 0, err
	}
	return closed, nil
}

// duplicateThreadItemsSQL reads every pending item of a thread and trigger
// that has more than one, the item that stays (the highest id) first in its
// group.
const duplicateThreadItemsSQL = `SELECT ` + ruleItemCols + ` FROM inbox_items
	WHERE status = 'pending' AND thread_ts <> ''
	  AND (channel_id, thread_ts, trigger_type) IN (
		SELECT channel_id, thread_ts, trigger_type FROM inbox_items
		WHERE status = 'pending' AND thread_ts <> ''
		GROUP BY channel_id, thread_ts, trigger_type HAVING COUNT(*) > 1)
	ORDER BY channel_id, thread_ts, trigger_type, id DESC`

func deduplicateThreadInboxItemsTx(tx *sql.Tx) (int, error) {
	pending, err := readRuleItems(context.Background(), tx, duplicateThreadItemsSQL)
	if err != nil {
		return 0, fmt.Errorf("deduplicating thread inbox items: %w", err)
	}
	type group struct {
		keeper ruleItem
		closed []any
		add    []inboxrules.Message
	}
	var groups []*group
	for _, it := range pending {
		last := len(groups) - 1
		if last < 0 || groups[last].keeper.channel != it.channel || groups[last].keeper.threadTS != it.threadTS || groups[last].keeper.trigger != it.trigger {
			groups = append(groups, &group{keeper: it})
			continue
		}
		groups[last].closed = append(groups[last].closed, it.id)
		groups[last].add = append(groups[last].add, itemMessages(it)...)
	}
	if len(groups) == 0 {
		return 0, nil
	}

	rules, _, err := loadInboxRules(context.Background(), tx)
	if err != nil {
		return 0, err
	}
	closed := 0
	for _, g := range groups {
		//nolint:gosec // G202: the IN list is only "?" placeholders; every id is a bound arg.
		if _, err := tx.Exec(`UPDATE inbox_items SET status = 'resolved', resolved_reason = 'Merged duplicate'
			WHERE id IN (?`+strings.Repeat(",?", len(g.closed)-1)+`)`, g.closed...); err != nil {
			return 0, fmt.Errorf("closing duplicates of inbox item %d: %w", g.keeper.id, err)
		}
		closed += len(g.closed)
		if unlisted := nextUnlisted(g.keeper, g.keeper.mentions, g.add); unlisted != g.keeper.unlisted {
			if _, err := tx.Exec(`UPDATE inbox_items SET unlisted_messages = ? WHERE id = ?`, unlisted, g.keeper.id); err != nil {
				return 0, fmt.Errorf("merging the messages of duplicates into inbox item %d: %w", g.keeper.id, err)
			}
		}
		if err := applyInboxRulesTo(tx, rules, g.keeper.id); err != nil {
			return 0, err
		}
	}
	return closed, nil
}

// MergeWaitingUserIDs adds new user IDs to the waiting_user_ids JSON array of an inbox item.
func (db *DB) MergeWaitingUserIDs(id int, newUserIDs []string) error {
	var existing string
	if err := db.QueryRow(`SELECT COALESCE(waiting_user_ids,'') FROM inbox_items WHERE id = ?`, id).Scan(&existing); err != nil {
		return fmt.Errorf("reading waiting_user_ids for item %d: %w", id, err)
	}

	// Parse existing IDs.
	seen := make(map[string]bool)
	var existingIDs []string
	if existing != "" {
		_ = json.Unmarshal([]byte(existing), &existingIDs)
	}
	for _, uid := range existingIDs {
		seen[uid] = true
	}

	// Merge new IDs.
	merged := existingIDs
	for _, uid := range newUserIDs {
		if !seen[uid] {
			merged = append(merged, uid)
			seen[uid] = true
		}
	}

	data, _ := json.Marshal(merged)
	_, err := db.Exec(`UPDATE inbox_items SET waiting_user_ids = ?,
		updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
		WHERE id = ?`, string(data), id)
	if err != nil {
		return fmt.Errorf("updating waiting_user_ids for item %d: %w", id, err)
	}
	return nil
}

// GetInboxLastProcessedTS returns the last processed timestamp for inbox
// detection. A workspace without its singleton row yet reads as 0 (never
// processed), like the memory watermark.
func (db *DB) GetInboxLastProcessedTS() (float64, error) {
	var ts float64
	err := db.QueryRow(`SELECT COALESCE(inbox_last_processed_ts, 0) FROM workspace LIMIT 1`).Scan(&ts)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("getting inbox last processed ts: %w", err)
	}
	return ts, nil
}

// SetInboxLastProcessedTS updates the last processed timestamp.
func (db *DB) SetInboxLastProcessedTS(ts float64) error {
	if err := ensureWorkspaceRow(db); err != nil {
		return fmt.Errorf("setting inbox last processed ts: %w", err)
	}
	_, err := db.Exec(`UPDATE workspace SET inbox_last_processed_ts = ?`, ts)
	if err != nil {
		return fmt.Errorf("setting inbox last processed ts: %w", err)
	}
	return nil
}

// FindPendingMentions finds messages that mention the current user where the user hasn't replied.
// accountID scopes the search to that account's own channels (m.channel_id LIKE '<accountID>:%')
// — by channel, not by author, since a channel belongs to exactly one account while a message's
// sender may be any member of it.
// Slack mentions appear in two forms: `<@USER>` (raw) and `<@USER|Display Name>` (resolved).
// The boundary character (`>` or `|`) prevents false matches on user IDs that share a prefix.
// currentUserID may be namespaced (e.g. "1:U123", per slack_accounts.current_user_id post
// migration 00048); the LIKE patterns are built from its raw form since messages.text carries
// Slack's markup untouched, while the m.user_id != ? bind keeps the namespaced form as-is
// because m.user_id is itself a namespaced column.
//
// sinceTS is the inbox watermark, compared with when the message was stored
// (sinceStored), so a message stored after the watermark passed its post time
// is still found (INBOX-09).
func (db *DB) FindPendingMentions(accountID int64, currentUserID string, sinceTS float64) ([]InboxCandidate, error) {
	return db.findPendingMentions(accountID, currentUserID, pendingMentionsStoredSQL, sinceTS)
}

// FindPendingMentionsPostedSince is FindPendingMentions over the messages
// posted after sinceTS (m.ts_unix) whenever they were stored: the
// `inbox backfill-mentions` window is a span of post time.
func (db *DB) FindPendingMentionsPostedSince(accountID int64, currentUserID string, sinceTS float64) ([]InboxCandidate, error) {
	return db.findPendingMentions(accountID, currentUserID, pendingMentionsPostedSQL, sinceTS)
}

// The expression a Slack detector compares its since bound with.
const (
	// sinceStored is when the row was first stored, the inbox watermark's
	// order: synced_at, or the post time for an unstamped row (0: stored
	// before migration 00190, or by a writer other than the Slack sync). It
	// is exactly idx_messages_synced_at's expression, so the index serves it.
	sinceStored = "(CASE WHEN m.synced_at = 0 THEN m.ts_unix ELSE m.synced_at END)"
	sincePosted = "m.ts_unix" // when Slack says it was posted
)

// The Slack detectors' queries. Each one reads only the rows past its since
// bound through an index range (idx_messages_synced_at, or idx_messages_ts_unix
// for the post-time variant), never the whole table: the result is ordered by
// "+m.ts_unix", which keeps the planner from walking idx_messages_ts_unix
// end to end just to skip the sort; a join to another table names
// messages first (CROSS JOIN) so the range drives it; and the reaction
// detector's "+m.user_id" and "+" GROUP BY terms keep it off
// idx_messages_user_id (every message the owner ever posted) and off the
// primary key (walked whole to skip the grouping sort).
// TestInboxDetectors_ReadARangeNotTheTable pins the plans.
const (
	pendingMentionsHead = `SELECT m.channel_id, m.ts, COALESCE(m.thread_ts, ''), m.user_id, m.text, m.permalink, m.ts_unix, m.synced_at
		FROM messages m
		WHERE (m.text LIKE ? OR m.text LIKE ?)
		AND m.channel_id LIKE ? || ':%'
		AND m.user_id != ?
		AND m.user_id != ''
		AND `
	pendingMentionsTail = ` > ?
		AND m.is_deleted = 0
		AND NOT EXISTS (
			SELECT 1 FROM inbox_items ii
			WHERE ii.channel_id = m.channel_id AND ii.message_ts = m.ts
		)
		AND ` + notListedInMentionsHead + `'mention'` + notListedInMentionsTail + `
		ORDER BY +m.ts_unix DESC`
	pendingMentionsStoredSQL = pendingMentionsHead + sinceStored + pendingMentionsTail
	pendingMentionsPostedSQL = pendingMentionsHead + sincePosted + pendingMentionsTail

	pendingDMsSQL = `SELECT m.channel_id, m.ts, COALESCE(m.thread_ts, ''), m.user_id, m.text, m.permalink, m.ts_unix, m.synced_at
		FROM messages m
		CROSS JOIN channels c ON c.id = m.channel_id
		WHERE c.type = 'dm'
		AND m.channel_id LIKE ? || ':%'
		AND m.user_id != ?
		AND m.user_id != ''
		AND ` + sinceStored + ` > ?
		AND m.is_deleted = 0
		AND NOT EXISTS (
			SELECT 1 FROM inbox_items ii
			WHERE ii.channel_id = m.channel_id AND ii.message_ts = m.ts
		)
		AND ` + notListedInMentionsHead + `'dm', 'mention'` + notListedInMentionsTail + `
		ORDER BY +m.ts_unix DESC`

	threadRepliesSQL = `SELECT m.channel_id, m.ts, COALESCE(m.thread_ts, ''), m.user_id, m.text, m.permalink, m.ts_unix, m.synced_at
		FROM messages m
		WHERE m.thread_ts != ''
		  AND m.thread_ts != m.ts
		  AND m.channel_id LIKE ? || ':%'
		  AND m.user_id != ?
		  AND m.user_id != ''
		  AND ` + sinceStored + ` > ?
		  AND m.is_deleted = 0
		  AND EXISTS (
		      SELECT 1 FROM messages participant
		      WHERE participant.channel_id = m.channel_id
		        AND participant.thread_ts = m.thread_ts
		        AND participant.user_id = ?
		        AND participant.ts != m.ts
		  )
		  AND NOT EXISTS (
		      SELECT 1 FROM inbox_items ii
		      WHERE ii.channel_id = m.channel_id AND ii.message_ts = m.ts
		  )
		  AND ` + notListedInMentionsHead + `'thread_reply'` + notListedInMentionsTail + `
		ORDER BY +m.ts_unix DESC`

	reactionRequestsSQL = `SELECT m.channel_id, m.ts, COALESCE(m.thread_ts, ''),
		   MIN(r.user_id) as reactor_id,
		   m.text, m.permalink, m.ts_unix, m.synced_at
		FROM messages m
		CROSS JOIN reactions r ON r.channel_id = m.channel_id AND r.message_ts = m.ts
		WHERE +m.user_id = ?
		  AND m.channel_id LIKE ? || ':%'
		  AND r.user_id != ?
		  AND r.emoji IN ('question', 'grey_question', 'eyes', 'bangbang', 'exclamation', 'heavy_exclamation_mark', 'warning', 'red_circle', 'rotating_light', 'sos')
		  AND ` + sinceStored + ` > ?
		  AND m.is_deleted = 0
		  AND NOT EXISTS (
		      SELECT 1 FROM inbox_items ii
		      WHERE ii.channel_id = m.channel_id AND ii.message_ts = m.ts
		  )
		  AND ` + notListedInMentionsHead + `'reaction'` + notListedInMentionsTail + `
		GROUP BY +m.channel_id, +m.ts
		ORDER BY +m.ts_unix DESC`
)

func (db *DB) findPendingMentions(accountID int64, currentUserID, query string, sinceTS float64) ([]InboxCandidate, error) {
	rows, err := db.Query(query, pendingMentionsArgs(accountID, currentUserID, sinceTS)...)
	if err != nil {
		return nil, fmt.Errorf("finding pending mentions: %w", err)
	}
	defer rows.Close()

	var candidates []InboxCandidate
	for rows.Next() {
		var c InboxCandidate
		if err := rows.Scan(&c.ChannelID, &c.MessageTS, &c.ThreadTS, &c.SenderUserID, &c.Text, &c.Permalink, &c.TSUnix, &c.SyncedAt); err != nil {
			return nil, fmt.Errorf("scanning mention candidate: %w", err)
		}
		c.TriggerType = "mention"
		candidates = append(candidates, c)
	}
	return candidates, rows.Err()
}

// pendingMentionsArgs binds pendingMentionsStoredSQL/pendingMentionsPostedSQL.
func pendingMentionsArgs(accountID int64, currentUserID string, sinceTS float64) []any {
	strictPattern, pipePattern := watchtowerslack.MentionPatterns(currentUserID)
	return []any{strictPattern, pipePattern, strconv.FormatInt(accountID, 10), currentUserID, sinceTS}
}

// FindPendingDMs finds DM messages from others where the user hasn't replied after.
// accountID scopes the search to that account's own channels (m.channel_id LIKE '<accountID>:%')
// — by channel, not by author, since a DM channel belongs to exactly one account.
// sinceTS is the inbox watermark, compared with when the message was stored (sinceStored).
func (db *DB) FindPendingDMs(accountID int64, currentUserID string, sinceTS float64) ([]InboxCandidate, error) {
	prefix := strconv.FormatInt(accountID, 10)
	rows, err := db.Query(pendingDMsSQL,
		prefix, currentUserID, sinceTS)
	if err != nil {
		return nil, fmt.Errorf("finding pending DMs: %w", err)
	}
	defer rows.Close()

	var candidates []InboxCandidate
	for rows.Next() {
		var c InboxCandidate
		if err := rows.Scan(&c.ChannelID, &c.MessageTS, &c.ThreadTS, &c.SenderUserID, &c.Text, &c.Permalink, &c.TSUnix, &c.SyncedAt); err != nil {
			return nil, fmt.Errorf("scanning DM candidate: %w", err)
		}
		c.TriggerType = "dm"
		candidates = append(candidates, c)
	}
	return candidates, rows.Err()
}

// FindThreadRepliesToUser finds messages in threads where currentUserID participated
// (posted the root message OR any reply), but the reply is from someone else.
// accountID scopes the search to that account's own channels (m.channel_id LIKE '<accountID>:%')
// — by channel, not by author, since a channel belongs to exactly one account.
// sinceTS is the inbox watermark, compared with when the message was stored (sinceStored).
func (db *DB) FindThreadRepliesToUser(accountID int64, currentUserID string, sinceTS float64) ([]InboxCandidate, error) {
	prefix := strconv.FormatInt(accountID, 10)
	rows, err := db.Query(threadRepliesSQL,
		prefix, currentUserID, sinceTS, currentUserID)
	if err != nil {
		return nil, fmt.Errorf("finding thread replies to user: %w", err)
	}
	defer rows.Close()

	var candidates []InboxCandidate
	for rows.Next() {
		var c InboxCandidate
		if err := rows.Scan(&c.ChannelID, &c.MessageTS, &c.ThreadTS, &c.SenderUserID, &c.Text, &c.Permalink, &c.TSUnix, &c.SyncedAt); err != nil {
			return nil, fmt.Errorf("scanning thread reply candidate: %w", err)
		}
		c.TriggerType = "thread_reply"
		candidates = append(candidates, c)
	}
	return candidates, rows.Err()
}

// FindReactionRequests finds messages posted by currentUserID where someone else added
// a question/attention reaction (question, eyes, exclamation, warning, etc.).
// accountID scopes the search to that account's own channels (m.channel_id LIKE '<accountID>:%')
// — by channel, not by author, since a channel belongs to exactly one account.
// sinceTS is the inbox watermark, compared with when the message was stored (sinceStored).
func (db *DB) FindReactionRequests(accountID int64, currentUserID string, sinceTS float64) ([]InboxCandidate, error) {
	prefix := strconv.FormatInt(accountID, 10)
	rows, err := db.Query(reactionRequestsSQL,
		currentUserID, prefix, currentUserID, sinceTS)
	if err != nil {
		return nil, fmt.Errorf("finding reaction requests: %w", err)
	}
	defer rows.Close()

	var candidates []InboxCandidate
	for rows.Next() {
		var c InboxCandidate
		if err := rows.Scan(&c.ChannelID, &c.MessageTS, &c.ThreadTS, &c.SenderUserID, &c.Text, &c.Permalink, &c.TSUnix, &c.SyncedAt); err != nil {
			return nil, fmt.Errorf("scanning reaction candidate: %w", err)
		}
		c.TriggerType = "reaction"
		candidates = append(candidates, c)
	}
	return candidates, rows.Err()
}

// CheckUserReplied checks whether the current user has acted on a message:
// replied in the thread/channel OR reacted with any emoji.
// For threaded messages, checks if user posted in the thread after message_ts.
// For non-threaded messages, checks if user posted in the channel after message_ts.
func (db *DB) CheckUserReplied(currentUserID, channelID, messageTS, threadTS string) (bool, error) {
	// Check 1: user reacted to the message (any emoji = "I saw and acknowledged").
	var reactionCount int
	err := db.QueryRow(`SELECT COUNT(*) FROM reactions
		WHERE channel_id = ? AND message_ts = ? AND user_id = ?`,
		channelID, messageTS, currentUserID).Scan(&reactionCount)
	if err != nil {
		return false, fmt.Errorf("checking reaction: %w", err)
	}
	if reactionCount > 0 {
		return true, nil
	}

	// Check 2: user replied in the thread or channel.
	var count int
	if threadTS != "" {
		err = db.QueryRow(`SELECT COUNT(*) FROM messages
			WHERE channel_id = ? AND thread_ts = ? AND user_id = ? AND ts > ?`,
			channelID, threadTS, currentUserID, messageTS).Scan(&count)
		if err != nil {
			return false, fmt.Errorf("checking thread reply: %w", err)
		}
	} else {
		// Check for any reply in the channel after the message: either a top-level
		// message or a thread reply to the original message (common in DMs).
		err = db.QueryRow(`SELECT COUNT(*) FROM messages
			WHERE channel_id = ? AND user_id = ? AND ts > ?
			AND (thread_ts IS NULL OR thread_ts = '' OR thread_ts = ?)`,
			channelID, currentUserID, messageTS, messageTS).Scan(&count)
		if err != nil {
			return false, fmt.Errorf("checking channel reply: %w", err)
		}
	}
	return count > 0, nil
}

// CheckUserRepliedBefore checks whether the current user posted in the thread/channel
// BEFORE the given messageTS. This is used to detect closing signals where the user
// already replied and the other person is just acknowledging.
func (db *DB) CheckUserRepliedBefore(currentUserID, channelID, messageTS, threadTS string) (bool, error) {
	var count int
	if threadTS != "" {
		err := db.QueryRow(`SELECT COUNT(*) FROM messages
			WHERE channel_id = ? AND thread_ts = ? AND user_id = ? AND ts < ?`,
			channelID, threadTS, currentUserID, messageTS).Scan(&count)
		if err != nil {
			return false, fmt.Errorf("checking thread reply before: %w", err)
		}
	} else {
		err := db.QueryRow(`SELECT COUNT(*) FROM messages
			WHERE channel_id = ? AND user_id = ? AND ts < ? AND (thread_ts IS NULL OR thread_ts = '')`,
			channelID, currentUserID, messageTS).Scan(&count)
		if err != nil {
			return false, fmt.Errorf("checking channel reply before: %w", err)
		}
	}
	return count > 0, nil
}

// GetThreadContext returns recent messages in a thread for context.
func (db *DB) GetThreadContext(channelID, threadTS string, limit int) ([]struct {
	UserID string
	Text   string
}, error) {
	if limit <= 0 {
		limit = 10
	}
	rows, err := db.Query(`SELECT user_id, text FROM messages
		WHERE channel_id = ? AND (thread_ts = ? OR ts = ?)
		AND is_deleted = 0
		ORDER BY ts_unix DESC LIMIT ?`, channelID, threadTS, threadTS, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var msgs []struct {
		UserID string
		Text   string
	}
	for rows.Next() {
		var m struct {
			UserID string
			Text   string
		}
		if err := rows.Scan(&m.UserID, &m.Text); err != nil {
			return nil, err
		}
		msgs = append(msgs, m)
	}
	// Reverse to chronological order.
	for i, j := 0, len(msgs)-1; i < j; i, j = i+1, j-1 {
		msgs[i], msgs[j] = msgs[j], msgs[i]
	}
	return msgs, rows.Err()
}

// ArchiveExpiredAmbient archives ambient items older than threshold, marking reason='seen_expired'.
func (db *DB) ArchiveExpiredAmbient(threshold time.Duration) (int, error) {
	cutoff := time.Now().Add(-threshold).UTC().Format(time.RFC3339)
	now := time.Now().UTC().Format(time.RFC3339)
	res, err := db.Exec(`UPDATE inbox_items SET archived_at=?, archive_reason='seen_expired', updated_at=?
		WHERE item_class='ambient' AND archived_at IS NULL AND created_at < ?`,
		now, now, cutoff)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// ArchiveStaleActionable archives actionable items with status=pending older than threshold, marking reason='stale'.
func (db *DB) ArchiveStaleActionable(threshold time.Duration) (int, error) {
	cutoff := time.Now().Add(-threshold).UTC().Format(time.RFC3339)
	now := time.Now().UTC().Format(time.RFC3339)
	res, err := db.Exec(`UPDATE inbox_items SET archived_at=?, archive_reason='stale', updated_at=?
		WHERE item_class='actionable' AND archived_at IS NULL AND status='pending' AND updated_at < ?`,
		now, now, cutoff)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// ListActionableOpen returns actionable pending non-archived items newest first (up to 100).
func (db *DB) ListActionableOpen() ([]InboxItem, error) {
	rows, err := db.Query(`SELECT ` + inboxItemColumns + ` FROM inbox_items
		WHERE item_class='actionable' AND status='pending' AND archived_at IS NULL
		ORDER BY created_at DESC LIMIT 100`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanInboxItems(rows)
}

// ListInboxFeed returns non-archived, live items newest first.
func (db *DB) ListInboxFeed(limit, offset int) ([]InboxItem, error) {
	rows, err := db.Query(`SELECT `+inboxItemColumns+` FROM inbox_items
		WHERE archived_at IS NULL AND status NOT IN ('resolved','dismissed','snoozed')
		ORDER BY created_at DESC LIMIT ? OFFSET ?`, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanInboxItems(rows)
}

// GetChannelContextBefore returns recent messages in a channel before a given timestamp.
func (db *DB) GetChannelContextBefore(channelID string, beforeTS string, limit int) ([]struct {
	UserID string
	Text   string
}, error) {
	if limit <= 0 {
		limit = 5
	}
	rows, err := db.Query(`SELECT user_id, text FROM messages
		WHERE channel_id = ? AND ts < ?
		AND (thread_ts IS NULL OR thread_ts = '' OR thread_ts = ts)
		AND is_deleted = 0
		ORDER BY ts_unix DESC LIMIT ?`, channelID, beforeTS, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var msgs []struct {
		UserID string
		Text   string
	}
	for rows.Next() {
		var m struct {
			UserID string
			Text   string
		}
		if err := rows.Scan(&m.UserID, &m.Text); err != nil {
			return nil, err
		}
		msgs = append(msgs, m)
	}
	// Reverse to chronological order.
	for i, j := 0, len(msgs)-1; i < j; i, j = i+1, j-1 {
		msgs[i], msgs[j] = msgs[j], msgs[i]
	}
	return msgs, rows.Err()
}
