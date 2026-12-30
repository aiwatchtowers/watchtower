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
		r.readMessages, r.readTargets, r.readIssues, r.readTracks, r.readWorkbenches, r.readMeeting, r.readWaiting,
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
	ids := map[string][]string{}
	r.facts.known = true
	const on = ` WHERE enabled = 1 AND status NOT IN ('removed', 'purged')`
	err = eachRow(ctx, tx, `SELECT 'slack', current_user_id FROM slack_accounts`+on+`
		UNION ALL SELECT '`+db.TrackerJira+`', owner_account_id FROM jira_accounts`+on+`
		UNION ALL SELECT '`+db.TrackerLinear+`', owner_user_id FROM linear_accounts`+on, nil, func(rows *sql.Rows) error {
		var source, id string
		if err := rows.Scan(&source, &id); err != nil {
			return err
		}
		switch {
		case id == "":
			r.facts.known = false
		case source != "slack":
			ids[source] = append(ids[source], id)
		case !slices.Contains(r.slackIDs, id):
			r.slackIDs = append(r.slackIDs, id)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("inboxfeed: reading who the owner is: %w", err)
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
	issues, err := targetIssues(ctx, tx)
	if err != nil {
		return err
	}
	ids := briefRefs(days, api.BriefTarget)
	where, args := `id IN (`+marks(ids)+`)`, anys(ids)
	if withToday {
		where += ` OR (project_id IS NULL AND due_date != '' AND due_date < ?)`
		args = append(args, r.dueBound())
	}
	// A snoozed target whose time has come waits, also before the daemon
	// reopens it (db.UnsnoozeExpiredTargets' own comparison).
	args = append(args, r.s.now.UTC().Format("2006-01-02T15:04"))
	err = eachRow(ctx, tx, `SELECT id, text, intent, priority, due_date, source_type, source_id, project_id IS NULL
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
		rec.issues = issues[id]
		switch sourceType {
		case "inbox", "track":
			if key := attentionKey(sourceType, sourceID); key != "" {
				rec.from = []string{key}
			}
		case db.TrackerJira, db.TrackerLinear:
			rec.issues = append(rec.issues, issueName(sourceType, sourceID))
		}
		if slices.Contains(ids, rec.id) {
			r.facts.records[rec.key] = rec
		}
		r.addDue(rec, withToday)
		return nil
	})
	if err != nil {
		return fmt.Errorf("inboxfeed: reading the brief's targets: %w", err)
	}
	return nil
}

// targetIssues are the tickets the targets are about through a tracker's
// message: the one a target was made from, or one linked to it, whether or
// not the message is still open.
func targetIssues(ctx context.Context, tx *sql.Tx) (map[int64][]string, error) {
	out := map[int64][]string{}
	const tracker = ` AND (substr(i.trigger_type, 1, 5) = 'jira_' OR substr(i.trigger_type, 1, 7) = 'linear_')`
	err := eachRow(ctx, tx, `SELECT i.target_id, i.trigger_type, i.channel_id FROM inbox_items i
			WHERE i.target_id IS NOT NULL`+tracker+`
		UNION SELECT t.id, i.trigger_type, i.channel_id FROM targets t JOIN inbox_items i ON i.id = CAST(t.source_id AS INTEGER)
			WHERE t.source_type = 'inbox'`+tracker, nil, func(rows *sql.Rows) error {
		var target int64
		var trigger, channel string
		if err := rows.Scan(&target, &trigger, &channel); err != nil {
			return err
		}
		out[target] = append(out[target], messageIssue(trigger, channel))
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("inboxfeed: reading the targets' tickets: %w", err)
	}
	return out, nil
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

func (r *briefReader) issueRecord(i db.TrackerIssue) briefRecord {
	rec := briefRecord{kind: api.BriefIssue, id: i.Key, issues: []string{issueName(i.Tracker, i.Key)}, line: true,
		key:   recordKey(api.BriefIssue, i.Tracker+":"+strconv.FormatInt(i.AccountID, 10)+":"+i.Key),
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
		var err error
		if folded, err = foldedThreads(ctx, tx); err != nil {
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

// foldedThreads are the active threads a rule folds a message of: one of the
// messages a thread was made from is the folded inbox item's, or its thread's.
func foldedThreads(ctx context.Context, tx *sql.Tx) (map[int64]bool, error) {
	out := map[int64]bool{}
	err := eachRow(ctx, tx, `SELECT t.id FROM tracks t WHERE t.dismissed_at = '' AND EXISTS (
			SELECT 1 FROM inbox_items i,
				json_each(CASE WHEN json_valid(t.channel_ids) THEN t.channel_ids ELSE '[]' END) c,
				json_each(CASE WHEN json_valid(t.source_refs) THEN t.source_refs ELSE '[]' END) m
			WHERE i.rule_action = 'fold' AND c.value = i.channel_id AND m.type = 'object'
			  AND json_extract(m.value, '$.ts') IN (i.message_ts, NULLIF(i.thread_ts, '')))`, nil, func(rows *sql.Rows) error {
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

func marks(ids []string) string { return strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",") }

func anys(ids []string) []any {
	out := make([]any, 0, len(ids)+2)
	for _, id := range ids {
		out = append(out, id)
	}
	return out
}
