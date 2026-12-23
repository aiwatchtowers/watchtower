# Native Session Delivery Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Watchtower's own lines (agent messages, ask answers, review and service lines) reach a running Claude or Codex session through the harness's own input channel, so a draft in the prompt neither blocks them nor is touched.

**Architecture:** The session host owns the route. A channel is registered in the host's memory (Claude: its SessionStart hook; Codex: the `codex-run` relay); `Deliver` with `allow_native` tries that channel first and falls back to today's paste only when no byte of the line was written. Claude uses its messaging socket and is confirmed from the transcript; Codex runs behind `workbench codex-run`, which starts an app-server, and is confirmed by the turn id.

**Tech Stack:** Go 1.26 (`internal/sessionhost`, `internal/sessionstart`, `internal/sessionmsg/delivery`, `internal/askanswer`, `cmd`), `github.com/coder/websocket` (already a direct dependency), SwiftUI (WatchtowerDesktop, WatchtowerMobile).

**Spec:** `docs/superpowers/specs/2026-12-21-native-session-delivery-design.md` (approved, ask #2876; the Codex addendum approved, ask #2906). P1–P32 below are its promise numbers; the exact message texts are in its section 6 "Texts".

## Global Constraints

- A line is never sent twice. Once a byte of it was written natively, it is never pasted and never sent again.
- Limits: hook registration 1 s; wait for another native send 5 s; caller's re-check 5 s (`CheckTimeout`); Claude confirmation 15 s; Codex answer 10 s; the paste starts at most 10 s after the request came; longest native delivery 25 s; app limit 30 s with `allow_native`, 15 s without; `codex-run` waits 10 s for the socket and 2 s for its children.
- `WATCHTOWER_RUN_TOKEN` and Claude's messaging token never reach a database, file, log line or error text.
- Native: agent messages, finished and failure lines, "Ask #N answered", review rounds, spec-review lines. Everything else, and any kind nobody listed, is a paste.
- One migration (Task 6: one column on `owner_asks`), no new setting, no new screen.
- No guard test is weakened, renamed or split; the spec's "Guard tests" table says which test needs what.
- Tests never wait on the wall clock: `testing/synctest` with `net.Pipe`, or the host's test seams. A test that starts a process kills its group and reaps it in `t.Cleanup`. Test packages that make git repositories call `gittest.DisableBackgroundGit()`.
- Fixtures are redacted: no real ids, paths, names or tokens.
- A task runs only its own packages (`go test ./internal/<pkg>`, `make test-swift FILTER=…`) and `make lint-diff`; Swift tasks also `make lint-swift`. The full gate runs once, before the PR.

## Found while planning

Codex does not put its socket at the path given to `--listen`. It makes that path a **symlink** to a socket in its own per-user 0700 folder (`codex-daemon-<uid>` in the system temp folder), and leaves both behind when it is killed. A plain `lstat` rule would refuse such a path. The spec's sections 2 and 4 now say, for Codex only:

- the host resolves the link once per connection, then checks the **resolved** path with `lstat` (a socket, owned by the same user) and dials the resolved path. For Claude a symlink is still refused;
- `codex-run` resolves the link as soon as the socket accepts, and removes both the link and that socket at the end. It does not touch Codex's `.lock` files;
- the sandbox check (P15) is made against both paths.

**The prompt hook runs for native lines too.** Checked live on both harnesses, with a draft in the prompt and two lines sent one right after the other: `UserPromptSubmit` ran once for each line, 2 to 10 s after the send, at the moment the agent took the line. So the session turns `working` as after a paste, and `JustSubmitted` ends at that hook. Its rule stays as it is. If a later harness version stops running the hook, the next line waits at most `BusyAfterSubmit` (30 s), as today.

## Review Focus

- A `codex` too old for `app-server --listen unix://`, or an owner's own flag before `resume`: the session still opens as plain Codex, with the same arguments — tests in Task 5.
- App-server events larger than the WebSocket library's default 32 KiB read limit arrive before the answer to `turn/start`: the send still ends confirmed — test in Task 3.
- The transcript's last record is half written when the host reads it, or the line holds quotes, line breaks or non-ASCII text: it is still matched, once complete — test in Task 2.
- An identical line was sent earlier in the same transcript: the old record does not confirm the new send — test in Task 2.
- A held `native_busy` or `native_slow` reaches a caller that knows only the old reasons: the line stays queued and is tried again, never dropped — tests in Tasks 6 and 7.

## Execution

- Umbrella: branch `wt/3436` in this worktree. Each task has a branch `wt/3436-t<N>` in its own locked worktree, merged locally after its review. One PR into main at the end.
- Lanes: 1, 5 and 8 start together. 2 and 3 run in parallel after 1; 4 after 2 and 3; 6 after 4; 7 after 6, because it needs the ask's new field; 10 and 11 after 5's Steps 1–6; 5's Step 8 only after 11's live check. 9 last. Task 5 starts with the hook-trust check, before any code. Its other live checks need 1's hook registration, so they come after 1 is merged.
- Branch `fix/held-message-writes` belongs to another session and also changes `internal/sessionmsg/delivery/deliver.go`. Nobody here edits it. Before Task 6 starts, and again before the PR, the umbrella takes in `origin/main`.
- Codex is fixed in this PR (ask #2893): Tasks 10 and 11 make the app-server die with `codex-run` and the address follow the screen. If the hook-trust check (Task 5, Step 1) fails, Task 5 stops there and `codex-run` is not written. If Codex fails P13, P15, P21 or P27 later: P27 alone only closes the connection at the limit (spec section 4). Any of the other three, or Task 11's live check: the `CodexLaunchArgs` step of Task 5 is not merged, and the owner is asked before the PR (ask #2899).

---

### Task 1: Registering a session's channel

**Depends on:** none. **Promises:** P1, P2, P3.

**Files:**
- Create: `internal/sessionhost/native.go` (route state, registration), `internal/sessionhost/native_register_test.go`
- Create: `internal/sessionhost/route_dial.go`, `route_dial_test.go`
- Create: `cmd/workbench_register_route.go`, `cmd/workbench_register_route_test.go`
- Modify: `internal/sessionhost/frame.go` (frame pair 0x0E / 0x8E, feature), `server.go` (dispatch, `HelloOK`, token at launch), `session.go` (route state, child's environment), `client.go`
- Modify: `cmd/workbench_brief_session.go` (call it after the ownership decision)
- Modify: `internal/sessionagent/caps.go`, `claude.go`, `codex.go`, `agent_capabilities.json`, and the Kit's copy `WatchtowerKit/Sources/WatchtowerKit/Resources/agent_capabilities.json`

**Interfaces — produces:**

```go
// internal/sessionhost
const RunTokenEnv = "WATCHTOWER_RUN_TOKEN"
const FeatureNativeLine = "native_line" // announced only from Task 4 on
type RegisterRouteMsg struct {
	RunToken   string `json:"run_token"`
	Kind       string `json:"kind"` // sessionagent route kind
	Socket     string `json:"socket"`
	Secret     string `json:"secret,omitempty"`
	Conversation string `json:"conversation"` // R9: the hook's session_id (Claude) or the screen's thread (Codex)
	Revision   uint64 `json:"revision,omitempty"` // codex-run's relay only
	Transcript string `json:"transcript,omitempty"`
}
func (c *Client) RegisterRoute(ctx context.Context, m RegisterRouteMsg) error

type nativeResult int // nativeSent, nativeNotSent, nativeUnknown
type lineRoute interface {
	Send(ctx context.Context, text string) nativeResult
}
type nativeState struct { /* registered address, off reason, turn chan struct{} */ }
func (s *session) routeAddress() (RegisterRouteMsg, bool) // under s.mu
func dialOwnSocket(ctx context.Context, path string, uid int, resolveLink bool) (net.Conn, error)

// internal/sessionagent.Caps
NativeRoute string `json:"native_route"` // "", RouteClaudeSocket = "claude_socket", RouteCodexAppServer = "codex_appserver"

// cmd
func registerRoute(ctx context.Context, agent string, ev hookEvent, getenv func(string) string) error
```

`RegisterRouteMsg` has `String` and `GoString` methods that print only the kind. The host never answers with a token in its error text: the refusals are the codes `unknown_run`, `bad_route`.

- [ ] **Step 1: Host tests, failing.** In `native_register_test.go`, against an in-memory host with a stub child:
  - `TestLaunchGivesEachRunItsOwnToken`: the child's environment has 64 hex characters in `WATCHTOWER_RUN_TOKEN`; two runs of one row differ; `List` and `SessionInfo` do not carry it.
  - `TestRegisterRouteFindsTheRunByToken`: the right token stores the address on that session only.
  - `TestRegisterRouteRefusesAnOldToken`: after a relaunch of the row, the first run's token gives `unknown_run` and the second run has no address.
  - `TestRegisterRouteReplacesTheAddress`: the second registration of one run replaces socket, secret and transcript together (P1, `/clear`).
  - `TestDialOwnSocket` table: an own socket connects; a regular file, a symlink with `resolveLink` false, another owner's uid and a missing path fail before any dial; a symlink to an own socket with `resolveLink` true connects.
  - `TestRegisterRouteNeverLeaksSecrets`: a marker secret and token are absent from every `Logf` line, every error of the client and `fmt.Sprintf("%v %+v %#v", msg)` (P2).
- [ ] **Step 2: Run** `go test ./internal/sessionhost -run 'RegisterRoute|OwnToken|DialOwnSocket'`. Expected: does not compile.
- [ ] **Step 3: Implement** the frame, the token (`crypto/rand`, 32 bytes, hex, compared with `subtle.ConstantTimeCompare`) and the state. An `Env` entry of that name in the launch request is replaced. Run again: PASS.
- [ ] **Step 4: Hook tests, failing.** In `workbench_register_route_test.go`, with a database, a fake host and the existing hook helpers:
  - `TestHookRegistersOwnConversation` for startup, `/clear`, compaction and resume; Codex sends its `session_id` as `thread` and `WATCHTOWER_CODEX_SOCKET` as `socket`.
  - `TestHookOfANestedRunDoesNotRegister`: a foreign conversation id inherits the token and sends nothing (P1).
  - `TestHookWithoutAChannelDoesNotDial`: no socket variable, or no run token.
  - `TestBriefPrintsWhenHostIsAbsent` and `TestBriefPrintsWhenHostDoesNotAnswer`: the brief is byte-equal to the one without registration; the second uses `synctest` and asserts that exactly 1 s passed (P3).
  - `TestRegisterFailureWritesNoSecret`: the hook's stderr, log and every text column of the database do not hold the marker (P2).
- [ ] **Step 5: Implement `registerRoute`.** It dials `sessionhost.DefaultSocket()` and never starts a host. A host older than this change set no run token, so the hook does not dial it. One context of 1 s covers dial, Hello and answer. It runs after `planSessionStart` / `planCodexSessionStart` decided that the event is the row's own conversation; a compaction returns early there today, so compare the event's id with the row's stored id for it. Failures log one code.
- [ ] **Step 6: Caps.** Add `NativeRoute` to both adapters and both JSON files. Run `go test ./internal/sessionagent ./internal/sessionhost ./cmd -run 'SessionAgent|RegisterRoute|OwnToken|Hook|Brief'` and `make kit-test FILTER=AgentSessionCapabilitiesTests`. Expected: PASS.
- [ ] **Step 7: Commit** `feat(sessionhost): register a run's own input channel (#3436)`.

---

### Task 2: Claude route

**Depends on:** 1. **Promises:** P4, P5 (the route's half).

**Files:**
- Create: `internal/sessionhost/route_claude.go`, `route_claude_test.go`
- Create: `internal/sessionhost/testdata/claude_native/{enqueue,idle_user,queued_command}.jsonl`

**Interfaces:**
- Consumes: `lineRoute`, `nativeResult`, `RegisterRouteMsg`, `dialOwnSocket` (Task 1).
- Produces:

```go
type claudeRoute struct {
	address func() (RegisterRouteMsg, bool) // read again during the wait: /clear moves the transcript
	dial    func(ctx context.Context, path string) (net.Conn, error)
	pending *claudePending // the one unconfirmed line
}
type claudePending struct {
	text, transcript string
	offset           int64
}
func (r *claudeRoute) Send(ctx context.Context, text string) nativeResult
func (r *claudeRoute) LateConfirmed() bool // one look at the transcript for the pending line
func claudeConfirms(record []byte, text string) bool
```

- [ ] **Step 1: Confirmation tests, failing.** The three fixtures are records recorded in the probes, redacted.
  - `TestClaudeConfirms`: each form confirms its own line (P4); a `user` record with `isMeta` and no peer `origin`, an owner's prompt with the same text, a `dequeue` operation and a different line do not.
  - `TestClaudeConfirmsAwkwardText`: line breaks, quotes, `</`, emoji and Cyrillic, compared after JSON decoding.
- [ ] **Step 2: `Send` tests, failing**, in `synctest` with `net.Pipe` and a temporary transcript:
  - `TestClaudeSendWritesAuthThenUser`: exactly the two JSON lines of the spec's section 3.
  - `TestClaudeSendIsUnknownAfter15s`: the socket swallows the line; `nativeUnknown` at 15 s, one line written (P5).
  - `TestClaudeSendNotSent`: dial refused; the peer closes after `auth`. In both, no byte of the line was written.
  - `TestClaudeSendPartialWriteIsUnknown`: the connection breaks inside the user line.
  - `TestClaudeSendIgnoresOlderRecords`: an equal record before the offset does not confirm.
  - `TestClaudeSendWaitsForACompleteRecord`: half a record, then the rest.
  - `TestClaudeSendFollowsClear`: the address moves to a new transcript during the wait; a record at its start confirms.
  - `TestClaudeLateConfirmed`: false before the record, true after it, and then no line is pending.
- [ ] **Step 3: Implement.** After `auth`, wait 200 ms for a close by the peer before the user line. Poll the transcript every 200 ms. Read at most 8 MiB from the offset; more than that, a missing file or a file shorter than the offset does not confirm. The transcript path must be absolute.
- [ ] **Step 4: Run** `go test -race ./internal/sessionhost -run Claude`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(sessionhost): Claude's own socket as a line route (#3436)`.

---

### Task 3: Codex route

**Depends on:** 1. **Promises:** P6.

**Files:**
- Create: `internal/sessionhost/route_codex.go`, `route_codex_test.go`

**Interfaces:**
- Consumes: `lineRoute`, `nativeResult`, `RegisterRouteMsg`, `dialOwnSocket` with `resolveLink` true (Task 1).
- Produces:

```go
type codexRoute struct {
	address func() (RegisterRouteMsg, bool)
	dial    func(ctx context.Context, path string) (net.Conn, error)
	// R12: no late callback; the route has `LateConfirmed() bool` like claudeRoute, asked by the host before the next line
	runDone <-chan struct{} // closes the kept connection
}
func (r *codexRoute) Send(ctx context.Context, text string) nativeResult
```

The wire is JSON-RPC in WebSocket text frames over the unix socket: URI `ws://localhost/`, compression off, `initialize` (`clientInfo.name` = `watchtower`, `capabilities.experimentalApi` = true), the notification `initialized`, then `turn/start` with `threadId`, a random `clientUserMessageId` and `input: [{"type":"text","text":…}]`.

- [ ] **Step 1: Tests, failing**, with a fake app-server on `net.Pipe`, in `synctest`:
  - `TestCodexSendAccepted`: a result with a turn id gives `nativeSent`; the connection is closed; the three requests are as above (P6).
  - `TestCodexSendRefused`: a JSON-RPC error to `initialize` or to `turn/start`, or a failed dial, gives `nativeNotSent` (P6).
  - `TestCodexSendClosedAfterRequest`: `nativeUnknown` at once (P6).
  - `TestCodexSendSkipsForeignTraffic`: notifications of 1 MiB and an approval request come before the answer; the send is confirmed and nothing was written back for the approval.
  - `TestCodexSendUnknownAfter10sKeepsTheConnection`: `nativeUnknown` at 10 s; a later turn id **or** refusal makes `LateConfirmed()` true once and closes (R12); a break calls it never; the end of the run closes the connection and leaves no goroutine.
- [ ] **Step 2: Run** `go test ./internal/sessionhost -run Codex`. Expected: the new tests do not compile.
- [ ] **Step 3: Implement** with `coder/websocket`, an `http.Client` whose transport dials the given connection, and a read limit of 16 MiB. A frame over it breaks the connection. A failure to write the `turn/start` frame is `nativeUnknown`: the library cannot say how much went out.
- [ ] **Step 4: Run** `go test -race ./internal/sessionhost -run Codex`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(sessionhost): the Codex app-server as a line route (#3436)`.

---

### Task 4: `Deliver` in the host

**Depends on:** 2, 3. **Promises:** P5, P7, P8, P9, P10, P11, P22, P24.

**Files:**
- Modify: `internal/sessionhost/deliver.go`, `native.go`, `frame.go`, `server.go`, `client.go`
- Create: `internal/sessionhost/deliver_native_test.go`, `internal/sessionhost/testdata/native_limits.json`

**Interfaces — produces:**

```go
// DeliverReq
AllowNative bool `json:"allow_native,omitempty"`
// outcomes and reasons
const DeliverUnknown = "unknown"
const HeldNativeBusy = "native_busy"
const HeldNativeSlow = "native_slow"
const HostLongestNative = 25 * time.Second
func (c *Client) Supports(feature string) bool
```

`native_limits.json` is `{"host_longest_ms": 25000, "app_timeout_ms": 30000}`; Task 7 reads it too. `Client.Deliver` clears `AllowNative` when the host does not announce `native_line`.

- [ ] **Step 1: Order and draft tests, failing**, with a fake `lineRoute` injected through an `Options` seam and a PTY recorder:
  - `TestNativeDeliverLeavesTheDraft`: `submitted`, zero PTY bytes, also with `HoldIfPromptText` (P7).
  - `TestProj12_NativeHoldsAtAPermissionDialog`: `held`/`dialog`, the route not called (P8).
  - `TestNativeNeedsSubmitIf`: `submit_if` false pastes without a Return, the route not called (P24).
  - `TestNativeRecheckRefusedOrSilentWritesNothing`: `held`, neither route nor PTY written; the silent case ends at 5 s (P24).
  - `TestNativeWrongRunIsNoSession`, `TestNativeAgentExitAfterWriteIsUnknown`.
  - `TestNativeWithoutARoutePastes`: every existing paste rule, a draft hold included.
- [ ] **Step 2: Result and concurrency tests, failing:**
  - `TestNativeUnknownIsNeverPasted`: `unknown`, zero PTY bytes (P5); the next line goes to the PTY (P10).
  - `TestNativeNotSentPastes`: the paste asks the caller's check a second time under the same delivery id, and a draft holds it as today.
  - `TestNativeSlowRefusal`: refused 10 s + 1 ms after the request → `held`/`native_slow`, zero bytes, the next try pastes; refused at 9 s → pasted, done within 20 s (P22).
  - `TestNativeOneAtATime`: against a blocked route, a second send is `held`/`native_busy` at 5 s, and a paste and owner keys pass at once (P9).
  - `TestNativeLongestWaysEndInTime`: 5 s turn + 5 s re-check + confirmation at 14 s is `submitted`; the longest way equals `HostLongestNative` and the file's value (P22).
- [ ] **Step 3: Route-return tests, failing** (P10): `TestReRegistrationKeepsASwitchedOffRouteOff`; `TestLateClaudeRecordTurnsTheRouteOn`; `TestLateCodexAnswerTurnsTheRouteOn`; `TestBrokenCodexConnectionLeavesTheRouteOff`; `TestSlowRefusalLastsUntilRestart` (a late answer does not turn it on). Each asserts that the first line was written once.
- [ ] **Step 4: Compatibility tests, failing** (P11): `TestClientDropsAllowNativeForAnOldHost`; `TestRequestWithoutAllowNativePastes` with a registered route.
- [ ] **Step 5: Implement** the order of the spec's section 5, steps 1–7, and announce `FeatureNativeLine`. The text given to the route is `PasteText`'s cleaned text without the paste brackets. The turn is a channel of size 1, so the wait has a deadline; neither `wmu` nor `mu` is held during `Send`. The time since the request is measured when the frame is read.
- [ ] **Step 6: Run** `go test -race ./internal/sessionhost`. Expected: PASS with every `TestProj12_*`, `TestHoldIfPromptText*` and `TestDeliverHoldsAtAPermissionDialogBeforeAnyByte` unchanged in the diff.
- [ ] **Step 7: Live check, Claude.** With a host built from the branch on its own socket and a scratch workspace (never the installed app's database): idle with a draft, busy with a draft, a dialog open. In the first two, send a second line right after the first, and record the hook events, the session's state in the database (`working` after the line, then idle) and the time at which the second line went in. Write the results into the task report.
- [ ] **Step 8: Commit** `feat(sessionhost): deliver through the agent's own channel first (#3436)`.

---

### Task 5: `workbench codex-run`

**Depends on:** none for Steps 1–6; Task 1 for Step 7. **Promises:** P12, P13, P14, P15, P21, P27.

**Files:**
- Create: `cmd/workbench_codex_run.go`, `cmd/workbench_codex_run_test.go`
- Create: `internal/codexrun/run.go`, `internal/codexrun/run_test.go`, `internal/codexrun/args.go`, `internal/codexrun/args_test.go`
- Modify: `internal/sessionhost/paths.go` (export the per-user folder rule), `internal/devpack/codex_hooks.go`, their tests, and the expected values in `codex_hooks_test.go`, `codex_install_test.go`, `cmd` launch tests

**Interfaces — produces:**

```go
// internal/sessionhost
func OwnSocketDir() (string, error) // the 0700 folder rule of DefaultSocket, made and tightened

// internal/codexrun
const SocketEnv = "WATCHTOWER_CODEX_SOCKET"
type Plan struct{ Codex string; ServerFlags, Screen []string }
func ParseArgs(args []string) (Plan, bool) // false: run args as plain Codex
func Run(ctx context.Context, args []string, o Options) (exitCode int)

// internal/devpack.CodexLaunchArgs: Binary = bin, Args = ["workbench","codex-run","--",codex, <flags…>]; PathPrepend stays codex's folder
```

- [ ] **Step 1: Hook trust, live, before any code (P21).** Start `codex app-server` and `codex --remote` by hand, in a disposable folder with an own `CODEX_HOME` where our installer stored the hooks and their trust. The shared Codex config is not written. Start and resume must show no hook question that plain Codex does not show, and SessionStart and UserPromptSubmit must run on both. Without that, stop here and follow "Execution".
- [ ] **Step 2: Argument tests, failing.** `TestParseArgs`: leading `-c value` pairs are `ServerFlags`; the screen gets `--remote unix://<socket>`, the update check off, and what follows (`resume <id>`, `-- <prompt>`, both, neither), byte for byte, a prompt that starts with `-` included. Any other flag before `resume` or `--` returns false.
- [ ] **Step 3: Process tests, failing**, with a stub binary built by the test:
  - `TestCodexRunFallsBackToPlainCodex`: the app-server exits at once; it never opens its socket (10 s on the `Options` clock). The stub's recorded arguments equal today's, and no app-server is left (P12).
  - `TestCodexRunPassesArgumentsAndExitCode`: exit code 7, resume and first prompt; only the app-server has the MCP and hook flags and `WATCHTOWER_CODEX_SOCKET` (P14).
  - `TestCodexRunLeavesNoProcess`: screen exit, SIGHUP and SIGTERM, each with an app-server that ignores SIGHUP and SIGTERM. When `codex-run` has exited both children are reaped, and the link and its target are gone (P13).
  - `TestCodexRunReportsALostServer`: the app-server dies later; the screen is stopped, then the terminal gets one line with the server's exit code or signal and the last 4 KiB of its output, control characters removed; exit code 1. Nothing of it reaches a Watchtower log or file.
  - `TestCodexRunSweepsStaleSockets`: at start, a `cx-*` link older than 1 minute whose socket refuses a connection, or whose target is missing, is removed together with its target. These stay: a link that accepts, a younger one, any other name in the folder, and a target that is not a socket of this user inside `codex-daemon-<uid>` (there only the link goes).
- [ ] **Step 4: Implement.** Both children stay in the caller's process group; only the screen gets the terminal. The app-server's output is discarded except the last 4 KiB, kept in memory for the message above. The sweep runs once, before the app-server starts, and its failure never stops the start. The socket's name is `cx-` and 8 random hex characters in `OwnSocketDir()`.
- [ ] **Step 5: Run** `go test -race ./internal/codexrun` and `go test ./cmd -run CodexRun`. Expected: PASS.
- [ ] **Step 6: Commit** `feat(cmd): codex-run starts Codex behind its app-server (#3436)`. Nothing uses it yet.
- [ ] **Step 7: Live checks** of the built wrapper, in disposable folders with a branch-built binary, a scratch workspace and the `CODEX_HOME` of Step 1.
  - P21 again, now through `codex-run`: no new hook question, and the relay registers on start and resume; the hook only follows the row (P32).
  - After a native line sent with `turn/start`: the session's state turns `working`, then idle; a second line right after the first arrives once.
  - P13: kill `codex-run` with SIGKILL; list what is left after 5 s. The next start removes the link and the socket once they are 1 minute old.
  - P15: a sandboxed command tries to connect to the link and to the resolved socket, in `read-only` and `workspace-write`.
  - P27: open a second connection, start a turn that needs approval; the screen still shows the dialog and takes the answer.
  - P14 and memory: one normal start and one resume; the app-server's resident memory.

  Write command, version and result into `docs/features/workbench.md`, without ids or paths. A failure follows "Execution".
- [ ] **Step 8: Switch the launch, tests first** — only after Task 11's live check passed. Change the expected values, see them fail, then change `CodexLaunchArgs`. Run `go test ./internal/devpack ./internal/sessionagent ./internal/sessionstart` and `go test ./cmd -run 'Codex|LaunchArgs|WorkbenchSession'`. Expected: PASS, with `launch_cases.json` unchanged.
- [ ] **Step 9: Commit** `feat(devpack): Codex sessions start through codex-run (#3436)`.

---

### Task 10: The guard

**Depends on:** 5 (Steps 1–6). **Promises:** P13 (the guard's part).

**Files:**
- Create: `internal/codexrun/guard_darwin.go`, `internal/codexrun/guard_other.go` (`//go:build !darwin`), `internal/codexrun/guard_test.go`
- Modify: `internal/codexrun/run.go` (start the guard after the socket accepts; the stop sends two SIGTERMs), `cmd/workbench_codex_run.go` (the hidden guard entry), their tests

**Interfaces — produces:**

```go
// internal/codexrun
const GuardArg = "--codex-run-guard" // hidden: workbench codex-run --codex-run-guard <server pid>, pipe read end on fd 3
func Guard(serverPid int, pipe *os.File, o GuardOptions) int // waits in kqueue; GuardOptions carries the clock and the signal func for tests
func GuardSupported() bool // false on !darwin: Run starts plain Codex
```

- [ ] **Step 1: Guard tests, failing**, with stub children the test builds, each group killed and reaped in `t.Cleanup`:
  - `TestGuardSecondSigtermEndsADrainingServer`: a stub that ignores the first SIGTERM and exits on the second; the pipe closes; the stub is gone before the SIGKILL step.
  - `TestGuardKillsAServerThatIgnoresSigterm`: a stub ignoring SIGTERM gets SIGKILL after 200 ms + 2 s (fake clock).
  - `TestGuardNeverSignalsAnExitedServer`: the server exits first; the guard exits and sends nothing, even when the pipe ends afterwards (the signal func records every call).
  - `TestGuardIgnoresHangup`: SIGHUP, SIGINT, SIGTERM, SIGQUIT to the guard change nothing while the pipe is open.
  - `TestCodexRunWithoutGuardRunsPlainCodex`: the guard fails to start; the app-server is stopped and the stub records today's arguments.
  - `TestCodexRunStopSendsTwoSigterms`: on SIGTERM to `codex-run`, the app-server stub sees two SIGTERMs 200 ms apart, then everything is reaped within 2 s.
- [ ] **Step 2: Implement.** The guard re-executes the running binary (`os.Executable`) with `GuardArg`, its own process group excluded: it stays in the caller's group like the other children. `codex-run` keeps the only write end; the read end is passed as `ExtraFiles[0]`, and both ends are close-on-exec everywhere else. On every kqueue wakeup the server's exit is checked first.
- [ ] **Step 3: Run** `go test -race ./internal/codexrun` and `go test ./cmd -run CodexRun`. Expected: PASS.
- [ ] **Step 4: Commit** `feat(codexrun): a guard ends the app-server when codex-run is killed (#3436)`.

---

### Task 11: The relay and the Codex row

**Depends on:** 10. **Promises:** P1 (Codex part), P27, P30, P31, P32.

**Files:**
- Create: `internal/codexrun/relay.go`, `internal/codexrun/relay_test.go`, `internal/sessionstart/route.go` (the register client, moved from `cmd`), its test
- Modify: `internal/codexrun/args.go` (the screen's `--remote` names the relay socket), `internal/codexrun/run.go`, `cmd/workbench_register_route.go` (uses the moved client; under `WATCHTOWER_CODEX_SOCKET` the Codex hook does not register), `cmd/workbench_brief_session.go` (`planCodexSessionStart`: the `startup` move), `internal/sessionhost/native.go` and its handler (frame `RouteThread`), `internal/sessionhost/protocol.go`, their tests
- Test: `internal/sessionhost/codex_relay_e2e_test.go` (P30)

**Interfaces — produces:**

```go
// internal/sessionhost
const RouteThread FrameType = …        // request: RouteThreadMsg{RunToken}; reply RouteThreadReplyMsg{Thread string}
func (c *Client) RouteThread(ctx context.Context, runToken string) (string, error) // "" when nothing is registered or the token is not the live run's
// internal/sessionstart
func RegisterRoute(ctx context.Context, m sessionhost.RegisterRouteMsg, hostSocket string, wait time.Duration) error
// internal/codexrun
func newRelay(listen net.Listener, server string, register func(thread string)) *relay // register("") on a request, register(id) on a non-ephemeral reply
```

- [ ] **Step 1: Relay tests, failing.** With a fake screen and a fake app-server speaking WebSocket JSON-RPC (`coder/websocket`):
  - `TestRelayForwardsEveryMessageUnchanged`: requests, replies, notifications and server-to-client requests (an approval), both ways, byte for byte, including a frame over 32 KiB.
  - `TestRelayRegistersTheScreensThread`: `thread/start`, `thread/resume`, `thread/fork` → `register("")` when the request is forwarded, `register(id)` on the reply; an ephemeral thread is not registered; an error reply or a closed connection leaves `""`; a slow `register` never delays a forward; only the newest of queued registrations is sent.
  - `TestCodexRunRelayFailure` (P31): the relay socket cannot be opened → the app-server is stopped and plain Codex starts; a forward fails → the screen is stopped, one line on the terminal, exit code 1, everything reaped.
- [ ] **Step 2: Host tests, failing.** `TestRouteThreadAnswersOnlyTheLiveRun`: the live run's token gets the registered thread; an old token, an unknown token and a run with no route get `""`; the reply never carries the token. Bump the host protocol's feature list so an old host is recognised (the hook then behaves as today).
- [ ] **Step 3: Hook tests, failing** (`cmd`):
  - `TestCodexHookUnderCodexRunDoesNotRegister` (P1): with `WATCHTOWER_CODEX_SOCKET` set, no `RegisterRoute` reaches a fake host; plain Codex has no route to register, so none does either (`TestCodexOnAHostWithoutRouteThreadRegistersNothing`).
  - `TestCodexStartupMovesTheRowToTheRouteThread` (P32): `startup` with a new id equal to `RouteThread` moves the row, stores the transcript path, marks the run and clears the watch issue; an id that differs (a nested `codex exec`) moves nothing; the host does not answer within the 1 s wait → today's plan; plain Codex is unchanged.
- [ ] **Step 4: The end-to-end test, failing** (P30) — `TestCodexLineFollowsTheScreensThread` in `internal/sessionhost`: a fake screen and a fake app-server joined by the real relay; the real host with `codexRoute`; the fake server accepts `turn/start` on any thread and records it. The screen opens A, then B by `/new`, `/clear`, `/resume` and fork; after each step a line is delivered with the row moved to the new thread, and once while B's reply is held. Assert: no `turn/start` names a thread other than the screen's last one; while the reply is held the line is pasted. Then swap the relay's `register` for the hook's registration of the old thread and see the test fail; write the failure into the report.
- [ ] **Step 5: Implement.** The relay listens on `cx-<hex>-r` beside the server's socket, accepts exactly one screen connection, dials the server (the resolved link), and pumps both directions; it parses only the screen's requests of the three methods and the matching replies by id. `register` runs on its own goroutine through `sessionstart.RegisterRoute` with the run token and host socket from the environment and `Kind = RouteCodexAppServer`, `Socket` = the server's link. The relay socket is removed with the others and swept by the same `cx-` rule.
- [ ] **Step 6: Run** `go test -race ./internal/codexrun ./internal/sessionhost ./internal/sessionstart` and `go test ./cmd -run 'CodexRun|Codex.*Hook|Codex.*Startup|RegisterRoute|Route'`. Expected: PASS.
- [ ] **Step 7: Commit** `feat(codexrun): the relay registers the screen's thread; the hook follows it (#3436)`.
- [ ] **Step 8: Live check again**, as Task 5 Step 7, through the relay and the guard: P21, P13 (SIGKILL mid-turn), P15, P27, and a line after each of `/new`, `/clear`, `/resume` shows on the screen once, pasted before the first prompt of the new thread and native after it. Results into `docs/features/workbench.md`. **If any of these fails, the owner is asked before the PR** (ask #2899); the launch stays as today until the answer.
- [ ] **Step 9: Task 5 Step 8 runs only now** (switch the launch), after Step 8 passed.

---

### Task 6: Go callers

**Depends on:** 4. **Promises:** P16, P17, P23, P25, P26, P28, P29.

**Files:**
- Modify: `internal/askanswer/answerer.go`, `held.go`, `internal/hub/actions/handlers/ask.go`, `internal/hub/wiring.go`, `internal/watchmanact/twin.go`, `twin_review.go`, `internal/daemon/watchman_twin.go`, `internal/sessionstart/port.go`, `internal/sessionmsg/send.go`, `internal/sessionmsg/delivery/deliver.go`, `wake.go`, `internal/db/watchman_items.go`, `internal/db/schema.sql`, `internal/hub/slices/sources/owner_ask.go`, `cmd/sync.go`
- Create: `internal/db/migrations/<next>_owner_asks_line_unknown.sql` (follow the `add-migration` skill; `claim` the number first): `owner_asks.line_unknown INTEGER NOT NULL DEFAULT 0`, a plain `ADD COLUMN`; regenerate the schema snapshot and the Swift test schema
- Test: beside each; new `internal/sessionmsg/delivery/native_test.go`, `internal/sessionstart/port_parallel_test.go`

**Interfaces:**
- Consumes: `DeliverReq.AllowNative`, `DeliverUnknown` (Task 4).
- Produces:

```go
// internal/askanswer
AllowNative bool            // DeliverRequest; zero = paste
DeliverUnknown  = "unknown" // Deliver outcome
DeliveryUnknown = "unknown" // the ask's delivery value, kept and echoed by the hub
// heldLine.native: set on the answered-ask path and by DeliverRoundLine, kept across
// a hold; loadHeld sets it too, because Held stores answered asks only
func (a *Answerer) DeliverRoundLine(ctx context.Context, sessionID, roundID int64, line string) string // DeliverLine, native
// RetryHeld tries the held paste lines in the caller, as DeliverHeld does, and the native
// ones in the background: one retry at a time, a call during it gives one more after it.
func (a *Answerer) RetryHeld(ctx context.Context)
func (a *Answerer) Wait() // until the background retry has ended
// DeliverHeld stays: every held line, and it returns when all are done
type HeldDone struct {
	AskID, RoundID int64 // one of them set
	Delivery string      // never "held"
}
OnHeldDone func(HeldDone) // Deps, optional: the final outcome of a held answer or round line
func (a *Answerer) HeldAsks() []int64 // the asks whose line still waits, those reloaded at start included
// heldRecord.Sending `json:"sending,omitempty"`: takeHeld keeps an ask's record, marked, until the try
// ends. loadHeld never sends such a record again: it marks the ask, if still 'answered', and drops it.

// internal/db
func (db *DB) MarkAskLineUnknown(askID int64) error // line_unknown = 1 WHERE status = 'answered'
func (db *DB) NoteWatchmanHeldDelivery(askID, roundID int64, delivery string) error // done items of that ask or round, outcome answered, approved or changes, whose delivery is '' or 'held'
// SettleWatchmanDeliveries runs once, before the twin's first pass. The same items, except asks in
// pending: 'submitted' when the ask or the round is 'delivered' (the agent read it), else 'unknown'.
func (db *DB) SettleWatchmanDeliveries(pending []int64) error
// NoteWatchmanItemDelivery: "held" never replaces a value already there

// internal/hub/slices/sources: ownerAskPayload
LineUnknown *bool `json:"line_unknown,omitempty"` // true only on an ask still 'answered'

// internal/hub/actions/handlers: wired as lane.held in place of DeliverHeld
func (h *Handlers) RetryHeld(ctx context.Context) // Answerer.RetryHeld, then the phone's typed lines and late echoes

// internal/watchmanact: the daemon's twin interface has RetryHeld in place of DeliverHeld
func (t *Twin) RetryHeld(ctx context.Context) // Answerer.RetryHeld; Twin.Wait also waits for the Answerer

// internal/sessionmsg
func UnconfirmedLine(to int64) string  // the sender's text in the spec
func ParentNoticeLine(sub int64) string // the parent's text in the spec

// internal/sessionmsg/delivery
func goesNative(m db.SessionMessage) bool // KindMessage, KindFinished, KindFailure; false for a goal chat's or an owner chat's line
```

- [ ] **Step 1: Ask-answer tests, failing.** `TestAnswerLineAllowsNative`; `TestAnswerUnknownIsItsOwnDelivery` (not `no_session`, not held, sent once); hub `TestAskAnswerUnknownIsKeptAndEchoed` (P25); `TestOnlyAnswerAndRoundLinesGoNative`, a table: the answer path and `DeliverRoundLine` set the field; `DeliverLine`, `DeliverLineUnsure`, `DeliverLineOnce`, `SubmitLineNow` and the phone's input handler do not (P17). In `internal/watchmanact`, `TestTwinRoundLineGoesNative`: the line of a round that Watchman sent or approved carries `AllowNative`, also after a hold; its park, fix, merge, relevance and stall lines do not (P17). `TestHeldNativeReasonIsRetried` for `native_busy` and `native_slow`. And:
  - `TestAnswerErrorAfterTheRequestIsUnknown`: on an answer line and on a round line, an error that is not `ErrDeliverNotSent` gives `unknown`, is not held and is sent once; `ErrDeliverNotSent` still gives `no_session`; a paste line keeps today's result for both (P25).
  - `TestHeldAnswerIsNativeAfterARestart`: an answer held, a new `Answerer` on the same `Held` store, then the retry carries `AllowNative` (P17).
  - `TestHeldAnswersOfOneSessionDoNotHoldAnother`: the first session's delivery is blocked, the second's ends; two lines of one session go in order (P23).
  - `TestOverlappingRetriesSendALineOnce`: two `DeliverHeld` calls at once.
  - `TestHeldRetryReportsItsOutcome`: a held answer and a held round line whose retry ends `unknown`, `submitted` or `no_session` each call `OnHeldDone` once with that value; a line held again calls nothing; an answer that the agent read meanwhile reports `submitted`; the same for an answer reloaded after a restart (P29).
  - `TestUnknownAnswerMarksTheAsk`: `unknown` on the first try and on a retry sets `line_unknown`; an ask already `delivered` is not marked (P29).
  - `internal/watchmanact` `TestHeldThenUnknownReachesTheJournal`: an ask item and a round item go from `held` to `unknown`; a retry that ends before the first note is written still leaves `unknown`, not `held`; a done item of another ask does not change (P29).
  - `TestRestartInTheMiddleOfARetry`: a new `Answerer` on a store with a `sending` record sends nothing, marks an ask still `answered` and drops the record; an ask already `delivered` is not marked (P29).
  - `internal/db` `TestSettleWatchmanDeliveries`, a table over an ask item and a round item, each with `held` and with an empty delivery: read by the agent → `submitted`; not read → `unknown`; an ask in `pending` stays `held`; a parked, handed or `owner_first` item, a merge and a relevance item keep their value; a second run changes nothing (P29).
  - `cmd` `TestWatchmanTwinSettlesDeliveriesAtStart`: a held round and a held answer that the agent read while the daemon was down are both settled after the wiring, before the first pass (P29).
  - Hub `TestOwnerAskCarriesLineUnknown`: after held, then `unknown`, the ask's record is published again with `line_unknown`; once the ask is `delivered` the field is gone (P29).
  - `TestRetryHeldDoesNotWaitForNativeLines`: with a native line blocked, `RetryHeld` returns, a held paste line has gone, a second call starts no second retry but gives one more after the first; `Wait` returns only after both (P23).
  - Daemon `TestBlockedHeldAnswerDoesNotStopTheTwin`: with a held answer's delivery blocked, the stall check and the next deciding pass still run; stopping the twin cancels the delivery and waits for it (P23).
  - Hub `TestBlockedAnswerDoesNotStopTheStateLane`: with a held answer's delivery blocked, a changed session state is still read and published and a held phone line is still typed; a kick during the retry gives one more retry after it, never two at a time; stopping the hub waits for it (P23).
- [ ] **Step 2: Implement.** `Answerer.DeliverHeld` groups its lines by session, one goroutine per session, and returns when all have ended; `takeHeld` still decides who sends a line. The hub's lane and both calls in the daemon's twin loop use `RetryHeld`. Watchman's own lines stay in the twin's loop, so their last check before typing still never overlaps a pass. `roundWritten` uses `DeliverRoundLine`. The Answerer itself marks the ask on `unknown`, for the first try and for a retry, whoever runs it; `cmd/sync.go` wires the twin's `OnHeldDone` to `NoteWatchmanHeldDelivery` and, right after it builds the Answerer, calls `SettleWatchmanDeliveries(answerer.HeldAsks())`; a failure is logged, and the next start tries again. A held round line is not sent again after a restart, as today: the round is saved, and the brief of the session's next run lists it. Neither write uses the delivery's context, so a stop does not lose it. The hub and the twin stop their loop first, then call `Wait`. Run `go test -race ./internal/askanswer ./internal/hub ./internal/hub/actions/handlers ./internal/watchmanact ./internal/daemon`, as parallel commands. Expected: PASS.
- [ ] **Step 3: Port tests, failing.** `TestPortDeliversInParallel`: the real `Port` and `Client` against an in-memory host, two sessions, the first blocked, the second finishes; the same for two hub deliveries (P23). `TestPortCloseEndsOpenDeliveries`. `TestPortDeliverDialFailureIsNotSent`.
- [ ] **Step 4: Implement.** `Port.Deliver` dials for each call, closes the connection at the end and registers it so that `Close` can end it. `Warm` still ensures a host. `TestPortDeliverPassesHeldThrough` and the assertions of `TestPortDeliverMarksErrorsBeforeTheHost` stay as they are. Run `go test -race ./internal/sessionstart`. Expected: PASS.
- [ ] **Step 5: Deliverer tests, failing:**
  - `TestNativeKindsTable`: every message kind, the goal chat's queued message and the owner's chat line, plus an invented kind → false (P17).
  - `TestUnknownFailsTheRowAndTellsTheSender`: exact text, one Deliver call, also after a new `Deliverer` starts on the same database (P16).
  - `TestParentIsToldOnce`: for a finish and a start-failure line, each of `unknown`, a failed call after the request and a daemon restart gives exactly one notice with the exact text; an `unknown` on the notice gives none; `LostAfterPaste` gives none (P26).
  - `TestNotSentRowGoesBack`: a message and a finish line, dial fails twice then works → `queued`, then delivered once, one log line, no notice; an error after the request stays final (P28).
  - `TestSlowRecipientDoesNotHoldAnother` and `TestOrderInsideOneRecipient`; `TestTickEndsAfterItsGroups` (P23); `TestWakesStayOneAtATime`.
  - `TestHeldNativeReasonsRequeue`.
  - `TestNextLineGoesAfterThePromptHook`: after a native `submitted` the next line waits; a `UserPromptSubmit` stamp frees it, and without one it goes after `BusyAfterSubmit`.
- [ ] **Step 6: Implement.** Group the queued rows by recipient in queue order, one goroutine per group, wait for all. One mutex guards the deliverer's maps and the tick's shared `wakes`; it is never held during a port call or a database write. The notice is a `KindFailure` row marked `Notice`, written in the transaction that fails the row.
- [ ] **Step 7: Run** `go test -race ./internal/sessionmsg/...` and `go test ./internal/db ./internal/sessionstart ./internal/askanswer ./internal/hub/... ./internal/watchmanact`, then `go test ./cmd -run 'Workbench|Daemon|Hub|WatchmanTwin'`. Expected: PASS; every `TestProj23_*` and `TestRunLostAfterThePasteIsFinal` unchanged in the diff.
- [ ] **Step 8: Commit** `feat: agent messages and ask answers go native (#3436)`.

---

### Task 7: App and phone

**Depends on:** 4, 6 (the ask's `line_unknown`). **Promises:** P9, P17, P18, P22, P25, P29.

**Files:**
- Modify: `WatchtowerDesktop/Sources/WatchtowerCore/Services/SessionHost/SessionHostMessages.swift`, `Sources/Services/SessionHost/SessionHostClient.swift`, `Sources/Services/SessionLineDelivery.swift`, `TerminalCenter.swift`, `TerminalCenter+Delivery.swift`, `Sources/WatchtowerCore/Services/WatchmanJournalCopy.swift`
- Modify, the switches over `Delivery`: `OwnerAsksViewModel`, `WatchmanJournalViewModel`, `WorkchatModel`, `ReviewToolbar`, `ReviewApprovePopover`, `WorkbenchSessionView`, `SpecReviewLoopCenter`, `SpecReviewThreadCenter`
- Modify: `WatchtowerMobile/Sources/Features/Asks/AskAnswerer.swift`, `AskFormModel.swift`; the Kit's `OwnerAsk` (`lineUnknown: Bool?`, `line_unknown`)
- Test: `SessionHostFrameTests` and `WatchmanJournalCopyTests` (Core), `SessionHostV2ClientTests`, `SessionLineDeliveryTests`, `SessionLineDeliveryReviewTests`, `TerminalCenterTests`; `WatchtowerMobile/Tests/AskFormTests.swift`

**Interfaces — produces:**

```swift
// DeliverRequest
var allowNative: Bool          // CodingKeys: "allow_native", encoded only when true
// DeliverOutcome and SessionLineDelivery.Delivery
case unknown
// SessionLineDelivery.LineKey — an exhaustive switch, no default
var goesNative: Bool           // ask, review, specReview, specReviewQuestion: true; input, workchat, watchmanCorrection: false
// SessionHostClient
static let nativeDeliverTimeout: Duration = .seconds(30)
```

- [ ] **Step 1: Core tests, failing:** `testDeliverRequestEncodesAllowNativeOnlyWhenTrue`, `testUnknownOutcomeDecodes`, `testNativeLimitsMatchTheHost` (reads `internal/sessionhost/testdata/native_limits.json`; app limit equals the file and is above the host's, P22).
- [ ] **Step 2: Client tests, failing:** `testDeliverDropsAllowNativeForAnOldHost`; `testNativeDeliverWaits30Seconds` and `testPasteDeliverStillWaits15Seconds`, with the test clock; `testBrokenNativeDeliverIsUnknown` for a closed connection and for the 30 s limit after the request went out; `testBrokenPasteDeliverIsInterrupted` for a request without `allow_native` and for a host without `native_line` (P25).
- [ ] **Step 3: Delivery tests, failing:** `testGoesNativeForEveryLineKey`, the phone's `watchman-correction:` input key included (P17); `testUnknownIsNotTypedAndNotRetried` (P25); `testHeldNativeReasonIsRetried`; `testReviewLineGoesNativeBesideADraft` (REVIEW-04); `testBrokenNativeLineNeverAsksForReturn`: no `typed`, no paste hint, no `cutOff` entry (P25); `testPasteDoesNotWaitForANativeSend`: while an answer waits for its confirmation a Workchat line of the same session goes out at once and is never `queued` behind it, a Workchat line held before goes at the next state read, two native lines still go one after the other, and on a host without `native_line` all lines share one queue as today (P9).
- [ ] **Step 4: Text tests, failing** (P18, P25): "May not have reached the session. The answer is saved." under an ask; "May not have reached the session. The review is saved." for review and spec review; on the phone "May not have reached the session — the answer is saved on the tower"; in Watchman's journal, `testUnknownDeliveryIsNotAnswered`: an item with the delivery `unknown` reads "may not have reached the session", for an answer and for a review round. And for a held line (P29): `testHeldAnswerThenUnknownTellsTheOwner` in the app: the text under the ask changes from held to the new one; `testHeldDeliveryIsNotAnswered`: a journal answer still `held` reads "Answered, waiting to reach the session", and a held review round "Reviewed, waiting to reach the session"; `testParkedReviewKeepsItsReason`: a parked or handed item reads its reason with `held` and with `unknown`; phone `testLineUnknownReplacesTheHeldCaption`: an ask with `line_unknown` shows the new text in place of "Held until the session is free", also after the app was started again, and an ask without the field shows today's text.
- [ ] **Step 5: Implement.** The existing delivery line shows the new text; no new view. A break or a timeout after a request that carried `allow_native` is `.unknown`; without it, it stays `.interrupted`. `SessionLineDelivery` keeps a second per-session guard for native lines beside `delivering`; a line takes it only when the host announces `native_line`. The host already keeps two pastes apart, so a native line that falls back to the paste is safe beside another one. A held line's retry takes the guard of its own kind too. `WatchmanJournalCopy.outcome` reads `unknown` and `held` only for the outcomes `answered`, `approved` and `changes`; every other outcome, a parked one first of all, keeps its text of today.
- [ ] **Step 6: Run** `make test-swift FILTER='SessionHost|SessionLineDelivery|TerminalCenter|SessionControl|WatchmanCorrect|WatchmanJournal|OwnerAsks|SpecReview|Workchat|Review'`, `make mobile-test MOBILE_FILTER=AskFormTests`, `make lint-swift`. Expected: PASS.
- [ ] **Step 7: Commit** `feat(desktop,mobile): ask and review lines go native, with an "unknown" result (#3436)`.

---

### Task 8: The session feed

**Depends on:** none. **Promises:** P19.

**Files:**
- Create: `internal/peerorigin/peerorigin.go`, `peerorigin_test.go`
- Modify: `internal/sessionfeed/parse.go`, `live.go`, `owner_quote.go`; `cmd/workbench_turn_order.go`; `internal/agentlog/claude.go`; `internal/terminal/transcript.go`
- Test: beside each, with fixtures in the package's own `testdata`

**Interfaces — produces:**

```go
// Unwrap returns the line inside a Claude record written for a message from
// another session. ok is false without a peer origin.
func Unwrap(origin json.RawMessage, text string) (line string, ok bool)
```

- [ ] **Step 1: Tests, failing:**
  - `TestUnwrap`: a peer origin, a human origin, a task notification, no origin, broken JSON.
  - `TestFeedShowsNativeLines`: an agent message, "Ask #N answered", a Watchtower line and an unknown text each give today's entry kind for the same pasted text; the unknown text gives `KindPeer`. The idle and the busy record form both work, and one line written in both forms gives one entry (P19).
  - `TestFeedStillDropsMetaWithoutPeerOrigin`.
  - `TestOwnerQuoteRefusesAPeerRecord` (P19).
  - `TestPeerRecordOpensATurn` (`opensUserTurn`); `TestLiveTurnResetsOnAPeerRecord`.
  - `TestAgentlogPeerPromptIsNotTheOwners`; `TestTerminalTranscriptSkipsPeerLines`.
- [ ] **Step 2: Implement.** Classification stays in `classifyUserText`. Its result for a peer record is never an owner entry.
- [ ] **Step 3: Run** `go test ./internal/peerorigin ./internal/sessionfeed ./internal/agentlog ./internal/terminal` and `go test ./cmd -run 'TurnOrder|OwnerQuote'`. Expected: PASS.
- [ ] **Step 4: Commit** `feat(sessionfeed): native lines show in the feed, never as the owner's words (#3436)`.

---

### Task 9: Notes, contracts, guide

**Depends on:** 6, 7, 8, and 5's result. **Promises:** P20.

**Files:**
- Modify: `docs/inventory/workbench.md` (PROJ-12, PROJ-16, PROJ-23), `docs/inventory/review.md` (REVIEW-04): the amendments in the spec's "Contracts", with the names of the new tests
- Modify: `docs/features/workbench.md`, `go-hub.md`, `agent-bus.md`, `adding-a-harness.md` (how a harness declares and adds a route), `session-chat-feed.md`, `docs/features/README.md`
- Modify: `docs/guide/features/workbench/agents-together.md`, and `workchat.md` in the same folder only where it says that a draft holds a line

- [ ] **Step 1: Write them.** The guide says: Watchtower's messages arrive while you type, your draft stays, your own words from the phone still wait for an empty prompt, and sessions opened before the update change after a restart. Each guide page stays under 8 KB.
- [ ] **Step 2: Run** `go test ./docs/guide` and `bash scripts/leak-check.sh origin/main..HEAD`. Expected: PASS, `clean`.
- [ ] **Step 3: Commit** `docs: native delivery contracts, notes and guide (#3436)`.

---

## Before the PR

- [ ] Take in `origin/main`; run the full gate once: `make test`, `make test-swift`, `make lint-all`, `make mobile-test`, and each other CI job by its own command.
- [ ] Live: one Claude and one Codex session with a multi-line draft each get an agent message and an ask answer from a branch-built daemon and host on a scratch workspace. The draft is unchanged and each line arrives once.
- [ ] Run `go test -race ./internal/codexrun` and `go test ./cmd -run CodexRun` on macOS as part of the local gate. The codexrun process tests (codex-run, its guard, the shim) are darwin-only, and CI's Linux job runs none of them.
- [ ] Final review of the whole branch (`debate-review`, which runs Codex itself), then one PR into main.
