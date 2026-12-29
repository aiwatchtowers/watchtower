package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	"watchtower/internal/sessionmsg"
	"watchtower/internal/tools"
	"watchtower/internal/watchman"
	"watchtower/internal/watchmanact"
	"watchtower/internal/watchmangoal"
)

const checkinTurn = "c1"

// checkinFx is goalFx with a check-in turn on the goal chat: in is handed to
// Watchman, idle is a running session of the same tree that is not.
type checkinFx struct {
	*goalFx
	idle int64
}

func newCheckinFx(t *testing.T) *checkinFx {
	t.Helper()
	fx := &checkinFx{goalFx: newGoalFx(t)}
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
	b.TurnGate = CheckinGate(a, fx.d, checkinTurn)
	b.CardOnly, b.ReadGate = a.CardOnly, CheckinReadGate(a)
	b.Unattended = true
	return b
}

func (fx *checkinFx) propose(ctx context.Context, tool string, args map[string]any) (tools.Receipt, error) {
	args["reason"] = "the check-in found it"
	raw, err := json.Marshal(args)
	if err != nil {
		return tools.Receipt{}, err
	}
	return fx.reg.Propose(ctx, tool, raw, fx.checkin())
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

// TestCheckinGate_FailsClosed: a budget that cannot be read refuses.
func TestCheckinGate_FailsClosed(t *testing.T) {
	fx := newCheckinFx(t)
	gate := CheckinGate(ParseAccess(OriginWatchman, ""), fx.d, checkinTurn)
	require.NoError(t, gate("stop_session", nil))
	require.ErrorIs(t, gate("send_slack_message", nil), ErrCheckinNotAllowed)
	exec(t, fx.d, `ALTER TABLE agent_actions RENAME TO agent_actions_gone`)
	require.Error(t, gate("stop_session", nil))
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
	rc, err = fx.propose(context.Background(), "start_project_session", start)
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
		fx.fake.parked = func(id int64) (string, bool, error) {
			return watchmanact.AskParkedForCheckin(context.Background(), watchmanact.AskGateDeps{DB: fx.d, Parked: label}, id)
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
		"failed label":          {"Which store?", storeQuestion, "is the owner's: ", func(context.Context, string) (bool, string, error) { return false, "", errors.New("model down") }},
		"no label":              {"Which store?", storeQuestion, "is the owner's: ", nil},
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
	t.Run("a verdict that cannot be read", func(t *testing.T) {
		fx := newCheckinFx(t)
		ask := fx.questionAsk(t, "Which store?", storeQuestion)
		fx.fake.parked = func(int64) (string, bool, error) { return "", false, errors.New("disk") }
		_, err := fx.propose(context.Background(), "answer_ask", map[string]any{"ask_id": ask, "answer": answer})
		require.ErrorContains(t, err, "answer refused")
		assert.Zero(t, fx.count(`SELECT COUNT(*) FROM agent_actions`))
	})
	t.Run("parked after the proposal", func(t *testing.T) {
		fx := newCheckinFx(t)
		ask := fx.questionAsk(t, "Which store?", storeQuestion)
		fx.fake.parked = func(int64) (string, bool, error) { return "low confidence", len(fx.fake.asked) > 1, nil }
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
		fx.fake.parked = func(int64) (string, bool, error) { return "low confidence", true, nil }
		fx.refused(t, "answer_ask", map[string]any{"ask_id": ask, "answer": answer}, "low confidence")
		exec(t, d2, owners, twins, ask)
		assert.Equal(t, twins, stored(t, fx, ask))
	})
}
