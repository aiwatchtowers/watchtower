# Daemon: sleep, Power Nap and Sync Now during a cycle

How the daemon's loop behaves when the Mac sleeps, when it is half awake, and when the owner presses **Sync Now** while a cycle runs. Part of [tray-daemon-lifecycle.md](tray-daemon-lifecycle.md); what a cycle does is in [daemon-cycle.md](daemon-cycle.md).

Code: `internal/daemon/cycle.go` (`runLoop`), `wake.go`, `trigger.go`, `internal/powerstate`, `internal/sync/heartbeat.go`, `internal/slack/client.go`.

**Why it is hard:** on macOS Go's monotonic clock stops while the Mac sleeps. Every timer and timeout counts awake time only, so a request on a dead socket can hang for many wall-clock minutes.

## Two contexts

- `fetchCtx` carries every source fetch and the history backfill. Only the loop cancels it, and `context.Cause` names the reason.
- The daemon context carries the other pipelines. Only shutdown cancels it, so their attempt budgets, stamps and `pipeline_runs` rows never see a loop cancel.
- A cancelled `fetchCtx` skips the cycle's pipelines: `source syncs stopped by <reason>, skipping pipelines`.
- `Daemon.cycleSection` tells the loop where the cycle is: Slack fetch, other fetches, pipelines, backfill.

## Sleep (`WatchWake`)

- Every 5 s it compares the wall clock with the monotonic clock. A gap over 1 min is a sleep. A clock set back never fires; one set forward by hand reads as a sleep.
- The watcher always runs. `sync.sync_on_wake` decides only whether a fresh cycle follows at once.
- On a sleep the loop drops the idle pooled connections: `http.DefaultTransport` and the transport all Slack clients share.

| The cycle is in | What happens |
| --- | --- |
| a source fetch | it is cancelled and the pipelines are skipped |
| its pipelines | they finish; the history backfill after them is skipped |
| the history backfill | it is cancelled; the cut chunk is no strike and no hold |

- After the cycle returns the loop waits `wakeSettleDelay` (15 s, monotonic) for the network. Another sleep starts the wait over.
- Then a fresh cycle starts when `sync_on_wake` is on, or when a trigger or a deferred cycle waits. Otherwise the next tick runs one.
- Ticks are not read while a cycle or the wait runs; they become one.

**A cancelled run is not a sync result.** It writes no `last_sync.json` (the Desktop reads its mtime as "a sync finished"), no `TouchSyncedAt`, no auto-mark-read and no interval or throttle stamp. Its `pipeline_runs` row carries no error. So the next cycle does the work again.

## Power Nap

- Before each scheduled start the loop asks `powerstate.Probe` whether the Mac is fully awake: the first cycle, a tick, and the cycle after the wake wait.
- In a dark wake the cycle is deferred and logged once with the raw capability value. The probe is asked again every 5 s. Ticks in the meantime are dropped into the one deferred cycle.
- A full wake starts the 15 s wait, not the cycle: the probe can see the wake before `WatchWake` reports the sleep, and the sockets would be dead. The deferred cycle then runs even with `sync_on_wake` off.
- **Sync Now is never gated.** It starts a cycle in a dark wake too, and takes the deferred one with it.
- The start-up calendar pass is skipped in a dark wake.
- The probe fails open: any read error counts as fully awake, and the first one is logged.
- There is no limit on how long a deferral lasts. The gate covers starts only. Cron automations have their own ([automations.md](automations.md)).

## Sync Now during a cycle (`onTrigger`)

- It restarts the cycle only when the Slack fetch runs and has made no progress for 60 s (`manualRestartAfter`). The restarted cycle skips its pipelines, the connections are dropped, and a fresh cycle starts without the wait.
- **Progress** (`markFetchProgress`) is a cycle start, a phase boundary, a moved progress counter, or any request Slack answered in full, errors and 429 included (`slack.Client.AnsweredCalls`). So a slow sync that still moves is never restarted, and repeated presses cannot livelock it.
- Only Slack qualifies. The other fetchers have 30 s timeouts and clear a dead socket by themselves.
- Everywhere else the press is queued and becomes one cycle right after. In the history backfill the wait is at most its 5 min budget.
- A press in the wait after a wake joins the cycle that the wait ends with. A sleep wins over a press: the wait comes first, and the press's cycle runs after it.
- The log line names which of these happened.

## The heartbeat

- While a Slack sync runs, `sync_progress.json` is rewritten every 3 s (temporary file and rename), and once with `IdleProgress` at the end. `last_sync.json` records finished runs only.
- **Dual path:** `internal/sync/heartbeat.go` and `WatchtowerCore/Models/SyncProgress.swift` must agree on the field names, the 2 min staleness limit, and the rule that active but stale is not syncing. A killed daemon leaves `active: true` behind, so freshness decides, not the flag.
- The tray's status line renders it (`TrayMenuContent.statusText`).

## Slack requests

- Whole request 30 s, response header 10 s, and HTTP/2 pings after 30 s of silence with a 10 s answer limit. slack.com speaks HTTP/2, where the header timeout never fires, so the pings are what finds a dead socket.
- Each rate-limit tier has its own adaptive bucket per process (`internal/slack/ratelimit.go`). `sync.workers` does not change it. A cycle's time is mostly its call count, so do not add a call per item to every cycle.
- Reactions on pending inbox items come from one `reactions.list` under the owner's token, not one call per item: auto-resolve reads only the owner's reactions (`syncInboxReactions`).
- Two refreshes are throttled in `internal/sync/orchestrator.go`. Read cursors: once an hour, for channels with an unread digest of the last 7 days; the stamp is in memory. The roster: once a day; the stamp is `slack_accounts.roster_synced_at`, because `sync --users-only` fetches it from another process.
- Both stamps hold the start time and are written on success only. A read-cursor pass that updated at least one cursor counts as success on purpose, or one dead channel would defeat the throttle. Sync Now does not bypass either, so marks read from Slack can lag an hour and real names a day.
- `searchWindow` counts the gap in whole calendar days between UTC midnights, so the time zone cannot shift it (`TestSearchWindow_DeterministicAcrossUTCOffset`).

## Tests

`internal/daemon`, `internal/powerstate`, `internal/sync`, `internal/slack`.
