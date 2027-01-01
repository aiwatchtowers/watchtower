package chatstore

import (
	"context"
	"database/sql"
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

// TestEmbeddedTurn_CheckinKeyedOnce: a keyed check-in (the daemon's
// `--turn-origin watchman` compose, #3048 §6) records its turn key with its
// access under the trigger at the slot's first run, so its session tools act
// with the Mac's grants; a rerun of the slot, which reuses the turn id, renews
// that key and records no second one.
func TestEmbeddedTurn_CheckinKeyedOnce(t *testing.T) {
	ctx := context.Background()
	d, _, _ := newStore(t)
	conv, _ := goalChatWithFile(t, d)
	s := New(d, db.ChatLeaseDesktop, "", WithCheckin(db.CheckinTriggerKey(7, checkinSlot)))
	access := db.OrchestratorTurnAccess{Origin: "watchman"}
	run, err := s.BeginOrchestratorTurn(ctx, conv, nil, "c1", "claude", access)
	require.NoError(t, err)
	rec, found, err := db.OrchestratorTurn(d, conv, "c1")
	require.NoError(t, err)
	require.True(t, found, "the check-in records its key")
	assert.Equal(t, run.OwnerID, rec.OwnerMessageID, "keyed under the trigger")
	assert.Equal(t, "watchman", rec.Access.Origin)
	require.NoError(t, run.Finalize("error", &Failure{Code: "internal", Message: "boom"}))

	again, err := s.BeginOrchestratorTurn(ctx, conv, nil, "c1", "claude", access)
	require.NoError(t, err, "the rerun renews the first run's key")
	require.NoError(t, again.Finalize("complete", nil))
	var keys int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM orchestrator_turns WHERE conversation_id = ?`, conv).Scan(&keys))
	assert.Equal(t, 1, keys)
}

// TestEmbeddedTurn_CheckinRerunRenewsItsKey: a rerun of the slot reads the
// owner's lines anew, so its key holds its own time and unread sessions, still
// under the trigger; another turn's key stays.
func TestEmbeddedTurn_CheckinRerunRenewsItsKey(t *testing.T) {
	ctx := context.Background()
	d, _, _ := newStore(t)
	conv, _ := goalChatWithFile(t, d)
	first := time.Date(2027, 1, 1, 9, 0, 0, 0, time.UTC)
	run := func(at time.Time, unread string) {
		t.Helper()
		s := New(d, db.ChatLeaseDesktop, "", WithCheckin(db.CheckinTriggerKey(7, checkinSlot)), WithOrchestratorTurnTime(at))
		et, err := s.BeginOrchestratorTurn(ctx, conv, nil, "c1", "claude", db.OrchestratorTurnAccess{Origin: "watchman", Grants: unread})
		require.NoError(t, err)
		require.NoError(t, et.Finalize("error", &Failure{Code: "internal", Message: "boom"}))
	}
	key := func(turn string) (db.OrchestratorTurnRecord, time.Time) {
		t.Helper()
		rec, found, err := db.OrchestratorTurn(d, conv, turn)
		require.NoError(t, err)
		require.True(t, found)
		at, _, err := db.OrchestratorTurnRecordedAt(d, conv, turn)
		require.NoError(t, err)
		return rec, at
	}
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
		return db.InsertOrchestratorTurnTx(tx, "o1", conv, 1, db.OrchestratorTurnAccess{Origin: "mac"}, first)
	}))
	run(first, "owner_lines_unread:7")
	rec, at := key("c1")
	assert.Equal(t, "owner_lines_unread:7", rec.Access.Grants)
	assert.Equal(t, first, at)
	run(first.Add(time.Minute), "")
	again, at := key("c1")
	assert.Equal(t, rec.OwnerMessageID, again.OwnerMessageID)
	assert.Equal(t, db.OrchestratorTurnAccess{Origin: "watchman"}, again.Access)
	assert.Equal(t, first.Add(time.Minute), at)
	other, at := key("o1")
	assert.Equal(t, "mac", other.Access.Origin)
	assert.Equal(t, first, at)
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
	// Another embedded chat takes no check-in (the console that did is
	// gone, #3058).
	_, err = New(d, db.ChatLeaseDesktop, "", WithCheckin(key)).BeginEmbedded(ctx, newEmbeddedConversation(t, d), nil, "c1", "claude")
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
	owner, err := RetryOwner(ctx, d, conv)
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
		{"its partial reply", []pathRow{{id: 6, role: "assistant", status: "partial"}, trig}, true},
		{"a note under its partial reply", []pathRow{{id: 7, role: "assistant", note: true}, {id: 6, role: "assistant", status: "partial"}, trig}, false},
		{"a note under the trigger", []pathRow{{id: 7, role: "assistant", note: true}, trig}, false},
		{"its done reply", []pathRow{{id: 6, role: "assistant", status: "complete"}, trig}, false},
		{"an owner turn after it", []pathRow{{id: 7, role: "user", status: "complete"}, {id: 6, role: "assistant", status: "error"}, trig}, false},
		{"another branch", []pathRow{{id: 3, role: "assistant", status: "error"}, {id: 2, role: "user"}}, false},
		{"an empty chat", nil, false},
	} {
		assert.Equal(t, c.want, checkinAtLeaf(c.rows, trig.id), c.name)
	}
}

func TestCheckinRerunAtLeaf(t *testing.T) {
	trig := pathRow{id: 5, role: "user", note: true, checkin: true}
	for _, c := range []struct {
		name  string
		rows  []pathRow
		reply int64
		want  bool
	}{
		{"the trigger", []pathRow{trig}, 0, true},
		{"its done reply, named", []pathRow{{id: 6, role: "assistant", status: "complete"}, trig}, 6, true},
		{"its failed reply, any", []pathRow{{id: 6, role: "assistant", status: "error"}, trig}, 0, true},
		{"another reply is the leaf", []pathRow{{id: 8, role: "assistant", status: "complete"}, trig}, 6, false},
		{"a note under the trigger", []pathRow{{id: 7, role: "assistant", note: true}, trig}, 0, false},
		{"a note after the reply", []pathRow{{id: 7, role: "assistant", note: true}, {id: 6, role: "assistant", status: "complete"}, trig}, 6, false},
		{"an owner turn after it", []pathRow{{id: 8, role: "assistant"}, {id: 7, role: "user"}, {id: 6, role: "assistant"}, trig}, 6, false},
		{"an empty chat", nil, 0, false},
	} {
		assert.Equal(t, c.want, checkinRerunAtLeaf(c.rows, trig.id, c.reply), c.name)
	}
}

// writeNote adds a Watchman note under the leaf, as a decision line or a
// goal-reached note is written.
func writeNote(t *testing.T, d *db.DB, conv int64, key string) int64 {
	t.Helper()
	tx, err := d.Begin()
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	res, err := tx.Exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id, client_key)
		VALUES (?, 'assistant', 'decided: go on', 100, '', ?)`, conv, key)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	require.NoError(t, db.LinkChatRowTx(tx, conv, id, nil))
	require.NoError(t, tx.Commit())
	return id
}

// TestEmbeddedTurn_CheckinRerunAfterADecisionLine: a Watchman note written
// after a failed check-in reply (a decision line) is a row the rerun would
// hide: the rerun is stale and writes nothing (#3048 §3).
func TestEmbeddedTurn_CheckinRerunAfterADecisionLine(t *testing.T) {
	ctx := context.Background()
	d, _, _ := newStore(t)
	conv, _ := goalChatWithFile(t, d)
	key := db.CheckinTriggerKey(7, checkinSlot)
	s := New(d, db.ChatLeaseDesktop, "", WithCheckin(key))
	run, err := s.BeginEmbedded(ctx, conv, nil, "c1", "claude")
	require.NoError(t, err)
	require.NoError(t, run.Finalize("error", &Failure{Code: "internal", Message: "boom"}))
	note := writeNote(t, d, conv, db.WatchmanChatKeyPrefix+"decision:1")
	require.Equal(t, note, leafIDOf(t, d, conv).Int64)
	before := chatRows(t, d, conv)

	_, err = CheckinTrigger(ctx, d, conv, key, "c1")
	require.ErrorIs(t, err, ErrCheckinStale)
	_, err = s.BeginEmbedded(ctx, conv, nil, "c1", "claude")
	require.ErrorIs(t, err, ErrCheckinStale)
	assert.Equal(t, before, chatRows(t, d, conv), "nothing written")
	assert.Equal(t, note, leafIDOf(t, d, conv).Int64)
}

// TestEmbeddedTurn_OwnerRerunOfAnOldCheckinReplyIsStale: once the chat went
// on past a check-in's reply (an owner exchange, or a note), the owner's
// Regenerate or Retry of that reply is refused (ErrCheckinStale) at the
// start and writes nothing, so it never hides the newer rows (#3048 §3).
func TestEmbeddedTurn_OwnerRerunOfAnOldCheckinReplyIsStale(t *testing.T) {
	ctx := context.Background()
	d, _, _ := newStore(t)
	conv, _ := goalChatWithFile(t, d)
	key := db.CheckinTriggerKey(7, checkinSlot)
	run, err := New(d, db.ChatLeaseDesktop, "", WithCheckin(key)).BeginEmbedded(ctx, conv, nil, "c1", "claude")
	require.NoError(t, err)
	trigger := run.OwnerID
	require.NoError(t, run.Finalize("complete", nil))
	require.NoError(t, CheckinRerunStale(ctx, d, conv, trigger, run.MessageID), "the reply is the leaf")

	text := "and now?"
	owner, err := New(d, db.ChatLeaseDesktop, "").BeginEmbedded(ctx, conv, &text, "o1", "claude")
	require.NoError(t, err)
	require.NoError(t, owner.Finalize("complete", nil))
	assert.ErrorIs(t, CheckinRerunStale(ctx, d, conv, trigger, run.MessageID), ErrCheckinStale)

	// The owner went back to the check-in's branch: the reply is on the
	// branch but not the leaf once a note follows it.
	form := TurnForm{RegenerateOf: run.MessageID}
	from, _, err := FormStart(ctx, d, conv, form, nil, 0)
	require.NoError(t, err, "on the branch: the generic form check lets it go")
	require.Equal(t, trigger, from)
	before, leaf := chatRows(t, d, conv), leafIDOf(t, d, conv).Int64
	_, err = New(d, db.ChatLeaseDesktop, "", WithTurnForm(form, from)).BeginEmbedded(ctx, conv, nil, "g1", "claude")
	require.ErrorIs(t, err, ErrCheckinStale, "the start checks again in its transaction")
	assert.Equal(t, before, chatRows(t, d, conv))
	assert.Equal(t, leaf, leafIDOf(t, d, conv).Int64)

	// A note after a failed check-in reply refuses the owner's Retry of it
	// the same way.
	conv2, _ := goalChatWithFile(t, d)
	key2 := db.CheckinTriggerKey(8, checkinSlot)
	run2, err := New(d, db.ChatLeaseDesktop, "", WithCheckin(key2)).BeginEmbedded(ctx, conv2, nil, "c2", "claude")
	require.NoError(t, err)
	require.NoError(t, run2.Finalize("error", &Failure{Code: "internal", Message: "boom"}))
	writeNote(t, d, conv2, db.WatchmanChatKeyPrefix+"decision:2")
	retryOwner, err := RetryOwner(ctx, d, conv2)
	require.NoError(t, err)
	require.Equal(t, run2.OwnerID, retryOwner, "the Retry reruns the check-in")
	assert.ErrorIs(t, CheckinRerunStale(ctx, d, conv2, retryOwner, run2.MessageID), ErrCheckinStale, "the compose's check")
	before = chatRows(t, d, conv2)
	_, err = New(d, db.ChatLeaseDesktop, "", WithRetryWithoutText()).BeginEmbedded(ctx, conv2, nil, "r1", "claude")
	require.ErrorIs(t, err, ErrCheckinStale)
	assert.Equal(t, before, chatRows(t, d, conv2))
}

// TestEmbeddedTurn_CheckinRetryChecksItsReplyAtStart: an owner's Retry of a
// check-in reply names that reply (WithExpectReply); the start checks it
// in its transaction, so a Retry whose reply another rerun replaced as the
// leaf since its compose is refused (ErrCheckinStale) and writes nothing
// (#3048 §3).
func TestEmbeddedTurn_CheckinRetryChecksItsReplyAtStart(t *testing.T) {
	ctx := context.Background()
	d, _, _ := newStore(t)
	conv, _ := goalChatWithFile(t, d)
	key := db.CheckinTriggerKey(7, checkinSlot)
	run, err := New(d, db.ChatLeaseDesktop, "", WithCheckin(key)).BeginEmbedded(ctx, conv, nil, "c1", "claude")
	require.NoError(t, err)
	require.NoError(t, run.Finalize("error", &Failure{Code: "internal", Message: "boom"}))
	// Another device's Retry landed first: its failed reply is the leaf.
	other, err := New(d, db.ChatLeaseDesktop, "", WithRetryWithoutText(), WithExpectReply(run.MessageID)).
		BeginEmbedded(ctx, conv, nil, "r1", "claude")
	require.NoError(t, err)
	require.NoError(t, other.Finalize("error", &Failure{Code: "internal", Message: "boom"}))
	before, leaf := chatRows(t, d, conv), leafIDOf(t, d, conv).Int64
	require.Equal(t, other.MessageID, leaf)

	_, err = New(d, db.ChatLeaseDesktop, "", WithRetryWithoutText(), WithExpectReply(run.MessageID)).
		BeginEmbedded(ctx, conv, nil, "r2", "claude")
	require.ErrorIs(t, err, ErrCheckinStale)
	assert.Equal(t, before, chatRows(t, d, conv), "nothing written")
	assert.Equal(t, leaf, leafIDOf(t, d, conv).Int64)

	again, err := New(d, db.ChatLeaseDesktop, "", WithRetryWithoutText(), WithExpectReply(other.MessageID)).
		BeginEmbedded(ctx, conv, nil, "r3", "claude")
	require.NoError(t, err, "the leaf's own Retry goes")
	assert.Equal(t, run.OwnerID, parentIDOf(t, d, again.MessageID).Int64)
}

// TestEmbeddedTurn_CheckinRetryRaceWithAnOwnerSend: a check-in Retry's
// compose saw the trigger's reply as the leaf; an ordinary owner send and
// its reply commit before the Retry's start. The start then resolves the
// newest reply's owner to that ordinary message, but the Retry named the
// check-in's reply (WithExpectReply): it is refused (ErrCheckinStale),
// writes nothing and leaves the leaf (#3048 §3).
func TestEmbeddedTurn_CheckinRetryRaceWithAnOwnerSend(t *testing.T) {
	ctx := context.Background()
	d, _, _ := newStore(t)
	conv, _ := goalChatWithFile(t, d)
	key := db.CheckinTriggerKey(7, checkinSlot)
	run, err := New(d, db.ChatLeaseDesktop, "", WithCheckin(key)).BeginEmbedded(ctx, conv, nil, "c1", "claude")
	require.NoError(t, err)
	require.NoError(t, run.Finalize("error", &Failure{Code: "internal", Message: "boom"}))
	require.NoError(t, CheckinRerunStale(ctx, d, conv, run.OwnerID, run.MessageID), "the compose saw the reply as the leaf")

	text := "meanwhile"
	owner, err := New(d, db.ChatLeaseDesktop, "").BeginEmbedded(ctx, conv, &text, "o1", "claude")
	require.NoError(t, err)
	require.NoError(t, owner.Finalize("complete", nil))
	before, leaf := chatRows(t, d, conv), leafIDOf(t, d, conv).Int64

	_, err = New(d, db.ChatLeaseDesktop, "", WithExpectReply(run.MessageID)).BeginEmbedded(ctx, conv, nil, "r1", "claude")
	require.ErrorIs(t, err, ErrCheckinStale)
	assert.Equal(t, before, chatRows(t, d, conv), "nothing written")
	assert.Equal(t, leaf, leafIDOf(t, d, conv).Int64, "the leaf stays the owner's reply")

	// An ordinary Retry naming the ordinary reply still goes.
	again, err := New(d, db.ChatLeaseDesktop, "", WithExpectReply(owner.MessageID)).BeginEmbedded(ctx, conv, nil, "r2", "claude")
	require.NoError(t, err)
	assert.Equal(t, owner.OwnerID, parentIDOf(t, d, again.MessageID).Int64)
}
