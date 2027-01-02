package db

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"

	"watchtower/internal/inboxrules"
)

// The owner's Inbox rules and what they decide for each item (spec
// 2026-12-27-quiet-start-design.md §1.1–1.3). inbox_rules and inbox_setup
// are written only by SaveInboxSetup (and the wipe of an account's data);
// inbox_items.rule_action and rule_key are written by every writer that
// adds a message to an item, in the transaction of its own write
// (applyInboxRules), and for every open item at once by a re-match
// (RematchOpenInboxItemsTx). Matching itself is internal/inboxrules.

// InboxSetup is the one row of inbox_setup.
type InboxSetup struct {
	// State is new, rules or skipped; Words is what the owner wrote.
	State, Words string
	// Revision is the compare-and-set counter a save carries back.
	// FreshStartAt is the moment of the fresh start in Unix seconds, 0 for
	// never.
	Revision, FreshStartAt int64
	// FreshStart is none, pending or done; FreshStartError says why the last
	// try failed.
	FreshStart, FreshStartError string
}

// inboxSetupStates are the values inbox_setup.state takes.
var inboxSetupStates = []string{"new", "rules", "skipped"}

// inboxRuleQuerier is what a read of the rules needs of a *DB or a *sql.Tx.
type inboxRuleQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// InboxSetup reads the setup row and the rules, in the order of their
// position, in one read-only transaction. A database whose setup row is
// missing reads as state new, revision 0.
//
// A rule one of whose lists is not a JSON array of strings comes back with
// all four lists empty: inboxrules.Match never matches such a rule, so an
// unreadable list is never taken for an empty one, which would mean "any".
func (db *DB) InboxSetup(ctx context.Context) (InboxSetup, []inboxrules.Rule, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return InboxSetup{}, nil, fmt.Errorf("reading the inbox setup: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	setup, err := inboxSetupTx(ctx, tx)
	if err != nil {
		return InboxSetup{}, nil, err
	}
	rules, _, err := loadInboxRules(ctx, tx)
	if err != nil {
		return InboxSetup{}, nil, err
	}
	return setup, rules, nil
}

func inboxSetupTx(ctx context.Context, q inboxRuleQuerier) (InboxSetup, error) {
	s := InboxSetup{State: "new", FreshStart: "none"}
	err := q.QueryRowContext(ctx, `SELECT state, words, revision, fresh_start, fresh_start_at, fresh_start_error
		FROM inbox_setup WHERE id = 1`).Scan(&s.State, &s.Words, &s.Revision, &s.FreshStart, &s.FreshStartAt, &s.FreshStartError)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return InboxSetup{}, fmt.Errorf("reading the inbox setup: %w", err)
	}
	return s, nil
}

// loadInboxRules reads every rule, ordered by position. unreadable counts
// the rules that came back with no list because one of theirs is not a JSON
// array of strings.
func loadInboxRules(ctx context.Context, q inboxRuleQuerier) (rules []inboxrules.Rule, unreadable int, err error) {
	rows, err := q.QueryContext(ctx, `SELECT rule_key, action, senders, channels, projects, kinds, label, origin, position
		FROM inbox_rules ORDER BY position, created_at, rule_key`)
	if err != nil {
		return nil, 0, fmt.Errorf("reading the inbox rules: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var r inboxrules.Rule
		var lists [4]string
		if err := rows.Scan(&r.Key, &r.Action, &lists[0], &lists[1], &lists[2], &lists[3], &r.Label, &r.Origin, &r.Position); err != nil {
			return nil, 0, fmt.Errorf("scanning an inbox rule: %w", err)
		}
		var parsed [4][]string
		ok := true
		for i, raw := range lists {
			if parsed[i], ok = parseRuleList(raw); !ok {
				break
			}
		}
		if ok {
			r.Senders, r.Channels, r.Projects, r.Kinds = parsed[0], parsed[1], parsed[2], parsed[3]
		} else {
			unreadable++
		}
		rules = append(rules, r)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("reading the inbox rules: %w", err)
	}
	return rules, unreadable, nil
}

// parseRuleList reads one list of a rule; ok is false for anything that is
// not a JSON array of strings (null included).
func parseRuleList(raw string) (list []string, ok bool) {
	if !strings.HasPrefix(strings.TrimSpace(raw), "[") {
		return nil, false
	}
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		return nil, false
	}
	return list, true
}

// SaveInboxSetup is SaveInboxSetupTx in a write transaction of its own.
func (db *DB) SaveInboxSetup(ctx context.Context, state, words string, revision int64, rules []inboxrules.Rule) (int64, error) {
	tx, err := db.BeginTx(ctx, nil) // BEGIN IMMEDIATE (_txlock=immediate)
	if err != nil {
		return 0, fmt.Errorf("saving the inbox setup: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	next, err := SaveInboxSetupTx(ctx, tx, state, words, revision, rules)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("saving the inbox setup: %w", err)
	}
	return next, nil
}

// SaveInboxSetupTx replaces the rules and writes state and words as one
// compare-and-set on inbox_setup.revision, then matches every open item
// again, all in the caller's write transaction, which the caller rolls back
// on an error. revision is the one the caller was shown; when it is not the
// stored one the save is refused with *ErrInboxRevisionConflict before
// anything is written. It returns the new revision.
//
// The order of rules is their order in the list: each is stored with its
// index as position. A rule with an empty Key gets a new random one; a rule
// that keeps its key keeps its created_at. inboxrules.Validate refuses the
// list before anything is written, with one exception: a rule sent with the
// key of a stored rule that cannot be read, and with no list, keeps its row
// as it is stored, only its position follows the list (spec C25).
func SaveInboxSetupTx(ctx context.Context, tx *sql.Tx, state, words string, revision int64, rules []inboxrules.Rule) (int64, error) {
	if !slices.Contains(inboxSetupStates, state) {
		return 0, fmt.Errorf("saving the inbox setup: unknown state %q", state)
	}
	if err := checkInboxRevisionTx(ctx, tx, revision); err != nil {
		return 0, err
	}
	unreadable, err := unreadableInboxRulesTx(ctx, tx)
	if err != nil {
		return 0, err
	}
	stored, err := inboxRuleRows(rules, unreadable)
	if err != nil {
		return 0, fmt.Errorf("saving the inbox setup: %w", err)
	}
	if err := replaceInboxRulesTx(ctx, tx, stored); err != nil {
		return 0, err
	}
	next, err := writeInboxSetupTx(ctx, tx, state, words)
	if err != nil {
		return 0, err
	}
	if _, err := RematchOpenInboxItemsTx(ctx, tx); err != nil {
		return 0, err
	}
	if err := fault("inbox_setup.save"); err != nil {
		return 0, err
	}
	return next, nil
}

// SkipInboxSetupTx is the owner's "Just show what waits for me": state
// skipped and words, by the same compare-and-set. The rules and what they
// decided stay as they are.
func SkipInboxSetupTx(ctx context.Context, tx *sql.Tx, words string, revision int64) (int64, error) {
	if err := checkInboxRevisionTx(ctx, tx, revision); err != nil {
		return 0, err
	}
	return writeInboxSetupTx(ctx, tx, "skipped", words)
}

// checkInboxRevisionTx refuses a revision that is not the stored one with
// *ErrInboxRevisionConflict.
func checkInboxRevisionTx(ctx context.Context, tx *sql.Tx, revision int64) error {
	now, err := inboxSetupTx(ctx, tx)
	if err != nil {
		return err
	}
	if now.Revision != revision {
		return &ErrInboxRevisionConflict{Now: now.Revision, Given: revision}
	}
	return nil
}

// unreadableInboxRulesTx is the keys of the stored rules that read with no
// list at all: one of theirs is not a JSON array of strings.
func unreadableInboxRulesTx(ctx context.Context, tx *sql.Tx) (map[string]bool, error) {
	rules, _, err := loadInboxRules(ctx, tx)
	if err != nil {
		return nil, err
	}
	keys := map[string]bool{}
	for _, r := range rules {
		if r.NamesNothing() {
			keys[r.Key] = true
		}
	}
	return keys, nil
}

// inboxRuleRow is one rule as inbox_rules stores it.
type inboxRuleRow struct {
	// kept: the stored row cannot be read and stays as it is; only its
	// position is written.
	kept bool

	key, action, label, origin         string
	senders, channels, projects, kinds string
}

// inboxRuleRows turns rules into rows, refusing what the table's CHECKs or
// its primary key would refuse part-way through the write. unreadable is the
// keys of the stored rules a save keeps when they come with no list.
func inboxRuleRows(rules []inboxrules.Rule, unreadable map[string]bool) ([]inboxRuleRow, error) {
	kept := func(r inboxrules.Rule) bool { return r.NamesNothing() && unreadable[r.Key] }
	check := rules
	if len(rules) <= inboxrules.MaxRules { // else the whole list is refused for its length
		check = slices.DeleteFunc(slices.Clone(rules), kept)
	}
	if err := inboxrules.Validate(check); err != nil {
		return nil, err
	}
	rows := make([]inboxRuleRow, 0, len(rules))
	seen := make(map[string]bool, len(rules))
	for i, r := range rules {
		if kept(r) {
			if seen[r.Key] {
				return nil, fmt.Errorf("rule %d: key %q is used twice", i+1, r.Key)
			}
			seen[r.Key] = true
			rows = append(rows, inboxRuleRow{key: r.Key, kept: true})
			continue
		}
		if r.Action != inboxrules.ActionTop && r.Action != inboxrules.ActionFold {
			return nil, fmt.Errorf("rule %d: unknown action %q", i+1, r.Action)
		}
		if r.Origin != "words" && r.Origin != "guess" {
			return nil, fmt.Errorf("rule %d: unknown origin %q", i+1, r.Origin)
		}
		key := r.Key
		if key == "" {
			var b [8]byte
			if _, err := rand.Read(b[:]); err != nil {
				return nil, fmt.Errorf("rule %d: making its key: %w", i+1, err)
			}
			key = hex.EncodeToString(b[:])
		}
		if seen[key] {
			return nil, fmt.Errorf("rule %d: key %q is used twice", i+1, key)
		}
		seen[key] = true
		rows = append(rows, inboxRuleRow{
			key: key, action: r.Action, label: r.Label, origin: r.Origin,
			senders: ruleListJSON(r.Senders), channels: ruleListJSON(r.Channels),
			projects: ruleListJSON(r.Projects), kinds: ruleListJSON(r.Kinds),
		})
	}
	return rows, nil
}

func ruleListJSON(list []string) string {
	if len(list) == 0 {
		return "[]"
	}
	data, _ := json.Marshal(list) // plain strings: cannot fail
	return string(data)
}

// replaceInboxRulesTx makes inbox_rules hold exactly rows, in their order.
func replaceInboxRulesTx(ctx context.Context, tx *sql.Tx, rows []inboxRuleRow) error {
	keep := make([]any, 0, len(rows))
	for _, r := range rows {
		keep = append(keep, r.key)
	}
	gone := `DELETE FROM inbox_rules`
	if len(keep) > 0 {
		//nolint:gosec // G202: the NOT IN list is only "?" placeholders; every key is a bound arg.
		gone += ` WHERE rule_key NOT IN (?` + strings.Repeat(",?", len(keep)-1) + `)`
	}
	if _, err := tx.ExecContext(ctx, gone, keep...); err != nil {
		return fmt.Errorf("removing inbox rules: %w", err)
	}
	if err := fault("inbox_setup.save"); err != nil {
		return err
	}
	for i, r := range rows {
		if r.kept {
			if _, err := tx.ExecContext(ctx, `UPDATE inbox_rules SET position = ? WHERE rule_key = ?`, i, r.key); err != nil {
				return fmt.Errorf("moving inbox rule %d: %w", i+1, err)
			}
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO inbox_rules (rule_key, action, senders, channels, projects, kinds, label, origin, position)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(rule_key) DO UPDATE SET action = excluded.action, senders = excluded.senders,
				channels = excluded.channels, projects = excluded.projects, kinds = excluded.kinds,
				label = excluded.label, origin = excluded.origin, position = excluded.position`,
			r.key, r.action, r.senders, r.channels, r.projects, r.kinds, r.label, r.origin, i); err != nil {
			return fmt.Errorf("writing inbox rule %d: %w", i+1, err)
		}
		if err := fault("inbox_setup.save"); err != nil {
			return err
		}
	}
	return nil
}

// writeInboxSetupTx stores state and words and moves the revision on by one.
func writeInboxSetupTx(ctx context.Context, tx *sql.Tx, state, words string) (int64, error) {
	var next int64
	err := tx.QueryRowContext(ctx, `INSERT INTO inbox_setup (id, state, words, revision) VALUES (1, ?, ?, 1)
		ON CONFLICT(id) DO UPDATE SET state = excluded.state, words = excluded.words,
			revision = inbox_setup.revision + 1, updated_at = strftime('%Y-%m-%dT%H:%M:%SZ','now')
		RETURNING revision`, state, words).Scan(&next)
	if err != nil {
		return 0, fmt.Errorf("writing the inbox setup: %w", err)
	}
	if err := fault("inbox_setup.save"); err != nil {
		return 0, err
	}
	return next, nil
}

// BumpInboxSetupRevisionTx moves inbox_setup.revision on by one without
// touching state or words, so a save computed from an older screen is
// refused (the wipe of an account's data). It returns the new revision.
func BumpInboxSetupRevisionTx(ctx context.Context, tx *sql.Tx) (int64, error) {
	var next int64
	err := tx.QueryRowContext(ctx, `INSERT INTO inbox_setup (id, revision) VALUES (1, 1)
		ON CONFLICT(id) DO UPDATE SET revision = inbox_setup.revision + 1,
			updated_at = strftime('%Y-%m-%dT%H:%M:%SZ','now')
		RETURNING revision`).Scan(&next)
	if err != nil {
		return 0, fmt.Errorf("moving the inbox setup revision on: %w", err)
	}
	return next, nil
}

// openInboxItemClause is what a re-match calls an open item (the plan's
// decision 3): pending or snoozed, and not archived. A snoozed item comes
// back later and must follow the rules of then.
const openInboxItemClause = `status IN ('pending', 'snoozed') AND archived_at IS NULL`

// rematchChunk caps the ids one UPDATE of a re-match names.
const rematchChunk = 500

// RematchOpenInboxItems matches every open item against the rules again in
// one transaction and writes rule_action and rule_key of the items whose
// result changed; changed is how many. Nothing else of a row is written: an
// item does not become unread or newer by it.
func (db *DB) RematchOpenInboxItems(ctx context.Context) (changed int, err error) {
	tx, err := db.BeginTx(ctx, nil) // BEGIN IMMEDIATE (_txlock=immediate)
	if err != nil {
		return 0, fmt.Errorf("matching the open inbox items again: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	changed, err = RematchOpenInboxItemsTx(ctx, tx)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("matching the open inbox items again: %w", err)
	}
	return changed, nil
}

// RematchOpenInboxItemsTx is RematchOpenInboxItems inside the caller's write
// transaction (the save of the rules, the wipe of an account's data). It
// reads the rules and the open items once, matches in memory and writes one
// UPDATE per distinct result and rematchChunk ids.
func RematchOpenInboxItemsTx(ctx context.Context, tx *sql.Tx) (changed int, err error) {
	rules, unreadable, err := loadInboxRules(ctx, tx)
	if err != nil {
		return 0, err
	}
	if unreadable > 0 {
		log.Printf("inbox: %d rule(s) have a list that cannot be read and match nothing", unreadable)
	}
	if len(rules) == 0 {
		res, err := tx.ExecContext(ctx, `UPDATE inbox_items SET rule_action = '', rule_key = ''
			WHERE `+openInboxItemClause+` AND (rule_action <> '' OR rule_key <> '')`)
		if err != nil {
			return 0, fmt.Errorf("clearing the rule results of the open inbox items: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return 0, fmt.Errorf("clearing the rule results of the open inbox items: %w", err)
		}
		return int(n), nil
	}

	open, err := readRuleItems(ctx, tx, rematchItemsSQL)
	if err != nil {
		return 0, fmt.Errorf("reading the open inbox items: %w", err)
	}
	type result struct{ action, key string }
	byResult := map[result][]any{}
	for _, it := range open {
		action, key := inboxrules.Match(rules, it.item())
		if action != it.action || key != it.key {
			byResult[result{action, key}] = append(byResult[result{action, key}], it.id)
		}
	}

	for res, ids := range byResult {
		for start := 0; start < len(ids); start += rematchChunk {
			chunk := ids[start:min(start+rematchChunk, len(ids))]
			args := append([]any{res.action, res.key}, chunk...)
			//nolint:gosec // G202: the IN list is only "?" placeholders; every id is a bound arg.
			if _, err := tx.ExecContext(ctx, `UPDATE inbox_items SET rule_action = ?, rule_key = ?
				WHERE id IN (?`+strings.Repeat(",?", len(chunk)-1)+`)`, args...); err != nil {
				return 0, fmt.Errorf("writing the rule results of %d inbox items: %w", len(chunk), err)
			}
			changed += len(chunk)
		}
	}
	return changed, nil
}

// rematchItemsSQL reads what matching needs of every open item. A row
// outside the feed's triggers is read only to clear a result it should not
// have.
var rematchItemsSQL = `SELECT ` + ruleItemCols + ` FROM inbox_items
	WHERE ` + openInboxItemClause + `
	  AND (trigger_type IN ('` + strings.Join(InboxFeedTriggers, "', '") + `') OR rule_action <> '' OR rule_key <> '')`

// readRuleItems runs a query that selects ruleItemCols.
func readRuleItems(ctx context.Context, tx *sql.Tx, query string, args ...any) ([]ruleItem, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []ruleItem
	for rows.Next() {
		it, err := scanRuleItem(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, it)
	}
	return items, rows.Err()
}

// applyInboxRules matches one item against the rules and writes its
// rule_action and rule_key when they differ, in the transaction of the
// writer that just changed the item. It never touches updated_at or
// read_at: updated_at is the clock of the 14-day archiving.
func applyInboxRules(tx *sql.Tx, itemID int64) error {
	rules, _, err := loadInboxRules(context.Background(), tx)
	if err != nil {
		return err
	}
	return applyInboxRulesTo(tx, rules, itemID)
}

// applyInboxRulesTo is applyInboxRules with rules the caller read in this
// transaction already.
func applyInboxRulesTo(tx *sql.Tx, rules []inboxrules.Rule, itemID int64) error {
	it, err := scanRuleItem(tx.QueryRow(`SELECT `+ruleItemCols+` FROM inbox_items WHERE id = ?`, itemID))
	if err != nil {
		return fmt.Errorf("reading inbox item %d for the rules: %w", itemID, err)
	}
	action, key := inboxrules.Match(rules, it.item())
	if action == it.action && key == it.key {
		return nil
	}
	if _, err := tx.Exec(`UPDATE inbox_items SET rule_action = ?, rule_key = ? WHERE id = ?`, action, key, itemID); err != nil {
		return fmt.Errorf("writing the rule result of inbox item %d: %w", itemID, err)
	}
	return nil
}

// ruleItemCols is what matching reads of an inbox_items row.
const ruleItemCols = `id, channel_id, thread_ts, sender_user_id, trigger_type,
	mentions, mentions_earlier, unlisted_messages, rule_action, rule_key`

// ruleItem is an inbox_items row as matching reads it.
type ruleItem struct {
	id                                 int64
	channel, threadTS, sender, trigger string
	mentions, unlisted                 string
	earlier                            int
	action, key                        string
}

func scanRuleItem(row interface{ Scan(...any) error }) (ruleItem, error) {
	var it ruleItem
	err := row.Scan(&it.id, &it.channel, &it.threadTS, &it.sender, &it.trigger,
		&it.mentions, &it.earlier, &it.unlisted, &it.action, &it.key)
	return it, err
}

// item is the row as inboxrules.Match takes it.
func (it ruleItem) item() inboxrules.Item {
	return inboxrules.Item{
		Trigger:  it.trigger,
		Channel:  it.channel,
		Direct:   it.direct(),
		Project:  it.project(),
		Messages: itemMessages(it),
	}
}

// project is "jira:<issue key>" or "linear:<issue key>" (the issue key is
// the channel of a ticket's item), "" for anything else.
func (it ruleItem) project() string {
	for _, source := range []string{"jira", "linear"} {
		if strings.HasPrefix(it.trigger, source+"_") {
			return source + ":" + it.channel
		}
	}
	return ""
}

// direct says whether the row is of a Slack direct message channel: Slack
// starts the id of one with "D". A group direct message is a channel of
// several people and is not one.
func (it ruleItem) direct() bool {
	if !it.slack() {
		return false
	}
	_, raw, ok := strings.Cut(it.channel, ":")
	return ok && strings.HasPrefix(raw, "D")
}

// slack says whether the row is of a Slack message.
func (it ruleItem) slack() bool {
	switch it.trigger {
	case "mention", "dm", "thread_reply", "reaction":
		return true
	}
	return false
}

// slackThread says whether the row is a Slack thread item: it shows only the
// thread's last message, so its other messages are known only from
// unlisted_messages.
func (it ruleItem) slackThread() bool {
	return it.threadTS != "" && it.slack()
}

// own is the message the row itself shows. A ticket carries its issue key in
// sender_user_id, which is no person.
func (it ruleItem) own() inboxrules.Message {
	m := inboxrules.Message{Sender: it.sender, Kind: inboxrules.KindOf(it.trigger)}
	if it.project() != "" {
		m.Sender = ""
	}
	return m
}

// messageParts is what an item's two lists say about its messages.
type messageParts struct {
	// counted are the messages of mentions that matching counts: not the
	// deleted ones (an empty text), unless nothing else is known.
	counted []inboxrules.Message
	// listed is the pair of every entry of mentions, deleted or not.
	listed []inboxrules.Message
	// stored are the pairs of unlisted_messages.
	stored []inboxrules.Message
	// own: the row's own sender and trigger count too. unknown: so does the
	// empty pair, for messages nobody knows any more.
	own, unknown bool
	// allDeleted: counted holds only deleted messages, because nothing else
	// is known.
	allDeleted bool
}

// messageParts reads the row's mentions and unlisted_messages.
//
// The empty pair is added when unlisted_messages is empty (written before the
// column existed) and the item is a Slack thread or has dropped messages
// (mentions_earlier > 0), when unlisted_messages is not valid JSON, and when
// mentions is not valid JSON. The row's own message is added in the first
// and the third case, for a thread in the second, and whenever the two lists
// name nobody.
func (it ruleItem) messageParts() messageParts {
	var p messageParts
	mentions, mentionsOK := ParseInboxMentions(it.mentions)
	old := it.unlisted == ""
	unlistedOK := true
	if !old {
		if err := json.Unmarshal([]byte(it.unlisted), &p.stored); err != nil || !strings.HasPrefix(strings.TrimSpace(it.unlisted), "[") {
			p.stored, unlistedOK = nil, false
		}
	}
	for _, m := range mentions {
		pair := mentionPair(m)
		p.listed = append(p.listed, pair)
		if m.Text != "" {
			p.counted = append(p.counted, pair)
		}
	}
	if len(p.counted) == 0 && len(p.stored) == 0 {
		p.counted = p.listed // every message is deleted: the item matches as before
		p.allDeleted = len(p.listed) > 0
	}
	incomplete := old && (it.slackThread() || it.earlier > 0)
	p.unknown = incomplete || !unlistedOK || !mentionsOK
	p.own = incomplete || !mentionsOK || (!unlistedOK && it.slackThread()) ||
		(len(p.counted) == 0 && len(p.stored) == 0)
	return p
}

// itemMessages gives an item its messages for matching, each pair once: the
// entries of mentions that count, the pairs of unlisted_messages, and the
// row's own message and the empty pair where messageParts says so. Every
// writer that adds a message to an item starts from this.
func itemMessages(it ruleItem) []inboxrules.Message {
	p := it.messageParts()
	msgs := slices.Concat(p.counted, p.stored)
	if p.own {
		msgs = append(msgs, it.own())
	}
	if p.unknown {
		msgs = append(msgs, inboxrules.Message{})
	}
	return uniqueMessages(msgs)
}

// nextUnlisted is unlisted_messages after a write that leaves the row with
// mentions newMentions and adds the messages add, none of which mentions
// lists: the pairs stored before, what itemMessages gave that newMentions
// does not list, and add. So the empty pair and every known sender stay.
func nextUnlisted(it ruleItem, newMentions string, add []inboxrules.Message) string {
	var listed []inboxrules.Message
	if list, ok := ParseInboxMentions(newMentions); ok {
		for _, m := range list {
			listed = append(listed, mentionPair(m))
		}
	}
	p := it.messageParts()
	keep := slices.Clone(p.stored)
	for _, m := range itemMessages(it) {
		// A deleted message that falls off the list is forgotten: it counted
		// only while nothing else was known.
		if !slices.Contains(listed, m) && (!p.allDeleted || !slices.Contains(p.counted, m)) {
			keep = append(keep, m)
		}
	}
	return packMessages(append(keep, add...))
}

func mentionPair(m InboxMention) inboxrules.Message {
	return inboxrules.Message{Sender: m.SenderID, Kind: inboxrules.KindOf(m.Trigger)}
}

// mentionPairs is one pair per entry of list.
func mentionPairs(list []InboxMention) []inboxrules.Message {
	out := make([]inboxrules.Message, 0, len(list))
	for _, m := range list {
		out = append(out, mentionPair(m))
	}
	return out
}

func uniqueMessages(msgs []inboxrules.Message) []inboxrules.Message {
	out := make([]inboxrules.Message, 0, len(msgs))
	for _, m := range msgs {
		if !slices.Contains(out, m) {
			out = append(out, m)
		}
	}
	return out
}

// packMessages is the JSON of unlisted_messages: each pair once, "[]" for
// none.
func packMessages(msgs []inboxrules.Message) string {
	data, _ := json.Marshal(uniqueMessages(msgs)) // plain strings: cannot fail
	return string(data)
}

// PackUnlistedMessages is the unlisted_messages value for the messages list
// names: the sender and kind of each, once. A detector passes a thread
// group's every message, or the messages PackInboxMentions dropped from a
// channel item's list.
func PackUnlistedMessages(list []InboxMention) string {
	return packMessages(mentionPairs(list))
}
