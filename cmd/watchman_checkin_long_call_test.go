package cmd

import (
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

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

	_, err = f.d.ExpireAgentActionKeepingRule(card, []string{"pending"}, watchmangoal.CallEnded(checkinRunNow))
	require.NoError(t, err)
	assert.Equal(t, first, f.digest(t), "the card is closed")

	f.setState(t, "waiting")
	idle := f.digest(t)
	at := checkinRunNow
	require.NoError(t, f.d.UpsertWatchmanStall(db.WatchmanStallRow{SessionID: f.session, StoppedAt: at, ParkedAt: &at}))
	assert.NotEqual(t, idle, f.digest(t), "a parked stall is an event")
}
