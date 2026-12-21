# Native delivery into a running agent session

Status: draft for owner review. Target #3436.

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

| Decision | Source |
|---|---|
| Use the harness's own input channel for Claude and Codex | ask #2871 |
| It carries agent messages, ask answers and service lines | ask #2871 |
| The owner's words from the phone into Claude stay on the paste; a Claude mod is a possible second step | ask #2871 |
| No channel, or it did not open: today's paste, which waits for an empty prompt | ask #2871 |
| Unclear whether it arrived: never send again, report it | ask #2871 |
| Draft parking (ask #2869) is not built | ask #2871 |
| Open sessions move after a restart; OpenCode comes with its harness branch | ask #2871 |
| No code before this spec is approved | conversation |

My calls, open to correction in this review:

- **C1.** The route lives in the session host, not in the daemon and the app separately.
- **C2.** Watchman's own lines ("Watchman: …") stay on the paste. They tell the session what to do, and Claude labels every native line "from another Claude session, not your user", which weakens an instruction.
- **C3.** After one unconfirmed send, that run uses the paste until it is restarted.
- **C4.** A permission dialog still holds a native line, although both agents accepted one safely in the probes. This keeps PROJ-12/16/23 intact.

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
    // Send returns nativeSent, nativeNotSent (no byte of the line was written) or nativeUnknown.
    Send(ctx context.Context, text string) nativeResult
}
```

Two implementations: `claudeRoute` and `codexRoute`. A harness without one always takes the paste. `sessionagent.Caps` gets a field naming the route kind (`""`, `claude_socket`, `codex_appserver`), so a new harness declares it in its adapter.

### 2. Registering a session's channel

The host adds one environment variable to every agent launch: `WATCHTOWER_RUN_TOKEN`, 32 random bytes in hex, new for each run. A new host frame `RegisterRoute` carries:

| Field | Claude | Codex |
|---|---|---|
| `run_token` | yes | yes |
| `socket` | `CLAUDE_CODE_MESSAGING_SOCKET` | the app-server socket (section 4) |
| `secret` | `CLAUDE_CODE_MESSAGING_TOKEN` | — |
| `thread` | — | the hook's `session_id` |
| `transcript` | the hook's `transcript_path` | — |

Our existing SessionStart hook (`workbench brief`) sends it. Rules:

- **Whose hook.** Only the hook of the row's own conversation registers. The rule that keeps a nested `claude -p` from taking the row (`planSessionStart`) decides this too. A nested run inherits the run token, so the token alone is not enough.
- **Which run.** The token finds the run. A late hook of an earlier run has an old token and is refused.
- **Re-registering.** `/clear`, a compaction and a resume run the hook again. The last registration replaces the earlier one, in one step under the session's lock.
- **Where it is kept.** Only in the host's memory, for as long as the run lives. Never in the database, a file, a log or an error text.
- **The socket.** The host connects only to a unix socket owned by the same user, checked with `lstat` before each connection.
- **Failure.** The hook waits at most 1 s for the host. Any failure is logged as a code, and the session brief is printed as today. The session then uses the paste.

### 3. Claude Code

The host opens the socket and writes two JSON lines: `{"type":"auth","token":…}` and `{"type":"user","message":{"role":"user","content":<line>}}`.

The socket gives no answer, so the host confirms from the transcript. It notes the transcript's size before the send and reads only what is appended after it. The line is confirmed by whichever comes first:

- a `queue-operation` record with `operation: "enqueue"` whose `content` equals the line (agent busy);
- a `user` record with `isMeta: true` and a peer `origin` whose text contains the line (agent idle);
- a `queued_command` attachment whose `prompt` equals the line.

The limit is 30 s; in the probes the slowest took about 7 s. No confirmation by then gives `unknown`. This also covers `crossSessionInbound: refuse` in someone's settings, which a sender cannot see.

If `/clear` moves the session to a new transcript during the wait, the host checks the new file from its start as well.

### 4. Codex

A Codex terminal starts today as `codex <flags> [resume <id>] [-- <prompt>]`. `CodexLaunchArgs` will return the Watchtower binary instead, with `workbench codex-run -- <codex> <flags>` in front. The launch script and its Swift twin do not change.

`workbench codex-run`:

1. Starts `codex app-server --listen unix://<socket> <the same -c flags>`. The socket is in a per-user folder with mode 0700, chosen by the rule the session host uses for its own socket, and its name is short and random.
2. Waits until the socket accepts a connection, at most 10 s.
3. Starts the normal Codex screen on the same terminal with `--remote unix://<socket>`, the update check off, and the resume id or first prompt. The MCP and hook flags go only to the app-server, which runs both.
4. When the screen exits, stops the app-server, removes the socket and exits with the screen's code.

If step 1 or 2 fails, it starts plain Codex exactly as today, and lines go by paste.

The app-server gets `WATCHTOWER_CODEX_SOCKET` in its environment. Hooks run as its children, so the SessionStart hook can register it.

To send, the host connects, calls `initialize`, then `turn/start` with the thread id from the hook and a unique `clientUserMessageId`. A returned turn id is the confirmation. The host then closes the connection and never answers an approval request that reaches it. The limit is 10 s.

**No process is left behind.** The app-server stays in the terminal's process group. The host's stop (SIGHUP, then SIGKILL) reaches it, and so does the hang-up the system sends when `codex-run` itself is killed.

### 5. `Deliver` in the host

`DeliverReq` gets `allow_native`. The host announces the feature `native_line` in `HelloOK`; a client does not set the field on a host without it. An old client never sets it and never sees the new outcome.

With `allow_native`, in this order:

1. The checks that exist today: the right run, no permission dialog, and the caller's own check (`submit_if`).
2. No route, or the route is switched off for this run → paste.
3. Another native send to this run is in progress → wait for it. Owner-typed keys and pastes do not wait.
4. `Send`:

| Result | Outcome to the caller | Then |
|---|---|---|
| Confirmed | `submitted` | Done |
| No byte of the line was written (socket gone, connection or `auth` refused, Codex refused the request) | — | Paste, with today's rules |
| The line was written, no confirmation | `unknown` (new) | Never pasted; the route is off for this run (C3) |

The empty-prompt check applies only to the paste.

### 6. Callers

| Caller | On `unknown` |
|---|---|
| Message deliverer (`internal/sessionmsg/delivery`) | Row `failed`, reason `delivery_unknown`; the sender gets the existing "delivery unknown" line |
| Ask answers in Go (`internal/askanswer`) | No session, `unsure = true`: the existing meaning "may have landed, do not send again" |
| Ask answers, review and spec-review lines in the app (`SessionLineDelivery`) | The banner says "It may not have reached the session" and offers to copy the line; no automatic retry |

An answered ask is stored before its line is sent, so nothing is lost: the next session brief lists it.

### 7. Which lines go native

| Line | Route | Why |
|---|---|---|
| Agent messages, sub-session finished, failure lines | Native | They are another agent's words already |
| "Ask #N answered", review rounds, spec-review lines | Native | Only a pointer. The owner's authority is in what `get_ask` / `get_review` returns |
| Phone input, Workchat, goal chat and its queued messages | Paste | The owner's own words must not be labelled "not your user" |
| Watchman's lines and corrections | Paste | C2 |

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
| Session host dies | Its sessions end with it, and the routes with them. A send in progress: the client's call fails after the request went out, which callers already treat as "may have landed" |
| Agent exits before the line is written | `no_session`, as today |
| Agent exits after the line is written | `unknown` |
| Daemon restarts during a send | The row is still `delivering`; at start it becomes `unknown_after_restart`, as today |
| App quits during a send | The ask is stored; the brief lists it |
| Claude drops the line (refused in settings, rate limit) | `unknown` once, then paste for the rest of the run |
| Claude changes its transcript format | The same: one `unknown` per run, then paste |
| App-server does not start | Plain Codex; paste |
| App-server dies later | The Codex screen loses its server. The next line cannot connect and goes to the paste. `codex-run` reports the lost server and exits with an error, so the session shows as stopped and can be resumed |
| `codex-run` is killed | The system hangs up the terminal's process group; the screen and the app-server end |

## Writers and races

| Data | Writers | Who wins |
|---|---|---|
| A run's route (host memory) | The SessionStart hook; the host's switch-off after `unknown` | The last registration replaces the address. It never turns a switched-off route on again |
| Lines into one run | Daemon, app, hub, the owner's keyboard | Native sends go one at a time. A paste keeps today's order with other pastes. A native line and a paste may arrive in either order; neither touches the other |
| `session_messages.state` | Only the daemon's deliverer | Unchanged |
| An ask's answer line | App or hub, whichever stored the answer | Unchanged: the store is one guarded update |
| Session start and first line | The hook registers; a line arrives first | The line takes the paste, with today's rules |

## Security

- The Claude secret and the run token stay in the environment and the host's memory. Tests check that no log line, error or database row contains them.
- Any process of the same user can already type into a session through the host's socket. The Codex socket gives the same user the same power, including answering an approval. It is in a 0700 folder and disappears with the session. A process in Codex's sandbox must not reach it; Task 5 checks this, and if it can, Codex stays on the paste and the owner is asked.
- A native line is data from another agent, and Claude itself says so to the model. That is a stronger label than the paste has.

## Contracts

These texts in `docs/inventory/workbench.md` change; approving this spec approves the amendments.

- **PROJ-12.** Adds: an ask, review or spec-review line may go through the agent's own input channel; then nothing is typed, the owner's draft is not touched, and no Return is written. The conditions "the hooks reported this run" and "no permission prompt" stay.
- **PROJ-16.** Adds: a phone line never uses the native channel.
- **PROJ-23.** Adds: a message may go through the native channel. "Never over the owner's draft" is kept, because the prompt is not written. "At most once" covers `unknown`.

### Guard tests

| Test | Does it fail? | Action |
|---|---|---|
| `internal/sessionhost`: `TestProj12_*`, `TestHoldIfPromptText*`, `TestDeliverHoldsAtAPermissionDialogBeforeAnyByte` | No: they do not set `allow_native` | Unchanged; new native twins beside them |
| `delivery`: `TestProj23_NeverIntoAPermissionPromptOrADraft`, `_AtMostOnce`, `_InFlightAtRestartFails`, `_FailureReachesTheSender`, `_ReleasedPromptDeliversOnNextTry` | No: the fake port answers as before | Unchanged; new cases for `unknown` |
| `sessionstart`: `TestProj16_ADraftHoldsTheLineAndNothingIsPasted`; `session_input_test.go` | No | Unchanged; a new case asserts that phone input never sets `allow_native` |
| Swift `TerminalCenterTests`, `TerminalCenterSubmitTests`, `SessionLineDeliveryTests`, `SessionControlTests`, `WatchmanCorrectTests` | No: their host has no `native_line` | Unchanged; new cases with it |
| Codex launch tests in `internal/devpack` and `cmd` | Yes: the binary and the first arguments change | Expected values updated. Not guard tests |
| `sessionagent` launch cases (`launch_cases.json`) and the Swift twin | No: the script's shape is unchanged | Unchanged |
| `internal/sessionfeed`, `internal/agentlog` tests that drop `isMeta` records | Only cases with a peer `origin` | A new peer rule; `isMeta` without a peer `origin` is still dropped |

No guard test is weakened, renamed or split.

## Promises, tasks and tests

| # | Promise | Task | Test |
|---|---|---|---|
| P1 | Only the row's own conversation and the current run can register | 1 Registration | nested id refused; old token refused; `/clear` replaces the address |
| P2 | Secrets are never written anywhere | 1 | log, error and database scan with a marker secret |
| P3 | A failed registration never delays the brief by more than 1 s | 1 | host absent; host that does not answer (fake clock) |
| P4 | Claude: confirmed by each of the three transcript forms | 2 Claude route | one recorded, redacted fixture per form |
| P5 | Claude: written but not confirmed is `unknown`, never a paste | 2, 4 | a fake socket that swallows the line; PTY receives no byte |
| P6 | Codex: turn id confirms; refusal before acceptance allows a paste | 3 Codex route | fake app-server: accept, refuse, close after the request |
| P7 | A draft does not hold a native line and is unchanged | 4 Host `Deliver` | prompt with text: outcome `submitted`, PTY receives no byte |
| P8 | A dialog still holds the line | 4 | native twin of the dialog guard test |
| P9 | One native send at a time; a paste does not wait for it | 4 | two sends and one paste against a blocked route |
| P10 | After `unknown` the run uses the paste | 4 | second line goes to the PTY; a re-registration does not turn the route on |
| P11 | Old host or old client: today's behaviour | 4 | `HelloOK` without the feature; request without the field |
| P12 | Codex starts even when the app-server does not | 5 `codex-run` | stub that exits; stub that never opens its socket |
| P13 | No process stays after exit, stop or a kill of `codex-run` | 5 | a stub process tree checked after each of the three |
| P14 | Exit code, resume and first prompt work as before | 5 | stub records arguments; a live smoke run |
| P15 | A sandboxed Codex command cannot reach the socket | 5 | live check, result written into the feature note |
| P16 | `unknown` reaches the sender and is never sent again | 6 Go callers | deliverer and answerer cases, also after a daemon restart |
| P17 | Phone, Workchat, goal chat and Watchman lines never go native | 6, 7 | a table over every line kind, in Go and in Swift |
| P18 | The app tells the owner when a line may not have arrived | 7 App | `SessionLineDelivery` mapping and banner text |
| P19 | Native lines show in the feed and are never the owner's words | 8 Feed | parser fixtures; an `owner_quote` that exists only in a peer record is refused |
| P20 | The notes and contracts match the code | 9 Docs | inventory, `go-hub.md`, `agent-bus.md`, `adding-a-harness.md`, guide page; `go test ./docs/guide` |
| P21 | A Codex start or resume shows no hook question that is not there today, and the hook registers on both | 5, first step | live check with the installed hook trust, result written into the feature note |

Tasks 1, 5 and 8 can start in parallel. 2 and 3 follow 1; 4 follows 2 and 3; 6 and 7 follow 4; 9 is last. Codex and Claude are independent: if Codex fails P13, P15 or P21, Claude ships without it.

## Risks and limits

- **The Codex app-server is experimental.** A Codex update can break it. Then the start falls back to plain Codex, or a send fails before acceptance and goes to the paste.
- **The Claude `user` line on the socket is not in its public schema,** although the socket is documented. A change shows as one `unknown` per run and then the paste.
- **Claude may take the line without acting on it.** This exists today, and this design does not solve it.
- **A Codex session uses one more process.** Its memory use is measured in Task 5 and written into the feature note.

## Left to the builder

Frame numbers, file names inside `internal/sessionhost`, the transcript reader's polling step, the exact banner words, and how `codex-run` reports a dead app-server on the screen.
