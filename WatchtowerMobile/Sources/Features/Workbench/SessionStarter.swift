import Foundation
import Observation
import os
import WatchtowerKit
import WatchtowerSync

/// What a phone start is on: a board target, or no target (#1189) — a new
/// session of the workbench, as New Session on the Mac, with the phone's
/// task description as its first message.
enum StartSubject: Hashable {
    case target(Int64)
    case untargeted(workbenchID: Int64)

    /// The action's entity: the target's record; none without a target.
    var entityRecordName: String? {
        switch self {
        case let .target(id): SessionStarter.targetRecordName(id)
        case .untargeted: nil
        }
    }

    /// Whether `action` is a start on this subject.
    func matches(_ action: ActionRequestPayload, entityRecordName entity: String?) -> Bool {
        guard action.kind == .sessionStart else { return false }
        switch self {
        case .target:
            return entity == entityRecordName
        case let .untargeted(workbenchID):
            return entity == nil && (try? SessionStartParams(wireParams: action.params).workbenchID) == workbenchID
        }
    }

    /// Whether `action` is a Watchman start on this subject. Apart from `matches`: the two kinds' rows read differently
    /// (a failed ordinary start ran nothing, a failed Watchman start may have).
    func matchesWatchman(_ action: ActionRequestPayload) -> Bool {
        Self(watchman: action) == self
    }

    /// What a start of either kind was sent on; nil for another kind or unreadable params.
    init?(start action: ActionRequestPayload) {
        guard action.kind == .sessionStart else {
            self.init(watchman: action)
            return
        }
        if let entity = action.entityID {
            guard let id = Int64(entity) else { return nil }
            self = .target(id)
        } else {
            guard let params = try? SessionStartParams(wireParams: action.params) else { return nil }
            self = .untargeted(workbenchID: params.workbenchID)
        }
    }

    /// What a `watchman_start` was sent on; nil for another kind or unreadable params.
    init?(watchman action: ActionRequestPayload) {
        guard action.kind == .watchmanStart else { return nil }
        if let entity = action.entityID {
            guard let id = Int64(entity) else { return nil }
            self = .target(id)
        } else {
            guard let params = try? WatchmanStartParams(wireParams: action.params) else { return nil }
            self = .untargeted(workbenchID: params.workbenchID)
        }
    }
}

/// One Watchman start this run follows (`watchman_start`): sent now, or applied now and sent before a relaunch. While
/// the tower has not applied it, its overlay row says how far it is.
struct WatchmanStartAttempt: Equatable {
    let actionID: String
    let params: WatchmanStartParams
    /// The applied answer; nil until it comes.
    var outcome: WatchmanStartOutcome?
    /// When that came (the phone's clock): the wait for the armed record counts from it.
    var appliedAt: Date?
    /// The session was seen with Watchman since: the start has done its job, and stays only for the sheet that follows it.
    var wasSeen = false
}

/// Which failed Watchman starts the phone keeps, and where each one shows (spec §7).
enum WatchmanKept {
    /// The session of a kept start, where the tower named it.
    static func session(_ row: PendingAction) -> Int64? {
        switch WatchmanStartOutcome(row) {
        case let .handOverRefused(session, _, _, _), let .restarted(session): session
        default: nil
        }
    }

    /// A session was started, or may have been: only the owner, a hand-over or the armed record removes the row.
    static func isKept(_ row: PendingAction) -> Bool {
        guard row.action.kind == .watchmanStart, row.state == .failed else { return false }
        return switch WatchmanStartOutcome(row) {
        case .handOverRefused, .restarted, .restartedDuringLaunch: true
        case .waiting, .sessionStarted, .handedOver, .notStarted: false
        }
    }

    /// The record shows the hand-over with `goal`: the session has an arming of its own, or Watchman works to that very
    /// goal. An arming through a target above it, with another goal, is not it (`HandOver` always writes the session's own).
    static func isHandedOver(_ record: WatchmanSession, goal: String) -> Bool {
        record.hasOwnArming || (record.armed && record.goal?.text == goal)
    }

    /// Watchman has the session, or reached `goal` so fast that the armed record was never seen. For a start the tower
    /// said it handed over; the goal alone is no hand-over.
    static func hasWatchman(_ record: WatchmanSession, goal: String) -> Bool {
        record.armed || (record.goal?.reachedAt != nil && record.goal?.text == goal)
    }

    /// The kept starts `subject` shows, newest first. A workbench's New session also shows those whose target left the
    /// board. `board`: the workbench's targets on the phone, nil while they are not loaded.
    static func rows(_ rows: [PendingAction], on subject: StartSubject, board: (Int64) -> Set<Int64>?) -> [PendingAction] {
        rows.filter { row in
            guard isKept(row), let own = StartSubject(watchman: row.action) else { return false }
            if own == subject { return true }
            guard case let .untargeted(workbenchID) = subject, case let .target(id) = own,
                  let params = try? WatchmanStartParams(wireParams: row.action.params), params.workbenchID == workbenchID,
                  let targets = board(workbenchID)
            else { return false }
            return !targets.contains(id)
        }
        .sorted { $0.createdAt > $1.createdAt }
    }

    /// The kept start whose goal fills session `id`'s hand-over sheet: its own, else (`orUnnamed`) one that may have
    /// started a session nobody named, on the same target (or in the same workbench without a target).
    static func row(
        _ rows: [PendingAction], session id: Int64, target: Int64?, workbench: Int64, orUnnamed: Bool
    ) -> PendingAction? {
        let kept = rows.filter(isKept).sorted { $0.createdAt > $1.createdAt }
        if let own = kept.first(where: { session($0) == id }) { return own }
        guard orUnnamed else { return nil }
        let subject = target.map(StartSubject.target) ?? .untargeted(workbenchID: workbench)
        return kept.first { session($0) == nil && subject.matchesWatchman($0.action) }
    }

    /// The workbench's targets, or nil while its board has not reached the phone: a workbench that counts open targets
    /// and shows none is still loading, and no kept start moves off a target for that.
    static func board(_ workbenchID: Int64, workbench: Workbench?, targets: [WorkbenchTarget]) -> Set<Int64>? {
        guard let workbench else { return nil }
        let own = targets.filter { $0.workbenchID == workbenchID }
        if own.isEmpty, workbench.openTargets + workbench.doneTargets > 0 { return nil }
        return Set(own.filter { !$0.archived }.map(\.id))
    }
}

/// Why Retry on a Not delivered start sent nothing.
enum StartRetryError: Error, Equatable {
    /// A start of either kind on the same subject is on its way: a second one would run a second session.
    case onItsWay
}

/// One start the phone sent this run (`session_start`), as far as the Mac
/// got with it.
struct StartAttempt: Equatable {
    let actionID: String
    /// nil: a start with no target.
    let targetID: Int64?
    let params: SessionStartParams
    /// The owner's tap (the phone's clock). A resend of the same start keeps it; one rebuilt from its row or echo reads
    /// when that action was made.
    let tappedAt: Date
    /// The Mac's `applied` echo arrived.
    var applied = false
    /// `result.session_id` of the applied echo.
    var sessionID: Int64?
    /// When the applied echo arrived (the phone's clock): the session record's wait counts from it.
    var appliedAt: Date?
    /// The target's session records as the phone held them when the start
    /// was sent (for an attempt rebuilt after a relaunch: when its applied
    /// echo came), by session id. A resume's record from before the start
    /// reads not live; only a newer Mac state than this ends the start.
    var baseline: [Int64: TerminalSessionState] = [:]
    /// The sheet that sent the start opened its session by itself, maybe before the launch was over (#4097). The attempt
    /// stays only to show a launch that fails, and never opens the session again.
    var openedEarly = false
    /// When this phone first saw the session of an `openedEarly` start running (the starter's clock). The open itself is
    /// no measure: it comes before the tower places the session, which may take a minute.
    var firstRunningAt: Date?

    /// How long after `firstRunningAt` a session that has reported no state may still turn out a failed launch: the
    /// tower watches a launch for 3 s, the rest is for the record to reach the phone.
    static let launchWatch: TimeInterval = 30
}

/// One close the phone sent this run, until its echo.
struct CloseAttempt: Equatable {
    /// nil until the enqueue returns.
    var actionID: String?
    /// The workbench whose list sent it (long press); nil from the session's own screen. Kept with the attempt, not
    /// read off the session record, which `outcome_unknown` removes.
    let listWorkbenchID: Int64?
}

/// "Session closed" over the app after the tower closed a session, with the cleanup's summary; shown until
/// `until` (no timer: the screen's clock reads it).
struct CloseToast: Equatable {
    let sessionID: Int64
    let summary: String
    let until: Date

    var title: String { SessionStartText.closedToast }

    func isShown(at date: Date) -> Bool { date < until }
}

/// Starts, stops and closes sessions from the phone (spec §5.2, §6.5; phone session close §3) through the
/// outbox, and keeps each start's progress. Owned by `AppEnvironment`, so
/// leaving the start sheet, or reopening the target, shows the current
/// stage.
///
/// One start per target (and one start without a target per workbench)
/// and one stop per session are in flight at a time
/// (`SendGuard`). Nothing retries on its own: after a refusal only the
/// owner's Try again sends a new action.
@MainActor
@Observable
final class SessionStarter {
    typealias Enqueue = (ActionKind, String?, [String: JSONValue]) async throws -> String

    /// Target id → its start sent this run.
    private(set) var attempts: [Int64: StartAttempt] = [:]
    /// Workbench id → its start without a target sent this run.
    private(set) var untargetedAttempts: [Int64: StartAttempt] = [:]
    /// What each Watchman start of this run is on → that start.
    private(set) var watchmanAttempts: [StartSubject: WatchmanStartAttempt] = [:]
    /// Why the last Watchman start or its hand-over was not queued; the sheet's alert, until `watchmanSendError = nil`.
    var watchmanSendError: String?
    /// The session whose hand-over each tab's host start sheet has open over itself (`HandOverKeptSheet`), by tab.
    /// Written by that start sheet (its Try again opens it, the nested sheet's close clears it); read by the sheet
    /// and by the `SessionScreen` of that session beside it, which then leaves the goal over the start sheet and does
    /// not put it in the start sheet's place (final review F2). All on the main actor, the last write wins.
    var startSheetHandOvers: [AppTab: Int64] = [:]
    /// Session id → the tower's answer to its close (`applied` result); a kept one until Dismiss.
    private(set) var closeResults: [Int64: SessionCloseResult] = [:]
    /// The last close the tower applied as `closed`.
    private(set) var closedToast: CloseToast?
    /// Session id → the workbench whose list sent its close, which came back kept: that list opens the session to
    /// show the card. One entry per session, so another workbench's result never overwrites it.
    private(set) var keptToOpen: [Int64: Int64] = [:]
    /// Session id → this run's latest close, until its echo: the list opens the session of a refused one.
    private(set) var closeAttempts: [Int64: CloseAttempt] = [:]
    /// Keys (`BoardWriter.key`) of the sends still waiting for the outbox.
    var inFlight: Set<String> { sendGuard.inFlight }

    /// Hand-over (action id) → the kept start (action id) that filled the sheet it was sent from: it settles that one,
    /// whatever goal the owner sent. Not kept over a relaunch: then only the same goal settles a start nobody named.
    @ObservationIgnored private var filledHandOvers: [String: String] = [:]
    /// The start sheets on the screen, and what each one follows: a start on its subject, or this action.
    @ObservationIgnored private var sheets: [UUID: (subject: StartSubject?, actionID: String?)] = [:]
    /// Watchman's records as last received.
    @ObservationIgnored private var watchmanRecords: [Int64: WatchmanSession] = [:]
    @ObservationIgnored private let sendGuard = SendGuard()
    @ObservationIgnored private let enqueue: Enqueue
    @ObservationIgnored private let remove: (String) throws -> Void
    /// The failed overlay rows of one kind on one entity (ids).
    @ObservationIgnored private let failedRows: (ActionKind, String) throws -> [String]
    /// The failed overlay rows of a workbench's starts without a target.
    @ObservationIgnored private let failedUntargeted: (Int64) throws -> [String]
    /// The replica's session records of a target: a start's baseline.
    @ObservationIgnored private let targetSessions: (Int64) -> [TerminalSessionState]
    /// Every overlay row, of any kind.
    @ObservationIgnored private let allRows: () throws -> [PendingAction]
    /// `WatchmanKept.board` as the replica holds it.
    @ObservationIgnored private let board: (Int64) -> Set<Int64>?
    /// The workbench of a session the replica holds.
    @ObservationIgnored private let sessionWorkbench: (Int64) -> Int64?
    /// Stamps an applied echo (`StartAttempt.appliedAt`).
    @ObservationIgnored private let now: () -> Date
    /// Writes one tap → shown timing (session speed metrics, #4099).
    @ObservationIgnored private let recordConfirm: (ActionKind, Int) -> Void
    nonisolated private static let logger = Logger(subsystem: "WatchtowerMobile", category: "SessionStarter")

    init(
        enqueue: @escaping Enqueue,
        remove: @escaping (String) throws -> Void,
        failedRows: @escaping (ActionKind, String) throws -> [String] = { _, _ in [] },
        failedUntargeted: @escaping (Int64) throws -> [String] = { _ in [] },
        targetSessions: @escaping (Int64) -> [TerminalSessionState] = { _ in [] },
        allRows: @escaping () throws -> [PendingAction] = { [] },
        board: @escaping (Int64) -> Set<Int64>? = { _ in nil },
        sessionWorkbench: @escaping (Int64) -> Int64? = { _ in nil },
        now: @escaping () -> Date = { Date() },
        recordConfirm: @escaping (ActionKind, Int) -> Void
    ) {
        self.enqueue = enqueue
        self.remove = remove
        self.failedRows = failedRows
        self.failedUntargeted = failedUntargeted
        self.targetSessions = targetSessions
        self.allRows = allRows
        self.board = board
        self.sessionWorkbench = sessionWorkbench
        self.now = now
        self.recordConfirm = recordConfirm
    }

    /// The app's starter: actions through the outbox, Dismiss on the overlay.
    static func sending(
        through outbox: ActionOutbox,
        store: ReplicaStore,
        now: @escaping () -> Date = { Date() },
        recordConfirm: @escaping (ActionKind, Int) -> Void
    ) -> SessionStarter {
        SessionStarter(
            enqueue: { kind, entity, params in
                try await outbox.enqueue(kind: kind, entityRecordName: entity, params: params)
            },
            remove: { try store.dismissAction(id: $0) },
            failedRows: { kind, entity in
                try store.pendingActions(forEntity: entity)
                    .filter { $0.state == .failed && $0.action.kind == kind }
                    .map(\.id)
            },
            failedUntargeted: { workbenchID in
                let subject = StartSubject.untargeted(workbenchID: workbenchID)
                return try store.pendingActions()
                    .filter { $0.state == .failed && subject.matches($0.action, entityRecordName: $0.entityRecordName) }
                    .map(\.id)
            },
            targetSessions: { targetID in
                do {
                    let payloads = try store.reader.read { db in try store.payloads(of: .terminalSession, from: db) }
                    // An undecodable record is skipped, as the Workbench
                    // snapshot skips (and counts) it.
                    return payloads
                        .compactMap { try? TerminalSessionState.decode(payload: $0) }
                        .filter { $0.targetID == targetID }
                } catch {
                    // Read as no records: the next not-live record ends the start.
                    logger.warning("session records not read: \(error.localizedDescription, privacy: .public)")
                    return []
                }
            },
            allRows: { try store.pendingActions() },
            board: { workbenchID in
                do {
                    return try store.reader.read { db in
                        let workbench = try store.payloads(of: .workbench, from: db)
                            .compactMap { try? Workbench.decode(payload: $0) }
                            .first { $0.id == workbenchID }
                        let targets = try store.payloads(of: .workbenchTarget, from: db)
                            .compactMap { try? WorkbenchTarget.decode(payload: $0) }
                        return WatchmanKept.board(workbenchID, workbench: workbench, targets: targets)
                    }
                } catch {
                    // Read as not loaded: a kept start stays on its target.
                    logger.warning("board not read: \(error.localizedDescription, privacy: .public)")
                    return nil
                }
            },
            sessionWorkbench: { sessionID in
                do {
                    let payloads = try store.reader.read { db in try store.payloads(of: .terminalSession, from: db) }
                    return payloads
                        .compactMap { try? TerminalSessionState.decode(payload: $0) }
                        .first { $0.id == sessionID }?.workbenchID
                } catch {
                    // Read as not known: `settleKept` says what that means.
                    logger.warning("session record not read: \(error.localizedDescription, privacy: .public)")
                    return nil
                }
            },
            now: now,
            recordConfirm: recordConfirm
        )
    }

    private static func byID(_ sessions: [TerminalSessionState]) -> [Int64: TerminalSessionState] {
        Dictionary(sessions.map { ($0.id, $0) }) { first, _ in first }
    }

    nonisolated static func targetRecordName(_ targetID: Int64) -> String {
        SliceKind.workbenchTarget.recordName(id: String(targetID))
    }

    nonisolated static func sessionRecordName(_ sessionID: Int64) -> String {
        SliceKind.terminalSession.recordName(id: String(sessionID))
    }

    nonisolated static func startKey(_ targetID: Int64) -> String {
        BoardWriter.key(.sessionStart, targetRecordName(targetID))
    }

    nonisolated static func startKey(_ subject: StartSubject) -> String {
        switch subject {
        case let .target(id): startKey(id)
        case let .untargeted(workbenchID): BoardWriter.key(.sessionStart, "untargeted:\(workbenchID)")
        }
    }

    /// This run's start on `subject`.
    func attempt(_ subject: StartSubject) -> StartAttempt? {
        switch subject {
        case let .target(id): attempts[id]
        case let .untargeted(workbenchID): untargetedAttempts[workbenchID]
        }
    }

    nonisolated static func stopKey(_ sessionID: Int64) -> String {
        BoardWriter.key(.sessionStop, sessionRecordName(sessionID))
    }

    /// Asks the Mac to start (or, with `open_existing`, resume) a session
    /// on the target; nothing (false) while a start of either kind for it is
    /// on its way. Once it is queued, the target's older refused starts go,
    /// so the sheet follows the new one, and so do its Watchman starts the
    /// tower never answered: their Retry would run a second session.
    @discardableResult
    func start(targetID: Int64, params: SessionStartParams) async throws -> Bool {
        let tappedAt = now()
        guard try !hasUnansweredStart(on: .target(targetID)) else { return false }
        let entity = Self.targetRecordName(targetID)
        let wire = try params.wireParams()
        let refused = try failedRows(.sessionStart, entity)
        let stale = try neverAnswered(on: .target(targetID))
        // Read before the send: whatever lands after it may already be the
        // Mac's work on this start.
        let baseline = Self.byID(targetSessions(targetID))
        var actionID: String?
        let sent = try await sendGuard.run(Self.startKey(targetID)) {
            actionID = try await enqueue(.sessionStart, entity, wire)
        }
        guard sent, let actionID else { return false }
        attempts[targetID] = StartAttempt(
            actionID: actionID, targetID: targetID, params: params, tappedAt: tappedAt, baseline: baseline)
        removeReplaced(stale, refused: refused)
        return true
    }

    /// Asks the Mac for a new session of the workbench with no target
    /// (#1189); `params.brief` is the task. Nothing (false) while one is on
    /// its way. As `start(targetID:)`, older refused ones then go.
    @discardableResult
    func startUntargeted(params: SessionStartParams) async throws -> Bool {
        let tappedAt = now()
        let workbenchID = params.workbenchID
        let subject = StartSubject.untargeted(workbenchID: workbenchID)
        guard try !hasUnansweredStart(on: subject) else { return false }
        let wire = try params.wireParams()
        let refused = try failedUntargeted(workbenchID)
        let stale = try neverAnswered(on: subject)
        var actionID: String?
        let sent = try await sendGuard.run(Self.startKey(subject)) {
            actionID = try await enqueue(.sessionStart, nil, wire)
        }
        guard sent, let actionID else { return false }
        untargetedAttempts[workbenchID] = StartAttempt(
            actionID: actionID, targetID: nil, params: params, tappedAt: tappedAt)
        removeReplaced(stale, refused: refused)
        return true
    }

    /// Try again after a refusal: a new action with the refused one's
    /// params. A row from a build before `early` asks for it too (#4097).
    @discardableResult
    func retry(_ row: PendingAction) async throws -> Bool {
        guard row.action.kind == .sessionStart else { return false }
        var params = try SessionStartParams(wireParams: row.action.params)
        params.early = true
        guard let entity = row.action.entityID else { return try await startUntargeted(params: params) }
        guard let targetID = Int64(entity) else { return false }
        return try await start(targetID: targetID, params: params)
    }

    /// Retry on a Not delivered row: `resend` queues it again under a new id (nil: that one is already on its way). A
    /// start of either kind goes under the same rule as a new start: one per subject, and the older failed ones it replaces go. Two
    /// quick taps, on one row or on two of the same subject, send one.
    func retryUndelivered(_ rowID: String, resend: () async throws -> String?) async throws {
        guard let row = try allRows().first(where: { $0.id == rowID }), let subject = StartSubject(start: row.action) else {
            _ = try await resend()
            return
        }
        guard try !hasUnansweredStart(on: subject) else { throw StartRetryError.onItsWay }
        let stale = try neverAnswered(on: subject)
        var actionID: String?
        guard try await sendGuard.run(Self.startKey(subject), { actionID = try await resend() }) else {
            throw StartRetryError.onItsWay
        }
        guard let actionID else { return }
        let resent = attempt(subject).flatMap { $0.actionID == row.id ? $0 : nil }
        follow(actionID, as: row.action, on: subject, tappedAt: resent?.tappedAt ?? row.action.createdAt)
        removeReplaced(stale.filter { $0.id != row.id })
    }

    /// The sheet of `subject` follows `actionID`, a start with the params of `action`, tapped at `tappedAt`.
    private func follow(_ actionID: String, as action: ActionRequestPayload, on subject: StartSubject, tappedAt: Date) {
        if action.kind == .watchmanStart {
            guard let params = try? WatchmanStartParams(wireParams: action.params) else { return }
            watchmanAttempts[subject] = WatchmanStartAttempt(actionID: actionID, params: params)
            return
        }
        guard let params = try? SessionStartParams(wireParams: action.params) else { return }
        switch subject {
        case let .target(id):
            attempts[id] = StartAttempt(
                actionID: actionID, targetID: id, params: params, tappedAt: tappedAt, baseline: Self.byID(targetSessions(id)))
        case let .untargeted(workbenchID):
            untargetedAttempts[workbenchID] = StartAttempt(
                actionID: actionID, targetID: nil, params: params, tappedAt: tappedAt)
        }
    }

    /// Dismiss in Not delivered: a sheet that follows a row `body` removed goes back to its form.
    func dismissing<T>(_ body: () throws -> T) rethrows -> T {
        let failed = Set(readRows().filter { $0.state == .failed }.map(\.id))
        let result = try body()
        // Not read: the sheet waits for its row as before.
        if let left = try? allRows() { forget(failed.subtracting(left.map(\.id))) }
        return result
    }

    /// No sheet waits for these removed rows. One the tower applied keeps its outcome.
    private func forget(_ ids: Set<String>) {
        attempts = attempts.filter { $0.value.applied || !ids.contains($0.value.actionID) }
        untargetedAttempts = untargetedAttempts.filter { $0.value.applied || !ids.contains($0.value.actionID) }
        watchmanAttempts = watchmanAttempts.filter { $0.value.outcome != nil || !ids.contains($0.value.actionID) }
    }

    /// The failed starts of either kind on `subject` the tower never answered. A kept one (screens L, Q, R) is not of
    /// them.
    private func neverAnswered(on subject: StartSubject) throws -> [PendingAction] {
        try allRows().filter { Self.isNeverAnswered($0) && StartSubject(start: $0.action) == subject }
    }

    private static func isNeverAnswered(_ row: PendingAction) -> Bool {
        row.state == .failed && !row.hubAnswered && !WatchmanKept.isKept(row)
    }

    /// The new start is queued: the rows it replaces go, `chosen` as they were read before it was, and the `refused`
    /// ordinary ones. The tower can answer one meanwhile, so each is read again, and one that may not go now stays, with
    /// its sheet (`isStillReplaced`). If they cannot be read, only what needs no second look goes: every one the
    /// tower had answered at the tap. A row left behind is no failure of the start: `receiveApplied` tries again for one
    /// the tower never answered, the next start or Dismiss removes any other.
    private func removeReplaced(_ chosen: [PendingAction], refused: [String] = []) {
        var rows: [String: PendingAction]?
        do {
            rows = Dictionary(try allRows().map { ($0.id, $0) }) { first, _ in first }
        } catch {
            Self.logger.warning("replaced starts not read: \(error.localizedDescription, privacy: .public)")
        }
        let stayed = chosen.filter { was in
            guard let rows else { return Self.isNeverAnswered(was) }
            return rows[was.id].map { !Self.isStillReplaced(was, now: $0) } ?? false
        }
        var gone: Set<String> = []
        for id in Set(chosen.map(\.id) + refused).subtracting(stayed.map(\.id)) {
            do {
                try remove(id)
                gone.insert(id)
            } catch {
                Self.logger.warning("replaced start not removed: \(error.localizedDescription, privacy: .public)")
            }
        }
        forget(gone)
    }

    /// Whether a row chosen as `was` may still go. An ordinary start goes while it is failed: refused or unconfirmed,
    /// its Retry could run a second session. A Watchman start kept at the tap was the owner's to replace.
    private static func isStillReplaced(_ was: PendingAction, now row: PendingAction) -> Bool {
        if row.action.kind == .sessionStart { return row.state == .failed }
        if isNeverAnswered(was) { return isNeverAnswered(row) }
        return WatchmanKept.isKept(was) || !WatchmanKept.isKept(row)
    }

    /// The tower ran `action`: starts from before it that never reached the tower go. `start` removes them when it
    /// queues the new one; this is for an app killed between the two.
    private func removeOvertaken(by action: ActionRequestPayload) {
        guard let subject = StartSubject(start: action) else { return }
        let overtaken = readRows().filter { row in
            Self.isNeverAnswered(row) && row.id != action.id && row.action.createdAt < action.createdAt
                && StartSubject(start: row.action) == subject
        }
        removeReplaced(overtaken)
    }

    /// An `applied` echo of a start: keeps its session id. One this run did
    /// not send (sent before a relaunch) is followed too. A close's goes to
    /// `receiveClose`. Other kinds are not ours.
    func receiveApplied(_ action: ActionRequestPayload) {
        removeOvertaken(by: action)
        if action.kind == .sessionClose { return receiveClose(action) }
        if action.kind == .watchmanStart { return receiveWatchmanApplied(action) }
        if action.kind == .watchmanHandOver { return receiveHandOverApplied(action) }
        guard action.kind == .sessionStart else { return }
        guard let entity = action.entityID else { return receiveUntargetedApplied(action) }
        guard let targetID = Int64(entity) else { return }
        var attempt = attempts[targetID]
        if attempt?.actionID != action.id {
            guard let params = try? SessionStartParams(wireParams: action.params) else { return }
            attempt = StartAttempt(
                actionID: action.id, targetID: targetID, params: params, tappedAt: action.createdAt,
                baseline: Self.byID(targetSessions(targetID))
            )
        }
        guard var attempt else { return }
        if !attempt.applied { attempt.appliedAt = now() }
        attempt.applied = true
        if case let .integer(sessionID)? = action.result?["session_id"] {
            attempt.sessionID = sessionID
        }
        attempts[targetID] = attempt
    }

    private func receiveUntargetedApplied(_ action: ActionRequestPayload) {
        guard let params = try? SessionStartParams(wireParams: action.params) else { return }
        var attempt = untargetedAttempts[params.workbenchID]
        if attempt?.actionID != action.id {
            attempt = StartAttempt(actionID: action.id, targetID: nil, params: params, tappedAt: action.createdAt)
        }
        guard var attempt else { return }
        if !attempt.applied { attempt.appliedAt = now() }
        attempt.applied = true
        if case let .integer(sessionID)? = action.result?["session_id"] {
            attempt.sessionID = sessionID
        }
        untargetedAttempts[params.workbenchID] = attempt
    }

    /// The owner is done with a start (opened its session, tapped Done, or
    /// dismissed a refusal or an ended session): its failed rows go and the
    /// target's sheet starts fresh.
    func clear(targetID: Int64) throws {
        try clear(.target(targetID))
    }

    /// The sheet opened the session of its start by itself: as `clear`, but the attempt stays until the launch is over,
    /// so a launch that fails still shows on the target and in a reopened sheet.
    /// The caller gates this on a start this run sent (`SheetStarts.sessionToOpen`): the first such open of an attempt
    /// records its `session_start` timing, tap → now. None when `timed` is false (`SheetStarts.timesOpen(on:)`: the app was
    /// in the background since) or `snapshot` already shows the session failed; a failure after the open still counts.
    func openedEarly(_ subject: StartSubject, snapshot: WorkbenchReplicaSnapshot, timed: Bool) throws {
        let opened = attempt(subject)
        if timed, let opened, !opened.openedEarly, opened.sessionID.flatMap(snapshot.session)?.stateKind != .failed,
           let ms = Self.startConfirmMs(tappedAt: opened.tappedAt, openedAt: now()) {
            recordConfirm(.sessionStart, ms)
        }
        defer {
            if var opened {
                opened.openedEarly = true
                setAttempt(opened, on: subject)
                receive(snapshot: snapshot)
            }
        }
        try clear(subject)
    }

    /// The `session_start` timing; nil when there is nothing true to record.
    static func startConfirmMs(tappedAt: Date?, openedAt: Date) -> Int? {
        ConfirmInterval.ms(from: tappedAt, to: openedAt)
    }

    /// The replica changed: a start whose session was opened by itself is over once its agent reported a state other
    /// than a failure, once `StartAttempt.launchWatch` passed since it was first seen running, or once the session's
    /// record, there when it was opened, is gone.
    func receive(snapshot: WorkbenchReplicaSnapshot) {
        let opened = attempts.map { (StartSubject.target($0.key), $0.value) }
            + untargetedAttempts.map { (StartSubject.untargeted(workbenchID: $0.key), $0.value) }
        for (subject, attempt) in opened where attempt.openedEarly {
            guard let session = attempt.sessionID.flatMap(snapshot.session) else {
                setAttempt(nil, on: subject)
                continue
            }
            let isOver: Bool = switch StartStage.of(subject, attempt: attempt, snapshot: snapshot, now: now()) {
            // `running`: the process runs and its agent has said nothing yet, so the launch may still fail.
            // A live `failed` may be the launch's: the tower lists its runs less often than it reads the row.
            case .open where session.stateKind == .failed: false
            case .open: session.stateKind != .running || isPastLaunchWatch(attempt, on: subject)
            // It ran and stopped while the phone was not looking. A failed launch stays, and so does a session that
            // never ran.
            case .ended: session.stateKind != .failed && session.stateKind != .notStarted
            default: false
            }
            if isOver { setAttempt(nil, on: subject) }
        }
    }

    /// The session of an opened start runs: its watch starts with the first such record.
    private func isPastLaunchWatch(_ attempt: StartAttempt, on subject: StartSubject) -> Bool {
        if let since = attempt.firstRunningAt { return now().timeIntervalSince(since) >= StartAttempt.launchWatch }
        var attempt = attempt
        attempt.firstRunningAt = now()
        setAttempt(attempt, on: subject)
        return false
    }

    /// The tower closed the session: a start that was kept after opening it is over.
    private func dropOpened(sessionID: Int64) {
        attempts = attempts.filter { !$0.value.openedEarly || $0.value.sessionID != sessionID }
        untargetedAttempts = untargetedAttempts.filter { !$0.value.openedEarly || $0.value.sessionID != sessionID }
    }

    private func setAttempt(_ attempt: StartAttempt?, on subject: StartSubject) {
        switch subject {
        case let .target(id): attempts[id] = attempt
        case let .untargeted(workbenchID): untargetedAttempts[workbenchID] = attempt
        }
    }

    /// A Watchman start that ran a session, or may have, keeps its row: only `dismissWatchmanStart` drops that one.
    func clear(_ subject: StartSubject) throws {
        watchmanAttempts[subject] = nil
        for row in try watchmanRows(on: subject) where row.state == .failed && !WatchmanKept.isKept(row) {
            try remove(row.id)
        }
        let failed: [String]
        switch subject {
        case let .target(id):
            attempts[id] = nil
            failed = try failedRows(.sessionStart, Self.targetRecordName(id))
        case let .untargeted(workbenchID):
            untargetedAttempts[workbenchID] = nil
            failed = try failedUntargeted(workbenchID)
        }
        for id in failed {
            try remove(id)
        }
    }

    // MARK: - Watchman (#3675)

    private func watchmanRows(on subject: StartSubject) throws -> [PendingAction] {
        try allRows().filter { subject.matchesWatchman($0.action) }
    }

    /// A start of either kind on `subject` the tower has not finished answering.
    private func hasUnansweredStart(on subject: StartSubject) throws -> Bool {
        try allRows().contains { $0.state == .pending && StartSubject(start: $0.action) == subject }
    }

    /// Asks the tower to start a session and hand it to Watchman; nothing while a start of either kind on `subject` is
    /// on its way. Once it is queued, `subject`'s own older failed Watchman starts go, kept ones too: this one replaces
    /// them, but not one that is kept only since the owner's tap. Ordinary starts the tower never answered go too. A
    /// failure to queue it is `watchmanSendError`.
    func startWatchman(_ subject: StartSubject, params: WatchmanStartParams) async {
        do {
            guard try !hasUnansweredStart(on: subject) else { return }
            let wire = try params.wireParams()
            let stale = try watchmanRows(on: subject).filter { $0.state == .failed } + neverAnswered(on: subject)
            var actionID: String?
            let sent = try await sendGuard.run(Self.startKey(subject)) {
                actionID = try await enqueue(.watchmanStart, subject.entityRecordName, wire)
            }
            guard sent, let actionID else { return }
            watchmanAttempts[subject] = WatchmanStartAttempt(actionID: actionID, params: params)
            removeReplaced(stale)
        } catch {
            watchmanSendError = BoardWriteText.sendError(error)
        }
    }

    /// Try again after a refused hand-over: only the hand-over, for the session the start ran. A second start is never
    /// sent for it. The kept start stays until the tower applies this one or the armed record comes.
    func handOverKept(_ row: PendingAction) async {
        guard let session = WatchmanKept.session(row), let kept = try? WatchmanStartParams(wireParams: row.action.params) else { return }
        do {
            let entity = Self.sessionRecordName(session)
            let known: Int64? = if case let .integer(id)? = row.result?["target_id"], id > 0 { id } else { nil }
            let target = known ?? row.action.entityID.flatMap(Int64.init) ?? 0
            let wire = try WatchmanHandOverParams(kept: kept, targetID: target).wireParams()
            let rows = try allRows().filter { $0.action.kind == .watchmanHandOver && $0.entityRecordName == entity }
            guard !rows.contains(where: { $0.state == .pending }) else { return }
            guard try await sendGuard.run(BoardWriter.key(.watchmanHandOver, entity), {
                _ = try await enqueue(.watchmanHandOver, entity, wire)
            }) else { return }
            for old in rows { try remove(old.id) }
        } catch {
            watchmanSendError = BoardWriteText.sendError(error)
        }
    }

    /// The newest kept start `subject` shows, a gone target's in the workbench's New session.
    func keptWatchmanStart(for subject: StartSubject) -> PendingAction? {
        WatchmanKept.rows(readRows(), on: subject, board: board).first
    }

    /// The kept start whose goal fills session `id`'s hand-over sheet. `orUnnamed`: also one the tower named no session of.
    func keptWatchmanStart(
        forSession id: Int64, target: Int64?, workbench: Int64, orUnnamed: Bool = true
    ) -> PendingAction? {
        WatchmanKept.row(readRows(), session: id, target: target, workbench: workbench, orUnnamed: orUnnamed)
    }

    /// The owner's Dismiss on a kept start.
    func dismissWatchmanStart(actionID: String) async {
        do {
            try remove(actionID)
            watchmanAttempts = watchmanAttempts.filter { $0.value.actionID != actionID }
        } catch {
            watchmanSendError = BoardWriteText.sendError(error)
        }
    }

    /// A finished start the owner has seen: the next form is a fresh one.
    func forgetWatchmanStart(actionID: String) {
        watchmanAttempts = watchmanAttempts.filter { $0.value.actionID != actionID }
    }

    /// The start sheet `id` is on the screen for `subject`, and follows the start `actionID` whatever that one is on.
    func sheet(_ id: UUID, shows subject: StartSubject?, actionID: String? = nil) {
        sheets[id] = (subject, actionID)
        dropSeen()
    }

    /// The start sheet `id` closed; on `tab`'s host it takes its open hand-over with it (`startSheetHandOvers`).
    func sheetClosed(_ id: UUID, on tab: AppTab) {
        sheets[id] = nil
        startSheetHandOvers[tab] = nil
        dropSeen()
    }

    /// A start whose session was seen with Watchman has done its job. It goes once no open sheet follows it: what happens
    /// to the session later (a take-back, another goal) must not bring it back.
    private func dropSeen() {
        var left = watchmanAttempts
        for (subject, attempt) in watchmanAttempts {
            guard case let .handedOver(session, _, _)? = attempt.outcome else { continue }
            let record = watchmanRecords[session]
            let isWithWatchman = record.map { WatchmanKept.hasWatchman($0, goal: attempt.params.goal) } ?? false
            guard attempt.wasSeen || isWithWatchman else { continue }
            let isFollowed = sheets.values.contains { $0.subject == subject || $0.actionID == attempt.actionID }
            if isFollowed { left[subject]?.wasSeen = true } else { left[subject] = nil }
        }
        if left != watchmanAttempts { watchmanAttempts = left }
    }

    private func readRows() -> [PendingAction] {
        do {
            return try allRows()
        } catch {
            Self.logger.warning("kept starts not read: \(error.localizedDescription, privacy: .public)")
            return []
        }
    }

    private func receiveWatchmanApplied(_ action: ActionRequestPayload) {
        guard let subject = StartSubject(watchman: action), let params = try? WatchmanStartParams(wireParams: action.params) else { return }
        watchmanAttempts[subject] = WatchmanStartAttempt(
            actionID: action.id, params: params, outcome: WatchmanStartOutcome(applied: action), appliedAt: now())
        dropSeen()
    }

    /// A hand-over the tower applied settles the kept start of its session, or the one that filled its sheet, or the one
    /// with its goal and place when the tower never named the session (`isSamePlace`).
    private func receiveHandOverApplied(_ action: ActionRequestPayload) {
        guard let session = action.entityID.flatMap(Int64.init) else { return }
        let params = try? WatchmanHandOverParams(wireParams: action.params)
        settleKept(
            session: session, target: params?.targetID, goal: params?.goal, filledBy: filledHandOvers[action.id],
            warning: Self.warning(action), record: nil)
        dropSeen()
        filledHandOvers[action.id] = nil
    }

    private static func warning(_ action: ActionRequestPayload) -> String? {
        if case let .string(text)? = action.result?["warning"], !text.isEmpty { text } else { nil }
    }

    /// The Watchman records, on every change of them or of the starts' rows: a kept start whose hand-over
    /// one of them shows is done, and so is a start whose session it shows with Watchman.
    func receive(watchmanSessions records: some Sequence<WatchmanSession>) {
        watchmanRecords = Dictionary(records.map { ($0.sessionID, $0) }) { first, _ in first }
        for record in watchmanRecords.values where record.armed {
            settleKept(
                session: record.sessionID, target: record.targetID, goal: record.goal?.text, filledBy: nil, warning: nil,
                record: record)
        }
        dropSeen()
    }

    /// `record`: what says that the session was handed over; nil for the tower's answer to a hand-over.
    private func settleKept(
        session: Int64, target: Int64?, goal: String?, filledBy: String?, warning: String?, record: WatchmanSession?
    ) {
        for row in readRows() where WatchmanKept.isKept(row) {
            guard let subject = StartSubject(watchman: row.action),
                  let params = try? WatchmanStartParams(wireParams: row.action.params)
            else { continue }
            if let own = WatchmanKept.session(row) {
                guard own == session, record.map({ WatchmanKept.isHandedOver($0, goal: params.goal) }) ?? true else { continue }
            } else if row.id != filledBy {
                guard goal == params.goal, isSamePlace(session: session, target: target, as: subject, in: params.workbenchID)
                else { continue }
            }
            do {
                try remove(row.id)
            } catch {
                Self.logger.warning("settled start not removed: \(error.localizedDescription, privacy: .public)")
                continue
            }
            let newer = watchmanAttempts[subject].map { $0.actionID != row.id } ?? false
            if newer { continue }
            watchmanAttempts[subject] = WatchmanStartAttempt(
                actionID: row.id, params: params,
                outcome: .handedOver(session: session, target: target ?? 0, warning: warning), appliedAt: now())
        }
    }

    /// The start sheet's Try again on a kept start (`retry` `.filledSheet` or `.handOver`); false for a new start, which
    /// the sheet fills itself. A filled sheet is recorded under `tab` before its form opens (final review F2).
    @discardableResult
    func retryKept(_ progress: WatchmanStartProgress, sessions: WatchmanSessionCenter, on tab: AppTab) -> Bool {
        switch progress.retry {
        case let .filledSheet(session)?:
            retryFilledSheet(sessions.model(sessionID: session), session: session, filledFrom: progress.row, on: tab)
        case let .handOver(row)?:
            Task { await handOverKept(row) }
        case .newStart?, nil:
            return false
        }
        return true
    }

    /// Reopens the kept start's filled hand-over over the start sheet on `tab`'s host, recorded first so the session's
    /// screen beside the sheet leaves the goal over it.
    func retryFilledSheet(_ model: WatchmanSessionViewModel, session: Int64, filledFrom row: PendingAction?, on tab: AppTab) {
        startSheetHandOvers[tab] = session
        openHandOver(model, filledFrom: row, targetText: "")
    }

    /// Opens `model`'s hand-over sheet, filled from the kept start `row` unless it has text of its own: the hand-over sent
    /// from the sheet `row` filled settles that start, also when it was closed and opened again in between.
    /// Closing alone settles nothing.
    func openHandOver(_ model: WatchmanSessionViewModel, filledFrom row: PendingAction?, targetText: String) {
        let kept = row.flatMap { try? WatchmanStartParams(wireParams: $0.action.params) }
        model.openHandOver(targetText: targetText, kept: kept) { [weak self] in self?.filledHandOvers[$0] = row?.id }
    }

    /// Whether a session with `target` may be the one of a start on `subject` that nobody named: the same target, and the
    /// same workbench. A session the phone has no record of is told by its target alone; without one it is not told.
    private func isSamePlace(session: Int64, target: Int64?, as subject: StartSubject, in workbenchID: Int64) -> Bool {
        let workbench = sessionWorkbench(session)
        switch subject {
        case let .target(id): return id == target && (workbench == nil || workbench == workbenchID)
        case .untargeted: return workbench == workbenchID
        }
    }

    /// Asks the Mac to stop the session; nothing (false) while a stop for it
    /// is on its way.
    @discardableResult
    func stop(sessionID: Int64) async throws -> Bool {
        let entity = Self.sessionRecordName(sessionID)
        let wire = try SessionStopParams().wireParams()
        let stale = try failedRows(.sessionStop, entity)
        guard try await sendGuard.run(Self.stopKey(sessionID), { _ = try await enqueue(.sessionStop, entity, wire) }) else {
            return false
        }
        for id in stale {
            try remove(id)
        }
        return true
    }

    nonisolated static func closeKey(_ sessionID: Int64) -> String {
        BoardWriter.key(.sessionClose, sessionRecordName(sessionID))
    }

    /// How long "Session closed" stays.
    nonisolated static let toastTime: TimeInterval = 8

    /// Asks the tower to close the session (stop the agent, clean up, delete the row; spec §3); nothing (false)
    /// while a close for it is on its way. `listWorkbenchID`: sent from that workbench list's long press, so a kept or
    /// refused answer opens the session. The attempt is registered before the enqueue, so an echo that lands before
    /// the enqueue returns finds it, and taken back if the enqueue fails. The session's older refused closes and its
    /// kept card go once the new one is queued. `stop`: the confirmation tapped said the agent is stopped first;
    /// without it the tower refuses a session whose agent started since (it stops nothing it did not announce).
    @discardableResult
    func close(sessionID: Int64, stop: Bool, listWorkbenchID: Int64? = nil) async throws -> Bool {
        let key = Self.closeKey(sessionID)
        guard !sendGuard.inFlight.contains(key) else { return false }
        let entity = Self.sessionRecordName(sessionID)
        let wire = try SessionCloseParams(stop: stop).wireParams()
        let stale = try failedRows(.sessionClose, entity)
        let previous = (result: closeResults[sessionID], attempt: closeAttempts[sessionID], kept: keptToOpen[sessionID])
        closeResults[sessionID] = nil
        keptToOpen[sessionID] = nil
        closeAttempts[sessionID] = CloseAttempt(actionID: nil, listWorkbenchID: listWorkbenchID)
        var actionID: String?
        do {
            _ = try await sendGuard.run(key) { actionID = try await enqueue(.sessionClose, entity, wire) }
        } catch {
            closeResults[sessionID] = previous.result
            closeAttempts[sessionID] = previous.attempt
            keptToOpen[sessionID] = previous.kept
            throw error
        }
        // Still unnamed unless its echo already came (and took the attempt).
        if closeAttempts[sessionID]?.actionID == nil, closeAttempts[sessionID] != nil {
            closeAttempts[sessionID]?.actionID = actionID
        }
        for id in stale {
            try remove(id)
        }
        return true
    }

    /// An `applied` echo of a close: closed shows the toast, kept keeps the result for the session's card.
    private func receiveClose(_ action: ActionRequestPayload) {
        guard let entity = action.entityID, let sessionID = Int64(entity),
              let result = SessionCloseResult.decode(action.result) else { return }
        closeResults[sessionID] = result
        var listWorkbenchID: Int64?
        if let attempt = closeAttempts[sessionID], attempt.actionID == nil || attempt.actionID == action.id {
            listWorkbenchID = attempt.listWorkbenchID
            closeAttempts[sessionID] = nil
        }
        switch result.outcome {
        case .closed:
            dropOpened(sessionID: sessionID)
            closedToast = CloseToast(sessionID: sessionID, summary: result.summary, until: now().addingTimeInterval(Self.toastTime))
        case .kept:
            if let listWorkbenchID { keptToOpen[sessionID] = listWorkbenchID }
        }
    }

    /// The session `workbenchID`'s list opens to show how a close it sent ended: one that came back kept, else one
    /// whose close the tower refused (`pending`: the replica's overlay rows; its failed row is the refusal). Another
    /// workbench's list opens nothing of it.
    func sessionToOpen(pending: [PendingAction], workbenchID: Int64) -> Int64? {
        if let kept = keptToOpen.filter({ $0.value == workbenchID }).keys.min() { return kept }
        let failed = Set(pending.filter { $0.state == .failed && $0.action.kind == .sessionClose }.map(\.id))
        return closeAttempts
            .filter { $0.value.listWorkbenchID == workbenchID && $0.value.actionID.map(failed.contains) == true }
            .keys.min()
    }

    /// The list opened `sessionID` (or found it on screen): nothing more to open for it; other sessions' opens stay.
    func opened(_ sessionID: Int64) {
        keptToOpen[sessionID] = nil
        if closeAttempts[sessionID]?.listWorkbenchID != nil { closeAttempts[sessionID] = nil }
    }

    /// Dismiss on the kept card: the card goes, and so does its pending open, which would push a screen without it.
    func dismissKept(sessionID: Int64) {
        closeResults[sessionID] = nil
        keptToOpen[sessionID] = nil
    }

    /// Dismiss on a failed stop.
    func dismiss(_ row: PendingAction) throws {
        try remove(row.id)
    }
}
