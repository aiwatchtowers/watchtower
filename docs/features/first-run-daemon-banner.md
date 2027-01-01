# Daemon banner and start queue

One banner over every tab says when the background sync is down or did not start, and holds the only Start button. Every start, stop-then-start and restart that the Mac app makes runs on one queue. Part of [first-run.md](first-run.md); the daemon's own life cycle is in [tray-daemon-lifecycle.md](tray-daemon-lifecycle.md).

## The banner

`DaemonBannerView` in `MainNavigationView`'s top inset draws `AppState.daemonBanner`, which comes from `DaemonBanner.current` (`WatchtowerCore/Models/DaemonBanner.swift`). The first match wins:

- **`starting`** — the banner's Start waits for the daemon. A spinner, no buttons; a second Start is ignored.
- **`failed(reason)`** — the last start or restart failed. **Retry**, **Open Logs**, **Dismiss**.
- **`stopped`** — `ReadinessCenter.daemonDown`, the same 30 s rule as the readiness state. **Start**, **Dismiss**.

### What counts as a failure

The failure is stored on the queue (`DaemonStartQueue.failure`), so restarts made without `AppState` show here too:

- a start that exited non-zero;
- a detach that exited 0, but no daemon within `daemonStartWaitBound` (60 s: a first start after an update runs migrations first);
- a background restart that failed;
- a failed launch start. If a daemon still runs after it, that is the old one, and it reads as a failed restart (`daemonOldStillRunningText`);
- a `watchtower` call stopped at its time limit.

A start that the CLI refuses while a daemon now runs is not a failure: another process started it in between (`startRefused`).

On its own the failure clears only after a successful start or restart, or when a daemon newly came up (`DaemonManager.onRunningChanged` fires on a flip only). **Dismiss** clears it too. A status poll that still sees the old daemon after a failed restart must not clear it.

### Dismiss

Dismiss clears the failure and remembers this down stretch (`stoppedBannerDismissedFor`). A start and a new stop bring the banner back. An owner who ran `watchtower sync stop` on purpose uses the same button; there is no separate "stopped on purpose" state.

### Start and Retry

`AppState.startDaemonFromBanner`:

- **A daemon runs and a failure shows:** the old daemon kept running, so a new account or feature is not wired in. Retry does a real restart and clears only on success.
- **A daemon runs and nothing shows:** nothing to do.
- **No daemon:** `startDetached`, then the wait above.

## One start queue

`DaemonStartQueue` (`WatchtowerCore/Services/DaemonStartQueue.swift`) runs one item at a time. With `AppState` at hand the entry points are `enqueueDaemonStart` and, for a plain restart, `restartOnChain`. Account view models and Google sign-in have no `AppState` and use `LiveDaemonRestarter` or `DaemonManager.restartLoggingQueued` on `DaemonStartQueue.shared`, the same queue.

- **Who queues.** The launch start, onboarding's and setup's bring-up, the banner, Turn on, every account and grant change, Settings → Features, Confluence spaces, the Meetings tab, the Inbox action strip, Reset LLM data, Slack disconnect and the full reset.
- **One item for the whole job.** Reset LLM data (stop, wait, wipe, restart) and Slack disconnect (stop, disconnect, start) are single items.
- **Full reset deletes last.** `stopDaemonAndRemoveEverything` stops the daemon, waits for its exit and only then deletes. A daemon that did not stop deletes nothing, and Settings says so (`resetDaemonDidNotStopText`).
- **Never nest.** An item must not enqueue onto the queue and wait for it: that is a deadlock.
- **Outside the queue:** the CLI-store stop at launch and the stop on quit.

### An item always ends

Items have no time limit of their own, so they never overlap. Their steps are bounded instead:

- `DaemonManager.cliCallTimeout` (60 s) for each `watchtower` call. Past it the process gets SIGTERM, SIGKILL 2 s later, and is reaped before the call throws `.timedOut`. A daemon already handed off by `--detach` is not touched.
- `restartStopGrace` (60 s) for a daemon to exit. `--detach` runs only after that exit.
- `daemonStartWaitBound` for a daemon to appear.

Limit: work in an item that is not a CLI call to the daemon, such as the Slack disconnect's `auth logout` runner, is not bounded here.

`daemonStartBlocked` refuses starts while the launch's database steps run, while the database's key did not open it, and while the app quits or wipes its data. A restart refused during the launch steps is remembered and made when they end. See [db-compact.md](db-compact.md).

## Tests

- **Core:** `DaemonManagerStartTests`, `DaemonManagerStopTests`, `DaemonManagerRestartTests`, `DaemonRestartPolicyTests`, `DaemonStartQueueTests`.
- **Desktop:** `AppStateDaemonStartTests`, `DaemonBannerTests`, `DaemonLaunchSequenceTests`.
