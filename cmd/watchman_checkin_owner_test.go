package cmd

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentfiles"
	"watchtower/internal/chat"
	"watchtower/internal/db"
	"watchtower/internal/orchestrator"
)

const (
	checkinOwnerUnread = "could not read what the owner wrote in this session; report it"
	checkinOwnerWrote  = "the owner wrote in this session since this check-in began; leave it"
)

// checkinOwnerEnv is a check-in's goal with sessions whose Claude Code
// transcripts stand in the test's home.
type checkinOwnerEnv struct {
	*composeEnv
	goal, wb int64
	folder   string
}

func newCheckinOwnerEnv(t *testing.T) *checkinOwnerEnv {
	t.Helper()
	e, goal := newCheckinEnv(t)
	f := &checkinOwnerEnv{composeEnv: e, goal: goal, folder: t.TempDir()}
	var err error
	f.wb, err = e.d.CreateWorkbench("acme", f.folder)
	require.NoError(t, err)
	_, err = e.d.Exec(`UPDATE targets SET project_id = ? WHERE id = ?`, f.wb, goal)
	require.NoError(t, err)
	return f
}

// session is a session handed over an hour ago that had a turn since.
func (f *checkinOwnerEnv) session(t *testing.T, conv string) int64 {
	t.Helper()
	now := time.Now().UTC()
	res, err := f.d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, agent_state, agent_state_at, target_id)
		VALUES (?, 'claude', 'Search', ?, ?, 'waiting', ?, ?)`, f.wb, f.folder, conv, now.Add(-30*time.Minute).Format("2006-01-02T15:04:05.000Z"), f.goal)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	require.NoError(t, f.d.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: id, ArmedAt: now.Add(-time.Hour), ArmedBy: "desktop"}))
	return id
}

// writes appends a line the owner typed then to the transcript of conv.
func (f *checkinOwnerEnv) writes(t *testing.T, conv, text string, at time.Time) {
	t.Helper()
	path := filepath.Join(os.Getenv("HOME"), ".claude", "projects", agentfiles.Slug(f.folder), conv+".jsonl")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	raw, err := json.Marshal(map[string]any{"type": "user", "uuid": "u" + strconv.FormatInt(at.UnixNano(), 10),
		"timestamp": at.UTC().Format("2006-01-02T15:04:05.000Z"), "message": map[string]any{"role": "user", "content": text}})
	require.NoError(t, err)
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	require.NoError(t, err)
	_, err = file.Write(append(raw, '\n'))
	require.NoError(t, err)
	require.NoError(t, file.Close())
}

func stopArgs(id int64) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"session_id":%d}`, id))
}

// TestWatchmanCheckin_OwnerLinesReachTheGate: the prompt is composed in one
// process and the gate asked in another. The prompt has each session's lines or
// the mark that they were not read; the gate refuses the acts on a session
// unread then, also once it can be read, and on one the owner wrote in since,
// and lets the others by. A rerun of the slot reads anew.
func TestWatchmanCheckin_OwnerLinesReachTheGate(t *testing.T) {
	f := newCheckinOwnerEnv(t)
	goal := strconv.FormatInt(f.goal, 10)
	read, lost := f.session(t, "aaaa"), f.session(t, "bbbb")
	before := time.Now().Add(-10 * time.Minute)
	f.writes(t, "aaaa", "do not merge yet", before)

	run := func() {
		t.Helper()
		started := time.Now()
		evs := runQuery(t, query(t, "", nil, ""), f.checkinArgs("checkin-1")...)
		require.Contains(t, eventTypes(evs), chat.EventStarted, "%+v", evs)
		at, found, err := db.OrchestratorTurnRecordedAt(f.d, f.conv, "checkin-1")
		require.NoError(t, err)
		require.True(t, found)
		assert.False(t, at.Before(started), "the time of this run, not of an earlier one")
	}
	run()
	prompt := f.captured(t, "prompt.txt")
	assert.Contains(t, prompt, `"text":"do not merge yet"`)
	assert.Contains(t, prompt, `"owner_lines_unread":true`)
	assert.Contains(t, f.captured(t, "system.txt"), "the owner's words in that session")

	gate := f.turnGate(t, goal, "checkin-1")
	require.NoError(t, gate("stop_session", stopArgs(read)), "the line is in the prompt")
	require.EqualError(t, gate("stop_session", stopArgs(lost)), checkinOwnerUnread)
	f.writes(t, "bbbb", "keep this one open", before)
	require.EqualError(t, gate("stop_session", stopArgs(lost)), checkinOwnerUnread, "the prompt did not show it")
	f.writes(t, "aaaa", "wait for me", time.Now())
	require.EqualError(t, gate("stop_session", stopArgs(read)), checkinOwnerWrote)
	require.EqualError(t, f.turnGate(t, goal, "checkin-1")("stop_session", stopArgs(read)), checkinOwnerWrote, "a second child of the turn")

	// The slot's rerun.
	_, err := f.d.Exec(`UPDATE chat_messages SET status = 'error' WHERE role = 'assistant'`)
	require.NoError(t, err)
	time.Sleep(time.Until(time.Now().Truncate(time.Second).Add(time.Second))) // a line in the second the turn began counts as after it
	run()
	prompt = f.captured(t, "prompt.txt")
	assert.Contains(t, prompt, `"text":"keep this one open"`)
	assert.Contains(t, prompt, `"text":"wait for me"`)
	assert.NotContains(t, prompt, `"owner_lines_unread":true`)
	gate = f.turnGate(t, goal, "checkin-1")
	require.NoError(t, gate("stop_session", stopArgs(read)))
	require.NoError(t, gate("stop_session", stopArgs(lost)))
}

// TestCheckinOwner_StoredTurn: what the gate takes from the turn's row. A row
// that is gone or does not read acts on no session.
func TestCheckinOwner_StoredTurn(t *testing.T) {
	f := newCheckinOwnerEnv(t)
	s := f.session(t, "aaaa")
	began := time.Now().Add(-5 * time.Minute)
	f.writes(t, "aaaa", "do not merge yet", began.Add(-time.Minute))
	require.NoError(t, f.d.WithTx(func(tx *sql.Tx) error {
		return db.InsertOrchestratorTurnTx(tx, "c1", f.conv, 1, db.OrchestratorTurnAccess{Origin: orchestrator.OriginWatchman}, began)
	}))
	wrote := func(turn, grants string) (bool, error) {
		o := checkinOwner(f.d, f.conv, turn, grants)
		if o.Since.IsZero() {
			return false, fmt.Errorf("no time")
		}
		return o.Wrote(t.Context(), s, o.Since)
	}
	got, err := wrote("c1", "")
	require.NoError(t, err)
	assert.False(t, got)
	_, err = wrote("c2", "")
	require.EqualError(t, err, "no time")
	_, err = wrote("c1", "typing")
	require.EqualError(t, err, "no time")
	_, err = wrote("c1", orchestrator.CheckinGrants([]int64{s}))
	require.Error(t, err)
	// A transcript may hold whole seconds: the second the turn began counts.
	f.writes(t, "aaaa", "stop", began.Truncate(time.Second))
	got, err = wrote("c1", "")
	require.NoError(t, err)
	assert.True(t, got)
	_, err = f.d.Exec(`UPDATE orchestrator_turns SET created_at = 'soon'`)
	require.NoError(t, err)
	_, err = wrote("c1", "")
	require.EqualError(t, err, "no time")
}
