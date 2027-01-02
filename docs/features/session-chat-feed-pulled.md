# OpenCode and Antigravity: modules that read their own chats

Some agents write no transcript that the common reader can parse. Their harness module implements `sessionfeed.PulledFeed` (`ReadConversation`, `ReadSubagent`, `LiveLines`) and reads the chat itself. `Build`, `FindSubagent`, `LiveOf`, the owner-quote check and the Tune transcript find it through the harness registry. Part of [session-chat-feed.md](session-chat-feed.md).

## Replaced conversations

An answer to `--after` that holds a whole conversation again names it in `replaced` (`sessionfeed.Feed.Replaced`; absent otherwise, and only a `PulledFeed` sets it). Everything the caller holds of that conversation must be replaced.

| Reader | Reads | With a replacement |
|---|---|---|
| Desktop `SessionFeedStore` | `--after` | Puts the conversation in place of the one it holds, in order and behind the page boundary |
| A Desktop that does not know the field | `--after` | Upserts by id: new entries go to the end, a removed one stays until the chat is opened again |
| Hub `session_chat` | whole, in process | Its payload is the whole tail, never merged |
| iPhone | the hub's record | Replaces the record |
| The owner's lines for Watchman (`internal/ownerlines`) | on from its saved cursor | Reads the conversation from its start; the saved lines stay, each once |
| Other Go readers (Watchman's turns, coach, spec review, Tune, `record_decision`, goal draft) | whole | Nothing to merge |

The Desktop joins the subagent list by id and does not replace it, so a subagent that a replacement brings stands at its end.

## OpenCode

Code: `internal/harness/opencode/feed*.go`. The whole harness: [opencode-harness.md](opencode-harness.md).

**Source.** The session plugin appends OpenCode's events to `<workspace>/sessions/<row>/opencode/events.jsonl`. The plugin is the log's only writer; the reader opens it read-only and refuses a link. OpenCode's own database is never opened. When the log may not have everything, the reader runs `opencode session export <id> --standalone` and merges the two. That is:

- a gap in `durable.seq`, or a log that starts in the middle of a conversation;
- no log for the chat, a cursor whose log is gone or is another one;
- a log that an earlier export showed to be behind, or an export with a message neither source could give;
- the plugin's `{"truncated":true}` marker (64 MiB). After it the chat is followed through the export only.

### When an export runs

- **Check of a log that looks whole.** Nothing in the log says that the plugin stopped. So the first read shows the log at once, and the first read that goes on from it runs one export. A chat nobody read for a minute (`reopened`) counts as opened again and is checked again. In a pane that stays on screen, a plugin that dies after the check is not noticed.
- **A single read gets the log only:** the CLI without `--after`, the owner-quote check, spec review, the goal draft, Watchman, the coach, and the hub's one read of a session that is not running. There a log that ended early and has no gap reads as whole.
- **The owner's lines** (`Conversation.LogEnough`): a log that looks whole is never checked, also not on from a cursor, so a slow or broken CLI cannot fail the read. A hole runs the export at every read, with no minute's wait. While no export of that read fills it, the answer is partial, which is a failed read. The guard's hook (`ownerlines.NoPrograms`) starts no agent's CLI, so no export; `git worktree list` still runs. A read that comes together with one for the chat on screen shares it, and waits for its export too, also when the log looks whole.
- **A log that is behind** (`behind` in the cursor) is exported once a minute until the log has the export's last entry. A filled hole in the middle starts no more exports. The caller gets a replacement only when what the export adds has changed (`digest`).
- **An answer still being written.** The plugin logs a text when it is complete, so an export can be ahead in the last answer. Its last text and running subagents are then left to the log. The check stays pending until a source has the end of **that** answer (`session.step.ended`, `session.step.failed`, the end of its turn, a completion time, an `idle` record). Meanwhile an export runs only when the log was silent for 5 minutes (`midwayEvery`). Any new line starts the 5 minutes again.

### Limits of an export

- 15 s and 128 MiB of output; its own process group is killed at the end. The 15 s cover the search for the CLI and the login shell too. A failed login shell is asked again after 10 minutes.
- The next export of a chat waits a minute from the end of the last one, whatever came of it: for reads that go on from one cursor in any process, and for all reads in one process. A new process without a cursor does not wait, and neither does a read of the owner's lines at a hole.
- So a chat that is behind, full or has an unreadable message costs an export a minute while it is on screen. A caller that follows every 60 s or slower runs one on each read, also in a healthy chat.
- An export still running when its last caller leaves is thrown away. A failed one, or one that does not decode, keeps the entries there are.
- Each whole answer of a chat with a known hole carries "Couldn't read OpenCode's transcript". A caller that reads on is told once, and told again when it ends.
- It runs with the login shell's environment and the session's `OPENCODE_CONFIG_DIR`, without any `WATCHTOWER_*` name. Otherwise the plugin would load as a second writer.

### Merge

The export never deletes what the log gave. Entries are known by id alone (`inboxID`, `assistantMessageID:ordinal`, `opencode:<child session id>`); the same words are never taken for the same prompt.

- An entry in both shows the export's copy, or the log's when its line came after the export.
- The export's entries keep the export's order. A prompt is logged when it is sent and exported where it was delivered, so the orders can differ.
- An entry only the log has stands after every entry the log has before it, and after what only the export has from before its time.
- A line logged after the export moves no entry that has its place already.
- An entry of both that the log has only after one with a later time was logged late; the later one stands below it.
- The texts of one answer keep their ordinal, whatever their times.
- A message of the export that cannot be read shows the log's copy. With none it is counted in `skipped`, the chat is `partial` and carries "This OpenCode writes a chat format Watchtower does not know". An export with half of its messages unreadable, or more, replaces nothing.

Guards: `TestOpenCodeFeedMergeProperties` (random chats with holes, late and double lines) and `TestOpenCodeFeedReadsARandomChat` (the same through the reader).

**Cursor.** `<conversation>:<offset>@<seq+1>.<back>.<export time>.<flags>.<digest>.<time given out>.<answer being written>.<time the log last went on in it>`. The answer is a 32-bit hash of its message id, 0 for none. Any other form is answered once with the whole chat. The line with the highest seq must still be where the cursor says. A half-written last line waits; a line that is not JSON is `skipped`; an unknown event type is counted.

**Subagents.** A child session is in no log, so opening its marker runs an export of it. One runs at a time per session, 10 s after the last ended and a minute after a failure; only a child whose `parentID` is this chat is shown. Processes share the wait through `<workspace>/sessions/<row>/feed-export.stamp`, changed under `feed-export.lock`. The lock is never held during an export. One export that hangs holds the session's other subagents for a minute.

**In memory.** The reader keeps what it read between two polls, never in a database or file. Callers that come while one read runs share the next one. It is dropped:

- a minute after the chat's last read (`idleDrop`);
- when the hub's watch of it ends (`sessionfeed.Dropper`), or the last phone is unlinked, or the hub stops;
- over 64 MiB in the process (`maxHeld`), the one unread longest first. A single chat above the cap is never kept, and while its log is not enough each whole read of it costs an export.

A read after a drop is as complete. Only the paths and session ids of logs known to miss something stay for the life of the process (at most 4096), so the next open exports at once.

**Owner or not.** A prompt with neither `files` nor `agents` came through OpenCode's API (the plugin's own prompt), not the keyboard. It is a `watchtower` line, never the owner's.

**Limits.**

- No entry for a failed turn, no outgoing bubble for messages to other sessions, no title from the first prompt. A subagent's own subagents cannot be opened. The test-output evidence counts an OpenCode chat as unread.
- In a row with several conversations, an earlier one is not checked again once the cursor has moved on.
- A chat whose log is full or behind shows new entries up to a minute late.
- A message that the log has only in part and the export cannot read counts as covered.
- A background subagent of a killed OpenCode stays "running" until its result arrives.
- A message taken back in OpenCode stays if the log gave it.
- If OpenCode gives a queued prompt another id in the export, it shows twice. The recorded captures do not decide this.
- An answer neither source ever ends costs an export every 5 minutes while on screen, and its last text is not shown. One that was cut off and is only in the export counts as behind until the log goes on.
- A prompt sent during an answer can move once, from where it was sent to where it was delivered.
- An entry only an earlier export gave stays on a caller's screen until it reads the chat whole again.
- The live card of a chat with a full log is unknown.

## Antigravity

Code: `internal/harness/agy/feed*.go`. The whole harness: [agy-harness.md](agy-harness.md). The reader only reads the file agy writes, `<agy home>/brain/<conversation>/.system_generated/logs/transcript_full.jsonl`: one JSON line per step that ended.

- **Shown:** the owner's text without agy's tags (`<USER_REQUEST>`, metadata), the model's text, one marker per subagent and a line when a subagent answers. An unknown wrapper shows the whole text. Not shown: thinking, tools, agy's system messages, `CHECKPOINT` steps.
- **Cursor:** the offset, with a mark made of a hash of the last 4 KB before it and the notices already given. An offset past the end, or another hash, means another file: it is read from the start and named in `replaced`. A change further back in a file that did not get shorter is not noticed. An entry's id is its line's offset.
- **Look-back:** the call or subagent a line refers to is searched in the last 4 MB before the cursor. If that read fails, the cursor stays. A subagent started earlier is recognised by its own transcript, whose first message must come from this conversation; its marker has no description. After a restart of agy such a marker keeps its status.

**Failures.**

- No file before the first read is an empty chat. A file that was read and is now gone, empty or unreadable keeps the entries and cursor and adds one "Couldn't read Antigravity's transcript". A later entry says that it is readable again.
- An unknown step adds "This Antigravity writes a chat format Watchtower does not know" once per chat, and reading goes on. A line that is no JSON, or of a type agy does not have, is only counted when agy's steps go on after it in the same read.
- A line over 8 MB adds "A part of this chat is too long to show here".

**Subagents.** Only an answer with an `invoke_subagent` call makes a marker. A result that names a new subagent goes to the next such call that has none, so a missing or late result of another call loses nothing. The price: after a failed `invoke_subagent` call, the same text printed by another tool shows as a subagent. When it is unclear which call it was, the marker has no description; the analytics import has the same rule (`calls.missed`). The child's path is built from its conversation id, never taken from the text. A link below `brain/` is refused.

A subagent's transcript that exists but cannot be read adds one "Couldn't read Antigravity's transcript" entry of its own. No later read takes it back, because nothing says which subagent it was.

**Live line.** A call has no line until it ends, so the running call is the first one without a result. Calls run side by side show one after the other. When the owner declines one, the turn is over, and the others' results do not start it again (the same in `lastTurn`). `/compact` has no answer: its `CHECKPOINT` ends the turn.

**Limits.** The form of an image in the owner's message has not been captured; it shows the format line. A subagent's own subagents cannot be opened.
