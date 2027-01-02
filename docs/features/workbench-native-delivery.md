# Workbench: native session delivery

Watchtower's lines for a running agent go through the agent's own input channel instead of the terminal prompt: Claude Code's messaging socket, or Codex's app-server behind `workbench codex-run`. Nothing is typed, so the owner's draft is not touched and no Return is written. A line or run without a channel gets the paste (bracketed paste, settle pause, Return; see [workbench-session-host.md](workbench-session-host.md)).

Spec: `docs/superpowers/specs/2026-12-21-native-session-delivery-design.md`. Contracts: PROJ-12, PROJ-16, PROJ-23 ([inventory](../inventory/workbench.md)), REVIEW-04 ([inventory](../inventory/review.md)). How a new agent gets a route: [adding-a-harness.md](adding-a-harness.md).

## Registering a channel

Code: `internal/sessionhost/native.go`, `cmd/workbench_register_route.go`.

- The host adds `WATCHTOWER_RUN_TOKEN` (32 random bytes in hex, new per run) and `WATCHTOWER_RUN_HOST_SOCKET` (its own listener) to every agent launch. The second is not `WATCHTOWER_SESSION_HOST_SOCKET`, which changes the CLI's behaviour.
- The frame `RegisterRoute` (0x0E) carries `run_token`, `kind` (`Caps.NativeRoute`: `claude_socket` or `codex_appserver`), `socket`, `secret`, `conversation`, `transcript` and, for Codex, `revision`.
- For Claude only the SessionStart hook of the row's own conversation registers. A nested `claude -p` inherits the token but not the row. The last registration replaces the earlier one.
- Within a run the socket never changes: a registration that names another socket is refused `bad_route`.
- The address lives only in the host's memory, never in the database, a file, a log or an error.
- `RouteThread` (0x0F, feature `route_thread`) asks, with the token, which thread the relay registered for a run.
- The host announces `native_line` in `HelloOK`. A client sets `DeliverReq.allow_native` only on such a host; an older host or client pastes.

## `Deliver` with `allow_native`

Code: `internal/sessionhost/deliver.go`. Order of the checks:

1. The right run and `submit_if` (the hooks reported this run).
2. No route, a route that is off, or a registered conversation that is not `DeliverReq.conversation` (the row's): paste.
3. A permission dialog is up: `held_dialog`, nothing written.
4. One native send per run at a time. A second waits at most 5 s, then `held` `native_busy`.
5. The caller's fresh re-check runs once right before the write, at most 5 s. Refused or silent: `held`, nothing written.
6. `Send` on the checked address.

Results of the send:

- **Confirmed**: `submitted`.
- **No byte written** (`nativeNotSent`, logged as `native_not_sent` with a reason code such as `dial_refused` or `turn_refused`, never text or a token): paste. A permission dialog that the paste finds under its lock holds it (`held_dialog`), whatever `hold_if_prompt_text` says.
- **Written but unconfirmed**: `unknown`. The line is never pasted and never sent again, and the route is off for the run.
- **Refused after 10 s from the request**: `held` `native_slow`, and the route stays off for the run, because the paste no longer fits its own waits. A held peer message goes back to the queue, so a later message to the same session can reach it first.

The longest host time is `HostLongestNative` (5 s turn, 5 s re-check, 15 s confirmation); the app waits 30 s. `testdata/native_limits.json` pins the shared value in Go and Swift.

A route comes back only on a late confirmation, which the host asks for before the next line (`LateConfirmed()`): Claude's transcript shows the line late, or Codex's answer arrives on the connection kept open. A re-registration never turns it on (`TestReRegistrationKeepsASwitchedOffRouteOff`).

## Claude

Code: `internal/harness/claude/line_route.go`.

- The host writes `{"type":"auth","token":…}` and `{"type":"user","message":{"role":"user","content":<line>}}` to `CLAUDE_CODE_MESSAGING_SOCKET`.
- The socket answers nothing. The host confirms from the transcript, read from the size noted before the send: a `queue-operation` `enqueue` whose content is the line, a `user` record with `isMeta` and a peer `origin` that contains it, or a `queued_command` attachment. Limit 15 s.
- The socket does **not** refuse a stale or wrong token: it accepts the line and nothing confirms it. The result is `unknown` after 15 s. A line that Claude drops (refused in settings, rate limit) ends the same way.

## Codex

Code: `internal/harness/codex/line_route.go`.

- The host connects to the registered address, calls `initialize`, then `turn/start` with the registered thread and a unique `clientUserMessageId`. A returned turn id confirms.
- Limit 10 s. With no answer the result is `unknown`, and the host keeps the connection to read a late answer until it comes, the connection breaks or the run ends.
- The host never answers an approval request on any connection. The screen shows the dialog and takes the answer.

## Callers

- **Daemon deliverer** (`internal/sessionmsg/delivery`): one goroutine per recipient, so a slow session does not hold another. The table `goesNative` decides: peer message, finish line, failure line and the deliverer's own notice go native; goal-chat lines, owner-chat lines and any unknown kind paste.
- An `unknown` line fails its row at once with the exact text for the sender ("may have arrived", never "no session"). A finish line gives a live parent one notice. A line that never left the daemon (the dial failed) goes back to the queue.
- **Ask answers**: `owner_asks.line_unknown` marks an answered ask whose line may not have arrived. The hub echoes it, the app and the phone show it, Watchman's journal records it (`TestUnknownAnswerMarksTheAsk`). A lost paste stays `no_session` (`TestAnswerer_DeliverLineUnsure`).
- **Desktop** `SessionLineDelivery`: `allow_native` for the ask, review, spec-review and spec-review-question line keys (`LineKey.goesNative`, `testGoesNativeForEveryLineKey`). Never for the phone's input, Watchman's correction or Workchat lines (Go: `TestPhoneLinesNeverGoNative`).
- The session feed shows a native line as a peer entry, never as the owner's words ([session-chat-feed.md](session-chat-feed.md)).

## The Codex relay: `workbench codex-run`

Plain Codex has no channel, so `CodexLaunchArgs` starts a Workbench Codex session as `watchtower workbench codex-run -- <codex> <flags> [resume <id>] [-- <prompt>]` (`PathPrepend` stays codex's folder, for the npm shim's node). It starts `codex app-server --listen unix://<link>` and the normal screen with `--remote`. Code: `internal/harness/codex/codexrun`.

The Codex hook never registers an address; the relay is the only writer of the route.

- **Sockets**, in the per-user 0700 socket folder: the app-server's link `cx-<hex>`, the relay socket `cx-<hex>-r` (named by the screen's `--remote`), the gate `cx-<hex>-g` and the registered link `cx-<hex>-n` to the gate. The sweep at start removes only these names, older than 1 minute, whose socket no longer accepts. Empty `.lock` files may stay.
- **Connections.** The relay keeps its socket open for the run. The first connection is the screen's. A later one is relayed only from the same process (`LOCAL_PEERPID`), because the in-screen `/resume` picker opens a second connection (`initialize`, `thread/list`). Each gets its own app-server connection. A connection from any other process is closed.
- **Thread requests.** The relay reads `thread/start`, `thread/resume` and `thread/fork`. A non-ephemeral one registers the thread "" before it is forwarded, so lines paste while the screen switches; its non-error reply registers the new thread.
- **Revisions, one writer.** Each value has a higher `revision`; the host drops an older one. One goroutine, the drain, writes the route. It sends a failed value again with back-off (250 ms, doubling to 5 s) unless a newer value came or the host refused it for good (`ErrRefused`, from a host error other than `unknown_run`). A request waits at most 2 s for the host to take its ""; then the `-n` link is removed and the request goes on, so the host cannot dial and pastes until a registration is taken.
- **The gate.** The host's connection goes through the gate, not to the app-server. It forwards `initialize`/`initialized`, and a `turn/start` only for the thread that the screen shows and the host holds. One lock, which a screen thread request also takes, is held until the app-server's reply, so a turn is never taken after the screen's `/new`. Anything else is refused: a wrong `turn/start` gets JSON-RPC error -32001, which the host reads as "not sent".
- **Gate bound** 1.5 s. No answer within it ends the gate and closes both connections (`TestRelayGateFailures`), so the host reads `unknown` at once. On purpose: the order against the screen's switch wins over a late confirmation.
- **`codex-run.log`** in the socket folder takes the gate's lines, because nothing may print under the screen. It rotates at 1 MB with a non-blocking flock of `<path>.lock`; a line that finds the lock busy is dropped. A line carries a fixed category or "status N", never peer text (`TestRelayGateLogsNoPeerText`).

### The row follows the screen

- `/new`, `/clear` and `/fork` run SessionStart with a new id only at the next prompt. The hook's `startup` (after `/new`) moves the row when its id equals `RouteThread`. A line sent before that prompt is pasted and becomes the thread's first prompt.
- An in-screen `/resume` runs no SessionStart. The Codex `UserPromptSubmit` hook under `codex-run` then moves the row when its id differs from the row's and equals the route thread, in one transaction (`db.WithAgentStartTx`), asking the host at most 300 ms (`promptRouteWait`). Tests: `TestCodexPromptMovesTheRowToTheRouteThread`, `TestCodexPromptRouteWait`, `TestCodexPromptMoveIsOneTransaction`.
- A nested `codex exec` has another id and moves nothing. With no answer from the host the row stays.

### The guard

On macOS `codex-run` starts a guard right after the app-server, before the socket opens: the same binary as `workbench codex-run --codex-run-guard <app-server pid>` (hidden), in the same process group, holding the read end of a pipe whose only write end `codex-run` keeps.

- **Why:** an app-server takes a hang-up as "finish the running turn, then exit", so after a SIGKILL of `codex-run` it would go on for as long as the turn lasts.
- It ignores SIGHUP, SIGINT, SIGTERM and SIGQUIT and waits in one kqueue for the app-server's exit and the pipe's end. It says `ready` first. Without that within 5 s `codex-run` stops the app-server and runs plain Codex.
- When the pipe ends it sends SIGTERM, a second SIGTERM after 200 ms and SIGKILL 2 s later, and exits as soon as the app-server has. `codex-run`'s own stop does the same, then reaps the guard.
- One goroutine owns the kqueue and reads it again right before every kill, so a reported exit is never signalled. A pid reused between that read and the kill would get the signal.
- **npm shim** (a Node without `process.execve` stays as a parent and passes on only the first signal): `codex-run` names the process that answers on the socket over the pipe, and the second SIGTERM and the SIGKILL go to it first while it is still that process's child. After a hang-up of the whole group the shim has spent its one pass, so a running turn ends by SIGKILL.
- The guard keeps the pipe's `*os.File` alive for its whole watch: a collected file would close fd 3 and drop the watch.
- Left open: a kill of `codex-run` between the app-server's start and the guard's start, and an app-server behind a shim before its socket answers.

### Failures

- The relay cannot open its socket, the guard does not start, or the system is not macOS: plain Codex, lines paste.
- A forward fails: the screen stops, `codex-run` prints one line and exits 1. The session can be resumed.
- All retries of a registration fail: the route stays unknown and lines paste.

### How Codex behaves here

- SessionStart comes with the first prompt, not when the screen opens.
- The sandbox modes `read-only` and `workspace-write` cannot `connect` to any of these sockets, also with network access on. `danger-full-access` can; the relay then closes the connection of a foreign process.
- Ctrl-C in a turn stops the turn only. At an idle prompt it quits with exit code 0. Codex may print a `codex --remote … resume` hint whose socket is already gone.
- After a SIGKILL of `codex-run`, a shell command of the turn goes on, as with a killed plain Codex.
- A session uses two more processes: the app-server (about 100 MB) and the guard.

## Limits

- A session started before the variables existed changes only after a restart.
- The agent picker of the Codex screen is not checked live.
- The Claude `user` line on the socket is not in its public schema. A change shows as one `unknown` per run, then pastes.
- Claude may take a line without acting on it, as with the paste.

## Tests

- The codex-run, guard and shim process tests are macOS-only (`guard_darwin.go`, `relay_peer_darwin_test.go`). CI's Linux job runs none of them, so the local gate runs `go test -race ./internal/harness/codex/codexrun` and the codex-run tests of `./cmd` (`-run CodexRun`) on macOS.
- `internal/sessionhost` `TestCodexLineFollowsTheScreensThread` joins a fake screen, the real relay and the real host.
