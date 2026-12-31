package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/link"
	"watchtower/internal/config"
	"watchtower/internal/db"
)

// freshRig is a daemon with an old Inbox (one item) that waits to be cleared.
type freshRig struct {
	t         *testing.T
	d         *Daemon
	db        *db.DB
	lease     *epochLease
	logs      *syncBuf
	rematches int
}

// newFreshRig wires the step cmd/sync.go wires; hubDir "" is a daemon that
// was never linked, else the lease is there and not held.
func newFreshRig(t *testing.T, database *db.DB, hubDir string) *freshRig {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	cfg := &config.Config{ActiveWorkspace: "test-ws"}
	require.NoError(t, os.MkdirAll(cfg.WorkspaceDir(), 0o755))
	r := &freshRig{t: t, db: database, lease: &epochLease{}, logs: &syncBuf{}}
	r.lease.epoch.Store(1)
	r.d = &Daemon{logger: log.New(r.logs, "", 0), config: cfg}
	r.d.SetDB(database)
	r.d.held.rematch = func(context.Context) (int, string, error) { r.rematches++; return 0, "rules", nil }
	r.d.held.rulesNow = func(context.Context) (string, error) { return "rules", nil }
	r.d.SetOnLeaseHeld(r.d.FreshStart)
	if hubDir != "" {
		r.d.UseWorkspaceLink(hubDir)
		r.d.SetWriterLease(r.lease)
	}
	r.oldItem("1")
	return r
}

// oldItem stores an item and makes the Inbox wait to be cleared.
func (r *freshRig) oldItem(ts string) {
	r.t.Helper()
	_, err := r.db.CreateInboxItem(db.InboxItem{ChannelID: "1:C1", MessageTS: ts, SenderUserID: "1:U1", TriggerType: "mention"})
	require.NoError(r.t, err)
	makePending(r.t, r.db)
}

func makePending(t *testing.T, database *db.DB) {
	t.Helper()
	_, err := database.Exec(`UPDATE inbox_setup SET fresh_start = 'pending', fresh_start_at = 0`)
	require.NoError(t, err)
}

func (r *freshRig) items() int { return countRows(r.t, r.db, `SELECT COUNT(*) FROM inbox_items`) }

func (r *freshRig) reason() string {
	r.t.Helper()
	s, _, err := r.db.InboxSetup(context.Background())
	require.NoError(r.t, err)
	return s.FreshStartError
}

// TestInbox11_OnlyTheLeaseHolderClears: only the Mac that holds the lease
// clears, before its first work, and tries once per process.
func TestInbox11_OnlyTheLeaseHolderClears(t *testing.T) {
	t.Run("waits for the lease", testFreshStartWaitsForTheLease)
	t.Run("never on the host", testHostNeverRunsIt)
	t.Run("never with an unreadable link", testUnreadableLinkNeverRunsIt)
	t.Run("a failure is the only try", testFailureLetsTheDaemonStart)
}

// testFreshStartWaitsForTheLease (P14): held by the host, nothing
// happens; once the lease is here the Inbox is cleared before the first gated
// phase and before the automations' first check. A later loss and return
// matches the rules again and clears nothing.
func testFreshStartWaitsForTheLease(t *testing.T) {
	ctx := context.Background()
	for name, firstCheck := range map[string]func(d *Daemon) bool{
		"a gated phase":          func(d *Daemon) bool { return d.leaseAllows("slack") },
		"the automations' probe": func(d *Daemon) bool { return d.AutomationsWriter()() },
	} {
		t.Run(name, func(t *testing.T) {
			r := newFreshRig(t, db.OpenTestDB(t), writeLinkFile(t, "", true))
			r.d.RunLeaseHeldStep(ctx)
			assert.False(t, r.d.leaseAllows("slack"))
			assert.Equal(t, 1, r.items(), "held by the host")

			r.lease.held.Store(true)
			assert.True(t, firstCheck(r.d))
			assert.Zero(t, r.items(), "cleared before the work it was asked for")
			assert.Equal(t, 1, r.rematches)

			r.oldItem("2")
			r.lease.held.Store(false)
			assert.False(t, r.d.leaseAllows("slack"))
			r.lease.epoch.Store(2)
			r.lease.held.Store(true)
			assert.True(t, r.d.leaseAllows("slack"))
			assert.Equal(t, 1, r.items(), "once per process")
			assert.Equal(t, 2, r.rematches)
		})
	}
	t.Run("unlinked: at the start", func(t *testing.T) {
		r := newFreshRig(t, db.OpenTestDB(t), "")
		r.d.RunLeaseHeldStep(ctx)
		assert.Zero(t, r.items())
		assert.Equal(t, 1, r.rematches)
		assert.Contains(t, r.logs.String(), "the old Inbox was cleared")
	})
	t.Run("a hub dir with no link", func(t *testing.T) {
		r := newFreshRig(t, db.OpenTestDB(t), t.TempDir())
		r.d.RunLeaseHeldStep(ctx)
		assert.Zero(t, r.items())
	})
	t.Run("cleared by another process", func(t *testing.T) {
		r := newFreshRig(t, db.OpenTestDB(t), "")
		_, err := r.db.Exec(`UPDATE inbox_setup SET fresh_start = 'done'`)
		require.NoError(t, err)
		r.d.RunLeaseHeldStep(ctx)
		assert.Equal(t, 1, r.rematches)
		makePending(t, r.db)
		require.NoError(t, r.d.FreshStart(ctx))
		assert.Equal(t, 1, r.items(), "that was this process's try")
	})
}

// The always-on host never clears, whatever its copy of inbox_setup says.
func testHostNeverRunsIt(t *testing.T) {
	dir := writeLinkFile(t, "", true)
	setRole(t, dir, link.RoleAOH)
	r := newFreshRig(t, db.OpenTestDB(t), dir)
	r.lease.held.Store(true)
	r.d.RunLeaseHeldStep(context.Background())
	assert.True(t, r.d.leaseAllows("slack"))
	assert.Equal(t, 1, r.items())
	assert.Equal(t, 1, r.rematches, "its rules are matched")

	setRole(t, dir, link.RolePrimary)
	require.NoError(t, r.d.FreshStart(context.Background()))
	assert.Zero(t, r.items(), "it was no try")
}

func testUnreadableLinkNeverRunsIt(t *testing.T) {
	dir := writeLinkFile(t, "", true)
	r := newFreshRig(t, db.OpenTestDB(t), dir)
	r.lease.held.Store(true)
	require.NoError(t, os.WriteFile(filepath.Join(dir, link.StateFileName), []byte("{"), 0o600))
	r.d.RunLeaseHeldStep(context.Background())
	assert.False(t, r.d.leaseAllows("slack"))
	require.NoError(t, r.d.FreshStart(context.Background()))
	assert.Equal(t, 1, r.items())
	assert.Empty(t, r.reason())
}

// testFailureLetsTheDaemonStart: the old Inbox stays and says why, the
// rules are matched, the phases run and this process does not try again. The
// log holds the reason, not the error, which can quote the owner's data.
func testFailureLetsTheDaemonStart(t *testing.T) {
	r := newFreshRig(t, db.OpenTestDB(t), "")
	tries := 0
	db.SetTestFault(t, func(step string) error {
		if step == "fresh_start.items" {
			tries++
			return errors.New("cannot convert bob@example.com")
		}
		return nil
	})
	r.d.RunLeaseHeldStep(context.Background())
	for _, phase := range []string{"slack", "inbox"} {
		assert.True(t, r.d.leaseAllows(phase))
	}
	assert.Equal(t, 1, tries)
	assert.Equal(t, 1, r.items())
	assert.Equal(t, 1, r.rematches)
	require.NotEmpty(t, r.reason())
	assert.Contains(t, r.logs.String(), r.reason())
	assert.NotContains(t, r.logs.String(), "bob@example.com")
	assert.NotContains(t, r.logs.String(), "the step of a new hold failed")

	require.NoError(t, r.d.FreshStart(context.Background()))
	assert.Equal(t, 1, tries, "not again in this process")
}

// A failed match of the rules still runs again, and the clearing does not.
func TestDaemon_FreshStartRematchFailure(t *testing.T) {
	r := newFreshRig(t, db.OpenTestDB(t), "")
	rematch := r.d.held.rematch
	r.d.held.rematch = func(context.Context) (int, string, error) { return 0, "", errors.New("database is locked") }
	r.d.RunLeaseHeldStep(context.Background())
	assert.Zero(t, r.items())
	assert.Contains(t, r.logs.String(), "the step of a new hold failed")
	r.oldItem("2")
	r.d.held.rematch = rematch
	assert.True(t, r.d.leaseAllows("slack"))
	assert.Equal(t, 1, r.rematches)
	assert.Equal(t, 1, r.items())
}

// TestDaemon_FreshStartLeaseLostInside: the lease goes, or becomes another
// hold, while the clearing waits for the database: nothing is written, no
// reason is stored, and the next hold clears.
func TestDaemon_FreshStartLeaseLostInside(t *testing.T) {
	for name, lose := range map[string]func(l *epochLease){
		"lost":         func(l *epochLease) { l.held.Store(false) },
		"another hold": func(l *epochLease) { l.epoch.Store(2) },
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "watchtower.db")
			database, err := db.Open(path)
			require.NoError(t, err)
			t.Cleanup(func() { _ = database.Close() })
			other, err := db.Open(path)
			require.NoError(t, err)
			t.Cleanup(func() { _ = other.Close() })
			r := newFreshRig(t, database, writeLinkFile(t, "", true))
			r.lease.held.Store(true)

			tx, err := other.Begin()
			require.NoError(t, err)
			released := make(chan error, 1)
			go func() {
				time.Sleep(300 * time.Millisecond) // the step waits for the lock by now
				lose(r.lease)
				released <- tx.Rollback()
			}()
			r.d.RunLeaseHeldStep(context.Background())
			require.NoError(t, <-released)
			assert.Equal(t, 1, r.items())
			assert.Empty(t, r.reason())
			assert.Equal(t, 1, r.rematches)

			r.lease.held.Store(true)
			assert.True(t, r.d.leaseAllows("slack"))
			assert.Zero(t, r.items())
		})
	}
}

// blinkLease is held but for one question, the first from inside the
// clearing: it answers "not held" and is back at once, or, with rehold,
// another hold has begun. within names another function to answer so in.
type blinkLease struct {
	rehold, blinked bool
	within          string
}

func (l *blinkLease) HeldNow() (uint64, bool) {
	pcs := make([]uintptr, 32)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(1, pcs)])
	for more := !l.blinked; more; {
		var f runtime.Frame
		if f, more = frames.Next(); strings.HasSuffix(f.Function, cmp.Or(l.within, "freshstart.Run")) {
			l.blinked = true
			return l.epoch(), l.rehold
		}
	}
	return l.epoch(), true
}

func (l *blinkLease) epoch() uint64 {
	if l.rehold && l.blinked {
		return 2
	}
	return 1
}

// Nothing gated runs between a lease lost inside the clearing and the next
// try, though the lease is held again by the time the caller asks: that check
// says no, and the next one clears first.
func TestDaemon_NothingGatedBeforeTheNextTry(t *testing.T) {
	checks := map[string]func(d *Daemon) func() bool{
		"a gated phase":          func(d *Daemon) func() bool { return func() bool { return d.leaseAllows("inbox") } },
		"the automations' probe": func(d *Daemon) func() bool { return d.AutomationsWriter() },
		"the automations' lease": func(d *Daemon) func() bool { return func() bool { return d.AutomationsLease()().Held } },
	}
	for name, check := range checks {
		for _, rehold := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, rehold=%v", name, rehold), func(t *testing.T) {
				r := newFreshRig(t, db.OpenTestDB(t), writeLinkFile(t, "", true))
				lease := &blinkLease{rehold: rehold}
				r.d.SetWriterLease(lease)
				allowed := check(r.d)

				assert.False(t, allowed(), "the old Inbox is still there")
				require.True(t, lease.blinked)
				require.Equal(t, 1, r.items())
				assert.True(t, allowed())
				assert.Zero(t, r.items())
				assert.True(t, allowed())
				assert.Equal(t, 2, r.rematches, "then the hold is done")
			})
		}
	}
	t.Run("lost before the first try", func(t *testing.T) {
		for name, check := range checks {
			t.Run(name, func(t *testing.T) {
				r := newFreshRig(t, db.OpenTestDB(t), writeLinkFile(t, "", true))
				lease := &blinkLease{within: "leaseHeldStep"}
				r.d.SetWriterLease(lease)
				allowed := check(r.d)
				assert.False(t, allowed(), "the old Inbox is still there")
				require.True(t, lease.blinked)
				require.Equal(t, 1, r.items())
				assert.Zero(t, r.rematches)
				assert.True(t, allowed())
				assert.Zero(t, r.items())
			})
		}
	})
	t.Run("the match of the rules fails too", func(t *testing.T) {
		r := newFreshRig(t, db.OpenTestDB(t), writeLinkFile(t, "", true))
		r.d.SetWriterLease(&blinkLease{})
		rematch := r.d.held.rematch
		r.d.held.rematch = func(context.Context) (int, string, error) { return 0, "", errors.New("database is locked") }
		assert.False(t, r.d.leaseAllows("inbox"))
		require.Equal(t, 1, r.items())
		r.d.held.rematch = rematch
		assert.True(t, r.d.leaseAllows("inbox"))
		assert.Zero(t, r.items())
	})
}

// A lease seen lost only inside the clearing leaves the hold not done: the
// next gated phase tries again.
func TestDaemon_FreshStartLeaseBlinks(t *testing.T) {
	r := newFreshRig(t, db.OpenTestDB(t), writeLinkFile(t, "", true))
	lease := &blinkLease{}
	r.d.SetWriterLease(lease)
	r.d.RunLeaseHeldStep(context.Background())
	require.True(t, lease.blinked)
	require.Equal(t, 1, r.items())
	assert.True(t, r.d.leaseAllows("slack"))
	assert.Zero(t, r.items())
	assert.True(t, r.d.leaseAllows("inbox"))
	assert.Equal(t, 2, r.rematches, "then the hold is done")
}

// clearAt runs the clearing at now, as the step of the hold.
func (f *mbFixture) clearAt(t *testing.T, now time.Time) {
	t.Helper()
	makePending(t, f.db)
	f.d.held.freshNow = func() time.Time { return now }
	require.NoError(t, f.d.FreshStart(context.Background()))
	require.Zero(t, countRows(t, f.db, `SELECT COUNT(*) FROM briefings`))
	require.Equal(t, 1, countRows(t, f.db, `SELECT COUNT(*) FROM inbox_setup WHERE fresh_start = 'done'`))
}

func (f *mbFixture) briefs(t *testing.T) int {
	t.Helper()
	return countRows(t, f.db, `SELECT COUNT(*) FROM briefings`)
}

func (f *mbFixture) seedBrief(t *testing.T, date string) {
	t.Helper()
	owner, err := f.db.ResolveOwner()
	require.NoError(t, err)
	_, err = f.db.UpsertBriefing(db.Briefing{WorkspaceID: "T1", UserID: owner.ID, Date: date})
	require.NoError(t, err)
}

// forgetStamp is a daemon that has no note of its own about the brief.
func (f *mbFixture) forgetStamp(t *testing.T) {
	t.Helper()
	f.d.lastBriefing = time.Time{}
	if err := os.Remove(f.d.lastBriefingPath()); !errors.Is(err, os.ErrNotExist) {
		require.NoError(t, err)
	}
}

// setLocal puts the process in another time zone: the machine it plays.
func setLocal(t *testing.T, zone *time.Location) {
	t.Helper()
	prev := time.Local
	time.Local = zone
	t.Cleanup(func() { time.Local = prev })
}

// TestDaemon_NoSecondBriefAfterTheClearing (C146).
func TestDaemon_NoSecondBriefAfterTheClearing(t *testing.T) {
	t.Run("made here", func(t *testing.T) {
		f := newMBFixture(t, nil)
		f.cycle(mbAt(10, 0))
		require.Equal(t, 1, f.briefs(t))
		stamp := f.d.lastBriefing
		f.clearAt(t, mbAt(10, 30))
		assert.True(t, stamp.Equal(f.d.lastBriefing), "the note of the real time stays")
		calls := f.gen.count()
		f.cycle(mbAt(10, 45))
		f.forgetStamp(t)
		f.cycle(mbAt(11, 0))
		f.cycle(mbAt(23, 59))
		assert.Equal(t, calls, f.gen.count(), "no AI run that day")
		assert.True(t, f.d.shouldRunBriefingAt(mbAt(9, 0).AddDate(0, 0, 1)), "the next day it comes")
	})
	t.Run("made on the other host", func(t *testing.T) {
		f := newMBFixture(t, func(cfg *config.Config) { cfg.DayPlan.Enabled = false })
		f.seedBrief(t, "2026-10-22")
		f.clearAt(t, mbAt(10, 30))
		data, err := os.ReadFile(f.d.lastBriefingPath())
		require.NoError(t, err, "the Mac's texts read this note")
		assert.NotEmpty(t, data)
		assert.True(t, sameCalendarDay(f.d.lastBriefing, mbAt(0, 0)))

		f.forgetStamp(t) // the host after a handover: only the row says so
		f.cycle(mbAt(11, 0))
		assert.Zero(t, f.gen.count())
	})
	t.Run("the note is written when an earlier process could not", func(t *testing.T) {
		f := newMBFixture(t, nil)
		f.seedBrief(t, "2026-10-22")
		f.clearAt(t, mbAt(10, 30))
		f.forgetStamp(t)
		f.d.held.freshTried = false
		require.NoError(t, f.d.FreshStart(context.Background()))
		assert.FileExists(t, f.d.lastBriefingPath())
	})
	t.Run("none made yet", func(t *testing.T) {
		f := newMBFixture(t, func(cfg *config.Config) { cfg.DayPlan.Enabled = false })
		f.seedBrief(t, "2026-10-21")
		f.clearAt(t, mbAt(8, 0))
		assert.NoFileExists(t, f.d.lastBriefingPath())
		f.cycle(mbAt(8, 30))
		assert.Zero(t, f.briefs(t), "it waits for its hour")
		f.cycle(mbAt(9, 5))
		assert.Equal(t, 1, f.briefs(t))
	})
	// The two machines may be in different time zones (C146): the date the
	// brief was made for is not always the date of the Mac that clears.
	t.Run("the host is still on the day before", func(t *testing.T) {
		setLocal(t, time.UTC)
		f := newMBFixture(t, func(cfg *config.Config) { cfg.DayPlan.Enabled = false })
		f.seedBrief(t, "2026-10-22")
		setLocal(t, time.FixedZone("UTC+2", 2*60*60))
		f.clearAt(t, time.Date(2026, 10, 23, 0, 30, 0, 0, time.Local))
		assert.True(t, f.d.shouldRunBriefingAt(time.Date(2026, 10, 23, 9, 0, 0, 0, time.Local)), "the next one comes at its hour")

		setLocal(t, time.UTC)
		f.forgetStamp(t)
		f.cycle(mbAt(22, 35))
		assert.Zero(t, f.gen.count(), "the brief of the 22nd was made")
		assert.False(t, f.d.shouldRunBriefingAt(mbAt(8, 59).AddDate(0, 0, 1)))
		assert.True(t, f.d.shouldRunBriefingAt(mbAt(9, 0).AddDate(0, 0, 1)), "on the host too")
	})
	t.Run("the host is a day ahead", func(t *testing.T) {
		setLocal(t, time.FixedZone("UTC-10", -10*60*60))
		f := newMBFixture(t, func(cfg *config.Config) { cfg.DayPlan.Enabled = false })
		f.seedBrief(t, "2026-10-21")
		f.seedBrief(t, "2026-10-22") // the host made it at 09:00 UTC
		f.clearAt(t, mbAt(23, 10).AddDate(0, 0, -1))
		f.forgetStamp(t)
		f.cycle(mbAt(9, 5))
		assert.Zero(t, f.gen.count(), "the brief of the 22nd was made")
		assert.True(t, f.d.shouldRunBriefingAt(mbAt(9, 0).AddDate(0, 0, 1)), "the next one comes at its hour")
	})
	t.Run("Run Now", func(t *testing.T) {
		f := newMBFixture(t, func(cfg *config.Config) { cfg.DayPlan.Enabled = false })
		f.seedBrief(t, "2026-10-22")
		f.clearAt(t, mbAt(10, 30))
		a, err := f.db.GetBuiltinAutomation(morningBriefID)
		require.NoError(t, err)
		_, _, err = f.db.EnqueueAutomationRun(db.EnqueueRequest{AutomationID: a.ID, Trigger: db.TriggerManual, Now: mbAt(11, 0)})
		require.NoError(t, err)
		f.cycle(mbAt(11, 0))
		assert.Equal(t, 1, f.briefs(t), "the owner's button makes it")
	})
	// Reset AI data promises the brief again; the app deletes the note too.
	t.Run("made again after Reset AI data", func(t *testing.T) {
		f := newMBFixture(t, func(cfg *config.Config) { cfg.DayPlan.Enabled = false })
		f.seedBrief(t, "2026-10-22")
		f.clearAt(t, mbAt(7, 30))
		require.NoError(t, f.db.WipeLLMData())
		f.forgetStamp(t)
		assert.False(t, f.d.shouldRunBriefingAt(mbAt(8, 59)), "before its hour it waits: the install is not new")
		assert.True(t, f.d.shouldRunBriefingAt(mbAt(9, 0)))
		assert.True(t, f.d.shouldRunBriefingAt(mbAt(15, 0)), "after it, at once")
	})
	t.Run("what was remembered cannot be read", func(t *testing.T) {
		f := newMBFixture(t, nil)
		f.seedBrief(t, "2026-10-21")
		require.True(t, f.d.shouldRunBriefingAt(mbAt(10, 0)))
		for _, table := range []string{"inbox_setup", "inbox_fresh_seen"} {
			_, err := f.db.Exec(`UPDATE inbox_setup SET fresh_start_at = 1`)
			require.NoError(t, err)
			_, err = f.db.Exec(`ALTER TABLE ` + table + ` RENAME TO hidden_table`)
			require.NoError(t, err)
			assert.False(t, f.d.shouldRunBriefingAt(mbAt(10, 0)), table)
			_, err = f.db.Exec(`ALTER TABLE hidden_table RENAME TO ` + table)
			require.NoError(t, err)
		}
	})
}

// TestBriefing_ClearedIsNotANewInstall: with no brief and no note left, a
// cleared install keeps the hour; a new one still gets its first at once.
func TestBriefing_ClearedIsNotANewInstall(t *testing.T) {
	d, database := briefingFirstRunSetup(t)
	require.True(t, d.shouldRunBriefingAt(firstRunClock(6)), "a new install")
	require.True(t, d.briefingFresh())
	seedFirstRunBriefing(t, database)
	makePending(t, database)
	d.held.rematch = func(context.Context) (int, string, error) { return 0, "", nil }
	d.held.freshNow = func() time.Time { return firstRunClock(-5) } // the evening before
	require.NoError(t, d.FreshStart(context.Background()))
	require.Zero(t, countRows(t, database, `SELECT COUNT(*) FROM briefings`))
	d.lastBriefing = time.Time{}

	assert.False(t, d.briefingFresh())
	assert.False(t, d.shouldRunBriefingAt(firstRunClock(0).Add(10*time.Minute)))
	assert.False(t, d.shouldRunBriefingAt(firstRunClock(8).Add(-time.Minute)))
	assert.True(t, d.shouldRunBriefingAt(firstRunClock(8)))

	_, err := database.Exec(`ALTER TABLE inbox_setup RENAME TO hidden_table`)
	require.NoError(t, err)
	assert.False(t, d.briefingFresh(), "in doubt the hour stays")
}
