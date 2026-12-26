import DesignKit
import SwiftUI
import WatchtowerCore
@testable import WatchtowerDesktop

/// Needs approval's header over one agent's target proposals (spec
/// 2026-12-20-personal-target-hierarchy, "Inbox: cards and Approve all"):
/// the real `InboxApprovalGroupHeaderView` above a sample card, before a
/// press, after one with a failure, and for a group of one.
@MainActor
enum ApprovalGroupHeaderShotFixtures {
    private typealias Member = InboxApprovalGroupHeader.Member

    private static func members(_ count: Int, failed: Int = 0) -> [Member] {
        (1...count).map { Member(id: Int64($0), argsSHA256: "h\($0)", isPending: $0 > failed) }
    }

    static var shots: [DesignShot] {
        [
            shot("inbox-approval-group-header", InboxApprovalGroupHeader(
                key: "conn-a", client: "Claude Code", members: members(12)),
                 card: "Move #12 Offer letter under #40 Hiring"),
            shot("inbox-approval-group-header-outcome", InboxApprovalGroupHeader(
                key: "conn-a", client: "Claude Code", members: members(1, failed: 1),
                outcome: .init(applied: 11, failed: 1)),
                 card: "Delete #15 Old idea — its 2 sub-targets (#16, #17) move to the top level"),
            shot("inbox-approval-group-header-one", InboxApprovalGroupHeader(
                key: "conn-b", client: "", members: members(1)),
                 card: "Rename #14 \"Q1 stuff\" → \"Q1 planning\"")
        ]
    }

    private static func shot(_ name: String, _ header: InboxApprovalGroupHeader, card: String) -> DesignShot {
        DesignShot(name: name, size: NSSize(width: 640, height: 0)) {
            AnyView(
                VStack(alignment: .leading, spacing: Spacing.regular) {
                    InboxApprovalGroupHeaderView(header: header, isApproving: false) {}
                    Text(card)
                        .padding(Spacing.medium)
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .card()
                }
                .padding(Spacing.page)
                .background(Surface.detail)
            )
        }
    }
}
