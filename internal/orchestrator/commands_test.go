package orchestrator

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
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
}

func newCmdFx(t *testing.T) *cmdFx {
	t.Helper()
	fx := &cmdFx{toolFx: newToolFx(t)}
	// The commands read the workbench's console chat, not the goal chat the
	// tools run on.
	fx.conv = newChat(t, fx.d, fx.wb)
	newOwnerTurn(t, fx.d, fx.conv, "do it", "c1", time.Now())
	r := &tower.Registry{}
	RegisterCommands(r, CommandDeps{Registry: fx.reg, Refresh: func(wb int64) bool {
		fx.refreshs = append(fx.refreshs, wb)
		return true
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

// pendingRow is a console card waiting on the owner's Confirm.
func (fx *cmdFx) pendingRow() *db.AgentAction {
	fx.t.Helper()
	id := newAction(fx.t, fx.d, fx.conv, fx.wb, "stop_session", "c1", time.Now())
	exec(fx.t, fx.d, `UPDATE agent_actions SET status = 'pending' WHERE id = ?`, id)
	return fx.action(id)
}

// TestOrchestratorClear: the Desktop's Clear deletes every message of the
// chat; another workbench's chat keeps its own.
func TestOrchestratorClear(t *testing.T) {
	fx := newCmdFx(t)
	newMessage(t, fx.d, fx.conv, "assistant", "done", "c1", time.Now())
	other := newWorkbench(t, fx.d)
	otherConv := newChat(t, fx.d, other)
	newMessage(t, fx.d, otherConv, "user", "keep me", "o1", time.Now())
	require.Equal(t, 2, fx.messages())

	requireOK(t, fx.do(cmdDesktop, "orchestrator.clear", map[string]any{"workbench_id": fx.wb}))
	assert.Equal(t, 0, fx.messages())
	assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM chat_messages WHERE conversation_id = ?`, otherConv))
	assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM chat_conversations WHERE id = ?`, fx.conv), "the chat stays")

	// Twice is fine, and a workbench with no chat yet clears nothing.
	requireOK(t, fx.do(cmdDesktop, "orchestrator.clear", map[string]any{"workbench_id": fx.wb}))
	requireOK(t, fx.do(cmdPhone("chat"), "orchestrator.clear", map[string]any{"workbench_id": newWorkbench(t, fx.d)}))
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

// TestOrchestratorCommands_HubNeedsGrant: each write, called over the hub
// with no grants, is refused before it changes anything.
func TestOrchestratorCommands_HubNeedsGrant(t *testing.T) {
	fx := newCmdFx(t)
	row := fx.pendingRow()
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
	requireRefusedWith(t, fx.do(cmdPhone("permissions"), "orchestrator.confirm",
		map[string]any{"action_id": 1, "decision": "approve", "args_sha256": "x"}), api.CodeUnsupported)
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
	_, err := db.SetWatchmanProjectSetting(fx.d, fx.wb, "auto_merge", "off", at)
	require.NoError(t, err)
	newAction(t, fx.d, fx.conv, fx.wb, "stop_session", "c1", at)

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
