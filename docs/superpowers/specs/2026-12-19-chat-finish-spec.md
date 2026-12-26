# Chats — finish, stage 1: spec

**Design:** [2026-12-19-chat-finish-design.md](2026-12-19-chat-finish-design.md) (approved, ask #2775).
**Mockups:** [docs/design/mockups/chat-finish](../../design/mockups/chat-finish/README.md).
**Board:** #3245 (umbrella), #3249 (this spec). Stage 2 (#3247, repeat a browser task) has its own spec.

This document fixes names, data, rules and tests. Why each thing exists is in the design. Where the two differ, this document says so under "Differences from the design" (§11).

## 1. Scope

| Part | Content | Waits for |
|---|---|---|
| A | Artifact edits by passage: tool, versions, prompt, feed card, editor warning | nothing |
| H | Helpers: stream, storage, gate label, live line, agents list, helper feed | nothing |
| P | Left panel: width, Waiting for you, counts | H for `agents_running` only |
| L | Artifact list, Show changes, right panel tabs, browser in the live line | #3215 in `main` |

One umbrella, one pull request. If #3215 is not in `main` when A, H and P are ready, they ship and L becomes its own umbrella.

Out of scope: files or encryption for artifacts, new phone screens, helpers in Codex or Ollama chats, anything in stage 2.

## Decisions

| Decision | Source |
|---|---|
| Change an artifact with a tool that replaces passages (approach B of the design) | ask #2775. The owner's "берем B" in the conversation was about another variant, artifacts as files, which was dropped later |
| Helpers are short, have no Stop of their own, and look like Workchat | conversation; ask #2775 |
| The left panel is wider and closer to the workbench's sessions panel | conversation; ask #2775 |
| A list of the chat's artifacts for quick access, on the right only | conversation (the list); ask #2775 (the place) |
| The agent browser (#3215) is part of this view | conversation; ask #2775 |
| Browser tasks started from the chat and repeated on a schedule: stage 2, own spec | conversation; ask #2775 |
| Artifacts stay in the database for now | ask #2775 |
| The answer waits for its helpers; no shell command outlives an answer | ask #2775 |
| All calls in the design's §11 (300 pt, open by default, limits, 1 MB, the panel never approves) | ask #2775 |

Calls made in this spec are in §11.

## 2. Part A — data

### Migration A (number claimed when the work starts)

```sql
ALTER TABLE chat_artifacts ADD COLUMN edit_passages INTEGER;  -- NULL = not made by artifact_edit
ALTER TABLE chat_artifacts ADD COLUMN edit_request TEXT;      -- sha256 of the last edit's arguments, NULL as above
INSERT OR IGNORE INTO tool_trust (tool, surface, trust, updated_at) VALUES ('artifact_edit', 'main', 'execute', …);
CREATE TRIGGER agent_actions_artifact_edit_settled
AFTER UPDATE OF status ON agent_actions
WHEN NEW.tool = 'artifact_edit' AND NEW.status IN ('applied','failed','rejected')
BEGIN
  UPDATE agent_actions SET reason = '', args_json = CASE WHEN json_valid(NEW.args_json) THEN json_object(
    'key', json_extract(NEW.args_json, '$.key'),
    'base_version', json_extract(NEW.args_json, '$.base_version'),
    'edit_count', max(COALESCE(json_array_length(NEW.args_json, '$.edits'), json_extract(NEW.args_json, '$.edit_count'), 0), 1)
  ) ELSE NEW.args_json END WHERE id = NEW.id;
END;
```

Down drops the trigger, the trust row and the columns. `schema.sql`, the goldens and the Swift test schema follow the `add-migration` skill.

**Why the trigger.** `agent_actions` rows are never deleted, and the arguments of an edit are chat text, possibly from a Live Slack answer (LIVE-01). While the row is pending the card needs them. Once it settles, the row keeps the key, the base version and the number of edits (a change of the title or the attributes alone counts as one); its `reason` is emptied, because it may quote the artifact. A trigger covers every writer of `status` (apply, reject, dismiss, the 7-day close, `--force`) in that writer's own transaction. The row's result holds numbers only (§3).

**A row left behind.** If a process dies while it runs the edit, its row stays `approved` or `executing`, which neither the trigger nor the 7-day close touches. AGENT-05 says that only `actions apply <id> --force` reclaims an `executing` row, and that stays so: nothing here changes a status. `db.ScrubStrandedArtifactEdits(now)` only reduces the arguments of such `artifact_edit` rows, to the same three fields as the trigger, and empties their `reason`, 10 minutes after `decided_at` (or `created_at` when nobody had to decide). It touches only rows with a `conversation_id`, which the always-on host's journal never ships. The daemon calls it from its own phase, `phaseArtifactEditScrub`, on every host and outside the writer-lease gate: these rows are local to their host, and `phaseApprovalSweep` runs only where the lease is held. The 10 minutes are the row's minimum age; the text goes in the next full daemon cycle.

- The sweep does not change the result of a live edit: `Apply` has read the arguments before `Execute`.
- An `approved` row applied by hand after the scrub has no edits left; the tool refuses it ("the text of this edit is gone; ask the chat again") and writes nothing.
- The card in the chat shows such a row as "Interrupted. Check the artifact's current version." from the same 10 minutes, worked out on read, not stored.

**Deleting a chat with a pending edit.** Today a deleted chat leaves its pending row to the 7-day close. For `artifact_edit` the approve fails ("the chat was deleted") and settles the row; otherwise the 7-day close does. Either way the trigger removes the text.

**A rejected, failed or expired edit made no version, so its proposed text is then kept nowhere.** The card shows the text until the decision.

### Current version

`chat_artifacts.message_id` names the answer a version belongs to. An owner's version carries the message of the version it was made from.

**The visible branch** is the chain of `parent_id` from `chat_conversations.active_leaf_message_id`; a NULL or missing leaf means every message (as `activePath` and `chatBranchTx` do today).
**The current version** of a key is the highest `version` whose `message_id` is on the visible branch.

One implementation, in `internal/db/chat_artifacts.go`, because `internal/tools` cannot import `chatstore` or `chat`:

| Function | Use |
|---|---|
| `CurrentChatArtifacts(ctx, q, conv) ([]ChatArtifactHead, error)` | id, key, kind, title, version, message_id, edited, edit_passages, created_at for each key; no content |
| `CurrentChatArtifact(ctx, q, conv, key) (*ChatArtifact, error)` | the same rule for one key, with content |
| `CanReplaceChatArtifact(ctx, q, a, answerID) (bool, error)` | the in-place rule below |

`q` is a `*sql.Tx` or the database. Both reuse the branch SQL in `internal/db/chat.go`. Callers after this change: `list_chat_artifacts`, `get_chat_artifact` without a version, the replay note, `chatFeedArtifactsTx`, `ReadList`'s count, `artifact_edit`, `saveArtifactVersionTx`, and `artifactCommentsTextTx` in `internal/chatstore/comments.go`, which tells the model the title and version the owner's comments are about. `get_chat_artifact` with a version still reads any branch. `internal/kb/source_chat_artifact.go` reads the kept version by number and does not change.

**The Mac's artifact panel moves to the same rule in this part**, not in L. Today `ChatArtifactQueries.versions` returns every version of every branch and the panel takes the last as the latest: after Regenerate it would show the sibling's version, and an owner's edit of it would land on the hidden branch, where the model never sees it.

- `ChatArtifactQueries.versions` returns only versions on the visible branch; its last is the current version. The version menu lists those.
- `ChatArtifactQueries.highestVersion` gives the highest number of the key on any branch, for the "vN is being written" label.
- `editArtifactTx` (the owner's save) refuses no text: the new version takes the base's `message_id` if that message is still on the visible branch, else the current version's, else the base's. So an owner's save is always on the branch they see, also when the branch changed while they typed.
- Go and Swift share one fixture of trees, `internal/db/testdata/current_artifacts_cases.json`.

**A comment's place is worked out on read, never stored.** Today every panel reload finds each comment in the last listed version and writes the outcome: found moves `artifact_version` to it, lost sets `outdated` for good. Once the list follows the branch, a look at another answer would write that answer's outcome into comments of the first one, also when the comment was made on a version both answers share. So these writes go away:

- `artifact_version` stays the version the comment was made on.
- A comment is shown while that version is on the visible branch. Otherwise it is hidden and untouched.
- `ArtifactCommentReanchor.plan` walks the visible versions from the comment's own to the current one, in order. Found in every one: live, highlighted in the current version. Missing in one: shown as outdated **on this branch**. A passage that comes back later therefore still does not re-attach the comment, as today. Rendered texts are cached by version id and content.
- The panel switches to another answer: the same comment may be outdated there and live here. Nothing was written, so the return shows it as it was.
- A comment shown as outdated is not sent with the batch. It offers **Delete** if it was never sent and **Resolve** if it was: the rules of the stored status, so the engine's two operations do not change.
- The operation `comment_reanchor` is removed from the engine, the wire and the Mac's writer; the Mac was its only caller. An older client that still sends it gets "invalid" and loses nothing.
- Rows already stored as `outdated` stay so; the status stays in the CHECK and no migration is needed.
- `artifactCommentsTextTx` refuses to send a comment whose version is not on the visible branch (`ErrInvalid`), because the branch may switch between the panel's read and the send. The comment stays open.

**In-place rule.** A write replaces version V instead of adding one only if all hold: V is the highest version of the key in the whole conversation; V belongs to the answer being written; `edited = 0`; no `chat_artifact_comments` row names V; `chat_knowledge_artifacts` does not name V. Otherwise the write is `MAX(version) + 1` over the whole conversation, so numbers stay unique and a branch may skip some.

`saveArtifactVersionTx` (the end of an answer) adopts the same rule. Today it checks only the message and `edited`. It needs the rest because a version is now visible, and can be commented on or kept, before its answer ends. It sets `edit_passages` and `edit_request` to NULL: a full text is not an edit.

## 3. Part A — the tool

`internal/tools/artifact_edit.go`, `NewArtifactEdit()`. Listed on `tools.AllChatSurfaces()`, because every full chat surface mounts main's set (AGENT-04); `External: false`; `NoRetry: true`. It works in a main chat only: on another surface, or in a conversation with a context type, the call is refused before an `agent_actions` row exists ("artifacts can be edited only in a main chat"), so no owner is asked to approve an edit that would fail. `Execute` checks the context type again in its transaction. The trust seed stays `main` only. The tool's description says where it works.

Input: `key` (string), `base_version` (integer ≥ 1), `edits` (0–50 of `{old_text, new_text}`, `old_text` not empty), `title` (optional), `attributes` (optional string map). Unknown fields are refused, and so is a key given twice in one object (the registry, for every write tool): Go and the app read such JSON differently. The row stores the decoded change, not the bytes sent.

### Steps of `Execute`

All in one `BEGIN IMMEDIATE` transaction. Text work is in memory on at most 1 MB, with no network or model call, so the write lock is held briefly.

1. The answer: the `assistant` message of `Binding.ConversationID` with the binding's turn id. None → "the chat or the answer was deleted". The proposal checks the same, so such a call leaves no row.
2. The answer must be on the visible branch. If not → "this answer is no longer shown in the chat; ask for the edit again".
3. The current version of `key`. None → `no saved artifact "<key>" in this chat. An artifact written in this answer can be edited only in the next one.`
4. If the current version belongs to this answer and its `edit_request` equals the sha256 of this call's canonical arguments (without `reason` and empty fields) → `already applied as v<current>`. This catches a repeat after a crash, also when `old_text` still occurs inside the new text (an insertion).
5. `base_version` must equal it. If not → `changed since v<base>, read v<current>`.
6. Apply `edits` in order to the text, then `title` and `attributes`. Edit *i* with a number of matches *n* ≠ 1 → `edit <i>: old_text matches <n> times, must match exactly once; nothing was changed`.
7. The text and attributes must pass the checks below and must differ from the base ("nothing to change"). More than 1,048,576 bytes → "the artifact would be larger than 1 MB". Each edit of step 6 is held to the same limit before its text is built.
8. Write. **In place** if the in-place rule holds **and** the answer still runs, else a new version with `message_id` = the answer and `edited = 0`. `edit_passages` = number of edits, at least 1 when only the title or attributes changed; an in-place write adds to it. `edit_request` is written in the same statement.

**The answer runs** when `chat_turn_leases` has a row for this conversation with this turn id. The message's status is not used: a stopped answer is also `partial`.

Result: `{"key", "kind", "title"?, "version", "passages", "changed_lines": [[from, to], …]}`, where `passages` counts this call's edits, at least 1, and line numbers refer to the new text. The title is left out of the stored result when the conversation is marked Live Slack. No artifact text is returned; the model wrote the new text itself.

**Failures wait on nobody.** Every error of `Execute` is wrapped in `tools.Permanent`, so the registry settles the row at once: failed and dismissed, with the reason. An ordinary failed row would count as waiting for the owner in the Inbox and the panel for 7 days, while the model has usually repaired the edit in the same answer (APPROVAL-01, §10). The model gets the same error text, and the chat's step and card show the reason. No card offers Retry.

**A helper may call the tool.** Helpers have the chat's tools, and the call does not say who made it. The edit belongs to the answer, by the same rules.

### Pure part

New leaf package `internal/chatartifact` (imports only the standard library):

- `Apply(base Artifact, change Change) (Artifact, []LineRange, error)`
- `Validate(a Artifact) error`
- `AttributeKeys(kind string) []string`

| Kind | Check after an edit | Attributes that may change |
|---|---|---|
| `table` | parses as CSV, has a header row, and no row has more cells than the header | none |
| `event` | `start` parses as ISO 8601 with an offset or as a day; `end`, if present, parses, is in the format of `start` (both times or both days) and is not before it | `start`, `end`, `attendees`, `location` |
| `email` | `to` and `cc`, if present, are comma-separated addresses | `to`, `cc`, `subject` |
| `slack` | nothing more | `channel`, `thread_ts`, `permalink` |
| `code` | nothing more | `language` |
| `document`, `html` | text is not empty | none |

Another attribute name is refused and the error lists the allowed ones. An empty value removes the attribute; `start` of an event cannot be removed. Today a full artifact is checked only for its fence and attribute syntax, so a stored artifact may already fail these checks. **A check that the base version also fails does not block the edit**: an old uneven table can still be edited.

### What the step stores

`chat_turn_steps.args_json` and the step's event would otherwise hold a second copy of the text. `chat.StepArgs(name, args)` reduces the arguments of `artifact_edit` to `key`, `base_version` and `edit_count`. Both writers of steps call it: `Turn.stepStarted` for the chat's steps, for every provider, and the helper writer (§6) for a helper's steps.

### A late approval

With trust `ask` the row waits. `Registry.Apply` rebuilds the binding from the row, including conversation and turn, so `Execute` runs unchanged. By then the lease is gone or belongs to another turn, so step 8 makes a new version under the original answer. Step 5 refuses if a later answer or the owner changed the artifact.

The approval may run in another process, so the engine is not told. While a subscribed conversation has an `artifact_edit` row in `pending`, `approved` or `executing`, the engine reads the status of those rows once a second and calls `changed(conv)` when one settles. No such row, no reads; and a row older than the 10 minutes of §2 is no longer read.

### Prompt

- `ArtifactsContract()` becomes `ArtifactsContract(canEdit bool)`; `BuildSystemPrompt` passes true when the surface is `main` and Watchtower tools are available. False gives exactly today's text.
- With true, the rule "To revise an artifact, emit it again in full…" becomes: for a change smaller than most of the artifact, read it with `get_chat_artifact` unless you know both its current text and its version, then call `artifact_edit`; write it again in full under the same key only for a near-total rewrite; never both for one key in one answer; when `artifact_edit` says the artifact changed, read it again and repeat. The rule on owner comments uses the same choice.
- `get_chat_artifact`'s description names `artifact_edit` as the reason to read.
- Replay: when the rendered history holds an artifact, or an edit of one, and no message holds the current version's whole text (an owner's edit or a version made by `artifact_edit` is not in a message's text: it holds the old fence and a receipt), the transcript ends with one line per key: `artifact "q4" is now at v5; read it with get_chat_artifact`. At most 20 lines, newest first, inside `ReplayCapChars`.

### Feed

`FeedMessage` gains `edited_artifacts` (`omitempty`): `[{key, kind, title, version, passages}]`, read from rows with `message_id` in the window, `edit_passages IS NOT NULL` and `edited = 0`, at most 20 per message, labels clipped by `maxLabel`. It is not a part, so `parts.json` and CHAT-06 do not change. `chatFeedArtifactsTx` uses the current version rule.

`ChatWire.ChatFeed.Message` decodes it with `decodeIfPresent`. `ArtifactPartView`'s card is reused: title, "Updated · v4 · 2 passages changed", **Open**. If the message's status is not complete and it has no running turn, the second line is "Updated · v4 · answer stopped". The card shows on the Mac and in an updated phone app; on the phone Open does what the artifact card does there today.

The tool does not open the right panel: `keyToAutoOpen` keeps reading only artifacts written in the text.

### Editor

`ArtifactPanelModel` remembers the id and text of the version the edit began from. While editing, if a newer version exists, or the text of the base version was replaced in place, a line shows "v5 appeared while you were editing" ("v5 was changed while you were editing" for the second case) with **Save mine** and **See v5**.

- **Save mine** is today's save: the owner's text becomes the next version.
- **See v5** shows v5 and keeps the draft; **Back to my edit** returns to it.
- The plain Save button is replaced by this line while it shows.

The owner's typed text is never dropped without Cancel.

## 4. Part A — writers, races, failures

`chat_artifacts` is written by: `artifact_edit` (a tool process or the hub), `Turn.finalize` (the engine), and the engine's `artifact_manage` (owner's edit). All use immediate transactions, so writes are ordered.

| Race or failure | Winner / result | Test |
|---|---|---|
| Owner saves before the tool writes | Owner; the tool refuses at step 5 | A-T1 `TestArtifactEdit_OwnerSaveWins` |
| Owner saves after the tool wrote | Both kept; owner's is the next version | A-T2 `TestArtifactEdit_ThenOwnerSave`, Swift `ArtifactPanelModelTests.testSaveMineAfterNewVersion` |
| Tool replaces in place the version the owner is editing | Warning line; owner's text is the next version | A-T3 Swift `testInPlaceChangeWhileEditingWarns` |
| Edit and full text for one key in one answer | Full text, at the end of the answer, in place | A-T4 `TestTurnFinalize_FullTextReplacesEdit` |
| Two tool calls at once on the same base | The first; the second refuses at step 5 if it made a new version, otherwise its own base is still valid and its passages are checked against the new text | A-T5 `TestArtifactEdit_ConcurrentCalls` |
| A comment or Keep lands between two edits of one answer | The commented or kept version stays; next version | A-T6 `TestArtifactEdit_CommentedOrKeptIsNotReplaced` |
| Regenerated answer | Its current version ignores the sibling's edit | A-T7 `TestCurrentChatArtifact_Branches` (feed, list, tools, replay share the fixture) |
| Chat or answer deleted | Refused, nothing written | A-T8 `TestArtifactEdit_DeletedConversation` |
| Process dies before commit | Old version intact; the scrub (§ "A row left behind") removes the row's text in the first full daemon cycle after 10 minutes and leaves its status; the card says "Interrupted"; the 1-second read ends | A-T9 `TestArtifactEdit_CrashBeforeCommit`, `TestAgent05_ScrubStrandedArtifactEditKeepsStatus` (9 and 10 minutes, `approved` and `executing`, other tools untouched, a later apply or `--force` writes nothing) |
| Process dies after commit, before the model hears | Version stays; the same call again refuses at step 4 | A-T10 `TestArtifactEdit_RepeatAfterCommit` (replacement and insertion, new version and in place) |
| Answer stopped or failed | Edits stay; card says so | A-T11 `TestFeed_EditedArtifactOfStoppedAnswer` |
| Approved late | New version under the same answer, or refused if the base moved or the answer left the branch | A-T12 `TestArtifactEdit_LateApproval` (three cases) |
| Late approval from another process | The open feed updates within about a second | A-T13 `TestEngine_LateApprovalWakesFeed` |
| Restart | List, card and versions come from the database | A-T14 reload in `TestFeed_EditedArtifacts` |
| 0, 1, 2 matches; 50 and 51 edits; 1 MB and 1 MB + 1 byte; no-op; bad table; bad base | As in §3 | A-T15 table tests in `internal/chatartifact` |
| The settled row or step holds no artifact text | Trigger and `StepArgs` | A-T16 `TestLIVE01_ArtifactEditLeavesNoTextInActions` (applied, failed, rejected, 7-day close, forced, stranded; the step of the chat and of a helper) |
| The tool refuses: no match, moved base, bad result | The row is settled; the Inbox count and the panel's Waiting do not change | A-T17 `TestApproval01_RefusedArtifactEditNeverWaits` |
| Owner comments on an artifact whose newest version is on another branch | The message names the visible version | A-T18 `TestCommentMessage_CurrentVersionOnBranch` |
| Branch switched while the owner edits, then Save | The text is the next version on the visible branch | A-T19 `TestEditArtifact_BaseLeftTheBranch`, Swift `ArtifactPanelModelTests.testVersionsFollowTheBranch` |
| A comment on a version that two answers share; one answer's next version drops the quote; the owner looks there and comes back | Outdated there, live here; no row changed | A-T20 Swift `ArtifactCommentsModelTests.testCommentIsJudgedPerBranch` (shared version, own version, quote that comes back, open and sent) |
| The branch switches before comments are sent | The send is refused; the comments stay open | A-T21 `TestArtifactComments_HiddenBranchNotSent` |

## 5. Part H — stream

### Process

`claudeArgs` adds `--forward-subagent-text`; `claudeEnv` adds `CLAUDE_CODE_DISABLE_BACKGROUND_TASKS=1` after the owner's environment, so it wins. Both only for the main chat surface's warm session; embedded chats keep today's arguments.

**Older CLI.** There is no version check today. If the child exits before its first stream line and its stderr has `unknown option '--forward-subagent-text'`, the backend starts it once more without the flag and remembers that for this binary path and modification time until the process ends. The owner sees no error. Without the flag, helpers still show their task, steps and result. An old CLI that ignores the variable may still run a helper in the background; its permission request after the answer is refused, as today.

### Events

Facts measured on Claude Code 2.1.353: a helper's `assistant` and `user` lines carry `parent_tool_use_id` = the id of the `Agent` call; `system` lines `task_started`, `task_updated` and `task_notification` carry the task's `task_id`, `tool_use_id`, type, description, prompt, status and final summary; every line except a control request has a `uuid`.

`internal/chat/events.go` gains:

| Event | Fields beside `turn_id` and `helper_id` (= the Agent call's id) |
|---|---|
| `helper_start` | `agent_id` (the `task_id`), `helper_type`, `description`, `task` |
| `helper_text` | `event_key` = `<line uuid>:<block index>`, `text` |
| `helper_tool_start` / `helper_tool_wait` / `helper_tool_end` | as the chat's own tool events; `id` = the helper's tool call |
| `helper_end` | `status` (`done`, `failed`, `stopped`), `summary` (the result), `error` |

Every helper event may carry `dropped`, the running count of events not kept.

Translator rules (`internal/chat/claude_translate.go`):

- A line with `parent_tool_use_id` goes to the helper branch and never to the chat's own steps or text. **This also fixes today's leak**: `toolResults` ignores the parent, so a helper's tool result becomes a nameless step of the answer.
- `task_started` starts a helper. If a helper's line comes first, the helper starts with type "Helper" and the description of its `Agent` call when known; a later `task_started` fills it in.
- The helper's first `user` text is its prompt and is not repeated in the feed. `thinking` blocks and the CLI's internal tools are skipped. `output_file` is a local path and is never read into an event.
- The result is `task_notification.summary`, else the helper's last text, else the `Agent` call's tool result.
- `closeLost`, used after an unreadable line, also ends the helpers' open steps.
- When the turn ends by itself, a helper without an end gets `helper_end` `failed` with "the helper did not finish"; an interrupted turn sends no `helper_end`, and `finalize` closes the helper: `stopped` after the owner's Stop, else `failed` with "the chat stopped before it finished".
- A helper started by a helper is listed beside it, flat, under the same answer.

**Limits**, applied in the translator so that the replay buffer is bounded too: 500 events and 256 KB of text per helper. The text that crosses the limit is cut there. After a limit, texts are dropped; tool events are still sent but marked `dropped` and without arguments. They keep their name, because a Slack step must still mark the chat, and their sources, for the answer's Sources. `task` and the result are cut at 64 KB each.

`Turn.Apply` ignores event types it does not know, so a newer child under an older engine does no harm. After an app update an older child under a newer engine sends no helper events; its answer ends as today.

## 6. Part H — storage

### Migration B

```sql
CREATE TABLE chat_turn_helpers (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  message_id INTEGER NOT NULL REFERENCES chat_messages(id) ON DELETE CASCADE,
  seq INTEGER NOT NULL,
  tool_id TEXT NOT NULL,
  agent_id TEXT NOT NULL DEFAULT '',
  type TEXT NOT NULL DEFAULT 'Helper',
  description TEXT NOT NULL DEFAULT '',
  task TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT 'running' CHECK(status IN ('running','done','failed','stopped')),
  result TEXT NOT NULL DEFAULT '',
  error TEXT NOT NULL DEFAULT '',
  dropped INTEGER NOT NULL DEFAULT 0,
  extra_sources_json TEXT NOT NULL DEFAULT '[]',   -- sources of steps past the limit, no repeats, at most 200
  used_live_slack INTEGER NOT NULL DEFAULT 0,
  started_at REAL NOT NULL,
  ended_at REAL,
  UNIQUE(message_id, tool_id)
);
CREATE TABLE chat_turn_helper_events (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  helper_id INTEGER NOT NULL REFERENCES chat_turn_helpers(id) ON DELETE CASCADE,
  seq INTEGER NOT NULL,
  event_key TEXT NOT NULL,          -- "<line uuid>:<block>" or the tool call's id
  kind TEXT NOT NULL CHECK(kind IN ('text','tool')),
  text TEXT NOT NULL DEFAULT '',
  name TEXT NOT NULL DEFAULT '',
  args_json TEXT NOT NULL DEFAULT '{}',
  ok INTEGER,
  waiting INTEGER NOT NULL DEFAULT 0,
  summary TEXT NOT NULL DEFAULT '',
  sources_json TEXT NOT NULL DEFAULT '[]',
  started_at REAL NOT NULL,
  ended_at REAL,
  UNIQUE(helper_id, event_key)
);
```

Both go away with the message or the conversation through the cascade. The revoke-purge coverage test names them.

### Writer

`internal/chatstore/turn_helpers.go`, called from `Turn.Apply`, is the only writer of events; `finalize` and `MarkChatTurnSessionLost` (below) also close rows. Each event is stored in its own short transaction when it arrives, as a chat step is.

- **Replay.** After the hub restarts, `adopt` replays the running turn from its start. Every write is therefore an upsert on `(message_id, tool_id)` or `(helper_id, event_key)`; a step that has ended is not opened again; `dropped` is the maximum of the stored and the received value, and `extra_sources_json` is a union by link. A replay changes nothing that is already stored.
- **LIVE-01.** When a helper's tool starts and `isSlackConnectorStep(name)`, the same transaction sets `used_live_slack` and marks the conversation, also for a step over the limit. The check at the end of the answer (`usedSlackConnector`) reads `chat_turn_steps` and `chat_turn_helpers.used_live_slack`.
- **End of the answer.** `finalize` closes helpers still running, in its own transaction: `stopped` for a stopped answer, else `failed`.
- **Lost session.** `MarkChatTurnSessionLost` becomes one transaction: the message's error code, as today, and that message's running helpers → `failed`, "the chat stopped before it finished", with their open steps ended. All callers get it.
- `failWrite` covers the new writes. A failed write is handled as a chat step's is; the answer goes on.

### Permission gate

`permissionRequest` gains `AgentID` from the control request's `agent_id`. The translator knows which helper has that `task_id`; the gate then sends `helper_tool_wait` to that helper's step, not `tool_wait` to the chat. `ConnectorCall` and `BuiltinCall` gain `AskedBy` (the helper's description, at most 120 characters), stored in the row's `reason` as `Asked by: <description>` when the reason is empty, else on a new line after it. An unknown `agent_id` gives "Asked by: a helper". The description is written by the model: it is shown as plain text and never used in a decision or in an Allow always rule.

Cards that Watchtower's own write tools file have no such line.

### Reading

- `FeedMessage.helpers` (`omitempty`): `[{id, type, description, status, started_at, ended_at, action, steps, rev, error}]`. `action` is the current step's label, `rev` the last event's `seq` plus its state, so a client knows when to read again. Descriptions are clipped by `maxLabel`; at most 50 helpers per message, the count of the rest in `helpers_more`.
- Operation `chat_helper` (`registerMacOps`): `{conversation_id, helper_id, after_seq}` → task, status, result, error, dropped and up to 200 events after `after_seq` or changed since. A helper of another conversation is `not_found`.
- `sourcesPart` adds the sources of helper events and `extra_sources_json` after the chat's own, without repeats.
- **The phone gets no helpers.** `FilterFeed` for `Client.Kind == "phone"` and the hub's `chat_feed` encoder remove `helpers` before the size limit is applied. `relay_ops.json` does not gain `chat_helper`. The `Agent` step itself stays a normal step there, as today.

## 7. Part H — Mac views

`Views/Workbench/WorkchatLiveLine.swift`, `WorkchatStepsList.swift` and the list inside them move to `Views/Shared/Live/` and take a value type `LiveWorkSnapshot` (current action, steps, agents, started at, error) instead of `SessionFeedLive`. `SessionFeedLive` and the chat's feed each get an adapter. `SessionChatSubagentView`'s header and footer are shared the same way; its rows stay Workchat's, because a chat helper's events are drawn with the chat's own text and step rows.

| Element | Rule |
|---|---|
| Live line | 22 pt, above the composer, in `ChatThreadView`, for the main chat surface. Shown while the answer runs; after it, only if it used helpers, with their number; gone when the next answer starts |
| Click on the action / on the number | steps list / agents list above the line; Esc or a second click closes |
| Agents list | working first, by start; finished folded under "N finished"; a red dot and the reason on a failed one |
| Helper feed | replaces the chat's feed and composer in place, with **‹ chat name**, the task, texts and steps, and "This helper works for the chat. Write in the chat itself."; "N events not shown" when `dropped` > 0 |
| A helper of an older answer | opened from that answer's `Agent` step |
| Stop | none on a helper; the answer's Stop stops all |

An open helper whose chat is switched, deleted or regenerated closes back to the chat's feed. A pending approval of a helper is in the chat's feed, so the helper view shows "Waiting for your approval in the chat" with **Show**.

**Feed position.** #534 keeps a chat's reading place outside the view, by chat key, with a test that it survives leaving and returning. Opening a helper relies on it. If that work is not in `main` when this part starts, the feed stays mounted under the helper view (hidden and not interactive) until it is.

Workchat must look and behave the same. `WorkchatLiveLineTests`, `WorkchatLivePresentationTests`, `WorkchatStepsPresentationTests`, `WorkchatAgentsListTests`, `SessionFeedSubagent*Tests` and `SessionSubagentLifecycleTests` keep every assertion; only the construction of inputs may change. Before and after screenshots of Workchat are compared (`make desktop-shots`).

### Failures

| Case | Result | Test |
|---|---|---|
| Two helpers side by side, results interleaved | Each event goes to its helper; the answer has no extra step | H-T1 `TestClaudeTranslator_Helpers` (a recorded, scrubbed fixture), H-T2 `TestChat02_HelperResultIsNotAChatStep` |
| Event for an unknown helper | Row of type "Helper" | H-T3 `TestTurn_HelperEventBeforeStart` |
| App or hub closes with helpers running | Failed, with the reason | H-T4 `TestMarkChatTurnSessionLost_ClosesHelpers` |
| Hub restarts, child lives, turn is replayed | Same rows as without the restart | H-T5 `TestReattach_HelperReplayIsIdempotent` |
| Owner stops the answer | `stopped`; feeds stay | H-T6 `TestTurn_StopMarksHelpersStopped` |
| Crash right after a helper's Slack step started | Chat is already marked | H-T7 `TestLIVE01_HelperSlackStepMarksOnStart` |
| Slack step over the 500 limit | Chat is marked | H-T8 `TestLIVE01_HelperStepOverLimitMarks` |
| The mark at start was missed | Marked when the answer ends | H-T9 `TestLIVE01_HelperBackstopAtFinalize` |
| Limits: 500 / 501 events, 256 KB / +1 byte in a multi-byte character | Cut, counted, valid UTF-8; the sources of later steps still reach Sources | H-T10 `TestClaudeTranslator_HelperLimits`, `TestTurn_HelperSourcesPastLimit` |
| A write fails | As for a chat step | H-T11 `TestTurn_HelperWriteFails` |
| CLI does not know the flag | One more start without it | H-T12 `TestClaudeBackend_NoForwardFlag` |
| Two helpers wait for approval at once | Two cards, each with its name; each step waits | H-T13 `TestGate_AskedByHelper` |
| Conversation deleted while helpers run | Rows gone; later events are dropped as for steps | H-T14 `TestTurn_HelperOfDeletedConversation` |
| Phone feed | No helpers, size unchanged | H-T15 `TestFilterFeed_PhoneHasNoHelpers`, `TestChatFeedSource_NoHelpers` |
| Helper opened, then chat switched or deleted | Back to a chat's feed | H-T16 Swift `ChatHelperFeedTests` |
| Line rules | As in the table above | H-T17 Swift `ChatLiveLineTests` |

## 8. Part P — left panel

### Go list

`ListConversation` gains optional fields, read in the same query as today:

| Field | Value |
|---|---|
| `artifact_count` | keys with a current version (§2), so the number equals the header's |
| `agents_running` | running helpers of the answer whose lease is live |
| `pending_at`, `pending_title` | age and one-line title of the oldest pending action. The title comes from `inboxfeed`'s approval text, else from the tool's title; empty for a tool with none, never its raw id |

`ReadList` covers 200 chats, so the counts join on the `path` CTE instead of running per chat. H adds `agents_running`; before that it is absent. An index on `chat_artifacts(conversation_id)` exists through the UNIQUE constraint.

### Panel

- `ChatView.historyWidth` becomes `@AppStorage("chat.historyWidth")`, default 300, with `PanelResizeHandle`, 200…480. A stored value outside the range is clamped. The window's minimum width and the right panel's rules win: if both do not fit, the left panel is drawn narrower, not below 200, and the stored value is kept.
- `chat.historyVisible` defaults to true. A stored false stays false.
- `ChatListSections` (shared `ChatUI`) gains the kind `waiting`, first in order, on the Mac only: the phone's list passes `showsWaiting: false` and does not change. A chat with a pending action is taken out of its usual section. Order in it: oldest wait first.
- A waiting card shows title, `pending_title`, age and **Open**. It has no approve or reject. Deleting a chat from the card works as on a row.
- Counts: an icon and number for helpers, then artifacts; zero is not drawn. Each has an accessibility label ("2 helpers working", "3 artifacts"). Below 240 pt the project name goes first.
- While the pointer is over the panel the order of rows and their sections are frozen. Text, counts, and the disappearance of a deleted chat still update; a new chat appears when the pointer leaves, except one the owner just made. Keyboard movement uses the order shown.

| Case | Result | Test |
|---|---|---|
| Waiting chat that is also pinned | Listed once, in Waiting | P-T1 `ChatListSectionsTests` |
| Approved elsewhere while the pointer is over the panel | The card loses **Open** and says "Answered"; it moves when the pointer leaves | P-T2 `ChatPanelModelTests` |
| Width stored as 90 or 2000 | Clamped | P-T3 `ChatPanelLayoutTests` |
| Stored "hidden" from before | Stays hidden | P-T4 `ChatPanelLayoutTests` |
| Counts with two variants of an answer | Equal to the list's and the header's | P-T5 `TestReadList_ArtifactCountFollowsBranch` |
| Helper row left running, lease gone stale | Not counted | P-T6 `TestReadList_AgentsRunningNeedsLiveLease` |
| Older hub without the fields | No counts; waiting card shows the tool's name and no age | P-T7 `ChatListDecodingTests` |

## 9. Part L — right panel, after #3215

Starts from `main` with #3215 in it. Compared with what merged (`4ee52c7054`) and revised.

What #3215 gives the chat: `ChatInspectorMode.browser`, and per chat a `BrowserPanelModel` (`ChatViewModel.browserPanel`, nil on the landing and on a project page) with `browser`, `state`, `status`, `notice`, `isOpen`, `isInFront`, `autoOpened`; the site is the host of `address`, the last action is `lastAct`. Stop, the grant and the sign-in stay in its panel.

- `ChatArtifactQueries.currentList(conversationID:)` reads the list with the current version rule, over the shared fixture of §2.
- `ChatInspectorPolicy` separates "the panel is open" from "something is selected". Tabs: Artifacts and Sources always; Browser when this chat has a browser, or its panel is open or was opened in this run of the app. Nothing new is stored for it. Choosing the Browser tab opens the browser's panel. Target and embedded chats have no right panel, so no Browser tab.
- The panel is open or closed for the whole Chats tab, stored per workspace beside its width. A browser that opened by itself does not change that: it shows in its own chat only.
- Closing hides the panel and never ends anything: the browser goes on, an artifact's open edit is kept by Task 6's rule (`KeptArtifactEdits`). The list, another branch, another chat and another tab follow the same rule.
- Another chat is never shown with its panel over the conversation (#3301). The line about a failed artifact save is also shown above a panel that covers the conversation.
- While an artifact's edit is open the agent's first page opens the browser behind it; its tab is there.
- Header button with the count: opens on the Artifacts tab's list, or closes the panel when that tab is showing. With no artifacts it has no number and opens the empty state.
- Row fact, first that applies: "edited by you" (`edited`), "changed in the last answer" (its message is the newest answer), then for a table "N rows". Order: `created_at` of the current version, newest first. An in-place write by the tool also updates `created_at`.
- List or artifact is remembered per chat while the app runs. Opening from the feed goes to the artifact; **‹ All N** goes to the list. If the open artifact is no longer on the visible branch, the panel returns to the list. The header button always goes to the list. After a restart every chat starts with the list.
- Following: the panel moves to a new version only if the newest was shown and no edit is open; otherwise "v5 is ready" with **Show**. While an edit is open Task 6's line ("v5 appeared…") is the only one. A version picked while the next one is being written stays picked.
- **Show changes** compares with the previous version on the visible branch, in `WatchtowerCore/Services/Chat/ArtifactDiff.swift`: a line comparison (`CollectionDifference`) with changed words marked inside paired lines; for a table, columns are found by their header names and rows are matched by what each column holds (tables with no common column name go by position). It runs off the main actor and is cancelled when the version changes. Over 20,000 lines it marks whole lines only. Absent for `html` and `event`, for a first version and while editing.
- Live line: while an answer runs, this chat's browser step (a running Bash step, not one that waits for the owner, that is one plain `watchtower browser <verb>` call, told by the engine: the feed's step carries `browser`, the verb, read as the command gate reads the line; a running step carries no other word of the command; an ended one's summary has the start of the tool's result, as every tool's) is the line's current step, and the panel's model (read only: it makes no browser and opens no panel) shows a page with the agent at the wheel, the line says "<host> · <action>": the host of the panel's address, never the path, query or port, and the verb's words (open "opening a page", read and eval "reading the page", act and a verb this build does not know "working on the page", screenshot "taking a screenshot", login "handling the sign-in": it opens the sign-in and returns; not the last act's label, which is an element reference). `open` never names a site: the page that shows is the one being left. With the owner at the wheel, a sign-in, a blocked page or an offer, no page, a step that cannot be told for certain, or a helper's browser step (the helper is not the answer's own step), the line has no site. A browser step with no site shows its verb's words alone ("reading the page"): they are that step's own label. A step without a verb (an older engine included) shows its name, "Bash". A call approved on a card keeps "Waiting for your approval" until it ends, as every tool does. It follows the panel without waiting for a feed event, and adds no Stop.

| Case | Result | Test |
|---|---|---|
| Panel open, nothing selected | List | L-T1 `ChatInspectorPolicyTests` (changed on purpose) |
| New version while viewing an old one | Line with **Show**, nothing moves; while editing, Task 6's line | L-T2 `ArtifactPanelModelTests` |
| Branch switched with an artifact open | List, or that branch's version | L-T3 `ArtifactPanelModelTests` |
| Go and Swift on the same trees | Equal | L-T4 `TestCurrentChatArtifacts_Cases`, `ChatArtifactQueriesTests` |
| Diff of each kind, empty, equal, large | As above | L-T5 `ArtifactDiffTests` |
| Restart | Width and open state restored; the list is read again | L-T6 `ChatInspectorArtifactsTests` |
| The list cannot be read | The rows read before stay; a line says so with **Try Again**; never "No artifacts" | L-T8 `ChatArtifactListModelTests` |
| Two reads of the list at once, or the chat changed during one | The latest read wins | L-T8 `ChatArtifactListModelTests` |
| Panel closed, list, branch, chat or tab changed with an edit open | The edit is kept and comes back with the artifact | L-T9 `ChatInspectorArtifactsTests`, `ChatArtifactEditKeepTests` |
| Another chat chosen with the panel expanded | Its conversation is shown | L-T10 `ChatInspectorBrowserTests` |
| The agent's first page during an edit | The browser opens behind, with its tab | L-T11 `ChatInspectorBrowserTests` |
| A save fails behind an expanded panel | The line is above the panel | L-T12 `ChatInspectorArtifactsTests` |
| Browser closed or its app part fails; owner at the wheel, sign-in, blocked page, no page, a step not told for certain, a helper's step | The tab says what #3215 says; the live line drops the site and shows the step's own label: for a browser step its verb's words | L-T7 `ChatLiveLineTests`, `ChatBrowserLiveLineTests` |

## 10. Contracts and guards

| Contract or test | Effect |
|---|---|
| CHAT-02 | Extended: a helper's steps are stored when they start, and never become chat steps. New guards H-T2 and `TestChat02_HelperStepsPersistedOnStart`. Existing guards unchanged |
| CHAT-04 | Kept: the new argument carries no content |
| CHAT-05 | Kept. `ArtifactChat05ScanTests` reads the artifact views; the new list and diff views are added to its scan |
| Comment tests (not inventory guards) | `ArtifactCommentReanchorTests`, `ArtifactCommentsModelTests`, `ArtifactCommentQueriesTests`, `ChatOperationTests` and `ops_mac_test.go` check the removed writes. They change with the code: the same cases (moved, lost, comes back, resolved) are checked on what is shown |
| CHAT-06 | Kept: no new part kind; `parts.json` unchanged |
| LIVE-01 | Extended: helper steps mark the chat; settled edit rows hold no text. `TestLIVE01_ReaderList` fails for each new function that names the chat tables, so each joins a list with its reason. Its pattern gains `chat_turn_helper`, which makes it stricter. The new reads are display or the chat's own tool; none feeds a store |
| AGENT-05 | Kept, not extended. `--force` is still the only way out of `executing`; the scrub changes `args_json` only, never `status`. The entry gets one sentence about it, and the guard `TestAgent05_ScrubStrandedArtifactEditKeepsStatus` |
| AGENT-01, 03, 06, 07 | Kept. `artifact_edit` is local, one row per call. The approve's `--args-sha256` is checked before the row settles, so the trigger does not affect it. `get_chat_artifact` stays read-only |
| APPROVAL-01 (`inbox-folders.md`) | Kept, predicates unchanged. A pending edit waits like any approval. A refused one is settled, so it never waits: guard A-T17. The sweep changes no status |
| `ChatTablesWriteGuardTests` | New tables added; no Swift write |
| `TestAllTablesExist`, schema goldens, `TestDatabase+Schema`, revoke-purge coverage | Updated for the new tables, columns and trigger |
| `artifacts_contract_test.go`, `system_prompt_main.golden` | Change on purpose (§3); `actions_contract_main.txt` and its pin test do not change. The target, automation and tuning contracts must not change |
| Registry, `mcp/actions_test.go`, `ChatToolCatalogTests`, `approval_text_cases.json`, feature list (`internal/features/fastforward.go`) | One more tool |
| `internal/chatstore` store and `live01` tests, `internal/kb` artifact tests | Must pass unchanged |
| `LiveSlack01GuardTests`, `DatabaseManagerChatFloorTests` | Must pass unchanged; no Swift reader of chat text is added beyond the artifact list |
| `ChatInspectorPolicyTests` | Changes on purpose in L |

`docs/inventory/chat.md` and `agent-actions.md` get changelog entries: extensions only. If an existing inventory guard turns out to need a weaker assertion, work stops and the owner is asked.

**Documentation in the same pull request:** `docs/guide/features/ai-chat.md`, `ai-chat-artifacts.md`; `docs/features/chat-redesign.md`, `unified-chat.md`, `chat-workbench-parity.md`, `session-chat-feed.md` and their summaries.

## 11. Differences from the design and calls made here

Each is mine and can be rejected without changing the rest.

- An edit's result gives line ranges, not the changed text, so that a permanent action row holds no chat text.
- A settled `artifact_edit` action keeps only the key, base version and number of edits. The text of an applied edit is in the artifact's versions. The text of a rejected, failed or expired edit is gone for good; to see it again the owner asks the chat.
- An edit interrupted by a crash keeps its status and loses its text after 10 minutes, so that AGENT-05 does not change.
- Comments of another answer's versions are hidden until the owner returns to that answer, without a counter that says so. The place of a comment is worked out on read instead of stored.
- The existing end-of-answer write also respects comments and Keep. This makes a second version in one answer only if the owner commented on or kept the first while the answer was still running. Without it, the text under the owner's comment, or the text they kept, would change silently.
- A check that the old version already fails does not block an edit.
- A failed edit card has no Retry; the owner asks again in the chat.
- A waiting helper shows its approval in the chat's feed, not in the helper's.
- The phone's chat list has no Waiting section. The design plans no phone screens; the phone shows pending approvals in its Inbox and in the chat's row, as today.

## 12. Tasks

Each promise above is in one task with its tests. The plan splits them further if needed.

| Task | Content | Depends on | Tests |
|---|---|---|---|
| 1 | Migration A, current version functions, in-place rule, every reader moved to it in Go and Swift, comments by branch, sweep of rows left behind (§2) | none | A-T6, A-T7, A-T9 (sweep), A-T16 (trigger), A-T18…A-T21, P-T5's fixture |
| 2 | `internal/chatartifact` and the tool (§3) | 1 | A-T1, A-T2, A-T5, A-T8…A-T10, A-T12, A-T15, A-T17 |
| 3 | End of answer, `StepArgs`, late-approval wake, feed field (§3) | 2 | A-T4, A-T11, A-T13, A-T14, A-T16 (chat step) |
| 4 | Prompt, read tools' texts, replay lines (§3) | 2 | contract, golden and replay tests |
| 5 | Feed card, "Interrupted" state and editor warning (§2, §3) | 3 | A-T2, A-T3, A-T9 (card) (Swift) |
| 6 | Migration B and the store's helper writes (§6) | 3 (`StepArgs`) | H-T3, H-T4, H-T6…H-T9, H-T11, H-T14, A-T16 (helper step) |
| 7 | Process options, translator, limits (§5) | 6 | H-T1, H-T2, H-T10, H-T12 |
| 8 | Gate label, feed field, `chat_helper`, phone filter, replay after restart (§6) | 7 | H-T5, H-T13, H-T15 |
| 9 | Shared live views, Workchat unchanged (§7) | none | existing Workchat tests, screenshots |
| 10 | Live line, agents list and helper feed in the chat (§7) | 8, 9 | H-T16, H-T17 |
| 11 | List fields (§8) | 1, 6 | P-T5, P-T6 |
| 12 | Left panel (§8) | 11 | P-T1…P-T4, P-T7 |
| 13 | Artifact list, tabs, following (§9) | 5, #3215 | L-T1…L-T4, L-T6 |
| 14 | Show changes (§9) | 13 | L-T5 |
| 15 | Browser in the live line (§9) | 10, 13 | L-T7 |
| 16 | Guide, feature notes, inventory entries | each part's last task | docs tests, leak check |

Before the merge into the umbrella each target runs every CI job locally, as the repository's rules say.

**Check by hand before the pull request:** a long document edited in two places in a real chat, with the time compared to a full rewrite; two real helpers, one of which asks for approval; Workchat beside it.
