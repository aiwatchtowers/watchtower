import Foundation
import GRDB
import os
import WatchtowerInterface
import WatchtowerSync

private let notificationSettingsLogger = Logger(subsystem: "WatchtowerKit", category: "NotificationSettingsReader")

/// Reads `notification_settings-tower` (the `notifications.get` result the hub publishes) from the replica for
/// `NotificationSettingsModel.apply(record:)`. The current record comes at once, each later one as it lands; no record
/// reads nil. A record that does not open or decode delivers nothing, so the screen keeps the last one it had; that,
/// and an observation that fails, goes to `report` (the log), never silently, and once while the failure stays the same.
@MainActor
public final class NotificationSettingsReader {
    private let store: ReplicaStore
    private let report: @Sendable (String) -> Void

    public init(store: ReplicaStore, report: (@Sendable (String) -> Void)? = nil) {
        self.store = store
        self.report = report ?? { notificationSettingsLogger.error("\($0, privacy: .public)") }
    }

    /// Calls `onChange` with the current record, then with each later one, until the returned token is released. An
    /// observation that fails stops for good: it is reported, then `onError` tells the caller, which may start a new one.
    public func observe(
        onError: @escaping @MainActor () -> Void = {},
        onChange: @escaping @MainActor (NotificationsState?) -> Void
    ) -> AnyObject {
        let (store, report) = (store, report)
        let failures = FailureLog(report: report)
        let observation = ValueObservation.tracking(regions: [ReplicaStore.kindVersionsRegion]) { db -> Read in
            let read: Read
            do {
                read = try Self.read(from: db, store: store, report: failures.report)
            } catch {
                failures.report("notification_settings does not read: \(error)")
                return .unreadable
            }
            if read != .unreadable { failures.clear() }
            return read
        }
        .removeDuplicates()
        let cancellable = observation.start(
            in: store.reader, scheduling: .immediate,
            onError: { error in
                report("watching notification_settings stopped: \(error)")
                MainActor.assumeIsolated { onError() }
            },
            onChange: { read in
                if case let .record(state) = read { onChange(state) }
            }
        )
        return Token(cancellable)
    }

    /// The record from an ALREADY-OPEN database. The hub publishes one record; a second one would be a newer hub's,
    /// so the first that decodes wins.
    /// A record that does not decode goes to `report`, once per read (`observe` drops repeats).
    nonisolated static func read(
        from db: Database, store: ReplicaStore, report: @Sendable (String) -> Void
    ) throws -> Read {
        let payloads = try store.payloads(of: .notificationSettings, from: db)
        var failures: [Error] = []
        for payload in payloads {
            do {
                return .record(try decode(payload))
            } catch {
                failures.append(error)
            }
        }
        if let first = failures.first {
            report("notification_settings does not decode: \(Self.code(first))")
            return .unreadable
        }
        // `payloads` skips a record that does not open: one that is there but unreadable is not "no record".
        if payloads.isEmpty, try store.recordSeqs(of: .notificationSettings, from: db).isEmpty { return .record(nil) }
        report("notification_settings does not open")
        return .unreadable
    }

    /// Decodes the record's payload. `phone_limited_to_agents` and `linked_phones` are read if present (false and 0
    /// when not), so a record from a hub that predates them still reads.
    nonisolated public static func decode(_ payload: Data) throws -> NotificationsState {
        let wire = try JSONDecoder().decode(Wire.self, from: payload)
        return NotificationsState(
            categories: wire.categories ?? [], kinds: wire.kinds ?? [], settings: wire.settings,
            linkedPhones: wire.linkedPhones ?? 0, phoneLimitedToAgents: wire.phoneLimitedToAgents ?? false)
    }

    /// Where the decode failed, by key path only: a DecodingError's description could quote the payload.
    nonisolated static func code(_ error: Error) -> String {
        let context: DecodingError.Context
        switch error as? DecodingError {
        case let .typeMismatch(_, ctx), let .valueNotFound(_, ctx), let .dataCorrupted(ctx): context = ctx
        case let .keyNotFound(key, ctx): return "key not found: \((ctx.codingPath + [key]).map(\.stringValue).joined(separator: "."))"
        default: return "unexpected"
        }
        let path = context.codingPath.map(\.stringValue).joined(separator: ".")
        return path.isEmpty ? "data corrupted" : "bad value at \(path)"
    }

    /// The fetch runs at every replica change, so one that keeps failing the same way would log once per change:
    /// a line goes out only when it differs from the last one, and a good read makes the next failure log again.
    private final class FailureLog: Sendable {
        private let last = OSAllocatedUnfairLock<String?>(initialState: nil)
        private let sink: @Sendable (String) -> Void

        init(report: @escaping @Sendable (String) -> Void) {
            sink = report
        }

        @Sendable func report(_ line: String) {
            let fresh = last.withLock { last in
                defer { last = line }
                return last != line
            }
            if fresh { sink(line) }
        }

        func clear() {
            last.withLock { $0 = nil }
        }
    }

    enum Read: Equatable {
        case record(NotificationsState?)
        case unreadable
    }

    private struct Wire: Decodable {
        let categories: [NotificationCategory]?
        let kinds: [NotificationKindState]?
        let settings: NotificationSettings
        let linkedPhones: Int?
        let phoneLimitedToAgents: Bool? // swiftlint:disable:this discouraged_optional_boolean

        enum CodingKeys: String, CodingKey {
            case categories, kinds, settings
            case linkedPhones = "linked_phones"
            case phoneLimitedToAgents = "phone_limited_to_agents"
        }
    }

    /// Releasing it stops the observation.
    private final class Token {
        let cancellable: AnyDatabaseCancellable

        init(_ cancellable: AnyDatabaseCancellable) {
            self.cancellable = cancellable
        }
    }
}
