import Foundation
import WatchtowerSync

/// Who merges a project's finished work (`auto_merge`).
public enum WatchmanAutoMerge: String, CaseIterable, Hashable, Sendable {
    /// The owner merges.
    case off
    /// Watchman merges tasks into their umbrella branch.
    case umbrella
    /// Watchman merges everything.
    case all

    /// A value this build does not know reads as `off`, as the tower reads it.
    init(wire: String) {
        self = Self(rawValue: wire) ?? .off
    }
}

/// A command Watchman always leaves to the owner, in every project.
public struct WatchmanLimit: Equatable, Identifiable, Sendable {
    public let id: Int64
    public let pattern: String

    public init(id: Int64, pattern: String) {
        self.id = id
        self.pattern = pattern
    }
}

/// A project's Watchman setup, as the workbench's setup record carries it. `decode(payload:)` is the only reader of
/// the record's form.
public struct WatchmanSetup: Equatable, Sendable {
    public var goal: String
    public var autoMerge: WatchmanAutoMerge
    /// The owner saved a value for this project; false = the tower's default is in force.
    public var isProjectValue: Bool
    /// What the setup card offers before a value is saved.
    public var preFill: WatchmanAutoMerge
    public var preFillHint: String
    /// Work was already handed to Watchman here, so the default has been in force.
    public var armed: Bool
    public var limits: [WatchmanLimit]
    public var learningLine: String

    public init(
        goal: String = "",
        autoMerge: WatchmanAutoMerge,
        isProjectValue: Bool,
        preFill: WatchmanAutoMerge = .umbrella,
        preFillHint: String = "",
        armed: Bool = false,
        limits: [WatchmanLimit] = [],
        learningLine: String = ""
    ) {
        self.goal = goal
        self.autoMerge = autoMerge
        self.isProjectValue = isProjectValue
        self.preFill = preFill
        self.preFillHint = preFillHint
        self.armed = armed
        self.limits = limits
        self.learningLine = learningLine
    }

    /// The project's own merge value; nil while the default is in force.
    var ownMerge: WatchmanAutoMerge? { isProjectValue ? autoMerge : nil }

    /// Throws when the record has no merge setting to show: a guessed one would misstate what Watchman may do.
    public static func decode(payload: Data) throws -> Self {
        let wire = try RelayCoder.makeDecoder().decode(Wire.self, from: payload)
        let merge = wire.watchman.settings.autoMerge
        let value = WatchmanAutoMerge(wire: merge.value)
        return Self(
            goal: wire.goal ?? "",
            autoMerge: value,
            isProjectValue: merge.source == "project",
            preFill: wire.watchman.preFill.flatMap { $0.isEmpty ? nil : WatchmanAutoMerge(wire: $0) } ?? value,
            preFillHint: wire.watchman.preFillHint ?? "",
            armed: wire.watchman.armed,
            limits: (wire.watchman.limits ?? []).map { WatchmanLimit(id: $0.id, pattern: $0.pattern) },
            learningLine: wire.watchman.learningLine ?? ""
        )
    }

    private struct Wire: Decodable {
        let goal: String?
        let watchman: Watchman

        struct Watchman: Decodable {
            let settings: Settings
            let preFill: String?
            let preFillHint: String?
            let armed: Bool
            let limits: [Limit]?
            let learningLine: String?
        }

        struct Settings: Decodable {
            let autoMerge: Setting
        }

        struct Setting: Decodable {
            let value: String
            let source: String
        }

        struct Limit: Decodable {
            let id: Int64
            let pattern: String
        }
    }
}

/// Where the setup records come from.
@MainActor
public protocol WatchmanSetupReading: AnyObject {
    /// Calls `onChange` with the workbench's current setup record (its payload; nil = no record yet), then with each
    /// later one, until the returned token is released.
    func observeSetup(workbenchID: Int64, onChange: @escaping @MainActor (Data?) -> Void) -> AnyObject
}

/// `watchman_act` carrying `watchman.settings_set`. A nil `goal` leaves the goal alone; "" clears it.
public struct WatchmanSettingsSetParams: ActionParams {
    public static let actionKind = ActionKind.watchmanAct
    public static let commandName = "watchman.settings_set"
    static let autoMergeKey = "auto_merge"

    public let command: String
    public let params: Params

    public struct Params: Codable, Hashable, Sendable {
        public let requestID: String
        public let workbenchID: Int64
        public let key: String?
        public let value: String?
        public let goal: String?

        enum CodingKeys: String, CodingKey {
            case requestID = "requestId"
            case workbenchID = "workbenchId"
            case key, value, goal
        }
    }

    public init(requestID: String, workbenchID: Int64, autoMerge: WatchmanAutoMerge?, goal: String?) {
        command = Self.commandName
        params = Params(
            requestID: requestID, workbenchID: workbenchID,
            key: autoMerge == nil ? nil : Self.autoMergeKey, value: autoMerge?.rawValue, goal: goal
        )
    }

    /// The save in a queued or echoed action; nil for any other action.
    public init?(action: ActionRequestPayload) {
        guard action.kind == Self.actionKind, let read = try? Self(wireParams: action.params),
              read.command == Self.commandName else { return nil }
        self = read
    }

    var autoMerge: WatchmanAutoMerge? {
        params.key == Self.autoMergeKey ? params.value.map(WatchmanAutoMerge.init(wire:)) : nil
    }
}
