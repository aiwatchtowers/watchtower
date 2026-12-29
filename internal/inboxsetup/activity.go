// Package inboxsetup is the Go side of the Inbox setup screens (spec
// 2026-12-27-quiet-start-design.md §1.5): the guesses counted without AI,
// the names a rule can be made from, and the tower commands inbox.setup.get
// and inbox.setup.save. Everything here but the save only reads, outside any
// write transaction.
package inboxsetup

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"watchtower/internal/db"
	watchtowerslack "watchtower/internal/slack"
)

// window is how far back guesses and names look.
const window = 14 * 24 * time.Hour

// tally counts events of one person, channel or project.
type tally struct {
	count int
	days  map[string]bool
	last  time.Time
}

func (t *tally) add(at time.Time) {
	t.count++
	if t.days == nil {
		t.days = map[string]bool{}
	}
	t.days[at.Format(time.DateOnly)] = true
	if at.After(t.last) {
		t.last = at
	}
}

// tallies is a tally per id.
type tallies map[string]*tally

func (ts tallies) add(id string, at time.Time) {
	t := ts[id]
	if t == nil {
		t = &tally{}
		ts[id] = t
	}
	t.add(at)
}

// slackMessage is what counting reads of one Slack message. at is in the
// location of the reader's now, so its date is a day on this Mac.
type slackMessage struct {
	channel, ts, user, thread string
	at                        time.Time
}

// isReply: a reply inside a thread; a thread's first message is not one.
func (m slackMessage) isReply() bool { return m.thread != "" && m.thread != m.ts }

// slackActivity is what happened between the owner and others in Slack.
type slackActivity struct {
	answers  tallies // the owner's answers, by person
	wrote    tallies // messages to the owner, by person
	mentions tallies // mentions of the owner, by channel
}

// slackOwner is one live Slack account and the owner's id in it.
type slackOwner struct {
	account int64
	user    string
}

// slackOwners lists the accounts that are turned on and not removed and
// whose owner is known.
func slackOwners(d *db.DB) ([]slackOwner, error) {
	accounts, err := d.ListSlackAccounts()
	if err != nil {
		return nil, err
	}
	var out []slackOwner
	for _, a := range accounts {
		if a.Enabled && !gone(a.Status) && a.CurrentUserID != "" {
			out = append(out, slackOwner{account: a.ID, user: a.CurrentUserID})
		}
	}
	return out, nil
}

// gone: the account was removed, or its data wiped.
func gone(status string) bool { return status == "removed" || status == "purged" }

// readSlack counts the window ending at now over every owner's account.
func readSlack(ctx context.Context, d *db.DB, owners []slackOwner, now time.Time) (slackActivity, error) {
	act := slackActivity{answers: tallies{}, wrote: tallies{}, mentions: tallies{}}
	for _, o := range owners {
		if err := act.addAccount(ctx, d, o, now); err != nil {
			return slackActivity{}, fmt.Errorf("counting the messages of Slack account %d: %w", o.account, err)
		}
	}
	return act, nil
}

// lead is how far before the window direct messages are read, so that an
// answer in it finds a question from before it. A thread is read whole.
const lead = window

// The three reads of one account's window. Each is bounded by an index on
// the window or on one thread, never the whole table; the
// unary + keeps the planner off the indexes that would walk it
// (TestActivity_ReadsARangeNotTheTable).
const (
	// directSQL: the messages of the direct-message channels.
	directSQL = `SELECT m.channel_id, m.ts, m.user_id, COALESCE(m.thread_ts, '')
		FROM channels c CROSS JOIN messages m INDEXED BY idx_messages_channel_ts_unix ON m.channel_id = c.id
		WHERE c.type = 'dm' AND c.id LIKE ? AND m.ts_unix >= ? AND m.ts_unix <= ? AND m.is_deleted = 0`
	// threadsSQL: the messages of the threads that got a reply in the window
	// and that the owner ever wrote in, as the Inbox's thread detector has
	// it, outside direct messages; each of these threads whole.
	threadsSQL = `WITH joined AS MATERIALIZED (
			SELECT t.channel_id, t.root FROM (
				SELECT DISTINCT channel_id, thread_ts AS root FROM messages INDEXED BY idx_messages_ts_unix
				WHERE ts_unix >= ?1 AND ts_unix <= ?2 AND +channel_id LIKE ?3 AND thread_ts != '' AND thread_ts != ts AND is_deleted = 0) t
			WHERE NOT EXISTS (SELECT 1 FROM channels c WHERE c.id = t.channel_id AND c.type = 'dm')
				AND (EXISTS (SELECT 1 FROM messages r INDEXED BY idx_messages_thread
						WHERE r.channel_id = t.channel_id AND r.thread_ts = t.root AND +r.user_id = ?4 AND r.is_deleted = 0)
					OR EXISTS (SELECT 1 FROM messages r WHERE r.channel_id = t.channel_id AND r.ts = t.root AND +r.user_id = ?4 AND r.is_deleted = 0)))
		SELECT m.channel_id, m.ts, m.user_id, j.root
			FROM joined j CROSS JOIN messages m INDEXED BY idx_messages_thread
				ON m.channel_id = j.channel_id AND m.thread_ts = j.root
			WHERE m.ts != j.root AND m.ts_unix <= ?2 AND m.is_deleted = 0
		UNION ALL
		SELECT m.channel_id, m.ts, m.user_id, j.root
			FROM joined j CROSS JOIN messages m ON m.channel_id = j.channel_id AND m.ts = j.root
			WHERE m.ts_unix <= ?2 AND m.is_deleted = 0`
	// mentionsSQL: the messages that name the owner.
	mentionsSQL = `SELECT m.channel_id, m.ts, m.user_id, COALESCE(m.thread_ts, '')
		FROM messages m INDEXED BY idx_messages_ts_unix
		WHERE m.ts_unix >= ? AND m.ts_unix <= ? AND m.channel_id LIKE ? AND +m.user_id != ?
			AND m.is_deleted = 0 AND (m.text LIKE ? OR m.text LIKE ?)`
)

func (a slackActivity) addAccount(ctx context.Context, d *db.DB, o slackOwner, now time.Time) error {
	since := now.Add(-window)
	from, to := since.Unix(), now.Unix()
	prefix := strconv.FormatInt(o.account, 10) + ":%"

	direct, err := slackMessages(ctx, d, now.Location(), directSQL, prefix, since.Add(-lead).Unix(), to)
	if err != nil {
		return err
	}
	threads, err := slackMessages(ctx, d, now.Location(), threadsSQL, from, to, prefix, o.user)
	if err != nil {
		return err
	}
	strict, pipe := watchtowerslack.MentionPatterns(o.user)
	mentions, err := slackMessages(ctx, d, now.Location(), mentionsSQL, from, to, prefix, o.user, strict, pipe)
	if err != nil {
		return err
	}

	// A message can be in more than one of the three; it is one message.
	seen := map[[2]string]bool{}
	for _, list := range [][]slackMessage{direct, threads, mentions} {
		for _, m := range list {
			if id := [2]string{m.channel, m.ts}; !m.at.Before(since) && !seen[id] && m.user != o.user && m.user != "" {
				seen[id] = true
				a.wrote.add(m.user, m.at)
			}
		}
	}
	for _, m := range mentions {
		a.mentions.add(m.channel, m.at)
	}
	for _, talk := range append(directTalks(direct, o.user), threadTalks(threads)...) {
		a.addAnswers(talk, o.user, since)
	}
	return nil
}

func slackMessages(ctx context.Context, d *db.DB, loc *time.Location, query string, args ...any) ([]slackMessage, error) {
	rows, err := d.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []slackMessage
	for rows.Next() {
		var m slackMessage
		if err := rows.Scan(&m.channel, &m.ts, &m.user, &m.thread); err != nil {
			return nil, err
		}
		sec, _, _ := strings.Cut(m.ts, ".")
		n, err := strconv.ParseInt(sec, 10, 64)
		if err != nil {
			continue // no moment to count it at
		}
		m.at = time.Unix(n, 0).In(loc)
		out = append(out, m)
	}
	return out, rows.Err()
}

// directTalks splits direct messages into conversations: the channel's main
// line, and each thread. The owner's own lines stay in the one they were
// written in. Another person's first message of a thread belongs where the owner
// answered it first, the main line when the owner did not, and never to
// both: one question must not count as two answers.
func directTalks(msgs []slackMessage, owner string) [][]slackMessage {
	inThread := map[[2]string]string{} // the owner's first reply in a thread
	inMain := map[string][]string{}    // the owner's lines in a channel, sorted
	for _, m := range msgs {
		if m.user != owner {
			continue
		}
		if !m.isReply() {
			inMain[m.channel] = append(inMain[m.channel], m.ts)
			continue
		}
		key := [2]string{m.channel, m.thread}
		if first, ok := inThread[key]; !ok || m.ts < first {
			inThread[key] = m.ts
		}
	}
	for _, lines := range inMain {
		slices.Sort(lines)
	}
	threadFirst := func(m slackMessage) bool {
		reply, ok := inThread[[2]string{m.channel, m.ts}]
		if !ok {
			return false
		}
		lines := inMain[m.channel]
		next, _ := slices.BinarySearch(lines, m.ts+"~") // the first line after m
		return next == len(lines) || reply < lines[next]
	}
	talks := map[[2]string][]slackMessage{}
	for _, m := range msgs {
		key := [2]string{m.channel, ""}
		if m.isReply() {
			key[1] = m.thread
		} else if m.user != owner && threadFirst(m) {
			key[1] = m.ts
		}
		talks[key] = append(talks[key], m)
	}
	return values(talks)
}

// threadTalks splits the rows of threadsSQL, whose thread is its root.
func threadTalks(msgs []slackMessage) [][]slackMessage {
	talks := map[[2]string][]slackMessage{}
	for _, m := range msgs {
		key := [2]string{m.channel, m.thread}
		talks[key] = append(talks[key], m)
	}
	return values(talks)
}

func values(m map[[2]string][]slackMessage) [][]slackMessage {
	out := make([][]slackMessage, 0, len(m))
	for _, v := range m {
		out = append(out, v)
	}
	return out
}

// addAnswers counts the owner's answers in one conversation: the owner's
// first message after messages of a person is one answer to that person,
// however many messages it answers. Answers before since only settle what was
// already answered.
func (a slackActivity) addAnswers(talk []slackMessage, owner string, since time.Time) {
	slices.SortFunc(talk, func(x, y slackMessage) int { return cmp.Compare(x.ts, y.ts) })
	waiting := map[string]bool{}
	for _, m := range talk {
		if m.user != owner {
			waiting[m.user] = true
			continue
		}
		if !m.at.Before(since) {
			for user := range waiting {
				a.answers.add(user, m.at)
			}
		}
		clear(waiting)
	}
}

// mailSender is one address that wrote to the owner.
type mailSender struct {
	tally
	name string
}

// readMail counts the mails addressed to the owner, by the sender's address
// in lower case. A mail the owner only got a copy of is left out: it makes no
// Inbox item.
func readMail(ctx context.Context, d *db.DB, now time.Time) (map[string]*mailSender, error) {
	google, err := d.ListGoogleAccounts()
	if err != nil {
		return nil, err
	}
	boxes, err := d.ListEmailAccounts()
	if err != nil {
		return nil, err
	}
	type mailbox struct {
		id           int64
		table, email string
	}
	var all []mailbox
	own := map[string]bool{}
	for _, a := range google {
		own[strings.ToLower(a.Email)] = true
		if a.GmailEnabled && a.Email != "" && !gone(a.Status) {
			all = append(all, mailbox{a.ID, "gmail_messages", a.Email})
		}
	}
	for _, a := range boxes {
		own[strings.ToLower(a.EmailAddress)] = true
		if a.EmailAddress != "" && !gone(a.Status) {
			all = append(all, mailbox{a.ID, "imap_messages", a.EmailAddress})
		}
	}
	out := map[string]*mailSender{}
	for _, b := range all {
		if err := addMailbox(ctx, d, b.table, b.id, b.email, own, now, out); err != nil {
			return nil, fmt.Errorf("counting the mail of account %d: %w", b.id, err)
		}
	}
	return out, nil
}

func addMailbox(ctx context.Context, d *db.DB, table string, id int64, email string, own map[string]bool, now time.Time, out map[string]*mailSender) error {
	// table is one of two constants (readMail).
	current := ""
	if table == "imap_messages" {
		current = ` AND ` + db.ImapCurrentEpoch // no copy from before the mailbox was numbered anew
	}
	rows, err := d.QueryContext(ctx, `SELECT from_email, from_name, to_json, internal_date FROM `+table+`
		WHERE account_id = ? AND internal_date >= ? AND from_email != ''`+current,
		id, now.Add(-window).UTC().Format(time.RFC3339))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var from, name, to, date string
		if err := rows.Scan(&from, &name, &to, &date); err != nil {
			return err
		}
		from = strings.ToLower(from)
		at, err := time.Parse(time.RFC3339, date)
		if err != nil || at.After(now) || own[from] || isMachineAddress(from) || !addressedTo(to, email) {
			continue
		}
		s := out[from]
		if s == nil {
			s = &mailSender{}
			out[from] = s
		}
		at = at.In(now.Location())
		if name != "" && !at.Before(s.last) {
			s.name = name
		}
		s.add(at)
	}
	return rows.Err()
}

func addressedTo(toJSON, email string) bool {
	var to []string
	if err := json.Unmarshal([]byte(toJSON), &to); err != nil {
		return false
	}
	return slices.ContainsFunc(to, func(a string) bool { return strings.EqualFold(a, email) })
}

// machineNames are the names before the @ that say a machine writes.
var machineNames = []string{
	"no-reply", "noreply", "do-not-reply", "donotreply", "mailer-daemon", "postmaster", "notifications", "newsletter",
}

// isMachineAddress: addr's name is one of machineNames, alone or with more
// after a separator ("no-reply+42@", "noreply-jobs@").
func isMachineAddress(addr string) bool {
	name, _, _ := strings.Cut(strings.ToLower(addr), "@")
	return slices.ContainsFunc(machineNames, func(m string) bool {
		rest, ok := strings.CutPrefix(name, m)
		return ok && (rest == "" || strings.ContainsAny(rest[:1], "+-._"))
	})
}

// projectActivity is what happened to one tracker project's tickets.
type projectActivity struct {
	assigned tally // open ones assigned to the owner
	all      tally
}

// readProjects counts the tickets updated in the window, by "jira:KEY" or
// "linear:KEY". The project is the prefix of the ticket's key, which is what
// a rule compares.
func readProjects(ctx context.Context, d *db.DB, owner db.Owner, now time.Time) (map[string]*projectActivity, error) {
	live, err := liveTrackers(d)
	if err != nil {
		return nil, err
	}
	linearIDs, err := d.OwnerLinearIDs(owner)
	if err != nil {
		return nil, err
	}
	rows, err := d.QueryContext(ctx, `SELECT tracker, account_id, key, assignee_id, assignee_slack_id, status_category, updated_at
		FROM tracker_issues WHERE is_deleted = 0 AND updated_at >= ?`, db.FormatJiraTime(now.Add(-window)))
	if err != nil {
		return nil, fmt.Errorf("counting the tickets: %w", err)
	}
	defer rows.Close()
	out := map[string]*projectActivity{}
	for rows.Next() {
		var tracker, key, assignee, assigneeSlack, category, updated string
		var account int64
		if err := rows.Scan(&tracker, &account, &key, &assignee, &assigneeSlack, &category, &updated); err != nil {
			return nil, fmt.Errorf("counting the tickets: %w", err)
		}
		i := strings.LastIndex(key, "-")
		sec, ok := db.ParseJiraTime(updated)
		at := time.Unix(sec, 0).In(now.Location())
		if i <= 0 || !ok || at.After(now) || !live[trackerAccount{tracker, account}] {
			continue
		}
		id := tracker + ":" + key[:i]
		p := out[id]
		if p == nil {
			p = &projectActivity{}
			out[id] = p
		}
		p.all.add(at)
		if category != "done" && isOwnTicket(owner, linearIDs, tracker, assignee, assigneeSlack) {
			p.assigned.add(at)
		}
	}
	return out, rows.Err()
}

type trackerAccount struct {
	tracker string
	id      int64
}

func liveTrackers(d *db.DB) (map[trackerAccount]bool, error) {
	jira, err := d.ListJiraAccounts()
	if err != nil {
		return nil, err
	}
	linear, err := d.ListLinearAccounts()
	if err != nil {
		return nil, err
	}
	live := map[trackerAccount]bool{}
	for _, a := range jira {
		live[trackerAccount{db.TrackerJira, a.ID}] = a.Enabled && !gone(a.Status)
	}
	for _, a := range linear {
		live[trackerAccount{db.TrackerLinear, a.ID}] = a.Enabled && !gone(a.Status)
	}
	return live, nil
}

// isOwnTicket follows the Inbox detectors: the owner's ids in the tracker, or
// the owner's Slack id when the tracker's own is not known.
func isOwnTicket(owner db.Owner, linearIDs []string, tracker, assignee, assigneeSlack string) bool {
	switch {
	case tracker == db.TrackerLinear && len(linearIDs) > 0:
		return slices.Contains(linearIDs, assignee)
	case tracker == db.TrackerLinear:
		return owner.SlackUserID != "" && assigneeSlack == owner.SlackUserID
	case owner.JiraAccountID != "":
		return assignee == owner.JiraAccountID
	}
	return owner.SlackUserID != "" && assignee == owner.SlackUserID
}
