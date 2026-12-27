import Foundation
import GRDB
import WatchtowerInterface

/// One wait point Watchman handled for the owner (`watchman_items`, 00202;
/// Go `db.WatchmanItem`). The journal reads it; only the feedback columns
/// are ever written from the Desktop (`WatchmanFeedbackQueries`). Times are RFC 3339
/// UTC, as Go writes them (`wmTime`).
package struct WatchmanItem: Identifiable, Equatable, Sendable, FetchableRecord {
    package var id: Int64
    package var workbenchID: Int64
    /// The workbench's name (`projects.name`); empty when the row is gone.
    package var workbenchName: String
    /// 0 = none.
    package var sessionID: Int64
    /// The session's title (`terminal_sessions.title`); empty when it has
    /// none or the row is gone. A stall card is titled by it.
    package var sessionTitle: String
    /// The session's row is still there (the journal's join found it); a
    /// read without the join counts it as there.
    package var sessionExists: Bool
    package var targetID: Int64
    /// `ask`, `review_doc`, `check`, `handover`, `permission`, `review_code`, `guard`, `stall`, `merge`, `relevance`, `drive` (00215).
    package var kind: String
    /// `queued`, `deciding`, `waiting_fix`, `done`.
    package var state: String
    /// `''`, `answered`, `handed`, `parked`, `owner_first`, `approved`, `changes`, `superseded`, `merged`, `deferred_to_end`, `overridden`.
    package var outcome: String
    package var question: String
    package var choice: String
    package var rationale: String
    package var precedentIDs: [Int64]
    package var confidence: String
    package var category: String
    package var unsure: Bool
    package var parkReason: String
    /// How the answer reached the session; `no_session` = it had ended.
    package var delivery: String
    /// A step after the answer that is still owed or failed (`error`; a
    /// "Continue" handover's session start).
    package var errorText: String
    package var costUSD: Double
    package var createdAt: Date
    package var decidedAt: Date?
    /// `''`, `ok`, `corrected`.
    package var feedback: String
    /// The owner's correction (`feedback = 'corrected'`).
    package var feedbackText: String
    /// When the owner judged it, on the Mac or the phone.
    package var feedbackAt: Date?
    package var checkDoneAt: Date?
    /// The owner marked a waiting (parked, handed) item done.
    package var ownerDoneAt: Date?
    /// The owner's correction reached a session (typed, or a new session).
    package var correctionSentAt: Date?
    /// The phone that judged it (its hub device id, 00229); "" = this Mac. The courier types only a phone's
    /// correction, and only while that phone may type into sessions.
    package var feedbackDevice: String
    /// Why the courier did not send a phone's correction (00229); "" = none stored. Cleared when it is sent.
    package var correctionProblem: String
    /// Merge items (00215): the PR head the review approved.
    package var approvedHead: String
    /// Merge items: why the PR was sent back for a fix, and the head it was
    /// asked at.
    package var fixReason: String
    package var fixHead: String
    /// Merge items: fix requests so far (at most 3).
    package var fixRequests: Int
    /// Merge items: when the latest fix was requested (the 6 h wait counts from it).
    package var fixRequestedAt: Date?
    /// Guard items (00259): the call can be answered by its key, its redacted text, and a stopped merge's pull request
    /// as JSON; "" = none.
    package var hasGuardKey: Bool
    package var guardText: String
    package var mergePR: String
    /// The item's session finished or is gone: a pass, which belongs to one session, would never be used.
    package var sessionEnded: Bool
    /// Undo may reopen this relevance close's task (`WatchmanFeedbackQueries.undoEligibleSQL`), as read.
    package var undoable: Bool

    package init(
        id: Int64,
        workbenchID: Int64 = 1,
        workbenchName: String = "",
        sessionID: Int64 = 0,
        sessionTitle: String = "",
        sessionExists: Bool = true,
        targetID: Int64 = 0,
        kind: String = "ask",
        state: String = "done",
        outcome: String = "answered",
        question: String = "",
        choice: String = "",
        rationale: String = "",
        precedentIDs: [Int64] = [],
        confidence: String = "",
        category: String = "",
        unsure: Bool = true,
        parkReason: String = "",
        delivery: String = "",
        errorText: String = "",
        costUSD: Double = 0,
        createdAt: Date,
        decidedAt: Date? = nil,
        feedback: String = "",
        feedbackText: String = "",
        feedbackAt: Date? = nil,
        checkDoneAt: Date? = nil,
        ownerDoneAt: Date? = nil,
        correctionSentAt: Date? = nil,
        feedbackDevice: String = "",
        correctionProblem: String = "",
        approvedHead: String = "",
        fixReason: String = "",
        fixHead: String = "",
        fixRequests: Int = 0,
        fixRequestedAt: Date? = nil,
        undoable: Bool = false,
        hasGuardKey: Bool = false,
        guardText: String = "",
        mergePR: String = "",
        sessionEnded: Bool = false
    ) {
        self.id = id
        self.workbenchID = workbenchID
        self.workbenchName = workbenchName
        self.sessionID = sessionID
        self.sessionTitle = sessionTitle
        self.sessionExists = sessionExists
        self.targetID = targetID
        self.kind = kind
        self.state = state
        self.outcome = outcome
        self.question = question
        self.choice = choice
        self.rationale = rationale
        self.precedentIDs = precedentIDs
        self.confidence = confidence
        self.category = category
        self.unsure = unsure
        self.parkReason = parkReason
        self.delivery = delivery
        self.errorText = errorText
        self.costUSD = costUSD
        self.createdAt = createdAt
        self.decidedAt = decidedAt
        self.feedback = feedback
        self.feedbackText = feedbackText
        self.feedbackAt = feedbackAt
        self.checkDoneAt = checkDoneAt
        self.ownerDoneAt = ownerDoneAt
        self.correctionSentAt = correctionSentAt
        self.feedbackDevice = feedbackDevice
        self.correctionProblem = correctionProblem
        self.approvedHead = approvedHead
        self.fixReason = fixReason
        self.fixHead = fixHead
        self.fixRequests = fixRequests
        self.fixRequestedAt = fixRequestedAt
        self.undoable = undoable
        self.hasGuardKey = hasGuardKey
        self.guardText = guardText
        self.mergePR = mergePR
        self.sessionEnded = sessionEnded
    }

    package init(row: Row) throws {
        id = row["id"]
        workbenchID = row["workbench_id"]
        workbenchName = row["workbench_name"] ?? ""
        sessionID = row["session_id"] ?? 0
        sessionTitle = row["session_title"] ?? ""
        sessionExists = (row["session_exists"] as Int64? ?? 1) != 0
        targetID = row["target_id"] ?? 0
        kind = row["kind"]
        state = row["state"]
        outcome = row["outcome"]
        question = row["question"]
        choice = row["choice"]
        rationale = row["rationale"]
        let precedents: String = row["precedent_ids"] ?? "[]"
        precedentIDs = Self.decodePrecedents(precedents)
        confidence = row["confidence"]
        category = row["category"]
        unsure = (row["unsure"] as Int64? ?? 1) != 0
        parkReason = row["park_reason"]
        delivery = row["delivery"]
        errorText = row["error"] ?? ""
        costUSD = row["cost_usd"]
        let created: String = row["created_at"]
        guard let createdAt = AutomationDates.parse(created) else {
            throw WatchmanItemError.badTime(column: "created_at", value: created)
        }
        self.createdAt = createdAt
        decidedAt = AutomationDates.parse(row["decided_at"])
        feedback = row["feedback"]
        feedbackText = row["feedback_text"] ?? ""
        feedbackAt = AutomationDates.parse(row["feedback_at"])
        checkDoneAt = AutomationDates.parse(row["check_done_at"])
        ownerDoneAt = AutomationDates.parse(row["owner_done_at"])
        correctionSentAt = AutomationDates.parse(row["correction_sent_at"])
        feedbackDevice = row["feedback_device"] ?? ""
        correctionProblem = row["correction_problem"] ?? ""
        approvedHead = row["approved_head"] ?? ""
        fixReason = row["fix_reason"] ?? ""
        fixHead = row["fix_head"] ?? ""
        fixRequests = row["fix_requests"] ?? 0
        fixRequestedAt = AutomationDates.parse(row["fix_requested_at"])
        hasGuardKey = (row["has_guard_key"] as Int64? ?? 0) != 0
        guardText = row["guard_text"] ?? ""
        mergePR = row["merge_pr"] ?? ""
        sessionEnded = (row["session_ended"] as Int64? ?? 0) != 0
        undoable = (row["undo_ok"] as Int64? ?? 0) != 0
    }

    /// Malformed `precedent_ids` JSON is logged once per launch (never its
    /// text) and reads as no precedents.
    nonisolated(unsafe) private static var loggedBadPrecedents = false
    private static let logLock = NSLock()

    private static func decodePrecedents(_ text: String) -> [Int64] {
        if text.isEmpty { return [] }
        if let ids = try? JSONDecoder().decode([Int64].self, from: Data(text.utf8)) { return ids }
        logLock.lock()
        defer { logLock.unlock() }
        if !loggedBadPrecedents {
            loggedBadPrecedents = true
            NSLog("WatchmanItem: a precedent_ids column is not a JSON id list; its precedents are not shown")
        }
        return []
    }

    /// The `error` values of a "Continue" handover whose session start is
    /// still owed (Go `db.WatchmanStartPending`, `db.WatchmanStartClaimed`,
    /// pinned by `internal/db/testdata/watchman_start_markers.golden`): not a
    /// failure the owner sees.
    package static let startOwedErrors = ["next session not started yet", "next session starting"]

    /// Parked or handed back, or a handover whose next session did not
    /// start: the owner has to act. A guard item (`isGuard`) waits only when
    /// parked: a check, open or answered, and a rewrite never do.
    package var waitsForOwner: Bool {
        if hasFailedStep { return ownerDoneAt == nil }
        return isWaitingKind && feedback.isEmpty && ownerDoneAt == nil
    }

    /// Parked or handed back, whether or not the owner has dealt with it.
    package var isWaitingKind: Bool {
        state == "done" && (outcome == "parked" || outcome == "handed")
    }

    /// An answered handover whose session start failed for good (its error
    /// is set and no longer an owed start).
    package var hasFailedStep: Bool {
        kind == "handover" && state == "done" && outcome == "answered"
            && !errorText.isEmpty && !Self.startOwedErrors.contains(errorText)
    }

    /// A finished decision of the twin's that OK and Correct… may be written
    /// on (`WatchmanFeedbackQueries.judgeableSQL`).
    package var isJudgeable: Bool {
        WatchmanTwinDecision.isDecision(state: state, kind: kind, outcome: outcome, choice: choice)
    }

    /// A call the guard hook stopped. Parked, it is the owner's; answered, it
    /// is a command allowed, refused or sent back, never a decision to judge.
    package var isGuard: Bool { kind == "guard" }

    /// A command that was handled, never a decision to judge or count: a guard
    /// item, or a permission prompt sent back to be rewritten (Go's
    /// `watchmanSentBackSQL`).
    package var isCommand: Bool { isGuard || WatchmanTwinDecision.isSentBack(kind: kind, choice: choice) }

    /// The item moves the journal to its night (Go's
    /// `watchmanStartsNightClause`): any but a command Watchman checks or
    /// sends back.
    package var startsNight: Bool { !isCommand || outcome == "parked" }

    /// What became of a stopped command, or of a prompt sent back, once
    /// answered (Go's `db.WatchmanShownChoiceSQL`); nil while open, when it waits for the
    /// owner, and for any other kind.
    package var guardTitle: String? {
        guard isCommand, state == "done", outcome == "answered" else { return nil }
        return switch choice {
        case "allow": "Command allowed once"
        case "rewrite": "Command sent back to rewrite"
        default: errorText.isEmpty ? "Command refused" : "Command not checked"
        }
    }

    /// The SQL twin of `hasFailedStep` (alias-free columns), built from
    /// `startOwedErrors`.
    package static let failedStepSQL =
        "(kind = 'handover' AND outcome = 'answered' AND error != '' AND error NOT IN (\(startOwedSQLList)))"

    /// The SQL twin of `waitsForOwner` (alias-free columns): Go's
    /// `WatchmanWaitingClause`.
    package static let waitingSQL = """
        (state = 'done' AND owner_done_at IS NULL AND ((outcome IN ('parked', 'handed') AND feedback = '') \
        OR \(failedStepSQL)))
        """

    private static let startOwedSQLList = startOwedErrors
        .map { "'" + $0.replacingOccurrences(of: "'", with: "''") + "'" }
        .joined(separator: ", ")

    /// The owner corrected it and the correction never reached a session.
    package var correctionUnsent: Bool {
        feedback == "corrected" && correctionSentAt == nil
    }

    /// The `correction_problem` of a correction its session did not confirm (P25): it may have been sent, so it is
    /// never offered for a second send, on this Mac or on the phone (Go twin `db.WatchmanCorrectionUnconfirmed`).
    package static let unconfirmedCorrection =
        "the session did not confirm it: it may have been sent, so look at its terminal"

    /// The correction may have been sent, with nothing to confirm it (`unconfirmedCorrection`; Go twin
    /// `db.WatchmanCorrectionMayHaveGone`). A reason stored before that sentence existed counts too.
    package var correctionUnconfirmed: Bool {
        correctionUnsent && (correctionProblem == Self.unconfirmedCorrection
            || (correctionProblem.hasPrefix("the line to session ")
                && correctionProblem.hasSuffix(" was cut off and may be in its prompt")))
    }

    /// An armed session that stopped and did not go on after Watchman's
    /// pings (tuning spec §4b): parked to the owner, never a decision.
    package var isStall: Bool { kind == "stall" }

    /// What Watchman did on its own after a review: a merge, a task check
    /// (it closed a task) or a target's entry. Not a question it answered:
    /// no OK or Correct….
    package var isAutofinish: Bool { kind == "merge" || kind == "relevance" || kind == "drive" }

    /// Undo is offered on a task Watchman closed that nobody has moved since.
    package var canUndo: Bool { kind == "relevance" && undoable }

    /// A check Watchman passed on that nobody has run since.
    package var isCheckNobodyRan: Bool {
        kind == "check" && state == "done" && checkDoneAt == nil
    }
}

package enum WatchmanItemError: Error, Equatable {
    /// A time column Go always writes as RFC 3339 did not parse.
    case badTime(column: String, value: String)
}

/// One night of the journal: 12:00 local to 12:00 the next day (spec §10),
/// its items grouped by what the owner needs from them.
package struct WatchmanNight: Identifiable, Equatable, Sendable {
    /// The night's start, 12:00 local.
    package var date: Date
    /// Parked and handed items the owner has not acknowledged.
    package var waiting: [WatchmanItem]
    /// Checks Watchman passed on that nobody has run.
    package var checks: [WatchmanItem]
    /// Items the owner answered before the twin (`owner_first`), or whose ask
    /// was withdrawn after the twin decided it (`superseded`): not decisions.
    package var ownerFirst: [WatchmanItem]
    /// The other finished items: the twin's decisions.
    package var decided: [WatchmanItem]
    /// Stopped commands Watchman or the guard answered (`guardTitle`): listed, never counted as decisions.
    package var commands: [WatchmanItem]
    /// Items still queued or being decided.
    package var pending: [WatchmanItem]
    /// The spans the Mac slept through during the night.
    package var gaps: [ClosedRange<Date>]
    /// What the night's decisions cost.
    package var costUSD: Double

    package var id: Date { date }

    package init(
        date: Date,
        waiting: [WatchmanItem] = [],
        checks: [WatchmanItem] = [],
        ownerFirst: [WatchmanItem] = [],
        decided: [WatchmanItem] = [],
        commands: [WatchmanItem] = [],
        pending: [WatchmanItem] = [],
        gaps: [ClosedRange<Date>] = [],
        costUSD: Double = 0
    ) {
        self.date = date
        self.waiting = waiting
        self.checks = checks
        self.ownerFirst = ownerFirst
        self.decided = decided
        self.commands = commands
        self.pending = pending
        self.gaps = gaps
        self.costUSD = costUSD
    }

    /// Every item of the night, in creation order.
    package var items: [WatchmanItem] {
        (waiting + checks + ownerFirst + decided + commands + pending).sorted { ($0.createdAt, $0.id) < ($1.createdAt, $1.id) }
    }

    /// Commands Watchman checks or sent back are all it has: it is listed, but the journal does not open on it.
    package var hasOnlyCommands: Bool { !items.contains(where: \.startsNight) }

    /// The night with only `workbench`'s items (nil = all); the gaps and
    /// the cost follow the items kept.
    package func scoped(to workbench: Int64?) -> Self {
        guard let workbench else { return self }
        func keep(_ items: [WatchmanItem]) -> [WatchmanItem] { items.filter { $0.workbenchID == workbench } }
        var night = self
        night.waiting = keep(waiting)
        night.checks = keep(checks)
        night.ownerFirst = keep(ownerFirst)
        night.decided = keep(decided)
        night.commands = keep(commands)
        night.pending = keep(pending)
        night.costUSD = night.items.reduce(0) { $0 + $1.costUSD }
        return night
    }

    /// The start of the night `date` falls in: 12:00 of its day, or of the
    /// day before when it is earlier than noon.
    /// Built from calendar components, so a day with a DST change still
    /// starts and ends its night at 12:00 local.
    package static func start(of date: Date, calendar: Calendar) -> Date {
        let noon = noon(of: date, calendar: calendar)
        guard date < noon else { return noon }
        let dayBefore = calendar.date(byAdding: .day, value: -1, to: date) ?? date
        return Self.noon(of: dayBefore, calendar: calendar)
    }

    /// The end of the night that starts at `start`: the next night's start.
    package static func end(of start: Date, calendar: Calendar) -> Date {
        let nextDay = calendar.date(byAdding: .day, value: 1, to: start) ?? start.addingTimeInterval(86_400)
        return noon(of: nextDay, calendar: calendar)
    }

    private static func noon(of date: Date, calendar: Calendar) -> Date {
        calendar.date(bySettingHour: 12, minute: 0, second: 0, of: date) ?? date
    }
}

/// The counts the Home row and the Inbox entry show for one night.
package struct WatchmanNightCounts: Equatable, Sendable {
    package var start: Date
    package var decided: Int
    package var unsure: Int
    package var waiting: Int
    /// Merges that wait for the owner (`WatchmanJournalQueries.ownerMerges`),
    /// any night's: Home's merges part.
    package var merges = 0

    package init(start: Date, decided: Int, unsure: Int, waiting: Int) {
        self.start = start
        self.decided = decided
        self.unsure = unsure
        self.waiting = waiting
    }

    package init(_ night: WatchmanNight) {
        self.init(start: night.date, decided: night.decided.count, unsure: night.decided.filter(\.unsure).count,
                  waiting: night.waiting.count)
    }
}
