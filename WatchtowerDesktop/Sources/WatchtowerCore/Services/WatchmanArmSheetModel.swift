import Foundation
import Observation

/// The goal, the criteria and who merges on the hand-over sheet (spec
/// 2026-12-09-watchman-mode §3). `WatchmanCenter` opens it on a snapshot,
/// starts its draft and runs its save. It lives as long as its sheet: a
/// draft that returns after the save started, after the sheet closed or over
/// text the owner typed changes nothing.
@MainActor
@Observable
package final class WatchmanArmSheetModel {
    package struct Criterion: Identifiable, Equatable, Sendable {
        package let id = UUID()
        package var text: String
    }

    package enum DraftState: Equatable, Sendable {
        case none, running, failed
    }

    /// What its save runs.
    package enum Save: Equatable, Sendable {
        /// `watchman arm --hand-over-file -`: the goal and the arming.
        case handOver
        /// `watchman goal set`: the goal alone, the arming as it is.
        case goalOnly
        /// A target's: `goal set` when the goal is not stored as shown, then
        /// `arm --target`. Go has no one call for both.
        case goalThenArm
    }

    /// Who merges on the project.
    package enum Merging: Equatable, Sendable {
        /// The project has its own setting, or this save cannot set one.
        case fixed(WatchmanMergeChoice)
        /// Never set: this hand-over asks.
        case ask
        /// It could not be read: the hand-over reads it again first.
        case unread(String)
        /// In no project.
        case none
    }

    /// Who approves designs, specs and plans on the project.
    package enum Reviews: Equatable, Sendable {
        /// All three stored: the sheet says them in one line.
        case fixed([WatchmanReviewDoc: WatchmanReviewer])
        /// This hand-over asks for the ones the project has not stored, with
        /// the CLI's hint about what they start on.
        case ask(missing: [WatchmanReviewDoc], hint: String?)
        /// They could not be read: Hand over waits for a Retry.
        case unread(String)
        /// In no project, or a save that sets none (a goal edit).
        case none
    }

    nonisolated package static let maxGoal = 500
    nonisolated package static let maxCriterion = 300
    nonisolated package static let maxCriteria = 12

    package private(set) var snapshot: WatchmanGoalSnapshot
    package private(set) var save: Save
    /// Goal and criteria… on a session Watchman has: never arms one.
    package let editing: Bool
    package private(set) var merging: Merging
    package var mergePick: WatchmanMergeChoice
    package private(set) var reviews: Reviews
    /// What each asked row selects before the owner picks.
    package private(set) var reviewPreFill: [WatchmanReviewDoc: WatchmanReviewer]
    /// The rows the owner picked.
    private var reviewPicked: [WatchmanReviewDoc: WatchmanReviewer] = [:]
    /// Go refused the approvers sent (set or removed elsewhere): Hand over
    /// waits for a Reload, which reads them again and keeps what is typed.
    package private(set) var reviewsStale = false
    /// The arm check after a move to another workbench failed: Hand over
    /// waits until a Reload's check succeeds; reading who approves again
    /// does not lift it.
    package private(set) var checkPending = false
    package var goal: String
    package private(set) var criteria: [Criterion]
    package private(set) var draft: DraftState = .none
    /// The goal or the session's target changed elsewhere, or the session was
    /// taken back: Save waits for a Reload.
    package private(set) var isStale = false
    /// The edited session has no arming of its own any more.
    package private(set) var isTakenBack = false
    package private(set) var isClosed = false
    /// The running draft; a test waits for it.
    @ObservationIgnored package private(set) var draftTask: Task<Void, Never>?
    /// What the sheet itself put in the fields: anything else is the owner's.
    @ObservationIgnored private var filledGoal: String
    @ObservationIgnored private var filledCriteria: [String]

    package init(
        snapshot: WatchmanGoalSnapshot,
        save: Save,
        merging: Merging,
        mergePick: WatchmanMergeChoice = .umbrella,
        reviews: Reviews = .none,
        reviewPreFill: [WatchmanReviewDoc: WatchmanReviewer] = [:],
        draft: DraftState = .none,
        editing: Bool = false
    ) {
        self.snapshot = snapshot
        self.save = save
        self.merging = merging
        self.mergePick = mergePick
        self.reviews = reviews
        self.reviewPreFill = reviewPreFill
        self.draft = draft
        self.editing = editing
        filledGoal = Self.goalField(snapshot)
        filledCriteria = snapshot.criteria
        goal = filledGoal
        criteria = snapshot.criteria.map { Criterion(text: $0) }
    }

    /// What a sheet on `snapshot` runs. A session handed over before goals
    /// gets its first one through a hand-over, which keeps its arming; any
    /// other edit writes the goal alone, as it may be a parent target's. nil:
    /// taken back and without a target, so there is nowhere to keep a goal.
    package static func save(_ snapshot: WatchmanGoalSnapshot, editing: Bool) -> Save? {
        if case .target = snapshot.scope { return .goalThenArm }
        if !editing || (snapshot.goal == nil && snapshot.ownRow) { return .handOver }
        return snapshot.goalTarget == 0 ? nil : .goalOnly
    }

    /// One line of at most the stored length.
    private static func goalField(_ snapshot: WatchmanGoalSnapshot) -> String {
        if let goal = snapshot.goal { return goal }
        let line = snapshot.text.split(whereSeparator: \.isNewline).joined(separator: " ")
        return String(String.UnicodeScalarView(WatchmanArmingCopy.goTrimmed(line).unicodeScalars.prefix(maxGoal)))
    }

    // MARK: - The list

    package var trimmedGoal: String { WatchmanArmingCopy.goTrimmed(goal) }

    /// The criteria a save sends: trimmed, the blank rows left out.
    package var trimmedCriteria: [String] {
        criteria.map { WatchmanArmingCopy.goTrimmed($0.text) }.filter { !$0.isEmpty }
    }

    package var canAdd: Bool { criteria.count < Self.maxCriteria }

    /// A new empty row at the end, or the one already empty there; its id
    /// for the focus. nil when the list is full.
    @discardableResult
    package func addCriterion() -> UUID? {
        if let last = criteria.last, WatchmanArmingCopy.goTrimmed(last.text).isEmpty { return last.id }
        guard canAdd else { return nil }
        let row = Criterion(text: "")
        criteria.append(row)
        return row.id
    }

    package func setCriterion(_ id: UUID, _ text: String) {
        guard let index = criteria.firstIndex(where: { $0.id == id }) else { return }
        criteria[index].text = text
    }

    package func removeCriterion(_ id: UUID) {
        criteria.removeAll { $0.id == id }
    }

    /// Puts row `id` in the place of row `other`.
    package func moveCriterion(_ id: UUID, to other: UUID) {
        guard id != other, let from = criteria.firstIndex(where: { $0.id == id }),
              let to = criteria.firstIndex(where: { $0.id == other }) else { return }
        criteria.insert(criteria.remove(at: from), at: to)
    }

    // MARK: - May it be saved

    /// Why Go would refuse the goal's text; nil when it would not.
    package var goalProblem: String? {
        let count = trimmedGoal.unicodeScalars.count
        return count > Self.maxGoal ? WatchmanArmingCopy.goalTooLong(count) : nil
    }

    /// The same for the criteria, shown under the list.
    package var criteriaProblem: String? {
        var seen: Set<[UInt8]> = []
        for text in trimmedCriteria {
            // Compared as Go does, byte for byte: Swift's == also equates
            // two spellings of one accent.
            if !seen.insert(Array(text.utf8)).inserted { return WatchmanArmingCopy.criterionRepeats(text) }
            let count = text.unicodeScalars.count
            if count > Self.maxCriterion { return WatchmanArmingCopy.criterionTooLong(count) }
        }
        let count = trimmedCriteria.count
        return count > Self.maxCriteria ? WatchmanArmingCopy.tooManyCriteria(count) : nil
    }

    package var isFilled: Bool { !trimmedGoal.isEmpty && !trimmedCriteria.isEmpty }

    package var canSave: Bool {
        isFilled && goalProblem == nil && criteriaProblem == nil && !isStale && !isClosed && !reviewsBlock
    }

    /// Who approves is unread, or Go refused it: nothing is handed over.
    private var reviewsBlock: Bool {
        if case .unread = reviews { return true }
        return reviewsStale || checkPending
    }

    // MARK: - Who approves

    /// An asked row's selection: the owner's pick, else the pre-fill.
    package func reviewPick(_ doc: WatchmanReviewDoc) -> WatchmanReviewer {
        reviewPicked[doc] ?? reviewPreFill[doc] ?? .me
    }

    package func pickReview(_ doc: WatchmanReviewDoc, _ reviewer: WatchmanReviewer) { reviewPicked[doc] = reviewer }

    /// What a save sends for the asked rows; empty when none is asked.
    package var reviewPicks: [WatchmanReviewDoc: WatchmanReviewer] {
        guard case let .ask(missing, _) = reviews else { return [:] }
        return Dictionary(uniqueKeysWithValues: missing.map { ($0, reviewPick($0)) })
    }

    /// The setting as read again; the owner's picks stay for rows still asked.
    package func setReviews(_ now: Reviews, preFill: [WatchmanReviewDoc: WatchmanReviewer]) {
        (reviews, reviewPreFill, reviewsStale) = (now, preFill, false)
    }

    package func markReviewsStale() { reviewsStale = true }

    package func setCheckPending(_ pending: Bool) { checkPending = pending }

    // MARK: - The draft

    /// Fills the fields the owner left alone once `fetch` answers; nil is a
    /// failure, which leaves both as they are.
    package func startDraft(_ fetch: @escaping @MainActor () async -> WatchmanDraftedGoal?) {
        guard !isClosed else { return }
        draftTask?.cancel()
        draft = .running
        draftTask = Task { [weak self] in
            let reply = await fetch()
            guard !Task.isCancelled else { return }
            self?.finishDraft(reply)
        }
    }

    private func finishDraft(_ reply: WatchmanDraftedGoal?) {
        guard let reply else {
            draft = .failed
            return
        }
        draft = .none
        if goal == filledGoal {
            filledGoal = reply.goal
            goal = reply.goal
        }
        if trimmedCriteria == filledCriteria {
            filledCriteria = reply.criteria
            criteria = reply.criteria.map { Criterion(text: $0) }
        }
    }

    private func dropDraft() {
        draftTask?.cancel()
        draftTask = nil
        if draft == .running { draft = .none }
    }

    // MARK: - The save

    /// The save starts: a draft still running is dropped.
    package func beginSave() { dropDraft() }

    package func markStale() { isStale = true }

    package func markTakenBack() { (isStale, isTakenBack) = (true, true) }

    /// A session taken back keeps its goal on its target; without one there
    /// is nothing to go on with.
    /// Who approves alone was refused: Reload reads it again.
    package var canReload: Bool {
        isStale ? !(isTakenBack && snapshot.sessionTarget == 0) : reviewsStale || checkPending
    }

    package func handOver(instruction: String?) -> WatchmanHandOver {
        let picks = reviewPicks
        return WatchmanHandOver(
            targetID: snapshot.sessionTarget, goal: trimmedGoal, criteria: trimmedCriteria,
            instruction: instruction, autoMerge: merging == .ask ? mergePick.rawValue : nil,
            reviews: picks.isEmpty ? nil : Dictionary(uniqueKeysWithValues: picks.map { ($0.key.rawValue, $0.value.rawValue) }),
            revision: snapshot.revision, onlyArmed: editing ? true : nil)
    }

    package var goalText: WatchmanGoalText { WatchmanGoalText(goal: trimmedGoal, criteria: trimmedCriteria) }

    /// The stored goal and criteria, as last seen, are the ones on the sheet.
    package var isStored: Bool { snapshot.goal == trimmedGoal && snapshot.criteria == trimmedCriteria }

    /// `goal set` stored `text`: a Retry goes on from its revision and does
    /// not write it again.
    package func goalSaved(_ text: WatchmanGoalText) {
        snapshot = snapshot.saved(text)
        filledGoal = text.goal
        filledCriteria = text.criteria
    }

    /// The setting as read again. A pick the owner may have made stays while
    /// it is still asked.
    package func setMerging(_ now: Merging, pick: WatchmanMergeChoice) {
        if merging != .ask { mergePick = pick }
        merging = now
    }

    /// Watchman merges into main too, or may: the setting was not read.
    package var mergesMain: Bool {
        switch merging {
        case let .fixed(choice): choice == .all
        case .ask: mergePick == .all
        case .unread: true
        case .none: false
        }
    }

    /// `now` holds exactly what this sheet sent, on the same target and one
    /// revision on: a save whose reply was lost did land. A session without a
    /// target has the one the hand-over made, titled with the goal.
    package func landed(in now: WatchmanGoalSnapshot) -> Bool {
        now.goal == trimmedGoal && now.criteria == trimmedCriteria && now.revision == snapshot.revision + 1
            && (save != .handOver || now.ownRow)
            && (snapshot.goalTarget == 0
                ? now.goalTarget != 0 && now.text == trimmedGoal : now.goalTarget == snapshot.goalTarget)
    }

    private var isTyped: Bool { goal != filledGoal || trimmedCriteria != filledCriteria }

    /// Reload after only who approves was refused: the typed goal and
    /// criteria stay, and the writes that follow go where the scope lives
    /// now (a workbench merge moves it to another project). Choices picked
    /// for the project gone do not carry over: the rows start again from the
    /// new project's read. False when the goal or what Save runs changed
    /// too.
    package func rebase(_ now: WatchmanGoalSnapshot) -> Bool {
        guard now.goalTarget == snapshot.goalTarget, now.sessionTarget == snapshot.sessionTarget,
              now.revision == snapshot.revision, Self.save(now, editing: editing) == save else { return false }
        forgetPicks(movingTo: now)
        snapshot = now
        return true
    }

    /// A pick made for another project is not this one's: the rows start
    /// again from the next read (called before it is applied).
    package func forgetPicks(movingTo now: WatchmanGoalSnapshot) {
        guard now.workbenchID != snapshot.workbenchID else { return }
        reviewPicked = [:]
        merging = .none
    }

    /// Goes on from what is stored now. A stored goal replaces the fields;
    /// without one the owner's text stays, and text of the sheet's own gives
    /// way to the new target's. What Save runs follows; with nowhere to keep
    /// the goal the sheet stays taken back. True when a draft is needed.
    package func reload(_ now: WatchmanGoalSnapshot) -> Bool {
        dropDraft()
        let typed = isTyped
        snapshot = now
        guard let save = Self.save(now, editing: editing) else {
            markTakenBack()
            return false
        }
        self.save = save
        (isStale, isTakenBack) = (false, false)
        draft = .none
        if now.goal == nil, typed { return false }
        filledGoal = Self.goalField(now)
        filledCriteria = now.criteria
        goal = filledGoal
        criteria = now.criteria.map { Criterion(text: $0) }
        return now.goal == nil
    }

    /// The sheet went away.
    package func close() {
        isClosed = true
        dropDraft()
    }

    /// Takes over what the owner left in an earlier sheet (he went to Project
    /// settings from it). When the goal or its target moved on since, what he
    /// typed comes back stale, and text of the sheet's own gives way.
    package func restore(_ earlier: WatchmanArmSheetModel) {
        let moved = earlier.snapshot.goalTarget != snapshot.goalTarget || earlier.snapshot.revision != snapshot.revision
        if moved, !earlier.isTyped { return }
        goal = earlier.goal
        criteria = earlier.criteria
        filledGoal = earlier.filledGoal
        filledCriteria = earlier.filledCriteria
        isStale = moved || earlier.isStale
    }
}
