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
// are written only while a hub is attached (Attach after its write gate,
// Detach before its processor stops); work ending while none is kept in
// memory for the next Attach.
type Running struct {
	// write is held shared by a late echo's write and taken exclusively by
	// Detach, which so waits for a write through the hub it detaches.
	write sync.RWMutex
	mu    sync.Mutex
	st    *state.Store
	echo  func(context.Context, actions.Request, actions.Outcome) error
	live  map[runKey]bool
	done  map[runKey]lateOutcome
	// wg tracks the work run past its deadline and the late echoes.
	wg sync.WaitGroup
}

// NewRunning is an empty set with no hub attached.
func NewRunning() *Running {
	return &Running{live: map[runKey]bool{}, done: map[runKey]lateOutcome{}}
}

// Wait waits for the work and late echoes under way (tests).
func (s *Running) Wait() { s.wg.Wait() }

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
	if err := h.saveRunning(r); err != nil {
		s.wg.Done()
		log.Printf("hub handlers: a %s past its deadline was not kept: %v", name, err)
		return failed(reasonOutcomeUnknown, msg)
	}
	k := keyOf(r)
	s.mu.Lock()
	s.live[k] = true
	s.mu.Unlock()
	go func() {
		defer s.wg.Done()
		o := <-later
		s.mu.Lock()
		delete(s.live, k)
		s.mu.Unlock()
		s.lateEcho(r, o)
	}()
	return actions.Outcome{Status: wire.StatusHeld}
}

// lateEcho writes a running action's late outcome through the attached hub
// and forgets its row. A late echo the processor refuses as undecided (the
// apply that answered held never committed, the phone was re-linked or
// removed, or another echo already replaced held) has nothing to replace
// and forgets it too. With no hub attached, or when the write fails
// otherwise, the outcome waits in memory for the next Attach (the row stays,
// so a process stop answers it outcome_unknown). It runs on a goroutine of
// its own, never inside a dispatch (the processor's lock is not re-entrant).
func (s *Running) lateEcho(r actions.Request, o actions.Outcome) {
	s.write.RLock()
	defer s.write.RUnlock()
	s.mu.Lock()
	echo, st := s.echo, s.st
	if echo == nil {
		s.done[keyOf(r)] = lateOutcome{r, o}
	}
	s.mu.Unlock()
	if echo == nil {
		return
	}
	err := echo(context.Background(), r, o)
	if err != nil && !errors.Is(err, actions.ErrNotDecided) {
		log.Printf("hub handlers: a running action's late echo was not written: %v", err)
		s.mu.Lock()
		s.done[keyOf(r)] = lateOutcome{r, o}
		s.mu.Unlock()
		return
	}
	if err := forgetRunning(st, keyOf(r)); err != nil {
		log.Printf("hub handlers: a running action was not forgotten: %v", err)
	}
}

// StartRunning attaches this hub as the writer of late echoes (the held
// phone lines' owed ones included); the runtime
// calls it once the hub may write (after its write gate is set). Every kept
// row is then settled: work still alive in this process goes on (its echo
// comes when it ends), work that ended while no hub was attached is echoed
// with its own outcome, and the rest — work of a process that stopped — is
// echoed outcome_unknown, never run again.
func (h *Handlers) StartRunning() {
	// The held phone lines' owed late echoes start here too (#2573).
	h.startEchoes()
	if h.d.Store == nil || h.d.LateEcho == nil {
		return
	}
	s := h.d.Running
	s.mu.Lock()
	s.st, s.echo = h.d.Store, h.d.LateEcho
	done := s.done
	s.done = map[runKey]lateOutcome{}
	live := make(map[runKey]bool, len(s.live))
	for k := range s.live {
		live[k] = true
	}
	s.mu.Unlock()
	reqs, err := runningActions(h.d.Store)
	if err != nil {
		log.Printf("hub handlers: running actions not read at start: %v", err)
		return
	}
	for _, r := range reqs {
		k := keyOf(r)
		if live[k] {
			continue
		}
		late, ok := done[k]
		if !ok {
			late = lateOutcome{r, failed(reasonOutcomeUnknown, restartedRunningMessage)}
		}
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.lateEcho(late.r, late.o)
		}()
	}
}

// StopRunning detaches this hub's late-echo writers (the held phone lines'
// included), waiting for a write through them already under way; the runtime calls it before its processor
// stops. Work ending later waits for the next StartRunning.
func (h *Handlers) StopRunning() {
	h.stopEchoes()
	s := h.d.Running
	s.mu.Lock()
	s.echo = nil
	s.mu.Unlock()
	s.write.Lock()
	s.write.Unlock() //nolint:staticcheck // an empty critical section: waits for the writes under way
}

// saveRunning keeps r as running past its deadline: its identity only.
func (h *Handlers) saveRunning(r actions.Request) error {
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
		_, err := tx.Exec(`INSERT INTO running_actions
			(record_name, linked_at, device_id, action_id, kind, entity_id, action_seq, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			r.RecordName, r.LinkedAt.UnixMilli(), r.Device.String(), a.ID, a.Kind, a.EntityID, seq, created)
		return err
	})
}

func forgetRunning(st *state.Store, k runKey) error {
	return st.WithTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`DELETE FROM running_actions WHERE record_name = ? AND linked_at = ?`, k.record, k.link)
		return err
	})
}

// runningActions reads every kept running action as the request its late
// echo answers: the stored identity, with empty params (the phone decodes
// params as an object). A row whose device id does not parse is dropped.
func runningActions(st *state.Store) ([]actions.Request, error) {
	type row struct {
		record, device, id, kind string
		link                     int64
		entity                   sql.NullString
		seq                      sql.NullInt64
		created                  float64
	}
	var rows []row
	err := st.ReadTx(context.Background(), func(tx *sql.Tx) error {
		rs, err := tx.Query(`SELECT record_name, linked_at, device_id, action_id, kind, entity_id, action_seq, created_at
			FROM running_actions ORDER BY rowid`)
		if err != nil {
			return err
		}
		defer rs.Close()
		for rs.Next() {
			var r row
			if err := rs.Scan(&r.record, &r.link, &r.device, &r.id, &r.kind, &r.entity, &r.seq, &r.created); err != nil {
				return err
			}
			rows = append(rows, r)
		}
		return rs.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("reading running actions: %w", err)
	}
	out := make([]actions.Request, 0, len(rows))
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
		out = append(out, actions.Request{Device: device, RecordName: r.record, LinkedAt: time.UnixMilli(r.link), Action: a})
	}
	return out, nil
}
