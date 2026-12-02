package handlers

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"watchtower/internal/hub/actions"
	"watchtower/internal/hub/identity"
	"watchtower/internal/hub/secure"
	"watchtower/internal/hub/wire"
)

// LocalSealer seals and opens a sidecar content value under the hub's wrap
// key (identity.Keyring's SealLocal/OpenLocal).
type LocalSealer interface {
	SealLocal(label string, plain []byte) ([]byte, error)
	OpenLocal(label string, sealed []byte) ([]byte, error)
}

// heldActionLabel is the SealLocal label of the params inside
// held_session_lines.action: the phone's text is sealed; only the sanitised
// line stays in the clear, as it always was (spec §8 p. 4a's allowlist).
const heldActionLabel = "held_session_lines.action"

// lineState is the in-memory side of the phone lines (PROJ-16): which
// sessions a line is going to right now, when a line was last submitted into
// each session, and whether the owed late echoes (late_echoes) are being
// written: echoing while a writer runs, again when it must sweep once more,
// pending until it is done.
type lineState struct {
	mu         sync.Mutex
	delivering map[int64]bool
	submitted  map[int64]time.Time
	echoing    bool
	again      bool
	pending    sync.WaitGroup
	// tries counts the first tries still running, a deadline's answer
	// included (they run on past it).
	tries sync.WaitGroup
}

// begin marks a line going to sessionID; false while another one is (the
// second line is held agent_busy, SessionLineDelivery's .queued).
func (s *lineState) begin(sessionID int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.delivering == nil {
		s.delivering = map[int64]bool{}
	}
	if s.delivering[sessionID] {
		return false
	}
	s.delivering[sessionID] = true
	return true
}

func (s *lineState) end(sessionID int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.delivering, sessionID)
}

// noteSubmit records that a line was submitted into sessionID at time at (any line: a
// phone line or an ask answer, SessionLineDelivery.submittedAt).
func (s *lineState) noteSubmit(sessionID int64, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.submitted == nil {
		s.submitted = map[int64]time.Time{}
	}
	s.submitted[sessionID] = at
}

func (s *lineState) submittedAt(sessionID int64) (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	at, ok := s.submitted[sessionID]
	return at, ok
}

// heldLine is one held_session_lines row: the phone's request (opened from
// its sealed action), the session, the sanitised line, the launch the line
// was held in (run + launch = the run's start; launch "" = not known yet),
// the reason it waits and whether a try is typing it.
type heldLine struct {
	req       actions.Request
	sessionID int64
	line      string
	run       uint64
	launch    string
	reason    string
	typing    bool
}

func (l heldLine) phone() phoneLine {
	return phoneLine{req: l.req, sessionID: l.sessionID, line: l.line}
}

// heldEnvelope is held_session_lines.action: the action's identity in the
// clear (ids, kind, order, time: no content) and its params (the text)
// sealed, so a row whose params no longer open is still echoed failed.
type heldEnvelope struct {
	Device string             `json:"device"`
	Action wire.ActionRequest `json:"action"` // params stripped
	Params []byte             `json:"params"` // SealLocal of the params' JSON
}

// unreadableHeldMessage is the echo of a held line whose sealed text no
// longer opens (the hub's identity was recreated).
const unreadableHeldMessage = "Your tower could not read this held message — send it again"

// errHeldUnreadable is a verdict on a held row's bytes: they do not open or
// parse, now or later.
var errHeldUnreadable = errors.New("held line does not open")

// saveHeld stores a line held on its first try, so a hub restart (the
// session host keeps the session) still delivers it.
func (h *Handlers) saveHeld(l heldLine) error {
	if h.d.Sealer == nil {
		return errors.New("no sidecar sealer")
	}
	params, err := json.Marshal(l.req.Action.Params)
	if err != nil {
		return err
	}
	sealed, err := h.d.Sealer.SealLocal(heldActionLabel, params)
	clear(params)
	if err != nil {
		return fmt.Errorf("sealing a held line: %w", err)
	}
	bare := l.req.Action
	bare.Params = nil
	blob, err := json.Marshal(heldEnvelope{Device: l.req.Device.String(), Action: bare, Params: sealed})
	if err != nil {
		return err
	}
	run, err := i64(l.run)
	if err != nil {
		return err
	}
	err = h.d.Store.WithTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT OR REPLACE INTO held_session_lines
			(record_name, action, session_id, line, run, launch, reason, typing) VALUES (?, ?, ?, ?, ?, ?, ?, 0)`,
			l.req.RecordName, blob, l.sessionID, l.line, run, l.launch, l.reason)
		return err
	})
	if err != nil {
		return fmt.Errorf("storing a held line: %w", err)
	}
	return nil
}

func i64(v uint64) (int64, error) {
	if v > 1<<63-1 {
		return 0, errors.New("run counter out of range")
	}
	return int64(v), nil
}

// heldLines reads every held line. A row whose bytes do not open (a verdict
// on them: the hub's identity was recreated, or they are malformed) is
// removed and echoed failed when its action is known. Any other failure to
// open (no sealer, an unavailable keyring) keeps every row and fails the
// read: the caller skips this round and the lines wait for the next.
func (h *Handlers) heldLines() ([]heldLine, error) {
	type raw struct {
		record, line, launch, reason string
		action                       []byte
		session                      int64
		run                          sql.NullInt64
		typing                       bool
	}
	var rows []raw
	err := h.d.Store.ReadTx(context.Background(), func(tx *sql.Tx) error {
		rs, err := tx.Query(`SELECT record_name, action, session_id, line, run, launch, reason, typing
			FROM held_session_lines ORDER BY rowid`)
		if err != nil {
			return err
		}
		defer rs.Close()
		for rs.Next() {
			var r raw
			if err := rs.Scan(&r.record, &r.action, &r.session, &r.line, &r.run, &r.launch, &r.reason, &r.typing); err != nil {
				return err
			}
			rows = append(rows, r)
		}
		return rs.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("reading held lines: %w", err)
	}
	out := make([]heldLine, 0, len(rows))
	for _, r := range rows {
		req, err := h.openHeld(r.record, r.action)
		if errors.Is(err, errHeldUnreadable) {
			log.Printf("hub handlers: a held line of session %d does not open: dropped", r.session)
			var owed []byte
			if req.Action.ID != "" {
				if owed, err = h.sealOwed(req, failed(reasonWriteFailed, unreadableHeldMessage)); err != nil {
					// Kept: the next read drops it with its echo.
					log.Printf("hub handlers: an unreadable held line of session %d kept: its echo was not sealed", r.session)
					continue
				}
			}
			removed, err := h.removeHeld(r.record, true, owed)
			if err != nil {
				log.Printf("hub handlers: an unreadable held line of session %d was not removed", r.session)
			} else if removed && owed != nil {
				h.kickEchoes()
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, heldLine{
			req: req, sessionID: r.session, line: r.line, run: uint64(max(r.run.Int64, 0)), launch: r.launch,
			reason: r.reason, typing: r.typing,
		})
	}
	return out, nil
}

// openHeld rebuilds a held line's request: its identity from the envelope,
// its params from their seal. errHeldUnreadable is a verdict on the bytes
// (the request then carries the identity when the envelope had one); any
// other error is the sealer's and passes. An adopted Swift row (the action
// in the clear, the sender in device_id) is read as such.
func (h *Handlers) openHeld(record string, blob []byte) (actions.Request, error) {
	var env heldEnvelope
	if err := json.Unmarshal(blob, &env); err != nil || env.Device == "" {
		var a wire.ActionRequest
		if json.Unmarshal(blob, &a) != nil || a.DeviceID == nil || a.ID == "" {
			return actions.Request{}, errHeldUnreadable
		}
		device, err := secure.ParseID(*a.DeviceID)
		if err != nil {
			return actions.Request{}, errHeldUnreadable
		}
		return actions.Request{Device: device, RecordName: record, Action: a}, nil
	}
	device, err := secure.ParseID(env.Device)
	if err != nil || env.Action.ID == "" {
		return actions.Request{}, errHeldUnreadable
	}
	req := actions.Request{Device: device, RecordName: record, Action: env.Action}
	req.Action.Params = map[string]json.RawMessage{}
	if h.d.Sealer == nil {
		return req, errors.New("hub handlers: no sidecar sealer to open a held line")
	}
	plain, err := h.d.Sealer.OpenLocal(heldActionLabel, env.Params)
	if errors.Is(err, identity.ErrSealedKeyUnreadable) {
		return req, errHeldUnreadable
	}
	if err != nil {
		return req, fmt.Errorf("opening a held line: %w", err)
	}
	defer clear(plain)
	if err := json.Unmarshal(plain, &req.Action.Params); err != nil {
		return req, errHeldUnreadable
	}
	return req, nil
}

// claimHeld marks a held line as being typed, right before its paste: false
// when it is gone (cancelled, finished) or another try holds it.
func (h *Handlers) claimHeld(record string) (bool, error) {
	var n int64
	err := h.d.Store.WithTx(context.Background(), func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE held_session_lines SET typing = 1 WHERE record_name = ? AND typing = 0`, record)
		if err != nil {
			return err
		}
		n, err = res.RowsAffected()
		return err
	})
	if err != nil {
		return false, fmt.Errorf("claiming a held line: %w", err)
	}
	return n == 1, nil
}

// reholdLine keeps a line held with reason (a try of it held it again):
// claimed is whether this try marked it typing (it is unmarked); an
// unclaimed try never touches a row another try is typing. An unpinned line
// is pinned to run/launch when they are known. changed reports a new reason
// (echoed again).
func (h *Handlers) reholdLine(record, reason string, claimed bool, run uint64, launch string) (changed bool, err error) {
	r, err := i64(run)
	if err != nil {
		return false, err
	}
	err = h.d.Store.WithTx(context.Background(), func(tx *sql.Tx) error {
		var old string
		var typing bool
		err := tx.QueryRow(`SELECT reason, typing FROM held_session_lines WHERE record_name = ?`, record).Scan(&old, &typing)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if typing && !claimed {
			return nil
		}
		changed = old != reason
		_, err = tx.Exec(`UPDATE held_session_lines SET reason = ?, typing = 0,
			run = CASE WHEN launch = '' AND ? != '' THEN ? ELSE run END,
			launch = CASE WHEN launch = '' THEN ? ELSE launch END
			WHERE record_name = ?`, reason, launch, r, launch, record)
		return err
	})
	if err != nil {
		return false, fmt.Errorf("updating a held line: %w", err)
	}
	return changed, nil
}

// removeHeld deletes a held line and, in the same transaction, owes its late
// echo (owed, a sealOwed blob; nil = none), so the echo is never lost to a
// stop or a failed write between the two. An unclaimed removal leaves a row
// another try is typing. removed is false when no row went (nothing is owed).
func (h *Handlers) removeHeld(record string, claimed bool, owed []byte) (bool, error) {
	q := `DELETE FROM held_session_lines WHERE record_name = ? AND typing = 0`
	if claimed {
		q = `DELETE FROM held_session_lines WHERE record_name = ?`
	}
	var n int64
	err := h.d.Store.WithTx(context.Background(), func(tx *sql.Tx) error {
		res, err := tx.Exec(q, record)
		if err != nil {
			return err
		}
		if n, err = res.RowsAffected(); err != nil || n != 1 || owed == nil {
			return err
		}
		return oweTx(tx, record, owed)
	})
	if err != nil {
		return false, fmt.Errorf("removing a held line: %w", err)
	}
	return n == 1, nil
}

// finishLine ends a held line: out of the sidecar, its outcome owed in the
// same transaction and echoed late. Nothing is echoed when the row was
// already gone (another try or a cancel finished it). A line whose echo does
// not seal keeps its row, as one not removed does: a later read ends it.
func (h *Handlers) finishLine(l heldLine, claimed bool, o actions.Outcome) {
	owed, err := h.sealOwed(l.req, o)
	if err != nil {
		log.Printf("hub handlers: a held line of session %d was not removed: its echo was not sealed", l.sessionID)
		return
	}
	removed, err := h.removeHeld(l.req.RecordName, claimed, owed)
	if err != nil {
		log.Printf("hub handlers: a held line of session %d was not removed", l.sessionID)
		return
	}
	if removed {
		h.kickEchoes()
	}
}

// startHeldLines runs when the handlers are registered (a hub start): a line
// marked as being typed when the hub stopped is outcome_unknown and never
// typed again; one past its age or whose device lost its grant ends now. The
// others wait for the next read of the session states (DeliverHeld), where
// a session that stopped or runs another launch fails them.
func (h *Handlers) startHeldLines() {
	rows, err := h.heldLines()
	if err != nil {
		log.Printf("hub handlers: held lines not read at start")
		return
	}
	for _, l := range rows {
		switch {
		case l.typing:
			h.finishLine(l, true, failed(reasonOutcomeUnknown, restartedTypingMessage))
		case h.standingFailure(l.phone()) != "":
			h.finishLine(l, false, h.lineFailure(h.standingFailure(l.phone()), l.req.Device))
		}
	}
	// The echoes a stopped hub still owed.
	h.kickEchoes()
}

// Revoked fails every held line of device that no try is typing right now
// with device_not_allowed (spec §10: Revoke or Remove on the Mac, or the
// phone's toggle turned off). Lines a try is typing end with that try.
func (h *Handlers) Revoked(device string) {
	rows, err := h.heldLines()
	if err != nil {
		log.Printf("hub handlers: held lines not read for a revoke")
		return
	}
	for _, l := range rows {
		if !l.typing && strings.EqualFold(l.req.Device.String(), device) {
			h.finishLine(l, false, h.lineFailure(inputReasonDeviceNotAllowed, l.req.Device))
		}
	}
}

// lateEchoLabel is the SealLocal label of late_echoes.echo.
const lateEchoLabel = "late_echoes.echo"

// owedEnvelope is late_echoes.echo before its seal: the action's identity
// (params stripped: an echo never carries them) and its later outcome.
type owedEnvelope struct {
	Device  string             `json:"device"`
	Action  wire.ActionRequest `json:"action"`
	Outcome actions.Outcome    `json:"outcome"`
}

// sealOwed seals r's identity and o for late_echoes.
func (h *Handlers) sealOwed(r actions.Request, o actions.Outcome) ([]byte, error) {
	if h.d.Sealer == nil {
		return nil, errors.New("no sidecar sealer")
	}
	bare := r.Action
	bare.Params = nil
	plain, err := json.Marshal(owedEnvelope{Device: r.Device.String(), Action: bare, Outcome: o})
	if err != nil {
		return nil, err
	}
	defer clear(plain)
	sealed, err := h.d.Sealer.SealLocal(lateEchoLabel, plain)
	if err != nil {
		return nil, fmt.Errorf("sealing a late echo: %w", err)
	}
	return sealed, nil
}

// openOwed is sealOwed's inverse. errHeldUnreadable is a verdict on the
// bytes; any other error is the sealer's and passes.
func (h *Handlers) openOwed(record string, sealed []byte) (actions.Request, actions.Outcome, error) {
	if h.d.Sealer == nil {
		return actions.Request{}, actions.Outcome{}, errors.New("hub handlers: no sidecar sealer to open a late echo")
	}
	plain, err := h.d.Sealer.OpenLocal(lateEchoLabel, sealed)
	if errors.Is(err, identity.ErrSealedKeyUnreadable) {
		return actions.Request{}, actions.Outcome{}, errHeldUnreadable
	}
	if err != nil {
		return actions.Request{}, actions.Outcome{}, fmt.Errorf("opening a late echo: %w", err)
	}
	defer clear(plain)
	var env owedEnvelope
	if json.Unmarshal(plain, &env) != nil || env.Action.ID == "" {
		return actions.Request{}, actions.Outcome{}, errHeldUnreadable
	}
	device, err := secure.ParseID(env.Device)
	if err != nil {
		return actions.Request{}, actions.Outcome{}, errHeldUnreadable
	}
	return actions.Request{Device: device, RecordName: record, Action: env.Action}, env.Outcome, nil
}

func oweTx(tx *sql.Tx, record string, owed []byte) error {
	_, err := tx.Exec(`INSERT INTO late_echoes (record_name, echo) VALUES (?, ?)`, record, owed)
	return err
}

// lateEcho owes a later outcome of an action already echoed (a held line
// held again for a new reason) and has it written. A finished held line is
// owed inside its removal instead (finishLine).
func (h *Handlers) lateEcho(r actions.Request, o actions.Outcome) {
	owed, err := h.sealOwed(r, o)
	if err == nil {
		err = h.d.Store.WithTx(context.Background(), func(tx *sql.Tx) error { return oweTx(tx, r.RecordName, owed) })
	}
	if err != nil {
		log.Printf("hub handlers: a held line's later echo was not kept")
		return
	}
	h.kickEchoes()
}

// kickEchoes has the owed late echoes written: on a goroutine of its own,
// never inside a dispatch (the processor's pass lock is not re-entrant), so
// one lands after the pass that echoed held. Called after an echo is owed,
// at a hub start and on every DeliverHeld pass, where a write that failed
// is tried again.
func (h *Handlers) kickEchoes() {
	s := &h.lines
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.echoing {
		s.again = true
		return
	}
	s.echoing = true
	s.pending.Add(1)
	go h.writeEchoes()
}

func (h *Handlers) writeEchoes() {
	s := &h.lines
	defer s.pending.Done()
	for {
		h.writeOwed()
		s.mu.Lock()
		if !s.again {
			s.echoing = false
			s.mu.Unlock()
			return
		}
		s.again = false
		s.mu.Unlock()
	}
}

// writeOwed writes every owed late echo once, in order. A row goes once the
// processor decided its echo (it is queued in the same transaction as the
// ledger's update) or refused it for good (ErrNotDecided: a final echo
// already decided, the phone removed or re-linked — so a row a stop left
// behind its decision is never echoed twice). A failed write keeps the row
// and every later one of its record, for the next pass.
func (h *Handlers) writeOwed() {
	type row struct {
		id     int64
		record string
		echo   []byte
	}
	var rows []row
	err := h.d.Store.ReadTx(context.Background(), func(tx *sql.Tx) error {
		rs, err := tx.Query(`SELECT id, record_name, echo FROM late_echoes ORDER BY id`)
		if err != nil {
			return err
		}
		defer rs.Close()
		for rs.Next() {
			var r row
			if err := rs.Scan(&r.id, &r.record, &r.echo); err != nil {
				return err
			}
			rows = append(rows, r)
		}
		return rs.Err()
	})
	if err != nil {
		log.Printf("hub handlers: owed late echoes not read")
		return
	}
	stuck := map[string]bool{}
	for _, r := range rows {
		if stuck[r.record] {
			continue
		}
		req, o, err := h.openOwed(r.record, r.echo)
		switch {
		case errors.Is(err, errHeldUnreadable):
			log.Printf("hub handlers: an owed late echo does not open: dropped")
		case err != nil:
			log.Printf("hub handlers: an owed late echo not opened: kept")
			stuck[r.record] = true
			continue
		case h.d.LateEcho == nil:
			log.Printf("hub handlers: an owed late echo has no writer: kept")
			stuck[r.record] = true
			continue
		default:
			if err := h.d.LateEcho(context.Background(), req, o); err != nil && !errors.Is(err, actions.ErrNotDecided) {
				log.Printf("hub handlers: a held line's later echo was not written: kept")
				stuck[r.record] = true
				continue
			}
		}
		err = h.d.Store.WithTx(context.Background(), func(tx *sql.Tx) error {
			_, err := tx.Exec(`DELETE FROM late_echoes WHERE id = ?`, r.id)
			return err
		})
		if err != nil {
			// Written again on the next pass: the ledger refuses a final
			// echo's repeat.
			log.Printf("hub handlers: a written late echo was not removed")
		}
	}
}
