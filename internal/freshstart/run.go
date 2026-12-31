package freshstart

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/sqlcipher"
)

// ErrLeaseLost is the refusal of the fence: nothing was written, no error is stored
// and it does not count as a try.
var ErrLeaseLost = errors.New("the writer lease was lost")

// Options are what Run takes from its caller.
type Options struct {
	Now   func() time.Time // nil = time.Now; the dates of the remembered briefs are in its location
	Fence func() error     // asked once, under the write lock; never touches the database. nil = no lease to hold
}

// holdLimit is how long the clearing may hold the write lock (C147): the app
// and the command line wait 5 seconds for it, then show an error.
var holdLimit = 4 * time.Second

// maxReason is how many characters of a failure are kept for the screen.
const maxReason = 200

// Run clears the old Inbox once after an update, in one transaction: what is
// stored is remembered in inbox_fresh_seen, then the items, the cards, the
// briefs and the owner's folders are deleted. done is false with no error
// when nothing waited to be cleared. On an error everything is as it was, and
// the reason (Reason) is stored for the Inbox to say; when that fails too,
// both errors are returned. When ctx itself has ended (the app quits) no
// reason is stored, as if the process had been killed. The text of a returned
// error can quote the owner's data: log its Reason.
func Run(ctx context.Context, d *db.DB, o Options) (done bool, err error) {
	done, err = run(ctx, d, o)
	if err == nil || errors.Is(err, ErrLeaseLost) {
		return done, err
	}
	if ctx.Err() != nil {
		return false, err
	}
	if storeErr := d.StoreFreshStartError(ctx, Reason(err)); storeErr != nil {
		return false, errors.Join(err, storeErr)
	}
	return false, err
}

// stepError is a failure with the step it happened in, in the words the
// screen shows.
type stepError struct {
	step string
	err  error
}

func (e *stepError) Error() string { return e.step + ": " + e.err.Error() }
func (e *stepError) Unwrap() error { return e.err }

// step runs one step of the clearing under its name.
func step(name string, f func() error) error {
	if err := f(); err != nil {
		return &stepError{step: name, err: err}
	}
	return nil
}

// Reason is what may be shown, stored and logged of an error of Run: the step
// and SQLite's own words. Any other error's text can quote the owner's data
// (database/sql quotes a value it cannot convert), and the reason is shown on
// screen and sent to the always-on host.
func Reason(err error) string {
	why := "unexpected error"
	var sqliteErr sqlcipher.Error
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		why = "it took too long"
	case errors.Is(err, context.Canceled):
		why = "stopped before it was finished"
	case errors.As(err, &sqliteErr):
		why = sqliteErr.Error()
	}
	var s *stepError
	if errors.As(err, &s) {
		why = s.step + ": " + why
	}
	if r := []rune(why); len(r) > maxReason {
		why = string(r[:maxReason])
	}
	return why
}

func run(ctx context.Context, d *db.DB, o Options) (bool, error) {
	pending, ownerEmail := false, ""
	// Outside the transaction: the pool has one connection, so a read through
	// d inside it would wait for itself.
	err := step("reading the setup", func() (err error) {
		if pending, err = db.FreshStartPending(ctx, d); err != nil || !pending {
			return err
		}
		owner, err := d.ResolveOwner()
		ownerEmail = owner.Email
		return err
	})
	if err != nil || !pending {
		return false, err
	}

	var tx *sql.Tx
	if err := step("waiting for the database", func() (err error) {
		tx, err = d.BeginTx(ctx, nil) // BEGIN IMMEDIATE (_txlock=immediate): the lock is held from here
		return err
	}); err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	held, cancel := context.WithTimeout(ctx, holdLimit)
	defer cancel()

	// Another daemon may have cleared it while this one waited for the lock.
	if err := step("reading the setup", func() (err error) {
		pending, err = db.FreshStartPending(held, tx)
		return err
	}); err != nil || !pending {
		return false, err
	}
	if o.Fence != nil {
		if err := o.Fence(); err != nil {
			return false, fmt.Errorf("%w: %w", ErrLeaseLost, err)
		}
	}
	now := time.Now
	if o.Now != nil {
		now = o.Now
	}
	if err := clearInbox(held, tx, now(), ownerEmail); err != nil {
		if stopped := held.Err(); stopped != nil && !errors.Is(err, stopped) {
			err = errors.Join(err, stopped) // SQLite calls it "interrupted" in the middle of a read
		}
		return false, err
	}
	if err := step("saving", func() error {
		if err := held.Err(); err != nil { // the time ran out after the last statement
			return err
		}
		return tx.Commit()
	}); err != nil {
		return false, err
	}
	return true, nil
}

// clearInbox does the steps in the order the always-on host receives the
// rows: first the moment, for without it nothing remembered counts, then what
// is old, then the deletions. One exception: the deletion of a row with an
// older change still to ship takes that change's place, and can arrive before
// all of them.
func clearInbox(ctx context.Context, tx *sql.Tx, t time.Time, ownerEmail string) error {
	table := func(from db.FreshSeenTable, source string, kind Kind) func() error {
		return func() error { return db.RememberTableTx(ctx, tx, from, source, string(kind)) }
	}
	do := func(f func(context.Context, *sql.Tx) error) func() error {
		return func() error { return f(ctx, tx) }
	}
	for _, s := range []struct {
		name string
		do   func() error
	}{
		{"remembering the moment", func() error { return db.MarkFreshStartTx(ctx, tx, t) }},
		{"remembering the latest briefs", func() error {
			y, m, day := t.Date()
			date := func(day int) string { return time.Date(y, m, day, 0, 0, 0, 0, time.UTC).Format(time.DateOnly) }
			return db.RememberBriefsTx(ctx, tx, SourceGoogle, string(KindBrief), date(day-1), date(day+1))
		}},
		{"remembering the calendar", func() error { return rememberEvents(ctx, tx, ownerEmail) }},
		{"remembering the Gmail mail", table(db.FreshSeenGmail, SourceGoogle, KindMail)},
		{"remembering the other mail", func() error { return rememberImapMail(ctx, tx) }},
		{"remembering the Jira comments", table(db.FreshSeenJiraComments, SourceJira, KindComment)},
		{"remembering the Jira issues", table(db.FreshSeenJiraIssues, SourceJira, KindIssue)},
		{"remembering the Linear comments", table(db.FreshSeenLinearComments, SourceLinear, KindComment)},
		{"remembering the Linear issues", table(db.FreshSeenLinearIssues, SourceLinear, KindIssue)},
		{"keeping the links of the tracks", do(db.KeepTrackLinksTx)},
		{"deleting the Inbox items", do(db.ClearInboxItemsTx)},
		{"deleting the Inbox cards", do(db.ClearInboxCardsTx)},
		{"deleting the briefs", do(db.ClearBriefingsTx)},
		{"deleting the folder routes", do(db.ClearInboxRoutesTx)},
		{"deleting the folders", do(db.ClearOwnerFoldersTx)},
		{"raising the folder revision", do(db.BumpInboxFolderRevisionTx)},
		{"marking the Inbox cleared", func() error { return db.FinishFreshStartTx(ctx, tx, t) }},
	} {
		if err := step(s.name, s.do); err != nil {
			return err
		}
	}
	return nil
}

// rememberRows writes rows in the order of the primary key, all of them read
// before the first write: the transaction has one connection.
func rememberRows(ctx context.Context, tx *sql.Tx, faultStep string, rows []Record) error {
	slices.SortFunc(rows, func(a, b Record) int {
		return cmp.Or(cmp.Compare(a.Source, b.Source), cmp.Compare(a.AccountID, b.AccountID),
			cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Ref, b.Ref))
	})
	out := make([]db.FreshSeen, len(rows))
	for i, r := range rows {
		out[i] = db.FreshSeen{Source: r.Source, AccountID: r.AccountID, Kind: string(r.Kind), Ref: r.Ref, Version: r.Version}
	}
	return db.RememberRowsTx(ctx, tx, faultStep, out)
}

func rememberImapMail(ctx context.Context, tx *sql.Tx) error {
	records, err := collect(ctx, tx, func(rows *sql.Rows) (Record, error) {
		r := Record{Source: SourceImap, Kind: KindMail}
		var uidValidity, uid int64
		var folder string
		err := rows.Scan(&r.AccountID, &uidValidity, &folder, &uid)
		r.Ref = ImapRef(uidValidity, folder, uid)
		return r, err
	}, `SELECT m.account_id, m.uidvalidity, a.folder, m.uid
		FROM imap_messages m JOIN email_accounts a ON a.id = m.account_id`)
	if err != nil {
		return fmt.Errorf("reading the stored mail: %w", err)
	}
	return rememberRows(ctx, tx, "seen_imap", records)
}

// rememberEvents makes each event's version with the function the detector
// compares it with. Attendees that cannot be read say nothing about the
// owner: such an event is remembered with "unknown", never a failure.
func rememberEvents(ctx context.Context, tx *sql.Tx, ownerEmail string) error {
	records, err := collect(ctx, tx, func(rows *sql.Rows) (Record, error) {
		r := Record{Kind: KindEvent}
		var calendarID, attendees string
		var account *int64
		var e Event
		if err := rows.Scan(&r.Ref, &calendarID, &account, &e.Start, &e.End, &e.Status, &e.AllDay, &attendees); err != nil {
			return r, err
		}
		owner := []string{ownerEmail}
		var list []struct {
			Email string `json:"email"`
		}
		if err := json.Unmarshal([]byte(attendees), &list); err != nil {
			owner = nil
		}
		for _, a := range list {
			e.Attendees = append(e.Attendees, a.Email)
		}
		r.Source, r.AccountID = EventAccount(calendarID, account)
		r.Version = EventVersion(e, owner)
		return r, nil
	}, `SELECT e.id, e.calendar_id, c.account_id, e.start_time, e.end_time, e.event_status, e.is_all_day, e.attendees
		FROM calendar_events e LEFT JOIN calendar_calendars c ON c.id = e.calendar_id`)
	if err != nil {
		return fmt.Errorf("reading the stored events: %w", err)
	}
	return rememberRows(ctx, tx, "seen_events", records)
}

// collect reads every row of query and closes it.
func collect(ctx context.Context, tx *sql.Tx, scan func(*sql.Rows) (Record, error), query string) ([]Record, error) {
	rows, err := tx.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Record
	for rows.Next() {
		r, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
