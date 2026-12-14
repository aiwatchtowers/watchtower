# Harness picker with GitHub Copilot CLI — mockup

Open [index.html](index.html) in a browser (light and dark follow the system setting).

It is drawn from today's views and their committed shots: `OnboardingAgentSection.swift` (see `../onboarding-agent/`), `SystemSettings+Workbench.swift` and `ProviderSettings.swift` (see `../provider-fallback/`). No new control is added. Changes are marked with an orange dashed outline:

1. **Onboarding, Goals step, "AI agent".** The tiles come from the harness registry and wrap into the two-column grid already used by the goal cards above them, so a third and later harness fit. Copilot is picked and ready.
2. **Onboarding, Copilot installed but not signed in.** This is today's sign-in panel with `copilot login` in the embedded terminal.
3. **Settings → System → Workbench → Default Agent.** The menu lists every harness that has a session agent.
4. **Settings → System → AI → Preferred provider.** This menu is already data-driven and gains Copilot once its LLM transport exists. Copilot gets no reserve section.

Rule (spec P5): an onboarding tile sets both the session agent and the app-wide provider. So onboarding offers a harness only when it has both roles. A harness that can only run workbench sessions shows up only in the Default Agent menu.

Spec: [2026-12-13-copilot-harness-design.md](../../../superpowers/specs/2026-12-13-copilot-harness-design.md).
