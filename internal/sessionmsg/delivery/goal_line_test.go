package delivery

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/hub/actions/handlers"
	"watchtower/internal/sessionmsg"
)

// goalWorld is a world with goal target, a sub-target under it and session
// to working on the sub-target, handed to Watchman.
type goalWorld struct {
	*world
	goal, other, to int64
	live            sessionmsg.LiveFunc
}

func newGoalWorld(t *testing.T) goalWorld {
	t.Helper()
	w := newWorld(t)
	target := func(text string, parent int64) int64 {
		id, err := w.d.CreateTarget(db.Target{Text: text, Status: "in_progress", Priority: "high", Ownership: "mine",
			SourceType: "manual", WorkbenchID: sql.NullInt64{Int64: w.wb, Valid: true},
			ParentID: sql.NullInt64{Int64: parent, Valid: parent != 0}})
		require.NoError(t, err)
		return id
	}
	g := goalWorld{world: w}
	g.goal = target("Ship billing", 0)
	sub := target("Billing tests", g.goal)
	g.other = target("Ship search", 0)
	g.to = w.session(t, "Worker", "waiting", 0)
	g.moveTo(t, sub)
	_, err := w.d.ArmWatchman(db.WatchmanArming{Scope: "session", RefID: g.to, ArmedAt: time.Now().UTC(), ArmedBy: "desktop"})
	require.NoError(t, err)
	w.port.setRun(g.to, runStart, true)
	g.live = func(_ context.Context, id int64) (bool, error) { return id == g.to, nil }
	return g
}

func (g goalWorld) moveTo(t *testing.T, target int64) {
	t.Helper()
	_, err := g.d.Exec(`UPDATE terminal_sessions SET target_id = ? WHERE id = ?`, target, g.to)
	require.NoError(t, err)
}

func (g goalWorld) takeBack(t *testing.T) {
	t.Helper()
	_, err := g.d.DeleteWatchmanArming("session", g.to)
	require.NoError(t, err)
}

// TestGoalLine_TypedWhileStillTheGoals: a goal chat's line, the session still
// handed over on the goal (agent_line) or in its tree (message_session), is
// typed as any other.
func TestGoalLine_TypedWhileStillTheGoals(t *testing.T) {
	for name, send := range map[string]func(g goalWorld) (int64, string, error){
		"agent_line": func(g goalWorld) (int64, string, error) {
			return sessionmsg.SendOwnerLine(t.Context(), g.d, g.live, g.wb, g.to, "run the billing tests",
				sessionmsg.Goal{TargetID: g.goal, Armed: true})
		},
		"message_session": func(g goalWorld) (int64, string, error) {
			return sessionmsg.SendFromOwnerChat(t.Context(), g.d, g.live, g.wb, g.to, "run the billing tests",
				sessionmsg.Goal{TargetID: g.goal})
		},
	} {
		t.Run(name, func(t *testing.T) {
			g := newGoalWorld(t)
			id, _, err := send(g)
			require.NoError(t, err)
			g.del.Tick(t.Context())
			assert.Equal(t, "delivered", g.row(t, id).state)
			require.Len(t, g.port.checks, 1)
			assert.True(t, g.port.checks[0].Fresh, "a line still the goal's is submitted")
			assert.True(t, g.port.deliveries()[0].NeverHold, "the host asks nobody about the goal again")
		})
	}
}

// TestGoalLine_TakenBackFails: the owner took the session back after the
// agent_line was queued — the line fails, nothing is typed.
func TestGoalLine_TakenBackFails(t *testing.T) {
	g := newGoalWorld(t)
	id, _, err := sessionmsg.SendOwnerLine(t.Context(), g.d, g.live, g.wb, g.to, "run the billing tests",
		sessionmsg.Goal{TargetID: g.goal, Armed: true})
	require.NoError(t, err)
	g.takeBack(t)
	g.del.Tick(t.Context())
	assert.Equal(t, row{state: "failed", reason: sessionmsg.ReasonLeftGoal}, g.row(t, id))
	assert.Empty(t, g.port.deliveries(), "nothing typed")
	queued, err := g.d.QueuedSessionMessages(t.Context())
	require.NoError(t, err)
	assert.Empty(t, queued, "no failure line: the owner's chat row has no sender")
}

// TestGoalLine_TakenBackWhileHeldOverPromptFails: a line waiting on text in
// the prompt fails when the session is taken back, not once the text goes —
// handed over again meanwhile, it would type the revoked line.
func TestGoalLine_TakenBackWhileHeldOverPromptFails(t *testing.T) {
	g := newGoalWorld(t)
	g.port.prompt = func(context.Context) (bool, bool, error) { return true, true, nil }
	g.port.outcomes = []handlers.DeliverResult{heldOverText}
	id, _, err := sessionmsg.SendOwnerLine(t.Context(), g.d, g.live, g.wb, g.to, "run the billing tests",
		sessionmsg.Goal{TargetID: g.goal, Armed: true})
	require.NoError(t, err)
	g.del.Tick(t.Context())
	g.del.Tick(t.Context())
	require.Equal(t, "queued", g.row(t, id).state)
	g.takeBack(t)
	g.del.Tick(t.Context())
	assert.Equal(t, row{state: "failed", reason: sessionmsg.ReasonLeftGoal}, g.row(t, id))
	assert.Len(t, g.port.deliveries(), 1)
}

// TestGoalLine_MovedToAnotherGoalFails: a message_session line whose session
// was re-bound to another goal's target fails; still armed is not enough for
// a tree-scoped row.
func TestGoalLine_MovedToAnotherGoalFails(t *testing.T) {
	g := newGoalWorld(t)
	id, _, err := sessionmsg.SendFromOwnerChat(t.Context(), g.d, g.live, g.wb, g.to, "and the lint",
		sessionmsg.Goal{TargetID: g.goal})
	require.NoError(t, err)
	g.moveTo(t, g.other)
	g.del.Tick(t.Context())
	assert.Equal(t, row{state: "failed", reason: sessionmsg.ReasonLeftGoal}, g.row(t, id))
	assert.Empty(t, g.port.deliveries())
}

// TestGoalLine_TakenBackBeforeTheClaimFails: a take-back that commits after
// the deliverer's earlier reads and right before the claim still fails the
// line: the claim reads the goal scope in its own transaction.
func TestGoalLine_TakenBackBeforeTheClaimFails(t *testing.T) {
	for name, send := range map[string]func(g goalWorld) (int64, string, error){
		"agent_line": func(g goalWorld) (int64, string, error) {
			return sessionmsg.SendOwnerLine(t.Context(), g.d, g.live, g.wb, g.to, "run the billing tests",
				sessionmsg.Goal{TargetID: g.goal, Armed: true})
		},
		"message_session": func(g goalWorld) (int64, string, error) {
			return sessionmsg.SendFromOwnerChat(t.Context(), g.d, g.live, g.wb, g.to, "run the billing tests",
				sessionmsg.Goal{TargetID: g.goal})
		},
	} {
		t.Run(name, func(t *testing.T) {
			g := newGoalWorld(t)
			id, _, err := send(g)
			require.NoError(t, err)
			g.del.beforeClaim = func() {
				if name == "agent_line" {
					g.takeBack(t)
				} else {
					g.moveTo(t, g.other)
				}
			}
			g.del.Tick(t.Context())
			assert.Equal(t, row{state: "failed", reason: sessionmsg.ReasonLeftGoal}, g.row(t, id))
			assert.Empty(t, g.port.deliveries(), "nothing typed")
		})
	}
}

// TestGoalLine_TakenBackDuringPasteNotSubmitted: a take-back between the
// claim and the paste's check leaves the text typed but never submitted, and
// the row settles as typed_not_submitted.
func TestGoalLine_TakenBackDuringPasteNotSubmitted(t *testing.T) {
	g := newGoalWorld(t)
	id, _, err := sessionmsg.SendOwnerLine(t.Context(), g.d, g.live, g.wb, g.to, "run the billing tests",
		sessionmsg.Goal{TargetID: g.goal, Armed: true})
	require.NoError(t, err)
	g.port.hostRule = true
	g.port.onPaste = func() { g.takeBack(t) }
	g.del.Tick(t.Context())
	require.Len(t, g.port.checks, 1)
	assert.False(t, g.port.checks[0].Fresh, "the Return is not pressed for a session no longer the goal's")
	assert.Equal(t, row{state: "delivered", reason: db.SessionMessageTypedNotSubmitted}, g.row(t, id))
}

// TestGoalLine_PasteCheckReadFailsClosed: a goal lookup that fails at the
// paste leaves the text typed, not submitted, and is logged.
func TestGoalLine_PasteCheckReadFailsClosed(t *testing.T) {
	g := newGoalWorld(t)
	id, _, err := sessionmsg.SendOwnerLine(t.Context(), g.d, g.live, g.wb, g.to, "run the billing tests",
		sessionmsg.Goal{TargetID: g.goal, Armed: true})
	require.NoError(t, err)
	var logged []string
	g.del.Log = func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }
	g.port.hostRule = true
	g.port.onPaste = func() { require.NoError(t, g.d.Close()) }
	g.del.Tick(t.Context())
	require.Len(t, g.port.checks, 1)
	assert.False(t, g.port.checks[0].Fresh)
	assert.True(t, slices.ContainsFunc(logged, func(l string) bool {
		return strings.Contains(l, fmt.Sprintf("message %d: re-checking its goal at the paste", id))
	}), "logged: %q", logged)
}

// TestGoalLine_ConsoleRowUnchecked: a console row (no goal) is typed to a
// session in no goal at all, as before.
func TestGoalLine_ConsoleRowUnchecked(t *testing.T) {
	g := newGoalWorld(t)
	g.takeBack(t)
	g.moveTo(t, g.other)
	id, _, err := sessionmsg.SendFromOwnerChat(t.Context(), g.d, g.live, g.wb, g.to, "run the billing tests", sessionmsg.Goal{})
	require.NoError(t, err)
	g.del.Tick(t.Context())
	assert.Equal(t, "delivered", g.row(t, id).state)
	require.Len(t, g.port.checks, 1)
	assert.True(t, g.port.checks[0].Fresh)
}

// TestGoalLine_OpenToolCallIsNotHandedToTheHold: the host cannot ask whether
// the session is still the goal's when the call ends, so a goal line's Return
// is never held: it stays typed. A line of no goal is held.
func TestGoalLine_OpenToolCallIsNotHandedToTheHold(t *testing.T) {
	for name, goal := range map[string]bool{"a goal's line": true, "a line of no goal": false} {
		t.Run(name, func(t *testing.T) {
			g := newGoalWorld(t)
			line := sessionmsg.Goal{}
			if goal {
				line.TargetID = g.goal
			}
			_, _, err := sessionmsg.SendFromOwnerChat(t.Context(), g.d, g.live, g.wb, g.to, "run the billing tests", line)
			require.NoError(t, err)
			g.port.onPaste = func() {
				require.NoError(t, g.d.ApplyToolChange(g.to, db.ToolChange{Op: db.ToolOpen, Conversation: "a", Step: "1"}, time.Now()))
			}
			g.del.Tick(t.Context())
			require.Len(t, g.port.checks, 1)
			check := g.port.checks[0]
			assert.True(t, check.Fresh)
			assert.False(t, check.CanSubmit)
			assert.Equal(t, !goal, check.ToolOpen)
			assert.Equal(t, goal, g.port.deliveries()[0].NeverHold)
		})
	}
}
