import Foundation
import os
import WatchtowerCore

/// A keychain that only records what is deleted, with a seam for a failure.
package final class FakeStreamDeckKeychain: StreamDeckKeychain {
    private struct State {
        var deleted: [String] = []
        var onDelete: (@Sendable () throws -> Void)?
    }

    private let state = OSAllocatedUnfairLock(initialState: State())

    package init() {}

    /// Every account `delete` was asked for, a failed one included.
    package var deleted: [String] { state.withLock { $0.deleted } }
    /// Runs in `delete`; a throw fails the call.
    package var onDelete: (@Sendable () throws -> Void)? {
        get { state.withLock { $0.onDelete } }
        set { state.withLock { $0.onDelete = newValue } }
    }

    package func delete(account: String) throws {
        state.withLock { $0.deleted.append(account) }
        try onDelete?()
    }
}
