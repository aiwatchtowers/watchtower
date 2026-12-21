import Foundation
import GRDB
import os
import WatchtowerSync

/// `orchestrator_setup-<workbench id>` as the Project setup page shows it (orchestrator spec §5, D14): the
/// workflow parts the phone only reads, and whether the hub cut the record to fit (`limits_truncated`). Its
/// Watchman part is `WatchmanSetup`'s, read by `WatchmanSettingsCenter` through `OrchestratorSetupReader`.
public struct OrchestratorSetup: Equatable, Sendable {
    public struct Column: Equatable, Sendable, Identifiable {
        public let id: Int64
        public let title: String
        public let status: String
        public let description: String

        public init(id: Int64, title: String, status: String, description: String = "") {
            self.id = id
            self.title = title
            self.status = status
            self.description = description
        }
    }

    public let workbenchID: Int64
    /// The session instructions; "" = none.
    public let instructions: String
    /// The target procedure; "" = none.
    public let procedure: String
    public let columns: [Column]
    /// The hub dropped part of the record (the limits list, the longest texts) to fit it.
    public let limitsTruncated: Bool

    public init(
        workbenchID: Int64, instructions: String, procedure: String, columns: [Column], limitsTruncated: Bool = false
    ) {
        self.workbenchID = workbenchID
        self.instructions = instructions
        self.procedure = procedure
        self.columns = columns
        self.limitsTruncated = limitsTruncated
    }

    /// Nil for a missing or unreadable record.
    public static func decode(_ payload: Data?) -> Self? {
        guard let payload, let wire = try? JSONDecoder().decode(Wire.self, from: payload) else { return nil }
        return Self(
            workbenchID: wire.workbenchID, instructions: wire.instructions ?? "", procedure: wire.procedure ?? "",
            columns: (wire.columns ?? []).map {
                Column(id: $0.id, title: $0.title ?? "", status: $0.status ?? "", description: $0.description ?? "")
            },
            limitsTruncated: wire.limitsTruncated ?? false
        )
    }

    private struct Wire: Decodable {
        let workbenchID: Int64
        let instructions: String?
        let procedure: String?
        let columns: [WireColumn]?
        let limitsTruncated: Bool? // swiftlint:disable:this discouraged_optional_boolean

        enum CodingKeys: String, CodingKey {
            case workbenchID = "workbench_id"
            case instructions, procedure, columns
            case limitsTruncated = "limits_truncated"
        }
    }

    private struct WireColumn: Decodable {
        let id: Int64
        let title: String?
        let status: String?
        let description: String?
    }
}

private let setupReaderLogger = Logger(subsystem: "WatchtowerKit", category: "OrchestratorSetupReader")

/// Reads `orchestrator_setup-<workbench id>` from the replica for `WatchmanSettingsCenter` (its `reading`). The
/// current record comes at once, each later one as it lands; a record that does not open (the phone locked, a
/// garbled envelope) delivers nothing, so the screen keeps the last one it had; that, and an observation that
/// fails, goes to `report` (the log), never silently.
@MainActor
public final class OrchestratorSetupReader: WatchmanSetupReading {
    private let store: ReplicaStore
    private let report: @Sendable (String) -> Void

    public init(store: ReplicaStore, report: (@Sendable (String) -> Void)? = nil) {
        self.store = store
        self.report = report ?? { setupReaderLogger.error("\($0, privacy: .public)") }
    }

    public func observeSetup(workbenchID: Int64, onChange: @escaping @MainActor (Data?) -> Void) -> AnyObject {
        observe(.orchestratorSetup, workbenchID: workbenchID, onChange: onChange)
    }

    /// Either orchestrator record of a workbench (`orchestrator_setup`, `orchestrator_feed`) (`<kind>-<workbench id>`), the same way.
    public func observe(
        _ kind: SliceKind, workbenchID: Int64, onChange: @escaping @MainActor (Data?) -> Void
    ) -> AnyObject {
        let (store, report) = (store, report)
        let name = kind.recordName(id: String(workbenchID))
        let observation = ValueObservation.tracking { db -> Read in
            do {
                return .record(try store.payload(forRecordName: name, from: db))
            } catch {
                report("\(name) does not open: \(error)")
                return .unreadable
            }
        }
        .removeDuplicates()
        let cancellable = observation.start(
            in: store.reader, scheduling: .immediate,
            onError: { report("watching \(name) stopped: \($0)") },
            onChange: { read in
                if case let .record(payload) = read { onChange(payload) }
            }
        )
        return Token(cancellable)
    }

    private enum Read: Equatable {
        case record(Data?)
        case unreadable
    }

    /// Releasing it stops the observation.
    private final class Token {
        let cancellable: AnyDatabaseCancellable

        init(_ cancellable: AnyDatabaseCancellable) {
            self.cancellable = cancellable
        }
    }
}

/// `watchman_act` carrying the merge card's "I merged it" / "Check again" / "Settle anyway" (`watchman.merged`).
/// The console's taps (`orchestrator.undo`, `.confirm`, `.clear`, `.now_refresh`) went with it in #3058: an outbox
/// row of one reads as no tap.
public struct OrchestratorActParams: ActionParams {
    public static let actionKind = ActionKind.watchmanAct

    public enum Command: String, Sendable {
        case merged = "watchman.merged"
    }

    public let command: String
    public let params: Params

    public struct Params: Codable, Hashable, Sendable {
        public let requestID: String
        public let item: Int64
        public let anyway: Bool

        enum CodingKeys: String, CodingKey {
            case requestID = "requestId"
            case item, anyway
        }
    }

    public static func merged(requestID: String, item: Int64, anyway: Bool) -> Self {
        Self(command: Command.merged.rawValue, params: Params(requestID: requestID, item: item, anyway: anyway))
    }

    /// The tap in a queued or echoed action; nil for any other action.
    public init?(action: ActionRequestPayload) {
        guard action.kind == Self.actionKind, let read = try? Self(wireParams: action.params),
              Command(rawValue: read.command) != nil else { return nil }
        self = read
    }

    private init(command: String, params: Params) {
        self.command = command
        self.params = params
    }

    public var kind: Command? { Command(rawValue: command) }
}
