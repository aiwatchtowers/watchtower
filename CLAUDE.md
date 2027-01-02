# Watchtower — Developer Notes

- **Go module** `watchtower`: Go 1.26, CLI, daemon and hub. SQLite through an in-repo SQLCipher build of `mattn/go-sqlite3` (`internal/sqlcipher`, cgo). New macOS workspaces are encrypted with a key bound to the Mac (`internal/dbkey`).
- **Mac app** `WatchtowerDesktop/`: SwiftUI, Swift 5.10 language mode, macOS 14+; building needs a Swift 6+ toolchain (Xcode 16+). GRDB through our SQLCipher fork (`aiwatchtowers/GRDB.swift`), pinned exactly, the same pin in the Kit and the phone.
- **iPhone app** `WatchtowerMobile/`: SwiftUI, iOS 17+, xcodegen `project.yml` with the generated `.xcodeproj` committed. Shared packages: `WatchtowerKit/`, `WatchtowerInterface/`, `WatchtowerChat/` (chat wire models and views of both apps), `WatchtowerChatText/`.

## Find the document first

Before you touch an area, read its feature note and its contract.

- **How a feature works:** `docs/features/`, one note per feature, large ones split into parts. The index is [docs/features/README.md](docs/features/README.md), about 40 KB: do not read it whole. `grep -i` it for one word of the feature, not a phrase. For a type, table or command name `grep -rl` the folder and `docs/inventory/`; when many notes match, take the one whose file name or index line names the thing (`agent_actions` → `agent-actions.md`). No hit: find the package in the module map, then search the index for that module.
- **What must not change:** `docs/inventory/`, mapped by module in its [README](docs/inventory/README.md).
- **Which modules exist and how critical they are:** [docs/modules.md](docs/modules.md).
- **Every other document, and the rules for writing one:** [docs/README.md](docs/README.md).
- **Build, test and database details behind the rules below:** [docs/development.md](docs/development.md).

Update documents in the change that makes them untrue: the feature note, its line in the index (a new note adds one), the map when a module appears or goes, and for a user-facing change its page in `docs/guide/`, following `docs/guide/WRITING.md`.

Flows with their own project skill in `.claude/skills/`: `add-migration`, `add-ai-prompt`, `add-pipeline`, `add-desktop-feature`. Use them.

## Behavior Inventory

`docs/inventory/` lists behavioral contracts that must not be modified without explicit owner approval. Before touching code in a module it covers, read the file and treat each entry as load-bearing.

If a proposed change would weaken or break a guard test, **stop and ask the owner** before proceeding. Do not "improve" a guard test by relaxing its assertions, renaming it out of the `Test<Module>NN_` convention, or splitting it into weaker tests.

## Desktop code

- House conventions (Swift lifecycle and state, Go↔Swift dual paths, error handling, tests) are in "Swift / Desktop conventions" of [docs/review/review-rules.md](docs/review/review-rules.md). Read it before writing or reviewing anything under `WatchtowerDesktop/`.
- New screens are built from the design kit in `WatchtowerDesktop/Sources/DesignKit/`. Read [docs/design/desktop-style-guide.md](docs/design/desktop-style-guide.md) first. `make design-gallery` opens every component; `make desktop-shots DESKTOP_SHOTS=<dir>` shows your screen before review.

## Build & Test

**Inner loop: the default while iterating. Full runs are not.**

- **Go:** only the touched package, `go test ./internal/<pkg>` (`-run TestName` to narrow). Never add `-count=1` by reflex: it defeats the cache. Tests find files through `os.Getwd()` or `testdata`, never `runtime.Caller`. Outside Claude Code's environment pass `-trimpath` to `go build`, `go test` and `go vet`.
- **Go lint:** `make lint-diff` (new issues against origin/main), or `bash scripts/lint-go.sh ./internal/<pkg>/...`. Never run golangci-lint directly. `lint-diff` does not check Swift: use `make lint-swift`.
- **Swift:** always filter, `make test-swift FILTER=<TestClass>` (`FILTER='ClassA|ClassB'` works). Prefer `WatchtowerCore` and `Tests/Core` for Models, Database and pure Services: they compile without the ML stack. A direct `swift build` or `swift test` in `WatchtowerDesktop` needs `-Xswiftc -enable-incremental-file-hashing`, or everything compiles again.
- **Kit, chat and chat text:** `make kit-test`, `make chat-test`, `make chattext-test`, each with `FILTER=<TestClass>`.
- **Tower interface:** after changing any `internal/tower/api` type or registration run `make gen-interface`. Never edit a generated file by hand; the gate fails on a stale one. Tests: `make interface-test FILTER=<TestClass>`.
- **iPhone:** `make mobile-build`, `make mobile-test MOBILE_FILTER=<TestClass>`, and `make mobile-gen` after editing `project.yml`.
- **Stream Deck plugin** (`streamdeck/`, Node 24+): `make deck-test`, `make deck-plugin`.
- A Swift run that ends with exit 124 hit its time limit: find the hung test, do not raise the limit.
- A Go package's tests take at most 90 s on CI. Make new tests cheaper; do not raise a number in `go-test-budget.txt` or add a line.

**Gate:** full `make test`, `make test-swift` (the Kit, chat, chat text and interface packages included) and `make lint-all`; with phone changes also `make mobile-test`; plus every other job in `.github/workflows/*.yml`, run locally by its own command, `scripts/leak-check.sh` included. Any failure blocks the merge. Name in the report each job that cannot run locally.

- **Inside an umbrella:** no GitHub PR per target and no waiting on CI. The gate runs in the target's worktree before it is merged into the umbrella branch locally (`git merge`), and once more on the umbrella before its single PR into main.
- **Outside an umbrella:** the gate runs before the PR. "Before the PR" in this file means these moments.

**Worktrees:** never delete `WatchtowerDesktop/.build` of a worktree in use: a cold rebuild costs minutes. Copy a `.build` only for a package the task builds, as an APFS clone (`cp -cR`), then repair its paths as [docs/development.md](docs/development.md) says.

## Agent-driven runs

These rules override a generic skill's defaults here. "Run the full suite before committing" in an implementer prompt means the task-scope checks below.

- **Implementers are the `implementer` agent.** A plan task or fix round handed to a subagent goes to `subagent_type: "implementer"`, never `general-purpose`, even when a skill's template says so. Fixes the controller applies inline stay inline.
- **Task scope and phase scope.** An implementer or fix-round subagent runs only the inner loop for what it touched, and the lint for its language. The controller runs the full gate (`make test`, `make test-swift`, `make lint-all`, `go test ./cmd/... -timeout 20m`) once per plan phase and once before the PR, never per task or edit. A task that changes a cross-package contract (a shared type, a migration, `buildToolRegistry`) names the extra packages to run in its brief.
- **Review checklist up front.** The implementer's brief carries the checklist the task reviewer gets (the run's reviewer-common file, or the relevant sections of `docs/review/review-rules.md`), and the implementer reviews against it before handing back. The independent review still runs.
- **No polling turns.** A subagent never spends turns on `sleep N`, `jobs; echo tick`, `:` or repeated `tail` of a log. Run the command to a log file with an explicit exit code (`cmd > log 2>&1; echo "exit=$?"`), or in the background and wait for its notification.
- **No re-runs.** A green check is not run again until its code changes. A red one is run again only as the failing test, read from the saved log. A flake gets one `-count=20` repro and its own target. A controller never re-runs what a subagent reported green; the gate still runs in full.
- **Bounded expensive checks.** Never break code to re-check a test already seen red, whatever a skill says; one never seen red gets one break and one `-run`. Fuzzing (`-fuzztime`) and `-race` over big packages run once per task, at the end. `go test -race ./cmd` stays targeted (`-run`).
- **Tests reap what they start.** A test that starts a subprocess kills its whole process group and waits for it in `t.Cleanup`, also on the timeout or cancel path it tests. An orphaned stub outlives the run and loads the machine.
- **Tests that create git repositories** call `gittest.DisableBackgroundGit()` (`internal/gittest`) in the package's `TestMain` before `m.Run`. Otherwise a detached `git maintenance` can still be writing when the temp folder is removed.
- **Parallel lanes only when the plan says so.** Plans list each task's dependencies (`Depends on: Task N` or `none`). Independent tasks, Swift ones too, may run in parallel lanes, each in its own worktree and branch that the controller merges. Never two implementers in one working tree.

## Database & Migrations

- **Inspect** a database with `watchtower db shell` (read-only by default). `sqlite3` cannot read an encrypted file, and a repo-built CLI is refused on the installed app's database.
- **Schema changes** are goose migrations in `internal/db/migrations/`, written with the `add-migration` skill. There is no schema version to edit by hand; do not bump `CurrentSchemaFormat`, which is the engine's version. Never edit a migration that is in main: add a new one.
- **Mirror every new table, column or CHECK** into `internal/db/schema.sql` (it goes into the AI prompt), add new tables to `TestAllTablesExist`, and regenerate the snapshot and the Swift test schema: `go test ./internal/db/ -run 'TestSchemaGolden|TestDesktopTestSchema' -update`.
- **Expanding an enum CHECK means rebuilding the table**, as one transaction with foreign keys off. Follow the skill and `00150_builtin_automations.sql`, not `00002` or `00003`, whose foreign-key handling is wrong.
- **Versions 125 and 250 are Go migrations**, a tolerant repair and a tolerant rebuild. New ones stay SQL; a Go migration only for such a case, with its tables declared in `goMigrationTouches`.
- **Write transactions start `BEGIN IMMEDIATE`** and hold the write lock from their first statement. Keep them short: no network, LLM calls, slow reads or renders inside one. A read-only transaction uses `BeginTx(ctx, &sql.TxOptions{ReadOnly: true})`.

## Public repo hygiene

This repository is public. Never copy live-install data into it: tests, fixtures, docs, plans, audits and reports alike. No real Slack, Google or Jira ids, corp mail domains, workspace or company names, personal or colleague emails and names, usage stats read off a live database, or local absolute paths. Use placeholders (`<corp-workspace>`, `<corp-domain>`, `<owner-slack-id>`, "colleague A") and neutral samples (`acme`, `example.com`). An agent auditing the owner's live install redacts before writing anything into the repo.

Run `make hooks` once per clone: the pre-push hook scans the commits with `scripts/leak-check.sh`, and CI scans every PR. A deliberate fake that trips a generic pattern carries `leak-check:allow` on its line; a denylist hit has no override. The scan has gaps (binary files, file paths, home folder paths), so a green one is not proof.
