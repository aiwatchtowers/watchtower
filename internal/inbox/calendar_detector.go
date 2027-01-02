package inbox

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/freshstart"
)

// calAttendee is the JSON shape of each element in calendar_events.attendees.
type calAttendee struct {
	Email      string `json:"email"`
	RSVPStatus string `json:"response_status"` // calendar.Attendee wire key
}

// calEventRow holds a single calendar_events row we care about.
type calEventRow struct {
	id          string
	title       string
	attendees   string
	eventStatus string
	endTime     string
	syncedAt    string
	updatedAt   string
	timeChanged string // calendar_events.time_changed_at, '' when never rescheduled
	calendarID  string
	accountID   *int64 // the calendar's Google account; nil for a CalDAV/ICS calendar or a detached one
	startTime   string
	allDay      bool
}

// DetectCalendar scans calendar_events for events that involve myEmail and were
// synced or updated after sinceTS. It creates inbox items for three trigger types:
//
//   - calendar_invite: newly synced event where the attendee RSVP status is "needsAction"
//   - calendar_time_change: a sync after sinceTS saw the event's start/end move
//     (time_changed_at, stamped by the calendar upsert — rescheduled)
//   - calendar_cancelled: event whose event_status is "cancelled"
//
// Each event+trigger pair is deduplicated so repeated calls are idempotent. An
// event stored before the Inbox was cleared mints nothing while it says the
// same (freshstart).
func DetectCalendar(ctx context.Context, database *db.DB, myEmail string, sinceTS time.Time) (int, error) {
	if myEmail == "" {
		return 0, nil
	}

	sinceISO := sinceTS.UTC().Format(time.RFC3339)

	// Collect all candidate rows first; the loop below fully drains rows
	// (Next returns false), which auto-closes it before any further query is
	// issued in the second loop. This avoids a connection deadlock on SQLite
	// with MaxOpenConns(1). The deferred Close is just a safety net for the
	// scan/rows-error early-return paths.
	rows, err := database.Query(`
		SELECT e.id, e.title, e.attendees, e.event_status, e.end_time, e.synced_at, e.updated_at, e.time_changed_at,
		       e.calendar_id, c.account_id, e.start_time, e.is_all_day
		FROM calendar_events e LEFT JOIN calendar_calendars c ON c.id = e.calendar_id
		WHERE e.synced_at > ? OR e.updated_at > ? OR e.time_changed_at > ?`,
		sinceISO, sinceISO, sinceISO)
	if err != nil {
		return 0, fmt.Errorf("calendar_detector: query calendar_events: %w", err)
	}
	defer rows.Close()

	var events []calEventRow
	for rows.Next() {
		var e calEventRow
		if err := rows.Scan(&e.id, &e.title, &e.attendees, &e.eventStatus, &e.endTime, &e.syncedAt, &e.updatedAt, &e.timeChanged,
			&e.calendarID, &e.accountID, &e.startTime, &e.allDay); err != nil {
			return 0, fmt.Errorf("calendar_detector: scan: %w", err)
		}
		events = append(events, e)
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("calendar_detector: rows error: %w", err)
	}
	fresh, err := freshstart.Load(ctx, database)
	if err != nil {
		return 0, fmt.Errorf("calendar_detector: %w", err)
	}

	created := 0
	for _, e := range events {
		// Check attendee list for this user.
		var attendees []calAttendee
		_ = json.Unmarshal([]byte(e.attendees), &attendees)
		amIAttendee := false
		myRSVP := ""
		for _, a := range attendees {
			if strings.EqualFold(a.Email, myEmail) {
				amIAttendee = true
				myRSVP = a.RSVPStatus
				break
			}
		}
		if !amIAttendee {
			continue
		}

		// Determine trigger type. Cancelled takes priority.
		trig := ""
		switch {
		case e.eventStatus == "cancelled":
			trig = "calendar_cancelled"
		case e.syncedAt > sinceISO && myRSVP == "needsAction":
			// Newly arrived event that needs an RSVP response. A "new" row
			// whose event already ended is history backfill, not an invite:
			// the calendar.history_days sync window (default 30 d) gives past
			// events a fresh synced_at on first sync / re-auth, and without
			// this guard every dead invite would mint an actionable inbox
			// item. An unparseable end_time keeps the invite (conservative).
			if endT, err := time.Parse(time.RFC3339, e.endTime); err == nil && endT.Before(time.Now()) {
				continue
			}
			trig = "calendar_invite"
		case e.timeChanged > sinceISO:
			// A sync inside the window saw the start/end move. (Comparing
			// updated_at with synced_at can never work: synced_at is rewritten
			// on every pass, after the provider's updated_at.)
			trig = "calendar_time_change"
		}
		if trig == "" {
			continue
		}

		// Dedup key: event ID as channel_id, updatedAt (or syncedAt) as
		// message_ts — for a time change the reschedule's own stamp, so a later
		// detail edit (a new updated_at, same time) is not another item.
		dedupeTS := e.updatedAt
		if trig == "calendar_time_change" {
			dedupeTS = e.timeChanged
		}
		if dedupeTS == "" {
			dedupeTS = e.syncedAt
		}
		exists, err := calendarInboxItemExists(database, e.id, dedupeTS, trig)
		if err != nil {
			return created, fmt.Errorf("calendar_detector: dedup check: %w", err)
		}
		if exists {
			continue
		}
		seen, err := calendarEventSeen(ctx, fresh, e, attendees, myEmail)
		if err != nil {
			return created, fmt.Errorf("calendar_detector: %w", err)
		}
		if seen {
			continue
		}

		item := db.InboxItem{
			ChannelID:    e.id,
			MessageTS:    dedupeTS,
			SenderUserID: e.id,
			TriggerType:  trig,
			Snippet:      e.title,
			ItemClass:    DefaultItemClass(trig),
			Status:       "pending",
			Priority:     "medium",
		}
		if _, err := database.CreateInboxItem(item); err != nil {
			return created, fmt.Errorf("calendar_detector: create inbox item for event %s: %w", e.id, err)
		}
		created++
	}
	return created, nil
}

// calendarEventSeen reports whether e was stored before the Inbox was cleared
// and still says the same. One moved since then is news even when it was moved
// back.
func calendarEventSeen(ctx context.Context, fresh *freshstart.Snapshot, e calEventRow, attendees []calAttendee, myEmail string) (bool, error) {
	if fresh.MovedSince(e.timeChanged) {
		return false, nil
	}
	emails := make([]string, len(attendees))
	for i, a := range attendees {
		emails[i] = a.Email
	}
	source, account := freshstart.EventAccount(e.calendarID, e.accountID)
	return fresh.Seen(ctx, freshstart.Record{Source: source, AccountID: account, Kind: freshstart.KindEvent, Ref: e.id,
		Version: freshstart.EventVersion(freshstart.Event{Start: e.startTime, End: e.endTime, Status: e.eventStatus,
			AllDay: e.allDay, Attendees: emails}, []string{myEmail})})
}

// calendarInboxItemExists returns true if an inbox item already exists for the
// given event ID (stored as channel_id), timestamp (message_ts), and trigger type.
// This is inlined to avoid symbol collisions with other detector packages.
func calendarInboxItemExists(database *db.DB, eventID, messageTS, triggerType string) (bool, error) {
	var count int
	err := database.QueryRow(`
		SELECT COUNT(*) FROM inbox_items
		WHERE channel_id = ? AND message_ts = ? AND trigger_type = ?`,
		eventID, messageTS, triggerType).Scan(&count)
	if err != nil {
		return false, err
	}
	return count > 0, nil
}
