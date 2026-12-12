# Agent browser — implementation plan

**Spec:** `docs/superpowers/specs/2026-12-12-agent-browser-design.md` (approved, ask #2374)
**Umbrella branch:** `feature/agent-browser` — each task on its own branch off it, in its own worktree, merged back locally after its gate; one PR umbrella → main at the end.
**Board:** feature #2816; one sub-target per task below.

Every task: TDD (failing test first), inner loop only for what it touched (`go test ./internal/<pkg>`, `make lint-diff`), no wall-clock waits in tests (injected clock / synctest), stub child processes reaped by process group in `t.Cleanup`, logs carry ids and sizes only (FILES-01). The reviewer checklist is `docs/review/review-rules.md` (Go sections) plus the spec's failure table; the implementer self-reviews against both before hand-back. Fixtures use public pages and `example.com` data only.

Lanes: Task 1 and Task 2 run in parallel; Task 3 and Task 5 in parallel after them; Task 4 after 1+2; Task 6 last.

---

## Task 1 — Migration and store

**Depends on:** none
**Files:** `internal/db/migrations/00230_agent_browser.sql`, `internal/db/browser.go`, `internal/db/browser_test.go`, `internal/db/schema.sql`, `internal/db/db_test.go` (`TestAllTablesExist`), golden snapshot, `WatchtowerDesktop/Tests/Support/TestDatabase+Schema.swift` (regenerated).

1. Write tests: `UpsertBrowserLogin` last-write-wins per domain; `BrowserLoginsFor(domains)` returns only granted domains and their subdomain rows; `DeleteBrowserLogin`; `InsertBrowserAudit` + `BrowserAudit(sessionID)`; a busy database returns the error (no retry loop).
2. Migration (number = next free at the time of writing; re-check before commit): `browser_logins(domain TEXT PRIMARY KEY, storage_state TEXT NOT NULL, source TEXT NOT NULL CHECK (source IN ('signin','session','chrome','firefox')), updated_at TEXT NOT NULL)`, `browser_audit(id INTEGER PRIMARY KEY, session_id INTEGER NOT NULL, ask_id INTEGER, tool TEXT NOT NULL, host TEXT NOT NULL DEFAULT '', bytes_out INTEGER NOT NULL DEFAULT 0, ok INTEGER NOT NULL, created_at TEXT NOT NULL)`, index on `browser_audit(session_id)`. Down drops both.
3. Store methods; each write is one short statement or transaction.
4. Mirror into `schema.sql`, add both tables to `TestAllTablesExist`, run `go test ./internal/db/ -run 'TestSchemaGolden|TestDesktopTestSchema' -update`.
5. Checks: `go test ./internal/db`, `make lint-diff`.

## Task 2 — Child process and recovery (`internal/agentbrowser`)

**Depends on:** none
**Files:** `internal/agentbrowser/child.go`, `requirements.go`, `state.go`, tests + `testdata/stubchild` (a tiny Go MCP server built in `TestMain`), `internal/fsutil` (`StaleTempPatterns` + `wt-browser-state-*`).

1. Tests first:
   - launch args contain `--isolated --headless --browser chrome --allowed-origins <joined> --output-dir <dir> --image-responses omit` and the pinned package version;
   - `CheckRequirements` reports a missing Node and a missing Chrome by name (fake PATH, fake app dir);
   - storage state reaches the child through `/dev/fd/N` (stub reads it); when the stub is told to refuse a pipe, a 0600 held temp file is used and released on stop;
   - the stub exits mid-call → one restart with the last exported state, then navigate to the last URL, the call returns "browser restarted, page state lost";
   - a second crash inside 60 s (injected clock) closes the session, no third start;
   - `Stop` kills the whole process group (assert no stub PID survives).
2. Implement over `internal/externalmcp`'s stdio transport and `killProcessGroup` (reuse, do not copy).
3. Checks: `go test ./internal/agentbrowser ./internal/fsutil`, `make lint-diff`.

## Task 3 — Curated tools

**Depends on:** Task 2
**Files:** `internal/agentbrowser/tools.go`, `snapshot.go` (filter + diff), `extract.js` (embedded: outline, markdown, table), `output.go`, tests with `testdata/snapshots/*.yml` (captured from the spike's public pages).

1. Tests first:
   - `FilterSnapshot(text, scopeRef, depth, interactiveOnly)` and `FindInSnapshot(text, query)` on fixtures;
   - `SnapshotChanges(prev, next)` returns only added/removed lines;
   - network filter drops image/font/css/analytics, cuts bodies at 64 KB;
   - an output over 2 000 chars goes to a file in the session dir and the result carries path, size, head;
   - every text result is wrapped in the page-content marker;
   - the serialized tool list is under 3 000 tokens (chars/4), as a guard test.
2. Implement the tool table of the spec; passthrough tools forward args unchanged and append URL + outline delta.
3. Checks: `go test ./internal/agentbrowser`, `make lint-diff`.

## Task 4 — Grant, allowlist, sign-in, audit

**Depends on:** Task 1, Task 2
**Files:** `internal/agentbrowser/grant.go`, `allowlist.go`, `login.go`, `audit.go`, tests; a FILES-01 canary test `TestFILES01_AgentBrowser`.

1. Tests first:
   - `browser_open` inserts one owner ask (origin `browser_grant`, session-bound) and returns "waits for the owner, ask #N"; a second call before the answer files nothing new;
   - answer parsing: each option, an "Other" domain list replacing the requested one, refuse;
   - `DomainAllowed` (registrable domain + subdomains, no suffix tricks: `notexample.com` ≠ `example.com`);
   - a redirect outside the grant → `about:blank`, error naming the host, audit row `ok=0`;
   - sign-in: Done exports state and writes a `signin` row; window closed before Done → "window closed, nothing saved";
   - `browser_close(save_logins)` upserts one row per granted domain;
   - audit rows never contain page text or query strings (canary).
2. Implement; the grant is read only from the owner's answer.
3. Checks: `go test ./internal/agentbrowser ./internal/db`, `make lint-diff`.

## Task 5 — Cookie import

**Depends on:** Task 1
**Files:** `internal/agentbrowser/importfirefox.go`, `importchrome.go`, `keychain.go` (interface + `security` implementation), tests building fixture SQLite files in `t.TempDir()`.

1. Tests first:
   - Firefox: `profiles.ini` → default profile, rows of granted domains only, the copy is removed;
   - Chrome: PBKDF2 key derivation vector, `v10` decryption, the 32-byte host-hash prefix dropped, unknown prefix → error for that cookie only;
   - Keychain refused (fake returns the `security` exit code) → "Keychain access refused", grant continues without cookies;
   - a locked source DB (copy fails) → error, no partial write.
2. Implement; never read the real profile in tests.
3. Checks: `go test ./internal/agentbrowser`, `make lint-diff`.

## Task 6 — Wiring and docs

**Depends on:** Task 3, Task 4, Task 5
**Files:** `cmd/mcp.go` (`--browser`), `cmd/browser.go` (`enable|disable|status|log`), `cmd/process_role.go` (+ role `mcp:browser`), its table test, `internal/devpack/browser.go` (registration next to, not inside, `registerWorkbenchMCP`), `docs/features/agent-browser.md`, `docs/features/README.md`, `CLAUDE.md`, a guide page under `docs/guide/`.

1. Tests first: registration args for a plain folder and for a linked worktree (main checkout), idempotent enable, disable removes only `watchtower-browser`; `status` with Node or Chrome missing; process role table includes the new role.
2. Implement; docs follow `docs/guide/WRITING.md`; `go test ./docs/guide`.
3. Checks: `go test ./cmd -run 'Browser|ProcessRole' ./internal/devpack`, `make lint-diff`.
4. Manual smoke (controller, not a test): enable on a scratch workbench folder, run the spike's five tasks through the new tools, record tokens vs the spike table in the feature note.

## Gate

Before each task's merge into the umbrella: every job of `.github/workflows/*.yml` run locally (`make test`, `make lint-all`, `scripts/leak-check.sh`, …; Swift only via the regenerated test schema → `make test-swift FILTER=TestDatabase` at Task 1). Once more on the umbrella before its PR into main.
