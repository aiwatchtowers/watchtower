import Foundation
import Network
import os

/// Whether the phone has a network, and word of its changes (#3549: "Stopped" says which of the two it is).
protocol NetworkPathReading: Sendable {
    var isOffline: Bool { get }
    /// `body` runs after each change, on any thread; a later call replaces it.
    func onChange(_ body: @escaping @Sendable () -> Void)
}

/// The system's path. Watches from its making until it is let go.
final class SystemNetworkPath: NetworkPathReading {
    private struct State {
        /// Before the first answer the phone counts as online.
        var isOffline = false
        var body: (@Sendable () -> Void)?
    }

    private let monitor = NWPathMonitor()
    private let state = OSAllocatedUnfairLock(initialState: State())

    init() {
        monitor.pathUpdateHandler = { [state] path in
            let offline = path.status != .satisfied
            let body = state.withLock { state -> (@Sendable () -> Void)? in
                guard state.isOffline != offline else { return nil }
                state.isOffline = offline
                return state.body
            }
            body?()
        }
        monitor.start(queue: DispatchQueue(label: "watchtower.first-load.network-path"))
    }

    deinit {
        monitor.cancel()
    }

    var isOffline: Bool { state.withLock { $0.isOffline } }

    func onChange(_ body: @escaping @Sendable () -> Void) {
        state.withLock { $0.body = body }
    }
}
