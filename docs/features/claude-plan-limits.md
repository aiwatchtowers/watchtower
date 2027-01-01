# Subscription plan limits

**Usage → Plans**, the menu bar and the iPhone show how much of each AI subscription is used: Claude, Codex and Antigravity. Each one has its current windows, a history and a forecast up to the window's reset. Reading the limits makes no model call, so it needs no background AI consent. Percentages of different limits are never added up. OpenCode has no plan of its own, so it is not here.

Feature id `claude-plan-limits`, config key `plan_usage.enabled`, on by default. Spec: `docs/superpowers/specs/2026-11-01-plans-codex-design.md`. Contracts: PLANUSAGE-01..03 in `docs/inventory/plan-usage.md`. For the user: [plans](../guide/features/plans.md). Code: `internal/planusage`, readers in `internal/harness/<agent>`.

## The readers

Watchtower asks the installed CLI. It never reads, refreshes or writes a credential, and never calls a provider's usage endpoint (PLANUSAGE-01, PLANUSAGE-02). Each child process runs under a time and output limit in a neutral folder, and its process group is ended on success, failure, timeout and cancel.

**Claude** (`internal/harness/claude/usage.go`): `claude -p` with stream-json in and out, and one control request, `get_usage`. The numbers are those of Claude Code's `/usage`. The request is experimental, so an answer it does not know becomes `unsupported_cli`.

- `claude.UsageCommand` (`usagepath.go`) finds the CLI on every poll: a configured `claude_path`, else the inherited PATH, the login shell's PATH, well-known install folders, then the folders of node version managers. The child gets a PATH with all of them, so a CLI that starts with `#!/usr/bin/env node` finds node.
- The login shell has 5 s. Its answer is cached; after a miss it is asked again every 5 minutes at most, so a CLI installed later is found without a restart.

**Codex** (`internal/harness/codex/usage.go`): the CLI's app-server over JSON-RPC, with only `initialize`, `account/read` and `account/rateLimits/read`. It starts no thread, no login and no reset credit, and it does not read `auth.json`. Its PATH gets the known tool folders (`codex.RuntimePATH`), without a login shell, so a folder that only a shell profile adds is not found.

- `rateLimitsByLimitId` wins over the older `rateLimits` when it is not empty.
- The length of a window comes from `windowDurationMins`, never from its position. A missing window is not invented, and a malformed one is a parse failure, not 0 %.
- `ordinaryUsageAllowed: false` in the answer puts "usage is currently restricted" above every limit and forecast message, also when the percentages look free.

**Other agents** come from their harness module. A module with a `harness.PlanUsage` facet and a `plan_usage` row in its presentation becomes a source with no other line of code (`ModuleSources`). Today that is Antigravity: `agy usage --json` ([agy-harness.md](agy-harness.md)).

- The module returns `harness.UsageBucket` values. A 5-hour window goes to the `session` group and a 7-day one to `weekly`. Only windows in the answer are shown. A bucket without its remaining share is `format`. The key `weekly` is Antigravity's own word; `5h` is a guess, because no account with that window was seen.
- `plan_usage.optional` marks a source that the owner may not have. Until its first good reading it raises no attention line, is left out of the headline and of the phone, and does not fail `usage plans --now` for `all` (`planusage.NeverRead`, in Swift `PlansScreenProvider.isAbsent`). Its own card still says what is wrong. After the first reading its failures count like any other's.
- What Antigravity answers when a limit stops a call is not known. The `fail-quota` transport tests use invented wording.

**Reason codes:** `cli_missing`, `unsupported_cli`, `no_credentials`, `unsupported_auth` (an API key), `cloud_bedrock`, `cloud_vertex`, `cloud_foundry`, `network`, `parse`, `timeout`, `cancelled`, and for modules `failed` and `format`. Antigravity signed out reads as `failed`, like any other failure of its command. With an API key or a cloud provider plan limits do not apply, and the app says so. Lasting states are logged once per change, not on each poll.

## Whose numbers

- **Codex** rows are scoped by a SHA-256 of the Codex home and the account id from the same answer, so one account never shows another's history. An answer without an account shows its numbers but stores no samples and has no forecast. A failed read that cannot confirm the account hides the stored numbers.
- **Claude and Antigravity** answers name no account. Their rows have an empty scope, and after a switch of account the old numbers stay until the next good read.
- Raw ids, emails, credentials and the CLI's stderr never reach storage errors, the plot JSON or the public output.

## Polling and writers

- Each source polls alone (`poller.go`): first after 10 s, then every 5 minutes. After a failure it waits 5, 10, 20, then 30 minutes. One source's failure never delays another.
- Every writer takes the lock file `.plan-usage-<provider>.lock` in the workspace: the daemon, a manual refresh, the old Claude command and the write of the disabled state. The files are never deleted or replaced. The poller skips a cycle when the lock is busy, without a status and without counting a failure.
- A manual refresh waits up to 20 s for the lock inside 45 s in all. Under the lock it checks the feature and the snapshot again, then reads once. The Desktop joins refreshes of one provider.
- The read happens outside SQL transactions. A cancel during the write rolls back and does not change the back-off.
- With the feature off nothing polls, and a manual refresh only reads what is stored.

## Storage

- `plan_usage_status` has one row per provider (the harness id). `plan_usage_samples` is keyed by provider, scope, limit and time, and is kept for 8 days. Each writer touches and prunes only its own provider.
- Codex writes its status and samples in one transaction. Claude writes samples first, then the status with the limits, the time and the plot together. Readers take samples only up to the published `fetched_at`, so samples without a status are never drawn.
- An error keeps the last good numbers.

## Forecast

Go computes it, Swift draws it. Swift checks the points and never extends the rate itself.

- Least squares over the last hour for a session window, over 24 hours for the others, with at least 15 minutes of samples and never a negative rate. States: `idle`, `collecting`, `safe`, `will_hit`, `hit`.
- **Resets.** A new `resets_at` starts the window again. A provider can also reset early and keep `resets_at`: a drop of 5 points or more between two samples (`resetDropPercent`) counts as a reset, since usage never falls inside a window. Both sides have this rule: `CurrentWindowSamples` and `project` in Go, `currentHistory(for:)` in Swift. An early reset from under 5 % is not seen.
- `plot_json` holds, per limit, a line with a start and an end, or null. `will_hit` ends at 100 % before the reset, `safe` ends at the reset. The start must equal the published snapshot.
- A snapshot is fresh when its status is ok, it is at most 900 s old and at most 60 s in the future. A forecast is drawn only for a fresh one with a known account, a live window and a prediction that is not in the past. An invalid plot is a storage error; an empty one waits for the next poll.

## In the app

- `PlanUsageCenter` reads each provider from the database every 30 s and keeps the clock moving, so an old reading turns stale on screen without a new row.
- Plans shows two columns from 800 pt. When the chosen window (weekly or 5-hour) does not exist, the card says so and does not show another one.
- The menu bar has one switch for all providers, `planUsage.showInMenuBar`. Claude shows its 5-hour and 7-day numbers. Codex and Antigravity show one: a reached limit, else the nearest predicted hit, else the highest percentage. Stale Codex and Antigravity numbers leave the menu bar.
- The status line at the bottom of the main window shows the same text whatever that switch says, and opens Plans.
- **Notifications** come only from the provider whose presentation has `plan_usage.notify`, today Claude. Only one may have it: the ledger key `<kind>|<limit_key>|<resets_at>` (PLANUSAGE-03) has no provider in it, so a second one would share keys with the first.
- The stored raw value of the tab is still `Claude plan`.
- The phone gets the limits through the hub's `usage` kind and never starts a read ([mobile-companion.md](mobile-companion.md)).

## CLI

- `watchtower usage plan [--json] [--now]` is the older Claude-only command. Its JSON must not change.
- `watchtower usage plans --json [--now] [--provider all|claude|codex|agy]` prints all providers in the registry's order. The app's decoder refuses an unknown key, except `menu_bar`, which is left out when empty. So a new key needs a change on both sides.
- `projection.line` is always there, as a line or null, and `drawable` is true exactly when it is a line.
- Without `--now` the command opens the database read-only: no migration, no file, no write. A missing row is a null status, not an error.
- A provider's `ok` is about the operation, not about the subscription. The command waits for every provider and prints partial results.
- Exit codes: 0 done; 1 a source, read, lock or time failure; 2 bad arguments; 3 a refresh while the feature is off; 130 or 143 after a signal, with what it had.

## Tests and pictures

`internal/harness/codex/plan_usage_pipeline_test.go` drives raw answers through the real reader, the store and the public output. Its golden file in `internal/planusage/testdata` is read again by the Swift queries and presentation tests. Pictures of every state: [shots](../design/shots/plans/index.html), and the approved design: [mockups](../design/mockups/plans/index.html).
