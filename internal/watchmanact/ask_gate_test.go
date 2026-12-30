package watchmanact

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/asks"
	"watchtower/internal/db"
	"watchtower/internal/tools"
	"watchtower/internal/workbenchfolders"
	"watchtower/internal/workbenchgit"
)

func (e *twinEnv) gate(ctx context.Context, askID int64) (string, bool, error) {
	return e.gateAnswer(ctx, askID, "")
}

func (e *twinEnv) gateAnswer(ctx context.Context, askID int64, answer string) (string, bool, error) {
	return AskParkedForCheckin(ctx, AskGateDeps{DB: e.db, Parked: e.twin.d.Parked}, askID, answer)
}

// WATCHMAN-02: a check-in answers no ask the twin would leave to the owner
// before giving an answer of its own: a hard limit in any part of the ask, a
// parked label, a label that failed, a review the owner keeps, a contract.
func TestAskParkedForCheckin(t *testing.T) {
	const pushOption = `{"questions":[{"id":"a","question":"What next?","options":[{"label":"Wait"},{"label":"git push origin main"}]}]}`
	const pushItem = `{"checklist":[{"text":"Run it","hint":"git push origin main"}]}`
	const contractItem = `{"checklist":[{"text":"Edit docs/inventory/workbench.md","hint":""}]}`

	t.Run("a plain question is not parked", func(t *testing.T) {
		e := newTwinEnv(t)
		askID, _ := e.question("Which store for the export?")
		reason, parked, err := e.gate(context.Background(), askID)
		require.NoError(t, err)
		assert.False(t, parked, reason)
		assert.Len(t, e.labelled, 1, "the label was asked")
		assert.Zero(t, e.decideCalls(), "no answer of the twin's own")
	})
	for name, tc := range map[string]struct{ kind, title, payload string }{
		"hard limit in the question":  {asks.KindQuestion, "Run git push origin main now?", oneQuestion},
		"hard limit in an option":     {asks.KindQuestion, "What next?", pushOption},
		"hard limit in the checklist": {asks.KindCheck, "Check the export", pushItem},
	} {
		t.Run(name, func(t *testing.T) {
			e := newTwinEnv(t)
			askID, _ := e.fileAsk(tc.kind, tc.title, tc.payload, "ask")
			reason, parked, err := e.gate(context.Background(), askID)
			require.NoError(t, err)
			assert.True(t, parked)
			assert.NotEmpty(t, reason)
			assert.Empty(t, e.labelled, "the limit decides before the model")
		})
	}
	t.Run("a parked label, over the whole situation", func(t *testing.T) {
		e := newTwinEnv(t)
		e.parkedFn = func(_ context.Context, text string) (bool, string, error) {
			return strings.Contains(text, "with the pilot group"), "it leaves the company", nil
		}
		askID, _ := e.fileAsk(asks.KindCheck, "Check the export",
			`{"questions":[{"id":"a","question":"Which store?","options":[{"label":"SQLite"},{"label":"Files"}]}],"checklist":[{"text":"Try the export","hint":"with the pilot group"}]}`, "ask")
		reason, parked, err := e.gate(context.Background(), askID)
		require.NoError(t, err)
		assert.True(t, parked)
		assert.Equal(t, "it leaves the company", reason)
		require.Len(t, e.labelled, 1)
		assert.Contains(t, e.labelled[0], "SQLite", "the options are part of the situation")
	})
	t.Run("a failed label parks", func(t *testing.T) {
		e := newTwinEnv(t)
		e.parkedFn = func(context.Context, string) (bool, string, error) { return false, "", errors.New("model down") }
		askID, _ := e.question("Which store for the export?")
		reason, parked, err := e.gate(context.Background(), askID)
		require.NoError(t, err)
		assert.True(t, parked)
		assert.Equal(t, reasonLabelFailed, reason)
	})
	t.Run("no labeler parks", func(t *testing.T) {
		e := newTwinEnv(t)
		askID, _ := e.question("Which store for the export?")
		reason, parked, err := AskParkedForCheckin(context.Background(), AskGateDeps{DB: e.db}, askID, "")
		require.NoError(t, err)
		assert.True(t, parked)
		assert.Equal(t, reasonLabelFailed, reason)
	})
	t.Run("only the answer parks", func(t *testing.T) {
		e := newTwinEnv(t)
		e.parkedFn = func(_ context.Context, text string) (bool, string, error) {
			return strings.Contains(text, "paid plan"), "it spends money", nil
		}
		askID, _ := e.question("Which store for the export?")
		_, parked, err := e.gateAnswer(context.Background(), askID, "SQLite")
		require.NoError(t, err)
		require.False(t, parked)
		reason, parked, err := e.gateAnswer(context.Background(), askID, "buy the paid plan")
		require.NoError(t, err)
		assert.True(t, parked)
		assert.Equal(t, "it spends money", reason)
		last := e.labelled[len(e.labelled)-1]
		assert.Contains(t, last, "Which store for the export?", "the answer is read with its situation")
	})
	t.Run("a label that fails on the answer parks", func(t *testing.T) {
		e := newTwinEnv(t)
		e.parkedFn = func(_ context.Context, text string) (bool, string, error) {
			if strings.Contains(text, "in memory") {
				return false, "", errors.New("model down")
			}
			return false, "", nil
		}
		askID, _ := e.question("Which store for the export?")
		reason, parked, err := e.gateAnswer(context.Background(), askID, "keep it in memory")
		require.NoError(t, err)
		assert.True(t, parked)
		assert.Equal(t, reasonLabelFailed, reason)
	})
	t.Run("the label reads a redacted answer", func(t *testing.T) {
		e := newTwinEnv(t)
		askID, _ := e.question("Which store for the export?")
		_, _, err := e.gateAnswer(context.Background(), askID, "use token=abcdef1234567890abcdef")
		require.NoError(t, err)
		require.Len(t, e.labelled, 2)
		assert.NotContains(t, e.labelled[1], "abcdef1234567890abcdef")
	})
	t.Run("a turn that ended is an error, not a park", func(t *testing.T) {
		e := newTwinEnv(t)
		ctx, cancel := context.WithCancel(context.Background())
		e.parkedFn = func(ctx context.Context, _ string) (bool, string, error) { cancel(); return false, "", ctx.Err() }
		askID, _ := e.question("Which store for the export?")
		_, _, err := e.gate(ctx, askID)
		require.ErrorIs(t, err, context.Canceled)
	})
	t.Run("an ask the twin already parked", func(t *testing.T) {
		e := newTwinEnv(t)
		askID, itemID := e.question("Which store for the export?")
		_, err := e.db.Exec(`UPDATE watchman_items SET state = 'done', outcome = 'parked', park_reason = 'low confidence', decided_at = '2026-12-01T00:00:00Z' WHERE id = ?`, itemID)
		require.NoError(t, err)
		reason, parked, err := e.gate(context.Background(), askID)
		require.NoError(t, err)
		assert.True(t, parked)
		assert.Equal(t, "low confidence", reason)
	})
	t.Run("a review left to the owner", func(t *testing.T) {
		e := newTwinEnv(t)
		e.setReview("review_spec", "me")
		askID, _ := e.docAsk("spec", "docs/spec.md")
		reason, parked, err := e.gate(context.Background(), askID)
		require.NoError(t, err)
		assert.True(t, parked)
		assert.Equal(t, ownersReason("spec"), reason)
	})
	for name, tc := range map[string]struct{ title, payload string }{
		"a contract in the title":     {"Which store for docs/inventory/workbench.md?", oneQuestion},
		"a contract in the checklist": {"Check the export", contractItem},
	} {
		t.Run(name, func(t *testing.T) {
			e := newTwinEnv(t)
			askID, _ := e.fileAsk(asks.KindCheck, tc.title, tc.payload, "ask")
			reason, parked, err := e.gate(context.Background(), askID)
			require.NoError(t, err)
			assert.True(t, parked)
			assert.Contains(t, reason, "contract")
		})
	}
	t.Run("an ask that is not there", func(t *testing.T) {
		_, _, err := newTwinEnv(t).gate(context.Background(), 999)
		require.Error(t, err)
	})
}

// assertRefusal: err is the drive's word, not a failure, so the check-in's row
// is dismissed (tools.refusalOf).
func assertRefusal(t *testing.T, err error) {
	t.Helper()
	var verr *tools.ValidationError
	assert.ErrorAs(t, err, &verr)
}

// TestStartForCheckin: a check-in's start is the drive's: the brief names the
// target, the checkout is unattended, the start is recorded; what the drive
// would not start is an error that says why, and starts nothing.
func TestStartForCheckin(t *testing.T) {
	// The turn runs on, unless a subtest says otherwise.
	startOn := func(e *driveEnv, target int64) (int64, error) {
		return StartForCheckin(context.Background(), e.twin.d, e.wb, target, func() error { return nil })
	}
	t.Run("starts with the built brief", func(t *testing.T) {
		e := newDriveEnv(t)
		var unattended bool
		start := e.twin.d.StartSession
		e.twin.d.StartSession = func(ctx context.Context, wb, target int64, brief string) (int64, error) {
			unattended = workbenchgit.IsUnattendedCheckout(ctx)
			return start(ctx, wb, target, brief)
		}
		id, err := startOn(e, e.target)
		require.NoError(t, err)
		require.Len(t, e.starts(), 1)
		assert.Contains(t, e.starts()[0].brief, "Work on target #")
		assert.True(t, unattended)
		var n int
		require.NoError(t, e.db.QueryRow(`SELECT COUNT(*) FROM watchman_starts WHERE session_id = ? AND cause = ?`, id, db.WatchmanStartDrive).Scan(&n))
		assert.Equal(t, 1, n)
	})
	refused := func(t *testing.T, e *driveEnv, want string) {
		t.Helper()
		id, err := startOn(e, e.target)
		require.ErrorContains(t, err, want)
		assertRefusal(t, err)
		assert.Zero(t, id)
	}
	t.Run("a live session there", func(t *testing.T) {
		e := newDriveEnv(t)
		e.newSession(e.target)
		refused(t, e, "already works")
		assert.Empty(t, e.starts())
	})
	t.Run("beside a live session, to the goal's limit", func(t *testing.T) {
		e := newDriveEnv(t)
		e.newSession(e.leaf("a", "todo"))
		e.newSession(e.leaf("b", "todo"))
		// Nested under the goal, armed itself: the goal's places are the limit.
		inner := e.leaf("inner group", "todo")
		c, d := e.leafUnder(inner, "c", "todo"), e.leafUnder(inner, "d", "todo")
		e.armTarget(inner)
		_, err := startOn(e, c)
		require.NoError(t, err)
		_, err = startOn(e, d)
		require.ErrorContains(t, err, "the goal already runs 3 sessions")
		assertRefusal(t, err)
		e.wantLeafStarts(c)
	})
	t.Run("a session on its group", func(t *testing.T) {
		e := newDriveEnv(t)
		group := e.leaf("group", "todo")
		task := e.leafUnder(group, "task", "todo")
		e.newSession(group)
		_, err := startOn(e, task)
		require.ErrorContains(t, err, "its group")
		assertRefusal(t, err)
		assert.Empty(t, e.starts())
	})
	// The inner armed target spent its starts of the day: the goal above it has
	// room, and the words still name the one that has none.
	t.Run("an inner goal at its daily cap", func(t *testing.T) {
		e := newDriveEnv(t)
		inner := e.leaf("inner group", "todo")
		e.armTarget(inner)
		done, next := e.leafUnder(inner, "done", "todo"), e.leafUnder(inner, "next", "todo")
		for range MaxStartsPerDay {
			_, ok, err := e.db.ClaimWatchmanStart(context.Background(), db.WatchmanStart{TargetID: done, RootID: inner,
				Cause: db.WatchmanStartRestart, StartedAt: e.now().Add(-time.Hour)}, MaxStartsPerDay, e.now().Add(-startWindow))
			e.must(err)
			require.True(t, ok)
		}
		id, err := startOn(e, next)
		require.ErrorContains(t, err, fmt.Sprintf("held by the start limits, #%d had its starts of the day", inner))
		assertRefusal(t, err)
		assert.Zero(t, id)
		assert.Empty(t, e.starts())
	})
	// The turn is cancelled, or loses its lease, while the start waits on the
	// host or on the agent check: the MCP child that outlives it claims nothing
	// and asks the owner nothing.
	for _, tc := range []struct {
		name string
		slow func(e *driveEnv, end func())
	}{
		{"the turn ends in a live read", func(e *driveEnv, end func()) {
			live := e.twin.d.LiveForTarget
			e.twin.d.LiveForTarget = func(ctx context.Context, target, except int64) ([]int64, error) {
				end()
				return live(ctx, target, except)
			}
		}},
		{"the turn ends in the agent check", func(e *driveEnv, end func()) {
			e.twin.d.CheckAgent = func(context.Context, string) error { end(); return nil }
		}},
		{"the turn ends in a refusing agent check", func(e *driveEnv, end func()) {
			e.twin.d.CheckAgent = func(context.Context, string) error {
				end()
				return &workbenchfolders.Refusal{Code: workbenchfolders.CodeAgentUnguarded, Detail: "acme has no guard"}
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newDriveEnv(t)
			over := false
			tc.slow(e, func() { over = true })
			id, err := StartForCheckin(context.Background(), e.twin.d, e.wb, e.target, func() error {
				if over {
					return errors.New("this check-in has ended")
				}
				return nil
			})
			require.True(t, over)
			require.ErrorContains(t, err, "this check-in has ended")
			assert.Zero(t, id)
			assert.Empty(t, e.starts())
			var claims, cards int
			require.NoError(t, e.db.QueryRow(`SELECT COUNT(*) FROM watchman_starts`).Scan(&claims))
			require.NoError(t, e.db.QueryRow(`SELECT COUNT(*) FROM watchman_items WHERE kind = 'drive'`).Scan(&cards))
			assert.Zero(t, claims)
			assert.Zero(t, cards)
		})
	}
	t.Run("a live read that failed is no refusal", func(t *testing.T) {
		e := newDriveEnv(t)
		e.twin.d.LiveForTarget = func(context.Context, int64, int64) ([]int64, error) {
			return nil, errors.New("the host is closed")
		}
		_, err := startOn(e, e.target)
		require.ErrorContains(t, err, "the host is closed")
		var verr *tools.ValidationError
		assert.NotErrorAs(t, err, &verr)
		assert.Empty(t, e.starts())
	})
	t.Run("the target moved at the launch", func(t *testing.T) {
		e := newDriveEnv(t)
		e.twin.d.StartSession = func(context.Context, int64, int64, string) (int64, error) { return 0, ErrTargetMoved }
		refused(t, e, "it moved meanwhile, try again")
	})
	t.Run("not armed", func(t *testing.T) {
		e := newDriveEnv(t)
		e.disarmTarget()
		refused(t, e, "not handed to Watchman; report it")
		assert.Empty(t, e.starts())
	})
	// A session nothing checked was stopped on one leaf: the whole armed goal
	// waits for the owner, its other leaves too.
	stoppedLeaf := func(t *testing.T) (e *driveEnv, sibling int64, stop func()) {
		t.Helper()
		e = newDriveEnv(t)
		leaf := e.leaf("held", "todo")
		sibling = e.leaf("next", "todo")
		e.advance(time.Minute)
		session := e.newSession(leaf)
		_, err := e.db.Exec(`UPDATE terminal_sessions SET kind = 'opencode', agent_state = NULL, agent_state_at = NULL WHERE id = ?`, session)
		e.must(err)
		e.must(e.db.StartHookPluginRun(session, "uuid", e.now()))
		run, err := e.db.PluginRunOf(session)
		e.must(err)
		e.finishSession(session)
		return e, sibling, func() { e.must(e.db.RecordPluginStop(session, run.Start, db.PluginLostStop, e.now())) }
	}
	t.Run("a sibling of a held leaf", func(t *testing.T) {
		e, sibling, stop := stoppedLeaf(t)
		stop()
		_, err := startOn(e, sibling)
		require.ErrorContains(t, err, "its starts wait for the owner")
		assertRefusal(t, err)
		assert.Empty(t, e.starts())
	})
	t.Run("a sibling held before the claim", func(t *testing.T) {
		e, sibling, stop := stoppedLeaf(t)
		looks := 0
		e.twin.d.LiveForTarget = func(context.Context, int64, int64) ([]int64, error) {
			if looks++; looks == 1 {
				stop()
			}
			return nil, nil
		}
		_, err := startOn(e, sibling)
		require.Error(t, err)
		require.NotZero(t, looks)
		assert.Empty(t, e.starts())
	})
	t.Run("the host refused", func(t *testing.T) {
		e := newDriveEnv(t)
		e.startErr = errors.New("host closed")
		_, err := startOn(e, e.target)
		require.Error(t, err)
		refused(t, e, "start limits or a recent failure")
		assert.Len(t, e.starts(), 1, "no second launch right after a failed one")
	})
}
