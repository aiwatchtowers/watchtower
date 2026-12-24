import SwiftUI
import WatchtowerCore

extension SystemSettings {
    /// Workbench → Default agent (board #399, D1): what a new session, Work
    /// on It and a phone start run; the menus can still pick the other one.
    /// Below it, a pointer to the owner's instructions (Settings → Profile). Kept in its own file so
    /// SystemSettings.swift stays under the fan-out gate.
    var workbenchSection: some View {
        Section("Workbench") {
            Picker("Default Agent", selection: $config.workbenchDefaultAgent) {
                // An unknown configured id stays listed as "unknown agent <id>",
                // one that cannot start yet by its name, the reason below.
                ForEach(AgentChoicePresentation.defaultAgentChoices(current: config.workbenchDefaultAgent),
                        id: \.self) { agent in
                    Text(agent.displayName).tag(agent)
                }
            }
            .help("The agent a new workbench session, Work on It and a start from the phone run. "
                + "The New session and Work on It menus can still start the other one.")
            if let refusal = config.workbenchDefaultAgent.launchRefusal {
                Text(refusal).font(.caption).foregroundStyle(Tone.warning)
            }
            // Cloud AI settings show the CLI paths; a local AI server does
            // not, so a default agent other than the primary shows its own.
            if let field = config.workbenchPathField(catalog: appState.aiModelCatalog) {
                LabeledContent(field.label) {
                    TextField(field.label, text: Binding(
                    get: { config.agentPath(field.id) ?? "" }, set: { config.setAgentPath(field.id, $0) }
                    ), prompt: Text(config.agentPathError(field.id) == nil ? ProviderSettingsCopy.autoDetect : "")).textFieldStyle(.kit)
                }
                if let error = config.agentPathError(field.id) {
                    Text(ProviderSettingsCopy.unreadablePath(error)).font(.caption).foregroundStyle(Tone.warning)
                }
            }
            HStack {
                Text("Instructions for your agents live in Profile.")
                    .font(.caption).foregroundStyle(.secondary)
                Spacer()
                Button("Open Profile") { appState.openInstructionsSettings() }
                    .buttonStyle(.link).font(.caption)
            }
        }
    }
}
