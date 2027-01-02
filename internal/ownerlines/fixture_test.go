package ownerlines

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"watchtower/internal/agentfiles"
	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/sessionfeed"
)

// Conversation ids, in the shape Codex needs.
const (
	convA = "aaaaaaaa-0000-0000-0000-000000000001"
	convB = "bbbbbbbb-0000-0000-0000-000000000002"
	convC = "cccccccc-0000-0000-0000-000000000003"
)

const sessionID int64 = 7

// recorder is a Source that notes the cursor of every read.
type recorder struct {
	Source
	mu    sync.Mutex
	reads map[string][]string // conversation -> cursors, "" = from the start
	// fail answers a read in the source's place when it says so.
	fail func(ctx context.Context, conv string) error
}

func (s *recorder) Read(ctx context.Context, c sessionfeed.Conversation, after *sessionfeed.Cursor) (*sessionfeed.Result, error) {
	s.mu.Lock()
	cursor := ""
	if after != nil {
		cursor = after.String()
	}
	s.reads[c.AgentSessionID] = append(s.reads[c.AgentSessionID], cursor)
	fail := s.fail
	s.mu.Unlock()
	if fail != nil {
		if err := fail(ctx, c.AgentSessionID); err != nil {
			return nil, err
		}
	}
	return s.Source.Read(ctx, c, after)
}

// fixture is a session handed over at handedOver, its agent's home in a
// temporary folder and a clock that a step moves on by a second.
type fixture struct {
	t      *testing.T
	d      *db.DB
	kind   string
	home   string
	folder string
	src    *recorder
	r      *Reader
	clock  time.Time
	opened map[string]bool
}

func newFixture(t *testing.T, kind string) *fixture {
	t.Helper()
	d, err := db.Open(":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	f := &fixture{t: t, d: d, kind: kind, home: t.TempDir(), folder: t.TempDir(), clock: handedOver.Add(time.Minute), opened: map[string]bool{}}
	f.exec(`INSERT INTO projects (id, name, folder_path) VALUES (1, 'acme', ?)`, f.folder)
	f.session(sessionID)
	home := func() string { return f.home }
	env := harness.Env{Overrides: map[harness.ID]harness.Override{"claude": {Home: home}, "codex": {Home: home}}}
	f.src = &recorder{Source: NewSource(d, env), reads: map[string][]string{}}
	f.r = New(d, f.src, nil, func() time.Time { return f.clock })
	return f
}

// both runs test for a Claude Code and a Codex session.
func both(t *testing.T, test func(t *testing.T, f *fixture)) {
	for _, kind := range []string{"claude", "codex"} {
		t.Run(kind, func(t *testing.T) { test(t, newFixture(t, kind)) })
	}
}

func (f *fixture) exec(q string, args ...any) {
	f.t.Helper()
	_, err := f.d.Exec(q, args...)
	require.NoError(f.t, err)
}

// session adds session id, handed over.
func (f *fixture) session(id int64) {
	f.t.Helper()
	f.exec(`INSERT INTO terminal_sessions (id, project_id, kind, title, folder_path) VALUES (?, 1, ?, 'Inbox cleanup', ?)`, id, f.kind, f.folder)
	require.NoError(f.t, f.d.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: id, ArmedAt: handedOver, ArmedBy: "desktop"}))
}

func (f *fixture) tick() time.Time {
	f.clock = f.clock.Add(time.Second)
	return f.clock
}

// open makes conv the current conversation, as a start, a /clear or a resume
// does: no state, the time of the run in agent_state_at.
func (f *fixture) open(conv string) { f.openIn(sessionID, conv) }

func (f *fixture) openIn(id int64, conv string) {
	f.t.Helper()
	at := f.tick()
	f.exec(`UPDATE terminal_sessions SET agent_session_id = ?, agent_state = NULL, agent_state_at = ? WHERE id = ?`,
		conv, at.Format("2006-01-02T15:04:05.000Z"), id)
	if f.opened[conv] {
		return
	}
	f.opened[conv] = true
	// The row's trigger may have written the real time.
	f.exec(`INSERT OR REPLACE INTO terminal_session_agent_sessions (terminal_session_id, agent_session_id, first_seen_at) VALUES (?, ?, ?)`,
		id, conv, at.Format(time.RFC3339))
}

func (f *fixture) state(state string) { f.stateOf(sessionID, state) }

func (f *fixture) stateOf(id int64, state string) {
	f.t.Helper()
	f.exec(`UPDATE terminal_sessions SET agent_state = ?, agent_state_at = ? WHERE id = ?`, state, f.tick().Format("2006-01-02T15:04:05.000Z"), id)
}

// path is where conv's transcript stands.
func (f *fixture) path(conv string) string {
	if f.kind == "codex" {
		return filepath.Join(f.home, "sessions", "2026", "12", "31", "rollout-2026-12-31T09-00-00-"+conv+".jsonl")
	}
	return filepath.Join(f.home, "projects", agentfiles.Slug(f.folder), conv+".jsonl")
}

// record is the agent's record of a line typed at at.
func (f *fixture) record(id, text string, at time.Time) string {
	stamp := at.Format("2006-01-02T15:04:05.000Z")
	v := map[string]any{"type": "user", "uuid": id, "timestamp": stamp, "message": map[string]any{"role": "user", "content": text}}
	if f.kind == "codex" {
		v = map[string]any{"type": "event_msg", "timestamp": stamp, "payload": map[string]any{"type": "user_message", "message": text}}
	}
	raw, err := json.Marshal(v)
	require.NoError(f.t, err)
	return string(raw) + "\n"
}

func (f *fixture) append(conv, records string) {
	f.t.Helper()
	path := f.path(conv)
	require.NoError(f.t, os.MkdirAll(filepath.Dir(path), 0o755))
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	require.NoError(f.t, err)
	_, err = file.WriteString(records)
	require.NoError(f.t, err)
	require.NoError(f.t, file.Close())
}

// turn is a whole turn in conv that the owner started with text.
func (f *fixture) turn(conv, text string) {
	f.t.Helper()
	f.state("working")
	at := f.tick()
	f.append(conv, f.record("u"+at.Format("150405"), text, at))
	f.state("waiting")
	f.tick()
}

func (f *fixture) remove(conv string) {
	f.t.Helper()
	require.NoError(f.t, os.Remove(f.path(conv)))
	f.tick()
}

func (f *fixture) read() (Read, error) {
	f.t.Helper()
	f.tick()
	return f.r.Session(context.Background(), sessionID)
}

// lines is a read that must succeed.
func (f *fixture) lines() []string {
	f.t.Helper()
	read, err := f.read()
	require.NoError(f.t, err)
	return texts(read.Lines)
}

func (f *fixture) saved() (*db.OwnerSession, []string) {
	f.t.Helper()
	s, lines, err := f.d.OwnerSessionSaved(sessionID)
	require.NoError(f.t, err)
	return s, texts(lines)
}

// gone is a read that must tell a loss; it returns when that was found.
func (f *fixture) gone() time.Time {
	f.t.Helper()
	read, err := f.read()
	require.ErrorIs(f.t, err, ErrGone)
	return read.GoneAt
}

// handOver covers the session from at on by its own hand-over.
func (f *fixture) handOver(at time.Time) {
	f.t.Helper()
	require.NoError(f.t, f.d.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: sessionID, ArmedAt: at, ArmedBy: "desktop"}))
}

// resetStamp is what ClearTerminalAgentState and a hook plugin's run leave of
// the agent's report: nothing.
func (f *fixture) resetStamp() {
	f.exec(`UPDATE terminal_sessions SET agent_state = NULL, agent_state_at = NULL WHERE id = ?`, sessionID)
}
