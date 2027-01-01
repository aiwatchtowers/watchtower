# Onboarding v2

First-run setup on the Mac: Goals → Connect → Background AI → Home. It runs no model except the test of the chosen agent, and no source is required. UI text is English only.

User page: [setup.md](../guide/start/setup.md). Agent section spec: [onboarding agent choice](../superpowers/specs/2026-11-10-onboarding-agent-choice-design.md), mockups in `docs/design/mockups/onboarding-agent/`.

## Route

- Steps (`OnboardingV2Step`, saved by name in `onboarding_v2_step`): `purpose` (Goals), `connect`, `aiConsent`, `complete`. The raw values are the stored format: renaming a case sends everyone parked on it back to Goals.
- Connect is skipped for Development only. Background AI is skipped once it is decided, by an answer or by the `AllowBackgroundAI` policy, so a re-run never asks again.
- `OnboardingRoute` reads the goals of the last successful Continue (`onboarding_v2_goals`), not the checkboxes, so the step dots do not move while the owner picks.
- **At launch** (`reconcileOnboarding`): the database's `onboarding_done` wins over a local step that is not complete. An unreadable profile skips onboarding for that launch only. A resumed step the route now skips moves on; when nothing is left after it, launch goes back to Goals, because going straight to `complete` would skip the finish.
- **Old stored steps**: the integer `onboarding_current_step` is read once (`7` → complete, anything else → Goals) and dropped. A stored `aboutYou` resumes at Connect.

## Goals step

**Continue** (`OnboardingGoalsModel.submit`) writes in this order and stops at the first failure: the AI agent (when the pick differs), the workspace (only without a Slack account), the history depth (when unset), the language (when changed), the features, then the goals.

- **Workspace without Slack**: `watchtower workspace init --json`, at most once per app session: directory, migrated database, `active_workspace`; idempotent. A later Slack login uses that workspace. `auth login` into a second team while account 1 is live is refused with a pointer to `slack add`.
- **History depth**: `sync.initial_history_days = 3` when the config has none. That is only the first cycle; the daemon then fills new sources back to `sync.backfill_days` ([history-backfill.md](history-backfill.md)).
- **Language**: one setting, `digest.language`, an English language name. A fresh install starts from the first macOS language (Traditional Chinese and Latin Serbian are kept apart). The chat, `watchtower ask` and the REPL answer in the language the owner writes in (`prompts.ChatDirective`); background pipelines keep the strict `prompts.Directive`.
- `transcription.langset` is seeded once from the Mac's languages (Whisper codes, English always in) on a launch that lands in onboarding while the key is absent.

### Goals to features (`OnboardingFeaturePlan`)

| Goal | Turns on |
|---|---|
| `workCommunication` | `slack-digests`, `tracks`, `people-cards`, `briefing`, `day-plan`, `ideas`, `reaction-commands`, `memory` |
| `tasksAndJira` | `stream-digests`, `next-step` |
| `meetings` | `briefing`; also downloads the transcription model after the first sync (`TranscriptionModelAutoDownload`), which otherwise waits for the first recording |
| `development` | nothing |

- **A first run starts with no goal.** Zero goals turn on only the always-on features, and the Connect step still shows.
- The live choice, goals and Customize switches, is written on every change to `onboarding_v2_goals_draft` and read back at launch, so a quit on the step loses nothing. Continue leaves the draft (the saved goals hold no switches); a re-run's `seedForRerun` removes it.
- A finished install with no `onboarding_v2_goals`, one whose profile cannot be read at this launch included, reads as all four, in memory only (`adoptFinishedInstall`, called by `reconcileOnboarding`): the saved goals also decide the meeting model's download and the order of the Learn cards. A saved empty list is a choice and stays empty.
- **Always on**: `knowledge-search` and `secretary-inbox`. Onboarding never turns them off. One the owner turned off in Settings stays off on a re-run, Reset included, and is listed under "Off (as in Settings)".
- **Left alone** (`unmanagedFeatureIDs`): `knowledge-connectors`, `claude-plan-limits`, `approval-cards`, and the core entries.
- `OnboardingFeaturePlanTests` parses `internal/features/registry.go` and fails on a toggleable feature in none of these sets, so a new feature must be classified.
- Memory rides Work communication because its core pipeline reads Slack messages. Its config default stays `memory.enabled: false`, so an install that never ran onboarding has it off. Its other sources are switches onboarding does not touch.
- `OnboardingFeatureSelection` follows the goals until the owner flips a switch on the Customize screen, then stays frozen until **Reset to goals**. `FeatureManagerService.applySelection` writes only real changes and restarts no daemon.
- The Customize screen tags a feature "Experimental" when it is off at first load, except Memory (`establishedDefaultOffFeatureIDs`).
- `calendar.enabled` and `gmail.enabled` default to `true` where the key is absent, in Go and in Swift's `ConfigService` fallbacks. The `google_accounts` flags still decide which account syncs what. A stored `false` stays until a Google connect turns on the granted service (`recordGoogleConnection`).

### AI agent section

It offers every agent that can both start a workbench session and run Watchtower's own AI (`OnboardingAgentChoice.offered`, registry order).

- **Check** (`OnboardingAgentCheck`): `watchtower ai which --json` finds each executable with Go's own lookup, so both sides pick the same copy. A missing agent, or one `AllowedAIProviders` forbids, costs no request. The installed ones are tested in parallel with `ai test --json --provider <agent> --cli-path`. The check never writes.
- **Pick** (`OnboardingAgentChoice`, pure, holds all the copy): the default is the configured provider, then the first ready agent. Later checks never move the owner's pick. Continue is on only while the picked agent is ready. It sets `workbench.default_agent`, then `ai.provider`, when the pick differs.
- **Signed out**: the sign-in terminal opens once on its own (`OnboardingSignInCoordinator`, in the login-shell environment, not a workbench session). It closes on success, when the owner leaves the step or picks another tile, and on quit. A CLI too old for its login command is updated first, by the way it was installed, never in a loop. A change of the selection resets the sign-in; Settings moving to the agent already selected does not.
- **No agent installed**: the panel shows the curl installers and **Other ways to install**.
- **A provider set elsewhere** (Ollama / Local, or an agent whose sessions cannot start yet, `launch_pending`) shows one line and is tested. When a pending agent's test fails, the tiles return with nothing preselected and **Check again**, so only the owner's pick replaces it. When Ollama's fails, they return with a ready agent preselected.

**Two writers of `ai.provider`**, Settings → AI and this Continue; the later choice wins.

- The step remembers the provider at the start of its check and at the owner's last tap. When Settings has changed it since, Continue (or the app becoming active) writes nothing, drops the stale result and an older tap, and checks the new provider; the owner presses Continue again.
- The same comparison runs after Continue's own writes, before the goals are saved.
- A tap made after the change wins, unless the tapped agent is not ready and the configured one passed.
- A Settings write that lands inside Continue's own `config set ai.provider` call is overwritten.
- A provider id Watchtower does not know blocks the step until `config.yaml` is fixed: Go's `config.Load` refuses the whole file, so every check fails. It comes only from a hand edit or another version.

## Connect step

Cards (`OnboardingConnectPlan`): Slack for Work communication; one Google card for Work communication or Meetings; Jira, then Linear, for Tasks & Jira; all four sources with no goal. A source the organization's policy forbids is not offered, and with no card left the line above says that the organization turned the sources off. The sheets are the ones Settings uses and run under `DaemonRestartPolicy.deferred`.

- **Google**: mail and calendar both, whatever the goals. The public build's shared Google app asks for Calendar only, so Gmail is off and disabled there ([google-multi-account.md](google-multi-account.md)).
- **People load** (`PeopleRosterLoad`, held by `AppState`): a Slack account connected here, or already there on a relaunch, starts `watchtower sync --users-only --progress-json --account <id>`: the roster only, no sync lock. It survives leaving the step and gets SIGTERM on quit. While paging the CLI reports no total ("Loading people… N"); while saving, "N of M".

### Jira boards

After a connect the sheet shows a board step (`JiraBoardChoiceView`): the boards of the site just added, or of every enabled site when it added none (`JiraBoardPicker.sites`), with the boards already selected checked. **Done** writes only the changes through `jira boards select|deselect`; the daemon syncs later. **Skip** changes nothing. A site with no board selected, readiness reports as `needsSource(.jiraBoards)` ([first-run.md](first-run.md)).

The daemon restart is held while this step is up (`JiraAccountsViewModel.addAccountHoldingRestart`) and applied once when the sheet closes, however it closes (`finishBoardStep`): one restart under `.restart`, none under `.deferred`. A sheet closed while `jira add` is still in the browser makes the connect apply its policy itself.

### Confluence with Jira

- **Also connect Confluence** is ticked by default and passes `--with-confluence`, so one consent covers both.
- **Asking for Confluence never costs the Jira connect.** On `invalid_scope` (`jira.ErrScopeRefused`) `jira add` retries once with the Jira scopes alone (`jiraAddLogin`), and the browser opens again. The stdout token `[jira-only-retry]`, read live through `ProcessPipes.run(onStdout:)`, becomes the sheet's status line.
- **After a connect** `ConfluenceConnectSelection` runs once in the background, only while `knowledge-connectors` is on. For each site the connect added it reads the grant (`confluence access --json`) and, with read access, runs `confluence --account N select --recent` (at most 5 spaces). When the read before the connect failed, it does not fall back to every site. The result is one caption line (`ConfluenceConnectStep.line`); Done and Skip do not wait for it.
- **Atlassian's own error page** never redirects back, so the connect ends only by **Cancel** or the 5-minute timeout (`jira add` exits 75, `jiraLoginTimedOutExitCode`). Such an attempt with Confluence unticks the box and says so (`ConfluenceConnectStep.suggestsUntick`).

## Background AI step

`BackgroundAIConsentStep` over `BackgroundAIConsentView`: **Back**, **Not now** (`ai background pause`), **Allow background AI** (`ai background allow --yes`). See [background-ai-consent.md](background-ai-consent.md).

- A failed write keeps the step and shows "Couldn't save your choice: …". Once the answer is saved, a failed finish shows **Try again**, which retries the finish only.
- A `config.yaml` that cannot be read shows its error with **Back** and **Try again**, which reads the file again.
- The daemon starts with sync only after the answer is saved; after Not now background AI starts paused.

## Finish

1. `OnboardingProfileWriter.later` writes `onboarding_done = 1` alone. When it fails nothing else happens and the button tries again.
2. The daemon comes up in the background (`OnboardingFinishPlan.bringUpDaemon`): started, or restarted once when it runs, without `--no-sync`. Continue never waits for it. A failure shows a banner.
3. The rest of the database wiring runs, the notification request included, and on the first run the app lands on Home (`landOnHome`).

- **The daemon before the finish** runs with `--no-sync`: it serves the tower socket and runs no sync cycle, scheduled automation or plan-usage poll. A launch that opens the database starts it; on a fresh install `openDatabaseForOnboarding` (before Connect) does. Onboarding never touches the owner's pause (`sync.paused`).
- No one-shot generator runs: the daemon's first cycle does the work. It syncs calendars before that cycle, so events show within about a minute.
- During the very first sync Catch-Up's empty state and Home's Getting ready show `AppState.firstSyncLine`.
- **Who owns the profile row**: OWNER-01 ([owner-identity.md](../inventory/owner-identity.md)). A known owner writes through `upsertOwnerProfile`; without one the write parks under the no-owner key, which the first owner adopts. `OnboardingProfileWriter.done(_:about:)` and `OnboardingAboutYou` have no caller in the app; the OWNER-01 guards in `OnboardingProfileWriterOwnerTests.swift` write through them, so keep both.

## Run setup again

- Seeded from what is in effect: goals mapped back from the enabled features (`OnboardingFeatureSelection.current`, closest to the saved goals) and the configured language. A set no goal combination gives reads "Features customized". Work communication with Memory off is such a set: Continue keeps Memory off, Reset to goals turns it on.
- A feature list or config that cannot be read shows its error instead of starting. Cancel returns to the main window on every step.
- A re-run that changed nothing (language, history, features, accounts) leaves a running daemon alone. One that changed something restarts it once, Cancel included. The owner's tab is kept.

## After onboarding

- **Related features**: a source kind first connected outside onboarding (Slack or mail → Work communication, a calendar → Meetings, Jira or Linear → Tasks & Jira) offers that goal's features that are off. Nothing turns on without **Turn on**, which uses `FeatureManagerService.enableNow` (never Settings' staged changes) and restarts the daemon once; a retry after a failed restart only restarts. Always-on features are not offered. The sheet (`FeatureSuggestionPresenter`) waits until no Add account sheet is up and the welcome tour is closed, and closes only by its own buttons.
- **Sidebar**: a module's tab follows its state first ([quiet-start.md](quiet-start.md)): never used, it is shown also while its feature is off or its source is missing, and explains itself; removed, it is hidden. Any other tab, and a module in use, shows when its feature rule and its source rule both hold (`SidebarDestination.isVisible`, `ConnectedSources`). Statistics needs Slack, mail or Slack Live; Catch-Up needs any source and one of `secretary-inbox`, `slack-digests`, `stream-digests`; Home, Inbox and Meetings have no rule. A selection on a hidden tab falls back to Home.
- The quiet "+ Connect Slack, Mail, Jira…" row names the kinds still missing, opens Connections, and hides for good with its × (`sidebar_connect_row_dismissed`).

## Where the code is

Under `WatchtowerDesktop/Sources/`:

| What | Where |
|---|---|
| Saved step, old steps, route | `WatchtowerCore/Services/OnboardingStateMachineV2.swift` |
| Container and step dots | `App/OnboardingV2View.swift` |
| Goals, features, agent | `Views/Onboarding/OnboardingGoalsStepView.swift`, `Views/Onboarding/FeatureCustomizeView.swift`, `Views/Onboarding/OnboardingAgentSection.swift`; `WatchtowerCore/Services/OnboardingGoalsModel.swift`, `OnboardingFeaturePlan.swift`, `OnboardingAgentChoice.swift`, `OnboardingAgentCheck.swift` |
| Language | `Views/Components/AssistantLanguagePicker.swift`; `WatchtowerCore/Services/AssistantLanguage.swift` |
| Connect | `Views/Onboarding/OnboardingConnectStepView.swift`; `WatchtowerCore/Services/OnboardingConnectPlan.swift`, `ConfluenceConnectStep.swift`, `PeopleRosterLoad.swift` |
| Finish | `App/OnboardingCompletion.swift`; `WatchtowerCore/Services/OnboardingFinishPlan.swift`, `OnboardingProfileWriter.swift`; `AppState.leaveOnboardingStep` |

Tests: `WatchtowerDesktop/Tests/Core/Onboarding*Tests.swift`, `OnboardingConnectStepTests`, `OnboardingGoalsStepTests`, `OnboardingCompletionTests`.
