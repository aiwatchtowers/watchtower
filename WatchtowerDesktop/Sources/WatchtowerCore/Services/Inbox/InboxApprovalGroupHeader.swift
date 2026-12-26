import Foundation
import WatchtowerInterface

/// The header over one external agent's proposals in Needs approval (spec
/// 2026-12-20-personal-target-hierarchy, "Inbox: cards and Approve all"):
/// "Targets · <client> · N changes" and, while two or more of them wait,
/// **Approve all (N)**. Go decides the group (`Card.approvalGroup`: one
/// `watchtower mcp --targets` connection); this only gathers the feed's
/// cards of it. After a press the header says "N applied, M failed" (and
/// how many still apply), and a card the press could not approve says why.
package struct InboxApprovalGroupHeader: Equatable, Sendable {
    /// One open proposal of the group, in the feed's order.
    package struct Member: Equatable, Sendable {
        package let id: Int64
        /// The digest of the args its card drew: Approve all pins each one.
        package let argsSHA256: String
        package let isPending: Bool

        package init(id: Int64, argsSHA256: String, isPending: Bool) {
            self.id = id
            self.argsSHA256 = argsSHA256
            self.isPending = isPending
        }
    }

    /// What the last Approve all of the group did.
    package struct Outcome: Equatable, Sendable {
        package let applied: Int
        package let failed: Int
        /// Rows the answer left applying (the socket's wait cap): neither
        /// applied nor failed yet; each card shows its own state.
        package let applying: Int
        /// Each failed row's reason in its own words (Go `rowError`), by
        /// proposal id; a row refused at its decision stays pending, so this
        /// is the only place its reason reaches the owner.
        package let rowErrors: [Int64: String]

        package init(applied: Int, failed: Int, applying: Int = 0, rowErrors: [Int64: String] = [:]) {
            self.applied = applied
            self.failed = failed
            self.applying = applying
            self.rowErrors = rowErrors
        }

        /// Go's counts, the rows still applying and the failed rows' reasons.
        package init(_ result: ActResult) {
            let rows = result.results ?? []
            var errors: [Int64: String] = [:]
            for row in rows where row.status == "failed" {
                if let error = row.error, !error.isEmpty { errors[row.id] = error }
            }
            self.init(applied: result.applied ?? 0, failed: result.failed ?? 0,
                      applying: rows.filter { $0.status == "applying" }.count, rowErrors: errors)
        }
    }

    /// The agent's connection id (`ApprovalGroup.key`).
    package let key: String
    /// The MCP client's name, display only; "" when it sent none.
    package let client: String
    package let members: [Member]
    package var outcome: Outcome?

    package init(key: String, client: String, members: [Member], outcome: Outcome? = nil) {
        self.key = key
        self.client = client
        self.members = members
        self.outcome = outcome
    }

    /// "Targets · Claude Code · 3 changes", or "Targets · 3 changes" without a client name.
    package var title: String {
        let count = members.count == 1 ? "1 change" : "\(members.count) changes"
        return client.isEmpty ? "Targets · \(count)" : "Targets · \(client) · \(count)"
    }

    /// The proposals Approve all sends: the pending ones (a failed one keeps its own Retry).
    package var pending: [Member] { members.filter(\.isPending) }

    /// A group of one has its card's own Approve only.
    package var showsApproveAll: Bool { pending.count >= 2 }

    package var approveAllLabel: String { "Approve all (\(pending.count))" }

    /// "3 applied, 1 failed" after a press — ", 2 still applying" when the
    /// answer came before every row was done; nil before one.
    package var outcomeLine: String? {
        outcome.map { outcome in
            let line = "\(outcome.applied) applied, \(outcome.failed) failed"
            return outcome.applying > 0 ? line + ", \(outcome.applying) still applying" : line
        }
    }

    /// Why the last Approve all did not apply proposal `id` while its card
    /// still waits on an Approve (refused at its decision: its args changed,
    /// its target is gone); nil otherwise — a row that failed while applying
    /// shows its own error and Retry on its card.
    package func rowError(for id: Int64) -> String? {
        guard members.contains(where: { $0.id == id && $0.isPending }) else { return nil }
        return outcome?.rowErrors[id]
    }

    /// The `approve_all` items: every pending proposal with the digest its card drew.
    package var items: [ApproveAllItem] {
        pending.map { ApproveAllItem(id: $0.id, argsSHA256: $0.argsSHA256) }
    }

    /// The header of the group proposal `actionID` belongs to in `feed`;
    /// nil when its card carries no group.
    package static func header(for actionID: Int64, feed: Feed) -> Self? {
        guard let group = feed.cards.first(where: { Self.actionID(of: $0) == actionID })?.approvalGroup else {
            return nil
        }
        return header(key: group.key, client: group.client, feed: feed)
    }

    /// The group `key`'s header from `feed`'s cards; nil when no card of it is there.
    package static func header(key: String, client: String, feed: Feed) -> Self? {
        let members: [Member] = feed.cards.compactMap { card in
            guard card.approvalGroup?.key == key, let id = actionID(of: card), let approval = card.approval else {
                return nil
            }
            return Member(id: id, argsSHA256: approval.argsSHA256, isPending: approval.status == "pending")
        }
        return members.isEmpty ? nil : Self(key: key, client: client, members: members)
    }

    /// Whether an Approve all pressed while group `key` held the cards
    /// `seen` (the pending ones it sent and any failed one it did not) still
    /// speaks for the group in `feed`: the group is there and holds no
    /// proposal newer than the press. Gone (every proposal settled) or grown
    /// (a newer proposal of the agent), its "N applied, M failed" is about
    /// another group than the one shown.
    package static func outcomeHolds(key: String, seen: Set<Int64>, feed: Feed) -> Bool {
        let ids = Set(feed.cards.compactMap { $0.approvalGroup?.key == key ? actionID(of: $0) : nil })
        return !ids.isEmpty && ids.isSubset(of: seen)
    }

    /// A proposal card's `agent_actions` id: the recipe's card names it in
    /// `approval.actionID`, a native card is `a<id>`.
    private static func actionID(of card: Card) -> Int64? {
        if let id = card.approval?.actionID, id > 0 { return id }
        guard card.id.first == "a" else { return nil }
        return Int64(card.id.dropFirst())
    }
}
