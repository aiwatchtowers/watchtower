package memfake

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/relay/relayv1"
)

// The fake keeps the hosted relay's peer zone rules (transport.PeerZones)
// for the calling view's identity. A device is registered once it has a view;
// its kind is fixed there: As makes a hub, AsPhone a phone. A hub may create
// and join; a phone only reads, once added. AddPeerReader of an id with no
// view is ErrNotFound and of a hub ErrZoneForbidden, as the relay answers an
// unregistered device and a registered non-phone. The relay's payment
// standing is not modelled: every hub pays. On KindCloudKit every PeerZones
// method answers transport.ErrUnsupportedZone.

// peerWrite refuses a save or delete into a peer zone this view is no host
// member of; mu held.
func (f *Fake) peerWrite(zone string) error {
	if isPeerZone(zone) && !f.peers[zone].host(f.id) {
		return fmt.Errorf("%s may not write %s: %w", f.id, zone, transport.ErrZoneForbidden)
	}
	return nil
}

// peerRead refuses a read of a peer zone this view is no member of; mu held.
func (f *Fake) peerRead(zone string) error {
	if isPeerZone(zone) && !f.peers[zone].member(f.id) {
		return fmt.Errorf("%s may not read %s: %w", f.id, zone, transport.ErrZoneForbidden)
	}
	return nil
}

// peerOp opens a peer zone op: the kind, the zone name (relayv1.ParseZone,
// as the relay checks it), ctx, the hang and an outage, then the zone's
// state (nil when never created) with mu held; the caller unlocks.
func (f *Fake) peerOp(ctx context.Context, zone string) (*peerZone, error) {
	if f.kind == transport.KindCloudKit {
		return nil, fmt.Errorf("memfake: peer zones on cloudkit: %w", transport.ErrUnsupportedZone)
	}
	if kind, _, err := relayv1.ParseZone(zone); err != nil || kind != relayv1.ZonePeer {
		return nil, fmt.Errorf("memfake: %q is no peer zone: %w", zone, transport.ErrZoneForbidden)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := f.hold(ctx); err != nil {
		return nil, err
	}
	f.mu.Lock()
	if f.down {
		f.mu.Unlock()
		return nil, transport.ErrUnavailable
	}
	return f.peers[zone], nil
}

// creatorOf refuses a creator-only op of anyone but p's creator, and of
// anyone at all on a zone never created or deleted.
func (f *Fake) creatorOf(p *peerZone, zone string) error {
	if p == nil || p.deleted || p.creator != f.id {
		return fmt.Errorf("memfake: %s is not the creator of %s: %w", f.id, zone, transport.ErrZoneForbidden)
	}
	return nil
}

// registered: id has a view (As); mu held.
func (s *store) registered(id string) bool {
	for _, v := range s.views {
		if v.id == id {
			return true
		}
	}
	return false
}

func (f *Fake) hostOf(p *peerZone, zone string) error {
	if !p.host(f.id) {
		return fmt.Errorf("memfake: %s is no host member of %s: %w", f.id, zone, transport.ErrZoneForbidden)
	}
	return nil
}

// CreatePeerZone implements transport.PeerZones.
func (f *Fake) CreatePeerZone(ctx context.Context, zone string) error {
	p, err := f.peerOp(ctx, zone)
	if err != nil {
		return err
	}
	defer f.mu.Unlock()
	switch {
	case f.phoneIDs[f.id]:
		// The relay's create refuses any caller that is not a hub
		// (zone/peer.ts create), a phone reader included.
		return fmt.Errorf("memfake: create %s: %w", zone, transport.ErrZoneForbidden)
	case p == nil:
		f.peers[zone] = &peerZone{creator: f.id, hubs: map[string]bool{f.id: true}, phones: map[string]bool{}, invites: map[string]time.Time{}}
		return nil
	case p.creator == f.id && !p.deleted:
		return nil
	default:
		return fmt.Errorf("memfake: create %s: %w", zone, transport.ErrZoneForbidden)
	}
}

// InvitePeerHost implements transport.PeerZones: the token expires 15
// minutes on the relay clock (SetRelayNow). With maxOpenInvites unexpired
// tokens open a new one is refused with transport.ErrRateLimited; an open
// token is never dropped before it expires.
func (f *Fake) InvitePeerHost(ctx context.Context, zone string) (string, time.Time, error) {
	p, err := f.peerOp(ctx, zone)
	if err != nil {
		return "", time.Time{}, err
	}
	defer f.mu.Unlock()
	if err := f.creatorOf(p, zone); err != nil {
		return "", time.Time{}, err
	}
	now := f.now()
	for tok, exp := range p.invites {
		if !now.Before(exp) {
			delete(p.invites, tok)
		}
	}
	if len(p.invites) >= maxOpenInvites {
		return "", time.Time{}, fmt.Errorf("memfake: %d invites open in %s: %w", len(p.invites), zone, transport.ErrRateLimited)
	}
	f.inviteCount++
	token := "invite-" + strconv.FormatUint(f.inviteCount, 10)
	exp := now.Add(inviteTTL)
	p.invites[token] = exp
	return token, exp, nil
}

// JoinPeerZone implements transport.PeerZones; a token is gone once
// presented, used or found expired.
func (f *Fake) JoinPeerZone(ctx context.Context, zone, token string) error {
	p, err := f.peerOp(ctx, zone)
	if err != nil {
		return err
	}
	defer f.mu.Unlock()
	if p == nil || p.deleted {
		return fmt.Errorf("memfake: join %s: %w", zone, transport.ErrZoneForbidden)
	}
	// Only a hub joins (the relay refuses another device kind before it
	// spends the token); a device ever added as a phone reader is a phone,
	// its reader rows removed or not.
	if f.phoneIDs[f.id] {
		return fmt.Errorf("memfake: join %s: not a hub: %w", zone, transport.ErrZoneForbidden)
	}
	exp, ok := p.invites[token]
	delete(p.invites, token)
	if !ok || !f.now().Before(exp) {
		return fmt.Errorf("memfake: join %s: used, expired or unknown token: %w", zone, transport.ErrZoneForbidden)
	}
	// The relay's join is an upsert to a host hub member: a demoted hub
	// that joins again is a host again.
	p.hubs[f.id] = true
	return nil
}

// RemovePeerHost implements transport.PeerZones.
func (f *Fake) RemovePeerHost(ctx context.Context, zone, hub string) error {
	p, err := f.peerOp(ctx, zone)
	if err != nil {
		return err
	}
	defer f.mu.Unlock()
	if err := f.creatorOf(p, zone); err != nil {
		return err
	}
	if hub == p.creator {
		return fmt.Errorf("memfake: the creator cannot leave %s: %w", zone, transport.ErrZoneForbidden)
	}
	if p.phones[hub] {
		return fmt.Errorf("memfake: %s is a phone reader of %s, no hub: %w", hub, zone, transport.ErrZoneForbidden)
	}
	delete(p.hubs, hub)
	return nil
}

// DemotePeerHost implements transport.PeerZones.
func (f *Fake) DemotePeerHost(ctx context.Context, zone, hub string) error {
	p, err := f.peerOp(ctx, zone)
	if err != nil {
		return err
	}
	defer f.mu.Unlock()
	if err := f.creatorOf(p, zone); err != nil {
		return err
	}
	if hub == p.creator {
		return fmt.Errorf("memfake: the creator cannot demote itself in %s: %w", zone, transport.ErrZoneForbidden)
	}
	if _, ok := p.hubs[hub]; !ok {
		return fmt.Errorf("memfake: demote %s in %s: %w", hub, zone, transport.ErrNotFound)
	}
	p.hubs[hub] = false
	return nil
}

// AddPeerReader implements transport.PeerZones.
func (f *Fake) AddPeerReader(ctx context.Context, zone, phone string) error {
	p, err := f.peerOp(ctx, zone)
	if err != nil {
		return err
	}
	defer f.mu.Unlock()
	if err := f.hostOf(p, zone); err != nil {
		return err
	}
	if !f.registered(phone) {
		return fmt.Errorf("memfake: %s is no registered device: %w", phone, transport.ErrNotFound)
	}
	if !f.phoneIDs[phone] {
		return fmt.Errorf("memfake: %s is a hub, no phone: %w", phone, transport.ErrZoneForbidden)
	}
	p.phones[phone] = true
	return nil
}

// RemovePeerReader implements transport.PeerZones.
func (f *Fake) RemovePeerReader(ctx context.Context, zone, phone string) error {
	p, err := f.peerOp(ctx, zone)
	if err != nil {
		return err
	}
	defer f.mu.Unlock()
	if err := f.hostOf(p, zone); err != nil {
		return err
	}
	if _, member := p.hubs[phone]; member {
		return fmt.Errorf("memfake: %s is a hub member of %s, no phone reader: %w", phone, zone, transport.ErrZoneForbidden)
	}
	delete(p.phones, phone)
	return nil
}

// DeletePeerZone implements transport.PeerZones: the records go with the
// zone; no member hears of it until its next call is refused.
func (f *Fake) DeletePeerZone(ctx context.Context, zone string) error {
	p, err := f.peerOp(ctx, zone)
	if err != nil {
		return err
	}
	defer f.mu.Unlock()
	if p != nil && p.deleted && p.creator == f.id {
		return nil
	}
	if err := f.creatorOf(p, zone); err != nil {
		return err
	}
	p.deleted = true
	p.hubs, p.phones, p.invites = nil, nil, nil
	delete(f.zones, zone)
	return nil
}

// DeleteByTag implements transport.PeerZones, in one step (the fake never
// cuts a call off part way; FailNext("delete_by_tag") fails one whole). As
// in Save, an outage or a queued failure comes before the access check: a
// queued failure is consumed by the next call whoever makes it. Members hear
// one zone event when anything was removed.
func (f *Fake) DeleteByTag(ctx context.Context, zone, tag string) (int, error) {
	if f.kind == transport.KindCloudKit {
		return 0, fmt.Errorf("memfake: peer zones on cloudkit: %w", transport.ErrUnsupportedZone)
	}
	if err := transport.CheckTag(tag); err != nil {
		return 0, fmt.Errorf("memfake: delete by tag: %w", err)
	}
	p, err := f.peerOp(ctx, zone)
	if err != nil {
		return 0, err
	}
	defer f.mu.Unlock()
	if err := f.gate("delete_by_tag"); err != nil {
		return 0, err
	}
	if err := f.hostOf(p, zone); err != nil {
		return 0, err
	}
	z := f.zone(zone)
	removed := 0
	for name, r := range z.recs {
		if r.deleted || !strings.HasSuffix(name, "/"+tag) || linkOwn(name) {
			continue
		}
		f.tombstone(z, zone, r)
		removed++
	}
	if removed > 0 {
		f.announce(zone)
	}
	return removed, nil
}

// linkOwn reports a peer zone record DeleteByTag never removes: the link's
// own lease, config, applied/… and kb/… records.
func linkOwn(name string) bool {
	return name == "lease" || name == "config" || strings.HasPrefix(name, "applied/") || strings.HasPrefix(name, "kb/")
}
