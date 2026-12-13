# OpenCode as a harness: pickers, mockup

Target #2852. **Spec:** [OpenCode harness design](../../../superpowers/specs/2026-12-13-opencode-harness-design.md).

Open [index.html](index.html) in a browser (light and dark follow the system). It is a static HTML drawing of today's views,
not a render: the registry-driven views it shows do not exist before phase-0 Task 10, so `DesignShotCatalog` cannot render
them yet. Task U1 registers these scenes in `DesignShotCatalog` and replaces this drawing with PNGs
(`make desktop-shots DESKTOP_SHOTS=docs/design/mockups/harness-opencode`).

Drawn from: `Views/Onboarding/OnboardingAgentSection.swift` (the "AI agent" card, tiles, setup panel, sign-in terminal),
the copy in `WatchtowerCore/Services/OnboardingAgentChoice.swift`, `Views/Settings/ProviderSettings.swift` (`preferredSection`),
`Views/Settings/SystemSettings+Workbench.swift` (`workbenchSection`), and the shots in `../onboarding-agent/`. No control is new.

| Scene | What it shows |
|---|---|
| `onboarding-three-claude-ready` | Claude Code, Codex CLI and OpenCode ready; Claude preselected; the tile row becomes a wrapping grid (220 pt minimum) |
| `onboarding-only-opencode-ready` | Only OpenCode ready: it is preselected (first ready in registry order) |
| `onboarding-opencode-not-installed` | Nothing installed, OpenCode picked: today's not-installed panel with OpenCode's install and `opencode auth login` commands; the caption's product list from the registry |
| `onboarding-opencode-signed-out` | OpenCode installed, signed out: `opencode auth login` runs in the panel's terminal with Stop (provider choice inside the terminal) |
| `onboarding-policy-opencode-off` | `AllowedAIProviders` without `opencode`: the tile says "Turned off by your organization" |
| `settings-ai` | Settings → AI, Preferred provider = OpenCode: today's controls; no Reserve, no Saved provider limits (no quota) |
| `settings-workbench` | Settings → System → Workbench, Default Agent = OpenCode while Watchtower AI runs on Claude: the path field shows |

What changes against today (blue bars in the drawing):

1. Onboarding tiles: from `OnboardingAgentChoice.Agent.allCases` to the registry's harnesses with both a session and an LLM role, in
   registry order, in a grid instead of an `HStack`.
2. Onboarding caption: the literal "Claude Code or Codex CLI" is built from the registry's tile names.
3. Setup panel steps, sign-in argv, sign-in note and status check come from the module and its row.
4. Settings → Workbench → Default Agent lists the registry's session-role harnesses instead of `AgentKind.allCases`.
5. Settings → AI → Preferred: OpenCode appears once its LLM row is in `ai models --json`; the path field reads `agents.opencode.path`.
6. Settings → Workbench path field: Claude and Codex keep today's rule; another default agent shows its path field when it is not the
   preferred provider.

The two-tile scenes in `../onboarding-agent/` are re-rendered in Task U1 and must match today's pixel for pixel.
