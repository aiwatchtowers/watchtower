package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	assert.Equal(t, []string{SurfaceWatchman}, slices.Sorted(maps.Keys(narrowSurfaces)))
	// The goal chat: its own five tools, then its session control over the
	// goal's session tree (spec 2026-12-13-watchman-chat-session-control
	// §3.1, ask #2543), then the workbench reads, the new reads and the new
	// writes (spec 2026-12-29-watchman-manager §1.1, §5.6).
	assert.Equal(t, []string{
		"watchman_goal_set", "watchman_instruction_set", "watchman_agent_line", "watchman_decision_record",
		"watchman_criterion_tasks",
		"get_agent_session", "message_session", "stop_session", "restart_session", "start_project_session",
		"answer_ask", "close_session",
		"workbench_info", "workbench_board", "list_targets", "get_target", "list_comments", "list_asks", "get_ask",
		"get_review", "get_spec_review", "list_sessions", "search_knowledge", "get_knowledge_document",
		"session_work", "session_file", "session_replies", "read_goal_channel",
		"watchman_channel_post", "create_targets", "update_target",
	}, NarrowSurfaceTools(SurfaceWatchman))
	assert.Equal(t, "watchman", SurfaceWatchman)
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

// A Watchman goal whose target is in no workbench reads no workbench (spec
// 2026-12-29-watchman-manager §1.2): the workbench_id argument, which lets an
// unbound chat of another surface name any workbench, names none there.
func TestNarrowSurface_NoWorkbenchRefusesWorkbenchTools(t *testing.T) {
	const refusal = "this goal's target is in no workbench"
	d := openDB(t)
	wb, err := d.CreateWorkbench("acme-web", t.TempDir())
	require.NoError(t, err)
	reg := New(d)
	for _, tl := range WorkbenchTools(WorkbenchDeps{}) {
		require.NoError(t, reg.Register(tl))
	}
	schema, err := jsonschema.For[echoArgs](nil)
	require.NoError(t, err)
	// A stand-in: the real one is internal/tuning's, which imports this package.
	require.NoError(t, reg.Register(&Tool{Name: "get_agent_session", Description: "x", InputSchema: schema, Access: AccessRead,
		Execute: func(context.Context, *db.DB, Call) (any, error) { return "ok", nil }}))

	ctx := context.Background()
	args := json.RawMessage(fmt.Sprintf(`{"workbench_id":%d}`, wb))
	listedNames := func(b Binding) (out []string) {
		t.Helper()
		list, err := reg.ListFor(b)
		require.NoError(t, err)
		for _, tl := range list {
			out = append(out, tl.Name)
		}
		return out
	}

	unbound := Binding{Surface: SurfaceWatchman, ConversationID: 1}
	zeroFunc := unbound
	zeroFunc.WorkbenchIDFunc = func() (int64, error) { return 0, nil }
	for _, b := range []Binding{unbound, zeroFunc} {
		var verr *ValidationError
		_, err = reg.CallRead(ctx, "workbench_board", args, b)
		require.ErrorAs(t, err, &verr)
		assert.Equal(t, refusal, verr.Msg)
		_, err = reg.CallRead(ctx, "workbench_board", nil, b)
		require.ErrorAs(t, err, &verr)
		assert.Equal(t, refusal, verr.Msg)
		_, err = reg.Propose(ctx, "create_targets", args, b)
		require.ErrorAs(t, err, &verr)
		assert.Equal(t, refusal, verr.Msg)
		assert.Equal(t, []string{"get_agent_session"}, listedNames(b))
	}
	rows, err := d.ListAgentActions(db.AgentActionFilter{})
	require.NoError(t, err)
	assert.Empty(t, rows, "a refused proposal leaves no row")

	bound := unbound
	bound.WorkbenchID = wb
	assert.Contains(t, listedNames(bound), "workbench_board")
	_, err = reg.CallRead(ctx, "workbench_board", nil, bound)
	require.NoError(t, err)

	// A failed read of the workbench is not "no workbench": the tools stay
	// listed and each call fails on the read.
	broken := unbound
	broken.WorkbenchIDFunc = func() (int64, error) { return 0, errors.New("disk on fire") }
	list, err := reg.ListFor(broken)
	require.ErrorContains(t, err, "disk on fire")
	assert.True(t, slices.ContainsFunc(list, func(tl *Tool) bool { return tl.Name == "workbench_board" }))
	_, err = reg.CallRead(ctx, "workbench_board", args, broken)
	require.ErrorContains(t, err, "disk on fire")

	// Any other chat surface still names the workbench by argument.
	main := Binding{Surface: "main", ConversationID: 1}
	_, err = reg.CallRead(ctx, "workbench_board", args, main)
	require.NoError(t, err)
	assert.Contains(t, listedNames(main), "workbench_board")
}
