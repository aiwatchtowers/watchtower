import SwiftUI
import WatchtowerCore

/// Settings → Profile → assistant connectors (#737): the account's
/// connectors the main chat can use and the owner's switches. State lives in
/// `AppState.assistantConnectors`; its text is the registry row's
/// (`model.copy`, read by the caller at render); this view only shows it.
struct AssistantConnectorsSection: View {
    let model: AssistantConnectorsModel
    let copy: AssistantConnectorsCopy
    /// The organization's policy turns the connectors off (#608): the
    /// switches show off and are locked; the owner's stored choice is kept.
    var lockedOff = false

    private static let refreshInterval: Duration = .seconds(5)

    var body: some View {
        Section {
            if let file = model.file, !file.available {
                // Go's reasons are whole sentences.
                Text(file.unavailableReason.isEmpty ? copy.off : file.unavailableReason)
                    .font(.caption)
                    .foregroundStyle(.secondary)
            }
            Toggle("Connectors", isOn: Binding(
                get: { !lockedOff && model.connectorsOn },
                set: { on in Task { await model.setAllEnabled(on) } }
            ))
            // Locked until the saved values are known (`switchesKnown`).
            .disabled(model.isWriting || !model.switchesKnown)
            .managedByOrganization(lockedOff)
            if model.file == nil, model.readError == nil {
                Text(copy.empty)
                    .font(.caption)
                    .foregroundStyle(.secondary)
            }
            ForEach(model.servers) { server in
                serverRow(server)
            }
            ForEach([model.readError, model.writeError].compactMap { $0 }, id: \.self) { error in
                Text(error).font(.caption).foregroundStyle(.red)
            }
        } header: {
            Text(copy.title)
        } footer: {
            Text(copy.footer)
        }
        .task {
            // The main chat's session rewrites the list when it starts.
            while !Task.isCancelled {
                await model.reload()
                try? await Task.sleep(for: Self.refreshInterval)
            }
        }
    }

    private func serverRow(_ server: AssistantConnectorsList.Server) -> some View {
        VStack(alignment: .leading, spacing: 4) {
            HStack {
                Text(server.name)
                Text(AssistantConnectorsModel.statusText(server.status, switchedOn: model.isActive(server.name)))
                    .font(.caption)
                    .foregroundStyle(.secondary)
                Spacer()
                if server.status == .needsAuth, let url = copy.connectURL {
                    Link(copy.connectLabel, destination: url).font(.caption)
                }
                Toggle(server.name, isOn: Binding(
                    get: { model.isEnabled(server.name) },
                    set: { on in Task { await model.setEnabled(name: server.name, on) } }
                ))
                .labelsHidden()
                .disabled(lockedOff || model.isWriting || !model.connectorsOn)
            }
            let tools = AssistantConnectorsModel.toolsText(server.tools)
            if !tools.isEmpty {
                Text(tools).font(.caption).foregroundStyle(.secondary).lineLimit(3)
            }
        }
        .padding(.vertical, 2)
    }
}
