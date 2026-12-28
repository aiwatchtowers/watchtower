package secure

import (
	"bytes"
	"crypto/ecdh"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/rivo/uniseg"
	"golang.org/x/crypto/chacha20poly1305"

	"watchtower/internal/hub/wire"
)

// The names SecureTransport keeps key-free.
const (
	heartbeatName = "heartbeat"
	grantKind     = "device_grant"
	alertKind     = "ask_alert"
	helloKind     = "hello"
	grantPrefix   = grantKind + "-"
	keyboxPrefix  = "keybox-"
	helloPrefix   = helloKind + "-"
)

// Record is the only value a transport accepts (spec §13 point 2: nothing
// leaves the hub unsealed). A Record comes only from this package's sealing
// functions — the Sealer, or SealPeerRecord for a peer zone — and only for
// bytes they sealed themselves, never from bytes sealed elsewhere. Its fields
// are unexported, so a Record built outside this package is the zero value,
// which Sealed() reports false; every transport refuses such a record with
// ErrUnsealed before any I/O.
type Record struct {
	zone, wireName string
	envelope       []byte
	assetPath      string
	sealed         bool
}

// Zone is the transport zone the record goes to.
func (r Record) Zone() string { return r.zone }

// WireName is the record's name on the wire (key-free or an HMAC name).
func (r Record) WireName() string { return r.wireName }

// Envelope is a copy of the sealed envelope bytes.
func (r Record) Envelope() []byte { return bytes.Clone(r.envelope) }

// AssetPath is the sealed asset file the record's frame describes, or "".
func (r Record) AssetPath() string { return r.assetPath }

// Sealed is true only for a Record this package's sealing functions (the
// Sealer or SealPeerRecord) produced.
func (r Record) Sealed() bool { return r.sealed }

// KeySource is the hub's keys (identity.Keyring in production). Ownership:
// every []byte key a method returns is a fresh copy that the caller owns and
// zeroes after use — the Sealer and the Opener clear each one — so an
// implementation must never hand out its own cached slice. Signer and
// Agreement stay the source's and are never modified here.
type KeySource interface {
	HubID() ID
	CurrentEpoch() (uint32, error)
	NextSeq() (uint64, error)
	DataKey(epoch uint32) ([]byte, error)
	AlertKey(epoch uint32) ([]byte, error)
	MetaKey() ([]byte, error)
	RelayKey(dir Direction, device ID, epoch uint32) ([]byte, error)
	AcceptsRelayEpoch(epoch uint32, device ID) (bool, error)
	// RelayDevices is every linked device that holds relay keys (the Kit's
	// relayDeviceIDs): the senders FromPhone accepts and the keys OwnEcho tries.
	RelayDevices() ([]ID, error)
	Signer() ed25519.PrivateKey
	Agreement() *ecdh.PrivateKey
	KeyboxRecipient(device ID) (*ecdh.PublicKey, error)
}

// wireName is SecureTransport.wireName(plain:zone:): in DataZone "heartbeat"
// stays and device_grant-<id> is keybox-<id> (a UUID id in uppercase); in
// RelayZone hello-<id> stays; everything else is RecordName(K_meta, zone,
// kind, id) with the plain name split at its first '-', so a plain name alone
// (a delete) maps to the record's wire name.
func wireName(k KeySource, z Zone, plain string) (string, error) {
	if plain == "" {
		return "", fmt.Errorf("%w: empty record name", ErrNameMismatch)
	}
	switch z {
	case ZoneData:
		if plain == heartbeatName {
			return plain, nil
		}
		if rest, ok := strings.CutPrefix(plain, grantPrefix); ok {
			return keyboxPrefix + canonicalID(rest), nil
		}
	case ZoneRelay:
		if strings.HasPrefix(plain, helloPrefix) {
			return plain, nil
		}
	default:
		return "", fmt.Errorf("secure: unknown zone %d", z)
	}
	meta, err := k.MetaKey()
	if err != nil {
		return "", fmt.Errorf("secure: meta key: %w", err)
	}
	defer clear(meta)
	kind, id := namingParts(plain)
	return RecordName(meta, z, kind, id), nil
}

func namingParts(plain string) (kind, id string) {
	kind, id, _ = strings.Cut(plain, "-")
	return kind, id
}

// canonicalID is the Kit's F30: a UUID id prints as uuidString, anything else
// is left as it is.
func canonicalID(raw string) string {
	if id, err := ParseID(raw); err == nil {
		return id.String()
	}
	return raw
}

// The kinds the Sealer seals, as the Kit's SecureTransport accepts them.
// dataKinds is SliceKind without device_grant (Keybox) and ask_alert (Alert);
// relayKinds is SecureTransport.relayKinds. A new Kit kind is added here in the
// same change. "control" is the RC control record (`c-<uuid>`: resend_from,
// skip_to and the switch controls, wire.Control in the payload). "transport"
// is the switcher's transport marker (transport-marker, phone contract
// point 4), not a slice: a Kit that predates it stores it unindexed.
var (
	dataKinds = []string{
		"briefing", "inbox_item", "target", "track", "digest", "digest_topic", "calendar_event", "person_card",
		"situation", "meeting_transcript", "day_plan", "day_plan_item", "feature_state", "stream_digest",
		"slack_account", "google_account", "jira_account", heartbeatName, "recording_job", "workbench",
		"workbench_target", "workbench_comment", "terminal_session", "owner_ask", "session_report",
		"session_timeline", "permission_request", "session_chat", "chat_list", "chat_feed", "chat_page", "chat_search",
		"inbox_folder", "inbox_card", "inbox_brief_day", "tune_feed", "watchman_session",
		"orchestrator_feed", "orchestrator_setup", "usage", "notification_settings", "mac_load", "transport",
	}
	relayKinds = []string{"action", "recording_upload", "chat_attachment", "workbench_upload", "device", "control", "heartbeat"}
)

// Sealer is the sealing choke point of a hub's own zones: every Record but a
// peer record (SealPeerRecord) comes from here.
type Sealer struct{ k KeySource }

// NewSealer seals with k.
func NewSealer(k KeySource) *Sealer { return &Sealer{k: k} }

// WireName maps a plain record name to its wire name in z.
func (s *Sealer) WireName(z Zone, plain string) (string, error) { return wireName(s.k, z, plain) }

// InEpoch is a Sealer that seals in epoch instead of the current one: the
// transport switch's notice into the transport it leaves, which the phones
// there open with the keys they hold (phone contract point 6a). epoch must
// not be newer than the current one; a relay record needs an epoch the
// phone's keys are still accepted in (AcceptsRelayEpoch), a data record an
// epoch the keyring holds. Everything else is the Sealer's.
func (s *Sealer) InEpoch(epoch uint32) *Sealer {
	return &Sealer{k: pinnedEpoch{KeySource: s.k, epoch: epoch}}
}

// pinnedEpoch is a KeySource whose current epoch is a given older one.
type pinnedEpoch struct {
	KeySource
	epoch uint32
}

// ErrEpochNotCurrent refuses a pinned epoch newer than the current one.
var ErrEpochNotCurrent = errors.New("secure: the pinned epoch is newer than the current one")

func (p pinnedEpoch) CurrentEpoch() (uint32, error) {
	current, err := p.KeySource.CurrentEpoch()
	if err != nil {
		return 0, err
	}
	if p.epoch > current {
		return 0, ErrEpochNotCurrent
	}
	return p.epoch, nil
}

func (p pinnedEpoch) RelayKey(dir Direction, device ID, epoch uint32) ([]byte, error) {
	ok, err := p.KeySource.AcceptsRelayEpoch(epoch, device)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrEpochNotAccepted
	}
	return p.KeySource.RelayKey(dir, device, epoch)
}

// Data seals a DataZone slice record (class data, signed by hub_sig): frame
// kind = the plain name before its first '-', frame id = the plain name. A
// device_grant goes through Keybox and an ask_alert through Alert. asset and
// assetPath go together, and the file must be the asset sealed under asset.
func (s *Sealer) Data(zone, plain, notify string, payload []byte, asset *AssetDescriptor, assetPath string) (Record, error) {
	kind, _ := namingParts(plain)
	if kind == grantKind || kind == alertKind {
		return Record{}, fmt.Errorf("%w: %s is not sealed as data", ErrWrongClass, kind)
	}
	if !slices.Contains(dataKinds, kind) {
		return Record{}, fmt.Errorf("%w: %q", ErrUnknownKind, kind)
	}
	if err := checkSealedAsset(asset, assetPath); err != nil {
		return Record{}, err
	}
	f := InnerFrame{Kind: kind, ID: plain, NotifyLevel: notify, Asset: asset, Payload: payload}
	return s.signedSymmetric(zone, plain, f, ClassData, assetPath)
}

// Alert seals an ask_alert-<id> record (class alert, K_alert, signed).
func (s *Sealer) Alert(zone, plain string, payload []byte) (Record, error) {
	if kind, _ := namingParts(plain); kind != alertKind {
		return Record{}, fmt.Errorf("%w: %s is not an alert", ErrWrongClass, kind)
	}
	return s.signedSymmetric(zone, plain, InnerFrame{Kind: alertKind, ID: plain, Payload: payload}, ClassAlert, "")
}

// SignalPrefix starts a signal record's wire name (the Kit's WireKind.signal
// "sig" and a '-').
const SignalPrefix = "sig-"

// Signal is the payload-free companion of a sealed alert (the Swift
// AskAlertSignal, F12): "sig-<the alert's wire name>" in the alert's zone,
// with an empty envelope, which the Kit's SecureTransport passes through
// unsealed so a CloudKit subscription can fire on it. It names only the
// alert's opaque record and carries no content. Only an alert this Sealer
// sealed (class alert, signed) gets one.
func (s *Sealer) Signal(alert Record) (Record, error) {
	if !alert.sealed || alert.zone == "" {
		return Record{}, ErrUnsealed
	}
	h, err := parseHeader(alert.envelope)
	if err != nil {
		return Record{}, err
	}
	if h.Class != ClassAlert {
		return Record{}, fmt.Errorf("%w: a signal is only for an alert", ErrWrongClass)
	}
	return Record{zone: alert.zone, wireName: SignalName(alert.wireName), sealed: true}, nil
}

// SignalName is the signal record's wire name for an alert's wire name.
func SignalName(alertWireName string) string { return SignalPrefix + alertWireName }

func (s *Sealer) signedSymmetric(zone, plain string, f InnerFrame, c EnvelopeClass, assetPath string) (Record, error) {
	if zone == "" {
		return Record{}, errors.New("secure: record without a zone")
	}
	// Checked before WireName as well as in sealSigned: a sealer without a
	// signing key refuses before it reads the meta key.
	if len(s.k.Signer()) != ed25519.PrivateKeySize {
		return Record{}, ErrSignatureRequired
	}
	name, err := s.WireName(ZoneData, plain)
	if err != nil {
		return Record{}, err
	}
	env, err := s.sealSigned(name, f, c, 0)
	if err != nil {
		return Record{}, err
	}
	return Record{zone: zone, wireName: name, envelope: env, assetPath: assetPath, sealed: true}, nil
}

// sealSigned seals f as class c (data or alert) in the current epoch, signed
// by hub_sig, with the data-zone AAD of wireName and the frame padded to at
// least minPadded bytes (0 = its bucket).
func (s *Sealer) sealSigned(wireName string, f InnerFrame, c EnvelopeClass, minPadded int) ([]byte, error) {
	signer := s.k.Signer()
	if len(signer) != ed25519.PrivateKeySize {
		return nil, ErrSignatureRequired
	}
	epoch, err := s.k.CurrentEpoch()
	if err != nil {
		return nil, fmt.Errorf("secure: current epoch: %w", err)
	}
	var key []byte
	if c == ClassAlert {
		key, err = s.k.AlertKey(epoch)
	} else {
		key, err = s.k.DataKey(epoch)
	}
	defer clear(key)
	if err != nil {
		return nil, fmt.Errorf("secure: epoch key: %w", err)
	}
	seq, err := s.k.NextSeq()
	if err != nil {
		return nil, fmt.Errorf("secure: next seq: %w", err)
	}
	hub := s.k.HubID()
	return sealSymmetric(f, c, key, hub, hub, epoch, seq, Context{Zone: ZoneData, WireName: wireName}, signer, nil, minPadded)
}

// The relay push (protocol §4.8, phone contract points 1–2).
const (
	// AlertPushWireName is the AAD wire name of every push envelope: a push is
	// no zone record, so it is bound to this fixed name instead of an HMAC
	// record name (the NSE opens it with AlertOpener under this name).
	AlertPushWireName = "alert-push"
	// AlertPushMaxEnvelope is the largest envelope a push may carry: relay
	// MAX_PAYLOAD_BYTES 4096 minus the 67-byte APNs body, in base64.
	AlertPushMaxEnvelope = 3021
	// alertPushFrame is the push's one padded frame size (the 1 KiB bucket).
	alertPushFrame = 1024
	// alertPushEnvelope is what that frame seals to: header, frame, tag, signature.
	alertPushEnvelope = HeaderLen + alertPushFrame + tagLen + signatureLen
)

// ErrAlertTooLarge refuses an alert that does not fit a push even with an
// empty title and body.
var ErrAlertTooLarge = errors.New("secure: alert does not fit a push")

// WorkAlertFields is the Kit's WorkAlertPayload (AlertOpener.swift, keys
// pinned by TestAlertPushPayloadKeysMatchTheKit): titles only, never chat
// text. It is the payload of both the ask_alert record and its push.
type WorkAlertFields struct {
	Event string `json:"event"`
	// KindID is the notification kind of the event (agent.ask, …): what
	// the owner's notification rules gated it by.
	KindID        string `json:"kind_id,omitempty"`
	Key           string `json:"key"`
	WorkbenchID   int64  `json:"workbench_id"`
	WorkbenchName string `json:"workbench_name"`
	SessionID     *int64 `json:"session_id,omitempty"`
	AskID         *int64 `json:"ask_id,omitempty"`
	RequestID     *int64 `json:"request_id,omitempty"`
	Title         string `json:"title"`
	Body          string `json:"body"`
	Quick         bool   `json:"quick"`
	// ConversationID is the AI chat a chat_answer alert is about (the
	// iPhone chat spec §4.7); absent on every other alert.
	ConversationID int64 `json:"conversation_id,omitempty"`
	// Category and Deeplink are a notice's (event notice, a notification
	// the Mac detected): its kind's category and the producer's deeplink
	// (tab:inbox, …), passed through unchanged; absent on every other alert.
	Category string `json:"category,omitempty"`
	Deeplink string `json:"deeplink,omitempty"`
}

// Push is a sealed alert for send_alert. Its fields are unexported, so only
// AlertPush builds one; the zero value reports Sealed() false.
type Push struct {
	envelope []byte
	key      string
	sealed   bool
}

// Envelope is a copy of the sealed envelope bytes.
func (p Push) Envelope() []byte { return bytes.Clone(p.envelope) }

// Key is the alert's key (ask-<id>, perm-<id>, stop-<session>-<ms>,
// goal-<target>-<ms>, ntc-<notice key>): ids only.
func (p Push) Key() string { return p.key }

// Sealed is true only for a Push the Sealer produced.
func (p Push) Sealed() bool { return p.sealed }

// AlertPush seals the frame ask_alert-<key> as class alert under
// K_alert[current], signed by hub_sig, with the data-zone AAD of
// AlertPushWireName and the frame padded to the 1 KiB bucket whatever its
// text. When the payload does not fit that bucket, Body, then Title, then
// WorkbenchName lose one grapheme cluster at a time and end in "…" until it
// does; every other field stays as it is. Only the push is clipped, never
// the data-zone record. payload.Key must be key.
func (s *Sealer) AlertPush(key string, payload WorkAlertFields) (Push, error) {
	if key == "" || payload.Key != key {
		return Push{}, fmt.Errorf("%w: the push key is not the payload's", ErrNameMismatch)
	}
	f := InnerFrame{Kind: alertKind, ID: alertKind + "-" + key}
	// Clipped in this order, each only once the one before is empty.
	texts := []*string{&payload.Body, &payload.Title, &payload.WorkbenchName}
	clusters := make([][]string, len(texts))
	kept := make([]int, len(texts))
	for i, t := range texts {
		clusters[i] = graphemes(*t)
		kept[i] = len(clusters[i])
	}
	for {
		for i, t := range texts {
			*t = clipGraphemes(clusters[i], kept[i])
		}
		b, err := wire.Marshal(payload)
		if err != nil {
			return Push{}, fmt.Errorf("secure: encoding an alert push: %w", err)
		}
		f.Payload = b
		if f.EncodedLength() <= alertPushFrame {
			break
		}
		i := slices.IndexFunc(kept, func(n int) bool { return n > 0 })
		if i < 0 {
			return Push{}, ErrAlertTooLarge
		}
		kept[i]--
	}
	env, err := s.sealSigned(AlertPushWireName, f, ClassAlert, alertPushFrame)
	if err != nil {
		return Push{}, err
	}
	if len(env) > AlertPushMaxEnvelope {
		return Push{}, ErrAlertTooLarge
	}
	return Push{envelope: env, key: key, sealed: true}, nil
}

// graphemes splits s into its grapheme clusters (what the sources' clipText
// counts), so a clip never leaves half an emoji, a dangling ZWJ or a lone
// regional indicator.
func graphemes(s string) []string {
	var out []string
	g := uniseg.NewGraphemes(s)
	for g.Next() {
		out = append(out, g.Str())
	}
	return out
}

// clipGraphemes is the first n clusters of g, ending in "…" when any are
// dropped, and "" once none is kept.
func clipGraphemes(g []string, n int) string {
	switch {
	case n >= len(g):
		return strings.Join(g, "")
	case n == 0:
		return ""
	}
	return strings.Join(g[:n], "") + "…"
}

// ToPhone seals a RelayZone record for device (class relayToPhone, its h2p
// key, unsigned). wireName must be id's wire name: the phone refuses a frame
// whose plain name maps elsewhere.
func (s *Sealer) ToPhone(zone string, device ID, wireName, kind, id string, payload []byte) (Record, error) {
	if zone == "" {
		return Record{}, errors.New("secure: record without a zone")
	}
	if !slices.Contains(relayKinds, kind) {
		return Record{}, fmt.Errorf("%w: %q", ErrUnknownKind, kind)
	}
	want, err := s.WireName(ZoneRelay, id)
	if err != nil {
		return Record{}, err
	}
	if want != wireName {
		return Record{}, ErrNameMismatch
	}
	epoch, err := s.k.CurrentEpoch()
	if err != nil {
		return Record{}, fmt.Errorf("secure: current epoch: %w", err)
	}
	key, err := s.k.RelayKey(HubToPhone, device, epoch)
	defer clear(key)
	if err != nil {
		return Record{}, fmt.Errorf("secure: relay key: %w", err)
	}
	seq, err := s.k.NextSeq()
	if err != nil {
		return Record{}, fmt.Errorf("secure: next seq: %w", err)
	}
	hub := s.k.HubID()
	f := InnerFrame{Kind: kind, ID: id, Payload: payload}
	env, err := SealSymmetric(f, ClassRelayToPhone, key, hub, hub, epoch, seq, Context{Zone: ZoneRelay, WireName: wireName}, nil, nil)
	if err != nil {
		return Record{}, err
	}
	return Record{zone: zone, wireName: wireName, envelope: env, sealed: true}, nil
}

// Keybox seals device's device_grant-<id> record as keybox-<id> (HPKE to
// KeyboxRecipient(device), KeyboxInfo, signed by hub_sig).
func (s *Sealer) Keybox(zone string, device ID, payload []byte) (Record, error) {
	return s.KeyboxTo(zone, device, payload, nil)
}

// KeyboxTo is Keybox sealed to to, the recipient read with the keybox
// (wire.Keybox.To); nil looks it up now (KeyboxRecipient).
func (s *Sealer) KeyboxTo(zone string, device ID, payload []byte, to *ecdh.PublicKey) (Record, error) {
	if zone == "" {
		return Record{}, errors.New("secure: record without a zone")
	}
	if to == nil {
		var err error
		if to, err = s.k.KeyboxRecipient(device); err != nil {
			return Record{}, fmt.Errorf("secure: keybox recipient: %w", err)
		}
	}
	if to == nil {
		return Record{}, errors.New("secure: no keybox recipient")
	}
	epoch, err := s.k.CurrentEpoch()
	if err != nil {
		return Record{}, fmt.Errorf("secure: current epoch: %w", err)
	}
	seq, err := s.k.NextSeq()
	if err != nil {
		return Record{}, fmt.Errorf("secure: next seq: %w", err)
	}
	hub := s.k.HubID()
	wire := keyboxPrefix + device.String()
	f := InnerFrame{Kind: grantKind, ID: grantPrefix + device.String(), Payload: payload}
	env, err := SealHPKE(f, ClassKeybox, to, KeyboxInfo(hub, device), hub, hub, epoch, seq,
		Context{Zone: ZoneData, WireName: wire}, s.k.Signer())
	if err != nil {
		return Record{}, err
	}
	return Record{zone: zone, wireName: wire, envelope: env, sealed: true}, nil
}

// checkSealedAsset refuses an asset file that is not the asset sealed under d:
// its length must match d's header and its first chunk must open with d's key
// (a plaintext file of the right size does not). It runs at seal time only and
// checks the length and chunk 0, not every chunk: the file can still change
// afterwards, so a transport must re-check it before upload or accept uploads
// only from the sealer's own asset directory.
func checkSealedAsset(d *AssetDescriptor, path string) error {
	if d == nil && path == "" {
		return nil
	}
	if d == nil || path == "" {
		return fmt.Errorf("%w: an asset needs both its descriptor and its sealed file", ErrUnsealed)
	}
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("secure: open sealed asset: %w", err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("secure: stat sealed asset: %w", err)
	}
	h := d.Header
	chunkLen := uint64(h.ChunkSize) + tagLen
	if info.Size() < 0 || uint64(info.Size()) != uint64(h.ChunkCount)*chunkLen {
		return fmt.Errorf("%w: asset file length disagrees with its descriptor", ErrUnsealed)
	}
	chunk := make([]byte, chunkLen)
	if _, err := io.ReadFull(f, chunk); err != nil {
		return fmt.Errorf("secure: read sealed asset: %w", err)
	}
	aead, err := chacha20poly1305.New(d.Key[:])
	if err != nil {
		return fmt.Errorf("%w: asset key", ErrUnsealed)
	}
	plain, err := aead.Open(nil, chunkNonce(0), chunk, chunkAAD(h.encode(), h, 0))
	clear(plain)
	if err != nil {
		return fmt.Errorf("%w: asset file does not open under its descriptor", ErrUnsealed)
	}
	return nil
}

// Opened is a relay record opened by the Opener.
type Opened struct {
	Sender  ID
	Epoch   uint32
	Seq     uint64
	Frame   InnerFrame
	Verdict Verdict
}

// Opener opens what the hub receives in RelayZone. It only reads the rollback
// guard: the caller records the mark inside the transaction that commits its
// decision about the record (a crash before that commit leaves the record new).
type Opener struct {
	k KeySource
	g RollbackGuard
}

// NewOpener opens with k and checks versions against g.
func NewOpener(k KeySource, g RollbackGuard) *Opener { return &Opener{k: k, g: g} }

// header parses env strictly and refuses another hub's envelope (wrongHub).
func (o *Opener) header(env []byte) (Header, error) {
	e, err := parseEnvelope(env)
	if err != nil {
		return Header{}, err
	}
	if e.header.Hub != o.k.HubID() {
		return Header{}, ErrWrongHub
	}
	return e.header, nil
}

// FromPhone opens a phone's relayToHub record: the sender must be a linked
// device (wrongSender) with an accepted epoch, the frame's plain name must map
// to wireName, and the rollback guard is checked, never written: Older is
// ErrRolledBack, Newer and Same come back as the Verdict. The first
// parameter (the transport zone) is unused: the AAD zone is always RelayZone;
// it stays in the signature for the callers' symmetry with the Sealer.
func (o *Opener) FromPhone(_, wireName string, envelope []byte) (Opened, error) {
	h, err := o.header(envelope)
	if err != nil {
		return Opened{}, err
	}
	if h.Class != ClassRelayToHub {
		return Opened{}, fmt.Errorf("%w: %d", ErrWrongClass, h.Class)
	}
	devices, err := o.k.RelayDevices()
	if err != nil {
		return Opened{}, fmt.Errorf("secure: linked devices: %w", err)
	}
	if !slices.Contains(devices, h.Sender) {
		return Opened{}, ErrWrongSender
	}
	opened, f, err := o.openRelay(envelope, wireName, ClassRelayToHub, PhoneToHub, h.Sender, h.Epoch)
	if err != nil {
		return Opened{}, err
	}
	return o.accept(wireName, opened, f)
}

// OwnEcho opens the hub's own relayToPhone record read back: the sender must
// be the hub (wrongSender); the header names no recipient, so each linked
// device's h2p key is tried (ErrNoRelayKey when none opens it). The guard is
// checked, and the zone parameter unused, as in FromPhone.
func (o *Opener) OwnEcho(_, wireName string, envelope []byte) (Opened, error) {
	h, err := o.header(envelope)
	if err != nil {
		return Opened{}, err
	}
	if h.Class != ClassRelayToPhone {
		return Opened{}, fmt.Errorf("%w: %d", ErrWrongClass, h.Class)
	}
	if h.Sender != h.Hub {
		return Opened{}, ErrWrongSender
	}
	devices, err := o.k.RelayDevices()
	if err != nil {
		return Opened{}, fmt.Errorf("secure: linked devices: %w", err)
	}
	for _, device := range devices {
		opened, f, err := o.openRelay(envelope, wireName, ClassRelayToPhone, HubToPhone, device, h.Epoch)
		switch {
		case errors.Is(err, ErrAuthenticationFailed), errors.Is(err, ErrEpochNotAccepted):
			continue // another phone's key: the expected miss
		case err != nil:
			return Opened{}, err
		}
		return o.accept(wireName, opened, f)
	}
	return Opened{}, ErrNoRelayKey
}

// OwnEchoFor is OwnEcho under device's h2p key only: in a mailbox zone
// several phones share (CloudKit's RelayZone) the hub's own record read back
// belongs to the one phone whose key opens it, never to the phone a payload
// names (a phone holds its own h2p key too, so it could seal a "hub" record
// naming another phone). ErrNoRelayKey when device's key does not open it.
func (o *Opener) OwnEchoFor(device ID, wireName string, envelope []byte) (Opened, error) {
	h, err := o.header(envelope)
	if err != nil {
		return Opened{}, err
	}
	if h.Class != ClassRelayToPhone {
		return Opened{}, fmt.Errorf("%w: %d", ErrWrongClass, h.Class)
	}
	if h.Sender != h.Hub {
		return Opened{}, ErrWrongSender
	}
	opened, f, err := o.openRelay(envelope, wireName, ClassRelayToPhone, HubToPhone, device, h.Epoch)
	if errors.Is(err, ErrAuthenticationFailed) || errors.Is(err, ErrEpochNotAccepted) {
		return Opened{}, ErrNoRelayKey
	}
	if err != nil {
		return Opened{}, err
	}
	return o.accept(wireName, opened, f)
}

// Requeue rebuilds the Record of a relayToPhone envelope the hub sealed
// earlier for device and kept (the control queue holds sealed envelopes, not
// Records): it must open as the hub's own record under wireName with
// device's h2p key — the device whose mailbox zone names — so bytes the
// Sealer never produced, or produced for another phone, never become a Record
// for this zone.
func (o *Opener) Requeue(zone string, device ID, wireName string, envelope []byte) (Record, error) {
	if zone == "" {
		return Record{}, errors.New("secure: record without a zone")
	}
	h, err := o.header(envelope)
	if err != nil {
		return Record{}, err
	}
	if h.Class != ClassRelayToPhone {
		return Record{}, fmt.Errorf("%w: %d", ErrWrongClass, h.Class)
	}
	if h.Sender != h.Hub {
		return Record{}, ErrWrongSender
	}
	opened, f, err := o.openRelay(envelope, wireName, ClassRelayToPhone, HubToPhone, device, h.Epoch)
	if errors.Is(err, ErrAuthenticationFailed) || errors.Is(err, ErrEpochNotAccepted) {
		return Record{}, ErrNoRelayKey
	}
	if err != nil {
		return Record{}, err
	}
	if _, err := o.accept(wireName, opened, f); err != nil {
		return Record{}, err
	}
	return Record{zone: zone, wireName: wireName, envelope: bytes.Clone(envelope), sealed: true}, nil
}

// openRelay opens env under device's relay key for dir at epoch.
func (o *Opener) openRelay(env []byte, wire string, c EnvelopeClass, dir Direction, device ID, epoch uint32) (Header, InnerFrame, error) {
	ok, err := o.k.AcceptsRelayEpoch(epoch, device)
	if err != nil {
		return Header{}, InnerFrame{}, fmt.Errorf("secure: relay epoch: %w", err)
	}
	if !ok {
		return Header{}, InnerFrame{}, ErrEpochNotAccepted
	}
	key, err := o.k.RelayKey(dir, device, epoch)
	defer clear(key)
	if err != nil {
		return Header{}, InnerFrame{}, fmt.Errorf("secure: relay key: %w", err)
	}
	return OpenSymmetric(env, []EnvelopeClass{c}, Context{Zone: ZoneRelay, WireName: wire}, nil,
		func(Header) ([]byte, error) { return key, nil })
}

// accept binds the frame's plain name to wireName and checks the guard.
func (o *Opener) accept(wire string, h Header, f InnerFrame) (Opened, error) {
	want, err := wireName(o.k, ZoneRelay, f.ID)
	if err != nil {
		// A locked or failing keyring surfaces as itself (the Kit lets it through).
		return Opened{}, fmt.Errorf("secure: frame wire name: %w", err)
	}
	if want != wire {
		return Opened{}, ErrNameMismatch
	}
	v, err := o.g.Check(wire, h.Sender, h.Epoch, h.Seq)
	if err != nil {
		return Opened{}, fmt.Errorf("secure: rollback check: %w", err)
	}
	if v == Older {
		return Opened{}, ErrRolledBack
	}
	return Opened{Sender: h.Sender, Epoch: h.Epoch, Seq: h.Seq, Frame: f, Verdict: v}, nil
}

// Hello opens a phone's hello-<device> record with hub_kx and the info of one
// kept link code's nonce (the caller tries each). The name must be
// hello-<header sender> and the frame kind hello with id = the name. The
// device's signature is verified by the link step, with the key the payload
// carries. The zone parameter is unused, as in FromPhone.
func (o *Opener) Hello(_, wireName string, envelope []byte, linkNonce []byte) (Header, InnerFrame, error) {
	h, err := o.header(envelope)
	if err != nil {
		return Header{}, InnerFrame{}, err
	}
	if h.Class != ClassHello {
		return Header{}, InnerFrame{}, fmt.Errorf("%w: %d", ErrWrongClass, h.Class)
	}
	rest, ok := strings.CutPrefix(wireName, helloPrefix)
	if !ok {
		return Header{}, InnerFrame{}, ErrNameMismatch
	}
	if named, err := ParseID(rest); err != nil || named != h.Sender {
		return Header{}, InnerFrame{}, ErrWrongSender
	}
	opened, f, err := OpenHPKE(envelope, ClassHello, o.k.Agreement(), HelloInfo(h.Hub, linkNonce),
		Context{Zone: ZoneRelay, WireName: wireName}, nil)
	if err != nil {
		return Header{}, InnerFrame{}, err
	}
	if f.Kind != helloKind || f.ID != wireName {
		return Header{}, InnerFrame{}, ErrNameMismatch
	}
	return opened, f, nil
}
