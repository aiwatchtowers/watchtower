package watchmanact

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"log"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"watchtower/internal/askanswer"
	"watchtower/internal/asks"
	"watchtower/internal/db"
	"watchtower/internal/sessionstate"
)

// stallPort is a session host for the stall watch: every live session's run
// began an hour before t0; Deliver answers outcome (submitted by default),
// or fails with deliverErr.
type stallPort struct {
	mu         sync.Mutex
	live       map[int64]bool
	liveErr    error
	startedAt  time.Time
	outcome    string
	deliverErr error
	lines      []string
	holds      []bool // each request's HoldIfPromptText
	run        uint64 // the live runs' id (0 = 1)
	onLive     func() // runs at each read of a live session
}

func (p *stallPort) Live(_ context.Context, id int64) (askanswer.LiveRun, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.liveErr != nil {
		return askanswer.LiveRun{}, false, p.liveErr
	}
	if !p.live[id] {
		return askanswer.LiveRun{}, false, nil
	}
	if p.onLive != nil {
		p.onLive()
	}
	return askanswer.LiveRun{SessionID: id, Run: max(p.run, 1), Agent: "claude", StartedAt: p.startedAt}, true, nil
}

func (p *stallPort) Deliver(_ context.Context, r askanswer.DeliverRequest) (askanswer.DeliverResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.lines = append(p.lines, r.Text)
	p.holds = append(p.holds, r.HoldIfPromptText)
	if p.deliverErr != nil {
		return askanswer.DeliverResult{}, p.deliverErr
	}
	out := p.outcome
	if out == "" {
		out = askanswer.DeliverSubmitted
	}
	return askanswer.DeliverResult{Outcome: out}, nil
}

func (p *stallPort) set(outcome string, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.outcome, p.deliverErr = outcome, err
}

func (p *stallPort) delivered() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.lines...)
}

var stallT0 = time.Date(2026, 11, 21, 10, 0, 0, 0, time.UTC)

// stallEnv is one armed live session on a target, the twin over a fake
// clock, the stallPort and a scripted worktree HEAD.
type stallEnv struct {
	t                   *testing.T
	db                  *db.DB
	port                *stallPort
	wb, session, target int64
	mu                  sync.Mutex
	now                 time.Time
	head                string
	headErr             error
	onHead              func()
	answerer            *askanswer.Answerer
	twin                *Twin
	folder              string // the session's folder Head must be read in
}

func newStallEnv(t *testing.T) *stallEnv {
	t.Helper()
	e := &stallEnv{t: t, db: db.OpenTestDB(t), port: &stallPort{live: map[int64]bool{}, startedAt: stallT0.Add(-time.Hour)},
		now: stallT0, head: "c0ffee", folder: "/tmp/acme"}
	wb, err := e.db.CreateWorkbench("acme", t.TempDir())
	e.must(err)
	e.wb = wb
	res, err := e.db.Exec(`INSERT INTO targets (text, level, custom_label, period_start, period_end, source_type, project_id)
		VALUES ('Ship the export', 'custom', 'project', '2026-11-21', '2026-11-21', 'chat', ?)`, wb)
	e.must(err)
	e.target, _ = res.LastInsertId()
	res, err = e.db.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, target_id)
		VALUES (?, 'claude', 'New session', '/tmp/acme', 'uuid', ?)`, wb, e.target)
	e.must(err)
	e.session, _ = res.LastInsertId()
	e.port.live[e.session] = true
	e.arm()
	e.answerer = askanswer.New(askanswer.Deps{DB: e.db, Sessions: e.port, Clock: e.clock})
	e.twin = e.newTwin()
	return e
}

// newTwin is a twin over e's database, port and clock (a restarted daemon
// builds a new one).
func (e *stallEnv) newTwin() *Twin {
	return NewTwin(TwinDeps{
		DB: e.db, Answerer: e.answerer, Live: e.port.Live, Clock: e.clock,
		Head: func(_ context.Context, folder string) (string, error) {
			e.mu.Lock()
			head, err, hook, want := e.head, e.headErr, e.onHead, e.folder
			e.mu.Unlock()
			if folder != want {
				e.t.Errorf("Head read %q, want the session's folder", folder)
			}
			if hook != nil {
				hook()
			}
			return head, err
		},
	})
}

func (e *stallEnv) must(err error) {
	e.t.Helper()
	if err != nil {
		e.t.Fatal(err)
	}
}

func (e *stallEnv) clock() time.Time {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.now
}

func (e *stallEnv) arm() {
	e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: e.session, ArmedAt: stallT0.Add(-2 * time.Hour), ArmedBy: "cli"}))
}

func (e *stallEnv) setHead(h string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.head = h
}

// state writes the session's hook state at time `at`, background cleared.
func (e *stallEnv) state(state string, at time.Time) {
	e.t.Helper()
	_, err := e.db.Exec(`UPDATE terminal_sessions SET agent_state = ?, agent_state_at = ?, agent_background = NULL,
		agent_background_at = NULL, agent_background_shells = NULL WHERE id = ?`, state, db.AgentStateStamp(at), e.session)
	e.must(err)
}

// stop ends the agent's turn at time `at` with nothing in the background.
func (e *stallEnv) stop(at time.Time) { e.state("waiting", at) }

// background sets the Stop's background report: agents and shells at at.
func (e *stallEnv) background(agents, shells int, at time.Time) {
	e.t.Helper()
	_, err := e.db.Exec(`UPDATE terminal_sessions SET agent_background = ?, agent_background_shells = ?, agent_background_at = ?
		WHERE id = ?`, agents, shells, db.AgentStateStamp(at), e.session)
	e.must(err)
}

// check runs one tick at time `at` and returns how many lines were delivered so far.
func (e *stallEnv) check(at time.Time) int {
	e.mu.Lock()
	e.now = at
	e.mu.Unlock()
	e.twin.CheckStalls(context.Background())
	return len(e.port.delivered())
}

func (e *stallEnv) row() *db.WatchmanStallRow {
	e.t.Helper()
	st, err := e.db.WatchmanStall(e.session)
	e.must(err)
	return st
}

func (e *stallEnv) stallItems() []db.WatchmanItem {
	e.t.Helper()
	rows, err := e.db.Query(`SELECT state, outcome, park_reason, unsure, ref_kind, ref_id, session_id, target_id, workbench_id
		FROM watchman_items WHERE kind = 'stall'`)
	e.must(err)
	defer rows.Close()
	var out []db.WatchmanItem
	for rows.Next() {
		var it db.WatchmanItem
		var unsure int
		e.must(rows.Scan(&it.State, &it.Outcome, &it.ParkReason, &unsure, &it.RefKind, &it.RefID, &it.SessionID, &it.TargetID, &it.WorkbenchID))
		it.Unsure = unsure == 1
		out = append(out, it)
	}
	e.must(rows.Err())
	return out
}

// pingCycle stops the agent at `at` and checks StallAfter later: the ping
// the stop earns (or not). It returns the time of the check.
func (e *stallEnv) pingCycle(at time.Time) time.Time {
	e.stop(at)
	e.check(at.Add(StallAfter))
	return at.Add(StallAfter)
}

// parkAfterThreePings drives three pings and the stop after them to the
// park, from start.
func (e *stallEnv) parkAfterThreePings(start time.Time) time.Time {
	e.t.Helper()
	at := start
	for i := 1; i <= StallMaxPings; i++ {
		at = e.pingCycle(at.Add(time.Second))
		if n := len(e.port.delivered()); n != i {
			e.t.Fatalf("after cycle %d: %d pings, want %d", i, n, i)
		}
	}
	at = e.pingCycle(at.Add(time.Second))
	if n := len(e.port.delivered()); n != StallMaxPings {
		e.t.Fatalf("a 4th ping went (%d)", n)
	}
	if items := e.stallItems(); len(items) != 1 {
		e.t.Fatalf("stall items = %d, want 1", len(items))
	}
	return at
}

func TestStall_NotPingedWhileAgentsWork(t *testing.T) {
	e := newStallEnv(t)
	e.stop(stallT0)
	e.background(1, 0, stallT0)
	for _, after := range []time.Duration{StallAfter, 10 * time.Minute, 3 * time.Hour} {
		if n := e.check(stallT0.Add(after)); n != 0 {
			t.Fatalf("pinged %d times %v after the stop while a sub-agent runs", n, after)
		}
	}
	if e.row() != nil {
		t.Fatal("a stall row for a working session")
	}
}

func TestStall_NotPingedWhileShellsRun(t *testing.T) {
	e := newStallEnv(t)
	e.stop(stallT0)
	e.background(0, 1, stallT0)
	for _, after := range []time.Duration{StallAfter, 30 * time.Minute, 2*time.Hour - time.Second} {
		if n := e.check(stallT0.Add(after)); n != 0 {
			t.Fatalf("pinged %v after the stop while a background shell runs", after)
		}
	}
}

// A shell reported over BackgroundShellCap ago (a dev server) no longer
// counts: the session is stopped from then on and pinged StallAfter later.
func TestStall_ShellsPastCapIsStopped(t *testing.T) {
	e := newStallEnv(t)
	e.stop(stallT0)
	e.background(0, 1, stallT0)
	capEnd := stallT0.Add(2 * time.Hour)
	if n := e.check(capEnd.Add(StallAfter - time.Second)); n != 0 {
		t.Fatal("pinged before 3 minutes past the shell cap")
	}
	if n := e.check(capEnd.Add(StallAfter)); n != 1 {
		t.Fatalf("pings = %d, want 1 once the shell is past its cap", n)
	}
}

func TestStall_NeedsApprovalNotPinged(t *testing.T) {
	e := newStallEnv(t)
	e.state("approval", stallT0)
	if n := e.check(stallT0.Add(time.Hour)); n != 0 {
		t.Fatal("pinged into a permission prompt")
	}
}

func TestStall_PingAfter3Min(t *testing.T) {
	e := newStallEnv(t)
	e.stop(stallT0)
	if n := e.check(stallT0.Add(StallAfter - time.Second)); n != 0 {
		t.Fatal("pinged at 2:59")
	}
	if e.row() != nil {
		t.Fatal("a row before the first ping")
	}
	if n := e.check(stallT0.Add(StallAfter)); n != 1 {
		t.Fatalf("pings at 3:00 = %d, want 1", n)
	}
	if got := e.port.delivered()[0]; got != StallPing {
		t.Fatalf("ping = %q", got)
	}
	st := e.row()
	if st == nil || st.Pings != 1 || st.LastPingAt == nil || !st.LastPingAt.Equal(stallT0.Add(StallAfter)) ||
		!st.StoppedAt.Equal(stallT0) || st.Head != "c0ffee" || st.AsksSeen != 0 || st.ParkedAt != nil {
		t.Fatalf("row = %+v", st)
	}
	// No new stop since the ping: nothing more, however long.
	if n := e.check(stallT0.Add(time.Hour)); n != 1 {
		t.Fatal("pinged again with no stop after the ping")
	}
}

func TestStall_ThreePingsThenParked(t *testing.T) {
	e := newStallEnv(t)
	at := e.parkAfterThreePings(stallT0)
	items := e.stallItems()
	it := items[0]
	if it.State != "done" || it.Outcome != "parked" || it.ParkReason != "The agent stopped and did not go on after 3 pings" ||
		!it.Unsure || it.RefKind != "session" || it.RefID != e.session || it.SessionID != e.session ||
		it.TargetID != e.target || it.WorkbenchID != e.wb {
		t.Fatalf("stall item = %+v", it)
	}
	if st := e.row(); st.Pings != StallMaxPings || st.ParkedAt == nil {
		t.Fatalf("row = %+v, want parked at 3 pings", st)
	}
	// Parked: further stops ping nothing and journal nothing more.
	for i := 0; i < 3; i++ {
		at = e.pingCycle(at.Add(time.Minute))
	}
	if n := len(e.port.delivered()); n != StallMaxPings {
		t.Fatalf("pings while parked: %d", n-StallMaxPings)
	}
	if n := len(e.stallItems()); n != 1 {
		t.Fatalf("stall items = %d, want 1", n)
	}
}

func TestStall_ProgressResets(t *testing.T) {
	for _, c := range []struct {
		name     string
		progress func(e *stallEnv, at time.Time)
	}{
		{"new ask", func(e *stallEnv, _ time.Time) {
			e.must(e.db.WithTx(func(tx *sql.Tx) error {
				_, _, err := e.db.InsertOwnerAsk(tx, db.OwnerAsk{WorkbenchID: e.wb,
					SessionID: sql.NullInt64{Int64: e.session, Valid: true}, Kind: asks.KindQuestion, Title: "Which store?",
					Payload: oneQuestion})
				return err
			}))
			// The ask is answered at once (by the owner); it still counts.
			_, err := e.db.Exec(`UPDATE owner_asks SET status = 'answered', answer = '{"answers":[]}' WHERE session_id = ?`, e.session)
			e.must(err)
		}},
		{"finish", func(e *stallEnv, at time.Time) {
			// The finish drops the session from the watch; a resumed run
			// starts counting from zero.
			_, err := e.db.Exec(`UPDATE terminal_sessions SET finished_at = ? WHERE id = ?`, db.AgentStateStamp(at), e.session)
			e.must(err)
			_, err = e.db.PruneWatchmanStalls() // the daemon's upkeep
			e.must(err)
			if e.row() != nil {
				e.t.Fatal("a finished session kept its count")
			}
			_, err = e.db.Exec(`UPDATE terminal_sessions SET finished_at = NULL WHERE id = ?`, e.session)
			e.must(err)
		}},
		{"HEAD moved", func(e *stallEnv, _ time.Time) { e.setHead("beef00") }},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newStallEnv(t)
			at := e.parkAfterThreePings(stallT0)
			c.progress(e, at)
			at = e.pingCycle(at.Add(time.Minute))
			if n := len(e.port.delivered()); n != StallMaxPings+1 {
				t.Fatalf("pings after progress = %d, want %d", n, StallMaxPings+1)
			}
			if st := e.row(); st.Pings != 1 || st.ParkedAt != nil {
				t.Fatalf("row = %+v, want 1 ping, not parked", st)
			}
			// Three more without progress park again: the open item stays one.
			for i := 0; i < StallMaxPings; i++ {
				at = e.pingCycle(at.Add(time.Second))
			}
			if st := e.row(); st.Pings != StallMaxPings || st.ParkedAt == nil {
				t.Fatalf("row = %+v, want parked again", st)
			}
			if n := len(e.stallItems()); n != 1 {
				t.Fatalf("stall items = %d, want 1 open", n)
			}
		})
	}
}

// The owner's Mark done on the stall item lifts the park: the count starts
// again and a new stall gets its own item.
func TestStall_MarkDoneResumesPings(t *testing.T) {
	e := newStallEnv(t)
	at := e.parkAfterThreePings(stallT0)
	_, err := e.db.Exec(`UPDATE watchman_items SET owner_done_at = ? WHERE kind = 'stall'`, at.Format(time.RFC3339))
	e.must(err)
	at = e.pingCycle(at.Add(time.Minute))
	if n := len(e.port.delivered()); n != StallMaxPings+1 {
		t.Fatalf("pings after Mark done = %d", n)
	}
	for i := 0; i < StallMaxPings; i++ {
		at = e.pingCycle(at.Add(time.Second))
	}
	items := e.stallItems()
	if len(items) != 1 {
		t.Fatalf("stall items = %d, want the new one only", len(items))
	}
	var done sql.NullString
	e.must(e.db.QueryRow(`SELECT owner_done_at FROM watchman_items WHERE kind = 'stall'`).Scan(&done))
	if done.Valid {
		t.Fatal("the new stall item is marked done")
	}
}

// The owner's draft in the prompt: the host holds the ping instead of
// pasting it beside the draft. Nothing is sent or queued (DeliverHeld types
// nothing later), nothing counts, and the next tick offers it again.
func TestStall_DraftHoldsPing(t *testing.T) {
	e := newStallEnv(t)
	e.port.set(askanswer.DeliverHeld, nil)
	e.stop(stallT0)
	if n := e.check(stallT0.Add(StallAfter)); n != 1 {
		t.Fatalf("offers = %d, want 1", n)
	}
	e.port.mu.Lock()
	hold := e.port.holds[0]
	e.port.mu.Unlock()
	if !hold {
		t.Fatal("the ping did not ask the host to hold beside a draft")
	}
	if st := e.row(); st != nil {
		t.Fatalf("a held ping counted: %+v", st)
	}
	e.port.set("", nil)
	e.answerer.DeliverHeld(context.Background())
	if n := len(e.port.delivered()); n != 1 {
		t.Fatal("the held ping was queued and sent later")
	}
	if n := e.check(stallT0.Add(StallAfter + time.Minute)); n != 2 {
		t.Fatalf("offers = %d, want the ping offered again", n)
	}
	if st := e.row(); st == nil || st.Pings != 1 {
		t.Fatalf("row = %+v, want 1 ping once submitted", st)
	}
}

// A ping pasted but not submitted (typed) counts as an attempt: it reached
// the prompt and is never submitted or cleared by Watchman. While no later
// ping gets through and the session stays stopped, it is parked
// StallStuckAfter (9 min) after that attempt — with no new stop, and with a
// new stop whose offers are all held behind the typed line.
func TestStall_TypedThenStuckParks(t *testing.T) {
	for _, newStop := range []bool{false, true} {
		name := "no new stop"
		if newStop {
			name = "offers held"
		}
		t.Run(name, func(t *testing.T) {
			e := newStallEnv(t)
			e.port.set(askanswer.DeliverTyped, nil)
			e.stop(stallT0)
			typed := stallT0.Add(StallAfter)
			e.check(typed)
			if st := e.row(); st == nil || st.Pings != 1 || st.LastPingAt == nil || !st.LastPingAt.Equal(typed) {
				t.Fatalf("row = %+v, want the typed ping counted", st)
			}
			e.port.set(askanswer.DeliverHeld, nil)
			since := typed // the stuck clock: the later of the attempt and the stop
			if newStop {
				since = typed.Add(30 * time.Second) // the owner's own turn
				e.stop(since)
			}
			for m := 1; m < 9; m++ {
				e.check(since.Add(time.Duration(m) * time.Minute))
				if st := e.row(); st.ParkedAt != nil {
					t.Fatalf("parked %d min in", m)
				}
			}
			e.check(since.Add(StallStuckAfter))
			st := e.row()
			if st.ParkedAt == nil || st.Pings != 1 {
				t.Fatalf("row = %+v, want parked after 9 min", st)
			}
			items := e.stallItems()
			if len(items) != 1 || items[0].ParkReason != StallStuckReason {
				t.Fatalf("stall items = %+v, want one with the stuck reason", items)
			}
			n := len(e.port.delivered())
			e.check(since.Add(StallStuckAfter + 5*time.Minute))
			if len(e.port.delivered()) != n || len(e.stallItems()) != 1 {
				t.Fatal("offers or items after the park")
			}
		})
	}
}

// Mark done on a parked row, then a held offer: the reset clears the last
// ping, so it is not re-parked; the next submitted ping counts from 1.
func TestStall_MarkDoneThenHeldOfferNotReparked(t *testing.T) {
	e := newStallEnv(t)
	at := e.parkAfterThreePings(stallT0)
	_, err := e.db.Exec(`UPDATE watchman_items SET owner_done_at = ? WHERE kind = 'stall'`, at.Format(time.RFC3339))
	e.must(err)
	e.port.set(askanswer.DeliverHeld, nil)
	reset := at.Add(StallStuckAfter) // the stop is long past 9 min
	e.check(reset)
	st := e.row()
	if st.ParkedAt != nil || st.Pings != 0 || st.LastPingAt != nil || st.LastDelivery != "" {
		t.Fatalf("row = %+v, want reset and not parked", st)
	}
	e.port.set("", nil)
	e.check(reset.Add(time.Minute))
	if st := e.row(); st.Pings != 1 || st.ParkedAt != nil {
		t.Fatalf("row = %+v, want normal counting", st)
	}
	var done sql.NullString
	e.must(e.db.QueryRow(`SELECT owner_done_at FROM watchman_items WHERE kind = 'stall'`).Scan(&done))
	if !done.Valid {
		t.Fatal("the marked-done item was replaced")
	}
}

// HEAD moving on a parked row resets it on the next tick, with no new stop.
func TestStall_HeadMovedOnParkedRowResets(t *testing.T) {
	e := newStallEnv(t)
	at := e.parkAfterThreePings(stallT0)
	e.setHead("beef00")
	e.check(at.Add(StallAfter))
	st := e.row()
	if st.ParkedAt != nil || st.Head != "beef00" {
		t.Fatalf("row = %+v, want reset by the HEAD move", st)
	}
	if st.Pings != 1 {
		t.Fatalf("pings = %d, want the same stop pinged once after the reset", st.Pings)
	}
}

// A submitted ping that starts a long turn: at the next stop a held offer
// never stuck-parks (the last counted ping was submitted), and in any case
// not before 9 minutes of this stop.
func TestStall_LongTurnThenHeldOfferNoEarlyPark(t *testing.T) {
	e := newStallEnv(t)
	e.stop(stallT0)
	ping := stallT0.Add(StallAfter)
	e.check(ping)
	e.state("working", ping.Add(time.Second))
	for m := 1; m < 15; m++ {
		e.check(ping.Add(time.Duration(m) * time.Minute))
	}
	stop := ping.Add(15 * time.Minute)
	e.stop(stop)
	e.port.set(askanswer.DeliverHeld, nil)
	for m := 3; m <= 20; m++ {
		e.check(stop.Add(time.Duration(m) * time.Minute))
		if st := e.row(); st.ParkedAt != nil {
			t.Fatalf("parked %d min into this stop", m)
		}
	}
	if st := e.row(); st.Pings != 1 {
		t.Fatalf("pings = %d", st.Pings)
	}
}

// Take back between the decision and the park: the park's own transaction
// re-reads the arming and writes nothing.
func TestStall_TakeBackBeforeParkNoItem(t *testing.T) {
	e := newStallEnv(t)
	at := stallT0
	for i := 1; i <= StallMaxPings; i++ {
		at = e.pingCycle(at.Add(time.Second))
	}
	e.onHead = func() {
		_, err := e.db.DeleteWatchmanArming("session", e.session)
		e.must(err)
	}
	e.pingCycle(at.Add(time.Second))
	if items := e.stallItems(); len(items) != 0 {
		t.Fatalf("stall items = %d after Take back", len(items))
	}
	if st := e.row(); st.ParkedAt != nil {
		t.Fatalf("row = %+v, parked after Take back", st)
	}
}

// The owner clears the typed line and the agent stops again: the next ping
// is submitted and counting goes on as usual.
func TestStall_TypedThenSubmittedCountsNormally(t *testing.T) {
	e := newStallEnv(t)
	e.port.set(askanswer.DeliverTyped, nil)
	e.stop(stallT0)
	typed := stallT0.Add(StallAfter)
	e.check(typed)
	e.port.set("", nil)
	stop := typed.Add(time.Minute)
	e.stop(stop)
	if n := e.check(stop.Add(StallAfter)); n != 2 {
		t.Fatalf("offers = %d, want 2", n)
	}
	if st := e.row(); st.Pings != 2 || st.ParkedAt != nil {
		t.Fatalf("row = %+v, want 2 pings, not parked", st)
	}
}

// Take back while a ping would have been held: nothing is ever delivered
// after it — no held queue, and the next ticks see the session unarmed.
func TestStall_TakeBackWhileHeldNoDelivery(t *testing.T) {
	e := newStallEnv(t)
	e.port.set(askanswer.DeliverHeld, nil)
	e.stop(stallT0)
	e.check(stallT0.Add(StallAfter))
	_, err := e.db.DeleteWatchmanArming("session", e.session)
	e.must(err)
	e.port.set("", nil)
	e.answerer.DeliverHeld(context.Background())
	for i := 1; i <= 5; i++ {
		e.check(stallT0.Add(StallAfter + time.Duration(i)*time.Minute))
	}
	if n := len(e.port.delivered()); n != 1 {
		t.Fatalf("offers = %d after Take back, want only the held one before it", n)
	}
}

// Ticks the host holds, around submitted pings, never push the count past
// three: three submitted pings, then the park, and nothing submitted after.
func TestStall_HeldTicksNeverExceedThreePings(t *testing.T) {
	e := newStallEnv(t)
	at := stallT0
	submitted := 0
	for cycle := 0; cycle < 6; cycle++ {
		e.stop(at)
		e.port.set(askanswer.DeliverHeld, nil)
		for i := 0; i < 3; i++ {
			e.check(at.Add(StallAfter + time.Duration(i)*time.Minute))
		}
		e.port.set("", nil)
		before := len(e.port.delivered())
		at = at.Add(StallAfter + 3*time.Minute)
		submitted += e.check(at) - before
		if st := e.row(); st != nil && st.Pings > StallMaxPings {
			t.Fatalf("cycle %d: pings = %d", cycle, st.Pings)
		}
		at = at.Add(time.Second)
	}
	if submitted != StallMaxPings {
		t.Fatalf("submitted pings = %d, want %d", submitted, StallMaxPings)
	}
	if st := e.row(); st == nil || st.Pings != StallMaxPings || st.ParkedAt == nil {
		t.Fatalf("row = %+v, want parked at 3 pings", st)
	}
	if items := e.stallItems(); len(items) != 1 {
		t.Fatalf("stall items = %d", len(items))
	}
}

// PROJ-11: a parent resting while a sub-session runs waits on it, not on
// the owner — no ping; once the child ends, the ping comes 3 minutes after
// it was last seen running. The sub-session itself has a ping of its own
// (TestStall_SubSessionThroughParentPinged).
func TestStall_ParentOfLiveSubSessionNotPinged(t *testing.T) {
	e := newStallEnv(t)
	res, err := e.db.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, parent_session_id)
		VALUES (?, 'claude', 'Sub', '/tmp/acme', 'uuid-child', ?)`, e.wb, e.session)
	e.must(err)
	child, _ := res.LastInsertId()
	e.port.mu.Lock()
	e.port.live[child] = true
	e.port.mu.Unlock()
	e.stop(stallT0)
	for _, after := range []time.Duration{StallAfter, 30 * time.Minute} {
		if n := e.check(stallT0.Add(after)); n != 0 {
			t.Fatalf("pinged %v after the stop while a sub-session runs", after)
		}
	}
	e.port.mu.Lock()
	delete(e.port.live, child)
	e.port.mu.Unlock()
	// The first tick that sees no live child is when the stop counts from.
	firstFree := stallT0.Add(31 * time.Minute)
	for _, at := range []time.Time{firstFree, firstFree.Add(time.Minute), firstFree.Add(StallAfter - time.Second)} {
		if n := e.check(at); n != 0 {
			t.Fatalf("pinged %v after the first child-free tick", at.Sub(firstFree))
		}
	}
	if n := e.check(firstFree.Add(StallAfter)); n != 1 {
		t.Fatalf("pings = %d, want 1 three minutes after the first child-free tick", n)
	}
}

// Watchman manager D16 and D34: a helper session its parent started without a
// target is seen by the stall watch at once, through its parent; the daemon's
// twin pass then binds it to the parent's target, and it stays seen.
func TestChildOfArmed_IsCovered(t *testing.T) {
	e := newStallEnv(t)
	e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: e.target, ArmedAt: stallT0.Add(-2 * time.Hour), ArmedBy: "cli"}))
	res, err := e.db.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, parent_session_id, agent_state, agent_state_at)
		VALUES (?, 'claude', 'Sub', '/tmp/acme', 'uuid-child', ?, 'waiting', ?)`, e.wb, e.session, db.AgentStateStamp(stallT0))
	e.must(err)
	child, _ := res.LastInsertId()
	e.port.mu.Lock()
	e.port.live[child] = true
	e.port.mu.Unlock()
	if n := e.check(stallT0.Add(StallAfter)); n != 1 {
		t.Fatalf("pings = %d before the pass, want 1: covered through its parent", n)
	}

	for range 2 { // the pass is repeatable
		_, err = e.db.BindArmedChildren(context.Background())
		e.must(err)
	}
	ticket, err := e.db.SessionTicket(child)
	e.must(err)
	if ticket != e.target {
		t.Fatalf("child's target = %d, want the parent's %d", ticket, e.target)
	}
	// It answered the first ping and stopped again.
	stopped := stallT0.Add(StallAfter + time.Second)
	_, err = e.db.Exec(`UPDATE terminal_sessions SET agent_state_at = ? WHERE id = ?`, db.AgentStateStamp(stopped), child)
	e.must(err)
	if n := e.check(stopped.Add(StallAfter)); n != 2 {
		t.Fatalf("pings = %d, want 2 to the stopped child", n)
	}
	st, err := e.db.WatchmanStall(child)
	e.must(err)
	if st == nil || st.Pings != 2 {
		t.Fatalf("child's stall row = %+v, want two pings", st)
	}
}

// The stall watch's memory of a session goes once it is no longer handed
// over.
func TestStall_MemoForgottenWhenTakenBack(t *testing.T) {
	e := newStallEnv(t)
	e.stop(stallT0)
	e.check(stallT0.Add(time.Minute))
	if _, ok := e.twin.stalls[e.session]; !ok {
		t.Fatal("no memo for the armed session")
	}
	_, err := e.db.DeleteWatchmanArming("session", e.session)
	e.must(err)
	e.check(stallT0.Add(2 * time.Minute))
	if _, ok := e.twin.stalls[e.session]; ok {
		t.Fatal("the memo outlived Take back")
	}
}

// A delivery that fails (no session, the host cannot type) is not counted
// and is tried again on the next tick.
func TestStall_DeliveryFailedNotCounted(t *testing.T) {
	for _, c := range []struct {
		name    string
		outcome string
		err     error
	}{
		{"no session", "", errors.New("session-host: no such session")},
		{"cannot type", askanswer.DeliverNoPasteMode, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newStallEnv(t)
			e.port.set(c.outcome, c.err)
			e.stop(stallT0)
			if n := e.check(stallT0.Add(StallAfter)); n != 1 {
				t.Fatalf("tries = %d, want 1", n)
			}
			if st := e.row(); st != nil && st.Pings != 0 {
				t.Fatalf("a failed delivery counted: %+v", st)
			}
			e.port.set("", nil)
			if n := e.check(stallT0.Add(StallAfter + time.Minute)); n != 2 {
				t.Fatalf("tries = %d, want a retry on the next tick", n)
			}
			if st := e.row(); st == nil || st.Pings != 1 {
				t.Fatalf("row = %+v, want 1 ping", st)
			}
		})
	}
}

func TestStall_StateReadErrorNoPing(t *testing.T) {
	t.Run("host", func(t *testing.T) {
		e := newStallEnv(t)
		e.stop(stallT0)
		e.port.mu.Lock()
		e.port.liveErr = errors.New("session-host unreachable")
		e.port.mu.Unlock()
		if n := e.check(stallT0.Add(StallAfter)); n != 0 {
			t.Fatal("pinged with the host unread")
		}
	})
	t.Run("state", func(t *testing.T) {
		e := newStallEnv(t)
		e.stop(stallT0)
		// The state read fails (a column it reads is gone); the arming read
		// does not use it.
		_, err := e.db.Exec(`ALTER TABLE terminal_sessions RENAME COLUMN agent_background_shells TO agent_background_shells_x`)
		e.must(err)
		if n := e.check(stallT0.Add(StallAfter)); n != 0 {
			t.Fatal("pinged with the state unread")
		}
		_, err = e.db.Exec(`ALTER TABLE terminal_sessions RENAME COLUMN agent_background_shells_x TO agent_background_shells`)
		e.must(err)
		if n := e.check(stallT0.Add(StallAfter + time.Minute)); n != 1 {
			t.Fatal("not pinged once the state reads again")
		}
	})
}

// The count lives in the database: a restarted daemon (a new Twin) goes on
// from it and parks after the third ping in all.
func TestStall_RestartKeepsCount(t *testing.T) {
	e := newStallEnv(t)
	at := e.pingCycle(stallT0)
	at = e.pingCycle(at.Add(time.Second))
	e.twin = e.newTwin()
	at = e.pingCycle(at.Add(time.Second))
	if n := len(e.port.delivered()); n != 3 {
		t.Fatalf("pings = %d, want 3", n)
	}
	e.twin = e.newTwin()
	e.pingCycle(at.Add(time.Second))
	if n := len(e.port.delivered()); n != 3 {
		t.Fatal("a 4th ping after the restart")
	}
	if st := e.row(); st.Pings != StallMaxPings || st.ParkedAt == nil {
		t.Fatalf("row = %+v, want parked", st)
	}
}

// Take back between the 3-minute check and the delivery: nothing goes
// (WATCHMAN-04: the arming is read again right before the ping).
func TestStall_DisarmBeforeDeliveryNoPing(t *testing.T) {
	e := newStallEnv(t)
	e.stop(stallT0)
	e.onHead = func() {
		_, err := e.db.DeleteWatchmanArming("session", e.session)
		e.must(err)
	}
	if n := e.check(stallT0.Add(StallAfter)); n != 0 {
		t.Fatal("pinged after Take back")
	}
	if st := e.row(); st != nil && st.Pings != 0 {
		t.Fatalf("row = %+v", st)
	}
}

// The stall watch stays off without a live-run reader.
func TestStall_NoLiveReaderIsOff(t *testing.T) {
	e := newStallEnv(t)
	e.twin = NewTwin(TwinDeps{DB: e.db, Answerer: e.answerer, Clock: e.clock})
	e.stop(stallT0)
	if n := e.check(stallT0.Add(time.Hour)); n != 0 {
		t.Fatal("pinged without a live-run reader")
	}
}

func TestGitHead_ReadsThroughRun(t *testing.T) {
	var gotDir string
	var gotArgs []string
	head := GitHead(func(_ context.Context, dir, name string, args ...string) ([]byte, error) {
		gotDir, gotArgs = dir, append([]string{name}, args...)
		return []byte("abc123\n"), nil
	})
	h, err := head(context.Background(), "/tmp/acme")
	if err != nil || h != "abc123" {
		t.Fatalf("head = %q, %v", h, err)
	}
	if gotDir != "/tmp/acme" || len(gotArgs) != 3 || gotArgs[0] != "git" || gotArgs[1] != "rev-parse" || gotArgs[2] != "HEAD" {
		t.Fatalf("ran %v in %q", gotArgs, gotDir)
	}
	failing := GitHead(func(context.Context, string, string, ...string) ([]byte, error) { return nil, errors.New("not a repo") })
	if _, err := failing(context.Background(), "/tmp/acme"); err == nil {
		t.Fatal("a failed read returned no error")
	}
}

// Handed over long stopped, the first offers held (an owner draft): with no
// counted ping there is no stuck park, however long — offers just retry. A
// typed ping then starts the stuck clock: parked StallStuckAfter after it.
func TestStall_NoStuckParkWithoutTypedPing(t *testing.T) {
	e := newStallEnv(t)
	e.stop(stallT0)
	e.port.set(askanswer.DeliverHeld, nil)
	armedAt := stallT0.Add(20 * time.Minute)
	for m := 0; m <= 15; m++ {
		e.check(armedAt.Add(time.Duration(m) * time.Minute))
	}
	if st := e.row(); st != nil {
		t.Fatalf("row = %+v after held offers only", st)
	}
	if n := len(e.stallItems()); n != 0 {
		t.Fatalf("stall items = %d with no ping ever counted", n)
	}
	e.port.set(askanswer.DeliverTyped, nil)
	typed := armedAt.Add(16 * time.Minute)
	e.check(typed)
	if st := e.row(); st == nil || st.Pings != 1 || st.LastDelivery != askanswer.DeliveryTyped {
		t.Fatalf("row = %+v, want the typed ping counted", st)
	}
	e.port.set(askanswer.DeliverHeld, nil)
	e.check(typed.Add(StallStuckAfter - time.Minute))
	if st := e.row(); st.ParkedAt != nil {
		t.Fatal("parked before 9 minutes past the typed ping")
	}
	e.check(typed.Add(StallStuckAfter))
	if st := e.row(); st.ParkedAt == nil {
		t.Fatal("not parked 9 minutes past the typed ping")
	}
	if items := e.stallItems(); len(items) != 1 || items[0].ParkReason != StallStuckReason {
		t.Fatalf("stall items = %+v", items)
	}
}

// Mark done, then a ping on the same tick (HEAD not read in step 1 while
// parked): the stored HEAD is kept, so the next commit is progress.
func TestStall_PingAfterResetKeepsHead(t *testing.T) {
	e := newStallEnv(t)
	at := e.parkAfterThreePings(stallT0)
	_, err := e.db.Exec(`UPDATE watchman_items SET owner_done_at = ? WHERE kind = 'stall'`, at.Format(time.RFC3339))
	e.must(err)
	e.check(at.Add(time.Minute))
	if st := e.row(); st.Pings != 1 || st.Head != "c0ffee" {
		t.Fatalf("row = %+v, want pinged with HEAD kept", st)
	}
	e.setHead("beef00")
	moved := at.Add(2 * time.Minute)
	e.check(moved)
	// Progress resets the count and the same stop is pinged once more.
	if st := e.row(); st.Pings != 1 || st.LastPingAt == nil || !st.LastPingAt.Equal(moved) || st.Head != "beef00" {
		t.Fatalf("row = %+v, want the commit seen as progress", st)
	}
	if n := len(e.port.delivered()); n != StallMaxPings+2 {
		t.Fatalf("pings = %d, want %d", n, StallMaxPings+2)
	}
}

// A 3-ping park reset by progress (no Mark done), then a typed ping left
// stuck: the open item stays one and takes the stuck reason.
func TestStall_ReparkUpdatesReason(t *testing.T) {
	e := newStallEnv(t)
	at := e.parkAfterThreePings(stallT0)
	e.setHead("beef00")
	e.port.set(askanswer.DeliverTyped, nil)
	typed := at.Add(StallAfter)
	e.check(typed)
	if st := e.row(); st.ParkedAt != nil || st.Pings != 1 || st.LastDelivery != askanswer.DeliveryTyped {
		t.Fatalf("row = %+v, want reset and a typed ping", st)
	}
	e.port.set(askanswer.DeliverHeld, nil)
	e.check(typed.Add(StallStuckAfter))
	if st := e.row(); st.ParkedAt == nil {
		t.Fatalf("row = %+v, want parked as stuck", st)
	}
	if items := e.stallItems(); len(items) != 1 || items[0].ParkReason != StallStuckReason {
		t.Fatalf("stall items = %+v, want one with the stuck reason", items)
	}
}

// A ping whose count cannot be written is not counted: the next tick offers
// it again and counts it then.
func TestStall_RowWriteFailedNotCounted(t *testing.T) {
	e := newStallEnv(t)
	_, err := e.db.Exec(`CREATE TRIGGER stall_write_fails BEFORE INSERT ON watchman_stalls BEGIN SELECT RAISE(ABORT, 'disk full'); END`)
	e.must(err)
	e.stop(stallT0)
	if n := e.check(stallT0.Add(StallAfter)); n != 1 {
		t.Fatalf("offers = %d, want 1", n)
	}
	if st := e.row(); st != nil {
		t.Fatalf("row = %+v after a failed write", st)
	}
	_, err = e.db.Exec(`DROP TRIGGER stall_write_fails`)
	e.must(err)
	if n := e.check(stallT0.Add(StallAfter + time.Minute)); n != 2 {
		t.Fatalf("offers = %d, want a retry", n)
	}
	if st := e.row(); st == nil || st.Pings != 1 {
		t.Fatalf("row = %+v, want 1 ping", st)
	}
}

// A ping delivered whose count cannot be written ends the tick: no stuck
// park on the older typed ping the row still holds, though it is 9 min old.
func TestStall_DeliveredNotSavedNoStuckPark(t *testing.T) {
	e := newStallEnv(t)
	e.port.set(askanswer.DeliverTyped, nil)
	e.stop(stallT0)
	typed := stallT0.Add(StallAfter)
	e.check(typed)
	if st := e.row(); st == nil || st.LastDelivery != askanswer.DeliveryTyped {
		t.Fatalf("row = %+v, want the typed ping counted", st)
	}
	// The owner clears the line, the agent stops again; the count's write
	// fails (a park, which keeps the count, would still be written).
	e.port.set("", nil)
	stop := typed.Add(time.Minute)
	e.stop(stop)
	_, err := e.db.Exec(`CREATE TRIGGER stall_write_fails BEFORE UPDATE ON watchman_stalls
		WHEN NEW.pings <> OLD.pings BEGIN SELECT RAISE(ABORT, 'disk full'); END`)
	e.must(err)
	at := typed.Add(StallStuckAfter + time.Minute)
	if n := e.check(at); n != 2 {
		t.Fatalf("offers = %d, want the ping delivered", n)
	}
	if st := e.row(); st.ParkedAt != nil || st.Pings != 1 {
		t.Fatalf("row = %+v, want no park the tick a ping got through", st)
	}
	if n := len(e.stallItems()); n != 0 {
		t.Fatalf("stall items = %d", n)
	}
}

// HEAD unreadable in step 1, readable again on the fallback read before the
// offer: a new commit there is progress — the count resets before the ping.
func TestStall_RecoveredHeadIsProgress(t *testing.T) {
	e := newStallEnv(t)
	at := e.pingCycle(stallT0)
	at = e.pingCycle(at.Add(time.Second))
	if st := e.row(); st.Pings != 2 {
		t.Fatalf("row = %+v, want 2 pings", st)
	}
	stop := at.Add(time.Second)
	e.stop(stop)
	// The hook runs after a read: the first read fails, the next sees a commit.
	e.mu.Lock()
	e.head, e.headErr = "", errors.New("git: index.lock")
	e.mu.Unlock()
	reads := 0
	e.onHead = func() {
		reads++
		e.mu.Lock()
		defer e.mu.Unlock()
		e.head, e.headErr = "beef00", nil
	}
	e.check(stop.Add(StallAfter))
	if reads != 2 {
		t.Fatalf("HEAD reads = %d, want the fallback read", reads)
	}
	if st := e.row(); st.Pings != 1 || st.Head != "beef00" || st.ParkedAt != nil {
		t.Fatalf("row = %+v, want reset by the recovered HEAD and pinged once", st)
	}
}

// I1: an agent whose finish waits on Watchman's own code review (a queued
// or deciding review_code item) is not stopped for the stall watch: no
// ping, no park, no count — however long the review takes. Once the item
// is done, a stop is pinged as usual.
func TestStall_WaitingOnWatchmanReviewNotPinged(t *testing.T) {
	e := newStallEnv(t)
	res, err := e.db.Exec(`INSERT INTO watchman_items (workbench_id, session_id, target_id, kind, ref_kind, ref_id, state, created_at)
		VALUES (?, ?, ?, 'review_code', 'round', 41, 'queued', ?)`, e.wb, e.session, e.target, stallT0.Format(time.RFC3339Nano))
	e.must(err)
	item, _ := res.LastInsertId()
	at := stallT0
	for i := 0; i < 2*StallMaxPings; i++ {
		at = e.pingCycle(at.Add(time.Minute))
		if i == StallMaxPings {
			_, err = e.db.Exec(`UPDATE watchman_items SET state = 'deciding' WHERE id = ?`, item)
			e.must(err)
		}
	}
	if n := e.check(at.Add(StallStuckAfter + time.Hour)); n != 0 {
		t.Fatalf("pinged %d times while Watchman reviews", n)
	}
	if e.row() != nil || len(e.stallItems()) != 0 {
		t.Fatal("a stall row or item while Watchman reviews")
	}
	_, err = e.db.Exec(`UPDATE watchman_items SET state = 'done', outcome = 'approved' WHERE id = ?`, item)
	e.must(err)
	if n := len(e.port.delivered()); n != 0 {
		t.Fatal("pinged before the review was done")
	}
	e.pingCycle(at.Add(time.Minute))
	if n := len(e.port.delivered()); n != 1 {
		t.Fatalf("pings after the review = %d, want 1", n)
	}
}

// heldHandover writes the state a refused finish leaves behind: the
// handover ask (the twin already answered it as a question when asked, so
// it is delivered) and its handover item held for the finish (spec
// 2026-12-08 §3, session 374).
func (e *stallEnv) heldHandover(at time.Time) {
	e.t.Helper()
	var ask int64
	e.must(e.db.WithTx(func(tx *sql.Tx) error {
		var err error
		ask, _, err = e.db.InsertOwnerAsk(tx, db.OwnerAsk{WorkbenchID: e.wb, SessionID: sql.NullInt64{Int64: e.session, Valid: true},
			Kind: asks.KindQuestion, Title: "Left: the CSV import",
			Payload: `{"questions":[{"id":"a","question":"Continue with the CSV import?"}]}`})
		return err
	}))
	stamp := at.Format(time.RFC3339Nano)
	_, err := e.db.Exec(`UPDATE owner_asks SET status = 'delivered', answer = '{"note":"ok"}' WHERE id = ?`, ask)
	e.must(err)
	_, err = e.db.Exec(`INSERT INTO watchman_items (workbench_id, session_id, target_id, kind, ref_kind, ref_id, state, outcome, created_at)
		VALUES (?, ?, ?, 'ask', 'ask', ?, 'done', 'answered', ?)`, e.wb, e.session, e.target, ask, stamp)
	e.must(err)
	_, err = e.db.Exec(`INSERT INTO watchman_items (workbench_id, session_id, target_id, kind, ref_kind, ref_id, state, error, created_at)
		VALUES (?, ?, ?, 'handover', 'ask', ?, 'queued', ?, ?)`, e.wb, e.session, e.target, ask, db.WatchmanHandoverHeld, stamp)
	e.must(err)
}

// finishReview queues the session's finish review (review_code) in state.
func (e *stallEnv) finishReview(state string, at time.Time) int64 {
	e.t.Helper()
	res, err := e.db.Exec(`INSERT INTO watchman_items (workbench_id, session_id, target_id, kind, ref_kind, ref_id, state, created_at)
		VALUES (?, ?, ?, 'review_code', 'session', ?, ?, ?)`, e.wb, e.session, e.target, e.session, state, at.Format(time.RFC3339Nano))
	e.must(err)
	id, _ := res.LastInsertId()
	return id
}

// A handover held for the session's finish keeps the session off the watch
// only through the finish review it waits for: while that review is queued
// or deciding nothing is pinged or counted (a ping already counted is
// kept); once it is done, a stopped session is pinged (spec 2026-12-08 §3).
func TestStall_HeldHandoverWaitsOnlyOnItsReview(t *testing.T) {
	e := newStallEnv(t)
	e.heldHandover(stallT0)
	at := e.pingCycle(stallT0)
	if n := len(e.port.delivered()); n != 1 {
		t.Fatalf("pings with the handover held and no review = %d, want 1", n)
	}
	review := e.finishReview("queued", at)
	for i := 0; i < 2*StallMaxPings; i++ {
		at = e.pingCycle(at.Add(time.Minute))
		if i == StallMaxPings {
			_, err := e.db.Exec(`UPDATE watchman_items SET state = 'deciding' WHERE id = ?`, review)
			e.must(err)
		}
	}
	if n := len(e.port.delivered()); n != 1 {
		t.Fatalf("pings while the finish review is pending = %d, want 1", n)
	}
	if st := e.row(); st == nil || st.Pings != 1 || st.ParkedAt != nil {
		t.Fatalf("row = %+v, want the count kept at 1, not parked", st)
	}
	_, err := e.db.Exec(`UPDATE watchman_items SET state = 'done', outcome = 'parked', park_reason = 'x' WHERE id = ?`, review)
	e.must(err)
	e.pingCycle(at.Add(time.Minute))
	if lines := e.port.delivered(); len(lines) != 2 || lines[1] != StallPing {
		t.Fatalf("lines after the review parked = %q, want a second ping", lines)
	}
}

// The deadlock of session 374 (spec 2026-12-08 §3): a handover held for the
// finish, its ask delivered with the twin's answer, the finish review
// parked, the session stopped. The stall watch pings it StallAfter later;
// with the review still queued or deciding it does not.
func TestStall_Session374DeadlockPinged(t *testing.T) {
	for _, c := range []struct {
		review string
		pings  int
	}{{"done", 1}, {"queued", 0}, {"deciding", 0}} {
		t.Run(c.review, func(t *testing.T) {
			e := newStallEnv(t)
			e.heldHandover(stallT0)
			review := e.finishReview(c.review, stallT0)
			if c.review == "done" {
				_, err := e.db.Exec(`UPDATE watchman_items SET outcome = 'parked', park_reason = 'x' WHERE id = ?`, review)
				e.must(err)
			}
			e.stop(stallT0)
			e.check(stallT0.Add(StallAfter))
			lines := e.port.delivered()
			if len(lines) != c.pings || (c.pings == 1 && lines[0] != StallPing) {
				t.Fatalf("lines = %q, want %d ping(s)", lines, c.pings)
			}
		})
	}
}

// I1: a question queued while the workbench learns whose ask the owner
// then answered is stale: it no longer keeps the session off the watch.
func TestStall_AnsweredQueuedAskDoesNotBlockTheWatch(t *testing.T) {
	e := newStallEnv(t)
	var ask int64
	e.must(e.db.WithTx(func(tx *sql.Tx) error {
		var err error
		ask, _, err = e.db.InsertOwnerAsk(tx, db.OwnerAsk{WorkbenchID: e.wb, SessionID: sql.NullInt64{Int64: e.session, Valid: true},
			Kind: asks.KindQuestion, Title: "Flag?",
			Payload: `{"questions":[{"id":"a","question":"Flag?","options":[{"label":"Yes"},{"label":"No"}]}]}`})
		return err
	}))
	_, err := e.db.Exec(`INSERT INTO watchman_items (workbench_id, session_id, target_id, kind, ref_kind, ref_id, state, not_before, created_at)
		VALUES (?, ?, ?, 'ask', 'ask', ?, 'queued', ?, ?)`, e.wb, e.session, e.target, ask,
		stallT0.Add(24*time.Hour).Format(time.RFC3339Nano), stallT0.Format(time.RFC3339Nano))
	e.must(err)
	at := e.pingCycle(stallT0)
	if n := len(e.port.delivered()); n != 0 {
		t.Fatalf("pinged %d times with the question open", n)
	}
	_, err = e.db.Exec(`UPDATE owner_asks SET status = 'answered', answer = '{}' WHERE id = ?`, ask)
	e.must(err)
	e.pingCycle(at.Add(time.Minute))
	if n := len(e.port.delivered()); n != 1 {
		t.Fatalf("pings after the owner answered = %d, want 1 (the queued item is stale)", n)
	}
}

// openHeldHandover writes the session-374 shape of spec
// 2026-12-08-watchman-held-handover §1: the handover ask still open (the
// agent missed the park line, so finish_session never passed again) and its
// handover item held for the finish. It returns the ask.
func (e *stallEnv) openHeldHandover(at time.Time) int64 {
	e.t.Helper()
	ask := e.openQuestion("Left: the CSV import")
	_, err := e.db.Exec(`INSERT INTO watchman_items (workbench_id, session_id, target_id, kind, ref_kind, ref_id, state, error, created_at)
		VALUES (?, ?, ?, 'handover', 'ask', ?, 'queued', ?, ?)`, e.wb, e.session, e.target, ask, db.WatchmanHandoverHeld, at.Format(time.RFC3339Nano))
	e.must(err)
	return ask
}

// openQuestion files an open question ask of the session.
func (e *stallEnv) openQuestion(title string) int64 {
	e.t.Helper()
	var ask int64
	e.must(e.db.WithTx(func(tx *sql.Tx) error {
		var err error
		ask, _, err = e.db.InsertOwnerAsk(tx, db.OwnerAsk{WorkbenchID: e.wb, SessionID: sql.NullInt64{Int64: e.session, Valid: true},
			Kind: asks.KindQuestion, Title: title,
			Payload: `{"questions":[{"id":"a","question":"` + title + `?"}]}`})
		return err
	}))
	return ask
}

// The session-374 shape (spec 2026-12-08-watchman-held-handover §1): a
// handover held for the finish with its ask open, the finish review parked,
// the agent stopped. The held handover's open ask is not the owner's wait
// for the stall watch: the session is pinged StallAfter later — once for
// that stop — and the ping counted. Beside an unrelated open owner question
// it waits for the owner (no ping); with the finish review still queued or
// deciding it waits on Watchman (no ping).
func TestStall_HeldHandoverOpenAskPinged(t *testing.T) {
	for _, c := range []struct {
		name    string
		review  string
		another bool
		pings   int
	}{
		{"review parked", "done", false, 1},
		{"unrelated owner question", "done", true, 0},
		{"review queued", "queued", false, 0},
		{"review deciding", "deciding", false, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newStallEnv(t)
			e.openHeldHandover(stallT0)
			review := e.finishReview(c.review, stallT0)
			if c.review == "done" {
				_, err := e.db.Exec(`UPDATE watchman_items SET outcome = 'parked', park_reason = 'x' WHERE id = ?`, review)
				e.must(err)
			}
			if c.another {
				e.openQuestion("Which export format")
			}
			e.stop(stallT0)
			e.check(stallT0.Add(StallAfter))
			e.check(stallT0.Add(StallAfter + time.Minute))
			e.check(stallT0.Add(StallStuckAfter))
			lines := e.port.delivered()
			if len(lines) != c.pings || (c.pings == 1 && lines[0] != StallPing) {
				t.Fatalf("lines = %q, want %d ping(s)", lines, c.pings)
			}
			st := e.row()
			switch {
			case c.pings == 1 && (st == nil || st.Pings != 1 || st.ParkedAt != nil):
				t.Fatalf("row = %+v, want one counted ping, not parked", st)
			case c.pings == 0 && st != nil && (st.Pings != 0 || st.ParkedAt != nil):
				t.Fatalf("row = %+v, want no ping counted, not parked", st)
			}
			if len(e.stallItems()) != 0 {
				t.Fatal("a stall item")
			}
		})
	}
}

// The held handover's asks cannot be read (spec 2026-12-08-watchman-held-handover
// §1 failure modes): the tick behaves as before the change — the open ask
// reads as the owner's wait, so no ping and no count — and the failure is
// logged once per failing streak. Once the read works again, the session is
// pinged.
func TestStall_HeldHandoverReadErrorFallsBack(t *testing.T) {
	e := newStallEnv(t)
	e.openHeldHandover(stallT0)
	review := e.finishReview("done", stallT0)
	_, err := e.db.Exec(`UPDATE watchman_items SET outcome = 'parked', park_reason = 'x' WHERE id = ?`, review)
	e.must(err)
	e.stop(stallT0)
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	// The read fails (a column only it reads before Resolve is gone).
	_, err = e.db.Exec(`ALTER TABLE watchman_items RENAME COLUMN error TO error_x`)
	e.must(err)
	for i := range 3 {
		if n := e.check(stallT0.Add(StallAfter + time.Duration(i)*time.Minute)); n != 0 {
			t.Fatalf("tick %d: pinged with the held handover unread", i)
		}
	}
	if st := e.row(); st != nil && (st.Pings != 0 || st.ParkedAt != nil) {
		t.Fatalf("row = %+v, want no ping counted, not parked", st)
	}
	if n := strings.Count(logged.String(), "reading the held handover asks"); n != 1 {
		t.Fatalf("the failing read logged %d times, want once per streak:\n%s", n, logged.String())
	}
	_, err = e.db.Exec(`ALTER TABLE watchman_items RENAME COLUMN error_x TO error`)
	e.must(err)
	if n := e.check(stallT0.Add(StallAfter + 5*time.Minute)); n != 1 {
		t.Fatalf("pings once the read works = %d, want 1", n)
	}
	// A new failing streak is logged again.
	_, err = e.db.Exec(`ALTER TABLE watchman_items RENAME COLUMN error TO error_x`)
	e.must(err)
	e.check(stallT0.Add(StallAfter + 6*time.Minute))
	if n := strings.Count(logged.String(), "reading the held handover asks"); n != 2 {
		t.Fatalf("a new failing streak logged %d times in all, want 2", n)
	}
	_, err = e.db.Exec(`ALTER TABLE watchman_items RENAME COLUMN error_x TO error`)
	e.must(err)
}

// heldAsksOut subtracts only from a row whose open counts are the ones its own
// read saw; a row read before an ask came or went is left as it was, so a real
// owner ask is never hidden behind a stale held count.
func TestStall_HeldAsksOutRefusesAStaleRow(t *testing.T) {
	e := newStallEnv(t)
	e.openHeldHandover(stallT0)
	e.openQuestion("Which export format")
	ctx := context.Background()

	row := sessionstate.Row{OpenAsks: 2, OpenQuestionAsks: 2}
	require.NoError(t, e.twin.heldAsksOut(ctx, e.session, &row))
	require.Equal(t, [2]int{1, 1}, [2]int{row.OpenAsks, row.OpenQuestionAsks}, "the held ask is taken out")

	for _, stale := range []sessionstate.Row{
		{OpenAsks: 1, OpenQuestionAsks: 1}, // read before the second question
		{OpenAsks: 3, OpenQuestionAsks: 3}, // read before an ask was answered
		{OpenAsks: 2, OpenQuestionAsks: 1}, // kinds differ
	} {
		got := stale
		require.Error(t, e.twin.heldAsksOut(ctx, e.session, &got), "%+v", stale)
		require.Equal(t, stale, got, "a stale row is left as it was")
	}

	empty := sessionstate.Row{}
	require.NoError(t, e.twin.heldAsksOut(ctx, e.session, &empty), "no open ask: nothing read")

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	row = sessionstate.Row{OpenAsks: 2, OpenQuestionAsks: 2}
	require.Error(t, e.twin.heldAsksOut(cancelled, e.session, &row), "a read past its deadline fails")
	require.Equal(t, 2, row.OpenAsks)
}
