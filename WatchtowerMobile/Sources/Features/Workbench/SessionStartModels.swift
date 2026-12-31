import Foundation
import WatchtowerKit
import WatchtowerSync

/// The fixed texts of starting and stopping a session from the phone
/// (spec §6.5, §9).
enum SessionStartText {
    static let sheetTitle = "New session on the tower"
    /// The agent a hub older than Codex support starts.
    static let agent = "Claude Code"
    static let sent = "Sent to your tower"
    static let pickedUp = "Tower picked it up"
    static let openSession = "Open session"
    static let ended = "The session ended"
    static let clippedBrief = "The brief is shortened on the phone. Editing it replaces the tower's full prompt."
    static let leaveHint = "If the tower is asleep the request waits and starts when it wakes. You can leave this screen."
    /// The Mac has not allowed this phone to start sessions (#565): the
    /// owner allows typing and then starting sessions on the Mac.
    static func notAllowed(_ host: TowerHost) -> String { host.notAllowed("start sessions") }
    /// The phone's own "Start sessions from this phone" is off.
    static let turnedOff = "Start sessions from this phone is off in Settings."
    static let chooseTarget = "Choose a target to start"
    /// The picker's choice for a session with no target (#1189).
    static let noTarget = "No target — describe the task"
    static let taskLabel = "Task for the session"
    static let describeTask = "Describe the task to start"
    /// Under an editable, unclipped target brief: Start needs no typing.
    static let briefReady = "Ready to start. Edit only to add instructions."
    static let briefReadOnly = "The tower uses this brief. To edit it here, allow typing for this phone on the tower."
    static let stopConfirm = "Stop this session on the tower?"
    static let stopping = "Stopping…"
    static let outcomeUnknown = "Your tower restarted while applying this — check it on the tower"
    static let startFailed = "Your tower could not start the session"
    static let stopFailed = "Your tower could not stop the session"
    // Close Session… (phone session close spec §2, §3, mockup screens 1–6).
    static let closeMenuTitle = "Close Session…"
    static let closeConfirm = "Close this session?"
    static let closeConfirmLive = "The agent is working. Stop it and close this session?"
    static let closeStopButton = "Stop and Close"
    static let closeButton = "Close Session"
    static let closeDetail = "Its worktree and branch are removed only if it has no unsaved changes and its commits are merged or pushed."
    static let closeWaiting = "Waiting for your tower…"
    static let closeClosing = "Closing on your tower…"
    static let closedToast = "Session closed"
    static let closeKeptTitle = "Not closed: work was kept"
    static let closeKeptBody =
        "The session stays. Commit or push the work, then close it again, or clean it up on your tower."
    /// An older tower answers the unknown kind `unsupported_in_poc` (decision #86: the item stays, the refusal says
    /// what to do).
    static let closeUnsupported = "Update Watchtower on your tower to close sessions from here."
    /// The hub stopped part-way (spec §6): the tower's Mac finishes the close.
    static let closeOutcomeUnknown = "The tower stopped during the close. Check the session on your tower."
    static let closeFailed = "Your tower could not close the session"
    /// The title over a refused close whose session the tower already hid (`outcome_unknown`).
    static let closeNotConfirmed = "Close not finished"

    /// A close's refusal: the update hint for an older tower, the hub's own sentence (it words the conflicts,
    /// `not_found` and the cleanup error), else the reason's sentence, else `closeFailed`.
    static func closeFailure(_ row: PendingAction) -> String {
        switch row.reason {
        case .unsupportedInPOC: return closeUnsupported
        case .outcomeUnknown: return closeOutcomeUnknown
        default: return row.failureText(fallback: closeFailed)
        }
    }

    /// Applied, but the session's record has not reached the phone within `StartStage.recordWait`.
    static let checkOnTower = "Your tower started it, but it has not shown up here yet — check it on the tower"

    /// "Starting Codex": the progress step naming the agent that starts.
    static func starting(_ agentName: String) -> String {
        "Starting \(agentName)"
    }

    /// The agent a phone start runs: the Mac's default agent (board #399,
    /// D6 — the phone has no picker), Claude Code from an older hub.
    static func agentName(_ workbench: Workbench?) -> String {
        workbench?.defaultAgent.map(SessionDetailModel.agentName) ?? agent
    }

    /// The hub's message, else a fallback for the reason.
    static func failure(_ row: PendingAction, fallback: String) -> String {
        if let message = row.hubMessage { return message }
        return row.reason == .outcomeUnknown ? outcomeUnknown : fallback
    }

    static let startExpired = "Your tower did not pick this start up in time — send it again"
    static let startUnsupported = "Your tower's Watchtower cannot do this yet — update it"
    static let startWrongHub = "This start was sent to a different tower"
    static let startNotLinked = "This phone is no longer linked to that tower"

    /// A start's refusal: the hub's message, else the reason it ended on, else `startFailed`. Only the
    /// start sheet names reasons: stop, interrupt and permission answers have other windows and rules.
    static func startFailure(_ row: PendingAction) -> String {
        let named: String? = switch row.reason {
        case .expired: startExpired
        case .unsupportedInPOC: startUnsupported
        case .wrongHub: startWrongHub
        case .deviceNotLinked: startNotLinked
        default: nil
        }
        return failure(row, fallback: named ?? startFailed)
    }
}

/// What this phone may do on the Mac (spec §4.13): the hub's grant, or the
/// spec's defaults while it has none (typing off, starts off: the Mac
/// allows starts, #565).
struct StartGrant: Equatable {
    let typingAllowed: Bool
    let startSessionsAllowed: Bool
    /// "Allow permission answers": a hand-over to Watchman needs it too.
    let permissionsAllowed: Bool

    init(_ grant: DeviceGrant?) {
        typingAllowed = grant?.typingAllowed ?? false
        startSessionsAllowed = grant?.mayStartSessions ?? false
        permissionsAllowed = grant?.permissionsAllowed ?? false
    }
}

/// Where one start is (spec §6.5): the stage follows the tower's echoes and then
/// the session record, so with a stale heartbeat it stays on "Sent to your tower".
enum StartStage: Equatable {
    /// The save succeeded.
    case sent
    /// The `received` echo.
    case pickedUp
    /// `applied`; the session record is not live yet.
    case starting(sessionID: Int64?)
    /// `applied`, but no session record came within `recordWait` (#2576), or its record still says `starting` that
    /// long after the session was made (#4097): not a failure, the owner looks on the tower. A record arriving later
    /// still opens it.
    case unconfirmed(sessionID: Int64?)
    /// The session record is live and has reported a state.
    case open(sessionID: Int64)
    /// The session the start ran is no longer live (stopped, or it exited
    /// early): the start is over and the sheet offers a new one.
    case ended(sessionID: Int64)
    /// The Mac refused, or it expired; the row offers Try again.
    case failed(message: String, row: PendingAction)

    /// How long after the applied echo the start waits for its session record before it says to check the tower.
    /// The hub publishes the record in the same cycle as the echo and a session shows a state within seconds, so a
    /// record missing after 3 min means a lost slice or a tower that slept mid-start, not a slow start. A record that
    /// says `starting` is trusted for as long, from the session's creation.
    static let recordWait: TimeInterval = 180

    /// The stage of a start: this run's attempt, else (after a relaunch)
    /// its newest overlay row; nil when nothing was sent. A tower that starts
    /// early (#4097) answers `applied` before the launch is over, so the record
    /// decides the rest: live is open once it shows a state; not live, no state
    /// and `starting` is starting for `recordWait` from the session's creation,
    /// then unconfirmed; otherwise a new session that is not live has ended (a
    /// resumed one only on a newer state). Without a record it is unconfirmed
    /// `recordWait` after the echo.
    static func of(_ subject: StartSubject, attempt: StartAttempt?, snapshot: WorkbenchReplicaSnapshot, now: Date) -> Self? {
        let rows = snapshot.pending.filter { subject.matches($0.action, entityRecordName: $0.entityRecordName) }
        guard let attempt else { return rows.last.map(Self.init) }
        if attempt.applied {
            let waited = attempt.appliedAt.map { now.timeIntervalSince($0) >= recordWait } ?? false
            guard let sessionID = attempt.sessionID else { return waited ? .unconfirmed(sessionID: nil) : .starting(sessionID: nil) }
            guard let session = snapshot.session(sessionID) else {
                return waited ? .unconfirmed(sessionID: sessionID) : .starting(sessionID: sessionID)
            }
            if session.live {
                return session.stateKind == .notStarted ? .starting(sessionID: sessionID) : .open(sessionID: sessionID)
            }
            // The tower answered before the agent ran: the record is there first, not live yet.
            // Whatever the mode: `open_existing` makes a new session when the old one is gone.
            if session.stateKind == .notStarted, session.starting {
                return session.startingIsFresh(now: now, within: recordWait)
                    ? .starting(sessionID: sessionID) : .unconfirmed(sessionID: sessionID)
            }
            // A resumed session's record may still read stopped from before
            // the start: only a newer Mac state than the one the start was
            // sent over ends it (the Mac's clock is never compared with the
            // phone's).
            let newerState = attempt.baseline[sessionID].map { session.hasNewerState(than: $0) } ?? true
            if attempt.params.mode == .new || newerState { return .ended(sessionID: sessionID) }
            // Only the record from before a resume: no newer state within the wait says to check the tower.
            return waited ? .unconfirmed(sessionID: sessionID) : .starting(sessionID: sessionID)
        }
        // No row yet: the replica read has not caught up with the save.
        return rows.first { $0.id == attempt.actionID }.map(Self.init) ?? .sent
    }

    /// Whether the start sheet opens the session by itself: the start it sent is applied with a session id, and the
    /// phone holds that session's record, live or not. Once per start; a sheet opened later keeps its button.
    static func shouldOpen(sentHere: Bool, alreadyOpened: Bool, attempt: StartAttempt?, hasRecord: Bool) -> Bool {
        guard let attempt, attempt.applied, attempt.sessionID != nil else { return false }
        return sentHere && !alreadyOpened && hasRecord
    }

    var isUnconfirmed: Bool {
        if case .unconfirmed = self { return true }
        return false
    }

    private init(_ row: PendingAction) {
        switch row.state {
        case .failed:
            self = .failed(message: SessionStartText.startFailure(row), row: row)
        case .pending:
            self = row.echoStatus == nil ? .sent : .pickedUp
        }
    }
}

/// The starts one start sheet sent, until the owner leaves it: which session the sheet opens by itself.
struct SheetStarts: Equatable {
    /// By subject: a send that finishes late never takes the place of one on another subject.
    private var actionIDs: [StartSubject: String] = [:]
    private var left = false
    /// How many times the app went to the background under this sheet, and that count at each subject's last tap (#4099).
    private var backgrounds = 0
    private var backgroundsAtTap: [StartSubject: Int] = [:]

    /// Whether the open of `subject`'s session is timed: not when the app was in the background since its tap, when
    /// the tap → open time is not a wait.
    func timesOpen(on subject: StartSubject) -> Bool { backgroundsAtTap[subject] == backgrounds }

    /// The owner taps a start on `subject`: said at the tap, before the send, which the app may leave during.
    mutating func tapped(on subject: StartSubject) { backgroundsAtTap[subject] = backgrounds }

    mutating func enteredBackground() { backgrounds += 1 }

    /// The sheet is on the screen.
    mutating func appear() { left = false }

    /// The owner leaves: a record that lands while the sheet goes opens nothing, nor does a start still being queued.
    mutating func leave() {
        left = true
        actionIDs = [:]
    }

    /// A start on `subject` was queued as `actionID`.
    mutating func sent(_ actionID: String?, on subject: StartSubject) {
        guard !left else { return }
        actionIDs[subject] = actionID
    }

    /// The session of this sheet's start on `subject`, once it is there to open.
    func sessionToOpen(on subject: StartSubject, attempt: StartAttempt?, snapshot: WorkbenchReplicaSnapshot) -> Int64? {
        guard let attempt else { return nil }
        let id = attempt.sessionID
        let opens = StartStage.shouldOpen(
            sentHere: actionIDs[subject] == attempt.actionID, alreadyOpened: attempt.openedEarly, attempt: attempt,
            hasRecord: id.flatMap(snapshot.session) != nil)
        return opens ? id : nil
    }
}

/// The progress the start sheet draws: two steps, then Open session. Each step is a real wait: "Sent" until the
/// tower's `received` echo, "Starting <agent>" from it until the session record is live with a state. The hub
/// answers `applied` in the cycle that also publishes the session record, and the sheet that sent the start then opens
/// the session (#4097), so a step between `applied` and open would never show on its own (#2724): `pickedUp`,
/// `starting` and `unconfirmed` share it.
struct StartProgressModel: Equatable {
    struct Step: Equatable, Identifiable {
        /// `waiting`: the step is not confirmed and nothing is in progress on the phone (check the tower).
        enum State: Equatable { case done, current, waiting, todo }

        var id: String { title }
        let title: String
        let state: State
    }

    let stage: StartStage
    let steps: [Step]
    /// The step the start is on; "Open session" once it is open.
    let current: String
    /// "Waiting for your Mac" while the save waits on a stale heartbeat.
    let waitingLine: String?
    /// The session Open session goes to; nil until it is open.
    let openSessionID: Int64?
    /// The refusal, or why the launch failed after the tower's answer.
    let failure: String?
    /// The session ended: the sheet offers Start a new one.
    let isEnded: Bool
    /// A line that is neither progress nor a failure: applied, but the session has not shown up (check the tower).
    let notice: String?

    /// `launchError`: why an ended start's launch failed, from its session record.
    init(stage: StartStage, macOnline: Bool, agentName: String = SessionStartText.agent, launchError: String? = nil) {
        self.stage = stage
        let reached: Int
        switch stage {
        case .sent: reached = 0
        case .pickedUp, .starting, .unconfirmed: reached = 1
        case .open, .ended: reached = 2
        case .failed: reached = -1
        }
        let titles = [SessionStartText.sent, SessionStartText.starting(agentName)]
        steps = titles.enumerated().map { index, title in
            let reachedState: Step.State = stage.isUnconfirmed ? .waiting : .current
            return Step(title: title, state: index < reached ? .done : (index == reached ? reachedState : .todo))
        }
        notice = stage.isUnconfirmed ? SessionStartText.checkOnTower : nil
        if case .ended = stage {
            isEnded = true
            current = SessionStartText.ended
        } else if let notice {
            isEnded = false
            current = notice
        } else {
            isEnded = false
            current = reached >= 0 && reached < titles.count ? titles[reached] : (reached == titles.count ? SessionStartText.openSession : "")
        }
        waitingLine = stage == .sent && !macOnline ? BoardWriteText.waitingForMac : nil
        if case let .open(sessionID) = stage {
            openSessionID = sessionID
        } else {
            openSessionID = nil
        }
        if case let .failed(message, _) = stage {
            failure = message
        } else if isEnded {
            failure = launchError
        } else {
            failure = nil
        }
    }

    /// A target's start progress; nil when nothing was sent.
    static func of(targetID: Int64, attempt: StartAttempt?, snapshot: WorkbenchReplicaSnapshot, now: Date) -> Self? {
        of(.target(targetID), attempt: attempt, snapshot: snapshot, now: now)
    }

    static func of(_ subject: StartSubject, attempt: StartAttempt?, snapshot: WorkbenchReplicaSnapshot, now: Date) -> Self? {
        let stage = StartStage.of(subject, attempt: attempt, snapshot: snapshot, now: now)
        // Its session was opened already and runs: the attempt waits only for a launch that fails.
        if case .open? = stage, attempt?.openedEarly == true { return nil }
        let workbenchID: Int64?
        switch subject {
        case let .target(id):
            workbenchID = snapshot.targets.first { $0.id == id }?.workbenchID
        case let .untargeted(id):
            // The workbench's next start is another task: an opened one comes back to the form only once it ended.
            if attempt?.openedEarly == true {
                guard case .ended? = stage else { return nil }
            }
            workbenchID = id
        }
        let agentName = SessionStartText.agentName(workbenchID.flatMap(snapshot.workbench))
        return stage.map {
            Self(
                stage: $0, macOnline: MacStatus(heartbeat: snapshot.heartbeat, now: now).isOnline, agentName: agentName,
                launchError: launchError(attempt, snapshot))
        }
    }

    /// The reason on the record of a start, new or resumed, whose launch failed; nil without one. Read only for an ended
    /// start: a resume's record from before it does not end it, so an older run's reason never shows.
    private static func launchError(_ attempt: StartAttempt?, _ snapshot: WorkbenchReplicaSnapshot) -> String? {
        guard let session = attempt?.sessionID.flatMap(snapshot.session), session.stateKind == .failed,
              !session.agentError.isEmpty
        else { return nil }
        return session.agentError
    }

    /// The line under a target's Work on it button: the stage, or the
    /// refusal.
    var caption: String {
        failure ?? current
    }

    var failedRow: PendingAction? {
        if case let .failed(_, row) = stage { return row }
        return nil
    }

    var toneUses: [ToneUse] {
        steps.filter { $0.state == .done || $0.state == .current }.map { ToneUse(element: "start step \($0.title)", tone: .green, role: .progress) }
            + (failure == nil ? [] : [ToneUse(element: "start failure", tone: .red, role: .status)])
    }
}

extension TerminalSessionState {
    /// The Mac wrote a newer state than `baseline`'s: it went live or not,
    /// its kind changed, or its own stamps moved on (Mac clock against Mac
    /// clock). Other fields (ask counts, report counts, title) do not count.
    func hasNewerState(than baseline: Self) -> Bool {
        live != baseline.live
            || stateKind != baseline.stateKind
            || (stateAt ?? .distantPast) > (baseline.stateAt ?? .distantPast)
            || lastActiveAt > baseline.lastActiveAt
    }
}
