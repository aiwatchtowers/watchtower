# Workbench: code viewer and editor

The FILES tree in the sessions panel and the Files pane, where the owner reads and edits the files of the folder a session works in. Overview: [workbench.md](workbench.md). Contract: PROJ-03 in [the inventory](../inventory/workbench.md). For users: [Code viewer](../guide/features/workbench/code-viewer.md). Search, definitions and questions about code are in [code-navigation.md](code-navigation.md); the HTML preview and its threat model are in [html-artifacts.md](html-artifacts.md).

## The FILES tree

- `WorkbenchFilesSection` lists the folder lazily. Names in `CodeFileTree.hiddenNames` (`.git`, `.build`, `node_modules` and the like) are neither listed nor watched. An unreadable folder says so under its row, and a root that is gone says so at the top.
- The owner can create a file or a folder, rename or move one, and move one to the macOS Trash. `CodeFileName.resolve` refuses an empty, absolute or `//` name and any `..` that climbs above the root. A rename that changes only letter case goes through a temporary name.
- A rename saves the edits under it first and refuses a target that an open tab or buffer holds. It moves tabs and buffers with it, so undo survives.
- Move to Trash is confirmed with the folder's file count. Edits under it are saved first, so the Trash keeps them; an edit that cannot be saved refuses the move.

## Roots, tabs and buffers

- Everything is kept per `CodeRoot` and path: the workbench folder, a bench folder, or the worktree the shown session works in. Two workbenches that share a file each have their own buffer, and both check the disk before a save.
- Files open in one Files pane (`WorkspacePane.files`) with tabs (`CodeTabs`, stored under `workbench.files.tabs.<id>` plus a suffix for a worktree). Tabs of files that are gone are dropped on restore. Stored tabs that cannot be decoded are kept under a key ending in `.unreadable` and logged.
- A single click opens a preview tab, which the next single click replaces. A double click or the first edit keeps the tab.

## Saving

`CodeFileBuffer` saves by itself. A save never goes over a version the app has not seen:

- The page sends a file's text 300 ms after typing stops, and at once on a tab switch, on blur and on ⌘S. The app pulls edits the page has not sent before a close, a rename, loss of focus and the pane going away. `AppState` saves what Swift holds when the app quits.
- A write is atomic, goes through a symlink to the real file and keeps its POSIX permissions.
- Three states block the autosave until the owner picks: `conflict` (the disk version changed), `deletedWhileEditing` (the autosave never recreates a deleted file; **Write it back** or ⌘S does) and `unreadable` (the disk version no longer reads as text).
- **Reload from disk** replaces the page's text. **Keep mine** saves over the version it now knows. An edit typed on a stale revision is a conflict, and a reload never replaces an edit that was not sent.
- A close that cannot save lists each refused tab with its reason before it offers to discard.

## Watching the folder and git marks

- `FolderWatcher` runs one FSEvents stream per root, from the first time FILES or the pane shows. A dropped-events or root-changed event means a full rescan. A stream that cannot start is named in the FILES header.
- It drives the tree, the buffers and the git marks only while a window of the app is on screen. Off screen, each root's batches are held and merged (past 1,000 paths: a rescan) and handled once on return. So an agent's edits in the background start no tree refresh, git or symbol index.
- `GitStatusSnapshot` turns `git status` into a mark per file and for every folder above it. `GitStatusRead` tells "no repository" (no marks) from a failed run (last marks kept, a hint in the header). One run at a time, at most one per second per root, only for a root on screen. Safe-read rules: [workbench-git.md](workbench-git.md).

## The editor page

- The editor is Monaco in one `WKWebView` per pane. The view stays mounted while tabs are open; loading and errors are overlays. One Monaco model per buffer keeps undo, cursor and scroll across tab switches and renames.
- It is served from the bundle's `CodeEditorWeb/` under the `wtcode://` scheme (`CodeEditorSchemeHandler`). The protocol between page and app is documented at the top of `CodeEditorWeb/index.html`.
- `scripts/fetch-monaco.sh` downloads a pinned build, checks its hash and puts it into a gitignored folder. It is trimmed of the TypeScript worker, so TypeScript and JavaScript have highlighting but no IntelliSense.
- **Lockdown.** A CSP with `default-src 'none'` and `connect-src 'none'` allows scripts only from the bundle, and WebAssembly only for the highlighter. So page code lives in `boot.js` and `editor.js`, never inline.
- Every navigation but the page's own load is cancelled (`allowsNavigation`). No other page ever holds the message handler that saves files. Keep both halves when you touch the page; `CodeEditorPageTests` checks the CSP of both pages.
- The automation recipe editor (`RecipeEditorView`) reuses the page, and sets it read-only in its confirmation sheet.

## Highlighting

- `CodeEditorWeb/textmate.js` colours most languages with TextMate grammars, as VS Code does (`vscode-textmate`, `vscode-oniguruma`, `tm-grammars`; versions and hashes pinned in `scripts/fetch-textmate.sh`, licences in `THIRD_PARTY_NOTICES.md`). `languages.js` adds file associations and Monarch grammars for dotenv, Makefile, TOML, ignore files, go.mod, diff, logs and CSV.
- Nothing loads at startup. The engine and a language's grammar, with the grammars it embeds, load with the first file of that language.
- When the engine or a grammar fails to load, the language falls back to Monaco's own grammar, and the failure is posted once with its remedy. A tokenizer error leaves that line plain.
- Tokens carry theme-independent classes (`TOKEN_CLASSES`), so a theme change does not tokenize again. Monaco reads from a token's name whether it is a comment or a string, and bracket matching depends on it. So a class whose name does not say it carries a suffix, and code inside a string is typed as code (`TOKEN_TYPES`).

## HTML preview

An `.html` or `.htm` tab gets a Source and Preview bar (`CodeHTMLPreviewBar`). Preview lies over the mounted editor, so the tab keeps its undo, and it reloads when the version on disk changes.

## Limits

- A file over 5 MB or not in UTF-8 is not opened.
- An atomic write replaces the file, so extended attributes and ACLs are lost and a hard link stops sharing it. Accepted, because a half-written file is worse.
- Edits typed in the last 300 ms before ⌘Q are lost if the app quits without losing focus first.
- A commit made from another worktree shows on the next file change or app activation.

## Tests

`make editor-bridge-check` loads the real page in a headless web view and drives it as the app does (`scripts/editor-bridge-check.swift`; CI runs it). Run it after a change in `CodeEditorWeb/` or a new Monaco version; exit code 2 means Monaco is missing. Also `CodeFileBufferTests`, `CodeFilesCenterTests`, `CodeTabsTests`, `GitStatusSnapshotTests`, and `CodeEditorPageProtocolTests`, which pins the fetch script's grammar list to `textmate.js`.
