package inboxfeed

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/tower/api"
)

// The short brief's records, read in the feed's own transaction. A read
// error is the feed's error: an empty day is never made of one.

// storedBrief is a listed day whose stored brief reads, with its items.
type storedBrief struct {
	day   *day
	items []briefItem
}

// storedBriefs are the listed days that have a readable brief.
func (l *legacy) storedBriefs() []storedBrief {
	var out []storedBrief
	for i := range l.days {
		d := &l.days[i]
		if !d.HasBriefing {
			continue
		}
		if items, ok := parseBrief(d.attentionJSON, d.yourDayJSON); ok {
			out = append(out, storedBrief{d, items})
		}
	}
	return out
}

// briefRefs are the ids of kind the days' items name.
func briefRefs(days []storedBrief, kind api.BriefRefKind) []string {
	var out []string
	for _, d := range days {
		for _, it := range d.items {
			for _, key := range it.refs {
				if id, ok := strings.CutPrefix(key, recordKey(kind, "")); ok && !slices.Contains(out, id) {
					out = append(out, id)
				}
			}
		}
	}
	return out
}

// messageRefs are the messages the days' items name, for readRefState: what
// waits and has a Reply is decided there, as for every row.
func messageRefs(days []storedBrief) []ref {
	var out []ref
	for _, id := range briefRefs(days, api.BriefInboxItem) {
		if n, err := strconv.ParseInt(id, 10, 64); err == nil {
			out = append(out, ref{Kind: api.RefInboxItem, ID: n})
		}
	}
	return out
}

// readShortBriefs sets each of days' short brief. It runs after the counts:
// a day without lines says how much waits. While no account names the owner
// there is none.
func (s *snapshot) readShortBriefs(ctx context.Context, tx *sql.Tx, days []storedBrief) error {
	if len(days) == 0 {
		return nil
	}
	known, err := db.OwnerKnownTx(ctx, tx)
	if err != nil {
		return fmt.Errorf("inboxfeed: %w", err)
	}
	if !known {
		return nil
	}
	r := briefReader{s: s, today: s.legacy.today, loc: s.day.Location(), facts: briefFacts{records: map[string]briefRecord{}}}
	if err := r.readOwner(ctx, tx); err != nil {
		return err
	}
	withToday := slices.ContainsFunc(days, func(d storedBrief) bool { return d.day.Date == r.today })
	for _, read := range []func(context.Context, *sql.Tx, []storedBrief, bool) error{
		r.readMessages, r.readTracks, r.readTargets, r.readIssues, r.readWorkbenches, r.readMeeting, r.readWaiting, r.resolveIssues,
	} {
		if err := read(ctx, tx, days, withToday); err != nil {
			return err
		}
	}
	for _, d := range days {
		facts, past := r.facts, d.day.Date != r.today
		if past {
			facts.live, facts.meeting = nil, nil
		}
		d.day.Short = shortBrief(d.items, facts, r.today, past)
	}
	return nil
}

// briefReader reads one feed's briefFacts.
type briefReader struct {
	s     *snapshot
	today string
	loc   *time.Location
	// slackIDs are the owner's user ids, one per Slack account; assigned
	// finds their open tickets, one filter per tracker that names them.
	slackIDs []string
	assigned []db.TrackerIssueFilter
	// accounts are the trackers' accounts that are neither removed nor purged.
	accounts map[string]bool
	facts    briefFacts
}

// readOwner reads who the owner is on every connected account. The tickets
// follow the briefing's own notion (db.OwnerAssignedTrackerIssues): their
// tracker ids when one is known, else their Slack id.
func (r *briefReader) readOwner(ctx context.Context, tx *sql.Tx) error {
	owner, err := db.ResolveOwnerTx(tx)
	if err != nil {
		return fmt.Errorf("inboxfeed: %w", err)
	}
	if owner.SlackUserID != "" {
		r.slackIDs = append(r.slackIDs, owner.SlackUserID)
	}
	accounts, err := db.OwnerAccountsTx(ctx, tx)
	if err != nil {
		return fmt.Errorf("inboxfeed: %w", err)
	}
	ids := map[string][]string{}
	r.facts.known = true
	r.accounts = map[string]bool{}
	for _, a := range accounts {
		r.accounts[accountName(string(a.Source), a.ID)] = true
		// A Slack account that is switched off still has the owner's threads.
		// A tracker's id counts only while connected, as its tickets do.
		switch {
		case a.UserID == "":
			r.facts.known = r.facts.known && !a.Enabled
		case !a.Enabled && a.Source != db.OwnerSourceSlack:
		case a.Source == db.OwnerSourceJira:
			ids[db.TrackerJira] = append(ids[db.TrackerJira], a.UserID)
		case a.Source == db.OwnerSourceLinear:
			ids[db.TrackerLinear] = append(ids[db.TrackerLinear], a.UserID)
		case !slices.Contains(r.slackIDs, a.UserID):
			r.slackIDs = append(r.slackIDs, a.UserID)
		}
	}
	for _, tracker := range []string{db.TrackerJira, db.TrackerLinear} {
		f := db.TrackerIssueFilter{Tracker: tracker, AssigneeIDs: ids[tracker], OpenOnly: true, Connected: true}
		if len(f.AssigneeIDs) == 0 {
			f.AssigneeIDs = owner.TrackerUserIDs(tracker)
		}
		if len(f.AssigneeIDs) == 0 {
			f.AssigneeSlackID = owner.SlackUserID
		}
		if len(f.AssigneeIDs) > 0 || f.AssigneeSlackID != "" {
			r.assigned = append(r.assigned, f)
		}
	}
	return nil
}

// readMessages takes the messages that wait on the owner (refState): one
// that is closed, snoozed or folded is not in the records (D23).
func (r *briefReader) readMessages(ctx context.Context, tx *sql.Tx, days []storedBrief, _ bool) error {
	ids := briefRefs(days, api.BriefInboxItem)
	if len(ids) == 0 {
		return nil
	}
	err := eachRow(ctx, tx, `SELECT id, COALESCE(target_id, 0), trigger_type, channel_id
		FROM inbox_items WHERE id IN (`+marks(ids)+`)`, anys(ids),
		func(rows *sql.Rows) error {
			var id, target int64
			var trigger, channel string
			if err := rows.Scan(&id, &target, &trigger, &channel); err != nil {
				return err
			}
			st := r.s.refState
			if !st.waits[ref{Kind: api.RefInboxItem, ID: id}] {
				return nil
			}
			rec := newRecord(api.BriefInboxItem, id)
			if st.reply[id] && !st.replyWaiting[id] {
				rec.action = api.BriefReply
			}
			rec.from = targetLink(target)
			if name := messageIssue(trigger, channel); name != "" {
				rec.issues = []string{name}
			}
			r.facts.records[rec.key] = rec
			return nil
		})
	if err != nil {
		return fmt.Errorf("inboxfeed: reading the brief's messages: %w", err)
	}
	return nil
}

// readTargets reads the targets the brief names and, for today, the
// personal ones due by today. A workbench's target is never a line.
func (r *briefReader) readTargets(ctx context.Context, tx *sql.Tx, days []storedBrief, withToday bool) error {
	ids := briefRefs(days, api.BriefTarget)
	where, args := `id IN (`+marks(ids)+`)`, anys(ids)
	if withToday {
		where += ` OR (project_id IS NULL AND due_date != '' AND due_date < ?)`
		args = append(args, r.dueBound())
	}
	// A snoozed target whose time has come waits, also before the daemon
	// reopens it (db.UnsnoozeExpiredTargets' own comparison).
	args = append(args, r.s.now.UTC().Format("2006-01-02T15:04"))
	var targets []targetRow
	err := eachRow(ctx, tx, `SELECT id, text, intent, priority, due_date, source_type, source_id, project_id IS NULL
		FROM targets WHERE (`+where+`) AND status NOT IN ('done', 'dismissed')
		  AND (status != 'snoozed' OR (snooze_until != '' AND snooze_until <= ?)) ORDER BY id`, args, func(rows *sql.Rows) error {
		var id int64
		var text, intent, priority, due, sourceType, sourceID string
		var personal bool
		if err := rows.Scan(&id, &text, &intent, &priority, &due, &sourceType, &sourceID, &personal); err != nil {
			return err
		}
		rec := newRecord(api.BriefTarget, id)
		rec.title, rec.line = text, personal
		rec.due, rec.rank = dueDate(due, r.loc), priorityRank(priority)
		rec.detail = strings.TrimSpace(text + "\n" + intent)
		targets = append(targets, newTargetRow(rec, id, sourceType, sourceID))
		return nil
	})
	if err != nil {
		return fmt.Errorf("inboxfeed: reading the brief's targets: %w", err)
	}
	links, err := r.linkedTargets(ctx, tx, targets)
	if err != nil {
		return err
	}
	all := append(targets, links...)
	if err := addMessageIssues(ctx, tx, all); err != nil {
		return err
	}
	for i, t := range all {
		if i >= len(targets) {
			r.facts.links = append(r.facts.links, t.rec)
			continue
		}
		if slices.Contains(ids, t.rec.id) {
			r.facts.records[t.rec.key] = t.rec
		}
		r.addDue(t.rec, withToday)
	}
	return nil
}

// targetRow is one target the short brief reads; message is the inbox item
// it was made from (0 = none).
type targetRow struct {
	id, message int64
	rec         briefRecord
}

// newTargetRow is target id as rec, linked to what it was made from.
func newTargetRow(rec briefRecord, id int64, sourceType, sourceID string) targetRow {
	row := targetRow{id: id, rec: rec}
	switch sourceType {
	case "inbox", "track":
		if key := attentionKey(sourceType, sourceID); key != "" {
			row.rec.from = []string{key}
		}
		if n, err := strconv.ParseInt(sourceID, 10, 64); err == nil && sourceType == "inbox" {
			row.message = n
		}
	case db.TrackerJira, db.TrackerLinear:
		row.rec.issues = []string{issueName(sourceType, sourceID)}
	}
	return row
}

// linkedTargets reads, whatever their state, the targets that the messages
// and the threads are linked to and that are not among read: two records
// linked to one target are one, though the target itself is no line.
func (r *briefReader) linkedTargets(ctx context.Context, tx *sql.Tx, read []targetRow) ([]targetRow, error) {
	have := map[string]bool{}
	for _, t := range read {
		have[t.rec.key] = true
	}
	var ids []string
	for _, rec := range r.facts.records {
		for _, key := range rec.from {
			if id, ok := strings.CutPrefix(key, recordKey(api.BriefTarget, "")); ok && !have[key] {
				have[key] = true
				ids = append(ids, id)
			}
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	var out []targetRow
	err := eachRow(ctx, tx, `SELECT id, source_type, source_id FROM targets WHERE id IN (`+marks(ids)+`)`, anys(ids),
		func(rows *sql.Rows) error {
			var id int64
			var sourceType, sourceID string
			if err := rows.Scan(&id, &sourceType, &sourceID); err != nil {
				return err
			}
			out = append(out, newTargetRow(newRecord(api.BriefTarget, id), id, sourceType, sourceID))
			return nil
		})
	if err != nil {
		return nil, fmt.Errorf("inboxfeed: reading the linked targets: %w", err)
	}
	return out, nil
}

// addMessageIssues adds to each target the tickets it is about through a
// tracker's message: the one it was made from, open or not (by id), and an
// open one linked to it. The closed ones linked to it are not looked for: no
// index finds them, and they are every message there ever was.
func addMessageIssues(ctx context.Context, tx *sql.Tx, targets []targetRow) error {
	if len(targets) == 0 {
		return nil
	}
	ids, messages := make([]int64, 0, len(targets)), make([]int64, 0, len(targets))
	for _, t := range targets {
		ids = append(ids, t.id)
		if t.message != 0 {
			messages = append(messages, t.message)
		}
	}
	about := func(where string, args []int64, is func(t targetRow, id, target int64) bool) error {
		if len(args) == 0 {
			return nil
		}
		return eachRow(ctx, tx, `SELECT id, COALESCE(target_id, 0), trigger_type, channel_id FROM inbox_items WHERE `+
			where+` (`+marks(args)+`)`, anys(args), func(rows *sql.Rows) error {
			var id, target int64
			var trigger, channel string
			if err := rows.Scan(&id, &target, &trigger, &channel); err != nil {
				return err
			}
			name := messageIssue(trigger, channel)
			for i := range targets {
				if name != "" && is(targets[i], id, target) {
					targets[i].rec.issues = append(targets[i].rec.issues, name)
				}
			}
			return nil
		})
	}
	err := about(`id IN`, messages, func(t targetRow, id, _ int64) bool { return t.message == id })
	if err == nil {
		err = about(`status = 'pending' AND target_id IN`, ids, func(t targetRow, _, target int64) bool { return t.id == target })
	}
	if err != nil {
		return fmt.Errorf("inboxfeed: reading the targets' tickets: %w", err)
	}
	return nil
}

// readIssues reads the tickets the brief names, whoever they are assigned
// to, and for today the owner's own due by today. A key that several
// connected accounts have, or none, is no line, yet may still matter.
func (r *briefReader) readIssues(ctx context.Context, tx *sql.Tx, days []storedBrief, withToday bool) error {
	if keys := briefRefs(days, api.BriefIssue); len(keys) > 0 {
		found, err := db.ListTrackerIssuesTx(ctx, tx, db.TrackerIssueFilter{Keys: keys, Connected: true})
		if err != nil {
			return fmt.Errorf("inboxfeed: %w", err)
		}
		byKey := map[string][]db.TrackerIssue{}
		for _, i := range found {
			byKey[i.Key] = append(byKey[i.Key], i)
		}
		for _, key := range keys {
			issues := byKey[key]
			switch {
			case len(issues) != 1:
				r.facts.records[recordKey(api.BriefIssue, key)] = briefRecord{kind: api.BriefIssue, id: key}
			case issues[0].StatusCategory != "done":
				r.facts.records[recordKey(api.BriefIssue, key)] = r.issueRecord(issues[0])
			}
		}
	}
	if !withToday {
		return nil
	}
	for _, f := range r.assigned {
		f.DueBefore = r.dueBound()
		issues, err := db.ListTrackerIssuesTx(ctx, tx, f)
		if err != nil {
			return fmt.Errorf("inboxfeed: %w", err)
		}
		for _, i := range issues {
			r.addDue(r.issueRecord(i), true)
		}
	}
	return nil
}

// issueKey is a ticket's record key: accounts may share an issue key.
func issueKey(i db.TrackerIssue) string {
	return recordKey(api.BriefIssue, i.Tracker+":"+strconv.FormatInt(i.AccountID, 10)+":"+i.Key)
}

// resolveIssues turns the tickets the messages and the targets name by key
// alone into the ones they are. A key that more than one account has names
// none: a line about it must not hide the other account's ticket. A removed
// or purged account does not count, a switched-off one does.
func (r *briefReader) resolveIssues(ctx context.Context, tx *sql.Tx, _ []storedBrief, _ bool) error {
	var keys []string
	name := func(rec briefRecord) {
		for _, n := range rec.issues {
			if _, key, _ := strings.Cut(strings.TrimPrefix(n, issueNamePrefix), ":"); !slices.Contains(keys, key) {
				keys = append(keys, key)
			}
		}
	}
	for _, rec := range r.facts.records {
		name(rec)
	}
	for _, rec := range slices.Concat(r.facts.live, r.facts.links) {
		name(rec)
	}
	if len(keys) == 0 {
		return nil
	}
	issues, err := db.ListTrackerIssuesTx(ctx, tx, db.TrackerIssueFilter{Keys: keys})
	if err != nil {
		return fmt.Errorf("inboxfeed: %w", err)
	}
	named := map[string][]string{}
	for _, i := range issues {
		if r.accounts[accountName(i.Tracker, i.AccountID)] {
			n := issueName(i.Tracker, i.Key)
			named[n] = append(named[n], issueKey(i))
		}
	}
	resolved := func(rec briefRecord) briefRecord {
		var out []string
		for _, n := range rec.issues {
			switch tickets := named[n]; len(tickets) {
			case 0:
				out = append(out, n) // a ticket nobody has: its messages are still one
			case 1:
				out = append(out, tickets[0])
			}
		}
		rec.issues = out
		return rec
	}
	for key, rec := range r.facts.records {
		r.facts.records[key] = resolved(rec)
	}
	for i, rec := range r.facts.live {
		r.facts.live[i] = resolved(rec)
	}
	for i, rec := range r.facts.links {
		r.facts.links[i] = resolved(rec)
	}
	return nil
}

func accountName(source string, id int64) string { return source + ":" + strconv.FormatInt(id, 10) }

func (r *briefReader) issueRecord(i db.TrackerIssue) briefRecord {
	rec := briefRecord{kind: api.BriefIssue, id: i.Key, line: true,
		key:   issueKey(i),
		title: i.Key + ": " + i.Title, due: dueDate(i.DueDate, r.loc), rank: issueRank(i.PriorityRank)}
	// A page that is not one opens nothing: the line then has no button.
	if strings.HasPrefix(i.URL, "https://") || strings.HasPrefix(i.URL, "http://") {
		rec.link, rec.action = i.URL, api.BriefOpen
	}
	return rec
}

// issueRank is a tracker's priority_rank (1 the highest, 0 none) on
// priorityRank's scale.
func issueRank(rank int) int {
	switch rank {
	case 1, 2:
		return 0
	case 3:
		return 1
	default:
		return 2
	}
}

// readTracks takes the active threads (readLegacy read them): a line when
// the next move is the owner's.
func (r *briefReader) readTracks(ctx context.Context, tx *sql.Tx, _ []storedBrief, withToday bool) error {
	var folded map[int64]bool
	if !foldedThreadMayBeLine {
		var ids []int64
		for _, t := range r.s.legacy.tracks {
			if slices.Contains(r.slackIDs, t.BallOn) {
				ids = append(ids, t.ID)
			}
		}
		var err error
		if folded, err = foldedThreads(ctx, tx, ids); err != nil {
			return err
		}
	}
	for _, t := range r.s.legacy.tracks {
		if folded[t.ID] {
			continue
		}
		rec := newRecord(api.BriefTrack, t.ID)
		rec.title, rec.reason, rec.at = t.Text, "The next move is yours", formatStamp(t.LastEventAt)
		rec.from = targetLink(t.LinkedTargetID)
		rec.line = slices.Contains(r.slackIDs, t.BallOn)
		r.facts.records[rec.key] = rec
		if withToday && rec.line {
			r.facts.live = append(r.facts.live, rec)
		}
	}
	return nil
}

// foldedThreads are those of the threads ids that a rule folds an open
// message of: one of the messages a thread was made from is the inbox item's,
// or its thread's.
func foldedThreads(ctx context.Context, tx *sql.Tx, ids []int64) (map[int64]bool, error) {
	out := map[int64]bool{}
	if len(ids) == 0 {
		return out, nil
	}
	// The unary + keeps the plan on the open items' index: by channel it
	// would walk every closed message of it.
	err := eachRow(ctx, tx, `SELECT t.id FROM tracks t WHERE t.id IN (`+marks(ids)+`) AND EXISTS (
			SELECT 1 FROM inbox_items i,
				json_each(CASE WHEN json_valid(t.channel_ids) THEN t.channel_ids ELSE '[]' END) c,
				json_each(CASE WHEN json_valid(t.source_refs) THEN t.source_refs ELSE '[]' END) m
			WHERE i.status = 'pending' AND i.rule_action = 'fold' AND c.value = +i.channel_id AND m.type = 'object'
			  AND json_extract(m.value, '$.ts') IN (+i.message_ts, NULLIF(i.thread_ts, '')))`, anys(ids), func(rows *sql.Rows) error {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return err
		}
		out[id] = true
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("inboxfeed: reading the threads a rule folds: %w", err)
	}
	return out, nil
}

// readWorkbenches reads each workbench with its questions to the owner, as
// the sidebar counts them (an ask in a spec review's author loop is not
// asked yet).
func (r *briefReader) readWorkbenches(ctx context.Context, tx *sql.Tx, _ []storedBrief, withToday bool) error {
	err := eachRow(ctx, tx, `SELECT p.id, p.name, COUNT(a.id), COALESCE(MAX(a.created_at), '')
		FROM projects p LEFT JOIN owner_asks a ON a.project_id = p.id AND a.status = 'open' AND NOT `+db.AskInSpecLoopSQL("a")+`
		GROUP BY p.id ORDER BY p.id`, nil, func(rows *sql.Rows) error {
		var id int64
		var name, at string
		var asks int
		if err := rows.Scan(&id, &name, &asks, &at); err != nil {
			return err
		}
		rec := newRecord(api.BriefWorkbench, id)
		rec.title, rec.reason, rec.at, rec.line = name, waitReason(asks), at, asks > 0
		r.facts.records[rec.key] = rec
		if withToday && rec.line {
			r.facts.live = append(r.facts.live, rec)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("inboxfeed: reading the agents' questions: %w", err)
	}
	return nil
}

// meetingCopy is one calendar's row of a meeting.
type meetingCopy struct {
	id, title, rawStart, uid string
	start                    time.Time
	conference, selected     bool
	organizer, attendees     string
}

// readMeeting reads the nearest meeting of today, in the client's zone, that
// has not started and that the owner runs (D82).
func (r *briefReader) readMeeting(ctx context.Context, tx *sql.Tx, _ []storedBrief, withToday bool) error {
	if !withToday {
		return nil
	}
	var addresses []string
	err := eachRow(ctx, tx, `SELECT email FROM google_accounts WHERE email != '' AND status != 'purged'
		UNION SELECT email_address FROM email_accounts WHERE instr(email_address, '@') > 1`, nil, func(rows *sql.Rows) error {
		var a string
		if err := rows.Scan(&a); err != nil {
			return err
		}
		addresses = append(addresses, strings.ToLower(a))
		return nil
	})
	if err != nil {
		return fmt.Errorf("inboxfeed: reading the owner's addresses: %w", err)
	}
	if len(addresses) == 0 {
		return nil
	}
	// A day of slack on each side for a start stored with an offset; the
	// exact test is on the parsed time.
	var copies []meetingCopy
	err = eachRow(ctx, tx, `SELECT e.id, e.title, e.start_time, e.organizer_email, e.attendees, e.ical_uid,
			e.conference_url != '', COALESCE(c.is_selected, 0)
		FROM calendar_events e LEFT JOIN calendar_calendars c ON c.id = e.calendar_id
		WHERE e.start_time > ? AND e.start_time < ? AND e.is_all_day = 0 AND e.event_status != 'cancelled'
		ORDER BY e.id`, []any{formatStamp(r.s.now.Add(-24 * time.Hour)), formatStamp(r.s.now.Add(48 * time.Hour))},
		func(rows *sql.Rows) error {
			var m meetingCopy
			if err := rows.Scan(&m.id, &m.title, &m.rawStart, &m.organizer, &m.attendees, &m.uid,
				&m.conference, &m.selected); err != nil {
				return err
			}
			m.start = parseStamp(m.rawStart)
			if m.start.After(r.s.now) && m.start.In(r.loc).Format(time.DateOnly) == r.today {
				copies = append(copies, m)
			}
			return nil
		})
	if err != nil {
		return fmt.Errorf("inboxfeed: reading today's meetings: %w", err)
	}
	var next *meetingCopy
	for i, m := range copies {
		if m.selected && (next == nil || m.start.Before(next.start)) &&
			slices.Contains(addresses, strings.ToLower(m.organizer)) && invitesOthers(m.attendees, addresses) {
			next = &copies[i]
		}
	}
	if next == nil {
		return nil
	}
	shown := publishedCopy(*next, copies)
	title := "Prepare for your meeting"
	if name := strings.TrimSpace(next.title); name != "" {
		title = `Prepare for "` + name + `"`
	}
	r.facts.meeting = &briefRecord{kind: api.BriefEvent, id: shown.id, key: recordKey(api.BriefEvent, shown.id), line: true,
		title: title, reason: "You run it", action: api.BriefPrepare, start: formatStamp(next.start)}
	return nil
}

// publishedCopy is the copy of m the hub publishes to the phone (its
// calendar_event source: one record per ical_uid and start, the first copy
// with a conference link, else the lowest id), so Prepare finds its record.
// copies are ordered by id.
func publishedCopy(m meetingCopy, copies []meetingCopy) meetingCopy {
	if m.uid == "" {
		return m
	}
	var first *meetingCopy
	for i, c := range copies {
		if c.uid != m.uid || c.rawStart != m.rawStart {
			continue
		}
		if c.conference {
			return c
		}
		if first == nil {
			first = &copies[i]
		}
	}
	if first == nil {
		return m
	}
	return *first
}

// invitesOthers reports whether attendees (the stored JSON list) has a
// person who is not the owner; a room is no person.
func invitesOthers(attendees string, own []string) bool {
	if strings.TrimSpace(attendees) == "" {
		return false
	}
	var people []struct {
		Email string `json:"email"`
	}
	if err := json.Unmarshal([]byte(attendees), &people); err != nil {
		log.Print("inboxfeed: a meeting's attendees cannot be read, so the brief does not name it")
		return false
	}
	for _, p := range people {
		email := strings.ToLower(strings.TrimSpace(p.Email))
		if email != "" && !strings.HasSuffix(email, "@resource.calendar.google.com") && !slices.Contains(own, email) {
			return true
		}
	}
	return false
}

// readWaiting counts what waits in the Inbox: the shown folders' waiting,
// the number of Waiting for you, and while the Messages card stands in for
// Waiting for me the open messages, which no folder counts then. When that
// is nothing, anything open the Inbox does not show is unseen: messages
// with Waiting for me turned off, a hidden folder's cards.
func (r *briefReader) readWaiting(ctx context.Context, tx *sql.Tx, _ []storedBrief, withToday bool) error {
	if !withToday {
		return nil
	}
	s := r.s
	counted := map[ref]bool{}
	hidden := 0
	for _, f := range s.tree.folders {
		if !s.tree.isVisible(f.ID) {
			hidden += s.waiting[f.ID]
			continue
		}
		r.facts.waiting += s.waiting[f.ID]
		if f.Kind == api.FolderApprovals {
			continue // its artifacts are not counted by their rows
		}
		for _, o := range s.artifacts[f.ID] {
			for _, row := range s.refs[o.ID] {
				if row.Kind == api.RefInboxItem && s.refState.waits[row] {
					counted[row] = true
				}
			}
		}
	}
	messages, _, err := db.CountOpenInboxItemsTx(ctx, tx, s.now)
	if err != nil {
		return fmt.Errorf("inboxfeed: %w", err)
	}
	if s.waitingForMe.standIn {
		r.facts.waiting += messages - len(counted)
	}
	r.facts.unseen = hidden > 0 || messages > 0
	return nil
}

// addDue takes rec for today's free lines when it is due by today.
func (r *briefReader) addDue(rec briefRecord, withToday bool) {
	if withToday && rec.line && rec.due != "" && rec.due <= r.today {
		r.facts.live = append(r.facts.live, rec)
	}
}

// dueBound is past every stored due date that may be today or earlier in
// the client's zone: a stored moment is UTC, so a day of slack is kept.
func (r *briefReader) dueBound() string { return nextDate(nextDate(r.today)) }

// newRecord is the record kind:id, a line that opens it.
func newRecord(kind api.BriefRefKind, id int64) briefRecord {
	text := strconv.FormatInt(id, 10)
	return briefRecord{kind: kind, id: text, key: recordKey(kind, text), line: true, action: api.BriefOpen}
}

// targetLink names the target a message or a thread is linked to.
func targetLink(id int64) []string {
	if id == 0 {
		return nil
	}
	return []string{numberKey(api.BriefTarget, strconv.FormatInt(id, 10))}
}

func marks[T any](ids []T) string { return strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",") }

func anys[T any](ids []T) []any {
	out := make([]any, 0, len(ids)+2)
	for _, id := range ids {
		out = append(out, id)
	}
	return out
}
