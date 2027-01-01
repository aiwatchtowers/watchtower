# The daemon's cycle

What the background process does, in which order, and what makes it skip, wait or stop. How the process is started, updated and watched is in [tray-daemon-lifecycle.md](tray-daemon-lifecycle.md); what the AI phases have in common is in [ai-pipelines.md](ai-pipelines.md).

The daemon is `watchtower sync --daemon` (`--detach` starts it in the background). One process owns a workspace: it holds `sync.lock`, so a second daemon or a manual sync is refused (`watchtower sync --users-only` takes no lock). Code: `internal/daemon`, wired in `cmd/sync.go` (`wireDaemonPipelines`).

## When a cycle runs

`Daemon.Run` does its start-up work (PID file, saved stamps and attempt budgets, stale `pipeline_runs` rows, old temporary files), starts the side goroutines and enters `runLoop` (`cycle.go`). One cycle runs at a time. It starts:

- at launch, then every `sync.poll_interval` (15 min by default; an invalid value falls back to it);
- on **Sync Now** (`TriggerSignal`, SIGUSR1). A trigger during a cycle is queued, and several become one. It restarts the running cycle only when the Slack fetch has made no progress for 60 s (`manualRestartAfter`);
- after the Mac wakes (`sync.sync_on_wake`, on by default), 15 s later (`wakeSettleDelay`), so the network is back.

SIGUSR2 (`AutomationWakeSignal`) starts no cycle: it only wakes the automations.

**Sleep.** When the Mac sleeps during the fetches, they are cancelled and the cycle's pipelines are skipped. A fresh cycle follows the wake when `sync.sync_on_wake` is on, or a trigger or a deferred cycle waits; otherwise the next tick runs one. When it sleeps during the pipelines, they finish and only the history backfill is skipped. This is why `runSync` takes two contexts: `fetchCtx` for everything that fetches, `ctx` for the pipelines.

**Power Nap.** A scheduled cycle due in a dark wake waits for the full wake. A manual one does not.

**Pause.** With syncing paused (`--no-sync` or the owner's pause) no cycle starts, and the start-up calendar sync, the automations scheduler and the plan-limits poll stop too. A running cycle finishes, and the automations executor keeps working, so Run now and approvals still work.

## What one cycle does

`runSync` (`daemon.go`) is the list; this is its order.

| Section | Steps |
|---|---|
| Upkeep | LLM usage spooled by other processes, local-model state, Watchman's keep-awake and sidecar; a nudge to the twin and the learner |
| Slack fetch | account purges ([revoke-purge.md](revoke-purge.md)), then Slack |
| Other fetches | reaction commands, Google Calendar, CalDAV, Gmail, IMAP, Jira, Linear, Confluence, Atlassian personal-data reports, lease purges, automation events, agent analytics |
| Pipelines, in turn | channel digests, unsnooze, approval sweep, two clean-ups (artifact edits, transcript audio), image descriptions, waiting recaps, knowledge index, Watchman's learning, old console chats, messages search rebuild, custom tracks |
| Pipelines, in parallel | tracks, then the daily rollup ‖ people cards |
| Pipelines, in turn | auto-mark read, Inbox, Waiting for me, stream digests, ideas, memory, next step, morning brief (briefing and day plan) |
| Backfill | history backfill ([history-backfill.md](history-backfill.md)), on `fetchCtx` |
| Last | the agent coach, the spec review sweep |

Why this order matters:

- Reaction commands come right after Slack, because they are what Sync Now is usually pressed for.
- Digests come before tracks, rollups and people cards, which read them. Custom tracks come before tracks, so that what they collect is there.
- Image descriptions come before the knowledge index, so they can be found in the same cycle.
- `syncStart` is taken before the first source fetch: the Inbox counts data as complete only up to it (INBOX-09 in [inbox-pulse.md](../inventory/inbox-pulse.md)).
- Auto-mark read comes after everything that makes something to mark.

An error in a source does not stop the cycle: the pipelines run on the data that is there. An account that fails marks its own row and does not hold up the others.

## Beside the cycle

These have their own goroutines and are stopped in reverse order at shutdown: the automations scheduler and executor, the agent-bus wake forwarder, Watchman's twin, judge, check-in and learner, the plan-limits poll, the local-model outage watch, messages between sessions, and session clean-up.

## What can hold a phase back

| Gate | Effect |
|---|---|
| Feature switch in the config | The phase does nothing. Tracks, custom tracks, rollups and people cards also need `digest.enabled` |
| Background AI consent | `aiPhase` reads it before each AI phase. A pause in mid-cycle lets the running phase finish. Tracks, rollups and people cards share one reading, made when their group starts. No answer counts as no. What the owner starts is not gated: Run now, reaction commands (BGAI-02, [background-ai-consent.md](background-ai-consent.md)) |
| Writer lease | With an always-on hub linked, `leaseAllows` asks whether this host may write ([always-on-hub.md](always-on-hub.md)) |
| Built-in automations | Morning brief, tracks, ideas, reactions, custom tracks and Waiting for me run as automation runs when they are active, otherwise as plain phases. Needs approval has no place in the cycle: `phaseApprovalSweep` only closes stale proposals and queues its run ([built-in-automations.md](built-in-automations.md)) |
| Cadence of an account | A Slack account is synced only when it is due; a manual cycle syncs all ([slack-adaptive-sync.md](slack-adaptive-sync.md)) |
| Interval, stamp or attempt budget | The next section |

## How often the slow phases run

| Phase | Runs | State file |
|---|---|---|
| Jira, Linear | each at its own interval, 15 min by default | — |
| People cards | once in 24 h | `last_people.txt` |
| Ideas | every `ideas.mine_interval_hours` (6) | `last_ideas.txt` |
| Stream digests | every `streams.interval_hours` (6) | `last_streams.txt` |
| Briefing | once per calendar day, after `briefing.hour` (8) | `last_briefing.txt` |
| Day plan | once per calendar day, with the briefing | — |
| Daily rollup | when a channel digest is newer than it | — |
| Agent coach | its own schedule ([agent-coach.md](agent-coach.md)) | `last_coach.txt`, `last_coach_failed.txt` |
| Memory | each cycle, but the first run waits for the history backfill, at most 24 h | — |

- **First day.** The very first briefing and day plan do not wait for the hour, and the first people-cards window ends now. `FeatureReadiness.swift` holds the same rule for the app's "getting ready" texts ([first-run.md](first-run.md)).
- **No data** leaves no stamp, so the phase looks again: people cards and the briefing on the next cycle. After the first briefing ever, one made by the Morning brief automation waits an hour (`briefingNoDataBackoff`).
- **Attempt budget.** The briefing, the day plan, people cards and the rollups may fail three times a day (`maxDailyAIAttempts`); then the log says it gives up until the next day. The counters are `*_attempts.txt`, so a restart does not reset them. The rollups count by UTC day, because a rollup covers one. A skip without an error and paused AI do not count. A provider out of quota counts for the briefing and the day plan, not for the rollups and people cards. A wait for the local model counts only for the day plan. The CLI has no budget: a manual run always tries.

Defaults live in `internal/config/defaults.go`.

## What a Slack fetch does

`internal/sync`, one `Orchestrator` per account.

- **Normal run:** `search.messages` from the last watermark. It stores messages, thread replies included, straight from the results. After it come one past day of the deletion sweep, read cursors (once an hour, only for channels with a fresh unread digest), the roster (once a day), pending Sync again catch-ups and reactions of Inbox items.
- **Full run:** `watchtower sync --full` or `--channels` reads the channel list, the history of each channel, and threads. A normal run turns into it when search fails in a way another path can answer, or finds no channel while the database has none.
- **Rate limits:** a run that Slack throttles keeps its place and ends; the next one continues.

## Files

All in the workspace folder (`cfg.WorkspaceDir()`), `~/.local/share/watchtower/<workspace>/` by default. The configuration is not there: it is `~/.config/watchtower/config.yaml`.

| File | Holds |
|---|---|
| `watchtower.db` | The database |
| `watchtower.log`, `watchtower.log.1` | Everything the daemon logs. The detached daemon also points its stderr here, so a Go panic is here too. Rotated at 20 MiB, while the daemon runs. The app calls it **Sync Log** |
| `daemon.log` | Output before the logger starts: Go runtime panics of that moment, the launch-time rotation note, and pid-file cleanup warnings. All of stderr, only when its redirect failed |
| `sessions.log` | One line per AI call of the pool. Rotated at 20 MiB |
| `daemon.pid`, `sync.lock`, `digest.lock` | The running daemon, the one-writer lock, the one-digest-run lock |
| `last_sync.json` | The result of the last Slack sync, by the daemon or by `watchtower sync`. Written before the AI phases, and not at all when no Slack account is connected or due |
| `sync_progress.json` | The heartbeat of the running Slack sync, every 3 s |
| `last_*.txt`, `*_attempts.txt` | The stamps and budgets above |

Most AI phases also write a `pipeline_runs` row (`trackedPipelineRun`): status, counts, tokens. The daily rollup does not; its failures are only in the log. [report-a-problem.md](report-a-problem.md) says what a problem report reads, and [files-outside-db.md](files-outside-db.md) says what these files may contain.

**Loggers.** Two rules keep the daemon's lines out of `daemon.log`, which cannot be rotated while it runs:

- `routeStdLog` (`cmd/logfile.go`) points Go's default logger at `watchtower.log`. Only the daemon calls it; other commands keep that output on the terminal.
- A Jira component with a `SetLogger` writes to stderr until it gets a logger, so `cmd/sync.go` must pass the daemon's logger to each one it builds. `TestSyncWiring_EveryJiraComponentGetsTheDaemonLogger` (`cmd/sync_loggers_test.go`) checks it.

## Limits

- A slow phase delays the ones after it. An AI call is cut off after 10 minutes (`digest.DaemonAICallTimeout`).
- A stamp covers the phase, not each item. A people-cards run that fails part-way may do some users again.

## Adding a phase

Follow the skill `.claude/skills/add-pipeline`. In `runSync` decide four things: after which phase it must come, whether it fetches (`fetchCtx`) or not (`ctx`), whether it needs `aiPhase`, and whether it writes data a linked hub may own (`leaseAllows`).
