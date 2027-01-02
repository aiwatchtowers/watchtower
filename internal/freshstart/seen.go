// Package freshstart says what the Inbox had already been given when it was
// cleared once (the fresh start, at db.FreshStartMoment = T). A detector
// asks it about a record that would otherwise become an item, next to the
// Inbox watermark and never instead of it. The refs and versions the fresh
// start writes to inbox_fresh_seen are made here too, so what is written and
// what is looked up cannot differ.
package freshstart

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"time"

	"watchtower/internal/db"
)

// The sources of inbox_fresh_seen: the kind of the record's account.
const (
	SourceGoogle   = "google"
	SourceImap     = "imap"
	SourceCalendar = "calendar" // a CalDAV or ICS account
	SourceJira     = "jira"
	SourceLinear   = "linear"
)

// Kind is what a remembered record is. One more kind in the table is no
// record: the marker that says when the Inbox was cleared
// (db.MarkFreshStartTx).
type Kind string

const (
	KindMail    Kind = "mail"
	KindEvent   Kind = "event"
	KindIssue   Kind = "issue"
	KindComment Kind = "comment"
	// KindBrief says that the brief of a day was made: Ref is the date
	// (YYYY-MM-DD), under SourceGoogle and account 0, for it belongs to no
	// account. Kept are the briefs of the day before the fresh start to the
	// day after, by the date of the Mac that cleared: the other machine may be
	// in another time zone.
	KindBrief Kind = "brief"
)

// Record is one stored record. Ref is the record's own id: a Gmail message
// id, ImapRef, calendar_events.id, a Jira issue key, a Linear issue id, a
// comment id. Version is EventVersion for an event, updated_at for an issue,
// and empty for a mail or a comment, which are seen for good.
type Record struct {
	Source    string
	AccountID int64
	Kind      Kind
	Ref       string
	Version   string
}

// ImapRef is the ref of an IMAP or Outlook mail: a UID names a mail only
// within its folder and UIDVALIDITY epoch.
func ImapRef(uidValidity int64, folder string, uid int64) string {
	return strconv.FormatInt(uidValidity, 10) + ":" + folder + ":" + strconv.FormatInt(uid, 10)
}

// Queryer is the reads this package needs: *sql.DB, *sql.Tx or *db.DB.
type Queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Snapshot answers what was stored at the fresh start. T is its moment in
// Unix seconds, 0 when there was none; nothing is ever seen then.
type Snapshot struct {
	T int64
	q Queryer
}

// Load reads T. Call it after the detector's own read: a fresh start
// committed between the two is then noticed. T is inbox_setup.fresh_start_at;
// while that is 0 it is the moment in the clearing's marker, which reaches the
// always-on host with the deletions, as the setup row may not
// (db.FreshStartMoment).
func Load(ctx context.Context, q Queryer) (*Snapshot, error) {
	t, err := db.FreshStartMoment(ctx, q)
	if err != nil {
		return nil, err
	}
	return &Snapshot{T: t, q: q}, nil
}

// The lookups of Seen. Both bind every column of the primary key. What was
// seen of a Google event follows the event, not its account: its calendar can
// pass to another Google account, or lose its account while a recording keeps
// the event.
const (
	seenSQL = `SELECT version FROM inbox_fresh_seen
		WHERE source = ? AND account_id = ? AND kind = ? AND ref = ?`
	seenGoogleEventSQL = `SELECT version FROM inbox_fresh_seen
		WHERE source = 'google' AND account_id IN (SELECT 0 UNION ALL SELECT id FROM google_accounts)
		  AND kind = 'event' AND ref = ?`
)

// Seen reports whether r was already stored, as it is now, at the fresh
// start: one read by primary key. A failed read is an error, never "not
// seen": the caller fails its pass and the watermark stays (INBOX-09).
func (s *Snapshot) Seen(ctx context.Context, r Record) (bool, error) {
	if s.T == 0 {
		return false, nil
	}
	query, args := seenSQL, []any{r.Source, r.AccountID, string(r.Kind), r.Ref}
	if r.Source == SourceGoogle && r.Kind == KindEvent {
		query, args = seenGoogleEventSQL, []any{r.Ref}
	}
	rows, err := s.q.QueryContext(ctx, query, args...)
	if err != nil {
		return false, fmt.Errorf("reading what the fresh start remembered of %s %s %s: %w", r.Source, r.Kind, r.Ref, err)
	}
	defer rows.Close()
	seen := false
	for rows.Next() {
		var stored string
		if err := rows.Scan(&stored); err != nil {
			return false, fmt.Errorf("reading what the fresh start remembered of %s %s %s: %w", r.Source, r.Kind, r.Ref, err)
		}
		seen = seen || sameVersion(r.Kind, stored, r.Version)
	}
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("reading what the fresh start remembered of %s %s %s: %w", r.Source, r.Kind, r.Ref, err)
	}
	return seen, nil
}

func sameVersion(kind Kind, stored, now string) bool {
	switch kind {
	case KindMail, KindComment:
		return true
	case KindEvent:
		if fields, ok := strings.CutSuffix(stored, "|"+ownerUnknown); ok {
			i := strings.LastIndexByte(now, '|')
			return i >= 0 && now[:i] == fields
		}
	case KindIssue, KindBrief:
	}
	return stored == now
}

// MessageSeen reports whether a Slack message is known to be first stored
// before T. syncedAt is messages.synced_at, tsUnix messages.ts_unix. The sync
// writes the post time where it does not vouch for the storing time (a late
// message, a first sync, loaded history): such a message is not taken for
// old, because a wrong guess would lose a new one without a word. 0 is a row
// from before the column existed. A message stored in the second of T counts
// as new.
func (s *Snapshot) MessageSeen(syncedAt, tsUnix float64) bool {
	t := float64(s.T)
	if s.T == 0 || tsUnix >= t {
		return false
	}
	return syncedAt == 0 || syncedAt != tsUnix && syncedAt < t
}

// MovedSince reports whether an event's time changed at or after T
// (calendar_events.time_changed_at): it then arrives even if it was moved
// back to what the fresh start remembered. A value that cannot be read
// counts as moved.
func (s *Snapshot) MovedSince(timeChangedAt string) bool {
	if s.T == 0 || timeChangedAt == "" {
		return false
	}
	at, err := time.Parse(time.RFC3339, timeChangedAt)
	return err != nil || at.Unix() >= s.T
}
