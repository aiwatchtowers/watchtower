# OpenCode as a harness: pickers, shots

Target #2852, #3405. **Spec:** [OpenCode harness design](../../../superpowers/specs/2026-12-13-opencode-harness-design.md).

PNGs of the real views (light and dark), rendered from the `DesignShotCatalog` scenes of the same names. They replace the
HTML drawing the design was approved on. Every status is a fixture state.

Re-render (the filtered run draws these seven scenes only):

```bash
cd WatchtowerDesktop && DESKTOP_SHOTS_DIR="$(cd .. && pwd)/docs/design/mockups/harness-opencode" \
  swift test --filter DesignShotsTests.testOpenCodeShotsRender
```

| Scene | What it shows |
|---|---|
| `onboarding-three-claude-ready` | Claude Code, Codex CLI and OpenCode ready, Copilot not installed; Claude preselected; the four tiles sit in two columns |
| `onboarding-only-opencode-ready` | Only OpenCode ready: it is preselected |
| `onboarding-opencode-not-installed` | Nothing installed, OpenCode picked: the not-installed panel with OpenCode's install and `opencode auth login` commands |
| `onboarding-opencode-signed-out` | OpenCode the only installed agent, signed out: not ready, Continue locked; it is selected and `opencode auth login` runs in the panel's terminal (a still here) |
| `onboarding-policy-opencode-off` | `AllowedAIProviders` without `opencode`: the tile says "Turned off by your organization" |
| `settings-ai` | Settings → AI, Preferred provider = OpenCode: no Reserve, no saved provider limits (no quota). The menu's rows are listed under the control |
| `settings-workbench` | Settings → System → Workbench, Default Agent = OpenCode while Watchtower AI runs on Claude: the path field shows |

The two-tile scenes live in [`../onboarding-agent/`](../onboarding-agent/).
