package db

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/providers/caps"
)

// tickLocalOnly answers LeaveOutLocalTurns with *ticked for the test.
func tickLocalOnly(t *testing.T, ticked *bool) {
	t.Helper()
	LeaveOutLocalTurns = func() bool { return *ticked }
	t.Cleanup(func() { LeaveOutLocalTurns = nil })
}

func answeredBy(t *testing.T, d *DB, message int64, provider string) {
	t.Helper()
	_, err := d.Exec(`UPDATE chat_messages SET provider = ? WHERE id = ?`, provider, message)
	require.NoError(t, err)
}

func TestWithoutLocalTurns(t *testing.T) {
	type row struct{ role, provider, text string }
	rows := []row{
		{"user", "", "unanswered"},
		{"user", "", "local question"},
		{"assistant", "ollama", "local answer"},
		{"assistant", "ollama", "second local answer"},
		{"system", "", "Action applied"},
		{"user", "", "cloud question"},
		{"assistant", "claude", "cloud answer"},
		{"assistant", "ollama", "local, to no question of its own"},
		{"user", "", "waiting"},
	}
	var kept []string
	for _, r := range WithoutLocalTurns(rows, func(r row) (string, string) { return r.role, r.provider }) {
		kept = append(kept, r.text)
	}
	assert.Equal(t, []string{"unanswered", "Action applied", "cloud question", "cloud answer", "waiting"}, kept)
}

// NotLocalChatReply says in SQL what LocalChatReply says in Go, for every
// provider and for a message without one.
func TestNotLocalChatReply_AgreesWithGo(t *testing.T) {
	d := openTestDB(t)
	conv := insertChatConversation(t, d, "target", "7")
	for _, provider := range append(caps.IDs(), "") {
		for _, role := range []string{"user", "assistant"} {
			id := insertChatMessage(t, d, conv, role, "text", 1)
			answeredBy(t, d, id, provider)
			var kept bool
			require.NoError(t, d.QueryRow(`SELECT `+NotLocalChatReply+` FROM chat_messages m WHERE m.id = ?`, id).Scan(&kept))
			assert.Equal(t, !LocalChatReply(role, provider), kept, "%s %q", role, provider)
		}
	}
	assert.True(t, LocalChatReply("assistant", "ollama"))
	assert.False(t, LocalChatReply("assistant", "claude"))
}

// TestLocalTurns_StayOutOfCloudReaders: every reader that feeds a cloud model
// leaves out a turn the local model answered, the owner's question included,
// while a source is ticked, and asks anew at every read.
func TestLocalTurns_StayOutOfCloudReaders(t *testing.T) {
	d := openTestDB(t)
	start := time.Now().Add(-time.Hour)
	at := func(minute int) float64 { return float64(start.Add(time.Duration(minute) * time.Minute).Unix()) }

	// A linear chat, as every embedded one is.
	linear := insertChatConversation(t, d, "target", "7")
	insertChatMessage(t, d, linear, "user", "cloud question", at(0))
	answeredBy(t, d, insertChatMessage(t, d, linear, "assistant", "cloud answer", at(1)), "claude")
	insertChatMessage(t, d, linear, "user", "local question", at(2))
	answeredBy(t, d, insertChatMessage(t, d, linear, "assistant", "local answer", at(3)), "ollama")
	// A chat without a local answer.
	other := insertChatConversation(t, d, "target", "8")
	insertChatMessage(t, d, other, "user", "other question", at(4))
	// A question the local model answered first and a cloud model again: only
	// the branch now shown counts.
	branched := insertChatConversation(t, d, "target", "9")
	question := insertBranchMessage(t, d, branched, 0, "user", "asked twice", "t1")
	answeredBy(t, d, insertBranchMessage(t, d, branched, question, "assistant", "left local answer", "t1"), "ollama")
	shown := insertBranchMessage(t, d, branched, question, "assistant", "shown cloud answer", "t2")
	answeredBy(t, d, shown, "claude")
	setActiveLeaf(t, d, branched, shown)

	read := func() (nextStep, miner, memory []string) {
		t.Helper()
		recent, err := d.ListRecentChatTurns("target", "7", 10)
		require.NoError(t, err)
		for _, x := range recent {
			nextStep = append(nextStep, x.Text)
		}
		since, err := d.ListOwnerChatTurnsSince(start.Add(-time.Minute))
		require.NoError(t, err)
		for _, x := range since {
			miner = append(miner, x.Text)
		}
		statements, err := d.ListOwnerChatTurns(0, []string{"target"})
		require.NoError(t, err)
		for _, x := range statements {
			memory = append(memory, x.Text)
		}
		return nextStep, miner, memory
	}

	ticked := false
	tickLocalOnly(t, &ticked)
	allTurns := []string{"cloud question", "cloud answer", "local question", "local answer"}
	allOwner := []string{"cloud question", "local question", "other question", "asked twice"}
	nextStep, miner, memory := read()
	assert.Equal(t, allTurns, nextStep)
	assert.Equal(t, allOwner, miner)
	assert.Equal(t, allOwner, memory)

	ticked = true
	nextStep, miner, memory = read()
	assert.Equal(t, []string{"cloud question", "cloud answer"}, nextStep)
	assert.Equal(t, []string{"cloud question", "other question", "asked twice"}, miner)
	assert.Equal(t, []string{"cloud question", "other question", "asked twice"}, memory)

	// A turn left out takes no place of the limit.
	recent, err := d.ListRecentChatTurns("target", "7", 2)
	require.NoError(t, err)
	require.Len(t, recent, 2)
	assert.Equal(t, "cloud question", recent[0].Text)

	ticked = false
	nextStep, miner, memory = read()
	assert.Equal(t, allTurns, nextStep)
	assert.Equal(t, allOwner, miner)
	assert.Equal(t, allOwner, memory)
}
