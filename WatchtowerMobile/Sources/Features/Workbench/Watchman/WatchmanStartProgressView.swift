import SwiftUI
import WatchtowerKit
import WatchtowerSync

/// How far a Watchman start from the phone is (#3675, mockup J, K, L, Q, R): its overlay row, the applied answer and
/// the armed record.
struct WatchmanStartProgress: Equatable {
    enum Phase: Equatable {
        /// Queued; no answer yet.
        case sent
        /// The tower has it.
        case received
        /// The session runs and the hand-over is on its way.
        case handing(session: Int64)
        /// Applied; the armed record has not come.
        case handedOver(session: Int64?)
        case working(session: Int64)
        /// Applied, and no armed record within `StartStage.recordWait`: the owner looks on the tower.
        case unconfirmed(session: Int64?)
        /// The session runs without Watchman. `code` as in `WatchmanStartOutcome`.
        case notHanded(session: Int64, reason: String, code: String?, isOver: Bool)
        /// The tower stopped after the launch, before it said how the hand-over ended.
        case notConfirmed(session: Int64)
        /// It stopped before it named a session: one may run.
        case mayHaveStarted
        /// Nothing was started: the form shows why.
        case notStarted
    }

    struct Step: Equatable, Identifiable {
        var id: String { title }
        let title: String
        let state: StepRow.State
    }

    let actionID: String
    let params: WatchmanStartParams
    let phase: Phase
    /// The start's own row; nil once the tower applied it.
    let row: PendingAction?
    /// What the tower added to an applied start.
    var warning: String?
    /// The action on its way waits for the tower.
    var waitsForMac = false
    /// Watchman has the session now, and its goal is not reached.
    var worksNow = false
    /// Names the target or the session Watchman has the session through, while it is so and not with this goal.
    var coveredBy: String?
    /// The phone's own data says the session is over: finished, or no longer among its workbench's.
    var isSessionOver = false

    /// The conflicts a filled hand-over sheet settles, not the same hand-over again.
    private static let sheetCodes: Set<String> = ["stale", "merge_unset", "reviews_unset", "reviews_changed"]

    /// The start `subject` shows: this run's newest, else the newest row. Several kept ones show one by one.
    static func of(
        _ subject: StartSubject, attempt: WatchmanStartAttempt?, snapshot: WorkbenchReplicaSnapshot, now: Date
    ) -> Self? {
        let online = MacStatus(heartbeat: snapshot.heartbeat, now: now).isOnline
        let own = snapshot.pending.filter { subject.matchesWatchman($0.action) }
        if let attempt {
            if let outcome = attempt.outcome {
                return Self(attempt, outcome: outcome, records: snapshot.watchmanSessions, now: now)
            }
            // No row and no answer yet: the replica read has not caught up with the save.
            guard let row = own.first(where: { $0.id == attempt.actionID }) else {
                return Self(actionID: attempt.actionID, params: attempt.params, phase: .sent, row: nil, waitsForMac: !online)
            }
            return Self(row, snapshot: snapshot, online: online)
        }
        if let waiting = own.filter({ $0.state == .pending }).max(by: { $0.createdAt < $1.createdAt }) {
            return Self(waiting, snapshot: snapshot, online: online)
        }
        let kept = WatchmanKept.rows(snapshot.pending, on: subject) { id in
            WatchmanKept.board(id, workbench: snapshot.workbench(id), targets: snapshot.targets)
        }
        let refused = own.filter { $0.state == .failed && !WatchmanKept.isKept($0) }
        return (kept + refused).max { $0.createdAt < $1.createdAt }.flatMap { Self($0, snapshot: snapshot, online: online) }
    }

    private init(actionID: String, params: WatchmanStartParams, phase: Phase, row: PendingAction?, waitsForMac: Bool) {
        (self.actionID, self.params, self.phase, self.row, self.waitsForMac) = (actionID, params, phase, row, waitsForMac)
    }

    /// The tower applied it: Watchman's record says the rest.
    private init(_ attempt: WatchmanStartAttempt, outcome: WatchmanStartOutcome, records: [WatchmanSession], now: Date) {
        let waited = attempt.appliedAt.map { now.timeIntervalSince($0) >= StartStage.recordWait } ?? false
        var session: Int64?
        var warning: String?
        if case let .handedOver(id, _, text) = outcome { (session, warning) = (id, text) }
        let record = records.first { $0.sessionID == session }
        let isShown = attempt.wasSeen || record.map { WatchmanKept.hasWatchman($0, goal: attempt.params.goal) } ?? false
        let phase: Phase = if let session, isShown {
            .working(session: session)
        } else if waited {
            .unconfirmed(session: session)
        } else {
            .handedOver(session: session)
        }
        self.init(actionID: attempt.actionID, params: attempt.params, phase: phase, row: nil, waitsForMac: false)
        self.warning = warning
        worksNow = Self.works(record)
    }

    private static func works(_ record: WatchmanSession?) -> Bool {
        record.map { $0.armed && $0.goal?.reachedAt == nil } ?? false
    }

    private init?(_ row: PendingAction, snapshot: WorkbenchReplicaSnapshot, online: Bool) {
        guard let params = try? WatchmanStartParams(wireParams: row.action.params) else { return nil }
        let outcome = WatchmanStartOutcome(row)
        // The record shows this hand-over, whatever the start's own answer came to.
        let handedOver = Set(snapshot.watchmanSessions.filter { WatchmanKept.isHandedOver($0, goal: params.goal) }.map(\.sessionID))
        var waits = false
        let phase: Phase
        switch outcome {
        case .waiting:
            phase = row.hubAnswered ? .received : .sent
            waits = !row.hubAnswered && !online
        case let .sessionStarted(session):
            phase = handedOver.contains(session) ? .working(session: session) : .handing(session: session)
        case let .handOverRefused(session, reason, code, cause):
            let own = Phase.notHanded(session: session, reason: reason, code: code, isOver: Self.isOver(code, cause))
            (phase, waits) = Self.kept(session, own: own, handedOver: handedOver, since: row, snapshot: snapshot, online: online)
        case let .restarted(session):
            (phase, waits) = Self.kept(
                session, own: .notConfirmed(session: session), handedOver: handedOver, since: row, snapshot: snapshot,
                online: online)
        case .restartedDuringLaunch:
            phase = .mayHaveStarted
        case .handedOver, .notStarted:
            phase = .notStarted
        }
        self.init(actionID: row.id, params: params, phase: phase, row: row, waitsForMac: waits)
        guard let sessionID else { return }
        let record = snapshot.watchmanSessions.first { $0.sessionID == sessionID }
        worksNow = Self.works(record)
        if let record, record.armed, !handedOver.contains(sessionID) {
            coveredBy = record.armedSessionID != 0 ? WatchmanPhoneText.throughSession(record.armedSessionID)
                : WatchmanPhoneText.throughTarget(record.armedTargetID)
        }
        isSessionOver = Self.isOver(session: sessionID, workbench: params.workbenchID, since: row, snapshot: snapshot)
    }

    /// Finished, or gone from the workbench's sessions. Gone is said only when the list is whole (it has every session
    /// the workbench counts) and the tower published it well after it answered: a record that has not come yet is not a
    /// session that is over.
    private static func isOver(
        session: Int64, workbench: Int64, since row: PendingAction, snapshot: WorkbenchReplicaSnapshot
    ) -> Bool {
        if let found = snapshot.session(session) { return found.stateKind == .finished }
        guard let counts = snapshot.workbench(workbench)?.sessionCounts, let published = snapshot.heartbeat?.lastPublishAt
        else { return false }
        let live = counts.working + counts.waiting + counts.needsApproval
        let ended = counts.finished + counts.failed + counts.stopped + counts.notRunning
        let isWhole = snapshot.sessions.filter { $0.workbenchID == workbench }.count >= live + ended
        return isWhole && published.timeIntervalSince(row.answeredAt ?? row.createdAt) >= StartStage.recordWait
    }

    /// A kept start whose session is known: the newest hand-over sent for that session since tells how it is now.
    private static func kept(
        _ session: Int64,
        own: Phase,
        handedOver: Set<Int64>,
        since row: PendingAction,
        snapshot: WorkbenchReplicaSnapshot,
        online: Bool
    ) -> (Phase, Bool) {
        if handedOver.contains(session) { return (.working(session: session), false) }
        let entity = SessionStarter.sessionRecordName(session)
        let sent = snapshot.pending.filter {
            $0.action.kind == .watchmanHandOver && $0.entityRecordName == entity && $0.createdAt >= row.createdAt
        }
        guard let last = sent.max(by: { $0.createdAt < $1.createdAt }) else { return (own, false) }
        if last.state == .pending { return (.handing(session: session), !last.hubAnswered && !online) }
        if last.reason == .outcomeUnknown { return (.notConfirmed(session: session), false) }
        var code: String?
        if case let .string(text)? = last.result?["code"] { code = text }
        let reason = last.failureText(fallback: WatchmanPhoneText.notHanded)
        return (.notHanded(session: session, reason: reason, code: code, isOver: isOver(code, last.reason)), false)
    }

    /// The session is gone or finished: only a new start helps.
    private static func isOver(_ code: String?, _ cause: ActionReason?) -> Bool {
        code == "finished" || code == "not_found" || (code == nil && cause == .notFound)
    }

    // MARK: - What the screen shows

    var steps: [Step] {
        let titles = [
            SessionStartText.sent, WatchmanPhoneText.stepStarted, WatchmanPhoneText.stepHanding, WatchmanPhoneText.stepWorks
        ]
        let reached: Int
        switch phase {
        case .sent:
            if waitsForMac {
                return [Step(title: WatchmanPhoneText.sentWaits, state: .queued)] + titles.dropFirst().map { Step(title: $0, state: .todo) }
            }
            reached = 0
        case .received: reached = 1
        case .handing: reached = 2
        case .handedOver: reached = 3
        case .working: reached = titles.count
        case .unconfirmed:
            return titles.prefix(3).map { Step(title: $0, state: .done) } + [Step(title: titles[3], state: .waiting)]
        case .notHanded: return ended(titles, WatchmanPhoneText.notHanded)
        case .notConfirmed: return ended(titles, WatchmanPhoneText.notConfirmed)
        case .mayHaveStarted:
            return [Step(title: titles[0], state: .done), Step(title: WatchmanPhoneText.mayHaveStarted, state: .unsure)]
        case .notStarted: return []
        }
        return titles.enumerated().map { index, title in
            Step(title: title, state: index < reached ? .done : (index == reached ? .current : .todo))
        }
    }

    private func ended(_ titles: [String], _ last: String) -> [Step] {
        titles.prefix(2).map { Step(title: $0, state: .done) } + [Step(title: last, state: .failed)]
    }

    /// The session the screen can open.
    var sessionID: Int64? {
        switch phase {
        case let .handing(session), let .working(session), let .notHanded(session, _, _, _), let .notConfirmed(session): session
        case let .handedOver(session), let .unconfirmed(session): session
        case .sent, .received, .mayHaveStarted, .notStarted: nil
        }
    }

    /// Nothing shows Watchman in this session: the owner can open it and look.
    var unconfirmedSession: Int64? {
        if case let .unconfirmed(session) = phase { session } else { nil }
    }

    /// Open Watchman is on.
    var isWorking: Bool {
        if case .working = phase { true } else { false }
    }

    /// The start needs the owner: it is kept until Dismiss, a hand-over or the armed record.
    var needsOwner: Bool {
        switch phase {
        case .notHanded, .notConfirmed, .mayHaveStarted: true
        default: false
        }
    }

    /// Try again (or Hand to Watchman) opens the filled hand-over sheet: the tower would refuse the same request again,
    /// or never said how the first one ended.
    var opensSheet: Bool {
        switch phase {
        case let .notHanded(_, _, code, _): code.map(Self.sheetCodes.contains) ?? false
        case .notConfirmed: true
        default: false
        }
    }

    /// The session is over: a new start, filled, takes the place of Try again.
    var offersNewStart: Bool {
        switch phase {
        case let .notHanded(_, _, _, isOver): isOver || isSessionOver
        case .notConfirmed: isSessionOver
        default: false
        }
    }

    /// What the purple button does. Never a second start while the session of the first one may run.
    enum Retry: Equatable {
        /// The same hand-over again, from this row.
        case handOver(PendingAction)
        /// The hand-over sheet of the session, filled.
        case filledSheet(session: Int64)
        /// The session is over: the start form, filled.
        case newStart
    }

    var retry: Retry? {
        if offersNewStart { return .newStart }
        if opensSheet { return sessionID.map { .filledSheet(session: $0) } }
        guard case .notHanded = phase else { return nil }
        return row.map { .handOver($0) }
    }

    /// The tower's reason of a hand-over it refused.
    var reason: String? {
        if case let .notHanded(_, reason, _, _) = phase { reason } else { nil }
    }

    /// Why nothing was started; the form shows it too.
    var refusal: String? {
        guard phase == .notStarted, let row else { return nil }
        return SessionStartText.startFailure(row)
    }

    var isFailed: Bool {
        switch phase {
        case .notStarted, .notHanded, .notConfirmed: true
        default: false
        }
    }

    /// Nothing more comes of it: once the owner saw it, it goes with the sheet.
    var isSeen: Bool {
        if case .unconfirmed = phase { true } else { isWorking }
    }

    /// The action behind it is on its way, or it is done and the owner has not seen it.
    var isRunning: Bool { !needsOwner && phase != .notStarted }

    /// A failed start whose session runs: kept until the owner is done with it.
    var isKept: Bool { row.map(WatchmanKept.isKept) ?? false }

    /// Where the start sheet shows a start.
    enum Place: Equatable {
        /// The whole sheet (J, K, L, Q, R).
        case screen
        /// One panel over the form: the owner opened the sheet for something else.
        case panel
        /// Only the form.
        case form
    }

    /// `followed`: the start sent from this sheet. `forWatchman`: the sheet was opened with a target's Watchman button.
    /// `startsAnew`: the form is being filled for a new start in the kept one's place.
    func place(followed: String?, forWatchman: Bool, startsAnew: Bool) -> Place {
        if phase == .notStarted || startsAnew { return .form }
        if !isKept || followed == actionID || forWatchman { return .screen }
        return .panel
    }

    /// Whether this start, and not the ordinary one on the same subject, is what to show: only one of them can be on
    /// its way.
    func comesBefore(_ ordinary: StartProgressModel?) -> Bool {
        guard let ordinary else { return true }
        return ordinary.failure != nil || ordinary.isEnded || ordinary.openSessionID != nil
    }

    /// The tower restarted before it told how the start ended: the detail is the bad news itself (Q, R).
    var tellsOfARestart: Bool {
        switch phase {
        case .notConfirmed: !offersNewStart
        case .mayHaveStarted: true
        default: false
        }
    }

    /// The line under the steps.
    var detail: String? {
        if offersNewStart { return WatchmanPhoneText.sessionOver }
        return switch phase {
        case .notHanded: coveredBy ?? WatchmanPhoneText.runsWithout
        case .notConfirmed: WatchmanPhoneText.restartedAfter
        case .mayHaveStarted: WatchmanPhoneText.restartedDuring
        case .unconfirmed: SessionStartText.checkOnTower
        case .sent where waitsForMac: SessionStartText.leaveHint
        case .sent, .received, .handing, .handedOver: WatchmanPhoneText.canLeave
        case .working, .notStarted: nil
        }
    }

    /// The line under a target's buttons: the step it is on, or how it ended. None once Watchman no longer works on it.
    var caption: String? {
        if let refusal { return refusal }
        switch phase {
        case .unconfirmed: return SessionStartText.checkOnTower
        case .working where !worksNow: return nil
        default: break
        }
        return steps.last { $0.state != .todo }?.title
    }

    /// The purple button of a start that needs the owner.
    var retryTitle: String? {
        if offersNewStart { return WatchmanPhoneText.startNew }
        return switch phase {
        case .notHanded: WatchmanPhoneText.tryAgain
        case .notConfirmed: WatchmanPhoneText.handToWatchman
        default: nil
        }
    }

    var toneUses: [ToneUse] {
        steps.compactMap { step in
            switch step.state {
            case .done, .current: ToneUse(element: "watchman start step \(step.title)", tone: .green, role: .progress)
            case .failed, .unsure: ToneUse(element: "watchman start failure", tone: .red, role: .status)
            case .queued, .waiting, .todo: nil
            }
        }
    }
}

/// What the progress's buttons do.
struct WatchmanStartActions {
    /// Try again, Hand to Watchman, or a new filled start.
    let retry: () -> Void
    let openSession: (Int64) -> Void
    let showSessions: () -> Void
    let dismiss: () -> Void
}

/// The steps, what went wrong and what is saved here. Alone on the sheet (J, K, L, Q, R), or as a panel over the form.
struct WatchmanStartSteps: View {
    let progress: WatchmanStartProgress

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            VStack(alignment: .leading, spacing: 0) {
                ForEach(progress.steps) { StepRow(state: $0.state, text: $0.title) }
                if let reason = progress.reason {
                    Text(reason)
                        .font(.subheadline)
                        .foregroundStyle(PhoneTone.red.color)
                        .textSelection(.enabled)
                        .padding(.vertical, Spacing.regular)
                }
                if let warning = progress.warning {
                    Text(warning).font(.subheadline).foregroundStyle(.secondary).padding(.vertical, Spacing.regular)
                }
            }
            .card()
            if let detail = progress.detail {
                Text(detail)
                    .font(TypeScale.meta)
                    .foregroundStyle(progress.tellsOfARestart ? PhoneTone.red.color : PhoneTone.secondary.color)
                    .padding(.horizontal, Spacing.small)
            }
            if progress.needsOwner { saved }
        }
    }

    private var saved: some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            SectionHeader(WatchmanPhoneText.savedHere)
            VStack(alignment: .leading, spacing: Spacing.tight) {
                Text(progress.params.goal).font(TypeScale.rowTitle)
                Text(WatchmanPhoneText.criteriaCount(progress.params.criteria.count))
                    .font(TypeScale.meta)
                    .foregroundStyle(.secondary)
            }
            .accessibilityElement(children: .combine)
            .card()
            if progress.phase == .mayHaveStarted {
                Text(WatchmanPhoneText.tapTheShield)
                    .font(TypeScale.meta)
                    .foregroundStyle(.secondary)
                    .padding(.horizontal, Spacing.small)
            }
        }
    }
}

/// The buttons of a Watchman start: Open Watchman while it goes well, else what the owner can do.
struct WatchmanStartButtons: View {
    let progress: WatchmanStartProgress
    let actions: WatchmanStartActions
    /// The tower would take what Try again sends.
    let canRetry: Bool

    var body: some View {
        VStack(spacing: Spacing.regular) {
            if progress.needsOwner {
                if let title = progress.retryTitle {
                    WatchmanActionButton(title: title, action: actions.retry).disabled(!canRetry)
                }
                if progress.phase == .mayHaveStarted {
                    Button(WatchmanPhoneText.showSessions, action: actions.showSessions).buttonStyle(ProminentActionStyle())
                } else if let session = progress.sessionID, !progress.offersNewStart {
                    secondary(WatchmanPhoneText.openTheSession) { actions.openSession(session) }
                }
                secondary(WatchmanPhoneText.dismiss, action: actions.dismiss)
            } else if let session = progress.unconfirmedSession {
                Button(WatchmanPhoneText.openTheSession) { actions.openSession(session) }.buttonStyle(ProminentActionStyle())
            } else {
                WatchmanActionButton(title: WatchmanPhoneText.openWatchman) {
                    if let session = progress.sessionID { actions.openSession(session) }
                }
                .disabled(!progress.isWorking)
            }
        }
    }

    private func secondary(_ title: String, action: @escaping () -> Void) -> some View {
        Button(action: action) { Text(title).frame(maxWidth: .infinity) }.buttonStyle(SecondaryActionStyle())
    }
}

/// A purple button with Watchman's shield.
struct WatchmanActionButton: View {
    let title: String
    let action: () -> Void

    var body: some View {
        Button(action: action) {
            Label(title, systemImage: WatchmanShield.symbol)
        }
        .buttonStyle(ProminentActionStyle())
        .tint(PhoneTone.purple.color)
    }
}
