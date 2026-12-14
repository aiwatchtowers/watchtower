package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/tools"
	"watchtower/internal/watchmanact"
)

// setupOf reads a setup edit's result.
func setupOf(t *testing.T, rc tools.Receipt) setupResult {
	t.Helper()
	raw, err := json.Marshal(rc.Result)
	require.NoError(t, err)
	var r setupResult
	require.NoError(t, json.Unmarshal(raw, &r))
	return r
}

// setting is wb's stored value of key, "" = no row.
func (fx *toolFx) setting(key string) string {
	fx.t.Helper()
	v, err := storedSetting(context.Background(), fx.d, fx.wb, key)
	require.NoError(fx.t, err)
	return v
}

func (fx *toolFx) setSetting(key, value string) {
	fx.t.Helper()
	_, err := db.SetWatchmanProjectSetting(fx.d, fx.wb, key, value, time.Now())
	require.NoError(fx.t, err)
}

// undoJSON is action's undo row, ok false when it has none.
func (fx *toolFx) undoJSON(action int64) (db.OrchestratorUndo, bool) {
	fx.t.Helper()
	u, ok, err := db.GetOrchestratorUndo(fx.d, action)
	require.NoError(fx.t, err)
	return u, ok
}

// rebuild registers the write tools again over the fake's deps as they are
// now (a workspace changed after newToolFx).
func (fx *toolFx) rebuild() {
	fx.t.Helper()
	fx.reg = tools.New(fx.d)
	for _, tl := range WriteTools(fx.fake.deps()) {
		require.NoError(fx.t, fx.reg.Register(tl))
	}
}

// approve applies a pending row as the owner's Confirm does.
func (fx *toolFx) approve(id int64) *db.AgentAction {
	fx.t.Helper()
	ok, err := fx.reg.Approve(context.Background(), id, nil)
	require.NoError(fx.t, err)
	require.True(fx.t, ok)
	row, err := fx.reg.Apply(context.Background(), id)
	if err != nil {
		return fx.action(id)
	}
	return row
}

func crashAt(t *testing.T, step string) {
	t.Helper()
	faultAt = func(s string) error {
		if s == step {
			return errors.New("crash at " + step)
		}
		return nil
	}
	t.Cleanup(func() { faultAt = nil })
}

// TestOrchestratorTools_SetupEditHasUndo: each transactional setup edit
// leaves its before and after and a one-line diff in its result; a failed
// undo insert rolls the change back with it.
func TestOrchestratorTools_SetupEditHasUndo(t *testing.T) {
	fx := newToolFx(t)
	target := newTarget(t, fx.d, fx.wb, "feature/billing", "todo")
	cases := []struct {
		tool       string
		args       map[string]any
		line, diff string
		before     string // a fragment of before_json
	}{
		{"set_watchman_setting", map[string]any{"key": "auto_merge", "value": "off"},
			"Changed who merges", "Who merges: Watchman, main included → you", `"value":""`},
		{"move_target", map[string]any{"target_id": target, "status": "in_review"},
			fmt.Sprintf("Moved #%d", target), fmt.Sprintf("#%d: To Do → In Review", target), `"status":"todo"`},
		{"set_instructions", map[string]any{"field": "session", "text": "Run the billing tests first.\nThen lint."},
			"Changed the session instructions", "Session instructions: Run the billing tests first.", `"text":""`},
		{"set_instructions", map[string]any{"field": "session", "text": "Run the billing tests first.\nThen run lint."},
			"Changed the session instructions", "Session instructions: Then run lint.", `"text":"Run the billing tests first.\nThen lint."`},
		{"set_instructions", map[string]any{"field": "procedure", "text": "1. Spec\n2. Plan"},
			"Changed the target procedure", "Target procedure: 1. Spec", `"field":"procedure"`},
		{"set_board_columns", map[string]any{"columns": []map[string]any{
			{"status": "todo", "title": "Backlog"}, {"status": "todo", "title": "Ready"}}},
			"Changed the board columns", "Board columns: the standard ones → Backlog, Ready", `"columns":[]`},
		{"set_project_goal", map[string]any{"text": "The billing page ships.\nInvoices render."},
			"Changed the project goal", "Project goal: The billing page ships.", `"text":""`},
	}
	for _, c := range cases {
		rc, err := fx.call(c.tool, c.args)
		require.NoError(t, err, c.tool)
		require.Equal(t, "applied", rc.Status, "%s: %s", c.tool, rc.Error)
		res := setupOf(t, rc)
		assert.Equal(t, c.line, res.Line, c.tool)
		assert.Equal(t, c.diff, res.Diff, c.tool)
		assert.Contains(t, fx.action(rc.ActionID).ResultJSON, `"diff":`, c.tool)
		u, ok := fx.undoJSON(rc.ActionID)
		require.True(t, ok, c.tool)
		assert.Equal(t, c.tool, u.Kind)
		assert.Contains(t, strings.ReplaceAll(u.BeforeJSON, `\n`, "\n"), strings.ReplaceAll(c.before, `\n`, "\n"), c.tool)
		assert.Equal(t, res.Diff, SettingDiff(u.Kind, u.BeforeJSON, u.AfterJSON), c.tool)
	}

	// A crash at the undo row rolls the edit back with it.
	crashAt(t, "undo.insert")
	rc, err := fx.call("set_project_goal", map[string]any{"text": "Something else"})
	require.NoError(t, err)
	require.Equal(t, "failed", rc.Status)
	text, err := db.WatchmanInstructionText(fx.d, "workbench", fx.wb)
	require.NoError(t, err)
	assert.Equal(t, "The billing page ships.\nInvoices render.", text, "the goal stays")
	_, ok := fx.undoJSON(rc.ActionID)
	assert.False(t, ok)
	rc, err = fx.call("set_watchman_setting", map[string]any{"key": "review_plan", "value": "me"})
	require.NoError(t, err)
	require.Equal(t, "failed", rc.Status)
	assert.Empty(t, fx.setting("review_plan"))
}

// TestOrchestratorTools_LooseningMergeNeedsConfirm: off → umbrella waits for
// the owner's Confirm and writes nothing; all → umbrella applies at once.
func TestOrchestratorTools_LooseningMergeNeedsConfirm(t *testing.T) {
	fx := newToolFx(t)
	fx.setSetting("auto_merge", "off")
	rc, err := fx.call("set_watchman_setting", map[string]any{"key": "auto_merge", "value": "umbrella"})
	require.NoError(t, err)
	assert.Equal(t, "pending", rc.Status)
	assert.Equal(t, "off", fx.setting("auto_merge"))
	assert.Contains(t, fx.action(rc.ActionID).ArgsJSON, `"from":"off"`)
	row := fx.approve(rc.ActionID)
	assert.Equal(t, "applied", row.Status, row.Error)
	assert.Equal(t, "umbrella", fx.setting("auto_merge"))

	fx.setSetting("auto_merge", "all")
	rc, err = fx.call("set_watchman_setting", map[string]any{"key": "auto_merge", "value": "umbrella", "from": "off"})
	require.NoError(t, err)
	assert.Equal(t, "applied", rc.Status, rc.Error)
	assert.Contains(t, fx.action(rc.ActionID).ArgsJSON, `"from":"all"`, "the model's from is not taken")
	assert.Equal(t, "umbrella", fx.setting("auto_merge"))
}

// TestOrchestratorTools_FirstAllNeedsConfirm: the default written while there
// is no row answers the owner's question: it waits for the Confirm.
func TestOrchestratorTools_FirstAllNeedsConfirm(t *testing.T) {
	fx := newToolFx(t)
	for _, c := range [][2]string{{"auto_merge", "all"}, {"review_design", "watchman"}} {
		rc, err := fx.call("set_watchman_setting", map[string]any{"key": c[0], "value": c[1]})
		require.NoError(t, err)
		assert.Equal(t, "pending", rc.Status, c[0])
		assert.Empty(t, fx.setting(c[0]), c[0])
	}
	rc, err := fx.call("set_watchman_setting", map[string]any{"key": "auto_merge", "value": "umbrella"})
	require.NoError(t, err)
	assert.Equal(t, "applied", rc.Status, "tighter than the default: at once")
}

// TestOrchestratorTools_ReviewKeys: me → watchman waits, watchman → me
// applies, for each review key.
func TestOrchestratorTools_ReviewKeys(t *testing.T) {
	fx := newToolFx(t)
	for _, key := range db.WatchmanReviewKeys {
		fx.setSetting(key, "me")
		rc, err := fx.call("set_watchman_setting", map[string]any{"key": key, "value": "watchman"})
		require.NoError(t, err)
		assert.Equal(t, "pending", rc.Status, key)
		assert.Equal(t, "me", fx.setting(key))

		fx.setSetting(key, "watchman")
		rc, err = fx.call("set_watchman_setting", map[string]any{"key": key, "value": "me"})
		require.NoError(t, err)
		assert.Equal(t, "applied", rc.Status, key)
		assert.Equal(t, "me", fx.setting(key))
	}
}

// TestOrchestratorTools_SettingChangedSinceProposed: the write compares the
// value the action was proposed over; the owner's change since wins.
func TestOrchestratorTools_SettingChangedSinceProposed(t *testing.T) {
	ctx := context.Background()
	t.Run("tightening", func(t *testing.T) {
		fx := newToolFx(t)
		fx.setSetting("auto_merge", "all")
		var tool *tools.Tool
		for _, tl := range WriteTools(fx.fake.deps()) {
			if tl.Name == "set_watchman_setting" {
				tool = tl
			}
		}
		raw, err := tool.Normalize(ctx, fx.d, json.RawMessage(`{"key":"auto_merge","value":"umbrella","reason":"asked"}`))
		require.NoError(t, err)
		b := fx.binding(OriginMac, "")
		raw, err = tool.NormalizeBound(ctx, fx.d, raw, b)
		require.NoError(t, err)
		// The owner sets off between the proposal and the run.
		fx.setSetting("auto_merge", "off")
		id := exec(t, fx.d, `INSERT INTO agent_actions (tool, args_json, reason, surface, conversation_id, context_type, context_id,
			turn_id, status) VALUES ('set_watchman_setting', ?, 'asked', 'orchestrator', ?, ?, ?, 't1', 'executing')`,
			string(raw), fx.conv, db.OrchestratorContextType, b.ContextID)
		_, err = tool.Execute(ctx, fx.d, tools.Call{ActionID: id, Args: raw, Binding: b})
		var r *Refusal
		require.ErrorAs(t, err, &r)
		assert.Equal(t, RefusedStale, r.Code)
		assert.Equal(t, "Who merges changed meanwhile — say it again", r.Line)
		assert.Equal(t, "off", fx.setting("auto_merge"))
	})
	t.Run("confirm", func(t *testing.T) {
		fx := newToolFx(t)
		fx.setSetting("auto_merge", "off")
		rc, err := fx.call("set_watchman_setting", map[string]any{"key": "auto_merge", "value": "umbrella"})
		require.NoError(t, err)
		require.Equal(t, "pending", rc.Status)
		fx.setSetting("auto_merge", "all")
		row := fx.approve(rc.ActionID)
		assert.Equal(t, "failed", row.Status)
		assert.Contains(t, row.ResultJSON, RefusedStale)
		assert.Equal(t, "all", fx.setting("auto_merge"))
		_, ok := fx.undoJSON(rc.ActionID)
		assert.False(t, ok)
	})
}

func (fx *toolFx) limits() []db.WatchmanExtraLimit {
	fx.t.Helper()
	l, err := fx.d.WatchmanExtraLimits()
	require.NoError(fx.t, err)
	return l
}

// TestOrchestratorTools_AddHardLimitUndoOwnOnly: the chat's limit is added
// for every project and its undo removes it and only it; an undo after the
// owner removed it is already removed.
func TestOrchestratorTools_AddHardLimitUndoOwnOnly(t *testing.T) {
	fx := newToolFx(t)
	ctx := context.Background()
	_, _, err := watchmanact.AddOwnerLimit(ctx, fx.fake.workspace, fx.d, "command", "rm -rf", "cli")
	require.NoError(t, err)
	rc, err := fx.call("add_hard_limit", map[string]any{"kind": "command", "pattern": "git push --force"})
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)
	res := setupOf(t, rc)
	assert.Equal(t, "Limit added, all projects", res.Line)
	assert.Equal(t, "Hard limits: + command git push --force", res.Diff)
	require.Len(t, fx.limits(), 2)
	assert.Equal(t, "chat", fx.limits()[1].AddedVia)

	rc2, err := fx.call("undo", map[string]any{"action_id": rc.ActionID})
	require.NoError(t, err)
	require.Equal(t, "applied", rc2.Status, rc2.Error)
	l := fx.limits()
	require.Len(t, l, 1)
	assert.Equal(t, "rm -rf", l[0].Pattern, "the owner's own limit stays")

	// Added again, removed by the owner, then undone: already removed.
	rc, err = fx.call("add_hard_limit", map[string]any{"kind": "tool", "pattern": "Bash"})
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)
	u, _ := fx.undoJSON(rc.ActionID)
	var st limitState
	require.NoError(t, json.Unmarshal([]byte(u.AfterJSON), &st))
	_, err = watchmanact.RemoveOwnerLimit(ctx, fx.fake.workspace, fx.d, st.ID)
	require.NoError(t, err)
	rc2, err = fx.call("undo", map[string]any{"action_id": rc.ActionID})
	require.NoError(t, err)
	require.Equal(t, "failed", rc2.Status)
	assert.Equal(t, Refusal{Code: RefusedUndo, Line: "already removed"}, refusalOf(t, rc2))
	u, _ = fx.undoJSON(rc.ActionID)
	assert.NotEmpty(t, u.UndoneAt)
}

// TestOrchestratorTools_ExistingLimitHasNoUndo: a limit already there is not
// added again and leaves no undo, so the chat can never remove the owner's.
func TestOrchestratorTools_ExistingLimitHasNoUndo(t *testing.T) {
	fx := newToolFx(t)
	_, _, err := watchmanact.AddOwnerLimit(context.Background(), fx.fake.workspace, fx.d, "command", "git push --force", "cli")
	require.NoError(t, err)
	rc, err := fx.call("add_hard_limit", map[string]any{"kind": "command", "pattern": " git push --force "})
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)
	assert.Equal(t, "Already a limit · nothing changed", setupOf(t, rc).Line)
	_, ok := fx.undoJSON(rc.ActionID)
	assert.False(t, ok)
	assert.Len(t, fx.limits(), 1)
}

// TestOrchestratorTools_LimitSidecarWarningShown: a guard file that cannot be
// written keeps the stored limit and its undo, and says so.
func TestOrchestratorTools_LimitSidecarWarningShown(t *testing.T) {
	fx := newToolFx(t)
	file := filepath.Join(t.TempDir(), "not-a-dir")
	require.NoError(t, os.WriteFile(file, []byte("x"), 0o600))
	fx.fake.workspace = file
	fx.rebuild()
	rc, err := fx.call("add_hard_limit", map[string]any{"kind": "command", "pattern": "git push --force"})
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)
	line := setupOf(t, rc).Line
	assert.True(t, strings.HasPrefix(line, "Limit added, all projects. The guard's file was not rewritten ("), line)
	assert.Len(t, fx.limits(), 1)
	_, ok := fx.undoJSON(rc.ActionID)
	assert.True(t, ok)
}

// TestOrchestratorTools_NoLimitRemoval: no tool removes or changes a limit,
// and add_hard_limit takes no id or remove flag.
func TestOrchestratorTools_NoLimitRemoval(t *testing.T) {
	fx := newToolFx(t)
	for _, tl := range WriteTools(ToolDeps{}) {
		assert.NotContains(t, tl.Name, "remove", tl.Name)
		assert.NotContains(t, tl.Name, "delete", tl.Name)
		if strings.Contains(tl.Name, "limit") {
			assert.Equal(t, "add_hard_limit", tl.Name)
		}
	}
	for _, extra := range []map[string]any{{"id": 1}, {"remove": true}} {
		args := map[string]any{"kind": "command", "pattern": "rm -rf"}
		for k, v := range extra {
			args[k] = v
		}
		_, err := fx.call("add_hard_limit", args)
		require.Error(t, err)
	}
	assert.Empty(t, fx.limits())
}

// TestOrchestratorTools_NoProductSettings: only the project's Watchman
// settings; a product setting is refused and nothing is written.
func TestOrchestratorTools_NoProductSettings(t *testing.T) {
	fx := newToolFx(t)
	for _, key := range []string{"background_ai", "chat_model", "watchman_enabled"} {
		_, err := fx.call("set_watchman_setting", map[string]any{"key": key, "value": "on"})
		require.Error(t, err, key)
		assert.Contains(t, err.Error(), "not a project setting", key)
	}
	_, err := fx.call("set_watchman_setting", map[string]any{"key": "auto_merge", "value": "sometimes"})
	require.Error(t, err)
	assert.Zero(t, fx.count(`SELECT COUNT(*) FROM watchman_project_settings`))
	assert.Zero(t, fx.count(`SELECT COUNT(*) FROM agent_actions WHERE tool = 'set_watchman_setting'`))
}
