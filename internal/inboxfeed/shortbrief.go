package inboxfeed

import (
	"encoding/json"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/tower/api"
)

// The short brief: at most three things of the owner's own, each with a
// reason and one button (docs/superpowers/specs/2026-12-30-short-brief-design.md).
// This file holds the rules and reads nothing; shortbrief_read.go reads the
// records.

// shortBriefLines is the most lines a brief has.
const shortBriefLines = 3

// foldedThreadMayBeLine is C84: a thread where the next move is the owner's
// may be a line even when a rule folds its message; the message itself never
// is (D23). The owner accepted it with the design (ask #1699) but did not
// confirm it separately. To reverse it, set this to false and change the
// shared case c84_thread_of_a_folded_message: nothing else depends on it.
const foldedThreadMayBeLine = true

// The most a line's texts keep, in bytes.
const (
	briefTitleBytes  = 512
	briefReasonBytes = 1 << 10
	briefDetailBytes = 2 << 10
)

// briefItem is one item of the stored brief.
type briefItem struct {
	text, reason, priority string
	// refs are the keys of the records it names, the one to use first: none
	// for a digest, a person, a note, or an id that does not read.
	refs []string
	// attention tells the attention list from the day's own items.
	attention bool
}

// briefRecord is what the read found about one record.
type briefRecord struct {
	kind api.BriefRefKind
	id   string
	// key names the record.
	key string
	// from are the keys of the records it was made from or is linked to:
	// they and it are one record.
	from []string
	// issues are the tickets a tracker message tells of or a target was made
	// from: by the ticket's key alone (issueName) as read, by the ticket's own
	// record key once resolveIssues found the one it is.
	issues []string
	// line: it may be a line. Otherwise it is open, but not the owner's to
	// act on (a thread where somebody else is next). A record that is
	// closed, or folded, is not in briefFacts.records at all.
	line  bool
	title string
	// reason is what the record itself says (a thread, a workbench, a
	// meeting); a dated one's comes from due.
	reason string
	// due is a yyyy-MM-dd in the client's zone, "" for none.
	due                 string
	link, detail, start string
	action              api.BriefAction
	// rank is its priority (0 = high); at orders the threads and the
	// workbenches, the newest first.
	rank int
	at   string
}

// briefFacts are the records and counts one day's short brief needs.
type briefFacts struct {
	// records are the ones the stored brief names, by key, without the
	// closed ones.
	records map[string]briefRecord
	// live are today's records that may fill a free line; meeting is the
	// nearest one the owner runs. Both empty for a past day.
	live    []briefRecord
	meeting *briefRecord
	// links are targets that may be no line themselves, closed ones too, yet
	// join the records linked to them (groups).
	links []briefRecord
	// known: the owner is known on every connected Slack, Jira and Linear
	// account.
	known bool
	// waiting is what the Inbox shows as waiting; unseen: something waits
	// that it does not show.
	waiting int
	unseen  bool
}

// shortBrief is the short brief of a day whose stored items are items;
// today is the client's date, and past tells a day before it, which gets no
// live record, no meeting and no sentence (C82).
func shortBrief(items []briefItem, f briefFacts, today string, past bool) *api.ShortBrief {
	chosen, left := briefPart(items, f.records, today, past)
	room := shortBriefLines
	if f.meeting != nil {
		room-- // the meeting always has a line of its own (C80)
	}
	lines := f.oneLineEach(append(chosen, livePart(f.live, today)...))
	lines = lines[:min(len(lines), room)]
	if f.meeting != nil {
		lines = append(lines, *f.meeting)
	}
	out := &api.ShortBrief{Lines: make([]api.BriefLine, 0, len(lines))}
	for _, r := range lines {
		out.Lines = append(out.Lines, r.apiLine())
	}
	switch {
	case len(lines) > 0:
	case past || !f.known:
		out.RestOpen = true
	case f.waiting > 0:
		out.Sentence, out.Waiting, out.RestOpen = api.BriefNothingDue, f.waiting, left
	case f.unseen:
		out.Sentence, out.RestOpen = api.BriefNothingDue, left
	case left:
		out.RestOpen = true
	default:
		out.Sentence = api.BriefNothingUrgent
	}
	return out
}

// briefPart is the stored items that may be lines, in their order: overdue
// or due today, then attention by priority, then the rest. left reports a
// high-priority item that is none, unless every record it names is closed.
func briefPart(items []briefItem, records map[string]briefRecord, today string, past bool) (out []briefRecord, left bool) {
	type ranked struct {
		r    briefRecord
		rank int
	}
	var all []ranked
	for _, it := range items {
		r, ok, open := it.line(records, today, past)
		if !ok {
			left = left || it.priority == "high" && (len(it.refs) == 0 || open)
			continue
		}
		rank := 4
		switch {
		case r.due != "" && r.due <= today:
			rank = 0
		case it.attention:
			rank = 1 + priorityRank(it.priority)
		}
		all = append(all, ranked{r, rank})
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].rank < all[j].rank })
	for _, a := range all {
		out = append(out, a.r)
	}
	return out, left
}

// line is the item as a line: the first record it names that may be one and
// has a reason. open reports that one it names is still open. An attention
// item keeps its own reason, except in a past day's brief, where it speaks
// of that day.
func (it briefItem) line(records map[string]briefRecord, today string, past bool) (r briefRecord, ok, open bool) {
	for _, key := range it.refs {
		r, found := records[key]
		if !found {
			continue
		}
		open = true
		if !r.line {
			continue
		}
		reason := r.reason
		if reason == "" {
			reason = dueReason(r.due, today)
		}
		if own := strings.TrimSpace(it.reason); it.attention && !past && own != "" {
			reason = own
		}
		if reason == "" {
			continue
		}
		r.reason = reason
		if text := strings.TrimSpace(it.text); text != "" {
			r.title = text
		}
		return r, true, true
	}
	return briefRecord{}, false, open
}

// livePart is the live records in the order they fill the free lines (C81):
// due today, agents' questions, overdue (the latest date first), threads
// (the newest first).
func livePart(live []briefRecord, today string) []briefRecord {
	class := func(r briefRecord) int {
		switch {
		case r.kind == api.BriefTrack:
			return 3
		case r.kind == api.BriefWorkbench:
			return 1
		case r.due == today:
			return 0
		default:
			return 2
		}
	}
	out := make([]briefRecord, 0, len(live))
	for _, r := range live {
		if r.reason == "" {
			r.reason = dueReason(r.due, today)
		}
		if r.line && r.reason != "" {
			out = append(out, r)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if ca, cb := class(a), class(b); ca != cb {
			return ca < cb
		}
		if a.due != b.due {
			return a.due > b.due
		}
		if a.rank != b.rank {
			return a.rank < b.rank
		}
		return a.at > b.at
	})
	return out
}

// oneLineEach keeps one line of each group of records in lines: a record,
// what it was made from or is linked to, and through that everything else
// linked to it. The first in order stays.
//
// Several threads, several tickets or several targets of one group each keep
// a line, since hiding something that waits is worse than two lines that look
// alike. Threads and tickets count whether or not they are lines themselves;
// a target counts only when it is one. The rest of the group stays one line,
// and where the group has several targets the first of them stands for it.
func (f briefFacts) oneLineEach(lines []briefRecord) []briefRecord {
	root, threads, tickets := f.groups()
	targets := map[string][]briefRecord{}
	for _, r := range lines {
		g := root(r.key)
		if r.kind == api.BriefTarget && !slices.ContainsFunc(targets[g], func(t briefRecord) bool { return t.key == r.key }) {
			targets[g] = append(targets[g], r)
		}
	}
	taken := map[string]bool{}
	var out []briefRecord
	for _, r := range lines {
		g := root(r.key)
		line := "group:" + g // not g itself, which may be the key of a record that keeps its own line
		switch {
		case r.kind == api.BriefTrack && threads[g] > 1, r.kind == api.BriefIssue && tickets[g] > 1:
			line = r.key
		case len(targets[g]) > 1:
			if r.kind != api.BriefTarget {
				r = targets[g][0]
			}
			line = r.key
		}
		if !taken[line] {
			out, taken[line] = append(out, r), true
		}
	}
	return out
}

// groups joins the linked records: root answers a record's key with its
// group, and threads and tickets are how many different ones a group has.
func (f briefFacts) groups() (root func(key string) string, threads, tickets map[string]int) {
	parent, names := map[string]string{}, map[string]bool{}
	root = func(name string) string {
		for parent[name] != "" {
			name = parent[name]
		}
		return name
	}
	join := func(r briefRecord) {
		names[r.key] = true
		for _, name := range slices.Concat(r.from, r.issues) {
			names[name] = true
			if a, b := root(r.key), root(name); a != b {
				parent[a] = b
			}
		}
	}
	for _, r := range f.records {
		join(r)
	}
	for _, r := range slices.Concat(f.live, f.links) {
		join(r)
	}
	threads, tickets = map[string]int{}, map[string]int{}
	for name := range names {
		switch {
		case strings.HasPrefix(name, recordKey(api.BriefTrack, "")):
			threads[root(name)]++
		case strings.HasPrefix(name, recordKey(api.BriefIssue, "")), strings.HasPrefix(name, issueNamePrefix):
			tickets[root(name)]++
		}
	}
	return root, threads, tickets
}

func (r briefRecord) apiLine() api.BriefLine {
	return api.BriefLine{Title: clipLine(r.title, briefTitleBytes), Reason: clipLine(r.reason, briefReasonBytes),
		Action: r.action, RefKind: r.kind, RefID: r.id, Link: r.link, Detail: clipLine(r.detail, briefDetailBytes),
		Due: r.due, Start: r.start}
}

// clipLine is s cut to maxBytes, with an ellipsis when it was.
func clipLine(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	out, _ := Clip(s, maxBytes-len("…"))
	return out + "…"
}

// ClipShortBrief is b with each text cut to maxBytes and no link longer
// than that: the phone's record of a card that is over its budget.
func ClipShortBrief(b *api.ShortBrief, maxBytes int) *api.ShortBrief {
	if b == nil {
		return nil
	}
	out := *b
	out.Lines = slices.Clone(b.Lines)
	for i := range out.Lines {
		l := &out.Lines[i]
		l.Title, l.Reason, l.Detail = clipLine(l.Title, maxBytes), clipLine(l.Reason, maxBytes), clipLine(l.Detail, maxBytes)
		if len(l.Link) > maxBytes {
			l.Link, l.Action = "", "" // half a link opens nothing
		}
	}
	return &out
}

// shortDayTitle is what today's list row says of b; "" when it keeps its
// own words.
func shortDayTitle(b *api.ShortBrief) string {
	switch {
	case b == nil:
		return ""
	case len(b.Lines) == 1:
		return "1 thing for today"
	case len(b.Lines) > 1:
		return strconv.Itoa(len(b.Lines)) + " things for today"
	case b.Sentence == api.BriefNothingUrgent:
		return "Nothing urgent today"
	case b.Sentence == api.BriefNothingDue:
		return "Nothing due today"
	default:
		return ""
	}
}

// dueReason is why a record due on due is a line, seen from today (both
// yyyy-MM-dd); "" without a date.
func dueReason(due, today string) string {
	d, err := time.Parse(time.DateOnly, due)
	if err != nil {
		return ""
	}
	switch {
	case due < today:
		return "Overdue since " + d.Format("Jan 2")
	case due == today:
		return "Due today"
	case due == nextDate(today):
		return "Due tomorrow"
	default:
		return "Due " + d.Format("Monday, Jan 2")
	}
}

// dueDate is a stored due date as a day in loc: a date stays that date, a
// moment ("2006-01-02T15:04", UTC, or RFC 3339) is the day it falls on
// there. "" when it is neither.
func dueDate(raw string, loc *time.Location) string {
	if validDate(raw) {
		return raw
	}
	for _, layout := range []string{"2006-01-02T15:04", time.RFC3339Nano} {
		if t, err := time.Parse(layout, raw); err == nil {
			return t.In(loc).Format(time.DateOnly)
		}
	}
	return ""
}

// priorityRank orders the priorities: high, medium, anything else.
func priorityRank(p string) int {
	switch p {
	case "high":
		return 0
	case "medium":
		return 1
	default:
		return 2
	}
}

// waitReason is "1 question waits for you", "2 questions wait for you".
func waitReason(questions int) string {
	if questions == 1 {
		return "1 question waits for you"
	}
	return strconv.Itoa(questions) + " questions wait for you"
}

// recordKey names a record: its kind and id.
func recordKey(kind api.BriefRefKind, id string) string { return string(kind) + ":" + id }

// issueName is an issue by its key alone, as a target and a message name it.
func issueName(tracker, key string) string { return issueNamePrefix + tracker + ":" + key }

const issueNamePrefix = "issue-key:"

// storedAttention is one attention item of a stored briefing.
type storedAttention struct {
	Text       *string  `json:"text"`
	Reason     string   `json:"reason"`
	Priority   string   `json:"priority"`
	SourceType string   `json:"source_type"`
	SourceID   storedID `json:"source_id"`
}

// storedID is an id the model wrote as a string or as a number; anything
// else is "", as the Desktop's AttentionItem reads it.
type storedID string

func (s *storedID) UnmarshalJSON(b []byte) error {
	*s = ""
	var text string
	if json.Unmarshal(b, &text) == nil {
		*s = storedID(strings.TrimSpace(text))
	} else if n, ok := jsonInt(b); ok {
		*s = storedID(strconv.FormatInt(n, 10))
	}
	return nil
}

// parseAttention reads a briefing's attention column; ok is false when it
// is not a list of items with a text.
func parseAttention(raw string) (items []storedAttention, ok bool) {
	if json.Unmarshal([]byte(raw), &items) != nil {
		return nil, false
	}
	for _, it := range items {
		if it.Text == nil {
			return nil, false
		}
	}
	return items, true
}

// parseBrief reads a stored briefing's attention and day items; ok is false
// when either column does not read.
func parseBrief(attention, yourDay string) (items []briefItem, ok bool) {
	stored, ok := parseAttention(attention)
	if !ok {
		return nil, false
	}
	var day []struct {
		Text     *string  `json:"text"`
		TargetID storedID `json:"target_id"`
		// TaskID is the target's id in a brief from before the rename.
		TaskID   storedID `json:"task_id"`
		TrackID  storedID `json:"track_id"`
		Priority string   `json:"priority"`
	}
	if json.Unmarshal([]byte(yourDay), &day) != nil {
		return nil, false
	}
	for _, a := range stored {
		it := briefItem{text: *a.Text, reason: a.Reason, priority: a.Priority, attention: true}
		if key := attentionKey(a.SourceType, string(a.SourceID)); key != "" {
			it.refs = []string{key}
		}
		items = append(items, it)
	}
	for _, d := range day {
		if d.Text == nil {
			return nil, false
		}
		it := briefItem{text: *d.Text, priority: d.Priority}
		target := d.TargetID
		if target == "" {
			target = d.TaskID
		}
		for _, key := range []string{numberKey(api.BriefTarget, string(target)), numberKey(api.BriefTrack, string(d.TrackID))} {
			if key != "" {
				it.refs = append(it.refs, key)
			}
		}
		items = append(items, it)
	}
	return items, true
}

// attentionKey is the record an attention item names; "" for a kind that is
// never a line and for an id that does not read. "jira" is used for Linear's
// issues too, so an issue is named by its key alone.
func attentionKey(sourceType, id string) string {
	switch sourceType {
	case "inbox":
		return numberKey(api.BriefInboxItem, id)
	case "target":
		return numberKey(api.BriefTarget, id)
	case "track":
		return numberKey(api.BriefTrack, id)
	case "project": // a workbench keeps its stored name
		return numberKey(api.BriefWorkbench, id)
	case "jira", "linear":
		if id != "" {
			return recordKey(api.BriefIssue, id)
		}
	}
	return ""
}

// messageIssue is the ticket an inbox item of trigger tells of: a tracker's
// item keeps the issue's key as its channel (db.OpenAnyInboxClause). "" for
// any other item.
func messageIssue(trigger, channelID string) string {
	for _, tracker := range []string{db.TrackerJira, db.TrackerLinear} {
		if strings.HasPrefix(trigger, tracker+"_") {
			return issueName(tracker, channelID)
		}
	}
	return ""
}

func numberKey(kind api.BriefRefKind, id string) string {
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil || n <= 0 {
		return ""
	}
	return recordKey(kind, strconv.FormatInt(n, 10))
}
