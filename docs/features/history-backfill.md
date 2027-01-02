# History backfill

A new source first syncs only its newest days, so the first briefing, inbox and digests describe today. Then the last phase of each daemon cycle walks the source back to `sync.backfill_days` (default 30), newest chunk first, and runs the AI steps over what it loads.

Spec: `docs/superpowers/specs/2026-10-15-history-backfill-design.md`. Contracts: BACKFILL-01 and BACKFILL-02 in `docs/inventory/history-backfill.md`. For the user: [history backfill](../guide/concepts/history-backfill.md). The manual `watchtower slack backfill` is another thing: [slack-multi-account.md](slack-multi-account.md).

The calendar needs no backfill: each cycle syncs its whole window again (`calendar.history_days`). Confluence and meetings need none either.

## What starts one

Only a source's first sync by the daemon. `startHistoryBackfill` (`internal/daemon/history_backfill.go`) reads the syncer's `FirstSyncFrom()` after every run, whatever the run returned, because the watermark can be written before a later step fails. It inserts a row with the floor (now minus `backfill_days`) and the upper edge. Nothing is inserted when `backfill_days <= 0` or the first sync already reached the floor. A repeated signal changes nothing.

- **Slack** (`internal/sync/search_sync.go`): a completed search sync that began with no usable `search_last_date`, on an account with no stored messages. An account that always fell back to a full sync has no watermark but has its history, so it does not count. A partial or rate-limited run does not count either; the run of the same daemon that finishes that window does.
  - The upper edge is midnight of the day after the search's `after:` date, because `after:` is exclusive. Otherwise that day would be fetched and never digested. The date is local, so it is parsed in the local zone.
- **Gmail** (`internal/gmail/sync.go`): the watermark was 0 and the list call returned at least one message. The upper edge is the moment the sync started, not the start of its window: the forward ideas pass puts its floor at the newest message and never mines the first week, so the backfill loads and mines that week again.
- **IMAP** (`internal/imap/sync.go`): the first sync.
- **Jira** (`internal/jira/sync.go`): no project had a watermark before the sync and at least one has after it. The upper edge is when that sync started. The first Jira sync reads everything, so the backfill only mines.

## State

Table `history_backfill`, one row per source kind (`slack`, `gmail`, `imap`, `jira`) and account. Go access: `internal/db/history_backfill.go`. Only the daemon's phase moves a row; the purge of an account deletes its row.

- `floor_ts`, `upper_ts`, `reached_ts`: `reached_ts` starts at the upper edge and only moves down. At the floor the row is `done`.
- `status`: `running`; `paused` (the account's access is revoked or its Slack token belongs to another team; goes on when the account works again); `done`; `off` (the source was removed or turned off; final).
- `held_since`: when transient failures began to hold the row. It belongs to the row, not to the chunk. Status readers show such a row as `held`.
- `waiting`: always empty now. Its CHECK still allows `plan_limit`, and the runner clears an old value.
- `chunk_failures` and `last_error`. After a skipped chunk `last_error` says `skipped <from>..<to>: …` until a later chunk succeeds.

## The phase

`phaseHistoryBackfill` is the last phase of `runSync`, so the cycle's normal work is never delayed and the digest pipeline and the ideas lock are never shared with forward phases. It runs while a row is `running` or `paused`, or while the Slack-done steps below are still due. `historybackfill.Runner.Step` takes at most one chunk of 2 days per source.

- **Edges** are stated once, in `internal/historybackfill/chunk.go`: Fetch loads `[from, to)`, Process reads `(from, to]`, and rollups cover each UTC day the chunk touches. The newer chunk runs first, so a shared edge is always loaded before the older chunk reads it.
- **Stop switch.** With `sync.backfill_days <= 0` the phase does not run. Rows stay as they are and go on when the value is set back.
- **Budget.** A Step has 5 minutes for fetch, process and the Slack-done steps. When it ends, the chunk waits without a strike. A call to a local model already started goes on past it. A sleep or a shutdown is not a failure either and leaves no error on the run.
- **Order.** Rows run by id, starting after the row the last Step reached, so a slow row does not starve the others. The position is in memory; a restart begins at the lowest id.
- **Account check** before each chunk. Gone, removed, disabled or switched off in the config means `off`. A failed lookup counts as fine, because a wrong `off` is final. IMAP has no off flag, so only deleting the mailbox ends its row. A source that the organization's policy forbids is passed over and its row keeps its state.
- **No plan gate.** Plan usage never holds this work (BACKFILL-03, retired). A forecast right after a reset comes from a few samples and would stop work with plenty of plan left.
- The run is the `pipeline_runs` row `history-backfill`. Its tokens are the growth of the shared digest and ideas counters during the Step.

## Holds and strikes

A **hold** is a failure that says nothing about the data. A **strike** is a failure of the data: the third strike on one chunk skips it and logs `SKIPPING`. Each source maps its errors in `transientErr`; `historybackfill.ErrHold` carries a hold.

- Holds: an incomplete Slack search, a busy digest or ideas lock, a busy database, the network, a timeout, a Gmail 429, 5xx or rate-limit 403, and an AI call that failed before a usable answer (`digest.ErrAICall`: CLI not started or killed, not signed in, provider overloaded; the exact wordings are in `aiUnavailable`, and an outage that says something else is a strike).
- Strikes: an AI answer that cannot be used or parsed, a digest pass without progress, a lock file that cannot be opened, a bad certificate or URL, any other Gmail 4xx.
- When a chunk failed in several ways (`digest.ChunkErrors`), each failure is judged alone and one data failure makes it a strike. So does a quota wait beside any other failure. A wait for the local model beside transient failures does not.
- A hold is logged and written once. It ends only when Process answers, or the row is paused, turned off or has no source. A working fetch does not end it, so an AI outage behind it stays limited.
- After 7 days of hold (`MaxHold`) each further hold is a strike, and a skip does not reset the clock. So a source that never recovers ends in skips instead of waiting forever.
- A held source never stops the others. Only the budget ends a Step.
- **A provider wait from routing** ([provider-fallback.md](provider-fallback.md)) is neither: no strike, no hold, no matter how long. Completion receipts let a restart repeat only the missing AI steps.
- A spent AI limit without routing ends the window call at once. Saved digests stay and the next cycle does the rest.

## Fetch

No fetch moves a cursor, a heartbeat or an account's auth state.

- **Slack:** `Orchestrator.BackfillSearch`, a search widened by a day on both sides, since Slack's operators are exclusive and work in days. It never marks a message as deleted ([source-deletions.md](source-deletions.md)).
- **Gmail:** `Syncer.FetchRange`, the inbox between the dates, all pages, without `gmail.max_messages_per_sync`.
- **IMAP:** `Syncer.FetchRange`, in batches of `imap.max_messages_per_sync`. Every IMAP search sends the UTC date of its bounds. With a local date, the first sync and the top chunk would leave a day between them east of UTC.
- **Mail keeps its own date as `synced_at`.** The inbox detector reads `synced_at` as "arrived since my cursor", so old mail never reaches it. `updated_at` is the write time, so the knowledge index still picks the mail up.

## Process

- **Slack**, when digests are on: `digest.Pipeline.RunBackfillWindow` for that account's channels, then `RunBackfillRollupsForAccount` for the days of the chunk. Rollups cover the whole workspace.
- **Gmail, IMAP, Jira**, when `streams.enabled`: `ideas.Pipeline.BackfillEmail`, `BackfillImap`, `BackfillJira` (`internal/ideas/backfill_account.go`), only for that account and under `ideas.AcquireBackfillLock`. They write stage-1 stream digests; the regular ideas run consolidates them and keeps the `ideas.enabled` gate.
  - The drain works from a floor in memory. The stored forward floor is only ever raised, at the end, so a process killed in the middle leaves the forward run where it was.
  - A drain cut by the budget or the cycle cap returns how far it got, and the next try of that chunk starts there. This point is in memory: after a restart the chunk is mined once more, and IDEA-05 removes the duplicates.

### Digest windows

`RunBackfillWindow` (`internal/digest/backfill.go`) makes up to 20 passes, until no channel has undigested messages in the chunk.

- A channel starts at the latest of: the chunk's start, its newest digest inside the chunk, what this call already considered, and the FEAT-03 fast-forward floor.
- Forward marks never move and backfill digests end below every forward window (BACKFILL-02). What was considered is kept in memory. With routing on, or when the local model gave up on a piece, it is kept in `history_backfill_considered`.
- Muted channels and 1:1 DMs are left out when the windows are made. They are never digested, so keeping them would look like a pass without progress.
- A channel whose call or save failed is not tried again in the same call.
- A window too long for the local model is digested in pieces, oldest first (`local_split.go`), so a channel can get several digests in one run. Cloud calls are never cut. `DeduplicateChannelDigests` keeps pieces that follow each other within a minute.
- Prompts carry no earlier context and no tracks: chunks go newest first, and today's tracks would leak into old weeks.

## When Slack is done

When every Slack row is `done` or `off` and one is `done`, `onSlackBackfillDone` runs once, inside the budget:

1. `inbox.Pipeline.BackfillMentions` from the lowest floor, when the inbox is on. The normal rules then archive the old ones. After the one-time clearing of the Inbox ([inbox-clearing.md](inbox-clearing.md)) an account whose `slack` row stopped before that moment (`done_at` of a `done` row, `updated_at` of an `off` one) is left out: everything in its history is old, and loaded messages carry no storing time that would say so (`loadedBeforeFreshStart`). When that cannot be read, no stamp is written and the next Step tries again.
2. People cards from that floor to now, when people and digests are on (run `people-backfill`). The schedule and attempts of the normal people phase do not change.

When both worked it writes `<workspace>/history_backfill_hooks_done.txt`. Until then each cycle tries again.

With `people.reduce` kept on this Mac ([local-only-raw-data.md](local-only-raw-data.md)):

- Three failed runs of the local model a day, counted in `<workspace>/people_backfill_attempts.txt`. Then it is due again the next day.
- If on the third the model made no card for anyone who waited, those it failed at are dropped with a log line, so that they cannot hold the step for good.
- While people wait, a mention backfill that worked is not repeated, unless the floor or the accounts changed. When nobody waits any more, one more pass covers people added meanwhile, and then the stamp is written.
- A cloud failure and a wait count nothing.

## Memory gate

Memory reads oldest first behind a time mark, so it would pass over history that arrives later. `Daemon.memoryWaitsForBackfill` therefore holds memory's **first** run while a row is `running` and started less than 24 hours ago (`memoryBackfillWaitMax`).

- Once a `memory` run has succeeded, memory never waits again; a failed first run does not count. A source added later does not stall it, and its older month does not reach memory.
- A paused row, the stop switch and a row past 24 hours do not hold memory. A held row does, as its status stays `running`. What lands below the mark later never reaches memory.
- If the check fails, memory skips the cycle and does not run past an unfinished backfill.

**Dual path.** `FeatureReadiness.memoryWaitsForHistory` applies the same rule in Swift and shows "Waiting for history to load" on the Memory tab. A test on each side pins the 24 hours. The wait line wins over an older failed run. `ReadinessCenter` reads the rows on its 30 s tick, because the table is outside what it observes.

## What the owner sees

- `watchtower backfill status [--json]` (`cmd/backfill.go`). The JSON keys are fixed: `{"backfills": [{source, account_id, status, waiting, days_total, days_done, last_error, started_at, done_at}]}`.
- `BackfillProgress.line` in the tray menu and the status bar: "Loading history: N of M days" over the running rows, a waiting line when all of them are held, a paused line when all are paused, and nothing when all are done. The status bar reads it apart from its statistics, so a failed read keeps the last line.

## Limits

- Briefing, day plan, next step and Catch-Up describe today and get no backfill.
- A first sync by `watchtower sync`, or a full sync from Settings before the daemon's first cycle, writes the cursors, so that source gets no backfill.
- A skipped chunk is never tried again. An `off` row does not come back when the source is turned on again.
- The Slack-done stamp is one per workspace folder: a Slack workspace added later never gets those steps. It is also written when the inbox and people are off.
- Jira issues updated between the first sync's start and the first ideas pass of the same cycle are mined by neither. A project that failed the first sync gets its older issues mined only where the row has not walked yet.
- If the daemon dies between writing the watermark and inserting the row, that source never gets a backfill. If the first Slack sync ends incomplete, memory can run before the row exists.
- Digests of old days show at the top of the Digests tab for some hours, because it sorts by creation time.
- The days are counted from the upper edge, so a 30-day backfill shows 27 or 28 for Slack, and the app's line adds the days of all sources.

## Tests

Go: `internal/historybackfill`, `internal/daemon/history_backfill_test.go`, `internal/digest/backfill_test.go`, `internal/ideas/backfill_account_test.go`, `internal/sync/search_backfill_test.go`, `internal/gmail/fetch_range_test.go`, `internal/imap/fetch_range_test.go`, `internal/jira/first_sync_test.go`. Guards outside the inventory: `TestBackfillSearch_NeverTombstones`, `TestMail_BackfilledRowsReachTheIndex`. Swift: `BackfillQueriesTests`, `BackfillProgressTests`.
