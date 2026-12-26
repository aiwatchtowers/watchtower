package link

import (
	"context"
	"crypto/ecdh"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"watchtower/internal/aoh/peer"
	"watchtower/internal/hub/secure"
	"watchtower/internal/hub/transport"
)

// Accept is the primary's side of the workspace link
// (`watchtower aoh accept`).
type Accept struct {
	HubDir string
	Self   Host
	Relay  Relay
	// Code is the link code the AOH showed; "" resumes the unfinished link
	// aoh.json records.
	Code string
	// Confirm asks the owner whether the SAS matches the AOH's.
	Confirm func(ctx context.Context, sas string) (bool, error)
	// Phones lists the primary's linked phones; each gets a keybox.
	Phones func() ([]Phone, error)
	// PhoneLinked re-checks that a phone is still linked right before it
	// becomes a reader and gets its keybox (nil: no re-check).
	PhoneLinked func(deviceID string) (bool, error)
	// Poll is how often the rendezvous is read (default 2 s).
	Poll time.Duration
	// AckWait is how long the run waits for the AOH's joined record
	// (default 2 min).
	AckWait time.Duration

	// hook, in tests, runs at each step after the confirmations; an error
	// stands for a crash there.
	hook func(step string) error
}

func (a *Accept) step(name string) error {
	if a.hook == nil {
		return nil
	}
	return a.hook(name)
}

// Result is a finished Accept: the link and the linked phones that got no
// keybox.
type Result struct {
	State
	NoKey []PhoneSkip
}

// PhoneSkip is a linked phone that got no keybox, and why.
type PhoneSkip struct {
	DeviceID string `json:"device_id"`
	Name     string `json:"name,omitempty"`
	Reason   string `json:"reason"`
}

// Reasons of a PhoneSkip.
const (
	// SkipNeedsRelay: the phone is linked over CloudKit only; it gets the
	// key once it links over the relay.
	SkipNeedsRelay = "needs_relay"
	// SkipNotOnRelay: the relay knows no such phone.
	SkipNotOnRelay = "not_on_relay"
	// SkipUnlinked: the phone was unlinked while the link ran.
	SkipUnlinked = "unlinked"
	// SkipBadKeys: the phone's stored keys do not parse.
	SkipBadKeys = "bad_keys"
	// SkipHubID: the phone's relay id belongs to a hub, not a phone; the
	// owner unlinks or re-pairs it.
	SkipHubID = "hub_id"
)

// Run accepts the AOH's code and links it to this primary's workspace. With
// no Code it resumes the unfinished link aoh.json records (a primary that
// died after the confirmations), from the step it reached.
//
// A primary whose unfinished link names another AOH (one that died for
// good after the confirmations) starts over once the new AOH's code is
// confirmed: aoh.json first records the new link in a new zone, the old
// link in RetiredLinks and the rotation owed (RotateFrom, when a keybox
// went out); finish then rotates (only if that epoch is still current),
// deletes the old zone and links the new AOH. A crash anywhere in there
// resumes the new link. A finished link to another AOH is
// ErrLinkedElsewhere (unlinking is Task 35).
func (a *Accept) Run(ctx context.Context) (Result, error) {
	var c linkCode
	if a.Code != "" {
		var err error
		if c, err = parseCode(a.Code); err != nil {
			return Result{}, err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, runTimeout)
	defer cancel()
	unlock, err := lock(ctx, a.HubDir)
	if err != nil {
		return Result{}, err
	}
	defer unlock()
	prev, had, err := Load(a.HubDir)
	if err == nil && !had && a.Code != "" {
		// A removed link's drop that crashed after aoh.json went left its
		// key ring: never carried into this link (sendKeys reuses a ring).
		es, lerr := LoadRemoved(a.HubDir)
		if err = lerr; err == nil {
			err = eraseLeftKeys(a.HubDir, es)
		}
	}
	switch {
	case err != nil:
		return Result{}, err
	case had && prev.Role == RoleAOH:
		return Result{}, ErrIsAOH
	case a.Code == "":
		if !had || prev.Linking == "" {
			return Result{}, ErrNoLinkToResume
		}
		logf("resuming the unfinished workspace link")
		return a.finish(ctx, prev, nil)
	case had && prev.Linking == "" && prev.AOH.HubID != c.aohHub.String():
		return Result{}, ErrLinkedElsewhere
	case had && prev.AOH.HubID != c.aohHub.String():
		if res, err := a.finishIfAcked(ctx, prev, nil); err != nil {
			return res, err
		}
	}

	s, err := a.handshake(ctx, c)
	if err != nil {
		return Result{}, err
	}
	// Both confirmed: from here on the link is recorded, so a crash is
	// resumed (Run with no code) or re-run with the same AOH.
	// A fresh AckNonce binds the AOH's joined record to this run: one left
	// from an earlier link with the same AOH does not finish this one.
	st := State{Role: RolePrimary, Primary: s.prim.keys(), AOH: s.aoh.keys(), PrimaryRelayAuthKey: s.prim.RelayAuthKey,
		Linking: stepZone, Rendezvous: &Rendezvous{Code: a.Code, Transcript: s.transcript}, AckNonce: randomNonce()}
	if had {
		// Sticky across every re-run: no reset forgets a key that went out
		// or a zone still to delete.
		st.KeyOutEpoch, st.RotateFrom, st.RetiredLinks = prev.KeyOutEpoch, prev.RotateFrom, slices.Clone(prev.RetiredLinks)
	}
	switch {
	case had && prev.AOH.HubID == st.AOH.HubID:
		st.WorkspaceLinkID = prev.WorkspaceLinkID
	case had:
		// Start-over: the new link is recorded with the dropped one in
		// RetiredLinks and the rotation owed (RotateFrom) before either
		// runs (finish), so a crash at any point resumes the new link and
		// never re-creates the deleted zone.
		// Checked again: the old AOH may have finished while the owner
		// compared this code.
		if err := a.step(stepStartOver); err != nil {
			return Result{}, err
		}
		if res, err := a.finishIfAcked(ctx, prev, s); err != nil {
			return res, err
		}
		logf("dropping an unfinished link to another always-on hub")
		st.WorkspaceLinkID = newID().String()
		st.RetiredLinks = append(st.RetiredLinks, prev.WorkspaceLinkID)
		if prev.KeyOutEpoch != 0 {
			st.RotateFrom = prev.KeyOutEpoch
		}
	default:
		st.WorkspaceLinkID = newID().String()
	}
	if err := save(a.HubDir, st); err != nil {
		return Result{}, err
	}
	return a.finish(ctx, st, s)
}

// handshake runs the rendezvous up to both confirmations.
func (a *Accept) handshake(ctx context.Context, c linkCode) (*session, error) {
	s := newSession(a.Relay, c, pollOf(a.Poll))
	if err := a.Relay.JoinPeerZone(ctx, s.zone, c.token); err != nil {
		if errors.Is(err, transport.ErrZoneForbidden) {
			return nil, ErrCodeUnusable
		}
		return nil, relayError("joining the rendezvous", err)
	}
	s.prim = helloOf(a.Self)
	if err := s.write(ctx, nameHelloPrimary, s.prim); err != nil {
		return nil, err
	}
	logf("joined the always-on hub's rendezvous; waiting for its answer")
	if err := s.read(ctx, nameHelloAOH, &s.aoh); err != nil {
		return nil, err
	}
	if _, err := s.aoh.check(); err != nil {
		return nil, err
	}
	if secure.DeviceID(s.aoh.SigningKey) != c.aohHub {
		s.refuse(ctx, nameConfirmPrimary)
		return nil, fmt.Errorf("%w: the host that answered is not the one that showed the code", ErrRefused)
	}
	if err := s.agree(); err != nil {
		return nil, err
	}
	if !ed25519.Verify(s.aoh.SigningKey, helloMessage(s.transcript), s.aoh.Sig) {
		// Someone between the hosts changed a hello: no SAS is shown.
		s.refuse(ctx, nameConfirmPrimary)
		return nil, fmt.Errorf("%w: the always-on hub did not sign this exchange", ErrRefused)
	}
	if err := s.confirm(ctx, a.Confirm, nameConfirmPrimary, nameConfirmAOH, func(t []byte) confirmation {
		msg := confirmMessage(RolePrimary, t)
		return confirmation{OK: true, Sig: ed25519.Sign(a.Self.Identity.Signing, msg), RelaySig: ed25519.Sign(a.Self.Identity.RelayAuth, msg)}
	}); err != nil {
		return nil, err
	}
	var ac confirmation
	if err := s.read(ctx, nameConfirmAOH, &ac); err != nil {
		return nil, err
	}
	if !ac.OK {
		return nil, fmt.Errorf("%w: the always-on hub did not confirm the code", ErrRefused)
	}
	if !ed25519.Verify(s.aoh.SigningKey, confirmMessage(RoleAOH, s.transcript), ac.Sig) {
		return nil, fmt.Errorf("%w: the always-on hub confirmed another exchange", ErrRefused)
	}
	return s, nil
}

// rotate is a start-over's rotation: when the epoch a keybox went out
// under to the dropped AOH (RotateFrom) is still current, the key is
// rotated so that AOH's key opens nothing new. A crash after the rotation
// finds RotateFrom no longer current on the next run: one rotation per key
// that went out.
func (a *Accept) rotate(ctx context.Context, st *State) error {
	ks, err := peer.OpenKeyStore(a.HubDir)
	if err != nil {
		return err
	}
	if k, ok := ks.Current(); ok && k.Epoch == st.RotateFrom {
		if _, err := ks.Rotate(ctx); err != nil {
			return err
		}
		if err := a.step(stepRotated); err != nil {
			return err
		}
	}
	st.RotateFrom = 0
	return save(a.HubDir, *st)
}

// retire deletes the zones of the dropped links (gone already is fine) and
// then forgets them. A crash in between deletes them again on the next run.
func (a *Accept) retire(ctx context.Context, st *State) error {
	if err := a.step(stepRetiring); err != nil {
		return err
	}
	for _, id := range st.RetiredLinks {
		err := a.Relay.DeletePeerZone(ctx, transport.PeerZone(id))
		if err != nil && !errors.Is(err, transport.ErrZoneForbidden) {
			return relayError("removing a dropped link's zone", err)
		}
	}
	if err := a.step(stepRetired); err != nil {
		return err
	}
	st.RetiredLinks = nil
	return save(a.HubDir, *st)
}

// finish runs the steps after the confirmations from st.Linking on: the
// zone and the AOH's invite, the keyboxes, the AOH's joined record. s is the
// handshake's session, nil on a resume (rebuilt from st.Rendezvous).
func (a *Accept) finish(ctx context.Context, st State, s *session) (Result, error) {
	zone := transport.PeerZone(st.WorkspaceLinkID)
	if s == nil && (st.Linking == stepZone || st.Linking == stepKeyboxes || st.Linking == stepAcked || st.Linking == stepAckedKeysOut) {
		// A resume whose AOH already wrote joined for this run (it took an
		// invite and a keybox from before the crash): the link is done.
		acked, err := a.linkAcked(ctx, st)
		if err != nil {
			return Result{State: st}, err
		}
		if acked {
			logf("the always-on hub already confirmed the link")
			return a.complete(ctx, st)
		}
	}
	res := Result{State: st}
	if st.RotateFrom != 0 {
		if err := a.rotate(ctx, &st); err != nil {
			return res, err
		}
	}
	if len(st.RetiredLinks) > 0 {
		if err := a.retire(ctx, &st); err != nil {
			return res, err
		}
	}
	if st.Linking == stepZone {
		if s == nil {
			if st.Rendezvous == nil {
				return res, fmt.Errorf("aoh/link: %s misses the rendezvous of its unfinished link", StateFileName)
			}
			c, err := parseCode(st.Rendezvous.Code)
			if err != nil {
				return res, err
			}
			s = newSession(a.Relay, c, pollOf(a.Poll))
			s.transcript = st.Rendezvous.Transcript
		}
		logf("both hosts confirmed; opening the workspace zone")
		if err := a.Relay.CreatePeerZone(ctx, zone); err != nil {
			return res, relayError("creating the workspace zone", err)
		}
		token, _, err := a.Relay.InvitePeerHost(ctx, zone)
		if err != nil {
			return res, relayError("inviting the always-on hub", err)
		}
		inv := invite{WorkspaceLinkID: st.WorkspaceLinkID, Token: token, AckNonce: st.AckNonce}
		inv.Sig = ed25519.Sign(a.Self.Identity.Signing, inviteMessage(s.transcript, inv))
		if err := a.step(stepInvite); err != nil {
			return res, err
		}
		if err := s.write(ctx, nameInvite, inv); err != nil {
			if errors.Is(err, transport.ErrZoneForbidden) {
				return res, fmt.Errorf("%w: the always-on hub ended the link; run aoh link on it again and accept the new code", ErrRefused)
			}
			return res, err
		}
		if err := a.step(stepZone); err != nil {
			return res, err
		}
		st.Linking, st.Rendezvous = stepKeyboxes, nil
		if err := save(a.HubDir, st); err != nil {
			return res, err
		}
	}
	if st.Linking == stepKeyboxes {
		noKey, err := a.sendKeys(ctx, zone, &st)
		res.NoKey = noKey
		if err != nil {
			return res, err
		}
		if err := a.step(stepDelivered); err != nil {
			return res, err
		}
		st.Linking, st.NoKey = stepAck, noKey
		if err := save(a.HubDir, st); err != nil {
			return res, err
		}
	}
	res.State, res.NoKey = st, st.NoKey
	if err := a.waitAck(ctx, zone, st); err != nil {
		return res, err
	}
	st.Linking, st.NoKey = "", nil
	st.LinkedAt = time.Now().UTC()
	if err := save(a.HubDir, st); err != nil {
		return res, err
	}
	res.State = st
	logf("the always-on hub is linked")
	return res, nil
}

const defaultAckWait = 2 * time.Minute

// waitAck waits for the AOH's joined record: sealed under a workspace key
// this primary holds and signed by the AOH. ErrWaitingForAOH when it does
// not come within AckWait; the state stays at stepAck for a resume.
func (a *Accept) waitAck(ctx context.Context, zone string, st State) error {
	wait := a.AckWait
	if wait <= 0 {
		wait = defaultAckWait
	}
	match, err := a.joinedOf(st)
	if err != nil {
		return err
	}
	wctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	r := &zoneReader{relay: a.Relay, zone: zone, poll: pollOf(a.Poll)}
	_, err = r.wait(wctx, match)
	if err != nil && wctx.Err() != nil && ctx.Err() == nil {
		logf("the keys are out; waiting for the always-on hub to confirm")
		return ErrWaitingForAOH
	}
	return err
}

// joinedOf matches the AOH's joined record for st's run: signed by st's
// AOH over the link, st's AckNonce and the epoch its keyboxes went out
// under.
func (a *Accept) joinedOf(st State) (func(transport.Stored) bool, error) {
	ks, err := peer.OpenKeyStore(a.HubDir)
	if err != nil {
		return nil, err
	}
	name := joinedName(st.AOH.HubID)
	msg := joinedMessage(st.WorkspaceLinkID, st.AOH.HubID, st.AckNonce, st.KeyOutEpoch)
	return func(s transport.Stored) bool {
		if s.Name != name {
			return false
		}
		plain, err := peer.Open(ks, name, s.Envelope)
		if err != nil {
			return false
		}
		var j joined
		return json.Unmarshal(plain, &j) == nil && ed25519.Verify(st.AOH.SigningKey, msg, j.Sig)
	}, nil
}

// ackChecks bounds linkAcked's tries through a relay that is briefly
// unavailable or rate limits.
const ackChecks = 5

// linkAcked reports whether st's AOH already wrote its joined for st's run
// (one read of the zone, not a wait). No key out means no joined; the zone
// already gone (forbidden) means none either. A relay briefly unavailable
// or rate limiting is retried (ackChecks); any other error is returned.
func (a *Accept) linkAcked(ctx context.Context, st State) (bool, error) {
	if st.Linking == stepAcked || st.Linking == stepAckedKeysOut {
		return true, nil
	}
	if st.KeyOutEpoch == 0 || len(st.AckNonce) == 0 {
		return false, nil
	}
	match, err := a.joinedOf(st)
	if err != nil {
		return false, err
	}
	r := &zoneReader{relay: a.Relay, zone: transport.PeerZone(st.WorkspaceLinkID), seen: map[string]transport.Stored{}}
	for try := 1; ; try++ {
		err := r.pull(ctx)
		if err == nil {
			break
		}
		if errors.Is(err, transport.ErrZoneForbidden) {
			return false, nil
		}
		if try == ackChecks || (!errors.Is(err, transport.ErrUnavailable) && !errors.Is(err, transport.ErrRateLimited)) {
			return false, err
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(pollOf(a.Poll)):
		}
	}
	for _, s := range r.seen {
		if match(s) {
			return true, nil
		}
	}
	return false, nil
}

// complete marks a link its AOH already confirmed as done. The link's own
// rendezvous steps never run again: the AOH finished and deleted its
// rendezvous, so re-writing the invite would fail on every try. Left
// before the stepAck save, the ack is saved first (stepAcked: no later run
// needs joined again, and a start-over stays refused), then the phones get
// their readers and keyboxes (phoneKeys) and the phones without a key are
// computed again; past stepAck they are reported as saved. Then only what
// is still owed from an earlier start-over (rotation, retirement) runs.
func (a *Accept) complete(ctx context.Context, st State) (Result, error) {
	if err := a.markAcked(&st); err != nil {
		return Result{State: st}, err
	}
	if st.Linking == stepAcked {
		noKey, err := a.phoneKeys(ctx, transport.PeerZone(st.WorkspaceLinkID), &st)
		if err != nil {
			return Result{State: st, NoKey: noKey}, err
		}
		st.NoKey = noKey
	}
	res := Result{State: st, NoKey: st.NoKey}
	if st.RotateFrom != 0 {
		if err := a.rotate(ctx, &st); err != nil {
			return res, err
		}
	}
	if len(st.RetiredLinks) > 0 {
		if err := a.retire(ctx, &st); err != nil {
			return res, err
		}
	}
	st.Linking, st.Rendezvous, st.NoKey = "", nil, nil
	st.LinkedAt = time.Now().UTC()
	if err := save(a.HubDir, st); err != nil {
		return res, err
	}
	res.State = st
	return res, nil
}

// markAcked saves that the AOH confirmed the link (stepAcked) unless it
// already is, so no later run needs its joined record again (the relay
// drops it in time) and a start-over stays refused. From stepAck the keys
// are out and NoKey saved (stepAckedKeysOut); before it they are still
// owed (stepAcked).
func (a *Accept) markAcked(st *State) error {
	switch st.Linking {
	case stepAcked, stepAckedKeysOut:
		return nil
	case stepAck:
		st.Linking = stepAckedKeysOut
	default:
		st.Linking = stepAcked
	}
	st.Rendezvous = nil
	return save(a.HubDir, *st)
}

// finishIfAcked guards a start-over: when the unfinished link's AOH has
// already confirmed it (its joined for that run is in the zone, so it has
// finished its side and would never re-link), that link is completed
// instead and the other AOH's code refused, rather than deleting the zone
// of a live AOH. The result carries that link's phones without a key.
//
// Not closed (a v1 limit; unlinking, Task 35, is the way out): a joined
// written after the last check, before the start-over is saved, until the
// old zone is deleted strands that AOH. The deletion runs in finish after
// the rotation, so a failure there stretches the window to the owner's
// next resume.
func (a *Accept) finishIfAcked(ctx context.Context, prev State, s *session) (Result, error) {
	acked, err := a.linkAcked(ctx, prev)
	if err != nil || !acked {
		return Result{}, err
	}
	// Saved before the refusal goes out: a crash while writing it leaves
	// the old link known confirmed.
	if err := a.markAcked(&prev); err != nil {
		// The code is refused all the same, and its AOH told so.
		if s != nil {
			a.refuse(ctx, s)
		}
		return Result{State: prev}, errors.Join(fmt.Errorf("%w (%s): its link was confirmed, so this code was not used", ErrLinkedElsewhere, prev.AOH.HubID), err)
	}
	if s != nil {
		if err := a.step(stepRefusing); err != nil {
			return Result{State: prev}, err
		}
		// Told before the completion, which may stall (phone readers,
		// keyboxes, the retirement): the new AOH waits for nothing.
		a.refuse(ctx, s)
	}
	logf("the always-on hub of the unfinished link confirmed it; that link is done")
	res, err := a.complete(ctx, prev)
	if err != nil {
		// Refused all the same: the old AOH holds the link; its rest is
		// for a resume.
		return res, fmt.Errorf("%w (%s): its link was confirmed, so this code was not used; finishing that link: %w", ErrLinkedElsewhere, prev.AOH.HubID, err)
	}
	return res, fmt.Errorf("%w (%s): its link finished, so this code was not used; unlinking it is not available yet", ErrLinkedElsewhere, prev.AOH.HubID)
}

// refuse tells the AOH of a confirmed code that the primary will not link
// it (the invite it waits for, marked refused; sealed under the rendezvous
// key like every rendezvous record, so the relay cannot forge one, and not
// signed: a refusal only ends that run), so its run ends at once instead
// of at the run timeout with its link lock held. Best effort: the run
// timeout still ends it.
func (a *Accept) refuse(ctx context.Context, s *session) {
	if err := s.write(ctx, nameInvite, invite{Refused: true}); err != nil {
		logf("the always-on hub was not told of the refusal (%v); its aoh link ends at its timeout", err)
	}
}

// sendKeys takes the current workspace key (the first one when there is
// none: only here, under the link lock, so two runs never make two), makes
// the linked phones readers and writes the keyboxes for the AOH and them.
// Each phone's link is checked again right before it becomes a reader and
// right before its keybox is written; one unlinked in between loses the
// reader role again. A phone unlinked after that is Task 34's (hub unlink
// removes the reader and asks for a rotation). The phones left without a
// keybox are returned with the reason.
func (a *Accept) sendKeys(ctx context.Context, zone string, st *State) ([]PhoneSkip, error) {
	ks, err := peer.OpenKeyStore(a.HubDir)
	if err != nil {
		return nil, err
	}
	k, ok := ks.Current()
	if !ok {
		if k, err = ks.Rotate(ctx); err != nil {
			return nil, err
		}
	}
	return a.writeKeys(ctx, zone, st, k, true)
}

// phoneKeys is sendKeys for a link its AOH already confirmed: the AOH's
// joined proves only that it took its own keybox, so the phones linked now
// still become readers and get theirs, under the key that went out to the
// AOH (st.KeyOutEpoch: no rotation, KeyOutEpoch stays). The phones without
// a key are computed again, so a list lost to a crash before the stepAck
// save is reported all the same. A refused keybox fails the run as in
// sendKeys; the link stays pending and the next run tries again.
func (a *Accept) phoneKeys(ctx context.Context, zone string, st *State) ([]PhoneSkip, error) {
	ks, err := peer.OpenKeyStore(a.HubDir)
	if err != nil {
		return nil, err
	}
	k, ok := ks.Key(st.KeyOutEpoch)
	if !ok {
		return nil, fmt.Errorf("aoh/link: the key ring has no key of epoch %d, the one the always-on hub took", st.KeyOutEpoch)
	}
	noKey, err := a.writeKeys(ctx, zone, st, k, false)
	if err == nil {
		return noKey, nil
	}
	const pending = "aoh/link: the always-on hub confirmed the link, but the phones' keys are pending"
	var refused *keyboxRefusedError
	if errors.As(err, &refused) {
		return noKey, fmt.Errorf("%s (%w): retry with watchtower aoh accept --resume, or unlink phone %q (%s), whose keybox the relay refuses", pending, err, refused.phone.Name, refused.phone.DeviceID)
	}
	return noKey, fmt.Errorf("%s (%w): retry with watchtower aoh accept --resume", pending, err)
}

// writeKeys makes the linked phones readers of zone and writes their
// keyboxes under k, and the AOH's too when withAOH.
func (a *Accept) writeKeys(ctx context.Context, zone string, st *State, k peer.WorkspaceKey, withAOH bool) ([]PhoneSkip, error) {
	var err error
	payload, err := peer.EncodeKeyPayload(k)
	if err != nil {
		return nil, err
	}
	defer clear(payload)
	me := secure.DeviceID(a.Self.Identity.Signing.Public().(ed25519.PublicKey))

	var phones []Phone
	if a.Phones != nil {
		if phones, err = a.Phones(); err != nil {
			return nil, fmt.Errorf("aoh/link: listing the linked phones: %w", err)
		}
	}
	var noKey []PhoneSkip
	skip := func(p Phone, why string) {
		noKey = append(noKey, PhoneSkip{DeviceID: p.DeviceID, Name: p.Name, Reason: why})
	}
	linked := func(p Phone) (bool, error) {
		if a.PhoneLinked == nil {
			return true, nil
		}
		ok, err := a.PhoneLinked(p.DeviceID)
		if err != nil {
			return false, fmt.Errorf("aoh/link: checking a phone's link: %w", err)
		}
		return ok, nil
	}
	type member struct {
		id    secure.ID
		kx    *ecdh.PublicKey
		phone *Phone
	}
	aohID, _ := secure.ParseID(st.AOH.HubID)
	aohKX, err := ecdh.X25519().NewPublicKey(st.AOH.AgreementKey)
	if err != nil {
		return nil, ErrRefused
	}
	var members []member
	if withAOH {
		members = append(members, member{id: aohID, kx: aohKX})
	}
	var tried int
	var forbidden error
	var hubIDs []Phone // refused as no phone; reported once the zone is known ours
	for _, p := range phones {
		id, err := secure.ParseID(p.DeviceID)
		kx, kerr := ecdh.X25519().NewPublicKey(p.AgreementKey)
		switch {
		case err != nil || kerr != nil:
			skip(p, SkipBadKeys)
			continue
		case p.RelayID == "":
			skip(p, SkipNeedsRelay)
			continue
		}
		if ok, err := linked(p); err != nil {
			return noKey, err
		} else if !ok {
			skip(p, SkipUnlinked)
			continue
		}
		tried++
		// Recorded before the relay call, so a grant whose answer is lost
		// (a crash, an outage) is still revoked when the phone is unlinked
		// (Task 34); the key keeper retries a grant not yet confirmed.
		if err := changeReaders(ctx, a.HubDir, func(r readerGrants) { r.pending(p.DeviceID, p.RelayID) }); err != nil {
			return noKey, err
		}
		if err := a.Relay.AddPeerReader(ctx, zone, p.RelayID); err != nil {
			if errors.Is(err, transport.ErrZoneForbidden) || errors.Is(err, transport.ErrNotFound) {
				// No grant was made: nothing for an unlink to take back.
				if err := changeReaders(ctx, a.HubDir, func(r readerGrants) { r.refused(p.DeviceID, p.RelayID) }); err != nil {
					return noKey, err
				}
			}
			if errors.Is(err, transport.ErrZoneForbidden) {
				// The relay checks the caller's right on the zone first,
				// so this is a registered device that is no phone (a
				// hub's id); unless every phone gets it (below).
				forbidden = err
				hubIDs = append(hubIDs, p)
				continue
			}
			if errors.Is(err, transport.ErrNotFound) {
				skip(p, SkipNotOnRelay) // the relay has no such device
				continue
			}
			return noKey, relayError("adding a phone reader", err)
		}
		if err := changeReaders(ctx, a.HubDir, func(r readerGrants) { r.added(p.DeviceID, p.RelayID) }); err != nil {
			// The grant is in the file as pending: the key keeper makes it
			// again and confirms it, so the link goes on.
			logf("a phone's reader grant stays unconfirmed for now: %v", err)
		}
		members = append(members, member{id: id, kx: kx, phone: &p})
	}
	// ErrZoneForbidden also means "this host may not manage the zone" (a
	// zone gone, or this host no member). With every phone refused that
	// way, one read of the zone tells the two apart: refused too, the run
	// fails rather than finishing with no phone keybox.
	if tried > 0 && len(hubIDs) == tried {
		if _, err := a.Relay.Changes(ctx, zone, 0); err != nil {
			if errors.Is(err, transport.ErrZoneForbidden) {
				return noKey, fmt.Errorf("aoh/link: the relay refused every phone as a reader of the link's zone and the zone itself; this host may not manage it: %w", relayError("adding a phone reader", forbidden))
			}
			return noKey, relayError("checking the link's zone", err)
		}
	}
	for _, p := range hubIDs {
		skip(p, SkipHubID)
	}
	if err := a.step(stepKeyboxes); err != nil {
		return noKey, err
	}
	items := make([]transport.SaveItem, 0, len(members))
	owners := make([]*Phone, 0, len(members))
	for _, m := range members {
		if m.phone != nil {
			if ok, err := linked(*m.phone); err != nil {
				return noKey, err
			} else if !ok {
				// The readers file keeps it on a failure: the key keeper
				// removes it on its next tick.
				if err := a.Relay.RemovePeerReader(ctx, zone, m.phone.RelayID); err != nil {
					logf("a phone unlinked during the link keeps its reader role for now (%v)", relayError("removing a phone reader", err))
				}
				skip(*m.phone, SkipUnlinked)
				continue
			}
		}
		name := peer.KeyboxName(m.id.String(), k.Epoch)
		rec, err := secure.SealPeerKeybox(zone, name, m.kx, me, m.id, k.Epoch, payload, a.Self.Identity.Signing)
		if err != nil {
			return noKey, err
		}
		items = append(items, transport.SaveItem{Record: rec})
		owners = append(owners, m.phone)
	}
	if len(noKey) > 0 {
		logf("%d linked phone(s) got no keybox", len(noKey))
	}
	// Recorded before the first keybox can go out, and kept for good: a
	// start-over rotates away from this epoch (startOver).
	if st.KeyOutEpoch != k.Epoch {
		st.KeyOutEpoch = k.Epoch
		if err := save(a.HubDir, *st); err != nil {
			return noKey, err
		}
	}
	if len(items) == 0 {
		return noKey, nil
	}
	outs, err := a.Relay.Save(ctx, items)
	if err != nil {
		return noKey, relayError("writing the keyboxes", err)
	}
	for i, o := range outs {
		if o.Refused == nil {
			continue
		}
		err := relayError("writing the keyboxes", o.Refused)
		if i < len(owners) && owners[i] != nil {
			return noKey, &keyboxRefusedError{phone: *owners[i], err: err}
		}
		return noKey, err
	}
	return noKey, nil
}

// keyboxRefusedError is a phone's keybox the relay refused: the phone a
// pending link names for the owner to unlink.
type keyboxRefusedError struct {
	phone Phone
	err   error
}

func (e *keyboxRefusedError) Error() string {
	return fmt.Sprintf("phone %q (%s): %v", e.phone.Name, e.phone.DeviceID, e.err)
}

func (e *keyboxRefusedError) Unwrap() error { return e.err }
