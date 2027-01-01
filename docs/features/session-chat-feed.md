# Session chat feed

The feed is the conversation of a workbench session without its tool calls. A Go reader builds it on demand from the agent's own transcript. No AI call is made, no transcript text is stored, and nothing is written to the transcript. The same feed is drawn as **Workchat** on the Mac and as the chat on the iPhone.

Spec: [session chat feed](../superpowers/specs/2026-10-16-session-chat-feed-design.md). Contracts: FEED-01..07 in [session-feed.md](../inventory/session-feed.md).

This file covers the reader. The parts:

- [session-chat-feed-workchat.md](session-chat-feed-workchat.md): the Mac pane, composer, held lines, permission card, pastes, text highlighting.
- [session-chat-feed-terminal-dialogs.md](session-chat-feed-terminal-dialogs.md): dialogs that only the terminal can answer.
- [session-chat-feed-live.md](session-chat-feed-live.md): the live line, running agents and the steps of a turn.
- [session-chat-feed-phone.md](session-chat-feed-phone.md): the chat on the iPhone, its payload and its kept copy.
- [session-chat-feed-speed.md](session-chat-feed-speed.md): the hub's feed cache, read order, tail first, the phone's answer chase, timing lines.
- [session-chat-feed-pulled.md](session-chat-feed-pulled.md): OpenCode and Antigravity, whose modules read their own chats.

## Where the code is

| Piece | Where |
|---|---|
| Record rules | `internal/sessionfeed/parse.go`, `teammate.go`, `peer.go` |
| Build, locate, cursor, tail | `internal/sessionfeed/feed.go`, `read.go`, `session.go` |
| The owner's lines, for Watchman | `internal/sessionfeed/read_main.go`, `unread.go`, `owner_quote.go` |
| Subagents, late data, live | `internal/sessionfeed/subagent.go`, `late.go`, `live.go`, `activity.go` |
| Rollout agents | each harness module: `internal/harness/codex/feed_rollout.go`, `internal/harness/copilot/feed_events.go` |
| Ledger of agent session ids | `internal/db/terminal_session_agent_sessions.go`, migration 00127 |
| CLI | `cmd/workbench_session_feed.go` |
| Desktop model, store, poller | `WatchtowerDesktop/Sources/WatchtowerCore`: `Models/SessionFeed.swift`, `Services/SessionFeedStore.swift`, `Services/SessionFeedPoller.swift` |

The Go reader is the only parser. The Desktop runs the CLI with `--json` and decodes it; the hub calls the same Go code in its own process. Do not add a Swift twin of the filter rules.

## CLI

`watchtower workbench session-feed --session N [--after C] [--tail N [--before ID]] [--subagent TOOL_USE_ID] [--json]`

`--after` excludes `--tail` and `--subagent`, `--tail` excludes `--subagent`, and `--before` needs `--tail`.

## Entry kinds

`owner`, `agent`, `ask_answer`, `watchtower`, `brief`, `subagent`, `separator`, `event`, `peer`. They are the same for every agent. Each entry has a stable `id`, a time `at`, `text`, and `conversation` (the agent session id).

- `watchtower` has `via`: `review`, `handoff`, `delivery`, `watchman` or `orchestrator` (a message queued from a project's Watchman chat).
- `event` has `event_type` (`task` or `teammate`) and a `title`.
- A zero time (`0001-01-01T00:00:00Z`) means "no time". Separators, report entries and markers known only from a sidecar can have it. The Desktop shows no timestamp for it.

## Record rules (Claude Code)

**Owner lines.**

- A `user` record with a string or `text` content is an `owner` entry.
- Dropped: `isMeta` records without a peer origin, `isCompactSummary`, any record that holds a `tool_result`, `<local-command…>` wrappers, `[Request interrupted…` lines, sidechain records outside a subagent file, and hook feedback.
- `<system-reminder>` blocks are removed. Images become `[image]` unless the text has an `[Image #N]` marker. A slash command becomes `/name args`.
- `<pasted_content id="X">…</pasted_content id="X">` is replaced by the pasted text, so a Workchat line finds its echo. The record is classified **before** this step, so a pasted notice stays an owner line. An opening tag with no matching close keeps the text as it is.
- A line taken in the middle of a turn is an `attachment` of type `queued_command` (`commandMode` `prompt`, origin absent or `human`, not `isMeta`). It becomes an `owner` or `ask_answer` entry. With a peer origin it is a `peer` entry; other origins are ignored.

**Other speakers.**

- `Ask #N answered …` is `ask_answer`. The CLI joins it to `owner_asks` only for an ask of the session's own workbench (FEED-04). An ask that cannot be read keeps the typed line.
- `watchtower` lines are recognised by their exact start: `Review round #`, `Spec review of ask #`, `Owner's thread on spec review ask #`, `From a Watchtower code question:`, `Watchman: `, `[Message from the project's Watchman chat]`, and the agent-message deliverer's notes (`[Message to #N not delivered…`, `[Message to #N was typed into the session but not submitted…`, `[Message to a deleted session…`).
- The start brief is a SessionStart hook `attachment` whose `stdout` starts with `Watchtower workbench #`. It is one collapsed `brief` entry. Other SessionStart outputs are dropped.
- `assistant` records give only their `text` blocks, one entry per message id; the last streamed version wins. `tool_use` and `thinking` never reach the feed (FEED-02).
- An `Agent` tool call is one `subagent` marker with type, description and status.

**An answer that says nothing is no entry, for every harness** (#4271, `internal/sessionfeed/silent.go`).

- That is a blank answer, or a text the harness's module names as its stand-in for an empty reply (`harness.SilentReplier`). Claude Code's is `No response requested.`, written by the CLI or by the model when a background task woke the agent and it had nothing to say.
- Only a whole answer counts; one that contains the phrase stays.
- The rule sits where every read ends: `readConversation`, and `FindSubagentContext` for a subagent's feed. The hub's `FeedCache` parses by itself. It keeps such entries, because one may still grow into a text, and takes them out of every read with `DropSilent`. So the Mac, the phone, the watchman and an owner-quote check see the same dialog. The cursor still passes the record.

**Reading for the owner's words** (`ReadMainFrom`, `OwnerWords`, [watchman-owner-lines.md](watchman-owner-lines.md)). Watchman must not miss a line, so this read passes no record over in silence that may be the owner's: one that is too long, broken or of an unknown form becomes an owner entry with what can be read of it, and so does a line typed in a turn that the agent has not taken yet. `DoubtMark` stands before words whose author is not sure. `ErrShort` means the file is not the one the cursor was made in, and it is read from the start. The feed the owner sees keeps the rules above.

**Bad input.** Unknown record types are counted in `unknown_records`, never shown. This count is noisy on real data: it is a sign of drift, not an error. An overlong line (over 8 MiB) or invalid JSON is skipped and counted in `skipped`. A last line without `\n` waits for the next read. Both counters cover only what that call read.

## Peer entries

A `peer` entry is another agent of the workbench speaking. Its `PeerRef` has `direction` (in/out), `kind` (message/finished/started), `session_id`, `title`, `folder` and `worktree`. Go matches it, never the Desktop.

- **In.** An owner-side line that starts with `[Message from #N “t” · f — another agent of this workbench, not the owner]` or `[Sub-session #N “t” finished · f] `. The `(Reply with send_to_session(…))` footer is dropped. A copy quoted with `> ` (what `sessionmsg` writes for a forged prefix) stays an owner line.
- **Out.** The sender's own `send_to_session` and `start_session` calls, under any MCP server prefix, with the tool use id. A `start_session` entry takes its session id, folder and worktree from the result.
- **A refused call** (`is_error`, or an answer that is not JSON) sets `PeerRef.error`. The card reads `not started: <reason>` or `not sent: <reason>`. A refusal read in a later pass than its call cannot be told from another tool error, so that card stays `starting`.
- **Native delivery.** A record whose `origin` is a peer one (`internal/peerorigin`) is read whatever its `isMeta`. It becomes a `peer` entry, titled `another session` when no marker names the sender, or an `event`. A native ask answer or a Watchtower line keeps its own kind, and the hand-back of the session's own subagent gives no entry. It is **never** an `owner` entry, and `owner_quote` refuses a quote found only in one. An idle session gets such a line as a record and a busy one as a `queued_command`; a line in both forms is one entry.
- Codex gives incoming lines, and outgoing ones from the function calls of the two tools. The phone does not draw peers.

The Mac draws them as cards (`PeerBubblePresentation`). The card `⏸ Message to “t” is waiting` comes from the sender's queued `session_messages` and its reason from the receiver's state. The line about a stopped daemon wins over every other reason.

## Task and teammate notices

A `user` record that starts with `<task-notification>` or `<teammate-message …>` is an `event`, not an owner line.

**Task notices.** The title is `<summary>`, the text one `tag: value` line per child. A `task` object carries `task_id`, `tool_use_id`, `status`, `summary`, `result`, `output_file`, `tokens`, `tool_uses`, `duration_ms`, `kind` and, for a command, `exit_code`.

- `kind` is `command` for a summary that starts with `Background command`, else `agent`.
- The delivery boilerplate is not a result: `result` is then empty and is filled from the first paragraph (600 runes) of the subagent's own `SubagentHandback`. This is best effort. A `--tail` read fills only the page it returns.
- A notice with unclosed tags has no `task` and keeps its raw text. One with no known child has no `task` either.
- Owner text before a wrapper keeps the record an owner line.

**Several notices in one record.** When all text blocks are notices, each block is one event: the first has the record's uuid, the others `<uuid>#<block index>`. Notices beside other text or an image give one event. When a reminder or a notice crosses a block boundary, the blocks are joined first and the record is one entry.

**Teammate messages.** The title is the `summary` attribute, the text the body. Siblings in one block are one event each (`<uuid>#<block index>.<n>` after the first).

- Claude Code's envelope (`Another Claude session sent a message:`, whole teammate messages, the caution paragraph) is unwrapped only when it is whole and exactly as written. Anything else beside it leaves the record as an owner line, so nothing is dropped or given to the wrong speaker.
- Known team events in JSON (`idle_notification`, `teammate_terminated`, `shutdown_request`, `shutdown_approved`, `shutdown_rejected`) get a readable title. Any other body shows as written.
- With no title, the first text line is used (200 runes), else `Notice`.

## Cursor and upsert

The cursor is `<agent session id>:<byte offset after the last complete line>`.

- `--after C` parses the cursor's conversation from its offset, later conversations from 0, and earlier ones not at all. An entry whose message grew is sent again with the same `id`. So a caller **upserts by id**.
- `--tail N` parses what a full read parses and cuts only the printed `entries` (`sessionfeed.TailPage`). The cursor and `subagents` stay those of a full read. `before` names the page's first entry, and is absent at entry 0.
- Old Codex entries have no id of their own; theirs is `L<line offset>`, which can repeat across a tab's conversations. A `--before` on a repeated id fails as ambiguous instead of skipping entries.
- Paging in the Desktop ends by matching the Go error texts "is ambiguous" and "no such entry" (`SessionFeedStore.refusesBefore`). Both sides pin them: `TestTailPage_AmbiguousBeforeIsAnError`, `TestTailPage_UnknownBeforeIsAnError`, `testEarlierPageWithAPermanentlyBadBeforeStopsPaging`.
- Extra keys of a main read: `activity`, `live`, `live_ok`, `live_error` ([live](session-chat-feed-live.md)), `replaced` ([pulled](session-chat-feed-pulled.md)) and `transcript_dirs`.
- `transcript_dirs` maps a Claude conversation id to the directory its transcript was read from. Codex conversations are not in it, and a `--subagent` read has none. The Desktop merges it over reads; the **Open output** link depends on it.

## Subagents

`subagents` lists every subagent marker of the tab. For Claude it comes from the sidecar `subagents/*.meta.json` files, not from the transcript.

- `started_at` is the time of the `Agent` call. For a marker built from `meta.json` alone it is the file's mtime. That may be the finish time, so such an agent can sort above one that started later.
- A marker whose `meta.json` is not written yet is missing from `subagents` until it appears. It is in `entries` already.
- `--subagent T` prints the feed of the subagent that tool call `T` started, always from the start: the task, its text replies, then the report. The lookup searches `subagents` too, so a marker known only from its sidecar opens.
- The report of a foreground subagent is the parent's `tool_result`. A background one reports through `SubagentHandback` (`input.message`); without that call it has no report, because the parent's result is only a launch notice.
- Nested subagents open the same way, at most eight levels deep.

## The ledger of agent sessions

`terminal_sessions.agent_session_id` holds only the latest id, because `/clear` and resume replace it. `terminal_session_agent_sessions` keeps every id the tab had, so the feed joins the tab's transcripts in time order with a `separator` at each new conversation. It holds ids and times, no text (FEED-01). Rows go with the tab.

The rows are written by **SQL triggers on `terminal_sessions`** (`terminal_session_agent_sessions_ai` and `_au`), not by Go. The tab is created in Swift, and a trigger is the one place that sees every writer.

- A migration that recreates `terminal_sessions` must recreate both triggers. Otherwise the ledger stops filling without an error.
- `internal/db/schema.sql` has the table but not the triggers, only a comment.

**Parsing.** A main transcript is read in batches of 512 lines or 4 MiB. The lines of a batch are decoded in parallel and handled in file order.

**Finding transcripts.** `LocateAll` takes the workbench's candidate directories (`agentfiles.CandidateDirs`, worktrees included) under `<claude dir>/projects` once per call and stats `<dir>/<id>.jsonl` for each id. It does not list directories: a repository's prefix matches every worktree, thousands of files. When several directories hold an id, the first path in sorted order wins. A symlink, or an id that is not a plain file name, is refused. A missing transcript is skipped.

## Other agents

- **Codex.** The reader takes the stored `transcript_path`, else `$CODEX_HOME/sessions/*/*/*/rollout-*-<id>.jsonl`. It knows both dialects: `item_completed` items and the older `user_message`/`agent_message`. User text is classified like Claude's.
- A Codex rollout may be compressed with zstd under the same `.jsonl` name. `internal/rollout.Open` unpacks it in memory, at most 256 MiB of text, and cursor offsets count unpacked bytes. One that does not decode gives no entries and counts `<zstd>` or `<zstd-too-large>` in `unknown_records`.
- Codex subagents join `subagents` from the live window, the last 4 MiB of the rollout. An agent started before it is not listed.
- Codex writes no record for a queued line, so a line typed during a turn is an ordinary owner entry.
- **Copilot.** Its `events.jsonl` gives owner prompts and agent text (FEED-07, [copilot-harness.md](copilot-harness.md)).
- **OpenCode and Antigravity** read their own files: [session-chat-feed-pulled.md](session-chat-feed-pulled.md).

## Limits

- No search, export or sharing.
- The CLI read in flight is not cancelled when the pane goes away; its result is dropped.
- The transcript formats are not documented by their makers. Drift shows as skipped and unknown counts, never as a failure.

## Tests

`internal/sessionfeed/*_test.go`; the FEED guard names are in the [inventory](../inventory/session-feed.md). Peer records: `TestOwnerQuoteRefusesAPeerRecord`, `TestFeedStillDropsMetaWithoutPeerOrigin`, `TestFeedNativeLineInBothFormsIsOneEntry`, `TestFeedShowsNativeLines`.
