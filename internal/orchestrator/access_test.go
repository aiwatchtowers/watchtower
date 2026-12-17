package orchestrator

import (
	"encoding/json"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/tools"
)

// writeNames are WriteTools' names: the session tools of the goal chat that
// ToolGrants gates (the project console's went with it, #3058).
func writeNames(t *testing.T) []string {
	t.Helper()
	var names []string
	for _, tl := range WriteTools(ToolDeps{}) {
		names = append(names, tl.Name)
	}
	require.NotEmpty(t, names)
	return names
}

// TestOrchestratorTools_EveryWriteToolHasAGrant: every write tool has a row
// in ToolGrants, and the table names nothing else.
func TestOrchestratorTools_EveryWriteToolHasAGrant(t *testing.T) {
	writes := writeNames(t)
	assert.Len(t, writes, 5)
	for _, name := range writes {
		_, ok := ToolGrants[name]
		assert.True(t, ok, name)
	}
	for name := range ToolGrants {
		assert.Contains(t, writes, name)
	}
}

func TestOrchestratorTools_UnknownOriginIsReadOnly(t *testing.T) {
	for _, origin := range []string{"", "desktop", "Mac", " mac", "stale"} {
		a := ParseAccess(origin, "typing,start_sessions,permissions")
		for _, name := range writeNames(t) {
			assert.Error(t, a.Allows(name, json.RawMessage(`{}`)), "%q %s", origin, name)
		}
	}
	assert.ErrorContains(t, ParseAccess("stale", "").Allows("stop_session", nil), "say it again")
}

func TestOrchestratorTools_UnreadableGrantsMeanReadOnly(t *testing.T) {
	for _, grants := range []string{"", " ", "typing,,", "typing;permissions", "typing,owner", "all", "none,typing"} {
		a := ParseAccess("phone", grants)
		assert.Equal(t, Grants{}, a.Grants, grants)
		for _, name := range writeNames(t) {
			assert.ErrorIs(t, a.Allows(name, json.RawMessage(`{}`)), ErrPhoneNotAllowed, "%q %s", grants, name)
		}
	}
}

func TestOrchestratorAccess_MacAndPhoneGrants(t *testing.T) {
	mac := ParseAccess("mac", "")
	for _, name := range writeNames(t) {
		assert.NoError(t, mac.Allows(name, json.RawMessage(`{"watchman":{}}`)), name)
	}
	assert.NoError(t, mac.Allows("not_in_the_table", nil), "the Mac's writes are the registry's to refuse")

	typing := ParseAccess("phone", "typing")
	assert.NoError(t, typing.Allows("message_session", nil))
	assert.NoError(t, typing.Allows("stop_session", nil))
	assert.ErrorIs(t, typing.Allows("start_project_session", nil), ErrPhoneNotAllowed)
	assert.ErrorIs(t, typing.Allows("answer_ask", nil), ErrPhoneNotAllowed)
	assert.EqualError(t, typing.Allows("answer_ask", nil), "This phone is not allowed to do that")

	start := ParseAccess("phone", "typing, start_sessions")
	assert.NoError(t, start.Allows("start_project_session", json.RawMessage(`{"target_id":3}`)))
	assert.NoError(t, start.Allows("start_project_session", json.RawMessage(`{"watchman":null}`)))
	assert.ErrorIs(t, start.Allows("start_project_session", json.RawMessage(`{"watchman":{"goal":"g"}}`)), ErrPhoneNotAllowed)
	assert.ErrorIs(t, start.Allows("start_project_session", json.RawMessage(`not json`)), ErrPhoneNotAllowed)
	assert.NoError(t, start.Allows("restart_session", nil))

	all := ParseAccess("phone", "typing,start_sessions,permissions")
	assert.NoError(t, all.Allows("start_project_session", json.RawMessage(`{"watchman":{"goal":"g"}}`)))
	assert.ErrorIs(t, all.Allows("not_in_the_table", nil), ErrPhoneNotAllowed, "a write without a row is refused on a phone")

	none := ParseAccess("phone", "none")
	for _, name := range writeNames(t) {
		assert.ErrorIs(t, none.Allows(name, nil), ErrPhoneNotAllowed, name)
	}
}

// TestOrchestratorTurnOrigin_StalePhone: a phone turn older than ten minutes,
// or with no readable send time, reads only; a Mac turn keeps its origin.
func TestOrchestratorTurnOrigin_StalePhone(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct{ origin, sent, want string }{
		{OriginMac, "", OriginMac},
		{OriginPhone, now.Add(-9 * time.Minute).Format(time.RFC3339), OriginPhone},
		{OriginPhone, now.Add(-11 * time.Minute).Format(time.RFC3339), OriginStale},
		// A fractional send time just inside the window still acts.
		{OriginPhone, now.Add(-10*time.Minute + 50*time.Millisecond).Format(time.RFC3339Nano), OriginPhone},
		{OriginPhone, now.Add(-10*time.Minute - 50*time.Millisecond).Format(time.RFC3339Nano), OriginStale},
		{OriginPhone, "", OriginStale},
		{OriginPhone, "yesterday", OriginStale},
		{"", "", ""},
	} {
		assert.Equal(t, c.want, TurnOrigin(c.origin, c.sent, now), "%+v", c)
	}
}

// TestOrchestratorTools_SeedEqualsWriteTools: the goal chat's execute seed
// (00234) is WriteTools plus GoalToolGrants' tools, so no write tool of the
// goal chat runs on a missing trust row and no seed row names a tool that is
// gone.
func TestOrchestratorTools_SeedEqualsWriteTools(t *testing.T) {
	fx := newToolFx(t)
	rows, err := fx.d.Query(`SELECT tool FROM tool_trust WHERE surface = ? AND trust = 'execute'`, tools.SurfaceWatchman)
	require.NoError(t, err)
	defer rows.Close()
	var seeded []string
	for rows.Next() {
		var name string
		require.NoError(t, rows.Scan(&name))
		seeded = append(seeded, name)
	}
	require.NoError(t, rows.Err())
	want := append(writeNames(t), slices.Collect(maps.Keys(GoalToolGrants))...)
	slices.Sort(seeded)
	slices.Sort(want)
	assert.Equal(t, want, seeded)
}

// TestOrchestratorStaleNote_NamesTheSendTime: the note asks for the reply
// line with the send time in the Mac's clock, or without a time when the
// send time is unreadable.
func TestOrchestratorStaleNote_NamesTheSendTime(t *testing.T) {
	sent := time.Date(2026, 12, 10, 9, 12, 0, 0, time.Local).Format(time.RFC3339)
	assert.Contains(t, StaleNote(sent), `"this was sent at 09:12 — say it again to act"`)
	assert.Contains(t, StaleNote(sent), "only reads")
	assert.Contains(t, StaleNote("yesterday"), `"this message waited too long to reach the Mac — say it again to act"`)
}

// TestParseAccess_WatchmanOnlyProposes: a check-in turn (origin watchman,
// #3048 D4) keeps its own origin, so the journal and the ledger tell it
// from the owner's turn, but writes only the goal chat's three proposals,
// each as a card (AsksOnly); every other write is refused, the goal chat's
// session tools included. The Mac's turn asks for no card.
func TestParseAccess_WatchmanOnlyProposes(t *testing.T) {
	watchman, mac := ParseAccess("watchman", ""), ParseAccess("mac", "")
	assert.Equal(t, OriginWatchman, watchman.Origin)
	assert.Equal(t, "watchman", OriginWatchman)
	assert.True(t, watchman.AsksOnly())
	assert.False(t, mac.AsksOnly())
	assert.False(t, ParseAccess("phone", "typing").AsksOnly())
	assert.Equal(t, []string{"watchman_goal_set", "watchman_instruction_set", "watchman_agent_line"}, CheckinTools)
	for _, name := range CheckinTools {
		assert.NoError(t, watchman.Allows(name, nil), name)
	}
	writes := append(writeNames(t), slices.Collect(maps.Keys(GoalToolGrants))...)
	for _, name := range writes {
		if slices.Contains(CheckinTools, name) {
			continue
		}
		assert.ErrorIs(t, watchman.Allows(name, json.RawMessage(`{"watchman":{}}`)), ErrCheckinNotAllowed, name)
		assert.NoError(t, mac.Allows(name, json.RawMessage(`{"watchman":{}}`)), name)
	}
	assert.ErrorIs(t, watchman.Allows("not_in_the_table", nil), ErrCheckinNotAllowed)
	assert.Equal(t, OriginWatchman, TurnOrigin(OriginWatchman, "", time.Now()), "a check-in never ages into stale")
}
