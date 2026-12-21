package watchmanact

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

	"watchtower/internal/db"
	"watchtower/internal/tower"
	"watchtower/internal/tower/api"
)

var (
	phoneAllowed = tower.Origin{Transport: "hub", Device: "phone", Grants: []string{"permissions"}}
	macDesktop   = tower.Origin{Transport: "socket", Desktop: func(context.Context) error { return nil }}
)

func settingsTower(t *testing.T) (*tower.Tower, *db.DB, int64) {
	t.Helper()
	d := db.OpenTestDB(t)
	// The daemon's pool: a handler that used the DB inside its own
	// transaction would hang here.
	d.SetMaxOpenConns(1)
	wb, err := d.CreateWorkbench("acme-web", t.TempDir())
	require.NoError(t, err)
	r := &tower.Registry{}
	RegisterCommands(r)
	return tower.New(d, tower.Options{Registry: r, Now: func() time.Time { return time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC) }}), d, wb
}

// queuedMerge queues a merge item of wb, its session handed to Watchman, that
// does not wait for the owner yet.
func queuedMerge(t *testing.T, d *db.DB, wb int64) (item int64) {
	t.Helper()
	require.NoError(t, d.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: 5, ArmedAt: time.Now(), ArmedBy: "cli"}))
	require.NoError(t, d.WithTx(func(tx *sql.Tx) (err error) {
		item, _, err = db.QueueWatchmanMergeTx(tx, db.WatchmanItem{WorkbenchID: wb, SessionID: 5, RefKind: "round", RefID: 7,
			Question: "feature/billing", CreatedAt: time.Now()})
		return err
	}))
	return item
}

func waitForOwner(t *testing.T, d *db.DB, item int64, card string) {
	t.Helper()
	_, err := d.Exec(`UPDATE watchman_items SET owner_merge_since = '2026-12-01T10:00:00Z', owner_merge_card = ? WHERE id = ?`, card, item)
	require.NoError(t, err)
}

// mergeGesture is the item's stored gesture and its stamp ("" = none).
func mergeGesture(t *testing.T, d *db.DB, item int64) (ask, at string) {
	t.Helper()
	require.NoError(t, d.QueryRow(`SELECT COALESCE(owner_merge_ask, ''), COALESCE(owner_merge_ask_at, '') FROM watchman_items WHERE id = ?`, item).Scan(&ask, &at))
	return ask, at
}

const failedTaskCard = `{"pr":0,"base":"feature/billing","branch":"wt/7-invoices","title":"Invoices","not_landed_at":"2026-12-01T11:00:00Z"}`

func mergedParams(id string, item int64, anyway bool) api.WatchmanMergedRequest {
	return api.WatchmanMergedRequest{WriteParams: api.WriteParams{RequestID: id}, Item: item, Anyway: anyway}
}

func callSettings(t *testing.T, tw *tower.Tower, o tower.Origin, command string, params any) api.Response {
	t.Helper()
	raw, err := json.Marshal(params)
	require.NoError(t, err)
	return tw.Call(context.Background(), api.Request{V: api.EnvelopeVersion, ID: "c", Command: command, Params: raw}, o)
}

func requireRefused(t *testing.T, resp api.Response, code api.RefusalCode) {
	t.Helper()
	require.Equal(t, api.StatusRefused, resp.Status, string(resp.Result))
	require.NotNil(t, resp.Refusal)
	assert.Equal(t, code, resp.Refusal.Code, resp.Refusal.Sentence)
	assert.NotEqual(t, tower.FaultSentence, resp.Refusal.Sentence, "worded for the owner")
}

func setup(t *testing.T, d *db.DB, wb int64) (autoMerge, goal string) {
	t.Helper()
	require.NoError(t, d.QueryRow(`SELECT COALESCE((SELECT value FROM watchman_project_settings
		WHERE workbench_id = ? AND key = 'auto_merge'), '')`, wb).Scan(&autoMerge))
	goal, err := d.WatchmanInstruction("workbench", wb)
	require.NoError(t, err)
	return autoMerge, goal
}

func settingsParams(id string, wb int64, key string, value, goal *string) api.WatchmanSettingsSetRequest {
	return api.WatchmanSettingsSetRequest{WriteParams: api.WriteParams{RequestID: id}, WorkbenchID: wb, Key: key, Value: value, Goal: goal}
}

// deniedOrigins are the callers without the owner's permissions grant.
var deniedOrigins = map[string]tower.Origin{
	"phone without grants":    {Transport: "hub", Device: "phone"},
	"phone with typing only":  {Transport: "hub", Device: "phone", Grants: []string{"typing"}},
	"socket, no Desktop":      {Transport: "socket"},
	"socket, unsigned caller": {Transport: "socket", Desktop: func(context.Context) error { return errors.New("unsigned") }},
	"socket claiming a grant": {Transport: "socket", Grants: []string{"permissions"}},
}

func TestWatchmanSettingsSet_NeedsPermissionsGrant(t *testing.T) {
	tw, d, wb := settingsTower(t)
	off, goal := "off", "Ship billing"
	for name, o := range deniedOrigins {
		t.Run(name, func(t *testing.T) {
			requireRefused(t, callSettings(t, tw, o, "watchman.settings_set", settingsParams("r1", wb, "auto_merge", &off, &goal)), api.CodeNotPermitted)
			merge, g := setup(t, d, wb)
			assert.Empty(t, merge+g)
		})
	}
	resp := callSettings(t, tw, phoneAllowed, "watchman.settings_set", settingsParams("r1", wb, "auto_merge", &off, &goal))
	require.Equal(t, api.StatusOK, resp.Status, resp.Refusal)
	assert.JSONEq(t, `{"prev":{"auto_merge":"","goal":""}}`, string(resp.Result))
	merge, g := setup(t, d, wb)
	assert.Equal(t, "off", merge)
	assert.Equal(t, "Ship billing", g)

	inherit := ""
	resp = callSettings(t, tw, macDesktop, "watchman.settings_set", settingsParams("r2", wb, "auto_merge", &inherit, nil))
	require.Equal(t, api.StatusOK, resp.Status, resp.Refusal)
	assert.JSONEq(t, `{"prev":{"auto_merge":"off"}}`, string(resp.Result))
	merge, g = setup(t, d, wb)
	assert.Empty(t, merge)
	assert.Equal(t, "Ship billing", g, "no goal in the call leaves it")
}

func TestWatchmanSettingsSet_RepeatWritesOnce(t *testing.T) {
	tw, d, wb := settingsTower(t)
	off, umbrella := "off", "umbrella"
	first := callSettings(t, tw, phoneAllowed, "watchman.settings_set", settingsParams("r1", wb, "auto_merge", &off, nil))
	require.Equal(t, api.StatusOK, first.Status, first.Refusal)
	_, err := db.SetWatchmanProjectSetting(d, wb, "auto_merge", umbrella, time.Now())
	require.NoError(t, err)
	again := callSettings(t, tw, phoneAllowed, "watchman.settings_set", settingsParams("r1", wb, "auto_merge", &off, nil))
	require.Equal(t, api.StatusOK, again.Status, again.Refusal)
	assert.JSONEq(t, string(first.Result), string(again.Result))
	merge, _ := setup(t, d, wb)
	assert.Equal(t, umbrella, merge, "the repeat must not overwrite the newer choice")
}

func TestWatchmanSettingsSet_Refusals(t *testing.T) {
	tw, d, wb := settingsTower(t)
	off, bad, goal := "off", "sometimes", "Ship billing"
	empty, nul, huge := "", "a\x00b", strings.Repeat("a", db.WatchmanInstructionMaxBytes+1)
	for name, c := range map[string]struct {
		wb          int64
		key         string
		value, goal *string
		code        api.RefusalCode
	}{
		"nothing to save":     {wb, "", nil, nil, api.CodeUnsupported},
		"key without a value": {wb, "auto_merge", nil, &goal, api.CodeUnsupported},
		"value without a key": {wb, "", &off, &goal, api.CodeUnsupported},
		"unknown key":         {wb, "nope", &empty, &goal, api.CodeUnsupported},
		"unknown value":       {wb, "auto_merge", &bad, &goal, api.CodeUnsupported},
		"goal with a NUL":     {wb, "auto_merge", &off, &nul, api.CodeUnsupported},
		"goal too big":        {wb, "auto_merge", &off, &huge, api.CodeUnsupported},
		"no workbench":        {wb + 100, "auto_merge", &off, nil, api.CodeNotFound},
		"no workbench, goal":  {wb + 100, "", nil, &goal, api.CodeNotFound},
	} {
		t.Run(name, func(t *testing.T) {
			requireRefused(t, callSettings(t, tw, phoneAllowed, "watchman.settings_set", settingsParams("r1", c.wb, c.key, c.value, c.goal)), c.code)
		})
	}
	merge, g := setup(t, d, wb)
	assert.Empty(t, merge+g)
}

func TestWatchmanMergedCommand_Refusals(t *testing.T) {
	tw, d, wb := settingsTower(t)
	item := queuedMerge(t, d, wb)
	call := func(o tower.Origin, id string, anyway bool) api.Response {
		return callSettings(t, tw, o, "watchman.merged", mergedParams(id, item, anyway))
	}

	requireRefused(t, call(phoneAllowed, "r1", false), api.CodeChanged) // not waiting for the owner
	waitForOwner(t, d, item, `{"pr":12,"base":"main","branch":"feature/billing","title":"Billing","not_landed_at":"2026-12-01T11:00:00Z"}`)
	requireRefused(t, call(phoneAllowed, "r2", true), api.CodeChanged) // anyway on a PR
	for name, o := range deniedOrigins {
		t.Run(name, func(t *testing.T) { requireRefused(t, call(o, "r3", false), api.CodeNotPermitted) })
	}
	got, _ := mergeGesture(t, d, item)
	assert.Empty(t, got, "a refusal writes nothing")
}

func TestWatchmanMergedCommand_TakenBackRefused(t *testing.T) {
	tw, d, wb := settingsTower(t)
	item := queuedMerge(t, d, wb)
	waitForOwner(t, d, item, failedTaskCard)
	_, err := d.Exec(`DELETE FROM watchman_arming`)
	require.NoError(t, err)
	for id, anyway := range map[string]bool{"r1": false, "r2": true} {
		resp := callSettings(t, tw, phoneAllowed, "watchman.merged", mergedParams(id, item, anyway))
		requireRefused(t, resp, api.CodeChanged)
		assert.Equal(t, "Couldn't tell Watchman about the merge: this work is no longer handed to Watchman.", resp.Refusal.Sentence)
	}
	got, _ := mergeGesture(t, d, item)
	assert.Empty(t, got)
}

func TestWatchmanMergedCommand_StoresTheGesture(t *testing.T) {
	_, d, wb := settingsTower(t)
	item := queuedMerge(t, d, wb)
	waitForOwner(t, d, item, failedTaskCard)
	r := &tower.Registry{}
	RegisterCommands(r)
	var changed [][]string
	tw := tower.New(d, tower.Options{Registry: r, Changed: func(tables []string) { changed = append(changed, tables) }})

	resp := callSettings(t, tw, phoneAllowed, "watchman.merged", mergedParams("r1", item, false))
	require.Equal(t, api.StatusOK, resp.Status, resp.Refusal)
	assert.JSONEq(t, `{"requested":true}`, string(resp.Result))
	ask, _ := mergeGesture(t, d, item)
	assert.Equal(t, "check", ask)
	assert.Equal(t, [][]string{{"watchman_items", "targets", "inbox_items", "target_status_history"}}, changed)

	resp = callSettings(t, tw, macDesktop, "watchman.merged", mergedParams("r2", item, true))
	require.Equal(t, api.StatusOK, resp.Status, resp.Refusal)
	ask, at := mergeGesture(t, d, item)
	assert.Equal(t, "settle", ask)

	// The first request again (its answer was lost): the later settle stays.
	resp = callSettings(t, tw, phoneAllowed, "watchman.merged", mergedParams("r1", item, false))
	require.Equal(t, api.StatusOK, resp.Status, resp.Refusal)
	ask, again := mergeGesture(t, d, item)
	assert.Equal(t, "settle", ask)
	assert.Equal(t, at, again)
}

// The gesture and the ledger row are one transaction: a call that could not
// be recorded, so is refused, leaves no gesture behind.
func TestWatchmanMergedCommand_LedgerFailureLeavesNoGesture(t *testing.T) {
	tw, d, wb := settingsTower(t)
	item := queuedMerge(t, d, wb)
	waitForOwner(t, d, item, failedTaskCard)
	_, err := d.Exec(`CREATE TRIGGER ledger_fails BEFORE INSERT ON tower_requests BEGIN SELECT RAISE(ABORT, 'ledger write failed'); END`)
	require.NoError(t, err)
	resp := callSettings(t, tw, phoneAllowed, "watchman.merged", mergedParams("r1", item, false))
	require.Equal(t, api.StatusRefused, resp.Status)
	ask, _ := mergeGesture(t, d, item)
	assert.Empty(t, ask)
}

// storedSettings is workbench wb's stored settings by key.
func storedSettings(t *testing.T, d *db.DB, wb int64) map[string]string {
	t.Helper()
	rows, err := d.Query(`SELECT key, value FROM watchman_project_settings WHERE workbench_id = ?`, wb)
	require.NoError(t, err)
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var key, value string
		require.NoError(t, rows.Scan(&key, &value))
		out[key] = value
	}
	require.NoError(t, rows.Err())
	return out
}

func TestSaveProjectSetup_SeveralKeysAtomic(t *testing.T) {
	_, d, wb := settingsTower(t)
	now := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	goal, next := "Ship billing", "Ship reports"
	first := map[string]string{"auto_merge": "umbrella", "review_design": "me", "review_spec": "me", "review_plan": "watchman"}
	prev, err := SaveProjectSetup(d, wb, first, &goal, now)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"auto_merge": "", "review_design": "", "review_spec": "", "review_plan": "", "goal": ""}, prev)
	unchanged := func() {
		t.Helper()
		assert.Equal(t, first, storedSettings(t, d, wb))
		_, g := setup(t, d, wb)
		assert.Equal(t, goal, g)
	}
	unchanged()

	_, err = SaveProjectSetup(d, wb, map[string]string{"auto_merge": "all", "review_design": "watchman", "review_spec": "sometimes"}, &next, now)
	require.Error(t, err)
	unchanged()
	_, err = SaveProjectSetup(d, wb, map[string]string{"auto_merge": "all", "review_code": "me"}, &next, now)
	require.Error(t, err)
	unchanged()

	_, err = d.Exec(`CREATE TRIGGER goal_fails BEFORE INSERT ON watchman_instructions BEGIN SELECT RAISE(ABORT, 'goal write failed'); END`)
	require.NoError(t, err)
	_, err = SaveProjectSetup(d, wb, map[string]string{"auto_merge": "all", "review_design": "watchman", "review_plan": ""}, &next, now)
	require.ErrorContains(t, err, "goal write failed")
	unchanged()

	prev, err = SaveProjectSetup(d, wb, map[string]string{"review_plan": "", "review_spec": "watchman"}, nil, now)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"review_plan": "watchman", "review_spec": "me"}, prev)
	assert.Equal(t, map[string]string{"auto_merge": "umbrella", "review_design": "me", "review_spec": "watchman"}, storedSettings(t, d, wb))
}

func TestSettingsSet_RefusesKeyTwice(t *testing.T) {
	tw, d, wb := settingsTower(t)
	me, umbrella := "me", "umbrella"
	req := settingsParams("r1", wb, "review_spec", &me, nil)
	req.Settings = map[string]string{"review_spec": "me", "review_plan": "me"}
	requireRefused(t, callSettings(t, tw, phoneAllowed, "watchman.settings_set", req), api.CodeUnsupported)
	assert.Empty(t, storedSettings(t, d, wb))

	req = settingsParams("r2", wb, "", nil, nil)
	req.Settings = map[string]string{"review_plan": "me", "review_spec": "sometimes"}
	requireRefused(t, callSettings(t, tw, phoneAllowed, "watchman.settings_set", req), api.CodeUnsupported)
	assert.Empty(t, storedSettings(t, d, wb))

	req = settingsParams("r3", wb, "auto_merge", &umbrella, nil)
	req.Settings = map[string]string{"review_design": "me", "review_spec": "me", "review_plan": "watchman"}
	resp := callSettings(t, tw, phoneAllowed, "watchman.settings_set", req)
	require.Equal(t, api.StatusOK, resp.Status, resp.Refusal)
	assert.JSONEq(t, `{"prev":{"auto_merge":"","review_design":"","review_spec":"","review_plan":""}}`, string(resp.Result))
	assert.Equal(t, map[string]string{"auto_merge": "umbrella", "review_design": "me", "review_spec": "me", "review_plan": "watchman"}, storedSettings(t, d, wb))
}

// A null in the batch is a missing value, not "back to the default": it is
// refused before anything of the batch is saved, and the refusal names the
// key. An explicit "" still goes back to the default.
func TestSettingsSet_RefusesNullInBatch(t *testing.T) {
	tw, d, wb := settingsTower(t)
	_, err := db.SetWatchmanProjectSetting(d, wb, "review_spec", "me", time.Now())
	require.NoError(t, err)
	for i, settings := range []string{
		`{"review_spec":null}`,
		`{"review_design":"watchman","review_spec":null}`,
	} {
		raw := json.RawMessage(fmt.Sprintf(`{"request_id":"r%d","workbench_id":%d,"settings":%s}`, i, wb, settings))
		resp := callSettings(t, tw, phoneAllowed, "watchman.settings_set", raw)
		requireRefused(t, resp, api.CodeUnsupported)
		assert.Contains(t, resp.Refusal.Sentence, "review_spec")
		assert.Equal(t, map[string]string{"review_spec": "me"}, storedSettings(t, d, wb), settings)
	}
	raw := json.RawMessage(fmt.Sprintf(`{"request_id":"r9","workbench_id":%d,"settings":{"review_spec":""}}`, wb))
	resp := callSettings(t, tw, macDesktop, "watchman.settings_set", raw)
	require.Equal(t, api.StatusOK, resp.Status, resp.Refusal)
	assert.Empty(t, storedSettings(t, d, wb), "an explicit empty value goes back to the default")
}

func TestWatchmanSettingsSet_CheckinEvery(t *testing.T) {
	tw, d, wb := settingsTower(t)
	value := func() string {
		var v string
		require.NoError(t, d.QueryRow(`SELECT COALESCE((SELECT value FROM watchman_project_settings
			WHERE workbench_id = ? AND key = 'checkin_every'), '')`, wb).Scan(&v))
		return v
	}
	five, one := "5h", "1h"
	requireRefused(t, callSettings(t, tw, phoneAllowed, "watchman.settings_set", settingsParams("c1", wb, "checkin_every", &five, nil)), api.CodeUnsupported)
	assert.Empty(t, value())
	resp := callSettings(t, tw, phoneAllowed, "watchman.settings_set", settingsParams("c2", wb, "checkin_every", &one, nil))
	require.Equal(t, api.StatusOK, resp.Status, string(resp.Result))
	assert.Equal(t, "1h", value())
}
