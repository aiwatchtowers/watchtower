package db

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// planUsagePrev is the goose version before 00264_plan_usage_by_provider.
const planUsagePrev = 263

var planUsageScope = strings.Repeat("a", 64)

func seedPlanUsageV263(t *testing.T, raw *sql.DB) {
	t.Helper()
	tcExec(t, raw, `INSERT INTO plan_usage_status (id, state, reason, plan, limits_json, updated_at, plot_json, publication_proof)
		VALUES (1, 'ok', '', 'max', '[{"key":"five_hour"}]', '2026-12-01T08:00:00Z', '{"p":1}', 'proof-c')`)
	tcExec(t, raw, `INSERT INTO plan_usage_samples (taken_at, limit_key, percent, resets_at) VALUES
		('2026-12-01T08:00:00Z', 'five_hour', 12.5, '2026-12-01T10:00:00Z'),
		('2026-12-01T08:05:00Z', 'five_hour', 140, '')`)
	tcExec(t, raw, `INSERT INTO codex_plan_usage_status (id, state, plan, updated_at, scope, identity_known, ordinary_usage_allowed)
		VALUES (1, 'stale', 'plus', '2026-12-01T09:00:00Z', ?, 1, 1)`, planUsageScope)
	tcExec(t, raw, `INSERT INTO codex_plan_usage_samples (scope, limit_key, taken_at, percent, resets_at)
		VALUES (?, 'quota', '2026-12-01T09:00:00Z', 40, '2026-12-02T00:00:00Z')`, planUsageScope)
}

const (
	claudeStatusOld = `SELECT state, reason, plan, limits_json, updated_at, plot_json, publication_proof FROM plan_usage_status`
	claudeStatusNew = claudeStatusOld + ` WHERE provider = 'claude'`
	codexStatusOld  = `SELECT state, plan, updated_at, scope, identity_known, ordinary_usage_allowed FROM codex_plan_usage_status`
	codexStatusNew  = `SELECT state, plan, updated_at, scope, identity_known, ordinary_usage_allowed FROM plan_usage_status WHERE provider = 'codex'`
	claudeSamplOld  = `SELECT taken_at, limit_key, percent, resets_at FROM plan_usage_samples ORDER BY 1, 2`
	claudeSamplNew  = `SELECT taken_at, limit_key, percent, resets_at FROM plan_usage_samples WHERE provider = 'claude' AND scope = '' ORDER BY 1, 2`
	codexSamplOld   = `SELECT scope, limit_key, taken_at, percent, resets_at FROM codex_plan_usage_samples ORDER BY 1, 2, 3`
	codexSamplNew   = `SELECT scope, limit_key, taken_at, percent, resets_at FROM plan_usage_samples WHERE provider = 'codex' ORDER BY 1, 2, 3`
)

type planUsageDump struct{ claudeStatus, codexStatus, claudeSamples, codexSamples any }

func dumpPlanUsageOld(t *testing.T, raw *sql.DB) planUsageDump {
	t.Helper()
	return planUsageDump{dumpSQLRows(t, raw, claudeStatusOld), dumpSQLRows(t, raw, codexStatusOld),
		dumpSQLRows(t, raw, claudeSamplOld), dumpSQLRows(t, raw, codexSamplOld)}
}

func dumpPlanUsageNew(t *testing.T, raw *sql.DB) planUsageDump {
	t.Helper()
	return planUsageDump{dumpSQLRows(t, raw, claudeStatusNew), dumpSQLRows(t, raw, codexStatusNew),
		dumpSQLRows(t, raw, claudeSamplNew), dumpSQLRows(t, raw, codexSamplNew)}
}

// 00264 moves both providers' rows into the provider-keyed pair unchanged
// (the Claude sample over 100 % included), takes a third provider, still
// refuses an empty one and a second row per provider, and Down rebuilds the
// four old tables from the claude and codex rows only.
func TestMigration00264_PlanUsageByProvider(t *testing.T) {
	t.Parallel()
	raw := openRawDBAtVersion(t, planUsagePrev)
	seedPlanUsageV263(t, raw)
	before := dumpPlanUsageOld(t, raw)

	applyNextMigration(t, raw)
	assert.Equal(t, before, dumpPlanUsageNew(t, raw))
	assert.False(t, tcObjectExists(t, raw, "table", "codex_plan_usage_status"))
	assert.False(t, tcObjectExists(t, raw, "table", "codex_plan_usage_samples"))
	assert.False(t, tcObjectExists(t, raw, "table", "plan_usage_status_new"))
	assert.False(t, tcObjectExists(t, raw, "table", "plan_usage_samples_new"))
	tcExec(t, raw, `INSERT INTO plan_usage_status (provider, state, updated_at) VALUES ('gemini', 'ok', 'x')`)
	tcExec(t, raw, `INSERT INTO plan_usage_samples (provider, limit_key, taken_at, percent) VALUES ('gemini', 'q', 'x', 1)`)
	_, err := raw.Exec(`INSERT INTO plan_usage_status (provider, state, updated_at) VALUES ('', 'ok', 'x')`)
	assert.Error(t, err, "an empty provider is refused")
	_, err = raw.Exec(`INSERT INTO plan_usage_status (provider, state, updated_at) VALUES ('claude', 'ok', 'y')`)
	assert.Error(t, err, "one status row per provider")
	_, err = raw.Exec(`INSERT INTO plan_usage_samples (provider, scope, limit_key, taken_at, percent) VALUES ('codex', ?, 'q', 'x', 101)`, planUsageScope)
	assert.Error(t, err, "a scoped sample keeps the percent CHECK")
	// The Codex table's rules hold for every Codex sample: a scope of 64
	// characters, a percent in 0..100.
	_, err = raw.Exec(`INSERT INTO plan_usage_samples (provider, scope, limit_key, taken_at, percent) VALUES ('codex', '', 'q', 'x', 1)`)
	assert.Error(t, err, "a codex sample needs its scope")
	_, err = raw.Exec(`INSERT INTO plan_usage_samples (provider, limit_key, taken_at, percent) VALUES ('codex', 'q', 'x', 1)`)
	assert.Error(t, err, "a codex sample with the scope omitted is refused")
	_, err = raw.Exec(`INSERT INTO plan_usage_samples (provider, scope, limit_key, taken_at, percent) VALUES ('codex', 'short', 'q', 'x', 1)`)
	assert.Error(t, err, "a codex scope is 64 characters")
	// A status row always names its provider: NULL or omitted is refused,
	// never stored as a NULL key.
	_, err = raw.Exec(`INSERT INTO plan_usage_status (provider, state, updated_at) VALUES (NULL, 'ok', 'x')`)
	assert.Error(t, err, "a NULL provider is refused")
	_, err = raw.Exec(`INSERT INTO plan_usage_status (state, updated_at) VALUES ('ok', 'x')`)
	assert.Error(t, err, "an omitted provider is refused")
	_, err = raw.Exec(`INSERT INTO plan_usage_status (provider, state, updated_at, identity_known, scope) VALUES ('x', 'ok', 'x', 1, '')`)
	assert.Error(t, err, "the identity CHECK stays")

	require.NoError(t, gooseDownTo(raw, "migrations", planUsagePrev))
	assert.Equal(t, before, dumpPlanUsageOld(t, raw), "Down drops the gemini rows only")
	applyNextMigration(t, raw)
	assert.Equal(t, before, dumpPlanUsageNew(t, raw))
}

// The rename fails after the copy and the drops ran (a planted view still
// names a dropped table, so SQLite refuses the rename): Open returns the
// error and no handle, the four old tables and their rows are back, and once
// the plant is gone the next Open — the restart — runs 00264 to the end.
func TestMigration00264_FailsWhole(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "w.db")
	raw, err := sql.Open("sqlite3", path)
	require.NoError(t, err)
	raw.SetMaxOpenConns(1)
	require.NoError(t, gooseUpTo(raw, "migrations", planUsagePrev))
	seedPlanUsageV263(t, raw)
	before := dumpPlanUsageOld(t, raw)
	tcExec(t, raw, `CREATE VIEW planted AS SELECT scope FROM codex_plan_usage_samples`)
	require.NoError(t, raw.Close())

	d, err := Open(path)
	require.Error(t, err)
	require.Nil(t, d)

	raw, err = sql.Open("sqlite3", path)
	require.NoError(t, err)
	t.Cleanup(func() { raw.Close() })
	raw.SetMaxOpenConns(1)
	assert.Equal(t, before, dumpPlanUsageOld(t, raw), "every row kept")
	assert.False(t, tcObjectExists(t, raw, "table", "plan_usage_status_new"))
	assert.False(t, tcObjectExists(t, raw, "table", "plan_usage_samples_new"))

	tcExec(t, raw, `DROP VIEW planted`)
	require.NoError(t, raw.Close())
	d, err = Open(path)
	require.NoError(t, err)
	defer d.Close()
	st, err := d.GetCodexPlanUsageStatus()
	require.NoError(t, err)
	require.NotNil(t, st)
	assert.Equal(t, "stale", st.State)
	c, err := d.GetPlanUsageStatus()
	require.NoError(t, err)
	require.NotNil(t, c)
	assert.Equal(t, "proof-c", c.PublicationProof)
}
