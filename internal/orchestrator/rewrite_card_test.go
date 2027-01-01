package orchestrator

import (
	"context"
	"encoding/json"
	"testing"

	"watchtower/internal/tools"
	"watchtower/internal/watchmangoal"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// rewriteFx has a goal of two criteria at revision 1; the judge could not
// check the second.
func rewriteFx(t *testing.T) *checkinFx {
	t.Helper()
	fx := newCheckinFx(t)
	fx.setCriteria(t, 0, "tests pass", "users are happy")
	exec(t, fx.d, `UPDATE watchman_criteria SET uncheckable = 1 WHERE text = 'users are happy'`)
	return fx
}

func (fx *checkinFx) setCriteria(t *testing.T, revision int, criteria ...string) {
	t.Helper()
	_, err := watchmangoal.Set(context.Background(), fx.d, watchmangoal.SetRequest{TargetID: fx.goal, Goal: "ship it", Criteria: criteria, By: "owner_ui",
		Revision: revision})
	require.NoError(t, err)
}

func (fx *checkinFx) rewrite(revision int, criteria ...string) map[string]any {
	return map[string]any{"target_id": fx.goal, "goal": "ship it", "criteria": criteria, "revision": revision}
}

const cardRev = `SELECT rewrite_card_rev FROM watchman_criteria WHERE uncheckable = 1`

func TestRewriteCard_OncePerRevision(t *testing.T) {
	fx := rewriteFx(t)
	const goalSet, again = "watchman_goal_set", "was proposed at this revision already"

	// A card that keeps the text says nothing about it.
	rc, err := fx.propose(context.Background(), goalSet, fx.rewrite(1, "tests pass", "users are happy", "docs written"))
	require.NoError(t, err)
	require.Equal(t, "pending", rc.Status)
	assert.Equal(t, 0, fx.count(cardRev))
	fx.nextSlot()

	rc, err = fx.propose(context.Background(), goalSet, fx.rewrite(1, "tests pass", "the survey is sent"))
	require.NoError(t, err)
	require.Equal(t, "pending", rc.Status)
	assert.Equal(t, 1, fx.count(cardRev), "the revision the card was filed for")

	fx.nextSlot()
	fx.refused(t, goalSet, fx.rewrite(1, "tests pass", "the survey is answered"), again)
	_, err = fx.reg.Reject(rc.ActionID)
	require.NoError(t, err)
	fx.refused(t, goalSet, fx.rewrite(1, "tests pass", "the survey is answered"), again)
	fx.refused(t, goalSet, fx.rewrite(1, "tests pass"), again)
	rc, err = fx.propose(context.Background(), goalSet, fx.rewrite(1, "tests pass", "users are happy", "the README has a section"))
	require.NoError(t, err, "another change may still be proposed")
	require.Equal(t, "pending", rc.Status)

	// The owner asks for another in the chat: never refused.
	exec(t, fx.d, `UPDATE tool_trust SET trust = 'ask' WHERE tool = ?`, goalSet)
	rc = fx.ownerRewrite(t, fx.rewrite(1, "tests pass", "the survey is answered"))
	require.Equal(t, "pending", rc.Status)

	// An edit makes a new revision; the text the judge could not check stays.
	fx.nextSlot()
	fx.setCriteria(t, 1, "tests pass", "users are happy", "docs written")
	rc, err = fx.propose(context.Background(), goalSet, fx.rewrite(2, "tests pass", "the survey is sent", "docs written"))
	require.NoError(t, err)
	require.Equal(t, "pending", rc.Status)
	assert.Equal(t, 2, fx.count(cardRev))
}

// A card the owner asked for in the chat counts: a check-in files no second,
// neither while it waits nor after it is declined.
func TestRewriteCard_OwnersCardCounts(t *testing.T) {
	fx := rewriteFx(t)
	exec(t, fx.d, `UPDATE tool_trust SET trust = 'ask' WHERE tool = 'watchman_goal_set'`)
	rc := fx.ownerRewrite(t, fx.rewrite(1, "tests pass", "the survey is sent"))
	require.Equal(t, "pending", rc.Status)
	const again = "was proposed at this revision already"
	fx.refused(t, "watchman_goal_set", fx.rewrite(1, "tests pass", "the survey is answered"), again)
	_, err := fx.reg.Reject(rc.ActionID)
	require.NoError(t, err)
	fx.refused(t, "watchman_goal_set", fx.rewrite(1, "tests pass", "the survey is answered"), again)
}

// An owner's card that is being applied counts as well; one whose approval
// failed changed nothing, so a check-in may propose a text again.
func TestRewriteCard_OwnersApprovedCardCounts(t *testing.T) {
	const goalSet = "watchman_goal_set"
	fx := rewriteFx(t)
	exec(t, fx.d, `UPDATE tool_trust SET trust = 'ask' WHERE tool = ?`, goalSet)
	rc := fx.ownerRewrite(t, fx.rewrite(1, "tests pass", "the survey is sent"))
	for _, status := range []string{"approved", "executing"} {
		exec(t, fx.d, `UPDATE agent_actions SET status = ? WHERE id = ?`, status, rc.ActionID)
		fx.refused(t, goalSet, fx.rewrite(1, "tests pass", "the survey is answered"), "was proposed at this revision already")
	}
	exec(t, fx.d, `UPDATE agent_actions SET status = 'failed' WHERE id = ?`, rc.ActionID)
	got, err := fx.propose(context.Background(), goalSet, fx.rewrite(1, "tests pass", "the survey is answered"))
	require.NoError(t, err)
	assert.Equal(t, "pending", got.Status)
}

// ownerRewrite is a goal rewrite in the owner's own turn.
func (fx *checkinFx) ownerRewrite(t *testing.T, args map[string]any) tools.Receipt {
	t.Helper()
	args["reason"] = "the owner asked"
	raw, err := json.Marshal(args)
	require.NoError(t, err)
	b := fx.goalBinding()
	b.TurnGate = WatchmanTurnGate(Access{Origin: OriginMac})
	rc, err := fx.reg.Propose(context.Background(), "watchman_goal_set", raw, b)
	require.NoError(t, err)
	return rc
}

// The card and its mark are one transaction: a mark that fails leaves no card,
// so the next run files it.
func TestRewriteCard_FiledWithItsMark(t *testing.T) {
	fx := rewriteFx(t)
	exec(t, fx.d, `CREATE TRIGGER no_mark BEFORE UPDATE OF rewrite_card_rev ON watchman_criteria BEGIN SELECT RAISE(ABORT, 'no disk'); END`)
	_, err := fx.propose(context.Background(), "watchman_goal_set", fx.rewrite(1, "tests pass", "the survey is sent"))
	require.Error(t, err)
	assert.Equal(t, 0, fx.count(`SELECT COUNT(*) FROM agent_actions`))
	exec(t, fx.d, `DROP TRIGGER no_mark`)
	rc, err := fx.propose(context.Background(), "watchman_goal_set", fx.rewrite(1, "tests pass", "the survey is sent"))
	require.NoError(t, err)
	assert.Equal(t, "pending", rc.Status)
	assert.Equal(t, 1, fx.count(cardRev))
}
