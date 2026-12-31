import Foundation
import GRDB

/// One row of `session_decisions` (spec 2026-12-04-session-decisions, board
/// #2640): a choice a workbench session made for the owner, with why and
/// what happens if it is wrong. Go's `record_decision` is the only writer;
/// the Desktop only reads (SDEC-02), so there is no persistence conformance.
/// `sessionTitle` and `targetTitle` are joined in: nil when the session or
/// target row is gone (`ON DELETE SET NULL`).
package struct SessionDecision: FetchableRecord, Decodable, Identifiable, Equatable, Sendable {
    /// Who settled it, computed by Go at write (SDEC-01).
    package enum DecidedBy: String, Decodable, Sendable {
        case owner, watchman, agent
    }

    package let id: Int64
    package let workbenchID: Int64
    package let sessionID: Int64?
    package let targetID: Int64?
    package let askID: Int64?
    package let decidedBy: DecidedBy
    package let decision: String
    package let why: String
    package let ifWrong: String
    /// The owner's terminal words that settled it; empty = none.
    package let ownerQuote: String
    package let createdAt: String
    package let sessionTitle: String?
    package let targetTitle: String?

    package init(
        id: Int64,
        workbenchID: Int64,
        sessionID: Int64?,
        targetID: Int64?,
        askID: Int64?,
        decidedBy: DecidedBy,
        decision: String,
        why: String,
        ifWrong: String,
        ownerQuote: String,
        createdAt: String,
        sessionTitle: String?,
        targetTitle: String?
    ) {
        self.id = id
        self.workbenchID = workbenchID
        self.sessionID = sessionID
        self.targetID = targetID
        self.askID = askID
        self.decidedBy = decidedBy
        self.decision = decision
        self.why = why
        self.ifWrong = ifWrong
        self.ownerQuote = ownerQuote
        self.createdAt = createdAt
        self.sessionTitle = sessionTitle
        self.targetTitle = targetTitle
    }

    /// This decision as a removed session's: no session title.
    package func withSessionRemoved() -> Self {
        Self(
            id: id, workbenchID: workbenchID, sessionID: sessionID, targetID: targetID, askID: askID,
            decidedBy: decidedBy, decision: decision, why: why, ifWrong: ifWrong, ownerQuote: ownerQuote,
            createdAt: createdAt, sessionTitle: nil, targetTitle: targetTitle
        )
    }

    /// The owner's words on one line, for a row that shows one line: a quote of
    /// several lines (a whole message from the Watchman chat) with each run of
    /// line breaks as one space. For display only; `ownerQuote` is the text.
    package var ownerQuoteLine: String {
        ownerQuote.split(whereSeparator: \.isNewline)
            .map { $0.trimmingCharacters(in: .whitespaces) }
            .filter { !$0.isEmpty }
            .joined(separator: " ")
    }

    enum CodingKeys: String, CodingKey {
        case id, decision, why
        case workbenchID = "workbench_id"
        case sessionID = "session_id"
        case targetID = "target_id"
        case askID = "ask_id"
        case decidedBy = "decided_by"
        case ifWrong = "if_wrong"
        case ownerQuote = "owner_quote"
        case createdAt = "created_at"
        case sessionTitle = "session_title"
        case targetTitle = "target_title"
    }
}

/// A session the workbench-wide list can narrow to: one that recorded a
/// decision and still exists.
package struct SessionDecisionSessionOption: FetchableRecord, Decodable, Identifiable, Equatable, Sendable {
    package let id: Int64
    package let title: String

    package init(id: Int64, title: String) {
        self.id = id
        self.title = title
    }
}

/// Where a decisions list reads from: one session's Session tab, a target's
/// panel, or the workbench page.
package enum SessionDecisionScope: Hashable, Sendable {
    case session(Int64)
    case target(Int64)
    case workbench(Int64)
}
