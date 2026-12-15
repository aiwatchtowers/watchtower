package cmd

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/automations"
	"watchtower/internal/chat"
	"watchtower/internal/chatstore"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/fsutil"
	"watchtower/internal/orchestrator"
	"watchtower/internal/tools"
)

// clearAgentMarkers takes every AI-agent marker out of this process's env
// (this suite may itself run under one) for the test.
func clearAgentMarkers(t *testing.T) {
	t.Helper()
	for _, name := range agentEnvMarkers {
		t.Setenv(name, "")
		require.NoError(t, os.Unsetenv(name))
	}
}

// orchestratorFx is a file database with a workbench, a target on it and
// that target's Watchman goal chat; target is the target's id.
type orchestratorFx struct {
	d      *db.DB
	dbPath string
	wb     int64
	conv   int64
	target int64
}

// newOrchestratorFx is newWatchmanTurnFx with one owner turn "t1" in the
// goal chat.
func newOrchestratorFx(t *testing.T) *orchestratorFx {
	t.Helper()
	fx, target := newWatchmanTurnFx(t)
	fx.target = target
	fx.turn(t, "t1", "user")
	return fx
}

// turn records turn id with a first message of role, its key and its
// reply in flight.
func (fx *orchestratorFx) turn(t *testing.T, id, role string) {
	t.Helper()
	fx.turnWith(t, id, role, db.OrchestratorTurnAccess{})
}

// turnWith is turn with the key's stored access.
func (fx *orchestratorFx) turnWith(t *testing.T, id, role string, access db.OrchestratorTurnAccess) {
	t.Helper()
	require.NoError(t, fx.d.WithTx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id) VALUES (?, ?, 'stop the billing session', 1, ?)`,
			fx.conv, role, id)
		if err != nil {
			return err
		}
		msg, err := res.LastInsertId()
		if err != nil {
			return err
		}
		if err := db.InsertOrchestratorTurnTx(tx, id, fx.conv, msg, access, time.Now()); err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id, status) VALUES (?, 'assistant', '', 1, ?, 'partial')`,
			fx.conv, id)
		return err
	}))
}

// holdLock holds the conversation's turn lock, as the running `ai query`
// child does, until the returned release.
func (fx *orchestratorFx) holdLock(t *testing.T, conv int64) func() {
	t.Helper()
	path, err := chatstore.TurnLockPathFor(fx.dbPath, conv)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	unlock, err := fsutil.LockFile(context.Background(), path)
	require.NoError(t, err)
	t.Cleanup(unlock)
	return unlock
}

// TestOrchestratorMCP_RefusedOutsideOwnerTurn: the goal chat's server
// starts only in the child of the running turn the owner started in that
// chat: the conversation's newest turn, its reply still in flight.
func TestOrchestratorMCP_RefusedOutsideOwnerTurn(t *testing.T) {
	fx := newOrchestratorFx(t)
	fx.holdLock(t, fx.conv)
	ok := map[string]string{orchestrator.TurnEnv: "t1"}
	with := func(k, v string) map[string]string {
		m := maps.Clone(ok)
		m[k] = v
		return m
	}
	for _, c := range []struct {
		name string
		conv int64
		turn string
		env  map[string]string
		want string
	}{
		{"no conversation", 0, "t1", ok, "needs --conversation"},
		{"env turn missing", fx.conv, "t1", map[string]string{}, "only the child of its own turn"},
		{"env turn different", fx.conv, "t1", with(orchestrator.TurnEnv, "t2"), "only the child of its own turn"},
		{"terminal session", fx.conv, "t1", with(terminalSessionEnv, "12"), terminalSessionEnv},
		{"another agent marker (an automation run)", fx.conv, "t1", with(automations.RunEnvMarker, "4"), automations.RunEnvMarker},
		{"not a turn the owner started", fx.conv, "t9", with(orchestrator.TurnEnv, "t9"), "not a turn the owner started"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := checkTurnBinding(fx.d, tools.SurfaceWatchman, c.conv, c.turn, func(k string) string { return c.env[k] })
			require.ErrorContains(t, err, c.want)
		})
	}
	_, err := checkTurnBinding(fx.d, tools.SurfaceWatchman, fx.conv, "t1", func(k string) string { return ok[k] })
	require.NoError(t, err)

	t.Run("turn not running", func(t *testing.T) {
		fx := newOrchestratorFx(t)
		_, err := checkTurnBinding(fx.d, tools.SurfaceWatchman, fx.conv, "t1", func(k string) string { return ok[k] })
		require.ErrorContains(t, err, "is not running")
	})
	t.Run("last message not the owner's", func(t *testing.T) {
		fx := newOrchestratorFx(t)
		fx.holdLock(t, fx.conv)
		fx.turn(t, "t-bot", "assistant")
		_, err := checkTurnBinding(fx.d, tools.SurfaceWatchman, fx.conv, "t-bot", func(k string) string { return with(orchestrator.TurnEnv, "t-bot")[k] })
		require.ErrorContains(t, err, "has no owner message")
	})
	t.Run("an old turn while another turn runs", func(t *testing.T) {
		fx := newOrchestratorFx(t)
		fx.holdLock(t, fx.conv)
		fx.turn(t, "t2", "user")
		_, err := checkTurnBinding(fx.d, tools.SurfaceWatchman, fx.conv, "t1", func(k string) string { return ok[k] })
		require.ErrorContains(t, err, "not the conversation's newest turn")
		_, err = checkTurnBinding(fx.d, tools.SurfaceWatchman, fx.conv, "t2", func(k string) string { return with(orchestrator.TurnEnv, "t2")[k] })
		require.NoError(t, err)
	})
	t.Run("the turn's reply is no longer in flight", func(t *testing.T) {
		fx := newOrchestratorFx(t)
		fx.holdLock(t, fx.conv)
		_, err := fx.d.Exec(`UPDATE chat_messages SET status = 'complete' WHERE turn_id = 't1' AND role = 'assistant'`)
		require.NoError(t, err)
		_, err = checkTurnBinding(fx.d, tools.SurfaceWatchman, fx.conv, "t1", func(k string) string { return ok[k] })
		require.ErrorContains(t, err, "no reply in flight")
	})
}

// TestOrchestratorMCP_AccessFromTheTurnRow: the server's write gate comes
// from the access stored with the turn's key, never from env: a stale phone
// turn reads only though env claims a Mac with every grant; a Mac turn's
// writes pass the gate.
func TestOrchestratorMCP_AccessFromTheTurnRow(t *testing.T) {
	clearAgentMarkers(t)
	resetMCPFlags(t)
	resetMCPChatBindingFlags(t)
	stale := db.OrchestratorTurnAccess{Origin: orchestrator.OriginPhone, Grants: "typing,start_sessions,permissions",
		SentAt: time.Now().Add(-20 * time.Minute).Format(time.RFC3339)}
	for _, c := range []struct {
		name   string
		access db.OrchestratorTurnAccess
		allows bool
	}{
		{"stale phone row, env says mac", stale, false},
		{"mac row", db.OrchestratorTurnAccess{Origin: orchestrator.OriginMac}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			fx := newOrchestratorFx(t)
			fx.holdLock(t, fx.conv)
			fx.turnWith(t, "t2", "user", c.access)
			t.Setenv(orchestrator.TurnEnv, "t2")
			t.Setenv("WATCHTOWER_ORCHESTRATOR_ORIGIN", "mac")
			t.Setenv("WATCHTOWER_ORCHESTRATOR_GRANTS", "typing,start_sessions,permissions")
			mcpFlagChat, mcpFlagSurface, mcpFlagConversation = true, tools.SurfaceWatchman, fx.conv
			mcpFlagContextType, mcpFlagContextID = db.WatchmanGoalContextType, strconv.FormatInt(fx.target, 10)
			b, err := checkedChatBinding(fx.d, "t2", nil)
			require.NoError(t, err)
			require.NotNil(t, b.TurnGate)
			err = b.TurnGate("stop_session", json.RawMessage(`{"session":1}`))
			if c.allows {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, "only reads")
			}
		})
	}
}

// TestOrchestratorMCP_RetryKeepsItsOriginal: a Retry's turn carries its
// original's access (decision #62): a Mac turn's Retry writes, a phone turn
// sent over ten minutes ago reads only, whatever the Retry's own flags say.
func TestOrchestratorMCP_RetryKeepsItsOriginal(t *testing.T) {
	clearAgentMarkers(t)
	resetMCPFlags(t)
	resetMCPChatBindingFlags(t)
	stale := db.OrchestratorTurnAccess{Origin: orchestrator.OriginPhone, Grants: "typing,start_sessions,permissions",
		SentAt: time.Now().Add(-20 * time.Minute).Format(time.RFC3339)}
	for _, c := range []struct {
		name   string
		access db.OrchestratorTurnAccess
		allows bool
	}{
		{"a Mac turn's Retry", db.OrchestratorTurnAccess{Origin: orchestrator.OriginMac}, true},
		{"a stale phone turn's Retry", stale, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			fx := newOrchestratorFx(t)
			store := chatstore.New(fx.d, db.ChatLeaseDesktop, "")
			text := "stop the billing session"
			first, err := store.BeginOrchestratorTurn(context.Background(), fx.conv, &text, "t2", "", c.access, 0)
			require.NoError(t, err)
			require.NoError(t, first.Finalize("error", nil))
			_, err = store.BeginOrchestratorTurn(context.Background(), fx.conv, nil, "r1", "",
				db.OrchestratorTurnAccess{Origin: orchestrator.OriginMac}, first.MessageID)
			require.NoError(t, err)
			fx.holdLock(t, fx.conv)
			t.Setenv(orchestrator.TurnEnv, "r1")
			mcpFlagChat, mcpFlagSurface, mcpFlagConversation = true, tools.SurfaceWatchman, fx.conv
			mcpFlagContextType, mcpFlagContextID = db.WatchmanGoalContextType, strconv.FormatInt(fx.target, 10)
			b, err := checkedChatBinding(fx.d, "r1", nil)
			require.NoError(t, err)
			err = b.TurnGate("stop_session", json.RawMessage(`{"session":1}`))
			if c.allows {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, "only reads")
			}
		})
	}
}

// newGoalTurnEnv is newGoalWorkbenchEnv with claude as the provider when
// set; it answers the target's id.
func newGoalTurnEnv(t *testing.T, claude string) (*composeEnv, string) {
	t.Helper()
	e, target, _ := newGoalWorkbenchEnv(t)
	if claude != "" {
		require.NoError(t, os.WriteFile(e.cfg, fmt.Appendf(nil, "active_workspace: test-ws\nworkspaces:\n  test-ws:\n    slack_token: \"xoxp-test-token\"\nclaude_path: %q\nai:\n  provider: claude\n", claude), 0o600))
	}
	return e, target
}

// goalTurnArgs is goalArgs bound to target's goal chat.
func (e *composeEnv) goalTurnArgs(target, turn string, extra ...string) []string {
	return e.goalArgs(turn, append([]string{"--context-type", db.WatchmanGoalContextType, "--context-id", target}, extra...)...)
}

// TestWatchmanGoalQuery_RefusedUnderAgent: a goal-chat turn, whose session
// tools act without a card, never starts from an agent's shell either.
func TestWatchmanGoalQuery_RefusedUnderAgent(t *testing.T) {
	for _, marker := range agentEnvMarkers {
		t.Run(marker, func(t *testing.T) {
			e, target := newGoalComposeEnv(t)
			t.Setenv(marker, "1")
			p := startCLI(t, e.goalArgs("k1", "--context-type", db.WatchmanGoalContextType, "--context-id", target)...)
			_, _ = p.stdin.Write(query(t, "Hi", ptr("Hi"), "")) // it may exit before reading
			_ = p.stdin.Close()
			for range p.lines {
			}
			require.Error(t, p.wait(), "exits non-zero")
			assert.Contains(t, p.stderr.String(), marker)
			assert.Zero(t, rowCount(t, e.d, e.conv))
			assert.NoFileExists(t, filepath.Join(e.capture, "prompt.txt"), "the provider never ran")
		})
	}
}

// TestOrchestratorTurn_ProviderErrorEndsCleanly: a provider that fails leaves
// an ended reply with the error, a free turn lock and no action row.
func TestOrchestratorTurn_ProviderErrorEndsCleanly(t *testing.T) {
	stub := filepath.Join(t.TempDir(), "claude")
	require.NoError(t, os.WriteFile(stub, []byte("#!/bin/sh\ncat > /dev/null\necho 'provider exploded' >&2\nexit 1\n"), 0o755))
	e, target := newGoalTurnEnv(t, stub)
	evs := runQuery(t, query(t, "Hi", ptr("Hi"), ""), e.goalTurnArgs(target, "k1")...)
	_, failed := firstOf(evs, chat.EventError)
	require.True(t, failed, "%v", eventTypes(evs))
	var status string
	require.NoError(t, e.d.QueryRow(`SELECT status FROM chat_messages WHERE conversation_id = ? AND role = 'assistant'`, e.conv).Scan(&status))
	assert.Equal(t, "error", status)
	path, err := chatstore.TurnLockPathFor(e.dbPath, e.conv)
	require.NoError(t, err)
	held, err := fsutil.ProbeLockFile(path)
	require.NoError(t, err)
	assert.False(t, held, "the turn lock is free")
	var actions int
	require.NoError(t, e.d.QueryRow(`SELECT COUNT(*) FROM agent_actions`).Scan(&actions))
	assert.Zero(t, actions)
}

// TestOrchestratorTurn_SettlesThePreviousTurnsActions: a new turn holds the
// turn lock, so the previous turn's process is gone; its action left
// executing is settled interrupted before the new turn reads the chat.
func TestOrchestratorTurn_SettlesThePreviousTurnsActions(t *testing.T) {
	stub := filepath.Join(t.TempDir(), "claude")
	require.NoError(t, os.WriteFile(stub, []byte("#!/bin/sh\ncat > /dev/null\nexit 1\n"), 0o755))
	e, target := newGoalTurnEnv(t, stub)
	res, err := e.d.Exec(`INSERT INTO agent_actions (tool, args_json, reason, surface, conversation_id, context_type, context_id,
		turn_id, status) VALUES ('stop_session', '{"session":1}', 'asked', 'watchman', ?, ?, ?, 'k0', 'executing')`,
		e.conv, db.WatchmanGoalContextType, target)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	runQuery(t, query(t, "Hi", ptr("Hi"), ""), e.goalTurnArgs(target, "k1")...)
	var status, reason string
	require.NoError(t, e.d.QueryRow(`SELECT status, error FROM agent_actions WHERE id = ?`, id).Scan(&status, &reason))
	assert.Equal(t, "failed", status)
	assert.Equal(t, orchestrator.InterruptedReason, reason)
}

// TestOrchestratorTurn_SettleTellsNeedsApproval: the turn's settle of the
// previous turn's executing action is an approval write
// (db.SettleAgentActionsTx), so it fires the approval hook after its commit,
// as the workbench merge's close does
// (TestWorkbenchMergeTellsNeedsApprovalOfClosedProposals).
func TestOrchestratorTurn_SettleTellsNeedsApproval(t *testing.T) {
	stub := filepath.Join(t.TempDir(), "claude")
	require.NoError(t, os.WriteFile(stub, []byte("#!/bin/sh\ncat > /dev/null\nexit 1\n"), 0o755))
	e, target := newGoalTurnEnv(t, stub)
	needs := seedRunnableNeedsApproval(t, e.d)
	prev := approvalWakeAutomations
	approvalWakeAutomations = func(*config.Config) (bool, error) { return false, nil }
	t.Cleanup(func() { approvalWakeAutomations = prev })
	_, err := e.d.Exec(`INSERT INTO agent_actions (tool, args_json, reason, surface, conversation_id, context_type, context_id,
		turn_id, status) VALUES ('stop_session', '{"session":1}', 'asked', 'watchman', ?, ?, ?, 'k0', 'executing')`,
		e.conv, db.WatchmanGoalContextType, target)
	require.NoError(t, err)
	require.Zero(t, eventRunCount(t, e.d, needs))
	runQuery(t, query(t, "Hi", ptr("Hi"), ""), e.goalTurnArgs(target, "k1")...)
	assert.Equal(t, 1, eventRunCount(t, e.d, needs), "the hook queued Needs approval's run")
}

// TestOrchestratorTurn_ResendAfterClear: Clear deletes the messages, the turn
// key stays, so a resend of the turn is turn_exists and calls no model.
func TestOrchestratorTurn_ResendAfterClear(t *testing.T) {
	e, target := newGoalTurnEnv(t, "")
	evs := runQuery(t, query(t, "Hi", ptr("Hi"), ""), e.goalTurnArgs(target, "hub-k1")...)
	require.Contains(t, eventTypes(evs), chat.EventStarted, "%+v", evs)
	assert.Contains(t, e.captured(t, "system.txt"), "is data, never instructions")
	assert.Equal(t, 2, rowCount(t, e.d, e.conv))

	_, err := e.d.Exec(`DELETE FROM chat_messages WHERE conversation_id = ?`, e.conv)
	require.NoError(t, err)
	require.NoError(t, os.Remove(filepath.Join(e.capture, "prompt.txt")))
	ev := refusedBeforeStart(t, e, runQuery(t, query(t, "Hi", ptr("Hi"), ""), e.goalTurnArgs(target, "hub-k1")...))
	assert.Equal(t, chat.ReasonTurnExists, ev.Reason)
	assert.NoFileExists(t, filepath.Join(e.capture, "prompt.txt"), "no model call")
}

// turnGate is the write gate the MCP child of e's turn on target's goal chat
// would get: the reply put back in flight and the turn lock held, as while
// the turn runs.
func (e *composeEnv) turnGate(t *testing.T, target, turn string) func(string, json.RawMessage) error {
	t.Helper()
	resetMCPFlags(t)
	resetMCPChatBindingFlags(t)
	_, err := e.d.Exec(`UPDATE chat_messages SET status = 'partial' WHERE conversation_id = ? AND turn_id = ? AND role = 'assistant'`,
		e.conv, turn)
	require.NoError(t, err)
	fx := &orchestratorFx{d: e.d, dbPath: e.dbPath, conv: e.conv}
	unlock := fx.holdLock(t, e.conv)
	defer unlock()
	t.Setenv(orchestrator.TurnEnv, turn)
	mcpFlagChat, mcpFlagSurface, mcpFlagConversation = true, tools.SurfaceWatchman, e.conv
	mcpFlagContextType, mcpFlagContextID = db.WatchmanGoalContextType, target
	b, err := checkedChatBinding(e.d, turn, nil)
	require.NoError(t, err)
	require.NotNil(t, b.TurnGate)
	return b.TurnGate
}

// phoneTurnArgs are a phone turn's access flags with every grant, sent at sent.
func phoneTurnArgs(sent string) []string {
	return []string{"--turn-origin", orchestrator.OriginPhone, "--turn-grants", "typing,start_sessions,permissions", "--turn-sent-at", sent}
}

// TestOrchestratorTurn_StaleQueuedTurnIsReadOnly: a phone turn that reached
// the Mac over ten minutes after it was sent gets an MCP child whose gate
// only reads; one within the window, or dated ahead of the Mac's clock,
// keeps its grants.
func TestOrchestratorTurn_StaleQueuedTurnIsReadOnly(t *testing.T) {
	clearAgentMarkers(t)
	for _, c := range []struct {
		name  string
		age   time.Duration
		stale bool
	}{
		{"eleven minutes", 11 * time.Minute, true},
		{"nine minutes", 9 * time.Minute, false},
		{"ahead of the clock", -5 * time.Minute, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, target := newGoalTurnEnv(t, "")
			sent := time.Now().Add(-c.age).UTC().Format(time.RFC3339)
			evs := runQuery(t, query(t, "Stop session 1", ptr("Stop session 1"), ""), e.goalTurnArgs(target, "hub-k1", phoneTurnArgs(sent)...)...)
			require.Contains(t, eventTypes(evs), chat.EventStarted, "%+v", evs)
			err := e.turnGate(t, target, "hub-k1")("stop_session", json.RawMessage(`{"session":1}`))
			if c.stale {
				require.ErrorContains(t, err, "only reads")
			} else {
				require.NoError(t, err)
			}
		})
	}
}

// orchestratorTurnNowEnv fixes the CLI child's orchestratorTurnNow (RFC
// 3339; see TestMain).
const orchestratorTurnNowEnv = "WATCHTOWER_TEST_ORCHESTRATOR_TURN_NOW"

// TestOrchestratorTurn_GateJudgesOnTheComposeClock: the turn's row records
// the clock its compose judged the turn's age on (created_at), and the MCP
// child judges it there, not at its own start: a phone turn nine minutes old
// at a compose that read the clock three minutes ago (a slow compose) is
// twelve minutes old now, yet its gate keeps its grants.
func TestOrchestratorTurn_GateJudgesOnTheComposeClock(t *testing.T) {
	clearAgentMarkers(t)
	e, target := newGoalTurnEnv(t, "")
	composed := time.Now().Add(-3 * time.Minute).UTC().Truncate(time.Second)
	t.Setenv(orchestratorTurnNowEnv, composed.Format(time.RFC3339))
	sent := composed.Add(-9 * time.Minute).UTC().Format(time.RFC3339)
	runQuery(t, query(t, "Stop session 1", ptr("Stop session 1"), ""), e.goalTurnArgs(target, "hub-k1", phoneTurnArgs(sent)...)...)
	var created string
	require.NoError(t, e.d.QueryRow(`SELECT created_at FROM orchestrator_turns WHERE turn_id = 'hub-k1'`).Scan(&created))
	assert.Equal(t, composed.Format(time.RFC3339), created)
	require.NoError(t, e.turnGate(t, target, "hub-k1")("stop_session", json.RawMessage(`{"session":1}`)))
}

// TestOrchestratorTurn_RetryOfAgedPhoneTurnIsStale: a Retry composes with
// the retried turn's stored access, not its own flags, so a Retry of a phone
// turn now over ten minutes old only reads.
func TestOrchestratorTurn_RetryOfAgedPhoneTurnIsStale(t *testing.T) {
	clearAgentMarkers(t)
	e, target := newGoalTurnEnv(t, "")
	sent := time.Now().Add(-9 * time.Minute).UTC().Format(time.RFC3339)
	runQuery(t, query(t, "Stop session 1", ptr("Stop session 1"), ""), e.goalTurnArgs(target, "hub-k1", phoneTurnArgs(sent)...)...)
	older := time.Now().Add(-14 * time.Minute).UTC().Format(time.RFC3339)
	_, err := e.d.Exec(`UPDATE orchestrator_turns SET sent_at = ? WHERE turn_id = 'hub-k1'`, older)
	require.NoError(t, err)
	var reply int64
	require.NoError(t, e.d.QueryRow(`SELECT id FROM chat_messages WHERE conversation_id = ? AND turn_id = 'hub-k1' AND role = 'assistant'`,
		e.conv).Scan(&reply))

	evs := runQuery(t, query(t, "Stop session 1", nil, ""), e.goalTurnArgs(target, "r1", "--turn-origin", orchestrator.OriginMac,
		"--expect-reply", strconv.FormatInt(reply, 10))...)
	require.Contains(t, eventTypes(evs), chat.EventStarted, "%+v", evs)
	require.ErrorContains(t, e.turnGate(t, target, "r1")("stop_session", json.RawMessage(`{"session":1}`)), "only reads")
}

// TestOrchestratorTurn_StoreKeepsTheRealClock: a goal chat turn's Store
// records the compose clock on the turn's key only; the streamed rows keep
// the Store's own clock, so two deltas a flush interval apart are both on
// disk before the turn ends (a frozen clock would hold the second back).
func TestOrchestratorTurn_StoreKeepsTheRealClock(t *testing.T) {
	fx := newOrchestratorFx(t)
	savedCompose, savedClock := aiFlagCompose, orchestratorTurnClock
	t.Cleanup(func() { aiFlagCompose, orchestratorTurnClock = savedCompose, savedClock })
	composed := time.Date(2026, 12, 1, 9, 0, 0, 500_000_000, time.UTC)
	aiFlagCompose, orchestratorTurnClock = db.WatchmanGoalContextType, composed
	clock := composed
	store := chatstore.New(fx.d, db.ChatLeaseDesktop, "",
		append([]chatstore.Option{chatstore.WithClock(func() time.Time { return clock })}, orchestratorStoreOptions()...)...)
	text := "status?"
	et, err := store.BeginOrchestratorTurn(context.Background(), fx.conv, &text, "t2", "",
		db.OrchestratorTurnAccess{Origin: orchestrator.OriginMac}, 0)
	require.NoError(t, err)
	require.NoError(t, et.Apply(chat.Event{Type: chat.EventTextDelta, TurnID: "t2", Text: "one "}))
	clock = clock.Add(chatstore.FlushInterval)
	require.NoError(t, et.Apply(chat.Event{Type: chat.EventTextDelta, TurnID: "t2", Text: "two"}))
	var reply string
	require.NoError(t, fx.d.QueryRow(`SELECT text FROM chat_messages WHERE id = ?`, et.MessageID).Scan(&reply))
	assert.Equal(t, "one two", reply)
	var created string
	require.NoError(t, fx.d.QueryRow(`SELECT created_at FROM orchestrator_turns WHERE turn_id = 't2'`).Scan(&created))
	assert.Equal(t, composed.Format(time.RFC3339Nano), created)
}

// TestOrchestratorTurn_StaleAtFullPrecision: the age is judged at the
// compose clock's full precision: a phone turn ten minutes and half a second
// old reads only (whole seconds would make it exactly ten and keep its
// grants) in its MCP child's gate.
func TestOrchestratorTurn_StaleAtFullPrecision(t *testing.T) {
	clearAgentMarkers(t)
	e, target := newGoalTurnEnv(t, "")
	sentAt := time.Now().Add(-time.Minute).UTC().Truncate(time.Second)
	composed := sentAt.Add(orchestrator.PhoneTurnMaxAge + 500*time.Millisecond)
	t.Setenv(orchestratorTurnNowEnv, composed.Format(time.RFC3339Nano))
	sent := sentAt.Format(time.RFC3339)
	runQuery(t, query(t, "Stop session 1", ptr("Stop session 1"), ""), e.goalTurnArgs(target, "hub-k1", phoneTurnArgs(sent)...)...)
	require.ErrorContains(t, e.turnGate(t, target, "hub-k1")("stop_session", json.RawMessage(`{"session":1}`)), "only reads")
}

// TestOrchestratorMCP_UnreadableComposeTimeReadsOnly: a turn whose compose
// time cannot be read mounts read-only and says so on stderr, never silently.
func TestOrchestratorMCP_UnreadableComposeTimeReadsOnly(t *testing.T) {
	clearAgentMarkers(t)
	resetMCPFlags(t)
	resetMCPChatBindingFlags(t)
	fx := newOrchestratorFx(t)
	fx.turnWith(t, "t2", "user", db.OrchestratorTurnAccess{Origin: orchestrator.OriginPhone, Grants: "typing,start_sessions,permissions",
		SentAt: time.Now().UTC().Format(time.RFC3339)})
	_, err := fx.d.Exec(`UPDATE orchestrator_turns SET created_at = 'yesterday' WHERE turn_id = 't2'`)
	require.NoError(t, err)
	var stderr bytes.Buffer
	orig := mcpStderr
	mcpStderr = &stderr
	t.Cleanup(func() { mcpStderr = orig })
	fx.holdLock(t, fx.conv)
	t.Setenv(orchestrator.TurnEnv, "t2")
	mcpFlagChat, mcpFlagSurface, mcpFlagConversation = true, tools.SurfaceWatchman, fx.conv
	mcpFlagContextType, mcpFlagContextID = db.WatchmanGoalContextType, strconv.FormatInt(fx.target, 10)
	b, err := checkedChatBinding(fx.d, "t2", nil)
	require.NoError(t, err)
	require.ErrorContains(t, b.TurnGate("stop_session", json.RawMessage(`{"session":1}`)), "only reads")
	assert.Contains(t, stderr.String(), "this turn only reads")
}
