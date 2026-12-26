package tower

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/tower/api"
)

// The press id tests (spec 2026-12-22 shared press key §3.2): a hub press
// is deduped by the phone's press id across request ids and hosts.

// pressKey is the key pressFrom's call of command records.
func pressKey(command, pressID string) db.PressKey {
	return db.PressKey{PressID: pressID, Command: command, Target: "x", Verb: "done"}
}

// presses returns every owner_presses row of pressID.
func (f *fixture) presses(pressID string) []db.PressRecord {
	f.t.Helper()
	recs, err := f.d.PressRecords(context.Background(), pressID)
	if err != nil {
		f.t.Fatal(err)
	}
	return recs
}

// ownPress returns this host's row of pressID; the test fails without one.
func (f *fixture) ownPress(pressID string) db.PressRecord {
	f.t.Helper()
	for _, r := range f.presses(pressID) {
		if r.Host == "" {
			return r
		}
	}
	f.t.Fatalf("no own row of press %q", pressID)
	return db.PressRecord{}
}

// seedPeerPress writes a row the journal applied from host-b.
func (f *fixture) seedPeerPress(k db.PressKey, state, result string, at time.Time) {
	f.t.Helper()
	if _, err := f.d.Exec(`INSERT INTO owner_presses
(host, origin_id, press_id, command, target, verb, state, result_json, request_id, at)
VALUES ('host-b', (SELECT COALESCE(MAX(origin_id), 0) + 1 FROM owner_presses WHERE host = 'host-b'), ?, ?, ?, ?, ?, ?, 'rb', ?)`,
		k.PressID, k.Command, k.Target, k.Verb, state, result, at.UTC().Format("2006-01-02T15:04:05.000Z")); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) runsOf(command string) int {
	f.runsMu.Lock()
	defer f.runsMu.Unlock()
	return f.runs[command]
}

func TestPressID_SecondDeliveryAnswersStored(t *testing.T) {
	f, _ := holderFixture(t)
	first := f.pressFrom("hub", "test.replicated", "r1", "p1", "a")
	wantStatus(t, first, api.StatusOK)
	if f.rows() != 1 {
		t.Fatalf("rows=%d after the first delivery", f.rows())
	}
	second := f.pressFrom("hub", "test.replicated", "r2", "p1", "a")
	wantStatus(t, second, api.StatusOK)
	if string(second.Result) != string(first.Result) || f.rows() != 1 || f.runsOf("test.guarded") != 1 {
		t.Fatalf("second %s (first %s), rows=%d runs=%d", second.Result, first.Result, f.rows(), f.runsOf("test.guarded"))
	}
	if r := f.ownPress("p1"); r.State != "done" || r.ResultJSON != string(first.Result) || r.RequestID != "r1" {
		t.Fatalf("own row = %+v", r)
	}
}

func TestPressID_BegunAnswersUnknown(t *testing.T) {
	f, _ := holderFixture(t)
	f.seed(func(tx *sql.Tx) error {
		return db.BeginPressTx(tx, pressKey("test.rep_once", "p1"), "r0", fixedNow)
	})
	wantStatus(t, f.pressFrom("hub", "test.rep_once", "r9", "p1", "a"), api.StatusUnknown)
	if f.rows() != 0 || f.runsOf("test.once") != 0 || f.ledger("r9") != nil {
		t.Fatalf("rows=%d runs=%d ledger=%+v", f.rows(), f.runsOf("test.once"), f.ledger("r9"))
	}
}

// barrier returns a hook that holds each of n callers until all n arrived.
func barrier(t *testing.T, n int) func() {
	var mu sync.Mutex
	arrived := 0
	release := make(chan struct{})
	return func() {
		mu.Lock()
		arrived++
		if arrived == n {
			close(release)
		}
		mu.Unlock()
		select {
		case <-release:
		case <-time.After(10 * time.Second):
			t.Error("barrier: the other delivery never arrived")
		}
	}
}

// Two concurrent deliveries of one press apply it once. The non-idempotent
// ones both pass the press lookup; the UNIQUE (host, press_id) index decides.
// The non-idempotent deliveries meet before their begin transaction,
// which the loser never gets past; the guarded ones run one at a time on
// this host (the press lock), so the second answers the first's record.
func TestPressID_ConcurrentDeliveriesApplyOnce(t *testing.T) {
	for _, tc := range []struct {
		name, command string
		once          bool
	}{{"guarded", "test.replicated", false}, {"once", "test.rep_once", true}} {
		t.Run(tc.name, func(t *testing.T) {
			f, _ := holderFixture(t)
			if tc.once {
				f.tower.beforeBegin = barrier(t, 2)
			}
			var resps [2]api.Response
			var wg sync.WaitGroup
			for i := range resps {
				wg.Go(func() { resps[i] = f.pressFrom("hub", tc.command, fmt.Sprintf("r%d", i+1), "p1", "a") })
			}
			wg.Wait()
			if f.rows() != 1 {
				t.Fatalf("rows=%d, want the press applied once (answers %+v)", f.rows(), resps)
			}
			own := f.ownPress("p1")
			if own.State != "done" {
				t.Fatalf("own row = %+v, want done", own)
			}
			var oks, unknowns int
			for _, r := range resps {
				switch r.Status {
				case api.StatusOK:
					oks++
					if string(r.Result) != own.ResultJSON {
						t.Fatalf("answered %s, recorded %s", r.Result, own.ResultJSON)
					}
				case api.StatusUnknown:
					unknowns++
				default:
					t.Fatalf("answer %+v", r)
				}
			}
			// The loser answers unknown if the winner is still acting at its
			// begin, or the winner's stored result if it has finished.
			if tc.once && (oks < 1 || oks+unknowns != 2) {
				t.Fatalf("answers %+v, want one ok and the other ok or unknown", resps)
			}
			if tc.once && (f.ledger("r1") == nil) == (f.ledger("r2") == nil) {
				t.Fatalf("ledger r1=%+v r2=%+v, want the loser to have left no row", f.ledger("r1"), f.ledger("r2"))
			}
			if !tc.once && oks != 2 {
				t.Fatalf("answers %+v, want two ok with one result", resps)
			}
		})
	}
}

func TestPressID_RefusalVoidsAndRetryRuns(t *testing.T) {
	f, _ := holderFixture(t)
	p := write("r1", "a")
	p.PressID, p.Target, p.Verb, p.Refuse = "p1", "x", "done", true
	wantRefusal(t, f.callFrom("hub", "test.rep_once", p), api.CodeChanged)
	if r := f.ownPress("p1"); r.State != "void" {
		t.Fatalf("own row after the refusal = %+v, want void", r)
	}
	wantStatus(t, f.pressFrom("hub", "test.rep_once", "r2", "p1", "a"), api.StatusOK)
	if r := f.ownPress("p1"); f.rows() != 1 || r.State != "done" || r.RequestID != "r2" {
		t.Fatalf("rows=%d own row=%+v", f.rows(), r)
	}
}

func TestPressID_NotHolderBeforeBeginWritesNoRecord(t *testing.T) {
	for _, cmd := range []string{"test.replicated", "test.rep_once"} {
		t.Run(cmd, func(t *testing.T) {
			f, held := holderFixture(t)
			*held = false
			wantRefusal(t, f.pressFrom("hub", cmd, "r1", "p1", "a"), api.CodeNotHolder)
			if recs := f.presses("p1"); len(recs) != 0 || f.ledger("r1") != nil || f.rows() != 0 {
				t.Fatalf("presses=%+v ledger=%+v rows=%d", recs, f.ledger("r1"), f.rows())
			}
		})
	}
}

func TestPressID_LeaseLostAtBeginWritesNothing(t *testing.T) {
	f, held := holderFixture(t)
	f.tower.beforeBegin = func() { *held = false }
	wantRefusal(t, f.pressFrom("hub", "test.rep_once", "r1", "p1", "a"), api.CodeNotHolder)
	if recs := f.presses("p1"); len(recs) != 0 || f.ledger("r1") != nil || f.runsOf("test.once") != 0 {
		t.Fatalf("presses=%+v ledger=%+v runs=%d", recs, f.ledger("r1"), f.runsOf("test.once"))
	}
}

// The begin fence covers unkeyed hub calls too (spec §3.2 step 5): a lease
// lost before the begin writes no begun row, and the same id runs later.
func TestUnkeyedLeaseLostAtBeginWritesNothing(t *testing.T) {
	f, held := holderFixture(t)
	f.tower.beforeBegin = func() { *held = false }
	wantRefusal(t, f.callFrom("hub", "test.rep_once", write("r1", "a")), api.CodeNotHolder)
	if f.ledger("r1") != nil || f.runsOf("test.once") != 0 {
		t.Fatalf("ledger=%+v runs=%d", f.ledger("r1"), f.runsOf("test.once"))
	}
	f.tower.beforeBegin = nil
	*held = true
	wantStatus(t, f.callFrom("hub", "test.rep_once", write("r1", "a")), api.StatusOK)
	if f.rows() != 1 {
		t.Fatalf("rows=%d after the lease came back", f.rows())
	}
}

func TestPressID_LeaseLostBeforeWriteVoids(t *testing.T) {
	f, held := holderFixture(t)
	f.beforeWrite = func() { *held = false }
	wantRefusal(t, f.pressFrom("hub", "test.rep_once", "r1", "p1", "a"), api.CodeNotHolder)
	if r := f.ownPress("p1"); r.State != "void" || f.ledger("r1") != nil || f.rows() != 0 {
		t.Fatalf("own row=%+v ledger=%+v rows=%d", r, f.ledger("r1"), f.rows())
	}
	f.beforeWrite = nil
	*held = true
	wantStatus(t, f.pressFrom("hub", "test.rep_once", "r2", "p1", "a"), api.StatusOK)
	if r := f.ownPress("p1"); f.rows() != 1 || r.State != "done" {
		t.Fatalf("rows=%d own row=%+v", f.rows(), r)
	}
}

func TestPressID_PeerDoneRowAnswersOnNonHolder(t *testing.T) {
	f, held := holderFixture(t)
	f.seedPeerPress(pressKey("test.replicated", "p1"), "done", `{"row_id":5,"note":"a"}`, fixedNow)
	*held = false
	r := f.pressFrom("hub", "test.replicated", "r1", "p1", "a")
	wantStatus(t, r, api.StatusOK)
	if string(r.Result) != `{"row_id":5,"note":"a"}` || f.rows() != 0 {
		t.Fatalf("result %s rows=%d", r.Result, f.rows())
	}
}

func TestPressID_PeerBegunRowAnswersUnknown(t *testing.T) {
	f, _ := holderFixture(t)
	f.seedPeerPress(pressKey("test.rep_once", "p1"), "begun", "", fixedNow)
	wantStatus(t, f.pressFrom("hub", "test.rep_once", "r1", "p1", "a"), api.StatusUnknown)
	if f.rows() != 0 || f.runsOf("test.once") != 0 {
		t.Fatalf("rows=%d runs=%d", f.rows(), f.runsOf("test.once"))
	}
}

func TestPressID_DoneWinsOverBegunAcrossHosts(t *testing.T) {
	f, _ := holderFixture(t)
	k := pressKey("test.rep_once", "p1")
	f.seed(func(tx *sql.Tx) error { return db.BeginPressTx(tx, k, "r0", fixedNow) })
	f.seedPeerPress(k, "done", `{"row_id":5,"note":"a"}`, fixedNow)
	r := f.pressFrom("hub", "test.rep_once", "r1", "p1", "a")
	wantStatus(t, r, api.StatusOK)
	if string(r.Result) != `{"row_id":5,"note":"a"}` || f.rows() != 0 {
		t.Fatalf("result %s rows=%d", r.Result, f.rows())
	}
}

func TestPressID_OtherTargetOrVerbRefusedUnsupported(t *testing.T) {
	f, _ := holderFixture(t)
	wantStatus(t, f.pressFrom("hub", "test.replicated", "r1", "p1", "a"), api.StatusOK)
	before := f.presses("p1")
	for _, tc := range []struct{ name, command, target, verb string }{
		{"target", "test.replicated", "y", "done"},
		{"verb", "test.replicated", "x", "dismiss"},
		{"command", "test.rep_once", "x", "done"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := write("r-"+tc.name, "b")
			p.PressID, p.Target, p.Verb = "p1", tc.target, tc.verb
			r := f.callFrom("hub", tc.command, p)
			wantRefusal(t, r, api.CodeUnsupported)
			if r.Refusal.Sentence != "The press id belongs to another action." {
				t.Fatalf("sentence = %q", r.Refusal.Sentence)
			}
			after := f.presses("p1")
			if f.rows() != 1 || len(after) != 1 || after[0] != before[0] || f.ledger("r-"+tc.name) != nil {
				t.Fatalf("rows=%d presses %+v (before %+v) ledger=%+v", f.rows(), after, before, f.ledger("r-"+tc.name))
			}
		})
	}
}

func TestPressID_LocalCallWritesNoRecord(t *testing.T) {
	f, held := holderFixture(t)
	c := f.tower.opts.Registry.cmds["test.rep_once"]
	c.Name = "test.rep_local"
	c.Spec.LocalFor = func(context.Context, *Ctx, json.RawMessage) (bool, error) { return true, nil }
	f.tower.opts.Registry.cmds["test.rep_local"] = c
	*held = false
	wantStatus(t, f.pressFrom("hub", "test.rep_local", "r1", "p1", "a"), api.StatusOK)
	if recs := f.presses("p1"); len(recs) != 0 || f.rows() != 1 {
		t.Fatalf("presses=%+v rows=%d", recs, f.rows())
	}
}

func TestPressID_SocketOriginIgnored(t *testing.T) {
	f, _ := holderFixture(t)
	for _, id := range []string{"r1", "r2"} {
		wantStatus(t, f.pressFrom("socket", "test.replicated", id, "p1", "a"), api.StatusOK)
	}
	if recs := f.presses("p1"); f.rows() != 2 || len(recs) != 0 {
		t.Fatalf("rows=%d presses=%+v", f.rows(), recs)
	}
}

func TestPressID_AbsentKeyUnchanged(t *testing.T) {
	f, _ := holderFixture(t)
	for _, id := range []string{"r1", "r2", "r1"} {
		p := write(id, "a")
		p.Target, p.Verb = "x", "done"
		wantStatus(t, f.callFrom("hub", "test.replicated", p), api.StatusOK)
	}
	var n int
	if err := f.d.QueryRow(`SELECT COUNT(*) FROM owner_presses`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if f.rows() != 2 || n != 0 {
		t.Fatalf("rows=%d press records=%d, want 2 and 0", f.rows(), n)
	}
}

// A peer's row of the press can land after the early lookup (the peer's
// journal applied during a hand-back, before this host's gate opened): the
// begin transaction reads the press again under the write lock, so the
// call begins and runs nothing and answers what the peer's row says.
func TestPressID_PeerRowAfterLookupSeenAtBegin(t *testing.T) {
	for _, tc := range []struct {
		state, result string
		want          api.Status
	}{{"done", `{"row_id":5,"note":"a"}`, api.StatusOK}, {"begun", "", api.StatusUnknown}} {
		t.Run(tc.state, func(t *testing.T) {
			f, _ := holderFixture(t)
			f.tower.beforeBegin = func() { f.seedPeerPress(pressKey("test.rep_once", "p1"), tc.state, tc.result, fixedNow) }
			r := f.pressFrom("hub", "test.rep_once", "r1", "p1", "a")
			wantStatus(t, r, tc.want)
			if tc.result != "" && string(r.Result) != tc.result {
				t.Fatalf("result %s, want the peer's %s", r.Result, tc.result)
			}
			if f.rows() != 0 || f.runsOf("test.once") != 0 || f.ledger("r1") != nil || len(f.presses("p1")) != 1 {
				t.Fatalf("rows=%d runs=%d ledger=%+v presses=%+v", f.rows(), f.runsOf("test.once"), f.ledger("r1"), f.presses("p1"))
			}
		})
	}
}

// The same for a guarded call: its Write reads the press again under the
// write lock, after the lease check, and writes nothing.
func TestPressID_PeerRowAfterLookupSeenAtWrite(t *testing.T) {
	for _, tc := range []struct {
		state, result string
		want          api.Status
	}{{"done", `{"row_id":5,"note":"a"}`, api.StatusOK}, {"begun", "", api.StatusUnknown}} {
		t.Run(tc.state, func(t *testing.T) {
			f, _ := holderFixture(t)
			f.beforeWrite = func() { f.seedPeerPress(pressKey("test.replicated", "p1"), tc.state, tc.result, fixedNow) }
			r := f.pressFrom("hub", "test.replicated", "r1", "p1", "a")
			wantStatus(t, r, tc.want)
			if tc.result != "" && string(r.Result) != tc.result {
				t.Fatalf("result %s, want the peer's %s", r.Result, tc.result)
			}
			if f.rows() != 0 || f.ledger("r1") != nil || len(f.presses("p1")) != 1 {
				t.Fatalf("rows=%d ledger=%+v presses=%+v", f.rows(), f.ledger("r1"), f.presses("p1"))
			}
		})
	}
}

// A guarded handler that writes on its own handle, never through Write,
// still records its press done with its result: a second delivery under
// another request id answers it and does not run the handler again.
func TestPressID_GuardedWithoutWriteRecordsPress(t *testing.T) {
	f, _ := holderFixture(t)
	first := f.pressFrom("hub", "test.rep_nowrite", "r1", "p1", "a")
	wantStatus(t, first, api.StatusOK)
	if r := f.ownPress("p1"); r.State != "done" || r.ResultJSON != string(first.Result) || r.RequestID != "r1" {
		t.Fatalf("own row = %+v", r)
	}
	second := f.pressFrom("hub", "test.rep_nowrite", "r2", "p1", "a")
	wantStatus(t, second, api.StatusOK)
	if string(second.Result) != string(first.Result) || f.rows() != 1 || f.runsOf("test.rep_nowrite") != 1 {
		t.Fatalf("second %s (first %s), rows=%d runs=%d", second.Result, first.Result, f.rows(), f.runsOf("test.rep_nowrite"))
	}
}

// A peer's done row that lands while such a handler runs: the handler's
// own write is already in (it is idempotent), the record answers the
// peer's result and adds no row of this host's.
func TestPressID_GuardedWithoutWritePeerDoneMeanwhile(t *testing.T) {
	f, _ := holderFixture(t)
	f.beforeWrite = func() {
		f.seedPeerPress(pressKey("test.rep_nowrite", "p1"), "done", `{"row_id":5,"note":"a"}`, fixedNow)
	}
	r := f.pressFrom("hub", "test.rep_nowrite", "r1", "p1", "a")
	wantStatus(t, r, api.StatusOK)
	if string(r.Result) != `{"row_id":5,"note":"a"}` || len(f.presses("p1")) != 1 {
		t.Fatalf("result %s presses=%+v", r.Result, f.presses("p1"))
	}
}

// A non-idempotent hub call holds the runner's settle window
// (Options.Call) from before its begin until its begun row is finished or
// voided, so a hand-back never ships the row unsettled; a guarded call
// with no press id and a socket call do not.
func TestPressID_OnceHoldsTheSettleWindow(t *testing.T) {
	var open, opened int
	var duringBegin, duringWrite int
	f, held := holderFixture(t)
	f.tower.opts.Call = func() func() {
		open++
		opened++
		return func() { open-- }
	}
	f.tower.beforeBegin = func() { duringBegin = open }
	f.beforeWrite = func() { duringWrite = open }

	wantStatus(t, f.pressFrom("hub", "test.rep_once", "r1", "p1", "a"), api.StatusOK)
	if duringBegin != 1 || duringWrite != 1 || open != 0 {
		t.Fatalf("open at begin %d, at write %d, after %d; want 1, 1, 0", duringBegin, duringWrite, open)
	}

	// The lease lost before the write: the void is in before the window closes.
	f.beforeWrite = func() { duringWrite = open; *held = false }
	wantStatus(t, f.pressFrom("hub", "test.rep_once", "r2", "p2", "a"), api.StatusRefused)
	if duringWrite != 1 || open != 0 || f.ownPress("p2").State != "void" {
		t.Fatalf("open at write %d, after %d, press %+v", duringWrite, open, f.ownPress("p2"))
	}
	*held = true
	f.beforeWrite = nil

	opened = 0
	wantStatus(t, f.callFrom("hub", "test.replicated", write("r3", "a")), api.StatusOK)
	wantStatus(t, f.pressFrom("socket", "test.rep_once", "r4", "p4", "a"), api.StatusOK)
	if opened != 0 {
		t.Fatalf("%d windows opened by an unkeyed guarded or a socket call, want none", opened)
	}
}

// A guarded hub call with a press id holds the settle window from before
// its handler until its press record commits: a handler that writes on its
// own handle (a reminder Snooze) commits its effect before the record, and
// a hand-back that released the lease in between would let the new holder
// apply the press again. A refused window refuses not_holder and runs
// nothing.
func TestPressID_GuardedPressHoldsTheSettleWindow(t *testing.T) {
	var open, opened, duringRun int
	var atClose string
	f, _ := holderFixture(t)
	f.tower.opts.Call = func() func() {
		open++
		opened++
		return func() {
			// The window closes only once the press record is committed.
			for _, r := range f.presses("p1") {
				if r.Host == "" {
					atClose = r.State
				}
			}
			open--
		}
	}
	f.beforeWrite = func() { duringRun = open }
	wantStatus(t, f.pressFrom("hub", "test.rep_nowrite", "r1", "p1", "a"), api.StatusOK)
	if opened != 1 || duringRun != 1 || open != 0 || atClose != "done" || f.ownPress("p1").State != "done" {
		t.Fatalf("opened %d, open in the handler %d, after %d, press at close %q, press %+v; want 1, 1, 0, done, done",
			opened, duringRun, open, atClose, f.ownPress("p1"))
	}

	f.tower.opts.Call = func() func() { return nil }
	r := f.pressFrom("hub", "test.rep_nowrite", "r2", "p2", "b")
	wantStatus(t, r, api.StatusRefused)
	if r.Refusal.Code != api.CodeNotHolder || f.runsOf("test.rep_nowrite") != 1 || f.ledger("r2") != nil ||
		len(f.presses("p2")) != 0 {
		t.Fatalf("refusal %+v runs=%d ledger=%+v presses=%+v", r.Refusal, f.runsOf("test.rep_nowrite"),
			f.ledger("r2"), f.presses("p2"))
	}
}

// Two deliveries of one press on a guarded handler that writes on its own
// handle: the second waits for the first's record (the press lock) and
// answers its result; the handler runs once. Without the lock the second
// passes the lookup while the first is still acting and runs again. The
// first stays in its handler until the second is seen queueing on the lock
// or entering the handler; the timeout only fails the test.
func TestPressID_ConcurrentGuardedWithoutWriteRunsOnce(t *testing.T) {
	f, _ := holderFixture(t)
	waiting := make(chan struct{})
	var once sync.Once
	f.tower.presses.onWait = func() { once.Do(func() { close(waiting) }) }
	var mu sync.Mutex
	entered := 0
	f.beforeWrite = func() {
		mu.Lock()
		entered++
		n := entered
		mu.Unlock()
		if n == 2 {
			once.Do(func() { close(waiting) })
			return
		}
		select {
		case <-waiting:
		case <-time.After(10 * time.Second):
			t.Error("the second delivery neither queued on the press lock nor entered the handler")
		}
	}
	var resps [2]api.Response
	var wg sync.WaitGroup
	for i := range resps {
		wg.Go(func() { resps[i] = f.pressFrom("hub", "test.rep_nowrite", fmt.Sprintf("r%d", i+1), "p1", "a") })
	}
	wg.Wait()
	wantStatus(t, resps[0], api.StatusOK)
	wantStatus(t, resps[1], api.StatusOK)
	if f.runsOf("test.rep_nowrite") != 1 || f.rows() != 1 || string(resps[0].Result) != string(resps[1].Result) {
		t.Fatalf("runs=%d rows=%d answers %s / %s", f.runsOf("test.rep_nowrite"), f.rows(), resps[0].Result, resps[1].Result)
	}
}

// A delivery queued on a held press lock leaves when its call is cancelled:
// it answers at once, runs nothing, writes nothing and drops its claim, so
// no retry resumes after the holder settles. The holder is not disturbed.
func TestPressID_QueuedDeliveryHonoursCancellation(t *testing.T) {
	f, _ := holderFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// Cancel once the second delivery is queued: the lock wait must end.
	f.tower.presses.onWait = cancel
	inHandler := make(chan struct{})
	release := make(chan struct{})
	f.beforeWrite = func() {
		close(inHandler)
		<-release
	}
	first := make(chan api.Response, 1)
	go func() { first <- f.pressFrom("hub", "test.rep_nowrite", "r1", "p1", "a") }()
	select {
	case <-inHandler:
	case <-time.After(10 * time.Second):
		close(release)
		t.Fatal("the first delivery never entered the handler")
	}

	p := write("r2", "a")
	p.PressID, p.Target, p.Verb = "p1", "x", "done"
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	second := make(chan api.Response, 1)
	go func() {
		second <- f.tower.Call(ctx, api.Request{V: api.EnvelopeVersion, ID: "c1", Command: "test.rep_nowrite", Params: raw}, Origin{Transport: "hub"})
	}()
	select {
	case r := <-second:
		wantStatus(t, r, api.StatusRefused)
	case <-time.After(10 * time.Second):
		close(release)
		t.Fatal("the cancelled delivery kept waiting on the press lock")
	}
	close(release)
	wantStatus(t, <-first, api.StatusOK)
	if f.runsOf("test.rep_nowrite") != 1 || f.rows() != 1 || f.ledger("r2") != nil {
		t.Fatalf("runs=%d rows=%d second's ledger=%+v", f.runsOf("test.rep_nowrite"), f.rows(), f.ledger("r2"))
	}
	f.tower.presses.mu.Lock()
	defer f.tower.presses.mu.Unlock()
	if n := len(f.tower.presses.held); n != 0 {
		t.Fatalf("%d press locks left held", n)
	}
}

// A configured settle window that refuses (the gate closed between the
// lease pre-check and the window) refuses not_holder and begins nothing,
// even if the gate is open again at the begin.
func TestPressID_RefusedSettleWindowWritesNothing(t *testing.T) {
	f, _ := holderFixture(t)
	f.tower.opts.Call = func() func() { return nil }
	r := f.pressFrom("hub", "test.rep_once", "r1", "p1", "a")
	wantStatus(t, r, api.StatusRefused)
	if r.Refusal.Code != api.CodeNotHolder {
		t.Fatalf("refusal %+v, want not_holder", r.Refusal)
	}
	if f.rows() != 0 || f.runsOf("test.once") != 0 || f.ledger("r1") != nil || len(f.presses("p1")) != 0 {
		t.Fatalf("rows=%d runs=%d ledger=%+v presses=%+v", f.rows(), f.runsOf("test.once"), f.ledger("r1"), f.presses("p1"))
	}
}
