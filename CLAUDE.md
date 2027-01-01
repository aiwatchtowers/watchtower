# Watchtower — Developer Notes

**Project:** `watchtower` (Go module: `watchtower`)
**Backend:** Go 1.26, SQLite via an in-repo SQLCipher build of `mattn/go-sqlite3` (`internal/sqlcipher`, cgo; `database/sql`), see `go.mod` and `internal/sqlcipher/VERSION`; new macOS workspaces are encrypted with a key bound to the Mac (`internal/dbkey`, `docs/features/db-encryption.md`)
**Desktop:** SwiftUI macOS app (Swift 5.10 language mode, macOS 14+; building requires a Swift 6+ toolchain / Xcode 16+ — the FluidAudio dependency's manifest declares swift-tools 6.0), GRDB.swift through our SQLCipher fork (`aiwatchtowers/GRDB.swift`, pinned exactly; the Kit and the phone use the same pin), see `WatchtowerDesktop/Package.swift`
**Mobile (POC):** shared Swift package `WatchtowerKit/` (`WatchtowerSync` + `WatchtowerKit`, macOS 14 / iOS 17) and the iPhone app `WatchtowerMobile/` (SwiftUI, iOS 17+, xcodegen `project.yml` with the generated `.xcodeproj` committed), see `docs/features/mobile-companion.md`; the chat text helpers both apps share (artifact parser, Markdown runs, quote reply) live in the Kit-free package `WatchtowerChatText/` (swift-markdown only) (`make chattext-test`)

---

## Feature Notes

Per-feature notes — architecture, contracts, dual paths, v1 limits — live in `docs/features/`; read the relevant file before touching that area. [docs/features/README.md](docs/features/README.md) carries a one-paragraph summary of every note (key types, migrations, CLI verbs, contract ids) — grep it when you do not know which note covers a name. A new note adds a line here and its summary there; a change that overturns a summarised contract updates the summary.

- Onboarding v2 — `onboarding-v2.md`
- First run — `first-run.md`
- Welcome tour — `welcome-tour.md`
- Connections tab — `connections-tab.md`
- Learn Watchtower — `learn.md`
- History backfill — `history-backfill.md`
- Automations — `automations.md`
- Built-in automations — `built-in-automations.md`
- Inbox cards with a layout — `inbox-card-blocks.md`
- Claude ↔ Codex quota routing — `provider-fallback.md`
- LLM usage ledger — `llm-usage-ledger.md`
- SQLite write-lock metrics — `db-lock-metrics.md`
- Subscription plan limits — `claude-plan-limits.md`
- Mac load — CPU, memory and disk on the Mac, the iPhone and the Stream Deck — `mac-load.md`
- Agent analytics — `agent-analytics.md`
- In-app help — `in-app-help.md`
- Attention detection — `attention-detection.md`
- Inbox folders — `inbox-folders.md`
- Source deletions and edits — `source-deletions.md`
- Revoked access wipes the account's data — `revoke-purge.md`
- Images become knowledge (links are never opened) — `media-knowledge.md`
- Corporate policy through managed preferences — `mdm-policy.md`
- Background AI consent — `background-ai-consent.md`
- On This Mac Only (raw Slack, mail and transcripts of ticked sources go to a local model; the owner may let them be sent when it is unavailable) — `local-only-raw-data.md`
- Bulk-read limits + audit log — `bulk-read-limits.md`
- Knowledge search — `knowledge-search.md`
- Confluence knowledge connector — `confluence-knowledge-connector.md`
- Confluence page editing from the chat — `confluence-page-editing.md`
- HTML artifacts and previews — `html-artifacts.md`
- Embedded assistant chats — `embedded-chat.md`
- Chat Redesign — `chat-redesign.md`
- Chat — claude.ai tools — `chat-claude-ai-tools.md`
- Slack send from the chat and the workbench terminal — `slack-send.md`
- Workbench — `workbench.md`
- Multi-folder workbench (folders, sub-sessions, agent messages, merge) — `workbench.md` (its "Multi-folder workbench" entry)
- Agent instructions — `agent-instructions.md`
- Agent coach — `agent-coach.md`
- Tuning session — `tuning-session.md`
- Spec review — `spec-review.md`
- "Not clear?" on each question or step of an ask — a chat that explains that item — `ask-explain-chat.md`
- Watchman — the owner's twin (phase 1 learns and backtests; phase 2 decides for sessions handed to it) — `watchman.md`
- Watchman orchestrator — removed by #3058 (the project console is gone; where each part went, plus history) — `watchman-orchestrator.md`
- Session chat feed — `session-chat-feed.md`
- Diff reviewer / Branch review — `diff-reviewer.md`
- Mobile companion — `mobile-companion.md`
- iPhone Duo — two columns on the inner display — `iphone-duo.md`
- Relay client — `relay-client.md`
- AI chat on the iPhone, over the relay — `iphone-chat.md`
- Unified chat — one Go engine, `chat.sock`, shared ChatUI for the Mac and the iPhone — `unified-chat.md`
- Go hub — `go-hub.md`
- Live link — phone ↔ tower over one socket, optimistic apply — `live-link.md`
- Code navigation in the workbench code viewer — `code-navigation.md`
- Catch-Up — `catchup.md`
- Meeting Transcriber — `meeting-transcriber.md`
- Private meetings and transcript export — `private-meetings.md`
- Memory — `memory.md`
- Google Multi-Account — `google-multi-account.md`
- Slack Multi-Account — `slack-multi-account.md`
- Slack Live — the owner's own Claude/ChatGPT Slack connector — `slack-live.md`
- Slack adaptive sync and Stop syncing — `slack-adaptive-sync.md`
- Slack Full — entry into Full and the retired shared app — `slack-full.md`
- Company setup — one link connects Slack, Google, Atlassian, Linear and Microsoft 365 — `company-setup.md`
- Connect with an agent — `agent-connect.md`
- Jira Multi-Account — `jira-multi-account.md`
- Jira status history + time in status — `jira-changelog.md`
- Jira custom fields discovery & mapping — `jira-custom-fields.md`
- Linear connector — `linear.md`
- Model & Provider Registry — `model-provider-registry.md`
- Adding a harness (LLM transport or session agent) — `adding-a-harness.md`
- GitHub Copilot — an LLM provider and a workbench session agent — `copilot-harness.md`
- Antigravity CLI (`agy`) — an LLM provider and a workbench session agent — `agy-harness.md`
- OpenCode — an LLM provider and a workbench session agent — `opencode-harness.md`
- Menu-Bar Tray + Daemon Lifecycle + CLI Binary Store — `tray-daemon-lifecycle.md`
- Database compaction at launch — `db-compact.md`
- Database encryption — `db-encryption.md`
- Watchtower data out of Time Machine — `time-machine-exclusion.md`
- Files outside the database — `files-outside-db.md`
- Report a Problem — `report-a-problem.md`
- Ideas & Decisions Registry — `ideas-decisions-registry.md`
- Developer Surface — `developer-surface.md`
- Feature Manager — `feature-manager.md`
- Voice Dictation — `voice-dictation.md`
- Target Brief Chat — `target-brief-chat.md`
- Persona Merge — `persona-merge.md`
- Agent Actions — `agent-actions.md`
- Quick Connections — `quick-connections.md`
- Reaction Commands + Inbox Action Strip — `reaction-commands.md`
- Strong-tier cost fixes — `strong-tier-cost-fixes.md`
- Audit fix wave 5 — `audit-fix-wave-5.md`
- Owner identity — `owner-identity.md`
- Tower interface — `tower-interface.md`
- Inbox core — `inbox-core.md`
- Notifications module — `notifications.md`
- Chats with workbench parity (tools, built-ins behind a card, own folder under a file sandbox) — `chat-workbench-parity.md`
- Session decisions journal — `session-decisions.md`
- Agent bus — directory, channels, claims and wakes between a workbench's sessions — `agent-bus.md`
- Agent browser — a WebKit browser inside the Mac app for workbench sessions and the main chat, behind an owner grant — `agent-browser.md`
- Always-on hub — `always-on-hub.md`
- Stream Deck — answering asks from it — `stream-deck.md`
- The daemon's cycle — phases, order, gates, files — `daemon-cycle.md`
- AI pipelines — the path of a model call, tiers, prompts, the digest chain — `ai-pipelines.md`
- The MCP server — modes, tools, guards — `mcp-server.md`

---

## User guide

The user-facing guide lives in `docs/guide/` (start at `docs/guide/README.md`). A user-facing change updates its page in the same PR, following `docs/guide/WRITING.md`. `docs/app-guide.md` is gone.

---

## Build & Test

**Inner loop (while iterating — this is the default, full runs are NOT):**
- Go: test only the touched package — `go test ./internal/<pkg>` (add `-run TestName` to narrow further). The Go build/test cache makes this seconds; never add `-count=1` reflexively, it defeats the cache. The first `go test` after a clean cache compiles the SQLCipher amalgamation (~30 s); `CGO_ENABLED=0` no longer builds. Go builds are trimmed (`-trimpath`) by the Makefile's `export GOFLAGS` (keeps a GOFLAGS you set), the tracked `.claude/settings.json` env (Claude Code's env replaces GOFLAGS, so put extra flags plus `-trimpath` in your own `settings.local.json`), the CI workflows' top-level env and the release scripts; a bare `go` elsewhere still works but keeps a second cache copy per worktree. Tests find files through `os.Getwd()`/`testdata`, never `runtime.Caller`. golangci-lint is the exception: run it through `make lint`/`lint-diff`, which drop `-trimpath` (under it, cached cgo files point at another worktree's sources).
- In a shell without the Claude Code environment, pass `-trimpath` to direct `go build`, `go test` and `go vet` commands. Run Go lint through `make lint`, `make lint-diff` or `bash scripts/lint-go.sh ./internal/<pkg>/...` for a specific package. They keep the lint's build cache in the checkout's own `.build/go-lint/` (gitignored, goes with the worktree; grows by gigabytes a day, `scripts/trim-lint-caches.sh` removes the entries unused for over a day in every worktree). Local `make` test recipes (the phone's too), the test scripts and lint run with `GOMAXPROCS=4` and at low priority (`scripts/local-limits.sh`); do not raise it.
- Swift: always filter — `make test-swift FILTER=<TestClass>` (a regex alternation such as `FILTER='ClassA|ClassB'` works too — the recipe quotes it); a direct `swift build`/`swift test` in `WatchtowerDesktop` also passes `-Xswiftc -enable-incremental-file-hashing`, as every make recipe does: a build with other flags than the last one recompiles everything. An unfiltered `swift test` re-links the whole ML stack and belongs to the gate only. Core-level code lives in `WatchtowerCore` and its tests in `Tests/Core`, which build without the ML stack — prefer testing there when touching Models/Database/pure Services (measured ~0:12 edit→test vs the ~0:35 pre-split baseline; see `docs/superpowers/specs/2026-08-11-local-build-speed-design.md`'s Phase 2 appendix — the shared test bundle still links ML at run time, so the win is in compile time, not in avoiding the link).
- A local `swift test` recipe (`test-swift`, `kit-test`, `chattext-test`, `interface-test`, `chat-test`, `test-swift-strict-pool`, `desktop-shots`) is ended with everything it started after `SWIFT_TEST_LIMIT` seconds (default 1800; the build and the wait for another run's build lock count; exit 124, `scripts/run-limited.sh`): if tests were running, the hung one is among those the output shows as started and not finished. Find the wait without a limit instead of raising the number; a second `make test-swift` in the same checkout only waits for the first one's build lock.
- Mobile Kit: `make kit-test FILTER=<TestClass>` (`WatchtowerKit/`, no ML stack); an unfiltered `make test-swift` runs the Desktop suite and then the whole Kit suite.
- Tower interface: `make gen-interface` rewrites the generated Swift (`WatchtowerInterface/…/Generated/`) and `internal/tower/interface_version.go` from the commands `internal/tower/commands` registers — run it after changing any `internal/tower/api` type or registration (never hand-edit a generated file); `make gen-interface-check` (CI's Go job and `make lint-all`) fails on a stale one. `make interface-test FILTER=<TestClass>` runs the Foundation-only `WatchtowerInterface/` package (its generated `GoldenRoundTripTests` read `internal/tower/api/testdata`); an unfiltered `make test-swift` runs it too. See `docs/features/tower-interface.md`.
- iPhone app: `make mobile-build`, `make mobile-test MOBILE_FILTER=<TestClass>` (CI compiles once with `mobile-build-for-testing` then `mobile-test-without-building`, which runs the classes on `MOBILE_TEST_WORKERS` simulator clones: default 1 = one stream; CI passes 1 too, because on its 3-core runner only one of 3 clones ran tests, and then checks the number of tests with `scripts/mobile-test-count.py`; simulator `SIM`, default `iPhone 18 Pro`; override with one your Xcode has); the `mobile-build/test/build-for-testing/test-without-building/run/shots` recipes build into `WatchtowerMobile/DerivedData` per checkout (not `build/`, which `make app` swaps; `MOBILE_DD=<dir>` changes it, `-derivedDataPath` through `MOBILE_XCB_EXTRA` is refused; `mobile-archive`/`testflight` keep Xcode's global DerivedData), `make mobile-gen` after editing `WatchtowerMobile/project.yml`. Builds are unsigned; tests are signed to run locally with the test-only `WatchtowerMobile/StoreKitTesting.entitlements`; device and archive signing come from the gitignored `WatchtowerMobile/Signing.xcconfig`.
- Stream Deck plugin (`streamdeck/`): `make deck-test` (Node 24+), `make deck-plugin` builds `build/Watchtower.streamDeckPlugin`.
- Lint: `make lint-diff` (issues introduced vs origin/main). Full `make lint` is the gate.

**Go test time budget:** a package's tests take at most 90 s on CI (`COVER_BUDGET` in `scripts/coverage-gate.sh`; `cmd` and `internal/db`: each slice). The Go Coverage job names every package over it, as a warning only for now (`COVER_BUDGET_ENFORCE: "1"` in `ci.yml` makes it fail). `go-test-budget.txt` lists the packages allowed more, with their own limit: make new tests cheaper instead of raising a number or adding a line, and remove a line when CI says so. Seconds from the shard that also runs `cmd` are judged scaled down for the crowding there; the log prints both figures. Check locally with `scripts/coverage-gate.sh --budget <file>` (the output of `go test ./...`, or `<package> <seconds>` lines; only a line that starts with a package, or with `ok` or `FAIL` and a package, must parse, any other is passed over).

**Gate:** full `make test`, `make test-swift` (includes the Kit), `make lint-all` (lints the Desktop, Kit, chat text, interface and phone trees, and runs `make gen-interface-check`); with phone changes also `make mobile-test`; plus every other job in `.github/workflows/*.yml` run locally by its own command (Leak Check included: `scripts/leak-check.sh`, since nothing is pushed before an umbrella merge). Any failure blocks the merge; a job that cannot run locally is named in the report.
- **Inside an umbrella:** no GitHub PR per target and no waiting on CI. The gate runs in the target's worktree before it is merged into the umbrella branch locally (`git merge`), and once more on the umbrella before its single PR into main.
- **Outside an umbrella:** the gate runs before the PR.
- Wherever this file says "before the PR", read it as these gate moments.

**Cache hygiene:** never delete `WatchtowerDesktop/.build` of a worktree in use (`scripts/trim-lint-caches.sh` removes the Swift builds of merged, clean, unlocked worktrees with no process in them once the build is a day old; never the main checkout's); a cold rebuild of the ML dependencies costs minutes (measured 4:24 cold on a loaded machine) plus ~5 GB of disk per worktree. Don't alternate `-c debug`/`-c release` builds in one worktree without need. A worktree gets a package's `.build` only when its task builds that package, copied as an APFS clone (`cp -cR`), never `cp -R`; `du` over-counts clones, `df` is the truth. The `.build` is path-bound, and in today's layout (`.build/out/…`, the swift-build backend) the paths sit in `.build/workspace-state.json` and `.build/manifest.pif`, not in a `.build/*/*/ModuleCache`. They can name any earlier checkout, not just the one you cloned from (seen: main's `.build` pointing at a removed session worktree, so the build failed with "There is no XCFramework found at '…/session-…/…/SQLCipher.xcframework'"). After the clone, replace the old checkout root that `workspace-state.json` names with the new one in both files (`sed -i '' 's#<old root>/#<new root>/#g'`); XCBuildData under `out/` is regenerated. An older `.build` with `.build/<triple>/<config>/ModuleCache` still needs that directory left out of the copy.

**Agent-driven runs (subagent-driven development, fan-out reviews, backlog sweeps).** These rules override a generic skill's defaults in this repo — e.g. an implementer prompt's "run the full suite before committing" means the task-scope checks below, not `go test ./...`. Measured on two 2026-09-26 SDD runs: ~80% of subagent wall-clock was model turns (200–500 per task), the full Go suite ran up to 3× inside one task at ~2 min each, and the machine was swap-thrashing under parallel sessions.
- **Implementers are the `implementer` agent.** A plan task or fix round handed to a subagent goes to `subagent_type: "implementer"` (`.claude/agents/implementer.md`), never `general-purpose`, even when a skill's prompt template says so; fixes the controller applies inline stay inline. It has every tool but Agent, so it is not sent the ~13 KB list of agent types that each subagent with Agent gets on every request (#3169: ~20M tokens a month).
- **Task scope vs phase scope.** An implementer or fix-round subagent runs only the inner loop above for what it touched (`go test ./internal/<pkg>`, `make test-swift FILTER=…`, `make lint-diff`). The full gate (`make test`, `make test-swift`, `make lint-all`, `go test ./cmd/... -timeout 20m`) runs once per plan phase by the controller and once before the PR — never per task, never per edit. A task that changes a cross-package contract (a shared type, a migration, `buildToolRegistry`) names the extra packages it must run in its brief.
- **Review checklist up front.** The implementer brief carries the same checklist the task reviewer gets (the run's reviewer-common file, or `docs/review/review-rules.md` §§ relevant to the task) and the implementer self-reviews against it before hand-back. The independent review still runs; this only moves findings earlier so fewer tasks need a fix round.
- **No polling turns.** A subagent never spends turns on `sleep N`, `jobs; echo tick`, `:` or repeated `tail` of a log: run the command to a log file with an explicit exit code (`cmd > log 2>&1; echo "exit=$?"`), or run it in the background and wait for its completion notification.
- **No re-runs.** A green check is not re-run until its code changes; a red one is re-run only as the failing test (`-run`/`FILTER=`), read from the saved log. A flake gets one `-count=20` repro and its own target. A controller never re-runs what a subagent reported green; the gate still runs in full.
- **Bounded expensive checks.** Never break code to re-check a test already seen red, whatever a skill says; one never seen red gets one break and one `-run`. Fuzzing (`-fuzztime`) and `-race` over big packages run once per task, at the end; `go test -race ./cmd` stays targeted (`-run`).
- **Tests that spawn processes reap them.** A test starting a subprocess (a fake `claude`/`codex` stub, a helper binary) kills its whole process group and waits for it in `t.Cleanup`, including on the timeout/cancel path it is testing — an orphaned stub reparented to PID 1 survives the test run and keeps loading the machine (seen 2026-09-26: stubs from stuck-write cancellation tests alive for 2 h).
- **Tests that create git repositories keep git's background maintenance out.** The package's `TestMain` calls `gittest.DisableBackgroundGit()` (`internal/gittest`) before `m.Run`; otherwise a detached `git maintenance`/`gc --auto` can still be writing into a `t.TempDir` repository when its cleanup runs ("directory not empty").
- **Parallel lanes only when the plan says so.** Plans list each task's dependencies (`Depends on: Task N` or `none`). Independent tasks may run in parallel lanes, each in its own worktree/branch that the controller merges — never two implementers in one working tree. Swift tasks may run in parallel lanes too — the dev machine has the headroom.

## Database & Migrations

Inspect a database with `watchtower db shell` (read-only by default); `sqlite3` cannot read an encrypted file, and a repo-built CLI is refused on the installed app's database.

Schema changes use **goose** migrations — numbered SQL files in `internal/db/migrations/` (`0000N_<name>.sql`, each with `-- +goose Up` / `-- +goose Down`), auto-discovered via `//go:embed` and applied on `db.Open` — under a cross-process flock on `<db>.migrate.lock` when any is pending (a waiter past 2 min gets the retryable `db.ErrMigrationInProgress`; a current file takes no lock). There is **no** hand-edited "schema version" int and PRAGMA `user_version` is legacy (Swift uses it only as a floor check). `CurrentSchemaFormat` in `internal/db/migrations.go` is the migration-engine version, not your schema version — do not bump it for ordinary changes.

**Two Go migrations, as exceptions:** versions 125 and 250 live in `internal/db/migration_00125.go` and `internal/db/migration_00250.go` (registered with goose, no `00125_*.sql` or `00250_*.sql` file — adding one panics with goose's "duplicate version"). 125 is a tolerant repair (#667: adds its columns only when absent, so files where a branch build applied them under 124 still open). 250 is a tolerant rebuild (#2683: `automation_runs` also carries the always-on hub run's columns, index and triggers on files that run already migrated, and plain SQL can neither name them on a new file nor drop them on an existing one). New migrations stay SQL; a Go migration is kept only for such a repair or rebuild, and must declare the tables it touches in `goMigrationTouches` so the schema-drift check (`loadMigrations`) sees it.

When adding a table/column/CHECK, also mirror it into `internal/db/schema.sql` (embedded and injected into the AI prompt), add new tables to `TestAllTablesExist`, and regenerate the snapshot and the generated Swift test schema `WatchtowerDesktop/Tests/Support/TestDatabase+Schema.swift` (`go test ./internal/db/ -run 'TestSchemaGolden|TestDesktopTestSchema' -update`). SQLite has no `ALTER TABLE ... ADD CONSTRAINT`, so expanding an enum CHECK (`feedback.entity_type`, `targets.source_type`, `inbox_items.trigger_type`) requires the table-recreation dance — follow the `add-migration` skill and `internal/db/migrations/00150_builtin_automations.sql` (not `00002`/`00003`, whose foreign-key handling is wrong). **A rebuild runs as one transaction:** `-- +goose NO TRANSACTION`, `PRAGMA foreign_keys = OFF;` (outside any transaction), then the whole create-new/copy/drop/rename/indexes sequence as `BEGIN IMMEDIATE; … COMMIT;` inside one `-- +goose StatementBegin` … `-- +goose StatementEnd` block, then `PRAGMA foreign_keys = ON;`. A failure part-way then leaves the tables as they were; separate `BEGIN`/`COMMIT` statements do not work — the driver drops a connection left inside a transaction between execs (`internal/sqlcipher/wt_session.go`), which rolls it back.

**Transactions start `BEGIN IMMEDIATE`** (`db.Open` sets the driver's `_txlock=immediate`): a write transaction takes the write lock up front and waits for it under `busy_timeout`, instead of failing mid-transaction with `SQLITE_BUSY_SNAPSHOT` (517) when another process commits between its first read and first write (WAL never applies `busy_timeout` to that upgrade). A transaction that only reads should use `BeginTx(ctx, &sql.TxOptions{ReadOnly: true})` (stays deferred, never blocks a writer) — on a `query_only` handle (`SetReadOnly`, dev-mode MCP) plain `Begin()` is refused outright. The trade-off: a write transaction now holds the write lock from its first statement, so keep slow reads and renders out of it (render first, then open the tx for the writes only).

**Write transactions are measured** (`internal/db/lockmetrics` in every Go process, `DBLockMetrics.swift` on the Desktop writer): a write transaction (or a Go autocommit write) that waits for or holds the write lock 200 ms or more, and every `SQLITE_BUSY`, lands in `<workspace>/dblock.jsonl` with its call site; `watchtower db lockstats` summarises it. Hooks fail after 1 s or 500 ms of waiting, so keep write transactions short — no network, LLM calls or slow renders inside one. See [docs/features/db-lock-metrics.md](docs/features/db-lock-metrics.md).

The repeatable dev flows (migration, new AI prompt, new pipeline end-to-end, new Desktop tab) are documented as project skills in `.claude/skills/` (`add-migration`, `add-ai-prompt`, `add-pipeline`, `add-desktop-feature`). Use them; they encode the load-bearing steps and gotchas.

---

## Public repo hygiene

This repository is public. Never copy live-install data into it — tests, fixtures, docs, plans, audits and reports alike: no real Slack/Google/Jira ids, corp mail domains or workspace/company names, personal or colleague emails and names, usage stats read off a live database, or local absolute paths. Use placeholders (`<corp-workspace>`, `<corp-domain>`, `<owner-slack-id>`, "colleague A") and neutral samples (`acme`, `example.com`); an agent auditing the owner's live install redacts before writing anything into the repo. Run `make hooks` once per clone: the pre-push hook runs `scripts/leak-check.sh` over the commits being pushed (a private denylist at `~/.config/watchtower/leak-denylist`, plus generic patterns for Slack ids and non-allowlisted email domains); CI's "Leak Check" job runs the same scan over every PR. A deliberate fake that trips a generic pattern carries `leak-check:allow` on its line; a denylist hit has no override. The scan covers each pushed commit's added lines (a merge's conflict-resolution lines included), its message, and its author/committer identity. Known limits: binary files and file paths are not scanned, a generic `/Users/<user>/…` path is not flagged, and a branch that predates the hook has no `scripts/git-hooks/pre-push`, so pushing it runs no check.

---

## Behavior Inventory

Behavioral contracts that must not be modified without explicit owner approval are catalogued in `docs/inventory/`. Before touching code in any module covered by inventory, read the corresponding file and treat each entry as load-bearing.

Module → file mapping is in [docs/inventory/README.md](docs/inventory/README.md).

If a proposed change would weaken or break a guard test, **stop and ask the owner** before proceeding. Do not "improve" a guard test by relaxing its assertions, renaming it out of the `Test<Module>NN_` convention, or splitting it into multiple weaker tests.

House conventions for Desktop code (Swift lifecycle/state patterns, Go↔Swift dual-path contracts, error handling, test expectations) are in the "Swift / Desktop conventions" section of [docs/review/review-rules.md](docs/review/review-rules.md) — read it before writing or reviewing anything under `WatchtowerDesktop/`. Rules there are promoted from recurring `docs/review/review-lessons.md` findings; the lessons file itself is the judge's calibration log, not required reading for feature work.

New Desktop screens are built from the design kit in `WatchtowerDesktop/Sources/DesignKit/` (`make design-gallery` opens every component in its own window, never inside the app); read [docs/design/desktop-style-guide.md](docs/design/desktop-style-guide.md) first (lint-enforced rules, and `make desktop-shots DESKTOP_SHOTS=<dir>` to look at your screen before review).
