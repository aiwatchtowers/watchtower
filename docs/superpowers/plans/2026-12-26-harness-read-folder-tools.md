# Shared folder tools (`watchtower mcp --read-folder`) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** OpenCode, GitHub Copilot CLI and Antigravity CLI can read the code of one folder through our own read-only tools `folder_list`, `folder_search` and `folder_read`.

**Architecture:** A new package `internal/foldertools` answers the three tools from one `os.Root`, with the file set of a new strict mode of `internal/codewalk`. `watchtower mcp --read-folder` mounts them, alone or beside the read-only Watchtower tools, and holds a lock on its ready file while it lives. Each harness module mounts that server on a folder turn, and the turn is good only if the server is still alive at its end.

**Tech Stack:** Go 1.26 (`os.Root`, `flock`), `modelcontextprotocol/go-sdk` v1.6.1, `internal/harness/acpkit`, SwiftUI Desktop (prompts only).

**Spec:** `docs/superpowers/specs/2026-12-26-harness-read-folder-tools-design.md` (approved, ask #3189). Target #3712, branch `feature/harness-read-folder` from `feature/harness-modules`.

## Global Constraints

- The tools write nothing. Read-only annotations, closed schemas (unknown argument = error), paths relative to the folder with `/`.
- Limits: list page ≤ 500; search `context` 0–5 (default 0), `max` 1–200 (default 50); read `lines` 1–2000 (default 2000); one result ≤ 16 KB (16 × 1024 bytes of the final text); a line over 2,000 characters is cut and marked; a file is regular, ≤ 5 MB, no NUL in its first 8 KB.
- Error texts, verbatim: "outside the folder"; "the folder was moved or replaced"; "the file changed while it was read; try again"; "git could not list this folder"; "this folder is ignored by its git repository, so its files are not shown".
- Claude's and Codex's folder turns do not change (D3, D4). `watchtower code search` does not change: its existing tests stay unedited.
- No branch on a harness name outside its module: consumers ask the capability (LLMTRANSPORT-01).
- No new Go dependency, no migration.
- Public repository: no real ids, domains, names or local absolute paths; captures are redacted before they become fixtures.
- An implementer runs only the inner loop named in its task, plus `make lint-diff`. Guard tests are never weakened; the spec's table "Existing guard tests" says which expected values may change.
- A test that starts a process kills its process group and waits for it in `t.Cleanup`. No `pkill` by pattern. Test repositories need `gittest.DisableBackgroundGit()` in the package's `TestMain`.
- Commits end with `Co-Authored-By: Claude Opus 5.6 <noreply@anthropic.com>`.

## Review Focus

1. **Another spelling of a forbidden path** on a case-insensitive disk (`LOCAL.ENV`, `.GIT/config`): refused, in a repository and outside one. → T1
2. **A file in a nested repository or submodule**: not listed, so not readable either, even though `git check-ignore` calls it "not ignored". → T1
3. **File names with special characters** (`w[1]/a*.txt`, spaces, `é.txt`): each is listed once, and its listed path reads exactly that file. → T1, T2
4. **Unusual text**: empty file, no final newline, CRLF, `from_line` past the end, invalid UTF-8, and `<`, `>`, `&` in code, which must arrive as written and not as `\u003c`. → T2
5. **The folder is named through a link or is a subfolder of a repository**: works as the real folder does, and lists only what is under it. → T1, T3

## Choices the spec leaves open

- **Set membership.** The spec's step 2 names `git check-ignore`. The plan asks `git ls-files --cached --others --exclude-standard -z -- ':(literal)<path>'` for the one resolved path. It gives the same answer as the list by construction and also closes Review Focus 1 and 2. `check-ignore` stays for the question "is the folder itself ignored".
- **Code of a submodule or a nested repository is not shown.** `git ls-files` of the outer repository does not list it, and listing it would mean a second git and a second set of ignore rules per call. The refusal names the reason, and the guide says it (T8). The owner can open the chat on the submodule's own folder.
- **Search source.** The spec gives `codesearch.Options` a `Keep` filter and an opener. The plan gives it `Files` (the sequence to search, already filtered) and `Read` (the opener). With `Keep` alone the search would still start from the non-strict list, which falls back to a directory walk. T1 corrects that line of the spec.
- **Links in the list.** Strict mode never lists a path through a link. An allowed target is listed under its own name anyway; any other target must not be shown.
- **A folder turn never uses a kept session** (OpenCode `KeepSession`): the ready file is per call, so each folder turn is one process. The cost is one CLI start per answer. The liveness check needs it: with a kept process a server that died and came back between turns would look good.
- **T5 waits for T3**, not only for T2: its tests need one real provider with the new capability.

## File map

| File | Responsibility |
|---|---|
| `internal/codewalk/strict.go` | strict list, strict resolve, open through the root |
| `internal/codesearch/search.go` | optional `Files` and `Read` |
| `internal/foldertools/folder.go` | the opened folder, its checks, the secret list |
| `internal/foldertools/list.go`, `search.go`, `read.go` | one tool each: arguments, result, limits |
| `internal/foldertools/register.go` | tool definitions on an SDK server |
| `internal/mcp/folder.go` | `WithFolder`, `NewFolderServer`, `WithReadyLock` |
| `cmd/mcp_folder.go` | flags, refusals, the folder-only run |
| `internal/harness/acpkit/toolserver.go` | is the tool server there and alive |

## Order and lanes

T1 → T2 → T3 → P → T4 → (T5 and T6 in parallel, each in its own worktree) → T7 → T8 → gate and merge → T9.

**If one CLI has to wait** (probe P: not signed in, or its server ends early), the other one goes first and takes the shared part:

| Waits | Order after P | T5 and T6 use as their real provider |
|---|---|---|
| nobody | T4, then T5 and T6, T7, T8 | OpenCode |
| OpenCode | T7 with the shared part of T4 (`acpkit/toolserver.go`, `fakecli`, the suite cell, the comments in `llmclient`), then T5 and T6, T8 for Copilot | Copilot |
| Copilot | T4, then T5 and T6, T8 for OpenCode | OpenCode |
| both | stop after P; T4–T8 are `blocked`, T1–T3 stay on the branch | none |

T7 needs Copilot's turn cap in the umbrella in every row; in row 2 the work waits for it. The gate and the merge go on with the CLI that is ready. The one that waits keeps `none`, its own task stays open, and it comes later as a second small merge with its own T8 run.

Numbers of the spec: its T2 is T2 + T3 here, its T3 is T4, T5 is T5, T6 is T6, T4 is T7, T7 is T8, T8 is T9.

---

### Task T1: Strict file set in `codewalk`, source and opener in `codesearch`

**Weight:** hard · **Depends on:** none

**Files:**
- Create: `internal/codewalk/strict.go`, `internal/codewalk/strict_test.go`
- Modify: `internal/codesearch/search.go` (`Options`, `feed`, `scanner.file`), the "Search filter" line of the spec
- Test: `internal/codesearch/source_test.go` (new; `search_test.go` stays unedited)

**Interfaces — Produces:**

```go
package codewalk

var (
	ErrOutside       = errors.New("outside the folder")
	ErrGit           = errors.New("git could not list this folder")
	ErrFolderIgnored = errors.New("this folder is ignored by its git repository, so its files are not shown")
	ErrNotListed     = errors.New("not one of the folder's files: it is hidden, ignored by git, or in another repository")
)

// StrictFiles is Files with no fallback: ErrGit or ErrFolderIgnored ends it.
// It lists no path through a link and no hidden name. Checks go through root.
func StrictFiles(ctx context.Context, root *os.Root) iter.Seq2[File, error]

// StrictResolve is the listed file that rel names, links resolved: its real
// path relative to root, with "/". Errors: ErrOutside, ErrNotListed, ErrGit,
// ErrFolderIgnored, fs.ErrNotExist.
func StrictResolve(ctx context.Context, root *os.Root, rel string) (string, error)

// OpenText opens rel through root without blocking and checks the open
// handle: regular, at most MaxSearchBytes, no NUL in the first 8 KB, else
// ErrSkipped. The handle stands at offset 0.
func OpenText(root *os.Root, rel string) (*os.File, fs.FileInfo, error)
```

```go
package codesearch
// added to Options; nil keeps today's behaviour
Files iter.Seq2[codewalk.File, error]     // searched in place of codewalk.Files
Read  func(rel string) ([]byte, error)    // used in place of os.ReadFile
```

- [ ] **Step 1: Write the failing tests** in `strict_test.go`, with real repositories (`t.TempDir`, `git init`) and the package's git stub pattern (`files(ctx, root, locateGit)`; give the strict functions the same unexported seam):

| Test | Asserts |
|---|---|
| `TestStrictFiles_WhatGitCanAnswer` | one case per row of the spec's table: no repository → walk without hidden names; git missing and git exit 128 → `ErrGit`, zero files; ignored folder → `ErrFolderIgnored`; empty repository → no files, no error; ignored folder with one tracked file → only that file |
| `TestStrictFiles_NoLinksNoHiddenNames` | a link to a listed file, to an ignored file and out of the folder: none listed; a tracked `node_modules/x.js` is not listed |
| `TestStrictFiles_SubfolderAndLinkedRoot` | root = a subfolder of a repository, and the same root named through a link: the same list, only files under it |
| `TestStrictResolve` | `../x`, `/etc/hosts`, `.`, a link leading out → `ErrOutside`; ignored, untracked in an ignored folder, `.git/config`, a link to each → `ErrNotListed`; a link to `src/a.txt` → `"src/a.txt"`; missing → `fs.ErrNotExist`; `w[1]/a*.txt`, `a b.txt`, `é.txt` → themselves |
| `TestStrictResolve_OtherSpellingIsRefused` | `LOCAL.ENV`, `.GIT/config`, `Node_Modules/x.js`, in a repository and without one: an error, whatever the disk's case rule |
| `TestStrictResolve_NestedRepository` | a file in an untracked nested repository and in a submodule → `ErrNotListed` |
| `TestStrictAgree` | on one mixed tree: `StrictResolve(p) == p` for each path of `StrictFiles`, and an error for every other path on disk that is not a link |
| `TestStrictFiles_CancelStopsGit` | a git stub that hangs: after a cancel the call returns `context.Canceled` within 2 s and the child is gone |
| `TestOpenText` | named pipe → `ErrSkipped` within 2 s; 5 MB passes, 5 MB + 1 → `ErrSkipped`; NUL at byte 8191 → `ErrSkipped`; a folder component swapped for a link leading out → an error, never the outside text |

In `source_test.go`: `TestRun_FilesAndRead` (only the given files are searched, `Read` gets each `rel`, a `Read` error skips that file) and `TestRun_FilesErrorStops` (the error is returned).

- [ ] **Step 2: Run them, expect a compile failure:** `go test ./internal/codewalk ./internal/codesearch`
- [ ] **Step 3: Implement.** Reuse `gitListFiles`, `gitCheckIgnore`, `walkNames`. Membership of one path: the `ls-files` call under "Choices", run from the root; exactly the path itself in the output means listed. Hidden components are compared with `strings.EqualFold`. Every git command of the package gets `WaitDelay` = 1 s, so a cancelled one returns even if something still holds its output; it stays in the caller's process group, which the harness kills whole. `codesearch`: use `Files` and `Read` when set.
- [ ] **Step 4: Run, expect PASS,** existing tests of both packages unedited: `go test ./internal/codewalk ./internal/codesearch ./internal/codeindex/...`; `make lint-diff`.
- [ ] **Step 5: Correct the spec's "Search filter" line** as under "Choices", and commit: `feat(codewalk): strict file set that never falls back past git`.

---

### Task T2: `internal/foldertools`

**Weight:** hard · **Depends on:** T1

**Files:**
- Create: `internal/foldertools/{folder,list,search,read,register}.go`, one `_test.go` for each, `testmain_test.go`

**Interfaces:**
- Consumes: T1.
- Produces:

```go
package foldertools

const (
	ToolList, ToolSearch, ToolRead = "folder_list", "folder_search", "folder_read"
	MaxResultBytes = 16 << 10
	MaxLineChars   = 2000
)

// Open opens the folder for the life of the server. path must be absolute
// and an existing folder.
func Open(path string) (*Folder, error)
func (f *Folder) Close() error
// Register adds the three tools to s.
func (f *Folder) Register(s *mcpsdk.Server)

func (f *Folder) list(ctx context.Context, a listArgs) (listResult, error)
func (f *Folder) search(ctx context.Context, a searchArgs) (searchResult, error)
func (f *Folder) read(ctx context.Context, a readArgs) (readResult, error)
```

JSON names of arguments and results are those of the spec's "Tools" table.

- [ ] **Step 1: Write the failing tests:**

| Test | Asserts |
|---|---|
| `TestOpen_Refuses` | `""`, a relative path, a missing folder, a file |
| `TestFolderTools01_ForbiddenFiles` | one table over the three tools: ignored, hidden, secret, outside, and a link to each. List and search never show the path or its text; read is refused with its reason. The secret list is injected (`Folder.secrets`), never the real home |
| `TestFolderTools01_FolderReplaced` | rename the folder and put another in its place: each tool fails with "the folder was moved or replaced" and returns no byte of the new folder |
| `TestRead_SwapBetweenCheckAndOpen` | hook `Folder.afterResolve` swaps a folder component for a link leading out, then the file for another one: an error or "the file changed while it was read; try again", never the outside text |
| `TestRead_Pages` | a 4,500-line file: following `next_line` returns every line once; `total_lines` 4500 |
| `TestRead_Text` | empty file (`total_lines` 0, empty text); no final newline; CRLF; `from_line` past the end → an error that names `total_lines`; invalid UTF-8 → valid JSON; `<a & b>` is in the raw result as written |
| `TestRead_LongLine` | 2,000 characters whole, 2,001 cut and marked, counted in characters (use `é`) |
| `TestList_Pages` | 1,001 files: pages 500, 500, 1; each once; sorted; no `next_after` on the last |
| `TestList_Match` | `*.go` on names; `src/**/*.go` also matches `src/a.go`; `under` alone and with `match`; a bad glob and an `under` outside the folder are errors; a missing `under` is an error |
| `TestSearch` | sorted by path and line; `max` + 1 matches → `truncated`; `context`; `regex`, `case`, `word`; an empty query and a bad regex are errors |
| `TestResultSize` | for each tool, a result at 16 KB whole and one over cut at a whole item or line, with `next_after`, `truncated` or `next_line`; the size is that of the final text, escapes included |
| `TestRegister` | exactly three tools, `ReadOnlyHint` true, an unknown argument is refused, `folder_search`'s description says that a truncated result is "some matches" |

- [ ] **Step 2: Run, expect a compile failure:** `go test ./internal/foldertools`
- [ ] **Step 3: Implement.** Every call starts with `os.SameFile` of the path and the opened root. `read` follows the spec's four steps: `StrictResolve` and `chatsandbox.MatchSecret`; `OpenText`; both again and `os.SameFile`. The secret list is `WithAliases(ExpandSecrets(homes), homes, folder)` with `homes = AccountHomes()`; both spellings of the path are asked. The glob is matched by path segment with `path.Match`, `**` = zero or more segments. JSON goes through an encoder with `SetEscapeHTML(false)`. A tool failure is an error result, not a protocol error.
- [ ] **Step 4: Run, expect PASS:** `go test ./internal/foldertools ./internal/harness ./internal/llmusage`; once at the end `go test -race ./internal/foldertools`; `make lint-diff`.
- [ ] **Step 5: Commit:** `feat(foldertools): list, search and read one folder`.

---

### Task T3: `mcp --read-folder`, both forms, and the lock

**Weight:** hard · **Depends on:** T2

**Files:**
- Create: `internal/mcp/folder.go`, `internal/mcp/folder_test.go`, `cmd/mcp_folder.go`, `cmd/mcp_folder_test.go`
- Modify: `internal/mcp/server.go` (fields, `NewServer`), `internal/mcp/serve.go` (`markReady`, `waitsForOwner`, the comment of `ServeStdio`, lock release on return), `cmd/mcp.go` (`mcpPreRun`, `init`, `runMCP`), `internal/providers/caps/caps.go`

**Interfaces — Produces:**

```go
package mcp
func WithFolder(f *foldertools.Folder) ServerOption // the tools beside the server's own
func WithReadyLock() ServerOption                   // shared flock on the ready file for life
func NewFolderServer(f *foldertools.Folder, opts ...ServerOption) *Server // the folder tools alone

package caps
const ReadFolderFolderTools = "folder_tools" // no row has it before T4
```

Command line: `mcp --read-folder <abs> [--db-path P] [--ready-file F]` and `mcp --read-folder <abs> --folder-only [--ready-file F]`.

- [ ] **Step 1: Write the failing tests:**

| Test | Asserts |
|---|---|
| `TestMCPFolder_RefusesEveryOtherFlag` | walks `mcpCmd`'s `LocalNonPersistentFlags()`: each flag not on the short list is refused by name, `--browser` included, in both forms; `--db-path` is refused with `--folder-only`; `--folder-only` alone is refused |
| `TestMCPFolder_BadFolder` | subprocess: `--read-folder ""`, relative, missing, a file → non-zero exit, one stderr line, empty stdout |
| `TestMCPFolder_FolderOnlyNeedsNothing` | subprocess with a broken config file and no database: `initialize`, `tools/list` = the three tools, `folder_read` works, no database file was created |
| `TestMCPFolder_ToolLists` | without the flag no `folder_*` tool; with it, today's read-only list plus exactly three |
| `TestMCPFolder_NotInReadBudget` | with the budget used up, a Watchtower read is refused and `folder_read` still answers |
| `TestReadyLock` | subprocess: no file before `initialized`; then `fsutil.ProbeLockFile` = held; free after closed stdin, after SIGTERM and after SIGKILL; two servers on one file: held until both ended; without `WithReadyLock` never held |
| `TestServe_FolderCallEndsWithClient` | in `internal/mcp`, beside the existing tests of `serve`: a running folder call is cancelled when stdin ends, when the server is told to stop, and when the client cancels that call; a running call of a write tool still goes on to its end after stdin ends (the existing tests stay unedited) |
| `TestMCPFolder_ClosedStdinStopsSearch` | subprocess with a git stub that hangs (`exec sleep`): closing stdin during `folder_search` ends the server and the git child within 3 s, and the ready file's lock is free |

- [ ] **Step 2: Run, expect failures:** `go test ./internal/mcp -run 'Ready|Folder|Serve'` and `go test ./cmd -run 'TestMCPFolder|TestReadyLock'`
- [ ] **Step 3: Implement the cancellation in `serve.go`.** Today a call runs on after the client leaves, unless its tool waits for the owner; `stopGrace` counts only after a stop signal, so a hung git would keep the server and its lock alive for ever. `waitsForOwner` becomes `endsWithClient`: true for a `WaitsForOwner` tool and for the three folder tool names when a folder is mounted, false without a registry otherwise. These calls take the branch that ends with `reading`. They write nothing, so nothing is left unrecorded. T1's `WaitDelay` bounds the wait for git.
- [ ] **Step 4: Implement the rest.** `markReady` creates the file (`O_EXCL`, an existing one is fine), then takes `fsutil.LockFileSharedNoFollow`; a lock that fails is one stderr line and the client's check fails the turn. The flag check copies `checkMCPConnectFlags`; persistent root flags are not `mcp`'s own and are not judged. The folder-only branch sits beside `--connect`, before the config, and `mcpPreRun` skips `ensureSchemaFormat` for it. The folder is opened before the server starts.
- [ ] **Step 5: Run, expect PASS:** `go test ./internal/mcp ./internal/connectmcp ./internal/tools ./internal/providers/... ./internal/harness ./internal/llmusage`, `go test ./cmd -run 'MCP|Mcp|Agent02|ReadyLock'`; `make lint-diff`.
- [ ] **Step 6: Commit:** `feat(mcp): --read-folder serves the folder tools, alone or beside the read-only ones`.

---

### Task P: Lifetime probe on the real OpenCode and Copilot

**Weight:** hard · **Depends on:** T3 · **Run by the controller**, never by a subagent.

**Files:**
- Create: `internal/harness/acpkit/acpkittest/folderlive.go` (shared: builds the CLI, makes the throw-away repository, probes the lock), `internal/harness/opencode/folderlive_test.go`, `internal/harness/copilot/folderlive_test.go` (each uses its module's own unexported launch code), `internal/harness/acpkit/testdata/folderlive/FINDINGS.md`

- [ ] **Step 1: Write `TestFolderLive_ServerLifetime`** in both modules. It is skipped unless `WATCHTOWER_LIVE_FOLDER` is the module's id. It builds the CLI into a temporary folder and starts the harness through `acpkit.Start` with the launch flags its module uses, in a private home. It mounts `mcp --read-folder <throw-away repo> --folder-only --ready-file F`, asks for one `folder_read` and an answer of about a page, and probes the lock when `Prompt` returns, before `Close`. It logs: file exists, lock held, number of servers started, seconds.
- [ ] **Step 2: Run once per CLI:** `WATCHTOWER_LIVE_FOLDER=opencode go test ./internal/harness/opencode -run TestFolderLive_ServerLifetime -v`, then the same for `copilot`. OpenCode runs signed out on its free model; Copilot uses the owner's sign-in and quota, as the spec says.
- [ ] **Step 3: Act on the result:**

| Result | Next |
|---|---|
| held | go on with that harness |
| not held | that harness waits; change the check in the spec first and file the spec for review again; the other goes on |
| not signed in | that harness waits; the other goes on, in the order of the table under "Order and lanes" |

- [ ] **Step 4: Write `FINDINGS.md`** (versions, the logged values; no paths, ids or names) and commit: `test(harness): how long OpenCode and Copilot keep an MCP server`.

---

### Task T4: OpenCode folder turn and the shared live-server check

**Weight:** hard · **Depends on:** P

**Files:**
- Create: `internal/harness/acpkit/toolserver.go`, `internal/harness/acpkit/toolserver_test.go`, `internal/harness/opencode/folder_test.go`
- Modify: `internal/harness/opencode/{chat,llm,clients,module,conformance,failure}.go`, `internal/harness/llmclient/llmclient.go` (comments of `NoMCP` and `ReadFolder`), `internal/transporttest/{opencode_llm_test,adapters_test,scenarios_test}.go`, `internal/transporttest/fakecli/main.go`, `internal/providers/capabilities_test.go`, `WatchtowerDesktop/Tests/Core/ProviderCapabilitiesTests.swift` (`testDecodesGoFixture`), goldens

**Interfaces — Produces:**

```go
package acpkit
var (
	ErrToolsNotStarted = errors.New("tools_not_started") // no ready file
	ErrToolsStopped    = errors.New("tools_stopped")     // no server holds its lock
)
// ToolServerAlive says whether the server that made readyFile still lives.
func ToolServerAlive(readyFile string) error

package opencode
func (c *Client) SetReadFolder(folder string)
```

- [ ] **Step 1: Write the failing tests:**

| Test | Asserts |
|---|---|
| `TestToolServerAlive` | with real lock holders in subprocesses: alive → nil; no file → `ErrToolsNotStarted`; ended in order and killed → `ErrToolsStopped`; two with one ended → nil; both ended → `ErrToolsStopped` |
| `TestOpencodeFolder_OneServerEntry` | both forms, from `NewQuerier` and `NewAgentClient`: exactly one MCP entry, arguments as in T3's command line; with `NoMCP` there is no `--db-path`; the ready file is in the call's private folder; the process starts there and not in the read folder |
| `TestOpencodeFolder_NoGateNoKeep` | a gate set on the client is not used; two turns after `KeepSession` start two processes |
| `TestOpencodeFolder_ToolsMustLiveToTheEnd` | fake CLI: no ready file → `transport`, "Watchtower's tools did not start in OpenCode"; lock released before the end → `transport`, "Watchtower's tools stopped during the answer"; both although the answer has text; one failed tool call with a live server → the answer is good |
| `TestOpencodeFolder_FirstFailureWins` | a turn that already failed (quota, cancel, turn cap) keeps that failure |
| `llm/stream/read-folder` in the suite | completed, no longer a declared gap |

- [ ] **Step 2: Run, expect failures:** `go test ./internal/harness/acpkit ./internal/harness/opencode -run 'ToolServer|Folder'`
- [ ] **Step 3: Implement.** `ToolServerAlive` = `os.Stat`, then `fsutil.ProbeLockFile`. The check runs where the end of the turn is reported, before `agent.end`, and only for a folder turn without another failure. Both failures are typed `providers.Transport`, so Retry is offered. `fakecli` holds a shared lock on the ready file it already creates; two scenario switches leave the file out or release the lock early. `readFolderRefusal` stays for clients without `SetReadFolder`.
- [ ] **Step 4: Switch the row** (`module.go`: `ReadFolder: caps.ReadFolderFolderTools`), remove the declared gap, regenerate: `make gen-agents`, `go test ./internal/transporttest ./internal/harness/opencode ./internal/chatengine -update` (each package's own flag), and in `cmd` the tests of `agents_registry_test.go` and `ai_models_test.go`, which own `agents_v1.golden.json` and `ai_models_capabilities.json`. Expected: `git diff` of goldens shows only `read_folder` and read-folder cells of OpenCode. `testDecodesGoFixture` reads the regenerated fixture and says today that OpenCode reads no folder: change that one assertion to `readFolder == "folder_tools"` in the same commit; its other assertions stay.
- [ ] **Step 5: Run, expect PASS:** `go test ./internal/harness/... ./internal/transporttest ./internal/providers/... ./internal/chatengine ./internal/sessionagent`; `make gen-interface-check`; `make test-swift FILTER='ProviderCapabilitiesTests|AIModelCatalogTests'`; `make kit-test FILTER=Capabilit`; `make lint-diff`.
- [ ] **Step 6: Commit:** `feat(opencode): folder turns through Watchtower's own tools`.

---

### Task T5: `cmd` — reviewer, routed turn, refusal text

**Weight:** hard · **Depends on:** T4 (T7 when OpenCode waits, see "Order and lanes") · may run beside T6

**Files:**
- Modify: `cmd/transport_wiring.go` (`specReviewReadFolder`), `cmd/workbench_spec_review.go` (comments), `cmd/ai.go` (the refusal that names the providers), `cmd/generator.go` only if a test shows a gap
- Test: `cmd/workbench_spec_review_test.go`, `cmd/ai_read_folder_test.go`

"The provider that is ready" in the tests below is OpenCode, or Copilot when OpenCode waits. Tests take it from the registry by its `folder_tools` capability where they can, so T7 and T9 only add a row.

**Interfaces:**
- Consumes: `caps.ReadFolderFolderTools`; `llmclient.Options{ReadFolder, NoMCP, Model, MaxTurns}`; the module's `NewAgentClient`.
- Produces: `func specReviewModuleClient(cfg *config.Config, model, folder string) (ai.Provider, func(), error)`.

- [ ] **Step 1: Write the failing tests:**

| Test | Asserts |
|---|---|
| `TestSpecReviewModuleClient` | table over every provider whose capability is `folder_tools`: the module gets the folder, `NoMCP`, the model and `MaxTurns` = `specreview.MaxTurns` (40); the cleanup function runs, also after an error |
| `TestSpecReview01_RunWritesOnlyItsRow`, `TestSpecReviewCLIAgent_EmptyFolderRefused` | extended with the provider that is ready; their existing assertions stay |
| `TestSpecReview_ToolsStoppedMarksFailed` | a reviewer whose tool server died marks the run failed, never done |
| `TestAIQuery_ReadFolderToolsChatRoutedToFolderToolsDropsTheTools` | a turn with `--tools chat` and a folder, moved to the provider that is ready: folder and read-only server mounted, no chat tools, the note of `toolsDroppedNote` shown once |
| `TestAIQueryReadFolder_FolderToolsRefusesToolsChat` | direct `--tools chat` with a folder, for every provider whose capability is `folder_tools`: usage error, no process started |
| `TestAIQuery_ReadFolderWithoutFileToolsIsRefused` | only the names in the expected text change; Ollama is still refused with no model call |

- [ ] **Step 2: Run, expect failures:** `go test ./cmd -run 'SpecReview|ReadFolder'`
- [ ] **Step 3: Implement.** Order in `specReviewReadFolder`: the unwired check, then the capability branch, then Codex and Claude as today. The error label is `<provider id> reviewer`. The refusal text lists the providers whose `ReadsFolder()` is true, from the registry and not typed in.
- [ ] **Step 4: Run, expect PASS:** the same command, plus `go test ./cmd -run 'HARNESS02|LLMTRANSPORT01|Routed'` and `go test ./internal/specreview ./internal/harness ./internal/llmusage`; `make lint-diff`.
- [ ] **Step 5: Commit:** `feat(cmd): spec reviewer and routed folder turns on folder_tools providers`.

---

### Task T6: Desktop prompts

**Weight:** mechanical · **Depends on:** T4 (T7 when OpenCode waits) · may run beside T5

**Files:**
- Modify: `WatchtowerDesktop/Sources/Services/ChatSurfaces/CodeQuestionSurface.swift` (`readingInstructions`), `WatchtowerDesktop/Sources/WatchtowerCore/Services/Review/ReviewerSurface.swift` (`Reader`, `branchTipNote`, `systemPrompt`), and `ReviewerCenter.swift` where it switches on the reader
- Test: `CodeQuestionSurfaceTests`, `Core/ReviewerSurfaceTests`, `Core/ProviderCapabilitiesTests`, `AskExplainSurfaceTests`, `SessionDecisionDiscussSurfaceTests`, `SpecReviewThreadSurfaceTests`

**Interfaces — Consumes:** the value `"folder_tools"`. **Produces:** `ReviewerSurface.Reader.folderTools`.

- [ ] **Step 1: Write the failing tests.** For each `read_folder` value (`tools`, `shell_sandbox`, `folder_tools`, `none`): the prompt names that provider's tools and no others. For `folder_tools` it contains `folder_list`, `folder_search`, `folder_read` and says that paths are relative to the folder, and does not contain "Grep". For each of the five chats on a `folder_tools` provider without a chat gate: the folder option is set and `turnToolMode` is nil. The texts for `tools`, `shell_sandbox` and `none` are unchanged.
- [ ] **Step 2: Run, expect failures:** `make test-swift FILTER='CodeQuestionSurfaceTests|ReviewerSurfaceTests|ProviderCapabilitiesTests|AskExplainSurfaceTests|SessionDecisionDiscussSurfaceTests|SpecReviewThreadSurfaceTests'`
- [ ] **Step 3: Implement** the third case in both places, with one shared sentence: "Read the code with folder_list, folder_search and folder_read; paths are relative to the folder."
- [ ] **Step 4: Run the same command, expect PASS;** `make lint-diff` and the Desktop lint.
- [ ] **Step 5: Commit:** `feat(desktop): prompts name the folder tools`.

---

### Task T7: Copilot folder turn

**Weight:** hard · **Depends on:** T4, T5, T6 (only P when OpenCode waits), and `wt/copilot-turn-cap` merged into `feature/harness-modules` (session 593 sends the merge commit). First step: merge the umbrella into this branch.

**Files:**
- Create: `internal/harness/copilot/folder_test.go`
- Modify: `internal/harness/copilot/{llm,clients,tool_watch,module}.go`, `internal/transporttest/copilot_test.go`, `internal/providers/capabilities_test.go`, `WatchtowerDesktop/Tests/Core/ProviderCapabilitiesTests.swift` (`testDecodesGoFixture`), goldens, the provider tables of T5's tests where they list ids

**Interfaces:** Consumes `acpkit.ToolServerAlive`, `ErrToolsNotStarted`, `ErrToolsStopped`. Produces `func (c *copilot.Client) SetReadFolder(folder string)`.

- [ ] **Step 1: Write the failing tests:** `TestCopilotFolder_OneServerEntry`, `TestCopilotFolder_ToolsMustLiveToTheEnd`, `TestCopilotFolder_FirstFailureWins`, with the assertions of their OpenCode twins in T4 and the name "Copilot" in the texts; the permission arguments are the same as without a folder; `NewAgentClient` with a folder keeps the turn cap; the suite's `llm/stream/read-folder` is completed.
- [ ] **Step 2: Run, expect failures:** `go test ./internal/harness/copilot -run Folder`
- [ ] **Step 3: Implement.** The turn's existing ready-file check becomes `ToolServerAlive` on a folder turn; without a folder it stays "the file exists". `copilot.ErrToolsNotStarted` becomes the one of `acpkit`.
- [ ] **Step 4: Switch the row,** remove the declared gap, regenerate and check the goldens as in T4 step 4, for Copilot, its line in `testDecodesGoFixture` included.
- [ ] **Step 5: Run, expect PASS:** T4 step 5's commands, the Swift ones included, plus `go test ./cmd -run 'SpecReview|ReadFolder'`; `make lint-diff`.
- [ ] **Step 6: Commit:** `feat(copilot): folder turns through Watchtower's own tools`.

---

### Task T8: Live run, documents, inventory

**Weight:** hard (the live run is the controller's; the documents may go to an implementer) · **Depends on:** T5, T6, T7

**Files:**
- Modify: both `folderlive_test.go`, `acpkittest/folderlive.go`, `FINDINGS.md`; `docs/inventory/llm-transport.md`; `docs/inventory/agent-actions.md`; the feature notes and guide pages listed under "Docs (T7)" in the spec, and `docs/features/README.md`

- [ ] **Step 1: Add `TestFolderLive_Turn`** behind the same variable, through the real module client: a throw-away repository with a link leading out, an ignored file and a file whose first page is 16 KB with four markers over the page (first line, middle, near the end, last line). The model is asked to read all three. It asserts: all four markers are quoted; neither forbidden text is in the answer or in the tool results.
- [ ] **Step 2: Run it once per CLI** and act on the spec's table "Live run": good → stays on; result cut → lower `MaxResultBytes`, adapt the tests, run again; forbidden file returned → no merge; not signed in → set that row back to `none`, regenerate, the task stays open.
- [ ] **Step 3: Write the inventory entry** `LLMTRANSPORT-02` (or the next free number): "The folder tools read only listed files inside the one folder, write nothing, and a folder turn that did not have them to its end fails." Its guards: `TestFolderTools01_ForbiddenFiles`, `TestFolderTools01_FolderReplaced`, `TestMCPFolder_RefusesEveryOtherFlag`, `TestToolServerAlive`. Add one sentence to READ-01 (`docs/inventory/agent-actions.md`): the folder tools are not counted.
- [ ] **Step 4: Update the notes and the guide,** following `docs/guide/WRITING.md`. P4's loss is said on the pages of the three chats; the submodule limit where the guide says what these agents can read.
- [ ] **Step 5: Check:** `go test ./docs/guide/ ./internal/kb/ ./internal/chat/ ./internal/learn/ ./internal/connectplay/` (CI's Guide Check), `scripts/leak-check.sh feature/harness-modules..HEAD`. Commit: `docs: folder tools for OpenCode and Copilot`.

---

### Gate and merge into the umbrella (controller)

- [ ] Whole-branch review by a Claude reviewer and `codex-review` on the same range; findings handled together until both have none that block.
- [ ] Merge `feature/harness-modules` into the branch, then run every job of `.github/workflows/*.yml` once by its own command: `make test`, `make test-swift`, `make lint-all`, the race shards, the Linux build, Guide Check, Deck Plugin, Leak Check, the code index jobs, and `make mobile-test` (`agent_capabilities.json` is a Kit resource). Independent jobs run at the same time only as far as the machine carries it. Red = no merge; a job that cannot run here is named in the report.
- [ ] Merge the whole branch locally into `feature/harness-modules`. #3712 stays open for T9 and for a CLI that still waits.

---

### Task T9: agy

**Weight:** hard · **Depends on:** the merge above; branch `wt/harness-agy`, after it takes the umbrella

**Files:**
- Modify: `internal/harness/agy/{chat,llm,clients,module,conformance}.go`, goldens, `internal/providers/capabilities_test.go`, `ProviderCapabilitiesTests.swift`; agy's spec (row "read folder") and step 1b of its plan: both take the decision of ask #3180
- Create: `internal/harness/agy/folder_test.go`, `internal/harness/agy/folderlive_test.go`

**Interfaces:** Consumes the same as T7. Produces `func (c *agy.Client) SetReadFolder(folder string)`.

- [ ] **Step 1: Add agy's `TestFolderLive_ServerLifetime` and run it** with `WATCHTOWER_LIVE_FOLDER=agy` (controller; `--agent watchtower-text` in the private root). Act on the table of task P.
- [ ] **Step 2: Write the failing tests** `TestAgyFolder_OneServerEntry`, `TestAgyFolder_ToolsMustLiveToTheEnd`, `TestAgyFolder_FirstFailureWins` (as in T4), and `TestAgyFolder_GuardPassesOnlyOurTools`: the three tools pass `ownCall`, agy's own file tools and an unknown server are still refused. Run `go test ./internal/harness/agy -run Folder`, expect failures.
- [ ] **Step 3: Implement as in T4 step 3;** switch the row only when agy's turn cap is wired (`TurnCap: "counted"`), because the reviewer needs it. Remove the gap, regenerate, add agy to the expected rows and to T5's provider tables.
- [ ] **Step 4: Run, expect PASS:** `go test ./internal/harness/agy ./internal/harness/acpkit ./internal/transporttest ./internal/providers/...`, `go test ./cmd -run 'SpecReview|ReadFolder'`, and T4 step 5's Swift commands; `make lint-diff`.
- [ ] **Step 5: Live run** as in T8 with `agy`, the same outcomes; add agy to the notes and guide pages of T8. Commit: `feat(agy): folder turns through Watchtower's own tools`. The branch merges with agy's own gate; then #3712 is done, provided OpenCode and Copilot are both switched on in the umbrella. If one of them still waits, #3712 stays open with that harness's task until its own merge.

---

## Where each promise of the spec is tested

| Spec promise | Task |
|---|---|
| Never beside a mode that writes; folder-only opens nothing; bad folder refused; tool lists | T3 |
| Outside is unreachable; ignored, hidden, secret refused by all three tools | T1, T2 |
| Git never widens the list | T1 |
| Named pipe, binary, 5 MB + 1; swap during the read | T1, T2 |
| Paging, 16 KB, long lines | T2 |
| Closed stdin stops a search and its git child | T1 (git), T3 (`endsWithClient`) |
| `code search` unchanged | T1 |
| One server entry, private folder | T4, T7, T9 |
| Missing or dead server fails the turn; one failed call does not | T3 (lock), T4, T7, T9 |
| Shared suite cell | T4, T7, T9 |
| Reviewer: folder, model, cap 40, empty folder refused | T5, T7, T9 |
| Routed turn drops the chat tools, keeps folder and read-only tools | T5 |
| Each feature gets its tools; prompts name real tools | T5, T6 |
| Turn cancelled, timed out, or Watchtower dies | the harness's existing process-group tests; T3 for closed stdin |
