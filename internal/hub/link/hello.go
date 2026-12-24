package link

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
	"unicode"

	"watchtower/internal/hub/secure"
	"watchtower/internal/hub/state"
	"watchtower/internal/hub/wire"
)

// Pending is what a hello led to. A waiting request has Code (the four-digit
// code both screens show); a refused hello has Refused (a wire.Refused*
// value) and Unanswered when no refusal keybox is written (the caps are
// reached, or the phone is linked already and keeps its link). Neither is set
// when the hello changes nothing (the linked phone re-sent the code it used).
type Pending struct {
	DeviceID string
	Name     string
	Code     string
	// Request names the waiting request (RequestID of its confirm nonce);
	// Nonce is the link code it came in under (PendingLinks only).
	Request    string
	Nonce      string
	ReceivedAt time.Time
	Refused    string
	Unanswered bool
}

// RequestID names one waiting link request for the owner's confirm: a short
// hash of its confirm nonce, which a replacement request draws anew, so a
// confirm naming it is bound to the request the owner was shown even when
// a replacement drew the same four-digit code. It never reveals the nonce.
func RequestID(confirmNonce []byte) string {
	h := sha256.New()
	h.Write([]byte("watchtower link request v1\x00"))
	h.Write(confirmNonce)
	return hex.EncodeToString(h.Sum(nil)[:8])
}

// openedHello is a hello opened and checked.
type openedHello struct {
	hello     wire.DeviceHello
	device    string
	code      linkCode
	linkNonce []byte
	sigPub    ed25519.PublicKey
	kxPub     *ecdh.PublicKey
	relayID   string
	sender    secure.ID
}

// HandleHello decides one phone hello (spec §2.3, F4): it opens it under each
// kept code's nonce, newest first, checks its signature and that its device
// id is its signing key's hash (D7), then decides the code without
// consuming it. A refused code is answered with a refusal keybox sealed to
// the hello's key (F5), within MaxRefusalsPerCode and MaxLinkRefusals; a valid
// one waits for the owner with a fresh confirm nonce (SAS v2: drawn only after
// the hello was accepted). Each code draws at most MaxNoncesPerCode nonces,
// a re-sent unchanged hello draws none. ErrHelloDropped when the hello is
// left unanswered (no kept code opens it, or a check fails). zone is the
// zone the hello was read from: a pairing zone on the hosted relay, or the
// shared RelayZone on CloudKit (HandleCloudKitHello, which checks the
// shares first and calls decideHello itself).
func (c *Center) HandleHello(zone, wireName string, env []byte) (Pending, error) {
	opened, err := c.openHello(zone, wireName, env)
	if err != nil {
		return Pending{}, err
	}
	return c.decideHello(opened, "", true)
}

// decideHello is HandleHello after the hello opened: user is the iCloud
// user the request is bound to on CloudKit ("" elsewhere), kept with it so
// the participant sweep spares a linked shared phone's user. slot is the
// route: true for a hello read from a relay pairing slot (HandleHello). A
// saved slot request gets a pending entry in hub_meta relay_slot_links
// (state.MarkRelaySlotRequestTx), one from CloudKit clears it. The entry is
// marked (proven) only when the hello proves the relay id it names (#2387,
// slotRelayIDProof, checked for slot hellos only): only a marked request
// links as a Relay link (the switcher's relay-link candidate; a proven id
// also takes the id from a row that only claims it, linkPending), and only
// its sas event says OverRelay. An unproven slot hello (an older phone's, a
// proof of another id, no relay id) waits and links over the slot, keeping
// a named id as an unproven claim. Route and mark are compared apart
// (savePending), so neither a route change nor a gained or lost proof is an
// unchanged re-send. A code an answering CloudKit close retired reads that
// close's refusal (retired), not expired_code.
func (c *Center) decideHello(opened openedHello, user string, slot bool) (Pending, error) {
	proven, unproven := false, ""
	if slot {
		unproven = slotRelayIDProof(c.keys.HubID(), opened.sender, opened.hello)
		proven = unproven == ""
	}
	c.mu.Lock()
	defer c.unlock()
	payload := opened.hello.Device
	now := c.now()
	out := Pending{DeviceID: opened.device, Name: displayName(payload.Name), ReceivedAt: now}
	// SAS v2: the confirm nonce is drawn only now, after the hello (and the
	// keys it commits to) was opened and checked, so keys ground offline
	// against any guessed nonce cannot reproduce another phone's code.
	confirm := make([]byte, secure.ConfirmNonceLength)
	if err := c.readConfirm(confirm); err != nil {
		return Pending{}, fmt.Errorf("link: random: %w", err)
	}
	defer clear(confirm)
	sas := secure.SAS(c.keys.HubID(), opened.linkNonce, c.keys.Signer().Public().(ed25519.PublicKey),
		c.keys.Agreement().PublicKey(), opened.sigPub, opened.kxPub, confirm)
	request := pendingDevice{
		deviceID: opened.device, name: out.Name, model: phoneText(payload.Model), appVersion: phoneText(payload.AppVersion), scope: payload.Scope,
		signingKey: opened.sigPub, agreementKey: opened.kxPub.Bytes(), linkNonce: opened.code.nonce,
		sas: sas, confirmNonce: append([]byte(nil), confirm...), receivedAt: now,
		typingRequested: payload.TypingRequested, startSessions: payload.StartSessions,
		relayDeviceID: opened.relayID, userRecordName: user,
	}
	waiting := false
	var (
		grants       PhoneGrants
		linkedBefore bool
	)
	err := c.st.WithTx(context.Background(), func(tx *sql.Tx) error {
		code, ok, err := linkCodeTx(tx, opened.code.nonce)
		if err != nil {
			return err
		}
		switch d, reason := decide(code, ok, opened.device, now); d {
		case decisionUsedByThisDevice:
			return nil
		case decisionRefused:
			if reason == wire.RefusedExpiredCode && c.retired.nonce != "" && c.retired.nonce == opened.code.nonce {
				reason = c.retired.reason
			}
			out.Refused = reason
			answered, err := refuseHello(tx, request, reason, opened.code.nonce, now)
			out.Unanswered = !answered
			return err
		case decisionValid:
		}
		saved, err := savePending(tx, request, slot, proven)
		if err != nil {
			return err
		}
		switch saved {
		case pendingUnchanged:
			stored, _, err := pendingTx(tx, opened.device)
			out.Code, out.ReceivedAt, out.Request = stored.sas, stored.receivedAt, RequestID(stored.confirmNonce)
			return err
		case pendingCapped:
			out.Refused = wire.RefusedTooManyRequests
			answered, err := refuseHello(tx, request, wire.RefusedTooManyRequests, opened.code.nonce, now)
			out.Unanswered = !answered
			return err
		case pendingSaved:
			if err := state.MarkRelaySlotRequestTx(tx, opened.device, opened.code.nonce, slot, proven); err != nil {
				return err
			}
		}
		if grants, linkedBefore, err = startGrantsTx(tx, opened.device); err != nil {
			return err
		}
		out.Code, out.Request, waiting = sas, RequestID(confirm), true
		return nil
	})
	if err != nil {
		return Pending{}, fmt.Errorf("link: deciding a hello: %w", err)
	}
	switch {
	case waiting:
		log.Printf("hub link: link request from phone %s waits for the owner", out.DeviceID)
		if slot && !proven {
			log.Printf("hub link: slot request of %s proves no relay id (%s): not a Relay link", out.DeviceID, unproven)
		}
		c.emit(PairEvent{Kind: EventSAS, DeviceID: out.DeviceID, Name: out.Name, Code: out.Code, Request: out.Request,
			OverRelay: proven, Nonce: opened.code.nonce, TypingRequested: request.typingRequested,
			Grants: grants, LinkedBefore: linkedBefore})
		c.changed()
	case out.Refused != "" && out.Unanswered:
		log.Printf("hub link: hello from phone %s refused (%s), unanswered", out.DeviceID, out.Refused)
	case out.Refused != "":
		log.Printf("hub link: hello from phone %s refused (%s)", out.DeviceID, out.Refused)
		c.emit(PairEvent{Kind: EventRefused, DeviceID: out.DeviceID, Name: out.Name, Reason: out.Refused,
			Nonce: opened.code.nonce})
		c.changed()
	}
	return out, nil
}

// readConfirm fills b with a fresh confirm nonce.
func (c *Center) readConfirm(b []byte) error {
	if c.drawConfirm != nil {
		return c.drawConfirm(b)
	}
	_, err := rand.Read(b)
	return err
}

// openHello opens env under each kept code's nonce and checks it; every
// failure is ErrHelloDropped, logged by device id or wire name only.
func (c *Center) openHello(zone, wireName string, env []byte) (openedHello, error) {
	codes, err := c.keptCodes()
	if err != nil {
		return openedHello{}, err
	}
	for _, code := range codes {
		nonce, err := base64.RawURLEncoding.DecodeString(code.nonce)
		if err != nil {
			continue
		}
		h, f, err := c.opener.Hello(zone, wireName, env, nonce)
		if errors.Is(err, secure.ErrAuthenticationFailed) {
			continue // sealed under another kept code's nonce
		}
		if err != nil {
			log.Printf("hub link: hello %s malformed (%v): dropped", safeName(wireName), errorClass(err))
			return openedHello{}, fmt.Errorf("%w: malformed", ErrHelloDropped)
		}
		return c.checkHello(wireName, env, h, f, code, nonce)
	}
	log.Printf("hub link: hello %s opens under none of the %d kept codes: dropped", safeName(wireName), len(codes))
	return openedHello{}, fmt.Errorf("%w: no kept code", ErrHelloDropped)
}

// checkHello decodes the payload and checks the keys, the signature with the
// enclosed signing key, and that the payload's device id, the header's
// sender and the record name all are that key's hash.
func (c *Center) checkHello(wireName string, env []byte, h secure.Header, f secure.InnerFrame, code linkCode, nonce []byte) (openedHello, error) {
	drop := func(why string) (openedHello, error) {
		log.Printf("hub link: hello %s %s: dropped", safeName(wireName), why)
		return openedHello{}, fmt.Errorf("%w: %s", ErrHelloDropped, why)
	}
	var hello wire.DeviceHello
	if err := json.Unmarshal(f.Payload, &hello); err != nil {
		return drop("has an undecodable payload")
	}
	sig, err1 := keyBytes(hello.SigningKey)
	kx, err2 := keyBytes(hello.AgreementKey)
	if err1 != nil || err2 != nil {
		return drop("has unusable keys")
	}
	kxPub, err := ecdh.X25519().NewPublicKey(kx)
	if err != nil {
		return drop("has unusable keys")
	}
	// A key ECDH refuses (a low-order point) could never carry a keybox or a relay key.
	shared, err := c.keys.Agreement().ECDH(kxPub)
	clear(shared)
	if err != nil {
		return drop("has unusable keys")
	}
	sigPub := ed25519.PublicKey(sig)
	if _, _, err := secure.OpenHPKE(env, secure.ClassHello, c.keys.Agreement(), secure.HelloInfo(h.Hub, nonce),
		secure.Context{Zone: secure.ZoneRelay, WireName: wireName}, sigPub); err != nil {
		return drop("is not signed by its own key")
	}
	id := secure.DeviceID(sigPub)
	if named, err := secure.ParseID(hello.Device.DeviceID); err != nil || named != id || h.Sender != id ||
		wireName != "hello-"+id.String() {
		return drop("names a device id that is not its signing key's")
	}
	if hello.Device.Scope != wire.ScopePrivate && hello.Device.Scope != wire.ScopeShared {
		return drop("has an unknown scope")
	}
	if hello.RelayDeviceID != "" && !validRelayDeviceID(hello.RelayDeviceID) {
		return drop("has an unusable relay device id")
	}
	return openedHello{hello: hello, device: id.String(), code: code, linkNonce: nonce, sigPub: sigPub, kxPub: kxPub,
		relayID: hello.RelayDeviceID, sender: id}, nil
}

// relayDeviceIDLength is the length of a hosted-relay device id: unpadded
// base32 of a SHA-256 digest.
const relayDeviceIDLength = 52

// validRelayDeviceID: lower-case unpadded base32 of 32 bytes, as the relay
// derives device ids (identity.RelayDeviceID).
func validRelayDeviceID(s string) bool {
	if len(s) != relayDeviceIDLength {
		return false
	}
	for _, r := range s {
		if (r < 'a' || r > 'z') && (r < '2' || r > '7') {
			return false
		}
	}
	return true
}

// keyBytes is a public key from the hello: base64url of exactly 32 bytes.
func keyBytes(text string) ([]byte, error) {
	b, err := base64.RawURLEncoding.DecodeString(text)
	if err != nil || len(b) != 32 {
		return nil, errors.New("not a 32-byte key")
	}
	return b, nil
}

// safeName is a hello record name for the log: "hello-<uuid>" only, so a
// crafted name never carries text into it.
func safeName(wireName string) string {
	if rest, ok := strings.CutPrefix(wireName, "hello-"); ok {
		if id, err := secure.ParseID(rest); err == nil {
			return "hello-" + id.String()
		}
	}
	return "(unnamed)"
}

// errorClass is the sentinel an open failed with, never its text.
func errorClass(err error) string {
	for _, s := range []error{secure.ErrWrongHub, secure.ErrWrongSender, secure.ErrNameMismatch, secure.ErrWrongClass,
		secure.ErrSignatureMissing, secure.ErrFrameMalformed, secure.ErrLengthMismatch, secure.ErrTooShort,
		secure.ErrBadMagic, secure.ErrUnsupportedVersion, secure.ErrUnsupportedSuite, secure.ErrUnknownClass} {
		if errors.Is(err, s) {
			return strings.TrimPrefix(s.Error(), "secure: ")
		}
	}
	return "other"
}

// displayName is a hello's device name as the hub shows it (the Swift
// MobileLinkCenter.displayName): control and format characters dropped
// except the emoji joiner, line breaks and whitespace controls a space, runs
// of whitespace one space, trimmed, at most wire.MaxMacNameLength grapheme
// clusters (wire.ClipMacName), "iPhone" when nothing is left.
func displayName(raw string) string {
	if clean := phoneText(raw); clean != "" {
		return clean
	}
	return "iPhone"
}

// phoneText is a phone-supplied label (its name, model, app version) made
// safe to show on the Mac: line and paragraph separators and control
// whitespace become spaces, other control and format characters (bidi
// overrides) are dropped except the emoji joiner, runs of space collapse,
// and it is clipped as a Mac name is. It may come back empty.
func phoneText(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		switch {
		case unicode.In(r, unicode.Zl, unicode.Zp):
			b.WriteRune(' ')
		case unicode.Is(unicode.Cc, r):
			if unicode.IsSpace(r) {
				b.WriteRune(' ')
			}
		case unicode.Is(unicode.Cf, r):
			if r == '‍' {
				b.WriteRune(r)
			}
		default:
			b.WriteRune(r)
		}
	}
	words := strings.Join(strings.Fields(b.String()), " ")
	return strings.TrimSpace(wire.ClipMacName(words))
}

// pendingDevice is one pending_devices row.
type pendingDevice struct {
	deviceID, name, model, scope string
	appVersion                   string
	signingKey, agreementKey     []byte
	linkNonce, sas               string
	confirmNonce                 []byte
	receivedAt                   time.Time
	typingRequested              bool
	startSessions                bool
	// relayDeviceID is the phone's hosted-relay device id from its hello, or "".
	relayDeviceID string
	// relayProven: the slot hello proved relayDeviceID (#2387). Not a column:
	// the confirm reads it from the request's relay_slot_links entry.
	relayProven bool
	// userRecordName is the iCloud user a CloudKit request is bound to, or "".
	userRecordName string
}

const pendingColumns = `device_id, name, model, scope, signing_key, agreement_key, link_nonce, sas,
	confirm_nonce, received_at, typing_requested, start_sessions, relay_device_id, user_record_name, app_version`

// scanPending reads a row; ok is false for a row missing a key column or the
// confirm nonce (a request from before SAS v2 is never offered for a link).
func scanPending(r interface{ Scan(...any) error }) (pendingDevice, bool, error) {
	var (
		p                  pendingDevice
		name, model, scope sql.NullString
		nonce, sas         sql.NullString
		relayID, user      sql.NullString
		version            sql.NullString
		received           sql.NullFloat64
	)
	if err := r.Scan(&p.deviceID, &name, &model, &scope, &p.signingKey, &p.agreementKey, &nonce, &sas,
		&p.confirmNonce, &received, &p.typingRequested, &p.startSessions, &relayID, &user, &version); err != nil {
		return pendingDevice{}, false, err
	}
	if p.signingKey == nil || p.agreementKey == nil || !nonce.Valid || !sas.Valid || p.confirmNonce == nil || !received.Valid {
		return pendingDevice{}, false, nil
	}
	p.name, p.model, p.scope, p.appVersion = name.String, model.String, scope.String, version.String
	if p.scope == "" {
		p.scope = wire.ScopePrivate
	}
	p.linkNonce, p.sas, p.receivedAt = nonce.String, sas.String, fromReal(received.Float64)
	p.relayDeviceID, p.userRecordName = relayID.String, user.String
	return p, true, nil
}

func pendingTx(tx *sql.Tx, device string) (pendingDevice, bool, error) {
	p, ok, err := scanPending(tx.QueryRow(`SELECT `+pendingColumns+` FROM pending_devices WHERE device_id = ? COLLATE NOCASE`, device))
	if errors.Is(err, sql.ErrNoRows) {
		return pendingDevice{}, false, nil
	}
	return p, ok, err
}

// pendingDevicesTx lists the usable requests, oldest first.
func pendingDevicesTx(tx *sql.Tx) ([]pendingDevice, error) {
	rows, err := tx.Query(`SELECT ` + pendingColumns + ` FROM pending_devices ORDER BY received_at, device_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []pendingDevice
	for rows.Next() {
		p, ok, err := scanPending(rows)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, p)
		}
	}
	return out, rows.Err()
}

// PendingLinks lists the requests waiting for the owner, oldest first, with
// the code each shows.
func (c *Center) PendingLinks() ([]Pending, error) {
	var list []pendingDevice
	err := c.st.ReadTx(context.Background(), func(tx *sql.Tx) error {
		var err error
		list, err = pendingDevicesTx(tx)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("link: reading the requests: %w", err)
	}
	out := make([]Pending, 0, len(list))
	for _, p := range list {
		out = append(out, Pending{DeviceID: strings.ToUpper(p.deviceID), Name: p.name, Code: p.sas,
			Request: RequestID(p.confirmNonce), Nonce: p.linkNonce, ReceivedAt: p.receivedAt})
	}
	return out, nil
}

type pendingSave int

const (
	pendingSaved pendingSave = iota
	// pendingUnchanged: the same device waits with the same code and keys.
	pendingUnchanged
	// pendingCapped: the code's nonces are spent (or the code is gone).
	pendingCapped
)

// savePending stores p, drawing one of its code's confirm nonces (the Swift
// savePendingDevice): the same device with the same code, keys, relay device
// id, route (slot: through a relay pairing slot, else CloudKit; the
// request's entry in hub_meta relay_slot_links) and mark (proven: a slot
// hello that proved its relay id, #2387) is unchanged and draws none; any
// other hello for the code — a new device, or a known one under new keys,
// another relay id, the other route or a gained or lost proof — draws one
// and replaces that
// device's request, until the code has drawn MaxNoncesPerCode. A route that
// cannot be read (an undecodable relay_slot_links) counts as changed. A
// route change past the cap removes the superseded request and its mark, so
// the phone reads the refusal and nothing of the old route can be confirmed.
func savePending(tx *sql.Tx, p pendingDevice, slot, proven bool) (pendingSave, error) {
	rerouted := false
	if stored, ok, err := pendingTx(tx, p.deviceID); err != nil {
		return 0, err
	} else if ok && stored.linkNonce == p.linkNonce && bytes.Equal(stored.signingKey, p.signingKey) &&
		bytes.Equal(stored.agreementKey, p.agreementKey) && stored.relayDeviceID == p.relayDeviceID {
		storedSlot, storedProven, err := state.RelaySlotPendingTx(tx, p.deviceID, stored.linkNonce)
		switch {
		case errors.Is(err, state.ErrRelaySlotLinksUndecodable):
			rerouted = true // the route is unknown: replace, never keep
		case err != nil:
			return 0, err
		case storedSlot == slot && storedProven == proven:
			return pendingUnchanged, nil
		default:
			rerouted = true
		}
	}
	drawn, err := drawAnswer(tx, p.linkNonce, MaxNoncesPerCode)
	if err != nil {
		return 0, err
	}
	if !drawn {
		if rerouted {
			if _, err := tx.Exec(`DELETE FROM pending_devices WHERE device_id = ? COLLATE NOCASE`, p.deviceID); err != nil {
				return 0, err
			}
			if err := state.MarkRelaySlotRequestTx(tx, p.deviceID, "", false, false); err != nil {
				return 0, err
			}
		}
		return pendingCapped, nil
	}
	if _, err := tx.Exec(`DELETE FROM pending_devices WHERE device_id = ? COLLATE NOCASE`, p.deviceID); err != nil {
		return 0, err
	}
	_, err = tx.Exec(`INSERT INTO pending_devices (`+pendingColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		strings.ToUpper(p.deviceID), p.name, p.model, p.scope, p.signingKey, p.agreementKey, p.linkNonce, p.sas,
		p.confirmNonce, secs(p.receivedAt), p.typingRequested, p.startSessions, nullText(p.relayDeviceID), p.userRecordName, nullText(p.appVersion))
	return pendingSaved, err
}

// drawAnswer takes one of the code's answers (confirm nonces and refusals
// share link_codes.confirm_nonces_drawn) while fewer than max were drawn.
func drawAnswer(tx *sql.Tx, nonce string, limit int) (bool, error) {
	res, err := tx.Exec(`UPDATE link_codes SET confirm_nonces_drawn = confirm_nonces_drawn + 1
		WHERE nonce = ? AND confirm_nonces_drawn < ?`, nonce, limit)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// refuseHello stores the refusal of a hello under the code codeNonce within
// the flood bounds (the Swift saveBoundedLinkRefusal): a linked phone keeps
// its link (nothing written); a phone that already has a refusal is
// rewritten in place; a new one draws from the code's answers up to
// MaxNoncesPerCode + MaxRefusalsPerCode, and only while fewer than
// MaxLinkRefusals unexpired refusals exist. A code no longer kept has no
// counter: only the total cap applies. false: nothing written.
func refuseHello(tx *sql.Tx, p pendingDevice, reason, codeNonce string, now time.Time) (bool, error) {
	if linked, err := isLinked(tx, p.deviceID); err != nil || linked {
		return false, err
	}
	if _, err := tx.Exec(`DELETE FROM link_refusals WHERE at < ?`, secs(now.Add(-RefusalLifetime))); err != nil {
		return false, err
	}
	var known bool
	if err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM link_refusals WHERE device_id = ? COLLATE NOCASE)`, p.deviceID).
		Scan(&known); err != nil {
		return false, err
	}
	if !known {
		var count int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM link_refusals`).Scan(&count); err != nil {
			return false, err
		}
		if count >= MaxLinkRefusals {
			return false, nil
		}
		if _, kept, err := linkCodeTx(tx, codeNonce); err != nil {
			return false, err
		} else if kept {
			drawn, err := drawAnswer(tx, codeNonce, MaxNoncesPerCode+MaxRefusalsPerCode)
			if err != nil || !drawn {
				return false, err
			}
		}
	}
	return true, saveRefusal(tx, p, reason, now)
}

// refusePending refuses a waiting request (the owner's Refuse, an unlink, an
// expiry, another phone's link) and removes it. A phone the hub still lists
// as linked (a re-link: it ended its own link) gets the refusal too, which
// Keyboxes shows in place of its linked row for RefusalLifetime; its link on
// the hub stays. Not bounded: the request already drew its answer.
func refusePending(tx *sql.Tx, p pendingDevice, reason string, now time.Time) error {
	if err := saveRefusal(tx, p, reason, now); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM pending_devices WHERE device_id = ? COLLATE NOCASE`, p.deviceID); err != nil {
		return err
	}
	// Only the request's slot mark: a linked phone's own link stays.
	return state.MarkRelaySlotRequestTx(tx, p.deviceID, "", false, false)
}

// saveRefusal upserts the phone's one refusal row with the key its keybox is
// sealed to.
func saveRefusal(tx *sql.Tx, p pendingDevice, reason string, at time.Time) error {
	if _, err := tx.Exec(`DELETE FROM link_refusals WHERE device_id = ? COLLATE NOCASE`, p.deviceID); err != nil {
		return err
	}
	_, err := tx.Exec(`INSERT INTO link_refusals (device_id, name, scope, reason, at, agreement_key) VALUES (?, ?, ?, ?, ?, ?)`,
		strings.ToUpper(p.deviceID), p.name, p.scope, reason, secs(at), p.agreementKey)
	return err
}

func isLinked(tx *sql.Tx, device string) (bool, error) {
	var linked bool
	err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM devices WHERE device_id = ? COLLATE NOCASE)`, device).Scan(&linked)
	return linked, err
}

// nullText stores "" as NULL.
func nullText(s string) any {
	if s == "" {
		return nil
	}
	return s
}
