package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"watchtower/internal/inboxrules"
)

// The Inbox rules when an account's data is wiped (spec
// 2026-12-27-quiet-start-design.md §1.1, PURGE-02). inbox_rules has no
// account column, so its lists are edited: the account's people and channels
// leave senders and channels. A list that becomes empty deletes its rule,
// because an empty list means "any" and the rule would match everybody; no
// rule grows wider by a wipe.

// InboxRuleAddresses says, for the mail addresses the rules name (in lower
// case), whether a mailbox other than the wiped account's holds a message
// from each. It is read before the write transaction of a wipe
// (InboxRuleAddressesElsewhere), to keep that transaction short.
type InboxRuleAddresses map[string]bool

// inboxRulePurgePrefix is what an id of the account starts with in a rule's
// senders and channels, "" for a source that names no id there.
func inboxRulePurgePrefix(source string, accountID int64) string {
	id := strconv.FormatInt(accountID, 10)
	switch source {
	case "slack":
		return id + ":"
	case "google":
		return gmailChannelScheme + id + ":"
	case "imap":
		return "imap:" + id + ":"
	}
	return ""
}

// purgesRuleAddresses says whether a wipe of source takes mail addresses out
// of the rules: a Google or a mail account.
func purgesRuleAddresses(source string) bool { return source == "google" || source == "imap" }

// isMailAddress tells a mail address from an id among a rule's senders.
func isMailAddress(sender string) bool { return strings.Contains(sender, "@") }

// InboxRuleAddressesElsewhere reads, for every mail address the rules name,
// whether another mail account than (source, accountID) holds a message from
// it, in any letter case. The wiped account's own messages are not asked, so
// the answer is the same before, during and after they are deleted. A source
// that is neither google nor imap gives nil. It writes nothing and takes no
// write lock.
func (db *DB) InboxRuleAddressesElsewhere(ctx context.Context, source string, accountID int64) (InboxRuleAddresses, error) {
	if !purgesRuleAddresses(source) {
		return nil, nil
	}
	rows, err := readInboxRuleRows(ctx, db)
	if err != nil {
		return nil, err
	}
	known := InboxRuleAddresses{}
	for _, r := range rows {
		senders, ok := parseRuleList(r.senders)
		if !ok {
			continue
		}
		for _, s := range senders {
			addr := strings.ToLower(s)
			if _, seen := known[addr]; seen || !isMailAddress(s) {
				continue
			}
			if known[addr], err = mailAddressElsewhere(ctx, db, source, accountID, addr); err != nil {
				return nil, err
			}
		}
	}
	return known, nil
}

// mailAddressElsewhere says whether a mailbox other than (source,
// accountID) holds a message from addr (lower case).
func mailAddressElsewhere(ctx context.Context, q inboxRuleQuerier, source string, accountID int64, addr string) (bool, error) {
	gmailSkip, imapSkip := int64(-1), int64(-1)
	if source == "google" {
		gmailSkip = accountID
	} else {
		imapSkip = accountID
	}
	var held bool
	err := q.QueryRowContext(ctx, `SELECT
		EXISTS (SELECT 1 FROM gmail_messages WHERE account_id <> ? AND lower(from_email) = ?)
		OR EXISTS (SELECT 1 FROM imap_messages WHERE account_id <> ? AND lower(from_email) = ?)`,
		gmailSkip, addr, imapSkip, addr).Scan(&held)
	if err != nil {
		return false, fmt.Errorf("asking the other mailboxes for a sender: %w", err)
	}
	return held, nil
}

// PurgeInboxRules takes one account's people and channels out of the rules
// (source: slack | google | imap; another source changes nothing, the
// revision included). changed is how many rules were deleted or rewritten.
//
//   - The account's ids leave senders and channels: "<id>:…" for Slack,
//     "gmail:<id>:…" for Google, "imap:<id>:…" for a mail account.
//   - For a Google or a mail account a mail address leaves senders unless
//     another mail account holds a message from it.
//   - A rule one of whose lists became empty is deleted. A list that was
//     empty already changes nothing. Project keys stay.
//   - A rule that lost something and is still there gets a new label, made
//     from what is left.
//   - A rule with a list that is not a JSON array of strings is left as it
//     is; such a rule matches nothing.
//   - inbox_setup.revision goes up every time, also when no rule changed, so
//     a save from a setup screen opened before is refused. When a rule
//     changed, every open item is matched again.
//
// The write is one transaction; the addresses are read before it. A second
// run changes no rule.
func (db *DB) PurgeInboxRules(ctx context.Context, source string, accountID int64) (changed int, err error) {
	if inboxRulePurgePrefix(source, accountID) == "" {
		return 0, nil
	}
	known, err := db.InboxRuleAddressesElsewhere(ctx, source, accountID)
	if err != nil {
		return 0, err
	}
	tx, err := db.BeginTx(ctx, nil) // BEGIN IMMEDIATE (_txlock=immediate)
	if err != nil {
		return 0, fmt.Errorf("taking %s account %d out of the inbox rules: %w", source, accountID, err)
	}
	defer func() { _ = tx.Rollback() }()
	changed, err = PurgeInboxRulesTx(ctx, tx, source, accountID, known)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("taking %s account %d out of the inbox rules: %w", source, accountID, err)
	}
	return changed, nil
}

// PurgeInboxRulesTx is PurgeInboxRules inside the caller's write
// transaction (DeleteGoogleAccount, DeleteEmailAccount). known is what
// InboxRuleAddressesElsewhere read before the transaction began; an address
// it does not hold (a rule saved in between) is asked here.
func PurgeInboxRulesTx(ctx context.Context, tx *sql.Tx, source string, accountID int64, known InboxRuleAddresses) (changed int, err error) {
	prefix := inboxRulePurgePrefix(source, accountID)
	if prefix == "" {
		return 0, nil
	}
	rows, err := readInboxRuleRows(ctx, tx)
	if err != nil {
		return 0, err
	}
	gone := func(value string, sender bool) (bool, error) {
		if strings.HasPrefix(value, prefix) {
			return true, nil
		}
		if !sender || !purgesRuleAddresses(source) || !isMailAddress(value) {
			return false, nil
		}
		addr := strings.ToLower(value)
		held, ok := known[addr]
		if !ok {
			if held, err = mailAddressElsewhere(ctx, tx, source, accountID, addr); err != nil {
				return false, err
			}
		}
		return !held, nil
	}
	for _, r := range rows {
		edit, err := r.without(gone)
		if err != nil {
			return 0, err
		}
		switch {
		case !edit.lost:
			continue
		case edit.emptied:
			if _, err := tx.ExecContext(ctx, `DELETE FROM inbox_rules WHERE rule_key = ?`, r.key); err != nil {
				return 0, fmt.Errorf("deleting inbox rule %q: %w", r.key, err)
			}
		default:
			label, err := inboxRuleLabel(ctx, tx, edit.rule)
			if err != nil {
				return 0, err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE inbox_rules SET senders = ?, channels = ?, label = ? WHERE rule_key = ?`,
				ruleListJSON(edit.rule.Senders), ruleListJSON(edit.rule.Channels), label, r.key); err != nil {
				return 0, fmt.Errorf("rewriting inbox rule %q: %w", r.key, err)
			}
		}
		changed++
		if err := fault("inbox_rules.purge"); err != nil {
			return 0, err
		}
	}
	if _, err := BumpInboxSetupRevisionTx(ctx, tx); err != nil {
		return 0, err
	}
	if err := fault("inbox_rules.purge"); err != nil {
		return 0, err
	}
	if changed > 0 {
		if _, err := RematchOpenInboxItemsTx(ctx, tx); err != nil {
			return 0, err
		}
		if err := fault("inbox_rules.purge"); err != nil {
			return 0, err
		}
	}
	return changed, nil
}

// readInboxRuleRows reads every rule as the table stores it.
func readInboxRuleRows(ctx context.Context, q inboxRuleQuerier) ([]inboxRuleRow, error) {
	rows, err := q.QueryContext(ctx, `SELECT rule_key, action, senders, channels, projects, kinds FROM inbox_rules ORDER BY position, created_at, rule_key`)
	if err != nil {
		return nil, fmt.Errorf("reading the inbox rules: %w", err)
	}
	defer rows.Close()
	var out []inboxRuleRow
	for rows.Next() {
		var r inboxRuleRow
		if err := rows.Scan(&r.key, &r.action, &r.senders, &r.channels, &r.projects, &r.kinds); err != nil {
			return nil, fmt.Errorf("scanning an inbox rule: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading the inbox rules: %w", err)
	}
	return out, nil
}

// ruleEdit is a rule with some senders and channels taken out. lost: at
// least one value left. emptied: a list that named somebody names nobody
// now, so the rule must go.
type ruleEdit struct {
	rule          inboxrules.Rule
	lost, emptied bool
}

// without takes out of the rule's senders and channels every value gone
// answers true for. A rule with a list that cannot be read is not edited.
func (r inboxRuleRow) without(gone func(value string, sender bool) (bool, error)) (ruleEdit, error) {
	var lists [4][]string
	for i, raw := range []string{r.senders, r.channels, r.projects, r.kinds} {
		list, ok := parseRuleList(raw)
		if !ok {
			return ruleEdit{}, nil
		}
		lists[i] = list
	}
	e := ruleEdit{rule: inboxrules.Rule{Key: r.key, Action: r.action, Projects: lists[2], Kinds: lists[3]}}
	for i, dst := range []*[]string{&e.rule.Senders, &e.rule.Channels} {
		for _, v := range lists[i] {
			out, err := gone(v, i == 0)
			if err != nil {
				return ruleEdit{}, err
			}
			if out {
				e.lost = true
				continue
			}
			*dst = append(*dst, v)
		}
		if len(lists[i]) > 0 && len(*dst) == 0 {
			e.emptied = true
		}
	}
	return e, nil
}

// inboxKindWords are the kinds of a rule as its label names them.
var inboxKindWords = map[string]string{
	"mention":      "mentions",
	"dm":           "direct messages",
	"thread_reply": "thread replies",
	"reaction":     "reactions",
	"assigned":     "assigned tickets",
	"comment":      "ticket comments",
	"email":        "mail",
}

// inboxRuleLabel is the line the owner reads for a rule, made from its
// lists: the kinds ("Messages" when it names none), then "from" its people,
// then "in" its channels and project keys, as in "Mentions from Colleague B
// in #release". A person is shown by name and a mail address as it is; a
// channel by "#name". An id with no name is only counted ("1 person", "2
// channels"): a raw id is never shown.
func inboxRuleLabel(ctx context.Context, q inboxRuleQuerier, r inboxrules.Rule) (string, error) {
	var ids []string
	for _, s := range r.Senders {
		if !isMailAddress(s) {
			ids = append(ids, s)
		}
	}
	names, err := namesByID(ctx, q, `SELECT id, COALESCE(NULLIF(display_name, ''), NULLIF(real_name, ''), name) FROM users WHERE id IN `, ids)
	if err != nil {
		return "", fmt.Errorf("naming the people of an inbox rule: %w", err)
	}
	var people []string
	unnamed := 0
	for _, s := range r.Senders {
		switch name := names[s]; {
		case isMailAddress(s):
			people = append(people, s)
		case name != "":
			people = append(people, name)
		default:
			unnamed++
		}
	}
	people = countedList(people, unnamed, "person", "people")

	names, err = namesByID(ctx, q, `SELECT id, name FROM channels WHERE type IN ('public', 'private') AND id IN `, r.Channels)
	if err != nil {
		return "", fmt.Errorf("naming the channels of an inbox rule: %w", err)
	}
	var places []string
	unnamed = 0
	for _, c := range r.Channels {
		if name := names[c]; name != "" {
			places = append(places, "#"+name)
		} else {
			unnamed++
		}
	}
	places = countedList(places, unnamed, "channel", "channels")
	for _, p := range r.Projects {
		if _, key, ok := strings.Cut(p, ":"); ok && key != "" {
			places = append(places, key)
		}
	}
	return ruleLine("Messages", inboxKindWords, r.Kinds, people, places), nil
}

// ruleLine is "<kinds> from <people> in <places>", with messages in the
// place of the kinds when there are none.
func ruleLine(messages string, words map[string]string, kinds, people, places []string) string {
	var named []string
	for _, k := range kinds {
		if w := words[k]; w != "" && !slices.Contains(named, w) {
			named = append(named, w)
		}
	}
	line := messages
	if len(named) > 0 {
		line = joinWords(named)
		line = strings.ToUpper(line[:1]) + line[1:]
	}
	if len(people) > 0 {
		line += " from " + joinWords(people)
	}
	if len(places) > 0 {
		line += " in " + joinWords(places)
	}
	return line
}

// InboxRuleLabel is the line of a rule on the setup's check screen (spec
// 2026-12-27-quiet-start-design.md §1.5, C50): "Messages to you from
// Colleague A", "Tickets assigned to you in DEMO". names has the name of
// every id the rule holds, channels with their "#"; ids of one name are said
// once.
func InboxRuleLabel(r inboxrules.Rule, names map[string]string) string {
	of := func(ids []string) []string {
		var out []string
		for _, id := range ids {
			if n := names[id]; n != "" && !slices.Contains(out, n) {
				out = append(out, n)
			}
		}
		return out
	}
	messages := "Messages to you"
	if len(r.Projects) > 0 {
		messages = "Tickets"
	}
	words := maps.Clone(inboxKindWords)
	words["assigned"] = "tickets assigned to you"
	return ruleLine(messages, words, r.Kinds, of(r.Senders), of(slices.Concat(r.Channels, r.Projects)))
}

// namesByID runs query + "(?, …)" over ids and returns id → name for the
// rows with a name.
func namesByID(ctx context.Context, q inboxRuleQuerier, query string, ids []string) (map[string]string, error) {
	names := map[string]string{}
	if len(ids) == 0 {
		return names, nil
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	// query is one of two constant statements of this file.
	rows, err := q.QueryContext(ctx, query+`(?`+strings.Repeat(",?", len(ids)-1)+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		if name != "" {
			names[id] = name
		}
	}
	return names, rows.Err()
}

// countedList is names and, for the unnamed ones, their count: "2 people"
// alone, "1 other person" beside a name.
func countedList(names []string, unnamed int, one, many string) []string {
	if unnamed == 0 {
		return names
	}
	word := many
	if unnamed == 1 {
		word = one
	}
	if len(names) > 0 {
		word = "other " + word
	}
	return append(slices.Clone(names), strconv.Itoa(unnamed)+" "+word)
}

// joinWords is "a", "a and b", "a, b and c".
func joinWords(words []string) string {
	switch len(words) {
	case 0:
		return ""
	case 1:
		return words[0]
	}
	return strings.Join(words[:len(words)-1], ", ") + " and " + words[len(words)-1]
}

// InboxRulesFingerprint is a value that changes whenever the stored rules
// do: the rows as the table holds them, in order. The daemon compares it
// with the one of its last re-match (RematchOpenInboxItemsFor) to see that
// other rules arrived. One read, no write lock.
func (db *DB) InboxRulesFingerprint(ctx context.Context) (string, error) {
	return inboxRulesFingerprint(ctx, db)
}

func inboxRulesFingerprint(ctx context.Context, q inboxRuleQuerier) (string, error) {
	rows, err := q.QueryContext(ctx, `SELECT rule_key, action, senders, channels, projects, kinds, position
		FROM inbox_rules ORDER BY position, created_at, rule_key`)
	if err != nil {
		return "", fmt.Errorf("reading the inbox rules: %w", err)
	}
	defer rows.Close()
	var all [][7]string
	for rows.Next() {
		var r [7]string
		if err := rows.Scan(&r[0], &r[1], &r[2], &r[3], &r[4], &r[5], &r[6]); err != nil {
			return "", fmt.Errorf("scanning an inbox rule: %w", err)
		}
		all = append(all, r)
	}
	if err := rows.Err(); err != nil {
		return "", fmt.Errorf("reading the inbox rules: %w", err)
	}
	data, _ := json.Marshal(all) // plain strings: cannot fail
	return string(data), nil
}

// RematchOpenInboxItemsFor is RematchOpenInboxItems that also returns the
// fingerprint (InboxRulesFingerprint) of the rules it matched with, read in
// the same transaction: a save that lands just after it has another
// fingerprint, so the caller does not miss it.
func (db *DB) RematchOpenInboxItemsFor(ctx context.Context) (changed int, fingerprint string, err error) {
	tx, err := db.BeginTx(ctx, nil) // BEGIN IMMEDIATE (_txlock=immediate)
	if err != nil {
		return 0, "", fmt.Errorf("matching the open inbox items again: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if fingerprint, err = inboxRulesFingerprint(ctx, tx); err != nil {
		return 0, "", err
	}
	if changed, err = RematchOpenInboxItemsTx(ctx, tx); err != nil {
		return 0, "", err
	}
	if err := tx.Commit(); err != nil {
		return 0, "", fmt.Errorf("matching the open inbox items again: %w", err)
	}
	return changed, fingerprint, nil
}
