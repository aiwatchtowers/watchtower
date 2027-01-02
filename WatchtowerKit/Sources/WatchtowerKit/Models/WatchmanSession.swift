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
        /// The target its criteria were drafted from; 0 = typed (or an older tower, which does not say).
        public let draftedFrom: Int64
        /// The goal's newest decision lines, newest first; empty from an older tower.
        public let decisions: [Decision]

        public init(
            targetID: Int64,
            text: String,
            revision: Int,
            reachedAt: Date? = nil,
            criteria: [Criterion],
            draftedFrom: Int64 = 0,
            decisions: [Decision] = []
        ) {
            self.targetID = targetID
            self.text = text
            self.revision = revision
            self.reachedAt = reachedAt
            self.criteria = criteria
            self.draftedFrom = draftedFrom
            self.decisions = decisions
        }

        enum CodingKeys: String, CodingKey {
            case targetID = "targetId"
            case text, revision, reachedAt, criteria, draftedFrom, decisions
        }

        public init(from decoder: Decoder) throws {
            let values = try decoder.container(keyedBy: CodingKeys.self)
            targetID = try values.decode(Int64.self, forKey: .targetID)
            text = try values.decode(String.self, forKey: .text)
            revision = try values.decode(Int.self, forKey: .revision)
            reachedAt = try values.decodeIfPresent(Date.self, forKey: .reachedAt)
            criteria = try values.decode([Criterion].self, forKey: .criteria)
            draftedFrom = try values.decodeIfPresent(Int64.self, forKey: .draftedFrom) ?? 0
            decisions = try values.decodeIfPresent([Decision].self, forKey: .decisions) ?? []
        }

        /// The decision a chat message tells of.
        public func decision(messageID: Int64) -> Decision? {
            decisions.first { $0.messageID == messageID }
        }
    }

    /// One of Watchman's decisions on the goal, as its chat line tells it, with the owner's judgement of it.
    public struct Decision: Decodable, Hashable, Identifiable, Sendable {
        public let itemID: Int64
        /// The chat line that tells of it.
        public let messageID: Int64
        public let sessionID: Int64
        public let kind: String
        /// answered, approved, changes, parked, handed, …
        public let outcome: String
        public let question: String
        public let choice: String
        public let decidedAt: Date?
        /// "" = not judged yet, "ok" or "corrected".
        public let feedback: String
        /// The owner's correction.
        public let feedbackText: String
        /// A finished twin decision: only such a one takes OK or Correct….
        public let judgeable: Bool
        /// When the Mac sent the correction to a session (typed into it, or a new one started with it); nil until
        /// then, and from an older tower.
        public let correctionSentAt: Date?
        /// Why the Mac's courier did not send the correction ("Not sent"); empty while it has not said, once sent,
        /// and from an older Mac, which never reports it.
        public let correctionProblem: String
        /// The correction may have been sent, with nothing to confirm it: never "Not sent", never sent again. False
        /// from an older tower.
        public let correctionUnconfirmed: Bool

        public var id: Int64 { itemID }
        /// Still waits for the owner's OK or correction.
        public var isNew: Bool { judgeable && feedback.isEmpty }

        public init(
            itemID: Int64,
            messageID: Int64,
            sessionID: Int64 = 0,
            kind: String = "ask",
            outcome: String = "answered",
            question: String = "",
            choice: String = "",
            decidedAt: Date? = nil,
            feedback: String = "",
            feedbackText: String = "",
            judgeable: Bool = true,
            correctionSentAt: Date? = nil,
            correctionProblem: String = "",
            correctionUnconfirmed: Bool = false
        ) {
            self.itemID = itemID
            self.messageID = messageID
            self.sessionID = sessionID
            self.kind = kind
            self.outcome = outcome
            self.question = question
            self.choice = choice
            self.decidedAt = decidedAt
            self.feedback = feedback
            self.feedbackText = feedbackText
            self.judgeable = judgeable
            self.correctionSentAt = correctionSentAt
            self.correctionProblem = correctionProblem
            self.correctionUnconfirmed = correctionUnconfirmed
        }

        enum CodingKeys: String, CodingKey {
            case itemID = "itemId"
            case messageID = "messageId"
            case sessionID = "sessionId"
            case kind, outcome, question, choice, decidedAt, feedback, feedbackText, judgeable, correctionSentAt
            case correctionProblem, correctionUnconfirmed
        }

        public init(from decoder: Decoder) throws {
            let values = try decoder.container(keyedBy: CodingKeys.self)
            itemID = try values.decode(Int64.self, forKey: .itemID)
            messageID = try values.decode(Int64.self, forKey: .messageID)
            sessionID = try values.decodeIfPresent(Int64.self, forKey: .sessionID) ?? 0
            kind = try values.decodeIfPresent(String.self, forKey: .kind) ?? ""
            outcome = try values.decodeIfPresent(String.self, forKey: .outcome) ?? ""
            question = try values.decodeIfPresent(String.self, forKey: .question) ?? ""
            choice = try values.decodeIfPresent(String.self, forKey: .choice) ?? ""
            decidedAt = try values.decodeIfPresent(Date.self, forKey: .decidedAt)
            feedback = try values.decodeIfPresent(String.self, forKey: .feedback) ?? ""
            feedbackText = try values.decodeIfPresent(String.self, forKey: .feedbackText) ?? ""
            judgeable = try values.decodeIfPresent(Bool.self, forKey: .judgeable) ?? false
            correctionSentAt = try values.decodeIfPresent(Date.self, forKey: .correctionSentAt)
            correctionProblem = try values.decodeIfPresent(String.self, forKey: .correctionProblem) ?? ""
            correctionUnconfirmed = try values.decodeIfPresent(Bool.self, forKey: .correctionUnconfirmed) ?? false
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
        /// Oldest first; empty from an older tower.
        public let history: [HistoryEvent]

        public init(
            id: Int64, text: String, verdict: Verdict, why: String = "", evidence: [Evidence] = [], history: [HistoryEvent] = []
        ) {
            self.id = id
            self.text = text
            self.verdict = verdict
            self.why = why
            self.evidence = evidence
            self.history = history
        }

        enum CodingKeys: String, CodingKey {
            case id, text, verdict, why, evidence, history
        }

        public init(from decoder: Decoder) throws {
            let values = try decoder.container(keyedBy: CodingKeys.self)
            id = try values.decode(Int64.self, forKey: .id)
            text = try values.decode(String.self, forKey: .text)
            verdict = try values.decode(Verdict.self, forKey: .verdict)
            why = try values.decodeIfPresent(String.self, forKey: .why) ?? ""
            evidence = try values.decodeIfPresent([Evidence].self, forKey: .evidence) ?? []
            history = try values.decodeIfPresent([HistoryEvent].self, forKey: .history) ?? []
        }
    }

    /// One row of a criterion's history: the judge's verdict, or the owner's edit that wrote it.
    public struct HistoryEvent: Decodable, Hashable, Sendable {
        public let at: Date
        public let verdict: Verdict
        public let why: String
        /// judge or owner_edit.
        public let by: String
        /// The target the criterion was drafted from; 0 = none.
        public let draftedFrom: Int64

        public init(at: Date, verdict: Verdict, why: String = "", by: String, draftedFrom: Int64 = 0) {
            self.at = at
            self.verdict = verdict
            self.why = why
            self.by = by
            self.draftedFrom = draftedFrom
        }

        enum CodingKeys: String, CodingKey {
            case at, verdict, why, by, draftedFrom
        }

        public init(from decoder: Decoder) throws {
            let values = try decoder.container(keyedBy: CodingKeys.self)
            at = try values.decode(Date.self, forKey: .at)
            verdict = try values.decode(Verdict.self, forKey: .verdict)
            why = try values.decodeIfPresent(String.self, forKey: .why) ?? ""
            by = try values.decodeIfPresent(String.self, forKey: .by) ?? ""
            draftedFrom = try values.decodeIfPresent(Int64.self, forKey: .draftedFrom) ?? 0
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
    /// The session above that hands over a sub-session Watchman has only through it; 0 otherwise, and from an older
    /// tower. `armedTargetID` is then the target that session is held through, if any.
    public let armedSessionID: Int64
    /// The session that shows the Watchman view of the goal this one shows too: this one opens as itself. 0 on that
    /// session, on one without a goal, and from an older tower (`knowsUmbrellas` tells that one apart).
    public let umbrellaSessionID: Int64
    /// The tower that wrote the record picks one session of a goal to show it: the record always has the umbrella's
    /// key, 0 included. False from an older tower, where each covered session shows the goal itself. The phone keeps a
    /// record as it came, so one stored by an older phone reads the same.
    public let knowsUmbrellas: Bool
    /// Something in the session waits for the owner, by the tower's rule; false from an older tower.
    public let waitsForOwner: Bool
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
    /// Handed over itself, not through a target or a session above it: only this can be taken back here.
    public var hasOwnArming: Bool { armed && armedTargetID == 0 && armedSessionID == 0 }

    public init(
        sessionID: Int64,
        targetID: Int64 = 0,
        armed: Bool = false,
        since: Date? = nil,
        armedTargetID: Int64 = 0,
        armedSessionID: Int64 = 0,
        umbrellaSessionID: Int64 = 0,
        knowsUmbrellas: Bool = true,
        waitsForOwner: Bool = false,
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
        self.armedSessionID = armedSessionID
        self.umbrellaSessionID = umbrellaSessionID
        self.knowsUmbrellas = knowsUmbrellas
        self.waitsForOwner = waitsForOwner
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
        case armedSessionID = "armedSessionId"
        case umbrellaSessionID = "umbrellaSessionId"
        case waitsForOwner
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
        armedSessionID = try values.decodeIfPresent(Int64.self, forKey: .armedSessionID) ?? 0
        umbrellaSessionID = try values.decodeIfPresent(Int64.self, forKey: .umbrellaSessionID) ?? 0
        knowsUmbrellas = values.contains(.umbrellaSessionID)
        waitsForOwner = try values.decodeIfPresent(Bool.self, forKey: .waitsForOwner) ?? false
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
        /// The criteria it serves, by id, in the goal's order: those whose judge cited its PR, branch or commits.
        public let serves: [Int64]
        public let changes: Changes
        /// A line to its agent that waits or did not go in; nil: none.
        public let line: Line?
        /// When the tool call in `now` started; nil: no open call.
        public let nowSince: Date?
        /// Parked by the stall watch: the only thing that says "stalled".
        public let stalled: Bool
        /// Its open call already has a card for the owner.
        public let longCall: Bool
        /// Since when a stalled task's agent stands; nil: not stalled, or an older tower.
        public let stalledSince: Date?
        /// When a stalled task's session replaced a stalled one; nil: never, or that start failed.
        public let restartedAt: Date?
        /// Its place in the whole plan, from 1, as the Mac counts; `items` may leave tasks out. nil: an older tower.
        public let number: Int?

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
            rounds: [Round] = [],
            serves: [Int64] = [],
            changes: Changes = Changes(),
            line: Line? = nil,
            nowSince: Date? = nil,
            stalled: Bool = false,
            longCall: Bool = false,
            stalledSince: Date? = nil,
            restartedAt: Date? = nil,
            number: Int? = nil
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
            self.serves = serves
            self.changes = changes
            self.line = line
            self.nowSince = nowSince
            self.stalled = stalled
            self.longCall = longCall
            self.stalledSince = stalledSince
            self.restartedAt = restartedAt
            self.number = number
        }

        enum CodingKeys: String, CodingKey {
            case targetID = "targetId"
            case title, stage, blocked, snoozedUntil, now, changedAt
            case sessionID = "sessionId"
            case rounds, serves, changes, line, nowSince, stalled, longCall
            case stalledSince, restartedAt, number
        }

        public init(from decoder: Decoder) throws {
            let values = try decoder.container(keyedBy: CodingKeys.self)
            targetID = try values.decode(Int64.self, forKey: .targetID)
            title = try values.decode(String.self, forKey: .title)
            stage = try values.decode(Stage.self, forKey: .stage)
            blocked = try values.decodeIfPresent(Bool.self, forKey: .blocked) ?? false
            snoozedUntil = try values.decodeIfPresent(Date.self, forKey: .snoozedUntil)
            now = try values.decodeIfPresent(String.self, forKey: .now) ?? ""
            changedAt = try values.decodeIfPresent(Date.self, forKey: .changedAt)
            sessionID = try values.decodeIfPresent(Int64.self, forKey: .sessionID) ?? 0
            rounds = try values.decodeIfPresent([Round].self, forKey: .rounds) ?? []
            serves = try values.decodeIfPresent([Int64].self, forKey: .serves) ?? []
            changes = try values.decodeIfPresent(Changes.self, forKey: .changes) ?? Changes()
            line = try values.decodeIfPresent(Line.self, forKey: .line)
            nowSince = try values.decodeIfPresent(Date.self, forKey: .nowSince)
            stalled = try values.decodeIfPresent(Bool.self, forKey: .stalled) ?? false
            longCall = try values.decodeIfPresent(Bool.self, forKey: .longCall) ?? false
            stalledSince = try values.decodeIfPresent(Date.self, forKey: .stalledSince)
            restartedAt = try values.decodeIfPresent(Date.self, forKey: .restartedAt)
            number = try values.decodeIfPresent(Int.self, forKey: .number)
        }
    }

    /// A line Watchman sent to an agent that did not arrive.
    public struct Line: Decodable, Hashable, Sendable {
        public let messageID: Int64
        public let sessionID: Int64
        /// queued, delivering or failed.
        public let state: String
        /// Why it failed, or what holds it now ("agent_busy"); "" = not known.
        public let reason: String
        public let queuedAt: Date

        public init(messageID: Int64, sessionID: Int64, state: String, reason: String = "", queuedAt: Date) {
            self.messageID = messageID
            self.sessionID = sessionID
            self.state = state
            self.reason = reason
            self.queuedAt = queuedAt
        }

        enum CodingKeys: String, CodingKey {
            case messageID = "messageId"
            case sessionID = "sessionId"
            case state, reason, queuedAt
        }

        public init(from decoder: Decoder) throws {
            let values = try decoder.container(keyedBy: CodingKeys.self)
            messageID = try values.decode(Int64.self, forKey: .messageID)
            sessionID = try values.decode(Int64.self, forKey: .sessionID)
            state = try values.decode(String.self, forKey: .state)
            reason = try values.decodeIfPresent(String.self, forKey: .reason) ?? ""
            queuedAt = try values.decode(Date.self, forKey: .queuedAt)
        }
    }

    /// A task's changes as the tower has them stored: its PR as the session report last saw it, and the heads its
    /// review rounds looked at. File counts and test results are not stored.
    public struct Changes: Decodable, Hashable, Sendable {
        /// 0 = no PR known.
        public let pr: Int64
        /// OPEN, MERGED, CLOSED; "" = unknown.
        public let prState: String
        public let branch: String
        public let additions: Int64?
        public let deletions: Int64?
        /// Short hashes, newest first.
        public let commits: [String]

        public var isEmpty: Bool { pr == 0 && branch.isEmpty && additions == nil && deletions == nil && commits.isEmpty }

        public init(
            pr: Int64 = 0,
            prState: String = "",
            branch: String = "",
            additions: Int64? = nil,
            deletions: Int64? = nil,
            commits: [String] = []
        ) {
            self.pr = pr
            self.prState = prState
            self.branch = branch
            self.additions = additions
            self.deletions = deletions
            self.commits = commits
        }

        enum CodingKeys: String, CodingKey {
            case pr, prState, branch, additions, deletions, commits
        }

        public init(from decoder: Decoder) throws {
            let values = try decoder.container(keyedBy: CodingKeys.self)
            pr = try values.decodeIfPresent(Int64.self, forKey: .pr) ?? 0
            prState = try values.decodeIfPresent(String.self, forKey: .prState) ?? ""
            branch = try values.decodeIfPresent(String.self, forKey: .branch) ?? ""
            additions = try values.decodeIfPresent(Int64.self, forKey: .additions)
            deletions = try values.decodeIfPresent(Int64.self, forKey: .deletions)
            commits = try values.decodeIfPresent([String].self, forKey: .commits) ?? []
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

    /// The tasks one criterion of the goal waits for.
    public struct Criterion: Decodable, Hashable, Identifiable, Sendable {
        public let id: Int64
        /// 0: Watchman named none.
        public let tasks: Int
        public let merged: Int
        /// Its tasks that are not merged, in the board's order.
        public let waitsFor: [Int64]
        /// Nothing could settle its text: it needs a new one.
        public let uncheckable: Bool
        /// All its tasks are merged and the judge read it after the last merge. False with all merged: checked now.
        public let judgedAfterMerge: Bool
        /// The number of each task in `waitsFor`, also of one that `items` leaves out. nil: an older tower.
        public let waitsForNumbers: [Int]?

        public init(
            id: Int64,
            tasks: Int = 0,
            merged: Int = 0,
            waitsFor: [Int64] = [],
            uncheckable: Bool = false,
            judgedAfterMerge: Bool = false,
            waitsForNumbers: [Int]? = nil
        ) {
            self.id = id
            self.tasks = tasks
            self.merged = merged
            self.waitsFor = waitsFor
            self.uncheckable = uncheckable
            self.judgedAfterMerge = judgedAfterMerge
            self.waitsForNumbers = waitsForNumbers
        }

        enum CodingKeys: String, CodingKey {
            case id, tasks, merged, waitsFor, uncheckable, judgedAfterMerge, waitsForNumbers
        }

        public init(from decoder: Decoder) throws {
            let values = try decoder.container(keyedBy: CodingKeys.self)
            id = try values.decode(Int64.self, forKey: .id)
            tasks = try values.decodeIfPresent(Int.self, forKey: .tasks) ?? 0
            merged = try values.decodeIfPresent(Int.self, forKey: .merged) ?? 0
            waitsFor = try values.decodeIfPresent([Int64].self, forKey: .waitsFor) ?? []
            uncheckable = try values.decodeIfPresent(Bool.self, forKey: .uncheckable) ?? false
            judgedAfterMerge = try values.decodeIfPresent(Bool.self, forKey: .judgedAfterMerge) ?? false
            waitsForNumbers = try values.decodeIfPresent([Int].self, forKey: .waitsForNumbers)
        }
    }

    public let met: Int
    public let total: Int
    public let merged: Int
    public let tasks: Int
    public let items: [Item]
    /// Today's, newest first.
    public let timeline: [Event]
    /// One per criterion, in the goal's order; empty from an older tower.
    public let criteria: [Criterion]
    /// Every task is merged, and only a criterion that needs a new text holds the goal.
    public let heldByRewrite: Bool
    /// The groups of tasks its sessions work on under another target, the most open first; in no count above.
    public let elsewhere: [Elsewhere]
    /// A line to the agent on the goal's target itself that waits or did not go in; nil: none.
    public let rootLine: Line?

    public struct Elsewhere: Decodable, Hashable, Identifiable, Sendable {
        public let targetID: Int64
        public let title: String
        public let openLeaves: Int
        /// Watchman may move it under the goal without a card.
        public let clean: Bool

        public var id: Int64 { targetID }

        public init(targetID: Int64, title: String, openLeaves: Int, clean: Bool) {
            self.targetID = targetID
            self.title = title
            self.openLeaves = openLeaves
            self.clean = clean
        }

        enum CodingKeys: String, CodingKey {
            case targetID = "targetId"
            case title, openLeaves, clean
        }
    }

    public init(
        met: Int,
        total: Int,
        merged: Int,
        tasks: Int,
        items: [Item] = [],
        timeline: [Event] = [],
        criteria: [Criterion] = [],
        heldByRewrite: Bool = false,
        elsewhere: [Elsewhere] = [],
        rootLine: Line? = nil
    ) {
        self.met = met
        self.total = total
        self.merged = merged
        self.tasks = tasks
        self.items = items
        self.timeline = timeline
        self.criteria = criteria
        self.heldByRewrite = heldByRewrite
        self.elsewhere = elsewhere
        self.rootLine = rootLine
    }

    enum CodingKeys: String, CodingKey {
        case met, total, merged, tasks, items, timeline, criteria, heldByRewrite, elsewhere, rootLine
    }

    public init(from decoder: Decoder) throws {
        let values = try decoder.container(keyedBy: CodingKeys.self)
        met = try values.decode(Int.self, forKey: .met)
        total = try values.decode(Int.self, forKey: .total)
        merged = try values.decode(Int.self, forKey: .merged)
        tasks = try values.decode(Int.self, forKey: .tasks)
        items = try values.decode([Item].self, forKey: .items)
        timeline = try values.decode([Event].self, forKey: .timeline)
        criteria = try values.decodeIfPresent([Criterion].self, forKey: .criteria) ?? []
        heldByRewrite = try values.decodeIfPresent(Bool.self, forKey: .heldByRewrite) ?? false
        // Absent from an older tower.
        elsewhere = try values.decodeIfPresent([Elsewhere].self, forKey: .elsewhere) ?? []
        rootLine = try values.decodeIfPresent(Line.self, forKey: .rootLine)
    }
}
