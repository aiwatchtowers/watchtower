# Watchman — the goal's chat

Each goal has one chat with Watchman (`context_type = 'watchman_goal'`, `context_id` = the target). This note covers how a turn is built, the tools it has, lines to the agent, files, the model pick and the branches.

Overview: [watchman.md](watchman.md). Session tools: [watchman-chat-sessions.md](watchman-chat-sessions.md). Board writes: [watchman-board.md](watchman-board.md). Check-ins: [watchman-checkin.md](watchman-checkin.md). The iPhone: [watchman-iphone.md](watchman-iphone.md). Specs: `docs/superpowers/specs/2026-12-09-watchman-mode-design.md`, `2026-12-13-watchman-chat-attachments-design.md`, `2026-12-14-watchman-chat-parity-design.md`.

## How a turn is built

`ai query --persist --compose watchman_goal` (`composeKinds`, `cmd/ai_query_compose.go`) runs a turn. `watchmangoal.Compose` builds both prompts from the database; its only writes are the start turn's. With `--tools chat --surface watchman` the turn has the tools below; without it, none and no MCP server. An iPhone turn has the same set (`composedChats`, `internal/hub/tune_runner.go`).

- **Binding**: the conversation must be the Watchman chat of the target in `--context-id` (`checkNarrowContext`). The same check refuses that conversation on every other surface, in `mcp --chat`, `ai query` and `ai session`.
- **Data block**: everything read is one `json.Marshal` value between `<data>` and `</data>`. Marshal escapes `<` and `>`, so no title or tool line can close the block. It holds the time, the goal, criteria, instructions, armed sessions, their newest 20 items and the progress, read in one snapshot, plus `channel_unread` and `claims` (at most 20). The rules say the block is a summary: when it is cut, old or has no answer, the model reads with the tools first.
- **Progress** (`compose_progress.go`) is read once, from the chat's own target (`readProgress`): the counters, the tasks under the goal, today's events in the owner's time zone. Caps per turn: 30 tasks (agents at work first, merged last), 20 events, 200 characters a title or activity. `tasks_not_shown` and `today_not_shown` count the rest.
- **`now`** comes from the `ActivityFunc` the caller passes (`sessionActivity` in the CLI), after the snapshot closed: the open tool call; in an active turn without one `last: <tool>`, else `thinking`; nothing once the turn ended. At most 10 agents, each read once, all within 3 seconds. The rules say that a missing `now` does not mean idle. An agent whose session left its target meanwhile gets none.
- **`now` never carries a shell command.** `Activity.Text` is the owner's view and can be a raw command, so `Compose` takes only `Detail` (a Bash description, a file name, a search query), through `watchman.Redact` before any cut, or the tool's name. A Codex call has no `Detail`. The iPhone gets the same (`ActivityFunc.Redacted`). A permission item does hold its command, redacted before the 2048-rune cut (`watchman.ItemQuestion`), so the chat can explain the decision.
- **Earlier proposals** (`compose_proposals.go`): at most 10, open ones first, each text cut at 600 characters, with status, result or error; `proposals_not_shown` counts the rest.
- **Failures**: unreadable progress leaves out `progress`, tasks and events, and the turn goes on; the log has ids only (FILES-01). A done context ends the turn and starts no further read.

## Tools

The set is narrow and pinned (`narrowSurfaces`, `internal/tools/surfaces.go`, AGENT-04; guards `TestAgent04_WatchmanChatMountsExactlyTheSpecSet`, `TestNarrowSurfaces_Pinned`):

- cards: `watchman_goal_set`, `watchman_instruction_set`, `watchman_agent_line`;
- own writes: `watchman_criterion_tasks`, `watchman_decision_record`, `watchman_channel_post` (a note on `target:<id>` under the goal, hard limits checked), `create_targets`, `update_target` (under the goal only);
- sessions: `get_agent_session`, `message_session`, `stop_session`, `restart_session`, `start_project_session`, `answer_ask`, `close_session`;
- workbench reads: `workbench_info`, `workbench_board`, `list_targets`, `get_target`, `list_comments`, `list_asks`, `get_ask`, `get_review`, `get_spec_review`, `list_sessions`, `search_knowledge`, `get_knowledge_document`;
- work and bus reads: `session_work` (folder, branch, commits, changed files, PR; git 10 s a command, `gh` 15 s, else the stored PR with `stale: true`), `session_file` (content or diff of one file, inside the session's folder, with the folder tools' deny list), `session_replies`, `read_goal_channel`. The first three take only a session of the goal's tree.

Rules:

- **Scope of reads** is the goal's workbench, not its subtree: a goal must see a neighbour that holds a claim or blocks a task. A goal whose target is in no workbench is refused every workbench tool, and `tools/list` leaves them out. No built-in, folder mount, Quick Connection, connector or `get_action` is mounted.
- **Provider**: one with a tool child (a CLI transport); any other is draft-only.
- **No card per step.** In the owner's own turn the writes run at once: migrations 00234, 00278, 00279, 00284 and 00285 seed `execute` trust on the `watchman` surface with `INSERT OR IGNORE`, so an owner's earlier `ask` stays. Settings has the per-tool switch back to a card. A move of a group that is not clean always files a card.
- **Approve checks again** in its own transaction: a deleted target, chat or session, or a session that moved to another target, fails the card and writes nothing.
- **Who wins**: the goal is a compare-and-set on its revision, so a card from an older revision fails as stale. The instruction has no revision: the last write wins.
- **The bus** (`internal/agentbus/watchman.go`, 00278, [agent-bus.md](agent-bus.md)): the chat reads `bench` and the `target:<id>` channels of its goal and the targets under it by its own cursor, and posts as "from Watchman".

## What a session answered (`internal/watchmangoal/session_replies.go`)

- The goal's data of every turn has `last_reply` (300 characters and its time) for each handed-over session with reply text. The read tool `session_replies(session_id, limit)` returns its last 1-5 replies (default 3), newest first, 2000 characters each, fenced like every read. It takes only a session of the goal's tree, in a check-in only one that Watchman has now.
- Both use one reader (`sessionReplyList`, `cmd/watchman_progress.go`): the main thread of the row's current conversation, so nothing of the old one after a restart, and nothing while a fresh start has no conversation id yet. It opens that one transcript and no sub-agent's file (`sessionfeed.ReadMain`). Text is redacted before it is cut.
- The start turn's `session_reply` reads every conversation instead: an answer given before a restart counts.
- A compressed rollout that is corrupt or too large is a failed read, not an empty one; so is a partial read with no reply text (`sessionfeed.ErrPartial`).
- Limit: 5 s shared by one group of reads (`RepliesFor`); after it none starts and a late result is dropped. The groups are the `last_reply` reads of a turn, those of a check-in digest, the start turn's `session_reply` reads, and one `session_replies` call.
- A session taken back during the read is refused and has no `last_reply`. Nothing to read (no transcript, a failed read, over 5 s) is the note "no reply text can be read for #N" or no `last_reply`, never an error; the log names only the session id and the kind of the error.
- The rules forbid asking the owner to paste a session's text or to open a session Watchman holds.

## Cards

- A done `watchman_goal_set` or `watchman_instruction_set` carries `previous`; the Mac and the phone show it as a "Was:" row, clipped to 512 bytes (`cardResultKeys`, `maxResultValueBytes`, `TuneProposal.Previous`).
- **Approve shows only beside the whole text.** Args cut on their way to the phone (over 4000 characters) get a note in place of Approve, and the Mac's two-line Inbox row opens the card instead (`ChatAgentAction.watchmanTools`).
- On the Mac, Approve goes to the daemon through `towerDecide` (the tower socket), never the CLI, because only the daemon types an agent line. With the daemon down Approve fails with a line and the card stays pending.

## A line to the agent

- **Queue**: `watchman_agent_line` stores the owner's words with `sessionmsg.SendOwnerLine` (no header) in `session_messages`, with the goal on the row (`goal_target_id`, `goal_armed`).
- **Typing**: the daemon's `delivery.Deliverer` types it when the session can take a line, and presses Return only when the session is still in scope and its hooks vouch for the run (`sessionline.Vouch`: a fresh read, hooks reported, no permission dialog). Otherwise the line stays typed in the prompt (`TypedLine`).
- **Scope**: `ClaimSessionMessage` checks the row against the goal in its own transaction; a session that left the goal fails the line with nothing typed. One that leaves during the paste keeps the text typed and never submitted, so the Take back wins. A line is not bound to a launch: a restarted run still gets it.
- **Held**: the line is a paste, so unsent text in the session's input holds it, while messages of other sessions pass by the native channel.
- **The chat hears the outcome** (`internal/sessionmsg/delivery/goal_notes.go`): a note with key `watchman:line:<message id>:<stage>`. Stages: `held:<hold>` after a minute in the queue, once per reason; `failed`; `typed` (no Return); `delivered`, only after a `held` note. Each tick reads the rows and the notes already there, so a restart neither loses nor repeats one. A goal without a chat gets none, and a chat younger than the line is not told.
- The data block's `lines` has the newest 10 (state, reason, `held_by`, `left_input_at`, no text). The rules say that an applied line is queued, not delivered.

## Files

The chat takes images, PDFs and text files the way the main chat does. Every other embedded chat refuses them (`TestConversationOps_MainChatsOnly`).

- **Store**: `chatstore.SaveAttachment` (`attachableConversation`) stores a pending `chat_attachments` row, from the Mac's engine or the hub's sealed `chat_attachment` upload.
- **Turn**: `--attachment <id>` (repeatable, refused without `--persist`; ids only on argv, CHAT-04). `BeginEmbeddedWithFiles` checks that every id is a pending file of this chat and links them to the owner row in the turn's one transaction; otherwise the run ends `attachment_missing` with nothing written. A Retry resends the newest owner message's files. The phone's `tune_turn` carries `attachment_ids` (at most 32).
- **Provider** (`handTurnFiles`, `cmd/ai_query_files.go`): Claude gets content blocks (`ai.Client.SetUserBlocks`) as one stream-json line; a turn without files keeps its argv byte for byte. Codex gets text inlined and images as 0600 temp copies, removed after the run.
- **A file the provider cannot take** (a PDF for Codex) ends the run `attachment_unsupported` before anything is written, and the file stays pending (`precheckQueryFiles`, `planTurnFiles`). A routed query is not prechecked, because its leaf is picked per attempt, and a Retry's files are checked only when handed over: either can still fail a written turn. A routed query never falls back on that refusal.
- **Files without text** are sent everywhere; the replay line is `[files: a.png, notes.pdf]`. A blank send with no files is refused.
- **Cleaning**: a turn deletes the chat's pending files older than 7 days (`stalePendingAge`) in its start transaction, and after the commit removes the files no row points at. A target or workbench delete removes its chats' folders (`removeChatFolders`, `cmd/chat_files.go`); a folder that stays is logged by error class. The next Watchman turn of any goal then sweeps every `chat_files/conversations/<id>` folder whose chat row is gone (`removeOrphanConversationDirs`: only a plain number no greater than the highest id ever given, never a link or a file).
- **Not knowledge**: 00233 keeps this chat's images out of `media_items` (`TestMigration00233_WatchmanChatImagesAreNotMedia`).
- **Who wins**: Discard, the sweep and a turn touch only rows with `message_id IS NULL` under `BEGIN IMMEDIATE`; the first commit wins. A turn that loses gets `attachment_missing`: the composer keeps the text, drops the pills and says "Attached files expired — attach them again". Any other refusal keeps both.
- **Shared bytes**: a save equal to a pending file shares its file. The save's insert re-checks that a row still points at the path; when the sweep committed first it writes a file of its own (`TestSaveAttachment_SweptSharedFileGetsAFreshOne`).

## Model pick

- The pick is per chat (`chat_conversations.provider`/`model`, NULL = Auto): Auto or any allowed CLI provider (`providers.RunsChild`). Writers: `chat.new` routing, `chat.set_model`, the hub's `tune_turn` routing; the last write wins.
- The Mac always mounts `--tools chat` and passes no `--provider` or `--model` (`testGoalChatAlwaysMountsChatTools`). The child reads the pick once under the turn lock, before the prompt (`applyModelPick`); a turn of a waiting phone message reads it from its `chat_taken_turns` row.
- A pick pins the turn: no fallback, and a provider whose CLI is missing fails visibly. A provider that is no longer offered (`chatstore.OffersPick`, managed preferences included) runs Auto with the columns kept. A failed read fails the turn before anything is written.

## Branches

The chat is a tree, as the work chat is: quote-reply, Edit of an owner message, Regenerate, and a 1/2 switcher.

- **Links**: `db.ChatBranches` names the Watchman chats. Every writer of their rows calls `db.LinkChatRowTx` in the row's own transaction (`TestChatMessageInserts_AllLink` finds one that does not). Rows with no parent are chained under the leaf by every reader (`db.ChatPathTx`) and by the next link; `chat_conversations.tail_floor` (00243) bounds that tail. 00242 clears a chat's parent links before it is deleted, because a chain deeper than 1000 hits SQLite's trigger-depth limit.
- **Replay** (`watchmangoal.chatHistory`) walks the root-to-start path (`db.ChatPathFrom`), not `created_at` order. The turn's start refuses with `branch_moved` and writes nothing when the leaf has left the row that the prompt was built from (`chatstore.WithTreeAnchor`). A Retry walks from the owner message it reruns, so the failed answer is not replayed; Watchman's notes written after a failed reply stay on the hidden branch.
- **Forms**: `--edit <owner message id>` (new text in `owner_text` on stdin; blank is allowed when the message has files, which are resent) and `--regenerate <reply id>`, each a sibling of the replaced row. A target off the active path, a note, a wrong role or an unknown id is `stale_retry` with nothing written (`ErrNotOnBranch`). `--edit` with `--regenerate` or `--expect-reply` is a usage error.
- **Retry** is allowed only on the newest failed reply. A reply that stopped at the provider's quota is not retried or regenerated (`ErrQuotaStopped`).
- **Select**: `chat.select_branch` and the hub kind `tune_branch_select` move the leaf to the newest leaf under the message (`chatstore.SelectEmbeddedBranch`). During a running turn the reply keeps writing into its own row.
- **Mac**: `ChatSurfaceSpec.holdsTurns` parks a turn while the pick is being stored, and `ChatFeedContext.holdsTurns` locks the controls without "Thinking…". `pinnedProvider` outranks the running reply's route for the next turn.

## Limits

- Messages waiting on the Mac (for the turn or for a free slot) come back after an app restart as one plain draft of their text: files and an edit target are lost.
- An edited message's files stay linked to the original and are sent again with the edit.
- `watchmangoal.ClearTx` also deletes the goal's chat and drafts and hands the chats to the `ChatsGone` hook; no product path calls it today.
