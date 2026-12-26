import DesignKit
import SwiftUI
import WatchtowerCore

/// What holds the board's open target, right under its title and status: the Watchman panel's card on the same desk,
/// so a press goes on wherever the owner looks at it next.
struct WorkbenchTargetHoldView: View {
    let shown: WorkbenchTargetHold.Shown
    let target: Int64
    let desk: WatchmanBlockDesk
    let links: WatchmanBlockLinks
    @Environment(\.calendar) private var calendar

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            switch shown {
            case .nothing:
                EmptyView()
            case .loading:
                WatchmanBlockCard(card: .init(block: Self.placeholder, target: 0), desk: desk, links: .init())
                    .redacted(reason: .placeholder)
                    .disabled(true)
                    .accessibilityElement(children: .ignore)
                    .accessibilityLabel("Loading")
            case let .block(block):
                WatchmanBlockCard(card: .init(block: block, target: target), desk: desk, links: links, calendar: calendar,
                                  showsDetails: block == .unread)
                    .id(target)
            case .unreadable:
                Text(WatchmanSessionCopy.blockUnreadable).font(.callout).foregroundStyle(.secondary)
            }
            if let notice { WatchmanBlockNotice(notice: notice) }
        }
    }

    /// As high as the usual card, so that nothing under it jumps when that comes.
    private static let placeholder = WatchmanBlock(row: 4, lines: ["What this task waits for"], buttons: [.done, .cant],
                                                   agentWords: "-")

    private var notice: WatchmanBlockDesk.Notice? {
        if case .block = shown { return desk.notice(task: target, isHeld: true) }
        return desk.notice(task: target)
    }
}
