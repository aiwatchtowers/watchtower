package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aiconsent"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/fsutil"
	"watchtower/internal/orchestrator"
)

// orchestratorGen is the Now builds' model leaf: it records each call's ctx
// and blocks while hold is set.
type orchestratorGen struct {
	mu      sync.Mutex
	ctxs    []context.Context
	hold    chan struct{}
	entered chan struct{}
}

func (g *orchestratorGen) Generate(ctx context.Context, _, _, sid string) (string, *digest.Usage, string, error) {
	g.mu.Lock()
	g.ctxs = append(g.ctxs, ctx)
	hold, entered := g.hold, g.entered
	g.mu.Unlock()
	if entered != nil {
		close(entered)
	}
	if hold != nil {
		<-hold
	}
	return "Billing moves on.", nil, sid, nil
}

func (g *orchestratorGen) calls() []context.Context {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]context.Context(nil), g.ctxs...)
}

func newOrchestratorDaemon(t *testing.T, consent *fakeConsent) (*Daemon, *db.DB, *orchestratorGen, *orchestrator.NowRefresher) {
	t.Helper()
	d, database, _ := newBackfillDaemon(t)
	d.SetConsent(consent.read)
	gen := &orchestratorGen{}
	old := watchmanGeneratorFactory
	watchmanGeneratorFactory = func(*config.Config) digest.Generator { return gen }
	t.Cleanup(func() { watchmanGeneratorFactory = old })
	r := d.SetOrchestratorNow(func(context.Context) (map[int64]bool, error) { return map[int64]bool{}, nil })
	t.Cleanup(r.Close)
	return d, database, gen, r
}

// orchestratorWorkbench is a workbench with a session started a minute ago:
// with no Now row, its Now is due.
func orchestratorWorkbench(t *testing.T, database *db.DB) int64 {
	t.Helper()
	wb, err := database.CreateWorkbench("acme-web", t.TempDir())
	require.NoError(t, err)
	_, err = database.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, claude_session_id, created_at)
		VALUES (?, 'claude', 'billing', '/repo/acme-web', 'cs-1', ?)`, wb, time.Now().Add(-time.Minute).UTC().Format(time.RFC3339))
	require.NoError(t, err)
	return wb
}

func TestOrchestratorNow_PausedSkips(t *testing.T) {
	fc := newFakeConsent(consentPausedByOwner)
	d, database, gen, _ := newOrchestratorDaemon(t, fc)
	wb := orchestratorWorkbench(t, database)

	d.orchestratorPhases(context.Background(), time.Now())
	assert.Empty(t, gen.calls(), "paused: no model call")
	_, ok, err := database.GetOrchestratorNow(context.Background(), wb)
	require.NoError(t, err)
	assert.False(t, ok, "paused: the row is unchanged")

	fc.set(consentAllowed)
	d.orchestratorPhases(context.Background(), time.Now())
	require.Len(t, gen.calls(), 1, "allowed: the sweep builds")
	origin, admitted := aiconsent.OriginOf(gen.calls()[0])
	assert.Equal(t, aiconsent.OriginBackground, origin)
	assert.True(t, admitted, "the sweep runs admitted under aiPhase")
	row, ok, err := database.GetOrchestratorNow(context.Background(), wb)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, "Billing moves on.", row.Body)
}

func TestOrchestratorNow_RefreshIsOwnerStarted(t *testing.T) {
	daemonOrigin(t)
	fc := newFakeConsent(consentPausedByOwner)
	_, database, gen, r := newOrchestratorDaemon(t, fc)
	wb := orchestratorWorkbench(t, database)
	// A build a second ago: inside the five-minute floor.
	require.NoError(t, database.SaveOrchestratorNow(context.Background(), wb, "old", "Refresh", time.Now(), nil))
	gen.hold, gen.entered = make(chan struct{}), make(chan struct{})
	entered := gen.entered

	require.True(t, r.Refresh(wb))
	<-entered
	assert.False(t, r.Refresh(wb), "one build per workbench at a time")
	close(gen.hold)
	r.Close()

	calls := gen.calls()
	require.Len(t, calls, 1, "paused and inside the floor: still one call")
	origin, _ := aiconsent.OriginOf(calls[0])
	assert.Equal(t, aiconsent.OriginOwner, origin)
	assert.NoError(t, aiconsent.CheckWith(calls[0], fc.read), "the owner's gesture passes the paused backstop")
}

func TestOrchestratorDaemon_RetentionRunsDaily(t *testing.T) {
	fc := newFakeConsent(consentPausedByOwner) // a mechanical phase: runs paused too
	d, database, _, _ := newOrchestratorDaemon(t, fc)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	wb, err := database.CreateWorkbench("acme-web", t.TempDir())
	require.NoError(t, err)
	res, err := database.Exec(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
		VALUES ('', ?, ?, 0, 0)`, db.OrchestratorContextType, strconv.FormatInt(wb, 10))
	require.NoError(t, err)
	conv, err := res.LastInsertId()
	require.NoError(t, err)
	message := func(text string, at time.Time) {
		_, err := database.Exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at) VALUES (?, 'user', ?, ?)`,
			conv, text, float64(at.Unix()))
		require.NoError(t, err)
	}
	texts := func() []string {
		rows, err := database.Query(`SELECT text FROM chat_messages ORDER BY id`)
		require.NoError(t, err)
		defer rows.Close()
		var out []string
		for rows.Next() {
			var s string
			require.NoError(t, rows.Scan(&s))
			out = append(out, s)
		}
		require.NoError(t, rows.Err())
		return out
	}
	cutoff := now.Add(-14 * 24 * time.Hour)
	message("older", cutoff.Add(-time.Minute))
	message("newer", now.Add(-24*time.Hour))

	d.orchestratorPhases(context.Background(), now)
	assert.Equal(t, []string{"newer"}, texts(), "the delete runs with now − 14 days")

	message("older 2", cutoff.Add(-time.Minute))
	d.orchestratorPhases(context.Background(), now.Add(23*time.Hour))
	assert.Equal(t, []string{"newer", "older 2"}, texts(), "once a day")

	d.orchestratorPhases(context.Background(), now.Add(24*time.Hour))
	assert.Equal(t, []string{"newer"}, texts(), "a day later it runs again")
}

// A failed retention run is tried again the next cycle, not a day later.
func TestOrchestratorDaemon_RetentionRetriesAfterFailure(t *testing.T) {
	d, database, _, _ := newOrchestratorDaemon(t, newFakeConsent(consentPausedByOwner))
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	wb, err := database.CreateWorkbench("acme-web", t.TempDir())
	require.NoError(t, err)
	res, err := database.Exec(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
		VALUES ('', ?, ?, 0, 0)`, db.OrchestratorContextType, strconv.FormatInt(wb, 10))
	require.NoError(t, err)
	conv, err := res.LastInsertId()
	require.NoError(t, err)
	tx, err := database.Begin()
	require.NoError(t, err)
	require.NoError(t, db.InsertOrchestratorTurnTx(tx, "hub-old", conv, 1, db.OrchestratorTurnAccess{}, now.Add(-15*24*time.Hour)))
	require.NoError(t, tx.Commit())
	turns := func() int {
		var n int
		require.NoError(t, database.QueryRow(`SELECT COUNT(*) FROM orchestrator_turns`).Scan(&n))
		return n
	}
	_, err = database.Exec(`CREATE TRIGGER fail_turn_delete BEFORE DELETE ON orchestrator_turns
		BEGIN SELECT RAISE(ABORT, 'forced'); END`)
	require.NoError(t, err)

	d.orchestratorPhases(context.Background(), now)
	assert.Equal(t, 1, turns(), "the failed run deleted nothing")

	_, err = database.Exec(`DROP TRIGGER fail_turn_delete`)
	require.NoError(t, err)
	d.orchestratorPhases(context.Background(), now.Add(time.Hour))
	assert.Zero(t, turns(), "the next cycle runs it again")
}

// An owner's Refresh binds the routing current at its click, like the
// daemon's other on-demand model calls, so a provider change made after
// the daemon started reaches it.
func TestOrchestratorNow_RefreshBindsCurrentRouting(t *testing.T) {
	d, database, gen, r := newOrchestratorDaemon(t, newFakeConsent(consentAllowed))
	wb := orchestratorWorkbench(t, database)
	var generation atomic.Int32
	d.routingJob = func(ctx, fetchCtx context.Context) (context.Context, context.Context) {
		g := generation.Load()
		return context.WithValue(ctx, routingGenKey{}, g), context.WithValue(fetchCtx, routingGenKey{}, g)
	}

	gen.entered = make(chan struct{})
	entered := gen.entered

	generation.Store(2) // a routing reload after the start
	require.True(t, r.Refresh(wb))
	<-entered
	r.Close()
	calls := gen.calls()
	require.Len(t, calls, 1)
	assert.Equal(t, int32(2), calls[0].Value(routingGenKey{}), "the Refresh ran under the routing current at the click")
}

// A hung model call in the Now sweep does not hold up retention: retention
// runs first, and is done while the model still hangs.
func TestOrchestratorDaemon_HungModelDoesNotBlockRetention(t *testing.T) {
	d, database, gen, _ := newOrchestratorDaemon(t, newFakeConsent(consentAllowed))
	wb := orchestratorWorkbench(t, database)
	res, err := database.Exec(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
		VALUES ('', ?, ?, 0, 0)`, db.OrchestratorContextType, strconv.FormatInt(wb, 10))
	require.NoError(t, err)
	conv, err := res.LastInsertId()
	require.NoError(t, err)
	now := time.Now()
	_, err = database.Exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at) VALUES (?, 'user', 'older', ?)`,
		conv, float64(now.Add(-15*24*time.Hour).Unix()))
	require.NoError(t, err)
	gen.hold, gen.entered = make(chan struct{}), make(chan struct{})
	hold, entered := gen.hold, gen.entered

	done := make(chan struct{})
	go func() {
		defer close(done)
		d.orchestratorPhases(context.Background(), now)
	}()
	// Released and joined even when a require below fails.
	t.Cleanup(func() {
		close(hold)
		<-done
	})
	<-entered // the model hangs
	var n int
	require.NoError(t, database.QueryRow(`SELECT COUNT(*) FROM chat_messages`).Scan(&n))
	assert.Zero(t, n, "retention ran before the hung build")
}

// The retention clock is wall time: a monotonic reading stops while the Mac
// sleeps, so a day measured on it can last several.
func TestOrchestratorDaemon_RetentionWallClock(t *testing.T) {
	d, _, _, _ := newOrchestratorDaemon(t, newFakeConsent(consentPausedByOwner))
	now := time.Now() // carries a monotonic reading
	d.orchestratorPhases(context.Background(), now)
	assert.Equal(t, now.Round(0), d.orchestratorRetain, "stored without the monotonic reading")
	assert.NotContains(t, d.orchestratorRetain.String(), "m=")
}

// settleFx is an orchestrator daemon over a database file (the sweep locks
// beside it) with one executing action of a Watchman chat.
func settleFx(t *testing.T) (d *Daemon, database *db.DB, conv, id int64) {
	t.Helper()
	d, _, _, _ = newOrchestratorDaemon(t, newFakeConsent(consentPausedByOwner)) // mechanical: runs paused too
	database, err := db.Open(filepath.Join(t.TempDir(), "w.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = database.Close() })
	d.SetDB(database)
	wb, err := database.CreateWorkbench("acme-web", t.TempDir())
	require.NoError(t, err)
	res, err := database.Exec(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
		VALUES ('', ?, ?, 0, 0)`, db.OrchestratorContextType, strconv.FormatInt(wb, 10))
	require.NoError(t, err)
	conv, err = res.LastInsertId()
	require.NoError(t, err)
	res, err = database.Exec(`INSERT INTO agent_actions (tool, args_json, reason, surface, conversation_id, context_type, context_id,
		turn_id, status) VALUES ('set_project_goal', '{"text":"Ship billing"}', 'asked', 'orchestrator', ?, ?, ?, 't1', 'executing')`,
		conv, db.OrchestratorContextType, strconv.FormatInt(wb, 10))
	require.NoError(t, err)
	id, err = res.LastInsertId()
	require.NoError(t, err)
	return d, database, conv, id
}

func actionState(t *testing.T, database *db.DB, id int64) (status, reason string) {
	t.Helper()
	require.NoError(t, database.QueryRow(`SELECT status, error FROM agent_actions WHERE id = ?`, id).Scan(&status, &reason))
	return status, reason
}

// The cycle settles an orchestrator action whose process went away; a live
// turn holding its turn lock keeps it (the lock's path is held equal to
// chatstore's by the orchestrator package's external test).
func TestOrchestratorDaemon_SettlesInterrupted(t *testing.T) {
	d, database, conv, id := settleFx(t)
	dir, err := orchestrator.DatabaseDir(context.Background(), database)
	require.NoError(t, err)
	lock := filepath.Join(dir, "chat_turns", strconv.FormatInt(conv, 10)+".lock")
	require.NoError(t, os.MkdirAll(filepath.Dir(lock), 0o700))
	unlock, err := fsutil.LockFile(context.Background(), lock)
	require.NoError(t, err)
	d.orchestratorPhases(context.Background(), time.Now())
	status, _ := actionState(t, database, id)
	assert.Equal(t, "executing", status, "the turn is alive")
	unlock()

	d.orchestratorPhases(context.Background(), time.Now())
	status, reason := actionState(t, database, id)
	assert.Equal(t, "failed", status)
	assert.Equal(t, orchestrator.InterruptedReason, reason)
}
