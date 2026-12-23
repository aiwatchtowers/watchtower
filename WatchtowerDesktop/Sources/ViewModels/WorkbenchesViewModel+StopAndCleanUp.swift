import Foundation
import WatchtowerCore

/// What the Stop and Clean Up sheet asks the owner: the processes the
/// cleanup of one Not fully cleaned session would stop, and the ones it
/// would not (`SessionHolder.refusal`).
struct StopConfirmation: Identifiable, Equatable {
    let sessionID: Int64
    let workbenchID: Int64
    let title: String
    let processes: [SessionHolder]

    var id: Int64 { sessionID }

    /// The keys a Confirm passes on, one per process that gets a signal.
    var stopKeys: [String] { processes.flatMap(\.stopKeys) }
}

/// **Stop and Clean Up…** on a Not fully cleaned row (spec
/// 2026-12-22-stop-and-clean-up-design, "The app"): the press lists what
/// runs in the session's worktrees, the owner confirms that list, and the
/// row is queued as by Clean Up Again with the confirmed keys. Only
/// `confirmStop` hands keys on, and only the next cleanup of that row uses
/// them. Go checks every process again before it signals one.
extension WorkbenchesViewModel {
    /// The press: lists the processes with the row's actions off, then opens
    /// the sheet, or cleans up at once when nothing runs there. A failed
    /// listing says so on the row. Whoever decided the row meanwhile — the
    /// hub, a quit — wins: then nothing opens, shows or is queued.
    func stopAndCleanUp(_ id: Int64) async {
        guard !autoCleanupStopped, stopConfirmation == nil, markedRowIsFree(id),
              let workbenchID = notFullyCleanedRow(id)?.projectID else { return }
        autoCleanupBusy.insert(id)
        let listing = await listForStop(id, workbenchID: workbenchID)
        autoCleanupBusy.remove(id)
        // From here on nothing suspends: the row checked is the row acted on.
        guard !autoCleanupStopped, notFullyCleaned[id] != nil else { return }
        switch listing {
        case .decidedElsewhere:
            clearMark(id, workbenchID: workbenchID)
            await afterAutoCleanup(workbenchID: workbenchID)
        case .failed:
            notFullyCleaned[id] = SessionAutoCleanupOutcome.listingFailedMark
        case let .listed(processes, mark):
            guard markedRowIsFree(id), let row = notFullyCleanedRow(id) else { return }
            if processes.isEmpty {
                queueAfterStop(row, workbenchID: workbenchID, mark: mark, keys: [])
            } else if stopConfirmation == nil {
                stopConfirmationMark = mark
                stopConfirmation = StopConfirmation(
                    sessionID: id, workbenchID: workbenchID, title: row.title, processes: processes
                )
            }
            // Else another row's sheet opened first: it is not swapped under
            // the pointer, and this row is free for a new press.
        }
    }

    /// The sheet's Stop and Clean Up: queues the row with the keys it
    /// showed. Does nothing for a sheet no longer open, one with nothing to
    /// stop, or a row that is no longer free.
    func confirmStop(_ confirmation: StopConfirmation) {
        guard !autoCleanupStopped, stopConfirmation == confirmation, let mark = stopConfirmationMark else { return }
        let keys = confirmation.stopKeys
        guard !keys.isEmpty else { return }
        cancelStop()
        guard markedRowIsFree(confirmation.sessionID), let row = notFullyCleanedRow(confirmation.sessionID) else { return }
        queueAfterStop(row, workbenchID: confirmation.workbenchID, mark: mark, keys: keys)
    }

    /// Closes the sheet; nothing was stopped and the row is as it was.
    func cancelStop() {
        stopConfirmation = nil
        stopConfirmationMark = nil
    }

    /// Closes the sheet once its row is no longer a listed Not fully cleaned
    /// one: deleted, resumed, queued, or decided by the hub.
    func closeStopSheetOfGoneRow() {
        guard let open = stopConfirmation,
              notFullyCleaned[open.sessionID] == nil
              || notFullyCleanedSession(open.sessionID, projectID: open.workbenchID) == nil else { return }
        cancelStop()
    }

    private enum StopListing {
        case listed([SessionHolder], mark: String)
        case failed
        case decidedElsewhere
    }

    /// Lists the processes between two reads of the row's delete mark: a row
    /// deleted, kept or marked anew in between was decided elsewhere,
    /// whatever the listing said. A failed read is a failed listing.
    private func listForStop(_ id: Int64, workbenchID: Int64) async -> StopListing {
        do {
            let before = try await deleteMarkRead(id)
            guard before.exists, let mark = before.mark else { return .decidedElsewhere }
            let result: Result<SessionHolderList, any Error>
            do {
                guard let sessionCleanup else { throw CLIRunnerError.binaryNotFound }
                result = .success(try await sessionCleanup.sessionHolders(sessionID: id, workbenchID: workbenchID))
            } catch {
                result = .failure(error)
            }
            let after = try await deleteMarkRead(id)
            guard after.exists, after.mark == mark else { return .decidedElsewhere }
            return .listed(try result.get().processes, mark: mark)
        } catch {
            NSLog("WorkbenchesViewModel: listing the processes of session %lld failed: %@", id, error.localizedDescription)
            return .failed
        }
    }

    /// Clean Up Again with `keys`. `mark` is remembered as for a re-queued
    /// row, so a row the hub decided since the listing leaves the queue
    /// before anything is stopped.
    private func queueAfterStop(_ row: TerminalSession, workbenchID: Int64, mark: String, keys: [String]) {
        requeuedMarks[row.id] = mark
        autoCleanupStopKeys[row.id] = keys.isEmpty ? nil : keys
        cleaningAfterStop.insert(row.id)
        queueAgain(row, workbenchID: workbenchID)
    }
}
