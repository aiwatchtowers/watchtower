import SwiftUI
import WatchtowerCore

/// Settings → Features → Notifications: one row pointing at the
/// Notifications rail item, where the rules now live (notifications plan
/// Task 11). The old switches are gone; their `UserDefaults` keys stay, read
/// once by `LegacyNotificationImport`.
struct NotificationSettings: View {
    static let line = "Notifications moved to the sidebar"

    let onOpen: () -> Void

    var body: some View {
        Section {
            HStack(spacing: Spacing.regular) {
                Text(Self.line)
                Spacer()
                Button("Open", action: onOpen)
                    .buttonStyle(.kitSecondary)
                    .controlSize(.small)
            }
        }
    }
}
