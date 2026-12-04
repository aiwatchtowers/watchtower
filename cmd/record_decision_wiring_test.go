package cmd

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/sessionmsg"
	"watchtower/internal/tools"
)

// recordDecision calls record_decision through the registry the workbench MCP
// mounts, as the session fx.session.
func (fx sessionFeedFx) recordDecision(t *testing.T, quote string) (tools.Receipt, error) {
	t.Helper()
	t.Setenv(tools.TerminalSessionEnv, strconv.FormatInt(fx.session, 10))
	reg := buildToolRegistry(&config.Config{ActiveWorkspace: "test-ws"}, fx.database)
	args, err := json.Marshal(map[string]string{"decision": "Keep the old schema", "owner_quote": quote, "reason": "r"})
	require.NoError(t, err)
	return reg.Propose(context.Background(), "record_decision", args,
		tools.Binding{Surface: tools.WorkbenchSurface, WorkbenchID: fx.wb, DirectApply: true})
}

// The ledger has two ids; the older transcript is gone (Claude Code deleted
// it) and the live one lacks the quote: the refusal names the gone id.
func TestRecordDecisionWiring_MissingTranscriptNamed(t *testing.T) {
	fx := newSessionFeedFx(t, "conv-old", "conv-live")
	fx.transcript(t, "conv-live", feedUser("u1", "something else entirely"))
	_, err := fx.recordDecision(t, "keep the old schema")
	var verr *tools.ValidationError
	require.ErrorAs(t, err, &verr)
	assert.Contains(t, verr.Msg, "transcripts missing for conv-old")
	assert.NotContains(t, verr.Msg, "conv-live")
}

func TestRecordDecisionWiring_QuoteInLiveTranscriptDespiteMissingOld(t *testing.T) {
	fx := newSessionFeedFx(t, "conv-old", "conv-live")
	fx.transcript(t, "conv-live", feedUser("u0", "go on"), feedAgent("a0", "m0", "continuing"),
		feedUser("u1", "ok, keep the old schema for now"), feedAgent("a1", "m1", "will do"))
	rc, err := fx.recordDecision(t, "Keep the old schema")
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, "receipt: %+v", rc)
	out, ok := rc.Result.(map[string]any)
	require.True(t, ok, "result %T", rc.Result)
	assert.Equal(t, "owner", out["decided_by"])
}

// quoteRefused asserts record_decision refuses quote as not the owner's.
func (fx sessionFeedFx) quoteRefused(t *testing.T, quote string) {
	t.Helper()
	_, err := fx.recordDecision(t, quote)
	var verr *tools.ValidationError
	require.ErrorAs(t, err, &verr, quote)
	assert.Equal(t, "owner_quote is not in the owner's messages of this session", verr.Msg, quote)
}

// The tab's launch prompt — whoever launched it: a parent agent's
// sub-session brief, a work-on prompt, Watchman's handover brief — is never
// the owner's words (SDEC-01); a later owner message that reads like one is.
func TestOwnerTurns_LaunchPromptIsNeverOwnerWords(t *testing.T) {
	for name, launch := range map[string]string{
		"sub-session brief": sessionmsg.SubSessionHeader(7, "Parent", "acme") + "\n\nkeep the old schema everywhere",
		"work on group":     "Work on group #5 using the watchtower-workbench skill. Keep the old schema.",
		"watchman handover": "Continue the ticket: keep the old schema, the migration is left for later.",
	} {
		t.Run(name, func(t *testing.T) {
			fx := newSessionFeedFx(t, "conv-1")
			fx.transcript(t, "conv-1", feedUser("u1", launch), feedAgent("a1", "m1", "on it"),
				feedUser("u2", "Work on target #3 first, then ship"))
			fx.quoteRefused(t, "keep the old schema")
			rc, err := fx.recordDecision(t, "Work on target #3 first")
			require.NoError(t, err)
			assert.Equal(t, "owner", rc.Result.(map[string]any)["decided_by"], "a later turn that reads like a template is the owner's")
		})
	}
}

// Every conversation of the ledger may start with a launch prompt: a
// resumed conversation another tab started, a fork or a replayed history
// carries one at its start, and a replay may repeat it later. Each
// conversation's first owner message, and any later turn with exactly its
// text, is dropped; the owner's later messages stay (SDEC-01).
func TestOwnerTurns_LaunchPromptDroppedInEveryConversation(t *testing.T) {
	brief := sessionmsg.SubSessionHeader(7, "Parent", "acme") + "\n\nkeep the old schema everywhere"
	fx := newSessionFeedFx(t, "conv-1", "conv-foreign")
	fx.transcript(t, "conv-1", feedUser("u1", "start here please"), feedUser("u2", "then use the cache layer"))
	fx.transcript(t, "conv-foreign", feedUser("u3", brief), feedAgent("a3", "m3", "on it"),
		feedUser("u4", "ship the small fix first"), feedUser("u5", brief))
	turns, missing, err := sessionOwnerTurns(fx.database)(context.Background(), &db.TerminalSession{ID: fx.session, Kind: "claude"})
	require.NoError(t, err)
	assert.Empty(t, missing)
	assert.Equal(t, []string{"then use the cache layer", "ship the small fix first"}, turns)

	fx.quoteRefused(t, "keep the old schema everywhere")
	rc, err := fx.recordDecision(t, "ship the small fix first")
	require.NoError(t, err)
	assert.Equal(t, "owner", rc.Result.(map[string]any)["decided_by"], "index 1 of a later conversation is the owner's")
}

// A replayed launch prompt that drifted — case, whitespace, quotes, a
// trailing mark — is still the launch prompt: the drop compares texts as
// the quote matcher does (SDEC-01).
func TestOwnerTurns_DriftedLaunchReplayDropped(t *testing.T) {
	fx := newSessionFeedFx(t, "conv-1")
	fx.transcript(t, "conv-1", feedUser("u1", "Keep the old schema everywhere"), feedAgent("a1", "m1", "on it"),
		feedUser("u2", "ship the small fix first"), feedUser("u3", "  «keep the OLD schema   everywhere».\n"))
	turns, _, err := sessionOwnerTurns(fx.database)(context.Background(), &db.TerminalSession{ID: fx.session, Kind: "claude"})
	require.NoError(t, err)
	assert.Equal(t, []string{"ship the small fix first"}, turns)
	fx.quoteRefused(t, "keep the old schema everywhere")
}

// A launch prompt drops only its own and later turns: an earlier owner
// message whose text a later conversation's first turn repeats stays the
// owner's (SDEC-01).
func TestOwnerTurns_LaterLaunchDoesNotReachBack(t *testing.T) {
	fx := newSessionFeedFx(t, "conv-1", "conv-2")
	fx.transcript(t, "conv-1", feedUser("u1", "start here please"), feedUser("u2", "keep the old schema"))
	fx.transcript(t, "conv-2", feedUser("u3", "Keep the old schema."), feedUser("u4", "keep the old schema"))
	turns, _, err := sessionOwnerTurns(fx.database)(context.Background(), &db.TerminalSession{ID: fx.session, Kind: "claude"})
	require.NoError(t, err)
	assert.Equal(t, []string{"keep the old schema"}, turns, "conv-1's turn stays, conv-2's repeat after its launch is dropped")
	rc, err := fx.recordDecision(t, "keep the old schema")
	require.NoError(t, err)
	assert.Equal(t, "owner", rc.Result.(map[string]any)["decided_by"])
}
