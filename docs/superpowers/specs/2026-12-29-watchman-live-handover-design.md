# Watchman: a handed-over session shows its work, and Watchman writes what happens

**Board:** #3907. **Size:** a small project (Go only, plus one guide page). **Amends no WATCHMAN contract**; additive lines for the inventory changelog are in "Contracts and guard tests".

## Why

The owner handed two sessions to Watchman and then could not tell what was going on:

1. The goal's chat stayed empty.
2. The side panel said "No tasks under the goal yet", "Nothing in work" and "Decisions · 0".
3. Nothing showed whether the agent was working.

Both agents were working, and Watchman had already answered an ask and approved a mockup. The cause, read from the database of that run:

- **Two targets per session.** The hand-over made a target from the goal and bound the session to it. The agent made a target of its own at the top level and worked there. The panel, the chat and the judge read only the goal's target and what is under it. In one of three sessions the agent then bound itself to its own target, so the goal was left with no session at all.
- **No decision line.** A decision is written into the chat of the goal that covers the item's target (`InsertDecisionLine`, `db.WatchmanGoalFor`). The agent's target had no goal above it, so nothing was written.
- **The first report comes after `checkin_every`** (2 h by default). Nothing is written at the hand-over.
- **"Now" is the open tool call only** (`sessionCurrentAction` returns `Live.Current`). An agent spends most of a turn in the model, so the line is empty most of the time.

## Goals

1. A handed-over session has one tree: the goal's target, and the agent's targets under it.
2. The chat has a line at the hand-over, and a report a few minutes later.
3. Watchman writes a report when something happened, not only on the timer.
4. A working agent always has a "now" line.

**Not in scope:** new chat controls, a new setting, decision lines for guard items (the chat never shows a command; rule kept), the phone's screens (they read the same data).

**Would make this a failure:** a target moved under a goal that the session never worked on; a report storm (more than one report per 10 min for one goal); a hand-over that fails because of the new steps.

## Decisions

| # | Decision | Source |
|---|---|---|
| D1 | Fix the four findings of the diagnosis (one tree, the brief, a first chat line, the "now" line) | conversation ("давай") |
| D2 | Watchman writes to the owner what happens, without being asked | conversation ("мне бы хотелось интерактива. Чтоб он мне писал что происходит") |
| D3 | The agent's targets go **under** the goal's target; the goal is not moved onto the agent's target | this spec (the panel then has a task row at once) |
| D4 | Reports on events reuse the check-in turn; no second writer of prose, no new setting; at most one report per 10 min per goal | this spec |
| D5 | Guard items stay out of the chat as lines; a report counts them | this spec (existing rule of `decisionLine`) |

## Part 1 — one tree

### 1.1 The hand-over adopts the session's own targets

`handOverTarget` (`internal/watchmangoal/handover.go`) makes a target for a session that has none. In the same transaction it now moves under that new target every target that is all of:

- linked to this session with a status write (`terminal_session_targets.status_at IS NOT NULL`),
- at the top level (`parent_id IS NULL`), in this workbench,
- open (`todo`, `in_progress`, `in_review`, `blocked`),
- without a goal of its own and without a goal anywhere under it.

The move uses the same path as the board's `parent_id` change (progress roll-up included). A session that already has a target keeps today's behaviour: the goal goes on that target, nothing is moved.

- **Failure:** the move is part of the hand-over's transaction. Any error rolls the whole hand-over back ("A failure writes nothing" stays true). A restart in the middle leaves nothing.
- **Writers of `targets.parent_id`:** the owner (Mac board, phone, CLI), the agent's `update_target`, the workbench merge, and now the hand-over. Each is one write transaction (`BEGIN IMMEDIATE`); the last one wins, as today. The hand-over reads the candidates inside its own transaction, so a target the owner moved a moment before is no longer at the top level and is left alone.
- **Tests** (`internal/watchmangoal/handover_test.go`): adopts one and several; skips a comment-only link, a closed target, a nested target, a target with a goal, a target with a goal below it, a target of another workbench; a bound session moves nothing; a failing move writes no goal, no arming and no target.

### 1.2 A new target of a handed-over session goes under the goal

`create_targets` (`internal/tools/workbench_targets.go`): when the calling session is armed and the target it is bound to is covered by a goal (`db.WatchmanGoalFor` ≠ 0), an item with neither `parent_id` nor `parent_key` gets `parent_id` = the session's bound target. The result carries one line per call: `nested under goal #G; a target that is not part of this goal: update_target with parent_id 0`. An explicit `parent_id` or `parent_key` is never changed. The tool's schema does not change.

The check and the insert run in the one existing transaction, so a Take back between them is seen: not armed, no nesting.

- **Failure:** a failed read of the arming or the goal fails the call with nothing written (the agent retries); it never falls back to the top level silently.
- **Writers:** as 1.1.
- **Tests** (`internal/tools/workbench_targets_test.go`): armed with a goal nests; explicit `parent_id` and `parent_key` win; not armed, armed without a goal, and a session with no target do not nest; a batch with a parent and its `parent_key` child nests only the parent; the result line is present only when something was nested.

### 1.3 A handed-over session cannot leave its goal

`set_session_target` (`internal/tools/workbench_session_target.go`): when the calling session is armed and bound under a goal G, a new target that G does not cover (and `target_id: 0`) is refused: `this session is handed to Watchman with goal #G: move the target under #G (update_target parent_id) or keep the binding`. A target under G is allowed as today. The owner's own rebinding (Mac, CLI) is not changed.

- **Failure:** the check is in the tool's `Scope` and again in `Execute`'s transaction; a Take back in between lets the call through, which is right (not armed).
- **Tests** (`internal/tools/workbench_session_target_test.go`): refused outside G and for 0; allowed under G; allowed when not armed and when armed without a goal.

### 1.4 The brief names the goal

`briefWatchmanLine` (`cmd/workbench_brief.go`): for an armed session whose target is covered by a goal G the line becomes
`The owner handed this session to Watchman with goal #G; asks are answered by his twin; do not wait, keep working. Create this goal's tasks under #G.`
Without a goal the line stays as it is. A session armed after its brief was printed learns the same from 1.2's result line; 1.2 and 1.3 hold either way.

- **Failure:** a failed goal read prints today's line and logs (the brief never fails).
- **Tests** (`cmd/workbench_brief_launch_test.go`): with a goal, without a goal, a failed read.

## Part 2 — Watchman writes what happens

### 2.1 A line at the hand-over

`HandOver` inserts one note into the goal's chat in its transaction, through the existing note writer (moved to a shared place both `watchmanact` and `watchmangoal` can call; `watchmangoal` must not import `watchmanact`):

`**Handed over** · <session title> · N criteria · first report in about 5 min` (the last part is left out when `checkin_every` is `off` or background AI is not allowed).

`client_key` = `watchman:handover:<armed_at, ns>`; `INSERT … ON CONFLICT DO NOTHING`, so an Undo of a Take back or a repeated call adds nothing. Exceptions that write no line: Undo of a Take back, a session under a target Watchman already has (no new hand-over).

The Mac and the phone already leave `watchman:` rows out of the model's history (`NotWatchmanNoteSQL`). The Mac's `WatchmanFeed.messages` and the phone's `tune_feed.go` are checked for an unknown `watchman:` key: it must be drawn as a system row like a decision line, without OK / Correct buttons. If either drops or mis-draws it, the fix is part of this task.

- **Failure:** the note is part of the hand-over's transaction; it never takes the chat's turn lock (as a decision line).
- **Writers of the goal's chat:** the table in `docs/features/watchman.md` ("Writers of the goal chat") gains this row; plain insert, interleaves.
- **Tests:** `internal/watchmangoal/handover_test.go` (one line; none on Undo; none twice; text without the report part when off); `internal/db/chat_inserts_scan_test.go` allow-list gains the new call site; `WatchmanFeedTests` and the phone feed test for the new key.

### 2.2 The first report comes 5 minutes after the hand-over

`scheduleWatchmanCheckin` (`internal/db/watchman_checkin.go`): on a new hand-over (`checkin_armed_at` differs from the arming key) the first due time is `now + min(5 min, interval)` in place of `now + interval`. Later due times count from completion, as today.

- **Tests** (`internal/db/watchman_checkin_test.go`): first due at 5 min for 2 h; at the interval when it is shorter (not reachable with today's values, guarded anyway); `off` schedules nothing.

### 2.3 A report when something happened

In the same scheduling pass (every 60 s, already under the claim's transaction), for an armed, not reached goal with an interval other than `off`, no slot in flight and no failure back-off: when **something happened since `checkin_at`** and the last report ended at least 10 min ago, the due time is moved to now (never later than it was).

"Something happened" is one query over rows that already exist, at or after `checkin_at` (or the hand-over when there was no report):

- a status change of a target under the goal (`target_status_history`), a new target under it included;
- a finished `watchman_items` row of a session under the goal, any kind (guards included: a report then says "allowed 2 reads, sent back 1 command", D5);
- an owner ask filed or answered for a target under the goal;
- a session under the goal that stopped or finished.

No trigger is added and nothing new is written by the events themselves: the due time is derived, so a restart loses nothing and two daemons agree (the claim is already one compare-and-set).

The report itself is today's check-in turn, unchanged: same prompt, same digest, same tools, same push. The timer stays as the ceiling: with no event the report still comes every `checkin_every`.

- **Limits:** one report per 10 min per goal at most; none when nothing happened and the timer is not due; `off` and a missing background-AI consent stop both, as today.
- **Failure:** the daemon dies mid-pass: nothing is written, the next pass derives the same. A busy chat defers 5 min as today; the 10-min floor counts from the last finished report, so a deferral is not a report.
- **Writers of `checkin_due_at`:** the list in `docs/features/watchman.md` ("`checkin_*` columns") gains "event pull, in the scheduling pass"; it writes under the same `WHERE … checkin_slot IS NULL` compare as the answered-ask pull and loses to a claim in flight.
- **Tests** (`internal/db/watchman_checkin_test.go`, a test clock, no real time): each of the four event kinds pulls the due time; an event before `checkin_at` does not; the 10-min floor holds; a slot in flight, a back-off and `off` are left alone; an event on a target outside the goal or of another goal's subtree does not pull.

## Part 3 — the "now" line

`sessionActivity` (`cmd/watchman_progress.go`), used by `watchman progress` and the chat's compose: when the turn is active and no call is open it returns the turn's latest completed action as `last: <summary>` (`Live.Latest`), and `thinking` when the turn has none yet. An ended turn still gives nothing. `Detail` is set only for an open call, so `Compose`'s rule ("`now` never carries a shell command") is unchanged: for a `last:` line it uses the tool's name.

- **Failure:** as today — a hint, never an error; an unreadable transcript gives nothing.
- **Tests** (`cmd/watchman_progress_test.go`): open call; active turn with a completed call; active turn with none; ended turn; `cmd/ai_query_compose_watchman_test.go`: a `last:` activity never puts a command into the data block.

## Contracts and guard tests

Guard tests that read the touched files and functions, and what happens to each:

| Test | Result |
|---|---|
| `TestWATCHMAN04_NothingActsOnUnarmedSession`, `TestWATCHMAN04_GoalReachedHandsBack` | pass unchanged: every new step runs only for an armed session; a case is **added** for 2.3 (no pull for a goal that is not armed) |
| `TestWATCHMAN07_*` (verdicts only by the judge) | pass unchanged: nothing here writes a verdict |
| `TestWATCHMAN08_GoalReachedDisarmsOnly` | passes unchanged |
| `TestChatMessageInserts_AllLink` (`internal/db/chat_inserts_scan_test.go`) | **fails** until the moved note writer's new path is in its allow-list; the entry is renamed, the assertion is not relaxed |
| `internal/db/live01_test.go` (LIVE-01 list) | passes unchanged if 2.3's query is in `watchman_checkin.go` beside the existing ones; a new query file would need a row — not planned |
| `internal/watchmanact/decision_line_test.go`, `chat_note_tree_test.go` | pass; they follow the note writer's move (import only) |
| `internal/db/watchman_checkin_test.go`, `internal/daemon/watchman_checkin_test.go`, `cmd/watchman_checkin_test.go` | the tests that assert "first due = now + interval" are **updated** to 5 min (2.2); the rest pass |
| `cmd/workbench_brief_launch_test.go` | the armed-with-goal case is **updated** to the new line (1.4) |
| `TestMCP_NoWatchmanSettingsWrite` | passes: no tool writes a Watchman setting |

Inventory changelog (`docs/inventory/watchman.md`), additive, no guard relaxed or renamed: **WATCHMAN-04** gains the event pull as something that never runs for a goal that is not armed.

Docs in the same change: `docs/features/watchman.md` (hand-over, check-in, writers tables, "now"), `docs/features/README.md` summary if a summarised contract moves, `docs/guide/features/watchman.md` (what the owner sees after a hand-over).

## Tasks

| Task | Covers | Weight | Depends on |
|---|---|---|---|
| 1 | 1.1 adoption at the hand-over | hard | none |
| 2 | 1.2 nesting in `create_targets`, 1.3 the refusal in `set_session_target` | hard | none |
| 3 | 1.4 the brief line | mechanical | none |
| 4 | 2.1 the hand-over line (note writer moved, feeds checked) | hard | none |
| 5 | 2.2 first report at 5 min, 2.3 the event pull | hard | none |
| 6 | Part 3 the "now" line | mechanical | none |
| 7 | Docs, guide, inventory changelog | mechanical | 1–6 |

## v1 limits

- A top-level target the agent made **before** the hand-over and never wrote a status to is not adopted.
- A session that was bound to a target before the hand-over keeps the goal on that target; its tasks appear when the agent makes sub-targets.
- Decisions made before this change are not written into the chat afterwards.
- The event pull does not look at commits or pushes: a long coding stretch with no board change is reported on the timer only.
