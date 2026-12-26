# Shared folder tools: list, search, read (`watchtower mcp --read-folder`)

**Target:** #3712 (group #2850 "new harnesses"). **Date:** 2026-12-26. **Branch:** `feature/harness-read-folder`, from the umbrella `feature/harness-modules`.
**Builds on:** [harness modules](2026-12-13-harness-modules-design.md), [code navigation](2026-10-02-code-navigation-design.md) (the read-folder contract, "Provider contract").
**Used by:** OpenCode (#2852), GitHub Copilot CLI (#2855), Antigravity CLI (#2853, step 1b of its plan).

## Problem

Four features let the AI read the code of a folder: a question in the code viewer, the branch reviewer, the independent spec and plan reviewer, and "Not clear?" on an ask. They run on Claude (its Read, Grep, Glob and LS tools) and Codex (its shell in a read-only sandbox). OpenCode, Copilot and agy have `read_folder: none`: `ai query --read-folder` refuses them, and the spec reviewer judges from the document alone.

Their own file tools cannot be used safely as they are. No capture proves that they stay inside the folder (a link that leads out, an outside path in a glob, an allowed shell).

## Decisions

| # | Decision | Source |
|---|---|---|
| D1 | Build one shared set of list, search and read tools first; agy waits for it. OpenCode and Copilot use the same set. | ask #3180 |
| D2 | A folder turn is read-only: it can change nothing. | code navigation spec, owner decision 1 |
| D3 | Claude and Codex may read outside the folder. This stays as it is for them; this spec does not touch their folder turns. | code navigation spec, ruling R55 (2026-10-03) |
| D4 | The new harnesses must not make Claude or Codex worse. | ask #2489 |

**Proposed here, for the owner to confirm in this review:**

| # | Proposal |
|---|---|
| P1 | The tools are our own MCP server with exactly three tools, bounded to one folder. The harness's own file and shell tools stay off. |
| P2 | On these three harnesses a folder turn has **only** the folder tools. It has no Watchtower search, no targets, no Quick Connections. Claude and Codex keep the read-only Watchtower tools beside the folder. Reason: one server with one job is easy to bound and to check. Adding the read-only knowledge tools later is a separate change. |
| P3 | The tools never return a git-ignored file (a local `.env`, build output), anything under `.git`, or a path on the chat's secret list (`~/.ssh`, `~/.aws` and so on), even inside the folder. This is stricter than Claude and Codex. The refusal says why. |

## The server

`watchtower mcp --read-folder <absolute folder>` serves MCP over stdio. It is a separate mode like `--connect`: it is decided before the config is loaded, opens no database, loads no config and makes no network call. Code: a new package `internal/foldermcp`, on `internal/codewalk` (which files a folder has) and `internal/codesearch` (text search).

**Flags.** It runs alone. The only other `mcp` flag it accepts is `--ready-file <path>`, with today's meaning: the file is created once the client has confirmed `initialize`. Any other `mcp` flag beside it is refused and named, `--db-path` included. `--connect` and `--targets` refuse `--read-folder`. An empty or relative path, a missing folder or a file gives a non-zero exit and one line on stderr, before the protocol starts.

**The folder is opened once**, at start, with `os.OpenRoot`. Every file is opened through that handle, so a link, `..` or a swapped folder component cannot lead a read outside. `codewalk` and git still work by path, so each call first checks that the path is still the opened folder (`os.SameFile`). If not, the call fails with "the folder was moved or replaced".

### Tools

All three are annotated read-only and have closed schemas (unknown argument = error). Paths are relative to the folder, with `/`.

| Tool | Arguments | Result |
|---|---|---|
| `folder_list` | `under` (subfolder), `match` (glob on the path or, without `/`, on the name; `**` allowed), `after` (last path of the previous page) | `files: [{path, size}]`, sorted by path, at most 500; `next_after` when there are more |
| `folder_search` | `query` (required), `regex`, `case`, `word`, `under`, `match`, `context` (0–5 lines, default 0), `max` (1–200, default 50) | `matches: [{path, line, text, before, after}]`, sorted by path and line; `files_searched`; `truncated` |
| `folder_read` | `path` (required), `from_line` (default 1), `lines` (1–2000, default 2000) | `path`, `from_line`, `total_lines`, `text` with line numbers, `next_line` when there is more |

- **Size of one result:** at most 40 KB of text. A result over that is cut at a whole item or line and says how to go on (`next_after`, `truncated`, `next_line`). A line over 2,000 characters is cut and marked. 40 KB is our choice; the live check below confirms that neither CLI cuts it again.
- **Search order:** `codesearch` stops at the first `max` matches found, in no fixed order. When `truncated` is true the set is "some matches", and the tool description says so. The server sorts what it got.
- **Search filter:** `codesearch.Options` gets an optional `Keep func(rel string) bool`, applied before a file is read, and an optional opener, so its reads go through the root handle. Without them, `watchtower code search` behaves as today.

### Which files

The same set for all three tools: what `codewalk.Files` lists, minus the secret list. For `folder_read`, in order:

1. The path is relative and stays inside; otherwise "outside the folder".
2. Links are resolved. The resolved path must be inside the folder, have no hidden component (`.git`, `node_modules`, `.build` … — `codewalk`'s own list), not be ignored by git, and not match `chatsandbox.MatchSecret`. A link to an ignored or secret file is therefore refused too.
3. The resolved path is opened through the root handle, non-blocking (a named pipe cannot hang the call). The opened file must be a regular one, at most 5 MB, with no NUL byte in its first 8 KB. Type, size and content are read from the open handle, never from the path again.
4. Step 2 is repeated after the open and must give the same file (`os.SameFile`), else "the file changed while it was read; try again".

**Git fails.** Today `codewalk` falls back to a plain directory walk when git fails, which would list ignored files. For these tools `codewalk` gets a strict mode: if the folder is in a git repository and git is missing or fails, the call fails with "git could not list this folder". A folder outside git has no ignore rules and uses the directory walk.

**Known limits.** A tracked `.env` is readable: it is part of the repository. A hard link inside the folder to an outside file is a file of the folder. Step 4 does not stop a process that swaps a file twice within one call; such a process can already write to the folder, and the read still cannot leave it.

## Harness wiring

`llmclient.Options.ReadFolder` exists and the three modules drop it today. Each module's client gets it from both `NewQuerier` and `NewAgentClient`. With a folder set:

- The one MCP server entry is `watchtower mcp --read-folder <folder> --ready-file <file in the call's private folder>`. It is mounted even without a database path and with `NoMCP` (that option is about the Watchtower and owner servers). `MCPArgs`, `MCPEnvVars` and a chat gate are not used.
- The harness keeps its private working folder. It is never started inside the read folder, so the folder's own agent settings, hooks and MCP servers do not load.
- Permission rules do not change: the server has the name each module already allows, and everything else is denied. In OpenCode the tools fall under `ownPrefix`, in Copilot under `--allow-tool=<server>`, in agy under its guard's `ownCall`.
- **The tools must really be there.** If the ready file is missing when the turn ends, the turn fails as `transport` ("Watchtower's tools did not start in …"), whatever the answer says. Copilot does this today; OpenCode and agy get the same check for folder turns. Otherwise a review would claim it read code it never opened.

**Capability.** A new `read_folder` value `folder_tools` in `internal/providers/caps`, set on OpenCode and Copilot here and on agy on its own branch. `ReadsFolder()` is already "anything but none", so the CLI check, tool routing and the Desktop start to accept them with no name branch. Copilot is switched on only after its turn cap (`wt/copilot-turn-cap`) is in the umbrella, because the spec reviewer needs a cap.

**Chat tools with a folder.** `--tools chat` with a folder stays refused for a provider without a chat gate. When the router moves such a turn to one of the three, the chat tools are dropped as for Codex. `toolsDroppedNote` then tells the model that it still has "the read-only Watchtower tools", which would be false (P2), so for `folder_tools` it says "you can still read the folder" only.

**Spec reviewer.** `specReviewReadFolder` picks Codex by id and sends everything else to the Claude client. It gets a branch on the capability `folder_tools`: the module's `NewAgentClient` with the folder, the model and `specreview.MaxTurns` (40). The 10-minute limit stays. Its rule "no MCP server at all" becomes "no server but the folder tools"; the reviewer still cannot reach the board, knowledge or the owner's servers.

**Prompts.** With `read_folder == "tools"` the Desktop tells the model to use "Read, Grep, Glob and LS", names these harnesses do not have. `CodeQuestionSurface.readingInstructions` (also used by the spec review thread) and `ReviewerSurface.Reader` get a third case that names `folder_list`, `folder_search` and `folder_read`, says that paths are relative to the folder, and does not mention other Watchtower tools. The Go reviewer prompt says "your read tools" and stays.

## Failures

| What happens | Result |
|---|---|
| The server cannot start (folder gone, bad flag, no binary) | No ready file; the turn fails as `transport` with a "try again" text; the reviewer's run is marked failed as today |
| The server dies in the middle of a turn | The harness gives the model a tool error. The turn goes on; the model may answer from what it has read. The ready file exists, so the turn is not failed. Same as a failed Claude tool call |
| The harness or Watchtower dies or is restarted | Stdin closes; the server cancels a running search and its git child and exits. It has no state, so nothing is resumed or cleaned up. The ready file is in the call's private folder and goes with it |
| The turn is cancelled or times out | The harness's process group is stopped as today; the server is in it, and stdin closes too |
| The folder is deleted or replaced during a turn | Calls fail with "the folder was moved or replaced"; no other folder is read |
| A file changes between two pages of `folder_read` | Each page is one consistent read; line numbers can shift between pages. Accepted, as with Claude |

**Writers and races.** The server writes nothing but its ready file, which it alone creates (`O_EXCL`). The folder's writers are the owner, the workbench session and git. They always win: a reader takes no lock and returns what was on disk at that moment. Several servers may read one folder at once; they share nothing.

**Untrusted text.** File content can carry instructions for the model. The turn has no tool that writes, sends or opens a network address, so the worst case is a wrong answer. This is the same as today on Claude.

**Read budget.** The company-data budget and audit (READ-01, READ-02) do not count these tools: they read the owner's own folder, as Claude's Read does. The inventory gets one sentence saying so.

## Contracts and tests

New inventory entry in `docs/inventory/llm-transport.md` (next free number): *the folder tools read only listed files inside the one folder, write nothing, and a folder turn without them fails.*

| Promise | Task | Test |
|---|---|---|
| Runs alone; no database or config is opened; bad folder refused | T2 | flag table; a run with a broken config and no database |
| Outside is unreachable: `../`, absolute path, link leading out, folder component swapped for a link between check and open, folder itself replaced | T1, T2 | one case each; the swap through a test hook between steps 2 and 3 |
| Ignored, hidden and secret files are refused by all three tools, directly and through a link | T1, T2 | one table run over the three tools |
| Git failure never widens the list | T1 | a git stub that fails, inside and outside a repository |
| Named pipe, binary, 5 MB + 1, file swapped during the read | T2 | one case each, with a deadline on the pipe |
| Paging returns every item exactly once; 40 KB and long-line cuts | T2 | list, read and search fixtures at the limit and one over |
| Closed stdin stops a running search and its git child | T2 | subprocess test; process group reaped in cleanup |
| `code search` unchanged | T1 | existing `codesearch` tests, unedited |
| Folder turn mounts only the folder server and starts in the private folder | T3, T4 | argv and config tests per module |
| Missing ready file fails the turn; server death mid-turn does not | T3, T4 | module tests with the fake CLI, one each |
| Folder turn works through the shared suite | T3, T4 | `llm/stream/read-folder` for both, its declared gaps removed |
| Spec reviewer uses the module with folder, model and cap 40; empty folder refused | T5 | `cmd` tests per provider |
| Dropped-tools note is true per provider | T5 | table by capability |
| Prompts name tools the provider has | T6 | surface tests for each `read_folder` value |

### Existing guard tests

| Test | Effect |
|---|---|
| `TestAIQuery_ReadFolderWithoutFileToolsIsRefused` | **Fails**: it pins "use Claude or Codex". Only the names in the text change; Ollama stays refused with no model call |
| `TestAIQueryReadFolderRound_WithoutFileToolsIsRefused` (CHAT-05), `…RoutedLeafWithoutFileToolsIsRefused` | Pass: both use Ollama |
| `TestAIQueryReadFolder_CodexRefusesToolsChat`, `…RefusesToolsChat` (AGENT-04) | Pass |
| `TestSpecReviewClaudeClient_NoMCPReadFolder`, `TestSpecReviewCodexClient_NoMCPServers` | Pass: those clients are not touched |
| `TestSpecReview01_RunWritesOnlyItsRow` (SPECREVIEW-01) | Passes; extended with a `folder_tools` provider |
| `TestSpecReviewCLIAgent_EmptyFolderRefused` | Passes; the new providers are added to its list |
| `TestHARNESS02_UnwiredProviderRefusedByEveryDispatch`, the LLMTRANSPORT-01 tests | Pass: the unwired check stays first, the new branch is on a capability |
| `TestAgent02_DevModeRegistersNoWriteTools`, `TestAllToolsAreReadOnly`, tool registry pins | Pass: `internal/mcp` and the registry are not touched |
| Expected rows in `internal/providers/capabilities_test.go` | **Fails**: two rows get the new value |
| Goldens: `matrix.golden`, both `cells.golden`, `agents_v1.golden.json`, `module_rows.json`, `routing_catalog.json`, `agent_capabilities.json`, `ai_models_capabilities.json` | **Fail**: regenerated with their own commands, and the diff must show only `read_folder` and the read-folder cells |
| `internal/harness/guard_test.go`, `internal/llmusage/leaves_test.go` | Pass; no new name branch and no model call in the new package. Re-checked in T2 and T5 |

## Tasks

| Task | What | Depends on |
|---|---|---|
| T1 | `codewalk` strict mode and resolved check; `codesearch` filter and opener | none |
| T2 | `internal/foldermcp` and the `mcp --read-folder` mode | T1 |
| T3 | OpenCode: folder turn, ready check, suite cell, capability | T2 |
| T4 | Copilot: the same | T2, the turn cap in the umbrella |
| T5 | `cmd`: spec reviewer branch, dropped-tools note, refusal text | T2 |
| T6 | Desktop prompts and generated copies | T3 (the capability value) |
| T7 | Docs, guide, inventory; one live run | T3–T6 |

T3 adds the capability value itself; T4 only sets it. T3, T4 and T5 change different files and can run in parallel. A harness is switched on in the umbrella only together with T5 and T6: the whole branch merges at once, never a part of it.

agy is not in these tasks. After the merge, `wt/harness-agy` takes the umbrella and does the wiring as step 1b of its plan, with the same tests.

**Live run (T7).** One folder question on each signed-in CLI, on a throw-away repository with a link leading out and an ignored file: the answer must quote a real file, both forbidden files must be refused, and a 40 KB result must arrive whole. If a CLI is not signed in, the report says so and the item stays open. Captures are redacted before they become fixtures.

**Docs (T7).** Feature notes `code-navigation.md`, `spec-review.md`, `model-provider-registry.md`, `diff-reviewer.md`, `ask-explain-chat.md`, `adding-a-harness.md` and the README summaries. Guide pages that name "Claude or Codex" for reading code: `branch-reviewer.md` (it says OpenCode and Copilot cannot read files), `spec-review.md`, `asks.md`, `ai-chat.md`; the other pages that mention the pair are checked and changed only where they speak of reading code.

## Out of scope

- Changes to Claude's or Codex's folder turns, or a folder for Ollama.
- The harness's own file and shell tools, and any tool that writes.
- Watchtower knowledge tools in a folder turn on these harnesses (P2).
- Session agents in the workbench terminal: they use their own tools.
