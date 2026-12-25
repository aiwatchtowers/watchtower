import AppKit
import DesignKit
import SwiftUI
import WatchtowerCore

/// Settings → System → AI → On This Mac Only: which sources' raw text only a
/// model on this Mac may read. Every change goes through `watchtower ai local
/// set` at once, never into the unsaved form. The state is read when the
/// section shows, when the app becomes active and after the form around it is
/// saved; nothing polls. Renders
/// nothing without an `AppState` in the environment (design shots of the
/// provider form).
struct LocalOnlySettingsSection: View {
    @Environment(AppState.self) private var appState: AppState?

    var body: some View {
        if let model = appState?.localOnlySettings, let setup = appState?.localModelSetup {
            LocalOnlySettingsPane(model: model, setup: setup, saveCount: appState?.sharedConfig.saveCount ?? 0)
        }
    }
}

/// The form, read while its window is open.
struct LocalOnlySettingsPane: View {
    let model: LocalOnlySettingsModel
    let setup: LocalModelSetup
    /// Saves of the form around the section: its AI provider decides whether
    /// ticked data can be sent.
    var saveCount = 0
    /// A closed Settings window does not always send `onDisappear`.
    @State private var window = WindowPresence.onScreen

    var body: some View {
        LocalOnlySettingsForm(model: model, setup: setup)
            .background(WindowVisibilityReader(presence: $window))
            .task(id: window == .gone) {
                if window == .gone { closed() } else { await model.opened() }
            }
            .onDisappear { closed() }
            .onReceive(NotificationCenter.default.publisher(for: NSApplication.didBecomeActiveNotification)) { _ in
                Task { await model.refresh() }
            }
            .onChange(of: saveCount) { Task { await model.refresh() } }
    }

    /// The setup's window goes with Settings; a download goes on.
    private func closed() {
        model.closed()
        if setup.isOpen { setup.sheetClosed() }
    }
}

/// The section over its model; the design shots render it directly.
struct LocalOnlySettingsForm: View {
    private typealias Copy = LocalOnlyCopy
    private static let fieldWidth: CGFloat = 270
    /// Beside Set Up….
    private static let menuWidth: CGFloat = 180
    private static let unavailableWidth: CGFloat = 200

    @Bindable var model: LocalOnlySettingsModel
    let setup: LocalModelSetup
    @FocusState private var serverFocused: Bool

    var body: some View {
        SettingsSection(title: Copy.title, isBusy: model.isSaving || (model.status == nil && model.errorLine == nil)) {
            if let status = model.status {
                controls(status).foregroundStyle(status.isLocked ? .tertiary : .primary)
                statusRows(status)
            }
            if let kept = model.keptSendingLine { sendingText(kept) }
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
        .sheet(isPresented: isSettingUp) {
            LocalModelSetupSheet(setup: setup)
        }
        .sheet(item: $model.sendingQuestion) { LocalSendingQuestionSheet(model: model, question: $0) }
        .sheet(item: $model.sentList) { list in
            LocalSentSheet(list: list) { model.sentList = nil }
        }
        .onChange(of: setup.isOpen) { _, isOpen in
            // Ollama may run now, or have another model.
            if !isOpen { Task { await model.refresh() } }
        }
    }

    /// Whether the setup's window is up. macOS may also put it away.
    var isSettingUp: Binding<Bool> {
        Binding(get: { setup.isOpen }, set: { if !$0 { setup.sheetClosed() } })
    }

    /// Setting a model up, or choosing one that Ollama has. What setup is
    /// doing takes the place of both.
    private func modelRow(_ status: LocalOnlyStatus) -> some View {
        SettingRow(title: Copy.model) {
            HStack(spacing: Spacing.regular) {
                if let row = setup.row {
                    if row.isWorking { ProgressView().controlSize(.mini) }
                    Text(row.text).foregroundStyle(.secondary).monospacedDigit()
                    Button(Copy.show, action: show)
                        .buttonStyle(.kitSecondary)
                        .disabled(model.isSaving) // a second press would open the window again after it was closed
                } else if status.modelChoices.isEmpty {
                    Button(Copy.setUpFirst, action: setUp)
                        .buttonStyle(.kitPrimary)
                        .disabled(isOff(status, .model("")))
                } else {
                    Button(Copy.setUp, action: setUp)
                        .buttonStyle(.kitSecondary)
                        .disabled(isOff(status, .model("")))
                    modelMenu(status)
                }
            }
        }
    }

    /// The setup asks the saved address, so a typed one is saved first; a
    /// refused one stays in the field with its reason.
    private func setUp() {
        Task {
            if await model.isServerSaved() { setup.open(savedModel: model.status?.model) }
        }
    }

    /// Also after a refused address: a setup that runs must stay in reach.
    private func show() {
        Task {
            await model.commitServer()
            if model.isOpen { setup.open() }
        }
    }

    private func modelMenu(_ status: LocalOnlyStatus) -> some View {
        Picker(Copy.model, selection: Binding(
            get: { status.model }, set: { name in Task { await model.change(.model(name)) } }
        )) {
            if status.model.isEmpty { Text(Copy.chooseModel).tag("") }
            ForEach(status.modelChoices, id: \.self) { Text(status.modelName($0)).tag($0) }
        }
        .labelsHidden()
        .frame(width: Self.menuWidth, alignment: .trailing)
        .help(status.model)
        .disabled(isOff(status, .model("")))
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
        modelRow(status)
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
        unavailableRow(status)
    }

    /// What happens to ticked data without the local model, and what the
    /// choice means now.
    @ViewBuilder
    private func unavailableRow(_ status: LocalOnlyStatus) -> some View {
        SettingRow(title: Copy.whenUnavailable) {
            Picker(Copy.whenUnavailable, selection: Binding(
                get: { status.unavailableChoice }, set: { choice in Task { await model.choose(choice) } }
            )) {
                ForEach(LocalOnlyUnavailable.allCases, id: \.self) { Text($0.title).tag($0) }
            }
            .labelsHidden()
            .frame(width: Self.unavailableWidth, alignment: .trailing)
            .disabled(isOff(status, .whenUnavailable(.cloud)))
        }
        .foregroundStyle(status.allows(.whenUnavailable(.cloud)) ? .primary : .tertiary)
        switch status.sendingLock {
        case .organization: ManagedByOrganizationBadge()
        case .provider: Text(Copy.otherProvider).font(.caption).foregroundStyle(.secondary)
        case nil: EmptyView()
        }
        if let sending = status.sendingLine { sendingText(sending) }
    }

    private func sendingText(_ line: String) -> some View {
        Text(line)
            .foregroundStyle(Tone.warning)
            .textSelection(.enabled)
            .fixedSize(horizontal: false, vertical: true)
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
        if let sent = status.sentLine {
            HStack(alignment: .firstTextBaseline, spacing: Spacing.medium) {
                Text(sent).font(.caption).foregroundStyle(.secondary)
                Spacer(minLength: Spacing.medium)
                Button(Copy.show) { model.showSent() }.buttonStyle(.kitSecondary)
            }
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
