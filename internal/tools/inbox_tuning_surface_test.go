package tools

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// inboxTuningMessage is trustSurfaceErr's refusal on the inbox Tune chat.
const inboxTuningMessage = "inbox tuning tools only file an approval card, and the owner's Approve is the approval"

// The inbox Tune chat (spec 2026-11-28-inbox-redesign-design §4, plan P8)
// sees every tool main sees since spec 2026-12-03-chat-workbench-parity-design
// §1 (asks #2068, #2078): a surface-less tool is visible there too. Its own
// Inbox tools (inboxTuningOwnTools) stay no trust place: such a write takes no
// trust level there, ask included, so SetTrust reaches trustSurfaceErr (C16:
// the AlwaysAsk check is passed with TrustAsk, and a plain write tool is
// refused for execute as well). A write it shares with main takes trust there
// as on main.
func TestInboxTuning_OwnToolsNoTrust(t *testing.T) {
	reg := New(openDB(t))
	schema, err := jsonschema.For[echoArgs](nil)
	require.NoError(t, err)
	exec := func(context.Context, *db.DB, Call) (any, error) { return "ok", nil }
	valid := func(context.Context, *db.DB, json.RawMessage) error { return nil }
	require.NoError(t, reg.Register(&Tool{Name: "anywhere", Description: "a surface-less source read",
		InputSchema: schema, Access: AccessRead, Execute: exec}))
	require.NoError(t, reg.Register(&Tool{Name: "inbox_overview", Description: "x", InputSchema: schema,
		Access: AccessRead, Surfaces: []string{SurfaceInboxTuning}, Execute: exec}))
	require.NoError(t, reg.Register(&Tool{Name: "save_automation", Description: "x", InputSchema: schema,
		Access: AccessWrite, AlwaysAsk: true, Surfaces: AllChatSurfaces(), Validate: valid, Execute: exec}))
	require.NoError(t, reg.Register(&Tool{Name: "propose_inbox_route", Description: "x", InputSchema: schema,
		Access: AccessWrite, Surfaces: []string{SurfaceInboxTuning}, Validate: valid, Execute: exec}))
	require.NoError(t, reg.Register(&Tool{Name: "plain_write", Description: "x", InputSchema: schema,
		Access: AccessWrite, Surfaces: AllChatSurfaces(), Validate: valid, Execute: exec}))

	var listed []string
	for _, tl := range reg.List(SurfaceInboxTuning) {
		listed = append(listed, tl.Name)
	}
	assert.Equal(t, []string{"anywhere", "inbox_overview", "save_automation", "propose_inbox_route", "plain_write"}, listed,
		"a surface-less tool is on inbox_tuning too")
	anywhere, _ := reg.Get("anywhere")
	assert.True(t, anywhere.VisibleOn(SurfaceInboxTuning))
	assert.True(t, anywhere.VisibleOn("main"))

	for _, c := range []struct {
		tool  string
		trust Trust
	}{{"save_automation", TrustAsk}, {"propose_inbox_route", TrustAsk}, {"propose_inbox_route", TrustExecute}} {
		err := reg.SetTrust(c.tool, SurfaceInboxTuning, c.trust)
		require.ErrorIs(t, err, ErrSurfaceNotOffered, "%s %s", c.tool, c.trust)
		assert.NotErrorIs(t, err, ErrAlwaysAsk, "%s %s", c.tool, c.trust)
		assert.Contains(t, err.Error(), inboxTuningMessage, "%s %s", c.tool, c.trust)
	}
	require.NoError(t, reg.SetTrust("plain_write", SurfaceInboxTuning, TrustExecute), "a shared tool takes trust there")
	require.NoError(t, reg.SetTrust("plain_write", "main", TrustExecute), "main stays a trust place")

	pw, _ := reg.Get("plain_write")
	assert.Equal(t, AllChatSurfaces(), TrustSurfaces(pw), "a shared tool keeps a trust level on every chat")
	route, _ := reg.Get("propose_inbox_route")
	assert.Empty(t, TrustSurfaces(route), "inbox_tuning keeps no trust level for its own tool")
}

// A stray execute row for one of the inbox Tune chat's own tools (written by
// hand, never by SetTrust) is never read: the call still waits for the
// owner's Approve.
func TestInboxTuning_StrayExecuteRowStillPending(t *testing.T) {
	d := openDB(t)
	reg := New(d)
	var executed []Call
	echo := newEchoTool(t, false, &executed)
	echo.Name = "propose_inbox_route"
	echo.Surfaces = []string{"main", SurfaceInboxTuning}
	require.NoError(t, reg.Register(echo))
	require.NoError(t, d.SetToolTrust(echo.Name, SurfaceInboxTuning, string(TrustExecute)))

	raw, _ := json.Marshal(map[string]any{"text": "hi", "reason": "test"})
	rc, err := reg.Propose(context.Background(), echo.Name, raw, Binding{Surface: SurfaceInboxTuning, ConversationID: 1})
	require.NoError(t, err)
	assert.Equal(t, "pending", rc.Status)
	assert.Empty(t, executed)
}

// A tool the inbox Tune chat shares with main reads its inbox_tuning trust
// row like main does (spec 2026-12-03 §1): set to execute, the call runs at
// once; never DirectApply, so without the row it waits.
func TestInboxTuning_SharedToolReadsItsTrust(t *testing.T) {
	d := openDB(t)
	reg := New(d)
	var executed []Call
	echo := newEchoTool(t, false, &executed)
	echo.Surfaces = AllChatSurfaces()
	require.NoError(t, reg.Register(echo))
	b := Binding{Surface: SurfaceInboxTuning, ConversationID: 1}

	raw, _ := json.Marshal(map[string]any{"text": "hi", "reason": "test"})
	rc, err := reg.Propose(context.Background(), "echo", raw, b)
	require.NoError(t, err)
	assert.Equal(t, "pending", rc.Status)

	require.NoError(t, reg.SetTrust("echo", SurfaceInboxTuning, TrustExecute))
	raw, _ = json.Marshal(map[string]any{"text": "again", "reason": "test"})
	rc, err = reg.Propose(context.Background(), "echo", raw, b)
	require.NoError(t, err)
	assert.Equal(t, "applied", rc.Status)
	assert.Len(t, executed, 1)
}
