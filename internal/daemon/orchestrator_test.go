package daemon

import (
	"context"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aiconsent"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/digest"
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
	require.NoError(t, database.SaveOrchestratorNow(context.Background(), wb, "old", "Refresh", time.Now()))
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
	require.NoError(t, db.InsertOrchestratorTurnTx(tx, "hub-old", conv, 1, now.Add(-15*24*time.Hour)))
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
