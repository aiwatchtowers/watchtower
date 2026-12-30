package freshstart

import (
	"slices"
	"strconv"
	"strings"
	"time"
)

// Event is what an event's version is made from. Start and End are as stored
// in calendar_events; Attendees are the attendees' addresses.
type Event struct {
	Start, End, Status string
	AllDay             bool
	Attendees          []string
}

// The last field of an event's version: whether the owner is invited.
const (
	ownerInvited    = "yes"
	ownerNotInvited = "no"
	ownerUnknown    = "unknown" // no address of the owner was known; Seen takes it as equal to anything
)

// EventVersion is "<start>|<end>|<status>|<owner>": what must change for an
// event the owner has seen to be news again. Times are moments in Unix
// seconds, an all-day event is its two dates. A new title, a new updated_at
// or an answer does not change it.
func EventVersion(e Event, ownerEmails []string) string {
	return strings.Join([]string{eventTime(e.Start, e.AllDay), eventTime(e.End, e.AllDay), e.Status,
		ownerAmong(e.Attendees, ownerEmails)}, "|")
}

func eventTime(stored string, allDay bool) string {
	if allDay && len(stored) >= len(time.DateOnly) {
		return stored[:len(time.DateOnly)]
	}
	t, err := time.Parse(time.RFC3339, stored)
	if err != nil {
		return stored
	}
	return strconv.FormatInt(t.Unix(), 10)
}

func ownerAmong(attendees, ownerEmails []string) string {
	known := false
	for _, own := range ownerEmails {
		if own == "" {
			continue
		}
		known = true
		if slices.ContainsFunc(attendees, func(a string) bool { return strings.EqualFold(a, own) }) {
			return ownerInvited
		}
	}
	if !known {
		return ownerUnknown
	}
	return ownerNotInvited
}

// EventAccount is the account an event is remembered under. A CalDAV or ICS
// calendar names its account in its id ("caldav:<id>", "ics:<id>"). Any other
// calendar is a Google one, with the account of its calendar_calendars row,
// or 0 when it names none.
func EventAccount(calendarID string, accountID *int64) (source string, account int64) {
	for _, prefix := range []string{"caldav:", "ics:"} {
		if rest, ok := strings.CutPrefix(calendarID, prefix); ok {
			if id, err := strconv.ParseInt(rest, 10, 64); err == nil && id > 0 {
				return SourceCalendar, id
			}
		}
	}
	if accountID == nil {
		return SourceGoogle, 0
	}
	return SourceGoogle, *accountID
}
