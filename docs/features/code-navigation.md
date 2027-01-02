# Code navigation in the workbench code viewer

Search, symbols, go to definition, usages, back and forward, and questions about code in the Files pane of a workbench. Go parses and searches; Swift owns state, matching and UI. No database table holds an index: each code root's index lives in memory and is rebuilt from its folder. What the owner sees and the keys are in the guide ([code-viewer.md](../guide/features/workbench/code-viewer.md)). Spec: `docs/superpowers/specs/2026-10-02-code-navigation-design.md` (the R-numbers in code comments are its rulings).

A **code root** (`CodeRoot`) is a workbench folder or a git worktree a session works in. Tabs, buffers, the index and history are keyed by it, never by the workbench alone, so a buffer made for one root never writes into another (PROJ-03 in [workbench.md](../inventory/workbench.md)).

## CLI (Go)

Lines are 1-based and columns are UTF-16 everywhere.

- **File walk.** `codewalk.Files` serves both commands: `git ls-files` inside a repository (git found through `gitbin`), else a directory walk that skips the Swift `CodeFileTree.hiddenNames`. The fixture `internal/codewalk/testdata/hidden_names.json` keeps the two lists equal (`CodeHiddenNamesFixtureTests`). Binary files and files over 5 MB are skipped; the index skips files over 2 MB (`MaxIndexBytes`). `codewalk.StrictFiles` is the walk with no fallback, used by the folder tools of [adding-a-harness.md](adding-a-harness.md), "Reading a folder".
- **Search.** `watchtower code search --folder DIR --query Q [--word] [--case] [--regex] [--max] [--context] --json` (`internal/codesearch`) streams one JSON line per match, then `{"done":true,"files","matches","truncated"}`. SIGTERM stops it with no `done` line.
- **Index.** `watchtower code index --folder DIR --json` streams one line per file, then a `done` line. `--files a b` indexes named files; `--serve` takes one request line of tab-separated paths per update (`internal/codeindex`).
- **Grammars.** Tree-sitter needs cgo. The full set is behind the `codegrammars` build tag; without the tag only Go, Swift and Python; without cgo none.
- **Meaning of a file line.** `"deleted":true`: a named path is gone. `"skipped":true`: the path is not a workbench file (ignored, binary, too large, outside, a directory). `"lang":""`: the language is not supported. `"defs":false`: the language is scanned, not parsed (HTML, CSS, SCSS, Dockerfile, Markdown, YAML, TOML, JSON), so it holds no definitions. A symbol with `outline:true` (a Markdown heading, a config key) shows in the jump bar only, never in Open Quickly's Symbols.

### The owner's rules file

- `code-languages.yaml` in the app's Application Support folder (or `code index --rules PATH`) adds languages as regex definitions (`codeindex.LoadRules`): RE2, group 1 is the name. It covers only files the built-in table does not know; built-in ids, extensions and file names cannot be claimed.
- One invalid part rejects the whole file. The error goes once to stderr and as `rules_error` on every `done` line; the jump bar shows it on every file (`JumpBarRulesNote`), because which files a rejected rule meant to cover is unknown. A missing default file means no rules; a missing `--rules` file is exit 2.
- The CLI reads the file once per process, so `CodeIndexCenter` watches it (`CodeRulesFileWatcher`, which reports only a change of the file itself, not the database writes beside it). A change, after 500 ms, kills every run and every `--serve` child and runs a full index for the roots on screen; a hidden root gets its full run when it is shown.
- Production passes no `--rules`: the Swift `defaultRulesFile` and the CLI's default must stay the same path.

## Centers (Swift, on `AppState`)

State outlives the pane and navigation.

| Center | Owns |
|---|---|
| `CodeIndexCenter` | one index per code root |
| `OpenQuicklyCenter` | the Open Quickly panel and find in files; its `keyWorkbench` gates the Navigate menu |
| `CodeNavigationCenter` | go to definition, Back/Forward (`CodeNavigationHistory`), the symbol filter |
| `CodeUsagesCenter` | usages in the Files pane inspector |
| `CodeQuestionCenter` | code questions |
| `CodeHandoffCenter` | Hand to Session |

**Index life**

- `markShown` and `markHidden` come in pairs (FILES, the Files pane, Open Quickly). The index stays 5 minutes after the last view hides it; then the index and its `--serve` child go.
- One run per root at a time. The first show, a rescan or a show after a failure runs a full index. `FolderWatcher` changes wait 300 ms (1 s at most when the folder is written all the time), merge while a run is going, and go to the `--serve` child. A changed folder with over 2000 files is indexed in full.
- A full run is built off the main actor (`CodeIndexFullRunBuilder` on its own copy of `CodeIndexStore`); the main actor only swaps results in, at most every 100 ms and at once on the `done` line. There is no timer: held lines go out with the next chunk, so a quiet CLI leaves the progress as it was.
- A `--serve` crash puts the paths back without a retry; the state shows it and the next show runs a full index.

**Children.** Every child is a `CodeCLIProcess`: its own process group at utility QoS, SIGTERM then SIGKILL to the group, always reaped. The search centers share `CodeSearchRun`: one live run each, a newer request cancels the older, and generation counters drop late callbacks. App quit stops every child (`AppState.stopCodeNavigationChildren`): a new child must be added there.

Matching and ranking are pure Core types in `WatchtowerDesktop/Sources/WatchtowerCore/Services/CodeNav/` (`FuzzyMatch`, `CodeRanking`, `OpenQuicklyModel`, `DefinitionCandidates`, `UsagesModel`).

## The editor page

The header of `CodeEditorWeb/index.html` lists the whole message protocol; `make editor-bridge-check` tests it with the real page.

- Page to Swift: `definition {req,id,word,line,col,x,y}`, `cursor {id,line,col}` (at most 10 a second, the last move always sent), `usages`, `selection`, `scroll`, `askAI`.
- `current` switches before the editor model, so the first message after a tab switch already names the new file.
- Swift to page: `definitionAtCursor()`, `usagesAtCursor()`, `definitionDone(req)` (only the latest request clears the busy underline), `reveal({id,line,col})` (held until that file is shown), `focus()`, `askAI()`, `proposeEdit`.
- Monaco's own bindings for the app's chords are removed, so the chords reach the menu from inside the editor. A new chord needs the same. ⌥⌘↩ therefore no longer runs Monaco's Replace All (the widget's button does).

## Behaviour on purpose

- **Go to definition.** One candidate opens a kept tab; several show a menu that ends in "Show All Usages…". The text-search fallback (`code search --word --case`) runs only when the index does not read the file's language for definitions (`lang ""`, `"defs":false`) or has not indexed the file yet. In an indexed language a miss beeps and says so.
- A definition jump, a click on a usage and a jump-bar pick all put the place they leave on Back. Each side keeps 100 places.
- The Navigate menu is enabled only while a workbench window or its Open Quickly panel is key. ⇧⌘O belongs to Open Quickly on a workbench page.
- ⌥↩ with Files as the only pane opens in place. The ⌃6 filter opens the first match only on Return.

## Code questions

One question is one `chat_conversations` row with `context_type = 'code_question'` and `context_id = '<workbench>:<path>:<line>'` (`<workbench>::0` when no file is open). `CodeQuestionSurface` is its surface on the shared component ([embedded-chat.md](embedded-chat.md)).

**They stay out of everything else.** The main chat's list and searches, every Go tool and memory never read them. Guards: `CodeQuestionSurfaceTests.testCodeQuestionGuard_NeverInTheMainChat`, `TestCodeQuestionGuard_NoGoToolReadsChatHistory` (`internal/tools`), `TestCodeQuestionGuard_ChatIngestNeverReadsCodeQuestions` (`internal/memory`).

### What a turn gets

- `CodeQuestionContext` (Core): folder, path, language, the selection or the cursor line, 40 lines on each side, up to 10 index entries that resolve to one place.
- The provider and model stored on the conversation, read at each turn, so a new pick works from the next turn. A question pinned to a provider the registry does not have is refused before anything runs and the draft goes back; it never falls to the default (HARNESS-02).
- No turn resumes a provider session: each one carries the system prompt and the stored conversation (`EmbeddedChatReplay`).
- **Tools.** Claude (a provider with `chat_gate`) gets the main chat's tools: the read tools run, other calls wait behind the chat's cards, all under the file sandbox of [chat-workbench-parity.md](chat-workbench-parity.md). Any other provider runs with no `--tools` and only reads the folder. This is deliberate: Codex's shell reads under its own sandbox with no press, so a write tool or a Quick Connection must not be a way out for what it read (`readFolderToolsErr`).
- A provider that cannot read folders (`ollama`) answers from the context alone; the conversation says so once (`cannotReadFilesNotice`). When the capability rows could not be read, `capabilitiesUnreadNotice` shows instead.

### `ai query` folder flags

| Flag | Folder |
|---|---|
| `--read-folder DIR` | a live folder of any workbench, symlinks resolved; a subfolder is refused |
| `--read-folder-ask N` | the one the reviewer of spec or plan review ask N read (`specreview.ReadFolder`) |
| `--read-folder-round N` | the one diff review round N was taken from (`review_rounds.folder_root`) |

They exclude each other; `--tools` other than `chat` on a `chat_gate` provider is refused. Every refusal is exit 2, with no fallback to another folder. How each harness reads the folder is in [adding-a-harness.md](adding-a-harness.md).

### The popover

- `AskAIButtonSchedule` shows the ✦ button 0.5 s after a non-empty selection settles; every `selection` or `scroll` message hides it and starts the wait again. ⌘I, the button and the menu all end in the page's `askAI`, right after its `selection`.
- One popover per workbench. Its conversation row is made on the first question, so a popover opened and dismissed leaves nothing. Esc, a click outside or a link click closes the popover, never the answer.
- **Citations.** `path:line` and markdown links to a workbench path become `watchtower-code://open?…` links (`CodeLineLinks`). Only surfaces that set the `markdownCodeLinks` environment flag keep them, and `AllowedURLSchemes.permits` must never list the scheme, so no other surface opens them. `WorkbenchFolderPath` checks each path component and follows a symlink only when its target text stays in the folder: a link to `~/Documents` never touches the target and raises no privacy prompt.
- **Apply.** A finished reply's first `wt-edit` block is shown as a diff. Apply is refused while the buffer has a `CodeFileBuffer.Problem` (PROJ-03), for a selection cut at 20 KB, and by the page when the range no longer holds the question's text. Otherwise it is one undoable edit and the usual autosave. The anchor then moves onto the applied text, so a follow-up's suggestion applies too.
- **Where is it used?** runs `code search --word --case --max 30` and attaches the places to the context. They stay attached until a turn that carries them completes (a Retry sends them again), and are taken back when the question could not be sent.

### Open Quickly answers and the Questions tab

- Ask AI in Open Quickly makes a conversation about the active file at the cursor line; if nothing is sent the row is deleted again. While the answer card shows, every key but Esc goes to the follow-up field.
- The Questions tab follows the list with a GRDB observation (`CodeQuestionList.fetch`; the `<workbench>:` prefix is matched exactly, so workbench 1 never lists workbench 10's).
- `CodeQuestionCenter.engine(for:)` is the one way any view gets an engine. It sets `onTurnFinished` once per engine, and a `wt-edit` goes only to the popover that holds that conversation.
- After a restart a reopened question builds its context from the file around its line. The selection is not stored, so a selection question comes back as its first line's surroundings.

### Who writes and deletes

- Swift writes through the chat commands: `chat.new`, `chat.set_model`, `chat.delete` scoped to code questions. Deleting one drops only its engine: `dropContext` would stop every question asked at the same `path:line`.
- The first list load of a run calls `chat.code_question.delete_empty` for old rows with no message that no surface holds (left by a crash or a failed cleanup); a failure is tried again on the next load.
- `db.DeleteWorkbench` deletes the workbench's questions in its own transaction (PROJ-02); `CodeQuestionCenter.workbenchRemoved` then closes the popover and drops the engines. Merging workbenches moves the questions (`internal/workbenchfolders`).

## Hand to Session

⌥⌘↩ or the button (popover, Questions tab, Open Quickly) puts a `CodeHandoffRequest` on `CodeHandoffCenter`, and the page shows `HandToSessionSheet`. Its Send is the owner's confirmation. The popover's and the Questions tab's buttons are off while the engine is busy or messages wait to be sent (`EmbeddedChatEngine.allowsHandOff`), and `CodeQuestionCenter` refuses with a beep.

- **The text** (`HandoffText`, Core) is built from stored messages: where it was asked, each owner question with its `complete` reply, and the references. A reply still streaming, a failed reply and system notices are left out. Selected code and file bodies are never added. The cap is 32 KB: the earliest turns go first, then the last turn is cut.
- **Targets** (`CodeHandoffTarget`): a running agent session of the workbench, or a new session of any agent the policy allows. The default is the active session, or a new one when a permission prompt is or may be open there.
- **Before the paste** the session states are read again. An ended session, a failed read, a session waiting for a permission answer, or one whose events Watchtower lost is refused, and the sheet stays with the reason. A paste there could answer the prompt.
- **The Return.** The session host pastes the text and presses Return only into a session idle at its prompt that held no other text, checked before and after the pause (`TerminalCenter.deliver`, `internal/sessionhost/deliver.go`; rules in PROJ-12). Otherwise the text stays pasted and the pane asks for Return. A Cancel during the pause stops the Return.
- **A new session** starts in the folder of the code root the question was asked in. The sheet closes at once; a later start failure shows in the session's pane, never behind a modal sheet. A session the owner picks after Send stays on screen.
- Both open beside the editor (`Placement.beside(.files)`): a single pane splits, so the editor stays.
- **First prompts travel in the environment** (`WATCHTOWER_FIRST_PROMPT`; Swift `TerminalLaunch.firstPromptEnv`, Go `sessionagent.FirstPromptEnv`), so no shell parses prompt text and nothing the agent starts inherits it. `positionalPrompt` (both sides) puts a space before a prompt that starts with "-".

## `path:line` links in the terminal

- ⌘-click on `path:line` in a workbench session opens the file beside the terminal: `TerminalPathLinks.resolve`, then `WorkbenchesViewModel.openTerminalLink`. The hand cursor shows only over what a click opens.
- **Containment is checked on the text first**: a path outside the folder (or its real path) is refused with no `stat`, so a click on `~/Desktop/…` never touches the disk. Only then does `WorkbenchFolderPath` resolve it, and it must be a regular file in the folder.
- A URL opens only when `AllowedURLSchemes.permits` it, also in standalone terminals. Any other path that does not resolve opens nothing; SwiftTerm's own handler would open any file on disk.
- SwiftTerm finds no path without a `/` or with a space, so a click it ignored is looked up in the clicked line (soft-wrapped rows joined, quoted spans kept). A line with right-to-left text is never a hit, because it may be drawn in another order.

## Limits

- Unsaved buffers are indexed from disk. One jump bar and one Files pane per workbench. Back or Forward to a deleted or renamed file goes nowhere useful.
- ⌃6 is taken from the workbench terminal (vim's Ctrl-^).
- Codex's read-only sandbox can read outside the folder, so a question can raise a macOS privacy prompt in Watchtower's name; the owner accepted this.
- Codex also reads the `.codex/config.toml` of a folder it trusts, and Watchtower passes no flag against it. Watchtower's own flags win for the sandbox, approvals, web search, MCP servers and the features it sets; any other key of that file applies to the question.
- Open Quickly's ⌥⌘↩ hands over the typed query, not an answer card already on screen.
- SwiftTerm underlines on ⌘-hover every path its regex finds, also one outside the folder that then opens nothing, and does not underline a quoted path with a space that a click does open.
- Only checked by hand: chords the web view does not use reaching the SwiftUI menu, and typing in the ⌃6 filter inside the `NSMenu`.

## Tests

`internal/codewalk`, `internal/codesearch`, `internal/codeindex` (`make test-codeindex-full` for the full grammar set), `cmd` (`code` and read-folder tests), Swift `WatchtowerDesktop/Tests/CodeNav` (also `CodeNavQuitTests`, the guard that quit stops every child), `CodeQuestionSurfaceTests`, `make editor-bridge-check`.
