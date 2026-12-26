// Package memfake is the in-memory transport the hub's tests run on, in two
// kinds with one record model (the relay sim's FakeCloudKit, carried over):
//
//   - relay: a record's RecordSeq is the zone's change counter at its last
//     write (the hosted relay's record_seq = server_seq);
//   - cloudkit: a record's RecordSeq stands for a CloudKit change tag — opaque,
//     unique, unordered and never equal to a Changes cursor — so code that
//     compares a record's version with a cursor, or orders versions, fails on
//     this kind.
//
// Both keep last-version records, tombstones in the change feed, conditional
// writes with the current record on conflict, pages of PageLimit changes and a
// zone event per change. One Fake is shared by the hub (the Transport methods)
// and the phone (Write, plus Changes/Delete).
//
// A Fake is one device's view of the store: New's is DefaultDeviceID, and As
// gives another device's view of the same store, with its own identity and
// its own Events. Peer zones (transport.PeerZone) keep the hosted relay's
// access rules for that identity (see PeerZones); every other zone is open
// to every view, as it always was. SavedAt and RelayNow come from the relay
// clock (SetRelayNow; the clock New takes by default); on KindCloudKit they
// stay zero and PeerZones answers transport.ErrUnsupportedZone.
package memfake

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/proto"

	"watchtower/internal/hub/secure"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/relay/relayv1"
)

// PageLimit is the most changes one Changes call returns (the hub's batch limit).
const PageLimit = 200

// PageBytes caps the envelope bytes of one Changes page (the relay's 4 MiB);
// a page always holds at least one record.
const PageBytes = 4 << 20

// eventBuffer is the Events channel's capacity. Like the relay's Go client the
// fake never drops an event: beyond the buffer, events wait in a queue that a
// pump goroutine delivers in order, a zone event folding into one already
// waiting for the same zone, controls and errors each kept.
const eventBuffer = 256

// The op names FailNext takes.
var failOps = []string{"save", "delete", "changes", "download", "delete_by_tag"}

// DefaultDeviceID is the identity of the Fake New returns: the device a test
// that never calls As acts as.
const DefaultDeviceID = "memfake-hub"

// inviteTTL is how long an InvitePeerHost token lives on the relay clock.
const inviteTTL = 15 * time.Minute

// maxOpenInvites is how many unexpired invite tokens one peer zone keeps at
// most (the relay's MAX_OPEN_INVITES).
const maxOpenInvites = 16

type record struct {
	stored  transport.Stored
	change  uint64 // the zone counter of the record's last change
	deleted bool
}

type zoneState struct {
	counter uint64 // last change in the zone; the Changes cursor
	floor   uint64 // cursors below it (other than 0) are expired
	recs    map[string]*record
}

// peerZone is a peer zone's membership on the fake relay.
type peerZone struct {
	creator string
	hubs    map[string]bool // hub id → host member (true) or demoted reader (false)
	phones  map[string]bool // phone readers
	invites map[string]time.Time
	deleted bool
}

func (p *peerZone) host(id string) bool { return p != nil && !p.deleted && p.hubs[id] }

func (p *peerZone) member(id string) bool {
	if p == nil || p.deleted {
		return false
	}
	_, hub := p.hubs[id]
	return hub || p.phones[id]
}

// Fake is one device's view of the in-memory transport; safe for concurrent
// use. Everything but its identity and its Events lives in the store it
// shares with the other views (As).
type Fake struct {
	*store
	id      string
	events  chan transport.Event
	pending []transport.Event // events waiting for room in the channel; mu held
	pumping bool              // a pump goroutine owns pending; mu held
}

// store is what every view of one fake shares.
type store struct {
	kind  transport.Kind
	clock func() time.Time

	mu          sync.Mutex
	views       []*Fake
	relayNow    time.Time // SetRelayNow; zero: clock
	peers       map[string]*peerZone
	phoneIDs    map[string]bool // ids whose view is a phone (AsPhone)
	inviteCount uint64
	down        bool
	hang        chan struct{} // SetHanging: closed when the hang ends
	failures    map[string][]error
	zones       map[string]*zoneState
	frames      [][]byte
	attachments map[string][]byte
	attZones    map[string]string // attachment id → its record's zone
	tagCounter  uint64
	attCounter  uint64
	account     *relayv1.AccountState
	accountRead int
	refused     map[string]error // zone → the error its writes are refused with
}

var (
	_ transport.Transport = (*Fake)(nil)
	_ transport.PeerZones = (*Fake)(nil)
)

// New returns an empty, available fake of kind (KindRelay or KindCloudKit),
// as device DefaultDeviceID; clock stamps ServerAt and, until SetRelayNow,
// SavedAt and RelayNow (nil = time.Now). An unknown kind panics.
func New(kind transport.Kind, clock func() time.Time) *Fake {
	if kind != transport.KindRelay && kind != transport.KindCloudKit {
		panic(fmt.Sprintf("memfake: unknown kind %q", kind))
	}
	if clock == nil {
		clock = time.Now
	}
	s := &store{
		kind: kind, clock: clock, peers: map[string]*peerZone{}, phoneIDs: map[string]bool{},
		failures: map[string][]error{}, zones: map[string]*zoneState{}, attachments: map[string][]byte{}, attZones: map[string]string{},
	}
	f := &Fake{store: s, id: DefaultDeviceID, events: make(chan transport.Event, eventBuffer)}
	s.views = []*Fake{f}
	return f
}

// As is device id's view of the same store: the records, the outages, the
// queued failures and the relay clock are shared; the identity, which peer
// zone rules apply to, and the Events stream are its own. Every view hears a
// change of a zone, but of a peer zone only a member at the time. As of an id
// that already has a view returns that view. Having a view is what makes an
// id a registered device to AddPeerReader.
//
// Every view's Events must be read (or the test must end): a view nobody
// reads fills its 256-event buffer and then parks one pump goroutine that
// holds its folded backlog (one event per zone, controls and errors each
// kept) until the test's process exits.
func (f *Fake) As(id string) *Fake { return f.view(id, false) }

// AsPhone is As for a phone: the device is a phone for good, as the relay
// knows a phone's slot. A peer zone takes it only as a reader
// (AddPeerReader); it creates and joins none. A view made by As is a hub.
// A view's kind is fixed: As of a phone's id, or AsPhone of a hub's (the
// base view included), panics as a test's mistake.
func (f *Fake) AsPhone(id string) *Fake { return f.view(id, true) }

// view finds or makes id's view of kind phone, under one lock.
func (f *Fake) view(id string, phone bool) *Fake {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.phoneIDs[id] != phone && f.registered(id) {
		panic(fmt.Sprintf("memfake: %s already has a view of the other kind (phone %v)", id, f.phoneIDs[id]))
	}
	for _, v := range f.views {
		if v.id == id {
			return v
		}
	}
	v := &Fake{store: f.store, id: id, events: make(chan transport.Event, eventBuffer)}
	f.views = append(f.views, v)
	if phone {
		f.phoneIDs[id] = true
	}
	return v
}

// SetRelayNow fixes the relay's clock at t: the SavedAt of later writes and
// the RelayNow of later answers. Invite tokens expire on it.
func (f *Fake) SetRelayNow(t time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.relayNow = t
}

// now is the relay clock; mu held.
func (s *store) now() time.Time {
	if s.relayNow.IsZero() {
		return s.clock()
	}
	return s.relayNow
}

// stamp is the relay time an answer and a saved record carry: the relay
// clock, zero on KindCloudKit (CloudKit tells neither); mu held.
func (s *store) stamp() time.Time {
	if s.kind == transport.KindCloudKit {
		return time.Time{}
	}
	return s.now()
}

// Kind implements transport.Transport.
func (f *Fake) Kind() transport.Kind { return f.kind }

// Events implements transport.Transport.
func (f *Fake) Events() <-chan transport.Event { return f.events }

// SetAvailable turns an outage off (true) or on (false): while down every op,
// the phone's Write included, fails with transport.ErrUnavailable.
func (f *Fake) SetAvailable(ok bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.down = !ok
}

// RefuseWrites refuses every write into zone — the hub's saves (an item's
// Outcome.Refused) and the phone's Write — with err until called again with
// nil, as the hosted relay refuses a lapsed phone's mailbox
// (ENTITLEMENT_INACTIVE). Reads and deletes go on.
func (f *Fake) RefuseWrites(zone string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.refused == nil {
		f.refused = map[string]error{}
	}
	if err == nil {
		delete(f.refused, zone)
		return
	}
	f.refused[zone] = err
}

// SetHanging makes every Transport call (Save, Delete, Changes, Download)
// hang — neither answer nor fail — until its context ends or SetHanging(false),
// as an unreachable server that never answers does. A phone's Write is not
// held; its Changes is (a test keeps its phones off a hanging store).
func (f *Fake) SetHanging(on bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case on && f.hang == nil:
		f.hang = make(chan struct{})
	case !on && f.hang != nil:
		close(f.hang)
		f.hang = nil
	}
}

// hold waits while the fake hangs: until ctx ends (its error) or the hang
// is lifted.
func (f *Fake) hold(ctx context.Context) error {
	f.mu.Lock()
	h := f.hang
	f.mu.Unlock()
	if h == nil {
		return nil
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-h:
		return nil
	}
}

// FailNext makes the next call of op ("save", "delete", "changes",
// "download" or "delete_by_tag") fail with err, writing nothing; calls queue
// per op and are shared by every view. A queued failure comes before any
// access check, as relaytest's FailNext does, so the next call of op fails
// whichever view makes it. It applies to the Transport and PeerZones methods
// only, never to Write. An unknown op panics.
func (f *Fake) FailNext(op string, err error) {
	known := false
	for _, o := range failOps {
		known = known || o == op
	}
	if !known {
		panic(fmt.Sprintf("memfake: unknown op %q", op))
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failures[op] = append(f.failures[op], err)
}

// Frames is a copy of every envelope the fake ever received, in order — the
// hub's saves (conflicting ones too) and the phone's writes (canary capture).
func (f *Fake) Frames() [][]byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([][]byte, len(f.frames))
	for i, b := range f.frames {
		out[i] = bytes.Clone(b)
	}
	return out
}

// ExpireBefore makes every later Changes(zone, since) with 0 < since < seq
// fail with transport.ErrTokenExpired, and purges the zone's tombstones older
// than seq (the relay's 30-day tombstone purge). A resync from 0 still works.
func (f *Fake) ExpireBefore(zone string, seq uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	z := f.zone(zone)
	z.floor = max(z.floor, seq)
	for name, r := range z.recs {
		if r.deleted && r.change < seq {
			delete(z.recs, name)
		}
	}
}

// Attachments is a copy of every uploaded attachment's bytes, keyed by
// attachment id (canary capture; Frames stays envelope-only).
func (f *Fake) Attachments() map[string][]byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[string][]byte, len(f.attachments))
	for id, b := range f.attachments {
		out[id] = bytes.Clone(b)
	}
	return out
}

// SendEvent puts e on this view's Events stream (a server control, a
// transport error); it is never dropped.
func (f *Fake) SendEvent(e transport.Event) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.emit(e)
}

// SetAccountState sets what AccountState answers (nil: no phone holds the
// hub in a slot).
func (f *Fake) SetAccountState(st *relayv1.AccountState) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.account = nil
	if st != nil {
		f.account = proto.Clone(st).(*relayv1.AccountState)
	}
}

// AccountState is the hosted relay's get_account_state over the fake: a copy
// of what SetAccountState set, or an empty state; it fails while the fake is
// down, and every call is counted (AccountStateReads).
func (f *Fake) AccountState(context.Context) (*relayv1.AccountState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.accountRead++
	if f.down {
		return nil, transport.ErrUnavailable
	}
	if f.account == nil {
		return &relayv1.AccountState{}, nil
	}
	return proto.Clone(f.account).(*relayv1.AccountState), nil
}

// AccountStateReads is how many times AccountState was called.
func (f *Fake) AccountStateReads() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.accountRead
}

// Write is the phone's side: it stores env under name in zone with no sealer
// (the phone seals its own records), subject to expect and to SetAvailable.
func (f *Fake) Write(zone, name string, env []byte, expect transport.Expect) (transport.Outcome, error) {
	return f.WriteAs("", zone, name, env, expect)
}

// WriteAs is Write by the iCloud user creator: the record reads back with
// Stored.Creator set (CloudKit's record creator; a rewrite keeps the
// record's first creator, as CloudKit does).
func (f *Fake) WriteAs(creator, zone, name string, env []byte, expect transport.Expect) (transport.Outcome, error) {
	if err := f.zoneSupported(zone); err != nil {
		return transport.Outcome{}, err
	}
	if err := checkExpect(expect); err != nil {
		return transport.Outcome{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return transport.Outcome{}, transport.ErrUnavailable
	}
	if err := f.refused[zone]; err != nil {
		return transport.Outcome{}, err
	}
	if err := f.peerWrite(zone); err != nil {
		return transport.Outcome{}, err
	}
	f.frames = append(f.frames, bytes.Clone(env))
	out := f.put(zone, name, env, "", expect)
	if out.Saved {
		rec := f.zone(zone).recs[name]
		if rec.stored.Creator == "" {
			rec.stored.Creator = creator
		}
	}
	return out, nil
}

// WriteWithAsset is Write for a phone record that carries an attachment (a
// recording upload): the sealed asset bytes are stored and served by Download.
// A pairing or peer zone takes no attachment: transport.ErrForbidden, nothing
// written.
func (f *Fake) WriteWithAsset(zone, name string, env, asset []byte, expect transport.Expect) (transport.Outcome, error) {
	if err := f.zoneSupported(zone); err != nil {
		return transport.Outcome{}, err
	}
	if err := checkExpect(expect); err != nil {
		return transport.Outcome{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return transport.Outcome{}, transport.ErrUnavailable
	}
	if err := f.refused[zone]; err != nil {
		return transport.Outcome{}, err
	}
	if err := f.peerWrite(zone); err != nil {
		return transport.Outcome{}, err
	}
	if noAttachments(zone) {
		return transport.Outcome{}, fmt.Errorf("memfake: attachment in a pairing or peer zone: %w", transport.ErrForbidden)
	}
	f.frames = append(f.frames, bytes.Clone(env))
	f.attCounter++
	att := "att-" + strconv.FormatUint(f.attCounter, 10)
	f.attachments[att] = bytes.Clone(asset)
	f.attZones[att] = zone
	return f.put(zone, name, env, att, expect), nil
}

// Save implements transport.Transport. An unsealed Record refuses the whole
// call with secure.ErrUnsealed before anything else; an asset file is read
// whole, stored as an attachment and served by Download (the fake does not
// re-check it — that is the real transport's job, see package transport).
// An item in a peer zone this view may not write fails the whole call with
// transport.ErrZoneForbidden and nothing is written, as the hosted relay
// answers such a save FORBIDDEN.
func (f *Fake) Save(ctx context.Context, items []transport.SaveItem) ([]transport.Outcome, error) {
	for i, it := range items {
		if !it.Record.Sealed() {
			return nil, fmt.Errorf("memfake: save item %d: %w", i, secure.ErrUnsealed)
		}
		if err := f.zoneSupported(it.Record.Zone()); err != nil {
			return nil, fmt.Errorf("memfake: save item %d: %w", i, err)
		}
		if err := checkExpect(it.Expect); err != nil {
			return nil, fmt.Errorf("memfake: save item %d: %w", i, err)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// An attachment into a pairing or peer zone is refused here, as the
	// relay transport does before any request: the item goes nowhere (no
	// frame, no access check, no hang, zero RelayNow) and the rest is
	// saved.
	local := make([]bool, len(items))
	sent := 0
	for i, it := range items {
		local[i] = it.Record.AssetPath() != "" && noAttachments(it.Record.Zone())
		if !local[i] {
			sent++
		}
	}
	out := make([]transport.Outcome, len(items))
	for i := range items {
		if local[i] {
			out[i] = transport.Outcome{Refused: fmt.Errorf("memfake: attachment in a pairing or peer zone: %w", transport.ErrForbidden)}
		}
	}
	if sent == 0 {
		return out, nil
	}
	assets := make([][]byte, len(items))
	for i, it := range items {
		if p := it.Record.AssetPath(); p != "" && !local[i] {
			b, err := os.ReadFile(p)
			if err != nil {
				return nil, fmt.Errorf("memfake: read asset of item %d: %w", i, err)
			}
			assets[i] = b
		}
	}
	if err := f.hold(ctx); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.gate("save"); err != nil {
		return nil, err
	}
	for i, it := range items {
		if local[i] {
			continue
		}
		if err := f.peerWrite(it.Record.Zone()); err != nil {
			return nil, fmt.Errorf("memfake: save item %d: %w", i, err)
		}
	}
	now := f.stamp()
	for i, it := range items {
		if local[i] {
			continue
		}
		r := it.Record
		env := r.Envelope()
		f.frames = append(f.frames, bytes.Clone(env))
		if err := f.refused[r.Zone()]; err != nil {
			out[i] = transport.Outcome{Refused: err, RelayNow: now}
			continue
		}
		att := ""
		if assets[i] != nil {
			f.attCounter++
			att = "att-" + strconv.FormatUint(f.attCounter, 10)
			f.attachments[att] = assets[i]
			f.attZones[att] = r.Zone()
		}
		out[i] = f.put(r.Zone(), r.WireName(), env, att, it.Expect)
	}
	return out, nil
}

// Delete implements transport.Transport. A delete that took effect, or found
// nothing to delete with no precondition, reports Saved with RecordSeq 0.
func (f *Fake) Delete(ctx context.Context, zone string, items []transport.DeleteItem) ([]transport.Outcome, error) {
	if err := f.zoneSupported(zone); err != nil {
		return nil, err
	}
	for i, it := range items {
		if err := checkExpect(it.Expect); err != nil {
			return nil, fmt.Errorf("memfake: delete item %d: %w", i, err)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := f.hold(ctx); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.gate("delete"); err != nil {
		return nil, err
	}
	if err := f.peerWrite(zone); err != nil {
		return nil, fmt.Errorf("memfake: delete: %w", err)
	}
	now := f.stamp()
	z := f.zone(zone)
	out := make([]transport.Outcome, len(items))
	for i, it := range items {
		cur := live(z, it.Name)
		if conflict(cur, it.Expect) {
			out[i] = transport.Outcome{Conflict: current(cur), RelayNow: now}
			continue
		}
		out[i] = transport.Outcome{Saved: true, RelayNow: now}
		if cur == nil {
			continue
		}
		f.tombstone(z, zone, cur)
		f.announce(zone)
	}
	return out, nil
}

// tombstone turns the live record cur of zone into a tombstone; mu held.
func (s *store) tombstone(z *zoneState, zone string, cur *record) {
	z.counter++
	cur.deleted, cur.change = true, z.counter
	cur.stored = transport.Stored{Zone: zone, Name: cur.stored.Name, ServerAt: s.clock()}
}

// Changes implements transport.Transport: up to PageLimit changes after since
// in change order; a cursor below the zone's ExpireBefore floor (other than 0)
// or above anything the zone issued is transport.ErrTokenExpired.
func (f *Fake) Changes(ctx context.Context, zone string, since uint64) (transport.Batch, error) {
	if err := f.zoneSupported(zone); err != nil {
		return transport.Batch{}, err
	}
	if err := ctx.Err(); err != nil {
		return transport.Batch{}, err
	}
	if err := f.hold(ctx); err != nil {
		return transport.Batch{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.gate("changes"); err != nil {
		return transport.Batch{}, err
	}
	if err := f.peerRead(zone); err != nil {
		return transport.Batch{}, fmt.Errorf("memfake: changes: %w", err)
	}
	z := f.zone(zone)
	if since > z.counter || (since != 0 && since < z.floor) {
		return transport.Batch{}, fmt.Errorf("memfake: %s since %d: %w", zone, since, transport.ErrTokenExpired)
	}
	var recs []*record
	for _, r := range z.recs {
		if r.change > since {
			recs = append(recs, r)
		}
	}
	sort.Slice(recs, func(i, j int) bool { return recs[i].change < recs[j].change })
	b := transport.Batch{NewSeq: z.counter, Reset: since == 0, RelayNow: f.stamp()}
	n, size := 0, 0
	for n < len(recs) && n < PageLimit {
		size += len(recs[n].stored.Envelope)
		if n > 0 && size > PageBytes {
			break
		}
		n++
	}
	if n < len(recs) {
		recs = recs[:n]
		b.More, b.NewSeq = true, recs[n-1].change
	}
	for _, r := range recs {
		if r.deleted {
			b.Deleted = append(b.Deleted, r.stored.Name)
		} else {
			b.Changed = append(b.Changed, clone(r.stored))
		}
	}
	return b, nil
}

// Download implements transport.Transport: it writes the attachment's bytes
// to dst with mode 0600; an attachment of another zone is ErrForbidden.
func (f *Fake) Download(ctx context.Context, zone, attachmentID, dst string) error {
	if err := f.zoneSupported(zone); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := f.hold(ctx); err != nil {
		return err
	}
	f.mu.Lock()
	if err := f.gate("download"); err != nil {
		f.mu.Unlock()
		return err
	}
	if err := f.peerRead(zone); err != nil {
		f.mu.Unlock()
		return fmt.Errorf("memfake: download: %w", err)
	}
	b, ok := f.attachments[attachmentID]
	ok = ok && f.attZones[attachmentID] == zone
	f.mu.Unlock()
	if !ok {
		return fmt.Errorf("memfake: unknown attachment: %w", transport.ErrForbidden)
	}
	if err := os.WriteFile(dst, b, 0o600); err != nil {
		return fmt.Errorf("memfake: write download: %w", err)
	}
	if err := os.Chmod(dst, 0o600); err != nil {
		return fmt.Errorf("memfake: chmod download: %w", err)
	}
	return nil
}

// gate answers an outage or a queued failure of op; f.mu is held.
func (s *store) gate(op string) error {
	if s.down {
		return transport.ErrUnavailable
	}
	if q := s.failures[op]; len(q) > 0 {
		s.failures[op] = q[1:]
		return q[0]
	}
	return nil
}

// put applies one conditional write; f.mu is held.
func (f *Fake) put(zone, name string, env []byte, att string, expect transport.Expect) transport.Outcome {
	z := f.zone(zone)
	cur := live(z, name)
	if conflict(cur, expect) {
		return transport.Outcome{Conflict: current(cur), RelayNow: f.stamp()}
	}
	z.counter++
	version := z.counter
	if f.kind == transport.KindCloudKit {
		version = f.nextTag()
	}
	creator := ""
	if cur != nil {
		creator = cur.stored.Creator // a record keeps its first creator
	}
	now := f.stamp()
	z.recs[name] = &record{
		change: z.counter,
		stored: transport.Stored{Zone: zone, Name: name, Envelope: bytes.Clone(env), RecordSeq: version, ServerAt: f.clock(),
			SavedAt: now, AttachmentID: att, Creator: creator},
	}
	f.announce(zone)
	return transport.Outcome{Saved: true, RecordSeq: version, RelayNow: now}
}

// nextTag is a fresh change tag: splitmix64 over a counter (a bijection, so
// tags never repeat), skipping values small enough to pass for a counter.
func (f *Fake) nextTag() uint64 {
	for {
		f.tagCounter++
		x := f.tagCounter + 0x9e3779b97f4a7c15
		x = (x ^ (x >> 30)) * 0xbf58476d1ce4e5b9
		x = (x ^ (x >> 27)) * 0x94d049bb133111eb
		x ^= x >> 31
		if x >= 1<<32 {
			return x
		}
	}
}

// announce puts a zone event for zone on every view's Events, of a peer
// zone only on a member's; mu held.
func (s *store) announce(zone string) {
	p := s.peers[zone]
	for _, v := range s.views {
		if isPeerZone(zone) && !p.member(v.id) {
			continue
		}
		v.emit(transport.Event{Zone: zone})
	}
}

// emit queues e for delivery on this view without blocking; f.mu is held. While nothing
// waits it goes straight into the channel; otherwise it joins pending (a zone
// event already waiting for its zone absorbs it) and the pump delivers it.
func (f *Fake) emit(e transport.Event) {
	e.ArrivedAt = f.clock()
	if !f.pumping {
		select {
		case f.events <- e:
			return
		default:
		}
	}
	if e.Zone != "" && e.Control == nil && e.Err == nil {
		for _, p := range f.pending {
			if p.Zone == e.Zone && p.Control == nil && p.Err == nil {
				return
			}
		}
	}
	f.pending = append(f.pending, e)
	if !f.pumping {
		f.pumping = true
		go f.pump()
	}
}

// pump delivers pending in order, blocking on the channel, and exits once the
// queue is empty, so a drained fake holds no goroutine.
func (f *Fake) pump() {
	for {
		f.mu.Lock()
		if len(f.pending) == 0 {
			f.pumping = false
			f.mu.Unlock()
			return
		}
		e := f.pending[0]
		f.pending = f.pending[1:]
		f.mu.Unlock()
		f.events <- e
	}
}

// DropZone deletes the zone name exactly as spelled (zone names are
// case-sensitive) with its records and its feed: a zone deleted on the server.
// It reports whether the zone existed.
func (f *Fake) DropZone(name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.zones[name]
	delete(f.zones, name)
	return ok
}

func (f *Fake) zone(name string) *zoneState {
	z := f.zones[name]
	if z == nil {
		z = &zoneState{recs: map[string]*record{}}
		f.zones[name] = z
	}
	return z
}

func live(z *zoneState, name string) *record {
	if r := z.recs[name]; r != nil && !r.deleted {
		return r
	}
	return nil
}

func conflict(cur *record, e transport.Expect) bool {
	switch e.Mode {
	case transport.ExpectAbsent:
		return cur != nil
	case transport.ExpectSeq:
		return cur == nil || cur.stored.RecordSeq != e.Seq
	default:
		return false
	}
}

func current(cur *record) *transport.Stored {
	if cur == nil {
		return nil
	}
	s := clone(cur.stored)
	return &s
}

func clone(s transport.Stored) transport.Stored {
	s.Envelope = bytes.Clone(s.Envelope)
	return s
}

func checkExpect(e transport.Expect) error {
	switch e.Mode {
	case transport.ExpectNone, transport.ExpectAbsent, transport.ExpectSeq:
		return nil
	default:
		return fmt.Errorf("memfake: unknown expect mode %d", e.Mode)
	}
}

func isPairZone(zone string) bool { return strings.HasPrefix(zone, transport.PairZone("")) }

func isPeerZone(zone string) bool { return strings.HasPrefix(zone, transport.PeerZone("")) }

// zoneSupported is the CloudKit client's zone resolution for a peer zone:
// none has a place there (transport.ErrUnsupportedZone), so the whole call
// fails. A pairing zone has none either; the fake still refuses only its
// attachment, per item.
func (f *Fake) zoneSupported(zone string) error {
	if f.kind == transport.KindCloudKit && isPeerZone(zone) {
		return fmt.Errorf("memfake: zone %q on cloudkit: %w", zone, transport.ErrUnsupportedZone)
	}
	return nil
}

// noAttachments: the relay takes no attachment in a pairing or peer zone.
func noAttachments(zone string) bool { return isPairZone(zone) || isPeerZone(zone) }
