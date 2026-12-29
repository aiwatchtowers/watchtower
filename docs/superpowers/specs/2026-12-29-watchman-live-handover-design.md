# Watchman: a handed-over session shows its work, and Watchman writes what happens

**Board:** #3907. **Size:** a small project (Go, two Swift tests, one guide page). **Amends no WATCHMAN contract**; additive lines for the inventory changelog are in "Contracts and guard tests".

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
3. Watchman writes a line into the chat when something happens: a decision on a command, a task that changed its status.
4. A working agent always has a "now" line.

**Not in scope:** new chat controls, a new setting, the text of a command in the chat, a change to the check-in's timer, prompt or push.

**Would make this a failure:** a target moved under a goal that the session never worked on, or that another session works on; a command's text in the chat; more AI turns or phone pushes than today; a hand-over that fails because of a new step that is not part of its transaction.

## Decisions

| # | Decision | Source |
|---|---|---|
| D1 | Fix the four findings of the diagnosis: one tree, the brief names the goal, a first chat line, decisions on commands visible in the chat, the "now" line | conversation (the diagnosis' list, answered "давай"); intent of #3907 |
| D2 | Watchman writes to the owner what happens, without being asked | conversation ("мне бы хотелось интерактива. Чтоб он мне писал что происходит") |
| D3 | For a session with no target, the hand-over still makes the goal's target and the agent's targets go **under** it. The diagnosis proposed to put the goal on the agent's target; that leaves the panel with "No tasks" (tasks are the targets under the goal) and loses the owner's goal text as the title | this spec — the owner sees it here |
| D4 | "What happens" is plain lines written by Go from rows that exist (no model turn, no push); the AI report keeps its timer, and only its first run moves to 5 min after the hand-over | this spec — the owner sees it here |
| D5 | A line about a command names the verdict, the tool and the rule, never the command | this spec (keeps the rule "the chat never shows a command") |
| D6 | A handed-over session may still bind itself to a target outside its goal; the tool's result warns. No refusal | this spec — the owner sees it here |
| D7 | After Take back or a reached goal the adopted targets stay where they are | this spec — the owner sees it here |

## Part 1 — one tree

### 1.1 The hand-over adopts the session's own targets

`handOverTarget` (`internal/watchmangoal/handover.go`) makes a target for a session that has none. In the same transaction it now moves under that new target every target that is all of:

- linked to this session with a status write (`terminal_session_targets.status_at IS NOT NULL`); `create_targets` from a session writes that link at creation (added by this task if it does not), so a target made seconds before the hand-over counts;
- **not** linked with a status write to any other session, and no other session is bound to it;
- at the top level (`parent_id IS NULL`), in this workbench;
- open (`todo`, `in_progress`, `in_review`, `blocked`);
- without a goal of its own and without a goal anywhere under it.

The move uses the same path as the board's `parent_id` change (progress roll-up included). A session that already has a target keeps today's behaviour: the goal goes on that target, nothing is moved; 1.5 then tells the agent to make its tasks under it.

**After Take back or a reached goal (D7)** the adopted targets stay under the goal's target. Nothing remembers where they were, and the owner may have rearranged the tree since; moving them back would be a second surprise. The guide says so, and the owner moves a target with the board as always.

- **Failure:** the move is part of the hand-over's transaction. Any error rolls the whole hand-over back ("A failure writes nothing" stays true). A restart in the middle leaves nothing.
- **Writers of `targets.parent_id`:** the owner (Mac board, phone, CLI), the agent's `update_target`, the workbench merge, and now the hand-over. Each is one write transaction (`BEGIN IMMEDIATE`); the last one wins, as today. The hand-over reads the candidates inside its own transaction, so a target the owner moved a moment before is no longer at the top level and is left alone.
- **Tests** (`internal/watchmangoal/handover_test.go`): adopts one and several; adopts a target created by the session with no later status write; skips a comment-only link, a closed target, a nested target, a target with a goal, a target with a goal below it, a target of another workbench, **a target another session wrote a status to, a target another session is bound to**; a bound session moves nothing; a failing move writes no goal, no arming and no target; Take back leaves the adopted targets in place.

### 1.2 A new target of a handed-over session goes under the goal

`create_targets` (`internal/tools/workbench_targets.go`): when the calling session is armed and the target it is bound to is covered by a goal (`db.WatchmanGoalFor` ≠ 0), an item with neither `parent_id` nor `parent_key` gets `parent_id` = the session's bound target. The result carries one line per call: `nested under goal #G; a target that is not part of this goal: update_target with parent_id 0`. An explicit `parent_id` or `parent_key` is never changed. The tool's schema does not change.

The check and the insert run in the one existing transaction, so a Take back between them is seen: not armed, no nesting.

- **Failure:** a failed read of the arming or the goal fails the call with nothing written (the agent retries); it never falls back to the top level silently.
- **Writers:** as 1.1.
- **Tests** (`internal/tools/workbench_targets_test.go`): armed with a goal nests; explicit `parent_id` and `parent_key` win; not armed, armed without a goal, and a session with no target do not nest; a batch with a parent and its `parent_key` child nests only the parent; the result line is present only when something was nested; a failed arming read writes nothing.

### 1.3 A session that binds itself outside its goal is told

`set_session_target` (`internal/tools/workbench_session_target.go`) is not refused (D6: an agent may have real work outside the goal). When the calling session is armed, was bound under a goal G, and the new target is not covered by G, the result carries: `this session is handed to Watchman with goal #G; target #T is outside it, so Watchman's view will not show this work — move #T under #G (update_target parent_id) if it belongs to the goal`. After 1.1 and 1.2 the usual case (the agent binds itself to the target it made) stays inside the goal.

- **Failure:** the warning is a read after the write; a failed read gives the plain result and is logged.
- **Tests** (`internal/tools/workbench_session_target_test.go`): warned outside G and for 0; no warning under G, when not armed, when armed without a goal.

### 1.4 The brief names the goal

`briefWatchmanLine` (`cmd/workbench_brief.go`): for an armed session whose target is covered by a goal G the line becomes
`The owner handed this session to Watchman with goal #G; asks are answered by his twin; do not wait, keep working. Create this goal's tasks under #G.`
Without a goal the line stays as it is.

- **Failure:** a failed goal read prints today's line and logs (the brief never fails).
- **Tests** (`cmd/workbench_brief_launch_test.go`): with a goal, without a goal, a failed read.

### 1.5 A running session is told at the hand-over

The brief is printed at a session's start, so a session handed over while it runs never reads 1.4, and a session that was bound before the hand-over has no tasks under its goal ("No tasks" in the panel). After the hand-over's transaction commits, `HandOver` queues one message to the session (`session_messages`, kind `message`, no sender session, `goal_target_id` = G) with the text of 1.4's line plus `Break the goal into tasks under #G (create_targets) and set their statuses as you work.`

It is queued, never a wake: a stopped session reads it at its next run. Not sent on Undo of a Take back, nor for a session under a target Watchman already has.

- **Failure:** the message is written after the commit, outside the transaction (the hand-over must not fail or roll back for it). A crash between the two loses the message; 1.2's result line and 1.4's brief still hold. A failed insert is logged.
- **Writers of `session_messages`:** agents' `send_to_session`, the finish and failure reports, and now the hand-over; rows are independent inserts, delivered in id order.
- **Tests** (`internal/watchmangoal/handover_test.go`): one queued message with G in its text; none on Undo; none for a second hand-over under the same goal; a failing insert leaves the hand-over done.

## Part 2 — Watchman writes what happens

All new rows are Watchman notes: an assistant-role row whose `client_key` starts with `watchman:`. The Mac already draws a note with an unknown key as a plain system row with no buttons (`WatchmanChatMark.note`, the `default` branch of its key parser), and `NotWatchmanNoteSQL` keeps every such row out of the model's history. So there is no new row design: the rows look like today's decision lines without OK / Correct. Task 4 starts with a test on the Mac feed and on the phone feed for an unknown `watchman:` key; if the phone drops or mis-draws it, the fix (the same `default` rule) is part of Task 4.

### 2.1 A line at the hand-over

`HandOver` inserts one note into the goal's chat in its transaction, through the existing note writer (moved to a place both `watchmanact` and `watchmangoal` can call; `watchmangoal` must not import `watchmanact`):

`**Handed over** · <session title> · N criteria`

It promises no time for the first report (a busy chat or a failure can delay it).

`client_key` = `watchman:handover:<armed_at, ns>`; `INSERT … ON CONFLICT DO NOTHING`, so a repeated call adds nothing. No line on Undo of a Take back, nor for a session under a target Watchman already has.

- **Failure:** the note is part of the hand-over's transaction; it never takes the chat's turn lock (as a decision line).
- **Writers of the goal's chat:** the table in `docs/features/watchman.md` ("Writers of the goal chat") gains this row; plain insert, interleaves.
- **Tests:** `internal/watchmangoal/handover_test.go` (one line; none on Undo; none twice); `internal/db/chat_inserts_scan_test.go` allow-list follows the writer's move.

### 2.2 The first report comes 5 minutes after the hand-over

`scheduleWatchmanCheckin` (`internal/db/watchman_checkin.go`): on a new hand-over (`checkin_armed_at` differs from the arming key) the first due time is `now + min(5 min, interval)` in place of `now + interval`. Everything after it is unchanged: later reports count from completion, one push per report, `off` and a missing consent stop them. So the cost is one report earlier, not more reports.

- **Tests** (`internal/db/watchman_checkin_test.go`): first due at 5 min for 2 h; the second due at completion + 2 h; `off` schedules nothing.

### 2.3 A line for a decision on a command

`decisionLine` (`internal/watchmanact/decision_line.go`) returns "" for a `guard` item today. It now returns a line for a guard item the twin finished:

`**<verdict>** · <tool> · <rule>` — for example `**Command allowed once** · Read · outside_folder`, `**Command sent back to rewrite** · Bash · unreadable`, `**Command refused** · Bash · system_files`, `**Command left for you** · Bash · key_files`.

The verdict words are the ones `watchman progress` prints for the same item (one function, shared). The line never carries the command, a path or an argument (D5). Its `client_key` is `watchman:guard:<item id>`, not `watchman:item:<id>`: the apps then draw it as a plain note with no OK / Correct (a correction of a guard decision stays in the panel's journal, where it is today). A prompt sent back that is not a guard item stays without a line, as today.

It is written where every decision line is (`InsertDecisionLine`, after the item is finished, in its own short transaction), so with Part 1 it lands in the chat of the goal over the session's target.

- **Limits:** one line per guard item. Ten guard items in a minute give ten lines; they are short and silent (no push, no AI turn).
- **Failure:** as a decision line today — the item is finished already; a line that cannot be written is logged and lost.
- **Tests** (`internal/watchmanact/decision_line_test.go`): each of the four verdicts gives its line; the line holds no substring of the item's command or input; the key is `watchman:guard:<id>`; no goal over the item writes nothing; an unfinished guard item writes nothing; a second call adds nothing.

### 2.4 A line for a task that changed its status

The check-in loop's pass (every 60 s, `internal/daemon`) gains one step for each armed, not reached goal: read the status changes that have no line yet, and insert one note per change.

- **Which changes:** rows of `target_status_history` for a target **under** the goal's target (not the goal's target itself) that has no sub-targets (a parent's derived status would repeat its child's), with `changed_at` at or after the hand-over, and no `chat_messages` row with `client_key = 'watchman:status:<history id>'` in the goal's chat.
- **The line:** `**In progress** · #N <title>`, `**In review** · …`, `**Done** · …`, `**Blocked** · …`, `**Dismissed** · …`, `**Back to to-do** · …`, and `**New task** · #N <title>` for a row with no `from_status`.
- **Limits:** at most 20 lines per goal per pass, oldest first; the rest come with the next pass. No model turn, no push, no change to `checkin_*` columns. Watchman's own notes and reports are not status rows, so nothing here can trigger itself.
- **Delay:** up to 60 s after the change.

The read is a read-only transaction; the insert is one short write transaction per goal with `ON CONFLICT DO NOTHING` on the key, entered only when the read found something.

- **Failure:** the daemon dies between the read and the write: nothing is written, the next pass reads the same rows. Dies after the write: the keys exist, nothing repeats. Two daemons: the second insert conflicts and does nothing. A Take back or a reached goal between the read and the write: the write re-reads the arming in its transaction and writes nothing.
- **Writers of the goal's chat:** this pass is a new row in the writers table; plain inserts, they interleave with a running turn like decision lines.
- **Tests** (`internal/db/watchman_feed_test.go`, `internal/daemon/watchman_checkin_test.go`; a test clock, no real time): each status gives its line; a new target gives "New task"; a change before the hand-over, on the goal's own target, on a parent, on a target outside the goal or under another goal gives nothing; a second pass adds nothing; 25 changes give 20 then 5; a goal that is not armed or is reached gets nothing; a Take back between read and write writes nothing.

## Part 3 — the "now" line

`sessionActivity` (`cmd/watchman_progress.go`), used by `watchman progress` and the chat's compose: when the turn is active and no call is open it returns the turn's latest completed action as `last: <summary>` (`Live.Latest`), and `thinking` when the turn has none yet. An ended turn still gives nothing. `Detail` is set only for an open call, so `Compose`'s rule ("`now` never carries a shell command") is unchanged: for a `last:` line it uses the tool's name.

- **Failure:** as today — a hint, never an error; an unreadable transcript gives nothing.
- **Tests** (`cmd/watchman_progress_test.go`): open call; active turn with a completed call; active turn with none; ended turn; `cmd/ai_query_compose_watchman_test.go`: a `last:` activity never puts a command into the data block.

## Contracts and guard tests

Guard tests that read the touched files and functions, and what happens to each:

| Test | Result |
|---|---|
| `TestWATCHMAN04_NothingActsOnUnarmedSession`, `TestWATCHMAN04_GoalReachedHandsBack` | pass unchanged: every new step runs only for an armed session; a case is **added** for 2.4 (no status line for a goal that is not armed or is reached) |
| `TestWATCHMAN01_*` (the guard's classes and passes) | pass unchanged: 2.3 reads a finished item, it decides nothing |
| `TestWATCHMAN07_*` (verdicts only by the judge) | pass unchanged: nothing here writes a verdict |
| `TestWATCHMAN08_GoalReachedDisarmsOnly` | passes unchanged |
| `TestChatMessageInserts_AllLink` (`internal/db/chat_inserts_scan_test.go`) | **fails** until the moved note writer's new path and 2.4's insert are in its allow-list (or link through `LinkChatRowTx` as the writer does today); entries are renamed or added, the assertion is not relaxed |
| `internal/db/live01_test.go` (LIVE-01 list of chat reads) | 2.4's read of `chat_messages` by `client_key` is a new call site: it **fails** until the list has a row for it with its reason; added, nothing relaxed |
| `internal/watchmanact/decision_line_test.go` | the case "a guard item writes no line" is **replaced** by 2.3's cases; this is the behaviour D1 changes, not a WATCHMAN guard |
| `internal/watchmanact/chat_note_tree_test.go` | passes; follows the note writer's move (import only) |
| `internal/db/watchman_checkin_test.go`, `internal/daemon/watchman_checkin_test.go`, `cmd/watchman_checkin_test.go` | the tests that assert "first due = now + interval" are **updated** to 5 min (2.2); the rest pass |
| `cmd/workbench_brief_launch_test.go` | the armed-with-goal case is **updated** to the new line (1.4) |
| `TestMCP_NoWatchmanSettingsWrite` | passes: no tool writes a Watchman setting |

Inventory changelog (`docs/inventory/watchman.md`), additive, no guard relaxed or renamed: **WATCHMAN-04** gains the status-line pass as something that never runs for a goal that is not armed. No inventory entry says a guard decision has no chat line (grep of the inventory: the rule lives only in `decisionLine`'s comment); "the chat never shows a command" stays true and gets a test (2.3).

Docs in the same change: `docs/features/watchman.md` (hand-over, check-in, writers tables, decision lines, "now"), `docs/features/README.md` summary if a summarised contract moves, `docs/guide/features/watchman.md` (what the owner sees after a hand-over; adopted targets stay after Take back).

## Tasks

| Task | Covers | Weight | Depends on |
|---|---|---|---|
| 1 | 1.1 adoption at the hand-over (and the creation link) | hard | none |
| 2 | 1.2 nesting in `create_targets`, 1.3 the warning in `set_session_target` | hard | none |
| 3 | 1.4 the brief line | mechanical | none |
| 4 | Part 2's note rows: a test on the Mac feed and on the phone feed that an unknown `watchman:` key is a plain system row; the note writer moved; 2.1 the hand-over line; 1.5 the message to the session | hard | 1 (same function) |
| 5 | 2.2 first report at 5 min | mechanical | none |
| 6 | 2.3 guard lines | hard | 4 |
| 7 | 2.4 status lines | hard | 4 |
| 8 | Part 3 the "now" line | mechanical | none |
| 9 | Docs, guide, inventory changelog | mechanical | 1–8 |

## v1 limits

- A session that was bound to a target before the hand-over keeps the goal on that target; its tasks appear when the agent makes sub-targets (1.5 tells it to).
- Adopted targets are not moved back by Take back or a reached goal (D7).
- A session may bind itself outside its goal (D6); Watchman's view then stops showing that work until the target is moved under the goal.
- Decisions made before this change are not written into the chat afterwards.
- No line for a session that stopped or finished, for a commit or a push: a long coding stretch with no board change shows in the "now" line and in the timed report only.
- A status line comes up to 60 s after the change.
