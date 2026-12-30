package cmd

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/chat"
	"watchtower/internal/chatstore"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/watchmangoal"
)

// The child of a message the Mac took from a phone: `ai query --persist
// --compose watchman_goal --taken` (spec 2026-12-29-watchman-manager 6.3).

const takenTurnID = "hub-taken"

// newTakenEnv is a handed-over goal chat with one waiting message, "hi".
func newTakenEnv(t *testing.T, provider, model string) *composeEnv {
	t.Helper()
	e, target := newGoalComposeEnv(t)
	e.armGoal(t, target)
	e.take(t, provider, model, time.Now())
	return e
}

func (e *composeEnv) armGoal(t *testing.T, target string) {
	t.Helper()
	_, err := e.d.Exec(`INSERT INTO watchman_arming (scope, ref_id, armed_at, armed_by) VALUES ('target', ?, '2026-12-01T00:00:00Z', 'desktop')`, target)
	require.NoError(t, err)
}

func (e *composeEnv) take(t *testing.T, provider, model string, at time.Time) {
	t.Helper()
	require.NoError(t, db.InsertTakenTurn(t.Context(), e.d, db.TakenTurn{TurnID: takenTurnID, ConversationID: e.conv, Device: "phone",
		Text: "hi", Provider: provider, Model: model, SentAt: at, TakenAt: at}))
}

func (e *composeEnv) waits(t *testing.T) bool {
	t.Helper()
	got, ok, err := db.TakenTurnByID(t.Context(), e.d, e.conv, takenTurnID)
	require.NoError(t, err)
	return ok && got.Error == ""
}

func (e *composeEnv) runTaken(t *testing.T) []chat.Event {
	t.Helper()
	return runQuery(t, query(t, "hi", ptr("hi"), ""), e.goalArgs(takenTurnID, "--taken")...)
}

func (e *composeEnv) pickDropped(t *testing.T, turn string) (dropped bool) {
	t.Helper()
	require.NoError(t, e.d.QueryRow(`SELECT pick_dropped FROM orchestrator_turns WHERE conversation_id = ? AND turn_id = ?`, e.conv, turn).Scan(&dropped))
	return dropped
}

func TestQueryCompose_TakenRowGoesWithTheOwnerRow(t *testing.T) {
	e := newTakenEnv(t, "", "")
	// The message's transaction fails after the owner's row: neither moved.
	_, err := e.d.Exec(`CREATE TRIGGER no_reply BEFORE INSERT ON chat_messages WHEN NEW.role = 'assistant' BEGIN SELECT RAISE(ABORT, 'disk full'); END`)
	require.NoError(t, err)
	refusedBeforeStart(t, e, e.runTaken(t))
	assert.True(t, e.waits(t), "a rolled-back start keeps the message waiting")
	_, err = e.d.Exec(`DROP TRIGGER no_reply`)
	require.NoError(t, err)

	evs := e.runTaken(t)
	started, ok := firstOf(evs, chat.EventStarted)
	require.True(t, ok, "%+v", evs)
	assert.NotZero(t, started.OwnerMessageID)
	assert.False(t, e.waits(t))
	assert.Equal(t, 2, rowCount(t, e.d, e.conv))
	assert.False(t, e.pickDropped(t, takenTurnID))
}

func TestQueryCompose_TakenRowGoneWritesNothing(t *testing.T) {
	e := newTakenEnv(t, "", "")
	_, err := db.FailTakenTurn(t.Context(), e.d, takenTurnID, "taken back")
	require.NoError(t, err)
	assert.Equal(t, chat.ReasonTakenGone, refusedBeforeStart(t, e, e.runTaken(t)).Reason, "a message with an error never runs")
	require.NoError(t, db.DeleteTakenTurn(t.Context(), e.d, takenTurnID))
	assert.Equal(t, chat.ReasonTakenGone, refusedBeforeStart(t, e, e.runTaken(t)).Reason)

	// Taken back while its prompt was prepared.
	e.take(t, "", "", time.Now())
	ev := e.startTakenAfter(t, func() {
		_, err := db.DeleteTakenTurnOfSender(t.Context(), e.d, e.conv, takenTurnID, "phone")
		require.NoError(t, err)
	})
	assert.Equal(t, chat.ReasonTakenGone, ev.Reason)
	assert.Zero(t, rowCount(t, e.d, e.conv))
}

// startTakenAfter composes the message's turn in this process, runs fn, and
// writes the turn; the refusal it got.
func (e *composeEnv) startTakenAfter(t *testing.T, fn func()) chat.Event {
	t.Helper()
	cfg := e.takenGlobals(t)
	turn, err := beginCompose(t.Context(), cfg, e.dbPath, "hi")
	require.NoError(t, err)
	defer turn.release()
	fn()
	q, err := beginQueryPersist(t.Context(), cfg, e.dbPath, io.Discard)
	require.Nil(t, q)
	var refusal *composeRefusal
	require.ErrorAs(t, composeNotFound(err), &refusal, "%v", err)
	return refusal.event
}

func (e *composeEnv) takenGlobals(t *testing.T) *config.Config {
	t.Helper()
	composeGlobals(t, e.conv, takenTurnID, ptr("hi"))
	provider, model := flagProvider, aiFlagModel
	t.Cleanup(func() {
		aiFlagTaken, composedPickDropped, orchestratorTurnClock = false, false, time.Time{}
		flagProvider, aiFlagModel, composedAnchor = provider, model, db.ChatAnchor{}
	})
	aiFlagCompose, aiFlagTaken = db.WatchmanGoalContextType, true
	flagProvider, aiFlagModel = "", ""
	return &config.Config{AI: config.AIConfig{Provider: "claude"}}
}

func TestQueryCompose_TakenBackBeforeTheOwnerRowWritesNothing(t *testing.T) {
	e := newTakenEnv(t, "", "")
	ev := e.startTakenAfter(t, func() {
		_, err := e.d.Exec(`DELETE FROM watchman_arming`)
		require.NoError(t, err)
	})
	assert.Equal(t, chat.ReasonHandOverEnded, ev.Reason)
	assert.Zero(t, rowCount(t, e.d, e.conv))
	assert.True(t, e.waits(t), "the drain returns it")

	// A hand-over that cannot be read runs nothing either.
	_, err := e.d.Exec(`ALTER TABLE watchman_arming RENAME TO watchman_arming_away`)
	require.NoError(t, err)
	_, err = e.d.Exec(`CREATE VIEW watchman_arming AS SELECT scope, ref_id, armed_at, armed_by FROM watchman_arming_away`)
	require.NoError(t, err)
	ev = e.startTakenAfter(t, func() {
		_, err := e.d.Exec(`DROP VIEW watchman_arming`)
		require.NoError(t, err)
	})
	assert.Equal(t, chat.ReasonTakenUnreadable, ev.Reason)
	assert.Zero(t, rowCount(t, e.d, e.conv))
	assert.True(t, e.waits(t))
}

func TestQueryCompose_TakenBackAfterTheOwnerRowRunsOn(t *testing.T) {
	clearAgentMarkers(t)
	e := newComposeEnv(t, true)
	id, err := e.d.CreateTarget(db.Target{Text: "Ship the search", Level: "day", PeriodStart: "2026-12-10", PeriodEnd: "2026-12-10",
		Status: "todo", Priority: "medium", Ownership: "mine", SourceType: "manual"})
	require.NoError(t, err)
	require.NoError(t, e.d.WithTx(func(tx *sql.Tx) (err error) {
		e.conv, err = watchmangoal.ConversationFor(tx, id)
		return err
	}))
	e.armGoal(t, strconv.FormatInt(id, 10))
	e.take(t, "", "", time.Now())
	p := startRawCLI(t, query(t, "hi", ptr("hi"), ""), e.goalArgs(takenTurnID, "--taken")...)
	started := p.untilStarted(t)
	_, err = e.d.Exec(`DELETE FROM watchman_arming`)
	require.NoError(t, err)
	e.releaseStub(t)
	require.NoError(t, p.stdout.Close())
	require.NoError(t, p.wait(), p.stderr.String())
	assert.Equal(t, "complete", replyStatus(t, e.d, started.AssistantMessageID))
}

func TestQueryCompose_TakenTurnRunsOnItsOwnPick(t *testing.T) {
	e := newTakenEnv(t, "claude", "own-model")
	t.Setenv("CODEX_HOME", t.TempDir())
	stubs := t.TempDir()
	e.writeModelConfig(t, modelStub(t, stubs, "claude", stubOK), modelStub(t, stubs, "codex", stubOK), "  provider: codex\n")
	e.setPick(t, "codex", "later-model") // the chat's pick moved while it waited
	evs := e.runTaken(t)
	require.Contains(t, eventTypes(evs), chat.EventStarted, "%+v", evs)
	provider, model := e.replyRan(t)
	assert.Equal(t, [2]string{"claude", "own-model"}, [2]string{provider, model})
	_, ran := pickStubArgv(t, stubs, "codex")
	assert.False(t, ran)
	assert.False(t, e.pickDropped(t, takenTurnID))
}

func TestQueryCompose_TakenPickNotOfferedRunsAuto(t *testing.T) {
	e := newTakenEnv(t, "gone-ai", "some-model")
	stubs := t.TempDir()
	e.writeModelConfig(t, modelStub(t, stubs, "claude", stubOK), modelStub(t, stubs, "codex", stubOK), "  provider: claude\n")
	evs := e.runTaken(t)
	require.Contains(t, eventTypes(evs), chat.EventStarted, "%+v", evs)
	assert.Equal(t, "claude", e.replyProvider(t))
	assert.True(t, e.pickDropped(t, takenTurnID))

	// A turn that did not wait records it too.
	e.setPick(t, "gone-ai", "some-model")
	evs = runQuery(t, query(t, "again", ptr("again"), ""), e.goalArgs("mac-1")...)
	require.Contains(t, eventTypes(evs), chat.EventStarted, "%+v", evs)
	assert.True(t, e.pickDropped(t, "mac-1"))
}

func TestQueryCompose_TakenPickReadFailureWritesNothing(t *testing.T) {
	e := newTakenEnv(t, "claude", "own-model")
	cfg := e.takenGlobals(t)
	readTakenTurn = func(context.Context, db.Querier, int64, string) (db.TakenTurn, bool, error) {
		return db.TakenTurn{}, false, errors.New("database is locked")
	}
	readModelPick = func(context.Context, *db.DB, int64) (chatstore.ModelPick, error) {
		t.Error("a taken message read the chat's pick")
		return chatstore.ModelPick{}, nil
	}
	t.Cleanup(func() { readTakenTurn, readModelPick = db.TakenTurnByID, chatstore.ReadModelPick })
	turn, err := beginCompose(t.Context(), cfg, e.dbPath, "hi")
	require.Nil(t, turn)
	var refusal *composeRefusal
	require.ErrorAs(t, err, &refusal)
	assert.Equal(t, chat.ReasonTakenUnreadable, refusal.event.Reason)
	assert.NotContains(t, refusal.event.Message, "locked")
	assert.Zero(t, rowCount(t, e.d, e.conv))
	assert.True(t, e.waits(t))
}

func TestQueryCompose_CheckinYieldsToATakenMessage(t *testing.T) {
	e, _ := newCheckinEnv(t)
	e.take(t, "", "", time.Now())
	ev := refusedBeforeStart(t, e, runQuery(t, query(t, "", nil, ""), e.checkinArgs("checkin-1")...))
	assert.Equal(t, chat.ReasonConversationBusy, ev.Reason)
	assert.True(t, ev.Retryable)
	// One that came back to its phone holds nothing up.
	_, err := db.FailTakenTurn(t.Context(), e.d, takenTurnID, "taken back")
	require.NoError(t, err)
	evs := runQuery(t, query(t, "", nil, ""), e.checkinArgs("checkin-1")...)
	require.Contains(t, eventTypes(evs), chat.EventStarted, "%+v", evs)
}

func TestQueryCompose_CheckinIgnoresAnOldTakenMessage(t *testing.T) {
	e, _ := newCheckinEnv(t)
	e.take(t, "", "", time.Now().Add(-31*time.Minute))
	evs := runQuery(t, query(t, "", nil, ""), e.checkinArgs("checkin-1")...)
	require.Contains(t, eventTypes(evs), chat.EventStarted, "%+v", evs)
}

func TestQueryCompose_TakenFlagRefusals(t *testing.T) {
	e := newTakenEnv(t, "", "")
	for _, extra := range [][]string{{"--edit", "3"}, {"--regenerate", "3"}, {"--expect-reply", "3"}} {
		ev := refusedBeforeStart(t, e, runQuery(t, query(t, "hi", ptr("hi"), ""), e.goalArgs(takenTurnID, append(extra, "--taken")...)...))
		assert.Contains(t, ev.Message, "--taken")
	}
	assert.True(t, e.waits(t))
}
