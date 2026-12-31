import Foundation

/// One session's goal as its Watchman view shows it (spec 2026-12-09-watchman-mode §4): what the database stores, read in
/// one transaction (`WatchmanGoalQueries.panel`). Go alone writes it; the view never does.
package struct WatchmanGoalPanel: Equatable, Sendable {
    package enum Verdict: String, Sendable {
        case open, met
        case notMet = "not_met"
    }

    package struct Evidence: Equatable, Sendable, Codable {
        package let kind: String
        package let ref: String
        package let label: String

        package init(kind: String, ref: String, label: String) {
            self.kind = kind
            self.ref = ref
            self.label = label
        }

        package init(from decoder: Decoder) throws {
            let container = try decoder.container(keyedBy: CodingKeys.self)
            kind = try container.decodeIfPresent(String.self, forKey: .kind) ?? ""
            ref = try container.decodeIfPresent(String.self, forKey: .ref) ?? ""
            label = try container.decodeIfPresent(String.self, forKey: .label) ?? ""
        }
    }

    /// One judgement of a criterion, or the owner's edit that opened it again.
    package struct Event: Identifiable, Equatable, Sendable {
        package let id: Int64
        package let at: Date?
        package let verdict: Verdict
        package let why: String
        package let byOwner: Bool

        package init(id: Int64, at: Date?, verdict: Verdict, why: String, byOwner: Bool = false) {
            self.id = id
            self.at = at
            self.verdict = verdict
            self.why = why
            self.byOwner = byOwner
        }
    }

    package struct Criterion: Identifiable, Equatable, Sendable {
        package let id: Int64
        package let text: String
        package let verdict: Verdict
        package let why: String
        /// nil: stored, but it does not read.
        package let evidence: [Evidence]?
        package let judgedAt: Date?
        /// Newest first.
        package let history: [Event]

        package init(
            id: Int64,
            text: String,
            verdict: Verdict = .open,
            why: String = "",
            evidence: [Evidence]? = [],
            judgedAt: Date? = nil,
            history: [Event] = []
        ) {
            self.id = id
            self.text = text
            self.verdict = verdict
            self.why = why
            self.evidence = evidence
            self.judgedAt = judgedAt
            self.history = history
        }
    }

    /// Failed runs in a row before the panel says so.
    package static let failuresShown = 3

    package let session: Int64
    package let workbenchID: Int64?
    /// The target whose goal this is; a parent's for a session handed over with it.
    package let targetID: Int64
    package let goal: String
    package let revision: Int
    package let criteria: [Criterion]
    /// Set when the goal is reached, until the owner writes the goal again.
    package let reachedAt: Date?
    package let judgeFailures: Int
    /// Every live agent session on the goal's target and below it, this one included.
    package let sessions: [Session]
    /// The project's stored `auto_merge`; nil when it has none of its own.
    package let autoMerge: String?
    /// The goal's own merge rule, and the narrowest of it and those of the goals above.
    package let mergeCap: WatchmanMergeCap
    package let treeMergeCap: WatchmanMergeCap

    package struct Session: Identifiable, Equatable, Sendable {
        package let id: Int64
        package let title: String
        package let targetID: Int64

        package init(id: Int64, title: String, targetID: Int64) {
            self.id = id
            self.title = title
            self.targetID = targetID
        }
    }

    package init(
        session: Int64,
        workbenchID: Int64?,
        targetID: Int64,
        goal: String,
        revision: Int = 1,
        criteria: [Criterion],
        reachedAt: Date? = nil,
        judgeFailures: Int = 0,
        sessions: [Session] = [],
        autoMerge: String? = nil,
        mergeCap: WatchmanMergeCap = .project,
        treeMergeCap: WatchmanMergeCap? = nil
    ) {
        self.session = session
        self.workbenchID = workbenchID
        self.targetID = targetID
        self.goal = goal
        self.revision = revision
        self.criteria = criteria
        self.reachedAt = reachedAt
        self.judgeFailures = judgeFailures
        self.sessions = sessions
        self.autoMerge = autoMerge
        self.mergeCap = mergeCap
        self.treeMergeCap = treeMergeCap ?? mergeCap
    }

    /// The merging row and its menu.
    package var merge: WatchmanGoalMerge { WatchmanGoalMerge(autoMerge: autoMerge, cap: mergeCap, treeCap: treeMergeCap) }

    package var met: Int { criteria.count { $0.verdict == .met } }

    /// The last runs failed, so the verdicts do not move.
    package var judgeFailing: Bool { reachedAt == nil && judgeFailures >= Self.failuresShown }
}

/// The decisions the side panel lists, newest first, with the counts over all of them.
package struct WatchmanDecisions: Equatable, Sendable {
    package let items: [WatchmanItem]
    package let total: Int
    /// Those the owner can still judge and did not.
    package let new: Int
    /// Those the owner said in the Watchman chat, newest first; in `total`, never new.
    package let owner: [SessionDecision]

    package init(items: [WatchmanItem] = [], total: Int = 0, new: Int = 0, owner: [SessionDecision] = []) {
        self.items = items
        self.total = total
        self.new = new
        self.owner = owner
    }

    package enum Row: Identifiable, Equatable, Sendable {
        case watchman(WatchmanItem), owner(SessionDecision)

        /// The two tables count their ids apart.
        package var id: String {
            switch self {
            case let .watchman(item): "watchman \(item.id)"
            case let .owner(decision): "owner \(decision.id)"
            }
        }

        package var date: Date? {
            switch self {
            case let .watchman(item): item.decidedAt ?? item.createdAt
            case let .owner(decision): TimeFormatting.parseISO(decision.createdAt)
            }
        }
    }

    /// Watchman's and the owner's in one list, newest first.
    package var rows: [Row] {
        let all = items.map(Row.watchman) + owner.map(Row.owner)
        return all.enumerated()
            .sorted { ($0.element.date ?? .distantPast, $1.offset) > ($1.element.date ?? .distantPast, $0.offset) }
            .map(\.element)
    }
}

/// What a note Watchman wrote into the goal's chat is (`chat_messages.client_key`, Go's `WatchmanChatKeyPrefix`).
package enum WatchmanChatMark: Equatable, Sendable {
    case decision(item: Int64)
    /// The goal-reached report; `handedAt` is when the goal was handed over
    /// (the key's last part, Go's `handedSince`), nil when the key has none.
    case goalReached(handedAt: Date?)
    /// The owner-role row that starts a progress report (`watchman:checkin:<goal>:<slot>`): never drawn, its reply is.
    case checkin
    case note

    package static let prefix = "watchman:"
    /// Go's `CheckinTriggerKeyPrefix`.
    package static let checkinPrefix = "watchman:checkin:"

    /// The owner-role row that starts a progress report, known from the row itself (no notes read needed).
    package static func isCheckinTrigger(_ message: ChatMessageRecord) -> Bool {
        message.isUser && (message.clientKey?.hasPrefix(checkinPrefix) ?? false)
    }

    package init?(clientKey: String) {
        guard clientKey.hasPrefix(Self.prefix) else { return nil }
        let parts = clientKey.split(separator: ":")
        switch parts.dropFirst().first {
        case "item":
            guard let id = parts.dropFirst(2).first.flatMap({ Int64($0) }) else { self = .note; return }
            self = .decision(item: id)
        case "reached":
            let since = parts.dropFirst(4).first.flatMap { Int64($0) }.flatMap { $0 > 0 ? $0 : nil }
            self = .goalReached(handedAt: since.map { Date(timeIntervalSince1970: TimeInterval($0)) })
        case "checkin": self = .checkin
        default: self = .note
        }
    }
}
