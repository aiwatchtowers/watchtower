# Phone live feedback Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** On the iPhone, the owner sees that the agent took a line, what it is doing now and its answer within about a second, in a workbench session and in the AI chat.

**Architecture:** The hub's `session_chat` runner adds a small `activity` object (the current or last tool and the turn start) to the watched main-chat payload. It reads a watched chat again at once on a hook state change or an applied `session_input`, with a 750 ms floor. The phone draws a live line and an "Agent took it" caption from that payload and the hook state. ChatUI shows "Thinking…" for an empty running reply and a provisional owner bubble while a send is in flight.

**Tech Stack:** Go 1.26 (hub), Swift 5.10 mode: WatchtowerKit, WatchtowerChat (ChatUI, ChatWire), WatchtowerMobile (iOS 17).

**Spec:** `docs/superpowers/specs/2026-12-13-phone-live-feedback-design.md`

Umbrella branch `feature/phone-live-feedback`. Each task runs in its own worktree on a branch off the umbrella and is merged into it locally after the full local CI (CLAUDE.md "Inside an umbrella").

## Decisions taken while planning (deviations from the spec text)

- **The wire key is `activity`, not `live`.** The payload already has `"live": bool` (the session is running; Kit `SessionChat.live`). The new object goes out as `"activity"`, and the spec's `live.*` fields keep their names inside it. Every spec line that says "`live` object" means `activity`.
- **The provisional chat bubble matches the feed by message id, not by `client_key`.** `ChatFeed.Message` carries no `client_key`; adding it would change the chat wire. Matching works like this:
  - Before `applied`: the bubble hides once the feed has an owner message newer than the newest owner message at send time, with the same text.
  - After `applied`: the bubble hides once the feed has `ChatTurnStarted.userMessageID`.

## Global Constraints

- `activity` is only in the main chat's full payload: never in a subagent payload, never in the cold-open tail.
- `activity` has only `turn_active`, `turn_at`, `current{tool,summary,started_at}` and `latest{tool,summary,started_at,completed_at}`. No id, `more`, steps, agents, `Detail` or `observed_at`.
- `summary` is clipped at 200 characters.
- The payload holds no clock: an unchanged chat encodes to the same bytes.
- Kick floor: `ChatTiming.MinGap` = 750 ms. `StandardChatTiming` keeps Every 3 s, Wake 2 s and Timeout 30 s.
- "Agent took it" requires all of: delivery `submitted`, `stateKind == .working` and `stateAt >= deliveredAt − 2 s`.
- Copy, exact strings:
  - "Agent took it"
  - "Thinking…"
  - `Last · <tool> · <summary>`
  - `as of <time>`
  - "Sending…"
  - "Tower picked it up"
  - "Waiting for your Mac…" (`ChatText.waitingForHub(host)`)
- On the Mac, the provisional bubble is drawn only 300 ms after the send.
- FEED-05: no assertion is relaxed. `TestFeed05_MatchesKitFixtureKeys` is strengthened only.
- Tests never wait on wall-clock time. Use injected clocks (`Now`, `ChatUIClock`), synctest or fakes.
- Swift lint is run explicitly: `make lint-swift` or swiftlint. `make lint-diff` checks Go only.

## Review Focus

1. **A storm of tool events (hundreds of PreToolUse/PostToolUse a minute).** Reads of one watch stay ≤ 1 per 750 ms, and the 3 s cadence never stops. Task 2: `TestSessionChatKickStormBounded`.
2. **The phone opens a chat on an old hub that sends no `activity`.** The live line falls back to the hook state, and decoding never fails. Task 3: `testDecodesWithoutActivity`.
3. **A very long tool summary (a 10 KB Bash command).** The wire clips it at 200 characters, and the phone row truncates to one line. Task 1: `TestSessionChatActivitySummaryClipped`.
4. **The owner sends the same text twice in a row in the AI chat.** The first send's feed row must not hide the second provisional bubble. Task 5: `testSameTextTwiceKeepsSecondBubble`.
5. **A kick arrives for a session whose watch just expired.** No read happens, and no payload comes back to life. Task 2: `TestSessionChatKickAfterExpiryIsNoop`.

---

### Task 1: Hub — `activity` in the main session_chat payload (#2934)

**Depends on:** none

**Files:**
- Modify: `internal/sessionagent/feed.go`. Add `ReadSessionLive`.
- Modify: `internal/hub/slices/sources/session_chat.go`:
  - add `SessionChatOptions.Live`;
  - add `chatActivity`;
  - change `run()` and the encoders.
- Modify: `internal/hub/slices/sources/registry.go`. Wire `Live` only if a test needs injection; the nil default is the in-process reader.
- Modify: `WatchtowerKit/Tests/Fixtures/workbench/session_chat.json`. Add an `activity` object.
- Test: `internal/hub/slices/sources/session_chat_activity_test.go` (new).
- Test: `internal/hub/slices/sources/session_chat_test.go` (`TestFeed05_MatchesKitFixtureKeys`).
- Test: `internal/sessionagent/feed_test.go`.

**Interfaces:**
- Produces:
  - `sessionagent.ReadSessionLive(ctx context.Context, d *db.DB, sessionID int64, dirs sessionfeed.Dirs, now time.Time) (*sessionfeed.Live, error)`. It is the main conversation only. It returns `nil, nil` for a non-agent session.
  - `SessionChatOptions.Live func(ctx context.Context, sessionID int64) (*sessionfeed.Live, error)`.
  - Wire: payload key `"activity"`:

    ```json
    {"turn_active": bool, "turn_at": RFC3339?, "current": {"tool","summary","started_at"}?, "latest": {"tool","summary","started_at","completed_at"}?}
    ```

    Timestamps are RFC3339 UTC. Absent fields are omitted.

- [ ] **Step 1: Write the failing tests**
  - In `session_chat_activity_test.go`, use the existing fakes (`Fetch`, `Liveness`, `Now`) plus a fake `Live`:
    - `TestSessionChatActivityOnLiveMainChat`. The fake returns `Live{TurnActive:true, TurnAt:t0, Current:&LiveAction{ID:"x", Tool:"Bash", Summary:"go test", StartedAt:t1, More:3}}`. The stored payload has `activity.turn_active == true`, `activity.current.tool == "Bash"` and `activity.current.summary == "go test"`. It has no `id` or `more` key under `current`, and no `observed_at`, `steps` or `agents` anywhere.
    - `TestSessionChatActivityTurnEnded`: `TurnActive:false` and `Latest` set. Then `current` is absent and `latest.completed_at` is present.
    - `TestSessionChatActivityFailureDropsActivityKeepsEntries`. `Live` returns an error, so the payload is stored with its entries and has no `activity`. A second run whose `Live` succeeds stores `activity`. Then a third run that fails again drops it, which proves the run replaces it and does not keep it.
    - `TestSessionChatActivityAbsentWhenNotLive`. The session is not in `Liveness().Runs`. There is no `activity`, and `Live` is never called.
    - `TestSessionChatActivityOnlyOnMainChat`. A watch with an agent id gets no `activity`, and `Live` is never called.
    - `TestSessionChatActivityNotInTail`. In a cold open of a long chat, the tail has no `activity` and the full payload does.
    - `TestSessionChatActivityRebuiltAfterRestart`. A new source on the same watch rebuilds `activity` on its first run.
    - `TestSessionChatActivitySummaryClipped`. A 10 000-rune summary goes out with ≤ 200 runes.
    - `TestSessionChatActivityStableBytes`. Two runs with the same `Live` and the same entries store equal bytes, so the second is not republished.
  - In `session_chat_test.go`, extend `TestFeed05_MatchesKitFixtureKeys`:
    - The main payload from a live session with a fake `Live` passes `assertWireShape` against the fixture, which now includes `activity`.
    - The subagent payload and the tail have no `activity` key.
    - Every key under `activity`, `activity.current` and `activity.latest` is in the fixture.
  - In `feed_test.go`, add `TestReadSessionLiveMainConversation`, using the fixture transcript `ReadSession`'s tests use. It returns the `LiveOf` of the newest main conversation, and `nil, nil` for a non-agent session.
- [ ] **Step 2: Run and see them fail.** Run `go test ./internal/hub/slices/sources -run 'TestSessionChatActivity|TestFeed05' ./internal/sessionagent -run TestReadSessionLive`. They fail to compile on `Live` / `ReadSessionLive`.
- [ ] **Step 3: Implement.**
  - **`ReadSessionLive`:** locate the session and its conversations exactly as `ReadSession` does, then call `sessionfeed.LiveOf(newest main conversation, false, now)`.
  - **`chatActivity`:** a struct with `json` tags and `omitempty`, built by `activityOf(*sessionfeed.Live) *chatActivity`. That function clips the summary with the same clip helper the titles use (200).
  - **In `run()`:**
    - call `Live` only for the main chat (`agent == ""`) of a session live in `Liveness().Runs`, under the same `bounded` ctx as the entry read, after it;
    - on an error, log once per watch (the existing once-per-watch pattern for fetch errors), and the payload has no `activity`;
    - the tail cut never carries it.
  - **`Live == nil`:** defaults to a closure over `ReadSessionLive` with the source's DB, `Dirs` and `Now`.
- [ ] **Step 4: Update the Kit fixture** `session_chat.json` with an `activity` holding `turn_active`, `turn_at`, `current` and `latest`, all fields filled. The Kit decode comes in Task 3. Unknown keys are ignored today, so Kit tests stay green. Run `make kit-test FILTER=SessionChat` to prove it.
- [ ] **Step 5: Run.**
  - `go test ./internal/hub/slices/sources ./internal/sessionagent`: PASS, including every `TestFeed05_*` and `session_chat_tail_test.go`.
  - `make lint-diff`.
- [ ] **Step 6: Commit** `feat(hub): session_chat carries the agent's activity line (#2934)`.

### Task 2: Hub — kick the watched chat on a state change and an applied line (#2935)

**Depends on:** Task 1, because both tasks edit `session_chat.go`.

**Files:**
- Modify: `internal/hub/slices/sources/session_chat.go`:
  - add `ChatTiming.MinGap`;
  - add a `kicked` flag on `chatRun`;
  - add `Kick`;
  - change `takeDue`.
- Modify: `internal/hub/lane.go`. Add `changedSessions []func([]int64)`, called from `stateChanged` with the changed session ids.
- Modify: `internal/hub/actions/handlers/deps.go`. Add `Deps.OnSessionInputApplied func(sessionID int64)`.
- Modify: `internal/hub/actions/handlers/session_input.go`. Call it after a `submitted` or `typed` outcome is decided.
- Modify: `internal/hub/wiring.go`. Wire `lane.changedSessions` and `deps.OnSessionInputApplied` to `set.Chat.Kick`.
- Test: `internal/hub/slices/sources/session_chat_kick_test.go` (new), `internal/hub/lane_test.go`, `internal/hub/actions/handlers/session_input_test.go`.

**Interfaces:**
- Consumes: Task 1's `run()`. It is unchanged apart from the order.
- Produces:
  - `func (s *SessionChatSource) Kick(sessionID int64)`. It is safe from any goroutine and never blocks.
  - `ChatTiming.MinGap time.Duration`. `StandardChatTiming.MinGap = 750 * time.Millisecond`. Zero means no floor, and test timings set it explicitly.

- [ ] **Step 1: Write the failing tests.** Use a fake clock (`Now`) and drive `RunDue` / `takeDue` by hand, as the existing session_chat tests do. No real sleeps.
  - **`TestSessionChatKickUnwatchedIsNoop`:** after `Kick(99)` with no watch, `takeDue` returns no run and nothing is fetched.
  - **`TestSessionChatKickAfterExpiryIsNoop`:** a watch past its 5-min window, then `Kick` gives no fetch.
  - **`TestSessionChatKickMakesDueNow`:**
    - set up a run read at `t`, `Every` 3 s and `MinGap` 750 ms;
    - at `t+1s`, `Kick` makes the run due;
    - at `t+0.5s`, a `Kick` does not, but the run becomes due at `t+0.75s` with no further kick.
  - **`TestSessionChatKickRespectsMinGap`:** five kicks inside one gap give one read once the gap ends.
  - **`TestSessionChatKickDuringReadRunsOnceMore`:**
    - a `Kick` lands while `Fetch` blocks on a channel;
    - the in-flight read stores its own result;
    - exactly one more read follows, and no third.
  - **`TestSessionChatKickStormBounded`:** 1000 kicks spread over 10 fake seconds give ≤ 14 reads, and the regular cadence still fires.
  - **`TestStateLaneChangedSessionsCallsBack`** (`lane_test.go`): a fact change of sessions 3 and 5 calls `changedSessions` with `[3 5]`, sorted and compacted.
  - **`TestStateLaneFailedReadKicksNothing`:** a read error calls no `changedSessions`.
  - **`TestSessionInputAppliedKicksChat`** (`session_input_test.go`): a `submitted` line and a `typed` line each call `OnSessionInputApplied(sessionID)` once. Held, failed and refused lines call it zero times. The `TestProj16_*` tests stay green and unchanged.
- [ ] **Step 2: Run and see them fail.** Run `go test ./internal/hub/... -run 'Kick|ChangedSessions|FailedReadKicks|AppliedKicks'`. They fail to compile.
- [ ] **Step 3: Implement.**
  - **`Kick`:** under `s.mu`, set `kicked = true` on every run of that session, then `notify(s.wake)`. A key with no active watch is ignored.
  - **`takeDue`:** a kicked run is due when `now − r.last >= MinGap`, and taking it clears `kicked`. The regular `Every` rule is unchanged.
  - **A kick during a read:** it sets `kicked` on the run while `r.last` already holds the read's start. The next pass takes it once the gap has passed.
  - **The lane:** in `stateChanged`, collect the session ids whose facts differ (the same diff loop that collects workbenches), then sort and compact them before the callbacks.
- [ ] **Step 4: Run.** Run `go test ./internal/hub/...`. It passes, including every FEED-05, tail, PROJ-16 and lane test.
- [ ] **Step 5: Commit** `feat(hub): read a watched session chat on a state change or an applied line (#2935)`.

### Task 3: Kit decode + phone Workchat live line and "Agent took it" (#2936)

**Depends on:** Task 1, for the fixture with `activity`.

**Files:**
- Modify: `WatchtowerKit/Sources/WatchtowerKit/Models/SessionChat.swift`. Add `public let activity: Activity?`, decoded with `decodeIfPresent`.
- Create: `WatchtowerMobile/Sources/Features/Workbench/WorkchatLiveLine.swift`. It holds `WorkchatLiveLineModel` and `WorkchatLiveLineRow`.
- Create: `WatchtowerMobile/Sources/Features/Workbench/WorkchatLineProgress.swift`.
- Modify: `WatchtowerMobile/Sources/Features/Workbench/SessionInputSender.swift`. Add `lineDeliveredAt: [String: Date]`, set where `lineDeliveries` is set (line ~178).
- Modify: `WatchtowerMobile/Sources/Features/Workbench/WorkchatView.swift`:
  - put the row above `WorkchatComposerBar`;
  - change the bubble caption at line ~273 to use `WorkchatLineProgress`.
- Run `make mobile-gen` only if `project.yml` needs it. Sources are globbed; check before running.
- Test: `WatchtowerKit/Tests/…/SessionChatDecodingTests` (the existing file).
- Test: `WatchtowerMobile/Tests/WorkchatLiveLineModelTests.swift` and `WatchtowerMobile/Tests/WorkchatLineProgressTests.swift` (new).

**Interfaces:**
- Consumes: Task 1's wire `activity`.
- Produces:
  - `SessionChat.Activity { turnActive: Bool; turnAt: Date?; current: Action?; latest: Action? }`.
  - `SessionChat.Activity.Action { tool: String; summary: String; startedAt: Date?; completedAt: Date? }`.
  - `struct WorkchatLiveLineModel: Equatable { enum Kind { case tool(String, String), thinking, last(String, String) }; let kind: Kind; let since: Date?; let asOf: Date? }`.
  - `static func make(stateKind: TerminalSessionState.Kind, stateAt: Date?, activity: SessionChat.Activity?, macOnline: Bool, fromKeptCopy: Bool) -> WorkchatLiveLineModel?`. It returns nil when the row is hidden. Match the real names of the state enum in `TerminalSessionState`.
  - `WorkchatLineProgress.caption(delivery: SessionInputDelivery, deliveredAt: Date?, session: TerminalSessionState) -> String?`. It returns "Agent took it" or nil; nil means the existing `delivery.caption(for:)`.

- [ ] **Step 1: Write the failing tests.**
  - **Kit:**
    - `testDecodesActivity`: from the fixture, `activity.current.tool` is the fixture's tool and `turnActive` is true.
    - `testDecodesWithoutActivity`: the subagent fixture and a payload with no key give `activity == nil`.
  - **`WorkchatLiveLineModelTests`:**
    - `testWorkingWithCurrentShowsTool`: the kind is `.tool("Bash","go test")` and `since == current.startedAt`.
    - `testWorkingNoCurrentShowsThinking`: `.thinking`, with `since == turnAt`.
    - `testNoActivityFallsBackToHookState`: `.thinking`, with `since == stateAt`.
    - `testBetweenToolsShowsLast`: `current` nil and `latest` set give `.last(tool, summary)`.
    - `testWaitingOrApprovalHidesRow`: nil.
    - `testIdleHidesRow`: nil.
    - `testMacAwayShowsAsOf`: `macOnline == false` gives `asOf != nil`.
    - `testKeptCopyLiveShowsAsOf`: `fromKeptCopy` gives `asOf != nil`.
  - **`WorkchatLineProgressTests`:**
    - `testSubmittedThenWorkingSaysTaken`: delivered at T, state working at T+0.5s gives "Agent took it".
    - `testWorkingJustBeforeDeliverySaysTaken`: `stateAt` at T−1.5s gives "Agent took it". `stateAt` at T−3s gives nil.
    - `testQueuedLineNeverClaimsTaken`: `.queued` gives nil.
    - `testTypedLineNeverClaimsTaken`: `.typed` gives nil.
    - `testIdleAfterTurnShowsEchoNotTaken`: `stateKind` idle gives nil.
    - `testMacAwayKeepsSent`: nil when the session is not working.
  - **`WorkchatWiringTests`:** unchanged, and its "Sent" assertions stay green.
- [ ] **Step 2: Run and see them fail.** Run `make kit-test FILTER=SessionChat` and `make mobile-test MOBILE_FILTER='WorkchatLiveLineModelTests|WorkchatLineProgressTests'`. Use `OS=26.4` in `MOBILE_DEST` if the default simulator is iOS 27.
- [ ] **Step 3: Implement.**
  - **The row:** fixed height, one line, truncated at the tail, `.monospacedDigit()` for the `m:ss` timer.
  - **Refresh:** the row sits in a `TimelineView(.periodic(by: 1))` only while it shows. It has no pulse animation under `accessibilityReduceMotion`, and the timer stops when `asOf` is set.
  - **Show conditions:** only while the composer shows and the session is live.
  - **Kept copies:** the view tells a kept copy (FEED-06) from a fresh record the way the existing kept-copy code does. Find its flag in `WorkchatModel` / `SessionChatWiring`.
- [ ] **Step 4: Run** the two filtered commands and `make mobile-test MOBILE_FILTER='WorkchatWiringTests|SessionChatWiringTests|KeptChatsTests'`, then `make lint-swift`. All pass.
- [ ] **Step 5: Commit** `feat(mobile): Workchat live line and "Agent took it" (#2936)`.

### Task 4: ChatUI — "Thinking…" for an empty running reply (#2937)

**Depends on:** none. This is a parallel lane with Tasks 1–3.

**Files:**
- Modify: `WatchtowerChat/Sources/ChatUI/Registry/ChatPartContext.swift`. Add `public var isTurnRunning: Bool`. Default it to false if a memberwise init is public.
- Modify: `WatchtowerChat/Sources/ChatUI/Feed/ChatFeedView.swift`. Set it in `partContext(...)` (line ~296) from the conversation model, true only for the reply the running turn writes.
- Modify: `WatchtowerChat/Sources/ChatUI/Feed/ChatMessageRow.swift`, the spinner clause at lines ~55–75.
- Test: `WatchtowerChat/Tests/ChatUITests/ChatMessageRowThinkingTests.swift` (new).

**Interfaces:**
- Produces: `ChatMessageRow.showsThinking(status:parts:isTurnRunning:) -> Bool`, a static pure function the view uses and the tests call.

- [ ] **Step 1: Write the failing tests.**
  - `testPartialEmptyRunningShowsThinking`: true.
  - `testStoppedEmptyReplyShowsNothing`: `partial`, not running, gives false.
  - `testFirstPartHidesThinking`: true once parts are non-empty.
  - `testPendingStillSpins`: `pending`, empty, gives true whatever the running flag.
  - `testUserMessageNeverThinks`.
- [ ] **Step 2: Run and see them fail.** Run `make chattext-test` only if it is touched. The ChatUI tests run through the WatchtowerChat package: `cd WatchtowerChat && swift test --filter ChatMessageRowThinkingTests`. Check `Makefile` for the exact target name and use it.
- [ ] **Step 3: Implement.**
  - The view shows a small `ProgressView` with "Thinking…" when `showsThinking` is true.
  - "Thinking…" goes in the ChatUI copy set where the other row strings live.
  - It names no machine (CHAT-05/06).
- [ ] **Step 4: Run** the filter plus `ChatUISourceScanTests` and `ChatUIPhoneParityTests`, then `make lint-swift`. All pass.
- [ ] **Step 5: Commit** `feat(chatui): "Thinking…" for an empty running reply (#2937)`.

### Task 5: Provisional owner bubble and "Tower picked it up" in the AI chat (#2938)

**Depends on:** Task 4, because of `ChatFeedView`.

**Files:**
- Modify: `WatchtowerChat/Sources/ChatWire/ChatClient.swift`:
  - add `public enum ChatSendStage: Sendable, Equatable { case sending, received, waitingForHost }`;
  - add the protocol requirement `func sendStage(clientKey: String) -> ChatSendStage`, with an `extension ChatClient` default of `.sending`.
- Modify: `WatchtowerChat/Sources/ChatUI/Models/ChatComposerModel.swift`:
  - add `public private(set) var provisional: ChatProvisionalTurn?`;
  - set it at the send's start (line ~291), next to `inFlightKey`;
  - clear it on failure, along with the text restore that already exists.
- Modify: `WatchtowerChat/Sources/ChatUI/Feed/ChatFeedView.swift`. Draw the bubble after the messages while `provisional` is set and not yet matched.
- Modify: `WatchtowerMobile/Sources/Features/Chats/ChatSendCoordinator.swift`. Add `PendingTurn.clientKey` and `isReceived`.
- Modify: `WatchtowerMobile/Sources/Features/Chats/ChatsCenter.swift`. Add `stage(clientKey:)`, which reads the replica snapshot's pending row for the turn action: `echoStatus == .received` gives `.received`, and `isStalled` or recovered gives `.waitingForHost`. Use the same `snapshot.pending` that `SessionInputSender.row` reads.
- Modify: `WatchtowerMobile/Sources/Features/Chats/RelayChatClient.swift`. Implement `sendStage` through `ChatsCenter`.
- Test: `WatchtowerChat/Tests/ChatUITests/ChatComposerProvisionalTests.swift` (new).
- Test: `WatchtowerMobile/Tests/ChatsCenterTests` (the existing file; add `testStageReceivedFromEcho`).

**Interfaces:**
- Consumes: Task 4's `ChatPartContext` / `ChatFeedView` layout.
- Produces:
  - `struct ChatProvisionalTurn: Equatable { let clientKey: String; let text: String; let startedAt: Date; let ownerMessageFloor: Int64?; var userMessageID: Int64? }`. `ownerMessageFloor` is the newest owner message id at send time.
  - `static func isMatched(_ p: ChatProvisionalTurn, in messages: [ChatFeed.Message]) -> Bool`:
    - after `applied` (`userMessageID` set): matched when the feed has that id;
    - before it: matched when the feed has an owner message with id > `ownerMessageFloor` and `text == p.text`.
  - Caption: `ChatSendStage` maps to "Sending…", "Tower picked it up" or `ChatText.waitingForHub(host)`.

- [ ] **Step 1: Write the failing tests.** Use a fake `ChatClient` and `ChatUIClock` with no real time.
  - **`testProvisionalAppearsAtSend`:** right after `send()` starts, `provisional?.text` is the draft's text and the field is cleared as today's flow does it. Check the order against `ChatComposerQueueTests` and keep that order.
  - **`testFailureRestoresField`:** after a refused echo, `provisional == nil` and the draft is back.
  - **`testFeedRowBeforeAppliedNoDuplicate`:** a feed with a new owner message with the same text before the echo makes `isMatched` true.
  - **`testSameTextTwiceKeepsSecondBubble`:**
    - the floor is set after the first send's row;
    - an old row with the same text and an id ≤ the floor does not match;
    - only a newer row does.
  - **`testAppliedMatchesByUserMessageID`.**
  - **`testMacDrawsAfter300ms`:** with a clock at +299 ms the bubble is not drawn on `.mac`, and at +300 ms it is. Use the existing host/style switch that ChatUI uses to tell the Mac from the phone.
  - **`testStageReceivedFromEcho`** (mobile): a pending turn row with `echoStatus .received` gives `.received`.
  - Keep `ChatComposerQueueTests` and `ChatConversationModelTests` green and unchanged.
- [ ] **Step 2: Run and see them fail.** Run `cd WatchtowerChat && swift test --filter ChatComposerProvisionalTests` and `make mobile-test MOBILE_FILTER=ChatsCenterTests`.
- [ ] **Step 3: Implement.**
  - The provisional bubble reuses the owner bubble style with the caption below it, dimmed as pending.
  - The 120 s "Waiting for your Mac…" comes from the coordinator's existing `isStalled`. Add no new timer.
- [ ] **Step 4: Run** the filters plus `ChatUISourceScanTests`, `ChatUIPhoneParityTests`, `ChatComposerQueueTests` and `ChatConversationModelTests`, then `make lint-swift`. All pass.
- [ ] **Step 5: Commit** `feat(chat): provisional owner bubble with send stages (#2938)`.

### Task 6: Docs (#2939)

**Depends on:** Tasks 1–5.

**Files:**
- Modify: `docs/features/session-chat-feed.md`. Cover the `activity` object, the kick, `MinGap` 750 ms, "Agent took it", and drop "no mobile activity publishing".
- Modify: `docs/features/unified-chat.md`. Cover "Thinking…" and the provisional bubble (matched by id and text, not `client_key`).
- Modify: `docs/features/README.md`. Update both summaries.
- Modify: `docs/inventory/session-feed.md`. Amend FEED-05: the `activity` line, approved by the owner in ask #2453, with its exact key list.
- Modify: `docs/guide/` phone pages covering Workchat and Chats, under the 8 KB cap.

- [ ] **Step 1:** Write the edits. Follow `docs/guide/WRITING.md` for the guide.
- [ ] **Step 2:** Run `go test ./docs/guide`. It passes (the size cap).
- [ ] **Step 3: Commit** `docs: phone live feedback (#2939)`.

---

## Lanes and the gate

- **Lane A (Go):** Task 1, then Task 2.
- **Lane B (ChatUI):** Task 4, then Task 5. It runs from the start, in parallel with Lane A.
- **Task 3** starts once Task 1 is merged into the umbrella.
- **Task 6** comes last.
- **Before each merge into the umbrella:** run every job in `.github/workflows/*.yml` locally: `make test`, `make test-swift`, `make lint-all`, `make mobile-test` (phone tasks), `scripts/leak-check.sh` and the others. Name any job that cannot run locally.
- **Once the umbrella is done:** one PR into main, with the debate-review and codex verdicts, and green CI.
