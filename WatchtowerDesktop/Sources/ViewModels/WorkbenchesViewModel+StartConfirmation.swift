import Foundation
import WatchtowerCore

/// Whether a session a caller asked for really started: an automation's
/// `session()`, a target start from the phone. A failure is thrown, never
/// answered as a started session.
extension WorkbenchesViewModel {
    /// How long a run may go without its mark before the start counts as
    /// running, in looks of `startConfirmationPoll`: Go's launch watch.
    static let startConfirmationPolls = 15
    static let startConfirmationPoll: Duration = .milliseconds(200)
    /// How many more looks a launch that has not gone out gets: a host slow
    /// to answer has `SessionHostClient.launchAnswerTimeout`, a host not running yet
    /// `spawnWait` and a hello's `replyTimeout` before that, and the pane's
    /// connection its own second: 16 s, and some room. After them the launch is given up, never
    /// left to go out later.
    static let startSendPolls = 90

    /// A launch `TerminalCenter` refused (`.unavailable`: the folder is
    /// gone, no valid Claude session id) or could not make (no center) is
    /// the caller's failure, thrown, never a success. It is only logged: a
    /// background session has no pane to show it, and an on-screen one
    /// shows `.unavailable` in its pane already.
    func launchCheck(_ row: TerminalSession) async throws {
        try refusedLaunchCheck(row)
        try await confirmStart(row, sleep: startConfirmationSleep) { false }
    }

    /// `launchCheck` for a Go start: a missing agent — Go's reason, or a run
    /// that exited 127 at once — is `agentNotFound`.
    func goLaunchCheck(
        _ row: TerminalSession, outcome: GoLaunchOutcome, agent: AgentKind, wait: GoSessionStartWait
    ) async throws {
        if case let .failed(reason) = outcome, reason == GoSessionStartContract.agentNotFoundReason(agent.rawValue) {
            throw TargetStartError.agentNotFound(agent)
        }
        guard case let .launched(info) = outcome else { return try refusedLaunchCheck(row) }
        try await confirmStart(row, listedExited: info.exited, sleep: wait.sleep) { [dbPool] in
            // Go's finish watches the same run and writes its answer on the row.
            let state = try? await dbPool.read { try TerminalSessionQueries.goStartRow($0, id: row.id) }
            return state?.failure == GoSessionStartContract.runNotMarkedReason
        }
        if info.exited, info.code == 127 { throw TargetStartError.agentNotFound(agent) }
        try refusedLaunchCheck(row)
    }

    /// Waits for the mark of a run whose agent marks each run before it starts
    /// (`SessionRunRecord`); any other run passes once its Launch went out. The mark says that
    /// it started; over without one, or `failed`, says that no agent ran. A
    /// run still going unmarked after the last look counts as running (a slow
    /// login profile), unless the host had listed it as exited; its looks begin
    /// once its Launch went out, and one that never did is not a started one. Nor
    /// is a session closed or deleted meanwhile.
    private func confirmStart(
        _ row: TerminalSession,
        listedExited: Bool = false,
        sleep: @MainActor (Duration) async -> Void,
        failed: @MainActor () async -> Bool
    ) async throws {
        guard let center = terminalCenter else { return }
        let opened = center.process(for: row.id) != nil
        // This start's pane: one opened after a close meanwhile is another start's.
        let pane = center.process(for: row.id) as? HostedTerminalSession
        var record = center.runRecord(of: row.id)
        var looks = 0, unsent = 0
        while record == .pending || pane?.launchUnsent == true, looks < Self.startConfirmationPolls {
            if await failed() {
                record = .missing
                break
            }
            if pane?.launchUnsent != true {
                looks += 1
            } else if unsent < Self.startSendPolls {
                unsent += 1
            } else {
                pane?.giveUpUnsentLaunch()
                record = center.runRecord(of: row.id)
                break
            }
            await sleep(Self.startConfirmationPoll)
            record = center.runRecord(of: row.id)
        }
        // Go's answer may land during the last sleep, the pane's end during this read.
        if record == .pending { record = await failed() ? .missing : center.runRecord(of: row.id) }
        // A close takes the process out first and the state last.
        if center.process(for: row.id) == nil, opened || center.states[row.id] == .running {
            throw TargetStartError.closedElsewhere
        }
        if let pane, center.process(for: row.id) !== pane { throw TargetStartError.closedElsewhere }
        // With no mark to go by, only this says that nothing ran.
        if record == .unknown, pane?.endedUnsent == true { record = .unreached }
        switch record {
        case .missing: throw notStarted(row, GoSessionStartContract.runNotMarkedReason)
        case .pending where listedExited: throw notStarted(row, GoSessionStartContract.runNotMarkedReason)
        case .unreached: throw notStarted(row, GoSessionStartWait.noReason)
        case .recorded, .pending, .unknown: return
        }
    }

    private func notStarted(_ row: TerminalSession, _ reason: String) -> TargetStartError {
        NSLog("WorkbenchesViewModel: session %lld did not start: %@", row.id, reason)
        return .failed(reason)
    }

    private func refusedLaunchCheck(_ row: TerminalSession) throws {
        guard let failure = launchFailure(row) else { return }
        NSLog("WorkbenchesViewModel: session %lld did not launch: %@", row.id, failure)
        if let agent = terminalCenter?.missingAgent[row.id] { throw TargetStartError.agentNotFound(agent) }
        throw TargetStartError.failed(failure)
    }

    /// Why `row`'s launch did not run — no process state (no terminal center,
    /// or it never started) or a launch `TerminalCenter` refused — else nil.
    func launchFailure(_ row: TerminalSession) -> String? {
        switch terminalCenter?.states[row.id] {
        case nil: "Session #\(row.id) did not start."
        case let .unavailable(reason)?: reason
        default: nil
        }
    }
}
