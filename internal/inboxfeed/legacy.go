package inboxfeed

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/freshstart"
	"watchtower/internal/inboxrules"
	"watchtower/internal/tower/api"
)

// The legacy entries' features (the Mac's ReadinessFeature ids): with both
// off, the root shows no placeholder day card.
const (
	briefingFeatureID = "briefing"
	dayPlanFeatureID  = "day-plan"
)

// dayPage is how many dates the Morning brief reads (ActionStripViewModel.dayPage).
const dayPage = 30

// briefWindow is how long a thread brief stays in the root (ask #609).
const briefWindow = 24 * time.Hour

// ideaFinderBuiltinID is the idea-finder built-in: Idea finder stays in the
// root while it is indexed.
const ideaFinderBuiltinID = "idea-finder"

// legacy is what the root's legacy entries read (InboxFeedSnapshot's legacy
// half).
type legacy struct {
	// days are the root brief card's day (today's, or the newest while it
	// is unread) and the day the client has open, at most one each.
	days []day
	// root is the root brief card's date ("" for none): today's (a record
	// or the placeholder), else the newest day while it is unread.
	root string
	// history is the root card's History page and historyMore whether an
	// older page exists.
	history       []day
	historyMore   bool
	tracks        []track
	stoppedTracks []track
	ideas         []idea
	ideaFinder    bool
	messages      []message
	briefs        []db.AgentAction
	// placeholder: today's placeholder day card is listed.
	placeholder bool
	today       string
	startOfDay  time.Time
	// folded are the newest items the owner's rules fold (readRules).
	folded []message
	// watchman is the morning journal's summary; nil while Watchman was
	// never turned on.
	watchman *db.WatchmanJournalSummary
	now      time.Time
}

// day is one date of the Morning brief (InboxDayCard).
type day struct {
	Date                string
	HasBriefing, Unread bool
	HasPlan             bool
	PlanDone, PlanTotal int
	// Meetings are the plan's time blocks (day_plan_items.kind).
	Meetings  int
	Stamp     time.Time
	Attention []api.LegacyAttention
	PlanItems []api.LegacyItem
	// attentionJSON and yourDayJSON are the briefing's stored lists, which
	// Short is made of (readShortBriefs; nil: the card is drawn without).
	attentionJSON, yourDayJSON string
	Short                      *api.ShortBrief
}

type track struct {
	ID             int64
	Text, Priority string
	Unread         bool
	NewEvents      int
	LastEventAt    time.Time
	// Older: nothing new since the fresh start. NewsAt is its last news, the
	// row's time: LastEventAt, but after a fresh start a custom watch's
	// leaves out the scans that found none.
	Older  bool
	NewsAt time.Time
	// BallOn is the user whose move is next; LinkedTargetID the target it
	// is linked to (0 = none).
	BallOn         string
	LinkedTargetID int64
}

type idea struct {
	ID                           int64
	Kind, Status, Title, Essence string
	ChatBorn, AwaitsVerdict      bool
	UpdatedAt                    time.Time
	// Older: not updated since the fresh start.
	Older bool
}

type message struct {
	ID                                  int64
	Title, Source, WhyMatters, Priority string
	Unread                              bool
	Stamp                               time.Time
	// Top: a rule raises the item. Rule is the label of the rule that folds
	// it.
	Top  bool
	Rule string
}

// briefRead is what the client asks of the Morning brief: the day it has
// open (Options.Day, listed while it has a briefing or a plan) and the
// History page (Options.HistoryBefore).
type briefRead struct {
	open, historyBefore string
}

// readLegacy reads the legacy entries at now; day is now in the client's
// zone, whose date is the Morning brief's today; disabled are the features
// turned off.
func readLegacy(ctx context.Context, tx *sql.Tx, now, day time.Time, disabled func(string) bool, standIn bool,
	brief briefRead,
) (legacy, error) {
	var l legacy
	l.startOfDay = startOfLocalDay(day)
	l.today = day.Format("2006-01-02")
	var err error
	if err = l.readBrief(ctx, tx, day.Location(), disabled, brief); err != nil {
		return l, err
	}
	fresh, err := freshstart.Load(ctx, tx)
	if err != nil {
		return l, fmt.Errorf("inboxfeed: %w", err)
	}
	if l.tracks, err = readTracks(ctx, tx, false, fresh.T); err != nil {
		return l, err
	}
	if l.stoppedTracks, err = readTracks(ctx, tx, true, fresh.T); err != nil {
		return l, err
	}
	if l.ideas, err = readIdeas(ctx, tx, fresh.T); err != nil {
		return l, err
	}
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM automations WHERE builtin_id = ?)`,
		ideaFinderBuiltinID).Scan(&l.ideaFinder); err != nil {
		return l, fmt.Errorf("inboxfeed: reading the idea finder: %w", err)
	}
	if standIn {
		items, err := db.OpenInboxItemsTx(ctx, tx, now, openMessageLimit)
		if err != nil {
			return l, fmt.Errorf("inboxfeed: %w", err)
		}
		if l.messages, err = messagesOf(ctx, tx, items, now); err != nil {
			return l, err
		}
	}
	if l.briefs, err = readBriefs(ctx, tx, now); err != nil {
		return l, err
	}
	l.now = now
	if l.watchman, err = db.WatchmanJournalSummaryTx(ctx, tx, now.Location()); err != nil {
		return l, fmt.Errorf("inboxfeed: %w", err)
	}
	return l, nil
}

// readBrief reads the Morning brief's root day, its History page and the
// open day. The root is today's record, else today's placeholder (the
// owner known and the briefing or the day plan on), else the newest day
// on or before today while it is unread or older days exist (so its
// History stays reachable once it is read; a single read day lists
// nothing). A day after today (a plan made ahead) is never the root.
func (l *legacy) readBrief(ctx context.Context, tx *sql.Tx, loc *time.Location, disabled func(string) bool,
	brief briefRead,
) error {
	newest, older, err := readDays(ctx, tx, loc, nextDate(l.today), 1)
	if err != nil {
		return err
	}
	switch {
	case len(newest) == 1 && newest[0].Date == l.today:
		l.root, l.days = l.today, newest
	default:
		if !disabled(briefingFeatureID) || !disabled(dayPlanFeatureID) {
			known, err := db.OwnerKnownTx(ctx, tx)
			if err != nil {
				return err
			}
			l.placeholder = known
		}
		if l.placeholder {
			l.root = l.today
		} else if len(newest) == 1 && (newest[0].Unread || older) {
			l.root, l.days = newest[0].Date, newest
		}
	}
	if l.root != "" {
		before := l.root
		if validDate(brief.historyBefore) && brief.historyBefore < before {
			before = brief.historyBefore
		}
		if l.history, l.historyMore, err = readDays(ctx, tx, loc, before, dayPage); err != nil {
			return err
		}
	}
	if brief.open != "" && brief.open != l.root {
		if validDate(brief.open) {
			open, _, err := readDays(ctx, tx, loc, nextDate(brief.open), 1)
			if err != nil {
				return err
			}
			if len(open) == 1 && open[0].Date == brief.open {
				l.days = append(l.days, open[0])
			}
		}
	}
	return nil
}

// validDate reports whether s is a "2006-01-02" date.
func validDate(s string) bool {
	_, err := time.Parse("2006-01-02", s)
	return err == nil
}

// nextDate is the date after date ("2006-01-02"); "" when date is not one.
func nextDate(date string) string {
	t, err := time.Parse("2006-01-02", date)
	if err != nil {
		return ""
	}
	return t.AddDate(0, 0, 1).Format("2006-01-02")
}

// startOfLocalDay is the first instant of day's date in day's zone.
func startOfLocalDay(day time.Time) time.Time {
	y, m, d := day.Date()
	return localMidnight(y, m, d, day.Location())
}

// localMidnight is the first instant of the date y-m-d in loc. Where a DST
// change skips midnight (America/Santiago on 2026-09-06 starts at 01:00)
// time.Date normalises 00:00 into the day before; step forward by the hour
// until the civil date is the requested one. A date loc never had
// (Pacific/Apia skipped 2011-12-30) gives the next day's first instant: the
// first step past the requested date stops the walk.
func localMidnight(y int, m time.Month, d int, loc *time.Location) time.Time {
	want := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	t := time.Date(y, m, d, 0, 0, 0, 0, loc)
	for range 48 {
		ty, tm, td := t.Date()
		if !time.Date(ty, tm, td, 0, 0, 0, 0, time.UTC).Before(want) {
			break
		}
		t = t.Add(time.Hour)
	}
	return t
}

// readDays reads up to n of the Morning brief's dates, each earlier than
// the date before ("" = every date): each date's newest briefing and newest plan
// with its items, newest date first; more is set while an older date
// exists. A day with no parseable time is stamped at its date's first
// instant in loc (the client's zone).
func readDays(ctx context.Context, tx *sql.Tx, loc *time.Location, before string, n int) (out []day, more bool, err error) {
	// The window is the n+1 newest dates before before: its oldest date
	// bounds every subquery, so a read never ranks the whole of briefings
	// or day_plans.
	where, planWhere, args := "", "", []any{}
	if before != "" {
		where, planWhere, args = " WHERE date < ?", " WHERE plan_date < ?", []any{before, before}
	}
	var oldest sql.NullString
	if err = tx.QueryRowContext(ctx, `SELECT MIN(date) FROM (SELECT date FROM briefings`+where+`
			UNION SELECT plan_date FROM day_plans`+planWhere+` ORDER BY date DESC LIMIT ?)`,
		append(args, n+1)...).Scan(&oldest); err != nil {
		return nil, false, fmt.Errorf("inboxfeed: reading the Morning brief's dates: %w", err)
	}
	if !oldest.Valid {
		return nil, false, nil
	}
	bound, planBound, args := " WHERE date >= ?", " WHERE plan_date >= ?", []any{oldest.String}
	if before != "" {
		bound, planBound, args = bound+" AND date < ?", planBound+" AND plan_date < ?", append(args, before)
	}
	args = slices.Concat(args, args, args, args)
	err = eachRow(ctx, tx, `SELECT d.date,
			b.id IS NOT NULL, b.read_at IS NULL, COALESCE(b.created_at, ''), COALESCE(b.attention, '[]'),
			COALESCE(b.your_day, '[]'), p.id, COALESCE(p.generated_at, '')
		FROM (SELECT date FROM briefings`+bound+` UNION SELECT plan_date FROM day_plans`+planBound+`) d
		LEFT JOIN (SELECT id, date, read_at, created_at, attention, your_day,
				ROW_NUMBER() OVER (PARTITION BY date ORDER BY created_at DESC, id DESC) AS pick
			FROM briefings`+bound+`) b ON b.date = d.date AND b.pick = 1
		LEFT JOIN (SELECT id, plan_date, generated_at, ROW_NUMBER() OVER (PARTITION BY plan_date ORDER BY id DESC) AS pick
			FROM day_plans`+planBound+`) p ON p.plan_date = d.date AND p.pick = 1
		ORDER BY d.date DESC`, args, func(rows *sql.Rows) error {
		var dd day
		var created, generated string
		var plan sql.NullInt64
		if err := rows.Scan(&dd.Date, &dd.HasBriefing, &dd.Unread, &created, &dd.attentionJSON, &dd.yourDayJSON,
			&plan, &generated); err != nil {
			return err
		}
		dd.Unread = dd.HasBriefing && dd.Unread
		dd.HasPlan = plan.Valid
		switch {
		case dd.HasBriefing && !parseStamp(created).IsZero():
			dd.Stamp = parseStamp(created)
		case dd.HasPlan && !parseStamp(generated).IsZero():
			dd.Stamp = parseStamp(generated)
		default:
			// The date's own first instant in loc: parsed as a plain date,
			// never in loc, where a skipped midnight would move it a day early.
			dd.Stamp = time.Unix(0, 0).UTC()
			if t, err := time.Parse("2006-01-02", dd.Date); err == nil {
				dd.Stamp = localMidnight(t.Year(), t.Month(), t.Day(), loc)
			}
		}
		dd.Attention = attentionOf(dd.attentionJSON, dd.HasBriefing)
		if plan.Valid {
			dd.PlanItems = []api.LegacyItem{{ID: plan.Int64}} // the plan id, replaced below
		}
		out = append(out, dd)
		return nil
	})
	if err != nil {
		return nil, false, fmt.Errorf("inboxfeed: reading the Morning brief: %w", err)
	}
	if len(out) > n {
		out, more = out[:n], true
	}
	for i := range out {
		if !out[i].HasPlan {
			continue
		}
		planID := out[i].PlanItems[0].ID
		out[i].PlanItems = []api.LegacyItem{}
		// DayPlanQueries.fetchItems' order: the time blocks, then the backlog.
		err := eachRow(ctx, tx, `SELECT id, title, COALESCE(start_time, ''), COALESCE(end_time, ''), status = 'done',
				COALESCE(priority, ''), kind = 'timeblock'
			FROM day_plan_items WHERE day_plan_id = ?
			ORDER BY CASE kind WHEN 'timeblock' THEN 0 ELSE 1 END, order_index, id`, []any{planID},
			func(rows *sql.Rows) error {
				it := api.LegacyItem{RefKind: api.RefPlanItem, Date: out[i].Date}
				var priority, start, end string
				var timeblock bool
				if err := rows.Scan(&it.ID, &it.Title, &start, &end, &it.Done, &priority, &timeblock); err != nil {
					return err
				}
				if timeblock {
					out[i].Meetings++
				}
				// A time block's start and end; the screen models draw the
				// range in the client's zone.
				if at := parseStamp(start); !at.IsZero() {
					it.Stamp = formatStamp(at)
				}
				if at := parseStamp(end); !at.IsZero() {
					it.End = formatStamp(at)
				}
				it.High = priority == "high"
				out[i].PlanTotal++
				if it.Done {
					out[i].PlanDone++
				}
				out[i].PlanItems = append(out[i].PlanItems, it)
				return nil
			})
		if err != nil {
			return nil, false, fmt.Errorf("inboxfeed: reading the day plan of %s: %w", out[i].Date, err)
		}
	}
	return out, more, nil
}

// attentionOf is a briefing's attention items (Briefing.parsedAttention):
// none when the column is not a list of items with a text.
func attentionOf(raw string, has bool) []api.LegacyAttention {
	out := []api.LegacyAttention{}
	if !has {
		return out
	}
	items, _ := parseAttention(raw)
	for _, it := range items {
		out = append(out, api.LegacyAttention{Text: *it.Text, Reason: it.Reason, Priority: it.Priority,
			SourceType: it.SourceType, SourceID: string(it.SourceID)})
	}
	return out
}

// olderThanClearing reports whether news dated at came before the fresh start
// (cleared, whole Unix seconds; 0 = there was none). Its second is new, and
// so is a time that cannot be read: nothing is hidden on a guess.
func olderThanClearing(at time.Time, cleared int64) bool {
	return cleared != 0 && !at.IsZero() && at.Unix() < cleared
}

// readTracks reads Track my threads' tracks (TrackQueries.fetchInboxCards):
// the active ones, or the stopped (dismissed) ones newest stop first, which
// are never Older. cleared is the fresh start (olderThanClearing).
func readTracks(ctx context.Context, tx *sql.Tx, stopped bool, cleared int64) ([]track, error) {
	filter, order := "t.dismissed_at = ''", "t.has_updates DESC, t.updated_at DESC, t.id DESC"
	if stopped {
		filter, order = "t.dismissed_at != ''", "t.dismissed_at DESC, t.id DESC"
	}
	var out []track
	err := eachRow(ctx, tx, `SELECT t.id, t.text, t.priority, t.read_at IS NOT NULL AND t.has_updates = 0, t.updated_at,
			COALESCE((SELECT MAX(e.created_at) FROM track_events e WHERE e.track_id = t.id), ''),
			(SELECT COUNT(*) FROM track_events e WHERE e.track_id = t.id AND (e.read_at IS NULL OR e.read_at = '')),
			t.ball_on, COALESCE(t.linked_target_id, 0), t.origin = 'custom', t.created_at,
			CASE WHEN ? != 0 AND t.origin = 'custom' THEN COALESCE((SELECT MAX(d.created_at)
				FROM digests d, json_each(CASE WHEN json_valid(t.related_digest_ids) THEN t.related_digest_ids ELSE '[]' END) j
				WHERE d.id = j.value), '') ELSE '' END
		FROM tracks t WHERE `+filter+` ORDER BY `+order, []any{cleared}, func(rows *sql.Rows) error {
		var t track
		var read, custom bool
		var updated, event, created, digest string
		if err := rows.Scan(&t.ID, &t.Text, &t.Priority, &read, &updated, &event, &t.NewEvents,
			&t.BallOn, &t.LinkedTargetID, &custom, &created, &digest); err != nil {
			return err
		}
		t.Unread = !read || t.NewEvents > 0
		t.LastEventAt = laterOf(parseStamp(updated), parseStamp(event))
		t.NewsAt = t.LastEventAt
		if custom && cleared != 0 {
			// Every scan moves a watch's updated_at, news or not. What was
			// found and folded into it (FoldSourceRefsIntoTrack) writes no
			// event: its digest's time stands for it.
			t.NewsAt = laterOf(laterOf(parseStamp(created), parseStamp(event)), parseStamp(digest))
		}
		t.Older = !stopped && olderThanClearing(t.NewsAt, cleared)
		// The epoch stands for a time that cannot be read.
		for _, at := range []*time.Time{&t.LastEventAt, &t.NewsAt} {
			if at.Before(time.Unix(0, 0)) {
				*at = time.Unix(0, 0).UTC()
			}
		}
		out = append(out, t)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("inboxfeed: reading the tracks: %w", err)
	}
	return out, nil
}

// laterOf is the later of a and b.
func laterOf(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// readIdeas reads Idea finder's registry (IdeaQueries.fetchInboxRegistry);
// cleared is the fresh start (olderThanClearing).
func readIdeas(ctx context.Context, tx *sql.Tx, cleared int64) ([]idea, error) {
	var out []idea
	err := eachRow(ctx, tx, `SELECT id, kind, status, title, essence, chat_born, updated_at,
			(status = 'proposed' OR needs_review = 1) AND (kind != 'decision' OR chat_born = 1)
		FROM ideas WHERE kind IN ('idea', 'note', 'decision') AND status != 'merged'
		ORDER BY updated_at DESC, id DESC`, nil, func(rows *sql.Rows) error {
		var i idea
		var updated string
		if err := rows.Scan(&i.ID, &i.Kind, &i.Status, &i.Title, &i.Essence, &i.ChatBorn, &updated,
			&i.AwaitsVerdict); err != nil {
			return err
		}
		i.UpdatedAt = parseStamp(updated)
		i.Older = olderThanClearing(i.UpdatedAt, cleared)
		out = append(out, i)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("inboxfeed: reading the ideas: %w", err)
	}
	return out, nil
}

// messagesOf is items (the Messages entry's, InboxQueries.fetchOpenMessages,
// or the folded ones) with each row's words (InboxListRow: messageTitle,
// messageSource without its time).
func messagesOf(ctx context.Context, tx *sql.Tx, items []db.OpenInboxItem, now time.Time) ([]message, error) {
	out := make([]message, 0, len(items))
	for _, it := range items {
		mentions, _ := db.ParseInboxMentions(it.Mentions)
		accumulated := len(mentions)+it.MentionsEarlier > 1
		m := message{ID: int64(it.ID), WhyMatters: it.WhyMatters, Priority: it.Priority, Unread: it.ReadAt == "",
			Top: it.RuleAction == inboxrules.ActionTop, Rule: it.RuleLabel}
		m.Stamp = parseStamp(it.At)
		if m.Stamp.IsZero() {
			m.Stamp = now.UTC()
		}
		m.Title = messageTitle(it.InboxItem, mentions, accumulated)
		who := it.SenderName
		switch {
		case strings.HasPrefix(it.TriggerType, "jira_") || strings.HasPrefix(it.TriggerType, "linear_"):
			who = it.ChannelID
		case it.TriggerType == "email_received":
			who = it.SenderUserID
		case accumulated:
			names, err := userNames(ctx, tx, mentions)
			if err != nil {
				return nil, err
			}
			who = db.InboxMentionSenders(mentions, names)
		}
		var parts []string
		for _, p := range []string{who, messageWhere(it)} {
			if p != "" {
				parts = append(parts, p)
			}
		}
		m.Source = strings.Join(parts, " · ")
		if m.Source == "" {
			m.Source = "Message"
		}
		out = append(out, m)
	}
	return out, nil
}

// messageTitle is InboxListRow.messageTitle: a folded item's count, else
// its text's first line (a mail's without its subject).
func messageTitle(it db.InboxItem, mentions []db.InboxMention, accumulated bool) string {
	if accumulated {
		return db.InboxMentionCountLabel(mentions, it.MentionsEarlier)
	}
	text := it.Snippet
	if it.TriggerType == "email_received" {
		if _, after, ok := strings.Cut(text, " — "); ok {
			text = after
		}
	}
	// Swift's split(whereSeparator: \.isNewline) drops empty lines.
	lines := strings.FieldsFunc(text, func(r rune) bool {
		switch r {
		case '\n', '\r', '\v', '\f', 0x85, 0x2028, 0x2029:
			return true
		}
		return false
	})
	if len(lines) == 0 || lines[0] == "" {
		return "Message"
	}
	return lines[0]
}

// messageWhere is HomeFeedQueries.whereText.
func messageWhere(it db.OpenInboxItem) string {
	switch it.TriggerType {
	case "jira_assigned", "linear_assigned":
		return "assigned to you"
	case "jira_comment_mention", "linear_comment_mention":
		return "mentioned you"
	case "email_received":
		subject, _, _ := strings.Cut(it.Snippet, " — ")
		return subject
	case "mention", "thread_reply", "reaction":
		if it.ChannelName != "" {
			return "#" + it.ChannelName
		}
	}
	return ""
}

// userNames are the best names of mentions' senders that have a user row.
func userNames(ctx context.Context, tx *sql.Tx, mentions []db.InboxMention) (map[string]string, error) {
	names := map[string]string{}
	for _, m := range mentions {
		if _, ok := names[m.SenderID]; ok {
			continue
		}
		var name string
		err := tx.QueryRowContext(ctx, `SELECT COALESCE(NULLIF(display_name, ''), NULLIF(real_name, ''), NULLIF(name, ''), id)
			FROM users WHERE id = ?`, m.SenderID).Scan(&name)
		if err != nil && err != sql.ErrNoRows {
			return nil, fmt.Errorf("inboxfeed: reading a sender's name: %w", err)
		}
		names[m.SenderID] = name
	}
	return names, nil
}

// readBriefs reads the thread briefs applied in the last 24 hours, newest
// first (AgentActionQueries.fetchExecutedBriefs).
func readBriefs(ctx context.Context, tx *sql.Tx, now time.Time) ([]db.AgentAction, error) {
	var out []db.AgentAction
	since := now.Add(-briefWindow).UTC().Format(stampLayout)
	err := eachRow(ctx, tx, `SELECT `+db.AgentActionColumns+` FROM agent_actions
		WHERE tool = ? AND status = 'applied' AND applied_at >= ?
		  AND (context_type IS NOT 'project' OR external = 1) AND NOT (surface = 'inbox' AND tool = 'apply_track_action')
		ORDER BY applied_at DESC, id DESC`, []any{toolBriefContext, since}, func(rows *sql.Rows) error {
		a, err := db.ScanAgentAction(rows)
		if err != nil {
			return err
		}
		out = append(out, *a)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("inboxfeed: reading the thread briefs: %w", err)
	}
	return out, nil
}

// legacyCards are the root's legacy entries, each stamped with its own
// time (InboxFolderEntries.legacy): the Morning brief's root card with its
// History (today's, today's placeholder, or the newest day while unread)
// and the day the client has open, Track my threads while a
// track exists (stopped ones included), Idea finder while an idea exists
// or its built-in is indexed, Messages while it stands in for Waiting for
// me and has a message, Watchman's morning journal once Watchman was turned
// on, at its newest item's time, and each thread brief applied in the last
// 24 hours at its own applied time (the Mac lists each as a root entry).
// None waits on the owner (Card.Waiting 0).
func (s *snapshot) legacyCards(folder int64) []api.Card {
	l := s.legacy
	var out []api.Card
	for _, d := range l.rootDays() {
		history := []api.BriefDay{}
		more := false
		if d.Date == l.root {
			for _, h := range l.history {
				history = append(history, briefDay(h))
			}
			more = l.historyMore
		}
		out = append(out, dayCard(d, l.today, folder, history, more))
	}
	if c, ok := tracksCard(l, folder); ok {
		out = append(out, c)
	}
	if len(l.ideas) > 0 || l.ideaFinder {
		out = append(out, ideasCard(l, folder))
	}
	if s.waitingForMe.standIn && len(l.messages) > 0 {
		out = append(out, messagesCard(l, folder, s.refState))
	}
	if l.watchman != nil {
		out = append(out, watchmanCard(*l.watchman, l.now, folder))
	}
	for _, b := range l.briefs {
		out = append(out, threadBriefCard(b, folder))
	}
	return out
}

// rootDays are the Morning brief days listed in the root: the root day
// (today's, its placeholder, or the newest day while unread) and the day
// the client has open, newest first.
func (l legacy) rootDays() []day {
	out := slices.Clone(l.days)
	if l.placeholder {
		out = append(out, day{Date: l.today, Stamp: l.startOfDay})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Stamp.After(out[j].Stamp) })
	return out
}

func legacyCard(id string, folder int64, title, source, preview string, at time.Time, unread bool,
	section api.LegacySection,
) api.Card {
	if section.Items == nil {
		section.Items = []api.LegacyItem{}
	}
	if section.Attention == nil {
		section.Attention = []api.LegacyAttention{}
	}
	if section.History == nil {
		section.History = []api.BriefDay{}
	}
	return api.Card{ID: id, FolderID: folder, CardKind: api.CardLegacy, Title: title, SourceLine: source,
		Preview: preview, Stamp: formatStamp(at), Unread: unread, Priority: "medium",
		Actions: []api.CardAction{}, RefFacts: []api.RefFacts{}, Legacy: &section}
}

// dayCard is a Morning brief day (InboxFolderEntries.row's legacyDay):
// "Morning brief", "today" on today's, "Your day · Wed 22 Oct"; its plan
// items and attention list; history is its History page (the root card's
// only) and more whether an older page exists; its DayTitle is briefDay's
// title, so the list row and History name a day alike, except that today's
// says what its short brief does (shortDayTitle).
func dayCard(d day, today string, folder int64, history []api.BriefDay, more bool) api.Card {
	preview := ""
	if d.Date == today {
		preview = "today"
	}
	source := "Your day · " + d.Date
	if t, err := time.Parse("2006-01-02", d.Date); err == nil {
		source = "Your day · " + t.Format("Mon 2 Jan")
	}
	title := briefDay(d).Title
	if short := shortDayTitle(d.Short); d.Date == today && short != "" {
		title = short
	}
	card := legacyCard(BriefCardID(d.Date), folder, "Morning brief", source, preview, d.Stamp, d.Unread,
		api.LegacySection{Kind: api.LegacyMorningBrief, Items: d.PlanItems, Attention: d.Attention,
			History: history, HistoryMore: more, DayTitle: title, Short: d.Short})
	// Each plan item's facts, in item order: the phone's rows (Check,
	// Uncheck, its row screen) read them, as on any card's rows.
	card.RefFacts = planItemFacts(d.PlanItems)
	return card
}

// planItemFacts are a day's plan items as row facts, built as every card's
// are (refState.refFacts): each shown — it was read off day_plan_items with
// its day —, none waiting (a brief day counts nothing), with its title.
func planItemFacts(items []api.LegacyItem) []api.RefFacts {
	st := refState{shown: map[ref]bool{}, waits: map[ref]bool{}, links: map[ref]string{}, rows: map[ref]api.RefFacts{}}
	refs := make([]ref, 0, len(items))
	texts := make(map[ref]rowText, len(items))
	for _, it := range items {
		r := ref{Kind: api.RefPlanItem, ID: it.ID}
		st.shown[r] = true
		refs = append(refs, r)
		texts[r] = rowText{Title: it.Title, Subtitle: it.Subtitle}
	}
	return st.refFacts(refs, texts)
}

// briefDay is a day of the brief card's History. Its title is the day in
// one line: the plan's time blocks ("2 meetings", day_plan_items.kind) and the attention items
// marked high ("1 urgent"), or "Your day" with neither.
func briefDay(d day) api.BriefDay {
	meetings, urgent := d.Meetings, 0
	for _, a := range d.Attention {
		if a.Priority == "high" {
			urgent++
		}
	}
	var parts []string
	switch meetings {
	case 0:
	case 1:
		parts = append(parts, "1 meeting")
	default:
		parts = append(parts, countLine(meetings, "meetings"))
	}
	if urgent > 0 {
		parts = append(parts, countLine(urgent, "urgent"))
	}
	title := "Your day"
	if len(parts) > 0 {
		title = strings.Join(parts, " · ")
	}
	return api.BriefDay{Date: d.Date, Stamp: formatStamp(d.Stamp), Unread: d.Unread, Title: title}
}

// olderIdeasToJudge is how many ideas awaiting a verdict are Older: no count
// has them.
func (l legacy) olderIdeasToJudge() int {
	n := 0
	for _, i := range l.ideas {
		if i.Older && i.AwaitsVerdict {
			n++
		}
	}
	return n
}

// onlyOlder reports whether card c has older rows and, besides stopped
// tracks, no others.
func onlyOlder(c api.Card) bool {
	if c.Legacy == nil {
		return false
	}
	older := false
	for _, it := range c.Legacy.Items {
		if !it.Older && !it.Stopped {
			return false
		}
		older = older || it.Older
	}
	return older
}

// tracksCard is Track my threads: "N unread" over the active tracks that are
// not Older, its time the newest track's (stopped ones included); the active
// tracks newest first, then the stopped ones flagged, then the older ones.
func tracksCard(l legacy, folder int64) (api.Card, bool) {
	if len(l.tracks)+len(l.stoppedTracks) == 0 {
		return api.Card{}, false
	}
	var at time.Time
	unread := 0
	sorted := append([]track{}, l.tracks...)
	for _, t := range append(append([]track{}, l.tracks...), l.stoppedTracks...) {
		at = laterOf(at, t.NewsAt)
	}
	for _, t := range l.tracks {
		if t.Unread && !t.Older {
			unread++
		}
	}
	sort.SliceStable(sorted, func(i, j int) bool {
		if !sorted[i].NewsAt.Equal(sorted[j].NewsAt) {
			return sorted[i].NewsAt.After(sorted[j].NewsAt)
		}
		return sorted[i].ID < sorted[j].ID
	})
	items := make([]api.LegacyItem, 0, len(l.tracks)+len(l.stoppedTracks))
	var older []api.LegacyItem
	for _, t := range sorted {
		if t.Older {
			older = append(older, trackItem(t, false))
		} else {
			items = append(items, trackItem(t, false))
		}
	}
	for _, t := range l.stoppedTracks {
		items = append(items, trackItem(t, true))
	}
	items = append(items, older...)
	return legacyCard(TracksCardID, folder, "Track my threads", "", countLine(unread, "unread"), at, unread > 0,
		api.LegacySection{Kind: api.LegacyTracks, Items: items}), true
}

// trackItem is a track's row. An older one has no unread mark: neither the
// dot nor "N new".
func trackItem(t track, stopped bool) api.LegacyItem {
	preview := ""
	if t.NewEvents > 0 && !t.Older {
		preview = strconv.Itoa(t.NewEvents) + " new"
	}
	return api.LegacyItem{RefKind: api.RefTrack, ID: t.ID, Title: t.Text, Subtitle: "Track", Preview: preview,
		Stamp: formatStamp(t.NewsAt), Unread: t.Unread && !t.Older, High: t.Priority == "high", Stopped: stopped, Older: t.Older}
}

// ideasCard is Idea finder: "N to judge", its time the newest idea's; the
// ideas awaiting a verdict first, then the rest newest first, then the older
// ones, judged or not, which "to judge" leaves out.
func ideasCard(l legacy, folder int64) api.Card {
	var at time.Time
	var decide, rest, older []idea
	for _, i := range l.ideas {
		at = laterOf(at, i.UpdatedAt)
		switch {
		case i.Older:
			older = append(older, i)
		case i.AwaitsVerdict:
			decide = append(decide, i)
		default:
			rest = append(rest, i)
		}
	}
	for _, list := range [][]idea{rest, older} {
		sort.SliceStable(list, func(a, b int) bool {
			if !list[a].UpdatedAt.Equal(list[b].UpdatedAt) {
				return list[a].UpdatedAt.After(list[b].UpdatedAt)
			}
			return list[a].ID < list[b].ID
		})
	}
	items := make([]api.LegacyItem, 0, len(l.ideas))
	for _, i := range slices.Concat(decide, rest, older) {
		items = append(items, api.LegacyItem{RefKind: api.RefIdea, ID: i.ID, Title: i.Title, Subtitle: ideaSource(i),
			Preview: i.Essence, Stamp: formatStamp(i.UpdatedAt), Unread: i.AwaitsVerdict && !i.Older, Older: i.Older})
	}
	return legacyCard(IdeasCardID, folder, "Idea finder", "", countLine(len(decide), "to judge"), at, len(decide) > 0,
		api.LegacySection{Kind: api.LegacyIdeas, Items: items})
}

// ideaSource is InboxListRow.ideaSource: "Idea · proposed", "Decision ·
// not now", "… · Chat" for one born in a chat.
func ideaSource(i idea) string {
	kind := i.Kind
	if kind != "" {
		kind = strings.ToUpper(kind[:1]) + kind[1:]
	}
	line := kind + " · " + strings.ReplaceAll(i.Status, "_", " ")
	if i.ChatBorn {
		return line + " · Chat"
	}
	return line
}

// messagesCard is the Messages entry: "N waiting", "Mentions, DMs and
// replies", unread while one message is; its time the newest message's;
// the messages newest first, the ones a rule raises before the rest.
func messagesCard(l legacy, folder int64, st refState) api.Card {
	msgs := append([]message{}, l.messages...)
	var at time.Time
	unread := false
	for _, m := range msgs {
		if m.Stamp.After(at) {
			at = m.Stamp
		}
		unread = unread || m.Unread
	}
	sort.SliceStable(msgs, func(i, j int) bool {
		if msgs[i].Top != msgs[j].Top {
			return msgs[i].Top
		}
		if !msgs[i].Stamp.Equal(msgs[j].Stamp) {
			return msgs[i].Stamp.After(msgs[j].Stamp)
		}
		return msgs[i].ID < msgs[j].ID
	})
	items := make([]api.LegacyItem, 0, len(msgs))
	refs := make([]ref, 0, len(msgs))
	for _, m := range msgs {
		items = append(items, api.LegacyItem{RefKind: api.RefInboxItem, ID: m.ID, Title: m.Title, Subtitle: m.Source,
			Preview: m.WhyMatters, Stamp: formatStamp(m.Stamp), Unread: m.Unread, High: m.Priority == "high"})
		refs = append(refs, ref{Kind: api.RefInboxItem, ID: m.ID})
	}
	card := legacyCard(MessagesCardID, folder, "Messages", "Mentions, DMs and replies",
		strconv.Itoa(len(msgs))+" waiting", at, unread, api.LegacySection{Kind: api.LegacyMessages, Items: items})
	// Each item's facts, in item order: the Mac's Reply… reads them, as on an artifact's rows.
	card.RefFacts = st.refFacts(refs, nil)
	return card
}

// threadBriefCard is one brief the `:brief:` reaction made in the last 24
// hours (InboxFolderEntries.row's brief): titled by its reason ("Thread
// brief" without one), a result — never unread, never counted — at its
// applied time, with the brief as its one legacy item.
func threadBriefCard(b db.AgentAction, folder int64) api.Card {
	applied := parseStamp(b.AppliedAt)
	title := b.Reason
	if title == "" {
		title = "Thread brief"
	}
	item := api.LegacyItem{RefKind: api.RefAction, ID: b.ID, Title: title, Subtitle: "Thread brief",
		Preview: strings.Join(summaryLines(b.Tool, jsonObject(b.ArgsJSON), b.ArgsJSON, jsonObject(b.ResultJSON)), "\n"),
		Stamp:   formatStamp(applied)}
	return legacyCard(ThreadBriefCardID(b.ID), folder, title, "Thread brief", "", applied, false,
		api.LegacySection{Kind: api.LegacyThreadBriefs, Items: []api.LegacyItem{item}})
}

// watchmanCard is Watchman's morning journal: "Watchman", "N waiting"
// (unread while one waits, never counted in the folder's count), and its
// newest night — "Tonight · 14 decided · 2 unsure", "Night of 16 Nov · 3
// decided" — or no line before the first item. The journal is its own
// pane, so the card carries no items.
func watchmanCard(w db.WatchmanJournalSummary, now time.Time, folder int64) api.Card {
	night := ""
	if !w.NightStart.IsZero() {
		night = "Night of " + w.NightStart.Format("2 Jan")
		if w.NightStart.Equal(db.WatchmanNightStart(now, now.Location())) {
			night = "Tonight"
		}
		night += " · " + strconv.Itoa(w.Decided) + " decided"
		if w.Unsure > 0 {
			night += " · " + strconv.Itoa(w.Unsure) + " unsure"
		}
	}
	return legacyCard(WatchmanCardID, folder, "Watchman", night, countLine(w.Waiting, "waiting"), w.UpdatedAt,
		w.Waiting > 0, api.LegacySection{Kind: api.LegacyWatchman})
}

// countLine is "<n> <what>", or "" for none.
func countLine(n int, what string) string {
	if n == 0 {
		return ""
	}
	return strconv.Itoa(n) + " " + what
}
