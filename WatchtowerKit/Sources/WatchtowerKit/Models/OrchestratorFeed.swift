import Foundation
import WatchtowerInterface
import WatchtowerSync

// The phone's reading of `orchestrator_feed-<wb>` (orchestrator spec §5): the Watchman log and the merge cards. Go
// writes it with `internal/hub/slices/sources/orchestrator.go`; the field names are its JSON tags, read with a plain
// decoder so `has_ci` keeps its exact spelling. The console's `orchestrator_chat` record went with #3058.

/// One `orchestrator_feed` record.
public struct OrchestratorRecord: Equatable, Sendable {
    public let workbenchID: Int64
    /// Each entry this build knows, in the hub's order; an unknown kind or an entry that does not decode is left out.
    public let entries: [OrchestratorEntry]
    /// Older entries were left out to fit the record.
    public let more: Bool

    /// Nil for a missing or unreadable record.
    public static func decode(_ payload: Data?) -> Self? {
        guard let payload, let wire = try? JSONDecoder().decode(Wire.self, from: payload) else { return nil }
        return Self(workbenchID: wire.workbenchID, entries: wire.entries.compactMap(\.entry), more: wire.more ?? false)
    }

    private struct Wire: Decodable {
        let workbenchID: Int64
        let entries: [Lossy]
        let more: Bool? // swiftlint:disable:this discouraged_optional_boolean

        enum CodingKeys: String, CodingKey {
            case workbenchID = "workbench_id"
            case entries, more
        }
    }

    /// One entry: nil when its kind is unknown or its body does not decode, so one bad entry hides only itself.
    private struct Lossy: Decodable {
        let entry: OrchestratorEntry?

        init(from decoder: Decoder) throws {
            entry = try? OrchestratorEntry(from: decoder)
        }
    }
}

/// One feed entry. `sortKey` is the hub's order ("<at ns>.<kind rank>.<row>.<id>").
public struct OrchestratorEntry: Identifiable, Equatable, Sendable {
    public enum Body: Equatable, Sendable {
        case watchman(OrchestratorWatchmanGroup)
        case merge(OrchestratorMerge)
    }

    public let id: String
    public let at: Date
    public let sortKey: String
    public let body: Body

    public init(id: String, at: Date, sortKey: String = "", body: Body) {
        self.id = id
        self.at = at
        self.sortKey = sortKey
        self.body = body
    }

    enum CodingKeys: String, CodingKey {
        case id, at, kind
        case sortKey = "sort_key"
        case watchman, merge
    }

    /// Throws for an unknown kind (the console's `message`, `action` and `coach` among them), a kind without its
    /// body, or a time that does not parse.
    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = try c.decode(String.self, forKey: .id)
        let stamp = try c.decode(String.self, forKey: .at)
        guard let at = OrchestratorTime.parse(stamp) else {
            throw DecodingError.dataCorruptedError(forKey: .at, in: c, debugDescription: "not a time")
        }
        self.at = at
        sortKey = try c.decodeIfPresent(String.self, forKey: .sortKey) ?? ""
        switch try c.decode(String.self, forKey: .kind) {
        case "watchman": body = .watchman(try c.decode(OrchestratorWatchmanGroup.self, forKey: .watchman))
        case "merge": body = .merge(try c.decode(OrchestratorMerge.self, forKey: .merge))
        default:
            throw DecodingError.dataCorruptedError(forKey: .kind, in: c, debugDescription: "unknown kind")
        }
    }
}
/// One session's Watchman activity on one day.
public struct OrchestratorWatchmanGroup: Decodable, Equatable, Sendable {
    public struct Item: Decodable, Equatable, Sendable, Identifiable {
        public let id: Int64
        /// `item` (the twin's journal) or `decision` (a session decision the Watchman made).
        public let source: String
        public let at: Date?
        public let kind: String
        public let state: String
        public let outcome: String
        public let question: String
        public let choice: String
        public let rationale: String
        public let parkReason: String
        /// The twin was not sure (`watchman_items.unsure`); false on a logged decision.
        public let unsure: Bool
        /// The owner's OK / Correct… on it (`watchman_items.feedback`: "", "ok" or "corrected"); "" on a decision.
        public let feedback: String
        public let decision: String
        public let why: String

        public init(
            id: Int64,
            source: String = "item",
            at: Date? = nil,
            kind: String = "",
            state: String = "",
            outcome: String = "",
            question: String = "",
            choice: String = "",
            rationale: String = "",
            parkReason: String = "",
            unsure: Bool = false,
            feedback: String = "",
            decision: String = "",
            why: String = ""
        ) {
            self.id = id
            self.source = source
            self.at = at
            self.kind = kind
            self.state = state
            self.outcome = outcome
            self.question = question
            self.choice = choice
            self.rationale = rationale
            self.parkReason = parkReason
            self.unsure = unsure
            self.feedback = feedback
            self.decision = decision
            self.why = why
        }

        enum CodingKeys: String, CodingKey {
            case id, source, at, kind, state, outcome, question, choice, rationale
            case parkReason = "park_reason"
            case unsure, feedback, decision, why
        }

        public init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            func text(_ key: CodingKeys) throws -> String { try c.decodeIfPresent(String.self, forKey: key) ?? "" }
            id = try c.decode(Int64.self, forKey: .id)
            source = try text(.source)
            at = OrchestratorTime.parse(try text(.at))
            kind = try text(.kind)
            state = try text(.state)
            outcome = try text(.outcome)
            question = try text(.question)
            choice = try text(.choice)
            rationale = try text(.rationale)
            parkReason = try text(.parkReason)
            unsure = try c.decodeIfPresent(Bool.self, forKey: .unsure) ?? false
            feedback = try text(.feedback)
            decision = try text(.decision)
            why = try text(.why)
        }

        /// A twin item it settled (`WatchmanTwinDecision`, the Mac's rule too), or a decision it logged.
        public var isDecided: Bool {
            source == "decision" || WatchmanTwinDecision.isDecision(state: state, kind: kind, outcome: outcome, choice: choice)
        }
        /// An unsure decision: OK / Correct… are the owner's, on the Mac only (D21). Every item is journalled
        /// unsure (D43), so only a decision counts.
        public var isUnsure: Bool { unsure && isDecided }
    }

    /// 0 = items of no session.
    public let sessionID: Int64
    public let targetID: Int64
    public let sessionTitle: String
    /// YYYY-MM-DD, the tower's local day.
    public let day: String
    public let items: [Item]

    public init(sessionID: Int64, targetID: Int64 = 0, sessionTitle: String, day: String, items: [Item]) {
        self.sessionID = sessionID
        self.targetID = targetID
        self.sessionTitle = sessionTitle
        self.day = day
        self.items = items
    }

    enum CodingKeys: String, CodingKey {
        case sessionID = "session_id"
        case targetID = "target_id"
        case sessionTitle = "session_title"
        case day, items
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        sessionID = try c.decodeIfPresent(Int64.self, forKey: .sessionID) ?? 0
        targetID = try c.decodeIfPresent(Int64.self, forKey: .targetID) ?? 0
        sessionTitle = try c.decodeIfPresent(String.self, forKey: .sessionTitle) ?? ""
        day = try c.decodeIfPresent(String.self, forKey: .day) ?? ""
        items = try c.decodeIfPresent([Item].self, forKey: .items) ?? []
    }
}

/// A merge that waits for the owner (#2730's card).
public struct OrchestratorMerge: Decodable, Equatable, Sendable {
    public struct Card: Decodable, Equatable, Sendable {
        /// The PR number; 0 = a task under an umbrella with no PR; -1 = the PR is unknown.
        public let pr: Int
        public let base: String
        public let branch: String
        public let title: String
        public let hasCI: Bool
        /// The pull request's page as the tower's last pass saw it; nil hides Open PR.
        public let prURL: URL?
        /// Set when Watchman looked for the merge and did not find it.
        public let notLandedAt: String
        /// "Settle anyway" waits: git could not say which repository the umbrella task is in
        /// (`OrchestratorMerge.heldSettleLine`).
        public let settleHeld: Bool
        /// Why the merge is the owner's though the setting leaves it to Watchman (`WatchmanMergeReason`); "" = the
        /// setting, also from an older tower.
        public let reason: String

        public init(
            pr: Int,
            base: String,
            branch: String,
            title: String,
            hasCI: Bool = false,
            prURL: URL? = nil,
            notLandedAt: String = "",
            settleHeld: Bool = false,
            reason: String = ""
        ) {
            self.pr = pr
            self.prURL = prURL
            self.base = base
            self.branch = branch
            self.title = title
            self.hasCI = hasCI
            self.notLandedAt = notLandedAt
            self.settleHeld = settleHeld
            self.reason = reason
        }

        enum CodingKeys: String, CodingKey {
            case pr, base, branch, title, reason
            case hasCI = "has_ci"
            case prURL = "pr_url"
            case notLandedAt = "not_landed_at"
            case settleHeld = "settle_held"
        }

        public init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            pr = try c.decodeIfPresent(Int.self, forKey: .pr) ?? -1
            base = try c.decodeIfPresent(String.self, forKey: .base) ?? ""
            branch = try c.decodeIfPresent(String.self, forKey: .branch) ?? ""
            title = try c.decodeIfPresent(String.self, forKey: .title) ?? ""
            hasCI = try c.decodeIfPresent(Bool.self, forKey: .hasCI) ?? false
            prURL = Self.webURL(try c.decodeIfPresent(String.self, forKey: .prURL))
            notLandedAt = try c.decodeIfPresent(String.self, forKey: .notLandedAt) ?? ""
            settleHeld = try c.decodeIfPresent(Bool.self, forKey: .settleHeld) ?? false
            // Only a string is a reason: another type must not cost the owner the card.
            reason = (try? c.decodeIfPresent(String.self, forKey: .reason)) ?? ""
        }

        /// Only an http(s) page with a host opens: anything else in the record is no link.
        static func webURL(_ text: String?) -> URL? {
            guard let text, let url = URL(string: text), ["https", "http"].contains(url.scheme?.lowercased() ?? ""),
                  url.host?.isEmpty == false
            else { return nil }
            return url
        }
    }

    public let itemID: Int64
    public let sessionID: Int64
    public let targetID: Int64
    public let card: Card
    /// `check` or `settle` while the owner's tap waits for the next pass; "" otherwise.
    public let ask: String

    /// Why a "Settle anyway" has not settled yet, in the Mac's words; nil when none is held.
    public var heldSettleLine: String? { WatchmanHeldSettle.line(ask: ask, held: card.settleHeld) }

    public init(itemID: Int64, sessionID: Int64, targetID: Int64 = 0, card: Card, ask: String = "") {
        self.itemID = itemID
        self.sessionID = sessionID
        self.targetID = targetID
        self.card = card
        self.ask = ask
    }

    enum CodingKeys: String, CodingKey {
        case itemID = "item_id"
        case sessionID = "session_id"
        case targetID = "target_id"
        case card, ask
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        itemID = try c.decode(Int64.self, forKey: .itemID)
        sessionID = try c.decodeIfPresent(Int64.self, forKey: .sessionID) ?? 0
        targetID = try c.decodeIfPresent(Int64.self, forKey: .targetID) ?? 0
        card = try c.decode(Card.self, forKey: .card)
        ask = try c.decodeIfPresent(String.self, forKey: .ask) ?? ""
    }
}

public enum OrchestratorFeed {
    /// The record's entries by the hub's sort key (its time first; an entry without one by `at`, then `id`); an id
    /// the record repeats shows once. A missing or unreadable record has none.
    public static func entries(_ record: OrchestratorRecord?) -> [OrchestratorEntry] {
        var seen = Set<String>()
        return (record?.entries ?? []).filter { seen.insert($0.id).inserted }.sorted(by: precedes)
    }

    /// One total order, also when only some entries carry a key: the time first (the key's leading nanoseconds, else
    /// `at`), then the key ("" first), then the id. With keys on both sides it is the hub's key order.
    static func precedes(_ a: OrchestratorEntry, _ b: OrchestratorEntry) -> Bool {
        let (ta, tb) = (time(a), time(b))
        if ta != tb { return ta < tb }
        if a.sortKey != b.sortKey { return a.sortKey < b.sortKey }
        return a.id < b.id
    }

    /// Floored seconds and the non-negative nanoseconds within them, one split for both paths: no product that can
    /// overflow for a far-off `at`.
    private static func time(_ entry: OrchestratorEntry) -> (Int64, Int64) {
        if let head = entry.sortKey.split(separator: ".", maxSplits: 1).first, let ns = Int64(head) {
            // Floored like the keyless path below: before 1970 the fraction stays non-negative.
            let (seconds, fraction) = ns.quotientAndRemainder(dividingBy: 1_000_000_000)
            return fraction < 0 ? (seconds - 1, fraction + 1_000_000_000) : (seconds, fraction)
        }
        let seconds = entry.at.timeIntervalSince1970.rounded(.down)
        let micros = ((entry.at.timeIntervalSince1970 - seconds) * 1_000_000).rounded()
        return (Int64(exactly: seconds) ?? (seconds < 0 ? .min : .max), Int64(micros) * 1000)
    }
}

/// The tower's times: RFC 3339, with or without a fraction.
public enum OrchestratorTime {
    public static func parse(_ text: String) -> Date? {
        guard !text.isEmpty else { return nil }
        if let date = try? Date.ISO8601FormatStyle(includingFractionalSeconds: true).parse(text) { return date }
        return try? Date.ISO8601FormatStyle().parse(text)
    }
}
