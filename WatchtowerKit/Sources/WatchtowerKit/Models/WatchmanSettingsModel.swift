import Foundation
import Observation
import WatchtowerSync

/// One workbench's Watchman setup on the phone: the setup card and the Project setup section draw it. A save shows
/// at once and goes back to the record's value when the tower refuses it; a goal the owner typed stays in the field,
/// so a refusal never loses his text. One instance per workbench, so a late outcome reaches only its own.
@MainActor
@Observable
public final class WatchmanSettingsModel {
    /// What the app does for the model.
    public struct Link {
        /// Queues the action under `id` (the params' request id).
        let send: @MainActor (_ id: String, _ params: WatchmanSettingsSetParams) async throws -> Void
        /// Removes a failed row from the outbox.
        let dismiss: @MainActor (_ id: String) -> Void
        /// The sentence for a `send` that threw.
        let sendError: @MainActor (Error) -> String
        /// The sentence for a save the tower never got.
        let undelivered: @MainActor () -> String

        public init(
            send: @escaping @MainActor (_ id: String, _ params: WatchmanSettingsSetParams) async throws -> Void,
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

    public static let saveFailed = "Couldn't save the Watchman settings."
    public static let unreadable = "Couldn't read this project's Watchman settings."

    /// A save from the tap until the record shows it.
    private struct Write {
        let id: String
        let autoMerge: WatchmanAutoMerge?
        let goal: String?
        /// The record at the tap: a later one that differs from it overrides an applied save.
        var baseline: WatchmanSetup?
        /// The outbox had the row as pending; such a row goes away only when the tower applied it.
        var queued = false
        var applied = false
    }

    public let workbenchID: Int64
    /// The last record that read; nil before the first one.
    public private(set) var record: WatchmanSetup?
    private var recordUnreadable = false
    /// The card's choice before Save.
    private var picked: WatchmanAutoMerge?
    /// The goal as typed, while it differs from the saved one.
    private var draft: String?
    private var write: Write?
    private var sendFailure: String?
    private var failedRow: PendingAction?
    /// Failed rows whose goal is back in the field, or that the owner is done with.
    @ObservationIgnored private var returnedRows: Set<String> = []
    @ObservationIgnored private var dismissedRows: Set<String> = []
    @ObservationIgnored private let link: Link
    @ObservationIgnored private var reading: AnyObject?
    @ObservationIgnored private(set) var sending: Task<Void, Never>?

    public init(workbenchID: Int64, link: Link) {
        self.workbenchID = workbenchID
        self.link = link
    }

    // MARK: - What the views draw

    /// The project has no value of its own yet: the setup card shows.
    public var needsSetup: Bool {
        guard let record else { return false }
        return !record.isProjectValue && !(write?.applied == true && write?.autoMerge != nil)
    }

    /// The card's segment: the owner's pick, else the pre-fill. Nil before the first record.
    public var choice: WatchmanAutoMerge? {
        guard let record else { return nil }
        return picked ?? write?.autoMerge ?? (record.isProjectValue ? record.autoMerge : record.preFill)
    }

    /// The section's segment: the value in force. Nil before the first record.
    public var autoMerge: WatchmanAutoMerge? {
        guard let record else { return nil }
        return write?.autoMerge ?? record.autoMerge
    }

    public var goal: String { draft ?? savedGoal }
    /// The card's line on a project where Watchman already works: what it does now. Nil elsewhere.
    public var armedHint: String? {
        guard let record, record.armed, !record.preFillHint.isEmpty else { return nil }
        return record.preFillHint
    }
    public var limits: [WatchmanLimit] { record?.limits ?? [] }
    public var learningLine: String { record?.learningLine ?? "" }
    public var isSaving: Bool { write.map { !$0.applied } ?? false }
    /// Nothing is edited before the first record: a guess could loosen the project.
    public var canEdit: Bool { record != nil && !isSaving }

    /// Why the last save did not land, or why there is nothing to show.
    public var problem: String? {
        if isSaving { return nil }
        if let sendFailure { return sendFailure }
        if let failedRow {
            return Self.isUndelivered(failedRow) ? link.undelivered() : failedRow.failureText(fallback: Self.saveFailed)
        }
        return recordUnreadable ? Self.unreadable : nil
    }

    // MARK: - The owner's edits

    /// The card's segment; Save sends it.
    public func pick(_ value: WatchmanAutoMerge) {
        guard canEdit else { return }
        picked = value
    }

    public func editGoal(_ text: String) {
        guard canEdit else { return }
        draft = text == savedGoal ? nil : text
    }

    /// The card's Save: the choice, and the goal if the owner edited it.
    public func save() {
        guard canEdit, let choice else { return }
        submit(autoMerge: choice)
    }

    /// The section's segment saves at once, with a goal still being typed.
    public func setAutoMerge(_ value: WatchmanAutoMerge) {
        guard canEdit, let record, value != autoMerge || !record.isProjectValue else { return }
        submit(autoMerge: value)
    }

    /// The section's goal saves when the owner leaves the field.
    public func saveGoal() {
        guard canEdit, editedGoal != nil else { return }
        submit(autoMerge: nil)
    }

    /// The owner left the screen that showed the refusal: the refused goal goes with it, so the next visit does not
    /// show it as saved. A save the tower never got stays: the Not delivered list offers it again.
    public func forgetSeenFailure() {
        guard !isSaving else { return }
        if sendFailure != nil {
            sendFailure = nil
            draft = nil
        }
        if let failedRow, !Self.isUndelivered(failedRow) {
            dismiss(failedRow)
            draft = nil
        }
    }

    // MARK: - What arrives

    /// Follows the workbench's record in `source` from now on.
    public func read(from source: WatchmanSetupReading) {
        reading = source.observeSetup(workbenchID: workbenchID) { [weak self] in self?.receive(payload: $0) }
    }

    func receive(payload: Data?) {
        guard let payload else {
            record = nil
            recordUnreadable = false
            return
        }
        do {
            let fresh = try WatchmanSetup.decode(payload: payload)
            record = fresh
            recordUnreadable = false
            if let write, write.baseline == nil {
                self.write?.baseline = fresh
            }
            settleApplied()
            dropSavedDraft()
        } catch {
            recordUnreadable = true
        }
    }

    /// The outbox's rows, in full, on every change.
    public func receive(rows: [PendingAction]) {
        let mine = rows.filter { row in
            !dismissedRows.contains(row.id)
                && WatchmanSettingsSetParams(action: row.action)?.params.workbenchID == workbenchID
        }
        if let current = write, !current.applied {
            if let row = mine.first(where: { $0.id == current.id }) {
                if row.state == .failed {
                    write = nil
                } else {
                    write?.queued = true
                }
            } else if current.queued {
                markApplied()
            }
        }
        if let gone = failedRow, !mine.contains(where: { $0.id == gone.id }), draft == Self.goal(of: gone) {
            // The Not delivered list dismissed it or sent it again.
            draft = nil
        }
        failedRow = mine.filter { $0.state == .failed }.max { $0.createdAt < $1.createdAt }
        returnGoal(of: failedRow)
        // A save from before a relaunch, or one the Not delivered list sent again.
        if !isSaving, let row = mine.filter({ $0.state == .pending }).max(by: { $0.createdAt < $1.createdAt }),
           let params = WatchmanSettingsSetParams(action: row.action) {
            write = Write(
                id: row.id, autoMerge: params.autoMerge, goal: params.params.goal, baseline: record, queued: true)
            picked = nil
            dropSavedDraft()
        }
    }

    /// An `applied` echo of any action.
    public func receiveApplied(_ action: ActionRequestPayload) {
        guard let write, write.id == action.id else { return }
        markApplied()
    }

    // MARK: - Steps

    private var savedGoal: String { write?.goal ?? record?.goal ?? "" }

    /// The typed goal as it is sent; nil when it says what is saved.
    private var editedGoal: String? {
        guard let draft = draft.map(Self.trimmed), draft != Self.trimmed(savedGoal) else { return nil }
        return draft
    }

    private func submit(autoMerge: WatchmanAutoMerge?) {
        let id = UUID().uuidString
        let goal = editedGoal
        let params = WatchmanSettingsSetParams(requestID: id, workbenchID: workbenchID, autoMerge: autoMerge, goal: goal)
        let typed = draft
        write = Write(id: id, autoMerge: autoMerge, goal: goal, baseline: record)
        picked = nil
        draft = nil
        sendFailure = nil
        let older = failedRow
        sending = Task { [link] in
            do {
                try await link.send(id, params)
                // The newer save replaces it: its Retry would bring the older value back.
                if let older { dismiss(older) }
            } catch {
                // A row in the outbox reports for itself.
                guard let write, write.id == id, !write.queued, !write.applied else { return }
                self.write = nil
                draft = typed
                sendFailure = link.sendError(error)
            }
        }
    }

    private func markApplied() {
        write?.applied = true
        settleApplied()
    }

    /// An applied save gives way once the record shows it, or shows something newer than the tap.
    private func settleApplied() {
        guard let write, write.applied, let record else { return }
        if write.autoMerge != nil, let baseline = write.baseline {
            let shown = record.isProjectValue && record.autoMerge == write.autoMerge
            let moved = record.isProjectValue != baseline.isProjectValue || record.autoMerge != baseline.autoMerge
            guard shown || moved else { return }
        }
        if let goal = write.goal, let baseline = write.baseline {
            guard Self.trimmed(record.goal) == goal || record.goal != baseline.goal else { return }
        }
        self.write = nil
    }

    private func returnGoal(of row: PendingAction?) {
        guard let row, returnedRows.insert(row.id).inserted, draft == nil,
              let goal = Self.goal(of: row) else { return }
        draft = goal
        dropSavedDraft()
    }

    private func dropSavedDraft() {
        if draft == savedGoal {
            draft = nil
        }
    }

    private func dismiss(_ row: PendingAction) {
        dismissedRows.insert(row.id)
        if failedRow?.id == row.id {
            failedRow = nil
        }
        link.dismiss(row.id)
    }

    private static func goal(of row: PendingAction) -> String? {
        WatchmanSettingsSetParams(action: row.action)?.params.goal
    }

    private static func isUndelivered(_ row: PendingAction) -> Bool {
        row.delivery == .undelivered || row.undeliveredReason != nil
    }

    private static func trimmed(_ text: String) -> String {
        text.trimmingCharacters(in: .whitespacesAndNewlines)
    }
}
