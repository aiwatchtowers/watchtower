import DesignKit
import SwiftUI
import WatchtowerCore

/// What a list of the Meetings tab says in place of its rows: an icon, one
/// line and at most one button.
struct MeetingsMessage<Extra: View>: View {
    var icon = "calendar"
    let title: String
    var detail = ""
    var button: String?
    var action: () -> Void = {}
    @ViewBuilder let extra: Extra

    var body: some View {
        FeatureEmptyState(
            copy: EmptyStateCopy(
                icon: icon, title: title, landsHere: detail, feature: nil,
                primaryAction: button.map { .tabAction(label: $0) }),
            readiness: nil, syncLine: nil, turnOnError: nil, isTurningOn: false,
            onAction: { _ in action() },
            extra: { extra })
    }
}

/// Over the recordings while no calendar is connected. The Google sign-in it
/// starts waits here too.
struct CalendarConnectLine: View {
    let isConnecting: Bool
    let error: String?
    /// One Google sign-in at a time: another one runs already.
    let isGoogleBusy: Bool
    let onConnectGoogle: () -> Void
    let onAddCalendar: () -> Void
    let onCancel: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.compact) {
            HStack(spacing: Spacing.regular) {
                if isConnecting {
                    ProgressView().controlSize(.small)
                    Text("Connecting Google...").font(.callout)
                    Spacer(minLength: 0)
                    Button("Cancel", action: onCancel)
                        .buttonStyle(.kitSecondary)
                        .controlSize(.small)
                } else {
                    Image(systemName: "calendar")
                        .foregroundStyle(.secondary)
                        .accessibilityHidden(true)
                    Text("Connect a calendar to see your meetings here.")
                        .font(.callout)
                        .fixedSize(horizontal: false, vertical: true)
                    Spacer(minLength: 0)
                    connectMenu
                }
            }
            if let error {
                Text(error)
                    .font(.caption)
                    .foregroundStyle(Tone.error)
                    .textSelection(.enabled)
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
        .padding(Spacing.cozy)
        .background(Fill.card, in: RoundedRectangle(cornerRadius: Radius.row))
        .padding(.horizontal)
        .padding(.bottom, Spacing.regular)
    }

    private var connectMenu: some View {
        Menu("Connect") {
            Button("Google Calendar", action: onConnectGoogle).disabled(isGoogleBusy)
            Button("iCloud / CalDAV / ICS", action: onAddCalendar)
        }
        .menuStyle(.button)
        .buttonStyle(.kitSecondary)
        .controlSize(.small)
        .fixedSize()
    }
}
