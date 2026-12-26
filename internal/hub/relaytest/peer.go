package relaytest

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/relay/relayv1"
)

// InviteTTL is how long an invite_peer_host token lives on the relay clock.
const InviteTTL = 15 * time.Minute

// MaxOpenInvites is how many unexpired invite tokens one peer zone keeps; at
// the cap invite_peer_host answers RATE_LIMITED (an open token is never
// dropped early).
const MaxOpenInvites = 16

// peerZone is a peer zone's membership.
type peerZone struct {
	creator string
	hubs    map[string]bool // hub → host member (true) or demoted reader (false)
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

func isPeer(zone string) bool { return strings.HasPrefix(zone, "peer/") }

// peerWriteErr refuses a write of caller into a peer zone: FORBIDDEN for
// anyone but a host member, then ENTITLEMENT_INACTIVE for a host whose
// account does not pay; nil when zone is no peer zone or the write passes.
// s.mu is held.
func (s *Server) peerWriteErr(caller, zone string) *relayv1.Response {
	if !isPeer(zone) {
		return nil
	}
	return s.hostErr(caller, s.peers[zone])
}

// peerReadable: zone is no peer zone, or caller is a member of it; a hub
// member reads (and hears its ZoneChanged) only with a standing, as the
// relay's "none" reads nothing; s.mu is held.
func (s *Server) peerReadable(caller, zone string) bool {
	if !isPeer(zone) {
		return true
	}
	p := s.peers[zone]
	if !p.member(caller) {
		return false
	}
	if _, hub := p.hubs[caller]; hub {
		readable, _ := s.hubStanding(caller)
		return readable
	}
	return true
}

// PostExpiryReadWindow is how long after a phone stopped paying the hubs it
// holds still read (the relay's postExpiryReadWindowMs default).
const PostExpiryReadWindow = 7 * 24 * time.Hour

// hubStanding: whether hub may read (some phone holding it in a slot pays
// or stopped paying less than PostExpiryReadWindow ago) and whether it pays
// (the relay's "paying"); s.mu is held.
func (s *Server) hubStanding(hub string) (readable, pays bool) {
	if st := s.account; st != nil {
		// A canned holder tells only its paying flag: no end of payment.
		for _, h := range st.GetPhones() {
			if held, p := s.holder(h.GetPhoneDeviceId(), hub); held && p {
				return true, true
			}
		}
		return false, false
	}
	for phone, macs := range s.slots {
		if !slices.Contains(macs, hub) {
			continue
		}
		exp, ended := s.expired[phone]
		paying := s.pays(phone)
		pays = pays || paying
		readable = readable || paying || ended && s.now().Before(exp.Add(PostExpiryReadWindow))
	}
	return readable, pays
}

// standingErr is ENTITLEMENT_INACTIVE for a hub that does not pay; s.mu is
// held.
func (s *Server) standingErr(hub string) *relayv1.Response {
	if _, pays := s.hubStanding(hub); pays {
		return nil
	}
	return errResp(relayv1.ErrorCode_ERROR_CODE_ENTITLEMENT_INACTIVE)
}

// creatorErr: FORBIDDEN unless caller is the hub that created p (not
// deleted), then its standing; s.mu is held.
func (s *Server) creatorErr(caller string, p *peerZone) *relayv1.Response {
	if p == nil || p.deleted || !s.isHub(caller) || p.creator != caller {
		return errResp(relayv1.ErrorCode_ERROR_CODE_FORBIDDEN)
	}
	return s.standingErr(caller)
}

// hostErr: FORBIDDEN unless caller is a hub host member of p, then its
// standing; s.mu is held.
func (s *Server) hostErr(caller string, p *peerZone) *relayv1.Response {
	if !s.isHub(caller) || !p.host(caller) {
		return errResp(relayv1.ErrorCode_ERROR_CODE_FORBIDDEN)
	}
	return s.standingErr(caller)
}

// peerZoneOf is the zone a peer op names.
func peerZoneOf(req *relayv1.Request) string {
	switch {
	case req.GetCreatePeerZone() != nil:
		return req.GetCreatePeerZone().GetZone()
	case req.GetInvitePeerHost() != nil:
		return req.GetInvitePeerHost().GetZone()
	case req.GetJoinPeerZone() != nil:
		return req.GetJoinPeerZone().GetZone()
	case req.GetRemovePeerHost() != nil:
		return req.GetRemovePeerHost().GetZone()
	case req.GetDemotePeerHost() != nil:
		return req.GetDemotePeerHost().GetZone()
	case req.GetAddPeerReader() != nil:
		return req.GetAddPeerReader().GetZone()
	case req.GetRemovePeerReader() != nil:
		return req.GetRemovePeerReader().GetZone()
	case req.GetDeletePeerZone() != nil:
		return req.GetDeletePeerZone().GetZone()
	case req.GetDeleteByTag() != nil:
		return req.GetDeleteByTag().GetZone()
	}
	return ""
}

// peerOp answers the peer zone ops in the relay's order (zone/peer.ts,
// device/ops.ts): a name ParseZone does not read as peer/<id> is FORBIDDEN,
// then each op's FORBIDDEN checks, then the caller's standing; s.mu is held.
func (s *Server) peerOp(caller string, req *relayv1.Request) *relayv1.Response {
	forbidden := errResp(relayv1.ErrorCode_ERROR_CODE_FORBIDDEN)
	zone := peerZoneOf(req)
	if kind, _, err := relayv1.ParseZone(zone); err != nil || kind != relayv1.ZonePeer {
		return forbidden
	}
	p := s.peers[zone]

	switch op := req.GetOp().(type) {
	case *relayv1.Request_CreatePeerZone:
		switch {
		case !s.isHub(caller):
			return forbidden
		case p != nil && p.creator == caller && !p.deleted:
			return ok()
		case p != nil:
			return forbidden
		}
		if e := s.standingErr(caller); e != nil {
			return e
		}
		s.peers[zone] = &peerZone{creator: caller, hubs: map[string]bool{caller: true}, phones: map[string]bool{}, invites: map[string]time.Time{}}
		return ok()
	case *relayv1.Request_InvitePeerHost:
		if e := s.creatorErr(caller, p); e != nil {
			return e
		}
		now := s.now()
		for tok, exp := range p.invites {
			if !now.Before(exp) {
				delete(p.invites, tok)
			}
		}
		if len(p.invites) >= MaxOpenInvites {
			return errResp(relayv1.ErrorCode_ERROR_CODE_RATE_LIMITED)
		}
		s.invites++
		token := "invite-" + strconv.Itoa(s.invites)
		exp := now.Add(InviteTTL)
		p.invites[token] = exp
		return &relayv1.Response{Result: &relayv1.Response_PeerInvite{PeerInvite: &relayv1.PeerInvite{
			Token: token, ExpiresAtMs: exp.UnixMilli()}}}
	case *relayv1.Request_JoinPeerZone:
		if !s.isHub(caller) || p == nil || p.deleted {
			return forbidden
		}
		if e := s.standingErr(caller); e != nil {
			return e
		}
		token := op.JoinPeerZone.GetToken()
		exp, found := p.invites[token]
		delete(p.invites, token)
		if !found || !s.now().Before(exp) {
			return forbidden
		}
		p.hubs[caller] = true
		return ok()
	case *relayv1.Request_RemovePeerHost:
		if e := s.creatorErr(caller, p); e != nil {
			return e
		}
		hub := op.RemovePeerHost.GetHubDeviceId()
		if hub == caller || p.phones[hub] {
			return forbidden
		}
		delete(p.hubs, hub)
		return ok()
	case *relayv1.Request_DemotePeerHost:
		if e := s.creatorErr(caller, p); e != nil {
			return e
		}
		hub := op.DemotePeerHost.GetHubDeviceId()
		if hub == caller {
			return forbidden
		}
		if _, found := p.hubs[hub]; !found {
			return errResp(relayv1.ErrorCode_ERROR_CODE_NOT_FOUND)
		}
		p.hubs[hub] = false
		return ok()
	case *relayv1.Request_AddPeerReader:
		if e := s.hostErr(caller, p); e != nil {
			return e
		}
		phone := op.AddPeerReader.GetPhoneDeviceId()
		kind, registered := s.kinds[phone]
		switch {
		case !registered:
			return errResp(relayv1.ErrorCode_ERROR_CODE_NOT_FOUND)
		case kind != relayv1.DeviceKind_DEVICE_KIND_PHONE:
			return forbidden
		}
		p.phones[phone] = true
		return ok()
	case *relayv1.Request_RemovePeerReader:
		if e := s.hostErr(caller, p); e != nil {
			return e
		}
		if _, hub := p.hubs[op.RemovePeerReader.GetPhoneDeviceId()]; hub {
			return forbidden
		}
		delete(p.phones, op.RemovePeerReader.GetPhoneDeviceId())
		return ok()
	case *relayv1.Request_DeletePeerZone:
		// No standing: the creator frees its zone even once nothing pays.
		if p == nil || !s.isHub(caller) || p.creator != caller {
			return forbidden
		}
		if p.deleted {
			return ok()
		}
		p.deleted = true
		p.hubs, p.phones, p.invites = nil, nil, nil
		delete(s.zones, zone)
		return ok()
	case *relayv1.Request_DeleteByTag:
		return s.deleteByTag(caller, zone, p, op.DeleteByTag.GetTag())
	}
	return errResp(relayv1.ErrorCode_ERROR_CODE_UNSPECIFIED)
}

// deleteByTag tombstones zone's live records named "…/"+tag but the link's
// own, in one write announced as a delete. Access comes before the tag, as
// on the relay: a bad tag is UNSPECIFIED "invalid request" only to a host
// member that pays. s.mu is held.
func (s *Server) deleteByTag(caller, zone string, p *peerZone, tag string) *relayv1.Response {
	if e := s.hostErr(caller, p); e != nil {
		return e
	}
	if transport.CheckTag(tag) != nil {
		return errMsg(relayv1.ErrorCode_ERROR_CODE_UNSPECIFIED, "invalid request")
	}
	z := s.zone(zone)
	var names []string
	for name, r := range z.recs {
		if live(r) && strings.HasSuffix(name, "/"+tag) && !linkOwn(name) {
			names = append(names, name)
		}
	}
	// In batches of name order, each kept and announced on its own (relay
	// zone.ts deleteByTag): a cut call keeps the batches it did, and the
	// retry removes the rest.
	slices.Sort(names)
	batch := s.tagBatch
	if batch <= 0 {
		batch = DeleteByTagBatch
	}
	for start := 0; start < len(names); start += batch {
		if start > 0 && s.cutTag > 0 {
			s.cutTag--
			return errMsg(relayv1.ErrorCode_ERROR_CODE_UNSPECIFIED, "internal error")
		}
		ch := changed{}
		for _, name := range names[start:min(start+batch, len(names))] {
			z.seq++
			z.recs[name] = &relayv1.Record{Zone: zone, Name: name, RecordSeq: z.seq, Deleted: true}
			ch.add(zone, z.seq, nil)
		}
		ch.announce(s, caller)
	}
	return &relayv1.Response{Result: &relayv1.Response_DeleteByTag{DeleteByTag: &relayv1.DeleteByTagResult{
		Removed: uint32(len(names))}}}
}

// DeleteByTagBatch is how many records one delete_by_tag batch removes (the
// relay's RETENTION_BATCH).
const DeleteByTagBatch = 1000

// SetDeleteByTagBatch sets the delete_by_tag batch size (0 = the relay's
// DeleteByTagBatch).
func (s *Server) SetDeleteByTagBatch(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tagBatch = n
}

// CutNextDeleteByTag cuts the next delete_by_tag that has more than one
// batch to do after its first batch, as a relay restart part way would:
// that batch stays removed and the call answers the relay's internal error
// (UNSPECIFIED "internal error"), which the client does not retry.
func (s *Server) CutNextDeleteByTag() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cutTag++
}

// linkOwn: a record delete_by_tag spares.
func linkOwn(name string) bool {
	return name == "lease" || name == "config" || strings.HasPrefix(name, "applied/") || strings.HasPrefix(name, "kb/")
}
