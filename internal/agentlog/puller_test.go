package agentlog

import (
	"context"
	"errors"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentlogdb"
	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/sessionhost"
)

const pulledAgent = "pulled-agent"

// fakePuller is a module whose every conversation is a candidate of its row's
// state until its cursor has it; do answers an import (nil: one stored turn).
type fakePuller struct {
	do    func(r ImportRequest) (*ImportResult, error)
	asked *[]string
}

func (fakePuller) ID() harness.ID       { return pulledAgent }
func (fakePuller) Info() harness.Info   { return harness.Info{Label: "Pulled", DisplayName: "Pulled"} }
func (fakePuller) Setup() harness.Setup { return nil }
func (fakePuller) Caps() harness.Caps   { return harness.Caps{} }

func (fakePuller) SessionsToImport(rows []db.AgentConversation, cursors map[string]agentlogdb.AgentLogCursor, _ time.Time, live func(int64) bool) []ImportCandidate {
	var out []ImportCandidate
	for _, r := range rows {
		if (r.State == "waiting" || !live(r.RowID)) && cursors[r.SessionID].IdleAt == "" {
			out = append(out, ImportCandidate{SessionID: r.SessionID, RowID: r.RowID, Stamp: r.StateAt})
		}
	}
	return out
}

func (f fakePuller) Import(_ context.Context, r ImportRequest) (*ImportResult, error) {
	*f.asked = append(*f.asked, r.SessionID)
	if f.do != nil {
		if res, err := f.do(r); res != nil || err != nil {
			return res, err
		}
	}
	return &ImportResult{Conversations: []ImportedConversation{pulledTurn(r)}}, nil
}

func pulledTurn(r ImportRequest) ImportedConversation {
	ts := r.Stamp.Format(time.RFC3339)
	return ImportedConversation{
		Next: agentlogdb.AgentLogCursor{SessionID: r.SessionID, LastMessageID: "m1", IdleAt: agentlogdb.CursorStamp(r.Stamp)},
		Batch: agentlogdb.AgentLogBatch{
			Sessions: []agentlogdb.AgentLogSession{{SessionUUID: r.SessionID, StartedAt: ts, EndedAt: ts}},
			Events:   []agentlogdb.AgentLogEvent{{SessionUUID: r.SessionID, Key: "owner_turn:" + r.SessionID, Kind: "owner_turn", TS: ts}},
		},
	}
}

func (f *fixture) pulled(do func(ImportRequest) (*ImportResult, error)) *[]string {
	f.t.Helper()
	asked := &[]string{}
	f.t.Cleanup(harness.RegisterTemporary(fakePuller{do: do, asked: asked}))
	return asked
}

func (f *fixture) pulledRow(conv, state string) int64 {
	f.t.Helper()
	res, err := f.d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, agent_state, agent_state_at)
		VALUES (?, ?, 'T', ?, ?, ?, '2027-01-01T10:00:00.000Z')`, f.wb, pulledAgent, f.folder, conv, state)
	require.NoError(f.t, err)
	id, err := res.LastInsertId()
	require.NoError(f.t, err)
	return id
}

func (f *fixture) pull(ctx context.Context, change func(*Options)) *Result {
	f.t.Helper()
	o := Options{ClaudeDir: f.claude, CodexHome: f.codex}
	if change != nil {
		change(&o)
	}
	res, err := Scan(ctx, f.d, f.al, f.wb, o)
	require.NoError(f.t, err)
	return res
}

func (f *fixture) pulledCursors() map[string]agentlogdb.AgentLogCursor {
	f.t.Helper()
	all, err := f.al.AgentLogCursors(pulledAgent, f.folder)
	require.NoError(f.t, err)
	return all
}

func TestScan_PulledConversationIsStoredOnce(t *testing.T) {
	f := newFixture(t)
	asked := f.pulled(nil)
	row := f.pulledRow("s1", "waiting")
	res := f.pull(t.Context(), nil)
	assert.Equal(t, 1, res.Sessions)
	assert.Equal(t, 1, res.EventsWritten)
	var agent, folder string
	var gotRow, project int64
	require.NoError(t, f.al.QueryRow(`SELECT agent, folder_path, project_id, terminal_session_id FROM agent_log_sessions`).Scan(&agent, &folder, &project, &gotRow))
	assert.Equal(t, []any{pulledAgent, f.folder, f.wb, row}, []any{agent, folder, project, gotRow})

	res = f.pull(t.Context(), nil)
	assert.Equal(t, []string{"s1"}, *asked)
	assert.Equal(t, 1, res.Sessions, "still counted when nothing is new")

	// It has no file: nothing says a transcript is missing, or lists one.
	var files int
	require.NoError(t, f.al.QueryRow(`SELECT COUNT(*) FROM agent_log_files`).Scan(&files))
	assert.Zero(t, files)
	progress, err := f.al.ImportProgress(f.wb)
	require.NoError(t, err)
	assert.True(t, progress.Complete)
	assert.Equal(t, 1, progress.FilesStored, "it counts as one stored transcript")
}

func TestScan_PulledFailuresAndDefiniteAnswers(t *testing.T) {
	f := newFixture(t)
	asked := f.pulled(func(r ImportRequest) (*ImportResult, error) {
		switch r.SessionID {
		case "s1":
			return nil, &fs.PathError{Op: "open", Path: "/private/secret", Err: fs.ErrPermission}
		case "s2":
			return nil, ErrNoSuchSession
		case "s3":
			return nil, ErrForeignFolder
		}
		return nil, nil
	})
	for _, s := range []string{"s1", "s2", "s3", "s4"} {
		f.pulledRow(s, "waiting")
	}
	res := f.pull(t.Context(), nil)
	assert.ElementsMatch(t, []string{"s1", "s2", "s3", "s4"}, *asked, "a failure does not end the scan")
	assert.Equal(t, 1, res.FailedFiles)
	assert.Contains(t, res.FirstFailure.Error(), "importing pulled-agent session s1")
	assert.NotContains(t, res.FirstFailure.Error(), "secret")
	assert.Equal(t, 1, res.Sessions)
	cursors := f.pulledCursors()
	assert.Empty(t, cursors["s1"].IdleAt)
	assert.NotEmpty(t, cursors["s1"].ImportedAt)
	for _, s := range []string{"s2", "s3", "s4"} {
		assert.Equal(t, "2027-01-01T10:00:00.000Z", cursors[s].IdleAt, s)
	}
	*asked = nil
	f.pull(t.Context(), nil)
	assert.Equal(t, []string{"s1"}, *asked)
}

// The budget used up by files still leaves every module one import, and the
// pulled step never stops the files from being read.
func TestScan_PulledGetsOneImportWithoutBudget(t *testing.T) {
	f := newFixture(t)
	asked := f.pulled(nil)
	f.pulledRow("s1", "waiting")
	f.pulledRow("s2", "waiting")
	now := time.Date(2027, 1, 1, 11, 0, 0, 0, time.UTC)
	spent := func(o *Options) {
		o.Budget = time.Second
		o.Now = func() time.Time { now = now.Add(time.Minute); return now }
	}
	f.write(f.folder, "c1.jsonl", call(t, "c1", f.folder, "u1", "m1", "r1", 5))
	res := f.pull(t.Context(), spent)
	assert.True(t, res.Incomplete)
	assert.Len(t, *asked, 1)
	f.pull(t.Context(), spent)
	assert.Len(t, *asked, 2)
	assert.NotEqual(t, (*asked)[0], (*asked)[1])
	f.pull(t.Context(), nil)
	calls, _ := f.totals()
	assert.Equal(t, int64(1), calls)
}

func TestScan_PulledLosesRaceWritesNothing(t *testing.T) {
	f := newFixture(t)
	f.pulled(func(r ImportRequest) (*ImportResult, error) {
		_, err := f.al.ApplyPulledBatch(agentlogdb.AgentLogBatch{}, agentlogdb.AgentLogCursor{},
			agentlogdb.AgentLogCursor{Agent: pulledAgent, SessionID: r.SessionID, Folder: f.folder, LastMessageID: "other", IdleAt: "x"})
		return nil, err
	})
	f.pulledRow("s1", "waiting")
	res := f.pull(t.Context(), nil)
	assert.Zero(t, res.EventsWritten)
	assert.Zero(t, res.FailedFiles)
	assert.Zero(t, res.Sessions)
	assert.Equal(t, "other", f.pulledCursors()["s1"].LastMessageID)
}

// A batch the database refuses leaves no row and no moved cursor.
func TestScan_PulledStoreFailureKeepsCandidate(t *testing.T) {
	f := newFixture(t)
	bad := true
	asked := f.pulled(func(r ImportRequest) (*ImportResult, error) {
		conv := pulledTurn(r)
		if bad {
			conv.Batch.Events = append(conv.Batch.Events, agentlogdb.AgentLogEvent{SessionUUID: "nobody", Key: "k", Kind: "owner_turn", TS: "x"})
		}
		return &ImportResult{Conversations: []ImportedConversation{conv}}, nil
	})
	f.pulledRow("s1", "waiting")
	assert.Equal(t, 1, f.pull(t.Context(), nil).FailedFiles)
	assert.Empty(t, f.pulledCursors()["s1"].IdleAt)
	bad = false
	assert.Equal(t, 1, f.pull(t.Context(), nil).EventsWritten)
	assert.Len(t, *asked, 2)
}

// A stored folder that cannot be read is not "never stored": the conversation
// is neither matched anew nor settled as foreign.
func TestScan_PulledFolderLookupFailure(t *testing.T) {
	f := newFixture(t)
	asked := f.pulled(func(ImportRequest) (*ImportResult, error) {
		_, err := f.al.Exec(`DROP VIEW agent_log_session_totals; ALTER TABLE agent_log_sessions RENAME TO gone`)
		require.NoError(t, err)
		return nil, errors.New("failed")
	})
	f.pulledRow("s1", "waiting")
	f.pulledRow("s2", "waiting")
	_, err := Scan(t.Context(), f.d, f.al, f.wb, Options{ClaudeDir: f.claude, CodexHome: f.codex})
	require.ErrorContains(t, err, "agent_log_sessions")
	assert.Len(t, *asked, 1)
	assert.NotContains(t, f.pulledCursors(), "s2")
}

func TestScan_PulledLiveRows(t *testing.T) {
	f := newFixture(t)
	asked := f.pulled(nil)
	r1, r2 := f.pulledRow("s1", "working"), f.pulledRow("s2", "working")
	hostAsked := 0
	host := func(live map[int64]bool, err error) func(*Options) {
		return func(o *Options) {
			o.LiveRows = func(context.Context) (map[int64]bool, error) { hostAsked++; return live, err }
		}
	}
	assert.Zero(t, f.pull(t.Context(), nil).FailedFiles)
	assert.Empty(t, *asked, "nobody says what runs: nothing is taken for ended")
	res := f.pull(t.Context(), host(nil, errors.New("dial /private/secret")))
	assert.Empty(t, *asked)
	assert.Equal(t, 1, res.FailedFiles)
	assert.NotContains(t, res.FirstFailure.Error(), "secret")
	f.pull(t.Context(), host(map[int64]bool{r1: true, r2: true}, nil))
	assert.Empty(t, *asked)
	assert.Equal(t, 2, hostAsked, "once per scan")
	f.pull(t.Context(), host(map[int64]bool{r1: true}, nil))
	assert.Equal(t, []string{"s2"}, *asked)
	f.pull(t.Context(), host(nil, nil))
	assert.Equal(t, []string{"s2", "s1"}, *asked)
}

// A scan stopped during an import, by a daemon that quits, is no failure and
// leaves no cursor.
func TestScan_PulledStopped(t *testing.T) {
	f := newFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f.pulled(func(ImportRequest) (*ImportResult, error) { cancel(); return nil, context.Canceled })
	f.pulledRow("s1", "waiting")
	f.pulledRow("s2", "waiting")
	res, _ := Scan(ctx, f.d, f.al, f.wb, Options{ClaudeDir: f.claude, CodexHome: f.codex})
	require.NotNil(t, res)
	assert.True(t, res.Incomplete)
	assert.Zero(t, res.FailedFiles)
	assert.Empty(t, f.pulledCursors())
}

func TestScan_PulledSubagentFailureAndUnknownKinds(t *testing.T) {
	f := newFixture(t)
	f.pulled(func(r ImportRequest) (*ImportResult, error) {
		conv := pulledTurn(r)
		conv.Next.IdleAt = ""
		return &ImportResult{Conversations: []ImportedConversation{conv}, Incomplete: true,
			Failures: []ImportFailure{{SessionID: "child", Err: errors.New("x")}},
			Unknown:  map[string]int{"new-kind": 2, "secret words": 1}}, nil
	})
	f.pulledRow("s1", "waiting")
	res := f.pull(t.Context(), nil)
	assert.Equal(t, 1, res.EventsWritten)
	assert.Equal(t, 1, res.FailedFiles)
	assert.True(t, res.Incomplete)
	assert.Equal(t, map[string]int{"pulled-agent:new-kind": 2, "pulled-agent:other": 1}, res.UnknownRecords)
	assert.NotEmpty(t, f.pulledCursors()["child"].ImportedAt)
}

// A session host that takes the connection and never answers is one that does
// not say what runs: the scan goes on without it.
func TestScan_PulledSilentSessionHost(t *testing.T) {
	f := newFixture(t)
	asked := f.pulled(nil)
	f.pulledRow("s1", "working")
	f.pulledRow("s2", "waiting")

	dir, err := os.MkdirTemp("/tmp", "wt-host") // a socket's path is at most 104 bytes
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "s.sock")
	t.Setenv(sessionhost.SocketEnv, socket)
	l, err := net.Listen("unix", socket)
	require.NoError(t, err)
	accepted := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		var held []net.Conn
		for {
			c, err := l.Accept()
			if err != nil {
				for _, c := range held {
					_ = c.Close()
				}
				return
			}
			if held = append(held, c); len(held) == 1 {
				close(accepted)
			}
		}
	}()
	t.Cleanup(func() { _ = l.Close(); <-done })

	old := boundLiveRows
	t.Cleanup(func() { boundLiveRows = old })
	boundLiveRows = func(ctx context.Context) (context.Context, context.CancelFunc) {
		ctx, cancel := old(ctx)
		until, ok := ctx.Deadline()
		assert.True(t, ok)
		assert.LessOrEqual(t, time.Until(until), liveRowsTimeout)
		go func() { <-accepted; cancel() }() // the timeout, without the wait
		return ctx, cancel
	}
	res := f.pull(t.Context(), func(o *Options) { o.LiveRows = sessionhost.LiveRows(filepath.Join(dir, "watchtower.db")) })
	assert.Equal(t, []string{"s2"}, *asked, "s1 may still run")
	assert.Equal(t, 1, res.FailedFiles)
	assert.ErrorIs(t, res.FirstFailure, errLiveRows)
	assert.False(t, res.Incomplete)
}

// A daemon that quits between two slices leaves the stored one, with its
// cursor.
func TestScan_PulledStoppedBetweenSlices(t *testing.T) {
	f := newFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	read := false
	f.pulled(func(r ImportRequest) (*ImportResult, error) {
		read = true
		assert.Equal(t, batchRows, r.MaxRows)
		first, last := pulledTurn(r), pulledTurn(r)
		first.Next.LastMessageID, first.Next.IdleAt = "m0", ""
		last.Batch.Events[0].Key = "owner_turn:last"
		return &ImportResult{Conversations: []ImportedConversation{first, last}}, nil
	})
	f.pulledRow("s1", "waiting")
	res, _ := Scan(ctx, f.d, f.al, f.wb, Options{ClaudeDir: f.claude, CodexHome: f.codex, Now: func() time.Time {
		if read {
			cancel() // the first slice asks for its time
		}
		return time.Now()
	}})
	require.NotNil(t, res)
	assert.True(t, res.Incomplete)
	assert.Zero(t, res.FailedFiles)
	assert.Equal(t, 1, res.EventsWritten)
	assert.Equal(t, "m0", f.pulledCursors()["s1"].LastMessageID)
	assert.Empty(t, f.pulledCursors()["s1"].IdleAt)
}

// A conversation of two rows counts once, one stored for another folder or
// not at all does not count.
func TestScan_PulledSessionsCounted(t *testing.T) {
	f := newFixture(t)
	f.pulled(func(r ImportRequest) (*ImportResult, error) {
		if r.SessionID == "s3" {
			return nil, ErrNoSuchSession
		}
		return nil, nil
	})
	for _, s := range []string{"s1", "s1", "s2", "s3"} {
		f.pulledRow(s, "waiting")
	}
	f.pull(t.Context(), nil)
	_, err := f.al.Exec(`UPDATE agent_log_sessions SET folder_path = '/elsewhere' WHERE session_uuid = 's2'`)
	require.NoError(t, err)
	assert.Equal(t, 1, f.pull(t.Context(), nil).Sessions)
}
