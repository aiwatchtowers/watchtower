import Foundation
import WatchtowerInterface

/// An Approve all's outcome as its group's header shows it, with the
/// group's cards at the press.
package struct ApproveAllShown: Equatable, Sendable {
    package let outcome: InboxApprovalGroupHeader.Outcome
    package let seen: Set<Int64>
}

/// Approve all per agent group (`InboxApprovalGroupHeader.key`): the presses
/// under way and the outcomes the headers show.
package struct ApproveAllState: Equatable, Sendable {
    package var running: Set<String> = []
    package var shown: [String: ApproveAllShown] = [:]
}

extension ActionStripViewModel {
    /// The notice of a waiting button whose approval card the list does not show.
    nonisolated static func proposalNotListed(_ id: Int64) -> String {
        "The approval for this task (#\(id)) isn't in the Inbox list yet."
    }

    /// The header over the agent group proposal `actionID` belongs to, with
    /// its last Approve all's outcome; nil when it is in no group.
    package func approvalGroupHeader(for actionID: Int64) -> InboxApprovalGroupHeader? {
        guard let towerFeed, var header = InboxApprovalGroupHeader.header(for: actionID, feed: towerFeed) else {
            return nil
        }
        header.outcome = approveAllState.shown[header.key]?.outcome
        return header
    }

    /// **Approve all (N)**: one `approve_all` of the group's pending
    /// proposals, each pinned to the args its card drew; Go applies them
    /// oldest first. The header then says "N applied, M failed"; a failed
    /// proposal keeps its own Retry and Reject. A refused press says why in
    /// the Inbox's line.
    package func approveAll(_ header: InboxApprovalGroupHeader) async {
        guard header.showsApproveAll, !approveAllState.running.contains(header.key),
              let first = header.pending.first else { return }
        guard let towerWrites else {
            lastError = TowerText.daemonDown
            return
        }
        approveAllState.running.insert(header.key)
        let items = header.items
        let outcome = await towerWrites.approveAll(target: "a\(first.id)", items: items)
        approveAllState.running.remove(header.key)
        if case let .answered(result) = outcome {
            // Every card of the group at the press (a failed one it did not
            // send included): only a proposal newer than the press voids the line.
            approveAllState.shown[header.key] = ApproveAllShown(
                outcome: InboxApprovalGroupHeader.Outcome(result), seen: Set(header.members.map(\.id)))
        }
        await refresh()
        // After the read: `refresh` clears the Inbox's line on entry.
        if case let .failed(sentence) = outcome { lastError = sentence }
    }

    /// An outcome stays until a feed read shows its group gone or holding a
    /// proposal newer than the press (`InboxApprovalGroupHeader.outcomeHolds`).
    func dropSettledApproveAll(_ feed: Feed) {
        for (key, shown) in approveAllState.shown
        where !InboxApprovalGroupHeader.outcomeHolds(key: key, seen: shown.seen, feed: feed) {
            approveAllState.shown[key] = nil
        }
    }
}
