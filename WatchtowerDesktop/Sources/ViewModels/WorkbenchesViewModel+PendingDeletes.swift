import Foundation
import WatchtowerCore

/// The deferred session delete with its batched Undo (board #480, PROJ-17,
/// spec 2026-10-12-sessions-panel-design §4.2–§4.3).
///
/// One batch, one window: every delete restarts the window from its own
/// moment — the timer is re-armed before the row's process is closed, so a
/// close's kill grace never shortens it — and once the window runs out
/// uncancelled the whole batch commits. The model and the timer agree on
/// the window: `PendingSessionDeletes.deadline` is set at the delete's
/// moment, the timer armed at that same moment sleeps
/// `PendingSessionDeletes.window` and commits only the batch whose deadline
/// it was armed for (`expiredBatch(now: deadline)`); a later delete moved
/// the deadline and cancelled it. A row whose process is still closing is
/// never committed: the window's end then waits for the last close.
///
/// Every delete cleans up (board #1716, PROJ-17/18 amended): when the window
/// ends, a workbench row is not deleted but marked (`delete_requested_at`)
/// and handed to its workbench's background cleanup
/// (`WorkbenchesViewModel+AutoCleanup.swift`), which deletes it on a clean
/// outcome. A standalone terminal has nothing to clean up and is deleted
/// as before.
extension WorkbenchesViewModel {
    /// Hides the row at once — from the lists, the layout and the
    /// selection — restarts the Undo window, then stops its process; it
    /// writes nothing: the row joins the Undo batch (`pendingDeletes`) and
    /// is marked for its background cleanup when the window ends or the app
    /// quits (`commitPendingDeletesForQuit`). Claude Code's transcript is
    /// left alone. The panel cursor moves to the row's neighbour. A row a
    /// cleanup apply runs on is busy: nothing happens (board #535).
    func delete(_ session: TerminalSession) async {
        guard !cleaningUpSessions.contains(session.id), !closedForCleanup.contains(session.id) else { return }
        setSessionError(nil, projectID: session.projectID)
        movePanelCursorOff(session)
        let at = now()
        committedDeletes.remove(session.id)
        pendingDeletes.enqueueSessionDelete(
            .init(sessionID: session.id, workbenchID: session.projectID, title: session.title), now: at
        )
        if let projectID = session.projectID {
            terminalSessions[projectID]?.removeAll { $0.id == session.id }
            forgetInLayout(session.id, projectID: projectID)
        } else {
            standaloneSessions.removeAll { $0.id == session.id }
        }
        if selectedStandaloneID == session.id { selectedStandaloneID = nil }
        armPendingDeleteCommit()
        closingDeletes.insert(session.id)
        await terminalCenter?.close(sessionID: session.id)
        closingDeletes.remove(session.id)
        forgetProcessState(session.id)
        titleAttempts[session.id] = nil
        notYetTitledStreak[session.id] = nil
        await commitIfDueAfterClose()
    }

    /// The toast's text while a batch waits: "Session deleted" / "N
    /// sessions deleted"; nil when nothing is pending.
    var pendingDeleteToast: String? { pendingDeletes.toastText }

    /// Undo: every session of the batch comes back, untouched — its row,
    /// report links and asks were never written. A row comes back not
    /// running (a click or Restart resumes it); the layout is not restored.
    /// A row whose close is still pending comes back too; its close
    /// finishes and commits nothing.
    func undoPendingDeletes() async {
        cancelPendingDeleteWindow()
        let restored = pendingDeletes.restoreBatch()
        for list in Self.sessionLists(of: restored) { await loadSessions(projectID: list) }
    }

    /// The window ended: the batch's workbench rows are marked deleted in
    /// one write and queued for their background cleanup, which deletes
    /// each row on a clean outcome (board #1716); standalone rows are
    /// deleted in one write. A failed write never keeps a row hidden: the
    /// batch has left `pendingDeletes`, so the reload brings the rows back,
    /// with the error on their list, and nothing is queued. The
    /// workbenches' asks are read again at once: a standalone delete
    /// unbound its asks (board #542).
    func commitPendingDeletes(_ entries: [PendingSessionDeletes.Entry]) async {
        guard !entries.isEmpty else { return }
        // Hidden until the write settles, whichever way (`deletingSessionIDs`).
        let ids = Set(entries.map(\.sessionID))
        // Rows an earlier commit is still writing are this Desktop's own already.
        let earlier = ids.intersection(committingDeletes)
        committingDeletes.formUnion(ids)
        let lists = Self.sessionLists(of: entries)
        let (rows, standalone) = Self.split(entries)
        var markedElsewhere: [PendingSessionDeletes.Entry] = []
        do {
            if !standalone.isEmpty { try await startSessionDeletes(standalone).value }
            var committed = Set(standalone)
            if !rows.isEmpty {
                // Held from the mark to the cleanup's queueing, so a quit
                // meanwhile waits for the whole commit, the stop included.
                deleteWrites.enter()
                defer { deleteWrites.leave() }
                let marked = try await startDeleteRequests(rows.map(\.sessionID)).value
                // Mark, then stop, then clean up (agent bus #2965): a wake can
                // land in the Undo window, and nothing else stops that run.
                let stopped = await stopHostRuns(of: rows.map(\.sessionID).filter(marked.contains))
                enqueueAutoCleanup(rows.filter { stopped.contains($0.sessionID) })
                // Not marked by this call: the hub's mark — unless the Desktop's own
                // earlier delete of the row (in flight, queued, running or Not fully
                // cleaned) holds it, which is left alone.
                markedElsewhere = rows.filter {
                    !marked.contains($0.sessionID) && !earlier.contains($0.sessionID) && !ownsDeletingRow($0.sessionID)
                }
                committed.formUnion(marked)
            }
            // A row the phone's close marked first is the hub's, not ours.
            committedDeletes.formUnion(committed)
        } catch {
            for list in lists {
                setSessionError("Could not delete the session: \(error.localizedDescription)", projectID: list)
            }
        }
        // The write settled: the database says it from here (a failed one
        // brings the rows back, so they are no longer gone either).
        committingDeletes.subtract(ids)
        // A row the phone's close marked first is the hub's to finish.
        for entry in markedElsewhere { dropClosedElsewhere(entry.sessionID) }
        if !markedElsewhere.isEmpty { showClosedElsewhereNotice() }
        for list in lists { await loadSessions(projectID: list) }
        for case let projectID? in lists { await asks.load(projectID: projectID) }
    }

    /// The quit path (`QuitCoordinator`'s async phase, started at its
    /// beginning, alongside the chat, terminal and daemon steps; board
    /// #588): the batch is committed now — its workbench rows marked
    /// deleted (`delete_requested_at`, board #1716: the next launch cleans
    /// them up), its standalone rows deleted — and no background cleanup
    /// starts any more. The quit waits — never holding the main thread —
    /// for every delete write in flight (`deleteWrites`: this batch and a
    /// commit the window's timer already started), bounded by
    /// `quitDeleteWait` for the whole set. The bound outlasts the write's
    /// busy budget, so a briefly locked database no longer loses the
    /// delete. A row still closing is committed too: the quit closes every
    /// terminal anyway. A timeout or an error is logged; the row then
    /// survives and is listed again on the next launch — the safe side.
    /// Once marked, every host run of the rows is stopped
    /// (`stopHostRuns`), inside the same bound: a run the Desktop did not
    /// start (an agent-bus wake) is in no list the quit's `closeAll` walks.
    /// Whether every write finished within the bound.
    @discardableResult
    func commitPendingDeletesForQuit() async -> Bool {
        cancelPendingDeleteWindow()
        autoCleanupStopped = true
        let (rows, standalone) = Self.split(pendingDeletes.takeBatch())
        if !standalone.isEmpty { startSessionDeletes(standalone) }
        if !rows.isEmpty { stopHostRunsOnceMarked(startDeleteRequests(rows.map(\.sessionID))) }
        let writes = deleteWrites
        let bound = quitDeleteWait
        let arm = quitDeleteTimeout
        let finished = await withCheckedContinuation { continuation in
            let once = ResumeOnce(continuation)
            writes.notify(queue: .global(qos: .userInitiated)) { once.resume(true) }
            arm(bound) { once.resume(false) }
        }
        if !finished {
            NSLog("WorkbenchesViewModel: deleting sessions on quit timed out; they are listed again next launch")
        }
        return finished
    }

    /// The workbench is gone and its delete cascaded its hidden sessions:
    /// they leave the batch (nothing to commit, nothing to restore) and its
    /// background cleanup queue, but for the run in flight.
    func discardPendingDeletes(workbenchID: Int64) {
        pendingDeletes.discardBatch(workbenchID: workbenchID)
        if pendingDeletes.batch.isEmpty { cancelPendingDeleteWindow() }
        discardAutoCleanup(workbenchID: workbenchID)
    }

    /// The sessions being deleted as far as the owner can tell: waiting in
    /// the Undo batch, or past it while their delete write settles. Their
    /// `delete_requested_at` may not be written yet, so the ask explain
    /// chat's folder reads them from here (`OwnerAsksViewModel.hiddenSessions`).
    var deletingSessionIDs: Set<Int64> {
        pendingDeletes.ids.union(committingDeletes)
    }

    /// `rows` without the sessions waiting in the Undo batch.
    func withoutPendingDeletes(_ rows: [TerminalSession]) -> [TerminalSession] {
        let hidden = pendingDeletes.ids
        return hidden.isEmpty ? rows : rows.filter { !hidden.contains($0.id) }
    }

    /// (Re)starts the Undo window for the batch's current deadline.
    private func armPendingDeleteCommit() {
        cancelPendingDeleteWindow()
        guard let deadline = pendingDeletes.deadline else { return }
        deleteCommitTask = Task { [weak self] in
            guard let sleep = self?.deleteSleep else { return }
            await sleep(.seconds(PendingSessionDeletes.window))
            guard let self, !Task.isCancelled else { return }
            await pendingDeleteWindowEnded(armedFor: deadline)
        }
    }

    private func cancelPendingDeleteWindow() {
        deleteCommitTask?.cancel()
        deleteCommitTask = nil
        deleteCommitDue = false
    }

    /// The window armed for `deadline` ran out: the batch commits, unless a
    /// later delete moved the deadline or one of its rows is still closing
    /// (then the last close commits it, `commitIfDueAfterClose`).
    private func pendingDeleteWindowEnded(armedFor deadline: Date) async {
        guard pendingDeletes.deadline == deadline else { return }
        guard closingDeletes.isDisjoint(with: pendingDeletes.ids) else {
            deleteCommitDue = true
            return
        }
        guard let batch = pendingDeletes.expiredBatch(now: deadline) else { return }
        await commitPendingDeletes(batch)
    }

    /// A close finished: when the window already ran out and no row of the
    /// batch is closing any more, the batch commits now.
    private func commitIfDueAfterClose() async {
        guard deleteCommitDue, closingDeletes.isDisjoint(with: pendingDeletes.ids) else { return }
        deleteCommitDue = false
        await commitPendingDeletes(pendingDeletes.takeBatch())
    }

    /// Starts the DELETE of `ids` off the main actor, tracked by
    /// `deleteWrites`. A failure is logged here and rethrown.
    @discardableResult
    func startSessionDeletes(_ ids: [Int64]) -> Task<Void, any Error> {
        let write = commitSessionDeletes
        let writes = deleteWrites
        writes.enter()
        return Task.detached {
            defer { writes.leave() }
            do {
                try await write(ids)
            } catch {
                NSLog("WorkbenchesViewModel: deleting %d session(s) failed: %@", ids.count, error.localizedDescription)
                throw error
            }
        }
    }

    /// Starts the DELETE of re-queued row `id` off the main actor, tracked by
    /// `deleteWrites`: it goes only while the row still carries `mark`. A
    /// failure is logged here and rethrown. True when the row was deleted.
    func startMarkedDelete(_ id: Int64, mark: String) -> Task<Bool, any Error> {
        let write = commitMarkedDelete
        let writes = deleteWrites
        writes.enter()
        return Task.detached {
            defer { writes.leave() }
            do {
                return try await write(id, mark)
            } catch {
                NSLog("WorkbenchesViewModel: deleting session %lld failed: %@", id, error.localizedDescription)
                throw error
            }
        }
    }

    /// Starts marking `ids` deleted off the main actor, tracked by
    /// `deleteWrites` like a DELETE. A failure is logged here and rethrown.
    @discardableResult
    private func startDeleteRequests(_ ids: [Int64]) -> Task<Set<Int64>, any Error> {
        let write = commitDeleteRequests
        let writes = deleteWrites
        let at = now()
        writes.enter()
        return Task.detached {
            defer { writes.leave() }
            do {
                return try await write(ids, at)
            } catch {
                NSLog("WorkbenchesViewModel: marking %d session(s) deleted failed: %@", ids.count, error.localizedDescription)
                throw error
            }
        }
    }

    /// Stops every host run of the just-marked rows `ids` before their
    /// cleanup is queued (agent bus #2965): a run this Desktop did not start
    /// — an agent-bus wake that landed inside the Undo window, after the
    /// delete's own close — is in none of its lists, so the delete's close
    /// never reached it. The order is the guarantee: the mark is written
    /// first, and from then on `NotDeletingSQL` refuses any new wake's
    /// touch, so nothing launches into the row after this stop. Returns the
    /// rows left with no live run. A row whose stop failed (host
    /// unreachable, a run that outlived its kill) is logged and not cleaned
    /// up now: it stays marked, and the next launch re-queues it once its
    /// run is gone. The stop runs in its own task, which no cancel reaches:
    /// a window action meanwhile (the next delete re-arming the timer, Undo,
    /// the quit) cancels `deleteCommitTask`, and a cancelled stop would leave
    /// the run alone. Callers hold `deleteWrites` across it, so the quit's
    /// bounded wait covers it.
    func stopHostRuns(of ids: [Int64]) async -> Set<Int64> {
        guard let center = terminalCenter, !ids.isEmpty else { return Set(ids) }
        return await Task { @MainActor in await Self.stopHostRuns(of: ids, center: center) }.value
    }

    private static func stopHostRuns(of ids: [Int64], center: TerminalCenter) async -> Set<Int64> {
        await withTaskGroup(of: Int64?.self) { group in
            for id in ids {
                group.addTask { @MainActor in
                    // A run the Desktop still shows (none, normally: the delete closed it).
                    await center.close(sessionID: id)
                    guard let failure = await center.stopLiveHostRuns(of: id) else { return id }
                    NSLog("WorkbenchesViewModel: session %lld is marked deleted, but its runs could not be stopped "
                          + "(its cleanup waits for the next launch): %@", id, failure)
                    return nil
                }
            }
            return await group.reduce(into: Set<Int64>()) { stopped, id in
                if let id { stopped.insert(id) }
            }
        }
    }

    /// The quit's stop: once `marking` has marked its rows, their host runs
    /// are stopped, tracked by `deleteWrites` (held from now, before the mark
    /// settles) so the quit's bounded wait covers it.
    private func stopHostRunsOnceMarked(_ marking: Task<Set<Int64>, any Error>) {
        let writes = deleteWrites
        writes.enter()
        Task { [weak self] in
            defer { writes.leave() }
            guard let marked = try? await marking.value, let self else { return }
            _ = await stopHostRuns(of: Array(marked))
        }
    }

    /// `entries`' workbench rows (cleaned up in the background) and the
    /// standalone rows' ids (deleted at once).
    private static func split(
        _ entries: [PendingSessionDeletes.Entry]
    ) -> (rows: [PendingSessionDeletes.Entry], standalone: [Int64]) {
        (entries.filter { $0.workbenchID != nil }, entries.filter { $0.workbenchID == nil }.map(\.sessionID))
    }

    /// The session lists (workbench id, nil = standalone) `entries` touch,
    /// in first-seen order.
    private static func sessionLists(of entries: [PendingSessionDeletes.Entry]) -> [Int64?] {
        var seen: Set<Int64?> = []
        return entries.map(\.workbenchID).filter { seen.insert($0).inserted }
    }
}

/// Resumes a continuation once: the quit's wait races the delete writes'
/// `notify` against its bound, and only the first one to fire counts.
private final class ResumeOnce: @unchecked Sendable {
    private let lock = NSLock()
    private var continuation: CheckedContinuation<Bool, Never>?

    init(_ continuation: CheckedContinuation<Bool, Never>) {
        self.continuation = continuation
    }

    func resume(_ value: Bool) {
        lock.lock()
        let pending = continuation
        continuation = nil
        lock.unlock()
        pending?.resume(returning: value)
    }
}
