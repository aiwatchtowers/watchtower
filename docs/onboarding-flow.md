# Onboarding Flow — Watchtower Desktop

Onboarding v2 (2026-10): two steps, no LLM, nothing required.
**Goals → Connect → Background AI**, then straight into the app (the old
third step, About you, was removed on 2026-10-14, #758; Background AI, added
on 2026-11-18, #1886, shows only while the answer is due). There is no
"all done" screen. Contracts and the reasoning behind them are in
[`docs/features/onboarding-v2.md`](features/onboarding-v2.md).

## Where it lives

| Piece | File |
|---|---|
| Step state machine (persisted) | `WatchtowerDesktop/Sources/WatchtowerCore/Services/OnboardingStateMachineV2.swift` |
| Container view, step indicator | `WatchtowerDesktop/Sources/App/OnboardingV2View.swift` |
| Goals step | `Views/Onboarding/OnboardingGoalsStepView.swift` + `WatchtowerCore/Services/OnboardingGoalsModel.swift` |
| Customize features | `Views/Onboarding/FeatureCustomizeView.swift` + `WatchtowerCore/Services/OnboardingFeaturePlan.swift` |
| Assistant language picker | `Views/Components/AssistantLanguagePicker.swift` + `WatchtowerCore/Services/AssistantLanguage.swift` |
| Connect step | `Views/Onboarding/OnboardingConnectStepView.swift` + `WatchtowerCore/Services/OnboardingConnectPlan.swift` |
| People load (users-only sync) | `WatchtowerCore/Services/PeopleRosterLoad.swift` |
| Profile writes (OWNER-01) | `WatchtowerCore/Services/OnboardingProfileWriter.swift` |
| Finish: daemon, landing (Home), first sync | `App/OnboardingCompletion.swift`, `WatchtowerCore/Services/OnboardingFinishPlan.swift`, `AppState.leaveOnboardingStep`, `AppState.landOnHome` |

Everything stateful lives in `AppState` (`onboarding`, `onboardingGoals`,
`peopleRoster`), so a step re-rendering, Back, or the
Customize screen never loses what was picked.

## Steps and the route

```
                 ┌────────────── launch ──────────────┐
                 │ DB says onboarding_done = 1?       │── yes ──▶ main window
                 └──────────────┬─────────────────────┘
                                │ no (or no DB yet)
                                ▼
 ┌──────────────────────────────────────────────────────────────────┐
 │ 1. GOALS (purpose)                                               │
 │  goals: Work communication · Tasks & Jira · Meetings ·           │
 │         Development in Workbench   (first run: none)             │
 │  "Customize features →" · assistant language row · AI agent      │
 │  section (Claude Code | Codex CLI tiles, owner's pick)           │
 │  per agent: `ai which` finds the executable (none/forbidden →    │
 │  no request); installed ones tested in parallel, `ai test        │
 │  --cli-path` (OnboardingAgentCheck → OnboardingAgentChoice).     │
 │  Signed out → sign-in terminal opens once by itself, closes on   │
 │  success / leaving the step / quit; a too-old CLI updates first. │
 │  Ollama set in Settings → one line, tested as before.            │
 │  Continue blocked until the picked agent is ready; the check     │
 │  never writes — Continue writes workbench.default_agent then     │
 │  ai.provider when the pick differs from the configured one       │
 │  Continue: workspace init (no Slack yet) → history depth (unset) │
 │            → digest.language (if changed) → features             │
 └───────────────┬──────────────────────────────────────────────────┘
                 │ route.step(after: .purpose)
                 ▼
 ┌──────────────────────────────────────────────────────────────────┐
 │ 2. CONNECT        skipped when the goals are Development only   │
 │  one card per source the goals need (Slack, Google, Jira,       │
 │  Linear); with no goal, every source                            │
 │  Google always asks for mail AND calendar, whatever the goals   │
 │  Add sheets in `.deferred` mode — no daemon restart             │
 │  a new Slack account → `sync --users-only` in the background    │
 │  Back · Continue always allowed                                 │
 └───────────────┬──────────────────────────────────────────────────┘
                 ▼
 ┌──────────────────────────────────────────────────────────────────┐
 │ 3. BACKGROUND AI (aiConsent)   skipped when the answer is       │
 │    decided (answered, or by the AllowBackgroundAI policy)       │
 │  the consent screen for the agent picked on Goals: what runs,   │
 │  on whose plan, how often                                       │
 │  Back · Not now (`ai background pause`) ·                       │
 │  Allow background AI (`ai background allow --yes`)              │
 │  a failed write → error line, the step stays                    │
 └───────────────┬──────────────────────────────────────────────────┘
                 ▼
            FINISH (the last step the route runs)
   onboarding_done written → daemon started (or restarted once) in
   the background → `.complete` → Home
```

`OnboardingRoute(goals:consentPrompt:)` decides the skips. Background AI
is skipped when `AppState.backgroundAI.prompt` is false, so a re-run never
asks again; see [background-ai-consent.md](features/background-ai-consent.md).
The goals it
reads are the ones saved by the last successful Goals Continue
(`onboarding_v2_goals`), never the live checkboxes, so the step dots do not
move while the owner is still picking. With no goal
Connect still runs; only Development alone skips it. The live choice is kept
under its own key, `onboarding_v2_goals_draft`, and is there after a quit.

## Persistence and the legacy migration

- `onboarding_v2_step` (UserDefaults) holds the step as a string:
  `purpose`, `connect`, `complete`. A stored `aboutYou` (the removed step)
  resumes at `connect`, whose Continue finishes.
- On first use the machine reads the old flow's `onboarding_current_step`
  integer once: `7` (complete) → `complete`, anything else → `purpose`
  (someone mid-way through the old eight-step flow starts over). The legacy
  keys (`onboarding_current_step`, `onboarding_sync_completed`,
  `onboarding_chat_finished`) are then removed.
- Launch reconciliation (`AppState.reconcileOnboarding`): the database's
  `user_profile.onboarding_done` wins over a local step that is not
  complete, so a wiped defaults domain or a new Mac never re-runs it. An
  unreadable profile skips onboarding for that launch only (logged, not
  persisted). A resumed step the route now skips moves on; if nothing is
  left after it, it goes back to Goals rather than to `.complete`, because
  only a step's Continue runs the completion sequence.

## The workspace and the database

On a fresh install there is no workspace, so launch cannot open the
database. Goals' Continue runs `watchtower workspace init --json` once
(when no Slack account exists yet): it creates the workspace directory and
the migrated `watchtower.db` and records `active_workspace`, without any
Slack login. It is idempotent. A later Slack login reuses this workspace
instead of naming a new one after the team.

`AppState.openDatabaseForOnboarding()` then opens the database with only
what the steps need: owner, connected sources and the account view models
behind the Connect sheets. The rest of the app's database wiring (watchers
that ask for notification permission, reminders, polling, the chat pool)
waits for completion, so no system dialog appears during onboarding.

## People load

When a Slack account appears during onboarding (or one is already
connected after a relaunch), `PeopleRosterLoad` runs
`watchtower sync --users-only --progress-json --account <id>`: the team,
the current user and the full `users.list` roster, no messages, no AI, no
sync lock (it runs beside a daemon). The load survives leaving the step and
is stopped (SIGTERM) on quit. The Slack card shows "Loading people… N"
(then "N of M" while saving). A Slack account connected later from
Settings starts no load.

## Finish

`AppState.leaveOnboardingStep` from the last step the route runs:

1. `onboarding_done = 1` through `OnboardingProfileWriter.later` (the flag
   alone), inside one `pool.write`. A failed
   write stops here; the step stays and its button retries.
2. The daemon, in the background: started if none runs, restarted once if
   one does (a setup re-run with a new feature set). One
   `sync --daemon --detach`; its first cycle syncs and runs every enabled
   pipeline itself.
3. `.complete`, the rest of the app's database wiring, sidebar counts, the
   connected-sources refresh, and Home, for every goal set (a setup re-run
   keeps the current tab).

Finish is the only place onboarding starts or restarts the daemon: the
Connect sheets run in `.deferred` mode, and nothing else in the flow touches
it. When the Background AI step runs, its saved answer triggers the finish
(`answerBackgroundAIConsentStep`), so the daemon starts with the answer in
place; a failed finish shows **Try again**, which reruns the finish only.

## Run setup again

Settings → Profile → **Run Setup Again** (and the chat's profile button)
reads the current feature set and config first; a failure shows instead of
starting. The flow then starts at Goals seeded from what is in effect —
goals mapped back from the enabled features (or "Features customized"),
the configured language (English when none). **Cancel** (top right, every step) returns to the main window
without writing anything more; if a step's Continue already changed
something (a feature, the language, an account), Cancel restarts the
daemon once so it picks that up. A re-run that changed nothing does not
restart the daemon and does not change the tab the owner was on.

## After onboarding

- **Related features** — a source connected from Settings offers to turn on
  the features its goal would have enabled and that are off now; nothing is
  enabled without the owner's Turn on.
