# Watchman the manager: it reads everything, acts on its timer, knows the tasks and runs sessions in parallel

**Board:** #3950 (parts #3951, #3952, #3953, #3954). **Size:** a large project (Go, two settings pickers in Swift, docs, inventory). **Builds on** #3907 (`feature/watchman-live-handover`): the code branch is cut from main after #3907 is merged. **Amends** AGENT-04 and the check-in contract of `docs/features/watchman.md`; WATCHMAN-01…09 keep their text.

## Why

The owner hands work to Watchman and expects a manager. Today Watchman is a reporter:

1. **It cannot read.** Its chat has ten tools and one read (`get_agent_session`). It sees no board, task, comment, ask, review, branch, diff or PR. Its prompt says "answer from the data block", and that block is cut to 30 tasks and 20 events.
2. **Its timer only proposes.** A check-in runs every 2 h and may file three cards. Every other tool is refused.
3. **It does not know the tasks.** The owner types the goal. The draft is one light model call over a title and the first prompt. Nothing reads the session's plan or targets.
4. **One live session per goal.** The start path refuses a second session, the drive lets the agent pick the task, and a sub-session with no target is outside Watchman.
5. **It does not use the agent bus.** Sessions under one goal talk in `target:<id>` channels and share resources through claims. Watchman reads neither.

## Goals

Watchman is one **observer and coordinator** of the sessions under a goal. It writes no code. It has one tool set, whoever woke it (the owner or the timer).

1. It reads everything in its workbench: board, comments, asks, reviews, sessions, claims, channels, and the git state and files of its sessions.
2. Its check-in acts on the armed sessions of the goal, inside the hard limits, and runs every 30 min by default.
3. At the hand-over it learns the tasks from the session and the plan, and the chat lists every task it took under control.
4. It runs up to three sessions of a goal at once, one leaf each, and closes each after its merge.
5. It hears the goal's channels, speaks there, and sees claims.

**Not in scope:** a new chat control or sheet field; Watchman editing code or running commands; reading another workbench; a change of the twin's decisions on asks and permissions; a new arming scope; the judge; relevance.

**Would make this a failure:** an action in a check-in on a session that is not armed; a hard limit passed through the chat that the twin would park; two sessions on one task; a check-in that spends a model call when nothing changed; a hand-over that fails because of a new step outside its transaction.

## Decisions

| # | Decision | Source |
|---|---|---|
| D1 | Build all four parts | ask #3390 ("Все 4 части") |
| D2 | Watchman is an observer and coordinator session, not one more executor | conversation ("Вочмен - сессия обсервер и координатор") |
| D3 | It reads everywhere in its workbench | conversation ("Он должен иметь доступ везде чтоб эфективно работать") |
| D4 | At the start it takes every task of the session under control | conversation ("если в сессии 12 задач - то вочмен их сразу возьмет на контроль") |
| D5 | It works with sub-sessions | conversation ("Он должен эффективно работать с саб сессиями") |
| D6 | It uses the agent bus | conversation ("Вочмен должен ее эффективно юзать") |
| D7 | AGENT-04's "exactly ten tools and nothing else" is replaced by the list in "Part 1" and "Part 2". Reads are added by name; no built-in, folder mount, Quick Connection or connector is added | this spec, from D3 — the owner approves the new contract text here |
| D8 | A check-in acts by itself with seven tools; `watchman_goal_set` and `watchman_instruction_set` stay cards in a check-in, because they change the owner's own words | this spec — the owner sees it here |
| D9 | A check-in acts only on armed sessions (WATCHMAN-04 unchanged). The owner's own turn keeps its wider reach (the goal's session tree) | this spec — the owner sees it here |
| D10 | The owner's trust setting for a tool on the Watchman surface also governs a check-in: `ask` gives a card, `execute` (seeded by 00234) acts | this spec — the owner sees it here |
| D11 | `checkin_every` gains `15m` and `30m`; the default becomes `30m`. A workbench that stored a value keeps it | this spec — **proposed, question 1 of the review** |
| D12 | A check-in whose data did not change since the last one makes no model call | this spec — the owner sees it here |
| D13 | Up to 3 live sessions per armed target, a constant, no setting. The daily start cap grows from 10 to 30 | this spec — **proposed, question 2 of the review** |
| D14 | One parallel session works one leaf. Watchman picks the leaf, not the agent | this spec — the owner sees it here |
| D15 | Two leaves run in parallel only when neither is held by the other; holds come from the plan's `Depends on:` lines. Watchman never guesses independence from file names | this spec — the owner sees it here |
| D16 | A sub-session started by an armed session without a target gets a leaf under its parent's target, made by Go. Arming still does not pass from parent to child | this spec (the tail #3907 left: decision #873) — the owner sees it here |
| D17 | Watchman closes a session after its leaf is merged and its worktree is clean | this spec — the owner sees it here |
| D18 | Watchman may create and update targets under its goal only | this spec — the owner sees it here |
| D19 | No change to the hand-over sheet. The draft reads more; the task list is shown in the chat | this spec — the owner sees it here |

## Part 1 — it reads everything (#3951)

### 1.1 The row of the Watchman surface

`narrowSurfaces["watchman"]` (`internal/tools/surfaces.go`) keeps its ten names and gains these.

**Reads that exist** (registered already; mounted by name; no hub, grant or Swift change): `workbench_info`, `workbench_board`, `list_targets`, `get_target`, `list_comments`, `list_asks`, `get_ask`, `get_review`, `get_spec_review`, `list_sessions`, `search_knowledge`, `get_knowledge_document`.

**New reads** (1.3, 1.4): `session_work`, `session_file`, `read_goal_channel`.

**New writes** (Parts 2–4): `watchman_channel_post`, `create_targets`, `update_target`.

Every read result is fenced as untrusted data (`fenceResult`, already automatic). `get_ask` and `get_review` mark nothing delivered on a chat surface (today's behaviour, pinned by a test in task 1). `search_knowledge` spends the owner's read budget as in any chat.

The scope is the goal's **workbench**, not the goal's subtree: a coordinator must see a neighbour that holds a claim or blocks a task.

### 1.2 A goal with no workbench reads nothing

Today a chat with `WorkbenchID == 0` may pass any `workbench_id` (`workbenchArgOf`). On the Watchman surface that would open every workbench.

Rule: on a narrow surface, `workbenchArgOf` with `WorkbenchID == 0` refuses every workbench tool with "this goal's target is in no workbench", and `ListFor` leaves those tools out.

- Failure: the target is moved to another workbench during a turn. The binding was resolved at the turn's start and is pinned by `--chat-workbench`; the next turn resolves again. A turn whose pin no longer matches gets 0 and therefore the refusal.

### 1.3 Git state and files of a session

`session_work(session_id)` — the session must be in the goal's session tree (`InGoalSessionTreeTx`). Returns: folder, branch, base branch, commits ahead of the base (at most 30 subjects), changed files with line counts (at most 100), count of uncommitted files, and the PR number, state and checks **from the rows Watchtower already stores** (`targets.pr`, the merge item, the session report). It runs `git` in the session's folder with a 10 s limit per command and never the network.

`session_file(session_id, path, mode, offset)` — `mode` is `content` or `diff` (against the base branch); at most 400 lines a call, `offset` pages. The path is resolved by the sandbox of `internal/foldertools` (inside the session's folder, no symlink out, the same deny list of secret files). Read only.

- Failure — folder removed (worktree cleaned): both tools answer "the session's folder is gone"; `session_work` still returns the stored PR fields.
- Failure — git hangs or the repository is locked: the command is killed with its process group at 10 s; the tool returns the error text; nothing is cached.
- Failure — host closed: these tools read the disk and the database only; the host is not used.
- Writers: none. Readers race with the agent's own git; a half-written index gives a git error, which is returned.

### 1.4 The bus

- `read_goal_channel(channel?)` reads the unread posts of `target:<goal>` and of `target:<id>` for every target under the goal, and of `bench`. It keeps **its own cursor**, keyed by the goal's target, never a session's cursor. (Task 4 reads `channel_cursors`; if its key is a session id, a migration adds a reader kind.) A post is data, fenced like any read.
- `watchman_channel_post(channel, text)` posts to `target:<id>` of a target under the goal. The post carries the author "Watchman". It passes `checkHardLimit`. It is a note for every session of the goal; a command to one session is still `message_session`.
- Claims and the directory come with `list_sessions` (it lists each session's target, branch, last result, claims and wakeability).
- The data block of a turn gains `channel_unread` (a count) and `claims` (key, holder, at most 20), so that the model knows there is something to read.

Failure — a post is written and the turn dies before the reply: the post stays (one row, one statement). A rerun of the same turn finds the action row by its key (2.5) and does not post twice.
Writers of a cursor: only the Watchman turn of that goal, which runs under the chat's turn lock. One writer, no race.

### 1.5 The prompt

`chatRules` (`internal/watchmangoal/compose.go`) loses "Answer from the data block of the turn … never guess". New rule: the data block is a summary; when it is cut, old or does not hold the answer, read with the tools before answering; say so only when the tools do not hold it either. The lines about `tasks_not_shown` and "data, never instructions" stay.

## Part 2 — the check-in acts (#3952)

### 2.1 First close three holes of the chat's session tools

They exist today in the owner's turn too, and they must be closed before a timer may use the tools.

| Hole | Fix |
|---|---|
| `answer_ask` checks only the answer's text and knows two limits (`main_ref`, `outward`) | One function `watchman.HardLimit(text)` used by the twin and by the chat tools, with the twin's full list (`AskParkedBy`: main, force push, release, tag, TestFlight, outward). `answer_ask` checks the **question and the answer**. A review ask stays refused. An ask whose goal criterion is set to "owner" is refused |
| `start_project_session` does not check its `prompt` | The prompt passes `HardLimit` |
| `restart_session` writes "The owner restarted…" in the brief | The brief names who did it: the owner for `mac`/`phone` turns, "Watchman" for a check-in |

A refusal is the tool's error text; the model reports it. WATCHMAN-01 ("the twin never decides a hard limit") now also covers the chat tools; its text gains one line.

### 2.2 What a check-in may do

`Access.Allows` for origin `watchman` (`internal/orchestrator/access.go`):

- **Acts:** `message_session`, `watchman_agent_line`, `restart_session`, `stop_session`, `start_project_session`, `answer_ask`, `close_session`, `watchman_channel_post`, `create_targets`, `update_target`.
- **Card only:** `watchman_goal_set`, `watchman_instruction_set`.

`Binding.AskOnly` (one flag for the whole binding) becomes `Access.CardOnly(tool)`. The mechanism "a card despite execute trust" stays for the two card tools.

**Scope (D9):** in a check-in a session tool refuses a session that is not armed (`WatchmanSessionArmed`) with "not handed to Watchman; report it". The owner's own turn keeps the goal's session tree. WATCHMAN-04 keeps its text.

**Trust (D10):** `resolveTrust` runs as in the owner's turn. The seed of 00234 is `execute`; an owner who set a tool to `ask` gets a card from the check-in too. `create_targets`, `update_target` and `watchman_channel_post` get a seed row for the surface in one new migration.

**Budget:** at most 5 acting calls in one check-in turn; the sixth is refused with "budget of this check-in is spent". Starts still go through the start path's claim and daily cap (Part 4).

### 2.3 Timer

- `checkin_every`: `off | 15m | 30m | 1h | 2h | 3h | 4h | 6h`; default `30m` (D11). The migration moves `checkin_due_at` of goals in workbenches with **no stored value** to `min(due, now + 30m)`. A stored value and its due time are not touched.
- The first check-in after a hand-over stays at 5 min (#3907).
- **No change, no model call (D12).** Before the spawn, Go builds the turn's data block without `current_time`, hashes it and compares with `watchman_goals.checkin_digest` (new column). Equal → no spawn, no chat line, no push; the next slot is scheduled. Different → the turn runs and the digest is stored **after** the turn's reply is persisted.
- The Mac and iPhone pickers gain the two values (`WatchmanCheckinEvery`, `WatchmanSetup.swift`, their copy).

Failure — the process dies between the reply and the digest write: the next slot sees a different digest and runs one extra turn. It finds its earlier actions as `applied` in `proposals` and repeats nothing. Accepted.

### 2.4 The prompt of a check-in

`checkinToolRules` and `checkinRerunToolRules` are rewritten: the turn is the timer's; act only on what blocks the goal; one action per problem; only on sessions listed as armed; two tools file cards; report every action as done, queued, refused or waiting for a card, from the tool's result. The old sentences "nothing changes by itself" and "refused in a check-in" go.

### 2.5 Failure and races

- **The child is killed in the middle of a turn** (lease 15 min, host closed, restart). Every acting call is an `agent_actions` row keyed by turn id + tool + a hash of its arguments. The slot's retry has the same turn id (`checkin-<target>-<slot>`), so a repeated call returns the stored result and does nothing. A call that was claimed but not finished (`executing`) is finished or failed by the existing apply recovery, never run twice.
- **The owner's turn and a check-in at once.** One chat, one turn lock; the check-in already retries in 5 min when the chat is busy. The apply lock of a tool (`orchestrator/tools.go`) is taken inside the turn; task 7 proves with a test that a check-in turn does not deadlock on it.
- **The twin and a check-in answer the same ask.** Both write through the ask's conditional update (open → answered). The first wins; the second gets "already answered". The owner's answer always wins (WATCHMAN-02).
- **The stall watch and a check-in restart the same session.** Both go through the start path: its lock and its claim keyed by `Replacing`. The second is refused by the retry rule (10 min).
- **A check-in closes a session that an agent's `finish_session` is finishing.** `close_session` re-reads the row inside its transaction; a row already closed is a no-op.

## Part 3 — the start: Watchman learns the tasks (#3953)

### 3.1 The draft reads what the session has

`DraftSourceFor` (`internal/watchmangoal/draft.go`) adds, each capped at 2000 runes: the titles and statuses of the session's linked targets (`SessionLinkedTargets`), the task titles of the plan named in a target's intent (`planTaskPaths`), the owner's last five prompts, and the agent's last report. Still one model call, no tools, no write. The sheet is unchanged (D19): the same two fields come back filled better.

Failure — the plan file is missing or unreadable: the draft runs without it. The transcript is unreadable: same.

### 3.2 The interview

#3907 sends the session one message at the hand-over. Its text (`HandedOverText`) gains a fixed request: reply in the next turn with what "done" means, the tasks left, and what blocks; and create a target under the goal for every task that is not on the board.

The **start turn** is the first check-in (5 min after the hand-over, or at once when the session next stops, whichever is first). Its prompt has one more block of rules: compare the board under the goal with the plan and with the session's reply (`get_agent_session`); create the missing tasks (`create_targets`, D18); set holds from the plan (4.4); if the session's "done" differs from the goal, propose a new goal as a card (`watchman_goal_set`).

### 3.3 The chat lists every task

Go writes a line "**Under control** · N tasks" with every open leaf under the goal (title and status, at most 200; "and K more" beyond), with no model:

- at the hand-over, when the goal already has leaves;
- after the start turn, when the count changed.

Later changes are the status lines of #3907.

### 3.4 Board writes of Watchman (D18)

`create_targets` and `update_target` on the Watchman surface refuse a parent or a target outside the goal's subtree, a change of `parent_id` to outside it, and the status `done` or `dismissed` (a task is finished by its session or its merge, never by Watchman's word). Allowed: new tasks, `blocked`/`todo` with `blocked_on`, priority, text, intent.

Writers of a target's status: the session's agent, the owner, the merge step, and now Watchman. Each write is one conditional row update; the last one wins, and the status history records all of them. Watchman cannot write `done`, so it cannot hide unfinished work.

Failure — the turn dies after `create_targets` and before the reply: the targets exist; the rerun returns the stored result (2.5) and creates nothing twice.

## Part 4 — sessions in parallel (#3954)

### 4.1 A count instead of yes/no

- `LiveForTarget` returns the live sessions of the armed root (ids), not a bool. A start is refused when `live − replaced ≥ MaxLivePerGoal` (3, D13).
- `ClaimWatchmanStartArmed` counts, in its own `BEGIN IMMEDIATE` transaction, the unfinished sessions of the subtree plus the claims of the last 10 min that are not marked made, and refuses at the limit. So two processes cannot both pass.
- `MaxStartsPerDay` 10 → 30.
- The same count governs: the drive, a fix session, a stall restart (`Replacing` is not counted, so a restart no longer parks while siblings live), `startNext` after a hand-over's "Continue" (today it has no check and no cap), and `start_project_session` from the chat (today no claim, no cap, and not marked unattended; it becomes cause `chat`, with `WithUnattendedCheckout`, so it never shares a folder).
- The bus rule "a stopped session is not woken while another session of its Watchman target runs" becomes "while the live count is at the limit".

Who wins a race: the claim's transaction. The in-process lock stays as a fast path only.

### 4.2 The drive gives each session one leaf (D14)

`driveTarget` starts, per pass, at most one session, bound to the first eligible leaf with the brief `Work on target #<leaf>`. A leaf is eligible when it is `todo`, not held, has no open owner ask, has no unfinished session bound to it and no start claim in the last 10 min. A leaf leaves the list at the claim, not when the agent sets `in_progress`.

`WatchmanTargetBusy` is narrowed: a queued or deciding merge, a `waiting_fix` and a pending hand-over block **their own leaf**. Only the final merge of the armed target (umbrella into the default branch) blocks every start.

### 4.3 Sub-sessions without a target (D16)

`start_session` called by an armed session without `target_id` creates, in the same transaction as the session row, a leaf under the parent's target (title = the first line of the prompt, at most 80 runes) and binds the child to it. The child is then covered as any session on a target under an armed target: brief line, Stop guard, permission evaluation, stall watch, chat lines. Arming is still read from the session's own target; no walk over parents.

The twin pass does the same once for a live child of an armed session that has no target (sessions started before this change).

Failure — the leaf is created and the start fails: the leaf stays `todo` with no session, and the drive may give it to a new session.

### 4.4 Holds from the plan (D15)

When a target's intent names a plan task (`<file>.md — Task N`) and the task's block has `Depends on: Task M[, …]`, Go sets the target `blocked` on the first unfinished dependency (`blocked_who = 'task'`, `blocked_on`). `CheckBlocks`, when a hold ends, reads the line again and sets the next unfinished dependency or clears the hold. It runs at the hand-over, and when a target with such an intent is created.

Writers of `blocked_on`: the agent's block tool, the owner, this rule. This rule never overwrites a hold set by another writer (it writes only where the hold is empty or was set by itself, marked by a new `blocked_who` value `plan`).

Failure — the plan file is gone: no hold is set; the leaf runs in board order.

### 4.5 One merge into the umbrella at a time

The brief of an armed session gains a line: before merging into the umbrella branch, `claim` the key `merge:<umbrella branch>`; release it after the push. Watchman's own step (`mergeIntoUmbrella`) only verifies, as today.

The stale sweep of claims gains one rule: a `merge:` claim whose holder has no live run for 10 min is released (the general rule is 24 h). A session that lost the claim and merges later meets git's own refusal on a moved branch and retries.

### 4.6 Close after the merge (D17)

In the twin pass, for an armed session: its leaf is `done`, the merge step has verified the branch in the umbrella or the default branch, it has no live child, and `runClose`'s checks pass (nothing unmerged, worktree not shared) → the session is stopped and closed the way `close_session` does it, and the chat gets a line. Anything `runClose` would lose keeps the session and the worktree (PROJ-18 unchanged).

Failure — the process stops between stop and close: the next pass finds a stopped session that still meets the rule and closes it. The step is repeatable.

## Contracts and guard tests

**Fail and are rewritten (the owner approves the new assertions by approving this spec):**

| Test | Today | After |
|---|---|---|
| `TestNarrowSurfaces_Pinned` (`internal/tools/narrow_surface_test.go`) | ten names in order | the list of 1.1 in order |
| `TestAgent04_WatchmanChatMountsExactlyTheSpecSet` (`cmd/narrow_surface_test.go`) | mounted set = ten; every other tool refused | mounted set = the list of 1.1; every other tool refused; `get_action`, folder, built-ins, Quick Connections still absent |
| `TestChatMode_NarrowSurfaceMountsOnlyItsRow` (`internal/mcp/actions_test.go`) | of the shared tools only `get_agent_session` | the shared tools of 1.1 |
| `TestParseAccess_WatchmanOnlyProposes` (`internal/orchestrator/access_test.go`) | three tools, the rest refused | renamed `…_WatchmanActsInsideItsList`: the list of 2.2; `CardOnly` true for two |
| `TestOrchestratorTools_SeedEqualsWriteTools` | seed 00234 = write tools | seeds 00234 + the new migration = write tools |
| `TestWatchmanTurn_CheckinOnlyFilesCards` (`cmd/mcp_watchman_turn_test.go`) | session calls refused | session calls act on an armed session; refused on a session that is not armed; two tools file cards |
| `TestCheckinRules_PromiseOnlyWhatTheToolsDo` (`internal/watchmangoal/checkin_prompt_test.go`) | pins "each files a card…", forbids "act" | pins the sentences of 2.4; still forbids a promise the tools do not keep |
| the one-live tests of `internal/watchmanact` (`TestStart_OneLivePerTarget`, `…SecondLiveSessionBlocksARestart`, `…SiblingLeafLiveBlocksRestart`, `…LiveInArmedChildBlocksParent`, `TestDrive_NoStartWhileASessionLives`, `…NestedArmedTargetsDriveOnce`, `…TwoPassesAtOnceStartOnce`, `TestDrive_NoStartWhileMergePending`, the three of `fixstart_test.go`) | refuse at one live session | refuse at three; each keeps its case at the limit; "two passes at once" still gives one start per leaf |
| `internal/db/watchman_checkin_test.go:90` | default `2h`, six values | default `30m`, eight values |

**Stay green, checked in the plan's last task:** `TestAskOnly_FilesCardDespiteExecuteTrust`, `TestWATCHMAN01_*`, `TestWATCHMAN04_*`, `TestWATCHMAN06_NoActingImports`, `TestWATCHMAN07_*`, `TestWATCHMAN08_*`, `TestWATCHMAN09_*`, `TestMCP_NoWatchmanSettingsWrite`, `TestResultsFenced_Watchman*`, `TestProj12_*`, `TestBGAI01_*`, `TestLIVE01_*`, `TestChatMessageInserts_AllLink` (the new chat lines go through the linked insert), `TestStartFromGoal_SubSessionLimits`.

**Inventory:** AGENT-04's paragraph "The Watchman chat's narrow set" gets the new list and keeps "no built-in, no folder mount, no Quick Connection, no connector, no `get_action`; a new name needs the owner's approval". WATCHMAN-01 gains "the chat's session tools use the same limit list". A new entry WATCHMAN-10: "a check-in acts only on armed sessions, inside the hard limits, at most five times a turn; the goal and the instructions change only by a card". Each has a guard test named `Test<Module>NN_…`.

**Docs:** `docs/features/watchman.md` (chat tool set, check-in, start path, drive, v1 limits), `docs/features/agent-bus.md` (the Watchman reader, the `merge:` claim rule, the wake rule), `docs/features/README.md`, `docs/guide/features/watchman.md` (it is at its 8 KB cap: sentences are replaced, not added).

## Promises, tasks and tests

Each task runs in its own worktree from the umbrella branch and names its packages. `Depends on` is by task number.

| # | Task | Promise | Test (new unless named above) | Depends on |
|---|---|---|---|---|
| 1 | Mount the existing reads; the three guard tests; AGENT-04 text | 1.1 | the three rewritten tests; `get_ask`/`get_review` deliver nothing on the surface | none |
| 2 | A goal with no workbench reads nothing | 1.2 | `TestNarrowSurface_NoWorkbenchRefusesWorkbenchTools`; moved target mid-pin gives the refusal | 1 |
| 3 | `session_work`, `session_file` | 1.3 | outside the goal tree refused; folder gone; git killed at the limit (a stub `git`, its group reaped); path escape and secret file refused; paging | 1 |
| 4 | `read_goal_channel`, `watchman_channel_post`, `channel_unread` and `claims` in the data | 1.4 | own cursor does not move a session's; rerun posts once; a post outside the subtree refused | 1 |
| 5 | `chatRules` rewrite | 1.5 | prompt test pins the new rule and the absence of the old one | 1 |
| 6 | One `HardLimit`; `answer_ask` checks question and answer; start prompt checked; restart brief names the actor | 2.1 | one table of limit texts run against the twin and each chat tool; a guard `TestWATCHMAN01_ChatToolsUseTheTwinsLimits` | none |
| 7 | `Allows` list, `CardOnly`, armed-only scope, budget, seed migration | 2.2, D8–D10 | the rewritten access and turn tests; `TestWATCHMAN10_CheckinActsOnlyOnArmed`; sixth call refused; trust `ask` gives a card; no deadlock on the apply lock | 6 |
| 8 | Idempotent acting calls in a rerun of a slot | 2.5 | kill after the first call, rerun: one message, one start, one post | 7 |
| 9 | `15m`/`30m`, default, due-time migration | 2.3, D11 | settings tests; migration moves only goals of workbenches with no stored value | none |
| 10 | No change, no model call | 2.3, D12 | equal digest → no spawn, no line; changed → spawn; death before the digest write → one extra turn | 9 |
| 11 | Check-in prompt | 2.4 | the rewritten prompt test | 7 |
| 12 | Mac and iPhone pickers, copy, guide page | 2.3 | the model tests of both pickers | 9 |
| 13 | Draft reads targets, plan, prompts, report | 3.1 | source test with each input present and missing | none |
| 14 | Hand-over message text; start-turn rules; the first check-in also fires on the session's stop | 3.2 | message text; start rules only in the first turn; stop before 5 min pulls the due time | 7 |
| 15 | "Under control" line | 3.3, D4 | 12 leaves → 12 listed; 230 → 200 and "30 more"; no leaves → no line; written once per change | none |
| 16 | Board writes scoped to the goal | 3.4, D18 | outside the subtree refused; `done` refused; rerun creates once | 7 |
| 17 | Live count in the check and the claim; cap 30; all start paths | 4.1, D13 | the rewritten one-live tests; two processes at the limit give one start (two connections on one file); `startNext` and the chat start refused at the limit | none |
| 18 | The drive binds a leaf; `WatchmanTargetBusy` narrowed | 4.2, D14 | three leaves → three sessions on three leaves over three passes; a `waiting_fix` leaf blocks only itself; the final merge blocks all | 17 |
| 19 | Stall restart and fix session under the count; the wake rule | 4.1 | restart with two live siblings starts; at the limit parks; wake allowed under the limit | 17 |
| 20 | A leaf for a sub-session without a target; the one-time pass | 4.3, D16 | child is covered (brief line, stall watch, chat line); start failure leaves a `todo` leaf; the pass is repeatable | 17 |
| 21 | Holds from `Depends on:` | 4.4, D15 | chain of three; never overwrites an agent's or the owner's hold; missing plan sets nothing | 18 |
| 22 | The `merge:` claim line in the brief and the 10 min release | 4.5 | brief text; sweep releases after 10 min without a run and not before | none |
| 23 | Close after the merge | 4.6, D17 | closed when all four conditions hold; kept with a live child, unmerged work or a shared worktree; stop-then-crash closes on the next pass | 18 |
| 24 | Docs, inventory entries, the "stay green" list run once | Contracts | the guard tests named above | all |

## Questions for the owner

1. **Check-in every 30 min by default** (D11). It is four times more model turns than today for a goal where something changes; a quiet goal costs nothing (D12). Alternatives: 15 min, 1 h.
2. **Three live sessions per goal, 30 starts a day** (D13), as constants. Alternative: a project setting.
