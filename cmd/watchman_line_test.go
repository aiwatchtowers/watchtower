package cmd

import (
	"context"
	"database/sql"
	"encoding/json"
	"strconv"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/askanswer"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/inboxfeed"
	"watchtower/internal/tools"
	"watchtower/internal/tower"
	"watchtower/internal/tower/api"
	"watchtower/internal/tower/commands"
)

// linePort is a session-host that runs every session and records its lines.
// With answer set a try waits for it, and ctx's end loses the answer.
type linePort struct {
	answer  chan struct{}
	mu      sync.Mutex
	started time.Time
	typed   []string
}

func (p *linePort) Live(_ context.Context, id int64) (askanswer.LiveRun, bool, error) {
	return askanswer.LiveRun{SessionID: id, Run: 1, Agent: "claude", StartedAt: p.started}, true, nil
}

func (p *linePort) Deliver(ctx context.Context, r askanswer.DeliverRequest) (askanswer.DeliverResult, error) {
	if p.answer != nil {
		select {
		case <-p.answer:
		case <-ctx.Done():
			return askanswer.DeliverResult{}, ctx.Err()
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.typed = append(p.typed, r.Text)
	return askanswer.DeliverResult{Outcome: askanswer.DeliverSubmitted}, nil
}

// lineRig is the daemon's inbox.act over the real registry, the twin's
// Answerer and one pending watchman_agent_line of a goal chat.
type lineRig struct {
	d        *db.DB
	port     *linePort
	answerer *askanswer.Answerer
	tw       *tower.Tower
	bg       *towerBackground
	running  func() bool
	stop     func()
	session  int64
	action   *db.AgentAction
	requests int
}

func newLineRig(t *testing.T, d *db.DB) *lineRig {
	t.Helper()
	r := &lineRig{d: d, running: func() bool { return true }, bg: &towerBackground{}, port: &linePort{started: time.Now().Add(-time.Minute)}}
	wb, err := d.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	var targets []int64
	require.NoError(t, d.WithTx(func(tx *sql.Tx) (err error) {
		targets, err = d.CreateWorkbenchTargetsTx(tx, wb, db.ActorOwner, []db.WorkbenchTargetInput{{Title: "Ship"}})
		return err
	}))
	res, err := d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, claude_session_id, target_id)
		VALUES (?, 'claude', 'New session', '/tmp/acme', 'uuid', ?)`, wb, targets[0])
	require.NoError(t, err)
	r.session, err = res.LastInsertId()
	require.NoError(t, err)
	_, err = d.ArmWatchman(db.WatchmanArming{Scope: "session", RefID: r.session, ArmedAt: time.Now(), ArmedBy: "cli"})
	require.NoError(t, err)

	r.answerer = askanswer.New(askanswer.Deps{DB: d, Sessions: r.port})
	lines, stop := chatLineDelivery(t.Context(), r.answerer, func() bool { return r.running() })
	r.stop = stop
	t.Cleanup(stop)
	act := towerActDeps(&config.Config{ActiveWorkspace: "test"}, d, lines, func() {}, r.bg.run)
	var reg tower.Registry
	commands.RegisterAll(&reg, commands.Deps{Act: act})
	r.tw = tower.New(d, tower.Options{Registry: &reg})

	target := strconv.FormatInt(targets[0], 10)
	raw, err := json.Marshal(map[string]any{"session_id": r.session, "text": "Run the tests", "reason": "asked"})
	require.NoError(t, err)
	rc, err := act.Registry.Propose(context.Background(), "watchman_agent_line", raw, tools.Binding{Surface: tools.SurfaceWatchman,
		ConversationID: insertChat(t, d, db.WatchmanGoalContextType, target), TurnID: "t1",
		ContextType: db.WatchmanGoalContextType, ContextID: target})
	require.NoError(t, err)
	r.action, err = d.GetAgentAction(rc.ActionID)
	require.NoError(t, err)
	require.Equal(t, "pending", r.action.Status)
	return r
}

// agentIs sets what the session's hooks last reported: "approval" holds a
// line, "waiting" takes it.
func (r *lineRig) agentIs(t *testing.T, state string) {
	t.Helper()
	_, err := r.d.Exec(`UPDATE terminal_sessions SET agent_state = ?, agent_state_at = ? WHERE id = ?`, state, db.AgentStateStamp(time.Now()), r.session)
	require.NoError(t, err)
}

func (r *lineRig) press(t *testing.T, o tower.Origin, p api.ActParams) api.Response {
	t.Helper()
	r.requests++
	raw, err := json.Marshal(api.ActRequest{
		WriteParams: api.WriteParams{RequestID: "00000000-0000-4000-8000-00000000000" + strconv.Itoa(r.requests)},
		Target:      "a" + strconv.FormatInt(r.action.ID, 10), Verb: api.ActApproval, Params: p})
	require.NoError(t, err)
	return r.tw.Call(context.Background(), api.Request{V: api.EnvelopeVersion, ID: "1", Command: "inbox.act", Params: raw}, o)
}

func (r *lineRig) approve(t *testing.T, o tower.Origin) api.ActResult {
	t.Helper()
	resp := r.press(t, o, api.ActParams{ApprovalVerb: api.ApprovalApprove, ArgsSHA256: tools.ArgsSHA256(r.action.ArgsJSON)})
	require.Equal(t, api.StatusOK, resp.Status, "%+v", resp.Refusal)
	var res api.ActResult
	require.NoError(t, json.Unmarshal(resp.Result, &res))
	return res
}

func (r *lineRig) row(t *testing.T) *db.AgentAction {
	t.Helper()
	row, err := r.d.GetAgentAction(r.action.ID)
	require.NoError(t, err)
	return row
}

var (
	macOrigin   = tower.Origin{Transport: "socket", Desktop: func(context.Context) error { return nil }}
	phoneOrigin = tower.Origin{Transport: "hub"}
)

// TestWatchmanLine_HeldPastTheWaitCap: the Mac's approve answers applying
// after the cap, the row stays executing while the line is held, and the pass
// that types it makes the row applied. The phone's approve of the same card
// meanwhile is told it is decided and types nothing more.
func TestWatchmanLine_HeldPastTheWaitCap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newLineRig(t, db.OpenTestDB(t))
		r.agentIs(t, "approval")
		start := time.Now()
		assert.Equal(t, "applying", r.approve(t, macOrigin).Status)
		assert.Equal(t, inboxfeed.ApproveWaitCap, time.Since(start))
		assert.Equal(t, "executing", r.row(t).Status)
		assert.True(t, r.approve(t, phoneOrigin).Already, "the Mac's approve won")

		r.agentIs(t, "waiting")
		r.answerer.DeliverHeld(t.Context())
		synctest.Wait()
		row := r.row(t)
		assert.Equal(t, "applied", row.Status, row.Error)
		assert.Equal(t, []string{"Run the tests"}, r.port.typed)
	})
}

// TestWatchmanLine_TwinOffIsRefused: a daemon whose twin does not run (or is
// stopping) refuses the approve and the card stays pending.
func TestWatchmanLine_TwinOffIsRefused(t *testing.T) {
	r := newLineRig(t, db.OpenTestDB(t))
	on := r.running
	for name, off := range map[string]func(){
		"twin off": func() { r.running = func() bool { return false } },
		"stopping": func() { r.running = on; r.stop() },
	} {
		off()
		for _, o := range []tower.Origin{macOrigin, phoneOrigin} {
			resp := r.press(t, o, api.ActParams{ApprovalVerb: api.ApprovalApprove, ArgsSHA256: tools.ArgsSHA256(r.action.ArgsJSON)})
			require.NotNil(t, resp.Refusal, name)
			assert.Equal(t, api.CodeUnsupported, resp.Refusal.Code)
			assert.Equal(t, "pending", r.row(t).Status)
		}
	}
	assert.Empty(t, r.port.typed)
}

// TestWatchmanLine_CleanStopFailsTheHeldLine: the daemon's stop fails the
// card of a held line with nothing typed, before its wait for background runs
// ends, whichever of the Mac and the phone approved it.
func TestWatchmanLine_CleanStopFailsTheHeldLine(t *testing.T) {
	for name, o := range map[string]tower.Origin{"mac": macOrigin, "phone": phoneOrigin} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newLineRig(t, db.OpenTestDB(t))
				r.agentIs(t, "approval")
				r.approve(t, o)
				synctest.Wait()
				require.Equal(t, "executing", r.row(t).Status)
				start := time.Now()
				r.stop()
				r.bg.wait(towerBackgroundBudget)
				assert.Zero(t, time.Since(start), "the stop does not wait out its budget")
				row := r.row(t)
				assert.Equal(t, "failed", row.Status)
				assert.Contains(t, row.Error, "nothing was typed")
				r.agentIs(t, "waiting")
				r.answerer.DeliverHeld(t.Context())
				assert.Empty(t, r.port.typed)
			})
		})
	}
}

// TestWatchmanLine_StopDuringATry: the line is at the session-host when the
// daemon stops. The card gets the host's answer, or, after StopBudget without
// one, says that Watchtower stopped; never that the session did.
func TestWatchmanLine_StopDuringATry(t *testing.T) {
	require.Less(t, askanswer.StopBudget, syncStopGracePeriod, "`sync stop` reports a daemon that is still stopping")
	for name, o := range map[string]tower.Origin{"mac": macOrigin, "phone": phoneOrigin} {
		for _, answers := range []bool{true, false} {
			t.Run(name+" answers "+strconv.FormatBool(answers), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					r := newLineRig(t, db.OpenTestDB(t))
					r.port.answer = make(chan struct{})
					r.agentIs(t, "waiting")
					assert.Equal(t, "applying", r.approve(t, o).Status)
					synctest.Wait()
					start := time.Now()
					r.stop()
					if answers {
						time.AfterFunc(time.Second, func() { close(r.port.answer) })
					}
					r.bg.wait(towerBackgroundBudget)
					synctest.Wait()
					row := r.row(t)
					if answers {
						assert.Equal(t, time.Second, time.Since(start))
						assert.Equal(t, "applied", row.Status, row.Error)
						assert.Equal(t, []string{"Run the tests"}, r.port.typed)
						return
					}
					assert.Equal(t, askanswer.StopBudget, time.Since(start))
					assert.Equal(t, "failed", row.Status)
					assert.Contains(t, row.Error, "Watchtower stopped while the line was typed")
				})
			})
		}
	}
}

// TestWatchmanLine_TwinStopsAfterTheApprove: the twin stops between the
// approve's write and its run. Nothing is typed and the row stays approved
// with no error: the press answers applying (ActResult has no word for
// approved) and the card, drawn from the row, offers Retry. Retry is refused
// while the twin is off and types the line once when it runs.
func TestWatchmanLine_TwinStopsAfterTheApprove(t *testing.T) {
	for name, o := range map[string]tower.Origin{"mac": macOrigin, "phone": phoneOrigin} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newLineRig(t, db.OpenTestDB(t))
				r.agentIs(t, "waiting")
				on := r.running
				r.running = func() bool { return r.row(t).Status == "pending" }
				res := r.approve(t, o)
				synctest.Wait()
				assert.Equal(t, "applying", res.Status)
				assert.Empty(t, res.Error)
				assert.Equal(t, "approved", r.row(t).Status)

				resp := r.press(t, o, api.ActParams{ApprovalVerb: api.ApprovalRetry})
				synctest.Wait()
				require.NotNil(t, resp.Refusal)
				assert.Equal(t, api.CodeUnsupported, resp.Refusal.Code)
				assert.Equal(t, "approved", r.row(t).Status)
				assert.Empty(t, r.port.typed)

				r.running = on
				for range 2 { // the second press finds it applied
					r.press(t, o, api.ActParams{ApprovalVerb: api.ApprovalRetry})
					synctest.Wait()
				}
				assert.Equal(t, "applied", r.row(t).Status)
				assert.Equal(t, []string{"Run the tests"}, r.port.typed)
			})
		})
	}
}

// TestWatchmanLine_CrashLeavesTheRowExecuting: a daemon that died holding the
// line leaves the row executing. The next daemon has no such line, and a
// retry does not type it: the row never looks typed.
func TestWatchmanLine_CrashLeavesTheRowExecuting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newLineRig(t, db.OpenTestDB(t))
		r.agentIs(t, "approval")
		r.approve(t, phoneOrigin)
		synctest.Wait()
		// The crash: the first Answerer is never asked again.
		next := askanswer.New(askanswer.Deps{DB: r.d, Sessions: r.port})
		r.agentIs(t, "waiting")
		next.DeliverHeld(t.Context())
		r.press(t, macOrigin, api.ActParams{ApprovalVerb: api.ApprovalRetry})
		synctest.Wait()
		assert.Equal(t, "executing", r.row(t).Status)
		assert.Empty(t, r.port.typed)
		r.stop()
		synctest.Wait()
	})
}

// TestWatchmanLine_CLIRefuses: `watchtower actions` is a process without the
// delivery: approve leaves the card pending, apply (--force too) leaves an
// approved one approved, --force still frees a stuck one into failed without
// running it, and reject works.
func TestWatchmanLine_CLIRefuses(t *testing.T) {
	d := writeActionsConfig(t)
	r := newLineRig(t, d)
	id := strconv.FormatInt(r.action.ID, 10)
	set := func(status string) {
		_, err := d.Exec(`UPDATE agent_actions SET status = ? WHERE id = ?`, status, r.action.ID)
		require.NoError(t, err)
	}
	for _, c := range []struct {
		from string
		args []string
	}{
		{"pending", []string{"approve", id}},
		{"approved", []string{"apply", id}},
		{"approved", []string{"apply", id, "--force"}},
	} {
		set(c.from)
		_, err := runActions(t, c.args...)
		require.ErrorContains(t, err, "only Watchtower's daemon can run this", c.args)
		assert.Equal(t, c.from, r.row(t).Status, c.args)
	}
	set("executing")
	_, err := runActions(t, "apply", id, "--force")
	require.Error(t, err)
	assert.Equal(t, "failed", r.row(t).Status)
	set("pending")
	_, err = runActions(t, "reject", id)
	require.NoError(t, err)
	assert.Equal(t, "rejected", r.row(t).Status)
	assert.Empty(t, r.port.typed)
}
