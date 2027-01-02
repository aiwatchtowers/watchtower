import Foundation
import GRDB

/// A route's way to a legacy list's row that is not listed as it stands: in
/// the closed Older fold, or merged into another idea.
extension ActionStripViewModel {
    /// Opens the Older fold when it holds `item`, so a route to an old
    /// track or idea finds its row.
    func openOlder(for item: InboxSelection) {
        guard !isListed(item), let legacyList, let towerFeed else { return }
        let open = InboxTowerEntries.sections(
            legacyList, feed: towerFeed, records: feed, now: clock(), calendar: .current, showsStopped: false, showsOlder: true)
        if open.contains(where: { $0.items.contains { $0.id == item } }) { showsOlder = true }
    }

    /// The listed idea a merged one ended up in (merges can chain), or nil.
    func mergeTarget(of id: Int) async -> Int? {
        do {
            let ids = try await dbPool.read { db -> [Int] in
                var chain: [Int] = []
                var next = try IdeaQueries.fetchOne(db, id: id)?.mergedIntoID
                while let current = next, chain.count < Self.mergeHops, !chain.contains(current) {
                    chain.append(current)
                    next = try IdeaQueries.fetchOne(db, id: current)?.mergedIntoID
                }
                return chain
            }
            return ids.first { id in
                openOlder(for: .idea(id))
                return isListed(.idea(id))
            }
        } catch {
            lastError = error.localizedDescription
            return nil
        }
    }

    private static let mergeHops = 8
}
