# Slack adaptive sync and Stop syncing

Every Slack account runs one blanket `search.messages after:D` per sync (`internal/sync/search_sync.go`) and stores everything the user can see. Around it there are retries through rate limits, a request rate that adjusts itself, a search that resumes, mentions first while behind, a cadence per account, and **Stop syncing** for one channel. Every account behaves the same.

Spec: [`2026-11-14-slack-full-and-live-design.md`](../superpowers/specs/2026-11-14-slack-full-and-live-design.md) §2. Contracts: SYNCEX-01 in [`channel-sync-exclusion.md`](../inventory/channel-sync-exclusion.md), INBOX-09 in [`inbox-pulse.md`](../inventory/inbox-pulse.md), BACKFILL-01 in [`history-backfill.md`](../inventory/history-backfill.md).

## The client: request rate and retries

Code: `internal/slack/ratelimit.go`, `client.go`. Each account client has one bucket per Slack tier (burst 3). A 429 halves that tier's rate, not below the floor; `aimdStepEvery = 20` successes in a row add one step, not above the ceiling. Only a Slack answer counts as a success; a transport error changes nothing (`TestAIMD_TransportErrorsAreNoSuccess`).

| Tier | Methods | Start | Ceiling | Floor | Step |
|---|---|---|---|---|---|
| 2 | `search.messages`, `users.list`, `conversations.list`, `team.info` | 20/min | 40/min | 5/min | +1 |
| 3 | `conversations.history`, `.replies`, `.info` | 50/min | 100/min | 12/min | +2 |
| 4 | `users.info` | 100/min | 200/min | 25/min | +5 |

- **One hold per account.** A 429 on any tier sets a `Retry-After` hold (plus jitter) that every later call of that account waits for.
- **The deadline.** `Client.SetDeadline(t)` lets a call retry its 429s without a count while each hold ends before `t`; a hold past it returns `ErrFetchDeadline`. `Orchestrator.Run` sets `slackFetchDeadline` (10 min after its start) for a search run only, and resets it on return. Later CLI, chat and media calls on the same client then keep the cap of `maxRetriesNoDeadline = 3`. `sync --full` and `--channels` run without a deadline (`runFetchDeadline`).
- **The deadline is also checked before each page.** A hold is cut at the deadline but the waits of a tier's own rate are not. So the blanket search, the mention query and the Sync again catch-up check `Client.DeadlinePassed()` and stop with `ErrFetchDeadline`.
- **Page sizes:** `search.messages` 100, history and replies 999 (`slackPageSize`), `users.list` and `conversations.list` 1000 (`listPageLimit`).
- **What the owner sees.** The heartbeat carries `rate_limited_until` (`Progress.SetRateLimitHold`) and its detail line appends "Slack rate limit, retrying in …" (`internal/sync/heartbeat.go`). The heartbeat keeps moving during a hold, so Sync Now, which restarts a cycle with no Slack progress for a minute, never cancels one that is only rate-limited (`TestManualTrigger_DoesNotRestartWhileRateLimited`).

## The search: resume and mentions first

Code: `internal/sync/search_resume.go`.

- **Resume.** `searchResume{query, after, nextPage, firstSync, startedAt}` lives in memory on the orchestrator. A run stopped by the deadline, a 429, a sleep or a failing page keeps the first page it did not read. The next run with the same query starts one page earlier, because a deletion on a read page shifts the listing back by one; a different query drops it. A window computed from now (a first sync, a clamped catch-up) keeps its `after:` date across midnight while a resume is pending.
- **The watermark** `search_last_date` moves only after the whole window was read. A run that stopped with pages left sets `SearchIncomplete`, so INBOX-09 freezes the Inbox watermark. A resumed run keeps no listing, so it runs no live deletion diff.
- **First sync.** `firstSync` is carried across resumed runs, so a first window finished by a later run still sets `FirstSyncFrom` (BACKFILL-01).
- **Mentions first.** `searchMentions` runs `<@U…> after:D` before the blanket query only while the account is behind (`behind()`: a pending resume, or the last run met a 429). It is skipped while the account's user is unknown. It never moves the watermark and its own incompleteness does not mark the window incomplete. A 429 on its first page ends the run as incomplete; any other error continues with the blanket query.
- **`RunOutcome{RateLimited, ResumePending, DeadlineStopped, Pages, Messages}`** feeds the cadence. `DeadlineStopped` means that the blanket search stopped on the deadline. `RateLimited` counts only 429s of the run's own calls, not those of a chat or media call on the same client (`TestRunOutcome_ConcurrentCallers429IsNotTheRuns`).

## The cadence

Code: `internal/daemon/slack_cadence.go`. Per account, in memory on the daemon: interval = base × 2^level. Base is `sync.poll_interval` (default 15 min), the cap is `cadenceMax = 60 min`, and every account is anchored at the start of the Slack phase. A 429 wins over every other row.

| After a run | Level | Next run |
|---|---|---|
| It met a 429 | +1 | After the interval, even with pages left |
| Clean, `Pages ≥ heavyPages = 5`, quiet or not | 0 | After the interval |
| Clean and quiet (`Messages ≤ quietMessages = 5`), 1st or 2nd in a row | same | After the interval |
| Clean and quiet, `quietRuns = 3`rd in a row | +1, and the count starts again | After the interval |
| Clean, more than `quietMessages` messages, under `heavyPages` pages | −1 | After the interval |
| Clean, stopped on the deadline with pages left | by the rules above | Next cycle |
| Stopped on another error with pages left | by the rules above | After the interval, else every tick would ask the same failing page |
| Failed for another reason | same | Next cycle |

- `due` is always true for Sync Now (`withManualSync` on the cycle's context) and for the first run after the daemon starts. Half a base interval of tolerance absorbs an early tick.
- A skipped account writes nothing, is no sync error and does not freeze the Inbox. When no account is due, the phase writes no `pipeline_runs` row and no `last_sync.json`.

## Inbox detection follows the time of storing

`messages.synced_at` is the time a row was first stored. Only the first insert writes it. It lets a message that a late run stores (backed-off cadence, a resumed page) still be detected, while a first sync or a new account does not flood the Inbox and backfilled rows never reach it.

- **What is stamped** (`Orchestrator.stampSyncedAt`): `clock()` when the post time is at or after `max(slack_accounts.first_cycle_at, windowStart − syncedAtLookback)` (24 h), else the post time. `first_cycle_at` is written once per account (`SetSlackFirstCycleAtOnce`). `BackfillSearch` and the Sync again catch-up stamp the post time (`backfilling`).
- **`windowStart`** is the run's start or, while a blanket window resumes, the start of the run that began it (`searchResume.startedAt`). The reason: a skipped cycle is no sync error, so the Inbox watermark moves on while the window waits. A resume that finishes more than 24 h later must still stamp what it stores for the first time with the time of storing.
- **0 means not stamped** and reads as the post time: older rows and every other writer. There is no trigger and no row rewrite on purpose; on a file with millions of rows a rewrite takes too much of the Desktop's 30 s migration limit.
- **Readers.** The four Slack detectors (`internal/db/inbox.go`) compare the watermark with `sinceStored`, `CASE WHEN m.synced_at = 0 THEN m.ts_unix ELSE m.synced_at END`. This must stay exactly the expression of `idx_messages_synced_at`. `watchtower inbox backfill-mentions` keeps its window by post time.

## Stop syncing and Sync again

The state is in `channel_settings`: `sync_excluded`, `excluded_at`, `catchup_from` and `catchup_to` (NULL = no catch-up), `muted_by_exclusion`, `muted_at`.

| Data | Writer |
|---|---|
| The exclusion columns | `db.SetSyncExcluded(channelID, excluded, now)`, reached only through `watchtower channels exclude\|include [name\|id] [--id <stored id>] [--json]` (`cmd/channels_exclude.go`) |
| `catchup_from`, `catchup_to` while a catch-up runs | `AdvanceCatchup`, `FinishCatchup` (`internal/sync/syncagain.go`) |
| `muted_at` | Go `SetMuteForLLM` and `ToggleMuteForLLM`, Swift `ChannelStatsQueries.toggleMuteForLLM` (shared cases `internal/db/testdata/channel_mute_cases.json`), `SetSyncExcluded`. Favorites never touch it |

- **Stop syncing** sets `excluded_at`, clears the catch-up and mutes the channel for AI, with `muted_by_exclusion = 1` if it was not muted. During an unfinished catch-up `excluded_at` becomes the exclusion that the catch-up started from (`catchup_from + SyncAgainOverlap`), so the next Sync again covers that window too.
- **Sync again** sets `catchup_from = excluded_at − SyncAgainOverlap` and `catchup_to = now`. The overlap is 48 h, like the forward search's: a message posted just before Stop syncing that Slack had not indexed yet was dropped by later searches. It lifts the mute only when `muted_by_exclusion = 1`; a mute that the user set stays. A manual mute change clears `muted_by_exclusion`.
- **Stored data stays** when a channel is excluded.

### Where the exclusion holds

SYNCEX-01, guard `TestSYNCEX01_EveryPathHonoursExclusion` (eight save paths). The sync reads the set once per run (`loadSyncExcluded`).

- `searchAndSave` drops an excluded channel's match before any write, unless its text mentions the account's user (`<@U…>` or `<@U…|name>`). This covers the forward search, the mention query, resumed pages, the deletion sweep and `BackfillSearch` (history backfill and `watchtower slack backfill`). The listing still records a dropped match, so the live diff never takes it for deleted.
- `buildChannelQueue` skips excluded channels for `sync --full` and `--channels`; `PendingCatchups` never returns one.
- **Chat:** `coverage.channel_in_scope` of `list_messages` is false for an excluded channel (`channelInScope`, `internal/tools/messages.go`), so the chat goes to Slack Live for it ([slack-live.md](slack-live.md)).

### The catch-up

`runSyncAgainCatchups` runs after a clean run's search: the account's pending catch-ups, oldest first, with at most `syncAgainPagesPerRun = 5` history pages plus replies per run in all.

- It walks the window from the top with the stored upper bound, never a cursor. Each page asks `oldest=catchup_from latest=catchup_to`, both exclusive; `AdvanceCatchup` then moves `catchup_to` to the page's oldest ts. `has_more=false` → `FinishCatchup`.
- Both writes compare and set on the bounds that were read, so a Stop syncing or a new Sync again in between ends the walk.
- A 429, the deadline, a restart or an account-wide Slack error (`accountWideSlackErrors`) leaves the bound at the last saved page and ends the pass.
- A channel that Slack reports gone or left gives up the catch-up. So does a page with no parseable ts below the bound (logged).
- A thread that Slack reports gone (`threadGoneErrors`: `thread_not_found`, `message_not_found`) is skipped. Any other reply error keeps the page pending for the next run.
- Any other failure keeps that catch-up's bound and the pass goes on to the next one, so one stuck channel never holds the others.

## Suggestions and the Statistics screen

`db.ComputeRecommendations` can return `Action: "exclude"` (`excludeReason`, `internal/db/channel_stats.go`). The Swift twin is `ChannelStatsQueries.computeRecommendations`; `internal/db/testdata/channel_recommendation_cases.json` pins both.

- **When:** muted for AI for 30 days or more (`muted_at`) with no message from the user and no mention of the user since; or at least 90% bot messages with no value signal (decisions, active tracks, tasks, pending Inbox items).
- **Never** for a favorite, a watched channel, a DM or group DM, or a channel that is still catching up. An excluded channel gets no suggestion of any kind.
- **Stop syncing comes before Mute** (owner-approved, with the list above): a channel with at least 90% bot messages and no value signal is offered Stop syncing directly, muted or not. Mute stays for 70–89% bot channels and for bot channels that a value signal keeps from Stop syncing.
- **The Desktop never writes the exclusion columns.** **Stop syncing** and **Sync again** run `channels exclude|include --id <id> --json` (answer `{ok, channel_id, sync_excluded, muted}`) through `CLIRunnerProtocol`; a failure shows the error and keeps the row. Stop syncing stays available on a **Catching up** row.
- The **Not synced** filter lists excluded channels and ignores the 5-message minimum. The sidebar badge counts recommendations with the same value signals as the screen (`SidebarCountsViewModel`). Strings and the row state are in `ChannelStatsPresentation` (WatchtowerCore); mockups in `docs/design/mockups/slack-adaptive-sync/`.

## Capacity

The cost per person per hour is about R + V/100: R Slack runs per hour, V public messages per hour that the blanket search sees (the same for everyone).

If Slack shares the `search.messages` quota per workspace and app, that is about 1,200 calls an hour, so the ceiling is about 1,200 / (V/100) people whatever the cadence. At V = 833 an hour (20,000 a day), up to about 95 people fit at 15 min. From 95 to 145 they back off toward 60 min (about 129 fit there) and mentions stay first. Beyond 145 the blanket search lags more with each run but loses nothing, and only mentions stay current. If the quota is per user token, everyone fits.

## Limits

- The resume position, the learned rates and the cadence level live in memory. A restart reads the window again (the upserts are idempotent), starts every tier at its start rate and runs every account at once.
- Excluding a channel does not lower the number of search calls: the search still returns its messages and they are dropped at save. It saves storage and AI work only. Taking such channels out of the query with `-in:#channel` is not built.
- A commercially distributed app outside the Marketplace gets Tier 1 on history and replies ([slack-multi-account.md](slack-multi-account.md)). The floor of 12/min is above that, so a Sync again catch-up or a full sync there lives on 429 holds.
- The Desktop's last-sync time (the mtime of `last_sync.json`) and the readiness estimate follow finished cycles. A single backed-off account can show a last sync up to 60 min old with no `onSyncFinished` refresh, and `FeatureReadiness`' `.nextCycle(minutes: pollIntervalMinutes)` understates its wait.
- `last_sync.json` holds only the accounts that ran. A cycle that ran another account overwrites a backed-off one's row, so `watchtower diagnostics` may not show that account's last `ErrFetchDeadline`.
- Sync again covers only its catch-up window. A history backfill chunk that ran while the channel was excluded dropped its messages and is not run again, so that older history stays missing.
- A skipped thread or an abandoned catch-up is lost for good; both are logged.
