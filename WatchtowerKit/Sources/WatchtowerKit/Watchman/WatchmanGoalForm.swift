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
        var draftedFrom: Int64?
        /// The criteria the draft wrote (trimmed), so a sheet opened again still tells them from the owner's.
        var draftedCriteria: Set<String> = []
    }

    /// A hand-over refused for who approves. Hand over waits for Reload, which takes who approves from the record
    /// as it is now and keeps what is typed; the choices made elsewhere meanwhile stay shown.
    struct ReviewsCheck: Equatable {
        /// The refused action and its sentence.
        let id: String
        let text: String
        /// The documents it asked about, as unset when it went.
        let asked: [WatchmanReviewDoc]
        /// Hand over waits for Reload.
        var waits = true
    }

    /// The tower's refusals of a hand-over for who approves.
    static let reviewsCodes: Set<String> = ["reviews_unset", "reviews_changed"]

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
    /// The target whose draft filled the criteria ("drafted from #N"); nil when they were typed or the draft was the
    /// session's alone. A hand-over carries it, and the tower notes it on the new goal's criteria.
    public private(set) var draftedFrom: Int64?
    /// The criteria the draft wrote, trimmed: what `sentDraftedFrom` looks for in what is sent.
    private var draftedCriteria: Set<String> = []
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
    /// Hears the id of each hand-over sent from this form; set when a kept start filled it, or the text it was opened with.
    @ObservationIgnored var handOverSent: (@MainActor (String) -> Void)?
    /// The last refused one, whose reason is `problem`.
    @ObservationIgnored private(set) var refusedID: String?

    private var merging: WatchmanSession.Merging
    /// Who approves on the project, as the record has it; nil = the record does not carry it (an older Mac).
    private var reviews: WatchmanReviews?
    /// The owner's choices for the rows the sheet asks.
    private var reviewPicked: [WatchmanReviewDoc: WatchmanReviewer] = [:]
    /// The record carries who approves in a form this build cannot read.
    private var reviewsUnreadable: Bool
    /// The rows and the choices the action on its way went with, pre-fills included: the waiting sheet shows them.
    private var sentReviews: [WatchmanReviewDoc: WatchmanReviewer] = [:]
    private var reviewsCheck: ReviewsCheck?
    private var filledGoal: String
    private var filledCriteria: [String]
    private var filledInstruction: String
    /// `filledGoal` and `filledCriteria` are the goal stored on `targetID`: the record's, or the last `apply`'s; an
    /// ancestor's, which a hand-over does not replace, is not one. The revision does not say it: a new draft on a reached
    /// goal has one too.
    private var hasStoredGoal = false
    /// The hand-over of a kept start: only an arming of the session's own says it was handed over. A target above it that
    /// is armed, before the sheet opens or while it is open, never turns it into an edit of that target's goal.
    private let isOfKeptStart: Bool

    init(record: WatchmanSession, purpose: Purpose, targetText: String, isOfKeptStart: Bool = false) {
        self.purpose = purpose
        self.isOfKeptStart = isOfKeptStart
        let targetID = Self.goalTarget(of: record, purpose: purpose)
        self.targetID = targetID
        revision = Self.revision(of: record, on: targetID)
        merging = record.merging
        reviews = record.reviews
        reviewsUnreadable = record.reviewsUnreadable
        let goal = record.goal?.text ?? targetText.trimmingCharacters(in: .whitespacesAndNewlines)
        let criteria = record.goal?.criteria.map(\.text) ?? []
        filledGoal = goal
        filledCriteria = criteria
        filledInstruction = record.instruction
        hasStoredGoal = record.goal?.targetID == targetID
        self.goal = goal
        self.criteria = criteria.map { Criterion(text: $0) }
        instruction = record.instruction
    }

    /// The form of a session that is not started yet (`watchman_start`): it asks for what the project has not stored.
    /// `targetID`: the board target it is opened for, 0 for a new task; only a target's draft is "drafted from" one.
    /// The revision is the draft's (`apply`), 0 until then.
    public init(setup: WatchmanSetup, targetText: String?, targetID: Int64) {
        purpose = .handOver
        isOfKeptStart = false
        self.targetID = targetID
        revision = 0
        merging = setup.isProjectValue ? .stored(setup.autoMerge) : .notSet
        reviews = setup.reviews
        reviewsUnreadable = false
        let goal = Self.trimmed(targetText ?? "")
        filledGoal = goal
        filledCriteria = []
        filledInstruction = ""
        self.goal = goal
        criteria = []
        instruction = ""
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

    /// The revision of the goal stored on `targetID`: the goal shown when it is stored there, else 0 (a child session
    /// showing an ancestor's goal has none of its own; the ancestor's revision would make every hand-over stale).
    static func revision(of record: WatchmanSession, on targetID: Int64) -> Int {
        record.goal.map { $0.targetID == targetID ? $0.revision : 0 } ?? 0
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
    /// While the hand-over is on its way, the rows it went with.
    public var reviewRows: [WatchmanReviewDoc] {
        guard purpose == .handOver else { return [] }
        if isSending { return WatchmanReviewDoc.allCases.filter { sentReviews[$0] != nil } }
        return reviews?.unset ?? []
    }

    /// A row's selection: what went while on its way, else the owner's pick, else the pre-fill.
    public func reviewPick(_ doc: WatchmanReviewDoc) -> WatchmanReviewer {
        if isSending, let sent = sentReviews[doc] { return sent }
        return reviewPicked[doc] ?? reviews?[doc].preFill ?? .me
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
        guard purpose == .handOver, reviewRows.isEmpty, let reviews, reviews.unset.isEmpty else { return nil }
        return WatchmanText.approvalsLine(reviews.values)
    }

    /// After a refusal for who approves, while rows are still asked: what was chosen elsewhere for the ones it asked.
    public var reviewsSetMeanwhile: String? {
        guard let reviewsCheck, let reviews, !isSending, !reviewRows.isEmpty else { return nil }
        let stored = reviewsCheck.asked.filter { reviews[$0].isProjectValue }
        guard !stored.isEmpty else { return nil }
        return WatchmanText.reviewsSetMeanwhile(stored.map { ($0, reviews[$0].value) })
    }

    /// The record has who approves but this build cannot read it: no guess, and no hand-over from here.
    public var reviewsUnreadableLine: String? {
        purpose == .handOver && reviewsUnreadable ? WatchmanText.reviewsUnreadable : nil
    }

    /// Hand over waits for Reload after a refusal for who approves.
    /// Only a hand-over asks who approves: a goal edit never waits for it (C7).
    public var waitsForReviews: Bool { purpose == .handOver && reviewsCheck?.waits == true }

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
        guard !isStale, !isSending, offersSubmit, !asksMerging || mergePick != nil, !waitsForReviews,
              reviewsUnreadableLine == nil else { return false }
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
            reviews: reviewRows.isEmpty ? nil : WatchmanReviewChoices(sentReviewPicks), draftedFrom: sentDraftedFrom,
            draftedCriteria: sentDraftedCriteria)
    }

    /// What a start sends, chosen as a hand-over's; nil while the form is not ready. A blank `brief` is left out.
    public func startParams(workbenchID: Int64, brief: String?, uploadIDs: [String]) -> WatchmanStartParams? {
        guard purpose == .handOver, canSubmit else { return nil }
        let filled = handOverParams
        let text = Self.trimmed(brief ?? "")
        return WatchmanStartParams(
            workbenchID: workbenchID, brief: text.isEmpty ? nil : text, uploadIDs: uploadIDs, goal: filled.goal,
            criteria: filled.criteria, revision: filled.revision, autoMerge: filled.autoMerge, reviews: filled.reviews,
            draftedFrom: filled.draftedFrom, draftedCriteria: filled.draftedCriteria)
    }

    /// `draftedFrom` while some criterion sent is still one the draft wrote; nil once the owner retyped them all.
    var sentDraftedFrom: Int64? {
        guard let draftedFrom, !Set(trimmedCriteria).isDisjoint(with: draftedCriteria) else { return nil }
        return draftedFrom
    }

    /// The criteria sent that the draft wrote, with `sentDraftedFrom`; nil without it.
    var sentDraftedCriteria: [String]? {
        sentDraftedFrom == nil ? nil : trimmedCriteria.filter(draftedCriteria.contains)
    }

    /// What a hand-over sends for the rows: every asked one, picked or pre-filled.
    private var sentReviewPicks: [WatchmanReviewDoc: WatchmanReviewer] {
        Dictionary(uniqueKeysWithValues: reviewRows.map { ($0, reviewPick($0)) })
    }

    var goalEditParams: WatchmanGoalEditParams {
        WatchmanGoalEditParams(
            targetID: targetID, goal: trimmedGoal, criteria: trimmedCriteria, revision: revision,
            autoMerge: asksMerging ? mergePick?.rawValue : nil, draftedFrom: sentDraftedFrom,
            draftedCriteria: sentDraftedCriteria)
    }

    var instructionEditParams: WatchmanInstructionEditParams {
        WatchmanInstructionEditParams(instruction: trimmedInstruction)
    }

    var goalSetParams: WatchmanGoalSetParams {
        WatchmanGoalSetParams(goal: trimmedGoal, criteria: trimmedCriteria, revision: revision)
    }

    // MARK: - The draft

    public func startDraft() { draft = .running }

    public func endDraft(_ end: Draft) {
        if draft == .running { draft = end }
    }

    /// Fills the fields the owner left alone. `target`: what it was drafted from, 0 = the session alone.
    func fill(goal drafted: String, criteria draftedCriteria: [String], from target: Int64 = 0) {
        guard draft == .running else { return }
        draft = .filled
        fillUntyped(goal: drafted, criteria: draftedCriteria, from: target)
    }

    /// Takes the start form's draft: its revision always, its text into the fields the owner left alone. A stored goal
    /// is not marked as drafted, and a reached one leaves both fields empty. A stored goal that what is typed would
    /// replace is `savedElsewhere`, whole. The caller matches the action's id: an answer to an older request must not
    /// come here, its revision would replace the newer one.
    public func apply(_ answer: WatchmanStartDraft) {
        guard !isSending else { return }
        revision = answer.revision
        draft = answer.stored || answer.reached ? .none : .filled
        savedElsewhere = nil
        hasStoredGoal = answer.stored && !answer.reached
        if answer.reached {
            fillUntyped(goal: "", criteria: [], from: 0)
        } else {
            fillUntyped(goal: answer.goal, criteria: answer.criteria, from: answer.stored ? 0 : targetID)
            if hasStoredGoal {
                // What is stored is what typed text is compared with from now on, as `take` does.
                (filledGoal, filledCriteria) = (answer.goal, answer.criteria)
                if isTyped { savedElsewhere = (filledGoal, filledCriteria) }
            }
        }
    }

    /// Puts back what a kept `watchman_start` carried, on a form just made for its project: the text counts as typed,
    /// and the choices fill what is still asked. Its revision is not trusted: the form's own, or the next answer's
    /// (`apply`), goes. What it drafted from holds only for the same target.
    public func refill(from kept: WatchmanStartParams) {
        guard !isSending else { return }
        if !hasStoredGoal { (filledGoal, filledCriteria) = ("", []) }
        goal = kept.goal
        criteria = kept.criteria.map { Criterion(text: $0) }
        draftedFrom = targetID > 0 && kept.draftedFrom == targetID ? targetID : nil
        draftedCriteria = draftedFrom == nil ? [] : Set((kept.draftedCriteria ?? []).map(Self.trimmed))
        if asksMerging { mergePick = kept.autoMerge.flatMap(WatchmanAutoMerge.init(rawValue:)) }
        reviewPicked = (kept.reviews?.byDoc ?? [:]).filter { reviewRows.contains($0.key) }
        savedElsewhere = hasStoredGoal && isTyped ? (filledGoal, filledCriteria) : nil
    }

    private func fillUntyped(goal drafted: String, criteria draftedCriteria: [String], from target: Int64) {
        let (typedGoal, typedCriteria) = (isGoalTyped, areCriteriaTyped)
        if !typedGoal {
            filledGoal = drafted
            goal = drafted
        }
        if !typedCriteria {
            filledCriteria = draftedCriteria
            criteria = draftedCriteria.map { Criterion(text: $0) }
            draftedFrom = target > 0 && !draftedCriteria.isEmpty ? target : nil
            self.draftedCriteria = Set(draftedCriteria.map(Self.trimmed))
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
        sentReviews = purpose == .handOver ? sentReviewPicks : [:]
        writeID = id
        reviewsCheck = nil
        refusedID = nil
        problem = nil
    }

    /// The tower refused it, or it was not sent. What is typed stays.
    func refuse(id: String, text: String, code: String?) {
        writeID = nil
        refusedID = id
        problem = text
        isStale = code == "stale" || (code == "taken_back" && purpose != .handOver)
        if Self.reviewsCodes.contains(code ?? "") {
            reviewsCheck = ReviewsCheck(id: id, text: text, asked: WatchmanReviewDoc.allCases.filter { sentReviews[$0] != nil })
        }
    }

    /// The record as it is now. Who merges always follows it; a sheet nobody typed in follows the goal too.
    func follow(_ record: WatchmanSession) {
        if merging != record.merging {
            merging = record.merging
            mergePick = nil
        }
        reviewsUnreadable = record.reviewsUnreadable
        if reviews != record.reviews {
            reviews = record.reviews
            // A stored one shows the record's value: its pick goes.
            if let unset = reviews?.unset { reviewPicked = reviewPicked.filter { unset.contains($0.key) } }
        }
        guard !isSending, hasMoved(record) else { return }
        if isTakenBack(record) {
            isStale = true
            problem = purpose == .instruction
                ? WatchmanText.instructionTakenBack
                : record.targetID == 0 ? WatchmanText.goalTakenBackNoTarget : WatchmanText.goalTakenBack
        } else if isTyped || isStale || isHandedOver(record) {
            isStale = true
            problem = WatchmanText.changedElsewhere
        } else {
            take(record, purpose: purpose)
        }
    }

    /// Reload has something to take.
    /// After a refusal for who approves, any record that has them: it is what the tower last said, and one that is
    /// still behind is refused again, never applied.
    func canReload(_ record: WatchmanSession) -> Bool {
        guard !isSending else { return false }
        if isStale { return hasMoved(record) && reloadedPurpose(record) != nil }
        return waitsForReviews && record.reviews != nil
    }

    /// Reload would turn the sheet into an edit of the goal of a target above the session.
    func movesToTargetAbove(_ record: WatchmanSession) -> Bool {
        guard isStale, reloadedPurpose(record) == .goal else { return false }
        let target = Self.goalTarget(of: record, purpose: .goal)
        return target != targetID && target != record.targetID
    }

    /// Goes on from the record. What was typed stays; the rest follows, and a stored goal it would replace is shown.
    func reload(_ record: WatchmanSession) {
        guard canReload(record) else { return }
        if isStale, let purpose = reloadedPurpose(record) {
            take(record, purpose: purpose)
            isStale = false
        }
        reviewsCheck?.waits = false
        problem = nil
        follow(record)
    }

    var typed: Typed? {
        guard purpose != .instruction, isGoalTyped || areCriteriaTyped || isSending || refusedID != nil else { return nil }
        return Typed(
            targetID: targetID, revision: revision, goal: trimmedGoal, criteria: trimmedCriteria,
            mergePick: asksMerging ? mergePick : nil,
            reviewPicks: isSending ? sentReviews : reviewPicked.filter { reviewRows.contains($0.key) },
            reviewsCheck: reviewsCheck, draftedFrom: sentDraftedFrom,
            draftedCriteria: sentDraftedFrom == nil ? [] : draftedCriteria)
    }

    var typedInstruction: String? {
        purpose == .instruction && (isTyped || isSending) ? instruction : nil
    }

    /// Puts back what an earlier sheet had.
    func restore(_ typed: Typed) {
        goal = typed.goal
        criteria = typed.criteria.map { Criterion(text: $0) }
        draftedFrom = typed.targetID == targetID ? typed.draftedFrom : nil
        // Only the criteria the draft wrote count as the draft's (H6), not every one kept.
        draftedCriteria = draftedFrom == nil ? [] : typed.draftedCriteria
        if asksMerging { mergePick = typed.mergePick }
        reviewPicked = typed.reviewPicks.filter { reviewRows.contains($0.key) }
        // Only a hand-over waits for it; a sheet that opens as a goal edit drops it (C7).
        if purpose == .handOver, let check = typed.reviewsCheck, check.waits {
            // Refused while no sheet was open, or before it closed: this one says why and waits the same.
            reviewsCheck = check
            refusedID = check.id
            problem = check.text
        }
        if revision > 0, (typed.targetID, typed.revision) != (targetID, revision), isTyped {
            savedElsewhere = (filledGoal, filledCriteria)
        }
    }

    private var isGoalTyped: Bool { trimmedGoal != Self.trimmed(filledGoal) }
    private var areCriteriaTyped: Bool { trimmedCriteria != filledCriteria }
    private var isTyped: Bool {
        purpose == .instruction ? instruction != filledInstruction : isGoalTyped || areCriteriaTyped
    }

    private func reloadedPurpose(_ record: WatchmanSession) -> Purpose? {
        if isOfKeptStart, purpose == .handOver, !record.hasOwnArming { return .handOver }
        guard purpose == .instruction else { return Self.purpose(for: record, editing: purpose != .handOver) }
        return isTakenBack(record) ? nil : .instruction
    }

    private func isTakenBack(_ record: WatchmanSession) -> Bool {
        (purpose == .goalOfArmed || purpose == .instruction) && !record.hasOwnArming
    }

    private func hasMoved(_ record: WatchmanSession) -> Bool {
        if isTakenBack(record) { return true }
        if purpose == .instruction { return record.instruction != filledInstruction }
        return Self.goalTarget(of: record, purpose: purpose) != targetID || Self.revision(of: record, on: targetID) != revision
            || isHandedOver(record)
    }

    /// Somebody else handed the session over while this hand-over is open.
    private func isHandedOver(_ record: WatchmanSession) -> Bool {
        purpose == .handOver && (isOfKeptStart ? record.hasOwnArming : record.armed)
    }

    private func take(_ record: WatchmanSession, purpose new: Purpose) {
        let (typedGoal, typedCriteria) = (isGoalTyped, areCriteriaTyped)
        if new != .handOver { reviewsCheck = nil }
        if purpose == .instruction, instruction == filledInstruction { instruction = record.instruction }
        filledInstruction = record.instruction
        purpose = new
        targetID = Self.goalTarget(of: record, purpose: new)
        revision = Self.revision(of: record, on: targetID)
        hasStoredGoal = record.goal?.targetID == targetID
        if let stored = record.goal {
            endDraft(.none)
            filledGoal = stored.text
            filledCriteria = stored.criteria.map(\.text)
            if !typedGoal { goal = filledGoal }
            if !typedCriteria { criteria = filledCriteria.map { Criterion(text: $0) } }
            savedElsewhere = new != .instruction && hasStoredGoal && isTyped ? (filledGoal, filledCriteria) : nil
        } else {
            savedElsewhere = nil
        }
    }

    private static func trimmed(_ text: String) -> String {
        text.trimmingCharacters(in: .whitespacesAndNewlines)
    }
}
