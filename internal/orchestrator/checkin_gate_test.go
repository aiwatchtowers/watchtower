package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/askanswer"
	"watchtower/internal/asks"
	"watchtower/internal/db"
	"watchtower/internal/logcanary"
	"watchtower/internal/sessionmsg"
	"watchtower/internal/tools"
	"watchtower/internal/watchman"
	"watchtower/internal/watchmanact"
	"watchtower/internal/watchmangoal"
	"watchtower/internal/workbenchfiles"
	"watchtower/internal/workbenchfolders"
	"watchtower/internal/workbenchgit"
)

const checkinTurn = "c1"

// checkinFx is goalFx with a check-in turn on the goal chat: in is handed to
// Watchman, idle is a running session of the same tree that is not.
type checkinFx struct {
	*goalFx
	idle  int64
	owner CheckinOwner
}

// ownerSilent is a check-in during which the owner wrote nothing.
var ownerSilent = CheckinOwner{Since: time.Unix(1, 0), Wrote: func(context.Context, int64, time.Time) (bool, error) { return false, nil }}

func newCheckinFx(t *testing.T) *checkinFx {
	t.Helper()
	fx := &checkinFx{goalFx: newGoalFx(t), owner: ownerSilent}
	arm(t, fx.d, "session", fx.in)
	fx.idle = newSession(t, fx.d, fx.wb, "billing-docs", fx.goal)
	fx.running(fx.idle, 1)
	exec(t, fx.d, `INSERT INTO orchestrator_turns (turn_id, conversation_id, owner_message_id, created_at, origin) VALUES (?, ?, 0, ?, ?)`,
		checkinTurn, fx.conv, stamp(time.Now()), OriginWatchman)
	for _, tl := range watchmangoal.ChatTools(fx.fake.deps().GoalChatDeps()) {
		require.NoError(t, fx.reg.Register(tl))
	}
	return fx
}

// checkin is the binding cmd gives a check-in's MCP child.
func (fx *checkinFx) checkin() tools.Binding {
	a := ParseAccess(OriginWatchman, "")
	b := fx.goalBinding()
	b.TurnID = checkinTurn
	b.TurnGate = CheckinGate(a, fx.d, fx.conv, checkinTurn, fx.owner)
	b.SessionGate = fx.owner.SessionGate(fx.d)
	b.AdmitTx = CheckinAdmit(fx.conv, checkinTurn)
	b.CardOnly, b.ReadGate = CheckinCardOnly(a), CheckinReadGate(a)
	b.Unattended = true
	b.TurnRunning = func() error { return nil }
	return b
}

// ageStarts puts every start Watchman made outside the 10 minutes in which a
// session or a failed target is not started again.
func (fx *checkinFx) ageStarts() {
	fx.t.Helper()
	exec(fx.t, fx.d, `UPDATE watchman_starts SET started_at = ?`, stamp(time.Now().Add(-time.Hour)))
}

func (fx *checkinFx) propose(ctx context.Context, tool string, args map[string]any) (tools.Receipt, error) {
	args["reason"] = "the check-in found it"
	raw, err := json.Marshal(args)
	if err != nil {
		return tools.Receipt{}, err
	}
	return fx.reg.Propose(ctx, tool, raw, fx.checkin())
}

// nextSlot makes the writes so far an earlier check-in's: the next propose is
// a later slot's.
func (fx *checkinFx) nextSlot() {
	fx.t.Helper()
	exec(fx.t, fx.d, `UPDATE agent_actions SET turn_id = 'earlier' WHERE turn_id = ?`, checkinTurn)
}

// refused asserts the check-in's call is refused with msg in it and leaves no
// row.
func (fx *checkinFx) refused(t *testing.T, tool string, args map[string]any, msg string) {
	t.Helper()
	before := fx.count(`SELECT COUNT(*) FROM agent_actions`)
	_, err := fx.propose(context.Background(), tool, args)
	var verr *tools.ValidationError
	require.ErrorAs(t, err, &verr, tool)
	assert.Contains(t, verr.Msg, msg, tool)
	assert.Equal(t, before, fx.count(`SELECT COUNT(*) FROM agent_actions`), "a refusal writes no row")
}

func (fx *checkinFx) questionAsk(t *testing.T, title, payload string) int64 {
	t.Helper()
	id := newAsk(t, fx.d, fx.wb, fx.in, title, "")
	exec(t, fx.d, `UPDATE owner_asks SET payload = ? WHERE id = ?`, payload, id)
	return id
}

// TestCheckin_ArmedOnly: a check-in acts on a session of the goal's tree only
// when it is handed to Watchman; the owner's own turn acts on any.
func TestCheckin_ArmedOnly(t *testing.T) {
	fx := newCheckinFx(t)
	unarmed := fmt.Sprintf("session #%d is not handed to Watchman; report it", fx.idle)
	idleAsk := newAsk(t, fx.d, fx.wb, fx.idle, "Which?", "pick")
	calls := map[string]map[string]any{
		"message_session":     {"session_id": fx.idle, "text": "run the billing tests"},
		"watchman_agent_line": {"session_id": fx.idle, "text": "run the billing tests"},
		"restart_session":     {"session_id": fx.idle},
		"stop_session":        {"session_id": fx.idle},
		"close_session":       {"session_id": fx.idle},
		"answer_ask":          {"ask_id": idleAsk, "answer": map[string]any{"note": "yes"}},
	}
	for tool, args := range calls {
		fx.refused(t, tool, args, unarmed)
	}
	fx.refused(t, "message_session", map[string]any{"session_id": fx.out, "text": "hello"}, notInTree(fx.out))
	assert.Zero(t, fx.count(`SELECT COUNT(*) FROM session_messages`))
	assert.Empty(t, fx.fake.stops)
	assert.Empty(t, fx.fake.startIns)
	assert.Empty(t, fx.fake.closes)
	assert.Zero(t, fx.fake.answers)

	rc, err := fx.propose(context.Background(), "message_session", map[string]any{"session_id": fx.in, "text": "run the billing tests"})
	appliedOn(t, rc, err, "handed to Watchman")
	rc, err = fx.callGoal(fx.reg, "message_session", map[string]any{"session_id": fx.idle, "text": "hello"})
	appliedOn(t, rc, err, "the owner's turn")
}

// TestCheckin_TakenBackBeforeApply: the owner takes the session back while the
// write waits for its lock: the row fails there, nothing is stopped.
func TestCheckin_TakenBackBeforeApply(t *testing.T) {
	fx := newCheckinFx(t)
	reg := tools.New(fx.d)
	tl := fx.writeTool("stop_session")
	lock := tl.ApplyLock
	tl.ApplyLock = func(ctx context.Context, d *db.DB, row *db.AgentAction) (func(), error) {
		exec(t, fx.d, `DELETE FROM watchman_arming WHERE scope = 'session' AND ref_id = ?`, fx.in)
		return lock(ctx, d, row)
	}
	require.NoError(t, reg.Register(tl))
	rc, err := reg.Propose(context.Background(), "stop_session",
		json.RawMessage(fmt.Sprintf(`{"session_id":%d,"reason":"r"}`, fx.in)), fx.checkin())
	require.NoError(t, err, "handed over when proposed")
	assert.Equal(t, "failed", rc.Status)
	assert.Contains(t, rc.Error, "not handed to Watchman")
	assert.Empty(t, fx.fake.stops)
}

// TestCheckin_EleventhCallRefused: one check-in makes at most ten writes; a
// refused or failed one costs nothing, a waiting card counts, another turn's
// does not.
func TestCheckin_EleventhCallRefused(t *testing.T) {
	fx := newCheckinFx(t)
	now := time.Now()
	for range 8 {
		newAction(t, fx.d, fx.conv, fx.wb, "message_session", checkinTurn, now)
	}
	for _, status := range []string{"pending", "rejected", "failed"} {
		id := newAction(t, fx.d, fx.conv, fx.wb, "stop_session", checkinTurn, now)
		exec(t, fx.d, `UPDATE agent_actions SET status = ? WHERE id = ?`, status, id)
	}
	newAction(t, fx.d, fx.conv, fx.wb, "message_session", "t1", now)

	rc, err := fx.propose(context.Background(), "message_session", map[string]any{"session_id": fx.in, "text": "run the billing tests"})
	appliedOn(t, rc, err, "the tenth")
	fx.refused(t, "message_session", map[string]any{"session_id": fx.in, "text": "and the search tests"}, "budget of this check-in is spent")
	fx.refused(t, "watchman_goal_set", map[string]any{"target_id": fx.goal, "goal": "ship", "criteria": []string{}, "revision": 0},
		"budget of this check-in is spent")
	assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM session_messages`))
}

// TestCheckinLimits_UnreadableRowsRefuse: the turn's rows cannot be read: the
// gate refuses, and so does the insert's own check of a call that passed it.
func TestCheckinLimits_UnreadableRowsRefuse(t *testing.T) {
	const unread = "listing agent actions of turn " + checkinTurn
	fx := newCheckinFx(t)
	exec(t, fx.d, `ALTER TABLE agent_actions RENAME TO agent_actions_gone`)
	args := json.RawMessage(fmt.Sprintf(`{"session_id":%d}`, fx.in))
	require.ErrorContains(t, CheckinGate(ParseAccess(OriginWatchman, ""), fx.d, fx.conv, checkinTurn, ownerSilent)("stop_session", args), unread)
	tx, err := fx.d.Begin()
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	require.ErrorContains(t, CheckinAdmit(fx.conv, checkinTurn)(tx, 1, "stop_session", args), unread)
}

// TestCheckinGate_FailsClosed: a budget that cannot be read refuses.
func TestCheckinGate_FailsClosed(t *testing.T) {
	fx := newCheckinFx(t)
	gate := CheckinGate(ParseAccess(OriginWatchman, ""), fx.d, fx.conv, checkinTurn, ownerSilent)
	require.NoError(t, gate("stop_session", nil))
	require.ErrorIs(t, gate("send_slack_message", nil), ErrCheckinNotAllowed)
	exec(t, fx.d, `ALTER TABLE agent_actions RENAME TO agent_actions_gone`)
	require.Error(t, gate("stop_session", nil))
}

// TestCheckin_BudgetHoldsForParallelCalls: two calls of one turn, each on its
// own connection (a turn may have two MCP children), both read nine writes:
// one is the tenth, the other is refused and leaves no row.
func TestCheckin_BudgetHoldsForParallelCalls(t *testing.T) {
	fx := newCheckinFx(t)
	for range CheckinBudget - 1 {
		newAction(t, fx.d, fx.conv, fx.wb, "message_session", checkinTurn, time.Now())
	}
	d2, err := db.Open(fx.file)
	require.NoError(t, err)
	t.Cleanup(func() { d2.Close() })
	fake2 := &fakeSessions{d: d2, runs: fx.fake.runs, launch: fx.fake.launch, workspace: fx.fake.workspace}
	reg2 := tools.New(d2)
	for _, tl := range append(WriteTools(fake2.deps()), GoalTools(fake2.deps())...) {
		require.NoError(t, reg2.Register(tl))
	}
	// Neither goes on before both have passed the gate's own count.
	var passed sync.WaitGroup
	passed.Add(2)
	call := func(reg *tools.Registry, d *db.DB, text string) (tools.Receipt, error) {
		b := fx.checkin()
		gate := CheckinGate(ParseAccess(OriginWatchman, ""), d, fx.conv, checkinTurn, ownerSilent)
		b.TurnGate = func(tool string, args json.RawMessage) error {
			err := gate(tool, args)
			passed.Done()
			passed.Wait()
			return err
		}
		return reg.Propose(context.Background(), "message_session",
			json.RawMessage(fmt.Sprintf(`{"session_id":%d,"text":%q,"reason":"r"}`, fx.in, text)), b)
	}
	got, errs := make([]tools.Receipt, 2), make([]error, 2)
	var wg sync.WaitGroup
	for i, c := range []struct {
		reg *tools.Registry
		d   *db.DB
	}{{fx.reg, fx.d}, {reg2, d2}} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got[i], errs[i] = call(c.reg, c.d, fmt.Sprintf("line %d", i))
		}()
	}
	wg.Wait()
	won := 0
	if errs[0] != nil {
		won = 1
	}
	appliedOn(t, got[won], errs[won], "the tenth")
	var verr *tools.ValidationError
	require.ErrorAs(t, errs[1-won], &verr, "the eleventh")
	assert.Equal(t, ErrCheckinBudget.Error(), verr.Msg)
	assert.Equal(t, CheckinBudget, fx.count(`SELECT COUNT(*) FROM agent_actions WHERE turn_id = ?`, checkinTurn))
	assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM session_messages`))
}

// slotCall is a call of the check-in slot turn by an MCP child of its own
// (registry reg over d).
func (fx *checkinFx) slotCall(reg *tools.Registry, d *db.DB, turn, tool string, args map[string]any) (tools.Receipt, error) {
	fx.t.Helper()
	args["reason"] = "the check-in found it"
	raw, err := json.Marshal(args)
	require.NoError(fx.t, err)
	b := fx.checkin()
	b.TurnID = turn
	b.TurnGate = CheckinGate(ParseAccess(OriginWatchman, ""), d, fx.conv, turn, ownerSilent)
	b.AdmitTx = CheckinAdmit(fx.conv, turn)
	return reg.Propose(context.Background(), tool, raw, b)
}

// alreadyDone asserts the refusal of a call the check-in has made, with want
// of the first call in it.
func alreadyDone(t *testing.T, err error, want string) {
	t.Helper()
	var verr *tools.ValidationError
	require.ErrorAs(t, err, &verr)
	assert.Contains(t, verr.Msg, "already done in this check-in: ")
	assert.Contains(t, verr.Msg, want)
}

// TestCheckinGate_RerunWithOtherTextActsOnce: the child of a slot is killed
// after its writes; the slot's rerun, a new model run in a new process, words
// them otherwise: each is refused with the stored result, nothing is sent,
// started or posted twice.
func TestCheckinGate_RerunWithOtherTextActsOnce(t *testing.T) {
	const slot = "checkin-5-1700000000"
	fx := newCheckinFx(t)
	arm(t, fx.d, "target", fx.goal)
	child := func() (*tools.Registry, *db.DB) {
		d, err := db.Open(fx.file)
		require.NoError(t, err)
		t.Cleanup(func() { d.Close() })
		deps := (&fakeSessions{d: d, runs: fx.fake.runs, launch: fx.fake.launch, workspace: fx.fake.workspace}).deps()
		start := deps.StartTarget
		deps.StartTarget = func(ctx context.Context, wb, target int64, runs func() error) (int64, error) {
			now := time.Now()
			_, ok, err := d.ClaimWatchmanStart(ctx, db.WatchmanStart{TargetID: target, Cause: "drive", StartedAt: now}, 30, now.Add(-time.Hour))
			require.NoError(t, err)
			require.True(t, ok)
			return start(ctx, wb, target, runs)
		}
		reg := tools.New(d)
		for _, tl := range append(WriteTools(deps), GoalTools(deps)...) {
			require.NoError(t, reg.Register(tl))
		}
		return reg, d
	}
	channel := fmt.Sprintf("target:%d", fx.goal)
	calls := func(text string) map[string]map[string]any {
		return map[string]map[string]any{
			"message_session":       {"session_id": fx.in, "text": text},
			"start_project_session": {"target_id": fx.goal},
			"watchman_channel_post": {"channel": channel, "text": text},
		}
	}

	reg, d := child()
	stored := map[string]string{}
	for tool, args := range calls("run the billing tests") {
		rc, err := fx.slotCall(reg, d, slot, tool, args)
		appliedOn(t, rc, err, tool)
		stored[tool] = fx.action(rc.ActionID).ResultJSON
		require.NotEmpty(t, stored[tool])
	}
	require.NoError(t, d.Close(), "the child is killed before its reply")

	reg, d = child()
	again := calls("please check billing once more")
	again["watchman_channel_post"]["channel"] = fmt.Sprintf(" target:0%d ", fx.goal)
	for tool, args := range again {
		_, err := fx.slotCall(reg, d, slot, tool, args)
		alreadyDone(t, err, stored[tool])
	}
	for _, table := range []string{"session_messages", "watchman_starts", "channel_posts"} {
		assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM `+table), table)
	}
	assert.Equal(t, 3, fx.count(`SELECT COUNT(*) FROM agent_actions`), "a refusal writes no row")

	rc, err := fx.slotCall(reg, d, "checkin-5-1700001800", "message_session", calls("run the billing tests")["message_session"])
	appliedOn(t, rc, err, "the next slot")
}

// TestCheckinGate_SecondSubjectPasses: the rule is per tool and subject.
func TestCheckinGate_SecondSubjectPasses(t *testing.T) {
	fx := newCheckinFx(t)
	arm(t, fx.d, "session", fx.idle)
	line := func(id int64) map[string]any {
		return map[string]any{"session_id": id, "text": "run the billing tests"}
	}
	rc, err := fx.propose(context.Background(), "message_session", line(fx.in))
	appliedOn(t, rc, err, "the first")
	fx.refused(t, "message_session", line(fx.in), "already done in this check-in")
	rc, err = fx.propose(context.Background(), "message_session", line(fx.idle))
	appliedOn(t, rc, err, "another session")
	rc, err = fx.propose(context.Background(), "stop_session", map[string]any{"session_id": fx.in})
	appliedOn(t, rc, err, "another tool")
}

// TestCheckinGate_FailedCallMayRepeat: a failed or rejected write does not
// block its repeat; one that ran or runs does (one that did not run:
// TestCheckinGate_NotRunIsNotCalledDone).
func TestCheckinGate_FailedCallMayRepeat(t *testing.T) {
	stop := map[string]any{"session_id": int64(0)}
	for status, refusal := range map[string]string{
		"failed": "", "rejected": "", "applied": "already done in this check-in: applied",
		"executing": "not repeated in this check-in: the first call started and its result is not known; do not report it as done",
	} {
		t.Run(status, func(t *testing.T) {
			fx := newCheckinFx(t)
			stop["session_id"] = fx.in
			id := newAction(t, fx.d, fx.conv, fx.wb, "stop_session", checkinTurn, time.Now())
			exec(t, fx.d, `UPDATE agent_actions SET status = ?, args_json = ? WHERE id = ?`, status, fmt.Sprintf(`{"session_id":%d}`, fx.in), id)
			if refusal != "" {
				fx.refused(t, "stop_session", stop, refusal)
				assert.Empty(t, fx.fake.stops)
				return
			}
			rc, err := fx.propose(context.Background(), "stop_session", stop)
			appliedOn(t, rc, err, "a repeat")
		})
	}
}

// TestCheckinGate_NotRunIsNotCalledDone: a write that did not run still takes
// its subject for the slot, but its repeat is not told it was done: one whose
// child ended while it waited for the apply lock stays approved, and a card
// waits for the owner.
func TestCheckinGate_NotRunIsNotCalledDone(t *testing.T) {
	call := func(fx *checkinFx, reg *tools.Registry) (tools.Receipt, error) {
		return reg.Propose(context.Background(), "stop_session", json.RawMessage(fmt.Sprintf(`{"session_id":%d,"reason":"r"}`, fx.in)), fx.checkin())
	}
	repeat := func(t *testing.T, fx *checkinFx, status, want string) {
		t.Helper()
		require.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM agent_actions WHERE status = ?`, status))
		_, err := call(fx, fx.reg)
		var verr *tools.ValidationError
		require.ErrorAs(t, err, &verr)
		assert.Equal(t, want, verr.Msg)
		assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM agent_actions`), "no second row")
		assert.Empty(t, fx.fake.stops)
	}
	t.Run("approved, never claimed", func(t *testing.T) {
		fx := newCheckinFx(t)
		reg := tools.New(fx.d)
		tl := fx.writeTool("stop_session")
		tl.ApplyLock = func(context.Context, *db.DB, *db.AgentAction) (func(), error) {
			return nil, errors.New("the apply lock was not taken")
		}
		require.NoError(t, reg.Register(tl))
		_, _ = call(fx, reg)
		repeat(t, fx, "approved", "not run in this check-in: it was approved but has not run; do not report it as done")
	})
	t.Run("pending card", func(t *testing.T) {
		fx := newCheckinFx(t)
		require.NoError(t, fx.reg.SetTrust("stop_session", tools.SurfaceWatchman, tools.TrustAsk))
		rc, err := call(fx, fx.reg)
		require.NoError(t, err)
		require.Equal(t, "pending", rc.Status)
		repeat(t, fx, "pending", "not run in this check-in: it waits for the owner's Approve; do not report it as done")
	})
}

// TestCheckinGate_ExecutingIsNotRunTwice: the child died inside a write, so
// whether it landed is not known: the settle fails the row, and the rerun is
// refused all the same.
func TestCheckinGate_ExecutingIsNotRunTwice(t *testing.T) {
	fx := newCheckinFx(t)
	id := fx.goalExecuting(fx.conv, fx.goal, "stop_session", fmt.Sprintf(`{"session_id":%d}`, fx.in))
	exec(t, fx.d, `UPDATE agent_actions SET turn_id = ? WHERE id = ?`, checkinTurn, id)
	n, err := SettleInterrupted(context.Background(), fx.d, filepath.Dir(fx.file))
	require.NoError(t, err)
	require.Equal(t, 1, n)
	require.Equal(t, "failed", fx.action(id).Status)
	fx.refused(t, "stop_session", map[string]any{"session_id": fx.in},
		"not repeated in this check-in: the first call started and its result is not known; do not report it as done")
	assert.Empty(t, fx.fake.stops)
}

// TestCheckinGate_OwnerTurnUnbounded: the owner's own turn repeats a write.
func TestCheckinGate_OwnerTurnUnbounded(t *testing.T) {
	fx := newCheckinFx(t)
	for range 2 {
		rc, err := fx.callGoal(fx.reg, "message_session", map[string]any{"session_id": fx.in, "text": "run the billing tests"})
		appliedOn(t, rc, err, "the owner's turn")
	}
	assert.Equal(t, 2, fx.count(`SELECT COUNT(*) FROM session_messages`))
}

// TestCheckinAdmit_OnePerSubject: a call that passed the gate before the first
// one's row was there (two calls at once) is refused at its insert.
func TestCheckinAdmit_OnePerSubject(t *testing.T) {
	fx := newCheckinFx(t)
	line := map[string]any{"session_id": fx.in, "text": "run the billing tests"}
	rc, err := fx.propose(context.Background(), "message_session", line)
	appliedOn(t, rc, err, "the first")
	b := fx.checkin()
	b.TurnGate = func(string, json.RawMessage) error { return nil }
	raw, err := json.Marshal(line)
	require.NoError(t, err)
	_, err = fx.reg.Propose(context.Background(), "message_session", raw, b)
	alreadyDone(t, err, fx.action(rc.ActionID).ResultJSON)
	assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM agent_actions`))
	assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM session_messages`))
}

// TestCheckinSubject: every write a check-in may make has a subject, so none
// is left outside the rule.
func TestCheckinSubject(t *testing.T) {
	args := json.RawMessage(`{"session_id":7,"target_id":9,"ask_id":4,"channel":" target:05 ","text":"x","criterion":2}`)
	want := map[string]string{
		"message_session": "session:7", "watchman_agent_line": "session:7", "restart_session": "session:7",
		"stop_session": "session:7", "close_session": "session:7",
		"start_project_session": "target:9", "update_target": "target:9",
		"answer_ask": "ask:4", "watchman_channel_post": "channel:target:5",
		"create_targets": "goal", "watchman_goal_set": "goal", "watchman_instruction_set": "goal",
		"watchman_criterion_tasks": "criterion:2",
	}
	got := map[string]string{}
	for _, tool := range append(append([]string{}, CheckinActs...), CheckinCards...) {
		got[tool] = CheckinSubject(tool, args)
	}
	assert.Equal(t, want, got)
	assert.Empty(t, CheckinSubject("send_slack_message", args))
}

// boardTools registers the two board writes as cmd does.
func (fx *checkinFx) boardTools(t *testing.T) {
	t.Helper()
	noSession := func() string { return "" }
	for _, tl := range BoardTools([]*tools.Tool{
		tools.NewCreateTargets(workbenchfiles.New(t.TempDir()), noSession, nil),
		tools.NewUpdateTarget(workbenchfiles.New(t.TempDir()), noSession),
	}) {
		require.NoError(t, fx.reg.Register(tl))
	}
}

func newTask(text string) map[string]any {
	return map[string]any{"items": []any{map[string]any{"text": text}}}
}

// TestCheckin_BoardWritesActUnderTheGoal: a check-in's board writes run by the
// seeded trust (00279), under its goal alone; none is a card.
func TestCheckin_BoardWritesActUnderTheGoal(t *testing.T) {
	fx := newCheckinFx(t)
	fx.boardTools(t)
	rc, err := fx.propose(context.Background(), "create_targets", newTask("Write the billing docs"))
	appliedOn(t, rc, err, "a task under the goal")
	var task int64
	require.NoError(t, fx.d.QueryRow(`SELECT id FROM targets WHERE text = 'Write the billing docs' AND parent_id = ?`, fx.goal).Scan(&task))
	rc, err = fx.propose(context.Background(), "update_target", map[string]any{"target_id": task, "priority": "high"})
	appliedOn(t, rc, err, "the task")
	fx.refused(t, "update_target", map[string]any{"target_id": fx.other, "priority": "high"}, "is not under this goal")
	assert.False(t, CheckinCardOnly(ParseAccess(OriginWatchman, ""))("create_targets"))
}

// TestCheckin_BoardWriteOncePerSlot: a check-in creates once and changes a task
// once; the second call gets the first one's result, or that it is not known
// when its process died during it. A refused or failed one may be repeated,
// and the owner's turn is not held.
func TestCheckin_BoardWriteOncePerSlot(t *testing.T) {
	fx := newCheckinFx(t)
	fx.boardTools(t)
	newBoardTask := func(text string) int64 {
		id := newTarget(t, fx.d, fx.wb, text, "todo")
		exec(t, fx.d, `UPDATE targets SET parent_id = ? WHERE id = ?`, fx.goal, id)
		return id
	}
	one, two := newBoardTask("feature/one"), newBoardTask("feature/two")
	set := func(target int64, priority string) map[string]any {
		return map[string]any{"target_id": target, "priority": priority}
	}
	const again = "already done in this check-in: "

	rc, err := fx.propose(context.Background(), "create_targets", newTask("Docs"))
	appliedOn(t, rc, err, "the first")
	stored := fx.action(rc.ActionID).ResultJSON
	require.Contains(t, stored, `"target_id":`)
	fx.refused(t, "create_targets", newTask("Docs"), again+"<<<"+fenceTag+" create_targets result id=")
	fx.refused(t, "create_targets", newTask("Docs"), stored)
	fx.refused(t, "create_targets", newTask("Docs, worded otherwise"), again)
	rc, err = fx.propose(context.Background(), "update_target", set(one, "high"))
	appliedOn(t, rc, err, "one")
	fx.refused(t, "update_target", set(one, "low"), again)
	rc, err = fx.propose(context.Background(), "update_target", set(two, "high"))
	appliedOn(t, rc, err, "two")

	row := func(status, msg string) {
		exec(t, fx.d, `UPDATE agent_actions SET status = ?, error = ?, result_json = '' WHERE tool = 'create_targets' AND turn_id = ?`, status, msg, checkinTurn)
	}
	for status, refusal := range map[string]error{
		"executing": errCheckinUnknown, "approved": errCheckinNotRun, "pending": errCheckinCardWaits,
	} {
		row(status, "")
		fx.refused(t, "create_targets", newTask("Docs"), refusal.Error())
	}
	row("failed", InterruptedReason)
	fx.refused(t, "create_targets", newTask("Docs"), errCheckinUnknown.Error())
	assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM targets WHERE text = 'Docs'`))

	owner, err := fx.callGoal(fx.reg, "create_targets", newTask("The owner's"))
	appliedOn(t, owner, err, "the owner's turn")
	row("failed", "the disk is full")
	rc, err = fx.propose(context.Background(), "create_targets", newTask("Docs again"))
	appliedOn(t, rc, err, "after a failed one")
}

// TestBoardTools_ApplyLockOfTheGoalChat: a goal chat's board write waits for
// the conversation's apply lock, so a settle never closes it while it runs; a
// workbench session's write takes no lock.
func TestBoardTools_ApplyLockOfTheGoalChat(t *testing.T) {
	fx := newCheckinFx(t)
	fx.boardTools(t)
	for _, name := range []string{"create_targets", "update_target"} {
		tl, ok := fx.reg.Get(name)
		require.True(t, ok)
		unlock, err := tl.ApplyLock(context.Background(), fx.d, &db.AgentAction{Surface: tools.SurfaceWatchman, ConversationID: fx.conv})
		require.NoError(t, err)
		id := fx.goalExecuting(fx.conv, fx.goal, name, `{}`)
		n, err := SettleInterrupted(context.Background(), fx.d, filepath.Dir(fx.file))
		require.NoError(t, err)
		assert.Zero(t, n, "%s runs", name)

		free, err := tl.ApplyLock(context.Background(), fx.d, &db.AgentAction{Surface: tools.WorkbenchSurface})
		require.NoError(t, err, "a session's write waits for nothing")
		free()
		unlock()
		n, err = SettleInterrupted(context.Background(), fx.d, filepath.Dir(fx.file))
		require.NoError(t, err)
		assert.Equal(t, 1, n)
		assert.Equal(t, InterruptedReason, fx.action(id).Error)
	}
}

// TestCheckin_TakenBackBeforeStop: the owner takes the session back after the
// write's own check and before its stop: nothing is stopped or started.
func TestCheckin_TakenBackBeforeStop(t *testing.T) {
	for tool, where := range map[string]string{"stop_session": "run", "restart_session": "run", "close_session": "close_ready"} {
		for _, running := range []bool{true, false} {
			if tool == "stop_session" && !running {
				continue
			}
			t.Run(fmt.Sprintf("%s running=%v", tool, running), func(t *testing.T) {
				fx := newCheckinFx(t)
				if !running {
					delete(fx.fake.runs, fx.in)
				}
				fx.fake.probe = func(at string) {
					if at == where {
						exec(t, fx.d, `DELETE FROM watchman_arming WHERE scope = 'session' AND ref_id = ?`, fx.in)
					}
				}
				rc, err := fx.propose(context.Background(), tool, map[string]any{"session_id": fx.in})
				require.NoError(t, err)
				assert.Equal(t, "failed", rc.Status)
				assert.Contains(t, rc.Error, "not handed to Watchman")
				assert.Empty(t, fx.fake.stops)
				assert.Empty(t, fx.fake.startIns)
				assert.Empty(t, fx.fake.closes)
				mark, gone := fx.mark(fx.in)
				assert.Empty(t, mark)
				assert.False(t, gone)
			})
		}
	}
}

// TestCheckin_EndedTurnWritesNothing: a turn that no longer runs writes
// nothing: refused with no row, and a call already recorded is not run. A
// binding that cannot tell is refused too.
func TestCheckin_EndedTurnWritesNothing(t *testing.T) {
	over := errors.New("the turn is over")
	stop := func(fx *checkinFx, running func() error) (tools.Receipt, error) {
		b := fx.checkin()
		b.TurnRunning = running
		return fx.reg.Propose(context.Background(), "stop_session",
			json.RawMessage(fmt.Sprintf(`{"session_id":%d,"reason":"r"}`, fx.in)), b)
	}
	for name, running := range map[string]func() error{"ended": func() error { return over }, "unknown": nil} {
		t.Run(name, func(t *testing.T) {
			fx := newCheckinFx(t)
			_, err := stop(fx, running)
			var verr *tools.ValidationError
			require.ErrorAs(t, err, &verr)
			assert.Contains(t, verr.Msg, "this check-in has ended")
			assert.Zero(t, fx.count(`SELECT COUNT(*) FROM agent_actions`))
			assert.Empty(t, fx.fake.stops)
		})
	}
	t.Run("ended after the proposal", func(t *testing.T) {
		fx := newCheckinFx(t)
		asked := 0
		rc, err := stop(fx, func() error {
			if asked++; asked > 1 {
				return over
			}
			return nil
		})
		require.NoError(t, err)
		assert.Equal(t, "failed", rc.Status)
		assert.Contains(t, rc.Error, "this check-in has ended")
		assert.Empty(t, fx.fake.stops)
	})
}

// TestCheckin_TurnEndsInSlowStep: the turn ends (cancelled, or its lease
// lost) while a tool waits on git, the host or the label model: the MCP child
// that outlives it stops nothing, starts nothing, stores no answer and queues
// no line.
func TestCheckin_TurnEndsInSlowStep(t *testing.T) {
	// nth is the call of the slow step that belongs to the tool's body: an
	// answer's label is asked by the scope at the proposal and at the apply too.
	for tool, slow := range map[string]struct {
		step string
		nth  int
	}{
		"stop_session": {"run", 1}, "restart_session": {"run", 1}, "close_session": {"close_ready", 1}, "answer_ask": {"ask_parked", 3},
		"start_project_session": {"start_target", 1}, "message_session": {"run", 1}, "watchman_agent_line": {"run", 1},
	} {
		t.Run(tool, func(t *testing.T) {
			fx := newCheckinFx(t)
			args := map[string]any{"session_id": fx.in}
			ask := fx.questionAsk(t, "Which store?", storeQuestion)
			sessions := fx.count(`SELECT COUNT(*) FROM terminal_sessions`)
			switch tool {
			case "answer_ask":
				args = map[string]any{"ask_id": ask,
					"answer": map[string]any{"answers": []any{map[string]any{"id": "a", "labels": []string{"SQLite"}, "other": ""}}}}
			case "start_project_session":
				arm(t, fx.d, "target", fx.goal)
				args = map[string]any{"target_id": fx.goal}
			case "message_session", "watchman_agent_line":
				args["text"] = "run the billing tests"
			}
			seen, over := 0, false
			fx.fake.probe = func(at string) {
				if at == slow.step {
					seen++
					over = over || seen == slow.nth
				}
			}
			b := fx.checkin()
			b.TurnRunning = func() error {
				if over {
					return errors.New("the turn is over")
				}
				return nil
			}
			args["reason"] = "the check-in found it"
			raw, err := json.Marshal(args)
			require.NoError(t, err)
			rc, err := fx.reg.Propose(context.Background(), tool, raw, b)
			require.NoError(t, err)
			assert.Equal(t, "failed", rc.Status)
			assert.Contains(t, rc.Error, "this check-in has ended")
			assert.Empty(t, fx.fake.stops)
			assert.Empty(t, fx.fake.startIns)
			assert.Empty(t, fx.fake.closes)
			assert.Zero(t, fx.fake.answers)
			assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM owner_asks WHERE id = ? AND status = 'open'`, ask))
			assert.True(t, over, "the slow step was reached")
			assert.Equal(t, sessions, fx.count(`SELECT COUNT(*) FROM terminal_sessions`))
			assert.Zero(t, fx.count(`SELECT COUNT(*) FROM session_messages`))
			mark, gone := fx.mark(fx.in)
			assert.Empty(t, mark)
			assert.False(t, gone)
		})
	}
}

// TestCheckin_LostAfterTheStop: the owner takes the session back, or the turn
// ends, while the agent is being stopped: a restart starts no new session and
// a close cleans nothing; the row stays, unmarked. The stop was done, so the
// write is an applied one that says what it did not do.
func TestCheckin_LostAfterTheStop(t *testing.T) {
	for _, tool := range []string{"restart_session", "close_session"} {
		for _, lost := range []string{"taken back", "turn over"} {
			t.Run(tool+" "+lost, func(t *testing.T) {
				fx := newCheckinFx(t)
				fx.fake.stopExits = true
				over := false
				fx.fake.probe = func(at string) {
					if at != "stop" {
						return
					}
					if lost == "turn over" {
						over = true
						return
					}
					exec(t, fx.d, `DELETE FROM watchman_arming WHERE scope = 'session' AND ref_id = ?`, fx.in)
				}
				b := fx.checkin()
				b.TurnRunning = func() error {
					if over {
						return errors.New("the turn is over")
					}
					return nil
				}
				rc, err := fx.reg.Propose(context.Background(), tool,
					json.RawMessage(fmt.Sprintf(`{"session_id":%d,"reason":"r"}`, fx.in)), b)
				appliedOn(t, rc, err, "the stop was done")
				res := resultOf(t, rc)
				assert.Equal(t, fx.in, res.Stopped)
				assert.Contains(t, res.Line, fmt.Sprintf("#%d ", fx.in))
				assert.Contains(t, res.Line, "stopped", "the row says the agent no longer runs")
				assert.Contains(t, res.Line, map[string]string{"taken back": "not handed to Watchman", "turn over": "this check-in has ended"}[lost])
				assert.NotContains(t, res.Line, "the turn is over", "the reader's own error text")
				assert.Len(t, fx.fake.stops, 1)
				assert.Empty(t, fx.fake.startIns)
				assert.Empty(t, fx.fake.closes)
				mark, gone := fx.mark(fx.in)
				assert.Empty(t, mark)
				assert.False(t, gone)
			})
		}
	}
}

// TestCheckin_CloseRunChanged: the owner restarts or reopens the session
// while the close is looked at: his new run is not stopped.
func TestCheckin_CloseRunChanged(t *testing.T) {
	for name, before := range map[string]bool{"restarted": true, "reopened": false} {
		t.Run(name, func(t *testing.T) {
			fx := newCheckinFx(t)
			if !before {
				delete(fx.fake.runs, fx.in)
			}
			fx.fake.probe = func(at string) {
				if at == "close_ready" {
					fx.running(fx.in, 7)
				}
			}
			rc, err := fx.propose(context.Background(), "close_session", map[string]any{"session_id": fx.in})
			require.NoError(t, err)
			assert.Equal(t, "failed", rc.Status)
			assert.Contains(t, rc.Error, "it was restarted or stopped meanwhile")
			assert.NotEmpty(t, fx.action(rc.ActionID).DismissedAt, "a refusal is no card")
			assert.Empty(t, fx.fake.stops)
			assert.Empty(t, fx.fake.closes)
			mark, gone := fx.mark(fx.in)
			assert.Empty(t, mark)
			assert.False(t, gone)
		})
	}
}

// TestCheckin_RefusalIsNoCard: what a check-in is refused once its row exists
// is the check-in's answer: the row is failed and dismissed. The owner's own
// call refused the same way keeps its row as it was, with the same words.
func TestCheckin_RefusalIsNoCard(t *testing.T) {
	session := func(fx *checkinFx) map[string]any { return map[string]any{"session_id": fx.in} }
	message := func(fx *checkinFx) map[string]any {
		return map[string]any{"session_id": fx.in, "text": "run the billing tests"}
	}
	stopped := func(fx *checkinFx) { delete(fx.fake.runs, fx.in) }
	restarted := func(fx *checkinFx) {
		fx.fake.launch = map[int64]uint64{fx.in: 9}
	}
	gone := &workbenchfolders.Refusal{Code: workbenchfolders.CodeFolderRemoved, Detail: "the folder was removed."}
	unguarded := &workbenchfolders.Refusal{Code: workbenchfolders.CodeAgentUnguarded, Detail: "nothing checks this agent."}
	for name, c := range map[string]struct {
		tool string
		set  func(fx *checkinFx)
		args func(fx *checkinFx) map[string]any
		want string
	}{
		"close, running sub-sessions": {"close_session", func(fx *checkinFx) {
			child := newSession(t, fx.d, fx.wb, "billing-tests", fx.goal)
			exec(t, fx.d, `UPDATE terminal_sessions SET parent_session_id = ? WHERE id = ?`, fx.in, child)
			fx.running(child, 1)
		}, session, "has running sub-sessions"},
		"close, restarted at the stop": {"close_session", restarted, session, "nothing was cleaned: it was restarted meanwhile"},
		"stop, not running":            {"stop_session", stopped, session, "is not running"},
		"stop, restarted":              {"stop_session", restarted, session, "was restarted meanwhile; not stopped"},
		"restart, restarted":           {"restart_session", restarted, session, "was restarted meanwhile; not stopped"},
		"restart, its parent is being removed": {"restart_session", func(fx *checkinFx) {
			parent := newSession(t, fx.d, fx.wb, "billing-lead", fx.goal)
			exec(t, fx.d, `UPDATE terminal_sessions SET parent_session_id = ? WHERE id = ?`, parent, fx.in)
			_, err := fx.d.MarkTerminalDeleteRequested(context.Background(), parent, stamp(time.Now()))
			require.NoError(t, err)
		}, session, "is being removed; nothing was stopped"},
		"restart, the folder is refused": {"restart_session", func(fx *checkinFx) { fx.fake.folderErr = gone }, session,
			"nothing was stopped"},
		"restart, the agent is refused": {"restart_session", func(fx *checkinFx) { fx.fake.agentErr = unguarded }, session,
			"nothing was stopped"},
		"message, not running": {"message_session", stopped, message, "is not running"},
		"line, not running":    {"watchman_agent_line", stopped, message, "is not running"},
		"answer, answered meanwhile": {"answer_ask", func(fx *checkinFx) {
			fx.fake.probe = func(at string) {
				if at == "answer" {
					exec(t, fx.d, `UPDATE owner_asks SET status = 'answered', answer = '{"note":"mine"}', answered_at = ?`, stamp(time.Now()))
				}
			}
		}, func(fx *checkinFx) map[string]any {
			return map[string]any{"ask_id": newAsk(t, fx.d, fx.wb, fx.in, "Which?", "pick"), "answer": map[string]any{"note": "yes"}}
		}, "was answered meanwhile; yours was not stored"},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newCheckinFx(t)
			args := c.args(fx)
			c.set(fx)
			rc, err := fx.propose(context.Background(), c.tool, args)
			require.NoError(t, err)
			require.Equal(t, "failed", rc.Status)
			assert.Contains(t, rc.Error, c.want)
			assert.NotEmpty(t, fx.action(rc.ActionID).DismissedAt, "a refusal is no card")
			assert.Empty(t, fx.fake.stops)
			assert.Empty(t, fx.fake.closes)
			assert.Empty(t, fx.fake.startIns)
			own := newCheckinFx(t)
			args = c.args(own)
			c.set(own)
			rc2, err := own.callGoal(own.reg, c.tool, args)
			require.NoError(t, err)
			require.Equal(t, "failed", rc2.Status)
			assert.Equal(t, rc.Error, rc2.Error, "the owner reads the same words")
			assert.Empty(t, own.action(rc2.ActionID).DismissedAt, "his own refused call stays as it was")
		})
	}
}

// TestCheckin_FailureKeepsItsRow: what could not be read or done is no
// refusal: its row waits for the owner.
func TestCheckin_FailureKeepsItsRow(t *testing.T) {
	for name, c := range map[string]struct {
		tool string
		set  func(f *fakeSessions)
	}{
		"stop, the host is lost":           {"stop_session", func(f *fakeSessions) { f.stopErr = errors.New("the host is closed") }},
		"restart, the folder is not read":  {"restart_session", func(f *fakeSessions) { f.folderErr = errors.New("disk I/O error") }},
		"restart, the agent check is lost": {"restart_session", func(f *fakeSessions) { f.agentErr = errors.New("disk I/O error") }},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newCheckinFx(t)
			c.set(fx.fake)
			rc, err := fx.propose(context.Background(), c.tool, map[string]any{"session_id": fx.in})
			require.NoError(t, err)
			require.Equal(t, "failed", rc.Status)
			assert.Empty(t, fx.action(rc.ActionID).DismissedAt)
			assert.Empty(t, fx.fake.stops)
		})
	}
}

// TestCheckin_CloseLookUnreadIsNoCard: a check-in's look at a session it would
// close ends the same way whatever could not be read, before the stop or
// before the cleanup of one that did not run: failed, dismissed, the reason on
// the row, nothing touched.
func TestCheckin_CloseLookUnreadIsNoCard(t *testing.T) {
	for name, c := range map[string]struct {
		look int // the CloseReady call the read fails at
		host bool
		want string
	}{
		"work, before the stop":     {1, false, "#%d was not stopped: "},
		"host, before the stop":     {1, true, "#%d was not stopped: "},
		"work, before the clean-up": {2, false, "#%d was not running and was not cleaned up: "},
		"host, before the clean-up": {2, true, "#%d was not running and was not cleaned up: "},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newCheckinFx(t)
			if c.look == 2 {
				delete(fx.fake.runs, fx.in)
			}
			looks := 0
			fx.fake.probe = func(at string) {
				if at != "close_ready" {
					return
				}
				if looks++; looks != c.look {
					return
				}
				if c.host {
					fx.fake.runErr = errors.New("the host is closed")
				} else {
					fx.fake.closeReadyErr = errors.New("git is busy")
				}
			}
			rc, err := fx.propose(context.Background(), "close_session", map[string]any{"session_id": fx.in})
			require.NoError(t, err)
			require.Equal(t, "failed", rc.Status)
			assert.Contains(t, rc.Error, fmt.Sprintf(c.want, fx.in))
			assert.NotEmpty(t, fx.action(rc.ActionID).DismissedAt)
			assert.Empty(t, fx.fake.stops)
			assert.Empty(t, fx.fake.closes)
			mark, gone := fx.mark(fx.in)
			assert.Empty(t, mark)
			assert.False(t, gone)
		})
	}
}

// TestCheckin_CloseWithChildRows: a session whose stopped sub-session still
// has a row keeps its own (a close only cleans up), so a check-in does not
// stop it.
func TestCheckin_CloseWithChildRows(t *testing.T) {
	fx := newCheckinFx(t)
	child := newSession(t, fx.d, fx.wb, "billing-tests", fx.goal)
	exec(t, fx.d, `UPDATE terminal_sessions SET parent_session_id = ?1, created_at = ?2, last_active_at = ?2 WHERE id = ?3`,
		fx.in, "2026-12-01T00:00:00Z", child) // long stopped, not a fresh launch
	rc, err := fx.propose(context.Background(), "close_session", map[string]any{"session_id": fx.in})
	require.NoError(t, err)
	assert.Equal(t, "failed", rc.Status)
	assert.Contains(t, rc.Error, fmt.Sprintf("sub-sessions #%d still exist", child))
	assert.Empty(t, fx.fake.stops)
	assert.Empty(t, fx.fake.closes)
}

// TestCheckin_CloseCommitDuringTheStop: the agent commits after the look and
// before its stop. The look is asked again once it is stopped, so the branch
// is not cleaned up; the row stays, unmarked.
func TestCheckin_CloseCommitDuringTheStop(t *testing.T) {
	fx := newCheckinFx(t)
	fx.fake.stopExits = true
	fx.fake.probe = func(at string) {
		if at == "stop" {
			fx.fake.closeReadyErr = errors.New("its commits are not merged")
		}
	}
	rc, err := fx.propose(context.Background(), "close_session", map[string]any{"session_id": fx.in})
	appliedOn(t, rc, err, "the stop was done")
	assert.Contains(t, resultOf(t, rc).Line, "was stopped but not cleaned up: its work could not be confirmed merged and clean")
	assert.Equal(t, fx.in, resultOf(t, rc).Stopped)
	assert.Len(t, fx.fake.stops, 1)
	assert.Empty(t, fx.fake.closes)
	mark, gone := fx.mark(fx.in)
	assert.Empty(t, mark)
	assert.False(t, gone)
}

// TestCheckin_StopAloneSpendsBudget: a close or restart that stopped the agent
// and went no further is an applied write of the check-in, so it takes a place
// of its budget, and so does a cleanup that failed part-way on a session that
// was not running; one that touched nothing takes none.
func TestCheckin_StopAloneSpendsBudget(t *testing.T) {
	for name, c := range map[string]struct {
		tool  string
		set   func(f *fakeSessions)
		stops int
		idle  bool // not running: the cleanup is the only effect
	}{
		"close of a stopped one, the cleanup failed": {"close_session", func(f *fakeSessions) {
			f.closeFn = func(context.Context, int64, int64) (CloseOutcome, error) {
				return CloseOutcome{}, errors.New("git is busy")
			}
		}, 0, true},
		"close of a stopped one, the cleanup panicked": {"close_session", func(f *fakeSessions) {
			f.closeFn = func(context.Context, int64, int64) (CloseOutcome, error) { panic("boom") }
		}, 0, true},
		"close, not ready any more": {"close_session", func(f *fakeSessions) {
			f.probe = func(at string) {
				if at == "stop" {
					f.closeReadyErr = errors.New("not merged")
				}
			}
		}, 1, false},
		"close, the cleanup failed": {"close_session", func(f *fakeSessions) {
			f.closeFn = func(context.Context, int64, int64) (CloseOutcome, error) {
				return CloseOutcome{}, errors.New("git is busy")
			}
		}, 1, false},
		"restart, the start failed": {"restart_session", func(f *fakeSessions) { f.startErr = errors.New("no host") }, 1, false},
		"close, nothing stopped":    {"close_session", func(f *fakeSessions) { f.closeReadyErr = errors.New("not merged") }, 0, false},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newCheckinFx(t)
			fx.fake.stopExits = true
			arm(t, fx.d, "session", fx.idle)
			for range CheckinBudget - 1 {
				newAction(t, fx.d, fx.conv, fx.wb, "message_session", checkinTurn, time.Now())
			}
			c.set(fx.fake)
			if c.idle {
				delete(fx.fake.runs, fx.in)
			}
			rc, err := fx.propose(context.Background(), c.tool, map[string]any{"session_id": fx.in})
			require.NoError(t, err)
			require.Len(t, fx.fake.stops, c.stops)
			if c.idle {
				appliedOn(t, rc, err, "the cleanup may have removed something")
				assert.Contains(t, resultOf(t, rc).Line, fmt.Sprintf("#%d was not running; ", fx.in))
				assert.Zero(t, resultOf(t, rc).Stopped)
			}
			line := map[string]any{"session_id": fx.idle, "text": "run the billing tests"}
			if c.stops > 0 || c.idle {
				fx.refused(t, "message_session", line, "budget of this check-in is spent")
				return
			}
			rc, err = fx.propose(context.Background(), "message_session", line)
			appliedOn(t, rc, err, "nothing was spent")
		})
	}
}

// TestCheckin_AppliedLineOmitsErrorText: an applied write that went no further
// says why in fixed words. The error's own text (git's words, a path) reaches
// neither the line, which the phone shows, nor the log (FILES-01).
func TestCheckin_AppliedLineOmitsErrorText(t *testing.T) {
	path := filepath.Join(t.TempDir(), "My Project")
	foreign := fmt.Errorf("fatal: could not remove %s", path)
	closeFails := func(f *fakeSessions) {
		f.closeFn = func(context.Context, int64, int64) (CloseOutcome, error) { return CloseOutcome{}, foreign }
	}
	afterStop := func(set func(f *fakeSessions)) func(f *fakeSessions) {
		return func(f *fakeSessions) {
			f.probe = func(at string) {
				if at == "stop" {
					set(f)
				}
			}
		}
	}
	for name, c := range map[string]struct {
		tool, line string // %[1]d is the session
		idle       bool
		set        func(f *fakeSessions)
	}{
		"close of a stopped one, the cleanup failed": {"close_session",
			"#%[1]d was not running; #%[1]d was not cleaned up: its cleanup failed part-way; it is visible again", true, closeFails},
		"close, the cleanup failed": {"close_session",
			"#%[1]d was stopped; #%[1]d was not cleaned up: its cleanup failed part-way; it is visible again", false, closeFails},
		"close, the work cannot be read": {"close_session",
			"#%[1]d was stopped but not cleaned up: its work could not be confirmed merged and clean", false,
			afterStop(func(f *fakeSessions) { f.closeReadyErr = foreign })},
		"close, the host cannot be read": {"close_session",
			"#%[1]d was stopped but not cleaned up: whether it runs could not be read", false,
			afterStop(func(f *fakeSessions) { f.runErr = foreign })},
		"restart, the start failed": {"restart_session",
			"#%[1]d stopped, not started again: the start failed", false, func(f *fakeSessions) { f.startErr = foreign }},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newCheckinFx(t)
			fx.fake.stopExits = true
			if c.idle {
				delete(fx.fake.runs, fx.in)
			}
			c.set(fx.fake)
			logs := logcanary.Capture(t)
			rc, err := fx.propose(context.Background(), c.tool, map[string]any{"session_id": fx.in})
			appliedOn(t, rc, err, "an effect was made")
			assert.Equal(t, fmt.Sprintf(c.line, fx.in), resultOf(t, rc).Line)
			assertFailureLogged(t, logs, fmt.Sprintf("orchestrator: %s: #%d: ", c.tool, fx.in), path)
		})
	}
}

// TestCheckin_CloseLosesTheSessionAfterItsStop: the owner reopens the session,
// or a sub-session appears under it, while the second look runs: a check-in
// cleans nothing and marks nothing (spec D17: stop before close).
func TestCheckin_CloseLosesTheSessionAfterItsStop(t *testing.T) {
	for what, why := range map[string]string{"reopened": "it runs again", "sub-session": "still exist"} {
		for _, running := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s running=%v", what, running), func(t *testing.T) {
				fx := newCheckinFx(t)
				fx.fake.stopExits = true
				if !running {
					delete(fx.fake.runs, fx.in)
				}
				fx.fake.probe = func(at string) {
					if at != "close_ready" || len(fx.fake.closeReady) != 1 {
						return
					}
					if what == "reopened" {
						fx.running(fx.in, 7)
						return
					}
					child := newSession(t, fx.d, fx.wb, "billing-tests", fx.goal)
					exec(t, fx.d, `UPDATE terminal_sessions SET parent_session_id = ? WHERE id = ?`, fx.in, child)
				}
				rc, err := fx.propose(context.Background(), "close_session", map[string]any{"session_id": fx.in})
				if running {
					appliedOn(t, rc, err, "the stop was done")
					line := resultOf(t, rc).Line
					assert.Contains(t, line, "was stopped but not cleaned up")
					assert.Contains(t, line, why)
					assert.Len(t, fx.fake.stops, 1)
				} else {
					require.NoError(t, err)
					assert.Equal(t, "failed", rc.Status)
					assert.Contains(t, rc.Error, "was not running and was not cleaned up")
					assert.Contains(t, rc.Error, why)
					assert.NotEmpty(t, fx.action(rc.ActionID).DismissedAt, "a refusal is no card")
					assert.Empty(t, fx.fake.stops)
				}
				assert.Empty(t, fx.fake.closes)
				mark, gone := fx.mark(fx.in)
				assert.Empty(t, mark)
				assert.False(t, gone)
			})
		}
	}
}

// TestCheckin_CloseHostLostAfterTheStop: the host closes after the stop:
// whether the agent runs again cannot be read, so nothing is cleaned.
func TestCheckin_CloseHostLostAfterTheStop(t *testing.T) {
	fx := newCheckinFx(t)
	fx.fake.stopExits = true
	fx.fake.probe = func(at string) {
		if at == "stop" {
			fx.fake.runErr = errors.New("the host is closed")
		}
	}
	rc, err := fx.propose(context.Background(), "close_session", map[string]any{"session_id": fx.in})
	appliedOn(t, rc, err, "the stop was done")
	assert.Contains(t, resultOf(t, rc).Line, "whether it runs could not be read")
	assert.NotContains(t, resultOf(t, rc).Line, "the host is closed")
	assert.Empty(t, fx.fake.closes)
	mark, gone := fx.mark(fx.in)
	assert.Empty(t, mark)
	assert.False(t, gone)
}

// TestCheckin_CloseCleansUnattended: a check-in's cleanup is marked as nobody's
// own, so its git writes run no repository hook (PROJ-18); the owner's is not.
func TestCheckin_CloseCleansUnattended(t *testing.T) {
	for _, checkin := range []bool{true, false} {
		t.Run(fmt.Sprintf("checkin=%v", checkin), func(t *testing.T) {
			fx := newCheckinFx(t)
			fx.fake.stopExits = true
			var marked []bool
			fx.fake.closeFn = func(ctx context.Context, _, _ int64) (CloseOutcome, error) {
				marked = append(marked, workbenchgit.IsUnattendedCheckout(ctx))
				return CloseOutcome{}, nil
			}
			args := map[string]any{"session_id": fx.in}
			var rc tools.Receipt
			var err error
			if checkin {
				rc, err = fx.propose(context.Background(), "close_session", args)
			} else {
				rc, err = fx.callGoal(fx.reg, "close_session", args)
			}
			appliedOn(t, rc, err, "closed")
			assert.Equal(t, []bool{checkin}, marked)
		})
	}
}

// TestCheckin_RestartKeepsTheHandOver: the session a check-in restarts was
// handed to Watchman itself: the replacement is, in its place, so later
// check-ins may act on it. The owner's restart hands nothing on.
func TestCheckin_RestartKeepsTheHandOver(t *testing.T) {
	armed := func(fx *checkinFx, id int64) int {
		return fx.count(fmt.Sprintf(`SELECT COUNT(*) FROM watchman_arming WHERE scope = 'session' AND ref_id = %d`, id))
	}
	for _, checkin := range []bool{true, false} {
		t.Run(fmt.Sprintf("checkin=%v", checkin), func(t *testing.T) {
			fx := newCheckinFx(t)
			fx.fake.stopExits = true
			args := map[string]any{"session_id": fx.in}
			var rc tools.Receipt
			var err error
			if checkin {
				rc, err = fx.propose(context.Background(), "restart_session", args)
			} else {
				rc, err = fx.callGoal(fx.reg, "restart_session", args)
			}
			appliedOn(t, rc, err, "restarted")
			id := resultOf(t, rc).SessionID
			require.NotZero(t, id)
			if checkin {
				assert.Equal(t, 1, armed(fx, id))
				assert.Zero(t, armed(fx, fx.in))
				return
			}
			assert.Zero(t, armed(fx, id))
			assert.Equal(t, 1, armed(fx, fx.in))
		})
	}
}

// TestCheckin_RestartKeepsOpenWork: the stopped session's approved merge still
// waits for the twin, which acts only under that session's own hand-over: the
// restart leaves it there beside the new one's and says so.
func TestCheckin_RestartKeepsOpenWork(t *testing.T) {
	fx := newCheckinFx(t)
	fx.fake.stopExits = true
	exec(t, fx.d, `INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, state, created_at)
		VALUES (?, ?, 'merge', 'round', 1, 'waiting_fix', ?)`, fx.wb, fx.in, stamp(time.Now()))
	rc, err := fx.propose(context.Background(), "restart_session", map[string]any{"session_id": fx.in})
	appliedOn(t, rc, err, "restarted")
	res := resultOf(t, rc)
	for _, id := range []int64{fx.in, res.SessionID} {
		armed, err := fx.d.WatchmanItemArmed(id, 0)
		require.NoError(t, err)
		assert.True(t, armed, "#%d", id)
	}
	assert.Equal(t, fmt.Sprintf("Restarted session #%d as #%d; #%d stays handed to Watchman too, for its open work (a review, merge or handover)",
		fx.in, res.SessionID, fx.in), res.Line)
}

// heldHandover files a handover ask of fx.in, held for its finish.
func heldHandover(t *testing.T, fx *checkinFx) int64 {
	t.Helper()
	ask := newAsk(t, fx.d, fx.wb, fx.in, "Left: the import", "")
	exec(t, fx.d, `INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, state, error, created_at)
		VALUES (?, ?, 'handover', 'ask', ?, 'queued', ?, ?)`, fx.wb, fx.in, ask, db.WatchmanHandoverHeld, stamp(time.Now()))
	return ask
}

// TestCheckin_RestartCarriesHeldHandover: a handover ask held for the stopped
// session's finish goes to the new one, whose brief names it, as at a stall
// restart.
func TestCheckin_RestartCarriesHeldHandover(t *testing.T) {
	fx := newCheckinFx(t)
	fx.fake.stopExits = true
	ask := heldHandover(t, fx)
	rc, err := fx.propose(context.Background(), "restart_session", map[string]any{"session_id": fx.in})
	appliedOn(t, rc, err, "restarted")
	id := resultOf(t, rc).SessionID
	assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM owner_asks WHERE id = ? AND session_id = ?`, ask, id))
	assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM watchman_items WHERE ref_id = ? AND session_id = ?`, ask, id))
	require.Len(t, fx.fake.startIns, 1)
	assert.Contains(t, fx.fake.startIns[0].Brief, fmt.Sprintf("handover_ask_id %d", ask))
}

// TestCheckin_RestartHandsOverBeforeTheLaunch: the new session is handed to
// Watchman before its agent starts, so its launch sees a covered session and
// holds the brief for the agent's plugin; the owner's restart hands nothing on.
func TestCheckin_RestartHandsOverBeforeTheLaunch(t *testing.T) {
	fx := newCheckinFx(t)
	fx.fake.stopExits = true
	arm(t, fx.d, "session", fx.idle)
	var armedAtLaunch []bool
	fx.fake.probe = func(at string) {
		if at == "launch" {
			armed, err := fx.d.WatchmanSessionArmed(int64(fx.count(`SELECT MAX(id) FROM terminal_sessions`)))
			require.NoError(t, err)
			armedAtLaunch = append(armedAtLaunch, armed)
		}
	}
	rc, err := fx.propose(context.Background(), "restart_session", map[string]any{"session_id": fx.in})
	appliedOn(t, rc, err, "restarted")
	rc, err = fx.callGoal(fx.reg, "restart_session", map[string]any{"session_id": fx.idle})
	appliedOn(t, rc, err, "restarted")
	assert.Equal(t, []bool{true, false}, armedAtLaunch)
	require.Len(t, fx.fake.startIns, 2)
	assert.Nil(t, fx.fake.startIns[1].HandOver)
}

// TestCheckin_RestartHandOverFails: the new session cannot be handed over, so
// its agent is never launched and nothing is typed into it; the hand-over, the
// held handover ask and the worktree stay with the stopped one, which a later
// check-in may restart. The stop is an effect; without one the write failed.
func TestCheckin_RestartHandOverFails(t *testing.T) {
	for _, running := range []bool{true, false} {
		t.Run(fmt.Sprintf("running=%v", running), func(t *testing.T) {
			fx := newCheckinFx(t)
			fx.fake.stopExits = true
			delete(fx.fake.runs, fx.idle) // it shares the folder
			if !running {
				delete(fx.fake.runs, fx.in)
			}
			ask := heldHandover(t, fx)
			exec(t, fx.d, `CREATE TRIGGER keep_arming BEFORE DELETE ON watchman_arming BEGIN SELECT RAISE(ABORT, 'disk is full'); END`)
			args := func() map[string]any { return map[string]any{"session_id": fx.in} }
			rc, err := fx.propose(context.Background(), "restart_session", args())
			require.NoError(t, err)
			if running {
				appliedOn(t, rc, err, "the stop was done")
				assert.Equal(t, fmt.Sprintf("#%d stopped, not started again: its worktree could not be handed over", fx.in), resultOf(t, rc).Line)
				assert.Equal(t, fx.in, resultOf(t, rc).Stopped)
			} else {
				assert.Equal(t, "failed", rc.Status)
				assert.Contains(t, rc.Error, "was not running and did not start again")
			}
			require.Len(t, fx.fake.startIns, 1)
			assert.Empty(t, fx.fake.launched, "no agent runs outside Watchman's arming")
			assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM owner_asks WHERE id = ? AND session_id = ?`, ask, fx.in))
			armed, err := fx.d.WatchmanSessionArmed(fx.in)
			require.NoError(t, err)
			assert.True(t, armed)

			exec(t, fx.d, `DROP TRIGGER keep_arming`)
			fx.nextSlot()
			rc, err = fx.propose(context.Background(), "restart_session", args())
			require.NoError(t, err)
			assert.Equal(t, "failed", rc.Status, "one restart of a session in 10 minutes")
			require.Len(t, fx.fake.startIns, 1)

			fx.ageStarts()
			rc, err = fx.propose(context.Background(), "restart_session", args())
			appliedOn(t, rc, err, "the failed replacement does not run")
			assert.Equal(t, []int64{resultOf(t, rc).SessionID}, fx.fake.launched)
		})
	}
}

// TestCheckin_RestartTakenBackWhileStarting: the owner takes the session back,
// or the turn ends, while the replacement gets its place: nothing is handed
// over, its ask stays and no agent starts.
func TestCheckin_RestartTakenBackWhileStarting(t *testing.T) {
	for lost, why := range map[string]string{"taken back": "not handed to Watchman", "turn over": "this check-in has ended"} {
		t.Run(lost, func(t *testing.T) {
			fx := newCheckinFx(t)
			fx.fake.stopExits = true
			ask := heldHandover(t, fx)
			over := false
			fx.fake.probe = func(at string) {
				if at != "start_in" {
					return
				}
				if over = lost == "turn over"; !over {
					exec(t, fx.d, `DELETE FROM watchman_arming WHERE scope = 'session' AND ref_id = ?`, fx.in)
				}
			}
			b := fx.checkin()
			b.TurnRunning = func() error {
				if over {
					return errors.New("the turn is over")
				}
				return nil
			}
			rc, err := fx.reg.Propose(context.Background(), "restart_session",
				json.RawMessage(fmt.Sprintf(`{"session_id":%d,"reason":"r"}`, fx.in)), b)
			appliedOn(t, rc, err, "the stop was done")
			assert.Contains(t, resultOf(t, rc).Line, "stopped, not started again")
			assert.Contains(t, resultOf(t, rc).Line, why)
			require.Len(t, fx.fake.startIns, 1)
			assert.Empty(t, fx.fake.launched)
			assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM owner_asks WHERE id = ? AND session_id = ?`, ask, fx.in))
			assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM watchman_items WHERE ref_id = ? AND session_id = ?`, ask, fx.in))
		})
	}
}

// TestCheckin_RestartLaunchFailsAfterTheHandOver: the new session was handed
// over and its agent did not start: the write is applied (the hand-over is an
// effect even without a stop) and names the session a later check-in restarts.
func TestCheckin_RestartLaunchFailsAfterTheHandOver(t *testing.T) {
	for running, found := range map[bool]string{true: "stopped", false: "was not running"} {
		t.Run(found, func(t *testing.T) {
			fx := newCheckinFx(t)
			fx.fake.stopExits = true
			delete(fx.fake.runs, fx.idle) // it shares the folder
			if !running {
				delete(fx.fake.runs, fx.in)
			}
			path := filepath.Join(t.TempDir(), "My Project")
			fx.fake.launchErr = fmt.Errorf("chdir %s: no such directory", path)
			logs := logcanary.Capture(t)
			rc, err := fx.propose(context.Background(), "restart_session", map[string]any{"session_id": fx.in})
			appliedOn(t, rc, err, "handed over")
			res := resultOf(t, rc)
			require.NotZero(t, res.SessionID)
			assert.Equal(t, fmt.Sprintf("#%d %s; its work was handed over to #%d, which did not start", fx.in, found, res.SessionID), res.Line)
			assert.Equal(t, running, res.Stopped == fx.in)
			assertFailureLogged(t, logs, fmt.Sprintf("orchestrator: restart_session: #%d: ", fx.in), path)

			fx.fake.launchErr = nil
			fx.ageStarts()
			rc, err = fx.propose(context.Background(), "restart_session", map[string]any{"session_id": res.SessionID})
			appliedOn(t, rc, err, "a later check-in restarts it")
			assert.Equal(t, []int64{resultOf(t, rc).SessionID}, fx.fake.launched)
		})
	}
}

// TestCheckin_RestartWritesTheSidecar: the guard's fallback reads the armed
// sessions from the sidecar, so the new session is in it when the restart
// returns, not at the daemon's next upkeep.
func TestCheckin_RestartWritesTheSidecar(t *testing.T) {
	fx := newCheckinFx(t)
	fx.fake.stopExits = true
	rc, err := fx.propose(context.Background(), "restart_session", map[string]any{"session_id": fx.in})
	appliedOn(t, rc, err, "restarted")
	raw, err := os.ReadFile(watchmanact.SidecarPath(fx.fake.workspace))
	require.NoError(t, err)
	lines := strings.Split(string(raw), "\n")
	assert.Contains(t, lines, fmt.Sprintf("session %d", resultOf(t, rc).SessionID))
	assert.NotContains(t, lines, fmt.Sprintf("session %d", fx.in))
}

// TestCheckin_RestartRefusedBesideItsReplacement: a restart left the old
// session handed over for its open work: a later check-in's restart of it
// would put two agents in one worktree.
func TestCheckin_RestartRefusedBesideItsReplacement(t *testing.T) {
	fx := newCheckinFx(t)
	fx.fake.stopExits = true
	delete(fx.fake.runs, fx.idle) // it shares the folder
	exec(t, fx.d, `INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, state, created_at)
		VALUES (?, ?, 'merge', 'round', 1, 'waiting_fix', ?)`, fx.wb, fx.in, stamp(time.Now()))
	args := func() map[string]any { return map[string]any{"session_id": fx.in} }
	rc, err := fx.propose(context.Background(), "restart_session", args())
	appliedOn(t, rc, err, "restarted")
	id := resultOf(t, rc).SessionID
	require.Contains(t, resultOf(t, rc).Line, "stays handed to Watchman too")
	fx.running(id, 1)

	fx.nextSlot()
	rc, err = fx.propose(context.Background(), "restart_session", args())
	require.NoError(t, err)
	assert.Equal(t, "failed", rc.Status)
	assert.Contains(t, rc.Error, fmt.Sprintf("#%d runs in its worktree already; nothing was started", id))
	assert.NotEmpty(t, fx.action(rc.ActionID).DismissedAt, "a refusal is no card")
	assert.Len(t, fx.fake.startIns, 1)

	// Finished on the board, its agent still runs: what the host says decides.
	exec(t, fx.d, `UPDATE terminal_sessions SET finished_at = ? WHERE id = ?`, stamp(time.Now()), id)
	fx.ageStarts()
	rc, err = fx.propose(context.Background(), "restart_session", args())
	require.NoError(t, err)
	assert.Equal(t, "failed", rc.Status)
	assert.Contains(t, rc.Error, fmt.Sprintf("#%d runs in its worktree already; nothing was started", id))
	assert.Len(t, fx.fake.startIns, 1)

	delete(fx.fake.runs, id)
	rc, err = fx.propose(context.Background(), "restart_session", args())
	appliedOn(t, rc, err, "the replacement has stopped")
}

// TestCheckin_StartTargetMovedOut: the owner moves the target out of this
// chat's goal while the start reads the host: nothing starts, though the
// target's new goal is handed to Watchman too.
func TestCheckin_StartTargetMovedOut(t *testing.T) {
	fx := newCheckinFx(t)
	arm(t, fx.d, "target", fx.goal)
	arm(t, fx.d, "target", fx.other)
	leaf := newTarget(t, fx.d, fx.wb, "Write the billing docs", "todo")
	exec(t, fx.d, `UPDATE targets SET parent_id = ? WHERE id = ?`, fx.goal, leaf)
	sessions := fx.count(`SELECT COUNT(*) FROM terminal_sessions`)
	fx.fake.probe = func(at string) {
		if at == "start_target" {
			exec(t, fx.d, `UPDATE targets SET parent_id = ? WHERE id = ?`, fx.other, leaf)
		}
	}
	rc, err := fx.propose(context.Background(), "start_project_session", map[string]any{"target_id": leaf})
	require.NoError(t, err)
	assert.Equal(t, "failed", rc.Status)
	assert.Contains(t, rc.Error, fmt.Sprintf("target #%d is not under this goal", leaf))
	assert.NotEmpty(t, fx.action(rc.ActionID).DismissedAt, "a refusal is no card")
	assert.Equal(t, sessions, fx.count(`SELECT COUNT(*) FROM terminal_sessions`))
}

// TestCheckin_CloseOnlyWhatIsReady: a check-in closes a session only when its
// work is merged and its worktree clean (ToolDeps.CloseReady), asked before
// the stop: a refused close leaves the agent running. The owner's close asks
// nothing.
func TestCheckin_CloseOnlyWhatIsReady(t *testing.T) {
	args := func(id int64) map[string]any { return map[string]any{"session_id": id} }
	t.Run("not ready", func(t *testing.T) {
		fx := newCheckinFx(t)
		fx.fake.closeReadyErr = errors.New("feature/billing is not merged")
		rc, err := fx.propose(context.Background(), "close_session", args(fx.in))
		require.NoError(t, err)
		assert.Equal(t, "failed", rc.Status)
		assert.Contains(t, rc.Error, "feature/billing is not merged")
		assert.NotEmpty(t, fx.action(rc.ActionID).DismissedAt, "a refusal is no card")
		assert.Empty(t, fx.fake.stops)
		assert.Empty(t, fx.fake.closes)
		mark, gone := fx.mark(fx.in)
		assert.Empty(t, mark)
		assert.False(t, gone)
	})
	t.Run("no check in this process", func(t *testing.T) {
		fx := newCheckinFx(t)
		deps := fx.fake.deps()
		deps.CloseReady = nil
		reg := tools.New(fx.d)
		require.NoError(t, reg.Register(closeSessionTool(deps)))
		rc, err := reg.Propose(context.Background(), "close_session",
			json.RawMessage(fmt.Sprintf(`{"session_id":%d,"reason":"r"}`, fx.in)), fx.checkin())
		require.NoError(t, err)
		assert.Equal(t, "failed", rc.Status)
		assert.Empty(t, fx.fake.stops)
	})
	t.Run("ready", func(t *testing.T) {
		fx := newCheckinFx(t)
		fx.fake.stopExits = true
		rc, err := fx.propose(context.Background(), "close_session", args(fx.in))
		appliedOn(t, rc, err, "merged and clean")
		assert.Equal(t, []int64{fx.in, fx.in}, fx.fake.closeReady, "before the stop and after it")
		assert.Len(t, fx.fake.stops, 1)
	})
	t.Run("the owner's close", func(t *testing.T) {
		fx := newCheckinFx(t)
		fx.fake.stopExits, fx.fake.closeReadyErr = true, errors.New("not merged")
		rc, err := fx.callGoal(fx.reg, "close_session", args(fx.in))
		appliedOn(t, rc, err, "the owner decides")
		assert.Empty(t, fx.fake.closeReady)
	})
}

// TestCheckin_TrustAskGivesCard: the owner's trust of ask on one tool keeps a
// check-in's call of it a card.
func TestCheckin_TrustAskGivesCard(t *testing.T) {
	fx := newCheckinFx(t)
	require.NoError(t, fx.reg.SetTrust("stop_session", tools.SurfaceWatchman, tools.TrustAsk))
	rc, err := fx.propose(context.Background(), "stop_session", map[string]any{"session_id": fx.in})
	require.NoError(t, err)
	assert.Equal(t, "pending", rc.Status)
	assert.Empty(t, fx.fake.stops)
}

// TestCheckin_GoalAndInstructionAreCards: both keep a card despite the
// surface's execute trust; the owner's turn stores at once.
func TestCheckin_GoalAndInstructionAreCards(t *testing.T) {
	fx := newCheckinFx(t)
	goal := map[string]any{"target_id": fx.goal, "goal": "ship billing", "criteria": []string{"tests pass"}, "revision": 0}
	for tool, args := range map[string]map[string]any{
		"watchman_goal_set":        goal,
		"watchman_instruction_set": {"scope": "target", "ref_id": fx.goal, "text": "ask before a merge"},
	} {
		rc, err := fx.propose(context.Background(), tool, args)
		require.NoError(t, err, tool)
		assert.Equal(t, "pending", rc.Status, tool)
	}
	assert.Zero(t, fx.count(`SELECT COUNT(*) FROM watchman_goals`))
	assert.Zero(t, fx.count(`SELECT COUNT(*) FROM watchman_instructions`))
	rc, err := fx.callGoal(fx.reg, "watchman_goal_set", goal)
	appliedOn(t, rc, err, "the owner's turn")
}

// TestCardOnly: which calls of which turn keep a card.
func TestCardOnly(t *testing.T) {
	checkin, start := Access{Origin: OriginWatchman}, Access{Origin: OriginWatchman, StartTurn: true}
	for _, tool := range CheckinCards {
		assert.True(t, checkin.CardOnly(tool), tool)
		assert.False(t, Access{Origin: OriginMac}.CardOnly(tool), tool)
		assert.False(t, Access{Origin: OriginMac, StartTurn: true}.CardOnly(tool), tool)
	}
	assert.False(t, start.CardOnly("watchman_goal_set"))
	assert.True(t, start.CardOnly("watchman_instruction_set"))
	require.NotEmpty(t, CheckinActs)
	for _, tool := range CheckinActs {
		assert.False(t, checkin.CardOnly(tool), tool)
	}
}

// TestCheckin_KnowledgeRefused: a check-in searches and opens no knowledge
// (what a page says must not steer a turn nobody watches): both reads are
// refused and not listed. The owner's turn keeps them.
func TestCheckin_KnowledgeRefused(t *testing.T) {
	fx := newCheckinFx(t)
	for _, tl := range []*tools.Tool{tools.NewSearchKnowledge(), tools.NewGetKnowledgeDocument(), tools.NewGetTarget()} {
		require.NoError(t, fx.reg.Register(tl))
	}
	listed := func(b tools.Binding) map[string]bool {
		out := map[string]bool{}
		all, err := fx.reg.ListFor(b)
		require.NoError(t, err)
		for _, tl := range all {
			out[tl.Name] = true
		}
		return out
	}
	checkin, owner := listed(fx.checkin()), listed(fx.goalBinding())
	for tool, args := range map[string]string{
		"search_knowledge":       `{"query":"billing"}`,
		"get_knowledge_document": `{"id":1}`,
	} {
		_, err := fx.reg.CallRead(context.Background(), tool, json.RawMessage(args), fx.checkin())
		var verr *tools.ValidationError
		require.ErrorAs(t, err, &verr, tool)
		assert.Contains(t, verr.Msg, "check-in", tool)
		assert.False(t, checkin[tool], tool)
		assert.True(t, owner[tool], tool)
	}
	assert.True(t, checkin["get_target"])
	assert.True(t, checkin["stop_session"], "the gate is the reads' only")
	_, err := fx.reg.CallRead(context.Background(), "get_target", json.RawMessage(fmt.Sprintf(`{"id":%d}`, fx.goal)), fx.checkin())
	require.NoError(t, err)
}

// TestCheckin_DecisionRefused: a check-in never records the owner's decision,
// even with words the owner did write in the chat.
func TestCheckin_DecisionRefused(t *testing.T) {
	fx := newCheckinFx(t)
	exec(t, fx.d, `INSERT INTO chat_messages (conversation_id, turn_id, role, text, created_at) VALUES (?, 'own', 'user', 'keep task 8 for now', 1)`, fx.conv)
	fx.refused(t, "watchman_decision_record", map[string]any{"decision": "keep task 8", "owner_quote": "keep task 8 for now"},
		ErrCheckinNotAllowed.Error())
	assert.Zero(t, fx.count(`SELECT COUNT(*) FROM session_decisions`))
}

// TestCheckin_StartWithPromptRefused: a check-in starts a session on a target
// only; its brief, folder, agent and parent are not the model's to choose.
func TestCheckin_StartWithPromptRefused(t *testing.T) {
	fx := newCheckinFx(t)
	arm(t, fx.d, "target", fx.goal)
	folders, err := fx.d.WorkbenchFolders(context.Background(), fx.wb, false)
	require.NoError(t, err)
	require.NotEmpty(t, folders)
	for name, args := range map[string]map[string]any{
		"prompt":            {"prompt": "write the billing docs"},
		"target and prompt": {"target_id": fx.goal, "prompt": "write the billing docs"},
		"folder":            {"target_id": fx.goal, "folder": folders[0].Name},
		"agent":             {"target_id": fx.goal, "agent": "claude"},
		"parent":            {"target_id": fx.goal, "parent_session_id": fx.in},
	} {
		t.Run(name, func(t *testing.T) {
			fx.refused(t, "start_project_session", args, "a check-in starts a session on a target only")
		})
	}
	assert.Empty(t, fx.fake.starts)
	assert.Empty(t, fx.fake.startTargets)
}

// TestCheckin_StartFromTargetBuildsBrief: a check-in's start is the drive's
// (watchmanact.StartForCheckin builds the brief and marks the checkout
// unattended, TestStartForCheckin), never the owner's Start; a target not
// handed to Watchman starts nothing; a start that failed is a failed row; a
// restart's checkout is marked unattended too.
func TestCheckin_StartFromTargetBuildsBrief(t *testing.T) {
	fx := newCheckinFx(t)
	child := newTarget(t, fx.d, fx.wb, "feature/billing-ui", "todo")
	exec(t, fx.d, `UPDATE targets SET parent_id = ? WHERE id = ?`, fx.goal, child)
	start := map[string]any{"target_id": child}
	fx.refused(t, "start_project_session", start, fmt.Sprintf("target #%d is not handed to Watchman; report it", child))
	fx.refused(t, "start_project_session", map[string]any{"target_id": fx.other}, "is not under this goal")

	arm(t, fx.d, "target", child)
	rc, err := fx.propose(context.Background(), "start_project_session", start)
	appliedOn(t, rc, err, "handed to Watchman")
	assert.Equal(t, [][2]int64{{fx.wb, child}}, fx.fake.startTargets)
	assert.Empty(t, fx.fake.starts, "not the owner's start")
	assert.Positive(t, resultOf(t, rc).SessionID)

	fx.fake.startErr = errors.New("host closed")
	arm(t, fx.d, "target", fx.goal)
	rc, err = fx.propose(context.Background(), "start_project_session", map[string]any{"target_id": fx.goal})
	require.NoError(t, err)
	assert.Equal(t, "failed", rc.Status)
	assert.Contains(t, rc.Error, "host closed")

	fx.fake.startErr = nil
	rc, err = fx.propose(context.Background(), "restart_session", map[string]any{"session_id": fx.in})
	appliedOn(t, rc, err, "a restart")
	rc, err = fx.callGoal(fx.reg, "restart_session", map[string]any{"session_id": fx.idle})
	appliedOn(t, rc, err, "the owner's restart")
	assert.Equal(t, []bool{true, false}, fx.fake.unattendedStarts)
}

const storeQuestion = `{"questions":[{"id":"a","question":"Which store?","options":[{"label":"SQLite"},{"label":"Files"}]}]}`

// TestCheckin_AnswerParkedWhereTheTwinParks: the twin's own reasons to leave
// an ask to the owner refuse a check-in's answer when it is proposed, so no
// card is filed for it either.
func TestCheckin_AnswerParkedWhereTheTwinParks(t *testing.T) {
	pass := func(context.Context, string) (bool, string, error) { return false, "", nil }
	answer := map[string]any{"answers": []any{map[string]any{"id": "a", "labels": []string{"SQLite"}, "other": ""}}}
	setup := func(t *testing.T, title, payload string, label func(context.Context, string) (bool, string, error)) (*checkinFx, int64) {
		fx := newCheckinFx(t)
		fx.fake.parked = func(id int64, given string) (string, bool, error) {
			return watchmanact.AskParkedForCheckin(context.Background(), watchmanact.AskGateDeps{DB: fx.d, Parked: label}, id, given)
		}
		return fx, fx.questionAsk(t, title, payload)
	}
	for name, tc := range map[string]struct {
		title, payload, want string
		label                func(context.Context, string) (bool, string, error)
	}{
		"hard limit":            {"Run git push origin main now?", storeQuestion, "hard limit", pass},
		"hard limit unchosen":   {"What next?", strings.Replace(storeQuestion, "Files", "git push origin main", 1), "is the owner's: ", pass},
		"parked label":          {"Which store?", storeQuestion, "it spends money", func(context.Context, string) (bool, string, error) { return true, "it spends money", nil }},
		"failed label":          {"Which store?", storeQuestion, "is the owner's: the hard-limit check did not answer", func(context.Context, string) (bool, string, error) { return false, "", errors.New("model down") }},
		"no label":              {"Which store?", storeQuestion, "is the owner's: the hard-limit check did not answer", nil},
		"contract":              {"Which store for docs/inventory/workbench.md?", storeQuestion, "behavior contract", pass},
		"contract in an option": {"Which file?", strings.Replace(storeQuestion, "Files", "docs/inventory/workbench.md", 1), "behavior contract", pass},
	} {
		t.Run(name, func(t *testing.T) {
			fx, ask := setup(t, tc.title, tc.payload, tc.label)
			fx.refused(t, "answer_ask", map[string]any{"ask_id": ask, "answer": answer}, tc.want)
			assert.Zero(t, fx.fake.answers)
			assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM owner_asks WHERE id = ? AND status = 'open'`, ask))
		})
	}
	t.Run("review", func(t *testing.T) {
		fx, ask := setup(t, "Review the export document", `{}`, pass)
		exec(t, fx.d, `UPDATE owner_asks SET kind = ?, doc_path = 'docs/export.md', doc_type = 'other' WHERE id = ?`, asks.KindReview, ask)
		fx.refused(t, "answer_ask", map[string]any{"ask_id": ask, "answer": map[string]any{"verdict": "approved"}}, "Answer this review on the Mac.")
	})
	// The ask is harmless and the answer is not: its words are labelled too.
	spends := func(_ context.Context, text string) (bool, string, error) {
		return strings.Contains(text, "paid plan"), "it spends money", nil
	}
	for name, given := range map[string]map[string]any{
		"other": {"answers": []any{map[string]any{"id": "a", "labels": []string{}, "other": "buy the paid plan"}}},
		"note":  {"answers": []any{map[string]any{"id": "a", "labels": []string{"SQLite"}, "other": ""}}, "note": "and buy the paid plan"},
	} {
		t.Run("only the answer parks: "+name, func(t *testing.T) {
			fx, ask := setup(t, "Which store?", storeQuestion, spends)
			fx.refused(t, "answer_ask", map[string]any{"ask_id": ask, "answer": given}, "it spends money")
			assert.Zero(t, fx.fake.answers)
			rc, err := fx.propose(context.Background(), "answer_ask", map[string]any{"ask_id": ask, "answer": answer})
			appliedOn(t, rc, err, "a harmless answer to the same ask")
		})
	}
	t.Run("a verdict that cannot be read", func(t *testing.T) {
		fx := newCheckinFx(t)
		ask := fx.questionAsk(t, "Which store?", storeQuestion)
		fx.fake.parked = func(int64, string) (string, bool, error) { return "", false, errors.New("disk") }
		_, err := fx.propose(context.Background(), "answer_ask", map[string]any{"ask_id": ask, "answer": answer})
		require.ErrorContains(t, err, "answer refused")
		assert.Zero(t, fx.count(`SELECT COUNT(*) FROM agent_actions`))
	})
	t.Run("parked after the proposal", func(t *testing.T) {
		fx := newCheckinFx(t)
		ask := fx.questionAsk(t, "Which store?", storeQuestion)
		fx.fake.parked = func(int64, string) (string, bool, error) { return "low confidence", len(fx.fake.asked) > 1, nil }
		rc, err := fx.propose(context.Background(), "answer_ask", map[string]any{"ask_id": ask, "answer": answer})
		require.NoError(t, err)
		assert.Equal(t, "failed", rc.Status)
		assert.Zero(t, fx.fake.answers)
	})
	t.Run("not parked", func(t *testing.T) {
		fx, ask := setup(t, "Which store?", storeQuestion, pass)
		rc, err := fx.propose(context.Background(), "answer_ask", map[string]any{"ask_id": ask, "answer": answer})
		appliedOn(t, rc, err, "an ordinary question")
	})
	t.Run("the owner's turn asks no label", func(t *testing.T) {
		fx, ask := setup(t, "Which store?", storeQuestion, nil)
		rc, err := fx.callGoal(fx.reg, "answer_ask", map[string]any{"ask_id": ask, "answer": answer})
		appliedOn(t, rc, err, "the owner's words")
		assert.Empty(t, fx.fake.asked)
	})
}

// TestCheckin_MessageMarkedWatchmans: what a check-in types is marked as the
// Watchman chat's, by either tool and also when the owner approves its card
// later, so an agent never reads it as the owner's go-ahead; a push to main
// that the session then asks for is still the owner's.
func TestCheckin_MessageMarkedWatchmans(t *testing.T) {
	fx := newCheckinFx(t)
	last := func() (text string, armed bool) {
		require.NoError(t, fx.d.QueryRow(`SELECT text, goal_armed FROM session_messages ORDER BY id DESC LIMIT 1`).Scan(&text, &armed))
		return text, armed
	}
	for _, tool := range []string{"message_session", "watchman_agent_line"} {
		rc, err := fx.propose(context.Background(), tool, map[string]any{"session_id": fx.in, "text": "finish the branch " + tool})
		appliedOn(t, rc, err, tool)
		text, armed := last()
		assert.Equal(t, sessionmsg.OwnerChatHeader+"\nfinish the branch "+tool, text)
		assert.True(t, armed, "typed only while the session is still handed over")
	}

	require.NoError(t, fx.reg.SetTrust("watchman_agent_line", tools.SurfaceWatchman, tools.TrustAsk))
	fx.nextSlot()
	rc, err := fx.propose(context.Background(), "watchman_agent_line", map[string]any{"session_id": fx.in, "text": "then the docs"})
	require.NoError(t, err)
	require.Equal(t, "pending", rc.Status)
	_, err = fx.reg.Approve(context.Background(), rc.ActionID, nil)
	require.NoError(t, err)
	row, err := fx.reg.Apply(context.Background(), rc.ActionID)
	require.NoError(t, err)
	require.Equal(t, "applied", row.Status, row.Error)
	text, _ := last()
	assert.Equal(t, sessionmsg.OwnerChatHeader+"\nthen the docs", text)

	limit, hit := watchman.CheckLimits(watchman.PermissionAsk{Tool: "Bash", Summary: "git push origin main",
		WorkbenchFolder: "/repo/acme-web", Cwd: "/repo/acme-web"}, nil)
	assert.True(t, hit, "%v", limit)
}

// TestCheckin_NoDeadlockOnApplyLock: two writes of one check-in turn that both
// take the chat's apply lock run one after another. The bubble's clock makes a
// deadlock the context's deadline, at once.
func TestCheckin_NoDeadlockOnApplyLock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fx := newCheckinFx(t)
		other := newSession(t, fx.d, fx.wb, "billing-api", fx.goal)
		arm(t, fx.d, "session", other)
		fx.running(other, 1)
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		calls := []struct {
			tool string
			args map[string]any
		}{
			{"stop_session", map[string]any{"session_id": other}},
			{"message_session", map[string]any{"session_id": fx.in, "text": "run the billing tests"}},
		}
		got, errs := make([]tools.Receipt, len(calls)), make([]error, len(calls))
		var wg sync.WaitGroup
		for i, c := range calls {
			wg.Add(1)
			go func() {
				defer wg.Done()
				got[i], errs[i] = fx.propose(ctx, c.tool, c.args)
			}()
		}
		wg.Wait()
		for i, c := range calls {
			appliedOn(t, got[i], errs[i], c.tool)
		}
	})
}

// TestCheckin_CheckAskItemsAreSkipped: nobody performed the check, so a
// check-in's answer marks every item skipped with its words as the note, as
// the twin's does; one with no words is refused. The owner's own turn ticks
// what he says.
func TestCheckin_CheckAskItemsAreSkipped(t *testing.T) {
	const payload = `{"checklist":[{"id":"c1","text":"Open the report"},{"id":"c2","text":"Read the totals"}]}`
	ticked := func(note string) map[string]any {
		return map[string]any{"note": note, "checklist": []map[string]any{
			{"id": "c1", "state": "ok"}, {"id": "c2", "state": "ok"}}}
	}
	seed := func(t *testing.T, fx *checkinFx) int64 {
		ask := fx.questionAsk(t, "Check the report", payload)
		exec(t, fx.d, `UPDATE owner_asks SET kind = 'check' WHERE id = ?`, ask)
		return ask
	}
	stored := func(t *testing.T, fx *checkinFx, ask int64) asks.Answer {
		var raw string
		require.NoError(t, fx.d.QueryRow(`SELECT answer FROM owner_asks WHERE id = ?`, ask).Scan(&raw))
		var a asks.Answer
		require.NoError(t, json.Unmarshal([]byte(raw), &a))
		return a
	}
	states := func(a asks.Answer) (out []string) {
		for _, c := range a.Checklist {
			out = append(out, c.ID+" "+c.State)
		}
		return out
	}
	t.Run("a check-in", func(t *testing.T) {
		fx := newCheckinFx(t)
		ask := seed(t, fx)
		fx.refused(t, "answer_ask", map[string]any{"ask_id": ask, "answer": ticked("")}, "needs a note")
		rc, err := fx.propose(context.Background(), "answer_ask", map[string]any{"ask_id": ask, "answer": ticked("The tests cover it")})
		appliedOn(t, rc, err, "answer_ask")
		assert.Contains(t, resultOf(t, rc).Line, "every item is marked skipped")
		got := stored(t, fx, ask)
		assert.Equal(t, []string{"c1 skipped", "c2 skipped"}, states(got))
		assert.Equal(t, "The tests cover it", got.Note)
	})
	t.Run("the owner's turn", func(t *testing.T) {
		fx := newCheckinFx(t)
		ask := seed(t, fx)
		rc, err := fx.callGoal(fx.reg, "answer_ask", map[string]any{"ask_id": ask, "answer": ticked("")})
		appliedOn(t, rc, err, "answer_ask")
		assert.Equal(t, []string{"c1 ok", "c2 ok"}, states(stored(t, fx, ask)))
	})
}

// TestCheckin_TwinAndCheckinOneAnswer: the twin (the daemon's connection) and
// a check-in (its own process) answer one ask: the first stored answer stays,
// the other is told and writes nothing. The owner's answer, given while the
// check-in's is on its way or after one was refused, is the one stored.
func TestCheckin_TwinAndCheckinOneAnswer(t *testing.T) {
	const twins = `{"answers":[{"id":"a","labels":["Files"],"other":""}],"checklist":[],"comments":[],"note":"","verdict":""}`
	answer := map[string]any{"answers": []any{map[string]any{"id": "a", "labels": []string{"SQLite"}, "other": ""}}}
	setup := func(t *testing.T) (fx *checkinFx, ask int64, d2 *db.DB, twin *askanswer.Answerer) {
		fx = newCheckinFx(t)
		ask = fx.questionAsk(t, "Which store?", storeQuestion)
		d2, err := db.Open(fx.file)
		require.NoError(t, err)
		t.Cleanup(func() { d2.Close() })
		return fx, ask, d2, askanswer.New(askanswer.Deps{DB: d2, Sessions: noHost{}})
	}
	stored := func(t *testing.T, fx *checkinFx, ask int64) string {
		var s string
		require.NoError(t, fx.d.QueryRow(`SELECT answer FROM owner_asks WHERE id = ?`, ask).Scan(&s))
		return s
	}
	var twinAnswer asks.Answer
	require.NoError(t, json.Unmarshal([]byte(twins), &twinAnswer))

	t.Run("the twin first", func(t *testing.T) {
		fx, ask, d2, twin := setup(t)
		fx.fake.probe = func(where string) {
			if where != "answer" {
				return
			}
			row, err := d2.GetOwnerAskByID(ask)
			require.NoError(t, err)
			res, err := twin.Answer(context.Background(), askanswer.AnswerRequest{Ask: row, Answer: twinAnswer})
			require.NoError(t, err)
			require.True(t, res.Stored)
		}
		rc, err := fx.propose(context.Background(), "answer_ask", map[string]any{"ask_id": ask, "answer": answer})
		require.NoError(t, err)
		assert.Equal(t, "failed", rc.Status)
		assert.Contains(t, rc.Error, "answered meanwhile")
		assert.Contains(t, stored(t, fx, ask), "Files")
		assert.Zero(t, fx.count(`SELECT COUNT(*) FROM orchestrator_answers`))
		fx.refused(t, "answer_ask", map[string]any{"ask_id": ask, "answer": answer}, "already answered")
	})
	t.Run("the check-in first", func(t *testing.T) {
		fx, ask, d2, twin := setup(t)
		row, err := d2.GetOwnerAskByID(ask) // read while open
		require.NoError(t, err)
		rc, err := fx.propose(context.Background(), "answer_ask", map[string]any{"ask_id": ask, "answer": answer})
		appliedOn(t, rc, err, "the check-in")
		res, err := twin.Answer(context.Background(), askanswer.AnswerRequest{Ask: row, Answer: twinAnswer})
		require.NoError(t, err)
		assert.False(t, res.Stored)
		assert.Contains(t, stored(t, fx, ask), "SQLite")
	})
	// OwnerAskQueries.answer, the Desktop's write.
	const owners = `UPDATE owner_asks SET status = 'answered', answer = ?, answered_at = '2026-12-01T08:00:00Z' WHERE id = ? AND status = 'open'`
	t.Run("the owner on the way", func(t *testing.T) {
		fx, ask, d2, _ := setup(t)
		fx.fake.probe = func(where string) {
			if where == "answer" {
				exec(t, d2, owners, twins, ask)
			}
		}
		rc, err := fx.propose(context.Background(), "answer_ask", map[string]any{"ask_id": ask, "answer": answer})
		require.NoError(t, err)
		assert.Equal(t, "failed", rc.Status)
		assert.Equal(t, twins, stored(t, fx, ask))
	})
	t.Run("the owner after a refusal", func(t *testing.T) {
		fx, ask, d2, _ := setup(t)
		fx.fake.parked = func(int64, string) (string, bool, error) { return "low confidence", true, nil }
		fx.refused(t, "answer_ask", map[string]any{"ask_id": ask, "answer": answer}, "low confidence")
		exec(t, d2, owners, twins, ask)
		assert.Equal(t, twins, stored(t, fx, ask))
	})
}
