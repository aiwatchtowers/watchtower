import Foundation
import WatchtowerCore

/// The wait on a Go start (`watchtower workbench session start`): the run Go
/// launches for a row Starting… is attached to, never launched from Swift —
/// the Desktop's own start (`startInGo`) and an open of a row another
/// process's start is still placing (#3471, `attachToGoStart`).
extension WorkbenchesViewModel {
    /// A row another process's Go start is still placing, opened (#3471):
    /// shown Starting… and attached to the run that start launches, exactly
    /// as this Desktop's own start (`startInGo`) waits — nothing launches
    /// from here. With no wait configured it only shows; the reattach adopts
    /// the run later. A row deleted meanwhile is stopped and thrown. nil when
    /// that start ended with no run and no failure (its Starting… cleared or
    /// gone stale, `GoLaunchOutcome.ended`): the caller opens the row as any
    /// other.
    func attachToGoStart(
        _ row: TerminalSession, placement: Placement, ticket: Int?, checkLaunch: Bool
    ) async throws -> TerminalSession? {
        placeInLayout(row, fresh: false, placement: placement, ticket: ticket)
        guard let wait = goSessionStart, let agent = row.kind.agent else {
            if checkLaunch { throw TargetStartError.inProgress }
            return row
        }
        preparingSessions.insert(row.id)
        defer { preparingSessions.remove(row.id) }
        await hostReattach?.value
        let outcome = await awaitGoLaunch(row.id, wait: wait, followsMark: true)
        switch outcome {
        case let .deleted(run):
            await stopDeletedStart(row.id, run: run)
            throw TargetStartError.closedElsewhere
        case .ended:
            NSLog("WorkbenchesViewModel: session %lld's start ended without a run; it opens as any other", row.id)
            return nil
        case .launched, .failed:
            break
        }
        // Go moved it into its worktree meanwhile, when it did; a failed read
        // keeps the row as it was opened.
        var placed = row
        do {
            if let fetched = try await dbPool.read({ try TerminalSessionQueries.fetch($0, id: row.id) }) { placed = fetched }
        } catch {
            NSLog("WorkbenchesViewModel: session %lld could not be read after its start: %@", row.id, error.localizedDescription)
        }
        let isLatest = ticket.map { isLatestSwitch($0, projectID: placed.projectID) } ?? false
        try await showGoOutcome(outcome, row: placed, agent: agent, focus: isLatest)
        placeInLayout(placed, fresh: false, placement: placement, ticket: ticket)
        await loadSessions(projectID: placed.projectID)
        if checkLaunch { try goLaunchCheck(placed, outcome: outcome, agent: agent) }
        return placed
    }

    /// The pane of a Go start: attached to Go's run (or, with the host gone
    /// meanwhile, adopted by the reattach once it is back), or Go's failure
    /// line. A row deleted just as it attached is stopped and thrown.
    func showGoOutcome(_ outcome: GoLaunchOutcome, row: TerminalSession, agent: AgentKind, focus: Bool) async throws {
        switch outcome {
        case let .launched(info):
            if let center = terminalCenter, center.sessionHost != nil {
                center.adopt(row, info: info)
            } else {
                await reattachHostedSessions()
            }
            if await wasDeleted(row.id) {
                await stopDeletedStart(row.id, run: info)
                throw TargetStartError.failed(Self.deletedBeforeStart(row.id))
            }
            if focus { terminalCenter?.focus(row.id) }
        case let .failed(reason):
            terminalCenter?.refuseLaunch(row, reason: Self.goStartPaneLine(reason, agent: agent))
        case .deleted, .ended:
            break
        }
    }

    /// Where Go's start of row `id` stands: its run in the session host (this
    /// workspace's scope; the newest when the host holds several), the
    /// failure Go recorded on the row, or the row deleted — gone, in the
    /// Undo batch, or marked deleting (`delete_requested_at`, read with the
    /// row: a committed delete that kept it, PROJ-17), then with the run Go
    /// launched for it meanwhile. Asked
    /// every `wait.poll` until `wait.deadline` of wall-clock time; past that
    /// it failed. With no session host yet it keeps asking the row and waits
    /// for one. A list or row read that fails is asked again on the next poll.
    /// `followsMark` (an attach to another process's start, #3471) also reads
    /// the row's Starting… each poll: once it is over (cleared, or stale) with
    /// no failure recorded, the host is asked once more — Go clears it only
    /// after the host holds the run — and with no run there it is `.ended`.
    func awaitGoLaunch(_ id: Int64, wait: GoSessionStartWait, followsMark: Bool = false) async -> GoLaunchOutcome {
        let clock = ContinuousClock()
        let deadline = clock.now.advanced(by: wait.deadline)
        repeat {
            do {
                if case let .some(.some(info)) = await hostRun(id) {
                    return try await isDeleting(id) ? .deleted(run: info) : .launched(info)
                }
                let now = self.now()
                let read = try await dbPool.read { db -> (TerminalSessionQueries.GoStartRow, Bool, Bool)? in
                    guard let state = try TerminalSessionQueries.goStartRow(db, id: id) else { return nil }
                    let marked = try TerminalSessionQueries.deleteRequestMark(db, id: id).mark != nil
                    return (state, followsMark ? try TerminalSessionQueries.isGoStarting(db, id: id, now: now) : true, marked)
                }
                guard let read else { return .deleted(run: nil) }
                let (state, starting, marked) = read
                // In the Undo batch, or its delete committed with the row
                // kept (Not fully cleaned, a phone's close): a run Go may
                // have launched is stopped, never attached or reopened.
                let pendingDelete = marked || deletingSessionIDs.contains(id)
                if let failure = state.failure { return pendingDelete ? .deleted(run: nil) : .failed(failure) }
                if !starting, case let .some(run) = await hostRun(id) {
                    // A delete may have landed during the host call.
                    let deleting = try await isDeleting(id)
                    if let run { return deleting ? .deleted(run: run) : .launched(run) }
                    return deleting ? .deleted(run: nil) : .ended
                }
            } catch {
                NSLog("WorkbenchesViewModel: session %lld's start could not be read: %@", id, error.localizedDescription)
            }
            await wait.sleep(wait.poll)
        } while clock.now < deadline
        return (try? await isDeleting(id)) == true ? .deleted(run: nil) : .failed(GoSessionStartWait.timedOutReason)
    }

    /// Whether row `id` is being deleted as of now: gone, marked deleting, or
    /// in the Undo batch or its commit (checked after the read, so none lands unseen).
    private func isDeleting(_ id: Int64) async throws -> Bool {
        let read = try await deleteMarkRead(id)
        return !read.exists || read.mark != nil || deletingSessionIDs.contains(id)
    }

    /// Row `id`'s newest run in the session host (this workspace's scope):
    /// `.some(nil)` when the host answered without one, nil when there is no
    /// host or its list failed.
    private func hostRun(_ id: Int64) async -> SessionHostSessionInfo?? {
        guard let host = terminalCenter?.sessionHost, let listed = try? await host.list() else { return nil }
        let scope = terminalCenter?.sessionHostScope ?? ""
        return .some(listed.filter { $0.row == id && ($0.scope.isEmpty || $0.scope == scope) }
            .max { $0.startedAtMs < $1.startedAtMs })
    }

    /// A row deleted while it was Starting…: the run Go launched for it is
    /// stopped (the host's Stop, no worktree cleanup) and the pane closed.
    /// With no run seen it is stopped anyway (idempotent): Go may have
    /// launched it after the last host read (Go's finish also stops a run
    /// whose row is gone right after its launch).
    func stopDeletedStart(_ id: Int64, run: SessionHostSessionInfo?) async {
        await terminalCenter?.close(sessionID: id)
        guard run?.exited != true, let cli else { return }
        do {
            try await cli.sessionStop(sessionID: id)
        } catch {
            NSLog("WorkbenchesViewModel: the run of deleted session %lld could not be stopped: %@",
                  id, error.localizedDescription)
        }
    }

    /// `launchCheck` for a Go start: a missing agent — Go's reason, or a run
    /// that exited 127 at once — is `agentNotFound`.
    func goLaunchCheck(_ row: TerminalSession, outcome: GoLaunchOutcome, agent: AgentKind) throws {
        switch outcome {
        case let .failed(reason) where reason == GoSessionStartContract.agentNotFoundReason(agent.rawValue):
            throw TargetStartError.agentNotFound(agent)
        case let .launched(info) where info.exited && info.code == 127:
            throw TargetStartError.agentNotFound(agent)
        default:
            try launchCheck(row)
        }
    }

    /// The pane line of a start Go could not finish: a missing agent as the
    /// Swift launch shows it (`TerminalLaunch.exitMessage`), else Go's reason
    /// after the app's prefix, as the host-down line is.
    static func goStartPaneLine(_ reason: String, agent: AgentKind) -> String {
        if reason == GoSessionStartContract.agentNotFoundReason(agent.rawValue) {
            return TerminalLaunch.exitMessage(code: 127, agent: agent)
        }
        let reason = reason.trimmingCharacters(in: .whitespacesAndNewlines)
        return "[Watchtower] " + (reason.isEmpty ? GoSessionStartWait.noReason : reason)
    }
}
