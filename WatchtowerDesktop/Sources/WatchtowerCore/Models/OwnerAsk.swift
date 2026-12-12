import Foundation
import WatchtowerChatText
import GRDB

/// `folder` (00209): the agent suggests putting a folder on the bench
/// (`suggest_workbench_folder`). A kind this build does not know makes the
/// row unreadable — named beside the list (`OwnerAskRows`), never shown as
/// another kind.
package enum OwnerAskKind: String, Codable, CaseIterable, Sendable {
    case review, check, question, folder
}

/// `open` → `answered` is the Desktop's only write; Go writes the rest
/// (spec 2026-10-03 Part 2, "Writers").
package enum OwnerAskStatus: String, Codable, CaseIterable, Sendable {
    case open, answered, delivered, withdrawn
}

/// How the owner answers an ask (spec 2026-10-10 Part 3): `quick` with one
/// tap in the banner or the stack, `full` in the drawer. Go classifies it
/// once, when the ask is filed; the Desktop only reads the column.
package enum OwnerAskLevel: String, Codable, CaseIterable, Sendable {
    case quick, full
}

/// Who filed an ask: the agent through `ask_owner`, or Watchtower raising
/// the agent's unanswered terminal question (`chat`).
package enum OwnerAskOrigin: String, Codable, CaseIterable, Sendable {
    case agent, chat
}

/// One `focus` item: what the agent wants looked at, on a review optionally
/// tied to a heading or a quoted passage of the snapshot.
package struct OwnerAskFocus: Hashable, Sendable {
    package let text: String
    package let heading: String
    package let quote: String

    package init(text: String, heading: String = "", quote: String = "") {
        self.text = text
        self.heading = heading
        self.quote = quote
    }
}

/// One item of a `check` ask's checklist.
package struct OwnerAskCheckItem: Identifiable, Equatable, Sendable {
    package let id: String
    package let text: String
    package let hint: String

    package init(id: String, text: String, hint: String = "") {
        self.id = id
        self.text = text
        self.hint = hint
    }
}

/// `owner_asks.payload`, as Go's `asks.Payload` stores it. Go omits empty
/// optional fields; the questions decode through `ChatQuestionParser`, the
/// card the owner answers them with.
package struct OwnerAskPayload: Equatable, Sendable {
    package let focus: [OwnerAskFocus]
    package let questions: [ChatQuestion]
    package let checklist: [OwnerAskCheckItem]

    package init(focus: [OwnerAskFocus] = [], questions: [ChatQuestion] = [], checklist: [OwnerAskCheckItem] = []) {
        self.focus = focus
        self.questions = questions
        self.checklist = checklist
    }

    package static func decode(_ json: String) throws -> Self {
        let data = Data(json.utf8)
        let raw = try JSONDecoder().decode(Raw.self, from: data)
        var questions: [ChatQuestion] = []
        if raw.questions > 0 {
            // Go validated them on `ask_owner`; a card Swift refuses is a
            // broken row, not an ask without questions.
            guard let card = ChatQuestionParser.decodeOwnerAskQuestions(data) else {
                throw DecodingError.dataCorrupted(.init(codingPath: [], debugDescription: "payload questions are not a valid card"))
            }
            questions = card.questions
        }
        return Self(
            focus: raw.focus.map { OwnerAskFocus(text: $0.text, heading: $0.heading ?? "", quote: $0.quote ?? "") },
            questions: questions,
            checklist: raw.checklist.enumerated().map { index, item in
                OwnerAskCheckItem(id: item.id.flatMap { $0.isEmpty ? nil : $0 } ?? String(index + 1),
                                  text: item.text, hint: item.hint ?? "")
            }
        )
    }

    private struct Raw: Decodable {
        let focus: [RawFocus]
        let questions: Int
        let checklist: [RawCheckItem]

        enum CodingKeys: String, CodingKey { case focus, questions, checklist }

        init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            focus = try c.decodeIfPresent([RawFocus].self, forKey: .focus) ?? []
            // Counted only: the questions themselves are the card decoder's.
            questions = try c.decodeIfPresent([Ignored].self, forKey: .questions)?.count ?? 0
            checklist = try c.decodeIfPresent([RawCheckItem].self, forKey: .checklist) ?? []
        }
    }

    private struct RawFocus: Decodable {
        let text: String
        let heading: String?
        let quote: String?
    }

    private struct RawCheckItem: Decodable {
        let id: String?
        let text: String
        let hint: String?
    }

    private struct Ignored: Decodable {}
}

/// A `folder` ask's payload (spec §4 item 4, §6.7): the folder the agent
/// keeps working in, outside every folder of the bench.
package struct FolderSuggestionPayload: Decodable, Equatable, Sendable {
    /// The workbench the folder is on now, when it is another one's (the
    /// card then offers the merge, §6.13).
    package struct OtherBench: Decodable, Equatable, Sendable {
        package let id: Int64
        package let name: String

        package init(id: Int64, name: String) {
            self.id = id
            self.name = name
        }
    }

    /// The folder to put on the bench (absolute).
    package let path: String
    /// Its repository root, as the hook found it by walking up for `.git`.
    package let repoRoot: String
    /// How many tool calls touched it.
    package let touches: Int
    /// The agent's reason.
    package let why: String
    package let otherBench: OtherBench?

    package init(path: String, repoRoot: String = "", touches: Int = 0, why: String = "", otherBench: OtherBench? = nil) {
        self.path = path
        self.repoRoot = repoRoot
        self.touches = touches
        self.why = why
        self.otherBench = otherBench
    }

    enum CodingKeys: String, CodingKey {
        case path, touches, why
        case repoRoot = "repo_root"
        case otherBench = "other_bench"
    }

    package init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        path = try c.decode(String.self, forKey: .path)
        guard !path.isEmpty else {
            throw DecodingError.dataCorruptedError(forKey: .path, in: c, debugDescription: "a folder ask names no path")
        }
        repoRoot = try c.decodeIfPresent(String.self, forKey: .repoRoot) ?? ""
        touches = try c.decodeIfPresent(Int.self, forKey: .touches) ?? 0
        why = try c.decodeIfPresent(String.self, forKey: .why) ?? ""
        otherBench = try c.decodeIfPresent(OtherBench.self, forKey: .otherBench)
    }

    package static func decode(_ json: String) throws -> Self {
        try JSONDecoder().decode(Self.self, from: Data(json.utf8))
    }
}

/// An `owner_asks` row (migrations 00100, 00107): something the workbench
/// agent asked the owner — a review of a document snapshot, a manual check
/// or a question. Go writes it; the Desktop only answers it.
package struct OwnerAsk: FetchableRecord, Identifiable, Equatable, Sendable {
    package let id: Int64
    package let projectID: Int64
    /// The terminal session that filed it; nil for an external terminal or
    /// a session deleted since.
    package let sessionID: Int64?
    package let targetID: Int64?
    package let kind: OwnerAskKind
    package let level: OwnerAskLevel
    package let origin: OwnerAskOrigin
    /// When the agent asked the question in the terminal (`agent_state_at`
    /// layout), kept raw; empty unless `origin` is `chat`.
    package let chatAskedAt: String
    package let title: String
    package let summary: String
    /// A review re-round: what changed since `previousAskID`.
    package let changes: String
    package let payload: OwnerAskPayload
    /// A `folder` ask's suggestion; nil for every other kind.
    package let folderSuggestion: FolderSuggestionPayload?
    /// Relative to `docFolderID`'s folder, always.
    package let docPath: String
    /// The workbench folder `docPath` is relative to (00209); nil = the home
    /// folder (every ask filed before multi-folder benches).
    package let docFolderID: Int64?
    /// A review's document kind (00158): design, spec, plan or other;
    /// empty for other kinds and for asks filed before it. Only a spec or a plan
    /// gets a spec review.
    package let docType: String
    package let docSnapshot: String
    package let previousAskID: Int64?
    package let status: OwnerAskStatus
    /// `agent` or `superseded` on a withdrawn ask, else empty.
    package let withdrawnReason: String
    /// Nil until answered.
    package let answer: OwnerAskAnswer?
    package let createdAt: String
    package let answeredAt: String
    package let deliveredAt: String
    /// The automation run that filed it through `ask()` (00122); nil = an
    /// agent's ask, or the run was deleted since.
    package let automationRunID: Int64?

    /// Throws on a kind, level, origin, status, payload or answer it cannot
    /// read: such a row is broken, and showing it as something else would
    /// answer the wrong ask.
    package init(row: Row) throws {
        id = row["id"]
        projectID = row["project_id"]
        sessionID = row["session_id"]
        targetID = row["target_id"]
        let kindValue: String = row["kind"] ?? ""
        guard let kind = OwnerAskKind(rawValue: kindValue) else {
            throw DecodingError.dataCorrupted(.init(codingPath: [], debugDescription: "unknown ask kind \(kindValue)"))
        }
        self.kind = kind
        let levelValue: String = row["level"] ?? ""
        guard let level = OwnerAskLevel(rawValue: levelValue) else {
            throw DecodingError.dataCorrupted(.init(codingPath: [], debugDescription: "unknown ask level \(levelValue)"))
        }
        self.level = level
        let originValue: String = row["origin"] ?? ""
        guard let origin = OwnerAskOrigin(rawValue: originValue) else {
            throw DecodingError.dataCorrupted(.init(codingPath: [], debugDescription: "unknown ask origin \(originValue)"))
        }
        self.origin = origin
        chatAskedAt = row["chat_asked_at"] ?? ""
        let statusValue: String = row["status"] ?? ""
        guard let status = OwnerAskStatus(rawValue: statusValue) else {
            throw DecodingError.dataCorrupted(.init(codingPath: [], debugDescription: "unknown ask status \(statusValue)"))
        }
        self.status = status
        title = row["title"] ?? ""
        summary = row["summary"] ?? ""
        changes = row["changes"] ?? ""
        let payloadJSON: String = row["payload"] ?? "{}"
        payload = try OwnerAskPayload.decode(payloadJSON)
        // A folder ask without its folder is a broken row, not an empty card.
        folderSuggestion = kind == .folder ? try FolderSuggestionPayload.decode(payloadJSON) : nil
        docPath = row["doc_path"] ?? ""
        docFolderID = row["doc_folder_id"]
        docType = row["doc_type"] ?? ""
        docSnapshot = row["doc_snapshot"] ?? ""
        previousAskID = row["previous_ask_id"]
        withdrawnReason = row["withdrawn_reason"] ?? ""
        let answerJSON: String = row["answer"] ?? ""
        answer = answerJSON.isEmpty ? nil : try OwnerAskAnswer.decode(answerJSON)
        createdAt = row["created_at"] ?? ""
        answeredAt = row["answered_at"] ?? ""
        deliveredAt = row["delivered_at"] ?? ""
        automationRunID = row["automation_run_id"]
    }

    package var isOpen: Bool { status == .open }

    /// Whether an answer may carry no verdict: a review with at least one
    /// question whose `docType` is none of design, spec and plan (other, or
    /// empty on a row filed before doc_type existed). Its questions are the
    /// decision; a design, spec or plan review always needs a verdict.
    /// Compared exactly, no trimming or case folding: the twin of Go's `asks.VerdictOptional`.
    package static func verdictOptional(kind: OwnerAskKind, docType: String, payload: OwnerAskPayload) -> Bool {
        kind == .review && !payload.questions.isEmpty && docType != "design" && docType != "spec" && docType != "plan"
    }

    /// `verdictOptional` for this ask.
    package var isVerdictOptional: Bool {
        Self.verdictOptional(kind: kind, docType: docType, payload: payload)
    }
}

/// An ask as a board target's detail card lists it: title and status only.
package struct OwnerAskListItem: FetchableRecord, Identifiable, Equatable, Sendable {
    package let id: Int64
    package let title: String
    package let status: String
    package let withdrawnReason: String

    package init(row: Row) {
        id = row["id"]
        title = row["title"] ?? ""
        status = row["status"] ?? ""
        withdrawnReason = row["withdrawn_reason"] ?? ""
    }

    /// The status as the card shows it; a withdrawn ask names why. A status
    /// this build does not know is shown as stored.
    package var statusLabel: String {
        switch OwnerAskStatus(rawValue: status) {
        case .open: "Open"
        case .answered: "Answered"
        case .delivered: "Delivered"
        case .withdrawn: withdrawnReason == "superseded" ? "Superseded" : "Withdrawn"
        case nil: status
        }
    }
}
