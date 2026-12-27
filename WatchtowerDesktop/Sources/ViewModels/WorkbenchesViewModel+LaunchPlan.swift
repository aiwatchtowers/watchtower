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

/// The login shell did not answer, so its CODEX_HOME is unknown.
struct CodexHomeUnresolved: LocalizedError {
    var errorDescription: String? {
        "your login shell did not answer (it timed out or failed), so Codex's CODEX_HOME is unknown and "
            + "the saved session was kept; try again, or use Start fresh"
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
    func focusJoined(_ row: TerminalSession, ticket: Int?) -> TerminalCenter.LiveHostRun {
        if let ticket, isLatestSwitch(ticket, projectID: row.projectID) { terminalCenter?.focus(row.id) }
        return .shown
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
            let ticket = terminalCenter?.joinedTicket(session.id, turn) ?? ticket
            let message = await failed(session, "Could not open the session", error, ticket: ticket, background: ticket == nil)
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
    /// start the new one and say so. nil — nothing launches, the failure reported —
    /// then, when the agent's transcript folder could not be listed (the id
    /// stays) and when the reset did not go in; `refusal` is the line
    /// reported. An agent whose stored path is all there is to look at
    /// (`looksUpStoredPathAlone`) needs no home, and `startedFresh` says why
    /// its relaunch resumes nothing (Go's
    /// `conversationToResume`).
    func rowToLaunch(
        _ row: TerminalSession, fresh: Bool, launchGen: Int64?, center: TerminalCenter, ticket: Int?, refusal: inout String?
    ) async -> LaunchPlan? {
        guard let agent = row.kind.agent, !agent.session.caps.appSessionID else { return LaunchPlan(row: row, resume: nil) }
        let storedPathAlone = agent.session.looksUpStoredPathAlone
        let startedFresh = fresh || !storedPathAlone ? nil : HookNotice.startedFresh(
            row.agentSessionID == nil ? .noConversation : .conversationGone, agent: agent.displayName
        )
        guard !fresh, row.agentSessionID != nil || row.transcriptPath != nil else {
            return LaunchPlan(row: row, resume: false, startedFresh: startedFresh)
        }
        // The stored rollout path needs no home. Past it, never reset an id
        // on a lookup in a home that is not the login shell's: an
        // unresolved environment is "unknown", not "no rollout".
        var agentHome: URL?
        do {
            if try center.resumesStoredID(row, home: nil) { return LaunchPlan(row: row, resume: true) }
            if !storedPathAlone {
                guard let home = await resolveAgentHome(agent) else { throw CodexHomeUnresolved() }
                agentHome = home
                if try center.resumesStoredID(row, home: home) { return LaunchPlan(row: row, resume: true) }
            }
        } catch {
            refusal = await failed(row, "Could not check \(agent.displayName)'s saved sessions", error, ticket: ticket, background: ticket == nil)
            return nil
        }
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
                    refusal = await yieldToOtherLaunch(row, ticket: ticket)
                    return nil
                }
                NSLog("WorkbenchesViewModel: %@ session %lld was launched elsewhere meanwhile: its conversation %@ stays",
                      agent.displayName, row.id, current.agentSessionID ?? "none")
                return LaunchPlan(row: current, resume: true, ownedElsewhere: true)
            }
            NSLog("WorkbenchesViewModel: %@ session %lld starts anew: no transcript for id %@ (stored path %@) under %@",
                  agent.displayName, row.id, row.agentSessionID ?? "none", row.transcriptPath ?? "none", agentHome?.path ?? "no home")
            return LaunchPlan(row: current, resume: false, startedFresh: startedFresh)
        } catch {
            refusal = await failed(row, "Could not reset the \(agent.displayName) session", error, ticket: ticket, background: ticket == nil)
            return nil
        }
    }

    /// The open of a row that another launch took, with nothing left for this
    /// one to resume, starts nothing: the run is shown when the session host
    /// has it already, else the page says why. Returns that line, nil when
    /// the run is shown.
    private func yieldToOtherLaunch(_ row: TerminalSession, ticket: Int?) async -> String? {
        switch await liveHostRunGate(row, ticket: ticket) {
        case .shown:
            return nil
        case let .unknown(message), let .elsewhere(message):
            return message
        case .none:
            yieldedOpens[row.projectID] = row.id
            reportStartError(Self.openedElsewhere, projectID: row.projectID, ticket: ticket)
            return Self.openedElsewhere
        }
    }
}
