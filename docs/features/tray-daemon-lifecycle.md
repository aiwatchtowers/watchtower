# Menu bar, daemon lifecycle and the CLI store

The app lives in the menu bar and owns one background process, `watchtower sync --daemon`. This note says how the app launches and quits, how the daemon is started, signalled and stopped, and from which file the CLI runs.

- User view: [Menu bar and updates](../guide/features/menu-bar-and-updates.md).
- Spec: [the tray and the daemon](../superpowers/specs/2026-08-07-tray-daemon-lifecycle-design.md).

| Part | Covers |
| --- | --- |
| this note | windows, launch, quit, the CLI store, starting and stopping the daemon |
| [tray-daemon-lifecycle-wake.md](tray-daemon-lifecycle-wake.md) | sleep, Power Nap, Sync Now during a cycle, the heartbeat, Slack timeouts |
| [tray-daemon-lifecycle-updates.md](tray-daemon-lifecycle-updates.md) | app updates, release notes, required updates |
| [daemon-cycle.md](daemon-cycle.md) | what one cycle does, its files and gates |

## The app and its windows

- `MenuBarExtra` and `TrayAppDelegate` own the lifecycle. Closing the last visible window sets the activation policy to `.accessory`: no Dock icon, the daemon runs on. Opening a window sets it back to `.regular` (`ActivationPolicyDecision`). Settings and Pipeline Progress count as visible windows.
- A login launch opens no window. It closes only the main `WindowGroup` window, found by its `NSWindow.identifier`: SwiftUI sets that before the content mounts, unlike the frame autosave name.
- The login item (`SMAppService.mainApp`) is registered once per bundle path (`tray.loginItemRegisteredBundlePath`). Registering again would switch it back on for an owner who turned it off; the path, not a flag, keeps a development build from blocking the real install.
- `AppState.shared` is one instance. `applicationDidFinishLaunching` runs `initialize()`, so a launch without a window also migrates, opens the database, syncs the CLI store and starts the daemon. The window's `onAppear` calls it again, which does nothing.
- The tray label can show plan limits ([claude-plan-limits.md](claude-plan-limits.md)) and the Mac's load ([mac-load.md](mac-load.md)).

## Launch order

1. `CLIBinaryStore` sync.
2. `AppState.migrateCompactOpen`: `db migrate`, the one-time encryption ([db-encryption-existing-installs.md](db-encryption-existing-installs.md)), compaction when due ([db-compact.md](db-compact.md)), then the database pool.
3. `openDatabaseAndStartDaemon` starts the daemon, with `--no-sync` until onboarding has finished once (`AppState.daemonRunsWithoutSync`; "Run setup again" keeps syncing).

- While encryption or compaction runs, every start, restart and stop-then-start is a no-op (`AppState.daemonStartBlocked`) and **Sync Now** is off. Queued starts check the gate again when they run.
- A failed open brings back a daemon that a step had stopped (`restoreDaemonStoppedForCompaction`).
- A quit during compaction ends its child process before it stops the daemon.

## Quit

- Cmd+Q and **Quit Watchtower** both go through `TrayAppDelegate.terminateDecision` and `QuitCoordinator`. It asks first when a recording or transcription runs, when ask answers are unsent, or when workbench sessions are live.
- The daemon is stopped with `DaemonManager.stopDaemonBounded()`. The wait is bounded; on a timeout the app quits anyway.
- A second copy of the app (`managesLifecycle` false) quits at once and never touches the first one's daemon.

## The CLI store (`CLIBinaryStore`)

- **Why:** macOS invalidates the signature of a live process whose file was overwritten. So nothing runs from the app bundle, which a build or an update replaces.
- It copies the helper bundle `Contents/Helpers/Watchtower CLI.app` to `~/Library/Application Support/Watchtower/bin/`. `bin/watchtower` is a relative symlink to its executable, so the command lines of hooks and MCP servers stay valid. The bundle carries the provisioning profile for the database key ([db-encryption-keys.md](db-encryption-keys.md)).
- `sync` compares `bundleDigest`. On a difference it stops the daemon, copies to a temporary folder, swaps with `renamex_np(RENAME_SWAP)` and renames a new link into place. On a match it repairs only the link and the exec bit.
- **The store is user-writable, so it is checked before use.** `installedPath` requires the exact link and a copy equal to the bundled one. `resolvedInstalledPath` also requires a strict code signature with the running app's Team ID.
- That verdict is cached under the on-disk identity (device, inode, size, mtime, ctime) of the link, the executable, `CodeResources`, the profile and the bundled executable, read again on every call. A file swapped after launch misses the cache and is verified again. Keep this: about 50 call sites use it, several on the main actor.
- A definite rejection is cached; an unreadable file is not. A build without a Team ID, or without a bundled CLI (`swift run`, `swift test`), does not use the store.
- `Constants.findCLIPath()` resolves store, then bundle, then PATH.

## Starting and restarting the daemon

- All starts go through one queue, and each holds it until the new daemon's `daemon.pid` exists (at most `DaemonManager.daemonUpBound`, 10 s), because `--detach` returns before the child writes it.
- When another process started a daemon first, the CLI answers `daemon already running`. That is a success (`AppState.startRefused`), not an error.
- The tower's Retry (`startDaemonForTower`) and its version restart (`restartDaemonForTower`) use the same queue. Account changes, Slack disconnect, Reset LLM data, the full reset and the store sync restart it too.
- Under XCTest `DaemonManager.ownerCLIPath()` is nil, so a test never reaches the developer's daemon (`testATestRunNeverReachesTheOwnersDaemon`).

## Pause Sync

- The owner's stop in the app is a pause: the tray sends `sync.pause` or `sync.resume` over the tower socket ([tower-interface.md](tower-interface.md)). The daemon keeps running, and the pause survives a restart. Settings shows the status only.
- Resume also sends **Sync Now**, because a resumed daemon would wait for its next tick. While paused the daemon ignores a trigger.
- `AppState.syncPaused` comes from `tower.hello`, read when the tray opens, or from the last answer. A refused press shows its sentence under the item (`syncPauseError`).

## Signals

| Signal | Meaning | Code |
| --- | --- | --- |
| SIGUSR1 | sync now: `watchtower sync --now`, the tray | `internal/daemon/trigger.go` |
| SIGUSR2 | wake the automations, never a sync | `internal/daemon/automation_wake.go` |
| SIGTERM | stop | `cmd/shutdown.go` |

- `sync --now` never syncs in its own process: the daemon holds `sync.lock`.
- Sends do not block, so a burst becomes one.
- The SIGUSR2 handler is installed before `daemon.pid` is written, even with no automations, because the signal's default action ends the process.
- The automation goroutines are stopped and waited for before the PID file goes.
- `d.triggerCh` and `d.automationWakeCh` are wired only when nil, so a test can set its own.
- A watcher closes its channel on shutdown. The loop must drop a closed channel, or the select spins on it.

## Waiting for the database key

- Before the first login after a restart the Keychain is locked (`dbkey.ErrLocked`). The daemon does not exit: `openDaemonDatabase` tries the schema upgrade and the open every 30 s (`daemonKeyRetry`) and logs the wait once. It waits for the key with a plaintext database too, because the sign-ins are sealed with it. It never makes a key. A stop while it waits is a clean exit.
- `publishWaitingDaemon` writes `daemon.pid` first, so `sync stop` and the app find the waiting daemon, and it swallows SIGUSR1 and SIGUSR2 until `daemon.Run` takes over.
- Any other failure is returned at once (`daemonOpenFailed`), with its sentence in `watchtower.log`, because a LaunchAgent's stderr goes nowhere. Missing or wrong key, damaged database, no entitlement, no key source: exit 0 with a restart hint, so launchd's KeepAlive does not relaunch it. Everything else exits 1, so the next start tries again.
- On Linux the daemon encrypts an old database itself at start (`encryptAtDaemonStart`). On a Mac without the app it only logs the advice. See [db-encryption.md](db-encryption.md#the-daemon-and-a-mac-without-the-app).

## Stopping (`cmd/sync.go`)

- `sync stop` is the owner's stop. It ends the chat sessions, sends SIGTERM, waits 10 s, and writes the `daemon.stopped` marker once the daemon is gone. On a timeout it names the PID and the `--force` hint and exits non-zero.
- `sync stop --internal` is the app's: it only stops the daemon. Chat sessions run on and the next daemon attaches to them.
- `--force` sends a second SIGTERM, waits 5 s, then sends SIGKILL. SIGKILL is never the default.
- Before each signal that escalates, `verifyDaemonAlive` checks that the PID is still this daemon. An identity it cannot confirm counts as no.
- `reapPIDFile` lets `daemon.FindProcess` decide about the PID file, so a new daemon's file is never removed.
- `notifyShutdownContext` lets the first signal cancel the context and a second one end the process. Use it instead of `signal.NotifyContext`, which swallows the second signal, in every long-running command.

## Tests

`cmd` (`sync_stop_test.go`, `sync_key_test.go`, `sync_encrypt_test.go`), `internal/daemon`; in Swift `CLIBinaryStoreTests`, `TrayAppDelegateTests.swift`, `DaemonLaunchSequenceTests`, `DaemonStartQueueTests` and the `DaemonManager…Tests` classes.
