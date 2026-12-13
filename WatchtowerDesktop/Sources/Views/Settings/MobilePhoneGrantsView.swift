import SwiftUI

/// A phone's grants as controls: Allow… (which asks first) or Revoke for
/// typing, starting sessions and permission prompts, and the Chat switch.
/// Shared by the phone's row in Settings → Mobile and the pairing sheet's
/// linked step (spec 2026-12-12 §2); a write's failure is the settings
/// model's `notice` (`couldNotChange`). Disabled while that phone's write runs.
struct MobilePhoneGrantsView: View {
    typealias Copy = MobileSettingsModel
    let model: MobileSettingsModel
    let row: MobileSettingsModel.PhoneRow

    var body: some View {
        Grid(alignment: .leading, horizontalSpacing: Spacing.medium, verticalSpacing: Spacing.small) {
            grantRow(Copy.typingLabel(row), requested: row.typingRequested, allowed: row.typing,
                     onAllow: { model.requestAllow(row) }, onRevoke: { Task { await model.allow(row.id, Copy.typingGrant, false) } })
            grantRow(Copy.startSessionsLabel(row), requested: false, allowed: row.startSessionsGranted,
                     enabled: row.typing || row.startSessionsGranted,
                     onAllow: { model.requestStartSessionsAllow(row) },
                     onRevoke: { Task { await model.allow(row.id, Copy.startSessionsGrant, false) } })
            grantRow(Copy.permissionsLabel(row), requested: row.permissionsRequested, allowed: row.permissions,
                     onAllow: { model.requestPermissionsAllow(row) },
                     onRevoke: { Task { await model.allow(row.id, Copy.permissionsGrant, false) } })
            chatRow
        }
        .disabled(model.busy.contains(.phone(row.id)))
    }

    /// The `chat` grant as a switch (spec 2026-11-15 §5, mockup 4b): on by
    /// default, so it asks nothing either way.
    private var chatRow: some View {
        GridRow(alignment: .firstTextBaseline) {
            VStack(alignment: .leading, spacing: Spacing.tight) {
                Text(Copy.chatTitle)
                    .font(.caption)
                    .foregroundStyle(.secondary)
                Text(Copy.chatCaption)
                    .font(.caption2)
                    .foregroundStyle(.tertiary)
                    .fixedSize(horizontal: false, vertical: true)
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            Toggle(Copy.chatTitle, isOn: Binding(get: { row.chat }, set: { on in Task { await model.setChat(row, on) } }))
                .labelsHidden()
                .toggleStyle(.switch)
                .gridColumnAlignment(.trailing)
        }
        .controlSize(.small)
    }

    private func grantRow(
        _ label: String,
        requested: Bool,
        allowed: Bool,
        enabled: Bool = true,
        onAllow: @escaping () -> Void,
        onRevoke: @escaping () -> Void
    ) -> some View {
        GridRow(alignment: .firstTextBaseline) {
            Text(label)
                .font(.caption)
                .foregroundStyle(requested && !allowed ? Color.accentColor : Color.secondary)
                .frame(maxWidth: .infinity, alignment: .leading)
            Group {
                if allowed {
                    Button(Copy.revokeTitle, action: onRevoke)
                } else {
                    Button(Copy.allowTitle, action: onAllow)
                }
            }
            .buttonStyle(.kitQuiet)
            .gridColumnAlignment(.trailing)
            .disabled(!enabled)
        }
        .controlSize(.small)
    }
}
