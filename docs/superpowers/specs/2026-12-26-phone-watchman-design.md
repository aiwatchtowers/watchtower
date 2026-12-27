# Watchman on the iPhone: a clear look and a start from the phone

**Target:** #3675. **Mockup:** [docs/design/mockups/phone-watchman/README.md](../../design/mockups/phone-watchman/README.md). Screens A–N are approved; O–R were added in v2 for the states found by the spec review, and their approval is asked together with this spec.

## 1. Goal

1. On the iPhone a session run by Watchman is told from an ordinary one at a glance: in the list, on its screen, and when its goal is reached.
2. The owner starts Watchman from the phone in one go: a task, a goal, criteria, **Start with Watchman**. The phone may be closed right after the tap.

Out of scope:

- What Watchman may decide, and the grants themselves. The start uses today's grants.
- The Progress, task and criterion screens. Only their sign changes.
- The Mac app.
- Handing over several sessions at once, or a target with all its sessions.

## Decisions

- D1. The look and the flow are those of the mockup, screens A–N. Source: ask #3139 (approved, no comments).
- D2. The phone gets both: a new design and the start of Watchman. Source: conversation (the request behind #3675).
- D3. The start and the hand-over are one request to the tower; the tower drafts a goal before a session exists. Source: ask #3139 (mockup README, "What this needs outside the phone").
- D4. If the session started and the hand-over failed, the session and the typed goal are kept, and Try again repeats only the hand-over. Source: ask #3139 (screen L).

Everything else below is the author's proposal, screens O–R included.

## 2. Approaches

| Approach | For | Against |
|---|---|---|
| **A. New action kind `watchman_start`** (picked) | One request, so the phone may be closed. An older hub does not know the kind and refuses it. | A new kind in the shared tables. |
| B. A `watchman` param on `session_start` | No new kind. | An older hub ignores the param and starts an ordinary session, silently. |
| C. The phone sends `session_start`, then `watchman_hand_over` | No hub change for the start. | If the phone closes in between, the session runs without Watchman. Fails D3. |

Order inside A: **start, then hand over.** Arming first would leave something armed after a failed launch. All refusals that can be known early are checked before the launch (§4, step 3).

## 3. User flow

### 3.1 Telling Watchman apart (A–D, N)

- **Sign:** the shield (`shield.lefthalf.filled`) on a purple tint. It replaces the ◈ mark everywhere on the phone.
- **List (A):** a **With Watchman** block above the state sections and below the asks. A row shows the goal, criteria steps, task counts and time. A session is in this block or in its state's section, never in both. The block is hidden when empty. Its data is the `watchman_session` slice, already on the phone.
- **Session screen (B):** the header says **Watchman**, with the session's number, title and time under it. The panel has the criteria bar with the state chip, and the tasks bar with its legend and **Progress**. Watchman's messages have the shield avatar, decisions have **OK** and **Correct…**, the send button is purple. Today's ⋯ items stay.
- **Before the first message (C):** the newest lines of the record's `journal`. An absent journal reads "Journal unavailable"; an empty one reads "Nothing yet today".
- **Ordinary session (D):** a shield button in the header opens today's hand-over sheet. It shows under the same conditions as today's ⋯ item, which stays.
- **Goal reached (N):** a green panel with **Finish**, **New goal…** and **Progress**. The session has left the With Watchman block: it is the owner's again (WATCHMAN-08).

### 3.2 Starting Watchman (E–M, O–R)

- **Entry points.** A target's detail has a second button, **Watchman**, which opens the start form with Watchman chosen (E). New session has the row **Who runs it: Me | Watchman** (F). Nothing starts before **Start with Watchman**.
- **With a target (G):** the goal and criteria are filled by the draft (§5) and can be edited. "Plan first, then ask me" is hidden and `plan_first` is not sent. A goal the target already has is shown instead of a draft.
- **The target's goal is already reached (P):** the form says "This goal is reached. Write a new one." and leaves the goal and criteria empty. **Draft goal and criteria** is there but does not run by itself. A criterion with unchanged text keeps its "met" verdict, so an old goal sent again could be reached at once; the tower refuses a set where every criterion is already met.
- **Without a target (H):** the task text and **Draft goal and criteria**. The text is the session's first prompt. The hand-over creates the target, as today.
- **Start is off** until there is a goal (1–500 characters) and at least one criterion (at most 12, each at most 300).
- **First time on a project (I):** the form also asks who merges and who approves the design, spec and plan. The data is the `orchestrator_setup` slice. Only what the project lacks is asked.
- **Existing session of the target:** **Open it** stays as today, and Start with Watchman starts a new session.
- **Watchman already has a session on this target (O):** the Watchman choice is off with "Watchman already works on this task" and **Open it**. A target has one goal, so a second session would work towards the same goal in parallel, and an edit in the form would change the goal under the first one. The tower checks it too (§4, step 3).
- **Progress (J):** Sent to your tower → Session started → Handing to Watchman → Watchman works on it. **Open Watchman** turns on at the last step. Each step is a real answer: `received`, the `held` echo with the session's id (§4, step 5), the `applied` echo, then the armed record. When no `held` echo carries the id (a launch over 30 s, or step 5 skipped), Session started and Handing to Watchman turn on together at the `applied` echo.
- **Tower away (K):** "Sent — waits for your tower". A request older than the session request age (24 h) is refused, never started late.
- **Hand-over failed (L):** the reason, **Try again** and **Open the session**. The tower answers `failed` with the session's id (§4, Result), so the phone keeps the request on disk.
- **Tower restarted after the session started (Q):** the `outcome_unknown` answer carries the session's id (§4, step 5). **Hand to Watchman** opens today's hand-over sheet for that session, filled; **Open the session** stays. If the session's record shows this hand-over (an arming of its own, or this goal) or comes to, the hand-over had gone through, and the screen is the finished J.
- **Tower restarted during the launch (R):** no id is known. "Session may have started", and **Show sessions** opens the session list. There is no new picker: the owner opens the session and taps its shield (D).
- **What was typed is kept (L, Q, R):** all three are a `failed` answer, and the phone's outbox keeps a failed request with its params on disk until it is removed. So the goal, criteria and choices survive an app that was killed, before or after the answer came.
  - It is removed only by **Dismiss**, or when the session's hand-over is confirmed (an `applied` hand-over, or a record that shows it: an arming of the session's own, or the typed goal; one armed through a parent target with another goal is neither). Opening the session, closing the screen, or an ordinary start on the same target does not remove it; a new Start with Watchman on that target replaces it. Today's `SessionStarter` clears a subject's failed starts in the first cases, so Watchman starts get their own rule.
  - While it is kept, the target (or New session, without a target) shows L, Q or R again, and the hand-over sheet of that session opens filled. In R, where no id is known, this is any unfinished session of the same target, or of that workbench without a target.
  - Nothing is typed twice and nothing is started twice.
- **Not possible (M):** the Watchman choice is visible, off, and says why: the missing grant, or "Update Watchtower on your tower" for an older hub. An ordinary start still works.

## 4. The action `watchman_start`

**Entity:** the target id, or none. **Params:**

| Param | Meaning |
|---|---|
| `workbench_id` | required |
| `brief` | the task text; required without a target unless there are images (1–4000 characters), as in `session_start` |
| `upload_ids` | images, as in `session_start` |
| `goal`, `criteria` | as in `watchman_hand_over` |
| `revision` | the target's goal revision the form was filled from; 0 without a goal |
| `auto_merge`, `reviews` | the choices of screen I, in `watchman_hand_over`'s format; absent when the project has them |
| `drafted_from`, `drafted_criteria` | as in `watchman_hand_over`: what the draft proposed, so Watchman learns from the owner's edits |

**Lists it joins:** `NonIdempotentKinds` (claimed before the handler, never run twice), `ReceivedEchoKinds`, `sessionRequestKinds` (24 h age), both nudge tables and the `action_effect_kinds` fixture section. Its nudge is the union of `session_start`'s and `watchman_hand_over`'s slices.

**Handler steps** (a launch longer than 30 s is `held` without a result, as `session_start` is today):

1. No Watchman on this hub → `not_supported`.
2. Grants: the start grants (`start_sessions`, typing, the phone's own toggle) and `permissions`. The refusals are the ones those checks give today. All are needed because the request does both things: it starts a session with typed text, and it hands it over (WATCHMAN-04).
3. Preflight, read-only, before anything starts:
   - the workbench and target exist, and the target is on that board;
   - the goal and criteria are valid;
   - the target's goal revision equals `revision`, else `stale`;
   - no unfinished session of this target is with Watchman, else the conflict `watchman_working`;
   - at least one criterion is new or not yet met, else the conflict `goal_reached`;
   - merge and review choices are stored or sent (`merge_unset`, `reviews_unset`, `reviews_changed`). As in `HandOver`, they are not required when an armed target already covers this one: the new session is then Watchman's from its start.

   The new `watchmangoal.Preflight` reuses the reads of `HandOver`, so the two cannot disagree. Any refusal here starts nothing and writes nothing.
4. Launch through the same `launch` as `session_start`, mode `new`, `plan_first` false. A failed launch answers as `session_start` does; nothing is armed. The start is marked `ForWatchman`: when the tower's default agent is one Watchman cannot take (none since #3542; an OpenCode start waits up to 30 s for its plugin's first report before the hand-over), it is refused before any session row, `not_supported` with the agent named (added 2026-12-27, after the harness modules landed). A session without a target is then named from the task text (`NameSession`), as `session_start` does after its `launch`; with images only it keeps the provisional title.
5. Store the session's id, then answer `held` with `{"session_id": …}` and carry on in the background. This is `withLateOutcome`'s own path (the kept `running_actions` row, the one late echo), entered right after the launch instead of at 30 s.
   - A new hub sidecar migration adds a nullable `session_id` to `running_actions`. The row still holds identity only, never the params. A launch that ends after 30 s already has its row; the id is written into it before step 6.
   - A hub that starts and finds such a row answers `outcome_unknown` with `{"session_id": …}` in the result. That echo replaces `held` in the same record, so the phone gets the id even if it was closed and never read `held`.
   - If the row cannot be kept or there is no late-echo writer, the handler goes on without this answer. A hub stop then gives `outcome_unknown` without an id (R).
6. `HandOver` on the new session, origin `owner_phone`. The grant is read again before the write, and the take-back count is keyed on the **new session's** id, taken right after the launch.
7. The late echo: `applied`, or `failed` with the session's id when the hand-over was refused.

The hub refreshes the start's slices after an `applied` echo only. For this kind it also does so right after the launch, so a session whose hand-over failed appears on the phone at once.

**Result:**

| Status | Result | Means |
|---|---|---|
| `applied` | `{"session_id": 12, "target_id": 34}` | Watchman has the session |
| `failed`, any reason but `outcome_unknown` | `{"session_id": 12, "code": "stale"}` | The session runs, the hand-over was refused (L) |
| `failed`, `outcome_unknown` | `{"session_id": 12}` | The tower restarted after the launch (Q) |
| `failed`, `outcome_unknown` | none | The tower restarted during the launch (R) |
| `failed`, any other reason | no `session_id` | Nothing was started |

One rule for the phone: **a `failed` answer with a `session_id` means the session was started.** The reason, message and `code` are the ones `watchman_hand_over` answers (`code` only on a conflict). A hand-over's `warning` is passed on with `applied`. The status is `failed` and not `applied` with a note inside, because an `applied` answer deletes the request on the phone, and the typed goal with it (D4).

**Capability:** the heartbeat carries `watchman_start: "on"` when the hub serves the kind. Without it the phone shows screen M and never sends the kind. An older phone never sends it either, so a newer hub changes nothing for it.

## 5. The draft before a session exists: `watchman_start_draft`

A new kind, because `watchman_goal_draft`'s entity is a session id and an older hub would read a target id as a session.

- **Entity:** the target id, or none. **Params:** `workbench_id`, `text` without a target (1–4000 characters), and `redraft` (optional, the owner's tap on a reached goal).
- **Grants:** the same as `watchman_start`. Without them the Watchman choice is off (M), so there is no form to draft for; a phone that may only start sessions spends no model call.
- **A target with a stored goal:** answers that goal, its criteria and revision. No model call.
- **A target whose goal is reached:** without the owner's tap, `{"reached": true, "revision": N}` and no model call. The tap sends `redraft: true`, which drafts from the target's text.
- **Otherwise:** today's `watchmangoal.Draft` with a `DraftSource` from the target, or from the typed text. The text goes into the same JSON data block, so it is data and not instructions. The model reads 2000 characters per field, and typed text fills both fields in turn, so all 4000 are read. If anything is still cut (a longer target text, or characters of several code points), the answer has `clipped: true` and the form says "Drafted from the first part of the text". Same light tier, timeout and ledger entry.
- **Result:** `{goal, criteria, revision, stored, reached, clipped}`. It writes nothing, so it may run again after a restart and is not in `NonIdempotentKinds`. It joins `sessionRequestKinds`, as `watchman_goal_draft` does. Its nudge list is empty.
- **On the phone:** the draft fills only fields the owner has not touched. An answer for an older text or a closed form is dropped.

## 6. Writers, races and who wins

| Data | Writers | Who wins |
|---|---|---|
| `running_actions` row (hub sidecar) | the running handler; the next hub's `StartRunning`, which settles rows of a stopped process | As today: a row whose work is live in this process is left to it. A late echo replaces only `held`, so the first final answer stays. |
| Session row (`terminal_sessions`) | Desktop and hub starts through `sessionstart`; **new caller:** `watchman_start` | Same code. A second start on a target while one is launching is refused (`ErrStartInProgress`). |
| Arming (`watchman_arming`) | the owner's verbs (CLI, Mac), the phone's hand-over and undo, a reached goal and Take back (remove only); **new caller:** `watchman_start` | One transaction in `HandOver`. A Take back after the launch wins: the count differs → `taken_back`. |
| Goal and criteria | Mac, CLI, phone `watchman_goal_set`/`_edit`, the goal chat, `HandOver` | The first commit. The second has an old revision → `stale`. |
| Two hand-overs on one target (this start and the Mac's) | `watchman_start`, `HandOver` from the Mac or CLI | The first commit. It moves the goal's revision, so the other is `stale`: here that is screen L, with the session kept. |
| Project merge and review choices | Project setup (Mac, phone), `HandOver` (only what is missing) | The stored choice. A different review choice sent → `reviews_changed`; merge is never overwritten. |
| Target of an unbound session | the agent (`set_session_target`), `HandOver` | The first commit. If the agent bound it first → `stale`, screen L. |
| Kept failed `watchman_start` (phone outbox) | the outbox (writes the answer), `SessionStarter` (removes it) | It is removed only by Dismiss, a confirmed hand-over or a new Start with Watchman (§3.2). An armed record and a Dismiss at the same time both remove it; the second finds nothing. |
| Phone start attempts | `SessionStarter` only | One start per target (or per workbench without a target), for both kinds together. |

## 7. Failures (per new path)

| Path | Failure | What happens | Test |
|---|---|---|---|
| Phone → hub | Tower away | Waits in the queue (K); older than 24 h → `expired`, nothing starts | `TestWatchmanStart_ExpiredStartsNothing`; phone `testWatchmanStartWaitsForTheTower` |
| Phone → hub | Older hub | The choice is off (M); if the kind is sent anyway → `unsupported_in_poc`, nothing starts | `TestHeartbeatCarriesTheWatchmanStartCapability`; phone `testWatchmanChoiceOffWithoutCapability` |
| Steps 1–3 | Any refusal | No session, no arming, no goal, no settings written | `TestWatchmanStart_RefusalsStartNothing` (one row per code) |
| Step 4 | Launch fails | The `session_start` failure; nothing armed | `TestWatchmanStart_LaunchFailureArmsNothing` |
| After step 5 | Hub process stops or restarts | `outcome_unknown` with the session's id from the kept row, never rerun. Screen Q; with the armed record, the finished J. | `TestWatchmanStart_RestartAfterHeldCarriesTheSession`; phone `testRestartOffersTheFilledHandOver`, `testRestartAfterTheHandOverShowsItDone` |
| After step 5 | The phone was closed and never read `held`; the hub restarted | The same: the id is in the final answer | `TestWatchmanStart_RestartAnswerNeedsNoHeld`; phone `testRestartWithoutHeldStillHasTheSession` |
| Launch over 30 s | Hub stops after the launch ended | The id was written into the row before step 6: as above | `TestWatchmanStart_LateLaunchKeepsTheSession` |
| Between the launch and step 5 | Hub process stops | `outcome_unknown` without an id: screen R | `TestWatchmanStart_RestartAtTheLaunchIsOutcomeUnknown`; phone `testRestartWithoutASessionShowsTheList`, `testShieldSheetIsFilledFromTheKeptRequest` |
| Step 5 | The `held` answer cannot be kept or sent | The start goes on; the phone sees only the final answer | `TestWatchmanStart_NoLateEchoStillHandsOver` |
| Step 6 | Goal, choices or target changed meanwhile | `failed` with the code and the session's id (L); the hand-over wrote nothing | `TestWatchmanStart_HandOverConflictKeepsTheSession` |
| Step 6 | Grant removed, or Take back, meanwhile | The same, `not_permitted` / `taken_back` | `TestWatchmanStart_GrantRemovedAfterLaunch`, `TestWatchmanStart_TakenBackAfterLaunch` |
| Step 6 | Session ended or closed meanwhile | The same, `finished` / `not_found`; the phone offers a new start, filled with the kept goal | `TestWatchmanStart_SessionGoneBeforeHandOver` |
| Step 6 | Database write fails | The same, `write_failed` | `TestWatchmanStart_HandOverWriteFails` |
| Step 4 | Longer than 30 s | `held` without an id, then one late echo | `TestWatchmanStart_LateOutcomeEchoes` (fake clock) |
| Phone | Try again (L) | Sends `watchman_hand_over` for the returned session, never a second start. After `stale`, `merge_unset`, `reviews_unset` or `reviews_changed` it opens the hand-over sheet filled with the typed goal. | phone `testTryAgainSendsOnlyTheHandOver`, `testStaleOpensTheFilledSheet` |
| Phone | App killed while waiting | The echo is applied at the next launch; J is rebuilt from the echo's params and result, L, Q and R from the kept request | phone `testWatchmanStartRebuiltAfterRelaunch` |
| Phone | App killed on screen L, Q or R, after the answer was applied | The failed request is on disk: the same screen, goal, criteria and choices are back | Kit `testFailedWatchmanStartKeepsParamsAcrossReopen` (the store is closed and opened again); phone `testFailedHandOverSurvivesRelaunch` (L, Q, R) |
| Phone | App killed after Try again was sent, before its answer | The kept request stays; the hand-over's own answer or the armed record then removes it | phone `testKeptGoalGoesOnlyAfterTheHandOver` |
| Phone | An ordinary start, or opening the session, while a goal is kept | The kept request stays | phone `testOrdinaryStartKeepsTheTypedGoal` |
| Phone | Handed over, but no armed record within 180 s | "Check it on the tower", as an ordinary start | phone `testWatchmanStartUnconfirmedAfterTheWait` |
| Draft | Model fails, times out, unusable reply, AI off | "Couldn't draft — write them yourself"; the fields stay editable | `TestWatchmanStartDraft_Failures`; phone `testDraftFailureKeepsTheForm` |
| Draft | Hub restarts, or the phone is closed | It may run again; nothing was written | `TestWatchmanStartDraft_ReplayRunsAgain` |

## 8. Kit and iPhone

**Kit:** the two `ActionKind` cases, their params and results, the `ActionEffectKinds` entries, the heartbeat's `watchmanStart`, a `held` echo's `result` stored on the pending row (dropped today; it feeds J's second step), and a `WatchmanGoalForm` initialiser from a setup record and a target (today it needs a session record).

**iPhone:**

- `SessionStarter` keeps Watchman starts in the same attempts as ordinary ones and filters on both kinds: match, start, retry, applied echo. Its clear of failed rows skips a Watchman start that has a `session_id` or is `outcome_unknown` (§3.2).
- The start form gets the runner choice, goal fields, project choices and progress J. It is built from the hand-over sheet's own field views, so the two forms do not drift.
- `NotDeliveredModel` words: "Start Watchman on …" and "Draft a goal for …".
- One view for the shield, one for the panel. Purple goes through `PhoneTone`; "Ready to check" also uses purple, so Watchman is always marked by the shield too, never by color alone.
- VoiceOver reads "Watchman" for the shield and the values of both bars.
- The demo seed has an armed session, a reached goal and a failed hand-over, for screenshots.

## 9. Behaviour inventory changes (approval asked in this review)

- **WATCHMAN-04, additive note:** the owner's iPhone also arms through `watchman_start`, with the start grants **and** `permissions`. It is the same `HandOver` and origin; no new kind of writer.
- **WATCHMAN-09, additive note:** `watchman_start` checks the merge and review choices before a session starts, and again in the hand-over's transaction.
- WATCHMAN-01, -02, -03, -08 and PROJ-16 hold unchanged. A phone without typing cannot send a brief here, because the kind needs typing.

No guard test is relaxed or renamed.

## 10. Guard tests that read the touched code

| Guard | Fails? | Fix |
|---|---|---|
| `handlers/watchman_test.go` `TestWatchmanActGrant` | Yes: it pins the 8 kinds of `watchmanKindGrants` | Add rows for both new kinds; the count becomes 10. The check stays as strict. |
| `handlers/nudge_fixture_test.go` `TestNudgeTableMatchesTheSharedFixture`; Kit `ActionLatencyTests` (same section) | Yes, until both tables and the fixture have the kinds | Add them |
| `actions/watchman_test.go` `TestWatchmanActions_Replay` | No (a fixed list) | Add `watchman_start: false`, `watchman_start_draft: true` |
| Kit `RelayPayloadTests` (all kinds) | Yes | Add the two cases |
| Kit `WorkbenchMirrorFixtureTests` (29 kinds from `askAnswer`) | No, if the cases go after that window | Put them beside the other Watchman kinds, outside it |
| `session_start_test.go` `TestEverySessionKindHasANudge` | No | Add a nudge check for `watchman_start` |
| `permission_test.go` `TestBothKindsAreClaimedBeforeTheirHandler` | No | none |
| `TestWATCHMAN09_NoHandOverBeforeTheOwnerChose`, `TestHandOver_WithoutReviews`, `TestHandOver_WithoutMergeChoice`, `TestHubWatchmanHandOver_*`, `TestHubWatchman_GrantReadAgainBeforeWrite` | No: `HandOver` keeps its checks | none; they also guard the shared reads |
| `TestWATCHMAN04_NothingActsOnUnarmedSession`, `cmd/mcp_test.go` `TestMCP_NoWatchmanSettingsWrite` | No, if the hand-over stays in `handlers/watchman.go`, which the second one allows | A new file needs no entry unless it names the settings writes; keep those in the allowed file |
| `TestProj16_*` (`session_start`, `session_input`) | No: that path is unchanged | none |
| `late_echo_test.go`, `running_test.go` | No: the column is nullable and other kinds leave it empty, so their answer after a restart stays without a result | New tests for the early `held` beside them |
| `internal/hub/state/columns_test.go`, `swift_file_test.go` | No: the first lists text columns and `session_id` is an INTEGER; the second already names `running_actions` as a hub-only table | none; an additive nullable column |
| `internal/hub/state/notifications_off_test.go` | No: it rolls back migration 22 and opens read-only, where nothing migrates | none |
| Kit `ActionOutboxOrderedTests` (held rows) | No: the result is stored beside what is kept today | Add `testHeldResultIsStored` |
| `heartbeat_capabilities_test.go` | No: a field is added | Add the new test beside them |
| Phone `StartSheetWiringTests`, `NotDeliveredModelTests`, `WatchmanModeTests`, `WorkbenchSessionsMergeCardsTests` | Maybe: they pin form rows, words, the ◈ mark and list sections | Update the expected look only where the mockup changes it; keep the behaviour checks |
| Phone `OrangeToneTests`; shots `WatchmanModeShots`, `WatchmanShots`, `ScreenshotTourTests+StartForm` | No (orange is not used); the shots are taken again | New shots |

## 11. Tasks (each promise above maps here)

| # | Task | Covers | Tests | Depends on |
|---|---|---|---|---|
| 1 | Go `watchmangoal`: `Preflight`, draft sources from a target and from text | §4 step 3, §5 | `TestPreflight_MatchesHandOver` (each refusal and the covered exception, both paths, nothing written), `TestPreflight_WatchmanWorking`, `TestPreflight_ReachedGoal`, `TestStartDraft_ReachedGoalWaitsForTheTap`, `TestDraftSource_LongTextFillsBothFields`, `TestDraftSource_TypedTextIsData`, `TestStartDraft_StoredGoalMakesNoCall` | none |
| 2 | Go hub: both kinds, the sidecar column, lists, nudges, fixture, capability | §4, §5, §6 | The Go tests of §7; `TestWatchmanStart_HandsOverTheNewSession` (with and without a target, with images); `TestWatchmanStart_OneStartPerTarget`; `TestWatchmanStart_HeldCarriesTheSession`; `TestWatchmanStart_FailedHandOverStillRefreshesSessions`; `TestWatchmanStart_NamesTheUntargetedSession`; Go guards of §10 | 1 |
| 3 | Kit | §8 Kit | Params and results round-trip, `testFailedWithASessionMeansItRuns` (each row of the Result table), `testFailedWatchmanStartKeepsParamsAcrossReopen`, `testHeldResultIsStored`, form from a setup record, Kit guards of §10 | 2 (fixture) |
| 4 | iPhone look: sign, list block, Watchman screen, journal lines, header button, goal reached | §3.1 | `testSessionIsInOneSectionOnly`, `testJournalAbsentAndEmptyDiffer`, `testHeaderShieldFollowsTheMenuItem`, `testReachedGoalLeavesTheBlock`; shots, dark and light | none |
| 5 | iPhone start: entry points, form, draft, choices, progress, failures, screens O–R | §3.2, §7 phone rows | The phone tests of §7; `testStartOffWithoutGoalAndCriterion`, `testOnlyMissingChoicesAreAsked`, `testWatchmanOffWhileItWorksOnTheTarget`, `testReachedGoalStartsEmpty`, `testProgressStepsFollowTheEchoes`, `testClippedDraftSaysSo`, `testDraftKeepsTypedFields`, `testOneStartPerTargetForBothKinds`; shots | 3, 4 |
| 6 | Docs: feature notes (`watchman.md`, `mobile-companion.md`, README summary), guide pages (`watchman-view.md`, `iphone-workbench.md`), inventory notes of §9 | §9 | `go test ./docs/guide` | 2–5 |

Tests use a fake session port, a fake clock and a temporary database; none waits on real time. The branch `feature/3675-phone-watchman` is the umbrella: tasks merge into it locally, and one PR goes into main after the full gate.
