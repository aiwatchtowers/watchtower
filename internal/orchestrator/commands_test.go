package orchestrator

import (
	"context"
	"encoding/json"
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
	"watchtower/internal/tower"
	"watchtower/internal/tower/api"
)

var (
	cmdDesktop  = tower.Origin{Transport: "socket", Desktop: func(context.Context) error { return nil }}
	cmdAgent    = tower.Origin{Transport: "socket"} // a terminal's CLI: not the signed Desktop
	cmdUnsigned = tower.Origin{Transport: "socket", Desktop: func(context.Context) error {
		return fmt.Errorf("not signed")
	}}
)

func cmdPhone(grants ...string) tower.Origin {
	return tower.Origin{Transport: "hub", Device: "phone", Grants: grants}
}

// cmdFx is a toolFx with the orchestrator's commands on a tower.
type cmdFx struct {
	*toolFx
	tw       *tower.Tower
	refreshs []int64
	seq      int
	// filesGone records FilesGone's calls; goneRows, how many attachment
	// rows still named each path when the call came (none: after commit).
	filesGone [][]string
	goneRows  []int
}

func newCmdFx(t *testing.T) *cmdFx {
	t.Helper()
	fx := &cmdFx{toolFx: newToolFx(t)}
	r := &tower.Registry{}
	RegisterCommands(r, CommandDeps{Registry: fx.reg, Refresh: func(wb int64) bool {
		fx.refreshs = append(fx.refreshs, wb)
		return true
	}, FilesGone: func(paths []string) {
		fx.filesGone = append(fx.filesGone, paths)
		for _, p := range paths {
			fx.goneRows = append(fx.goneRows, fx.count(`SELECT COUNT(*) FROM chat_attachments WHERE path = ?`, p))
		}
	}})
	fx.tw = tower.New(fx.d, tower.Options{Registry: r})
	return fx
}

// do calls command with params; a write gets a fresh request_id.
func (fx *cmdFx) do(o tower.Origin, command string, params map[string]any) api.Response {
	fx.t.Helper()
	fx.seq++
	if params == nil {
		params = map[string]any{}
	}
	if command != "orchestrator.feed" && command != "orchestrator.setup" {
		params["request_id"] = fmt.Sprintf("req-%d", fx.seq)
	}
	raw, err := json.Marshal(params)
	require.NoError(fx.t, err)
	return fx.tw.Call(context.Background(), api.Request{V: api.EnvelopeVersion, ID: "c", Command: command, Params: raw}, o)
}

func requireOK(t *testing.T, resp api.Response) {
	t.Helper()
	require.Equal(t, api.StatusOK, resp.Status, "%+v", resp.Refusal)
}

func requireRefusedWith(t *testing.T, resp api.Response, code api.RefusalCode) {
	t.Helper()
	require.Equal(t, api.StatusRefused, resp.Status, string(resp.Result))
	require.NotNil(t, resp.Refusal)
	assert.Equal(t, code, resp.Refusal.Code, resp.Refusal.Sentence)
	assert.NotEmpty(t, resp.Refusal.Sentence, "worded for the owner")
	assert.NotEqual(t, tower.FaultSentence, resp.Refusal.Sentence, "worded for the owner")
}

func (fx *cmdFx) messages() int {
	return fx.count(`SELECT COUNT(*) FROM chat_messages WHERE conversation_id = ?`, fx.conv)
}

func (fx *cmdFx) feed() []api.OrchestratorEntry {
	fx.t.Helper()
	resp := fx.do(cmdDesktop, "orchestrator.feed", map[string]any{"workbench_id": fx.wb})
	requireOK(fx.t, resp)
	var out api.OrchestratorFeed
	require.NoError(fx.t, json.Unmarshal(resp.Result, &out))
	return out.Entries
}

// pendingLoosening leaves a Confirm card: auto_merge off → umbrella waits.
func (fx *cmdFx) pendingLoosening() *db.AgentAction {
	fx.t.Helper()
	fx.setSetting("auto_merge", "off")
	rc, err := fx.call("set_watchman_setting", map[string]any{"key": "auto_merge", "value": "umbrella"})
	require.NoError(fx.t, err)
	require.Equal(fx.t, "pending", rc.Status)
	return fx.action(rc.ActionID)
}

func (fx *cmdFx) confirm(o tower.Origin, id int64, decision, sha string) api.Response {
	return fx.do(o, "orchestrator.confirm", map[string]any{"action_id": id, "decision": decision, "args_sha256": sha})
}

// TestOrchestratorClear: the Desktop's Clear deletes every message of the
// chat; another workbench's chat keeps its own.
func TestOrchestratorClear(t *testing.T) {
	fx := newCmdFx(t)
	newMessage(t, fx.d, fx.conv, "assistant", "done", "t1", time.Now())
	other := newWorkbench(t, fx.d)
	otherConv := newChat(t, fx.d, other)
	newMessage(t, fx.d, otherConv, "user", "keep me", "o1", time.Now())
	require.Equal(t, 2, fx.messages())
	exec(t, fx.d, `UPDATE chat_conversations SET active_leaf_message_id = (SELECT MAX(id) FROM chat_messages WHERE conversation_id = ?) WHERE id = ?`, fx.conv, fx.conv)

	requireOK(t, fx.do(cmdDesktop, "orchestrator.clear", map[string]any{"workbench_id": fx.wb}))
	assert.Equal(t, 0, fx.messages())
	assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM chat_conversations WHERE id = ? AND active_leaf_message_id IS NULL`, fx.conv),
		"a cleared chat has no leaf (#3014 D1b)")
	assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM chat_messages WHERE conversation_id = ?`, otherConv))
	assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM chat_conversations WHERE id = ?`, fx.conv), "the chat stays")

	// Twice is fine, and a workbench with no chat yet clears nothing.
	requireOK(t, fx.do(cmdDesktop, "orchestrator.clear", map[string]any{"workbench_id": fx.wb}))
	requireOK(t, fx.do(cmdPhone("chat"), "orchestrator.clear", map[string]any{"workbench_id": newWorkbench(t, fx.d)}))
}

// TestOrchestratorClear_ChainLongerThanTheTriggerDepth: a console chat
// whose rows chain deeper than SQLite's trigger depth (1000) clears: its
// rows are detached before the delete, so no cascade walks the chain.
func TestOrchestratorClear_ChainLongerThanTheTriggerDepth(t *testing.T) {
	fx := newCmdFx(t)
	exec(t, fx.d, `INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id)
		WITH RECURSIVE k(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM k WHERE i < 1100)
		SELECT ?, 'assistant', 'x', 1, '' FROM k`, fx.conv)
	exec(t, fx.d, `UPDATE chat_messages SET parent_id = (SELECT MAX(p.id) FROM chat_messages p
		WHERE p.conversation_id = chat_messages.conversation_id AND p.id < chat_messages.id) WHERE conversation_id = ?`, fx.conv)
	requireOK(t, fx.do(cmdDesktop, "orchestrator.clear", map[string]any{"workbench_id": fx.wb}))
	assert.Equal(t, 0, fx.messages())
}

// attach plants a chat_attachments row of conv at path, bound to message
// (0 = pending).
func (fx *cmdFx) attach(conv, message int64, path string) {
	fx.t.Helper()
	exec(fx.t, fx.d, `INSERT INTO chat_attachments (conversation_id, message_id, name, mime, size, path, sha256, created_at)
		VALUES (?, NULLIF(?, 0), 'a.png', 'image/png', 1, ?, ?, 1)`, conv, message, path, filepath.Base(path))
}

// TestOrchestratorClear_RemovesSentFilesKeepsPending: Clear deletes the
// cleared messages' attachment rows in its transaction and names their
// files to FilesGone after the commit (#3014 F4); a pending file (the
// composer's, not sent) keeps its row and its file, and a sent row sharing
// a pending row's file (sha256 dedup) leaves that file alone. A refused
// clear names nothing. Without FilesGone (a crash between commit and
// removal) the rows are gone and the files stay until the chat goes.
func TestOrchestratorClear_RemovesSentFilesKeepsPending(t *testing.T) {
	fx := newCmdFx(t)
	owner := newOwnerTurn(t, fx.d, fx.conv, "look", "t2", time.Now())
	dir := t.TempDir()
	sent, pending := filepath.Join(dir, "sent.png"), filepath.Join(dir, "pending.png")
	fx.attach(fx.conv, owner, sent)
	fx.attach(fx.conv, 0, pending)
	fx.attach(fx.conv, owner, pending)
	release := holdLock(t, filepath.Dir(fx.file), turnLocksDirName, fx.conv)
	requireRefusedWith(t, fx.do(cmdDesktop, "orchestrator.clear", map[string]any{"workbench_id": fx.wb}), api.CodeReplyWaiting)
	assert.Empty(t, fx.filesGone, "a refused clear names no file")
	release()

	requireOK(t, fx.do(cmdDesktop, "orchestrator.clear", map[string]any{"workbench_id": fx.wb}))
	assert.Equal(t, [][]string{{sent}}, fx.filesGone)
	assert.Equal(t, []int{0}, fx.goneRows, "named after the commit")
	assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM chat_attachments WHERE conversation_id = ?`, fx.conv))
	assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM chat_attachments WHERE path = ? AND message_id IS NULL`, pending),
		"the pending file stays the composer's")

	// A replayed request (same request_id) rolls its transaction back: the
	// rows written since stay, and no file is named.
	replay := func() api.Response {
		raw, err := json.Marshal(map[string]any{"workbench_id": fx.wb, "request_id": "same"})
		require.NoError(t, err)
		return fx.tw.Call(context.Background(), api.Request{V: api.EnvelopeVersion, ID: "c", Command: "orchestrator.clear", Params: raw}, cmdDesktop)
	}
	requireOK(t, replay())
	later := filepath.Join(dir, "later.png")
	fx.attach(fx.conv, newOwnerTurn(t, fx.d, fx.conv, "again", "t3", time.Now()), later)
	requireOK(t, replay())
	assert.Len(t, fx.filesGone, 1, "a replay names no file")
	assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM chat_attachments WHERE path = ?`, later))

	// No FilesGone wired: the delete stands on its own.
	bare := newToolFx(t)
	r := &tower.Registry{}
	RegisterCommands(r, CommandDeps{Registry: bare.reg})
	tw := tower.New(bare.d, tower.Options{Registry: r})
	ownerMsg := newOwnerTurn(t, bare.d, bare.conv, "look", "t2", time.Now())
	exec(t, bare.d, `INSERT INTO chat_attachments (conversation_id, message_id, name, mime, size, path, sha256, created_at)
		VALUES (?, ?, 'a.png', 'image/png', 1, ?, 'x', 1)`, bare.conv, ownerMsg, sent)
	raw, err := json.Marshal(map[string]any{"workbench_id": bare.wb, "request_id": "r1"})
	require.NoError(t, err)
	requireOK(t, tw.Call(context.Background(), api.Request{V: api.EnvelopeVersion, ID: "c", Command: "orchestrator.clear", Params: raw}, cmdDesktop))
	assert.Zero(t, bare.count(`SELECT COUNT(*) FROM chat_attachments WHERE conversation_id = ?`, bare.conv))
}

// TestOrchestratorClear_KeepsActions: the action, undo and turn rows stay;
// the feed marks the turn's action cleared.
func TestOrchestratorClear_KeepsActions(t *testing.T) {
	fx := newCmdFx(t)
	fx.setSetting("auto_merge", "umbrella")
	act := fx.applied("set_watchman_setting", map[string]any{"key": "auto_merge", "value": "off"})
	actions := fx.count(`SELECT COUNT(*) FROM agent_actions`)
	undos := fx.count(`SELECT COUNT(*) FROM orchestrator_undo`)
	turns := fx.count(`SELECT COUNT(*) FROM orchestrator_turns`)
	require.Equal(t, 1, undos)
	require.Positive(t, turns)

	requireOK(t, fx.do(cmdPhone("chat"), "orchestrator.clear", map[string]any{"workbench_id": fx.wb}))
	assert.Equal(t, 0, fx.messages())
	assert.Equal(t, actions, fx.count(`SELECT COUNT(*) FROM agent_actions`))
	assert.Equal(t, undos, fx.count(`SELECT COUNT(*) FROM orchestrator_undo`))
	assert.Equal(t, turns, fx.count(`SELECT COUNT(*) FROM orchestrator_turns`))

	var found bool
	for _, e := range fx.feed() {
		require.NotEqual(t, "message", e.Kind, "no message is left")
		if e.Action != nil && e.Action.ActionID == act {
			found = true
			assert.True(t, e.Action.Cleared)
			require.NotNil(t, e.Action.Undo, "its undo link stays")
		}
	}
	assert.True(t, found)
}

// TestOrchestratorClear_RefusedWhileTurnRuns: a turn holds the compose turn
// lock; Clear refuses without waiting and deletes nothing.
func TestOrchestratorClear_RefusedWhileTurnRuns(t *testing.T) {
	fx := newCmdFx(t)
	release := holdLock(t, filepath.Dir(fx.file), turnLocksDirName, fx.conv)
	before := fx.messages()
	require.Positive(t, before)

	requireRefusedWith(t, fx.do(cmdDesktop, "orchestrator.clear", map[string]any{"workbench_id": fx.wb}), api.CodeReplyWaiting)
	assert.Equal(t, before, fx.messages())

	release()
	requireOK(t, fx.do(cmdDesktop, "orchestrator.clear", map[string]any{"workbench_id": fx.wb}))
	assert.Equal(t, 0, fx.messages())
}

// TestOrchestratorConfirm_PhoneApproveOnce: two approvals give one write; a
// reject after the approve changes nothing.
func TestOrchestratorConfirm_PhoneApproveOnce(t *testing.T) {
	fx := newCmdFx(t)
	row := fx.pendingLoosening()
	sha := tools.ArgsSHA256(row.ArgsJSON)
	phone := cmdPhone("chat", "permissions")

	requireOK(t, fx.confirm(phone, row.ID, "approve", sha))
	assert.Equal(t, "applied", fx.action(row.ID).Status)
	assert.Equal(t, "umbrella", fx.setting("auto_merge"))
	assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM orchestrator_undo WHERE action_id = ?`, row.ID))

	requireRefusedWith(t, fx.confirm(phone, row.ID, "approve", sha), api.CodeChanged)
	requireRefusedWith(t, fx.confirm(phone, row.ID, "reject", sha), api.CodeChanged)
	assert.Equal(t, "applied", fx.action(row.ID).Status)
	assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM orchestrator_undo WHERE action_id = ?`, row.ID))

	// A reject of another card rejects it, and runs nothing.
	fx.setSetting("review_plan", "me")
	rc, err := fx.call("set_watchman_setting", map[string]any{"key": "review_plan", "value": "watchman"})
	require.NoError(t, err)
	require.Equal(t, "pending", rc.Status)
	requireOK(t, fx.confirm(phone, rc.ActionID, "reject", tools.ArgsSHA256(fx.action(rc.ActionID).ArgsJSON)))
	assert.Equal(t, "rejected", fx.action(rc.ActionID).Status)
	assert.Equal(t, "me", fx.setting("review_plan"))
}

// TestAgent07_OrchestratorConfirmIsPhoneOwnerOnly: confirm is refused over
// the socket (the signed Desktop too), without the permissions grant, with
// a missing or different hash, and for a main chat's action; nothing runs.
func TestAgent07_OrchestratorConfirmIsPhoneOwnerOnly(t *testing.T) {
	fx := newCmdFx(t)
	row := fx.pendingLoosening()
	sha := tools.ArgsSHA256(row.ArgsJSON)
	main := exec(t, fx.d, `INSERT INTO chat_conversations (title, created_at, updated_at) VALUES ('main', 0, 0)`)
	mainAct := exec(t, fx.d, `INSERT INTO agent_actions (tool, args_json, reason, surface, conversation_id, status, created_at)
		VALUES ('set_watchman_setting', ?, 'asked', 'chat', ?, 'pending', '2026-12-10T09:00:00Z')`, row.ArgsJSON, main)

	cases := []struct {
		name     string
		origin   tower.Origin
		id       int64
		decision string
		sha      string
		code     api.RefusalCode
	}{
		{"signed Desktop", cmdDesktop, row.ID, "approve", sha, api.CodeNotPermitted},
		{"terminal agent", cmdAgent, row.ID, "approve", sha, api.CodeNotPermitted},
		{"phone without permissions", cmdPhone("chat"), row.ID, "approve", sha, api.CodeNotPermitted},
		{"no hash on approve", cmdPhone("permissions"), row.ID, "approve", "", api.CodeUnsupported},
		{"no hash on reject", cmdPhone("permissions"), row.ID, "reject", "", api.CodeUnsupported},
		{"other hash on approve", cmdPhone("permissions"), row.ID, "approve", tools.ArgsSHA256(`{}`), api.CodeArgsChanged},
		{"other hash on reject", cmdPhone("permissions"), row.ID, "reject", tools.ArgsSHA256(`{}`), api.CodeArgsChanged},
		{"main chat's action", cmdPhone("permissions"), mainAct, "approve", sha, api.CodeNotFound},
		{"unknown decision", cmdPhone("permissions"), row.ID, "always", sha, api.CodeUnsupported},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			requireRefusedWith(t, fx.confirm(c.origin, c.id, c.decision, c.sha), c.code)
			assert.Equal(t, "pending", fx.action(row.ID).Status)
			assert.Equal(t, "pending", fx.action(mainAct).Status)
			assert.Equal(t, "off", fx.setting("auto_merge"))
		})
	}
}

// TestAgent07_OrchestratorUndoClearNeedDesktop: over the socket undo and
// clear run only for the signed Desktop; over the hub only for a paired
// phone holding the `permissions` (undo) or `chat` (clear) grant. A
// terminal's call, and a phone's without that grant, change nothing.
func TestAgent07_OrchestratorUndoClearNeedDesktop(t *testing.T) {
	fx := newCmdFx(t)
	fx.setSetting("auto_merge", "umbrella")
	act := fx.applied("set_watchman_setting", map[string]any{"key": "auto_merge", "value": "off"})
	actions := fx.count(`SELECT COUNT(*) FROM agent_actions`)
	msgs := fx.messages()

	for name, o := range map[string]tower.Origin{"terminal agent": cmdAgent, "unsigned app": cmdUnsigned} {
		t.Run(name, func(t *testing.T) {
			requireRefusedWith(t, fx.do(o, "orchestrator.undo", map[string]any{"workbench_id": fx.wb, "action_id": act}), api.CodeNotPermitted)
			requireRefusedWith(t, fx.do(o, "orchestrator.clear", map[string]any{"workbench_id": fx.wb}), api.CodeNotPermitted)
			requireRefusedWith(t, fx.do(o, "orchestrator.now_refresh", map[string]any{"workbench_id": fx.wb}), api.CodeNotPermitted)
			assert.Equal(t, actions, fx.count(`SELECT COUNT(*) FROM agent_actions`))
			assert.Equal(t, msgs, fx.messages())
			assert.Equal(t, "off", fx.setting("auto_merge"))
			assert.Empty(t, fx.refreshs)
		})
	}
	// A phone without the command's own grant: another grant does not do.
	for name, c := range map[string]struct {
		undo, clear tower.Origin
	}{"no grants": {cmdPhone(), cmdPhone()}, "the other grant": {cmdPhone("chat"), cmdPhone("permissions")}} {
		t.Run("phone, "+name, func(t *testing.T) {
			requireRefusedWith(t, fx.do(c.undo, "orchestrator.undo", map[string]any{"workbench_id": fx.wb, "action_id": act}), api.CodeNotPermitted)
			requireRefusedWith(t, fx.do(c.clear, "orchestrator.clear", map[string]any{"workbench_id": fx.wb}), api.CodeNotPermitted)
			assert.Equal(t, actions, fx.count(`SELECT COUNT(*) FROM agent_actions`))
			assert.Equal(t, msgs, fx.messages())
			assert.Equal(t, "off", fx.setting("auto_merge"))
		})
	}

	// The signed Desktop's undo writes its own row; undoing a tightening
	// loosens, and the owner's tap is its approval.
	resp := fx.do(cmdDesktop, "orchestrator.undo", map[string]any{"workbench_id": fx.wb, "action_id": act})
	requireOK(t, resp)
	var res api.OrchestratorUndoResult
	require.NoError(t, json.Unmarshal(resp.Result, &res))
	assert.Equal(t, api.OrchestratorUndoResult{Applied: true, Text: "Undone"}, res)
	assert.Equal(t, "umbrella", fx.setting("auto_merge"))
	assert.Equal(t, actions+1, fx.count(`SELECT COUNT(*) FROM agent_actions`))
	assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM agent_actions WHERE tool = 'undo' AND status = 'applied' AND conversation_id = ?`, fx.conv))

	// A second undo of the same action writes nothing new.
	resp = fx.do(cmdDesktop, "orchestrator.undo", map[string]any{"workbench_id": fx.wb, "action_id": act})
	requireOK(t, resp)
	require.NoError(t, json.Unmarshal(resp.Result, &res))
	assert.Equal(t, api.OrchestratorUndoResult{Text: "already undone"}, res)
	assert.Equal(t, "umbrella", fx.setting("auto_merge"))

	// Another workbench's action is not found.
	requireRefusedWith(t, fx.do(cmdDesktop, "orchestrator.undo", map[string]any{"workbench_id": newWorkbench(t, fx.d), "action_id": act}),
		api.CodeNotFound)

	// A paired phone with the grant: undo with `permissions`, clear with `chat`.
	again := fx.applied("set_watchman_setting", map[string]any{"key": "auto_merge", "value": "off"})
	resp = fx.do(cmdPhone("permissions"), "orchestrator.undo", map[string]any{"workbench_id": fx.wb, "action_id": again})
	requireOK(t, resp)
	require.NoError(t, json.Unmarshal(resp.Result, &res))
	assert.Equal(t, api.OrchestratorUndoResult{Applied: true, Text: "Undone"}, res)
	assert.Equal(t, "umbrella", fx.setting("auto_merge"))
	require.Positive(t, fx.messages())
	requireOK(t, fx.do(cmdPhone("chat"), "orchestrator.clear", map[string]any{"workbench_id": fx.wb}))
	assert.Equal(t, 0, fx.messages())
}

// TestOrchestratorCommands_HubNeedsGrant: each write, called over the hub
// with no grants, is refused before it changes anything.
func TestOrchestratorCommands_HubNeedsGrant(t *testing.T) {
	fx := newCmdFx(t)
	row := fx.pendingLoosening()
	msgs := fx.messages()
	bare := cmdPhone()
	for _, c := range []struct {
		command string
		params  map[string]any
	}{
		{"orchestrator.now_refresh", map[string]any{"workbench_id": fx.wb}},
		{"orchestrator.undo", map[string]any{"workbench_id": fx.wb, "action_id": row.ID}},
		{"orchestrator.clear", map[string]any{"workbench_id": fx.wb}},
		{"orchestrator.confirm", map[string]any{"action_id": row.ID, "decision": "approve", "args_sha256": tools.ArgsSHA256(row.ArgsJSON)}},
	} {
		t.Run(c.command, func(t *testing.T) {
			requireRefusedWith(t, fx.do(bare, c.command, c.params), api.CodeNotPermitted)
			assert.Equal(t, "pending", fx.action(row.ID).Status)
			assert.Equal(t, msgs, fx.messages())
			assert.Empty(t, fx.refreshs)
		})
	}

	// With its grant each goes through.
	resp := fx.do(cmdPhone("chat"), "orchestrator.now_refresh", map[string]any{"workbench_id": fx.wb})
	requireOK(t, resp)
	assert.JSONEq(t, `{"started":true}`, string(resp.Result))
	assert.Equal(t, []int64{fx.wb}, fx.refreshs)
}

// TestOrchestratorCommands_Unwired: a missing dependency answers
// unsupported, and the reads still work.
func TestOrchestratorCommands_Unwired(t *testing.T) {
	fx := newCmdFx(t)
	r := &tower.Registry{}
	RegisterCommands(r, CommandDeps{})
	fx.tw = tower.New(fx.d, tower.Options{Registry: r})
	requireRefusedWith(t, fx.do(cmdDesktop, "orchestrator.now_refresh", map[string]any{"workbench_id": fx.wb}), api.CodeUnsupported)
	requireRefusedWith(t, fx.do(cmdDesktop, "orchestrator.undo", map[string]any{"workbench_id": fx.wb, "action_id": 1}), api.CodeUnsupported)
	requireRefusedWith(t, fx.confirm(cmdPhone("permissions"), 1, "approve", "x"), api.CodeUnsupported)
	assert.NotEmpty(t, fx.feed())
	requireOK(t, fx.do(cmdDesktop, "orchestrator.setup", map[string]any{"workbench_id": fx.wb}))
}

// TestOrchestratorCommands_ReadsMirror: the feed and the setup reach the
// api types whole (mirror refuses a field the api type lacks), and every
// payload kind maps.
func TestOrchestratorCommands_ReadsMirror(t *testing.T) {
	fx := newCmdFx(t)
	at := time.Now().Add(-time.Hour)
	s := newSession(t, fx.d, fx.wb, "billing", 0)
	newItem(t, fx.d, fx.wb, s, "Ship?", at)
	newCoach(t, fx.d, fx.wb, "Run the tests first", at)
	fx.setSetting("auto_merge", "umbrella")
	fx.applied("set_watchman_setting", map[string]any{"key": "auto_merge", "value": "off"})

	entries, err := Feed(context.Background(), fx.d, fx.wb, time.Time{})
	require.NoError(t, err)
	got := fx.feed()
	require.Len(t, got, len(entries))
	kinds := map[string]bool{}
	for i, e := range got {
		assert.Equal(t, entries[i].SortKey, e.SortKey)
		kinds[e.Kind] = true
	}
	for _, k := range []string{"message", "action", "watchman", "coach"} {
		assert.True(t, kinds[k], k)
	}

	// since leaves older lines out; an unreadable one is refused.
	resp := fx.do(cmdDesktop, "orchestrator.feed", map[string]any{"workbench_id": fx.wb, "since": time.Now().Add(time.Hour).Format(time.RFC3339)})
	requireOK(t, resp)
	requireRefusedWith(t, fx.do(cmdDesktop, "orchestrator.feed", map[string]any{"workbench_id": fx.wb, "since": "yesterday"}), api.CodeUnsupported)

	resp = fx.do(cmdPhone(), "orchestrator.setup", map[string]any{"workbench_id": fx.wb})
	requireOK(t, resp)
	var setup api.OrchestratorSetup
	require.NoError(t, json.Unmarshal(resp.Result, &setup))
	assert.Equal(t, fx.wb, setup.WorkbenchID)
	assert.Equal(t, "off", setup.Watchman.Settings["auto_merge"].Value)
}

// TestOrchestratorCommands_MirrorCoversEveryField: every JSON field of the
// orchestrator's read types has its api twin (a merge card included).
func TestOrchestratorCommands_MirrorCoversEveryField(t *testing.T) {
	full := Entry{ID: "x", At: time.Now(), Kind: EntryMerge,
		Message:  &MessageEntry{MessageID: 1},
		Action:   &ActionEntry{ActionID: 1, Undo: &ActionUndo{Kind: "k"}, Interrupted: "i"},
		Watchman: &WatchmanEntry{Items: []WatchmanItemEntry{{ID: 1, At: time.Now()}}},
		Merge:    &MergeEntry{ItemID: 1, Since: time.Now(), Card: db.OwnerMergeCard{PR: 1, NotLandedAt: "n"}},
		Coach:    &CoachEntry{ProposalID: 1}}
	var e api.OrchestratorEntry
	require.NoError(t, mirror(full, &e))
	require.NotNil(t, e.Merge)
	assert.Equal(t, "n", e.Merge.Card.NotLandedAt)

	rec := SetupRecord{Columns: []SetupColumn{{ID: 1}}, Watchman: SetupWatchman{
		Settings: map[string]SetupSetting{"auto_merge": {Value: "off"}}, Limits: []SetupLimit{{ID: 1}}}}
	var s api.OrchestratorSetup
	require.NoError(t, mirror(rec, &s))

	type extra struct {
		Entry
		Surprise string `json:"surprise"`
	}
	require.Error(t, mirror(extra{Entry: full, Surprise: "x"}, &e), "a field the api lacks fails")
}

// TestOrchestratorClear_RecheckedInsideWrite: a merge that moves the chat to
// another workbench between Clear's lookup and its write deletes nothing.
func TestOrchestratorClear_RecheckedInsideWrite(t *testing.T) {
	fx := newCmdFx(t)
	before := fx.messages()
	require.Positive(t, before)
	survivor := newWorkbench(t, fx.d)
	clearLocked = func() {
		exec(t, fx.d, `UPDATE chat_conversations SET context_id = ? WHERE id = ?`, fmt.Sprint(survivor), fx.conv)
	}
	t.Cleanup(func() { clearLocked = nil })

	requireRefusedWith(t, fx.do(cmdDesktop, "orchestrator.clear", map[string]any{"workbench_id": fx.wb}), api.CodeChanged)
	assert.Equal(t, before, fx.messages(), "the survivor's chat keeps its messages")
}

// TestOrchestratorNowRefresh_ReplayNeverBuildsTwice: a resend of a request
// whose done row never committed does not start a second build.
func TestOrchestratorNowRefresh_ReplayNeverBuildsTwice(t *testing.T) {
	fx := newCmdFx(t)
	params := map[string]any{"workbench_id": fx.wb, "request_id": "same"}
	raw, err := json.Marshal(params)
	require.NoError(t, err)
	call := func() api.Response {
		return fx.tw.Call(context.Background(), api.Request{V: api.EnvelopeVersion, ID: "c", Command: "orchestrator.now_refresh", Params: raw}, cmdDesktop)
	}
	requireOK(t, call())
	require.Len(t, fx.refreshs, 1)
	// The done row's commit failed: only a begun row would be left.
	res, err := fx.d.Exec(`UPDATE tower_requests SET state = 'begun', result_json = '' WHERE request_id = 'same'`)
	require.NoError(t, err)
	n, err := res.RowsAffected()
	require.NoError(t, err)
	require.EqualValues(t, 1, n)

	assert.NotEqual(t, api.StatusOK, call().Status)
	assert.Len(t, fx.refreshs, 1, "no second build")
}

// TestOrchestratorConfirm_DeletedChatRefused: an action of a chat deleted
// since stays undecided; nothing is written.
func TestOrchestratorConfirm_DeletedChatRefused(t *testing.T) {
	fx := newCmdFx(t)
	row := fx.pendingLoosening()
	_, err := fx.d.Exec(`PRAGMA foreign_keys = OFF`)
	require.NoError(t, err)
	_, err = fx.d.Exec(`DELETE FROM chat_conversations WHERE id = ?`, fx.conv)
	require.NoError(t, err)
	require.Equal(t, "pending", fx.action(row.ID).Status, "the action row outlives its chat")

	requireRefusedWith(t, fx.confirm(cmdPhone("permissions"), row.ID, "approve", tools.ArgsSHA256(row.ArgsJSON)), api.CodeNotFound)
	assert.Equal(t, "pending", fx.action(row.ID).Status)
	assert.Equal(t, "off", fx.setting("auto_merge"))
}

// TestOrchestratorConfirm_ApplyFailureSurfaces: an approval whose run cannot
// start (the apply lock cannot be taken) is not answered ok.
func TestOrchestratorConfirm_ApplyFailureSurfaces(t *testing.T) {
	fx := newCmdFx(t)
	row := fx.pendingLoosening()
	lock, err := ApplyLockPath(fx.file, fx.conv)
	require.NoError(t, err)
	require.NoError(t, os.RemoveAll(filepath.Dir(lock)))
	require.NoError(t, os.WriteFile(filepath.Dir(lock), nil, 0o600)) // no directory can be made there

	resp := fx.confirm(cmdPhone("permissions"), row.ID, "approve", tools.ArgsSHA256(row.ArgsJSON))
	assert.NotEqual(t, api.StatusOK, resp.Status, "a run that never started is not ok")
	assert.Equal(t, "off", fx.setting("auto_merge"))
}

// TestOrchestratorConfirm_RejectHashAnyCase: reject reads the hash as
// ApproveSeen does, case aside.
func TestOrchestratorConfirm_RejectHashAnyCase(t *testing.T) {
	fx := newCmdFx(t)
	row := fx.pendingLoosening()
	requireOK(t, fx.confirm(cmdPhone("permissions"), row.ID, "reject", strings.ToUpper(tools.ArgsSHA256(row.ArgsJSON))))
	assert.Equal(t, "rejected", fx.action(row.ID).Status)
}

// TestOrchestratorFeed_SinceFullCutoff: one fractional cutoff holds for
// every source, against each entry's own time (an action's is its owner
// message's when that is later).
func TestOrchestratorFeed_SinceFullCutoff(t *testing.T) {
	fx := newCmdFx(t)
	base := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	since := base.Add(500 * time.Millisecond)
	early := newMessage(t, fx.d, fx.conv, "assistant", "before the cutoff", "t8", base.Add(200*time.Millisecond))
	earlyAct := newAction(t, fx.d, fx.conv, fx.wb, "set_project_goal", "t8", base)
	asked := newMessage(t, fx.d, fx.conv, "user", "after the cutoff", "t9", base.Add(700*time.Millisecond))
	lateAct := newAction(t, fx.d, fx.conv, fx.wb, "set_project_goal", "t9", base) // its owner message is at .700
	s := newSession(t, fx.d, fx.wb, "billing", 0)
	earlyItem := newItem(t, fx.d, fx.wb, s, "Before?", base)
	lateItem := newItem(t, fx.d, fx.wb, s, "After?", base.Add(time.Second))

	entries, err := Feed(context.Background(), fx.d, fx.wb, since)
	require.NoError(t, err)
	got := map[string]bool{}
	for _, e := range entries {
		assert.False(t, e.At.Before(since), "%s at %s is older than the cutoff", e.ID, e.At)
		switch {
		case e.Message != nil:
			got[fmt.Sprint("m", e.Message.MessageID)] = true
		case e.Action != nil:
			got[fmt.Sprint("a", e.Action.ActionID)] = true
		case e.Watchman != nil:
			for _, it := range e.Watchman.Items {
				got[fmt.Sprint("w", it.ID)] = true
			}
		}
	}
	assert.False(t, got[fmt.Sprint("m", early)])
	assert.False(t, got[fmt.Sprint("a", earlyAct)])
	assert.False(t, got[fmt.Sprint("w", earlyItem)])
	assert.True(t, got[fmt.Sprint("m", asked)])
	assert.True(t, got[fmt.Sprint("a", lateAct)])
	assert.True(t, got[fmt.Sprint("w", lateItem)])
}

// TestOrchestratorUndo_AnswerWorded: an undo left pending or running reads
// as a sentence, not a raw status.
func TestOrchestratorUndo_AnswerWorded(t *testing.T) {
	for _, st := range []string{"pending", "approved", "executing", "rejected"} {
		got := undoAnswer(&db.AgentAction{Status: st}).Text
		assert.NotContains(t, got, st)
		assert.NotEmpty(t, got)
	}
}

// TestOrchestratorConfirm_RetryAfterApplyFailed: an approval whose run never
// started stays approved; the phone's retry with the same hash runs it, and
// a third tap does nothing.
func TestOrchestratorConfirm_RetryAfterApplyFailed(t *testing.T) {
	fx := newCmdFx(t)
	row := fx.pendingLoosening()
	sha := tools.ArgsSHA256(row.ArgsJSON)
	phone := cmdPhone("permissions")
	lock, err := ApplyLockPath(fx.file, fx.conv)
	require.NoError(t, err)
	require.NoError(t, os.RemoveAll(filepath.Dir(lock)))
	require.NoError(t, os.WriteFile(filepath.Dir(lock), nil, 0o600))

	assert.NotEqual(t, api.StatusOK, fx.confirm(phone, row.ID, "approve", sha).Status)
	require.Equal(t, "approved", fx.action(row.ID).Status)
	require.NoError(t, os.Remove(filepath.Dir(lock)))

	requireRefusedWith(t, fx.confirm(phone, row.ID, "approve", tools.ArgsSHA256(`{}`)), api.CodeArgsChanged)
	requireRefusedWith(t, fx.confirm(phone, row.ID, "reject", sha), api.CodeChanged)
	assert.Equal(t, "approved", fx.action(row.ID).Status)

	requireOK(t, fx.confirm(phone, row.ID, "approve", sha))
	assert.Equal(t, "applied", fx.action(row.ID).Status)
	assert.Equal(t, "umbrella", fx.setting("auto_merge"))

	requireRefusedWith(t, fx.confirm(phone, row.ID, "approve", sha), api.CodeChanged)
	assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM orchestrator_undo WHERE action_id = ?`, row.ID))
}

// TestOrchestratorFeed_InterruptedBeforeCutoff: an interrupted action older
// than since is left out, not looked up.
func TestOrchestratorFeed_InterruptedBeforeCutoff(t *testing.T) {
	fx := newCmdFx(t)
	base := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	act := newAction(t, fx.d, fx.conv, fx.wb, "set_project_goal", "t9", base)
	_, err := fx.d.Exec(`UPDATE agent_actions SET status = 'failed', error = ? WHERE id = ?`, InterruptedReason, act)
	require.NoError(t, err)
	var entries []Entry
	require.NotPanics(t, func() {
		entries, err = Feed(context.Background(), fx.d, fx.wb, base.Add(500*time.Millisecond))
	})
	require.NoError(t, err)
	for _, e := range entries {
		assert.False(t, e.Action != nil && e.Action.ActionID == act)
	}
}

// TestOrchestratorConfirm_RetryOnlyAfterACard: an approved row that never had
// a Confirm card (execute trust) is not run by the phone's approve.
func TestOrchestratorConfirm_RetryOnlyAfterACard(t *testing.T) {
	fx := newCmdFx(t)
	row := fx.pendingLoosening()
	_, err := fx.d.Exec(`UPDATE agent_actions SET status = 'approved', trust_at_create = 'execute' WHERE id = ?`, row.ID)
	require.NoError(t, err)

	requireRefusedWith(t, fx.confirm(cmdPhone("permissions"), row.ID, "approve", tools.ArgsSHA256(row.ArgsJSON)), api.CodeChanged)
	assert.Equal(t, "approved", fx.action(row.ID).Status)
	assert.Equal(t, "off", fx.setting("auto_merge"))
}

// TestOrchestratorFeed_MessageCutAtItsDecodedTime: a message whose stored
// time decodes just before since is left out, as the cutoff says.
func TestOrchestratorFeed_MessageCutAtItsDecodedTime(t *testing.T) {
	fx := newCmdFx(t)
	base := time.Date(2026, 12, 10, 9, 0, 0, 123456789, time.UTC)
	since := time.Time{}
	for i := range 1000 {
		at := base.Add(time.Duration(i))
		if unixTime(float64(at.UnixNano()) / 1e9).Before(at) {
			since = at
			break
		}
	}
	require.False(t, since.IsZero(), "a time whose stored form decodes earlier")
	msg := newMessage(t, fx.d, fx.conv, "assistant", "at the cutoff", "t9", since)
	entries, err := Feed(context.Background(), fx.d, fx.wb, since)
	require.NoError(t, err)
	for _, e := range entries {
		assert.False(t, e.At.Before(since), e.ID)
		assert.False(t, e.Message != nil && e.Message.MessageID == msg)
	}
}
