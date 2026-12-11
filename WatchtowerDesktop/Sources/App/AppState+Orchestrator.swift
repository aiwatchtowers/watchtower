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
        let journal = WatchmanJournalViewModel(pool: pool, actions: watchmanJournalActions())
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

    private func orchestratorDeps(pool: DatabasePool, workbenchID wb: Int64) -> OrchestratorFeedViewModel.Deps {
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
            mergeIsSet: { [weak self] in
                guard let setup = self?.watchmanCenter?.setup(workbench: wb) else { return true }
                await setup.load()
                return !setup.showsCard
            },
            coach: { [weak self] id, accept in
                await self?.decideCoachProposal(id: id, accept: accept) ?? "The app is not ready."
            },
            openSession: { [weak self] sessionID in
                guard let workbenches = self?.workbenchesViewModel,
                      workbenches.terminalSessions[wb]?.contains(where: { $0.id == sessionID }) == true else { return false }
                Task { await workbenches.showSession(id: sessionID) }
                return true
            },
            openProjectSetup: { [weak self] in self?.workbenchesViewModel?.openProjectSetup(projectID: wb) },
            turnRuns: { [weak self] conversationID in
                guard let conversationID else { return false }
                let key = OrchestratorChatSurface.key(workbenchID: wb, conversationID: conversationID)
                if self?.embeddedChatCenter.loaded(key)?.isBusy == true { return true }
                do {
                    return try ChatTurnLockProbe.isHeld(dbPath: dbPath, conversationID: conversationID)
                } catch {
                    NSLog("Orchestrator: probing the turn lock of %lld failed: %@", conversationID, "\(error)")
                    return false
                }
            },
            backgroundPaused: { [weak self] in self?.backgroundAI.isAllowed == false }
        )
    }
}
