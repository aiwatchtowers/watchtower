// Package link is the workspace link (always-on hub spec §5): the handshake
// that makes an always-on hub (AOH) a second host of the primary's
// workspace.
//
// The AOH cannot read the workspace's peer zone before it is a member, and
// only the zone's creator (the primary) can invite one, so the two hosts
// meet in a temporary rendezvous zone the AOH creates:
//
//  1. The AOH (Link) creates peer/<rendezvous>, mints an invite to it and
//     shows the link code (code.go): rendezvous id, nonce, AOH hub id,
//     invite token.
//  2. The primary (Accept) joins the rendezvous with the token and writes
//     its hello: its signing, agreement and RelayAuth public keys and relay
//     device id. Every rendezvous record is a peer record sealed under a key
//     derived from the code's nonce.
//  3. The AOH draws a confirm nonce only now and answers with its own hello
//     (keys and the confirm nonce), signed over the transcript of both
//     hellos; the primary refuses keys whose hub id is not the one in the
//     code, and a hello whose signature does not check, before it shows any
//     SAS. A relay holding a leaked code can then not swap the primary's
//     hello for its own and grind the confirm nonce until both SAS match:
//     the AOH commits to the hello it saw before either side shows a code.
//  4. Both compute the same four-digit SAS (secure.SAS, the phone link's
//     construction, the AOH in the hub's place), the owner confirms it on
//     both hosts, and each writes a confirmation signed over the transcript
//     of both hellos (the primary's also with its RelayAuth key, which the
//     AOH pins). A no on either side, or a signature over another
//     transcript, ends both runs with ErrRefused.
//  5. The primary writes aoh.json (State.Linking set, a fresh AckNonce),
//     creates peer/<workspace link>, mints an invite to it and hands it
//     over in the rendezvous with the AckNonce, signed. The AOH joins.
//  6. The primary takes its current workspace key (or makes the first one),
//     adds its linked phones as readers and writes the keyboxes
//     kb/<member>/<epoch> for the AOH and each phone (§6.5), recording
//     the epoch as KeyOutEpoch first.
//  7. The AOH opens its keybox, adds the key to its ring, writes aoh.json
//     (Linking at stepAck), writes joined/<aoh> into the workspace zone
//     (sealed under the key, signed over the link, the AckNonce and the
//     key's epoch; the primary checks it against KeyOutEpoch), runs
//     OnLinked (the seed start, Task 17), clears Linking and deletes the
//     rendezvous zone.
//  8. The primary clears Linking only once it reads that joined record;
//     until then it reports ErrWaitingForAOH and `aoh accept --resume`
//     (Run with no code) waits again.
//
// Failure and re-run: nothing is written to aoh.json before both
// confirmations, and the AOH writes it last, so a host that closes mid-link
// leaves no link; the rendezvous zone is deleted on every exit the AOH
// lives through (a crash leaves it until a v1 sweep; its invite expires in
// 15 minutes). A primary that crashes after the confirmations keeps its
// aoh.json with Linking set to the step it reached. Run with no code
// resumes from that step without a new code (the spent code and the
// transcript are kept in State.Rendezvous until the invite is out). A
// re-run with the same AOH (a new code) reuses the same workspace link id,
// re-creates the zone (idempotent for the creator), invites again, reuses
// the current key (no second epoch) and re-writes the keyboxes, which carry
// the same key for the same (member, epoch); a new AckNonce makes a joined
// record from an earlier run count for nothing. A code from another AOH
// while Linking is set starts over once confirmed (the old AOH died),
// unless the old AOH's joined for that run is in its zone (checked before
// the handshake and again right before the start-over is saved): then
// that AOH finished its side, its link is marked done without replaying
// its rendezvous steps (the phones still get their readers and keyboxes
// when the primary stopped before the stepAck save, and a rotation or
// retirement still owed runs), the new code is refused
// (ErrLinkedElsewhere) and the new AOH, waiting for its invite, gets a
// refused invite sealed under the rendezvous key (not signed) and ends at
// once, even when finishing that link fails (its rest is for a resume).
// The ack is saved (stepAcked) before the phones' keys, so neither a
// resume nor a later code needs the joined record again. A resume (no
// code) at the zone or keyboxes step whose AOH already wrote joined is
// marked done the same way. A v1 limit, fixed by unlinking
// (Task 35): a joined written after the second check, until the old zone
// is deleted, strands that AOH; the deletion runs after the save and the
// rotation, and a failure there stretches the window to the owner's next
// resume. Otherwise the new link is saved first, with the old one in RetiredLinks and the
// rotation owed in RotateFrom (KeyOutEpoch, kept across every re-run);
// then the key is rotated if that epoch is still current, and only then
// is the old zone deleted, so a crash anywhere there resumes the new link
// and never brings the deleted zone back. An AOH that dies after aoh.json,
// or whose OnLinked fails, finishes joined and OnLinked on its next aoh
// link (`aoh link --no-pair`), with no new code. If the primary dropped
// that unfinished link meanwhile (the joined write answers zone forbidden,
// which a peer-zone save gets only for a deleted zone or a non-member),
// the AOH clears aoh.json and starts a new link with a new code; any other
// error keeps it. A finished AOH never clears on such an
// answer (§6.5): aoh link on it only writes joined again (its record may
// have expired) and reports ErrAlreadyLinked. On a fresh link the AOH's
// confirmed keyboxes replace a key ring left without aoh.json (keys of a
// link that never finished); a run that ends before them leaves it. A primary whose link is done refuses another AOH
// (ErrLinkedElsewhere): unlinking is Task 35.
//
// Writers: aoh.json is written only here, by Link on the AOH and Accept on
// the primary, each under the hub dir's link lock (a second run on the same
// host gets ErrBusy; the first wins). The key ring is written by the
// primary (Rotate, only when it holds no key, under the same lock) and by
// the AOH on keybox receipt (Add: the same key again is a no-op, another
// key under a held epoch is peer.ErrEpochConflict — the stored one wins).
package link

import (
	"context"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"watchtower/internal/hub/identity"
	"watchtower/internal/hub/secure"
	"watchtower/internal/hub/transport"
)

// Relay is the relay transport a link runs over: records and peer zones.
type Relay interface {
	transport.Transport
	transport.PeerZones
}

// Host is the hub running a side of the link: its identity and its relay
// device id.
type Host struct {
	Identity identity.Identity
	RelayID  string
}

// Phone is a phone linked to the primary that gets a keybox: its device id
// (the hub link's), relay device id and agreement public key.
type Phone struct {
	DeviceID     string
	Name         string
	RelayID      string
	AgreementKey []byte
}

// Errors of a link run.
var (
	// ErrRefused: a SAS was declined on either host, or the other side's
	// keys or signature did not match what this side confirmed.
	ErrRefused = errors.New("aoh/link: the workspace link was refused")
	// ErrCodeUnusable: the code's rendezvous is gone or its invite was
	// used or expired.
	ErrCodeUnusable = errors.New("aoh/link: the link code is wrong, already used or expired; run aoh link --no-pair on the always-on host for a new one")
	// ErrLinkDropped: the primary dropped this AOH's unfinished link (it
	// linked another AOH); aoh link again starts a new one with a new code.
	ErrLinkDropped = errors.New("aoh/link: the primary dropped this unfinished link; run aoh link --no-pair for a new code")
	// ErrAlreadyLinked: this AOH already holds a workspace link.
	ErrAlreadyLinked = errors.New("aoh/link: this host already has a workspace link")
	// ErrLinkedElsewhere: this primary is linked to another AOH.
	ErrLinkedElsewhere = errors.New("aoh/link: this workspace is linked to another always-on hub")
	// ErrNoLinkToResume: aoh accept without a code on a host with no
	// unfinished workspace link.
	ErrNoLinkToResume = errors.New("aoh/link: no unfinished workspace link to resume; run aoh accept with the code the always-on host shows")
	// ErrWaitingForAOH: the keys are out but the AOH has not said it holds
	// them yet; aoh accept --resume finishes once it does.
	ErrWaitingForAOH = errors.New("aoh/link: waiting for the always-on host to confirm it holds the key; run aoh accept --resume later")
	// ErrIsAOH: aoh accept on a host that is an AOH itself.
	ErrIsAOH = errors.New("aoh/link: this host is an always-on hub; accept the link on the primary")
)

// Record names in the rendezvous zone.
const (
	nameHelloPrimary   = "hello/primary"
	nameHelloAOH       = "hello/aoh"
	nameConfirmPrimary = "confirm/primary"
	nameConfirmAOH     = "confirm/aoh"
	nameInvite         = "invite"
)

const (
	// runTimeout bounds a whole run: the code's 15 minutes and the rest.
	runTimeout             = 20 * time.Minute
	defaultPoll            = 2 * time.Second
	cleanupWait            = 10 * time.Second
	rendezvousEpoch uint32 = 1
)

type hello struct {
	SigningKey   ed25519.PublicKey `json:"signing_key"`
	AgreementKey []byte            `json:"agreement_key"`
	RelayAuthKey ed25519.PublicKey `json:"relay_auth_key"`
	RelayID      string            `json:"relay_id"`
	ConfirmNonce []byte            `json:"confirm_nonce,omitempty"`
	// Sig (the AOH's hello only) is the AOH's signing key over the
	// transcript (helloMessage): its keys and confirm nonce, and the
	// primary's hello as the AOH read it. The code's hub id commits that
	// key, so the primary checks it before it shows any SAS.
	Sig []byte `json:"sig,omitempty"`
}

type confirmation struct {
	OK       bool   `json:"ok"`
	Sig      []byte `json:"sig,omitempty"`
	RelaySig []byte `json:"relay_sig,omitempty"`
}

type invite struct {
	// Refused (no other field) is the primary's answer that it will not
	// link this AOH after all.
	Refused         bool   `json:"refused,omitempty"`
	WorkspaceLinkID string `json:"workspace_link_id"`
	Token           string `json:"token"`
	AckNonce        []byte `json:"ack_nonce"`
	Sig             []byte `json:"sig"`
}

func helloOf(h Host) hello {
	return hello{
		SigningKey:   h.Identity.Signing.Public().(ed25519.PublicKey),
		AgreementKey: h.Identity.Agreement.PublicKey().Bytes(),
		RelayAuthKey: h.Identity.RelayAuth.Public().(ed25519.PublicKey),
		RelayID:      h.RelayID,
	}
}

func (h hello) check() (*ecdh.PublicKey, error) {
	if len(h.SigningKey) != ed25519.PublicKeySize || len(h.RelayAuthKey) != ed25519.PublicKeySize || h.RelayID == "" {
		return nil, ErrRefused
	}
	kx, err := ecdh.X25519().NewPublicKey(h.AgreementKey)
	if err != nil {
		return nil, ErrRefused
	}
	return kx, nil
}

func (h hello) keys() HostKeys {
	return HostKeys{HubID: secure.DeviceID(h.SigningKey).String(), RelayID: h.RelayID, SigningKey: h.SigningKey, AgreementKey: h.AgreementKey}
}

// session is one run's view of the rendezvous: the code, the zone reader
// and both hellos once known.
type session struct {
	relay      Relay
	code       linkCode
	zone       string
	key        []byte
	keyID      secure.ID
	reader     *zoneReader
	prim, aoh  hello
	transcript []byte
	sas        string
}

func newSession(relay Relay, c linkCode, poll time.Duration) *session {
	key, keyID := c.rendezvousKey()
	zone := transport.PeerZone(c.rendezvous)
	return &session{relay: relay, code: c, zone: zone, key: key, keyID: keyID, reader: &zoneReader{relay: relay, zone: zone, poll: poll}}
}

func (s *session) write(ctx context.Context, name string, v any) error {
	plain, err := json.Marshal(v)
	if err != nil {
		return err
	}
	rec, err := secure.SealPeerRecord(s.zone, name, s.key, s.keyID, rendezvousEpoch, plain)
	if err != nil {
		return err
	}
	return saveAll(ctx, s.relay, "rendezvous write", []transport.SaveItem{{Record: rec}})
}

// read waits for name in the rendezvous and decodes it into v. A record
// that does not open under the code's key is not the other side's and is
// waited past.
func (s *session) read(ctx context.Context, name string, v any) error {
	st, err := s.reader.wait(ctx, func(st transport.Stored) bool {
		if st.Name != name {
			return false
		}
		_, err := secure.OpenPeer(s.key, name, st.Envelope)
		return err == nil
	})
	if err != nil {
		if errors.Is(err, transport.ErrZoneForbidden) {
			// The other side deleted the rendezvous: it ended the link.
			return fmt.Errorf("%w: the other host ended the link", ErrRefused)
		}
		return err
	}
	plain, err := secure.OpenPeer(s.key, name, st.Envelope)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(plain, v); err != nil {
		return fmt.Errorf("%w: a malformed %s record", ErrRefused, strings.SplitN(name, "/", 2)[0])
	}
	return nil
}

// agree computes the transcript and the SAS once both hellos are known. The
// AOH's hello signature (helloMessage) is not part of either.
func (s *session) agree() error {
	aohKX, err := s.aoh.check()
	if err != nil {
		return err
	}
	primKX, err := s.prim.check()
	if err != nil {
		return err
	}
	if len(s.aoh.ConfirmNonce) != 32 {
		return ErrRefused
	}
	h := sha256.New()
	for _, part := range [][]byte{[]byte("wt/aoh/link/confirm/v1"), s.code.rid[:], s.code.nonce[:], s.code.aohHub[:],
		s.aoh.SigningKey, s.aoh.AgreementKey, s.aoh.RelayAuthKey, []byte(s.aoh.RelayID),
		s.prim.SigningKey, s.prim.AgreementKey, s.prim.RelayAuthKey, []byte(s.prim.RelayID), s.aoh.ConfirmNonce} {
		var n [4]byte
		binary.BigEndian.PutUint32(n[:], uint32(len(part)))
		h.Write(n[:])
		h.Write(part)
	}
	s.transcript = h.Sum(nil)
	s.sas = secure.SAS(s.code.aohHub, s.code.nonce[:], s.aoh.SigningKey, aohKX, s.prim.SigningKey, primKX, s.aoh.ConfirmNonce)
	return nil
}

// helloMessage is what the AOH signs in its hello: the transcript, which
// holds both hellos' keys, the code and the AOH's confirm nonce.
func helloMessage(transcript []byte) []byte {
	return append([]byte("wt/aoh/link/hello/v1|"), transcript...)
}

// joinedName is the AOH's record in the workspace zone saying it holds the
// workspace key: the primary calls the link done only once it reads it.
func joinedName(aohHub string) string { return "joined/" + aohHub }

// joinedMessage is what the AOH signs in joined: the link, the AOH, the
// AckNonce of the invite it took and the epoch of the key it holds, so
// only this run's record, for the key this run sent, counts.
func joinedMessage(workspaceLinkID, aohHub string, ackNonce []byte, epoch uint32) []byte {
	return []byte("wt/aoh/link/joined/v3|" + workspaceLinkID + "|" + aohHub + "|" + hex.EncodeToString(ackNonce) +
		"|" + strconv.FormatUint(uint64(epoch), 10))
}

// joined is the plaintext of the joined record, sealed under the workspace
// key.
type joined struct {
	Sig []byte `json:"sig"`
}

func confirmMessage(role string, transcript []byte) []byte {
	return append([]byte("wt/aoh/link/confirmed/v1|"+role+"|"), transcript...)
}

func inviteMessage(transcript []byte, inv invite) []byte {
	msg := append([]byte("wt/aoh/link/invite/v1|"), transcript...)
	msg = append(msg, '|')
	msg = append(msg, inv.WorkspaceLinkID...)
	msg = append(msg, '|')
	msg = append(msg, hex.EncodeToString(inv.AckNonce)...)
	msg = append(msg, '|')
	return append(msg, inv.Token...)
}

// refuse writes this side's no, best effort: the other side then stops at
// once instead of at its timeout.
func (s *session) refuse(ctx context.Context, name string) {
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupWait)
	defer cancel()
	_ = s.write(wctx, name, confirmation{OK: false})
}

// confirm asks the owner, writes this side's answer and returns
// ErrRefused on a no. While the owner is asked, the other side's no (its
// refusal record, or the rendezvous gone) ends the prompt: ask's ctx is
// cancelled and the run ends with ErrRefused, its lock released.
func (s *session) confirm(ctx context.Context, ask func(context.Context, string) (bool, error), name, peerName string, sign func([]byte) confirmation) error {
	actx, cancel := context.WithCancel(ctx)
	defer cancel()
	refused, watched := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(watched)
		w := &zoneReader{relay: s.relay, zone: s.zone, poll: s.reader.poll}
		_, err := w.wait(actx, func(st transport.Stored) bool {
			if st.Name != peerName {
				return false
			}
			var c confirmation
			plain, err := secure.OpenPeer(s.key, st.Name, st.Envelope)
			return err == nil && json.Unmarshal(plain, &c) == nil && !c.OK
		})
		if err == nil || errors.Is(err, transport.ErrZoneForbidden) {
			close(refused)
			cancel()
		}
	}()
	ok, err := ask(actx, s.sas)
	cancel()
	<-watched
	select {
	case <-refused:
		s.refuse(ctx, name)
		return fmt.Errorf("%w: the other host declined the code", ErrRefused)
	default:
	}
	if err != nil {
		s.refuse(ctx, name)
		return err
	}
	if !ok {
		s.refuse(ctx, name)
		return fmt.Errorf("%w: the code was not confirmed on this host", ErrRefused)
	}
	return s.write(ctx, name, sign(s.transcript))
}

// zoneReader polls one zone's changes and keeps every record seen.
type zoneReader struct {
	relay Relay
	zone  string
	poll  time.Duration
	since uint64
	seen  map[string]transport.Stored
}

// wait returns the first record match takes, polling until ctx ends. A
// relay that is briefly unavailable or rate limits is waited out; any other
// refusal ends the wait.
func (z *zoneReader) wait(ctx context.Context, match func(transport.Stored) bool) (transport.Stored, error) {
	if z.seen == nil {
		z.seen = map[string]transport.Stored{}
	}
	for {
		for _, st := range z.seen {
			if match(st) {
				return st, nil
			}
		}
		err := z.pull(ctx)
		if err == nil {
			for _, st := range z.seen {
				if match(st) {
					return st, nil
				}
			}
		} else if !errors.Is(err, transport.ErrUnavailable) && !errors.Is(err, transport.ErrRateLimited) {
			return transport.Stored{}, err
		}
		select {
		case <-ctx.Done():
			return transport.Stored{}, ctx.Err()
		case <-time.After(z.poll):
		}
	}
}

func (z *zoneReader) pull(ctx context.Context) error {
	for {
		b, err := z.relay.Changes(ctx, z.zone, z.since)
		if errors.Is(err, transport.ErrTokenExpired) {
			z.since = 0
			continue
		}
		if err != nil {
			return relayError("reading the zone", err)
		}
		for _, name := range b.Deleted {
			delete(z.seen, name)
		}
		for _, st := range b.Changed {
			z.seen[st.Name] = st
		}
		z.since = b.NewSeq
		if !b.More {
			return nil
		}
	}
}

// relayError keeps a relay refusal's class (errors.Is still matches it) but
// shows only the transport's own words for it, never the zone or record
// names the transport's detail carries: the relay's refusal as it is.
func relayError(op string, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	for _, s := range []error{transport.ErrZoneForbidden, transport.ErrNotVouched, transport.ErrEntitlementInactive,
		transport.ErrRateLimited, transport.ErrUnavailable, transport.ErrNotFound, transport.ErrUnsupportedZone,
		transport.ErrUnsupportedVersion, transport.ErrMailboxQuota, transport.ErrRecordTooLarge, transport.ErrForbidden, secure.ErrUnsealed} {
		if errors.Is(err, s) {
			return &opError{op: op, shown: s.Error(), err: err}
		}
	}
	return &opError{op: op, shown: "relay error", err: err}
}

type opError struct {
	op, shown string
	err       error
}

func (e *opError) Error() string { return "aoh/link: " + e.op + ": " + e.shown }
func (e *opError) Unwrap() error { return e.err }

// saveAll saves items and turns a refused item into an error.
func saveAll(ctx context.Context, relay Relay, op string, items []transport.SaveItem) error {
	outs, err := relay.Save(ctx, items)
	if err != nil {
		return relayError(op, err)
	}
	for _, o := range outs {
		if o.Refused != nil {
			return relayError(op, o.Refused)
		}
	}
	return nil
}

// randomNonce is 32 random bytes: the code, confirm and ack nonces.
func randomNonce() []byte {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return b
}

func pollOf(d time.Duration) time.Duration {
	if d <= 0 {
		return defaultPoll
	}
	return d
}

// keyboxEpoch reads the epoch off a keybox name kb/<member>/<epoch>.
func keyboxEpoch(name, prefix string) (uint32, bool) {
	if !strings.HasPrefix(name, prefix) {
		return 0, false
	}
	n, err := strconv.ParseUint(name[len(prefix):], 10, 32)
	return uint32(n), err == nil && n > 0
}

func logf(format string, args ...any) { log.Printf("aoh/link: "+format, args...) }
