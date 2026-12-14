import Foundation

/// How one session stands with Watchman (spec 2026-12-09-watchman-mode §4),
/// read from the database (`WatchmanArmingQueries`), or from a status read
/// while the database was not read yet.
package struct WatchmanArmedState: Equatable, Sendable {
    package enum Arming: Equatable, Sendable {
        case none
        /// Handed over itself.
        case direct(since: Date?)
        /// Under an armed target, whatever its own row says: without that
        /// row it is taken back on the target only.
        case viaTarget(since: Date?)
    }

    /// How many of the goal's criteria are met.
    package struct Progress: Equatable, Sendable {
        package let met: Int
        package let total: Int

        package init(met: Int, total: Int) {
            self.met = met
            self.total = total
        }
    }

    package static let unarmed = Self(arming: .none)

    package let arming: Arming
    /// The session has an arming row of its own: Take back is offered.
    package let ownRow: Bool
    /// Every armed target that covers it, the oldest arming first (its time
    /// is `since`): each one keeps the session Watchman's by itself. A status
    /// names only the oldest.
    package let targets: [Int64]
    /// nil without a goal: the session keeps the look it had before goals.
    package let goal: Progress?

    /// Finished, with its own row kept while Watchman still has its handover
    /// or its merge: Take back is offered, the terminal and Workchat stay.
    package let isFinished: Bool

    package init(
        arming: Arming, ownRow: Bool = false, targets: [Int64] = [], goal: Progress? = nil, isFinished: Bool = false
    ) {
        self.arming = arming
        self.ownRow = ownRow
        self.targets = targets
        self.goal = goal
        self.isFinished = isFinished
    }

    package init(session id: Int64, in status: WatchmanStatus?) {
        guard let status, status.isArmed(session: id) else {
            self = .unarmed
            return
        }
        let entry = status.armedSessions[id]
        let since = entry?.armedAt ?? status.modeSince
        if let entry, entry.target != 0 {
            self.init(arming: .viaTarget(since: since),
                      ownRow: status.armed.contains { $0.scope == .session && $0.id == id },
                      targets: [entry.target])
        } else {
            self.init(arming: .direct(since: since), ownRow: true)
        }
    }

    package var isArmed: Bool { arming != .none }

    package var since: Date? {
        switch arming {
        case .none: nil
        case let .direct(since), let .viaTarget(since): since
        }
    }
}
