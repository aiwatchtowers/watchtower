package db

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// InboxFeedTriggers are the triggers of an open message, the Go twin of the
// Desktop's HomeFeedQueries.feedTriggers.
var InboxFeedTriggers = []string{
	"mention", "dm", "thread_reply", "reaction",
	"jira_assigned", "jira_comment_mention", "linear_assigned", "linear_comment_mention",
	"email_received",
}

// openInboxClause is what waits on the owner, the Go twin of the Desktop's
// HomeFeedQueries.openMessageClause: the open items (openAnyInboxClause) no
// rule folds. One `?`: now (RFC 3339 UTC).
var openInboxClause = openAnyInboxClause + ` AND rule_action != 'fold'`

// foldedInboxClause is the open items a rule folds. One `?`: now.
var foldedInboxClause = openAnyInboxClause + ` AND rule_action = 'fold'`

// openAnyInboxClause is an open item whatever the rules say of it: pending
// actionable rows of the feed triggers that are not archived or snoozed past now, and whose Jira issue
// was not deleted at the source. One `?`: now (RFC 3339 UTC). The shared
// fixture internal/inbox/testdata/open_items.json pins that both agree.
var openAnyInboxClause = `status = 'pending' AND item_class = 'actionable' AND archived_at IS NULL
	AND trigger_type IN ('` + strings.Join(InboxFeedTriggers, "', '") + `')
	AND (snooze_until = '' OR snooze_until <= ?)
	AND (substr(trigger_type, 1, 5) != 'jira_' OR EXISTS (
	  SELECT 1 FROM jira_issues j WHERE j.key = inbox_items.channel_id AND j.is_deleted = 0))`

// OpenInboxClause returns openInboxClause, for a reader that runs it inside
// its own transaction (internal/inboxfeed). Its one `?` is now.
func OpenInboxClause() string { return openInboxClause }

// OpenAnyInboxClause returns openAnyInboxClause: an item the rules fold is
// open too, so its row is drawn and can be acted on; it only does not wait
// (quiet start C20). Its one `?` is now.
func OpenAnyInboxClause() string { return openAnyInboxClause }

// OpenInboxOrder is the open items' one order: the raised ones first, then
// newest first by MAX(created_at, mentioned_at), then id. Every reader that
// caps the open items cuts by it, so a count never holds an item the list
// leaves out (Desktop twin: HomeFeedQueries.openMessageOrder).
const OpenInboxOrder = `rule_action = 'top' DESC, MAX(created_at, mentioned_at) DESC, id DESC`

// OpenInboxItem is one open attention item with what its row shows.
type OpenInboxItem struct {
	InboxItem
	// At is MAX(created_at, mentioned_at): when the item last got news.
	At string
	// SenderName is the sender's display, real or user name (its id when
	// the user row has none); "" when no user row matches.
	SenderName string
	// ChannelName is the channel's name; "" when no channel row matches.
	ChannelName string
	// RuleLabel is the label of the rule that decided RuleAction; "" with no
	// rule, or when the rule is gone. Only FoldedInboxItemsTx reads it.
	RuleLabel string
}

// OpenInboxItems returns at most limit open attention items (openInboxClause
// at now) in OpenInboxOrder — the
// order and rows of the Desktop's InboxQueries.fetchOpenMessages. A
// channel-folded item (INBOX-09) is one row.
func (db *DB) OpenInboxItems(ctx context.Context, now time.Time, limit int) ([]OpenInboxItem, error) {
	return openInboxItems(ctx, db, openInboxClause, OpenInboxOrder, now, limit)
}

// OpenInboxItemsTx is OpenInboxItems inside the caller's transaction (one
// snapshot with the rest of its read, internal/inboxfeed).
func OpenInboxItemsTx(ctx context.Context, tx *sql.Tx, now time.Time, limit int) ([]OpenInboxItem, error) {
	return openInboxItems(ctx, tx, openInboxClause, OpenInboxOrder, now, limit)
}

// FoldedInboxItemsTx returns at most limit open items a rule folds, newest
// first, each with its rule's label.
func FoldedInboxItemsTx(ctx context.Context, tx *sql.Tx, now time.Time, limit int) ([]OpenInboxItem, error) {
	return openInboxItems(ctx, tx, foldedInboxClause, `stamp DESC, id DESC`, now, limit)
}

// CountOpenInboxItemsTx counts the open items at now, uncapped: the ones
// that wait on the owner and the ones a rule folds.
func CountOpenInboxItemsTx(ctx context.Context, tx *sql.Tx, now time.Time) (waiting, folded int, err error) {
	err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FILTER (WHERE rule_action != 'fold'), COUNT(*) FILTER (WHERE rule_action = 'fold')
		FROM inbox_items WHERE `+openAnyInboxClause, now.UTC().Format("2006-01-02T15:04:05Z")).Scan(&waiting, &folded)
	if err != nil {
		return 0, 0, fmt.Errorf("counting open inbox items: %w", err)
	}
	return waiting, folded, nil
}

func openInboxItems(ctx context.Context, q interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}, clause, order string, now time.Time, limit int) ([]OpenInboxItem, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+inboxItemColumns+`, MAX(created_at, mentioned_at) AS stamp,
		COALESCE((SELECT COALESCE(NULLIF(u.display_name, ''), NULLIF(u.real_name, ''), NULLIF(u.name, ''), u.id)
			FROM users u WHERE u.id = inbox_items.sender_user_id), ''),
		COALESCE((SELECT c.name FROM channels c WHERE c.id = inbox_items.channel_id), ''),
		COALESCE((SELECT r.label FROM inbox_rules r WHERE r.rule_key = inbox_items.rule_key), '')
		FROM inbox_items
		WHERE `+clause+`
		ORDER BY `+order+`
		LIMIT ?`, now.UTC().Format("2006-01-02T15:04:05Z"), limit)
	if err != nil {
		return nil, fmt.Errorf("reading open inbox items: %w", err)
	}
	defer rows.Close()
	var out []OpenInboxItem
	for rows.Next() {
		var o OpenInboxItem
		it, err := scanInboxItem(extraScan{rows, []any{&o.At, &o.SenderName, &o.ChannelName, &o.RuleLabel}})
		if err != nil {
			return nil, fmt.Errorf("scanning an open inbox item: %w", err)
		}
		o.InboxItem = *it
		out = append(out, o)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading open inbox items: %w", err)
	}
	return out, nil
}

// extraScan scans the standard inbox columns, then extra.
type extraScan struct {
	row   interface{ Scan(...any) error }
	extra []any
}

func (e extraScan) Scan(dest ...any) error { return e.row.Scan(append(dest, e.extra...)...) }
