import SwiftUI
import WatchtowerKit

/// Settings → Notifications (notifications module, the approved iPhone layout): this phone's own switch, the rules
/// shared with the Mac, and the iPhone route of every kind by category. The shared rows show their last known values,
/// disabled, while the Mac is out of reach or the phone lacks the `permissions` grant; the device switch is always
/// editable.
struct NotificationsSettingsView: View {
    static let title = "Notifications"
    static let sharedTitle = "For all devices"
    static let kindsTitle = "By kind"

    @Environment(AppEnvironment.self) private var env

    var body: some View {
        let center = env.notificationSettings
        let snapshot = env.workbenchReplica.snapshot
        let screen = NotificationsSettingsScreen(
            model: center.model, workAlerts: env.deviceSettings.workAlerts, anyShared: env.anyHubShared,
            lastEdited: center.lastEdited,
            olderHub: snapshot.heartbeat != nil && snapshot.heartbeat?.capabilities?.firstLoadOn != true,
            host: TowerHost(snapshot.heartbeat, device: snapshot.grant(for: env.linkedDevice?.deviceID)?.deviceID))
        ScrollView {
            VStack(alignment: .leading, spacing: 0) {
                deviceCard(screen)
                sharedCard(screen, center: center)
                if screen.showsKinds { kindsCard(screen) }
            }
            .padding(.horizontal, Spacing.large)
            .padding(.bottom, Spacing.wide)
        }
        .pushedTitle(Self.title)
        .modifier(NotificationSettingsFeed(center: center))
    }

    private func deviceCard(_ screen: NotificationsSettingsScreen) -> some View {
        let alerts = Binding(
            get: { env.deviceSettings.workAlerts },
            set: { value in Task { await env.setWorkAlerts(value) } }
        )
        return NotificationsCard(footer: screen.deviceFooter) {
            NotificationsSwitchRow(row: screen.device, isOn: alerts)
        }
    }

    private func sharedCard(_ screen: NotificationsSettingsScreen, center: NotificationSettingsCenter) -> some View {
        let pause = Binding(
            get: { center.model.pauseAllOn },
            set: { on in center.edit(NotificationsSettingsRowID.pause) { $0.setPauseAll(on) } }
        )
        return NotificationsCard(title: Self.sharedTitle, footer: screen.sharedFooter) {
            NotificationsSwitchRow(row: screen.pause, isOn: pause)
            CardRowDivider()
            NotificationsLinkRow(row: screen.quiet) { NotificationsQuietHoursView() }
            CardRowDivider()
            NotificationsLinkRow(row: screen.sendTo) { NotificationsSendToView() }
        }
    }

    private func kindsCard(_ screen: NotificationsSettingsScreen) -> some View {
        NotificationsCard(title: Self.kindsTitle) {
            ForEach(Array(screen.categories.enumerated()), id: \.element.id) { index, row in
                if index > 0 { CardRowDivider() }
                NotificationsLinkRow(row: row) {
                    NotificationsCategoryView(category: String(row.id.dropFirst(NotificationsSettingsRowID.categoryPrefix.count)))
                }
            }
        }
    }
}

// MARK: - What the screens draw

/// The rows a change can be made on, by id: a reverted write's error shows under the row it was made on.
enum NotificationsSettingsRowID {
    static let device = "device"
    static let pause = "pause"
    static let quiet = "quiet"
    static let sendTo = "send-to"
    static let categoryPrefix = "category:"
    static let kindPrefix = "kind:"

    static func category(_ id: String) -> String { categoryPrefix + id }
    static func kind(_ id: String) -> String { kindPrefix + id }
}

/// One row as the screens draw it.
struct NotificationsRow: Equatable, Identifiable {
    let id: String
    let title: String
    var value: String?
    var caption: String?
    var isOn = false
    let enabled: Bool
    /// Why the last write on this row went back.
    var error: String?
}

/// Settings → Notifications from the model, row by row.
struct NotificationsSettingsScreen: Equatable {
    static let quietOff = "Off"

    let device: NotificationsRow
    let deviceFooter: String
    let pause: NotificationsRow
    let quiet: NotificationsRow
    let sendTo: NotificationsRow
    let sharedFooter: String?
    let categories: [NotificationsRow]
    /// The "By kind" card has rows to draw: hidden while there is no record (an older hub publishes none).
    var showsKinds: Bool { !categories.isEmpty }

    /// `olderHub` is a hub whose heartbeat is in the replica without the `first_load` capability: only then does a
    /// missing record mean an older hub. `host` words that update line; `locale` the quiet hours' times.
    @MainActor
    init(
        model: NotificationSettingsModel,
        workAlerts: Bool,
        anyShared: Bool,
        lastEdited: String?,
        olderHub: Bool = false,
        host: TowerHost = .mac,
        locale: Locale = .current
    ) {
        let errorRow = model.lastError == nil ? nil : Self.rowShowing(lastEdited, model: model)
        let error: (String) -> String? = { errorRow == $0 ? model.lastError : nil }
        let editable = model.sharedEditable && model.shown != nil
        device = NotificationsRow(
            id: NotificationsSettingsRowID.device, title: WorkAlertsCopy.title, isOn: workAlerts, enabled: true)
        deviceFooter = WorkAlertsCopy.footer(anyShared: anyShared)
        pause = NotificationsRow(
            id: NotificationsSettingsRowID.pause, title: "Pause all", caption: model.pauseCaption,
            isOn: model.pauseAllOn, enabled: editable, error: error(NotificationsSettingsRowID.pause))
        quiet = NotificationsRow(
            id: NotificationsSettingsRowID.quiet, title: NotificationsQuietHoursView.title,
            value: model.shown == nil ? nil : Self.quietValue(model, locale: locale), caption: model.quietCaption,
            enabled: editable,
            error: error(NotificationsSettingsRowID.quiet))
        sendTo = NotificationsRow(
            id: NotificationsSettingsRowID.sendTo, title: NotificationsSendToView.title,
            value: model.shown == nil ? nil : model.phoneModeTitle, enabled: editable,
            error: error(NotificationsSettingsRowID.sendTo))
        // A hub that predates the module publishes no record: nothing here changes until the Mac is updated. An empty
        // replica (a fresh pairing, a wipe) has no record either, but no heartbeat yet, and a new hub's first load may
        // not have brought it yet: both keep the usual footer.
        sharedFooter = model.recordMissing && olderHub ? ChatText.updateTitle(host) : model.sharedFooter
        // A category with no kind the iPhone can get has nothing to switch here.
        let phoneCategories = Set(model.shown?.kinds.filter(\.phoneCapable).map(\.category) ?? [])
        categories = model.categoryRows.filter { phoneCategories.contains($0.id) }.map {
            let id = NotificationsSettingsRowID.category($0.id)
            return NotificationsRow(id: id, title: $0.title, value: $0.value, enabled: true, error: error(id))
        }
    }

    /// "22:00 – 08:00" ("10:00 PM – 8:00 AM" in a 12-hour locale) while quiet hours are on, else "Off".
    @MainActor
    static func quietValue(_ model: NotificationSettingsModel, locale: Locale = .current) -> String {
        model.quietEnabled
            ? "\(clock(model.quietStartMin, locale: locale)) – \(clock(model.quietEndMin, locale: locale))"
            : quietOff
    }

    /// Minutes of the Mac's day in `locale`'s shortened time, shown as they are, in no time zone.
    static func clock(_ minutes: Int, locale: Locale = .current) -> String {
        Date(timeIntervalSince1970: TimeInterval(minutes * 60))
            .formatted(Date.FormatStyle(date: .omitted, time: .shortened, locale: locale, timeZone: .gmt))
    }

    /// The row on this screen that carries an error made on `edited`: a kind's shows on its category.
    @MainActor
    private static func rowShowing(_ edited: String?, model: NotificationSettingsModel) -> String? {
        guard let edited, edited.hasPrefix(NotificationsSettingsRowID.kindPrefix) else { return edited }
        let kindID = String(edited.dropFirst(NotificationsSettingsRowID.kindPrefix.count))
        return model.record?.kinds.first { $0.id == kindID }.map { NotificationsSettingsRowID.category($0.category) }
    }
}

// MARK: - The session's inputs

/// What the shared notification settings take from the session: whether the Mac answers and whether this phone holds
/// the `permissions` grant (`NotificationSettingsModel.online` / `canEdit`).
struct NotificationSettingsInputs: Equatable {
    let online: Bool
    let canEdit: Bool
}

extension AppEnvironment {
    /// The active hub's inputs at `now`: online by the Inbox's rule (`macReachability`), editable with the grant.
    func notificationSettingsInputs(now: Date) -> NotificationSettingsInputs {
        let grant = workbenchReplica.snapshot.grant(for: linkedDevice?.deviceID)
        return NotificationSettingsInputs(online: macReachability(now: now).isOnline, canEdit: grant?.permissionsAllowed == true)
    }
}

/// Feeds a notifications screen's model: the record from the first screen on, and the inputs as the clock and the
/// replica move (the Mac turns away by the clock alone). The observed value names the center too, so a hub switch,
/// whose center is new, gets the inputs even when they read the same.
struct NotificationSettingsFeed: ViewModifier {
    /// What the feed re-applies on: the inputs and the center they go to.
    struct Fed: Equatable {
        let center: ObjectIdentifier
        let inputs: NotificationSettingsInputs
    }

    let center: NotificationSettingsCenter
    @Environment(AppEnvironment.self) private var env

    func body(content: Content) -> some View {
        TimelineView(.periodic(from: .now, by: 30)) { context in
            content
                .onChange(of: Fed(center: ObjectIdentifier(center), inputs: env.notificationSettingsInputs(now: context.date)),
                          initial: true) { _, fed in
                    center.apply(fed.inputs)
                }
        }
        .task(id: ObjectIdentifier(center)) { center.startReading() }
    }
}

// MARK: - Parts

/// A grouped card with an optional caps header and footer (the device card has no header).
struct NotificationsCard<Content: View>: View {
    var title: String?
    var footer: String?
    @ViewBuilder let content: Content

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            if let title {
                SectionHeader(title)
            } else {
                Spacer().frame(height: Spacing.large)
            }
            VStack(alignment: .leading, spacing: 0) { content }
                .card(.plain, padding: EdgeInsets(top: Spacing.tight, leading: Spacing.medium, bottom: Spacing.tight, trailing: Spacing.medium))
            if let footer {
                Text(footer)
                    .font(TypeScale.meta)
                    .foregroundStyle(.secondary)
                    .padding(.horizontal, Spacing.small)
                    .padding(.top, Spacing.compact)
            }
        }
    }
}

/// A row's error, in red, under it inside the card.
struct NotificationsRowError: View {
    let text: String?

    var body: some View {
        if let text {
            Text(text)
                .font(TypeScale.meta)
                .foregroundStyle(PhoneTone.red.color)
                .frame(maxWidth: .infinity, alignment: .leading)
                .padding(.bottom, Spacing.regular)
        }
    }
}

struct NotificationsSwitchRow: View {
    let row: NotificationsRow
    let isOn: Binding<Bool>

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            SettingsRow(title: row.title, caption: row.caption) {
                Toggle("", isOn: isOn).labelsHidden().toggleStyle(SmallSwitchStyle())
            }
            // A two-line caption would touch the card's edge.
            .padding(.vertical, row.caption == nil ? 0 : Spacing.tight)
            .disabled(!row.enabled)
            .opacity(row.enabled ? 1 : 0.5)
            NotificationsRowError(text: row.error)
        }
    }
}

/// A row that pushes its screen: the value and a chevron trailing.
struct NotificationsLinkRow<Destination: View>: View {
    let row: NotificationsRow
    @ViewBuilder let destination: () -> Destination

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            NavigationLink(destination: destination) {
                SettingsRow(title: row.title, caption: row.caption) {
                    HStack(spacing: Spacing.regular) {
                        if let value = row.value { Text(value) }
                        Image(systemName: "chevron.right").font(TypeScale.badge)
                    }
                }
            }
            .buttonStyle(.plain)
            .disabled(!row.enabled)
            .opacity(row.enabled ? 1 : 0.5)
            NotificationsRowError(text: row.error)
        }
    }
}

// MARK: - Quiet hours

/// The shared quiet hours: on or off, from and to, in the Mac's time.
struct NotificationsQuietHoursView: View {
    static let title = "Quiet hours"
    /// The window is minutes of the Mac's day: the pickers show them as they are, in no time zone.
    private static let calendar: Calendar = {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = TimeZone(identifier: "UTC") ?? .gmt
        return calendar
    }()

    @Environment(AppEnvironment.self) private var env

    var body: some View {
        let center = env.notificationSettings
        let model = center.model
        let editable = model.sharedEditable && model.shown != nil
        let edit: (Bool, Int, Int) -> Void = { enabled, start, end in
            center.edit(NotificationsSettingsRowID.quiet) { $0.setQuiet(enabled: enabled, start: start, end: end) }
        }
        let enabled = Binding(get: { model.quietEnabled }, set: { edit($0, model.quietStartMin, model.quietEndMin) })
        let start = Binding(
            get: { Self.date(model.quietStartMin) },
            set: { edit(model.quietEnabled, Self.minutes($0), model.quietEndMin) })
        let end = Binding(
            get: { Self.date(model.quietEndMin) },
            set: { edit(model.quietEnabled, model.quietStartMin, Self.minutes($0)) })
        ScrollView {
            VStack(alignment: .leading, spacing: 0) {
                NotificationsCard(footer: editable ? model.quietCaption : model.sharedFooter) {
                    NotificationsSwitchRow(
                        row: NotificationsRow(id: NotificationsSettingsRowID.quiet, title: Self.title, enabled: editable),
                        isOn: enabled)
                    CardRowDivider()
                    picker("From", selection: start, enabled: editable)
                    CardRowDivider()
                    picker("To", selection: end, enabled: editable)
                    NotificationsRowError(text: center.lastEdited == NotificationsSettingsRowID.quiet ? model.lastError : nil)
                }
            }
            .padding(.horizontal, Spacing.large)
            .padding(.bottom, Spacing.wide)
        }
        .pushedTitle(Self.title)
        .modifier(NotificationSettingsFeed(center: center))
    }

    private func picker(_ title: String, selection: Binding<Date>, enabled: Bool) -> some View {
        SettingsRow(title: title) {
            DatePicker(title, selection: selection, displayedComponents: .hourAndMinute)
                .labelsHidden()
                .environment(\.timeZone, Self.calendar.timeZone)
        }
        .disabled(!enabled)
    }

    static func date(_ minutes: Int) -> Date {
        Date(timeIntervalSince1970: TimeInterval(minutes * 60))
    }

    static func minutes(_ date: Date) -> Int {
        let parts = calendar.dateComponents([.hour, .minute], from: date)
        return (parts.hour ?? 0) * 60 + (parts.minute ?? 0)
    }
}

// MARK: - Send to iPhone

/// When the hub sends to the iPhone: while the owner is away from the Mac, or always.
struct NotificationsSendToView: View {
    static let title = "Send to iPhone"

    @Environment(AppEnvironment.self) private var env

    var body: some View {
        let center = env.notificationSettings
        let model = center.model
        let editable = model.sharedEditable && model.shown != nil
        ScrollView {
            VStack(alignment: .leading, spacing: 0) {
                NotificationsCard(footer: model.sharedFooter) {
                    ForEach(Array(NotificationPhoneMode.allCases.enumerated()), id: \.element) { index, mode in
                        if index > 0 { CardRowDivider() }
                        Button {
                            center.edit(NotificationsSettingsRowID.sendTo) { $0.setPhoneMode(mode) }
                        } label: {
                            SettingsRow(title: mode.title) {
                                if model.shown != nil, model.phoneMode == mode {
                                    Image(systemName: "checkmark").foregroundStyle(Color.accentColor)
                                }
                            }
                            .contentShape(Rectangle())
                        }
                        .buttonStyle(.plain)
                        .accessibilityAddTraits(model.phoneMode == mode ? .isSelected : [])
                    }
                    .disabled(!editable)
                    NotificationsRowError(text: center.lastEdited == NotificationsSettingsRowID.sendTo ? model.lastError : nil)
                }
            }
            .padding(.horizontal, Spacing.large)
            .padding(.bottom, Spacing.wide)
        }
        .pushedTitle(Self.title)
        .modifier(NotificationSettingsFeed(center: center))
    }
}
