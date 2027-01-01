import Foundation
import WatchtowerCore

/// The models of the Watchman views on screen, by session. A goal's view that moves to another session
/// (`WorkbenchesViewModel.keepWatchmanPanes`) is a new SwiftUI view there, so it finds its model here: Progress, an
/// open decision and the read goal stay as they were. Held weakly: a view that closes takes its model with it.
@MainActor
final class WatchmanOpenViews {
    private struct Open { weak var model: WatchmanSessionViewModel? }
    private var open: [Int64: Open] = [:]

    /// The model on screen for `session`, else a new one.
    func model(session: Int64, make: () -> WatchmanSessionViewModel) -> WatchmanSessionViewModel {
        if let model = open[session]?.model { return model }
        let model = make()
        open = open.filter { $0.value.model != nil }
        open[session] = Open(model: model)
        return model
    }

    /// Each open view of a key of `moved` is now the one of its value.
    func follow(_ moved: [Int64: Int64], deps: (_ session: Int64) -> WatchmanSessionViewModel.Deps) {
        open = open.followed(moved)
        for next in moved.values {
            guard let model = open[next]?.model, model.sessionID != next else { continue }
            model.move(to: next, deps: deps(next))
        }
    }
}

extension Dictionary where Key == Int64 {
    /// Each value of a key of `moved` is under the key it goes to, all at once: two sessions may change places. It takes
    /// the place of one that was there and stayed.
    func followed(_ moved: [Int64: Int64]) -> Self {
        filter { moved[$0.key] == nil }.merging(compactMap { key, value in moved[key].map { ($0, value) } }) { $1 }
    }
}
