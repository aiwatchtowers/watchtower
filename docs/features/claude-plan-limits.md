# Subscription plan limits — Claude, Codex and Antigravity

Spec: `docs/superpowers/specs/2026-11-01-plans-codex-design.md`. Plan: `docs/superpowers/plans/2026-11-01-plans-codex.md` (approved ask #936). Claude credential/notification contracts remain PLANUSAGE-01..03 in `docs/inventory/plan-usage.md`.

## Summary

**Usage → Plans** shows separate Claude, Codex and Antigravity subscription cards, published usage history and a forecast to each window's reset. OpenCode has no plan limits here (each provider behind it enforces its own), so it has no card, menu line or `usage plans` source. All quota buckets remain available in the screen and popup; percentages are never summed. Feature id `claude-plan-limits`, config `plan_usage.enabled`, default on and `CostNone` are retained; its displayed name is **Subscription plan limits**.

## Sources and identity

Claude reads through the installed `claude` (`internal/harness/claude/usage.go`), started as `claude -p --input-format stream-json --output-format stream-json --verbose --setting-sources project --strict-mcp-config --no-session-persistence` in a neutral temp folder with the inherited environment and a PATH `claude.UsageCommand` (`usagepath.go`) resolves on every poll. A configured `claude_path` is used as is, with no lookup. Without one, the lookup follows `FindBinary`'s order: the inherited PATH (no shell for the lookup when `claude` is there), then the login shell's PATH, then the shared well-known install folders (`wellKnownDirs`), then the fallback tool folders (nvm, fnm, volta …). Whichever binary is chosen, the child's PATH is its folder, the login shell's PATH and the fallback folders, so a `#!/usr/bin/env node` CLI finds a node only the login profile adds. The login shell runs under the poll's context and a 5 s budget (its process group is killed), prints PATH after a marker so a profile banner is ignored, and its answer is cached; after a miss it is asked again at most once per 5 minutes, so a CLI installed after the daemon started is found on a later poll without a restart. Its only input is one `get_usage` control request (`skip_behaviors:true`). Output lines and the total are capped, the whole conversation runs under one time budget, and the process group is reaped on success, failure, timeout and cancellation. The answer is the numbers Claude Code's `/usage` shows. `get_usage` is an Experimental control request (spec §19), so an unsupported answer maps to `unsupported_cli`.

Watchtower never reads, refreshes or writes Claude Code credentials (no Keychain item, no credentials file, no call to Anthropic's usage endpoint; PLANUSAGE-01/02, rewritten under ask #1448). The read makes no model call, so it is exempt from the background-AI consent. Reason codes: `cli_missing`, `unsupported_cli`, `no_credentials` (not signed in with a plan), `unsupported_auth` (API key), `cloud_bedrock`, `cloud_vertex`, `cloud_foundry`, `network`, `parse`, `timeout`, `cancelled`. API-key and cloud-provider states mean plan limits do not apply; Desktop words them per provider. The surface breakdown appears only when the answer carries it.

Codex uses the installed CLI's bounded JSON-RPC app-server in a neutral directory. The provider enriches the child's PATH through `codex.RuntimePATH`, adding known nvm, volta, fnm, local-bin and Homebrew directories to the inherited PATH so npm installations can find Node.js when the app or daemon starts with a minimal PATH. Runtime discovery does not execute a login shell; an explicitly configured CLI path stays independent of shell startup. Arbitrary directories available only through shell startup are not added by this runtime helper. Its only conversation is initialize → initialized → `account/read` with `refreshToken:false` → `account/rateLimits/read` with `excludeResetCreditDetails:true`. It makes no model/thread/turn, login/logout or reset-credit request, enables no experimental capability, and does not read `auth.json`. The process group is reaped on success, failure, timeout and cancellation.

Nonempty `rateLimitsByLimitId` wins over legacy `rateLimits`. Every bucket and optional primary/secondary window keeps a collision-free key; duration comes from `windowDurationMins`, never slot position. Actual 300/10080-minute windows map to five hours/week; other positive durations keep their own labels, and missing windows are not invented. Malformed data is a parse failure rather than 0%.

Codex history is scoped by SHA-256 of the Codex-home namespace plus the same response's account id. Raw identity, email, credentials and stderr are excluded from storage errors, plot JSON and the public CLI. A successful response without identity may publish its own current numbers, but stores no samples and has no history/forecast. A failed response without confirmation hides retained scoped numbers. Account switches cannot reuse another account's samples. API-key-only authentication is unsupported for subscription quotas.

### Sources that come from a harness module

Claude and Codex have readers of their own in `internal/planusage`. Any other module with a `harness.PlanUsage` facet and a `plan_usage` row in its presentation becomes a source by itself (`ModuleSources`): the daemon polls it, `usage plans` lists it and the Desktop draws its card, with no line that names it. Today that is Antigravity (`agy`, #3033).

- **Reader.** `internal/harness/agy/plan_usage.go` runs the installed `agy usage --json` and keeps numbers only. The daemon and the CLI find the binary without starting a login shell. Watchtower never reads its sign-in or its keychain item and never calls Google's usage endpoint.
- **Buckets.** A module returns `harness.UsageBucket` values: a namespaced key (`agy:5h`, `agy:weekly`), a label, the use and the window's length. `usageFromBuckets` puts a 5-hour window into the `session` group and a 7-day one into `weekly`. Only the windows in the answer make rows: agy 1.5.30 was seen to answer with the weekly window alone, and then nothing shows a 5-hour row. The window name `5h` is a guess (only `weekly` has been seen live). A bucket without its remaining share is `format`, not 0 % or 100 %, also when that means a used-up window.
- **Codes.** `failed` (the CLI ended with an error; a signed-out `agy` looks the same) and `format` (an answer the reader does not know). Both are quiet: logged once per change, with the usual back-off, since a signed-out CLI would otherwise fill the log. The saved numbers stay in the card under "Couldn't update Antigravity limits. Retry to update.".
- **Identity.** The answer names no account, so the rows use the plain storage (`scope = ''`), as Claude's do. After a sign-out or an account switch the old numbers stay in the card, marked as saved, until the next successful read.
- **Optional.** `plan_usage.optional` marks a source the owner may well not have. While its CLI is missing and it was never read, its card says what to install and nothing warns: no attention line in Plans or the popup, the headline does not count it (nor before its first read), and `usage plans --now` for `all` does not fail because of it.
- **No notices.** `plan_usage.notify` is off (see the one-notifying-row limit below).
- **Open: a refused call.** These numbers do not show what agy says when a limit stops a call. No such refusal has been captured. The transport suite's `fail-quota` cells for agy pass because `quota` is on, but on synthetic wording: they prove the typing, not agy's real answer.

## Polling and writers

Each provider runs independently: first attempt after 10 seconds, success every 5 minutes, transient-failure delays 5 → 10 → 20 → 30 minutes (cap), reset after success. A busy background lock skips the cycle without writing status or changing the failure count; its next tick is 5 minutes later. One failure never holds back the other provider. A quiet state (not signed in with a plan, API key, cloud provider, missing or old CLI, `failed`, `format`) is logged once per change, not on every poll.

All production writers share stable workspace lockfiles `.plan-usage-<provider>.lock` (0600; `claude`, `codex`, `agy`): daemon, aggregate refresh, legacy Claude refresh and disabled-state publication. Lockfiles are never replaced/unlinked. Manual refresh waits at most 20 seconds within a 45-second provider budget, rechecks the feature and snapshot under lock, then performs one fetch and publication. Separate external CLI refreshes each fetch once; the Desktop coalesces refreshes per provider and every caller awaits the shared result.

Network/process work is outside SQL transactions. Context-aware reads and transactions prevent cancellation during the storage phase from publishing a status; a cancelled transaction rolls back and does not advance backoff. Turning the common feature off stops every source. Manual refresh while off only reads retained data.

## Storage and publication

Migration 00115's Claude singleton/samples stay compatible. Migration 00176 adds `codex_plan_usage_status`, scoped `codex_plan_usage_samples`, and `plot_json TEXT NOT NULL DEFAULT '{}'` to both status tables. Samples are retained for 8 days. Migration 00264 folds the four tables into a provider-keyed pair: `plan_usage_status` has one row per provider (`provider` = the harness id: `claude`, `codex` or `agy`; Claude's row and a module source's row keep `scope = ''` and `identity_known = 0`) and `plan_usage_samples` is keyed by `(provider, scope, limit_key, taken_at)`, Claude's and a module source's samples under scope `''`. Each provider's writer touches and prunes only its own rows; Down rebuilds the four old tables from the claude and codex rows.

Codex publishes successful status and samples in one transaction. Claude retains samples-before-status; a status upsert publishes limits/fetched time/plot together. Reads select samples no later than published `fetched_at`, matching the current reset within ±60 seconds and starting at the last early reset (below); Codex also requires the current scope. Repeated publication is idempotent. Errors retain last-good diagnostic data, while presentation gates prevent drawing an old forecast.

## Forecast contract

The existing Go least-squares policy is reused: nonnegative rate, at least 15 minutes of observations, a 1-hour session lookback and 24 hours for other groups. Raw states remain `idle | collecting | safe | will_hit | hit`. A reset restarts collection. A reset is either a new `resets_at` or an early reset: the provider sometimes resets a limit early and keeps `resets_at` unchanged, which shows as a drop of at least 5 percentage points (`resetDropPercent`) between consecutive samples of one window, since usage never falls inside a window. History and forecast start at the last such drop (inclusive), in `CurrentWindowSamples` and `project` on the Go side and `currentHistory(for:)` on the Desktop side. An early reset from below 5 % is not recognised; its few pre-reset samples only bias the fit until they leave the lookback.

Go publishes schema-1 plot candidates with `fetched_at` and a map of limit key to nullable Line. Line has exactly `start_at`, `start_percent`, `end_at`, `end_percent`; its start equals the published snapshot. A will-hit line ends at 100% before reset; a safe line ends at reset. Swift validates and renders these points without extrapolating the rate.

Current eligibility is ordered: disabled; clock skew/stale; unknown Codex identity; missing duration/reset; expired reset; raw idle/collecting/hit; missing matching sample; expired prediction; unavailable endpoints; invalid projection. A snapshot is fresh only when ok, fetched, no more than 900 seconds old and no more than 60 seconds in the future. Invalid plot/schema/start/window data is a storage error; legacy `{}`, null or a missing candidate means endpoints unavailable until the next poll. A past prediction says it needs an update.

The aggregate CLI always includes `projection.line: Line|null`; drawable is true exactly when line is present. Legacy Claude JSON keeps its three-field projection. A source restriction (`ordinaryUsageAllowed:false`) overrides the overall availability message.

## Desktop and menu

The app-wide center independently reads each provider every 30 seconds; DB read failures are explicit. Its observed clock advances on this existing poll, so stale labels/cards invalidate even when rows are unchanged. Stop/generation guards discard late reads, and successful Feature Manager loads update the actual common feature state.

Plans uses two columns from 800pt, one column below it. Weekly/5-hour selection uses real durations; an absent selected window is explained rather than substituted. Charts show current history as solid and eligible Go Line as dashed, with Now/Reset/hit markers. Details retain additional quotas and Claude surface breakdown. Copy lives in pure presentation models.

The existing `planUsage.showInMenuBar` toggle/default controls every provider's counter. Names/order follow the registry: Claude, Codex, Antigravity. Claude retains its 5h/7d counters; Codex and Antigravity (layout `grouped`) each show one most restrictive quota across every bucket: reached limit first, otherwise the nearest eligible hit, otherwise highest percent, with stable-key ties. Its duration is real. Fresh unknown-identity numbers may participate without forecast; stale/unconfirmed Codex numbers and warnings are hidden. A stale Antigravity reading leaves the menu bar too; its card and popup keep the saved numbers.

The main window's bottom status line (`StatusBarView`) shows the same `PlansPresentation.menuBar` text regardless of the menu bar toggle (hidden only when the feature is off or no provider has numbers); a click opens Usage → Plans.

The popup keeps each provider's loading/error/empty/busy state, all current quota rows and independent refresh/retry actions. Quota/navigation actions open Plans. Claude notifications retain the existing once-per-kind/window ledger, pause handling and navigation route; Codex adds no system notifications. Which rows notify comes from the registry (`plan_usage.notify`), but v1 supports only one notifying row: the ledger key stays `<kind>|<limit_key>|<resets_at>` (PLANUSAGE-03) and names no provider, so a second notifying row would share keys with the first. The persisted tab raw value remains `Claude plan`, displayed as **Plans**.

## CLI

- `watchtower usage plan [--json] [--now]`: legacy Claude-only command and JSON shape are unchanged.
- `watchtower usage plans --json [--now] [--provider all|claude|codex|agy]`: schema-1 envelope, selected providers in the registry's order (Claude, Codex, Antigravity), arrays always present. The local provider flag selects subscriptions, independently of the configured AI backend.
- Without `--now`, and for refresh while off, an existing read-only DB handle performs no migration, DB creation, source call or status/sample write. No row is a successful null status; read failure is an operation storage error.
- Provider `ok` describes the operation, not subscription health. Results include safe operation error, refresh outcome and nullable status; partial results wait for every provider and are never fail-fast.
- Exit 0: operations succeeded; 1: source/read/busy/deadline failure; 2: invalid arguments before command I/O, stderr only; 3: refresh while feature off; 130/143: best-effort partial JSON after SIGINT/SIGTERM. Priority is signal → disabled refresh → failure → success.
- Raw ids, hashed scope, email and credentials are absent from the public envelope.

## Validation and references

Production catalog: [58 PNGs / 29 states](../design/shots/plans/index.html). Approved references: [Plans and menu mockups](../design/mockups/plans/index.html). The archived renderer reproduces the 40 approved PNGs without using the production snapshot fixtures.

`pipeline_fixture_test.go` drives synthetic raw RPC responses through the real reader, atomic store and public envelope. Its shared DB/sample fixture is replayed by Swift production queries and Plans presentation/render tests, including foreign-scope, reset and unpublished-sample noise.

The iPhone gets the limits read-only through the hub `usage` kind (see `mobile-companion.md`, "Usage on the phone"): the phone never fetches, refreshes or changes a limit. Fetches happen on the Mac, on schedule or on demand (Desktop **Refresh** runs `usage plans --now`). No subscription spend estimate is added. API call/token/cost accounting stays on Watchtower's usage tab. PLANUSAGE-01..03, LLMUSAGE-01 and PROJ-* guards remain load-bearing.
