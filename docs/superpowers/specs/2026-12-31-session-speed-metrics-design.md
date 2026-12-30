# Session speed metrics: the hub's and the phone's timings tell the truth

Target #4099 (package D of #4084 "the relay does not feel faster than iCloud"). Follows live link R7
(`docs/features/live-link.md`) and `2026-11-18-relay-latency-research.md`.

Mockup: [`docs/design/mockups/session-speed-metrics/`](../../design/mockups/session-speed-metrics/README.md).

## 1. The problem

This package makes nothing faster. It makes the numbers usable, so that packages A (#4097, session start) and
B (#4098, session chat) can be checked with them.

What is wrong today (each point was read in the code):

1. **The hub's `applied_saved` and `read_saved` wait for a real write.** `measure.Recorder.Saved` runs only when a
   cycle wrote the kind (`Publisher.stampSaved`). When the slice was already fresh, nothing is written, the apply
   keeps waiting, and the first unrelated write of that kind in the next 60 s closes it. The sample then shows
   that unrelated delay. This is the "p90 above 10 s on a fresh slice" in `watchtower hub diagnostics`.
2. **`nudge_saved` is stamped with the end of the whole cycle** (`Publisher.stampCycleDone`, one clock read for all
   kinds), so a fast kind carries the time of the slow kinds published after it.
3. **A runner-fed source hides the age of its data.** `SessionChatSource.Items` returns payloads cached by an
   earlier feed read. The publisher stamps the kind with "the read began now", so a cycle that republished a
   cache older than the apply closes the apply's sample.
4. **`session_input` measures the wrong slices.** Its nudge is `terminal_session` + `session_timeline`; the owner
   looks at the session feed (`session_chat`).
5. **The phone records `confirm_ms` only for board overlays, ask answers and automation runs.** `session_start`,
   `session_input` and `session_chat_request` have no tap → result timing.
6. **`wake_ms` and `confirm_ms` have no reader.** Settings → Diagnostics shows only `answer_ms` and `result_ms`.

## 2. What changes

| # | Promise | Where |
|---|---|---|
| P1 | An apply's wait ends at the first handling of one of its measured kinds whose data was read after the apply, written or not. | hub |
| P2 | The stamp is taken per kind, when that kind's publish ends, not at the end of the cycle. | hub |
| P3 | `applied_saved` and `read_saved` are written only when that same handling wrote the kind. A later write never closes an old apply. | hub |
| P4 | A runner-fed source reports when its cached data was read; a cache older than the apply closes nothing. `session_chat` does this. | hub |
| P5 | An unchanged feed re-read closes the wait at once (`nudge_saved`), without waiting for a publish cycle. | hub |
| P6 | `session_input` is measured against `session_chat`. What it nudges does not change. | hub |
| P7 | The phone records `confirm_ms` for `session_start`, `session_input` and `session_chat_request`. | phone |
| P8 | Settings → Diagnostics shows the confirm and the wake timings, as in the mockup. | phone |
| P9 | `watchtower hub diagnostics` needs no change; the phone's numbers stay on the phone (§6). | hub |

No new table, no new column, no new step value, no migration, no change to the wire or to the shared
`action_effect_kinds` fixture.

## 3. Approaches

| Approach | Trade-off |
|---|---|
| **A. One per-kind stamp, "handled", with a `wrote` flag (chosen)** | Replaces two recorder calls with one. Keeps the three step names and the table. An unchanged slice gives `nudge_saved` only, so `read_saved` always means a real write. |
| B. Write `applied_saved`/`read_saved` for unchanged handlings too | Every wait gets all three samples, but `read_saved` then mixes "written" and "nothing to write", and its meaning in the docs and in the research note changes. |
| C. A new step `handled` | The cleanest names, but needs a migration of the `step` CHECK (a table rebuild) and a new row in every reader. The task says no new tables or protocols without need. |

For `session_input` (P6):

| Approach | Trade-off |
|---|---|
| **A. A measure-only kind list beside `Nudges` (chosen)** | `NudgeTable`, the shared fixture `hub_contract_cases.json` and the phone's `ActionEffectKinds` stay as they are. One optional field. |
| B. Add `session_chat` to the nudge of `session_input` | Changes what the hub publishes and the three-way pinned table, for a package that must not change behaviour. The feed read is already started by `Chat.Kick`. |

## 4. The hub

### 4.1 The recorder (P1, P2, P3)

`measure.Recorder.Saved` and `NudgeCycleDone` are replaced by one method:

```go
// Handled stamps one handling of kind: its data was read at readAt, its publish ended at doneAt,
// wrote says whether a record was written.
func (r *Recorder) Handled(transport, kind string, readAt, doneAt time.Time, wrote bool)
```

For every waiting apply with the same transport, with `kind` among its measured kinds, with
`readAt.After(appliedAt)` and with `doneAt − appliedAt ≤ SaveWait`:

- write `nudge_saved` = `doneAt − appliedAt`;
- when `wrote`: also write `applied_saved` = `doneAt − appliedAt` and `read_saved` = `doneAt − readAt(apply)`;
- remove the apply from the waiting list.

An apply older than `SaveWait` (60 s) is removed with no sample, as today. The `saved` and `nudged` flags of
`waiting` go away: one handling closes the wait.

`slices.SaveLatency` becomes `Handled(transport, kind string, readAt, doneAt time.Time, wrote bool)`. The publisher
calls it from `settle` for each kind, with `p.clock()` read at that moment. `stampSaved`, `handledStamp`,
`stampCycleDone`, the `handled` list and the deferred call in `Cycle` are removed. A kind that failed, was kept
or was deferred is not handled and stamps nothing, as today.

### 4.2 The age of cached data (P4)

An optional interface in `internal/hub/slices`:

```go
// ReadTimer is a source whose Items come from an earlier read.
type ReadTimer interface {
	// ItemsReadAt is when the oldest read behind the current Items began; zero when a watched
	// item was never read.
	ItemsReadAt() time.Time
}
```

In `prepareKind`, when the kind's source is a `ReadTimer`, `pr.readAt` is `ItemsReadAt()` when that is earlier
than the clock (a zero value included). A zero `readAt` matches no apply. Sources without the interface keep
`readAt = clock`, which is right for the sources that read the database inside the cycle.

`SessionChatSource` implements it: the start time of the read whose payload is stored, per watched session; the
minimum over the watched sessions. A read in flight does not count.

**Known limit:** the other runner-fed kinds (`session_report`, `permission_request`, `tune_feed`) do not implement
`ReadTimer` in this package. Their samples can still be closed by a cycle over an older cache. The interface is
there for them; each adoption is a few lines in its source.

### 4.3 An unchanged re-read (P5)

`SessionChatSource` gets one option, `OnRead func(sessionID int64, readAt time.Time, changed bool)`, called at
the end of every successful feed read, outside the source's mutex. A failed read does not call it.

The wiring connects it: when `changed` is false it calls `Publisher.NoteRead(KindSessionChat, readAt)`, which calls
`Latency.Handled(currentTransport, kind, readAt, clock(), false)`. When `changed` is true nothing is stamped here:
the source's `OnChange` already asks for a publish, and that cycle stamps the kind with `wrote`.

`session_chat.go` is being rewritten by package B. The two pieces (`ItemsReadAt`, `OnRead`) are added after B is
merged into the umbrella, or by B with these signatures (agreed with session #652, which adds them in its branch; not an owner decision). A cold open stores two payloads from one read (the tail, then the full feed): both carry that read's start, and `OnRead` is called once, after the full feed.

### 4.4 `session_input` (P6)

`actions.KindOptions` gets `Measured []string`: the slice kinds the latency wait matches. Empty means `Nudges`.
`order.go` passes `Measured` (or `Nudges`) to `Latency.Applied` and still passes `Nudges` to the nudge.
`session_input` is registered with `Measured: {"session_chat"}`.

When the session's feed is not watched (no phone has the chat open), no handling of `session_chat` matches and
the apply is dropped after 60 s with no `applied_saved`, `read_saved` or `nudge_saved`. Its `read_applied` sample
is still written.

### 4.5 Writers and races

| Data | Writers | Who wins |
|---|---|---|
| The waiting list (memory) | `Applied` (the action processor), `Handled` (the publisher's cycle; `NoteRead` from the feed runner), `Flush`/expiry | All under the recorder's one mutex. The first `Handled` that matches closes the wait; a second one finds nothing. A cycle and an unchanged re-read racing for one apply give one set of samples, from whichever took the mutex first. |
| The sample buffer (memory) | the same calls, `EventRead` | The same mutex; capped at 4096, newer samples dropped. |
| `latency_samples` (sidecar) | `Flush` only | One writer. |

`Applied` runs after the outcome commits; a handling whose read began before that never matches
(`readAt.After(appliedAt)`), so a cycle that was already reading when the apply landed cannot close it.

### 4.6 Failures

| Case | Result | Test |
|---|---|---|
| The hub stops or restarts with an open wait | The list is memory only: no sample. Buffered samples not yet flushed are lost, as today. | `TestRecorder_NewRecorderHasNoWaits` (a new recorder over the same store closes nothing) |
| A kind's publish fails mid-cycle | The kind is not handled; the wait stays; the next successful handling closes it, or it expires. | `TestCycleFailedKindStampsNothing` |
| No handling within 60 s | Dropped, no sample. | `TestRecorder_ExpiredApplyGivesNoSample` (the existing 60 s test, renamed to the new call) |
| The first handling did not write, a write comes later | `nudge_saved` only; the later write closes nothing. | `TestRecorder_UnchangedHandlingClosesTheWait` |
| A cycle over a cache read before the apply | No match. | `TestCycleStaleCacheDoesNotCloseApply` |
| A watched feed never read (`ItemsReadAt` zero) | No match. | same test, zero case |
| The feed read fails | `OnRead` is not called; the wait stays. | covered in the `session_chat` source test added with the hook |
| The transport switches between apply and handling | Transports differ: no match; the wait expires. As today. | existing `latency_test.go` switch case, moved to the new call |

## 5. The phone

### 5.1 `confirm_ms` for sessions (P7)

All three use the existing `ReplicaStore.recordConfirm(kind:ms:transport:at:)` and the existing `latency_confirm`
table. The tap time is kept in memory.

| Kind | From | To | No sample when |
|---|---|---|---|
| `session_start` | the tap on Start (`StartAttempt.tappedAt`, added by package A) | the sheet opens the started session (`openStarted(_:)`, package A's single auto-open point: the applied echo with a session id and the session's record in the replica) | the start fails; the sheet is closed before; the app is killed or restarted (a restored attempt has no tap time) |
| `session_input` | `SessionChatViewModel.noteOutgoing` (the line is sent from the chat) | the sent line is found in the feed record (`dropShownSent`, `SentLine.isShown(in:)`) | the line passes its 90 s sent limit; the line is sent from another screen; the screen is closed; the app is killed |
| `session_chat_request` | the chat screen appears (`appeared()`), for an open that sends a request | the first feed record from the tower for this open is shown (`recordArrived`) | a kept copy is all that is shown; the screen is closed before the record; the app is killed |

A kept copy on screen is not a confirmation: the number must show how fast the tower's record arrives.

The transport of a sample is the route at confirmation time, as for the existing overlay samples. A negative
interval (the wall clock stepped back) records nothing.

Writers of `latency_confirm`: `OverlayBook` (board, ask answer, automation run) and the three points above, all on
the main actor through `ReplicaStore.recordConfirm`. They write different kinds and only insert rows; there is no
race to win.

The confirmation points for `session_start` and the chat were agreed with sessions #651 and #652. `StartSessionSheet.swift`,
`SessionStarter.swift` and `SessionStartModels.swift` are edited only after package A is in the umbrella;
`SessionChatViewModel.swift` only after package B is, under a claim.

### 5.2 Settings → Diagnostics (P8)

As in the mockup. `LatencyDiagnosticsReader` also reads `confirmSamples(since:)` and `wakeSamples(since:)` for the
same seven days; `LatencyDiagnosticsModel` builds two more sections; `DiagnosticsView` draws them with the existing
`SettingsCard` and row.

- **"Tap → shown on this iPhone · 7 days"**: rows in this order, each only when it has samples: Start a session,
  Send to a session, Open a session chat, Board change (the five board kinds together), Answer an ask, Run an
  automation. Count on the right ("12 actions", "1 action"). One line per transport with samples, Relay first:
  `Relay: p50 1.4 s · p90 3.2 s`. A confirm kind the model does not know is not shown.
- **"Return to the app → data read · 7 days"**: one row per transport with samples, Relay first; count
  ("96 returns", "1 return"); one line `p50 0.6 s · p90 1.8 s`.
- The footer "Measured on this iPhone only. Nothing is sent anywhere." sits under the last timing card shown.
- A card with no sample is not shown. When the first card has no sample and a new card has one, the page shows
  the new cards without the first one. With no sample of any kind the page shows the existing empty text. Loading,
  "needs an updated tower" and error are unchanged.
- Numbers use the existing `seconds` and `percentile`.

Failures: a read error of either new query puts the page in the existing error state with Retry (one read, one
state). The Release build has no relay: the lines and rows show iCloud only, with no "Relay" word.

## 6. `hub diagnostics` and the phone's numbers (P9)

The phone sends none of its four timings to the hub. The one exception is a single `wake_ms` inside
`session_chat_request.last_open`, which the hub logs and does not store. So `watchtower hub diagnostics` cannot
print the phone's numbers, and this package does not add that.

The simplest path, if it is wanted later: the phone adds a content-free summary (per transport and kind: count,
p50, p90 of the last 7 days) to `last_open` of `session_chat_request`, which it already sends; the hub keeps the
last summary per phone in memory or in one sidecar row and `hub diagnostics` prints it. It changes the text
"Nothing is sent anywhere" on the phone, so it needs the owner's decision.

`hub diagnostics` itself does not change: it already prints every step per transport and action kind. After this
package its `read_saved` and `applied_saved` rows hold only real writes.

## 7. Tests that read the touched code

No `docs/inventory` guard covers the hub's or the phone's latency samples, `NudgeTable`, or `hub diagnostics`.
The adjacent guards are not touched: FEED-05/FEED-06 (`TestFeed05_*` in `session_chat_test.go`: the hooks add no
change to what is read or published), PROJ-16, DIAG-01 (`watchtower diagnostics`, another command). If a hook in
`session_chat.go` would make a `TestFeed0N_` test fail, the work stops and the owner is asked.

Ordinary tests that change:

| Test | Fails? | Fix |
|---|---|---|
| `internal/hub/measure/measure_test.go` (`…NudgeCycleDoneResolvesWithoutWrite`, `…WrittenCycleGivesBothSavedAndNudgeSaved`, the 60 s test) | does not compile | rewritten to `Handled`; same expectations, plus "a later write closes nothing" |
| `internal/hub/slices/latency_test.go` (`TestCycleEndStampsEachHandledKind` and the others) | fails | per-kind stamp time instead of the cycle end; renamed `TestCycleStampsEachKindAtItsOwnEnd` |
| fakes of `SaveLatency` in `publish_now_test.go`, `batch_test.go`, `batch_pause_test.go`, `pause_midcycle_test.go` | do not compile | one method |
| `internal/hub/latency_wiring_test.go` (count of `read_saved` equals `applied_saved`, `nudge_saved` ≥ 1), `interop_measure_test.go` | may fail | expectations per the new rule: `nudge_saved` per closed wait, the other two only for written handlings |
| `internal/hub/actions/processor_test.go` (the `Latency.Applied` kinds) | fails for `session_input` | expects `session_chat` |
| `nudge_fixture_test.go`, `ActionLatencyTests.swift` (`ActionEffectKinds`), `session_start_test.go` | pass | `NudgeTable` is not changed |
| `cmd/hub_test.go` (hub diagnostics) | pass | no change |
| `LatencyDiagnosticsModelTests.swift` | passes for the old card; new cases added | the header and footer texts stay |
| `ScreenshotTourTests.swift` S37–S40, S48 | compile fix if the reader's fixed state changes shape | one new frame S37c with all three cards |
| `PendingOverlayTests`, `ActionLatencyTests` (table columns) | pass | no schema change |

## 8. Tasks and tests

| Task | Promises | Tests |
|---|---|---|
| T1 Recorder `Handled` + per-kind stamp in the publisher | P1, P2, P3 | `measure_test.go`: `TestRecorder_UnchangedHandlingClosesTheWait`, `TestRecorder_WrittenHandlingGivesAllThree`, `TestRecorder_LaterWriteClosesNothing`, `TestRecorder_ExpiredApplyGivesNoSample`, `TestRecorder_NewRecorderHasNoWaits`; `latency_test.go`: `TestCycleStampsEachKindAtItsOwnEnd`, `TestCycleFailedKindStampsNothing`; `latency_wiring_test.go` |
| T2 `Measured` for `session_input` | P6 | `processor_test.go`: `TestAppliedPassesMeasuredKinds`; a registration test that `session_input` measures `session_chat` and still nudges the two session slices; `nudge_fixture_test.go` unchanged and green |
| T3 `ReadTimer`, `Publisher.NoteRead`, the `session_chat` hooks and wiring | P4, P5 | `latency_test.go`: `TestCycleStaleCacheDoesNotCloseApply` (stale, fresh and zero); `TestNoteReadClosesUnchangedReRead`; `session_chat_test.go`: `ItemsReadAt` is the stored read, not the one in flight; `OnRead` not called on a failed read; a wiring test: `session_input` applied, feed re-read unchanged → one `nudge_saved`, no `read_saved` |
| T4 Phone: confirm for `session_input` and `session_chat_request` | P7 | `SessionChatTimingTests`/view-model tests with a test clock: a sample at the shown line; none after the sent limit; none for a kept copy; a sample at the first record; none when closed first |
| T5 Phone: confirm for `session_start` | P7 | a `StartSessionSheet`/starter test: a sample from `tappedAt` to `openStarted`; none on a failed start |
| T6 Phone: Diagnostics reader, model, view, screenshot frame | P8 | `LatencyDiagnosticsModelTests` (rows, order, merged board kinds, unknown kind hidden, counts, iCloud only, footer place); reader test for the error state; `ScreenshotTourTests` S37c |
| T7 Docs and guide | P9 and every changed contract | `go test ./docs/guide`; `docs/features/live-link.md` (R7), `go-hub.md`, `mobile-companion.md`, `relay-client.md`, `session-chat-feed.md`, `docs/features/README.md`, `docs/guide/features/iphone.md` |

No test waits on real time: the recorder, the publisher and the phone models take a clock.

## 9. Not in this package

- Any change in speed, in what is nudged or in what is published.
- The phone's numbers in `hub diagnostics` (§6).
- `ReadTimer` for runner-fed kinds other than `session_chat`.
- A sample for a session line sent outside the chat screen.

## Decisions

- The hub's sample closes when the nudged kind is handled, also with no change; the stamp is per kind — owner, target #4099.
- `session_input` measures the session feed slice — owner, target #4099.
- The phone records `confirm_ms` for `session_start`, `session_input`, `session_chat_request` and shows wake and confirm in Settings → Diagnostics — owner, target #4099.
- `hub diagnostics` prints the phone's numbers only if the phone already sends them; otherwise the simplest path is described — owner, target #4099. It does not send them (§6).
- No new tables or protocols without need — owner, target #4099.
- The Diagnostics layout — owner, ask #3514 (design review).
- Session's own calls (recorded with `record_decision`): an unchanged handling gives `nudge_saved` only (§3); the
  measure-only `Measured` list instead of a nudge change (§3); a kept copy is not a confirmation (§5.1);
  `ReadTimer` only for `session_chat` (§4.2).
