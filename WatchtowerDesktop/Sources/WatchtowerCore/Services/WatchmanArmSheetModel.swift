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
        /// It could not be read: nothing is asked and nothing is sent.
        case unread(String)
        /// In no project.
        case none
    }

    nonisolated package static let maxGoal = 500
    nonisolated package static let maxCriterion = 300
    nonisolated package static let maxCriteria = 12

    package private(set) var snapshot: WatchmanGoalSnapshot
    package let save: Save
    package private(set) var merging: Merging
    package var mergePick: WatchmanMergeChoice
    package var goal: String
    package private(set) var criteria: [Criterion]
    package private(set) var draft: DraftState = .none
    /// The last save found the goal or the session's target changed
    /// elsewhere: only Reload goes on.
    package private(set) var isStale = false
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
        draft: DraftState = .none
    ) {
        self.snapshot = snapshot
        self.save = save
        self.merging = merging
        self.mergePick = mergePick
        self.draft = draft
        filledGoal = Self.goalField(snapshot)
        filledCriteria = snapshot.criteria
        goal = filledGoal
        criteria = snapshot.criteria.map { Criterion(text: $0) }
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

    package var canSave: Bool { isFilled && goalProblem == nil && criteriaProblem == nil && !isStale && !isClosed }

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

    package func handOver(instruction: String?) -> WatchmanHandOver {
        WatchmanHandOver(targetID: snapshot.sessionTarget, goal: trimmedGoal, criteria: trimmedCriteria,
                         instruction: instruction, autoMerge: merging == .ask ? mergePick.rawValue : nil,
                         revision: snapshot.revision)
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

    /// The project has its own setting now: nothing is asked any more.
    package func fixMerging(_ choice: WatchmanMergeChoice) { merging = .fixed(choice) }

    /// `now` holds exactly what this sheet sent, one revision on: a save
    /// whose reply was lost did land.
    package func landed(in now: WatchmanGoalSnapshot) -> Bool {
        now.goal == trimmedGoal && now.criteria == trimmedCriteria && now.revision == snapshot.revision + 1
            && (save != .handOver || now.ownRow)
    }

    /// Goes on from what is stored now. A stored goal replaces the fields;
    /// without one the owner's text stays, and text of the sheet's own gives
    /// way to the new target's. True when that one needs a draft.
    package func reload(_ now: WatchmanGoalSnapshot) -> Bool {
        dropDraft()
        let typed = goal != filledGoal || trimmedCriteria != filledCriteria
        snapshot = now
        isStale = false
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

    /// Takes over what the owner left in an earlier sheet of the same
    /// snapshot (he went to Project settings from it); false when the goal
    /// or the target moved on since.
    package func restore(_ earlier: WatchmanArmSheetModel) -> Bool {
        guard earlier.snapshot == snapshot, earlier.save == save else { return false }
        goal = earlier.goal
        criteria = earlier.criteria
        filledGoal = earlier.filledGoal
        filledCriteria = earlier.filledCriteria
        return true
    }
}
