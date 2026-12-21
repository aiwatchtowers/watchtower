package daemon

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"log"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/slack-go/slack"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/linear"
	"watchtower/internal/policy/policytest"
	"watchtower/internal/purge"
	"watchtower/internal/reactioncmd"
)

func setPurge(d *Daemon, on bool) { d.config.Privacy.PurgeRevokedData = &on }

// seedRevokedLinear creates a Linear account revoked `ago` with one team,
// issue and comment.
func seedRevokedLinear(t *testing.T, database *db.DB, ago time.Duration) int64 {
	t.Helper()
	id, err := database.CreateLinearAccount("")
	require.NoError(t, err)
	revokedAt := time.Now().Add(-ago).UTC().Format(time.RFC3339)
	for _, q := range []string{
		fmt.Sprintf(`UPDATE linear_accounts SET status = 'revoked', error = 'gone', revoked_at = '%s' WHERE id = %d`, revokedAt, id),
		fmt.Sprintf(`INSERT INTO linear_teams (account_id, id, key, name) VALUES (%d, 't1', 'ENG', 'Eng')`, id),
		fmt.Sprintf(`INSERT INTO linear_issues (account_id, id, key, team_id, title, created_at, updated_at, synced_at) VALUES (%d, 'i1', 'ENG-1', 't1', 'x', '2026-01-01', '2026-01-01', '2026-01-01')`, id),
		fmt.Sprintf(`INSERT INTO linear_comments (account_id, id, issue_id, issue_key, created_at, updated_at, synced_at) VALUES (%d, 'c1', 'i1', 'ENG-1', '2026-01-01', '2026-01-01', '2026-01-01')`, id),
	} {
		_, err := database.Exec(q)
		require.NoError(t, err, q)
	}
	return id
}

func linearRowCount(t *testing.T, database *db.DB, id int64) int {
	t.Helper()
	var n int
	require.NoError(t, database.QueryRow(`SELECT
		(SELECT COUNT(*) FROM linear_teams WHERE account_id = ?) +
		(SELECT COUNT(*) FROM linear_issues WHERE account_id = ?) +
		(SELECT COUNT(*) FROM linear_comments WHERE account_id = ?)`, id, id, id).Scan(&n))
	return n
}

// LINEAR-03 (amended, #601): with the purge off, a revoked account keeps
// every linear_* row however long it has been revoked, and nothing is
// scheduled.
func TestLinear03_PurgeOffKeepsData(t *testing.T) {
	d, database := newLinearTestDaemon(t)
	setPurge(d, false)
	id := seedRevokedLinear(t, database, 10*24*time.Hour)

	d.phaseAccountPurge(context.Background())

	assert.Equal(t, 3, linearRowCount(t, database, id), "purge off: data is kept")
	rows, err := database.ListAccountPurges(false)
	require.NoError(t, err)
	assert.Empty(t, rows, "purge off: nothing is scheduled")
	acc, err := database.GetLinearAccount(id)
	require.NoError(t, err)
	assert.Equal(t, "revoked", acc.Status)
}

// LINEAR-03 (amended, #601): a scheduled purge of a revoked account is
// cancelled by a login, and the data stays.
func TestLinear03_PurgeScheduledCancelledByReconnect(t *testing.T) {
	d, database := newLinearTestDaemon(t)
	setPurge(d, true)
	id := seedRevokedLinear(t, database, time.Hour)

	d.phaseAccountPurge(context.Background())
	open, err := database.ListAccountPurges(true)
	require.NoError(t, err)
	require.Len(t, open, 1, "a revoked account is scheduled at once, for the notice")
	assert.Equal(t, "scheduled", open[0].State)
	assert.Equal(t, 3, linearRowCount(t, database, id), "within the grace period nothing is deleted")

	require.NoError(t, database.SetLinearAccountAuthState(id, "ok", "")) // the login
	d.phaseAccountPurge(context.Background())

	open, err = database.ListAccountPurges(true)
	require.NoError(t, err)
	assert.Empty(t, open)
	all, err := database.ListAccountPurges(false)
	require.NoError(t, err)
	require.Len(t, all, 1)
	assert.Equal(t, "cancelled", all[0].State)
	assert.Equal(t, 3, linearRowCount(t, database, id))
}

// With the purge on, a due revoked account is purged and its syncer skipped
// on the same cycle; another account syncs as usual.
func TestPhaseAccountPurge_DueRevokedPurgedAndSyncerSkipped(t *testing.T) {
	d, database := newLinearTestDaemon(t)
	setPurge(d, true)
	id := seedRevokedLinear(t, database, 10*24*time.Hour)
	other, err := database.CreateLinearAccount("")
	require.NoError(t, err)
	// Scheduled earlier (the 72 h notice ago) and now due.
	_, err = database.ScheduleAccountPurge("linear", id, "revoked", time.Now().Add(-time.Minute).UTC().Format(time.RFC3339))
	require.NoError(t, err)
	_, err = database.Exec(`UPDATE account_purges SET scheduled_at = ?`,
		time.Now().Add(-purge.Grace-time.Minute).UTC().Format(time.RFC3339))
	require.NoError(t, err)

	purgedRan, otherRan := 0, 0
	d.linearSyncers = []linearAccountSyncer{
		fakeLinearSyncer{id: id, err: fmt.Errorf("refresh: %w", linear.ErrAuthRevoked), ran: &purgedRan},
		fakeLinearSyncer{id: other, ran: &otherRan},
	}
	d.phaseAccountPurge(context.Background())
	d.phaseLinearSync(context.Background())

	assert.Equal(t, 0, linearRowCount(t, database, id), "the purged account's rows are gone")
	acc, err := database.GetLinearAccount(id)
	require.NoError(t, err)
	assert.Equal(t, "purged", acc.Status, "the revoked write of a skipped syncer cannot reach the row")
	assert.Equal(t, 0, purgedRan, "a purged account's syncer is skipped")
	assert.Equal(t, 1, otherRan)
	all, err := database.ListAccountPurges(false)
	require.NoError(t, err)
	require.Len(t, all, 1)
	assert.Equal(t, "done", all[0].State)
	assert.Equal(t, int64(3), all[0].RowsDeleted)
}

// Turning the purge off cancels a scheduled row and writes nothing else.
func TestPhaseAccountPurge_OffCancelsScheduled(t *testing.T) {
	d, database := newLinearTestDaemon(t)
	setPurge(d, true)
	id := seedRevokedLinear(t, database, time.Hour)
	d.phaseAccountPurge(context.Background())
	setPurge(d, false)
	d.phaseAccountPurge(context.Background())

	all, err := database.ListAccountPurges(false)
	require.NoError(t, err)
	require.Len(t, all, 1)
	assert.Equal(t, "cancelled", all[0].State)
	assert.Equal(t, 3, linearRowCount(t, database, id))
}

// PURGE-01 (owner decision 2026-11-23): with nothing set — no setting, no
// policy — the purge is off, so a pass cancels a row
// scheduled earlier (here already due) and deletes nothing.
func TestPurge01_UnsetSwitchCancelsAndKeepsData(t *testing.T) {
	d, database := newLinearTestDaemon(t)
	d.config.Privacy.PurgeRevokedData = nil
	policytest.Set(t, nil)
	id := seedRevokedLinear(t, database, 10*24*time.Hour)
	_, err := database.ScheduleAccountPurge("linear", id, "revoked", time.Now().Add(-time.Minute).UTC().Format(time.RFC3339))
	require.NoError(t, err)
	// Scheduled the 72 h notice ago: with the switch on, this pass would run it.
	_, err = database.Exec(`UPDATE account_purges SET scheduled_at = ?`,
		time.Now().Add(-purge.Grace-time.Minute).UTC().Format(time.RFC3339))
	require.NoError(t, err)

	d.phaseAccountPurge(context.Background())

	all, err := database.ListAccountPurges(false)
	require.NoError(t, err)
	require.Len(t, all, 1)
	assert.Equal(t, "cancelled", all[0].State)
	assert.Equal(t, 3, linearRowCount(t, database, id), "off by default: data is kept")
	acc, err := database.GetLinearAccount(id)
	require.NoError(t, err)
	assert.Equal(t, "revoked", acc.Status)
}

// zeroGraceRevokedLinear sets PurgeGraceHours 0 with the purge on, seeds a
// revoked Linear account, runs a start-of-cycle pass (which schedules the
// row and must not run it) and backdates the row a minute, as if scheduled
// in an earlier cycle; then a second start-of-cycle pass must not run it
// either: no sync has happened since.
func zeroGraceRevokedLinear(t *testing.T) (*Daemon, *db.DB, int64) {
	t.Helper()
	d, database := newLinearTestDaemon(t)
	setPurge(d, true)
	policytest.Set(t, map[string]any{"PurgeGraceHours": int64(0)})
	id := seedRevokedLinear(t, database, time.Hour)

	d.phaseAccountPurge(context.Background())
	open, err := database.ListAccountPurges(true)
	require.NoError(t, err)
	require.Len(t, open, 1)
	assert.Equal(t, "scheduled", open[0].State, "grace 0: not run by the pass that schedules it")
	earlier := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
	_, err = database.Exec(`UPDATE account_purges SET scheduled_at = ?, due_at = ?`, earlier, earlier)
	require.NoError(t, err)

	d.phaseAccountPurge(context.Background())
	open, err = database.ListAccountPurges(true)
	require.NoError(t, err)
	require.Len(t, open, 1)
	assert.Equal(t, "scheduled", open[0].State, "grace 0: never run before the cycle's syncs")
	assert.Equal(t, 3, linearRowCount(t, database, id))
	return d, database, id
}

// PURGE-01 (ask #862): with a grace of 0, a sync of the next cycle that
// proves access cancels the row before it runs; the data is kept.
func TestPurge01_ZeroGraceSyncProvingAccessCancels(t *testing.T) {
	d, database, id := zeroGraceRevokedLinear(t)
	syncStart := time.Now().Add(-time.Second) // the scheduled_at above is a minute older
	ran := 0
	d.linearSyncers = []linearAccountSyncer{fakeLinearSyncer{id: id, ran: &ran}}
	d.phaseLinearSync(context.Background())
	d.phaseAccountPurgeLeases(context.Background(), syncStart)

	all, err := database.ListAccountPurges(false)
	require.NoError(t, err)
	require.Len(t, all, 1)
	assert.Equal(t, "cancelled", all[0].State)
	assert.Equal(t, 3, linearRowCount(t, database, id), "access proven: data kept")
}

// PURGE-01 (ask #862): with a grace of 0, a row whose account is still
// revoked after the next cycle's sync runs in the pass after that sync.
func TestPurge01_ZeroGraceRunsAfterTheNextSync(t *testing.T) {
	d, database, id := zeroGraceRevokedLinear(t)
	syncStart := time.Now().Add(-time.Second)
	ran := 0
	d.linearSyncers = []linearAccountSyncer{
		fakeLinearSyncer{id: id, err: fmt.Errorf("refresh: %w", linear.ErrAuthRevoked), ran: &ran},
	}
	d.phaseLinearSync(context.Background())
	// A pass whose syncs started before the row was scheduled does not run it.
	d.phaseAccountPurgeLeases(context.Background(), time.Now().Add(-time.Hour))
	assert.Equal(t, 3, linearRowCount(t, database, id))
	d.phaseAccountPurgeLeases(context.Background(), syncStart)

	all, err := database.ListAccountPurges(false)
	require.NoError(t, err)
	require.Len(t, all, 1)
	assert.Equal(t, "done", all[0].State)
	assert.Equal(t, 0, linearRowCount(t, database, id))
	assert.True(t, d.purgeHeld("linear", id), "the hold is refreshed after the run")
}

// PURGE-01 (review #601): a revoked Jira or Linear account whose next pass
// is clean ends cancelled. Neither pass writes ok (LINEAR-03); the stamped
// access_ok_at, newer than revoked_at, is what cancels the row.
func TestPurge01_CleanPassAfterRevocationCancels(t *testing.T) {
	revokedAt := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	due := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339) // already due

	t.Run("jira", func(t *testing.T) {
		d, database, _ := newJiraTestDaemon(t)
		setPurge(d, true)
		id, err := database.CreateJiraAccount(db.JiraAccount{CloudID: "c1"})
		require.NoError(t, err)
		_, err = database.Exec(`UPDATE jira_accounts SET status = 'revoked', revoked_at = ?, access_ok_at = '' WHERE id = ?`, revokedAt, id)
		require.NoError(t, err)
		_, err = database.ScheduleAccountPurge("jira", id, "revoked", due)
		require.NoError(t, err)

		d.jiraSyncers = []jiraAccountSyncer{&stubJiraSyncer{accountID: id}}
		d.phaseJiraSync(context.Background())
		d.phaseAccountPurge(context.Background())

		all, err := database.ListAccountPurges(false)
		require.NoError(t, err)
		require.Len(t, all, 1)
		assert.Equal(t, "cancelled", all[0].State, "a clean pass after the revocation cancels the purge")
		open, err := database.ListAccountPurges(true)
		require.NoError(t, err)
		assert.Empty(t, open, "and schedules no new one")
	})

	t.Run("linear", func(t *testing.T) {
		d, database := newLinearTestDaemon(t)
		setPurge(d, true)
		id := seedRevokedLinear(t, database, time.Hour)
		_, err := database.Exec(`UPDATE linear_accounts SET access_ok_at = '' WHERE id = ?`, id)
		require.NoError(t, err)
		_, err = database.ScheduleAccountPurge("linear", id, "revoked", due)
		require.NoError(t, err)

		ran := 0
		d.linearSyncers = []linearAccountSyncer{fakeLinearSyncer{id: id, ran: &ran}}
		d.phaseLinearSync(context.Background())
		d.phaseAccountPurge(context.Background())

		all, err := database.ListAccountPurges(false)
		require.NoError(t, err)
		require.Len(t, all, 1)
		assert.Equal(t, "cancelled", all[0].State)
		assert.Equal(t, 3, linearRowCount(t, database, id), "nothing deleted")
	})
}

// PURGE-01 (review #601): a Mac back after a long absence gets no false
// lease notice. The start-of-cycle pass schedules no lease; the pass after
// the syncs sees this cycle's fresh access and schedules nothing either. A
// source that stays unreached is scheduled by that later pass.
func TestPurge01_NoLeaseBeforeTheCyclesSyncs(t *testing.T) {
	d, database := newLinearTestDaemon(t)
	setPurge(d, true)
	reached, err := database.CreateLinearAccount("")
	require.NoError(t, err)
	stale := time.Now().Add(-29 * 24 * time.Hour).UTC().Format(time.RFC3339)
	_, err = database.Exec(`UPDATE linear_accounts SET access_ok_at = ?`, stale)
	require.NoError(t, err)

	d.phaseAccountPurge(context.Background())
	open, err := database.ListAccountPurges(true)
	require.NoError(t, err)
	assert.Empty(t, open, "no lease before the cycle's syncs")

	ran := 0
	d.linearSyncers = []linearAccountSyncer{fakeLinearSyncer{id: reached, ran: &ran}}
	d.phaseLinearSync(context.Background())
	d.phaseAccountPurgeLeases(context.Background(), time.Now())
	open, err = database.ListAccountPurges(true)
	require.NoError(t, err)
	assert.Empty(t, open, "the sync proved access: no lease")

	// Unreached: the later pass schedules it.
	_, err = database.Exec(`UPDATE linear_accounts SET access_ok_at = ?`, stale)
	require.NoError(t, err)
	d.phaseAccountPurgeLeases(context.Background(), time.Now())
	open, err = database.ListAccountPurges(true)
	require.NoError(t, err)
	require.Len(t, open, 1)
	assert.Equal(t, "lease", open[0].Reason)
}

// The lease pass runs after every source sync of runSync (static, the
// TestDaemon_RunSync_PollsReactionsBeforeAIPipelines precedent), and Run
// refreshes the purge hold before the startup calendar sync.
func TestDaemon_PurgePhaseOrder(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "daemon.go", nil, 0)
	require.NoError(t, err)

	run := topLevelCallOrder(daemonFunc(t, file, "Run", true))
	hold, ok := run["refreshPurgeHold"]
	require.True(t, ok, "Run must refresh the purge hold")
	assert.Less(t, hold, run["startupCalendarSync"], "the hold must be known before the startup calendar sync")

	sync := map[string]int{}
	fn := daemonFunc(t, file, "runSync", true)
	for i, stmt := range fn.Body.List {
		ast.Inspect(stmt, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
					if _, seen := sync[sel.Sel.Name]; !seen {
						sync[sel.Sel.Name] = i
					}
				}
			}
			return true
		})
	}
	leases, ok := sync["phaseAccountPurgeLeases"]
	require.True(t, ok, "runSync must schedule leases")
	for _, phase := range []string{"phaseSlackSync", "phaseCalendarSync", "phaseGmailSync", "phaseJiraSync", "phaseLinearSync", "phaseExternalSync"} {
		at, ok := sync[phase]
		require.True(t, ok, phase)
		assert.Greater(t, leases, at, "leases are scheduled after %s", phase)
	}
	assert.Less(t, sync["phaseAccountPurge"], sync["phaseSlackSync"], "due purges still run first")
}

// countingReactionLister counts reactions.list calls.
type countingReactionLister struct{ calls *int }

func (l countingReactionLister) ListUserReactions(context.Context, string) ([]slack.ReactedItem, error) {
	*l.calls++
	return nil, nil
}

// The reaction poll skips an account being purged (review #601): a running
// purge must not see the account's reactions written back.
func TestPhaseReactionCommands_SkipsPurgeHeldAccount(t *testing.T) {
	cfg := &config.Config{ReactionCommands: config.ReactionCommandsConfig{Enabled: true}}
	d, _ := newReactionTestDaemon(t, cfg)
	_, err := d.db.Exec(`INSERT INTO slack_accounts (id, team_id, team_name, current_user_id) VALUES (2, 'T2', 'other', '2:UOWNER')`)
	require.NoError(t, err)
	held, other := 0, 0
	accountsFn := func(context.Context) ([]reactioncmd.Account, error) {
		return []reactioncmd.Account{
			{AccountID: 1, OwnerID: "1:UOWNER", Lister: countingReactionLister{&held}},
			{AccountID: 2, OwnerID: "2:UOWNER", Lister: countingReactionLister{&other}},
		}, nil
	}
	d.SetReactionCommandsPipeline(reactioncmd.New(d.db, cfg, nil, nil, accountsFn, nil))
	_, err = d.db.Exec(`INSERT INTO account_purges (source, account_id, reason, due_at, state) VALUES ('slack', 1, 'revoked', '2026-01-01T00:00:00Z', 'running')`)
	require.NoError(t, err)
	d.refreshPurgeHold()

	d.phaseReactionCommands(context.Background())

	assert.Zero(t, held, "a purge-held account is not polled")
	assert.Positive(t, other, "another account still is")
}

// PURGE-02 (review #601): a failed purge releases its account — the sync
// phases run it again — while a running one holds it.
func TestRefreshPurgeHold_FailedReleases(t *testing.T) {
	d, database := newLinearTestDaemon(t)
	id := seedRevokedLinear(t, database, time.Hour)
	_, err := database.Exec(`INSERT INTO account_purges (source, account_id, reason, due_at, state) VALUES ('linear', ?, 'revoked', '2026-01-01T00:00:00Z', 'running')`, id)
	require.NoError(t, err)
	d.refreshPurgeHold()
	assert.True(t, d.purgeHeld("linear", id), "a running purge holds its account")
	_, err = database.Exec(`UPDATE account_purges SET state = 'failed'`)
	require.NoError(t, err)
	d.refreshPurgeHold()
	assert.False(t, d.purgeHeld("linear", id), "a failed purge releases it")
}

// #1769 (spec §9): a purge that failed its verify count holds its account —
// skipped by the syncs, not scheduled again — until access is confirmed after
// the failure.
func TestRefreshPurgeHold_VerifyFailureHolds(t *testing.T) {
	d, database := newLinearTestDaemon(t)
	setPurge(d, true)
	id := seedRevokedLinear(t, database, time.Hour)
	_, err := database.Exec(`INSERT INTO account_purges (source, account_id, reason, due_at, state, finished_at, error)
		VALUES ('linear', ?, 'revoked', '2026-01-01T00:00:00Z', 'failed', '2026-01-04T00:00:00Z', 'left: linear_teams=1')`, id)
	require.NoError(t, err)
	d.refreshPurgeHold()
	assert.True(t, d.purgeHeld("linear", id), "a verify failure holds its account")
	d.phaseAccountPurgeLeases(context.Background(), time.Now())
	open, err := database.ListAccountPurges(true)
	require.NoError(t, err)
	assert.Empty(t, open, "a held account is not scheduled again")
	require.NoError(t, database.MarkAccountAccessOK("linear", id))
	d.refreshPurgeHold()
	assert.False(t, d.purgeHeld("linear", id), "access after the failure releases it")
}

// Fix round 2 (R3, R4): the verify hold covers only accounts that do not
// sync anyway, and none with the purge off.
func TestRefreshPurgeHold_VerifyHoldOnlyRevokedOrRemovedAndOn(t *testing.T) {
	d, database := newLinearTestDaemon(t)
	id := seedRevokedLinear(t, database, time.Hour)
	_, err := database.Exec(`INSERT INTO account_purges (source, account_id, reason, due_at, state, finished_at, error)
		VALUES ('linear', ?, 'revoked', '2026-01-01T00:00:00Z', 'failed', '2026-01-04T00:00:00Z', 'left: linear_teams=1')`, id)
	require.NoError(t, err)
	setPurge(d, false)
	d.refreshPurgeHold()
	assert.False(t, d.purgeHeld("linear", id), "purge off: no verify hold")
	setPurge(d, true)
	d.refreshPurgeHold()
	assert.True(t, d.purgeHeld("linear", id), "purge on: a revoked account is held")
	_, err = database.Exec(`UPDATE linear_accounts SET status = 'error' WHERE id = ?`, id)
	require.NoError(t, err)
	d.refreshPurgeHold()
	assert.False(t, d.purgeHeld("linear", id), "a live account keeps syncing after a verify failure")
}

// stampLease is a writer lease with the host runner's StampsSince,
// UnmappedStampSources and RefreshStamps: held says it holds; stamps says
// the holder's stamps landed after a time (since records the last time
// asked); unmapped is the sources with a stamped key not mapped; refresh,
// when set, is the runner's on-demand tick (nil: nothing new comes in).
type stampLease struct {
	held      atomic.Bool
	stamps    atomic.Bool
	asked     atomic.Int32
	refreshed atomic.Int32
	since     atomic.Pointer[time.Time]
	unmapped  []string
	refresh   func() error
}

func (s *stampLease) HeldNow() (uint64, bool) { return 1, s.held.Load() }

func (s *stampLease) RefreshStamps(context.Context) error {
	s.refreshed.Add(1)
	if s.refresh == nil {
		return nil
	}
	return s.refresh()
}

func (s *stampLease) StampsSince(t time.Time) bool {
	s.asked.Add(1)
	s.since.Store(&t)
	return s.stamps.Load()
}

func (s *stampLease) UnmappedStampSources() []string { return s.unmapped }

// staleLinearLease is a linked daemon whose one Linear account was last
// reached 31 days ago: a lease pass that runs schedules its lease purge.
func staleLinearLease(t *testing.T, l LeaseSource) (*Daemon, *db.DB, *syncBuf) {
	t.Helper()
	d, database := newLinearTestDaemon(t)
	logs := &syncBuf{}
	d.SetLogger(log.New(logs, "", 0))
	setPurge(d, true)
	_, err := database.CreateLinearAccount("")
	require.NoError(t, err)
	_, err = database.Exec(`UPDATE linear_accounts SET access_ok_at = ?`, time.Now().Add(-31*24*time.Hour).UTC().Format(time.RFC3339))
	require.NoError(t, err)
	if l != nil {
		d.UseWorkspaceLink(writeLinkFile(t, "", true))
		d.SetWriterLease(l)
	}
	return d, database, logs
}

func openLeaseRows(t *testing.T, database *db.DB) int {
	t.Helper()
	open, err := database.ListAccountPurges(true)
	require.NoError(t, err)
	n := 0
	for _, p := range open {
		if p.Reason == purge.ReasonLease {
			n++
		}
	}
	return n
}

// TestAOHPurgeLeaseSkippedWhileJournalBehind: a linked host without the
// writer lease runs the lease pass only once its runner applied the
// holder's access stamps after the cycle's sync start (P12, PURGE-01
// amendment); before that the whole pass is skipped, logged once. A lease
// source that cannot say (no StampsSince) never runs it; the holder runs it
// as main does and is not asked.
func TestAOHPurgeLeaseSkippedWhileJournalBehind(t *testing.T) {
	t.Run("behind, then caught up", func(t *testing.T) {
		sl := &stampLease{}
		d, database, logs := staleLinearLease(t, sl)
		syncStart := time.Now()
		d.phaseAccountPurgeLeases(context.Background(), syncStart)
		d.phaseAccountPurgeLeases(context.Background(), syncStart)
		assert.Zero(t, openLeaseRows(t, database), "no pass on stale clocks")
		assert.Equal(t, int32(2), sl.refreshed.Load(), "each pass refreshes first")
		assert.Equal(t, 1, strings.Count(logs.String(), "purge lease pass held"), "logged once per change")

		sl.stamps.Store(true)
		d.phaseAccountPurgeLeases(context.Background(), syncStart)
		assert.Equal(t, 1, openLeaseRows(t, database), "the pass runs once the stamps are in")
		require.NotNil(t, sl.since.Load())
		assert.True(t, sl.since.Load().Equal(syncStart), "asked about the cycle's sync start, got %v", sl.since.Load())
		assert.Contains(t, logs.String(), "the purge lease pass on")
	})

	t.Run("a lease source without stamps", func(t *testing.T) {
		d, database, _ := staleLinearLease(t, &fakeLease{})
		d.phaseAccountPurgeLeases(context.Background(), time.Now())
		assert.Zero(t, openLeaseRows(t, database))
	})

	t.Run("no lease source", func(t *testing.T) {
		d, database, _ := staleLinearLease(t, nil)
		d.UseWorkspaceLink(writeLinkFile(t, "", true))
		d.phaseAccountPurgeLeases(context.Background(), time.Now())
		assert.Zero(t, openLeaseRows(t, database))
	})

	t.Run("holder", func(t *testing.T) {
		sl := &stampLease{}
		sl.held.Store(true)
		d, database, _ := staleLinearLease(t, sl)
		d.phaseAccountPurgeLeases(context.Background(), time.Now())
		assert.Equal(t, 1, openLeaseRows(t, database), "the holder runs it on its own clocks")
		assert.Zero(t, sl.asked.Load(), "the holder is not asked")
	})

	t.Run("unlinked", func(t *testing.T) {
		d, database, logs := staleLinearLease(t, nil)
		d.phaseAccountPurgeLeases(context.Background(), time.Now())
		assert.Equal(t, 1, openLeaseRows(t, database), "main's behaviour")
		assert.NotContains(t, logs.String(), "aoh:")
	})
}

// seedDueLinearPurge is a Linear account with three rows, the given status and
// last reached 31 days ago, with a reason row scheduled with its notice and
// due a minute ago.
func seedDueLinearPurge(t *testing.T, database *db.DB, status, reason string) int64 {
	t.Helper()
	id := seedRevokedLinear(t, database, 10*24*time.Hour)
	revokedAt := ""
	if status == "revoked" {
		revokedAt = time.Now().Add(-10 * 24 * time.Hour).UTC().Format(time.RFC3339)
	}
	_, err := database.Exec(`UPDATE linear_accounts SET status = ?, revoked_at = ?, access_ok_at = ? WHERE id = ?`,
		status, revokedAt, time.Now().Add(-31*24*time.Hour).UTC().Format(time.RFC3339), id)
	require.NoError(t, err)
	_, err = database.ScheduleAccountPurge("linear", id, reason, time.Now().Add(-time.Minute).UTC().Format(time.RFC3339))
	require.NoError(t, err)
	_, err = database.Exec(`UPDATE account_purges SET scheduled_at = ?`,
		time.Now().Add(-purge.Grace-time.Minute).UTC().Format(time.RFC3339))
	require.NoError(t, err)
	return id
}

func purgeState(t *testing.T, database *db.DB) string {
	t.Helper()
	all, err := database.ListAccountPurges(false)
	require.NoError(t, err)
	require.Len(t, all, 1)
	return all[0].State
}

// TestAOHPurgeLeaseWithNoticeWaitsForStamps: a lease row given its notice
// that fell due while the Mac was away is not run by the cycle's first
// phase on a linked host without the writer lease (a restarted one here)
// until its runner applied the holder's access stamps after the cycle's
// start (P12, PURGE-01 amendment); then it behaves as main: run while the
// clocks stay stale, cancelled once a stamp proves access. Revoke and
// removal rows run as before, and the gate is not asked for them.
func TestAOHPurgeLeaseWithNoticeWaitsForStamps(t *testing.T) {
	linked := func(t *testing.T, sl *stampLease) (*Daemon, *db.DB, *syncBuf) {
		t.Helper()
		d, database := newLinearTestDaemon(t)
		logs := &syncBuf{}
		d.SetLogger(log.New(logs, "", 0))
		setPurge(d, true)
		d.UseWorkspaceLink(writeLinkFile(t, "", true))
		d.SetWriterLease(sl)
		return d, database, logs
	}

	t.Run("held until the stamps are in, then run", func(t *testing.T) {
		sl := &stampLease{}
		d, database, logs := linked(t, sl)
		id := seedDueLinearPurge(t, database, "ok", purge.ReasonLease)
		d.phaseAccountPurge(context.Background())
		d.phaseAccountPurge(context.Background())
		assert.Equal(t, "scheduled", purgeState(t, database), "not run on stale clocks")
		assert.Equal(t, 3, linearRowCount(t, database, id))
		assert.Equal(t, 1, strings.Count(logs.String(), "due lease purges held"), "logged once per change")

		sl.stamps.Store(true)
		before := time.Now()
		d.phaseAccountPurge(context.Background())
		after := time.Now()
		assert.Equal(t, "done", purgeState(t, database), "still stale after the stamps: main's run")
		require.NotNil(t, sl.since.Load())
		since := *sl.since.Load()
		assert.False(t, since.Before(before) || since.After(after), "asked about this cycle's start, got %v", since)
		assert.Zero(t, linearRowCount(t, database, id))
		assert.Contains(t, logs.String(), "due lease purges on")
	})

	t.Run("a stamp that proves access cancels it", func(t *testing.T) {
		sl := &stampLease{}
		d, database, _ := linked(t, sl)
		id := seedDueLinearPurge(t, database, "ok", purge.ReasonLease)
		d.phaseAccountPurge(context.Background())
		assert.Equal(t, "scheduled", purgeState(t, database))

		_, err := db.ApplyPeerAccessStamp(context.Background(), database, "linear", id, time.Now())
		require.NoError(t, err)
		sl.stamps.Store(true)
		d.phaseAccountPurge(context.Background())
		assert.Equal(t, "cancelled", purgeState(t, database))
		assert.Equal(t, 3, linearRowCount(t, database, id))
	})

	// The runner's on-demand tick brings the holder's stamps in within the
	// same phase call: no tick of the runner's own in between.
	refreshing := func(database *db.DB, sl *stampLease, holderAccess time.Time, id *int64) func() error {
		return func() error {
			if _, err := db.ApplyPeerAccessStamp(context.Background(), database, "linear", *id, holderAccess); err != nil {
				return err
			}
			sl.stamps.Store(true)
			return nil
		}
	}

	t.Run("refreshed in the same cycle: a fresh stamp cancels it", func(t *testing.T) {
		sl := &stampLease{}
		d, database, _ := linked(t, sl)
		id := seedDueLinearPurge(t, database, "ok", purge.ReasonLease)
		sl.refresh = refreshing(database, sl, time.Now(), &id)
		d.phaseAccountPurge(context.Background())
		assert.Equal(t, int32(1), sl.refreshed.Load())
		assert.Equal(t, "cancelled", purgeState(t, database))
		assert.Equal(t, 3, linearRowCount(t, database, id))
	})

	t.Run("refreshed in the same cycle: still stale, it runs", func(t *testing.T) {
		sl := &stampLease{}
		d, database, _ := linked(t, sl)
		id := seedDueLinearPurge(t, database, "ok", purge.ReasonLease)
		sl.refresh = refreshing(database, sl, time.Now().Add(-40*24*time.Hour), &id)
		d.phaseAccountPurge(context.Background())
		assert.Equal(t, "done", purgeState(t, database))
		assert.Zero(t, linearRowCount(t, database, id))
	})

	t.Run("the refresh fails (relay down): held", func(t *testing.T) {
		sl := &stampLease{}
		sl.stamps.Store(true) // older stamps do not count past a failed refresh
		sl.refresh = func() error { return errors.New("relay unreachable") }
		d, database, logs := linked(t, sl)
		id := seedDueLinearPurge(t, database, "ok", purge.ReasonLease)
		d.phaseAccountPurge(context.Background())
		d.phaseAccountPurge(context.Background())
		assert.Equal(t, "scheduled", purgeState(t, database))
		assert.Equal(t, 3, linearRowCount(t, database, id))
		assert.Zero(t, sl.asked.Load(), "a failed refresh closes the gate")
		assert.Equal(t, 1, strings.Count(logs.String(), "due lease purges held until the writer lease holder's access stamps are in: relay unreachable"))
	})

	// A refresh that failed in the cycle's first phase is not tried again
	// by its lease pass (each try may wait the runner's whole budget): the
	// pass holds at once with the same reason. The next cycle tries again,
	// and a refresh that succeeded does not carry over.
	t.Run("a failed refresh is tried once per cycle", func(t *testing.T) {
		sl := &stampLease{}
		sl.refresh = func() error { return errors.New("relay unreachable") }
		d, database, logs := linked(t, sl)
		seedDueLinearPurge(t, database, "ok", purge.ReasonLease)
		other, err := database.CreateLinearAccount("")
		require.NoError(t, err)
		_, err = database.Exec(`UPDATE linear_accounts SET access_ok_at = ? WHERE id = ?`,
			time.Now().Add(-31*24*time.Hour).UTC().Format(time.RFC3339), other)
		require.NoError(t, err)

		cycle := func() {
			d.phaseAccountPurge(context.Background())
			d.phaseAccountPurgeLeases(context.Background(), time.Now())
		}
		cycle()
		assert.Equal(t, int32(1), sl.refreshed.Load(), "the lease pass reuses the first phase's failure")
		assert.Equal(t, 1, openLeaseRows(t, database), "both steps held")
		assert.Contains(t, logs.String(), "the purge lease pass held until the writer lease holder's access stamps are in: relay unreachable")
		cycle()
		assert.Equal(t, int32(2), sl.refreshed.Load(), "the next cycle tries again")

		sl.refresh = nil
		cycle()
		assert.Equal(t, int32(4), sl.refreshed.Load(), "a refresh that succeeded does not carry over")
	})

	t.Run("a revoke row still runs", func(t *testing.T) {
		sl := &stampLease{}
		d, database, _ := linked(t, sl)
		id := seedDueLinearPurge(t, database, "revoked", purge.ReasonRevoked)
		d.phaseAccountPurge(context.Background())
		assert.Equal(t, "done", purgeState(t, database))
		assert.Zero(t, linearRowCount(t, database, id))
		assert.Zero(t, sl.asked.Load(), "no lease row due: the gate is not asked")
		assert.Zero(t, sl.refreshed.Load(), "nor refreshed")
	})

	t.Run("a removed account's lease row still runs", func(t *testing.T) {
		d, database, _ := linked(t, &stampLease{})
		id := seedDueLinearPurge(t, database, "removed", purge.ReasonLease)
		d.phaseAccountPurge(context.Background())
		assert.Equal(t, "done", purgeState(t, database))
		assert.Zero(t, linearRowCount(t, database, id))
	})

	t.Run("holder", func(t *testing.T) {
		sl := &stampLease{}
		sl.held.Store(true)
		d, database, _ := linked(t, sl)
		seedDueLinearPurge(t, database, "ok", purge.ReasonLease)
		d.phaseAccountPurge(context.Background())
		assert.Equal(t, "done", purgeState(t, database), "the holder runs it on its own clocks")
		assert.Zero(t, sl.asked.Load())
		assert.Zero(t, sl.refreshed.Load())
	})
}

// staleGoogle adds a live Google account last reached 31 days ago.
func staleGoogle(t *testing.T, database *db.DB) int64 {
	t.Helper()
	res, err := database.Exec(`INSERT INTO google_accounts (email, label, client_id, access_ok_at) VALUES ('a@example.com', '', '', ?)`,
		time.Now().Add(-31*24*time.Hour).UTC().Format(time.RFC3339))
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return id
}

func leaseRowsOf(t *testing.T, database *db.DB, source string) []db.AccountPurge {
	t.Helper()
	all, err := database.ListAccountPurges(false)
	require.NoError(t, err)
	var out []db.AccountPurge
	for _, p := range all {
		if p.Source == source && p.Reason == purge.ReasonLease {
			out = append(out, p)
		}
	}
	return out
}

// TestAOHPurgeLeaseGateScope: the stamp gate of a linked host without the
// writer lease decides only the lease rows of live accounts, and it is
// asked (a runner tick) only when such a row would be scheduled or run;
// a source with a stamped account not mapped here keeps its lease rows
// held while the others go on (P12, PURGE-01 amendment).
func TestAOHPurgeLeaseGateScope(t *testing.T) {
	t.Run("a revoke row given no notice runs while the gate is shut", func(t *testing.T) {
		d, database, id := zeroGraceRevokedLinear(t)
		sl := &stampLease{}
		d.UseWorkspaceLink(writeLinkFile(t, "", true))
		d.SetWriterLease(sl)
		d.phaseAccountPurgeLeases(context.Background(), time.Now().Add(-time.Second))
		assert.Equal(t, "done", purgeState(t, database))
		assert.Zero(t, linearRowCount(t, database, id))
		assert.Zero(t, sl.refreshed.Load(), "nothing lease-related: no refresh")
	})

	t.Run("a removed account's lease is scheduled while the gate is shut", func(t *testing.T) {
		sl := &stampLease{}
		d, database, _ := staleLinearLease(t, sl)
		_, err := database.Exec(`UPDATE linear_accounts SET status = 'removed'`)
		require.NoError(t, err)
		d.phaseAccountPurgeLeases(context.Background(), time.Now())
		assert.Equal(t, 1, openLeaseRows(t, database))
		assert.Zero(t, sl.refreshed.Load())
	})

	t.Run("purge off: not asked", func(t *testing.T) {
		sl := &stampLease{}
		d, database, _ := staleLinearLease(t, sl)
		id := seedDueLinearPurge(t, database, "ok", purge.ReasonLease)
		setPurge(d, false)
		d.phaseAccountPurge(context.Background())
		d.phaseAccountPurgeLeases(context.Background(), time.Now())
		assert.Zero(t, sl.refreshed.Load())
		assert.Zero(t, sl.asked.Load())
		assert.Equal(t, 3, linearRowCount(t, database, id))
	})

	t.Run("nothing lease-related: not asked", func(t *testing.T) {
		sl := &stampLease{}
		d, database, _ := staleLinearLease(t, sl)
		_, err := database.Exec(`UPDATE linear_accounts SET access_ok_at = ?`, time.Now().UTC().Format(time.RFC3339))
		require.NoError(t, err)
		d.phaseAccountPurge(context.Background())
		d.phaseAccountPurgeLeases(context.Background(), time.Now())
		assert.Zero(t, sl.refreshed.Load())
		assert.Zero(t, openLeaseRows(t, database))
	})

	t.Run("an unmapped stamped key holds its source's lease pass only", func(t *testing.T) {
		sl := &stampLease{unmapped: []string{"google"}}
		sl.stamps.Store(true)
		d, database, logs := staleLinearLease(t, sl)
		staleGoogle(t, database)
		d.phaseAccountPurgeLeases(context.Background(), time.Now())
		assert.Len(t, leaseRowsOf(t, database, "linear"), 1, "the other source goes on")
		assert.Empty(t, leaseRowsOf(t, database, "google"), "held: its holder stamp could not land")
		assert.Contains(t, logs.String(), "held for google")

		sl.unmapped = nil
		d.phaseAccountPurgeLeases(context.Background(), time.Now())
		assert.Len(t, leaseRowsOf(t, database, "google"), 1, "mapped: scheduled as main")
	})

	t.Run("an unmapped stamped key holds its source's due lease only", func(t *testing.T) {
		sl := &stampLease{unmapped: []string{"google"}}
		sl.stamps.Store(true)
		d, database, _ := staleLinearLease(t, sl)
		_, err := database.Exec(`DELETE FROM linear_accounts`)
		require.NoError(t, err)
		linearID := seedDueLinearPurge(t, database, "ok", purge.ReasonLease)
		googleID := staleGoogle(t, database)
		_, err = database.ScheduleAccountPurge("google", googleID, purge.ReasonLease, time.Now().Add(-time.Minute).UTC().Format(time.RFC3339))
		require.NoError(t, err)
		_, err = database.Exec(`UPDATE account_purges SET scheduled_at = ?`, time.Now().Add(-purge.Grace-time.Minute).UTC().Format(time.RFC3339))
		require.NoError(t, err)
		d.phaseAccountPurge(context.Background())
		assert.Equal(t, "done", leaseRowsOf(t, database, "linear")[0].State, "the other source runs")
		assert.Zero(t, linearRowCount(t, database, linearID))
		assert.Equal(t, "scheduled", leaseRowsOf(t, database, "google")[0].State, "held")
	})
}
