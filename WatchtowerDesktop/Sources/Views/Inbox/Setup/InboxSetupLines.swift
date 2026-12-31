import SwiftUI
import WatchtowerInterface

/// One line of the Inbox on the owner's attention, with an optional button:
/// the approvals above the setup, and "not set up yet" on top of the usual
/// Inbox (spec 2026-12-30-inbox-setup-mac, A).
struct InboxSetupLine: View {
    let text: String
    var button: String?
    /// Across the whole tab, edge to edge; else a plate in the setup's column.
    var isBar = false
    var onPress: () -> Void = {}

    static let notSetUp = "The Inbox is not set up yet. Say what matters to you."

    /// nil: none waits.
    static func approvals(_ count: Int) -> String? {
        switch count {
        case ..<1: nil
        case 1: "1 approval waits for you"
        default: "\(count) approvals wait for you"
        }
    }

    var body: some View {
        HStack(spacing: Spacing.medium) {
            Text(text)
                .fixedSize(horizontal: false, vertical: true)
            Spacer(minLength: 0)
            if let button {
                Button(button, action: onPress)
                    .buttonStyle(.kitSecondary)
            }
        }
        .modifier(InboxSetupPlate(isBar: isBar))
    }
}

/// The line about the Inbox's one-time clearing (quiet start, screens 8 and
/// 13): a soft card above the question, a yellow bar on top of the list.
struct InboxFreshStartLine: View {
    let notice: InboxFreshStartNotice
    /// See `InboxSetupLine.isBar`.
    var isBar = false
    /// Drawn only for a clearing that is done: one still to come stays.
    var onClose: (() -> Void)?

    var body: some View {
        HStack(alignment: .top, spacing: Spacing.medium) {
            VStack(alignment: .leading, spacing: Spacing.small) {
                if let title = notice.title {
                    Text(title).fontWeight(.semibold)
                }
                Text(notice.text)
                    .foregroundStyle(notice.title == nil ? .primary : .secondary)
                if let failure = notice.failure {
                    Text(failure).foregroundStyle(Tone.amber)
                }
            }
            .fixedSize(horizontal: false, vertical: true)
            Spacer(minLength: 0)
            if let onClose, notice.closes != nil {
                Button(action: onClose) { Image(systemName: "xmark") }
                    .buttonStyle(.kitIcon(isOn: false))
                    .help("Close")
                    .accessibilityLabel("Close")
            }
        }
        .modifier(InboxSetupPlate(isBar: isBar, isSoft: !isBar))
        .accessibilityIdentifier("inbox.freshStart")
    }
}

/// The fill of the lines above: yellow, or a card's.
private struct InboxSetupPlate: ViewModifier {
    let isBar: Bool
    var isSoft = false

    func body(content: Content) -> some View {
        let padded = content
            .padding(.horizontal, Spacing.medium)
            .padding(.vertical, Spacing.regular)
        if isSoft {
            padded.card()
        } else {
            padded.background(Tone.warning.opacity(Fill.selectedOpacity),
                              in: RoundedRectangle(cornerRadius: isBar ? 0 : Radius.row))
        }
    }
}

/// Why something did not work, or what stands in the way, in the setup's words.
struct InboxSetupNote: View {
    let text: String

    var body: some View {
        Text(text)
            .foregroundStyle(Tone.amber)
            .fixedSize(horizontal: false, vertical: true)
            .textSelection(.enabled)
    }
}

/// The clearing whose line this Mac closed, for each database: its moment, a
/// number and no text.
enum InboxFreshStartClosed {
    static func key(dbPath: String) -> String {
        "inbox.freshStartClosedAt.\(dbPath)"
    }

    /// 0 while nothing was closed.
    static func at(dbPath: String) -> Int64 {
        Int64(UserDefaults.standard.integer(forKey: key(dbPath: dbPath)))
    }

    static func close(_ at: Int64, dbPath: String) {
        UserDefaults.standard.set(at, forKey: key(dbPath: dbPath))
    }
}
