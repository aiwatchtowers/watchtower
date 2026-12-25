import Foundation
import os
import WatchtowerCore

/// An in-memory keychain with seams for its failures.
package final class FakeStreamDeckKeychain: StreamDeckKeychain {
    private struct State {
        var items: [String: Data] = [:]
        var addCount = 0
        var stored: [Data] = []
        var onAdd: (@Sendable () throws -> Void)?
        var onDelete: (@Sendable () throws -> Void)?
        var readResult: Result<Data?, StreamDeckKeyError>?
    }

    private let state = OSAllocatedUnfairLock(initialState: State())

    package init() {}

    package var items: [String: Data] { state.withLock { $0.items } }
    package var addCount: Int { state.withLock { $0.addCount } }
    /// Every value an `add` stored, a later deleted one included.
    package var stored: [Data] { state.withLock { $0.stored } }
    /// Runs first in `add` / `delete`; a throw fails the call.
    package var onAdd: (@Sendable () throws -> Void)? {
        get { state.withLock { $0.onAdd } }
        set { state.withLock { $0.onAdd = newValue } }
    }
    package var onDelete: (@Sendable () throws -> Void)? {
        get { state.withLock { $0.onDelete } }
        set { state.withLock { $0.onDelete = newValue } }
    }
    /// Replaces what `read` finds.
    package var readResult: Result<Data?, StreamDeckKeyError>? {
        get { state.withLock { $0.readResult } }
        set { state.withLock { $0.readResult = newValue } }
    }

    package func add(_ value: Data, account: String) throws {
        state.withLock { $0.addCount += 1 }
        try onAdd?()
        state.withLock {
            $0.items[account] = value
            $0.stored.append(value)
        }
    }

    package func read(account: String) throws -> Data? {
        if let readResult { return try readResult.get() }
        return state.withLock { $0.items[account] }
    }

    package func delete(account: String) throws {
        try onDelete?()
        state.withLock { $0.items[account] = nil }
    }
}
