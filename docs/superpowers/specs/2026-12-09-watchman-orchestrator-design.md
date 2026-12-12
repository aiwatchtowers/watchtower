# Watchman v2 — the project console (orchestrator)

Target #2731, umbrella #2729 «Вочмен v2» (`feature/watchman-v2`). Siblings: #2730 product/project settings (`2026-12-08-watchman-settings-design.md`), #2732 the Watchman mode inside a session (`2026-12-09-watchman-mode-design.md`).
Approved mockup: `docs/design/mockups/watchman-orchestrator/index.html` (ask #2263); its Project setup screens and the phone's setup card were redrawn after asks #2299 and #2347, and D14.

## 1. What it is

Today Watchman has no working surface: it can only be configured, its journal sits in the Inbox, and nothing lets the owner ask "what is going on in this project" or steer sessions from one place. This spec gives each workbench a **Watchman tab** — the project's console:

- a short **Now** paragraph about the whole project;
- one **feed**: what each session's Watchman decided (folded per session), the coach's suggestions for this project, and the owner's conversation with the **orchestrator** — a chat that reads the whole project and acts on it: starts, stops, restarts and messages sessions, hands a session to the Watchman or takes it back, moves targets, edits the project setup;
- a **Project setup** page behind a gear: the task workflow (session instructions, target procedure, `workflow.md`), the board columns, and the project's Watchman switches.

The same tab exists on the iPhone, over the relay.

## 2. Decisions

| # | Decision | Source |
|---|---|---|
| D1 | The orchestrator acts by itself — no confirmation cards — inside a turn the owner's message started. Hard limits still block (merge into main, push to main, tag, release, TestFlight, outward messages). The chat has no tool that reaches other people (D24). | ask #2230 «Всё сам»: "only the hard limits hold (main, release, outward)" |
| D2 | It acts only on the owner's command; it has no background initiative. Project autonomy stays the twin's (autofinish, drive). | ask #2230 |
| D3 | The summary is one paragraph for the project; per-session rows are not repeated (the sessions panel on the left already shows them). | ask #2230; drawn so on the approved mockup (#2263) |
| D4 | The owner always wins; the orchestrator (owner's command) outranks the autonomous twin. | ask #2230 |
| D5 | The chat runs in the Go chat stack (no shell, no file writes), the same conversation on the Mac and the iPhone. | ask #2233 «A» |
| D6 | One chat per project. | ask #2233 |
| D7 | An ask the orchestrator answers on the owner's command is never a learning source for the twin. | ask #2233 «Нет» |
| D8 | Each turn gets the fresh project state; history older than 14 days is deleted; a Clear button empties the chat. | ask #2253 |
| D9 | The orchestrator hands a session to the Watchman and takes it back by itself; WATCHMAN-04 and AGENT-07 are amended for it (§8). | ask #2236 «Сам, правим контракт» |
| D10 | Placement: the workbench header capsule becomes **Session \| Board \| Watchman**, the tab opens in the centre pane; the sessions panel and the asks panel stay. Files leaves the capsule: a file tab appears only while a file is open and closes with ✕. | owner, ask #2260 |
| D11 | Structure: the feed is the main screen; the gear opens **Project setup**. | ask #2260 |
| D12 | Into the console move: Agent Settings whole (it becomes Project setup), board column editing, the Watchman journal (out of the Inbox; the Inbox keeps only "waiting for you"), the coach's project suggestions. | ask #2260 |
| D13 | The chat edits the project setup on command at once, with an undo line in the feed. Product-level settings are never touched from the chat, with one exception: the chat may **add** a hard limit (it applies to all projects; undo removes only the limit that action added; built-in limits are never removed; the owner removes others in Project setup → Watchman). | ask #2260; hard limits by chat — ask #2299 (#2730's design) |
| D14 | On the phone the setup is read-only in v1, except who merges (`auto_merge`), which #2730's picker writes, and who approves the design, the spec and the plan (`review_design`, `review_spec`, `review_plan`), whose rows #2732 adds to the same view, and the project goal, which the same view edits. The chat is full; the feed shows every entry, its buttons are per D21. | ask #2260, mockup #2263; the `auto_merge` and goal exceptions come from #2730 (its D14, ask #2299) and are **for the owner to confirm in this review**; who approves: ask #2347 (#2732's checkpoints spec) |
| D15 | The project has no Watchman on/off switch: the console and its chat always work. The project keys are `auto_merge` (`off \| umbrella \| all`) and #2732's `review_design`, `review_spec`, `review_plan` (`me \| watchman`); the sleep window is gone. | asks #2299 (#2730), #2347 (#2732) |
| D16 | The Now paragraph is a background model call: with background AI paused it is not rebuilt by itself (the card says "paused — Refresh to update"); Refresh still works, being the owner's gesture. | this spec — follows the background-AI-consent contract; **for the owner to confirm in this review** |
| D17 | The Home Watchman tile keeps its look; its "Journal ›" (whose target, the Inbox journal, moves per D12) opens the Watchman tab of the workbench with the newest twin item. | this spec — consequence of D12; **for the owner to confirm in this review** |
| D20 | Raising autonomy from the chat (`auto_merge` toward "Watchman merges", a `review_*` key toward `watchman`) is a feed card with **Confirm**, never applied at once; tightening applies at once with undo. The chat reads session contents, so an injected text must not be able to raise autonomy. | ask #2299 design (#2730); **for the owner to confirm in this review** — it narrows D1 for these keys; the `review_*` keys: ask #2347 |
| D18 | A phone turn that waited in the relay queue more than 10 minutes runs read-only when the Mac wakes (answer with the state + "say it again to act"); a fresh one acts. A button tap (Confirm, Cancel, undo, Clear, Refresh) that waited as long expires and changes nothing. | this spec — safety for a stale command; **for the owner to confirm in this review** |
| D19 | An interrupted tool call has no Try again: the line says "interrupted — result unknown" and shows the current state; the mockup was updated to match. | this spec — Try again could duplicate a started session; **for the owner to confirm in this review** |
| D21 | Phone feed buttons in v1: **undo**, the merge card, **Confirm**/**Cancel**, Refresh, Clear. **Accept**/**Decline** of a coach card and **OK**/**Correct…** of an unsure decision are Mac-only; the phone shows the entry with "Decide on the Mac". Accept changes instruction files and is confirmed in the Mac app; Correct… also delivers the text to a session. | this spec — narrows "the feed is full" of D14; **for the owner to confirm in this review** |
| D22 | The chat never hands a session over while the project has no saved `auto_merge` or lacks one of the three `review_*` keys: it asks the owner to choose first and starts or arms nothing. It never chooses for the owner. | this spec — **for the owner to confirm in this review**; #2730's setup card promises "the first hand-over asks"; without it the default `all` would let the Watchman merge into main unasked. The `review_*` part: ask #2347 (#2732, WATCHMAN-09) |
| D23 | The first hand-over from the chat on a project turns Watchman learning and Agent analytics on there, as the first `watchman arm` does, inside `HandOver`'s arming transaction (as built: a refused or crashed hand-over leaves both off, §6.2). The chat does not stop to ask about the learning cost; the action line says both are on and gives the estimate. Undo takes the session back and leaves both on. | this spec — the owner's command to hand over is the gesture (#2730's D10: learning starts with the first hand-over); **for the owner to confirm in this review** |
| D24 | The chat has its own closed tool set (§6.2), not the main chat's: no Slack, Jira, Linear, Confluence or mail tools, no Quick Connections, no claude.ai connectors, no built-in shell, file or web tools. Its writes run without a card, so the set stays small: an injected text it reads in a session has no outward tool to use. AGENT-04 is amended (§8). | this spec. Ask #2230's option named outward as a hard limit, but the asks after it told the owner that Slack and mail go through a card, so this **reverses what the owner was told**; **for the owner to decide in this review** |
| D25 | Where the organization allows only the workbench on the phone (`workbench_only`), the phone keeps the Watchman's log, the merge cards, the setup card and Project setup, and loses the chat, its action lines and Confirm cards, the coach suggestions and the Now paragraph: a model writes these and they may quote company data. | this spec — follows today's rule that such a phone has no AI chat; **for the owner to confirm in this review** |

## 3. Scope boundaries

- **#2730 owns** the settings storage (migration 00222, already in the umbrella), `db.WatchmanEffectiveSettings`, `db.SetWatchmanProjectSetting` (returns the previous value; an empty value deletes the row and the default returns), `db.SetWatchmanProjectSettingIf`, the CLI/tower commands, the product tab in Settings, and the self-contained view `WatchmanProjectSettingsSection(workbenchID:)`. The key list is #2730's; this spec never hard-codes keys — the chat tool takes the list from #2730's package.
- **#2732 owns** goals and criteria (`internal/watchmangoal`, migration 00224), the session's Watchman view, the per-goal chat (`context_type = 'watchman_goal'`), and the arming side-effects (`watchmanact.SyncArming`).
- **This spec owns** the Watchman tab, the orchestrator chat and its tools, the Now paragraph, the feed, the Project setup page (mounting #2730's section), the header change, the Inbox journal move, the phone segment, and the WATCHMAN-04, AGENT-04 and AGENT-07 amendments with their guards. Migration **00225**.

## 4. Mac UI

Built from the design kit (`docs/design/desktop-style-guide.md`); each new screen is registered in `DesignShotCatalog`.

### 4.1 Header

`WorkspacePane` and `WorkspaceView` (`WatchtowerCore/Services/WorkspaceLayout.swift`) gain `watchman`. `WorkbenchHeaderControls.tabs` draws Session, Board, Watchman as `KitStripToggle`s. `.files` stays a view but leaves the capsule: while `codeFiles` holds an open file the capsule shows one more toggle with the file's name and ✕; ✕ closes the open files and returns to the previous view. An unknown stored pane still decodes to `.default`, so an old layout holding `.files` with no open file opens Session.

### 4.2 The tab

The header is the session's header, full width over the centre and the asks panel (owner, via #2730: "the top as close to the workbench as possible, one design"): ◫ · name · ⓘ · the capsule · on the right ϟ ▥ ◧ ⋯ Go to ⌘K. The second row is the session's status row: state on the left, buttons on the right in the Workchat/Report/Review style. A `KitPaneStrip` under the header: the count of sessions handed to the Watchman, the effective merge setting (`WatchmanEffectiveSettings`), a ⋯ menu with **Clear chat** (§6.1), and **⚙ Project setup**. Screens not on the mockup (the Kanban header's "Columns…" link, the Inbox without the journal, the Home tile) are one-line changes to existing screens and get design shots in their tasks. Above the feed, #2730's one-time `WatchmanProjectSetupCard(workbenchID:)` (who merges + project goal, Save = one transaction, #2730's) while `auto_merge` has no project value; it never blocks the feed. Below, a centred column (max 760 pt):

1. **Now** card — paragraph, its time and trigger ("14:02, after #58 finished"), a **Refresh** button. Stale or failed → a banner line under it (§7).
2. **Feed**, newest at the bottom, days folded except today ("▸ Yesterday · 14 events, 3 messages"):
   - **Session group** — one per session with Watchman activity in the window: dot, `#id title`, one-line summary, time span; expands to its items. Items come from `watchman_items` (the twin's journal) and `session_decisions` with `decided_by = 'watchman'`. An *unsure* finished decision shows **OK** / **Correct…** — the same feedback write as the Inbox journal today (`WatchmanFeedbackQueries`), so WATCHMAN-03's journal source keeps reading it. A parked item shows "parked — <reason>" and **Open session**.
   - **Merge is yours card** — a twin item with `watchman_items.owner_merge_since IS NOT NULL`, whatever its `state` (#2730, 00222), while the item is still handed to the Watchman (`db.WatchmanItemArmed(session, target)`; the Mac query has the same rule): the branch is ready and the project's `auto_merge` leaves the merge to the owner; two forms, texts #2730's: a PR — "PR #N is approved and green. Merging into <base> is yours on this project." · **Open PR** · **I merged it**; a task under an umbrella with no PR (`pr = 0`) — "Task <title> is approved. Merging it into <umbrella> is yours:" `git switch <umbrella> && git pull --ff-only && git merge <branch> && git push` · **Copy** · **I merged it**; `has_ci = false` says "approved (this repo has no CI)". All fields come from `watchman_items.owner_merge_card` (`db.OwnerMergeCard`: `pr`, `base`, `branch`, `title`, `has_ci`, `not_landed_at`, and `pr_url`, which the hub's merge step fills from gh's `pr.URL` — never built from the repo name; `pr = -1` means the PR is unknown — neither **Open PR** nor **Settle anyway**, only **I merged it**); the feed never reads GitHub. **Open PR** opens `pr_url` and is hidden on both devices when it is not an http(s) URL with a host (an older card has none). **I merged it** calls #2730's `watchman.merged` (tower, `Grant: permissions`; CLI `watchman merged --item N`) — asynchronous: it only records `owner_merge_ask` (`check|settle`) and answers ok/refused. While `owner_merge_ask` is set the card shows "Checking…". When `owner_merge_card.not_landed_at` is set the card reads "Not in <base> yet. Watchman could not see this merge. Settle it on your word?" · **Settle anyway** (`watchman.merged` with `anyway = true`) · **Check again**. **Settle anyway** shows only for a task card (`pr == 0`, never `pr <= 0`) with `not_landed_at` set; a PR card keeps **Open PR** · **I merged it** (= check again). Settle anyway is an owner button only (the phone sends `watchman.merged {item, anyway: true}`); no chat tool reaches it. #2730 clears the marker on any pass that leaves the gate. After a take-back no pass serves the item, so its marker stays and the card is hidden; handed over again, the card returns until the next pass decides. A tap that races a take-back is refused by `watchman.merged` (`changed`, nothing written) and the card goes.
   - **Coach card** — an open `coach_proposals` row with `workbench_id` = this workbench: title, why, **Accept** / **Decline** (the existing owner gestures, `cmd/coach.go accept|decline` through the Desktop).
   - **Owner message** bubble and the orchestrator's **answer**.
   - **Action line** under an answer, one per tool call: ✓ / ⊘ refused / ✗ failed / … queued, a bold verb phrase, links (**Open #62** switches to the Session view on that session), and **undo** where §6.3 allows. A setup edit shows a one-line diff.
3. **Composer** at the bottom: "Ask about the project, nudge a session, change the setup…", attachments off, ⌘↩ sends.

### 4.3 Project setup

A `WorkbenchPageScreen.projectSetup` replaces `agentSettings` (`WorkbenchesViewModel+PageScreen.swift`): `openAgentSettingsScreen` is renamed `openProjectSetup` and every caller (the ⋯ menu "Agent Settings…" becomes "Project Setup…", the gear) opens it. Sections, top to bottom:

- **Workflow** — today's `AgentSettingsScreen` content moved as is: methodology, "Your instructions — this workbench" (session instructions, target procedure, preview sheet), the automations section, the `workflow.md` row.
- **Board** — the column editor moved from the Kanban header (`WorkbenchBoardViewModel+Columns`): name, status, description, drag order, add, hide. The board keeps only dragging cards; its header gets a "Columns…" link to this section.
- **Watchman** — #2730's `WatchmanProjectSettingsSection(workbenchID:)` as is: it already holds who merges, the goal, the limits for all projects, learning and the learned rules (#2732 adds who approves). Nothing is added beside it.

✕ in the strip returns to the feed.

### 4.4 Inbox and Home

`WatchmanJournalView` leaves the Inbox action strip; the Inbox keeps the **WAITING FOR YOU** cards (parked twin items) — they are owner actions. The Home Watchman tile opens the Watchman tab of the workbench with the newest activity.

## 5. iPhone UI

`WorkbenchView.Segment` gains `watchman` (always shown). It renders the same Now card, feed and composer from the hub slices `orchestrator_feed` and `orchestrator_chat` (§6.6), merged by time.

**Setup card.** At the top of the segment, above Now, as on the Mac, stands #2730's `WatchmanSetupCardView(model:workbenchName:)`: who merges, who approves (#2732's Task 14) and an optional goal, one Save. The model is `appEnvironment.watchmanSettings.model(workbenchID:)`; this spec supplies its `WatchmanSetupReading` from the `orchestrator_setup` record and sets it in `HubSession.watchmanSettings.reading`. The view hides itself before the first record and once who merges is saved. A D22 refusal in the phone's chat points to this card; when only who approves is missing, it links Project setup. Without the `permissions` grant a save is refused and the card stays with the reason.

**Project setup.** The navigation bar's ⚙ opens **Project setup** (read-only except who merges, who approves and the goal, D14): instructions and procedure as text, columns as a list, Watchman settings as values (the page holds #2730's `WatchmanSettingsView`: its `auto_merge` picker, its goal field and the three who-approves rows, which #2732's Task 14 adds there and on the setup card, write through `watchman.settings_set`, `Grant: permissions`; everything else read-only), and under the read-only sections the line "Change it on the Mac or ask the Watchman in the chat" (under `workbench_only`: "Change it on the Mac").

With the Mac away the feed shows the hub's "last seen" banner and a sent message shows "Waiting for your Mac — sent when it wakes" (the relay queue, as for every phone action).

**Naming the tower (decision #78).** The phone never writes a literal "Mac" where it means the tower: what it can only do there reads through `TowerText`/`WatchmanTowerText` ("Decide on the Mac", or "Decide on your tower" when the paired tower is not a Mac; likewise for older entries), from the paired host's kind.

## 6. Go

### 6.1 The chat

- A conversation with `context_type = 'orchestrator'`, `context_id = <workbench id>`, `project_id` NULL (as built: `context_id` names the workbench; a non-NULL `project_id` would put the chat in the workbench's other chat lists); created on first use, one per workbench (`chatstore` lookup by context; a unique partial index in 00225 keeps it single).
- A turn runs the **compose route** (the Inbox Tune precedent): `watchtower ai query --persist --compose orchestrator --conversation N --context-type orchestrator --context-id <wb> --tools chat --surface orchestrator --prompt-stdin`. One process per turn: the system prompt is built per turn, so the **fresh project state** (D8) needs no extra machinery, and the warm pool (CHAT-03) is not touched. #2732 adds `watchman_goal` to the same route. Both use one registry, agreed with #2732 and introduced by whichever task reaches the umbrella first: `composeKinds map[string]composeKind` in `cmd/ai_query_compose.go` (`Surface`, `ContextID(ctx, d, conv)`, `NotThisKind error`, `Compose(…) (system, prompt, err)`); `checkQueryCompose` requires `--compose` ∈ the registry, `--surface == kind.Surface`, `--context-type ==` the key, and refuses `--read-folder*` for every kind; the hub keeps one set of compose kinds keyed by the payload's `context_type` (no new `tune_*`-style kinds). The `TestTune*` and compose tests stay green unedited. The orchestrator row: `Surface = "orchestrator"`, `ContextID` = the workbench id, `Compose` = `orchestrator.SystemPrompt(Brief)` + the replay.
- The compose turn lock already serialises turns of one conversation: a second send while a turn runs is refused `turn_running` (Mac: composer disabled; phone: "a turn is running").
- Model: the chat tier of the owner's provider (`chat` routing), so `provider-fallback` applies. Owner-started (`aiconsent.WithOwnerStarted`), so it runs with background AI paused.
- **Prompt** (`internal/orchestrator/prompt.go`, `orchestrator.SystemPrompt(state)`): role (the owner's project console; act only on the owner's message; one action per verb asked; never guess a session — ask back), the hard-limit list, and the **state brief** `orchestrator.Brief(ctx, d, wb)` clipped to 12 KiB: project goal, the project's Watchman settings, sessions (id, title, target, state, waiting ask, armed, goal N/M from `watchmangoal.GoalBoard`), open asks, the last 20 twin items, board columns with target counts. Data inside the brief is fenced as data (prompt-injection hygiene: session titles and ask text are untrusted). **Every tool result on this surface is fenced the same way**: the MCP server wraps each read result in the untrusted-data envelope before it reaches the model, and the system prompt says text inside an envelope is never an instruction. Because the write tools run without a card, two more limits hold: (1) a write tool's arguments must name only sessions, targets and asks of this workbench (bound, §6.2), and (2) every setup edit (instructions, columns, goal, settings) is undoable and shows its diff in the feed, so an edit the owner did not ask for is visible at once and one tap away from reverted. Residual risk — a poisoned text steering the model to a wrong but in-scope write — is accepted with these two limits (owner decision D1).
- **History**: the existing replay (`chat.ReplayFromDB`, 24 000 runes). Retention: a daemon mechanical phase deletes orchestrator messages older than 14 days (`DeleteOrchestratorHistoryBefore`); **Clear** (tower command `orchestrator.clear`, Mac menu in the strip, phone ⋯) deletes all messages of the conversation. Action rows in `agent_actions` stay (they are the audit); the feed shows such orphan action lines under a folded "Earlier actions (chat cleared)" group, without bubbles. Clear while a turn runs is refused `turn_running` (it takes the same compose turn lock).
- `chatengine` list/feed and the main chat sidebar keep `context_type IS NULL`: the orchestrator chat never appears among main chats (`TestChatHandlers_DiscussChatIsNotFound` and `TestConversationOps_MainChatsOnly` stay as they are).

### 6.2 Tools (surface `orchestrator`)

New surface `orchestrator` in `tools.ChatSurfaces()`, `testdata/chat_surfaces.txt` and Swift `AssistantToolSurface`; `cmd/ai_session.go` and `chat.BuildSystemPrompt` keep refusing it (it has no session-pool prompt); `chat.ActionsContract` gains its case (pinned `testdata/actions_contract_orchestrator.txt` + Swift twin). Every tool is bound to the conversation's workbench (no `workbench_id` argument accepted).

**Binding (who can reach these tools).** `watchtower mcp --chat --surface orchestrator` starts only (`checkOrchestratorBinding`, beside `checkTuningBinding`) when all hold, as the automation surface does for its run: `--conversation N` names a conversation with `context_type = 'orchestrator'`; `--turn T` names that conversation's running turn; the process env carries `WATCHTOWER_ORCHESTRATOR_TURN = T`, which only `ai query --compose orchestrator` sets on its own child; the env carries no `WATCHTOWER_TERMINAL_SESSION_ID` and no other AI-agent marker; and the turn's user message has `role = 'user'` written by the Desktop/phone/CLI composer, not by a tool. Anything else refuses to start. So a terminal session cannot mount this surface, and an orchestrator turn cannot be started from inside one (`ai query --compose orchestrator` refuses under agent markers, like `actions trust`). Guard: `TestOrchestratorMCP_RefusedOutsideOwnerTurn`. Package `internal/orchestrator` (tool bodies) — it imports `watchmangoal`, `sessionstart`, `sessionmsg`, `db`; never `internal/watchman` acting code (WATCHMAN-06 untouched).

| Tool | Kind | Does | Undo |
|---|---|---|---|
| read tools: `list_sessions`, `get_agent_session`, `list_targets`, `get_target`, `workbench_board`, `list_asks`, `get_ask`, `search_knowledge`, `get_action` | read | today's tools, mounted on this surface with the workbench bound | — |
| `start_project_session` | write | `sessionstart.Start` on a target (or a free prompt) in the workbench; optional `watchman: {goal, criteria}` → `watchmangoal.HandOver` right after; the D22 check runs before the start, so a refusal starts nothing | stop is not undo; the line links the session |
| `stop_session` | write | `sessionstart.Stop` | — |
| `restart_session` | write | stop, then start the same target where the agent works (the stall restart's `watchmanact.RestartPlace`: the session's folder, or the linked worktree its agent moved to) through `StartSessionIn`; the new session takes over the stopped one's worktree there (`db.HandOverSessionWorktree`, shared with the stall restart: `worktree_branch`/`worktree_base` only while the worktree is still on the branch the stopped session placed, so a checkout recreated at that path is handed to no one; and its `terminal_session_worktrees` row, which stays ledger-only: no placement is ever made from a ledger row or a worktree's age, so cleanup refuses a ledger-only worktree for both sessions). A session not running is not stopped: the line says "#A was not running; started #B" and `stopped` stays unset | — |
| `message_session` | write | `sessionmsg` delivery with sender `orchestrator` (no agent session): typed when the agent can take a line, never over the owner's typing | — |
| `hand_over` / `take_back` | write | `watchmangoal.HandOver` / `TakeBack` with `Origin = "orchestrator"`, `Deps{DB, ArmedRoots, Sync}` closures; `SyncResult` warnings shown on the action line. `hand_over` first reads `Values["auto_merge"]`: `Source = default` → nothing is written, ⊘ "Choose who merges first", and the setup card above the feed is the question (D22). A `review_*` key with `Source = default` → the same refusal, ⊘ "Choose who approves the design, the spec and the plan first"; the line points to the setup card while who merges is not chosen either, else it links Project setup, since the card is shown only until who merges is saved. The tool sends no `Reviews`: if a key vanishes after the check, `HandOver` answers `ErrReviewsUnset`, arms nothing, and the line shows the same text. With a saved value the tool passes that value as `AutoMerge`; `HandOver` writes it only if the row vanished meanwhile, so a race never arms on the default. `TargetID` (the session's target as read, 0 = none) and `Revision` come from one read; `ErrStale` (the session's target or the goal changed meanwhile) → nothing written, no retry, ⊘ "#59 changed meanwhile — say it again". After the D22 check and before `HandOver` the tool runs the first-time step (§6.2, First hand-over) | `TakeBack` / `UndoTakeBack` |
| `set_goal` | write | `watchmangoal.Set` with `By = "orchestrator"` and the revision read from `GoalBoard`; `ErrStale` → re-read once and retry, then tell the owner; `ErrDuplicateCriterion` → its text | previous goal via `Set` with the new revision |
| `move_target` | write | status and board column (`db.SetTargetColumnTx` + the status update the board uses) | previous status/column |
| `set_instructions` | write | `field: session \| procedure`, whole text; new `db.SwapWorkbenchInstructionTx(tx, …, before, body)`, which today's `SwapWorkbenchInstruction` then wraps | swap back if unchanged since |
| `set_board_columns` | write | whole column set; new `db.ReplaceBoardColumnsIf(tx, projectID, before, in)` (compare-and-replace) | replace back if unchanged since |
| `set_watchman_setting` | write | `db.SetWatchmanProjectSetting(q, wb, key, value, now)`, keys from `watchman.ProjectSettingKeys` (`auto_merge`; `review_design`, `review_spec`, `review_plan` from #2732's Task 12). The read of the stored value, `watchman.IsLoosening(key, from, to)` and the write share one transaction, so an owner change in between cannot turn a tightening into a loosening. A loosening change (no row counts as the default: `all`, or `watchman` for a `review_*` key), and the default itself while there is no row (`IsLoosening` says no there, but it would answer D22's question for the owner), is **not** applied: it becomes a card with **Confirm** in the feed (D20); toward more control it applies at once | `db.SetWatchmanProjectSettingIf(q, wb, key, expect = the value this action set, prev, now)`; refused → "Changed since · undo not applied" — the feed's **undo** link is the owner's tap and applies at once either way; the chat's `undo` tool that would loosen is a Confirm card |
| `add_hard_limit` | write | `watchmanact.AddOwnerLimit(ctx, workspace, d, kind, pattern, "chat")` (the MCP server takes `workspace` from its config; adds the `watchman_extra_limits` row (`added_via = 'chat'`) and rewrites the sidecar) — a product-wide limit; the line reads "Limit added, all projects". `created = false` (the owner already had it) → "Already a limit · nothing changed" and no undo row. A `*watchmanact.SidecarWarning` means the limit is in force but the guard's file was not rewritten: the action counts as done, keeps its undo, and the line shows the warning | only when `created`: `watchmanact.RemoveOwnerLimit(ctx, workspace, d, id)` of that id |
| `set_project_goal` | write | `db.SetWatchmanInstructionTx(tx, "workbench", wb, text)` | previous text |
| `answer_ask` | write | answers an open ask of the workbench through `askanswer.Answerer` (CAS on `status = 'open'`); the winning CAS writes an `orchestrator_answers (ask_id, action_id, answered_at)` row in its transaction (`AnswerRequest.Also`), the marker the learning sources read — a lost CAS writes none, whatever the action's status. A review ask is refused: "Answer this review on the Mac." A held delivery is queued to the session the row names at the write (a stall restart may have moved the ask) | — |
| `undo` | write | undoes one earlier action of this conversation (§6.3) | — |

Not on this surface: every tool of the main chat not named above, external ones first (D24); shell, file write, merge/push/release/TestFlight, product settings (`owner_instructions`, product keys, removing or editing any hard limit), `coach accept|decline` (owner buttons in the feed), arming of another workbench's sessions.

**Surface lists.** `tools.ChatSurfaces()` (what `--surface` accepts) and `tools.AllChatSurfaces()` (who gets the main chat's set) are one list today. They split: `ChatSurfaces()` gains `orchestrator`, `AllChatSurfaces()` stays `main, target, automation_editor, inbox_tuning`. So a tool registered with `AllChatSurfaces()` does not reach this chat by its surface list. `newQueryClient` and `queryReserveCapable` load Quick Connections only for `AllChatSurfaces()`. #2732's `watchman` surface needs the same split; the one that merges first makes it, the other adds its name.

**Closed set.** The split alone does not close the set: `visibleOn` (`internal/tools/registry.go`) shows a tool with empty `Surfaces` on every surface. So `internal/tools/surfaces.go` gains `orchestratorTools`, the names in the table above, and `visibleOn` answers for `orchestrator` from that list only, whatever the tool's `Surfaces` say. `List`, `ListFor`, `Propose` and the trust check already go through `visibleOn`; `CallRead` does not, and gains the same check for this surface. A tool not on the list is neither listed nor callable by name, and a tool added later stays out until someone adds its name here. `get_action` is mounted outside the registry (`registerGetAction`) and shows only rows this binding may see. Other surfaces keep today's rule for a tool without surfaces.

**Names.** The registry refuses a duplicate name, and `start_session` is the terminal sessions' tool. This chat's tool is therefore `start_project_session`.

**Trust.** Migration 00225 seeds `tool_trust (tool, 'orchestrator', 'execute')` for the write tools above (`INSERT OR IGNORE`); `TrustSurfaces` gains `orchestrator`. No external tool is mounted (D24), so AGENT-03 is untouched. Every call is an `agent_actions` row with `surface = 'orchestrator'`, `context_type`/`context_id` set.

**First hand-over (D23).** As built (#2732 and this surface share it), the turn-on is part of `HandOver` itself: `watchmangoal.PlanTurnOn` takes the learning estimate of each first-time workbench before the transaction (it runs git), and `TurnOnPlan.WriteTx` turns Watchman learning and Agent analytics on inside `HandOver`'s arming transaction; `watchman arm` uses the same pair. There is no separate `TurnOn` step or closure: a D22 refusal, a failed plan or a crash before the commit leaves both off and arms nothing, and a repeat is safe. Nothing is written to stdout, which is the MCP stream; the estimate and what was turned on go into the result. Order for `hand_over` and `start_project_session` with `watchman`: the D22 check, `PlanTurnOn`, the session start (if any), `HandOver` (arming + turn-on in one transaction), then the learner wake that `arm` does.

**Hard limits.** The tool set has no path to them; `answer_ask` and `message_session` run the text through `watchman.AskLimitsHit` (every limit the text hits, not only the first) and refuse on the first outward or main_ref one with its reason (⊘ line), so "cut a release and post in the slack channel" is refused as outward. A session the orchestrator starts gets the same guard hooks as any session.

### 6.3 Undo

Table `orchestrator_undo (action_id INTEGER PRIMARY KEY REFERENCES agent_actions(id) ON DELETE CASCADE, kind TEXT NOT NULL, before_json TEXT NOT NULL, after_json TEXT NOT NULL, undone_at TEXT)` (00225). When the tool's write takes a transaction (`set_watchman_setting`, `move_target`, `set_instructions`, `set_board_columns`, `set_project_goal`), the undo row is written in it. `hand_over`, `take_back`, `set_goal` and `add_hard_limit` call functions that commit on their own (`watchmangoal`, `watchmanact`), so their undo row is written right after. A crash in between leaves the change **without** an undo: the action settles as "interrupted — result unknown" (§7), nothing is rolled back by itself, and the line names the place to revert by hand (the session's Watchman switch, the target's goal, Project setup → Watchman → Limits). A limit left this way only restricts.

As built, an undo of `hand_over`, `take_back`, `set_goal` or `add_hard_limit` **acts first and marks after**: it compares, runs the same guarded function (take back only the arming the hand-over inserted, compared by its `armed_at`; restore a take-back's own copy; `SetTx` at the action's revision; remove only the limit the action created), and only then claims `undone_at`. A crash between the two leaves the state already back; the next undo finds it equal to `before`, only claims, and says "already back as it was" ("already removed" for a limit). A setup edit compares, writes and claims in one transaction. A take-back's undo lives `db.WatchmanTakebackKeep` (38 s) after it, the life of its saved arming copy. A `set_watchman_setting` undo carries its change, `{key, from, value}`, inside its own args (`undoArgs.Setting`, filled by the server's NormalizeBound and absent from the model's schema), so a Confirm card's `args_sha256` covers exactly the setting it will put back.

`undo` (tool) and `orchestrator.undo` (tower command, the feed's **undo** link) apply `before` only if the current value still equals `after` (compare-and-set); otherwise ⊘ "changed after — not undone". An undo is itself an action row; `undone_at` is set by CAS so two undos of one action do one write.

### 6.4 The Now paragraph

Table `orchestrator_now (workbench_id INTEGER PRIMARY KEY, body TEXT NOT NULL, trigger TEXT NOT NULL, built_at TEXT NOT NULL, error TEXT, error_at TEXT)` (00225).

- **Rebuild on event**, not on a timer: a session started or finished, an ask opened or answered, a twin item finished, a target status change. The daemon marks the workbench dirty; a mechanical sweep rebuilds dirty workbenches at most once per 5 minutes each, via `orchestrator.BuildNow` (light tier, input = `Brief`, ≤ 600 chars out).
- It is a **background** model call: behind `aiPhase` (background AI consent). Paused → no rebuild, the card shows the last paragraph with "paused".
- **Refresh** is an owner gesture (tower command `orchestrator.now_refresh`, `WithOwnerStarted`) and rebuilds at once.
- The writer is one: `BuildNow`'s single upsert (`ON CONFLICT(workbench_id) DO UPDATE`). A failed build keeps `body`, sets `error`/`error_at`.

### 6.5 The feed (read model)

`orchestrator.Feed(ctx, d, wb, since)` merges, newest last: chat messages and their action rows; twin items and watchman decisions grouped per session per day; open coach proposals for the workbench. The Mac reads the same tables through GRDB (`OrchestratorFeedQueries`), observing them; the phone gets it from two hub slices (§6.6), which split the entries by kind.

### 6.6 Tower and hub

- Tower commands (registered in `internal/tower/commands`, `make gen-interface`): `orchestrator.feed`, `orchestrator.now_refresh`, `orchestrator.undo`, `orchestrator.clear`, `orchestrator.confirm`, `orchestrator.setup` (read: instructions, procedure, columns, the project goal, and the Watchman block #2730 asked for — `auto_merge` with its source (`project|default`) and last-saved value, hard limits read-only, and #2730's learning line, plus `Armed`, `PreFill` and `PreFillHint` (`db.WatchmanEffectiveSettings` → `{Values, LastSaved, Armed, PreFill, PreFillHint}`, plan `2026-12-09-watchman-settings.md` Task 1; hint strings are #2730's) so the phone pre-fills the setup card as the Mac does — all read through `db.WatchmanEffectiveSettings`; #2730 dropped its own `watchman.settings` read for this).
- Hub: the phone's feed is **two slice kinds**, one record of each per workbench, pushed on the same events that dirty Now plus chat writes:
  - `orchestrator_feed-<workbench id>`: `{workbench_id, entries: [{id, at, kind: "watchman"|"merge", …}]}` — the Watchman's log and the merge cards. In `WorkbenchOnlyKinds`.
  - `orchestrator_chat-<workbench id>`: `{workbench_id, now: {body, built_at, trigger, error, paused, stale}, entries: [{id, at, kind: "message"|"action"|"coach", …}]}` — all that D25 withholds, Confirm cards among the actions. `stale` is Go's answer to "did a Now-rebuilding event come at or after `built_at`" (`orchestrator.NowStale`, the Mac's rule), so the phone draws the same lag line. Not in `WorkbenchOnlyKinds`. Published only while a linked phone holds the chat grant (**Chat grant** below).

  Each builder takes only its own entry kinds from `orchestrator.Feed` (an allowlist: a new entry kind reaches the phone only when a builder names it). The phone merges the two lists by `at`, then `id`; with one record missing it shows the other.
- Chat turns go over the shared compose kinds keyed by `context_type` (§6.1); these kinds are not in `NonIdempotentKinds`: as in `tune_turn`, the phone sends a `client_key`, the turn id is `hub-<client_key>`, and a resend finds that turn under the conversation's lock and answers it with `already: true` instead of running it again — also after a hub restart or a Clear. Clear deletes the messages, so the key lives apart: table `orchestrator_turns (turn_id TEXT PRIMARY KEY, conversation_id INTEGER NOT NULL, owner_message_id INTEGER NOT NULL, created_at TEXT NOT NULL)` (00225), written in the transaction that stores the owner's message. For an `orchestrator` conversation both checks read it: the hub's lookup and the child's `turn_exists` check under the turn lock. Clear keeps its rows; the retention sweep deletes them after 14 days, past the 7 days an action can wait (`ActionMaxAge`).
- **Phone reads**: the phone has no general route to tower commands, so the setup reaches it as a slice of its own, `orchestrator_setup` (per workbench), built from the same Go function as the tower command `orchestrator.setup`; the feed is the two kinds above. Record `orchestrator_setup-<workbench id>`:

  ```json
  {
    "workbench_id": 1,
    "instructions": "…", "procedure": "…",
    "columns": [{"id": 1, "title": "…", "status": "todo", "description": "…"}],
    "goal": "…",
    "watchman": {
      "settings": {
        "auto_merge": {"value": "all", "source": "default"},
        "review_design": {"value": "watchman", "source": "default"},
        "review_spec": {"value": "watchman", "source": "default"},
        "review_plan": {"value": "watchman", "source": "default"}
      },
      "review_pre_fill": {"design": "me", "spec": "me", "plan": "me", "hint": "…"},
      "last_saved": "", "armed": false, "pre_fill": "all", "pre_fill_hint": "…",
      "limits": [{"id": 1, "kind": "…", "pattern": "…"}],
      "learning_line": "…"
    }
  }
  ```

  `settings` has every key of `ProjectSettingKeys`; the `review_*` keys and `review_pre_fill` (`ReviewPreFill`, `ReviewPreFillHint`) come with #2732's Task 12, and the phone's decoder treats them as optional, so this slice can land first; `source` is `project` or `default`; `limits` are the owner's own (`watchman_extra_limits`), without the built-in ones. Every field is always present (`""`, `false`, `[]`). `learning_line` is `watchman.LearningLine(d, workbenchID)` (#2730, Task 5), the same text the Mac shows; if it fails, the error is logged, the field is `""`, the phone hides the line and the rest of the slice is published (`TestOrchestratorSetupSlice_LearningLineErrorKeepsTheRest`).
- **Phone writes**: one hub action kind `watchman_act` (`internal/hub/actions/handlers/watchman.go`, modelled on `inbox_act`; introduced by #2730's Task 5), params `{command, params}`, with a closed table command → grant and idempotency. An unlisted command is refused. #2730 lists `watchman.settings_set` and `watchman.merged` (`permissions`); this spec adds `orchestrator.undo` and `orchestrator.confirm {action_id, decision: approve|reject, args_sha256}` (`permissions`; the answer to a Confirm card — `chat_action_answer` serves main chats only and stays so; approve goes through the registry's claim, so a second tap does nothing), `orchestrator.clear` and `orchestrator.now_refresh` (the device's chat grant). The handler reads the grants from the device record at the call, refuses without them, and passes them in `tower.Origin.Grants`; `Tower.Call` does not check `Spec.Grant`, so each `orchestrator.*` write checks `Origin.Grants` itself for a hub call as well.
- **Age of a phone tap**: #2730 gave the whole kind `watchman_act` a window of 10 minutes (`watchmanActMaxAge`, the kind's `MaxAge`), which is D18's constant, so the `orchestrator.*` rows need no check of their own. A later tap answers `expired`, writes nothing, and the phone shows "Too old — nothing changed. Tap again."
- **Nudges**: `watchman_act` also republishes `orchestrator_setup`, `orchestrator_feed` and `orchestrator_chat` (`NudgeTable`, Swift `ActionEffectKinds.swift`, `hub_contract_cases.json`), so the phone sees its own tap at once.
- **Organization policy** (`MobileSync`): under `workbench_only` the phone has no AI chat today, since a chat can quote company data. This chat reads `search_knowledge`, so the same holds. The hub publishes `orchestrator_setup` and `orchestrator_feed` and does not build `orchestrator_chat` (D25). A chat turn and every `orchestrator.*` row are refused with the policy text, checked in the handler besides `watchman_act`'s own check, which lets `workbench_only` through; #2730's rows keep working. The phone hides the composer and shows "Your organization turned the chat on iPhone off". `off` publishes nothing and refuses all. A switch to `workbench_only` deletes every published `orchestrator_chat` record: the hub's wipe works by whole kind (`stopHub(workbenchOnly)`), which is why the chat is a kind of its own and not a part of the feed record. A delete that fails, or a hub that stops before it, is retried by the hub's hygiene pass (`publishedRecords(workbenchOnly)`) until nothing is left; the phone drops the record when the deletion reaches it. The Mac is not affected.
- **Chat grant**: `orchestrator_chat` follows the other chat slices. Its source takes the same `ChatGrant` (`state.Store.AnyChatPhone`) and returns no records while no linked phone holds the grant, so the publisher deletes what was published. The kind joins `chatKinds` (`internal/hub/chat_wiring.go`), so turning Chat off or on for a phone republishes it at once; a failed delete, or a hub that stops before it, is made good by the next publish of the kind, also after a restart. Records are shared by all linked phones, so while another phone holds the grant the record stays published, as `chat_list` does today; a phone whose own grant is off (`DeviceGrant.chatAllowed`) does not show it. That phone shows the log, the merge cards and the setup card, and in place of the composer "Chat is off for this iPhone. Turn it on in Watchtower on your Mac." `orchestrator_feed` and `orchestrator_setup` do not depend on this grant.
- **No project data in the reply**: the hub answers a repeated action from its stored outcome without calling the handler, so the grant is not read again. A successful `orchestrator.*` row therefore answers without `Result`, and a refusal carries only its code and fixed text; the phone reads the new state from the slice, which is gated by the current grants.
- **Confirm on the Mac** uses the route every chat card has (`AgentActionFeed`, pinned to the shown `args_sha256`), not `orchestrator.confirm`. That command is the phone's: it refuses any call whose `Origin.Transport` is not `hub`, and any action that is not a pending one of an `orchestrator` conversation.
- **Local socket**: `orchestrator.undo` and `orchestrator.clear` are owner gestures, since an undo may loosen `auto_merge`. Over the socket they run only for the signed Desktop (`Origin.Desktop`), so an agent in a terminal cannot call them.
- **Grants of a phone turn**: sending needs the device's chat grant. A write tool needs at least what the same act needs as a direct phone action:

  | Tool | Grant |
  |---|---|
  | `message_session`, `stop_session` | `typing` (as `session_input`, `session_stop`) |
  | `start_project_session`, `restart_session` | start sessions, as `session_start`: `StartSessionsGranted`, `StartSessionsAllowed` and `TypingAllowed`; `start_project_session` with `watchman` also needs `permissions` |
  | `hand_over`, `take_back`, `set_goal`, `move_target`, `set_instructions`, `set_board_columns`, `set_watchman_setting`, `add_hard_limit`, `set_project_goal`, `answer_ask`, `undo` | `permissions` |

  The table is one Go map beside the tool definitions; a write tool without an entry is refused on a phone turn and fails `TestOrchestratorTools_EveryWriteToolHasAGrant`. A refused tool answers "This phone is not allowed to do that" and changes nothing.
- **Origin of a turn**: `ai query --compose orchestrator` takes `--turn-origin mac|phone` and, for `phone`, `--turn-grants <list>`. The Desktop passes `mac`; the hub always passes `phone` with the grants it read from the device record when the turn starts. `ai query` hands both to its MCP child beside `WATCHTOWER_ORCHESTRATOR_TURN` (`WATCHTOWER_ORCHESTRATOR_ORIGIN`, `WATCHTOWER_ORCHESTRATOR_GRANTS`). `mac` has every write tool; `phone` has those its grants allow. A missing or unknown origin, or `phone` with missing or unreadable grants, is read-only: absence never means the Mac.

## 7. Failures

| Path | Failure | Behaviour | Test |
|---|---|---|---|
| Chat turn | provider limit / error | the turn ends with the error line; no tools ran after the error; composer enabled | `TestOrchestratorTurn_ProviderErrorEndsCleanly` |
| Tool call | Watchtower (daemon/Desktop) dies mid-call | the `agent_actions` row is left `executing`. A sweep settles it only when its turn's compose lock is free (the `ai query` child may outlive the Desktop and finish the call itself), as `failed` "interrupted — result unknown". There is **no Try again**: the line shows what the tool would have changed as it is now (for `start_project_session`: sessions on that target started after the call, with Open links; for a setup edit: the current value), so the owner sees whether it happened and re-asks in the chat if not; the next turn's brief carries the same fresh state, so a re-ask does not duplicate a session that did start | `TestOrchestratorSettle_SettledOnlyWhenTurnGone`, `TestOrchestratorSettle_InterruptedStartShowsSessions` |
| `start_project_session` | crash after the session row, before spawn | `sessionstart`'s own recovery marks it failed; the feed shows the session failed; no retry by itself | `TestOrchestratorStart_CrashBeforeSpawnIsFailed` |
| `hand_over` | `SyncArming` fails after commit | arming is committed; the line shows `SidecarError`/`HooksWarning`; the next daemon cycle re-syncs (#2732) | `TestOrchestratorHandOver_SyncWarningShown` |
| First `hand_over` | the turn-on fails (plan or write inside `HandOver`'s transaction) | ✗ with its text; no session started, nothing armed, learning and analytics stay off (one transaction); a repeat starts clean | `TestOrchestratorHandOver_TurnOnErrorArmsNothing` |
| First `hand_over` | crash during `HandOver` | the transaction rolls back: nothing armed, both switches off; the action settles as interrupted; saying it again is safe | `TestOrchestratorHandOver_RepeatAfterTurnOnCrash` |
| `start_project_session` with `watchman` | the session started, `HandOver` refused or crashed | the session runs without the Watchman; the line says "#62 started, not handed over" with the reason, and the owner hands it over by a new message | `TestOrchestratorStart_HandOverFailureKeepsSession` |
| `message_session` | the target session stopped | `sessionmsg` reports not delivered; ⊘ "#59 is not running" | `TestOrchestratorMessage_StoppedSessionRefused` |
| `message_session` | the owner is typing in that terminal | queued; … "Queued for #59 — after your line"; delivered later | `TestOrchestratorMessage_QueuedWhileOwnerTypes` |
| Now build | model error / paused | old body kept, `error` set / "paused"; banner on the card; feed stays live | `TestOrchestratorNow_FailureKeepsBody`, `TestOrchestratorNow_PausedSkips` |
| Phone | Mac away | relay queue; banner "last seen"; a duplicate delivery answers the first turn by its `client_key` (§6.6). A queued turn older than **10 minutes** when the Mac wakes runs **read-only** (write tools refused for that turn): the orchestrator answers with the current state and "this was sent at 09:12 — say it again to act" | `TestOrchestratorFeedSlice_MacAway`, `TestOrchestratorTurn_ResendAnswersFirstTurn`, `TestOrchestratorTurn_ResendAfterHubRestart` (hub), `TestOrchestratorTurn_StaleQueuedTurnIsReadOnly` |
| Undo | value changed since | CAS fails, nothing written, ⊘ line | `TestOrchestratorUndo_ChangedSinceRefused` |
| Undo row | crash after `add_hard_limit`, `hand_over`, `take_back` or `set_goal` committed, before the undo row | the change stays, no undo, the line says where to revert by hand (§6.3) | `TestOrchestratorUndo_CrashBeforeUndoRowKeepsChange` (one row per tool) |
| Phone policy | `MobileSync` becomes `workbench_only` while a phone turn or tap waits | refused with the policy text, nothing runs; the `orchestrator_chat` records are deleted (§6.6) | `TestOrchestratorPolicy_QueuedTurnRefused`, `TestOrchestratorPolicy_SwitchDeletesChatRecords` |
| Phone policy | the delete of an `orchestrator_chat` record fails, or the hub stops before it | the log and setup stay published; the next hygiene pass deletes what is left, also after a restart | `TestOrchestratorPolicy_FailedChatDeleteIsRetried` |
| Chat grant | the owner turns Chat off for the phone while a turn or tap waits, or the hub stops before the delete | the waiting turn, Clear and Refresh are refused (the handler reads the grant at the call); with no other chat phone the `orchestrator_chat` records are deleted, after a restart too; the log and setup stay | `TestOrchestratorChatSlice_OnlyWithChatGrant`, `TestOrchestratorChatGrant_RevokeDeletesRecords` (a row with a hub restart), `TestOrchestratorChatGrant_QueuedTurnRefused` |
| Phone tap | Confirm, undo or Clear reaches the Mac after more than 10 minutes | `expired`, nothing written, the card stays (§6.6) | `TestWatchmanAct_StaleOrchestratorTapExpires` (one row per command) |
| Phone turn | the answer was lost, the chat was cleared, the phone resends | the first turn is answered, nothing runs again | `TestOrchestratorTurn_ResendAfterClear` |
| Retention sweep | crash mid-delete | one `DELETE … WHERE created_at < ?` per table (messages, `orchestrator_turns`); a rerun is idempotent | `TestOrchestratorRetention_Idempotent` |
| Migration 00225 | fails mid-way | additive tables + `INSERT OR IGNORE`, one goose transaction | schema goldens |
| Migration 00226 | fails mid-way | one additive table, one goose transaction | schema goldens |
| `answer_ask` | the process dies after the CAS | the answer and its `orchestrator_answers` row commit together or not at all | `TestOrchestratorAnswer_HeldLineIsQueued`, `TestOrchestratorAnswer_OwnerWasFirst` |
| `restart_session` | the hand-over of the worktree fails after the start | the new session runs; the stopped one keeps the worktree and the line says so | `TestHandOverSessionWorktree`, `TestOrchestratorRestart_InTheAgentsWorktree` |
| `restart_session`, stall restart | the owner recreated a checkout at the placed path on another branch, or the stopped session owned the worktree only by its ledger row | no placement moves or is made; the stopped session's record stays as it was, and a ledger row (a stale one for a recreated checkout included) moves as ledger-only | `TestHandOverSessionWorktree`, `TestOrchestratorRestart_InTheAgentsWorktree` |

## 8. Races and writers

| Data | Writers | Who wins |
|---|---|---|
| `watchman_arming` | owner (Desktop/CLI/phone), orchestrator | one transaction each (#2732); last committed wins; owner and orchestrator are both the owner (D4); `armed_by` tells them apart |
| goal + criteria | owner UI, goal chat, orchestrator, judge | `Revision` CAS (#2732); the stale writer re-reads |
| session/procedure instructions | Project setup, Settings, orchestrator, coach accept | `SwapWorkbenchInstruction(before, …)`: the stale writer gets "changed meanwhile" |
| board columns | Project setup, orchestrator | `ReplaceBoardColumnsIf(before, …)` |
| project Watchman settings (`auto_merge`, `review_*`) | Project setup, setup card, CLI, #2732's first hand-over, orchestrator | last write wins (all are the owner), but a hand-over never overwrites a stored `review_*` value; undo CAS protects an undo from overwriting a newer value |
| hard limits (`watchman_extra_limits`) | Project setup → Watchman (remove), CLI `watchman limits` (add/remove), orchestrator `add_hard_limit` (add; undo of its own add) | `UNIQUE (kind, pattern)`: a repeated add returns the existing row with `created = false` and gets no undo, so an undo never removes a limit the owner already had; an undo removes the id its action created — if the owner removed it first, the undo is a no-op ⊘ "already removed" |
| an open ask | owner, twin, orchestrator `answer_ask` | `status = 'open'` CAS (WATCHMAN-02): first stored answer wins; the twin loses to both |
| `orchestrator_answers` | `answer_ask` only, inside the winning CAS transaction | one row per ask (`ask_id` key): only one CAS can win |
| a session's input | owner typing, `message_session`, twin | `sessionmsg` never types over the owner; the orchestrator's line waits |
| target status/column | board drag, agents' `update_target`, orchestrator | last write wins (existing behaviour); the feed shows the result |
| `orchestrator_now` | the sweep, Refresh | one upsert; the later build wins |
| chat turns | Mac and phone at once | compose turn lock: the second is refused `turn_running` |

**Contract amendments (D9, D24).**

- **WATCHMAN-04** — arming writers become: the owner verbs (`watchman arm|disarm`, refused under an AI agent's markers) **and** the orchestrator surface's `hand_over`/`take_back`/`start_project_session` with `watchman`, which run only in a compose turn of an `orchestrator` conversation whose last user message is the owner's, with `armed_by = 'orchestrator'`. Nothing else arms. The amendment also records D23: in the same owner turn, `hand_over` and `start_project_session` with `watchman` may turn on Watchman learning and Agent analytics for the chat's own workbench, inside `HandOver`'s arming transaction (as built; the same `PlanTurnOn`/`WriteTx` pair `arm` uses), so nothing stays on after a refusal. No other orchestrator tool turns them on, and none turns them off. The Agent analytics note in `docs/inventory/features.md` (FEAT-03 exception) names this path too. Guards:
  - `TestWATCHMAN04_NothingActsOnUnarmedSession` — unchanged.
  - `TestWatchmanArm_RefusedUnderAgent` — unchanged.
  - new `TestWATCHMAN04_OrchestratorArmsOnlyInOwnerTurn` — the tool refuses with no conversation, with another context type, on the `project`/`main`/`target` surfaces, and when the turn's last user message is not the owner's.
  - new `TestWATCHMAN04_OrchestratorTurnsOnOnlyByHandOver` — every other orchestrator tool leaves learning and analytics as they were; a hand-over touches only its own workbench; a hand-over refused by the D22 check turns nothing on.
  - new `TestWATCHMAN04_OrchestratorToolsNotOnSessionMCP` — `mcp --surface project` (terminal sessions) and automation surfaces never list an orchestrator write tool.
- **AGENT-04** — "every tool-mode chat surface mounts the main chat's whole tool set" and "every write on a chat surface stays a proposal" get one exception: `orchestrator` mounts exactly the tools of §6.2, and those writes run without a card by the seeded trust, except a Confirm card (D20, D22). `DirectApply` stays off. The `--surface` refusal text gains the name. Guards:
  - `TestChatSurfaces_PinnedOrder`, `TestMCP_SurfaceFlagRejectsUnknown` — the new name is added; every refused value stays refused.
  - `TestAllChatSurfaces_SameAsChatSurfaces` — its expected list does not change; it is renamed `TestAllChatSurfaces_FullSetChats`, since the two lists now differ.
  - new `TestAgent04_OrchestratorToolSetIsClosed` — over the real registry, the mounted set equals the list of §6.2 exactly and no mounted tool is external; an extra tool registered with no surfaces, and one with `AllChatSurfaces()`, is neither listed nor callable by name through `Propose` or `CallRead`.
  - new `TestAgent04_OrchestratorMountsNoConnections` — claude and codex turns of this surface carry no Quick Connection, claude.ai connector or built-in tool.
- **AGENT-07** — "only the owner approves" stays for `actions approve|apply|trust`; amended: the `orchestrator` surface's write tools are `execute` by the 00225 seed, which a migration writes, not an agent; `actions trust <tool> --surface orchestrator` stays an owner verb. Guards:
  - the existing `TestAgent07_*` — unchanged.
  - new `TestAgent07_OrchestratorTrustIsSeedOnly` — 00225 seeds exactly the listed tools, and `actions trust … orchestrator` under agent markers is refused.
  - Amended as well: a third phone approve path. `orchestrator.confirm` approves or rejects a pending Confirm card (D20, D22) of an `orchestrator` conversation; this chat has no outward action to approve (D24). It has the conditions `chat_action_answer` has: the owner's tap on a linked phone, the `permissions` grant read at the call, and `Registry.ApproveSeen` pinned to the `args_sha256` the phone showed. It offers no Allow always. No tool and no CLI verb reaches it.
  - new `TestAgent07_OrchestratorConfirmIsPhoneOwnerOnly` — refused over the socket, without the grant, with a missing or different `args_sha256`, and for an action of another conversation; nothing is executed.
  - new `TestAgent07_OrchestratorUndoClearNeedDesktop` — over the socket both are refused for a caller that is not the signed Desktop.
- **WATCHMAN-03** — unchanged; new `TestWATCHMAN03_OrchestratorAnswerIsNotASource` pins D7 (an ask with an `orchestrator_answers` row — written only by the chat's winning CAS — is left out of the `ask` source, whatever its action's status; an ask whose orchestrator action lost to the owner stays in; no `owner_asks` rebuild).

WATCHMAN-01's limit text changes with the chat's `add_hard_limit`, as #2730's spec §9 words it: "Settings **Add a Limit…**" becomes "the orchestrator chat or `watchman limits add`". Changelog lines go into `docs/inventory/watchman.md`, `agent-actions.md` and `features.md`.

## 9. Guard tests touched

| Test | Fails? | Fix |
|---|---|---|
| `internal/tools/surfaces_test.go` `TestChatSurfaces_MatchSharedFixture`, `TestChatSurfaces_PinnedOrder` | yes | add `orchestrator` to `ChatSurfaces()` and `testdata/chat_surfaces.txt` |
| `internal/hub/slices/sources/registry_test.go` `TestWorkbenchOnlyKindsIsTheRestrictedSet`, `TestPolicyOffToWorkbenchOnlyStartsRestricted` and the expected kind lists | yes | `orchestrator_feed` and `orchestrator_setup` join the restricted list and the full one, `orchestrator_chat` the full one only |
| `internal/hub/wiring_test.go` `TestWorkbenchOnlyIsTheSourcesList` | no: it compares against the list | unchanged |
| Swift `AssistantToolSurfaceTests` (2 methods) | yes | add the case; the test reads the same fixture |
| `internal/tools/registry_test.go` and `inbox_tuning_surface_test.go`: a tool without surfaces is visible everywhere | no: they check other surfaces | unchanged; the exception is pinned by `TestAgent04_OrchestratorToolSetIsClosed` |
| `TestAllChatSurfaces_SameAsChatSurfaces` | no | same expected list, renamed (§8, AGENT-04) |
| `cmd/mcp_test.go` `TestMCP_SurfaceFlagRejectsUnknown` | yes | the surface list in the expected text |
| `TestNewQueryClientMountsExternalConnectionsOnEveryChatSurface`, `TestQueryReserveCapable_EveryChatSurfaceNeedsConnections`, `TestQueryReserveCapable_EveryChatSurfaceRefusesAReserveThatCannotMount` | yes: they loop over `ChatSurfaces()` | loop over `AllChatSurfaces()`, the same four surfaces as today; `orchestrator` has its own negative test (§8, AGENT-04) |
| Swift `AgentToolsContractTests` (`AgentSurface.allCases`) | yes | add the case |
| `cmd/mcp_test.go` `TestMCPChatOptions_NoChatSurfaceBindsDirectApply` | likely | the orchestrator surface does not bind `DirectApply` (it uses seeded trust), so it passes if the binding is built that way; the test is extended to list the surface |
| `TestSchemaGolden`, `TestDesktopTestSchema`, `TestAllTablesExist` | yes | regenerate with `-update`; add `orchestrator_now`, `orchestrator_undo`, `orchestrator_turns` |
| `gen-interface-check`, `TestEveryRegisteredTypeHasAGolden` | yes | `make gen-interface` + goldens for the six commands |
| `registry_test.go` / `registry_automation_test.go` `TrustSurfaces` literals | yes | add `orchestrator` to the expected lists |
| `actions_contract_*` text pins + Swift twin | yes (new case) | new pinned file `actions_contract_orchestrator.txt` |
| `TestChatHandlers_DiscussChatIsNotFound`, `TestConversationOps_MainChatsOnly` | no | unchanged; a positive test beside them: an orchestrator conversation is reachable through its compose route |
| `workbench_sessions_test.go` / `workbench_messages_test.go` refusals outside a terminal | no | unchanged; the orchestrator has its own tools |
| `TestWATCHMAN06_NoActingImports` | no | `internal/orchestrator` is not under `internal/watchman` |
| `TestWATCHMAN02_TwinNeverOverwritesOwnerAnswer` | no | `answer_ask` uses the same Answerer CAS |
| `TestChat03_AdmitNeverExceedsTheBound` | no | compose route is outside the pool |
| #2730's `TestMCP_NoWatchmanSettingsWrite` | yes: it scans the sources and pins the files that may call the settings, limit and `HandOver` writers | add the one `internal/orchestrator` file that calls them; its other half (no tool of a workbench session names those tables) stays as it is, and gets a case asserting `mcp --surface project` lacks `set_watchman_setting` |
| `cmd/actions_test.go` trust-map literals ("… trust = execute on main, target, automation_editor, inbox_tuning, reaction") | yes | the `actions trust` listing gains `orchestrator` for the seeded tools; update the expected strings |
| `TestBGAI01_EveryDaemonSpawnSetsOrigin`, `TestModelCommands_*` | maybe | the Now sweep runs in-daemon behind `aiPhase`; `ai query --compose orchestrator` is already a listed model command path |
| Inbox journal view tests (`WatchmanJournalViewModel` tests) | yes | they move with the view to the console; the WATCHMAN-03 feedback test (`WatchmanFeedbackQueriesTests`) stays unchanged |
| TestProj23 delivery, TestFeed05 phone slice tests | no | new slice gets its own tests |

## 10. Migration 00225

The number is after #2732's 00224, which is already in the umbrella: goose runs without allow-missing, so a database at 00224 would refuse a later 00223. 00223 stays unused (gaps are allowed). If another migration takes 00225 first, this one takes the next free number when it merges.

`00225_watchman_orchestrator.sql`: `orchestrator_now`, `orchestrator_undo`, `orchestrator_turns`, the unique partial index `ON chat_conversations(context_id) WHERE context_type = 'orchestrator'`, the `tool_trust` seed. Mirrored into `schema.sql`; Down drops the tables, the index and the seeded rows.

`00226_orchestrator_answers.sql` (Task 5's review round): `orchestrator_answers (ask_id INTEGER PRIMARY KEY REFERENCES owner_asks(id) ON DELETE CASCADE, action_id INTEGER NOT NULL, answered_at TEXT NOT NULL)`, the chat's answer provenance (D7). Its one writer is `answer_ask`'s CAS transaction; `agent_actions` cannot carry it, as its failure paths reset `result_json`. Mirrored into `schema.sql`; Down drops it. Same renumbering rule as 00225.

## 11. Promises → tests

| Promise | Test |
|---|---|
| tab placement, file tab only while a file is open | `WorkspaceLayoutTests.testWatchmanPane`, `testFilesTabOnlyWithOpenFile` |
| Project setup replaces Agent Settings and mounts #2730's section | `ProjectSetupScreenTests` + design shot |
| feed merges chat, actions, twin items, coach | `TestOrchestratorFeed_Merges`, `OrchestratorFeedQueriesTests` |
| OK/Correct… in the console feeds WATCHMAN-03 | `WatchmanFeedbackQueriesTests` (unchanged) + `OrchestratorFeedViewModelTests.testOKWritesFeedback` |
| Inbox keeps only waiting cards | `ActionStripTests.testNoJournalSection` |
| fresh state each turn | `TestOrchestratorPrompt_BriefPerTurn` |
| tool results fenced; setup edits undoable with a diff | `TestOrchestratorTools_ResultsFenced`, `TestOrchestratorTools_SetupEditHasUndo` |
| D13: chat adds a hard limit; undo removes only its own; no remove/edit tool | `TestOrchestratorTools_AddHardLimitUndoOwnOnly`, `TestOrchestratorTools_ExistingLimitHasNoUndo`, `TestOrchestratorTools_LimitSidecarWarningShown`, `TestOrchestratorTools_NoLimitRemoval` |
| D20: loosening `auto_merge` from the chat is a Confirm card | `TestOrchestratorTools_LooseningMergeNeedsConfirm` |
| D21: coach and OK/Correct… are Mac-only, shown on the phone | `WorkbenchWatchmanSegmentTests.testMacOnlyEntriesHaveNoButtons` |
| D22: no hand-over or start-with-Watchman before who merges is saved; the chat cannot save `all` itself; a row that vanishes mid-way does not arm on the default | `TestOrchestratorHandOver_AsksWhoMergesFirst`, `TestOrchestratorStart_WatchmanRefusedStartsNothing`, `TestOrchestratorTools_FirstAllNeedsConfirm`, `TestOrchestratorHandOver_PassesSavedMerge` |
| D23: the first hand-over turns learning and analytics on and says so; `arm` is unchanged; nothing reaches the MCP stdout | `TestOrchestratorHandOver_FirstTurnsLearningOn`, the existing first-arm tests of `cmd/watchman_arming_test.go`, `TestWATCHMAN04_OrchestratorTurnsOnOnlyByHandOver`, `TestOrchestratorTurnOn_StdoutStaysClean` |
| a hand-over never lands on another target's goal | `TestOrchestratorHandOver_StaleTargetWritesNothing` |
| Confirm from the phone; from the Mac by the usual card route | `TestOrchestratorConfirm_PhoneApproveOnce`, `TestAgent07_OrchestratorConfirmIsPhoneOwnerOnly`, `OrchestratorFeedViewModelTests.testConfirmUsesActionFeed` |
| D25: `workbench_only`: log and setup yes, chat, coach and Now no; `off`: nothing; the switch itself deletes the published chat and keeps the log | `TestOrchestratorFeedSlice_HasOnlyLogAndMerge` (seeded with every entry kind), `TestOrchestratorPolicy_SwitchDeletesChatRecords` (publishes under `allowed`, switches, reads the transport), `TestOrchestratorPolicy_FailedChatDeleteIsRetried`, `TestWatchmanAct_OrchestratorRefusedUnderWorkbenchOnly`, `TestOrchestratorPolicy_QueuedTurnRefused`, `WorkbenchWatchmanSegmentTests.testPolicyHidesComposer` |
| The chat reaches a phone only with the chat grant; a revoke deletes it and keeps the log | `TestOrchestratorChatSlice_OnlyWithChatGrant` (no phone, granted, revoked), `TestOrchestratorChatGrant_RevokeDeletesRecords` (through `OpAllow`, reads the transport), `TestOrchestratorChatGrant_QueuedTurnRefused`, `WorkbenchWatchmanSegmentTests.testChatGrantOffHidesChat` (the record is present because of another phone) |
| a phone tap republishes the setup and the feed | the nudge rows of `hub_contract_cases.json`, read by the Go and Swift contract tests |
| D18: an old phone tap changes nothing | `TestWatchmanAct_StaleOrchestratorTapExpires` |
| merge-is-yours card drawn from `owner_merge_since`, both forms, I merged it, Checking…, not landed + Settle anyway (owner button only), `pr = -1` without it | `OrchestratorFeedQueriesTests.testOwnerMergeCard`, `OrchestratorFeedViewModelTests.testIMergedItCallsWatchmanMerged` |
| merge-is-yours card hidden after a take-back, on both feeds; a racing tap is refused | `TestOrchestratorFeed_MergeCardOnlyWhileArmed`, `OrchestratorFeedQueriesTests.testOwnerMergeCardHiddenAfterTakeBack`, `OrchestratorFeedViewModelTests.testMergedRefusalStaysUntilTheReadDropsTheCard` |
| feed undo applies at once both ways | `OrchestratorFeedViewModelTests.testUndoLinkAppliesAtOnce` |
| D20, D22 for who approves: toward `me` at once with undo; toward `watchman`, or the first `watchman` without a row, is a Confirm card | `TestOrchestratorTools_ReviewKeys` |
| D22: no hand-over or start-with-Watchman while a `review_*` key is not saved; nothing starts; the line leads to the card or to Project setup; a key that vanishes after the check arms nothing | `TestOrchestratorHandOver_AsksWhoApprovesFirst` (hand-over, start, both destinations, the race) |
| the phone's setup record carries who approves, its sources and the pre-fill | `TestProjectSetupSlice_Reviews` |
| the phone's setup card stands above Now until who merges is saved, and reads the `orchestrator_setup` record | `WorkbenchWatchmanSegmentTests.testSetupCardUntilMergeSet`, Kit `WatchmanSetupReadingTests` (current record at once, then each new one; no record = nil) |
| a D22 refusal on the phone leads to the card, or to Project setup | `WorkbenchWatchmanSegmentTests.testRefusalLeadsToCardOrSetup` |
| the phone merges the two records by time; one may be missing | Kit `OrchestratorFeedMergeTests` |
| D14: the phone's Project setup page holds #2730's settings view, the goal editable | Kit/phone test `ProjectSetupPageTests.testHoldsWatchmanSettings` (the three rows and their writes are tested by #2732's Task 14) |
| setup card shown until `auto_merge` is set | `OrchestratorFeedViewModelTests.testSetupCardUntilMergeSet` |
| D16: Now paused, Refresh works | `TestOrchestratorNow_PausedSkips`, `TestOrchestratorNow_RefreshIsOwnerStarted` |
| D17: Home tile opens the console | `WatchmanHomeRowTests.testJournalOpensConsole` |
| board header "Columns…" opens Project setup → Board | `WorkbenchBoardViewTests.testColumnsLinkOpensSetup` |
| clear with orphan actions; clear while a turn runs | `TestOrchestratorClear_KeepsActions`, `TestOrchestratorClear_RefusedWhileTurnRuns` |
| 14-day retention, Clear | `TestOrchestratorRetention_DeletesOlder`, `TestOrchestratorClear` |
| tools act without a card, write `agent_actions` | `TestOrchestratorTools_ExecuteAndJournal` |
| product settings refused | `TestOrchestratorTools_NoProductSettings` |
| hard limits refused | `TestOrchestratorTools_HardLimitRefused` |
| D24: closed tool set, nothing outward | `TestAgent04_OrchestratorToolSetIsClosed`, `TestAgent04_OrchestratorMountsNoConnections` |
| undo CAS | `TestOrchestratorUndo_*` |
| Now rebuild on event, consent, Refresh | `TestOrchestratorNow_*` |
| a phone turn never exceeds the device's grants | `TestOrchestratorTools_PhoneGrantPerTool`, `TestOrchestratorTools_EveryWriteToolHasAGrant`, `TestOrchestratorTools_UnreadableGrantsMeanReadOnly`, `TestOrchestratorTools_UnknownOriginIsReadOnly`, `TestOrchestratorRunner_HubTurnIsNeverMac` |
| `watchman_act` refuses an unlisted command and a missing grant | `TestWatchmanAct_UnknownCommandRefused` (#2730), `TestWatchmanAct_OrchestratorCommandGrants`, `TestOrchestratorCommands_HubNeedsGrant` |
| a stored `orchestrator.*` outcome holds no project data, so a repeat after a revoked grant leaks none | `TestWatchmanAct_OrchestratorReplyHasNoResult` |
| the phone's setup slice equals `orchestrator.setup` | `TestOrchestratorSetupSlice_MatchesCommand` |
| phone segment and read-only setup | `make mobile-test` `WorkbenchWatchmanSegmentTests` |
| §7 failures, §8 contracts | the tests named there |
