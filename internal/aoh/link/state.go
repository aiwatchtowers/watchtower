package link

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"watchtower/internal/aoh/peer"
	"watchtower/internal/fsutil"
)

// StateFileName is the workspace link file in the hub dir
// (<data root>/.hub/aoh.json).
const StateFileName = "aoh.json"

// lockFileName serialises the link runs of one hub dir (Link and Accept).
const lockFileName = "aoh-link.lock"

// stateVersion is the aoh.json format.
const stateVersion = 1

// The roles a host plays in a workspace link.
const (
	RolePrimary = "primary"
	RoleAOH     = "aoh"
)

// The steps of the primary's side after both confirmations, recorded in
// State.Linking until the link is finished, so a re-run after a crash
// resumes the same workspace link instead of making a second one.
const (
	stepZone     = "zone"     // the peer zone and the AOH's invite
	stepKeyboxes = "keyboxes" // phone readers and the keyboxes
	stepAck      = "ack"      // keyboxes out; waiting for joined/<aoh>
	// stepAcked: the AOH's joined for this run was seen before the stepAck
	// save; the phones' keys (and a start-over's rest) are still owed.
	// Saved so a retry never needs joined again (the relay drops it in
	// time) and a start-over stays refused.
	stepAcked = "acked"
	// stepAckedKeysOut: the same, seen after the stepAck save: the
	// keyboxes are out and NoKey saved; only a start-over's rest is owed.
	stepAckedKeysOut = "acked-keys-out"
	// stepDelivered names the hook point right after the keyboxes are
	// saved, before stepAck is recorded.
	stepDelivered = "delivered"
	// stepSaved names the AOH's hook point: aoh.json written, the joined
	// record not yet.
	stepSaved = "saved"
	// stepRotated and stepRetired name the hook points of a start-over:
	// the key rotated, the dropped link's zone deleted.
	stepRotated = "rotated"
	stepRetired = "retired"
	// stepRetiring names the hook point after the new link is recorded,
	// before the dropped link's zone is deleted.
	stepRetiring = "retiring"
	// stepInvite names the hook point right before the invite is written.
	stepInvite = "invite"
	// stepStartOver names the hook point right before a start-over's
	// second check that the old AOH has not finished its side.
	stepStartOver = "start-over"
	// stepRefusing names the hook point right before the refused invite
	// is written, the old link's ack already saved.
	stepRefusing = "refusing"
)

// HostKeys is one host of the link: its hub id (secure.DeviceID of its
// signing key), its relay device id and its hub-link public keys.
type HostKeys struct {
	HubID        string            `json:"hub_id"`
	RelayID      string            `json:"relay_id"`
	SigningKey   ed25519.PublicKey `json:"signing_key"`
	AgreementKey []byte            `json:"agreement_key"`
}

// State is aoh.json: the workspace link as one host holds it. Only Link (on
// the AOH) and Accept (on the primary) write it, under the hub dir's link
// lock; it is written only after both hosts confirmed the same SAS.
//
// The primary writes it right after the confirmations with Linking set to
// the step it is on (stepZone, stepKeyboxes, stepAck; stepAcked when it
// saw the AOH's joined before its stepAck save and still owes the phones'
// keys, stepAckedKeysOut when it saw it after), and clears Linking once the AOH's joined record is in the
// workspace zone and nothing is owed. The AOH writes it after its keybox is in its key
// ring with Linking at stepAck (joined and OnLinked pending) and clears it
// once both ran; a re-run of aoh link runs them. A file with Linking set
// is not a link yet (Open refuses it); a later "unlinking" field (Task 35)
// goes next to it.
type State struct {
	Version         int      `json:"version"`
	WorkspaceLinkID string   `json:"workspace_link_id"`
	Role            string   `json:"role"`
	Primary         HostKeys `json:"primary"`
	AOH             HostKeys `json:"aoh"`
	// PrimaryRelayAuthKey is the primary's RelayAuth public key, pinned at
	// the link: what the AOH checks the primary's signed records with.
	PrimaryRelayAuthKey ed25519.PublicKey `json:"primary_relay_auth_key"`
	Linking             string            `json:"linking,omitempty"`
	// Rendezvous (the primary, at stepZone only) is what a resume needs to
	// hand the AOH its invite: the spent link code and the transcript.
	Rendezvous *Rendezvous `json:"rendezvous,omitempty"`
	// AckNonce binds the AOH's joined record to the run that sent the
	// invite: the primary draws it after the confirmations, the AOH gets it
	// in the signed invite and keeps it to re-send joined.
	AckNonce []byte `json:"ack_nonce,omitempty"`
	// KeyOutEpoch (the primary) is the workspace key epoch the last
	// keyboxes went out under; recorded before they are written and never
	// cleared by a re-run, so a start-over knows to rotate.
	KeyOutEpoch uint32 `json:"key_out_epoch,omitempty"`
	// RotateFrom (the primary) is a start-over's rotation still owed: the
	// dropped AOH's KeyOutEpoch, rotated away from if still current.
	RotateFrom uint32 `json:"rotate_from,omitempty"`
	// NoKey (the primary, at stepAck) is the linked phones left without a
	// keybox, for a resume to report.
	NoKey []PhoneSkip `json:"no_key,omitempty"`
	// RetiredLinks (the primary) are dropped links whose zones are still
	// to be deleted.
	RetiredLinks []string  `json:"retired_links,omitempty"`
	LinkedAt     time.Time `json:"linked_at"`
	// Unlinking is the removal under way (Task 35, unlink.go): set by
	// `aoh unlink` (RequestUnlink) or, on the AOH, by a verified removal
	// record; advanced only by the host runner's Unlinker. nil: none.
	Unlinking *Unlinking `json:"unlinking,omitempty"`
}

// Rendezvous is the primary's way back into the rendezvous after a crash
// at stepZone; cleared once the invite is out.
type Rendezvous struct {
	Code       string `json:"code"`
	Transcript []byte `json:"transcript"`
}

// Errors of the state file.
var (
	// ErrNotLinked: the hub dir holds no finished workspace link.
	ErrNotLinked = errors.New("aoh/link: this host has no workspace link")
	// ErrBusy: another link run holds this hub dir.
	ErrBusy = errors.New("aoh/link: another workspace link is running on this host")
)

// Load reads aoh.json from hubDir; ok is false when there is none. A file
// that is not a regular 0600 file, or that does not parse, is an error.
func Load(hubDir string) (State, bool, error) {
	path := filepath.Join(hubDir, StateFileName)
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return State{}, false, nil
	}
	if err != nil {
		return State{}, false, fmt.Errorf("aoh/link: opening %s: %w", StateFileName, err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return State{}, false, fmt.Errorf("aoh/link: reading %s: %w", StateFileName, err)
	}
	if !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o600 {
		return State{}, false, fmt.Errorf("aoh/link: %s is not a private regular file (mode %v)", StateFileName, fi.Mode())
	}
	buf, err := io.ReadAll(io.LimitReader(f, 1<<16))
	if err != nil {
		return State{}, false, fmt.Errorf("aoh/link: reading %s: %w", StateFileName, err)
	}
	var st State
	if err := json.Unmarshal(buf, &st); err != nil {
		return State{}, false, fmt.Errorf("aoh/link: %s does not parse", StateFileName)
	}
	if err := st.validate(); err != nil {
		return State{}, false, err
	}
	return st, true, nil
}

func (st State) validate() error {
	switch {
	case st.Version != stateVersion:
		return fmt.Errorf("aoh/link: %s has version %d, this build reads %d", StateFileName, st.Version, stateVersion)
	case st.Role != RolePrimary && st.Role != RoleAOH:
		return fmt.Errorf("aoh/link: %s has an unknown role", StateFileName)
	case st.WorkspaceLinkID == "" || st.Primary.HubID == "" || st.AOH.HubID == "":
		return fmt.Errorf("aoh/link: %s misses an id", StateFileName)
	case len(st.PrimaryRelayAuthKey) != ed25519.PublicKeySize:
		return fmt.Errorf("aoh/link: %s has no pinned primary key", StateFileName)
	}
	return nil
}

// Open is a hub's start on a linked host: aoh.json and the key ring it
// links. ErrNotLinked when there is no finished link.
func Open(hubDir string) (State, *peer.KeyStore, error) {
	st, ok, err := Load(hubDir)
	if err != nil {
		return State{}, nil, err
	}
	if !ok || st.Linking != "" {
		return State{}, nil, ErrNotLinked
	}
	ks, err := peer.OpenKeyStore(hubDir)
	if err != nil {
		return State{}, nil, err
	}
	if _, ok := ks.Current(); !ok {
		return State{}, nil, fmt.Errorf("aoh/link: %s is there but the key ring holds no workspace key", StateFileName)
	}
	return st, ks, nil
}

// save writes aoh.json atomically: a 0600 temp file synced and renamed over
// the old one, then the hub dir synced, so a crash leaves the old file or
// the new one.
func save(hubDir string, st State) error {
	if err := fsutil.MakePrivateDir(hubDir); err != nil {
		return fmt.Errorf("aoh/link: the hub dir: %w", err)
	}
	st.Version = stateVersion
	buf, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return fmt.Errorf("aoh/link: encoding %s: %w", StateFileName, err)
	}
	if err := fsutil.WriteFileAtomic(filepath.Join(hubDir, StateFileName), buf, 0o600); err != nil {
		return fmt.Errorf("aoh/link: writing %s: %w", StateFileName, err)
	}
	d, err := os.Open(hubDir)
	if err != nil {
		return fmt.Errorf("aoh/link: syncing the hub dir: %w", err)
	}
	defer d.Close()
	if err := d.Sync(); err != nil {
		return fmt.Errorf("aoh/link: syncing the hub dir: %w", err)
	}
	return nil
}

// lockBusyWait is how long a link run waits for another run's lock.
const lockBusyWait = 200 * time.Millisecond

// lock takes the hub dir's link lock: one Link or Accept at a time on a
// host. A run that finds it held gets ErrBusy rather than waiting out the
// other run's code (minutes).
func lock(ctx context.Context, hubDir string) (func(), error) {
	if err := fsutil.MakePrivateDir(hubDir); err != nil {
		return nil, fmt.Errorf("aoh/link: the hub dir: %w", err)
	}
	wctx, cancel := context.WithTimeout(ctx, lockBusyWait)
	defer cancel()
	unlock, err := fsutil.LockFile(wctx, filepath.Join(hubDir, lockFileName))
	switch {
	case err == nil:
		return unlock, nil
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case errors.Is(err, context.DeadlineExceeded):
		// Only the wait ran out: another run holds the lock.
		return nil, ErrBusy
	default:
		return nil, fmt.Errorf("aoh/link: the link lock: %w", err)
	}
}
