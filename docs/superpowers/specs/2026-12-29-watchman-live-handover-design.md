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
3. Watchman writes a line into the chat when something happens: decisions on commands, a task that changed its status, a session that stopped.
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
| D5 | Decisions on commands come as one line a minute with counts by verdict; a refused or left-for-you command names its tool and rule; never the command | this spec (keeps the rule "the chat never shows a command"; the owner sees it here) |
| D6 | A handed-over session may still bind itself to a target outside its goal; the tool's result warns. No refusal | this spec — the owner sees it here |
| D7 | After Take back or a reached goal the adopted targets stay where they are | this spec — the owner sees it here |
| D8 | At the hand-over Watchman sends the session one message: the goal's number and "break the goal into tasks under it". It is an instruction to the agent that the owner did not type | this spec — the owner sees it here |
| D9 | A session that finished, failed or waits for 3 min gets a line; a status the owner set himself gets none | this spec — the owner sees it here |

## Part 1 — one tree

### 1.1 The hand-over adopts the session's own targets

`handOverTarget` (`internal/watchmangoal/handover.go`) makes a target for a session that has none. In the same transaction it now moves under that new target every target that is all of:

- linked to this session with a status write (`terminal_session_targets.status_at IS NOT NULL`); `create_targets` from a session writes that link at creation (added by this task if it does not), so a target made seconds before the hand-over counts;
- **not** linked with a status write to any other session, and no other session is bound to it (subtree, below);
- at the top level (`parent_id IS NULL`), in this workbench;
- open (`todo`, `in_progress`, `in_review`, `blocked`);
- without a goal of its own and without a goal anywhere under it.

The goal, bound-session and other-session rules are read over the whole subtree: a target stays where it is when anything below it has a goal, another bound session or a status another session wrote (a session being deleted does not count). The candidates are read before the new target is created.

The move uses the same path as the board's `parent_id` change (progress roll-up included). A session that already has a target keeps today's behaviour: the goal goes on that target, nothing is moved; 1.5 then tells the agent to make its tasks under it.

**After Take back or a reached goal (D7)** the adopted targets stay under the goal's target. Nothing remembers where they were, and the owner may have rearranged the tree since; moving them back would be a second surprise. The guide says so, and the owner moves a target with the board as always.

- **Failure:** the move is part of the hand-over's transaction. Any error rolls the whole hand-over back ("A failure writes nothing" stays true). A restart in the middle leaves nothing.
- **Writers of `targets.parent_id`:** the owner (Mac board, phone, CLI), the agent's `update_target`, the workbench merge, and now the hand-over. Each is one write transaction (`BEGIN IMMEDIATE`); the last one wins, as today. The hand-over reads the candidates inside its own transaction, before it creates the new target, so a target the owner moved a moment before is no longer at the top level and is left alone.
- **Tests** (`internal/watchmangoal/handover_test.go`): adopts one and several; adopts a target created by the session with no later status write; skips a comment-only link, a closed target, a nested target, a target with a goal, a target with a goal below it, a target of another workbench, **a target another session wrote a status to, a target another session is bound to**; a bound session moves nothing; a failing move writes no goal, no arming and no target; Take back leaves the adopted targets in place.

### 1.2 A new target of a handed-over session goes under the goal

`create_targets` (`internal/tools/workbench_targets.go`): when the calling session is armed and the target it is bound to is covered by a goal that is not reached (`db.WatchmanGoalFor` ≠ 0), an item with neither `parent_id` nor `parent_key` gets `parent_id` = the session's bound target. The result carries one line per call: `nested under goal #G; a target that is not part of this goal: update_target with parent_id 0`. An explicit `parent_id` or `parent_key` is never changed. The tool's schema does not change.

The check and the insert run in the one existing transaction, so a Take back between them is seen: not armed, no nesting.

- **Failure:** a failed read of the session, the arming or the goal fails the call with nothing written (the agent retries); it never falls back to the top level silently.
- **Writers:** as 1.1.
- **Tests** (`internal/tools/workbench_targets_test.go`): armed with a goal nests; explicit `parent_id` and `parent_key` win; not armed, armed without a goal, and a session with no target do not nest; a batch with a parent and its `parent_key` child nests only the parent; the result line is present only when something was nested; a failed arming read writes nothing.

### 1.3 A session that binds itself outside its goal is told

`set_session_target` (`internal/tools/workbench_session_target.go`) is not refused (D6: an agent may have real work outside the goal). When the calling session is armed and was bound under a goal G that is not reached (read before the write), and the new target is not G's target or one below it (a nested goal in between is still inside), the result carries: `this session is handed to Watchman with goal #G; target #T is outside it, so Watchman's view will not show this work — move #T under #G (update_target parent_id) if it belongs to the goal`. For `target_id` 0 the warning reads `this session is handed to Watchman with goal #G; it now has no target, so Watchman's view will not show this work — bind a target under #G (set_session_target) if the work belongs to the goal`. After 1.1 and 1.2 the usual case (the agent binds itself to the target it made) stays inside the goal.

- **Failure:** the warning is a read after the write; a failed read gives the plain result and is logged.
- **Tests** (`internal/tools/workbench_session_target_test.go`): warned outside G and for 0; no warning under G (a nested goal below G included), when not armed, when armed without a goal.

### 1.4 The brief names the goal

`briefWatchmanLine` (`cmd/workbench_brief.go`): for an armed session whose target is covered by a goal G the line becomes
`The owner handed this session to Watchman with goal #G; asks are answered by his twin; do not wait, keep working. Create this goal's tasks under #G. Break the goal into tasks under #G (create_targets) and set their statuses as you work.`
(`watchmangoal.HandedOverText`, the whole hand-over text; a reached goal is not named.) Without a goal the line stays as it is.

- **Failure:** a failed goal read prints today's line and logs (the brief never fails).
- **Tests** (`cmd/workbench_brief_launch_test.go`): with a goal, without a goal, a failed read.

### 1.5 A running session is told at the hand-over

The brief is printed at a session's start, so a session handed over while it runs never reads 1.4, and a session that was bound before the hand-over has no tasks under its goal ("No tasks" in the panel). After the hand-over's transaction commits, `HandOver` queues one message to the session (`session_messages`, kind `message`, no sender session, `goal_target_id` = G) with the text `Watchman: ` + 1.4's line. It is tied to the armed goal, so it is not typed into a session taken back meanwhile.

It is queued, never a wake: a session with no live run does not get it (the delivery fails `not_running`); the brief of its next run says the same text. Not sent on Undo of a Take back, nor for a session under a target Watchman already has.

- **Failure:** the message is written after the commit, outside the transaction (the hand-over must not fail or roll back for it). A crash between the two, or a failed insert (logged), loses the message. What still holds then: 1.2 nests the agent's new targets and says so in the tool's result, 1.4's brief names the goal at the session's next start, and 2.3c tells the owner when the session stops. The message is not retried: a retry needs a stored "told" flag, and the loss costs one hint.
- **Writers of `session_messages`:** agents' `send_to_session`, the finish and failure reports, and now the hand-over; rows are independent inserts, delivered in id order.
- **Tests** (`internal/watchmangoal/handover_test.go`): one queued message with G in its text; none on Undo; none for a second hand-over under the same goal; a failing insert leaves the hand-over done.

## Part 2 — Watchman writes what happens

All new rows are Watchman notes: an assistant-role row whose `client_key` starts with `watchman:`. The Mac already draws a note with an unknown key as a plain system row with no buttons (`WatchmanChatMark.note`, the `default` branch of its key parser), and `NotWatchmanNoteSQL` keeps every such row out of the model's history. So there is no new row design: on the Mac the rows look like today's decision lines without OK / Correct (inline Markdown, no links). The iPhone draws them as assistant replies. Task 4 starts with a test on the Mac feed and on the phone feed for an unknown `watchman:` key; if the phone drops or mis-draws it, the fix (the same `default` rule) is part of Task 4.

### 2.1 A line at the hand-over

`HandOver` inserts one note into the goal's chat in its transaction, through the existing note writer (moved to a place both `watchmanact` and `watchmangoal` can call; `watchmangoal` must not import `watchmanact`):

`**Handed over** · <session title> · N criteria`

It promises no time for the first report (a busy chat or a failure can delay it).

`client_key` = `watchman:handover:<armed_at, ns>`; `INSERT … ON CONFLICT DO NOTHING`, so a repeated call adds nothing. No line on Undo of a Take back, nor for a session under a target Watchman already has.

- **Failure:** the note is part of the hand-over's transaction; it never takes the chat's turn lock (as a decision line).
- **Writers of the goal's chat:** the table in `docs/features/watchman.md` ("Writers of the goal chat") gains this row; plain insert, interleaves.
- **Tests:** `internal/watchmangoal/handover_test.go` (one line; none on Undo; none twice); `internal/db/chat_inserts_scan_test.go` allow-list follows the writer's move.

### 2.2 The first report comes 5 minutes after the hand-over

`scheduleWatchmanCheckin` (`internal/db/watchman_checkin.go`): on a new hand-over (`checkin_armed_at` differs from the arming key) the first due time is `now + min(5 min, interval)` in place of `now + interval`, counted from the pass that schedules it, and replaces any due time there was. A goal armed only through session rows has the constant key `sessions`, so handing one more session into a goal that already has a schedule moves nothing. A pass that sees a new hand-over while a report still holds its lease reschedules nothing; the 5 minutes count from a later pass. A later change of the interval does not move the pending first report (no report has finished since the hand-over) when it is past due or due within 5 minutes of the change; after the first report a near due time does move. Everything after it is unchanged: later reports count from completion, one push per report, `off` and a missing consent stop them. So the cost is one report earlier, not more reports.

- **Tests** (`internal/db/watchman_checkin_test.go`): first due at 5 min for 2 h; the second due at completion + 2 h; `off` schedules nothing.

### 2.3 Lines from the minute pass

The check-in loop's pass (every 60 s, `internal/daemon`) gains one step for each armed, not reached goal. It reads three kinds of rows that have no line yet and inserts the lines. No model turn, no push, no change to `checkin_*` columns. Watchman's own notes and reports are none of these rows, so nothing here can trigger itself.

**a. Decisions on commands — one line per pass (D5).** Finished `guard` items of the sessions under the goal, decided by the twin, and permission prompts sent back to rewrite, with an id above the last one a line covered. An open guard check that is not a merge check holds back the ids above it while it is younger than 10 minutes. A goal with no command line yet looks back 15 minutes at most, never before the hand-over. All of them go into one line with counts by verdict, in the words `watchman progress` prints (one shared function):

`**Commands** · 3 allowed once · 1 sent back to rewrite · 1 refused (Bash · system_files) · 1 left for you (Bash · key_files)`

A refused or left-for-you command names its tool and rule (at most three of each, then `+N more`), because the owner may have to act; allowed and sent-back ones are counts only. The line never carries a command, a path or an argument. `client_key` = `watchman:guard:<highest item id in the line>`; "the last one covered" is the highest such key in the goal's chat, so the key is both the cursor and the idempotency guard. So an active agent gives at most one such line a minute, and `decisionLine` is not changed (a guard item still has no line of its own).

**b. Task status changes.** Rows of `target_status_history` for a target **under** the goal's target (not the goal's target itself) that has no sub-targets (a parent's derived status would repeat its child's), with `changed_at` at or after the hand-over, with `actor` other than `owner` (the owner knows what he moved), and no note with `client_key = 'watchman:status:<history id>'` in the goal's chat. One line each: `**In progress** · #N <title>`, `**In review** · …`, `**Done** · …`, `**Blocked** · …`, `**Dismissed** · …`, `**Back to to-do** · …`, and `**New task** · #N <title>` for a row with no `from_status`. A status written with `actor = 'system'` ends with the neutral ` · automatic`: that actor is Watchman's auto-close, but also the Jira sync, the end of a snooze and the release of a block, and the history row does not say which. The line never names Watchman as the author. The chat is a log: a change that is undone later gets its own later line (`**In progress** · …`), the old line stays. At most 20 per goal per pass, oldest first; the rest come with the next pass.

**c. A session that stopped (the owner's "is it working at all").** For each session under the goal, from its current row in `terminal_sessions`:

- `finished_at` set → `**Session finished** · <title> · <first line of finish_summary>`, key `watchman:session:<id>:finished:<finished_at>`;
- `agent_failed_at` set → `**Session stopped with an error** · <title> · <agent_error>`, key `…:failed:<agent_failed_at>`;
- `agent_state = 'waiting'` for 3 minutes or more (`agent_state_at`), not finished, no background agents or shells in flight, any that ran ended 3 minutes ago or more, and the stop is not a failed turn (that one gets the error line) → `**Session is waiting** · <title>`, key `…:waiting:<agent_state_at>`. The 3 minutes keep out the stop between two turns and the wait for the twin's answer; the number is this spec's.

Only states at or after the hand-over count. The row holds the current state only: a stop that ended before the pass saw it gets no line.

The read is a read-only transaction; the insert is one short write transaction per goal with `ON CONFLICT DO NOTHING` on each key, entered only when the read found something.

- **Delay:** up to 60 s (3 min + 60 s for "waiting").
- **Failure:** the daemon dies between the read and the write: nothing is written, the next pass reads the same rows. Dies after the write: the keys exist, nothing repeats. Two daemons: the second insert conflicts and does nothing (for a: both compute the same highest id, or the later one covers a superset from the same cursor — its line then repeats counts of the first; the write re-reads the cursor in its transaction and skips when the cursor moved). A Take back or a reached goal between the read and the write: the write re-reads the arming in its transaction and writes nothing.
- **Writers of the goal's chat:** this pass is a new row in the writers table; plain inserts, they interleave with a running turn like decision lines.
- **Tests** (`internal/db/watchman_feed_test.go`, `internal/daemon/watchman_checkin_test.go`; a test clock, no real time):
  a — counts per verdict; refused and left-for-you name tool and rule, capped at three; the line holds no substring of any item's command or input; a second pass adds nothing; new items after a line give a line with only the new ones; a cursor moved between read and write skips; items of a session outside the goal are not counted.
  b — each status gives its line; a new target gives "New task"; a system write ends with "automatic" and never with "Watchman"; an owner's write, a change before the hand-over, on the goal's own target, on a parent, on a target outside the goal or under another goal gives nothing; a second pass adds nothing; 25 changes give 20 then 5; an undone change gives a second line.
  c — finished, failed and waiting each give one line; waiting under 3 min, with a background agent in flight, or of a finished session gives none; the same state on the next pass adds nothing; a new stop after a resume gives a new line; a state from before the hand-over gives none.
  all — a goal that is not armed or is reached gets nothing; a Take back between read and write writes nothing.

## Part 3 — the "now" line

`sessionActivity` (`cmd/watchman_progress.go`), used by `watchman progress` and the chat's compose: when the turn is active and no call is open it returns the turn's latest completed action as `last: <summary>` (`Live.Latest`), and `thinking` when the turn has none yet. An ended turn still gives nothing. `Detail` is set only for an open call, so `Compose`'s rule ("`now` never carries a shell command") is unchanged: for a `last:` line it uses the tool's name.

- **Failure:** as today — a hint, never an error; an unreadable transcript gives nothing.
- **Tests** (`cmd/watchman_progress_test.go`): open call; active turn with a completed call; active turn with none; ended turn; `cmd/ai_query_compose_watchman_test.go`: a `last:` activity never puts a command into the data block.

## Contracts and guard tests

Guard tests that read the touched files and functions, and what happens to each:

| Test | Result |
|---|---|
| `TestWATCHMAN04_NothingActsOnUnarmedSession`, `TestWATCHMAN04_GoalReachedHandsBack` | pass unchanged: every new step runs only for an armed session; a case is **added** for 2.3 (no line for a goal that is not armed or is reached) |
| `TestWATCHMAN01_*` (the guard's classes and passes) | pass unchanged: 2.3a reads finished items, it decides nothing |
| `TestWATCHMAN07_*` (verdicts only by the judge) | pass unchanged: nothing here writes a verdict |
| `TestWATCHMAN08_GoalReachedDisarmsOnly` | passes unchanged |
| `TestChatMessageInserts_AllLink` (`internal/db/chat_inserts_scan_test.go`) | **fails** until the moved note writer's new path and 2.3's insert are in its allow-list (or link through `LinkChatRowTx` as the writer does today); entries are renamed or added, the assertion is not relaxed |
| `internal/db/live01_test.go` (LIVE-01 list of chat reads) | 2.3's reads of `chat_messages` by `client_key` are new call sites: it **fails** until the list has a row for it with its reason; added, nothing relaxed |
| `internal/watchmanact/decision_line_test.go` | passes unchanged: `decisionLine` is not touched, a guard item still has no line of its own |
| `internal/watchmanact/chat_note_tree_test.go` | passes; follows the note writer's move (import only) |
| `internal/db/watchman_checkin_test.go`, `internal/daemon/watchman_checkin_test.go`, `cmd/watchman_checkin_test.go` | the tests that assert "first due = now + interval" are **updated** to 5 min (2.2); the rest pass |
| `cmd/workbench_brief_launch_test.go` | the armed-with-goal case is **updated** to the new line (1.4) |
| `TestMCP_NoWatchmanSettingsWrite` | passes: no tool writes a Watchman setting |

Inventory changelog (`docs/inventory/watchman.md`), additive, no guard relaxed or renamed: **WATCHMAN-04** gains the minute pass's lines as something that never runs for a goal that is not armed. No inventory entry says a guard decision has no chat line (grep of the inventory: the rule lives only in `decisionLine`'s comment); "the chat never shows a command" stays true and gets a test (2.3a).

Docs in the same change: `docs/features/watchman.md` (hand-over, check-in, writers tables, decision lines, "now"), `docs/features/README.md` summary if a summarised contract moves, `docs/guide/features/watchman.md` (what the owner sees after a hand-over; adopted targets stay after Take back).

## Tasks

| Task | Covers | Weight | Depends on |
|---|---|---|---|
| 1 | 1.1 adoption at the hand-over (and the creation link) | hard | none |
| 2 | 1.2 nesting in `create_targets`, 1.3 the warning in `set_session_target` | hard | none |
| 3 | 1.4 the brief line | mechanical | none |
| 4 | Part 2's note rows: a test on the Mac feed and on the phone feed that an unknown `watchman:` key is a plain system row; the note writer moved; 2.1 the hand-over line; 1.5 the message to the session | hard | 1 (same function) |
| 5 | 2.2 first report at 5 min | mechanical | none |
| 6 | 2.3 the minute pass: its loop step, a. command lines, b. status lines | hard | 4 |
| 7 | 2.3c session lines | hard | 6 |
| 8 | Part 3 the "now" line | mechanical | none |
| 9 | Docs, guide, inventory changelog | mechanical | 1–8 |

## v1 limits

- A session that was bound to a target before the hand-over keeps the goal on that target; its tasks appear when the agent makes sub-targets (1.5 tells it to).
- Adopted targets are not moved back by Take back or a reached goal (D7).
- A session may bind itself outside its goal (D6); Watchman's view then stops showing that work until the target is moved under the goal.
- A goal with no command line yet looks back 15 minutes at most, never before its hand-over.
- No line for a commit or a push: a long coding stretch with no board change shows in the "now" line and in the timed report only.
- Lines come up to 60 s after the event; a session's stop that ended before the pass saw it gets no line.
- The message of 1.5 can be lost (a crash right after the hand-over); it is not retried. A session with no live run gets none; it reads the text in its brief.
- A Copilot session's "now" line has gaps: `assistant.turn_end` closes each model step, so the turn reads as ended until the next line.
- A change of `checkin_every` does not move the pending first report (no report has finished since the hand-over) when it is past due or due within 5 minutes of the change; it fires at its old time. After the first report a near due time does move.
- A goal handed over again while a report holds its lease gets its first report 5 minutes after a later pass.
- The iPhone draws Watchman's notes as assistant replies (the Mac draws system rows).
- The text output of `watchman progress` carries no "now" line.
- An open guard check above the last command line holds the command line back while it is younger than 10 minutes; an older one, or one at or below that line, holds nothing. A merge check that ends after a later line, and a permission prompt sent back after a later line, are not counted. Neither is a parked command whose tool name cannot be read. Stamps are whole seconds, so what happened earlier in the hand-over's own second gets its line too.
- A pass that runs while a session is being closed leaves its commands out; if the close is then undone, a decision the cursor passed is not written. Commands of a session whose row is gone can appear in a later line. The daemon being down for more than 4 minutes just as a hold ends can drop a held decision, only before a goal's first command line.
- A goal handed over before this change gets its old status changes and session stops since the hand-over, 20 status lines a pass (one a minute, up to 5 more in an upkeep cycle).
- Only a leaf target gives status lines: one that gets children (the session's bound target, once the session creates tasks under it) gives none for its own status. Status lines name no session, so they stay when a session is being deleted.
- A session that stopped with an error gets the error line only for that stop; one that finished and then failed gets both lines. A later hook that restamps a stop gives it a second line.
- A sub-session with no target of its own gets no line, and its commands are in no count.
- A background shell that never exits keeps the "waiting" line away; when the staleness probe ends the background count, the line can come on the next pass.
- The pass shares the reports' goroutine: while a report runs, lines can be later than 60 seconds. It runs before the background-AI consent check (it makes no AI call). With no CLI binary path neither it nor the check-in is wired.
- A reached nested goal is still a boundary of the outer goal's scope.
- A goal reached or taken back before the next pass never gets the lines not yet written: the pass reads open, armed goals only.
- The daemon's upkeep writes the lines before it drops the last arming row of an ended session. A session that ends between those two steps can still lose its line, and so can commands an open check still holds back.
