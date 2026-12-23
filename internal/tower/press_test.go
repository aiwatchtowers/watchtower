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

// Two deliveries of one press pass the press lookup before either writes:
// the UNIQUE (host, press_id) index decides, and the press applies once.
// The guarded deliveries meet right before their Write (they have no
// begin); the non-idempotent ones before their begin transaction, which
// the loser never gets past.
func TestPressID_ConcurrentDeliveriesApplyOnce(t *testing.T) {
	for _, tc := range []struct {
		name, command string
		once          bool
	}{{"guarded", "test.replicated", false}, {"once", "test.rep_once", true}} {
		t.Run(tc.name, func(t *testing.T) {
			f, _ := holderFixture(t)
			if tc.once {
				f.tower.beforeBegin = barrier(t, 2)
			} else {
				f.beforeWrite = barrier(t, 2)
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
			if tc.once && (oks != 1 || unknowns != 1) {
				t.Fatalf("answers %+v, want one ok and one unknown", resps)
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
