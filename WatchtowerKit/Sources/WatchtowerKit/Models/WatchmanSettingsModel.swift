import Foundation
import Observation
import WatchtowerSync

/// One workbench's Watchman setup on the phone: the setup card and the Project setup section draw it. A save shows
/// at once and goes back to the record's value when the tower refuses it or does not answer in time; the owner's pick
/// and text stay in the card and the field, so a failure never loses them. One instance per workbench, so a late
/// outcome reaches only its own.
@MainActor
@Observable
public final class WatchmanSettingsModel {
    /// What the app does for the model.
    public struct Link {
        /// Queues the action under `id` (the params' request id).
        let send: @MainActor (_ id: String, _ params: WatchmanSettingsSetParams) async throws -> Void
        /// Removes a failed row from the outbox.
        let dismiss: @MainActor (_ id: String) -> Void
        /// Takes an unanswered save back from the outbox if the tower cannot have it yet.
        let withdraw: @MainActor (_ id: String) async -> Void
        /// The sentence for a `send` that threw.
        let sendError: @MainActor (Error) -> String
        /// The sentence for a save the tower never got.
        let undelivered: @MainActor () -> String

        public init(
            send: @escaping @MainActor (_ id: String, _ params: WatchmanSettingsSetParams) async throws -> Void,
            dismiss: @escaping @MainActor (_ id: String) -> Void,
            withdraw: @escaping @MainActor (_ id: String) async -> Void,
            sendError: @escaping @MainActor (Error) -> String,
            undelivered: @escaping @MainActor () -> String
        ) {
            self.send = send
            self.dismiss = dismiss
            self.withdraw = withdraw
            self.sendError = sendError
            self.undelivered = undelivered
        }
    }

    public static let saveFailed = "Couldn't save the Watchman settings."
    public static let unreadable = "Couldn't read this project's Watchman settings."
    public static let noAnswer = "Your tower did not answer in 10 minutes. Check that it is on, then save again."
    /// How long a save waits for an answer: the hub's window for `watchman_act` (`watchmanActMaxAge`), past which the
    /// tower answers `expired` by its own clock.
    static let answerWindow: TimeInterval = 600
    /// How long an applied save may hide a record that never shows it.
    static let appliedWait: TimeInterval = 600

    /// One save: what it wrote and when it was made.
    private struct Write {
        let id: String
        let autoMerge: WatchmanAutoMerge?
        var reviews: [WatchmanReviewDoc: WatchmanReviewer] = [:]
        var checkin: WatchmanCheckinEvery?
        var sessions: WatchmanParallelSessions?
        let goal: String?
        let madeAt: Date
        /// The outbox had the row as pending; such a row goes away only when the tower applied it.
        var queued = false

        /// This save writes a field `older` wrote, so a Retry of `older` would bring a replaced value back.
        func replaces(_ older: Self) -> Bool {
            (autoMerge != nil && older.autoMerge != nil) || (goal != nil && older.goal != nil)
                || (checkin != nil && older.checkin != nil) || (sessions != nil && older.sessions != nil)
                || !Set(reviews.keys).isDisjoint(with: older.reviews.keys)
        }
    }

    /// A save that failed without a failed row: it was not queued, or nobody answered it.
    private struct Failure {
        let write: Write
        let text: String
    }

    public let workbenchID: Int64
    /// The last record that read; nil before the first one.
    public private(set) var record: WatchmanSetup?
    private var recordUnreadable = false
    /// The card's choice before Save.
    private var picked: WatchmanAutoMerge?
    /// The card's review choices before Save.
    private var reviewPicked: [WatchmanReviewDoc: WatchmanReviewer] = [:]
    /// The goal as typed, while it differs from the saved one.
    private var draft: String?
    /// The save on its way.
    private var write: Write?
    /// A merge value is nil where the project has none of its own.
    private var mergeSaves = WatchmanFieldSaves<WatchmanAutoMerge?>()
    private var goalSaves = WatchmanFieldSaves<String>()
    /// A review value is nil where the project has none of its own.
    private var reviewSaves = Dictionary(
        uniqueKeysWithValues: WatchmanReviewDoc.allCases.map { ($0, WatchmanFieldSaves<WatchmanReviewer?>()) })
    /// A report interval is nil where the project has none of its own.
    private var checkinSaves = WatchmanFieldSaves<WatchmanCheckinEvery?>()
    /// Likewise for sessions at once.
    private var sessionsSaves = WatchmanFieldSaves<WatchmanParallelSessions?>()
    private var failures: [Failure] = []
    /// The outbox's failed saves, oldest first.
    private var failedRows: [PendingAction] = []
    /// Failed rows whose pick and goal were given back once.
    @ObservationIgnored private var returnedRows: Set<String> = []
    /// Rows the owner is done with: a late failure of one is removed unseen.
    @ObservationIgnored private var dismissedRows: Set<String> = []
    /// Saves past `answerWindow`: a row of one still in the outbox no longer counts as a save on its way.
    @ObservationIgnored private var givenUpRows: Set<String> = []
    /// Saves the tower applied: a late outbox snapshot that still shows one pending never opens it again.
    @ObservationIgnored private var appliedRows: Set<String> = []
    @ObservationIgnored private let link: Link
    @ObservationIgnored private var reading: AnyObject?
    @ObservationIgnored private let now: @MainActor () -> Date
    @ObservationIgnored private let wait: @MainActor (Date) async throws -> Void
    @ObservationIgnored private(set) var sending: Task<Void, Never>?
    @ObservationIgnored private(set) var withdrawing: Task<Void, Never>?
    /// Wakes the model at the next time limit.
    @ObservationIgnored private(set) var timer: Task<Void, Never>?

    /// `wait` returns at the given moment of `now`'s clock.
    public init(
        workbenchID: Int64,
        link: Link,
        now: @escaping @MainActor () -> Date = { Date() },
        wait: @escaping @MainActor (Date) async throws -> Void = {
            try await Task.sleep(for: .seconds(max(0, $0.timeIntervalSinceNow)))
        }
    ) {
        self.workbenchID = workbenchID
        self.link = link
        self.now = now
        self.wait = wait
    }

    // MARK: - What the views draw

    /// The project has no value of its own yet: the setup card shows.
    public var needsSetup: Bool {
        guard let record else { return false }
        return !record.isProjectValue && !mergeSaves.hasApplied
    }

    /// The card's segment: the owner's pick, else the pre-fill. Nil before the first record.
    public var choice: WatchmanAutoMerge? {
        guard let record else { return nil }
        return picked ?? savedMerge ?? (record.isProjectValue ? record.autoMerge : record.preFill)
    }

    /// The section's segment: the value in force. Nil before the first record.
    public var autoMerge: WatchmanAutoMerge? {
        guard let record else { return nil }
        return savedMerge ?? record.autoMerge
    }

    public var goal: String { draft ?? savedGoal }
    /// The card's line on a project where Watchman already works: what it does now. Nil elsewhere.
    public var armedHint: String? {
        guard let record, record.armed, !record.preFillHint.isEmpty else { return nil }
        return record.preFillHint
    }
    public var limits: [WatchmanLimit] { record?.limits ?? [] }

    // MARK: Who approves

    /// The record carries who approves; without it (an older tower) nothing is shown or saved for them.
    public var showsReviews: Bool { record?.reviews != nil }

    /// The documents the card asks about: those the project has not stored.
    public var cardReviewDocs: [WatchmanReviewDoc] { record?.reviews?.unset ?? [] }

    /// A card row's selection: the owner's pick, else a save on its way, else the project's own value, else the
    /// pre-fill. Nil without the setting in the record.
    public func reviewChoice(_ doc: WatchmanReviewDoc) -> WatchmanReviewer? {
        guard let reviews = record?.reviews else { return nil }
        return reviewPicked[doc] ?? savedReview(doc) ?? (reviews[doc].isProjectValue ? reviews[doc].value : reviews[doc].preFill)
    }

    /// Where the card's pre-fill comes from, while the card asks about any.
    public var reviewHint: String? {
        guard !cardReviewDocs.isEmpty, let hint = record?.reviews?.hint, !hint.isEmpty else { return nil }
        return hint
    }

    /// The section's selection: the project's own value, or a save on its way. Nil while unset, so either segment is a
    /// tap that saves it.
    public func review(_ doc: WatchmanReviewDoc) -> WatchmanReviewer? {
        guard record?.reviews != nil else { return nil }
        return savedReview(doc) ?? ownReview(doc)
    }
    // MARK: Progress report

    /// The row's value in force, or a save on its way. Nil before the first record and when the record does not carry
    /// it (an older tower): then the row is not shown.
    public var checkinEvery: WatchmanCheckinEvery? {
        guard let inForce = record?.checkinEvery else { return nil }
        return savedCheckin ?? inForce
    }

    // MARK: Sessions at once

    /// The row's value in force, or a save on its way. Nil before the first record and from a tower that sends
    /// none (an older one): then the row is not shown.
    public var parallelSessions: WatchmanParallelSessions? {
        guard let inForce = record?.parallelSessions else { return nil }
        return savedSessions ?? inForce
    }

    public var learningLine: String { record?.learningLine ?? "" }
    public var isSaving: Bool { write != nil }
    /// Nothing is edited before the first record: a guess could loosen the project.
    public var canEdit: Bool { record != nil && !isSaving }

    /// Why the last save did not land, or why there is nothing to show.
    public var problem: String? {
        if isSaving { return nil }
        let row = failedRows.last { !givenUpRows.contains($0.id) }
        if let failure = failures.last, failure.write.madeAt >= row?.createdAt ?? .distantPast { return failure.text }
        if let row {
            return Self.isUndelivered(row) ? link.undelivered() : row.failureText(fallback: Self.saveFailed)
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

    /// A card row's segment; Save sends it.
    public func pickReview(_ doc: WatchmanReviewDoc, _ value: WatchmanReviewer) {
        guard canEdit, record?.reviews != nil else { return }
        reviewPicked[doc] = value
    }

    /// The card's Save: who approves the unset documents, the merge choice, and the goal if the owner edited it.
    public func save() {
        guard canEdit, let choice else { return }
        let reviews = cardReviewDocs.compactMap { doc in reviewChoice(doc).map { (doc, $0) } }
        submit(autoMerge: choice, reviews: Dictionary(uniqueKeysWithValues: reviews))
    }

    /// A section row saves its own key at once, with a goal still being typed.
    public func setReview(_ doc: WatchmanReviewDoc, _ value: WatchmanReviewer) {
        guard canEdit, record?.reviews != nil, value != savedReview(doc) ?? ownReview(doc) else { return }
        submit(autoMerge: nil, reviews: [doc: value])
    }

    /// The Progress report row saves at once, with a goal still being typed. Picking the default's own value is a pick
    /// too: it gives a project on the default its own value.
    public func setCheckinEvery(_ value: WatchmanCheckinEvery) {
        guard canEdit, let record, record.checkinEvery != nil, value != savedCheckin ?? record.ownCheckin else { return }
        submit(autoMerge: nil, checkin: value)
    }

    /// The Sessions at once row, saved the same way.
    public func setParallelSessions(_ value: WatchmanParallelSessions) {
        guard canEdit, let record, record.parallelSessions != nil, value != savedSessions ?? record.ownSessions else {
            return
        }
        submit(autoMerge: nil, sessions: value)
    }

    /// The section's segment saves at once, with a goal still being typed.
    public func setAutoMerge(_ value: WatchmanAutoMerge) {
        guard canEdit, let record, value != savedMerge ?? record.ownMerge else { return }
        submit(autoMerge: value)
    }

    /// Return in the section's goal field: saves what it says, also a goal that failed before.
    public func saveGoal() {
        guard canEdit, editedGoal != nil else { return }
        submit(autoMerge: nil)
    }

    /// The owner left the section's goal field: a goal edited since the last failure is saved. One that failed and was
    /// not touched is not sent again, so leaving the screen ends the same whether this or `forgetSeenFailure` runs first.
    public func leaveGoal() {
        guard let editedGoal, !failed.contains(where: { $0.goal == editedGoal }) else { return }
        saveGoal()
    }

    /// The owner left the screen that showed the failure: the pick and the goal it gave back go with it, so the next
    /// visit does not show them as saved; what he changed since stays. A save the tower never got stays too: the Not
    /// delivered list offers it again.
    public func forgetSeenFailure() {
        for failure in failures {
            dismissedRows.insert(failure.write.id)
            takeBack(failure.write)
        }
        failures = []
        for row in failedRows where givenUpRows.contains(row.id) || !Self.isUndelivered(row) {
            dismiss(row)
            if let write = Self.write(of: row) { takeBack(write) }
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
            settle()
            dropSavedDraft()
        } catch {
            recordUnreadable = true
        }
    }

    /// The outbox's rows, in full, on every change.
    public func receive(rows: [PendingAction]) {
        for row in rows where row.state == .failed && dismissedRows.contains(row.id) {
            link.dismiss(row.id)
        }
        let mine = rows.filter { !dismissedRows.contains($0.id) && Self.params(of: $0)?.params.workbenchID == workbenchID }
            .sorted { $0.createdAt < $1.createdAt }
        if let current = write {
            if let row = mine.first(where: { $0.id == current.id }) {
                if row.state == .failed {
                    drop(current)
                } else {
                    write?.queued = true
                }
            } else if current.queued {
                markApplied(current)
            }
        }
        // The Not delivered list dismissed it or sent it again. A save this model gave up on leaves by its withdrawal.
        for gone in failedRows where !givenUpRows.contains(gone.id) && !mine.contains(where: { $0.id == gone.id }) {
            if let write = Self.write(of: gone) { takeBack(write) }
        }
        failedRows = mine.filter { $0.state == .failed }
        // The tower refused a save after this model gave up on it: its reason replaces the no-answer line.
        for row in failedRows where givenUpRows.contains(row.id) && !Self.isUndelivered(row) && row.reason != .expired {
            givenUpRows.remove(row.id)
            failures.removeAll { $0.write.id == row.id }
        }
        for row in failedRows.reversed() where returnedRows.insert(row.id).inserted {
            if let write = Self.write(of: row) { giveBack(write) }
        }
        // A save from before a relaunch, or one the Not delivered list sent again.
        if !isSaving,
           let row = mine.last(where: {
               $0.state == .pending && !givenUpRows.contains($0.id) && !appliedRows.contains($0.id)
           }),
           var write = Self.write(of: row) {
            write.queued = true
            takeBack(write)
            begin(write)
        }
        settle()
    }

    /// An `applied` echo of any action.
    public func receiveApplied(_ action: ActionRequestPayload) {
        if let write, write.id == action.id {
            markApplied(write)
            settle()
        } else if let late = failures.first(where: { $0.write.id == action.id }) {
            // The tower had it in time and its answer came after the window: its record says what holds.
            failures.removeAll { $0.write.id == action.id }
            takeBack(late.write)
        }
    }

    // MARK: - Steps

    /// The newest merge choice the record does not show yet.
    private var savedMerge: WatchmanAutoMerge? { mergeSaves.latest.flatMap { $0 } }
    private var savedGoal: String { goalSaves.latest ?? record?.goal ?? "" }
    /// The newest report interval the record does not show yet.
    private var savedCheckin: WatchmanCheckinEvery? { checkinSaves.latest.flatMap { $0 } }
    /// The newest sessions-at-once value the record does not show yet.
    private var savedSessions: WatchmanParallelSessions? { sessionsSaves.latest.flatMap { $0 } }
    /// The newest review choice the record does not show yet.
    private func savedReview(_ doc: WatchmanReviewDoc) -> WatchmanReviewer? { reviewSaves[doc]?.latest.flatMap { $0 } }
    /// The project's own review value; nil while unset or not in the record.
    private func ownReview(_ doc: WatchmanReviewDoc) -> WatchmanReviewer? { record.flatMap { Self.ownReview($0, doc) } }

    private static func ownReview(_ record: WatchmanSetup, _ doc: WatchmanReviewDoc) -> WatchmanReviewer? {
        guard let review = record.reviews?[doc], review.isProjectValue else { return nil }
        return review.value
    }
    /// Every save that failed and is still shown or listed.
    private var failed: [Write] { failures.map(\.write) + failedRows.compactMap(Self.write(of:)) }

    /// The typed goal as it is sent; nil when it says what is saved.
    private var editedGoal: String? {
        guard let draft = draft.map(Self.trimmed), draft != Self.trimmed(savedGoal) else { return nil }
        return draft
    }

    private func submit(
        autoMerge: WatchmanAutoMerge?,
        reviews: [WatchmanReviewDoc: WatchmanReviewer] = [:],
        checkin: WatchmanCheckinEvery? = nil,
        sessions: WatchmanParallelSessions? = nil
    ) {
        let new = Write(
            id: UUID().uuidString, autoMerge: autoMerge, reviews: reviews, checkin: checkin, sessions: sessions,
            goal: editedGoal, madeAt: now())
        let params = WatchmanSettingsSetParams(
            requestID: new.id, workbenchID: workbenchID, autoMerge: autoMerge, reviews: reviews, checkinEvery: checkin,
            parallelSessions: sessions, goal: new.goal)
        if autoMerge != nil { picked = nil }
        for doc in reviews.keys { reviewPicked[doc] = nil }
        draft = nil
        let replaced = Set(failed.filter(new.replaces).map(\.id))
        begin(new)
        settle()
        sending = Task { [link] in
            do {
                try await link.send(new.id, params)
                dismissedRows.formUnion(replaced)
                failures.removeAll { replaced.contains($0.write.id) }
                for row in failedRows where replaced.contains(row.id) {
                    dismiss(row)
                }
            } catch {
                // A row in the outbox reports for itself.
                guard let write, write.id == new.id, !write.queued else { return }
                fail(new, link.sendError(error))
                settle()
            }
        }
    }

    private func begin(_ new: Write) {
        write = new
        if let value = new.autoMerge {
            mergeSaves.add(id: new.id, value: value, recorded: record.map(\.ownMerge))
        }
        if let value = new.goal {
            goalSaves.add(id: new.id, value: value, recorded: record.map { Self.trimmed($0.goal) })
        }
        for (doc, value) in new.reviews {
            reviewSaves[doc]?.add(id: new.id, value: value, recorded: record.map { Self.ownReview($0, doc) })
        }
        if let value = new.checkin {
            checkinSaves.add(id: new.id, value: value, recorded: record.map(\.ownCheckin))
        }
        if let value = new.sessions {
            sessionsSaves.add(id: new.id, value: value, recorded: record.map(\.ownSessions))
        }
    }

    private func markApplied(_ applied: Write) {
        write = nil
        appliedRows.insert(applied.id)
        let limit = now().addingTimeInterval(Self.appliedWait)
        mergeSaves.markApplied(id: applied.id, limit: limit)
        goalSaves.markApplied(id: applied.id, limit: limit)
        for doc in WatchmanReviewDoc.allCases { reviewSaves[doc]?.markApplied(id: applied.id, limit: limit) }
        checkinSaves.markApplied(id: applied.id, limit: limit)
        sessionsSaves.markApplied(id: applied.id, limit: limit)
    }

    /// The save did not land: the values before it show again.
    private func drop(_ lost: Write) {
        write = nil
        mergeSaves.drop(id: lost.id)
        goalSaves.drop(id: lost.id)
        for doc in WatchmanReviewDoc.allCases { reviewSaves[doc]?.drop(id: lost.id) }
        checkinSaves.drop(id: lost.id)
        sessionsSaves.drop(id: lost.id)
    }

    private func fail(_ lost: Write, _ text: String) {
        drop(lost)
        failures.append(Failure(write: lost, text: text))
        giveBack(lost)
    }

    /// Settles what the record and the clock decide, then waits for the next limit.
    private func settle() {
        let time = now()
        if let write, time >= write.madeAt.addingTimeInterval(Self.answerWindow) {
            giveUp(write)
        }
        if let record {
            mergeSaves.settle(recorded: record.ownMerge, now: time)
            goalSaves.settle(recorded: Self.trimmed(record.goal), now: time)
            for doc in WatchmanReviewDoc.allCases {
                reviewSaves[doc]?.settle(recorded: Self.ownReview(record, doc), now: time)
            }
            checkinSaves.settle(recorded: record.ownCheckin, now: time)
            sessionsSaves.settle(recorded: record.ownSessions, now: time)
        }
        timer?.cancel()
        timer = nil
        var limits = [write?.madeAt.addingTimeInterval(Self.answerWindow)]
        if record != nil {
            limits += [mergeSaves.nextLimit, goalSaves.nextLimit, checkinSaves.nextLimit, sessionsSaves.nextLimit]
            limits += reviewSaves.values.map(\.nextLimit)
        }
        guard let next = limits.compactMap({ $0 }).min() else { return }
        timer = Task { [weak self, wait] in
            do {
                try await wait(next)
            } catch {
                return
            }
            guard !Task.isCancelled else { return }
            self?.settle()
        }
    }

    private func giveUp(_ late: Write) {
        givenUpRows.insert(late.id)
        returnedRows.insert(late.id)
        fail(late, Self.noAnswer)
        withdrawing = Task { [link] in await link.withdraw(late.id) }
    }

    /// Puts a failed save's pick and goal back where the owner made them, unless he has newer ones there.
    private func giveBack(_ lost: Write) {
        if picked == nil { picked = lost.autoMerge }
        for (doc, value) in lost.reviews where reviewPicked[doc] == nil { reviewPicked[doc] = value }
        if draft == nil { draft = lost.goal }
        dropSavedDraft()
    }

    /// Clears what `giveBack` put back, while it is still the same.
    private func takeBack(_ lost: Write) {
        if picked == lost.autoMerge { picked = nil }
        for (doc, value) in lost.reviews where reviewPicked[doc] == value { reviewPicked[doc] = nil }
        if draft.map(Self.trimmed) == lost.goal { draft = nil }
    }

    private func dropSavedDraft() {
        if draft == savedGoal {
            draft = nil
        }
    }

    private func dismiss(_ row: PendingAction) {
        dismissedRows.insert(row.id)
        failedRows.removeAll { $0.id == row.id }
        link.dismiss(row.id)
    }

    private static func params(of row: PendingAction) -> WatchmanSettingsSetParams? {
        WatchmanSettingsSetParams(action: row.action)
    }

    private static func write(of row: PendingAction) -> Write? {
        params(of: row).map {
            Write(id: row.id, autoMerge: $0.autoMerge, reviews: $0.reviews, checkin: $0.checkinEvery,
                  sessions: $0.parallelSessions, goal: $0.params.goal, madeAt: row.createdAt)
        }
    }

    private static func isUndelivered(_ row: PendingAction) -> Bool {
        row.delivery == .undelivered || row.undeliveredReason != nil
    }

    private static func trimmed(_ text: String) -> String {
        text.trimmingCharacters(in: .whitespacesAndNewlines)
    }
}
