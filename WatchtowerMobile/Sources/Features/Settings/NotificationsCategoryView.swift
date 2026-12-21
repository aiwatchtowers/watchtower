import SwiftUI
import WatchtowerKit

/// One category of Settings → Notifications: an iPhone switch per kind the iPhone can get. The other side's delivery
/// is set on the tower.
struct NotificationsCategoryView: View {
    let category: String

    @Environment(AppEnvironment.self) private var env

    var body: some View {
        let center = env.notificationSettings
        let snapshot = env.workbenchReplica.snapshot
        let screen = NotificationsCategoryScreen(
            model: center.model, category: category, lastEdited: center.lastEdited,
            host: TowerHost(snapshot.heartbeat, device: snapshot.grant(for: env.linkedDevice?.deviceID)?.deviceID))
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

    let title: String
    let kinds: [NotificationsRow]
    /// Why the switches are off limits when they are (the organization, the tower out of reach, no grant), else where
    /// the other side is set (`NotificationsTowerText.categoryFooter`, by `host`).
    let footer: String

    @MainActor
    init(model: NotificationSettingsModel, category: String, lastEdited: String?, host: TowerHost = .mac) {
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
            footer = NotificationsTowerText.categoryFooter(host)
        }
    }
}
