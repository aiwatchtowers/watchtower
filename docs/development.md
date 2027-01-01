# Development details

What lies behind the rules in [CLAUDE.md](../CLAUDE.md): build flags, slow or hung tests, a worktree's caches, the phone's recipes, write transactions. Read the part you need.

## Go

- `CGO_ENABLED=0` does not build. The first `go test` after a clean cache compiles the SQLCipher amalgamation (about 30 s).
- **`-trimpath` keeps one build cache for all worktrees.** It is set by the Makefile's `export GOFLAGS` (which keeps a `GOFLAGS` you set), the `env` of the tracked `.claude/settings.json`, the CI workflows and the release scripts. Claude Code's env replaces `GOFLAGS`, so put extra flags plus `-trimpath` in your own `settings.local.json`. In any other shell pass `-trimpath` to `go build`, `go test` and `go vet`; without it they work, but keep a second cache copy per worktree.
- Tests find files through `os.Getwd()` or `testdata`, never `runtime.Caller`.
- **Lint is the exception to `-trimpath`:** under it, cached cgo files point at another worktree's sources. `make lint`, `make lint-diff` and `bash scripts/lint-go.sh ./internal/<pkg>/...` drop the flag. Their cache is the checkout's own `.build/go-lint/` (gitignored, grows by gigabytes a day); `scripts/trim-lint-caches.sh` removes entries unused for over a day in every worktree.
- Local `make` test recipes, the test scripts and lint run with `GOMAXPROCS=4` and at low priority (`scripts/local-limits.sh`). Do not raise it.

## Go test time budget

A package's tests take at most 90 s on CI (`COVER_BUDGET` in `scripts/coverage-gate.sh`; for `cmd` and `internal/db`, each slice).

- The Go Coverage job names every package over it. This is a warning; `COVER_BUDGET_ENFORCE: "1"` in `ci.yml` would make it fail.
- `go-test-budget.txt` lists the packages allowed more, each with its own limit. Make new tests cheaper instead of raising a number or adding a line, and remove a line when CI says so.
- Seconds from the shard that also runs `cmd` are scaled down for the crowding there; the log prints both figures.
- Check locally with `scripts/coverage-gate.sh --budget <file>`. The file is the output of `go test ./...`, or `<package> <seconds>` lines; other lines are ignored.

## Swift on the Mac

- An unfiltered `swift test` links the whole ML stack again, so it belongs to the gate only.
- A direct `swift build` or `swift test` in `WatchtowerDesktop` also passes `-Xswiftc -enable-incremental-file-hashing`, as every make recipe does: a build with other flags than the last one compiles everything again.
- `WatchtowerCore` and `Tests/Core` compile without the ML stack. Prefer them for Models, Database and pure Services. The shared test bundle still links ML, so the gain is in compile time.
- **Time limit.** A local `swift test` recipe (`test-swift`, `kit-test`, `chattext-test`, `interface-test`, `chat-test`, `test-swift-strict-pool`, `desktop-shots`) is ended with everything it started after `SWIFT_TEST_LIMIT` seconds: default 1800, exit 124 from `scripts/run-limited.sh`. The build and the wait for another run's build lock count. If tests were running, the hung one is among those shown as started and not finished. Find the wait that has no limit instead of raising the number.
- A second `make test-swift` in the same checkout only waits for the first one's build lock.

## Tower interface

`make gen-interface` rewrites the generated Swift (`WatchtowerInterface/…/Generated/`) and `internal/tower/interface_version.go` from the commands that `internal/tower/commands` registers. `make gen-interface-check` (CI's Go job and `make lint-all`) fails on a stale file. `make interface-test FILTER=<TestClass>` runs the Foundation-only `WatchtowerInterface/` package, whose generated `GoldenRoundTripTests` read `internal/tower/api/testdata`. See [tower-interface.md](features/tower-interface.md).

## iPhone app

- `make mobile-build`, `make mobile-test MOBILE_FILTER=<TestClass>`. `make mobile-gen` after editing `WatchtowerMobile/project.yml`.
- The simulator is `SIM`, default `iPhone 18 Pro`; override it with one your Xcode has.
- **CI** compiles once with `mobile-build-for-testing`, then runs `mobile-test-without-building` and checks the number of tests with `scripts/mobile-test-count.py`. `MOBILE_TEST_WORKERS` above 1 spreads the classes over that many simulator clones. The default is 1, one stream without clones, and CI passes 1 too: on its 3-core runner only one of three clones ran tests.
- **Build folder.** The recipes build into `WatchtowerMobile/DerivedData` of the checkout, not `build/`, which `make app` swaps. `MOBILE_DD=<dir>` changes it; `-derivedDataPath` through `MOBILE_XCB_EXTRA` is refused. `mobile-archive` and `testflight` keep Xcode's global DerivedData.
- **Signing.** Builds are unsigned. Tests are signed to run locally with the test-only `WatchtowerMobile/StoreKitTesting.entitlements`. Device and archive signing come from the gitignored `WatchtowerMobile/Signing.xcconfig`. More: [mobile-companion-build.md](features/mobile-companion-build.md).

## Worktrees and `.build`

- A cold rebuild of the ML dependencies costs minutes and about 5 GB of disk per worktree. `scripts/trim-lint-caches.sh` removes the Swift builds of merged, clean, unlocked worktrees with no process in them once the build is a day old, never the main checkout's.
- Do not alternate `-c debug` and `-c release` builds in one worktree without need.
- Give a worktree a package's `.build` only when its task builds that package. Copy it as an APFS clone (`cp -cR`), never `cp -R`. `du` over-counts clones; trust `df`.
- **After the clone, repair the paths.** `.build/workspace-state.json` and `.build/manifest.pif` hold absolute paths, which can name any earlier checkout, not only the one you copied from. A wrong one fails with "There is no XCFramework found at …". Replace the old checkout root that `workspace-state.json` names in both files: `sed -i '' 's#<old root>/#<new root>/#g'`. XCBuildData under `out/` is regenerated.
- An older `.build` with `.build/<triple>/<config>/ModuleCache` needs that directory left out of the copy.

## Migrations at open

`db.Open` applies pending goose migrations under a cross-process lock on `<db>.migrate.lock`. A process that waits longer than 2 minutes gets the retryable `db.ErrMigrationInProgress`. A current file takes no lock. PRAGMA `user_version` is legacy: Swift uses it only as a floor check. How to write a migration, a table rebuild included: the `add-migration` skill.

## Transactions

- `db.Open` sets the driver's `_txlock=immediate`. A write transaction takes the write lock at its start and waits for it under `busy_timeout`. Otherwise it could fail part-way with `SQLITE_BUSY_SNAPSHOT` (517) when another process commits between its first read and first write; WAL never applies `busy_timeout` to that upgrade.
- The price: the lock is held from the first statement. Do slow reads and renders first, then open the transaction for the writes only.
- A transaction that only reads uses `BeginTx(ctx, &sql.TxOptions{ReadOnly: true})`, which stays deferred and never blocks a writer. On a `query_only` handle (`SetReadOnly`, dev-mode MCP) a plain `Begin()` is refused.
- **Measured.** A write transaction or Go autocommit write that waits for or holds the lock 200 ms or more, and every `SQLITE_BUSY`, lands in `<workspace>/dblock.jsonl` with its call site. `watchtower db lockstats` summarises it. Hooks give up after 1 s or 500 ms of waiting. See [db-lock-metrics.md](features/db-lock-metrics.md).

## Leak check

- The pre-push hook (`make hooks`, once per clone) runs `scripts/leak-check.sh` over the commits being pushed; CI's Leak Check job runs the same scan over every PR.
- It uses a private denylist at `~/.config/watchtower/leak-denylist`, plus generic patterns for Slack ids and for email domains outside its allowlist.
- It covers each commit's added lines (a merge's conflict resolutions included), its message, and its author and committer identity.
- A deliberate fake that trips a generic pattern carries `leak-check:allow` on its line. A denylist hit has no override.
- **Limits.** Binary files and file paths are not scanned. A generic `/Users/<user>/…` path is not flagged. A branch older than the hook has no `scripts/git-hooks/pre-push`, so pushing it runs no check.
