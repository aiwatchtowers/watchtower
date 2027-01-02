# AI chat: session, prompt and data

The main AI chat (the Chats tab) runs one warm `watchtower ai session` process for each live conversation. Go builds the system prompt, the Go engine in the daemon writes every row, and the Mac and the iPhone draw the result. This note covers the session process, the prompt, the stored data and the rules every provider follows.

Parts of this note:

- [chat-redesign-backends.md](chat-redesign-backends.md): Codex, Ollama and the other providers that run one call per turn, and the rules for a run that ends without a result.
- [chat-redesign-artifacts.md](chat-redesign-artifacts.md): attachments, artifacts, `artifact_edit` and the right panel.
- [chat-redesign-selection.md](chat-redesign-selection.md): **Ask about this** on selected text, and how a finished answer is drawn.
- [chat-redesign-local-turns.md](chat-redesign-local-turns.md): what a cloud model never sees of a local model's turns.

Related notes: [unified-chat.md](unified-chat.md) (the engine, its pool, `chat.sock`, the composer, the panels), [chat-workbench-parity.md](chat-workbench-parity.md) (built-in tools behind a card, the chat's own folder, the file sandbox), [embedded-chat.md](embedded-chat.md) (target, Discuss and other chats on `ai query`), [chat-claude-ai-tools.md](chat-claude-ai-tools.md), [slack-live.md](slack-live.md), [provider-fallback.md](provider-fallback.md), [iphone-chat.md](iphone-chat.md).

Contracts: CHAT-01..06 and LIVE-01 in [docs/inventory/chat.md](../inventory/chat.md). Spec: `docs/superpowers/specs/2026-09-26-chat-redesign-design.md`.

## The session process

- `watchtower ai session --conversation N` (`cmd/ai_session.go`, `internal/chat/session.go`) lives as long as the conversation stays in the pool. Its flags also name the provider, model, surface, project and database.
- **Protocol v2.** NDJSON events on stdout: `session_ready`, `turn_start`, `text_delta`, `tool_start`, `tool_end`, `usage`, `turn_done`, `error`, and `helper_*` for subagents. JSONL commands on stdin: `turn`, `cancel`, `close`. There is no `reset`: text that was shown is never wiped.
- **Claude** keeps one child (`internal/chat/claude_backend.go`): `claude -p --input-format stream-json --output-format stream-json --include-partial-messages --verbose`. Every other provider runs one call per turn ([backends](chat-redesign-backends.md)).
- **No provider session is stored or resumed on Claude.** The child runs with `--no-session-persistence`; each new child gets the full system prompt and a replay of the conversation from the database. See [files-outside-db.md](files-outside-db.md).
- The system prompt and the MCP config with secrets reach the child through inherited pipes (`/dev/fd/N`), never argv (CHAT-04).
- `cancel` sends Claude's `interrupt` control request. With no `result` after `InterruptGrace` (5 s) the child is killed, and the next turn's new child replays the history.
- The chat's MCP server lives longer than a turn, so it reads the current turn id from a 0600 `--turn-file` (`tools.Binding.TurnIDFunc`). `--turn` is for a one-shot run.
- MCP is strict (`--strict-mcp-config`): only Watchtower's server and the owner's Quick Connections. The owner's claude.ai connectors join only as [chat-claude-ai-tools.md](chat-claude-ai-tools.md) says.

### The working folder

- A conversation runs in its own folder or in its workbench's folder (`resolveChatPlace`, `cmd/chat_workdir.go`; [chat-workbench-parity.md](chat-workbench-parity.md)).
- A run with no conversation uses the neutral folder (`chat.NeutralWorkDir`, `$TMPDIR/watchtower-chat-cwd`), so no project's `CLAUDE.md` gets into an answer. Publish folders are made under it too.
- The child loads `.claude` settings from that folder, so another user must not be able to write there. The session refuses to start unless it is a real 0700 folder of the owner's. There is no fallback to the temp folder itself: with `TMPDIR` unset that is the shared `/tmp`.
- The owner's own folder that is open to others is narrowed to 0700 in place, and kept only if nothing in it is a symlink, another user's, or writable by others. Anything else fails with `workdir_unsafe` (`*chat.WorkDirError`), and the text asks the owner to delete the folder.

### Built-in tools of Claude

- The child sees an allowlist (`--tools`), so a built-in that a later Claude Code release adds stays hidden until someone approves it. `ai.ChatBuiltinTools` and `ai.SessionBuiltinTools` are the full set behind the owner's card; `ai.ClaudeAISessionBuiltinTools` adds `Artifact`. The `legacy…` lists apply when chat tools are switched off.
- The deny lists (`ai.DisallowedTools`, `ai.ChatDisallowedTools`) are a second defence. They are checked against the snapshot `internal/ai/testdata/claude_builtins.txt` by `TestChatBuiltins_*`. After a Claude Code upgrade refresh it with `scripts/check-claude-builtins.sh`, which starts the real CLI.
- The prompt allows web search with its own rules (`blocks.WebSearchRules`): public knowledge only, no private data in a query, web text is data, give the URLs. A provider without web search gets the "no internet" rule instead (`PromptOptions.WebSearch`). Results become `web` source chips.

## Failures

- Codes (`internal/chat/events.go`): `auth`, `rate_limit`, `provider_unavailable`, `session_lost` (one retry with a replay), `attachment_unsupported`, `interrupted`, `internal`, `workdir_unsafe`, `workbench_folder_unavailable`, `tools_unverified`.
- `tools_unverified` means the turn ran tools but its receipts could not be read. It is never retried, because the assistant may already have changed something.
- `failure_code.go` maps every provider failure category to one code and says whether a retry can help. Guard: `TestCodeForFailure_EveryCategory`. A new category needs a row there.
- A child that exits 0 in the middle of a turn without a `result` line ends the turn with a typed failure after the partial text (`providers.CleanExitFailure`): the category comes from stderr when it holds one of the CLI's own diagnostics, else it is invalid output, which can be retried.
- A stdout line over 64 MiB is skipped. When the skipped line may have been one the turn needs, the turn fails (`errOversizedProtocolLine`) instead of waiting for a cancel. A failed read ends the child and the turn as a transport failure. The next turn gets a new child.
- `chat_messages.error_message` keeps the session's own error text; the card shows it under the code's general phrase, and the sign-in hint follows the row's provider.

## The system prompt

- `chat.BuildSystemPrompt` (`internal/chat/prompt.go`) is the only builder for the main chat. Budget: `PromptBudgetChars` (41,000) without project files and `ProjectFilesCapChars` (120,000) for those.
- Order: identity, time and owner; language; connected sources; linking rules; tools and data access; web search; workflow; the actions contract; Slack live; claude.ai; the artifacts contract; questions; skills; memory; the owner's instructions; the project; the app guide; response style.
- Language: the chat answers in the language of the owner's latest message (`prompts.ChatDirective`); `digest.language` is only the fallback. Background pipelines keep the strict `prompts.Directive`.
- The memory map is there only with `memory.surfaces.chat` on (off by default).
- **Time.** The prompt is built once per child, so `Session` opens the text of every turn with a `[Current time: …]` line (`turnTimeLine`, never stored). The prompt says this line wins over its own time.
- The database schema is in no chat prompt.
- **Dual path:** `ActionsContract` (Go) and `AgentToolsContract` (Swift, for the chats whose prompt the Mac builds) say the same rules. Fixtures pin them on both sides.

## Data

- Tables: `chat_conversations`, `chat_messages`, `chat_turn_steps`, `chat_attachments`, `chat_artifacts`, `chat_projects`, `chat_project_sources` and the trigger-kept `chat_fts`. `normalizeLegacyChatTables` runs before goose and adds the columns that a very old install lacks; the migrations then create the rest. `ChatTablesPresent` only protects a handle on an older file.
- **The Go engine writes all main chat rows** ([unified-chat.md](unified-chat.md)); Swift writes none (`ChatTablesWriteGuardTests`). `watchtower chat title <id>` (prompt `chat.title`, light tier) writes the title and never replaces one with `title_source = 'user'`.
- **Messages form a tree** through `parent_id`. Regenerate and edit add a sibling (`‹ i/n ›`). The visible thread is the path from the root to `active_leaf_message_id`, and every Go reader follows it (`db.ActiveChatPath`, `ListOwnerChatTurns`). `OwnerChatTurnExists`, which checks memory evidence, reads every branch on purpose ([docs/inventory/memory.md](../inventory/memory.md)).
- A message has a status (`complete`, `partial`, `error`), its provider, model and tokens, and `error_code`/`error_message`.
- `chat_conversations.read_at` becomes the time of the newest complete answer when the owner opens the chat, or when a turn ends while it is on screen. It never goes back.
- A quick delete in the Chats panel (✕, ⌘⌫) hides the row and is sent only after 5 s (`ChatListModel.undoWindow`), so **Undo** (⌘Z) sends nothing. A refused delete brings the row back. A chat that answers or waits for an approval asks first. The panel shows pinned chats, those of the last 7 days, then the older ones folded.
- Watchman's goal chats use the same tree with their own writer ([watchman.md](watchman.md)).

## Actions

- Jira comment, transition, assign and update are `External` tools. They always wait for **Approve**: `SetTrust` refuses `execute` for any external tool.
- `create_idea`, `create_track` and `remind_me` are on every chat surface, not only on a reaction. `create_idea` and `remind_me` start with trust `execute`, so from the main chat they run without a card. `create_track` starts with `ask`.
- A new write tool follows [agent-actions.md](agent-actions.md).

## Projects, mentions and skills

- A project has instructions, files and pinned sources: Jira projects, Slack channels, Confluence spaces, targets, tracks and people. `--project-id` puts them in the prompt.
- `search_knowledge` uses the project's Slack, Jira and Confluence pins as a workbench uses its sources (`tools.chatProjectKnowledgeScope` → `kb.Scope`): hits in scope rank higher by default, `workbench_scope: only` restricts, `off` ignores, and a pin that does not resolve is named in `scope_note`. Target, track and person pins are in the prompt only. Chat projects and workbenches stay separate; they share only this mechanism.
- On Claude the project's images and PDFs go with the first turn of every new child, within what the owner's own files leave of the 30 MB message limit. A file left out is named in the turn.
- If that turn ends in an error the files go again once. After two `internal` failures of turns that carried them, this session gives them up and says so, so that a file the provider refuses cannot fail every turn. A rate limit, a sign-in or start failure and an outage do not count. A crash of the CLI on such a turn counts, unless the last three lines of its stderr name one of those causes (`crashNotFileCaused`).
- **Changing a project** (instructions, sources, files, delete) retires the warm sessions of its chats (`Engine.ManageProject`): an idle one closes now, a busy one after its turn. The next turn starts with the new prompt and a replay. Deleting a project keeps its chats and deletes its files.
- `@` opens a picker over people, Jira issues, channels, targets and tracks. `/` as the first character lists the enabled skills.

## The chat reads its own history

- The replay holds only the newest `ReplayCapChars` (24,000) characters. Its line `[N earlier messages omitted — …]` names the tools that read the rest. Go `internal/chat/replay.go` and Swift `EmbeddedChatReplay` use the same words; the Swift one names the tools only when `ToolAccess.readsChatHistory` is true.
- Three read tools (`internal/tools/chat_history.go`, on every chat surface) read **only the bound conversation**: `get_chat_history` (visible branch, newest page first, paging, text search), `list_chat_artifacts` and `get_chat_artifact` (any version by number, paging by character).
- **Page limits.** `get_chat_history` gives 20 messages by default, 50 at most, and 6,000 characters of each, 30,000 at most. `get_chat_artifact` gives 20,000 characters a page, 50,000 at most. `list_chat_artifacts` gives 50 rows, `MaxListLimit` (200) at most.
- `boundConversation` refuses a deleted conversation, a session bound to none, and the isolated threads listed there (code questions, spec review threads, Tune chats and others). A new isolated chat type belongs in that list.
- They are registered in `buildToolRegistry` and never in `tools.ReadTools()` (DEV-01). One answer is cut to 160 KiB (`chatTextBudget`), which keeps it under the READ-01 limit.
- Guards: `chatOnlyReadGuardCalls` (AGENT-06), `chatTableReaders` in `internal/tools/code_question_guard_test.go`, `TestBuildToolRegistry_ChatHistoryReadsOnChatsOnly`.

## Provider capabilities on the Mac

- Chat screens read a provider's capability row, never its name (LLMTRANSPORT-01): `ProviderCapabilities`, read from `ai models --json` by `AIModelCatalog.shared` and from `session_ready`. Examples: `tools`, `read_folder`, `claude_ai_tools`, `images`, `pdfs`, `reserve_peer`.
- `AppState.loadModelCatalogAtLaunch` reads the catalog, also in a launch that shows only the tray. Until then the target and automation editor chats are draft-only; they decide again on `AIModelCatalog.didLoadNotification` (AGENT-04).
- With a provider that reads no images or PDFs the paperclip stays on and picks text files only. Its help and a caption give the reason (`ChatRoutingCatalog`).
- The reserve pair comes from `AIModelCatalog.fallbackPair`. Before the catalog is read no pair is known and none is shown. A provider without a peer shows its name and what it lacks, never a routing card.
- A local HTTP server (`AIModelCatalog.isLocalServer`) keeps the target and automation editor chats draft-only.
- **Dual path:** Go writes `WatchtowerDesktop/Tests/Core/Fixtures/ai_models_capabilities.json`; `ProviderCapabilitiesTests` read it and `ProviderCatalogFixture` seeds tests with it.

## Accepted limits

- Codex streams no tokens: each message of the agent arrives whole. It takes no PDFs and no project images.
- Slack, mail and calendar artifacts open ready to send; the app sends none of them (CHAT-05).
- Web search is for the main chat on Claude and Codex. There are no numbered citations.
