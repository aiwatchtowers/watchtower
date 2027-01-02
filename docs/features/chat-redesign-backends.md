# AI chat: providers that run one call per turn

Claude keeps a warm child for the whole conversation ([chat-redesign.md](chat-redesign.md)). Codex, Ollama and the other providers run one call per turn behind the same protocol (`internal/chat/turn_backend.go`, `NewTurnBackend`). This note covers that backend, the Codex run flags, the Ollama loop, and the rules for a run that ends without a result. Adding a provider: [adding-a-harness.md](adding-a-harness.md).

## Replay and files

- Each call gets a replay of the visible branch (`ReplayFromDB`). A client that keeps a provider session between turns (`sessionQuerier`, OpenCode) gets the replay only when that session is new.
- The replay reads again the text files sent with earlier messages and puts them before the transcript: newest first, 256 KiB in total (`replayFileCapBytes`), each file once, and not when the current turn attaches it again. A file left out is named with the reason. The Claude backend's replay does the same.
- An image goes only with its own message. A later replay names it, as it names a PDF.
- Images go only to a client that takes them (`SetImages`; `AttachmentCaps`). Codex gets `--image=<path>` for a checked copy in a 0600 `wt-chat-image-*` temp file, never the owner's path or the content on argv (CHAT-04). The copy goes after the turn; `fsutil.StaleTempPatterns` sweeps what a killed turn left. A `TMPDIR` with a comma is refused, because Codex splits `--image` on commas.
- A file the provider cannot read is refused before the call (`attachment_unsupported`). The same rule comes from the capability row (`chat.AttachmentCapsOf`); `TestSessionAttachmentCapability_MatchesTheCodexClient` and `TestSessionAttachmentCapability_CodexTakesImagesNotPDFs` tie the two.

## Codex

Code: `internal/harness/codex` (`client.go`, `stream.go`, `generator.go`).

- The system prompt is a 0600 `model_instructions_file`; the replay and the owner's text go on stdin (`codex exec -`). Neither goes on argv.
- **Steps.** With `EmitToolEvents` each MCP call and shell command becomes one `tool_start`/`tool_end` pair. Watchtower's server reads as `mcp__watchtower__…` even when it is mounted as `watchtower-app`, which happens when the owner's Codex config already has a `watchtower`.
- A tool error, a declined command or a non-zero exit is a red step with a reason. A step still open when the stream ends is closed as red. An item without an id gets `anon-<n>`, so its start and end still pair.
- Messages of the agent are divided by a blank line, as on Claude. A stopped or failed turn still sends the usage reported so far.

### Web search

- Only the main chat session searches (`Client.SetWebSearch`, `-c web_search="cached"`). Every other Codex run that Watchtower starts passes `web_search="disabled"` and never leaves it to the owner's config.
- **Never use `"live"`.** With it Codex opens any URL the model names, query string included. That is a way to send private data out for a prompt hidden in synced content. `cached` answers only from OpenAI's index.
- A search is a `WebSearch` step with the query as its arguments and the pages as `web` source chips.
- Limits: a page newer than the index is not found. An old Codex, or one on another `model_provider`, has no search tool although the prompt offers one.

### What Watchtower turns off in its own runs

- All of them (batch calls, the chat, `ai query`, the spec reviewer, an automation's `agent()`) turn off the same `disabledFeatures`: hooks, skills, subagents, plugins, memories, the shell and the other extras that are on by default. This is the counterpart of Claude's `--setting-sources`.
- They also pass `skills.include_instructions=false` (`hideSkillListArg`), so the owner's list of skills never reaches the context. A skill named in the input as `$name` is still loaded by Codex.
- A run with tools keeps `toolRunFeatures` (`code_mode_host`): with it off Codex answers every tool call "unavailable". A read-folder run turns the shell on again in a read-only sandbox.
- Terminal sessions of a workbench are the owner's own Codex and get none of this.
- The list is pinned to `internal/harness/codex/testdata/codex_features.txt` (`TestDisabledFeatures_MatchSnapshot`, `TestDisabledFeatures_EveryRunTurnsThemOff`). After a Codex upgrade run `scripts/check-codex-features.sh [--update] [--live]`; `--live` starts real runs (`TestCodexLive_*`).

## Ollama

- It runs Watchtower's own tool loop in the process (`agentloop.NewClient`), so its tool calls are the same visible steps.
- Text before a tool call is shown as it arrives. A server that answers with one JSON body has each message shown whole.
- A stream that ends with neither `[DONE]` nor a `finish_reason`, or is cut short, is a transport failure. An error inside the stream is typed by its text, cut at 1 KB (`maxServerErrorText`). A stream with no message after broken chunks, or one that ends for tool calls and holds none, is invalid output.
- A server that ignores `stream_options` sends no usage: the message has no tokens and the ledger row is an estimate.
- `ai query` in its v1 format still gets a `reset` at each tool round. `QuerySync` is not streamed.

## A run that ends without a result

On Claude a subagent's events and the internal `ToolSearch` tool never show as steps (`IsClaudeInternalTool`).

These rules are the same for `claude`, `codex`, `ai query` and batch calls. An answer must never look complete when it is not.

- A process that exits 0 without its final event (`result` on Claude, `turn.completed` on Codex) fails with its error text or stderr. Text that was already streamed stays.
- A completed Codex turn with no answer text fails too (`errNoAgentMessage`). The exception is a turn whose steps are all it shows, and only when no line was skipped or unreadable.
- `QuerySync` on Claude follows the same rule for its one JSON body. The bad output is described in the error, never copied into it. There is no plain text fallback.
- Lines go through `internal/streamline`: up to 64 MiB. A longer one is read to its end and skipped, so the child never blocks on a full pipe. The log gets only counts. A tool whose result was in a skipped line is a failed step.
- A Codex run whose stderr ends on `stream disconnected` is a transport failure and is retried like an outage.

## Stopping a run

Every Claude and Codex child starts in its own process group (`ai.ConfigureChild`). A stop interrupts the group and kills all of it 1 s later (`ai.GroupKillGrace`), its MCP servers and shells included. After a stop Codex's stream still sends the failed ends of its open steps and the usage, for 1 s at most (`flushGrace`), to a reader that still takes them.
