# First run — feature readiness, honest empty states, fresh-install first cycle (2026-10-14)

Board #779. Spec `docs/superpowers/specs/2026-10-14-first-run-home-design.md`
(§1 readiness + empty states = P1, §2 first cycle = P4); plan
`docs/superpowers/plans/2026-10-14-first-run-p1-p4.md`, whose "Spec corrections
found while planning" are folded in below. **P2 (Home: Getting ready + Today,
board #783; Today's cards retired 2026-10-19 by the zones, #717)** is built from `docs/superpowers/plans/2026-10-15-first-run-p2-home.md`
(section "Home (P2)" below). **P3 (Try this → Recent work) is not built** (#785).

The problem it closes: right after onboarding most tabs were a blank page or "No
data", with no word on whether anything would ever land there, and the daemon's
first cycles held people cards back for 24 h and the first briefing and day plan
until the next morning's hour.

## Readiness model (Desktop, P1)

- **Pure evaluator.** `FeatureReadiness.evaluate(_:)`
  (`WatchtowerDesktop/Sources/WatchtowerCore/Services/FeatureReadiness.swift:19`)
  maps `ReadinessInputs` (`WatchtowerDesktop/Sources/WatchtowerCore/Models/Readiness.swift:146`) to a `Readiness` per
  `ReadinessFeature`. No GRDB, no AppState, no clock read: `now` is an input, so
  every rule is a table test in `WatchtowerDesktop/Tests/Core/FeatureReadinessTests.swift`.
- **Precedence** (`FeatureReadiness.swift:23-41`), first match wins:
  1. `off` — the feature's registry id is in `disabledFeatureIDs` (features
     without a switch — Slack sync, calendar, Jira — are never off);
  2. `needsSource(source)` — `ReadinessFeature.source` is not connected
     (`ReadinessSource.isConnected`, `Readiness.swift:77`);
  3. `ready` — the feature's content table has any row; content wins even while
     a new run is going;
  3a. `needsSource(.jiraBoards)` — Jira's features only (`source == .jira`):
     a site is connected but no board is selected on a non-removed site
     (`ReadinessQueries.jiraBoardsSelected`, `jira_boards` is in the observed
     region). The daemon's Jira sync skips an account with no selected board
     (`internal/jira/sync.go`), so an ETA would never come true (#572). The
     line is "Choose Jira boards to get this" (`ReadinessSource.actionTitle`),
     and the action (`performEmptyStateAction(.connect(.jiraBoards))`, Home's
     Getting ready card) opens Connections → Jira (the Boards tab until #899),
     not Settings. Stream
     Digests (`jiraOrMail`) waits on boards only while mail is not connected.
     Only enabled, not removed sites count, and v1 is install-wide (one
     site with a picked board counts for all; Go skips per account). On Home
     it is a waiting card, never a source row, so it keeps the Getting ready
     zone open (`GettingReadyPolicy.entries`);
  3b. `needsDigests` (#575, after 3a; the two never meet: their features are disjoint) — no content, the feature `runsOnlyWithDigests`
     (tracks, people cards) and `slack-digests` is in `disabledFeatureIDs`.
     Dual path with the daemon's compound gates (`phaseTrackMyThreads`,
     `phaseWatchSlot`, `phasePeopleCards` in `internal/daemon/daemon.go`,
     the people backfill hook in `history_backfill.go`); the Go guard rows
     `tracks_starved_without_digest` / `people_starved_without_digest` pin the
     gates, and `FeatureReadinessTests.testRunsOnlyWithDigestsMatchesTheDaemonGates`
     scans every non-test `internal/daemon/*.go` file (any line joining
     `Digest.Enabled` with another `X.Enabled` by `&&`/`||`) and fails when
     such a gate appears or goes without a matching `runsOnlyWithDigests`
     entry. Content beats it so
     a tab with data keeps showing it and Home keeps "Ready — Open". Line
     "Needs Slack Digests" (every place that shows it follows it with a
     **Turn on Slack Digests** button, named because it starts a heavy,
     different feature). `FeatureReadiness.turnOnFeatureID` picks what Turn on
     switches on and keys its progress/error by: `slack-digests` while the
     feature waits on it **and** while a Slack Digests Turn on has an error
     (an enable whose restart failed leaves Digests on, the state moves on to
     `scheduled`, and only the retry restarts — the tab and the Home card keep
     the error and **Try again**). A failed restart's error
     (`featureWasOn`) is cleared by any later successful restart or start:
     `AppState.clearRestartFailedTurnOnErrors` runs from the start queue's
     `DaemonStartQueue.onSuccess` (every successful `restart`, so
     `restartOnChain` and the account-change `restartLogging` too, and every
     start the app reports with `succeeded()`: the banner's Start/Retry, the
     background bring-up, `ensureDaemonRunning`, the LLM-data reset), from
     `DaemonManager.onRunningChanged(true)`, and after a successful empty-state
     Turn on — so a stop timeout (old daemon still running, no flip) clears on
     the next successful restart too. Home shows that error and its
     **Try again** once, on the first card it concerns
     (`GettingReadyZoneView.digestsOfferingCards`). Home's card button goes through
     `HomeLink.turnOn` → `performEmptyStateAction(.turnOn)` with the same busy,
     progress and error (`AppState.digestsTurnOnState`). Onboarding's Customize
     row of a feature on while Slack Digests is off shows **Needs Slack
     Digests** with a **Turn on Slack Digests** button
     (`OnboardingFeatureSelection.waitsOnSlackDigests`) — an offer, never a
     silent switch. Settings → Features' cascade dialog for Slack Digests adds
     "Tracks and People Cards stop running too while Slack Digests is off"
     (`FeatureManagerSection.cascadeMessage`). The launch is not decoupled
     (owner, ask #307), so token spend changes only when the owner turns Slack
     Digests on;
  3c. `backgroundAIPaused(managed:)` (#1886, D15 of the spec,
     [background-ai-consent.md](background-ai-consent.md)) — no content, the
     feature `usesBackgroundAI` (digests, stream digests, tracks, people
     cards, briefing, day plan, ideas, memory; never Slack sync, Inbox,
     knowledge index, calendar, Jira, Linear) and `ReadinessInputs.backgroundAI`
     is not allowed; `managed` = paused by the organization. Line
     "Paused — background AI is off" with **Allow background AI…**
     (`EmptyStateAction.allowBackgroundAI` → `presentBackgroundAIConsent()`),
     or "Off — your organization turned background AI off" with no button. A
     tab whose own primary action is the owner's (`.tabAction`, Catch-Up's
     **Build a recap**) keeps that action and draws no paused line
     (`FeatureEmptyState.ownerActionLeads`). `honoringOwner` keeps the state
     (it is not a promise). The readiness inputs read `AppState.backgroundAI`
     under observation, so an answer or a profile change re-evaluates at once,
     without the 30 s tick (spec D15 places it after `needsDigests`, before
     `daemonStopped`);
  4. `daemonStopped` (#577, owner ask #307 q4) — the daemon is not running and
     has been seen down for `daemonDownGrace` (30 s) or longer
     (`ReadinessInputs.daemonNotRunningSince` = `DaemonManager.notRunningSince`,
     set by the first status read or stop that finds it down, cleared when it
     runs, nil before the first read). Every later state is a promise a stopped
     daemon does not keep, so it wins over all of them; the grace keeps a
     restart (stop, then start) from flickering. The 30 s readiness tick
     re-evaluates the clock, so it shows 30–60 s after the daemon went down.
     The state is a line only ("Watchtower isn't running"); the one Start
     control is the app-wide banner (below). With the owner unknown,
     `honoringOwner` drops it for the owner-gated features like any promise,
     so the owner gap is what Home names;
  5. `preparing(detail)` — the newest `pipeline_runs` row is `running`, the
     daemon is running and `started_at` is under `preparingMaxAge` (2 h,
     `FeatureReadiness.swift:9`). An older `running` row is a dead process's
     leftover (`reapStalePipelineRuns` only reaps after 24 h) and falls through;
  6. `error(message)` — the newest run is `error` and there is no content;
  7. `waitingForSync(detail)` — the feature reads synced data, **Slack is
     connected** and `lastSyncTime == nil` (R7);
  8. `scheduled(Eta)` — the next run time from the feature's gate.
- **Linear (`ReadinessFeature.linear`, 2026-10-18).** No switch, no
  pipeline run (`phaseLinearSync` writes no `pipeline_runs` row), content
  `linear_issues`, source `ReadinessSource.linear`; `.anySource` counts a
  Linear workspace. Home never shows a Connect Linear row (the Jira row is the
  tracker prompt), only a card once Linear is connected. The card's link
  opens Connections on Linear (`homeDestination` → `.connections`; the
  Blockers tab it used to open is gone with the EXECUTION section).
- **`lastSyncTime` means "the first Slack sync finished".** It is the mtime of
  `last_sync.json` (`DaemonManager.readLastSyncTime`,
  `WatchtowerDesktop/Sources/WatchtowerCore/Services/DaemonManager.swift:95`), which only the Slack sync paths
  write: the daemon's Slack sync phase (`internal/daemon/daemon.go:631`) and
  a foreground `watchtower sync` (`cmd/sync.go:608`, `:628`). Without Slack it stays nil for ever,
  so rule 7 applies only while Slack is connected (`FeatureReadiness.swift:37`);
  a mail/Jira-only install goes straight to `scheduled`.
- **`Eta` is a vocabulary, not a duration** (`Readiness.swift:91`):
  `afterCurrentSync`, `nextCycle(minutes:)` from `sync.poll_interval`
  (`parsePollInterval`, garbage → 15), `at(hour:tomorrow:)`, `inAboutADay` (the
  people 24 h throttle from `last_people.txt`), `inHours(n)` (ideas/streams 6 h
  from `last_ideas.txt`/`last_streams.txt`, rounded up), `afterHistoryLoads`
  (memory only, "Waiting for history to load": before memory's first `done`
  run, a `running` history-backfill row started < 24 h ago and the backfill not
  switched off; beats an older memory error; dual path with Go's memory gate, see
  `history-backfill.md` § Memory gate, #578). No countdowns. Phrases
  and the one-line state wording live in `FeatureReadiness.phrase`/`line`
  (`FeatureReadiness.swift:94-115`): "Off — Turn on", "Connect Slack to get
  this", "Watchtower isn't running", "Preparing now", "Didn't work yet — retries automatically · <first line
  of error_msg, ≤ 80 chars>", "Starts after the first sync", "Within ~15 min",
  "Today at 08:00", "In about a day". The spec's "link to Usage → Pipelines" on
  `error` is not built.
- **Pipeline names and content tables.** `ReadinessFeature.pipelineName`
  (`Readiness.swift:28`) and `ReadinessQueries.contentTable`
  (`WatchtowerDesktop/Sources/WatchtowerCore/Database/Queries/ReadinessQueries.swift:11`). Calendar is the one untracked
  feature (no pipeline name, so never `preparing`/`error`). Day plan **is**
  tracked, as `day_plan` (plan correction 1; the spec said it was not). Content
  is whole-table `EXISTS` (one owner per workspace); briefing and day plan count
  **any** row, not today's (plan correction 4 — "today's" is a Home concern). A
  table missing mid-migration reads as no content.
- **`ReadinessCenter`** (`WatchtowerDesktop/Sources/Services/ReadinessCenter.swift`)
  is app-wide on `AppState` (`WatchtowerDesktop/Sources/App/AppState.swift:53`), so a reading survives tab
  switches. It re-evaluates on a GRDB `ValueObservation` of the content tables
  and `pipeline_runs`, on any change of the observable inputs it reads
  (`DaemonManager` status poll, `FeatureVisibilityStore`) and on a 30 s tick
  that re-reads the DB. The observation sees only this process' writes; the
  daemon's (another process) reach readiness through the tick's re-read, so a
  daemon write shows within ~30 s. A failed observation or re-read keeps the
  last reading, and the next tick tries again; before the first DB read the map
  is empty and the empty states show no readiness line and no state-gated
  button (`FeatureEmptyState.swift:106`).

- **Owner gate (OWNER-02).** The daemon skips briefing, day plan and inbox
  while the owner is unknown, so `AppState.emptyStateContext` passes their
  readiness through `FeatureReadiness.honoringOwner`: a `scheduled` or
  `waitingForSync` state reads nil then (no line); off, needs-source, error,
  preparing and ready stay.

### The daemon banner (#577)

One banner over every tab (`MainNavigationView`'s top inset,
`DaemonBannerView`, `AppState.daemonBanner` → `DaemonBanner.current`), first
match wins:

- `starting` — the banner's Start is waiting for the daemon
  (`AppState.isStartingDaemon`): "Starting Watchtower…" with a spinner, no
  buttons; a second Start meanwhile is ignored.
- `failed(reason)` — `AppState.daemonStartFailure`, stored on the start queue
  (`DaemonStartQueue.failure`) so restarts made outside AppState land here too:
  a start that exited non-zero ("The background sync did not start:
  <reason>."), a detach that exited 0 but no daemon within
  `daemonStartWaitBound` (60 s, polled every second — a first start after an
  update runs migrations first; `daemonDiedAfterStartText`), a background
  restart that failed (`DaemonStartQueue.restartLogging`, the Meetings tab's
  restart), the launch start failing (with a daemon still running after it —
  the old one, still exiting or not stopped — it reads as a restart failure,
  `daemonOldStillRunningText`), or a `watchtower` call stopped at its bound. **Retry**, **Open
  Logs** (the Logs window), **Dismiss**. Only a successful start or restart
  clears it (`DaemonStartQueue.restart`, the banner's Start, a bring-up, the
  Meetings tab's restart, Reset LLM data), or a daemon newly up
  (`DaemonManager.onRunningChanged` fires on a flip only): a poll that merely
  sees the old daemon still running after a failed restart leaves it.
- `stopped` — `ReadinessCenter.daemonDown`, the same
  `FeatureReadiness.isDaemonDown` rule as the readiness state (30 s grace):
  "Watchtower isn't running, so nothing new arrives." with **Start** and
  **Dismiss**.

Dismiss hides both at once: it clears the failure and records this down
stretch (`stoppedBannerDismissedFor` = `DaemonManager.notRunningSince`); a
start and a new stop bring "isn't running" back. That is also how an owner who
stopped sync on purpose (`watchtower sync stop`) keeps it away; there is no
separate "stopped on purpose" state.

Start and Retry run `AppState.startDaemonFromBanner`. With a daemon running
and a failure on the banner, the failure is a restart that did not take (the
old daemon kept running, so a new account or feature is not wired in): Retry
runs a real restart (`restartWaiting`) and clears only on success. A running
daemon with nothing on the banner needs nothing. With no daemon,
`startDetached`, then the wait above.

**One start queue.** Every daemon start, stop-then-start and restart the app
makes runs on `DaemonStartQueue`, one item at a time. The entry point is
`AppState.enqueueDaemonStart` (and `restartOnChain` for a plain restart)
wherever `AppState` is at hand; the account view models and Google sign-in,
which have no `AppState`, use `LiveDaemonRestarter` /
`DaemonManager.restartLoggingQueued` on `DaemonStartQueue.shared`, the queue
`AppState` uses in production. Items:
the launch `ensureDaemonRunning`, onboarding's and Run setup again's
`bringUpDaemonInBackground`, the banner, a tab's Turn on and the feature offer
(`restartOnChain`), the Meetings tab's restart, every account and grant change
(`LiveDaemonRestarter`, Email/Calendar accounts, `GoogleAuthService`,
`GoogleConnectFlow`), Settings → Features and Confluence spaces, the Inbox
action strip, Reset LLM data (stop, wait for the exit, wipe and restart as one
item), Settings → Slack disconnect (stop, disconnect, start as one item; the
config and the Workspaces list are re-read whatever the outcome) and the full
reset (`AppState.stopDaemonAndRemoveEverything`: stop through `daemonControl`,
wait for the exit, and only then delete — a daemon that did not stop deletes
nothing and Settings shows `resetDaemonDidNotStopText`).

Items have no timeout of their own, so they never overlap. Every `watchtower`
call inside one is bounded where it runs (`DaemonManager.cliCallTimeout`,
60 s: past it the CLI process gets SIGTERM, SIGKILL 2 s later, and is reaped
before the call throws `.timedOut`; a daemon already handed off by `--detach`
is not touched), and the pid waits are bounded too (`restartStopGrace`,
`daemonStartWaitBound`), so an item always ends; Reset LLM data and the full
reset include the 60 s stop wait. Non-CLI work inside an item (the Slack
disconnect's `auth logout` runner) is not bounded here. An item never enqueues
onto the queue and awaits it. Outside it:
the launch-time CLI-store stop and the quit stop. The Google reconnect alert
no longer restarts on its own (a successful connect already does). The
Meetings tab has no message of its own while the daemon is down or after a failed restart (its restart goes through `restartOnChain`): the app-wide
banner says it.

### Fresh-install rule — Go ↔ Swift dual path

The daemon skips the hour gate for the first briefing and the first day plan;
the Desktop must say "within ~15 min", not "today at 08:00", for the same state.
Change both sides together.

| | Go (decides the run) | Swift (says when) |
|---|---|---|
| Briefing | `briefingFresh` `internal/daemon/daemon.go:1781`, used at `:1767` | `FeatureReadiness.swift:47-52` |
| Day plan | `dayPlanFresh` `internal/daemon/daemon.go:2078`, used at `:2050` | `FeatureReadiness.swift:53-59` |

- **Briefing fresh** = no `last_briefing.txt` stamp **and** no `briefings` row
  at all, for any user (`db.HasAnyBriefing`, `internal/db/briefings.go:43`;
  Swift: `contentPresent` lacks `.briefing` and `stamps.lastBriefing == nil`).
  Owner-agnostic (plan correction 3): `shouldRunBriefing` has no owner in scope.
  The row check is what keeps a wiped stamp (Reset LLM data,
  `DaemonStampFiles.clear`) from re-triggering an early briefing on an old
  install (`TestShouldRunBriefingAt_StampWipedRowsExistKeepsHourGate`).
  Since the quiet start also: the Inbox was never cleared
  (`inbox_setup.fresh_start_at` is 0). The clearing deletes every briefing, and
  a cleared install is not a new one
  (`TestBriefing_ClearedIsNotANewInstall`).
- **Day plan fresh** = no `day_plans` row at all (`db.HasAnyDayPlan`,
  `internal/db/dayplans.go:207`). DB-only: `lastDayPlanDate` is in memory and
  lost on restart (plan correction 2), so Swift reads no stamp for it.
- **A DB error, or no DB, reads as not fresh** in Go: the hour gate keeps
  applying and the error is logged. The freshness query runs only when the hour
  gate refuses. Everything else is unchanged: same-day check, attempt budget
  (`maxDailyAIAttempts`), owner check, the pipelines' own "no data → (0, nil)"
  skip. A no-data first briefing spends no budget and the next cycle tries
  again (`TestDaemon_FirstBriefingNoDataKeepsBudget`).
- `shouldRunBriefing` is split into `shouldRunBriefingAt(now)`
  (`daemon.go:1757`) so the gate tests don't depend on the hour they run at
  (plan correction 7).
- After the first one exists Swift's `daily` (`FeatureReadiness.swift:75`)
  mirrors `shouldRunBriefing`: ran today → "tomorrow at HH:00"; before the hour
  → "today at HH:00"; otherwise the next cycle.

### Stamp-file parsing contract

`LiveReadinessEnvironment.stamp` (`WatchtowerDesktop/Sources/Services/ReadinessCenter.swift:200`) reads
`last_people.txt`, `last_briefing.txt`, `last_ideas.txt`, `last_streams.txt`
from the active workspace directory. Format = what Go's `saveLast*` writes
(`internal/daemon/daemon.go:1692`, `:1716`, `:1740`, `:1816`): decimal unix
seconds, whitespace trimmed. Missing, unreadable or not an integer → nil ("no
stamp"), the same as Go's `loadLast*` (`daemon.go:1679`, `:1803`) and pinned by
`ReadinessCenterTests.testGarbageStampReadsNil`.

## Honest empty states (Desktop, P1)

- **Copy table.** `EmptyStateCopyTable`
  (`WatchtowerDesktop/Sources/WatchtowerCore/Services/EmptyStateCopy.swift:39`)
  is the one owner of each tab's empty-state text: icon (the tab's sidebar
  symbol), title, "what lands here", whose readiness shows and the primary
  action. Keyed by `SidebarDestination.rawValue` because `SidebarDestination`
  lives in the Desktop target (plan correction 5). `{hour}` is filled from
  `briefing.hour` (the day plan has no hour of its own since C2, 2026-10-22:
  it is made with the brief by the Morning brief built-in). Exempt tabs, which keep their own states:
  `usage`, `mcpServer`, `chat`, `home`, `notifications`, `connections` (a card
  per service, never empty) and Workbench (`"projects"`, its persisted raw
  value, R1), whose page is `FirstWorkbenchView`; `search` and `boards` left with their tabs (#899).
  `EmptyStateCopyCoverageTests` sweeps `SidebarDestination.allCases`: every tab
  has copy XOR is exempt, and the icon matches the sidebar's.
- **C1, the one Inbox (2026-10-22, board #861):** the `briefings`, `dayPlan`,
  `tracks` and `ideas` destinations are gone. The table is now keyed by a
  `SidebarDestination.rawValue` or an Inbox filter's `InboxFilter.emptyCopyKey`:
  All → `inbox`, Day → `briefings` (the `{hour}` row, **Change the hour**),
  Messages → `inboxMessages`, Tracks → `tracks`, Ideas → `ideas`, Automations →
  `inboxAutomations` (no feature, no status line). `TabEmptyState(copyKey:)`
  draws a filter's empty list; the empty All and Day lists show
  `NoOwnerEmptyState` while the owner is unknown, and All keeps the reaction
  cheat sheet. The `dayPlan` row stays for `featureCard` (Getting ready).
  Generate Briefing, the Day Plan screen's empty state and Ideas' Create /
  Find Ideas left with their screens: the day card's **Make today's brief and
  plan** (today's placeholder), **Make today's brief** (a plan-only today, or
  the placeholder with Day Plan off), **Make today's plan** (a brief-only
  today, or the placeholder with Daily Briefing off) and the Ideas filter's
  `+` and ⋯ → **Find Ideas in Past Messages…** replace them. With both
  features off no filter lists the placeholder (`InboxFeedSnapshot.briefingOn`
  / `dayPlanOn`, from the disabled feature ids passed to `InboxFeedQueries.read`).
- **Inbox builder B (2026-11-08):** the filters are gone ([inbox-folders.md](inbox-folders.md));
  `InboxFilter` and its `emptyCopyKey` with them, and the `inboxAutomations` key.
  The table is keyed by a `SidebarDestination.rawValue`, an Inbox folder's
  key (`InboxFolderListContent.emptyCopyKey`: root → `inbox`, "Your Inbox is
  empty" with **New Automation…**; an owner folder → `inboxFolder`, "Nothing in
  {folder} yet"; Needs approval → `inboxApprovals`) or a root legacy list's
  `InboxLegacyList.emptyCopyKey` (Track my threads → `tracks`, Idea finder →
  `ideas`, Messages → `inboxMessages`). The day half's first-run copy is the
  `briefings` row; the day card has no **Done** (ask #607), so
  `inbox.dayCardDone` is gone. The C1 bullet above records C1 as shipped.
- **Views.** `FeatureEmptyState` (`WatchtowerDesktop/Sources/Views/Components/FeatureEmptyState.swift`) is
  values and closures only (ViewInspector-driven, no `@Environment(AppState)`);
  `TabEmptyState` (`WatchtowerDesktop/Sources/Views/Components/TabEmptyState.swift`) binds it to one tab
  from an `EmptyStateContext` that `AppState.emptyStateContext`
  (`WatchtowerDesktop/Sources/App/AppState+EmptyState.swift:8`) builds. Tab-specific content stays inside
  as `extra`: Catch-Up's first-sync line, the Inbox reaction cheat sheet,
  `NoOwnerEmptyState` and Generate on Briefings/Day Plan, Ideas' Find
  Ideas/Create, Meetings' connect options, Targets' "React with an emoji in
  Slack" line (R11). `ContentAwareEmptyState` (`TabEmptyState.swift:86`) keeps a
  tab's own "nothing here" (nothing upcoming) while its feature is
  `ready` — Meetings' empty list. A tab's read error shows
  before its empty state. "No matches" filter states are untouched.
- **A module that is not set up** (quiet start, spec
  `docs/superpowers/specs/2026-12-27-quiet-start-design.md` Part 2). While the
  tab's module (`ModuleTable`) is not set up or is closed by the organization,
  `TabEmptyState` draws `ModuleNotSetUpView` (what it does, Try, Remove)
  instead of the readiness line and button above; `extra` stays under it.
  "Getting ready", used but empty, and "not known yet" keep the empty state.
  `ModuleStateStore` (`AppState.modules`) is the one place that knows, and the
  only writer of `module_state` after migration 00278 ([quiet-start.md](quiet-start.md)).
- **No workbench yet** (same spec, §2.5). The Workbench tab does not use
  `TabEmptyState`: it draws `FirstWorkbenchView` whenever the list was read and
  is empty, also after the last workbench was deleted; see `workbench.md`.
- **The one button** (`FeatureEmptyState.visibleAction`, `:103`): Turn on while
  `off` — for **any** off feature with a registry id, hiding the tab's own
  action while off (R13); Connect <source> while `needsSource`; otherwise the
  table's action ("Change the hour" for the hours, which since C2 opens
  Automations on the Morning brief row, `EmptyStateAction.openBuiltin` —
  Settings → Features until then, owner, ask #299 —, "Build a recap", "New target"). Turn on and Connect
  never show in a state that doesn't call for them.
- **Turn on** goes through `AppState.turnOnFeatureFromEmptyState`
  (`WatchtowerDesktop/Sources/App/AppState.swift:1215`, plan correction 6): `FeatureManagerService.enableNow`
  (the direct `features enable` path, FEAT-03 fast-forward included, never
  Settings → Features' staged changes) and one daemon restart, like
  `acceptFeatureSuggestion`. One at a time: a second click elsewhere says
  "Another feature is turning on — try again in a moment". Errors are keyed by
  feature id (R15, `AppState.swift:1193`), so one tab's error never shows under
  another's Turn on. A failed restart leaves the feature on; the button stays
  as **Try again** and only restarts. An error recorded while the feature was
  off goes stale once it is on another way (`emptyStateTurnOnError`, `:1201`).
- **Day Plan, established install** (owner, ask #299): with day-plan rows
  (`.dayPlan` ready) but no plan for the date, `DayPlanView.emptyState` showed
  only "Today's plan at or after HH:00" (`todaysPlanLine`, the day-plan hour)
  instead of the first-run screen. Moved with the Day Plan screen in C1
  (2026-10-22, T11b) to today's placeholder day card (`InboxDayNothingReady`:
  `todaysPlanLine` and its brief twin `todaysBriefLine` while the feature is
  `.ready`, the first-run copy otherwise, no time with no owner; test
  `InboxDayPaneTests.testDayPlanEstablishedWithoutTodaysPlanSaysWhen`), which
  offers **Make today's brief and plan** (`briefing generate`, then
  `day-plan generate --date <today>`). A brief-only today says "No plan for
  this day yet." and offers **Make today's plan** (`InboxDayPlanBlock`); a
  plan-only today offers **Make today's brief**. A half whose feature is off
  is never offered: the placeholder says and makes only the other one.
- **Catch Up** reads the readiness of `.digests` only (R10; the spec said digests
  + inbox, the component takes one feature).
- **Spec §1.5 deviation as built:** the Inbox row has no button — the reaction
  cheat sheet is inline (spec row updated). Since C1 T11b the All filter
  lists today's day card once the owner is known, so the cheat sheet then
  sits behind the Inbox's "?" card; with no owner All stays empty, with OWNER-02 and the sheet.
  Since inbox builder B the root lists today's Morning brief entry once the
  owner is known, and the cheat sheet is a question of the menu's "?" card
  ("Which reactions are commands?", `in-app-help.md`).

## Fresh-install first cycle (Go daemon, P4)

- **People cards no longer lock out for 24 h after a no-data cycle.**
  `guide.Pipeline` reports why it returned zero: `RunOutcome`
  (`internal/guide/pipeline.go:83`) — `OutcomeGenerated`, `OutcomeCovered` (every
  active user already has a card for the window), `OutcomeNoData` (no active
  users with enough messages, or no situations yet; `:236`, `:268`).
- **A no-data cycle writes nothing.** `phasePeopleCards`
  (`internal/daemon/daemon.go:1213`) asks `Pipeline.HasData`
  (`internal/guide/pipeline.go:189`, the negation of `OutcomeNoData`) **before**
  `trackedPipelineRun` (`daemon.go:1235`), so a workspace without data writes no
  empty `people` row in `pipeline_runs` every cycle (the `phaseWatchSlot`
  precedent). A failed check logs and runs anyway, so the error lands in a
  tracked row. `LastOutcome() == OutcomeNoData` after the run (`daemon.go:1250`)
  is the backstop for a window that moved between the check and the run: no
  stamp. Either way a no-data cycle does not stamp `last_people.txt`, records no
  attempt and retries next cycle. Generated and covered runs stamp as before.
- **The first run's window ends now.** Run's window is the 7 days ending at
  the start of today, and a fresh install's first digests end now
  (`period_to` = the digest run), so they would only count after midnight.
  Until the first stamped run (`lastPeople` zero) the daemon sets
  `Pipeline.FirstRun` and the window ends now instead. Limit: a first run that
  fails part-way retries over a new window (it ends at the next cycle's now),
  so the users it already carded are carded again — bounded by the attempt
  budget, and only before the first stamp.
- **Briefing and day plan** — the fresh-install bypass above. One briefing and
  possibly one day plan move earlier on day one; people cards run in the first
  cycle that has situations. Runs per day do not grow.
- `docs/daemon-pipeline.md` (people first-cycle note, briefing throttling,
  cadence table) carries the same rules.

## Home (Desktop, P2)

Board #783, spec §3. Home is the page the app opens on: a **Getting ready**
zone while the install is still filling up, then (since 2026-10-19, #717) the
feed, Workbench, links and numbers — what needs the owner now. It composes
nothing: no AI call, no DB write; every zone reads existing tables (the feed's
Done/Hide is the one writer), and Getting ready reads P1's readiness.

### Background AI card (2026-11-18, #1886)

While background AI is paused or forbidden, `HomeContent` draws one card from
`HomeBackgroundAICard.make(AppState.backgroundAI)` (Core; nil while allowed),
after the purge banner and above the Getting ready zone, outside
`GettingReadyPolicy` and independent of its snapshot, so the zone's Hide never
removes it. Paused (owner or not answered): "Background AI is paused" with
**Allow background AI…** (opens the consent sheet). Organization: "Background
AI is off", the Managed badge and no action. It stays until the state turns
allowed; no sheet or alert comes back by itself (D10). See
[background-ai-consent.md](background-ai-consent.md).

### Purge banner (2026-10-21, #601)

`AccountPurgeBanner` (`Views/Home/AccountPurgeBanner.swift`) sits above
Getting ready while `AccountPurgeCenter.openRows` is non-empty: one red line
per account whose data is scheduled for deletion or being deleted
(`AccountPurgeNoticePolicy.line`), **Reconnect** only while `state =
'scheduled'`. See [revoke-purge.md](revoke-purge.md).

### Destination and landing

- `SidebarDestination.home` (`WatchtowerDesktop/Sources/App/SidebarDestination.swift:5`)
  is the first root item (`rootItems`), has no feature or source gate
  and so shows on every install, and is exempt from the shared empty state
  (`EmptyStateCopyTable.exempt`, `EmptyStateCopy.swift:75`).
- **Launch default** — `AppState.selectedDestination` starts at `.home`
  (`AppState.swift:19`).
- **Fallback** — `SidebarDestination.fallbackDestination` returns
  Home for any tab that is no longer visible, a removed module's included (it was Inbox, else Workbench).
  A Home link to a tab hidden right now is left to that fallback, so a stale
  link lands back on Home.
- **Onboarding** — a first run lands on Home for every goal set
  (`landOnHome`, `AppState.swift:1237`, called at `:875`); a setup re-run keeps
  the current tab. `OnboardingFinishPlan.landing` (Catch-Up / Workbench / AI
  Chat by goal) is gone.
- Existing deep links are unchanged: notifications, the mobile hub and Quick
  Capture land where they did.
- The first sync's line moved to `AppState.firstSyncLine`
  (`WatchtowerDesktop/Sources/App/AppState+Home.swift:18`), shared by
  Catch-Up's empty pane and Home's Getting ready.

### `HomeCenter`

`HomeCenter` (`WatchtowerDesktop/Sources/Services/HomeCenter.swift:70`) holds
the `HomeSnapshot` on `AppState` (`AppState.swift:65`), so a read survives tab
switches (`HomeCenterSurvivesNavigationTests`); `HomeView` only binds it and
never reads on its own. It is started with the main app's DB wiring right
after `ReadinessCenter` (`AppState.swift:1466`), which both launch and
`completeOnboarding()` reach, and stopped on quit.

- **Inputs.** The Workbench, feed and links reads (`HomeQueries.workbench`, `HomeFeedQueries.read`, `HomeLinksQueries.read`) and the numbers read, `ReadinessCenter`'s map and
  hours, and `HomeEnvironment` (`HomeCenter.swift:8`): `now`, `calendar`,
  `ownerKnown`, `firstSync` (`AppState.firstSyncLine`), the live sessions and the allowed links/feed
  sources (`AppState.homeLinksAllowed`, `homeFeedSourcesAllowed`, `AppState+Home.swift:32`/`:43`). (Before #717: the Today read and `homeTodayCardsAllowed`.)
- **When it reads.** One combined read (`pool.read`: Workbench asks and
  suggestion, feed, links) under a GRDB `ValueObservation` over
  `HomeQueries.observedTables + HomeFeedQueries.observedTables +
  HomeLinksQueries.observedTables` (tables that exist; one missing mid-migration
  is left out of the region) sees this process' writes. The numbers have their
  own read and observation over `HomeNumbersQueries.observedTables`, with their
  own token, so a slow count never holds the feed. A 30 s tick re-reads both for
  the daemon's writes (another process) and keeps the feed's minutes current.
  Each read takes a token; a read is applied only if it started after the last
  applied one (`token > landedToken`), so a slow older read never overwrites a
  newer one. A readiness, owner, first-sync, live-session or visibility change
  rebuilds from the last reads without touching the DB. A failed pool read is
  logged and publishes the last data (or an empty one) with each zone saying so
  ("Couldn't read <zone> — see the log.", numbers show "—"): never an endless
  spinner, and stale content never passes as the all-clear; the next tick tries
  again. Until the first read lands the snapshot is nil and Home shows a spinner.
- **Getting ready memory** — `GettingReadyStore` (`HomeCenter.swift:23`), per
  install in `UserDefaults`; `HomeCenter` is its only writer:

  | Key | Type | Meaning |
  |---|---|---|
  | `home.gettingReady.hidden` | Bool | the owner's × — the zone is gone for good |
  | `home.gettingReady.firstShownAt` | Double, unix s | first time the zone was shown (the 3-day fold anchor) |
  | `home.gettingReady.completedAt` | Double, unix s | every card reached ready/error |

  A missing key, or a value of another type, reads as false/nil.

### Getting ready — `GettingReadyPolicy`

`GettingReadyPolicy.step`
(`WatchtowerDesktop/Sources/WatchtowerCore/Services/GettingReadyPolicy.swift:13`)
is pure: readiness, owner, memory, `sawUnready` (launch-scoped) and `now` in;
the zone and the memory to persist out. Rules, first match wins:

1. Readiness not evaluated yet (empty map) → hidden; no flicker before P1's
   first evaluation.
2. The owner's × (`hidden`) → hidden.
3. `completedAt` set → "Everything's ready" if the zone showed unready cards
   during this launch, else hidden (gone on the next launch).
4. `firstShownAt` more than 3 days ago (`foldAfter`) → hidden, whatever is
   still scheduled or failing.
5. Cards = the features whose readiness (through
   `FeatureReadiness.honoringOwner`, OWNER-02) is neither `off` nor
   `needsSource`, in `ReadinessFeature.allCases` order. Each `needsSource`
   feature goes into one row per missing source ("Connect Slack to get
   …", naming the tabs its features fill, with **Connect Slack**; Jira has no
   tab, so its row names where its issues show up). The
   zone opens on a card with a source (`source != .none`) or on a Connect row
   that a switched-on feature (`featureID != nil`) waits for — goals picked,
   Connect skipped, so every feature waits on a source and there is no card.
   Neither → hidden: a Development-only install (the knowledge-index card,
   Connect rows for the bare Slack/Calendar/Jira sources) does not open it.
6. Some card with a source, and every card terminal (ready or error) →
   (`daemonStopped` is not terminal — tone `waiting` — so a stopped daemon
   never completes the zone; its cards only carry the line, Start is the
   app-wide banner's)
   `completedAt = now`; "Everything's ready" if the zone showed unready cards
   during this launch, else hidden. A zone of Connect rows only (perhaps with
   the knowledge-index card) is never complete: it stays until a source
   connects.
7. Otherwise → shown, `firstShownAt` set once.

**Background AI paused (#1886).** Cards of features in `backgroundAIPaused`
are left out of the zone: Home's one Background AI card speaks for them.
While any feature is paused the zone never writes `completedAt` (rule 6 does
not fire); it stays shown with its other cards, Connect rows and Hide, and
with nothing left to show it hides without completing, so the AI cards come
back once background AI is allowed (`GettingReadyTests.testPausedHoldsCompletion`,
`testPausedLeavesAIFeatureCardsOut`).

The zone is compact (owner, ask #432, 2026-10-19): a `HomeZone` titled
GETTING READY with "N of M ready" — the zone's one counter —, one row per
feature not ready yet (status dot, title, P1's `FeatureReadiness.line`, the
row's fix; `whatItIs` is the tooltip), then the ready features as links on one
**Ready** line, then the Connect rows. A ready feature stays on that line until
every card is terminal (owner, ask #304); no new ETA phrase, no countdown.
`off` features are not cards (they are P3's). Card text is
`EmptyStateCopyTable.featureCard` (`EmptyStateCopy.swift:147`). A ready
feature's link goes to its tab
(`AppState.homeDestination`, `AppState+Home.swift:61`; Slack sync →
Statistics, knowledge index → AI Chat, Jira → Connections on Jira, #899;
Linear → Connections on Linear);
**Connect** runs the empty states' `performEmptyStateAction(.connect)`, which
opens the Connections tab on the source (`ConnectionService(readinessSource:)`;
a source naming several opens the overview). While the first sync runs,
its line (Catch-Up's) shows on top of the cards.

### Home H2 (Inbox redesign, 2026-11-30, #2427)

Spec `docs/superpowers/specs/2026-11-28-inbox-redesign-design.md` §5 (D4, D5, D9; owner asks #1882, #1890, #1898). **This amends ask #432's layout: its "fills the whole width" stays, its two columns (feed left at about 60/40, side column right) are replaced by rows.** Everything below about the feed zone, `HomeSideColumn` and `HomeColumnsLayout` on Home is history; `HomeColumnsLayout` still lays out `ProjectDetailView`.

- **Rows** (`HomeRowsLayout`, `Views/Home/HomeRowsLayout.swift`): row one is **Waiting for you** and **Daily brief** at 3 : 2, as tall as the taller of the two; row two is three equal tiles of one height (`HomeTile.minHeight` 150 pt): Workbench (left out when it has nothing and no coach note), Watchman and Today in numbers (shown once the first read lands); then the links line (Briefing · Day plan · Catch-Up · Digests, and **Learn Watchtower**, which presents `LearnAllSheet`: the zone of three cards is gone, `LearnSelection.home` is no longer drawn). Getting ready and the banners stay above row one. Below `HomeContent.twoColumnWidth` (900 pt) every child stacks in the same order.
- **Waiting for you** (`HomeWaitingZoneView`, `HomeWaitingModel`, `Services/HomeInboxCenter.swift`) reads the Inbox feed under the `all` filter: Go's waiting group, the same data as the badge, never `HomeFeedQueries.openMessageRows`. Up to five rows (`HomeWaitingPress`: Approve at the digest the row showed, Done on a reminder, Reply or the thread row's own press, else Review, which opens the card), then **N more ›**; **Inbox ›** opens the Inbox as the owner left it, the others on All without overwriting the saved filter. A save_automation row and any approval the Inbox gate does not offer shows **Review**, not Approve. No rows: "All clear — nothing waits for you."; a failed read: "Couldn't read the Inbox." with Retry (failed ≠ all-clear, PROJ-01).
- **Daily brief** (`HomeBriefZoneView`): today's brief card (meetings with times, urgent, due today and overdue targets) with **Whole brief ›**, which opens the card and marks it read; before it exists, `FeatureReadiness`'s line then the calendar's meetings and the targets read directly with `HomeFeedQueries`; failed parts show "Couldn't read today's plan." with Retry, never an empty day. Home draws no conflict mark: the feed carries none for the plan.
- **Gone from Home** (C3): the NOW line, the 72-hour feed, **N more** paging and the Done/Hide hover buttons on `inbox_items` rows (attention detection feeds Catch Up only since the demolition); Waiting for you's buttons press `inbox.act`.
- **Sidebar** (D1, `SidebarDestination.rootItems`): Home, Inbox, Targets, Workbench, Automations, Meetings; FOCUS is Catch Up alone; a stale `inbox` id in `sidebar.hiddenItems` is ignored. The Inbox badge is `InboxRootModel.badge`, the waiting count.
- Tests: `HomeViewTests` (the rows, `HomeRowsLayout`), `HomeWaitingInboxTests`, `HomeLinkTests`; design shots `home-*`.

### Home with switches (2026-12-06, #1198)

Spec `docs/superpowers/specs/2026-12-06-home-switches-design.md` (D1–D18; owner asks #1072, #1073, #1074, #1077, #1079, #1097, #1104, #1106), mockups `docs/design/mockups/home-switches/`. **This amends Home H2's layout (ask #1073): its rows and equal tiles are replaced by two aligned columns.** `HomeRowsLayout` and `HomeTile.minHeight` are deleted; the H2 notes above on the rows and the Daily brief tile are history.

- **Grid** (`HomeGridLayout`, `Views/Home/HomeGridLayout.swift`): columns 3 fr : 2 fr with `Spacing.page` between. Rows 1–2: the left column stacks **Waiting for you** then **Workbench**, the right holds **Day**, which takes exactly the left column's height (its content never sets it: a long timeline or an expanded Week day scrolls inside Day, C9). Day has a floor (header, switch, six 44 pt hour rows, the lines under); only a left column shorter than it is stretched, and then Waiting fills it with rows (D15). Row 3: **Learn Watchtower** left, **Watchman** over **Numbers** right, as tall as the taller side (Numbers takes the difference, Watchman never stretches); with Learn hidden, Numbers left and Watchman right (D14). No block has `maxHeight: .infinity`. Below `HomeContent.twoColumnWidth` (900 pt) one column: Waiting, Day, Workbench, Learn, Watchman, Numbers, links. (Since the quiet start **Not set up** stands between these rows, and Watchman's block may be absent: next section.) Banners, the background AI card and Getting ready stay above the grid.
- **Header** (D10): "Home" and `HomeContent.dateLine`; no greeting, nothing depends on the time. The help line under Home is gone (C13); ⌘/ and Help › User Guide stay in the Help menu.
- **Switches** (D8, D9): one `KitSegmentedPicker` per block, state in the app-wide `HomeSwitches` on `HomeCenter`, persisted per install by `HomeSwitchStore` (`UserDefaults.standard`): `home.waiting.view` `new`|`older`, `home.day.view` `today`|`tomorrow`|`week`, `home.numbers.view` `today`|`week`; defaults new, today, today. Only the owner's press writes a key; a missing or unknown value reads as the default (logged once per launch, key name only). No weekday or time rule exists.
- **Waiting for you**: New / Older from Go's `older` flags and `waiting_older` sums, Dismiss all older than 30 days, Slack drafts named by `Approval.recipient`; [inbox-core.md](inbox-core.md) "The list on the clients". No Home row is `.kitPrimary` (C7): Watchman's **Turn On** is Home's only prominent button.
- **Day** (`HomeDayZoneView`, replaces `HomeBriefZoneView`; pure builder `HomeDayBuilder`): Today and Tomorrow as an hour timeline (the whole hour before the first timed meeting to the hour after the last, reaching now on Today; clamped to the local day; overlaps side by side in `Tone.warning`, a `Tone.error` now line on Today, an all-day line from `isShownAllDay`, past-midnight labels "23:00 → 01:30"). Under Today: Urgent (today's brief, or the readiness line before it), Due today, Overdue (C14), the overlaps line, **Whole brief ›**; under Tomorrow: Due tomorrow, the overlaps. Week: Monday to Sunday local (C2), a click expands that day's timeline in place (one at a time, `@State`, never saved; the switch stays on Week). "No meetings" with the next meeting up to 14 days ahead (C4). A failed part says "Couldn't read today's plan." with Retry, never an empty day.
- **Workbench** (`WorkbenchZoneView` over `HomeWorkbenchSummary`): header "1 ready · 2 running · 10 asks"; up to 3 ready-to-check sessions with **Check** (Branch review), no PR label (D16); up to 5 workbench lines ("2 running · 1 needs approval · 1 failed · 4 asks · 3 questions, 1 review", D17: a line with nothing to say is not drawn), oldest ask's age amber past 7 days, then "N more ›"; Coach suggests at the bottom. A failed read: "Couldn't read the workbench." with Retry, the live sessions still shown.
- **Learn Watchtower** is a block again (D4, [learn.md](learn.md)); the links line carries **Learn Watchtower** only while the block is hidden (`HomeContent.showsLearnLink`).
- **Watchman** (`WatchmanHomeRow`): "Night: N decisions · K unsure" (unsure amber) or "Quiet night, nothing to decide."; a failed read sets `HomeWatchmanRead(failed:)` and shows "Couldn't read last night." with Retry, never quiet or off (C11).
- **Numbers** (`NumbersZoneView`): Today or Week (Monday 00:00 local to now; `HomeNumbersQueries.read` takes the range, AI spend runs `usage llm --since week`, `LLMUsagePeriod.week` kept off the Usage tab's picker by `tabPeriods`). The plan cell is gone; meetings recorded shows only above 0; a zero shows 0; a failed field "—".
- **Mac badge** (D7, D18): New only, from the tower; [inbox-core.md](inbox-core.md) "Badge".
- Tests: `HomeViewTests`, `HomeSwitchStoreTests`, `HomeDayBuilderTests`, `HomeWaitingInboxTests`, `HomeCenterSurvivesNavigationTests`; design shots `home-*` (`DesignShotFixtures+Home.swift`) mirror the mockup PNGs.

### The Not set up card (quiet start, 2026-12-30)

Spec `docs/superpowers/specs/2026-12-30-module-surfaces-design.md`; the modules themselves are in [quiet-start.md](quiet-start.md). `HomeModulesCard` takes the whole width between rows 2 and 3 of `HomeGridLayout` (slot `.modules`), in one column too: after Workbench, before Learn. It is there only while `AppState.homeModuleRows` is not nil.

- **Which rows** (`HomeModuleRows.make`, pure): `ModuleStateStore.notSetUp` in the table's order, without the modules a Getting ready card or Connect row is about, without those whose next step is a source Getting ready asks for or the background AI card's Allow, and without Watchman while its own block is on the page. Nothing is asked for twice.
- **Connect your sources** comes first while no source is connected, Getting ready asks for none, a module left on the list reads one and the policy allows one. Slack Live alone does not count as connected. It has no Remove.
- **Two places** (`HomeModuleRows.places`), then "N more", which unfolds in place; **Show less** or leaving Home folds it (view state, never saved). Without a workbench Watchman takes no place and is only counted.
- **Watchman's block** (`HomeModuleRows.showsWatchman`) is drawn when Watchman was used, or has something to show; otherwise its row stands in this card. Without the block Numbers fills the place.
- **The links line** keeps the feature and source rules, without a removed module: a tab that only explains itself gets no link.
- The folded card takes at most 15% of Home's visible height at the default window size (`testHomeSuggestionsTakeAtMost15Percent`), so a row's failure takes its note's place on one line and is whole in the tooltip.

### Today cards (retired 2026-10-19, #717)

The Today cards (Since you were away, Briefing, Agents waiting, the
instruction suggestion; before them Next meeting, Waiting on you and My
targets) and `HomeTodayBuilder` / `TodayCardKind` / `HomeSnapshot.cards` are
gone. The right column is now the Workbench, links and numbers zones, below.
`HomeSnapshot.showsReadError` / `nothingNeedsYou` went with them: each zone
names its own failed read ("Couldn't read <zone> — see the log.") and the
feed's "Nothing is waiting for you." is the one all-clear.
`TargetQueries.homeSummary` (`TargetQueries.swift:237`) is no longer read by
Home but stays and stays guarded (PROJ-01 case in
`WorkbenchTargetExclusionTests`).

### Feed (2026-10-19, #717; retired by Home H2, 2026-11-30, #2427)

Board #717, spec `docs/superpowers/specs/2026-10-19-home-zones-design.md`
§§3–5. Home's 72-hour feed — the left column of the two-column Home, its
NOW line, **N more** paging and the Done/Hide hover buttons — is gone since
Home H2 (above); `LiveHomeFeedPerformer` and `Services/HomeFeedActions.swift`
were deleted with it, so Home no longer runs `watchtower inbox
resolve|dismiss`: Waiting for you's buttons press `inbox.act`. What stays:
`HomeFeedQueries.read` (`WatchtowerCore/Database/Queries/HomeFeedQueries.swift`,
in `HomeCenter`'s read) still reads the Daily brief's calendar and targets,
and its `openMessageRows` / `messageRows` serve the Inbox its message rows
(open actionable messages, not snoozed, a `jira_*` row only while its issue
is live in `jira_issues`); `HomeFeedBuilder` still builds the day's due
items and meetings, and its `dayString` keys the action strip's day plan. A failed read is still never the all-clear (PROJ-01).

### Workbench, links, numbers (2026-10-19, #717)

Spec `docs/superpowers/specs/2026-10-19-home-zones-design.md` §§6–8, PR 2. The
right column of `HomeContent` (`Sources/Views/Home/HomeView.swift`) is
`HomeSideColumn`: Workbench, links, numbers, in that order, each left
out when empty; numbers show once their first read lands. Two columns from
900 pt content width (`HomeContent.twoColumnWidth`), else one column in the order
feed, Workbench, links, numbers. The two columns fill the whole window, split
about 60/40 (`HomeColumnsLayout`, the mockup's 1.55 : 1; owner, ask #432; replaced by H2's rows, #2427, see above) — no
page width cap. The one layout picks two columns or the stack by the width
it is offered, so the feed and the side column are built once (no
`ViewThatFits` over both arrangements). No migration, no AI, no daemon
phase. A zone
whose read failed shows `HomeZoneErrorLine` ("Couldn't read <zone> — see the
log.") and never reads as empty.

- **Design kit** (style guide #719) — every zone, the feed included, is a
  `HomeZone` (`HomeView.swift`): a `HomeZoneTitle` — small uppercase title as
  in the mockup, then a dimmer detail such as the feed's count of rows
  waiting, folded ones included (owner, ask #432) — and a quiet trailing link over a
  `.card()`; rows are `.kitRow` plates with no dividers between them (space
  separates the blocks, the next day and the suggestion), chips are the kit's
  `Chip` coloured from `Tone.feedKind` / `Tone.feedEvent`, and the NOW line,
  the meeting in progress, warnings, the all-clear and errors take `Tone.now`
  / `.warning` / `.success` / `.error`. The suggestion's Add is
  `.kitPrimary`, the page's one prominent action (ask #432). A feed row's hover
  buttons are hidden from accessibility while invisible; the row carries
  Open, and Done / Hide when it has them, as accessibility actions. Design
  shots: `home-wide`, `home-narrow` and `home-getting-ready` in `DesignShotCatalog`
  (`HomeShotFixtures`).
- **Workbench** — `HomeQueries.workbench`
  (`Sources/WatchtowerCore/Database/Queries/HomeQueries.swift:16`) reads the
  open asks (`OwnerAskQueries.openAsksAllWorkbenches`; an unreadable row
  marks the zone failed, the rest show) and the newest open instruction
  suggestion first seen within 7 days, each on its own. The live sessions come
  from `HomeEnvironment.workbenchSessions` (`SessionAgentStateCenter`
  statuses, `HomeCenter.swift:22`). `HomeWorkbenchBuilder.blocks`
  (`Services/HomeWorkbenchBuilder.swift:24`) is pure: only needs-approval,
  failed, ready-to-check, background and working sessions that belong to a
  workbench, sorted by that order; asks oldest first; blocks by name; a
  workbench with only an ask still shows. Session rows link to the terminal,
  asks to `WorkbenchRoute.forAsk`; the suggestion is the last row (Add /
  Dismiss through `decideInstructionSuggestion`; no More…, ask #432). View:
  `WorkbenchZoneView.swift`; header **Open →** is the Workbench tab. Shown
  when blocks, a suggestion or a failure exist (`HomeSnapshot.showsWorkbench`,
  `Home.swift:204`).
- **Links** — `HomeLinksQueries.read` (`HomeLinksQueries.swift:28`: today's
  and the latest briefing, `CatchUpQueries.newestUnacknowledgedReady`, today's
  day-plan done/total; each guarded, a throw sets `failed`, a missing table is
  no content) and `HomeLinksBuilder.links` (`HomeLinksBuilder.swift:29`):
  Briefing ("ready HH:mm" from `createdAt` in the feed's zone, else the latest
  briefing's weekday), Catch-Up ("new recap", highlighted), Day plan
  ("N of M done"), Digests. Each row only while its tab is visible
  (`AppState.homeLinksAllowed`, `AppState+Home.swift:32`). View:
  `LinksZoneView.swift`. Since C1 (2026-10-22) Briefing and Day plan are
  allowed while their feature is on (`.inbox` has no gate), and open today's
  day card (`InboxRoute.forFeature`); Getting ready's lines for the briefing,
  day plan, tracks and ideas open the Inbox on the matching filter (since
  inbox builder B: today's Morning brief, Track my threads or Idea finder in
  the root, `InboxRoute.forFeature`).
- **Numbers** — `HomeNumbersQueries.read` (`HomeNumbersQueries.swift:31`), a
  read of its own in `HomeCenter` (own observation task and token, so a slow
  count never blocks the feed), one independent group per source; a throw marks
  that group's fields in `HomeNumbers.failed` ("—"), a nil value (source absent
  or off) is left out. Messages: not-owner, not-deleted, today, in a DM/group
  DM or naming the owner, versus the owner's own; ids from
  `OwnerQueries.ownSlackUserIDs` (every non-removed Slack account; OWNER-01
  note). Meetings: `CalendarQueries.fetchEvents` through
  `HomeFeedQueries.isShownEvent`, only with a calendar connected, hours
  rounded to 0.5. AI spend: `watchtower usage llm --since today`'s
  `page_total` (Watchtower, own automations and chats), polled by
  `HomeCenter` (`aiSpend`, every 5 minutes). Plan: only when
  `plan_usage_status.state == "ok"`. Workbench targets new/done: today's
  `target_status_history` rows of `project_id IS NOT NULL` targets (this is
  the PROJ-01 mirror — workbench targets only, never reaching the feed).
  Recorded: `meeting_transcripts` created today. View: `NumbersZoneView.swift`
  (muted; only the AI spend cell is clickable — it opens Usage → Watchtower).

### Resolutions made while planning

1. **Feature card text.** `EmptyStateCopy` is keyed by tab and several tabs
   share a feature, so `featureCard` is keyed by feature: it reuses the tab's
   `landsHere` where one tab owns the feature and has its own sentence for
   Slack sync, stream digests, knowledge index and Jira.
2. **Development-only installs** show no zone (rule 5), keeping spec §3.1;
   an install whose goals switched features on but connected nothing shows
   the Connect rows (rule 5, final review ruling 2026-10-15).
3. **Existing installs** (decision 2) whose cards are all ready at the first
   look never see "Everything's ready"; it shows only when the zone completed
   during this launch.
4. **3-day fold anchor** is `firstShownAt`: onboarding completion has no
   stored time.
5. **`needsSource` rows** — one row per missing source, listing the tabs it
   unlocks.
6. **Briefing summary** (superseded 2026-10-19 by the zones, #717: the Briefing link shows only "ready HH:mm" or a weekday) (decision 3) — a briefing has no prose field; the
   first item of the first non-empty section in the detail view's order
   (attention, your day, what happened, team pulse, coaching), two lines.
7. **Since you were away** (superseded 2026-10-19 by the zones, #717: the Catch-Up link's "new recap") uses the unacknowledged recap's own window; no
   `CatchUpQueries.autoWindowStart`.
8. **Next meeting** (superseded 2026-10-19 by the Feed, #717: see "Feed" above) — 24 h horizon; "Prep ready" from a non-empty
   `meeting_prep_cache` row (`CalendarQueries.hasPrep`), no prep text decoded.
9. **Waiting on you** (superseded 2026-10-19 by the Feed, #717: see "Feed" above) items are what the badge counts (pending/failed
   proposals, due reminders), not the strip's 24 h tail of applied rows.
10. **Agents waiting** (superseded 2026-10-19 by the Workbench zone, #717) — count + the 3 oldest asks, routed by
    `WorkbenchRoute.forAsk` (`Workbench.swift:45`), the rule
    `WorkbenchNotificationPolicy` now shares.
11. **Calendar deep link** — `navigateToCalendarEvent` +
    `pendingCalendarEventID` (`AppState.swift:511`, `:371`), consumed by
    `CalendarEventsView.openPendingEvent` (`:205`) through
    `openLinkedEvent`.
12. **Today cards follow tab visibility** (superseded 2026-10-19 by the zones, #717: the links follow it through `homeLinksAllowed`) — a card whose tab is hidden is
    not shown, so no link leads to a hidden tab.

### Tests

Core: `GettingReadyTests`, `FeatureCardCopyTests`, `HomeQueriesTests`
(`HomeTodayTests` and the Today-card cases went with the cards, #717),
`WorkbenchTargetExclusionTests.testProj01_HomeSummaryNeverReturnsAProjectTarget`.
Feed (2026-10-19, #717), Core: `HomeFeedQueriesTests` (72 h window, triggers and
snooze, 200 cap, read rows kept, who/where, events filter, prep scope,
reminder split, `testOneFailingSourceMarksOnlyItself`, missing table,
`testProj01_FeedNeverReturnsAProjectTarget`), `HomeFeedBuilderTests` (kind
order, cap and N more, hidden refs, NOW, next meeting, next day within 3 days,
midnight roll-over, `testFailedSourceIsNeverAllClear`). Desktop:
`HomeFeedActionTests` (Done hides at once, CLI failure restores, quiet when
gone, snooze to 09:00, no CLI), `HomeCenterTests` (`testFeedIsInTheSnapshot`,
`testFeedSourcesFollowAttentionDetectionAndCalendar`).
Zones (2026-10-19, #717), Core: `HomeWorkbenchBuilderTests` (finished and
stopped left out, no-workbench session left out, blocks by name and sessions by
kind, ask-only workbench, links), `HomeLinksBuilderTests` (ready time, weekday
fallback, new recap only when unacknowledged, day-plan counts, hidden tab),
`HomeLinksQueriesTests` (today vs latest, plan counts, missing table, newest
ready recap), `HomeNumbersQueriesTests` (DMs and mentions, every owner account,
no Slack, meeting hours filter, plan only when ok, workbench created/done),
`HomeQueriesTests`. Desktop: `HomeViewTests`, `HomeCenterTests`
(`testFirstPoolFailurePublishesAllFailed`, `testPoolFailureAfterGoodReadIsSaid`,
`testFailedLinksReadIsSaid`, `testOnlyUnreadableAsksMarksWorkbenchFailed`,
`testDisallowedSourceFailureIsNotNamed`, `testMessagesWriteRereadsNumbersNotTheFeed`,
`testTickRereadsNumbers`),
`HomeCenterSurvivesNavigationTests`, `HomeLandingTests` (landing, launch
default, fallback, re-run keeps the tab), `HomeLinkTests`, `HomeViewTests`.

## Contracts and tests

- **Inventory changes** (Feed, #717): `docs/inventory/workbench.md` PROJ-01
  note and guard list (the feed's targets read), `docs/inventory/inbox-pulse.md`
  header (Home's Done/Hide is a writer through the CLI). No contract text
  changed. Before that, no inventory changes (P1, P4 and P2): P2 added a
  PROJ-01 guard case for `homeSummary` and changed no contract. P1/P4 touched no guard test:
  `TestShouldRunBriefing_*`, `*Backoff_*` and `TestOwner02_*` are as they were.
  `TestDaemon_RunSyncInvokesAllTrackedPhases` (`internal/daemon/daemon_test.go:1088`)
  got fixture data only — active users and a digest situation in people's window
  (R6) — its assertions are unchanged.
- Go: `internal/daemon/daemon_first_run_test.go` (no-data people runs, the
  briefing/day-plan bypass and its limits), `internal/guide/pipeline_outcome_test.go`
  (`RunOutcome`, `HasData` ≡ not `OutcomeNoData`), `internal/db/first_run_test.go`.
- Swift: `WatchtowerDesktop/Tests/Core/FeatureReadinessTests.swift`, `ReadinessQueriesTests`,
  `EmptyStateCopyTests` (Core); `ReadinessCenterTests`, `FeatureEmptyStateViewTests`,
  `EmptyStateTabWiringTests`, `EmptyStateCopyCoverageTests` (Desktop).

## History backfill

The first cycle stays shallow on purpose; a background phase then loads a month of Slack, Gmail and IMAP history behind it, with a status-bar/tray progress line. See [history-backfill.md](history-backfill.md).

## Pending

- **P3 Try this → Recent work** (spec §4, #785): the `off` features Home's
  Getting ready leaves out are P3's.
