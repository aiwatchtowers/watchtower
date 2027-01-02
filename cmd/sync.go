package cmd

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"encoding/json"
	"watchtower/internal/agentbus"
	"watchtower/internal/agentkind"
	"watchtower/internal/agentlogdb"
	"watchtower/internal/aiconsent"
	"watchtower/internal/askanswer"
	"watchtower/internal/atlassianpdr"
	"watchtower/internal/briefing"
	"watchtower/internal/caldav"
	"watchtower/internal/calendar"
	"watchtower/internal/chat"
	"watchtower/internal/chatengine"
	"watchtower/internal/chatstore"
	"watchtower/internal/coach"
	"watchtower/internal/config"
	"watchtower/internal/customtracks"
	"watchtower/internal/daemon"
	"watchtower/internal/dayplan"
	"watchtower/internal/db"
	"watchtower/internal/dbencrypt"
	"watchtower/internal/dbkey"
	"watchtower/internal/digest"
	"watchtower/internal/extsync"
	"watchtower/internal/features"
	"watchtower/internal/fsutil"
	"watchtower/internal/gmail"
	"watchtower/internal/guide"
	"watchtower/internal/harness"
	"watchtower/internal/hub"
	"watchtower/internal/hub/actions/handlers"
	hubplatform "watchtower/internal/hub/platform"
	"watchtower/internal/imap"
	"watchtower/internal/inbox"
	"watchtower/internal/inboxfeed"
	"watchtower/internal/issuekey"
	"watchtower/internal/jira"
	"watchtower/internal/linear"
	"watchtower/internal/llmusage"
	"watchtower/internal/logredact"
	"watchtower/internal/macload"
	"watchtower/internal/media"
	"watchtower/internal/meeting"
	"watchtower/internal/notify"
	"watchtower/internal/oauthclient"
	"watchtower/internal/orchestrator"
	"watchtower/internal/ownerconfirm"
	"watchtower/internal/platform"
	"watchtower/internal/policy"
	"watchtower/internal/powerstate"
	"watchtower/internal/prompts"
	"watchtower/internal/providerhealth"
	"watchtower/internal/providerrouting"
	"watchtower/internal/secretstore"
	"watchtower/internal/service"
	"watchtower/internal/sessioncleanup"
	"watchtower/internal/sessionmsg/delivery"
	"watchtower/internal/sessionstart"
	"watchtower/internal/skills"
	watchtowerslack "watchtower/internal/slack"
	"watchtower/internal/slackauth"
	"watchtower/internal/slackmode"
	"watchtower/internal/sync"
	"watchtower/internal/targets"
	"watchtower/internal/tower"
	"watchtower/internal/tower/commands"
	"watchtower/internal/tracks"
	"watchtower/internal/ui"
	"watchtower/internal/watchmanact"
	"watchtower/internal/watchmangoal"
	"watchtower/internal/workbenchfolders"

	"github.com/spf13/cobra"
	"golang.org/x/term"
)

var (
	syncFlagFull         bool
	syncFlagDaemon       bool
	syncFlagDetach       bool
	syncFlagStop         bool
	syncFlagNow          bool
	syncFlagNoSync       bool
	syncFlagChannels     []string
	syncFlagWorkers      int
	syncFlagSkipDMs      bool
	syncFlagDays         int
	syncFlagProgressJSON bool
	syncFlagNoPipelines  bool
	syncFlagUsersOnly    bool
	syncFlagAccount      int64
	syncStopFlagForce    bool
	syncStopFlagInternal bool
)

var syncCmd = &cobra.Command{
	Use:   "sync",
	Short: "Sync Slack workspace data to local database",
	Long: `Fetches workspace metadata, messages, and threads from Slack and stores them in the local SQLite database.

--users-only fetches just each Slack account's team, current user and full
user roster (users.list, every page) into the users table — no search,
channels, messages or AI pipelines — the Slack user roster only, e.g. right
after a Slack connect during onboarding. It ignores the roster's once-a-day
throttle and records the fetch, so the next regular sync does not fetch the
roster again within the day. It takes no
sync lock, so it runs alongside a running daemon. --account <id> limits it to
one Slack account (default: every enabled account). With --progress-json it
prints the usual progress lines: while users.list pages arrive,
user_profiles_total is the running count fetched and user_profiles_done is 0
(Slack reports no total up front); while saving, user_profiles_total is the
final count and user_profiles_done the users saved; the last line per
account has phase "Done", or carries "error".`,
	RunE: runSync,
}

var syncStopCmd = &cobra.Command{
	Use:   "stop",
	Short: "Stop a running detached daemon",
	Long: `Stops the running daemon. The owner's stop first ends the chat (every running
chat turn is stopped and its session closed) and, once the daemon is gone,
writes <workspace>/daemon.stopped so the app shows the chat as stopped
instead of starting the daemon again; the next daemon start removes it.

--internal is the app's own restart: chat turns keep running in their
sessions (the next daemon reattaches to them) and no marker is written.`,
	RunE: runSyncStopCmd,
}

func init() {
	rootCmd.AddCommand(syncCmd)
	syncCmd.AddCommand(syncStopCmd)
	syncStopCmd.Flags().BoolVar(&syncStopFlagForce, "force", false, "if the daemon does not stop within the grace period, escalate to SIGKILL")
	syncStopCmd.Flags().BoolVar(&syncStopFlagInternal, "internal", false, "the app's own restart: leave chat turns running and write no stopped marker")
	syncCmd.Flags().BoolVar(&syncFlagFull, "full", false, "re-fetch all history within the initial history window")
	syncCmd.Flags().BoolVar(&syncFlagDaemon, "daemon", false, "run in daemon mode with periodic syncing")
	syncCmd.Flags().BoolVar(&syncFlagDetach, "detach", false, "start daemon in the background (requires --daemon)")
	syncCmd.Flags().BoolVar(&syncFlagStop, "stop", false, "stop a running detached daemon")
	syncCmd.Flags().BoolVar(&syncFlagNoSync, "no-sync", false, "with --daemon: serve the tower socket and run no sync cycle, scheduled automation or plan-usage poll (the app's start before onboarding finishes; never stored)")
	syncCmd.Flags().BoolVar(&syncFlagNow, "now", false, "ask the running daemon to sync immediately instead of waiting for its next poll")
	syncCmd.Flags().StringSliceVar(&syncFlagChannels, "channels", nil, "limit sync to specific channel names or IDs")
	syncCmd.Flags().IntVar(&syncFlagWorkers, "workers", 0, "number of concurrent sync workers (0 = use config default)")
	syncCmd.Flags().BoolVar(&syncFlagSkipDMs, "skip-dms", false, "skip syncing DMs and group DMs")
	syncCmd.Flags().BoolVar(&syncFlagProgressJSON, "progress-json", false, "output progress as JSON lines to stdout")
	syncCmd.Flags().IntVar(&syncFlagDays, "days", 0, "override initial_history_days for this run")
	syncCmd.Flags().BoolVar(&syncFlagNoPipelines, "no-pipelines", false, "sync messages only, skip digest/tracks/people/briefing pipelines")
	syncCmd.Flags().BoolVar(&syncFlagUsersOnly, "users-only", false, "fetch only the Slack user roster (team, current user, users.list), no messages or AI")
	syncCmd.Flags().Int64Var(&syncFlagAccount, "account", 0, "with --users-only: the Slack account id to fetch (default: every enabled account)")
}

func runSyncStopCmd(cmd *cobra.Command, args []string) error {
	cfg, err := config.Load(flagConfig)
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}
	if flagWorkspace != "" {
		cfg.ActiveWorkspace = flagWorkspace
	}
	if err := cfg.ValidateWorkspace(); err != nil {
		return fmt.Errorf("invalid config: %w", err)
	}
	return runSyncStopOpts(cfg, syncStopFlagForce, syncStopFlagInternal)
}

func pidFilePath(cfg *config.Config) string {
	return filepath.Join(cfg.WorkspaceDir(), "daemon.pid")
}

func logFilePath(cfg *config.Config) string {
	return filepath.Join(cfg.WorkspaceDir(), "daemon.log")
}

func syncLogFilePath(cfg *config.Config) string {
	return filepath.Join(cfg.WorkspaceDir(), "watchtower.log")
}

func syncResultPath(cfg *config.Config) string {
	return filepath.Join(cfg.WorkspaceDir(), "last_sync.json")
}

// maxLogSize is the size past which a log file is rotated: the current file
// is renamed to "<name>.1" (replacing the previous generation) and a fresh
// file is started. daemon.log is checked at open (runSyncDetach); the
// daemon's own stream, watchtower.log, is additionally kept under the cap
// while the process runs, by the rotatingFile writer in logfile.go.
const maxLogSize = 20 * 1024 * 1024

// rotateLogIfOversized renames path to path+".1" when the file exceeds
// maxLogSize, so the next open starts fresh. The returned error is for
// logging only — rotation must never block a sync, so the caller proceeds
// and appends to the existing file on failure.
func rotateLogIfOversized(path string) error {
	return rotateLogIfLargerThan(path, maxLogSize)
}

// rotateLogIfLargerThan is rotateLogIfOversized with the cap supplied by the
// caller, so rotatingFile can share exactly these rename semantics under the
// small cap its tests inject.
func rotateLogIfLargerThan(path string, maxSize int64) error {
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("stat %s: %w", path, err)
	}
	if info.Size() <= maxSize {
		return nil
	}
	// os.Rename replaces an existing ".1" atomically on POSIX.
	if err := os.Rename(path, path+".1"); err != nil {
		return fmt.Errorf("rename %s: %w", path, err)
	}
	return nil
}

// syncStopGracePeriod is how long a plain "sync stop" waits for the daemon
// to exit after SIGTERM before giving up and printing the --force hint.
const syncStopGracePeriod = 10 * time.Second

// syncStopForceGracePeriod is how long "sync stop --force" waits after
// escalating to a second SIGTERM — which, after cmd/shutdown.go's
// notifyShutdownContext fix, terminates outright any command built on it —
// before resorting to SIGKILL, and again after SIGKILL before giving up.
const syncStopForceGracePeriod = 5 * time.Second

// syncStopPollInterval is the liveness-poll tick used while waiting out
// either grace period above.
const syncStopPollInterval = 200 * time.Millisecond

// syncStopKill sends the stop's signals and syncStopWaitExit waits out a
// grace period for the daemon's exit. Package vars so tests record every
// signal sent and resolve each wait on the helper process's own events
// (it handled the signal and lives on, or it exited) instead of a clock.
var (
	syncStopKill     = syscall.Kill
	syncStopWaitExit = waitForProcessExit
)

// errProcessGone marks a signal delivery that failed only because the
// target process had already exited between our last liveness check and
// the kill(2) call — not a real error.
var errProcessGone = errors.New("process already exited")

// verifyDaemonAlive re-confirms, immediately before forceStopSync escalates
// to a further signal, that pid still refers to the same watchtower daemon
// FindConfirmedProcess resolved earlier in runSyncStop — never assumed to
// still hold after a multi-second grace-period wait. It re-runs
// daemon.FindConfirmedProcess against pidPath, which applies the same
// start-time + process-name identity check used to resolve pid in the
// first place, and fails SAFE: an unconfirmable identity
// (daemon.ErrIdentityUnconfirmed — a transient read failure, not a
// positive "gone" or "reused" result) refuses the escalation exactly like a
// confirmed mismatch, rather than assuming "still ours" and sending a
// signal to a process we can no longer verify.
//
// This function does NOT remove the pid file itself (unlike a bare
// FindProcess call, whose side effect the plain-stop path used to lean on)
// — see reapPIDFile, which every branch that stops signalling calls
// separately via daemon.FindProcess directly, so a test stubbing this seam
// to control signalling decisions can never also silently suppress file
// cleanup.
//
// A package var, not a plain function, so tests can simulate
// "gone/reused/unconfirmable" deterministically (real PID reuse is not
// something a test can force) — the daemon-shutdown-hang RCA's
// package-var-seam precedent (syncStopKill, syncStopWaitExit).
var verifyDaemonAlive = func(pidPath string, pid int) bool {
	current, err := daemon.FindConfirmedProcess(pidPath)
	if err != nil {
		// Covers daemon.ErrIdentityUnconfirmed and any other read error:
		// fail safe. Do NOT treat an unverifiable identity as "still the
		// daemon, keep escalating" — that was the pre-fix behavior and is
		// exactly backwards for a function gating a real signal.
		return false
	}
	return current == pid
}

// reapPIDFile asks daemon.FindProcess to re-read pidPath and decide for
// itself whether to remove it: FindProcess only ever deletes a pid file
// when the pid it CURRENTLY names is confirmed dead or confirmed a
// different (reused) process — never for a live, unconfirmable, or
// confirmed-same process. Every branch below that has just finished
// signalling (or found the target already gone) calls this INSTEAD OF
// daemon.RemovePID directly, so a fresh daemon that claimed pidPath in the
// race window since we last looked never has its still-valid file deleted
// out from under it. Called directly (not through the verifyDaemonAlive
// seam) so a test stubbing verifyDaemonAlive to control a signalling
// decision can never also disable this cleanup.
func reapPIDFile(pidPath string) {
	_, _ = daemon.FindProcess(pidPath)
}

// runSyncStop is the owner's stop (`sync stop`, `sync --stop`).
func runSyncStop(cfg *config.Config, force bool) error {
	return runSyncStopOpts(cfg, force, false)
}

// The owner's stop's chat steps and marker (unified chat spec §7; test
// seams).
var (
	requestChatShutdown  = chatengine.RequestShutdown
	shutdownChatSessions = chatengine.ShutdownSessions
	writeStoppedMarker   = daemon.WriteStoppedMarker
)

// chatShutdownBudget bounds the owner's stop's chat step (every session's
// close, 2 s, SIGTERM, 3 s, SIGKILL).
const chatShutdownBudget = 15 * time.Second

// runSyncStopOpts stops the daemon. The owner's stop (not internal) first
// ends the chat — chat_shutdown on chat.sock, or the sessions reaped
// directly when no engine answers — then sends SIGTERM, and once the
// daemon is gone writes the stopped marker. An internal stop (the app's
// restart chains) only stops the daemon: its chat sessions run on and the
// next daemon reattaches to them (D23).
func runSyncStopOpts(cfg *config.Config, force, internal bool) error {
	pidPath := pidFilePath(cfg)
	pid, err := daemon.FindConfirmedProcess(pidPath)
	if err != nil {
		if errors.Is(err, daemon.ErrIdentityUnconfirmed) {
			return fmt.Errorf("cannot confirm PID %d is the watchtower daemon (its identity could not be verified); refusing to signal it — check manually, e.g. `ps -p %d`", pid, pid)
		}
		return fmt.Errorf("reading pid file: %w", err)
	}
	if !internal {
		if err := shutdownChat(cfg); err != nil {
			fmt.Fprintf(os.Stderr, "chat shutdown: %v\n", err)
		}
	}
	err = stopDaemonPID(pidPath, pid, force)
	if err == nil && !internal {
		if err := writeStoppedMarker(cfg.WorkspaceDir(), time.Now(), "cli"); err != nil {
			fmt.Fprintf(os.Stderr, "sync stop: %v\n", err)
		}
	}
	return err
}

// shutdownChat ends every chat turn and session before the owner's stop:
// through the engine on chat.sock, else (no daemon answers) directly, each
// step on its own budget. An error means a session may still run.
func shutdownChat(cfg *config.Config) error {
	return shutdownChatWithin(cfg, chatShutdownBudget)
}

// shutdownChatWithin is shutdownChat with socketBudget for the chat.sock
// step: the app, which has already asked the engine, passes a short one
// (`chat shutdown --socket-timeout`) so the direct reap runs inside its
// watchdog.
func shutdownChatWithin(cfg *config.Config, socketBudget time.Duration) error {
	ws, tmp := cfg.WorkspaceDir(), platform.SocketTempDir()
	ctx, cancel := context.WithTimeout(context.Background(), socketBudget)
	err := requestChatShutdown(ctx, chatengine.SocketPath(ws, tmp))
	cancel()
	if err == nil {
		return nil
	}
	ctx, cancel = context.WithTimeout(context.Background(), chatShutdownBudget)
	defer cancel()
	return shutdownChatSessions(ctx, ws, tmp)
}

// stopDaemonPID sends the daemon pid (0 = none running) SIGTERM and waits
// for it; force escalates.
func stopDaemonPID(pidPath string, pid int, force bool) error {
	if pid == 0 {
		fmt.Println("No daemon is running.")
		return nil
	}

	fmt.Printf("Stopping daemon (PID %d)...\n", pid)
	if err := signalStop(pid, syscall.SIGTERM); err != nil {
		if errors.Is(err, errProcessGone) {
			reapPIDFile(pidPath)
			fmt.Println("Daemon stopped.")
			return nil
		}
		return fmt.Errorf("sending SIGTERM: %w", err)
	}

	if syncStopWaitExit(pid, syncStopGracePeriod) {
		// pid is confirmed gone. reapPIDFile re-reads the file and removes
		// it only if FindProcess itself decides to — which leaves a
		// *different*, live, correctly-identified daemon's pid file
		// untouched, in case one started in the grace-period window we
		// just waited out. Calling RemovePID directly here would delete
		// such a fresh daemon's still-valid state.
		reapPIDFile(pidPath)
		fmt.Println("Daemon stopped.")
		return nil
	}

	if !force {
		fmt.Printf("Daemon (PID %d) is still shutting down; run 'watchtower sync stop --force' to kill it\n", pid)
		return fmt.Errorf("daemon (PID %d) did not exit within %s", pid, syncStopGracePeriod)
	}
	return forceStopSync(pidPath, pid)
}

// forceStopSync escalates against a daemon that ignored the initial
// SIGTERM: a second SIGTERM — which notifyShutdownContext's second-signal
// fix turns into an immediate kill for any command built on it (RCA §6b) —
// and, failing that, SIGKILL. SIGKILL is never the default stop path
// (global constraint #7); it only runs here, after --force was explicitly
// requested and a plain SIGTERM already timed out.
//
// pid was resolved once, up to syncStopGracePeriod (10s) ago, by the
// FindConfirmedProcess call in runSyncStop. Each grace-period wait below is another
// window in which the daemon can exit and the OS can hand pid to an
// unrelated process — so immediately before EVERY signal after the first
// (the second SIGTERM, and SIGKILL), verifyDaemonAlive re-confirms pid is
// still the same watchtower daemon before escalating. Skipping that
// re-check risks SIGKILLing a process we never meant to touch.
func forceStopSync(pidPath string, pid int) error {
	if !verifyDaemonAlive(pidPath, pid) {
		fmt.Printf("Daemon (PID %d) can no longer be confirmed as still running; nothing more to signal.\n", pid)
		return nil
	}
	fmt.Printf("Daemon (PID %d) still running; sending a second SIGTERM...\n", pid)
	if err := signalStop(pid, syscall.SIGTERM); err != nil {
		if errors.Is(err, errProcessGone) {
			reapPIDFile(pidPath)
			fmt.Printf("Daemon (PID %d) stopped (SIGTERM).\n", pid)
			return nil
		}
		return fmt.Errorf("sending second SIGTERM: %w", err)
	}
	if syncStopWaitExit(pid, syncStopForceGracePeriod) {
		reapPIDFile(pidPath)
		fmt.Printf("Daemon (PID %d) stopped (SIGTERM).\n", pid)
		return nil
	}

	if !verifyDaemonAlive(pidPath, pid) {
		fmt.Printf("Daemon (PID %d) can no longer be confirmed as still running; nothing more to signal.\n", pid)
		return nil
	}
	fmt.Printf("Daemon (PID %d) still running; sending SIGKILL...\n", pid)
	if err := signalStop(pid, syscall.SIGKILL); err != nil {
		if errors.Is(err, errProcessGone) {
			reapPIDFile(pidPath)
			fmt.Printf("Daemon (PID %d) stopped (SIGKILL).\n", pid)
			return nil
		}
		return fmt.Errorf("sending SIGKILL: %w", err)
	}
	if !syncStopWaitExit(pid, syncStopForceGracePeriod) {
		return fmt.Errorf("daemon (PID %d) did not exit even after SIGKILL", pid)
	}
	reapPIDFile(pidPath)
	fmt.Printf("Daemon (PID %d) stopped (SIGKILL).\n", pid)
	return nil
}

// signalStop sends sig to pid, treating "no such process" as success (the
// process exited in the gap between our last liveness poll and this
// signal) rather than an error.
func signalStop(pid int, sig syscall.Signal) error {
	if err := syncStopKill(pid, sig); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return errProcessGone
		}
		return err
	}
	return nil
}

// waitForProcessExit polls pid's liveness until it is gone or grace
// elapses, returning whether it exited within the window.
func waitForProcessExit(pid int, grace time.Duration) bool {
	deadline := time.Now().Add(grace)
	for {
		if syscall.Kill(pid, 0) != nil {
			return true
		}
		if !time.Now().Before(deadline) {
			return false
		}
		time.Sleep(syncStopPollInterval)
	}
}

// runSyncNow asks a running daemon to start a sync now. It deliberately does
// not fall back to syncing in this process: the daemon holds an exclusive
// flock on sync.lock, so a local sync would fail on the lock anyway, and a
// second syncer racing the daemon is exactly what that lock exists to prevent.
func runSyncNow(cfg *config.Config) error {
	pid, err := signalSyncNow(cfg)
	if err != nil {
		return err
	}
	if pid == 0 {
		return errors.New("no daemon is running (start one with: watchtower sync --daemon --detach)")
	}
	fmt.Printf("Sync requested (daemon PID %d).\n", pid)
	return nil
}

// signalSyncNow sends a running daemon daemon.TriggerSignal and returns its
// PID, or 0 (and no error) when no daemon is running.
func signalSyncNow(cfg *config.Config) (int, error) {
	pidPath := pidFilePath(cfg)
	pid, err := daemon.FindConfirmedProcess(pidPath)
	if err != nil {
		if errors.Is(err, daemon.ErrIdentityUnconfirmed) {
			return 0, fmt.Errorf("cannot confirm PID %d is the watchtower daemon (its identity could not be verified); refusing to signal it — check manually, e.g. `ps -p %d`", pid, pid)
		}
		return 0, fmt.Errorf("reading pid file: %w", err)
	}
	if pid == 0 {
		return 0, nil
	}
	if err := syscall.Kill(pid, daemon.TriggerSignal); err != nil {
		return 0, fmt.Errorf("signalling daemon (PID %d): %w", pid, err)
	}
	return pid, nil
}

func runSyncDetach(cfg *config.Config) error {
	pidPath := pidFilePath(cfg)
	pid, err := daemon.FindProcess(pidPath)
	if err != nil {
		return fmt.Errorf("checking existing daemon: %w", err)
	}
	if pid != 0 {
		return fmt.Errorf("daemon already running (PID %d)", pid)
	}

	logPath := logFilePath(cfg)
	if err := fsutil.MakePrivateDir(filepath.Dir(logPath)); err != nil {
		return fmt.Errorf("creating log directory: %w", err)
	}

	rotationErr := rotateLogIfOversized(logPath)
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("opening log file: %w", err)
	}
	defer logFile.Close()
	if rotationErr != nil {
		fmt.Fprintf(logFile, "%s log rotation: %v (continuing without rotation)\n",
			time.Now().Format("2006/01/02 15:04:05"), rotationErr)
	}

	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("finding executable: %w", err)
	}

	child := detachedChild(exe, os.Args[1:])
	child.Stdout = logFile
	child.Stderr = logFile
	child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}

	if err := child.Start(); err != nil {
		return fmt.Errorf("starting daemon: %w", err)
	}

	fmt.Printf("Daemon started (PID %d)\n", child.Process.Pid)
	fmt.Printf("Log: %s\n", logPath)
	return nil
}

// detachedChild re-execs exe with args (this process's own, so --no-sync and
// every other flag carry over) and the detach env var set.
func detachedChild(exe string, args []string) *exec.Cmd {
	child := exec.Command(exe, args...)
	child.Env = detachedChildEnv(os.Environ())
	return child
}

// detachedChildEnv is the detached daemon's environment: the parent's,
// without GOTRACEBACK (the default, single, prints the panicking stack but
// not the other goroutines' frames), plus the detach marker.
func detachedChildEnv(environ []string) []string {
	env := make([]string, 0, len(environ)+1)
	for _, kv := range environ {
		if !strings.HasPrefix(kv, "GOTRACEBACK=") {
			env = append(env, kv)
		}
	}
	return append(env, daemon.DetachEnvKey+"=1")
}

// validateSyncConfig checks what a sync needs from config.yaml: a usable
// active_workspace. Slack is optional — without a token the daemon still runs
// (Calendar, Gmail, Jira keep syncing) and only the Slack phase is skipped.
// A missing `workspaces.<name>` block is fine too: since Slack multi-account
// the token lives in an account's saved token and `auth login` no longer writes
// that block, so a fresh install has none. Only a legacy config-embedded
// token, when present, is still validated for shape. Deliberately dropped
// with it: the old side effect of rejecting an active_workspace absent from
// a non-empty legacy block — that block is a migration remnant, not a
// registry of valid workspaces, and no other command ever consulted it.
func validateSyncConfig(cfg *config.Config) error {
	if err := cfg.ValidateWorkspace(); err != nil {
		return fmt.Errorf("invalid config: %w", err)
	}
	if legacySlackConfigToken(cfg) != "" {
		if err := cfg.Validate(); err != nil {
			return fmt.Errorf("invalid config: %w", err)
		}
	}
	return nil
}

func runSync(cmd *cobra.Command, args []string) error {
	cfg, err := config.Load(flagConfig)
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}
	if err := applyFlagOverrides(cfg); err != nil {
		return err
	}

	if err := validateUsersOnlyFlags(); err != nil {
		return err
	}

	// A one-shot or --users-only sync is a Slack sync in this process; the
	// daemon checks the policy per phase and cycle instead.
	if !syncFlagDaemon && !syncFlagStop && !syncFlagNow {
		if err := sourceRefusal("slack"); err != nil {
			return err
		}
	}

	// A sync in this process or a Sync Now signal on a host linked to an
	// always-on hub needs the writer lease; --stop and a daemon start do
	// not (the daemon gates each phase itself). `--daemon --now` is a Sync
	// Now signal, not a start, so it is checked.
	if !syncFlagStop && (!syncFlagDaemon || syncFlagNow) {
		if err := aohWriterRefusal(); err != nil {
			return err
		}
	}

	// --stop only needs workspace validation (no Slack token).
	if syncFlagStop {
		if err := cfg.ValidateWorkspace(); err != nil {
			return fmt.Errorf("invalid config: %w", err)
		}
		return runSyncStop(cfg, false)
	}

	// --now signals the running daemon; like --stop it never syncs in this
	// process, so it needs no Slack token either.
	if syncFlagNow {
		if err := cfg.ValidateWorkspace(); err != nil {
			return fmt.Errorf("invalid config: %w", err)
		}
		return runSyncNow(cfg)
	}

	if err := validateSyncConfig(cfg); err != nil {
		return err
	}

	// --detach re-execs the process in the background.
	// Skip if we're already the detached child (env key is set).
	if syncFlagNoSync && !syncFlagDaemon {
		return fmt.Errorf("--no-sync requires --daemon")
	}
	if syncFlagDetach && os.Getenv(daemon.DetachEnvKey) != "1" {
		if !syncFlagDaemon {
			return fmt.Errorf("--detach requires --daemon")
		}
		return runSyncDetach(cfg)
	}

	if err := fsutil.MakePrivateDir(cfg.WorkspaceDir()); err != nil {
		return fmt.Errorf("creating workspace directory: %w", err)
	}
	// Acquire exclusive lock to prevent concurrent syncs. --users-only takes
	// none: it writes only users and the account rows (idempotent upserts),
	// and the onboarding picker needs it while the daemon holds the lock.
	if !syncFlagUsersOnly {
		unlock, err := acquireSyncLock(cfg)
		if err != nil {
			return err
		}
		defer unlock()
	}

	// Every log line goes to watchtower.log, which the rotating writer keeps
	// under maxLogSize while the daemon runs; stderr is added only under
	// --verbose (see logWriterFor for why a detached child must not get it).
	logFile, err := newSyncLogWriter(cfg)
	if err != nil {
		return err
	}
	defer func() { _ = logFile.Close() }()

	isDetachedChild := os.Getenv(daemon.DetachEnvKey) == "1"
	logger := log.New(logWriterFor(logFile, flagVerbose, isDetachedChild), "", log.LstdFlags)
	if syncFlagDaemon {
		defer routeStdLog(logger)()
	}

	ctx, cancel := notifyShutdownContext(context.Background(), logger.Printf)
	defer cancel()
	ctx, stopRestart := withAOHRestart(ctx)
	defer stopRestart()

	var database *db.DB
	if syncFlagDaemon {
		var unpublish func()
		if unpublish, err = publishWaitingDaemon(pidFilePath(cfg)); err != nil {
			return err
		}
		defer unpublish()
		database, err = openDaemonDatabase(ctx, cfg.DBPath(), logger)
		// A clean stop, returned before aohRestartExit looks at ctx's cause:
		// only a shutdown signal can end the wait, since the config applier
		// that cancels ctx with errAOHRestart is wired after the database
		// opens (aohSettings). Should it ever run earlier, this return must
		// go through aohRestartExit too.
		if errors.Is(err, errStoppedWaitingForKey) {
			return nil
		}
		if err != nil {
			return daemonOpenFailed(logger, err)
		}
	} else {
		database, err = db.Open(cfg.DBPath())
	}
	if err != nil {
		return fmt.Errorf("opening database: %w", err)
	}
	defer database.Close()

	var slackImport legacyImport
	// --users-only skips it: it runs beside the daemon, whose own start does
	// it, and two processes migrating one token would race.
	if !syncFlagUsersOnly {
		slackImport = prepareSignIns(ctx, cfg, database, logger)
	}
	// Wire one Slack sync orchestrator per connected, enabled slack_accounts row.
	orchestrators, unavailable := wireSlackSyncers(ctx, database, cfg, slackImport, logger)

	if syncFlagUsersOnly {
		return runSyncUsersOnly(ctx, cmd.OutOrStdout(), cfg, database, orchestrators, unavailable, syncFlagAccount)
	}

	// Daemon mode: run periodic syncs until interrupted
	if syncFlagDaemon {
		return runSyncDaemon(ctx, cfg, database, logger, orchestrators)
	}

	// One-shot sync is a Slack sync — nothing to do without a connected account.
	if len(orchestrators) == 0 {
		if err := unavailable.first(); err != nil {
			return err
		}
		return fmt.Errorf("slack is not connected for workspace %q; run 'watchtower auth login' first", cfg.ActiveWorkspace)
	}

	// Override initial_history_days if --days specified
	if syncFlagDays > 0 {
		cfg.Sync.InitialHistoryDays = syncFlagDays
	}

	opts := sync.SyncOptions{
		Full:     syncFlagFull,
		Channels: syncFlagChannels,
		Workers:  syncFlagWorkers,
		SkipDMs:  syncFlagSkipDMs,
	}

	out := cmd.OutOrStdout()

	// In verbose mode: just run sync, logs go to stderr. Each connected
	// account's orchestrator runs in turn; one account's failure is recorded
	// but does not block the others (the fan-out pattern), and a single
	// aggregated result is written.
	if flagVerbose {
		var snaps []sync.Snapshot
		var firstErr error
		for _, o := range orchestrators {
			syncErr := o.Run(ctx, opts)
			snap := o.Progress().Snapshot()
			snaps = append(snaps, snap)
			if syncErr != nil && firstErr == nil {
				firstErr = syncErr
			}
			elapsed := time.Since(snap.StartTime).Round(time.Second)
			fmt.Fprintf(out, "Sync complete in %s: %d messages synced.\n",
				elapsed, snap.MessagesFetched)
		}
		if err := sync.WriteSyncResult(syncResultPath(cfg), sync.ResultFromSnapshots(snaps, firstErr)); err != nil {
			logger.Printf("warning: failed to write sync result: %v", err)
		}
		if firstErr != nil {
			return fmt.Errorf("sync failed: %w", firstErr)
		}
		if !syncFlagNoPipelines {
			runPostSyncPipelines(ctx, database, cfg, logger)
		}
		return nil
	}

	// Normal mode: progress display in background. Each connected account's
	// orchestrator runs in turn with its own progress display; failures are
	// recorded but do not block the remaining accounts (the fan-out pattern),
	// and a single aggregated result is written after all accounts finish.
	snaps, firstErr := runOrchestratorsWithProgress(ctx, orchestrators, func(ctx context.Context, o *sync.Orchestrator) error {
		return o.Run(ctx, opts)
	}, out, cfg)

	if wErr := sync.WriteSyncResult(syncResultPath(cfg), sync.ResultFromSnapshots(snaps, firstErr)); wErr != nil {
		logger.Printf("warning: failed to write sync result: %v", wErr)
	}
	if firstErr != nil {
		return fmt.Errorf("sync failed: %w", firstErr)
	}
	// Skip post-sync pipelines in --progress-json mode: that is a desktop
	// caller showing progress (the onboarding people load among them), and
	// the daemon's cycle runs the pipelines.
	if !syncFlagProgressJSON && !syncFlagNoPipelines {
		runPostSyncPipelines(ctx, database, cfg, logger)
	}
	return nil
}

// publishWaitingDaemon writes daemon.pid before the daemon opens its
// database, so `sync stop`, `db start-fresh` and the app see a daemon that
// waits for a locked key and can stop it. From here on the sync-trigger and
// automation-wake signals are caught and dropped until daemon.Run installs
// its own handlers: their default action would end the process. daemon.Run
// writes the same file again and removes it when it returns; the returned
// func removes it on every exit path while it still names this process (a
// no-op once Run has, and never a successor's file).
func publishWaitingDaemon(pidPath string) (unpublish func(), err error) {
	sink := make(chan os.Signal, 1)
	signal.Notify(sink, daemon.TriggerSignal, daemon.AutomationWakeSignal)
	if err := daemon.WritePID(pidPath); err != nil {
		signal.Stop(sink)
		return nil, fmt.Errorf("writing pid file: %w", err)
	}
	return func() {
		daemon.RemoveOwnPID(pidPath)
		signal.Stop(sink)
	}, nil
}

// daemonKeyRetry is how long the daemon waits before it opens its database
// again while the key is locked (before the first login after a restart).
// A var for tests.
var daemonKeyRetry = 30 * time.Second

// errStoppedWaitingForKey: the daemon was stopped while it waited for a
// locked key, a clean exit.
var errStoppedWaitingForKey = errors.New("stopped while waiting for the database key")

// openDaemonDatabase opens the daemon's database, after the schema upgrade
// the root's pre-run deferred on a locked key (schemaUpgradeDeferred). A
// locked key is retried every daemonKeyRetry, with one log line in all,
// until ctx ends (errStoppedWaitingForKey), and one more line when the key
// comes. Any other error — every other key failure, db.ErrNoKeySource
// included — is returned at once and never retried (daemonOpenFailed).
// A plaintext database opens without the key, but its sign-ins are sealed
// with it and most accounts are wired once, at start: there a locked key is
// waited for after the open, and a key file others can read fails it.
// On Linux an old plaintext database is encrypted first, once the schema is
// current (encryptAtDaemonStart). A plaintext original (`<file>.encrypting`)
// whose watchtower.db is missing or empty fails the start before anything
// opens (db.ErrOrphanTemp): it is the only copy of the data. One beside no
// agentlog.db costs only agent analytics (openAgentLog), and on Linux the
// encryption step until a person puts the file back.
func openDaemonDatabase(ctx context.Context, path string, logger *log.Logger) (*db.DB, error) {
	dir := filepath.Dir(path)
	if err := db.CheckOrphanTemp(path); err != nil {
		return nil, err
	}
	w := keyWait{logger: logger}
	if schemaUpgradeDeferred.Load() {
		if err := w.retry(ctx, upgradeSchemaFormat); err != nil {
			return nil, fmt.Errorf("schema upgrade: %w", err)
		}
		schemaUpgradeDeferred.Store(false)
	}
	if err := encryptAtDaemonStart(ctx, daemonGOOS, dir, keyStore(), logger); err != nil {
		return nil, err
	}
	var database *db.DB
	err := w.retry(ctx, func() (err error) {
		database, err = db.Open(path)
		return err
	})
	if err != nil || database.Keyed() {
		return database, err
	}
	if err := w.whileLocked(ctx, dir); err != nil {
		return nil, errors.Join(err, database.Close())
	}
	return database, nil
}

// whileLocked waits while dir's key is locked, and returns a key file that
// others can read (dbkey.ErrKeyFileExposed) at once: no sign-in could be read.
// Any other answer (there, not made yet, lost) ends the wait with nil; it
// never makes a key.
func (w *keyWait) whileLocked(ctx context.Context, dir string) error {
	keys := keyStore()
	if keys == nil {
		return nil
	}
	return w.retry(ctx, func() error {
		key, err := keys.Existing(dir)
		clear(key)
		if errors.Is(err, dbkey.ErrLocked) || errors.Is(err, dbkey.ErrKeyFileExposed) {
			return err
		}
		return nil
	})
}

// daemonKeyWaitOver ends a locked-key wait in the daemon's log.
const daemonKeyWaitOver = "The wait for Watchtower's database key is over; starting."

// daemonKeyStopHint follows a permanent key failure in the daemon's log. It
// names a command that starts the stopped service: after a clean exit the
// LaunchAgent stays loaded but not running, and `service install` kickstarts
// such an agent (O14 (a)); on Linux the systemd unit is restarted.
func daemonKeyStopHint(goos string) string {
	if goos == "darwin" {
		return "The background sync stays stopped. Once the database key is fixed, run " +
			"`watchtower service install`, or open the Watchtower app."
	}
	return "The background sync stays stopped. Once the database key is fixed, restart it with " +
		"`systemctl --user restart " + service.SystemdUnitName + "`."
}

// daemonOpenFailed is the daemon's answer to a failed open. A key failure's
// sentence goes to the log first (a LaunchAgent's stderr goes nowhere). A
// permanent one (key missing, wrong key, a damaged database, no entitlement,
// no key source) is a clean exit with a hint, so launchd's KeepAlive
// (SuccessfulExit false) stops relaunching a daemon that can only fail
// again; a retryable one (a Keychain error, a damaged key file, a key
// file others can read, a busy key) still exits 1, and so does an
// unencrypted original with no database beside it (db.ErrOrphanTemp): the
// next start works once the file is back.
func daemonOpenFailed(logger *log.Logger, err error) error {
	if errors.Is(err, db.ErrOrphanTemp) {
		logger.Println(orphanTempSentence(err))
		return fmt.Errorf("opening database: %w", err)
	}
	ke, ok := classifyKeyError(err)
	if !ok {
		return fmt.Errorf("opening database: %w", err)
	}
	logger.Println(ke.msg)
	switch ke.code {
	case "key_missing", "wrong_key", "damaged", "no_entitlement", "no_key_source":
		logger.Println(daemonKeyStopHint(runtime.GOOS))
		return nil
	}
	return fmt.Errorf("opening database: %w", err)
}

// keyWait retries an operation while the database key is locked, logging
// the wait once and its end once.
type keyWait struct {
	logger *log.Logger
	logged bool
}

// retry runs op until it succeeds or fails with anything but a locked key;
// ctx ending while it waits is errStoppedWaitingForKey.
func (w *keyWait) retry(ctx context.Context, op func() error) error {
	for {
		err := op()
		if err == nil || !errors.Is(err, dbkey.ErrLocked) {
			if w.logged && err == nil {
				w.logger.Println(daemonKeyWaitOver)
				w.logged = false
			}
			return err
		}
		if !w.logged {
			w.logger.Printf("%s Retrying every %s.", keySentenceLocked, daemonKeyRetry)
			w.logged = true
		}
		select {
		case <-ctx.Done():
			return errStoppedWaitingForKey
		case <-time.After(daemonKeyRetry):
		}
	}
}

// acquireSyncLock takes the workspace's exclusive sync.lock flock, refusing
// when another sync holds it; the returned func releases it.
func acquireSyncLock(cfg *config.Config) (func(), error) {
	lockPath := filepath.Join(cfg.WorkspaceDir(), "sync.lock")
	lockFile, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, fmt.Errorf("opening lock file: %w", err)
	}
	if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lockFile.Close()
		return nil, fmt.Errorf("another sync is already running (lock: %s)", lockPath)
	}
	return func() {
		_ = syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN)
		lockFile.Close()
	}, nil
}

// validateUsersOnlyFlags rejects flag combinations --users-only cannot honor:
// it is a one-shot roster fetch, never a daemon or a message sync, and
// --account only scopes it.
func validateUsersOnlyFlags() error {
	if syncFlagAccount != 0 && !syncFlagUsersOnly {
		return fmt.Errorf("--account requires --users-only")
	}
	if syncFlagUsersOnly && (syncFlagDaemon || syncFlagDetach || syncFlagFull || len(syncFlagChannels) > 0) {
		return fmt.Errorf("--users-only cannot be combined with --daemon, --detach, --full or --channels")
	}
	return nil
}

// runSyncUsersOnly runs the roster-only fetch (Orchestrator.RunUsersOnly) for
// accountID, or for every enabled account when accountID is 0, with the usual
// progress output. Like the regular sync's fan-out, one account's failure
// does not stop the others; the first error is returned. It writes no
// last_sync.json and runs no pipelines: no messages were synced. A failure
// before any account runs still ends --progress-json output with one line
// carrying the error, so a UI reading the stream always gets a terminal line.
func runSyncUsersOnly(ctx context.Context, out io.Writer, cfg *config.Config, database *db.DB, orchestrators []*sync.Orchestrator, unavailable unavailableSignIns, accountID int64) error {
	orchestrators, err := pickUsersOnlyOrchestrators(cfg, database, orchestrators, unavailable, accountID)
	if err != nil {
		if syncFlagProgressJSON {
			printProgressJSON(out, sync.Snapshot{Phase: sync.PhaseDone, StartTime: time.Now()}, err)
		}
		return err
	}
	_, firstErr := runOrchestratorsWithProgress(ctx, orchestrators, func(ctx context.Context, o *sync.Orchestrator) error {
		return o.RunUsersOnly(ctx)
	}, out, cfg)
	if firstErr != nil {
		return fmt.Errorf("users sync failed: %w", firstErr)
	}
	return nil
}

// pickUsersOnlyOrchestrators narrows the wired orchestrators to accountID (0
// = all of them). An account wireSlackSyncers did not wire is reported with
// its real reason — missing, removed, disabled, a sign-in that cannot be read
// now, or its recorded status and error (no saved token) — and no wired account
// at all is the first unavailable sign-in, else "not connected", naming an unmigrated legacy config token when one is the cause.
func pickUsersOnlyOrchestrators(cfg *config.Config, database *db.DB, orchestrators []*sync.Orchestrator, unavailable unavailableSignIns, accountID int64) ([]*sync.Orchestrator, error) {
	if accountID == 0 {
		if len(orchestrators) > 0 {
			return orchestrators, nil
		}
		if err := unavailable.first(); err != nil {
			return nil, err
		}
		if legacySlackConfigToken(cfg) != "" {
			return nil, fmt.Errorf("slack is not connected for workspace %q: its token is still in config.yaml; run 'watchtower sync' once (or start the daemon) to migrate it", cfg.ActiveWorkspace)
		}
		return nil, fmt.Errorf("slack is not connected for workspace %q; run 'watchtower auth login' first", cfg.ActiveWorkspace)
	}
	for _, o := range orchestrators {
		if o.AccountID() == accountID {
			return []*sync.Orchestrator{o}, nil
		}
	}
	acct, err := database.GetSlackAccount(accountID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, fmt.Errorf("slack account %d does not exist; see 'watchtower slack accounts'", accountID)
	case err != nil:
		return nil, err
	case acct.Status == "removed":
		return nil, fmt.Errorf("slack account %d was removed; reconnect it with 'watchtower slack login --account %d'", accountID, accountID)
	case !acct.Enabled:
		return nil, fmt.Errorf("slack account %d is disabled; enable it with 'watchtower slack enable %d'", accountID, accountID)
	case unavailable[accountID] != nil:
		return nil, unavailable.of(accountID)
	case acct.Error != "":
		return nil, fmt.Errorf("slack account %d cannot sync (status %s: %s)", accountID, acct.Status, acct.Error)
	}
	return nil, fmt.Errorf("slack account %d cannot sync (status %s); see 'watchtower slack accounts'", accountID, acct.Status)
}

// runOrchestratorsWithProgress runs each orchestrator in turn through run,
// rendering a live progress display to out while it syncs (a ticker repaints
// the display every 500ms; a panic inside run is recovered and reported as
// that orchestrator's error rather than crashing the process). One account's
// failure is recorded but does not block the remaining accounts — the
// fan-out pattern used throughout this file — so the returned snapshots
// always cover every orchestrator passed in, and the returned error is only
// the first one encountered.
func runOrchestratorsWithProgress(ctx context.Context, orchestrators []*sync.Orchestrator, run func(context.Context, *sync.Orchestrator) error, out io.Writer, cfg *config.Config) ([]sync.Snapshot, error) {
	progressLines.Store(0)
	var snaps []sync.Snapshot
	var firstErr error
	for _, o := range orchestrators {
		done := make(chan error, 1)
		go func() {
			defer func() {
				if r := recover(); r != nil {
					done <- fmt.Errorf("sync panicked: %v\n%s", r, debug.Stack())
				}
			}()
			done <- run(ctx, o)
		}()

		ticker := time.NewTicker(500 * time.Millisecond)
	accountLoop:
		for {
			select {
			case syncErr := <-done:
				snap := o.Progress().Snapshot()
				snaps = append(snaps, snap)
				if syncFlagProgressJSON {
					printProgressJSON(out, snap, syncErr)
				} else {
					printProgress(out, o.Progress(), cfg.ActiveWorkspace)
				}
				if syncErr != nil && firstErr == nil {
					firstErr = syncErr
				}
				ticker.Stop()
				break accountLoop
			case <-ticker.C:
				snap := o.Progress().Snapshot()
				if syncFlagProgressJSON {
					printProgressJSON(out, snap, nil)
				} else {
					printProgress(out, o.Progress(), cfg.ActiveWorkspace)
				}
			}
		}
	}
	return snaps, firstErr
}

// migrateJiraFeatureKeys runs the one-time jira.features key repair and
// returns the config the daemon should run with: the reloaded one when the
// repair actually moved a value, otherwise cfg untouched. Log-only on
// failure — an unrepaired file reads exactly as it did before, which is the
// pre-repair status quo rather than a fail-open, and the next start retries.
//
// Daemon start is the ONLY caller that reaches an install which never opens
// `jira features`, i.e. every Desktop-only owner, so the call site in
// runSyncDaemon is load-bearing and pinned by
// TestRunSyncDaemon_CallsTheJiraFeatureKeyMigration.
func migrateJiraFeatureKeys(cfg *config.Config, logger *log.Logger) *config.Config {
	repaired, err := config.MigrateJiraFeatureKeys(flagConfig)
	if err != nil {
		logger.Printf("jira feature-key migration error: %v (continuing with current config)", err)
		return cfg
	}
	if !repaired {
		return cfg
	}
	freshCfg, err := config.Load(flagConfig)
	if err != nil {
		logger.Printf("failed to reload config after jira feature-key migration: %v (continuing with current config)", err)
		return cfg
	}
	logger.Printf("jira feature-key migration applied; config reloaded")
	return freshCfg
}

// migrateAgentPathsFn is config.MigrateAgentPaths; a test swaps it to
// make the migration fail.
var migrateAgentPathsFn = config.MigrateAgentPaths

// migrateAgentPathsAtStart copies claude_path/codex_path into
// agents.<id>.path once per daemon start, now that the Desktop writes the
// new key. The legacy keys stay (P3). A failure is logged and the start goes
// on: Load already folds the legacy keys in memory, so every reader sees the
// same path, and the next start retries. The config is not reloaded: the
// copy changes no value Load returns.
func migrateAgentPathsAtStart(configPath string, logger *log.Logger) {
	if _, err := migrateAgentPathsFn(configPath); err != nil {
		logger.Printf("agent path migration failed: %v (continuing; the legacy keys are still read)", err)
	}
}

// runSyncDaemon builds a daemon.Daemon around the already-wired Slack
// orchestrators, attaches every pipeline stage (unconditionally — each
// pipeline's own daemon phase gates its execution on that feature's own
// config flag, see internal/daemon/daemon.go) plus one syncer per connected
// Jira/Google/IMAP/CalDAV account (seeding each source's legacy
// single-account config into its accounts table first, so an existing install
// keeps syncing without a re-login), and runs it until ctx is cancelled. A
// source that fails to seed or wire records its own error and is skipped —
// the fan-out pattern shared by wireJiraSyncers/wireGoogleSyncers/
// wireImapSyncers/wireCalDAVSyncers — so one broken account never blocks the
// rest of the daemon from starting.
func runSyncDaemon(ctx context.Context, cfg *config.Config, database *db.DB, logger *log.Logger, orchestrators []*sync.Orchestrator) error {
	// The workspace database was opened for, before any config reload
	// below: the AOH runner binds to it (useWorkspaceLink).
	dbWorkspace := cfg.ActiveWorkspace
	// Every daemon start removes the owner's stopped marker first, so it
	// never outlives a running daemon (unified chat spec §7).
	if err := daemon.RemoveStoppedMarker(cfg.WorkspaceDir()); err != nil {
		logger.Printf("chat: the stopped marker was not removed (%s)", chatStartClass(err))
	}
	// A CLI-only install has no Desktop launch to run db migrate (BACKUP-01).
	applyBackupExclusion()
	// O13 (a): on a Mac the daemon never encrypts; a CLI-only install learns
	// here that it is due. On Linux openDaemonDatabase has done it already.
	logEncryptionDue(logger, filepath.Dir(cfg.DBPath()), keyStore())
	// Name the stored API keys (`aoh llm set-key`) the provider children
	// get, and the refused key files, by class only.
	checkAOHLLMKeys(logger)
	// The daemon's one connection holds the page cache every cycle reads
	// through; other long-lived processes let theirs close when idle.
	database.KeepConnectionWarm()
	// That cache is sized to the file (64–512 MiB) on an encrypted database,
	// whose reads the OS cache would decrypt again every cycle (spec §5.5).
	database.SetCacheBudget(db.CacheDaemon)
	// The daemon writes its own LLM calls straight to llm_calls; every other
	// process spools them for phaseLLMLedger to import.
	llmusage.SetSink(db.LLMCallSink{DB: database})
	// Perform the one-time feature-gate migration (and its first-contact
	// marker stamp) for digest.enabled=false installs. On a real migration,
	// reload the config so this daemon process uses the migrated values.
	legacyDigestOff, err := config.MigrateFeatureGates(flagConfig)
	switch {
	case err != nil && legacyDigestOff:
		// The mapping could not be persisted on an install that still needs
		// it. Honoring the raw config here would turn nine AI features ON
		// for an owner who believes everything is off — and spend tokens
		// proving it. Fail closed for this process; the next start retries
		// the on-disk write.
		logger.Printf("feature-gate migration failed: %v — running FAIL-CLOSED with all AI features off this session; fix the config file and restart", err)
		config.ApplyLegacyDigestOff(cfg)
	case err != nil:
		logger.Printf("feature-gate migration error: %v (continuing with current config)", err)
	case legacyDigestOff:
		freshCfg, err := config.Load(flagConfig)
		if err != nil {
			logger.Printf("failed to reload config after feature-gate migration: %v (applying it in memory instead)", err)
			config.ApplyLegacyDigestOff(cfg)
		} else {
			cfg = freshCfg
			logger.Printf("feature-gate migration applied; config reloaded")
		}
	}

	cfg = migrateJiraFeatureKeys(cfg, logger)
	migrateAgentPathsAtStart(flagConfig, logger)
	// Board #671: automations have no switch any more; an install that had
	// them off gets its recipes paused once, before they are wired.
	automationsOK := runAutomationsUpgradeStep(legacyDigestOff, logger)
	// Board #558: carry the pre-upgrade workflow.md checks into the owner's
	// settings, once per workbench; the app restarts the daemon on an update,
	// so sessions kept by the session host pick the values up.
	carryOverWorkflowChecks(database, logger.Writer())
	// Board #849: agent analytics live in agentlog.db; their rows move out
	// of watchtower.db once, before the daemon can scan.
	al := openAgentLog(ctx, cfg, database, logger)
	// Board #1517 (ask #1152): coach baselines taken on every agent's rows
	// are re-taken once on their destination's agent, before the judge runs;
	// board #3605: then signal rates once on the agents that store the event.
	remeasureCoachBaselines(cfg, database, al, logger)

	d := daemon.New(cfg)
	// Before wireAutomations, which reads the gate (AutomationsWriter).
	aohStarter := useWorkspaceLink(ctx, d, database, cfg, dbWorkspace, logger)
	// The daemon's workspace is this run's only: a later command in the
	// same process (tests) resolves its own.
	defer func() { aohDaemonWorkspace = "" }()
	d.SetOrchestrators(orchestrators)
	d.SetSlackTokenFreshener(func(ctx context.Context, accountID int64) (string, error) {
		tok, err := loadSlackToken(ctx, cfg, database, accountID)
		if err != nil || tok == nil {
			return "", err
		}
		return tok.AccessToken, nil
	})
	d.SetLogger(logger)
	d.SetDB(database)
	// #880: no scheduled cycle starts in a Power Nap dark wake.
	d.SetFullWakeProbe(powerstate.Probe)
	// The owner's pause (sync.paused, sync.pause/sync.resume) and --no-sync
	// both hold sync; tower.hello reports them apart.
	ws, noSync := cfg.WorkspaceDir(), syncFlagNoSync
	d.SetSyncPaused(func() bool { return noSync || tower.IsPaused(ws) })
	if noSync {
		logger.Println("--no-sync: no sync cycle, scheduled automation or plan-usage poll runs")
	}
	if al != nil {
		defer al.Close()
		d.SetAgentLogDB(al, agentlogdb.PathFor(cfg.DBPath()))
	}
	d.SetPIDPath(pidFilePath(cfg))
	// Agent messages (spec 2026-11-18 §6.6): this daemon, the sync lock's
	// single instance, is their one deliverer. The port dials the session
	// host only once its list shows the receiving session running, or to
	// wake a stopped receiver (Resume, spec 2026-12-13 §4.4), which starts
	// a host as the Desktop's open does.
	messagePort := sessionstart.NewPort(sessionStartDeps(cfg, database), nil)
	defer func() { _ = messagePort.Close() }()
	// A wake rechecks the workbench and launches under the merge's
	// folder-membership lock (lockFolders), so a workbench mid-merge waits.
	folderLock := workbenchfolders.LockPath(cfg.WorkspaceDir())
	d.SetMessageDeliverer(&delivery.Deliverer{DB: database, Port: messagePort, Log: logger.Printf,
		Maintain:   agentBusUpkeep(database, liveSessions(messagePort), logger.Printf),
		FolderLock: func() (func(), bool, error) { return fsutil.TryLockFile(folderLock) }})
	// Ended sessions' worktrees, branches and build output (#2131): the
	// same port lists the host's live runs.
	d.SetSessionCleanup(sessionCleanupPass(cfg, database, messagePort, logger))
	// The sweep's relaunch is background work: the reviewer carries its
	// origin (D20 of #1886).
	d.SetSpecReviewLaunch(func(ctx context.Context, askID int64) error {
		exe, err := specReviewExe()
		if err != nil {
			return fmt.Errorf("locating the watchtower binary: %w", err)
		}
		return LaunchSpecReview(exe, askID, filepath.Join(cfg.WorkspaceDir(), "logs"), aiconsent.ChildEnv(ctx))
	})
	// While anything is handed to Watchman the daemon keeps the Mac awake
	// under its own reason (daemon.WatchmanAwakeReason).
	d.SetWatchmanAwake(hubplatform.NewAwake().Hold)
	// Every armed session's worktree keeps Watchman's git hooks (spec §5 item 1).
	d.SetWatchmanHooks(func(ctx context.Context, worktree string) error {
		return watchmanact.EnsureHooks(ctx, worktree, cfg.WorkspaceDir())
	})
	// The twin worker: its own Answerer and session port, beside the hub's.
	closeTwinPort := wireWatchmanTwin(d, cfg, database)
	defer closeTwinPort()
	// The weekly backtest is background work: the child carries its origin
	// (BGAI-01), as the spec review sweep's does.
	d.SetWatchmanBacktestLaunch(func(ctx context.Context, workbenchID int64) error {
		exe, err := watchmanBacktestExe()
		if err != nil {
			return fmt.Errorf("locating the watchtower binary: %w", err)
		}
		return LaunchWatchmanBacktest(exe, workbenchID, cfg.ActiveWorkspace, flagConfig,
			filepath.Join(cfg.WorkspaceDir(), "logs"), aiconsent.ChildEnv(ctx))
	})
	// Every pipeline is constructed unconditionally now (Task 3 demoted
	// digest.enabled from a master switch to a per-phase gate) — each is a
	// cheap struct, and the daemon's own phase methods gate execution on
	// their own feature's config flag (internal/daemon/daemon.go), not on
	// whether it was wired here.
	gen := newDaemonRouting(cfg)
	defer gen.pool.Close()
	aohStarter.useRouting(gen) // the AOH status block's provider follows a routing reload
	d.SetAIWorkerPool(gen.pool)
	d.SetRoutingJob(gen.bindSync)
	d.SetRoutingWatch(func(watchCtx context.Context) { gen.watch(watchCtx, flagConfig, logger) })
	pipe, tracksPipe := wireDaemonPipelines(d, cfg, database, gen, orchestrators, logger)
	// One shared detector across both pipelines, so the known-project-key set
	// is loaded once rather than once per pipeline.
	if det := newIssueKeyDetector(cfg, database, logger); det != nil {
		pipe.SetJiraKeyDetector(det)
		tracksPipe.SetJiraKeyDetector(det)
	}
	// Seed jira_accounts from a pre-multi-account legacy token file
	// before wiring, so a single-account install keeps syncing without
	// a re-login.
	var jiraImport, googleImport legacyImport
	if jiraImport.accountID, jiraImport.err = ensureLegacyJiraAccount(cfg, database, logger); jiraImport.err != nil {
		logger.Printf("jira: failed to seed legacy account: %v", jiraImport.err)
	}
	// Wire one Jira syncer per connected, enabled jira_accounts row.
	wireJiraSyncers(ctx, d, cfg, database, jiraImport, logger)
	wireLinearSyncers(d, cfg, database, logger)
	// Seed google_accounts from a pre-multi-account legacy token file
	// before wiring, so a single-account install keeps syncing without
	// a re-login.
	if googleImport.accountID, googleImport.err = ensureLegacyGoogleAccount(ctx, cfg, database, logger); googleImport.err != nil {
		logger.Printf("google: failed to seed legacy account: %v", googleImport.err)
	}
	// The own-project accounts the policy keeps unwired stay stopped (leases
	// held) until the next start wires them (POLICY-03).
	var unwiredGoogle map[int64]bool
	if googleAccounts, err := database.ListGoogleAccounts(); err == nil {
		unwiredGoogle = googleAccountsStopped(policy.Current(), cfg.WorkspaceDir(), googleAccounts)
	}
	// Wire one calendar/gmail syncer per connected google_accounts row.
	calSyncers, gmSyncers := wireGoogleSyncers(ctx, cfg, database, googleImport, logger)
	d.SetCalendarSyncers(calSyncers)
	d.SetGmailSyncers(gmSyncers)
	// A tightened AllowOwnGoogleProject stops a wired own-project account
	// at its next cycle and holds its purge leases (POLICY-03).
	d.SetAccountSyncAllowed(googleAccountSyncAllowed(cfg.WorkspaceDir(), database, unwiredGoogle))
	// Wire one IMAP/Outlook syncer per connected email_accounts row.
	d.SetImapSyncers(wireImapSyncers(cfg, database, logger))
	// Wire one CalDAV/ICS syncer per connected calendar_accounts row.
	d.SetCalDAVSyncers(wireCalDAVSyncers(cfg, database, logger))
	// Name the accounts connected before labels were automatic. Log-only: an
	// unnamed account still syncs and shows under its fallback name.
	if err := database.FillEmptyAccountLabels(); err != nil {
		logger.Printf("accounts: failed to fill empty labels: %v", err)
	}
	// Each time this process begins to hold the writer lease (an unlinked
	// daemon: now), before any gated work, the built-ins' included: the
	// one-time clearing of the old Inbox if it still waits, then every open
	// item is matched against the owner's rules again.
	d.SetOnLeaseHeld(d.FreshStart)
	d.RunLeaseHeldStep(ctx)
	// Built-ins (the Morning brief at the briefing slot): wired whatever the
	// owner-recipe upgrade step did — a failed step never stops the brief.
	wireBuiltins(d, cfg, database, gen, logger)
	// Automations: scheduler + executor goroutines, woken by SIGUSR2 — not
	// this run when the upgrade step failed (fail closed).
	if automationsOK {
		wireAutomations(d, cfg, database, gen, logger)
	}
	// Subscription limits: one independent reader per source (no AI).
	wirePlanUsage(d, database, cfg, logger)
	wireLocalOutage(d, database, logger)
	// Refresh the shipped assistant skills in the workspace. Log-only: a skills
	// directory we cannot write is not a reason to refuse to run the daemon.
	deployShippedSkills(cfg, logger)
	// The tower, one for the socket and the hub: what the hub's approvals
	// run in the background is waited for (at most towerBackgroundBudget)
	// after the hub and the socket stopped, before the database closes.
	// The tower's reads run on a read-only handle of their own, closed
	// last (after the socket, the hub and the background runs stopped).
	reads, closeReads := openTowerReads(ctx, database, logger)
	defer closeReads()
	bg := &towerBackground{}
	defer bg.wait()
	act := towerActDeps(cfg, database, d.WakeAutomations, bg.run, d.AutomationsWriter())
	// The phone side of the notification settings: the hub sets both while
	// it runs (the linked phones, the MobileSync scope); until then they
	// read 0 and false.
	phones := notifyPhones{Counter: &notify.PhoneCounter{}, Scope: &notify.PhoneScope{}}
	// This Mac's load: one sample a minute while mac_load.enabled is on.
	macLoad := newMacLoad(cfg, logger)
	defer startMacLoad(ctx, macLoad)()
	tw := newDaemonTower(ws, database, reads, noSync, commands.Deps{
		DisabledFeatures:     towerDisabledFeatures(cfg, logger),
		Act:                  act,
		LinkedPhones:         phones.Counter.Count,
		PhoneLimitedToAgents: phones.Scope.LimitedToAgents,
		MacLoad:              macLoad,
	}, d.LeaseHolder(), d.TowerCall(), logger)
	// The chat engine before the Go hub, stopped after it (unified chat §7):
	// chat.sock is served whatever the hub does. The hub gets the tower too
	// (the phone Inbox). Stop order: the tower socket, the prune loop, the
	// hub, the engine, then the background runs and the reads above.
	return aohRestartExit(ctx, withChatAndHub(ctx, cfg, database, tw, phones, macLoad, d.LeaseHolder(), logger, func() error {
		// The tower request ledger: pruned at start and hourly, hub or no
		// hub; the loop has returned before the database closes.
		defer tower.StartPrune(ctx, database, time.Now)()
		// The tower socket, hub or no hub: stopped (its calls waited for)
		// before the database closes.
		defer serveTower(ctx, ws, tw, logger)()
		return d.Run(ctx)
	}))
}

// wireDaemonPipelines gives d every AI pipeline of its cycle, all on gen. The
// proof of LOCAL-01 runs its daemon cycles through it (daemonCycle), so a
// pipeline that is left out or gets another generator shows there. The issue
// key detector of the returned pipelines is the caller's to set
// (TestJiraKeyDetectorIsWiredIntoBothPipelines).
func wireDaemonPipelines(d *daemon.Daemon, cfg *config.Config, database *db.DB, gen *daemonRouting, orchestrators []*sync.Orchestrator, logger *log.Logger) (*digest.Pipeline, *tracks.Pipeline) {
	pipe, tracksPipe := newLinkedDigestPipeline(cfg, database, gen, logger)
	d.SetDigestPipeline(pipe)
	d.SetTracksPipeline(tracksPipe)
	peoplePipe := guide.New(database, cfg, gen, logger)
	peoplePipe.SetPromptStore(prompts.New(database, nil))
	d.SetPeoplePipeline(peoplePipe)
	briefingPipe := briefing.New(database, cfg, gen, logger)
	briefingPipe.SetPromptStore(prompts.New(database, nil))
	d.SetBriefingPipeline(briefingPipe)
	inboxPipe := inbox.New(database, cfg, gen, logger)
	inboxPipe.SetPromptStore(prompts.New(database, nil))
	d.SetInboxPipeline(inboxPipe)
	wireIdeasPipeline(d, database, cfg, gen, logger)
	wireReactionCommandsPipeline(d, database, cfg, gen, logger)
	wireMemoryPipelineWithGenerator(d, database, cfg, gen, logger)
	nextStepPipe := targets.New(database, &cfg.Targets, gen, nil, cfg.Digest.Language, logger)
	nextStepPipe.SetPromptStore(prompts.New(database, nil))
	d.SetNextStepPipeline(nextStepPipe)
	customTracksPipe := customtracks.New(database, gen, cfg.Digest.Language, logger)
	d.SetCustomTracksPipeline(customTracksPipe)
	dayPlanPipe := dayplan.New(database, cfg, gen, logger)
	dayPlanPipe.SetPromptStore(prompts.New(database, nil))
	d.SetDayPlanPipeline(dayPlanPipe)
	mediaPipe := newMediaPipeline(cfg, database, gen, logger)
	wireSlackMedia(mediaPipe, orchestrators, newIssueKeyDetector(cfg, database, logger), logger)
	d.SetMediaPipeline(mediaPipe)
	meetingPipe := meeting.New(database, cfg, gen, logger)
	meetingPipe.SetPromptStore(prompts.New(database, nil))
	d.SetMeetingPipeline(meetingPipe)
	return pipe, tracksPipe
}

// notifyPhones are the late-bound phone facts the tower's notifications.get
// reports and the hub sets while it runs: one of each per daemon, shared by
// pointer.
type notifyPhones struct {
	Counter *notify.PhoneCounter
	Scope   *notify.PhoneScope
}

// The daemon's chat engine and Go hub starters (test seams).
var (
	startChatEngineFn = startChatEngine
	startGoHubFn      = startGoHub
)

// withChatAndHub starts the chat engine, then the Go hub with it, the
// tower tw, the phone facts it sets (phones) and the Mac load service, runs
// run, then stops the hub and after it the engine (unified chat spec §7).
// writer is the always-on hub's side-effect-free lease probe
// (Daemon.LeaseHolder; nil: no workspace link), asked inside the chat's
// knowledge-prefix write.
func withChatAndHub(ctx context.Context, cfg *config.Config, database *db.DB, tw *tower.Tower, phones notifyPhones, macLoad *macload.Service, writer func() bool, logger *log.Logger, run func() error) error {
	eng, stopChat := startChatEngineFn(ctx, cfg, writer, logger)
	defer stopChat()
	defer startGoHubFn(ctx, cfg, database, tw, phones, macLoad, eng, logger)()
	return run()
}

// chatEngineCloseBudget bounds the engine's detach at the daemon's stop
// (each running turn's last flush).
const chatEngineCloseBudget = 10 * time.Second

// startChatEngine starts the main chat's engine on its own database handles
// (chatengine.OpenHandles) and serves it on chat.sock for the signed app;
// the returned stop closes chat.sock, then detaches the engine from its
// sessions (they run on), then closes its handles. A
// database that cannot be opened leaves the chat off (nil engine: the hub
// then says runner_down); a socket another process serves leaves the engine
// to the hub alone.
func startChatEngine(ctx context.Context, cfg *config.Config, writer func() bool, logger *log.Logger) (*chatengine.Engine, func()) {
	// tmp is the Desktop's temp folder (also without TMPDIR, #3059): the app
	// computes chat.sock's fallback from it, and `chat shutdown` reaps the
	// session sockets there.
	ws, dbPath, tmp := cfg.WorkspaceDir(), cfg.DBPath(), platform.SocketTempDir()
	write, read, err := chatengine.OpenHandles(dbPath)
	if err != nil {
		logger.Printf("chat: off (%s)", chatStartClass(err))
		return nil, func() {}
	}
	exe, err := os.Executable()
	if err != nil {
		logger.Printf("chat: off (%s)", chatStartClass(err))
		_ = write.Close()
		_ = read.Close()
		return nil, func() {}
	}
	// Sessions run detached on their sockets (Workspace): a restart leaves
	// the turns running and the next engine reattaches (D23).
	eng := chatengine.New(chatengine.Config{Exe: exe, DBPath: dbPath, Dir: filepath.Join(ws, "chatengine"),
		Workspace: ws, TempDir: tmp, Flags: configScopeArgs(),
		DB: write, Read: read, FilesDir: filepath.Join(ws, chatstore.FilesDirName), SkillsDir: skills.Dir(ws),
		// The AI title after a chat's first complete answer, `watchtower chat
		// title`'s code; the automatic routing's preferred provider is the
		// config the Mac's automatic routing reads.
		// The title serves the owner's chat, so it is an owner call even in
		// this background process (Decision 3 of #1886).
		Title: func(ctx context.Context, conv int64) error {
			_, err := chat.GenerateTitle(aiconsent.WithOwnerStarted(ctx), write, cfg, daemonChatTitleGenerator(cfg), conv)
			return err
		},
		PreferredProvider: cfg.AI.ConfiguredProviderID(),
		Writer:            writer})
	if err := eng.Start(ctx); err != nil {
		logger.Printf("chat: the startup sweep failed (%s)", chatStartClass(err))
	}
	// The own folders of chats deleted while no delete could remove them
	// (a crash mid-delete, a run that outlived the delete's wait).
	if n, err := sweepChatWorkDirs(write); err != nil {
		logger.Printf("chat: the work folder sweep failed (%s)", chatStartClass(err))
	} else if n > 0 {
		logger.Printf("chat: removed %d work folder(s) of deleted chats", n)
	}
	// chat.sock lives until stop, not until ctx: the hub stops first.
	srvCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	// The folders of deleted sessions: the Go deletes remove their own, this
	// takes the Desktop's and what a crash left, now and every period, until
	// the stop (before write closes).
	swept := make(chan struct{})
	go func() {
		defer close(swept)
		sweepSessionDirs(srvCtx, write, ws, sessionstart.HostRuns(sessionStartDeps(cfg, write)), logger, sessionDirSweepEvery)
	}()
	served := make(chan struct{})
	if l, err := chatengine.Listen(chatengine.SocketPath(ws, tmp)); err != nil {
		logger.Printf("chat: chat.sock not served (%s)", chatStartClass(err))
		close(served)
	} else {
		go func() {
			defer close(served)
			if err := chatengine.NewServer(eng, chatengine.ServerOptions{}).Serve(srvCtx, l); err != nil {
				logger.Printf("chat: chat.sock stopped (%s)", chatStartClass(err))
			}
		}()
		logger.Printf("chat: serving chat.sock")
	}
	return eng, func() {
		cancel()
		<-served
		<-swept
		// Detach, never Close: the sessions and their turns run on; only
		// chat_shutdown (the owner's stops) ends them.
		closeCtx, done := context.WithTimeout(context.Background(), chatEngineCloseBudget)
		if err := eng.Detach(closeCtx); err != nil {
			logger.Printf("chat: detaching the engine failed (%s)", chatStartClass(err))
		}
		done()
		_ = write.Close()
		_ = read.Close()
	}
}

// sessionDirSweepEvery is how often the daemon removes the own folders of
// sessions deleted since (a Desktop delete, a delete whose host could not
// say, a crash mid-delete).
const sessionDirSweepEvery = 10 * time.Minute

// sweepSessionDirs runs sessionstart.SweepSessionDirs now and then every
// period until ctx ends. A failed sweep is logged by class and retried at
// the next period.
func sweepSessionDirs(ctx context.Context, d *db.DB, ws string, live sessionstart.LiveRows, logger *log.Logger, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if n, err := sessionstart.SweepSessionDirs(ctx, d, ws, live); err != nil {
			logger.Printf("sessions: the session folder sweep failed (%s)", chatStartClass(err))
		} else if n > 0 {
			logger.Printf("sessions: removed %d folder(s) of deleted sessions", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// chatStartClass is a chat start or stop failure's class for the log (no
// paths or text, FILES-01).
func chatStartClass(err error) string {
	switch {
	case errors.Is(err, platform.ErrSocketBusy):
		return "socket_busy"
	case errors.Is(err, os.ErrNotExist):
		return "no_database"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, os.ErrPermission):
		return "permission"
	}
	return "error"
}

// chatRoutingCatalog reads the phone's routing pill catalog over the current
// AI config (re-read, so a Settings change shows on the next chat_list; the
// daemon's cfg when the file cannot be read) and the installation's provider
// health, as `ai routing-status` does.
func chatRoutingCatalog(cfg *config.Config) func(context.Context) *chatengine.RoutingCatalog {
	return func(ctx context.Context) *chatengine.RoutingCatalog {
		cur := cfg
		if c, err := config.Load(flagConfig); err == nil {
			if flagWorkspace != "" {
				c.ActiveWorkspace = flagWorkspace
			}
			cur = c
		}
		health, _ := providerhealth.Installation() // nil: the status read fails, the catalog says so
		return chatengine.ReadRoutingCatalog(ctx, cur, &providerrouting.Router{Health: health})
	}
}

// currentDefaultAgent reads workbench.default_agent afresh on every call (the
// daemon's cfg when the file is missing or empty, which config.Load would
// answer with the built-in default, or cannot be read): a refused agent's card
// tells the owner to set another one, which must not wait for a daemon restart.
func currentDefaultAgent(cfg *config.Config) func() agentkind.Kind {
	return func() agentkind.Kind {
		cur := cfg
		if text, err := os.ReadFile(flagConfig); err == nil && len(bytes.TrimSpace(text)) > 0 {
			if c, err := config.Load(flagConfig); err == nil {
				cur = c
			}
		}
		return agentkind.Kind(cur.Workbench.DefaultAgent)
	}
}

// watchmanHeldKey is the twin's held answer lines' key (its own ledger file
// in the workspace; the hub's stays under askanswer.HeldMetaKey in its store).
const watchmanHeldKey = "watchman_held_asks"

// wireWatchmanTwin gives the daemon the twin worker (spec
// 2026-11-16-watchman-design §§3, 4): an Answerer of its own over a session
// port of its own — the hub, on or off, keeps its own — whose held lines
// live in the workspace, and the session start of a handover the twin
// continues (no arming: a new session is armed only through its target's).
// It returns the func that closes the port.
func wireWatchmanTwin(d *daemon.Daemon, cfg *config.Config, database *db.DB) (closePort func()) {
	startDeps := sessionStartDeps(cfg, database)
	startDeps.DefaultAgent = currentDefaultAgent(cfg)
	port := sessionstart.NewPort(startDeps, nil)
	answerer := watchmanAnswerer(database, port, cfg.WorkspaceDir())
	start, stop, startIn := watchmanStarts(port)
	closing := closeToolDeps(cfg, database, func() *sessionstart.Port { return port }, log.Default())
	d.SetWatchmanClose(func(ctx context.Context, r watchmanact.CloseRequest) error {
		return orchestrator.CloseUnattended(ctx, database, closing, r) //nolint:wrapcheck // a CloseRefusal says what holds it
	})
	// CheckWatchmanStart and the starts must come from the same port: were the
	// check to pass an agent the start refuses, a refused fix would restart its
	// deadline on every pass.
	d.SetWatchmanTwin(answerer, port.Live, start, stop, startIn, port.CheckWatchmanStart, watchmanSessionFeed(database),
		sessionActivity(database, log.Writer()), ownerLinesReader(database, port.Runs))
	d.SetWatchmanJudge(watchmanJudgeDeps(cfg, database))
	d.SetWatchmanCheckin(watchmanCheckinDeps(cfg, database))
	return func() { _ = port.Close() }
}

// watchmanAnswerer is the twin's Answerer over its own held-line ledger in
// dir. A held answer or round line's final outcome reaches the journal
// (OnHeldDone); the journal's held and unwritten deliveries a stop left are
// settled right after the ledger is read, before the twin's first pass. A
// failed write is logged, and the next start settles again.
func watchmanAnswerer(database *db.DB, sessions askanswer.Sessions, dir string) *askanswer.Answerer {
	answerer := askanswer.New(askanswer.Deps{
		DB: database, Sessions: sessions,
		Held: watchmanact.FileHeldStore{Dir: dir}, HeldKey: watchmanHeldKey,
		OnHeldDone: func(h askanswer.HeldDone) {
			if err := database.NoteWatchmanHeldDelivery(h.AskID, h.RoundID, h.Delivery); err != nil {
				log.Printf("watchman twin: noting a held line's delivery: %v", err)
			}
		},
	})
	if err := database.SettleWatchmanDeliveries(answerer.HeldAsks()); err != nil {
		log.Printf("watchman twin: settling the journal's deliveries: %v", err)
	}
	return answerer
}

// watchmanJudgeDeps is the goal judge's half the daemon cannot build itself:
// the sessions' transcripts and the workspace's arming effects.
func watchmanJudgeDeps(cfg *config.Config, database *db.DB) watchmanact.JudgeDeps {
	return watchmanact.JudgeDeps{
		LockPath:   filepath.Join(cfg.WorkspaceDir(), "watchman-judge.lock"),
		Fetch:      watchmanact.UnattendedFetch,
		TestOutput: watchmanTestOutput(database),
		Feed:       watchmanSessionFeed(database),
		ArmedRoots: func(ctx context.Context) (map[string]bool, error) { return watchmanact.ArmedRoots(ctx, database) },
		Sync: func(ctx context.Context, before map[string]bool) watchmangoal.SyncResult {
			return watchmanact.SyncArming(ctx, cfg.WorkspaceDir(), database, before, nil)
		},
	}
}

// watchmanPort is the session port's two calls the twin's starts use.
type watchmanPort interface {
	Start(context.Context, handlers.StartRequest) (handlers.StartResult, error)
	StopLaunch(context.Context, int64, uint64) error
}

// watchmanStarts is the twin's three session closures over port, whose
// starts are Watchman's (sessionstart.WithWatchmanStart), none of whose briefs the
// owner wrote: start (a
// session for a target with a brief), stop (one launch of a session; a run
// that changed maps to watchmanact.ErrRunChanged) and startIn (a start at a
// place: directory, agent, workbench folder and parent session; a parent that
// moved maps to watchmanact.ErrTargetMoved, a row another client launched
// first to watchmanact.ErrAlreadyRuns beside its id).
func watchmanStarts(port watchmanPort) (start func(context.Context, int64, int64, string) (int64, error),
	stop func(context.Context, int64, uint64) error,
	startIn func(context.Context, watchmanact.StartPlace) (int64, error)) {
	start = func(ctx context.Context, workbenchID, targetID int64, brief string) (int64, error) {
		res, err := port.Start(sessionstart.WithWatchmanStart(ctx), handlers.StartRequest{Workbench: workbenchID, Target: &targetID, Brief: brief, BriefByOthers: true})
		return res.SessionID, err
	}
	stop = func(ctx context.Context, sessionID int64, launch uint64) error {
		err := port.StopLaunch(ctx, sessionID, launch)
		if errors.Is(err, sessionstart.ErrRunChanged) {
			return watchmanact.ErrRunChanged
		}
		return err
	}
	startIn = func(ctx context.Context, p watchmanact.StartPlace) (int64, error) {
		ctx = sessionstart.WithWatchmanStart(ctx)
		if p.HandOver != nil {
			ctx = sessionstart.WithHandOver(ctx, p.HandOver)
		}
		if p.BriefTail != nil {
			ctx = sessionstart.WithBriefTail(ctx, p.BriefTail)
		}
		if p.BeforeLaunch != nil {
			ctx = sessionstart.WithLaunchCheck(ctx, p.BeforeLaunch)
		}
		res, err := port.Start(ctx, handlers.StartRequest{Workbench: p.WorkbenchID, Target: &p.TargetID, Brief: p.Brief, BriefByOthers: true, Dir: p.Dir, Agent: p.Agent, FolderID: p.FolderID,
			ParentSessionID: p.ParentSessionID, TargetInherited: p.TargetInherited, Restart: p.Restart})
		if errors.Is(err, sessionstart.ErrInheritedTargetMoved) {
			return 0, watchmanact.ErrTargetMoved
		}
		if errors.Is(err, sessionstart.ErrAlreadyLaunched) {
			return res.SessionID, watchmanact.ErrAlreadyRuns
		}
		return res.SessionID, err
	}
	return start, stop, startIn
}

// openTowerReads opens the tower's read handle (tower.OpenReads). A handle
// that cannot be opened is logged and the daemon runs without it: reads then
// fall back to the daemon's own pool (Options.ReadDB nil), as before the
// handle existed — slower under load, never refused. The returned func
// closes it.
func openTowerReads(ctx context.Context, database *db.DB, logger *log.Logger) (*db.DB, func()) {
	reads, err := tower.OpenReads(ctx, database)
	if err != nil {
		logger.Printf("tower: reads share the daemon's pool: %v", err)
		return nil, func() {}
	}
	return reads, func() { _ = reads.Close() }
}

// newDaemonTower is the daemon's tower: every registered command, the change
// watch and the pause, the Desktop's signature check for the owner's
// gestures over the socket and the owner's sentences for faults. The socket
// and the hub call the same tower. Writes and the request ledger use
// database — the daemon's one-connection pool, shared with the sync cycle,
// automations, the plan poll and the hub; Spec.Read commands (inbox.feed for
// the Mac and the hub's phone feed, tower.hello, tower.ping) use reads when
// it is non-nil, so they never queue behind that pool.
// holder is the writer-lease probe the phone's replicated writes ask
// (AOH spec P1, daemon.LeaseHolder); nil without a hub dir.
// call is the hand-back's settle window (daemon.TowerCall; nil without one).
func newDaemonTower(ws string, database, reads *db.DB, noSync bool, deps commands.Deps, holder func() bool,
	call func() func(), logger *log.Logger) *tower.Tower {
	var reg tower.Registry
	commands.RegisterAll(&reg, deps)
	return tower.New(database, tower.Options{
		ReadDB:    reads,
		Holder:    holder,
		Call:      call,
		Registry:  &reg,
		Build:     Version,
		Workspace: ws,
		NoSync:    noSync,
		Changes:   tower.NewChanges(database, tower.PollInterval),
		// AGENT-07 over the socket: an owner gesture is the signed
		// Desktop's only, checked as owner-confirm.sock's peer is.
		VerifyDesktop: ownerconfirm.VerifyDesktopPeer,
		// A fault's own text goes to the log; the owner reads a sentence.
		Sentence: func(command string, err error) string {
			logger.Printf("tower: %s: %v", command, err)
			return inboxfeed.FaultSentence(command, err)
		},
	})
}

// serveTower serves t on the workspace's socket (tower.ServeWorkspace); a
// socket that cannot be served is logged and the daemon runs without it.
// The returned func stops it.
func serveTower(ctx context.Context, ws string, t *tower.Tower, logger *log.Logger) (stop func()) {
	stop, err := tower.ServeWorkspace(ctx, ws, t)
	if err != nil {
		logger.Printf("tower: socket not served: %v", err)
		return func() {}
	}
	return stop
}

// towerActDeps are inbox.act's dependencies in the daemon: the tools
// registry `watchtower actions` uses; Run Now as `automations run` queues it
// (a slot run asks for a sync now, as the CLI does; any other wakes the
// executor), the in-process executor wake, and `tracks start` for an
// approved create_track; background runs the tool a phone approval applies
// after the hub answered; writer is the daemon's writer-lease probe (nil
// unlinked), which refuses a journalled reply run without the lease; on
// the always-on host a Mac-only recipe's Reply is refused (aohOnAlwaysOnHost).
func towerActDeps(cfg *config.Config, database *db.DB, wake func(), background func(fn func()), writer func() bool) inboxfeed.ActDeps {
	return inboxfeed.ActDeps{
		Registry: buildToolRegistry(cfg, database),
		RunNow: func(_ context.Context, automationID int64, input json.RawMessage) (int64, error) {
			a, err := database.GetAutomation(automationID)
			if errors.Is(err, db.ErrAutomationNotFound) {
				return 0, &inboxfeed.CannotRunError{Reason: "this automation no longer exists"}
			}
			if err != nil {
				return 0, err
			}
			// A refusal is a *inboxfeed.CannotRunError; inbox.act words a
			// phone's missing start form values itself (D12).
			q, err := queueRun(cfg, database, a, "", 0, input)
			if err != nil {
				return 0, err
			}
			if !q.slot {
				wake()
			} else if _, err := builtinRunSignal(cfg); err != nil {
				log.Printf("tower: Run Now of automation %d: asking for a sync: %v", automationID, err)
			}
			return q.runID, nil
		},
		Wake:       wake,
		Background: background,
		// An approved create_track is watched at once, as `tracks start`
		// (the Mac's startWatchingIfTrack) starts it.
		StartWatch: towerStartWatch(cfg, database),
		Writer:     writer,
		// On the always-on host a Reply on a workbench or slack:live
		// recipe's card is refused, as `automations reply` refuses it.
		OnAOH: aohOnAlwaysOnHost,
	}
}

// towerDisabledFeatures returns the feature ids config.yaml has off, read
// again at each call: the owner turns features on and off (`features
// enable|disable`, the Desktop's Feature Manager) while the daemon runs. A
// config that cannot be read now is logged and the daemon's start config
// answers instead.
func towerDisabledFeatures(start *config.Config, logger *log.Logger) func() []string {
	return func() []string {
		cfg, err := config.Load(flagConfig)
		if err != nil {
			logger.Printf("tower: reading the feature switches: %v (the start config is used)", err)
			cfg = start
		}
		return features.DisabledIDs(cfg)
	}
}

// daemonProvider is the configured AI provider id, read again at each call
// (the owner switches providers while the daemon runs); a config that cannot
// be read now is logged and the daemon's start config answers instead.
func daemonProvider(start *config.Config, logger *log.Logger) func() string {
	return func() string {
		cfg, err := config.Load(flagConfig)
		if err != nil {
			logger.Printf("hub: reading the AI provider: %v (the start config is used)", err)
			cfg = start
		}
		return cfg.AI.ConfiguredProviderID()
	}
}

// phoneWatchmanDeps is what a hand-over to Watchman from the phone runs on:
// the CLI's effects (`watchman arm`), with a failed wake in the daemon's log.
func phoneWatchmanDeps(cfg *config.Config, database *db.DB, logger *log.Logger) *handlers.WatchmanDeps {
	return &handlers.WatchmanDeps{
		Workspace: cfg.WorkspaceDir(),
		Nudge: func() {
			if _, err := signalSyncNow(cfg); err != nil {
				logger.Printf("hub: the arming change waits for the next cycle: %v", err)
			}
		},
		// The owner tapped Draft: not a background call.
		Draft: func(ctx context.Context, targetID, sessionID int64) (string, []string, error) {
			ctx, cancel := context.WithTimeout(aiconsent.WithOwnerStarted(ctx), watchmanDraftTimeout)
			defer cancel()
			src, err := draftSourceFor(ctx, database, targetID, sessionID)
			if err != nil {
				return "", nil, err
			}
			return watchmangoal.Draft(ctx, daemonTerminalTitleGenerator(cfg), prompts.New(database, nil), src)
		},
		// The owner tapped Start with Watchman: not a background call either.
		DraftFrom: func(ctx context.Context, src watchmangoal.DraftSource) (string, []string, error) {
			ctx, cancel := context.WithTimeout(aiconsent.WithOwnerStarted(ctx), watchmanDraftTimeout)
			defer cancel()
			return watchmangoal.Draft(ctx, daemonTerminalTitleGenerator(cfg), prompts.New(database, nil), src)
		},
		WakeLearner: func() {
			if err := wakeWatchman(cfg); err != nil {
				logger.Printf("hub: Watchman's learning waits for the next cycle: %v", err)
			}
		},
	}
}

// startGoHub starts the Go hub beside the daemon when hub.Resolve says so
// and logs whether it did; the returned func stops it and waits. Its cycle
// tick is the daemon's poll interval; tw is the daemon's tower (the phone
// Inbox), phones the late-bound phone facts tw's notifications.get reports
// (the hub sets them while it runs), macLoad this Mac's load, eng the
// daemon's chat engine (nil = chat off on the phone).
func startGoHub(ctx context.Context, cfg *config.Config, database *db.DB, tw *tower.Tower, phones notifyPhones, macLoad *macload.Service, eng *chatengine.Engine, logger *log.Logger) (stop func()) {
	o, err := hub.Resolve(cfg, database, hostProbe())
	if err != nil {
		logger.Printf("hub: off (%s)", hub.Refusal(err))
		return func() {}
	}
	// The phone Inbox reads and writes through the daemon's tower (the
	// socket's), as the hub.
	o.Tower = tw
	// The linked phones and the MobileSync scope notifications.get reports,
	// set while this hub runs.
	o.PhoneCounter, o.PhoneScope = phones.Counter, phones.Scope
	o.MacLoad = macLoad
	// The always-on hub's host runner borrows its relay (aoh_runner.go).
	o.AOHRelay = aohRelay
	// The session port's seams; the socket stays Resolve's (test mode: the
	// override only, never the Desktop's host; live: the default socket).
	sd := sessionStartDeps(cfg, database)
	sd.Socket = o.SessionStart.Socket
	sd.LegacySockets = o.SessionStart.LegacySockets
	o.SessionStart = sd
	// The AI chat from the phone: the daemon's chat engine (nil = chat off),
	// approvals through the same registry as `watchtower actions approve`.
	o.ChatTools = buildToolRegistry(cfg, database)
	o.ChatEngine = eng
	o.ChatRouting = chatRoutingCatalog(cfg)
	// A session the phone starts without a target is named after its brief
	// here: the Mac names only the runs its window holds (#2720).
	o.SessionTitle = daemonSessionTitle(cfg, database)
	// A session the phone closes is cleaned up here, as the Desktop's
	// auto cleanup does, before the hub deletes its row.
	o.SessionClose = daemonSessionClose(database, logger, closeCleanupLock(cfg.DBPath(), cleanupLockWait))
	// The Inbox Tune chat from the phone: each turn is this daemon's own
	// binary as a composed `ai query` child, in the daemon's workspace, on
	// its --config and the database the hub reads.
	if exe, err := os.Executable(); err == nil {
		o.Tune = &hub.TuneOptions{Exe: exe, Workspace: cfg.ActiveWorkspace, Config: flagConfig, Provider: daemonProvider(cfg, logger)}
	} else {
		logger.Printf("hub: no Inbox Tune on the phone (%s)", hub.Refusal(err))
	}
	o.Watchman = phoneWatchmanDeps(cfg, database, logger)
	o.Activity = sessionActivity(database, logger.Writer())
	o.AgentEnv = harness.Env{Config: cfg}
	o.PlanUsageEnabled = planUsageEnabled
	// The spend runs inside the publisher's cycle: three report reads over
	// the ledger (~0.1 s for 30k calls, measured), at most once per the
	// usage source's gap (5 min; sooner after a failed read), with the
	// context checked between periods.
	o.UsageSpend = hubUsageSpend(cfg)
	ctx, cancel := context.WithCancel(ctx)
	interval := cfg.Sync.PollInterval
	if interval < time.Minute {
		interval = config.DefaultPollInterval
	}
	tick := make(chan struct{}, 1)
	o.CycleTick = tick
	done := make(chan struct{})
	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				select {
				case tick <- struct{}{}:
				default:
				}
			}
		}
	}()
	go func() {
		defer close(done)
		if err := hub.Run(ctx, o); err != nil {
			logger.Printf("hub: off (%s)", hub.Refusal(err))
		}
	}()
	switch {
	case o.Desktop != nil:
		// The hub's Run keeps the never-two-hubs gate: say what it waits for.
		switch r := hub.AdoptionWait(o); r {
		case "":
			logger.Printf("hub: started (live, desktop)")
		case hub.ReasonSwiftBesideGo:
			logger.Printf("hub: held off (live, desktop, %s)", r)
		default:
			logger.Printf("hub: waiting for adoption (live, desktop, %s)", r)
		}
	case o.Mode == hub.ModeLive:
		logger.Printf("hub: started (live, %s)", o.Host)
	default:
		logger.Printf("hub: started (test workspace)")
	}
	return func() {
		cancel()
		<-done
	}
}

// openAgentLog opens the agentlog.db beside database's file and runs the
// one-time move of its rows out of watchtower.db (agentlogdb.MoveFromMain).
// A failed open returns nil: the analytics phase stays off for this run and
// everything else syncs. A failed move is logged and does not stop the
// daemon: the marker stays unset and the analytics phase retries the move
// every cycle, as do the next start and `agents enable`/`scan`.
func openAgentLog(ctx context.Context, cfg *config.Config, database *db.DB, logger *log.Logger) *agentlogdb.DB {
	path := agentlogdb.PathFor(cfg.DBPath())
	al, err := agentlogdb.Open(path)
	switch {
	case errors.Is(err, db.ErrOrphanTemp):
		// The encryption refuses both files over this one, and logs nothing.
		plaintext := ""
		if !database.Keyed() {
			plaintext = " and watchtower.db stays unencrypted"
		}
		logger.Printf("%s Until agentlog.db is back and the background sync is restarted, agent analytics are skipped%s.",
			orphanTempSentence(err), plaintext)
		return nil
	case err != nil:
		logger.Printf("agent analytics: %v; analytics are skipped until the next start", err)
		return nil
	}
	res, err := agentlogdb.MoveFromMain(ctx, database, al, agentlogdb.MoveLockPath(path))
	switch {
	case err != nil:
		logger.Printf("agent analytics: moving rows out of watchtower.db: %v; retried on the next start or agents enable/scan", err)
	case res != nil:
		logger.Print(res)
	}
	return al
}

// remeasureCoachBaselines runs coach.RemeasureMixedBaselines and
// coach.RemeasureMeasuredRates once per install each, under coach.lock so no
// `coach run` judges a row while its baseline changes. A failed agentlog.db
// open (al nil) or a busy lock skips it: every Judge (under the same lock)
// tries it again first, where the coach's own nil case would mark the first
// done. Counts only in the log.
func remeasureCoachBaselines(cfg *config.Config, database *db.DB, al *agentlogdb.DB, logger *log.Logger) {
	if al == nil {
		return
	}
	unlock, ok, err := fsutil.TryLockFile(coach.LockPath(cfg.WorkspaceDir()))
	if err != nil {
		logger.Printf("coach: re-measuring baselines per agent: taking coach.lock: %s; retried before the next judging",
			logredact.Body([]byte(err.Error())))
		return
	}
	if !ok {
		return
	}
	defer unlock()
	n, err := coach.RemeasureMixedBaselines(database, al)
	if err != nil {
		logger.Printf("coach: re-measuring baselines per agent: %v; retried before the next judging", err)
	}
	if n > 0 {
		logger.Printf("coach: %d baselines re-measured on their destination's agent", n)
	}
	if n, err = coach.RemeasureMeasuredRates(database, al); err != nil {
		logger.Printf("coach: re-measuring signal baselines: %v; retried before the next judging", err)
	}
	if n > 0 {
		logger.Printf("coach: %d signal baselines re-measured on the agents that store the event", n)
	}
}

// wireSlackSyncers builds one sync.Orchestrator per connected, enabled Slack
// account (slack_accounts row) that has a saved token, read
// through slackauth.LoadFresh (a rotated token is refreshed first). An account
// with a missing or unreadable token is skipped and logged rather than
// aborting the rest — the wireImapSyncers/wireGoogleSyncers fan-out pattern.
// Returns an empty slice when no account is connected (Slack simply doesn't
// sync; the other sources still run). The second result names the accounts whose
// sign-in cannot be read now (secretstore.ErrUnavailable): their rows stay.
func wireSlackSyncers(ctx context.Context, database *db.DB, cfg *config.Config, imported legacyImport, logger *log.Logger) ([]*sync.Orchestrator, unavailableSignIns) {
	accounts, err := database.ListEnabledSlackAccounts()
	if err != nil {
		logger.Printf("slack: failed to list accounts: %v", err)
		return nil, nil
	}
	// One detector shared by every account's orchestrator: its known-key cache
	// is workspace-wide (issue_slack_links is deliberately not account-scoped)
	// and its only mutable state is behind a mutex.
	keyDetector := newIssueKeyDetector(cfg, database, logger)
	var orchestrators []*sync.Orchestrator
	unavailable := unavailableSignIns{}
	for _, acct := range accounts {
		token, err := loadSlackToken(ctx, cfg, database, acct.ID)
		if errors.Is(err, slackauth.ErrReloginNeeded) {
			// LoadFresh marked the row for Re-login already.
			logger.Printf("slack: account %d: %v", acct.ID, err)
			continue
		}
		if err != nil {
			// A refresh that failed for now (offline at start) must not
			// unwire the account for the daemon's life: wire the stored
			// token; the Slack phase reads it fresh again every cycle.
			logger.Printf("slack: account %d: reading its token fresh: %v; using the stored one", acct.ID, err)
			token, err = watchtowerslack.NewTokenStore(cfg.WorkspaceDir(), acct.ID).Load()
		}
		if err != nil {
			logger.Printf("slack: account %d: failed to load token: %v", acct.ID, err)
			recordSlackWireError(database, logger, acct.ID, acct.Status, err)
			if errors.Is(err, secretstore.ErrUnavailable) {
				unavailable[acct.ID] = err
			}
			continue
		}
		if token == nil {
			if err := imported.unavailable(acct.ID); err != nil {
				logger.Printf("slack: account %d: not wired: %v", acct.ID, err)
				unavailable[acct.ID] = err
				continue
			}
			logger.Printf("slack: account %d: no token, skipping", acct.ID)
			recordSlackWireError(database, logger, acct.ID, acct.Status, fmt.Errorf("no token — re-login required"))
			continue
		}
		client := newSlackClientForToken(token.AccessToken)
		client.SetLogger(logger)
		orch := sync.NewOrchestrator(database, client, cfg, acct.ID)
		orch.SetLogger(logger)
		orch.SetTokenTeam(token.TeamID)
		orch.SetTokenScope(token.Scope)
		if keyDetector != nil {
			orch.SetJiraKeyDetector(keyDetector)
		}
		orchestrators = append(orchestrators, orch)
	}
	return orchestrators, unavailable
}

// recordSlackWireError records a per-account wiring failure (missing/unreadable
// token — before an Orchestrator ever exists to self-report via
// Orchestrator.recordAuthResult) so the Desktop UI shows the account needs
// re-login instead of staying silently "ok" forever. Only flips a currently-
// "ok" account to "error" — one already flagged error/revoked stays as-is,
// so this doesn't churn the status/updated_at on every daemon cycle (the
// wireGoogleSyncers precedent).
func recordSlackWireError(database *db.DB, logger *log.Logger, accountID int64, currentStatus string, err error) {
	if currentStatus != "ok" || errors.Is(err, secretstore.ErrUnavailable) {
		return
	}
	if dbErr := database.SetSlackAccountAuthState(accountID, "error", logredact.Full(err)); dbErr != nil {
		logger.Printf("slack: account %d: record auth state: %v", accountID, dbErr)
	}
}

// jiraCommentSyncEnabled reports whether wireJiraSyncers should turn on
// bounded Jira comment sync — gated on streams.enabled now that the stream
// digests (internal/ideas stage 1), not the ideas registry consolidator
// (stage 2), own the comment feed.
func jiraCommentSyncEnabled(cfg *config.Config) bool {
	return cfg.Streams.Enabled
}

// wireJiraSyncers wires the Atlassian consumers: one Jira syncer per
// connected, enabled jira_accounts row that has a saved token (only when
// cfg.Jira.Enabled, the phase's global on/off switch), and the external
// knowledge sync engine (when knowledge.connectors.enabled). Both consume the
// SAME *jira.Client per account (buildAtlassianClients): the client owns the
// single-flight token refresh, and Atlassian rotates refresh tokens, so two
// clients over one grant could each refresh and revoke the other. A broken
// account records its own auth-state error rather than aborting the wiring
// step for the others — the wireGoogleSyncers fan-out pattern. Zero accounts
// is a clean no-op.
func wireJiraSyncers(ctx context.Context, d *daemon.Daemon, cfg *config.Config, database *db.DB, imported legacyImport, logger *log.Logger) {
	if !cfg.Jira.Enabled && !cfg.Knowledge.Connectors.Enabled {
		return
	}
	accounts, clients := buildAtlassianClients(cfg, database, imported, logger)
	if cfg.Jira.Enabled {
		wireJiraAccountSyncers(ctx, d, cfg, database, accounts, clients, logger)
	}
	wireExternalSync(d, cfg, database, accounts, clients, logger)
	d.SetAtlassianPDR(atlassianPDRAccounts(accounts, clients))
}

// atlassianPDRAccounts lists the accounts that run Personal Data Reporting
// (#1887 §6): every account with a client, the shared app's included. An
// API-token account cannot call the report API (it belongs to apps): it
// looks its people up instead (atlassianpdr.LookupReporter, D23).
func atlassianPDRAccounts(accounts []db.JiraAccount, clients map[int64]*jira.Client) []daemon.PDRAccount {
	var out []daemon.PDRAccount
	for _, acct := range accounts {
		client := clients[acct.ID]
		if client == nil {
			continue
		}
		var r atlassianpdr.Reporter = atlassianpdr.ClientReporter{Client: client}
		if acct.AuthKind == jira.AuthKindAPIToken {
			r = atlassianpdr.LookupReporter{Users: client}
		}
		out = append(out, daemon.PDRAccount{ID: acct.ID, Reporter: r})
	}
	return out
}

// buildAtlassianClients builds one *jira.Client per enabled account with a
// saved token and a cloud_id, returning the enabled accounts alongside (in
// list order). An account missing either is flagged "error" — only when it
// is currently "ok", so an account already flagged error/revoked doesn't
// churn its status on every daemon start. An account whose old
// sign-in the store could not take (imported) keeps its row as it is.
func buildAtlassianClients(cfg *config.Config, database *db.DB, imported legacyImport, logger *log.Logger) ([]db.JiraAccount, map[int64]*jira.Client) {
	clients := map[int64]*jira.Client{}
	accounts, err := database.ListEnabledJiraAccounts()
	if err != nil {
		logger.Printf("jira: failed to list accounts: %v", err)
		return nil, clients
	}
	for _, acct := range accounts {
		if acct.AuthKind == jira.AuthKindAPIToken && apiTokenPolicyRefusal() != nil {
			// Stopped by the organization's policy (D24, POLICY-03): not
			// wired, its row and data left as they are.
			logger.Printf("jira: account %d: API tokens are not allowed by your organization's policy; not syncing", acct.ID)
			continue
		}
		store := jira.NewTokenStore(cfg.WorkspaceDir(), acct.ID)
		has, err := store.Exists()
		if err != nil {
			// The sign-in may be fine: the client reads it at every use.
			logger.Printf("jira: account %d: %v", acct.ID, err)
		} else if !has && imported.unavailable(acct.ID) != nil {
			logger.Printf("jira: account %d: not wired: %v", acct.ID, imported.err)
			continue
		}
		if acct.CloudID == "" || (err == nil && !has) {
			if acct.Status == "ok" {
				if err := database.SetJiraAccountAuthState(acct.ID, "error", "no token or site — re-login required"); err != nil {
					logger.Printf("jira: account %d: record auth state: %v", acct.ID, err)
				}
			}
			continue
		}
		var client *jira.Client
		if acct.AuthKind == jira.AuthKindAPIToken {
			if _, err := store.LoadAPIToken(); err != nil && !errors.Is(err, secretstore.ErrUnavailable) {
				// A damaged token can never sync: shown on the row, never
				// left green (the OAuth branch's rule).
				logger.Printf("jira: account %d: %v", acct.ID, err)
				if acct.Status == "ok" {
					if dbErr := database.SetJiraAccountAuthState(acct.ID, "error", err.Error()); dbErr != nil {
						logger.Printf("jira: account %d: record auth state: %v", acct.ID, dbErr)
					}
				}
				continue
			}
			client = jira.NewAPITokenClient(acct.CloudID, acct.SiteURL, store)
			// Any consumer's 401 marks the account (D22: error, never revoked).
			id := acct.ID
			client.SetOnAPITokenDead(func() {
				if err := database.SetJiraAccountAuthState(id, "error", jira.CodeAPITokenDead); err != nil {
					logger.Printf("jira: account %d: record auth state: %v", id, err)
				}
			})
		} else {
			jiraCfg, _, err := resolveJiraOAuthConfigForAccount(cfg.WorkspaceDir(), acct)
			if err != nil && !errors.Is(err, secretstore.ErrUnavailable) {
				logger.Printf("jira: account %d: %v", acct.ID, err)
				// No client on any layer, or the company's app is not the one
				// the grant was issued to: the token can never be refreshed —
				// Re-login needed (#1887 §5, P5), never revoked. Any other failure
				// (a damaged client file) is shown on the row as it is, so an
				// account that cannot sync never stays green.
				if acct.Status == "ok" {
					code := err.Error()
					if errors.Is(err, errNoOAuthClient) || errors.Is(err, errClientChanged) {
						code = jira.ClientRejectedCode(acct.CompanySlug)
					}
					if dbErr := database.SetJiraAccountAuthState(acct.ID, "error", code); dbErr != nil {
						logger.Printf("jira: account %d: record auth state: %v", acct.ID, dbErr)
					}
				}
				continue
			}
			client = jira.NewClient(acct.CloudID, jiraCfg, store)
			// Resolved again at each refresh: a re-login through the company's
			// new app while the daemon runs must not be refreshed through the
			// client the daemon started with (#1887).
			id := acct.ID
			client.SetOAuthSource(jiraAccountOAuthSource(cfg.WorkspaceDir(), func() (db.JiraAccount, error) { return database.GetJiraAccount(id) }))
		}
		client.SetLogger(subLogger(logger, "[jira] "))
		clients[acct.ID] = client
	}
	return accounts, clients
}

// wireJiraAccountSyncers builds one Jira syncer per account that has a
// client. It also lazily fills the Jira rung of the owner ladder: an account
// wired here that has never recorded its /myself identity gets one attempt
// per daemon start via maybeRecordJiraOwner, so an install that connected
// before that feature shipped catches up without a re-login.
func wireJiraAccountSyncers(ctx context.Context, d *daemon.Daemon, cfg *config.Config, database *db.DB, accounts []db.JiraAccount, clients map[int64]*jira.Client, logger *log.Logger) {
	var syncers []*jira.Syncer
	for _, acct := range accounts {
		client := clients[acct.ID]
		if client == nil {
			continue
		}
		maybeRecordJiraOwner(ctx, logger.Writer(), database, acct, client)
		syncer, err := newJiraAccountSyncer(cfg, database, acct, client, logger)
		if err != nil {
			logger.Printf("jira: account %d: %v", acct.ID, err)
			continue
		}
		syncers = append(syncers, syncer)
	}
	d.SetJiraSyncers(syncers)
}

// newJiraAccountSyncer builds one account's syncer over its shared client.
func newJiraAccountSyncer(cfg *config.Config, database *db.DB, acct db.JiraAccount, client *jira.Client, logger *log.Logger) (*jira.Syncer, error) {
	mapper := jira.NewUserMapper(client, database)
	mapper.SetLogger(subLogger(logger, "[jira-users] "))
	boards, err := database.GetJiraSelectedBoards(acct.ID)
	if err != nil {
		return nil, fmt.Errorf("failed to load selected boards: %w", err)
	}
	boardIDs := make([]int, len(boards))
	for i, b := range boards {
		boardIDs[i] = b.ID
	}
	syncer := jira.NewSyncer(client, database, mapper, boardIDs, acct.ID)
	syncer.SetLogger(subLogger(logger, "[jira-sync] "))
	// Bounded comment sync feeds the stream digests' Jira pre-digest
	// (internal/ideas stage 1); it stays off (0 = disabled) unless the
	// stream digests phase itself is on — decoupled from ideas.enabled
	// since the registry consolidator (stage 2) no longer owns the
	// comment feed.
	if jiraCommentSyncEnabled(cfg) {
		syncer.SetCommentSyncLimit(cfg.Ideas.MaxCommentIssuesPerSync)
	}
	// Status/assignee history for the chat's time-in-status questions;
	// paced per pass so a first backfill spreads over cycles.
	syncer.SetChangelogLimit(cfg.Jira.ChangelogIssuesPerSync)
	// Wire board analyzer for auto-refresh of changed configs. This
	// serves Boards, not digests, so it attaches whenever the account
	// itself is wired — no longer behind cfg.Digest.Enabled (Task 3).
	aiProvider := checkedAIClient(cfg, cfg.DBPath()) // long-lived: the policy is asked per call (#608)
	analyzer := jira.NewBoardAnalyzer(client, database, aiProvider, acct.ID)
	analyzer.SetLogger(subLogger(logger, "[jira-analyzer] "))
	analyzer.SetLanguage(cfg.Digest.Language)
	syncer.SetBoardAnalyzer(analyzer)
	syncer.SetAutoRefresh(true)
	return syncer, nil
}

// extSyncCycleBudget bounds one daemon cycle's external sync, so a first
// Confluence backfill spreads across cycles.
const extSyncCycleBudget = 90 * time.Second

// wireExternalSync builds the ONE external-sync engine the daemon keeps
// across cycles (its rotation state is in memory) and gives it a Confluence
// fetcher per account over that account's shared client. Wired even with no
// space selected yet, so a space picked while the daemon runs is synced on
// the next cycle.
func wireExternalSync(d *daemon.Daemon, cfg *config.Config, database *db.DB, accounts []db.JiraAccount, clients map[int64]*jira.Client, logger *log.Logger) {
	if !cfg.Knowledge.Connectors.Enabled {
		return
	}
	engine := extsync.New(database, extSyncOptions(cfg, subLogger(logger, "[ext-sync] "), extSyncCycleBudget))
	fetchers := map[int64]extsync.Fetcher{}
	for _, acct := range accounts {
		if client := clients[acct.ID]; client != nil {
			fetcher := newConfluenceFetcher(client, acct.SiteURL)
			if lg, ok := fetcher.(interface{ SetLogger(*log.Logger) }); ok {
				lg.SetLogger(subLogger(logger, "[confluence] "))
			}
			engine.SetFetcher(acct.ID, fetcher)
			fetchers[acct.ID] = fetcher
		}
	}
	d.SetExternalSync(engine)
	// Needs the media pass set first (SetMediaPipeline runs before
	// wireJiraSyncers in the daemon setup); a nil pass is logged.
	registerConfluenceMedia(d.MediaPipeline(), database, fetchers, logger)
}

// newLinkedDigestPipeline is the digest pipeline every sync path runs: the
// prompt store and the tracks pipeline linked between channel digests and
// rollups. Each caller wires the Jira key detector itself, so the wiring
// guard (TestJiraKeyDetectorIsWiredIntoBothPipelines) sees the direct calls.
func newLinkedDigestPipeline(cfg *config.Config, database *db.DB, gen digest.Generator, logger *log.Logger) (*digest.Pipeline, *tracks.Pipeline) {
	tracksPipe := tracks.New(database, cfg, gen, logger)
	tracksPipe.SetPromptStore(prompts.New(database, nil))
	pipe := digest.New(database, cfg, gen, logger)
	pipe.SetPromptStore(prompts.New(database, nil))
	pipe.TrackLinker = tracksPipe
	return pipe, tracksPipe
}

// newIssueKeyDetector is issuekey.NewKeyDetectorIfEnabled with the detector's
// logger moved onto the sync command's stream (its default is os.Stderr, which
// is daemon.log for a detached child). Returns a nil *issuekey.KeyDetector when
// no tracker is connected, so callers keep their nil check.
func newIssueKeyDetector(cfg *config.Config, database *db.DB, logger *log.Logger) *issuekey.KeyDetector {
	det := issuekey.NewKeyDetectorIfEnabled(cfg, database)
	if det != nil {
		det.SetLogger(subLogger(logger, "[issue-keys] "))
	}
	return det
}

// Constructors that reach a provider's token endpoint; tests swap them for
// stubs so the account wiring runs without the network.
var (
	newCalendarClient         = calendar.NewClient
	newGmailClient            = gmail.NewClient
	refreshOutlookAccessToken = imap.RefreshAccessToken
)

// prepareSignIns puts every sign-in of an older version into the store before
// anything is wired: the pre-multi-account Slack token from config.yaml, so a
// single-account install keeps syncing without a re-login (the migration
// seeds row #1, but only Go can move the token wireSlackSyncers requires),
// then the old files. What cannot move now stays readable and is tried at the
// next start.
func prepareSignIns(ctx context.Context, cfg *config.Config, database *db.DB, logger *log.Logger) (slack legacyImport) {
	if slack.accountID, slack.err = ensureLegacySlackAccount(ctx, cfg, database, logger); slack.err != nil {
		logger.Printf("slack: failed to seed legacy account: %v", slack.err)
	}
	secretstore.MoveAll(cfg.WorkspaceDir(), logger.Printf)
	// A17: rows connected before the client id was recorded get it once;
	// a failure is retried at the next start.
	if _, err := slackmode.BackfillClientIDs(database); err != nil {
		logger.Printf("slack: %v", err)
	}
	return slack
}

// wireGoogleSyncers builds one calendar.Syncer and/or gmail.Syncer per
// connected google_accounts row that has a token, using each
// account's own OAuth client credentials when it brought one. A broken
// account records its own auth-state error (e.g. revoked grants) rather than
// aborting the wiring step for the others — the calendar/gmail analog of
// wireImapSyncers/wireCalDAVSyncers. The global cfg.Calendar.Enabled /
// cfg.Gmail.Enabled toggles gate the corresponding syncer kind across every
// account, matching every other daemon phase's global on/off switch.
// An account whose sign-in the store cannot give now
// (secretstore.ErrUnavailable), or could not take from the old file
// (imported), is left unwired with its row as it is.
func wireGoogleSyncers(ctx context.Context, cfg *config.Config, database *db.DB, imported legacyImport, logger *log.Logger) ([]*calendar.Syncer, []*gmail.Syncer) {
	accounts, err := database.ListGoogleAccounts()
	if err != nil {
		logger.Printf("google: failed to list accounts: %v", err)
		return nil, nil
	}
	var calSyncers []*calendar.Syncer
	var gmSyncers []*gmail.Syncer
	ownProjectPolicy := policy.Current()
	// skip leaves the row as it is: the sign-in may be fine.
	skip := func(id int64, err error) { logger.Printf("google: account %d: not wired: %v", id, err) }
	for _, acct := range accounts {
		if stopped, err := googleOwnProjectStopped(ownProjectPolicy, cfg.WorkspaceDir(), acct); errors.Is(err, secretstore.ErrUnavailable) {
			skip(acct.ID, err)
			continue
		} else if err != nil {
			// The policy forbids own projects and this account's company
			// cannot be read: not wired, the real problem on the row.
			logger.Printf("google: %v", err)
			recordGoogleTokenError(database, logger, acct, logredact.Full(err))
			continue
		} else if stopped {
			// Stopped by the organization's policy (AllowOwnGoogleProject,
			// #1887 D24, POLICY-03): no client, no token refresh; the row,
			// its files and data are left as they are.
			logger.Printf("google: account %d: own Google projects are not allowed by your organization's policy; not syncing", acct.ID)
			continue
		}
		store := calendar.NewAccountTokenStore(cfg.WorkspaceDir(), acct.ID)
		token, err := store.Load()
		if errors.Is(err, fs.ErrNotExist) && imported.unavailable(acct.ID) != nil {
			err = imported.err
		}
		if errors.Is(err, fs.ErrNotExist) {
			recordGoogleTokenError(database, logger, acct, "no token — re-login required")
			continue
		}
		if errors.Is(err, secretstore.ErrUnavailable) {
			skip(acct.ID, err)
			continue
		}
		if err != nil {
			logger.Printf("google: account %d: failed to load token: %v", acct.ID, err)
			recordGoogleTokenError(database, logger, acct, fmt.Sprintf("unreadable token: %v", err))
			continue
		}
		// The client is resolved together with the refresh token the clients
		// keep in memory, so the pair stays one grant's for the daemon's
		// life; a re-login reaches the daemon at its next wiring.
		googleCfg, _, err := resolveGoogleOAuthConfigForAccount(cfg.WorkspaceDir(), acct)
		if errors.Is(err, secretstore.ErrUnavailable) {
			skip(acct.ID, err)
			continue
		}
		if err != nil {
			logger.Printf("google: account %d: %v", acct.ID, err)
			recordGoogleClientError(database, logger, acct, err)
			continue
		}
		if cfg.Calendar.Enabled && acct.CalendarEnabled {
			calClient, err := newCalendarClient(ctx, token.RefreshToken, googleCfg)
			if err != nil {
				recordGoogleWireError(database, logger, acct.ID, "calendar", err, errors.Is(err, calendar.ErrAuthRevoked))
			} else {
				s := calendar.NewSyncer(calClient, database, cfg, logger, acct.ID)
				s.SetClientCheck(googleClientCheck(cfg.WorkspaceDir(), database, acct.ID))
				calSyncers = append(calSyncers, s)
			}
		}
		if cfg.Gmail.Enabled && acct.GmailEnabled {
			gmClient, err := newGmailClient(ctx, token.RefreshToken,
				gmail.GoogleOAuthConfig{ClientID: googleCfg.ClientID, ClientSecret: googleCfg.ClientSecret})
			if err != nil {
				recordGoogleWireError(database, logger, acct.ID, "gmail", err, errors.Is(err, gmail.ErrAuthRevoked))
			} else {
				s := gmail.NewSyncer(gmClient, database, cfg, logger, acct.ID)
				s.SetClientCheck(googleClientCheck(cfg.WorkspaceDir(), database, acct.ID))
				gmSyncers = append(gmSyncers, s)
			}
		}
	}
	return calSyncers, gmSyncers
}

// recordGoogleTokenError flags an account whose saved token is missing or
// unreadable. Only a currently-"ok" account flips to "error" — one already
// flagged error/revoked stays as-is, so this doesn't churn the
// status/updated_at on every daemon start.
func recordGoogleTokenError(database *db.DB, logger *log.Logger, acct db.GoogleAccount, msg string) {
	if acct.Status != "ok" {
		return
	}
	if err := database.SetGoogleAccountAuthState(acct.ID, "error", msg); err != nil {
		logger.Printf("google: account %d: record auth state: %v", acct.ID, err)
	}
}

// googleClientCheck is a Google syncer's per-pass client check: the
// account's row and client as they stand now. A company app that is not the
// one the grant was issued to (a Replace, a forced MDM change), or none at
// all, is oauthclient.ErrClientRejected — the pass stops and the row says
// Re-login needed instead of a pass on the old pair writing "ok" over it.
func googleClientCheck(workspaceDir string, database *db.DB, id int64) func() error {
	return func() error {
		acct, err := database.GetGoogleAccount(id)
		if err != nil {
			return fmt.Errorf("google account %d: %w", id, err)
		}
		_, _, err = resolveGoogleOAuthConfigForAccount(workspaceDir, acct)
		if needsCompanyRelogin(err) {
			return fmt.Errorf("%w: %w", oauthclient.ErrClientRejected, err)
		}
		return err
	}
}

// recordGoogleClientError flags an account whose OAuth client cannot be
// resolved: no client on any layer, or a company app that is not the one its
// grant was issued to, is Re-login needed (invalid_client / unknown_client,
// never revoked — #1887 P5); any other failure (a damaged saved client)
// is shown on the row as it is, so an account that cannot sync never stays
// green. Only an "ok" or "error" row is changed.
func recordGoogleClientError(database *db.DB, logger *log.Logger, acct db.GoogleAccount, err error) {
	if needsCompanyRelogin(err) {
		markClientRejected(database, logger, "google", acct.ID)
		return
	}
	recordGoogleTokenError(database, logger, acct, logredact.Full(err))
}

// markClientRejected records that source's account id needs a sign-in
// through the right OAuth client: 'error' with invalid_client / unknown_client,
// never revoked (db.MarkAccountClientRejected, #1887 P5).
func markClientRejected(database *db.DB, logger *log.Logger, source string, id int64) {
	if _, err := database.MarkAccountClientRejected(source, id); err != nil {
		logger.Printf("%s: account %d: record auth state: %v", source, id, err)
	}
}

// recordGoogleWireError logs a per-account client-creation failure and
// records its auth-state (revoked vs plain error, or Re-login needed for a
// client Google refused) so the Desktop UI shows the problem instead of a
// silently-dead account.
func recordGoogleWireError(database *db.DB, logger *log.Logger, accountID int64, svc string, err error, revoked bool) {
	logger.Printf("%s: account %d: failed to create client: %v", svc, accountID, err)
	if errors.Is(err, oauthclient.ErrClientRejected) {
		markClientRejected(database, logger, "google", accountID)
		return
	}
	status := "error"
	if revoked {
		status = "revoked"
	}
	if dbErr := database.SetGoogleAccountAuthState(accountID, status, logredact.Full(err)); dbErr != nil {
		logger.Printf("%s: account %d: record auth state: %v", svc, accountID, dbErr)
	}
}

// wireImapSyncers builds one imap.Syncer per connected email_accounts row —
// the non-Google mail analog of wireGoogleSyncers. A broken mailbox records
// its own auth-state error (imap.Syncer.Sync) rather than aborting the
// wiring step for the others.
func wireImapSyncers(cfg *config.Config, database *db.DB, logger *log.Logger) []*imap.Syncer {
	accounts, err := database.ListEmailAccounts()
	if err != nil {
		logger.Printf("imap: failed to list accounts: %v", err)
		return nil
	}
	var syncers []*imap.Syncer
	for _, acct := range accounts {
		accountCfg, auth, _ := imapAccountAuth(cfg, database, acct, logger)
		if auth == nil {
			continue
		}
		syncers = append(syncers, imap.NewSyncer(acct, accountCfg, auth, database, cfg, logger))
	}
	return syncers
}

// imapAccountAuth is one email_accounts row's connection settings and
// authenticator; a nil authenticator (credentials unreadable, recorded as
// the account's auth error, or an unknown provider) means the account is
// skipped. The error is secretstore.ErrUnavailable alone: the credentials
// cannot be read now, nothing is recorded.
func imapAccountAuth(cfg *config.Config, database *db.DB, acct db.EmailAccount, logger *log.Logger) (imap.AccountConfig, imap.Authenticator, error) {
	accountCfg := imap.AccountConfig{
		Host: acct.Host, Port: acct.Port,
		Security: imap.Security(acct.Security), Folder: acct.Folder,
	}
	switch acct.Provider {
	case "imap":
		store := imap.NewCredentialStore(cfg.WorkspaceDir(), acct.ID)
		creds, err := store.Load()
		if err != nil {
			logger.Printf("imap: account %d: failed to load credentials: %v", acct.ID, err)
			if errors.Is(err, secretstore.ErrUnavailable) {
				return accountCfg, nil, err
			}
			recordEmailAuthError(database, logger, acct.ID, err)
			return accountCfg, nil, nil
		}
		return accountCfg, imap.PasswordAuth{Username: acct.EmailAddress, Password: creds.Password}, nil
	case "outlook":
		if auth := outlookAuthenticator(cfg, database, acct, logger); auth != nil {
			return accountCfg, auth, nil
		}
		return accountCfg, nil, nil
	}
	logger.Printf("imap: account %d: unknown provider %q, skipping", acct.ID, acct.Provider)
	return accountCfg, nil, nil
}

// wireCalDAVSyncers builds one caldav.Syncer per connected calendar_accounts
// row — the exact calendar analog of wireImapSyncers. A broken account
// records its own auth-state error rather than aborting the wiring step for
// the others; an account whose credentials can't be loaded is marked
// status='error' immediately so the Desktop UI shows the problem instead of
// a silently-dead account.
func wireCalDAVSyncers(cfg *config.Config, database *db.DB, logger *log.Logger) []*caldav.Syncer {
	accounts, err := database.ListCalendarAccounts()
	if err != nil {
		logger.Printf("caldav: failed to list accounts: %v", err)
		return nil
	}
	var syncers []*caldav.Syncer
	for _, acct := range accounts {
		store := caldav.NewCredentialStore(cfg.WorkspaceDir(), acct.ID)
		creds, err := store.Load()
		if err != nil {
			logger.Printf("caldav: account %d: failed to load credentials: %v", acct.ID, err)
			if errors.Is(err, secretstore.ErrUnavailable) {
				continue // the sign-in may be fine
			}
			if dbErr := database.SetCalendarAccountAuthState(acct.ID, "error", logredact.Full(err)); dbErr != nil {
				logger.Printf("caldav: account %d: record auth state: %v", acct.ID, dbErr)
			}
			continue
		}
		syncers = append(syncers, caldav.NewSyncer(acct, creds, database, cfg, logger))
	}
	return syncers
}

// outlookAuthenticator builds a RefreshingXOAUTH2Auth for one Outlook
// account: RefreshFunc loads the stored refresh token, exchanges it for a
// fresh access token on every Authenticate() call (i.e. every Dial(), i.e.
// every Sync() cycle — see imap.RefreshingXOAUTH2Auth), and re-persists the
// credential store whenever Microsoft rotates the refresh token. Returns nil
// if the account's credentials can't be loaded, in which case the caller
// skips wiring a syncer for it (mirroring the imap-provider branch above).
func outlookAuthenticator(cfg *config.Config, database *db.DB, acct db.EmailAccount, logger *log.Logger) imap.Authenticator {
	store := imap.NewCredentialStore(cfg.WorkspaceDir(), acct.ID)
	if _, err := store.Load(); err != nil && !errors.Is(err, secretstore.ErrUnavailable) {
		logger.Printf("imap: account %d: failed to load credentials: %v", acct.ID, err)
		recordEmailAuthError(database, logger, acct.ID, err)
		return nil
	}

	return imap.RefreshingXOAUTH2Auth{
		Username: acct.EmailAddress,
		RefreshFunc: func(ctx context.Context) (string, error) {
			// One hold of the account's lock over the load, the request and
			// the save: a sign-in or a removal meanwhile waits for it, and is
			// the last word.
			unlock, err := lockSignIn(ctx, store.Lock)
			if err != nil {
				return "", fmt.Errorf("refreshing outlook token for account %d: %w", acct.ID, err)
			}
			defer unlock()
			creds, err := store.Load()
			if err != nil {
				return "", fmt.Errorf("loading outlook credentials for account %d: %w", acct.ID, err)
			}
			// Microsoft may rotate the refresh token: it is not spent while
			// the new one could not be saved.
			if err := store.CheckWritable(); err != nil {
				return "", fmt.Errorf("refreshing outlook token for account %d: %w", acct.ID, err)
			}
			accessToken, newRefreshToken, err := refreshOutlookAccount(ctx, cfg, database, acct.ID, creds.RefreshToken)
			if err != nil {
				recordOutlookRefreshError(database, logger, acct.ID, err)
				return "", fmt.Errorf("refreshing outlook token for account %d: %w", acct.ID, err)
			}
			persistRotatedOutlookToken(store, creds, newRefreshToken, acct.ID, logger)
			return accessToken, nil
		},
	}
}

// refreshOutlookAccount refreshes Outlook account id through its Microsoft
// client resolved now, from the row as it is (#1887): a company app that
// changed meanwhile, or no client at all, is oauthclient.ErrClientRejected
// (Re-login needed) — never a refresh through the client the daemon started
// with.
func refreshOutlookAccount(ctx context.Context, cfg *config.Config, database *db.DB, id int64, refreshToken string) (accessToken, newRefreshToken string, err error) {
	msCfg, err := resolveMicrosoftOAuthConfigForAccount(cfg, database, id)
	if needsCompanyRelogin(err) {
		return "", "", fmt.Errorf("%w: %w", oauthclient.ErrClientRejected, err)
	}
	if err != nil {
		return "", "", err
	}
	return refreshOutlookAccessToken(ctx, msCfg, refreshToken)
}

// persistRotatedOutlookToken saves the refresh token Microsoft rotated in, if
// it did, trying twice; a failed save is logged (the old one may still work
// once). The caller holds the account's lock.
func persistRotatedOutlookToken(store *imap.CredentialStore, creds *imap.Credentials, newRefreshToken string, id int64, logger *log.Logger) {
	if newRefreshToken == "" || newRefreshToken == creds.RefreshToken {
		return
	}
	creds.RefreshToken = newRefreshToken
	err := store.Save(creds)
	if err != nil {
		err = store.Save(creds)
	}
	if err != nil {
		logger.Printf("imap: account %d: failed to persist rotated refresh token: %v", id, err)
	}
}

// recordOutlookRefreshError records a failed Outlook refresh on the row: a
// client Microsoft refused (or none to refresh with) is Re-login needed
// (invalid_client / unknown_client, #1887 P5); anything else is the error.
func recordOutlookRefreshError(database *db.DB, logger *log.Logger, id int64, err error) {
	if errors.Is(err, oauthclient.ErrClientRejected) {
		markClientRejected(database, logger, "outlook", id)
		return
	}
	recordEmailAuthError(database, logger, id, err)
}

// recordEmailAuthError records err on the mail account's row, unless the
// sign-in store is not available now: the sign-in may be fine.
func recordEmailAuthError(database *db.DB, logger *log.Logger, id int64, err error) {
	if errors.Is(err, secretstore.ErrUnavailable) {
		return
	}
	if dbErr := database.SetEmailAccountAuthState(id, "error", logredact.Full(err)); dbErr != nil {
		logger.Printf("imap: account %d: record auth state: %v", id, dbErr)
	}
}

var progressLines atomic.Int32

func printProgress(w io.Writer, p *sync.Progress, workspace string) {
	if !flagVerbose {
		if f, ok := w.(*os.File); ok && isTerminal(f) {
			// Move cursor up to overwrite previous output
			if lines := progressLines.Load(); lines > 0 {
				fmt.Fprintf(w, "\033[%dA\033[J", lines)
			}
		}
	}
	output := p.Render(workspace)
	fmt.Fprintln(w, output)
	progressLines.Store(int32(strings.Count(output, "\n") + 1))
}

func isTerminal(f *os.File) bool {
	return term.IsTerminal(int(f.Fd()))
}

type progressJSON struct {
	Phase               string  `json:"phase"`
	ElapsedSec          float64 `json:"elapsed_sec"`
	UsersTotal          int     `json:"users_total"`
	UsersDone           int     `json:"users_done"`
	ChannelsTotal       int     `json:"channels_total"`
	ChannelsDone        int     `json:"channels_done"`
	DiscoveryPages      int     `json:"discovery_pages"`
	DiscoveryTotalPages int     `json:"discovery_total_pages"`
	DiscoveryChannels   int     `json:"discovery_channels"`
	DiscoveryUsers      int     `json:"discovery_users"`
	SearchAfter         string  `json:"search_after,omitempty"`
	UserProfilesTotal   int     `json:"user_profiles_total"`
	UserProfilesDone    int     `json:"user_profiles_done"`
	MsgChannelsTotal    int     `json:"msg_channels_total"`
	MsgChannelsDone     int     `json:"msg_channels_done"`
	MessagesFetched     int     `json:"messages_fetched"`
	Error               string  `json:"error,omitempty"`
}

func runPostSyncPipelines(ctx context.Context, database *db.DB, cfg *config.Config, logger *log.Logger) {
	if !cfg.Digest.Enabled {
		return
	}

	out := os.Stdout
	gen, cleanup := cliPooledGenerator(cfg)
	defer cleanup()

	// Digests (with tracks linked between channel digests and rollups)
	fmt.Fprintln(out)
	digestSpinner := ui.NewSpinner(out, "Generating digests...")
	pipe, tracksPipe := newLinkedDigestPipeline(cfg, database, gen, logger)
	if det := newIssueKeyDetector(cfg, database, logger); det != nil {
		pipe.SetJiraKeyDetector(det)
		tracksPipe.SetJiraKeyDetector(det)
	}
	pipe.OnProgress = func(done, total int, status string) {
		digestSpinner.UpdateProgress(done, total, status)
	}
	n, usage, err := pipe.Run(ctx)
	if err != nil {
		digestSpinner.Stop(fmt.Sprintf("Digest error: %v", reasonAlone(err)))
	} else if n > 0 {
		if usage != nil && (usage.InputTokens() > 0 || usage.OutputTokens() > 0) {
			digestSpinner.Stop(fmt.Sprintf("Generated %d digest(s) (%d+%d tokens)",
				n, usage.InputTokens(), usage.OutputTokens()))
		} else {
			digestSpinner.Stop(fmt.Sprintf("Generated %d digest(s)", n))
		}
	} else {
		digestSpinner.Stop("No new digests needed")
	}

	// People cards (REDUCE phase: reads signals from channel digests)
	{
		peopleSpinner := ui.NewSpinner(out, "Generating people cards...")
		// The one-time upgrade pass deleting cards of non-partners (A13).
		if _, err := guide.PrunePreUpgradeCards(ctx, database, logger); err != nil {
			logger.Printf("%v", err)
		}
		peoplePipe := guide.New(database, cfg, gen, logger)
		peoplePipe.SetPromptStore(prompts.New(database, nil))
		peoplePipe.OnProgress = func(done, total int, status string) {
			peopleSpinner.UpdateProgress(done, total, status)
		}
		pn, err := peoplePipe.Run(ctx)
		wait := peoplePipe.LocalWait()
		if wait != nil {
			err = wait
		}
		if wait != nil && pn > 0 {
			peopleSpinner.Stop(fmt.Sprintf("Generated %d people card(s); others wait: %v", pn, wait))
		} else if err != nil {
			peopleSpinner.Stop(fmt.Sprintf("People cards error: %v", reasonAlone(err)))
		} else if pn > 0 {
			peopleSpinner.Stop(fmt.Sprintf("Generated %d people card(s)", pn))
		} else {
			peopleSpinner.Stop("No new people cards needed")
		}
	}
}

func printProgressJSON(w io.Writer, snap sync.Snapshot, syncErr error) {
	p := progressJSON{
		Phase:               snap.Phase.String(),
		ElapsedSec:          time.Since(snap.StartTime).Seconds(),
		UsersTotal:          snap.UsersTotal,
		UsersDone:           snap.UsersDone,
		ChannelsTotal:       snap.ChannelsTotal,
		ChannelsDone:        snap.ChannelsDone,
		DiscoveryPages:      snap.DiscoveryPages,
		DiscoveryTotalPages: snap.DiscoveryTotalPages,
		DiscoveryChannels:   snap.DiscoveryChannels,
		DiscoveryUsers:      snap.DiscoveryUsers,
		SearchAfter:         snap.SearchAfter,
		UserProfilesTotal:   snap.UserProfilesTotal,
		UserProfilesDone:    snap.UserProfilesDone,
		MsgChannelsTotal:    snap.MsgChannelsTotal,
		MsgChannelsDone:     snap.MsgChannelsDone,
		MessagesFetched:     snap.MessagesFetched,
	}
	if syncErr != nil {
		p.Error = syncErr.Error()
	}
	data, _ := json.Marshal(p)
	fmt.Fprintln(w, string(data))
}

// wireLinearSyncers hands the daemon one Linear syncer per enabled account
// with a saved token (buildLinearSyncers).
func wireLinearSyncers(d *daemon.Daemon, cfg *config.Config, database *db.DB, logger *log.Logger) {
	d.SetLinearSyncers(buildLinearSyncers(cfg, database, logger))
}

// buildLinearSyncers builds one Linear syncer per enabled account with a saved
// token. An account without one is flagged "error" (only from "ok", so a
// revoked account does not churn) — the buildAtlassianClients rule.
func buildLinearSyncers(cfg *config.Config, database *db.DB, logger *log.Logger) []*linear.Syncer {
	if !cfg.Linear.Enabled {
		return nil
	}
	accounts, err := database.ListEnabledLinearAccounts()
	if err != nil {
		logger.Printf("linear: failed to list accounts: %v", err)
		return nil
	}
	var syncers []*linear.Syncer
	for _, acct := range accounts {
		store := linear.NewTokenStore(cfg.WorkspaceDir(), acct.ID)
		if has, err := store.Exists(); err != nil {
			// The sign-in may be fine: the client reads it at every use.
			logger.Printf("linear: account %d: %v", acct.ID, err)
		} else if !has {
			if acct.Status == "ok" {
				if err := database.SetLinearAccountAuthState(acct.ID, "error", "no token — re-login required"); err != nil {
					logger.Printf("linear: account %d: record auth state: %v", acct.ID, err)
				}
			}
			continue
		}
		// A client that needs a company re-login, or a damaged client file,
		// is shown on the row now (from "ok" only for the latter, the
		// missing-token rule), never left green with no sync. A personal API
		// key never refreshes, so it needs no client.
		if !linearNeedsNoClient(store) && linearClientProblem(cfg.WorkspaceDir(), database, acct, logger) {
			continue
		}
		// The client is resolved again at each refresh, under the token
		// lock, from the row as it is then (#1887): a re-login through a
		// company's new app while the daemon runs is refreshed through it.
		client := linear.NewClient(linear.OAuthConfig{}, store)
		client.SetOAuthSource(linearAccountOAuthSource(cfg, database, acct.ID))
		client.SetLogger(subLogger(logger, "[linear] "))
		s := linear.NewSyncer(client, database, acct.ID, cfg.Linear.BackfillDays)
		s.SetLogger(subLogger(logger, "[linear] "))
		syncers = append(syncers, s)
	}
	return syncers
}

// linearNeedsNoClient reports a saved token holding a personal API key, or
// one that cannot be read now and may be that: an OAuth client is resolved at
// each refresh anyway.
func linearNeedsNoClient(store *linear.TokenStore) bool {
	tok, err := store.Load()
	return errors.Is(err, secretstore.ErrUnavailable) || (err == nil && tok.IsAPIKey())
}

// linearClientProblem records on acct's row an OAuth client it cannot be
// refreshed with — Re-login needed for a changed company app or none at all,
// the error itself (from "ok" only) for a damaged client file — and reports
// whether there was one.
func linearClientProblem(workspaceDir string, database *db.DB, acct db.LinearAccount, logger *log.Logger) bool {
	_, _, err := resolveLinearAccountClient(workspaceDir, acct)
	if err == nil {
		return false
	}
	logger.Printf("linear: account %d: %v", acct.ID, err)
	if errors.Is(err, secretstore.ErrUnavailable) {
		return false // resolved again at each refresh
	}
	if needsCompanyRelogin(err) {
		markClientRejected(database, logger, "linear", acct.ID)
	} else if acct.Status == "ok" {
		if dbErr := database.SetLinearAccountAuthState(acct.ID, "error", logredact.Full(err)); dbErr != nil {
			logger.Printf("linear: account %d: record auth state: %v", acct.ID, dbErr)
		}
	}
	return true
}

// newMediaPipeline builds the media describe pass: the owner's uploads open
// through the local opener (chat_files, project_files only); source openers
// are added as each source records media. It opens no link (KB-04).
func newMediaPipeline(cfg *config.Config, database *db.DB, gen digest.Generator, logger *log.Logger) *media.Pipeline {
	wd := cfg.WorkspaceDir()
	local := media.LocalOpener{Roots: []string{filepath.Join(wd, "chat_files"), filepath.Join(wd, "project_files")}}
	return &media.Pipeline{
		DB:           database,
		Gen:          gen,
		Prompts:      prompts.New(database, nil),
		Openers:      map[string]media.Opener{"chat": local, "target": local, "gmail": gmailMediaOpener(cfg, database), "imap": imapMediaOpener(cfg, database, logger)},
		WorkspaceDir: wd,
		Logger:       logger,
		HiddenParentKinds: func() []string {
			ai, err := localOnlySettings()
			return media.HiddenKinds(func(s digest.RawSource) bool {
				return err != nil || ai.LocalOnly.Covers(string(s))
			})
		},
	}
}

// liveSessions reads which sessions run off the session host's list, the
// way the cleanup pass does (sessioncleanup.LiveRows): a host certainly not
// running means none runs; any other failure leaves the states unknown.
func liveSessions(port *sessionstart.Port) func(context.Context) (map[int64]bool, error) {
	return func(ctx context.Context) (map[int64]bool, error) {
		return sessioncleanup.LiveRows(port.Runs(ctx))
	}
}

// liveRunStarts is liveSessions with when each run started. It is empty and
// never nil when the host does not run: nil runs are a host that did not answer
// (watchmangoal.ActivityFunc.OfRuns).
func liveRunStarts(port *sessionstart.Port) func(context.Context) (map[int64]time.Time, error) {
	return func(ctx context.Context) (map[int64]time.Time, error) {
		runs, err := port.Runs(ctx)
		if _, err := sessioncleanup.LiveRows(runs, err); err != nil {
			return nil, err
		}
		if runs == nil {
			runs = map[int64]time.Time{}
		}
		return runs, nil
	}
}

// encryptionDueLogLine is the daemon's start line while the database is
// due for encryption (O13 (a)).
const encryptionDueLogLine = "The database is not encrypted yet. Stop the background sync and run `watchtower db encrypt` to encrypt it."

// logEncryptionDue logs encryptionDueLogLine once when dbencrypt.CheckDir
// says the step is due, on a Mac, a dev build's key file included; nothing
// when not due or with no store, and nothing on Linux, where
// encryptAtDaemonStart ran the step and logged why it did not finish. A
// capability check that fails (the Keychain unreadable) logs one line
// instead. The check reads only: it takes no lock and writes nothing beside
// the daemon's open file.
func logEncryptionDue(logger *log.Logger, dir string, store *dbkey.Store) {
	if store == nil || daemonGOOS == "linux" {
		return
	}
	if _, err := store.Capability(); err != nil {
		logger.Printf("database encryption: could not read this build's key capability: %v", err)
		return
	}
	c, err := dbencrypt.CheckDir(dir, dbencrypt.Options{Store: store, Version: Version})
	switch {
	case errors.Is(err, dbencrypt.ErrOrphanTemp):
		// openAgentLog says what to do.
	case errors.Is(err, dbencrypt.ErrTwoPlaintext):
		s := daemonEncryption{dir: dir, logger: logger}
		s.logFailure(dbencrypt.Result{}, err)
	case err != nil:
		logger.Printf("database encryption: could not check whether it is due: %v", err)
	case c.Due:
		logger.Println(encryptionDueLogLine)
	}
}

// agentBusUpkeep is the agent bus's upkeep on the deliverer's tick (spec
// 2026-12-13 §4.3, §6): once a minute the stale-claim sweep, read against
// live (the host's runs, liveSessions), and once an
// hour the channel retention. A failed step logs one line and is retried at
// its next turn (a minute or an hour later, not on every deliverer tick, so
// a lasting fault logs once per turn); it never stops the deliverer. When
// the live runs cannot be read the sweep is skipped: an unknown run must
// not lose its claims. The sweep's clock is the tick's now, taken before
// live is read, so a holder a launch touched since (its run missing from
// the read) is spared (agentbus.SweepStaleClaims, launchGrace).
func agentBusUpkeep(d *db.DB, live func(context.Context) (map[int64]bool, error),
	logf func(string, ...any)) func(ctx context.Context, now time.Time) {
	var minute, hour time.Time
	return func(ctx context.Context, now time.Time) {
		if now.Sub(minute) >= time.Minute {
			minute = now
			if runs, err := live(ctx); err != nil {
				logf("agent bus: stale claim sweep skipped, the live sessions cannot be read: %v", err)
			} else if _, err := agentbus.SweepStaleClaims(ctx, d, runs, now); err != nil {
				logf("agent bus: stale claim sweep: %v", err)
			}
		}
		if now.Sub(hour) >= time.Hour {
			hour = now
			if _, err := agentbus.PruneChannels(ctx, d, now); err != nil {
				logf("agent bus: channel retention: %v", err)
			}
		}
	}
}
