package tools

import (
	"database/sql"
	"fmt"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// A sub-session is handed over with its parent (Watchman manager spec 4.3a).

// handOverParentOf puts session under a new session handed to Watchman.
func handOverParentOf(t *testing.T, d *db.DB, wb, session int64) (parent int64) {
	t.Helper()
	parent = seedTerminalSession(t, d, wb)
	_, err := d.Exec(`UPDATE terminal_sessions SET parent_session_id = ? WHERE id = ?`, parent, session)
	require.NoError(t, err)
	armSession(t, d, parent)
	return parent
}

// TestSubSession_MeetsFinishGateAndStopGuard: finish_session of a covered
// sub-session waits for Watchman's review. The Stop guard's half is in cmd,
// under the same name.
func TestSubSession_MeetsFinishGateAndStopGuard(t *testing.T) {
	fx, wb, session, reg := repoSession(t)
	cacheOverview(t, fx.d, wb, session)
	handOverParentOf(t, fx.d, wb, session)

	_, err := proposeIn(t, reg, wb, "finish_session", `{"summary":"Done.","reason":"r"}`)
	assert.Contains(t, refusal(t, err), "Watchman is reviewing this session's changes")
	assertNotFinished(t, fx.d, session, 0)
	it, err := fx.d.WatchmanItemByRef("session", session, "review_code")
	require.NoError(t, err)
	require.NotNil(t, it)
	assert.Equal(t, "queued", it.State)

	// A session of another workbench under the same parent has no such gate.
	_, err = fx.d.Exec(`UPDATE terminal_sessions SET project_id = ? WHERE id = (SELECT parent_session_id FROM terminal_sessions WHERE id = ?)`,
		fx.b, session)
	require.NoError(t, err)
	_, err = proposeIn(t, reg, wb, "finish_session", `{"summary":"Done.","reason":"r"}`)
	require.NoError(t, err)
}

// TestSubSession_ThroughParentWorksOnNoGoal: what a sub-session covered only
// through its parent creates or binds stays where it asks, with no word of the
// goal, though its own target has one.
func TestSubSession_ThroughParentWorksOnNoGoal(t *testing.T) {
	fx := newWorkbenchFixture(t)
	plantWatchmanGoal(t, fx.d, fx.aTarget)
	session := boundSession(t, fx.d, fx.a, fx.aTarget)
	handOverParentOf(t, fx.d, fx.a, session)
	reg := askRegistry(t, fx.d, strconv.FormatInt(session, 10))

	mustApply(t, reg, fx.a, "create_targets", `{"items":[{"text":"Loose task","intent":"Do it."}],"reason":"r"}`)
	var created int64
	require.NoError(t, fx.d.QueryRow(`SELECT id FROM targets WHERE text = 'Loose task'`).Scan(&created))
	assert.Zero(t, parentOf(t, fx.d, created), "top level, not under the goal")

	outside := db.SeedTestWorkbenchTarget(t, fx.d, fx.a, sql.NullInt64{}, "Other work")
	out := mustApply(t, reg, fx.a, "set_session_target", setTargetArgs(outside))
	assert.NotContains(t, fmt.Sprint(out), "handed to Watchman with goal")
}
