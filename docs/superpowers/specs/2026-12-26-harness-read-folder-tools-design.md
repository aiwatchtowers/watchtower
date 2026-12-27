# Shared folder tools: list, search, read (`watchtower mcp --read-folder`)

**Target:** #3712 (group #2850 "new harnesses"). **Date:** 2026-12-26. **Branch:** `feature/harness-read-folder`, from the umbrella `feature/harness-modules`.
**Builds on:** [harness modules](2026-12-13-harness-modules-design.md), [code navigation](2026-10-02-code-navigation-design.md) (the read-folder contract, "Provider contract").
**Used by:** OpenCode (#2852), GitHub Copilot CLI (#2855), Antigravity CLI (#2853, step 1b of its plan).

## Problem

Six features let the AI read the code of a folder. They are listed under "What changes per feature". They run on Claude (its Read, Grep, Glob and LS tools) and Codex (its shell in a read-only sandbox). OpenCode, Copilot and agy have `read_folder: none`: `ai query --read-folder` refuses them, and the spec reviewer judges from the document alone.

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
| P1 | The tools are our own MCP server, bounded to one folder. The harness's own file and shell tools stay off. |
| P2 | A folder turn has the folder tools **and** the read-only Watchtower tools, as on Claude and Codex. The spec and plan reviewer has the folder tools only, as today it has no Watchtower tools on any provider. |
| P3 | The folder tools never return a git-ignored file (a local `.env`, build output), anything under `.git`, a path on the chat's secret list (`~/.ssh`, `~/.aws` and so on) or a sign-in file of another coding agent (below, "Which files"), even inside the folder. **Price:** a question about a local config or a build result gets an answer on Claude and a refusal here. The refusal says why. |
| P4 | **A loss, the same as on Codex today:** "Not clear?", the branch reviewer and the spec review thread on OpenCode and Copilot can now propose actions (for example, create a target) and cannot read code. After this change they read code and cannot propose actions. A folder and write tools never go together on a provider without a chat gate: text in a file could make the model use them. The alternative is to leave these three chats without the folder: they keep proposals and still cannot read code. Its cost is one more condition in the Desktop (no folder in these three chats on a `folder_tools` provider without a chat gate) and a test for each chat; T6 does it if you choose it. |

## What changes per feature

On OpenCode and Copilot now, on agy later:

| Feature | Today | After |
|---|---|---|
| Question in the code viewer | the selected code only; read-only Watchtower tools | + folder tools |
| Branch reviewer | the branch map only; Watchtower tools with proposals | folder tools and read-only Watchtower tools; **no proposals** (P4) |
| "Discuss" on a session decision | the decision's text; read-only Watchtower tools | + folder tools |
| "Not clear?" on an ask | the ask's text; Watchtower tools with proposals | folder tools and read-only Watchtower tools; **no proposals** (P4) |
| Spec review thread | the documents; Watchtower tools with proposals | the same as for "Not clear?" (P4) |
| Spec and plan reviewer (background) | the document and conversation, no tools | folder tools only |

## The server

The three tools live in a new package `internal/foldertools`, on `internal/codewalk` (which files a folder has) and `internal/codesearch` (text search). One flag of `watchtower mcp` mounts them, in two forms:

- `mcp --read-folder <absolute folder>` is today's read-only server (`--db-path` as now, `query_only`, the read budget) plus the folder tools.
- `mcp --read-folder <absolute folder> --folder-only` serves the folder tools alone. It is decided before the config is loaded, as `--connect` is: no database, no config, no network.

**Flags.** `--read-folder` accepts beside it only `--db-path`, `--ready-file` and `--folder-only`; with `--folder-only`, only `--ready-file`. Every other flag of `mcp` is refused and named, so no mode that writes, acts or reaches the web (`--chat`, `--workbench`, `--targets`, `--connect`, `--browser`, an automation run) can stand beside it, and neither can a flag added later. `--folder-only` without `--read-folder` is refused.

**Alive or not.** `--ready-file` keeps its meaning: the file is created once the client has confirmed `initialize`. With `--read-folder` the server also holds a shared lock (`flock`) on that file as long as it lives; the kernel drops it when the process ends, in any way. An agent CLI can start the server twice; a second server locks the same file.

An empty or relative path, a missing folder or a file gives a non-zero exit and one line on stderr, before the protocol starts.

**The folder is opened once**, at start, with `os.OpenRoot`. Every file is opened through that handle, so a link, `..` or a swapped folder component cannot lead a read outside. `codewalk` and git still work by path, so each call first checks that the path is still the opened folder (`os.SameFile`). If not, the call fails with "the folder was moved or replaced".

### Tools

A server without `--read-folder` has none of these. All three are annotated read-only and have closed schemas (unknown argument = error). Paths are relative to the folder, with `/`.

| Tool | Arguments | Result |
|---|---|---|
| `folder_list` | `under` (subfolder), `match` (glob on the path or, without `/`, on the name; `**` allowed), `after` (last path of the previous page) | `files: [{path, size}]`, sorted by path, at most 500; `next_after` when there are more |
| `folder_search` | `query` (required), `regex`, `case`, `word`, `under`, `match`, `context` (0–5 lines, default 0), `max` (1–200, default 50) | `matches: [{path, line, text, before, after}]`, sorted by path and line; `files_searched`; `truncated` |
| `folder_read` | `path` (required), `from_line` (default 1), `lines` (1–2000, default 2000) | `path`, `from_line`, `total_lines`, `text` with line numbers, `next_line` when there is more |

- **Size of one result:** at most 16 KB of text. A result over that is cut at a whole item or line and says how to go on (`next_after`, `truncated`, `next_line`). A line over 2,000 characters is cut and marked. The limit is one number for every CLI. It was 40 KB until the live run on Copilot CLI 1.0.125: the server sent the whole page, and the answer lacked the word on its last line. Copilot writes a tool result of more than 20 KiB to a temporary file and gives the model a preview only. 16 KB stays below that; the live run with it passed. A search match that is over the limit alone loses its context lines, the farthest first, and `truncated` is set; the matched line stays.
- **Search order:** `codesearch` stops at the first `max` matches found, in no fixed order. When `truncated` is true the set is "some matches", and the tool description says so. The server sorts what it got.
- **Search filter:** `codesearch.Options` gets an optional `Files` (the sequence of files to search, already filtered: the strict list below) and an optional `Read func(rel string) ([]byte, error)` (the opener), so its reads go through the root handle. A filter over the normal list would not do: that list falls back to a directory walk. Without them, `watchtower code search` behaves as today.

### Which files

The same set for all three tools: what `codewalk.Files` lists, minus the secret list. That list is the chat's (`chatsandbox.ExpandSecrets`) and, for these tools only, the sign-ins of other coding agents (`chatsandbox.AgentSignIns`). For `folder_read`, in order:

1. The path is relative and stays inside; otherwise "outside the folder".
2. Links are resolved. The resolved path must be inside the folder, have no hidden component (`.git`, `node_modules`, `.build` … — `codewalk`'s own list), not be ignored by git, and not match `chatsandbox.MatchSecret`. A link to an ignored or secret file is therefore refused too.
3. The resolved path is opened through the root handle, non-blocking (a named pipe cannot hang the call). The opened file must be a regular one, at most 5 MB, with no NUL byte in its first 8 KB. Type, size and content are read from the open handle, never from the path again.
4. Step 2 is repeated after the open and must give the same file (`os.SameFile`), and the open file must have the same size and modification time after the read as before it, else "the file changed while it was read; try again".

**Sign-ins of other agents.** A person may open the home folder, or an agent's own folder for its skills, so only the sign-in files are left out and the rest is read:

| Below | Left out |
|---|---|
| The home | `.claude.json` and its copies |
| `.claude`, or `CLAUDE_CONFIG_DIR` | `.credentials*`, `.claude.json*`, `backups` |
| `.codex`, or `CODEX_HOME` | `auth.json*`, `.credentials*` |
| `.copilot`, or `COPILOT_HOME` | `config.json*`, `mcp-config.json*`, `providers.json*`, `mcp-oauth-config`, `mcp-secrets` |
| `.gemini`, also below `GEMINI_CLI_HOME` | `oauth_creds.json*`, `google_accounts.json*`, `gemini-credentials.json*`, the MCP and A2A token files, `.env` |
| `.cache/.gemini`, also below `GEMINI_CLI_HOME` (Gemini CLI's runtime folder inside `sandbox-exec`) | `google_accounts.json*`, the MCP and A2A token files |
| `.gemini`, in the home only | the sign-in and MCP token files of `antigravity`, `antigravity-acp` and `antigravity-cli` |
| `.config`, or `XDG_CONFIG_HOME` | `github-copilot` whole, `opencode/service.json*` |
| `.config/opencode`, or `OPENCODE_CONFIG_DIR` | `service.json*` |
| `.local/share`, or `XDG_DATA_HOME` | `opencode` whole |
| `.local/state`, or `XDG_STATE_HOME` | `opencode/service.json*` |

A moved folder is known only when the server's own environment has the variable; the harness writes the owner's values into the server's entry, as an agent CLI need not pass its environment on or has moved the folder for the call. **Known limits:** Watchtower started from the Dock does not have a variable that is set only in the login shell, so the sign-ins of that moved folder are then read like other files; a key that a person wrote into another file (`opencode.json`, `config.toml`) is not recognised. The chat's own list and gate do not change.

**What git can answer.** Today `codewalk` falls back to a plain directory walk when git fails or lists nothing, which would show ignored files. For these tools it gets a strict mode:

| Folder | Result |
|---|---|
| Not in a git repository | Directory walk; there are no ignore rules |
| In a repository, git is missing or fails | The call fails: "git could not list this folder" |
| In a repository, the list is empty, the folder itself is ignored (`git check-ignore`) | The call fails: "this folder is ignored by its git repository, so its files are not shown" |
| In a repository, the list is empty, the folder is not ignored | An empty list, not an error |
| Ignored folder with some tracked files | Only the tracked files |

**Known limits.** Files of a submodule or a nested repository are neither listed nor readable; the refusal says why. A tracked `.env` is readable: it is part of the repository. A hard link inside the folder to an outside file is a file of the folder. One swap and restore of a file, or of the whole folder, within one call is not seen, for all three tools. It takes write access to the folder or its parent. For a replaced folder the text can then come from an ignored file of the opened folder, never from outside it. A credential linked into the folder from deeper than one level inside a secret folder is not recognised, nor one whose link spells the name in another Unicode normalisation, nor one whose target is in a folder macOS protects (`~/Documents`) when the opened folder is that folder or a parent of it: links are followed there only for a folder inside it. The same holds when the link passes through another folder of `~/Documents` than the opened one.

## Harness wiring

`llmclient.Options.ReadFolder` exists and the three modules drop it today. Each module's client gets it from both `NewQuerier` and `NewAgentClient`. With a folder set:

- There is still one MCP server entry, with `--read-folder <folder>` and `--ready-file <file in the call's private folder>` added to today's arguments. With `NoMCP` (the reviewer) it is `mcp --read-folder <folder> --folder-only --ready-file …`; the comment of `NoMCP` then says "no server but the folder tools". A chat gate is not used with a folder.
- The harness keeps its private working folder. It is never started inside the read folder, so the folder's own agent settings, hooks and MCP servers do not load.
- Permission rules do not change: the server has the name each module already allows, and everything else is denied. In OpenCode the tools fall under `ownPrefix`, in Copilot under `--allow-tool=<server>`, in agy under its guard's `ownCall`.
- **The tools must be there from start to end.** When the harness reports the end of the turn, and before we close it, the client checks the ready file. The turn is good only if the file exists and a server still holds its lock (an exclusive try-lock fails). Otherwise the turn fails as `transport` ("Watchtower's tools did not start in …" or "… stopped during the answer"), whatever the answer says. Otherwise a review could look complete after a partial read. Copilot checks the file today; the lock check is new, and shared by all three in `acpkit`.

**Capability.** A new `read_folder` value `folder_tools` in `internal/providers/caps`, set on OpenCode and Copilot here and on agy on its own branch. `ReadsFolder()` is already "anything but none", so the CLI check, tool routing and the Desktop start to accept them with no name branch. Copilot is switched on only after its turn cap (`wt/copilot-turn-cap`) is in the umbrella, because the spec reviewer needs a cap.

**Chat tools with a folder.** `--tools chat` with a folder stays refused for a provider without a chat gate, and the Desktop already sends such a turn without them (`ChatSurfaceSpec.turnToolMode`), which is where P4's loss comes from. When the router moves such a turn to one of the three, the chat tools are dropped as for Codex; `toolsDroppedNote` says that the folder and the read-only Watchtower tools remain, which is true (P2).

**Spec reviewer.** `specReviewReadFolder` picks Codex by id and sends everything else to the Claude client. It gets a branch on the capability `folder_tools`: the module's `NewAgentClient` with the folder, `NoMCP`, the model and `specreview.MaxTurns` (40). The 10-minute limit stays. Its rule "no MCP server at all" becomes "no server but the folder tools"; the reviewer still cannot reach the board, knowledge or the owner's servers.

**Prompts.** With `read_folder == "tools"` the Desktop tells the model to use "Read, Grep, Glob and LS", names these harnesses do not have. `CodeQuestionSurface.readingInstructions` (also used by the spec review thread) and `ReviewerSurface.Reader` get a third case that names `folder_list`, `folder_search` and `folder_read`, and says that paths are relative to the folder. The Go reviewer prompt says "your read tools" and stays.

## Failures

| What happens | Result |
|---|---|
| The server cannot start (folder gone, bad flag, no binary) | No ready file; the turn fails as `transport` with a "try again" text; the reviewer's run is marked failed as today |
| The server dies in the middle of a turn | The harness gives the model a tool error and may still finish its answer. No lock is held, so the turn fails as `transport` with Retry; a review is marked failed, never "done". If the harness starts the server again and it is alive at the end, the turn is good: the model saw the failed call and had the tools to repeat it |
| The CLI itself stops the server before the turn is over | The same: the turn fails, because the model could be left without tools. The lifetime probe shows before the wiring whether a CLI does this |
| One tool call fails (file gone, refused path) | The model gets the reason and goes on; the turn does not fail |
| The harness or Watchtower dies or is restarted | Stdin closes; the server cancels a running search and its git child and exits. It has no state, so nothing is resumed. The ready file is in the call's private folder and goes with it when the call ends. After a hard kill both stay: Copilot's folder (`wt-agent-call-*`) goes with the stale-temp sweep at a later start of Watchtower, and no sweep of ours takes OpenCode's (`opencode-call-*` in the temp folder); it holds no key |
| The turn is cancelled or times out | The harness's process group is stopped as today; the server is in it, and stdin closes too |
| The folder is deleted or replaced during a turn | Calls fail with "the folder was moved or replaced"; no other folder is read |
| A file changes between two pages of `folder_read` | Each page is one consistent read; line numbers can shift between pages. Accepted, as with Claude |

**Writers and races.** The folder tools write nothing. The server creates only its ready file (`O_EXCL`; a second server of the same call finds it and only locks it). The folder's writers are the owner, the workbench session and git. They always win: a reader takes no lock and returns what was on disk at that moment. Several servers may read one folder at once; they share nothing.

**Untrusted text.** File content can carry instructions for the model. The turn has no tool that writes, sends or opens a network address, so the worst case is a wrong answer. This is the same as today on Claude and Codex.

**Read budget.** The company-data budget and audit (READ-01, READ-02) do not count the folder tools (the Watchtower tools beside them are counted as now): they read the owner's own folder, as Claude's Read does. The inventory gets one sentence saying so.

## Contracts and tests

New inventory entry in `docs/inventory/llm-transport.md` (next free number): *the folder tools read only listed files inside the one folder, write nothing, and a folder turn that did not have them to its end fails.*

| Promise | Task | Test |
|---|---|---|
| Never beside a mode that writes; `--folder-only` opens no database or config; bad folder refused | T2 | a test walks all flags of `mcp` and expects a refusal for each one not on the short list, `--browser` included; a folder-only run with a broken config and no database |
| Without the flag the server has no folder tool; with it, only read-only tools are added | T2 | tool list of both forms |
| Outside is unreachable: `../`, absolute path, link leading out, folder component swapped for a link between check and open, folder itself replaced | T1, T2 | one case each; the swap through a test hook between steps 2 and 3 |
| Ignored, hidden and secret files are refused by all three tools, directly and through a link | T1, T2 | one table run over the three tools |
| Git never widens the list | T1 | one case per line of "What git can answer", with real repositories and a failing git stub |
| Named pipe, binary, 5 MB + 1, file swapped during the read | T2 | one case each, with a deadline on the pipe |
| Paging returns every item exactly once; 16 KB and long-line cuts | T2 | list, read and search fixtures at the limit and one over |
| Closed stdin stops a running search and its git child | T2 | subprocess test; process group reaped in cleanup |
| `code search` unchanged | T1 | existing `codesearch` tests, unedited |
| Folder turn mounts one server entry (both forms) and starts in the private folder | T3, T4, T8 | argv and config tests per module |
| Missing ready file or a server dead at the end fails the turn; one failed call does not | T2, T3, T4, T8 | T2: the lock is held while the server lives and is free after closed stdin, SIGTERM and SIGKILL. T3: helper test in `acpkit`: alive, ended in order, killed, two servers with one ended, both ended; module tests with the fake CLI, one each |
| Folder turn works through the shared suite | T3, T4, T8 | `llm/stream/read-folder` for each harness, its declared gap removed |
| Spec reviewer uses the module with folder, model and cap 40; empty folder refused | T5, T8 | `cmd` tests per provider; T8 adds agy's row |
| A routed turn drops the chat tools and keeps the folder and read-only tools | T5 | routed leaf test on a `folder_tools` provider |
| Each feature gets the tools of "What changes per feature" | T6 | surface tests for all five chats on a `folder_tools` provider: folder set, tool mode nil; the reviewer in T5. They run by capability, so agy needs no copy; T8 adds agy to the expected capability rows |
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
| `TestAgent02_DevModeRegistersNoWriteTools`, `TestAllToolsAreReadOnly`, tool registry pins | Pass: the folder tools need the new flag; the registry is not touched |
| Expected rows in `internal/providers/capabilities_test.go` | **Fails**: two rows get the new value |
| Goldens: `matrix.golden`, both `cells.golden`, `agents_v1.golden.json`, `module_rows.json`, `routing_catalog.json`, `agent_capabilities.json`, `ai_models_capabilities.json` | **Fail**: regenerated with their own commands, and the diff must show only `read_folder` and the read-folder cells |
| `internal/harness/guard_test.go`, `internal/llmusage/leaves_test.go` | Pass; no new name branch and no model call in the new package. Re-checked in T2 and T5 |

## Tasks

| Task | What | Depends on |
|---|---|---|
| T1 | `codewalk` strict mode and resolved check; `codesearch` filter and opener | none |
| T2 | `internal/foldertools`, both forms of `mcp --read-folder`, the lock on the ready file | T1 |
| P | Lifetime probe on the real OpenCode and Copilot, before any wiring (below) | T2 |
| T3 | OpenCode: folder turn, the shared ready and lock check, suite cell, capability | P |
| T4 | Copilot: the same | T3, the turn cap in the umbrella |
| T5 | `cmd`: spec reviewer branch, routed folder turn, refusal text | T2 |
| T6 | Desktop prompts and generated copies | T3 (the capability value) |
| T7 | Docs, guide, inventory; one live run | T3–T6 |
| T8 | agy: the lifetime probe, then the same as T3 with the same tests, on `wt/harness-agy` after it takes the umbrella (step 1b of the agy plan) | T7 merged |

T3 adds the capability value and the check in `acpkit`; T4 uses them. T5 can run in parallel with T3 and T4. A harness is switched on in the umbrella only together with T5 and T6: the whole branch merges at once, never a part of it.

T1–T7 merge into the umbrella first. **#3712 is done only after T8**, when all three harnesses have the tools.

**Lifetime probe (P; for agy, the first step of T8).** Nothing recorded so far shows how long a CLI keeps an MCP server alive. So before the wiring, one short turn per CLI (on Copilot it uses the owner's sign-in and quota) runs with the T2 server mounted: one `folder_read`, then an answer of about a page. The lock is checked when the end of the turn is reported.

| Outcome | What follows |
|---|---|
| The server is alive | The check stands; go on |
| The CLI has ended the server, in order or by a kill | The check would fail good turns. The wiring of this harness stops, and the check is changed in this spec first |
| The CLI is not signed in | This harness's wiring waits; the other one goes on |

A CLI that stops an idle server only in much longer turns would pass this probe. Then such a turn fails with Retry; it is never reported as good.

**Live run (T7 for OpenCode and Copilot, T8 for agy).** One folder question on each CLI, on a throw-away repository with a link leading out and an ignored file. Captures are redacted before they become fixtures.

| Outcome | What follows |
|---|---|
| A real file is quoted, both forbidden files are refused, a 16 KB result arrives whole | The harness is switched on |
| The CLI cuts the result | The limit goes down to what arrives whole on every CLI, the tests follow, the run is repeated |
| A forbidden file is returned | No merge until the cause is fixed |
| The CLI is not signed in, or the run cannot be done | The code merges, but this harness's row stays `read_folder: none`, so nothing changes for the owner; the task stays open |

**Outcome (2026-12-27).** Copilot: the first run cut a 40 KB result, the limit went down to 16 KB, the second run passed; it is switched on. OpenCode: not signed in on the test machine, so its turns stopped before any request. Its code merges with `read_folder: none`, and #3712 stays open for the run.

**Docs (T7).** Feature notes `code-navigation.md`, `spec-review.md`, `model-provider-registry.md`, `diff-reviewer.md`, `ask-explain-chat.md`, `session-decisions.md`, `adding-a-harness.md` and the README summaries. Guide pages that name "Claude or Codex" for reading code: `branch-reviewer.md` (it says OpenCode and Copilot cannot read files), `spec-review.md`, `asks.md`, `ai-chat.md`; the other pages that mention the pair are checked and changed only where they speak of reading code.

## Out of scope

- Changes to Claude's or Codex's folder turns, or a folder for Ollama.
- The harness's own file and shell tools, and any tool that writes.
- Write tools, proposals or Quick Connections beside a folder (P4).
- Session agents in the workbench terminal: they use their own tools.
