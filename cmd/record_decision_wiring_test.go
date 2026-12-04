package cmd

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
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
	fx.transcript(t, "conv-live", feedUser("u1", "ok, keep the old schema for now"), feedAgent("a1", "m1", "will do"))
	rc, err := fx.recordDecision(t, "Keep the old schema")
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, "receipt: %+v", rc)
	out, ok := rc.Result.(map[string]any)
	require.True(t, ok, "result %T", rc.Result)
	assert.Equal(t, "owner", out["decided_by"])
}
