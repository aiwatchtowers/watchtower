import Foundation
import Observation
import WatchtowerSync

/// The owner's OK and Correct… on Watchman's decisions, from the phone: one instance per hub, keyed by the decision's
/// Watchman item.
///
/// The tower's record is the truth. The Mac's journal and this phone judge the same decision on one predicate: the
/// first judgement wins, and a later different one is refused with the tower's sentence ("You already judged this
/// decision"); the same judgement sent again is applied again. A judgement waits in the outbox while the Mac sleeps
/// ("Sent — waits for your tower") and survives a relaunch there.
@MainActor
@Observable
public final class WatchmanFeedbackModel {
    /// What the app does for the model.
    public struct Link {
        /// Queues the action under `id`.
        let send: @MainActor (_ id: String, _ kind: ActionKind, _ entity: String, _ params: [String: JSONValue]) async throws -> Void
        /// Removes a failed row from the outbox.
        let dismiss: @MainActor (_ id: String) -> Void
        /// The sentence for a `send` that threw.
        let sendError: @MainActor (Error) -> String
        /// The sentence for an action the tower never got.
        let undelivered: @MainActor () -> String

        public init(
            send: @escaping @MainActor (_ id: String, _ kind: ActionKind, _ entity: String, _ params: [String: JSONValue]) async throws -> Void,
            dismiss: @escaping @MainActor (_ id: String) -> Void,
            sendError: @escaping @MainActor (Error) -> String,
            undelivered: @escaping @MainActor () -> String
        ) {
            self.send = send
            self.dismiss = dismiss
            self.sendError = sendError
            self.undelivered = undelivered
        }
    }

    /// Where one decision's judgement from here stands.
    public enum State: Equatable, Sendable {
        /// Tapped; the outbox does not have it yet.
        case sending(WatchmanFeedbackParams.Verdict, String)
        /// In the outbox: the tower has not answered.
        case waits(WatchmanFeedbackParams.Verdict, String)
        /// The tower stored it; shown until the record does.
        case applied(WatchmanFeedbackParams.Verdict, String)
        /// Not stored, and why.
        case failed(String)
    }

    private struct Entry {
        let id: String
        var state: State
        /// A row of the outbox, which Dismiss removes; a throw of `send` has none.
        var isRow: Bool
    }

    public static let kinds: Set<ActionKind> = [.watchmanFeedback]

    private var entries: [Int64: Entry] = [:]
    /// The decisions the records show, by item: a refusal of any other is a stray.
    private var shownItems: Set<Int64> = []
    /// Decisions the tower refused as judged already or not judgeable (`conflict` codes `judged`/`not_judgeable`):
    /// OK and Correct… stay off until the record shows them judged (or not judgeable), Dismiss or not — a judgement
    /// sent before that is only refused again.
    private var settledElsewhere: Set<Int64> = []
    /// Each decision's session, as the decision names it, else from the first record that showed it; kept after
    /// the record drops the decision (a Take back), so a stray refusal is drawn over its own session only.
    private var itemSessions: [Int64: Int64] = [:]
    @ObservationIgnored private var echoed: Set<String> = []
    @ObservationIgnored private var dismissedRows: Set<String> = []
    @ObservationIgnored private let link: Link
    @ObservationIgnored private(set) var sending: Task<Void, Never>?

    public init(link: Link) {
        self.link = link
    }

    public func state(of itemID: Int64) -> State? { entries[itemID]?.state }

    /// The judgement shown on a decision: the record's, else one from here on its way or applied.
    public func judgement(of decision: WatchmanSession.Decision) -> (verdict: String, text: String)? {
        if !decision.feedback.isEmpty { return (decision.feedback, decision.feedbackText) }
        switch entries[decision.itemID]?.state {
        case let .sending(verdict, text)?, let .waits(verdict, text)?, let .applied(verdict, text)?: return (verdict.rawValue, text)
        default: return nil
        }
    }

    /// OK and Correct… are offered on a twin's decision nobody judged, with nothing from here on its way.
    public func canJudge(_ decision: WatchmanSession.Decision) -> Bool {
        guard decision.isNew, !settledElsewhere.contains(decision.itemID) else { return false }
        if case .failed? = entries[decision.itemID]?.state { return true }
        return entries[decision.itemID] == nil
    }

    public func approve(_ decision: WatchmanSession.Decision) {
        send(decision, WatchmanFeedbackParams(verdict: .ok))
    }

    /// The most characters a correction has: a session line's (the tower's `MaxInputLength`).
    public static let correctionLimit = 4000
    /// The tower's byte cap on a correction (`watchmanCorrectionBytes`).
    static let correctionBytes = 4 * correctionLimit

    /// Whether `text`, trimmed, can go as a correction: not blank, within the tower's limits.
    public static func canSend(correction text: String) -> Bool {
        let trimmed = text.trimmingCharacters(in: .whitespacesAndNewlines)
        return !trimmed.isEmpty && trimmed.count <= correctionLimit && trimmed.utf8.count <= correctionBytes
    }

    /// A blank correction, or one over the limits, is not sent.
    public func correct(_ decision: WatchmanSession.Decision, text: String) {
        let trimmed = text.trimmingCharacters(in: .whitespacesAndNewlines)
        guard Self.canSend(correction: trimmed) else { return }
        send(decision, WatchmanFeedbackParams(verdict: .corrected, text: trimmed))
    }

    /// Hides a failure; its row leaves the outbox.
    public func dismissProblem(_ itemID: Int64) {
        guard let entry = entries[itemID], case .failed = entry.state else { return }
        entries[itemID] = nil
        guard entry.isRow else { return }
        dismissedRows.insert(entry.id)
        link.dismiss(entry.id)
    }

    // MARK: - What arrives

    /// The outbox's rows, in full, on every change.
    public func receive(rows: [PendingAction]) {
        let mine = rows.filter { Self.kinds.contains($0.action.kind) && !echoed.contains($0.id) }.sorted { $0.createdAt < $1.createdAt }
        var ids: Set<String> = []
        for row in mine {
            guard let itemID = row.action.entityID.flatMap(Int64.init) else { continue }
            ids.insert(row.id)
            if row.state == .failed {
                receiveFailed(row, itemID: itemID)
                continue
            }
            if let entry = entries[itemID], entry.id == row.id {
                if case let .sending(verdict, text) = entry.state { entries[itemID]?.state = .waits(verdict, text) }
                entries[itemID]?.isRow = true
            } else if let sent = try? WatchmanFeedbackParams(wireParams: row.action.params) {
                // From before a relaunch, or sent again from the Not delivered list.
                entries[itemID] = Entry(id: row.id, state: .waits(sent.verdict, sent.text), isRow: true)
            }
        }
        // A waiting row leaves the outbox only when the tower applied it; a failed one when it was dismissed or sent again.
        for (itemID, entry) in entries where entry.isRow && !ids.contains(entry.id) {
            switch entry.state {
            case let .waits(verdict, text): entries[itemID]?.state = .applied(verdict, text)
            case .failed: entries[itemID] = nil
            default: break
            }
        }
    }

    /// An `applied` echo of any action.
    public func receiveApplied(_ action: ActionRequestPayload) {
        guard Self.kinds.contains(action.kind), echoed.insert(action.id).inserted,
              let itemID = action.entityID.flatMap(Int64.init), entries[itemID]?.id == action.id else { return }
        // The tower's result is what it stored: this one, or the same one sent before.
        let verdict: WatchmanFeedbackParams.Verdict? = if case let .string(value)? = action.result?["feedback"] {
            .init(rawValue: value)
        } else { nil }
        let text: String = if case let .string(value)? = action.result?["feedback_text"] { value } else { "" }
        if let verdict {
            entries[itemID]?.state = .applied(verdict, text)
        } else if case let .waits(sent, sentText)? = entries[itemID]?.state {
            entries[itemID]?.state = .applied(sent, sentText)
        } else if case let .sending(sent, sentText)? = entries[itemID]?.state {
            entries[itemID]?.state = .applied(sent, sentText)
        }
    }

    /// A refusal whose decision no record shows: nothing else would show it.
    public struct StrayProblem: Equatable, Sendable {
        public let itemID: Int64
        public let text: String

        public init(itemID: Int64, text: String) {
            self.itemID = itemID
            self.text = text
        }
    }

    /// The refusals of `sessionID`'s decisions in no record, by item; Dismiss (`dismissProblem`) takes one away. A
    /// refusal whose session nothing here tells (read from the outbox after a relaunch, its decision already gone
    /// from the records) is among every session's: shown on any screen rather than on none.
    public func strayProblems(in sessionID: Int64) -> [StrayProblem] {
        entries.compactMap { itemID, entry in
            guard case let .failed(text) = entry.state, !shownItems.contains(itemID),
                  itemSessions[itemID].map({ $0 == sessionID }) ?? true else { return nil }
            return StrayProblem(itemID: itemID, text: text)
        }
        .sorted { $0.itemID < $1.itemID }
    }

    /// The records, on every change: a judgement the record shows needs nothing from here any more.
    public func receive(records: [WatchmanSession]) {
        let decisions = records.flatMap { $0.goal?.decisions ?? [] }
        shownItems = Set(decisions.map(\.itemID))
        // Sessions sharing a goal all list its decisions: the decision names its own session when the records hold it;
        // one from an older tower (0), or of a session out of the records, keeps the first record that showed it.
        let shown = Set(records.map(\.sessionID))
        for record in records {
            for decision in record.goal?.decisions ?? [] {
                let own = decision.sessionID != 0 && shown.contains(decision.sessionID)
                let session = own ? decision.sessionID : itemSessions[decision.itemID] ?? record.sessionID
                if itemSessions[decision.itemID] != session { itemSessions[decision.itemID] = session }
            }
        }
        for decision in decisions where !decision.isNew {
            settledElsewhere.remove(decision.itemID)
        }
        for decision in decisions where !decision.feedback.isEmpty {
            guard let entry = entries[decision.itemID] else { continue }
            if case .failed = entry.state { continue }
            entries[decision.itemID] = nil
        }
    }

    // MARK: - Sending

    private func send(_ decision: WatchmanSession.Decision, _ params: WatchmanFeedbackParams) {
        guard canJudge(decision) else { return }
        // A new judgement replaces the refused one.
        dismissProblem(decision.itemID)
        let wire: [String: JSONValue]
        do {
            wire = try params.wireParams()
        } catch {
            entries[decision.itemID] = Entry(id: UUID().uuidString, state: .failed(link.sendError(error)), isRow: false)
            return
        }
        let id = UUID().uuidString
        let itemID = decision.itemID
        entries[itemID] = Entry(id: id, state: .sending(params.verdict, params.text), isRow: false)
        sending = Task { [link] in
            do {
                try await link.send(id, .watchmanFeedback, WatchmanFeedbackParams.recordName(itemID: itemID), wire)
            } catch {
                // A row in the outbox reports for itself.
                guard let entry = entries[itemID], entry.id == id, case .sending = entry.state else { return }
                entries[itemID] = Entry(id: id, state: .failed(link.sendError(error)), isRow: false)
            }
        }
    }

    private func receiveFailed(_ row: PendingAction, itemID: Int64) {
        if dismissedRows.contains(row.id) {
            link.dismiss(row.id)
            return
        }
        // A judgement still on its way here is newer than any row; rows arrive oldest first.
        if let entry = entries[itemID], entry.id != row.id, !entry.isRow { return }
        if row.reason == .conflict, case let .string(code)? = row.result?["code"], code == "judged" || code == "not_judgeable" {
            settledElsewhere.insert(itemID)
        }
        let undelivered = row.delivery == .undelivered || row.undeliveredReason != nil
        let text = undelivered ? link.undelivered() : row.failureText(fallback: WatchmanText.notDone)
        entries[itemID] = Entry(id: row.id, state: .failed(text), isRow: true)
    }
}
