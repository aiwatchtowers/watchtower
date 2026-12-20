import SwiftUI
import WatchtowerKit

/// One category of Settings → Notifications: an iPhone switch per kind the iPhone can get. Mac delivery is set on the
/// Mac.
struct NotificationsCategoryView: View {
    let category: String

    @Environment(AppEnvironment.self) private var env

    var body: some View {
        let center = env.notificationSettings
        let screen = NotificationsCategoryScreen(model: center.model, category: category, lastEdited: center.lastEdited)
        ScrollView {
            VStack(alignment: .leading, spacing: 0) {
                NotificationsCard(title: NotificationsCategoryScreen.header, footer: screen.footer) {
                    ForEach(Array(screen.kinds.enumerated()), id: \.element.id) { index, row in
                        if index > 0 { CardRowDivider() }
                        let kindID = String(row.id.dropFirst(NotificationsSettingsRowID.kindPrefix.count))
                        NotificationsSwitchRow(row: row, isOn: Binding(
                            get: { row.isOn },
                            set: { on in center.edit(row.id) { $0.setPhone(kindID: kindID, on: on) } }
                        ))
                    }
                }
            }
            .padding(.horizontal, Spacing.large)
            .padding(.bottom, Spacing.wide)
        }
        .pushedTitle(screen.title)
        .modifier(NotificationSettingsFeed(center: center))
    }
}

/// A category's drill-in from the model.
struct NotificationsCategoryScreen: Equatable {
    static let header = "Send to iPhone"
    static let macFooter = "Where these show on the Mac is set in Watchtower on the Mac."

    let title: String
    let kinds: [NotificationsRow]
    /// Why the switches are off limits when they are (the organization, the Mac out of reach, no grant), else where
    /// the Mac's side is set.
    let footer: String

    @MainActor
    init(model: NotificationSettingsModel, category: String, lastEdited: String?) {
        title = model.shown?.categories.first { $0.id == category }?.title ?? ""
        // Only what the iPhone can get: a Mac-only kind is set on the Mac.
        let phoneKinds = Set(model.shown?.kinds.filter(\.phoneCapable).map(\.id) ?? [])
        kinds = model.kinds(in: category).filter { phoneKinds.contains($0.id) }.map {
            let id = NotificationsSettingsRowID.kind($0.id)
            return NotificationsRow(
                id: id, title: $0.title, caption: $0.caption.isEmpty ? nil : $0.caption, isOn: $0.on, enabled: $0.enabled,
                error: lastEdited == id ? model.lastError : nil)
        }
        if let limited = model.limitedFooter(in: category) {
            footer = limited
        } else if !model.sharedEditable, let shared = model.sharedFooter {
            footer = shared
        } else {
            footer = Self.macFooter
        }
    }
}
