import Foundation
import Observation
import WatchtowerCore

/// What holds the target open in the board's side panel (spec 2026-12-25-watchman-fewer-handoffs, part 3): the same
/// block the Watchman panel shows, for a task of any session, handed over or not. Go composes it (`watchman block
/// show`), so it is read again while the panel is open: a stop, an ask or an ended session changes it without a write
/// to the target.
@MainActor
@Observable
final class WorkbenchTargetHold {
    enum Shown: Equatable {
        /// Not blocked, or not known to be yet.
        case nothing
        /// It may be blocked, and Go is asked for the first time.
        case loading
        case block(WatchmanBlock)
        case unreadable

        /// The card has the panel's main button then, and Work on It does not.
        var hasMainButton: Bool {
            switch self {
            case .loading: true // it is about to come: the main button does not move
            case let .block(block): !block.buttons.isEmpty
            case .nothing, .unreadable: false
            }
        }
    }

    struct Deps {
        /// Cheap, from the database: only a task that may be blocked starts the CLI.
        let mayBeBlocked: (_ target: Int64) async -> Bool
        /// nil: nothing holds it.
        let read: (_ target: Int64) async -> Result<WatchmanBlock?, WatchmanCenter.EditProblem>
        var tick: () async -> Void = { try? await Task.sleep(for: WorkbenchTargetHold.interval) }
    }

    nonisolated static let interval: Duration = .seconds(10)

    private var target: Int64?
    private var shown = Shown.nothing
    private var asked = 0
    private var applied = 0
    /// Go answered since the target may be blocked: a later look is no loading.
    private var answered = false

    /// Another target's block never shows under this one's title.
    func shown(_ target: Int64) -> Shown { target == self.target ? shown : .nothing }

    func watch(_ target: Int64, _ deps: Deps) async {
        if self.target != target { (self.target, shown, answered) = (target, .nothing, false) }
        while !Task.isCancelled {
            await refresh(target, deps)
            guard !Task.isCancelled else { return }
            await deps.tick()
        }
    }

    /// Reads the block now; the line of a failed read, which leaves a question on screen as it is (a press names the
    /// one it means). A read that ends after a later one says nothing.
    @discardableResult
    func refresh(_ target: Int64, _ deps: Deps) async -> String? {
        asked += 1
        let mine = asked
        let mayBeBlocked = await deps.mayBeBlocked(target)
        if mayBeBlocked, !answered, shown == .nothing, self.target == target, mine == asked { shown = .loading }
        let result = mayBeBlocked ? await deps.read(target) : .success(nil)
        guard !Task.isCancelled, self.target == target, mine > applied else { return nil }
        applied = mine
        answered = mayBeBlocked
        switch result {
        case let .success(block):
            shown = block.map(Shown.block) ?? .nothing
            return nil
        case let .failure(problem):
            if shown == .nothing || shown == .loading { shown = .unreadable }
            return problem.line
        }
    }
}
