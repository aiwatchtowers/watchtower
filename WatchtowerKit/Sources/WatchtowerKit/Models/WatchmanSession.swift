import Foundation
import WatchtowerSync

/// The `watchman_session` slice, record name `watchman_session-<terminal_sessions.id>`: what Watchman has of one
/// unfinished session, handed to it or not. The tower computes it; the phone draws it as given.
public struct WatchmanSession: SliceMirror, Identifiable {
    public static let sliceKind = SliceKind.watchmanSession

    /// Who merges on the session's project.
    public enum Merging: Hashable, Sendable {
        /// The owner chose it for this project.
        case stored(WatchmanAutoMerge)
        /// Nobody chose yet: the hand-over asks.
        case notSet
        /// The record does not say, or says it in a way this build does not know. Never read as a choice.
        case unknown
    }

    public struct Goal: Decodable, Hashable, Sendable {
        public let targetID: Int64
        public let text: String
        public let revision: Int
        /// Set from the goal's end until its next edit.
        public let reachedAt: Date?
        public let criteria: [Criterion]

        public init(targetID: Int64, text: String, revision: Int, reachedAt: Date? = nil, criteria: [Criterion]) {
            self.targetID = targetID
            self.text = text
            self.revision = revision
            self.reachedAt = reachedAt
            self.criteria = criteria
        }

        enum CodingKeys: String, CodingKey {
            case targetID = "targetId"
            case text, revision, reachedAt, criteria
        }
    }

    public struct Verdict: OpenWireValue {
        public let rawValue: String
        public init(rawValue: String) { self.rawValue = rawValue }

        public static let open = Self(rawValue: "open")
        public static let met = Self(rawValue: "met")
        public static let notMet = Self(rawValue: "not_met")
        public static let knownValues: [Self] = [.open, .met, .notMet]
    }

    public struct Criterion: Decodable, Hashable, Identifiable, Sendable {
        public let id: Int64
        public let text: String
        public let verdict: Verdict
        public let why: String
        public let evidence: [Evidence]

        public init(id: Int64, text: String, verdict: Verdict, why: String = "", evidence: [Evidence] = []) {
            self.id = id
            self.text = text
            self.verdict = verdict
            self.why = why
            self.evidence = evidence
        }
    }

    public struct Evidence: Decodable, Hashable, Sendable {
        /// commit, test, file, review or target.
        public let kind: String
        public let ref: String
        public let label: String

        public init(kind: String, ref: String, label: String) {
            self.kind = kind
            self.ref = ref
            self.label = label
        }
    }

    public let sessionID: Int64
    /// 0 = the session has no target.
    public let targetID: Int64
    public let armed: Bool
    public let since: Date?
    /// The armed target the session is held through when it has no arming of its own; 0 otherwise.
    public let armedTargetID: Int64
    /// The session's own instruction, whole.
    public let instruction: String
    public let goal: Goal?
    public let merging: Merging
    /// Who approves on the session's project; nil when the record does not carry all three (an older Mac, which does
    /// not ask for them).
    public let reviews: WatchmanReviews?
    /// The record carries who approves but not in a form this build reads: never a guess, and no hand-over from here.
    public let reviewsUnreadable: Bool
    /// Nil for a session with nothing to show, and when the tower could not read it.
    public let progress: WatchmanProgress?
    /// "Journal for this session": today's Watchman decisions on this session's own items, newest first. The
    /// progress's timeline is the goal's, shared with the other sessions under it. Nil when the tower did not read it
    /// (an older tower, or a failed read): unavailable, not "nothing today", which is an empty list.
    public let journal: [WatchmanProgress.Event]?

    public var id: Int64 { sessionID }
    /// Handed over itself, not through a target above it: only this can be taken back here.
    public var hasOwnArming: Bool { armed && armedTargetID == 0 }

    public init(
        sessionID: Int64,
        targetID: Int64 = 0,
        armed: Bool = false,
        since: Date? = nil,
        armedTargetID: Int64 = 0,
        instruction: String = "",
        goal: Goal? = nil,
        merging: Merging = .unknown,
        reviews: WatchmanReviews? = nil,
        reviewsUnreadable: Bool = false,
        progress: WatchmanProgress? = nil,
        journal: [WatchmanProgress.Event]? = nil
    ) {
        self.sessionID = sessionID
        self.targetID = targetID
        self.armed = armed
        self.since = since
        self.armedTargetID = armedTargetID
        self.instruction = instruction
        self.goal = goal
        self.merging = merging
        self.reviews = reviews
        self.reviewsUnreadable = reviewsUnreadable
        self.progress = progress
        self.journal = journal
    }

    private enum CodingKeys: String, CodingKey {
        case sessionID = "sessionId"
        case targetID = "targetId"
        case armed, since
        case armedTargetID = "armedTargetId"
        case instruction, goal, merging, reviews, reviewsHint, progress, journal
    }

    private struct WireMerging: Decodable {
        let value: String
        let source: String
    }

    private struct WireReviews: Decodable {
        let design: WireReview?
        let spec: WireReview?
        let plan: WireReview?

        struct WireReview: Decodable {
            let value: String
            let source: String
            let preFill: String?
        }

        func entry(_ doc: WatchmanReviewDoc) -> WatchmanReviews.WireEntry? {
            let review: WireReview? = switch doc {
            case .design: design
            case .spec: spec
            case .plan: plan
            }
            return review.map { .init(value: $0.value, source: $0.source, preFill: $0.preFill) }
        }
    }

    public init(from decoder: Decoder) throws {
        let values = try decoder.container(keyedBy: CodingKeys.self)
        sessionID = try values.decode(Int64.self, forKey: .sessionID)
        targetID = try values.decode(Int64.self, forKey: .targetID)
        armed = try values.decode(Bool.self, forKey: .armed)
        since = try values.decodeIfPresent(Date.self, forKey: .since)
        armedTargetID = try values.decodeIfPresent(Int64.self, forKey: .armedTargetID) ?? 0
        instruction = try values.decodeIfPresent(String.self, forKey: .instruction) ?? ""
        goal = try values.decodeIfPresent(Goal.self, forKey: .goal)
        merging = Self.merging(try? values.decode(WireMerging.self, forKey: .merging))
        // Absent or null: an older Mac. Present otherwise and still not three entries: unreadable.
        let wireReviews: WireReviews?
        var unreadable = false
        do {
            wireReviews = try values.decodeIfPresent(WireReviews.self, forKey: .reviews)
        } catch {
            wireReviews = nil
            unreadable = true
        }
        // A source this build does not know is not "unset": no guessed row for it.
        if let wireReviews, WatchmanReviewDoc.allCases.contains(where: { doc in
            wireReviews.entry(doc).map { !Self.reviewSources.contains($0.source) } ?? false
        }) {
            unreadable = true
        }
        reviews = unreadable ? nil : wireReviews.flatMap { wire in
            WatchmanReviews(wire.entry, hint: try? values.decodeIfPresent(String.self, forKey: .reviewsHint))
        }
        reviewsUnreadable = unreadable || (wireReviews != nil && reviews == nil)
        progress = try values.decodeIfPresent(WatchmanProgress.self, forKey: .progress)
        journal = try values.decodeIfPresent([WatchmanProgress.Event].self, forKey: .journal)
    }

    private static let reviewSources: Set<String> = ["project", "default"]

    private static func merging(_ wire: WireMerging?) -> Merging {
        guard let wire, let value = WatchmanAutoMerge(rawValue: wire.value) else { return .unknown }
        switch wire.source {
        case "project": return .stored(value)
        case "default": return .notSet
        default: return .unknown
        }
    }
}

/// How far a session's goal is, as the tower counts it.
public struct WatchmanProgress: Decodable, Hashable, Sendable {
    public struct Stage: OpenWireValue {
        public let rawValue: String
        public init(rawValue: String) { self.rawValue = rawValue }

        public static let plan = Self(rawValue: "plan")
        public static let code = Self(rawValue: "code")
        public static let review = Self(rawValue: "review")
        public static let merged = Self(rawValue: "merged")
        public static let knownValues: [Self] = [.plan, .code, .review, .merged]
    }

    /// One pass through review; no `end` while it runs.
    public struct Round: Decodable, Hashable, Sendable {
        public let start: Date
        public let end: Date?
        public let sentBack: Bool

        public init(start: Date, end: Date? = nil, sentBack: Bool = false) {
            self.start = start
            self.end = end
            self.sentBack = sentBack
        }
    }

    public struct Item: Decodable, Hashable, Identifiable, Sendable {
        public let targetID: Int64
        public let title: String
        public let stage: Stage
        public let blocked: Bool
        public let snoozedUntil: Date?
        /// What its agent does at the moment; "" unless it works.
        public let now: String
        public let changedAt: Date?
        /// Its live agent session; 0 = none.
        public let sessionID: Int64
        /// Oldest first.
        public let rounds: [Round]

        public var id: Int64 { targetID }

        public init(
            targetID: Int64,
            title: String,
            stage: Stage,
            blocked: Bool = false,
            snoozedUntil: Date? = nil,
            now: String = "",
            changedAt: Date? = nil,
            sessionID: Int64 = 0,
            rounds: [Round] = []
        ) {
            self.targetID = targetID
            self.title = title
            self.stage = stage
            self.blocked = blocked
            self.snoozedUntil = snoozedUntil
            self.now = now
            self.changedAt = changedAt
            self.sessionID = sessionID
            self.rounds = rounds
        }

        enum CodingKeys: String, CodingKey {
            case targetID = "targetId"
            case title, stage, blocked, snoozedUntil, now, changedAt
            case sessionID = "sessionId"
            case rounds
        }
    }

    public struct Event: Decodable, Hashable, Sendable {
        public let at: Date
        /// status, criterion, watchman or merge.
        public let kind: String
        public let text: String
        /// `target:N`, `criterion:N` or `item:N`.
        public let ref: String

        public init(at: Date, kind: String, text: String, ref: String) {
            self.at = at
            self.kind = kind
            self.text = text
            self.ref = ref
        }
    }

    public let met: Int
    public let total: Int
    public let merged: Int
    public let tasks: Int
    public let items: [Item]
    /// Today's, newest first.
    public let timeline: [Event]

    public init(met: Int, total: Int, merged: Int, tasks: Int, items: [Item] = [], timeline: [Event] = []) {
        self.met = met
        self.total = total
        self.merged = merged
        self.tasks = tasks
        self.items = items
        self.timeline = timeline
    }
}
