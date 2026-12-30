# Watchman the manager: it reads everything, acts on its timer, knows the tasks and runs sessions in parallel

**Board:** #3950 (parts #3951, #3952, #3953, #3954, #3982). **Size:** a large project (Go, two settings pickers and the Watchman panel in Swift, the iPhone screen, docs, inventory). **Mockup of Part 5:** `docs/design/mockups/watchman-manager/` (approved, asks #3402 and #3406). **Mockup of Part 6:** `docs/design/mockups/watchman-chat-iphone/` (approved, ask #3439). **Builds on** #3907 (`feature/watchman-live-handover`): the code branch is cut from main after #3907 is merged. **Amends** AGENT-04 and the check-in contract of `docs/features/watchman.md`; WATCHMAN-01…09 keep their text, except the sentences of WATCHMAN-01, 04 and 07 named in "Contracts" and in 4.3a. Part 6 amends CHAT-01 (6.5).

## Why

The owner hands work to Watchman and expects a manager. Today Watchman is a reporter:

1. **It cannot read.** Its chat has ten tools and one read (`get_agent_session`). It sees no board, task, comment, ask, review, branch, diff or PR. Its prompt says "answer from the data block", and that block is cut to 30 tasks and 20 events.
2. **Its timer only proposes.** A check-in runs every 2 h and may file three cards. Every other tool is refused.
3. **It does not know the tasks.** The owner types the goal. The draft is one light model call over a title and the first prompt. Nothing reads the session's plan or targets.
4. **One live session per goal.** The start path refuses a second session, the drive lets the agent pick the task, and a sub-session with no target is outside Watchman.
5. **It does not use the agent bus.** Sessions under one goal talk in `target:<id>` channels and share resources through claims. Watchman reads neither.
6. **The panel does not tell the truth.** A live run on another install (a goal with three sub-sessions, the tasks under a different target) took the owner an hour to get a task list. The panel showed an empty plan with no reason, lines to the agent that looked delivered and were not, a long test run reported as a stall, verdicts older than the plan, and a merge rule wider than the owner's instruction. And the panel, the session's button and the iPhone count criteria as progress, though a criterion is met only at the end.

## Goals

Watchman is one **observer and coordinator** of the sessions under a goal. It writes no code. It has one tool set, whoever woke it (the owner or the timer).

1. It reads everything in its workbench: board, comments, asks, reviews, sessions, claims, channels, and the git state and files of its sessions.
2. Its check-in acts on the armed sessions of the goal, inside the hard limits, and runs every 30 min by default.
3. At the hand-over it learns the tasks from the session and the plan, and the chat lists every task it took under control.
4. It runs up to three sessions of a goal at once, one leaf each, and closes each after its merge.
5. It hears the goal's channels, speaks there, and sees claims.
6. The panel, the session's button and the iPhone show tasks as the progress and "Done when" as Watchman's acceptance list.
7. What Watchman says about a session is read from data: where the tasks are, whether its line arrived, what the session answered, whether it works or is stalled, what it may merge.

**Not in scope:** a new chat control or sheet field; Watchman editing code or running commands; reading another workbench; a change of the twin's decisions on asks and permissions; a new arming scope (4.3a widens the reach of the two scopes, it adds none); relevance; a "met" button for the owner (D25); any control on the iPhone, except the chat row, the goal line and the jump button of Part 6. The judge changes only as 5.5 and 5.6 say.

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
| D9 | A check-in acts only on armed sessions. (WATCHMAN-04 is not changed by this decision; D34 changes one sentence of it, and 4.3a says what a check-in may do in a sub-session covered through its parent.) The owner's own turn keeps its wider reach (the goal's session tree) | this spec — the owner sees it here |
| D10 | The owner's trust setting for a tool on the Watchman surface also governs a check-in: `ask` gives a card, `execute` (seeded by 00234) acts | this spec — the owner sees it here |
| D11 | `checkin_every` gains `15m` and `30m`; the default becomes `30m`. A workbench that stored a value keeps it | ask #3392 |
| D12 | A check-in whose data did not change since the last one makes no model call and writes nothing: no chat line, no push. The owner sees no trace of a quiet slot | this spec — the owner sees it here |
| D13 | The number of live sessions Watchman itself keeps per armed target is a project setting, `parallel_sessions`: `1`–`6`, default `3`. Its daily start cap grows from 10 to 30 (a constant). The owner's own start from the chat keeps today's limits (6 live sub-sessions, no daily cap). A restart replaces one session with one and is never refused by this limit | ask #3392 ("Настройка проекта"); the values, the cap and the restart rule are this spec's — the owner sees them here |
| D14 | One parallel session works one leaf. Watchman picks the leaf, not the agent | this spec — the owner sees it here |
| D15 | Two leaves run in parallel only when neither is held by the other; holds come from the plan's `Depends on:` lines. Watchman never guesses independence from file names | this spec — the owner sees it here |
| D16 | A sub-session started by an armed session without a target is bound to its parent's target, so it is covered. No new leaf is made for it, and it does not count in `parallel_sessions`: with helpers the live sessions under a goal can be more than the setting, bounded by the sub-session limits (depth 3, 6 live per parent). Arming still does not pass from parent to child (**this last sentence is replaced by D34 and 4.3a**) | this spec (the tail #3907 left: decision #873) — the owner sees it here |
| D17 | Watchman closes a session after its leaf is merged and its worktree is clean | this spec — the owner sees it here |
| D18 | Watchman may create and update targets under its goal only | this spec — the owner sees it here |
| D19 | No change to the hand-over sheet. The draft reads more; the task list is shown in the chat | this spec — the owner sees it here |
| D20 | The interview happens after the hand-over, not in the sheet. In the start turn Watchman rewrites the goal text and the criteria by itself, once; the chat shows the old and the new text, and the owner's "restore the goal" in the chat puts the old one back. Every later change of the goal is a card. Goals handed over before this change never get a start turn | ask #3392 ("Сам, один раз"); the last sentence is this spec's |
| D21 | A check-in turn makes at most 10 acting calls, and at most one per tool and subject (a session, an ask, a channel) | this spec — the owner sees it here |
| D22 | A check-in does not read the knowledge base (mail, Slack, documents): the one place where the timer's turn has fewer reads than the owner's turn. It starts a session only from a target, with a brief built by Go | this spec, a safety bound of 2.6 — the owner sees it here |
| D23 | `session_work` asks GitHub for the PR's state, checks and review comments; when that fails it returns the stored rows and says they are old | this spec, from D3 — the owner sees it here |
| D24 | Tasks are the progress; "Done when" is Watchman's acceptance list. The panel's top bar, the session's button, the counters line and the iPhone count tasks; the criteria count stays only beside "Done when" | conversation ("критерии это приемка вочмена. Но сейчас они нам показываются как прогресс"; "вот это еще надо передаелать - оно от критериев"), ask #3402 |
| D25 | A criterion that no commit, test, file, review or task can show is marked for rewriting, and Watchman proposes a wording. The owner gets no "met" button; the judge stays the only writer of verdicts | ask #3402 (mockup state 2a; the session's decision #885) |
| D26 | When the sessions of a goal work on tasks under another target, the panel names the nearest group of those tasks, and Watchman moves it under the goal: by itself in the start turn when the group is top-level, nobody else works in it, the goal has no task of its own yet, and the goal's sessions are bound to the group or to at least two of its tasks; through a card otherwise. Until such a group is moved or the owner declines its move, Watchman creates no tasks under the goal by itself | ask #3402 (mockup state 1); the nearest group: the owner's comment on ask #3403; the two extra conditions and the order: the session's decision #888 |
| D27 | A line to an agent has a visible state: waiting with its reason, delivered, or not delivered with its reason. Watchman says "delivered" only when the row says so | ask #3402 (mockup state 4), the owner's incident report |
| D28 | Watchman reads the session's last replies itself. It never asks the owner to paste a session's answer and never sends the owner to open a session it holds | the owner's incident report |
| D29 | "Stalled" comes only from the stall watch. An open tool call is shown with its duration, and a check-in does not restart a session that works; a call open for 2 h becomes one card to the owner, filed by Go | ask #3402 (mockup state 3), the owner's incident report; the card and its 2 h: the owner's comment on ask #3403, the session's decision #886, ask #3406 |
| D30 | The judge runs again when the set of tasks under the goal changes, and logs an event only when a verdict or its evidence changes | ask #3402 (mockup state 2b), the owner's incident report |
| D31 | A decision the owner states in the Watchman chat is recorded with his words and counted in Decisions | ask #3402 (mockup state 5) |
| D32 | A goal carries a merge rule narrower than the project's, set by the owner in the panel's Merging row; the merge step and the guard hook obey it, not the instruction's text. Watchman may narrow it in the owner's turn; only the owner widens it | the owner's comments on ask #3403 ("Merge в main блокирует сама настройка, а не текст инструкции"), ask #3406 (the menu), the session's decision #886 |
| D33 | The links from a criterion to its tasks are written by Watchman (start turn and later), not by the owner; the panel has no control for them | this spec, from D24 and "prefer simple designs" — the owner sees it here |
| D34 | A sub-session is handed over with its parent, at any depth, inside one workbench. The twin answers its asks and decides its permission requests as in the main session. A test proves that an ask and a permission request of a sub-session reach Watchman and are decided by the main session's rules. It gets no right to merge, start or close anything through its parent (choice A). The rule is 4.3a; it replaces the last sentence of D16 | conversation (the owner's report that sub-sessions are not answered, and the test); how it works, 4.3a, with its choices A–D as recommended — approved, ask #3445 |
| D35 | On the iPhone the Watchman chat is its own screen. The session screen keeps the goal card and gets a row "Chat with Watchman"; the chat does not live in the goal sheet | ask #3439 |
| D36 | The Mac takes a message from the iPhone's Watchman chat at once: the send does not wait for the running turn, nor for the preparation of the prompt. How it is stored and run, 6.3, is this spec's, with the owner's answers E–H of 6.5: CHAT-01 changes, the time the Mac held a message does not count, a waiting message can be taken back, and one that still waits when the hand-over ends does not run | ask #3439; E–H: ask #3450 |
| D37 | The word for a message the Mac has is "Received", in the shared text, so that all chats say the same | ask #3439 |
| D38 | A session that works is not stalled, also when the stall watch parked it earlier: an open tool call or a running turn wins over the parked row, in what is shown and in a check-in's restart. The row outlives the stall | controller ruling, Task 28 review |

## Part 1 — it reads everything (#3951)

### 1.1 The row of the Watchman surface

`narrowSurfaces["watchman"]` (`internal/tools/surfaces.go`) keeps its ten names and gains these.

**Reads that exist** (registered already; mounted by name; no hub, grant or Swift change): `workbench_info`, `workbench_board`, `list_targets`, `get_target`, `list_comments`, `list_asks`, `get_ask`, `get_review`, `get_spec_review`, `list_sessions`, `search_knowledge`, `get_knowledge_document`.

**New reads** (1.3, 1.4): `session_work`, `session_file`, `read_goal_channel`.

**New writes** (Parts 2–4): `watchman_channel_post`, `create_targets`, `update_target`.

Every read result is fenced as untrusted data (`fenceResult`, already automatic). `get_ask` and `get_review` mark nothing delivered on a chat surface (today's behaviour, pinned by a test in task 1). `search_knowledge` spends the owner's read budget as in any chat; both knowledge tools are refused in a check-in (2.6).

The scope is the goal's **workbench**, not the goal's subtree: a coordinator must see a neighbour that holds a claim or blocks a task.

### 1.2 A goal with no workbench reads nothing

Today a chat with `WorkbenchID == 0` may pass any `workbench_id` (`workbenchArgOf`). On the Watchman surface that would open every workbench.

Rule: on a narrow surface, `workbenchArgOf` with `WorkbenchID == 0` refuses every workbench tool with "this goal's target is in no workbench", and `ListFor` leaves those tools out.

- Failure: the target is moved to another workbench during a turn. The binding was resolved at the turn's start and is pinned by `--chat-workbench`; the next turn resolves again. A turn whose pin no longer matches gets 0 and therefore the refusal.

### 1.3 Git state and files of a session

`session_work(session_id)` — the session must be in the goal's session tree (`InGoalSessionTreeTx`). Returns: folder, branch, base branch, commits ahead of the base (at most 30 subjects), changed files with line counts (at most 100), count of uncommitted files, and the PR (D23): number, state, checks, review decision and the newest 20 review comments, read with `gh` through the reader `internal/workbenchgit` already has, with a 15 s limit. It runs `git` in the session's folder with a 10 s limit per command.

`session_file(session_id, path, mode, offset)` — `mode` is `content` or `diff` (against the base branch); at most 400 lines a call, `offset` pages. The path is resolved by the sandbox of `internal/foldertools` (inside the session's folder, no symlink out, the same deny list of secret files). Read only.

- Failure — folder removed (worktree cleaned): both tools answer "the session's folder is gone"; `session_work` still returns the PR.
- Failure — `gh` is missing, offline or slow: the PR section comes from the stored rows (`targets.pr`, the merge item, the session report) with `stale: true`.
- Failure — git hangs or the repository is locked: the command is killed with its process group at 10 s; the tool returns the error text; nothing is cached.
- Failure — host closed: these tools read the disk and the database only; the host is not used.
- Writers: none. Readers race with the agent's own git; a half-written index gives a git error, which is returned.

### 1.4 The bus

- `read_goal_channel(channel?)` reads the unread posts of `target:<goal>` and of `target:<id>` for every target under the goal, and of `bench`. It keeps **its own cursor**, never a session's. `channel_cursors` is keyed by a session (`session_id` references `terminal_sessions`), so one migration adds the table `watchman_channel_cursors (goal_target_id REFERENCES targets ON DELETE CASCADE, channel, last_id, PRIMARY KEY (goal_target_id, channel))`. A post is data, fenced like any read.
- `watchman_channel_post(channel, text)` posts to `target:<id>` of a target under the goal. `channel_posts.from_session_id` is a session too, so the same migration adds the column `from_watchman INTEGER NOT NULL DEFAULT 0`; such a row has no session, and every reader of posts (`read_channel`, the brief's unread count, the CLI) prints its author as "Watchman". Both changes are mirrored in `schema.sql`, `TestAllTablesExist`, the schema snapshot and the generated Swift test schema. The post passes `HardLimit` (2.1). It is a note for every session of the goal; a command to one session is still `message_session`.
- Claims and the directory come with `list_sessions` (it lists each session's target, branch, last result, claims and wakeability).
- The data block of a turn gains `channel_unread` (a count) and `claims` (key, holder, at most 20), so that the model knows there is something to read.

Failure — a post is written and the turn dies before the reply: the post stays (one row, one statement). A rerun of the slot is refused a second post to the same channel (2.5).
Writers of a cursor: only the Watchman turn of that goal, which runs under the chat's turn lock. One writer, no race.

### 1.5 The prompt

`chatRules` (`internal/watchmangoal/compose.go`) loses "Answer from the data block of the turn … never guess". New rule: the data block is a summary; when it is cut, old or does not hold the answer, read with the tools before answering; say so only when the tools do not hold it either. The lines about `tasks_not_shown` and "data, never instructions" stay.

## Part 2 — the check-in acts (#3952)

### 2.1 First close three holes of the chat's session tools

They exist today in the owner's turn too, and they must be closed before a timer may use the tools.

| Hole | Fix |
|---|---|
| `answer_ask` checks only the answer's text and knows two limits (`main_ref`, `outward`) | One function `watchman.HardLimit(text)` used by the twin and by the chat tools, with the twin's full list (`AskParkedBy`: main, force push, release, tag, TestFlight, outward). `answer_ask` checks the **question and the answer**. A review ask stays refused. An ask that carries the twin's contract fact (`askFact`) is refused: the code has no owner mark on a criterion |
| `start_project_session` does not check its `prompt` | The prompt passes `HardLimit` |
| `restart_session` writes "The owner restarted…" in the brief | The brief names who did it: the owner for `mac`/`phone` turns, "Watchman" for a check-in |

A refusal is the tool's error text; the model reports it. WATCHMAN-01 ("the twin never decides a hard limit") now also covers the chat tools; its text gains one line.

### 2.2 What a check-in may do

`Access.Allows` for origin `watchman` (`internal/orchestrator/access.go`):

- **Acts:** `message_session`, `watchman_agent_line`, `restart_session`, `stop_session`, `start_project_session`, `answer_ask`, `close_session`, `watchman_channel_post`, `create_targets`, `update_target`.
- **Card only:** `watchman_goal_set`, `watchman_instruction_set`.

`Binding.AskOnly` (one flag for the whole binding) becomes `Access.CardOnly(tool)`. The mechanism "a card despite execute trust" stays for the two card tools.

**Scope (D9):** in a check-in a session tool refuses a session that is not armed (`WatchmanSessionArmed`) with "session #N is not handed to Watchman; report it". The owner's own turn keeps the goal's session tree. A sub-session covered only through its parent (4.3a) can get a message and an answer to its ask from a check-in; a stop, a close and a restart of it are refused with "session #N is with Watchman only through session #M: message it or answer its ask, but do not stop, close or restart it" (Owner's choice A). WATCHMAN-04 changes only as 4.3a says.

**Trust (D10):** `resolveTrust` runs as in the owner's turn. The seed of 00234 is `execute`; an owner who set a tool to `ask` gets a card from the check-in too. `create_targets`, `update_target` and `watchman_channel_post` get a seed row for the surface in one new migration.

**Budget (D21):** at most 10 acting calls in one check-in turn; the eleventh is refused with "budget of this check-in is spent" and waits for the next slot. Starts still go through the start path's claim and daily cap (Part 4).

**What the owner gets without a card:** a message to a session, a restart, a stop, a start, an answer to an ask inside the limits of 2.1, a close after a merge, a note in a channel, a new task. All are rows in `agent_actions` and are shown in the chat as applied cards with their result.

### 2.3 Timer

- `checkin_every`: `off | 15m | 30m | 1h | 2h | 3h | 4h | 6h`; default `30m` (D11). The migration moves `checkin_due_at` of goals in workbenches with **no stored value** to `min(due, now + 30m)`. A stored value and its due time are not touched.
- The first check-in after a hand-over stays at 5 min (#3907).
- **No change, no model call (D12).** Before the spawn, Go builds the turn's data block without `current_time`, hashes it and compares with `watchman_goals.checkin_digest` (new column). The hash also covers what the data block does not carry: for every armed session of the goal the head commit of its branch and, when it has a PR, the PR's state, the checks' summary, the review decision and the number of review comments. Go reads them through the same reader as `session_work` (one `gh` call per PR, 15 s). So a failed CI run or a new review comment wakes Watchman. When `gh` fails, the last stored PR values go into the hash, and the slot is not treated as changed for that reason alone. Equal → no spawn, no chat line, no push; the next slot is scheduled (D12: a quiet slot leaves no trace). Different → the turn runs and the digest is stored **after** the turn's reply is persisted.
- The Mac and iPhone pickers gain the two values (`WatchmanCheckinEvery`, `WatchmanSetup.swift`, their copy).

Failure — the process dies between the reply and the digest write: the next slot sees a different digest and runs one extra turn. It finds its earlier actions as `applied` in `proposals` and repeats nothing. Accepted.

### 2.4 The prompt of a check-in

`checkinToolRules` and `checkinRerunToolRules` are rewritten: the turn is the timer's; act only on what blocks the goal; one action per problem; only on sessions listed as armed; two tools file cards; report every action as done, queued, refused or waiting for a card, from the tool's result. The old sentences "nothing changes by itself" and "refused in a check-in" go.

### 2.5 Failure and races

- **The child is killed in the middle of a turn** (lease 15 min, host closed, restart). The retry of the slot is a new model run and may word its arguments differently, so the guard is not a hash of the arguments. Each acting call of a check-in is recorded with the slot's turn id (`checkin-<target>-<slot>`), its tool and its **subject**: the session for the session tools, the ask for `answer_ask`, the channel for a post, the goal for `create_targets`, the target for `update_target`. A second call with the same slot, tool and subject is refused: an applied first call with "already done in this check-in" and the stored result; one that started and has no result, is approved and not run, or waits as a card with its own line that says so and does not call it done. So one slot sends one message to a session, starts one session per target and posts once per channel, whatever the text. A call that was claimed but not finished (`executing`) is finished or failed by the existing apply recovery, never run twice.
- **The owner's turn and a check-in at once.** One chat, one turn lock; the check-in already retries in 5 min when the chat is busy. The apply lock of a tool (`orchestrator/tools.go`) is taken inside the turn; task 7 proves with a test that a check-in turn does not deadlock on it.
- **The twin and a check-in answer the same ask.** Both write through the ask's conditional update (open → answered). The first wins; the second gets "already answered". The owner's answer always wins (WATCHMAN-02).
- **The stall watch and a check-in restart the same session.** Both go through the start path: its lock and its claim keyed by `Replacing`. The second is refused by the retry rule (10 min).
- **A check-in closes a session that an agent's `finish_session` is finishing.** `close_session` re-reads the row inside its transaction; a row already closed is a no-op.

Each of these four races has a test (tasks 7, 8, 19, 23).

### 2.6 Untrusted text and acting in one turn

A check-in reads text that other people and agents wrote (comments, channel posts, files, PR comments) and then acts with no owner present. The fence and the prompt rule are not a guarantee. The bounds below are in Go and hold whatever the model was told:

- No knowledge base in a check-in (D22): `search_knowledge` and `get_knowledge_document` are refused for origin `watchman`. Mail and Slack text never enters a turn that acts alone.
- Session tools act only on armed sessions of this goal (2.2). A sub-session covered through one of them counts for a message and an answer only (4.3a).
- `start_project_session` in a check-in takes a `target_id` under the goal and nothing else: no `prompt`, no folder, no agent. Go builds the brief, as the drive does.
- `answer_ask` in a check-in runs the twin's whole decision path of `twin_ask.go` after the limit check: the light label (parked fails closed), a review left to the owner, an ask that carries the contract fact (`askFact`). What the twin would park, the check-in cannot answer.
- Every text Watchman sends (`message_session`, `watchman_agent_line`, a post, a target's text) passes `HardLimit`. This is a filter over text (patterns), not a guarantee: an order worded another way passes it.
- The guarantee is on the receiving side and exists today. A message from a check-in arrives marked as Watchman's, never as the owner's. What the session then tries to run goes through the permission path of an armed session: `watchman.CheckLimits` on the command itself (main-ref push, merge and rebase, tag, release, TestFlight, force push, an outward send, a delete outside the folder are parked for the owner). A Codex session's prompts stay the owner's, as today. This spec changes neither.
- Board writes stay under the goal and cannot finish a task (3.4). The instructions change only by a card. The goal changes only by a card, with one exception: the start turn (3.2, D20) writes the goal text and the criteria once. There it cannot touch the project settings (who merges, who approves), and the text passes `HardLimit`.
- At most 10 acting calls a turn, one per tool and subject (D21).

**What is left:**

- Injected text can make a check-in send a wrong message to its own armed session, restart or stop it, or add a wrong task under the goal. The session has a shell, so a wrong message can make it do wrong work **inside its own folder and branch**: bad edits, bad commits, a push of its own branch. What it cannot pass is the permission path above: nothing reaches main, a tag, a release or the outside without the owner.
- Injected text in the session's reply or in the plan can make the start turn write a wrong goal. The chat shows the old and the new goal; the old one is restored by the owner's word.

Each is a row the owner sees in the chat. The owner accepts both by approving the spec.

Task 7 tests each bound with a turn whose tool call asks for exactly the forbidden thing.

## Part 3 — the start: Watchman learns the tasks (#3953)

### 3.1 The draft reads what the session has

`DraftSourceFor` (`internal/watchmangoal/draft.go`) adds, each capped at 2000 runes: the titles and statuses of the session's linked targets (`SessionLinkedTargets`), the task titles of the plan named in a target's intent (`planTaskPaths`), the owner's last five prompts, and the agent's last report. Still one model call, no tools, no write. The sheet is unchanged (D19): the same two fields come back filled better.

Failure — the plan file is missing or unreadable: the draft runs without it. The transcript is unreadable: same.

### 3.2 The interview

#3907 sends the session one message at the hand-over. Its text (`HandedOverText`) gains a fixed request: reply in the next turn with what "done" means, the tasks left, and what blocks; and create a target under the goal for every task that is not on the board.

The **start turn** is the first check-in (5 min after the hand-over, or at once when the session next stops, whichever is first). Its prompt has one more block of rules: compare the board under the goal with the plan and with the session's reply (`get_agent_session`); create the missing tasks (`create_targets`, D18); set holds from the plan (4.4); if the session's "done" differs from the goal, write the new goal and criteria with `watchman_goal_set`. In the start turn, and only there, this tool acts instead of filing a card (D20): `Access.CardOnly` is false for it while `watchman_goals.start_done_at` is empty. Its result carries the goal it replaced, and the chat shows both.

- **The session does not reply or makes no tasks.** The start turn still runs on the plan and the board. If the goal then has no leaves, Watchman sends the session one reminder (`message_session`). If the second check-in still finds none, Go writes one line "**No tasks under the goal** · the session named none" and the report says so; nothing else is repeated.
- **The column.** `watchman_goals.start_done_at TEXT NOT NULL DEFAULT ''` is new: one SQL migration (`ADD COLUMN`), mirrored in `schema.sql`, the schema snapshot and the Swift test schema. The same migration sets it to the migration's time on **every existing row**, so a goal handed over before this change never gets a start turn and its goal changes only by a card. Writers: the hand-over (`''` on a new goal row; a re-arm of a goal that has a value keeps it) and the check-in runner (the time, in a separate transaction after the start turn's reply is persisted: the one that files the reply's owner ask when it has one, else `watchmangoal.EndStartTurn`; both check the lease; a death between the two is under "The start turn dies"). No race: the runner holds the slot's lease.
- **Restore.** The applied action row of the start turn's `watchman_goal_set` keeps the replaced goal and criteria. "Restore the goal" in the chat is an owner turn: `watchman_goal_set` with the stored text, as today. No new control.
- **The start turn dies.** `start_done_at` is set right after its reply is persisted, in a separate transaction. A retry of the slot with no reply yet is still the start turn; the subject rule of 2.5 keeps it from acting twice. A retry that finds the reply only ends the start turn, without a second model turn.

### 3.3 The chat lists every task

Go writes a line "**Under control** · N tasks" with the open leaves under the goal (title and status, at most 50; "and K more on the board" beyond), with no model. It is a plain Markdown line of the kind #3907 already writes into the chat, rendered by the same code on the Mac and the iPhone; no new control:

- at the hand-over, when the goal already has leaves;
- after the start turn, when the count changed.

Later changes are the status lines of #3907.

### 3.4 Board writes of Watchman (D18)

`create_targets` and `update_target` on the Watchman surface refuse a parent or a target outside the goal's subtree, a change of `parent_id` to outside it, and the status `done` or `dismissed` (a task is finished by its session or its merge, never by Watchman's word). Allowed: new tasks, `blocked`/`todo` with `blocked_on`, priority, text, intent.

Writers of a target's status: the session's agent, the owner, the merge step, and now Watchman. Each write is one conditional row update; the last one wins, and the status history records all of them. Watchman cannot write `done`, so it cannot hide unfinished work.

Failure — the turn dies after `create_targets` and before the reply: the targets exist; the rerun returns the stored result (2.5) and creates nothing twice.

## Part 4 — sessions in parallel (#3954)

### 4.1 A count instead of yes/no

- `LiveForTarget` returns the live sessions of the armed root (ids), not a bool. A **new** start is refused when `live ≥ parallel_sessions` (D13). The setting is a row of `watchman_project_settings` like `checkin_every` (values `1`–`6`, unset reads `3`; `watchman settings set`, and one more picker row of the existing kind in the Mac's Watchman section and the iPhone's Watchman settings). It is read inside the claim's transaction; a change applies to the next start and stops no live session. `1` is today's behaviour.
- **The setting's path, Go and Swift together.** The keys are listed by name on every hop, so each of these changes in the same task (the two new values of `checkin_every` in task 9 walk the same list):
  - Go store and CLI: `internal/db/watchman_project_settings.go` (value list, default), `cmd/watchman_settings.go`.
  - Tower interface: `internal/tower/api/watchman.go` (the settings request and reply gain `parallel_sessions`), its golden `internal/tower/api/testdata/WatchmanSettingsSetRequest.json`, then `make gen-interface` (generated Swift and `interface_version.go`; `make gen-interface-check` and `GoldenRoundTripTests` fail on a stale one).
  - Hub record for the iPhone: `internal/hub/slices/sources/watchman_session.go` (a field `parallel_sessions` beside `checkin_every`). A phone build that does not know the field ignores it; the phone hides the row for a tower that does not send it.
  - Mac: `WatchmanProjectSettings.swift`, `WatchmanProjectSettingsQueries.swift`, `WatchmanProjectSetupModel.swift`, `WatchmanSetupCopy.swift` (WatchtowerCore) and the row in `Views/Watchman/WatchmanProjectSettingsSection.swift`.
  - Kit and iPhone: `WatchmanSetup.swift`, `WatchmanSettingsModel.swift` (WatchtowerKit), `WatchmanSettingsControls.swift` and `WatchmanSettingsView.swift` (WatchtowerMobile).
  - Writers of the value: the CLI, the Mac section and the phone's settings action, all through `SetWatchmanProjectSetting`; the last write wins, as for `checkin_every`.
- A start with `Replacing` (a stall restart, a restart from a check-in) puts one session in the place of one and is **not** checked against the limit, whatever the count: three of the owner's own sessions never park a restart. The retry rule (10 min) and the daily cap still apply.
- `ClaimWatchmanStartArmed` counts, in its own `BEGIN IMMEDIATE` transaction, the unfinished sessions of the subtree plus the claims of the last 10 min that are not marked made, and refuses at the limit. So two processes cannot both pass.
- `MaxStartsPerDay` 10 → 30.
- The same count governs: the drive, a fix session, a stall restart (never refused by the limit, see above), `startNext` after a hand-over's "Continue" (today it has no check and no cap), and `start_project_session` in a **check-in** (cause `checkin`, with `WithUnattendedCheckout`, so it never shares a folder).
- The owner's own `start_project_session` from the chat is not changed: no claim, no daily cap, the sub-session limit of 6. The sessions it starts are counted as live, so Watchman starts fewer **new** ones while they run; restarts are not affected.
- A sub-session (a row with `parent_session_id`) is never counted; the sub-session limits (depth 3, 6 live) bound it, as today.
- The bus rule "a stopped session is not woken while another session of its Watchman target runs" becomes "while the live count is at the limit".

Who wins a race: the claim's transaction. The in-process lock stays as a fast path only.

### 4.2 The drive gives each session one leaf (D14)

`driveTarget` starts, per pass, at most one session, bound to the first eligible leaf with the brief `Work on target #<leaf>`. A leaf is eligible when it is `todo`, not held, has no open owner ask, has no unfinished session bound to it and no start claim in the last 10 min. A leaf leaves the list at the claim, not when the agent sets `in_progress`.

`WatchmanTargetBusy` is narrowed: a queued or deciding merge, a `waiting_fix` and a pending hand-over block **their own leaf**. Only the final merge of the armed target (umbrella into the default branch) blocks every start.

### 4.3 Sub-sessions without a target (D16)

`start_session` called by an armed session without `target_id` binds the child to **the parent's target**. The child is then covered as any session on a target under an armed target: brief line, Stop guard, permission evaluation, stall watch, chat lines. No leaf is created, so a helper (a CI watcher, a reviewer) leaves nothing on the board and nothing in "Under control". Arming is still read from the session's own target; no walk over parents. (**This last sentence is replaced by 4.3a**; the binding itself stays.)

Two sessions on one target: the finish gate and the merge step take a target's leaves for the **root** session of that target only (`WatchmanSessionLeaves` skips a row with `parent_session_id` whose parent is bound to the same target). A child reports to its parent with `finish_session`, as today.

The twin pass does the same binding once for a live child of an armed session that has no target (sessions started before this change).

Failure — the start fails after the binding was chosen: no session row exists, so nothing is left behind.

### 4.3a A sub-session is handed over with its parent (D34)

**Why.** 4.3 covers a sub-session without a target only when its parent's target is armed. Two cases stay without Watchman: a sub-session whose own target is outside the armed subtree, and every sub-session of a session armed by its own row that has no armed target over it. Their asks and permission requests wait for the owner.

**The rule.** A live agent session is covered when one of these is true:

1. it has its own arming row, or its own target is armed or lies under an armed target (today's rule: "covered in its own right");
2. its parent session (`parent_session_id`) is covered, and both are in one workbench.

Point 2 repeats at any depth. The sub-session itself must be live, not being deleted, not a shell, and of an agent kind that has a guard, as today.

**Who decides.** One row covers a session. The order is: its own row; else the armed target over its own target (the oldest `armed_at`, as today); else the row that covers its parent, by the same order. `armed_at`, `armed_by` and the instructions come from that row. The sub-session's own instruction, if it has one, is added after them. Settings of the workbench (reviews, limits, merge mode) are the same for both sessions, because the workbench is the same. Tests: `TestSubSession_OwnTargetBeforeParent` (the order), `TestSubSession_InstructionsOfTheCoveringRow`.

The **covering session** of a sub-session is the nearest session above it that is covered in its own right. It is the one the texts name, because Take back works there. Test: `TestSubSession_ArmingNamesTheCoveringSession` (depth 1 and 2; own row and target).

**What changes for the owner**

- Asks and permission requests of sub-sessions are answered by Watchman, not left for the owner.
- A move of a sub-session to a target outside the handed-over work does not release it any more. Today it does. (Owner's choice B.)
- A helper under a session handed over by the button meets Watchman's checks from now on: the third finish gate, the Stop guard, the hard limits, and no start of an agent without a guard. (Owner's choice D.)
- A check-in can write to such a sub-session and answer its ask. It cannot stop, close or restart it. (Owner's choice A.)
- One Take back releases everything, also after Watchman restarted the session: the sessions it replaced and their sub-sessions are released with it, and the result names them. Undo is the mirror: it gives all of them back to Watchman, and its result names them too.
- **v1 limit: a finished parent is taken back on the Mac only.** When the main session has finished and its sub-session still works, the sub-session stays with Watchman. The iPhone does not show finished sessions, so the owner cannot take it back there. He does it on the Mac, in the menu of the Watchman button of the finished session, or with the command `watchtower watchman disarm --session N`. When a target covers the parent, he takes the target back on its panel. A parent that Watchman restarted does not have this limit: Take back of the new session is enough.

**Two kinds of authority (Owner's choice A).** The code asks "is it armed?" for two purposes. Only the first follows the parent.

| Purpose | Follows the parent | Readers | Test |
|---|---|---|---|
| Watchman decides or speaks **for the session** | yes | ask, review and permission items; the twin's lease; the permission opinion; the guard hook and `pre-push`; the plugin watch and the held prompt of OpenCode | `TestSubSession_AskReachesWatchman`, `TestSubSession_PermissionDecidedAsInMain` |
| | yes | the Stop guard; the third finish gate | `TestSubSession_MeetsFinishGateAndStopGuard` |
| | yes | the brief line; the instructions | `TestBriefWatchmanLine_ChildOfArmed`, `TestSubSession_InstructionsOfTheCoveringRow` |
| | yes | stall pings; delivery of lines; keep-awake | `TestStall_SubSessionThroughParentPinged`, `TestSubSession_TakesLinesAndKeepsAwake` |
| | yes | the sidecar; what the Mac and the iPhone show | `TestSubSession_StartRefreshesSidecar`, the screen tests below |
| | yes | the check-in's `message_session`, `watchman_agent_line`, `answer_ask` | `TestCheckin_MessageReachesSubSessionThroughParent` (all three tools) |
| Watchman acts **on a branch, a target or a session's life** | no: covered in its own right only | merge items and the merge of a helper left behind | `TestSubSession_ApprovedThroughParentQueuesNoMerge` |
| | no | automatic starts, restarts and the next session of a hand-over; relevance and closing of leaves; close after the merge (4.6) | `TestSubSession_NoStartOrCloseThroughParent`, `TestSubSession_HandoverIsParkedForTheOwner` |
| | no | the check-in's `restart_session`, `stop_session`, `close_session` | `TestCheckin_RestartOfSubSessionThroughParentRefused` (all three tools) |
| | no | the binding of 4.3; the room of `parallel_sessions`; the tasks and branches counted for a goal | `TestBindArmedChildren_LeavesOthersAlone`, `TestClaim_SubSessionNotCounted` |

So `WatchmanItemArmed`, which serves both today, is split: the walking read, and an own-right read with today's rule. The walk is written once in `armedSessionsOn`. No caller has its own copy. The check-in reads its scope in `goalScope` (`internal/orchestrator`) and in the chat's scope (`internal/watchmangoal`); each gets the two reads, and the read right before an effect (`stillActs`) uses the one of its tool.

The check-in must know these sub-sessions to write to them. Its data lists each one under its covering session with the mark "through its parent: message and answer only". Such a line counts in no total. Test: `TestCheckin_ListsSubSessionThroughParent`.

**The walk.** It goes down from the sessions covered in their own right to their sub-sessions, with `UNION`, inside the one SQL statement of today.

- It passes through a parent that has finished.
- It stops at a session of another workbench, a shell, an agent kind without a guard, and a session being deleted. Nothing below them is covered through them.
- A loop in `parent_session_id` ends, because `UNION` drops a repeated row. A loop with no session covered in its own right is never reached, so it is not covered.

Tests of the walk: `TestSubSession_ParentFinishedStaysCovered`, `TestSubSession_OtherWorkbenchNotCovered`, `TestSubSession_UnguardedKindNotCovered`, `TestSubSession_DeletedParentReleasesIt` (a row being deleted and a row deleted), `TestSubSession_CycleInParentsIsNotCovered`.

Failure — the read fails: as today for each reader. The twin leaves items queued, the permission opinion is "none" and the owner is asked, the guard hook uses the sidecar. Test: `TestSubSession_ArmingReadFails`.

**The layouts.** `TestSubSession_AskReachesWatchman` and `TestSubSession_PermissionDecidedAsInMain` each run one table with these cases. Each case makes the same call in the main session and in the sub-session, and asserts the same outcome.

| Case | The parent | The sub-session |
|---|---|---|
| a | on a target under an armed one | no target of its own, bound to the parent's (4.3) |
| b | on a target under an armed one | own target under the armed one |
| c | on a target under an armed one | own target outside the armed subtree |
| d1 | its own row, no armed target | no target |
| d2 | its own row, no armed target | with a target |
| e | covered as in a, c and d1 | a sub-session of a sub-session (depth 2) |

**Questions and answers**

| Question | Answer | Failure path | Test |
|---|---|---|---|
| Does an ask of a sub-session reach the twin? | Yes, as in the main session. An ask filed by an automation run stays outside, as today | The host closes, or the process dies, between the ask and its item: the next twin pass finds the open ask and queues it once | `TestSubSession_AskReachesWatchman` (the layouts above), `TestSubSession_MissedAskQueuedNextPass` |
| Is a permission request decided as in the main session? | The same rules and limits. The folders that count are the sub-session's own, not its parent's, so an answer can differ when the two work in different worktrees. This rule gives it no right to the parent's worktree | The twin or the database does not answer in time: held or refused, exactly as in the main session | `TestSubSession_PermissionDecidedAsInMain` (the layouts above; Claude and OpenCode; allowed, refused, held) |
| Covered by its own target and through its parent: who wins? | Its own row, then its own target, then the parent. It keeps the merge right that its own target gives | One of the two rows is removed: the next read uses the other. No state is stored | `TestSubSession_OwnTargetBeforeParent` |
| The owner takes the parent back | Every sub-session covered only through it is released at the next read, at once, at every depth. One covered in its own right stays, and the result names it | The process dies before the commit: nothing changed. After the commit: the twin and the guard hook release all, because they read the database. The `pre-push` hook reads only the sidecar, so it may still refuse a push to main until the sidecar is written again (the Take back does it; if that fails, the next upkeep pass). An item already being decided finishes, as today | `TestSubSession_TakenBackParentReleasesIt`, `TestSubSession_TakeBackNamesWhatStays` |
| The owner takes back a sub-session covered only through its parent (Owner's choice B) | Refused, with the name of the covering session ("take session N back"). The same as a session covered through a target today | Nothing is written | `TestSubSession_TakeBackAloneNamesTheParent` |
| The sub-session has its own row too | Its row is removed. The result says it is still covered through its parent | As for any Take back | `TestSubSession_TakeBackOwnRowStaysCovered` |
| The parent finishes or dies while a sub-session works | The sub-session stays covered until it finishes. The prune keeps the parent's own row while a live sub-session is covered through it, at any depth. The owner finds the finished parent in the workbench's session list; its strip on the Mac still shows the Watchman button with Take back in its menu, as today for a finished session with its own row. The iPhone does not get finished sessions, so this Take back is done on the Mac or with `watchman disarm --session N` (the v1 limit above). A finished session cannot be undone after it, as today. A finished parent covered by a target is released on that target's panel | The Mac restarts: the rows are in the database, the next read gives the same answer. The parent's row is deleted from the list: `parent_session_id` becomes NULL and the sub-session is released at once. Its row goes at the next prune, or, while an approved branch still waits for it, after the card of "The merge step" | `TestSubSession_ParentFinishedStaysCovered`, `TestSubSession_TakeBackOfFinishedParent`, `TestPruneWatchmanArming_KeepsTheParentOfALiveSubSession`, `TestSubSession_DeletedParentReleasesIt` |
| Watchman restarted the parent after a stall | The sub-session stays under the old row. This restart copies no arming row: the new session is covered by its target, or handed over again by the owner. So the Take back of a session also removes the own rows of the sessions it replaced, and the Take back of a target removes the own rows of the sessions replaced by the sessions under it. The chain is read from `watchman_starts.replaces_session_id`, as `HelperLiveParent` reads it, together with the link of the next row ("One Take back" below). The sub-sessions of the old session are released with it, and the result names the old session | It is one transaction: a death before the commit changes nothing. The start writes the new session into its claim in the transaction that creates the session, so no new session is without its link. An Undo of the Take back of the session gives the old session back too ("Undo" below) | `TestSubSession_TakeBackOfRestartedParentReleasesIt` (Take back of the session and of the target; a chain of two), `TestSubSession_UndoOfTakeBackRestoresTheReplacedOnes` |
| A check-in restarted the parent (`HandOverCheckinRestart`, Task 7) | This restart moves the parent's own row to the new session. The old session keeps a copy while it has open work. New: a live sub-session covered through the old session is open work too, so the copy stays and the sub-session stays covered. The result of the restart already says that the old session stays handed over, and it names this reason too. New: the restart links the copy to the new session, so one Take back of the new session releases the old one and its sub-sessions too ("One Take back" below). A parent covered by a target has no own row to move, and nothing changes for its sub-sessions | The move and the link are one transaction. A death before the commit: the old row is where it was, the sub-session is covered, and the new session is not handed over; Take back of the old session releases all. The sub-session finishes later: the prune removes the copy, and the link with it | `TestSubSession_CheckinRestartOfParentKeepsCover` (own row and target; the link; the prune after it), `TestSubSession_TakeBackOfReplacementReleasesTheOldOne` |
| A sub-session starts under a covered parent | The start refreshes the sidecar and installs Watchman's git hooks in the sub-session's folder. It does so after the folder is chosen and before the agent is launched, so before the first turn. It is one place, the finish step of `internal/sessionstart`, which every start with a parent uses | The refresh or the install fails: the start goes on, the log names it, and the next upkeep pass repairs it. The guard hook works from the first call, because it reads the database. The process dies before the launch: the row is a failed start, as today | `TestSubSession_StartRefreshesSidecar` (order, and a failing install) |
| A covered sub-session starts an agent that has no guard (Owner's choice D) | Refused, as in the main session today | No row is written | `TestSubSession_CannotStartUnguardedAgent` |
| The goal has a `merge_cap` (5.8) | The guard hook finds the goal through the covering session, so a sub-session never gets a wider merge rule than its parent. Task 34 owns this: it creates the field, this reader and the test, and it comes after Task 37 | The goal cannot be read: it counts as `off`, as 5.8 says | `TestSubSession_GuardUsesTheParentsMergeCap` |
| A check-in acts on it | A message, an agent line and an answer reach it. Stop, close and restart are refused with the reason. The refusal comes before the budget and before the record of 2.5, so nothing is spent | A Take back of the parent between the model's choice and the call: the arming is read again in the call, and a message is refused too. The process dies after the refusal: nothing was written | `TestCheckin_MessageReachesSubSessionThroughParent`, `TestCheckin_RestartOfSubSessionThroughParentRefused` |
| The goal is reached | The goal's row goes in that commit; what was covered through its sessions is released with it. The own rows of the sessions they replaced go in the same commit, as for Take back | As for Take back | `TestSubSession_ReachedGoalReleasesIt` (also with a restarted session), a case of `TestSubSession_TakeBackOfReplacementReleasesTheOldOne` |
| `set_session_target` moves the sub-session | To a target under an armed one: it is then covered in its own right. Outside: it stays covered through its parent, without the merge right. **Today such a move ends the cover** (Owner's choice B) | The move is one transaction. A reader sees the state before or after it | `TestSubSession_RepointedOutsideStaysCovered` |
| A sub-session in another workbench | Not covered through the parent | A folder moved to another workbench releases it at the next read | `TestSubSession_OtherWorkbenchNotCovered` |
| A shell, or an agent without a guard | Not covered, and nothing below it through it | No state is stored; the next read decides again | `TestSubSession_UnguardedKindNotCovered` |
| A parent that is not armed; a loop of parents | Not covered | No state is stored; the next read decides again | `TestSubSession_OfUnarmedParentNotCovered`, `TestSubSession_CycleInParentsIsNotCovered` |
| The daily start cap and `parallel_sessions` | Not counted, as today: both count root sessions and Watchman's own starts | Nothing new is written; the claim fails and restarts as today | `TestClaim_SubSessionNotCounted` (kept) |
| The merge step | With its own target under an armed one, it owns its leaves, as today. Covered only through its parent, it merges nothing: an Approve closes the review round and queues no merge. The parent takes the branch; the summary to the parent names it, and so does a line to the live session that replaced it. The right is read in the transaction of the Approve, so a sub-session that was moved meanwhile gets the merge of its new place | The parent is gone before it took the branch, finished or deleted from the list: one card to the owner, no merge. The Approve stores on the item for whom the branch waits, and through which hand-over. The twin's pass reads that note, not the cover, so a death after the delete loses nothing, and the card and the end of the note are one transaction, so two passes write one card. Who wins: a parent's merge that is there first leaves no card; a hand-over of the sub-session itself gives it the merge; a Take back of the parent's work, or of the sub-session's, leaves no card, because the owner took the branch with it. The start of the review stores through which hand-over Watchman has the sub-session, so this holds also when the parent goes while the twin decides. That note keeps the parent's row only while the review's lease runs: when Watchman died in the middle and the sub-session finished, the next prune drops the row and there is no card, because nothing was approved. A review that ends after its lease and finds the row gone approves nothing. One exception: the armed target deleted together with the parent reads as a Take back: no card | `TestSubSession_ApprovedThroughParentQueuesNoMerge`, `TestSubSession_ApprovedBranchWithoutParentIsACard`, `TestSubSession_ParentGoneDuringTheDecision`, `TestSubSession_NoteOfADeadReviewHoldsNothing`, `TestSubSession_ApprovePastTheLeaseOfADroppedCover`, `TestSubSession_CoverRestartedAfterTheParentWent`, `TestSubSession_LeftTheTargetAfterTheApprove`, `TestSubSession_TakeBackDropsTheHoldOnItsBranch`, `TestParkLeftBranch_LosesToTheOwnersHandOver`, `TestQueueFinished_NamesTheBranchToTheParentsReplacement` |
| It finishes with a hand-over ask | "Continue" is a start, and the parent gives no right to start. So the hand-over of a session covered only through its parent is parked for the owner, before any model call. One covered in its own right: as today | The process dies before the park: the item is still queued and is parked at the next pass. The parent is taken back first: nothing is decided, and the ask stays open for the owner | `TestSubSession_HandoverIsParkedForTheOwner` |
| It stalls | Watchman pings it. It does not restart it: a restart is a start. After the pings the item is parked with a card | A Take back between the choice and the ping: the arming is read again right before the ping, so none is sent | `TestStall_SubSessionThroughParentPinged`, `TestStall_SubSessionThroughParentParksInsteadOfRestart` |
| Is the unarmed read still cheap? | One statement, as today | The read fails: the sidecar decides, as today | `TestWatchmanGuard_UnarmedReadsOneRow` (kept) |

**One Take back.** A Take back of a session, `watchman disarm`, a Take back of the covering target and a reached goal release everything that hangs on it, in one transaction. "Everything" is the row itself and the own row of every session that was replaced, directly or through others, by the session taken back or by a session under the target.

Two links tell which session replaced which:

- `watchman_starts.replaces_session_id`, which exists: a restart after a stall writes it, and since Task 19 a check-in's restart, in its claim.
- `watchman_arming.replaced_by_session_id`, which is new: the link on the kept copy itself. It is `INTEGER NOT NULL DEFAULT 0`, a plain `ADD COLUMN` in a migration of Task 37, mirrored in `schema.sql`, the snapshot and the Swift test schema. `HandOverCheckinRestart` is the only one that makes a link, in the transaction that moves the row (an Undo writes a removed link back, unchanged). It writes the id of the new session on the kept copy, and on the own row of every session that the old session had replaced, by either link; it does the second also when the old session has no own row. So after two restarts the first copy points to the newest session, also when the middle session kept no copy.

One function walks both links with `UNION`, so a chain that mixes the two kinds of restart is followed to its end. The four callers use this one function.

The copy goes also when the old session has other open work, such as a merge or a hand-over: the owner took the work back. If the new session has no row any more (it finished and was pruned), its Take back still removes the copies that point to it and is not refused. A live session under the target that also has its own row stays handed over after the Take back of the target, as today, and the result names it; the copies of the sessions it replaced go.

The result names every released session. The Take back returns the list `released`, and each client shows one line, "Released with it: session 12": the CLI under "Taken back", the Mac in the notice of the Watchman button or of the target's panel, the iPhone in its notice after a Take back (the hub puts the line in the `warning` text the phone shows today, so an older phone shows it too). With nothing replaced there is no line.

Failure — the process dies before the commit: nothing was released, and the next Take back does all. After the commit: all is released; the sidecar follows as for any Take back. The reply is lost: the rows are gone, and the client shows the state without the line.

Test: `TestSubSession_TakeBackOfReplacementReleasesTheOldOne` — Take back of the new session, `watchman disarm --session`, Take back of the target, a reached goal; two check-in restarts in a row; a stall restart and a check-in restart in one chain, also when the middle session has no own row; a new session already pruned; the names in the result (CLI and hub); a death before the commit; both orders of the race below. The line on the Mac: `WatchmanArmingCopyTests`.

**Undo.** Undo of a Take back of a session is its mirror. In one transaction it puts back the session's own row and the rows of the replaced sessions that the Take back removed.

*What is stored.* Today `TakeBack` writes one row in `watchman_takebacks` for the session, in the transaction that deletes the arming row, and Undo reads and deletes it within 38 s. That row gains a column `replaced TEXT NOT NULL DEFAULT '[]'`, in the same migration of Task 37: for each removed row of a replaced session its session id, `armed_by` and `replaced_by_session_id`. When the session taken back was itself replaced, its own link is there too, as an entry that names the session itself, and the Undo puts it back. `SaveWatchmanTakebackTx`, called by `TakeBack` only, is its one writer. One row holds all, so a second Take back, the 38 s limit and the upkeep always treat the session and the replaced ones together.

*What comes back.* The own row comes back as today. A row of a replaced session comes back, with its link and a new `armed_at`, only while its reason holds: the session still has a live sub-session covered through it, or other open work. This is the rule of the prune itself, read in the same transaction, so the upkeep never drops a row that Undo has just put back for no reason. A row whose reason is gone is left out, and that is no error. A row that is there again (the owner handed that session over meanwhile) stays as it is.

*What the owner sees.* The Undo returns the list `restored`, and each client shows one line, "Back with Watchman too: session 12", in the place where it shows the warnings of an Undo today: the CLI, the notice of the Mac's Watchman button, and the hub's `warning` on the iPhone. With none restored there is no line.

*When there is no Undo.* As today, a finished session has none, and the Mac offers none while a target still covers the session. A live session that had no own row, so that its Take back removed only rows of replaced sessions, does have one: the stored row says with an empty `armed_by` that there was no own row, and the Undo puts back only the others. A Take back of a target, `disarm --all` and a reached goal have no Undo today, and get none here.

Failure:

- The process dies between the Take back and the Undo: the stored row is in the database. The hub or the CLI can still undo within the 38 s. The Mac's Undo bar is gone when the app itself restarted, as today.
- The process dies during the Undo: nothing was put back, and the stored row is still there.
- The Undo comes after the 38 s: refused as today, and nothing is put back, neither the session nor the replaced ones. The owner hands the session over again. That does not bring back a finished session that was replaced, so he hands its live sub-session over by itself.
- The session itself finished in between: refused as today, nothing is put back, and the bar says so.
- A sub-session finished in between: its parent's row is left out if it has no other reason. The rest comes back.

Test: `TestSubSession_UndoOfTakeBackRestoresTheReplacedOnes` — after the Undo an ask of the old session's sub-session reaches Watchman again; the link is back, so a new Take back releases all once more; a replaced session with no live sub-session and no open work gets no row, and one with an open merge does; a chain with both kinds of restart; a live session without an own row; the names in the result (CLI and hub); after 38 s nothing is back; a death inside the Undo changes nothing; the races below. The line on the Mac: `WatchmanArmingCopyTests`.

**Writers and races**

`watchman_arming` — this section adds no writer, and one column:

- Hand-over (`HandOver`), Undo of a Take back, an instruction that arms, and `watchman arm`: insert only, an existing row stays. New: the Undo also inserts the rows of the replaced sessions, with their links.
- Take back, `watchman disarm` and `disarm --all`: delete. New: the first two also delete the own rows of the replaced sessions, in the same transaction.
- A reached goal: deletes its row if `armed_at` is the one it read, and with it the own rows of the replaced sessions.
- The prune in the daemon's upkeep: deletes rows that can decide nothing more. It keeps a row while a sub-session covered through it is live or has a hand-over that waits, and while an approved branch waits under it. The kept row of a session that is gone from the list is not shown and keeps no Mac awake (`TestListWatchmanArming_LeavesOutADeletedCover`, `TestWatchmanUpkeep_DeletedCoverHoldsNothing`).
- A check-in's restart (`HandOverCheckinRestart`, Task 7): moves the row to the new session. New: it leaves the copy also for a live sub-session, and it is the only one that makes a link in `replaced_by_session_id`.

`watchman_takebacks`: `TakeBack` writes the row, and a later one for the same session replaces it. Undo, a new hand-over of the session, `disarm --all` and the upkeep after 38 s delete it. This section adds a column, not a writer.

SQLite orders the write transactions, and the last commit wins. Eight cases matter here:

- **A new sub-session against Take back.** Cover is computed at each read. After the Take back commits, the sub-session is not covered, whenever it was started. Test: `TestSubSession_StartedDuringTakeBackNotCovered`.
- **An ask against Take back.** The arming read and the insert of the item are two statements, as today, so an item can be queued after the Take back. The lease checks the arming in its own statement, so such an item is not taken up. Test: `TestSubSession_ItemQueuedAfterTakeBackNotDecided`.
- **A hand-over of a replaced session against Take back of the new one.** The later commit wins. If the hand-over is later, its row stays: the owner handed that session over again after the Take back. Test: a case of `TestSubSession_TakeBackOfRestartedParentReleasesIt`.
- **A check-in's restart against Take back of the old session.** If the Take back is first, it wins: there is no row to move, the new session gets none, and nobody is covered. If the restart is first, the new session has the hand-over now. The Take back of the old session removes its copy (with no copy it is refused, as for any session not handed over), and the answer names the new session as still handed over. One Take back of the new session then releases all. Test: a case of `TestSubSession_TakeBackOfReplacementReleasesTheOldOne`.
- **A check-in's restart against Take back of the covering target.** If the Take back is first, the restart is refused, because it reads the arming again before it acts. If the restart is already past that read, it finds in its transaction what is left: an own row that the Take back did not touch, or nothing. If the restart is first, the Take back reaches the copy through the link. Test: a case of the same test.
- **Undo against a second Take back.** If the Undo is first, the second Take back removes everything again and stores a new row. If the second Take back is first, it finds nothing to remove, it changes nothing (the stored row stays), and the Undo works. If the session was handed over again and taken back again in between, the Undo names the older Take back: it is refused as stale, as today, and the newer Take back stands. Test: a case of `TestSubSession_UndoOfTakeBackRestoresTheReplacedOnes`.
- **Undo against the upkeep.** The upkeep deletes a stored row only after the 38 s, when the Undo is refused anyway. The prune of arming rows uses the same rule as the Undo: if it runs after the Undo, it drops a restored row only when its reason ended in between; if it runs before, there is no row to drop. Test: a case of the same test.
- **The prune against a starting sub-session.** The prune is one statement. If the sub-session's row is there first, the parent's row stays. If a finished parent's row is pruned first, the sub-session is not covered: the safe side. Test: `TestPruneWatchmanArming_ChildInsertedAfterIsNotCovered`.

The sidecar `watchman.armed` has one writer, `RefreshSidecar`. The CLI, the hub and the daemon's upkeep call it; the start of a covered sub-session is a new caller. It holds a file lock from the read to the rename, so the later reader is the later writer. The guard hook reads the sidecar only when the database cannot be read; the `pre-push` hook reads nothing else. Watchman's git hooks are put into a covered worktree by the same calls. Failure — the process dies before the rename: the old file stays until the next upkeep pass.

`terminal_sessions`:

- `parent_session_id`: written once, when the row is inserted, by Go's `CreateTerminalSessionTx`. The Mac's own insert (`TerminalSessionQueries`) sets no parent. After that only the foreign key changes it, to NULL, when the parent's row is deleted.
- `target_id`: both inserts; `target_inherited`: Go's insert. Then, for both: the binding of 4.3 (`BindArmedChildren`, only while the target is empty and nobody set or cleared it); `SetSessionTargetTx` (marks it as set on purpose, and always wins over the binding); the foreign key, to NULL, when the target is deleted.

A change of any of these is seen at the next read, because the cover is not stored.

**Data and screens.** The answer "who covers this session" gains the covering session, beside the covering target. The code that asks "is this row still there?" reads the row of that session. The Mac's own SQL (`WatchmanArmingQueries`, `WatchmanGoalQueries`, `WatchmanJournalQueries`) and the hub's session source get the same rule in the same task. Without them the Mac says "not handed over" while the twin decides. Tests: `TestSubSession_ArmingNamesTheCoveringSession` and a case for each rule row in the Swift query tests (`WatchmanArmingTests`).

No screen element is added. A sub-session covered through its parent shows what a session covered through a target shows today, with the session named instead of the target. There is no link on the name.

| Mac view | Today, through a target | Through the parent |
|---|---|---|
| `WatchmanArmControl`: the tooltip of the Watchman button; `WatchmanLegacyPane`: the line under the title | "Handed over through #4 — take #4 back on its panel" | "Handed over through session 12 — take it back there"; if session 12 is itself covered by a target: "Handed over through session 12, under #4 — take #4 back on its panel" |
| the same, with an own row too | "Handed over through #4 and directly — Take back here removes the direct hand-over; take #4 back on its panel" | "Handed over through session 12 and directly — Take back here removes the direct hand-over; take session 12 back there" |
| `WatchmanArmControl`: the line in the menu, over Take back (own row only) | "Also handed over through #4: take it back on its panel too" | "Also handed over through session 12: take it back there too" |
| `WatchmanSidePanel` (under a goal): "Handed over through" | one row per target | one row that names the session |

The strings are in `WatchmanArmingCopy` and `WatchmanSessionCopy`. The Take back item is in the menu only when the session has its own row, as today. Tests: `WatchmanArmingCopyTests`.

**Take back that is refused.** `watchman disarm --session` and the hub use the refusal of a session covered through a target (`CoveredError`). It gains a session form: "session 14 was not handed to Watchman on its own: session 12 covers it". The hub keeps the code `through_target`; its message is "This session was handed to Watchman with session 12 — take that session back". Test: `TestSubSession_TakeBackAloneNamesTheParent` (CLI and hub).

**The iPhone** has no standing line "handed over through" today, for a target either, and gets none. The sub-session shows the same Watchman button and menu as a session covered through a target: no Take back in it. The target is named today in three texts only: on the progress screen of a start (`WatchmanPhoneText.throughTarget`), in the notice after a Take back (`WatchmanText.stillHandedOver`) and in the hub's refusal. Each gets the session form.

The phone reads "has its own arming" as "armed, and the covering target is 0". A sub-session of a session with its own row would match that by mistake and show Take back. So the hub's session record gains the covering session, and `hasOwnArming` reads it. Failure — an older phone app does not know the field: it shows Take back, the hub refuses it, nothing is written. Tests: `TestSubSession_HubRecordNamesTheCoveringSession`; in the Kit, `WatchmanSessionViewModelTests.testThroughSessionHasNoTakeBack`.

**Guard tests.** The verdicts under the new rule are from reading the tests. Four were run on today's code and are green: `TestBindArmedChildren_Repeatable`, `TestChildOfArmed_IsCovered`, `TestBriefWatchmanLine_ChildOfArmed`, `TestStall_LiveSubSessionNotPinged` (now `TestStall_ParentOfLiveSubSessionNotPinged`, with `TestStall_SubSessionThroughParentPinged` new beside it). Before any code, Task 37 runs every test of this table once on the umbrella and records the result. No `Test<Module>NN_…` guard is expected to fail. If one would fail under the new rule, the task stops and the owner decides.

| Test | Verdict | Change |
|---|---|---|
| `TestBindArmedChildren_Repeatable` | **fails**: says the child is not armed before the binding | the child is covered through its parent before it, and by its target after it |
| `TestChildOfArmed_IsCovered` (stall watch) | **fails**: expects no ping before the binding | expects the ping before the binding; the later count follows |
| `TestBriefWatchmanLine_ChildOfArmed` | **fails**: expects no brief line "through the parent alone" | expects the line |
| `TestWATCHMAN04_NothingActsOnUnarmedSession` | green | gains rows: sub-session of a session never armed; sub-session of one taken back |
| `TestWATCHMAN04_GoalReachedHandsBack` | green | gains a sub-session |
| `TestProj14_SubSessionGatedOnlyOnItsOwnTarget`, `TestProj14_SubSessionWithoutTargetSkipsGate1` | green: they read targets, not the arming | none |
| `TestStartSession_UnarmedParentDoesNot` | green | none |
| `TestStartSession_ParentArmedAloneBindsNothing` | green: no target is bound | its comment "still uncovered" is corrected |
| `TestWatchmanGuard_UnarmedReadsOneRow` | green while the walk is in the one statement | none |
| `TestClaim_SubSessionNotCounted`, `TestStart_ArmedChildBudgetIsNotParents`, `TestStart_LiveInArmedChildBlocksParent` | green: starts keep today's rule. In the last two "child" is a target | none |
| `TestBindArmedChildren_LeavesOthersAlone` | green: the binding reads armed targets only | none |
| `TestChildOfArmed_NoNewTarget`, `TestSessionLeaves_ParentAndChildOneMergeItem` | green | none |
| `TestReviewApprove_HelperOnParentsBranchQueuesNoMerge`, `TestHelperMerge_*`, `TestMerge_MovedHelperGoesThroughItsUmbrella`, `TestHelperLiveParent*` | green only because merges keep today's rule | none; if one fails, the split is wrong |
| `TestWATCHMAN10_CheckinActsOnlyOnArmed` (written by Task 7) | green: it uses sessions nobody handed over | gains rows: message through the parent acts, restart through it is refused |
| `TestCheckin_ArmedOnly`, `TestCheckin_TakenBackBeforeApply`, `TestCheckin_RestartKeepsTheHandOver`, `TestCheckin_RestartKeepsOpenWork`, `TestHandOverCheckinRestart` (written by Task 7) | expected green: their sessions have no sub-session | none; the sub-session cases are in the new tests |
| `TestStall_LiveSubSessionNotPinged` | green. It pins that a **parent** at rest is not pinged while its sub-session runs, and is pinged three minutes after the sub-session ends. The sub-session in it has no agent state, so it is never pinged itself | renamed `TestStall_ParentOfLiveSubSessionNotPinged`, because the old name now says something untrue; the assertions stay. New beside it: `TestStall_SubSessionThroughParentPinged` |
| `TestWatchmanTwinPhase_BindsHelpersBeforeTheScan` | green, but no longer proves the order: the ask is queued without the binding | gains an assertion on the bound target |
| `TestPruneWatchmanArming_*`, `TestPruneWatchmanTakebacks`, `TestUndoTakeBack_*`, `TestHubWatchmanUndoTakeBack_*`, `TestHubWatchmanTakeBack_StoresUndoCopy`, `TestWatchmanArm_UndoTakeBack`, `TestWatchmanDisarm_SessionStoresUndoCopy`, `TestWatchmanArmedSession_ReadsOneSession`, `TestWatchmanSessionsUnderArmedTargets`, `TestWatchmanItemArmed_SessionsTargetCovers`, `TestWatchmanCoveringTarget_BoundedBySession`, `TestTwin_HandoverStartNeedsTheDestinationArmed`, `TestStartFromGoal_SubSessionLimits` | expected green | none |

**Inventory.** The owner approved the change of these sentences with this section (ask #3445):

- **WATCHMAN-04**, today: "the twin decides only for a session that is armed itself or lies under an armed target". After: "the twin decides only for a session that is armed itself, lies under an armed target, or is a sub-session, at any depth and in the same workbench, of a session so covered; through its parent it gets no merge, start or closing". The title, the list of writers and "Why locked" stay.
- **PROJ-13**, today: "the session is not handed to Watchman (armed directly or via a target". After: "(armed directly, via a target or through its parent session".
- **WATCHMAN-10** is not in the inventory yet; Task 24 writes it. Its planned sentence is "a check-in acts only on armed sessions". After: "a check-in acts only on armed sessions; to a sub-session covered only through its parent it may send a message or an answer, never a stop, a close or a restart".

These keep their text, but now reach more sessions: WATCHMAN-04 ("The guard hook and the `pre-push` check are pass-through for a session or worktree that is not armed"), WATCHMAN-01 (the limits hold in every covered session), the brief line of an armed session, the queued `permission` item, and PROJ-14 ("in a session handed to Watchman (armed), a third gate follows the two above"). PROJ-14's sentence on a sub-session's own target stays true: "A sub-session with its own target is gated (gate 1) on that target's subtree only, never its parent's". PROJ-12 is not touched.

**Owner's choices** (approved as recommended, ask #3445: A — no merge, start or close through the parent; B — a sub-session is released only with its parent; C — the `ask_only` half of the test is removed; D — a helper gets the same checks). The text below is kept as the record of what was offered.

- **A. What the parent does not give.** Proposed: through its parent a sub-session gets answers, permission decisions and checks, but no merge, start, restart, stop or close. This includes the check-in, which runs on a timer without the owner: it may write to a sub-session and answer its ask; it may not stop, close or restart it. The alternative is one rule for everything: then Watchman could merge a sub-session's work on a target the owner did not hand over. Recommended: as proposed.
- **B. One sub-session is not released alone.** Proposed: the owner takes back the parent, and a move of the sub-session to a target outside does not release it any more. The alternative is a mark "not with its parent" on one session: a new column and a new control. Recommended: as proposed, without the mark now.
- **C. No `ask_only` case.** The plan asked for a test "with `ask_only` on the parent's row it files a card". `ask_only` belongs to a check-in's chat turn; an arming row has no such field. So the test cannot be written. The alternative is a new field on the arming row, "ask me about everything". Recommended: drop that half of the test, and add no field.
- **D. A helper meets the same checks as its main session.** Proposed: a sub-session under a session handed over by the button gets, from now on, the hard limits, the third finish gate, the Stop guard and stall pings. An OpenCode sub-session waits for its plugin before the first prompt. It cannot start an agent without a guard. The alternative is answers without checks: then a helper could do what its main session may not. Recommended: as proposed.

### 4.4 Holds from the plan (D15)

When a target's intent names a plan task (`<file>.md — Task N`) and the task's block has `Depends on: Task M[, …]`, Go sets the target `blocked` on the first unfinished dependency: `blocked_who = 'task'` and `blocked_on`, the values the unblock code and the cycle check (`internal/db/target_blocks.go`) already read, plus `blocked_by_plan = 1`. That is a new column `targets.blocked_by_plan INTEGER NOT NULL DEFAULT 0` (a plain `ADD COLUMN`; the CHECK of `blocked_who` is not touched, so no table rebuild), mirrored in `schema.sql`, the snapshot and the Swift test schema; every writer that clears or sets a hold clears the flag. `CheckBlocks`, when a hold ends, reads the line again and sets the next unfinished dependency or clears the hold. It runs at the hand-over, and when a target with such an intent is created.

Writers of `blocked_on`: the agent's block tool, the owner, this rule. This rule never overwrites a hold set by another writer (it writes only where the hold is empty or `blocked_by_plan = 1`).

Failure — the plan file is gone: no hold is set; the leaf runs in board order.

### 4.5 One merge into the umbrella at a time

The brief of an armed session gains a line: before merging into the umbrella branch, `claim` the key `merge:<umbrella branch>`; release it after the push. Watchman's own step (`mergeIntoUmbrella`) only verifies, as today.

The stale sweep of claims gains one rule: a `merge:` claim whose holder has no live run for 10 min is released (the general rule is 24 h). A session that lost the claim and merges later meets git's own refusal on a moved branch and retries.

### 4.6 Close after the merge (D17)

In the twin pass, for an armed session: its leaf is `done`, the merge step has verified the branch in the umbrella or the default branch, it has no live child, and `runClose`'s checks pass (nothing unmerged, worktree not shared) → the session is stopped and closed the way `close_session` does it, and the chat gets a line. Anything `runClose` would lose keeps the session and the worktree (PROJ-18 unchanged).

Failure — the process stops between stop and close: the next pass finds a stopped session that still meets the rule and closes it. The step is repeatable.

## Part 5 — the panel tells the truth (#3982)

Mockup: `docs/design/mockups/watchman-manager/index.html`, states 1–8 and the iPhone blocks. Four migrations follow the plan's last one: Task 26 (`session_messages.hold_reason`, `watchman_long_calls`), Task 30 (`watchman_criterion_tasks`, `watchman_criteria.uncheckable` and `rewrite_card_rev`, the tool's seed row), Task 33 (the seed row of `watchman_decision_record`), Task 34 (`watchman_goals.merge_cap`). Every new data field travels the same hops as today's progress: `watchmangoal.Progress`, the CLI JSON (`cmd/watchman_progress.go`), the hub slice (`internal/hub/slices/sources/watchman_progress.go`), the Desktop and Kit models. Each task that adds a field (25, 26, 28, 30) carries it through all of these hops and proves it with three tests: the CLI JSON (`TestWatchmanProgressJSON_CarriesPart5Fields` in `cmd`), the hub slice (`TestWatchmanProgressSlice_CarriesPart5Fields`), and the Kit decode (`WatchmanProgressDecodeTests`); a field that is missing on an old hub decodes to its zero value and the phone draws the row without the second line. The Stream Deck shows no criteria count today (no match in `streamdeck/src`), so it does not change.

### 5.1 Tasks under another target (D26)

Today `progress.go` counts the leaves under the goal's target only. A session that works on tasks of another target leaves the plan empty.

Go computes **tasks elsewhere** for a goal: take every target a session of the goal's session tree is bound to (`terminal_sessions.target_id`, `terminal_session_targets`) that is outside the goal's subtree; the **group** of such a target is the target itself when it has children, else its parent, else (a loose leaf) the leaf. Go never climbs higher: a grandparent and its other branches are not Watchman's. A group is kept when it has at least one open leaf and its subtree does not hold the goal's target. At most three, ordered by open leaves. `Progress.Elsewhere []ElsewhereTarget{TargetID, Title, OpenLeaves, Clean}`. `Clean` is true when the group is top-level, no session outside the goal's session tree is bound inside it, and no other goal's target is inside it, the goal's own subtree has no task yet (the empty plan this section exists for), and the goal's sessions are bound to the group itself or to at least two of its leaves. **Order in the start turn (3.2).** The move comes before any new task. `create_targets` on the Watchman surface is refused in Go, "The tasks exist under #N. Move that group first.", only while a group is **unsettled**: a `Clean` group that Watchman can move right now, or a group whose move card waits for the owner. The refusal always has an exit. A group is settled when it is moved, or when the owner declines its card: the declined card row (goal, group) is the record, Go reads it, files no second card for that group and lifts the refusal; the panel still names the group, because it is still true. A group that is not `Clean` and has no card yet becomes unsettled only for the one turn that must file the card: a turn that files it may not create tasks, the next one may once the owner answered. The owner's own turn is never refused: when the owner tells Watchman to create tasks, it does. So Watchman cannot fill the goal with copies and then lose the right to move the group. The start-turn rules say the same: first move the group or file its card, then create only what is missing. Tasks that a session's agent created under the goal are not Watchman's to stop; then the move is a card, and the card says "The goal already has N tasks of its own; the group has M. Check for doubles before you approve." One binding to one task of a foreign group never moves the group: the binding is written by an agent, and a moved group's `todo` leaves become tasks the automation may start.

- **Panel:** the header "The tasks are elsewhere" with one `◈` row per target ("#88 Export pipeline · 22 tasks") above "In work", and the note "The session works there. Watchman moves it under the goal."
- **Data block:** `tasks_elsewhere` with the same rows, in every turn.
- **The move:** `update_target` on the Watchman surface (3.4) accepts `parent_id` = the goal's target for a target that is in `tasks_elsewhere` at the time of the call. In the start turn and in the owner's turn it acts when `Clean` is true. In a later check-in, and for a group that is not `Clean` (the owner placed it under something, another session works there, or another goal owns part of it), it files a card that names the group and its count of tasks. Nothing else about 3.4 changes: a move out of the subtree is still refused.
- After the move the leaves are the goal's tasks: 3.3 rewrites the "under control" line and 5.5 makes the judge due.

Failure: the turn dies after the move and before the reply — the rerun finds the target under the goal, `tasks_elsewhere` is empty, and the second call is refused as "already under the goal" (no error to the owner). The target is deleted or moved by the owner between the read and the call — the check runs inside the write transaction and refuses. Writers of `targets.parent_id`: the owner (app, CLI), a session's agent (`update_target`), and now Watchman for this one case; each is one row update, the last one wins, and the board's history records it. Watchman never moves a target that is not bound to a session of its goal.

Tests: `TestProgress_ElsewhereNamesTheBoundTarget` (leaves bound, the group named, count of open leaves); `…ElsewhereIsEmptyInsideTheSubtree`; `…ElsewhereIsTheNearestGroup` (a bound leaf three levels deep: its parent is named, never the grandparent; a bound group: itself; a loose leaf: itself); `…ElsewhereNotCleanWithAForeignSessionOrGoal`; `…ElsewhereNotCleanOnOneBoundLeafOrANonEmptyGoal`; `TestWatchmanBoard_NoNewTasksWhileAGroupIsElsewhere` (start turn with a named group: `create_targets` refused; after the move: accepted; with a pending move card: refused; the card declined: accepted, and no second card for that group; the owner's turn: accepted; a goal with the agent's own tasks: the card carries both counts); `TestWatchmanBoard_AdoptsACleanGroup` (start turn: acts; later check-in: a card; a group with a parent, a foreign session or another goal inside: a card; a target not in the list: refused; a rerun: refused, no second write).

### 5.2 The state of a line to an agent (D27)

`watchman_agent_line` puts a row into `session_messages`; the deliverer (`internal/sessionmsg/delivery`) pastes it when `sessionline.Gate` lets it. While the gate holds, the row stays `queued` and the reason lives only in the deliverer's memory. The tool answers "Queued", the action shows `applied`, and nothing later says what happened. In the live run three lines waited behind a session in a long run; the cause was not reproduced, and the design below makes it visible either way.

- **Migration:** `session_messages.hold_reason TEXT NOT NULL DEFAULT ''`, `session_messages.failed_at TEXT` (and the table `watchman_long_calls` of 5.4). Every update that fails a row sets `failed_at`. The deliverer writes `hold_reason` when the gate's reason differs from the stored one (not on every 2 s tick) and clears it at delivery or failure. Values: the gate's own (`agent_busy`, `needs_approval`, `prompt_has_text`).
- **Tool result:** "Queued for #N, not delivered yet" with the message id. The action row keeps that id.
- **Data block:** `lines` — Watchman's lines to the goal's sessions that are not delivered, or changed state since the previous turn: session, state, minutes waiting, reason. At most 10.
- **Prompt rule (chat and check-in):** "A line is delivered only when `lines` says so. Do not send the same request again while one waits; read the reason."
- **Chat card:** the card of a `watchman_agent_line` action reads the message row and shows "waiting: the agent is busy", "delivered 12:31" or "not delivered: the session is closed" in place of "applied", with an arrow, a check or the failure icon. `agent_busy` always reads "the agent is busy": the gate returns it for lost events, an unknown state and the 30 s after a submit too. `not_running` reads "not delivered: the session is not running"; "the session is closed" is for `not_found` and `not_a_peer`. A line that may have gone in (its Return was lost, or the daemon stopped mid-way) reads "delivery not confirmed", never "not delivered". The state shows in the goal chat on both devices.
- **Panel:** one line under the task or the root session when a line waits 5 min or more, or failed in the last 24 h and no later line to that session was delivered: "Watchman's line waits 11 min: the agent is busy" / "Watchman's line was not delivered: the session is closed". Only the lines of this goal's own chat count, and the 24 h run from `failed_at`.

Failure: the daemon restarts — the deliverer's memory is empty, the column is not; the first tick computes the same reason and writes nothing; a line held over unsent text in the prompt is not taken while the text is there (the stored reason says so). The session closes while a line waits — the deliverer fails the row with its existing reason, and `hold_reason` is cleared in the same update. The row expires (`QueuedLifetime`) — `failed`, reason as today. Writers of `session_messages.state` and `hold_reason`: the deliverer only (one process, one goroutine per tick); the sender only inserts.

Tests: `TestHeldLineStoresItsReason` (busy agent: `queued` + `agent_busy`; the turn ends: `delivered`, reason empty); `TestHoldReasonWrittenOnceWhileUnchanged` (many ticks, one write); `TestHoldReasonSurvivesRestart` (a new deliverer, no write); `TestWatchmanData_LinesListWaitingAndFailed`; `TestAgentLineResult_SaysNotDeliveredYet`; a Swift test of the card and panel texts for the three states.

### 5.3 The session's replies (D28)

Watchman can message a session and cannot read the answer; 3.2 gives it one reply in the start turn only.

- **New read `session_replies(session_id, limit)`** on the Watchman surface: the last `limit` (1–5, default 3) text replies of the session's agent, newest first, each cut to 2000 runes, with its time. The session must be in the goal's session tree (`InGoalSessionTreeTx`). It reads the session feed, the same reader 3.2 uses for `session_reply`, with the feed's redaction; the result is fenced like every read of the surface (2.6).
- **Data block:** `last_reply` (300 runes and its time) for each armed session of the goal, in every turn.
- The target's description is read with `get_target`, mounted by Task 1.
- **Prompt rule:** "Read a session's answer with `session_replies`. Never ask the owner to paste a session's text. Never tell the owner to open a session you hold."

Failure: no transcript yet, or an agent kind without one — the tool answers "no reply text can be read for #N" (not an error), `last_reply` is absent. The session is outside the tree — refused. A reply is untrusted text: it is fenced, and the bounds of 2.6 hold (a reply cannot start a session or widen a tool).

Tests: `TestSessionReplies_NewestFirstCutAndFenced`; `…OutsideTheGoalTreeRefused`; `…NoTranscriptIsNotAnError`; `TestWatchmanData_LastReplyPerArmedSession`; the prompt test pins the rule.

### 5.4 Working or stalled (D29)

`Activity` (the agent's open tool call) is already read for the panel. It has no start time, and nothing ties the word "stalled" to the stall watch.

- `Activity.Since` — the start of the open call, from the feed's live action; `TaskProgress.NowSince`. The panel's second line of a task reads "Running tests · 14 min" (the existing `WatchmanPanelPlan.Row.note`; a blocked task keeps its own note). Under a minute no duration is shown.
- `TaskProgress.Stalled` — true only when `watchman_stalls` holds a parked row for the task's session and the session does not work now: no open tool call, no running turn (D38); the panel shows "Stalled: no step for 12 min · restarted at 12:31" from that row.
- **Data block:** per session `now`, `now_for_min`, `stalled`.
- **The quiet slot (D12) stays quiet.** The digest of 2.3 takes only values that change with an event: `stalled`, a line's state and reason (5.2), the hash and time of `last_reply` (5.3), the ids of `tasks_elsewhere` (5.1). The tool an agent runs now changes all the time and is not in the digest; nor are minutes. Minutes (`now_for_min`, a line's wait) are computed when the prompt is built and are not in the digest, so a session that only got older wakes no model.
- **A call that hangs.** An open tool call older than 2 h gets one card for the owner, "#N: tests run 2 h 10 min. Restart?". Go files it, in the stall watch's pass of the daemon (`CheckStalls`, every 60 s), with no model call; so it comes with the check-in timer off too, and a check-in restarts nothing by itself. The data block carries `long_call: true` for the session so that Watchman does not ask again in the chat. The flag is not in the digest: the card is Go's, so a long call alone spends no model call, and the flag is read only in a slot that runs for another reason (`TestCheckinDigest_LongCallDoesNotWakeTheModel`); the panel row reads "Running tests · 2 h 10 min · Watchman asked you whether to restart". The card goes stale with its call: the same pass closes it ("the call ended at 12:40, nothing to restart") when the call it names is no longer open or the owner took the session back; a closed card waits on nobody. The card names its call by the tool-use id and the start, as calls of one reply share their start, and both the pass and the owner's yes compare it with every open call: a call that ended restarts nothing and answers with that text, whatever else runs. A yes while the session is still Watchman's hands the new session over as a check-in's restart does (its arming and held handover asks follow); after a "Take back" it is the owner's plain restart.
- **Prompt rule:** "Call a session stalled only when `stalled` is true. A long tool call is work."
- **A check-in's `restart_session`** is refused for a session with an open tool call or a running turn, parked earlier or not (D38): "#N is working (tests, 14 min), not stalled". The owner's own turn is not limited.

Failure: the activity cannot be read — `Activity` is zero as today, no duration, and the refusal falls back on the session-state row (a running turn). The call ends between the read and the restart — the restart is refused once and the next slot decides again. The card of a long call is filed once per call: the call's start and the card's time are stored in a new table `watchman_long_calls(session_id PRIMARY KEY REFERENCES terminal_sessions ON DELETE CASCADE, call_started_at, card_at)` (in the migration of 5.2; `watchman_stalls` describes a stopped session and is not reused). The stall watch's pass alone writes it, by a conditional insert on `call_started_at`, so a restart of the daemon or a killed turn files no second card. The row is deleted, so that the owner can be asked again, when a yes could not be checked (the log or the host did not answer: nothing is stopped), on "Take back", and when a call of the same start stays open after the card's own ended. The stall watch's own rules are unchanged.

Tests: `TestProgress_NowCarriesItsStart`; `TestProgress_StalledOnlyFromAParkedRow`; `TestCheckin_RestartRefusedWhileTheSessionWorks` (open call: refused, parked earlier or not; parked with no open call: acts; owner's turn: acts); `TestCheckinDigest_MinutesDoNotWakeTheModel` (the same state 30 min later: equal digest, no spawn); `TestStallWatch_LongCallFilesOneCard` (2 h: one card with the check-in off; the next pass and a daemon restart: none; a new call: a new card); `TestLongCallCard_ClosesWhenTheCallEnds`; `TestLongCallCard_YesAfterTheCallEndedRestartsNothing`; `TestLongCallCard_YesNamesOneOfParallelCalls`; `TestLongCallCard_YesKeepsTheHandOver`; `TestLongCallCard_YesAfterATakeBackIsTheOwnersRestart`; Swift tests of the note texts.

### 5.5 The judge follows the plan (D30)

The judge becomes due when a sub-target goes `done`/`dismissed`, a review round ends, the agent idles, or the criteria are edited. A target created under the goal or moved into it triggers nothing, so verdicts stayed "the task list is empty" after the tasks arrived. And every run that rewords `why` logs an event.

- `judge_due_at` is also set (the same up-the-tree statement as the status trigger in `internal/db/watchman_judge.go`) when a target is created under a goal's subtree, and when `parent_id` changes — for the old and the new ancestors. The 2 min delay folds a batch of 22 creates into one run.
- `writeVerdict` logs an event only when the verdict or the set of evidence refs changes. A reworded `why` updates the row and logs nothing.

Failure: the write of the target commits and the trigger is part of the same transaction, so neither exists without the other. A run in progress when the trigger fires: `TestJudge_TriggerMidRunStaysDue` already pins that the goal stays due. Writers of `judge_due_at`: the triggers (earliest time wins: they only move it earlier) and the judge loop (clears it at the run's end unless a trigger came mid-run).

Tests: `TestWatchmanGoalsDueOnNewTask`; `…DueOnReparent` (both ancestors); `TestJudge_RewordedWhyLogsNoEvent`; `TestJudge_ChangedEvidenceLogsAnEvent`.

### 5.6 "Done when" is acceptance; tasks are the progress (D24, D25, D33)

Why criteria light up late or never: they are drafted before a plan exists and worded for the whole goal; nothing checks that a criterion can be proven; and the panel, the button and the counters put their count first.

**Links.** Migration: table `watchman_criterion_tasks(criterion_id REFERENCES watchman_criteria ON DELETE CASCADE, target_id REFERENCES targets ON DELETE CASCADE, PRIMARY KEY (criterion_id, target_id))`. New tool `watchman_criterion_tasks(criterion, target_ids)` on the Watchman surface: replaces the links of one criterion (by its position) in one transaction; every target must be a leaf of the goal's subtree; at most 30. It changes no text, no verdict and no `revision`. It acts in the start turn, the owner's turn and a check-in (inside the budget of D21, one call per criterion). `SetTx` (a goal write replaces the criteria) copies the links of a criterion whose text is unchanged. The start-turn rules (3.2) gain: "for each criterion name the tasks that deliver it"; the data block lists criteria with no link.

Today's `Serves` (derived from the judge's evidence after the fact) stays for the task detail; the panel's count reads the links.

**The panel (mockup states 2, 2a, 2b, 7, 8).** Under the counters line of Progress one more line stays, "Done when: 1 of 3" (state 8): the only place there with the criteria count.

| Place | Today | After |
|---|---|---|
| Top of the panel (`WatchmanProgressBars`) | "0 of 3 criteria" and its bar, then tasks | one bar "7 of 10 tasks" and the Working chip |
| "Done when" header | "Done when" | "Done when · 1 of 3" |
| An open criterion with links | "open ›" | "2 of 3 tasks ›", second line "Waits for 8 · Table of sent items" (the first unmerged linked task in board order) |
| All its tasks merged, verdict open, the judge has not run since the last of them merged (`judged_at` older than that merge, or `judge_due_at` set) | "open ›" | "all tasks merged ›", second line "Being checked now" |
| All its tasks merged, the judge ran after that and left it open | "open ›" | "all tasks merged ›", second line "Not shown yet: " and the judge's reason |
| Not met | reason | "not met ›" and the reason, as today |
| An open criterion with no link | "open ›" | unchanged |
| Session's button (`WatchmanArmingCopy.stripGoal`) | "Watchman · 0/3 · 10 h" | "Watchman · 7/10 tasks · 10 h"; no tasks: "Watchman · 10 h"; reached: "Watchman · goal reached" |
| Counters line (`WatchmanSessionCopy.counters`) | "2/5 criteria · 4/7 tasks merged · …" | starts with tasks; no criteria count |
| iPhone list row (`WatchmanPhoneText`) | "1 of 3 criteria · 1 of 4 tasks" | "1 of 4 tasks"; the spoken text starts with tasks and has no criteria count |

`WatchmanArmedState.Progress` gains `merged` and `tasks`. "Goal reached" keeps its rule: every criterion met and every task finished.

**The iPhone (mockup section "iPhone").** The phone shows the same facts and changes nothing (it has no Merging line today and gets none). On the Progress screen (`WatchmanProgressView`): the line under the goal reads "Working · 7 of 10 tasks" with no criteria count; a section "The tasks are elsewhere" with the rows of 5.1 stands above "Tasks"; a task row gets the second line of 5.2 and 5.4 (the run with its duration, the stall, the state of Watchman's line); the section header stays "Done when · 1 of 3"; each criterion row carries the meta and the second line of the table above, and the rewrite row of D25. The third place is the Watchman block of a session (`WatchmanSessionPanel`, `WatchmanLines`, `WatchmanListBlock`): today it draws "N of M criteria" and `WatchmanCriteriaBar`; after, "7 of 10 tasks" and the bar of tasks, and its spoken text starts with tasks. `WatchmanCriteriaBar` is removed: no bar of criteria is drawn anywhere on the phone. With no tasks the block shows "No tasks under the goal yet", as the panel on the Mac does (mockup state 1). When a rewrite holds the goal, the top line of the Progress screen and of this block reads "All tasks merged · 1 criterion needs a rewrite".

**A criterion nothing can show (D25).** The judge's answer gains `checkable` per criterion; `false` means no commit, test, file, review or target could settle it. Migration: `watchman_criteria.uncheckable INTEGER NOT NULL DEFAULT 0`, written by the judge in the same update as the verdict (which stays `open`), reset by an edit of the criterion like the verdict. The panel shows the mark `!`, "rewrite ›" and "No test, review or task can show this. Watchman proposes a wording." The data block carries the mark; Watchman's next turn proposes the new text through `watchman_goal_set` (a card after the start turn, D20). The draft prompt (`defaultWatchmanDraft`) and the start-turn rules gain one sentence: each criterion names one deliverable and can be shown by a commit, a test, a file, a review or a task. A goal with such a criterion is not reached until the criterion is rewritten or removed. So that this never waits in silence: when every task is finished and every other criterion is met, the top line of the panel (and of the phone screen) reads "All tasks merged · 1 criterion needs a rewrite", and Watchman's card with the new wording is already filed (once per criterion and revision: `watchman_criteria.rewrite_card_rev` holds the revision the card was filed for, written in the transaction that files the card, so a killed turn or a rerun files no second one). If the owner declines the card, no new one comes by itself: the row keeps "rewrite ›" and the top line keeps its text until the owner edits or deletes the criterion, or asks Watchman in the chat for another wording (the owner's turn may file a new card). The owner approves the card, or edits or deletes the criterion in the goal editor that exists today; the judge then runs (the edit trigger) and the goal is reached.

Failure: a goal write between the read of the criteria and the link write — the tool addresses the criterion by position and by the `revision` it read, and a stale revision is refused ("the goal changed; read it again"). A linked task is dismissed or moved out of the subtree — the read joins through the subtree, the link no longer counts, and the cascade removes it when the target is deleted. The judge's answer lacks `checkable` (an old prompt override) — treated as true. Writers of the links: the tool, `SetTx`'s copy, the cascades; one transaction each, the last one wins. Writers of `uncheckable`: the judge, and the edit reset of `SetTx`; an edit that lands mid-run wins, as it does for the verdict today (the judge writes with `WHERE id = ? AND target_id = ?` on a row the edit replaced).

Tests: `TestCriterionTasks_ReplaceAndScope` (a target outside the subtree, a non-leaf, a stale revision: refused; 31 targets: refused); `TestSetTx_KeepsLinksOfUnchangedText`; `TestProgress_CriterionCountsItsLinkedTasks` (2 of 3, the waiting task; all merged; no link); `TestJudge_UncheckableIsStoredAndStaysOpen`; `TestRewriteCard_OncePerRevision` (a rerun, a declined card: no second; an edit: a new revision may get one); `TestProgress_HeldOnlyByARewrite` (all tasks merged, the rest met: the flag is set; the card exists once; after the edit the goal is reached); `TestProgress_CheckedNowOnlyBeforeTheJudgeRan`; `TestWATCHMAN07_EditResetsVerdict` gains the mark; `TestWATCHMAN07_OnlyJudgeWritesVerdicts` gains the column; the draft and judge prompt tests on both providers; Swift: the bar, the header, each criterion meta, `stripGoal` in its three forms, `counters`; iPhone: the row, the spoken text, the session block (tasks count, tasks bar, no criteria bar), and each row kind of the Progress screen (elsewhere, a task's second line, each criterion meta, the rewrite row, the top line held by a rewrite).

### 5.7 The owner's decisions in the chat (D31)

"Do all tasks, keep task 8", said to Watchman and passed to the session, is nowhere in Decisions: the count reads `watchman_items` only.

New tool `watchman_decision_record(decision, owner_quote)` on the Watchman surface, in the owner's turn only (a check-in has no owner words: refused). Go keeps `owner_quote` only when it is the owner's whole message of this turn, or one whole answer on a card (ask #3462: the whole message only), then writes a `session_decisions` row (`decided_by = 'owner'`, `target_id` = the goal's target, `owner_quote`; any other quote: the row without a quote); the same decision text for the same target is returned, not written twice. `Progress.Decisions` adds the goal subtree's rows of `decided_by = 'owner'` written by this tool; the panel row reads "You: do all tasks, keep task 8", and today's timeline gets the event. The chat rules gain: "When the owner decides something about the work, record it."

Failure: the quote is neither the owner's whole message nor one whole answer on a card — the decision is recorded without a quote, so a session's text or a fenced read is never shown as the owner's words; a call outside the owner's turn is refused. The turn dies after the write — the rerun returns the stored row. Writers of `session_decisions`: sessions (`record_decision`), and now this tool; rows are append-only, so there is no race to win.

Tests: a test that only the owner's whole message is kept as the quote; `…RefusedInACheckin`; `…SameDecisionOnce`; `TestProgress_CountsOwnerChatDecisions` (and `TestProgress_OwnerMergeIsNoDecision` stays green); a Swift test of the row text.

### 5.8 The merge rule of a goal (D32)

The project's `auto_merge` said "all" while the owner's instruction said only he merges into main; only the prompt held Watchman back.

- **Migration:** `watchman_goals.merge_cap TEXT NOT NULL DEFAULT '' CHECK (merge_cap IN ('', 'umbrella', 'off'))`.
- **Effective mode** = the narrower of the project's `auto_merge` and the narrowest cap of the goals up the tree (`off` < `umbrella` < `all`; an empty cap changes nothing, so it never hides a stricter goal above). One function gives it, `db.WatchmanMergeRuleOn(ctx, q, workbenchID, sessionID, targetID)` (`WatchmanMergeRuleFor` on its own snapshot). All five readers call it and none reads `WatchmanAutoMerge` directly any more: the three callers of `mergeModeFor` (`goal_reached.go`, `twin_guard_merge.go`, `merge_owner.go`) for the item's target, and the guard hook's two reads in `cmd/workbench_watchman_guard.go` (its store interface gains the method) for the session's target. A test greps that `WatchmanAutoMerge(` has no caller outside the settings code and the new function. A read error counts as `off`.
- **The owner's writer is a setting, not a text.** The row under "Merging" in the panel is a menu (mockup state 6) with the modes the project allows and nothing wider: "As the project", "Watchman merges tasks, I merge into main", "I merge everything". A choice writes `merge_cap` through the CLI (`watchtower watchman goal merge-cap`, `updated_by = owner_ui`). From that write on the merge step and the guard hook refuse a merge into the default branch whatever the instruction or the prompt says.
- **Watchman's writer.** `watchman_instruction_set` gains the optional `merge_cap`, so that an instruction "only I merge into main" typed in the chat sets the same field in the same call. It acts only in the owner's turn and only towards narrower; a wider or empty value is refused ("only the owner widens it, in the panel"). In a check-in the tool stays what 2.2 says it is, a card (D8, WATCHMAN-10): Part 5 adds no acting call to a check-in here.
- **Panel:** the row shows the effective mode: "Watchman merges tasks, I merge into main" with the note "Your rule for this goal. The project allows more." With an empty cap it shows the project's mode, as today.
- **Goal reached:** with the effective mode `all` a goal with an umbrella branch is reached only once that branch has landed in the default branch with no work on it since, so the reached-goal report of that mode leaves no umbrella merge to say (`goal_reached.go`).

Failure: the cap narrows while a merge job runs — the job reads the effective mode in the transaction that claims the merge, so a merge not yet claimed is left to the owner and one already claimed finishes. The goal row is deleted (hand-back) — no cap, the project's mode applies, and nothing is armed to use it. The project's `auto_merge` is narrowed below the cap later — the narrower of the two applies, and the menu shows only what is left. Writers of `merge_cap`: the owner's menu and Watchman's tool in the owner's turn; one conditional update each, the last one wins, and Watchman can never write a wider value than the stored one.

Tests: guard `TestWATCHMAN01_GoalCapNarrowsTheMerge` (project `all`, cap `umbrella`: a merge into the default branch is left to the owner and the guard hook denies it; cap `off`: every merge); `TestMergeCap_OwnerMenuWritesAnyAllowedMode`; `TestWATCHMAN01_GuardHookObeysTheGoalCap` (project `all`, cap `umbrella`: both hook paths leave a merge into the default branch to the owner); `TestMergeMode_OneReader`; `TestMergeCap_WatchmanNarrowsOnlyInTheOwnersTurn` (narrow: acts; wide or empty: refused; in a check-in: a card, nothing written); `TestWATCHMAN01_GoalCapHoldsAgainstTheInstruction` (cap `umbrella`, an instruction text that says "merge into main": the merge is still left to the owner); `TestEffectiveMerge_ReadErrorIsOff`; `TestEffectiveMerge_NarrowestGoalUpTheTree`; the Swift test of the Merging line.

## Part 6 — the Watchman chat on the iPhone

Plan Task 36. Mockup: `docs/design/mockups/watchman-chat-iphone/` (approved, ask #3439; D35–D37).

**Why.** The owner reported three problems: with the keyboard open almost no chat is visible; a sent message is processed for a very long time; the sent text shows again after the send. The causes below were **read from the code; nothing was timed** on a phone or a Mac. 6.3 adds the timing that shows afterwards how long the Mac takes to start an answer and how long the model takes.

- **The room.** The goal card and the field keep their height, so only the feed shrinks: `TuneChatPane.screen` (`InboxTuneSheet.swift:222–229`) is a `VStack` of the header and the chat, and nothing in it scrolls or shrinks the header. "Jump to latest" lies on the text because it is an overlay (`ChatFollowingScroll.swift:619–639`).
- **The header over the buttons: not found, not reproduced.** A second reading gave two candidates and no proof. (1) With the keyboard open the fixed parts (the card, the notices, proposals up to 376 pt high, the field) are taller than the space left; a `VStack` that does not fit grows over both edges, so its top goes under the navigation bar. (2) The opaque band at the top of the feed (`BottomUpScroll.swift:88–97`) ignores the safe area. 6.1 removes the conditions of both: above the feed only one 44 pt line stays, with no card, no `WatchmanLines` and no close status, and a test holds that layout with the keyboard open. If the overlap still shows after that, it is a new report, not a finished item.
- **The wait, a busy chat.** `ChatComposerModel.queuesSend` (`ChatComposerModel.swift:324`) holds a message in the phone's memory while any turn has the chat. A check-in can have it for its 15 min lease (`internal/db/watchman_checkin.go:23`).
- **The wait, a free chat.** `tuneTurn` answers only when the child has started (`internal/hub/actions/handlers/tune.go:428`). The child takes the turn lock (`cmd/ai_query_compose.go:404–491`), prepares the whole prompt (`:495–549`), and only then writes the owner row and reports `started` (`cmd/ai_query_persist.go:82–132`).
- **The text.** The bubble appears at once (`ChatComposerModel.swift:357`, `startProvisional`), the field is emptied only on `.applied` (`:386`), so both show the text. A queued text also returns to the field when the running reply fails or the owner leaves the chat (`:523`, `:532`).

**What changes for the owner**

- The chat has its own screen. From the session screen it is one tap more than today.
- After a send the field is empty at once.
- A text message is confirmed at once, also when Watchman is busy or still prepares the answer. After that you can lock the phone or close the app. The answer itself is not faster: the Mac prepares the same prompt.
- Watchman's next check waits until your message is answered. A check that already runs is not cut, so a message can still wait for the rest of it, up to 15 minutes.
- **Stop** ends only the running answer. Messages that wait on the Mac stay there and run next; today Stop, or an answer that fails, puts them back into the field (`ChatComposerModel.swift:523`). You can take a waiting message back; its text returns to the field, its files do not.
- A message that the Mac has runs even when you leave the chat. Today it returns to the field when you leave. If you take the session back, or the goal is reached, while the message still waits, it does not run: its text goes back to the draft of Watchman's chat on the phone that sent it, and a line says so.
- Each waiting message runs on the model you sent it with.
- If a message was too old for Watchman to act on, a line under it says so. Today nothing says it.
- If the Mac cannot start a message, its text comes back to the field with the reason. Its files do not; attach them again.
- "Tower picked it up" becomes "Received" in every chat, the Mac's too.

**Not here.** A faster answer (a smaller prompt, a warm process); the Mac's chat; the Inbox Tune chat and the main chat, except the shared word of 6.4; the goal sheet, Progress and the ⋯ menu's entries; how often a check-in runs.

### 6.1 The chat is its own screen (D35)

- **The session screen** (`SessionScreenContent`, Watchman mode) keeps the goal card (`WatchmanStatusPanel`), gains the row "Chat with Watchman" and shows the "Latest in the journal" card, which today is the empty chat's intro (`WatchmanChatIntro`). The close status, the toast, the goal-reached card and the ⋯ menu stay on it.
- **The chat screen** (`WatchmanChatView`) is pushed by the row. Its header is the goal as one line, 44 pt high, cut at the end; a tap opens the goal sheet. It has the same ⋯ menu and the title with the model pick. Details opened from the chat are pushed over it, so Back returns to the chat. "In chat" on a decision goes to the chat from either screen.
- **The chat starts when its screen opens,** not when the session screen opens. `ChatKey` and the kept draft are unchanged.
- **The way down** (iPhone Watchman chat only): a round button at the right in its own 44 pt strip under the feed, shown only when the reader is above the end. Its label stays "Jump to latest" for VoiceOver. Every other chat keeps today's button; the strip is an option of ChatUI's style, off by default.

Failure: the session is taken back while the chat is open — the chat screen closes to the session screen, which shows the workchat as today; the draft is kept as on any leave. The goal's record is missing for a moment — the header keeps the last goal line and the chat stays (`newChatKey`). A fold on a two-column phone — the push is kept by the navigation (`localPush`) and comes back.

Tests: `WatchmanChatScreenTests` (new, phone): `testSessionScreenShowsCardRowAndJournal`; `testRowOpensTheChatAndTheSessionScreenStartsNone`; `testHeaderIsOneLineWithTheKeyboardOpen` (the parts above the feed are the goal line only, 44 pt); `testNothingAboveTheFeedOverlapsWithTheKeyboardOpen` (hosted in a window of 375 × 667 pt and of 320 × 568 pt, the smallest phone with a zoomed display, with the keyboard's height, two proposals and a notice: the goal line starts at the lower edge of the navigation bar, and the frames of the line, the feed and the field do not cross); `testDetailFromTheChatGoesBackToTheChat`; `testInChatFromAnyScreenOpensTheChat`; `testTakenBackClosesTheChatAndKeepsTheDraft`; `testAFoldKeepsTheChatOpen`; ChatUI `ChatFeedJumpStripTests.testStripTakesItsOwnSpaceOnlyAboveTheEnd` and `.testDefaultStyleKeepsTheOverlay`; `make mobile-shots` compared with the mockup.

### 6.2 The field after a send

**The rule.** The draft stays in the model until the send is `applied`; that is CHAT-01 and it does not change. Only the view changes: in the iPhone's Watchman chat the field shows the draft without the part that is on its way. Text typed during a send shows and stays. An edit in the field is written back after the hidden part, so the hidden part cannot be changed and the cut on `applied` (`remainder`) is always exact.

A send that fails shows its text in the field again, once, with one line: the Mac's reason when it gave one, otherwise "Couldn't send that. Try again." If something was typed meanwhile, the failed text comes first, joined as `putAhead` joins today.

Files sent with a text are hidden together with it while the message is on its way, since its bubble stands for the message, and come back with the text on a refusal. Files sent with no text have no bubble: they stay in the tray, cannot be removed, and Send is held, until the message is applied (they go) or refused (they can be edited again). So the owner always sees the message somewhere, also in a chat opened again and after a relaunch (controller's ruling).

A chat opened again, or a relaunch, while a message is on its way shows its bubble too, once: it goes when the feed has the message, or when the text is back in the field.

| Writer of the draft | When | Who wins |
|---|---|---|
| The owner (`PhoneComposerTextView`) | types | always for the text after the hidden part |
| `ChatComposerModel` | cuts the sent part on `applied`; returns a text on a refusal | `applied` cuts only the sent part; a refusal cuts nothing |
| `InboxTuneSession.adopted`, `draftChanged` | the chat opens | the kept draft fills an empty field only; an owner's edit made before it wins |
| `ChatSendCoordinator` (`settle`, `restore`, `recover`) and `ChatsCenter.keepLateReturn` | a send settles while its screen is closed, or after a relaunch | keyed by the client key: a send that was applied is taken out, one that was refused is put back once |
| The late failure, the Take back of a message and the returned message of 6.3 (new) | the feed shows a taken message of this phone with an `error`; the Mac confirms a Take back | same key rule, by the turn id; put ahead of what is typed |

| Case | What happens | Test (`WatchmanSendTests`, phone, unless named) |
|---|---|---|
| Sent | the field is empty at once, the model still holds the text | `testFieldIsEmptyAtOnceAndTheModelKeepsTheText`; the guard `testChat01DraftStaysUntilApplied` stays untouched |
| Reply, reconnect, view rebuilt | the field stays empty | `testFieldStaysEmptyThroughReplyReconnectAndRebuild` |
| Typed during the send | stays through `applied` and through a refusal | `testTypedTextStaysOnApplied`, `testRefusalPutsTheSentTextBeforeTheTypedOne` |
| Refused | back once, with the reason | `testRefusedSendComesBackOnceWithTheReason` |
| The app is killed before `applied` | `chat_outgoing` has the text; the relaunch sends it again under the same key, or gives it back if the Mac never saw it (`recover`). Hidden while it is on its way | `testRelaunchHidesARecoveredSendUntilItSettles` |
| The answer to the send is lost | one resend under the same key; the Mac answers with the first message | `testLostAnswerResendsOnceUnderTheSameKey`; in a chat opened again `testALostTryNeverOpensTheReopenedChat`, `testALostTryWithNoResendGivesTheTextBack` |
| The chat is opened again, or the app relaunched, before the end | one bubble, the field empty and held | `testAReopenedChatShowsTheBubbleUntilTheMessageShows`, `testARefusalTakesTheReopenedChatsBubble`, `testRelaunchKeepsTheBubbleOfAnAppliedSendUntilItsMessage` |
| Text sent with files | hidden with the text, back with it | `testFilesAreHiddenWithTheirMessage`, `testARelaunchHidesTheFilesOfAMessageWithText` |
| Files sent with no text | they wait in the tray, not removable | `testFilesAloneWaitInTheTrayUntilApplied`, `testRefusedFilesAloneAreEditableAgain`, `testFilesAloneWaitInTheReopenedChatsTray`, `testFilesAloneWaitInTheTrayAfterARelaunch` |
| The same words sent twice, the first one's row late | the row does not take the second one's bubble | `testTheFirstSendsLateRowLeavesTheSecondsBubble` |

### 6.3 The Mac takes a message at once (D36)

**The rule.** In a **Watchman goal chat** a `tune_turn` with mode `send` is never refused because a turn runs.

- **Text only:** the Mac always stores the message first, answers `applied`, and starts it at once when the chat is free. The answer to the phone does not wait for the child or the prompt (`Tune.Start`, `tune.go:428`).
- **With files, the chat is free:** it starts as today, because the child checks the files before the owner row is written; a file it cannot use is refused at once and the phone keeps the text and the files.
- **With files, the chat is not free:** stored and answered `applied`. Before that the Mac checks that the files are there; a missing one is refused at once, as today.

Edit, Regenerate and every Inbox Tune chat keep today's path and are still refused with `conversation_busy`.

**What is stored.** One table in the main database, `chat_taken_turns` (migration 00289, or the next free number): `turn_id` (primary key, `hub-<client_key>`), `conversation_id` (foreign key, `ON DELETE CASCADE`), `device`, `text`, `attachment_ids`, `provider` and `model` (the pick it was sent with; NULL = Auto), `sent_at`, `taken_at`, `attempts`, `error` (empty while it waits). The same migration adds `orchestrator_turns.pick_dropped` (0 or 1, below). The main database, because it is encrypted and the row goes with its chat (Clear, a deleted target). `chat_queued_drafts` is not used: it is a draft of the Mac's own composer, one per surface, without a key, a device or files.

**Taking.** In `tuneTurn`, under the existing `tuneConversationLock` (`tune.go:353`):

1. Look for the turn id among the taken messages and the chat's rows, in one read. Found: `applied`, `already: true`.
2. Text only, or the chat has a waiting message, or its turn lock is held (`Tune.Held`): store the message with its model pick in one short transaction, answer `applied`, wake the drain.
3. Else (files, a free chat) `Tune.Start` as today. If it answers "busy" or `ErrTuneFull` (somebody took the lock, or two children run already): store and answer `applied`.

`applied` for a stored message has no owner row yet, so `owner_message_id` is 0.

**The model of a message.** A waiting message keeps the pick it was sent with. The insert copies it to the row: the pick that came with the send (`routing`), or, when the send has none, the chat's pick at that moment. A pick that came with a send is also written to the chat in the same transaction, as today, so the picker shows the newest one. The child of a taken message reads the pick from its row, not from the chat (`applyModelPick`, `cmd/ai_query_compose.go:721`). So a later pick, from the phone or from the Mac (`SetEmbeddedModel`, `internal/chatstore/model.go:55`), applies only from its own message on.

- **The provider is not offered any more** (gone, or closed by the policy; `OffersPick`, `model.go:40`): the turn runs on Auto, as today. Today only a log line says so. Now the child sets `pick_dropped` on the turn's access row in the transaction that writes the owner row, and the phone shows under the message: "The model you picked is not available now. Watchman answered with Auto." This holds for every turn of this chat, also one that did not wait.
- **The provider is there but refuses the model name:** no list of models is checked, so the reply fails with the provider's error, as today. The message stays in the chat.
- **The pick cannot be read:** the child writes nothing and ends (as `TestQueryCompose_FailedPickReadFailsTheTurn` holds today). It never runs on Auto unseen. This counts as a failed start ("A start that fails for good", below).

At most **five** messages wait in one chat; the sixth is refused with `conversation_busy` and its text comes back with "Five messages wait for Watchman already. Send this one later." Five is a default the owner may change (one constant): each waiting message costs a full turn, so the limit stops a pile that nobody reads, and five is more than one check of 15 min normally collects. The waiting texts of a chat also share 400,000 bytes of its record, as they are encoded in it (three texts of the greatest length in four-byte characters fit): a message that goes over them is refused in the same way, with the same line and no message stored. The count and the size are judged in the transaction that stores the message. Both refusals store the model pick that came with the message, in that same transaction, as every other busy answer does: the phone takes `conversation_busy` as "the pick is stored", so a retry without a pick runs on it. (Controller's ruling, the owner sees it in the pull request.)

**Running (the drain).** One function in the handlers, `DrainTakenTurns`. The hub calls it when a message is stored, when a child ends, on its 5 s tick (`chatTickEvery`, `internal/hub/chat_wiring.go:41`) and when it starts. For each chat it takes the oldest waiting message, if the lock is free, and calls the same `Tune.Start` with the stored turn id and a flag that says "taken" (no content on argv, CHAT-04). One start per chat at a time, in its own goroutine, without `tuneConversationLock`, so a new send never waits for a start. The text goes to the child on stdin and the phone's grants are read at the start, as for every hub turn.

**The hand-over from "taken" to "row" is one transaction:** a child started with the flag deletes the waiting row in the transaction that writes the owner row (`writeOwnerRowTx`, `internal/chatstore/embedded.go:274`). If the row is gone or has an `error`, it writes nothing and ends. So a message is either waiting or in the chat, never both; and it is in neither only after the owner removed it or its text went back to his phone.

**A check-in yields.** A check-in's child, under the turn lock and before it prepares anything (`composeLocked`, `cmd/ai_query_compose.go:495`), looks for a waiting message taken in the last 30 minutes. If there is one, it ends as `conversation_busy`. The daemon already handles that word: the slot is tried again after 5 min, with no failure counted (`internal/daemon/watchman_checkin.go:189`, `internal/db/watchman_checkin.go:29`). So a check never starts ahead of such a message; a message that arrives after that look waits for this one check only. The 30 minutes keep a hub that is off from stopping the checks for ever.

**The age of a message.** The rule `PhoneTurnMaxAge` (10 min, `internal/orchestrator/access.go:48`) stays as it is. The drain hands the child the send time moved forward by the time the Mac held the message, so only the time on the way to the Mac counts. A message held for more than 30 minutes (the Mac slept, the app was off, a long queue) gets no such shift and may only read.

**The owner sees when a message was only read.** Today nothing tells him: only the model gets the refusal (`access.go:190`). The record marks an owner's message whose turn was too old when it started, read from the turn's own access row (`orchestrator_turns.sent_at` and `created_at`), and the phone shows a line under it: "This message waited too long, so Watchman only read it. Send it again if it still counts." This line comes for every turn of this chat.

**Take back of a message.** Under a waiting message of this phone: "Take back". The phone sends `tune_cancel` with the turn id and the new param `waiting: true`; the Mac deletes the row only when it still waits and this phone sent it. Then the text is in the field again, ready to edit. If the owner row is in the chat already, the Mac answers `already: true`, the message stays there and its reply goes on. If there is neither a waiting row nor an owner row, the answer is the same as for a deleted one: so a repeated request is safe after a lost answer. If the drain has written an `error` on the row first, the row is the sender's failed message: `tune_cancel` with `waiting: true` deletes it and answers as for a successful Take back, and a repeat gets the same answer. The text comes back once, by the turn id. (Controller's ruling, the owner sees it in the pull request.) The button shows only after `applied`. Before it asks, the phone keeps the text and the turn id with the chat's draft, marked as "being taken back" and not shown in the field; it shows the text after the Mac's answer. Killed in between, it asks again; a message that is in the chat by then is dropped from the draft.

**Stop.** The phone shows Stop only for a reply to its own message, as today (`TuneChatClient.swift:152–180`), and the hub refuses to stop a check-in (`tuneCancel`, `tune.go:644–677`). So during a check there is Send and no Stop. Stop on a running reply ends that reply; the waiting messages stay on the Mac and the next one starts. A plain Stop that lands on a taken message before its `started` event is a Take back of that message: the row goes by the same conditional delete, the child is stopped, the answer is the Take back's, and the message never runs again; if the owner row is already written, Stop ends the reply as today. (Controller's ruling, the owner sees it in the pull request.) The answer is `already: false` in both cases, so the phone then asks once more with `waiting: true`, and only `already: false` to that request returns the text. Stop on a message still being prepared is refused, and nothing is asked, when the phone cannot keep the text durably. (Controller's ruling, the owner sees it in the pull request.)

**The hand-over ends while a message waits.** The message does not run; its text goes back to the phone that sent it. What the code gives today:

- The chat belongs to the goal, not to the session, and no end of a hand-over deletes it (`tuneChat`, `tune.go:704`, asks no arming). Only a check-in is bound to the hand-over (`armedScope`, `internal/orchestrator/checkin_gate.go:113`). So without the rule below a waiting message would run, and could act.
- One goal can have several sessions. "The hand-over ended" means here: nothing of the goal is handed over any more. When another session of it, or a target above it, is still handed over, the messages wait and run as usual.
- **Which check says so.** The same cover rule as every other Watchman path (4.3a): a session is handed over by its own row, through an armed target, or through its parent session. The check is never narrower than that rule. `WatchmanGoalArmed` (`internal/db/watchman_judge.go:169`) alone is narrower: it reads the rows of the goal and the targets above it, not a parent session outside the goal. So 36b adds one read next to it, `WatchmanGoalCovered`: true when `WatchmanGoalArmed` is true, or when a live session on a target of the goal (`watchmanGoalOwnCTE`) is among the covered sessions (`armedSessionsFrom`, that is `armedSessionsOn`, `internal/db/watchman_arming.go:258`). The walk over parents stays written only there. The drain and the child call this one function; `WatchmanGoalArmed` and its callers do not change. (Controller's ruling, the owner sees it in the pull request.)
- These end a hand-over, by deleting rows of `watchman_arming`: Take back of a session from the phone or the Mac (`TakeBack`, `internal/watchmangoal/handover.go:658`), `watchman disarm` for a target or `--all`, a reached goal (`internal/watchmanact/goal_reached.go:298`), and the upkeep that drops rows of ended sessions (`PruneWatchmanArming`). A check-in's restart moves the row in one transaction, so it ends nothing.
- The phone shows the workchat after that. So an answer is read on the Mac, or on the phone after a new hand-over. The phone still asks for the record by the chat's id when it opens the session, so a returned or failed text reaches the kept draft of that chat without an open chat screen.

The rule is judged in one place, by the reader and not by the writers above, so none of them changes and no future one can forget it: the drain looks at every waiting message on each pass, also in a busy chat, and the message's child looks again in the transaction that writes the owner row. **Take back of the session against the drain:** the first commit wins. If the hand-over ended before the owner row was written, the message goes back. If the owner row was first, the message is in the chat and its reply runs to its end, as a running reply does today. A text sent when nothing is handed over takes the same path: it is stored, answered `applied`, and comes back as "taken back" on the drain's next pass; a message with files does likewise when the chat is busy.

**How the message goes back.** The drain writes the `error` "taken back" (or "goal reached") on the message; the child, if it meets it first, writes nothing and ends, which counts as no failed start. From there it is the late failure below: the sending phone puts the text into the chat's kept draft, once, and deletes the row. The session screen shows once: "Watchman did not get your waiting message. Its text is kept in his chat." Files are not put back. Failures:

- The hub is closed: the message cannot run either, and the first pass after the start returns it. After a new hand-over while the hub was closed, the message waits on and runs.
- The hub dies half-way: the write is one statement, the next pass repeats it.
- A write error: the message still waits, and the child refuses it.
- The hand-over cannot be read, by the drain or by the child: the message does not run on that pass, and the pass counts as a failed start ("A start that fails for good", below). The third one is final: on the 5 s tick three unreadable passes are about 15 s, after which the text comes back to the draft with the failure line, and nothing is lost. (Controller's ruling, the owner sees it in the pull request.)
- Undo of the Take back of the session before the drain's pass (at most 5 s) leaves the message waiting. After the pass the text stays in the draft and the owner sends it again.

**What the phone gets.** Four new fields of `tune_feed`; an older phone ignores them:

- `taken`: the chat's stored messages, oldest first, `{turn_id, text, created_at, started_by, error}`; `[]` when there are none, for a Watchman goal chat only. The feed and `taken` are read in one read transaction. `started_by` is the phone that sent it, as the record already says for a running turn. When the record is too large, older chat messages go first, as today; a taken text is never cut and a waiting message is never left out. As the last resort the oldest failed messages are left out; they stay on the Mac. One chat's record that cannot be built keeps its last published one, and the records of the other chats still go out. (Controller's ruling, the owner sees it in the pull request.)
- `checking`: the lock's holder is a check-in (its turn id starts with `checkin-`).
- `read_only` on an owner's message: its turn was too old to act (above).
- `pick_dropped` on an owner's message: its model was not offered, the turn ran on Auto (above).

A present `taken` tells the phone that this Mac takes messages: the phone then sends at once and queues nothing. The switch is a property of `ChatClient` with the default `false` (as `createsConversationOnTurn`), so no other chat's composer changes. An older Mac sends no `taken`: the phone queues as today.

**An older phone on a new Mac** queues as today while a turn runs. Its send is taken, and it gets `applied` with `owner_message_id` 0, which it reads as "applied, no row yet" (`TuneChatClient.swift:445–450`): the field empties, and the bubble stays with its old word until the row is in the feed. It does not know `taken`: after a relaunch the message shows only when its turn starts, and a late failure is not shown there (a limit of v1, below).

**A start that fails for good.** "Busy", "full" and "stopping" leave the message waiting and are not counted. "Stopping" includes the error a child prints when the hub's stop interrupts it before the owner row. A start that ends in another way without a word (a timeout whose child is gone, a child that died before the owner row), or that could not read the message's model pick or the hand-over, adds one to `attempts`; the third writes the error "couldn't start". An unlinked phone's messages are deleted when it is unlinked, or, when the hub missed that, before one of them would start or go back. A chat keeps its ten newest failed messages: the write of an `error` deletes the older ones. Any other error (the phone's Chat grant is off, a file is gone or cannot be read) is written to `error` at once. A message with an `error` is not tried again. The phone named in `started_by` puts the text into its kept draft, keyed by the turn id, and then sends `tune_cancel` for that turn, which deletes the failed row; only the sending phone may. The line under the field is "Watchman couldn't start this message: <reason>." and, when it had files, "Attach the files again." The files themselves are not put back (a limit of v1).

**Where the time went.** The hub records two more steps in its timing table (`latency_samples`, `internal/hub/state/latency.go:17–21`; sidecar migration 00024 or the next free number rebuilds the table with a wider CHECK, as `00018_latency_steps.sql` did): `taken_started`, from the store to the child's `started`, and `started_text`, from `started` to the first text of the reply (both events pass `tuneRunner.read`, `internal/hub/tune_runner.go:425`). Their `transport` is a new value, `mac`, because nothing travels in these steps and a restarted hub no longer knows how the message came. They hold a time and no content. The steps that exist begin when the Mac reads the action, so the way from the phone to the Mac is not timed; the phone shows it as "Sending…". `watchtower hub diagnostics` shows p50 and p90 of each step, so one can read afterwards whether the wait with the prompt or the model took the time.

| Case | What happens | Test |
|---|---|---|
| A free chat, text only | `applied` before the prompt is prepared; the start follows at once, not on the tick | `TestTuneTurn_FreeWatchmanChatAppliedBeforeThePrompt` (`internal/hub/actions/handlers`; the fake start never ends), `TestTakenDrain_WakeStartsAtOnce` (no tick in the test) |
| A free chat, with files | as today: a refused file keeps the text and the files | `TestTuneTurn_FilesOnAFreeChatStartAsToday`; the existing `TestTuneTurn_UnsupportedFileIsRefused` |
| A busy chat, a file is missing | refused at once, nothing stored. With a full queue the refusal is the sixth message's: the full-queue check comes before the attachment check (Controller's ruling, the owner sees it in the pull request.) | `TestTuneTurn_MissingFileIsRefusedBeforeTaking` |
| A check-in or a reply holds the chat | the message is stored and confirmed without waiting for the turn | `TestTuneTurn_WatchmanSendIsTakenWhileATurnRuns` (`internal/hub/actions/handlers`; the holder never ends in the test) |
| Two sends during one turn | both stored, run in order | `TestTuneTurn_TakenMessagesRunOldestFirst` |
| A sixth message | `conversation_busy`, only its model pick stored; the text is back in the field with the line above | `TestTuneTurn_SixthWaitingMessageIsRefused`; `testSixthMessageComesBackWithItsLine` (`WatchmanSendTests`) |
| Fewer than five long messages fill their share of the record | the next one that does not fit is refused as the sixth is, only its model pick stored; a short one still fits | `TestTuneTurn_WaitingTextsOverTheirShareAreRefused` |
| A check-in starts while a message waits | the check-in gives way, is tried again after 5 min and counts no failure; a message taken more than 30 min ago does not stop it | `TestQueryCompose_CheckinYieldsToATakenMessage`, `TestQueryCompose_CheckinIgnoresAnOldTakenMessage` (`cmd`) |
| The owner picks another model while a message waits, on the phone or on the Mac | the waiting message runs on its own pick, the next one on the new pick | `TestTuneTurn_TakenMessageKeepsItsModelPick` (with a pick, without one, Auto); `TestQueryCompose_TakenTurnRunsOnItsOwnPick` (`cmd`) |
| The stored provider is not offered when the turn starts | the turn runs on Auto and a line says so | `TestQueryCompose_TakenPickNotOfferedRunsAuto` (`cmd`; `pick_dropped` is set with the owner row); `TestTuneFeed_DroppedPickIsMarked` (`internal/hub/slices/sources`); `testDroppedPickLineUnderTheMessage` |
| The stored pick cannot be read | nothing is written, the start is tried again; the third time the text comes back | `TestQueryCompose_TakenPickReadFailureWritesNothing` (`cmd`), `TestTakenDrain_ThirdFailedStartIsFinal` |
| The Mac held the message for 12 min | it may act: the time on the Mac does not count | `TestTakenDrain_HeldTimeDoesNotAgeTheMessage` (test clock) |
| The Mac held it for more than 30 min, or it was more than 10 min on the way | it is answered, may only read, and the owner sees the line | `TestTakenDrain_HeldOver30MinReadsOnly`; `TestTuneFeed_ReadOnlyTurnIsMarked` (`internal/hub/slices/sources`); `testReadOnlyLineUnderAnOldMessage` |
| Take back of a message while it waits | the row is gone, the text is in the field once; only the sending phone may | `TestTuneCancel_TakesBackAWaitingMessage`, `TestTuneCancel_TakeBackIsTheSendersOnly`; `testTakeBackReturnsTheTextOnce` |
| Take back of a message while its child prepares the prompt | the first commit wins: the child finds no row and writes nothing, or the message is in the chat and stays | `TestQueryCompose_TakenRowGoneWritesNothing` (`cmd`); `TestTuneCancel_TakeBackAfterTheStart`; `testTakeBackAfterTheStartLeavesTheMessage` |
| The phone is killed, or the Mac is away, during a Take back of a message | the phone asks again; the text is in one place at the end | `testTakeBackSettlesAfterARelaunch`; `TestTuneCancel_RepeatedTakeBackIsTheSameAnswer` |
| Take back of a message after the drain wrote its `error` | the row is deleted, the answer is a successful Take back, also when asked again; the text is back once | `TestTuneCancel_TakeBackAfterTheDrainsError` |
| Stop on a running reply while messages wait | the reply stops, the waiting ones stay and run | `TestTuneCancel_StopLeavesWaitingMessages` |
| Stop on a taken message while its child prepares the prompt | the first commit wins: the row is gone, the child is stopped, the answer is a Take back's and the message never runs; or the owner row is there and the reply stops as today | `TestTuneCancel_StopBeforeTheStartIsATakeBack`, `TestTuneCancel_StopAfterTheOwnerRow` |
| A check runs | no Stop on the phone; a sent message waits under the line of 6.4 | `testNoStopDuringACheck` |
| The hand-over ends while a message waits (a session, a target, `--all`, a reached goal, the upkeep), in a free or a busy chat | the message does not run; its text is in the chat's kept draft once, and the session screen says so once | `TestTakenDrain_EndedHandOverReturnsTheMessage`; `testSessionTakeBackReturnsTheTextOnce`, `testReturnedMessageLineOnTheSessionScreen` |
| One session is taken back, another session of the goal is still handed over | the message waits and runs as usual | `TestTakenDrain_StillHandedOverRuns` |
| The session is a sub-session with a goal of its own, handed over only through its parent | the message runs; it does not go back | `TestTakenDrain_CoveredThroughAParentRuns` |
| The hand-over ends while the child of the message starts | the first commit wins: before the owner row the child writes nothing, after it the reply runs to its end | `TestQueryCompose_TakenBackBeforeTheOwnerRowWritesNothing`, `TestQueryCompose_TakenBackAfterTheOwnerRowRunsOn` (`cmd`) |
| The hand-over ends while the hub is closed | the first pass after the start returns the message | `TestTakenDrain_EndedHandOverAfterARestart` |
| The return cannot be written | the message still waits and does not run | `TestTakenDrain_FailedReturnRunsNothing` |
| The hand-over cannot be read | nothing runs on that pass; it counts as a failed start, after the third the text comes back with the failure line | `TestTakenDrain_UnreadableHandOverIsAFailedStart` |
| A text, or a message with files in a busy chat, is sent when nothing of the goal is handed over | stored and answered `applied`; the drain's next pass returns it as "taken back", nothing runs | `TestTakenDrain_NeverHandedOverReturnsTheMessage` |
| Undo of the Take back of the session before the drain's pass | the message waits on and runs | `TestTakenDrain_UndoBeforeThePassKeepsWaiting` |
| A message fails for another reason and the session was taken back since | the text is in the chat's kept draft | `testLateFailureAfterTakeBackIsKeptInTheDraft` |
| An older phone sends to a new Mac | the bubble stays until the row comes, one bubble | `testAppliedWithoutAMessageIDKeepsTheBubble` |
| Edit or Regenerate during a turn; an Inbox Tune send | refused as today | `TestTuneTurn_OnlyAWatchmanSendIsTaken`; the existing `TestTuneTurn_BusyWhenTheMacHoldsTheTurn` |
| A send with files: the lock is taken between the check and the start | stored | `TestTuneTurn_StartThatLosesTheLockIsTaken` |
| The host closes after the store, before the answer | the resend finds the row: `already`, one message | `TestTuneTurn_ResendOfATakenMessage` |
| The host closes with messages waiting | they run after the next start of the hub | `TestTakenDrain_RunsAfterARestart` |
| The host closes while the child starts | before the owner row's commit the message still waits and runs again; after it, the taken row is gone and the turn ends as any dead turn does (CHAT-01) | `TestQueryCompose_TakenRowGoesWithTheOwnerRow` (`cmd`; a rolled-back transaction keeps the taken row and writes no message); `TestTuneRunner_StopWhilePreparingIsNoFailedStart`, `TestTakenWiring_StopWhilePreparingRunsOnTheNextHub` (`internal/hub`; the child says an error at the stop) |
| The start times out and the child lives | the lock is held, nothing starts twice; if the turn already exists, the child writes nothing and the leftover row is deleted | `TestTakenDrain_TimeoutStartsNothingTwice` |
| A start error that does not pass | `error` set, no second try | `TestTakenDrain_FinalErrorIsNotRetried` |
| Another version of the chat is picked while the child prepares (`branch_moved`) | the text comes back with "couldn't start", no second try; the next message runs | `TestTakenDrain_BranchMovedReturnsTheMessage` |
| The child dies before the owner row, again and again | two more tries, then `error`; the later messages go on | `TestTakenDrain_ThirdFailedStartIsFinal` |
| The timing cannot be written | the turn is not touched | `TestLatency_TakenSteps` (`internal/hub/state`; both steps are accepted, an unknown one is not), `TestTuneRunner_TimingErrorDoesNotStopTheTurn` (`internal/hub`) |
| Busy again, runner full | still waiting, tried on the next tick (test clock) | `TestTakenDrain_BusyStaysWaiting` |
| The phone was unlinked | its messages are deleted, nothing runs, and nothing of it goes back when the hand-over ends | `TestTakenDrain_UnlinkedPhoneRunsNothing`, `TestTakenTurns_UnlinkedPhonesMessagesAreDeleted` |
| The phone's Chat grant is off | not run; `error` says so | `TestTakenDrain_GrantOffFails` |
| Clear, or the target is deleted | the waiting messages go with the chat | `TestTakenTurns_GoWithTheChat` (`internal/db`) |
| A file waits for more than 7 days | the sweep of unsent files (`sweepStalePendingTx`) skips a file that a taken message names | `TestSweepPending_KeepsATakenMessagesFile` (`internal/chatstore`) |
| The phone is killed, or the owner leaves the chat, after `applied` | nothing is lost: the message is on the Mac, and the feed shows it again | `testLeavingOrRelaunchKeepsATakenMessage` (`WatchmanSendTests`) |
| A late failure | text back once, with the reason; killed between the draft and the `tune_cancel`, it repeats without a second copy | `testLateFailureComesBackOnce`, `testLateFailureRepeatsWithoutADuplicate`; `TestTuneCancel_DeletesOnlyTheSendersFailedMessage` |
| Another phone of the owner | sees the waiting message, never takes the failed text | `testAnotherPhoneShowsButDoesNotTakeTheText` |
| The phone reconnects while the message starts | the same record that drops the entry has the row: one bubble | `TestTuneFeed_TakenAndRowNeverBothOrNeither`; `testOneBubbleFromSendToRow` |
| An older Mac | the phone queues as today | `testWithoutTakenThePhoneQueues` |
| The record is full | old messages go first, then the oldest failed messages; the taken text is whole and every waiting one is there | `TestTuneFeed_TakenTextIsNeverCut`, `TestTuneFeed_FullRecordKeepsEveryWaitingText` |
| Failed messages pile up (an older phone never collects them) | the chat keeps the ten newest | `TestTakenTurns_FailedOnesAreBounded` (`internal/db`) |
| One chat's record cannot be built | it keeps its last one, the other chats' records go out | `TestTuneFeed_OneChatsTakenTextsStopNoOther` |

**Writers and races.** Writers of `chat_taken_turns`: `tuneTurn` (insert), the turn's child (delete with the owner row), the drain (sets `attempts` and `error`, and with an `error` deletes the failed ones over ten; deletes an unlinked phone's rows and one whose turn already exists), the hub's unlink of a phone (deletes its rows), `tune_cancel` (deletes a failed or a waiting one), and the delete of the chat (Clear, a deleted target, the undo of a first goal). The check-in only reads it. No writer of `watchman_arming` writes it.

- **Two children for one message:** the turn lock lets one in, and the owner row's turn id lets it write once.
- **A waiting message against a check-in:** the message wins, whoever is first at the lock: a check-in that has it gives way. Only a check that began before the message was stored runs to its end.
- **A waiting message against the Mac's composer:** the first at the lock wins. The Mac's send is refused as today, or the message waits for that one reply. Both are the owner's own words.
- **The end of the hand-over against the start:** the first commit wins, because the child reads the hand-over in the transaction that writes the owner row.
- **A new model pick against a waiting message:** no race; the message has its own copy.
- **Take back of a message, or a Stop before its reply began, against the start:** the first commit wins, because both delete the same row; the child writes nothing without it.
- **Take back of a message against the drain's `error`:** the drain writes an `error` only on a row that is still there and has none. If the Take back is first, the drain finds no row and changes nothing. If the `error` is first, the Take back deletes the row as the sender's failed message. The text comes back in either case, once, by the turn id.
- **The insert against Clear:** the chat's row is gone, so the insert fails; the phone gets its text back as for any deleted chat (`TestTuneTurn_TakingIntoAClearedChat`).

**Limits of v1:**

- Files of a message that was sent while the chat was busy do not come back with the text (a late failure, a Take back, a returned message); the line says to attach them again.
- The Mac's record does not say that a message had files. When the phone no longer has its own kept copy of the message (after a reinstall, or when the copy cannot be read), the text comes back without the line about the files.
- The Mac's chat does not show a waiting message until it runs.
- A phone with an older app does not see a waiting message after a relaunch, and does not get the text of a late failure or a returned message back. The row stays on the Mac and shows after the app's update.
- After the session is taken back the phone shows the workchat. So a returned text is seen again only after a new hand-over, and an answer that had started before is read on the Mac, or on the phone after a new hand-over.
- A message with files that meets a free chat is not stored, so the end of the hand-over does not reach it: it starts at once, as today.
- The Mac's chat does not show the line about a model that is not available; it runs on Auto there without a word, as today.
- A failed row of a phone that is never opened again stays until ten newer ones push it out, the phone is unlinked or the chat is deleted. So a text that comes back to a phone which stays closed for long can be lost.

### 6.4 "Sending…", "Received", "Thinking…" (D37)

| Line | When |
|---|---|
| "Sending…" | the phone has no word from the Mac |
| "Received" | the Mac's `received` echo came (`tune_turn` joins `ReceivedEchoKinds`), or the send is `applied` and its row is not in the feed, or the message is in `taken` |
| "Thinking…" | its reply runs, as today |
| "Watchman is finishing a check. It answers you next." | `checking` is set; under the oldest message in `taken`. It is true because no check starts ahead of that message (6.3) |
| "This message waited too long, so Watchman only read it. Send it again if it still counts." | `read_only` is set on the message |
| "The model you picked is not available now. Watchman answered with Auto." | `pick_dropped` is set on the message; with `read_only` too, both lines show |

A message sent by another phone of the owner shows the same bubble and line; it has no "Take back" there.

A message with files and no text shows a bubble with the word "Files". (Controller's ruling, the owner sees it in the pull request.)

"Received" is derived, not stored. Its sources are the echo, the `applied` answer and the `taken` entry; the furthest one wins and the line never goes back to "Sending…". The phone drops its own copy in `chat_outgoing` only on `applied`: an echo alone proves receipt, not storage. The phone's bubble goes when the `taken` entry with its turn id, or the row, appears.

The word changes in the shared `ChatProvisionalTurn.receivedLine`, so **every chat says "Received", the Mac's too**, as the owner approved. "Tower picked it up" stays in the phone's session start and session input, which are not chats.

Failure: the host closes after the echo and before the answer — the line stays "Received", the resend after the reconnect settles it; if it is refused, the text comes back (6.2). An older Mac sends no echo for `tune_turn` and no `checking` — "Sending…" until `applied`, and no line about the check.

Tests: `TestDispatcher_TuneTurnGetsAReceivedEcho` (`internal/hub/actions`); `TestTuneFeed_CheckingFollowsTheHolder` (a check-in's holder, an owner's turn, a free lock); `testReceivedFromEchoAppliedAndTaken`, `testReceivedNeverGoesBackToSending`, `testCheckLineOnlyWithAWaitingMessage`, `testEchoWithoutAppliedKeepsTheCopy` (`WatchmanSendTests`); `TuneWireTests` decodes a record with and without the four fields.

### 6.5 Guard tests and inventory of Part 6

| Test | Today | After |
|---|---|---|
| `ChatComposerProvisionalTests` (the caption assertion, "Tower picked it up") | the old word | **fails**: the word is "Received"; the same assertion with the new literal |
| `TestAllTablesExist`, `TestSchemaGolden`, `TestDesktopTestSchema`, the table classes of `internal/aoh/journal` (`classes.golden`) | no `chat_taken_turns`, no `orchestrator_turns.pick_dropped` | **fail** until the new table and column are added to each list that names them; nothing is relaxed |
| `TestReadModelPick`, `…PolicyDropsThePickButKeepsIt` (`internal/chatstore/model_test.go`); `TestQueryCompose_StoredPickPinsTheTurn`, `…UnknownStoredProviderRunsAuto`, `…PinnedPickHasNoFallback`, `…FailedPickReadFailsTheTurn`, `…PickDecidesThePromptsTools`, `TestApplyModelPick_ProviderAndToolsFromOneRead` (`cmd/ai_query_model_test.go`) | a turn reads the chat's pick, once | green: a turn that is not "taken" reads the chat's pick as before; a taken one reads its row, also once |
| `TestLIVE01_ReaderList` | a list of functions that read the chat tables | **fails** if a new function names `chat_messages` or `chat_conversations`: it is added with its reason |
| `TestHubWatchmanChat_RoutesToGoalConversation` (`internal/hub/actions/handlers/watchman_chat_test.go:54`), `TestTuneTurn_RoutingStoredBeforeSpawn` (`tune_test.go:1142`) | a Watchman send starts inside the call; a full runner answers `conversation_busy` | **fail**: the full runner now gives `applied` and a waiting message. This is the approved change of CHAT-01, nothing else: each case gains one call of the drain before it reads the start, the "full" case asserts `applied`, the stored row and no start; the routing and model-pick assertions stay. Their goal must also be handed over: the set-up gains an arming row, no assertion changes |
| `TestHubWatchmanChat_RetrySameClientKeyOneTurn` (`:144`) | a resend makes one turn | **fails** without a drain step between the two sends; gains that step and the arming row, same assertions |
| `TestHubWatchmanChat_PhoneApproveNeedsPermissions`, `…StartRefusals`, `…StartsTheShownGoalsChat` | grants, start | green |
| `TestTuneTurn_WatchmanChatCarriesItsFiles`, `…UnsupportedFileIsRefused`, `…BlankTextNeedsFiles` (`tune_test.go:714–786`) | a Watchman send with files on a free chat | green, untouched: that path does not change |
| `TestTuneTurn_EditResendIsOneTurn`, `…RegenerateResendIsOneTurn` | Edit and Regenerate | green |
| `TestTuneTurn_ModesRefused` | Edit and Regenerate refusals; a plain send's `branch_moved` is a conflict | the plain send's `branch_moved` case moves to a chat that starts directly; the assertion stays (controller's ruling) |
| `TestOrchestratorTurnOrigin_StalePhone`; `TestOrchestratorTurn_StaleQueuedTurnIsReadOnly`, `…StaleAtFullPrecision`; `TestWatchmanTurn_StalePhoneReadsOnly`, `…StaleTurnOnlyReads`; the exact `--turn-sent-at` in `internal/hub/orchestrator_runner_test.go:87` | the 10-minute rule | green: the rule and the runner are not touched, only the drain hands over another time |
| `TestReceivedEchoBeforeHandler` and the two echo cases of `chat_test.go`, `watchman_test.go` (`internal/hub/actions`) | which kinds get an echo | green: they check single kinds |
| `internal/hub/state/latency_test.go` (the CHECK refuses an unknown step), `columns_test.go`, `swift_file_test.go` | the timing table | green: two steps and one transport are added, the columns stay and an unknown step is still refused |
| `testChat01DraftStaysUntilApplied`, `ChatComposerProvisionalTests.testProvisionalAppearsAtSend` | the model keeps the draft until `applied` | green, untouched |
| `ChatComposerQueueTests` | the composer queues during a turn | green: the new property is `false` by default |
| `TestTuneTurn_BusyWhenTheMacHoldsTheTurn`, `…ThirdConcurrentTurnIsBusy`, `…FailedStartWritesNothing`; `InboxTuneSheetTests` (busy, queued and kept-draft cases) | Inbox Tune chats | green: only a Watchman goal chat takes |
| `TestChat04_TuneTurnArgvCarriesNoContent` | content on stdin only | green; gains a case for a taken message |
| `TestQueryCompose_SecondTurnInOneConversationIsBusy`, `…ExistingTurnIdWritesNothing`, `…LockFreedWhenTheProcessDies` | the child's lock and turn id | green |
| `ChatTablesWriteGuardTests` | no Swift write to a chat table | green: Swift does not write the new one |
| `TestTuneFeed_RunningFollowsTheLock`, `…NoRunningReplyBeforeTheHolderWritesIt` | fields of the record | green |
| `TestWATCHMAN04_*`, `TestWATCHMAN06_NoActingImports`, `internal/daemon/watchman_checkin_test.go` | the arming, the imports, the check-in's schedule | green: the daemon already defers on `conversation_busy`; only the child gives that answer in one more case |
| `ChatFeedOnePathTests`, `ChatFeedReadingPlaceTests`, `ChatReadingPlaceMacTests`, `ChatReaderSignalsTests` | the "Jump to latest" button | green: the strip is off by default and the label stays |
| `WatchmanModeTests`, `WatchmanQuoteTests`, `TuneChatPaneRoutingTests`, `ChatTitleMenuPhoneTests`, `ChatReadingPlacePhoneTests`, `DuoFoldStateTests`, `SessionCloseHostedTests` | the phone's Watchman screen | expected green; a case that opens the chat through the session screen gains the tap on the row and keeps its assertions |

**Inventory.** One contract changes, and the owner approved it (E below). **CHAT-01** gets an amendment for the Watchman goal chat on the phone:

- today: a send refused because another turn holds the conversation "writes nothing" and "the phone gets `conversation_busy` and its text back"; "`applied`" means the engine wrote the owner row.
- after: "In a Watchman goal chat a phone's text send, and a send with files that meets a running turn, is stored on the Mac (`chat_taken_turns`) and answered `applied`; `applied` then means the Mac has the message, and its turn starts as soon as the chat is free. The turn's child removes the stored message in the transaction that writes the owner row. If the turn cannot start, the text comes back to the phone that sent it, with the reason; files do not. The owner can take a waiting message back; its text returns to the field. When nothing of the goal is handed over any more, a waiting message does not run and its text goes back to the phone. At most five wait; more, an Edit and a Regenerate are refused as before. The Inbox Tune chat is unchanged." Guards named with it: `TestTuneTurn_WatchmanSendIsTakenWhileATurnRuns`, `TestTuneTurn_FreeWatchmanChatAppliedBeforeThePrompt`, `TestTuneTurn_ResendOfATakenMessage`, `TestQueryCompose_TakenRowGoesWithTheOwnerRow`, `TestQueryCompose_TakenRowGoneWritesNothing`, `testLateFailureComesBackOnce`, `testTakeBackReturnsTheTextOnce`, `TestTakenDrain_EndedHandOverReturnsTheMessage`.

No sentence of CHAT-04, WATCHMAN-04, WATCHMAN-06, LIVE-01 or AGENT-04 changes.

**Docs:** `docs/features/watchman.md`, `mobile-companion.md`, `unified-chat.md` (the word), `README.md` there; `docs/guide/features/iphone-chat.md` (the word) and the guide's Watchman page.

**Owner's choices** (all four answered as recommended, ask #3450):

- **E. CHAT-01 changes as above.** A sent message is safe on the Mac at once. The cost: "sent" no longer proves that the answer starts; a rare late failure brings the text back later, without its files.
- **F. The time the Mac held a message does not count, up to 30 min.** `PhoneTurnMaxAge` protects from an old order that is carried out late. It stays whole for messages that were long on the way. It is weaker in one point: an order can be carried out up to 30 min after the Mac got it; Take back is the owner's way to stop one message. When Watchman only read a message, the line of 6.4 says so.
- **G. A waiting message can be taken back.** Its text returns to the field, so an edit is Take back, change, send. A message whose answer has started stays.
- **H. A message that still waits when the hand-over ends does not run.** This holds when the owner takes the session or the task back, when the goal is reached and when the session ended. Its text goes back to the draft of Watchman's chat on the phone that sent it, and a line says so: a take back means "stop acting for me", and no text is lost. The cost: files must be attached again; the text is seen only after a new hand-over; after an Undo the owner may have to send it again. If another session of the same goal is still handed over, the message waits and runs as usual. A message whose answer has started runs to its end.

## Contracts and guard tests

**Fail and are rewritten (the owner approves the new assertions by approving this spec):**

| Test | Today | After |
|---|---|---|
| `TestNarrowSurfaces_Pinned` (`internal/tools/narrow_surface_test.go`) | ten names in order | the list of 1.1 in order |
| `TestAgent04_WatchmanChatMountsExactlyTheSpecSet` (`cmd/narrow_surface_test.go`) | mounted set = ten; every other tool refused | mounted set = the list of 1.1; every other tool refused; `get_action`, folder, built-ins, Quick Connections still absent |
| `TestChatMode_NarrowSurfaceMountsOnlyItsRow` (`internal/mcp/actions_test.go`) | of the shared tools only `get_agent_session` | the shared tools of 1.1 |
| `TestParseAccess_WatchmanOnlyProposes` (`internal/orchestrator/access_test.go`) | three tools, the rest refused | renamed `…_WatchmanActsInsideItsList`: the list of 2.2; `CardOnly` true for two (for one in the start turn) |
| `TestOrchestratorTools_SeedEqualsWriteTools` | seed 00234 = write tools | seeds 00234 + the new migration = write tools |
| `TestWatchmanTurn_CheckinOnlyFilesCards` (`cmd/mcp_watchman_turn_test.go`) | session calls refused | session calls act on an armed session; refused on a session that is not armed; two tools file cards |
| `TestCheckinRules_PromiseOnlyWhatTheToolsDo` (`internal/watchmangoal/checkin_prompt_test.go`) | pins "each files a card…", forbids "act" | pins the sentences of 2.4; still forbids a promise the tools do not keep |
| the one-live tests of `internal/watchmanact` (`TestStart_OneLivePerTarget`, `…SecondLiveSessionBlocksARestart`, `…SiblingLeafLiveBlocksRestart`, `…LiveInArmedChildBlocksParent`, `TestDrive_NoStartWhileASessionLives`, `…NestedArmedTargetsDriveOnce`, `…TwoPassesAtOnceStartOnce`, `TestDrive_NoStartWhileMergePending`, the three of `fixstart_test.go`) | refuse at one live session | refuse at three; each keeps its case at the limit; "two passes at once" still gives one start per leaf |
| `internal/db/watchman_checkin_test.go:90` | default `2h`, six values | default `30m`, eight values |
| `TestWATCHMAN07_EditResetsVerdict`, `TestWATCHMAN07_OnlyJudgeWritesVerdicts` | verdict, why, evidence | **not weakened:** each gains the `uncheckable` column (reset by an edit; written only by the judge) |
| `TestProgress_ReadsOnlyTheSubtree` (`internal/watchmangoal`) | tasks only from the subtree | stays; `Elsewhere` is a separate field and adds no task to the count |
| `TestProgress_DecisionsAndCorrections` | counts `watchman_items` | also counts the owner's chat decisions of 5.7; the old cases keep their numbers |
| The `stripGoal` cases of `WatchmanArmingTests.swift` | "Watchman · 3/12 · 2 h" | the three forms of 5.6 |
| `WatchmanPanelPlanTests.swift` (`criteriaSentence`, panel rows) | criteria sentence first | the header count and the metas of 5.6; `criteriaSentence` stays for VoiceOver of "Done when" |
| `WatchmanListBlockTests.swift` (iPhone: `row.counts`, `row.spoken`, `criteriaValue`) | "1 of 3 criteria · 1 of 4 tasks" | "1 of 4 tasks"; spoken text starts with tasks; `criteriaValue` stays for the detail screen |
| The narrow-surface tests above (`TestNarrowSurfaces_Pinned`, `TestAgent04_…`, `TestChatMode_…`, `TestOrchestratorTools_SeedEqualsWriteTools`) | the list of 1.1 | the list of 1.1 plus `session_replies`, `watchman_criterion_tasks`, `watchman_decision_record` |
| The judge event tests of `internal/watchmanact` | an event per changed `why` | an event per changed verdict or evidence |

**Stay green, checked in the plan's last task:** `TestAskOnly_FilesCardDespiteExecuteTrust`, `TestWATCHMAN01_*`, `TestWATCHMAN04_*`, `TestWATCHMAN06_NoActingImports`, `TestWATCHMAN07_*`, `TestWATCHMAN08_*`, `TestWATCHMAN09_*`, `TestMCP_NoWatchmanSettingsWrite`, `TestResultsFenced_Watchman*`, `TestProj12_*`, `TestBGAI01_*`, `TestLIVE01_*`, `TestChatMessageInserts_AllLink` (the new chat lines go through the linked insert), `TestStartFromGoal_SubSessionLimits`.

**4.3a:** its own table "Guard tests" and its inventory sentences (WATCHMAN-04, PROJ-13, WATCHMAN-10) are in that section. `TestWATCHMAN04_*` stay green there too and gain rows.

**Part 6:** its own table of guard tests, its docs and its inventory sentence (CHAT-01) are in 6.5.

**Inventory, Part 5:** AGENT-04's list gains the three tool names of Part 5. WATCHMAN-07 gains "and its `uncheckable` mark". WATCHMAN-01 gains "a goal's `merge_cap` narrows what Watchman merges; only the owner widens it". The `TestWATCHMAN01_*` merge tests stay green with an empty cap.

**Inventory:** AGENT-04's paragraph "The Watchman chat's narrow set" gets the new list and keeps "no built-in, no folder mount, no Quick Connection, no connector, no `get_action`; a new name needs the owner's approval". WATCHMAN-01 gains "the chat's session tools use the same limit list". A new entry WATCHMAN-10: "a check-in acts only on armed sessions, inside the hard limits and the bounds of 2.6, at most ten times a turn; after the start turn the goal and the instructions change only by a card" (with the addition of 4.3a for a sub-session covered through its parent). Each has a guard test named `Test<Module>NN_…`.

**Docs:** `docs/features/watchman.md` (chat tool set, check-in, start path, drive, v1 limits), `docs/features/agent-bus.md` (the Watchman reader, the `merge:` claim rule, the wake rule), `docs/features/README.md`, `docs/guide/features/watchman.md` (it is at its 8 KB cap: sentences are replaced, not added).

## Promises, tasks and tests

Each task runs in its own worktree from the umbrella branch and names its packages. `Depends on` is by task number.

| # | Task | Promise | Test (new unless named above) | Depends on |
|---|---|---|---|---|
| 1 | Mount the existing reads; the three guard tests; AGENT-04 text | 1.1 | the three rewritten tests; `get_ask`/`get_review` deliver nothing on the surface | none |
| 2 | A goal with no workbench reads nothing | 1.2 | `TestNarrowSurface_NoWorkbenchRefusesWorkbenchTools`; moved target mid-pin gives the refusal | 1 |
| 3 | `session_work`, `session_file` | 1.3, D23 | outside the goal tree refused; folder gone; git killed at the limit (a stub `git`, its group reaped); path escape and secret file refused; paging; a failing `gh` stub gives the stored PR with `stale` | 1 |
| 4 | Migration (`watchman_channel_cursors`, `channel_posts.from_watchman`); `read_goal_channel`, `watchman_channel_post`; `channel_unread` and `claims` in the data | 1.4 | own cursor does not move a session's; a session reads Watchman's post with its author; a post outside the subtree refused; schema tests | 1 |
| 5 | `chatRules` rewrite | 1.5 | prompt test pins the new rule and the absence of the old one | 1 |
| 6 | One `HardLimit`; `answer_ask` checks question and answer; start prompt checked; restart brief names the actor | 2.1 | one table of limit texts run against the twin and each chat tool; a guard `TestWATCHMAN01_ChatToolsUseTheTwinsLimits` | none |
| 7 | `Allows` list, `CardOnly`, armed-only scope, budget, seed migration, the bounds of 2.6 | 2.2, 2.6, D8–D10, D21, D22 | the rewritten access and turn tests; `TestWATCHMAN10_CheckinActsOnlyOnArmed`; eleventh call refused; trust `ask` gives a card; no deadlock on the apply lock; each bound of 2.6 (a message from a check-in is marked Watchman's and the session's main push is still parked; knowledge refused, start with a prompt refused, `answer_ask` parked where the twin parks); the twin and a check-in on one ask: one answer, the other "already answered" | 6 |
| 8 | One acting call per slot, tool and subject | 2.5, D21 | kill after the first call, rerun **with other argument text**: one message, one start, one post; a second subject passes | 7 |
| 9 | `15m`/`30m` on every hop of 4.1's list, default, due-time migration; the digest with branch heads and PR state | 2.3, D11, D12 | settings tests; migration moves only goals of workbenches with no stored value; a changed check summary or comment count from a `gh` stub makes the slot run; a failing stub does not | none |
| 10 | No change, no model call | 2.3, D12 | equal digest → no spawn, no line; changed → spawn; death before the digest write → one extra turn | 9 |
| 11 | Check-in prompt | 2.4 | the rewritten prompt test | 7 |
| 12 | Mac and iPhone pickers, copy, guide page | 2.3 | the model tests of both pickers | 9 |
| 13 | Draft reads targets, plan, prompts, report | 3.1 | source test with each input present and missing | none |
| 14 | Hand-over message text; start-turn rules; the goal tool acts once; the first check-in also fires on the session's stop; the silent session | 3.2, D20 | message text; start rules only in the first turn; migration `watchman_goals.start_done_at` with every existing row filled (schema tests); `watchman_goal_set` acts while it is empty and files a card after; a goal that existed before the migration gets a card; the start turn cannot change a setting; restore from the action row; stop before 5 min pulls the due time; no reply → one reminder, then one "No tasks" line | 7 |
| 15 | "Under control" line | 3.3, D4 | 12 leaves → 12 listed; 80 → 50 and "30 more"; no leaves → no line; written once per change | none |
| 16 | Board writes scoped to the goal | 3.4, D18 | outside the subtree refused; `done` refused; rerun creates once | 7 |
| 17 | Setting `parallel_sessions` on every hop of 4.1's list (Go store, CLI, tower interface and golden, hub record, Mac, Kit, iPhone); live count in the check and the claim; cap 30; all start paths | 4.1, D13 | settings tests (values, default, `1` behaves as today) in `internal/db`, `cmd`, `internal/watchman`, `internal/watchmanact`, the hub slice test, `WatchmanProjectSettingsTests`, `WatchmanSettingsModelTests`, the golden round trip and `make gen-interface-check`; the rewritten one-live tests; two processes at the limit give one start (two connections on one file); `startNext` and a check-in's start refused at the limit; the owner's chat start not refused; a sub-session not counted | none |
| 18 | The drive binds a leaf; `WatchmanTargetBusy` narrowed | 4.2, D14 | three leaves → three sessions on three leaves over three passes; a `waiting_fix` leaf blocks only itself; the final merge blocks all | 17 |
| 19 | Stall restart and fix session under the count; the wake rule | 4.1 | restart with two live siblings starts; a restart at and above the limit starts (three owner sessions live); a new start at the limit parks; wake allowed under the limit; the stall watch and a check-in restart one session: one start | 17 |
| 20 | A sub-session without a target is bound to its parent's target; the one-time pass | 4.3, D16 | child is covered (brief line, stall watch, chat line); no new target; the parent's leaves give one merge item, not two; the pass is repeatable | 17 |
| 21 | Migration `targets.blocked_by_plan`; holds from `Depends on:` | 4.4, D15 | chain of three; never overwrites an agent's or the owner's hold; a hold cleared by another writer clears the flag; missing plan sets nothing; schema tests | 18 |
| 22 | The `merge:` claim line in the brief and the 10 min release | 4.5 | brief text; sweep releases after 10 min without a run and not before | none |
| 23 | Close after the merge | 4.6, D17 | closed when all four conditions hold; kept with a live child, unmerged work or a shared worktree; stop-then-crash closes on the next pass; a close against a running `finish_session` is a no-op | 18 |
| 24 | Docs, inventory entries, the "stay green" list run once | Contracts | the guard tests named above | all |
| 25 | Tasks elsewhere: the read, the data field on every hop, the move through `update_target`, the refusal of `create_targets` while a group is named | 5.1, D26 | the seven tests of 5.1; the three hop tests of the Part 5 intro for `Elsewhere` | 16 |
| 26 | Migration (`session_messages.hold_reason`, the table `watchman_long_calls`); the deliverer stores the reason; `lines` in the data and on every hop; tool result; prompt rule | 5.2, D27 | the Go tests of 5.2; the three hop tests for the line state; schema tests | none |
| 27 | `session_replies`; `last_reply` in the data; the prompt rule | 5.3, D28 | the tests of 5.3 | 1, 14 |
| 28 | `Activity.Since`; `Stalled` from the parked row; a check-in's restart refused for a working session; the digest fields; the card of a long call (filed by the stall watch, closed with its call, rechecked on yes); the fields on every hop | 5.4, D29 | the Go tests of 5.4; the three hop tests for `NowSince`, `Stalled`, `long_call` | 7, 26 |
| 29 | Judge due on a new or moved task; an event only on a changed verdict or evidence | 5.5, D30 | the four tests of 5.5 | none |
| 30 | Migration (`watchman_criterion_tasks`, `watchman_criteria.uncheckable` and `rewrite_card_rev`, the tool's seed row); the rewrite card once per revision; `watchman_criterion_tasks`; `SetTx` keeps links; the judge's `checkable`; the draft and start-rule sentences; the progress fields | 5.6, D24, D25, D33 | the Go tests of 5.6; the two WATCHMAN-07 guards with the new columns; the three hop tests for the criterion fields; prompt tests on both providers; schema tests | 7, 14 |
| 31 | The panel on the Mac: the task bar, "Done when" header and metas, the rewrite row, the task's second line, the line state, "The tasks are elsewhere", the card of an agent line | 5.1, 5.2, 5.4, 5.6 | `WatchmanPanelPlanTests` and the copy tests named in 5.2, 5.4, 5.6; `make desktop-shots` of the panel compared with the mockup | 25, 26, 28, 30 |
| 32 | The session's button, the counters line, the iPhone row, session block and Progress screen | 5.1, 5.2, 5.4, 5.6, D24 | the `stripGoal` cases; `counters`; `WatchmanListBlockTests`; the row kinds of the phone's Progress screen; `make mobile-shots` compared with the mockup | 25, 26, 28, 30 |
| 33 | `watchman_decision_record` (with its seed row); Decisions count; the panel row | 5.7, D31 | the tests of 5.7 | 7 |
| 34 | Migration `watchman_goals.merge_cap`; the CLI verb and the panel's menu; `watchman_instruction_set` param; the effective mode in the five readers (the guard hook in `cmd/workbench_watchman_guard.go` included); the Merging line | 5.8, D32 | the tests of 5.8, the new WATCHMAN-01 guards; `TestSubSession_GuardUsesTheParentsMergeCap` (4.3a); `make desktop-shots` of the menu compared with the mockup | 7, 37 |
| 35 | Docs, guide page, inventory text of Part 5, the "stay green" list run once more | Contracts | the guard tests named above | 25–34 |
| 36a | The iPhone's Watchman chat on its own screen, the field after a send, the word "Received" and the early echo of `tune_turn`. | 6.1, 6.2, 6.4 without `taken` and `checking`; D35, D37 | the tests of 6.1 and 6.2 except the late failure; `testReceivedNeverGoesBackToSending`, `testEchoWithoutAppliedKeepsTheCopy`, `TestDispatcher_TuneTurnGetsAReceivedEcho`; `ChatComposerProvisionalTests`; `make mobile-shots` compared with the mockup | 32 |
| 36b | The Mac takes a message at once, in Go: migration `chat_taken_turns`, taking, running, failures, the check-in that yields, each message's own model pick, the age rule, Take back of a message, the end of the hand-over, the record's new fields, the timing samples (sidecar migration) | 6.3, 6.4 (the Go half); D36 | the Go tests of 6.3 and 6.4; schema tests; the Go rows of the table in 6.5 | 32 |
| 36c | The phone sends at once and shows a waiting message, a late failure, the check line, the read-only line, the line about the model, Take back of a message and the line about a returned message | 6.3, 6.4 (the phone half); D36 | the `WatchmanSendTests` and `TuneWireTests` cases of 6.3 and 6.4; the frames of section F of the mockup | 36a, 36b |
| 36d | Feature notes, guide, the CHAT-01 text with the number of the approving ask, the table of 6.5 run once more | 6.5 | the guard tests of 6.5; `go test ./docs/guide` | 36a–36c |
| 37 | A sub-session is handed over with its parent: the walk, the split of merge authority, the prune, one Take back and its Undo for the replaced sessions too (migration `watchman_arming.replaced_by_session_id`, `watchman_takebacks.replaced`), the check-in tools, the stall watch, the start of a sub-session, the Mac reads and texts, the hub record and the iPhone texts, docs and inventory. 4.3a is approved (ask #3445) | 4.3a, D34 | the `TestSubSession_*` tests, the `TestCheckin_*`, `TestStall_*` and `TestPruneWatchmanArming_*` tests and the Swift tests named in 4.3a, except `TestSubSession_GuardUsesTheParentsMergeCap` (Task 34); schema tests; its "Guard tests" table, run once before any code | 7, 20 |

## Questions for the owner

None is open. The design of Part 6 is approved (ask #3439) and its choices E–H are answered as recommended (ask #3450): CHAT-01 changes for the iPhone's Watchman chat (E), the time the Mac held a message does not count, up to 30 min (F), a waiting message can be taken back (G), and a message that still waits when the hand-over ends does not run and its text goes back (H). The text is in 6.5. Section 4.3a with its choices A–D is approved (ask #3445). The design of Part 5 is approved (ask #3402; the Merging menu and the iPhone, ask #3406). Ask #3392 answered: check-in every 30 min (D11), the live limit is a project setting (D13), the goal in the start turn is written by Watchman once (D20).
