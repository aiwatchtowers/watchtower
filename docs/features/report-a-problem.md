# Report a Problem

Watchtower has no telemetry and no crash service. Help → **Report a Problem…** opens the GitHub bug form filled with what the app can work out itself; the user sees every character and submits it on GitHub. The app uploads nothing. Guide: [Report a problem](../guide/troubleshooting/README.md#report-a-problem). Contract: [DIAG-01](../inventory/diagnostics.md) (kinds, counts, states and error classes only). Design: `docs/superpowers/specs/2026-11-04-report-a-problem-design.md`; its template and Inputs table hold the exact vocabulary.

## One source: `watchtower diagnostics`

`watchtower diagnostics [--json] [--app-version <v>] [--iphone on|off]` (`cmd/diagnostics.go`) composes the whole summary. The Desktop shows its `text` verbatim and builds no line of its own. A terminal run prints the same text without the app version and the `iPhone companion` part, which only the app passes in.

`internal/diagnostics`:

| File | What |
|---|---|
| `text.go` | every fixed text, pinned by `TestDiagnosticsText_Pinned` against `testdata/text.golden` |
| `lines_config.go` | `Resolve`, and the config, workspace, AI and features lines |
| `lines_local.go` | version, machine, policy, iPhone, daemon, logs |
| `lines_db.go`, `sources.go` | `Opener`, `ReadDB` (its own queries) and the Sources mapping |
| `crash.go`, `errorclass.go` | the crash scan; `ErrorClass` |
| `runner.go`, `report.go` | stages, budgets, `Report.Text()` and `Report.JSON()` |

- **Text:** one fact per line, in this order: version, machine, `Config:`, `Workspace:` (only when none resolves), `AI:`, `Features on:`, `Sources:`, `Daemon:`, `Recent errors`, `Crash:`, `Logs:`, `Database:`, and `Partial report:` only when partial.
- **`--json`** keys are pinned: `text`, `version`, `macos`, `chip`, `provider`, `sources`, `flavor`, `partial`. It is the last stdout line.
  - `provider` is the form option of the preferred provider, taken from the provider registry (`ReportOption`). It can be filled while the config is invalid, as long as the preferred provider is still recognised. So never test config validity by an empty `provider`.
  - `flavor` is `default` or `corp`, always filled. Release builds are always `default`; `corp` only names a hand-built binary. The Desktop decodes it and ignores it.
- **Exit code** is 0 once the command starts. A failing input prints `unknown (<reason>)` in its own part only. Every part and every up-front step has its own `recover`: a panic prints `unknown (internal error)` there.

### It writes nothing

The command must not change the database or the config:

- It has its own no-op `PersistentPreRunE`: no schema upgrade, no config rewrite. `Execute()` skips the stale-temp sweep for it (`shouldSweepTemp`).
- It does not migrate feature gates. `config.FeatureMigrationPending` reads, and an unmigrated config is evaluated on an in-memory copy; the line then ends with ` (not yet migrated)`.
- `daemon.PeekProcess` leaves a stale pid file alone. `lockmetrics.Configure("")` keeps `dblock.jsonl` untouched.
- `db.OpenExistingContext` opens `mode=rw` with `query_only`, runs no migration and sets `NoCheckpointOnClose`. If the driver does not confirm that guard, the command reads nothing and does not retry.
- SQLite itself may still touch the `-shm` file, or create an empty `-wal`/`-shm` pair on a cleanly stopped install. The main file stays byte-identical, even with a left-over WAL.
- It is a no-content command in the CLI audit (`cliNoContentCommands`): no audit line, and no refusal under an AI agent.

Guards: `TestDiagnostics_WritesNothing`, `TestDiagnostics_LeftOverWALMainFileUntouched`, `TestConnector_NoCheckpointOnClose`, `TestPeekProcess_LeavesStalePIDFile`.

### Inputs and failures

- **Order:** config path → config → data root → workspace. The first failing step prints its own line, and every dependent part repeats its reason. Exceptions: a failed workspace step makes the dependent parts say `no workspace`; a missing home directory or an unreadable config prints no `Workspace:` line.
- The command never calls `config.WorkspaceDir()` or `DBPath()`: they `log.Fatalf` without a home directory.
- **Workspace:** `--workspace` wins over `active_workspace`; else the only workspace found. Names are never printed.
- **AI:** environment `WATCHTOWER_AI_PROVIDER`, then the file, then the default. An invalid config is read again raw, to name the preferred provider and say `reserve invalid` or `provider settings invalid`. No raw value is printed.
- **Sources:** one grouped read per account table. A `removed` account is never counted, `enabled = 0` is `off`, an unknown status is `unknown state`, a missing table makes only that kind `unknown`. Outlook maps to the form's `Email over IMAP` checkbox; CalDAV/ICS and Quick Connections have none. `TestDiagnostics_AccountTablesMapped` fails on a new `%_accounts` table without a mapping.
- **iPhone:** the Desktop passes `on` when the hub's last status is not `off` and the policy's `MobileSync` is not `off`; `off` before the first status.
- **Daemon:** the last finished cycle comes from `last_sync.json`. It reads `running` when the daemon is confirmed alive and `sync_progress.json` is fresh.
- **Recent errors:** the last 20 failed `pipeline_runs` as time, pipeline name and class, plus a `sync` row from `last_sync.json`. A pipeline name prints only when it looks like a code constant, else `unknown`. `ErrorClass` tests in a fixed order; HTTP codes count only in a status form. The message itself is never printed.
- **Database:** an encrypted file whose key cannot be had prints `key (<code>)`, the code of `classifyKeyError` ([db-encryption.md](db-encryption.md)).
- **Crash:** the scan reads `watchtower.log`, `watchtower.log.1` and `daemon.log`. A crash is a `panic: ` or `fatal error: ` line followed within 5 lines by a goroutine header (a `runtime stack:` line extends the window to 200). The time is the nearest earlier log line, the place the first `watchtower/` frame, printed only if it reads as a Go function name (`frameFunction`). Panics land in `watchtower.log`, because the detached daemon's stderr follows that file (`followStderr`).

### Budgets

| What | Limit | Then |
|---|---|---|
| database, from before the open | 4 s; the report stops waiting at 4.5 s; 500 ms busy timeout per statement | unread parts: `unknown (database busy)` |
| crash scan, all three files | 2 s | the line says how far the scan got |
| everything, up-front reads included | 8 s | `unknown (timed out)` |

Any of these makes the report `partial`, and the last line names each reason once. The worst normal case is about 7 s, inside the Desktop's 10 s CLI timeout. The up-front reads run in their own goroutine (`startDiagPrep`), so that a hung one cannot pass the hard stop. Guards: `TestDiagnostics_BusyDatabaseFinishesInTime`, `TestDiagnostics_InputFailures`.

## Desktop

`WatchtowerDesktop/Sources/WatchtowerCore/Services/ReportProblem/`: `DiagnosticsAnswer` decodes the **last** non-empty stdout line, `ReportProblemCopy` holds every string, `ReportProblemLink` builds the link, `ReportProblemModel` holds the state. The view owns no logic. `AppState+ReportProblem.swift` owns the windows.

- **Run:** a failure (no CLI, timeout, non-zero exit, unreadable answer) shows the reason, **Retry** and the app and macOS versions. A partial report counts as ready. A second open or Retry while collecting starts no second process. Every collection resolves the CLI and the hub status again.
- **Window:** the sheet belongs to one main window (`ReportProblemModel.presentingWindow`): the key one, else the front visible one, else a minimized one, else a new one. Other windows never present or close it.
- **Link:** `issues/new?template=bug_report.yml` with `title`, `version`, `macos`, `chip`, `provider`, `actual` and `logs`. Limits: title 80 characters, `actual` 2 000, the encoded URL aims at 6 000. Over that, `logs` becomes a paste hint, then `actual` is cut, and the sheet offers **Copy Report**. The title is never cut for the URL, so 6 000 is a target, not a guarantee.
- **Rules:** **Open GitHub Issue** is off while the text is blank. Only **Copy Report** and **Copy Link** write the clipboard. The sheet keeps its text after Open; nothing stays after it closes.

## Dual paths

- Issue form `.github/ISSUE_TEMPLATE/bug_report.yml` ids and options ↔ Go mappings (`TestDiagnostics_FormOptions`) ↔ Swift link keys (`testLinkKeysMatchForm`). Renaming a field id or an option breaks both.
- `Report.JSON()` ↔ `DiagnosticsAnswer` (`TestReport_JSONKeys`, `testDecodesPinnedKeys`).
- `OpenExistingContext` shares its DSN and ping path with `OpenExisting` and `OpenExistingRW`, but only it sets `NoCheckpointOnClose`. `PeekProcess` and `FindProcess` share `resolveProcess`.

## Limits

- GitHub only; nothing for people without an account, and nothing on the iPhone. No duplicate search.
- GitHub cannot prefill checkboxes, so the source kinds are in the `Sources:` line. The chip and provider need the exact option label; an unlisted chip is `Other`.
- Account sign-in problems show as states in `Sources:`, not in Recent errors.
- The "Crash Log" tab in Settings → Logs shows `daemon.log`, while panics are in the Sync Log.
