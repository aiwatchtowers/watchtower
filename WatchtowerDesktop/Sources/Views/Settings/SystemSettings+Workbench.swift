import SwiftUI
import WatchtowerCore

extension SystemSettings {
    /// Workbench → Default agent (board #399, D1): what a new session, Work
    /// on It and a phone start run; the menus can still pick another one.
    /// Below it, a pointer to the owner's instructions (Settings → Profile). Kept in its own file so
    /// SystemSettings.swift stays under the fan-out gate.
    var workbenchSection: some View {
        WorkbenchSettingsSection(config: config, policy: appState.managedPolicy.policy) { appState.openInstructionsSettings() }
    }
}

struct WorkbenchSettingsSection: View {
    @Bindable var config: ConfigService
    let policy: ManagedPolicy
    let openProfile: () -> Void

    var body: some View {
        Section("Workbench") {
            Picker("Default Agent", selection: $config.workbenchDefaultAgent) {
                // An unknown configured id stays listed as "unknown agent <id>",
                // one that cannot start yet by its name, the reason below.
                ForEach(AgentChoicePresentation.defaultAgentChoices(current: config.workbenchDefaultAgent,
                                                                    allowed: policy.providerAllowed),
                        id: \.self) { agent in
                    Text(agent.displayName).tag(agent)
                }
            }
            .help("The agent a new workbench session, Work on It and a start from the phone run. "
                + "The New session and Work on It menus can still start another one.")
            if let refusal = config.workbenchDefaultAgent.launchRefusal
                ?? ConnectionTest.policyRefusal(provider: config.workbenchDefaultAgent.rawValue, policy: policy) {
                Text(refusal).font(.caption).foregroundStyle(Tone.warning)
            }
            // The AI settings show the preferred provider's CLI path and its
            // reserve's; any other default agent shows its own here.
            if let field = config.workbenchPathField {
                LabeledContent(field.label) {
                    TextField(field.label, text: Binding(
                    get: { config.agentPath(field.id) ?? "" }, set: { config.setAgentPath(field.id, $0) }
                    ), prompt: Text(config.agentPathError(field.id) == nil ? ProviderSettingsCopy.autoDetect : ""))
                    .textFieldStyle(.kit).labelsHidden() // the row shows the label
                }
                if let error = config.agentPathError(field.id) {
                    Text(ProviderSettingsCopy.unreadablePath(error)).font(.caption).foregroundStyle(Tone.warning)
                }
            }
            HStack {
                Text("Instructions for your agents live in Profile.")
                    .font(.caption).foregroundStyle(.secondary)
                Spacer()
                Button("Open Profile", action: openProfile)
                    .buttonStyle(.link).font(.caption)
            }
        }
    }
}
