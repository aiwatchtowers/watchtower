import Foundation

/// A merge that waits for the owner (#3058): a queued `watchman_items` merge
/// with `owner_merge_since` set, on a session or target still armed. The
/// Inbox journal draws it first under Waiting for you, Home counts it.
/// `card` is Go's stored `owner_merge_card` (db.OwnerMergeCard's
/// keys); nil when it is not JSON (an older writer), drawn as the
/// placeholder card. `folder` is the checkout the merge was queued in (the
/// item's pinned folder, else the workbench's home); empty when that folder
/// row is gone. `ask` is the owner-confirm ask of a check under way.
package struct WatchmanOwnerMerge: Identifiable, Equatable, Sendable {
    package struct Card: Equatable, Sendable, Decodable {
        package let pr: Int
        package let prURL: String?
        package let base: String
        package let branch: String
        package let title: String
        package let hasCI: Bool
        package let notLandedAt: Date?
        /// The pending "Settle anyway" waits: git could not read the umbrella
        /// task's repository. Go tries again.
        package let settleHeld: Bool
        /// Why the merge is the owner's though the setting leaves it to Watchman (`WatchmanMergeReason`); "" = the setting.
        package let reason: String

        enum CodingKeys: String, CodingKey {
            case pr, base, branch, title, reason
            case prURL = "pr_url"
            case hasCI = "has_ci"
            case notLandedAt = "not_landed_at"
            case settleHeld = "settle_held"
        }

        package init(
            pr: Int,
            prURL: String?,
            base: String,
            branch: String,
            title: String,
            hasCI: Bool,
            notLandedAt: Date?,
            settleHeld: Bool = false,
            reason: String = ""
        ) {
            self.pr = pr
            self.prURL = prURL
            self.base = base
            self.branch = branch
            self.title = title
            self.hasCI = hasCI
            self.notLandedAt = notLandedAt
            self.settleHeld = settleHeld
            self.reason = reason
        }

        package init(from decoder: Decoder) throws {
            let box = try decoder.container(keyedBy: CodingKeys.self)
            pr = try box.decode(Int.self, forKey: .pr)
            prURL = try box.decodeIfPresent(String.self, forKey: .prURL)
            base = try box.decode(String.self, forKey: .base)
            branch = try box.decode(String.self, forKey: .branch)
            title = try box.decode(String.self, forKey: .title)
            hasCI = try box.decode(Bool.self, forKey: .hasCI)
            // Any stamp Go wrote means "not landed"; one that does not parse still does.
            notLandedAt = try box.decodeIfPresent(String.self, forKey: .notLandedAt)
                .flatMap { $0.isEmpty ? nil : AutomationDates.parse($0) ?? .distantPast }
            settleHeld = try box.decodeIfPresent(Bool.self, forKey: .settleHeld) ?? false
            // Only a string is a reason: another type must not cost the owner the card.
            reason = (try? box.decodeIfPresent(String.self, forKey: .reason)) ?? ""
        }

        /// The stored JSON, or nil when it does not decode.
        package static func parse(_ json: String) -> Self? {
            try? JSONDecoder().decode(Self.self, from: Data(json.utf8))
        }
    }

    package var id: Int64 { itemID }
    package let itemID: Int64
    package let sessionID: Int64
    package let targetID: Int64
    package let workbenchID: Int64
    /// The workbench's name (the scope menu's option when no recent night has it).
    package let workbenchName: String
    package let folder: String
    package let since: Date
    package let card: Card?
    package let ask: String

    package init(
        itemID: Int64,
        sessionID: Int64,
        targetID: Int64,
        workbenchID: Int64,
        folder: String,
        since: Date,
        card: Card?,
        ask: String,
        workbenchName: String = ""
    ) {
        self.itemID = itemID
        self.sessionID = sessionID
        self.targetID = targetID
        self.workbenchID = workbenchID
        self.workbenchName = workbenchName
        self.folder = folder
        self.since = since
        self.card = card
        self.ask = ask
    }
}
