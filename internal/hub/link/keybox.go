package link

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"watchtower/internal/hub/state"
	"watchtower/internal/hub/wire"
)

// Confirm is the owner's answer to the request device waits with, showing
// code (the four-digit code the owner compared). ok=false refuses it
// (not_confirmed; the link code stays open) whatever code it shows now.
// ok=true on a request whose code is no longer code (a newer or replayed
// hello replaced it) links nothing and keeps it waiting: ErrCodeChanged (the
// Swift confirmLink(deviceID:sas:)). Otherwise it re-checks the link code
// in the same transaction that links: still valid, the phone is linked with
// its keys and link nonce, the code is used, and every other waiting request
// is refused used_code (F17); expired or used meanwhile, the phone gets that
// refusal and no keys. ErrNoRequest when nothing waits (it was refused,
// unlinked or swept first).
func (c *Center) Confirm(device, code string, ok bool) error {
	_, err := c.ConfirmRequest(device, code, "", ok, nil)
	return err
}

// ConfirmLinked is Confirm that also reports whether this answer linked the
// phone (a refusal, an expired or used code and a repeat of a confirm that
// already linked it report false).
func (c *Center) ConfirmLinked(device, code string, ok bool) (linked bool, err error) {
	return c.ConfirmRequest(device, code, "", ok, nil)
}

// ConfirmRequest is Confirm bound to the request the owner was shown:
// requestID, when set, is that request's RequestID, and an answer — a yes
// or a no — on a waiting request with another one (a replacement, even one
// that drew the same code) is ErrCodeChanged and changes nothing, decided
// in the same transaction that links or refuses. Without it a no refuses
// whichever request waits, as Confirm does. linked reports whether this
// answer linked the phone (ConfirmLinked).
//
// grants, when set, is what the owner chose for the phone before Link
// (#3547), saved in the transaction that links it: a failed write links
// nothing, and an answer that links nothing saves nothing. A choice that
// lets the phone start sessions but not type is ErrStartNeedsTyping, and
// the request waits. nil keeps the grants a re-linked phone has. A later
// Allow, or the phone's own withdrawal of a request, wins over the choice.
func (c *Center) ConfirmRequest(device, code, requestID string, ok bool, grants *PhoneGrants) (linked bool, err error) {
	if ok && grants != nil && grants.StartSessions && !grants.Typing {
		return false, ErrStartNeedsTyping
	}
	c.mu.Lock()
	defer c.unlock()
	now := c.now()
	var (
		request pendingDevice
		reason  string
		others  []pendingDevice
		asks    bool
		// typingTaken: the owner's choice ended a grant to type.
		typingTaken bool
	)
	err = c.st.WithTx(context.Background(), func(tx *sql.Tx) error {
		p, found, err := pendingTx(tx, device)
		if err != nil {
			return err
		}
		if !found {
			return ErrNoRequest
		}
		request = p
		if requestID != "" && RequestID(p.confirmNonce) != requestID {
			// Another request than the one answered, a yes or a no: a
			// stale window's decline refuses nothing newer.
			return ErrCodeChanged
		}
		if ok && p.sas != code {
			return ErrCodeChanged
		}
		if !ok {
			reason = wire.RefusedNotConfirmed
			return refusePending(tx, p, reason, now)
		}
		stored, kept, err := linkCodeTx(tx, p.linkNonce)
		if err != nil {
			return err
		}
		switch d, why := decide(stored, kept, p.deviceID, now); d {
		case decisionRefused:
			reason = why
			return refusePending(tx, p, reason, now)
		case decisionUsedByThisDevice:
			if _, err := tx.Exec(`DELETE FROM pending_devices WHERE device_id = ? COLLATE NOCASE`, p.deviceID); err != nil {
				return err
			}
			return state.MarkRelaySlotRequestTx(tx, p.deviceID, "", false, false)
		case decisionValid:
		}
		// The request's relay id is proven when its slot hello proved it; an
		// unreadable row proves nothing (the link goes through, unmarked).
		_, proven, err := state.RelaySlotPendingTx(tx, p.deviceID, p.linkNonce)
		if err != nil && !errors.Is(err, state.ErrRelaySlotLinksUndecodable) {
			return err
		}
		p.relayProven = proven
		if err := linkPending(tx, p, now); err != nil {
			return err
		}
		// A Relay link only when this request came from a slot with its relay id proven.
		if err := state.ConfirmRelaySlotLinkTx(tx, p.deviceID, p.linkNonce); err != nil {
			return err
		}
		linked = true
		if grants != nil {
			// The owner has decided on typing: a request asks nothing.
			if typingTaken, err = saveGrantsTx(tx, p.deviceID, *grants, now); err != nil {
				return err
			}
		} else if err := tx.QueryRow(`SELECT typing_requested AND NOT typing_allowed FROM devices WHERE device_id = ? COLLATE NOCASE`,
			p.deviceID).Scan(&asks); err != nil {
			return err
		}
		rest, err := pendingDevicesTx(tx)
		if err != nil {
			return err
		}
		for _, o := range rest {
			if err := refusePending(tx, o, wire.RefusedUsedCode, now); err != nil {
				return err
			}
		}
		others = rest
		return nil
	})
	if errors.Is(err, ErrNoRequest) {
		return false, err
	}
	if errors.Is(err, ErrCodeChanged) {
		log.Printf("hub link: link request of %s changed before Link: kept for a fresh decision", request.deviceID)
		return false, err
	}
	if err != nil {
		return false, fmt.Errorf("link: confirming a request: %w", err)
	}
	switch {
	case linked:
		log.Printf("hub link: linked phone %s, %d other requests refused", request.deviceID, len(others))
		c.emit(PairEvent{Kind: EventLinked, DeviceID: request.deviceID, Name: request.name, Nonce: request.linkNonce})
		if asks {
			c.typingAsks = append(c.typingAsks, TypingAsk{DeviceID: strings.ToUpper(request.deviceID), Name: displayName(request.name)})
		}
		if typingTaken {
			c.revoked = append(c.revoked, strings.ToUpper(request.deviceID))
		}
		for _, o := range others {
			c.emit(PairEvent{Kind: EventRefused, DeviceID: o.deviceID, Name: o.name, Reason: wire.RefusedUsedCode,
				Nonce: o.linkNonce})
		}
		c.changed()
	case reason != "":
		log.Printf("hub link: link request of %s refused (%s)", request.deviceID, reason)
		c.refusedEvent(request, reason)
	}
	return linked, nil
}

// linkPending links p in tx (the Swift linkDevice + the key columns): the
// code is marked used by it, its row written with its keys and link nonce —
// a re-link keeps the owner's grants and decision time and restarts its
// action order — and its refusal, revoked row, rollback marks and held
// actions are forgotten (they belong to the old link nonce's relay keys).
//
// The writers of devices.relay_device_id and who wins: a proven hello here
// (p.relayProven, a slot hello whose device data proved the id, #2387) and a
// proven device record (takeRelayID) take the id off any row that holds it
// (state.ClearRelayDeviceIDTx, with its admission stamp and lapse), since
// only the relay_auth key's holder can sign; between two proofs the later
// write wins, as both name the key's holder. An unproven hello's id
// (protocol §5.7: an older phone's claim) is stored only when no other row
// holds it, so it never takes an id from a phone, and the link goes through
// without it otherwise. An unlink drops its row's id with the row.
func linkPending(tx *sql.Tx, p pendingDevice, now time.Time) error {
	id := strings.ToUpper(p.deviceID)
	if p.relayDeviceID != "" && p.relayProven {
		n, err := state.ClearRelayDeviceIDTx(tx, p.relayDeviceID, id)
		if err != nil {
			return err
		}
		if n > 0 {
			log.Printf("hub link: link request of %s proves its relay id: %s", id, relayIDMoved)
		}
	} else if p.relayDeviceID != "" {
		var holders int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM devices WHERE relay_device_id = ? AND device_id <> ? COLLATE NOCASE`,
			p.relayDeviceID, id).Scan(&holders); err != nil {
			return err
		}
		if holders > 0 {
			log.Printf("hub link: link request of %s names a relay id: %s", id, relayIDTaken)
			p.relayDeviceID = ""
		}
	}
	d := state.Device{
		ID: id, Name: p.name, Scope: p.scope, LinkedAt: now, SigningKey: p.signingKey, AgreementKey: p.agreementKey,
		LinkNonce: p.linkNonce, TypingRequested: p.typingRequested, StartSessionsAllowed: p.startSessions,
		RelayDeviceID: p.relayDeviceID, Model: p.model, AppVersion: p.appVersion,
	}
	var decided sql.NullFloat64
	err := tx.QueryRow(`SELECT typing_allowed, permissions_allowed, permissions_requested, start_sessions_granted, decided_at
		FROM devices WHERE device_id = ? COLLATE NOCASE`, id).
		Scan(&d.TypingAllowed, &d.PermissionsAllowed, &d.PermissionsRequested, &d.StartSessionsGranted, &decided)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if _, err := tx.Exec(`UPDATE link_codes SET used_by_device = ?, used_at = ? WHERE nonce = ?`, id, secs(now), p.linkNonce); err != nil {
		return err
	}
	if err := state.LinkDevice(tx, d); err != nil {
		return err
	}
	// The iCloud user the participant sweep spares (CloudKit only; state.LinkDevice writes it empty).
	if p.userRecordName != "" {
		if _, err := tx.Exec(`UPDATE devices SET user_record_name = ? WHERE device_id = ?`, p.userRecordName, id); err != nil {
			return err
		}
	}
	if decided.Valid {
		if _, err := tx.Exec(`UPDATE devices SET decided_at = ? WHERE device_id = ?`, decided.Float64, id); err != nil {
			return err
		}
	}
	for _, q := range []string{
		`DELETE FROM link_refusals WHERE device_id = ? COLLATE NOCASE`,
		`DELETE FROM revoked_devices WHERE device_id = ? COLLATE NOCASE`,
		`DELETE FROM relay_seen WHERE sender_id = ? COLLATE NOCASE`,
		`DELETE FROM held_actions WHERE device_id = ? COLLATE NOCASE`,
		`DELETE FROM pending_devices WHERE device_id = ? COLLATE NOCASE`,
	} {
		if _, err := tx.Exec(q, id); err != nil {
			return err
		}
	}
	return nil
}
