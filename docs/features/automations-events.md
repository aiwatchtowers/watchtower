# Automation events

Event triggers: a recipe with `trigger: {event: {type, where}}` runs after a daemon sync cycle that changed something it listens to. Overview: [automations.md](automations.md). Contract: AUTO-09 ([inventory](../inventory/automations.md)). Specs: `docs/superpowers/specs/2026-10-14-automations-design.md` §8 and, for reactions, `docs/superpowers/specs/2026-10-18-rules-in-automations-design.md`.

## Types

An event holds ids, labels, enums and counts. It **never holds content**: no message text, subject, summary, title or body (`TestBus_EventsCarryNoContent`). A recipe reads the content with its own permissions.

| Type | Fields for `where` | Also carried | Published around |
|---|---|---|---|
| `slack.new_messages` | `account`, `channel`, `channel_id` | `count` | `phaseSlackSync` |
| `gmail.new_messages` | `account`, `provider` (`gmail`, `imap`) | `count` | `phaseGmailSync`, `phaseImapSync` |
| `jira.issue_changed` | `account`, `key`, `project`, `field` (`status`, `assignee`, `priority`, `comment`, `other`) | | `phaseJiraSync` |
| `calendar.event_changed` | `account`, `event_id`, `change` (`created`, `updated`, `cancelled`) | | `phaseCalendarSync` and `phaseCalDAVSync`, one snapshot |
| `confluence.page_changed` | `space`, `page_id` | | `phaseExternalSync` |
| `slack.reaction_added` | `account`, `channel_id`, `emoji` (no colons) | `message_ts` | `phaseReactionCommands`, without a snapshot |

- A seventh type, `approval`, is for built-ins only and never goes through the bus ([built-in-automations.md](built-in-automations.md)).
- `account` is the account's label, else the team domain (Slack), address (mail), site name (Jira), email (Google calendar) or username (CalDAV), else `<provider>:<id>`. It is never a URL.
- **`where`**: every key must match. A value matches by equality, ignoring case, or as a `path.Match` glob, where `*` does not cross `/`. An unknown key or a bad glob is a parse error. It is a filter, never a permission.

## How a cycle works

Code: `internal/automations/bus.go`, `eventsrc*.go`, `internal/daemon/automation_events.go`, `cmd/automations_daemon.go`.

1. `runSync` calls `Begin`, which loads the runnable event automations.
2. `observePhase` takes a source's read-only snapshot, runs the phase, and publishes the difference. It does so only for a type some recipe `Wants`, so an unused type costs nothing. A snapshot error is logged and never skips the phase.
3. `Flush(cycleID)` runs once after `phaseExternalSync` and before the pipelines, also on a cancelled context. It only queues: at most **one run per automation per cycle**.

- A run that already carries the cycle blocks a second one. A still-queued event run of an earlier cycle takes the new events instead (`db.MergeQueuedAutomationRunEvents`); once it was claimed, a new run is queued.
- A run carries at most 100 events; `count` has the full number and `trigger.truncated` is set. The script reads `trigger.events`.
- `cycleID` is the cycle's start with nanoseconds, so two cycles in one second do not share an id.
- The daemon's calendar pass at startup is its own cycle (`startupCalendarSync`), so a calendar change made while the daemon was stopped still fires.
- When the startup upgrade step failed there is no bus and no snapshot.

## What counts as news

- **The owner's own Slack messages do not count.** A channel whose only new messages are the owner's publishes nothing. Mail the owner sent does count.
- **Backfill is not news.** Nothing is published for a Slack channel with no stored message before the phase, a mail account's first sync, a Jira project or a calendar that was empty before, or a Confluence space whose backfill was not done. Messages older than the channel's newest are not counted, and `phaseHistoryBackfill` is never observed.
- **Mail** counts only when it is dated after the account's news floor (`MailNewsFloor`: the later of the connect time and the newest stored message). So a first backlog that drains over several cycles, or mail stored again after a UIDVALIDITY change, does not fire.
- **Jira** gives one event per changed field, and `other` when only `updated_at` moved.
- **Calendar:** a row that is gone is `cancelled` while its end is still ahead; else it left the window and gives nothing.

## Reactions

- The event needs the bus and `reaction_commands.enabled`, because that feature owns the Slack poll ([reaction-commands.md](reaction-commands.md)).
- **Once per reaction.** The ledger `reaction_events` has the message, emoji and account. An event is published only for a row that was inserted, so removing a reaction and adding it again does not fire. `reaction_commands` is a separate ledger: one emoji may do both.
- **Seeding, never replay.** The first poll that a recipe wants records the current reactions, publishes nothing and stamps `slack_accounts.reaction_events_seeded_at`. The stamp is cleared when nobody listens or the feature is off, so the next listener does not get the gap. The CLI's `reaction-commands poll` does not touch this state.
- **Message-time cutoff** (`postedSince`). Only a reaction on a message posted at or after the seed stamp fires. `reactions.list` returns a window, so removing new reactions slides old ones into it, and only the message time tells them apart. The cost: a new reaction on an older message never fires.
- Ledger rows for messages before the stamp are pruned (`PruneReactionEventsBefore`); later rows stay, since they keep the once-per-reaction rule.
- **Loss window.** Events are in memory until `Flush`. A crash between the ledger insert and the `Flush` loses the event for good (at most once).
- A dictionary reaction has no cutoff: an older one that slides into the window can run as new.

## Limits

- A change that is made and undone within one sync interval is not seen.
- Jira `comment` events need Jira comment sync, which runs only with Stream Digests on and covers at most `ideas.max_comment_issues_per_sync` issues a pass. The first comment fetch of an issue can count old comments as new.
- A project, calendar or channel that is empty never announces its first item.
- Mail delivered with an older date than a stored message is not counted. Gmail that is turned on long after its account was connected can read part of its backlog as new.
- A calendar event moved out of the sync window reads as `cancelled`; a wider window reads events as `created`.
- Linear, Confluence comments, blog posts and attachments are not event sources.
- Jira and calendar snapshots read whole tables of ids and timestamps, and Slack's walks the messages index, on both sides of the phase, while some recipe listens.
- The edit form changes existing `where` rows; a new key is written in the recipe text.

## Tests

`TestBus_WhereFilterAndGlob`, `TestBus_OneRunPerAutomationPerCycle`, `TestBus_TruncatesAt100`, `TestBus_SecondCycleMergesIntoQueuedRun`, `TestAuto09_FlushOnlyQueues`, `TestBus_FlushedRunDecodesInExecutor`; one `TestPhase…_Publishes…` per phase; `TestRunSync_FlushOncePerCycleAfterSources`, `TestRunSync_FlushRunsOnCancelledContext`; `TestEventAutomation_EndToEnd`. Reactions: `internal/reactioncmd/events_test.go`, `TestDaemon_ReactionCommandsPublishToCycleBus`, `TestDaemon_ReactionPollWithoutBusResetsEventSeeds`, `TestDaemon_ReactionCommandsOffResetsEventSeeds`, `TestEventAutomation_ReactionEndToEnd`.
