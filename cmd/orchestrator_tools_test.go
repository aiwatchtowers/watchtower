package cmd

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/orchestrator"
	"watchtower/internal/watchmanact"
)

// TestStartRequest_CarriesTheParent: the chat's start and its
// restart's placed start reach the session port's request with their
// parent; no parent stays 0, no target nil.
func TestStartRequest_CarriesTheParent(t *testing.T) {
	req := orchestratorStartRequest(orchestrator.StartRequest{WorkbenchID: 7, TargetID: 9, Brief: "go", Agent: "codex",
		FolderID: 3, ParentSessionID: 11})
	assert.EqualValues(t, 7, req.Workbench)
	require.NotNil(t, req.Target)
	assert.EqualValues(t, 9, *req.Target)
	assert.Equal(t, "go", req.Brief)
	assert.Equal(t, "codex", req.Agent)
	assert.EqualValues(t, 3, req.FolderID)
	assert.EqualValues(t, 11, req.ParentSessionID)

	req = orchestratorStartRequest(orchestrator.StartRequest{WorkbenchID: 7, Brief: "look"})
	assert.Nil(t, req.Target)
	assert.Zero(t, req.ParentSessionID)

	port := &fakeWatchmanPort{}
	_, _, startIn := watchmanStarts(port)
	_, err := startIn(context.Background(), watchmanact.StartPlace{WorkbenchID: 7, TargetID: 9, Dir: "/tmp/acme", ParentSessionID: 11})
	require.NoError(t, err)
	assert.EqualValues(t, 11, port.req.ParentSessionID)
	_, err = startIn(context.Background(), watchmanact.StartPlace{WorkbenchID: 7, TargetID: 9, Dir: "/tmp/acme"})
	require.NoError(t, err)
	assert.Zero(t, port.req.ParentSessionID)
}
