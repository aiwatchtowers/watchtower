package link

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"watchtower/internal/aoh/peer"
	"watchtower/internal/hub/secure"
	"watchtower/internal/hub/transport"
)

// Link is the AOH's side of the workspace link (`watchtower aoh link`).
type Link struct {
	HubDir string
	Self   Host
	Relay  Relay
	// ShowCode shows the link code to the owner (once; never logged) with
	// its invite's expiry on the relay clock.
	ShowCode func(code string, expiresAt time.Time)
	// Confirm asks the owner whether the SAS matches the primary's.
	Confirm func(ctx context.Context, sas string) (bool, error)
	// OnLinked runs once aoh.json is written: the seed start (Task 17)
	// hooks in here. Its error is returned; the link stays.
	OnLinked func(ctx context.Context, st State) error
	// Poll is how often the rendezvous is read (default 2 s).
	Poll time.Duration

	// hook, in tests, runs at stepSaved; an error stands for a crash there.
	hook func(step string) error
}

// Run links this AOH to the primary that accepts its code.
func (l *Link) Run(ctx context.Context) (State, error) {
	ctx, cancel := context.WithTimeout(ctx, runTimeout)
	defer cancel()
	unlock, err := lock(ctx, l.HubDir)
	if err != nil {
		return State{}, err
	}
	defer unlock()
	prev, had, err := Load(l.HubDir)
	switch {
	case err != nil:
		return State{}, err
	case had && prev.Role == RoleAOH && prev.Linking != "":
		// A run that died after aoh.json, or whose OnLinked failed: joined
		// and OnLinked again (both idempotent), then done. A link the
		// primary dropped meanwhile is cleared and a new one starts.
		logf("finishing the workspace link left unfinished")
		st, err := l.finish(ctx, prev)
		if !errors.Is(err, ErrLinkDropped) {
			return st, err
		}
		logf("the primary dropped that link; starting a new one")
	case had && prev.Role == RoleAOH:
		// Finished: joined again only (its record may have expired); the
		// link stays whatever the relay answers.
		if err := l.ack(ctx, prev); err != nil {
			return State{}, fmt.Errorf("%w; telling the primary again failed: %w", ErrAlreadyLinked, err)
		}
		return State{}, ErrAlreadyLinked
	case had:
		return State{}, ErrAlreadyLinked
	}
	if !had {
		// A removal's drop that crashed after aoh.json went left its
		// readers and progress files (and its ring, which receiveKeys
		// replaces): never carried into this link (as Accept does).
		es, err := LoadRemoved(l.HubDir)
		if err == nil {
			err = eraseLeftKeys(l.HubDir, es)
		}
		if err != nil {
			return State{}, err
		}
	}
	c := linkCode{rid: newID(), aohHub: secure.DeviceID(l.Self.Identity.Signing.Public().(ed25519.PublicKey))}
	c.rendezvous = c.rid.String()
	copy(c.nonce[:], randomNonce())
	s := newSession(l.Relay, c, pollOf(l.Poll))
	if err := l.Relay.CreatePeerZone(ctx, s.zone); err != nil {
		return State{}, relayError("opening the rendezvous", err)
	}
	defer func() {
		// Best effort on every exit: the rendezvous holds nothing after the
		// link, and its invite dies with it.
		dctx, dcancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupWait)
		defer dcancel()
		if err := l.Relay.DeletePeerZone(dctx, s.zone); err != nil {
			logf("the rendezvous zone was not removed (%v); its invite expires on its own", relayError("removing the rendezvous", err))
		}
	}()
	token, expires, err := l.Relay.InvitePeerHost(ctx, s.zone)
	if err != nil {
		return State{}, relayError("inviting the primary", err)
	}
	c.token = token
	s.code = c
	l.ShowCode(c.encode(), expires)
	logf("link code shown; waiting for the primary")

	if err := s.read(ctx, nameHelloPrimary, &s.prim); err != nil {
		return State{}, err
	}
	if _, err := s.prim.check(); err != nil {
		return State{}, err
	}
	// The primary's keys are in hand before the confirm nonce is drawn, and
	// the code's hub id committed this host's signing key before the
	// primary showed anything: neither side picks its part after seeing the
	// other's.
	s.aoh = helloOf(l.Self)
	s.aoh.ConfirmNonce = randomNonce()
	if err := s.agree(); err != nil {
		return State{}, err
	}
	s.aoh.Sig = ed25519.Sign(l.Self.Identity.Signing, helloMessage(s.transcript))
	if err := s.write(ctx, nameHelloAOH, s.aoh); err != nil {
		return State{}, err
	}
	logf("primary answered; asking the owner to compare the code")
	if err := s.confirm(ctx, l.Confirm, nameConfirmAOH, nameConfirmPrimary, func(t []byte) confirmation {
		return confirmation{OK: true, Sig: ed25519.Sign(l.Self.Identity.Signing, confirmMessage(RoleAOH, t))}
	}); err != nil {
		return State{}, err
	}
	var pc confirmation
	if err := s.read(ctx, nameConfirmPrimary, &pc); err != nil {
		return State{}, err
	}
	msg := confirmMessage(RolePrimary, s.transcript)
	if !pc.OK {
		return State{}, fmt.Errorf("%w: the primary did not confirm the code", ErrRefused)
	}
	if !ed25519.Verify(s.prim.SigningKey, msg, pc.Sig) || !ed25519.Verify(s.prim.RelayAuthKey, msg, pc.RelaySig) {
		return State{}, fmt.Errorf("%w: the primary confirmed another exchange", ErrRefused)
	}
	logf("both hosts confirmed; waiting for the workspace invite")

	var inv invite
	if err := s.read(ctx, nameInvite, &inv); err != nil {
		return State{}, err
	}
	if inv.Refused {
		// Sealed under the rendezvous key: only a holder of this code
		// wrote it, and believing it only ends this run.
		return State{}, fmt.Errorf("%w: the primary is linked to another always-on hub; this code was not used", ErrRefused)
	}
	if inv.WorkspaceLinkID == "" || len(inv.AckNonce) == 0 || !ed25519.Verify(s.prim.SigningKey, inviteMessage(s.transcript, inv), inv.Sig) {
		return State{}, fmt.Errorf("%w: the workspace invite is not the primary's", ErrRefused)
	}
	zone := transport.PeerZone(inv.WorkspaceLinkID)
	if err := l.Relay.JoinPeerZone(ctx, zone, inv.Token); err != nil {
		return State{}, relayError("joining the workspace zone", err)
	}
	if err := l.receiveKeys(ctx, zone, s); err != nil {
		return State{}, err
	}

	// Recorded with joined and OnLinked still to run (stepAck): a crash
	// from here on is finished by the next aoh link, without a new code.
	st := State{WorkspaceLinkID: inv.WorkspaceLinkID, Role: RoleAOH, Primary: s.prim.keys(), AOH: s.aoh.keys(),
		PrimaryRelayAuthKey: s.prim.RelayAuthKey, Linking: stepAck, AckNonce: inv.AckNonce, LinkedAt: time.Now().UTC()}
	if err := save(l.HubDir, st); err != nil {
		return State{}, err
	}
	if l.hook != nil {
		if err := l.hook(stepSaved); err != nil {
			return State{}, err
		}
	}
	return l.finish(ctx, st)
}

// finish runs the AOH's last step: joined for the primary, then OnLinked,
// then clears Linking. A failure keeps the step for the next aoh link.
func (l *Link) finish(ctx context.Context, st State) (State, error) {
	if err := l.ack(ctx, st); err != nil {
		if errors.Is(err, transport.ErrZoneForbidden) {
			// The zone is gone or this AOH is out of it (the relay's only
			// FORBIDDEN for a peer-zone save): the primary dropped this
			// link (a start-over) before it ever finished. Only that
			// answer clears it; any other error keeps it.
			if rerr := os.Remove(filepath.Join(l.HubDir, StateFileName)); rerr != nil {
				return st, fmt.Errorf("aoh/link: clearing a dropped link: %w", rerr)
			}
			return State{}, fmt.Errorf("%w (%w)", ErrLinkDropped, err)
		}
		return st, fmt.Errorf("aoh/link: the keys are here, but telling the primary failed (%w); run aoh link again to retry", err)
	}
	logf("linked to the primary")
	if l.OnLinked != nil {
		if err := l.OnLinked(ctx, st); err != nil {
			return st, fmt.Errorf("aoh/link: the keys are here, but starting the first copy failed (%w); run aoh link again to retry", err)
		}
	}
	st.Linking = ""
	if err := save(l.HubDir, st); err != nil {
		return st, err
	}
	return st, nil
}

// receiveKeys waits for this AOH's keyboxes in the workspace zone, opens
// them and adds their keys to the ring.
func (l *Link) receiveKeys(ctx context.Context, zone string, s *session) error {
	me := s.code.aohHub
	primHub := secure.DeviceID(s.prim.SigningKey)
	prefix := peer.KeyboxPrefix + me.String() + "/"
	r := &zoneReader{relay: l.Relay, zone: zone, poll: s.reader.poll}
	if _, err := r.wait(ctx, func(st transport.Stored) bool { _, ok := keyboxEpoch(st.Name, prefix); return ok }); err != nil {
		return err
	}
	var names []string
	for name := range r.seen {
		if _, ok := keyboxEpoch(name, prefix); ok {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	var keys []peer.WorkspaceKey
	for _, name := range names {
		epoch, _ := keyboxEpoch(name, prefix)
		hdrEpoch, plain, err := secure.OpenPeerKeybox(name, r.seen[name].Envelope, l.Self.Identity.Agreement, primHub, me, s.prim.SigningKey)
		if err != nil {
			return fmt.Errorf("%w: a keybox that is not the primary's", ErrRefused)
		}
		k, err := peer.DecodeKeyPayload(plain)
		clear(plain)
		if err != nil {
			return err
		}
		if k.Epoch != epoch || hdrEpoch != epoch {
			return fmt.Errorf("%w: a keybox whose epoch disagrees with its name", ErrRefused)
		}
		keys = append(keys, k)
	}
	// No aoh.json here (receiveKeys runs only on a fresh link, under the
	// link lock): a ring left on disk is from a link that never finished
	// (dropped, or aoh.json lost); the confirmed keyboxes replace it. A
	// crash between the removal and the Adds leaves no ring and no
	// aoh.json: the next aoh link is a fresh one.
	if err := os.Remove(filepath.Join(l.HubDir, peer.KeyRingFileName)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("aoh/link: replacing a key ring left without a link: %w", err)
	}
	ks, err := peer.OpenKeyStore(l.HubDir)
	if err != nil {
		return err
	}
	for _, k := range keys {
		if err := ks.Add(ctx, k); err != nil {
			return err
		}
	}
	return nil
}

// ack writes joined/<this AOH> into the workspace zone, sealed under the
// current workspace key and signed: the primary calls the link done once it
// reads it. The same record again is a no-op.
func (l *Link) ack(ctx context.Context, st State) error {
	ks, err := peer.OpenKeyStore(l.HubDir)
	if err != nil {
		return err
	}
	k, ok := ks.Current()
	if !ok {
		return fmt.Errorf("aoh/link: %s is there but the key ring holds no workspace key", StateFileName)
	}
	plain, err := json.Marshal(joined{Sig: ed25519.Sign(l.Self.Identity.Signing, joinedMessage(st.WorkspaceLinkID, st.AOH.HubID, st.AckNonce, k.Epoch))})
	if err != nil {
		return err
	}
	zone := transport.PeerZone(st.WorkspaceLinkID)
	rec, err := peer.SealRecord(k, zone, joinedName(st.AOH.HubID), plain)
	if err != nil {
		return err
	}
	return saveAll(ctx, l.Relay, "writing the joined record", []transport.SaveItem{{Record: rec}})
}
