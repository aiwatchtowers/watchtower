package inbox

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/caldav"
	"watchtower/internal/db"
	"watchtower/internal/freshstart"
)

const freshMe = "me@example.com"

// freshInbox is a database whose Inbox is cleared at T, an hour ago, with one
// account of every source. The watermark is two hours before T.
type freshInbox struct {
	t                         *testing.T
	d                         *db.DB
	p                         *Pipeline
	T                         time.Time
	google, imap, caldav, ics int64
	linear                    int64
}

func newFreshInbox(t *testing.T) *freshInbox {
	t.Helper()
	f := &freshInbox{t: t, d: newTestDB(t), T: time.Now().Add(-time.Hour).Truncate(time.Second)}
	seedWorkspaceAndUser(t, f.d, "1:U_ME")
	f.p = New(f.d, testConfig(), nil, log.New(io.Discard, "", 0))
	f.p.SetOwner(db.Owner{ID: "1:U_ME", SlackUserID: "1:U_ME", Email: freshMe, JiraAccountID: "atl-me", LinearUserIDs: []string{"lin-me"}})
	insertChannel(t, f.d, "1:C1", "public")
	db.SeedTestJiraAccount(t, f.d)
	var err error
	f.google, err = f.d.CreateGoogleAccount(db.GoogleAccount{Email: freshMe, GmailEnabled: true})
	require.NoError(t, err)
	f.imap = seedImapAccount(t, f.d, freshMe, "INBOX")
	f.caldav, err = f.d.CreateCalendarAccount(db.CalendarAccount{Provider: "caldav", Username: "u", URL: "https://dav.example.com/"})
	require.NoError(t, err)
	f.ics, err = f.d.CreateCalendarAccount(db.CalendarAccount{Provider: "ics", LabelHint: "feed.example.com"})
	require.NoError(t, err)
	f.linear = linearTestAccount(t, f.d)
	require.NoError(t, f.d.UpsertCalendar(f.google, db.CalendarCalendar{ID: "team", Name: "Team", IsSelected: true}))
	for _, id := range []string{f.caldavID(), f.icsID()} {
		require.NoError(t, f.d.UpsertCalendar(0, db.CalendarCalendar{ID: id, Name: id, IsSelected: true}))
	}
	f.watermark(f.T.Add(-2 * time.Hour))
	return f
}

func (f *freshInbox) caldavID() string { return fmt.Sprintf("caldav:%d", f.caldav) }
func (f *freshInbox) icsID() string    { return fmt.Sprintf("ics:%d", f.ics) }

func (f *freshInbox) exec(query string, args ...any) {
	f.t.Helper()
	_, err := f.d.Exec(query, args...)
	require.NoError(f.t, err)
}

func (f *freshInbox) watermark(at time.Time) {
	f.t.Helper()
	require.NoError(f.t, f.d.SetInboxLastProcessedTS(float64(at.Unix())))
}

func iso(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// clear is the fresh start at T: remember what is stored, delete the items.
// ownerEmails are the owner's addresses known at T.
func (f *freshInbox) clear(ownerEmails ...string) {
	f.t.Helper()
	var recs []freshstart.Record
	read := func(query string, scan func(row func(...any) error) freshstart.Record) {
		rows, err := f.d.Query(query)
		require.NoError(f.t, err)
		defer rows.Close()
		for rows.Next() {
			recs = append(recs, scan(func(dst ...any) error { return rows.Scan(dst...) }))
		}
		require.NoError(f.t, rows.Err())
	}
	read(`SELECT account_id, id FROM gmail_messages`, func(row func(...any) error) freshstart.Record {
		r := freshstart.Record{Source: freshstart.SourceGoogle, Kind: freshstart.KindMail}
		require.NoError(f.t, row(&r.AccountID, &r.Ref))
		return r
	})
	read(`SELECT m.account_id, m.uidvalidity, a.folder, m.uid FROM imap_messages m JOIN email_accounts a ON a.id = m.account_id`,
		func(row func(...any) error) freshstart.Record {
			r := freshstart.Record{Source: freshstart.SourceImap, Kind: freshstart.KindMail}
			var validity, uid int64
			var folder string
			require.NoError(f.t, row(&r.AccountID, &validity, &folder, &uid))
			r.Ref = freshstart.ImapRef(validity, folder, uid)
			return r
		})
	read(`SELECT e.id, e.calendar_id, c.account_id, e.start_time, e.end_time, e.event_status, e.is_all_day, e.attendees
		FROM calendar_events e JOIN calendar_calendars c ON c.id = e.calendar_id`, func(row func(...any) error) freshstart.Record {
		r := freshstart.Record{Kind: freshstart.KindEvent}
		var calendarID, attendees string
		var account *int64
		var e freshstart.Event
		require.NoError(f.t, row(&r.Ref, &calendarID, &account, &e.Start, &e.End, &e.Status, &e.AllDay, &attendees))
		var as []calAttendee
		require.NoError(f.t, json.Unmarshal([]byte(attendees), &as))
		for _, a := range as {
			e.Attendees = append(e.Attendees, a.Email)
		}
		r.Source, r.AccountID = freshstart.EventAccount(calendarID, account)
		r.Version = freshstart.EventVersion(e, ownerEmails)
		return r
	})
	for _, q := range []struct {
		source string
		kind   freshstart.Kind
		query  string
	}{
		{freshstart.SourceJira, freshstart.KindIssue, `SELECT account_id, key, updated_at FROM jira_issues`},
		{freshstart.SourceLinear, freshstart.KindIssue, `SELECT account_id, id, updated_at FROM linear_issues`},
		{freshstart.SourceJira, freshstart.KindComment, `SELECT account_id, id, '' FROM jira_comments`},
		{freshstart.SourceLinear, freshstart.KindComment, `SELECT account_id, id, '' FROM linear_comments`},
	} {
		read(q.query, func(row func(...any) error) freshstart.Record {
			r := freshstart.Record{Source: q.source, Kind: q.kind}
			require.NoError(f.t, row(&r.AccountID, &r.Ref, &r.Version))
			return r
		})
	}
	for _, r := range recs {
		f.exec(`INSERT INTO inbox_fresh_seen (source, account_id, kind, ref, version) VALUES (?, ?, ?, ?, ?)`,
			r.Source, r.AccountID, string(r.Kind), r.Ref, r.Version)
	}
	f.exec(`DELETE FROM inbox_items`)
	f.exec(`UPDATE inbox_setup SET fresh_start = 'done', fresh_start_at = ?`, f.T.Unix())
}

// items runs one Inbox pass and counts the items it made.
func (f *freshInbox) items() int {
	f.t.Helper()
	created, _, err := f.p.Run(context.Background())
	require.NoError(f.t, err)
	return created
}

func (f *freshInbox) wants(want int, why string) {
	f.t.Helper()
	assert.Equal(f.t, want, f.items(), why)
}

// message stores a Slack mention of the owner.
func (f *freshInbox) message(posted time.Time, syncedAt float64, thread, text string) {
	f.t.Helper()
	require.NoError(f.t, f.d.UpsertMessage(db.Message{ChannelID: "1:C1", TS: fmt.Sprintf("%d.000100", posted.Unix()),
		UserID: "1:U_BOB", Text: text, SyncedAt: syncedAt,
		ThreadTS: nullString(thread)}))
}

func nullString(s string) sql.NullString { return sql.NullString{String: s, Valid: s != ""} }

type freshEvent struct {
	id, calendar, title string
	start, end          time.Time
	status              string
	attendees           string
	updated, synced     time.Time
}

// event is an unanswered invitation of the owner for tomorrow.
func (f *freshInbox) event(id, calendar string, updated, synced time.Time) freshEvent {
	start := f.T.Add(24 * time.Hour)
	return freshEvent{id: id, calendar: calendar, title: "Review", start: start, end: start.Add(time.Hour), status: "confirmed",
		attendees: `[{"email":"me@example.com","response_status":"needsAction"}]`, updated: updated, synced: synced}
}

func (f *freshInbox) store(e freshEvent) {
	f.t.Helper()
	require.NoError(f.t, f.d.UpsertCalendarEvent(db.CalendarEvent{ID: e.id, CalendarID: e.calendar, Title: e.title,
		StartTime: iso(e.start), EndTime: iso(e.end), Attendees: e.attendees, EventStatus: e.status, RawJSON: "{}",
		UpdatedAt: iso(e.updated)}, iso(e.synced)))
}

// freshSource stores one record of a source that makes one Inbox item: dated
// is when it happened, stored when the sync wrote it. forget deletes the row.
type freshSource struct {
	name   string
	put    func(f *freshInbox, dated, stored time.Time)
	forget string
}

func freshSources() []freshSource {
	event := func(id string, calendar func(*freshInbox) string) func(*freshInbox, time.Time, time.Time) {
		return func(f *freshInbox, dated, stored time.Time) {
			cal := calendar(f)
			f.store(f.event(cal+id, cal, dated, stored))
		}
	}
	return []freshSource{
		{"slack", func(f *freshInbox, dated, stored time.Time) {
			synced := float64(stored.Unix())
			if stored.Sub(dated) > 24*time.Hour {
				synced = float64(dated.Unix()) // what the sync writes for a late message
			}
			f.message(dated, synced, "", "<@U_ME> please look at this one")
		}, `DELETE FROM messages`},
		{"gmail", func(f *freshInbox, dated, stored time.Time) {
			require.NoError(f.t, f.d.UpsertGmailMessage(f.google, db.GmailMessage{ID: "m1", ThreadID: "t1", FromEmail: "bob@example.com",
				Subject: "Hi", ToJSON: `["me@example.com"]`, CcJSON: `[]`, InternalDate: iso(dated), SyncedAt: iso(stored)}))
		}, `DELETE FROM gmail_messages`},
		{"imap", func(f *freshInbox, dated, stored time.Time) {
			require.NoError(f.t, f.d.UpsertImapMessage(db.ImapMessage{AccountID: f.imap, UID: 41, UIDValidity: 7, FromEmail: "bob@example.com",
				Subject: "Hi", ToJSON: `["me@example.com"]`, CcJSON: `[]`, InternalDate: iso(dated)}, iso(stored)))
		}, `DELETE FROM imap_messages`},
		{"google calendar", event("ev1", func(*freshInbox) string { return "team" }), `DELETE FROM calendar_events`},
		{"caldav", event(":ev1", (*freshInbox).caldavID), `DELETE FROM calendar_events`},
		{"ics", event(":ev1", (*freshInbox).icsID), `DELETE FROM calendar_events`},
		{"jira issue", func(f *freshInbox, dated, _ time.Time) {
			f.exec(`DELETE FROM jira_issues`)
			seedJiraIssue(f.t, f.d, "DEMO-1", "atl-me", dated)
		}, `DELETE FROM jira_issues`},
		{"jira comment", func(f *freshInbox, dated, _ time.Time) { f.jiraComment("ping [~atl-me]", dated, dated) }, `DELETE FROM jira_comments`},
		{"linear issue", func(f *freshInbox, dated, _ time.Time) { seedLinearIssue(f.t, f.d, "ENG-1", "lin-me", dated) }, `DELETE FROM linear_issues`},
		{"linear comment", func(f *freshInbox, dated, _ time.Time) { f.linearComment("ping", dated, dated) }, `DELETE FROM linear_comments`},
	}
}

func (f *freshInbox) jiraComment(body string, created, updated time.Time) {
	f.t.Helper()
	require.NoError(f.t, f.d.UpsertJiraComments([]db.JiraComment{{AccountID: 1, IssueKey: "DEMO-2", ID: "10001", Author: "Bob",
		AuthorAccountID: "atl-bob", BodyText: body, CreatedAt: db.FormatJiraTime(created), UpdatedAt: db.FormatJiraTime(updated)}}))
}

func (f *freshInbox) linearComment(body string, created, updated time.Time) {
	f.t.Helper()
	seedLinearIssue(f.t, f.d, "ENG-2", "lin-bob", created)
	require.NoError(f.t, f.d.UpsertLinearComment(db.LinearComment{AccountID: f.linear, ID: "c1", IssueID: "id-ENG-2", IssueKey: "ENG-2",
		AuthorID: "lin-bob", BodyText: body, MentionedUserIDs: []string{"lin-me"},
		CreatedAt: db.FormatJiraTime(created), UpdatedAt: db.FormatJiraTime(updated)}))
}

// TestFreshStart_OldThingsStayGone (spec §1.7, P12): what was stored before
// the Inbox was cleared makes no item again, and what was not stored by then
// makes one, however old it is.
func TestFreshStart_OldThingsStayGone(t *testing.T) {
	for _, src := range freshSources() {
		t.Run(src.name, func(t *testing.T) {
			t.Run("control: no fresh start", func(t *testing.T) {
				f := newFreshInbox(t)
				src.put(f, f.T.Add(-30*time.Minute), f.T.Add(-20*time.Minute))
				f.wants(1, "the fixture makes an item")
			})
			t.Run("stored before", func(t *testing.T) {
				f := newFreshInbox(t)
				src.put(f, f.T.Add(-30*time.Minute), f.T.Add(-20*time.Minute))
				f.clear(freshMe)
				f.wants(0, "seen before the clearing")
				src.put(f, f.T.Add(-30*time.Minute), f.T.Add(5*time.Minute))
				f.watermark(f.T.Add(-2 * time.Hour))
				f.wants(0, "synced again after it")
			})
			t.Run("dated before, stored after", func(t *testing.T) {
				f := newFreshInbox(t)
				f.clear(freshMe)
				src.put(f, f.T.Add(-30*time.Minute), f.T.Add(5*time.Minute))
				f.wants(1, "never shown")
			})
			t.Run("the same behind a frozen watermark", func(t *testing.T) {
				f := newFreshInbox(t)
				f.watermark(f.T.AddDate(0, 0, -5))
				f.clear(freshMe)
				src.put(f, f.T.AddDate(0, 0, -3), f.T.Add(5*time.Minute))
				f.wants(1, "never shown")
			})
			t.Run("deleted and stored again", func(t *testing.T) {
				f := newFreshInbox(t)
				src.put(f, f.T.Add(-30*time.Minute), f.T.Add(-20*time.Minute))
				f.clear(freshMe)
				f.exec(src.forget)
				src.put(f, f.T.Add(-30*time.Minute), f.T.Add(5*time.Minute))
				want := 0
				if src.name == "slack" {
					want = 1 // accepted: Slack rows are not remembered one by one
				}
				f.wants(want, "stored again")
			})
		})
	}
}

func TestFreshStart_SlackNewInAnOldThread(t *testing.T) {
	f := newFreshInbox(t)
	root := f.T.Add(-30 * time.Minute)
	rootTS := fmt.Sprintf("%d.000100", root.Unix())
	require.NoError(t, f.d.UpsertMessage(db.Message{ChannelID: "1:C1", TS: rootTS, UserID: "1:U_ME", Text: "my question",
		ThreadTS: nullString(rootTS), SyncedAt: float64(f.T.Add(-29 * time.Minute).Unix())}))
	f.message(root.Add(time.Minute), float64(f.T.Add(-28*time.Minute).Unix()), rootTS, "an old answer")
	f.clear(freshMe)
	f.wants(0, "the old answer")
	f.message(f.T.Add(10*time.Minute), float64(f.T.Add(11*time.Minute).Unix()), rootTS, "a new answer")
	f.watermark(f.T.Add(-2 * time.Hour))
	f.wants(1, "a new answer in an old thread")
	items, err := f.d.GetInboxItems(db.InboxFilter{})
	require.NoError(t, err)
	require.Len(t, items, 1)
	assert.Contains(t, items[0].Snippet, "a new answer")
}

// Reactions carry no storing time, so they are not checked (C72).
func TestFreshStart_SlackNewReaction(t *testing.T) {
	f := newFreshInbox(t)
	ts := fmt.Sprintf("%d.000100", f.T.Add(-30*time.Minute).Unix())
	require.NoError(t, f.d.UpsertMessage(db.Message{ChannelID: "1:C1", TS: ts, UserID: "1:U_ME", Text: "my note",
		SyncedAt: float64(f.T.Add(-29 * time.Minute).Unix())}))
	f.clear(freshMe)
	f.wants(0, "nothing yet")
	f.exec(`INSERT INTO reactions (channel_id, message_ts, user_id, emoji) VALUES ('1:C1', ?, '1:U_BOB', 'question')`, ts)
	f.watermark(f.T.Add(-2 * time.Hour))
	f.wants(1, "a reaction added after the clearing")
}

// T is a whole second: a message stored in it may be from either side, and a
// lost message is worse than one that comes back.
func TestSlack_TheSecondOfTStillArrives(t *testing.T) {
	f := newFreshInbox(t)
	f.clear(freshMe)
	f.message(f.T.Add(-10*time.Minute), float64(f.T.Unix()), "", "<@U_ME> in the second of T")
	f.message(f.T.Add(-11*time.Minute), float64(f.T.Unix()-1), "", "<@U_ME> a second before")
	f.items()
	items, err := f.d.GetInboxItems(db.InboxFilter{})
	require.NoError(t, err)
	require.Len(t, items, 1)
	assert.Contains(t, items[0].RawText, "in the second of T")
	assert.NotContains(t, items[0].RawText, "a second before")
}

func TestFreshStart_TrackerChanges(t *testing.T) {
	old := func(f *freshInbox) time.Time { return f.T.Add(-30 * time.Minute) }
	later := func(f *freshInbox) time.Time { return f.T.Add(10 * time.Minute) }
	for _, c := range []struct {
		name       string
		put, touch func(f *freshInbox)
		want       int
	}{
		{"jira issue changed", func(f *freshInbox) { seedJiraIssue(f.t, f.d, "DEMO-1", "atl-me", old(f)) },
			func(f *freshInbox) { f.exec(`UPDATE jira_issues SET updated_at = ?`, db.FormatJiraTime(later(f))) }, 1},
		{"linear issue changed", func(f *freshInbox) { seedLinearIssue(f.t, f.d, "ENG-1", "lin-me", old(f)) },
			func(f *freshInbox) { seedLinearIssue(f.t, f.d, "ENG-1", "lin-me", later(f)) }, 1},
		{"jira comment edited", func(f *freshInbox) { f.jiraComment("ping [~atl-me]", old(f), old(f)) },
			func(f *freshInbox) { f.jiraComment("ping [~atl-me] again", old(f), later(f)) }, 0},
		{"linear comment edited", func(f *freshInbox) { f.linearComment("ping", old(f), old(f)) },
			func(f *freshInbox) { f.linearComment("ping again", old(f), later(f)) }, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFreshInbox(t)
			c.put(f)
			f.clear(freshMe)
			c.touch(f)
			f.wants(c.want, c.name)
		})
	}
}

func TestFreshStart_CalendarChanges(t *testing.T) {
	calendars := []func(*freshInbox) string{func(*freshInbox) string { return "team" }, (*freshInbox).caldavID, (*freshInbox).icsID}
	for _, c := range []struct {
		name string
		do   func(f *freshInbox, e freshEvent)
		want int
	}{
		{"moved", func(f *freshInbox, e freshEvent) {
			e.start, e.end = e.start.Add(time.Hour), e.end.Add(time.Hour)
			f.store(e)
		}, 1},
		{"moved and moved back", func(f *freshInbox, e freshEvent) {
			moved := e
			moved.start, moved.end = e.start.Add(time.Hour), e.end.Add(time.Hour)
			f.store(moved)
			e.synced = e.synced.Add(5 * time.Minute)
			f.store(e)
		}, 1},
		{"stored status changed", func(f *freshInbox, e freshEvent) { e.status = "cancelled"; f.store(e) }, 1},
		{"a new title, a new updated_at", func(f *freshInbox, e freshEvent) { e.title = "Review, room 2"; f.store(e) }, 0},
		{"the owner's answer", func(f *freshInbox, e freshEvent) {
			e.attendees = `[{"email":"me@example.com","response_status":"tentative"}]`
			f.store(e)
		}, 0},
		{"deleted and stored again with another time", func(f *freshInbox, e freshEvent) {
			f.exec(`DELETE FROM calendar_events`)
			e.start, e.end = e.start.Add(time.Hour), e.end.Add(time.Hour)
			f.store(e)
		}, 1},
		{"a new occurrence of the series", func(f *freshInbox, e freshEvent) {
			e.id += "_next"
			e.start, e.end = e.start.AddDate(0, 0, 7), e.end.AddDate(0, 0, 7)
			f.store(e)
		}, 1},
	} {
		for _, calendar := range calendars {
			f := newFreshInbox(t)
			cal := calendar(f)
			t.Run(c.name+" "+cal, func(t *testing.T) {
				f.t = t
				e := f.event(cal+":ev", cal, f.T.Add(-40*time.Minute), f.T.Add(-30*time.Minute))
				f.store(e)
				f.clear(freshMe)
				e.updated, e.synced = f.T.Add(5*time.Minute), f.T.Add(10*time.Minute)
				c.do(f, e)
				f.wants(c.want, c.name)
			})
		}
	}

	for _, calendar := range calendars {
		f := newFreshInbox(t)
		cal := calendar(f)
		t.Run("the owner invited later "+cal, func(t *testing.T) {
			f.t = t
			e := f.event(cal+":ev", cal, f.T.Add(-40*time.Minute), f.T.Add(-30*time.Minute))
			invited := e.attendees
			e.attendees = `[{"email":"bob@example.com","response_status":"accepted"}]`
			f.store(e)
			f.clear(freshMe)
			e.attendees, e.updated, e.synced = invited, f.T.Add(5*time.Minute), f.T.Add(10*time.Minute)
			f.store(e)
			f.wants(1, "newly addressed to the owner")
		})
		f = newFreshInbox(t)
		t.Run("owner's email not known at T "+cal, func(t *testing.T) {
			f.t = t
			f.store(f.event(cal+":ev", cal, f.T.Add(-40*time.Minute), f.T.Add(-30*time.Minute)))
			f.clear()
			f.wants(0, "known later")
		})
	}
}

// An ICS feed without LAST-MODIFIED stamps every export with a new DTSTAMP,
// which the real sync stores as updated_at: the old invitation stays gone,
// and the same event moved arrives.
func TestFreshStart_ICSExportWithoutLastModified(t *testing.T) {
	f := newFreshInbox(t)
	const layout = "20060102T150405Z"
	start := time.Now().UTC().Add(24 * time.Hour).Truncate(time.Second)
	var body string
	export := func(stamp, start time.Time) {
		body = strings.Join([]string{"BEGIN:VCALENDAR", "VERSION:2.0", "PRODID:-//Test//EN", "BEGIN:VEVENT", "UID:ev1",
			"DTSTAMP:" + stamp.UTC().Format(layout), "DTSTART:" + start.Format(layout), "DTEND:" + start.Add(time.Hour).Format(layout),
			"SUMMARY:Review", "ATTENDEE;PARTSTAT=NEEDS-ACTION:mailto:" + freshMe, "END:VEVENT", "END:VCALENDAR", ""}, "\r\n")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) }))
	t.Cleanup(srv.Close)
	account := db.CalendarAccount{ID: f.ics, Provider: "ics", LabelHint: "feed.example.com"}
	cfg := testConfig()
	cfg.Calendar.SyncDaysAhead = 7
	sync := func() (updatedAt string) {
		t.Helper()
		n, err := caldav.NewSyncer(account, &caldav.Credentials{FeedURL: srv.URL}, f.d, cfg, nil).Sync(context.Background())
		require.NoError(t, err)
		require.Equal(t, 1, n)
		require.NoError(t, f.d.QueryRow(`SELECT updated_at FROM calendar_events WHERE calendar_id = ?`, f.icsID()).Scan(&updatedAt))
		return updatedAt
	}

	export(f.T.Add(-time.Hour), start)
	first := sync()
	f.wants(1, "control: the invitation makes an item")
	f.watermark(f.T.Add(-2 * time.Hour))
	f.clear(freshMe)

	export(f.T.Add(time.Minute), start)
	require.NotEqual(t, first, sync(), "the export changed updated_at")
	f.wants(0, "the same invitation, exported again")

	export(f.T.Add(2*time.Minute), start.Add(2*time.Hour))
	sync()
	f.watermark(f.T.Add(-2 * time.Hour))
	f.wants(1, "moved")
}

// A meeting kept for its recording stays seen when its Google account goes,
// and when another account takes the calendar.
func TestFreshStart_KeptEventStaysSeen(t *testing.T) {
	for name, remove := range map[string]func(f *freshInbox){
		"account deleted": func(f *freshInbox) { require.NoError(f.t, f.d.DeleteGoogleAccount(f.google)) },
		"account wiped": func(f *freshInbox) {
			steps, err := f.d.PurgeSteps("google", f.google)
			require.NoError(f.t, err)
			for _, st := range steps {
				for {
					n, err := f.d.RunPurgeStep(context.Background(), st, 1)
					require.NoError(f.t, err, st.Name)
					if n == 0 {
						break
					}
				}
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFreshInbox(t)
			e := f.event("ev", "team", f.T.Add(-40*time.Minute), f.T.Add(-30*time.Minute))
			f.store(e)
			f.exec(`INSERT INTO meeting_recaps (event_id, source_text, recap_json) VALUES ('ev', 'x', '{}')`)
			f.clear(freshMe)
			remove(f)
			f.wants(0, "looked up under account 0")

			other, err := f.d.CreateGoogleAccount(db.GoogleAccount{Email: "second@example.com"})
			require.NoError(t, err)
			require.NoError(t, f.d.UpsertCalendar(other, db.CalendarCalendar{ID: "team", Name: "Team", IsSelected: true}))
			e.synced = f.T.Add(10 * time.Minute)
			f.store(e)
			f.watermark(f.T.Add(-2 * time.Hour))
			f.wants(0, "the calendar belongs to another account now")
		})
	}
}

// A detector that cannot read what was seen fails its pass: no item is made
// of a record that may be old, and the watermark stays (INBOX-09).
func TestSeen_ReadErrorKeepsTheWatermark(t *testing.T) {
	for _, src := range freshSources() {
		t.Run(src.name, func(t *testing.T) {
			f := newFreshInbox(t)
			f.clear(freshMe)
			src.put(f, f.T.Add(-30*time.Minute), f.T.Add(5*time.Minute))
			hidden := "inbox_fresh_seen"
			if src.name == "slack" { // reads T alone
				hidden = "inbox_setup"
			}
			f.exec(`ALTER TABLE ` + hidden + ` RENAME TO hidden_table`)
			before, err := f.d.GetInboxLastProcessedTS()
			require.NoError(t, err)

			created, _, err := f.p.Run(context.Background())
			require.ErrorContains(t, err, "fresh start")
			assert.Zero(t, created)
			after, err := f.d.GetInboxLastProcessedTS()
			require.NoError(t, err)
			assert.Equal(t, before, after)

			f.exec(`ALTER TABLE hidden_table RENAME TO ` + hidden)
			f.wants(1, "the next pass finds it")
		})
	}
}

func TestBackfill_SkipsAndSaysHowMany(t *testing.T) {
	f := newFreshInbox(t)
	posted := f.T.AddDate(0, 0, -10)
	f.message(posted, float64(posted.Unix()+60), "", "<@U_ME> stored before")
	f.message(posted.Add(time.Hour), 0, "", "<@U_ME> from before the column")
	f.message(posted.Add(2*time.Hour), float64(f.T.Unix()+60), "", "<@U_ME> stored after")
	f.clear(freshMe)
	res, err := f.p.BackfillMentions(context.Background(), posted.AddDate(0, 0, -1), true)
	require.NoError(t, err)
	assert.Equal(t, 2, res.TotalStored)
	require.Len(t, res.Accounts, 1)
	assert.Equal(t, BackfillAccountResult{AccountID: 1, CandidatesFound: 3, Created: 1, Stored: 2}, res.Accounts[0])
}

func TestBackfill_LoadedHistoryIsNotSkipped(t *testing.T) {
	f := newFreshInbox(t)
	posted := f.T.AddDate(0, 0, -10)
	f.clear(freshMe)
	f.message(posted, float64(posted.Unix()), "", "<@U_ME> loaded history")
	res, err := f.p.BackfillMentions(context.Background(), posted.AddDate(0, 0, -1), false)
	require.NoError(t, err)
	assert.Equal(t, 1, res.TotalCreated)
	assert.Zero(t, res.TotalStored)
}

func TestBackfill_LeavesAccountsOut(t *testing.T) {
	f := newFreshInbox(t)
	posted := f.T.AddDate(0, 0, -10)
	f.message(posted, float64(posted.Unix()), "", "<@U_ME> loaded history")
	res, err := f.p.BackfillMentions(context.Background(), posted.AddDate(0, 0, -1), false, 1)
	require.NoError(t, err)
	assert.Empty(t, res.Accounts)
	assert.Empty(t, res.SkippedAccountIDs, "that list is of accounts with no identity")
	assert.Zero(t, res.TotalCreated)
}
