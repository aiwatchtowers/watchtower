# Antigravity CLI (`agy`) as a harness: pickers, mockup

Target #2853. **Spec:** [agy harness design](../../../superpowers/specs/2026-12-13-agy-harness-design.md).

Open [index.html](index.html) in a browser (light and dark follow the system). It is a static HTML drawing of today's views,
not a render: the registry-driven views it shows do not exist before phase 0 Task 10, so `DesignShotCatalog` cannot render
them yet. The implementation's Swift task registers these scenes in `DesignShotCatalog` and replaces this drawing with PNGs
(`make desktop-shots DESKTOP_SHOTS=docs/design/mockups/harness-agy`).

Drawn from: `Views/Onboarding/OnboardingAgentSection.swift` (the "AI agent" card, tiles, setup panel, sign-in terminal),
`Views/Settings/ProviderSettings.swift` (`preferredSection`), `Views/Settings/SystemSettings+Workbench.swift`
(`workbenchSection`), and the copy in `OnboardingAgentChoice`. No control is new.

| Scene | What it shows |
|---|---|
| `onboarding-three` | Claude Code, Codex CLI and Antigravity CLI ready; the tile row becomes a wrapping grid (220 pt minimum) |
| `onboarding-none-agy` | Nothing installed, Antigravity picked: today's not-installed panel (install + sign-in steps, Check again, Other ways to install, Choose the executable…); the caption's product list comes from the registry |
| `onboarding-signin-agy` | Antigravity installed but signed out: `agy login` runs in the panel's terminal with Stop, as Claude's sign-in does today |
| `settings-ai` | Settings → AI, Preferred provider = Antigravity: today's controls (picker, connection label, model fields, CLI path, Check/Test connection, Workers, Saved provider limits); no Reserve |
| `settings-workbench` | Settings → Workbench, Default Agent = Antigravity CLI while Watchtower AI runs on Claude: the list comes from the registry; the path field shows because Settings → AI shows none for agy |
| `onboarding-agy-no-background` | agy ready but its private config root is not proven (spec P4): the tile's extra line "Background tasks need another provider"; Continue stays enabled |
| `onboarding-agy-no-plan` | agy signed in on a Google account with no plan (L0-14): today's failed-check state with the module's reason, Continue disabled with today's hint, no sign-in button |
| `session-start-prompts` | A running agy session with no hook yet (spec P10, P11): the row says "May be waiting in the terminal", the header chip "Check terminal"; the same row of another agent keeps "Running" |

What changes against today (blue bars in the drawing):

1. Onboarding tiles: from `OnboardingAgentChoice.Agent.allCases` (Claude, Codex) to the registry's harnesses that have both a
   session role and an LLM role, in registry order, in a grid instead of an `HStack`.
2. Onboarding caption: the literal "Claude Code or Codex CLI" is built from the registry's tile names.
3. Setup panel steps, sign-in argv and status check come from the module (`InstallRecipe`, `LoginArgv`, `AuthStatus`).
4. Settings → Workbench → Default Agent lists the registry's session-role harnesses instead of `AgentKind.allCases`.
5. Settings → AI → Preferred: agy appears once its LLM role is in `ai models --json`; the CLI path field reads `agents.<id>.path`
   (phase 0 Task 10).
6. Settings → Workbench path field: unchanged for a Claude or Codex default agent; for any other default agent, shown when Settings → AI shows no path field for it.

No live-install data: every status is a fixture state.
