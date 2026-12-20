import Foundation
import GRDB
import os
import WatchtowerInterface
import WatchtowerSync

private let notificationSettingsLogger = Logger(subsystem: "WatchtowerKit", category: "NotificationSettingsReader")

/// Reads `notification_settings-tower` (the `notifications.get` result the hub publishes) from the replica for
/// `NotificationSettingsModel.apply(record:)`. The current record comes at once, each later one as it lands; no record
/// reads nil. A record that does not open or decode delivers nothing, so the screen keeps the last one it had; that,
/// and an observation that fails, goes to `report` (the log), never silently.
@MainActor
public final class NotificationSettingsReader {
    private let store: ReplicaStore
    private let report: @Sendable (String) -> Void

    public init(store: ReplicaStore, report: (@Sendable (String) -> Void)? = nil) {
        self.store = store
        self.report = report ?? { notificationSettingsLogger.error("\($0, privacy: .public)") }
    }

    /// Calls `onChange` with the current record, then with each later one, until the returned token is released.
    public func observe(onChange: @escaping @MainActor (NotificationsState?) -> Void) -> AnyObject {
        let (store, report) = (store, report)
        let observation = ValueObservation.tracking(regions: [ReplicaStore.kindVersionsRegion]) { db -> Read in
            do {
                return try Self.read(from: db, store: store)
            } catch {
                report("notification_settings does not read: \(error)")
                return .unreadable
            }
        }
        .removeDuplicates()
        let cancellable = observation.start(
            in: store.reader, scheduling: .immediate,
            onError: { report("watching notification_settings stopped: \($0)") },
            onChange: { read in
                if case let .record(state) = read { onChange(state) }
            }
        )
        return Token(cancellable)
    }

    /// The record from an ALREADY-OPEN database. The hub publishes one record; a second one would be a newer hub's,
    /// so the first that decodes wins.
    nonisolated static func read(from db: Database, store: ReplicaStore) throws -> Read {
        let payloads = try store.payloads(of: .notificationSettings, from: db)
        for payload in payloads {
            if let state = try? decode(payload) { return .record(state) }
        }
        // `payloads` skips a record that does not open: one that is there but unreadable is not "no record".
        if payloads.isEmpty, try store.recordSeqs(of: .notificationSettings, from: db).isEmpty { return .record(nil) }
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
