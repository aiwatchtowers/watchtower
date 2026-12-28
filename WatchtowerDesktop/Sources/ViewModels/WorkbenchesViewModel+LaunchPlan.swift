import Foundation
import WatchtowerCore

/// What the view model's `rowToLaunch` decided: the row to launch, whether it resumes (nil: the
/// center decides), the start notice's sentence of a relaunch that resumes
/// nothing, and whether another launch or its hook gave the row the conversation
/// resumed: the start notice is then that launch's, and stays.
struct LaunchPlan {
    let row: TerminalSession
    let resume: Bool? // swiftlint:disable:this discouraged_optional_boolean
    var startedFresh: String?
    var ownedElsewhere = false
}

/// What an open found out before its launch (`prepareRow`).
enum RowPreparation {
    case launch(LaunchPlan)
    /// The row runs: shown as it is, or adopted.
    case shown
    /// Nothing starts, for this reason. `inPane`: the pane shows it already.
    case refused(String, inPane: Bool = false)
    /// A close (Stop, Start fresh, a quit) took the row from the open meanwhile
    /// (`TerminalCenter.holdsOpen`): it starts and says nothing.
    case stopped
}

/// The login shell did not answer, so the agent's home folder is unknown.
struct AgentHomeUnresolved: LocalizedError {
    let agent: AgentKind

    var errorDescription: String? {
        "your login shell did not answer (it timed out or failed), so \(agent.displayName)'s home folder is unknown "
            + "and the saved session was kept; try again, or use Start fresh"
    }
}

extension WorkbenchesViewModel {
    /// Why an open launched nothing: another open took the row. Whether that
    /// one brings it up is not known here. Go's `StartRelaunchedMessage`.
    static let openedElsewhere = "This session was opened somewhere else at the same moment. If it does not appear, open it again."

    /// A row's run came up: the page's line about its open that yielded goes,
    /// and its target's work has started.
    func rowRunning(_ row: TerminalSession) {
        if let target = row.targetID { onWorkStarted?(target) }
        guard yieldedOpens[row.projectID] == row.id else { return }
        yieldedOpens[row.projectID] = nil
        if sessionActionErrors[row.projectID] == Self.openedElsewhere { sessionActionErrors[row.projectID] = nil }
    }

    /// An open that joined the launch under way (`takeOpen`): the row is
    /// focused, if its switch is still the latest, and nothing is started.
    func focusJoined(_ row: TerminalSession, ticket: Int?) {
        if let ticket, isLatestSwitch(ticket, projectID: row.projectID) { terminalCenter?.focus(row.id) }
    }

    /// The one end of an open's turn: its launch, the run it shows or its
    /// refusal is final. The refusal goes to the page of the latest open that
    /// joined, else to this one's, and the row is given back in the same step,
    /// so no later open joins one that is over. Called before anything slow
    /// that follows (the list, the previous session's title). A refusal the
    /// pane shows (`inPane`) goes to a joined open's page only.
    func settleOpen(
        _ row: TerminalSession, turn: TerminalCenter.OpenTurn?, ticket: Int?, refusal: String? = nil, inPane: Bool = false
    ) {
        let joined = terminalCenter?.joinedTicket(row.id, turn)
        if let refusal, !inPane || joined != nil {
            reportStartError(refusal, projectID: row.projectID, ticket: joined ?? ticket)
        }
        terminalCenter?.endOpen(row.id, turn)
    }

    /// Everything a launch of `row` waits for: the session host's answer
    /// (none for a fresh start), its worktree, the conversation to resume and
    /// the agent's integration. The row is asked for again after every await:
    /// an open a close took it from stops there.
    func prepareRow(
        _ row: TerminalSession, fresh: Bool, launchGen: Int64?, center: TerminalCenter, turn: TerminalCenter.OpenTurn?
    ) async -> RowPreparation {
        if !fresh {
            let gate = await liveHostRunGate(row, center: center, turn: turn)
            guard center.holdsOpen(row.id, turn) else { return .stopped }
            switch gate {
            case .none: break
            case .shown: return .shown
            case let .unknown(message), let .elsewhere(message): return .refused(message)
            }
        }
        guard center.holdsOpen(row.id, turn) else { return .stopped }
        if refusedAsUnsupported(row) { return .refused(row.kind.unsupportedMessage ?? "", inPane: true) }
        if !fresh, let refusal = await worktreeRefusal(row) {
            guard center.holdsOpen(row.id, turn) else { return .stopped }
            center.refuseLaunch(row, reason: refusal)
            return .refused(refusal, inPane: true)
        }
        guard center.holdsOpen(row.id, turn) else { return .stopped }
        let prepared = await rowToLaunch(row, fresh: fresh, launchGen: launchGen, center: center, turn: turn)
        if case let .launch(plan) = prepared { await ensureInstallBeforeLaunch(plan.row) }
        return center.holdsOpen(row.id, turn) ? prepared : .stopped
    }

    /// The write of an open: the row as it is now and the launch generation
    /// this open gave it — none for a row that is only focused, and a row
    /// that this open joined (`takeOpen`) is not touched at all. Throws
    /// once the failure is reported, on the page of the latest open.
    func touchForOpen(
        _ session: TerminalSession, turn: TerminalCenter.OpenTurn?, ticket: Int?
    ) async throws -> (row: TerminalSession, launchGen: Int64?) {
        // The phone may have marked the row after the Resume's first read: a
        // mark that is none of this Desktop's own cleanup's refuses the open
        // here (a row in the Undo window has none of its own).
        let owned = ownsDeletingRow(session.id)
        let opened: (row: TerminalSession, launchGen: Int64?)?
        do {
            opened = try await dbPool.write { db in
                guard let current = try TerminalSessionQueries.fetch(db, id: session.id) else {
                    throw TerminalSessionQueryError.notFound(session.id)
                }
                if !owned, try TerminalSessionQueries.deleteRequestMark(db, id: session.id).mark != nil { return nil }
                if turn == .joins { return (current, nil) }
                let launchGen = try TerminalSessionQueries.touch(db, id: session.id, launch: turn != .shown)
                return (try TerminalSessionQueries.fetch(db, id: session.id) ?? current, launchGen)
            }
        } catch {
            let what = "Could not open the session"
            // Stopped meanwhile: the newer state stands.
            guard terminalCenter?.holdsOpen(session.id, turn) != false else {
                throw TargetStartError.failed("\(what): \(error.localizedDescription)")
            }
            let ticket = terminalCenter?.joinedTicket(session.id, turn) ?? ticket
            let message = reportFailure(session, what, error, ticket: ticket, background: ticket == nil)
            // Over before the list loads, as in `settleOpen`.
            terminalCenter?.endOpen(session.id, turn)
            await loadSessions(projectID: session.projectID)
            // Deleted elsewhere after the checks before this (a phone's close
            // among them): the caller is told why.
            if case TerminalSessionQueryError.notFound = error { throw TargetStartError.closedElsewhere }
            throw TargetStartError.failed(message)
        }
        guard let opened else { throw TargetStartError.closingElsewhere }
        return opened
    }

    /// A background open that joined a launch still under way is told so.
    func joinedLaunchCheck(_ row: TerminalSession, turn: TerminalCenter.OpenTurn?) throws {
        if turn == .joins, terminalCenter?.isLaunching(row.id) == true { throw TargetStartError.inProgress }
    }

    /// The row `activate` launches and, for the row of an agent that mints
    /// its own session id (`AgentSessionCaps.appSessionID` false), whether it
    /// resumes (decided here once; the center does not look for the
    /// transcript again). Such a relaunch whose stored id has no
    /// transcript forgets the id and transcript path BEFORE the launch (spec
    /// 2026-10-12 §5, §7), so the new session's SessionStart stores its own
    /// id. It forgets only the conversation it looked for, in the launch it
    /// belongs to (`launchGen`): when another launch (the hub's) or its hook
    /// took the row during the awaits before this, the row is read again. A
    /// conversation that was not found gone is resumed: another id, or the
    /// same one with its transcript at another path. Else this launch yields
    /// (`yieldToOtherLaunch`): the other one is to forget the conversation,
    /// start the new one and say so. Refused — nothing launches — then, when
    /// the agent's transcript folder could not be listed (the id stays) and
    /// when the reset did not go in. An agent whose stored path is all there
    /// is to look at (`looksUpStoredPathAlone`) needs no home, and
    /// `startedFresh` says why its relaunch resumes nothing (Go's
    /// `conversationToResume`).
    func rowToLaunch(
        _ row: TerminalSession, fresh: Bool, launchGen: Int64?, center: TerminalCenter, turn: TerminalCenter.OpenTurn?
    ) async -> RowPreparation {
        guard let agent = row.kind.agent, !agent.session.caps.appSessionID else { return .launch(LaunchPlan(row: row, resume: nil)) }
        let storedPathAlone = agent.session.looksUpStoredPathAlone
        let startedFresh = fresh || !storedPathAlone ? nil : HookNotice.startedFresh(
            row.agentSessionID == nil ? .noConversation : .conversationGone, agent: agent.displayName
        )
        guard !fresh, row.agentSessionID != nil || row.transcriptPath != nil else {
            return .launch(LaunchPlan(row: row, resume: false, startedFresh: startedFresh))
        }
        // The stored rollout path needs no home. Past it, never reset an id
        // on a lookup in a home that is not the login shell's: an
        // unresolved environment is "unknown", not "no rollout".
        var agentHome: URL?
        do {
            if try center.resumesStoredID(row, home: nil) { return .launch(LaunchPlan(row: row, resume: true)) }
            if !storedPathAlone {
                guard let home = await resolveAgentHome(agent) else { throw AgentHomeUnresolved(agent: agent) }
                agentHome = home
                if try center.resumesStoredID(row, home: home) { return .launch(LaunchPlan(row: row, resume: true)) }
            }
        } catch {
            return .refused("Could not check \(agent.displayName)'s saved sessions: \(error.localizedDescription)")
        }
        guard center.holdsOpen(row.id, turn) else { return .stopped }
        do {
            let (forgotten, current) = try await dbPool.write { db in
                let forgotten = try TerminalSessionQueries.forgetConversation(
                    db, id: row.id, checked: row.agentSessionID, launchGen: launchGen
                )
                return (forgotten, try TerminalSessionQueries.fetch(db, id: row.id) ?? row)
            }
            guard forgotten else {
                let another = current.agentSessionID != nil && current.agentSessionID != row.agentSessionID
                let moved = current.transcriptPath != row.transcriptPath
                guard try another || (moved && center.resumesStoredID(current, home: agentHome)) else {
                    return await yieldToOtherLaunch(row, center: center, turn: turn)
                }
                NSLog("WorkbenchesViewModel: %@ session %lld was launched elsewhere meanwhile: its conversation %@ stays",
                      agent.displayName, row.id, current.agentSessionID ?? "none")
                return .launch(LaunchPlan(row: current, resume: true, ownedElsewhere: true))
            }
            NSLog("WorkbenchesViewModel: %@ session %lld starts anew: no transcript for id %@ (stored path %@) under %@",
                  agent.displayName, row.id, row.agentSessionID ?? "none", row.transcriptPath ?? "none", agentHome?.path ?? "no home")
            return .launch(LaunchPlan(row: current, resume: false, startedFresh: startedFresh))
        } catch {
            if case .notFound(_)? = error as? TerminalSessionQueryError, let projectID = row.projectID {
                forgetInLayout(row.id, projectID: projectID)
            }
            return .refused("Could not reset the \(agent.displayName) session: \(error.localizedDescription)")
        }
    }

    /// The open of a row that another launch took, with nothing left for this
    /// one to resume, starts nothing: the run is shown when the session host
    /// has it already, else the page says why.
    private func yieldToOtherLaunch(
        _ row: TerminalSession, center: TerminalCenter, turn: TerminalCenter.OpenTurn?
    ) async -> RowPreparation {
        guard center.holdsOpen(row.id, turn) else { return .stopped }
        switch await liveHostRunGate(row, center: center, turn: turn) {
        case .shown:
            return .shown
        case let .unknown(message), let .elsewhere(message):
            return .refused(message)
        case .none:
            guard center.holdsOpen(row.id, turn) else { return .stopped }
            yieldedOpens[row.projectID] = row.id
            return .refused(Self.openedElsewhere)
        }
    }
}
