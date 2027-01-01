# Onboarding v2 — Goals → Connect (2026-10-03; About you removed 2026-10-14)

Board: #276 and its subtargets (#279–#299). The eight-step onboarding
(Slack OAuth → Settings → Claude check → role questionnaire + AI interview →
team form → LLM profile → feature splash) is gone: two steps, no LLM,
no source required. The third step, About you (role, manager, reports,
peers), was removed on 2026-10-14 (owner decision, #758). A last step,
Background AI (`aiConsent`), was added on 2026-11-18 (#1886) and is skipped
once the answer is decided.
UI text is English only.

## Steps and code

Goals → Connect → Background AI → finish → Home. Connect is skipped for
Development only and for zero goals, Background AI once it is decided.
`OnboardingRoute` reads the goals of the last successful Continue
(`onboarding_v2_goals`), not the checkboxes, so the step dots do not move
while the owner picks.

- **Continue on Goals** writes in this order: the AI agent (when the pick
  differs), the workspace (only without a Slack account), the history depth
  (when unset), the language (when changed), the features. It stops at the
  first failure.
- **Finish** writes `onboarding_done` first. When that fails nothing else
  happens and the button tries again. Then the daemon is
  started, or restarted once when it already runs, in the background; then
  come the rest of the database wiring and, on the first run only, Home.

| What | Where (`WatchtowerDesktop/Sources/`) |
|---|---|
| Saved step, legacy migration, route | `WatchtowerCore/Services/OnboardingStateMachineV2.swift` |
| Container and step indicator | `App/OnboardingV2View.swift` |
| Goals | `Views/Onboarding/OnboardingGoalsStepView.swift`, `FeatureCustomizeView.swift`; `WatchtowerCore/Services/OnboardingGoalsModel.swift`, `OnboardingFeaturePlan.swift` |
| Language | `Views/Components/AssistantLanguagePicker.swift`; `WatchtowerCore/Services/AssistantLanguage.swift` |
| Connect | `Views/Onboarding/OnboardingConnectStepView.swift`; `WatchtowerCore/Services/OnboardingConnectPlan.swift`, `PeopleRosterLoad.swift` |
| Profile write | `WatchtowerCore/Services/OnboardingProfileWriter.swift` |
| Finish | `App/OnboardingCompletion.swift`; `WatchtowerCore/Services/OnboardingFinishPlan.swift`; `AppState.leaveOnboardingStep`, `reconcileOnboarding`, `landOnHome` |

## Contracts

**Goal → feature mapping** (`OnboardingFeaturePlan`, WatchtowerCore). The
goals are `workCommunication`, `tasksAndJira`, `meetings`, `development`.
- Work communication → `slack-digests`, `tracks`, `people-cards`,
  `briefing`, `day-plan`, `ideas`, `reaction-commands`, `memory`. Memory
  rides this goal (owner decision 2026-10-04, #375 — it is a headline
  feature, not one to leave off by default): its core pipeline extracts
  episodes from Slack messages, so it has material exactly when this goal
  does; its other sources (Gmail, calendar, Jira, chats, Targets/Tracks)
  are sub-switches onboarding does not touch. The config default
  (`memory.enabled: false`) is unchanged, so an install that never ran
  onboarding keeps it off. An install onboarded before this change has
  Work communication's features on and Memory off, a set no goal
  combination reproduces: its Run setup again reads "Features customized"
  and Continue keeps Memory off — there is no telling it from Memory
  switched off in Settings — and Reset to goals turns it on.
- Tasks & Jira → `stream-digests`, `next-step`.
- Meetings → `briefing` (meeting prep rides the daily briefing).
  It is also the only goal that downloads the transcription model ahead of
  use, after the first sync (#744, `TranscriptionModelAutoDownload`); every
  other route downloads it at the first recording.
- Development → nothing (Workbench, the chat, Targets and Knowledge search
  need no switch).
- Always on: `knowledge-search`, `secretary-inbox` (Attention detection,
  owner decision 2026-10-03, #283 — mechanical, and Inbox/Catch-Up lean on
  it). Onboarding never disables an always-on feature: the Customize
  screen lists them in its "Always on" row, and one the owner turned off
  in Settings shows under "Off (as in Settings)" on a re-run and stays
  off, Reset to goals included; on its own it does not make the re-run
  "Features customized". Settings → Features keeps them as normal toggles, and the
  related-features offer after a connect never proposes them. Left alone:
  `knowledge-connectors` (Confluence in search) and the core entries.
  Automations are no feature at all since 2026-10-18 (board #671): always
  on, nothing runs until the owner confirms a recipe.
  `OnboardingFeaturePlanTests` parses `internal/features/registry.go` and
  fails on a toggleable feature that is in none of these sets.
- Default goals: all four (owner decision 2026-10-14, #756 — Meetings was
  off before). Zero goals = Development only.
- Calendar and Gmail sync default on (`calendar.enabled`/`gmail.enabled`
  are `true` in Go's defaults and Swift's `ConfigService` fallbacks, owner
  decision 2026-10-14, #757): a Google account connected with the calendar
  or mail ticked syncs it without a config edit; the per-account
  `google_accounts` flags still decide which accounts sync what. The `true`
  default applies only where the key is absent (a new install, or a config
  Settings never saved); an install whose Desktop already saved
  `enabled: false` keeps it until a Google connect turns the granted
  service's switch on (`recordGoogleConnection`, #740).
- `OnboardingFeatureSelection` follows the goals until a switch is flipped
  on the Customize screen (`FeatureCustomizeView`), then stays frozen until
  "Reset to goals". It is applied by `FeatureManagerService.applySelection`
  (only real changes are written; no daemon restart).
- The Customize screen tags a feature "Experimental" when it is off at the
  screen's first load (on a fresh install: ships off by default), except
  Memory — `OnboardingFeaturePlan.establishedDefaultOffFeatureIDs` (#378).

**Connect step cards** (`OnboardingConnectPlan`, WatchtowerCore). Slack for
Work communication, one Google card for Work communication or Meetings,
Jira and then Linear for Tasks & Jira (the Linear sheet, `AddLinearAccountView`,
is Settings' own: browser sign-in or an API key on stdin, see
`docs/features/linear.md` § Desktop). The Jira sheet (`AddJiraAccountView`, shared with
Settings) turns into a board step after a successful connect (#572):
`JiraBoardChoiceView` fetches the boards of the site the connect added
(every enabled site when it added none, `JiraBoardPicker.sites`) with `jira
--account N boards`, lists them with the current selection ticked (grouped
by site when there are several; "Couldn't load boards" with Try Again when a
fetch failed), and Done writes only the changes (`JiraBoardPicker.invocations`
→ `jira boards select|deselect`). The connect's daemon restart is held while
the step is up (`JiraAccountsViewModel.addAccountHoldingRestart`) and applied
once when the sheet closes — Done, Skip or otherwise — by `finishBoardStep`:
one restart under `.restart`, none under onboarding's `.deferred` (the daemon
starts at the finish). A sheet that closes while `jira add` is still in the
browser marks the step closed, and the connect then applies its policy itself
when it succeeds (reset at each connect). No foreground sync: the daemon path syncs and starts
the backfill. Skip leaves
Jira with no board, which readiness reports as `needsSource(.jiraBoards)`
(first-run.md). No Jira boards are preselected. **Confluence at connect (#573):** the
form's **Also connect Confluence** checkbox is checked by default
(`JiraAccountsViewModel.alsoConnectConfluenceByDefault`); while checked,
`jira add` gets `--with-confluence` (`addArgs`), so one consent covers both.
Asking for Confluence never costs the Jira connect: when Atlassian answers
`invalid_scope` (`jira.ErrScopeRefused` — an app without the Confluence API),
`jira add` retries once with the Jira scopes alone (`jiraAddLogin`; the
browser opens a second time). The stdout token `[jira-only-retry]` marks the
retry, and `runAuthFlow` reads stdout live (`ProcessPipes.run(onStdout:)`) to
turn it into the sheet's status line (`connectStatus`, "Atlassian refused
Confluence access — connecting Jira only; a second sign-in tab opens.").
`jira add` then prints "Jira connected; Confluence isn't
enabled for this Atlassian app." — as it also does when the grant comes back
without the Confluence scopes. When a connect that asked for Confluence
succeeds, the board step runs `ConfluenceConnectSelection` once in the
background. It does nothing while **Confluence in search**
(`knowledge-connectors`) is off, the same gate as Settings' Confluence
section (`ConfluenceSpacesSection.isFeatureOff`). Otherwise, for each site
the connect added (`ConfluenceConnectStep.addedSites`; there is no
every-site fallback when the before-read failed), it reads the stored grant
(`confluence access --json`). With read access it runs `confluence
--account N select --recent` (at most 5 spaces). The step then shows one
caption line (`ConfluenceConnectStep.line`): the count and the names of the
spaces picked, "no space …", the feature-off line, the "isn't enabled" line,
or the failure in plain words (never a CLI command). It is a line, not a
step, and Done/Skip do not wait for it. The daemon picks the new
`ext_sources` rows up on its next cycle. If Atlassian shows its own error
page and never redirects back, the connect can only end by **Cancel** or the
5-minute login timeout; `jira add` exits with code 75 on that timeout
(`jiraLoginTimedOutExitCode`). An attempt that asked for Confluence and ended
either way (`ConfluenceConnectStep.suggestsUntick`) unticks the box and shows
"Atlassian showed an error page? Also connect Confluence is now off — press
Connect to sign in to Jira only." until the next Connect. The Google card carries no scopes: connecting a
Google account means mail and calendar both, whatever the goals (owner
decision 2026-10-14, #740), so its sheet opens with every service its client
may ask for checked, like Settings' Add Google sheet, and either can be
unchecked there. Since #1887 D11 the public build's shared Google app asks
for Calendar only: Gmail starts off and disabled with a note (Gmail then
connects in Connections → Google); a flavored build keeps both checked.
A calendar granted this way fills the Meetings tab, which is always shown
(no feature or source rule, #274), and turns `calendar.enabled` on
(`recordGoogleConnection`), with or without the Meetings goal; the goal
still decides only the `briefing` feature.

**Sidebar visibility.** A tab shows when its feature rule AND its source
rule hold (`SidebarDestination.isVisible`, `ConnectedSources`): Meetings
has neither (always shown, #274); Statistics needs Slack or mail; Catch-Up needs any source
(Slack, mail, Jira, Linear or a calendar). Inbox has neither rule since C1 (it
also holds the briefings, plans, tracks and ideas, whose tabs had none); Catch-Up needs
`secretary-inbox`, `slack-digests` or `stream-digests` on (owner decision
2026-10-03, #284). A selection that lands on a hidden tab falls back to
Home, which has no gate (first-run P2, `docs/features/first-run.md`). The quiet "+ Connect Slack, Mail, Jira…"
row at the bottom of the menu names the kinds still missing (Mail = any
Google, IMAP or CalDAV/ICS source), opens the Connections tab, and hides
for good with its × (`sidebar_connect_row_dismissed`).

**C1, the one Inbox (2026-10-22, board #861):** the Briefings, Day Plan,
Tracks and Ideas destinations are gone; the root items are Home, Targets,
Workbench, Automations and Calendar (now named Meetings), and FOCUS is Catch-Up and Inbox (since the Inbox redesign, #2427, the Inbox sits at the root under Home and FOCUS is Catch-Up alone). Their
output is the Inbox's Day, Tracks and Ideas filters (since Inbox builder B the
Morning brief, Track my threads and Idea finder root entries, see
[inbox-folders.md](inbox-folders.md)), and the Inbox has no
feature or source gate, so it always shows. A persisted `sidebar.hiddenItems` entry naming a
removed destination is ignored. The goal → feature mapping
(`OnboardingFeaturePlan`) is unchanged (plan ruling R11): a goal still turns
`briefing`, `day-plan`, `tracks` and `ideas` on, and only where their output
lands changed; onboarding's landing is still Home.

**Profile writes are OWNER-01's** (`OnboardingProfileWriter`,
docs/inventory/owner-identity.md). Finishing onboarding writes
`onboarding_done = 1` alone (`OnboardingProfileWriter.later`) inside one
`pool.write`, never touching `custom_prompt_context` or any other column. A
known owner writes through `upsertOwnerProfile`; with no owner the write
parks under the no-owner key the first owner adopts. The writer keeps
`done(_:about:)` (role, manager, reports, peers plus the flag) and the
`OnboardingAboutYou` answers struct although no screen calls them since
About you went: the six onboarding OWNER-01 guards write through them.

**One daemon start.** The Connect sheets run in `DaemonRestartPolicy.deferred`.
Before finish the daemon runs with `--no-sync` (mobile Inbox spec §3): a
launch that opens the database starts it so, and on a fresh install
(no workspace for the launch) the open for Connect (`openDatabaseForOnboarding`,
not the one inside the finish) starts it; it serves the tower socket and runs no
sync cycle, scheduled automation or plan-usage poll. Onboarding never writes or
clears the owner's pause (`sync.paused`).
Finish writes `onboarding_done` first, then brings the daemon up in the
background (`OnboardingFinishPlan.bringUpDaemon`: start if none runs, else
restart once — without `--no-sync`), so Continue never waits on a slow restart. No one-shot
`digest`/`tracks`/`people generate` runs: the daemon's first cycle does
it; launch just ensures a daemon runs. The daemon syncs calendars once
before that first cycle, so a calendar connected here shows events within
about a minute instead of after the first Slack sync (#740). A daemon that fails to come up
shows a banner over the tab setup landed on.

**Background AI step** (#1886, [background-ai-consent.md](background-ai-consent.md)).
`OnboardingV2Step.aiConsent` (raw value `aiConsent`, indicator "Background AI")
sits between `connect` and `complete`. `OnboardingRoute(goals:consentPrompt:)`
skips it when `AppState.backgroundAI.prompt` is false — answered, or decided
by the `AllowBackgroundAI` policy — so a re-run never asks again. Connect's
Continue (Goals' on a Development-only route) moves to it; Goals' Continue
leaves with `appState.onboardingRoute` (saved goals plus the consent flag).
The step (`BackgroundAIConsentStep` over `BackgroundAIConsentView`) shows
Back, **Not now** (`ai background pause`) and **Allow background AI**
(`ai background allow --yes`); a failed write shows "Couldn't save your
choice: …" and the step stays. Once saved,
`answerBackgroundAIConsentStep` re-reads the answer and runs
`leaveOnboardingStep(.aiConsent)`, the finish that used to follow Connect; a
failed finish shows **Try again**, which retries the finish only. A
`config.yaml` that cannot be read shows "Watchtower can't read config.yaml"
with Back and **Try again** (re-reads the file, `BackgroundAIConsentStepLoad`).
The daemon therefore starts only after the answer is saved; an install that
answered Not now starts it paused.

**Workspace without Slack.** Goals' Continue runs `watchtower workspace init
--json` (at most once per app session, only while no Slack account exists):
directory, migrated database and `active_workspace`, idempotent. A later
Slack login reuses that workspace; `auth login` into a second team while
account #1 is live is refused with a pointer to `slack add` (#279).
`AppState.openDatabaseForOnboarding` then wires only what the steps need
(owner, connected sources, account view models); the rest of the app's DB
wiring, including the notification-permission request, runs once at
completion.

**AI agent section** (Goals step, #1521; design and decisions in
[the spec](../superpowers/specs/2026-11-10-onboarding-agent-choice-design.md),
mockups in `docs/design/mockups/onboarding-agent/`). It replaces the old
silent CLI probe. `OnboardingAgentCheck`
asks `watchtower ai which --json` for each agent's executable (Go's own
lookup, so Swift and Go never pick different copies); a missing agent, or
one `AllowedAIProviders` forbids, costs no request, and the installed ones
are tested in parallel with `ai test --json --provider <agent> --cli-path`.
`OnboardingAgentChoice` (WatchtowerCore, pure, holds all the copy) keeps the
per-agent status, the owner's pick (later checks never move it; the default
is the configured provider, then the first ready agent) and the Continue
rule: enabled only while the picked agent is ready. The check never writes;
Continue sets `workbench.default_agent` and then `ai.provider` when the pick
differs from the configured one. A signed-out agent opens the sign-in
terminal once on its own (`OnboardingSignInCoordinator`, SwiftTerm, in the
login-shell environment, not a Workbench session): it closes on success,
when the owner leaves the step, picks the other tile or quits (leaving or a
tile switch leaves it idle with "Press Sign in again to open the sign-in
here."; every recheck shows Checking… with the buttons that would start
another run disabled); a CLI too old
for its login command is updated first, by the way it was installed, and
never in a loop. With no agent the setup panel shows the curl installers
and **Other ways to install**; a provider set elsewhere (Ollama / Local, or
a known agent whose sessions cannot start yet, `launch_pending`) shows one
line and is tested as before. When the test of such a pending agent fails, the
tiles come back with nothing preselected and a **Check again** button, so only
the owner's pick replaces it. `ai.provider` has two writers here, Settings → AI
and this step's Continue, and the later choice wins: the step remembers the
provider configured when its check started and at the owner's last tap, and when
Settings has since changed it (any change of the trimmed id), Continue (or
Watchtower becoming the active app) writes nothing, drops the stale result and
an older tap, and checks the new provider; the owner then presses Continue
again. The same comparison runs once more after Continue's own CLI steps, right
before the goals are saved. A tap made after the change wins, also while that
check runs and also when Settings moved to Ollama, unless the tapped agent is
not ready and the configured one passed (then the configured one stays and
nothing is written). A change during the check runs one more. A sign-in belongs
to the agent it was opened for: a change of the selection, whoever makes it,
resets it and stops its terminal. When Settings moves to the agent already
selected, the selection does not change, so its sign-in stays open. Ollama set
under the step never traps the owner: when its test passes, Continue goes on
with it, and when it fails, the tiles come back with a ready agent preselected
as on a first check. An id Watchtower does not know has no such way out: it
comes from a hand edit of `config.yaml` or from another version (`config set`
refuses it), Go's `config.Load` then refuses the whole file, so `ai test` and
every tile's `ai which` fail and Continue stays blocked, with nothing written,
until the file is fixed (repair from the step: #3586). One window stays open: a
Settings write that lands inside Continue's own `config set ai.provider` call is
overwritten by it (the last write of the file wins); a later one is caught by
the second comparison.

**People load.** A Slack account connected during onboarding (or one
already there on a relaunch mid-onboarding) starts `watchtower sync --users-only --progress-json
--account <id>` (`PeopleRosterLoad`, held by `AppState`): roster only, no
sync lock, survives leaving the step, SIGTERM on quit. While paging the CLI
reports no total, so the line is "Loading people… N"; while saving it is
"N of M".

**Legacy step migration.** `onboarding_v2_step` holds the step by name. On
first use the old `onboarding_current_step` integer is read once (`7` →
complete, anything else → Goals) and the legacy keys are dropped. The DB's
`onboarding_done` wins over a local step at launch; an unreadable profile
skips onboarding for that launch only. A stored `aboutYou` (someone parked
on the removed step when they upgraded) resumes at Connect, whose Continue
goes on to Background AI when it is due, else finishes; when the saved goals
are Development only, Connect is skipped and launch goes back to Goals as for
any skipped step with nothing after it. An install parked on `connect` by an
older build gets the Background AI step at the end; an install already
`complete` gets the one-time upgrade sheet instead. A launch parked on
`aiConsent` after the answer was saved goes back to Goals (the skipped-step
rule).

**Assistant language.** One setting, `digest.language`, an English language
name. A fresh install starts from the first macOS preferred language
(Traditional Chinese and Latin Serbian are kept apart). The chat,
`watchtower ask` and the REPL answer in the language the owner writes in
(`prompts.ChatDirective`, #281); background pipelines keep the strict
`prompts.Directive`. Settings → General holds the picker.
`transcription.langset` is seeded once from the Mac's languages (mapped to
Whisper codes, English always included) while the key is absent on a launch
that lands in onboarding. Goals' Continue writes `sync.initial_history_days
= 3` (the old onboarding's default) when the config had none.
That 3 days is only the first cycle's depth: new sources are then backfilled to `sync.backfill_days` (30) in the background, see [history-backfill.md](history-backfill.md).

**Run setup again.** Seeded from what is in effect: goals mapped back from
the enabled features (`OnboardingFeatureSelection.current`, closest to the
saved goals; a hand-toggled set shows as "Features customized"), the
configured language (English when absent). A failed feature-list or config read shows its error instead of starting.
Cancel returns to the main window on every step. A re-run that changed
nothing (no language, history or feature write, no account added or
removed) leaves a running daemon alone and keeps the owner's tab; one that
changed something restarts it once, Cancel included.

**Related features after a connect.** A source kind newly connected outside
onboarding (Slack or mail → Work communication, a calendar → Meetings,
Jira → Tasks & Jira) offers the features those goals turn on and that are
off now. Nothing is enabled without Turn on, which enables them through
`FeatureManagerService.enableNow([ids])` (never Settings → Features'
staged changes) and restarts the daemon once; a retry after a failed
restart only restarts. The offer is a sheet over the main window
(`FeatureSuggestionPresenter`, where the Connections tab connects since
#899), shown once no Add account sheet is up, and closes only through its
own buttons; a failed Turn on keeps its error in the sheet.

**Finish landing.** Home, for every goal set (first-run P2,
`AppState.landOnHome`). Re-runs keep the current tab. During the very first
sync (a sync running, none finished yet) Catch-Up's empty state and Home's
Getting ready both show `AppState.firstSyncLine`: "Syncing Slack for the
last N days — usually 3–5 min" (wording follows the connected sources) with
the sync heartbeat line.

## What went away

The AI interview and role questionnaire (`OnboardingChatViewModel`, its
chat), the team form, the LLM profile generation, the Settings step, the
feature splash, `OnboardingSettingsPlan`, `OnboardingSyncETA`, the
post-onboarding pipeline burst (`BackgroundTaskManager`) and its sidebar
progress, the legacy `OnboardingStateMachine`.

About you (2026-10-14, #758 — the owner: picking managers and reports is not
needed): the step (`OnboardingAboutYouStepView`, `OnboardingAboutYouModel`,
`AppState.onboardingAboutYou`), `OnboardingRoute.hasSlackAccount` (it only
existed to skip the step), the one-time About you sheet after the first
Slack account connected outside onboarding (`LateAboutYouSheet`, the
`about_you_after_slack_shown` key, `SettingsSheet`) and
`OwnerQueries.ownSlackUserIDs` (its pickers left the owner out). A Slack
account connected from Settings no longer starts a people load.

All six onboarding OWNER-01 guards run against `OnboardingProfileWriter` in
`Tests/Core/OnboardingProfileWriterOwnerTests.swift`; the three that checked
the LLM-written context now check the About-you answers the writer writes in
the same row (owner-approved variant A, 2026-10-03). They stay unchanged
after About you's removal.
