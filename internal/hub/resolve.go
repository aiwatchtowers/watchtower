package hub

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/db/lockmetrics"
	"watchtower/internal/hub/hostkind"
	"watchtower/internal/hub/state"
	"watchtower/internal/policy"
	"watchtower/internal/sessionhost"
	"watchtower/internal/sessionstart"
)

// Mode is how a hub runs: the phase-1 test mode (WATCHTOWER_HUB_DIR in a
// hubtest-* workspace), the live mode (a headless or a desktop host), or off.
type Mode string

// The modes.
const (
	ModeOff  Mode = ""
	ModeTest Mode = "test"
	ModeLive Mode = "live"
)

// Why a live hub does not start (each also a Refusal class).
var (
	// ErrHubDisabled: the owner has not turned the live hub on (hub enable).
	ErrHubDisabled = errors.New("hub: the hub is turned off")
	// ErrPolicyOff: the managed MobileSync policy is off.
	ErrPolicyOff = errors.New("hub: the MobileSync policy is off")
)

// Resolve is the daemon's only way to a hub: the Options to Run (o.Mode is
// ModeTest or ModeLive), or the reason (Refusal(err)) the hub stays off.
//
// WATCHTOWER_HUB_DIR set: the phase-1 test mode through FromEnv, exactly as
// before (a set dir never falls back to live). Else the host kind decides,
// once, here (no re-check while the hub runs, ask #827): a desktop host gets
// resolveDesktop's live mode, whose gate Run keeps (nothing under the live
// dir or MobileHub/ is created or opened here). On a headless host the live
// hub in DefaultDir starts only when its
// sidecar exists with hub_meta.enabled = 1 (read-only; the dir is never
// created here), the MobileSync policy is not off, a valid relay origin is
// set and the session-host socket folder is usable.
func Resolve(cfg *config.Config, d *db.DB, p hostkind.Probe) (Options, error) {
	kind, _ := hostkind.Detect(p)
	if os.Getenv(EnvHubDir) != "" {
		o, _, err := FromEnv(cfg, d)
		if err != nil {
			return Options{}, err
		}
		o.Mode, o.Host = ModeTest, kind
		return o, nil
	}
	if kind == hostkind.Desktop {
		return resolveDesktop(cfg, d, p)
	}
	dir, origin, err := liveGate(cfg)
	keepLockMetrics(d)
	if err != nil {
		return Options{}, err
	}
	sock, err := sessionhost.DefaultSocket()
	if err != nil {
		return Options{}, fmt.Errorf("%w: %w", sessionhost.ErrRunDirUnusable, err)
	}
	// A headless hub runs spec §7.3's relay-only rules: paused while no
	// phone holding it pays.
	return Options{
		Dir: dir, RelayOrigin: origin, RecordingsDir: filepath.Join(dir, "recordings"), DB: d,
		SessionStart: sessionstart.Deps{Socket: sock, LegacySockets: sessionhost.LegacySockets(sock)}, Mode: ModeLive, Host: kind,
		RelayOnlyRules: true,
	}, nil
}

// resolveDesktop is a desktop host's live mode (phase 3 Task 21): always
// Options for Run, which holds the hub off -- without the hub lock, without
// creating or opening the sidecar -- until the never-two-hubs gate opens
// (adoption finished and keys handed over, or no Swift state and Mobile
// turned on), then keeps it off while a v1 session host answers or the
// MobileSync policy is off, re-checking each cycle: Resolve runs once per
// daemon start. A desktop host needs no relay origin (CloudKit only without
// one) and runs no relay-only rules (CloudKit is free).
func resolveDesktop(cfg *config.Config, d *db.DB, p hostkind.Probe) (Options, error) {
	dir, err := DefaultDir()
	if err != nil {
		return Options{}, err
	}
	support, err := config.AppSupportDir()
	if err != nil {
		return Options{}, err
	}
	keepLockMetrics(d)
	sock, err := sessionhost.DefaultSocket()
	if err != nil {
		return Options{}, fmt.Errorf("%w: %w", sessionhost.ErrRunDirUnusable, err)
	}
	o := Options{Dir: dir, DB: d, SessionStart: sessionstart.Deps{Socket: sock, LegacySockets: sessionhost.LegacySockets(sock)}, Mode: ModeLive, Host: hostkind.Desktop}
	return desktopOptions(o, cfg, p, support), nil
}

// keepLockMetrics points this process's dblock.jsonl sink back at the
// daemon's database: state.OpenReadOnly (reading the switch) re-points it at
// the hub dir. d is nil only for a hub with no database (Options.DB nil,
// tests).
func keepLockMetrics(d *db.DB) {
	if d == nil {
		return
	}
	path, err := mainFile(context.Background(), d)
	if err != nil {
		log.Printf("hub: the lock-metrics sink stays in the hub dir (%s)", errClass(err))
		return
	}
	lockmetrics.Configure(path)
}

// liveGate is the live hub's start rule on a headless host: its dir and
// relay origin, or why it stays off (ErrHubDisabled, ErrPolicyOff,
// ErrNoRelayOrigin). Nothing is created.
func liveGate(cfg *config.Config) (dir, origin string, err error) {
	dir, err = DefaultDir()
	if err != nil {
		return "", "", err
	}
	on, err := liveEnabled(dir)
	if err != nil {
		return "", "", err
	}
	if !on {
		return "", "", ErrHubDisabled
	}
	if policy.MobileSync() == policy.MobileOff {
		return "", "", ErrPolicyOff
	}
	origin = RelayOrigin(cfg)
	if origin == "" {
		return "", "", ErrNoRelayOrigin
	}
	if err := CheckRelayOrigin(origin); err != nil {
		return "", "", fmt.Errorf("%w: %w", ErrNoRelayOrigin, err)
	}
	return dir, origin, nil
}

// liveEnabled reads hub_meta.enabled from dir's sidecar, read-only; no
// sidecar (or no dir) reads as off.
func liveEnabled(dir string) (bool, error) {
	st, err := state.OpenReadOnly(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("%w: %w", ErrSidecarUnreadable, err)
	}
	defer func() { _ = st.Close() }()
	v, _, err := st.Meta(state.MetaEnabled)
	if err != nil {
		return false, fmt.Errorf("%w: %w", ErrSidecarUnreadable, err)
	}
	return v == "1", nil
}

// Dir is the hub dir the `hub …` CLI works in and the host's kind:
// WATCHTOWER_HUB_DIR when set (test mode), else DefaultDir (live mode, on a
// headless and a desktop host alike). Nothing is created.
func Dir(p hostkind.Probe) (dir string, mode Mode, kind hostkind.Kind, err error) {
	kind, _ = hostkind.Detect(p)
	if dir := os.Getenv(EnvHubDir); dir != "" {
		return dir, ModeTest, kind, nil
	}
	dir, err = DefaultDir()
	if err != nil {
		return "", ModeOff, kind, err
	}
	return dir, ModeLive, kind, nil
}

// OffReason is the reason the daemon's hub in mode would stay off before it
// writes any status ("" = none): not_test_workspace in test mode; disabled,
// policy_off, no_relay_origin (or sidecar_unreadable) in live mode. `hub
// status` shows it for a hub that is off.
func OffReason(cfg *config.Config, mode Mode) string {
	switch mode {
	case ModeTest:
		if _, _, err := FromEnv(cfg, nil); errors.Is(err, ErrNotTestWorkspace) {
			return ReasonNotTestWorkspace
		}
	case ModeLive:
		if _, _, err := liveGate(cfg); err != nil {
			return Refusal(err)
		}
	case ModeOff: // no hub dir: nothing to add
	}
	return ""
}
