import os

/// The connect runs that may have a browser, each with the token its helper has to say.
/// Only the app's own code writes here (`BrowserHost.registerConnectRun`): no command of
/// the socket does.
///
/// A run goes one way, from live to retired to ended, or straight to ended. A number that
/// was retired or ended never becomes live again. Its token is dropped with that; it is
/// kept nowhere else, and no log or error text has it.
final class BrowserConnectRuns: Sendable {
    private enum State {
        case live(token: [UInt8])
        case retired, ended
    }

    private let runs = OSAllocatedUnfairLock(initialState: [Int64: State]())

    /// Makes a run live. One that is live already gets the newer token; one that is
    /// over stays over.
    func register(_ run: Int64, token: String) {
        runs.withLock { runs in
            switch runs[run] {
            case nil, .live: runs[run] = .live(token: Array(token.utf8))
            case .retired, .ended: break
            }
        }
    }

    /// The run is over and its browser is the owner's until he closes it.
    func retire(_ run: Int64) {
        runs.withLock { runs in
            if case .live = runs[run] { runs[run] = .retired }
        }
    }

    func end(_ run: Int64) { runs.withLock { $0[run] = .ended } }

    /// For the app's quit.
    func endAll() { runs.withLock { runs in runs = runs.mapValues { _ in .ended } } }

    /// Whether a client that says `token` speaks for a live run.
    func standing(of run: Int64, token: String?) -> Bool {
        let known: [UInt8]? = runs.withLock { runs in
            if case let .live(token) = runs[run] { token } else { nil }
        }
        guard let known, let token, !known.isEmpty else { return false }
        return Self.isSame(known, Array(token.utf8))
    }

    /// Whether the run is live, for a client that was let in before.
    func isLive(_ run: Int64) -> Bool {
        runs.withLock { runs in
            if case .live = runs[run] { true } else { false }
        }
    }

    /// Whether no run was ever registered.
    var isEmpty: Bool { runs.withLock(\.isEmpty) }

    /// Looks at every byte of `said`, wherever the first other one is: the time tells
    /// nothing about the token.
    private static func isSame(_ known: [UInt8], _ said: [UInt8]) -> Bool {
        var difference = known.count ^ said.count
        for (index, byte) in said.enumerated() { difference |= Int(known[index % known.count] ^ byte) }
        return difference == 0
    }
}
