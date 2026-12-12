# Agent browser — implementation plan

**Spec:** `docs/superpowers/specs/2026-12-12-agent-browser-design.md` (approved, ask #2374; grant storage and HTML extraction amended after plan review ask #2380)
**Umbrella branch:** `feature/agent-browser` — each task on its own branch off it, in its own worktree, merged back locally after its gate; one PR umbrella → main at the end.
**Board:** feature #2816; one sub-target per task below.

Every task: TDD (failing test first), inner loop only for what it touched (`go test ./internal/<pkg>`, `make lint-diff`), no wall-clock waits in tests (injected clock / synctest), stub child processes reaped by process group in `t.Cleanup`, logs carry ids and sizes only (FILES-01). The reviewer checklist is `docs/review/review-rules.md` (Go sections) plus the spec's failure table; the implementer self-reviews against both before hand-back. Fixtures use public pages and `example.com` data only.

**Contracts this plan does not change:** `owner_asks` (its `origin` CHECK stays `agent|chat`; the grant is an ordinary `agent` ask linked through `browser_grants`), the Desktop's ask rendering and answer writing (no Swift change beyond the regenerated test schema), `InstallWorkbench`/`registerWorkbenchMCP`, `internal/tools`' registry.

**Lanes:** Task 1 ∥ Task 2. Then Task 3 (after 2) ∥ Task 5 (after 1). Task 4 after 1, 2 and 5. Task 6 last.

---

## Task 1 — Migration, store and Watchman refusals

**Depends on:** none
**Files:** `internal/db/migrations/<next>_agent_browser.sql`, `internal/db/browser.go`, `internal/db/browser_test.go`, `internal/db/schema.sql`, `internal/db/db_test.go` (`TestAllTablesExist`), golden snapshot, `WatchtowerDesktop/Tests/Support/TestDatabase+Schema.swift` (regenerated), `internal/orchestrator/tools_sessions.go` (`openAsk`) + test, `internal/watchmanact/twin_ask.go` (`handle`) + test.

1. Tests first:
   - `UpsertBrowserLogin` last-write-wins per domain; `BrowserLoginsFor(domains)` returns granted domains and their subdomain rows only; `DeleteBrowserLogin`;
   - `InsertBrowserGrant` / `PendingBrowserGrant(serverInstance)` returns only this instance's not-ended row; `EndBrowserGrant`;
   - `InsertBrowserAudit` + `BrowserAudit(sessionID)`;
   - a busy database returns the error from each write (no retry loop);
   - `IsBrowserGrantAsk` true only for an ask with a `browser_grants` row;
   - **TestBROWSER04_WatchmanChatRefusesGrant:** `answer_ask` on a grant ask returns the refusal; the ask stays open, no `orchestrator_answers` row, nothing delivered;
   - **TestBROWSER04_TwinParksGrant:** an armed session's grant ask is parked with "a browser grant is the owner's alone"; the fake decider is never called, the ask stays open.
   - **TestBROWSER04_CheckErrorFailsClosed:** `IsBrowserGrantAsk` returning a DB error (injected) → `answer_ask` returns that error and writes nothing; the twin takes `j.fail` (retried later, then parked) and never reaches the decider. An error is never read as "not a grant".
2. Migration (number = next free, re-checked before commit):
   - `browser_grants(ask_id INTEGER PRIMARY KEY REFERENCES owner_asks(id) ON DELETE CASCADE, session_id INTEGER NOT NULL, server_instance TEXT NOT NULL, domains TEXT NOT NULL, created_at TEXT NOT NULL, ended_at TEXT)`;
   - `browser_logins(domain TEXT PRIMARY KEY, storage_state TEXT NOT NULL, source TEXT NOT NULL CHECK (source IN ('signin','session','chrome','firefox')), updated_at TEXT NOT NULL)`;
   - `browser_audit(id INTEGER PRIMARY KEY, session_id INTEGER NOT NULL, ask_id INTEGER, tool TEXT NOT NULL, host TEXT NOT NULL DEFAULT '', bytes_out INTEGER NOT NULL DEFAULT 0, ok INTEGER NOT NULL, created_at TEXT NOT NULL)` + index on `session_id`. Down drops all three.
3. Store methods; each write is one short statement or transaction. The refusal in `openAsk` sits next to the review refusal; the twin's check runs in `handle` after the status switch, before the attempts check and any model call.
4. Mirror into `schema.sql`, add the three tables to `TestAllTablesExist`, run `go test ./internal/db/ -run 'TestSchemaGolden|TestDesktopTestSchema' -update`.
5. Checks: `go test ./internal/db ./internal/orchestrator ./internal/watchmanact`, `make test-swift FILTER=TestDatabase` (regenerated Swift schema), `make lint-diff`. Guard suites to keep green: WATCHMAN-01/02/09 tests in those packages (a test listing park reasons exhaustively gets the new reason, nothing relaxed).

## Task 2 — Child process and recovery (`internal/agentbrowser`)

**Depends on:** none
**Files:** `internal/agentbrowser/child.go`, `requirements.go`, `state.go`, tests + `testdata/stubchild` (a tiny Go MCP server built in `TestMain`; exits on stdin EOF like `@playwright/mcp`), a helper server binary for the kill test, `internal/fsutil` (`StaleTempPatterns` + `wt-browser-state-*`).

1. Tests first:
   - launch args contain `--isolated --headless --browser chrome --allowed-origins <joined> --output-dir <dir> --image-responses omit` and the pinned package version;
   - `CheckRequirements`: Node missing, Node 18 (fake `node --version`) refused as < 20, Node 20 accepted, Chrome missing — each named in the error;
   - storage state reaches the child through `/dev/fd/N` (stub reads it); when the stub refuses a pipe, a 0600 held temp file is used and released on `Stop`;
   - the stub exits mid-call → one restart with the last exported state, navigate to the last URL, the call returns "browser restarted, page state lost";
   - a second crash inside 60 s (injected clock) closes the session, no third start;
   - `Stop` kills the whole process group (no stub PID survives);
   - host death: SIGKILL the helper server holding a child and a temp file → the stub sees EOF and exits; `fsutil` sweep with now + 11 min removes the file.
2. Implement over `internal/externalmcp`'s stdio transport and `killProcessGroup` (reuse, do not copy).
3. Checks: `go test ./internal/agentbrowser ./internal/fsutil`, `make lint-diff`.

## Task 3 — Curated tools

**Depends on:** Task 2
**Files:** `internal/agentbrowser/tools.go`, `snapshot.go` (filter + diff), `htmlx.go` (outline, Markdown, table from HTML via `golang.org/x/net/html`), `output.go`, tests with `testdata/snapshots/*.yml` and `testdata/html/*.html` (public pages from the spike, trimmed).

1. Tests first:
   - `Outline(html)`: headings and counts of links/forms/tables;
   - `Markdown(html, selector)`: headings, lists, links, code; script/style/`hidden`/`aria-hidden` dropped; `max_chars` cut;
   - `Table(html, index)`: header + rows as JSON, colspan handled, missing table → error;
   - `FilterSnapshot(text, scopeRef, depth, interactiveOnly)` and `FindInSnapshot(text, query)` on fixtures;
   - `SnapshotChanges(prev, next)` returns only added/removed lines;
   - network filter drops image/font/css/analytics, cuts bodies at 64 KB;
   - output over 2 000 chars goes to a file in the session dir, result carries path, size, head;
   - every text result is wrapped in the page-content marker;
   - guard: the serialized tool list is under 3 000 tokens (chars/4).
2. Implement the spec's tool table; passthrough tools forward args unchanged and append URL + outline delta. The child's evaluate only returns `outerHTML` of the selector (or `document.documentElement`); all shaping is Go.
3. Checks: `go test ./internal/agentbrowser`, `make lint-diff`.

## Task 5 — Cookie import

**Depends on:** Task 1
**Files:** `internal/agentbrowser/importfirefox.go`, `importchrome.go`, `keychain.go` (interface + `security` implementation), tests building fixture SQLite files in `t.TempDir()`.

1. Tests first:
   - Firefox: `profiles.ini` → default profile, rows of granted domains only, the copy is removed;
   - Chrome: PBKDF2 key derivation vector, `v10` decryption, the 32-byte host-hash prefix dropped;
   - an unknown version prefix on any cookie fails the whole import (the spec: the grant then continues without cookies — wired in Task 4);
   - Keychain refused (fake returns the `security` exit code) → `ErrKeychainRefused`;
   - a locked source DB (copy fails) → error, nothing returned.
2. Implement as pure readers returning a storage state; no grant logic here. Never read a real profile in tests.
3. Checks: `go test ./internal/agentbrowser`, `make lint-diff`.

## Task 4 — Grant, allowlist, sign-in, audit, session lifetime

**Depends on:** Task 1, Task 2, Task 5
**Files:** `internal/agentbrowser/grant.go`, `session.go`, `allowlist.go`, `login.go`, `audit.go`, tests; `TestFILES01_AgentBrowser`; guard tests `TestBROWSER01_*`, `TestBROWSER02_*`, `TestBROWSER03_*`.

1. Tests first:
   - requirements missing → `browser_open` errors and no `owner_asks` row is inserted;
   - `browser_open` inserts one `agent` ask bound to the terminal session plus its `browser_grants` row; a second call before the answer files nothing new;
   - answer parsing: each option, an "Other" domain list replacing the requested one, refuse;
   - **answer → state → start:** saved logins merged with a Chrome or Firefox import (fake readers), filtered to the granted domains, reach the stub child's storage state; a failing import (`ErrKeychainRefused`, unknown prefix) starts the child without cookies and the tool result says so;
   - **TestBROWSER01 (grant lifetime):** after `browser_close` the grant is ended and the next `browser_open` files a new ask; a new server instance never honours an earlier instance's answered grant; a server exit leaves nothing a later instance can use;
   - **TestBROWSER02 (allowlist):** `DomainAllowed` (registrable domain + subdomains, `notexample.com` ≠ `example.com`); navigate outside refused; redirect outside → `about:blank`, error naming the host, audit row `ok=0`;
   - sign-in: Done exports state and writes a `signin` row; window closed before Done → "window closed, nothing saved";
   - `browser_close(save_logins)` upserts one row per granted domain; with a busy DB the error is returned and the child is still stopped and the grant ended;
   - **TestBROWSER03 (audit):** one row per tool call; rows and logs never contain page text or query strings (canary);
   - **TestBROWSER04_ReaderRejectsWatchmanAnswer:** an answered grant with an `orchestrator_answers` row, and one the twin's journal claims, → `browser_open` refuses, the row is ended, no child starts.
2. Implement; the grant is read only from the owner's answer (third layer of BROWSER-04; the first two are Task 1's).
3. Checks: `go test ./internal/agentbrowser ./internal/db`, `make lint-diff`.

## Task 6 — Wiring, docs, inventory

**Depends on:** Task 3, Task 4, Task 5
**Files:** `cmd/mcp.go` (`--browser`), `cmd/browser.go` (`enable|disable|status|log`), `cmd/process_role.go` (+ role `mcp:browser`) and its table test, `internal/devpack/browser.go` (registration next to, not inside, `registerWorkbenchMCP`), `docs/features/agent-browser.md`, `docs/features/README.md`, `CLAUDE.md`, a guide page under `docs/guide/`, `docs/inventory/agent-browser.md` (BROWSER-01..04 with their guard tests), `docs/inventory/watchman.md` changelog line (BROWSER-04), `docs/inventory/README.md` mapping, `docs/inventory/dev-surface.md` (second MCP server + registration), `docs/inventory/files.md` (cookies in the DB, `wt-browser-state-*`).

1. Tests first: registration args for a plain folder and a linked worktree (main checkout); idempotent enable; disable removes only `watchtower-browser`; `status` with Node/Chrome missing; `log --session N` prints audit rows (tool, host, bytes, ok) and nothing else; the process role table includes the new role.
2. Implement; docs follow `docs/guide/WRITING.md`; `go test ./docs/guide`.
3. Checks: `go test ./cmd -run 'Browser|ProcessRole' ./internal/devpack ./docs/guide`, `make lint-diff`.
4. Manual smoke (controller, not a test): enable on a scratch workbench folder, run the spike's five tasks through the new tools, record tokens vs the spike table in the feature note.

## Gate

Before each task's merge into the umbrella: every job of `.github/workflows/*.yml` run locally (`make test`, `make lint-all`, `scripts/leak-check.sh`, …). Swift: no Desktop source changes are planned, so `make test-swift` in the gate covers the regenerated test schema; a task that does touch Swift (e.g. if a later review forces an ask change) runs the Desktop ask tests (`make test-swift FILTER='OwnerAsk'`) too. Once more on the umbrella before its PR into main.
