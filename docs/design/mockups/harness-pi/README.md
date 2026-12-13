# Pi harness — where the owner picks it (design)

Target #2998, group #2850. **Spec:** [2026-12-13-harness-pi-design](../../../superpowers/specs/2026-12-13-harness-pi-design.md).

Mockup: [index.html](index.html) (open in a browser; light and dark follow the system). Drawn from the real views, not a new screen:

| Scene | Real view | What changes for Pi |
|---|---|---|
| Onboarding → AI agent, Pi picked, signed out | `OnboardingAgentSection`, copy in `OnboardingAgentChoice` (scene `signed-out` in [onboarding-agent](../onboarding-agent/README.md)) | A third tile from the registry. The sign-in panel adds one menu Picker, **Subscription**, because `pi auth login` needs a provider; the terminal runs `pi auth login <provider>`, which exits after sign-in, so the panel closes and rechecks as Claude's does. |
| Onboarding → AI agent, Pi not installed | same (scene `none`) | Install step `curl -fsSL https://pi.dev/install.sh | sh`, then the sign-in line. |
| Settings → AI, Preferred provider = Pi | `ProviderSettings.preferredSection` | Pi is one more catalog row. Light/strong model fields: empty = Pi's default model; the suggestion menu lists `pi --list-models`. No Reserve section (Pi is no fallback peer, P2) and no plan-limits block (no quota). |
| Settings → Workbench → Default Agent | `SystemSettings+Workbench` | Pi is one more menu item. |

The only new control is the Subscription menu (orange bar in the mockup). Everything else is today's view showing one more registry row, which phase 0 (W9: open `AgentKind`/`AIProvider`) makes data-driven. Sample data only.

After approval the real screens are rendered from fixtures (`DesignShotCatalog`, `make desktop-shots`) in the Swift task and added to this folder.
