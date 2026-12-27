import Foundation
import GRDB
import WatchtowerCore
import WatchtowerInterface

extension AppState {
    /// The one way to the Watchman's journal: the Inbox's Watchman entry
    /// (the project console is gone, #3058). Home's "Journal ›" (nil: every
    /// session), the strip menu's Journal and a goal-less session's Journal ›
    /// (its session: the journal narrows to it) come here. Home's opens it
    /// whole: no session filter and no workbench scope left from before, so
    /// it shows every merge Home counted.
    func openWatchmanJournal(session: Int64?) async {
        if let session {
            watchmanJournal?.filter(session: WatchmanJournalViewModel.SessionFilter(
                id: session, title: Self.journalSessionTitle(session, title: workbenchesViewModel?.sessionTitle(session))))
        } else {
            watchmanJournal?.pick(scope: nil)
        }
        await openInbox(InboxRoute(entry: .watchman))?.value
    }

    /// Decide on a blocked task: the journal at `item`'s night and session, or whole when the item is gone.
    func openWatchmanJournal(item: Int64) async {
        var found: WatchmanItem?
        var failure: String?
        do {
            found = try await watchmanCenter?.readItem?(item)
        } catch {
            NSLog("AppState: reading Watchman item %lld: %@", item, error.localizedDescription)
            failure = WatchmanJournalCopy.questionUnreadable(error.localizedDescription)
        }
        await openWatchmanJournal(session: found.flatMap { $0.sessionID > 0 ? $0.sessionID : nil })
        if let found { watchmanJournal?.show(night: found) }
        watchmanJournal?.opened(failure: failure)
    }

    /// The scope menu's name of a session's journal: its title, else "Session N".
    static func journalSessionTitle(_ id: Int64, title: String?) -> String {
        if let title, !title.isEmpty { return title }
        return "Session \(id)"
    }

    /// The arm sheet's session titles and its instruction pre-fill, read
    /// from `watchman_instructions` before each sheet (tuning spec D7), and
    /// the goal's (#2707) with its compare-and-set Save (#2727 §6); the rows
    /// of Project setup (#2730); the strip menu's Journal; and the arming,
    /// followed in the database from here on (spec 2026-12-09-watchman-mode §4).
    func wireWatchmanSheets(dbPool: DatabasePool) {
        watchmanCenter?.observeArming(pool: dbPool)
        // The Watchman goal chat takes files through chat.sock (#3001).
        embeddedChats.chatClient = { [weak self] in self?.chatClient }
        watchmanCenter?.openJournal = { [weak self] session in
            Task { await self?.openWatchmanJournal(session: session) }
        }
        watchmanCenter?.openJournalItem = { [weak self] item in
            Task { await self?.openWatchmanJournal(item: item) }
        }
        wireWatchmanSessionView(dbPool: dbPool)
        watchmanCenter?.sessionTitle = { [weak self] in self?.workbenchesViewModel?.sessionTitle($0) }
        watchmanCenter?.readInstruction = { scope in
            try await dbPool.read { try WatchmanInstructionQueries.text($0, scope: scope) }
        }
        watchmanCenter?.readGoalSnapshot = { scope, shown in
            try await dbPool.read { try WatchmanGoalQueries.snapshot($0, scope: scope, shown: shown) }
        }
        watchmanCenter?.readTrayStandings = { try await dbPool.read(WatchmanGoalQueries.trayStandings) }
        wireWatchmanProjectLinks()
        watchmanCenter?.readGoal = { workbench in
            try await dbPool.read { try WatchmanInstructionQueries.workbenchText($0, workbenchID: workbench) }
        }
        watchmanCenter?.readProjectRows = { workbench in
            try await dbPool.read { try WatchmanProjectSettingsQueries.rows($0, workbenchID: workbench) }
        }
        watchmanCenter?.writeGoal = { save in
            try await dbPool.write { db in
                try WatchmanInstructionQueries.saveWorkbenchText(
                    db, workbenchID: save.workbench, loaded: save.loaded, text: save.text, now: Date()
                )
            }
        }
    }

    /// The morning journal, with its courier of the corrections no session has had (a phone's Correct…, which the
    /// tower only stores, #2732 F1) running from launch, so a phone correction reaches its session while the journal
    /// is off screen.
    func makeWatchmanJournal(pool: DatabasePool) -> WatchmanJournalViewModel {
        let journal = WatchmanJournalViewModel(pool: pool, actions: watchmanJournalActions())
        journal.blocks = watchmanCenter?.blocks
        journal.readStopQuestions = { [weak watchmanCenter] in await watchmanCenter?.stopQuestions($0) }
        journal.startCourier()
        return journal
    }

    /// What a session's Watchman view reads and reaches: the goal and its
    /// decisions, the chat (one per goal), the shared journal's OK and
    /// Correct…. An approval in the chat is decided by the daemon
    /// (`ActionStripViewModel.decide`), never by a CLI child.
    private func wireWatchmanSessionView(dbPool: DatabasePool) {
        watchmanCenter?.readPanel = { session in
            try await dbPool.read { try WatchmanSessionSnapshot.read($0, session: session) }
        }
        watchmanCenter?.readItem = { id in
            try await dbPool.read { try WatchmanJournalQueries.items($0, ids: [id]).first }
        }
        watchmanCenter?.journal = { [weak self] in self?.watchmanJournal }
        let writes = chatWrites
        let policy = managedPolicy
        watchmanCenter?.chats = WatchmanChats(
            find: { try await WatchmanChatSurface.conversation(target: $0, dbPool: dbPool, writes: writes) },
            make: { [center = embeddedChatCenter, remember = embeddedChats.rememberCenter, weak self] target, conversation in
                WatchmanChat(targetID: target, conversationID: conversation, dbPool: dbPool, center: center,
                             writes: writes,
                             providerAllowed: { policy.policy.providerAllowed($0) },
                             decide: { [weak self] decision, id in
                                 guard let inbox = self?.actionStripViewModel else { return TowerText.daemonDown }
                                 return await inbox.decide(decision, id)
                             },
                             remember: remember)
            })
    }

    /// What the morning journal's Correct… and Open session reach (spec
    /// §10, D26): the shared `SessionLineDelivery` (PROJ-12) for a live
    /// session, the target's start path for a new one — in the owner's
    /// name, so never armed — and the Workbench page. `write` is the
    /// journal's own (its database init replaces it); Undo is Go's
    /// `watchman.undo_relevance` over the screens' tower (`watchmanUndo`);
    /// a merge card's buttons are `watchman.merged` over it (`watchmanMerged`).
    func watchmanJournalActions() -> WatchmanJournalViewModel.Actions {
        WatchmanJournalViewModel.Actions(
            write: { _ in false },
            undo: Self.watchmanUndo(tower: screenTower) { [weak self] workbenchID, targetIDs in
                self?.workbenchesViewModel?.reportOwnerWrites(workbenchID: workbenchID, targetIDs: targetIDs)
            },
            isLive: { [weak self] in self?.sessionLineDelivery?.isLive($0) ?? false },
            deliver: { [weak self] line, itemID, sessionID, onHeld in
                guard let delivery = self?.sessionLineDelivery else { return .noSession }
                return await Self.correctionLine(line, itemID: itemID, sessionID: sessionID, delivery: delivery,
                                                 onHeld: onHeld)
            },
            startSession: { [weak self] item, line in
                guard let workbenches = self?.workbenchesViewModel else {
                    throw WatchmanCorrectionError(reason: WatchmanJournalViewModel.workbenchesNotLoaded)
                }
                return try await Self.startCorrectionSession(workbenches, item: item, line: line)
            },
            open: { [weak self] in self?.navigateToWorkbench($0) },
            startAgain: { [weak self] item in
                guard let workbenches = self?.workbenchesViewModel else { return WatchmanJournalViewModel.workbenchesNotLoaded }
                self?.selectedDestination = .workbench
                return await workbenches.tryWorkOn(targetID: item.targetID, targetText: nil, projectID: item.workbenchID)
            },
            settled: { [weak self] in self?.sessionLineDelivery?.hostRunsSettled ?? false },
            typingDevices: {
                let phones = try await MobileHubCLI(runner: ProcessCLIRunner.makeDefault()).phones()
                return Set(phones.filter(\.typingAllowed).map(\.deviceID))
            },
            courierDeliver: { [weak self] line, itemID, sessionID, mayType, onHeld in
                guard let self, let delivery = sessionLineDelivery,
                      let control = workbenchesViewModel?.sessionControl else { return .delivered(.noSession) }
                return await Self.courierLine(line, itemID: itemID, sessionID: sessionID, delivery: delivery,
                                              control: control, center: terminalCenter, mayType: mayType, onHeld: onHeld)
            },
            sessionRun: { [weak self] in self?.sessionLineDelivery?.run($0) },
            lookFirst: { [weak self] in self?.sessionLineDelivery?.lookFirst($0) },
            merged: Self.watchmanMerged(tower: screenTower)
        )
    }

    /// A merge card's I merged it / Check again / Settle anyway (#3058): Go's
    /// `watchman.merged` over the screens' tower, as the project console sent it.
    static func watchmanMerged(tower: (any TowerSending)?) -> @Sendable (Int64, Bool) async throws -> Void {
        { itemID, anyway in
            guard let tower else { throw TowerWriteError(TowerText.didntConfirmMac) }
            let _: WatchmanMergedResult = try await tower.perform(
                .watchmanMerged, key: "watchman.merged:\(itemID):\(anyway)"
            ) { WatchmanMergedRequest(requestID: $0, item: itemID, anyway: anyway) }
        }
    }

    /// The journal's own line (Correct…, Retry), PROJ-12's delivery. One cut off mid-way may or may not be in the
    /// prompt, so it is `.unknown`, as the courier's (`courierLine`); a held line's later try the same.
    static func correctionLine(
        _ line: String,
        itemID: Int64,
        sessionID: Int64,
        delivery: SessionLineDelivery,
        onHeld: @escaping (SessionLineDelivery.HeldEvent) -> Void
    ) async -> SessionLineDelivery.Delivery {
        let key = SessionLineDelivery.LineKey.watchmanCorrection(itemID)
        let sent = await delivery.deliverLine(line, key: key, sessionID: sessionID) { [weak delivery] event in
            let cutOff = event == .tried(.typed) && delivery?.wasCutOff(key) == true
            onHeld(cutOff ? .tried(.unknown) : event)
        }
        return sent == .typed && delivery.wasCutOff(key) ? .unknown : sent
    }

    /// The courier's line (#2732): PROJ-12's delivery with bracketed paste only (never the clipboard), behind
    /// PROJ-16's condition (2) as a phone's line (`SessionControl.phoneLineGate`, by the agent of the session's row
    /// in `center`, which a launch reattach fills even for a workbench never opened; none = the strict check). A held or
    /// queued line leaves the session's queue: the courier's next sweep tries it again, after it reads the phone's
    /// grant again. `mayType` reads that grant once more after the session's first state read, so a grant revoked
    /// during it types nothing (#2811). The window left is the state re-read after the grant read — for a hosted
    /// session that waits for the host's list reply (`SessionHostClient.replyTimeout`, 2 s) — plus the hosted
    /// handoff before the paste (accepted: reading the grant again would reopen the prompt window). A line cut off
    /// mid-way is `.cutOff`, never sent (#2732 S2). `onHeld` hears how a Return the host held ended.
    static func courierLine(
        _ line: String,
        itemID: Int64,
        sessionID: Int64,
        delivery: SessionLineDelivery,
        control: SessionControl,
        center: TerminalCenter,
        mayType: @escaping SessionLineDelivery.FreshCheck,
        onHeld: @escaping (SessionLineDelivery.HeldEvent) -> Void
    ) async -> WatchmanJournalViewModel.CourierOutcome {
        let key = SessionLineDelivery.LineKey.input("watchman-correction:\(itemID)")
        let agent: @MainActor () -> AgentKind? = { [weak center] in center?.agent(of: sessionID) }
        let sent = await delivery.deliverLine(line, key: key, sessionID: sessionID, gate: control.phoneLineGate(agent: agent),
                                              freshCheck: mayType, copyingWithoutPaste: false,
                                              returnCheck: { [weak control] in control?.mayReturn($0) ?? false },
                                              onHeldEvent: onHeld)
        if sent == .held || sent == .queued { delivery.dropHeld(sessionID: sessionID) { $0 == key } }
        return sent == .typed && delivery.wasCutOff(key) ? .cutOff : .delivered(sent)
    }

    /// The journal's Undo: one press per item (`watchman.undo_relevance:<id>`,
    /// so a press re-sent after a lost answer keeps its request_id and is
    /// answered from the ledger). When it applied, the task and the parents
    /// the rollup moved are `report`ed as the owner's writes on the item's
    /// workbench. Nil `tower` (a test run) fails with the daemon's sentence.
    static func watchmanUndo(
        tower: (any TowerSending)?,
        report: @escaping @MainActor @Sendable (_ workbenchID: Int64, _ targetIDs: [Int64]) -> Void
    ) -> @Sendable (WatchmanItem) async throws -> Bool {
        { item in
            guard let tower else { throw TowerWriteError(TowerText.daemonDown) }
            let result: UndoRelevanceResult = try await tower.perform(
                .watchmanUndoRelevance, key: "watchman.undo_relevance:\(item.id)"
            ) { ScreenIDRequest(requestID: $0, id: item.id) }
            if result.applied {
                await report(item.workbenchID, [item.targetID] + result.rolledUp.sorted())
            }
            return result.applied
        }
    }

    /// A new session with the correction as its first instruction: on the
    /// item's target (Work on it's start path, always a new session), else
    /// in its workbench. Both start in the background with a checked launch:
    /// a launch that did not run throws (Not sent, Retry). Open session shows it.
    private static func startCorrectionSession(
        _ workbenches: WorkbenchesViewModel, item: WatchmanItem, line: String
    ) async throws -> Int64 {
        do {
            if item.targetID > 0 {
                return try await workbenches.startForTarget(
                    targetID: item.targetID, prompt: line, mode: .new, placement: .background).id
            }
            return try await workbenches.startInBackground(
                projectID: item.workbenchID, title: TerminalSessionNaming.provisional(now: Date()), prompt: line).id
        } catch let error as WorkbenchesViewModel.TargetStartError {
            throw WatchmanCorrectionError(reason: WatchmanJournalViewModel.startFailure(error, targetID: item.targetID))
        }
    }

    /// Where the center's Project links go: Project setup at Watchman.
    func wireWatchmanProjectLinks() {
        watchmanCenter?.openProjectSettings = { [weak self] in self?.openWatchmanProjectSetup(workbench: $0) }
    }

    /// `WatchmanCenter.openProjectSettings`: the session view's `Project ›`,
    /// the arm sheet's project-settings button and its leave-for-settings path.
    /// Project setup opens over the workbench at its Watchman section; the
    /// panes behind it stay as they were (the project console is gone, #3058).
    func openWatchmanProjectSetup(workbench: Int64) {
        guard let vm = workbenchesViewModel else { return }
        vm.selectedWorkbenchID = workbench
        // The latest click wins: a session switch still pending here must not
        // land later, close the sheet and put its session on screen.
        vm.beginSwitch(projectID: workbench)
        vm.openProjectSetup(projectID: workbench, section: .watchman)
        selectedDestination = .workbench
    }

}
