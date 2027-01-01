# Workbench: session host

Terminal sessions live in a detached `watchtower session-host` process that owns their PTYs; the app is a client. So they survive an app update, **Keep Sessions and Quit** and an app crash, and the app reattaches at launch.

Specs: `docs/superpowers/specs/2026-10-17-workbench-sessions-survive-restart-design.md`, `docs/superpowers/specs/2026-10-31-go-hub-design.md` §8. Contract: PROJ-20 ([inventory](../inventory/workbench.md)). Code: `internal/sessionhost`, `cmd/session_host.go`; Swift `SessionHostClient`, `HostedTerminalSession`, `TerminalCenter`. Guide: [updates and quitting](../guide/features/workbench/updates-and-quitting.md).

## The process

- One host per user, shared by every build: the name uses the literal bundle id `com.watchtower.desktop`, so a dev build and the release app reach the same host.
- `setsid`; stdout and stderr go to `~/Library/Application Support/Watchtower/session-host.log`, truncated at 1 MiB when the app spawns it.
- Socket `<dir>/watchtower-sh-<first 8 hex of SHA-256(bundle id)>.sock`, mode 0600 (short, because `sockaddr_un` has 104 bytes). A `<socket>.lock` flock keeps two hosts from unlinking each other's socket.
- On macOS `<dir>` is the per-user `confstr(_CS_DARWIN_USER_TEMP_DIR)` folder, **never TMPDIR**, in Swift (`SessionHostPaths.hostSocketPath`) and Go (`sessionhost.DefaultSocket`); `/tmp` only when that lookup fails. `WATCHTOWER_SESSION_HOST_SOCKET` overrides it. Why: a hosted session runs without TMPDIR, so a CLI inside one would resolve another folder and start a second host out of the daemon's sight.
- The host exits 60 s after it holds no session and no connection is bound to one. An exited run is kept until the app forgets it. The app's control connection does not count, so an update's new binary takes over once the old host is idle.
- No in-app PTY fallback: a launch that cannot reach the host ends at once with the reason in the pane, and **Restart** tries again. Such a run never started (`TerminalSessionProcess.neverStarted`), so its exit counts as not the session's own and starts no PROJ-18 cleanup.

## Protocol

- Length-prefixed frames, version 2, additive: both sides skip unknown frame types. A newer app speaks every older host's operations, and a host is never killed to upgrade it (the one exception is below).
- One control connection (hello, `list`, `forget`, `Stop`) for the app's whole run, one connection per session (`launch`/`attach`, `input`, `resize`, `signal`; output and exit are pushed), and one connection per delivery.
- **Replay.** Each session has a 2 MiB ring, cut at a safe point and prefixed with the DEC modes. The tail goes without its kitty keyboard sequences (stack operations that would double up); the active screen's keyboard flags follow it (`ModeTracker.Replay`, `internal/sessionhost/modes.go`), so Shift+Return still works after an attach.
- After Attached the app sends its size one column narrower at once and the real size after the 250 ms replay quiet period. Two back-to-back resizes read as one to Node, so an Ink program would not redraw. The app drops the terminal's own replies to queries during those 250 ms.
- A newer attach takes a run over. The old connection gets `Error{"message":"taken over"}` (Go `sessionhost.TakenOver`, Swift `SessionHostErrorMessage.takenOver`); that pane says so, with no reattach and no exit report.
- Hosted children keep the default SIGHUP: the host catches it (`DiscardHangup`) and never ignores it, so SIGHUP, 3 s, SIGKILL still stops the group.
- **Workspace scope.** Row ids are per database but the host is per user, so launch and list carry `scope` (first 16 hex of SHA-256 of the standardized database path; empty = older host, treated as current). Reattach never adopts, stops, forgets or reports another workspace's run.
- Terminal bytes that are not the owner's (focus reports, device attributes, cursor and mouse reports, the Interrupt's Esc) go as `InputTo` with the run's row, run and launch, so the host's prompt state counts only the owner's keystrokes and pastes. Otherwise a focus change reads as a draft, and later answers stay without their Return. Before the launch is reported they go as `input`.

## Typing a line: `Deliver`

Every line that the app types (an ask's answer, the Workchat composer, a review round, a spec review line, a hand-off, the phone's input) goes through the host's `Deliver`: `TerminalCenter.deliver` → `HostedTerminalSession.deliver` → `SessionHostClient.deliver`. The app writes no line to the PTY itself. Lines that skip the prompt: [workbench-native-delivery.md](workbench-native-delivery.md).

- The app sends the pre-check (`submit_if`), the agent's pause (`settle_ms`; 0 = the profile's `pasteSettle`), `keep_line_breaks`/`keep_format` (`SessionLineDelivery.LineKey`) and, only for the phone's `.input` lines, `hold_if_prompt_text` (PROJ-16).
- It answers the host's `DeliverCheck` with `fresh`, `can_submit` and `answers_dialog`. The paste, the pause, the run check and the prompt state are the host's (`deliver.go`, `prompt.go`).
- **Paste:** timeout 15 s. An Error frame reads as no session, nothing typed. A connection that ends after the host took the line reads `mayBeTyped` and is shown as typed, so an answer is not also left to the brief.
- **With `allow_native`:** timeout 30 s. A closed connection or no answer after the request went out reads `unknown`: it is never sent again and never shown as typed. See [workbench-native-delivery.md](workbench-native-delivery.md).
- `no_paste_mode`: the clipboard and its hint. `held`: a held line, tried on the next state read. `DeliveryEvent`s on the pane's connection drive the bars (`pasted` clears, `left_typed` shows "press Return", `beside_text` the shared note).
- `Deliver` under `hold_if_prompt_text` also holds with `held_dialog` when a permission dialog is up at paste time, so a line never answers a dialog that opened after the caller's state read.
- Each state read sends `PromptHint{dialog}` when it changed (`TerminalCenter.syncPromptHints`).
- `PromptStateReq` (0x0D) → `PromptStateReply` (0x8D) `{holds_text, known}` reads the prompt state under the session's lock and writes nothing. A host lists `prompt_state` in `HelloOK`'s `features`; a client bounds the call at 2 s, and a timeout is unknown, never empty.
- The app keeps for its own pre-checks the owner's draft as typed (`promptDrafts`) and a per-row run counter (`runs`), so a held line never reaches a later run.

## Close and quit

- The owner's close is the host's `Stop` for the row, run and launch (`HostedTerminalSession.requestStop`; the app's hang-up when the host cannot). It returns only once the run's Exit came (`TerminalCenter.hostStopWait`, 5 s; then the app kills the group), so nothing after a close plans beside a live agent. An Exit with `requested` is `closedByApp`: no PROJ-18 cleanup.
- An update (`UpdateService.relaunch`) and a macOS log-out, restart or shutdown never ask and detach (`TerminalCenter.detachAll`: close sockets, no signal, no forget).
- A plain quit with live sessions asks **Keep Sessions and Quit** / **Stop Sessions and Quit** / **Cancel** (`QuitCoordinator`, `TrayAppDelegate.quitPlan`). **Reset All Data** always stops sessions.

## A lost connection is not an exit

The host drops a reader whose out queue (256 frames) fills, for example while the app stalls under swap. Nothing ever reports an exit while the host's last answer said that the run lives.

- The run turns `HostedTerminalSession.HostLink.reconnecting` (`TerminalCenter.hostLinks`; the state stays `.running`). The session asks the host (`ensureRunning`, then `list`) at once and again with a pause of 0.5 s doubling to 10 s (`reconnectDelay`).
- Listed running: reattach. Listed exited: report its code and forget it. Not listed: gone, with the reason in the pane. A failed list or reattach is retried.
- The pauses start over only when a drop comes 30 s (`stableAfter`) after the last Attached, so a run dropped again and again is not replayed in a tight loop.
- 5 minutes of an outage (`reconnectGiveUp`) or the same refusal three times (`refusalsBeforeLost`) stops the retries: `.lost(reason)`. The pane shows a bar with **Reconnect** and no Restart or Start fresh.
- Closing a disconnected run sends a non-attaching `Stop` on the control connection with the last launch (`heldLaunch`), and `settleDisconnected` lists the run for up to 10 s (`settleWait`). If the run is not confirmed ended by then, the session lets go with a log line, with no signal and no forget: the run may live on, and the next launch adopts it.
- The app signals a disconnected run's pid only when the host lists that run running with that pid (`signalablePID`), so a reused pid is never hit.

## Restart attaches; other live runs of a row

- A non-fresh open of a row first asks the host (`TerminalCenter.adoptLiveHostRun`, from `WorkbenchesViewModel.activate`). The newest live run of the row in this scope is adopted and nothing is launched. A list that fails launches nothing and says so. Only with no host client at all does the launch go on. Why: a second `--resume` would start a second agent on one transcript.
- **Start fresh** first stops every live run of the row (`stopLiveHostRuns`) or starts nothing.
- `TerminalCenter.extraHostRuns` holds the live runs of a row beside the one it shows. They count in `liveIDs` (placement, the branch guard and cleanup see a live agent) and in `liveHostedCount`. The pane shows a bar with **Stop**; `close` and `closeAll` stop them too; `detachAll` leaves them running.
- A stop that cannot ask the host keeps the entries, and `forget` never drops them, so a workbench delete still finds the agent.

## Reattach at launch

`TerminalCenter.reattach`, started by `WorkbenchesViewModel.startHostReattach` after `initWorkbenches`. If `list` fails, nothing is adopted or stopped. Opening a session waits for it.

- A running run whose row exists is adopted without `--resume` and without a new process (the newest of several; the others go to `extraHostRuns` and are never signalled).
- A running run whose row was deleted is a stray: stopped SIGHUP, 3 s, SIGKILL in `strayStops`, then forgotten.
- A run that exited while the app was closed is attached like a running one, so the pane shows its last output. Its Exit is reported once through `onSessionExit` (PROJ-18 cleanup applies), then forgotten.

**Runs started outside the app** (a `start_session` sub-session, a woken session): `WorkbenchesViewModel.followOutsideRuns` (`WorkbenchesViewModel+OutsideRuns.swift`) lists the host every 2 s and adopts the newest live run of each row of this workspace that no client shows. `SessionInfo.attached` keeps two app builds on one workspace from taking each other's sessions; an older host does not send it, and then only rows with a `parent_session_id` are adopted. Rows that are being started, deleted, hold an extra run or wait in the restart list are skipped. Nothing is focused or placed in the layout.

## Earlier hosts

A host that an earlier build started on `/tmp`'s or TMPDIR's socket (`sessionhost.LegacySockets`, `SessionHostPaths.legacySocketPaths`) is only dialled, never started, by every reader that decides whether a row has a live run: the relaunch gate, placement, `stopLiveHostRuns`, `sessionstart`, the hub's session port, `sessionhost.ScopeLiveRows`, `workbench cleanup`.

- No socket file, another user's file, or nothing listening: no run. `/tmp` and `/private/tmp` are one folder.
- A live run there is refused, not adopted. The pane's bar offers **Stop** (`TerminalCenter.earlierHostRows`); Start fresh stops it there; cleanup and placement count it live.
- A host there that listens but does not answer (3 s in Go) starts, stops and removes nothing. It is asked before any run stops.
- A primary host that is there but does not answer is an error for `Runs`, never a snapshot of the earlier hosts alone. Typing stays on the primary host.

## The v1 host and its one-time restart

A v1 host answers Hello v2 with an Error frame and gets Hello v1 on a new connection (`SessionHostClient.hostVersion`). List, attach and launch work; the app types the lines itself (`TerminalCenter.typeLocally`), a close is the app's hang-up, and no Deliver, Stop or PromptHint is sent, because v1 would never answer.

`HostRestartStep` (`Services/SessionHost/`, once per app run, after the reattach) replaces it. This is the one exception to "a host is never killed".

1. A v1 host with live runs and no list on disk: a notice above every tab (`HostRestartNotice`), and nothing else until **Continue**. A v1 host with no live run is replaced quietly.
2. Continue lists the runs of every scope and writes `HostRestartList` (`<app support>/Watchtower/session-host-restart.json`, 0600, through an `O_EXCL` temp file and a rename) **before** any stop.
3. Every run is stopped through `TerminalCenter.stopForHostRestart` (held runs leave `processes` first, so their exit is `closedByApp`) and forgotten. The host is listed again up to `relistRounds` times, because a run may appear meanwhile.
4. SIGTERM goes only to the pid that a fresh Hello v1 confirms (`helloPID`); then the v2 host is started.
5. This scope's rows relaunch one by one (`WorkbenchesViewModel.relaunchAfterHostRestart`) and leave the list. A row with no conversation ends in `showResumeFailure`, never in a silent fresh start. A row whose relaunch could not be read stays (`relaunchIncomplete`).

- Rows of other workspaces relaunch when that workspace launches. Settings → System → Workspace shows how many wait, with **Clear** for a workspace that is gone.
- A list on disk with a v1 host still up means Continue was pressed: the step resumes with no notice. The reattach leaves the list's rows to the step (`runsLeftForReattach`): an exited run of a listed row is forgotten, never adopted, so it is not taken for a natural exit and no cleanup runs on it. The attachment sweep keeps their files.
- A failure before a stop says "Your sessions were not changed"; after it the list stays for **Retry**. An undecodable list is `listUnreadable`: kept, and **Set Aside** renames it to `.corrupt` only on the owner's press.
- Launches are refused while the old runs stop (`launchesHeldForHostRestart`). The daemon start is not held: its hub waits for a v1 host itself; the hub's adoption awaits `hostRestart.waitUntilSettled()`.

## Limits

- No survival across a Mac restart or log-out; `--resume` is the path there.
- While the app is closed hooks still write state and asks, but the app posts no notices.
- The replay is approximate until the agent redraws.
- A second app instance on the same workspace contends for the same runs: the last attach wins, and the loser's row keeps reading running with no Restart.
- A row's other run that ends on its own keeps its bar until the next reattach or close.

## Tests

The v2 host's half of PROJ-12 is `internal/sessionhost/deliver_test.go::TestProj12_*` and `prompt_test.go`. The Desktop's own paste guards run on a v1 fake; the other Desktop tests run on a stand-in v2 host (`Tests/FakeHostDelivery.swift`).
