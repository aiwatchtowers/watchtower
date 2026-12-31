import Foundation
import WatchtowerCore

/// What the Analytics pane's tuning panel shows (spec 2026-11-28 §2.3).
enum TuningPanelState: Equatable {
    /// A start or resume runs.
    case starting
    /// The session the panel shows; `tuningPanelState` reads it as
    /// `notRunning` while its process is not live.
    case running(Int64)
    /// The session's process ended while the panel was open: Resume.
    case notRunning(Int64)
    /// The session ended after `finish_session`: it is never resumed, only
    /// New Tuning Session is offered.
    case finished(Int64)
    /// The start failed; the text is shown as it is (`tuningStartMessage`).
    case failed(String)
}

/// What Try Again runs once more.
enum TuningRetry: Equatable {
    case tune
    case newSession
}

/// **Tune**: the workbench's tuning session — an ordinary workbench session
/// titled "Tuning", remembered per workspace and workbench in `UserDefaults`
/// (`SavedTuningSession`).
extension WorkbenchesViewModel {
    /// Scoped by the database's path: two workspaces may hold the same
    /// workbench id. A database replaced at that path is told apart by the
    /// value (`SavedTuningSession`).
    func tuningSessionKey(_ workbenchID: Int64) -> String {
        "analytics.tuningSession.\(dbPool.path).\(workbenchID)"
    }

    /// The remembered tuning session of the workbench; written only once its
    /// start returned. The database may have another session under its id
    /// (`currentTuningSession` tells).
    func savedTuningSession(projectID: Int64) -> SavedTuningSession? {
        SavedTuningSession(defaultsValue: defaults.object(forKey: tuningSessionKey(projectID)))
    }

    /// The panel's state with the process and the row read now: a shown
    /// session whose row is finished (`finish_session` ran; its process may
    /// still be alive) is `finished`, one whose process is not live is
    /// `notRunning`.
    func tuningPanelState(projectID: Int64) -> TuningPanelState? {
        guard case let .running(id)? = tuningState[projectID] else { return tuningState[projectID] }
        if sessionStatuses[id]?.finishedAt != nil { return .finished(id) }
        return terminalCenter?.liveIDs.contains(id) == true ? .running(id) : .notRunning(id)
    }

    /// Tune and Resume: the panel opens on the remembered session when it is
    /// this workbench's, not deleted (nor waiting in the Undo batch) and not
    /// finished — resumed off screen when its process is not running;
    /// otherwise a new one starts. A press while a start runs is ignored.
    /// A delete that lands during any await (PROJ-17) is seen before the
    /// next step: the deleted session is never resumed, a new one starts.
    func tuneSession(projectID: Int64) async {
        tuningOpen.insert(projectID)
        guard !startingTuning.contains(projectID) else { return }
        startingTuning.insert(projectID)
        defer { startingTuning.remove(projectID) }
        let generation = tuningGeneration[projectID, default: 0]
        tuningState[projectID] = .starting
        let found: TerminalSession?
        do {
            found = try await currentTuningSession(projectID: projectID)
        } catch {
            applyTuning(.failed(TuningChatTexts.startFailed(error.localizedDescription)), retry: .tune,
                        projectID: projectID, generation: generation)
            return
        }
        guard let row = found, !deletingSessionIDs.contains(row.id) else {
            await startTuning(projectID: projectID, generation: generation, retry: .tune)
            return
        }
        // The panel's header and Workchat read the row from the list.
        if session(row.id, projectID: projectID) == nil { await loadSessions(projectID: projectID) }
        guard !deletingSessionIDs.contains(row.id) else {
            await startTuning(projectID: projectID, generation: generation, retry: .tune)
            return
        }
        if terminalCenter?.liveIDs.contains(row.id) == true {
            applyTuning(.running(row.id), projectID: projectID, generation: generation)
            return
        }
        do {
            try await resume(row, placement: .background)
            applyTuning(.running(row.id), projectID: projectID, generation: generation)
        } catch TargetStartError.inProgress {
            // The owner's own open of it is under way: the panel follows the
            // session's live state from here.
            applyTuning(.running(row.id), projectID: projectID, generation: generation)
        } catch {
            applyTuning(.failed(Self.tuningStartMessage(error)), retry: .tune, projectID: projectID, generation: generation)
        }
    }

    /// New Tuning Session: a new session replaces the remembered one, which
    /// stays in the session list like any other.
    func newTuningSession(projectID: Int64) async {
        guard !startingTuning.contains(projectID) else { return }
        startingTuning.insert(projectID)
        defer { startingTuning.remove(projectID) }
        await startTuning(projectID: projectID, generation: tuningGeneration[projectID, default: 0], retry: .newSession)
    }

    /// Try Again: the operation that failed, once more.
    func retryTuning(projectID: Int64) async {
        if tuningRetry[projectID] == .newSession {
            await newTuningSession(projectID: projectID)
        } else {
            await tuneSession(projectID: projectID)
        }
    }

    /// The shown session's process ended: when it ended with
    /// `finish_session` the panel offers only a new session.
    func checkTuningFinished(projectID: Int64, sessionID: Int64) async {
        let finished: Bool
        do {
            finished = try await dbPool.read { try TerminalSessionQueries.isFinished($0, id: sessionID) }
        } catch {
            NSLog("WorkbenchesViewModel: could not read whether tuning session %lld finished: %@",
                  sessionID, error.localizedDescription)
            return
        }
        guard finished, tuningState[projectID] == .running(sessionID),
              terminalCenter?.liveIDs.contains(sessionID) != true else { return }
        tuningState[projectID] = .finished(sessionID)
    }

    /// The tuning Workchat's live steps moved: a `propose_tuning_edit` that
    /// finished since, or the end of a turn (`turnActive` going false, once
    /// per transition: a filing the ~3 s sampling missed before the live
    /// steps cleared), reloads the coach's proposals, so Proposed edits
    /// shows the new card without waiting for the coach's minute tick.
    func tuningFeedChanged(_ live: SessionFeedLive?, sessionID: Int64) {
        guard let live else { return }
        let wasActive = tuningTurnActive.updateValue(live.turnActive, forKey: sessionID)
        let turnEnded = wasActive == true && !live.turnActive
        let steps = [live.current, live.latest].compactMap { $0 } + live.steps
        let filed = Set(steps.filter { $0.completedAt != nil && !$0.id.isEmpty && $0.tool.hasSuffix("propose_tuning_edit") }
            .map(\.id))
        let fresh = filed.subtracting(tuningProposalSteps)
        tuningProposalSteps.formUnion(fresh)
        guard !fresh.isEmpty || turnEnded else { return }
        coach?.refreshProposals()
    }

    /// What a removed workbench takes from Tune: its panel, its key, and any
    /// start still running for it (`tuningGeneration`).
    func tuningWorkbenchRemoved(_ projectID: Int64) {
        tuningGeneration[projectID, default: 0] += 1
        tuningOpen.remove(projectID)
        tuningState[projectID] = nil
        tuningRetry[projectID] = nil
        defaults.removeObject(forKey: tuningSessionKey(projectID))
    }

    /// `retry` is what Try Again runs after a failure: Tune or New Tuning Session.
    private func startTuning(projectID: Int64, generation: Int, retry: TuningRetry) async {
        tuningState[projectID] = .starting
        guard let project = await project(id: projectID) else {
            applyTuning(.failed("Workbench \(projectID) no longer exists."), retry: retry,
                        projectID: projectID, generation: generation)
            return
        }
        do {
            let row = try await startTuningSession(project: project, brief: tuningBrief(project))
            guard tuningGeneration[projectID, default: 0] == generation else { return }
            defaults.set(SavedTuningSession(row).defaultsValue, forKey: tuningSessionKey(projectID))
            applyTuning(.running(row.id), projectID: projectID, generation: generation)
        } catch {
            applyTuning(.failed(Self.tuningStartMessage(error)), retry: retry,
                        projectID: projectID, generation: generation)
        }
    }

    /// Applies a start's or resume's outcome unless the workbench went
    /// meanwhile.
    private func applyTuning(_ state: TuningPanelState, retry: TuningRetry? = nil, projectID: Int64, generation: Int) {
        guard tuningGeneration[projectID, default: 0] == generation else { return }
        tuningState[projectID] = state
        tuningRetry[projectID] = retry
    }

    /// The remembered session when it is that very session (its id and
    /// creation time), still this workbench's, not
    /// deleted or waiting in the Undo batch, and not finished; nil when
    /// there is none. A failed read throws: the remembered id is kept.
    private func currentTuningSession(projectID: Int64) async throws -> TerminalSession? {
        guard let saved = savedTuningSession(projectID: projectID), !deletingSessionIDs.contains(saved.id) else { return nil }
        let row = try await dbPool.read { db -> TerminalSession? in
            guard let row = try TerminalSessionQueries.fetchForWorkbench(db, projectID: projectID)
                .first(where: { SavedTuningSession($0) == saved }),
                  try !TerminalSessionQueries.isFinished(db, id: saved.id) else { return nil }
            return row
        }
        await tuningReadReturned?()
        return row
    }

    /// The brief for the pane's period and agent filter, with the report's
    /// figures when the report answered for them; the per-task costs only
    /// when the coach's figures are for the same period and agent.
    private func tuningBrief(_ project: Workbench) -> String {
        let query = AgentAnalyticsCenter.Query(period: analyticsPeriod[project.id] ?? .week,
                                               agent: analyticsAgent[project.id] ?? .all)
        let figures = TuningPanelInputs.figures(overview: agentAnalytics?.overviews[project.id]?.value,
                                                status: coach?.status(workbench: project.id, matching: query), query: query)
        return TuningSessionBrief.render(.init(
            workbenchID: project.id, workbenchName: project.name, days: query.period.rawValue,
            agentFilter: query.agent.flag.flatMap(AgentKind.init(rawValue:))?.displayName, figures: figures
        ))
    }

    /// The text a failed start shows, as it is: the line the start reported
    /// (`TargetStartError.failed`), the launch's line for a missing agent,
    /// else "Couldn't start the session: <the error>".
    static func tuningStartMessage(_ error: Error) -> String {
        switch error {
        case let TargetStartError.failed(message): message
        case let TargetStartError.agentNotFound(agent): WorkbenchCLIError.agentNotFound(agent).localizedDescription
        default: TuningChatTexts.startFailed(error.localizedDescription)
        }
    }

    /// The tuning session's ask drawer when the tuning panel hosts it: the
    /// panel is open on the session and neither its terminal nor its
    /// Workchat pane is on screen (either would host it there).
    func tuningDrawerAsk(projectID: Int64) -> OwnerAsk? {
        guard tuningOpen.contains(projectID), let sessionID = tuningShownSessionID(projectID: projectID),
              !layout(projectID: projectID).showsSession(sessionID) else { return nil }
        return asks.drawerAsk(projectID: projectID).flatMap { $0.sessionID == sessionID ? $0 : nil }
    }

    /// The tuning session on screen in the Analytics pane's panel: the pane
    /// is on screen with analytics on, its panel is open on the session, and
    /// neither the session's terminal nor its Workchat pane is on screen
    /// (either would host its ask drawer and be its screen there).
    func visibleTuningSessionID(projectID: Int64) -> Int64? {
        let layout = layout(projectID: projectID)
        guard tuningOpen.contains(projectID), layout.visiblePanes.contains(.analytics),
              agentAnalytics?.overviews[projectID]?.value?.enabled == true,
              let id = tuningShownSessionID(projectID: projectID), !layout.showsSession(id) else { return nil }
        return id
    }

    /// The Analytics pane measured whether an ask drawer fits beside it (on
    /// appearing, on a change, and when the session its panel shows
    /// changes): the room of the tuning session shown there, as a session
    /// pane reports its own (`sessionPaneMeasured`).
    func tuningPaneMeasured(projectID: Int64, fits: Bool) {
        guard let id = visibleTuningSessionID(projectID: projectID) else { return }
        sessionPaneMeasured(id, projectID: projectID, fits: fits)
    }

    /// The session the tuning panel shows, whatever its process.
    func tuningShownSessionID(projectID: Int64) -> Int64? {
        switch tuningState[projectID] {
        case let .running(id)?, let .notRunning(id)?, let .finished(id)?: id
        default: nil
        }
    }
}
