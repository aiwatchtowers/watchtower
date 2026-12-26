// Package link is the hub side of linking a phone (Go hub spec §10, §12a;
// the Swift MobileLinkCenter, its CloudKit shares in cloudkit.go): the QR link code
// and its single-use nonce, the phone's hello sealed to hub_kx, the SAS v2
// four-digit code, the owner's confirmation, the device_grant keyboxes, the
// owner's grants and unlink with its epoch rotation. It is transport-neutral:
// the caller hands it hellos and publishes what Keyboxes returns.
//
// Keys are sealed only for a phone the owner confirmed under a code that was
// still valid at that moment (Review Focus 5): the decision, the link and the
// key columns are one transaction, and an unlink, a refusal or an expiry
// before it leaves no request to confirm; Keyboxes reads the linked phones
// and the epoch keys under the same lock as Unlink, so an unlinked phone
// never gets the epoch that shuts it out. Confirm takes the code the owner
// compared and refuses a request a newer or replayed hello replaced.
// Nothing here logs a name, a nonce or a key; log lines carry device ids,
// counts and classes only.
//
// For the runtime (Tasks 12, 14): HostInfo.Transports is announced as given,
// so the runtime pins it (HeadlessHost: ["relay"] on a headless host, never
// cloudkit there). Pairing over the hosted relay and the data zone's readers
// are in relay.go. Each hello is tried under up to KeptCodes nonces while the
// center's lock is held, so a flood of junk hellos is bounded only by that:
// the relay's rate limits stay in front of HandleHello.
package link

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"watchtower/internal/hub/identity"
	"watchtower/internal/hub/secure"
	"watchtower/internal/hub/state"
	"watchtower/internal/hub/wire"
)

// Grant is a per-phone decision the owner makes.
type Grant string

// The owner's grants. Start sessions counts only with typing allowed and the
// phone's own toggle on. Chat (the main AI chat from the phone, iPhone chat
// D9) is on by default; approving the chat's actions also needs
// permissions.
const (
	GrantTyping        Grant = "typing"
	GrantPermissions   Grant = "permissions"
	GrantStartSessions Grant = "start_sessions"
	GrantChat          Grant = "chat"
)

// Linking bounds, the Swift hub's values (spec §12a).
const (
	// KeptCodes: link_codes keeps this many, newest first.
	KeptCodes = 50
	// MaxNoncesPerCode: one code hands out at most this many confirm nonces,
	// across all phones; a further hello reads too_many_requests.
	MaxNoncesPerCode = 3
	// MaxRefusalsPerCode: refusals one code may publish on top of its nonces.
	MaxRefusalsPerCode = 10
	// MaxLinkRefusals: at most this many phones hold a refusal at once.
	MaxLinkRefusals = 50
	// MaxGrantRecords: the device_grant slice's room; linked phones are
	// never capped, the rest fill what is left.
	MaxGrantRecords = 20
	// RefusalLifetime: a refusal keybox is published this long.
	RefusalLifetime = 3600 * time.Second
	// RevokedLifetime: an unlinked phone's revoked keybox, D9.
	RevokedLifetime = 7 * 24 * time.Hour
)

// KindDeviceGrant is the slice kind every link change publishes.
const KindDeviceGrant = "device_grant"

var (
	// ErrHelloDropped: the hello is left unanswered — it opens under no kept
	// code, is malformed, or fails a check (signature, device id).
	ErrHelloDropped = errors.New("link: hello dropped")
	// ErrNoRequest: no link request waits for the device.
	ErrNoRequest = errors.New("link: no link request waits for the device")
	// ErrCodeChanged: the waiting request shows another code than the one
	// the owner confirmed (it was replaced); nothing changed, it waits.
	ErrCodeChanged = errors.New("link: the request's code changed")
	// ErrUnknownGrant: not one of the Grant values.
	ErrUnknownGrant = errors.New("link: unknown grant")
)

// HostInfo is what the hub tells phones about itself. Transports defaults to
// ["relay"] (a headless host: a phone without the relay cannot link it).
type HostInfo struct {
	Name          string
	Transports    []string
	RelayDeviceID string
	RelayAuthPub  string
}

// Config wires a Center. Clock defaults to time.Now; Publish (may be nil) is
// told the slice kinds a change touched.
type Config struct {
	Store   *state.Store
	Keys    *identity.Keyring
	Opener  *secure.Opener
	Host    HostInfo
	Clock   func() time.Time
	Publish func(kinds ...string)
	// CloudKit linking (cloudkit.go): the container the QR names (default
	// CloudKitContainer) and the sweep's grace (zero = DefaultSweep). The
	// Mac's iCloud user comes from the bridge (transport.CloudUser).
	Container string
	Sweep     Sweep
	// KeysInZone (nil = always) says whether device's keybox in the data zone
	// carries the epoch keys (Keyboxes; KeyboxesAll ignores it). The runtime
	// keeps them out for a phone that cannot read the relay's data zone. It
	// is called with the center's lock held, so it must not call the center.
	KeysInZone func(device string) bool
}

// Center is the hub's linking state machine. Its methods are safe for
// concurrent use; the decisions run one at a time.
type Center struct {
	st      *state.Store
	keys    *identity.Keyring
	opener  *secure.Opener
	host    HostInfo
	clock   func() time.Time
	publish func(kinds ...string)
	events  chan PairEvent

	// mu serialises the deciding methods and Keyboxes, so a confirm never
	// interleaves with an unlink or a refusal of the same phone, and a
	// keybox read never straddles an unlink's rotation.
	mu sync.Mutex
	// dirty: the locked section changed the device_grant slice (guarded by mu).
	dirty bool
	// onRevoke and revoked: the revoke seam (OnRevoke) and the devices the
	// locked section revoked, told from unlock (guarded by mu).
	onRevoke func(device string)
	revoked  []string
	// onTypingAsk and typingAsks: the typing-request seam (OnTypingRequest)
	// and the phones the locked section saw newly ask to type, told from
	// unlock (guarded by mu).
	onTypingAsk func(device, name string)
	typingAsks  []TypingAsk
	// onRelayID and relayNamed: the relay id seam (OnRelayIDNamed) and the
	// phones whose device record named a new relay id in the locked
	// section, told from unlock (guarded by mu).
	onRelayID  func(device string)
	relayNamed []string
	// onNotifs and notifsChanged: the notifications seam (OnNotificationsOffChanged)
	// and the phones whose stored notifications_off flipped in the locked
	// section, told from unlock (guarded by mu).
	onNotifs      func(device string)
	notifsChanged []string
	// keysInZone is Config.KeysInZone (nil = always).
	keysInZone func(device string) bool
	// beforeKeys is a test seam: run by Keyboxes between the device read
	// and the key read.
	beforeKeys func()

	// sealer seals the keyboxes written into pairing slots (relay.go).
	sealer *secure.Sealer
	// pairMu guards pairs, the pairing slots read over the hosted relay; it
	// is never held across a call that takes mu or does I/O.
	pairMu sync.Mutex
	pairs  map[string]*pairSlot
	// readersMu runs SyncReaders one at a time.
	readersMu sync.Mutex

	// CloudKit linking (cloudkit.go): the config, the share calls' state
	// (guarded by ck.mu) and the code an answering close retired, whose
	// late hellos read that close's refusal (guarded by mu).
	container string
	sweep     Sweep
	ck        ckState
	retired   retiredCode
	// issueSem lets one IssueCloudKit run at a time: the only lock held
	// across a bridge call (the public link has its one writer, setLink);
	// LinkUrgent and Sharing never take it. A one-slot channel rather than a
	// mutex: a second issue waiting on it is a durable block, so the tests can
	// see it waiting (synctest.Wait) instead of sleeping.
	issueSem chan struct{}
	// shareTimeout bounds every share call and a wait for the public-link
	// writer: ShareTimeout (tests shorten it).
	shareTimeout time.Duration
	// Test seams (cloudkit.go): beforeIssueStore runs before a CloudKit code
	// is stored (an error fails the store); afterSweep runs after a deferred
	// sweep returned, before its outcome is recorded; beforeStartRefusal
	// runs in CloseOnStart between its read of the own codes and the
	// refusal of the earlier run's requests.
	beforeIssueStore   func() error
	afterSweep         func()
	beforeStartRefusal func()
	// drawConfirm fills a confirm nonce (hello.go decideHello); nil is
	// crypto/rand. A test seam: it counts and names the draws.
	drawConfirm func([]byte) error
}

// NewCenter builds a Center over c.
func NewCenter(c Config) *Center {
	if c.Clock == nil {
		c.Clock = time.Now
	}
	if len(c.Host.Transports) == 0 {
		c.Host.Transports = []string{wire.TransportRelay}
	}
	c.Host.Transports = append([]string(nil), c.Host.Transports...)
	if c.Container == "" {
		c.Container = CloudKitContainer
	}
	if c.Sweep == (Sweep{}) {
		c.Sweep = DefaultSweep
	}
	return &Center{
		st: c.Store, keys: c.Keys, opener: c.Opener, host: c.Host, clock: c.Clock,
		publish: c.Publish, events: make(chan PairEvent, eventBuffer),
		sealer: secure.NewSealer(c.Keys), pairs: map[string]*pairSlot{},
		container: c.Container, sweep: c.Sweep, shareTimeout: ShareTimeout, keysInZone: c.KeysInZone,
		issueSem: make(chan struct{}, 1),
	}
}

// now is the clock in whole seconds, as the wire stamps it.
func (c *Center) now() time.Time { return c.clock().Truncate(time.Second).UTC() }

// changed marks the device_grant slice dirty; the deciding method publishes
// it from unlock, after c.mu is released, so a Publish callback may read
// Keyboxes or Grants synchronously. Call with c.mu held.
func (c *Center) changed() { c.dirty = true }

// unlock releases c.mu, then publishes what the locked section changed and
// tells the revoke seam about the devices it revoked.
func (c *Center) unlock() {
	dirty := c.dirty
	c.dirty = false
	revoked, onRevoke := c.revoked, c.onRevoke
	asks, onAsk := c.typingAsks, c.onTypingAsk
	named, onRelay := c.relayNamed, c.onRelayID
	flipped, onNotifs := c.notifsChanged, c.onNotifs
	c.revoked, c.typingAsks, c.relayNamed, c.notifsChanged = nil, nil, nil, nil
	c.mu.Unlock()
	if dirty && c.publish != nil {
		c.publish(KindDeviceGrant)
	}
	if onRevoke != nil {
		for _, d := range revoked {
			onRevoke(d)
		}
	}
	if onAsk != nil {
		for _, a := range asks {
			onAsk(a.DeviceID, a.Name)
		}
	}
	if onRelay != nil {
		for _, d := range named {
			onRelay(d)
		}
	}
	if onNotifs != nil {
		for _, d := range flipped {
			onNotifs(d)
		}
	}
}

// OnRelayIDNamed sets fn, called with a phone's device id (upper case) after
// a change commits in which its device record named a new relay id or took
// its stored id off another row (ApplyDeviceRecord): the readers and the
// account state are due again.
// Call it before the center is used.
func (c *Center) OnRelayIDNamed(fn func(device string)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.onRelayID = fn
}

// OnNotificationsOffChanged sets fn, called with a phone's device id (upper
// case) after a change commits in which its device record flipped the stored
// notifications_off. An identical record calls nothing. fn runs outside the
// center's lock. Call it before the center is used.
func (c *Center) OnNotificationsOffChanged(fn func(device string)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.onNotifs = fn
}

// TypingAsk is a linked phone that newly asks to type into sessions.
type TypingAsk struct {
	DeviceID string
	Name     string
}

// OnTypingRequest sets fn, called once per request after a change commits
// in which a linked phone, not allowed to type, newly asks to (PROJ-16,
// spec §10, OD-2): its device record turns the request on, or it links with
// the request on. The same request again, a phone already allowed, or a link
// with the owner's own choice of grants (ConfirmRequest) calls nothing. fn
// runs outside the center's lock, on the deciding call's goroutine; Desktop
// turns it into the macOS notice that asks the owner.
func (c *Center) OnTypingRequest(fn func(device, name string)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.onTypingAsk = fn
}

// OnRevoke sets fn, called with a phone's device id after a change that took
// its typing away commits: Allow(GrantTyping, false), Unlink of a linked
// phone, its own withdrawal, or a re-link the owner confirmed with typing off
// (PROJ-16: its held lines fail device_not_allowed at once). fn runs outside
// the center's lock, on the deciding call's goroutine.
func (c *Center) OnRevoke(fn func(device string)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.onRevoke = fn
}

// Unlink removes a linked phone and rotates the epoch in the same
// transaction (identity.RotateWith, reason unlink): its row, refusal, pending
// request, rollback marks and held actions go, and it gets a revoked row so
// its keybox reads revoked (no keys) for RevokedLifetime. A shared-scope
// phone marks the CloudKit participant sweep pending in the same
// transaction (bumping its epoch, so a sweep running meanwhile keeps the
// mark) and due at the next SweepShares pass, so its iCloud user leaves the
// shares even when nobody calls RemoveCloudKit. A phone that only
// waits for the owner is refused not_confirmed instead (it never had keys,
// nothing rotates). state.ErrNoDevice when neither.
func (c *Center) Unlink(device string) error { return c.unlink(device, nil) }

// unlink is Unlink with stands (nil: none) checked first in its transaction: a
// phone's farewell read under a link that no longer stands removes nothing and
// rotates nothing, and its error comes back wrapped.
func (c *Center) unlink(device string, stands func(*sql.Tx) error) error {
	c.mu.Lock()
	defer c.unlock()
	removed, shared := false, false
	err := c.keys.RotateWith(identity.ReasonUnlink, func(tx *sql.Tx) error {
		if stands != nil {
			if err := stands(tx); err != nil {
				return err
			}
		}
		var scope string
		if err := tx.QueryRow(`SELECT scope FROM devices WHERE device_id = ? COLLATE NOCASE`, device).Scan(&scope); err != nil &&
			!errors.Is(err, sql.ErrNoRows) {
			return err
		}
		ok, err := removeDevice(tx, device, c.now())
		if err != nil {
			return err
		}
		if !ok {
			return identity.ErrSkipRotation
		}
		removed = true
		if scope == wire.ScopeShared {
			shared = true
			return markSweepTx(tx)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("unlinking a phone: %w", err)
	}
	if removed {
		if shared {
			// Its participant goes at the next pass, as in Swift — after an
			// answer grace still running (up to Sweep.AnswerGrace): sweepSoon.
			c.sweepSoon()
		}
		log.Printf("hub link: phone %s unlinked, epoch rotated", strings.ToUpper(device))
		c.changed()
		c.revoked = append(c.revoked, device)
		return nil
	}
	var refused *pendingDevice
	err = c.st.WithTx(context.Background(), func(tx *sql.Tx) error {
		p, ok, err := pendingTx(tx, device)
		if err != nil || !ok {
			return err
		}
		refused = &p
		return refusePending(tx, p, wire.RefusedNotConfirmed, c.now())
	})
	if err != nil {
		return fmt.Errorf("unlinking a waiting phone: %w", err)
	}
	if refused == nil {
		return state.ErrNoDevice
	}
	c.refusedEvent(*refused, wire.RefusedNotConfirmed)
	return nil
}

// grantColumns maps a Grant to its devices column.
var grantColumns = map[Grant]string{
	GrantTyping:        "typing_allowed",
	GrantPermissions:   "permissions_allowed",
	GrantStartSessions: "start_sessions_granted",
	GrantChat:          "chat_allowed",
}

// Allow sets or revokes one of a linked phone's grants and stamps decided_at.
// ErrUnknownGrant for another value, state.ErrNoDevice when not linked.
func (c *Center) Allow(device string, g Grant, on bool) error {
	col, ok := grantColumns[g]
	if !ok {
		return fmt.Errorf("%w: %q", ErrUnknownGrant, g)
	}
	c.mu.Lock()
	defer c.unlock()
	err := c.st.WithTx(context.Background(), func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE devices SET `+col+` = ?, decided_at = ? WHERE device_id = ? COLLATE NOCASE`,
			on, secs(c.now()), device)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return state.ErrNoDevice
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("setting a grant: %w", err)
	}
	c.changed()
	if g == GrantTyping && !on {
		c.revoked = append(c.revoked, device)
	}
	return nil
}

// Sweep is the per-cycle housekeeping: every request still waiting under a
// code that expired is refused expired_code (the Swift expiry close), and
// refusals and revoked rows past their lifetime are forgotten.
func (c *Center) Sweep() error {
	c.mu.Lock()
	defer c.unlock()
	now := c.now()
	var (
		refused []pendingDevice
		forgot  int64 // refusals forgotten
	)
	err := c.st.WithTx(context.Background(), func(tx *sql.Tx) error {
		all, err := pendingDevicesTx(tx)
		if err != nil {
			return err
		}
		for _, p := range all {
			code, ok, err := linkCodeTx(tx, p.linkNonce)
			if err != nil {
				return err
			}
			if ok && !code.exp.Before(now) {
				continue
			}
			if err := refusePending(tx, p, wire.RefusedExpiredCode, now); err != nil {
				return err
			}
			refused = append(refused, p)
		}
		res, err := tx.Exec(`DELETE FROM link_refusals WHERE at < ?`, secs(now.Add(-RefusalLifetime)))
		if err != nil {
			return err
		}
		forgot, err = res.RowsAffected()
		if err != nil {
			return err
		}
		_, err = tx.Exec(`DELETE FROM revoked_devices WHERE removed_at <= ?`, secs(now.Add(-RevokedLifetime)))
		return err
	})
	if err != nil {
		return fmt.Errorf("sweeping link state: %w", err)
	}
	for _, p := range refused {
		c.refusedEvent(p, wire.RefusedExpiredCode)
	}
	if len(refused) > 0 {
		log.Printf("hub link: %d waiting requests refused at their code's expiry", len(refused))
	}
	if forgot > 0 {
		// A re-linked phone's refusal gone: its linked keybox is back now.
		c.changed()
	}
	return nil
}

func (c *Center) refusedEvent(p pendingDevice, reason string) {
	c.emit(PairEvent{Kind: EventRefused, DeviceID: p.deviceID, Name: p.name, Reason: reason, Nonce: p.linkNonce})
	c.changed()
}

// removeDevice deletes a linked phone with everything keyed on it and writes
// its revoked row (when it has an agreement key), in tx; false when no phone
// is linked under that id (any case).
func removeDevice(tx *sql.Tx, device string, at time.Time) (bool, error) {
	var (
		id, name, scope string
		agreement       []byte
	)
	err := tx.QueryRow(`SELECT device_id, name, scope, agreement_key FROM devices WHERE device_id = ? COLLATE NOCASE`, device).
		Scan(&id, &name, &scope, &agreement)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for _, q := range []string{
		`DELETE FROM devices WHERE device_id = ? COLLATE NOCASE`,
		`DELETE FROM link_refusals WHERE device_id = ? COLLATE NOCASE`,
		`DELETE FROM pending_devices WHERE device_id = ? COLLATE NOCASE`,
		`DELETE FROM revoked_devices WHERE device_id = ? COLLATE NOCASE`,
		`DELETE FROM relay_seen WHERE sender_id = ? COLLATE NOCASE`,
		`DELETE FROM held_actions WHERE device_id = ? COLLATE NOCASE`,
	} {
		if _, err := tx.Exec(q, device); err != nil {
			return false, err
		}
	}
	// The offer went with the row; its per-epoch relay keys go too.
	if err := state.ClearDeviceKX(tx, device); err != nil {
		return false, err
	}
	if err := state.ForgetRelaySlotTx(tx, device); err != nil {
		return false, err
	}
	if agreement != nil {
		if _, err := tx.Exec(`INSERT INTO revoked_devices (device_id, name, scope, agreement_key, removed_at) VALUES (?, ?, ?, ?, ?)`,
			strings.ToUpper(id), name, scope, agreement, secs(at)); err != nil {
			return false, err
		}
	}
	return true, nil
}

// Times are REAL seconds since 1970, as the Swift hub stores them.

func secs(t time.Time) float64 { return float64(t.UnixNano()) / 1e9 }

func fromReal(f float64) time.Time {
	return time.Unix(0, int64(f*1e9)).UTC().Round(time.Microsecond)
}
