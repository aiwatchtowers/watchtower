# Local Model Setup and Sending When It Is Unavailable: Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The owner sets up a tested local model from Settings, and may allow ticked data to go to Claude or Codex once the local model has been missing for 30 minutes.

**Architecture:** Setup is a CLI worker (`watchtower ai local pull`) with one lock and one state file; a Swift model on `AppState` drives it, tests the model and saves it. Sending is decided in the existing guard (`internal/localonly`): the daemon alone records how long the model has been missing, the guard may then pass a call on, and the last check inside the provider's leaf writes a list entry before the text leaves.

**Tech Stack:** Go 1.26, SQLite (goose), Ollama's native API, SwiftUI, GRDB.

**Spec:** `docs/superpowers/specs/2026-12-25-local-llm-setup-design.md` (ask #1388). Mockup: `docs/design/mockups/local-llm-setup/index.html`, called "the mockup" below; its texts are binding.

## What the code showed (differs from the spec's wording)

**Approval** = changes behaviour, a text, a limit or a contract, so the owner decides with this plan. The others are technical.

| # | Fact | What the plan does | Approval; if refused |
|---|---|---|---|
| F1 | The spec does not say what the sending menu does while **no source is ticked**; the question and the orange line would name nothing | The menu is off in the app until a source is ticked. The terminal saves the choice and prints only `Saved.` So without a tick the choice can be made beforehand **only in the terminal** | **Yes.** Else the menu stays on and both texts say "ticked sources" instead of names |
| F2 | Step 1 has no screen for a server that **hangs or gives no valid answer** without being another program | Screen "Ollama doesn't answer" with the reason of section 3 as its first line and **Check Again** | **Yes.** Else it shows the "another program" text, which can be wrong |
| F3 | "Settings changed while setup saves" (section 5) has no screen. "Test failed" has texts for three causes only | Save refused: title "Couldn't save this setting." (today's CLI text), the CLI's reason, **Try Again** (saves without a new test). If the window is closed by then, the settings row says "Couldn't save this setting." with **Show**, which opens that screen. Another test failure: the "doesn't work yet" screen with the reason as its first line | **Yes.** Else both use "The model didn't answer in time.", which is wrong, and with the window closed the failure stays unseen |
| F4 | The "sent" line has only a plural, and the new notification kind has no name for Settings → Notifications | "1 item sent to Claude or Codex this week" for one; the kind is called "Ticked data is being sent" | **Yes.** Else "1 items", and another name |
| F5 | The AI provider may itself be **Ollama / Local** (also a remote server). Then "the cloud" would be neither Claude nor Codex, against the new LOCAL-01 text. **Only the main provider decides:** a reserve that is on is always the other one of Claude and Codex (`internal/config/ai_routing.go:50`). Claude with reserve Codex and the reverse can both send. Ollama has no reserve, and one that is entered but off is never called; any other combination is an unreadable setting, so the work waits | Ticked data goes only to Claude or Codex; with another main provider it waits. In the app the menu is off and shows **Wait**, below it "Sending needs Claude or Codex as your AI provider."; no question, no orange line, no time in the status. The saved choice is kept: when the provider is Claude or Codex again, it acts again without a question, the orange line is back at once and the 30 minutes start anew. `set --when-unavailable cloud` saves and prints that sentence instead of the orange line's text | **Yes.** Else ticked data goes to whatever provider is set, also a server elsewhere, and LOCAL-01's text, the menu, the question and the orange line have to name it |
| F19 | The spec says "if Muse fails on 48 GB" but not what failing is | The measure in Task 7: valid JSON, no 10-minute timeout, at least 90% of the facts Muse found on 64 GB. So on 48 GB **up to a tenth of those facts may be lost, and Muse is still recommended there**. **Outcome (2026-12-26): no 48 GB Mac was found, setup starts at 64 GB** | **Yes.** Else the owner names the measure; it changes no code |
| F20 | **Pause Sync** stops new cycles, scheduled automations and the plan-limit poll (`internal/daemon/pause.go:12-17`). It does not stop a cycle that already runs, a pressed button or an automation's Run Now: only the daemon asks for the pause (`cmd/sync.go:1240`) | The pause does not stop the count of the 30 minutes either. So a button, Run Now or the running cycle **may send ticked data during the pause**; no new background work does | **Yes.** Else the count stops with the pause and starts anew after it: nothing is sent during a pause, also not by a button |
| F21 | The notification comes once per outage, with the first call that is sent, and that call may hold one source only | It names **all ticked sources**, because the others may follow without another notification. The exact ones of each call are in the list | **Yes.** Else it names the first call's sources, and the others leave without having been named |
| F22 | The download does not keep the Mac awake. After sleep the connection is often broken, which by the spec means "Download failed" | A gap of **more than 2 minutes** between two of the worker's one-second ticks means that the Mac slept. For **5 minutes** after it a broken or silent stream is no failure: the worker asks Ollama again by itself and fails only after that. Without such a gap all stays as in the spec | **Yes.** Else a download over sleep often ends as "Download failed", and the owner presses **Try Again** |
| F23 | An organization may forbid **Claude and Codex themselves** (`AllowedAIProviders`). The leaf then refuses every call, but the menu and the orange line would still promise sending | `cloud_allowed` and `SendingAllowed` are false also when policy forbids the main provider and, if a reserve is on, the reserve too (`policy.ProviderAllowed`). The app shows the state it has for the managed key: locked on Wait, "Managed by your organization". If one of the two may be called, sending stays possible | **Yes.** Else the screen promises sending that never happens; no data leaves in either case |
| F6 | The guard test `TestLocal_NotReadyWaits` (LOCAL-01) uses plain errors and expects "Local server isn't running" | A check result with **no kind set** keeps that text and never counts as missing. Production sets a kind on every path, with a test for it. No guard test changes, and `cmd/ai_local_test.go:134` need not either | No |
| F7 | Failures after sending get new texts (section 3), so tests outside LOCAL-01's guard list change: `TestLocal_ServerTroubleWaits`, `TestLocal_ErrorAndNoAnswerWaits`, `TestLocal_TimeoutAsksWhetherTheServerWorks`, `TestNotSent` | Task 1 changes their expected reason, nothing else | No |
| F8 | A name with two loopback addresses: Go's dialer reports only one of the errors | On a refusal every loopback address is dialled by itself; missing only if all refuse | No |
| F9 | The check in `digest.WithSendCheck` does not know the provider, and one-off commands (`legacyCLIGenerator`) have no check | A second hook, `digest.WithProviderNote`; every leaf calls it, then `CheckSend`. A call of ticked data with no provider noted is refused | No |
| F10 | With one cap mark around the whole call, "sent" stays set while the reserve waits for a worker | A nested `WithCapMark` starts the outer mark's "sent" anew, so it belongs to the attempt that runs | No |
| F11 | "Does it stay local?" and "is sending open?" asked one after the other can disagree | One question: `digest.PlanCall` | No |
| F12 | The guard has no database, and the notification has two texts but the tables hold no cause | The guard opens the existing file on first use, like `ledgerFallback` (`cmd/llmusage_wiring.go`), without migrating. `ai_local_sent` gets one more column, `reason` | No |
| F13 | Migration 00257 is not free: a branch not merged yet uses 00255–00258 | `NNNNN` = next free number on `main` at the task; checked again over all branches before the merge | No |
| F14 | `CLIRunner` returns output only at the end | The download runs through `CodeCLIProcess` with line streaming, as `HubPairCLIStreamer` does | No |
| F15 | A dead pipe is noticed only at the next write | The worker prints its state once a second, also without progress, so it ends within a second or two of the app | No |
| F16 | LOCAL-01's list of exceptions has five entries on `feature/lor-t18-docs` | The new one is number 6, as in the spec. Checked again after the rebase; another number changes the contract's text and goes to the owner | Only if it moved |
| F17 | Ollama's source (main branch, 2026-12-25) cleans old cache files also with `OLLAMA_KV_CACHE_DISK_SIZE=0`, by age and size, while it runs. Its FAQ says to restart Ollama after `launchctl setenv`, and nothing about a restart of the Mac | Task 7 checks both by hand; the guide says what was seen | No |
| F18 | Bundle identifier of Ollama's app: `com.electron.ollama` (its `Info.plist` in the public repository) | Used as is; Task 7 checks it on an installed copy | No |

If the owner refuses **D8**, Tasks 8–17 are dropped; Tasks 1–7, 18 (without the contracts' sending parts) and 19 ship setup alone.

## Branch and start

- Work starts when the first version (`feature/local-only-raw-data`) is in `main`. Merge fresh `origin/main` into `feature/local-llm-setup` first; it is the umbrella branch, and no part of it reaches `main` before Task 19.
- Then recheck: every cited line; that `docs/inventory/local-only.md`, its exceptions (F16) and the proof files `cmd/local_only_proof_*_test.go` are there; the cache sentence in the settings section (already in the first version, do not add it twice); free migration numbers (F13); how the always-on host gets the setting (`internal/config/local_only_copy.go`).
- A difference that changes behaviour or a contract goes to the owner before the task that needs it.

## Global Constraints

- Default is **Wait**. With it, behaviour is that of the first version, byte for byte in prompts and routing.
- Numbers: missing for **30 min**; a look every **1 min**; a gap over **2 min** restarts the count; `seen` valid for **2 min**; no progress for **5 min**; a gap over **2 min** in a download means sleep, then **5 min** of new tries (F22); **10 GB** spare; **10 min** in all for a cloud call of ticked data; list kept **30 days**, count over **7 days**. Tests inject them; none is a setting.
- Whatever is unclear waits: unreadable setting, row or table, an old database, an unknown answer, a failed list entry.
- Lists, logs and errors hold no text and no ids of messages.
- User texts are exactly those of the spec and the mockup. Model names come from the JSON list, never from Swift.
- LLMTRANSPORT-01: no new comparison with a provider name outside adapters.
- A guard test (LOCAL-01, LOCAL-02, POLICY, NOTIFY, LLMUSAGE, BGAI) that needs a change **stops the task**; ask the owner.
- Test servers are local stubs; no test calls a real Ollama, Claude or Codex. Tests that start processes reap the process group in `t.Cleanup`.
- Task checks: `go test ./internal/<pkg>`, `go test ./cmd -run '<names>'`, `make test-swift FILTER=…`, `make lint-diff`. The full gate runs once, in Task 19.
- Every new `ai local` command gets its row in `cmd/local_only_guard_test.go` (`localOnlyDecisions` or `testdata/local_only_silent_commands.txt`) and in `cmd/audit_cli_test.go`, in the task that adds it (LOCAL-02).

## Review Focus

- The setting returns to Wait while a call waits for a worker → it is not sent and no entry is written (Task 12).
- Attempt 1 at Claude sent the text, Codex waits for a worker, the 10 minutes end → counted as not sent; the entry of attempt 1 stays (Tasks 10, 12).
- The Mac wakes after 8 hours with Ollama closed → nothing is sent for another 30 minutes (Task 11).
- The local model comes back between planning and sending, three cycles in a row → nothing is skipped (Task 13).
- The Mac sleeps during a download and wakes without a network → 5 minutes of tries, then one failure; a cancel in that time still works (Task 3).
- The model passes its test with the window closed and the save is refused → the settings row says so (Tasks 5, 6).
- The main provider changes to Ollama while sending is open → nothing is sent, and nothing on the screen promises it (Tasks 11, 12, 14, 15).
- Cancel is pressed in one window while the other one follows → neither continues (Task 3).
- The app is updated while the daemon is still the old version → no row is written, so nothing is sent (Task 11).

## Tasks

### Task 1: Ollama's answers and the guard's reasons told apart

**Depends on:** none

**Files:** Modify `internal/ollama/{local,httpclient,client}.go`, `internal/localonly/{generator,check,wait}.go`, `internal/localonly/testdata/reason_texts.json`, `cmd/ai_local.go`, `WatchtowerDesktop/…/CLIRunner.swift` (`localWaitTexts`); tests beside each.

**Interfaces — produces:**
- `type ollama.Answer string`: `AnswerUnknown` (zero value), `AnswerReady`, `AnswerRefused`, `AnswerNoModel`, `AnswerLate`, `AnswerInvalid`, `AnswerElsewhere`; field `State.Answer`, set by `CheckOnThisMac`, `CheckLocal`, `CheckLoaded`, `Look`, with an error too
- `func ollama.AnswerOf(err error) Answer` — for a call that failed after it was sent
- `localonly.ServerSlow` (`server_slow`, "Local server is slow to answer"), `ServerInvalid` (`server_invalid`, "Local server gives no valid answer"), `ModelBack` (`model_back`, "The local model is back. Try again.")
- `Waiting.Missing bool` — true only when a check **before** sending gave `AnswerRefused` or `AnswerNoModel`

Decisions: `AnswerUnknown` → `ServerDown`, `Missing` false (F6). `AnswerLate` covers our own time limit only, not a cancelled caller. The three reasons go into Go, the shared JSON and Swift in one commit. The menu's reason for being empty (`noModelsText`) uses the same mapping. `internal/agentloop/local.go` keeps its behaviour.

- [ ] Failing tests in `internal/ollama`: `TestAnswer_EachResult`, one row per line of the spec's table (refused; list without the model; no answer in time; connection cut; another program; HTTP 500; unreadable list; model not described; model in the cloud; address elsewhere, which gets no request); `TestAnswer_TwoAddressesBothMustRefuse` (one refuses and one hangs → not refused; both refuse → refused); `TestAnswer_NoErrorPathLeavesItUnknown`.
- [ ] Failing tests in `internal/localonly`: `TestWaiting_MissingOnlyBeforeSending` (every reason; the same refusal after sending has `Missing` false); `TestReason_EveryOneHasItsText` gets three rows; the tests of F7 get their new reasons.
- [ ] Failing tests elsewhere: `cmd` status and empty menu name the new reasons; `CLIRunnerTests` compares the shared list; a recap and a Catch-Up run that fail with each new reason wait and are not marked failed.
- [ ] Implement. `go test ./internal/ollama ./internal/localonly ./internal/agentloop ./internal/meeting ./internal/catchup`, `go test ./cmd -run 'AILocal|LocalOnly|LocalWait'`, `make test-swift FILTER=CLIRunnerTests`. `git diff` shows no change in a LOCAL-01 guard test. Commit.

### Task 2: The model list and `ai local models`

**Depends on:** 1

**Files:** Create `internal/localsetup/{models.json,models.go,machine.go,judge.go}`, `cmd/ai_local_models.go`, tests; modify `internal/ollama/local.go` (version).

**Interfaces — produces:**
- `localsetup.Model{Name, Tag string; DownloadGB, MinMemoryGB int; MinOllama, Line string}`; `func Models() []Model`; `func Find(nameOrTag string) (Model, bool)`
- `localsetup.Machine{MemoryGB int; FreeBytes int64}`; `func ReadMachine(home string) (Machine, error)`
- `func Judge(models []Model, m Machine, installed []string, version string) []Judged` with `Judged{Model; Installed, FitsMemory, FitsDisk, NeedsNewerOllama, Recommended bool}`
- `func ollama.Version(ctx context.Context, baseURL string) (string, error)` (`GET /api/version`)
- `ai local models --json`: `{"models":[{"name","tag","line","download_gb","min_memory_gb","min_ollama","installed","fits_memory","fits_disk","needs_newer_ollama","recommended"}],"ollama":"ready|refused|slow|invalid|elsewhere","ollama_text","version","server","memory_gb","free_gb","allowed"}`; `models` is never `null`

| Name | Tag | Download | Memory | Ollama | Line |
|---|---|---|---|---|---|
| Muse Glimmer 1.5 | `muse-glimmer-1.5:30b` | 19 GB | 64 GB | 0.40.25 | The most accurate in our tests. Slower. |
| Qwen 4 35B | `qwen4:35b-a3b-nvfp4` | 36 GB | 64 GB | 0.40.21 | The fastest in our tests. Sometimes puts Chinese characters into answers. |

Decisions: memory is `hw.memsize` in GiB, rounded down; disk and download are decimal GB, free space of the home folder's disk. On Linux memory comes from `sysinfo`. An installed model needs no disk space. A version that cannot be read or compared sets `needs_newer_ollama` false. "Recommended" is the first that fits memory, whatever the disk says.

- [ ] Failing tests: `TestJudge_Memory` (63: none; 64: both, Muse recommended); `TestJudge_Disk` (28 GB free: Muse does not fit; 29: fits; installed: fits with 1 GB); `TestJudge_Version` (0.40.10, 0.40.25, 0.41.0, empty, "dev-build"); `TestModels_ListIsValid` (unique tags, all fields set); `TestAILocalModels_JSON` for each value of `ollama`, and that an address elsewhere gets no request.
- [ ] Implement, guard rows. `go test ./internal/localsetup ./internal/ollama`, `go test ./cmd -run 'AILocalModels|LocalOnly|Audit'`. Commit.

### Task 3: The download worker, `ai local pull`

**Depends on:** 2

**Files:** Create `internal/ollama/pull.go`, `internal/localsetup/{pull.go,pull_state.go}`, `cmd/ai_local_pull.go`, tests; modify `internal/llmusage/leaves_test.go` (`knownNonLLMHTTP`: "the model download: nothing is generated").

**Interfaces — produces:**
- `func ollama.Pull(ctx context.Context, baseURL, model string, progress func(PullProgress)) error`; `PullProgress{Status string; Done, Total int64}` summed over Ollama's parts
- `localsetup.PullState{ID, Model, State string; Done, Total int64; Error, ErrorKind string}`; `State`: `running`, `done`, `failed`, `cancelled`; `ErrorKind`: `offline`, `stalled`, `policy`, `other`
- `func ReadPull(dir string) (state PullState, live, ok bool)` — `live`: the lock is held; a damaged file is `ok` false
- `Puller{Dir string; Pull …; Allowed func() error; Machine …; Now …; Stall, SleepGap, WakeWindow time.Duration; Ticks <-chan time.Time}` with `Run(ctx, Model, func(PullState)) (PullState, error)` and `Cancel(ctx) (PullState, error)`
- `ai local pull <name or tag> [--json]`: one `PullState` per line, at least once a second; exit 0 only for `done`. `ai local pull --cancel`

Decisions:
- Files, lock and rules exactly as in the spec's section 2, mode 0600, through `internal/fsutil`. The order of a follower that gets the lock: cancel file first, then the state. `Cancel` returns when the state is final; it also puts a `failed` or stopped download away as `cancelled`.
- Before the lock: `refuseUnderAgent`, policy, loopback address, memory, disk. Refusal of memory: "No tested model fits this Mac" or, for one model, "Needs more memory than this Mac has."; of the disk: the mockup's sentence; of another model: "Muse Glimmer 1.5 is already downloading" with the running one's name. Only listed models are downloaded.
- The worker reads the policy again every 30 s and stops with `policy`.
- `offline` is recognised by Ollama's own message (name lookup failed, network unreachable, or no route); everything else is `other` with Ollama's words. Task 7 checks the real message. `stalled` has the text "The download isn't moving".
- **Sleep** (F22). The worker compares wall-clock times (`Round(0)`; the monotonic clock stands still in sleep) at every tick **and when a stream breaks**, since the break can arrive before the first tick after waking. A gap over `SleepGap` (2 min) opens a window of `WakeWindow` (5 min), and the time without progress counts from the waking. In the window every break is followed by a new request, 10 s later; a stream without a line for 30 s is ended and counts as a break, except when all bytes are there and Ollama is checking them. Progress does not close the window. When it is over, the ordinary rules hold: if no stream runs by then, the last error decides (`offline` or `other`); if the last one was silent, `stalled`. Another sleep opens a new window. All the time the state is `running` with the same id, a line goes out every second, and cancel, policy and the dead pipe work as always.
- A signal or a dead pipe ends the process without a final state: `running` with a free lock means stopped.

- [ ] Failing tests, one process: `TestPull_StreamClosesThenContinues`; `TestPull_StallsAfterTheLimit`; `TestPull_Offline`, `TestPull_DiskFull` (Ollama's words kept); `TestPull_TagIsGone`; `TestPull_RefusesMemoryAndDisk` (47 GB; 28 GB free), no request made; `TestPull_PolicyInTheMiddle`; `TestPull_DamagedStateIsAbsent`; `TestPull_OldCancelFileIsIgnored`, `TestPull_LateCancelOfAnOldID`; `TestCancel_NoWorker`, `TestCancel_AfterDoneStaysDone`, `TestCancel_PutsAFailedOneAway`; `TestPull_WritesAtMostOncePerSecond`.
- [ ] Failing tests of sleep, with a fake clock and fake ticks: `TestPull_SleepThenGoesOn` (gap of 2:01, the stream breaks, the next request answers → `done`, same id, never `failed`; also when the break comes before the tick, and 20 s after it); `TestPull_SleepSilentStream` (ended after 30 s, asked again; not while all bytes are there); `TestPull_SleepNoNetwork` (`running` at 4:59, then `offline`; the same with a silent server → `stalled`, with another error → `other`); `TestPull_SleepAgainInTheWindow` (a new 5 minutes); `TestPull_BreakWithoutAGap` (failed at once, one request; a gap of exactly 2:00 too); `TestPull_BreakAfterTheWindow` (failed at once); `TestPull_CancelAndPolicyInTheWindow`.
- [ ] Failing tests, two processes: `TestPullProcess_SecondFollowsAndTakesOver` (first killed: the second goes on with the same id); `TestPullProcess_OtherModelRefused`; `TestPullProcess_CancelDuringProgress` (50 rounds: always ends `cancelled`); `TestPullProcess_CancelWithAFollower` and `…_WorkerKilledRightAfterCancel` (nobody continues); `TestPullProcess_EndsWhenTheParentDies` (also with a silent server, within 3 s).
- [ ] Implement, guard rows, refusal under each agent marker. `go test ./internal/localsetup ./internal/ollama ./internal/llmusage`, once with `-race` for `localsetup`; `go test ./cmd -run 'AILocalPull|LocalOnly|Audit'`. Commit.

### Task 4: Testing an unsaved model; setup in the status

**Depends on:** 3

**Files:** Modify `cmd/ai_local.go`, `internal/localonly/check.go`; tests.

**Interfaces — produces:**
- `ai local test [--model <name>] --json`: `{ok,text,context_tokens,reason}`; `reason` is a `localonly` reason, `timed_out` or empty
- `status --json`: `download` = `{"id","model","name","state","done","total","error","error_kind"}` or `null`; `state` is `running`, `stopped` or `failed` (`done` and `cancelled` give `null`)
- `status --json`: `model_names`, a map from tag to list name

Decisions: `--model` replaces only the model; server, battery rule, policy, 5 minutes stay. With the switch off and no model, `text` is "Set up a local model to turn this on" if Ollama lists nothing or does not answer, else "Choose a local model to turn this on". It replaces the server's trouble in that state only.

- [ ] Failing tests: `TestAILocalTest_ModelFlagSavesNothing` (config file unchanged, the stub was asked for that model); `TestAILocalTest_Reason` (battery, context 8k, no answer within a short limit, server refused); `TestAILocalStatus_Download` (running, stopped, failed, done, cancelled, damaged); `TestAILocalStatus_NoModelYet` (both texts, and that a chosen model keeps today's); no field removed.
- [ ] Implement. `go test ./internal/localonly`, `go test ./cmd -run 'AILocal'`. Commit.

### Task 5: The setup model in the app

**Depends on:** 2, 3, 4

**Files:** Create `WatchtowerCore/Services/{LocalModelSetup,LocalModelList}.swift`, `Sources/Services/{OllamaApp,LocalModelPullStreamer}.swift`, `Tests/Core/LocalModelSetupTests.swift`, `Tests/LocalModelPullStreamerTests.swift`; modify `App/AppState.swift`, `LocalOnlyStatus.swift`.

**Interfaces — produces:**
- `@MainActor @Observable LocalModelSetup` on `AppState`, with `step: Step`, `row: Row?`, `open()`, `sheetClosed()`, `cancel()`, `choose(_:)`, `startDownload()`, `cancelDownload()`, `retry()`, `useThisMac()`, `openOllama()`
- `Step`: `.tooLittleMemory`, `.notFound`, `.notRunning`, `.didNotStart`, `.otherComputer`, `.noValidAnswer(text)`, `.forbidden`, `.choose`, `.updateOllama`, `.downloading`, `.stopped`, `.offline`, `.failed(message)`, `.testing`, `.testFailed(reason, text)`, `.saveFailed(text)`, `.ready`
- `Row`: `.downloading(percent)`, `.stopped`, `.failed`, `.testing`, `.testFailed`, `.saveFailed`
- `protocol OllamaAppProviding { var isInstalled: Bool { get }; func open() async -> Bool; func openSite() }` (`NSWorkspace`, identifier `com.electron.ollama`)
- `protocol LocalModelPulling { func start(model: String) -> AsyncThrowingStream<PullLine, Error>; func stop() }`

Decisions:
- Order at `open()`: policy, memory, address, server, then the list. The step comes from `models --json` and `status --json`; Swift judges nothing itself except whether Ollama's app is there.
- Polling every 2 s only while the sheet is open on a "Looking for Ollama" or "Waiting for the new version" screen. `.didNotStart` after 30 s; it keeps looking.
- `sheetClosed()` stops the polling only; `cancel()` during a test ends the test and saves nothing. After `done` the model tests and saves by itself, also with the sheet closed; before the save it asks the policy again. A test, once passed, is kept, so `.saveFailed` retries only the save. A refused save sets the row to `.saveFailed`, with the sheet open or closed; the row goes after a save or `cancel()`.
- While `row` is set, `open()` (also behind **Show**) goes straight to its step. `.saveFailed(text)` holds the CLI's reason, empty when it only repeats the title.
- After `cancelled`, from either copy, the step is `.choose` and no test starts. `useThisMac()` runs `ai local set --server ""`.
- "about N minutes left" is a mean over the last 30 s, left out until there are 10 s of data.
- The app at start reads the state once: `running` with a free lock shows **Download stopped**, nothing starts by itself.

- [ ] Failing model tests with a fake CLI, streamer and Ollama app: `testEveryStep` (one case per step, the exact command list); `testDownloadSurvivesClosingTheSheet` (start → close → test → saved → open shows ready); `testNoPollingWhileClosed`; `testCancelledElsewhereGoesToTheList`; `testDoneAfterCancelStartsNoTest`; `testClosedBeforeTheTest` (Installed; **Use This Model** tests); `testTestCancelledOrTimedOutSavesNothing`; `testSaveRefusedKeepsTheResult`; `testSaveRefusedWithTheSheetClosed` (closed → test passes → `set` refused → row `.saveFailed`; `open()` → step `.saveFailed` with the reason; `retry()` → exactly one more command, `set`, no `test`; saved → row gone; refused again → same step); `testPolicyBeforeTheSave`; `testSettingUpNeverTurnsTheSwitchOn` (no `--on`, no source in any command); `testReplacingKeepsTheOldModelUntilTheSave`.
- [ ] Streamer tests with a stub binary: lines arrive one by one; `stop()` and deinit end the whole process group.
- [ ] Implement. `make test-swift FILTER='LocalModelSetupTests|LocalModelPullStreamerTests'`. Commit.

### Task 6: The setup window and the settings row

**Depends on:** 5

**Files:** Create `Views/Settings/LocalModelSetupSheet.swift`, `Tests/DesignShots/DesignShotFixtures+LocalModelSetup.swift`; modify `LocalOnlySettingsSection.swift`, `LocalOnlyStatus.swift`, `DesignShotCatalog`.

Decisions: a sheet, because it is a short blocking flow (style guide); kit components only, one prominent button. The Local model row: **Set Up Local Model…** alone when Ollama lists nothing and none is chosen, **Set Up…** plus the menu otherwise, the row states with **Show** while `row` is set; for `.saveFailed` the text is "Couldn't save this setting." (F3). The menu shows `model_names` and tags for others. The section observes `LocalModelSetup` from `AppState`, never a view-local copy. The cache sentence is the first version's constant.

- [ ] Failing tests: `testRowStates` (all six, with **Show**); `testMenuNamesAndTags`; `testNoModelStatusTexts`; `testSheetTexts`, one case per shot of `ollama`, `models` and `download`, title, body and buttons compared with the mockup, which has the F2 screens in `ollama` and the F3 screens and row in `download`.
- [ ] Implement; `make desktop-shots` for every state of the three shots, F2 and F3 included, light and dark, compared with the mockup. `make test-swift FILTER='LocalOnlySettings|LocalModelSetup'`. Commit.

### Task 7: Checks on real Macs

**Depends on:** 2, 3, 4 (the CLI is enough). Runs beside other tasks. No repository file except the list and its texts.

**The 48 GB rule.** `ai local pull` and `ai local test` with Muse on a Mac with 48 GB, then the tasks of the spec's "Why no small models" on the same made-up texts. **Pass** (F19): every answer is valid JSON, no request ends by the 10-minute limit, and on each task Muse finds at least 90% of the facts it found on 64 GB. **If it fails, or no such Mac is found before Task 19:** Muse's `min_memory_gb` becomes 64, and "48 GB" becomes "64 GB" in the "No tested model fits this Mac" text, the guide and the shots; the 48 GB shot goes. Tell the owner either way. **Outcome (2026-12-26): no 48 GB Mac was found, setup starts at 64 GB.**

- [ ] Run it; results go to the board, not the repository. Apply the rule.
- [ ] On any Mac with Ollama's app: the bundle identifier (F18); Ollama's message without internet (`offline`, Task 3) and with a full disk; a stopped download goes on, before and after Ollama's restart.
- [ ] `OLLAMA_KV_CACHE_DISK_SIZE=0` through `launchctl setenv` (F17): new files after Ollama's restart; whether it holds after a restart of the Mac; whether old files go within 24 hours. The answers go to Task 18.
- [ ] A correction this brings to Tasks 2–3 is its own commit with its test.

### Task 8: The choice, its command and the managed key

**Depends on:** none

**Files:** Modify `internal/config/{config,local_only_write}.go`, `internal/providers/{config,capabilities}.go` (`RoutingRevision`; the new function), `cmd/ai_local_set.go`, `internal/policy/{policy,keys}.go`, `internal/policy/testdata/policy_cases.json`, `ManagedPolicy.swift`, `docs/mdm/keys.json` (generated), `docs/examples/watchtower-policy.mobileconfig`; tests.

**Interfaces — produces:**
- `LocalOnlyConfig.WhenUnavailable string`, key `when_unavailable`; `func (c LocalOnlyConfig) SendsWhenUnavailable() bool` — true only for exactly `cloud`
- `policy.Policy.CloudWhenLocalUnavailableAllowed() bool`, managed key `AllowCloudWhenLocalUnavailable`: absent → true, wrong type → false; the Swift twin
- `ai local set --when-unavailable wait|cloud`
- `func providers.TakesTicked(id string) bool` — ticked data may be sent to this provider: `RunsChild`, with `""` as the default provider (`RunsChild("")` is false). The one rule for F5 in Tasks 8, 11, 12 and 14

Decisions: an unknown word loads as Wait and is no error. The key is read from the file only and is not in `LocalOnlyCopy`. `RoutingRevision` keeps today's value when the key is absent or `wait`. On an always-on host the flag is refused with today's words; under a forbidding managed key, or when the organization forbids every provider that could be called (F23), `cloud` is refused with "Managed by your organization" and `wait` is allowed; when local AI itself is forbidden, the same. Terminal output of `cloud`: `Saved.` and the orange line's text with the ticked sources' names (F1). If the main provider in the file does not take ticked data (F5): `Saved.` and "Sending needs Claude or Codex as your AI provider.", with or without a tick, and no orange text.

- [ ] Failing tests: `TestLocalOnly_WhenUnavailable` (absent, `wait`, `cloud`, `Cloud`, `yes`, a list → only `cloud` sends); environment variable ignored; `TestRewriteLocalOnly_KeepsWhenUnavailable` (written back by the old key list too; switch off and on keeps it); `TestRoutingRevision_ChangesWithLocalOnly` gets a row, and the default revision is unchanged; `TestLocalOnlyCopy_LeavesOutTheChoice`; `TestAILocalSet_WhenUnavailable` (Claude and Codex forbidden by the organization: refused, nothing saved; one of the two allowed: saved; output with one, two and three sources and none; agent markers; always-on host; both policies; a save beside a concurrent write is refused as today).
- [ ] Failing tests for F5: `TestTakesTicked` (over the whole registry exactly Claude and Codex; empty → yes; unknown → no; a new provider that would pass goes to the owner, since LOCAL-01 names two); `TestAILocalSet_CloudWithAnotherProvider` (Ollama: saved, both lines, no orange text, also without a tick; Claude with reserve Codex, the reverse, and each with the reserve off: the orange text; `wait` prints only `Saved.`).
- [ ] Policy: a row for the key in `TestPolicy01_WrongTypesFailClosed` and in every case of the shared fixture, Go and Swift. Adding rows is an extension; changing an existing expectation stops the task.
- [ ] Implement, regenerate `keys.json`. `go test ./internal/config ./internal/providers ./internal/policy`, `go test ./cmd -run 'AILocalSet|Config|Policy'`, `make test-swift FILTER=ManagedPolicy`. Commit.

### Task 9: Tables for the outage and the list

**Depends on:** none. Follow the `add-migration` skill.

**Files:** Create `internal/db/migrations/NNNNN_ai_local_outage.sql` (F13), `internal/db/ai_local_outage.go`, test; modify `schema.sql`, `TestAllTablesExist`, the golden files, `TestDatabase+Schema.swift` (generated), `internal/aoh/journal/tables.go`, its `testdata/classes.golden`, `internal/daemon/local_state.go`.

**Interfaces — produces** (`ai_local_outage`: `id` fixed to 1 by CHECK, `since`, `seen`; `ai_local_sent`: `id`, `at`, `tag`, `sources` (JSON array), `provider`, `outage`, `reason`; index on `at`):
- `type LocalOutage struct{ Since, Seen time.Time }`; `LocalOutage() (o LocalOutage, ok bool, err error)`
- `SaveLocalOutage(o LocalOutage) error`; `ClearLocalOutage() error`
- `type LocalSent struct{ ID int64; At time.Time; Tag string; Sources []string; Provider, Outage, Reason string }`
- `AddLocalSent(s LocalSent) error`; `ListLocalSent(since time.Time) ([]LocalSent, error)`, newest first, never nil; `CountLocalSent(since time.Time) (int, error)`; `PruneLocalSent(before time.Time) error`

Decisions: times are UTC in the format of `ai_local_state`. `outage` is the `since` text; `reason` is `server_down` or `model_missing`. Both tables are `HostLocal`. `phaseLocalState` prunes at 30 days.

- [ ] Failing tests: one row only; round trip of times across a time-zone change; `AddLocalSent` on a read-only database fails; prune keeps 29 days and removes 31; count at the 7-day edge; the purge of an account leaves both tables alone.
- [ ] Implement, regenerate. `go test ./internal/db ./internal/aoh/journal ./internal/daemon`. Commit.

### Task 10: Hooks around a call

**Depends on:** none

**Files:** Modify `internal/digest/{send_check,timeout_generator,local_split}.go`, `cmd/provider_policy.go`, `cmd/generator.go`, `cmd/generator_wiring_test.go` (its helper unwraps one more layer; not a guard test).

**Interfaces — produces:**
- `func digest.WithProviderNote(ctx context.Context, note func(provider string)) context.Context`; `func digest.NoteProvider(ctx context.Context, provider string)`
- `func digest.WithCloudPlan(ctx context.Context) context.Context`; `func digest.CloudPlanned(ctx context.Context) bool`
- `func digest.PlanCall(ctx context.Context, gen Generator) (planned context.Context, local bool)` — asks the generator's `PlanCall` if it has one, else `ctx, StaysLocal(ctx, gen)`
- `digest.WithCapMark`: a nested mark resets the outer one's "sent" (F10)

Decisions: the order in a leaf is consent, policy, `NoteProvider`, `CheckSend`, call. `legacyCLIGenerator` keeps its checks at construction and gets a leaf wrapper with only the last three steps, so its concurrency and texts stay. Images need no hook: images of ticked sources are never sent.

- [ ] Failing tests: `TestEveryLeaf_NotesTheProviderBeforeTheCheck` (routed, reserve, pooled, bounded, one-off, `workbench_askguard_stop`), each with a check that refuses: the stub gets no call; `TestCapMark_BelongsToTheAttempt` (first sent and failed, second not sent at the limit → `HitCallCap` false; second sent → true); every existing cap-mark test unchanged; `TestPlanCall_FallsBackToStaysLocal`.
- [ ] Implement. `go test ./internal/digest ./internal/providerrouting`, `go test ./cmd -run 'Generator|Provider|Leaf|AskGuard'`. Commit.

### Task 11: Counting the 30 minutes

**Depends on:** 1, 8, 9

**Files:** Create `internal/localonly/outage.go`, test, `cmd/local_outage_daemon.go`; modify `cmd/sync.go` and `internal/daemon/daemon.go` (a goroutine beside the loop, as `startPlanUsage`).

**Interfaces — produces:**
- `localonly.Outage{Since, Seen time.Time}`; `func (o Outage) OpensAt() time.Time`; `func (o Outage) Open(now time.Time) bool`
- `localonly.OutageWatch{Settings, Allowed, Check, Load, Save, Clear, Now, Logf}` with `Look(ctx)` (one look) and `Run(ctx)` (once a minute)
- `func localonly.SendingAllowed(ai config.AIConfig) bool` — switch on, a source ticked, `cloud` chosen, managed key and local AI allowed, `providers.TakesTicked` of the main provider in the file (F5; the reserve is not asked); the always-on host is excluded by the caller

Decisions: the daemon clears the row at start, before its first look. It looks only while `SendingAllowed`; when that ends it clears the row. One look has a 10 s limit. The daemon's sync pause does not stop it (F20): it is not wrapped in `runUnlessPaused`. Failing to save or clear is logged; a row that cannot be cleared grows old in 2 minutes. The clock is the wall clock: `now.Round(0)`.

- [ ] Failing tests with a fake clock: `TestOutage_OpensAfter30Minutes` (29:59 no, 30:00 yes; `seen` 2:01 old no; `seen` in the future no); `TestWatch_RestartsTheCount`, one case each: sleep, dark wake (one look per 15 min), login, clock forward, clock back, all at minute 29; one good look between; `TestWatch_OnlyMissingCounts`, one case per `Answer`; `TestSendingAllowed_ProvidersForbidden` (main only, reserve only, both; with the reserve on and off); `TestWatch_ConditionsEnd` (each part of `SendingAllowed` turned off, the main provider set to Ollama included → row gone, no request made; provider back → a new `since`); `TestSendingAllowed_Provider` (Claude and Codex, each with the other as reserve on and off → yes; Ollama, also with Claude entered as a reserve that is off → no); `TestWatch_RunsWhileSyncIsPaused` (in `internal/daemon`); `TestWatch_DaemonStartClears`; `TestWatch_RowCannotBeWritten` (logged, nothing open); the daemon stops the goroutine on shutdown.
- [ ] Implement. `go test -race ./internal/localonly -run Outage`, `go test ./internal/daemon`, `go test ./cmd -run Outage`. Commit.

### Task 12: The guard sends

**Depends on:** 1, 8, 9, 10, 11

**Files:** Create `internal/localonly/send.go`, test; modify `internal/localonly/{select,generator,lock}.go`, `cmd/local_only.go`.

**Interfaces — produces:** in `localonly.Deps`:
- `HostWaits func() bool` — this is an always-on host (nil: true, so an unwired guard never sends)
- `Outage func(ctx context.Context) (Outage, bool, error)`
- `RecordSent func(ctx context.Context, e SentEntry) error`; `SentEntry{At time.Time; Tag string; Sources []string; Provider, Reason string; Outage time.Time}`

The guard implements `PlanCall`; `StaysLocal` and `RoutingPreflight` answer as for a cloud call while sending is open.

Decisions:
- **Order.** Today's local path runs first. Only an error with `Missing` can go on, and only if the call is not shortened, `SendingAllowed`, not `HostWaits`, and the outage is open. Carried text (`CloudOnly`) and images stay refused.
- **Lock.** Missing found before the lock takes it now; missing found under the lock keeps it. The wait has today's limits and order (button first, `WithoutQueue` → busy). Waiting for a pool worker happens with the lock held.
- **10 minutes** from getting the lock, with `WithCapMark` set by the guard. The caller's own shorter deadline does not count, as for a local call; its cancel does.
- **Last check**, once per attempt, inside `CheckSend`, after the check already on the context: settings, then sending conditions, then the noted provider with `TakesTicked` (F5, F9; it can differ from the file's, for example with `--provider`), then the entry. Unticked meanwhile → nil and no entry. Not open any more: planned for the cloud → `Waiting{ModelBack}`; else the original reason. The entry fails → `Waiting` with the original reason, logged with the tag and the database error.
- **At the limit:** text not sent → `Waiting` with the original reason, `HitCallCap` false; sent → `HitCallCap` true.
- **`WithCloudPlan` and the call must stay:** `Waiting{ModelBack}` before anything is asked or measured. Without the mark it runs locally.
- **Database:** opened by path on first use, read and written with the busy time of `ledgerFallback`; no migration; no file, no table → not open.
- A cloud failure is returned as it is: no local attempt is counted.

- [ ] Failing tests, `internal/localonly`: `TestSend_OnlyWhenOpen`; `TestSend_NeverFor` — battery, context, busy, policy, consent, unread settings, slow, invalid, elsewhere, unknown error, model does not load, item timeout, too long, shortened, carried text, image, always-on host, main provider Ollama, `--provider ollama` with Claude in the file: each with `cloud` chosen and the row old enough, the cloud stub gets no call; `TestSend_LastCheckDecides` (choice, tick, policy, server back, row old; changed while waiting for the lock, and for a worker); `TestSend_EntryBeforeText` (order; one per attempt; reserve = two entries; entry fails = no call); `TestSend_NoProviderNoted`.
- [ ] `TestSend_TenMinutes` with short limits: hanging cloud, a button and a background call behind it (the button ends "busy", the local model then goes on); sent → `HitCallCap`; never got a worker → not, no entry; with and without the reserve. `TestSend_PlannedButBack` (neither model gets it, whatever its length; unplanned runs locally). `TestSend_CloudFailureKeepsItsPlace` (provider error, both out of quota).
- [ ] `TestSend_ButtonWhileSyncIsPaused` in `cmd` (F20): the pause file is there, sending is open, a one-off command → sent, with an entry.
- [ ] Processes: `TestSendProcess_OneAtATime`; `TestSendProcess_KilledAfterTheEntry` (entry stays, the repeat adds a second).
- [ ] Wiring in `cmd`: `TestLocalOnlyGenerator_EveryFactoryIsGuarded` unchanged; every factory's guard has the three functions; old database and missing file wait.
- [ ] All LOCAL-01 guard tests unchanged. `go test -race ./internal/localonly`, `go test ./internal/digest ./internal/meeting`, `go test ./cmd -run 'LocalOnly|LocalWait|Generator'`. Commit.

### Task 13: Pipelines plan for the cloud while sending is open

**Depends on:** 12

**Files:** Modify `internal/digest/pipeline.go` (`planLocal`), `internal/ideas/{email_local_limit,email_digest,consolidate_local_limit,consolidate}.go`, `internal/memory/{gmail_local_limit,gmail_extract}.go`; tests beside each; `internal/automations` and `internal/meeting` tests only.

Decisions: exactly the places that size or skip work by `StaysLocal` ask `PlanCall` **once per plan** and give the returned context to all calls of that plan: channel digests, idea e-mail, idea consolidation, mail in memory. Places that only choose how long to keep text or when to rest keep `StaysLocal`; so do the ones that react to "too long" alone. `llm()` in automations is not marked. Planned for the cloud: cloud-sized portions, items skipped for the local model included, no `WithShortened`.

- [ ] Failing tests, one per pipeline: `Test…_PlansForTheCloudWhileOpen` (portion sizes as with the source unticked); `Test…_BackInBetween`: three rounds in which the guard says `ModelBack` → nothing skipped, all counters 0, the watermark stays; the fourth runs with local portions.
- [ ] `TestRecap_CloudHangsThreeTimes` (sent: the third ends as today, skipped with "no answer", the fourth cycle sends nothing; not sent: no count); a pressed Find Ideas returns "The local model is back. Try again."; `llm()` runs locally when the model is back; `agent()` and `session()` after a raw read stay refused while open; a daemon attempt is not spent by `ModelBack`.
- [ ] Implement. `go test ./internal/digest ./internal/ideas ./internal/memory ./internal/meeting ./internal/automations ./internal/daemon`. Commit.

### Task 14: Status and list in the CLI

**Depends on:** 4, 8, 9, 11

**Files:** Modify `cmd/ai_local.go`; create `cmd/ai_local_sent.go`; tests.

**Interfaces — produces:**
- `status --json` adds `when_unavailable` (`wait`|`cloud`), `cloud_allowed` (managed key, and a provider that may be called, F23), `cloud_capable` (the main provider takes ticked data, F5), `cloud_from` (RFC 3339 or `""`), `sending` (bool), `sent_week` (number, or `null` if unreadable)
- `ai local sent --json`: `{"items":[{"at","tag","sources","provider"}]}`; an unreadable list is an error with "Couldn't read the list."

Status endings, only while `SendingAllowed` and not on an always-on host; otherwise today's:

| State | Ending |
|---|---|
| Missing, row there, no entry of this outage | " · work goes to Claude or Codex from 14:50" |
| Missing, row there, with an entry | " · work has been going to Claude or Codex since 14:50" |
| Missing, no row or `seen` too old | today's, or " · work waits" |
| Any other reason | " · work has been waiting since 14:20", or " · work waits" |

Decisions: `when_unavailable` is the saved choice, also while `cloud_allowed` or `cloud_capable` is false. The time is `since` + 30 minutes in both rows, in the format of `sinceText`. `sending` is true from the first entry of an open outage. `sent_week` counts also with the switch off. The terminal prints names of work as tags. The first line of `ai local --help` no longer says "never" (Task 18 has the words).

- [ ] Failing tests: `TestAILocalStatus_SendingTexts`, one row per line above, with the server and with the model missing, and each reason of Task 1 with and without waiting work; `…_DefaultIsUnchanged` (Wait: byte-equal text to today for every state); `…_ProvidersForbidden` (main and reserve forbidden: `cloud_allowed` false, the saved choice kept, no promise in the text; reserve allowed: true); `…_AnotherProvider` (Ollama with `cloud` saved and an old row there: `cloud_capable` false, `when_unavailable` `cloud`, `cloud_from` empty, `sending` false, text byte-equal to Wait's; Claude with reserve Codex and the reverse: true); `…_OutageFromYesterday` (date shown); `…_SentWeekUnreadable`; `TestAILocalSent` (empty → `[]`, order, 30 days, unreadable).
- [ ] Implement, guard rows for `sent`. `go test ./cmd -run 'AILocal|LocalOnly|Audit'`. Commit.

### Task 15: The menu, the question, the orange line, the list

**Depends on:** 6, 12, 13, 14. This task makes sending reachable from the app; it does not start before 12 and 13 are merged into the umbrella.

**Files:** Modify `LocalOnlySettingsSection.swift`, `LocalOnlyStatus.swift`, the save of the AI provider form (a status refresh); create `Views/Settings/LocalSentSheet.swift`, `WatchtowerCore/Services/LocalSentList.swift`; tests, shots.

Decisions: the menu is off with the switch off, without a tick (F1), and locked on Wait with "Managed by your organization" when `cloud_allowed` is false; the saved choice is not touched. **Another provider** (`cloud_capable` false, F5): the menu is off and shows Wait whatever is saved, below it "Sending needs Claude or Codex as your AI provider."; no question and no orange line. If the organization locks the menu, only its line shows. The section reads the status again after the provider form is saved, so the orange line comes and goes at once. Choosing **Send to Claude or Codex** asks first (a small sheet, laid out as in the mockup); **Keep Waiting** is the default button and Escape. Choosing **Wait** saves at once. Ticking another source later asks nothing; the orange line names it at once. The question and the line join names as `LocalOnlySettings.notice` does. The sent line shows while `sent_week` > 0, whatever the switch says. Names of work come from `LLMPurposeNames`.

- [ ] Failing tests: `testAllowSendingAsksFirst` (no command before **Allow Sending**; **Keep Waiting** and Escape send none); `testWaitSavesAtOnce`; `testMenuLocks` (switch, tick, managed key, forbidden providers); `testAnotherProvider` (`cloud` saved, not capable → menu off on Wait, the sentence, no orange line, no command sent; provider saved as Claude → status read again, menu on **Send to Claude or Codex**, orange line, no question; with a policy lock too → only the organization's line); `testOrangeLineNamesTheTickedSources` (1, 2, 3); `testSentLine` (0, 1, 14, null); `testSentSheet` (rows, unknown tag, the 30-day sentence, unreadable → **Try Again** loads it); `testRefusedChoiceStaysOnWait`; Find Ideas shows the `ModelBack` text in its error line.
- [ ] Implement; shots for every state of `unavailable`, light and dark, compared with the mockup. `make test-swift FILTER='LocalOnly|LocalSent'`. Commit.

### Task 16: The notification

**Depends on:** 9

**Files:** Modify `internal/notify/catalog.go`, `testdata/catalog.json`, `NotificationKind.swift`, `NoticeEmitting.swift`, `NotificationService.swift`, `App/AppState.swift`; create `Sources/Services/LocalSentWatch.swift`, `WatchtowerCore/Database/Queries/LocalSentQueries.swift`; tests.

**Interfaces — produces:** kind `account.local_sent` ("Ticked data is being sent", Account & System, `macOnly`, on by default); `NotificationService.sendLocalSentNotice(sources: [LocalOnlySettings.Source], reason: String)`; `LocalSentWatch(dbPool:routes:notifier:defaults:now:)`.

Decisions: a GRDB observation of the newest entry of `ai_local_sent`; the last outage told is kept in `UserDefaults`. The outage is marked as told also when the notification was held back (D19), so it never comes later. At the app's start it tells only if the open outage row has the same `since`. Names are all ticked sources at that moment, not only the entry's (F21); texts by `reason` from the mockup. A click opens Settings → System → AI. The path never asks for permission. A database without the table: no watch, no error. The watch starts on every path that opens the main window, after onboarding too. The kind's name is F4's.

- [ ] Failing tests: `testOnePerOutage` (three entries → one; a second outage → another; restart in the middle → none); `testToldAtStartOnlyWhileItGoesOn`; `testHeldBackIsNotSentLater` (paused; not allowed; no request for permission); `testTexts` (two reasons, one to three sources; an entry with Slack alone while Slack and Email are ticked → both named); `testOldDatabase`.
- [ ] `TestCatalog_Table` count 23; NOTIFY-01…04 pass with their assertions unchanged.
- [ ] Implement. `go test ./internal/notify`, `make test-swift FILTER='LocalSentWatch|NotificationKind|Notice'`; a shot of the row in Settings → Notifications. Commit.

### Task 17: Marker proof

**Depends on:** 12, 13, 14, 15

**Files:** Modify `cmd/local_only_proof_*_test.go` (new cases only), `Tests/LocalOnlyPromptProofTests.swift`; create `cmd/local_only_proof_sending_test.go`.

- [ ] The first version's proof passes **unchanged** with the default.
- [ ] `TestLocalOnlyProof_SendingOpen`: `cloud` chosen, the outage row 30 minutes old, a refused local address, every call of the table → the marker reaches the cloud stub exactly once per call, each with one list entry that holds no marker. `TestLocalOnlyProof_OneMinuteEarlier`: the same at 29 minutes → never, no entry.
- [ ] `TestLocalOnlyProof_SendingOpenChangesNothingElse`: the first version's chat, tool, agent, image, printing-command and always-on-host cases run again with sending open → no marker. The Swift proof the same.
- [ ] `TestLocalOnlyProof_EveryQuietCommandIsRun` covers `models`, `pull` and `sent`.
- [ ] Mutation check on a committed tree: remove the outage test from the guard, then the last check, then the entry; each must fail a test here. Put back.
- [ ] `go test ./cmd -run LocalOnlyProof`, `make test-swift FILTER=LocalOnlyPromptProofTests`. Commit.

### Task 18: Contracts, guide, notes

**Depends on:** 1–17

**Files:** `docs/inventory/{local-only,policy,plan-usage}.md` (LLMUSAGE-01 is in the last), `docs/inventory/README.md`, `docs/features/{local-only-raw-data,mdm-policy,files-outside-db,always-on-hub,README}.md`, `docs/guide/reference/{settings,cli,organization-policy}.md`, `docs/guide/concepts/{privacy,ai-providers-and-cost,managed-by-your-organization}.md`; comments and help at `cmd/ai_local.go:29`, `internal/localonly/{select.go:1-5,wait.go:43-44}`.

- [ ] LOCAL-01: the two changes **in the spec's words**, nothing else, with the date, ask #1382 (the decision) and ask #1388 (the exact text); the new tests of Tasks 12 and 17 are added to its guards. If the text in `main` is not the spec's "today" text, stop and ask.
- [ ] POLICY-01/02 name the new key; LOCAL-02 the new commands; LLMUSAGE-01 the download.
- [ ] Guide, by `WRITING.md`: setup in three steps and which Macs; a download goes on by itself after sleep (F22); the menu, that it needs Claude or Codex as the AI provider (F5), the 30 minutes, that a button may send while sync is paused (F20), the notification, the list; what cannot be taken back and the plan's limit; the cache with the spec's sentence, the 10% of the disk, and the steps as Task 7 saw them; the managed key and its default (D17).
- [ ] `files-outside-db.md`: the three new files. `always-on-hub.md`: the host always waits.
- [ ] Help of `ai local`: "Raw text of the sources chosen here goes only to a model on this Mac. While that model cannot run, the work waits, unless you allowed sending it to Claude or Codex." Search code and docs for "never goes to the cloud" and similar; correct each.
- [ ] `make lint-diff`, the guide's checks, `scripts/leak-check.sh`. Commit.

### Task 19: Gate, whole review, one PR

**Depends on:** all; Task 7's rule applied

- [ ] Merge fresh `origin/main`; recheck migration numbers over all branches (F13) and LOCAL-01's numbering (F16).
- [ ] Full gate: `make test`, `make test-swift`, `make lint-all`, `scripts/leak-check.sh`, every other CI job by its own command; name what cannot run locally.
- [ ] By hand in a dev build: setup from no model to ready, with the window closed in between; app quit during a download; Ollama quit for 30 minutes with sending on made-up data; Ollama back.
- [ ] `debate-review` over the whole branch; fixes; a verify round.
- [ ] One PR into `main` with all shots attached. **Merge only with the owner's approval.**

## Order

| Wave | Setup lane | Sending lane | Third lane |
|---|---|---|---|
| 1 | 1 | 9 | 10 |
| 2 | 2 | 8 | 16 (Swift) |
| 3 | 3 | 11 | |
| 4 | 4 | 12 | 7 starts after 4, by hand |
| 5 | 5 (Swift) | 13 | 14 |
| 6 | 6 (Swift) | | |
| 7 | 15 (Swift) | | |
| 8 | 17, then 18, then 19 | | |

Wave 2: the Swift part of 8 is one small test and runs after 16's build. Each task has its own worktree from `feature/local-llm-setup`, is reviewed by a fresh agent and merged into it locally. Shared files, one task at a time: `cmd/ai_local.go` (1, 4, 14), `internal/localonly/generator.go` (1, 12), `LocalOnlyStatus.swift` (5, 6, 15), `AppState.swift` (16, 5).

## Where each failure of the spec is tested

| Rows of the spec's section 5 | Task |
|---|---|
| Ollama stops; no progress; no internet, disk full; app or worker killed; two copies; the five cancel rows; damaged state | 3 (screens: 5, 6) |
| Sleep during a download, with and without a network after it (F22) | 3 |
| Policy during setup | 3 (between lines), 5 (before the save) |
| Ollama does not start, too old; memory, disk | 5, 2, 3 |
| Context too small in the setup test | 4, 5 |
| Text too long on a server that does not enforce its context | 12 (`TestSend_NeverFor`, too long; no local call either) |
| App closed before the test; test hangs or is cancelled; settings changed while saving, the sheet open or closed (F3) | 5 (row and screen: 6) |
| Daemon off or stuck; sleep, login, clock; one good look; what counts as missing | 11 |
| Not missing: waits, no row, its text | 1 (text), 11 (no row), 12 (no call), 14 (status) |
| Model does not load, item timeout; battery, context, busy, policy, images, settings, host | 12, 17 |
| Changes while a call waits; hanging cloud call; the limit before and after sending; two processes; entry fails; crash after the entry; provider fails | 12, with recaps in 13 |
| Server back before a planned call | 12, 13 |
| One of the three new reasons in the app | 1, 15 (button) |
| Notifications | 16 |
| The list cannot be read | 14, 15 |
| Unknown word, older version | 8 |
| Another main provider; Claude and Codex as each other's reserve (F5) | 8 (terminal), 11 (no row), 12 (no call), 14 (status), 15 (menu) |
| Sync paused (F20) | 11 (count), 12 (button) |
