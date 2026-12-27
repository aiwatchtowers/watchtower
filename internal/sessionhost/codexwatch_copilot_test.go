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

// An approval row whose transcript stays missing is given up once: no
// not-watched mark lands on an approval row, so the watch remembers the
// approval (its agent_state_at) and arms no more until the state changes,
// instead of locating and giving up again every CodexMissingGiveUp.
func TestCopilotWatch_ApprovalGiveUpDoesNotRearm(t *testing.T) {
	w, store := copilotWatch(t, "approval", copilotAbortAt.Add(-time.Minute))
	store.set(func(r *db.CodexWatchRow) { r.TranscriptPath = filepath.Join(t.TempDir(), "gone", "events.jsonl") })
	locates := 0
	w.locate = func(string, string, string) (string, bool) { locates++; return "", false }
	now := copilotAbortAt
	tick := func(n int) {
		for range n {
			now = now.Add(CodexWatchEvery)
			require.False(t, w.Tick(now))
		}
	}
	tick(60) // 120 s: four give-up periods
	assert.Equal(t, 1, locates, "one arm, one give-up")
	issues, turns := store.snapshot()
	assert.Empty(t, issues, "no mark lands on an approval row")
	assert.Empty(t, turns)

	// A hook's new approval (a later agent_state_at) arms the watch again.
	store.set(func(r *db.CodexWatchRow) { r.StateAt = r.StateAt.Add(time.Hour) })
	tick(1)
	assert.Equal(t, 2, locates)
}

// A transcript that recovers after the give-up re-arms the watch without
// any state change: the file that appears (and gains the abort line) is
// read, and its abort goes to the store, which ends the approval
// (recordCodexPull, cmd's TestCopilotAbortClearsApproval). While it still
// cannot be stat'ed, the give-up holds.
func TestCopilotWatch_ApprovalGiveUpEndsWhenTheTranscriptRecovers(t *testing.T) {
	w, store := copilotWatch(t, "approval", copilotAbortAt.Add(-time.Minute))
	path := store.row.TranscriptPath
	src, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NoError(t, os.Remove(path))
	w.locate = func(string, string, string) (string, bool) { return "", false }
	now := copilotAbortAt
	tick := func(n int) {
		for range n {
			now = now.Add(CodexWatchEvery)
			require.False(t, w.Tick(now))
		}
	}
	tick(20) // past CodexMissingGiveUp
	require.True(t, w.approvalGaveUp.set, "gave up on the missing transcript")
	tick(5)
	_, turns := store.snapshot()
	require.Empty(t, turns)

	require.NoError(t, os.WriteFile(path, src, 0o600))
	tick(1)
	_, turns = store.snapshot()
	require.Len(t, turns, 1)
	assert.True(t, turns[0].Aborted)
}

// A row whose agent_state_at is NULL (zero) is read on its first tick: the
// give-up is a flag, never a zero-time sentinel that matches it.
func TestCopilotWatch_NullStateAtApprovalReadOnFirstTick(t *testing.T) {
	w, store := copilotWatch(t, "approval", time.Time{})
	require.False(t, w.Tick(copilotAbortAt.Add(time.Minute)))
	_, turns := store.snapshot()
	require.Len(t, turns, 1)
	assert.True(t, turns[0].Aborted)
}

// The give-up remembers the transcript as the failed attempt saw it, not as
// it stands after the not-watched write: an abort that lands while
// SetIssue runs (the file appears with it) is a change, and the next tick
// reads it.
func TestCopilotWatch_AbortAppendedDuringGiveUpIsRead(t *testing.T) {
	w, store := copilotWatch(t, "approval", copilotAbortAt.Add(-time.Minute))
	path := store.row.TranscriptPath
	src, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NoError(t, os.Remove(path))
	w.locate = func(string, string, string) (string, bool) { return "", false }
	store.onSetIssue = func() {
		if _, err := os.Stat(path); err != nil {
			require.NoError(t, os.WriteFile(path, src, 0o600))
		}
	}
	now := copilotAbortAt
	tick := func(n int) {
		for range n {
			now = now.Add(CodexWatchEvery)
			require.False(t, w.Tick(now))
		}
	}
	for i := 0; !w.approvalGaveUp.set; i++ {
		require.Less(t, i, 20, "no give-up past CodexMissingGiveUp")
		tick(1)
	}
	require.FileExists(t, path, "SetIssue wrote the file")
	_, turns := store.snapshot()
	require.Empty(t, turns, "gave up on this tick, read on the next")

	tick(1)
	_, turns = store.snapshot()
	require.Len(t, turns, 1, "the file written during the give-up is read")
	assert.True(t, turns[0].Aborted)
}

// A give-up holds for the stored transcript path it was taken on: a new
// agent_transcript_path (agent_state_at unchanged) re-arms the watch, which
// reads the new file.
func TestCopilotWatch_ApprovalGiveUpEndsOnANewTranscriptPath(t *testing.T) {
	w, store := copilotWatch(t, "approval", copilotAbortAt.Add(-time.Minute))
	src, err := os.ReadFile(store.row.TranscriptPath)
	require.NoError(t, err)
	stateAt := store.row.StateAt
	store.set(func(r *db.CodexWatchRow) { r.TranscriptPath = filepath.Join(t.TempDir(), "gone", "events.jsonl") })
	w.locate = func(string, string, string) (string, bool) { return "", false }
	now := copilotAbortAt
	tick := func(n int) {
		for range n {
			now = now.Add(CodexWatchEvery)
			require.False(t, w.Tick(now))
		}
	}
	tick(20)
	require.True(t, w.approvalGaveUp.set, "gave up on the missing transcript")

	moved := filepath.Join(t.TempDir(), "events.jsonl")
	require.NoError(t, os.WriteFile(moved, src, 0o600))
	store.set(func(r *db.CodexWatchRow) { r.TranscriptPath = moved })
	require.True(t, stateAt.Equal(store.row.StateAt), "agent_state_at unchanged")
	tick(1)
	_, turns := store.snapshot()
	require.Len(t, turns, 1, "the new path is read")
	assert.True(t, turns[0].Aborted)
}

// A read-path permission give-up (the stat works, the open fails after
// chmod 000) re-arms once the mode is restored: chmod moves only the
// permission bits and the inode change time, which the approval give-up
// compares (the bits alone suffice where ctime is coarse, as on Linux
// before 6.13). Until then it holds: no second give-up per tick.
func TestCopilotWatch_ApprovalGiveUpEndsOnAChmodBack(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode-000 file")
	}
	w, store := copilotWatch(t, "approval", copilotAbortAt.Add(-time.Minute))
	path := store.row.TranscriptPath
	require.NoError(t, os.Chmod(path, 0o000))
	t.Cleanup(func() { _ = os.Chmod(path, 0o600) })
	issues := 0
	store.onSetIssue = func() { issues++ }
	now := copilotAbortAt
	tick := func(n int) {
		for range n {
			now = now.Add(CodexWatchEvery)
			require.False(t, w.Tick(now))
		}
	}
	tick(1)
	require.True(t, w.approvalGaveUp.set, "gave up on the unreadable transcript")
	tick(5)
	assert.Equal(t, 1, issues, "the give-up holds while nothing changes")
	_, turns := store.snapshot()
	require.Empty(t, turns)

	require.NoError(t, os.Chmod(path, 0o600))
	// Coarse ctime (Linux before 6.13): both chmods land the same inode
	// change time. Pin the give-up's ctime to the restored file's, so only
	// the permission bits tell the change.
	st, err := os.Stat(path)
	require.NoError(t, err)
	w.approvalGaveUp.ctime = ctimeOf(st)
	tick(1)
	_, turns = store.snapshot()
	require.Len(t, turns, 1, "the readable transcript is read again")
	assert.True(t, turns[0].Aborted)
}
