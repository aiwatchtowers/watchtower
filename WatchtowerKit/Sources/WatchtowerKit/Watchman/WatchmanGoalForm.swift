import Foundation
import Observation

/// What the owner types in one Watchman sheet: the goal and its criteria, or the instruction. It remembers the target
/// and the revision it was read at, so a change made elsewhere stops the save instead of being overwritten unseen.
@MainActor
@Observable
public final class WatchmanGoalForm: Identifiable {
    /// What its button runs.
    public enum Purpose: Equatable, Sendable {
        /// Hands the session over with the goal.
        case handOver
        /// Gives a goal to a session Watchman already has without one (`watchman_goal_edit`). Never hands it over again.
        case goalOfArmed
        /// Writes the goal the session shows, its target's or an armed parent's, and nothing else.
        case goal
        /// Changes the instruction of a session Watchman has (`watchman_instruction_edit`), and nothing of its goal.
        case instruction
    }

    public enum Draft: Equatable, Sendable {
        case none, running, filled, failed
    }

    public struct Criterion: Equatable, Identifiable, Sendable {
        public let id = UUID()
        public var text: String

        public init(text: String = "") {
            self.text = text
        }
    }

    /// The goal as typed, with what it was typed on.
    struct Typed: Equatable {
        let targetID: Int64
        let revision: Int
        let goal: String
        let criteria: [String]
        var mergePick: WatchmanAutoMerge?
        var reviewPicks: [WatchmanReviewDoc: WatchmanReviewer] = [:]
        var reviewsCheck: ReviewsCheck?
    }

    /// A hand-over refused for who approves: the sheet waits for a record whose choices differ from those it sent
    /// with, since the same ones would be refused again.
    struct ReviewsCheck: Equatable {
        let base: WatchmanReviews?
    }

    static let maxGoal = 500
    static let maxCriterion = 300
    static let maxCriteria = 12
    static let maxInstruction = 2000

    public private(set) var purpose: Purpose
    public var goal: String
    public var criteria: [Criterion]
    public var instruction: String
    /// The owner's choice while the project has none. Nothing is chosen for him.
    public var mergePick: WatchmanAutoMerge?
    public private(set) var draft = Draft.none
    /// Changed elsewhere, or taken back: saving waits for Reload.
    public private(set) var isStale = false
    public private(set) var problem: String?
    /// The goal stored elsewhere meanwhile, while what is typed here would replace it.
    /// The sheet shows it whenever it is set, stale or not.
    public private(set) var savedElsewhere: (goal: String, criteria: [String])?
    /// Where the goal is written: the session's target, or for `.goal` the target whose goal the session shows.
    private(set) var targetID: Int64
    private(set) var revision: Int
    /// The action that carries this form; nil = not on its way.
    private(set) var writeID: String?
    /// The last refused one, whose reason is `problem`.
    @ObservationIgnored private(set) var refusedID: String?

    private var merging: WatchmanSession.Merging
    /// Who approves on the project, as the record has it; nil = the record does not carry it (an older Mac).
    private var reviews: WatchmanReviews?
    /// The owner's choices for the rows the sheet asks.
    private var reviewPicked: [WatchmanReviewDoc: WatchmanReviewer] = [:]
    /// What `reviews` was when the action on its way was sent.
    private var sentReviews: WatchmanReviews?
    private var reviewsCheck: ReviewsCheck?
    private var filledGoal: String
    private var filledCriteria: [String]
    private var filledInstruction: String

    init(record: WatchmanSession, purpose: Purpose, targetText: String) {
        self.purpose = purpose
        targetID = Self.goalTarget(of: record, purpose: purpose)
        revision = record.goal?.revision ?? 0
        merging = record.merging
        reviews = record.reviews
        let goal = record.goal?.text ?? targetText.trimmingCharacters(in: .whitespacesAndNewlines)
        let criteria = record.goal?.criteria.map(\.text) ?? []
        filledGoal = goal
        filledCriteria = criteria
        filledInstruction = record.instruction
        self.goal = goal
        self.criteria = criteria.map { Criterion(text: $0) }
        instruction = record.instruction
    }

    /// What this record lets the sheet do; nil = it has nowhere to write. `editing`: opened for a session Watchman has.
    static func purpose(for record: WatchmanSession, editing: Bool) -> Purpose? {
        guard editing || record.armed else { return .handOver }
        if record.goal == nil, record.hasOwnArming { return .goalOfArmed }
        return record.targetID == 0 ? nil : .goal
    }

    /// `.goal` writes the goal the session shows, which under an armed parent may be the parent's; the others write on
    /// the session's own target.
    static func goalTarget(of record: WatchmanSession, purpose: Purpose) -> Int64 {
        purpose == .goal ? record.goal?.targetID ?? record.targetID : record.targetID
    }

    // MARK: - What the sheet draws

    public var isSending: Bool { writeID != nil }
    /// What is on its way is what was typed: the fields wait for the answer.
    public var isReadOnly: Bool { isSending }
    /// The button hands over or runs the same command, so it needs to know who merges.
    private var needsMerging: Bool { purpose == .handOver || purpose == .goalOfArmed }
    public var asksMerging: Bool { needsMerging && merging == .notSet }
    /// False: nobody knows who merges here, so the sheet has no button, only the reason.
    public var offersSubmit: Bool { !needsMerging || merging != .unknown }

    /// Who merges, read-only, or why the sheet cannot hand over; nil while it asks.
    public var mergingLine: String? {
        guard needsMerging else { return nil }
        return switch merging {
        case let .stored(choice): WatchmanText.mergingChosen(choice)
        case .notSet: nil
        case .unknown: WatchmanText.mergingUnknown
        }
    }

    /// The documents the sheet asks who approves: only a hand-over asks, and only those the project has not stored.
    /// A goal of a session Watchman already has never asks.
    public var reviewRows: [WatchmanReviewDoc] { purpose == .handOver ? reviews?.unset ?? [] : [] }

    /// A row's selection: the owner's pick, else the pre-fill.
    public func reviewPick(_ doc: WatchmanReviewDoc) -> WatchmanReviewer {
        reviewPicked[doc] ?? reviews?[doc].preFill ?? .me
    }

    public func pickReview(_ doc: WatchmanReviewDoc, _ value: WatchmanReviewer) {
        guard !isReadOnly else { return }
        reviewPicked[doc] = value
    }

    /// Where the rows' pre-fill comes from, while there are rows.
    public var reviewHint: String? {
        guard !reviewRows.isEmpty, let hint = reviews?.hint, !hint.isEmpty else { return nil }
        return hint
    }

    /// Who approves, read-only, once the project has all three stored; nil while it asks, and without the setting.
    public var approvalsLine: String? {
        guard purpose == .handOver, let reviews, reviews.unset.isEmpty else { return nil }
        return WatchmanText.approvalsLine(reviews.values)
    }

    /// Hand over waits for a fresh record of who approves.
    public var waitsForReviews: Bool { reviewsCheck != nil }

    public var limitsLine: String {
        let mergesMain = merging == .stored(.all) || (merging == .notSet && mergePick == .all)
        return "Watchman answers for you until you take it back. "
            + (mergesMain ? "Messages to people and releases stay yours." : "Merging to main, messages to people and releases stay yours.")
    }

    public var isFilled: Bool { !trimmedGoal.isEmpty && !trimmedCriteria.isEmpty }

    /// Why the tower would refuse the goal's text; nil when it would not.
    public var goalProblem: String? {
        let count = trimmedGoal.unicodeScalars.count
        return count > Self.maxGoal ? WatchmanText.tooLong("The goal", count, Self.maxGoal) : nil
    }

    public var criteriaProblem: String? {
        var seen: Set<[UInt8]> = []
        for text in trimmedCriteria {
            // Byte for byte, as the tower compares: Swift's == also equates two spellings of one accent.
            if !seen.insert(Array(text.utf8)).inserted { return "Criterion repeats: \(text)" }
            let count = text.unicodeScalars.count
            if count > Self.maxCriterion { return WatchmanText.tooLong("A criterion", count, Self.maxCriterion) }
        }
        let count = trimmedCriteria.count
        return count > Self.maxCriteria ? "\(count) criteria, at most \(Self.maxCriteria) are kept" : nil
    }

    public var instructionProblem: String? {
        let count = trimmedInstruction.unicodeScalars.count
        return count > Self.maxInstruction ? WatchmanText.tooLong("The instruction", count, Self.maxInstruction) : nil
    }

    public var canSubmit: Bool {
        guard !isStale, !isSending, offersSubmit, !asksMerging || mergePick != nil, reviewsCheck == nil else { return false }
        if purpose == .instruction { return instructionProblem == nil }
        return isFilled && goalProblem == nil && criteriaProblem == nil
    }

    // MARK: - What it sends

    var trimmedGoal: String { Self.trimmed(goal) }
    var trimmedCriteria: [String] { criteria.map { Self.trimmed($0.text) }.filter { !$0.isEmpty } }
    var trimmedInstruction: String { Self.trimmed(instruction) }

    var handOverParams: WatchmanHandOverParams {
        WatchmanHandOverParams(
            targetID: targetID, goal: trimmedGoal, criteria: trimmedCriteria, revision: revision,
            autoMerge: asksMerging ? mergePick?.rawValue : nil,
            reviews: reviewRows.isEmpty ? nil : WatchmanReviewChoices(sentReviewPicks))
    }

    /// What a hand-over sends for the rows: every asked one, picked or pre-filled.
    private var sentReviewPicks: [WatchmanReviewDoc: WatchmanReviewer] {
        Dictionary(uniqueKeysWithValues: reviewRows.map { ($0, reviewPick($0)) })
    }

    var goalEditParams: WatchmanGoalEditParams {
        WatchmanGoalEditParams(
            targetID: targetID, goal: trimmedGoal, criteria: trimmedCriteria, revision: revision,
            autoMerge: asksMerging ? mergePick?.rawValue : nil)
    }

    var instructionEditParams: WatchmanInstructionEditParams {
        WatchmanInstructionEditParams(instruction: trimmedInstruction)
    }

    var goalSetParams: WatchmanGoalSetParams {
        WatchmanGoalSetParams(goal: trimmedGoal, criteria: trimmedCriteria, revision: revision)
    }

    // MARK: - The draft

    func startDraft() { draft = .running }

    func endDraft(_ end: Draft) {
        if draft == .running { draft = end }
    }

    /// Fills the fields the owner left alone.
    func fill(goal drafted: String, criteria draftedCriteria: [String]) {
        guard draft == .running else { return }
        draft = .filled
        let (typedGoal, typedCriteria) = (isGoalTyped, areCriteriaTyped)
        if !typedGoal {
            filledGoal = drafted
            goal = drafted
        }
        if !typedCriteria {
            filledCriteria = draftedCriteria
            criteria = draftedCriteria.map { Criterion(text: $0) }
        }
    }

    /// Moves criteria as the list's drag does.
    public func moveCriteria(fromOffsets source: IndexSet, toOffset destination: Int) {
        guard !isReadOnly, let last = source.last, last < criteria.count, destination <= criteria.count else { return }
        let moved = source.map { criteria[$0] }
        var rest = criteria
        for index in source.reversed() { rest.remove(at: index) }
        rest.insert(contentsOf: moved, at: destination - source.count(in: 0..<destination))
        criteria = rest
    }

    // MARK: - Steps

    func begin(writeID id: String) {
        writeID = id
        sentReviews = reviews
        refusedID = nil
        problem = nil
    }

    /// The tower refused it, or it was not sent. What is typed stays.
    func refuse(id: String, text: String, code: String?) {
        writeID = nil
        refusedID = id
        problem = text
        isStale = code == "stale" || (code == "taken_back" && purpose != .handOver)
        if code == "reviews_unset" || code == "reviews_changed" { reviewsCheck = ReviewsCheck(base: sentReviews) }
    }

    /// The record as it is now. Who merges always follows it; a sheet nobody typed in follows the goal too.
    func follow(_ record: WatchmanSession) {
        if merging != record.merging {
            merging = record.merging
            mergePick = nil
        }
        if reviews != record.reviews {
            reviews = record.reviews
            // A stored one shows the record's value: its pick goes.
            if let unset = reviews?.unset { reviewPicked = reviewPicked.filter { unset.contains($0.key) } }
        }
        liftReviewsCheck()
        guard !isSending, hasMoved(record) else { return }
        if isTakenBack(record) {
            isStale = true
            problem = purpose == .instruction
                ? WatchmanText.instructionTakenBack
                : record.targetID == 0 ? WatchmanText.goalTakenBackNoTarget : WatchmanText.goalTakenBack
        } else if isTyped || isStale || (purpose == .handOver && record.armed) {
            isStale = true
            problem = WatchmanText.changedElsewhere
        } else {
            take(record, purpose: purpose)
        }
    }

    /// Reload has something to take.
    func canReload(_ record: WatchmanSession) -> Bool {
        isStale && !isSending && hasMoved(record) && reloadedPurpose(record) != nil
    }

    /// Goes on from the record. What was typed stays; the rest follows, and a stored goal it would replace is shown.
    func reload(_ record: WatchmanSession) {
        guard canReload(record), let purpose = reloadedPurpose(record) else { return }
        take(record, purpose: purpose)
        isStale = false
        problem = nil
    }

    var typed: Typed? {
        guard purpose != .instruction, isGoalTyped || areCriteriaTyped || isSending || refusedID != nil else { return nil }
        return Typed(
            targetID: targetID, revision: revision, goal: trimmedGoal, criteria: trimmedCriteria,
            mergePick: asksMerging ? mergePick : nil,
            reviewPicks: reviewPicked.filter { reviewRows.contains($0.key) }, reviewsCheck: reviewsCheck)
    }

    var typedInstruction: String? {
        purpose == .instruction && (isTyped || isSending) ? instruction : nil
    }

    /// Puts back what an earlier sheet had.
    func restore(_ typed: Typed) {
        goal = typed.goal
        criteria = typed.criteria.map { Criterion(text: $0) }
        if asksMerging { mergePick = typed.mergePick }
        reviewPicked = typed.reviewPicks.filter { reviewRows.contains($0.key) }
        reviewsCheck = typed.reviewsCheck
        liftReviewsCheck()
        if revision > 0, (typed.targetID, typed.revision) != (targetID, revision), isTyped {
            savedElsewhere = (filledGoal, filledCriteria)
        }
    }

    private var isGoalTyped: Bool { trimmedGoal != Self.trimmed(filledGoal) }
    private var areCriteriaTyped: Bool { trimmedCriteria != filledCriteria }
    private var isTyped: Bool {
        purpose == .instruction ? instruction != filledInstruction : isGoalTyped || areCriteriaTyped
    }

    /// A record whose choices differ from those the refused hand-over went with: the owner sees them, and Hand over
    /// is back.
    private func liftReviewsCheck() {
        if let reviewsCheck, reviews != nil, reviews != reviewsCheck.base { self.reviewsCheck = nil }
    }

    private func reloadedPurpose(_ record: WatchmanSession) -> Purpose? {
        guard purpose == .instruction else { return Self.purpose(for: record, editing: purpose != .handOver) }
        return isTakenBack(record) ? nil : .instruction
    }

    private func isTakenBack(_ record: WatchmanSession) -> Bool {
        (purpose == .goalOfArmed || purpose == .instruction) && !record.hasOwnArming
    }

    private func hasMoved(_ record: WatchmanSession) -> Bool {
        if isTakenBack(record) { return true }
        if purpose == .instruction { return record.instruction != filledInstruction }
        return Self.goalTarget(of: record, purpose: purpose) != targetID || (record.goal?.revision ?? 0) != revision
            || (purpose == .handOver && record.armed)
    }

    private func take(_ record: WatchmanSession, purpose new: Purpose) {
        let (typedGoal, typedCriteria) = (isGoalTyped, areCriteriaTyped)
        if purpose == .instruction, instruction == filledInstruction { instruction = record.instruction }
        filledInstruction = record.instruction
        purpose = new
        targetID = Self.goalTarget(of: record, purpose: new)
        revision = record.goal?.revision ?? 0
        if let stored = record.goal {
            endDraft(.none)
            filledGoal = stored.text
            filledCriteria = stored.criteria.map(\.text)
            if !typedGoal { goal = filledGoal }
            if !typedCriteria { criteria = filledCriteria.map { Criterion(text: $0) } }
            savedElsewhere = new != .instruction && isTyped ? (filledGoal, filledCriteria) : nil
        } else {
            savedElsewhere = nil
        }
    }

    private static func trimmed(_ text: String) -> String {
        text.trimmingCharacters(in: .whitespacesAndNewlines)
    }
}
