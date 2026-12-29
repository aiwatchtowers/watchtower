package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"watchtower/internal/inboxrules"
)

// Channel-level inbox items (board #586): Slack messages outside threads in
// one channel fold into one item whose inbox_items.mentions lists them.
const (
	// InboxMentionsKeep is how many of the newest messages the list keeps;
	// older ones are only counted in mentions_earlier.
	InboxMentionsKeep = 20
	// InboxMentionTextRunes is the one truncation length of an entry's text.
	InboxMentionTextRunes = 300
)

// notListedInMentions is the detectors' second dedupe clause (alias m =
// messages): a message already listed in an inbox item's mentions for its
// channel — pending, resolved or dismissed — is not news, and neither is one
// at or before the oldest kept entry of a list that has dropped older ones
// (it was counted in mentions_earlier), unless the item is still pending and
// its unlisted_messages name nobody with this sender and kind: such a message
// was stored late and never reached the item, and the owner's Inbox rules must
// see its sender (AppendInboxMentions). Only items written at or after the
// message was posted (less an hour of clock slack) can list it, which keeps
// the JSON scan to the recent items of the channel. A malformed list reads as
// empty instead of failing the detector.
//
// The query puts the kinds that count as its own, quoted SQL strings, between
// the two halves: a direct message that also @mentions the owner is found as
// both and was counted as a mention, so for a direct message both kinds do. A reaction's sender is not m.user_id, so an old reaction always
// passes here and AppendInboxMentions decides.
const (
	notListedInMentionsHead = `NOT EXISTS (
			SELECT 1 FROM inbox_items il
			WHERE il.channel_id = m.channel_id AND il.mentions <> '[]'
			  AND MAX(il.created_at, il.mentioned_at) >= strftime('%Y-%m-%dT%H:%M:%SZ', m.ts_unix - 3600, 'unixepoch')
			  AND (
			    (il.mentions_earlier > 0 AND m.ts_unix <= CAST(json_extract(
			        CASE WHEN json_valid(il.mentions) THEN il.mentions ELSE '[]' END, '$[0].ts') AS REAL)
			      AND NOT (il.status = 'pending' AND json_valid(il.unlisted_messages) AND NOT EXISTS (
			        SELECT 1 FROM json_each(CASE WHEN json_valid(il.unlisted_messages) THEN il.unlisted_messages ELSE '[]' END) u
			        WHERE json_extract(il.unlisted_messages, u.fullkey || '.sender') = m.user_id
			          AND json_extract(il.unlisted_messages, u.fullkey || '.kind') IN (`
	notListedInMentionsTail = `))))
			    OR EXISTS (
			      SELECT 1 FROM json_each(CASE WHEN json_valid(il.mentions) THEN il.mentions ELSE '[]' END) je
			      WHERE json_extract(je.value, '$.ts') = m.ts)
			  )
		)`
)

// InboxMention is one message folded into a channel-level Slack inbox item.
type InboxMention struct {
	TS        string `json:"ts"`
	SenderID  string `json:"sender"`
	Trigger   string `json:"trigger"` // the candidate's trigger_type: mention, dm, reaction
	Text      string `json:"text"`
	Permalink string `json:"permalink,omitempty"`
}

// PackInboxMentions dedupes list by ts (first wins), orders it oldest first,
// truncates every text to InboxMentionTextRunes and keeps the
// InboxMentionsKeep newest. It returns the JSON for inbox_items.mentions, how
// many entries fell off, and those entries, oldest first: their senders and
// kinds go into unlisted_messages (PackUnlistedMessages), so rule matching
// still counts them.
func PackInboxMentions(list []InboxMention) (packed string, dropped int, fell []InboxMention) {
	seen := make(map[string]bool, len(list))
	out := make([]InboxMention, 0, len(list))
	for _, m := range list {
		if seen[m.TS] {
			continue
		}
		seen[m.TS] = true
		m.Text = truncateMentionText(m.Text)
		out = append(out, m)
	}
	sort.SliceStable(out, func(i, j int) bool { return slackTSLess(out[i].TS, out[j].TS) })
	if len(out) > InboxMentionsKeep {
		dropped = len(out) - InboxMentionsKeep
		fell, out = out[:dropped:dropped], out[dropped:]
	}
	data, _ := json.Marshal(out) // plain strings: cannot fail
	return string(data), dropped, fell
}

// ParseInboxMentions decodes inbox_items.mentions; ok is false for a
// malformed value.
func ParseInboxMentions(raw string) (list []InboxMention, ok bool) {
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		return nil, false
	}
	return list, true
}

// InboxMentionCountLabel is the item's count wording, shared with the Desktop
// (InboxItem.mentionCountTitle): "3 mentions" when every listed entry is a
// mention, otherwise "3 messages". The count includes the earlier ones.
func InboxMentionCountLabel(list []InboxMention, earlier int) string {
	word := "mentions"
	for _, m := range list {
		if m.Trigger != "mention" {
			word = "messages"
			break
		}
	}
	return fmt.Sprintf("%d %s", len(list)+earlier, word)
}

// InboxMentionSenderNames resolves the senders listed in the given mentions
// values in one query: namespaced id -> display name (else name). An
// unresolved or malformed entry is simply absent.
func (db *DB) InboxMentionSenderNames(raws ...string) (map[string]string, error) {
	return inboxMentionSenderNames(context.Background(), db, raws)
}

// InboxMentionSenderNamesTx is InboxMentionSenderNames inside the caller's
// transaction: the database has one connection, so a reader that holds it
// (internal/inboxfeed) would wait for itself on the other.
func InboxMentionSenderNamesTx(ctx context.Context, tx *sql.Tx, raws ...string) (map[string]string, error) {
	return inboxMentionSenderNames(ctx, tx, raws)
}

func inboxMentionSenderNames(ctx context.Context, q interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}, raws []string) (map[string]string, error) {
	seen := map[string]bool{}
	var ids []any
	for _, raw := range raws {
		list, _ := ParseInboxMentions(raw)
		for _, m := range list {
			if m.SenderID != "" && !seen[m.SenderID] {
				seen[m.SenderID] = true
				ids = append(ids, m.SenderID)
			}
		}
	}
	names := make(map[string]string, len(ids))
	if len(ids) == 0 {
		return names, nil
	}
	rows, err := q.QueryContext(ctx, `SELECT id, COALESCE(NULLIF(display_name, ''), NULLIF(real_name, ''), name)
		FROM users WHERE id IN (?`+strings.Repeat(",?", len(ids)-1)+`)`, ids...)
	if err != nil {
		return nil, fmt.Errorf("resolving mention senders: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, fmt.Errorf("scanning mention sender: %w", err)
		}
		if name != "" {
			names[id] = name
		}
	}
	return names, rows.Err()
}

// InboxMentionSenders is the "who" of an accumulated item, shared with the
// Desktop (InboxItem.mentionSendersLabel): its distinct senders oldest first,
// "Ann, Bob" when there are at most three and every one resolves to a name,
// else "N people".
func InboxMentionSenders(list []InboxMention, names map[string]string) string {
	var who []string
	seen := map[string]bool{}
	allNamed := true
	for _, m := range list {
		if seen[m.SenderID] {
			continue
		}
		seen[m.SenderID] = true
		if name := names[m.SenderID]; name != "" {
			who = append(who, name)
		} else {
			allNamed = false
		}
	}
	if len(seen) > 3 || !allNamed {
		return fmt.Sprintf("%d people", len(seen))
	}
	return strings.Join(who, ", ")
}

// InboxMentionLines renders an item's list for an AI prompt, oldest first:
// "(+N earlier)" when some fell off, then "<name>: <text>" per entry (the
// sender id when names has none, or withIDs to always add " (<id>)"). Nil
// when the item lists fewer than two messages.
func InboxMentionLines(raw string, earlier int, names map[string]string, withIDs bool) []string {
	list, ok := ParseInboxMentions(raw)
	if !ok || len(list)+earlier < 2 {
		return nil
	}
	lines := make([]string, 0, len(list)+1)
	if earlier > 0 {
		lines = append(lines, fmt.Sprintf("(+%d earlier)", earlier))
	}
	for _, m := range list {
		who := names[m.SenderID]
		switch {
		case who == "":
			who = m.SenderID
		case withIDs:
			who += " (" + m.SenderID + ")"
		}
		lines = append(lines, who+": "+strings.Join(strings.Fields(m.Text), " "))
	}
	return lines
}

// AppendInboxMentions folds newer messages into a pending channel-level item
// without losing the ones already there. A row written before the column
// existed — or one whose list is malformed (logged) — is seeded with its own
// message first; a ts already listed is skipped, and while older entries have
// fallen off, so is anything older than the oldest kept one (it was counted
// already) — but not when unlisted_messages names nobody with its sender and
// kind: that message was stored late and never counted, so it counts now, as
// one more entry that fell off. Only when the list actually grows does the row change: the list,
// mentions_earlier, mentioned_at = now, read_at cleared, and — when latest is
// newer than the row's own message — its message_ts/sender/snippet/context/
// raw_text/permalink. grew reports whether anything was written.
//
// In the same transaction the messages that fall off the list join
// unlisted_messages (nextUnlisted), so they still count for the owner's Inbox
// rules, and the rules decide the item again.
func (db *DB) AppendInboxMentions(id int, latest InboxItem, add []InboxMention) (grew bool, err error) {
	tx, err := db.Begin()
	if err != nil {
		return false, fmt.Errorf("appending mentions to inbox item %d: %w", id, err)
	}
	defer func() { _ = tx.Rollback() }()

	var raw, messageTS, sender, trigger, snippet, permalink string
	var earlier int
	if err := tx.QueryRow(`SELECT mentions, mentions_earlier, message_ts, sender_user_id, trigger_type, snippet, permalink
		FROM inbox_items WHERE id = ?`, id).Scan(&raw, &earlier, &messageTS, &sender, &trigger, &snippet, &permalink); err != nil {
		return false, fmt.Errorf("reading mentions of inbox item %d: %w", id, err)
	}
	before, err := scanRuleItem(tx.QueryRow(`SELECT `+ruleItemCols+` FROM inbox_items WHERE id = ?`, id))
	if err != nil {
		return false, fmt.Errorf("reading inbox item %d for the rules: %w", id, err)
	}
	list, ok := ParseInboxMentions(raw)
	if !ok {
		log.Printf("inbox: item %d has malformed mentions (%d bytes), reseeding from the row", id, len(raw))
		list, earlier = nil, 0
	}
	if len(list) == 0 {
		list = []InboxMention{{TS: messageTS, SenderID: sender, Trigger: trigger, Text: snippet, Permalink: permalink}}
	}
	seen := make(map[string]bool, len(list))
	for _, m := range list {
		seen[m.TS] = true
	}
	oldest := list[0].TS
	for _, m := range list[1:] {
		if slackTSLess(m.TS, oldest) {
			oldest = m.TS
		}
	}
	counted := func(m InboxMention) bool {
		stored, pair := before.messageParts().stored, mentionPair(m)
		if before.unlisted == "" || slices.Contains(stored, pair) {
			return true
		}
		// A direct message that also @mentions the owner is found as both, and
		// was counted as a mention.
		return pair.Kind == "dm" && slices.Contains(stored, inboxrules.Message{Sender: pair.Sender, Kind: "mention"})
	}
	added := 0
	for _, m := range add {
		if seen[m.TS] || (earlier > 0 && slackTSLess(m.TS, oldest) && counted(m)) {
			continue
		}
		seen[m.TS] = true
		list = append(list, m)
		added++
	}
	if added == 0 {
		return false, nil
	}
	packed, dropped, fell := PackInboxMentions(list)
	// A dropped entry with no text is a deleted message: it does not count.
	var gone []inboxrules.Message
	for _, m := range fell {
		if m.Text != "" {
			gone = append(gone, mentionPair(m))
		}
	}
	unlisted := nextUnlisted(before, packed, gone)
	now := time.Now().UTC().Format("2006-01-02T15:04:05Z")

	if slackTSLess(messageTS, latest.MessageTS) {
		_, err = tx.Exec(`UPDATE inbox_items SET mentions = ?, mentions_earlier = ?, unlisted_messages = ?, mentioned_at = ?,
			message_ts = ?, sender_user_id = ?, snippet = ?, context = ?, raw_text = ?, permalink = ?,
			ai_reason = '', read_at = NULL, updated_at = ?
			WHERE id = ?`,
			packed, earlier+dropped, unlisted, now, latest.MessageTS, latest.SenderUserID, latest.Snippet,
			latest.Context, latest.RawText, latest.Permalink, now, id)
	} else {
		_, err = tx.Exec(`UPDATE inbox_items SET mentions = ?, mentions_earlier = ?, unlisted_messages = ?, mentioned_at = ?,
			read_at = NULL, updated_at = ?
			WHERE id = ?`, packed, earlier+dropped, unlisted, now, now, id)
	}
	if err != nil {
		return false, fmt.Errorf("updating mentions of inbox item %d: %w", id, err)
	}
	if err := applyInboxRules(tx, int64(id)); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("committing mentions of inbox item %d: %w", id, err)
	}
	return true, nil
}

func truncateMentionText(s string) string {
	if utf8.RuneCountInString(s) <= InboxMentionTextRunes {
		return s
	}
	r := []rune(s)
	return string(r[:InboxMentionTextRunes]) + "…"
}

// slackTSLess orders Slack message timestamps ("1700000000.000100")
// numerically; an unparsable ts sorts by its text.
func slackTSLess(a, b string) bool {
	fa, errA := strconv.ParseFloat(a, 64)
	fb, errB := strconv.ParseFloat(b, 64)
	if errA != nil || errB != nil {
		return a < b
	}
	return fa < fb
}
