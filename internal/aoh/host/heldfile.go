package host

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"watchtower/internal/aoh/lease"
	"watchtower/internal/fsutil"
)

// HeldFileName is the held-status file in the hub dir: what other
// processes of this host (the CLI, the in-process tower's Run Now) read to
// learn whether this host may write gated data (ReadHeld).
const HeldFileName = "aoh-runner-status.json"

// heldStatus is the held-status file. UntilBootNS is a reading of this
// host's boot clock (lease.BootClock: counts sleep), never a wall clock;
// it is comparable only within the boot BootID names.
type heldStatus struct {
	Held        bool   `json:"held"`
	Epoch       uint64 `json:"epoch,omitempty"`
	UntilBootNS int64  `json:"until_boot_ns,omitempty"`
	BootID      string `json:"boot_id,omitempty"`
	Reason      string `json:"reason,omitempty"`
	// Workspace is the runner's workspace (Config.Workspace): a reader of
	// another workspace of this data root reads not held.
	Workspace string `json:"workspace,omitempty"`
}

// ReadHeld says whether this host held the writer lease for workspace, as
// its runner last wrote: true only when the file says held for that
// workspace, was written in this boot, and its deadline has not passed on
// the boot clock. Any doubt (no file, a
// damaged one, no boot id or boot clock) is false: fail closed.
func ReadHeld(hubDir, workspace string) bool {
	held, _ := readHeldEpoch(hubDir, workspace, lease.BootClock, bootID)
	return held
}

// ReadHeldEpoch is ReadHeld with the epoch of the lease the file says is
// held (0 when not held): what a CLI executor fences its run's end on
// (Task 21), as the daemon's executor fences on the in-memory lease.
func ReadHeldEpoch(hubDir, workspace string) (bool, uint64) {
	return readHeldEpoch(hubDir, workspace, lease.BootClock, bootID)
}

func readHeld(hubDir, workspace string, boot func() (time.Duration, error), bootID func() (string, error)) bool {
	held, _ := readHeldEpoch(hubDir, workspace, boot, bootID)
	return held
}

func readHeldEpoch(hubDir, workspace string, boot func() (time.Duration, error), bootID func() (string, error)) (bool, uint64) {
	raw, err := os.ReadFile(filepath.Join(hubDir, HeldFileName))
	if err != nil {
		return false, 0
	}
	var s heldStatus
	if json.Unmarshal(raw, &s) != nil || !s.Held || s.BootID == "" || s.Workspace != workspace {
		return false, 0
	}
	id, err := bootID()
	if err != nil || id != s.BootID {
		return false, 0
	}
	now, err := boot()
	if err != nil || int64(now) >= s.UntilBootNS {
		return false, 0
	}
	return true, s.Epoch
}

// writeHeld replaces the held-status file (0600, atomic; the directory is
// not synced: after a crash the file may be older, and a reboot makes it
// stale by its boot id anyway). Failure: the old file stays, and its
// deadline still bounds it; the runner writes again on its next tick, and
// the Host's own HeldNow never reads the file.
//
// Writers: the runner goroutine only.
func writeHeld(path string, s heldStatus) error {
	raw, err := json.Marshal(s)
	if err != nil {
		return fmt.Errorf("aoh host: encoding the held status: %w", err)
	}
	if err := fsutil.WriteFileAtomic(path, raw, 0o600); err != nil {
		return fmt.Errorf("aoh host: writing the held status: %w", err)
	}
	return nil
}
