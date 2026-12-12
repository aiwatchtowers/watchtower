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

    /// Any of the three orchestrator records of a workbench (`<kind>-<workbench id>`), the same way.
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

/// `watchman_act` carrying one of the console's taps (orchestrator spec §6.6, D21): the undo link
/// (`orchestrator.undo`), a Confirm card's answer (`orchestrator.confirm`, pinned to the hash the phone showed),
/// Clear chat (`orchestrator.clear`), Refresh on the Now card (`orchestrator.now_refresh`) and the merge card's
/// "I merged it" / "Settle anyway" (`watchman.merged`).
public struct OrchestratorActParams: ActionParams {
    public static let actionKind = ActionKind.watchmanAct

    public enum Command: String, Sendable {
        case undo = "orchestrator.undo"
        case confirm = "orchestrator.confirm"
        case clear = "orchestrator.clear"
        case nowRefresh = "orchestrator.now_refresh"
        case merged = "watchman.merged"
    }

    public let command: String
    public let params: Params

    public struct Params: Codable, Hashable, Sendable {
        public let requestID: String
        public let workbenchID: Int64?
        public let actionID: Int64?
        public let decision: String?
        public let argsSha256: String?
        public let item: Int64?
        public let anyway: Bool? // swiftlint:disable:this discouraged_optional_boolean

        enum CodingKeys: String, CodingKey {
            case requestID = "requestId"
            case workbenchID = "workbenchId"
            case actionID = "actionId"
            case decision, argsSha256, item, anyway
        }

        init(
            requestID: String,
            workbenchID: Int64? = nil,
            actionID: Int64? = nil,
            decision: String? = nil,
            argsSha256: String? = nil,
            item: Int64? = nil,
            anyway: Bool? = nil // swiftlint:disable:this discouraged_optional_boolean
        ) {
            self.requestID = requestID
            self.workbenchID = workbenchID
            self.actionID = actionID
            self.decision = decision
            self.argsSha256 = argsSha256
            self.item = item
            self.anyway = anyway
        }
    }

    private init(_ command: Command, _ params: Params) {
        self.command = command.rawValue
        self.params = params
    }

    public static func undo(requestID: String, workbenchID: Int64, actionID: Int64) -> Self {
        Self(.undo, Params(requestID: requestID, workbenchID: workbenchID, actionID: actionID))
    }

    public static func confirm(requestID: String, actionID: Int64, approve: Bool, argsSHA256: String) -> Self {
        Self(.confirm, Params(
            requestID: requestID, actionID: actionID, decision: approve ? "approve" : "reject", argsSha256: argsSHA256
        ))
    }

    public static func clear(requestID: String, workbenchID: Int64) -> Self {
        Self(.clear, Params(requestID: requestID, workbenchID: workbenchID))
    }

    public static func nowRefresh(requestID: String, workbenchID: Int64) -> Self {
        Self(.nowRefresh, Params(requestID: requestID, workbenchID: workbenchID))
    }

    public static func merged(requestID: String, item: Int64, anyway: Bool) -> Self {
        Self(.merged, Params(requestID: requestID, item: item, anyway: anyway))
    }

    /// The tap in a queued or echoed action; nil for any other action.
    public init?(action: ActionRequestPayload) {
        guard action.kind == Self.actionKind, let read = try? Self(wireParams: action.params),
              Command(rawValue: read.command) != nil else { return nil }
        self = read
    }

    public var kind: Command? { Command(rawValue: command) }
}
