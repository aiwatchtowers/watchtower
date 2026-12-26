package transport

import (
	"errors"
	"fmt"
)

// Transport errors (RC §7's mapping of the relay's error codes). Callers test
// them with errors.Is; implementations wrap them with their own detail.
var (
	// ErrTokenExpired: a Changes cursor is no longer kept or was never
	// issued; reset the zone's cursor to 0 and pull again (no login).
	ErrTokenExpired = errors.New("transport: change token expired")
	// ErrUnavailable: the transport cannot be reached or could not finish
	// the op yet; retry later.
	ErrUnavailable = errors.New("transport: unavailable")
	// ErrEntitlementInactive: the phone's subscription is not active.
	ErrEntitlementInactive = errors.New("transport: entitlement inactive")
	// ErrForbidden: this device may not touch that zone or attachment.
	ErrForbidden = errors.New("transport: forbidden")
	// ErrZoneForbidden: the relay refused this op's zone (FORBIDDEN), e.g. a
	// pairing slot promoted or expired there; it is ErrForbidden too. A
	// refusal of the device itself (UNAUTHENTICATED, attestation) is only
	// ErrForbidden.
	ErrZoneForbidden = fmt.Errorf("transport: zone forbidden: %w", ErrForbidden)
	// ErrHubQuota: the hub's data zone is over its quota.
	ErrHubQuota = errors.New("transport: hub quota exceeded")
	// ErrMailboxQuota: a mailbox or pairing zone is over its quota.
	ErrMailboxQuota = errors.New("transport: mailbox quota exceeded")
	// ErrRecordTooLarge: a record exceeds the transport's size limit.
	ErrRecordTooLarge = errors.New("transport: record too large")
	// ErrUnsupportedVersion: the server no longer speaks this protocol.
	ErrUnsupportedVersion = errors.New("transport: unsupported protocol version")
	// ErrUnsupportedZone: the zone has no place on this transport (a
	// pairing zone on CloudKit, where linking runs over shares).
	ErrUnsupportedZone = errors.New("transport: zone not supported on this transport")
	// ErrRateLimited: too many requests; back off.
	ErrRateLimited = errors.New("transport: rate limited")
	// ErrNotVouched: the relay has not admitted this hub (HUB_NOT_VOUCHED):
	// no phone holds it in a slot, so only its pairing zones are open to it.
	// Never a reason to register again; wait for a slot (Go hub design §7).
	ErrNotVouched = errors.New("transport: the relay has not admitted this hub")
	// ErrNoPushToken: the phone never registered a push token (send_alert's
	// NOT_FOUND); it gets no push until it opens Watchtower once.
	ErrNoPushToken = errors.New("transport: phone has no push token")
	// ErrPushOff: the relay has no push provider configured (send_alert's
	// UNSPECIFIED "not implemented").
	ErrPushOff = errors.New("transport: relay pushes are off")
	// ErrNotFound: a peer zone op named a member or device the relay does
	// not know there (NOT_FOUND).
	ErrNotFound = errors.New("transport: not found")
	// ErrInvalidTag: a DeleteByTag tag the relay does not take (CheckTag).
	ErrInvalidTag = errors.New("transport: invalid tag")
	// ErrWatchQueued: a zone subscription the transport only queued for its
	// next connect (it is disconnected). The zone is watched from then on,
	// but nothing was heard from the relay: no sign it is reachable.
	ErrWatchQueued = errors.New("transport: zone subscription queued for the next connect")
)
