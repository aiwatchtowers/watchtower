package actions_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"sync"
	"testing"

	"watchtower/internal/db"
	"watchtower/internal/hub/actions"
	"watchtower/internal/hub/actions/handlers"
	"watchtower/internal/hub/wire"
)

// earlyPort is a session port whose early starts finish only once release is
// closed. A start that is not early is an error: its finish would hold the
// pass.
type earlyPort struct {
	handlers.SessionPort
	release  chan struct{}
	finishes sync.WaitGroup

	mu       sync.Mutex
	starts   int64
	finished int
}

func (p *earlyPort) Start(_ context.Context, r handlers.StartRequest) (handlers.StartResult, error) {
	p.mu.Lock()
	p.starts++
	id := p.starts
	p.mu.Unlock()
	if r.Early == nil {
		return handlers.StartResult{}, errors.New("test: not an early start")
	}
	if err := r.Early.Started(id); err != nil {
		return handlers.StartResult{}, err
	}
	p.finishes.Go(func() {
		<-p.release
		r.Early.Finished(id, nil)
		p.mu.Lock()
		defer p.mu.Unlock()
		p.finished++
	})
	return handlers.StartResult{SessionID: id, State: "starting"}, nil
}

func (p *earlyPort) counts() (starts, finished int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return int(p.starts), p.finished
}

// earlyHub is a hub with the real handlers over an earlyPort, and a phone
// that may start sessions.
type earlyHub struct {
	*actions.OutsideWorld
	t    *testing.T
	port *earlyPort
	wb   int64
	end  func()
}

func newEarlyHub(t *testing.T) *earlyHub {
	t.Helper()
	d := db.OpenTestDB(t)
	wb, err := d.CreateWorkbench("acme", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := &earlyHub{OutsideWorld: actions.NewOutsideWorld(t), t: t, wb: wb, port: &earlyPort{release: make(chan struct{})}}
	if err := h.Store.WithTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE devices SET typing_allowed = 1, start_sessions_allowed = 1, start_sessions_granted = 1`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	set := handlers.Register(h.Dispatcher, handlers.Deps{DB: d, Store: h.Store, Sessions: h.port})
	set.StartRunning()
	h.end = sync.OnceFunc(func() {
		close(h.port.release)
		h.port.finishes.Wait()
	})
	t.Cleanup(func() {
		h.end()
		set.StopRunning()
	})
	return h
}

// startSession sends an early start without a target.
func (h *earlyHub) startSession(brief string) uint64 {
	h.t.Helper()
	a := h.Phone.NewAction("session_start")
	for name, v := range map[string]any{"workbench_id": h.wb, "mode": "new", "plan_first": false,
		"bring_forward": false, "brief": brief, "early": true} {
		raw, err := json.Marshal(v)
		if err != nil {
			h.t.Fatal(err)
		}
		a.Params[name] = raw
	}
	return h.Send(a)
}

// wantStarted checks the phone's echo of the start seq: applied, with the
// session.
func (h *earlyHub) wantStarted(seq uint64, session int) {
	h.t.Helper()
	e, ok := h.Phone.Echoes[seq]
	if !ok || e.Status != wire.StatusApplied || string(e.Result["session_id"]) != strconv.Itoa(session) ||
		string(e.Result["stage"]) != `"starting"` {
		h.t.Fatalf("echo of start %d = %+v (there: %v), want applied with session %d", seq, e, ok, session)
	}
}

func (h *earlyHub) wantCounts(starts, finished int) {
	h.t.Helper()
	if s, f := h.port.counts(); s != starts || f != finished {
		h.t.Fatalf("%d starts, %d finished, want %d and %d", s, f, starts, finished)
	}
}

// The queue goes on at the start's answer: its sample is taken and the phone's
// next action is applied in the same pass, with the start still unfinished.
func TestAnEarlyStartDoesNotHoldTheNextAction(t *testing.T) {
	h := newEarlyHub(t)
	start := h.startSession("Fix the login")
	next := h.Send(h.Phone.NewAction("test_noop"))

	h.Pass()

	h.wantCounts(1, 0)
	if got := h.Applied(); !slices.Equal(got, []string{"session_start", "test_noop"}) {
		t.Fatalf("read_applied samples of %v, want the start's and the next action's", got)
	}
	h.Settle()
	h.wantStarted(start, 1)
	if e := h.Phone.Echoes[next]; e.Status != wire.StatusApplied {
		t.Fatalf("echo of the next action %+v", e)
	}
	h.end()
	h.wantCounts(1, 1)
}

// The same action again (a lost echo, the outbox's retry), while the start
// runs and after it: the ledger answers the stored echo.
func TestARepeatedEarlyStartStartsNothing(t *testing.T) {
	h := newEarlyHub(t)
	start := h.startSession("Fix the login")
	h.Settle()
	h.wantStarted(start, 1)

	repeat := func() {
		t.Helper()
		delete(h.Phone.Echoes, start)
		if err := h.Phone.WriteCopy(start); err != nil {
			t.Fatal(err)
		}
		if r := h.Pass(); r.Repeats != 1 {
			t.Fatalf("pass %+v, want one repeat", r)
		}
		h.Settle()
		h.wantStarted(start, 1)
	}
	repeat()
	h.wantCounts(1, 0)
	h.end()
	repeat()
	h.wantCounts(1, 1)
}

// Two starts without a target are two sessions: neither waits for the other.
func TestTwoUntargetedEarlyStartsBothAnswer(t *testing.T) {
	h := newEarlyHub(t)
	first, second := h.startSession("Fix the login"), h.startSession("Add a dark mode")

	h.Settle()

	h.wantStarted(first, 1)
	h.wantStarted(second, 2)
	h.wantCounts(2, 0)
	h.end()
	h.wantCounts(2, 2)
}
