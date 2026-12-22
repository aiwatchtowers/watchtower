# Native delivery into a running agent session

Status: approved (ask #2876). Target #3436.

## Intent

Watchtower puts a line into a running agent session (an agent's message, "Ask #N answered", "Sub-session finished") by pasting it into the terminal prompt and pressing Return. The prompt is also where the owner types. So a half-typed draft blocks every such line, and a mistake in the "is the prompt empty" model corrupts the draft.

Claude Code and Codex both have their own input channel beside the terminal. This design sends Watchtower's lines there. The owner's draft no longer matters: the line arrives, and the draft stays as it was.

### Goals

1. A line reaches a running Claude or Codex session while the prompt holds a draft, and the draft is untouched.
2. A line is never sent twice, also when it is unclear whether it arrived.
3. Where the new channel is missing or fails to open, delivery works as it does today.
4. Each harness has its own delivery route behind one interface, so OpenCode and later ones add a route and change nothing else.

### Non-goals

- The owner's own words (phone, Workchat, goal chat) do not move in this version. See "Which lines go native".
- No draft parking (cut the draft, paste the line, put the draft back).
- No OpenCode, Copilot, Gemini or Qwen route here. OpenCode is added with its harness branch.
- No change for sessions already open: they move after a restart.
- No new setting and no new screen.

## Decisions

The owner picked the option "Native input: Claude + Codex" in ask #2871 and added no words of their own. The rows marked "ask #2871, option text" are what the summary of that ask said the option includes.

| Decision | Source |
|---|---|
| Use the harness's own input channel for Claude and Codex | ask #2871, the owner's pick |
| It carries agent messages, ask answers and service lines | ask #2871, option text |
| The owner's words from the phone into Claude stay on the paste; a Claude mod is a possible second step | ask #2871, option text |
| No channel, or it did not open: today's paste | ask #2871, option text |
| Unclear whether it arrived: never send again, report it | ask #2871, option text |
| Draft parking (ask #2869) is not built | ask #2871, option text |
| Open sessions move after a restart; OpenCode comes with its harness branch | ask #2871, option text |
| No code before this spec is approved | conversation |
| Codex is fixed in this PR: the app-server must not outlive a killed `codex-run`, and the address must follow the thread on the screen (`/new`, `/clear`, `/resume`) | ask #2893, the owner's pick |
| If the repeated live check of Codex fails, the owner is asked what to do before the PR, not only told | ask #2899, the owner's comment |

**What today's paste does beside a draft.** The option text said that the paste waits for an empty prompt. That is true for agent messages. An ask, review or spec-review line does not wait: it is pasted next to the draft and left without a Return (PROJ-12). This design does not change that, so on the paste route the two texts still end up in one prompt.

My calls, open to correction in this review:

- **C1.** The route lives in the session host, not in the daemon and the app separately.
- **C2.** Watchman's own lines ("Watchman: …") stay on the paste. They tell the session what to do, and Claude labels every native line "from another Claude session, not your user", which weakens an instruction. The price: a draft can still hold Watchman's lines. The answers and review rounds that Watchman gives in the owner's place are not such lines: they are the same pointers as the owner's (section 7) and go native.
- **C3.** After one unconfirmed send, that run uses the paste, until a late confirmation comes or the session is restarted. For Claude the host finds it in the transcript. For Codex it can come only while the connection of that send is still open; if the connection broke, the run stays on the paste, and a draft can hold its lines again.
- **C4.** A permission dialog still holds a native line, although both agents accepted one safely in the probes. This keeps PROJ-12/16/23 intact.
- **C5.** If the Codex app-server dies during work, the Codex session stops and has to be resumed. Today there is no such point of failure; it is the price of the Codex route.
- **C6.** One new column, `owner_asks.line_unknown`. The phone gets the ask's record again when it changes, and it cannot get a second echo for an answer that was already applied.

## Approaches

| | Approach | Trade-off |
|---|---|---|
| **A (chosen)** | Each harness's own channel: Claude's messaging socket, Codex's app-server | The draft is irrelevant. One route per harness; the Codex app-server is labelled experimental |
| B | Keep the paste; cut the owner's draft before it and restore it after | Works for any harness, but guesses the prompt's content, and a failure in the middle loses the draft |
| C | A Claude mod that submits as the user | Claude only, needs a trusted folder, can be blocked by an organisation, and waits for the end of the turn |

Inside A, the route could be opened by each caller (the daemon in Go, the app in Swift) or by the session host. The host wins: both callers already end in its `Deliver`, so there is one implementation, no Swift twin, and the session's secret stays in one process.

## What was checked

Live probes with disposable sessions, on a loaded Mac, each with text in the prompt:

| Case | Claude Code 2.1.353 (socket) | Codex 0.166.0 (app-server) |
|---|---|---|
| Idle, multi-line draft | Answered, draft intact | Answered, draft intact |
| Agent busy, draft | Taken into the running turn, draft intact | Shown and steered into the turn, draft intact |
| Permission dialog open | Dialog untouched, line queued | Dialog untouched, line queued |
| Acknowledgement | None on the socket; the transcript shows it | `turn/start` returns a turn id |
| `UserPromptSubmit` hook for a line, with a draft | Runs when the agent takes the line (2–10 s) | Runs when the agent takes the line (5–8 s) |
| First prompt on launch, session hooks and MCP servers | As today | Work; both run in the app-server's environment |
| Resume of a conversation | As today | The conversation and the MCP servers come back; the session hook was not seen (below) |

Not proven: in one of three busy Claude cases the model did not act on the line although it had received it. "Delivered" therefore means "the agent has it", as today, and not "the agent acted on it". For Codex the busy case was seen up to the line's arrival in the turn.

Two Codex facts for the build:

- **Hook trust.** In the probe the hooks had no stored trust, so on resume Codex showed its "Hooks need review" question and did not run them. Watchtower's installer stores that trust. Whether Codex accepts the stored trust for hooks that run in an app-server is **not checked**. It is the first step of Task 5. If Codex would show the question to an owner who does not see it today, Codex stays on plain start and paste, and the owner is asked.
- **Permission flags.** `codex resume --remote` refuses permission overrides on its command line. Watchtower passes none.

## Design

### Overview

```
daemon (messages) ─┐
app (ask answers) ─┼─► session host Deliver ─► native route? ─ yes ─► Claude socket / Codex app-server
hub (ask answers) ─┘                            │
                                                no ─► paste + Return (unchanged)
```

### 1. The route interface

`internal/sessionhost/native.go`:

```go
// lineRoute delivers one line to a running agent outside its terminal.
type lineRoute interface {
    // Send writes to the address `to`, the one the host checked under the session's
    // lock, never to one it reads again. It returns nativeSent, nativeNotSent (no byte
    // of the line was written) or nativeUnknown.
    Send(ctx context.Context, to RegisterRouteMsg, text string) nativeResult
    // LateConfirmed reports, once, that the line of a Send that ended `nativeUnknown`
    // reached the agent after all. The host asks it before the next line (R12).
    LateConfirmed() bool
}
```

Two implementations: `claudeRoute` and `codexRoute`. The address a route writes to has these writers, and no other: the registration (section 2: the Claude hook, `codex-run` for Codex), the host's switch-off after `unknown` or a slow refusal, and the late confirmation. The section "Writers and races" says who wins. A harness without one always takes the paste. `sessionagent.Caps` gets a field naming the route kind (`""`, `claude_socket`, `codex_appserver`), so a new harness declares it in its adapter.

### 2. Registering a session's channel

The host adds one environment variable to every agent launch: `WATCHTOWER_RUN_TOKEN`, 32 random bytes in hex, new for each run. A new host frame `RegisterRoute` carries:

| Field | Claude | Codex |
|---|---|---|
| `run_token` | yes | yes |
| `socket` | `CLAUDE_CODE_MESSAGING_SOCKET` | the app-server socket (section 4) |
| `secret` | `CLAUDE_CODE_MESSAGING_TOKEN` | — |
| `conversation` | the hook's `session_id` | the thread the screen opened, as `codex-run` saw it (section 4); empty while the screen switches |
| `revision` | 0 | the relay's counter, one higher for each value it sends; the host drops a value older than the one it holds |

Both kinds carry `conversation` (R9), and `DeliverReq` carries the row's conversation id too: the host sends a line natively only when the two are equal and non-empty, otherwise it pastes. Without this a registration that failed after `/clear` would leave the old address, and a Codex line would be confirmed into the old thread.
| `transcript` | the hook's `transcript_path` | — |

Our existing SessionStart hook (`workbench brief`) sends it. Rules:

- **Whose hook.** Only the hook of the row's own conversation registers. The rule that keeps a nested `claude -p` from taking the row (`planSessionStart`) decides this too. A nested run inherits the run token, so the token alone is not enough.
- **Which run.** The token finds the run. A late hook of an earlier run has an old token and is refused.
- **Re-registering.** `/clear`, a compaction and a resume run the hook again. The last registration replaces the earlier one, in one step under the session's lock. Within one run the socket never changes (R10): a registration that names another socket is refused (`bad_route`), because a nested `claude --resume` moves the row and would otherwise take the parent's lines.
- **The host's own socket.** The host tells its child its listener in `WATCHTOWER_RUN_HOST_SOCKET` (R11), not in `WATCHTOWER_SESSION_HOST_SOCKET`, which changes the CLI's behaviour. The hook and `codex-run` dial only that.
- **Codex: `codex-run` writes the address, the hook keeps the row.** The Codex hook fires only at the next prompt, and `/new` gives it the source `startup`, which today never moves the row. So a hook's address can name a thread the screen no longer shows, and after `/new` the row would keep the old conversation for the rest of the run. Under `codex-run` (the hook sees `WATCHTOWER_CODEX_SOCKET` in its environment):
  - `codex-run` is the only writer of the address (section 4). It writes nothing to the database.
  - The hook never registers a Codex address, under `codex-run` or not (P1): the relay is the only writer, and plain Codex has no route and always pastes. The hook still makes every write it makes today, and only it: the row's conversation, the run's mark, the transcript path and the clearing of the watch issue (`applyCodexSessionStart`).
  - One rule is added to the hook: a `startup` whose id differs from the row's moves the row, like `clear`, when that id is the thread `codex-run` registered for this run. The hook asks the host for it with its run token (a new frame `RouteThread`, answered from the host's memory, inside the hook's 1 s wait). A nested `codex exec` has another id, so it still moves nothing. If the host does not answer, the start is handled as today.
  - Plain Codex keeps today's hook, which registers nothing.
  - An in-screen `/resume` runs no SessionStart. The first prompt's `UserPromptSubmit` hook then moves the row, under the same rule: when its id differs from the row's and equals the route thread, in one transaction (`db.WithAgentStartTx`), waiting at most 300 ms for the host (P32; a prompt asks only when the ids differ).

  The host's rule then decides: a line goes native only when the registered thread equals the row's conversation, otherwise it is pasted. So after `/new`, `/clear` or `/resume`, lines are pasted until the next prompt moves the row, and go native after it. This window is a known limit, not a regression: today every line is pasted. A line that arrives while the owner types the first prompt of the new thread waits behind the draft, as today, and goes native as soon as that prompt is sent. Closing the window would mean sending into a thread that is not the row's conversation, which breaks R9 (the message's conversation must be the registered one), so it is not done.
- **A Codex thread that is not the row's own.** `codex-run` reports only the screen's own threads: the requests it reads come from the screen's connection, and a nested `codex exec` has its own app-server and no `codex-run`. The run token still has to match.
- **Where it is kept.** Only in the host's memory, for as long as the run lives. Never in the database, a file, a log or an error text.
- **The socket.** The host connects only to a unix socket owned by the same user, checked with `lstat` before each connection. A symlink is refused, with one exception: Codex makes its `--listen` path a symlink to a socket in its own 0700 folder. For Codex the host resolves the link once per connection, makes the same check on the resolved path and connects to that path.
- **Failure.** The hook waits at most 1 s for the host. Any failure is logged as a code, and the session brief is printed as today. The session then uses the paste.

### 3. Claude Code

The host opens the socket and writes two JSON lines: `{"type":"auth","token":…}` and `{"type":"user","message":{"role":"user","content":<line>}}`.

The socket gives no answer, so the host confirms from the transcript. It notes the transcript's size before the send and reads only what is appended after it. The line is confirmed by whichever comes first:

- a `queue-operation` record with `operation: "enqueue"` whose `content` equals the line (agent busy);
- a `user` record with `isMeta: true` and a peer `origin` whose text contains the line (agent idle);
- a `queued_command` attachment whose `prompt` equals the line.

The limit is 15 s; in the probes the slowest took about 7 s on a loaded Mac. No confirmation by then gives `unknown`. This also covers `crossSessionInbound: refuse` in someone's settings, which a sender cannot see.

If `/clear` moves the session to a new transcript during the wait, the host checks the new file from its start as well.

### 4. Codex

A Codex terminal starts today as `codex <flags> [resume <id>] [-- <prompt>]`. `CodexLaunchArgs` will return the Watchtower binary instead, with `workbench codex-run -- <codex> <flags>` in front. The launch script and its Swift twin do not change.

`workbench codex-run`:

1. Starts `codex app-server --listen unix://<socket> <the same -c flags>`. The socket is in a per-user folder with mode 0700, chosen by the rule the session host uses for its own socket, and its name is short and random. Codex makes that path a symlink to its own socket (section 2).
2. Waits until the socket accepts a connection, at most 10 s.
3. Starts a **guard** (below), then opens its own **relay socket** in the same folder and starts the normal Codex screen on the same terminal with `--remote unix://<relay socket>`, the update check off, and the resume id or first prompt. The MCP and hook flags go only to the app-server, which runs both.
4. When the screen exits, stops the app-server, removes the links and the sockets behind them, and exits with the screen's code.

**The relay.** `codex-run` forwards every message between the screen and the app-server unchanged, in both directions. It reads only the screen's `thread/start`, `thread/resume` and `thread/fork` requests and their replies:

- When it forwards such a request, it registers an empty thread. From then on the host pastes.
- When the reply names a thread that is not ephemeral, it registers that thread (section 2). The screen's own title helpers open ephemeral threads, and those are skipped.
- A reply with an error, or none before the screen's connection ends, leaves the address empty.
- Registration runs off the relay's path, so a slow host never delays the screen. Registrations are sent in order, and only the newest is kept.

Checked live with Codex 0.166.0. The screen opens a new thread about 1 s after `/new` or `/clear`, before any prompt. A line sent to the thread the relay reported showed on the screen after `/new`, `/clear` and `/resume`. A line sent to the old thread after `/new` was accepted and never shown: that is the bug this fixes. No message of the protocol names the thread a given connection has open, and `thread/started` is not sent on `/resume`, so a second connection that only listens could not do this.

If the relay breaks (it cannot accept the screen, or a forward fails), the screen loses its server, as when the app-server dies: `codex-run` stops the screen, reports it on the terminal and exits with an error. If the relay socket cannot be opened, `codex-run` stops the app-server and starts plain Codex, so lines are pasted.

**The guard.** On a hang-up, the app-server only starts a drain that waits for the running turn; only a second SIGTERM or SIGINT ends it at once. Codex has no option to exit with its parent, and macOS has no parent-death signal. So `codex-run` starts a guard: `codex-run` re-executes itself in a hidden guard mode and holds the only write end of a pipe whose read end the guard has.

- The guard ignores SIGHUP, SIGINT, SIGTERM and SIGQUIT. It waits in one kqueue for the app-server's exit (`EVFILT_PROC`, `NOTE_EXIT`) and for the end of the pipe.
- If the app-server exits first, the guard exits. That check comes first on every wakeup, so a reused pid is never signalled.
- At the end of the pipe (`codex-run` is gone, even by SIGKILL), it sends SIGTERM, a second SIGTERM 200 ms later, and SIGKILL 2 s after that, then exits.
- If the guard does not start, `codex-run` stops the app-server and starts plain Codex.
- kqueue is macOS only; on another system `codex-run` runs plain Codex.

Checked live: a SIGKILL of `codex-run` during a turn left the app-server alive and accepting for over 150 s without the guard. With the guard, it was gone in 0.4–1.1 s in three runs, one with the real screen, and its link was removed. With a single SIGTERM it needed the SIGKILL and left the socket.

A `codex-run` killed with SIGKILL leaves the link and the socket. The next `codex-run` removes such leftovers: only its own `cx-` names, older than 1 minute, whose socket no longer accepts.

**The relay's log.** Lines about the gate go to `codex-run.log` in the socket folder (nothing may print under the screen). It rotates at 1 MB, with a non-blocking flock of `<path>.lock`: a line that finds the lock busy is dropped. A line carries a fixed category or "status N", never the text of a line or of a peer.

**Platforms.** The `codex-run` process tests (the run, the guard, the shim) are macOS-only; CI's Linux job runs none of them, so the gate for them is the local macOS run.

If the app-server dies during the session, `codex-run` stops the screen and prints on the owner's terminal the server's exit code or signal and the last 4 KiB of its output. Nothing of it goes into a Watchtower log.

If step 1 or 2 fails, it starts plain Codex exactly as today, and lines go by paste.

The app-server gets `WATCHTOWER_CODEX_SOCKET` in its environment. Hooks run as its children; the variable tells the SessionStart hook that `codex-run` owns the address (section 2).

**The gate.** The host does not connect to the app-server. The address `codex-run` registers is a link `cx-<hex>-n` to a **gate** socket `cx-<hex>-g`, which the relay owns, and the gate forwards to the app-server (decision #452). It passes `initialize` and `initialized`, and a `turn/start` only for the thread the screen shows and the host holds: it checks that and writes the request, and waits for the app-server's answer, under one lock that a screen's thread request also takes, so the app-server has taken the turn before it can see the screen's next `/new`. The bound is 1.5 s for the handshake, each write and, for a `turn/start`, the write and the answer together. A reply after the bound gives `unknown` (the order against the screen's switch wins over a late confirmation, P30); any other `turn/start`, or a thread that is not the shown one, is answered with an error of code -32001, which the host reads as a line that was not sent, and anything else the host sends goes nowhere. When the host may hold a thread the screen left, the relay removes the `-n` link, so the host cannot dial and pastes.

**Relay details.** The relay keeps its socket open for the whole run. Its first connection is the screen's; it relays a later connection only from the same process (`LOCAL_PEERPID`), which is the `/resume` picker's second `--remote` connection (`initialize`, `thread/list`), each with its own app-server connection. Thread requests carry revisions: one goroutine, the drain, is the only writer of the route; each value it sends has a higher revision; a failed value is sent again with back-off per revision (250 ms, doubling to 5 s) unless a newer value came or the host refused it for good (`ErrRefused`). A thread request is held until the host has taken its empty registration, at most 2 s; then the `-n` link is removed and the request goes on, so lines are pasted until a registration is taken.

To send, the host connects to the address (the gate), calls `initialize`, then `turn/start` with the thread id that `codex-run` registered and a unique `clientUserMessageId`. A returned turn id is the confirmation, and the host then closes the connection. The limit is 10 s. With no answer by then the result is `unknown`, and the host keeps that one connection open, to read a late answer, until the answer comes, the connection breaks or the run ends. The host never answers an approval request that reaches it on any connection. Task 5 checks live that an open second connection does not take an approval away from the Codex screen; if it does, the host closes the connection at the limit and a Codex run stays on the paste after an `unknown`.

**No process is left behind.** The host sends SIGKILL to the group only while its direct child is still running (`session.stop`). So `codex-run` must not exit before its children:

- On SIGHUP, SIGTERM or the screen's exit it passes the signal on to the screen, sends the app-server SIGTERM twice 200 ms apart, waits up to 2 s in all, sends SIGKILL to what is left, reaps the screen, the app-server and the guard, and only then exits. This fits in the host's 3 s grace.
- If the 3 s run out first, `codex-run` is still alive, so the host's own SIGKILL reaches the whole group. The app-server stays in that group.
- If `codex-run` itself is killed with SIGKILL, it cannot clean up. The screen ends with the hang-up. The app-server would finish its running turn first; the guard ends it. If the guard is killed too (the host's group SIGKILL), the app-server is in the same group and dies with it. If only the guard was killed earlier, a later SIGKILL of `codex-run` during a turn leaves the app-server until that turn ends, as today; nothing is sent to it, because its run is gone.

### 5. `Deliver` in the host

`DeliverReq` gets `allow_native`. The host announces the feature `native_line` in `HelloOK`; a client does not set the field on a host without it. An old client never sets it and never sees the new outcome.

With `allow_native`, in this order:

1. The right run, as today. Another run → `no_session`.
2. `submit_if` is false (the hooks have not reported this run) → the paste route, as today: pasted and left without a Return. The native route is never used for a run nobody vouches for.
3. No route, or the route is switched off → paste.
4. A permission dialog is up → `held`, nothing written.
5. Another native send to this run is in progress → wait for it at most 5 s, then `held` with reason `native_busy`. Every caller already tries a held line again. Owner-typed keys and pastes do not wait.
6. The caller's fresh re-check, the one that today comes between the paste and the Return, runs once right before the write, at most 5 s. It refuses or does not answer → `held`, nothing written.
7. `Send`:

| Result | Outcome to the caller | Then |
|---|---|---|
| Confirmed | `submitted` | Done |
| No byte of the line was written (socket gone, connection or `auth` refused, Codex refused the request) | — | Paste, with today's rules |
| The line was written, no confirmation | `unknown` (new) | Never pasted; the route is off for this run (C3) |

The empty-prompt check applies only to the paste.

A connection that breaks, or a caller's own limit that runs out, after a request with `allow_native` went out is `unknown` for the caller too: never "no session", and never "press Return".

**The route comes back after a late confirmation.** The two harnesses differ:

- Claude: the host remembers the unconfirmed line and its place in the transcript. Before the next native-capable line it looks there once more. If the line is there, the route is on again.
- Codex: the host has no transcript. A late answer to the same `turn/start`, a turn id or a refusal, on the connection kept open (section 4) turns the route on again. If that connection breaks first, the route stays off until the session is restarted.

In both cases the first line is not sent again, and its caller is not told a second time.

**Time limits.** Two ways can be long:

- Native to the end: 5 s (turn) + 5 s (re-check) + 15 s (confirmation) = 25 s.
- Refused, then the paste: the paste needs up to 10 s of its own (pause and re-check, 5 s each). So the host starts it only when at most 10 s have passed since the request came. After that the outcome is `held` with reason `native_slow`, nothing is written, and the route is switched off for this run, so that the caller's next try goes straight to the paste. This way takes at most 20 s. A route switched off for this reason comes back only with a restart.

The app gives up on a delivery after 15 s today (`SessionHostClient.deliverTimeout`); for a request with `allow_native` it waits 30 s. The hub's handler answers the phone after 30 s (`handlers.DefaultTimeout`), and its own check before the request can take 5 s of them. In that corner the phone shows the existing "Your tower did not finish this answer in time" text, while the work runs to its end as today. The deliverer has no limit of its own. The host's longest time and the app's limit are pinned by one shared test value, so that neither can change alone.

### 6. Callers

| Caller | On `unknown` |
|---|---|
| Message deliverer (`internal/sessionmsg/delivery`) | Row `failed`, reason `delivery_unknown`; the sender gets a new line (below), because the existing one says that the session stopped, and here it is alive. A sub-session's finish or start-failure line has no sender to tell: its **recipient**, the parent, gets a notice (below) |
| Ask answers in Go (`internal/askanswer`, used by the hub for the phone and by Watchman), and Watchman's review rounds | A new delivery value `unknown`, kept and echoed like the others. It must not become `no_session`: today `unsure` is dropped on this way, and the phone would say "No session is running" about a live session |
| Watchman's journal in the app | A new text for `unknown` (below). Today every value but `no_session` reads "Answered in the session" |
| The phone | A new text for `unknown` (below). A phone without this change shows its plain "saved" line for a value it does not know |
| Ask answers, review and spec-review lines in the app (`SessionLineDelivery`) | A new result `unknown` beside `typed`. It must not become `typed`, which tells the owner to press Return on a line that is not in the prompt. No automatic retry |

**Texts.** No new control or layout: the existing delivery line under an ask or a review round shows another text.

- App: "May not have reached the session. The answer is saved." For a review: "May not have reached the session. The review is saved."
- Phone: "May not have reached the session — the answer is saved on the tower".
- Watchman's journal: "may not have reached the session".
- To the sender of a message: `[Message to #N not delivered: delivery_unknown: the session did not confirm it; it may have arrived]`. The existing `DeliveryUnknownLine` stays for a run that ended after the paste.
- To the parent of a sub-session: `[A line about sub-session #N may not have reached you: read its state with list_sessions, include_stopped: true]`.

**A held line's outcome.** An answer or a round line can be held first and end `unknown` on a later try. Today the outcome of that try is only logged in Go, so the journal and the phone would keep the first value. Every final outcome of a held line is recorded:

- Watchman's journal: the item's `delivery` goes from `held` to the outcome. While it is still `held`, the journal reads "Answered, waiting to reach the session" ("Reviewed, …" for a review round). This holds only for an answer, an approval or a request for changes. A parked review also has a `delivery`, for the line that tells the session about the parking; the journal keeps showing why it was parked.
- After a daemon restart: a held answer is loaded again and goes on waiting. A held round line lives in memory only and is not sent again, as today; the round is saved, and the brief of the session's next run lists it. So at start the daemon settles every such item that nothing will retry: the agent read the answer or the round → it arrived; not read → "may not have reached the session". An answer whose retry was cut off by the restart is not sent again and counts as `unknown`, on the phone too.
- The phone: an echo that said `applied` is final and cannot be sent again. Instead the ask gets a mark, `owner_asks.line_unknown`, and the ask's record carries it to the phone. The phone shows the text for `unknown` while the ask is `answered`; when the agent reads the answer, the ask is `delivered` and the text goes away.
- The app already shows the outcome of each retry; it only needs the new text.

**The parent's notice.** Today a finish line with an unknown fate is only logged, so the parent could wait for ever. The notice is a new row (`failure`, marked as the deliverer's notice) and not the lost line again: it repeats no content, so a parent that did get the line reads one extra pointer. It is written for an `unknown`, for a finish line left `delivering` by a daemon restart, and for a delivery call that failed after the request went out. It takes the route that is open at that moment. After an `unknown` that is the paste, so the notice can wait for a draft. If the notice itself is `unknown`, that is only logged, so there is no chain. A parent whose run ended after a paste (`LostAfterPaste`) is handled as today.

**The message queue.** The deliverer handles its rows one after another and waits for each delivery, so one slow confirmation would hold the messages to every other session. It will group the rows by recipient and run the groups in parallel; inside a group the order stays. A tick still ends when all its groups have ended, so the upkeep step and the prompt-flag step never overlap a delivery. Wakes stay one at a time. The deliverer's own maps (last submit, last hold and the like) get a lock.

This needs a change in the session port too. `sessionstart.Port` holds one connection for `Deliver`, and `Client.Deliver` occupies it to the end, so parallel groups would still queue there, and so would two answers from the phone in the hub. Each `Port.Deliver` will open a connection of its own and close it at the end, as the app already does. A connection that cannot be opened is `ErrDeliverNotSent`, as today: the line certainly did not go out.

The deliverer does not tell this error from the others today: it marks the row `failed`, `delivery_unknown`. It will put such a row back in the queue instead, whatever its kind, and the next tick tries again. Nobody is told, because nothing is lost; the error is logged once per row until it changes. The row's usual lifetime still applies (7 days for a message; a finish line does not expire). Every other error stays final. Ask answers keep today's handling of this error (`no_session`, and the stored answer is in the next brief).

`Warm` still makes sure that a host runs, and closing the port closes the open deliveries. What remains: a message that arrives during a tick waits for that tick, about 7 s in the slowest probe and 25 s at most.

**The app and the hub** must not wait either. In the app a pasted line of a session does not wait for a native send of the same session; native lines keep their order. The hub retries held answers outside the loop that reads the session states, and the daemon outside Watchman's loop, sessions in parallel.

An answered ask is stored before its line is sent, so nothing is lost: until the agent reads it with `get_ask`, the next session brief lists it.

### 7. Which lines go native

| Line | Route | Why |
|---|---|---|
| Agent messages, sub-session finished, failure lines | Native | They are another agent's words already |
| "Ask #N answered", review rounds, spec-review lines, also when Watchman answered or reviewed | Native | Only a pointer. The owner's authority is in what `get_ask` / `get_review` returns |
| Phone input, Workchat, goal chat and its queued messages | Paste | The owner's own words must not be labelled "not your user" |
| Watchman's own lines ("Watchman: …") and corrections | Paste | C2 |

Each caller opts in by line kind. A kind that nobody listed stays on the paste.

### 8. The session feed

Claude writes a native line as a `user` record with `isMeta` or as a peer-origin attachment. The feed parser drops both today, so these messages would vanish from the session's feed. The parser will unwrap peer records and classify the text by the existing markers (agent message, ask answer, Watchtower line). A peer record without a known marker is shown as another agent's line. No peer record is ever the owner's: not as an entry, and not as proof for `owner_quote`.

The same records also matter to `opensUserTurn` (turn order), to `internal/agentlog` (which counts a queued prompt as the owner's) and to `internal/terminal/transcript.go`. Each gets the same rule: a peer record may open a turn, and it is never the owner's words.

Codex writes a native line as an ordinary user message, as it does for a paste, so its feed does not change.

## Failures

| What happens | Result |
|---|---|
| The hook never ran (folder not trusted, `--bare`, old binary) | No route; paste |
| Session host is older than this change | No `native_line`; paste |
| The connection to the session host does not open | Nothing was sent. A message, finish or failure line goes back in the queue and is tried on the next tick; an ask answer is stored, and the brief lists it |
| Session host dies | Its sessions end with it, and the routes with them. A send in progress: the client's call fails after the request went out, which callers already treat as "may have landed" |
| Agent exits before the line is written | `no_session`, as today |
| Agent exits after the line is written | `unknown` |
| Daemon restarts during a send | The row is still `delivering`; at start it becomes `unknown_after_restart`, as today. For a finish line the parent now gets the notice |
| App quits during a send | The ask is stored; the brief lists it |
| Claude drops the line (refused in settings, rate limit) | `unknown` once, then paste for the rest of the run |
| Codex accepts the line, but its answer is late | `unknown`; the route comes back if the answer still comes on the open connection, else paste until a restart |
| The channel refuses slowly (more than 10 s since the request) | `held`, nothing written; the next try is a paste |
| The parent does not confirm a finish line | Row `failed`; the parent gets a notice that points at `list_sessions` |
| Claude takes the line, but the confirmation comes after 15 s | `unknown`; the route comes back at the next line |
| The messaging token is stale or wrong | Not refused within 200 ms, as first assumed: the socket takes the line and nothing confirms it, so the line ends `unknown` after 15 s and the route is off for the run; the line may have arrived and is never sent again |
| Claude changes its transcript format | The same: one `unknown` per run, then paste |
| App-server does not start | Plain Codex; paste |
| App-server dies later | The Codex screen loses its server. `codex-run` reports the lost server and exits with an error, so the session shows as stopped and can be resumed |
| `codex-run` is killed | The screen ends with the hang-up; the guard sends the app-server SIGTERM twice, then SIGKILL; the next `codex-run` sweeps a socket that was left |
| The guard is killed alone | Nothing visible; a later kill of `codex-run` mid-turn leaves the app-server until the turn ends |
| The relay breaks | The screen loses its server: `codex-run` reports it and exits with an error; the session can be resumed |
| The screen switches thread (`/new`, `/clear`, `/resume`, fork) | The address is emptied when the request passes and set to the new thread when the reply passes; meanwhile, and whenever the new thread is not the row's conversation, lines are pasted |
| A registration from `codex-run` fails | That run has no route, or keeps the empty one; paste |
| The hook cannot get `RouteThread` from the host | The start is handled as today: after `/new` the row stays on the old conversation, and lines are pasted until a later switch moves it |
| The app-server ignores the hang-up on a normal stop | `codex-run` kills it before it exits |

## Writers and races

| Data | Writers | Who wins |
|---|---|---|
| A run's route (host memory) | The SessionStart hook (Claude); `codex-run` (Codex under `codex-run`, the only writer there: empty on a switch request, the thread on its reply); the host's switch-off after `unknown` or a slow refusal; the late confirmation | The last registration replaces the address. It never turns a switched-off route on again; only a late confirmation of the `unknown` does |
| The row's conversation (`claude_session_id`) | The app: launch (`--session-id`, `--resume`), "Start fresh" (`resetAgentSession`, which empties it for Codex), its undo (`restoreConversation`), its retry (`reclaimFreshConversation`) and `replaceClaudeSessionID`; the SessionStart hook (Claude and Codex). `codex-run` never writes it | As today: the hook's writes are guarded updates, and the app's run when no agent run is live or before it starts. The new `startup` move takes only the thread the screen opened last, so an older hook cannot take the row back from a newer thread |
| The row's transcript path, run mark and watch issue | The SessionStart hook, as today; "Start fresh" and its undo clear or restore the path | As today; they move with the conversation in the same hook run |
| Lines into one run | Daemon, app, hub, the owner's keyboard | Native sends go one at a time. A paste keeps today's order with other pastes. A native line and a paste may arrive in either order; neither touches the other |
| `session_messages.state` | Only the daemon's deliverer, now one goroutine per recipient | A row belongs to one recipient, so one goroutine; the claim stays a guarded update |
| `watchman_items.delivery` | The twin after its first try; the retry of a held line; the daemon's start | The start runs alone, before the first pass. After it, the retry: it writes over an empty value or `held`, and a `held` that comes late never replaces its outcome |
| `owner_asks.line_unknown` | The Go answerer that sent the line (hub or twin) | Set once, only on an ask that is `answered`; nothing clears it, and `delivered` makes it invisible |
| An ask's answer line | App or hub, whichever stored the answer | Unchanged: the store is one guarded update |
| Session start and first line | The hook (Claude) or the relay (Codex) registers; a line arrives first | The line takes the paste, with today's rules |

## Security

- The Claude secret and the run token stay in the environment and the host's memory. Tests check that no log line, error or database row contains them.
- Any process of the same user can already type into a session through the host's socket. The Codex socket gives the same user the same power, including answering an approval. It is in a 0700 folder and disappears with the session. A process in Codex's sandbox must not reach it; Task 5 checks this, and if it can, Codex stays on the paste and the owner is asked.
- A native line is data from another agent, and Claude itself says so to the model. That is a stronger label than the paste has.

## Contracts

These texts in `docs/inventory/workbench.md` and `docs/inventory/review.md` change; approving this spec approves the amendments.

- **PROJ-12.** Adds: an ask, review or spec-review line may go through the agent's own input channel; then nothing is typed, the owner's draft is not touched, and no Return is written. The conditions "the hooks reported this run" and "no permission prompt" stay.
- **PROJ-16.** Adds: a phone line never uses the native channel.
- **PROJ-23.** Adds: a message may go through the native channel. "Never over the owner's draft" is kept, because the prompt is not written. "At most once" covers `unknown`. A finish line whose arrival is unknown on a live parent gives the parent one notice.
- **REVIEW-04.** It requires "exactly PROJ-12's gates", with "no half-typed owner text" among them. Adds: on the native channel that gate does not apply, because the prompt is not written. The round is still stored first, and the line still holds only an id and a count.

### Guard tests

| Test | Does it fail? | Action |
|---|---|---|
| `internal/sessionhost`: `TestProj12_*`, `TestHoldIfPromptText*`, `TestDeliverHoldsAtAPermissionDialogBeforeAnyByte` | No: they do not set `allow_native` | Unchanged; new native twins beside them |
| Guard tests of REVIEW-04 (`internal/reviewdiff` line fixtures, Swift review delivery tests) | No: the line's text is unchanged and their host has no `native_line` | Unchanged; one new case with a draft and a native route |
| `delivery`: `TestProj23_NeverIntoAPermissionPromptOrADraft`, `_AtMostOnce`, `_InFlightAtRestartFails`, `_FailureReachesTheSender`, `_ReleasedPromptDeliversOnNextTry` | No: a tick still ends after its deliveries, and the order for one recipient stays | Unchanged; new cases for `unknown` and for two recipients |
| `delivery`: `TestRunLostAfterThePasteIsFinal` | No: a run that ended after the paste keeps its line and its silence towards the parent | Unchanged |
| `sessionstart`: `TestPortDeliverPassesHeldThrough`, `TestPortDeliverMarksErrorsBeforeTheHost` | The assertions hold; the second may need its fake dial moved to the new place | At most the set-up changes |
| `askanswer`: the `DeliverLineUnsure` cases | No: they cover a lost paste, which stays `no_session` with `unsure` | Unchanged; a new case for `unknown` |
| `sessionstart`: `TestProj16_ADraftHoldsTheLineAndNothingIsPasted`; `session_input_test.go` | No | Unchanged; a new case asserts that phone input never sets `allow_native` |
| Swift `TerminalCenterTests`, `TerminalCenterSubmitTests`, `SessionLineDeliveryTests`, `SessionControlTests`, `WatchmanCorrectTests` | No: their host has no `native_line` | Unchanged; new cases with it |
| Codex launch tests in `internal/devpack` and `cmd` | Yes: the binary and the first arguments change | Expected values updated. Not guard tests |
| `sessionagent` launch cases (`launch_cases.json`) and the Swift twin | No: the script's shape is unchanged | Unchanged |
| `internal/sessionfeed`, `internal/agentlog` tests that drop `isMeta` records | Only cases with a peer `origin` | A new peer rule; `isMeta` without a peer `origin` is still dropped |

No guard test is weakened, renamed or split.

## Promises, tasks and tests

| # | Promise | Task | Test |
|---|---|---|---|
| P1 | Only the row's own conversation and the current run can register | 1 Registration, 11 | nested id refused; old token refused; `/clear` replaces the address; the Codex hook never registers, under `codex-run` or not (`TestCodexHookUnderCodexRunDoesNotRegister`; its row moves are P32's): the relay is the only writer, and plain Codex has no route |
| P2 | Secrets are never written anywhere | 1 | log, error and database scan with a marker secret |
| P3 | A failed registration never delays the brief by more than 1 s | 1 | host absent; host that does not answer (fake clock) |
| P4 | Claude: confirmed by each of the three transcript forms | 2 Claude route | one recorded, redacted fixture per form |
| P5 | Claude: written but not confirmed is `unknown`, never a paste | 2, 4 | a fake socket that swallows the line; PTY receives no byte |
| P6 | Codex: turn id confirms; refusal before acceptance allows a paste | 3 Codex route | fake app-server: accept, refuse, close after the request |
| P7 | A draft does not hold a native line and is unchanged | 4 Host `Deliver` | prompt with text: outcome `submitted`, PTY receives no byte |
| P8 | A dialog still holds the line | 4 | native twin of the dialog guard test |
| P9 | One native send at a time; a paste does not wait for it | 4, 7 | two sends and one paste against a blocked route; the second send is `held` after 5 s (fake clock) |
| P10 | After `unknown` the run uses the paste until a late confirmation is found | 4 | second line goes to the PTY; a re-registration does not turn the route on; a late transcript record (Claude) or a late answer on the open connection (Codex) does; a broken Codex connection leaves it off; the first line is never sent again |
| P11 | Old host or old client: today's behaviour | 4 | `HelloOK` without the feature; request without the field |
| P12 | Codex starts even when the app-server does not | 5 `codex-run` | stub that exits; stub that never opens its socket |
| P13 | No process stays after exit, stop or a kill of `codex-run`, also during a turn | 5, 10 Guard | exit and stop with an app-server stub that ignores SIGHUP; guard: a stub that drains on SIGTERM is ended by the second; a stub that ignores both gets SIGKILL; the server exits first and is never signalled; the pipe ends while the server lives; live: SIGKILL of `codex-run` mid-turn with the real app-server |
| P14 | Exit code, resume and first prompt work as before | 5 | stub records arguments; a live smoke run |
| P15 | A sandboxed Codex command cannot reach the socket | 5 | live check, result written into the feature note |
| P16 | `unknown` reaches the sender and is never sent again | 6 Go callers | deliverer and answerer cases, also after a daemon restart |
| P17 | Phone, Workchat, goal chat and Watchman's own lines never go native; answers and rounds do, Watchman's too | 6, 7 | a table over every line kind, in Go and in Swift |
| P18 | The app tells the owner when a line may not have arrived | 7 App and phone | `SessionLineDelivery` mapping and banner text |
| P19 | Native lines show in the feed and are never the owner's words | 8 Feed | parser fixtures; an `owner_quote` that exists only in a peer record is refused |
| P20 | The notes and contracts match the code | 9 Docs | inventory, `go-hub.md`, `agent-bus.md`, `adding-a-harness.md`, guide page; `go test ./docs/guide` |
| P21 | A Codex start or resume shows no hook question that is not there today, and the hook runs on both | 5, first step | live check with the installed hook trust, result written into the feature note |
| P22 | The app does not give up before the host does | 4, 7 | the shared limit value checked in Go and in Swift; a confirmation at 14 s after the longest waits gives `submitted`; a refusal after more than 10 s gives `held` and the next try pastes; a refusal before that pastes within the limit (fake clock) |
| P23 | A slow delivery to one session does not hold a delivery to another in the same tick | 6 | two recipients, the first blocked; the second is delivered. Run with the real `Port` and `Client` against an in-memory host, not only with a fake port; the same for two hub deliveries; a blocked held answer stops neither the hub's state loop nor Watchman's loop; `-race` on the package |
| P24 | `submit_if: false` never goes native; a failed re-check writes nothing | 4 | both cases with a registered route |
| P25 | `unknown` is never shown as "no session" or "typed" | 6, 7 | hub echo and kept delivery; phone text; app text; Watchman's journal |
| P26 | A parent is told when a sub-session's line may be lost, once | 6 | `unknown`, failed call and daemon restart each give one notice; an `unknown` notice gives none; the sender's text does not say that the session stopped |
| P27 | An open second connection does not take an approval from the Codex screen | 5, 11 | live check through the relay, result written into the feature note |
| P28 | A line that never left the daemon is not lost | 6 | the dial fails, then works: a message and a finish line are each `queued`, then delivered once, with no failure line or notice; an error after the request went out stays final |
| P30 | A native line is never written into a Codex thread the screen does not show | 11 Relay | end to end: a fake screen and a fake app-server through the real relay, the real host and `codexRoute`. The fake server accepts `turn/start` on any thread, as the real one does, and records the thread. The screen opens thread A, then thread B (once each for `/new`, `/clear`, `/resume`, fork), and a line is delivered after each step and while the reply is held: no `turn/start` ever names a thread other than the one the screen opened last; while the reply is held the line is pasted. The test is checked to fail with the hook's registration in place of the relay's. Also: ephemeral thread skipped; a failed reply leaves the address empty; live: a line after each of `/new`, `/clear`, `/resume` shows on the screen |
| P32 | After a Codex thread switch the row follows the screen at the next prompt, with its transcript path and watch | 11, and the Codex hook | `/new` (source `startup`, new id) equal to `RouteThread`: the row moves, the transcript path is stored, the watch issue is cleared, and the next line is native; a `startup` with an id that is not `RouteThread` (a nested `codex exec`) moves nothing; the host does not answer: today's behaviour; the frame never carries the token back; plain Codex's hook unchanged |
| P31 | A relay failure stops the session visibly and leaves nothing running | 11 | the relay cannot open its socket: plain Codex; a forward fails: the screen stops, `codex-run` exits with an error and reaps everything |
| P29 | The outcome of a held answer or round line reaches the owner, `unknown` too | 6, 7 | held, then `unknown`: the journal, the ask's record, the phone and the app each show it; also when the retry ends before the first note; after a restart no item stays `held` unless its line will be tried again; a parked review keeps its reason |

Tasks 1, 5 and 8 can start in parallel. 2 and 3 follow 1; 4 follows 2 and 3; 6 and 7 follow 4; 10 and 11 follow 5, and the launch switches to `codex-run` only after both pass the live check again; 9 is last. If that check still fails, the Codex launch stays as today and the owner is asked what to do before the PR, with the failed rows of the check.

## Risks and limits

- **The Codex app-server is experimental.** A Codex update can break it. Then the start falls back to plain Codex, or a send fails before acceptance and goes to the paste.
- **The Claude `user` line on the socket is not in its public schema,** although the socket is documented. A change shows as one `unknown` per run and then the paste.
- **Claude may take the line without acting on it.** This exists today, and this design does not solve it.
- **A Codex session uses two more processes,** the app-server and the guard. Their memory use is measured in Task 5 and written into the feature note.
- **`codex-run` sits in the screen's path.** A bug in the relay stops the Codex session; it can then be resumed. The relay forwards messages unchanged and reads only three request kinds.
- **Not checked live:** the agent picker of the Codex screen, and an old Node `codex` shim, where the guarded pid would be the shim.

## Left to the builder

Frame numbers, file names inside `internal/sessionhost`, the transcript reader's polling step, and how `codex-run` reports a dead app-server on the screen.
