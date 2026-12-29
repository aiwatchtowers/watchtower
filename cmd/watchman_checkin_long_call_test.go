package cmd

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentlog"
	"watchtower/internal/daemon"
	"watchtower/internal/db"
	"watchtower/internal/watchmangoal"
)

// TestCheckinDigest_MinutesDoNotWakeTheModel: a session in the same call half
// an hour later is no event: the digest is equal and the slot spawns nothing.
func TestCheckinDigest_MinutesDoNotWakeTheModel(t *testing.T) {
	f := newDigestFixture(t)
	f.setState(t, "working")
	f.reported(t)
	first := f.digestAt(t, checkinRunNow)
	assert.Equal(t, first, f.digestAt(t, checkinRunNow.Add(30*time.Minute)))
	res, calls := f.slot(t)
	assert.Equal(t, daemon.CheckinQuiet, res.Outcome)
	assert.Zero(t, calls)
}

// TestCheckinDigest_EndOfAParkedSessionsCall: a parked session's open call
// hides its stall from the digest as from the turn, and its end is an event
// with no row written. Only a live run's call does, and a host that does not
// answer gives no digest.
func TestCheckinDigest_EndOfAParkedSessionsCall(t *testing.T) {
	f := newDigestFixture(t)
	claude := t.TempDir()
	prev := agentsClaudeDir
	agentsClaudeDir = func() string { return claude }
	t.Cleanup(func() { agentsClaudeDir = prev })
	folder, err := filepath.EvalSymlinks(f.repo)
	require.NoError(t, err)
	_, err = f.d.Exec(`UPDATE terminal_sessions SET agent_state = 'waiting', folder_path = ?, agent_session_id = 'conv-1' WHERE id = ?`, folder, f.session)
	require.NoError(t, err)
	at := checkinRunNow
	idle := f.digest(t)
	require.NoError(t, f.d.UpsertWatchmanStall(db.WatchmanStallRow{SessionID: f.session, StoppedAt: at, ParkedAt: &at}))
	stalled := f.digest(t)
	require.NotEqual(t, idle, stalled)

	fx := sessionFeedFx{dir: filepath.Join(claude, "projects", agentlog.Slug(folder))}
	require.NoError(t, os.MkdirAll(fx.dir, 0o755))
	started := time.Date(2026, 10, 1, 10, 0, 9, 0, time.UTC) // feedToolUse's
	run := started.Add(-time.Minute)
	digest := func() string {
		t.Helper()
		h := f.digestHost()
		h.starts = func(context.Context) (map[int64]time.Time, error) { return map[int64]time.Time{f.session: run}, nil }
		got, err := checkinDigest(context.Background(), f.d, h, f.goal, checkinRunNow)
		require.NoError(t, err)
		return got
	}
	fx.transcript(t, "conv-1", feedUser("u1", "go"), feedToolUse("a2", "toolu_b", "Bash", map[string]any{"command": "make lint"}))
	assert.Equal(t, idle, digest(), "at work")
	run = started.Add(time.Minute)
	assert.Equal(t, stalled, digest(), "a dead run's call")
	run = started.Add(-time.Minute)
	fx.transcript(t, "conv-1", feedUser("u1", "go"))
	assert.Equal(t, stalled, digest(), "the call ended")

	h := f.digestHost()
	h.starts = func(context.Context) (map[int64]time.Time, error) { return nil, errors.New("host down") }
	_, err = checkinDigest(context.Background(), f.d, h, f.goal, checkinRunNow)
	require.ErrorContains(t, err, "host down")
}

// TestCheckinDigest_LongCallDoesNotWakeTheModel: the card about a long call is
// Go's own question; filed or closed, it wakes no model. A parked stall does.
func TestCheckinDigest_LongCallDoesNotWakeTheModel(t *testing.T) {
	f := newDigestFixture(t)
	f.setState(t, "working")
	f.reported(t)
	first := f.digest(t)
	conv, ok := f.goalChat(t)
	require.True(t, ok)

	started := checkinRunNow.Add(-130 * time.Minute)
	card, err := f.d.InsertAgentAction(db.AgentAction{Tool: "restart_session", Surface: watchmangoal.ChatSurface,
		ArgsJSON:       `{"session_id": 1, "reason": "Restart?", "` + db.WatchmanLongCallArg + `": "` + db.WatchmanLongCallTime(started) + `"}`,
		ConversationID: conv, TurnID: "long-call:1", Status: "pending"},
		func(tx *sql.Tx, _ int64) error {
			_, err := db.PutWatchmanLongCallTx(tx, f.session, started, checkinRunNow)
			return err
		})
	require.NoError(t, err)
	assert.Equal(t, first, f.digest(t), "the card is filed")
	res, calls := f.slot(t)
	assert.Equal(t, daemon.CheckinQuiet, res.Outcome)
	assert.Zero(t, calls)

	ok, err = f.d.SettleAgentAction(card, []string{"pending"}, watchmangoal.CallEnded(checkinRunNow))
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, first, f.digest(t), "the card is closed")

	f.setState(t, "waiting")
	idle := f.digest(t)
	at := checkinRunNow
	require.NoError(t, f.d.UpsertWatchmanStall(db.WatchmanStallRow{SessionID: f.session, StoppedAt: at, ParkedAt: &at}))
	assert.NotEqual(t, idle, f.digest(t), "a parked stall is an event")
}
