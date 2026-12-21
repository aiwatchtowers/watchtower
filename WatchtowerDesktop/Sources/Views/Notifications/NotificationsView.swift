import AppKit
import SwiftUI
import WatchtowerCore
import WatchtowerInterface

/// What the Notifications screen asks the app for: the notification
/// center's permission, the tower's change events and the test push. Nil in
/// a shot or a test, which never reach either.
struct NotificationsScreenHooks {
    /// True when macOS has notifications turned off for Watchtower.
    let permissionDenied: () async -> Bool
    /// One element per `notifications.watch` change (another screen, the
    /// phone) and per change of the routes store's phone count.
    let changes: () async -> AsyncStream<Void>
    /// Asks for permission and sends the test push; false when refused.
    let sendTest: () async -> Bool
}

/// The Notifications rail item (notifications plan Task 11, mockup
/// `docs/design/mockups/notifications/mac-notifications.png`): the general
/// rules on top, then every kind by category with its Mac and iPhone chips.
/// Every change is a tower command; the rules are shared with every linked
/// iPhone.
struct NotificationsView: View {
    @Bindable var vm: NotificationsViewModel
    /// U7's idle line for the Workbench kinds (`AgentSessionCaps.idleNoticeCaption`).
    let idleCaption: String?
    var hooks: NotificationsScreenHooks?

    @State private var testSent = false
    @State private var editingQuiet = false

    static let title = "Notifications"
    static let subtitle = "Choose where each kind of notification goes. Applies to this Mac and every linked iPhone."
    static let permissionLine = "Notifications are disabled for Watchtower in System Settings."
    static let quietClockCaption = "In this Mac's time."
    /// The categories drawn full width; the rest share a row two by two.
    private static let wideCategories: Set<String> = ["agents", "meetings"]

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: Spacing.large) {
                header
                if vm.permissionDenied { permissionBanner }
                if let error = vm.writeError {
                    WriteErrorBanner(message: error) { vm.writeError = nil }
                }
                if let state = vm.state {
                    if let error = vm.refreshError { extraCaption(error, tone: Tone.warning) }
                    generalCard(state.settings)
                    byKind(state)
                } else if let error = vm.loadError {
                    loadFailed(error)
                } else {
                    ProgressView().controlSize(.small).frame(maxWidth: .infinity)
                }
            }
            .padding(Spacing.page)
            .frame(maxWidth: ReadableColumn.maxLineWidth, alignment: .leading)
            .frame(maxWidth: .infinity)
        }
        .task { await follow() }
    }

    // MARK: - Header

    private var header: some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            Text(Self.title).font(.title2.weight(.semibold))
            Text(Self.subtitle).font(.caption).foregroundStyle(.secondary)
        }
    }

    private var permissionBanner: some View {
        HStack(spacing: Spacing.regular) {
            Image(systemName: "exclamationmark.triangle.fill").foregroundStyle(Tone.warning)
            Text(Self.permissionLine)
            Spacer(minLength: Spacing.medium)
            Button("Open Settings") {
                if let url = URL(string: "x-apple.systempreferences:com.apple.Notifications-Settings") {
                    NSWorkspace.shared.open(url)
                }
            }
            .buttonStyle(.kitSecondary)
            .controlSize(.small)
        }
        .padding(Spacing.medium)
        .background(Tone.warning.opacity(ChipTint.fillOpacity),
                    in: RoundedRectangle(cornerRadius: Radius.container, style: .continuous))
    }

    private func loadFailed(_ error: String) -> some View {
        VStack(spacing: Spacing.regular) {
            Text(error).font(.callout).foregroundStyle(.secondary)
            Button("Retry") { Task { await vm.load() } }
                .buttonStyle(.kitSecondary)
                .controlSize(.small)
        }
        .frame(maxWidth: .infinity)
        .padding(.vertical, Spacing.hero)
    }

    // MARK: - General card

    private func generalCard(_ settings: WatchtowerInterface.NotificationSettings) -> some View {
        VStack(alignment: .leading, spacing: Spacing.medium) {
            pauseRow
            quietRow(settings)
            phoneRow(settings)
            reminderRow(settings)
            testRow
        }
        .padding(Spacing.medium)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(Fill.card, in: RoundedRectangle(cornerRadius: Radius.container, style: .continuous))
    }

    private var pauseRow: some View {
        VStack(alignment: .leading, spacing: Spacing.tight) {
            SettingRow(
                title: "Pause all notifications",
                caption: "Silences everything, including always-on alerts, until you turn it off."
            ) {
                Toggle("Pause all notifications", isOn: Binding(
                    get: { vm.pauseAll },
                    set: { on in Task { await vm.setPauseAll(on) } }
                ))
                .labelsHidden()
            }
            if let caption = vm.pauseCaption { extraCaption(caption) }
        }
    }

    private func quietRow(_ settings: WatchtowerInterface.NotificationSettings) -> some View {
        VStack(alignment: .leading, spacing: Spacing.tight) {
            SettingRow(
                title: "Quiet hours",
                caption: "Nothing but always-on alerts between these times, every day."
            ) {
                HStack(spacing: Spacing.regular) {
                    Button(NotificationsViewModel.clock(settings.quietStartMin) + " – "
                        + NotificationsViewModel.clock(settings.quietEndMin)) { editingQuiet = true }
                        .buttonStyle(.kitQuiet)
                        .monospacedDigit()
                        .help("Change the quiet hours")
                        .popover(isPresented: $editingQuiet, arrowEdge: .bottom) {
                            QuietHoursEditor(start: settings.quietStartMin, end: settings.quietEndMin) { start, end in
                                editingQuiet = false
                                Task { await vm.setQuiet(enabled: settings.quietEnabled, start: start, end: end) }
                            }
                        }
                    Toggle("Quiet hours", isOn: Binding(
                        get: { settings.quietEnabled },
                        set: { on in
                            Task { await vm.setQuiet(enabled: on, start: settings.quietStartMin, end: settings.quietEndMin) }
                        }
                    ))
                    .labelsHidden()
                }
            }
            extraCaption(Self.quietClockCaption)
        }
    }

    private func phoneRow(_ settings: WatchtowerInterface.NotificationSettings) -> some View {
        VStack(alignment: .leading, spacing: Spacing.tight) {
            SettingRow(title: "Send to iPhone", caption: vm.phonesCaption) {
                KitSegmentedPicker(
                    title: "Send to iPhone",
                    selection: Binding(
                        get: { settings.phoneMode },
                        set: { mode in Task { await vm.setPhoneMode(mode) } }
                    ),
                    segments: [
                        KitSegment(value: "away", title: "When I'm away from this Mac"),
                        KitSegment(value: "always", title: "Always")
                    ]
                )
                .controlSize(.small)
            }
            if let caption = vm.emitFailureCaption { extraCaption(caption, tone: Tone.warning) }
        }
    }

    private func reminderRow(_ settings: WatchtowerInterface.NotificationSettings) -> some View {
        SettingRow(title: "Remind before a meeting") {
            Stepper(value: Binding(
                get: { settings.reminderMinutes },
                set: { minutes in Task { await vm.setReminderMinutes(minutes) } }
            ), in: 0...60) {
                Text(NotificationsViewModel.reminderLabel(settings.reminderMinutes))
                    .monospacedDigit()
                    .foregroundStyle(.secondary)
            }
        }
    }

    private var testRow: some View {
        HStack(spacing: Spacing.regular) {
            Spacer()
            if testSent {
                Text("Sent!").font(.caption).foregroundStyle(Tone.success).transition(.opacity)
            }
            Button("Send Test Notification") { Task { await sendTest() } }
                .buttonStyle(.kitSecondary)
                .controlSize(.small)
        }
    }

    private func extraCaption(_ text: String, tone: Color? = nil) -> some View {
        Text(text)
            .font(.caption)
            .foregroundStyle(tone.map(AnyShapeStyle.init) ?? AnyShapeStyle(.secondary))
    }

    // MARK: - By kind

    private func byKind(_ state: NotificationsState) -> some View {
        let wide = state.categories.filter { Self.wideCategories.contains($0.id) }
        let paired = state.categories.filter { !Self.wideCategories.contains($0.id) }
        return VStack(alignment: .leading, spacing: Spacing.medium) {
            HStack {
                Text("By kind".uppercased())
                    .font(.caption.weight(.semibold))
                    .tracking(Tracking.caps)
                    .foregroundStyle(.secondary)
                Spacer()
                Button("Reset to defaults") { Task { await vm.reset() } }
                    .buttonStyle(.kitQuiet)
                    .controlSize(.small)
                    .help("Every kind back to where it goes by default")
            }
            ForEach(wide, id: \.id) { card($0) }
            Grid(horizontalSpacing: Spacing.medium, verticalSpacing: Spacing.medium) {
                ForEach(Array(stride(from: 0, to: paired.count, by: 2)), id: \.self) { index in
                    GridRow(alignment: .top) {
                        card(paired[index])
                        if index + 1 < paired.count {
                            card(paired[index + 1])
                        } else {
                            Color.clear.gridCellUnsizedAxes([.horizontal, .vertical])
                        }
                    }
                }
            }
        }
    }

    private func card(_ category: NotificationCategory) -> some View {
        NotificationsKindCard(model: vm, categoryID: category.id, title: category.title, idleCaption: idleCaption)
    }

    // MARK: - Hooks

    /// Reads the rules, the permission, then again on every change.
    private func follow() async {
        await vm.load()
        guard let hooks else { return }
        vm.permissionDenied = await hooks.permissionDenied()
        for await _ in await hooks.changes() {
            guard !Task.isCancelled else { break }
            await vm.load()
        }
    }

    private func sendTest() async {
        guard let hooks else { return }
        guard await hooks.sendTest() else {
            vm.permissionDenied = await hooks.permissionDenied()
            return
        }
        withAnimation(Motion.toggle) { testSent = true }
        try? await Task.sleep(for: .seconds(2))
        withAnimation(Motion.toggle) { testSent = false }
    }
}

/// The quiet hours' two times in a popover; Save is off while they are equal.
struct QuietHoursEditor: View {
    @State private var start: Date
    @State private var end: Date
    let onSave: (Int, Int) -> Void

    init(start: Int, end: Int, onSave: @escaping (Int, Int) -> Void) {
        _start = State(initialValue: Self.date(start))
        _end = State(initialValue: Self.date(end))
        self.onSave = onSave
    }

    var body: some View {
        let startMin = Self.minutes(start)
        let endMin = Self.minutes(end)
        let error = NotificationsViewModel.quietRangeError(start: startMin, end: endMin)
        VStack(alignment: .leading, spacing: Spacing.regular) {
            DatePicker("From", selection: $start, displayedComponents: .hourAndMinute)
            DatePicker("To", selection: $end, displayedComponents: .hourAndMinute)
            Text(error ?? NotificationsView.quietClockCaption)
                .font(.caption)
                .foregroundStyle(error == nil ? AnyShapeStyle(.secondary) : AnyShapeStyle(Tone.error))
            HStack {
                Spacer()
                Button("Save") { onSave(startMin, endMin) }
                    .buttonStyle(.kitPrimary)
                    .disabled(error != nil)
            }
        }
        .controlSize(.small)
        .padding(Spacing.medium)
        .frame(width: 240)
        .popoverSurface()
    }

    /// Today at `minutes` after midnight, in the Mac's time.
    static func date(_ minutes: Int) -> Date {
        Calendar.current.date(bySettingHour: minutes / 60, minute: minutes % 60, second: 0, of: Date()) ?? Date()
    }

    static func minutes(_ date: Date) -> Int {
        let parts = Calendar.current.dateComponents([.hour, .minute], from: date)
        return (parts.hour ?? 0) * 60 + (parts.minute ?? 0)
    }
}
