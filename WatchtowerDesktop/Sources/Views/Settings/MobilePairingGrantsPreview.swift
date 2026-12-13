import SwiftUI

/// What a phone may do once Link goes through (spec 2026-12-12 §1): a
/// phone Settings → Mobile has no row for gets the hub's defaults (chat on,
/// the rest off); a phone linked before keeps its stored grants.
struct PairingGrantsPreview: Equatable {
    let chat, typing, startSessions, permissions: Bool
    /// The phone's hello asks to type (shown in blue while typing is off).
    let typingRequested: Bool
    /// The phone was linked before: the grants are its stored ones.
    let relink: Bool

    static func make(deviceID: String, typingRequested: Bool, stored: MobileSettingsModel.PhoneRow?) -> Self {
        guard let stored else {
            return Self(
                chat: true, typing: false, startSessions: false, permissions: false, typingRequested: typingRequested, relink: false
            )
        }
        return Self(
            chat: stored.chat, typing: stored.typing,
            // Starting sessions needs typing: the hub keeps the grant but it does nothing without it.
            startSessions: stored.typing && stored.startSessionsGranted,
            permissions: stored.permissions, typingRequested: typingRequested, relink: true
        )
    }

    // MARK: Copy (mockup pairing-sheet-grants frame 1)

    nonisolated static let title = "After Link, this phone"
    nonisolated static let seesBoardTitle = "Sees this Mac's board and sessions"
    nonisolated static let chatCaption = "Ask the AI from the phone"
    nonisolated static let typingTitle = "Typing into sessions"
    nonisolated static let typingRequestedCaption = "The phone asks for it"
    nonisolated static let startSessionsTitle = "Starting sessions"
    nonisolated static let needsTypingCaption = "Needs typing"
    nonisolated static let permissionsTitle = "Permission prompts"
    nonisolated static let permissionsCaption = "Approve commands, one at a time"
    nonisolated static let footnote = "You can allow the rest after Link, here or in Settings → Mobile."
    nonisolated static let yesText = "Yes"
    nonisolated static func onOff(_ on: Bool) -> String { on ? "On" : "Off" }
}

/// The read-only "After Link, this phone" box under the code to check.
struct MobilePairingGrantsPreview: View {
    typealias Copy = PairingGrantsPreview
    let preview: PairingGrantsPreview

    var body: some View {
        MobilePairingGrantsBox(title: Copy.title) {
            Grid(alignment: .leading, horizontalSpacing: Spacing.medium, verticalSpacing: Spacing.small) {
                line(Copy.seesBoardTitle, value: Copy.yesText)
                line(MobileSettingsModel.chatTitle, caption: Copy.chatCaption, value: Copy.onOff(preview.chat))
                let asks = preview.typingRequested && !preview.typing
                line(Copy.typingTitle, caption: asks ? Copy.typingRequestedCaption : nil, requested: asks,
                     value: Copy.onOff(preview.typing))
                line(Copy.startSessionsTitle, caption: preview.typing ? nil : Copy.needsTypingCaption,
                     value: Copy.onOff(preview.startSessions))
                line(Copy.permissionsTitle, caption: Copy.permissionsCaption, value: Copy.onOff(preview.permissions))
            }
            Text(Copy.footnote)
                .font(.caption)
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
        }
    }

    private func line(_ title: String, caption: String? = nil, requested: Bool = false, value: String) -> some View {
        GridRow(alignment: .firstTextBaseline) {
            VStack(alignment: .leading, spacing: Spacing.tight) {
                Text(title)
                    .font(.caption)
                    .foregroundStyle(requested ? Color.accentColor : Color.secondary)
                if let caption {
                    Text(caption)
                        .font(.caption2)
                        .foregroundStyle(.tertiary)
                        .fixedSize(horizontal: false, vertical: true)
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            Text(value)
                .font(.caption)
                .gridColumnAlignment(.trailing)
        }
    }
}

/// The sheet's grants box: a small title over its rows, on a card fill, left-aligned.
struct MobilePairingGrantsBox<Content: View>: View {
    let title: String
    @ViewBuilder let content: Content

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            Text(title)
                .font(.caption.weight(.semibold))
                .foregroundStyle(.secondary)
            content
        }
        .multilineTextAlignment(.leading)
        .padding(Spacing.medium)
        .frame(maxWidth: .infinity, alignment: .leading)
        .card()
    }
}
