package handlers

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"sync"
	"sync/atomic"
	"time"

	"watchtower/internal/hub/actions"
	"watchtower/internal/hub/secure"
	"watchtower/internal/hub/state"
	"watchtower/internal/hub/wire"
)

// restartedRunningMessage is the late echo of an action whose work was still
// running past its deadline when the hub's process stopped.
const restartedRunningMessage = "Your tower restarted while applying this — check it there"

// runKey is a running action: its record name under the phone's link (a
// re-link restarts the record names, as the ledger's keys know).
type runKey struct {
	record string
	link   int64 // the link's linked_at, ms
}

func keyOf(r actions.Request) runKey { return runKey{r.RecordName, r.LinkedAt.UnixMilli()} }

type lateOutcome struct {
	r actions.Request
	o actions.Outcome
}

// Running is the actions of this process still running past their handler's
// deadline (#2572), shared by every hub the process starts (the
// supervisor's), so a hub stopped and started again in the same process
// hands the work over instead of answering it outcome_unknown. Late echoes
// are written only while a hub is attached (StartRunning after its write
// gate, StopRunning before its processor stops); work ending while none is
// kept in memory for the next StartRunning.
type Running struct {
	mu   sync.Mutex
	st   *state.Store
	echo func(context.Context, actions.Request, actions.Outcome) error
	// clock is the attached hub's (the retries' backoff).
	clock func() time.Time
	// writing counts the late echoes being written; idle (when not nil) is
	// closed when it drops to 0: StopRunning waits on it, bounded, and
	// nothing else ever waits for a write, so a hung one blocks no start.
	writing int
	idle    chan struct{}
	// retries is the backoff of a late echo that failed while a hub stayed
	// attached (kept in done, retried by RetryDone once due).
	retries map[runKey]echoRetry
	// gen counts the attaches: a write that failed through a hub detached
	// since is tried again through the one attached now.
	gen uint64
	// live is the actions not yet decided in this process: from the
	// deadline until their late echo was written or kept in done. A
	// StartRunning leaves them alone.
	live map[runKey]bool
	done map[runKey]lateOutcome
	// wg tracks the work run past its deadline and the late echoes.
	wg sync.WaitGroup
	// takeBacks is here and not in Handlers: a hand-over past its deadline
	// outlives the hub that accepted it.
	takeBacks takeBacks
	// early is the attached hub for the early starts (early_starts.go; nil =
	// none), a hub without late echoes included.
	early *earlyHub
	// owed is the early starts that ended with no hub attached, or whose
	// marker could not be deleted, by session: the next StartRunning deletes
	// the marker, publishes the row and brings the session forward (nil = not).
	owed map[int64]*earlyForward
	// afterWork (tests) runs when work past its deadline ended, before its
	// late echo.
	afterWork func()
}

// NewRunning is an empty set with no hub attached.
func NewRunning() *Running {
	return &Running{live: map[runKey]bool{}, done: map[runKey]lateOutcome{}, retries: map[runKey]echoRetry{},
		owed: map[int64]*earlyForward{}}
}

// endWriteLocked ends one write (s.mu held).
func (s *Running) endWriteLocked() {
	s.writing--
	if s.writing == 0 && s.idle != nil {
		close(s.idle)
		s.idle = nil
	}
}

// drainedLocked is closed once no late echo is being written (s.mu held).
func (s *Running) drainedLocked() <-chan struct{} {
	if s.writing == 0 {
		c := make(chan struct{})
		close(c)
		return c
	}
	if s.idle == nil {
		s.idle = make(chan struct{})
	}
	return s.idle
}

// Wait waits for the work and late echoes under way (tests).
func (s *Running) Wait() { s.wg.Wait() }

// Attached reports whether a hub writes the late echoes now.
func (s *Running) Attached() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.echo != nil
}

// stopRunningWait bounds StopRunning's wait for the late echoes being
// written (up to actions.LateEchoWriteTimeout each), the held phone lines'
// and the running actions' under one deadline: the supervisor's loop waits
// for a hub's stop. A running action's write still under way keeps it live,
// so the next hub leaves it alone, and if it fails it is tried again
// through that hub.
const stopRunningWait = 2 * time.Second

// withLateOutcome is withTimeout for an action whose retry would do the work
// twice (a session start, a board change, an automation run; #2572): once
// the deadline passes first, the phone is answered held, the work runs on,
// and its own outcome — the started session's id, or why it failed — is
// echoed late into the same record. The action is kept in running_actions
// from the deadline until that echo is written, so a hub whose process
// stops meanwhile echoes it outcome_unknown at its next start. With no
// late-echo writer, or when the row cannot be stored, the deadline answers
// outcome_unknown with msg as withTimeout does.
func (h *Handlers) withLateOutcome(ctx context.Context, r actions.Request, name, msg string,
	work func(context.Context) actions.Outcome) actions.Outcome {
	return h.withLateSession(ctx, r, name, msg, new(atomic.Int64), work)
}

// withLateSession is withLateOutcome for work that may store its new session's
// id in the row before it ends (earlyStarted). It sets session before that
// transaction, so a row stored after it carries the id too.
func (h *Handlers) withLateSession(ctx context.Context, r actions.Request, name, msg string, session *atomic.Int64,
	work func(context.Context) actions.Outcome) actions.Outcome {
	s := h.d.Running
	s.wg.Add(1) // before the work starts, so Wait never misses it
	o, later := h.await(ctx, name, work)
	if later == nil {
		s.wg.Done()
		return o
	}
	if h.d.LateEcho == nil {
		s.wg.Done()
		return failed(reasonOutcomeUnknown, msg)
	}
	if err := h.saveRunningSession(r, session.Load); err != nil {
		s.wg.Done()
		log.Printf("hub handlers: a %s past its deadline was not kept: %v", name, err)
		return failed(reasonOutcomeUnknown, msg)
	}
	s.mu.Lock()
	s.live[keyOf(r)] = true
	s.mu.Unlock()
	go func() {
		defer s.wg.Done()
		o := <-later
		if s.afterWork != nil {
			s.afterWork()
		}
		s.lateEcho(r, o)
	}()
	return actions.Outcome{Status: wire.StatusHeld}
}

// withSession puts the started session's id (0: none yet) into o's result.
func withSession(o actions.Outcome, sessionID int64) actions.Outcome {
	if sessionID == 0 {
		return o
	}
	result := map[string]any{"session_id": sessionID}
	for k, v := range o.Result {
		if k != "session_id" {
			result[k] = v
		}
	}
	o.Result = result
	return o
}

// withStartedSession is withLateOutcome for work that starts a session and
// then goes on (watchman_start, #3675): the phone gets the session as soon as
// it runs, not when the work ends. launched stores the id and lets the handler
// answer held {"session_id"}. The id goes, in one transaction, into the row
// and into the action's begun ledger record, so a process that stops later
// leaves it for the next one's outcome_unknown: before held is committed the
// next pass answers from the ledger and the row is dropped, after it the row
// is echoed late. Work calls it once, right after the launch. A launch past
// the deadline finds its row there already and writes its id into it.
//
// Every outcome after launched carries the session's id: a failed one with an
// id means the session was started. Without a late-echo writer, or when the
// row cannot be stored, the work goes on with no early answer, and a deadline
// that passes then answers outcome_unknown with the id.
func (h *Handlers) withStartedSession(ctx context.Context, r actions.Request,
	work func(ctx context.Context, launched func(sessionID int64)) actions.Outcome) actions.Outcome {
	s, name := h.d.Running, r.Action.Kind
	var (
		mu      sync.Mutex // guards the three below, and serializes the row's writes
		session int64
		kept    bool // the row is stored: the answer is held, the outcome a late echo
		over    bool // answered outcome_unknown: nothing echoes the outcome
	)
	ready := make(chan struct{}) // closed when launched kept the row
	launched := func(id int64) {
		mu.Lock()
		defer mu.Unlock()
		session = id
		switch {
		case over || h.d.LateEcho == nil:
		case kept:
			if err := h.runningSession(r, id); err != nil {
				log.Printf("hub handlers: a running %s's session was not kept: %v", name, err)
			}
		default:
			if err := h.keepRunning(r, id); err != nil {
				log.Printf("hub handlers: a started %s was not kept: %v", name, err)
				return
			}
			kept = true
			close(ready)
		}
	}
	s.wg.Add(1) // before the work starts, so Wait never misses it
	done := h.run(ctx, name, func(ctx context.Context) actions.Outcome { return work(ctx, launched) })
	t := time.NewTimer(h.d.Timeout)
	defer t.Stop()
	var o actions.Outcome
	ended := false
	select {
	case o = <-done:
		ended = true
	case <-ready:
	case <-t.C:
	case <-ctx.Done():
	}

	mu.Lock()
	defer mu.Unlock()
	if ended && !kept {
		s.wg.Done()
		return withSession(o, session)
	}
	if !kept {
		// The deadline: before the launch, or after one whose row could not
		// be stored (not tried again).
		err := errors.New("its row was refused at the launch")
		if session == 0 && h.d.LateEcho != nil {
			err = h.keepRunning(r, 0)
		}
		if err != nil {
			over = true
			s.wg.Done()
			log.Printf("hub handlers: a %s past its deadline was not kept: %v", name, err)
			return withSession(failed(reasonOutcomeUnknown, startTimeoutMessage), session)
		}
		kept = true
	}
	go func() {
		defer s.wg.Done()
		if !ended {
			o = <-done
		}
		mu.Lock()
		o := withSession(o, session)
		mu.Unlock()
		if s.afterWork != nil {
			s.afterWork()
		}
		s.lateEcho(r, o)
	}()
	return withSession(actions.Outcome{Status: wire.StatusHeld}, session)
}

// keepRunning stores r as running, with its session's id when it is known,
// and marks it live first: a hub started meanwhile must not take the row for
// a dead process's.
func (h *Handlers) keepRunning(r actions.Request, sessionID int64) error {
	s, k := h.d.Running, keyOf(r)
	s.mu.Lock()
	s.live[k] = true
	s.mu.Unlock()
	err := h.saveRunningSession(r, func() int64 { return sessionID })
	if err != nil {
		s.mu.Lock()
		delete(s.live, k)
		s.mu.Unlock()
	}
	return err
}

// runningSession writes the session's id into r's row, through the sidecar of
// the hub attached last: the one that accepted r may be closed by now.
func (h *Handlers) runningSession(r actions.Request, sessionID int64) error {
	s := h.d.Running
	s.mu.Lock()
	st := s.st
	s.mu.Unlock()
	if st == nil {
		st = h.d.Store
	}
	return st.WithTx(context.Background(), func(tx *sql.Tx) error { return keepSessionID(tx, r, sessionID) })
}

// keepSessionID leaves the session's id in both places a restart answers r
// from: its running_actions row (no row: nothing) and its begun ledger record.
func keepSessionID(tx *sql.Tx, r actions.Request, sessionID int64) error {
	_, err := tx.Exec(`UPDATE running_actions SET session_id = ? WHERE record_name = ? AND linked_at = ?`,
		sessionID, r.RecordName, r.LinkedAt.UnixMilli())
	if err != nil {
		return err
	}
	return keepInterruptedSession(tx, r, sessionID)
}

// lateEcho writes a running action's late outcome through the attached hub
// and forgets its row. A late echo the processor refuses as undecided (the
// apply that answered held never committed, the phone was re-linked or
// removed, or another echo already replaced held) has nothing to replace
// and forgets it too. With no hub attached, or when the write fails
// otherwise (and no other hub was attached since), the outcome waits in
// memory (the row stays, so a process stop answers it outcome_unknown):
// for the next StartRunning, or — when the hub stays attached — for a
// RetryDone after its backoff (1 s doubling to 5 min). The action stays live until one of these is
// decided: whether it is live, kept or being written is changed under one
// lock, so a StartRunning never takes it for a dead process's. Never called
// inside a dispatch (the processor's lock is not re-entrant).
func (s *Running) lateEcho(r actions.Request, o actions.Outcome) {
	k := keyOf(r)
	for {
		s.mu.Lock()
		echo, st, gen := s.echo, s.st, s.gen
		if echo == nil {
			delete(s.live, k)
			s.done[k] = lateOutcome{r, o}
			s.mu.Unlock()
			return
		}
		s.live[k] = true
		s.writing++
		s.mu.Unlock()
		err := echo(context.Background(), r, o)
		if err == nil || errors.Is(err, actions.ErrNotDecided) {
			if err := forgetRunning(st, k); err != nil {
				log.Printf("hub handlers: a running action was not forgotten: %v", err)
			}
			s.mu.Lock()
			delete(s.live, k)
			delete(s.retries, k)
			s.endWriteLocked()
			s.mu.Unlock()
			return
		}
		log.Printf("hub handlers: a running action's late echo was not written: %v", err)
		s.mu.Lock()
		s.endWriteLocked()
		if s.echo != nil && s.gen != gen {
			s.mu.Unlock()
			continue // another hub was attached meanwhile: through it
		}
		delete(s.live, k)
		s.done[k] = lateOutcome{r, o}
		if s.echo != nil {
			// Still attached: tried again by RetryDone once due.
			rt := s.retries[k]
			rt.fails++
			rt.next = s.clock().Add(retryWait(rt.fails))
			s.retries[k] = rt
		}
		s.mu.Unlock()
		return
	}
}

// StartRunning attaches this hub as the writer of late echoes (the held
// phone lines' owed ones included); the runtime
// calls it once the hub may write (after its write gate is set), before its
// passes run. Every kept row is then settled, in the background (each
// write may take up to actions.LateEchoWriteTimeout; a paused hub queues it
// and writes nothing): work still live in this
// process goes on (its echo comes when it ends), work that ended while no
// hub was attached is echoed with its own outcome, and the rest — work of a
// process that stopped — is echoed outcome_unknown (with the session it had
// started, when the row names one), never run again. Rows
// that cannot be read leave the kept outcomes for the next start.
func (h *Handlers) StartRunning() {
	// The held phone lines' owed late echoes start here too (#2573).
	h.startEchoes()
	// The early starts' markers need only the sidecar and the port, so they
	// are settled whatever the returns below say.
	h.d.Running.attachEarly(h)
	if h.d.Store == nil || h.d.LateEcho == nil {
		return
	}
	s := h.d.Running
	reqs, err := runningActions(h.d.Store)
	s.mu.Lock()
	s.st, s.echo, s.clock = h.d.Store, h.d.LateEcho, h.d.Clock
	s.gen++
	if err != nil {
		s.mu.Unlock()
		log.Printf("hub handlers: running actions not read at start: %v", err)
		return
	}
	var todo []lateOutcome
	for _, kept := range reqs {
		r := kept.r
		k := keyOf(r)
		if s.live[k] {
			continue
		}
		late, ok := s.done[k]
		if ok {
			delete(s.done, k)
		} else {
			late = lateOutcome{r, withSession(failed(reasonOutcomeUnknown, restartedRunningMessage), kept.session)}
		}
		s.live[k] = true // ours to decide now
		todo = append(todo, late)
	}
	s.mu.Unlock()
	for _, late := range todo {
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.lateEcho(late.r, late.o)
		}()
	}
}

// RetryDone writes again, through the attached hub, every late echo that
// failed while it stayed attached and whose backoff ended (DeliverHeld's
// passes call it). Kept outcomes of work that ended with no hub attached
// wait for StartRunning, which settles them.
func (s *Running) RetryDone() {
	s.mu.Lock()
	if s.echo == nil {
		s.mu.Unlock()
		return
	}
	now := s.clock()
	var todo []lateOutcome
	for k, late := range s.done {
		if rt, ok := s.retries[k]; !ok || now.Before(rt.next) {
			continue
		}
		delete(s.done, k)
		s.live[k] = true // ours to decide now
		todo = append(todo, late)
	}
	s.mu.Unlock()
	for _, late := range todo {
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.lateEcho(late.r, late.o)
		}()
	}
}

// StopRunning detaches this hub's late-echo writers (the held phone lines'
// and the running actions') and waits, at most stopRunningWait in all, for
// the writes through them already under way; the runtime calls it before
// its processor stops. Work ending later waits for the next StartRunning. A
// write past the bound blocks nothing: it ends on its own (its own bound,
// actions.LateEchoWriteTimeout), and the next hub starts meanwhile. The marker
// pass of the early starts is cancelled and not waited for.
func (h *Handlers) StopRunning() {
	lines := h.stopEchoes()
	s := h.d.Running
	s.mu.Lock()
	s.echo = nil
	s.detachEarlyLocked()
	running := s.drainedLocked()
	s.mu.Unlock()
	t := time.NewTimer(stopRunningWait)
	defer t.Stop()
	for lines != nil || running != nil {
		select {
		case <-lines:
			lines = nil
		case <-running:
			running = nil
		case <-t.C:
			log.Printf("hub handlers: a late echo still being written at the hub's stop: left to the next hub")
			return
		}
	}
}

// saveRunning keeps r as running past its deadline: its identity only.
func (h *Handlers) saveRunning(r actions.Request) error {
	return h.saveRunningSession(r, func() int64 { return 0 })
}

// saveRunningSession is saveRunning with the id of the session r started
// (0: none known). session is asked under the write lock: an id stored by a
// transaction before this one is seen, a later one finds the row.
func (h *Handlers) saveRunningSession(r actions.Request, session func() int64) error {
	if h.d.Store == nil {
		return errors.New("no sidecar")
	}
	a := r.Action
	var seq any
	if a.ActionSeq != nil {
		if *a.ActionSeq > math.MaxInt64 {
			return errors.New("action seq out of range")
		}
		seq = int64(*a.ActionSeq)
	}
	created := float64(a.CreatedAt.UnixMilli()) / 1000
	return h.d.Store.WithTx(context.Background(), func(tx *sql.Tx) error {
		sessionID := session()
		_, err := tx.Exec(`INSERT INTO running_actions
			(record_name, linked_at, device_id, action_id, kind, entity_id, action_seq, created_at, session_id)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, NULLIF(?, 0))`,
			r.RecordName, r.LinkedAt.UnixMilli(), r.Device.String(), a.ID, a.Kind, a.EntityID, seq, created, sessionID)
		if err != nil || sessionID == 0 {
			return err
		}
		return keepInterruptedSession(tx, r, sessionID)
	})
}

// keepInterruptedSession leaves the session's id in the ledger too: until
// held is committed, the ledger and not the row answers a restart.
func keepInterruptedSession(tx *sql.Tx, r actions.Request, sessionID int64) error {
	return actions.KeepInterrupted(tx, r, map[string]any{"session_id": sessionID})
}

func forgetRunning(st *state.Store, k runKey) error {
	return st.WithTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`DELETE FROM running_actions WHERE record_name = ? AND linked_at = ?`, k.record, k.link)
		return err
	})
}

// runningAction is a kept row: its request and the session it started (0:
// none known).
type runningAction struct {
	r       actions.Request
	session int64
}

// runningActions reads every kept running action as the request its late
// echo answers: the stored identity, with empty params (the phone decodes
// params as an object), and the session it started. A row whose device id
// does not parse is dropped.
func runningActions(st *state.Store) ([]runningAction, error) {
	type row struct {
		record, device, id, kind string
		link                     int64
		entity                   sql.NullString
		seq                      sql.NullInt64
		created                  float64
		session                  sql.NullInt64
	}
	var rows []row
	err := st.ReadTx(context.Background(), func(tx *sql.Tx) error {
		rs, err := tx.Query(`SELECT record_name, linked_at, device_id, action_id, kind, entity_id, action_seq, created_at, session_id
			FROM running_actions ORDER BY rowid`)
		if err != nil {
			return err
		}
		defer rs.Close()
		for rs.Next() {
			var r row
			if err := rs.Scan(&r.record, &r.link, &r.device, &r.id, &r.kind, &r.entity, &r.seq, &r.created, &r.session); err != nil {
				return err
			}
			rows = append(rows, r)
		}
		return rs.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("reading running actions: %w", err)
	}
	out := make([]runningAction, 0, len(rows))
	for _, r := range rows {
		device, err := secure.ParseID(r.device)
		if err != nil {
			log.Printf("hub handlers: a running action's device does not parse: dropped")
			if err := forgetRunning(st, runKey{r.record, r.link}); err != nil {
				return nil, fmt.Errorf("dropping a running action: %w", err)
			}
			continue
		}
		a := wire.ActionRequest{
			ID: r.id, Kind: r.kind, Params: map[string]json.RawMessage{},
			CreatedAt: wire.Time{Time: time.UnixMilli(int64(math.Round(r.created * 1000))).UTC()},
		}
		if r.entity.Valid {
			a.EntityID = &r.entity.String
		}
		if r.seq.Valid && r.seq.Int64 >= 0 {
			seq := uint64(r.seq.Int64)
			a.ActionSeq = &seq
		}
		out = append(out, runningAction{
			r:       actions.Request{Device: device, RecordName: r.record, LinkedAt: time.UnixMilli(r.link), Action: a},
			session: r.session.Int64,
		})
	}
	return out, nil
}
