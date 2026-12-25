import AppKit
import DesignKit
import SwiftUI
import WatchtowerCore

/// Settings → System → AI → On This Mac Only: which sources' raw text only a
/// model on this Mac may read. Every change goes through `watchtower ai local
/// set` at once, never into the unsaved form. The state is read when the
/// section shows and when the app becomes active; nothing polls. Renders
/// nothing without an `AppState` in the environment (design shots of the
/// provider form).
struct LocalOnlySettingsSection: View {
    @Environment(AppState.self) private var appState: AppState?
    /// A closed Settings window does not always send `onDisappear`.
    @State private var window = WindowPresence.onScreen

    var body: some View {
        if let model = appState?.localOnlySettings {
            LocalOnlySettingsForm(model: model)
                .background(WindowVisibilityReader(presence: $window))
                .task(id: window == .gone) {
                    if window == .gone { model.closed() } else { await model.opened() }
                }
                .onDisappear { model.closed() }
                .onReceive(NotificationCenter.default.publisher(for: NSApplication.didBecomeActiveNotification)) { _ in
                    Task { await model.refresh() }
                }
        }
    }
}

/// The section over its model; the design shots render it directly.
struct LocalOnlySettingsForm: View {
    private typealias Copy = LocalOnlyCopy
    private static let fieldWidth: CGFloat = 270

    @Bindable var model: LocalOnlySettingsModel
    @FocusState private var serverFocused: Bool

    var body: some View {
        SettingsSection(title: Copy.title, isBusy: model.isSaving || (model.status == nil && model.errorLine == nil)) {
            if let status = model.status {
                controls(status).foregroundStyle(status.isLocked ? .tertiary : .primary)
                statusRows(status)
            }
            if let error = model.errorLine {
                Text(error).font(.caption).foregroundStyle(Tone.error).textSelection(.enabled)
            }
        }
        .confirmationDialog(
            Copy.confirmTitle,
            isPresented: Binding(get: { model.confirmation != nil }, set: { if !$0 { model.confirmation = nil } }),
            titleVisibility: .visible,
            presenting: model.confirmation
        ) { asked in
            Button(Copy.turnOff) { Task { await model.confirm(asked) } }
            Button(Copy.cancel, role: .cancel) {}
        }
    }

    @ViewBuilder
    private func controls(_ status: LocalOnlyStatus) -> some View {
        SettingRow(title: Copy.mainSwitch) {
            Toggle("", isOn: binding(status.enabled) { .enabled($0) })
                .labelsHidden()
                .disabled(isOff(status, .enabled(!status.enabled)))
                .help(!status.enabled && status.allowed && status.model.isEmpty ? Copy.chooseModelFirst : "")
        }
        HStack(spacing: Spacing.large) {
            ForEach(Copy.sources, id: \.0) { id, name in
                let ticked = status.sources.contains(id)
                Toggle(name, isOn: binding(ticked) { .source(id, $0) })
                    .toggleStyle(.checkbox)
                    .disabled(isOff(status, .source(id, !ticked)))
            }
        }
        .foregroundStyle(status.enabled ? .primary : .tertiary)
        SettingRow(title: Copy.model) {
            Picker(Copy.model, selection: Binding(
                get: { status.model }, set: { name in Task { await model.change(.model(name)) } }
            )) {
                if status.model.isEmpty { Text(Copy.chooseModel).tag("") }
                ForEach(status.modelChoices, id: \.self) { Text($0).tag($0) }
            }
            .labelsHidden()
            .frame(width: Self.fieldWidth, alignment: .trailing)
            .disabled(isOff(status, .model("")))
        }
        SettingRow(title: Copy.server) {
            TextField(Copy.server, text: Binding(
                get: { model.serverDraft ?? status.server }, set: { model.serverDraft = $0 }
            ), prompt: Text(ProviderSettingsCopy.defaultOllamaURL))
                .textFieldStyle(.kit)
                .frame(width: Self.fieldWidth, alignment: .trailing)
                .focused($serverFocused)
                .onSubmit { Task { await model.commitServer() } }
                .onChange(of: serverFocused) { _, focused in
                    if !focused { Task { await model.commitServer() } }
                }
                .disabled(isOff(status, .server("")))
        }
        SettingRow(title: Copy.onBattery) {
            Toggle("", isOn: binding(status.onBattery) { .onBattery($0) })
                .labelsHidden()
                .disabled(isOff(status, .onBattery(!status.onBattery)))
        }
    }

    @ViewBuilder
    private func statusRows(_ status: LocalOnlyStatus) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: Spacing.medium) {
            if status.isLocked {
                ManagedByOrganizationBadge()
            } else {
                Text(status.line)
                    .foregroundStyle(Self.statusColor(status))
                    .fixedSize(horizontal: false, vertical: true)
            }
            Spacer(minLength: Spacing.medium)
            if model.isTesting { ProgressView().controlSize(.small) }
            Button(Copy.test) { Task { await model.test() } }
                .buttonStyle(.kitSecondary)
                .disabled(!status.enabled || !status.allowed || model.isTesting || model.isSaving)
        }
        if let failure = model.testFailure {
            Text(failure).font(.caption).foregroundStyle(Tone.warning).textSelection(.enabled)
        }
        if let unread = status.workErrorLine {
            Text(unread)
                .font(.caption)
                .foregroundStyle(Tone.warning)
                .textSelection(.enabled)
                .fixedSize(horizontal: false, vertical: true)
        }
        if let skipped = status.skippedLine {
            Text(skipped).font(.caption).foregroundStyle(.secondary)
        }
        if status.enabled {
            Text(Copy.cacheNote)
                .font(.caption)
                .foregroundStyle(.secondary)
                .textSelection(.enabled)
                .fixedSize(horizontal: false, vertical: true)
        }
    }

    /// Off is no warning, also when its line says why there is no model; a
    /// config.yaml that has to be corrected is one.
    static func statusColor(_ status: LocalOnlyStatus) -> Color {
        guard status.enabled else { return status.fileBroken == true ? Tone.warning : .secondary }
        return status.isReady && (status.waitingText ?? "").isEmpty ? Tone.success : Tone.warning
    }

    private func isOff(_ status: LocalOnlyStatus, _ change: LocalOnlyChange) -> Bool {
        model.isSaving || !status.allows(change)
    }

    private func binding(_ value: Bool, _ change: @escaping (Bool) -> LocalOnlyChange) -> Binding<Bool> {
        Binding(get: { value }, set: { on in Task { await model.change(change(on)) } })
    }
}
