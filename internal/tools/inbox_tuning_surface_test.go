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
// lists only the tools that name it, and is no trust place: a write tool on
// it takes no trust level, ask included, so SetTrust reaches
// trustSurfaceErr (C16: the AlwaysAsk check is passed with TrustAsk, and a
// plain write tool is refused for execute as well).
func TestInboxTuning_NamedOnlyAndNoTrust(t *testing.T) {
	reg := New(openDB(t))
	schema, err := jsonschema.For[echoArgs](nil)
	require.NoError(t, err)
	exec := func(context.Context, *db.DB, Call) (any, error) { return "ok", nil }
	valid := func(context.Context, *db.DB, json.RawMessage) error { return nil }
	require.NoError(t, reg.Register(&Tool{Name: "anywhere", Description: "a surface-less source read",
		InputSchema: schema, Access: AccessRead, Execute: exec}))
	require.NoError(t, reg.Register(&Tool{Name: "tuned_read", Description: "x", InputSchema: schema,
		Access: AccessRead, Surfaces: []string{SurfaceInboxTuning}, Execute: exec}))
	require.NoError(t, reg.Register(&Tool{Name: "save_like", Description: "x", InputSchema: schema,
		Access: AccessWrite, AlwaysAsk: true, Surfaces: []string{"main", SurfaceInboxTuning}, Validate: valid, Execute: exec}))
	require.NoError(t, reg.Register(&Tool{Name: "plain_write", Description: "x", InputSchema: schema,
		Access: AccessWrite, Surfaces: []string{"main", SurfaceInboxTuning}, Validate: valid, Execute: exec}))

	var listed []string
	for _, tl := range reg.List(SurfaceInboxTuning) {
		listed = append(listed, tl.Name)
	}
	assert.Equal(t, []string{"tuned_read", "save_like", "plain_write"}, listed, "no surface-less tool on inbox_tuning")
	anywhere, _ := reg.Get("anywhere")
	assert.False(t, anywhere.VisibleOn(SurfaceInboxTuning))
	assert.True(t, anywhere.VisibleOn("main"))

	for _, c := range []struct {
		tool  string
		trust Trust
	}{{"save_like", TrustAsk}, {"plain_write", TrustAsk}, {"plain_write", TrustExecute}} {
		err := reg.SetTrust(c.tool, SurfaceInboxTuning, c.trust)
		require.ErrorIs(t, err, ErrSurfaceNotOffered, "%s %s", c.tool, c.trust)
		assert.NotErrorIs(t, err, ErrAlwaysAsk, "%s %s", c.tool, c.trust)
		assert.Contains(t, err.Error(), inboxTuningMessage, "%s %s", c.tool, c.trust)
	}
	require.NoError(t, reg.SetTrust("plain_write", "main", TrustExecute), "main stays a trust place")

	pw, _ := reg.Get("plain_write")
	assert.Equal(t, []string{"main"}, TrustSurfaces(pw), "inbox_tuning keeps no trust level")
}

// A stray execute row for the inbox Tune chat (written by hand, never by
// SetTrust) is never read: the call still waits for the owner's Approve.
func TestInboxTuning_StrayExecuteRowStillPending(t *testing.T) {
	d := openDB(t)
	reg := New(d)
	var executed []Call
	echo := newEchoTool(t, false, &executed)
	echo.Surfaces = []string{"main", SurfaceInboxTuning}
	require.NoError(t, reg.Register(echo))
	require.NoError(t, d.SetToolTrust("echo", SurfaceInboxTuning, string(TrustExecute)))

	raw, _ := json.Marshal(map[string]any{"text": "hi", "reason": "test"})
	rc, err := reg.Propose(context.Background(), "echo", raw, Binding{Surface: SurfaceInboxTuning, ConversationID: 1})
	require.NoError(t, err)
	assert.Equal(t, "pending", rc.Status)
	assert.Empty(t, executed)
}
