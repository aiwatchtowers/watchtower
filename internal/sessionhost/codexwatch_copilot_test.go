package sessionhost

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/sessionagent"
)

// copilotAbortAt is the abort line's time in the Copilot feed fixture.
var copilotAbortAt = time.Date(2026, 1, 1, 0, 0, 15, 0, time.UTC)

// copilotWatch is a watch over a Copilot row in state, stamped stateAt,
// whose events.jsonl is the feed fixture ending in an abort.
func copilotWatch(t *testing.T, state string, stateAt time.Time) (*CodexWatch, *fakeWatchStore) {
	t.Helper()
	p, ok := sessionagent.PullerOf("copilot")
	require.True(t, ok, "the copilot adapter pulls nothing")
	sid := "00000000-0000-4000-8000-000000000100"
	home := t.TempDir()
	dir := filepath.Join(home, "session-state", sid)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	src, err := os.ReadFile(filepath.Join("..", "harness", "copilot", "testdata", "feed", "session.jsonl"))
	require.NoError(t, err)
	path := filepath.Join(dir, "events.jsonl")
	require.NoError(t, os.WriteFile(path, src, 0o600))
	store := &fakeWatchStore{row: db.CodexWatchRow{ID: 7, WorkbenchID: 1, Kind: "copilot", State: state,
		StateAt: stateAt, SessionID: sid, TranscriptPath: path}}
	return NewCodexWatch(7, "copilot", p, store, home, func(string, ...any) {}), store
}

// Esc in Copilot's permission dialog fires no hook (Caps.PullEndsApproval):
// the watch reads an approval row's transcript and hands its abort to the
// store, whose guards (recordCodexPull) end the approval when the abort is
// newer. Codex keeps its approval rows to checkFailedApproval
// (TestCodexWatch_StopsAtFinishedDeletedOrNotWorking,
// TestCodexWatchCorroboratesErrorBeforeReplacingApproval).
func TestCopilotWatch_ApprovalRowReadsTheAbort(t *testing.T) {
	w, store := copilotWatch(t, "approval", copilotAbortAt.Add(-time.Minute))
	assert.False(t, w.Tick(copilotAbortAt.Add(time.Minute)))
	_, turns := store.snapshot()
	require.Len(t, turns, 1)
	assert.True(t, turns[0].Aborted)
	assert.True(t, copilotAbortAt.Equal(turns[0].At), "turn at %v", turns[0].At)
}
