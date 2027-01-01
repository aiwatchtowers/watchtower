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
| P1 | An apply's wait ends at the first handling of what it measures (a kind, or one record of a kind) whose data was read after the apply, written or not. | hub |
| P2 | The stamp is taken when that kind or record is done, not at the end of the cycle. | hub |
| P3 | `applied_saved` and `read_saved` are written only when that same handling wrote. A later write never closes an old apply. | hub |
| P4 | `session_chat`, the one source that publishes from a memory cache, reports when each record's data was read; a cache older than the apply closes nothing. | hub |
| P5 | `session_chat_request` on a feed that is already fresh closes at once (`nudge_saved`) at the end of the feed re-read. | hub |
| P6 | `session_input` and `session_chat_request` are measured against the `session_chat` record of their own session, never another session's. `session_input` closes only on a write of that record. What the actions nudge does not change. | hub |
| P7 | The phone records `confirm_ms` for `session_start`, `session_input` and `session_chat_request`. | phone |
| P8 | Settings → Diagnostics shows the confirm and the wake timings, as in the mockup. | phone |
| P9 | In `watchtower hub diagnostics` a kind whose slice was already fresh has no sample longer than its own handling. The command's code does not change; the phone's numbers stay on the phone (§6). | hub |

No new table, no new column, no new step value, no migration, no change to the wire or to the shared
`action_effect_kinds` fixture.

## 3. Approaches

| Approach | Trade-off |
|---|---|
| **A. One per-kind stamp, "handled", with a `wrote` flag (chosen)** | Replaces two recorder calls with one. Keeps the three step names and the table. An unchanged slice gives `nudge_saved` only, so `read_saved` always means a real write. |
| B. Write `applied_saved`/`read_saved` for unchanged handlings too | Every wait gets all three samples, but `read_saved` then mixes "written" and "nothing to write", and its meaning in the docs and in the research note changes. |
| C. A new step `handled` | The cleanest names, but needs a migration of the `step` CHECK (a table rebuild) and a new row in every reader. The task says no new tables or protocols without need. |

For the session actions (P6):

| Approach | Trade-off |
|---|---|
| **A. A measure rule beside `Nudges`: kinds, the record, "needs a write" (chosen)** | `NudgeTable`, the shared fixture `hub_contract_cases.json` and the phone's `ActionEffectKinds` stay as they are. One optional field per action kind. |
| B. Add `session_chat` to the nudge of `session_input` | Changes what the hub publishes and the three-way pinned table, for a package that must not change behaviour. The feed read is already started by `Chat.Kick`. |
| C. Match by kind only | Simplest, but an unchanged read of another open session closes this session's wait, and the sample is wrong. |

## 4. The hub

### 4.1 The recorder (P1, P2, P3)

`measure.Recorder.Saved` and `NudgeCycleDone` are replaced by one method:

```go
// Handled stamps one handling of kind, or of its record item ("" = the kind as a whole): its data
// was read at readAt, it was done at doneAt, wrote says whether a record was written.
func (r *Recorder) Handled(transport, kind, item string, readAt, doneAt time.Time, wrote bool)
```

A waiting apply holds what `Applied` gave it: the measured kinds, an optional record id (`item`) and
`needsWrite`. A handling closes the apply when all of these hold:

- the transport is the same and `kind` is among the apply's kinds;
- the apply's `item` equals the handling's `item` (an apply with no item matches only kind-level handlings; an
  apply with an item matches only handlings of that record);
- the data was read after the apply: `readAt.After(appliedAt)`; for an apply with an `item` or `needsWrite`
  `readAt.After(readAt of the apply)` (see §4.4);
- `wrote`, when the apply is `needsWrite`;
- `doneAt − appliedAt ≤ SaveWait` (60 s).

Closing writes `nudge_saved` = `doneAt − appliedAt`; when `wrote`, also `applied_saved` = `doneAt − appliedAt`
and `read_saved` = `doneAt − readAt(apply)`; then the apply leaves the list. An apply older than `SaveWait` is
removed with no sample, as today. The `saved` and `nudged` flags go away: one handling closes the wait.

`slices.SaveLatency` becomes this one method. The publisher calls it in two places, each with `p.clock()` read at
that moment:

- **per kind**, from `settle`: `item` empty, `wrote` = the cycle wrote a record of the kind;
- **per record**, where it already calls `OnSaved` (`publisher.go`, the unchanged branch and the saved branch):
  `item` = the record id, `wrote` = not unchanged.

`stampSaved`, `handledStamp`, `stampCycleDone`, the `handled` list and the deferred call in `Cycle` are removed.
A kind that failed, was kept or was deferred stamps nothing, as today.

### 4.2 The age of cached data (P4)

The publisher stamps a kind with "the read began now" (`pr.readAt = p.clock()` before `Items`). That is right for
every source that reads the database or a file inside `Items`. Checked: `tune_feed` (`ReadTuneFeed` per call),
`chat_feed`, `session_report` (reads the stored reports), the board and session slices do. Only
`SessionChatSource.Items` returns payloads built by an earlier read.

So `tune_feed_request` and `watchman_chat_start` (measured by `tune_feed`) need no `ReadAt`: every cycle reads
the Tune feed from the database inside `Items`, and the cycle's clock is the true read time. Their long samples
today come from point 1 of §1 (the wait for an unrelated later write), which §4.1 removes.
`TestFreshSliceGivesNoSlowSample` runs with `tune_feed_request` as one of its cases.

`slices.Item` gets one optional field:

```go
// ReadAt: when the read behind Payload began; zero = during this Items call.
ReadAt time.Time
```

The per-record stamp uses `Item.ReadAt` when it is set, else `pr.readAt`. `ReadAt` is not part of the record's
hash or payload. `SessionChatSource.Items` fills it under the same mutex hold that copies the payload, so the time
and the content always belong to one read: a newer read stored after `Items` returned changes neither (it is
published, with its own time, by the next cycle). A read in flight does not count. The kind-level stamp of
`session_chat` keeps the cycle's clock; no action is measured against the whole kind (§4.4).

**Known limit:** `session_report_request` closes when the cycle after it handled `session_report`. The cycle reads
the stored report, which may be the old one while a new one is still being made. Its `nudge_saved` then shows
the handling, not the new report. This package does not change it.

### 4.3 A feed that is already fresh (P5)

`SessionChatSource` gets one option, `OnRead func(id string, readAt time.Time, changed bool)`: called at the end
of every successful feed read with the record id, outside the source's mutex. A failed read does not call it.

The wiring connects it: when `changed` is false it calls `Publisher.NoteRead(KindSessionChat, id, readAt)`, which,
when the record is current, calls `Latency.Handled(currentTransport, kind, id, readAt, clock(), false)`, and
otherwise notes the read for the running cycle. When `changed` is true nothing is
stamped here: the source's `OnChange` already asks for a publish, and that cycle stamps the record with `wrote`.

`session_chat.go` is being rewritten by package B. Session #652 fills `Item.ReadAt` and adds `OnRead` in its branch with
these signatures (the owner's brief tells the packages to agree on shared code between themselves). A cold open
stores two payloads from one read (the tail, then the full feed): both carry that read's start, and `OnRead` is
called once, after the full feed.

### 4.4 The session actions (P6)

`actions.KindOptions` gets an optional rule:

```go
// Measure overrides what the latency wait of the kind matches (nil: Nudges, the whole kind).
type Measure struct {
	Kinds      []string
	Item       func(a wire.ActionRequest) string // the record id; nil = the whole kind, "" = no wait
	NeedsWrite bool                                // only a written handling closes the wait
}
```

`order.go` passes the rule to `Latency.Applied` and still passes `Nudges` to the nudge.

| Action | Kinds | Item | NeedsWrite |
|---|---|---|---|
| `session_input` | `session_chat` | the session id | yes |
| `session_chat_request` | `session_chat` | the record id (`<session>` or `<session>-<agent>`) | no |
| every other kind | its `Nudges` | none | no |

Why `session_input` needs a write: the first re-read after the input often finds the feed unchanged, because the
agent has not logged the line yet. Closing there would measure an empty read. With `NeedsWrite` the wait ends at
the first written save of that session's feed whose read began after the processor reached the action. The
threshold is the processor's read and not the commit, because the handler types the line before the outcome
commits, and a feed read that began in between can already hold the line.

**Limit, stated:** the hub does not look for the line in the feed. A write caused by other agent output in the
same window closes the wait too. The exact "the line is in the feed" timing is the phone's `confirm_ms` (§5.1).

When the session's feed is not watched (no phone has the chat open), nothing handles that record and the apply is
dropped after 60 s with no `applied_saved`, `read_saved` or `nudge_saved`. Its `read_applied` sample is written.

An action with no usable session id gives an empty item: the apply's `read_applied` sample is written and no
wait is kept, so the action never matches the whole `session_chat` kind.

### 4.5 Writers and races

| Data | Writers | Who wins |
|---|---|---|
| The waiting list (memory) | `Applied` (the action processor), `Handled` (the publisher's cycle, per kind and per record; `NoteRead` from the feed runner), `Flush`/expiry | All under the recorder's one mutex. The first `Handled` that matches closes the wait; a second one finds nothing. A cycle and an unchanged re-read racing for one `session_chat_request` give one set of samples, from whichever took the mutex first. |
| The sample buffer (memory) | the same calls, `EventRead` | The same mutex; capped at 4096, newer samples dropped. |
| `latency_samples` (sidecar) | `Flush` only | One writer. |

`Applied` runs after the outcome commits. A kind-level wait matches only a read that began after that
(`readAt.After(appliedAt)`), so a cycle that was already reading when the apply landed cannot close it. A record
wait (an item, or `needsWrite`) matches a read that began after the processor read the action
(`readAt.After(w.readAt)`), since the apply itself starts the feed's read before its outcome commits.

### 4.6 Failures

| Case | Result | Test |
|---|---|---|
| The hub stops or restarts with an open wait | The list is memory only: no sample. Buffered samples not yet flushed are lost, as today. | `TestRecorder_NewRecorderHasNoWaits` |
| A kind's publish fails mid-cycle | Nothing is stamped; the wait stays; the next successful handling closes it, or it expires. | `TestCycleFailedKindStampsNothing` |
| No handling within 60 s | Dropped, no sample. | `TestRecorder_ExpiredApplyGivesNoSample` |
| The first handling did not write, a write comes later | `nudge_saved` only; the later write closes nothing. | `TestRecorder_UnchangedHandlingClosesTheWait`, `TestRecorder_LaterWriteClosesNothing` |
| Slice already fresh, an unrelated write 30 s later | One `nudge_saved` of the handling's length; no `read_saved`. | `TestFreshSliceGivesNoSlowSample` (hub wiring, read through `LatencyStats`, which `hub diagnostics` prints) |
| Two chats open; the other session's feed is re-read or written | No match for this session's apply. | `TestRecorder_OtherRecordDoesNotClose`, `TestTwoOpenChatsCloseOnlyTheirOwn` (wiring) |
| `session_input`, feed re-read unchanged, then written with the line | The unchanged read closes nothing; the write gives all three samples. | `TestRecorder_NeedsWriteIgnoresUnchanged`, `TestSessionInputClosesOnFeedWrite` (wiring) |
| A record's payload read before the processor read the action (`Item.ReadAt` old) | No match. | `TestCycleStaleRecordDoesNotCloseApply` (old, fresh, unset) |
| A newer feed read is stored between `Items` and the save | The stamp carries the read time of the payload that was saved, not the newer one. | `TestItemsReadAtBelongsToItsPayload` (`session_chat_test.go`) |
| The feed read fails | `OnRead` is not called; the wait stays. Exception: a failed read that strips the activity line publishes the payload under the last successful read's `ReadAt`, and that write can close a `session_input` wait with no new dialog. | `session_chat` source test added with the hook |
| The transport switches between apply and handling | Transports differ: no match; the wait expires. As today. | the existing switch case in `latency_test.go`, moved to the new call |

## 5. The phone

### 5.1 `confirm_ms` for sessions (P7)

All three use the existing `ReplicaStore.recordConfirm(kind:ms:transport:at:)` and the existing `latency_confirm`
table. The tap time is kept in memory.

| Kind | From | To | No sample when |
|---|---|---|---|
| `session_start` | the tap on Start (`StartAttempt.tappedAt`, added by package A) | the sheet opens the started session by itself (`SessionStarter.openedEarly`, package A's single auto-open point: the applied echo with a session id and the session's record in the replica) | the start fails; the sheet is closed before; the app is killed or restarted (a restored attempt is one this run did not send); the start is resent from Not delivered; the session already shows failed at the open (a failure after the open keeps the sample); the app went to the background after the tap, before the open; a resume of a session whose old record still reads failed. The interval is on the wall clock (the outbox row's tap time): only a clock stepped back is guarded |
| `session_input` | `SessionChatViewModel.noteOutgoing` (the line is sent from the chat) | the sent line is found in the feed record (`dropShownSent`, `SentLine.isShown(in:)`) | the send fails; the line passes its 90 s sent limit; the feed already shows the line when its outbox row is first seen; the line is sent from another screen (no chat model holds its tap time); the screen is closed; the app goes to the background; the session record is missing (nothing is visible; the lines that wait are dropped); the app is killed |
| `session_chat_request` | the chat screen appears (`appeared()`) | the first content of the feed is on screen for this open: the kept copy when there is one, else the first record from the tower | the screen is closed before any content; the app goes to the background; the replica was read and has no such session; the app is killed |

Added in review: an open made before the replica's first read (a cold start into the session) ends at the later of
the first feed content and the session's record. Known limits, not fixed: of two identical lines sent in a row one
feed entry confirms both; a Retry row is timed as a send; a line sent in the moment before the app leaves for the
background, or one whose row is still pending when its session record comes back after more than 90 s (timed
from the return), can give one wrong sample; a read whose keys were refused loses the open's sample.

The owner's words are "from the tap to the visible result", and the mockup says "to the first content shown". So
a kept copy on screen is a confirmation, and such an open gives a small number. How fast the tower's record
arrives after an open stays in the existing open log line (`tap_to_record`), which this package does not change.

The open is counted from `appeared()`, the same start the app's existing open log (`tap_to_record_ms`) uses. The
tap on the session row is not recorded today; the navigation push between the tap and `appeared()` is not in the
number. The mockup's "from the tap on the session" means this start.

The three points share one pure helper, `ConfirmInterval.ms(from:to:)`: nil for a missing tap time or a negative
interval, so each caller records nothing in those cases.

The transport of a sample is the route at confirmation time, as for the existing overlay samples. A negative
interval (the wall clock stepped back) records nothing (the helper above).

Writers of `latency_confirm`: `OverlayBook` (board, ask answer, automation run) and the three points above, all on
the main actor through `ReplicaStore.recordConfirm`. They write different kinds and only insert rows; there is no
race to win. A known limit, parked: a second shown view of the same session could time a line sent from the first.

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
- The new cards are shown only when the page is in its rows state (the first card has samples), as the mockup
  says. A new card with no sample is not shown. Loading, empty, "needs an updated tower" and error are unchanged.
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

`hub diagnostics` itself does not change: it already prints every step per transport and action kind.

**The "done" check (P9).** After this package:

- `read_saved` and `applied_saved` rows hold only handlings that wrote, and never a write later than the first
  handling;
- `nudge_saved` of a kind whose slice was already fresh is the length of its own handling.

`TestFreshSliceGivesNoSlowSample` proves both through `LatencyStats`, the query the command prints. On an
installed tower the rows written before the upgrade stay in the 7-day window and age out; nothing is deleted.
The check on the owner's install (no fresh-slice row with p90 above 10 s among rows newer than the upgrade) can
only be made after a release that carries this package; the session's report says so.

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
| `internal/hub/actions/processor_test.go` (the `Latency.Applied` arguments), its fake `Latency` | does not compile | the new `Applied` arguments; `session_input` expects `session_chat`, its session id and `NeedsWrite` |
| fakes of `Config.OnSaved` users | pass | `OnSaved` itself does not change |
| `nudge_fixture_test.go`, `ActionLatencyTests.swift` (`ActionEffectKinds`), `session_start_test.go` | pass | `NudgeTable` is not changed |
| `cmd/hub_test.go` (hub diagnostics) | pass | no change |
| `LatencyDiagnosticsModelTests.swift` | passes for the old card; new cases added | the header and footer texts stay |
| `ScreenshotTourTests.swift` S37–S40, S48 | compile fix if the reader's fixed state changes shape | one new frame S37c with all three cards |
| `PendingOverlayTests`, `ActionLatencyTests` (table columns) | pass | no schema change |

## 8. Tasks and tests

| Task | Promises | Tests |
|---|---|---|
| T1 Recorder `Handled` (kind and record, `needsWrite`) + the publisher's two stamps | P1, P2, P3, P9 | `measure_test.go`: `TestRecorder_UnchangedHandlingClosesTheWait`, `TestRecorder_WrittenHandlingGivesAllThree`, `TestRecorder_LaterWriteClosesNothing`, `TestRecorder_ExpiredApplyGivesNoSample`, `TestRecorder_NewRecorderHasNoWaits`, `TestRecorder_OtherRecordDoesNotClose`, `TestRecorder_NeedsWriteIgnoresUnchanged`; `latency_test.go`: `TestCycleStampsEachKindAtItsOwnEnd`, `TestCycleStampsEachRecord`, `TestCycleFailedKindStampsNothing`; `latency_wiring_test.go`: `TestFreshSliceGivesNoSlowSample` |
| T2 `Measure` rule; `session_input` and `session_chat_request` registered with it | P6 | `processor_test.go`: `TestAppliedPassesMeasureRule`; a registration test: both actions measure `session_chat` with their record id, `session_input` needs a write, and `NudgeTable` is unchanged; `nudge_fixture_test.go` green |
| T3 `Item.ReadAt`, `Publisher.NoteRead`, wiring of package B's hooks | P4, P5, P6 | `latency_test.go`: `TestCycleStaleRecordDoesNotCloseApply`, `TestNoteReadClosesUnchangedReRead`; `session_chat_test.go` (with B's hooks): `TestItemsReadAtBelongsToItsPayload` (the stored read, not the one in flight, not a later one); `OnRead` not called on a failed read; wiring: `TestSessionInputClosesOnFeedWrite`, `TestTwoOpenChatsCloseOnlyTheirOwn`, `TestChatRequestOnFreshFeedClosesAtOnce` |
| T4 Phone: `ConfirmInterval`; confirm for `session_input` and `session_chat_request` | P7 | `ConfirmIntervalTests` (nil tap time, negative interval, rounding); view-model tests with a test clock: a sample at the shown line; none after the sent limit; none for a line sent through `SessionInputSender` with no chat model (another screen); a sample at the kept copy; a sample at the first record when there is no copy; none when closed first; a new model after "app killed" holds no tap time and records nothing for an old line |
| T5 Phone: confirm for `session_start` | P7 | `SessionStartConfirmTests`: a sample from `StartAttempt.tappedAt` to `SessionStarter.openedEarly`, once, and a row with the session's transport; none on a failed start, a session already failed at the open, a sheet closed or the app in the background before the open, an attempt this run did not send (restored), a start resent from Not delivered, or a clock stepped back |
| T6 Phone: Diagnostics reader, model, view, screenshot frame | P8 | `LatencyDiagnosticsModelTests` (rows, order, merged board kinds, unknown kind hidden, counts, iCloud only, footer place, new cards absent in the empty state); reader test for the error state; `ScreenshotTourTests` S37c |
| T7 Docs and guide | every changed contract | `go test ./docs/guide`; `docs/features/live-link.md` (R7), `go-hub.md`, `mobile-companion.md`, `relay-client.md`, `session-chat-feed.md`, `docs/features/README.md`, `docs/guide/features/iphone.md` |

T3 waits for package B's commit with the hooks; T4 for B's merge into the umbrella; T5 for A's. T1, T2, T6, T7 do
not wait.

No test waits on real time: the recorder, the publisher and the phone models take a clock.

## 9. Not in this package

- Any change in speed, in what is nudged or in what is published.
- The phone's numbers in `hub diagnostics` (§6).
- A fix for `session_report_request` (§4.2, the known limit).
- A sample for a session line sent outside the chat screen: only the chat holds the feed record that confirms it.
- Deleting the samples written before the upgrade.

## Decisions

- The hub's sample closes when the nudged kind is handled, also with no change; the stamp is per kind — owner, target #4099.
- `session_input` measures the session feed slice — owner, target #4099.
- The phone records `confirm_ms` for `session_start`, `session_input`, `session_chat_request` and shows wake and confirm in Settings → Diagnostics — owner, target #4099.
- `hub diagnostics` prints the phone's numbers only if the phone already sends them; otherwise the simplest path is described — owner, target #4099. It does not send them (§6).
- No new tables or protocols without need — owner, target #4099.
- The Diagnostics layout — owner, ask #3514 (design review).
- Session's own calls (recorded with `record_decision`): an unchanged handling gives `nudge_saved` only (§3); the
  measure rule instead of a nudge change, per record, with "needs a write" for `session_input` (§4.4); no sample
  for a line sent outside the chat (§9); the phone's numbers are not sent to the hub (§6).
- Session's own calls that narrow the owner's words, for the owner to overrule in this review:
  - `session_input` closes on a written feed only, not "also with no change": an unchanged read right after the
    input is an empty read, and closing there would hide the real delay. Cost: no hub sample when the agent
    writes nothing for 60 s or no phone has the chat open; any agent output closes it.
  - The chat open starts at the screen's appearance, not at the tap (§5.1).
  - Samples written before the upgrade are kept, so `hub diagnostics` can show old long rows for up to 7 days;
    the check on the owner's install waits for a release (§6). Deleting rows would need a migration or a new
    command, which the brief asks to avoid.
- Agreed between sessions, on the owner's instruction to coordinate (not owner decisions): package B fills
  `Item.ReadAt` and adds `OnRead` in `session_chat.go`; package A adds `tappedAt` and `openStarted(_:)`.
