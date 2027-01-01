# Phone live feedback — see the agent take the line, work and answer (workbench and AI chat)

Board: group #2933 (tasks #2934–#2939). Umbrella branch: `feature/phone-live-feedback`.

## Problem

On the iPhone, after the owner sends a line to a workbench session (Workchat) or a message to the AI chat, nothing says whether the agent took it. On the Mac the owner sees the live line above the composer (current tool or "Thinking…", a turn timer) and the answer as it comes.

What the phone does today (recon, 2026-12-13):

- **Workchat — no live line.** The phone gets the session state from the `terminal_session` slice. The header shows "Working" and a timer, far from the composer. It gets no current tool, no "Thinking…" and no turn timer: `docs/features/session-chat-feed.md` says "no mobile activity publishing".
- **Workchat — slow answers.** Agent text reaches the phone only as finished transcript messages. The hub's `session_chat` runner reads them every 3 s per watch and wakes every 2 s (`StandardChatTiming`, `internal/hub/slices/sources/session_chat.go:57`). Nothing makes it read sooner: neither a hook state change nor an applied `session_input`. An answer takes 3–5 s plus publishing.
- **Workchat — "Sent" means typed in.** The bubble caption "Sent" (`SessionInputDelivery.caption`) means the Mac pasted the line. Nothing says the agent started on it.
- **AI chat — blank reply row.** The engine writes a running reply as `partial`, never `pending` (`docs/features/unified-chat.md`). The spinner in `ChatMessageRow` shows only for `pending` with no parts. So between the send and the first text or step, the reply row is blank on both the Mac and the phone.
- **AI chat — no owner bubble until applied.** The text stays in the field while `isSending` (`ChatComposerModel.send`). The owner's bubble appears only with the next `chat_feed` record after the `applied` echo. The `received` echo is not shown.

Streamed text and steps in the AI chat already reach the phone about once a second. That part stays as is.

## Decisions

- Live line on the phone: one line, the tool or "Thinking…" plus a turn timer. No steps list. — ask #2451
- "Agent took it" comes from the hook state: Working with `state_at` at or after the line's delivery, about 1 s. — ask #2451
- Scope: all of it. The workbench first (#2934–#2936), then the chat (#2937–#2938), then docs (#2939), in one umbrella. — ask #2451
- FEED-05 is amended for exactly one live line inside the watched `session_chat` payload: the current or last tool, with its name and short summary (the Mac's live line), plus the turn start. Tool output, thinking, the steps list and agents stay off the phone. — ask #2453

## 1. Hub: a live snapshot in the `session_chat` payload (#2934)

**What.** The main chat's payload (record `session_chat-<id>`, not a subagent's) gets an optional `live` object:

```json
"live": {
  "turn_active": true,
  "turn_at": "2026-12-13T10:00:00Z",
  "current": {"tool": "Bash", "summary": "go test ./internal/hub", "started_at": "…"},
  "latest":  {"tool": "Read", "summary": "session_chat.go", "started_at": "…", "completed_at": "…"}
}
```

- It comes from `sessionfeed.LiveOf` over the session's main conversation (the newest one), as `cmd/workbench_session_feed.go` reads it for the Mac.
- Only `turn_active`, `turn_at`, `current` and `latest` go out. `id`, `more`, `steps`, `agents`, `Detail` (`json:"-"` already) and `observed_at` stay out. The payload still has no clock in it, so an unchanged chat encodes to the same bytes and is not republished every 3 s.
- `summary` is clipped at 200 characters, like titles.
- `live` is absent when:
  - the session is not live (`Liveness().Runs`);
  - the session is not an agent session;
  - `LiveOf` fails;
  - the payload is a subagent's.
- Absent means "unknown". The phone then falls back to the hook state, as today. A failed read never keeps an old `current` looking fresh: each run replaces `live` or drops it.

**How.** Add a new option `SessionChatOptions.Live func(ctx, sessionID) (*sessionfeed.Live, error)`. When it is nil, the in-process reader is used: `sessionagent.ReadSessionLive`, a sibling of `ReadSession` that locates the conversations the same way. `ChatFetch` keeps its signature, so the tail tests' fakes stay unchanged. Both reads run in the same `run()`, under the same `bounded` timeout. A live failure is logged once per watch and only drops `live`; the entries are still stored.

**Writers and races.** The `session_chat` runner is the only writer of the payload. It runs one pass at a time (`RunDue` runs serially), so two reads of one watch never interleave. The transcript is written by the agent CLI; the hub only reads it. A read that lands mid-append sees a partial last line. `LiveOf` and the parser already skip a torn line, and the next run sees it whole.

**Failure cases.**

| Case | Behaviour | Test |
|---|---|---|
| The host closed or the hub restarted mid-watch | Payloads are memory-only and are lost. The phone re-requests on open, and the first run rebuilds `live`. | Existing `TestFeed05_*`, plus `TestSessionChatLiveRebuiltAfterRestart` (new source, same watch → `live` present) |
| `LiveOf` fails (file gone, not regular, unreadable) | Entries are stored, `live` is absent. | `TestSessionChatLiveFailureDropsLiveKeepsEntries` |
| The transcript is cut mid-line | The torn line is ignored, and the next run sees it. | Covered by the `sessionfeed` live tests (unchanged) |
| The turn ended | `turn_active: false` and `current` is absent. `latest` stays, so the phone can show `Last · …` until the next state. | `TestSessionChatLiveTurnEnded` |
| The session is not live | No `live`. | `TestSessionChatLiveAbsentWhenNotLive` |
| A subagent payload | No `live`. | `TestSessionChatLiveOnlyOnMainChat` |

## 2. Hub: read the watched chat on a state change and on an applied line (#2935)

**What.** A watched session's next read is made due now when:

- (a) the state lane sees that session's hook facts change. Every `PreToolUse`, `PostToolUse`, `UserPromptSubmit` and `Stop` write moves `agent_state_at`, which the lane reads within 250 ms of the write (the `data_version` poll);
- (b) `session_input` applies a line to that session (`submitted` or `typed`).

**Corrected at final review.** (a) overstates it. The state writer skips a working→working write (`internal/db/terminal_sessions.go`, inventory `docs/inventory/workbench.md`), so `PreToolUse` and `PostToolUse` inside a working turn change no session facts and kick nothing. The kick covers a turn's start (`UserPromptSubmit`, or an applied `session_input`) and its end (`Stop`). A change from one tool to the next and agent text in the middle of a turn reach the phone on the regular read (~3 s). Also, the wire key is `activity`, not `live`, and the real tests are `TestSessionChatActivity*`. How the provisional bubble gives way to the real message is in [unified-chat-composer.md](../../features/unified-chat-composer.md) ("Replaced by the real message").

**How.**

- `stateLane` gets `changedSessions []func(sessionIDs []int64)`, called with the ids whose facts differ, next to the per-workbench `changed` callbacks.
- `SessionChatSource.Kick(sessionID)` marks every run of that session as due now and wakes the loop.
- The `session_input` handler gets an optional `OnApplied func(sessionID int64)`, wired to `Kick`.
- **Floor:** a run of the same watch never starts sooner than 750 ms (`ChatTiming.MinGap`) after the previous read started. A storm of tool events costs at most ~1.3 reads a second per watched chat; a kick inside the gap is kept and runs when the gap ends.
- A session nobody watches costs nothing: `Kick` finds no run and returns.

**Writers and races.** `Kick` only touches the run's `due` time under `s.mu`. When a kick arrives during a read, that read stores and the kick makes one more read due. The kick never overwrites the in-flight result. If the lane and the action handler kick together, the two kicks collapse into one due mark.

**Failure cases.**

| Case | Behaviour | Test |
|---|---|---|
| A kick for an unwatched session | No-op. | `TestSessionChatKickUnwatchedIsNoop` |
| Kicks inside the gap | One read when the gap ends, not one per kick. | `TestSessionChatKickRespectsMinGap` |
| A kick during a read | The read stores, then exactly one more read follows. | `TestSessionChatKickDuringReadRunsOnceMore` |
| The lane read fails (DB busy) | No kick. The 3 s cadence still runs, as today. | `TestStateLaneFailedReadKicksNothing` |
| The hub stops mid-kick | `ctx` ends the pass and nothing is stored (existing behaviour). | Existing `TestSessionChatStopBetweenTailAndFullDropsBoth` |
| An applied line, then a crash before the kick | The 3 s cadence picks it up. | Covered by the existing cadence tests |
| The state change and the applied echo race | Both kick, and one read follows. | `TestSessionInputAppliedKicksChat` |

## 3. Phone Workchat: the live line and "agent took it" (#2936)

### 3.1 The live line

- A one-line row sits right above `WorkchatComposerBar`, with a fixed height, shown while the session is live and the composer shows.
- It is pure, through `WorkchatLiveLineModel(session:, chat.live:, now:)` in `WatchtowerMobile` (no Kit change beyond decoding):
  - Working, with `live.current`: `<tool> · <summary>`, plus an `m:ss` timer from `current.started_at`.
  - Working, with no `current` (or no `live`): "Thinking…", plus an `m:ss` timer from `live.turn_at`, or from `stateAt` when `live` is absent.
  - Working, with only `latest` (the turn is between tools): `Last · <tool> · <summary>`, plus the turn timer.
  - Waiting on an ask, or needing approval: the row is hidden, because the permission card or the ask already says it.
  - Idle or stopped: the row is hidden.
- The header's `StateLine` stays as it is.
- The row is a `TimelineView(.periodic(by: 1))` only while it shows. Reduce Motion is respected (no pulse).
- **Stale data.** When the Mac is away (`macReachability.isOnline == false`), the row shows `as of <time>`, as the header does, and stops the timer.

### 3.2 The bubble's way to "Agent took it"

A line's captions, in order. The new ones are in bold.

1. "Sending…" / "Waiting for your Mac": pending in the outbox (unchanged).
2. "Tower picked it up": the `received` echo (unchanged).
3. "Sent", "Queued · …", "Typed into the session…": `applied` (unchanged).
4. **"Agent took it"**: a `submitted` line, once the session's `stateKind == .working` with `stateAt >= deliveredAt − 2 s` (the same lead as the Mac's `echoLead`). `deliveredAt` is the time the phone saw the `applied` echo.
   - A `queued` (while-busy) line keeps "Queued · the agent reads it at its next step" until the echo. The hook cannot tell whether the agent read it.
   - A `typed` line keeps its caption, because the owner must press Return on the Mac.
5. The echo in the feed: the bubble becomes a plain owner bubble (unchanged).

`SessionInputDelivery.caption(for:)` is unchanged. A new pure `WorkchatLineProgress.caption(delivery:, deliveredAt:, session:)` returns the override, so `WorkchatWiringTests`' "Sent" assertions keep passing.

**Writers and races.** The hook writes `terminal_sessions.agent_state(_at)`, the hub publishes it and the phone reads the replica. The phone's own state is in-memory: `lineDeliveries` and `deliveredAt`. There is no second writer. If the state flips to Working before the phone has seen `applied` (fast agent, slow echo), the check is `stateAt >= deliveredAt − 2 s` against the moment the echo was seen, so the line still gets "Agent took it" on its first render after `applied`.

**Failure cases.**

| Case | Behaviour | Test |
|---|---|---|
| The agent was already working (a Claude while-busy line) | The delivery is `queued`, and it stays "Queued · …" until the echo. | `WorkchatLineProgressTests.testQueuedLineNeverClaimsTaken` |
| The state goes Working and then idle within one publish | `stateAt` is after delivery and `stateKind` is idle. The line is not marked taken; the echo in the feed (§2, ~1 s) shows it went through. | `testIdleAfterTurnShowsEchoNotTaken` |
| The Mac went away after `applied` | "Sent" stays. The live row shows `as of …`. | `testMacAwayKeepsSent` |
| The phone relaunched (in-memory `deliveredAt` is lost) | The local bubble is gone anyway (today's behaviour). The feed shows the echo. | Existing `SessionChatWiringTests` |
| An old Mac without `live` | The row shows "Thinking…" from the hook state. | `WorkchatLiveLineModelTests.testNoLiveFallsBackToHookState` |

## 4. ChatUI: "Thinking…" for an empty running reply (#2937)

- In `ChatMessageRow`, an assistant reply with status `partial`, no parts and its conversation's turn running (`isTurnRunning`, passed in through the row's context) shows the same small `ProgressView` with the text "Thinking…".
- The `pending` clause stays for old data.
- A stopped empty reply (`partial`, turn not running) shows nothing, as today.
- The row is shared, so the Mac gets the same fix.

**Failure cases.**

| Case | Behaviour | Test |
|---|---|---|
| The turn was stopped before any text | The lease is gone, so no spinner. | `ChatMessageRowThinkingTests.testStoppedEmptyReplyShowsNothing` |
| The first delta arrives | Parts are non-empty, so the spinner goes. | `testFirstPartHidesThinking` |
| An older engine wrote `pending` | The spinner shows (unchanged). | `testPendingStillSpins` |

## 5. AI chat on the phone: the owner bubble at once, and "Tower picked it up" (#2938)

- While `ChatComposerModel` has an in-flight send (`inFlightKey` set), the feed shows a provisional owner bubble with the sent content and a caption:
  - "Sending…";
  - "Tower picked it up" after the `received` echo, which `ChatConversationModel.sendTurn` now surfaces as a state;
  - "Waiting for your Mac…" after 120 s, as today.
- The bubble leaves once the feed has an owner message with the same `client_key` (migration 00194), or when the send fails. On failure the text goes back to the field, as today.
- The Mac's chat (`chat.sock`) gets `applied` almost at once, so on the Mac the bubble only flashes. On the Mac it is drawn only after 300 ms, so it does not flicker.

**Writers and races.** The engine is the only writer of the owner row. The provisional bubble is the client's memory only. If the feed record with the matching `client_key` arrives before the `applied` echo, the bubble already leaves on the feed match; the echo later just clears `inFlightKey`.

**Failure cases.**

| Case | Behaviour | Test |
|---|---|---|
| The send fails | The bubble goes and the text returns to the field. | `ChatComposerProvisionalTests.testFailureRestoresField` |
| The feed shows the row before `applied` | The bubble goes on the `client_key` match, so there is no duplicate. | `testFeedRowBeforeAppliedNoDuplicate` |
| The user leaves the chat mid-send | `onLateApplied` path (unchanged). The provisional bubble is per-model, so it is gone. | Existing `ChatComposerQueueTests` |
| The phone relaunched mid-send | The outbox resends with the same `client_key`, so the engine dedupes (existing). | Existing |

## 6. Docs (#2939)

- `docs/features/session-chat-feed.md`: the phone part of the live line, the kick, `MinGap`, and the "Agent took it" caption.
- `docs/features/unified-chat.md`: "Thinking…" and the provisional owner bubble.
- `docs/features/README.md`: the summaries.
- `docs/guide/` phone pages, under the 8 KB cap.
- `docs/inventory/session-feed.md`: the FEED-05 amendment with ask #2453.

## Guard tests

Found by grepping for `session_chat`, `SessionChat`, `ChatMessageRow`, `SessionInputSender`, `caption(for` and `isTurnRunning` across `docs/inventory/` and the test trees:

- **FEED-05** (`internal/hub/slices/sources/session_chat_test.go`):
  - `TestFeed05_NoWatchPublishesNothing`, `TestFeed05_ExpiredWatchLeavesWindow` and `TestFeed05_UnlinkedPhoneDropsPayloadsForGood` do not change and stay green: `live` lives in the same watched payload.
  - `TestFeed05_OnlyFeedKindsPublished` stays green: `entries` are filtered as before, and `live` is a separate object.
  - `TestFeed05_MatchesKitFixtureKeys` will fail on the new key. It is fixed by adding `live` to the Kit fixture `session_chat.json` and pinning the key's presence on a live main payload and its absence on a subagent payload. This strengthens the test.
  - The contract text is amended only with the owner's approval (ask #2453). No assertion is relaxed.
- **FEED-06** (`KeptChatsTests`, `SessionChatWiringTests` kept-copy tests): the kept copy is the same sealed envelope, now with `live` inside. Unchanged and green. A kept copy shows a stale `live`, so the phone treats `live` from a kept copy as stale (`as of`) until a fresh record arrives (`testKeptCopyLiveShowsAsOf`, new).
- **Tail-first** (`session_chat_tail_test.go`): `ChatFetch` keeps its signature. `TestSessionChatTailThenFullParsesOnce` counts `Fetch` calls, and the separate `Live` read does not count, so it stays green. The tail payload carries no `live`, because the full payload follows within a pass.
- **PROJ-16** (`TestProj16_*` in `session_input_test.go`): the delivery and hold logic is unchanged, and `OnApplied` is called after the outcome is decided. They stay green.
- **Not inventory, but pinned:** `WorkchatWiringTests` "Sent" captions stay green, because the override lives in a new type. `ChatComposerQueueTests` and `ChatConversationModelTests` stay green, because the provisional bubble is additive.
- **CHAT-05/06** (`ChatUISourceScanTests`): the new view code lives in ChatUI and names no machine (`ChatHostText`). Green.

## Promises → tasks → tests

| Promise | Task | Test |
|---|---|---|
| The phone sees the current tool or "Thinking…" and a turn timer above the composer | #2934, #2936 | `TestSessionChatLive*`, `WorkchatLiveLineModelTests` |
| The answer reaches the phone ~1 s after the transcript write | #2935 | `TestSessionChatKick*`, `TestSessionInputAppliedKicksChat` |
| A submitted line says "Agent took it" within ~1 s of the agent starting | #2936 | `WorkchatLineProgressTests` |
| No blank reply row in the AI chat | #2937 | `ChatMessageRowThinkingTests` |
| The owner's bubble shows at once on the phone | #2938 | `ChatComposerProvisionalTests` |
| FEED-05 is amended only as approved | #2934, #2939 | `TestFeed05_MatchesKitFixtureKeys` (strengthened) |

## v1 limits

- No steps list on the phone (ask #2451).
- A Codex session gets the live line, but still no composer (unchanged).
- A subagent's screen shows no live line.
