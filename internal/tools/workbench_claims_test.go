package tools

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/workbenchfiles"
)

func claimRegistry(t *testing.T, d *db.DB, env int64) *Registry {
	t.Helper()
	reg := New(d)
	for _, tool := range workbenchTools(WorkbenchDeps{Files: workbenchfiles.New(t.TempDir())}, func() string { return strconv.FormatInt(env, 10) }) {
		require.NoError(t, reg.Register(tool))
	}
	return reg
}

func claimHolders(t *testing.T, d *db.DB) map[string]int64 {
	t.Helper()
	rows, err := d.Query(`SELECT key, session_id FROM session_claims`)
	require.NoError(t, err)
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var k string
		var s int64
		require.NoError(t, rows.Scan(&k, &s))
		out[k] = s
	}
	require.NoError(t, rows.Err())
	return out
}

func TestClaimTool_TakeHeldByAndRelease(t *testing.T) {
	fx := newWorkbenchFixture(t)
	s1, s2 := seedTerminalSession(t, fx.d, fx.a), seedTerminalSession(t, fx.d, fx.a)
	r1, r2 := claimRegistry(t, fx.d, s1), claimRegistry(t, fx.d, s2)

	out := mustApply(t, r1, fx.a, "claim", `{"key":"  Migration:00232 ","note":"adding tables","reason":"r"}`)
	assert.Equal(t, "migration:00232", out["key"])
	assert.Equal(t, "held", out["state"])
	assert.Equal(t, map[string]int64{"migration:00232": s1}, claimHolders(t, fx.d))

	_, err := proposeIn(t, r2, fx.a, "claim", `{"key":"MIGRATION:00232","reason":"r"}`)
	require.Error(t, err)
	assert.True(t, strings.HasPrefix(refusal(t, err), fmt.Sprintf("held_by: #%d “New session” since ", s1)), refusal(t, err))
	assert.Contains(t, refusal(t, err), " — adding tables")

	_, err = proposeIn(t, r2, fx.a, "claim", `{"key":"migration:00232","release":true,"reason":"r"}`)
	require.Error(t, err)
	assert.True(t, strings.HasPrefix(refusal(t, err), "not_yours: "), refusal(t, err))

	out = mustApply(t, r1, fx.a, "claim", `{"key":"migration:00232","release":true,"reason":"r"}`)
	assert.Equal(t, "released", out["state"])
	assert.Empty(t, claimHolders(t, fx.d))
}

func TestClaimTool_RefusesBadKeyNoteAndNoSession(t *testing.T) {
	fx := newWorkbenchFixture(t)
	s1 := seedTerminalSession(t, fx.d, fx.a)
	elsewhere := seedTerminalSession(t, fx.d, fx.b)
	reg := claimRegistry(t, fx.d, s1)
	for _, args := range []string{
		`{"key":"   ","reason":"r"}`,
		fmt.Sprintf(`{"key":%q,"reason":"r"}`, strings.Repeat("k", 121)),
		fmt.Sprintf(`{"key":"k","note":%q,"reason":"r"}`, strings.Repeat("n", 301)),
	} {
		_, err := proposeIn(t, reg, fx.a, "claim", args)
		require.Error(t, err, args)
	}
	for _, env := range []int64{0, elsewhere} {
		_, err := proposeIn(t, claimRegistry(t, fx.d, env), fx.a, "claim", `{"key":"k","reason":"r"}`)
		assert.Equal(t, "claim needs a Watchtower terminal session", refusal(t, err), "env %d", env)
	}
	assert.Empty(t, claimHolders(t, fx.d))
}

func TestClaim_FinishReleases(t *testing.T) {
	fx := newWorkbenchFixture(t)
	s1, s2 := seedTerminalSession(t, fx.d, fx.a), seedTerminalSession(t, fx.d, fx.a)
	r1, r2 := claimRegistry(t, fx.d, s1), claimRegistry(t, fx.d, s2)
	mustApply(t, r1, fx.a, "claim", `{"key":"a","reason":"r"}`)
	mustApply(t, r1, fx.a, "claim", `{"key":"b","reason":"r"}`)
	mustApply(t, r2, fx.a, "claim", `{"key":"c","reason":"r"}`)

	out := mustApply(t, r1, fx.a, "finish_session", `{"summary":"Done.","reason":"r"}`)
	assert.NotContains(t, out, "claims_warning")
	assert.Equal(t, map[string]int64{"c": s2}, claimHolders(t, fx.d), "only the finisher's claims go")
}

func TestClaim_FinishWarnsWhenTheReleaseFails(t *testing.T) {
	fx := newWorkbenchFixture(t)
	s1 := seedTerminalSession(t, fx.d, fx.a)
	reg := claimRegistry(t, fx.d, s1)
	mustApply(t, reg, fx.a, "claim", `{"key":"a","reason":"r"}`)
	_, err := fx.d.Exec(`CREATE TRIGGER no_claim_delete BEFORE DELETE ON session_claims BEGIN SELECT RAISE(ABORT, 'boom'); END`)
	require.NoError(t, err)

	out := mustApply(t, reg, fx.a, "finish_session", `{"summary":"Done.","reason":"r"}`)
	warning, _ := out["claims_warning"].(string)
	assert.Contains(t, warning, "stay until they go stale")
	assert.Contains(t, warning, "boom")
	assert.NotEmpty(t, out["finished_at"], "the finish itself stands")
	assert.Equal(t, map[string]int64{"a": s1}, claimHolders(t, fx.d), "the claim waits for the sweep")
}
