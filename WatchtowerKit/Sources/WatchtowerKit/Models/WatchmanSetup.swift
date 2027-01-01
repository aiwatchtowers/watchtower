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

/// How often Watchman reports on a handed-over goal in its chat (`checkin_every`), in the menu's order.
public enum WatchmanCheckinEvery: String, CaseIterable, Codable, Hashable, Sendable {
    case off
    case m15 = "15m"
    case m30 = "30m"
    case every1h = "1h"
    case every2h = "2h"
    case every3h = "3h"
    case every4h = "4h"
    case every6h = "6h"

    /// The value of a project that set none.
    public static let unset: Self = .m30

    /// A value this build does not know (a newer tower's) reads as off, the strictest, as in Go.
    init(wire: String) {
        self = Self(rawValue: wire) ?? .off
    }

    /// The short name: "30 min", "2 h", or "Off".
    public var pill: String {
        switch self {
        case .off: "Off"
        case .m15, .m30: "\(rawValue.dropLast()) min"
        default: "\(rawValue.dropLast()) h"
        }
    }
}

/// How many sessions of one goal may run when Watchman starts another (`parallel_sessions`).
public enum WatchmanParallelSessions: String, CaseIterable, Codable, Hashable, Sendable {
    case one = "1"
    case two = "2"
    case three = "3"
    case four = "4"
    case five = "5"
    case six = "6"

    public static let unset: Self = .three

    /// A value this build does not know reads as 1, the strictest, as in Go.
    init(wire: String) {
        self = Self(rawValue: wire) ?? .one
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
    /// Who approves the design, the spec and the plan; nil = the record does not carry them (an older tower), so
    /// nothing is shown or saved for them.
    public var reviews: WatchmanReviews?
    /// How often Watchman reports on a goal; nil = the record does not carry it (an older tower), so the row is not
    /// shown and nothing is saved for it.
    public var checkinEvery: WatchmanCheckinEvery?
    /// The project saved its own report interval.
    public var isProjectCheckin: Bool
    /// The sessions-at-once value in force; nil from a tower whose record does not carry it (an older one, which
    /// neither holds nor saves the number).
    public var parallelSessions: WatchmanParallelSessions?
    /// The project saved its own sessions-at-once value.
    public var isProjectSessions: Bool

    public init(
        goal: String = "",
        autoMerge: WatchmanAutoMerge,
        isProjectValue: Bool,
        preFill: WatchmanAutoMerge = .umbrella,
        preFillHint: String = "",
        armed: Bool = false,
        limits: [WatchmanLimit] = [],
        learningLine: String = "",
        reviews: WatchmanReviews? = nil,
        checkinEvery: WatchmanCheckinEvery? = nil,
        isProjectCheckin: Bool = false,
        parallelSessions: WatchmanParallelSessions? = nil,
        isProjectSessions: Bool = false
    ) {
        self.goal = goal
        self.autoMerge = autoMerge
        self.isProjectValue = isProjectValue
        self.preFill = preFill
        self.preFillHint = preFillHint
        self.armed = armed
        self.limits = limits
        self.learningLine = learningLine
        self.reviews = reviews
        self.checkinEvery = checkinEvery
        self.isProjectCheckin = isProjectCheckin
        self.parallelSessions = parallelSessions
        self.isProjectSessions = isProjectSessions
    }

    /// The project's own merge value; nil while the default is in force.
    var ownMerge: WatchmanAutoMerge? { isProjectValue ? autoMerge : nil }

    /// The project's own report interval; nil while the default is in force or the record does not carry it.
    var ownCheckin: WatchmanCheckinEvery? { isProjectCheckin ? checkinEvery : nil }

    /// The project's own sessions-at-once value; nil while the default is in force.
    var ownSessions: WatchmanParallelSessions? { isProjectSessions ? parallelSessions : nil }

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
            learningLine: wire.watchman.learningLine ?? "",
            reviews: wire.reviews,
            checkinEvery: wire.watchman.settings.checkinEvery.map { WatchmanCheckinEvery(wire: $0.value) },
            isProjectCheckin: wire.watchman.settings.checkinEvery?.source == "project",
            parallelSessions: wire.watchman.settings.parallelSessions.map { WatchmanParallelSessions(wire: $0.value) },
            isProjectSessions: wire.watchman.settings.parallelSessions?.source == "project"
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
            let reviewPreFill: ReviewPreFill?
        }

        struct Settings: Decodable {
            let autoMerge: Setting
            let reviewDesign: Setting?
            let reviewSpec: Setting?
            let reviewPlan: Setting?
            let checkinEvery: Setting?
            let parallelSessions: Setting?
        }

        struct ReviewPreFill: Decodable {
            let design: String?
            let spec: String?
            let plan: String?
            let hint: String?
        }

        var reviews: WatchmanReviews? {
            let settings = watchman.settings, preFill = watchman.reviewPreFill
            return WatchmanReviews({ doc in
                let (setting, fill): (Setting?, String?) = switch doc {
                case .design: (settings.reviewDesign, preFill?.design)
                case .spec: (settings.reviewSpec, preFill?.spec)
                case .plan: (settings.reviewPlan, preFill?.plan)
                }
                return setting.map { .init(value: $0.value, source: $0.source, preFill: fill) }
            }, hint: preFill?.hint)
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

/// `watchman_act` carrying `watchman.settings_set`. A nil `goal` leaves the goal alone; "" clears it. `settings`
/// carries who approves, the report interval and sessions at once, only the keys being saved, all in the same
/// transaction as the merge value and the goal.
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
        public let settings: Settings?

        enum CodingKeys: String, CodingKey {
            case requestID = "requestId"
            case workbenchID = "workbenchId"
            case key, value, goal, settings
        }
    }

    /// The keys by name (`review_design`, …, `checkin_every`): a struct, so the relay coder's key conversion cannot
    /// rename them.
    public struct Settings: Codable, Hashable, Sendable {
        public let reviewDesign: WatchmanReviewer?
        public let reviewSpec: WatchmanReviewer?
        public let reviewPlan: WatchmanReviewer?
        public let checkinEvery: WatchmanCheckinEvery?
        public let parallelSessions: WatchmanParallelSessions?

        init?(
            _ reviews: [WatchmanReviewDoc: WatchmanReviewer],
            checkinEvery: WatchmanCheckinEvery?,
            parallelSessions: WatchmanParallelSessions?
        ) {
            guard !reviews.isEmpty || checkinEvery != nil || parallelSessions != nil else { return nil }
            reviewDesign = reviews[.design]
            reviewSpec = reviews[.spec]
            reviewPlan = reviews[.plan]
            self.checkinEvery = checkinEvery
            self.parallelSessions = parallelSessions
        }

        var reviews: [WatchmanReviewDoc: WatchmanReviewer] {
            WatchmanReviewChoices(design: reviewDesign, spec: reviewSpec, plan: reviewPlan).byDoc
        }
    }

    public init(
        requestID: String,
        workbenchID: Int64,
        autoMerge: WatchmanAutoMerge?,
        reviews: [WatchmanReviewDoc: WatchmanReviewer] = [:],
        checkinEvery: WatchmanCheckinEvery? = nil,
        parallelSessions: WatchmanParallelSessions? = nil,
        goal: String?
    ) {
        command = Self.commandName
        params = Params(
            requestID: requestID, workbenchID: workbenchID,
            key: autoMerge == nil ? nil : Self.autoMergeKey, value: autoMerge?.rawValue, goal: goal,
            settings: Settings(reviews, checkinEvery: checkinEvery, parallelSessions: parallelSessions)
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

    var reviews: [WatchmanReviewDoc: WatchmanReviewer] { params.settings?.reviews ?? [:] }

    var checkinEvery: WatchmanCheckinEvery? { params.settings?.checkinEvery }

    var parallelSessions: WatchmanParallelSessions? { params.settings?.parallelSessions }
}
