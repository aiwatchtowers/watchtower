package tools

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// The narrow rows are pinned (AGENT-04, ask #2332): a new row or name needs
// the owner's approval.
func TestNarrowSurfaces_Pinned(t *testing.T) {
	assert.Equal(t, []string{SurfaceOrchestrator, SurfaceWatchman}, slices.Sorted(maps.Keys(narrowSurfaces)))
	// The goal chat: its three cards, then its session control over the
	// goal's session tree (spec 2026-12-13-watchman-chat-session-control
	// §3.1, ask #2543).
	assert.Equal(t, []string{
		"watchman_goal_set", "watchman_instruction_set", "watchman_agent_line",
		"get_agent_session", "message_session", "stop_session", "restart_session", "start_project_session",
		"answer_ask", "close_session",
	}, NarrowSurfaceTools(SurfaceWatchman))
	assert.Equal(t, "watchman", SurfaceWatchman)
	// The project console chat (spec 2026-12-09-watchman-orchestrator-design
	// §6.2): its reads, then its writes; no connection, no built-in.
	assert.Equal(t, []string{
		"list_sessions", "get_agent_session", "list_targets", "get_target", "workbench_board", "list_asks", "get_ask",
		"search_knowledge", "get_action",
		"start_project_session", "stop_session", "restart_session", "message_session", "hand_over", "take_back",
		"set_goal", "move_target", "set_instructions", "set_board_columns", "set_watchman_setting", "add_hard_limit",
		"set_project_goal", "answer_ask", "undo",
	}, NarrowSurfaceTools(SurfaceOrchestrator))
	assert.Equal(t, "orchestrator", SurfaceOrchestrator)
	assert.False(t, NarrowSurface("main"))
	assert.Nil(t, NarrowSurfaceTools("main"))
}

// On a narrow surface only the row decides: List, ListFor, Propose, CallRead
// and the trust levels refuse every other tool, also a surface-less one and
// one that lists the surface itself. The row may hold a read and a write;
// the check is the row's, not the Watchman chat's.
func TestNarrowSurface_OnlyTheRowsTools(t *testing.T) {
	const narrow = "narrow_test"
	t.Cleanup(SetNarrowSurfaceForTest(narrow, "row_read", "row_write"))

	schema, err := jsonschema.For[echoArgs](nil)
	require.NoError(t, err)
	d := openDB(t)
	reg := New(d)
	var ran []string
	add := func(name string, access Access, surfaces ...string) {
		tool := &Tool{Name: name, Description: "x", InputSchema: schema, Access: access, Surfaces: surfaces,
			Execute: func(context.Context, *db.DB, Call) (any, error) { ran = append(ran, name); return "ok", nil }}
		if access == AccessWrite {
			tool.Validate = func(context.Context, *db.DB, json.RawMessage) error { return nil }
		}
		require.NoError(t, reg.Register(tool))
	}
	add("row_read", AccessRead)
	add("row_write", AccessWrite, narrow)
	add("free_read", AccessRead)
	add("free_write", AccessWrite)
	add("stray_read", AccessRead, narrow, "main")
	add("stray_write", AccessWrite, narrow, "main")
	add("main_read", AccessRead, "main")

	names := func(list []*Tool) (out []string) {
		for _, tl := range list {
			out = append(out, tl.Name)
		}
		return out
	}
	assert.Equal(t, []string{"row_read", "row_write"}, names(reg.List(narrow)))
	b := Binding{Surface: narrow, ConversationID: 1}
	listed, err := reg.ListFor(b)
	require.NoError(t, err)
	assert.Equal(t, []string{"row_read", "row_write"}, names(listed))

	args := json.RawMessage(`{"text":"hi","reason":"r"}`)
	ctx := context.Background()
	for _, name := range []string{"free_read", "stray_read", "main_read"} {
		_, err := reg.CallRead(ctx, name, args, b)
		var verr *ValidationError
		require.ErrorAs(t, err, &verr, name)
		assert.Equal(t, name+" is not available on the narrow_test surface", verr.Msg)
	}
	for _, name := range []string{"free_write", "stray_write"} {
		_, err := reg.Propose(ctx, name, args, b)
		var verr *ValidationError
		require.ErrorAs(t, err, &verr, name)
		assert.Contains(t, verr.Msg, name+" is not available on the narrow_test surface")
		require.ErrorIs(t, reg.SetTrust(name, narrow, TrustExecute), ErrSurfaceNotOffered, name)
	}
	stray, _ := reg.Get("stray_write")
	assert.Equal(t, []string{"main"}, TrustSurfaces(stray))
	assert.Empty(t, ran)
	rows, err := d.ListAgentActions(db.AgentActionFilter{})
	require.NoError(t, err)
	assert.Empty(t, rows, "a refused proposal leaves no row")

	_, err = reg.CallRead(ctx, "row_read", args, b)
	require.NoError(t, err)
	rc, err := reg.Propose(ctx, "row_write", args, b)
	require.NoError(t, err)
	assert.Equal(t, "pending", rc.Status)
	assert.Equal(t, []string{"row_read"}, ran)

	// Everywhere else nothing changed: CallRead never looked at Surfaces.
	_, err = reg.CallRead(ctx, "main_read", args, Binding{Surface: "target", ConversationID: 1})
	require.NoError(t, err)
	assert.Contains(t, names(reg.List("main")), "free_read")
}
