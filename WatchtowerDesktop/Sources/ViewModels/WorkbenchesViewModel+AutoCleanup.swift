import Foundation
import WatchtowerCore

/// Every delete cleans up (board #1716, spec
/// 2026-11-10-auto-cleanup-on-session-delete §1, §3, §4; PROJ-17/18
/// amended). When the Undo window ends, a deleted workbench row is marked
/// (`delete_requested_at`, `commitPendingDeletes`) and queued here: per
/// workbench, one background cleanup at a time in request order, through
/// `SessionCleanupCenter.applyInBackground` — the `workbench cleanup
/// --apply` with no `--item` — sharing the workbench's slot with the Clean
/// Up screen and the placed sessions' cleanup (each waits for it, none is
/// refused). Different workbenches run in parallel.
///
/// The outcome (`SessionAutoCleanupOutcome.evaluate`) decides the row:
/// clean → the row is deleted (its cascades as before) and a quiet notice
/// shows; not fully cleaned → the row stays, marked, in the finished group
/// until the owner picks **Clean Up Again**, **Delete Anyway**, **Show in
/// Clean Up** or resumes it. A quit stops the queue (the rows keep their
/// mark and the next launch queues them again, once).
extension WorkbenchesViewModel {
    /// How long the clean notice shows (spec §3).
    nonisolated static let cleanupNoticeDuration: Duration = .seconds(6)

    /// Whether row `id` may start a Resume, Delete Anyway or Clean Up
    /// Again: not while its background cleanup is queued or runs (spec §4),
    /// nor while a Delete Anyway or a Resume of it is in flight. A Resume
    /// of a row only other Resumes hold joins them instead
    /// (`clearDeleteRequestForResume`).
    func canResume(_ id: Int64) -> Bool {
        !closedForCleanup.contains(id) && !autoCleanupBusy.contains(id)
    }

    /// Whether a Not fully cleaned row's action may start now: it is marked,
    /// not queued, not in another transition, and no cleanup apply (the
    /// Clean Up screen's, a background one) runs on it.
    func markedRowIsFree(_ id: Int64) -> Bool {
        notFullyCleaned[id] != nil && canResume(id) && !cleaningUpSessions.contains(id)
            && sessionCleanup?.isApplyingInBackground(sessionID: id) != true
            && sessionCleanup?.cleanupPhase(for: .session(id)) != .applying
    }

    /// The rows of workbench `projectID` whose background cleanup is queued
    /// or running (the panel header's "Cleaning up N sessions…").
    func autoCleanupCount(projectID: Int64) -> Int {
        autoCleanupQueue[projectID]?.count ?? 0
    }

    /// Queues `entries`' rows (marked already) for their background cleanup.
    func enqueueAutoCleanup(_ entries: [PendingSessionDeletes.Entry]) {
        for entry in entries {
            guard let workbenchID = entry.workbenchID else { continue }
            enqueueAutoCleanup(sessionID: entry.sessionID, workbenchID: workbenchID, title: entry.title)
        }
    }

    private func enqueueAutoCleanup(sessionID: Int64, workbenchID: Int64, title: String) {
        guard !closedForCleanup.contains(sessionID) else { return }
        autoCleanupTitles[sessionID] = title
        autoCleanupQueue[workbenchID, default: []].append(sessionID)
        startAutoCleanupWorker(workbenchID: workbenchID)
    }

    /// Launch (spec §4): every row still marked deleted whose terminal is
    /// not live — the app quit inside the Undo window or during a cleanup —
    /// is queued again, once per launch (a row that fails again shows Not
    /// fully cleaned; no retry loop). Runs after the session host's
    /// reattach, so a row whose run survived is seen live and left alone. A
    /// failed read counts as not run: the next `reload` tries again, so the
    /// deleting rows are not hidden for the whole launch.
    func requeueDeletingRowsAtLaunch() async {
        guard !requeuedAtLaunch, !launchRequeueRunning else { return }
        launchRequeueRunning = true
        defer { launchRequeueRunning = false }
        await requeueDeletingRows()
    }

    /// The launch re-queue's body without its once-per-launch guard, also
    /// run when the hub's control connection comes back after a drop: a hub
    /// that stopped between marking a phone close and deciding it left the
    /// row marked and hidden (phone session close spec §5.3, §6). A row the
    /// view model already knows — queued, running, Not fully cleaned, in
    /// the Undo batch or waiting for its terminal to end — is skipped, so a
    /// row is queued once. Each row's mark is read by id and remembered
    /// (`requeuedMarks`): a row the hub has deleted or kept meanwhile is
    /// not queued, and a queued one is re-checked before its cleanup starts.
    /// `checkingHost` (the reconnect's pass, agent bus #2965): a row the
    /// session host still runs, unseen by this Desktop — a commit whose stop
    /// could not reach the host — is asked about and left marked, not
    /// queued; a host that cannot be asked leaves it too. The launch's pass
    /// does not ask: its reattach already adopted or stopped every run.
    func requeueDeletingRows(checkingHost: Bool = false) async {
        await hostReattach?.value
        let rows: [TerminalSession]
        do {
            rows = try await deletingRowsRead()
        } catch {
            launchRequeueFailed = true
            NSLog("WorkbenchesViewModel: reading the sessions left to clean up failed: %@", error.localizedDescription)
            return
        }
        requeuedAtLaunch = true
        launchRequeueFailed = false
        for row in rows {
            guard let workbenchID = row.projectID, !knowsDeletingRow(row.id) else { continue }
            let state: (exists: Bool, mark: String?)
            do {
                state = try await deleteMarkRead(row.id)
            } catch {
                // Not queued: it stays marked until the next launch or reconnect.
                NSLog("WorkbenchesViewModel: reading session %lld's delete mark failed: %@", row.id, error.localizedDescription)
                continue
            }
            // Gone, or unmarked again: the hub decided it. Known meanwhile: another pass queued it.
            guard state.exists, let mark = state.mark, !knowsDeletingRow(row.id) else { continue }
            if checkingHost, terminalCenter?.liveIDs.contains(row.id) != true,
               await terminalCenter?.hasLiveHostRuns(of: row.id) == true {
                // Not queued beside a live run: the next launch or reconnect decides it.
                NSLog("WorkbenchesViewModel: session %lld is marked deleted but still runs in the session host; "
                      + "its cleanup waits", row.id)
                continue
            }
            // From here to the queueing nothing suspends: an overlapping pass
            // that queued the row during the host check owns it (and its mark).
            guard !knowsDeletingRow(row.id) else { continue }
            requeuedMarks[row.id] = mark
            // Read after the awaits: a terminal that ended meanwhile is cleaned up now.
            if terminalCenter?.liveIDs.contains(row.id) == true {
                // Its terminal ends later: then it is cleaned up
                // (`deletedRowExited`).
                deletingLiveAtLaunch[row.id] = .init(sessionID: row.id, workbenchID: workbenchID, title: row.title)
            } else {
                enqueueAutoCleanup(sessionID: row.id, workbenchID: workbenchID, title: row.title)
            }
        }
    }

    /// Whether this view model already owns row `id`'s delete: in the Undo
    /// batch or its write, queued, running, Not fully cleaned, or waiting
    /// for its terminal to end.
    func knowsDeletingRow(_ id: Int64) -> Bool {
        closedForCleanup.contains(id) || cleaningAgain.contains(id) || notFullyCleaned[id] != nil
            || deletingLiveAtLaunch[id] != nil || deletingSessionIDs.contains(id)
    }

    /// Whether this Desktop's own cleanup of row `id` is queued, running or
    /// Not fully cleaned (not counting a delete still in its write).
    func ownsDeletingRow(_ id: Int64) -> Bool {
        closedForCleanup.contains(id) || cleaningAgain.contains(id) || notFullyCleaned[id] != nil
            || autoCleanupRunning.values.contains(id) || deletingLiveAtLaunch[id] != nil
    }

    /// Whether a queued row is still this Desktop's to clean.
    private enum RowCheck {
        case ours
        /// The hub closed, deleted or kept it, or somebody marked it anew.
        case decidedElsewhere
        /// Its mark could not be read, and why: nothing is known.
        case unreadable(String)
    }

    /// Checks row `id` against the hub's decision: its close event, and
    /// `mark` (the delete mark it was queued with; nil = only the event
    /// counts). The event is looked at again after the read, so nothing
    /// suspends between it and the answer.
    private func checkRow(_ id: Int64, mark: String?) async -> RowCheck {
        guard !closedWhileCleaning.contains(id) else { return .decidedElsewhere }
        guard let mark else { return .ours }
        do {
            let state = try await deleteMarkRead(id)
            let held = state.exists && state.mark == mark && !closedWhileCleaning.contains(id)
            return held ? .ours : .decidedElsewhere
        } catch {
            NSLog("WorkbenchesViewModel: re-reading session %lld's delete mark failed: %@", id, error.localizedDescription)
            return closedWhileCleaning.contains(id) ? .decidedElsewhere : .unreadable(error.localizedDescription)
        }
    }

    /// Ends row `id`'s job after a `check` that did not find it `ours`: it
    /// leaves the queue silently (`dropRequeued`), except an unreadable row
    /// with a `mark`, which shows it. Only a row the owner started with Stop
    /// and Clean Up has one: a row re-queued at launch or reconnect stays
    /// marked in the database until the next one.
    private func endRow(_ id: Int64, after check: RowCheck, mark: ((String) -> NotFullyCleanedMark)?) {
        closedWhileCleaning.remove(id)
        dropRequeued(id)
        if case let .unreadable(error) = check, let mark { notFullyCleaned[id] = mark(error) }
    }

    /// A re-queued row the hub decided (deleted or kept) leaves the queue
    /// silently: nothing runs, nothing is deleted, nothing shows.
    private func dropRequeued(_ id: Int64) {
        autoCleanupTitles[id] = nil
        autoCleanupStopKeys[id] = nil
        requeuedMarks[id] = nil
        cleaningAgain.remove(id)
        cleaningAfterStop.remove(id)
    }

    /// A row still marked deleted whose terminal was live at launch ended:
    /// it is queued for its cleanup now. True when it was such a row.
    @discardableResult
    func deletedRowExited(_ id: Int64) -> Bool {
        guard let entry = deletingLiveAtLaunch.removeValue(forKey: id), let workbenchID = entry.workbenchID else {
            return false
        }
        enqueueAutoCleanup(sessionID: id, workbenchID: workbenchID, title: entry.title)
        return true
    }

    /// **Clean Up Again** on a Not fully cleaned row: the same background
    /// cleanup; on a clean outcome the row goes, else it is marked anew.
    /// The row stays in the finished group meanwhile, reading "Cleaning
    /// up…" with its actions off (spec §7).
    func cleanUpAgain(_ id: Int64) {
        guard markedRowIsFree(id), let row = notFullyCleanedRow(id), let workbenchID = row.projectID else { return }
        queueAgain(row, workbenchID: workbenchID)
    }

    /// Queues Not fully cleaned `row`, which the caller found free.
    func queueAgain(_ row: TerminalSession, workbenchID: Int64) {
        notFullyCleaned[row.id] = nil
        cleaningAgain.insert(row.id)
        enqueueAutoCleanup(sessionID: row.id, workbenchID: workbenchID, title: row.title)
    }

    /// Opening a Not fully cleaned row: its report, with the Cleanup
    /// section the apply stored (spec §3). It never starts the session.
    func openNotFullyCleaned(_ id: Int64, projectID: Int64) {
        guard notFullyCleanedRow(id) != nil else { return }
        beginSwitch(projectID: projectID)
        var updated = layout(projectID: projectID)
        updated.show(.sessionReport(id))
        setLayout(updated, projectID: projectID, asking: .sessionReport(id))
    }

    /// A row out of the session lists that keeps its pane in the layout:
    /// queued or running its background cleanup, or Not fully cleaned.
    func keepsPaneWhileCleaning(_ id: Int64, projectID: Int64) -> Bool {
        closedForCleanup.contains(id) || cleaningAgain.contains(id)
            || notFullyCleanedSession(id, projectID: projectID) != nil
    }

    /// Workbench `projectID`'s Not fully cleaned row `id`, if listed: the
    /// report finds it there, since the session lists leave it out.
    func notFullyCleanedSession(_ id: Int64, projectID: Int64) -> TerminalSession? {
        notFullyCleanedRows[projectID]?.first { $0.id == id }
    }

    /// **Delete Anyway** on a Not fully cleaned row: the row is deleted now
    /// (its cascades as before); what the cleanup kept stays on disk, where
    /// a Clean Up screen sweep still lists it.
    func deleteAnyway(_ id: Int64) async {
        guard markedRowIsFree(id), let row = notFullyCleanedRow(id), let workbenchID = row.projectID else { return }
        // Resume and Clean Up Again refuse the row until the DELETE ended.
        autoCleanupBusy.insert(id)
        defer { autoCleanupBusy.remove(id) }
        do {
            try await startSessionDeletes([id]).value
        } catch {
            setSessionError("Could not delete the session: \(error.localizedDescription)", projectID: workbenchID)
            return
        }
        clearMark(id, workbenchID: workbenchID)
        await asks.load(projectID: workbenchID)
    }

    /// **Show in Clean Up** on a Not fully cleaned row: the Clean Up screen
    /// on that session's scope.
    @discardableResult
    func showInCleanUp(_ id: Int64) -> Task<Void, Never>? {
        guard let workbenchID = notFullyCleanedRow(id)?.projectID else { return nil }
        return openCleanupScreen(projectID: workbenchID, sessionID: id)
    }

    /// Throws `.cleaningUp` when row `id` may not be resumed now: its
    /// background cleanup is queued or runs. A resume joining one that is
    /// clearing the row's delete request is let through while the row is
    /// not queued again. Writes nothing: a resume checks it first, before
    /// its other refusals, and clears the request only after them.
    func refuseResumeWhileCleaningUp(_ id: Int64) throws {
        let joinsAResume = resumesClearing[id, default: 0] > 0
        let allowed = joinsAResume ? !closedForCleanup.contains(id) : canResume(id)
        guard allowed else { throw TargetStartError.cleaningUp }
    }

    /// Resume of a Not fully cleaned row (spec §4): its `delete_requested_at`
    /// is cleared in a write of its own before the session starts, so it is
    /// an ordinary finished session again. The row is marked busy before
    /// the write — Clean Up Again and Delete Anyway refuse it until the mark
    /// is gone — and checked again after it. Throws `.cleaningUp` while the
    /// row is queued or a Delete Anyway holds it, `.failed` when the write
    /// failed (reported on the page), `.closingElsewhere` when the row
    /// carries a mark that is none of this Desktop's (the hub's phone close)
    /// or the hub marked it between the read and the clear. The clear holds
    /// only for the mark read just before it; an unmarked row is not written.
    ///
    /// A Resume of a row that other Resumes are clearing joins them (a fast
    /// A → B → A switch; the writes are the same idempotent UPDATE) instead
    /// of being refused as a transition. A queued row is refused before any
    /// write, joining or not, so its delete request is never cleared by a
    /// Resume that started after it was queued. The row stays busy until
    /// the last joined Resume is past its write.
    func clearDeleteRequestForResume(_ session: TerminalSession) async throws {
        let id = session.id
        // The fresh read comes first; the synchronous refusal and the busy
        // mark follow it with no await between them, so a Clean Up Again
        // that ran during the read is seen, and one that comes later is
        // refused by the busy mark.
        let state = try await readMarkForResume(session)
        try refuseResumeWhileCleaningUp(id)
        // Marked, and none of this Desktop's own: the hub marked it and has
        // not decided. A row still in the Undo window has no mark of this
        // Desktop's, so a mark on it is the hub's; one whose delete write is
        // in flight may carry either, and waits as being cleaned up (codex
        // P2-4: a Resume never clears a mark it cannot tell is its own). A
        // row that is gone passes: the open's own read reports it
        // (`.closedElsewhere`).
        if state.exists, state.mark != nil, !ownsDeletingRow(id) {
            throw committingDeletes.contains(id) ? TargetStartError.cleaningUp : TargetStartError.closingElsewhere
        }
        autoCleanupBusy.insert(id)
        resumesClearing[id, default: 0] += 1
        defer {
            let left = resumesClearing[id, default: 1] - 1
            resumesClearing[id] = left > 0 ? left : nil
            if left <= 0 { autoCleanupBusy.remove(id) }
        }
        // Nothing to clear on an unmarked or a gone row; on a marked one the
        // clear holds only for the value read.
        if state.exists, let mark = state.mark {
            let cleared: Bool
            do {
                cleared = try await clearDeleteRequestWrite(id, mark)
            } catch {
                let message = "Could not reopen the session: \(error.localizedDescription)"
                setSessionError(message, projectID: session.projectID)
                throw TargetStartError.failed(message)
            }
            // Not cleared: a Resume that joined this one cleared it first, or
            // the hub marked the row anew since the read — then it stays.
            if !cleared {
                let after = try await readMarkForResume(session)
                if after.exists, after.mark != nil { throw TargetStartError.closingElsewhere }
            }
        }
        if notFullyCleaned[session.id] != nil, let workbenchID = session.projectID {
            clearMark(session.id, workbenchID: workbenchID)
        }
        guard !closedForCleanup.contains(session.id) else { throw TargetStartError.cleaningUp }
    }

    /// A fresh read of row `session`'s mark (never the lists': they are as
    /// old as the last reload). A failed read is reported on the page.
    private func readMarkForResume(_ session: TerminalSession) async throws -> (exists: Bool, mark: String?) {
        do {
            return try await deleteMarkRead(session.id)
        } catch {
            let message = "Could not reopen the session: \(error.localizedDescription)"
            setSessionError(message, projectID: session.projectID)
            throw TargetStartError.failed(message)
        }
    }

    /// The hub deleted row `id` (a phone closed the session, `session_closed`):
    /// it leaves the panel, the switchers and the layout at once, and a
    /// terminal view showing it closes — no cleanup (the hub did it), no
    /// notice. A hidden window gets it at the next `reload`.
    func dropClosedElsewhere(_ id: Int64) {
        for projectID in Array(terminalSessions.keys) {
            guard let session = terminalSessions[projectID]?.first(where: { $0.id == id }) else { continue }
            movePanelCursorOff(session)
            terminalSessions[projectID]?.removeAll { $0.id == id }
            forgetInLayout(id, projectID: projectID)
        }
        for projectID in Array(notFullyCleanedRows.keys) { notFullyCleanedRows[projectID]?.removeAll { $0.id == id } }
        standaloneSessions.removeAll { $0.id == id }
        if selectedStandaloneID == id { selectedStandaloneID = nil }
        goToSessions.removeAll { $0.id == id }
        notFullyCleaned[id] = nil
        cleaningAgain.remove(id)
        cleaningAfterStop.remove(id)
        requeuedMarks[id] = nil
        deletingLiveAtLaunch[id] = nil
        forgetCleanupJob(id)
        forgetProcessState(id)
        titleAttempts[id] = nil
        notYetTitledStreak[id] = nil
        Task { [weak self] in await self?.terminalCenter?.close(sessionID: id) }
    }

    /// A background cleanup of row `id` the hub's close made pointless: one
    /// still waiting leaves the queue, one running ends without finishing
    /// the row (`closedWhileCleaning`).
    private func forgetCleanupJob(_ id: Int64) {
        autoCleanupTitles[id] = nil
        autoCleanupStopKeys[id] = nil
        if autoCleanupRunning.values.contains(id) {
            closedWhileCleaning.insert(id)
            return
        }
        for workbenchID in Array(autoCleanupQueue.keys) {
            autoCleanupQueue[workbenchID]?.removeAll { $0 == id }
            if autoCleanupQueue[workbenchID]?.isEmpty == true { autoCleanupQueue[workbenchID] = nil }
        }
    }

    /// The quit (`QuitCoordinator`): no background cleanup starts any more,
    /// and a running one's process group gets SIGTERM, then SIGKILL after
    /// 5 s; the rows keep `delete_requested_at` for the next launch. A
    /// listing of Stop and Clean Up… ends the same way, its open sheet
    /// closes, and confirmed keys are dropped.
    func stopAutoCleanupForQuit() async {
        autoCleanupStopped = true
        cancelStop()
        autoCleanupStopKeys = [:]
        await sessionCleanup?.stopBackgroundApplies()
    }

    /// Returns once every workbench's queue worker has ended, a worker
    /// started while it waited included. Only tests call it.
    func autoCleanupIdle() async {
        while let worker = autoCleanupWorkers.values.first {
            await worker.value
        }
    }

    /// A workbench gone: its queued rows went with it; a run that has
    /// started ends on its own.
    func discardAutoCleanup(workbenchID: Int64) {
        let running = autoCleanupRunning[workbenchID]
        for id in autoCleanupQueue[workbenchID] ?? [] where id != running {
            autoCleanupTitles[id] = nil
            autoCleanupStopKeys[id] = nil
            cleaningAfterStop.remove(id)
        }
        autoCleanupQueue[workbenchID] = running.map { [$0] }
        notFullyCleanedRows[workbenchID] = nil
    }

    /// Reads workbench `projectID`'s Not fully cleaned rows: the deleting
    /// rows with a mark and no cleanup queued, and the ones Clean Up Again
    /// runs on. A failed read is logged and keeps the last list.
    func loadNotFullyCleaned(projectID: Int64) async {
        do {
            let rows = try await dbPool.read { try TerminalSessionQueries.fetchDeleting($0, projectID: projectID) }
            let queued = closedForCleanup
            notFullyCleanedRows[projectID] = rows.filter {
                cleaningAgain.contains($0.id) || (notFullyCleaned[$0.id] != nil && !queued.contains($0.id))
            }
        } catch {
            NSLog("WorkbenchesViewModel: reading workbench %lld's sessions not fully cleaned failed: %@",
                  projectID, error.localizedDescription)
        }
    }

    // MARK: The queue

    private func startAutoCleanupWorker(workbenchID: Int64) {
        guard autoCleanupWorkers[workbenchID] == nil, !autoCleanupStopped else { return }
        autoCleanupWorkers[workbenchID] = Task { [weak self] in
            await self?.runAutoCleanupQueue(workbenchID: workbenchID)
        }
    }

    private func runAutoCleanupQueue(workbenchID: Int64) async {
        while !autoCleanupStopped, let id = autoCleanupQueue[workbenchID]?.first {
            autoCleanupRunning[workbenchID] = id
            await cleanUpDeleted(id, workbenchID: workbenchID)
            autoCleanupRunning[workbenchID] = nil
            guard !autoCleanupStopped else { break }
            autoCleanupQueue[workbenchID]?.removeFirst()
            if autoCleanupQueue[workbenchID]?.isEmpty == true { autoCleanupQueue[workbenchID] = nil }
            await afterAutoCleanup(workbenchID: workbenchID)
        }
        autoCleanupWorkers[workbenchID] = nil
    }

    /// One row's background cleanup and its outcome (spec §3). Nothing is
    /// decided after the quit stopped the queue.
    private func cleanUpDeleted(_ id: Int64, workbenchID: Int64) async {
        let title = autoCleanupTitles[id] ?? ""
        let remembered = requeuedMarks[id]
        // The owner started it (Stop and Clean Up…) and waits for its outcome.
        let fromStop = cleaningAfterStop.contains(id)
        let notStarted = fromStop ? SessionAutoCleanupOutcome.unreadableMark : nil
        var check = await checkRow(id, mark: remembered)
        guard case .ours = check else { return endRow(id, after: check, mark: notStarted) }
        let run = await sessionCleanup?.applyInBackground(sessionID: id, workbenchID: workbenchID) {
            // A quit stops the queue before it stops the applies: nothing is
            // spawned in between, only to be ended part-way.
            guard !autoCleanupStopped else { return nil }
            guard fromStop || remembered != nil else { return [] }
            // The wait for the slot can take minutes, and a Take back or the
            // hub may clear a re-queued row's mark meanwhile: checked again,
            // and the keys taken out (a confirmation stops processes once),
            // right before the command starts.
            check = await checkRow(id, mark: remembered)
            guard case .ours = check, !autoCleanupStopped else { return nil }
            return autoCleanupStopKeys.removeValue(forKey: id) ?? []
        } ?? .init(runError: CLIRunnerError.binaryNotFound.localizedDescription)
        guard !autoCleanupStopped else { return }
        guard case .ours = check else { return endRow(id, after: check, mark: notStarted) }
        // The hub may have decided while the cleanup ran: then it is not finished here.
        let outcome = SessionAutoCleanupOutcome.evaluate(result: run.result, title: title, runError: run.runError)
        let after = await checkRow(id, mark: remembered)
        guard case .ours = after else {
            endRow(id, after: after, mark: fromStop ? { error in
                // What the run did not clean still shows; a clean one's row
                // is not deleted on a guess.
                if case let .notFullyCleaned(mark) = outcome { return mark }
                return SessionAutoCleanupOutcome.deleteFailedMark(error)
            } : nil)
            if notFullyCleaned[id] != nil { await loadCleanupRecord(sessionID: id) }
            return
        }
        autoCleanupTitles[id] = nil
        autoCleanupStopKeys[id] = nil
        cleaningAgain.remove(id)
        cleaningAfterStop.remove(id)
        requeuedMarks[id] = nil
        switch outcome {
        case let .clean(notice):
            do {
                // A re-queued row goes only while it carries its mark: the hub may
                // have kept it since the check, and then the hub decided.
                if let remembered {
                    guard try await startMarkedDelete(id, mark: remembered).value else { return }
                } else {
                    try await startSessionDeletes([id]).value
                }
            } catch {
                notFullyCleaned[id] = SessionAutoCleanupOutcome.deleteFailedMark(error.localizedDescription)
                return
            }
            notFullyCleaned[id] = nil
            notFullyCleanedRows[workbenchID]?.removeAll { $0.id == id }
            if notice != nil, let result = run.result { showCleanupNotice(title: title, result: result) }
        case let .notFullyCleaned(mark):
            // Writes no row: the mark is in memory only, so the re-read above
            // is the whole check for a re-queued row.
            notFullyCleaned[id] = mark
            // The report's Cleanup section reads what the apply stored.
            await loadCleanupRecord(sessionID: id)
        }
    }

    /// The lists after one outcome: the sessions, the asks (a delete
    /// unbound its session's asks, board #542) and the Not fully cleaned
    /// rows.
    func afterAutoCleanup(workbenchID: Int64) async {
        await loadSessions(projectID: workbenchID)
        await asks.load(projectID: workbenchID)
        await loadNotFullyCleaned(projectID: workbenchID)
    }

    /// Shows the clean notice, joined with the ones still shown, for
    /// `cleanupNoticeDuration` from now.
    private func showCleanupNotice(title: String, result: SessionCleanupPlan) {
        cleanupNoticeEntries.append((title, result))
        presentNotice(SessionCleanupNotice.joined(cleanupNoticeEntries))
    }

    /// The notice of a delete whose row the phone's close marked first: the
    /// row is the hub's, so it is gone from here with nothing to clean.
    func showClosedElsewhereNotice() {
        cleanupNoticeEntries = []
        presentNotice(SessionCleanupNotice(lead: "Being closed from your iPhone", rest: ""))
    }

    private func presentNotice(_ notice: SessionCleanupNotice?) {
        cleanupNotice = notice
        cleanupNoticeTask?.cancel()
        let sleep = cleanupNoticeSleep
        cleanupNoticeTask = Task { [weak self] in
            await sleep(Self.cleanupNoticeDuration)
            guard !Task.isCancelled, let self else { return }
            cleanupNotice = nil
            cleanupNoticeEntries = []
        }
    }

    func notFullyCleanedRow(_ id: Int64) -> TerminalSession? {
        notFullyCleanedRows.values.joined().first { $0.id == id }
    }

    func clearMark(_ id: Int64, workbenchID: Int64) {
        notFullyCleaned[id] = nil
        notFullyCleanedRows[workbenchID]?.removeAll { $0.id == id }
    }
}
