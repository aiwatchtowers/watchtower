import Foundation
import GRDB

/// The hub's word on the first load of one link (#3549), from its heartbeat copy in this phone's mailbox
/// (`first_load`): how many records to expect and whether the data zone is filled.
public struct FirstLoadHint: Codable, Equatable, Sendable {
    /// The nonce of the link the hint is for; a copy left from an earlier link carries another one.
    public let link: String
    /// The key epoch the fill is sealed under.
    public let epoch: UInt32
    /// The zone is filled.
    public let ready: Bool
    /// Records to expect by `SliceKind` raw value; nil while the hub has no count.
    public let kinds: [String: Int]?
    /// The kinds `ready` did not wait for; nil when there are none.
    public let missing: [String]?

    public init(link: String, epoch: UInt32, ready: Bool, kinds: [String: Int]?, missing: [String]?) {
        self.link = link
        self.epoch = epoch
        self.ready = ready
        self.kinds = kinds
        self.missing = missing
    }

    /// This hint with `earlier`'s count when it carries none.
    fileprivate func keepingCount(of earlier: Self) -> Self {
        Self(link: link, epoch: epoch, ready: ready, kinds: kinds ?? earlier.kinds, missing: missing)
    }
}

/// The phone's mark of a first load that has not ended (#3549). It brings the screen or the strip back after a restart.
public struct FirstLoadMark: Codable, Equatable, Sendable {
    /// The nonce of the link the load belongs to.
    public let link: String
    /// The epoch of the first hint of this link, set once; nil = none yet. Rows sealed before it are an earlier link's.
    public var sinceEpoch: UInt32?
    /// The highest percent shown, 0...99.
    public var percent: Int
    /// The owner tapped Open now.
    public var openedEarly: Bool

    public init(link: String, sinceEpoch: UInt32?, percent: Int, openedEarly: Bool) {
        self.link = link
        self.sinceEpoch = sinceEpoch
        self.percent = percent
        self.openedEarly = openedEarly
    }
}

/// A pending first load as the replica held it at one moment (`firstLoadSnapshot`).
public struct FirstLoadSnapshot: Equatable, Sendable {
    public let mark: FirstLoadMark
    /// The hint of the mark's link.
    public let hint: FirstLoadHint?
    /// Stored records by kind, of those sealed at the mark's `sinceEpoch` or later (all while it is nil).
    public let counts: [String: Int]
}

/// The first load's mark and hint, one JSON value each in `replica_meta`. Every change reads and writes in one write
/// transaction, so concurrent writers never work from an old value.
///
/// Writers of the mark: a link (`beginFirstLoad`, the only one that creates it), the shown percent, Open now, the first
/// hint (`sinceEpoch`) and the end (`endFirstLoad`). Removal wins: a late percent, flag or hint never brings it back.
/// Writers of the hint: `RelayFeed`'s mid-pull peek and fetch end, both on the feed's actor (`noteFirstLoadHint`). A
/// route change drops it (`changeRoute`) and keeps the mark.
extension ReplicaStore {
    private static let firstLoadMarkKey = "first_load_mark"
    static let firstLoadHintKey = "first_load_hint"

    /// Marks the first load of `link` as pending. The same link keeps its mark; another link replaces it and drops a
    /// hint of any other link. A hint of this link that came first (the fetch that brings the keys may route it) stays.
    public func beginFirstLoad(link: String) throws {
        try writer.write { db in
            if let mark = try firstLoadMark(from: db), mark.link == link { return }
            let hint = try storedFirstLoadHint(from: db)
            if hint?.link != link { try Self.deleteMeta(db, Self.firstLoadHintKey) }
            let sinceEpoch = hint?.link == link ? hint?.epoch : nil
            try Self.setFirstLoadMark(FirstLoadMark(link: link, sinceEpoch: sinceEpoch, percent: 0, openedEarly: false), in: db)
        }
    }

    /// The pending first load; nil when none is.
    public func firstLoadMark() throws -> FirstLoadMark? {
        try writer.read { db in try firstLoadMark(from: db) }
    }

    /// Keeps the highest percent shown, at most 99: only the end of the load is 100. Nothing without a mark of `link`.
    public func raiseFirstLoadPercent(_ percent: Int, link: String) throws {
        try updateFirstLoadMark(link: link) { $0.percent = max($0.percent, min(max(percent, 0), 99)) }
    }

    /// The owner tapped Open now. Nothing without a mark of `link`.
    public func noteFirstLoadOpenedEarly(link: String) throws {
        try updateFirstLoadMark(link: link) { $0.openedEarly = true }
    }

    /// The first load is over, or its link is.
    public func endFirstLoad() throws {
        try writer.write { db in try Self.deleteMeta(db, Self.firstLoadMarkKey) }
    }

    /// The hub's latest word on the first load of `link`; nil when there is none or it is for another link.
    public func firstLoadHint(link: String) throws -> FirstLoadHint? {
        try writer.read { db in try firstLoadHint(link: link, from: db) }
    }

    /// The mark, its hint and its counts from one read; nil without a mark. The first hint and the mark's `sinceEpoch`
    /// commit together, so separate reads could count an earlier link's rows against the new hint's total.
    public func firstLoadSnapshot() throws -> FirstLoadSnapshot? {
        try writer.read { db in
            guard let mark = try firstLoadMark(from: db) else { return nil }
            return FirstLoadSnapshot(
                mark: mark, hint: try firstLoadHint(link: mark.link, from: db),
                counts: try Self.sliceCounts(sinceEpoch: mark.sinceEpoch ?? 0, in: db))
        }
    }

    /// Stores a hint read from the mailbox. With a mark, a hint of another link is ignored; with none, it is kept for
    /// the mark to come. Who wins for one link: the higher epoch, whole (the hub fills the zone again after a
    /// rotation). Within an epoch `ready` is final, so a not-ready copy (an older one, or a restarted hub's) is ignored
    /// whole and cannot empty `missing`; otherwise the later read wins, and one with no count keeps the stored count.
    func noteFirstLoadHint(_ hint: FirstLoadHint) throws {
        try writer.write { db in
            var mark = try firstLoadMark(from: db)
            if let mark, mark.link != hint.link { return }
            let stored = try storedFirstLoadHint(from: db)
            var accepted = hint
            if let stored, stored.link == hint.link {
                if hint.epoch < stored.epoch { return }
                if hint.epoch == stored.epoch {
                    if stored.ready, !hint.ready { return }
                    accepted = hint.keepingCount(of: stored)
                }
            }
            if accepted != stored { try Self.setMeta(db, Self.firstLoadHintKey, Self.json(accepted)) }
            if mark != nil, mark?.sinceEpoch == nil {
                mark?.sinceEpoch = hint.epoch
                if let mark { try Self.setFirstLoadMark(mark, in: db) }
            }
        }
    }

    /// Stored records by kind, of those sealed at `sinceEpoch` or later (0 = all). A record not opened yet has no kind
    /// and is left out.
    public func sliceCounts(sinceEpoch: UInt32) throws -> [String: Int] {
        try writer.read { db in try Self.sliceCounts(sinceEpoch: sinceEpoch, in: db) }
    }

    private static func sliceCounts(sinceEpoch: UInt32, in db: Database) throws -> [String: Int] {
        let rows = try Row.fetchAll(
            db,
            sql: "SELECT kind, COUNT(*) AS n FROM slice_records WHERE kind IS NOT NULL AND epoch >= ? GROUP BY kind",
            arguments: [Int64(sinceEpoch)])
        return rows.reduce(into: [:]) { counts, row in counts[row["kind"]] = row["n"] }
    }

    private func updateFirstLoadMark(link: String, _ change: (inout FirstLoadMark) -> Void) throws {
        try writer.write { db in
            guard let stored = try firstLoadMark(from: db), stored.link == link else { return }
            var mark = stored
            change(&mark)
            if mark != stored { try Self.setFirstLoadMark(mark, in: db) }
        }
    }

    private func firstLoadMark(from db: Database) throws -> FirstLoadMark? {
        try decodedMeta(FirstLoadMark.self, key: Self.firstLoadMarkKey, from: db)
    }

    private func firstLoadHint(link: String, from db: Database) throws -> FirstLoadHint? {
        let hint = try storedFirstLoadHint(from: db)
        return hint?.link == link ? hint : nil
    }

    private func storedFirstLoadHint(from db: Database) throws -> FirstLoadHint? {
        try decodedMeta(FirstLoadHint.self, key: Self.firstLoadHintKey, from: db)
    }

    /// nil when absent; an unreadable value is logged and reads as absent too, so the next link or hint writes over it.
    private func decodedMeta<T: Decodable>(_ type: T.Type, key: String, from db: Database) throws -> T? {
        guard let raw = try Self.meta(db, key) else { return nil }
        do {
            return try JSONDecoder().decode(type, from: Data(raw.utf8))
        } catch {
            logger.warning("unreadable \(key, privacy: .public) ignored: \(String(describing: error), privacy: .public)")
            return nil
        }
    }

    private static func setFirstLoadMark(_ mark: FirstLoadMark, in db: Database) throws {
        try setMeta(db, firstLoadMarkKey, json(mark))
    }

    private static func json(_ value: some Encodable) throws -> String {
        guard let json = String(bytes: try JSONEncoder().encode(value), encoding: .utf8) else {
            // JSONEncoder always emits valid UTF-8.
            throw EncodingError.invalidValue(value, .init(codingPath: [], debugDescription: "not UTF-8"))
        }
        return json
    }
}
