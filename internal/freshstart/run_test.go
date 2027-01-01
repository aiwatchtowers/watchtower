package freshstart

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/accounts"
	"watchtower/internal/aoh/host"
	"watchtower/internal/aoh/journal"
	"watchtower/internal/aoh/simtest"
	"watchtower/internal/db"
	"watchtower/internal/inboxrules"
	"watchtower/internal/sqlcipher"
)

// TestInbox11_DeletesOnlyTheList (P10): with a row in every table of
// the schema, only the listed tables change, and only as listed.
func TestInbox11_DeletesOnlyTheList(t *testing.T) {
	d := oldInbox(t)
	fillEmptyTables(t, d)
	mustExec(t, d, `UPDATE track_events SET source_type = 'inbox', source_id = '1'`)
	before := dump(t, d)
	for table, rows := range before {
		require.NotEmptyf(t, rows, "%s has no row: this test says nothing about it", table)
	}
	lastProcessed, err := d.GetInboxLastProcessedTS()
	require.NoError(t, err)
	revision := scanOne[int64](t, d, `SELECT revision FROM inbox_folder_state`)

	requireDone(t, d, at(clearedAt))

	after := dump(t, d)
	changed := []string{}
	for table := range before {
		if !assert.ObjectsAreEqual(before[table], after[table]) {
			changed = append(changed, table)
		}
	}
	assert.ElementsMatch(t, []string{"inbox_items", "situation_signals", "automation_outputs", "briefings", "inbox_folder_routes",
		"inbox_folders", "inbox_folder_state", "inbox_setup", "inbox_fresh_seen", "track_events", "day_plans"}, changed)

	for _, table := range []string{"inbox_items", "situation_signals", "briefings", "inbox_folder_routes"} {
		assert.Empty(t, after[table], table)
	}
	kept := []string{}
	for _, row := range before["automation_outputs"] {
		if !strings.Contains(row, "kind=inbox ") {
			kept = append(kept, strings.Replace(row, "folder_id=13 ", "folder_id=<nil> ", 1))
		}
	}
	require.Len(t, kept, 2)
	assert.Equal(t, kept, after["automation_outputs"], "a report and a briefing stay whole; one in a deleted folder only leaves it")
	assert.Equal(t, []string{"root", "approvals"}, texts(t, d, `SELECT kind FROM inbox_folders ORDER BY id`))
	assert.Equal(t, revision+1, scanOne[int64](t, d, `SELECT revision FROM inbox_folder_state`))
	assert.Equal(t, len(before["day_plans"]), scanOne[int](t, d, `SELECT count(*) FROM day_plans WHERE briefing_id IS NULL`))
	assert.Equal(t, "https://acme.example.com/p1", scanOne[string](t, d, `SELECT source_permalink FROM track_events`))
	mustExec(t, d, `UPDATE track_events SET source_permalink = ''`)
	assert.Equal(t, before["track_events"], dump(t, d)["track_events"], "only the link was written")
	got, err := d.GetInboxLastProcessedTS()
	require.NoError(t, err)
	assert.InDelta(t, lastProcessed, got, 0)

	state, moment, reason := setup(t, d)
	assert.Equal(t, "done", state)
	assert.Equal(t, clearedAt.Unix(), moment)
	assert.Empty(t, reason, "the reason of an earlier try is gone")
	assert.Empty(t, texts(t, d, `SELECT "table" FROM pragma_foreign_key_check WHERE "table" LIKE 'inbox%' OR "table" = 'automation_outputs'`))
}

// What was stored is remembered under the keys the detectors look up, each
// source in key order, and the briefs of the day before to the day after by
// their dates.
func TestFreshStart_Remembers(t *testing.T) {
	d := oldInbox(t)
	mustExec(t, d, `INSERT INTO linear_accounts (id, org_id) VALUES (1, 'o')`)
	mustExec(t, d, `INSERT INTO linear_issues (account_id, id, key, updated_at) VALUES (1, 'l1', 'ENG-1', '2026-12-03')`)
	mustExec(t, d, `INSERT INTO linear_comments (account_id, id, issue_id) VALUES (1, 'lc1', 'l1')`)
	mustExec(t, d, `INSERT INTO briefings (user_id, date) VALUES ('u', '2027-01-02'), ('u', '2027-01-01'), ('u', '2026-12-29'), ('other', '2026-12-30')`)
	requireDone(t, d, at(clearedAt))
	assert.Equal(t, []string{
		"calendar 4 event caldav:4:ev 1798797600|1798801200|confirmed|no",
		"google 0 brief 2026-12-30 ", "google 0 brief 2026-12-31 ", "google 0 brief 2027-01-01 ",
		fmt.Sprintf("google 0 cleared inbox %d", clearedAt.Unix()),
		"google 1 event ev1 1798797600|1798801200|confirmed|yes",
		"google 1 mail m1 ", "google 1 mail m2 ", "google 2 mail m3 ",
		"imap 1 mail 7:INBOX:41 ", "imap 1 mail 7:INBOX:5 ",
		"jira 1 comment 10001 ", "jira 1 issue DEMO-1 2026-12-02",
		"linear 1 comment lc1 ", "linear 1 issue l1 2026-12-03",
	}, texts(t, d, `SELECT source || ' ' || account_id || ' ' || kind || ' ' || ref || ' ' || version FROM inbox_fresh_seen ORDER BY 1`))
	for _, source := range []string{"google", "imap"} {
		assert.IsIncreasing(t, texts(t, d, `SELECT account_id || ref FROM inbox_fresh_seen WHERE source = ? AND kind = 'mail' ORDER BY rowid`, source))
	}

	s, err := Load(context.Background(), d)
	require.NoError(t, err)
	assert.True(t, seen(t, s, Record{Source: SourceGoogle, Kind: KindBrief, Ref: "2026-12-31"}))
	assert.False(t, seen(t, s, Record{Source: SourceGoogle, Kind: KindBrief, Ref: "2026-12-29"}), "no machine is still on that day")
	assert.IsIncreasing(t, texts(t, d, `SELECT ref FROM inbox_fresh_seen WHERE kind = 'brief' ORDER BY rowid`))
}

func TestFreshStart_NoBriefTodayIsNotRemembered(t *testing.T) {
	d := oldInbox(t)
	mustExec(t, d, `DELETE FROM briefings WHERE date = '2026-12-31'`)
	requireDone(t, d, at(clearedAt))
	assert.Equal(t, []string{"2026-12-30"}, texts(t, d, `SELECT ref FROM inbox_fresh_seen WHERE kind = 'brief'`))
	assert.Zero(t, scanOne[int](t, d, `SELECT count(*) FROM briefings`))
}

func TestFreshStart_SetupDraftStays(t *testing.T) {
	d := oldInbox(t)
	requireDone(t, d, at(clearedAt))
	assert.Equal(t, "half a rule", scanOne[string](t, d, `SELECT text FROM chat_queued_drafts WHERE surface_key = 'inbox_setup.draft'`))
}

// The owner may finish the setup before the clearing: the words, the rules,
// the state and the revision stay, and a new item follows the rules (P31).
func TestFreshStart_SetupDoneWhilePending(t *testing.T) {
	d := oldInbox(t)
	ctx := context.Background()
	_, err := d.SaveInboxSetup(ctx, "rules", "bots are noise", 7, []inboxrules.Rule{
		{Action: "fold", Senders: []string{"bot@example.com"}, Label: "Bots", Origin: "words"}})
	require.NoError(t, err)
	setupBefore, rulesBefore, err := d.InboxSetup(ctx)
	require.NoError(t, err)
	require.Len(t, rulesBefore, 1)

	requireDone(t, d, at(clearedAt))

	setupAfter, rulesAfter, err := d.InboxSetup(ctx)
	require.NoError(t, err)
	assert.Equal(t, rulesBefore, rulesAfter)
	setupBefore.FreshStart, setupBefore.FreshStartAt, setupBefore.FreshStartError = "done", clearedAt.Unix(), ""
	assert.Equal(t, setupBefore, setupAfter)
	id, err := d.CreateInboxItem(db.InboxItem{ChannelID: "gmail:1:t1", MessageTS: "3", SenderUserID: "bot@example.com", TriggerType: "email_received"})
	require.NoError(t, err)
	assert.Equal(t, "fold", scanOne[string](t, d, `SELECT rule_action FROM inbox_items WHERE id = ?`, id))
}

// TestInbox11_WholeOrNotAtAll: a failure after any statement, a clearing that
// takes too long and a full disk are all undone.
func TestInbox11_WholeOrNotAtAll(t *testing.T) {
	t.Run("a fault", testFaultAtEachStatement)
	t.Run("too long", testTooLongIsUndone)
	t.Run("a sync outwaits it", testSyncOutwaitsTheLimit)
	t.Run("a full disk", testFullDiskIsUndone)
}

// testFullDiskIsUndone: SQLite itself refuses to grow the file, which can end
// the transaction before Run rolls it back. Every table is as it was, the
// connection goes on, and the next try works once there is room.
func testFullDiskIsUndone(t *testing.T) {
	const (
		mails   = 5000
		oldRoom = 1 << 30 // pages: no limit
	)
	limit := func(t *testing.T, d *db.DB, pages int) {
		t.Helper()
		require.Equal(t, pages, scanOne[int](t, d, fmt.Sprintf(`PRAGMA max_page_count = %d`, pages)))
	}
	for name, c := range map[string]struct {
		// reasonNeedsRoom: the reason does not fit in the file either.
		reasonNeedsRoom bool
		reason          string
	}{
		"the reason fits":        {false, "remembering the Gmail mail: database or disk is full"},
		"the reason has no room": {true, "an old reason"},
	} {
		t.Run(name, func(t *testing.T) {
			d, _ := oldInboxFile(t)
			d.KeepConnectionWarm() // the limit belongs to the connection
			mustExec(t, d, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < ?)
				INSERT INTO gmail_messages (account_id, id) SELECT 1, printf('%016x', i) FROM n`, mails)
			if c.reasonNeedsRoom {
				mustExec(t, d, `CREATE TABLE filler (b BLOB)`)
				mustExec(t, d, `CREATE TRIGGER big_reason AFTER UPDATE ON inbox_setup WHEN new.fresh_start_error != ''
					BEGIN INSERT INTO filler VALUES (zeroblob(1000000)); END`)
			}
			mustExec(t, d, `VACUUM`) // no free page left to use
			before := dump(t, d)
			full := scanOne[int](t, d, `PRAGMA page_count`)
			limit(t, d, full)

			done, err := Run(context.Background(), d, at(clearedAt))
			assert.False(t, done)
			var sqliteErr sqlcipher.Error
			require.ErrorAs(t, err, &sqliteErr)
			require.Equal(t, sqlcipher.ErrFull, sqliteErr.Code)
			assert.Equal(t, c.reasonNeedsRoom, strings.Contains(err.Error(), "fresh start (error)"), "%v", err)
			requireUntouched(t, before, d)
			_, _, reason := setup(t, d)
			assert.Equal(t, c.reason, reason)
			assert.Equal(t, full, scanOne[int](t, d, `PRAGMA max_page_count`), "still the same connection, not left in a transaction")

			limit(t, d, oldRoom)
			mustExec(t, d, `INSERT INTO gmail_messages (account_id, id) VALUES (1, 'later')`)
			requireDone(t, d, at(clearedAt))
			assert.Zero(t, scanOne[int](t, d, `SELECT count(*) FROM inbox_items`))
			assert.Equal(t, mails+4, scanOne[int](t, d, `SELECT count(*) FROM inbox_fresh_seen WHERE source = 'google' AND kind = 'mail'`))
		})
	}
}

// testFaultAtEachStatement (P11): a failure after any statement
// leaves every table as it was and a reason that names the step, and the next
// try works.
func testFaultAtEachStatement(t *testing.T) {
	var steps []string
	db.SetTestFault(t, func(step string) error { steps = append(steps, step); return nil })
	requireDone(t, oldInbox(t), at(clearedAt))
	require.Contains(t, steps, "fresh_start.done")
	assert.GreaterOrEqual(t, len(steps), 18, "one seam per statement")

	injected := errors.New("something about bob@example.com")
	for i, step := range steps {
		t.Run(fmt.Sprintf("%d %s", i, step), func(t *testing.T) {
			d := oldInbox(t)
			before := dump(t, d)
			n := 0
			db.SetTestFault(t, func(string) error {
				n++
				if n == i+1 {
					return injected
				}
				return nil
			})
			done, err := Run(context.Background(), d, at(clearedAt))
			require.ErrorIs(t, err, injected)
			assert.False(t, done)
			requireUntouched(t, before, d)
			_, _, reason := setup(t, d)
			name, why, ok := strings.Cut(reason, ": ")
			assert.True(t, ok && name != "", reason)
			assert.Equal(t, "unexpected error", why, "an error that is not SQLite's may hold data")

			requireDone(t, d, at(clearedAt))
		})
	}
}

// The reason says what SQLite said, at most 200 characters of it.
func TestFreshStart_ReasonIsSQLites(t *testing.T) {
	for name, c := range map[string]struct{ raise, want string }{
		"short": {"database or disk is full", "deleting the briefs: database or disk is full"},
		"long":  {strings.Repeat("é", 300), "deleting the briefs: " + strings.Repeat("é", 200-len("deleting the briefs: "))},
	} {
		t.Run(name, func(t *testing.T) {
			d := oldInbox(t)
			mustExec(t, d, `CREATE TRIGGER no_delete BEFORE DELETE ON briefings BEGIN SELECT RAISE(ABORT, '`+c.raise+`'); END`)
			before := dump(t, d)
			_, err := Run(context.Background(), d, at(clearedAt))
			require.ErrorContains(t, err, c.raise)
			requireUntouched(t, before, d)
			_, _, reason := setup(t, d)
			assert.Equal(t, c.want, reason)
		})
	}
}

// database/sql quotes a value it cannot convert: it is not stored.
func TestFreshStart_ReasonHoldsNoData(t *testing.T) {
	d := oldInbox(t)
	mustExec(t, d, `UPDATE imap_messages SET uid = 'bob@example.com' WHERE uid = 5`)
	_, err := Run(context.Background(), d, at(clearedAt))
	require.ErrorContains(t, err, "bob@example.com", "the fixture fails on the value")
	_, _, reason := setup(t, d)
	assert.Equal(t, "remembering the other mail: unexpected error", reason)
}

func TestFreshStart_ErrorCannotBeWritten(t *testing.T) {
	d := oldInbox(t)
	before := dump(t, d)
	first, second := errors.New("first"), errors.New("second")
	db.SetTestFault(t, func(step string) error {
		switch step {
		case "fresh_start.items":
			return first
		case "fresh_start.error":
			return second
		}
		return nil
	})
	done, err := Run(context.Background(), d, at(clearedAt))
	assert.False(t, done)
	require.ErrorIs(t, err, first)
	require.ErrorIs(t, err, second)
	assert.Equal(t, before, dump(t, d), "still pending, with the reason of before")
}

// TestInbox11_QuitLeavesTheOldInbox: neither quitting nor a killed process
// leaves anything of a clearing.
func TestInbox11_QuitLeavesTheOldInbox(t *testing.T) {
	t.Run("stopped", testStopped)
	t.Run("killed", testKilledBeforeCommit)
}

// The app quits part-way: the clearing is undone and no reason is stored, as
// if the process had been killed. The next try works.
func testStopped(t *testing.T) {
	d := oldInbox(t)
	before := dump(t, d)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	db.SetTestFault(t, func(step string) error {
		if step == "fresh_start.items" {
			cancel()
		}
		return nil
	})
	done, err := Run(ctx, d, at(clearedAt))
	require.ErrorIs(t, err, context.Canceled)
	assert.False(t, done)
	assert.Equal(t, before, dump(t, d), "still pending, with the reason of before")

	requireDone(t, d, at(clearedAt))
}

const killedHelperEnv = "WATCHTOWER_FRESH_START_HELPER_DB"

// testKilledBeforeCommit: a process killed after the last
// statement leaves the old Inbox, still pending.
func testKilledBeforeCommit(t *testing.T) {
	d, path := oldInboxFile(t)
	before := dump(t, d)
	require.NoError(t, d.Close())

	child := exec.Command(os.Args[0], "-test.run=^TestFreshStart_KilledHelper$", "-test.v")
	child.Env = append(os.Environ(), killedHelperEnv+"="+path)
	child.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := child.StdinPipe() // the child ends by itself when this closes
	require.NoError(t, err)
	defer stdin.Close()
	stdout, err := child.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, child.Start())
	kill := func() {
		_ = syscall.Kill(-child.Process.Pid, syscall.SIGKILL)
		_ = child.Wait()
	}
	inside := false
	for lines := bufio.NewScanner(stdout); !inside && lines.Scan(); {
		inside = lines.Text() == "inside"
	}
	kill()
	require.True(t, inside, "the child never reached the last statement")

	d, err = db.Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	assert.Equal(t, before, dump(t, d))
	requireDone(t, d, at(clearedAt))
}

// TestFreshStart_KilledHelper is the process that testKilledBeforeCommit kills.
func TestFreshStart_KilledHelper(t *testing.T) {
	path := os.Getenv(killedHelperEnv)
	if path == "" {
		t.Skip("runs in the child process only")
	}
	d, err := db.Open(path)
	require.NoError(t, err)
	defer d.Close()
	db.SetTestFault(t, func(step string) error {
		if step == "fresh_start.done" {
			fmt.Println("inside")
			_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
			return errors.New("the parent is gone")
		}
		return nil
	})
	_, _ = Run(context.Background(), d, at(clearedAt))
}

// TestInbox11_ClearsOnce: an old install is cleared once, a new one never.
func TestInbox11_ClearsOnce(t *testing.T) {
	t.Run("an old install", testOnlyOnce)
	t.Run("a new install", testNotOnANewInstall)
}

// testOnlyOnce: of two at once one clears; the other waits for the
// lock, reads that it is done and does nothing. So does a later
// one, and what came since stays.
func testOnlyOnce(t *testing.T) {
	first, path := oldInboxFile(t)
	second, err := db.Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = second.Close() })

	inside, goOn := make(chan struct{}), make(chan struct{})
	type result struct {
		done bool
		err  error
	}
	a, b := make(chan result, 1), make(chan result, 1)
	go func() {
		o := at(clearedAt)
		o.Fence = func() error { close(inside); <-goOn; return nil }
		done, err := Run(context.Background(), first, o)
		a <- result{done, err}
	}()
	select {
	case <-inside:
	case r := <-a:
		require.Failf(t, "the first one never asked for the lease", "%+v", r)
	}
	var asked atomic.Int32
	later := at(clearedAt.Add(time.Hour))
	later.Fence = func() error { asked.Add(1); return nil }
	go func() {
		done, err := Run(context.Background(), second, later)
		b <- result{done, err}
	}()
	time.Sleep(100 * time.Millisecond) // let it read pending and wait for the lock
	close(goOn)
	assert.Equal(t, result{true, nil}, <-a)
	assert.Equal(t, result{false, nil}, <-b)
	assert.Zero(t, asked.Load())
	mustExec(t, first, `INSERT INTO inbox_items (channel_id, message_ts, sender_user_id, trigger_type) VALUES ('1:C1', 'came-since', '1:U1', 'mention')`)
	after := dump(t, first)

	done, err := Run(context.Background(), second, later)
	require.NoError(t, err)
	assert.False(t, done)
	assert.Equal(t, after, dump(t, first))
}

func testNotOnANewInstall(t *testing.T) {
	d := db.OpenTestDB(t)
	before := dump(t, d)
	o := at(clearedAt)
	o.Fence = func() error { t.Error("asked for the lease with nothing to clear"); return nil }
	done, err := Run(context.Background(), d, o)
	require.NoError(t, err)
	assert.False(t, done)
	assert.Equal(t, before, dump(t, d))

	mustExec(t, d, `DELETE FROM inbox_setup`)
	done, err = Run(context.Background(), d, o)
	require.NoError(t, err, "no row is nothing to clear")
	assert.False(t, done)
}

// TestFreshStart_LeaseLostInside: the fence is asked once, with the write
// lock held; a refusal writes nothing, not even a reason, and the next hold
// clears.
func TestFreshStart_LeaseLostInside(t *testing.T) {
	d, path := oldInboxFile(t)
	other, err := db.OpenExistingRW(path, 10*time.Millisecond)
	require.NoError(t, err)
	t.Cleanup(func() { _ = other.Close() })
	before := dump(t, d)
	asked, refusal := 0, errors.New("another epoch")
	o := at(clearedAt)
	o.Fence = func() error {
		asked++
		_, err := other.Exec(`UPDATE inbox_setup SET words = 'x'`)
		assert.Error(t, err, "the write lock is held")
		return refusal
	}
	done, err := Run(context.Background(), d, o)
	require.ErrorIs(t, err, ErrLeaseLost)
	require.ErrorIs(t, err, refusal)
	assert.False(t, done)
	assert.Equal(t, 1, asked)
	assert.Equal(t, before, dump(t, d))

	o.Fence = func() error { return nil }
	requireDone(t, d, o)
}

// TestFreshStart_UsedModulesStaySetUp (P18).
func TestFreshStart_UsedModulesStaySetUp(t *testing.T) {
	d := oldInbox(t)
	for i, id := range []string{"workbench", "watchman", "meetings", "catch-up", "digests", "people", "memory", "statistics", "tracks",
		"morning-brief", "idea-finder", "track-my-threads"} {
		mustExec(t, d, `INSERT INTO module_state (module_id, set_up_at) VALUES (?, ?)`, id, 1000+i)
	}
	before := dump(t, d)["module_state"]
	require.Len(t, before, 12)
	requireDone(t, d, at(clearedAt))
	assert.Equal(t, before, dump(t, d)["module_state"])
}

func eventVersions(t *testing.T, d *db.DB) []string {
	t.Helper()
	return texts(t, d, `SELECT source || ' ' || account_id || ' ' || ref || ' ' || substr(version, 23) FROM inbox_fresh_seen WHERE kind = 'event' ORDER BY rowid`)
}

// A Google calendar that lost its account, and an event whose calendar row is
// gone, are remembered under account 0.
func TestFreshStart_AccountlessCalendar(t *testing.T) {
	d := oldInbox(t)
	mustExec(t, d, `UPDATE calendar_calendars SET account_id = NULL WHERE id = 'team'`)
	mustExec(t, d, `PRAGMA foreign_keys = OFF`)
	mustExec(t, d, `INSERT INTO calendar_events (id, calendar_id, start_time, end_time) VALUES ('ev0', 'gone', '2027-01-01T10:00:00Z', '2027-01-01T11:00:00Z')`)
	mustExec(t, d, `PRAGMA foreign_keys = ON`)
	requireDone(t, d, at(clearedAt))
	assert.Equal(t, []string{"calendar 4 caldav:4:ev confirmed|no", "google 0 ev0 confirmed|no", "google 0 ev1 confirmed|yes"}, eventVersions(t, d))
}

// An event whose attendees cannot be read, and every event while no address
// of the owner is known, say so in their version.
func TestFreshStart_UnreadableAttendees(t *testing.T) {
	d := oldInbox(t)
	mustExec(t, d, `UPDATE calendar_events SET attendees = '{not json' WHERE id = 'ev1'`)
	requireDone(t, d, at(clearedAt))
	assert.Equal(t, []string{"calendar 4 caldav:4:ev confirmed|no", "google 1 ev1 confirmed|unknown"}, eventVersions(t, d))

	d = oldInbox(t)
	mustExec(t, d, `UPDATE google_accounts SET email = '' WHERE id = 1`)
	mustExec(t, d, `DELETE FROM google_accounts WHERE id = 2`)
	mustExec(t, d, `UPDATE email_accounts SET email_address = ''`)
	requireDone(t, d, at(clearedAt))
	assert.Equal(t, []string{"calendar 4 caldav:4:ev confirmed|unknown", "google 1 ev1 confirmed|unknown"}, eventVersions(t, d))
}

// journalled installs the triggers of a Mac linked to an always-on host and
// empties their log.
func journalled(t *testing.T, d *db.DB) {
	t.Helper()
	_, err := journal.InstallTriggers(context.Background(), d.DB, journal.RolePrimary)
	require.NoError(t, err)
	mustExec(t, d, `DELETE FROM handback_log`)
}

// The same over the real journal and relay, without the settings record, so
// the host has the moment from the marker alone: with any batch of the
// clearing it knows when, and once one old card is gone it knows every old
// record. Everything older has shipped here. A card whose own change was still
// to ship when the Inbox was cleared is not covered: its deletion takes the
// place of that change, and can arrive before the marker.
func TestFreshStart_SeenBeforeDeletesInEveryBatch(t *testing.T) {
	const mac, pi = "mac", "pi"
	w := simtest.New(t, mac, pi)
	m := w.Node(simtest.NodeConfig{ID: mac, Peer: pi, Primary: mac, Role: journal.RolePrimary})
	h := w.Node(simtest.NodeConfig{ID: pi, Peer: mac, Primary: mac, Role: journal.RoleAOH,
		Edit: func(c *host.Config) { c.RecipeDir = t.TempDir() }})
	m.Tick()
	seedOldInbox(t, m.Store)
	unlogged(t, m.Store, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 12000)
		INSERT INTO gmail_messages (account_id, id) SELECT 1, printf('%016x', i) FROM n`)
	mustExec(t, h.Store, `INSERT INTO google_accounts (id, email) VALUES (5, 'second@example.com'), (6, '`+ownerMail+`')`)
	mustExec(t, h.Store, `INSERT INTO email_accounts (id, provider, email_address, folder) VALUES (3, 'imap', '`+ownerMail+`', 'INBOX')`)
	// The folders reach the host in the config record, which is not here.
	mustExec(t, h.Store, `INSERT INTO inbox_folders (id, kind, parent_id, slug, title) SELECT 13, 'owner', id, 'leaf', 'Leaf' FROM inbox_folders WHERE kind = 'root'`)
	for _, n := range []*simtest.Node{m, h} {
		mustExec(t, n.Store, `INSERT INTO slack_accounts (id, team_id, current_user_id) VALUES (1, 'T1', '1:U1')`)
		mustExec(t, n.Store, `UPDATE jira_accounts SET owner_account_id = 'me'`)
		mustExec(t, n.Store, `INSERT INTO calendar_accounts (id, provider, username, url) VALUES (4, 'caldav', 'u', 'https://dav.example.com/')`)
	}
	mustExec(t, h.Store, `INSERT INTO jira_accounts (id, cloud_id, site_url, owner_account_id) VALUES (1, 'c', 'https://acme.example.com', 'me')`)
	for _, n := range []*simtest.Node{m, h} {
		_, err := accounts.VerifyOwn(t.Context(), n.DB)
		require.NoError(t, err)
	}
	const olds = `SELECT (SELECT count(*) FROM inbox_items) || '/' || (SELECT count(*) FROM automation_outputs WHERE kind = 'inbox') || '/' || (SELECT count(*) FROM briefings)`
	m.Tick()
	h.Tick()
	require.Equal(t, "2/2/2", scanOne[string](t, h.Store, olds), "the host has the old Inbox")
	before := scanOne[int64](t, m.Store, `SELECT shipped_seq FROM handback_ship_state`)

	requireDone(t, m.Store, at(clearedAt))
	m.Tick()
	want := scanOne[int](t, m.Store, `SELECT count(*) FROM inbox_fresh_seen`)
	last := scanOne[int64](t, m.Store, `SELECT shipped_seq FROM handback_ship_state`)
	require.Greater(t, last-before, int64(1), "the clearing takes more than one batch")

	require.Zero(t, scanOne[int64](t, h.Store, `SELECT fresh_start_at FROM inbox_setup`), "the settings record is not here")
	var old []Record // as the host names them
	for _, k := range []struct {
		source string
		kind   Kind
		query  string
	}{
		{SourceGoogle, KindMail, `SELECT account_id || ' ' || id FROM gmail_messages`},
		{SourceImap, KindMail, `SELECT account_id || ' ' || uidvalidity || ':INBOX:' || uid FROM imap_messages`},
		{SourceJira, KindComment, `SELECT account_id || ' ' || id FROM jira_comments`},
		{SourceGoogle, KindBrief, `SELECT DISTINCT '0 ' || date FROM briefings`},
	} {
		refs := texts(t, h.Store, k.query)
		require.NotEmpty(t, refs, k.query)
		for _, r := range refs {
			account, ref, _ := strings.Cut(r, " ")
			id, err := strconv.ParseInt(account, 10, 64)
			require.NoError(t, err)
			old = append(old, Record{Source: k.source, AccountID: id, Kind: k.kind, Ref: ref})
		}
	}

	partial := false
	for seq := before + 1; seq <= last; seq++ {
		h.View.SetHide(func(name string) bool {
			for s := seq + 1; s <= last; s++ {
				if simtest.JournalOf(name, mac, uint64(s)) {
					return true
				}
			}
			return false
		})
		h.Tick()
		require.Equal(t, seq, scanOne[int64](t, h.Store, `SELECT applied_seq FROM handback_applied WHERE writer_host = 'mac'`))
		count := scanOne[int](t, h.Store, `SELECT count(*) FROM inbox_fresh_seen`)
		require.Positivef(t, count, "batch %d is of the clearing", seq)
		s, err := Load(t.Context(), h.Store)
		require.NoError(t, err)
		assert.Equalf(t, clearedAt.Unix(), s.T, "after batch %d the host knows when", seq)
		unseen := 0
		for _, r := range old {
			if !seen(t, s, r) {
				unseen++
			}
		}
		if left := scanOne[string](t, h.Store, olds); left != "2/2/2" {
			assert.Equalf(t, want, count, "after batch %d the old Inbox is %s", seq, left)
			assert.Zerof(t, unseen, "of %d old records are new after batch %d", len(old), seq)
		} else {
			partial = true
			assert.Lessf(t, unseen, len(old), "after batch %d some are known", seq)
		}
	}
	assert.True(t, partial, "a cut left what is remembered here and the deletions behind")
	assert.Equal(t, "0/0/0", scanOne[string](t, h.Store, olds))
	assert.Equal(t, want, scanOne[int](t, h.Store, `SELECT count(*) FROM inbox_fresh_seen`))
}

// unlogged writes as journal.Apply does: the triggers log nothing.
func unlogged(t *testing.T, d *db.DB, query string) {
	t.Helper()
	mustExec(t, d, `INSERT INTO handback_applying (id) VALUES (1)`)
	mustExec(t, d, query)
	mustExec(t, d, `DELETE FROM handback_applying`)
}

// Children go before their parents; the root and Needs approval stay.
func TestFreshStart_NestedFolders(t *testing.T) {
	d := oldInbox(t)
	mustExec(t, d, `CREATE TEMP TABLE gone (id INTEGER)`)
	mustExec(t, d, `CREATE TEMP TRIGGER log_gone AFTER DELETE ON main.inbox_folders BEGIN INSERT INTO gone (id) VALUES (OLD.id); END`)
	revision := scanOne[int64](t, d, `SELECT revision FROM inbox_folder_state`)
	requireDone(t, d, at(clearedAt))
	assert.Equal(t, []string{"13", "12", "11"}, texts(t, d, `SELECT id FROM gone ORDER BY rowid`))
	assert.Equal(t, []string{"root", "approvals"}, texts(t, d, `SELECT kind FROM inbox_folders ORDER BY id`))
	assert.Equal(t, revision+1, scanOne[int64](t, d, `SELECT revision FROM inbox_folder_state`))
}

// The always-on host receives the rows in the order they were written: what
// is old is known there before the old cards go.
func TestFreshStart_SeenBeforeDeletes(t *testing.T) {
	d := oldInbox(t)
	journalled(t, d)
	requireDone(t, d, at(clearedAt))
	assert.Equal(t, 12, scanOne[int](t, d, `SELECT count(*) FROM handback_log WHERE tbl = 'inbox_fresh_seen'`))
	assert.Equal(t, `["google",0,"cleared","inbox"]`, scanOne[string](t, d, `SELECT nkey FROM handback_log ORDER BY rowid LIMIT 1`),
		"the moment of the clearing is its first row")
	assert.Equal(t, 1, scanOne[int](t, d, `SELECT count(*) FROM handback_log WHERE nkey = '["google",0,"cleared","inbox"]' AND account_id IS NULL`),
		"it ships with no account")
	assert.Equal(t, []string{"automation_outputs", "briefings", "inbox_items"},
		texts(t, d, `SELECT DISTINCT tbl FROM handback_log WHERE op = 'delete' ORDER BY tbl`))
	assert.Less(t, scanOne[int](t, d, `SELECT max(rowid) FROM handback_log WHERE tbl = 'inbox_fresh_seen'`),
		scanOne[int](t, d, `SELECT min(rowid) FROM handback_log WHERE op = 'delete'`))
	assert.Equal(t, 1, scanOne[int](t, d, `SELECT count(*) FROM handback_log WHERE tbl = 'inbox_fresh_seen'
		AND nkey = '["google",0,"brief","2026-12-31"]' AND account_id IS NULL`), "the brief ships with no account")
}

// Folders whose parents form a loop cannot be deleted level by level. The
// store never makes one; if a damaged tree has it, nothing is cleared rather
// than a part of it.
func TestFreshStart_FoldersInALoop(t *testing.T) {
	d := oldInbox(t)
	mustExec(t, d, `UPDATE inbox_folders SET parent_id = 13 WHERE id = 11`)
	before := dump(t, d)
	done, err := Run(context.Background(), d, at(clearedAt))
	require.Error(t, err)
	assert.False(t, done)
	requireUntouched(t, before, d)
	_, _, reason := setup(t, d)
	assert.Contains(t, reason, "deleting the folders: ")
}

func TestFreshStart_LinksCopied(t *testing.T) {
	d := oldInbox(t)
	mustExec(t, d, `INSERT INTO tracks (id, text) VALUES (1, 'watch')`)
	for i, e := range [][2]string{{"inbox", "1"}, {"inbox", "2"}, {"digest", "1"}, {"inbox", "1x"}, {"inbox", "99"}, {"inbox", ""}} {
		mustExec(t, d, `INSERT INTO track_events (id, track_id, source_type, source_id) VALUES (?, 1, ?, ?)`, i+1, e[0], e[1])
	}
	requireDone(t, d, at(clearedAt))
	assert.Equal(t, []string{"https://acme.example.com/p1", "", "", "", "", ""},
		texts(t, d, `SELECT source_permalink FROM track_events ORDER BY id`))
}

func setHoldLimit(t *testing.T, limit time.Duration) {
	t.Helper()
	prev := holdLimit
	holdLimit = limit
	t.Cleanup(func() { holdLimit = prev })
}

// sleepPast sleeps up to the limit's end and then a little more, for its timer
// would race the steps left. Two sleeps: a process that stands still around
// the end wakes up with the second one ahead of it.
func sleepPast(end time.Time, more time.Duration) {
	time.Sleep(time.Until(end))
	time.Sleep(more)
}

// testTooLongIsUndone (C147): past the limit the clearing is
// undone, also when the time runs out after its last statement, and the wait
// for the lock does not count.
func testTooLongIsUndone(t *testing.T) {
	assert.Equal(t, 4*time.Second, holdLimit)
	for _, slow := range []string{"fresh_start.items", "fresh_start.done"} {
		t.Run(slow, func(t *testing.T) {
			d := oldInbox(t)
			before := dump(t, d)
			const limit = 300 * time.Millisecond
			setHoldLimit(t, limit)
			db.SetTestFault(t, func(step string) error {
				if step == slow {
					sleepPast(time.Now().Add(limit), 100*time.Millisecond)
				}
				return nil
			})
			done, err := Run(context.Background(), d, at(clearedAt))
			require.ErrorIs(t, err, context.DeadlineExceeded)
			assert.False(t, done)
			requireUntouched(t, before, d)
			_, _, reason := setup(t, d)
			assert.Contains(t, reason, ": it took too long")

			slow = "" // the next try is not slow
			setHoldLimit(t, 10*time.Minute)
			requireDone(t, d, at(clearedAt))
		})
	}
	t.Run("inside one statement", func(t *testing.T) {
		d := oldInbox(t)
		// Each deleted item counts for seconds, unless it is interrupted.
		mustExec(t, d, `CREATE VIEW slow AS WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 20000000) SELECT i FROM n`)
		mustExec(t, d, `CREATE TRIGGER slow_delete BEFORE DELETE ON inbox_items BEGIN SELECT count(*) FROM slow; END`)
		before := dump(t, d)
		setHoldLimit(t, 300*time.Millisecond)
		var last string
		db.SetTestFault(t, func(step string) error { last = step; return nil })
		start := time.Now()
		done, err := Run(context.Background(), d, at(clearedAt))
		took := time.Since(start)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		assert.False(t, done)
		assert.Less(t, took, 2*time.Second)
		assert.Equal(t, "fresh_start.error", last)
		requireUntouched(t, before, d)
		_, _, reason := setup(t, d)
		assert.Equal(t, "deleting the Inbox items: it took too long", reason, "it ended inside the DELETE")
	})
	t.Run("the wait does not count", func(t *testing.T) {
		d, path := oldInboxFile(t)
		other, err := db.Open(path)
		require.NoError(t, err)
		t.Cleanup(func() { _ = other.Close() })
		setHoldLimit(t, 2*time.Second)
		tx, err := other.Begin()
		require.NoError(t, err)
		released := make(chan error, 1)
		go func() { time.Sleep(2200 * time.Millisecond); released <- tx.Rollback() }()
		requireDone(t, d, at(clearedAt))
		require.NoError(t, <-released)
	})
}

// testSyncOutwaitsTheLimit (C147): with the limit and the wait of the
// product, a clearing that is too slow is undone before a sync that waits for
// the lock gives up: the sync loses no write.
func testSyncOutwaitsTheLimit(t *testing.T) {
	d, path := oldInboxFile(t)
	wait := time.Duration(scanOne[int](t, d, `PRAGMA busy_timeout`)) * time.Millisecond
	require.Greater(t, wait, holdLimit, "a write waits longer than the clearing may hold the lock")

	stopSync := syncPages(t, path, wait)
	var locked time.Time
	o := at(clearedAt)
	o.Fence = func() error { locked = time.Now(); return nil }
	db.SetTestFault(t, func(step string) error {
		if step == "fresh_start.items" {
			sleepPast(locked.Add(holdLimit), (wait-holdLimit)/4)
		}
		return nil
	})
	done, err := Run(context.Background(), d, o)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.False(t, done)
	pages, longest := stopSync()
	assert.Greater(t, longest, holdLimit/2, "the sync met the lock")
	assert.Equal(t, pages*200, scanOne[int](t, d, `SELECT count(*) FROM messages WHERE ts >= '1800000000'`))
	assert.Equal(t, pages*50, scanOne[int](t, d, `SELECT count(*) FROM gmail_messages WHERE id LIKE 'page-%'`))
}

// TestFreshStart_TimeOf200k logs how long a large database with texts of an
// ordinary length takes, on a Mac alone, on one linked to an always-on host,
// and on a linked one whose sync writes the whole time: the wait for the lock
// and the time under it. The limit is lifted, and with it the 5 s each of
// the two waits for the lock, so a slow machine is a number in the log and not a
// failure; testSyncOutwaitsTheLimit holds the two to each other.
func TestFreshStart_TimeOf200k(t *testing.T) {
	if testing.Short() {
		t.Skip("stores 220,000 rows")
	}
	const lifted = 10 * time.Minute
	setHoldLimit(t, lifted)
	for _, c := range []struct {
		name            string
		linked, syncing bool
	}{{"alone", false, false}, {"linked", true, false}, {"linked, syncing", true, true}} {
		t.Run(c.name, func(t *testing.T) {
			d, path := oldInboxFile(t)
			mustExec(t, d, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 80000)
				INSERT INTO gmail_messages (account_id, id, subject, snippet, body_text)
				SELECT 1, printf('%016x', (i * 2654435761) % 4294967296), 'A subject', printf('%.*c', 200, 's'), printf('%.*c', 1500, 'b') FROM n`)
			mustExec(t, d, `WITH RECURSIVE n(i) AS (SELECT 100 UNION ALL SELECT i + 1 FROM n WHERE i < 80099)
				INSERT INTO imap_messages (account_id, uid, uidvalidity, subject, snippet, body_text)
				SELECT 1, i, 7, 'A subject', printf('%.*c', 200, 's'), printf('%.*c', 1500, 'b') FROM n`)
			mustExec(t, d, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 40000)
				INSERT INTO calendar_events (id, calendar_id, start_time, end_time, description, raw_json, attendees)
				SELECT 'many' || i, 'team', '2027-01-01T10:00:00Z', '2027-01-01T11:00:00Z', printf('%.*c', 500, 'd'), printf('%.*c', 1500, 'r'), '[{"email":"bob@example.com"},{"email":"me@example.com"}]' FROM n`)
			mustExec(t, d, `WITH RECURSIVE n(i) AS (SELECT 100 UNION ALL SELECT i + 1 FROM n WHERE i < 20099)
				INSERT INTO inbox_items (id, channel_id, message_ts, sender_user_id, trigger_type, snippet, context, raw_text)
				SELECT i, '1:C1', 'ts' || i, '1:U1', 'mention', printf('%.*c', 200, 's'), printf('%.*c', 1500, 'c'), printf('%.*c', 800, 'r') FROM n`)
			if c.linked {
				journalled(t, d)
			}
			stopSync := func() (int, time.Duration) { return 0, 0 }
			if c.syncing {
				require.NoError(t, d.SetBusyTimeout(lifted))
				stopSync = syncPages(t, path, lifted)
			}
			var locked time.Time
			o := at(clearedAt)
			o.Fence = func() error { locked = time.Now(); return nil }
			start := time.Now()
			requireDone(t, d, o)
			end := time.Now()
			t.Logf("%d remembered rows and 20,002 items: waited %s, held the lock %s",
				scanOne[int](t, d, `SELECT count(*) FROM inbox_fresh_seen`),
				locked.Sub(start).Round(time.Millisecond), end.Sub(locked).Round(time.Millisecond))
			if pages, longest := stopSync(); c.syncing {
				t.Logf("the sync wrote %d pages, its longest write took %s", pages, longest.Round(time.Millisecond))
			}
		})
	}
}

// syncPages writes as a sync does, over a connection of its own and with no
// pause: a page of 200 Slack messages in one transaction, then 50 mails one
// by one. A write waits for the lock up to wait. It returns once the first
// page is stored; the function it returns ends the writing and says how many
// pages were stored and how long the longest write took.
func syncPages(t *testing.T, path string, wait time.Duration) func() (int, time.Duration) {
	t.Helper()
	d, err := db.Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	require.NoError(t, d.SetBusyTimeout(wait))
	var longest time.Duration
	timed := func(write func() error) error {
		start := time.Now()
		err := write()
		longest = max(longest, time.Since(start))
		return err
	}
	page := func(n int) error {
		msgs := make([]db.Message, 200)
		for i := range msgs {
			msgs[i] = db.Message{ChannelID: "1:C1", TS: fmt.Sprintf("%d.%06d", 1800000000+n, i), UserID: "1:U1", Text: strings.Repeat("m", 300)}
		}
		if err := timed(func() error {
			return d.WithTx(func(tx *sql.Tx) error { _, err := d.UpsertMessageBatch(tx, msgs); return err })
		}); err != nil {
			return err
		}
		for i := range 50 {
			m := db.GmailMessage{ID: fmt.Sprintf("page-%d-%d", n, i), Subject: "A subject", BodyText: strings.Repeat("b", 1500)}
			if err := timed(func() error { return d.UpsertGmailMessage(1, m) }); err != nil {
				return err
			}
		}
		return nil
	}
	require.NoError(t, page(0))
	stop, ended := make(chan struct{}), make(chan struct{})
	pages := 1
	var failed error
	go func() {
		defer close(ended)
		for {
			select {
			case <-stop:
				return
			default:
			}
			if failed = page(pages); failed != nil {
				return
			}
			pages++
		}
	}()
	end := sync.OnceValue(func() int { close(stop); <-ended; return pages })
	t.Cleanup(func() { end() })
	return func() (int, time.Duration) {
		n := end()
		require.NoError(t, failed, "the sync only waits")
		return n, longest
	}
}
