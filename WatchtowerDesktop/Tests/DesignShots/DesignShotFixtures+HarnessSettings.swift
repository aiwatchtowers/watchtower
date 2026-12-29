import DesignKit
import SwiftUI
import WatchtowerCore
import WatchtowerTestSupport
@testable import WatchtowerDesktop

/// Settings with GitHub Copilot and OpenCode in both agent lists: scenes 3
/// and 4 of `docs/design/mockups/harness-copilot`, and the two Settings
/// scenes of `docs/design/mockups/harness-opencode`. A menu does not open in
/// a shot, so its rows are listed under the control.
@MainActor
enum HarnessSettingsShotFixtures {
    /// The Settings scenes of `docs/design/mockups/harness-opencode`.
    static var openCodeShots: [DesignShot] {
        let size = NSSize(width: 640, height: 0)
        return [
            DesignShot(name: "settings-ai", size: size) { provider("ai: {provider: opencode}\n") },
            DesignShot(name: "settings-workbench", size: size) {
                workbench("ai: {provider: claude}\nworkbench: {default_agent: opencode}\n")
            }
        ]
    }

    /// The Settings scenes of `docs/design/mockups/harness-agy`; the agent's
    /// suffix keeps them apart from OpenCode's in one rendered folder.
    static var agyShots: [DesignShot] {
        let size = NSSize(width: 640, height: 0)
        return [
            DesignShot(name: "settings-ai-agy", size: size) { provider("ai: {provider: agy}\n") },
            DesignShot(name: "settings-workbench-agy", size: size) {
                workbench("ai: {provider: claude}\nworkbench: {default_agent: agy}\n")
            }
        ]
    }

    static var shots: [DesignShot] {
        openCodeShots + agyShots + copilotShots
    }

    private static var copilotShots: [DesignShot] {
        let size = NSSize(width: 640, height: 0)
        let forbids = ManagedPolicy.normalize(["AllowedAIProviders": ["claude", "codex"]])
        return [
            // The default agent's own path shows: the AI settings show the
            // preferred provider's and its reserve's only.
            DesignShot(name: "settings-default-agent-copilot", size: size) {
                workbench("ai: {provider: claude}\nworkbench: {default_agent: copilot}\n")
            },
            DesignShot(name: "settings-default-agent-copilot-policy", size: size) {
                workbench("ai: {provider: claude}\nworkbench: {default_agent: copilot}\n", policy: forbids)
            },
            DesignShot(name: "settings-default-agent-claude", size: size) {
                workbench("ai: {provider: claude}\nworkbench: {default_agent: claude}\n")
            },
            DesignShot(name: "provider-settings-copilot", size: size) { provider("ai: {provider: copilot}\n") },
            DesignShot(name: "provider-settings-copilot-policy", size: size) {
                provider("ai: {provider: claude}\n", policy: forbids)
            }
        ]
    }

    private static func workbench(_ yaml: String, policy: ManagedPolicy = .none) -> AnyView {
        withConfig(yaml) { config in
            let choices = AgentChoicePresentation.defaultAgentChoices(current: config.workbenchDefaultAgent, allowed: policy.providerAllowed)
            return AnyView(VStack(alignment: .leading, spacing: Spacing.regular) {
                Form { WorkbenchSettingsSection(config: config, policy: policy) {} }
                    .formStyle(.grouped).scrollDisabled(true).frame(height: 260)
                menu(choices.map(\.displayName))
            })
        }
    }

    private static func provider(_ yaml: String, policy: ManagedPolicy = .none) -> AnyView {
        withConfig(yaml) { config in
            let catalog = AIModelCatalog(providers: ProviderCatalogFixture.providers())
            let choices = ProviderSettingsCopy.preferredChoices(
                catalogIDs: catalog.providerIDs, preferred: config.effectiveAIProvider, allowed: policy.providerAllowed
            )
            return AnyView(VStack(alignment: .leading, spacing: Spacing.regular) {
                ProviderSettings(config: config, catalog: catalog, policy: policy)
                menu(choices.map { ProviderSettingsCopy.provider($0, allowed: policy.providerAllowed($0)) })
            })
        }
    }

    private static func menu(_ rows: [String]) -> some View {
        Text("Menu: " + rows.joined(separator: " · ")).font(.caption).foregroundStyle(.secondary)
    }

    private static func withConfig(_ yaml: String, _ content: (ConfigService) -> AnyView) -> AnyView {
        let path = FileManager.default.temporaryDirectory.appendingPathComponent("wt-harness-shot-\(UUID().uuidString).yaml").path
        defer { try? FileManager.default.removeItem(atPath: path) }
        do {
            try yaml.write(toFile: path, atomically: true, encoding: .utf8)
        } catch {
            return DesignShotFixtures.failure(error)
        }
        return AnyView(content(ConfigService(configPath: path)).padding(Spacing.page).detailBackground())
    }
}
