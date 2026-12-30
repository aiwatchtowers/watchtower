import Foundation
import os
import WatchtowerCore

/// A listener with no socket: it records what it was given to say.
package final class FakeStreamDeckKeyListener: StreamDeckKeyListening {
    /// What the plugin reads from the socket.
    package struct Line: Decodable {
        package let id: String
        package let key: String
    }

    private struct State {
        var answers: [Data] = []
        var stops = 0
        var startError: (any Error)?
        var onRefusal: (@Sendable (StreamDeckPeerRefusal) -> Void)?
    }

    private let state = OSAllocatedUnfairLock(initialState: State())

    package init() {}

    /// The line of each start, a failed one included.
    package var answers: [Data] { state.withLock { $0.answers } }
    package var stops: Int { state.withLock { $0.stops } }
    /// Fails `start`.
    package var startError: (any Error)? {
        get { state.withLock { $0.startError } }
        set { state.withLock { $0.startError = newValue } }
    }

    package func lines() throws -> [Line] {
        try answers.map { try JSONDecoder().decode(Line.self, from: $0) }
    }

    package func start(answer: Data, onRefusal: @escaping @Sendable (StreamDeckPeerRefusal) -> Void) throws {
        state.withLock {
            $0.answers.append(answer)
            $0.onRefusal = onRefusal
        }
        if let startError { throw startError }
    }

    /// Keeps `onRefusal`: the real listener can call it once more after a stop.
    package func stop() {
        state.withLock { $0.stops += 1 }
    }

    /// A program that failed the checks, told on the caller's thread.
    package func refuse(_ reason: StreamDeckPeerRefusal) {
        state.withLock { $0.onRefusal }?(reason)
    }
}
