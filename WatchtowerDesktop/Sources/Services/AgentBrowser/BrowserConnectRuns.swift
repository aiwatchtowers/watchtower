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
        /// `isSealed`: the owner does his step, whether the browser is there yet or not.
        /// `agent`: the name of who works in the browser.
        case live(token: [UInt8], isSealed: Bool, agent: String?)
        case retired, ended
    }

    private let runs = OSAllocatedUnfairLock(initialState: [Int64: State]())

    /// Makes a run live. The first token stays, and a run that is over stays over; false
    /// when `token` is not the run's. An empty token is none: nothing is kept of the call,
    /// and the run's real token is still taken after it.
    @discardableResult
    func register(_ run: Int64, token: String, agent: String? = nil) -> Bool {
        guard !token.isEmpty else { return false }
        return runs.withLock { runs in
            switch runs[run] {
            case nil:
                runs[run] = .live(token: Array(token.utf8), isSealed: false, agent: agent)
                return true
            case .live(let known, _, _): return Self.isSame(known, Array(token.utf8))
            case .retired, .ended: return false
            }
        }
    }

    /// The seal of a live run, which goes with the run's life. False for any other, of
    /// which nothing is kept.
    @discardableResult
    func setSealed(_ run: Int64, _ isSealed: Bool) -> Bool {
        runs.withLock { runs in
            guard case let .live(token, _, agent) = runs[run] else { return false }
            runs[run] = .live(token: token, isSealed: isSealed, agent: agent)
            return true
        }
    }

    func isSealed(_ run: Int64) -> Bool {
        runs.withLock { runs in
            if case .live(_, let isSealed, _) = runs[run] { isSealed } else { false }
        }
    }

    /// The name of who works for a live run; nil when none was given.
    func agent(of run: Int64) -> String? {
        runs.withLock { runs in
            if case .live(_, _, let agent) = runs[run] { agent } else { nil }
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
            if case .live(let token, _, _) = runs[run] { token } else { nil }
        }
        guard let known, let token, !token.isEmpty else { return false }
        return Self.isSame(known, Array(token.utf8))
    }

    /// Whether the run is live, for a client that was let in before.
    func isLive(_ run: Int64) -> Bool {
        runs.withLock { runs in
            if case .live = runs[run] { true } else { false }
        }
    }

    /// Whether the run was live and is over with its browser.
    func isEnded(_ run: Int64) -> Bool {
        runs.withLock { runs in
            if case .ended = runs[run] { true } else { false }
        }
    }

    /// Whether no run was ever registered.
    var isEmpty: Bool { runs.withLock(\.isEmpty) }

    /// Looks at every byte of `said`, wherever the first other one is: the time tells
    /// nothing about the token.
    private static func isSame(_ known: [UInt8], _ said: [UInt8]) -> Bool {
        guard !known.isEmpty else { return said.isEmpty }
        var difference = known.count ^ said.count
        for (index, byte) in said.enumerated() { difference |= Int(known[index % known.count] ^ byte) }
        return difference == 0
    }
}
