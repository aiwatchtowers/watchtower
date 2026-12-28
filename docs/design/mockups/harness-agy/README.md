# Antigravity CLI (`agy`) as a harness: pickers, mockup

Target #2853. **Spec:** [agy harness design](../../../superpowers/specs/2026-12-13-agy-harness-design.md).

[index.html](index.html) is the approved drawing (light and dark follow the system): static HTML of the views, made before
they could draw agy. It stays as drawn. The `*-light.png` and `*-dark.png` files here are renders of the built views on
fixture states, from `DesignShotCatalog`. `make desktop-shots DESKTOP_SHOTS=<folder>` renders every scene of the app; only
this folder's files are copied here.

Where the renders differ from the drawing:

- The onboarding grid shows every agent of the registry, so five tiles.
- `onboarding-agy-no-background` has no render and is not built: when agy's private folder cannot be made, every call is
  refused, the onboarding check included, so a ready tile with that line cannot happen.
- `onboarding-agy-no-plan` is built as `onboarding-agy-refused`: the check's `capability` code covers the private folder and
  a refused account alike, and `ai test --json` drops the module's own text, so the panel says one neutral line.
- The Settings renders are named `settings-ai-agy` and `settings-workbench-agy`, apart from OpenCode's in one rendered
  folder. A menu does not open in a shot, so its rows are listed under the control.

| Scene (drawing) | Renders |
|---|---|
| `onboarding-three` | `onboarding-three-*.png` |
| `onboarding-none-agy` | `onboarding-none-agy-*.png` |
| `onboarding-signin-agy` | `onboarding-signin-agy-*.png` (the terminal is a still with sample text) |
| `settings-ai` | `settings-ai-agy-*.png` |
| `settings-workbench` | `settings-workbench-agy-*.png` |
| `onboarding-agy-no-background` | none |
| `onboarding-agy-no-plan` | `onboarding-agy-refused-*.png` |
| `session-start-prompts` | `session-start-prompts-*.png` |

Drawn from: `Views/Onboarding/OnboardingAgentSection.swift` (the "AI agent" card, tiles, setup panel, sign-in terminal),
`Views/Settings/ProviderSettings.swift` (`preferredSection`), `Views/Settings/SystemSettings+Workbench.swift`
(`workbenchSection`), and the copy in `OnboardingAgentChoice`. No control is new.

| Scene | What the drawing shows |
|---|---|
| `onboarding-three` | Claude Code, Codex CLI and Antigravity CLI ready; the tile row becomes a wrapping grid (220 pt minimum) |
| `onboarding-none-agy` | Nothing installed, Antigravity picked: today's not-installed panel (install + sign-in steps, Check again, Other ways to install, Choose the executable…); the caption's product list comes from the registry |
| `onboarding-signin-agy` | Antigravity installed but signed out: `agy login` runs in the panel's terminal with Stop, as Claude's sign-in does today |
| `settings-ai` | Settings → AI, Preferred provider = Antigravity: today's controls (picker, connection label, model fields, CLI path, Check/Test connection, Workers, Saved provider limits); no Reserve |
| `settings-workbench` | Settings → Workbench, Default Agent = Antigravity CLI while Watchtower AI runs on Claude: the list comes from the registry; the path field shows because Settings → AI shows none for agy |
| `onboarding-agy-no-background` | Drawing only, not built (see above) |
| `onboarding-agy-no-plan` | agy refused (built: `onboarding-agy-refused`): failed-check state, Continue disabled with today's hint, no sign-in button |
| `session-start-prompts` | A running agy session with no hook yet (spec P10, P11): the row says "May be waiting in the terminal", the header chip "Check terminal"; the same row of another agent keeps "Running" |

What changed against the views before this target (blue bars in the drawing):

1. Onboarding tiles: from `OnboardingAgentChoice.Agent.allCases` (Claude, Codex) to the registry's harnesses that have both a
   session role and an LLM role, in registry order, in a grid instead of an `HStack`.
2. Onboarding caption: the literal "Claude Code or Codex CLI" is built from the registry's tile names.
3. Setup panel steps, sign-in argv and status check come from the module (`InstallRecipe`, `LoginArgv`, `AuthStatus`).
4. Settings → Workbench → Default Agent lists the registry's session-role harnesses instead of `AgentKind.allCases`.
5. Settings → AI → Preferred: agy appears once its LLM role is in `ai models --json`; the CLI path field reads `agents.<id>.path`
   (phase 0 Task 10).
6. Settings → Workbench path field: unchanged for a Claude or Codex default agent; for any other default agent, shown when Settings → AI shows no path field for it.

No live-install data: every status is a fixture state.
