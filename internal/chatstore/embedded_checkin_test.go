package chatstore

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

var checkinSlot = time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)

// TestEmbeddedTurn_CheckinWritesKeyedTriggerOnce: a Watchman check-in (#3048
// §3) writes its trigger row once, keyed by the slot, under the leaf; a rerun
// of the slot (the same turn id) adds a new reply under that trigger and never
// a second trigger. Every row it writes is linked.
func TestEmbeddedTurn_CheckinWritesKeyedTriggerOnce(t *testing.T) {
	ctx := context.Background()
	d, _, _ := newStore(t)
	conv, _ := goalChatWithFile(t, d)
	key := db.CheckinTriggerKey(7, checkinSlot)
	owner := "hi"
	first, err := New(d, db.ChatLeaseDesktop, "").BeginEmbedded(ctx, conv, &owner, "o1", "claude")
	require.NoError(t, err)
	require.NoError(t, first.Finalize("complete", nil))

	s := New(d, db.ChatLeaseDesktop, "", WithCheckin(key))
	run, err := s.BeginEmbedded(ctx, conv, nil, "c1", "claude")
	require.NoError(t, err)
	require.NotZero(t, run.OwnerID)
	var text, turn, clientKey string
	require.NoError(t, d.QueryRow(`SELECT text, turn_id, client_key FROM chat_messages WHERE id = ?`, run.OwnerID).Scan(&text, &turn, &clientKey))
	assert.Equal(t, db.CheckinTriggerText, text)
	assert.Equal(t, "c1", turn)
	assert.Equal(t, key, clientKey)
	assert.Equal(t, first.MessageID, parentIDOf(t, d, run.OwnerID).Int64, "the trigger hangs under the leaf")
	assert.Equal(t, run.OwnerID, parentIDOf(t, d, run.MessageID).Int64)
	assert.Equal(t, run.MessageID, leafIDOf(t, d, conv).Int64)
	require.NoError(t, run.Finalize("error", &Failure{Code: "internal", Message: "boom"}))

	trigger, err := CheckinTrigger(ctx, d, conv, key, "c1")
	require.NoError(t, err)
	assert.Equal(t, run.OwnerID, trigger)

	again, err := s.BeginEmbedded(ctx, conv, nil, "c1", "claude")
	require.NoError(t, err)
	assert.Zero(t, again.OwnerID, "a rerun writes no owner row")
	assert.Equal(t, run.OwnerID, parentIDOf(t, d, again.MessageID).Int64, "the rerun's reply hangs under the trigger")
	assert.Equal(t, again.MessageID, leafIDOf(t, d, conv).Int64)
	require.NoError(t, again.Finalize("complete", nil))

	var triggers, unlinked int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM chat_messages WHERE conversation_id = ? AND client_key = ?`, conv, key).Scan(&triggers))
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM chat_messages WHERE conversation_id = ? AND parent_id IS NULL AND id != ?`,
		conv, first.OwnerID).Scan(&unlinked))
	assert.Equal(t, 1, triggers)
	assert.Zero(t, unlinked)

	_, err = CheckinTrigger(ctx, d, conv, key, "c1")
	require.ErrorIs(t, err, ErrCheckinDone)
	_, err = s.BeginEmbedded(ctx, conv, nil, "c1", "claude")
	require.ErrorIs(t, err, ErrCheckinDone, "a slot with its reply takes no turn")
}

// TestEmbeddedTurn_CheckinRefusals: a check-in is a Watchman goal chat's turn
// with no owner text, no files and no form, and its rerun keeps the slot's
// turn id; anything else writes nothing.
func TestEmbeddedTurn_CheckinRefusals(t *testing.T) {
	ctx := context.Background()
	d, _, _ := newStore(t)
	conv, file := goalChatWithFile(t, d)
	key := db.CheckinTriggerKey(7, checkinSlot)
	s := New(d, db.ChatLeaseDesktop, "", WithCheckin(key))
	text := "x"
	_, err := s.BeginEmbedded(ctx, conv, &text, "c1", "claude")
	require.ErrorIs(t, err, ErrInvalid)
	_, err = s.BeginEmbeddedWithFiles(ctx, conv, nil, "c1", "claude", []int64{file})
	require.ErrorIs(t, err, ErrInvalid)
	_, err = New(d, db.ChatLeaseDesktop, "", WithCheckin(key), WithTurnForm(TurnForm{RegenerateOf: 5}, 0)).
		BeginEmbedded(ctx, conv, nil, "c1", "claude")
	require.ErrorIs(t, err, ErrInvalid)
	_, err = New(d, db.ChatLeaseDesktop, "", WithCheckin(key)).BeginOrchestratorTurn(ctx, newConsole(t, d), nil, "c1", "claude",
		consoleAccess, 0, nil)
	require.ErrorIs(t, err, ErrInvalid)
	assert.Zero(t, chatRows(t, d, conv))

	run, err := s.BeginEmbedded(ctx, conv, nil, "c1", "claude")
	require.NoError(t, err)
	require.NoError(t, run.Finalize("error", &Failure{Code: "internal", Message: "boom"}))
	_, err = s.BeginEmbedded(ctx, conv, nil, "c2", "claude")
	require.ErrorIs(t, err, ErrCheckinTurn)
	_, err = CheckinTrigger(ctx, d, conv, key, "c2")
	require.ErrorIs(t, err, ErrCheckinTurn)
	assert.Equal(t, 2, chatRows(t, d, conv))
}

// TestEmbeddedTurn_CheckinTriggerTitlesNothing: the trigger is no owner's
// words, so a later owner message titles an untitled chat.
func TestEmbeddedTurn_CheckinTriggerTitlesNothing(t *testing.T) {
	ctx := context.Background()
	d, _, _ := newStore(t)
	conv, _ := goalChatWithFile(t, d)
	run, err := New(d, db.ChatLeaseDesktop, "", WithCheckin(db.CheckinTriggerKey(7, checkinSlot))).BeginEmbedded(ctx, conv, nil, "c1", "claude")
	require.NoError(t, err)
	run.TitleIfEmpty = true
	require.NoError(t, run.Finalize("complete", nil))
	assert.Empty(t, titleOf(t, d, conv))

	text := "Ship it"
	owner, err := New(d, db.ChatLeaseDesktop, "").BeginEmbedded(ctx, conv, &text, "o1", "claude")
	require.NoError(t, err)
	owner.TitleIfEmpty = true
	require.NoError(t, owner.Finalize("complete", nil))
	assert.Equal(t, "Ship it", titleOf(t, d, conv))
}

func chatRows(t *testing.T, d *db.DB, conv int64) int {
	t.Helper()
	var n int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM chat_messages WHERE conversation_id = ?`, conv).Scan(&n))
	return n
}

// TestEmbeddedTurn_CheckinRerunNeverHidesOwnerTurns: once the owner chatted
// after a failed check-in reply, a rerun of that slot is refused
// (ErrCheckinStale) and writes nothing; the leaf stays the owner's turn.
func TestEmbeddedTurn_CheckinRerunNeverHidesOwnerTurns(t *testing.T) {
	ctx := context.Background()
	d, _, _ := newStore(t)
	conv, _ := goalChatWithFile(t, d)
	key := db.CheckinTriggerKey(7, checkinSlot)
	s := New(d, db.ChatLeaseDesktop, "", WithCheckin(key))
	run, err := s.BeginEmbedded(ctx, conv, nil, "c1", "claude")
	require.NoError(t, err)
	require.NoError(t, run.Finalize("error", &Failure{Code: "internal", Message: "boom"}))
	_, err = CheckinTrigger(ctx, d, conv, key, "c1")
	require.NoError(t, err, "the failed reply is the leaf: the rerun may go")

	text := "what now?"
	owner, err := New(d, db.ChatLeaseDesktop, "").BeginEmbedded(ctx, conv, &text, "o1", "claude")
	require.NoError(t, err)
	before, leaf := chatRows(t, d, conv), leafIDOf(t, d, conv).Int64
	assert.Equal(t, owner.MessageID, leaf)

	_, err = CheckinTrigger(ctx, d, conv, key, "c1")
	require.ErrorIs(t, err, ErrCheckinStale, "even while the owner's reply is still running")
	require.NoError(t, owner.Finalize("complete", nil))
	_, err = CheckinTrigger(ctx, d, conv, key, "c1")
	require.ErrorIs(t, err, ErrCheckinStale)
	_, err = s.BeginEmbedded(ctx, conv, nil, "c1", "claude")
	require.ErrorIs(t, err, ErrCheckinStale)
	assert.Equal(t, before, chatRows(t, d, conv), "nothing written")
	assert.Equal(t, leaf, leafIDOf(t, d, conv).Int64, "the leaf stays the owner's turn")
}

// TestEmbeddedTurn_OwnerRerunsOfACheckinReply: the owner's Regenerate or
// Retry of a check-in's reply reruns that check-in: its owner is the trigger
// (a check-in may be the chat's first turn, so no ErrNotOnBranch), the new
// reply hangs under it, and a Retry with no text is no lost-words refusal. A
// Regenerate's reply (another turn id) does not finish the slot.
func TestEmbeddedTurn_OwnerRerunsOfACheckinReply(t *testing.T) {
	ctx := context.Background()
	d, _, _ := newStore(t)
	conv, _ := goalChatWithFile(t, d)
	key := db.CheckinTriggerKey(7, checkinSlot)
	run, err := New(d, db.ChatLeaseDesktop, "", WithCheckin(key)).BeginEmbedded(ctx, conv, nil, "c1", "claude")
	require.NoError(t, err)
	trigger := run.OwnerID
	require.NoError(t, run.Finalize("error", &Failure{Code: "internal", Message: "boom"}))
	got, err := CheckinKeyOf(ctx, d, conv, trigger)
	require.NoError(t, err)
	assert.Equal(t, key, got)
	got, err = CheckinKeyOf(ctx, d, conv, run.MessageID)
	require.NoError(t, err)
	assert.Empty(t, got, "a reply is no trigger")

	// Retry of the failed check-in reply, with no text.
	owner, err := RetryOwner(ctx, d, conv, 0)
	require.NoError(t, err)
	assert.Equal(t, trigger, owner)
	retry, err := New(d, db.ChatLeaseDesktop, "", WithRetryWithoutText()).BeginEmbedded(ctx, conv, nil, "r1", "claude")
	require.NoError(t, err)
	assert.Zero(t, retry.OwnerID)
	assert.Equal(t, trigger, parentIDOf(t, d, retry.MessageID).Int64)
	require.NoError(t, retry.Finalize("complete", nil))

	// Regenerate of the done reply: on the branch, owner = the trigger.
	form := TurnForm{RegenerateOf: retry.MessageID}
	from, _, err := FormStart(ctx, d, conv, form, nil, 0)
	require.NoError(t, err)
	assert.Equal(t, trigger, from)
	regen, err := New(d, db.ChatLeaseDesktop, "", WithTurnForm(form, from)).BeginEmbedded(ctx, conv, nil, "g1", "claude")
	require.NoError(t, err)
	assert.Equal(t, trigger, parentIDOf(t, d, regen.MessageID).Int64, "a sibling of the regenerated reply")
	require.NoError(t, regen.Finalize("complete", nil))

	// Neither owner rerun has the slot's turn id: the slot is not done,
	// and the chat went on past its trigger.
	_, err = CheckinTrigger(ctx, d, conv, key, "c1")
	require.ErrorIs(t, err, ErrCheckinStale)
	assert.NotErrorIs(t, err, ErrCheckinDone)
}

func TestCheckinAtLeaf(t *testing.T) {
	trig := pathRow{id: 5, role: "user", note: true, checkin: true}
	for _, c := range []struct {
		name string
		rows []pathRow
		want bool
	}{
		{"the trigger", []pathRow{trig}, true},
		{"its failed reply", []pathRow{{id: 6, role: "assistant", status: "error"}, trig}, true},
		{"its partial reply under a note", []pathRow{{id: 7, role: "assistant", note: true}, {id: 6, role: "assistant", status: "partial"}, trig}, true},
		{"its done reply", []pathRow{{id: 6, role: "assistant", status: "complete"}, trig}, false},
		{"an owner turn after it", []pathRow{{id: 7, role: "user", status: "complete"}, {id: 6, role: "assistant", status: "error"}, trig}, false},
		{"another branch", []pathRow{{id: 3, role: "assistant", status: "error"}, {id: 2, role: "user"}}, false},
		{"an empty chat", nil, false},
	} {
		assert.Equal(t, c.want, checkinAtLeaf(c.rows, trig.id), c.name)
	}
}
