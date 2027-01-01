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
        /// A sub-session covered only through the session that started it:
        /// it is taken back there.
        case viaSession(since: Date?)
    }

    /// The session above a sub-session that covers it: the nearest one that
    /// has a row of its own or is under an armed target.
    package struct Through: Equatable, Sendable {
        package let session: Int64
        /// The armed targets over that session, the oldest arming first;
        /// empty when it has a row of its own, which decides first.
        package let targets: [Int64]

        package init(session: Int64, targets: [Int64] = []) {
            self.session = session
            self.targets = targets
        }
    }

    /// How far the goal is: its criteria, and its tasks as Go counts them (`WatchmanArmingQueries`).
    package struct Progress: Equatable, Sendable {
        package let met: Int
        package let total: Int
        package let merged: Int
        package let tasks: Int
        /// The tower called the goal reached.
        package let isReached: Bool

        package init(met: Int, total: Int, merged: Int = 0, tasks: Int = 0, isReached: Bool = false) {
            self.met = met
            self.total = total
            self.merged = merged
            self.tasks = tasks
            self.isReached = isReached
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
    /// The session it is covered through, also beside a row of its own; nil
    /// for one under an armed target itself (`targets` says it all) and for a
    /// status read, which names it only when nothing nearer covers.
    package let through: Through?
    /// nil without a goal: the session keeps the look it had before goals.
    package let goal: Progress?
    /// The target whose goal that is; nil without a goal.
    package let goalTarget: Int64?
    /// The session that shows the Watchman view of the goal in place of this one, which keeps its terminal and Workchat;
    /// nil when this one shows it, and without a goal.
    package let umbrella: Int64?
    /// The workbench the session is on: a goal has one Watchman view on each. nil without a goal.
    package let workbench: Int64?

    /// Finished, with its own row kept while Watchman still has its handover
    /// or its merge: Take back is offered, the terminal and Workchat stay.
    package let isFinished: Bool

    package init(
        arming: Arming,
        ownRow: Bool = false,
        targets: [Int64] = [],
        through: Through? = nil,
        goal: Progress? = nil,
        isFinished: Bool = false,
        goalTarget: Int64? = nil,
        umbrella: Int64? = nil,
        workbench: Int64? = nil
    ) {
        self.arming = arming
        self.ownRow = ownRow
        self.targets = targets
        self.through = through
        self.goal = goal
        self.isFinished = isFinished
        self.goalTarget = goalTarget
        self.umbrella = umbrella
        self.workbench = workbench
    }

    package init(session id: Int64, in status: WatchmanStatus?) {
        guard let status, status.isArmed(session: id) else {
            self = .unarmed
            return
        }
        let entry = status.armedSessions[id]
        let since = entry?.armedAt ?? status.modeSince
        if let entry, entry.session != 0 {
            self.init(arming: .viaSession(since: since),
                      through: Through(session: entry.session, targets: entry.target == 0 ? [] : [entry.target]))
        } else if let entry, entry.target != 0 {
            self.init(arming: .viaTarget(since: since),
                      ownRow: status.armed.contains { $0.scope == .session && $0.id == id },
                      targets: [entry.target])
        } else {
            self.init(arming: .direct(since: since), ownRow: true)
        }
    }

    package var isArmed: Bool { arming != .none }

    /// The Watchman view stands in place of its terminal and Workchat: of the sessions that show one goal, exactly one.
    /// Any other session Watchman has is covered (`isArmed`) and keeps its own modes.
    package var showsWatchmanView: Bool { goal != nil && umbrella == nil }

    /// The same session, its goal's Watchman view shown by `umbrella`.
    func under(umbrella: Int64) -> Self {
        Self(arming: arming, ownRow: ownRow, targets: targets, through: through, goal: goal, isFinished: isFinished,
             goalTarget: goalTarget, umbrella: umbrella, workbench: workbench)
    }

    /// Who has the session and whether its goal stands, without how far the goal is.
    package var withoutCounts: Self {
        Self(arming: arming, ownRow: ownRow, targets: targets, through: through,
             goal: goal.map { Progress(met: 0, total: 0, isReached: $0.isReached) }, isFinished: isFinished,
             goalTarget: goalTarget, umbrella: umbrella, workbench: workbench)
    }

    /// Each session that showed a goal's Watchman view in `before` and no longer does in `now`, though it is live and
    /// still Watchman's, with the session that shows it now. One that finished, was taken back or is gone is not in it,
    /// nor is a goal that shows no view any more. A session in it may show another goal now.
    package static func movedViews(from before: [Int64: Self], to now: [Int64: Self]) -> [Int64: Int64] {
        var shown: [View: Int64] = [:]
        for (id, state) in now { if let view = state.view { shown[view] = id } }
        var moved: [Int64: Int64] = [:]
        for (id, state) in before {
            guard let view = state.view, let current = now[id], !current.isFinished,
                  let next = shown[view], next != id else { continue }
            moved[id] = next
        }
        return moved
    }

    /// One Watchman view: a goal's, on a workbench.
    private struct View: Hashable {
        let goalTarget: Int64
        let workbench: Int64?
    }

    /// The view the session shows; nil when it shows none.
    private var view: View? {
        guard showsWatchmanView, let goalTarget else { return nil }
        return View(goalTarget: goalTarget, workbench: workbench)
    }

    package var since: Date? {
        switch arming {
        case .none: nil
        case let .direct(since), let .viaTarget(since), let .viaSession(since): since
        }
    }
}
