package handlers

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/hub/actions"
	"watchtower/internal/hub/state"
	"watchtower/internal/hub/wire"
	"watchtower/internal/policy"
	"watchtower/internal/tower"
	"watchtower/internal/tower/api"
	"watchtower/internal/tower/commands"
	"watchtower/internal/watchmanact"
)

const (
	watchmanRequest1 = "00000000-0000-4000-8000-000000000201"
	watchmanRequest2 = "00000000-0000-4000-8000-000000000202"
	oldGoal          = "Ship the old billing"
)

// newWatchmanEnv is an env over the real Watchman commands and one project
// with a goal.
func newWatchmanEnv(t *testing.T) (*env, int64) {
	t.Helper()
	e := newInboxEnv(t, func(_ *db.DB, r *tower.Registry) { watchmanact.RegisterCommands(r) })
	return e, watchmanProject(t, e.db)
}

func watchmanProject(t *testing.T, d *db.DB) int64 {
	t.Helper()
	wb, err := d.CreateWorkbench("acme-web", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := d.WithTx(func(tx *sql.Tx) error { return db.SetWatchmanInstructionTx(tx, "workbench", wb, oldGoal) }); err != nil {
		t.Fatal(err)
	}
	return wb
}

// settingsSave is the watchman_act params of a save of the merge choice and
// the goal.
func settingsSave(requestID string, wb int64, autoMerge, goal string) map[string]any {
	return map[string]any{"command": "watchman.settings_set", "params": api.WatchmanSettingsSetRequest{
		WriteParams: api.WriteParams{RequestID: requestID}, WorkbenchID: wb, Key: "auto_merge", Value: &autoMerge, Goal: &goal,
	}}
}

func (e *env) watchmanAct(params map[string]any) actions.Outcome {
	e.t.Helper()
	return e.h.watchmanAct(context.Background(), e.request(watchmanActKind, nil, params))
}

func setPermissions(t *testing.T, st *state.Store, on bool) {
	t.Helper()
	if err := st.WithTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE devices SET permissions_allowed = ?`, on)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func wantSetup(t *testing.T, d *db.DB, wb int64, autoMerge, goal string) {
	t.Helper()
	var got string
	err := d.QueryRow(`SELECT value FROM watchman_project_settings WHERE workbench_id = ? AND key = 'auto_merge'`, wb).Scan(&got)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	gotGoal, err := d.WatchmanInstruction("workbench", wb)
	if err != nil {
		t.Fatal(err)
	}
	if got != autoMerge || gotGoal != goal {
		t.Fatalf("setup = %q, %q; want %q, %q", got, gotGoal, autoMerge, goal)
	}
}

// wantUntouched checks that no tower call reached the project or the ledger.
func (e *env) wantUntouched(wb int64) {
	e.t.Helper()
	wantSetup(e.t, e.db, wb, "", oldGoal)
	if n := e.count(`SELECT COUNT(*) FROM tower_requests`); n != 0 {
		e.t.Fatalf("%d tower requests, want none", n)
	}
}

func TestWatchmanAct_SettingsSetReachesTower(t *testing.T) {
	e, wb := newWatchmanEnv(t)
	e.linkGrants(false, true)
	out := e.watchmanAct(settingsSave(watchmanRequest1, wb, "umbrella", "Ship billing"))
	wantOutcome(t, out, wire.StatusApplied, "")
	if len(out.Result) != 0 {
		t.Fatalf("result %v, want none", out.Result)
	}
	wantSetup(t, e.db, wb, "umbrella", "Ship billing")
}

// TestWatchmanAct_MergedReachesTower: the gesture is stored, and one on work
// taken back is a conflict with the tower's sentence.
func TestWatchmanAct_MergedReachesTower(t *testing.T) {
	e, wb := newWatchmanEnv(t)
	e.linkGrants(false, true)
	if err := e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: 5, ArmedAt: inboxNow, ArmedBy: "cli"}); err != nil {
		t.Fatal(err)
	}
	var item int64
	if err := e.db.WithTx(func(tx *sql.Tx) (err error) {
		item, _, err = db.QueueWatchmanMergeTx(tx, db.WatchmanItem{WorkbenchID: wb, SessionID: 5, RefKind: "round", RefID: 7,
			Question: "feature/billing", CreatedAt: inboxNow})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(`UPDATE watchman_items SET owner_merge_since = '2026-11-16T09:00:00Z' WHERE id = ?`, item); err != nil {
		t.Fatal(err)
	}
	merged := func(requestID string) actions.Outcome {
		return e.watchmanAct(map[string]any{"command": "watchman.merged",
			"params": api.WatchmanMergedRequest{WriteParams: api.WriteParams{RequestID: requestID}, Item: item}})
	}
	out := merged(watchmanRequest1)
	wantOutcome(t, out, wire.StatusApplied, "")
	if len(out.Result) != 0 {
		t.Fatalf("result %v, want none", out.Result)
	}
	if ask := e.scalar(`SELECT owner_merge_ask FROM watchman_items WHERE id = ?`, item); ask != "check" {
		t.Fatalf("gesture %q, want check", ask)
	}

	if _, err := e.db.DeleteWatchmanArming("session", 5); err != nil {
		t.Fatal(err)
	}
	out = merged(watchmanRequest2)
	wantOutcome(t, out, wire.StatusFailed, reasonConflict)
	wantMessage(t, out, "Couldn't tell Watchman about the merge: this work is no longer handed to Watchman.")
	if out.Result["code"] != string(api.CodeChanged) {
		t.Fatalf("result %v", out.Result)
	}
}

func TestWatchmanAct_NoGrantRefused(t *testing.T) {
	for _, tc := range []struct {
		name         string
		link, server bool
	}{{"not allowed", true, false}, {"not linked", false, false}, {"server hub", true, true}} {
		t.Run(tc.name, func(t *testing.T) {
			e, wb := newWatchmanEnv(t)
			e.h.d.ServerHost = tc.server
			if tc.link {
				e.linkGrants(true, false)
			}
			out := e.watchmanAct(settingsSave(watchmanRequest1, wb, "all", "Ship billing"))
			wantOutcome(t, out, wire.StatusFailed, reasonDeviceNotAllowed)
			want := watchmanNotAllowedMsg
			if tc.server {
				want += serverAllowSteps(e.device, "permissions")
			}
			wantMessage(t, out, want)
			e.wantUntouched(wb)
		})
	}
}

// WATCHMAN-09's guard of the phone's writes: the grant belongs to the
// command, so a review choice needs it in either direction, whatever the
// project has stored.
func TestWatchmanAct_ReviewKeysNeedPermissions(t *testing.T) {
	all := func(value string) map[string]string {
		m := map[string]string{}
		for _, key := range db.WatchmanReviewKeys {
			m[key] = value
		}
		return m
	}
	for _, value := range []string{"me", "watchman"} {
		saves := map[string]api.WatchmanSettingsSetRequest{"settings/all": {Settings: all(value)}}
		for _, key := range db.WatchmanReviewKeys {
			saves["key/"+key] = api.WatchmanSettingsSetRequest{Key: key, Value: &value}
			saves["settings/"+key] = api.WatchmanSettingsSetRequest{Settings: map[string]string{key: value}}
		}
		for name, req := range saves {
			for _, stored := range []string{"", "me", "watchman"} {
				t.Run(name+"="+value+" over "+cmp.Or(stored, "nothing"), func(t *testing.T) {
					e, wb := newWatchmanEnv(t)
					e.linkGrants(true, false)
					before := map[string]string{}
					if stored != "" {
						before = all(stored)
						for key := range before {
							if _, err := db.SetWatchmanProjectSetting(e.db, wb, key, stored, inboxNow); err != nil {
								t.Fatal(err)
							}
						}
					}
					rows := func() map[string]string {
						settings, err := db.WatchmanEffectiveSettings(e.db, wb)
						if err != nil {
							t.Fatal(err)
						}
						got := map[string]string{}
						for _, key := range db.WatchmanReviewKeys {
							if s := settings.Values[key]; s.Source == "project" {
								got[key] = s.Value
							}
						}
						return got
					}
					req := req
					req.RequestID, req.WorkbenchID = watchmanRequest1, wb
					params := map[string]any{"command": "watchman.settings_set", "params": req}
					wantOutcome(t, e.watchmanAct(params), wire.StatusFailed, reasonDeviceNotAllowed)
					if got := rows(); !maps.Equal(got, before) {
						t.Fatalf("stored %v, want %v", got, before)
					}
					e.wantUntouched(wb)

					setPermissions(t, e.store, true)
					wantOutcome(t, e.watchmanAct(params), wire.StatusApplied, "")
					if req.Key != "" {
						before[req.Key] = value
					}
					maps.Copy(before, req.Settings)
					if got := rows(); !maps.Equal(got, before) {
						t.Fatalf("stored %v, want %v", got, before)
					}
				})
			}
		}
	}
}

func TestWatchmanAct_GrantReadAtCallTime(t *testing.T) {
	e, wb := newWatchmanEnv(t)
	e.linkGrants(false, true)
	wantOutcome(t, e.watchmanAct(settingsSave(watchmanRequest1, wb, "umbrella", "Ship billing")), wire.StatusApplied, "")
	setPermissions(t, e.store, false)
	wantOutcome(t, e.watchmanAct(settingsSave(watchmanRequest2, wb, "all", "Ship more")), wire.StatusFailed, reasonDeviceNotAllowed)
	wantSetup(t, e.db, wb, "umbrella", "Ship billing")
}

// TestWatchmanAct_UnknownCommandRefused: a command the tower has but the
// table does not is never called, whatever the phone may do.
func TestWatchmanAct_UnknownCommandRefused(t *testing.T) {
	called := false
	e := newInboxEnv(t, func(_ *db.DB, r *tower.Registry) {
		tower.Register(r, "watchman.other", func(context.Context, *tower.Ctx, api.WatchmanMergedRequest) (api.WatchmanMergedResult, error) {
			called = true
			return api.WatchmanMergedResult{}, nil
		}, tower.Spec{Idempotent: true, Grant: "permissions"})
	})
	e.linkGrants(true, true)
	out := e.watchmanAct(map[string]any{"command": "watchman.other",
		"params": api.WatchmanMergedRequest{WriteParams: api.WriteParams{RequestID: watchmanRequest1}, Item: 1}})
	wantOutcome(t, out, wire.StatusFailed, reasonNotSupported)
	wantMessage(t, out, watchmanUpdateMsg)
	if called {
		t.Fatal("the command reached the tower")
	}
}

func TestWatchmanAct_ChatGrantIsNotPermissions(t *testing.T) {
	e, wb := newWatchmanEnv(t)
	e.linkGrants(false, false)
	d, linked, err := e.store.Device(e.device.String())
	if err != nil || !linked || !d.ChatAllowed {
		t.Fatalf("device %+v, linked %v, %v: want the chat grant", d, linked, err)
	}
	if got := watchmanGrants(d); !slices.Equal(got, []string{"chat"}) {
		t.Fatalf("grants %v, want chat only", got)
	}
	wantOutcome(t, e.watchmanAct(settingsSave(watchmanRequest1, wb, "all", "Ship billing")), wire.StatusFailed, reasonDeviceNotAllowed)
	e.wantUntouched(wb)
}

func TestWatchmanAct_DeviceReadErrorFailsClosed(t *testing.T) {
	e, wb := newWatchmanEnv(t)
	e.linkGrants(false, true)
	if err := e.store.WithTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`ALTER TABLE devices RENAME TO devices_gone`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	out := e.watchmanAct(settingsSave(watchmanRequest1, wb, "all", "Ship billing"))
	wantOutcome(t, out, wire.StatusFailed, reasonWriteFailed)
	wantMessage(t, out, grantsUnreadableMessage)
	e.wantUntouched(wb)
}

// TestWatchmanAct_RedeliveryWritesOnce: the hub stopped before it stored the
// outcome, so the action runs again; the tower answers from its ledger and
// the owner's later choice stays.
func TestWatchmanAct_RedeliveryWritesOnce(t *testing.T) {
	e, wb := newWatchmanEnv(t)
	e.linkGrants(false, true)
	save := settingsSave(watchmanRequest1, wb, "all", "Ship billing")
	params, err := json.Marshal(save)
	if err != nil {
		t.Fatal(err)
	}
	if watchmanActOptions().NonIdempotentFor(params) {
		t.Fatal("a save must be dispatched again after a restart")
	}
	wantOutcome(t, e.watchmanAct(save), wire.StatusApplied, "")
	later := "Ship reports"
	if _, err := watchmanact.SaveProjectSetup(e.db, wb, map[string]string{"auto_merge": "off"}, &later, inboxNow); err != nil {
		t.Fatal(err)
	}
	wantOutcome(t, e.watchmanAct(save), wire.StatusApplied, "")
	wantSetup(t, e.db, wb, "off", later)
}

// TestWatchmanAct_RevokedReplayGetsNoResult: the processor repeats a stored
// echo without asking the handler, so nothing of the project may be in it;
// the old tower request under a new action meets the revoked grant.
func TestWatchmanAct_RevokedReplayGetsNoResult(t *testing.T) {
	e, wb := newWatchmanEnv(t)
	cfg, phone := linkedPhone(t, e.store, e.disp, func() time.Time { return inboxNow })
	save := e.request(watchmanActKind, nil, settingsSave(watchmanRequest1, wb, "umbrella", "Ship billing")).Action.Params
	queue := func() uint64 {
		a := phone.NewAction(watchmanActKind)
		a.Params = save
		seq, err := phone.Queue(a)
		if err != nil {
			t.Fatal(err)
		}
		if err := phone.Send(seq); err != nil {
			t.Fatal(err)
		}
		return seq
	}
	pass := func(seq uint64) (actions.PassReport, wire.ActionRequest) {
		delete(phone.Echoes, seq)
		report, err := actions.NewProcessor(cfg).Pass(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := phone.Sync(); err != nil {
			t.Fatal(err)
		}
		echo, ok := phone.Echoes[seq]
		if !ok {
			t.Fatalf("no echo of action %d", seq)
		}
		return report, echo
	}
	noProjectData := func(what string, b []byte) {
		if bytes.Contains(b, []byte("prev")) || bytes.Contains(b, []byte(oldGoal)) {
			t.Fatalf("%s holds the old setup: %s", what, b)
		}
	}

	seq := queue()
	if _, echo := pass(seq); echo.Status != wire.StatusApplied {
		t.Fatalf("echo %s, want applied", echo.Status)
	}
	later := "Ship reports"
	if _, err := watchmanact.SaveProjectSetup(e.db, wb, map[string]string{"auto_merge": "off"}, &later, inboxNow); err != nil {
		t.Fatal(err)
	}
	setPermissions(t, e.store, false)

	if err := phone.WriteCopy(seq); err != nil {
		t.Fatal(err)
	}
	report, echo := pass(seq)
	if report.Repeats != 1 || echo.Status != wire.StatusApplied || len(echo.Result) != 0 {
		t.Fatalf("%d repeats, echo %s with result %v; want one applied repeat without a result", report.Repeats, echo.Status, echo.Result)
	}
	var stored []byte // the only action so far
	if err := e.store.WithTx(context.Background(), func(tx *sql.Tx) error {
		return tx.QueryRow(`SELECT echo FROM relay_processed WHERE phase = 'done' AND outcome = 'applied'`).Scan(&stored)
	}); err != nil || len(stored) == 0 {
		t.Fatalf("stored %q, %v", stored, err)
	}
	noProjectData("the stored outcome", stored)
	result, err := json.Marshal(echo.Result)
	if err != nil {
		t.Fatal(err)
	}
	noProjectData("the echo's result", result)

	_, echo = pass(queue())
	if echo.Status != wire.StatusFailed || echo.Reason == nil || *echo.Reason != reasonDeviceNotAllowed || len(echo.Result) != 0 {
		t.Fatalf("echo %s/%v with result %v, want failed/device_not_allowed", echo.Status, echo.Reason, echo.Result)
	}
	wantSetup(t, e.db, wb, "off", later)
}

// TestWatchmanAct_LateSaveExpires: a save delivered past the kind's window is
// answered expired and leaves the Mac's newer choice; one within it, and a
// Retry of the late one (same tower request, a new action dated now), apply.
func TestWatchmanAct_LateSaveExpires(t *testing.T) {
	if watchmanActMaxAge != 10*time.Minute {
		t.Fatalf("window %s: the phone waits 10 minutes (Kit WatchmanSettingsModel.answerWindow)", watchmanActMaxAge)
	}
	e, wb := newWatchmanEnv(t)
	cfg, phone := linkedPhone(t, e.store, e.disp, func() time.Time { return inboxNow })
	send := func(request string, age time.Duration, goal string) wire.ActionRequest {
		t.Helper()
		a := phone.NewAction(watchmanActKind)
		a.Params = e.request(watchmanActKind, nil, settingsSave(request, wb, "all", goal)).Action.Params
		a.CreatedAt = wire.Time{Time: inboxNow.Add(-age)}
		seq, err := phone.Queue(a)
		if err != nil {
			t.Fatal(err)
		}
		if err := phone.Send(seq); err != nil {
			t.Fatal(err)
		}
		if _, err := actions.NewProcessor(cfg).Pass(context.Background()); err != nil {
			t.Fatal(err)
		}
		if _, err := phone.Sync(); err != nil {
			t.Fatal(err)
		}
		echo, ok := phone.Echoes[seq]
		if !ok {
			t.Fatalf("no echo of action %d", seq)
		}
		return echo
	}
	newer := "Ship reports"
	if _, err := watchmanact.SaveProjectSetup(e.db, wb, map[string]string{"auto_merge": "off"}, &newer, inboxNow); err != nil {
		t.Fatal(err)
	}

	if echo := send(watchmanRequest1, watchmanActMaxAge+time.Second, "Late"); echo.Status != wire.StatusExpired {
		t.Fatalf("late save: echo %s, want expired", echo.Status)
	}
	wantSetup(t, e.db, wb, "off", newer)
	if echo := send(watchmanRequest2, watchmanActMaxAge-time.Second, "In time"); echo.Status != wire.StatusApplied {
		t.Fatalf("save in the window: echo %s, want applied", echo.Status)
	}
	wantSetup(t, e.db, wb, "all", "In time")
	if echo := send(watchmanRequest1, 0, "Late"); echo.Status != wire.StatusApplied {
		t.Fatalf("Retry of the late save: echo %s, want applied", echo.Status)
	}
	wantSetup(t, e.db, wb, "all", "Late")
}

// TestWatchmanAct_MobilePolicyOff: off refuses; workbench_only keeps the
// workbench, and Watchman's setup is part of it.
func TestWatchmanAct_MobilePolicyOff(t *testing.T) {
	e, wb := newWatchmanEnv(t)
	e.linkGrants(false, true)
	for _, mode := range []string{policy.MobileOff, "unheard-of"} {
		e.h.d.Policy = func() string { return mode }
		out := e.watchmanAct(settingsSave(watchmanRequest1, wb, "all", "Ship billing"))
		wantOutcome(t, out, wire.StatusFailed, reasonNotSupported)
		wantMessage(t, out, watchmanPolicyMsg)
		e.wantUntouched(wb)
	}
	e.h.d.Policy = func() string { return policy.MobileWorkbenchOnly }
	wantOutcome(t, e.watchmanAct(settingsSave(watchmanRequest1, wb, "all", "Ship billing")), wire.StatusApplied, "")
}

func TestWatchmanAct_NoTowerIsNotSupported(t *testing.T) {
	e, wb := newWatchmanEnv(t)
	e.linkGrants(false, true)
	e.h.d.Tower = nil
	out := e.watchmanAct(settingsSave(watchmanRequest1, wb, "all", "Ship billing"))
	wantOutcome(t, out, wire.StatusFailed, reasonNotSupported)
	wantMessage(t, out, watchmanUpdateMsg)
}

func TestWatchmanAct_BadParams(t *testing.T) {
	e, wb := newWatchmanEnv(t)
	e.linkGrants(false, true)
	for name, params := range map[string]map[string]any{
		"no command":       {"params": map[string]any{}},
		"command a number": {"command": 7, "params": map[string]any{}},
		"no params":        {"command": "watchman.settings_set"},
		"command null":     {"command": nil, "params": map[string]any{}},
		"params null":      {"command": "watchman.settings_set", "params": nil},
		"params a list":    {"command": "watchman.settings_set", "params": []int{1}},
	} {
		out := e.watchmanAct(params)
		if out.Status != wire.StatusFailed || out.Reason != reasonInvalidParams || out.Message != watchmanParamsMsg {
			t.Errorf("%s: %+v", name, out)
		}
	}
	e.wantUntouched(wb)
}

// TestWatchmanAct_TowerAnswers: a refusal keeps the tower's sentence and
// code, a fault its closed sentence, and neither tells the phone an error's
// text.
func TestWatchmanAct_TowerAnswers(t *testing.T) {
	t.Run("workbench gone", func(t *testing.T) {
		e, wb := newWatchmanEnv(t)
		e.linkGrants(false, true)
		out := e.watchmanAct(settingsSave(watchmanRequest1, wb+1, "all", "Ship billing"))
		wantOutcome(t, out, wire.StatusFailed, reasonNotFound)
		wantMessage(t, out, "Couldn't save the Watchman settings: this workbench is gone.")
		if out.Result["code"] != string(api.CodeNotFound) {
			t.Fatalf("result %v", out.Result)
		}
	})
	t.Run("fault", func(t *testing.T) {
		e, wb := newWatchmanEnv(t)
		e.linkGrants(false, true)
		if _, err := e.db.Exec(`CREATE TRIGGER broken BEFORE INSERT ON watchman_project_settings BEGIN SELECT RAISE(ABORT, 'disk trouble'); END`); err != nil {
			t.Fatal(err)
		}
		out := e.watchmanAct(settingsSave(watchmanRequest1, wb, "all", "Ship billing"))
		wantOutcome(t, out, wire.StatusFailed, reasonNotSupported)
		if out.Message == "" || strings.Contains(out.Message, "disk trouble") {
			t.Fatalf("message %q", out.Message)
		}
		wantSetup(t, e.db, wb, "", oldGoal)
	})
}

// TestWatchmanAct_TableMatchesTheTower: each row is a command the daemon's
// tower has, with the grant and idempotency it was registered with.
func TestWatchmanAct_TableMatchesTheTower(t *testing.T) {
	var r tower.Registry
	commands.RegisterAll(&r, commands.Deps{})
	// The console's taps (#3058) map to unsupported: none is a tower
	// command or a row, each is in consoleCommands.
	for _, name := range consoleVerbs {
		if _, ok := watchmanCommands[name]; ok || !slices.Contains(consoleCommands, name) {
			t.Errorf("%s: listed %v, a console command %v", name, ok, slices.Contains(consoleCommands, name))
		}
		if _, err := r.GrantFor(name, nil); err == nil {
			t.Errorf("%s: still a tower command", name)
		}
	}
	for name, row := range watchmanCommands {
		grant, err := r.GrantFor(name, nil)
		if err != nil || grant != row.grant {
			t.Errorf("%s: grant %q, %v; the table says %q", name, grant, err, row.grant)
		}
		idempotent, err := r.IsIdempotent(name, nil)
		if err != nil || idempotent != row.idempotent {
			t.Errorf("%s: idempotent %v, %v; the table says %v", name, idempotent, err, row.idempotent)
		}
	}
}
