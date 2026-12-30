package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentkind"
	"watchtower/internal/config"
	"watchtower/internal/hub/actions/handlers"
	"watchtower/internal/sessionstart"
	"watchtower/internal/watchmanact"
)

type fakeWatchmanPort struct {
	req      handlers.StartRequest
	startErr error
	stopErr  error
	watchman bool
	handOver func(context.Context, int64) error
	tail     func() string
	check    func(context.Context, int64) error
}

func (f *fakeWatchmanPort) Start(ctx context.Context, r handlers.StartRequest) (handlers.StartResult, error) {
	f.req, f.watchman, f.handOver = r, sessionstart.IsWatchmanStart(ctx), sessionstart.HandOverOf(ctx)
	f.tail, f.check = sessionstart.BriefTailOf(ctx), sessionstart.LaunchCheckOf(ctx)
	if errors.Is(f.startErr, sessionstart.ErrAlreadyLaunched) { // the row is there
		return handlers.StartResult{SessionID: 42}, f.startErr
	}
	if f.startErr != nil {
		return handlers.StartResult{}, f.startErr
	}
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
	id, err := startIn(context.Background(), watchmanact.StartPlace{WorkbenchID: 7, TargetID: 9, Brief: "fix", Dir: "/tmp/acme", Agent: "codex", FolderID: 3,
		ParentSessionID: 5, TargetInherited: true, Restart: true})
	require.NoError(t, err)
	assert.EqualValues(t, 42, id)
	assert.EqualValues(t, 5, port.req.ParentSessionID)
	assert.True(t, port.req.TargetInherited)
	assert.True(t, port.req.Restart)
	assert.EqualValues(t, 7, port.req.Workbench)
	require.NotNil(t, port.req.Target)
	assert.EqualValues(t, 9, *port.req.Target)
	assert.Equal(t, "fix", port.req.Brief)
	assert.Equal(t, "/tmp/acme", port.req.Dir)
	assert.Equal(t, "codex", port.req.Agent)
	assert.EqualValues(t, 3, port.req.FolderID)
	assert.True(t, port.watchman, "an Unguarded agent is refused to Watchman's start")
	assert.Nil(t, port.handOver)
	assert.Nil(t, port.tail)

	var handed int64
	_, err = startIn(context.Background(), watchmanact.StartPlace{WorkbenchID: 7, TargetID: 9,
		HandOver:  func(_ context.Context, id int64) error { handed = id; return nil },
		BriefTail: func() string { return " and tell" }})
	require.NoError(t, err)
	require.NotNil(t, port.tail)
	assert.Equal(t, " and tell", port.tail())
	require.NotNil(t, port.handOver, "the start hands the session over before its launch")
	require.NoError(t, port.handOver(context.Background(), 42))
	assert.EqualValues(t, 42, handed)
	assert.True(t, port.watchman)
	assert.Nil(t, port.check)

	refused := errors.New("taken back")
	_, err = startIn(context.Background(), watchmanact.StartPlace{WorkbenchID: 7, TargetID: 9,
		BeforeLaunch: func(context.Context, int64) error { return refused }})
	require.NoError(t, err)
	require.NotNil(t, port.check, "the start looks again before its launch")
	assert.Equal(t, refused, port.check(context.Background(), 42))
}

// Another client's launch of the new row is told in the twin's words, with the
// row it runs on.
func TestWatchmanStarts_StartInMapsAlreadyLaunched(t *testing.T) {
	port := &fakeWatchmanPort{startErr: fmt.Errorf("session 42: %w", sessionstart.ErrAlreadyLaunched)}
	_, _, startIn := watchmanStarts(port)
	id, err := startIn(context.Background(), watchmanact.StartPlace{WorkbenchID: 7, TargetID: 9})
	require.ErrorIs(t, err, watchmanact.ErrAlreadyRuns)
	assert.EqualValues(t, 42, id)
}

// The parent's move is told to the twin in its own words, so the claim goes and
// no try is counted; another failure passes as it is.
func TestWatchmanStarts_StartInMapsTargetMoved(t *testing.T) {
	port := &fakeWatchmanPort{startErr: fmt.Errorf("starting: %w", sessionstart.ErrInheritedTargetMoved)}
	_, _, startIn := watchmanStarts(port)
	_, err := startIn(context.Background(), watchmanact.StartPlace{WorkbenchID: 7, TargetID: 9})
	require.ErrorIs(t, err, watchmanact.ErrTargetMoved)

	other := errors.New("host down")
	port.startErr = other
	_, err = startIn(context.Background(), watchmanact.StartPlace{WorkbenchID: 7, TargetID: 9})
	assert.Equal(t, other, err)
}

// Watchman's starts follow a default agent set while the daemon runs; an
// unreadable file leaves the one the daemon started with.
func TestCurrentDefaultAgent(t *testing.T) {
	old := flagConfig
	t.Cleanup(func() { flagConfig = old })
	flagConfig = filepath.Join(t.TempDir(), "config.yaml")
	write := func(text string) { require.NoError(t, os.WriteFile(flagConfig, []byte(text), 0o600)) }
	started := &config.Config{Workbench: config.WorkbenchConfig{DefaultAgent: "claude"}}
	agent := currentDefaultAgent(started)

	write("workbench:\n  default_agent: codex\n")
	assert.Equal(t, agentkind.Codex, agent())
	write("workbench:\n  default_agent: claude\n")
	assert.Equal(t, agentkind.Claude, agent())
	write("workbench: [")
	assert.Equal(t, agentkind.Claude, agent())

	started.Workbench.DefaultAgent = "codex" // not the built-in default
	write("workbench: [")
	assert.Equal(t, agentkind.Codex, agent())
	write("")
	assert.Equal(t, agentkind.Codex, agent(), "empty")
	write("\n \n")
	assert.Equal(t, agentkind.Codex, agent(), "blank")
	require.NoError(t, os.Remove(flagConfig))
	assert.Equal(t, agentkind.Codex, agent(), "missing")
}
