package link

import "time"

// Pairing event kinds, in the order a pairing sees them (`hub pair --json
// --stream`): the QR, waiting for a phone, the four-digit code, then linked
// or refused.
const (
	EventQR      = "qr"
	EventWaiting = "waiting"
	EventSAS     = "sas"
	EventLinked  = "linked"
	EventRefused = "refused"
)

// eventBuffer is how many events wait for a reader; a full buffer drops the
// newest (the state is in the sidecar, the events only narrate it).
const eventBuffer = 64

// PairEvent is one step of a pairing. URL and ExpiresAt are the QR's (qr);
// DeviceID and Name the phone's (sas, linked, refused); Code the four-digit
// code (sas); Reason a wire.Refused* value (refused). OverRelay (sas): the
// hello came through a Relay pairing slot and names the phone's relay
// device id, with no iCloud user behind it (a slot hello without a relay
// id, and every CloudKit hello, is false).
// MovesToRelay (sas) is the runtime's, never the center's: confirming this
// phone moves the hub from iCloud to Relay and cuts off iCloud phones
// (hubRuntime.movesToRelay).
type PairEvent struct {
	Kind         string
	URL          string
	ExpiresAt    time.Time
	DeviceID     string
	Name         string
	Code         string
	Reason       string
	Request      string // sas: the waiting request's RequestID
	OverRelay    bool
	MovesToRelay bool
	// TypingRequested (sas): the phone's hello asks to type into sessions.
	TypingRequested bool
	// Grants (sas) is what the phone may do unless the owner changes it
	// before Link, LinkedBefore whether the hub has a row for the phone:
	// its stored grants, or a new phone's chat alone (startGrantsTx).
	Grants       PhoneGrants
	LinkedBefore bool
	// Nonce is the link code the event is about: the code issued (qr,
	// waiting) or the one the phone's hello came in under (sas, linked,
	// refused). Token is the pairing stream that asked for that code (qr and
	// waiting only; "" when none did): the control socket shows a code's
	// events only to that stream.
	Nonce, Token string
}

// Events is the pairing narration; one reader at a time.
func (c *Center) Events() <-chan PairEvent { return c.events }

func (c *Center) emit(ev PairEvent) {
	select {
	case c.events <- ev:
	default: // no reader keeps up: the sidecar holds the state anyway
	}
}
