package watchmangoal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentkind"
	"watchtower/internal/db"
	_ "watchtower/internal/harness/all" // the real agents: agy is Unguarded
	"watchtower/internal/sessionfeed"
)

func newSession(t *testing.T, d *db.DB, wb int64, kind string, target int64) int64 {
	t.Helper()
	res, err := d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, target_id)
		VALUES (?, ?, 'New session', '/tmp/acme', CASE WHEN ?2 = 'claude' THEN 'uuid' END, NULLIF(?, 0))`, wb, kind, target)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return id
}

// fakeDeps counts the calls of the arming effects.
func fakeDeps(d *db.DB) (Deps, *int) {
	syncs := new(int)
	return Deps{DB: d,
		ArmedRoots: func(context.Context) (map[string]bool, error) { return map[string]bool{"/tmp/before": true}, nil },
		Sync: func(_ context.Context, before map[string]bool) SyncResult {
			if before["/tmp/before"] {
				*syncs++
			}
			return SyncResult{HooksWarning: "from sync"}
		}}, syncs
}

// request is a new hand-over that chooses who merges and who approves, as
// the sheet sends it on a project without either.
func request(session int64) HandOverRequest {
	merge := "all"
	return HandOverRequest{SessionID: session, Goal: " ship it ", Criteria: []string{"a"}, Origin: "owner_ui",
		AutoMerge: &merge, Reviews: map[string]string{"design": "me", "spec": "me", "plan": "watchman"}}
}

// storeReviews plants workbench wb's review choices by key, saved at testNow.
func storeReviews(t *testing.T, d *db.DB, wb int64, values map[string]string) {
	t.Helper()
	for key, value := range values {
		_, err := db.SetWatchmanProjectSetting(d, wb, key, value, testNow)
		require.NoError(t, err)
	}
}

// storeMerge plants workbench wb's own choice of who merges, saved at testNow.
func storeMerge(t *testing.T, d *db.DB, wb int64, value string) {
	t.Helper()
	_, err := db.SetWatchmanProjectSetting(d, wb, "auto_merge", value, testNow)
	require.NoError(t, err)
}

// written counts every row a hand-over or a take back can write.
func written(t *testing.T, d *db.DB) int {
	t.Helper()
	return count(t, d, `SELECT (SELECT COUNT(*) FROM watchman_goals) + (SELECT COUNT(*) FROM watchman_criteria)
		+ (SELECT COUNT(*) FROM watchman_criterion_events) + (SELECT COUNT(*) FROM watchman_arming)
		+ (SELECT COUNT(*) FROM watchman_takebacks) + (SELECT COUNT(*) FROM watchman_instructions)
		+ (SELECT COUNT(*) FROM watchman_project_settings) + (SELECT COUNT(*) FROM targets)
		+ (SELECT COUNT(*) FROM terminal_sessions WHERE target_id IS NOT NULL)
		+ (SELECT COUNT(*) FROM watchman_workbenches) + (SELECT COUNT(*) FROM projects WHERE agent_analytics = 1)`)
}

func armedBy(t *testing.T, d *db.DB, session int64) string {
	t.Helper()
	var by string
	require.NoError(t, d.QueryRow(`SELECT COALESCE((SELECT armed_by FROM watchman_arming WHERE scope = 'session' AND ref_id = ?), '')`, session).Scan(&by))
	return by
}

func arm(t *testing.T, d *db.DB, session int64, by string) {
	t.Helper()
	_, err := d.ArmWatchman(db.WatchmanArming{Scope: "session", RefID: session, ArmedAt: testNow, ArmedBy: by})
	require.NoError(t, err)
}

// keepCopy plants session's Undo copy, taken age ago.
func keepCopy(t *testing.T, d *db.DB, session int64, age time.Duration) {
	t.Helper()
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
		return db.SaveWatchmanTakebackTx(tx, session, db.WatchmanTakeback{Scope: "session", RefID: session, ArmedBy: "phone", TakenAt: time.Now().Add(-age)})
	}))
}

// refuse makes every op on table fail inside the transaction.
func refuse(t *testing.T, d *db.DB, op, table string) {
	t.Helper()
	exec(t, d, `CREATE TRIGGER refuse BEFORE `+op+` ON `+table+` BEGIN SELECT RAISE(ABORT, 'refused'); END`)
}

func TestHandOver_AtomicOnFailure(t *testing.T) {
	for _, table := range []string{"targets", "watchman_goals", "watchman_criteria", "watchman_criterion_events",
		"watchman_instructions", "watchman_project_settings", "watchman_arming", "watchman_workbenches",
		"chat_conversations", "chat_messages"} {
		t.Run(table, func(t *testing.T) {
			d, wb := board(t)
			session := newSession(t, d, wb, "claude", 0)
			refuse(t, d, "INSERT", table)
			deps, syncs := fakeDeps(d)
			r := request(session)
			text, merge := "be careful", "off"
			r.Instruction, r.AutoMerge = &text, &merge
			_, err := HandOver(context.Background(), deps, r)
			require.ErrorContains(t, err, "refused")
			assert.Zero(t, written(t, d))
			assert.Zero(t, count(t, d, `SELECT (SELECT COUNT(*) FROM chat_conversations) + (SELECT COUNT(*) FROM session_messages)`))
			assert.Zero(t, *syncs)
		})
	}
}

func TestHandOver_CreatesTargetForLooseSession(t *testing.T) {
	d, wb := board(t)
	session := newSession(t, d, wb, "codex", 0)
	keepCopy(t, d, session, 0)
	deps, syncs := fakeDeps(d)
	r := request(session)
	text := "be careful"
	r.Instruction, r.Origin = &text, "owner_phone"
	res, err := HandOver(context.Background(), deps, r)
	require.NoError(t, err)
	assert.True(t, res.TargetCreated)
	assert.Equal(t, "from sync", res.Sync.HooksWarning)
	assert.Equal(t, 1, *syncs)
	assert.Equal(t, get(t, d, res.TargetID), res.Goal)
	assert.Equal(t, "owner_phone", res.Goal.UpdatedBy)
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM targets WHERE id = ? AND text = 'ship it' AND project_id = ?`, res.TargetID, wb))
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM terminal_sessions WHERE id = ? AND target_id = ? AND target_bound_at IS NOT NULL`, session, res.TargetID))
	assert.Equal(t, "phone", armedBy(t, d, session))
	stored, err := d.WatchmanInstruction("session", session)
	require.NoError(t, err)
	assert.Equal(t, "be careful", stored)
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM watchman_takebacks`), "a hand-over deletes the Undo copy")
}

// ownTarget is a top-level target that session's agent made: linked with a
// status write, as create_targets leaves it.
func ownTarget(t *testing.T, d *db.DB, wb, session int64) int64 {
	t.Helper()
	id := newTarget(t, d, wb, 0)
	require.NoError(t, d.LinkSessionTargetStatus(session, id))
	return id
}

func parentOf(t *testing.T, d *db.DB, target int64) int64 {
	t.Helper()
	return int64(count(t, d, `SELECT COALESCE(parent_id, 0) FROM targets WHERE id = ?`, target))
}

func TestHandOver_AdoptsTheSessionsTargets(t *testing.T) {
	for _, n := range []int{1, 3} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			d, wb := board(t)
			session, other := newSession(t, d, wb, "claude", 0), newSession(t, d, wb, "claude", 0)
			var own []int64
			for range n {
				own = append(own, ownTarget(t, d, wb, session))
			}
			exec(t, d, `UPDATE targets SET status = 'in_progress', progress = 0.6 WHERE id = ?`, own[0])
			foreign := ownTarget(t, d, wb, other)
			deps, _ := fakeDeps(d)
			res, err := HandOver(context.Background(), deps, request(session))
			require.NoError(t, err)
			assert.Equal(t, own, res.Adopted)
			for _, id := range own {
				assert.Equal(t, res.TargetID, parentOf(t, d, id))
			}
			assert.Zero(t, parentOf(t, d, res.TargetID), "the goal's target stays at the top level")
			assert.Zero(t, parentOf(t, d, foreign), "another session's target is left alone")
			var progress float64
			var status string
			require.NoError(t, d.QueryRow(`SELECT progress, status FROM targets WHERE id = ?`, res.TargetID).Scan(&progress, &status))
			assert.InDelta(t, 0.6/float64(n), progress, 1e-9)
			assert.Equal(t, "in_progress", status)
		})
	}
}

// Another session's work below a target keeps the whole tree where it is: under
// the goal, reaching it would disarm that session too.
func TestHandOver_LeavesATreeAnotherSessionWorksIn(t *testing.T) {
	d, wb := board(t)
	session := newSession(t, d, wb, "claude", 0)
	shared, own := ownTarget(t, d, wb, session), ownTarget(t, d, wb, session)
	child := newTarget(t, d, wb, shared)
	newSession(t, d, wb, "claude", child)
	deps, _ := fakeDeps(d)
	res, err := HandOver(context.Background(), deps, request(session))
	require.NoError(t, err)
	assert.Equal(t, []int64{own}, res.Adopted)
	assert.Zero(t, parentOf(t, d, shared))
	assert.Equal(t, shared, parentOf(t, d, child))
	assert.Equal(t, "desktop", armedBy(t, d, session))
}

func TestHandOver_BoundSessionAdoptsNothing(t *testing.T) {
	d, wb := board(t)
	bound := newTarget(t, d, wb, 0)
	session := newSession(t, d, wb, "claude", bound)
	own := ownTarget(t, d, wb, session)
	deps, _ := fakeDeps(d)
	r := request(session)
	r.TargetID = bound
	res, err := HandOver(context.Background(), deps, r)
	require.NoError(t, err)
	assert.Equal(t, bound, res.TargetID)
	assert.Empty(t, res.Adopted)
	assert.Zero(t, parentOf(t, d, own))
}

func TestHandOver_AdoptionFailureWritesNothing(t *testing.T) {
	d, wb := board(t)
	session := newSession(t, d, wb, "claude", 0)
	own := ownTarget(t, d, wb, session)
	refuse(t, d, "UPDATE OF parent_id", "targets")
	before := written(t, d)
	deps, syncs := fakeDeps(d)
	res, err := HandOver(context.Background(), deps, request(session))
	require.ErrorContains(t, err, "refused")
	assert.Equal(t, HandOverResult{}, res)
	assert.Equal(t, before, written(t, d), "no goal, no arming, no new target, no binding")
	assert.Zero(t, parentOf(t, d, own))
	assert.Zero(t, *syncs)
}

func TestTakeBack_LeavesAdoptedTargets(t *testing.T) {
	d, wb := board(t)
	session := newSession(t, d, wb, "claude", 0)
	own := ownTarget(t, d, wb, session)
	deps, _ := fakeDeps(d)
	res, err := HandOver(context.Background(), deps, request(session))
	require.NoError(t, err)
	_, err = TakeBack(context.Background(), deps, session, "owner_ui")
	require.NoError(t, err)
	require.Empty(t, armedBy(t, d, session))
	assert.Equal(t, res.TargetID, parentOf(t, d, own))
}

// The twin's process died after it marked the session for its close: the owner's
// Take back shows the session again, and no later pass calls it closed. One an
// armed target still covers stays the twin's to settle.
func TestTakeBack_LiftsTheMarkOfAnUnsettledClose(t *testing.T) {
	const stamp = "2026-12-01T09:00:00Z"
	ctx := context.Background()
	for _, covered := range []bool{false, true} {
		d, wb := board(t)
		target := newTarget(t, d, wb, 0)
		session := newSession(t, d, wb, "claude", target)
		arm(t, d, session, "cli")
		if covered {
			require.NoError(t, d.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: target, ArmedAt: testNow, ArmedBy: "cli"}))
		}
		marked, err := d.MarkTerminalClosing(ctx, session, stamp, func(tx *sql.Tx) error {
			return d.SetWatchmanCloseIntent(tx, db.WatchmanCloseIntent{WorkbenchID: wb, SessionID: session, TargetID: target, Stamp: stamp})
		})
		require.NoError(t, err)
		require.True(t, marked)
		deps, _ := fakeDeps(d)
		_, err = TakeBack(ctx, deps, session, "owner_ui")
		require.NoError(t, err)
		at, err := d.TerminalDeleteRequestedAt(ctx, session)
		require.NoError(t, err)
		intents, err := d.WatchmanCloseIntents(ctx)
		require.NoError(t, err)
		if covered {
			assert.Equal(t, stamp, at)
			assert.Len(t, intents, 1)
			continue
		}
		assert.Empty(t, at)
		assert.Empty(t, intents, "nothing left to call closed")
	}
}

func TestHandOver_Origins(t *testing.T) {
	for origin, want := range map[string][2]string{
		"owner_ui": {"desktop", "owner_ui"}, "owner_phone": {"phone", "owner_phone"},
		"cli": {"cli", "owner_ui"},
	} {
		d, wb := board(t)
		target := newTarget(t, d, wb, 0)
		session := newSession(t, d, wb, "claude", target)
		deps, _ := fakeDeps(d)
		r := request(session)
		r.TargetID, r.Origin = target, origin
		res, err := HandOver(context.Background(), deps, r)
		require.NoError(t, err, origin)
		assert.Equal(t, want, [2]string{armedBy(t, d, session), res.Goal.UpdatedBy}, origin)
		assert.Equal(t, target, res.TargetID, origin)
		assert.False(t, res.TargetCreated, origin)
	}
	d, wb := board(t)
	deps, _ := fakeDeps(d)
	r := request(newSession(t, d, wb, "claude", 0))
	r.Origin = "elsewhere"
	_, err := HandOver(context.Background(), deps, r)
	require.Error(t, err)
	assert.Zero(t, written(t, d))
}

// Revisions count per target, so a session that is on another target than
// the one the caller saw is refused even when the revisions agree.
func TestHandOver_TargetChangedIsStale(t *testing.T) {
	for name, c := range map[string]struct {
		saw, on  bool // a target: the caller saw one, the session is on another one
		revision int
	}{
		"rebound":        {true, true, 1},
		"bound since":    {false, true, 1},
		"bound, no goal": {false, true, 0},
		"unbound since":  {true, false, 1},
		"never binds":    {true, false, 0},
	} {
		t.Run(name, func(t *testing.T) {
			d, wb := board(t)
			seen, now := newTarget(t, d, wb, 0), newTarget(t, d, wb, 0)
			var goals []Goal
			if c.revision == 1 {
				for _, id := range []int64{seen, now} {
					judge(t, d, mustSet(t, d, id, 0, "a", "b").Criteria[0].ID, "met")
					goals = append(goals, get(t, d, id))
				}
			}
			on := int64(0)
			if c.on {
				on = now
			}
			r := request(newSession(t, d, wb, "claude", on))
			if c.saw {
				r.TargetID = seen
			}
			r.Revision = c.revision
			before := written(t, d)
			deps, syncs := fakeDeps(d)
			_, err := HandOver(context.Background(), deps, r)
			require.ErrorIs(t, err, ErrStale)
			for _, g := range goals {
				assert.Equal(t, g, get(t, d, g.TargetID))
			}
			assert.Equal(t, before, written(t, d), "no arming, no target, no binding")
			assert.Empty(t, armedBy(t, d, r.SessionID))
			assert.Zero(t, *syncs)
		})
	}
}

func refusedHandOver(t *testing.T, kind, change string, want error) {
	t.Helper()
	d, wb := board(t)
	session := newSession(t, d, wb, kind, 0)
	if change != "" {
		exec(t, d, `UPDATE terminal_sessions SET `+change)
	}
	deps, syncs := fakeDeps(d)
	_, err := HandOver(context.Background(), deps, request(session))
	require.ErrorIs(t, err, want)
	assert.Zero(t, written(t, d))
	assert.Zero(t, *syncs)
}

func TestHandOver_RefusedForNonAgentSession(t *testing.T) {
	refusedHandOver(t, "shell", "", ErrSessionNotAgent)
	refusedHandOver(t, "claude", "project_id = NULL", ErrSessionNotAgent)
}

func TestHandOver_RefusedForFinishedSession(t *testing.T) {
	refusedHandOver(t, "claude", "finished_at = '2026-12-10T08:00:00Z'", ErrSessionFinished)
	refusedHandOver(t, "claude", "delete_requested_at = '2026-12-10T08:00:00Z'", sql.ErrNoRows)
}

// A session of an agent whose tool calls nothing checks is refused on both
// ways back to armed: the hand-over and the undo of a Take back.
func TestHandOver_RefusedForUnguardedAgent(t *testing.T) {
	refusedHandOver(t, "agy", "", ErrUnguarded)
	t.Cleanup(agentkind.KeepView())
	agentkind.SetView(func() []agentkind.Descriptor {
		return []agentkind.Descriptor{{Kind: "newagent", Label: "new-cli", DisplayName: "New", Unguarded: true}}
	})
	refusedHandOver(t, "newagent", "", ErrUnguarded)

	d, wb := board(t)
	session := newSession(t, d, wb, "newagent", 0)
	keepCopy(t, d, session, 0)
	deps, syncs := fakeDeps(d)
	_, err := UndoTakeBack(context.Background(), deps, session, time.Time{})
	require.ErrorIs(t, err, ErrUnguarded)
	assert.Empty(t, armedBy(t, d, session))
	assert.Zero(t, *syncs)
}

// fakePluginAgent registers "newagent", whose hooks a plugin of ours runs.
func fakePluginAgent(t *testing.T, unguarded bool) {
	t.Helper()
	t.Cleanup(agentkind.KeepView())
	agentkind.SetView(func() []agentkind.Descriptor {
		return []agentkind.Descriptor{{Kind: "newagent", Label: "new-cli", DisplayName: "New", HookPlugin: true, Unguarded: unguarded}}
	})
}

// Both refusals apply: the unguarded one wins, as a restart would not help.
func TestHandOver_UnguardedBeforeSilentPlugin(t *testing.T) {
	fakePluginAgent(t, true)
	refusedHandOver(t, "newagent", "", ErrUnguarded)
	d, wb := board(t)
	session := newSession(t, d, wb, "newagent", 0)
	keepCopy(t, d, session, 0)
	deps, _ := fakeDeps(d)
	_, err := UndoTakeBack(context.Background(), deps, session, time.Time{})
	require.ErrorIs(t, err, ErrUnguarded)
	require.NotErrorIs(t, err, ErrSilentAgent)
}

// A hand-over of a session only an armed target covers writes the session's
// own row: the plugin gate holds for it too. With the row there it stays.
func TestHandOver_UnderAnArmedTargetRefusesASilentPlugin(t *testing.T) {
	fakePluginAgent(t, false)
	ctx := context.Background()
	d, wb := board(t)
	target := newTarget(t, d, wb, 0)
	session := newSession(t, d, wb, "newagent", target)
	exec(t, d, `UPDATE terminal_sessions SET agent_session_id = 'ses_1'`)
	_, err := d.ArmWatchman(db.WatchmanArming{Scope: "target", RefID: target, ArmedAt: testNow, ArmedBy: "cli"})
	require.NoError(t, err)
	before := written(t, d)
	deps, syncs := fakeDeps(d)
	r := request(session)
	r.TargetID = target
	_, err = HandOver(ctx, deps, r)
	require.ErrorIs(t, err, ErrSilentAgent)
	assert.Equal(t, before, written(t, d))
	assert.Zero(t, *syncs)

	require.NoError(t, d.RecordHookPluginHeartbeat(session, wb, "ses_1", testNow, ""))
	_, err = HandOver(ctx, deps, r)
	require.NoError(t, err)
	assert.Equal(t, "desktop", armedBy(t, d, session))
}

// A session whose plugin has not reported since the launch is refused on both
// ways back to armed, naming the agent; the Undo copy stays, so the undo goes
// through once the plugin reported. A session already armed takes a new
// instruction whatever its plugin does.
func TestHandOver_RefusedForSilentPlugin(t *testing.T) {
	fakePluginAgent(t, false)
	refusedHandOver(t, "newagent", "", ErrSilentAgent)

	ctx := context.Background()
	d, wb := board(t)
	session := newSession(t, d, wb, "newagent", 0)
	exec(t, d, `UPDATE terminal_sessions SET agent_session_id = 'ses_1'`)
	keepCopy(t, d, session, 0)
	deps, syncs := fakeDeps(d)
	_, err := UndoTakeBack(ctx, deps, session, time.Time{})
	require.EqualError(t, err, "New can't enforce Watchman's limits in this session: its Watchtower plugin did not report, or a terminal host from before an update runs it. Restart the session (after an update, Watchtower's terminal host first), then hand it over")
	assert.Empty(t, armedBy(t, d, session))
	assert.Zero(t, *syncs)
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM watchman_takebacks`), "the copy stays")

	require.NoError(t, d.RecordHookPluginHeartbeat(session, wb, "ses_1", testNow, ""))
	_, err = UndoTakeBack(ctx, deps, session, time.Time{})
	require.NoError(t, err)
	assert.Equal(t, "phone", armedBy(t, d, session))

	require.NoError(t, d.StartHookPluginRun(session, "ses_1", testNow))
	r := request(session)
	text := "be careful"
	r.Instruction = &text
	_, err = HandOver(ctx, deps, r)
	require.NoError(t, err)
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM watchman_instructions`))
}

func TestSyncArming_TxFailedNoEffects(t *testing.T) {
	d, wb := board(t)
	target := newTarget(t, d, wb, 0)
	session := newSession(t, d, wb, "claude", target)
	deps, syncs := fakeDeps(d)
	arm(t, d, session, "cli")
	refuse(t, d, "INSERT", "watchman_takebacks")
	_, err := TakeBack(context.Background(), deps, session, "owner_ui")
	require.ErrorContains(t, err, "refused")
	assert.Equal(t, "cli", armedBy(t, d, session), "the arming is still there")
	stale := request(session)
	stale.TargetID, stale.Revision = target, 4
	_, err = HandOver(context.Background(), deps, stale)
	require.ErrorIs(t, err, ErrStale)
	_, err = UndoTakeBack(context.Background(), deps, session, time.Time{})
	require.ErrorIs(t, err, ErrTooLateToUndo)
	assert.Zero(t, *syncs)
}

func TestHandOver_NilSyncRefused(t *testing.T) {
	d, wb := board(t)
	session, armed := newSession(t, d, wb, "claude", 0), newSession(t, d, wb, "claude", 0)
	arm(t, d, armed, "cli")
	keepCopy(t, d, session, 0)
	before := written(t, d)
	full, _ := fakeDeps(d)
	for name, deps := range map[string]Deps{
		"no sync":  {DB: d, ArmedRoots: full.ArmedRoots},
		"no roots": {DB: d, Sync: full.Sync},
	} {
		_, err := HandOver(context.Background(), deps, request(session))
		require.ErrorIs(t, err, ErrNoArmingSync, name)
		_, err = TakeBack(context.Background(), deps, armed, "owner_ui")
		require.ErrorIs(t, err, ErrNoArmingSync, name)
		_, err = UndoTakeBack(context.Background(), deps, session, time.Time{})
		require.ErrorIs(t, err, ErrNoArmingSync, name)
		assert.Equal(t, before, written(t, d), name)
	}
	assert.Equal(t, "cli", armedBy(t, d, armed))
}

func TestHandOver_AutoMergeOnlyWhenNotSet(t *testing.T) {
	d, wb := board(t)
	deps, _ := fakeDeps(d)
	setting := func() db.WatchmanSetting {
		t.Helper()
		s, err := db.WatchmanEffectiveSettings(d, wb)
		require.NoError(t, err)
		return s.Values["auto_merge"]
	}
	handOver := func(value *string) {
		t.Helper()
		r := request(newSession(t, d, wb, "claude", 0))
		r.AutoMerge = value
		_, err := HandOver(context.Background(), deps, r)
		require.NoError(t, err)
	}
	off, all := "off", "all"
	r := request(newSession(t, d, wb, "claude", 0))
	r.AutoMerge = nil
	_, err := HandOver(context.Background(), deps, r)
	require.ErrorIs(t, err, ErrAutoMergeUnset, "a new hand-over chooses who merges")
	assert.Equal(t, "default", setting().Source)
	handOver(&off)
	assert.Equal(t, db.WatchmanSetting{Value: "off", Source: "project"}, setting())
	handOver(&all)
	assert.Equal(t, db.WatchmanSetting{Value: "off", Source: "project"}, setting(), "a project's own setting is left alone")
	handOver(nil)
	assert.Equal(t, db.WatchmanSetting{Value: "off", Source: "project"}, setting(), "the project's own choice is enough")
}

// A new hand-over on a project that has not chosen who merges, without a
// choice of its own, is refused before anything is written, whoever asks.
// A batch over several sessions of two projects reads each project's choice
// once, and still names every session of the project that did not choose.
func TestWithoutMergeChoice_OneReadPerWorkbench(t *testing.T) {
	d, chose := board(t)
	unchosen, err := d.CreateWorkbench("acme-2", t.TempDir())
	require.NoError(t, err)
	storeMerge(t, d, chose, "umbrella")
	var rows []db.WatchmanArming
	var want []int64
	for range 3 {
		rows = append(rows, db.WatchmanArming{Scope: "session", RefID: newSession(t, d, chose, "claude", 0)})
		id := newSession(t, d, unchosen, "claude", 0)
		rows = append(rows, db.WatchmanArming{Scope: "session", RefID: id})
		want = append(want, id)
	}

	got, err := WithoutMergeChoice(context.Background(), d, rows)
	require.NoError(t, err)
	assert.Equal(t, want, got)

	reads := map[int64]int{}
	_, err = newHandOversWhere(context.Background(), d, rows, func(wb int64) (bool, error) {
		reads[wb]++
		return wb == unchosen, nil
	})
	require.NoError(t, err)
	assert.Equal(t, map[int64]int{chose: 1, unchosen: 1}, reads, "one settings read per workbench")
}

func TestHandOver_WithoutMergeChoice(t *testing.T) {
	for origin := range origins {
		t.Run(origin, func(t *testing.T) {
			d, wb := board(t)
			session := newSession(t, d, wb, "claude", 0)
			deps, syncs := fakeDeps(d)
			before := written(t, d)
			r := request(session)
			r.Origin, r.AutoMerge = origin, nil
			_, err := HandOver(context.Background(), deps, r)
			require.ErrorIs(t, err, ErrAutoMergeUnset)
			assert.Equal(t, before, written(t, d), "no target, goal, setting or arming row")
			assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM targets`))
			assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM watchman_goals`))
			assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM watchman_arming`))
			assert.Zero(t, *syncs)

			storeMerge(t, d, wb, "umbrella")
			_, err = HandOver(context.Background(), deps, r)
			require.NoError(t, err, "the project's own choice")
			assert.Equal(t, origins[origin].armedBy, armedBy(t, d, session))
		})
	}
}

// Both choices missing: who merges is reported first, as the sheet asks it
// first.
func TestHandOver_MergeChoiceBeforeReviews(t *testing.T) {
	d, wb := board(t)
	r := request(newSession(t, d, wb, "claude", 0))
	r.AutoMerge, r.Reviews = nil, nil
	deps, _ := fakeDeps(d)
	_, err := HandOver(context.Background(), deps, r)
	require.ErrorIs(t, err, ErrAutoMergeUnset)

	merge := "off" // chosen with the hand-over: the reviews are next
	r.AutoMerge = &merge
	_, err = HandOver(context.Background(), deps, r)
	require.ErrorIs(t, err, ErrReviewsUnset)
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM watchman_project_settings`), "the refusal takes the merge choice back")
}

// The project's choice removed after the caller read it: the check runs in
// the write, so the hand-over is refused and does not arm on the default.
func TestHandOver_MergeChoiceRemovedWhilePreparing(t *testing.T) {
	d, wb := board(t)
	storeMerge(t, d, wb, "off")
	session := newSession(t, d, wb, "claude", 0)
	deps, syncs := fakeDeps(d)
	deps.BeforeWrite = func() error {
		_, err := db.SetWatchmanProjectSetting(d, wb, "auto_merge", "", testNow)
		return err
	}
	r := request(session)
	r.AutoMerge = nil
	_, err := HandOver(context.Background(), deps, r)
	require.ErrorIs(t, err, ErrAutoMergeUnset)
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM watchman_arming`))
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM watchman_goals`))
	assert.Zero(t, *syncs)
}

func TestHandOver_GoalForArmedGoallessSession(t *testing.T) {
	d, wb := board(t)
	session := newSession(t, d, wb, "claude", 0)
	arm(t, d, session, "cli")
	deps, _ := fakeDeps(d)
	res, err := HandOver(context.Background(), deps, request(session))
	require.NoError(t, err)
	assert.Equal(t, 1, res.Goal.Revision)
	rows, err := d.ListWatchmanArming()
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, db.WatchmanArming{Scope: "session", RefID: session, ArmedAt: testNow, ArmedBy: "cli"}, rows[0])
}

func TestTakeBack_StoresCopyInSameTx(t *testing.T) {
	d, wb := board(t)
	session := newSession(t, d, wb, "claude", 0)
	deps, syncs := fakeDeps(d)
	_, err := TakeBack(context.Background(), deps, session, "owner_ui")
	require.ErrorContains(t, err, "was not handed to Watchman")
	require.Zero(t, written(t, d))

	r := request(session)
	text := "be careful"
	r.Instruction, r.Origin = &text, "owner_phone"
	_, err = HandOver(context.Background(), deps, r)
	require.NoError(t, err)
	res, err := TakeBack(context.Background(), deps, session, "owner_ui")
	require.NoError(t, err)
	assert.Equal(t, 2, *syncs)
	assert.Equal(t, TakeBackResult{Scope: "session", RefID: session, ArmedBy: "phone", TakenAt: res.TakenAt, Undoable: true, Sync: res.Sync}, res)
	assert.Empty(t, armedBy(t, d, session))
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM watchman_takebacks
		WHERE session_id = ?1 AND scope = 'session' AND ref_id = ?1 AND armed_by = 'phone'`, session))
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM watchman_goals`), "the goal stays")
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM watchman_instructions`), "the instruction stays")
	// The other half of "same tx" (a failed copy keeps the arming) is
	// TestSyncArming_TxFailedNoEffects.
}

func TestUndoTakeBack_RestoresGoallessLegacy(t *testing.T) {
	d, wb := board(t)
	session := newSession(t, d, wb, "claude", 0)
	arm(t, d, session, "desktop")
	deps, syncs := fakeDeps(d)
	_, err := TakeBack(context.Background(), deps, session, "owner_phone")
	require.NoError(t, err)
	exec(t, d, `INSERT INTO watchman_stalls (session_id, stopped_at) VALUES (?, 'x')`, session)
	got, err := UndoTakeBack(context.Background(), deps, session, time.Time{})
	require.NoError(t, err)
	assert.Equal(t, "from sync", got.HooksWarning)
	assert.Equal(t, 2, *syncs)
	rows, err := d.ListWatchmanArming()
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, "desktop", rows[0].ArmedBy)
	assert.NotEqual(t, testNow, rows[0].ArmedAt, "a new armed_at")
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM watchman_goals`), "no goal is made")
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM watchman_takebacks`))
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM watchman_stalls`), "the stall count starts afresh, as on arm")
}

func TestUndoTakeBack_Refusals(t *testing.T) {
	for name, c := range map[string]struct {
		setup func(t *testing.T, d *db.DB, session int64)
		want  error
	}{
		"finished": {func(t *testing.T, d *db.DB, session int64) {
			keepCopy(t, d, session, 0)
			exec(t, d, `UPDATE terminal_sessions SET finished_at = '2026-12-10T08:00:00Z'`)
		}, ErrSessionFinished},
		"39 s ago":    {func(t *testing.T, d *db.DB, session int64) { keepCopy(t, d, session, 39*time.Second) }, ErrTooLateToUndo},
		"copy absent": {func(*testing.T, *db.DB, int64) {}, ErrTooLateToUndo},
		"already armed": {func(t *testing.T, d *db.DB, session int64) {
			keepCopy(t, d, session, 0)
			arm(t, d, session, "cli")
		}, ErrAlreadyArmed},
	} {
		t.Run(name, func(t *testing.T) {
			d, wb := board(t)
			session := newSession(t, d, wb, "claude", 0)
			c.setup(t, d, session)
			before, by := written(t, d), armedBy(t, d, session)
			deps, syncs := fakeDeps(d)
			_, err := UndoTakeBack(context.Background(), deps, session, time.Time{})
			require.ErrorIs(t, err, c.want)
			assert.Equal(t, before, written(t, d))
			assert.Equal(t, by, armedBy(t, d, session))
			assert.Zero(t, *syncs)
		})
	}
}

func TestHandOverRequest_Validate(t *testing.T) {
	require.NoError(t, request(1).Validate())
	nul, never := "cut\x00here", "acme"
	for name, change := range map[string]func(*HandOverRequest){
		"origin":      func(r *HandOverRequest) { r.Origin = "acme" },
		"instruction": func(r *HandOverRequest) { r.Instruction = &nul },
		"auto_merge":  func(r *HandOverRequest) { r.AutoMerge = &never },
		"reviews":     func(r *HandOverRequest) { r.Reviews = map[string]string{"code": "me"} },
		"a key":       func(r *HandOverRequest) { r.Reviews = map[string]string{"review_spec": "me"} },
		"approver":    func(r *HandOverRequest) { r.Reviews = map[string]string{"spec": "acme"} },
		"no approver": func(r *HandOverRequest) { r.Reviews = map[string]string{"spec": ""} },
		"goal":        func(r *HandOverRequest) { r.Goal = " " },
		"goal NUL":    func(r *HandOverRequest) { r.Goal = nul },
		"criterion":   func(r *HandOverRequest) { r.Criteria = []string{"a", nul} },
	} {
		r := request(1)
		change(&r)
		assert.Error(t, r.Validate(), name)
	}
}

// An undo names its Take back: a newer one stays, with its own copy.
func TestUndoTakeBack_NamesItsTakeBack(t *testing.T) {
	d, wb := board(t)
	session := newSession(t, d, wb, "claude", 0)
	deps, syncs := fakeDeps(d)
	take := func() time.Time {
		arm(t, d, session, "desktop")
		res, err := TakeBack(context.Background(), deps, session, "owner_phone")
		require.NoError(t, err)
		return res.TakenAt
	}
	first := take()
	second := take()
	_, err := UndoTakeBack(context.Background(), deps, session, first)
	require.ErrorIs(t, err, ErrStale)
	assert.Equal(t, 2, *syncs)
	assert.Empty(t, armedBy(t, d, session))
	_, err = UndoTakeBack(context.Background(), deps, session, second)
	require.NoError(t, err, "the refused undo kept the copy")
	assert.Equal(t, "desktop", armedBy(t, d, session))
}

// A refusal before or inside the write writes nothing and runs no effect.
func TestDeps_WriteHooks(t *testing.T) {
	refusal := errors.New("acme")
	for name, set := range map[string]func(*Deps, func() error){
		"before": func(d *Deps, f func() error) { d.BeforeWrite = f },
		"inside": func(d *Deps, f func() error) { d.InWrite = f },
	} {
		t.Run(name, func(t *testing.T) {
			d, wb := board(t)
			session := newSession(t, d, wb, "claude", 0)
			keepCopy(t, d, session, 0)
			deps, syncs := fakeDeps(d)
			before := written(t, d)
			set(&deps, func() error { return refusal })
			_, err := HandOver(context.Background(), deps, request(session))
			require.ErrorIs(t, err, refusal)
			_, err = UndoTakeBack(context.Background(), deps, session, time.Time{})
			require.ErrorIs(t, err, refusal)
			assert.Equal(t, before, written(t, d))
			assert.Zero(t, *syncs)
		})
	}
}

// A hand-over of a session that was armed when it began never arms it again
// after a Take back made while it prepared, whoever took it back and whatever
// arming covered it; a newer hand-over and an undo in between keep theirs.
func TestHandOver_TakenBackWhilePreparing(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		scope     string // of the arming before
		meanwhile func(t *testing.T, deps Deps, session, target int64)
		want      error
		by        string // the session's own arming after
	}{
		"session": {scope: "session", want: ErrTakenBack, meanwhile: func(t *testing.T, deps Deps, session, _ int64) {
			_, err := TakeBack(ctx, deps, session, "owner_ui")
			require.NoError(t, err)
		}},
		"through its target": {scope: "target", want: ErrTakenBack, meanwhile: func(t *testing.T, deps Deps, _, target int64) {
			exec(t, deps.DB, `DELETE FROM watchman_arming WHERE scope = 'target' AND ref_id = ?`, target)
		}},
		"handed over again": {scope: "session", want: ErrTakenBack, by: "cli", meanwhile: func(t *testing.T, deps Deps, session, _ int64) {
			_, err := TakeBack(ctx, deps, session, "owner_ui")
			require.NoError(t, err)
			_, err = deps.DB.ArmWatchman(db.WatchmanArming{Scope: "session", RefID: session, ArmedAt: testNow.Add(time.Minute), ArmedBy: "cli"})
			require.NoError(t, err)
		}},
		"nothing": {scope: "session", by: "cli", meanwhile: func(*testing.T, Deps, int64, int64) {}},
	} {
		t.Run(name, func(t *testing.T) {
			d, wb := board(t)
			target := newTarget(t, d, wb, 0)
			session := newSession(t, d, wb, "claude", target)
			ref := session
			if c.scope == "target" {
				ref = target
			}
			_, err := d.ArmWatchman(db.WatchmanArming{Scope: c.scope, RefID: ref, ArmedAt: testNow, ArmedBy: "cli"})
			require.NoError(t, err)
			other, _ := fakeDeps(d)
			deps, syncs := fakeDeps(d)
			deps.BeforeWrite = func() error { c.meanwhile(t, other, session, target); return nil }
			r := request(session)
			r.TargetID = target
			_, err = HandOver(ctx, deps, r)
			require.ErrorIs(t, err, c.want)
			assert.Equal(t, c.by, armedBy(t, d, session))
			if c.want != nil {
				assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM watchman_goals`))
				assert.Zero(t, *syncs)
			}
		})
	}
}

// A goal for a session Watchman already has (OnlyArmed) never arms one.
func TestHandOver_OnlyArmed(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		prepare func(t *testing.T, deps Deps, session, target int64)
		want    error
	}{
		"taken back before": {want: ErrTakenBack, prepare: func(t *testing.T, deps Deps, session, _ int64) {
			arm(t, deps.DB, session, "phone")
			_, err := TakeBack(ctx, deps, session, "owner_phone")
			require.NoError(t, err)
		}},
		"armed only through its target": {want: ErrTakenBack, prepare: func(t *testing.T, deps Deps, _, target int64) {
			_, err := deps.DB.ArmWatchman(db.WatchmanArming{Scope: "target", RefID: target, ArmedAt: testNow, ArmedBy: "cli"})
			require.NoError(t, err)
		}},
		"still armed": {prepare: func(t *testing.T, deps Deps, session, _ int64) { arm(t, deps.DB, session, "phone") }},
	} {
		for _, bound := range []bool{true, false} {
			if !bound && name == "armed only through its target" {
				continue
			}
			t.Run(fmt.Sprintf("%s/target=%t", name, bound), func(t *testing.T) {
				d, wb := board(t)
				target, on := newTarget(t, d, wb, 0), int64(0)
				if bound {
					on = target
				}
				session := newSession(t, d, wb, "claude", on)
				other, _ := fakeDeps(d)
				c.prepare(t, other, session, target)
				before := written(t, d)
				deps, syncs := fakeDeps(d)
				r := request(session)
				text, merge := "be careful", "off"
				r.TargetID, r.Instruction, r.AutoMerge, r.OnlyArmed = on, &text, &merge, true
				_, err := HandOver(ctx, deps, r)
				require.ErrorIs(t, err, c.want)
				if c.want != nil {
					assert.Equal(t, before, written(t, d), "nothing is written")
					assert.Empty(t, armedBy(t, d, session))
					assert.Zero(t, *syncs)
					return
				}
				assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM watchman_goals WHERE goal = 'ship it'`))
				assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM watchman_arming`))
				a, err := d.ListWatchmanArming()
				require.NoError(t, err)
				assert.Equal(t, "phone", a[0].ArmedBy)
				assert.True(t, a[0].ArmedAt.Equal(testNow), "the arming row is as it was")
			})
		}
	}
}

func TestHandOver_StoresOnlyMissingReviews(t *testing.T) {
	d, wb := board(t)
	storeReviews(t, d, wb, map[string]string{"review_design": "me"})
	stamp := `SELECT COUNT(*) FROM watchman_project_settings WHERE key = 'review_design' AND updated_at = ?`
	var at string
	require.NoError(t, d.QueryRow(`SELECT updated_at FROM watchman_project_settings`).Scan(&at))
	session := newSession(t, d, wb, "claude", 0)
	deps, _ := fakeDeps(d)
	_, err := HandOver(context.Background(), deps, request(session))
	require.NoError(t, err)
	s, err := db.WatchmanEffectiveSettings(d, wb)
	require.NoError(t, err)
	for key, value := range map[string]string{"review_design": "me", "review_spec": "me", "review_plan": "watchman"} {
		assert.Equal(t, db.WatchmanSetting{Value: value, Source: "project"}, s.Values[key], key)
	}
	assert.Equal(t, 1, count(t, d, stamp, at), "a stored choice is not written again")
	assert.Equal(t, "desktop", armedBy(t, d, session))
}

// A new hand-over needs all three choices, whoever asks for it.
func TestHandOver_WithoutReviews(t *testing.T) {
	for origin := range origins {
		t.Run(origin, func(t *testing.T) {
			d, wb := board(t)
			storeReviews(t, d, wb, map[string]string{"review_design": "me", "review_plan": "me"})
			session := newSession(t, d, wb, "claude", 0)
			deps, syncs := fakeDeps(d)
			before := written(t, d)
			r := request(session)
			text, merge := "be careful", "off"
			r.Origin, r.Instruction, r.AutoMerge, r.Reviews = origin, &text, &merge, nil
			_, err := HandOver(context.Background(), deps, r)
			require.ErrorIs(t, err, ErrReviewsUnset)
			assert.Equal(t, before, written(t, d), "nothing is written")
			assert.Zero(t, *syncs)

			storeReviews(t, d, wb, map[string]string{"review_spec": "watchman"})
			_, err = HandOver(context.Background(), deps, r)
			require.NoError(t, err)
			assert.Equal(t, origins[origin].armedBy, armedBy(t, d, session))
		})
	}
}

func TestHandOver_ReviewsChanged(t *testing.T) {
	d, wb := board(t)
	storeReviews(t, d, wb, map[string]string{"review_plan": "me"})
	deps, syncs := fakeDeps(d)
	before := written(t, d)
	r := request(newSession(t, d, wb, "claude", 0)) // the plan is Watchman's
	text, merge := "be careful", "off"
	r.Instruction, r.AutoMerge = &text, &merge
	_, err := HandOver(context.Background(), deps, r)
	require.ErrorIs(t, err, ErrReviewsChanged)
	assert.Equal(t, before, written(t, d), "nothing is written")
	assert.Zero(t, *syncs)
}

// The choices are stored right before the arming row: one that fails takes
// them with it.
func TestHandOver_ReviewsAtomicOnFailure(t *testing.T) {
	d, wb := board(t)
	refuse(t, d, "INSERT", "watchman_arming")
	deps, _ := fakeDeps(d)
	_, err := HandOver(context.Background(), deps, request(newSession(t, d, wb, "claude", 0)))
	require.ErrorContains(t, err, "refused")
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM watchman_project_settings`))
	assert.Zero(t, written(t, d))
}

// The first hand-over turns Watchman and Agent analytics on in its own
// transaction; a refusal leaves both off.
func TestHandOver_RefusedReviewsLeaveWatchmanOff(t *testing.T) {
	for want, reviews := range map[error]map[string]string{
		ErrReviewsUnset:   nil,
		ErrReviewsChanged: {"design": "watchman", "spec": "me", "plan": "me"},
	} {
		t.Run(want.Error(), func(t *testing.T) {
			d, wb := board(t)
			storeReviews(t, d, wb, map[string]string{"review_design": "me"})
			deps, _ := fakeDeps(d)
			r := request(newSession(t, d, wb, "claude", 0))
			r.Reviews = reviews
			_, err := HandOver(context.Background(), deps, r)
			require.ErrorIs(t, err, want)
			on := `SELECT (SELECT COUNT(*) FROM watchman_workbenches) + (SELECT COUNT(*) FROM projects WHERE agent_analytics = 1)`
			assert.Zero(t, count(t, d, on))
			r.Reviews = request(0).Reviews
			res, err := HandOver(context.Background(), deps, r)
			require.NoError(t, err)
			assert.True(t, res.TurnedOn.Watchman, "this is the first hand-over")
			assert.Equal(t, 2, count(t, d, on))
		})
	}
}

// Undo puts back what was handed over before: it asks for no choice.
func TestUndoTakeBack_WithoutReviews(t *testing.T) {
	d, wb := board(t)
	session := newSession(t, d, wb, "claude", 0)
	arm(t, d, session, "desktop")
	deps, _ := fakeDeps(d)
	_, err := TakeBack(context.Background(), deps, session, "owner_ui")
	require.NoError(t, err)
	_, err = UndoTakeBack(context.Background(), deps, session, time.Time{})
	require.NoError(t, err)
	assert.Equal(t, "desktop", armedBy(t, d, session))
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM watchman_project_settings`))
}

// A goal for work Watchman already has is no new hand-over: it asks for
// neither who approves nor who merges.
func TestHandOver_ArmedSessionWithoutReviews(t *testing.T) {
	for _, onlyArmed := range []bool{false, true} {
		for _, scope := range []string{"session", "target"} {
			if onlyArmed && scope == "target" {
				continue // needs an arming row of its own
			}
			t.Run(fmt.Sprintf("%s/only_armed=%t", scope, onlyArmed), func(t *testing.T) {
				d, wb := board(t)
				target := newTarget(t, d, wb, 0)
				session := newSession(t, d, wb, "claude", target)
				ref := map[string]int64{"session": session, "target": target}[scope]
				_, err := d.ArmWatchman(db.WatchmanArming{Scope: scope, RefID: ref, ArmedAt: testNow, ArmedBy: "cli"})
				require.NoError(t, err)
				deps, _ := fakeDeps(d)
				r := request(session)
				r.TargetID, r.OnlyArmed, r.Reviews, r.AutoMerge = target, onlyArmed, nil, nil
				res, err := HandOver(context.Background(), deps, r)
				require.NoError(t, err)
				assert.Equal(t, "ship it", res.Goal.Goal)
				assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM watchman_project_settings`))
			})
		}
	}
}

// A session covered through an ancestor target when the hand-over began, whose
// target left that subtree while it prepared, is a new hand-over by the write:
// without the owner's choices it is refused and nothing is written.
func TestHandOver_CoverageLostWhilePreparingAsksForReviews(t *testing.T) {
	d, wb := board(t)
	parent := newTarget(t, d, wb, 0)
	child := newTarget(t, d, wb, parent)
	session := newSession(t, d, wb, "claude", child)
	_, err := d.ArmWatchman(db.WatchmanArming{Scope: "target", RefID: parent, ArmedAt: testNow, ArmedBy: "cli"})
	require.NoError(t, err)
	deps, syncs := fakeDeps(d)
	deps.BeforeWrite = func() error { // after the read of what Watchman has
		_, err := d.Exec(`UPDATE targets SET parent_id = NULL WHERE id = ?`, child)
		return err
	}
	r := request(session)
	r.TargetID, r.Reviews = child, nil
	_, err = HandOver(context.Background(), deps, r)
	require.ErrorIs(t, err, ErrReviewsUnset)
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM watchman_arming WHERE scope = 'session'`))
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM watchman_project_settings`))
	assert.Zero(t, *syncs)

	deps.BeforeWrite = nil // still covered at the write: no choice is asked for
	_, err = d.Exec(`UPDATE targets SET parent_id = ? WHERE id = ?`, parent, child)
	require.NoError(t, err)
	_, err = HandOver(context.Background(), deps, r)
	require.NoError(t, err)
}

// TestTakeBack_ClockFromDeps: Deps.Now stamps a take-back and decides an
// undo's time, so a fake clock moves both.
func TestTakeBack_ClockFromDeps(t *testing.T) {
	d, wb := board(t)
	session := newSession(t, d, wb, "claude", 0)
	arm(t, d, session, "desktop")
	deps, _ := fakeDeps(d)
	now := testNow.Add(time.Hour)
	deps.Now = func() time.Time { return now }
	ctx := context.Background()
	res, err := TakeBack(ctx, deps, session, "owner_ui")
	require.NoError(t, err)
	assert.True(t, res.TakenAt.Equal(now))
	now = now.Add(db.WatchmanTakebackKeep + time.Second)
	_, err = UndoTakeBack(ctx, deps, session, res.TakenAt)
	require.ErrorIs(t, err, ErrTooLateToUndo)
	now = now.Add(-2 * time.Second)
	_, err = UndoTakeBack(ctx, deps, session, res.TakenAt)
	require.NoError(t, err)
}

// handoverLines are the hand-over lines in target's Watchman chat, oldest first.
func handoverLines(t *testing.T, d *db.DB, target int64) (texts []string) {
	t.Helper()
	rows, err := d.Query(`SELECT m.text FROM chat_messages m JOIN chat_conversations c ON c.id = m.conversation_id
		WHERE c.context_type = ? AND c.context_id = CAST(? AS TEXT) AND m.role = 'assistant' AND m.client_key LIKE 'watchman:handover:%'
		ORDER BY m.id`, db.WatchmanGoalContextType, target)
	require.NoError(t, err)
	defer rows.Close()
	for rows.Next() {
		var text string
		require.NoError(t, rows.Scan(&text))
		texts = append(texts, text)
	}
	require.NoError(t, rows.Err())
	return texts
}

func messages(t *testing.T, d *db.DB) int {
	t.Helper()
	return count(t, d, `SELECT COUNT(*) FROM session_messages`)
}

func TestHandOver_WritesTheHandedOverLine(t *testing.T) {
	d, wb := board(t)
	target := newTarget(t, d, wb, 0)
	session := newSession(t, d, wb, "claude", target)
	var conv int64
	require.NoError(t, d.WithTx(func(tx *sql.Tx) (err error) {
		conv, err = ConversationFor(tx, target)
		return err
	}))
	exec(t, d, `UPDATE terminal_sessions SET title = 'Billing' WHERE id = ?`, session)
	deps, _ := fakeDeps(d)
	r := request(session)
	r.TargetID, r.Criteria = target, []string{"a", "b"}
	res, err := HandOver(context.Background(), deps, r)
	require.NoError(t, err)
	assert.True(t, res.New)
	assert.Equal(t, []string{"**Handed over** · Billing · 2 criteria"}, handoverLines(t, d, target))
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM chat_messages WHERE conversation_id = ? AND client_key = ?`,
		conv, db.WatchmanHandoverChatKey(res.ArmedAt)), "in the chat that was there")
}

func TestHandOver_LineCreatesTheChat(t *testing.T) {
	d, wb := board(t)
	session := newSession(t, d, wb, "claude", 0)
	deps, _ := fakeDeps(d)
	res, err := HandOver(context.Background(), deps, request(session))
	require.NoError(t, err)
	assert.Len(t, handoverLines(t, d, res.TargetID), 1)
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM chat_conversations`))
}

func TestHandOver_LineRedactsTheTitle(t *testing.T) {
	d, wb := board(t)
	session := newSession(t, d, wb, "claude", 0)
	exec(t, d, `UPDATE terminal_sessions SET title = ? WHERE id = ?`, "use\nghp_abcdefghijklmnopqrstuvwxyz0123", session) // leak-check:allow
	deps, _ := fakeDeps(d)
	res, err := HandOver(context.Background(), deps, request(session))
	require.NoError(t, err)
	assert.Equal(t, []string{"**Handed over** · use [secret] · 1 criteria"}, handoverLines(t, d, res.TargetID))
}

func TestHandOver_RepeatAddsNothing(t *testing.T) {
	d, wb := board(t)
	session := newSession(t, d, wb, "claude", 0)
	deps, _ := fakeDeps(d)
	first, err := HandOver(context.Background(), deps, request(session))
	require.NoError(t, err)
	late := ownTarget(t, d, wb, session)
	r := request(session)
	r.TargetID, r.Revision, r.Reviews = first.TargetID, first.Goal.Revision, nil
	res, err := HandOver(context.Background(), deps, r)
	require.NoError(t, err)
	assert.False(t, res.New)
	assert.False(t, res.Told)
	assert.Empty(t, res.Adopted)
	assert.Zero(t, parentOf(t, d, late))
	assert.Len(t, handoverLines(t, d, first.TargetID), 1)
	assert.Equal(t, 1, messages(t, d))
}

func TestUndoTakeBack_AddsNoLineAndNoMessage(t *testing.T) {
	d, wb := board(t)
	session := newSession(t, d, wb, "claude", 0)
	deps, _ := fakeDeps(d)
	ctx := context.Background()
	res, err := HandOver(ctx, deps, request(session))
	require.NoError(t, err)
	back, err := TakeBack(ctx, deps, session, "owner_ui")
	require.NoError(t, err)
	_, err = UndoTakeBack(ctx, deps, session, back.TakenAt)
	require.NoError(t, err)
	assert.Len(t, handoverLines(t, d, res.TargetID), 1, "the hand-over's own")
	assert.Equal(t, 1, messages(t, d), "the hand-over's own")
}

func TestHandOver_UnderAnArmedTargetAddsNoLineAndNoMessage(t *testing.T) {
	d, wb := board(t)
	parent := newTarget(t, d, wb, 0)
	child := newTarget(t, d, wb, parent)
	session := newSession(t, d, wb, "claude", child)
	_, err := d.ArmWatchman(db.WatchmanArming{Scope: "target", RefID: parent, ArmedAt: testNow, ArmedBy: "cli"})
	require.NoError(t, err)
	deps, _ := fakeDeps(d)
	r := request(session)
	r.TargetID = child
	res, err := HandOver(context.Background(), deps, r)
	require.NoError(t, err)
	assert.True(t, res.ArmingInserted)
	assert.False(t, res.New)
	assert.Empty(t, handoverLines(t, d, child))
	assert.Zero(t, messages(t, d))
}

// A target above the session armed while the hand-over prepared: Watchman has
// the session by the write.
func TestHandOver_CoveredDuringThePreparationAddsNoLineAndNoMessage(t *testing.T) {
	d, wb := board(t)
	parent := newTarget(t, d, wb, 0)
	child := newTarget(t, d, wb, parent)
	session := newSession(t, d, wb, "claude", child)
	deps, _ := fakeDeps(d)
	deps.BeforeWrite = func() error {
		_, err := d.ArmWatchman(db.WatchmanArming{Scope: "target", RefID: parent, ArmedAt: testNow, ArmedBy: "cli"})
		return err
	}
	r := request(session)
	r.TargetID, r.Reviews = child, nil
	_, err := HandOver(context.Background(), deps, r)
	require.ErrorIs(t, err, ErrReviewsUnset, "the review choices are asked for as before")

	_, err = d.Exec(`DELETE FROM watchman_arming`)
	require.NoError(t, err)
	r.Reviews = request(session).Reviews
	res, err := HandOver(context.Background(), deps, r)
	require.NoError(t, err)
	assert.True(t, res.ArmingInserted)
	assert.False(t, res.New)
	assert.False(t, res.Told)
	assert.Empty(t, handoverLines(t, d, child))
	assert.Zero(t, messages(t, d))
}

// A caller that went away after the commit (a closed phone link) does not
// lose the message.
func TestHandOver_QueuesTheMessage(t *testing.T) {
	d, wb := board(t)
	session := newSession(t, d, wb, "claude", 0)
	deps, _ := fakeDeps(d)
	ctx, cancel := context.WithCancel(context.Background())
	sync := deps.Sync
	deps.Sync = func(ctx context.Context, before map[string]bool) SyncResult {
		cancel()
		return sync(ctx, before)
	}
	res, err := HandOver(ctx, deps, request(session))
	require.NoError(t, err)
	assert.True(t, res.Told)
	require.Equal(t, 1, messages(t, d))
	var text string
	require.NoError(t, d.QueryRow(`SELECT text FROM session_messages WHERE to_session_id = ? AND kind = 'message' AND state = 'queued'
		AND from_session_id IS NULL AND goal_target_id = ? AND goal_armed = 1 AND workbench_id = ?`, session, res.TargetID, wb).Scan(&text))
	assert.Equal(t, fmt.Sprintf("Watchman: The owner handed this session to Watchman with goal #%[1]d; asks are answered by his twin; "+
		"do not wait, keep working. Create this goal's tasks under #%[1]d. "+
		"Break the goal into tasks under #%[1]d (create_targets) and set their statuses as you work. "+
		"Reply in your next turn with: what done means, the tasks left, what blocks you. "+
		"Create a target under target #%[1]d for every task that is not on the board.", res.TargetID), text)
	record, err := json.Marshal(map[string]any{"type": "user", "uuid": "u1", "message": map[string]any{"role": "user", "content": text}})
	require.NoError(t, err)
	feed, err := sessionfeed.Parse(strings.NewReader(string(record)+"\n"), 0, "conv1")
	require.NoError(t, err)
	require.Len(t, feed.Entries, 1)
	assert.Equal(t, sessionfeed.KindWatchtower, feed.Entries[0].Kind, "never the owner's words")
	assert.Equal(t, sessionfeed.ViaWatchman, feed.Entries[0].Via)
	in, err := d.SessionInGoalScope(context.Background(), res.TargetID, session, true)
	require.NoError(t, err)
	assert.True(t, in, "the deliverer types it only to a session of the goal")
}

func TestHandOver_MessageFailureLeavesTheHandOver(t *testing.T) {
	d, wb := board(t)
	session := newSession(t, d, wb, "claude", 0)
	exec(t, d, `DROP TABLE session_messages`)
	deps, syncs := fakeDeps(d)
	res, err := HandOver(context.Background(), deps, request(session))
	require.NoError(t, err)
	assert.True(t, res.New)
	assert.False(t, res.Told)
	assert.Equal(t, "desktop", armedBy(t, d, session))
	assert.Len(t, handoverLines(t, d, res.TargetID), 1)
	assert.Equal(t, 1, *syncs)
}
