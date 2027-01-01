# First run

Right after onboarding most tabs have nothing to show yet. The Mac app says for each feature what state it is in and when content will land, and the daemon does not hold the first briefing, day plan and people cards back until their usual time. Home's Getting ready zone shows the same states in one place.

Spec: [first run and Home](../superpowers/specs/2026-10-14-first-run-home-design.md).

Parts of this note:

- [first-run-home.md](first-run-home.md) — the Home tab: Getting ready, the grid, the blocks, the switches.
- [first-run-daemon-banner.md](first-run-daemon-banner.md) — the "Watchtower isn't running" banner and the one queue for every daemon start and restart.

The first cycle stays shallow on purpose. A background phase loads older history after it: [history-backfill.md](history-backfill.md). How often each phase runs: [daemon-cycle.md](daemon-cycle.md).

## Readiness

`FeatureReadiness.evaluate(_:)` (`WatchtowerDesktop/Sources/WatchtowerCore/Services/FeatureReadiness.swift`) maps `ReadinessInputs` to one `Readiness` per `ReadinessFeature` (`WatchtowerCore/Models/Readiness.swift`). It is pure: no GRDB, no `AppState`, no clock (`now` is an input), so every rule is a table test.

The first match wins:

1. **`off`** — the feature's registry id is in `disabledFeatureIDs`. Slack sync, calendar, Jira and Linear have no switch and are never off.
2. **`needsSource(source)`** — the source is not connected. When Slack is only live (no stored Slack data), a feature that needs Slack or any source says `needsSource(.fullSlack)`: "Needs your workspace's Slack app. Live answers in Chats only."
3. **`ready`** — the feature's content table has any row. Content wins even while a new run is going.
4. **`needsSource(.jiraBoards)`** — see [Jira boards](#jira-boards).
5. **`needsDigests`** — see [Features that need Slack Digests](#features-that-need-slack-digests).
6. **`backgroundAIPaused(managed:)`** — see [Background AI paused](#background-ai-paused).
7. **`daemonStopped`** — the daemon has been seen down for `daemonDownGrace` (30 s) or longer. Every later state is a promise that a stopped daemon does not keep. The grace stops a restart from flickering. With the 30 s tick it shows 30–60 s after the stop. It is a line only; the Start button is the app-wide banner's.
8. **`preparing(detail)`** — the newest `pipeline_runs` row is `running`, the daemon runs, and the row is younger than `preparingMaxAge` (2 h). An older `running` row is left from a dead process and falls through.
9. **`error(message)`** — the newest run failed and there is no content.
10. **`waitingForSync(detail)`** — the feature reads synced data, Slack is connected and the first Slack sync has not finished.
11. **`scheduled(Eta)`** — the next run time from the feature's gate.

`FeatureReadiness.line` and `phrase` own every one-line text. The error line carries the first line of the error, cut to 80 characters.

### The first Slack sync

`DaemonManager.lastSyncTime` means "the first Slack sync finished". It is the modification time of `last_sync.json`, which only the Slack sync paths write (the daemon's Slack phase and a foreground `watchtower sync`). Without Slack it stays nil for ever, so rule 10 applies only while Slack is connected. An install with only mail or Jira goes straight to `scheduled`.

### Time words

`Eta` is a set of words, not a countdown:

| Value | Used by |
|---|---|
| `afterCurrentSync` | features that run after the sync in progress |
| `nextCycle(minutes:)` | the default; minutes from `sync.poll_interval`, 15 when it does not parse |
| `at(hour:tomorrow:)` | briefing and day plan, both at the briefing hour |
| `inAboutADay` | people cards, 24 h after `last_people.txt` |
| `inHours(n)` | ideas and streams, 6 h after their stamps, rounded up |
| `afterHistoryLoads` | memory only, "Waiting for history to load" |

`afterHistoryLoads` holds before memory's first `done` run while a history-backfill row younger than 24 h is `running` and the backfill is not off. It beats an older memory error. Go has the same rule in `memoryWaitsForBackfill`: change both (see [history-backfill.md](history-backfill.md)).

### Jira boards

The daemon's Jira sync skips an account with no selected board, so a time would never come true. While a Jira site is connected but no board is picked, Jira's features say "Choose Jira boards to get this", and the button opens Connections → Jira. Only enabled, not removed sites count (`ReadinessQueries.jiraBoardsSelected`).

Limits: the check is for the whole install (one site with a board counts for all), while Go skips per account. Stream Digests also read mail, so they wait for boards only while mail is not connected.

### Features that need Slack Digests

Tracks and people cards run only while Slack Digests is on (`runsOnlyWithDigests`). Content beats this state, so a tab with data keeps showing it.

- **Dual path.** The daemon's gates are in `phaseTrackMyThreads`, `phaseWatchSlot`, `phasePeopleCards` and the people hook in `history_backfill.go`. The Go rows `tracks_starved_without_digest` and `people_starved_without_digest` pin them. `FeatureReadinessTests.testRunsOnlyWithDigestsMatchesTheDaemonGates` scans `internal/daemon/*.go` and fails when a gate joins `Digest.Enabled` with another feature and `runsOnlyWithDigests` does not say so.
- **The button names the feature.** It reads **Turn on Slack Digests**, because it starts another, heavy feature. Never turn Slack Digests on silently: token use must grow only when the owner asks for it.
- **What Turn on switches.** `FeatureReadiness.turnOnFeatureID` returns `slack-digests` while the feature waits for it, and also while a Slack Digests turn-on has an error. An enable whose restart failed leaves Digests on, and then only the retry restarts the daemon.
- **Other places.** Onboarding's Customize row shows the same state and button (`OnboardingFeatureSelection.waitsOnSlackDigests`). Settings → Features warns that Tracks and People Cards stop too (`FeatureManagerSection.cascadeMessage`).

### Background AI paused

Applies with no content, to a feature with `usesBackgroundAI`, while background AI is not allowed. Slack sync, Inbox, the knowledge index, calendar, Jira and Linear never enter it. The line is "Paused — background AI is off" with **Allow background AI…**, or "Off — your organization turned background AI off" with no button. `AppState.backgroundAI` is observed, so an answer shows at once. See [background-ai-consent.md](background-ai-consent.md).

### Owner unknown

The daemon skips briefing, day plan and inbox while it does not know who the owner is (OWNER-02). `FeatureReadiness.honoringOwner` then drops `scheduled`, `waitingForSync` and `daemonStopped` for these three, so the app makes no promise. The other states stay.

### `ReadinessCenter`

`WatchtowerDesktop/Sources/Services/ReadinessCenter.swift` lives on `AppState`, so a reading survives a tab switch. It evaluates again:

- on a GRDB `ValueObservation` of the content tables and `pipeline_runs`, which sees only writes of the app's own process;
- on a change of the observed inputs (daemon status, feature switches, consent);
- on a 30 s tick that reads the database again. The daemon is another process, so its writes show within about 30 s.

A failed read keeps the last reading and the next tick tries again. Before the first read the map is empty, and empty states show no line and no state button.

Content is "any row in the table", not "today's row". A table missing in the middle of a migration reads as no content. Calendar and Linear write no `pipeline_runs` row, so they are never `preparing` or `error`.

## Fresh install: Go and Swift say the same

The daemon skips the hour gate for the first briefing and the first day plan. The app must then say "within ~15 min", not "today at 08:00". Change both sides together.

| | Go decides the run (`internal/daemon/daemon.go`) | Swift says when |
|---|---|---|
| Briefing | `briefingFresh`, used in `shouldRunBriefingAt` | `FeatureReadiness` |
| Day plan | `dayPlanFresh`, used in `shouldRunDayPlan` | `FeatureReadiness` |

- **Briefing is fresh** when there is no `last_briefing.txt` stamp **and** no `briefings` row for any user (`db.HasAnyBriefing`). The row check matters: Reset LLM data wipes the stamp, and an old install must not get an early briefing (`TestShouldRunBriefingAt_StampWipedRowsExistKeepsHourGate`). Also the Inbox was never cleared (`inbox_setup.fresh_start_at` is 0): the clearing deletes every briefing, and a cleared install is not a new one (`TestBriefing_ClearedIsNotANewInstall`).
- **Day plan is fresh** when `day_plans` has no row at all (`db.HasAnyDayPlan`). Go keeps its last day-plan date in memory and loses it on restart, so Swift reads no stamp for it.
- **No database or a database error reads as not fresh** in Go: the hour gate stays and the error is logged. The query runs only when the hour gate refuses.
- **Everything else is unchanged:** the same-day check, the attempt budget (`maxDailyAIAttempts`), the owner check. A first briefing without data spends no attempt and runs again next cycle (`TestDaemon_FirstBriefingNoDataKeepsBudget`).
- **Both use the briefing hour.** The day plan has no hour of its own.

### Stamp files

`LiveReadinessEnvironment.stamp` reads `last_people.txt`, `last_briefing.txt`, `last_ideas.txt` and `last_streams.txt` from the active workspace folder. Go writes them with `saveLast*`: decimal Unix seconds. Spaces around the number are ignored. A missing, unreadable or non-numeric file means "no stamp" on both sides (`ReadinessCenterTests.testGarbageStampReadsNil`).

## First people cards

- **A cycle without data does not count.** `phasePeopleCards` asks `Pipeline.HasData` (`internal/guide/pipeline.go`) before it opens a tracked run. So an empty workspace gets no empty `people` row every cycle, no stamp and no spent attempt, and the next cycle tries again. A failed check runs anyway, so the error lands in a tracked row.
- **Backstop.** When the run itself ends with `OutcomeNoData` or `OutcomeNoOwner`, the daemon writes no stamp. `OutcomeNoOwner` means no Slack account has a known owner: then nobody gets a card, never everybody.
- **The first window ends now.** Usually the window is the 7 days before today. The first digests end today and would count only after midnight, so until the first stamp the daemon sets `Pipeline.FirstRun`.
- **Limit.** A first run that fails part-way starts again over a new window, so users who already have a card get one again. The attempt budget bounds this, and it ends with the first stamp.

## Empty states

- **One owner of the text.** `EmptyStateCopyTable` (`WatchtowerCore/Services/EmptyStateCopy.swift`) holds the icon, title, "what lands here", the feature whose readiness shows, and the main action. `{hour}` is the briefing hour, `{folder}` the Inbox folder's name.
- **Keys.** A `SidebarDestination` raw value, or a key from `InboxFolderListContent.emptyCopyKey`, `InboxLegacyList.emptyCopyKey` or `WatchmanJournalCopy.emptyCopyKey`.
- **Exempt tabs** keep their own states: `usage`, `mcpServer`, `chat`, `home`, `connections`, `notifications`, and Workbench (`projects`), which explains the first workbench itself ([workbench-desktop.md](workbench-desktop.md)). `EmptyStateCopyCoverageTests` checks that each tab either has copy or is exempt, and that the icon is the sidebar's.
- **Views.** `FeatureEmptyState` takes values and closures only. `TabEmptyState` binds it to a tab from `AppState.emptyStateContext`. `ContentAwareEmptyState` keeps a tab's own "nothing here" while its feature is `ready`. A read error shows before the empty state.
- **A module that is not set up**, or is closed by the organization: `TabEmptyState` draws `ModuleNotSetUpView` (what it does, Try, Remove) instead of the readiness line and button; `extra` stays under it. "Getting ready", used but empty, and "not known yet" keep the empty state ([quiet-start.md](quiet-start.md)).
- **Catch Up** shows the readiness of `digests` only: the component takes one feature.

### The one button

`FeatureEmptyState.visibleAction` picks one button:

- `off` or `needsDigests`: Turn on. The tab's own action is hidden while the feature is off.
- `needsSource`: Connect, which opens Connections on that source.
- `backgroundAIPaused`: the retry of a failed turn-on; else the tab's own action when the owner starts it by hand (Catch Up's recap); else Allow, or nothing when the organization turned background AI off.
- any other state: the retry, or the table's main action.

**Turn on** runs `AppState.turnOnFeatureFromEmptyState`: `FeatureManagerService.enableNow` and one daemon restart, not the staged changes of Settings → Features.

- Only one runs at a time. A second click elsewhere says "Another feature is turning on — try again in a moment".
- Errors are kept per feature id, so one tab never shows another's error.
- A failed restart leaves the feature on. The button becomes **Try again** and only restarts. Any later successful start or restart clears that error (`AppState.clearRestartFailedTurnOnErrors`).

### Today without a brief or plan

On an install that already has briefs or plans, today's empty day card says when today's comes, not the first-run text (`InboxDayNothingReady`; `testDayPlanEstablishedWithoutTodaysPlanSaysWhen`). With an unknown owner it gives no time. A half whose feature is off is never offered.

## Tests

- **Core:** `FeatureReadinessTests`, `ReadinessQueriesTests`, `EmptyStateCopyTests`, `FeatureCardCopyTests`.
- **Desktop:** `ReadinessCenterTests`, `FeatureEmptyStateViewTests`, `NoOwnerEmptyStateViewTests`, `EmptyStateTabWiringTests`, `EmptyStateCopyCoverageTests`, `InboxDayPaneTests`.
- **Go:** `internal/daemon/daemon_first_run_test.go` (people runs without data, the hour bypass and its limits), `internal/guide/pipeline_outcome_test.go` (`HasData` is the opposite of `OutcomeNoData`), `internal/db/first_run_test.go`.
