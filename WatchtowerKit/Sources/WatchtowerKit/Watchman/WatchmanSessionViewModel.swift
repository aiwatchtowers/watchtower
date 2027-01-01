import Foundation
import Observation
import WatchtowerSync

/// One session's Watchman mode on the phone: which screen it opens in, the sheets, and the changes on their way.
///
/// The tower's record is the truth. The Mac, the CLI, the orchestrator and an approved card of the Watchman chat write
/// the same goal and arming: for a goal the first writer wins and a later one is refused as stale, for the arming the
/// last one wins, and an edit from here never hands over a session that was taken back. One instance per session, so a
/// late outcome reaches the session it was made for.
@MainActor
@Observable
public final class WatchmanSessionViewModel {
    /// What the app does for the model.
    public struct Link {
        /// Queues the action under `id`.
        let send: @MainActor (_ id: String, _ kind: ActionKind, _ entity: String, _ params: [String: JSONValue]) async throws -> Void
        /// Removes a failed row from the outbox.
        let dismiss: @MainActor (_ id: String) -> Void
        /// Takes an unanswered action back from the outbox if the tower cannot have it yet.
        let withdraw: @MainActor (_ id: String) async -> Void
        /// The sentence for a `send` that threw.
        let sendError: @MainActor (Error) -> String
        /// The sentence for an action the tower never got.
        let undelivered: @MainActor () -> String

        public init(
            send: @escaping @MainActor (_ id: String, _ kind: ActionKind, _ entity: String, _ params: [String: JSONValue]) async throws -> Void,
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

    public enum Screen: Equatable, Sendable {
        case workchat, watchman
    }

    /// "Session is yours", after a Take back landed.
    public struct Toast: Equatable, Sendable {
        /// Names the Take back in its undo; nil = nothing to undo.
        public let takenAt: String?
        let until: Date
        /// When the Undo goes away while the toast stays: the end of the tower's undo window.
        var undoUntil: Date?
    }

    private struct Write {
        enum Step: Equatable {
            case sending
            /// The outbox has the row; such a row goes away only when the tower applied it.
            case queued
            /// Applied; the record shows it, or stops being waited for at `limit`.
            case applied(revision: Int64?, limit: Date)
        }

        let id: String
        let kind: ActionKind
        var step: Step
    }

    private struct Kept<Text> {
        let text: Text
        /// The action that carries it; nil when it was never sent or came back.
        let writeID: String?
        /// The sheet's `handOverSent`: text a kept start filled keeps its link while the sheet is closed.
        var handOverSent: (@MainActor (String) -> Void)?

        /// Not on its way any more.
        var returned: Self { Self(text: text, writeID: nil, handOverSent: handOverSent) }
    }

    private struct Failure {
        let id: String
        let kind: ActionKind
        /// It would have changed who has the session, not only a text.
        let arms: Bool
        let text: String
        /// The Not delivered list has it and can send it again.
        var undelivered = false
        /// It is a row of the outbox.
        var isRow = true
        var hidden = false
    }

    /// The kinds whose outcome the owner waits for. A draft has its own place in the sheet, a chat its own screen.
    private static let writeKinds: Set<ActionKind> = [
        .watchmanHandOver, .watchmanTakeBack, .watchmanUndoTakeBack, .watchmanGoalSet, .watchmanGoalEdit,
        .watchmanInstructionEdit
    ]
    /// The kinds that change a goal or an instruction, never who has the session.
    private static let editKinds: Set<ActionKind> = [.watchmanGoalSet, .watchmanGoalEdit, .watchmanInstructionEdit]
    /// Every kind the model reads from the outbox.
    public static let kinds = writeKinds.union([.watchmanGoalDraft])

    static let toastTime: TimeInterval = 8
    /// How long after the applied Take back its Undo is offered: the tower keeps the Take back for its undo 38 s
    /// (`db.WatchmanTakebackKeep`) from its own clock, and the undo needs its way there.
    static let undoWait: TimeInterval = 30
    /// How long an applied change waits for a record that shows it.
    static let appliedWait: TimeInterval = 60
    /// How long a draft may take: the tower gives the model 90 s.
    public static let draftWait: TimeInterval = 120

    public let sessionID: Int64
    /// Nil until the tower publishes one; an older tower never does.
    public private(set) var record: WatchmanSession?
    /// The agent the session runs, from its `terminal_session` record; nil until that is here.
    public private(set) var agent: TerminalSessionState.Agent?
    /// The open sheet.
    public private(set) var form: WatchmanGoalForm?
    public private(set) var toast: Toast?
    /// What the tower added to a change it made.
    public private(set) var notice: String?
    private var writes: [Write] = []
    private var failures: [Failure] = []

    /// What a closed sheet had typed, until it lands.
    /// By the target it was typed for: text of a hand-over is not a goal for the armed target above, nor the other way.
    @ObservationIgnored private var keptGoals: [Int64: Kept<WatchmanGoalForm.Typed>] = [:]
    @ObservationIgnored private var keptInstruction: Kept<String>?
    @ObservationIgnored private var draft: (id: String, limit: Date)?
    /// A Take back the tower applied, until the record says whether the session is the owner's now.
    @ObservationIgnored private var takenBack: (takenAt: String?, undoBy: Date, limit: Date)?
    /// Drafts taken back once.
    @ObservationIgnored private var withdrawnDrafts: Set<String> = []
    /// Actions whose applied echo came: an older list of rows must not bring one back.
    @ObservationIgnored private var echoed: Set<String> = []
    @ObservationIgnored private var dismissedRows: Set<String> = []
    @ObservationIgnored private let link: Link
    @ObservationIgnored private let now: @MainActor () -> Date
    @ObservationIgnored private let wait: @MainActor (Date) async throws -> Void
    @ObservationIgnored private(set) var sending: Task<Void, Never>?
    @ObservationIgnored private(set) var withdrawing: Task<Void, Never>?
    /// Wakes the model at the next time limit.
    @ObservationIgnored private(set) var timer: Task<Void, Never>?

    /// `wait` returns at the given moment of `now`'s clock.
    public init(
        sessionID: Int64,
        link: Link,
        now: @escaping @MainActor () -> Date = { Date() },
        wait: @escaping @MainActor (Date) async throws -> Void = {
            try await Task.sleep(for: .seconds(max(0, $0.timeIntervalSinceNow)))
        }
    ) {
        self.sessionID = sessionID
        self.link = link
        self.now = now
        self.wait = wait
    }

    // MARK: - What the views draw

    /// A session Watchman has without a goal (handed over before goals) stays in the workchat, and so does one whose goal
    /// another session, its umbrella, shows.
    public var screen: Screen {
        guard let record, record.armed, record.goal != nil, record.umbrellaSessionID == 0 else { return .workchat }
        return .watchman
    }
    public var showsWatchmanButton: Bool { record?.armed == true }
    /// The tower refuses a session whose agent Watchman cannot take, so none is offered for it, nor before the session's
    /// own record says which agent it runs.
    private var agentCanBeHandedOver: Bool {
        agent.map { AgentSessionCapabilities.canBeHandedToWatchman(wireAgent: $0.rawValue) } ?? false
    }
    public var canHandOver: Bool {
        agentCanBeHandedOver && record?.armed == false && !isWriting(.watchmanHandOver, .watchmanUndoTakeBack)
    }
    /// A kept start's hand-over also goes when Watchman has the session only through a target above it: that is not a
    /// hand-over with the owner's goal.
    public var canHandOverKept: Bool {
        guard let record, agentCanBeHandedOver else { return false }
        return !record.hasOwnArming && !isWriting(.watchmanHandOver, .watchmanUndoTakeBack)
    }
    public var canEditGoal: Bool { record?.armed == true && !isWriting(.watchmanHandOver, .watchmanGoalSet, .watchmanGoalEdit) }
    public var canEditInstruction: Bool {
        record?.hasOwnArming == true && record?.goal != nil && !isWriting(.watchmanHandOver, .watchmanInstructionEdit)
    }
    public var canTakeBack: Bool { record?.hasOwnArming == true && !isWriting(.watchmanTakeBack) }
    public var waitingText: String? { writes.isEmpty ? nil : WatchmanText.sentWaits }
    public var canReload: Bool { record.map { form?.canReload($0) ?? false } ?? false }

    /// Why a change did not land, unless its sheet is open and says so.
    public var problem: String? { failures.last { !$0.hidden && $0.id != form?.refusedID }?.text }

    /// The goal that ended and gave the session back.
    public var reachedGoal: WatchmanSession.Goal? {
        guard let record, !record.armed, record.goal?.reachedAt != nil else { return nil }
        return record.goal
    }

    public enum ReachedAction: Hashable, Sendable { case finish, newGoal, progress }

    /// The goal-reached card's buttons, in order: a new goal is a hand-over, so only when that is offered.
    public var reachedActions: [ReachedAction] {
        var actions: [ReachedAction] = [.finish]
        if canHandOver { actions.append(.newGoal) }
        if record?.progress != nil { actions.append(.progress) }
        return actions
    }

    /// A task of the progress; nil once it is gone.
    public func item(_ targetID: Int64) -> WatchmanProgress.Item? {
        record?.progress?.items.first { $0.targetID == targetID }
    }

    /// A criterion with its place in the list; nil once it was replaced.
    public func criterion(_ id: Int64) -> (number: Int, criterion: WatchmanSession.Criterion)? {
        guard let criteria = record?.goal?.criteria, let index = criteria.firstIndex(where: { $0.id == id }) else { return nil }
        return (index + 1, criteria[index])
    }

    // MARK: - The sheets

    /// `targetText`: the goal to start from while the target has none. `kept`: a start from the phone that did not end
    /// in a hand-over; its goal, criteria and picks fill the sheet, and no draft is asked for. `sent` hears the id of
    /// each hand-over sent from the sheet `kept` filled, also once that sheet was closed and opened again. Text of an
    /// earlier closed sheet goes before `kept`: then `sent` hears nothing, and the `sent` that text came with does.
    public func openHandOver(
        targetText: String,
        kept: WatchmanStartParams? = nil,
        sent: (@MainActor (_ actionID: String) -> Void)? = nil
    ) {
        guard kept == nil ? canHandOver : canHandOverKept else { return }
        open(editing: false, targetText: targetText, kept: kept, sent: sent)
    }

    public func openGoal(targetText: String) {
        guard canEditGoal else { return }
        open(editing: true, targetText: targetText)
    }

    /// What was typed for this session's goal in a closed sheet of `other`, which showed the goal before: it comes up in
    /// the next goal sheet here. Text already on its way stays with its save.
    public func takeTypedGoal(from other: WatchmanSessionViewModel) {
        guard let record, record.armed, let target = record.goal?.targetID, keptGoals[target] == nil,
              other.record.map({ $0.armed && $0.goal?.targetID == target }) ?? true,
              let kept = other.keptGoals[target], kept.writeID == nil else { return }
        keptGoals[target] = Kept(text: kept.text, writeID: nil)
        other.keptGoals[target] = nil
    }

    public func openInstruction() {
        guard canEditInstruction, let record else { return }
        let form = WatchmanGoalForm(record: record, purpose: .instruction, targetText: "")
        // Taken into the sheet: from now on the sheet keeps it, and a later save carries it.
        if let keptInstruction { form.instruction = keptInstruction.text }
        keptInstruction = nil
        self.form = form
    }

    public func closeForm() {
        guard let form else { return }
        dropDraft()
        if form.purpose == .instruction {
            keptInstruction = form.typedInstruction.map { Kept(text: $0, writeID: form.writeID) }
        } else if let typed = form.typed {
            // An untouched sheet leaves what waits: it may have followed the record to a target it did not open on.
            keptGoals[form.targetID] = Kept(text: typed, writeID: form.writeID, handOverSent: form.handOverSent)
        }
        self.form = nil
        if let seen = failures.first(where: { $0.id == form.refusedID }) { forget(seen) }
    }

    public func reload() {
        guard let record, let form, form.canReload(record) else { return }
        if form.movesToTargetAbove(record) {
            // What was typed waits for its own target; the goal of the one above opens as it is stored.
            closeForm()
            open(editing: true, targetText: "")
            return
        }
        form.reload(record)
        if form.draft != .running { dropDraft() }
    }

    public func submit() {
        guard let form, form.canSubmit else { return }
        dropDraft()
        switch form.purpose {
        case .goal:
            let entity = SliceKind.workbenchTarget.recordName(id: String(form.targetID))
            send(form.goalSetParams, entity: entity, from: form)
        case .goalOfArmed:
            send(form.goalEditParams, entity: sessionEntity, from: form)
        case .instruction:
            send(form.instructionEditParams, entity: sessionEntity, from: form)
        case .handOver:
            send(form.handOverParams, entity: sessionEntity, from: form)
        }
    }

    // MARK: - Take back

    public func takeBack() {
        guard canTakeBack else { return }
        // What it ends is not waited for any more.
        writes.removeAll { if case .applied = $0.step { true } else { false } }
        toast = nil
        takenBack = nil
        send(.watchmanTakeBack, entity: sessionEntity, params: [:], arms: true)
    }

    public func undo() {
        guard let takenAt = toast?.takenAt else { return }
        toast = nil
        takenBack = nil
        writes.removeAll { if case .applied = $0.step { true } else { false } }
        send(WatchmanUndoTakeBackParams(takenAt: takenAt), entity: sessionEntity)
    }

    // MARK: - What the owner has read

    public func dismissProblem() {
        failures.filter { !$0.hidden }.forEach(forget)
    }

    public func dismissNotice() { notice = nil }

    // MARK: - What arrives

    public func receive(agent fresh: TerminalSessionState.Agent?) {
        if fresh != agent { agent = fresh }
    }

    public func receive(record fresh: WatchmanSession?) {
        guard fresh != record else { return }
        record = fresh
        if let fresh, let form {
            form.follow(fresh)
            if form.draft != .running { dropDraft() }
        }
        settle()
    }

    /// The outbox's rows, in full, on every change.
    public func receive(rows: [PendingAction]) {
        let mine = rows.filter { isMine($0.action) && !echoed.contains($0.id) }.sorted { $0.createdAt < $1.createdAt }
        receiveDrafts(mine.filter { $0.action.kind == .watchmanGoalDraft })
        let saves = mine.filter { Self.writeKinds.contains($0.action.kind) }
        for row in saves {
            if row.state == .failed {
                receiveFailed(row)
            } else if let index = writes.firstIndex(where: { $0.id == row.id }) {
                if writes[index].step == .sending { writes[index].step = .queued }
            } else {
                // From before a relaunch, or sent again from the Not delivered list.
                writes.append(Write(id: row.id, kind: row.action.kind, step: .queued))
            }
        }
        let ids = Set(saves.map(\.id))
        for write in writes where write.step == .queued && !ids.contains(write.id) {
            markApplied(write.id, revision: nil)
        }
        // The Not delivered list dismissed it or sent it again.
        failures.removeAll { $0.isRow && !ids.contains($0.id) }
        settle()
    }

    /// An `applied` echo of any action.
    public func receiveApplied(_ action: ActionRequestPayload) {
        guard isMine(action), echoed.insert(action.id).inserted else { return }
        if action.kind == .watchmanGoalDraft {
            if action.id == draft?.id { finishDraft(action.result) }
        } else {
            let revision: Int64? = if case let .integer(value)? = action.result?["revision"] { value } else { nil }
            markApplied(action.id, revision: revision)
            failures.removeAll { $0.id == action.id }
            if case let .string(warning)? = action.result?["warning"], !warning.isEmpty { notice = warning }
            if action.kind == .watchmanTakeBack {
                // The toast waits for the record: a target above may still hand the session to Watchman.
                let takenAt: String? = if case let .string(value)? = action.result?["taken_at"] { value } else { nil }
                let time = now()
                takenBack = (takenAt, time.addingTimeInterval(Self.undoWait), time.addingTimeInterval(Self.appliedWait))
            }
        }
        settle()
    }

    // MARK: - Sending

    private var sessionEntity: String { SliceKind.terminalSession.recordName(id: String(sessionID)) }

    private func isWriting(_ kinds: ActionKind...) -> Bool { writes.contains { kinds.contains($0.kind) } }

    /// The entity of a goal's write is its target, which other sessions can share: each of them shows it.
    private func isMine(_ action: ActionRequestPayload) -> Bool {
        guard Self.kinds.contains(action.kind) else { return false }
        if action.kind != .watchmanGoalSet { return action.entityID == String(sessionID) }
        let shown = record.map { $0.goal?.targetID ?? $0.targetID } ?? 0
        return writes.contains { $0.id == action.id } || failures.contains { $0.id == action.id }
            || (shown != 0 && action.entityID == String(shown))
    }

    private func send<P: ActionParams>(_ params: P, entity: String, from form: WatchmanGoalForm? = nil) {
        do {
            let arms = !Self.editKinds.contains(P.actionKind)
            send(P.actionKind, entity: entity, params: try params.wireParams(), arms: arms, from: form)
        } catch {
            form?.refuse(id: UUID().uuidString, text: link.sendError(error), code: nil)
        }
    }

    private func send(
        _ kind: ActionKind,
        entity: String,
        params: [String: JSONValue],
        arms: Bool,
        from form: WatchmanGoalForm? = nil
    ) {
        let id = UUID().uuidString
        // The newest word on who has the session replaces the older ones, and an edit the older edits.
        let replaced = failures.filter { $0.arms == arms }
        form?.begin(writeID: id)
        if kind == .watchmanHandOver { form?.handOverSent?(id) }
        writes.append(Write(id: id, kind: kind, step: .sending))
        sending = Task { [link] in
            do {
                try await link.send(id, kind, entity, params)
                replaced.forEach(dismiss)
            } catch {
                // A row in the outbox reports for itself.
                guard writes.contains(where: { $0.id == id && $0.step == .sending }) else { return }
                fail(Failure(id: id, kind: kind, arms: arms, text: link.sendError(error), isRow: false), code: nil)
            }
        }
    }

    private func markApplied(_ id: String, revision: Int64?) {
        if let index = writes.firstIndex(where: { $0.id == id }) {
            let limit = now().addingTimeInterval(Self.appliedWait)
            writes[index].step = .applied(revision: revision, limit: limit)
        }
        if form?.writeID == id { form = nil }
        keptGoals = keptGoals.filter { $0.value.writeID != id }
        if keptInstruction?.writeID == id { keptInstruction = nil }
    }

    private func receiveFailed(_ row: PendingAction) {
        if dismissedRows.contains(row.id) {
            link.dismiss(row.id)
            return
        }
        guard !failures.contains(where: { $0.id == row.id && $0.isRow }) else { return }
        let undelivered = row.delivery == .undelivered || row.undeliveredReason != nil
        let code: String? = if case let .string(value)? = row.result?["code"] { value } else { nil }
        let text = undelivered
            ? link.undelivered()
            : refusalText(row.action.kind, code: code) ?? row.failureText(fallback: WatchmanText.notDone)
        keepText(of: row.action, refused: undelivered ? nil : code, text: text)
        fail(
            Failure(
                id: row.id, kind: row.action.kind, arms: !Self.editKinds.contains(row.action.kind), text: text,
                undelivered: undelivered),
            code: code)
    }

    /// The spec's sentence for a conflict the tower names by its code; nil = the tower's own.
    private func refusalText(_ kind: ActionKind, code: String?) -> String? {
        switch (code, kind) {
        case ("too_late", _): WatchmanText.tooLateToUndo
        case ("stale", _): WatchmanText.changedElsewhere
        case ("taken_back", .watchmanInstructionEdit): WatchmanText.instructionTakenBack
        case ("taken_back", .watchmanGoalEdit), ("taken_back", .watchmanGoalSet):
            record?.targetID == 0 ? WatchmanText.goalTakenBackNoTarget : WatchmanText.goalTakenBack
        case ("taken_back", _): WatchmanText.handOverTakenBack
        case ("reviews_unset", _): WatchmanText.reviewsToChoose
        case ("reviews_changed", _): WatchmanText.reviewsSetElsewhere
        default: nil
        }
    }

    private func fail(_ failure: Failure, code: String?) {
        writes.removeAll { $0.id == failure.id }
        failures.append(failure)
        // The text of a closed sheet came back; the Not delivered list can still send an undelivered one.
        if !failure.undelivered {
            keptGoals = keptGoals.mapValues { $0.writeID == failure.id ? $0.returned : $0 }
            if let kept = keptInstruction, kept.writeID == failure.id { keptInstruction = kept.returned }
        }
        guard let form, form.writeID == failure.id else { return }
        form.refuse(id: failure.id, text: failure.text, code: code)
        if let record { form.follow(record) }
    }

    private func forget(_ failure: Failure) {
        if failure.undelivered, let index = failures.firstIndex(where: { $0.id == failure.id }) {
            failures[index].hidden = true
        } else {
            dismiss(failure)
        }
    }

    private func dismiss(_ failure: Failure) {
        failures.removeAll { $0.id == failure.id }
        guard failure.isRow else { return }
        dismissedRows.insert(failure.id)
        link.dismiss(failure.id)
    }

    /// A refused text whose sheet is gone, also one of an earlier run, is there again when the sheet opens; refused
    /// for who approves, that sheet says why and waits for Reload as the open one would have.
    private func keepText(of action: ActionRequestPayload, refused code: String?, text: String) {
        guard form?.writeID != action.id else { return }
        let params = action.params
        var typed: WatchmanGoalForm.Typed?
        switch action.kind {
        case .watchmanInstructionEdit:
            if let sent = try? WatchmanInstructionEditParams(wireParams: params) {
                keptInstruction = keptInstruction ?? Kept(text: sent.instruction, writeID: nil)
            }
        case .watchmanHandOver:
            typed = (try? WatchmanHandOverParams(wireParams: params)).map {
                .init(targetID: $0.targetID, revision: $0.revision, goal: $0.goal, criteria: $0.criteria,
                      mergePick: $0.autoMerge.flatMap(WatchmanAutoMerge.init(rawValue:)), reviewPicks: $0.reviews?.byDoc ?? [:],
                      draftedFrom: $0.draftedFrom, draftedCriteria: Set($0.draftedCriteria ?? []))
            }
        case .watchmanGoalEdit:
            typed = (try? WatchmanGoalEditParams(wireParams: params)).map {
                .init(targetID: $0.targetID, revision: $0.revision, goal: $0.goal, criteria: $0.criteria,
                      mergePick: $0.autoMerge.flatMap(WatchmanAutoMerge.init(rawValue:)),
                      draftedFrom: $0.draftedFrom, draftedCriteria: Set($0.draftedCriteria ?? []))
            }
        case .watchmanGoalSet:
            typed = (try? WatchmanGoalSetParams(wireParams: params)).map {
                .init(targetID: action.entityID.flatMap(Int64.init) ?? 0, revision: $0.revision, goal: $0.goal, criteria: $0.criteria)
            }
        default:
            break
        }
        guard let typed else { return }
        let held = keptGoals[typed.targetID] ?? Kept(text: typed, writeID: nil)
        keptGoals[typed.targetID] = held
        if action.kind == .watchmanHandOver, WatchmanGoalForm.reviewsCodes.contains(code ?? "") {
            var kept = held.text
            let asked = (try? WatchmanHandOverParams(wireParams: params))?.reviews?.byDoc.keys
            kept.reviewsCheck = .init(
                id: action.id, text: text, asked: WatchmanReviewDoc.allCases.filter { asked?.contains($0) == true })
            keptGoals[typed.targetID] = Kept(text: kept, writeID: nil, handOverSent: held.handOverSent)
        }
    }

    // MARK: - The draft

    private func open(
        editing: Bool,
        targetText: String,
        kept: WatchmanStartParams? = nil,
        sent: (@MainActor (String) -> Void)? = nil
    ) {
        guard let record else { return }
        // A kept start is a hand-over even while a target above the session is armed for it: the goal goes on its own.
        let isKeptHandOver = !editing && kept != nil && !record.hasOwnArming
        guard let purpose = isKeptHandOver ? .handOver : WatchmanGoalForm.purpose(for: record, editing: editing) else { return }
        let form = WatchmanGoalForm(record: record, purpose: purpose, targetText: targetText, isOfKeptStart: isKeptHandOver)
        self.form = form
        if let keptGoal = takeKeptGoal(for: form.targetID, isOwn: form.targetID == record.targetID) {
            // Taken into the sheet: from now on the sheet keeps it, and a later save carries it.
            form.restore(keptGoal.text)
            form.handOverSent = keptGoal.handOverSent
        } else if let kept {
            form.refill(from: kept)
            form.handOverSent = sent
        } else if record.goal == nil {
            startDraft(form)
        }
        settle()
    }

    /// Text typed while the session had no target belongs to the one it has got since.
    private func takeKeptGoal(for target: Int64, isOwn: Bool) -> Kept<WatchmanGoalForm.Typed>? {
        let early = isOwn ? keptGoals.removeValue(forKey: 0) : nil
        return keptGoals.removeValue(forKey: target) ?? early
    }

    private func startDraft(_ form: WatchmanGoalForm) {
        let id = UUID().uuidString
        draft = (id, now().addingTimeInterval(Self.draftWait))
        form.startDraft()
        sending = Task { [link, sessionEntity] in
            do {
                try await link.send(id, .watchmanGoalDraft, sessionEntity, [:])
            } catch {
                guard draft?.id == id else { return }
                draft = nil
                form.endDraft(.failed)
                settle()
            }
        }
    }

    private func finishDraft(_ result: [String: JSONValue]?) {
        draft = nil
        guard let form else { return }
        guard case let .integer(target)? = result?["target_id"], target == form.targetID,
              case let .string(goal)? = result?["goal"], case let .array(values)? = result?["criteria"]
        else {
            form.endDraft(.failed)
            return
        }
        form.fill(goal: goal, criteria: values.compactMap { if case let .string(text) = $0 { text } else { nil } }, from: target)
    }

    /// Nobody waits for the draft any more: it goes, and what it answers is not read.
    private func dropDraft() {
        guard let id = draft?.id else { return }
        draft = nil
        form?.endDraft(.none)
        withdrawDraft(id)
    }

    private func withdrawDraft(_ id: String) {
        guard withdrawnDrafts.insert(id).inserted else { return }
        withdrawing = Task { [link] in await link.withdraw(id) }
    }

    /// A draft is never listed as a failure: the sheet says it, or nobody asks any more.
    private func receiveDrafts(_ rows: [PendingAction]) {
        for row in rows {
            if row.state == .failed {
                if row.id == draft?.id {
                    draft = nil
                    form?.endDraft(.failed)
                }
                link.dismiss(row.id)
            } else if row.id != draft?.id {
                withdrawDraft(row.id)
            }
        }
    }

    // MARK: - Time

    /// Settles what the record and the clock decide, then waits for the next limit.
    private func settle() {
        let time = now()
        writes.removeAll { isOver($0, at: time) }
        if let taken = takenBack {
            if let record, !record.hasOwnArming {
                takenBack = nil
                if record.armed {
                    let cover = record.armedSessionID != 0
                        ? WatchmanText.stillHandedOver(session: record.armedSessionID)
                        : WatchmanText.stillHandedOver(target: record.armedTargetID)
                    notice = cover + WatchmanText.releasedLines(of: notice)
                } else {
                    // The toast always shows its 8 s; its Undo only within the undo window.
                    let shown = time.addingTimeInterval(Self.toastTime)
                    toast = time < taken.undoBy
                        ? Toast(takenAt: taken.takenAt, until: shown, undoUntil: taken.undoBy)
                        : Toast(takenAt: nil, until: shown)
                }
            } else if time >= taken.limit {
                takenBack = nil
            }
        }
        if let toast, time >= toast.until {
            self.toast = nil
        } else if let toast, let undoUntil = toast.undoUntil, time >= undoUntil {
            self.toast = Toast(takenAt: nil, until: toast.until)
        }
        if let draft, time >= draft.limit {
            form?.endDraft(.failed)
            dropDraft()
        }
        timer?.cancel()
        timer = nil
        var limits = [toast?.until, toast?.undoUntil, draft?.limit, takenBack?.limit].compactMap { $0 }
        for write in writes {
            if case let .applied(_, limit) = write.step { limits.append(limit) }
        }
        guard let next = limits.min() else { return }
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

    /// An applied change is over once the record shows it, or at its limit.
    private func isOver(_ write: Write, at time: Date) -> Bool {
        guard case let .applied(revision, limit) = write.step else { return false }
        if time >= limit { return true }
        guard let record else { return false }
        let hasGoal = revision.map { Int64(record.goal?.revision ?? 0) >= $0 } ?? true
        return switch write.kind {
        // Its own arming: a parent's, there before, is no answer to it.
        case .watchmanHandOver: record.hasOwnArming && hasGoal
        case .watchmanGoalEdit: record.armed && hasGoal
        case .watchmanTakeBack: !record.hasOwnArming
        case .watchmanUndoTakeBack: record.armed
        case .watchmanInstructionEdit: true
        default: hasGoal
        }
    }
}
