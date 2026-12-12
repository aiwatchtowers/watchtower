import Foundation
import WatchtowerSync

// The phone's reading of the orchestrator's hub records (orchestrator spec §5, §6.6): `orchestrator_feed-<wb>` (the
// Watchman log and the merge cards) and `orchestrator_chat-<wb>` (messages, action lines, Confirm and coach cards, the
// Now paragraph). Go writes both with `internal/hub/slices/sources/orchestrator.go`; the field names are its JSON tags,
// read with a plain decoder so `args_sha256` and `has_ci` keep their exact spelling.

/// One record, `orchestrator_feed` or `orchestrator_chat`. The chat-only fields are absent from a feed record.
public struct OrchestratorRecord: Equatable, Sendable {
    public let workbenchID: Int64
    public let conversationID: Int64?
    /// A chat turn holds the conversation now.
    public let turnRunning: Bool
    public let now: OrchestratorNow?
    /// Each entry this build knows, in the hub's order; an unknown kind or an entry that does not decode is left out.
    public let entries: [OrchestratorEntry]
    /// Older entries were left out to fit the record.
    public let more: Bool

    /// Nil for a missing or unreadable record.
    public static func decode(_ payload: Data?) -> Self? {
        guard let payload, let wire = try? JSONDecoder().decode(Wire.self, from: payload) else { return nil }
        return Self(
            workbenchID: wire.workbenchID, conversationID: wire.conversationID, turnRunning: wire.turnRunning ?? false,
            now: wire.now, entries: wire.entries.compactMap(\.entry), more: wire.more ?? false
        )
    }

    private struct Wire: Decodable {
        let workbenchID: Int64
        let conversationID: Int64?
        let turnRunning: Bool? // swiftlint:disable:this discouraged_optional_boolean
        let now: OrchestratorNow?
        let entries: [Lossy]
        let more: Bool? // swiftlint:disable:this discouraged_optional_boolean

        enum CodingKeys: String, CodingKey {
            case workbenchID = "workbench_id"
            case conversationID = "conversation_id"
            case turnRunning = "turn_running"
            case now, entries, more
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

/// The chat's Now paragraph.
public struct OrchestratorNow: Decodable, Equatable, Sendable {
    public let body: String
    /// The event it was built after ("after #5 finished"); "" = none named.
    public let trigger: String
    /// When it was built, as the tower wrote it; "" = never.
    public let builtAt: String
    public let error: String
    /// Background AI is paused: the paragraph is not rebuilt by itself (D16).
    public let paused: Bool
    /// The feed has an event at or after `builtAt`: the paragraph is behind it.
    public let stale: Bool

    public init(
        body: String, builtAt: String, trigger: String = "", error: String = "", paused: Bool = false, stale: Bool = false
    ) {
        self.body = body
        self.trigger = trigger
        self.builtAt = builtAt
        self.error = error
        self.paused = paused
        self.stale = stale
    }

    enum CodingKeys: String, CodingKey {
        case body, trigger
        case builtAt = "built_at"
        case error, paused, stale
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        body = try c.decodeIfPresent(String.self, forKey: .body) ?? ""
        trigger = try c.decodeIfPresent(String.self, forKey: .trigger) ?? ""
        builtAt = try c.decodeIfPresent(String.self, forKey: .builtAt) ?? ""
        error = try c.decodeIfPresent(String.self, forKey: .error) ?? ""
        paused = try c.decodeIfPresent(Bool.self, forKey: .paused) ?? false
        stale = try c.decodeIfPresent(Bool.self, forKey: .stale) ?? false
    }

    public var builtAtDate: Date? { OrchestratorTime.parse(builtAt) }
}

/// One feed entry. `sortKey` is the hub's order ("<at ns>.<kind rank>.<row>.<id>").
public struct OrchestratorEntry: Identifiable, Equatable, Sendable {
    public enum Body: Equatable, Sendable {
        case message(OrchestratorMessage)
        case action(OrchestratorAction)
        case watchman(OrchestratorWatchmanGroup)
        case merge(OrchestratorMerge)
        case coach(OrchestratorCoach)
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
        case message, action, watchman, merge, coach
    }

    /// Throws for an unknown kind, a kind without its body, or a time that does not parse.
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
        case "message": body = .message(try c.decode(OrchestratorMessage.self, forKey: .message))
        case "action": body = .action(try c.decode(OrchestratorAction.self, forKey: .action))
        case "watchman": body = .watchman(try c.decode(OrchestratorWatchmanGroup.self, forKey: .watchman))
        case "merge": body = .merge(try c.decode(OrchestratorMerge.self, forKey: .merge))
        case "coach": body = .coach(try c.decode(OrchestratorCoach.self, forKey: .coach))
        default:
            throw DecodingError.dataCorruptedError(forKey: .kind, in: c, debugDescription: "unknown kind")
        }
    }

    /// The local day the entry belongs to (a Watchman group carries its own).
    public func day(calendar: Calendar) -> String {
        if case let .watchman(group) = body, !group.day.isEmpty { return group.day }
        return OrchestratorTime.day(at, calendar: calendar)
    }
}

public struct OrchestratorMessage: Decodable, Equatable, Sendable {
    public let messageID: Int64
    /// `user` (the owner) or `assistant`.
    public let role: String
    public let text: String
    public let status: String
    public let turnID: String

    public init(messageID: Int64, role: String, text: String, status: String = "", turnID: String = "") {
        self.messageID = messageID
        self.role = role
        self.text = text
        self.status = status
        self.turnID = turnID
    }

    enum CodingKeys: String, CodingKey {
        case messageID = "message_id"
        case role, text, status
        case turnID = "turn_id"
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        messageID = try c.decode(Int64.self, forKey: .messageID)
        role = try c.decode(String.self, forKey: .role)
        text = try c.decodeIfPresent(String.self, forKey: .text) ?? ""
        status = try c.decodeIfPresent(String.self, forKey: .status) ?? ""
        turnID = try c.decodeIfPresent(String.self, forKey: .turnID) ?? ""
    }

    public var isOwner: Bool { role == "user" }
}

/// One tool call of the chat: an action line, or a Confirm card while `pending`.
public struct OrchestratorAction: Decodable, Equatable, Sendable {
    public struct Undo: Decodable, Equatable, Sendable {
        public let kind: String
        /// "" = not undone.
        public let undoneAt: String

        public init(kind: String, undoneAt: String = "") {
            self.kind = kind
            self.undoneAt = undoneAt
        }

        enum CodingKeys: String, CodingKey {
            case kind
            case undoneAt = "undone_at"
        }

        public init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            kind = try c.decode(String.self, forKey: .kind)
            undoneAt = try c.decodeIfPresent(String.self, forKey: .undoneAt) ?? ""
        }
    }

    /// What `result_json` says: the feed's sentence, a one-line diff of a setup edit, the session it names, how long
    /// a take-back can be undone, and a refusal's code with where it points (`setup_card`, `project_setup`).
    public struct Result: Decodable, Equatable, Sendable {
        public let line: String
        public let diff: String
        public let sessionID: Int64
        public let undoUntil: Date?
        public let refused: String
        public let open: String

        enum CodingKeys: String, CodingKey {
            case line, diff
            case sessionID = "session_id"
            case undoUntil = "undo_until"
            case refused, open
        }

        public init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            line = (try? c.decodeIfPresent(String.self, forKey: .line)) ?? ""
            diff = (try? c.decodeIfPresent(String.self, forKey: .diff)) ?? ""
            sessionID = (try? c.decodeIfPresent(Int64.self, forKey: .sessionID)) ?? 0
            undoUntil = (try? c.decodeIfPresent(String.self, forKey: .undoUntil)).flatMap(OrchestratorTime.parse)
            refused = (try? c.decodeIfPresent(String.self, forKey: .refused)) ?? ""
            open = (try? c.decodeIfPresent(String.self, forKey: .open)) ?? ""
        }
    }

    public let actionID: Int64
    public let tool: String
    public let argsJSON: String
    public let reason: String
    /// `pending`, `approved`, `executing`, `applied`, `rejected` or `failed`.
    public let status: String
    public let resultJSON: String
    public let error: String
    public let turnID: String
    public let cleared: Bool
    public let movedFrom: Int64
    public let undo: Undo?
    public let interrupted: String
    /// A pending action's: the Confirm card's answer pins it.
    public let argsSHA256: String

    public init(
        actionID: Int64,
        tool: String,
        argsJSON: String = "{}",
        reason: String = "",
        status: String,
        resultJSON: String = "",
        error: String = "",
        turnID: String = "",
        cleared: Bool = false,
        movedFrom: Int64 = 0,
        undo: Undo? = nil,
        interrupted: String = "",
        argsSHA256: String = ""
    ) {
        self.actionID = actionID
        self.tool = tool
        self.argsJSON = argsJSON
        self.reason = reason
        self.status = status
        self.resultJSON = resultJSON
        self.error = error
        self.turnID = turnID
        self.cleared = cleared
        self.movedFrom = movedFrom
        self.undo = undo
        self.interrupted = interrupted
        self.argsSHA256 = argsSHA256
    }

    enum CodingKeys: String, CodingKey {
        case actionID = "action_id"
        case tool
        case argsJSON = "args_json"
        case reason, status
        case resultJSON = "result_json"
        case error
        case turnID = "turn_id"
        case cleared
        case movedFrom = "moved_from"
        case undo, interrupted
        case argsSHA256 = "args_sha256"
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        actionID = try c.decode(Int64.self, forKey: .actionID)
        tool = try c.decode(String.self, forKey: .tool)
        argsJSON = try c.decodeIfPresent(String.self, forKey: .argsJSON) ?? ""
        reason = try c.decodeIfPresent(String.self, forKey: .reason) ?? ""
        status = try c.decode(String.self, forKey: .status)
        resultJSON = try c.decodeIfPresent(String.self, forKey: .resultJSON) ?? ""
        error = try c.decodeIfPresent(String.self, forKey: .error) ?? ""
        turnID = try c.decodeIfPresent(String.self, forKey: .turnID) ?? ""
        cleared = try c.decodeIfPresent(Bool.self, forKey: .cleared) ?? false
        movedFrom = try c.decodeIfPresent(Int64.self, forKey: .movedFrom) ?? 0
        undo = try c.decodeIfPresent(Undo.self, forKey: .undo)
        interrupted = try c.decodeIfPresent(String.self, forKey: .interrupted) ?? ""
        argsSHA256 = try c.decodeIfPresent(String.self, forKey: .argsSHA256) ?? ""
    }

    /// Nil when `result_json` is empty or not an object.
    public var result: Result? {
        guard !resultJSON.isEmpty else { return nil }
        return try? JSONDecoder().decode(Result.self, from: Data(resultJSON.utf8))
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

        /// A twin item it settled (the Mac's `WatchmanFeedbackQueries.isTwinDecision`: finished, not a check,
        /// answered, approved or sent back), or a decision it logged.
        public var isDecided: Bool {
            source == "decision"
                || (state == "done" && kind != "check" && ["answered", "approved", "changes"].contains(outcome))
        }
        /// An unsure decision: OK / Correct… are the owner's, on the Mac only (D21). Every item is journalled
        /// unsure (D43), so only a decision counts.
        public var isUnsure: Bool { unsure && isDecided }
        /// An unsure decision the owner has not judged yet: OK / Correct… still wait on the tower.
        public var owesFeedback: Bool { isUnsure && feedback.isEmpty }
        /// Parked: `outcome = 'parked'`, whatever its state (the item stays `done`).
        public var isParked: Bool { outcome == "parked" }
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

        public init(
            pr: Int, base: String, branch: String, title: String, hasCI: Bool = false, prURL: URL? = nil, notLandedAt: String = ""
        ) {
            self.pr = pr
            self.prURL = prURL
            self.base = base
            self.branch = branch
            self.title = title
            self.hasCI = hasCI
            self.notLandedAt = notLandedAt
        }

        enum CodingKeys: String, CodingKey {
            case pr, base, branch, title
            case hasCI = "has_ci"
            case prURL = "pr_url"
            case notLandedAt = "not_landed_at"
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

/// An open coach proposal of the workbench: Accept / Decline are the Mac's (D21).
public struct OrchestratorCoach: Decodable, Equatable, Sendable {
    public let proposalID: Int64
    public let title: String
    public let why: String

    public init(proposalID: Int64, title: String, why: String) {
        self.proposalID = proposalID
        self.title = title
        self.why = why
    }

    enum CodingKeys: String, CodingKey {
        case proposalID = "proposal_id"
        case title, why
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        proposalID = try c.decode(Int64.self, forKey: .proposalID)
        title = try c.decodeIfPresent(String.self, forKey: .title) ?? ""
        why = try c.decodeIfPresent(String.self, forKey: .why) ?? ""
    }
}

public enum OrchestratorFeed {
    /// Both records' entries in one list, by the hub's sort key (its time first; an entry without one by `at`,
    /// then `id`). A missing or unreadable record adds nothing, so the other one still shows; an entry in both
    /// shows once.
    public static func merge(log: Data?, chat: Data?) -> [OrchestratorEntry] {
        merge(logRecord: OrchestratorRecord.decode(log), chatRecord: OrchestratorRecord.decode(chat))
    }

    public static func merge(logRecord log: OrchestratorRecord?, chatRecord chat: OrchestratorRecord?) -> [OrchestratorEntry] {
        var seen = Set<String>()
        let all = ((log?.entries ?? []) + (chat?.entries ?? [])).filter { seen.insert($0.id).inserted }
        return all.sorted(by: precedes)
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

    /// `date`'s day as YYYY-MM-DD in `calendar`'s time zone.
    public static func day(_ date: Date, calendar: Calendar) -> String {
        let parts = calendar.dateComponents([.year, .month, .day], from: date)
        return String(format: "%04d-%02d-%02d", parts.year ?? 0, parts.month ?? 0, parts.day ?? 0)
    }
}
