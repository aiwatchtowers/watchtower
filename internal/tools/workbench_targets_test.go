package tools

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/workbenchfolders"
)

// addBenchFolder puts a second folder named name on workbench wb, as the
// owner's Put on the Bench writes it.
func addBenchFolder(t *testing.T, d *db.DB, wb int64, name string) db.WorkbenchFolder {
	t.Helper()
	dir := filepath.Join(t.TempDir(), name)
	require.NoError(t, os.Mkdir(dir, 0o755))
	path, err := db.ResolveWorkbenchFolder(dir, nil)
	require.NoError(t, err)
	res, err := d.Exec(`INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name)
		VALUES (?, ?, 1, 'owner', ?)`, wb, path, name)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	f, err := d.WorkbenchFolderByID(context.Background(), id)
	require.NoError(t, err)
	return *f
}

// seedFolderSession is a terminal session of workbench wb started in folder.
func seedFolderSession(t *testing.T, d *db.DB, wb, folder int64) string {
	t.Helper()
	id := seedTerminalSession(t, d, wb)
	_, err := d.Exec(`UPDATE terminal_sessions SET workbench_folder_id = ? WHERE id = ?`, folder, id)
	require.NoError(t, err)
	return strconv.FormatInt(id, 10)
}

func targetFolderID(t *testing.T, d *db.DB, id int64) sql.NullInt64 {
	t.Helper()
	tg, err := d.GetTargetByID(int(id))
	require.NoError(t, err)
	return tg.WorkbenchFolderID
}

// Spec 2026-11-18 §6.10: a target carrying git work stores the bench folder
// that work is in — the folder named, else the calling session's; a target
// with no branch or PR stores none (the home folder).
func TestCreateTargetsStoresTheCallersFolder(t *testing.T) {
	fx := newWorkbenchFixture(t)
	hub := addBenchFolder(t, fx.d, fx.a, "hub")
	home, err := fx.d.HomeFolderID(context.Background(), fx.a)
	require.NoError(t, err)
	reg := askRegistry(t, fx.d, seedFolderSession(t, fx.d, fx.a, hub.ID))

	out := mustApply(t, reg, fx.a, "create_targets", `{"items":[
		{"text":"On a branch","branch":"feature/x"},
		{"text":"With a PR","pr":"#12"},
		{"text":"Named folder","branch":"feature/y","folder":"`+strconv.FormatInt(home, 10)+`"},
		{"text":"No git work"}
	],"reason":"plan"}`)
	ids := createdIDs(t, out)
	require.Len(t, ids, 4)
	assert.Equal(t, sql.NullInt64{Int64: hub.ID, Valid: true}, targetFolderID(t, fx.d, ids[0]), "a branch takes the session's folder")
	assert.Equal(t, sql.NullInt64{Int64: hub.ID, Valid: true}, targetFolderID(t, fx.d, ids[1]), "a PR takes the session's folder")
	assert.Equal(t, sql.NullInt64{Int64: home, Valid: true}, targetFolderID(t, fx.d, ids[2]), "a named folder wins (here by id)")
	assert.False(t, targetFolderID(t, fx.d, ids[3]).Valid, "no git work: no folder")

	// Outside a session (or a session with no folder) nothing is stored.
	out = mustApply(t, askRegistry(t, fx.d, ""), fx.a, "create_targets", `{"items":[{"text":"CLI","branch":"feature/z"}],"reason":"r"}`)
	assert.False(t, targetFolderID(t, fx.d, createdIDs(t, out)[0]).Valid)

	// By name and by path.
	out = mustApply(t, reg, fx.a, "create_targets", fmt.Sprintf(`{"items":[{"text":"By name","folder":"HUB"},{"text":"By path","folder":%q}],"reason":"r"}`,
		hub.FolderPath))
	for _, id := range createdIDs(t, out) {
		assert.Equal(t, sql.NullInt64{Int64: hub.ID, Valid: true}, targetFolderID(t, fx.d, id))
	}
}

// The hand-over adopts what the session wrote a status to (Watchman live
// hand-over, 1.1): a target counts from its creation, with no later write.
func TestCreateTargets_LinksTheSessionWithStatus(t *testing.T) {
	fx := newWorkbenchFixture(t)
	session := seedTerminalSession(t, fx.d, fx.a)
	reg := askRegistry(t, fx.d, strconv.FormatInt(session, 10))
	ids := createdIDs(t, mustApply(t, reg, fx.a, "create_targets",
		`{"items":[{"text":"Plan","key":"plan"},{"text":"Step","parent_key":"plan"}],"reason":"plan"}`))
	require.Len(t, ids, 2)
	for _, id := range ids {
		var stamped bool
		require.NoError(t, fx.d.QueryRow(`SELECT status_at IS NOT NULL FROM terminal_session_targets
			WHERE session_id = ? AND target_id = ?`, session, id).Scan(&stamped))
		assert.True(t, stamped, "target %d", id)
	}
}

func TestUpdateTargetFolderByName(t *testing.T) {
	fx := newWorkbenchFixture(t)
	hub := addBenchFolder(t, fx.d, fx.a, "hub")
	reg := askRegistry(t, fx.d, "")

	mustApply(t, reg, fx.a, "update_target", fmt.Sprintf(`{"target_id":%d,"folder":"hub","reason":"r"}`, fx.aTarget))
	assert.Equal(t, sql.NullInt64{Int64: hub.ID, Valid: true}, targetFolderID(t, fx.d, fx.aTarget), "folder alone is an update")

	// A status change leaves the folder alone.
	mustApply(t, reg, fx.a, "update_target", fmt.Sprintf(`{"target_id":%d,"status":"in_progress","reason":"r"}`, fx.aTarget))
	assert.Equal(t, hub.ID, targetFolderID(t, fx.d, fx.aTarget).Int64)

	// A branch set from a session without folder stores the session's folder.
	home, err := fx.d.HomeFolderID(context.Background(), fx.a)
	require.NoError(t, err)
	inHome := askRegistry(t, fx.d, seedFolderSession(t, fx.d, fx.a, home))
	mustApply(t, inHome, fx.a, "update_target", fmt.Sprintf(`{"target_id":%d,"branch":"feature/x","reason":"r"}`, fx.aTarget))
	assert.Equal(t, home, targetFolderID(t, fx.d, fx.aTarget).Int64, "last write wins, as for branch")
	// Clearing the branch does not move it.
	mustApply(t, inHome, fx.a, "update_target", fmt.Sprintf(`{"target_id":%d,"branch":"","folder":"hub","reason":"r"}`, fx.aTarget))
	assert.Equal(t, hub.ID, targetFolderID(t, fx.d, fx.aTarget).Int64)
}

func TestUpdateTargetUnknownFolderIsRefused(t *testing.T) {
	fx := newWorkbenchFixture(t)
	reg := askRegistry(t, fx.d, "")
	otherBench := addBenchFolder(t, fx.d, fx.b, "beta-hub")
	removed := addBenchFolder(t, fx.d, fx.a, "old")
	_, err := fx.d.Exec(`UPDATE workbench_folders SET removed_at = strftime('%Y-%m-%dT%H:%M:%SZ','now') WHERE id = ?`, removed.ID)
	require.NoError(t, err)

	for ref, code := range map[string]string{
		"nowhere":             workbenchfolders.CodeNotFound,
		otherBench.FolderPath: workbenchfolders.CodeNotFound, // another bench's folder is not this one's
		"beta-hub":            workbenchfolders.CodeNotFound,
		removed.FolderPath:    workbenchfolders.CodeFolderRemoved,
	} {
		for _, call := range []struct{ tool, args string }{
			{"update_target", fmt.Sprintf(`{"target_id":%d,"folder":%q,"reason":"r"}`, fx.aTarget, ref)},
			{"create_targets", fmt.Sprintf(`{"items":[{"text":"x","folder":%q}],"reason":"r"}`, ref)},
		} {
			before := countWorkbenchTargets(t, fx.d, fx.a)
			_, err := reg.Propose(context.Background(), call.tool, json.RawMessage(call.args), directBinding(fx.a))
			var verr *ValidationError
			require.ErrorAs(t, err, &verr, "%s %s", call.tool, ref)
			assert.Contains(t, verr.Error(), code+": ", "<code>: <sentence> (D42)")
			assert.Equal(t, before, countWorkbenchTargets(t, fx.d, fx.a), "nothing is created")
		}
	}
	assert.False(t, targetFolderID(t, fx.d, fx.aTarget).Valid, "nothing is written")
}

// plantWatchmanGoal gives target a goal of the owner's.
func plantWatchmanGoal(t *testing.T, d *db.DB, target int64) {
	t.Helper()
	_, err := d.Exec(`INSERT INTO watchman_goals (target_id, goal, updated_at, updated_by)
		VALUES (?, 'ship it', '2026-12-10T09:00:00Z', 'owner_ui')`, target)
	require.NoError(t, err)
}

// boundSession is an agent session of workbench wb whose ticket is target (0 = none).
func boundSession(t *testing.T, d *db.DB, wb, target int64) int64 {
	t.Helper()
	id := seedTerminalSession(t, d, wb)
	if target != 0 {
		require.NoError(t, d.SetSessionTarget(id, sql.NullInt64{Int64: target, Valid: true}))
	}
	return id
}

// parentOf is target id's parent; 0 = top level.
func parentOf(t *testing.T, d *db.DB, id int64) int64 {
	t.Helper()
	var parent sql.NullInt64
	require.NoError(t, d.QueryRow(`SELECT parent_id FROM targets WHERE id = ?`, id).Scan(&parent))
	return parent.Int64
}

const twoTopItems = `{"items":[{"text":"First"},{"text":"Second"}],"reason":"plan"}`

func nestedNote(goal int64) string {
	return fmt.Sprintf("nested under goal #%d; a target that is not part of this goal: update_target with parent_id 0", goal)
}

// Spec 2026-12-29-watchman-live-handover §1.2: the new top-level targets of a
// session handed to Watchman go under the target it is bound to.
func TestCreateTargets_ArmedSessionNestsUnderGoal(t *testing.T) {
	type setup struct {
		fx      workbenchFixture
		session int64
	}
	armedOnGoal := func(t *testing.T) setup {
		fx := newWorkbenchFixture(t)
		plantWatchmanGoal(t, fx.d, fx.aTarget)
		s := setup{fx: fx, session: boundSession(t, fx.d, fx.a, fx.aTarget)}
		armSession(t, fx.d, s.session)
		return s
	}
	create := func(t *testing.T, s setup, args string) (map[string]any, []int64) {
		out := mustApply(t, askRegistry(t, s.fx.d, strconv.FormatInt(s.session, 10)), s.fx.a, "create_targets", args)
		return out, createdIDs(t, out)
	}

	t.Run("nests and says so once", func(t *testing.T) {
		s := armedOnGoal(t)
		out, ids := create(t, s, twoTopItems)
		require.Len(t, ids, 2)
		for _, id := range ids {
			assert.Equal(t, s.fx.aTarget, parentOf(t, s.fx.d, id))
		}
		assert.Equal(t, nestedNote(s.fx.aTarget), out["note"])
	})

	t.Run("a goal above the bound target", func(t *testing.T) {
		s := armedOnGoal(t)
		bound := db.SeedTestWorkbenchTarget(t, s.fx.d, s.fx.a, sql.NullInt64{Int64: s.fx.aTarget, Valid: true}, "Task")
		require.NoError(t, s.fx.d.SetSessionTarget(s.session, sql.NullInt64{Int64: bound, Valid: true}))
		out, ids := create(t, s, twoTopItems)
		assert.Equal(t, bound, parentOf(t, s.fx.d, ids[0]), "under the session's own target")
		assert.Equal(t, nestedNote(s.fx.aTarget), out["note"], "the line names the goal")
	})

	t.Run("covered by an armed target", func(t *testing.T) {
		s := armedOnGoal(t)
		_, err := s.fx.d.DeleteWatchmanArming("session", s.session)
		require.NoError(t, err)
		require.NoError(t, s.fx.d.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: s.fx.aTarget, ArmedBy: "cli"}))
		_, ids := create(t, s, twoTopItems)
		assert.Equal(t, s.fx.aTarget, parentOf(t, s.fx.d, ids[0]))
	})

	t.Run("explicit parent_id is kept", func(t *testing.T) {
		s := armedOnGoal(t)
		other := db.SeedTestWorkbenchTarget(t, s.fx.d, s.fx.a, sql.NullInt64{}, "Other work")
		out, ids := create(t, s, fmt.Sprintf(`{"items":[{"text":"Step","parent_id":%d}],"reason":"plan"}`, other))
		assert.Equal(t, other, parentOf(t, s.fx.d, ids[0]))
		assert.NotContains(t, out, "note", "nothing was nested")
	})

	t.Run("parent_key child stays under its batch parent", func(t *testing.T) {
		s := armedOnGoal(t)
		out, ids := create(t, s, `{"items":[{"key":"f","text":"Feature"},{"text":"Task","parent_key":"f"}],"reason":"plan"}`)
		assert.Equal(t, s.fx.aTarget, parentOf(t, s.fx.d, ids[0]))
		assert.Equal(t, ids[0], parentOf(t, s.fx.d, ids[1]))
		assert.Equal(t, nestedNote(s.fx.aTarget), out["note"])
	})

	for name, change := range map[string]func(t *testing.T, s setup){
		"not armed": func(t *testing.T, s setup) {
			_, err := s.fx.d.Exec(`DELETE FROM watchman_arming`)
			require.NoError(t, err)
		},
		"taken back before the call": func(t *testing.T, s setup) {
			gone, err := s.fx.d.DeleteWatchmanArming("session", s.session)
			require.NoError(t, err)
			require.True(t, gone)
		},
		"armed with no goal": func(t *testing.T, s setup) {
			_, err := s.fx.d.Exec(`DELETE FROM watchman_goals`)
			require.NoError(t, err)
		},
		"armed with a reached goal": func(t *testing.T, s setup) {
			_, err := s.fx.d.Exec(`UPDATE watchman_goals SET reached_at = '2026-12-11T09:00:00Z'`)
			require.NoError(t, err)
		},
		"the session is being deleted": func(t *testing.T, s setup) {
			_, err := s.fx.d.Exec(`UPDATE terminal_sessions SET delete_requested_at = '2026-12-11T09:00:00Z' WHERE id = ?`, s.session)
			require.NoError(t, err)
		},
		"session with no target": func(t *testing.T, s setup) {
			require.NoError(t, s.fx.d.SetSessionTarget(s.session, sql.NullInt64{}))
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := armedOnGoal(t)
			change(t, s)
			out, ids := create(t, s, twoTopItems)
			for _, id := range ids {
				assert.Zero(t, parentOf(t, s.fx.d, id), "top level")
			}
			assert.NotContains(t, out, "note")
		})
	}

	t.Run("no session", func(t *testing.T) {
		s := armedOnGoal(t)
		s.session = 0
		out, ids := create(t, s, twoTopItems)
		assert.Zero(t, parentOf(t, s.fx.d, ids[0]))
		assert.NotContains(t, out, "note")
	})
}

// A call with no terminal session — no session env, or a chat, even one whose
// process inherited an armed session's env — creates top-level targets.
func TestCreateTargets_NoSessionStaysTopLevel(t *testing.T) {
	fx := newWorkbenchFixture(t)
	plantWatchmanGoal(t, fx.d, fx.aTarget)
	session := boundSession(t, fx.d, fx.a, fx.aTarget)
	armSession(t, fx.d, session)
	check := func(t *testing.T, out map[string]any) {
		ids := createdIDs(t, out)
		require.Len(t, ids, 2)
		for _, id := range ids {
			assert.Zero(t, parentOf(t, fx.d, id), "top level")
		}
		assert.NotContains(t, out, "note")
		assert.NotContains(t, out, "session_link_warning")
	}

	t.Run("no session env", func(t *testing.T) {
		check(t, mustApply(t, askRegistry(t, fx.d, ""), fx.a, "create_targets", twoTopItems))
	})
	t.Run("chat", func(t *testing.T) {
		reg := askRegistry(t, fx.d, strconv.FormatInt(session, 10))
		ctx := context.Background()
		rc, err := reg.Propose(ctx, "create_targets", json.RawMessage(twoTopItems), chatBinding("main", fx.a))
		require.NoError(t, err)
		ok, err := reg.Approve(ctx, rc.ActionID, nil)
		require.NoError(t, err)
		require.True(t, ok)
		applied, err := reg.Apply(ctx, rc.ActionID)
		require.NoError(t, err)
		require.Equal(t, "applied", applied.Status, applied.Error)
		var out map[string]any
		require.NoError(t, json.Unmarshal([]byte(applied.ResultJSON), &out))
		check(t, out)
	})
}

// A failed read of the arming fails the call with nothing written: it never
// falls back to the top level.
func TestCreateTargets_ArmingReadFailureWritesNothing(t *testing.T) {
	fx := newWorkbenchFixture(t)
	plantWatchmanGoal(t, fx.d, fx.aTarget)
	session := boundSession(t, fx.d, fx.a, fx.aTarget)
	armSession(t, fx.d, session)
	_, err := fx.d.Exec(`DROP TABLE watchman_arming`)
	require.NoError(t, err)
	before := countWorkbenchTargets(t, fx.d, fx.a)

	rc, err := proposeIn(t, askRegistry(t, fx.d, strconv.FormatInt(session, 10)), fx.a, "create_targets", twoTopItems)
	require.True(t, err != nil || rc.Status == "failed", "receipt: %+v", rc)
	assert.Contains(t, fmt.Sprint(err, rc.Error), "watchman_arming", "the cause")
	assert.Equal(t, before, countWorkbenchTargets(t, fx.d, fx.a), "no target is created")
}
