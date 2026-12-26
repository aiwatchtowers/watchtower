package automations_test

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dop251/goja"

	"watchtower/internal/automations"
	"watchtower/internal/automations/automationstest"
	"watchtower/internal/db"
)

// epochLease is a lease probe whose holder and epoch the test moves.
type epochLease struct {
	held  atomic.Bool
	aoh   atomic.Bool
	epoch atomic.Uint64
}

func newEpochLease(epoch uint64) *epochLease {
	l := &epochLease{}
	l.held.Store(true)
	l.epoch.Store(epoch)
	return l
}

func (l *epochLease) probe() automations.HostLease {
	return automations.HostLease{Held: l.held.Load(), Epoch: l.epoch.Load(), AOH: l.aoh.Load()}
}

// TestAuto08_ResumesOnTheNewHolderOnce: a personal run waiting on an
// approval while the lease moves to another epoch (the other host took it
// and this one got it back) leaves its wait without a write; the sweep of
// the new epoch keeps it for a resume and the resume pass picks it up from
// its replay — once: one proposal, one resume, the write applied once.
func TestAuto08_ResumesOnTheNewHolderOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		lease := newEpochLease(1)
		w := newWriteFixtureOpts(t, exOpts{lease: lease.probe})
		a := w.seedWrite(t, []string{"tool:create_target"}, "", waitScript)
		id := w.enqueue(t, a, db.TriggerManual)
		stop := runExecutor(t, w.exFixture)
		defer stop()
		w.waitStatus(t, id, db.RunWaiting)
		action := w.onlyAction(t)

		lease.epoch.Store(2)
		w.e.Wake()
		synctest.Wait()
		w.e.Wake()
		synctest.Wait()
		if r := w.run(t, id); r.Status != db.RunWaiting {
			t.Fatalf("run after the lease moved = %s/%s (%s); want waiting again (resumed)", r.Status, r.ErrorKind, r.Error)
		}
		logs := w.logs.String()
		mustContain(t, "log", logs, "the writer lease moved while it waited")
		if n := strings.Count(logs, "resumed after restart"); n != 1 {
			t.Fatalf("resumes = %d; want 1\n%s", n, logs)
		}
		w.onlyAction(t) // no second proposal

		w.approveAndApply(t, action.ID)
		w.e.Wake()
		r := w.waitEnded(t, id)
		if r.Status != db.RunSucceeded || summaryObject(t, r)["status"] != "applied" {
			t.Fatalf("run = %s (%s) %s; want succeeded with the applied write", r.Status, r.Error, r.Summary)
		}
	})
}

// TestAOHHostEndsSlackLiveAndWorkbenchRuns: on the always-on host a queued
// manual run of a slack:live recipe ends unstarted (cancelled, not
// runnable) with AOHHostSkipMessage; a plain personal recipe runs.
func TestAOHHostEndsSlackLiveAndWorkbenchRuns(t *testing.T) {
	lease := newEpochLease(1)
	lease.aoh.Store(true)
	folder, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := newExFixture(t, exOpts{lease: lease.probe, backends: func(_ *exFixture, b *automations.Backends) {
		b.Workbench = folderWB(folder)
	}})
	live := f.enqueue(t, f.seedText(t, "live", liveRecipe(`return "ran"`), false), db.TriggerManual)
	bench := f.enqueue(t, seedWorkbenchRecipe(t, f, folder, "build"), db.TriggerManual)
	plain := f.enqueue(t, f.seed(t, "plain", `return 1`, false), db.TriggerManual)
	f.step(t, 1)
	for _, id := range []int64{live, bench} {
		r := f.wantRun(t, id, db.RunCancelled, db.ErrKindNotRunnable)
		mustContain(t, "error", r.Error, automations.AOHHostSkipMessage)
	}
	f.wantRun(t, plain, db.RunSucceeded, "")
}

// mcpRecipeText is a recipe allowed mcp:github/* running script.
func mcpRecipeText(script string) string {
	return strings.Replace(exRecipeText(script, ""), "  - llm:light\n", "  - llm:light\n  - mcp:github/*\n", 1)
}

// mcpHostFixture is an executor fixture on the always-on host (lease held,
// AOH) whose Quick Connection caller is m.
func mcpHostFixture(t *testing.T, m *automationstest.FakeMCP) *exFixture {
	t.Helper()
	lease := newEpochLease(1)
	lease.aoh.Store(true)
	return newExFixture(t, exOpts{lease: lease.probe,
		backends: func(_ *exFixture, b *automations.Backends) { b.MCP = m }})
}

// TestAOHMcpWithConnectionRuns: on the always-on host an mcp() call to a
// connection signed in there is made and the run succeeds.
func TestAOHMcpWithConnectionRuns(t *testing.T) {
	m := &automationstest.FakeMCP{Result: json.RawMessage(`{"prs":[7]}`)}
	f := mcpHostFixture(t, m)

	id := f.enqueue(t, f.seedText(t, "prs", mcpRecipeText(`return mcp("github", "list_prs").prs[0]`), false), db.TriggerManual)
	f.step(t, 1)
	r := f.wantRun(t, id, db.RunSucceeded, "")
	if r.Summary != "7" || len(m.Calls()) != 1 {
		t.Fatalf("summary = %q, calls = %d; want 7 from one call", r.Summary, len(m.Calls()))
	}
}

// TestAOHMcpWithoutConnectionEndsUnavailable: on the always-on host an
// mcp() call to a connection not signed in there ends the run
// connection_unavailable, uncatchable, with nothing sent and nothing
// committed; on the primary the same failure stays the catchable
// NotAvailable it is on main.
func TestAOHMcpWithoutConnectionEndsUnavailable(t *testing.T) {
	script := `state.set("k", "v"); output.inbox({title: "recipe card", body: "b"}); try { mcp("github", "list_prs") } catch (e) { return "caught " + e.name }; return "went on"`
	for _, c := range []struct {
		name   string
		caller *automationstest.FakeMCP // nil: no caller configured
		cause  string                   // the caller's cause, kept in the message
	}{
		{"not signed in", &automationstest.FakeMCP{Err: fmt.Errorf("%w: not signed in on this host", automations.ErrMCPNotAvailable)}, "not signed in on this host"},
		{"no caller", nil, "no Quick Connection caller is configured"},
	} {
		t.Run(c.name, func(t *testing.T) {
			lease := newEpochLease(1)
			lease.aoh.Store(true)
			f := newExFixture(t, exOpts{lease: lease.probe, backends: func(_ *exFixture, b *automations.Backends) {
				if c.caller != nil {
					b.MCP = c.caller
				}
			}})
			a := f.seedText(t, "prs", mcpRecipeText(script), false)
			id := f.enqueue(t, a, db.TriggerManual)
			f.step(t, 1)
			r := f.wantRun(t, id, db.RunFailed, db.ErrKindBackend)
			want := automations.ConnectionUnavailablePrefix + `Quick Connection "github" is not available on the always-on host: ` + c.cause
			if r.Error != want {
				t.Fatalf("error = %q; want %q", r.Error, want)
			}
			if state, err := f.d.GetAutomationState(a.ID); err != nil || strings.Contains(string(state), `"k"`) {
				t.Fatalf("state = %s (%v); want nothing committed", state, err)
			}
			wantUnavailableCard(t, f, a, id)
		})
	}

	// Fenced: the lease moves on under the end's transaction. Neither the
	// end nor the card is written; the holder ends the run.
	t.Run("lease moved at the end", func(t *testing.T) {
		lease := newEpochLease(1)
		lease.aoh.Store(true)
		var moved atomic.Bool // the run's mcp() call moves the lease on
		f := newExFixture(t, exOpts{lease: lease.probe,
			leaseNow: func() automations.HostLease {
				if moved.Load() {
					return automations.HostLease{AOH: true}
				}
				return automations.HostLease{Held: true, Epoch: 1, AOH: true}
			},
			backends: func(_ *exFixture, b *automations.Backends) {
				b.MCP = leaseMovingMCP{FakeMCP: &automationstest.FakeMCP{Err: automations.ErrMCPNotAvailable}, moved: &moved}
			}})
		id := f.enqueue(t, f.seedText(t, "prs", mcpRecipeText(script), false), db.TriggerManual)
		f.step(t, 1)
		if r := f.run(t, id); r.Status != db.RunRunning || r.FinishedAt != nil {
			t.Fatalf("run = %s; want still running for the holder to end", r.Status)
		}
		if outs := f.outputs(t); len(outs) != 0 {
			t.Fatalf("outputs = %+v; want none without the lease", outs)
		}
	})

	t.Run("primary", func(t *testing.T) {
		f := newExFixture(t, exOpts{lease: newEpochLease(1).probe,
			backends: func(_ *exFixture, b *automations.Backends) {
				b.MCP = &automationstest.FakeMCP{Err: automations.ErrMCPNotAvailable}
			}})
		id := f.enqueue(t, f.seedText(t, "prs", mcpRecipeText(script), false), db.TriggerManual)
		f.step(t, 1)
		if r := f.wantRun(t, id, db.RunSucceeded, ""); r.Summary != "caught NotAvailable" {
			t.Fatalf("summary = %q; want the catchable NotAvailable", r.Summary)
		}
	})
}

// wantUnavailableCard wants exactly one output: the system card of a
// connection_unavailable end (owner ask #2590), with its Sign In link to
// the always-on host section of Settings → Mobile, and none of the
// recipe's own buffered outputs.
func wantUnavailableCard(t *testing.T, f *exFixture, a db.Automation, runID int64) {
	t.Helper()
	outs := f.outputs(t)
	if len(outs) != 1 {
		t.Fatalf("outputs = %+v; want the one unavailable card", outs)
	}
	o := outs[0]
	if o.Kind != "inbox" || o.RunID != runID || o.AutomationID != a.ID || o.OutputKey != automations.UnavailableCardKey("github") {
		t.Fatalf("card = %+v; want github's living inbox card, written by run %d", o, runID)
	}
	if want := "github is not signed in on the always-on host"; o.Title != want {
		t.Errorf("title = %q; want %q", o.Title, want)
	}
	mustContain(t, "body", o.Body, "Executor test ran on the always-on host and could not reach github.")
	mustContain(t, "body", o.Body, "Sign in on the always-on host from Watchtower on your tower: Settings → Mobile.")
	want := []db.InboxAction{{Kind: db.InboxActionLink, Label: "Sign In on the Always-on Host",
		Open: "watchtower-nav://settings/mobile#always-on-host", Primary: true}}
	if !reflect.DeepEqual(o.Actions, want) {
		t.Errorf("actions = %+v; want %+v", o.Actions, want)
	}
	if o.ContentHash == "" {
		t.Error("content hash empty; want the card's hash")
	}
}

// movePeerRun turns this database's run id into the row the peer host
// would hold for it once the journal shipped it: a fresh local id with
// host and origin_id naming the origin, its steps, replay log, outputs, asks and
// proposals moved along (apply inserts a peer row with a fresh id, NaturalKey
// [host, origin_id]). It returns the new local id.
func movePeerRun(t *testing.T, d *db.DB, id int64) int64 {
	t.Helper()
	rows, err := d.Query(`SELECT name FROM pragma_table_info('automation_runs') WHERE name NOT IN ('id', 'host', 'origin_id')`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var cols []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			t.Fatal(err)
		}
		cols = append(cols, c)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	list := strings.Join(cols, ", ")
	moved := id + 1000
	for _, q := range []string{
		`INSERT INTO automation_runs (id, host, origin_id, ` + list + `) SELECT ?, 'host-mac', id, ` + list + ` FROM automation_runs WHERE id = ?`,
		`UPDATE automation_run_steps SET run_id = ? WHERE run_id = ?`,
		`UPDATE automation_run_replay SET run_id = ? WHERE run_id = ?`,
		`UPDATE automation_outputs SET run_id = ? WHERE run_id = ?`,
		`UPDATE owner_asks SET automation_run_id = ? WHERE automation_run_id = ?`,
		`UPDATE terminal_sessions SET automation_run_id = ? WHERE automation_run_id = ?`,
	} {
		if _, err := d.Exec(q, moved, id); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if _, err := d.Exec(`UPDATE agent_actions SET context_id = ? WHERE context_type = 'automation_run' AND context_id = ?`,
		strconv.FormatInt(moved, 10), strconv.FormatInt(id, 10)); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`DELETE FROM automation_runs WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	return moved
}

// TestAOHTriggerRunIDIsTheOriginsOnBothHosts (Task 21): trigger.run_id is
// the run's id on the host that queued it — on the peer too, where the
// shipped row has another local id — so a run whose replayed steps carry
// it resumes on the peer instead of ending "ran differently".
func TestAOHTriggerRunIDIsTheOriginsOnBothHosts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWriteFixture(t)
		a := w.seedWrite(t, []string{"tool:create_target"}, "", `log("run " + trigger.run_id); `+waitScript)
		id := w.enqueue(t, a, db.TriggerManual)
		w.stopWhileWaiting(t, id)
		action := w.onlyAction(t)

		peer := movePeerRun(t, w.d, id)
		w.restart()
		stop := runExecutor(t, w.exFixture)
		defer stop()
		w.waitStatus(t, peer, db.RunWaiting)
		w.approveAndApply(t, action.ID)
		w.e.Wake()
		r := w.waitEnded(t, peer)
		if r.Status != db.RunSucceeded {
			t.Fatalf("run on the peer = %s/%s (%s); want resumed and succeeded", r.Status, r.ErrorKind, r.Error)
		}
		for _, s := range w.steps(t, peer) {
			if got := s.Name + s.ArgsJSON + s.ResultSummary; s.Kind == "log" && !strings.Contains(got, fmt.Sprintf("run %d", id)) {
				t.Errorf("log step %q; want the origin's run id %d", got, id)
			}
		}
	})
}

// replyFromThePeer turns reply run id, queued here by a press of card,
// into the run the peer would have queued and shipped: the run row a peer
// copy (host, origin_id) and its payload's output_id the card's id on the
// peer, peerCard; origin, when not 0, is what the peer's press recorded as
// the card's origin id (output_origin_id: the peer's card was a copy of
// this host's own).
func replyFromThePeer(t *testing.T, d *db.DB, id, peerCard, origin int64) {
	t.Helper()
	r, err := d.GetAutomationRun(id)
	if err != nil {
		t.Fatal(err)
	}
	var p db.ReplyPayload
	if err := json.Unmarshal([]byte(r.EventJSON), &p); err != nil {
		t.Fatal(err)
	}
	p.Reply.OutputID, p.Reply.OutputOriginID = peerCard, origin
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE automation_runs SET host = 'host-mac', origin_id = ?, event_json = ? WHERE id = ?`,
		id+500, string(raw), id); err != nil {
		t.Fatal(err)
	}
}

// TestAOHReplyRunFindsItsCardOnEitherHost (Task 21): a reply run's
// event_json names the card by the pressing host's id and, for a living
// card, its key; the run's host resolves it by the key, else through
// automation_outputs' natural key, so the card-changed
// check (AUTO-06) reads the pressed card, not whatever row has that id
// here.
func TestAOHReplyRunFindsItsCardOnEitherHost(t *testing.T) {
	cases := []struct {
		name     string
		peerCopy bool // the card here is the peer's (host, origin_id 77)
		origin   bool // the press recorded output_origin_id
		rewrite  string
		want     string
	}{
		{"the peer's own card", true, false, "h1", db.RunSucceeded},
		{"the peer's own card, changed", true, false, "h2", db.RunCancelled},
		{"this host's card pressed on the peer", false, true, "h1", db.RunSucceeded},
		{"this host's card pressed on the peer, changed", false, true, "h2", db.RunCancelled},
		// fix round 3 (codex P2 #3): a living card is found by its key,
		// (automation_id, output_key), before any id: here the row of key
		// "bugs" is neither the peer's copy of id 88 nor named by an
		// origin id (one host re-created the card after output.remove, or
		// the journal merged the two hosts' rows on the key), and the
		// press still resolves to it; the hash check then decides.
		{"a keyed card known here by another id", false, false, "h1", db.RunSucceeded},
		{"a keyed card known here by another id, changed", false, false, "h2", db.RunCancelled},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newExFixture(t, exOpts{})
			a := f.seedText(t, "triage", replyRecipeText(replyCardScript), false)
			f.writeCard(t, a, "h1")
			card := f.cardID(t, a)
			id := f.pressCard(t, a, "h1")
			// a decoy at the peer's id: an unrelated card of the same hash
			// would pass a lookup by the bare id only when hashes match, so
			// it carries another hash.
			if _, err := f.d.Exec(`INSERT INTO automation_outputs (id, automation_id, run_id, kind, title, body, content_hash)
				SELECT 88, automation_id, run_id, 'inbox', 'decoy', '', 'other' FROM automation_outputs WHERE id = ?`, card); err != nil {
				t.Fatal(err)
			}
			peerCard, origin := int64(88), int64(0)
			if tc.peerCopy {
				if _, err := f.d.Exec(`UPDATE automation_outputs SET host = 'host-mac', origin_id = 88 WHERE id = ?`, card); err != nil {
					t.Fatal(err)
				}
			}
			if tc.origin {
				origin = card
			}
			replyFromThePeer(t, f.d, id, peerCard, origin)
			if tc.rewrite != "h1" {
				if _, err := f.d.Exec(`UPDATE automation_outputs SET content_hash = ? WHERE id = ?`, tc.rewrite, card); err != nil {
					t.Fatal(err)
				}
			}
			f.step(t, 1)
			if r := f.run(t, id); r.Status != tc.want {
				t.Fatalf("reply run = %s/%s (%s); want %s", r.Status, r.ErrorKind, r.Error, tc.want)
			}
		})
	}
}

// TestAOHPressOnAPeerCardRecordsItsOrigin (Task 21): a press on a card the
// peer wrote records the card's origin id beside this host's id, so the
// peer resolves the card it owns; a press on this host's own card records
// none.
func TestAOHPressOnAPeerCardRecordsItsOrigin(t *testing.T) {
	for name, peer := range map[string]bool{"own card": false, "peer's card": true} {
		t.Run(name, func(t *testing.T) {
			f := newExFixture(t, exOpts{})
			a := f.seedText(t, "triage", replyRecipeText(replyCardScript), false)
			f.writeCard(t, a, "h1")
			card := f.cardID(t, a)
			if peer {
				if _, err := f.d.Exec(`UPDATE automation_outputs SET host = 'host-aoh', origin_id = 41 WHERE id = ?`, card); err != nil {
					t.Fatal(err)
				}
			}
			id := f.pressCard(t, a, "h1")
			var p db.ReplyPayload
			if err := json.Unmarshal([]byte(f.run(t, id).EventJSON), &p); err != nil {
				t.Fatal(err)
			}
			want := int64(0)
			if peer {
				want = 41
			}
			if p.Reply.OutputID != card || p.Reply.OutputOriginID != want || p.Reply.OutputKey != "bugs" {
				t.Fatalf("reply = output %d origin %d key %q; want %d origin %d key bugs", p.Reply.OutputID, p.Reply.OutputOriginID, p.Reply.OutputKey, card, want)
			}
		})
	}
}

// TestAOHPrimitiveGetsThePeerRowsLocalRunID (Task 21 fix round 3, F2): a
// watch-slot run whose row the journal shipped from the peer (host,
// origin_id set, origin_id ≠ the local id) runs here. Its primitive reads
// its own run by PrimitiveCall.Trigger.RunID (track.scan's
// GetAutomationRun, reaction.compose's slot key): that is the local id,
// while the script's trigger.run_id stays the origin's.
func TestAOHPrimitiveGetsThePeerRowsLocalRunID(t *testing.T) {
	p := &fakePrimitive{res: automations.PrimitiveResult{Status: "done"}}
	f := builtinFixture(t, map[string]*fakePrimitive{"track.scan": p})
	a := f.seedWatch(t, "watch", `track.scan({instruction: "acme launch"}); return String(trigger.run_id);`, false)
	id := f.enqueueReq(t, db.EnqueueRequest{AutomationID: a.ID, Trigger: db.TriggerSync})
	origin := id + 500
	if _, err := f.d.Exec(`UPDATE automation_runs SET host = 'host-mac', origin_id = ? WHERE id = ?`, origin, id); err != nil {
		t.Fatal(err)
	}
	r, err := f.e.ExecuteBuiltinInline(context.Background(), id)
	if err != nil {
		t.Fatalf("ExecuteBuiltinInline: %v", err)
	}
	if r.Status != db.RunSucceeded || r.Summary != fmt.Sprint(origin) {
		t.Fatalf("run = %s %q (%s); want succeeded with the origin's run id %d", r.Status, r.Summary, r.Error, origin)
	}
	if p.count() != 1 {
		t.Fatalf("primitive called %d times", p.count())
	}
	got, err := f.d.GetAutomationRun(p.calls[0].Trigger.RunID)
	if err != nil || got.ID != id {
		t.Fatalf("primitive's run %d → %v, %v; want the local row %d", p.calls[0].Trigger.RunID, got, err, id)
	}
}

// TestAOHUnavailableCardWriteFailureStillEndsTheRun (Task 21 fix round 3,
// F3): the connection_unavailable end carries its card (RunFinish.Card);
// when every attempt to write it is refused, the run still ends — the
// minimal failed/backend end without the card, as a refused commit does —
// so it does not stay running and hold its slot until a restart.
func TestAOHUnavailableCardWriteFailureStillEndsTheRun(t *testing.T) {
	lease := newEpochLease(1)
	lease.aoh.Store(true)
	f := newExFixture(t, exOpts{lease: lease.probe, backends: func(_ *exFixture, b *automations.Backends) {
		b.MCP = &automationstest.FakeMCP{Err: automations.ErrMCPNotAvailable}
	}})
	if _, err := f.d.Exec(failOutputsTrigger); err != nil {
		t.Fatal(err)
	}
	pauses := 0
	automations.SetExecutorFinishPause(f.e, func(context.Context, int) { pauses++ })
	id := f.enqueue(t, f.seedText(t, "prs", mcpRecipeText(`mcp("github", "list_prs")`), false), db.TriggerManual)
	f.step(t, 1)
	r := f.wantRun(t, id, db.RunFailed, db.ErrKindBackend)
	mustContain(t, "error", r.Error, "could not be finished as failed")
	mustContain(t, "error", r.Error, "injected output failure")
	if pauses != 3 {
		t.Errorf("pauses = %d; want 3 retries before the minimal end", pauses)
	}
	if n := f.count(t, "automation_outputs"); n != 0 {
		t.Errorf("outputs = %d; want none (the card's write was refused)", n)
	}
}

// TestAOHUnavailableCardIsOneLivingCardPerConnection (Task 21 fix round 3,
// F5): a recipe that keeps running into the same missing connection keeps
// one card for it — a living card under the reserved key of (automation,
// connection), rewritten by each end with the latest run — instead of one
// card per run. Another connection gets its own card. A card the owner
// marked done before a later run started comes back open with that run's
// end (fix round 4: a later failure is never silent), still one card.
func TestAOHUnavailableCardIsOneLivingCardPerConnection(t *testing.T) {
	lease := newEpochLease(1)
	lease.aoh.Store(true)
	var conn atomic.Value
	conn.Store("github")
	pick := exModule{name: "pick", fns: map[string]automations.SDKFunc{
		"connection": func(*automations.Env, goja.FunctionCall, *goja.Runtime) (any, error) { return conn.Load(), nil },
	}}
	f := newExFixture(t, exOpts{lease: lease.probe,
		modules: func(*exFixture) []automations.Module { return []automations.Module{pick} },
		backends: func(_ *exFixture, b *automations.Backends) {
			b.MCP = &automationstest.FakeMCP{Err: automations.ErrMCPNotAvailable}
		}})
	text := strings.Replace(mcpRecipeText(`mcp(connection(), "list_prs")`), "  - mcp:github/*\n", "  - mcp:github/*\n  - mcp:gitlab/*\n", 1)
	a := f.seedText(t, "prs", text, false)
	first := f.enqueue(t, a, db.TriggerManual)
	f.step(t, 1)
	second := f.enqueue(t, a, db.TriggerManual)
	f.step(t, 1)
	f.wantRun(t, second, db.RunFailed, db.ErrKindBackend)
	wantUnavailableCard(t, f, a, second)
	f.wantRun(t, first, db.RunFailed, db.ErrKindBackend)

	if _, err := f.d.Exec(`UPDATE automation_outputs SET done_at = ?`, exStart.UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	f.clock.Advance(time.Minute) // the next run starts after the owner's Done
	third := f.enqueue(t, a, db.TriggerManual)
	f.step(t, 1)
	f.wantRun(t, third, db.RunFailed, db.ErrKindBackend)
	outs := f.outputs(t)
	if len(outs) != 1 || outs[0].DoneAt != nil || outs[0].ReadAt != nil {
		t.Fatalf("outputs = %+v; want the one card, open and unread again", outs)
	}

	conn.Store("gitlab")
	other := f.enqueue(t, a, db.TriggerManual)
	f.step(t, 1)
	f.wantRun(t, other, db.RunFailed, db.ErrKindBackend)
	if n := len(f.outputs(t)); n != 2 {
		t.Fatalf("outputs = %d; want a second card for gitlab", n)
	}
}

// TestAOHRecipeCannotWriteTheReservedUnavailableKey (F5): the unavailable
// card's key lies outside what output.inbox and output.remove accept (a
// control character), so no living recipe can overwrite or remove it.
func TestAOHRecipeCannotWriteTheReservedUnavailableKey(t *testing.T) {
	f := newExFixture(t, exOpts{})
	key := strconv.Quote(automations.UnavailableCardKey("github"))
	for _, script := range []string{
		`output.inbox({key: ` + key + `, title: "t", body: "b"})`,
		`output.remove({key: ` + key + `})`,
	} {
		a := f.seedText(t, "living"+strconv.Itoa(len(script)), exRecipeText(script, "artifacts: living\n"), false)
		id := f.enqueue(t, a, db.TriggerManual)
		f.step(t, 1)
		if r := f.run(t, id); r.Status != db.RunFailed || !strings.Contains(r.Error, "control characters") {
			t.Errorf("%s: run = %s (%s); want refused for its key", script, r.Status, r.Error)
		}
	}
	if n := f.count(t, "automation_outputs"); n != 0 {
		t.Errorf("outputs = %d; want none", n)
	}
}

// leaseMovingMCP is a FakeMCP whose call marks the lease moved, so a test's
// leaseNow agrees with the probe until the run is under way.
type leaseMovingMCP struct {
	*automationstest.FakeMCP
	moved *atomic.Bool
}

func (m leaseMovingMCP) Call(ctx context.Context, server, tool string, args json.RawMessage) (json.RawMessage, error) {
	m.moved.Store(true)
	return m.FakeMCP.Call(ctx, server, tool, args)
}
