import Foundation
import WatchtowerCore

/// Corrections on their way, app-wide (#2731): every journal instance and
/// each session's Watchman view read and write this one store, so
/// a send outlives the screen that started it and Retry is offered only
/// once it failed. It also stores what became of each (`markSent`,
/// `storeProblem`), an item's writes in the order they were asked for.
@MainActor @Observable
final class WatchmanCorrectionSends {
    typealias Write = @Sendable (WatchmanFeedbackWrite) async throws -> Bool

    var states: [Int64: WatchmanJournalViewModel.Send] = [:]
    var startedSessions: [Int64: Int64] = [:]
    /// What `storeProblem` has still to write, a failed write's included: written again on the courier's next sweep,
    /// so the phone still learns it. The correction stays this run's (`states`), so a rewritten reason never makes
    /// it deliverable again.
    @ObservationIgnored private var unstoredProblems: [Int64: String] = [:]
    /// The sent marks still to write, a failed write's included: written again on the next sweep too, or a relaunch
    /// would send the correction again.
    @ObservationIgnored private var unstoredSent: Set<Int64> = []
    /// Each item's last write: the next one waits for it.
    @ObservationIgnored private var writes: [Int64: Task<Void, Never>] = [:]

    /// What a try of the correction's line came to; `.noSession` is the caller's. A held Return whose end came before
    /// this answer has said more already: that stands.
    func settle(
        _ delivery: SessionLineDelivery.Delivery, item: WatchmanItem, lookFirst: String?, write: @escaping Write
    ) async {
        if delivery == .returnHeld, states[item.id] != .sending { return }
        await record(delivery, item: item, lookFirst: lookFirst, write: write)?.value
    }

    /// A line the session held was tried again, or a Return its host held ended.
    func heldLineTried(
        _ event: SessionLineDelivery.HeldEvent, item: WatchmanItem, lookFirst: String?, write: @escaping Write
    ) {
        // Not on a permission prompt anybody can see: only that it waits.
        if event == .eventsLost { states[item.id] = .done(WatchmanJournalCopy.waitingForSession(item.sessionID)) }
        guard case let .tried(delivery) = event else { return }
        record(delivery, item: item, lookFirst: lookFirst, write: write)
    }

    /// Shows what the line came to and stores it. In the prompt for good (submitted, or typed for the owner's Return)
    /// it is stamped sent. A Return the host still holds, or a line nobody saw the end of, is stored as unconfirmed:
    /// it may have been sent, so no Retry is ever offered, after a relaunch neither (P25). `.noSession` here is a
    /// held line whose run ended with nothing sent: Not sent, with Retry. On the clipboard, held or queued, nothing is
    /// stored: a relaunch shows Not sent with Retry (the owner's).
    @discardableResult
    private func record(
        _ delivery: SessionLineDelivery.Delivery, item: WatchmanItem, lookFirst: String?, write: @escaping Write
    ) -> Task<Void, Never>? {
        let session = item.sessionID
        switch delivery {
        case .submitted:
            states[item.id] = .done(WatchmanJournalCopy.sentToSession(session))
        case .typed:
            states[item.id] = .done(WatchmanJournalCopy.typedIntoSession(session, lookFirst: lookFirst))
        case .ownerReturned:
            states[item.id] = .done(WatchmanJournalCopy.ownerReturnedInSession(session))
        case .returnHeld, .unknown:
            states[item.id] = .done(delivery == .unknown ? WatchmanJournalCopy.mayHaveReached(session)
                : WatchmanJournalCopy.returnHeldInSession(session))
            return storeProblem(item.id, WatchmanItem.unconfirmedCorrection, write: write)
        case .copied:
            states[item.id] = .done(WatchmanJournalCopy.copiedForSession(session))
            return nil
        case .held, .queued:
            states[item.id] = .done(WatchmanJournalCopy.heldForSession(session))
            return nil
        case .noSession:
            states[item.id] = .failed(WatchmanJournalCopy.notSent(WatchmanJournalCopy.sessionStopped))
            return storeProblem(item.id, WatchmanJournalCopy.sessionStopped, write: write)
        }
        return markSent(item.id, write: write)
    }

    /// The correction reached a session: stored, so a relaunch does not call it Not sent. A failed write is
    /// kept for the next sweep; this run still shows where it went.
    @discardableResult
    func markSent(_ itemID: Int64, write: @escaping Write) -> Task<Void, Never> {
        // A reason still waiting for its write would only contradict this send (its CAS sees `correction_sent_at`,
        // which a failed mark below leaves empty).
        unstoredProblems[itemID] = nil
        unstoredSent.insert(itemID)
        return inOrder(itemID) { [self] in
            guard unstoredSent.contains(itemID) else { return } // an earlier try stored it
            do {
                _ = try await write(.correctionSent(itemID))
                unstoredSent.remove(itemID)
            } catch {
                NSLog("WatchmanJournal: storing that the correction of item %lld was sent: %@", itemID,
                      error.localizedDescription)
            }
        }
    }

    /// Writes why the correction was not sent, or that nobody confirmed it (CAS `correction_sent_at IS NULL`, so a
    /// send wins over it). A failed write is kept for the next sweep.
    @discardableResult
    func storeProblem(_ itemID: Int64, _ reason: String, write: @escaping Write) -> Task<Void, Never> {
        unstoredProblems[itemID] = reason
        return inOrder(itemID) { [self] in
            // Read again at its turn: a send, or a later reason, may have replaced it.
            guard !unstoredSent.contains(itemID), let reason = unstoredProblems[itemID] else { return }
            do {
                _ = try await write(.correctionProblem(itemID, reason))
                if unstoredProblems[itemID] == reason { unstoredProblems[itemID] = nil }
            } catch {
                NSLog("WatchmanJournal: storing what became of the correction of item %lld: %@", itemID,
                      error.localizedDescription)
            }
        }
    }

    /// Writes again what a failed write left (`deliverUnsent`).
    func storeUnstored(write: @escaping Write) async {
        for itemID in unstoredSent.sorted() { await markSent(itemID, write: write).value }
        for itemID in unstoredProblems.keys.sorted() {
            // Read again at each: a delivery during an earlier write may have dropped it (`markSent`).
            guard let reason = unstoredProblems[itemID] else { continue }
            await storeProblem(itemID, reason, write: write).value
        }
    }

    /// Runs `write` after the item's earlier ones: a held Return may end while the state before it is still being
    /// written, and the later one must land last.
    private func inOrder(_ itemID: Int64, _ write: @escaping @MainActor () async -> Void) -> Task<Void, Never> {
        let before = writes[itemID]
        let task = Task {
            await before?.value
            await write()
        }
        writes[itemID] = task
        return task
    }
}
