# Watchman — stalled sessions and restarts

An agent in a handed session can end its turn with no `ask_owner` and no `finish_session` and sit there. The stall watch pings it, restarts it once, then parks it for the owner. This note also covers long tool calls, the word "stalled", and the chains of restarts. Overview: [watchman.md](watchman.md). Specs: `docs/superpowers/specs/2026-11-21-watchman-tuning-design.md` §4b, `docs/superpowers/specs/2026-12-29-watchman-manager-design.md` §5.4.

The twin worker's goroutine runs `Twin.CheckStalls` every 60 s (`watchmanStallTick`, apart from the twin's passes) over the armed live sessions (`TwinDeps.Live`, the same session port the twin's Answerer delivers through; nil = off).

## When a session is stopped

`sessionstate.Resolve` for the live run says `stopped`. Its live sub-sessions are counted from the session host (`CountLiveChildren`), because a parent resting on running children is `sub_sessions_working` and is never pinged (PROJ-11). Stopped means all of:

- no sub-agents (`agent_background` is 0 and was not lowered to 0 in the last 120 s), no background shells reported in the last 2 h (`BackgroundShellCap`);
- no open ask, finish, spec-review loop or permission prompt;
- no Watchman item of the session queued or deciding that it waits on (`db.WatchmanSessionItemsPending`): the finish gate's code review, or an item not bound to an ask. An ask-bound item counts only while its ask is open, and a stale item whose ask the owner answered does not. A released handover counts also after the twin answered its ask as a question: the agent waits on Watchman, so no ping and no park, and the count is kept.

**The stop's time** is `sessionstate.StoppedSince`: the trusted hook's stamp, or the end of the background when later, or the first tick that saw no live sub-session after one (in memory). A host or state read that fails sends nothing this tick; a host failure is logged once per streak.

### A held handover

- A handover held for the finish (`WatchmanHandoverHeld`) never counts as waiting, whatever its ask's state. The finish review it waits for counts by itself while queued or deciding. Once that review is done (approved, changes, parked), a stopped session is pinged, and the ping asks for `finish_session`.
- Its open ask is not the owner's wait either: the agent filed it and waits on the finish review. `checkStall` takes the open asks of held handover items out of `OpenAsks`/`OpenQuestions` before `Resolve`.
- `db.WatchmanHeldHandoverOpenAsks` reads both counts in one statement and subtracts only from a row whose own counts match. The same adjustment goes to `Answerer.SubmitLineNow` (`adjust`), so the re-reads right before the paste and the Return agree with the tick.
- Nothing on that path merges: the merge step needs the twin's own Approve of the newest round. The owner still sees the card; only the stall watch changes. A failed held read is logged once per streak, and the session is not pinged.

## Each tick, in order (`checkStall`)

1. **Progress**, whatever the state, resets the ping count, the park and the last ping, written at once. It is a new ask of the session (`asks_seen`, every status), the worktree's HEAD moved since the last ping (`TwinDeps.Head`; a parked row's read at most every `StallAfter`), or the owner's **Mark done** on a parked row. A finish takes the session out of the watch.
2. **The state**: only a live run stopped for `StallAfter` (3 min) goes on.
3. **The decision**: a parked row waits. After a stop later than the last ping, 3 counted pings (`StallMaxPings`) lead to the restart or the park; otherwise the ping (`watchmanact.StallPing`) is offered, and the arming is read again first (WATCHMAN-04).

HEAD is the only measure of progress besides a new ask or a finish, because each ping causes a turn and turns prove nothing. An agent that works for 3 pings without committing, asking or finishing is parked.

## The offer

- The ping goes through `Answerer.SubmitLineNow` with the PROJ-12 gates. The host holds the line rather than paste it beside the owner's draft (`HoldIfPromptText`). The ping also carries Watchman's answers to stopped commands whose own line was lost (`lostGuardAnswers`). It never enters the held queue, and Watchman never submits or clears the prompt.
- The state is read again right before the paste and in the after-pause check. An agent that went on, asked or stopped anew gets nothing typed, or, after the paste, no Return. The same holds when that re-check cannot read the state. Such a line stays in the prompt and counts as typed (`DeliveryTyped`).
- **What counts**: a submitted ping, and one left typed (`last_delivery` records which). A held offer (a draft, a typed ping still in the prompt), a permission prompt or no session sends and counts nothing. A delivered ping ends the tick and counts once its row is written.
- **Stuck park**: only when the last counted ping was typed and not submitted. When no later ping gets through while the session stays stopped for `StallStuckAfter` (9 min) after the later of that ping and the current stop, it parks with `StallStuckReason` (`The agent stopped and Watchman could not get a ping through for 9 minutes`). With no counted ping, held offers just retry each tick.
- A HEAD that could not be read never overwrites the stored one. One that step 1 could not read is read again before the offer, and a new commit there resets the count.

## Parked

- One item of kind `stall` (ref `('session', S)`, `done`/`parked`, `unsure` 1) is journalled under **WAITING FOR YOU** with `StallReason` (`The agent stopped and did not go on after 3 pings`) or `StallStuckReason`. Every park is one transaction that re-checks the arming (`db.ParkWatchmanStall`, WATCHMAN-04).
- No ping goes until progress or the owner's **Mark done** (`owner_done_at`). Then the count starts over, and a later stall replaces the marked-done item: one item per session, unique by ref and kind. A re-park while the item is open keeps it and takes the new reason.
- It is never learned (WATCHMAN-03) and never waits for learning.

## Restart once (`stall_restart.go`)

At `StallMaxPings` the stall is first tried as a restart. It stops only the observed launch, and starts a replacement in the same worktree, folder and agent.

- **Not tried** when the session was itself made by a restart (`restarted_from`, or a `restart` row in `watchman_starts`), has no target, or `canStart` refuses (target disarmed, cap, retries). Those park with `StallReason`, and nothing is stopped.
- **Order**: the row is marked `last_delivery = 'restarting'` (the owed replacement), `StopSession` stops the run (the worktree stays), and `startForTarget` (cause `restart`, `Replacing`) starts the replacement. Its row is seeded with `restarted_from`.
- **Brief**: target, branch, worktree, the last 20 feed lines (`TwinDeps.Feed`), the handover asks it inherits, then `RestartLine`.
- **A failed stop or start** parks at once (`… (stopping it failed: <err>)`, `The agent stalled and the restart failed: <err>`).
- **A daemon that died** between the stop and the start finds the marker on the exited run and settles it by the restart claim made for that session (`watchman_starts.replaces_session_id`; the start writes the session and its outcome in one statement). A failed claim parks; a made one completes; a claim with no outcome parks as unconfirmed, even with a live run, which may be the owner's relaunch; no claim starts the replacement. A live session on the target is never adopted.
- **The chain** of restarts is looked at before the stop, before the start and right before the agent (`chainRestartBusy`, `stillOwed`): a restart under way there makes it wait, a member that runs parks the stall.
- **A take-back** or another restart's hand-over since the claim ends the start before its agent: the claim and the unused session's row go together (`DropWatchmanStartSession`), no try counted.
- **Completion** (`CompleteWatchmanRestart`, one transaction) marks the claim made by the replacement, ends the old session and hands over the worktree: `worktree_branch`/`worktree_base` when the replacement starts in the old session's folder, and the old session's ledger rows of exactly the git work tree that holds its folder (`gitdir.FindWorkTree`; an enclosing checkout keeps its provenance).

### A restart carries a held handover

- `moveHeldHandoversTx` runs inside the completion, before the old session's finish settles its handovers. The old session's handover ask and its held `watchman_items` row move to the replacement while the ask still waits (`watchmanAskWaitsSQL`: open, or answered or delivered with a done `answered` twin item). The item stays held, so the replacement's `finish_session` can name the ask and the twin decides it.
- The replacement learns the ask from its brief: `WatchmanCarriedHandoverAsks`, the select the move runs, is read before the start and named in a line before `RestartLine`. With several asks the line adds that the others stay open for the owner. A failed read defers the start to the next tick, so a replacement is never started without the line.
- Only the session that holds the item releases it: `SettleWatchmanHandoversTx` matches `session_id`, so an old session's finish that commits after the move releases nothing.
- An owner's answer to a moved ask goes to the session the row names at the write (`askanswer.Answerer.Answer` and the Desktop's `OwnerAsksViewModel.answer` re-read it in the answer's write).
- A replacement already finished, or being deleted, takes nothing.

## A long tool call is work, not a stall (`long_call.go`)

The watch never parks a session whose one call runs. At `watchmangoal.LongCallAfter` (2 h) the pass inside `CheckStalls` files one pending `restart_session` card in the goal's chat ("#421: tests run 2 h 10 min. Restart?").

- **One card per call**: the card, `long_call_started_at`, `long_call_id` and the call's row in `watchman_long_calls` (00283) are written in one transaction.
- **Source**: the call and its start come from `TwinDeps.Activity` (the agent's log). While the log or the host cannot be read, no card is filed or closed.
- **No card** while a permission prompt is up, for a session taken back, or for a goal without a chat (the next pass asks again).
- **Closed** by the pass once the call ended, the session is gone or it was taken back ("the call ended at 14:05, nothing to restart"). A closed card waits on nobody. A yes that came first stands.
- **The yes** compares the call again before it stops anything: by its id, among all open calls (parallel calls of one reply share their start), and once more right before the stop. A yes whose check cannot be read stops nothing and deletes the call's row, so the next pass asks again.
- **Whose restart it is**: while the session is Watchman's, the yes hands the new session over as a check-in's restart does (arming, held handover asks). After a take-back, also one that comes while the new session is placed, it is the owner's plain restart, and the brief names the inherited asks only when the hand-over was made (`StartPlace.BriefTail`).
- **The claim**: once the session stopped, the yes takes the start claim that a check-in's and a stall's restart take (`ClaimWatchmanOwnerRestart`), so the first claim has the restart and the other starts nothing. It is made before the hand-over, no cap refuses it, and it counts in the day cap. It drops its own claim when it handed nothing over.
- It does not wait for a claim of sessions Watchman no longer acts for, unless the claim restarts one session by name (at most `WatchmanStartInFlight`, 10 min). It looks at the host before the hand-over and right before the launch (`StartPlace.BeforeLaunch`). A yes whose process dies half-way holds Watchman's restarts of that session for the same 10 min.
- A model cannot set the two `long_call_*` arguments: `dropLongCallArg` removes them. The phone's chat feed does not show the card, as no turn of the chat made it.

## Who says "stalled"

- Only a parked `watchman_stalls` row of a session that does not work now: `stalled` in the progress, the digest and the chat's data. The row outlives the stall, so an open call or a running turn wins over it.
- `now_since` is the start of the open call, `long_call` that its card was filed; the prompt gets `now_for_min`.
- **A call counts only in the live run that began it** (`ActivityFunc.OfRuns` over the session host's runs): the log of an agent that died keeps its call open. A session without a live run is not read at all.
- **A host that does not answer** leaves the "now" but no open call for the progress and the chat, and gives a check-in no digest, so its turn runs.
- The check-in digest holds `stalled` alone, the same bit the turn's data has. A call that ends in a parked session wakes the model; neither the minutes nor the card does.
- **A check-in's `restart_session`** is refused while a call is open or the turn runs, parked earlier or not ("#421 is working (tests, 12 min), not stalled"). It is asked in its scope and again right before the stop; an unreadable log leaves it to the session's own state. The owner's own turn is not limited.
- A turn with no open call counts as running for `StallAfter` (3 min) after its last sign in the log (its start or the end of its last call), also when the session's state still says waiting.

## Chains of restarts

- No session of a chain of Watchman's restarts is woken by a message while another of the chain runs or is starting (`replacedRule`, `internal/agentbus/wake.go`).
- A check-in restarts no session while another of its chain runs or is starting, or the stall watch owes a restart there (`chainBusy`; asked before the stop and again right before the launch).
- The hand-over of a restart, a check-in's or the owner's, ends the restart the stall watch owed for the old session.

## The Stop guard in a handed session

In a session handed to Watchman (armed directly or under an armed target) the Stop ask guard (`workbench ask-guard --stop`, Claude Code and Codex) reads the owner as away whatever `owner_presence` says. A short question left as text is sent back (`R-away`), so the twin sees it as an ask.

The ask tool's `PreToolUse` denial uses the away reason too. The arming is read from the database, the sidecar only when that read fails; an unreadable arming keeps the presence rule. The contract is PROJ-13 in [the workbench inventory](../inventory/workbench.md). Guards: `TestProj13_ChatPassesOnlyWhenPresentAndRecorded`, `TestAskGuard_ArmingUnreadableKeepsPresence`.

## Data and writers

- `watchman_stalls` (one row per session: `stopped_at`, `pings`, `last_ping_at`, `head`, `asks_seen`, `parked_at`, `last_delivery`) is written only by the twin and pruned with the arming (`PruneWatchmanStalls` in `phaseWatchmanUpkeep`). It survives a daemon restart.
- `ArmWatchmanSet` deletes the rows of the sessions it newly arms, so a Take back and a re-arm before the prune start afresh.
- `watchman_long_calls` holds one row per session.
- The twin's in-memory memo (host-failure streak, sub-session timing, a parked row's last HEAD read) drops sessions no longer armed each tick.

## Limits

**Pings and parks**

- A session kind whose hooks report no background counts may be pinged while a job runs; 3 pings bound it. Codex reports sub-agents only through its `SubagentStart`/`SubagentStop` hooks, and a background shell it does not report reads as nothing running.
- A typed ping whose row write failed is not counted, so later offers stay held behind it with no stuck park.
- A counted typed ping still in the prompt when progress resets the row also holds later offers with no stuck park, until the line is cleared.
- A `stall` card stays under WAITING FOR YOU after the agent makes progress; **Mark done** clears it.

**Restarts**

- A stalled OpenCode session under a session host of an older build (no `plugin_watch`): the restart stops it, then its replacement is refused (`host_outdated`) and the stall parks with that reason. Restart Watchtower's terminal host, then start the session.
- A Take back after the last read and before the launch is not seen: the replacement's agent still starts, and `completeRestart` then ends the session the owner took back.
- A held item in state `deciding` is not moved to the replacement (a live worker holds its lease).
- A crash between the stop and the launch of a long-call card's yes leaves the session stopped with no owed marker. The same holds for a crash between another restart's hand-over and its launch.
- Of two overlapping calls both over 2 h the older one can get a second card, and after a rejected card a sibling call with the same start is not asked about.
- Idle parked sessions are read before working ones, so past the cap on activity reads a newer working session can show no "now".

**Chains**

- The wake reads the running sessions from the host first and the start claims from the database after it, under another lock than the start's. A replacement that launches between the two reads is in neither, so the replaced session may be woken beside it.
- In the workbench's own folder, or a linked folder itself, a newer unfinished session of the same target that runs holds a check-in's restart, also when the owner started it for other work: an owner's restart leaves no claim, so the two look the same.
- The wake is held also when the replacement started in another worktree than the session it replaced.
- The look right before the launch comes after the hand-over. When it refuses, the old session has already lost its arming and its work to a new session that never started; the check-in's line says why, and the owner hands the old one over again. It refuses when another session of the chain runs, when that could not be read, or when the new session was taken back.
- A session of the chain opened after that last look and before the launch is not seen: two sessions of one chain then run.
- After a daemon restart the stall watch no longer knows that a restart claim with no outcome is a check-in's: it parks the stall at once as an unconfirmed start.

## Code and tests

`internal/watchmanact/stall.go`, `stall_restart.go`, `long_call.go`; `internal/db/watchman_stalls.go`; `internal/agentbus/wake.go`. Tests sit beside them (`stall_test.go`, `stall_restart_test.go`, `long_call_test.go`).
