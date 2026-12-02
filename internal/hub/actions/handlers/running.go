package handlers

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"

	"watchtower/internal/hub/actions"
	"watchtower/internal/hub/secure"
	"watchtower/internal/hub/wire"
)

// restartedRunningMessage is the late echo of an action whose work was still
// running past its deadline when the hub stopped.
const restartedRunningMessage = "Your tower restarted while applying this — check it there"

// runningEnvelope is running_actions.action: the action's identity (ids,
// kind, order, time), its params stripped — a late echo needs no content.
type runningEnvelope struct {
	Device string             `json:"device"`
	Action wire.ActionRequest `json:"action"`
}

// withLateOutcome is withTimeout for an action whose retry would do the work
// twice (a session start, a board change, an automation run; #2572): once
// the deadline passes first, the phone is answered held, the work runs on,
// and its own outcome — the started session's id, or why it failed — is
// echoed late into the same record. The action is kept in running_actions
// from the deadline until that echo is written, so a hub that stops
// meanwhile echoes it outcome_unknown at its next start (startRunning). With
// no late-echo writer, or when the row cannot be stored, the deadline
// answers outcome_unknown with msg as withTimeout does.
func (h *Handlers) withLateOutcome(ctx context.Context, r actions.Request, name, msg string,
	work func(context.Context) actions.Outcome) actions.Outcome {
	o, later := h.await(ctx, name, work)
	if later == nil {
		return o
	}
	if h.d.LateEcho == nil {
		return failed(reasonOutcomeUnknown, msg)
	}
	if err := h.saveRunning(r); err != nil {
		log.Printf("hub handlers: a %s past its deadline was not kept: %v", name, err)
		return failed(reasonOutcomeUnknown, msg)
	}
	h.late.Add(1)
	go func() {
		defer h.late.Done()
		h.echoRunning(r, <-later)
	}()
	return actions.Outcome{Status: wire.StatusHeld}
}

// echoRunning writes a running action's late outcome and forgets its row. A
// late echo the processor refuses as undecided (the apply that answered held
// never committed, or the phone was unlinked) has nothing to replace and
// forgets it too; any other failure keeps the row, so the next hub start
// answers it outcome_unknown. The late echo is written from a goroutine of
// its own, never inside a dispatch (the processor's lock is not re-entrant):
// it waits for the apply that echoed held to commit.
func (h *Handlers) echoRunning(r actions.Request, o actions.Outcome) {
	err := h.d.LateEcho(context.Background(), r, o)
	if err != nil && !errors.Is(err, actions.ErrNotDecided) {
		log.Printf("hub handlers: a running action's late echo was not written: %v", err)
		return
	}
	if err := h.forgetRunning(r.RecordName); err != nil {
		log.Printf("hub handlers: a running action was not forgotten: %v", err)
	}
}

func (h *Handlers) forgetRunning(record string) error {
	return h.d.Store.WithTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`DELETE FROM running_actions WHERE record_name = ?`, record)
		return err
	})
}

// saveRunning keeps r as running past its deadline.
func (h *Handlers) saveRunning(r actions.Request) error {
	if h.d.Store == nil {
		return errors.New("no sidecar")
	}
	bare := r.Action
	bare.Params = nil
	blob, err := json.Marshal(runningEnvelope{Device: r.Device.String(), Action: bare})
	if err != nil {
		return err
	}
	return h.d.Store.WithTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT OR REPLACE INTO running_actions (record_name, action) VALUES (?, ?)`, r.RecordName, blob)
		return err
	})
}

// startRunning runs when the handlers are registered (a hub start): every
// action still kept as running belonged to a hub that stopped before its
// work's outcome was echoed, so nobody will echo it now — it is echoed
// outcome_unknown, never run again.
func (h *Handlers) startRunning() {
	if h.d.Store == nil || h.d.LateEcho == nil {
		return
	}
	reqs, err := h.runningActions()
	if err != nil {
		log.Printf("hub handlers: running actions not read at start: %v", err)
		return
	}
	for _, r := range reqs {
		h.late.Add(1)
		go func() {
			defer h.late.Done()
			h.echoRunning(r, failed(reasonOutcomeUnknown, restartedRunningMessage))
		}()
	}
}

// runningActions reads every kept running action; a row that does not parse
// is dropped.
func (h *Handlers) runningActions() ([]actions.Request, error) {
	type row struct {
		record string
		blob   []byte
	}
	var rows []row
	err := h.d.Store.ReadTx(context.Background(), func(tx *sql.Tx) error {
		rs, err := tx.Query(`SELECT record_name, action FROM running_actions ORDER BY rowid`)
		if err != nil {
			return err
		}
		defer rs.Close()
		for rs.Next() {
			var r row
			if err := rs.Scan(&r.record, &r.blob); err != nil {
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
		req, ok := parseRunning(r.record, r.blob)
		if !ok {
			log.Printf("hub handlers: a running action does not parse: dropped")
			if err := h.forgetRunning(r.record); err != nil {
				return nil, fmt.Errorf("dropping a running action: %w", err)
			}
			continue
		}
		out = append(out, req)
	}
	return out, nil
}

// parseRunning rebuilds a running action's request from its row.
func parseRunning(record string, blob []byte) (actions.Request, bool) {
	var env runningEnvelope
	if json.Unmarshal(blob, &env) != nil || env.Action.ID == "" {
		return actions.Request{}, false
	}
	device, err := secure.ParseID(env.Device)
	if err != nil {
		return actions.Request{}, false
	}
	return actions.Request{Device: device, RecordName: record, Action: env.Action}, true
}
