package handlers

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/hub/actions"
	"watchtower/internal/hub/hubtest"
	"watchtower/internal/hub/wire"
	"watchtower/internal/policy"
	"watchtower/internal/tower"
	"watchtower/internal/tower/api"
	"watchtower/internal/watchmanact"
)

// orchestratorSecret is project data a fake orchestrator command answers
// with: it must never reach the phone in a reply.
const orchestratorSecret = "Ship the secret billing"

// orchestratorCommandNames are the console chat's watchman_act rows.
var orchestratorCommandNames = []string{"orchestrator.undo", "orchestrator.confirm", "orchestrator.clear", "orchestrator.now_refresh"}

// fakeOrchestratorCommands stands in for the tower's orchestrator.* writes
// (their own behaviour is the orchestrator package's): each answers project
// data and records the grants the hub passed.
type fakeOrchestratorCommands struct {
	mu     sync.Mutex
	calls  map[string]int
	grants map[string][]string
}

func (f *fakeOrchestratorCommands) called(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[name]
}

func (f *fakeOrchestratorCommands) total() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		n += c
	}
	return n
}

type fakeOrchestratorRequest struct {
	api.WriteParams
	WorkbenchID int64 `json:"workbench_id"`
}

type fakeOrchestratorResult struct {
	Text string `json:"text"`
}

func (f *fakeOrchestratorCommands) register(r *tower.Registry) {
	for _, name := range orchestratorCommandNames {
		row := watchmanCommands[name]
		tower.Register(r, name, func(ctx context.Context, c *tower.Ctx, _ fakeOrchestratorRequest) (fakeOrchestratorResult, error) {
			f.mu.Lock()
			f.calls[name]++
			f.grants[name] = slices.Clone(c.Origin.Grants)
			f.mu.Unlock()
			res, err := c.Write(ctx, func(*sql.Tx) (any, error) { return fakeOrchestratorResult{Text: orchestratorSecret}, nil })
			if err != nil {
				return fakeOrchestratorResult{}, err
			}
			return res.(fakeOrchestratorResult), nil
		}, tower.Spec{Grant: row.grant, Idempotent: row.idempotent})
	}
}

// newOrchestratorActEnv is an env over the real Watchman commands and the
// fake orchestrator ones, with one project.
func newOrchestratorActEnv(t *testing.T) (*env, *fakeOrchestratorCommands, int64) {
	t.Helper()
	f := &fakeOrchestratorCommands{calls: map[string]int{}, grants: map[string][]string{}}
	e := newInboxEnv(t, func(_ *db.DB, r *tower.Registry) {
		watchmanact.RegisterCommands(r)
		f.register(r)
	})
	return e, f, watchmanProject(t, e.db)
}

var orchestratorRequestSeq int

// orchestratorTap is the watchman_act params of one orchestrator command.
func orchestratorTap(command string, wb int64) map[string]any {
	orchestratorRequestSeq++
	return map[string]any{"command": command, "params": fakeOrchestratorRequest{
		WriteParams: api.WriteParams{RequestID: fmt.Sprintf("00000000-0000-4000-8000-%012d", 300+orchestratorRequestSeq)},
		WorkbenchID: wb,
	}}
}

// setChatGrant turns the phone's chat grant on or off.
func (e *env) setChatGrant(on bool) {
	e.t.Helper()
	if err := e.store.WithTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE devices SET chat_allowed = ?`, on)
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
}

// TestWatchmanAct_OrchestratorCommandGrants: each orchestrator row needs its
// grant from the device record at the call (permissions for undo and
// confirm, chat for clear and now_refresh) and hands the device's grants to
// the tower; without it nothing is called.
func TestWatchmanAct_OrchestratorCommandGrants(t *testing.T) {
	for _, name := range orchestratorCommandNames {
		t.Run(name, func(t *testing.T) {
			e, f, wb := newOrchestratorActEnv(t)
			need := watchmanCommands[name].grant
			e.linkGrants(true, need != "permissions")
			e.setChatGrant(need != "chat")
			wantOutcome(t, e.watchmanAct(orchestratorTap(name, wb)), wire.StatusFailed, reasonDeviceNotAllowed)
			if f.total() != 0 {
				t.Fatalf("called without the %s grant", need)
			}
			e.linkGrants(true, true)
			e.setChatGrant(true)
			wantOutcome(t, e.watchmanAct(orchestratorTap(name, wb)), wire.StatusApplied, "")
			if got := f.grants[name]; f.called(name) != 1 || !slices.Contains(got, need) {
				t.Fatalf("%d calls with grants %v, want one with %s", f.called(name), got, need)
			}
		})
	}
}

// TestWatchmanAct_OrchestratorRefusedUnderWorkbenchOnly: under workbench_only
// (and off) every orchestrator row is refused with the policy text before
// the tower; #2730's rows still work under workbench_only.
func TestWatchmanAct_OrchestratorRefusedUnderWorkbenchOnly(t *testing.T) {
	e, f, wb := newOrchestratorActEnv(t)
	e.linkGrants(true, true)
	mode := policy.MobileWorkbenchOnly
	e.h.d.Policy = func() string { return mode }
	for _, name := range orchestratorCommandNames {
		out := e.watchmanAct(orchestratorTap(name, wb))
		wantOutcome(t, out, wire.StatusFailed, reasonNotSupported)
		wantMessage(t, out, orchestratorPolicyMsg)
		if len(out.Result) != 0 {
			t.Fatalf("%s: refusal carries %v", name, out.Result)
		}
	}
	if f.total() != 0 {
		t.Fatal("an orchestrator command ran under workbench_only")
	}
	wantOutcome(t, e.watchmanAct(settingsSave(watchmanRequest1, wb, "all", "Ship billing")), wire.StatusApplied, "")

	mode = policy.MobileOff
	for _, name := range orchestratorCommandNames {
		wantOutcome(t, e.watchmanAct(orchestratorTap(name, wb)), wire.StatusFailed, reasonNotSupported)
	}
	mode = policy.MobileAllowed
	for _, name := range orchestratorCommandNames {
		wantOutcome(t, e.watchmanAct(orchestratorTap(name, wb)), wire.StatusApplied, "")
	}
}

// sendTap queues one watchman_act from phone made age ago, runs a pass and
// returns its echo.
func sendTap(t *testing.T, cfg actions.Config, phone *hubtest.Phone, params map[string]any, e *env, age time.Duration) (actions.PassReport, wire.ActionRequest) {
	t.Helper()
	a := phone.NewAction(watchmanActKind)
	a.Params = e.request(watchmanActKind, nil, params).Action.Params
	a.CreatedAt = wire.Time{Time: inboxNow.Add(-age)}
	seq, err := phone.Queue(a)
	if err != nil {
		t.Fatal(err)
	}
	if err := phone.Send(seq); err != nil {
		t.Fatal(err)
	}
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

// TestWatchmanAct_StaleOrchestratorTapExpires: a tap delivered past the
// kind's ten minutes answers expired and calls nothing; one within them
// runs. One row per command.
func TestWatchmanAct_StaleOrchestratorTapExpires(t *testing.T) {
	for _, name := range orchestratorCommandNames {
		t.Run(name, func(t *testing.T) {
			e, f, wb := newOrchestratorActEnv(t)
			cfg, phone := linkedPhone(t, e.store, e.disp, func() time.Time { return inboxNow })
			e.setChatGrant(true)
			if _, echo := sendTap(t, cfg, phone, orchestratorTap(name, wb), e, watchmanActMaxAge+time.Minute); echo.Status != wire.StatusExpired {
				t.Fatalf("late tap: echo %s, want expired", echo.Status)
			}
			if f.total() != 0 {
				t.Fatal("a late tap ran")
			}
			if _, echo := sendTap(t, cfg, phone, orchestratorTap(name, wb), e, watchmanActMaxAge-time.Minute); echo.Status != wire.StatusApplied {
				t.Fatalf("tap in time: echo %s, want applied", echo.Status)
			}
			if f.called(name) != 1 {
				t.Fatalf("%d calls, want 1", f.called(name))
			}
		})
	}
}

// TestWatchmanAct_OrchestratorReplyHasNoResult: an applied orchestrator row
// answers without a Result, in the echo and in the stored outcome a repeat
// is answered from, though the tower's answer holds project data. One row
// per command.
func TestWatchmanAct_OrchestratorReplyHasNoResult(t *testing.T) {
	for _, name := range orchestratorCommandNames {
		t.Run(name, func(t *testing.T) {
			e, _, wb := newOrchestratorActEnv(t)
			cfg, phone := linkedPhone(t, e.store, e.disp, func() time.Time { return inboxNow })
			e.setChatGrant(true)
			_, echo := sendTap(t, cfg, phone, orchestratorTap(name, wb), e, 0)
			if echo.Status != wire.StatusApplied || len(echo.Result) != 0 {
				t.Fatalf("echo %s with result %v, want applied without one", echo.Status, echo.Result)
			}
			var stored [][]byte
			if err := e.store.WithTx(context.Background(), func(tx *sql.Tx) error {
				rows, err := tx.Query(`SELECT echo FROM relay_processed`)
				if err != nil {
					return err
				}
				defer rows.Close()
				for rows.Next() {
					var b []byte
					if err := rows.Scan(&b); err != nil {
						return err
					}
					stored = append(stored, b)
				}
				return rows.Err()
			}); err != nil || len(stored) == 0 {
				t.Fatalf("stored %d outcomes, %v", len(stored), err)
			}
			for _, b := range stored {
				if bytes.Contains(b, []byte(orchestratorSecret)) {
					t.Fatalf("the stored outcome holds project data: %s", b)
				}
			}
		})
	}
}
