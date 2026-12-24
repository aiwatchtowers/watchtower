# Watchman mode — the third view of a session

Target #2732, umbrella #2729 "Watchman v2" (branch `feature/watchman-v2`).
Mockups (approved, ask #2250): [docs/design/mockups/watchman-mode/](../../design/mockups/watchman-mode/README.md),
live copy https://claude.ai/artifact/V4WunjxKFtato8TY4y82wC.

## Problem

A session has two views today: the terminal (full control) and the workchat
(the owner conducts the agent's decisions). Handing a session to Watchman
(phase 2, [watchman.md](../../features/watchman.md)) changes who answers, but
not what the owner sees: the strip gets a chip, the workchat button turns into
Terminal, and the only thing left to do is Take back. The owner wants a third
level of abstraction: "I set the goal and the criteria for reaching it, and the
system does the rest" — and a view to follow that work, on the Mac and the
iPhone.

Today nothing stores a goal or acceptance criteria (`targets.intent` is free
text), nothing judges whether a goal is reached, nothing hands a session back,
there is no chat with Watchman, and the phone cannot hand a session over at all.

## Decisions

| # | Decision | Source |
|---|---|---|
| D1 | Opening the Watchman view = handing the session over; leaving it = Take back. | ask #2228 |
| D2 | The goal and the criteria live on the target, not the session: they survive restarts and new sessions. | ask #2228 |
| D2a | A session without a target gets a new target from the goal at hand-over | spec approved, ask #2264 |
| D3 | Only Watchman (the twin) judges a criterion, with evidence. The owner edits criteria, never verdicts. | ask #2228 |
| D4 | No project default criteria: Watchman drafts the goal and criteria from the target for each hand-over; the owner edits them in the sheet. | ask #2241, conversation |
| D5 | Who merges is the project setting `auto_merge` (off / umbrella / all) owned by #2730. The sheet asks it on the first hand-over on a project (its `Source` is not `project`) and shows it read-only after that, with a link to the project settings. | ask #2235, conversation with #2730 |
| D6 | The Watchman view's main area is a chat with Watchman; a dense side panel shows the status; every row navigates. | ask #2238, #2243 |
| D7 | No "waiting for you" block. Watchman's decisions on the session are shown with OK / Correct…; the owner corrects after the fact. | ask #2242 |
| D8 | Strip: `Hand to Watchman` is renamed `Watchman`. Strip buttons have one fixed width, so the group never changes width. After the hand-over, Watchman + Workchat become one button as wide as the two: `◈ Watchman · 2/5 · 6 h ▾`. | ask #2250 |
| D9 | The Watchman button's menu: Goal and criteria…, Instruction…, Journal, Take back. No Terminal/Workchat entries: while Watchman has the session the pane shows only the Watchman view. | ask #2248 |
| D10 | Take back has no confirmation; a toast offers Undo. | ask #2238 |
| D11 | Following progress: a Progress screen (one row per plan task with its stage, what it does now, the session doing it) and a timeline of what moved the goal. | ask #2248 |
| D12 | Goal reached → Watchman hands the session back to the owner with a final report; it does not close the session. | ask #2248 |
| D13 | The phone gets the same mode: the Watchman chat with a status card, Progress, task, criterion, the ◈ menu, the hand-over sheet, goal reached. | ask #2248, #2250 |
| D14 | The orchestrator (#2731) calls Go functions `GoalBoard`, `HandOver`, `TakeBack`, `Set`. Every writer of a goal passes the revision it read; a stale write is refused and the writer reloads — no write silently overwrites another. | conversation with #2731; revised after spec review round 1 and sent to #2731 the same day (orchestrator reads the revision from `GoalBoard`, `HandOver` on a goal-less target passes 0) |
| D15 | A goal needs at least one criterion: Hand over stays disabled until the goal and one criterion are filled. | ask #2228 ("criteria for reaching it"), spec review round 1 |
| D16 | The Watchman chat never acts by itself: a goal, instruction or agent-line change it suggests is an Approve card; only the owner's Approve writes. It has these three actions and no other tool. | spec review round 1 (AGENT-07); ask #2332 (AGENT-04) |

## Out of scope

- Project and product settings (#2730): `enabled`, `auto_merge`, `auto_start_next`, `auto_close_done`, the project instruction.
- The orchestrator view over all sessions (#2731). It reads this spec's `GoalBoard`.
- The orchestrator chat hands sessions over and takes them back itself, without a card, in a turn started by the owner's message (owner, ask #2236). The WATCHMAN-04 / AGENT-07 amendment and its guard tests are #2731's; this spec only records the origin: `armed_by` = `orchestrator` vs `desktop`/`cli`/`phone`, so the journal shows who handed a session over.
- A finish-time estimate (rejected 2026-11-10).

## 1. Data (migration 00224)

Migration number agreed with #2730 (00222) and #2731 (00225; 00223 stays unused). Four new tables,
no change to existing ones (no rebuild).

```sql
CREATE TABLE watchman_goals (
  target_id   INTEGER PRIMARY KEY REFERENCES targets(id) ON DELETE CASCADE,
  goal        TEXT NOT NULL,                 -- trimmed, 1..500 runes
  revision    INTEGER NOT NULL DEFAULT 1,    -- bumped by every owner write of goal or criteria
  updated_at  TEXT NOT NULL,
  updated_by  TEXT NOT NULL CHECK (updated_by IN ('owner_ui','owner_chat','owner_phone','orchestrator')),
  judge_due_at   TEXT,                       -- set by a trigger (§5); NULL = nothing to judge
  judge_failures INTEGER NOT NULL DEFAULT 0, -- reset to 0 by a successful run
  judge_runs_day TEXT,                       -- local date of the counter below
  judge_runs     INTEGER NOT NULL DEFAULT 0, -- runs on judge_runs_day; cap 12 a day per goal
  judged_at      TEXT,
  reached_at     TEXT                        -- set by goal reached (§5), cleared by any owner write of the goal
);

CREATE TABLE watchman_criteria (
  id          INTEGER PRIMARY KEY,
  target_id   INTEGER NOT NULL REFERENCES watchman_goals(target_id) ON DELETE CASCADE,
  pos         INTEGER NOT NULL,
  text        TEXT NOT NULL,                 -- trimmed, 1..300 runes; at most 12 per goal
  verdict     TEXT NOT NULL DEFAULT 'open' CHECK (verdict IN ('open','met','not_met')),
  why         TEXT NOT NULL DEFAULT '',
  evidence    TEXT NOT NULL DEFAULT '[]',    -- JSON [{kind: commit|test|file|review|target, ref, label}]
  judged_at   TEXT,
  UNIQUE (target_id, pos)
);

CREATE TABLE watchman_criterion_events (    -- append-only; the History and the timeline
  id           INTEGER PRIMARY KEY,
  target_id    INTEGER NOT NULL,
  criterion_id INTEGER NOT NULL,
  at           TEXT NOT NULL,
  verdict      TEXT NOT NULL,
  why          TEXT NOT NULL DEFAULT '',
  evidence     TEXT NOT NULL DEFAULT '[]',
  by           TEXT NOT NULL CHECK (by IN ('judge','owner_edit'))
);
CREATE INDEX watchman_criterion_events_target ON watchman_criterion_events(target_id, at);

CREATE TABLE watchman_takebacks (            -- what Undo restores; one per session, kept 38 s
  session_id  INTEGER PRIMARY KEY,
  scope       TEXT NOT NULL,                 -- the deleted watchman_arming row
  ref_id      INTEGER NOT NULL,
  armed_by    TEXT NOT NULL,
  taken_at    TEXT NOT NULL
);
```

Mirrored into `schema.sql`,
`TestAllTablesExist`, the schema golden and the Swift test schema.

**Writers and who wins.**

| Data | Writers | Race rule |
|---|---|---|
| `watchman_goals.goal`, the criteria texts and order | the hand-over sheet (CLI), Goal and criteria… (CLI), the phone (hub action), an Approved card of the Watchman chat, the orchestrator (`HandOver`, `Set`) | One transaction replaces the goal and the whole criteria list and bumps `revision`. Every writer passes the revision it read; a moved revision refuses the write with `ErrStale` and the writer reloads (D14). `HandOver` on a target with no goal yet passes revision 0. A criterion whose text is unchanged keeps its row and verdict; a changed or new one starts `open` and logs an `owner_edit` event. |
| `watchman_criteria.verdict/why/evidence/judged_at` | the judge only (D3) | Compare-and-set: the judge read `revision` R; it writes only `WHERE target_id=? AND revision=R`. An owner edit in between makes the judge's write a no-op; the next trigger judges again. |
| `watchman_arming` | the owner (CLI, hub, `HandOver`, `TakeBack`), goal reached (§5), `PruneWatchmanArming` | Goal reached deletes the arming rows of every session armed on the target (and the target's own row), each only if its `armed_at` is the one the judge read (a Take back + Undo in between re-armed it with a new `armed_at` and wins). |
| `watchman_takebacks` | `TakeBack` (insert or replace, same transaction as the delete), `UndoTakeBack` (delete, same transaction as the restore), `watchman_upkeep` prune (rows older than 38 s), a new hand-over of the session (deletes its row) | Each write is one transaction with the arming change it belongs to; Undo after a prune or a new hand-over finds no row and is refused ("Too late to undo"). |
| the Watchman chat messages (one conversation per goal) | owner turns (chat engine, turn lock), the twin's decision lines (§4), the goal-reached report (§5) | Plain inserts ordered by `created_at`; a decision line never takes the turn lock and never edits a turn's row. |
| the goal's `watchman_goal` chat and its drafts, cleared | the orchestrator's `watchmangoal.ClearTx` and the table `watchman_cleared_goals` (#2731, not built here) | Deletes the goal's `watchman_goal` chat and its drafts in one transaction; a chat opened before the goal stays. |

**Failures.** Every write is one transaction: a crash mid-write leaves the old
goal, criteria and arming intact. A target deleted → the goal, criteria and
events go with it (cascade; events by a prune in `watchman_upkeep` since they
carry no FK). A migration Down drops the four tables (tested).

## 2. Go: `internal/watchmangoal`

A new package (not `internal/watchman`, whose WATCHMAN-06 guard forbids acting
imports). Functions, each one transaction:

- `Get(ctx, d, targetID) (Goal, error)` — goal, revision, criteria with verdicts.
- `Set(ctx, d, SetRequest{TargetID, Goal, Criteria []string, By, Revision int}) (Goal, error)` — refuses `ErrStale` when the revision moved since the caller read it ("Changed elsewhere — reload"); refuses an empty goal or an empty criteria list (D15).
- `HandOver(ctx, d, HandOverRequest{SessionID, TargetID, Goal, Criteria, Instruction *string, AutoMerge *string, Origin, Revision}) (HandOverResult, error)` — in one transaction: create a target from the goal when the session has none and bind the session to it (D2a); `Set`; `SetWatchmanInstruction`; the `auto_merge` project setting through #2730's `db.SetWatchmanProjectSetting(tx, …)` (read with `db.WatchmanEffectiveSettings(tx, …)`, `Values["auto_merge"].Source`) only when `AutoMerge` is set and the setting's `Source` is not `project`; `ArmWatchman` with `armed_by` from `Origin`. Refused (nothing written) when the session is not an agent session or is finished.
- `TakeBack(ctx, d, sessionID, origin) (TakeBackResult, error)` — `DeleteWatchmanArming` and, in the same transaction, a copy of the deleted row with `taken_at` into `watchman_takebacks`. Keeps the goal, criteria and instruction.
- `UndoTakeBack(ctx, d, sessionID) error` — reads the session's `watchman_takebacks` row and reinserts it as an arming row (§4); no goal check.
- `GoalBoard(ctx, d, workbenchID) ([]GoalRow, error)` — one query for the workbench: per target with a goal its goal, met/total, state (working / stuck / goal reached / learning), the armed sessions. For #2731.
- `Progress(ctx, d, workbenchID, sessionID) (Progress, error)` — the Progress screen (§6).
- `Draft(ctx, provider, source) (goal string, criteria []string, error)` — the drafting call (§3); `source` is the target's text and intent, or for a session without a target its title and first owner prompt.

`armed_by` gains values: the CHECK is widened only if it exists (today it is
`'desktop'|'cli'` by convention, no CHECK); new values `phone`, `orchestrator`,
`watchman` (Undo re-arms with the original value).

CLI (owner verbs, `refuseUnderAgent` like `arm`, AGENT-07):

- `watchman arm --session N --hand-over-file - --json` — the sheet's one call: JSON `{target_id, goal, criteria[], instruction, auto_merge?, revision}` → `HandOver`. `target_id` is required: the target the sheet was opened on, 0 = the session had none. Revisions count per target, so a session that is on another target now (bound, rebound or unbound since) is refused with `ErrStale` and nothing is written. The old flags stay.
- `watchman goal get --target N --json`, `watchman goal set --target N --file - [--revision R] --json`.
- `watchman goal draft --target N|--session N --json` — read-only, allowed under agents.
- `watchman progress --workbench W --session S --json`.

## 3. The hand-over sheet

The existing `WatchmanArmSheet` (copy, tray, limits line, instruction field) plus:

- **Goal** — one line, drafted. **Done when** — a list, one criterion per line, `+ Add`, drag to reorder, × to remove.
- The sheet opens at once with the target's text as the goal and an empty list marked "Drafting…"; `watchman goal draft` fills both when it returns (cheap tier, ~10 s). A draft that fails or is late leaves the fields as they are with "Couldn't draft — write them yourself"; Hand over is enabled once the goal and at least one criterion are filled (D15).
- A target that already has a goal (an earlier hand-over) opens with it, no draft.
- **Merging line** — `Merging: <auto_merge in words> · Project settings ›` read-only; on the first hand-over on a project (D5) a three-option picker "for this project".
- Hand over runs `watchman arm --hand-over-file -` once; on success the pane switches to the Watchman view.

Failure: the CLI call fails → the sheet stays open with the error, nothing was
written (one transaction). The app quits with the sheet open → nothing was
written. The draft call returns after Hand over → its result is dropped.

## 4. The Watchman view (Mac)

**Strip (D8, D9).** A token `StripButton.width` (and `StripButton.doubleWidth` =
2 × width + the strip spacing) in `WatchtowerDesign/Tokens.swift`; `KitStripToggle`
and the arm button take it. Unarmed: `[◈ Watchman] [Workchat|Terminal] [Report] [Review]`.
Armed (directly or via its target): `[◈ Watchman · 2/5 · 6 h ▾ (double)] [Report] [Review]`;
the ▾ menu holds Goal and criteria…, Instruction…, Journal for this session, Take back
(Take back only with a direct row, as today). A session with no goal shows
`◈ Watchman · since HH:MM ▾`; learning shows `· learning N%` as today.

**Pane.** A new `WorkspacePane.sessionWatchman(id)`. While the session is armed
the strip's pane shows it; `.session`/`.sessionChat` for that id are not offered
(⌃` is disabled with "Watchman has this session — Take back to switch"). The
PTY keeps running. `WorkspaceLayout.workchatSessions` is not touched, so Take
back returns to the remembered mode. The split-pane picker offers "Watchman"
for an armed session instead of Workchat/Terminal.

The armed state is read as today (`WatchmanCenter`, `watchman status --json`)
plus a GRDB observation of `watchman_arming`, so a hand-over or Take back made
on the phone or by goal reached flips the Mac pane within a second instead of
the 30 s poll.

> Note (2026-12-13): the goal chat's three cards, their delivery by the daemon only and the three-tool set below are superseded by `2026-12-13-watchman-chat-session-control.md` (ten tools, no card per step, ask #2543).

**Main area — the chat with Watchman.** An embedded chat on a composing surface
(`ChatRunOptions.compose`, like Inbox Tune): `context_type = 'watchman_goal'`,
`context_id = target id` — one conversation per goal, so every session armed on
the target (or via it) opens the same chat, and the goal-reached report lands
there. The Go child (`watchmangoal.Compose`) builds the
prompt each turn from the goal, criteria with verdicts, `Progress`, the
last 20 Watchman items of every session armed on the target (each tagged with its session id) and the instructions. Tool access
`.actions(surface: "watchman")` with three proposal-only actions (D16): the model
files an `agent_actions` row in `pending`, the feed draws it as the existing
`AgentActionCard` (Approve / Reject), and only the owner's Approve executes it
with the owner's origin: `watchman_goal_set` (passes the revision the model
saw; stale → the card shows "Goal changed — ask again"), `watchman_instruction_set`,
`watchman_agent_line` (a line to the session's agent through
`Answerer.DeliverLineSettled`, shown on the card verbatim and delivered as the owner's
only after Approve; only the daemon runs it, through `inbox.act` and the twin's
`Answerer`, and any other process refuses the Approve and leaves the card pending). No arm/disarm tool, and no other tool of any kind: no shared
read or write, Quick Connection, connector, built-in or folder (ask #2332). The
prompt lists the latest proposals of the chat with what became of each. Nothing in the chat writes without an
Approve, so `refuseUnderAgent` stays the rule for the CLI and the chat adds no
path around it. Composer placeholder "Message Watchman…".

**Decision lines.** When the twin finishes a `watchman_items` row for an armed
session with a decision (not `parked` without choice) and the session's target
has a goal, it inserts one assistant message into the goal's Watchman
conversation (creating it if absent) with
`metadata = {watchman_item_id}`. The feed draws such a message as a one-line
event; a real choice (kind ask/review/permission/merge) gets OK / Correct…
wired to `WatchmanFeedbackQueries` (WATCHMAN-03 unchanged: precedents still come
only from the journal's OK). A failed insert logs and never fails the item.

**Side panel** (`PanelSplit`, dense rows, D6): Goal (target link) · progress bar
(criteria met/total · tasks merged/total) · Done when (verdict icons, each row
opens the criterion detail in the panel: verdict, why, evidence, history) ·
Decisions (new = unseen, ✓ = your OK; a row opens the decision detail with OK /
Correct… / In chat) · Plan (each task opens the task detail: stage, now,
review rounds, criteria it serves, changes) · Merging (Project ›) · Journal ›
(Inbox → Watchman filtered by session — a new `session` filter on
`WatchmanJournalQueries.nights`) · Report ›.

**A session armed without a goal** exists only from before this feature
(arming rows written by phase 2). No new path makes one: `watchman arm` without
`--hand-over-file` is refused when the session's target has no goal ("Hand over
needs a goal and a criterion"), and Undo restores the row Take back deleted,
so it brings back exactly what was there — a legacy goal-less arming included —
and never creates a new one. A legacy goal-less session keeps today's phase 2 look on both the Mac
and the phone — the strip's `◈ Watchman · since HH:MM ▾` button over the
terminal or workchat, today's `WorkchatView` on the phone — and its ▾ menu (the
◈ sheet on the phone) has Goal and criteria…, which opens the approved hand-over
sheet; its Save runs `HandOver` keeping the arming (creating the target when
absent, D2a), and from then on the session has the Watchman view. Until then:
no chat, no decision lines, no judge — exactly phase 2. No new screen.

**Take back** (menu) → `TakeBack`; the strip and pane return; a toast
"Session is yours · Undo" for 8 s; Undo runs `watchman arm --undo-take-back
--session N` (the phone: hub action `watchman_undo_take_back
{session_id, taken_at}`, `taken_at` sent back unchanged from the Take back's
result, so an Undo restores only the Take back it was offered for) →
`watchmangoal.UndoTakeBack`, which reads the copy Take back stored in
`watchman_takebacks` (scope, ref_id, armed_by, taken_at) and, in one
transaction, reinserts it with a new armed_at and deletes the copy — only if the
session has no arming row now; the instruction was kept. It is a restore, not a hand-over, so
the goal rule does not apply to it (a legacy goal-less session gets its arming
back as it was). It is refused, with the reason in the toast, when the
session finished, or more than 8 s plus a 30 s grace passed since `taken_at`
(or the copy is gone).

## 5. Judging and goal reached

**Triggers** set `watchman_goals.judge_due_at` (now + 2 min, so a burst of
triggers is one run; a later trigger never moves it later): a sub-target of the goal's target goes `done`; a
task's review round ends; the session's agent goes idle with no open task;
the owner edits the criteria. The twin's loop (`internal/watchmanact`, under
its pass lease) runs the goals whose `judge_due_at` has passed and whose target
has an armed session; a run clears `judge_due_at` in the same transaction as its
verdicts. The due time is in the database, so a restart loses nothing; no new
`watchman_items` kind (no CHECK rebuild).

**Judge.** One LLM call (the twin's tier and provider routing) per run, at most
12 runs per goal per day (`judge_runs`): over the cap the run waits for the next
day and the panel says "Judging paused until tomorrow"; a criteria edit by the
owner still runs once over the cap. Cost goes to the LLM ledger (below), so the
owner sees it next to the twin's own. One run with
the goal, the criteria, the merged commits and diffs stat, test results from
the gate logs, review verdicts and the session report. Output per criterion:
verdict, why, evidence refs. Refs are checked in Go (a commit that does not
exist, a test name not in the logs → the criterion stays `open`, "evidence not
found"). Written with the revision compare-and-set (§1). Cost goes to the LLM
usage ledger under `watchman.judge`.

**Goal reached** when every criterion is `met` and every task of the plan is
finished, where finished depends on `auto_merge`:
- `all` — the task is `done` (merged) or `dismissed`, and the umbrella (if any) is merged into the default branch;
- `umbrella` — the task is `done` or `dismissed`; the umbrella's PR into the default branch may stay open (the owner merges it);
- `off` — the task is `done` or `dismissed`, or `in_review` with an open PR whose review converged (the owner merges it).
A `blocked` or `snoozed` task is never finished: it keeps the goal open and the
panel shows it. A plan with no tasks counts as finished; the criteria then decide. Then,
in one transaction: delete the arming row (CAS on `armed_at`), set
`watchman_goals.reached_at`, insert the final report message (criteria with evidence,
what is left for the owner per `auto_merge`, "Finish session / New goal…")
into the Watchman chat; then a push notification. The session is not closed
(D12). The Mac pane stays on the Watchman chat with the strip back to
`[Watchman] [Workchat] …`.

A criterion judged `not_met` sends nothing by itself: the twin's existing
review/stall paths drive the agent. The judge's `why` is in the twin's context
for its next review decision on the session.

**Failures.** The judge call fails or times out → nothing written, the run is
retried: `judge_due_at` stays set and moves 2 min × `judge_failures` ahead; a successful run resets `judge_failures` to 0 and clears the banner; a third consecutive failure shows "Couldn't judge
· retry" on the panel. The daemon dies mid-run → nothing written (writes come
after the call, in one transaction). Owner Take back while judging → the
verdicts are still written (harmless), goal reached does not disarm a session
that is not armed and still posts the report. Two daemons cannot run the judge
at once: the twin's pass lease (#2593) covers it.

## 6. Progress

`watchmangoal.Progress` reads the goal's target subtree (the plan's tasks are
its sub-targets) and `target_status_history`:

- **Stage per task**: Plan (`todo`), Code (`in_progress`), Review (`in_review`),
  Merged (`done`); a review round = a span in `in_review`; a round that went
  back to `in_progress` is "sent back" (red). `blocked` keeps the last stage
  with a "Blocked" mark (amber); `snoozed` shows Plan with "Snoozed until …";
  `dismissed` leaves the plan list (and the totals).
- **Gate**: the mockup's Gate segment is dropped — no stored state says a gate
  is running or passed; the gate run counts as Review (spec approved, ask #2264).
- **Now**: the open tool call of the task's session while its agent works
  (`sessionfeed.LiveOf`, `Current`), with the time since the last status change.
  The session report's `Now` holds only target titles, so it is not the source.
  A waiting agent, an ended turn or an unreadable transcript leaves it empty; it
  never fails the read.
- **Session** doing it: the session bound to the sub-target.
- **Timeline**: status changes of the tasks, criterion events, Watchman items
  of the sessions, merges — today, newest first, at most 50.
- Header counters: criteria met/total, tasks merged/total, running sessions,
  review rounds today, decisions and the owner's corrections.

The Mac opens it from the bar or Plan › (a panel route `progress` that fills
the main area with ‹ Chat back); the phone as a pushed screen.

## 7. iPhone

The phone gets the mode over the hub (never `chat.sock`, as Tune):

- **Slice** `watchman_session` keyed by session id: armed, since, goal, criteria
  with verdicts and evidence, `Progress`, merging line. Published on change of
  `watchman_arming`, `watchman_goals`, `watchman_criteria`, the target subtree.
- **Actions**: `watchman_hand_over` (→ `HandOver`, origin `owner_phone`),
  `watchman_take_back`, `watchman_undo_take_back`, `watchman_goal_set`,
  `watchman_goal_draft` (all with the revision the phone read), and the Watchman chat through the Tune-style chat kinds
  on `context_type = 'watchman_goal'` (the session's target), with the Approve cards of D16.
- **Screens** (D13): a session opens in the Watchman view when armed (the chat
  with a status card on top: goal, bar, what each session is doing; tap →
  Progress); Progress; task; criterion; the ◈ button in the nav bar opens a
  sheet with Progress, Goal and criteria…, Instruction…, Journal, Take back; the
  hand-over sheet (from the session's ⋯ menu: "Hand to Watchman"); the goal
  reached message. An unarmed session keeps today's `WorkchatView`.

A hub action while the Mac is asleep is queued by the hub as other actions are;
the phone shows "Sent — waits for your Mac" until the slice confirms.

## 8. Guard tests and existing tests touched

Grep done for every file and function this spec changes.

| Test | Falls? | Fix |
|---|---|---|
| `TestWATCHMAN04_NothingActsOnUnarmedSession` (watchmanact/twin_test.go:320) | no — the judge reads armed goals only; goal reached removes arming, never adds it | add `TestWATCHMAN04_GoalReachedHandsBack` |
| `TestWATCHMAN06_NoActingImports` (watchman/guard_test.go:166) | no — the new code is in `internal/watchmangoal` | — |
| `TestWATCHMAN03_SourcesAreOwnerOnly` | no — decision lines in chat do not feed precedents; OK still writes `watchman_items.feedback` | extend to assert a chat OK lands in the journal row |
| `TestWATCHMAN01_*` | no — hard limits unchanged; goal reached never merges, it only reads the merge state | — |
| `cmd/watchman_arming_test.go`, `cmd/watchman_test.go`, `cmd/watchman_instruct_test.go` tests that arm a session or target without a goal | yes — `arm` without a goal is now refused | the fixtures set a goal first (`watchmangoal.Set`) or use `--hand-over-file`; the refusal gets its own test |
| `TestWatchmanArm_JSONKeysPinned` (cmd) | yes, if the arm JSON gains `goal` | update the pinned keys with the new key (additive) |
| `TestWatchmanInstruct_RefusedUnderAgent` and arm/disarm refusals | no | add the same for `goal set` |
| `TestProj14_*` (sessionreport) | no — `Progress` lives outside `sessionreport` and only reads | — |
| `TestProj12_BriefCarriesWatchmanLineWhileArmed` | no | — |
| `WatchmanArmingCopyTests.testSpecCopyIsVerbatim` (Swift) | yes — "Hand to Watchman" → "Watchman" | update the verbatim copy (owner-approved rename, ask #2250) |
| `DesignShots/WatchmanMockCopyTests` :59, :69; `WatchmanJournalViewModelTests` :70; `Core/WatchmanJournalCopyTests` :118 | yes — same label | same update |
| `WorkbenchSessionStripTests.testStripTogglesReadTerminalWorkchatReportReview` and the mode-button tests | unarmed: no; armed: the mode button disappears | new armed-strip tests; existing ones keep the unarmed strip |
| `WatchmanArmingTests` (45 tests) | the chip tests change to the button | update `testChipReadsLearningWhileTheWorkbenchLearns`, `testStripAndPanelArmWithoutOnly`; the CLI-call tests gain `--hand-over-file` |

New inventory entries (docs/inventory/watchman.md), each with its guard test:
- **WATCHMAN-07** — a criterion's verdict is written only by the judge, and an owner edit of its text resets it to `open` (`TestWATCHMAN07_OnlyJudgeWritesVerdicts`, `TestWATCHMAN07_EditResetsVerdict`).
- **WATCHMAN-08** — goal reached hands the session back and never merges or closes it (`TestWATCHMAN08_GoalReachedDisarmsOnly`).

## 9. Tests (each promise → a test)

| Promise | Test |
|---|---|
| Hand-over is one transaction; a failure writes nothing | `TestHandOver_AtomicOnFailure` (inject a failing instruction write) |
| A session without a target gets one from the goal | `TestHandOver_CreatesTargetForLooseSession` |
| `auto_merge` written only on the first hand-over | `TestHandOver_AutoMergeOnlyWhenNotSet` |
| Every write passes the revision; a stale one is refused; empty goal or criteria refused | `TestGoalSet_StaleRevisionRefused`, `TestGoalSet_EmptyRefused` |
| Draft for a session without a target | `TestDraft_SessionWithoutTarget` |
| Chat actions are proposals; only Approve writes | `TestWatchmanChatActions_PendingUntilApprove`, `TestWatchmanChatActions_StaleGoalCard` |
| One chat per goal; every armed session of the target opens it | `TestWatchmanChat_OneConversationPerGoal` |
| Unchanged criteria keep verdicts; changed ones reset | `TestGoalSet_KeepsVerdictOfUnchangedCriterion` |
| Judge CAS on revision | `TestJudge_OwnerEditMidRunWins` |
| Evidence refs are checked | `TestJudge_MissingEvidenceStaysOpen` |
| `arm` without a goal is refused; a legacy goal-less session keeps the phase 2 look, no decision lines, no judge; Goal and criteria… gives it a goal | `TestWatchmanArm_RefusedWithoutGoal`, `TestDecisionLine_SkippedWithoutGoal`, `TestHandOver_GoalForArmedGoallessSession`, `WorkbenchSessionStripTests.testLegacyGoallessKeepsPhase2Pane` |
| `reached_at` set by goal reached, cleared by an owner write | `TestGoalReached_SetsReachedAt`, `TestGoalSet_ClearsReachedAt` |
| Judge cap 12 a day; a success resets failures | `TestJudge_DailyCap`, `TestJudge_SuccessResetsFailures` |
| Judge failure writes nothing, third shows the banner | `TestJudge_FailureWritesNothing`, `TestJudge_ThirdFailureFlags` |
| Restart recovery re-queues judging | `TestJudge_DaemonStartRequeuesStaleGoals` |
| Goal reached per `auto_merge` (off with open converged PR, umbrella, all); dismissed tasks count, blocked keep it open | `TestGoalReached_AutoMergeOff`, `TestGoalReached_Umbrella`, `TestGoalReached_All`, `TestGoalReached_DismissedCountsBlockedHolds` |
| Goal reached: CAS on `armed_at`, report posted, no merge/close | `TestGoalReached_UndoRearmWins`, `TestWATCHMAN08_GoalReachedDisarmsOnly` |
| Decision lines land in the chat with the item id; a failed insert never fails the item | `TestDecisionLine_Inserted`, `TestDecisionLine_InsertFailureIgnored` |
| `GoalBoard` is one query | `TestGoalBoard_OneQuery` (query counter) |
| Progress stages and sent-back rounds | `TestProgress_StagesFromStatusHistory`, `TestProgress_SentBackRound` |
| Migration 00224 up/down | `TestMigration00224_UpDown` |
| Strip widths fixed; armed = one double button; menu items | `WorkbenchSessionStripTests.testArmedStripHasOneDoubleWatchmanButton`, `testStripGroupWidthConstant` |
| Armed pane shows only the Watchman view; ⌃` disabled; Take back restores the remembered mode | `WorkspaceLayoutTests.testArmedSessionPaneIsWatchman`, `testTakeBackRestoresMode` |
| Pane flips on an arming change made elsewhere | `WatchmanCenterTests.testArmingObservationFlipsPane` |
| Take back toast and Undo | `WatchmanArmingTests.testTakeBackUndoRearms`, `testUndoRefusalShown` |
| Undo restores the deleted row, also for a legacy goal-less session; refused when session finished / expired / already armed | `TestUndoTakeBack_RestoresGoallessLegacy`, `TestUndoTakeBack_Refusals`, `TestTakeBack_StoresCopyInSameTx`, `TestUpkeep_PrunesOldTakebacks` |
| Sheet: draft fills, failure leaves fields, late draft dropped | `WatchmanArmSheetTests.testDraftFills`, `testDraftFailureKeepsFields`, `testLateDraftDropped` |
| Journal session filter | `WatchmanJournalQueriesTests.testNightsFilterBySession` |
| Phone slice and actions | `TestWatchmanSessionSlice_*`, `TestHubWatchmanHandOver_*`; Kit `WatchmanSessionViewModelTests` |
| Shots | `make desktop-shots`: `watchman-view`, `strip-armed-double`, `hand-over-sheet-goal`, `progress`, `goal-reached`; phone `make mobile-shots` equivalents |

## Tasks (outline for the plan)

1. Migration 00224 + `internal/watchmangoal` Get/Set/HandOver/TakeBack/GoalBoard + CLI `goal`, `arm --hand-over-file`. (Go)
2. Drafting (`Draft`, `watchman goal draft`). (Go)
3. Judge + triggers + goal reached + decision lines in the Watchman chat. (Go)
4. `Progress` + `watchman progress`. (Go)
5. Watchman chat compose surface (`watchmangoal.Compose`, the three actions). (Go)
6. Strip tokens, double button, menu, pane `sessionWatchman`, arming observation, Take back toast. (Swift)
7. Hand-over sheet: goal, criteria, draft, merging line. (Swift)
8. Watchman view: chat + side panel + drill-ins + Progress screen + journal session filter. (Swift)
9. Hub slice and actions. (Go)
10. iPhone screens. (Kit + Mobile)
11. Inventory WATCHMAN-07/08, docs/features/watchman.md, the guide page. (docs)

Dependencies: 2–5 and 9 on 1; 6 on 1; 7 on 1, 2, 6; 8 on 3, 4, 5, 6; 10 on 9, 5; 11 last.
