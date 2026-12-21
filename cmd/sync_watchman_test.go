package cmd

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/hub/actions/handlers"
	"watchtower/internal/sessionstart"
	"watchtower/internal/watchmanact"
)

type fakeWatchmanPort struct {
	req      handlers.StartRequest
	stopErr  error
	watchman bool
}

func (f *fakeWatchmanPort) Start(ctx context.Context, r handlers.StartRequest) (handlers.StartResult, error) {
	f.req, f.watchman = r, sessionstart.IsWatchmanStart(ctx)
	return handlers.StartResult{SessionID: 42}, nil
}

func (f *fakeWatchmanPort) StopLaunch(context.Context, int64, uint64) error { return f.stopErr }

func TestWatchmanStarts_StopMapsRunChanged(t *testing.T) {
	port := &fakeWatchmanPort{stopErr: sessionstart.ErrRunChanged}
	_, stop, _ := watchmanStarts(port)
	assert.ErrorIs(t, stop(context.Background(), 1, 2), watchmanact.ErrRunChanged)

	other := errors.New("host down")
	port.stopErr = other
	assert.Equal(t, other, stop(context.Background(), 1, 2))
	port.stopErr = nil
	assert.NoError(t, stop(context.Background(), 1, 2))
}

func TestWatchmanStarts_StartPassesTargetAndBrief(t *testing.T) {
	port := &fakeWatchmanPort{}
	start, _, _ := watchmanStarts(port)
	id, err := start(context.Background(), 7, 9, "go on")
	require.NoError(t, err)
	assert.EqualValues(t, 42, id)
	assert.EqualValues(t, 7, port.req.Workbench)
	require.NotNil(t, port.req.Target)
	assert.EqualValues(t, 9, *port.req.Target)
	assert.Equal(t, "go on", port.req.Brief)
	assert.Empty(t, port.req.Dir)
	assert.True(t, port.watchman, "an Unguarded agent is refused to Watchman's start")
}

func TestWatchmanStarts_StartInPassesPlace(t *testing.T) {
	port := &fakeWatchmanPort{}
	_, _, startIn := watchmanStarts(port)
	id, err := startIn(context.Background(), watchmanact.StartPlace{WorkbenchID: 7, TargetID: 9, Brief: "fix", Dir: "/tmp/acme", Agent: "codex", FolderID: 3})
	require.NoError(t, err)
	assert.EqualValues(t, 42, id)
	assert.EqualValues(t, 7, port.req.Workbench)
	require.NotNil(t, port.req.Target)
	assert.EqualValues(t, 9, *port.req.Target)
	assert.Equal(t, "fix", port.req.Brief)
	assert.Equal(t, "/tmp/acme", port.req.Dir)
	assert.Equal(t, "codex", port.req.Agent)
	assert.EqualValues(t, 3, port.req.FolderID)
	assert.True(t, port.watchman, "an Unguarded agent is refused to Watchman's start")
}
