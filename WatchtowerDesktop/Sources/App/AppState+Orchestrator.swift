import Foundation
import GRDB
import WatchtowerCore
import WatchtowerInterface

extension AppState {
    /// The project console's feed model for `workbenchID` (#2731 §4.2): its
    /// own journal instance (scoping it must not narrow the Inbox's), its own
    /// action feed for Confirm / Cancel, and the gestures as tower commands.
    /// Nil before the database opens.
    func makeOrchestratorFeed(workbenchID: Int64) -> OrchestratorFeedViewModel? {
        guard let pool = workbenchesViewModel?.dbPool ?? databaseManager?.dbPool else { return nil }
        let journal = WatchmanJournalViewModel(pool: pool, actions: watchmanJournalActions(),
                                               // Corrections on their way: the Inbox journal's store, so a
                                               // reopened console sees a send in flight and never repeats it.
                                               correctionSends: watchmanJournal?.correctionSends)
        let actions = AgentActionFeed(dbPool: pool, cliRunner: ProcessCLIRunner.makeDefault())
        return OrchestratorFeedViewModel(workbenchID: workbenchID, journal: journal, actions: actions,
                                         deps: orchestratorDeps(pool: pool, workbenchID: workbenchID))
    }

    /// The console conversation's engine: the stored conversation, else a
    /// new one through the tower. Nil (with the sentence thrown) when neither works.
    func orchestratorEngine(workbenchID: Int64) async throws -> EmbeddedChatEngine? {
        guard let pool = workbenchesViewModel?.dbPool ?? databaseManager?.dbPool else { return nil }
        let id = try await OrchestratorChatSurface.conversation(pool: pool, writes: chatWrites, workbenchID: workbenchID)
        return embeddedChatCenter.engine(for: OrchestratorChatSurface.spec(workbenchID: workbenchID, conversationID: id))
    }

    /// `coachRunner` stands in for the CLI in tests.
    func orchestratorDeps(
        pool: DatabasePool,
        workbenchID wb: Int64,
        coachRunner: (any CLIRunnerProtocol)? = nil
    ) -> OrchestratorFeedViewModel.Deps {
        let tower = screenTower
        let dbPath = pool.path
        return OrchestratorFeedViewModel.Deps(
            read: { since in
                try await pool.read { db in
                    OrchestratorFeedViewModel.Snapshot(
                        entries: try OrchestratorFeedQueries.feed(db, workbenchID: wb, since: since),
                        now: try OrchestratorFeedQueries.now(db, workbenchID: wb),
                        conversationID: try OrchestratorFeedQueries.conversationID(db, workbenchID: wb))
                }
            },
            undo: { actionID in
                guard let tower else { throw TowerWriteError(TowerText.didntConfirmMac) }
                return try await tower.perform(.orchestratorUndo, key: "orchestrator.undo:\(actionID)") {
                    OrchestratorUndoRequest(requestID: $0, workbenchID: wb, actionID: actionID)
                }
            },
            clear: {
                guard let tower else { throw TowerWriteError(TowerText.didntConfirmMac) }
                let _: OrchestratorDone = try await tower.perform(.orchestratorClear) {
                    OrchestratorClearRequest(requestID: $0, workbenchID: wb)
                }
            },
            refresh: {
                guard let tower else { throw TowerWriteError(TowerText.didntConfirmMac) }
                let _: OrchestratorNowRefreshResult = try await tower.perform(.orchestratorNowRefresh) {
                    OrchestratorNowRefreshRequest(requestID: $0, workbenchID: wb)
                }
            },
            merged: { itemID, anyway in
                guard let tower else { throw TowerWriteError(TowerText.didntConfirmMac) }
                let _: WatchmanMergedResult = try await tower.perform(
                    .watchmanMerged, key: "watchman.merged:\(itemID):\(anyway)") {
                    WatchmanMergedRequest(requestID: $0, item: itemID, anyway: anyway)
                }
            },
            mergeIsSet: {
                // The stored choice, read from the database: no CLI per reread.
                // A failed read keeps the card away rather than flashing it.
                do {
                    return try await pool.read { db in
                        try WatchmanProjectSettingsQueries.rows(db, workbenchID: wb).map { $0.autoMerge != nil } ?? true
                    }
                } catch {
                    NSLog("Orchestrator: reading workbench %lld's merge choice failed: %@", wb, "\(error)")
                    return true
                }
            },
            setupHeld: { [weak self] in
                self?.watchmanCenter?.setup(workbench: wb).holdsFailedSave == true
            },
            coach: { [weak self] id, accept in
                guard let self else { return "The app is not ready." }
                // nil = it landed; only a missing app is a reason of its own.
                return await self.decideCoachProposal(id: id, accept: accept, runner: coachRunner)
            },
            openSession: { [weak self] sessionID in
                guard let workbenches = self?.workbenchesViewModel else { return .unread }
                return await workbenches.revealSessionOnly(projectID: wb, sessionID: sessionID)
            },
            openProjectSetup: { [weak self] in
                self?.workbenchesViewModel?.openProjectSetup(projectID: wb, section: .watchman)
            },
            turnRuns: { [weak self] conversationID in
                guard let conversationID else { return .idle }
                let key = OrchestratorChatSurface.key(workbenchID: wb, conversationID: conversationID)
                if self?.embeddedChatCenter.loaded(key)?.isBusy == true { return .running }
                do {
                    return try ChatTurnLockProbe.isHeld(dbPath: dbPath, conversationID: conversationID) ? .running : .idle
                } catch {
                    NSLog("Orchestrator: probing the turn lock of %lld failed: %@", conversationID, "\(error)")
                    return .unknown // not idle: a reply streamed from the phone is no "cut off" (decision #81)
                }
            },
            backgroundPaused: { [weak self] in self?.backgroundAI.isAllowed == false },
            interrupted: { since in try await Self.interruptedLines(tower: tower, workbenchID: wb, since: since) },
            changeStamp: { try? await pool.writeWithoutTransaction { try OrchestratorFeedQueries.changeStamp($0) } }
        )
    }

    /// What interrupted actions left, by action id, as Go reads it
    /// (`orchestrator.feed` fills `interrupted` through `AfterInterrupted`).
    nonisolated private static func interruptedLines(
        tower: (any TowerSending)?,
        workbenchID wb: Int64,
        since: Date
    ) async throws -> [Int64: String] {
        guard let tower else { throw TowerWriteError(TowerText.didntConfirmMac) }
        let feed: OrchestratorFeed = try await tower.perform(.orchestratorFeed) { _ in
            OrchestratorFeedRequest(workbenchID: wb, since: FeedStamp.rfc3339(seconds: FeedStamp(since).wholeSeconds))
        }
        var lines: [Int64: String] = [:]
        for entry in feed.entries {
            if let action = entry.action { lines[action.actionID] = action.interrupted ?? "" }
        }
        return lines
    }
}
