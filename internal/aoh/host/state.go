package host

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"time"

	"watchtower/internal/aoh/journal"
	"watchtower/internal/fsutil"
)

// StateFileName is the runner state file in the hub dir.
const StateFileName = "aoh-runner.json"

// ask is a resend request this host made of a writer: ship its baseline's
// seqs again from From. AskedAt is relay time; an ask is repeated at most
// once per journal.ResendAfter.
type ask struct {
	Writer     string    `json:"writer"`
	BaselineID string    `json:"baseline_id"`
	From       uint64    `json:"from"`
	AskedAt    time.Time `json:"asked_at"` // the last ask: resend cadence
	// FirstAt is the first ask of this run of asks, kept across repeats:
	// Apply's orphan rule counts OrphanAfter from it (a repeat every
	// ResendAfter would otherwise never let it pass). Zero in a state file
	// from before it: AskedAt stands in.
	FirstAt time.Time `json:"first_asked_at,omitzero"`
}

// takeover is the gate of one held epoch (spec §6.1 "Handover is tied to
// the previous writer's last batch"): nothing gated runs at Epoch until
// this host applied Target[w] of every other writer w.
type takeover struct {
	Epoch  uint64            `json:"epoch"`
	Target map[string]uint64 `json:"target,omitempty"`
	// At: relay time the gate was first seen closed with a pull (askTail's
	// clock). Zero in a state file from before it.
	At time.Time `json:"at,omitzero"`
	// Seen: each target writer's applied seq when At was last set; a
	// writer whose applied seq moved restarts At (the tail is coming).
	Seen map[string]uint64 `json:"seen,omitempty"`
}

// runnerState is aoh-runner.json. Zone and Self bind it to its zone and
// host (hashed, as the lease's file does). The peer's applied record is
// kept sealed, as the relay stores it: no record text on disk.
//
// Writers: the runner goroutine only (one runner per hub dir: the daemon
// holds the hub dir's aoh-runner.lock flock, cmd/aoh_runner.go). A crash between two saves loses
// only what the later save would have written: each field is safe to be
// older (a pull cursor re-pulls, an older view cursor re-reads, an older
// void cut voids more, a lost served ask is served again).
type runnerState struct {
	Zone string `json:"zone"`
	Self string `json:"self"`

	// PullCursor is the journal Pull cursor: moved only once every batch
	// it returned applied (journal.PullResult.Cursor).
	PullCursor uint64 `json:"pull_cursor"`

	// ViewCursor is the zone view's Changes cursor; View the live non-jr
	// names in the zone with their relay order; PeerApplied the peer's
	// newest applied/<peer> envelope and PeerAppliedSeq its relay order.
	ViewCursor     uint64            `json:"view_cursor"`
	View           map[string]uint64 `json:"view,omitempty"`
	PeerApplied    []byte            `json:"peer_applied,omitempty"`
	PeerAppliedSeq uint64            `json:"peer_applied_seq,omitempty"`
	// PeerAppliedAt is the relay time of that record's save: the peer's
	// last sign of life (Snapshot.PeerSeen).
	PeerAppliedAt time.Time `json:"peer_applied_at,omitzero"`
	// PeerReport is the newest report a peer record carried (Task 26),
	// kept when a newer record carries none (RequestResend).
	PeerReport *journal.HostStatus `json:"peer_report,omitempty"`

	Asks     []ask               `json:"asks,omitempty"`
	Takeover *takeover           `json:"takeover,omitempty"`
	Served   *journal.ResendFrom `json:"served,omitempty"`
	// Gone is Served when it found seqs no longer stored (nil: the last
	// ask served whole): published as the applied record's ResendGone,
	// the asker's signal to ask for a reseed (Task 17).
	Gone *journal.ResendFrom `json:"gone,omitempty"`

	// VoidAfter is the local time just before the last Tick that found
	// the lease held (journal.Fence.VoidAfter once it is not): kept so a
	// restart that finds the lease lost still voids post-loss rows.
	VoidAfter time.Time `json:"void_after,omitzero"`
	// HeldEpoch is the epoch this host last held at a tick (Host.heldEpoch),
	// kept so a restart that holds at another epoch still runs the void
	// pass for the rows written in the gap before it.
	HeldEpoch uint64 `json:"held_epoch,omitempty"`
	// PrunedTo is the seq handback_log was last pruned to.
	PrunedTo uint64 `json:"pruned_to,omitempty"`
}

// bindID is how the state file names its zone and host.
func bindID(s string) string {
	sum := sha256.Sum256([]byte("aoh-runner-state\x00" + s))
	return hex.EncodeToString(sum[:])
}

// loadState reads path. A missing file is a fresh state; a damaged file or
// one bound to another zone or host is a fresh state too (logged): every
// field may start over (spec: Pull from 0 is safe, Apply of applied seqs
// is a no-op; the gate is computed again from the lease record and a full
// pull; a served ask is served again).
func loadState(path, zone, self string) runnerState {
	fresh := runnerState{Zone: bindID(zone), Self: bindID(self)}
	raw, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return fresh
	case err != nil:
		log.Printf("aoh host: runner state unreadable, starting over")
		return fresh
	}
	var st runnerState
	if err := json.Unmarshal(raw, &st); err != nil {
		log.Printf("aoh host: runner state damaged, starting over")
		return fresh
	}
	if st.Zone != fresh.Zone || st.Self != fresh.Self {
		log.Printf("aoh host: runner state of another link or host, starting over")
		return fresh
	}
	return st
}

// stateFile saves the runner state when it changed.
type stateFile struct {
	path    string
	last    []byte
	syncDir func(string) error
}

// save writes st atomically (0600, the directory synced) when it differs
// from the last save. Failure: the file keeps its previous content (the
// write is a rename); the caller saves again on its next change, and
// meanwhile a restart reads the older state, which is safe (runnerState).
func (f *stateFile) save(st runnerState) error {
	raw, err := json.Marshal(st)
	if err != nil {
		return fmt.Errorf("aoh host: encoding the runner state: %w", err)
	}
	if bytes.Equal(raw, f.last) {
		return nil
	}
	if err := fsutil.WriteFileAtomic(f.path, raw, 0o600); err != nil {
		return fmt.Errorf("aoh host: saving the runner state: %w", err)
	}
	if err := f.syncDir(filepath.Dir(f.path)); err != nil {
		return fmt.Errorf("aoh host: saving the runner state: %w", err)
	}
	f.last = raw
	return nil
}

// syncDir fsyncs dir so a rename in it is durable.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
