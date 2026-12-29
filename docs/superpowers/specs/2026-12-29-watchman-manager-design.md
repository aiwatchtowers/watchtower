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
| D11 | `checkin_every` gains `15m` and `30m`; the default becomes `30m`. A workbench that stored a value keeps it | ask #3392 |
| D12 | A check-in whose data did not change since the last one makes no model call and writes nothing: no chat line, no push. The owner sees no trace of a quiet slot | this spec — the owner sees it here |
| D13 | The number of live sessions Watchman itself keeps per armed target is a project setting, `parallel_sessions`: `1`–`6`, default `3`. Its daily start cap grows from 10 to 30 (a constant). The owner's own start from the chat keeps today's limits (6 live sub-sessions, no daily cap). A restart replaces one session with one and is never refused by this limit | ask #3392 ("Настройка проекта"); the values, the cap and the restart rule are this spec's — the owner sees them here |
| D14 | One parallel session works one leaf. Watchman picks the leaf, not the agent | this spec — the owner sees it here |
| D15 | Two leaves run in parallel only when neither is held by the other; holds come from the plan's `Depends on:` lines. Watchman never guesses independence from file names | this spec — the owner sees it here |
| D16 | A sub-session started by an armed session without a target is bound to its parent's target, so it is covered. No new leaf is made for it, and it does not count in `parallel_sessions`: with helpers the live sessions under a goal can be more than the setting, bounded by the sub-session limits (depth 3, 6 live per parent). Arming still does not pass from parent to child | this spec (the tail #3907 left: decision #873) — the owner sees it here |
| D17 | Watchman closes a session after its leaf is merged and its worktree is clean | this spec — the owner sees it here |
| D18 | Watchman may create and update targets under its goal only | this spec — the owner sees it here |
| D19 | No change to the hand-over sheet. The draft reads more; the task list is shown in the chat | this spec — the owner sees it here |
| D20 | The interview happens after the hand-over, not in the sheet. In the start turn Watchman rewrites the goal text and the criteria by itself, once; the chat shows the old and the new text, and the owner's "restore the goal" in the chat puts the old one back. Every later change of the goal is a card. Goals handed over before this change never get a start turn | ask #3392 ("Сам, один раз"); the last sentence is this spec's |
| D21 | A check-in turn makes at most 10 acting calls, and at most one per tool and subject (a session, an ask, a channel) | this spec — the owner sees it here |
| D22 | A check-in does not read the knowledge base (mail, Slack, documents): the one place where the timer's turn has fewer reads than the owner's turn. It starts a session only from a target, with a brief built by Go | this spec, a safety bound of 2.6 — the owner sees it here |
| D23 | `session_work` asks GitHub for the PR's state, checks and review comments; when that fails it returns the stored rows and says they are old | this spec, from D3 — the owner sees it here |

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

- **The child is killed in the middle of a turn** (lease 15 min, host closed, restart). The retry of the slot is a new model run and may word its arguments differently, so the guard is not a hash of the arguments. Each acting call of a check-in is recorded with the slot's turn id (`checkin-<target>-<slot>`), its tool and its **subject**: the session for the session tools, the ask for `answer_ask`, the channel for a post, the goal for `create_targets`, the target for `update_target`. A second call with the same slot, tool and subject is refused with "already done in this check-in" and the stored result. So one slot sends one message to a session, starts one session per target and posts once per channel, whatever the text. A call that was claimed but not finished (`executing`) is finished or failed by the existing apply recovery, never run twice.
- **The owner's turn and a check-in at once.** One chat, one turn lock; the check-in already retries in 5 min when the chat is busy. The apply lock of a tool (`orchestrator/tools.go`) is taken inside the turn; task 7 proves with a test that a check-in turn does not deadlock on it.
- **The twin and a check-in answer the same ask.** Both write through the ask's conditional update (open → answered). The first wins; the second gets "already answered". The owner's answer always wins (WATCHMAN-02).
- **The stall watch and a check-in restart the same session.** Both go through the start path: its lock and its claim keyed by `Replacing`. The second is refused by the retry rule (10 min).
- **A check-in closes a session that an agent's `finish_session` is finishing.** `close_session` re-reads the row inside its transaction; a row already closed is a no-op.

Each of these four races has a test (tasks 7, 8, 19, 23).

### 2.6 Untrusted text and acting in one turn

A check-in reads text that other people and agents wrote (comments, channel posts, files, PR comments) and then acts with no owner present. The fence and the prompt rule are not a guarantee. The bounds below are in Go and hold whatever the model was told:

- No knowledge base in a check-in (D22): `search_knowledge` and `get_knowledge_document` are refused for origin `watchman`. Mail and Slack text never enters a turn that acts alone.
- Session tools act only on armed sessions of this goal (2.2).
- `start_project_session` in a check-in takes a `target_id` under the goal and nothing else: no `prompt`, no folder, no agent. Go builds the brief, as the drive does.
- `answer_ask` in a check-in runs the twin's whole decision path of `twin_ask.go` after the limit check: the light label (parked fails closed), a review left to the owner, a criterion set to "owner". What the twin would park, the check-in cannot answer.
- Every text Watchman sends (`message_session`, `watchman_agent_line`, a post, a target's text) passes `HardLimit`. This is a filter over text (patterns), not a guarantee: an order worded another way passes it.
- The guarantee is on the receiving side and exists today. A message from a check-in arrives marked as Watchman's, never as the owner's. What the session then tries to run goes through the permission path of an armed session: `watchman.CheckLimits` on the command itself (main-ref push, merge and rebase, tag, release, TestFlight, force push, an outward send, a delete outside the folder are parked for the owner). A Codex session's prompts stay the owner's, as today. This spec changes neither.
- Board writes stay under the goal and cannot finish a task (3.4). The instructions change only by a card. The goal changes only by a card, with one exception: the start turn (3.2, D20) writes the goal text and the criteria once. There it cannot touch the project settings (who merges, who approves), cannot remove a criterion marked "owner", and the text passes `HardLimit`.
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
- **The column.** `watchman_goals.start_done_at TEXT NOT NULL DEFAULT ''` is new: one SQL migration (`ADD COLUMN`), mirrored in `schema.sql`, the schema snapshot and the Swift test schema. The same migration sets it to the migration's time on **every existing row**, so a goal handed over before this change never gets a start turn and its goal changes only by a card. Writers: the hand-over (`''` on a new goal row; a re-arm of a goal that has a value keeps it) and the check-in runner (the time, in the transaction that persists the start turn's reply). No race: the runner holds the slot's lease.
- **Restore.** The applied action row of the start turn's `watchman_goal_set` keeps the replaced goal and criteria. "Restore the goal" in the chat is an owner turn: `watchman_goal_set` with the stored text, as today. No new control.
- **The start turn dies.** `start_done_at` is set when its reply is persisted. A retry of the slot is still the start turn; the subject rule of 2.5 keeps it from acting twice.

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
  - Hub record for the iPhone: `internal/hub/slices/sources/watchman_session.go` (a field `parallel_sessions` beside `checkin_every`). A phone build that does not know the field ignores it; a tower that does not send it reads as `3` on the phone.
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

`start_session` called by an armed session without `target_id` binds the child to **the parent's target**. The child is then covered as any session on a target under an armed target: brief line, Stop guard, permission evaluation, stall watch, chat lines. No leaf is created, so a helper (a CI watcher, a reviewer) leaves nothing on the board and nothing in "Under control". Arming is still read from the session's own target; no walk over parents.

Two sessions on one target: the finish gate and the merge step take a target's leaves for the **root** session of that target only (`WatchmanSessionLeaves` skips a row with `parent_session_id` whose parent is bound to the same target). A child reports to its parent with `finish_session`, as today.

The twin pass does the same binding once for a live child of an armed session that has no target (sessions started before this change).

Failure — the start fails after the binding was chosen: no session row exists, so nothing is left behind.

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

**Stay green, checked in the plan's last task:** `TestAskOnly_FilesCardDespiteExecuteTrust`, `TestWATCHMAN01_*`, `TestWATCHMAN04_*`, `TestWATCHMAN06_NoActingImports`, `TestWATCHMAN07_*`, `TestWATCHMAN08_*`, `TestWATCHMAN09_*`, `TestMCP_NoWatchmanSettingsWrite`, `TestResultsFenced_Watchman*`, `TestProj12_*`, `TestBGAI01_*`, `TestLIVE01_*`, `TestChatMessageInserts_AllLink` (the new chat lines go through the linked insert), `TestStartFromGoal_SubSessionLimits`.

**Inventory:** AGENT-04's paragraph "The Watchman chat's narrow set" gets the new list and keeps "no built-in, no folder mount, no Quick Connection, no connector, no `get_action`; a new name needs the owner's approval". WATCHMAN-01 gains "the chat's session tools use the same limit list". A new entry WATCHMAN-10: "a check-in acts only on armed sessions, inside the hard limits and the bounds of 2.6, at most ten times a turn; after the start turn the goal and the instructions change only by a card". Each has a guard test named `Test<Module>NN_…`.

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
| 14 | Hand-over message text; start-turn rules; the goal tool acts once; the first check-in also fires on the session's stop; the silent session | 3.2, D20 | message text; start rules only in the first turn; migration `watchman_goals.start_done_at` with every existing row filled (schema tests); `watchman_goal_set` acts while it is empty and files a card after; a goal that existed before the migration gets a card; the start turn cannot change a setting or drop an "owner" criterion; restore from the action row; stop before 5 min pulls the due time; no reply → one reminder, then one "No tasks" line | 7 |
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

## Questions for the owner

None open. Ask #3392 answered: check-in every 30 min (D11), the live limit is a project setting (D13), the goal in the start turn is written by Watchman once (D20).
