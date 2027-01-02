package cmd

import (
	"context"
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
	"watchtower/internal/hub/actions/handlers"
	"watchtower/internal/orchestrator"
	"watchtower/internal/sessionstart"
	"watchtower/internal/watchmanact"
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
	f.record(t, conv, at, "user", text)
}

// writesAgent appends a reply of the agent's.
func (f *checkinOwnerEnv) writesAgent(t *testing.T, conv string, at time.Time) {
	t.Helper()
	f.record(t, conv, at, "assistant", []map[string]any{{"type": "text", "text": "Done."}})
}

func (f *checkinOwnerEnv) record(t *testing.T, conv string, at time.Time, role string, content any) {
	t.Helper()
	path := filepath.Join(os.Getenv("HOME"), ".claude", "projects", agentfiles.Slug(f.folder), conv+".jsonl")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	raw, err := json.Marshal(map[string]any{"type": role, "uuid": "u" + strconv.FormatInt(at.UnixNano(), 10),
		"timestamp": at.UTC().Format("2006-01-02T15:04:05.000Z"), "message": map[string]any{"role": role, "content": content}})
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
	shown := orchestrator.CheckinGrants(map[int64]int{s: 1})
	got, err := wrote("c1", shown)
	require.NoError(t, err)
	assert.False(t, got)
	_, err = wrote("c2", shown)
	require.EqualError(t, err, "no time")
	_, err = wrote("c1", "typing")
	require.EqualError(t, err, "no time")
	got, err = wrote("c1", "")
	require.NoError(t, err)
	assert.True(t, got, "the prompt did not show the session")
	// A line that reached the transcript late, with a time from before the turn.
	f.writes(t, "aaaa", "keep the old flag", began.Add(-2*time.Minute))
	got, err = wrote("c1", shown)
	require.NoError(t, err)
	assert.True(t, got)
	shown = orchestrator.CheckinGrants(map[int64]int{s: 2})
	got, err = wrote("c1", shown)
	require.NoError(t, err)
	assert.False(t, got)
	// A transcript may hold whole seconds: the second the turn began counts.
	f.writes(t, "aaaa", "stop", began.Truncate(time.Second))
	shown = orchestrator.CheckinGrants(map[int64]int{s: 3})
	got, err = wrote("c1", shown)
	require.NoError(t, err)
	assert.True(t, got)
	_, err = f.d.Exec(`UPDATE orchestrator_turns SET created_at = 'soon'`)
	require.NoError(t, err)
	_, err = wrote("c1", shown)
	require.EqualError(t, err, "no time")
}

// TestWatchmanCheckin_SessionNotInThePrompt: the prompt lists neither a session
// that finished nor one that joined the goal after it was composed. Any line of
// the owner's in such a session refuses the acts on it, an old one too; without
// one they pass. A finished session whose transcript is gone may be closed.
func TestWatchmanCheckin_SessionNotInThePrompt(t *testing.T) {
	f := newCheckinOwnerEnv(t)
	goal := strconv.FormatInt(f.goal, 10)
	old := time.Now().Add(-10 * time.Minute)
	finished := func(conv string) int64 {
		id := f.session(t, conv)
		_, err := f.d.Exec(`UPDATE terminal_sessions SET finished_at = ? WHERE id = ?`, old.UTC().Format(time.RFC3339), id)
		require.NoError(t, err)
		return id
	}
	kept, silent, lost := finished("aaaa"), finished("bbbb"), finished("cccc")
	f.writes(t, "aaaa", "keep this one open", old)
	f.writesAgent(t, "bbbb", old)

	evs := runQuery(t, query(t, "", nil, ""), f.checkinArgs("checkin-1")...)
	require.Contains(t, eventTypes(evs), chat.EventStarted, "%+v", evs)
	assert.NotContains(t, f.captured(t, "prompt.txt"), "keep this one open")

	gate := f.turnGate(t, goal, "checkin-1")
	require.EqualError(t, gate("close_session", stopArgs(kept)), checkinOwnerWrote)
	require.NoError(t, gate("close_session", stopArgs(silent)))
	b := f.turnBinding(t, goal, "checkin-1")
	require.NotNil(t, b.SessionGate, "the close asks again before its effects")
	require.EqualError(t, b.SessionGate(t.Context(), "close_session", kept), checkinOwnerWrote)
	require.NoError(t, b.SessionGate(t.Context(), "close_session", silent))
	require.NoError(t, gate("close_session", stopArgs(lost)), "a lost transcript does not hold the close")
	require.EqualError(t, gate("stop_session", stopArgs(lost)), checkinOwnerUnread)

	joined, quiet := f.session(t, "dddd"), f.session(t, "eeee")
	f.writes(t, "dddd", "do not merge yet", old)
	f.writesAgent(t, "eeee", old)
	require.EqualError(t, gate("stop_session", stopArgs(joined)), checkinOwnerWrote)
	require.NoError(t, gate("stop_session", stopArgs(quiet)))
}

// TestWatchmanCheckin_UnreadInThePrompt: a session whose lines the prompt could
// not show takes none of the six acts in the whole turn, also when it is read at
// the call and holds no line; the turn's other session takes them all.
func TestWatchmanCheckin_UnreadInThePrompt(t *testing.T) {
	f := newCheckinOwnerEnv(t)
	lost, read := f.session(t, "aaaa"), f.session(t, "bbbb")
	old := time.Now().Add(-10 * time.Minute)
	f.writesAgent(t, "bbbb", old)
	evs := runQuery(t, query(t, "", nil, ""), f.checkinArgs("checkin-1")...)
	require.Contains(t, eventTypes(evs), chat.EventStarted, "%+v", evs)
	require.Contains(t, f.captured(t, "prompt.txt"), `"owner_lines_unread":true`)
	f.writesAgent(t, "aaaa", old)

	lines, err := ownerLinesReader(f.d, nil).Session(t.Context(), lost)
	require.NoError(t, err, "it can be read now")
	require.Empty(t, lines.Lines)
	gate := f.turnGate(t, strconv.FormatInt(f.goal, 10), "checkin-1")
	for _, session := range []int64{lost, read} {
		res, err := f.d.Exec(`INSERT INTO owner_asks (project_id, session_id, kind, title, created_at) VALUES (?, ?, 'question', 'Which?', ?)`,
			f.wb, session, old.UTC().Format(time.RFC3339))
		require.NoError(t, err)
		ask, err := res.LastInsertId()
		require.NoError(t, err)
		text := json.RawMessage(fmt.Sprintf(`{"session_id":%d,"text":"run the tests"}`, session))
		for tool, args := range map[string]json.RawMessage{
			"message_session": text, "watchman_agent_line": text, "restart_session": stopArgs(session), "stop_session": stopArgs(session),
			"close_session": stopArgs(session), "answer_ask": json.RawMessage(fmt.Sprintf(`{"ask_id":%d,"answer":{"note":"yes"}}`, ask)),
		} {
			if session == lost {
				require.EqualError(t, gate(tool, args), checkinOwnerUnread, tool)
			} else {
				require.NoError(t, gate(tool, args), tool)
			}
		}
	}
}

// TestWatchmanCheckin_TakenBackAfterThePrompt: the gate reads nothing of a session
// that was taken back, and the lines it has are no "nothing new".
func TestWatchmanCheckin_TakenBackAfterThePrompt(t *testing.T) {
	f := newCheckinOwnerEnv(t)
	session := f.session(t, "aaaa")
	f.writes(t, "aaaa", "do not merge yet", time.Now().Add(-10*time.Minute))
	evs := runQuery(t, query(t, "", nil, ""), f.checkinArgs("checkin-1")...)
	require.Contains(t, eventTypes(evs), chat.EventStarted, "%+v", evs)
	gate := f.turnGate(t, strconv.FormatInt(f.goal, 10), "checkin-1")
	require.NoError(t, gate("stop_session", stopArgs(session)), "its line is in the prompt")

	_, err := f.d.DeleteWatchmanArming("session", session)
	require.NoError(t, err)
	f.writes(t, "aaaa", "wait for me", time.Now())
	require.EqualError(t, gate("stop_session", stopArgs(session)), fmt.Sprintf("session #%d is not handed to Watchman; report it", session))
	_, lines, err := f.d.OwnerSessionSaved(session)
	require.NoError(t, err)
	assert.Len(t, lines, 1, "the new line is not read")
}

// beginPort writes a start's row and launches nothing.
type beginPort struct{ d *db.DB }

func (p beginPort) Start(ctx context.Context, r handlers.StartRequest) (handlers.StartResult, error) {
	return sessionstart.Begin(ctx, sessionstart.Deps{DB: p.d}, r)
}

func (beginPort) StopLaunch(context.Context, int64, uint64) error { return nil }

// The first prompt of a session Watchman started, by the drive or a check-in, is
// not the owner's line, in doubt neither; the same words typed later are his.
func TestWatchmanStarts_TheirPromptIsNoLineOfTheOwner(t *testing.T) {
	f := newCheckinOwnerEnv(t)
	start, _, startIn := watchmanStarts(beginPort{f.d})
	prompt := fmt.Sprintf("Work on target #%d", f.goal)
	for name, begin := range map[string]func() (int64, error){
		"a start": func() (int64, error) { return start(t.Context(), f.wb, f.goal, prompt) },
		"a start at a place": func() (int64, error) {
			return startIn(t.Context(), watchmanact.StartPlace{WorkbenchID: f.wb, TargetID: f.goal, Brief: prompt})
		},
	} {
		t.Run(name, func(t *testing.T) {
			id, err := begin()
			require.NoError(t, err)
			now := time.Now().UTC()
			require.NoError(t, f.d.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: id, ArmedAt: now.Add(-time.Hour), ArmedBy: "drive"}))
			_, err = f.d.Exec(`UPDATE terminal_sessions SET agent_state = 'waiting', agent_state_at = ? WHERE id = ?`, now.Format("2006-01-02T15:04:05.000Z"), id)
			require.NoError(t, err)
			s, err := f.d.GetTerminalSession(id)
			require.NoError(t, err)
			read := func() (texts []string) {
				t.Helper()
				got, err := ownerLinesReader(f.d, nil).Session(t.Context(), id)
				require.NoError(t, err)
				for _, l := range got.Lines {
					texts = append(texts, l.Text)
				}
				return texts
			}
			f.writes(t, s.AgentSessionID.String, prompt, now)
			assert.Empty(t, read())
			f.writes(t, s.AgentSessionID.String, prompt, now.Add(time.Second))
			assert.Equal(t, []string{prompt}, read())
		})
	}
}
