# Chats with workbench parity

Every in-app chat with tools works like a workbench session. It has one shared set of Watchtower tools, including the board; it mounts Quick Connections; and on Claude it runs Claude Code's built-ins (Bash, file tools, web) behind a card, in its own folder, under a file sandbox.

- User view: [AI chat permissions](../guide/features/ai-chat-permissions.md).
- Spec: [chat-workbench-parity-design](../superpowers/specs/2026-12-03-chat-workbench-parity-design.md).
- **The gate, the card, "Allow always" and the Bash rules: [chat-workbench-parity-gate.md](chat-workbench-parity-gate.md).**
- Contracts: AGENT-01, 03, 04, 06, 07 in [agent-actions](../inventory/agent-actions.md), CHAT-05 in [chat](../inventory/chat.md), QC-02, DEV-06, PROJ-01, PROJ-08, TGT-BRIEF-01.

## One tool set

- `tools.AllChatSurfaces()` lists the surfaces that share one set: `main`, `target`, `automation_editor`, `inbox_tuning`. A tool that lists `main` lists them all, through this helper.
- `tools.ChatSurfaces()` adds the narrow ones. `watchman` is the only one: it sees only its own tools ([watchman.md](watchman.md), AGENT-04). Swift reads the same list from `internal/tools/testdata/chat_surfaces.txt`.
- Inbox Tune has `main`'s set plus its own (`InboxTuningOwnTools`). Only its own take no trust level.
- The workbench tools (`ask_owner`, `update_target`, `workbench_board`, `create_targets`, comments) are on the chat surfaces (`workbenchSurfaces`). Tools that act for the calling terminal session, such as `finish_session`, `start_session`, `send_to_session`, `claim` and `record_decision`, stay on the `project` surface (`sessionToolSurfaces`): they refuse a caller without a session.
- Every workbench write from a chat is a proposal with the usual card. The chat binding never sets `DirectApply`.

## Which chat has tools

- The idea, track, meeting, **Not clear?**, spec review thread and Reviewer chats declare `.actions(surface: "main")`.
- Code question declares `.actionsIfChatGate(surface: "main")`: a Claude turn gets the tools, a turn on another provider runs without them.
- Two chats are `.draftOnly`: the Setup assistant and a session decision's Discuss chat (`SessionDecisionDiscussSurface`).
- **A turn that reads a folder on a provider without the chat gate** (Codex, OpenCode, agy, Copilot) drops the tool mode: `ChatSurfaceSpec.turnToolMode` in Swift, `folderDropsChatTools` in Go for a routed turn, which adds a note to the prompt (`toolsDroppedNote`).
- The target chat keeps its task-action blocks for its own target and creates any other work item through a card: `chat.ActionsContract("target")` is `main`'s block plus one line.
- **Known limit:** that line only tells the model not to use the personal target tools on the task or its vertical line. Task blocks do not compare old values: if one change is proposed both ways and the owner approves both, a block approved after the card writes over it, and a sub-target is created twice.
- **Quick Connections** mount on every `--tools chat` run (`quickConnectionsOn`), except on narrow surfaces and for Inbox Tune on the local agent loop. The per-tool allowlist and the organization policy still apply ([quick-connections.md](quick-connections.md)).

- **Assistant skills:** every enabled skill is listed on every surface in `SkillsCatalog.chatContextTypes` (main, meeting, target, track, idea); a surface not listed there gets none. A skill file cannot pick its surfaces: unknown frontmatter keys, the old `persona` among them, are ignored.

## Which workbench a chat is bound to

- The binding resolves its workbench on every registry call (`Binding.WorkbenchIDFunc`, flag `--chat-workbench`), through `tools.ResolveChatWorkbench`.

| Chat | Workbench |
| --- | --- |
| target | `targets.project_id` |
| automation | `automations.project_id`; for a new draft, the hint |
| spec review thread, **Not clear?** | the ask's |
| Reviewer | the review's |
| everything else, or a deleted workbench | none |

- **No workbench:** the workbench tools take a required `workbench_id`, found with `list_workbenches`. `admitProposal` pins the id into the stored arguments and Apply checks it again. `Registry.ListFor` hides a tool that cannot work without a binding.
- **Bound:** the argument is optional and must equal the bound workbench.
- A bound chat sees that workbench's targets, as its sessions do: the read tools with `seesChatWorkbench` (`list_targets`, `get_target`, `search_knowledge`, `get_knowledge_document`).
- A bound chat can still propose personal targets (AGENT-08), but `list_targets` shows it the board only, so it finds no personal ids to move. An id it got another way works, after **Approve**.
- `get_ask` in a chat reads the answer and never marks it delivered (AGENT-06, DEV-06).

## Where a chat works

- A chat bound to a workbench runs in the workbench's home folder. Any other chat runs in `<db dir>/chat-work/<db file name>/<conversation id>/`, mode 0700, never a link, made at the start of the turn.
- `ChatCwd` falls back to the own folder only when the workbench folder does not exist. One that cannot be read fails the turn with `WorkbenchFolderError` (`workbench_folder_unavailable`, can be retried). Do not merge it with `workdir_unsafe`: that text advises deleting the folder and is only for `chat-work`.
- The card's folder and the gate's `WorkDir` come from the same `resolveChatPlace`.
- The folder is per database, so a test or a second workspace never sweeps another's.
- A run holds a shared flock on its folder (`HoldChatWorkDir`). `RemoveChatWorkDir` waits up to 60 s for the exclusive one; every path that deletes a conversation calls it after the commit. `SweepChatWorkDirs` at daemon start takes what was left.
- `KeepStartFolderEnv` sets `CLAUDE_BASH_MAINTAIN_PROJECT_WORKING_DIR=1`, so a `cd` does not carry to the next Bash call. The gate places relative paths by this; do not remove it.
- Chat children run with `--setting-sources ""`: the workbench's own hooks and project agents do not load.
- The warm session's folder is fixed when it starts. A rebound or deleted workbench takes effect at the next start.

## The file sandbox

- Every Claude chat child starts under `ChildSandbox` (`internal/chat/sandbox.go`). It denies the folders macOS guards (TCC) and the sandbox-denied secrets, last in the profile. A workbench folder inside a guarded root is allowed back whole, because the owner picked it.
- **Without `sandbox-exec` the built-ins never run** (CHAT-05). The session starts with `ToolSearch` only and no gate (`sandboxRequired`, `sandboxlessQuerier`), and the first reply says so (`ai.SandboxlessNotice`). Watchtower's tools and Quick Connections still work.
- A Claude run that reads a folder without the gate (Discuss) also starts in the sandbox (`sandboxClaudeReadFolder`), and reads no file without it. The spec reviewer's own child (`specReviewClaudeClient`) does not go through this wrapper.
- The sandbox denies only these lists. Reads elsewhere in the home folder are kept off by the gate.

## Failures

| What happens | Result |
| --- | --- |
| the app quits, the daemon restarts or the child dies while a card waits | the conversation's next gate start expires the row; the turn ends `partial` |
| a conversation is deleted during a live turn | the delete waits for the flock; the sweep takes a leftover |
| the workbench is deleted during the chat | the next tool call sees no binding and asks for a `workbench_id`; a warm child keeps its folder until it ends |
| the actions cannot be read after a turn with tools | the turn ends `tools_unverified`, not retryable, because changes may already be made |

## Who writes what

| Data | Writers | Who wins |
| --- | --- | --- |
| files in a workbench folder | the chat, the workbench's sessions, the owner | no lock; the last write |
| a target | a chat card, a workbench session | the last write, field by field |
| `chat-work/<id>/` | the chat, the delete paths, the sweep | removal needs the exclusive flock, so a run wins |
| `agent_actions`, `chat_tool_rules` | see [the gate](chat-workbench-parity-gate.md#who-writes-what) | |

## Limits

- Only Claude chats have built-ins. Under other providers the footer says so (`ChatSurfaceSpec.builtinsNeedClaudeLine`, shown only when the catalog says `chatGate` is false).
- The phone has no automation editor.
- `EmbeddedChatReplay.historyUnreadableContextTypes` is a hand copy of Go's `boundConversation` list, with no test that keeps them equal. Change both.
- Embedded panels poll their conversation's action rows every 5 s while open.
- Cleanup of a Reviewer chat's folder after its workbench is deleted waits for the next daemon start.
- Moving a symlinked database path while the app runs is not supported: the pool and its MCP children could use two files until a restart.
- `childDBPath` returns a relative name when `Getwd` fails, and treats `file:` and `?name` paths specially. Only unusual `--db-path` values are affected.

## Tests

- `TestAllChatSurfaces_FullSetChats`, `TestChatBinding_DeletedWorkbenchFallsBack`, `cmd/actions_registry_test.go`, `cmd/ai_read_folder_test.go`.
- `TestChatWorkDir_…` in `internal/chat` and `cmd`, `TestChatChild_NoSandboxNoBuiltins`, `TestChatChild_SandboxedChainStartsAndCallsWatchtower` (a real sandboxed child).
- Swift: `AgentToolsContractTests`, `ChatSurfaceBuiltinsLineTests`, `CodeQuestionSurfaceTests`.
