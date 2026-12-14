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
                ForEach(AgentKind.allCases, id: \.self) { agent in
                    Text(agent.displayName).tag(agent)
                }
            }
            .help("The agent a new workbench session, Work on It and a start from the phone run. "
                + "The New session and Work on It menus can still start the other one.")
            // Cloud AI settings show both CLI paths; a local AI server does
            // not, so a default agent other than the registry's shows its own.
            if config.workbenchDefaultAgent != .defaultAgent, appState.aiModelCatalog.isLocalServer(config.aiProvider ?? "") {
                let id = config.workbenchDefaultAgent.rawValue
                LabeledContent(ProviderSettingsCopy.path(id)) {
                    TextField(ProviderSettingsCopy.path(id), text: Binding(
                    get: { config.agentPath(id) ?? "" }, set: { config.setAgentPath(id, $0) }
                    ), prompt: Text(config.agentPathError(id) == nil ? ProviderSettingsCopy.autoDetect : "")).textFieldStyle(.kit)
                }
                if let error = config.agentPathError(id) {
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
