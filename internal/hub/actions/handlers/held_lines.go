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
// each session, and the writer of the owed late echoes (late_echoes):
// attached while the runtime lets it write (StartRunning … StopRunning),
// echoing while it runs, again when it must sweep once more, pending until
// it is done; retries is each failed row's backoff (forgotten with its
// row); idleUntil is when the next sweep must read the table again (every
// row left in its backoff, or none left), and dirty that an echo was owed
// since the last sweep began (it reads at once).
type lineState struct {
	mu         sync.Mutex
	delivering map[int64]bool
	submitted  map[int64]time.Time
	attached   bool
	echoing    bool
	again      bool
	pending    sync.WaitGroup
	retries    map[int64]echoRetry
	idleUntil  time.Time
	dirty      bool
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
	// LinkedAt is the phone's link the line came under (ms; 0 = not
	// known, an older row): its late echo is refused under another link.
	LinkedAt int64 `json:"linked_at,omitempty"`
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
	blob, err := json.Marshal(heldEnvelope{Device: l.req.Device.String(), Action: bare, Params: sealed, LinkedAt: linkMillis(l.req.LinkedAt)})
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
			var ow *owed
			if req.Action.ID != "" {
				if ow, err = h.sealOwed(req, failed(reasonWriteFailed, unreadableHeldMessage)); err != nil {
					// Kept: the next read drops it with its echo.
					log.Printf("hub handlers: an unreadable held line of session %d kept: its echo was not sealed", r.session)
					continue
				}
			}
			removed, err := h.removeHeld(r.record, true, ow)
			if err != nil {
				log.Printf("hub handlers: an unreadable held line of session %d was not removed", r.session)
			} else if removed && ow != nil {
				h.oweKick()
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
	if env.LinkedAt != 0 {
		req.LinkedAt = time.UnixMilli(env.LinkedAt)
	}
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
// is pinned to run/launch when they are known. changed reports a new reason,
// whose echo is owed in the same transaction (sealed only then). When that
// echo does not seal the row is only unmarked (never left typing) and keeps
// its old reason, so the next try owes the change again.
func (h *Handlers) reholdLine(req actions.Request, reason string, claimed bool, run uint64, launch string) (changed bool, err error) {
	r, err := i64(run)
	if err != nil {
		return false, err
	}
	record := req.RecordName
	var sealErr error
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
		var ow *owed
		if changed {
			if ow, sealErr = h.sealOwed(req, heldOutcome(reason)); sealErr != nil {
				changed = false
				_, err = tx.Exec(`UPDATE held_session_lines SET typing = 0 WHERE record_name = ?`, record)
				return err
			}
		}
		_, err = tx.Exec(`UPDATE held_session_lines SET reason = ?, typing = 0,
			run = CASE WHEN launch = '' AND ? != '' THEN ? ELSE run END,
			launch = CASE WHEN launch = '' THEN ? ELSE launch END
			WHERE record_name = ?`, reason, launch, r, launch, record)
		if err != nil || !changed {
			return err
		}
		return oweTx(tx, ow)
	})
	if err != nil {
		return false, fmt.Errorf("updating a held line: %w", err)
	}
	if sealErr != nil {
		log.Printf("hub handlers: a held line's new reason was not kept: %v", sealErr)
	}
	return changed, nil
}

// removeHeld deletes a held line and, in the same transaction, owes its late
// echo (ow; nil = none), so the echo is never lost to a stop or a failed
// write between the two. An unclaimed removal leaves a row another try is
// typing. removed is false when no row went (nothing is owed).
func (h *Handlers) removeHeld(record string, claimed bool, ow *owed) (bool, error) {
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
		if n, err = res.RowsAffected(); err != nil || n != 1 || ow == nil {
			return err
		}
		return oweTx(tx, ow)
	})
	if err != nil {
		return false, fmt.Errorf("removing a held line: %w", err)
	}
	return n == 1, nil
}

// unfinishedLine is a typed line whose end was not stored.
type unfinishedLine struct {
	l heldLine
	o actions.Outcome
}

// Unfinished is the typed phone lines whose end was not stored (#2573: the
// echo did not seal, the sidecar was busy): their row stays marked typing,
// so they are never typed again, and their known outcome waits here to be
// stored. It is shared by every hub the process starts (the supervisor's),
// so a hub restarted in the same process still echoes that outcome; only a
// process stop answers such a line outcome_unknown.
type Unfinished struct {
	mu sync.Mutex
	m  map[string]unfinishedLine
}

// NewUnfinished is an empty set.
func NewUnfinished() *Unfinished { return &Unfinished{m: map[string]unfinishedLine{}} }

func (u *Unfinished) keep(l heldLine, o actions.Outcome) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.m[l.req.RecordName] = unfinishedLine{l, o}
}

func (u *Unfinished) forget(record string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	delete(u.m, record)
}

func (u *Unfinished) outcome(record string) (actions.Outcome, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	x, ok := u.m[record]
	return x.o, ok
}

func (u *Unfinished) all() []unfinishedLine {
	u.mu.Lock()
	defer u.mu.Unlock()
	out := make([]unfinishedLine, 0, len(u.m))
	for _, x := range u.m {
		out = append(out, x)
	}
	return out
}

// finishLine ends a held line: out of the sidecar, its outcome owed in the
// same transaction and echoed late. Nothing is echoed when the row was
// already gone (another try or a cancel finished it). When the end is not
// stored (the echo does not seal, the sidecar is busy) the row stays: an
// untyped line's next try or read ends it again; a line this try typed
// (claimed) stays marked typing, so it is never typed again, and its known
// outcome is kept in the process's Unfinished and stored on the next pass
// or hub start (only a process stop before that answers it outcome_unknown).
func (h *Handlers) finishLine(l heldLine, claimed bool, o actions.Outcome) error {
	ow, err := h.sealOwed(l.req, o)
	removed := false
	if err == nil {
		removed, err = h.removeHeld(l.req.RecordName, claimed, ow)
	}
	if err != nil {
		log.Printf("hub handlers: a held line of session %d was not removed: %v", l.sessionID, err)
		if claimed {
			h.d.Unfinished.keep(l, o)
		}
		return err
	}
	if claimed {
		h.d.Unfinished.forget(l.req.RecordName)
	}
	if removed {
		h.oweKick()
	}
	return nil
}

// finishUnfinished stores the end of every typed line finishLine could not
// (it removes only the row marked typing: the line is never typed again).
func (h *Handlers) finishUnfinished() {
	for _, u := range h.d.Unfinished.all() {
		_ = h.finishLine(u.l, true, u.o) // logged and kept on failure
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
			// A line this process typed keeps its known outcome.
			o, ok := h.d.Unfinished.outcome(l.req.RecordName)
			if !ok {
				o = failed(reasonOutcomeUnknown, restartedTypingMessage)
			}
			_ = h.finishLine(l, true, o)
		case h.standingFailure(l.phone()) != "":
			_ = h.finishLine(l, false, h.lineFailure(h.standingFailure(l.phone()), l.req.Device))
		}
	}
}

// Revoked fails every held line of device that no try is typing right now
// with device_not_allowed (spec §10: Revoke or Remove on the Mac, or the
// phone's toggle turned off). Lines a try is typing end with that try. The
// taken messages of a phone that was removed go too (takenRevoked).
func (h *Handlers) Revoked(device string) {
	h.takenRevoked(device)
	rows, err := h.heldLines()
	if err != nil {
		log.Printf("hub handlers: held lines not read for a revoke")
		return
	}
	for _, l := range rows {
		if !l.typing && strings.EqualFold(l.req.Device.String(), device) {
			_ = h.finishLine(l, false, h.lineFailure(inputReasonDeviceNotAllowed, l.req.Device))
		}
	}
}

// lateEchoLabel is the SealLocal label of late_echoes.echo.
const lateEchoLabel = "late_echoes.echo"

// owedEnvelope is late_echoes.echo before its seal: the action's identity
// (params an empty object: an echo never carries them, and the phone decodes
// them as an object) and its later outcome.
type owedEnvelope struct {
	Device  string             `json:"device"`
	Action  wire.ActionRequest `json:"action"`
	Outcome actions.Outcome    `json:"outcome"`
}

// owed is one late echo to owe: its record under the phone's link (ms; 0 =
// not known) and the sealed envelope.
type owed struct {
	record string
	link   int64
	blob   []byte
}

func linkMillis(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

// sealOwed seals r's identity and o for late_echoes.
func (h *Handlers) sealOwed(r actions.Request, o actions.Outcome) (*owed, error) {
	if h.d.Sealer == nil {
		return nil, errors.New("no sidecar sealer")
	}
	bare := r.Action
	bare.Params = map[string]json.RawMessage{}
	plain, err := json.Marshal(owedEnvelope{Device: r.Device.String(), Action: bare, Outcome: o})
	if err != nil {
		return nil, err
	}
	defer clear(plain)
	sealed, err := h.d.Sealer.SealLocal(lateEchoLabel, plain)
	if err != nil {
		return nil, fmt.Errorf("sealing a late echo: %w", err)
	}
	return &owed{record: r.RecordName, link: linkMillis(r.LinkedAt), blob: sealed}, nil
}

// openOwed is sealOwed's inverse. errHeldUnreadable is a verdict on the
// bytes; any other error is the sealer's and passes.
func (h *Handlers) openOwed(record string, link int64, sealed []byte) (actions.Request, actions.Outcome, error) {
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
	if env.Action.Params == nil {
		env.Action.Params = map[string]json.RawMessage{}
	}
	r := actions.Request{Device: device, RecordName: record, Action: env.Action}
	if link != 0 {
		r.LinkedAt = time.UnixMilli(link)
	}
	return r, env.Outcome, nil
}

// oweTx owes ow, replacing an echo still owed to the same record under the
// same link: the newer outcome supersedes it (the ledger keeps the last
// echo only), so a record has one owed echo at most and an older one never
// lands after a newer one.
func oweTx(tx *sql.Tx, ow *owed) error {
	if _, err := tx.Exec(`DELETE FROM late_echoes WHERE record_name = ? AND linked_at = ?`, ow.record, ow.link); err != nil {
		return err
	}
	_, err := tx.Exec(`INSERT INTO late_echoes (record_name, linked_at, echo) VALUES (?, ?, ?)`, ow.record, ow.link, ow.blob)
	return err
}

// startEchoes attaches the writer of the owed late echoes (StartRunning,
// once the runtime's write gate is set) and writes what is owed, the
// echoes a stopped hub left included.
func (h *Handlers) startEchoes() {
	if h.d.Store == nil {
		return
	}
	s := &h.lines
	s.mu.Lock()
	s.attached = true
	s.mu.Unlock()
	h.finishUnfinished()
	h.kickEchoes()
}

// stopEchoes detaches the writer (StopRunning, before the processor stops)
// and returns a channel closed once it has ended (after the echo it is
// writing; the rest stay owed for the next hub). StopRunning bounds the wait
// (stopRunningWait). A write still under way past it may overlap the next
// hub's writer on that row: a final echo is decided once (the ledger refuses
// the second, re-read inside its decision, whose row then goes), a held one
// is only rewritten with the same outcome, and a row id is never reused
// (AUTOINCREMENT).
func (h *Handlers) stopEchoes() <-chan struct{} {
	s := &h.lines
	s.mu.Lock()
	s.attached = false
	s.mu.Unlock()
	drained := make(chan struct{})
	go func() {
		s.pending.Wait()
		close(drained)
	}()
	return drained
}

// oweKick has a newly owed echo written (its table read even while the
// older rows are all in their backoff).
func (h *Handlers) oweKick() {
	h.lines.owedNew()
	h.kickEchoes()
}

// kickEchoes has the owed late echoes written while the writer is attached:
// on a goroutine of its own, never inside a dispatch (the processor's pass
// lock is not re-entrant), so one lands after the pass that echoed held.
// Called after an echo is owed, at the writer's start and on every
// DeliverHeld pass, where a write that failed is tried again once its
// backoff ends.
func (h *Handlers) kickEchoes() {
	s := &h.lines
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.attached {
		return
	}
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
		if !s.again || !s.attached {
			s.echoing, s.again = false, false
			s.mu.Unlock()
			return
		}
		s.again = false
		s.mu.Unlock()
	}
}

// echoRetry is a failed owed echo's backoff: fails so far, and when the
// next try may run.
type echoRetry struct {
	fails int
	next  time.Time
}

// Backoff of a failed owed echo: 1 s doubling up to 5 min. A kick before
// its end skips the row, so a write that keeps failing costs one try per
// backoff, not one per DeliverHeld pass.
const (
	echoRetryFirst = time.Second
	echoRetryMax   = 5 * time.Minute
)

func (s *lineState) retryDue(id int64, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.retries[id]
	return !ok || !now.Before(r.next)
}

func (s *lineState) noteFailure(id int64, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.retries == nil {
		s.retries = map[int64]echoRetry{}
	}
	r := s.retries[id]
	r.fails++
	r.next = now.Add(retryWait(r.fails))
	s.retries[id] = r
}

// retryWait is the backoff after fails failed writes of a late echo (the
// held lines' and the running actions').
func retryWait(fails int) time.Duration {
	if fails >= 20 {
		return echoRetryMax
	}
	return min(echoRetryFirst<<max(fails-1, 0), echoRetryMax)
}

func (s *lineState) forgetRetry(id int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.retries, id)
}

// owedNew marks a new owed echo: the next sweep reads the table even while
// every row it saw was in its backoff.
func (s *lineState) owedNew() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dirty = true
}

// sweepNeeded is false while every owed row is in its backoff (or none is
// owed) and nothing new was owed since: the kick skips the read.
func (s *lineState) sweepNeeded(now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.dirty && now.Before(s.idleUntil) {
		return false
	}
	s.dirty = false
	return true
}

func (s *lineState) sweptUntil(t time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.idleUntil = t
}

// idleEnd is when a sweep that left the rows left must read again: never
// (until a new echo is owed) when none is left, the earliest backoff end
// when each is in its backoff, else at once.
func (s *lineState) idleEnd(left map[int64]bool) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(left) == 0 {
		return time.Unix(1<<62, 0)
	}
	var end time.Time
	for id := range left {
		r, ok := s.retries[id]
		if !ok {
			return time.Time{}
		}
		if end.IsZero() || r.next.Before(end) {
			end = r.next
		}
	}
	return end
}

// keepRetriesOf forgets the backoff of every row not in ids.
func (s *lineState) keepRetriesOf(ids []int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.retries) == 0 {
		return
	}
	keep := make(map[int64]bool, len(ids))
	for _, id := range ids {
		keep[id] = true
	}
	for id := range s.retries {
		if !keep[id] {
			delete(s.retries, id)
		}
	}
}

func (s *lineState) isAttached() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.attached
}

// writeOwed writes every owed late echo due once, in order, while the writer
// stays attached. A row goes once the processor decided its echo (it is
// queued in the same transaction as the ledger's update) or refused it for
// good (ErrNotDecided: a final echo already decided, the phone removed or
// re-linked — so a row a stop left behind its decision is never echoed
// twice). Any other failure (a busy sidecar, a seal error, a phone linked
// but with no mailbox right now: ErrNoMailbox) keeps the row, retried after
// its backoff; a newer echo of the same record replaces it (oweTx).
func (h *Handlers) writeOwed() {
	type row struct {
		id     int64
		record string
		link   int64
		echo   []byte
	}
	s := &h.lines
	if !s.sweepNeeded(h.d.Clock()) {
		return
	}
	var rows []row
	err := h.d.Store.ReadTx(context.Background(), func(tx *sql.Tx) error {
		rs, err := tx.Query(`SELECT id, record_name, linked_at, echo FROM late_echoes ORDER BY id`)
		if err != nil {
			return err
		}
		defer rs.Close()
		for rs.Next() {
			var r row
			if err := rs.Scan(&r.id, &r.record, &r.link, &r.echo); err != nil {
				return err
			}
			rows = append(rows, r)
		}
		return rs.Err()
	})
	if err != nil {
		log.Printf("hub handlers: owed late echoes not read")
		s.sweptUntil(time.Time{})
		return
	}
	ids := make([]int64, len(rows))
	left := make(map[int64]bool, len(rows))
	for i, r := range rows {
		ids[i] = r.id
		left[r.id] = true
	}
	// Rows replaced (oweTx) or gone take their backoff with them.
	s.keepRetriesOf(ids)
	defer func() { s.sweptUntil(s.idleEnd(left)) }()
	for _, r := range rows {
		if !s.isAttached() {
			return
		}
		if !s.retryDue(r.id, h.d.Clock()) {
			continue
		}
		req, o, err := h.openOwed(r.record, r.link, r.echo)
		switch {
		case errors.Is(err, errHeldUnreadable):
			log.Printf("hub handlers: an owed late echo does not open: dropped")
		case err != nil:
			log.Printf("hub handlers: an owed late echo not opened: kept")
			s.noteFailure(r.id, h.d.Clock())
			continue
		case h.d.LateEcho == nil:
			log.Printf("hub handlers: an owed late echo has no writer: kept")
			s.noteFailure(r.id, h.d.Clock())
			continue
		default:
			if err := h.d.LateEcho(context.Background(), req, o); err != nil && !errors.Is(err, actions.ErrNotDecided) {
				log.Printf("hub handlers: a held line's later echo was not written: kept")
				s.noteFailure(r.id, h.d.Clock())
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
			continue
		}
		delete(left, r.id)
		s.forgetRetry(r.id)
	}
}
