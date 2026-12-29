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
	"watchtower/internal/sessionfeed"
)

const agyWatchSession = "00000000-0000-4000-8000-000000000041"

// agyWatchRow is a working Antigravity row in a workspace database, and the
// watch of the host that runs it, on the test's clock.
type agyWatchRow struct {
	t          *testing.T
	dir        string
	transcript string // not written
	now        time.Time
	db         *db.DB
	w          *CodexWatch
	turns      int
}

func newAgyWatchRow(t *testing.T) *agyWatchRow {
	t.Helper()
	r := &agyWatchRow{t: t, dir: t.TempDir(), now: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}
	r.transcript = filepath.Join(r.dir, "brain", agyWatchSession, ".system_generated", "logs", "transcript_full.jsonl")
	r.db = watchTestDB(t, r.dir)
	wb, err := r.db.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	_, err = r.db.Exec(`INSERT INTO terminal_sessions (id, project_id, title, folder_path, kind, agent_session_id,
		agent_transcript_path, agent_state, agent_state_at) VALUES (1, ?, 'acme', '/tmp/acme', 'agy', ?, ?, 'working', ?)`,
		wb, agyWatchSession, r.transcript, db.AgentStateStamp(r.now))
	require.NoError(t, err)
	r.watch()
	return r
}

// watch starts the row's watch, as the host does at each launch.
func (r *agyWatchRow) watch() {
	r.t.Helper()
	p, ok := sessionagent.PullerOf("agy")
	require.True(r.t, ok)
	store := &DBWatchStore{DB: r.db, Record: func(*db.DB, db.CodexWatchRow, sessionfeed.Turn) error {
		r.turns++
		return nil
	}}
	r.w = NewCodexWatch(1, "agy", p, store, r.dir, func(string, ...any) {})
}

// restart is a host that closed and the one after it: the database is opened
// again and nothing of the old watch is left.
func (r *agyWatchRow) restart() {
	r.t.Helper()
	require.NoError(r.t, r.w.store.Close())
	d, err := db.Open(filepath.Join(r.dir, "watchtower.db"))
	require.NoError(r.t, err)
	r.t.Cleanup(func() { _ = d.Close() })
	r.db = d
	r.watch()
}

func (r *agyWatchRow) write(text string) {
	r.t.Helper()
	require.NoError(r.t, os.MkdirAll(filepath.Dir(r.transcript), 0o700))
	require.NoError(r.t, os.WriteFile(r.transcript, []byte(text), 0o600))
}

// ticks runs the watch for d and returns the row's mark.
func (r *agyWatchRow) ticks(d time.Duration) string {
	r.t.Helper()
	for end := r.now.Add(d); r.now.Before(end); {
		r.now = r.now.Add(CodexWatchEvery)
		require.False(r.t, r.w.Tick(r.now))
	}
	row, err := r.db.GetCodexWatchRow(1)
	require.NoError(r.t, err)
	assert.Equal(r.t, "working", row.State)
	assert.Zero(r.t, r.turns)
	return row.WatchIssue
}

// hook is any hook of the agent: it clears the mark.
func (r *agyWatchRow) hook() {
	r.t.Helper()
	_, err := r.db.ClearAgentWatchIssue(1)
	require.NoError(r.t, err)
}

const (
	agyReadable = `{"type":"PLANNER_RESPONSE","status":"DONE","content":"ok"}` + "\n"
	agyLost     = CodexMissingGiveUp + 2*CodexWatchEvery
)

// A working agy row whose transcript cannot be read says so: its interrupts
// would go unseen. A readable one has no mark.
func TestAgyWatch_MarksALostTranscript(t *testing.T) {
	for _, c := range []struct {
		name, text string
		mode       os.FileMode
		want       string
	}{
		{name: "missing", want: db.WatchIssueMissing},
		{name: "bad last line", text: agyReadable + "{not json\n", mode: 0o600, want: db.WatchIssueUnreadable},
		{name: "refused", text: agyReadable, mode: 0, want: db.WatchIssuePermission},
		{name: "readable", text: agyReadable, mode: 0o600},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.text != "" && c.mode == 0 && os.Geteuid() == 0 {
				t.Skip("root reads a mode-000 file")
			}
			r := newAgyWatchRow(t)
			if c.text != "" {
				r.write(c.text)
				require.NoError(t, os.Chmod(r.transcript, c.mode))
			}
			assert.Equal(t, c.want, r.ticks(agyLost))
		})
	}
}

// The host closed before its watch gave up: the next host's watch counts its
// own time and marks the row.
func TestAgyWatch_RestartBeforeTheMark(t *testing.T) {
	r := newAgyWatchRow(t)
	require.Empty(t, r.ticks(CodexMissingGiveUp-2*CodexWatchEvery))
	r.restart()
	assert.Empty(t, r.ticks(CodexMissingGiveUp-2*CodexWatchEvery), "the old host's time does not count")
	assert.Equal(t, db.WatchIssueMissing, r.ticks(agyLost))
}

// The host closed after the mark: it stays until a hook of the next run clears
// it. Then it comes again for a transcript still lost, and not for one that is
// back.
func TestAgyWatch_RestartAfterTheMark(t *testing.T) {
	r := newAgyWatchRow(t)
	require.Equal(t, db.WatchIssueMissing, r.ticks(agyLost))
	r.restart()
	assert.Equal(t, db.WatchIssueMissing, r.ticks(CodexWatchEvery))

	r.hook()
	assert.Empty(t, r.ticks(CodexWatchEvery))
	assert.Equal(t, db.WatchIssueMissing, r.ticks(agyLost))

	r.restart()
	r.write(agyReadable)
	r.hook()
	assert.Empty(t, r.ticks(agyLost))
}
